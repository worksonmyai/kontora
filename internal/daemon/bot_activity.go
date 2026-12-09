package daemon

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) BotDetail(id string) (web.BotDetail, error) {
	profile, ok := d.config().Bots[id]
	if !ok {
		return web.BotDetail{}, web.ErrBotNotFound
	}
	out := web.BotDetail{Profile: botProfile(id, profile)}
	state, err := d.bots().Load(id)
	if err != nil {
		return out, err
	}
	out.Chats, err = d.ListBotThreads(id)
	if err != nil {
		return out, err
	}
	runs, err := d.botRuns(id)
	if err != nil && !errors.Is(err, automation.ErrUnavailable) {
		return out, err
	}
	terminal := make(map[bot.RunRef]bool)
	for _, run := range runs {
		available := botRunFollowupAvailable(run, id)
		terminal[bot.RunRef{AutomationID: run.AutomationID, Run: run.N}] = available
		out.Runs = append(out.Runs, web.BotRun{Run: run, FollowupAvailable: available})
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
	for _, question := range state.Questions {
		if terminal[question.RunRef] {
			out.Questions = append(out.Questions, question)
		}
	}
	out.Receipts = botReceipts(state.Receipts, "")
	out.Memory = state.Memory
	if len(out.Memory) > 0 {
		out.Memory = append([]bot.Revision{{}}, out.Memory...)
	}
	out.Followups = state.Followups
	return out, nil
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
	for _, profile := range d.ListBots() {
		state, err := d.bots().Load(profile.ID)
		if err != nil {
			d.log.Warn("reading bot ticket links", "bot", profile.ID, "err", err)
			continue
		}
		for _, receipt := range botReceipts(state.Receipts, ticketID) {
			out = append(out, web.BotTicketAction{BotID: profile.ID, Name: profile.Name, Receipt: receipt})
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

func (d *Daemon) PrepareBotFollowup(id, automationID string, n uint64, answer string) (web.AssistantThreadInfo, error) {
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	if _, ok := d.config().Bots[id]; !ok {
		return web.AssistantThreadInfo{}, web.ErrBotNotFound
	}
	ref := bot.RunRef{AutomationID: automationID, Run: n}
	if _, err := d.terminalBotRun(id, ref); err != nil {
		return web.AssistantThreadInfo{}, err
	}
	answer = strings.TrimSpace(answer)
	if !bot.ValidText(answer) {
		return web.AssistantThreadInfo{}, fmt.Errorf("%w: invalid answer text", web.ErrInvalidBot)
	}
	if answer != "" {
		state, err := d.bots().Load(id)
		if err != nil {
			return web.AssistantThreadInfo{}, err
		}
		question, ok := state.Question(ref)
		if !ok {
			return web.AssistantThreadInfo{}, fmt.Errorf("%w: this run did not submit a question", web.ErrBotNotFound)
		}
		if question.ThreadID != "" {
			if question.Answer != answer {
				return web.AssistantThreadInfo{}, fmt.Errorf("%w: this question already has an answer", web.ErrBotConflict)
			}
			return d.GetBotThread(id, question.ThreadID)
		}
	}
	thread, err := d.createBotThreadLocked(id, web.CreateAssistantThreadRequest{})
	if err != nil {
		return web.AssistantThreadInfo{}, err
	}
	if err := d.bots().Update(id, func(s *bot.State) error {
		if s.Followups == nil {
			s.Followups = make(map[string]bot.RunRef)
		}
		s.Followups[thread.ID] = ref
		if answer != "" {
			for i := range s.Questions {
				if s.Questions[i].RunRef == ref {
					s.Questions[i].Answer, s.Questions[i].ThreadID = answer, thread.ID
				}
			}
		}
		return nil
	}); err != nil {
		return web.AssistantThreadInfo{}, err
	}
	if answer != "" {
		thread.AnswerSubmissionID = botAnswerSubmissionID
	}
	return thread, nil
}

// The saved answer is the first submission in its own thread. Give every
// composer opened on that pending answer the same ID, including across reloads.
const botAnswerSubmissionID = "run-answer"

func (d *Daemon) prepareBotFollowupMessage(_ *assistant.Store, thread assistant.Thread, req *web.AssistantMessageRequest) error {
	state, err := d.bots().Load(thread.BotID)
	if err != nil {
		return err
	}
	ref, ok := state.Followups[thread.ID]
	question, hasQuestion := state.Question(ref)
	pendingAnswer := ok && hasQuestion && question.ThreadID == thread.ID && thread.Turns == 0
	if pendingAnswer {
		if req.SubmissionID != botAnswerSubmissionID || strings.TrimSpace(req.Text) != question.Answer {
			return fmt.Errorf("%w: send the saved answer before adding another message", web.ErrBotConflict)
		}
	} else if req.SubmissionID == botAnswerSubmissionID {
		// An admitted answer retry was already handled by the receipt lookup.
		return fmt.Errorf("%w: this chat has no pending saved answer", web.ErrBotConflict)
	}
	if !ok {
		return nil
	}
	run, err := d.terminalBotRun(thread.BotID, ref)
	if err != nil {
		return err
	}
	var questionText string
	if hasQuestion {
		questionText = "\nRecorded question: " + question.Text
	}
	req.Context = fmt.Sprintf("Automation %s, run #%d (%s).\nLogs: /api/automations/%s/runs/%d/log?raw=1\nRecorded result: %s%s",
		run.Spec.Name, run.N, run.Outcome, url.PathEscape(run.AutomationID), run.N, run.Result, questionText)
	return nil
}
