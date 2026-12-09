package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotTicketCreateDefaultIsInApprovedArguments(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"missing path", `{"title":"New ticket"}`, `{"title":"New ticket","path":"/repo"}`},
		{"explicit path", `{"title":"New ticket","path":"/other"}`, `{"title":"New ticket","path":"/other"}`},
		{"empty path", `{"title":"New ticket","path":""}`, `{"title":"New ticket","path":"/repo"}`},
		{"ambiguous path", `{"title":"New ticket","path":"/one","path":"/two"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := botTicketCreateDefaults([]byte(tc.input), "/repo")
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(args))
		})
	}
}

func TestBotChatApprovalAndActionReceipts(t *testing.T) {
	h := newHarness(t)
	cfg := h.defaultConfig("pi", "claude")
	cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: "agent1"}, "scribe": {Name: "Scribe", Agent: "agent2"}}
	d := h.newDaemon(cfg)
	d.webToken = "operator-token"
	d.webAddr.Store(new("127.0.0.1:8943"))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	info, err := d.CreateBotThread("scout", web.CreateAssistantThreadRequest{})
	require.NoError(t, err)
	require.False(t, d.AssistantConfig().Enabled)
	require.ErrorIs(t, d.PostBotMessage("scribe", info.ID, web.AssistantMessageRequest{Text: "wrong bot"}), web.ErrAssistantNotFound)
	thread, err := d.assistantThreadStore(cfg, info.ID).Load(info.ID)
	require.NoError(t, err)
	thread.Turns = 1
	require.NoError(t, d.assistant.claim(info.ID, "current-nonce", cancel))
	t.Cleanup(func() { d.assistant.release(info.ID) })
	env, err := d.botChatEnv(ctx, cfg, thread, "current-nonce")
	require.NoError(t, err)
	require.Empty(t, env["KONTORA_TOKEN"])
	capability := env["KONTORA_BOT_TOKEN"]
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Review this ticket", Path: h.repoDir, Pipeline: "one-stage", Status: "open"})
	require.NoError(t, err)

	tool := func(name, requestID, args string) (any, error) {
		callCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		return d.UseBotTool(callCtx, capability, web.BotToolRequest{Name: name, RequestID: requestID, Arguments: args})
	}
	approve := func(name, requestID, args string, before func(assistant.Pending)) any {
		t.Helper()
		callCtx, stop := context.WithCancel(ctx)
		defer stop()
		type result struct {
			value any
			err   error
		}
		done := make(chan result, 1)
		go func() {
			value, err := d.UseBotTool(callCtx, capability, web.BotToolRequest{Name: name, RequestID: requestID, Arguments: args})
			done <- result{value, err}
		}()
		require.Eventually(t, func() bool {
			_, ok := d.assistant.gate.Pending(thread.ID)
			return ok
		}, time.Second, time.Millisecond)
		pending, ok := d.assistant.gate.Pending(thread.ID)
		require.True(t, ok)
		require.Equal(t, name, pending.Tool)
		require.Equal(t, args, pending.Arg)
		if before != nil {
			before(pending)
		}
		require.NoError(t, d.ResolveAssistantGate(pending.ID, true))
		select {
		case result := <-done:
			require.NoError(t, result.err)
			return result.value
		case <-time.After(time.Second):
			t.Fatal("approved action did not finish")
			return nil
		}
	}
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, d.webToken, nil, "test", d.log)
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	client := &http.Client{Timeout: 5 * time.Second}

	args := fmt.Sprintf(`{"id":%q}`, created.ID)
	approve("ticket.queue", "queue-once", args, func(pending assistant.Pending) {
		row, err := d.GetTicket(created.ID)
		require.NoError(t, err)
		require.Equal(t, "open", row.Status)
		for _, path := range []string{"/api/assistant/gate/" + pending.ID, "/api/config/raw", "/ws/terminal/" + created.ID} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+srv.Addr()+path, strings.NewReader(`{"decision":"approve"}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+capability)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusForbidden, resp.StatusCode, path)
		}
	})
	changed, err := d.GetTicket(created.ID)
	require.NoError(t, err)
	require.Equal(t, "todo", changed.Status)
	require.Len(t, changed.BotActions, 1)
	require.Equal(t, thread.ID, changed.BotActions[0].Source.ThreadID)
	_, err = tool("ticket.queue", "queue-once", `{"id":"other-ticket"}`)
	require.ErrorIs(t, err, web.ErrBotConflict)

	createArgs := fmt.Sprintf(`{"title":"New child task","path":%q,"pipeline":"one-stage"}`, h.repoDir)
	approve("ticket.create", "create-once", createArgs, nil)
	_, err = tool("ticket.create", "create-once", createArgs)
	require.NoError(t, err)
	require.Len(t, d.ListTickets(web.ListTicketsOptions{}), 2)

	approve("memory.write", "remember", `{"expected":0,"text":"Queue the oldest task first"}`, nil)
	state, err := d.bots().Load("scout")
	require.NoError(t, err)
	require.Equal(t, thread.ID, state.Current().Source.ThreadID)
	require.Equal(t, "Queue the oldest task first", state.Current().Text)
	require.NoError(t, d.UndoBotMemory("scout", 1, 0))

	thread.Autonomy = config.AutonomyRead
	env, err = d.botChatEnv(ctx, cfg, thread, "current-nonce")
	require.NoError(t, err)
	capability = env["KONTORA_BOT_TOKEN"]
	_, err = tool("ticket.get", "read-ticket", args)
	require.NoError(t, err)
	_, err = tool("ticket.delete", "read-delete", args)
	require.ErrorIs(t, err, web.ErrBotActionDenied)

	thread.Autonomy = config.AutonomyAuto
	env, err = d.botChatEnv(ctx, cfg, thread, "current-nonce")
	require.NoError(t, err)
	capability = env["KONTORA_BOT_TOKEN"]
	_, err = tool("ticket.summary", "auto-summary", fmt.Sprintf(`{"id":%q,"text":"Ready for review"}`, created.ID))
	require.NoError(t, err)
	require.NoError(t, d.AddNote(created.ID, web.AddNoteRequest{Text: "Review note"}))
	row, err := d.GetTicket(created.ID)
	require.NoError(t, err)
	require.Len(t, row.Notes, 1)
	_, err = tool("ticket.react", "react-once", fmt.Sprintf(`{"id":%q,"note_id":%q,"emoji":"👍","on":true}`, created.ID, row.Notes[0].ID))
	require.NoError(t, err)
	row, err = d.GetTicket(created.ID)
	require.NoError(t, err)
	require.Equal(t, []web.ReactionInfo{{Emoji: "👍", Actors: []string{"bot:scout"}}}, row.Notes[0].Reactions)
	approve("ticket.delete", "auto-delete", args, func(pending assistant.Pending) {
		_, err := d.GetTicket(created.ID)
		require.NoError(t, err)
		require.Equal(t, assistant.DecisionDelete, pending.Kind)
	})
	_, err = d.GetTicket(created.ID)
	require.ErrorIs(t, err, web.ErrTicketNotFound)
	cancel()
	require.False(t, d.CheckBotToken(capability))
}

func TestCanceledBotApprovalDoesNotLeaveAQueuedCall(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.defaultConfig("pi", "claude"))
	threadID := "bot-thread"
	firstID, first := d.assistant.gate.Park(assistant.Call{ThreadID: threadID, Tool: "first"})
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, d.approveBotAction(canceled, botCapability{source: bot.Source{ThreadID: threadID}}, "canceled", `{}`, assistant.DecisionWrite), context.Canceled)
	lastID, last := d.assistant.gate.Park(assistant.Call{ThreadID: threadID, Tool: "last"})
	require.False(t, d.assistant.gate.Resolve(lastID, true), "operator decisions cannot skip a visible approval")
	require.True(t, d.assistant.gate.Resolve(firstID, true))
	require.True(t, <-first)
	pending, ok := d.assistant.gate.Pending(threadID)
	require.True(t, ok)
	require.Equal(t, lastID, pending.ID, "the canceled approval must not become visible")
	require.True(t, d.assistant.gate.Resolve(lastID, true))
	require.True(t, <-last)
}

func TestUnattendedWriteRechecksAuthorizationAfterWaitingForMutation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		edit   func(*automation.Spec)
	}{
		{"ticket write loses definition revision", "ticket.summary", func(s *automation.Spec) { s.Prompt = "Reviewed replacement prompt" }},
		{"config write loses grant", "settings.update", func(s *automation.Spec) { s.Unattended = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			content := h.yaml(configOpts{agent1Binary: "pi", extra: `bots:
  scout: {name: Scout, agent: agent1}
`})
			d := h.newDaemonWithConfig(t, strings.Replace(content, "web:\n", "web:\n  token: operator-token\n", 1))
			_, err := d.prepareStartup(d.config())
			require.NoError(t, err)
			t.Cleanup(d.startAutomations(h.tasksDir))
			require.NoError(t, d.automationErr)
			d.webAddr.Store(new("127.0.0.1:8943"))
			definition, err := d.CreateAutomation("operator-create", "trusted", automation.Spec{
				Name: "Trusted", Prompt: "Reviewed prompt", Path: h.repoDir, Agent: "agent1", Schedule: "1m", BotID: "scout", Unattended: true,
			})
			require.NoError(t, err)
			run, err := d.RunAutomation(definition.ID, "report", nil)
			require.NoError(t, err)
			run, err = d.automationStore.UpdateRun(run.AutomationID, run.N, func(r *automation.Run) error {
				r.Phase = "preparing"
				return nil
			})
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			env, err := d.botRunEnv(ctx, run)
			require.NoError(t, err)
			capability, err := d.botCapability(env["KONTORA_BOT_TOKEN"])
			require.NoError(t, err)
			require.NoError(t, d.checkBotCapability(capability, true))
			created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Protected ticket", Path: h.repoDir, Status: "open"})
			require.NoError(t, err)
			args := `{"theme":"dark"}`
			if tc.action == "ticket.summary" {
				args = fmt.Sprintf(`{"id":%q,"text":"must not be saved"}`, created.ID)
			} else {
				// An authorized save must not deadlock when its own reload takes automationMu.
				_, err := d.UseBotTool(ctx, env["KONTORA_BOT_TOKEN"], web.BotToolRequest{Name: tc.action, RequestID: "allowed", Arguments: `{"theme":"light"}`})
				require.NoError(t, err)
				require.Equal(t, "light", d.config().Web.ThemePreference())
			}
			prepared, err := d.prepareBotBoardAction(tc.action, []byte(args))
			require.NoError(t, err)
			apply := prepared.apply
			entered := make(chan struct{})
			prepared.apply = func(ctx context.Context, requestID string) (any, error) {
				close(entered) // All action-level checks passed; the mutator must now wait.
				return apply(ctx, requestID)
			}
			result := make(chan error, 1)
			reloadWhileLocked := func() error {
				go func() {
					_, err := d.applyBotAction(ctx, capability, web.BotToolRequest{Name: tc.action, RequestID: "blocked", Arguments: args}, []byte(args), prepared, true)
					result <- err
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					return ctx.Err()
				}
				next := *d.config()
				next.Automations = maps.Clone(next.Automations)
				spec := definition.Spec
				tc.edit(&spec)
				next.Automations[definition.Key] = spec
				return d.applyReloadConfig(&next)
			}
			if tc.action == "ticket.summary" {
				require.NoError(t, ticket.WithOfflineWrite(h.tasksDir, reloadWhileLocked))
			} else {
				err := func() error {
					d.configMutationMu.Lock()
					defer d.configMutationMu.Unlock()
					return reloadWhileLocked()
				}()
				require.NoError(t, err)
			}
			select {
			case err := <-result:
				require.ErrorIs(t, err, web.ErrBotActionDenied)
			case <-ctx.Done():
				t.Fatal("the queued action did not return after releasing the mutation lock")
			}
			row, err := d.GetTicket(created.ID)
			require.NoError(t, err)
			require.Empty(t, row.Summary)
			require.NotEqual(t, "dark", d.config().Web.ThemePreference())
			state, err := d.bots().Load("scout")
			require.NoError(t, err)
			require.NotEmpty(t, state.Receipts)
			require.Equal(t, "refused", state.Receipts[len(state.Receipts)-1].Outcome)
		})
	}
}

func TestBotAutomationGrantAndRetainedQuestion(t *testing.T) {
	for _, policy := range []string{"enabled", "disabled", "revoked"} {
		t.Run(policy, func(t *testing.T) {
			h, d, def, cfg := frozenAutomationFixture(t, "repo")
			cfg.Agents["bot-pi"] = config.Agent{Binary: "pi"}
			cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: "bot-pi"}, "scribe": {Name: "Scribe", Agent: "bot-pi"}}
			d.webToken = "operator-token"
			d.webAddr.Store(new("127.0.0.1:8943"))
			spec := def.Spec
			spec.BotID, spec.Unattended = "scout", policy != "disabled"
			cfg.Automations[def.Key] = spec
			require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
			created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Review this ticket", Path: h.repoDir, Pipeline: "one-stage", Status: "open"})
			require.NoError(t, err)
			run, err := d.RunAutomation(def.ID, "report-once", nil)
			require.NoError(t, err)
			d.runner = func(ctx context.Context, p RunnerParams) (process.Result, error) {
				tool := func(name, requestID, args string) (any, error) {
					return d.UseBotTool(ctx, p.Env["KONTORA_BOT_TOKEN"], web.BotToolRequest{Name: name, RequestID: requestID, Arguments: args})
				}
				if policy == "revoked" {
					spec.Unattended = false
					require.NoError(t, d.automationStore.Reconcile(map[string]automation.Spec{def.Key: spec}, time.Now()))
				}
				_, err := tool("ticket.queue", "queue", fmt.Sprintf(`{"id":%q}`, created.ID))
				if policy == "enabled" {
					require.NoError(t, err)
					row, err := d.GetTicket(created.ID)
					require.NoError(t, err)
					require.Equal(t, "todo", row.Status)
					require.Len(t, row.BotActions, 1)
					require.Equal(t, run.N, row.BotActions[0].Source.Run)
				} else {
					require.ErrorIs(t, err, web.ErrBotActionDenied)
					row, err := d.GetTicket(created.ID)
					require.NoError(t, err)
					require.Equal(t, "open", row.Status)
				}
				_, err = tool("memory.write", "memory", `{"expected":0,"text":"forbidden"}`)
				require.ErrorIs(t, err, web.ErrBotActionDenied)
				_, err = tool("question.submit", "question", `{"text":"Which report should I prioritize?"}`)
				require.NoError(t, err)
				detail, err := d.BotDetail("scout")
				require.NoError(t, err)
				require.Empty(t, detail.Questions)
				return process.Result{Termination: process.TerminationProcessGroupGone}, os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(`{"outcome":"complete","summary":"First report result"}`), 0o600)
			}
			require.True(t, automationTakeJob(t, d).run(t.Context()))
			require.NoError(t, d.automationStore.Reconcile(nil, time.Now()))
			followupTicket, err := d.CreateTicket(web.CreateTicketRequest{Title: "Follow up on the report", Path: h.repoDir, Pipeline: "one-stage", Status: "open"})
			require.NoError(t, err)
			queueArgs := fmt.Sprintf(`{"id":%q}`, followupTicket.ID)
			prompts := make(chan string, 1)
			queueResult := make(chan error, 1)
			stub := &stubTurns{turns: make(chan spawnedTurn, 1), before: func(ctx context.Context, p TurnParams) {
				data, err := os.ReadFile(p.Env["KONTORA_BOT_CONTEXT_FILE"])
				if err != nil {
					prompts <- err.Error()
					return
				}
				prompts <- string(data)
				_, err = d.UseBotTool(ctx, p.Env["KONTORA_BOT_TOKEN"], web.BotToolRequest{Name: "ticket.queue", RequestID: "followup-queue", Arguments: queueArgs})
				queueResult <- err
			}, fail: func(TurnParams) error { return fmt.Errorf("agent failed after queueing ticket") }}
			d.turnSpawner = stub.spawn
			_, err = d.PrepareBotFollowup("scribe", def.ID, run.N, "The first report")
			require.ErrorIs(t, err, web.ErrBotNotFound)
			thread, err := d.PrepareBotFollowup("scout", def.ID, run.N, "The first report")
			require.NoError(t, err)
			duplicate, err := d.PrepareBotFollowup("scout", def.ID, run.N, "The first report")
			require.NoError(t, err)
			require.Equal(t, thread.ID, duplicate.ID)
			require.NotEmpty(t, thread.AnswerSubmissionID)
			require.Equal(t, thread.AnswerSubmissionID, duplicate.AnswerSubmissionID)
			require.Empty(t, stub.turns)
			answer := web.AssistantMessageRequest{Text: "The first report", SubmissionID: thread.AnswerSubmissionID}
			wrongID := answer
			wrongID.SubmissionID = "other"
			require.ErrorIs(t, d.PostBotMessage("scout", thread.ID, wrongID), web.ErrBotConflict)
			require.NoError(t, d.PostBotMessage("scout", thread.ID, answer))
			t.Cleanup(func() { _ = d.StopAssistantTurn(thread.ID) })
			require.Eventually(t, func() bool {
				_, ok := d.assistant.gate.Pending(thread.ID)
				return ok
			}, 5*time.Second, time.Millisecond)
			require.NoError(t, d.PostBotMessage("scout", thread.ID, answer), "retry while approval is pending")
			activity, err := d.AssistantActivity(web.AssistantActivityQuery{ID: thread.ID})
			require.NoError(t, err)
			require.Equal(t, map[string]int{answer.SubmissionID: 1}, activity.Submissions)
			require.Empty(t, activity.Messages, "admission is visible before a completion record")
			prompt := <-prompts
			require.Contains(t, prompt, "First report result")
			require.Contains(t, prompt, fmt.Sprintf("/api/automations/%s/runs/%d/log", def.ID, run.N))
			row, err := d.GetTicket(followupTicket.ID)
			require.NoError(t, err)
			require.Equal(t, "open", row.Status)
			pending, ok := d.assistant.gate.Pending(thread.ID)
			require.True(t, ok)
			require.Equal(t, "ticket.queue", pending.Tool)
			require.Equal(t, queueArgs, pending.Arg)
			require.NoError(t, d.ResolveAssistantGate(pending.ID, true))
			stub.next(t)
			require.NoError(t, <-queueResult)
			waitIdle(t, d, thread.ID)
			row, err = d.GetTicket(followupTicket.ID)
			require.NoError(t, err)
			require.Equal(t, "todo", row.Status)
			require.Len(t, row.BotActions, 1)
			require.Equal(t, thread.ID, row.BotActions[0].Source.ThreadID)
			require.EqualValues(t, 1, row.BotActions[0].Source.Turn)
			require.Empty(t, row.BotActions[0].Source.AutomationID)
			opened, err := d.GetBotThread("scout", thread.ID)
			require.NoError(t, err)
			require.Empty(t, opened.AnswerSubmissionID)
			require.Len(t, opened.Messages, 1)
			require.Contains(t, opened.Messages[0].Error, "pi bot runtime failed")
			require.NoError(t, d.PostBotMessage("scout", thread.ID, answer), "retry after write and agent failure")
			require.False(t, d.assistant.isRunning(thread.ID))
			require.Empty(t, stub.turns)
			later := &stubTurns{turns: make(chan spawnedTurn, 1)}
			d.turnSpawner = later.spawn
			require.NoError(t, d.PostBotMessage("scout", thread.ID, wrongID), "same text with a new submission ID is a later turn")
			later.next(t)
			waitIdle(t, d, thread.ID)
			detail, err := d.BotDetail("scout")
			require.NoError(t, err)
			require.Empty(t, detail.Memory)
			require.Len(t, detail.Runs, 1)
			require.Equal(t, "terminal", detail.Runs[0].Phase)
			require.Len(t, detail.Questions, 1)
			require.Equal(t, thread.ID, detail.Questions[0].ThreadID)
			require.Equal(t, "The first report", detail.Questions[0].Answer)
		})
	}
}
