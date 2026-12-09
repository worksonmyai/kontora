package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotChatSavedFollowupsShareChatAcrossRestart(t *testing.T) {
	h, d, def, cfg := frozenAutomationFixture(t, "repo")
	cfg.Agents["bot-pi"] = config.Agent{Binary: "pi"}
	cfg.Bots = map[string]config.BotProfile{
		"scout":  {Name: "Scout", Agent: "bot-pi"},
		"scribe": {Name: "Scribe", Agent: "bot-pi"},
	}
	spec := cfg.Automations[def.Key]
	spec.BotID = "scout"
	cfg.Automations[def.Key] = spec
	require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
	stub := &stubTurns{turns: make(chan spawnedTurn, 5)}
	connect := func(d *Daemon) {
		d.webToken = "operator-token"
		d.webAddr.Store(new("127.0.0.1:8943"))
		d.turnSpawner = stub.spawn
	}
	connect(d)

	// Only the latest 14 runs belong in the list. The oldest run has a distinct outcome.
	var runs []automation.Run
	for i := range 15 {
		run := freezeTestAutomation(t, d, def, cfg, fmt.Sprintf("report-%d", i))
		if i >= 13 {
			capability := botCapability{botID: "scout", source: bot.Source{AutomationID: run.AutomationID, Run: run.N}}
			_, err := d.submitBotQuestion(capability, "Which report?")
			require.NoError(t, err)
		}
		finished, err := d.automationStore.UpdateRun(run.AutomationID, run.N, func(r *automation.Run) error {
			r.Phase, r.Outcome, r.CompletedAt = "terminal", "complete", time.Now().UTC()
			if i == 0 {
				r.Outcome = "skipped"
			}
			if i == 13 {
				r.Outcome = "failed"
			}
			return nil
		})
		require.NoError(t, err)
		runs = append(runs, finished)
	}
	firstRun, secondRun := runs[13], runs[14]

	chat, err := d.GetBotChat("scout")
	require.NoError(t, err)
	require.Zero(t, chat.Turns)
	firstDraft, err := d.PrepareBotFollowup("scout", def.ID, firstRun.N, "First saved answer")
	require.NoError(t, err)
	secondDraft, err := d.PrepareBotFollowup("scout", def.ID, secondRun.N, "Second saved answer")
	require.NoError(t, err)
	require.NotEqual(t, firstDraft.SubmissionID, secondDraft.SubmissionID)
	ask, err := d.PrepareBotFollowup("scout", def.ID, secondRun.N, "")
	require.NoError(t, err)
	require.NotEmpty(t, ask.Text)
	require.Empty(t, ask.SubmissionID)
	require.Empty(t, ask.Question)
	require.Empty(t, stub.turns)
	rows, err := d.ListBots()
	require.NoError(t, err)
	require.Equal(t, "scout", rows[0].ID)
	require.Equal(t, 2, rows[0].OpenQuestions)
	require.Zero(t, rows[0].ChatTurns)
	require.Equal(t, 1, rows[0].AutomationCount)
	require.Len(t, rows[0].RunOutcomes, 14)
	require.NotContains(t, rows[0].RunOutcomes, "skipped")
	require.Equal(t, []string{"failed", "complete"}, rows[0].RunOutcomes[12:])
	require.NotNil(t, rows[0].LastActivity)
	require.False(t, rows[0].Running)
	require.Zero(t, rows[1].OpenQuestions)

	message := func(draft web.BotFollowupDraft) web.BotMessageRequest {
		return web.BotMessageRequest{Text: draft.Text, SubmissionID: draft.SubmissionID, Context: &draft.Context, Question: draft.Question}
	}
	first, second := message(firstDraft), message(secondDraft)
	require.ErrorIs(t, d.PostBotMessage("scribe", first), web.ErrBotNotFound)
	wrong := first
	wrong.Question = second.Question
	require.ErrorIs(t, d.PostBotMessage("scout", wrong), web.ErrBotNotFound)
	require.Empty(t, stub.turns)
	require.NoError(t, d.PostBotMessage("scout", web.BotMessageRequest{Text: "Ordinary message", SubmissionID: "normal"}))
	stub.next(t)
	waitIdle(t, d, chat.ID)
	require.NoError(t, d.PostBotMessage("scout", first))
	stub.next(t)
	waitIdle(t, d, chat.ID)
	detail, err := d.BotDetail("scout")
	require.NoError(t, err)
	require.Equal(t, chat.ID, detail.Chat.ID)
	require.Equal(t, 2, detail.Chat.Turns)
	require.Equal(t, firstDraft.Text, detail.Chat.LatestMessage)
	require.True(t, detail.Questions[0].Sent)
	require.Equal(t, 2, detail.Questions[0].Turn)
	require.False(t, detail.Questions[1].Sent)
	require.Equal(t, secondDraft.Text, detail.Questions[1].Answer)

	// Simulate a restart for which only admission metadata reached disk.
	dir, err := d.botChatStore(cfg).Dir(chat.ID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "turns.jsonl")))
	automationClose(t, d)
	restarted := h.newDaemon(cfg, WithConfigPath(d.configPath), WithAutomationRoot(d.automationRoot))
	closeStore := restarted.startAutomations(h.tasksDir)
	t.Cleanup(closeStore)
	require.NoError(t, restarted.automationErr)
	connect(restarted)

	replayedDraft, err := restarted.PrepareBotFollowup("scout", def.ID, secondRun.N, secondDraft.Text)
	require.NoError(t, err)
	require.Equal(t, secondDraft, replayedDraft)
	require.NoError(t, restarted.PostBotMessage("scout", first))
	wrong = first
	wrong.Context = second.Context
	require.ErrorIs(t, restarted.PostBotMessage("scout", wrong), web.ErrBotConflict)
	require.Empty(t, stub.turns)
	require.NoError(t, restarted.PostBotMessage("scout", second))
	stub.next(t)
	waitIdle(t, restarted, chat.ID)
	reopened, err := restarted.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, chat.ID, reopened.ID)
	require.Equal(t, 3, reopened.Turns)
	require.Len(t, reopened.Messages, 3)
	require.Nil(t, reopened.Messages[0].Context)
	require.Equal(t, &assistant.RunContext{RunRef: firstDraft.Context, Question: firstDraft.Question}, reopened.Messages[1].Context)
	require.Equal(t, &assistant.RunContext{RunRef: secondDraft.Context, Question: secondDraft.Question}, reopened.Messages[2].Context)
	activity, err := restarted.AssistantActivity(web.AssistantActivityQuery{ID: chat.ID})
	require.NoError(t, err)
	require.Equal(t, reopened.Messages, activity.Messages)
	detail, err = restarted.BotDetail("scout")
	require.NoError(t, err)
	require.Equal(t, secondDraft.Text, detail.Chat.LatestMessage)
	require.True(t, detail.Questions[1].Sent)
	require.Equal(t, 3, detail.Questions[1].Turn)
	rows, err = restarted.ListBots()
	require.NoError(t, err)
	require.Zero(t, rows[0].OpenQuestions)
	require.Equal(t, 3, rows[0].ChatTurns)

	ask.SubmissionID = "ask-about-run"
	require.NoError(t, restarted.PostBotMessage("scout", message(ask)))
	stub.next(t)
	waitIdle(t, restarted, chat.ID)
	activity, err = restarted.AssistantActivity(web.AssistantActivityQuery{ID: chat.ID})
	require.NoError(t, err)
	require.Len(t, activity.Messages, 4)
	require.Equal(t, &assistant.RunContext{RunRef: ask.Context}, activity.Messages[3].Context)
}
