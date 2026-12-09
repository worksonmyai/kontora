package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotChatScopedAdmission(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	// Bot chat agent/model and autonomy policies are independent of Assistant.
	cfg.Assistant.Agent = ""
	cfg.Assistant.Model = "ordinary-model"
	cfg.Assistant.Autonomy = config.AutonomyAuto
	const webToken = "operator-secret-not-for-bots"
	cfg.Agents["bot-runtime"] = config.Agent{Binary: "pi", Args: []string{"--model=original-model", "--thinking", "high", "--tools", "bash"}}
	cfg.Bots = map[string]config.BotProfile{
		"scout": {Name: "Scout", Brief: "Operator brief", Agent: "bot-runtime"},
		"other": {Name: "Other", Brief: "Other brief", Agent: "bot-runtime"},
	}
	t.Setenv("KONTORA_TOKEN", webToken)
	t.Setenv("LEGACY_TOKEN_ALIAS", webToken)
	t.Setenv("KONTORA_CONFIG", "/secret/board/config.yaml")
	t.Setenv("KONTORA_ASSISTANT_NONCE", "ordinary-nonce")

	runtimeReady := make(chan TurnParams, 1)
	unblock := make(chan struct{})
	d := h.newDaemon(cfg, WithWebTokenOverride(webToken), WithTurnSpawner(func(ctx context.Context, p TurnParams) (string, error) {
		runtimeReady <- p
		select {
		case <-unblock:
		case <-ctx.Done():
		}
		return "", nil
	}))
	_, err := d.prepareStartup(cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		close(unblock)
		d.background.Wait()
	})

	created, err := d.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, assistant.PurposeBot, created.Purpose)
	require.True(t, assistant.IsBotID(created.ID))
	require.Equal(t, config.AutonomyAsk, created.Autonomy)
	require.Equal(t, "original-model", created.Model)
	require.Empty(t, runtimeReady, "opening a chat must not spawn work")
	other, err := d.GetBotChat("other")
	require.NoError(t, err)
	require.NotEqual(t, other.ID, created.ID)
	opened, err := d.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, created, opened)
	all, err := d.ListAssistantThreads()
	require.NoError(t, err)
	require.Empty(t, all)
	_, err = d.GetAssistantThread(created.ID)
	require.ErrorIs(t, err, web.ErrAssistantNotFound)
	require.ErrorIs(t, d.DeleteAssistantThread(created.ID), web.ErrAssistantNotFound)

	req := web.BotMessageRequest{Text: "hello", SubmissionID: "operator-send"}
	require.ErrorIs(t, d.PostBotMessage("scout", req), web.ErrBotUnavailable)
	require.ErrorIs(t, d.PostAssistantMessage(created.ID, web.AssistantMessageRequest{Text: req.Text}), web.ErrAssistantNotFound)
	d.webAddr.Store(new("127.0.0.1:1234"))
	_, err = d.bots().WriteMemory("scout", 0, "private learned rule", bot.Source{})
	require.NoError(t, err)

	store := d.assistantThreadStore(cfg, created.ID)
	require.NoError(t, d.PostBotMessage("scout", req))
	var p TurnParams
	select {
	case p = <-runtimeReady:
	case <-time.After(5 * time.Second):
		t.Fatal("bot subprocess was not started")
	}
	require.Equal(t, "original-model", flagValue(p.Args, "--model"))
	require.Equal(t, "high", flagValue(p.Args, "--thinking"))
	require.Contains(t, p.Args, "--no-tools")
	privateContextPath := p.Env["KONTORA_BOT_CONTEXT_FILE"]
	privateContext, err := os.ReadFile(privateContextPath)
	require.NoError(t, err)
	require.Contains(t, string(privateContext), "private learned rule")
	require.Empty(t, p.Env["KONTORA_TOKEN"])
	require.Contains(t, p.Env, "LEGACY_TOKEN_ALIAS")
	require.Empty(t, p.Env["LEGACY_TOKEN_ALIAS"])
	require.Empty(t, p.Env["KONTORA_URL"])
	require.Empty(t, p.Env["KONTORA_CONFIG"])
	require.Empty(t, p.Env[assistantNonceEnv])
	require.True(t, d.CheckBotToken(p.Env["KONTORA_BOT_TOKEN"]))
	rows, err := d.ListBots()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "scout", rows[1].ID)
	require.True(t, rows[1].Running)
	require.True(t, rows[1].ChatRunning)
	require.Equal(t, 1, rows[1].ChatTurns)
	require.ErrorIs(t, d.PostBotMessage("missing", req), web.ErrBotNotFound)
	require.NoError(t, d.PostBotMessage("scout", req), "same submission is accepted while its turn runs")
	otherReq := req
	otherReq.SubmissionID = "other-send"
	require.ErrorIs(t, d.PostBotMessage("scout", otherReq), web.ErrAssistantBusy)

	d.assistant.mu.Lock()
	nonce := d.assistant.nonces[created.ID]
	d.assistant.mu.Unlock()
	_, err = d.AskAssistantGate(web.AssistantGateAskRequest{Thread: created.ID, Nonce: nonce, Tool: "bash"})
	require.ErrorIs(t, err, web.ErrAssistantGateDenied)
	require.NoError(t, d.StopAssistantTurn(created.ID))
	waitIdle(t, d, created.ID)
	rows, err = d.ListBots()
	require.NoError(t, err)
	require.False(t, rows[1].Running)
	require.False(t, rows[1].ChatRunning)
	require.NoFileExists(t, privateContextPath)
	require.False(t, d.CheckBotToken(p.Env["KONTORA_BOT_TOKEN"]))
	turns, err := store.Turns(created.ID)
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Equal(t, req.Text, turns[0].Text)
	opened, err = d.GetBotChat("scout")
	require.NoError(t, err)
	require.Len(t, opened.Messages, 1)
	require.Equal(t, req.Text, opened.Messages[0].Text)
}

func TestBotChatSubmissionSurvivesFailedTurnAndRestart(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: cfg.Assistant.Agent}}
	failed := errors.New("agent failed after writing to the board")
	spawned := make(chan struct{}, 2)
	spawn := WithTurnSpawner(func(context.Context, TurnParams) (string, error) {
		spawned <- struct{}{}
		return "", failed
	})
	d := h.newDaemon(cfg, spawn)
	d.webToken = "operator-token"
	d.webAddr.Store(new("127.0.0.1:1234"))
	thread, err := d.GetBotChat("scout")
	require.NoError(t, err)
	req := web.BotMessageRequest{Text: "Update the board", SubmissionID: "first", Autonomy: config.AutonomyAuto}
	require.ErrorIs(t, d.PostBotMessage("scout", web.BotMessageRequest{Text: req.Text}), web.ErrInvalidBot)
	require.NoError(t, d.PostBotMessage("scout", req))
	waitIdle(t, d, thread.ID)
	store := d.botChatStore(cfg)
	turns, err := store.Turns(thread.ID)
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Contains(t, turns[0].Error, "pi bot runtime failed")
	require.Len(t, spawned, 1)

	// Lose the in-memory daemon state and even the completion record. Only
	// the admission receipt can prove this turn was already accepted.
	dir, err := store.Dir(thread.ID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "turns.jsonl")))
	restarted := h.newDaemon(cfg, spawn)
	restarted.webToken = "operator-token"
	restarted.webAddr.Store(new("127.0.0.1:1234"))
	req.Autonomy = config.AutonomyRead
	require.NoError(t, restarted.PostBotMessage("scout", req))
	replayed, err := restarted.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, thread.ID, replayed.ID)
	require.Equal(t, 1, replayed.Turns)
	require.Equal(t, req.Text, replayed.Messages[0].Text)
	require.Equal(t, config.AutonomyAuto, replayed.Autonomy, "retry cannot change the prior turn's mode")
	changed := req
	changed.Text = "Another update"
	require.ErrorIs(t, restarted.PostBotMessage("scout", changed), web.ErrBotConflict)
	req.SubmissionID = "second"
	require.NoError(t, restarted.PostBotMessage("scout", req))
	waitIdle(t, restarted, thread.ID)
	opened, err := restarted.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, 2, opened.Turns)
	require.Equal(t, config.AutonomyRead, opened.Autonomy)
	require.Len(t, spawned, 2, "identical text with a new submission ID starts a new turn")
}

func TestBotChatRuntimeEditKeepsTranscript(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	cfg.Agents["claude-bot"] = config.Agent{Binary: "claude", Args: []string{"--model=sonnet"}}
	cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: cfg.Assistant.Agent}}
	stub := &stubTurns{turns: make(chan spawnedTurn, 1), session: piSessionJSONL}
	d := h.newDaemon(cfg, WithTurnSpawner(stub.spawn))
	d.webToken = "operator-token"
	d.webAddr.Store(new("127.0.0.1:1234"))
	chat, err := d.GetBotChat("scout")
	require.NoError(t, err)
	require.NoError(t, d.PostBotMessage("scout", web.BotMessageRequest{Text: "First prompt", SubmissionID: "first"}))
	first := stub.next(t)
	waitIdle(t, d, chat.ID)
	activity, err := d.AssistantActivity(web.AssistantActivityQuery{ID: chat.ID})
	require.NoError(t, err)
	require.NotEmpty(t, activity.Tape.Events)

	next := *cfg
	next.Bots = maps.Clone(cfg.Bots)
	next.Bots["scout"] = config.BotProfile{Name: "Scout", Agent: "claude-bot"}
	d.cfg.Store(&next)
	stub.claudeDir = d.botClaudeDir(&next, chat.ID)
	stub.claudeSession = claudeTextJSONL("Second reply")
	require.NoError(t, d.PostBotMessage("scout", web.BotMessageRequest{Text: "Second prompt", SubmissionID: "second"}))
	second := stub.next(t)
	waitIdle(t, d, chat.ID)
	require.Equal(t, "sonnet", flagValue(second.args, "--model"))
	require.NotEmpty(t, flagValue(second.args, "--session-id"))
	require.NotEqual(t, flagValue(first.args, "--session-id"), flagValue(second.args, "--session-id"))
	require.NotContains(t, second.args, "-r")

	restarted := h.newDaemon(&next)
	reopened, err := restarted.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, chat.ID, reopened.ID)
	require.Equal(t, "claude-bot", reopened.Agent)
	require.Equal(t, 2, reopened.Turns)
	require.Equal(t, "First prompt", reopened.Messages[0].Text)
	combined, err := restarted.AssistantActivity(web.AssistantActivityQuery{ID: chat.ID})
	require.NoError(t, err)
	require.Equal(t, activity.Tape.Events, combined.Tape.Events[:len(activity.Tape.Events)])
	require.Equal(t, "Second reply", combined.Tape.Events[len(combined.Tape.Events)-1].Text)
	detail, err := restarted.BotDetail("scout")
	require.NoError(t, err)
	require.Equal(t, "Second reply", detail.Chat.LatestReply)
}

func TestClaudeBotMCPConfig(t *testing.T) {
	file, err := writeBotChatToolFile(config.AgentKindClaude, map[string]string{
		"KONTORA_BOT_URL": "http://127.0.0.1:1234", "KONTORA_BOT_TOKEN": "scoped-token", "KONTORA_TOKEN": "operator-token",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(file) })
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{"kontora":{"type":"http","url":"http://127.0.0.1:1234/api/bot-mcp","headers":{"Authorization":"Bearer scoped-token"}}}}`, string(data))
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestPiBotExtensionActionContract(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to exercise the Pi bot extension")
	}
	called := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/bot-tool" || r.Header.Get("Authorization") != "Bearer scoped-test" {
			http.Error(w, "unexpected action request", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		called <- string(body)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"operator skipped this action"}`)
	}))
	defer srv.Close()
	file, err := writeBotChatToolFile(config.AgentKindPi, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(file) })
	promptFile, err := writeTempFile("kontora-bot-test-context-*.txt", "private notes")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(promptFile) })
	source, err := os.ReadFile(file)
	require.NoError(t, err)
	quoted, err := json.Marshal(string(source))
	require.NoError(t, err)
	script := `
const assert = (await import('node:assert/strict')).default;
const { default: configure } = await import('data:text/javascript;base64,' + Buffer.from(` + string(quoted) + `).toString('base64'));
let tool, active;
const events = {};
configure({on: (name, fn) => { events[name] = fn }, registerTool: t => { tool = t }, setActiveTools: names => { active = names }});
assert.equal(events.tool_call, undefined);
assert.equal(tool.name, 'kontora_action');
events.session_start();
assert.deepEqual(active, ['kontora_action']);
const original = {role: 'system', content: 'brief'};
const {messages} = events.context_with_system({messages: [original]});
assert.equal(messages[0].sections.kontora_bot_context, 'private notes');
assert.equal(original.sections, undefined);
const result = await tool.execute('id', {name:'ticket.queue', request_id:'req-1', arguments:'{"id":"test-123"}'});
assert.equal(result.isError, true);
assert.match(result.content[0].text, /operator skipped/);
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--input-type=module", "-e", script)
	cmd.Env = []string{"KONTORA_BOT_URL=" + srv.URL, "KONTORA_BOT_TOKEN=scoped-test", "KONTORA_BOT_CONTEXT_FILE=" + promptFile}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	select {
	case body := <-called:
		require.JSONEq(t, `{"name":"ticket.queue","request_id":"req-1","arguments":"{\"id\":\"test-123\"}"}`, body)
	default:
		t.Fatal("Pi did not call the scoped action endpoint")
	}
}
