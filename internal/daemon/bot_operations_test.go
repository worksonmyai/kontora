package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotBoardToolHelpExamples(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var d *Daemon // preparing should neither read nor write daemon state
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(botBoardToolHelp()), "\n") {
		name, raw, ok := strings.Cut(line, " ")
		require.True(t, ok)
		require.False(t, seen[name])
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			action, err := d.prepareBotBoardAction(name, json.RawMessage(raw))
			require.NoError(t, err)
			_, err = action.apply(ctx, "request")
			require.ErrorIs(t, err, context.Canceled)
		})
	}
	require.Len(t, seen, len(botBoardTools))
	get, err := d.prepareBotBoardAction("ticket.get", json.RawMessage(botTicketExample))
	require.NoError(t, err)
	require.True(t, get.read)
	require.Equal(t, "kon-abcd", get.ticketID)
	queue, err := d.prepareBotBoardAction("ticket.queue", json.RawMessage(botTicketExample))
	require.NoError(t, err)
	require.False(t, queue.read)
	require.Equal(t, "kon-abcd", queue.ticketID)
}

func TestBotBoardStrictArgs(t *testing.T) {
	id := `{"id":"kon-abcd"`
	for _, tc := range []struct{ name, raw string }{
		{"ticket.queue", `null`},
		{"ticket.queue", `[]`},
		{"ticket.queue", `{}`},
		{"ticket.queue", `{"ID":"kon-abcd"}`},
		{"ticket.queue", `{"id":"../outside"}`},
		{"ticket.queue", id + `,"id":"kon-efgh"}`},
		{"ticket.queue", id + `,"source":"remote"}`},
		{"ticket.queue", id + `} {}`},
		{"ticket.queue", id + `,"request_id":"shadow"}`},
		{"ticket.note", id + `,"text":"note","author":"someone else"}`},
		{"ticket.edit", id + `,"path":null,"agent":"pi"}`},
		{"ticket.edit", id + `,"body":"a","description":"b"}`},
		{"ticket.schedule", id + `,"scheduled_at":"2035-01-02T09:00:00Z","clear":true}`},
		{"ticket.add-dependency", id + `,"related":["kon-efgh","kon-ijkl"]}`},
		{"ticket.set-child-order", id + `}`},
		{"ticket.react", id + `,"note_id":"note","emoji":"👍"}`},
		{"ticket.archived", `{"offset":-1}`},
		{"ticket.lookup", `{"mode":"refs","refs":[]}`},
		{"ticket.query", `{"view":"desktop","windows":[{"column":"open","limit":-1}]}`},
		{"workflow.restart-from", id + `,"node":"review"}`},
		{"workflow.release", id + `,"execution_id":"execution","wait_id":"wait","reason":"approved"}`},
		{"workflow.release", id + `,"execution_id":"execution","wait_id":"wait","revision":1,"reason":"approved","operator":"alice"}`},
		{"workflow.release", id + `,"execution_id":"execution","wait_id":"wait","revision":1,"reason":"approved","request_id":"shadow"}`},
		{"workflow.deployment-release", `{}`},
		{"automation.create", `{"key":"daily-check",` + strings.Replace(botAutomationDef, `"name":`, `"unattended":true,"name":`, 1) + `}`},
		{"automation.edit", `{` + botAutomationID + `,"revision":1,` + strings.Replace(botAutomationDef, `"name":`, `"unattended":false,"name":`, 1) + `}`},
		{"automation.create", `{"key":"daily-check",` + strings.Replace(botAutomationDef, `"name":`, `"on":[{"event":"ticket.created","unexpected":"x"}],"name":`, 1) + `}`},
		{"automation.edit", `{` + botAutomationID + `,"revision":0,` + botAutomationDef + `}`},
		{"automation.stop", botAutomationExample},
		{"automation.patches", `{"unattended":true}`},
		{"settings.update", `{"theme":"dark","web.token":"secret"}`},
		{"settings.update", `{"theme":"dark","bots":{}}`},
		{"settings.get", `{"raw":true}`},
		{"terminal.write", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d *Daemon
			_, err := d.prepareBotBoardAction(tc.name, json.RawMessage(tc.raw))
			require.ErrorIs(t, err, web.ErrInvalidBot, "%s", tc.raw)
		})
	}
}

func TestBotBoardTicketAndSettings(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{}))
	apply := func(name string, args any) any {
		t.Helper()
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		action, err := d.prepareBotBoardAction(name, raw)
		require.NoError(t, err)
		value, err := action.apply(t.Context(), "request")
		require.NoError(t, err)
		return value
	}
	created := apply("ticket.create", web.CreateTicketRequest{Title: "Bot handoff", Path: h.repoDir, Status: "open"}).(web.TicketInfo)
	require.NotEmpty(t, created.ID)
	apply("ticket.edit", map[string]string{"id": created.ID, "description": "Board work"})
	apply("ticket.note", map[string]string{"id": created.ID, "text": "Ready"})
	args := map[string]string{"id": created.ID}
	apply("ticket.queue", args)
	updated := apply("ticket.get", args).(web.TicketInfo)
	require.Equal(t, "todo", updated.Status)
	require.Equal(t, "Board work", strings.TrimSpace(*updated.Description))
	require.Len(t, updated.Notes, 1)
	require.Equal(t, "bot", updated.Notes[0].Author)

	snapshot := apply("settings.update", map[string]string{"theme": "dark"}).(web.ThemeSnapshot)
	settings := apply("settings.get", struct{}{}).(botSettingsView)
	require.Equal(t, snapshot.Preference, settings.Theme)
	require.Equal(t, "dark", settings.Theme)
}

func TestBotBoardDurableRequests(t *testing.T) {
	t.Run("automation", func(t *testing.T) {
		h, d, first, _ := automationFixture(t)
		def := botAutomationDefinition{Name: "Second", Prompt: "Inspect work", Path: h.repoDir, Agent: "agent1", Schedule: "1m"}
		raw, err := json.Marshal(botAutomationCreateArgs{Key: "second", Definition: &def})
		require.NoError(t, err)
		create, err := d.prepareBotBoardAction("automation.create", raw)
		require.NoError(t, err)
		created, err := create.apply(t.Context(), "create-receipt")
		require.NoError(t, err)
		replayed, err := create.apply(t.Context(), "create-receipt")
		require.NoError(t, err)
		second := created.(automation.Definition).ID
		require.Equal(t, second, replayed.(automation.Definition).ID)
		require.False(t, created.(automation.Definition).Unattended)

		root, err := d.RunAutomation(first.ID, "ancestor", nil)
		require.NoError(t, err)
		ctx := withBotTriggerChain(t.Context(), root)
		run, err := d.prepareBotBoardAction("automation.run", json.RawMessage(`{"id":"`+second+`","input":{"optional":null}}`))
		require.NoError(t, err)
		result, err := run.apply(ctx, "run-receipt")
		require.NoError(t, err)
		got := result.(automation.Run)
		require.Equal(t, []string{first.ID}, got.TriggerChain)
		require.JSONEq(t, `{"optional":null}`, string(got.Input))
		replayed, err = run.apply(ctx, "run-receipt")
		require.NoError(t, err)
		require.Equal(t, got.N, replayed.(automation.Run).N)
	})
	t.Run("workflow release", func(t *testing.T) {
		f := workflowEventFixture(t, "human", true)
		f.d.events.Seed(f.tkt.ID, string(f.tkt.Status))
		out := capturePluginEvents(t, f.d)
		s := f.tkt.GraphState
		raw, err := json.Marshal(botWorkflowReleaseArgs{ID: f.tkt.ID, ExecutionID: s.ExecutionID, WaitID: s.Wait.ID, Revision: &s.Revision, Reason: "Approved"})
		require.NoError(t, err)
		action, err := f.d.prepareBotBoardAction("workflow.release", raw)
		require.NoError(t, err)
		id := "aut-0123456789abcdef0123456789abcdef"
		ctx := withBotTriggerChain(t.Context(), automation.Run{AutomationID: id})
		result, err := action.apply(ctx, "release-receipt")
		require.NoError(t, err)
		receipt := result.(*ticket.WorkflowReceipt)
		require.Equal(t, "release-receipt", receipt.RequestID)
		require.Equal(t, "bot", receipt.Operator)
		changed := receivePluginEvent(t, out, "workflow release")
		require.Equal(t, event.StatusChanged, changed.Kind)
		require.Equal(t, []string{id}, changed.TriggerChain)
		replayed, err := action.apply(ctx, "release-receipt")
		require.NoError(t, err)
		require.Equal(t, receipt.ID, replayed.(*ticket.WorkflowReceipt).ID)
	})
}

func TestBotBoardCannotTransferOrResumeUnattendedGrant(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{agent1Binary: "pi", extra: `bots:
  scout: {name: Scout, agent: agent1}
  other: {name: Other, agent: agent1}
`}))
	t.Cleanup(d.startAutomations(h.tasksDir))
	require.NoError(t, d.automationErr)
	granted, err := d.CreateAutomation("operator-receipt", "trusted", automation.Spec{
		Name: "Trusted", Prompt: "Reviewed prompt", Path: h.repoDir, Agent: "agent1", Schedule: "1m",
		Enabled: true, BotID: "scout", Unattended: true,
	})
	require.NoError(t, err)

	apply := func(name string, args any) (any, error) {
		t.Helper()
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		action, err := d.prepareBotBoardAction(name, raw)
		require.NoError(t, err)
		return action.apply(t.Context(), "request")
	}
	// Try to reattach the definition without specifying the grant field, and
	// try to replace its prompt while retaining the same attachment.
	for _, botID := range []string{"other", "scout"} {
		_, err := apply("automation.edit", map[string]any{"id": granted.ID, "revision": granted.Revision, "definition": map[string]any{
			"name": "Replacement", "prompt": "Unreviewed prompt", "path": h.repoDir, "agent": "agent1",
			"schedule": "1m", "enabled": true, "bot_id": botID,
		}})
		require.ErrorIs(t, err, automation.ErrConflict)
	}
	paused, err := apply("automation.pause", map[string]any{"id": granted.ID, "revision": granted.Revision})
	require.NoError(t, err)
	row := paused.(automation.Definition)
	require.False(t, row.Enabled)
	require.True(t, row.Unattended, "pausing must not rewrite the operator's grant")
	require.Equal(t, "scout", row.BotID)
	require.Equal(t, granted.Prompt, row.Prompt)
	_, err = apply("automation.resume", map[string]any{"id": row.ID, "revision": row.Revision})
	require.ErrorIs(t, err, automation.ErrConflict)
}
