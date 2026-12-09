package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/web"
)

const piChatUser = `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"my follow-up"}]}}
`
const piChatReply = `{"type":"message","timestamp":"2026-08-22T10:00:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"I found another ticket."}]}}
`

func chatActivityUnread(t *testing.T, d *Daemon, id string, n int, first string) web.AssistantActivityInfo {
	t.Helper()
	info, err := d.AssistantActivity(web.AssistantActivityQuery{ID: id})
	require.NoError(t, err)
	require.Equal(t, new(n), info.Unread)
	require.Equal(t, first, info.FirstUnread)
	require.NotEmpty(t, info.ReadThrough)
	return info
}

func TestAssistantChatReadSnapshot(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	stub := &stubTurns{turns: make(chan spawnedTurn, 1), session: piSessionJSONL}
	d := h.newDaemon(cfg, WithTurnSpawner(stub.spawn))
	thread, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
	require.NoError(t, err)
	require.NoError(t, d.PostAssistantMessage(thread.ID, web.AssistantMessageRequest{Text: "What is running?"}))
	turn := stub.next(t)
	waitIdle(t, d, thread.ID)
	file := filepath.Join(flagValue(turn.args, "--session-dir"), "s.jsonl")

	parses := 0
	d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) {
		parses++
		return parseTranscript(r, pi)
	}
	for range 3 {
		rows, err := d.ListAssistantThreads()
		require.NoError(t, err)
		require.Equal(t, 1, rows[0].Unread)
	}
	before := chatActivityUnread(t, d, thread.ID, 1, "e2")
	require.Equal(t, 1, parses, "list and activity share the transcript cache")

	require.NoError(t, os.WriteFile(file, []byte(piSessionJSONL+piChatUser+piChatReply), 0o600))
	other, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
	require.NoError(t, err)
	require.ErrorIs(t, d.MarkChatRead(other.ID, before.ReadThrough), web.ErrChatReadSnapshot)
	require.ErrorIs(t, d.MarkChatRead(thread.ID, before.ReadThrough+"x"), web.ErrChatReadSnapshot)
	require.NoError(t, d.MarkChatRead(thread.ID, before.ReadThrough))
	after := chatActivityUnread(t, d, thread.ID, 1, "e3")
	require.NoError(t, d.MarkChatRead(thread.ID, after.ReadThrough))
	require.NoError(t, d.MarkChatRead(thread.ID, before.ReadThrough))
	changed, err := d.AssistantActivity(web.AssistantActivityQuery{ID: thread.ID, After: 3, IfNoneMatch: after.ETag})
	require.NoError(t, err)
	require.False(t, changed.NotModified)
	require.Equal(t, new(0), changed.Unread)

	d = h.newDaemon(cfg)
	chatActivityUnread(t, d, thread.ID, 0, "")
	require.ErrorIs(t, d.MarkChatRead(thread.ID, after.ReadThrough), web.ErrChatReadSnapshot)
	require.NoError(t, os.WriteFile(file, []byte(piSessionJSONL+piChatUser+piChatReply+piChatReply), 0o600))
	chatActivityUnread(t, d, thread.ID, 1, "e4")

	dir, err := d.assistantThreadStore(cfg, thread.ID).Dir(thread.ID)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "read.json"), []byte("{torn"), 0o600))
	info, err := d.AssistantActivity(web.AssistantActivityQuery{ID: thread.ID})
	require.NoError(t, err)
	require.NotNil(t, info.Tape)
	require.Nil(t, info.Unread)
	require.Empty(t, info.ReadThrough)
}

func TestAssistantChatUpdates(t *testing.T) {
	h := newHarness(t)
	unblock := make(chan struct{})
	stub := &stubTurns{turns: make(chan spawnedTurn, 1), session: piSessionJSONL, before: func(_ context.Context, _ TurnParams) {
		<-unblock
	}}
	d := h.newDaemon(h.assistantConfig("pi"), WithTurnSpawner(stub.spawn))
	defer close(unblock)
	thread, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
	require.NoError(t, err)
	updates, cancel := d.Subscribe()
	defer cancel()
	updated := func() {
		t.Helper()
		select {
		case event := <-updates:
			require.Equal(t, web.TicketEvent{Type: "assistant_chat_updated"}, event)
		case <-time.After(5 * time.Second):
			t.Fatal("no chat update")
		}
	}
	require.NoError(t, d.PostAssistantMessage(thread.ID, web.AssistantMessageRequest{Text: "What is running?"}))
	updated()
	rows, err := d.ListAssistantThreads()
	require.NoError(t, err)
	require.True(t, rows[0].Running)
	unblock <- struct{}{}
	stub.next(t)
	updated()
	rows, err = d.ListAssistantThreads()
	require.NoError(t, err)
	require.False(t, rows[0].Running)
	require.Equal(t, 1, rows[0].Unread)
	info := chatActivityUnread(t, d, thread.ID, 1, "e2")
	require.NoError(t, d.MarkChatRead(thread.ID, info.ReadThrough))
	updated()
	require.NoError(t, d.MarkChatRead(thread.ID, info.ReadThrough))
	require.Empty(t, updates)
	require.NoError(t, d.DeleteAssistantThread(thread.ID))
	updated()
	require.ErrorIs(t, d.MarkChatRead(thread.ID, info.ReadThrough), web.ErrAssistantNotFound)
}

func TestBotChatReadCountsRunCardsBeforeChatAndFollowupReplies(t *testing.T) {
	h, d, def, cfg := frozenAutomationFixture(t, "repo")
	cfg.Agents["bot-pi"] = config.Agent{Binary: "pi"}
	cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: "bot-pi"}}
	spec := cfg.Automations[def.Key]
	spec.BotID = "scout"
	cfg.Automations[def.Key] = spec
	require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
	d.webAddr.Store(new("127.0.0.1:8943"))
	d.webToken = "operator-token"
	stub := &stubTurns{turns: make(chan spawnedTurn, 2), session: piChatUser + piChatReply}
	d.turnSpawner = stub.spawn
	older := freezeTestAutomation(t, d, def, cfg, "older")
	newer := freezeTestAutomation(t, d, def, cfg, "newer")
	_, err := d.submitBotQuestion(botCapability{botID: "scout", source: bot.Source{AutomationID: def.ID, Run: newer.N}}, "Which report?")
	require.NoError(t, err)
	finish := func(run automation.Run, result string) automation.Run {
		t.Helper()
		finished, err := d.automationStore.UpdateRun(def.ID, run.N, func(r *automation.Run) error {
			r.Phase, r.Outcome, r.Result, r.CompletedAt = "terminal", "complete", result, time.Now().UTC()
			return nil
		})
		require.NoError(t, err)
		return finished
	}
	newer = finish(newer, "")
	rows, err := d.ListBots()
	require.NoError(t, err)
	require.Equal(t, 1, rows[0].Unread)
	require.Zero(t, rows[0].ChatTurns)
	require.False(t, rows[0].ChatRunning)
	_, err = d.botChatStore(cfg).Load(assistant.BotChatID("scout"))
	require.ErrorIs(t, err, assistant.ErrThreadNotFound, "listing does not create chat metadata")

	id, err := d.BotChatID("scout")
	require.NoError(t, err)
	key := func(run automation.Run) string { return fmt.Sprintf("r%s:%d", def.ID, run.N) }
	first := chatActivityUnread(t, d, id, 1, key(newer))
	require.NotNil(t, first.Runs)
	require.Equal(t, []web.BotChatRun{{AutomationID: def.ID, N: newer.N, At: newer.CompletedAt, Name: newer.Spec.Name, Question: "Which report?"}}, *first.Runs)

	older = finish(older, "Deployment is ready.")
	require.NoError(t, d.MarkChatRead(id, first.ReadThrough))
	second := chatActivityUnread(t, d, id, 1, key(older))
	require.Equal(t, "Deployment is ready.", (*second.Runs)[1].Result)
	require.NoError(t, d.MarkChatRead(id, second.ReadThrough))
	draft, err := d.PrepareBotFollowup("scout", def.ID, newer.N, "The release report")
	require.NoError(t, err)
	chatActivityUnread(t, d, id, 0, "")
	require.NoError(t, d.PostBotMessage("scout", web.BotMessageRequest{
		Text: draft.Text, SubmissionID: draft.SubmissionID, Context: &draft.Context, Question: draft.Question,
	}))
	stub.next(t)
	waitIdle(t, d, id)
	reply := chatActivityUnread(t, d, id, 1, "e0")
	require.Len(t, reply.Messages, 1)
	require.Len(t, *reply.Runs, 2)
	require.NoError(t, d.MarkChatRead(id, reply.ReadThrough))
	rows, err = d.ListBots()
	require.NoError(t, err)
	require.Zero(t, rows[0].Unread)

	automationClose(t, d)
	withoutRuns := chatActivityUnread(t, d, id, 0, "")
	require.Nil(t, withoutRuns.Runs)
	require.NotNil(t, withoutRuns.Tape)
	restarted := h.newDaemon(cfg, WithConfigPath(d.configPath), WithAutomationRoot(d.automationRoot))
	closeStore := restarted.startAutomations(h.tasksDir)
	t.Cleanup(closeStore)
	require.NoError(t, restarted.automationErr)
	chatActivityUnread(t, restarted, id, 0, "")
}
