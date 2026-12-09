package daemon

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) ListBots() ([]web.BotListRow, error) {
	cfg := d.config()
	rows := make([]web.BotListRow, 0, len(cfg.Bots))
	if len(cfg.Bots) == 0 {
		return rows, nil
	}
	defs, err := d.ListAutomations()
	if err != nil && !errors.Is(err, automation.ErrUnavailable) {
		return nil, err
	}
	counts := make(map[string]int)
	for _, def := range defs {
		counts[def.BotID]++
	}
	store := d.botChatStore(cfg)
	for _, id := range slices.Sorted(maps.Keys(cfg.Bots)) {
		thread, err := loadBotChat(cfg, store, id)
		if err != nil {
			return nil, err
		}
		runs, err := d.botRuns(id)
		if err != nil && !errors.Is(err, automation.ErrUnavailable) {
			return nil, err
		}
		state, err := d.bots().Load(id)
		if err != nil {
			return nil, err
		}
		chatRunning := d.assistant.isRunning(thread.ID)
		row := web.BotListRow{
			BotProfile: botProfile(id, cfg.Bots[id]), AutomationCount: counts[id], ChatTurns: thread.Turns,
			Running: chatRunning, ChatRunning: chatRunning, RunOutcomes: []string{},
			Unread: d.chatUnreadSummary(cfg, thread, botChatRuns(runs, state)),
		}
		var last time.Time
		consider := func(at time.Time) {
			if at.After(last) {
				last = at
			}
		}
		if thread.Turns > 0 {
			consider(thread.UpdatedAt)
		}
		for _, run := range runs {
			consider(run.AcceptedAt)
			consider(run.StartedAt)
			consider(run.CompletedAt)
			row.Running = row.Running || botRunOutcome(run) == "running"
		}
		for _, run := range slices.Backward(runs[:min(14, len(runs))]) {
			row.RunOutcomes = append(row.RunOutcomes, botRunOutcome(run))
		}
		for _, q := range botQuestions(id, state, thread, runs) {
			if !q.Sent {
				row.OpenQuestions++
			}
		}
		for _, q := range state.Questions {
			consider(q.AnsweredAt)
		}
		for _, receipt := range state.Receipts {
			consider(receipt.At)
		}
		consider(state.Current().At)
		if !last.IsZero() {
			row.LastActivity = &last
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func botQuestions(id string, state bot.State, thread assistant.Thread, runs []automation.Run) []web.BotQuestion {
	terminal := make(map[bot.RunRef]bool)
	for _, run := range runs {
		terminal[bot.RunRef{AutomationID: run.AutomationID, Run: run.N}] = botRunFollowupAvailable(run, id)
	}
	var questions []web.BotQuestion
	for _, q := range state.Questions {
		if !terminal[q.RunRef] {
			continue
		}
		info := web.BotQuestion{RunRef: q.RunRef, ID: q.QuestionID(), Text: q.Text, Answer: q.Answer}
		// The admission receipt proves Send succeeded even if the turn did not finish.
		sub := thread.Submissions[botAnswerSubmissionID(q.RunRef)]
		if sub.Context != nil && sub.Context.RunRef == q.RunRef && sub.Context.Question == info.ID {
			info.Sent, info.Turn = true, sub.Turn
		}
		questions = append(questions, info)
	}
	return questions
}

func (d *Daemon) BotDetail(id string) (web.BotDetail, error) {
	cfg := d.config()
	profile, ok := cfg.Bots[id]
	if !ok {
		return web.BotDetail{}, web.ErrBotNotFound
	}
	out := web.BotDetail{Profile: botProfile(id, profile)}
	thread, err := loadBotChat(cfg, d.botChatStore(cfg), id)
	if err != nil {
		return out, err
	}
	state, err := d.bots().Load(id)
	if err != nil {
		return out, err
	}
	out.Chat = d.assistantThreadInfo(thread, nil)
	out.Chat.LatestReply = d.botLatestReply(cfg, thread)
	for _, message := range thread.Submissions {
		if message.Turn == thread.Turns {
			runes := []rune(message.Text)
			out.Chat.LatestMessage = string(runes[:min(240, len(runes))])
			break
		}
	}
	runs, err := d.botRuns(id)
	if err != nil && !errors.Is(err, automation.ErrUnavailable) {
		return out, err
	}
	for _, run := range runs {
		out.Runs = append(out.Runs, web.BotRun{Run: run, FollowupAvailable: botRunFollowupAvailable(run, id)})
	}
	defs, err := d.ListAutomations()
	if err != nil && !errors.Is(err, automation.ErrUnavailable) {
		return out, err
	}
	for _, row := range defs {
		if row.BotID == id {
			out.Automations = append(out.Automations, row)
		}
	}
	out.Questions = botQuestions(id, state, thread, runs)
	out.Receipts = d.botDetailReceipts(state.Receipts)
	out.Memory = state.Memory
	if len(out.Memory) > 0 {
		out.Memory = append([]bot.Revision{{}}, out.Memory...)
	}
	return out, nil
}

func (d *Daemon) botDetailReceipts(receipts []bot.Receipt) []web.BotReceipt {
	rows := botReceipts(receipts, "")
	out := make([]web.BotReceipt, 0, len(rows))
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, receipt := range rows {
		row := web.BotReceipt{Receipt: receipt}
		if state := d.tickets[receipt.TicketID]; state != nil {
			row.TicketTitle = state.ticket.Title()
		}
		out = append(out, row)
	}
	return out
}

func botReceipts(receipts []bot.Receipt, ticketID string) []bot.Receipt {
	var out []bot.Receipt
	for _, receipt := range slices.Backward(receipts) {
		if ticketID != "" && receipt.TicketID != ticketID {
			continue
		}
		receipt.Digest, receipt.Result = "", nil
		receipt.Outcome = botReceiptOutcome(receipt.Outcome)
		out = append(out, receipt)
	}
	return out
}

func (d *Daemon) botTicketActions(ticketID string) []web.BotTicketAction {
	var out []web.BotTicketAction
	profiles := d.config().Bots
	for _, id := range slices.Sorted(maps.Keys(profiles)) {
		state, err := d.bots().Load(id)
		if err != nil {
			d.log.Warn("reading bot ticket links", "bot", id, "err", err)
			continue
		}
		for _, receipt := range botReceipts(state.Receipts, ticketID) {
			out = append(out, web.BotTicketAction{BotID: id, Name: profiles[id].Name, Receipt: receipt})
		}
	}
	return out
}

func (d *Daemon) submitBotQuestion(capability botCapability, text string) (bot.Question, error) {
	ref := bot.RunRef{AutomationID: capability.source.AutomationID, Run: capability.source.Run}
	question := bot.Question{RunRef: ref, Text: text}
	err := d.bots().Update(capability.botID, func(s *bot.State) error {
		if old, ok := s.Question(ref); ok {
			if old.Text != text {
				return fmt.Errorf("%w: a run can submit only one question", bot.ErrConflict)
			}
			question = old
			return nil
		}
		s.Questions = append(s.Questions, question)
		return nil
	})
	return question, botError(err)
}

func botRunOutcome(run automation.Run) string {
	switch run.Phase {
	case "terminal":
		return run.Outcome
	case "preparing", "running", "stopping":
		return "running"
	case "recovery_required":
		return "failed"
	default:
		return run.Phase
	}
}

func botRunFollowupAvailable(run automation.Run, id string) bool {
	return run.Bot != nil && run.Bot.ID == id && run.Phase == "terminal" && run.Outcome != "skipped"
}

func (d *Daemon) terminalBotRun(id string, ref bot.RunRef) (automation.Run, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	run, err := d.automationStore.GetRun(ref.AutomationID, ref.Run)
	if err != nil && !errors.Is(err, automation.ErrNotFound) {
		return automation.Run{}, err
	}
	if run.Bot == nil || run.Bot.ID != id {
		return automation.Run{}, fmt.Errorf("%w: run does not belong to this bot", web.ErrBotNotFound)
	}
	if !botRunFollowupAvailable(run, id) {
		return automation.Run{}, fmt.Errorf("%w: this run is not available for follow-up", web.ErrBotConflict)
	}
	return run, nil
}

func (d *Daemon) PrepareBotFollowup(id, automationID string, n uint64, answer string) (web.BotFollowupDraft, error) {
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	if _, err := botChatProfile(d.config(), id); err != nil {
		return web.BotFollowupDraft{}, err
	}
	ref := bot.RunRef{AutomationID: automationID, Run: n}
	if _, err := d.terminalBotRun(id, ref); err != nil {
		return web.BotFollowupDraft{}, err
	}
	answer = strings.TrimSpace(answer)
	if !bot.ValidText(answer) || len(answer) > web.BotTextMax {
		return web.BotFollowupDraft{}, fmt.Errorf("%w: invalid answer text", web.ErrInvalidBot)
	}
	if answer == "" {
		return web.BotFollowupDraft{Context: ref, Text: "What did this run find, and what should we do next?"}, nil
	}
	changed := false
	err := d.bots().Update(id, func(s *bot.State) error {
		i := slices.IndexFunc(s.Questions, func(q bot.Question) bool { return q.RunRef == ref })
		if i < 0 {
			return fmt.Errorf("%w: this run did not submit a question", web.ErrBotNotFound)
		}
		q := &s.Questions[i]
		if q.Answer != "" && q.Answer != answer {
			return fmt.Errorf("%w: this question already has a saved answer", web.ErrBotConflict)
		}
		if q.Answer == "" {
			q.Answer, q.AnsweredAt = answer, time.Now().UTC()
			changed = true
		}
		return nil
	})
	if err != nil {
		return web.BotFollowupDraft{}, err
	}
	if changed {
		d.broadcastAutomationsUpdated()
	}
	return web.BotFollowupDraft{Text: answer, Context: ref, Question: ref.QuestionID(), SubmissionID: botAnswerSubmissionID(ref)}, nil
}

const botAnswerSubmissionPrefix = "run-answer:"

func botAnswerSubmissionID(ref bot.RunRef) string {
	return fmt.Sprintf("%s%x", botAnswerSubmissionPrefix, sha256.Sum256([]byte(ref.QuestionID())))
}

func (d *Daemon) prepareBotRunContext(botID string, req web.BotMessageRequest) (string, *assistant.RunContext, error) {
	if req.Question == "" && strings.HasPrefix(req.SubmissionID, botAnswerSubmissionPrefix) {
		return "", nil, fmt.Errorf("%w: a saved answer submission requires its question", web.ErrBotConflict)
	}
	if req.Context == nil {
		return "", nil, nil
	}
	ref := *req.Context
	run, err := d.terminalBotRun(botID, ref)
	if err != nil {
		return "", nil, err
	}
	state, err := d.bots().Load(botID)
	if err != nil {
		return "", nil, err
	}
	question, hasQuestion := state.Question(ref)
	if req.Question != "" {
		if req.Question != ref.QuestionID() || !hasQuestion {
			return "", nil, fmt.Errorf("%w: that question does not belong to this run", web.ErrBotNotFound)
		}
		if req.SubmissionID != botAnswerSubmissionID(ref) || question.Answer == "" || question.Answer != req.Text {
			return "", nil, fmt.Errorf("%w: send the saved answer with its submission_id", web.ErrBotConflict)
		}
	}
	var questionText string
	if hasQuestion {
		questionText = "\nRecorded question: " + question.Text
	}
	prompt := fmt.Sprintf("Automation %s, run #%d (%s).\nLogs: /api/automations/%s/runs/%d/log?raw=1\nRecorded result: %s%s",
		run.Spec.Name, run.N, run.Outcome, url.PathEscape(run.AutomationID), run.N, run.Result, questionText)
	return prompt, &assistant.RunContext{RunRef: ref, Question: req.Question}, nil
}
