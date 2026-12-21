package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func requirePluginResourceResponse(t *testing.T, op string, data json.RawMessage) {
	t.Helper()
	def, ok := pluginwire.LookupResource(op)
	require.True(t, ok, op)
	require.NoError(t, def.ValidateResponse(data), op)
	if data.Kind() == 'n' {
		return
	}
	// Fixtures can omit fields. A daemon response must also include every required field.
	response := reflect.New(def.Response).Interface()
	require.NoError(t, json.Unmarshal(data, response), op)
	encoded, err := json.Marshal(response)
	require.NoError(t, err, op)
	require.JSONEq(t, string(data), string(encoded), op)
}

func readPluginResource(t *testing.T, d *Daemon, op, input string) string {
	t.Helper()
	host := d.pluginHost("reader").(pluginwire.ResourceHost)
	data, err := host.Resource(t.Context(), op, json.RawMessage(input))
	require.NoError(t, err, op)
	requirePluginResourceResponse(t, op, data)
	return string(data)
}

func TestPluginResourceTicketReads(t *testing.T) {
	h := newHarness(t)
	h.cfg.Plugins = map[string]config.Plugin{"reader": {Package: "plugin.lua"}, "old": {Path: "plugin.lua"}}
	d := h.newDaemon(h.cfg)
	doc := strings.Replace(h.taskMD("test-a", "open", "one-stage"), "created:", "deps: [test-b]\ninputs: {publish: false}\ncreated:", 1)
	doc += "\n## Notes\n\n**2026-01-02 · author · abcd**\n\nReady\n"
	seedPluginEventTicket(h, d, "test-a", doc)
	for _, id := range []string{"test-b", "other"} {
		path := h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
		d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	}
	host := d.pluginHost("reader")
	get := func() pluginwire.TicketInfo {
		t.Helper()
		data, err := host.GetTicket(t.Context(), "test-a")
		require.NoError(t, err)
		requirePluginResourceResponse(t, "tickets.get", data)
		var info pluginwire.TicketInfo
		require.NoError(t, json.Unmarshal(data, &info))
		return info
	}
	original := get()
	require.Equal(t, "primary", original.Source)
	require.Equal(t, false, original.Inputs["publish"])
	require.Len(t, original.Deps, 1)
	require.Equal(t, "Test ticket test-b", original.Deps[0].Title)
	require.Len(t, original.Notes, 1)
	require.Equal(t, "Ready", original.Notes[0].Text)
	require.Len(t, original.Revision, 64)
	require.Equal(t, pluginTicketRevision(h.readTask("test-a.md")), original.Revision)
	data, err := host.ListTickets(t.Context(), nil)
	require.NoError(t, err)
	requirePluginResourceResponse(t, "tickets.list", data)
	require.Contains(t, string(data), original.Revision)
	legacy := d.pluginHost("old")
	data, err = legacy.GetTicket(t.Context(), "test-a")
	require.NoError(t, err)
	require.NotContains(t, string(data), `"revision"`)
	_, err = legacy.ListTickets(t.Context(), json.RawMessage(`{"unknown":true}`))
	require.NoError(t, err)
	_, err = host.ListTickets(t.Context(), json.RawMessage(`{"unknown":true}`))
	require.Error(t, err)

	query := func(cursor string) pluginwire.TicketPage {
		t.Helper()
		raw := readPluginResource(t, d, "tickets.query", fmt.Sprintf(`{"source":"primary","text":"test-","column":"open","limit":1,"cursor":%q}`, cursor))
		var result pluginwire.TicketPage
		require.NoError(t, json.Unmarshal([]byte(raw), &result))
		require.Equal(t, 2, result.Total)
		require.Len(t, result.Tickets, 1)
		require.Equal(t, "primary", result.Tickets[0].Source)
		require.NotEmpty(t, result.Tickets[0].Revision)
		return result
	}
	first := query("")
	require.NotEmpty(t, first.Cursor)
	second := query(first.Cursor)
	require.Empty(t, second.Cursor)
	require.NotEqual(t, first.Tickets[0].ID, second.Tickets[0].ID)
	_, err = host.(pluginwire.ResourceHost).Resource(t.Context(), "tickets.query", json.RawMessage(fmt.Sprintf(`{"cursor":%q}`, first.Cursor)))
	require.Error(t, err)

	// The watcher has not observed the external edit yet.
	h.writeTicket("test-a.md", strings.Replace(doc, "created:", "custom: changed\ncreated:", 1))
	changed := get()
	require.Equal(t, original.Body, changed.Body)
	require.NotEqual(t, original.Revision, changed.Revision)
}

func TestPluginResourceReadSource(t *testing.T) {
	d, source, _ := secondaryRefreshFixture(t, map[string]string{
		"same": secondaryDocument("same", "Remote", "history: [{stage: build, invocation_id: remote}]\n"),
	})
	local, err := ticket.ParseBytes([]byte(secondaryDocument("same", "Local", "history: [{stage: build, invocation_id: local}]\n")))
	require.NoError(t, err)
	d.installTicketLocked("same", newTicketState(local, ""))
	primary := readPluginResource(t, d, "tickets.query", `{}`)
	require.Contains(t, primary, `"Local"`)
	require.NotContains(t, primary, `"Remote"`)
	secondary := readPluginResource(t, d, "tickets.query", fmt.Sprintf(`{"source":%q}`, source))
	require.Contains(t, secondary, `"Remote"`)
	require.Contains(t, secondary, `"can_edit":false`)
	require.NotContains(t, secondary, `"Local"`)
	remoteRuns := readPluginResource(t, d, "runs.list", fmt.Sprintf(`{"id":"same","source":%q}`, source))
	require.Contains(t, remoteRuns, `"remote"`)
	require.NotContains(t, remoteRuns, `"local"`)
}

func TestPluginResourceReadValidation(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := d.pluginHost("reader").(pluginwire.ResourceHost)
	for _, tc := range []struct{ op, input, code string }{
		{"runs.activity", `{"id":"t","stage":"../bad","run":0}`, "invalid"},
		{"runs.activity", `{"id":"t","stage":"step","run":0,"source":"remote"}`, "invalid"},
		{"runs.cost", `{"id":"t","source":"remote"}`, "invalid"},
		{"runs.get", `{"id":"t","stage":"step","run":-1}`, "invalid"},
		{"runs.outputs", `{"id":"t","invocation_id":"run","stage":"step"}`, "invalid"},
		{"runs.list", `{"id":"t","source":"unknown"}`, "not_found"},
		{"workflows.waits", `{"id":"missing"}`, "not_found"},
		{"workflows.history", `{"id":"../bad"}`, "invalid"},
		{"workflows.get", `{"id":"t","unknown":true}`, "invalid"},
		{"tickets.query", `{"limit":101}`, "invalid"},
		{"tickets.query", `{"cursor":"bad"}`, "invalid"},
		{"tickets.query", `{"source":"unknown"}`, "not_found"},
		{"tickets.query", `{"source":"unknown","source":"primary"}`, "invalid"},
		{"tickets.query", `{"flags":["bad"]}`, "invalid"},
		{"automations.get", `{"source":"remote","id":"test"}`, "invalid"},
		{"automations.list", `{}`, "unavailable"},
		{"pipelines.list", `null`, "invalid"},
		{"agents.list", `{"environment":true}`, "invalid"},
		{"projects.list", `{} {}`, "invalid"},
	} {
		t.Run(tc.op+"/"+tc.input, func(t *testing.T) {
			data, err := host.Resource(t.Context(), tc.op, json.RawMessage(tc.input))
			require.Empty(t, data)
			var failure *pluginwire.ResourceError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, tc.code, failure.Code)
			require.NotEmpty(t, failure.Message)
			if tc.code == "unavailable" {
				require.Positive(t, failure.RetryAfter)
			}
		})
	}
}

func TestPluginResourceRunAndWorkflowReads(t *testing.T) {
	h := newHarness(t)
	h.cfg.Plugins = map[string]config.Plugin{"reader": {Package: "plugin.lua"}}
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("test.md", `---
id: test
status: paused
stage: verify
history:
  - {stage: build, invocation_id: first}
  - stage: build
    invocation_id: second
    outputs:
      commit: {sha: abc, subject: commit-title}
    wait: {id: wait, command: secret}
graph_state:
  version: 1
  execution_id: exec
  revision: 4
  definition_fingerprint: fingerprint
  wait:
    id: wait
    phase: pending
    command: secret
    output: secret
    log_path: secret
    probe_error: secret
    inputs:
      bindings: [previous.outputs]
      commit: abc
      outputs: {commit: {sha: secret}}
  wake: {output: secret}
  wait_history: [{id: older, command: secret}]
  transitions: [{from: build, port: pass, to: verify, revision: 4}]
  previous_executions:
    - execution_id: prior
      wait: {id: old, command: secret}
      wake: {output: secret}
      wait_history: [{id: oldest, output: secret}]
---
# Test
`)
	d.installTicketLocked("test", newTicketState(h.readTask("test.md"), path))
	logDir := filepath.Join(h.logsDir, "test")
	require.NoError(t, os.MkdirAll(logDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "build.1.events.json"), []byte(`{"version":1,"agent":"claude","events":[{"kind":"tool","tool":"read","input":"secret","result":"secret"}]}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "build.log"), []byte("secret"), 0o600))
	data, err := d.pluginHost("reader").GetTicket(t.Context(), "test")
	require.NoError(t, err)
	require.NotContains(t, string(data), "history")
	require.NotContains(t, string(data), "graph_execution")
	const id = `{"id":"test"}`
	require.JSONEq(t, `null`, readPluginResource(t, d, "runs.outputs", `{"id":"test","invocation_id":"first"}`))
	for _, tc := range []struct{ op, input, want string }{
		{"runs.list", id, `"invocation_id":"first"`},
		{"runs.get", `{"id":"test","stage":"build","run":1}`, `"invocation_id":"second"`},
		{"runs.outputs", `{"id":"test","invocation_id":"second"}`, `"subject":"commit-title"`},
		{"runs.activity", `{"id":"test","invocation_id":"second"}`, `"tool":"read"`},
		{"runs.activity", `{"id":"test","stage":"build","run":0}`, `"source":"log"`},
		{"runs.cost", id, `"tracked_runs":2`},
		{"workflows.get", id, `"current_node":"verify"`},
		{"workflows.waits", id, `"id":"older"`},
		{"workflows.history", id, `"from":"build"`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			raw := readPluginResource(t, d, tc.op, tc.input)
			require.Contains(t, raw, tc.want)
			require.NotContains(t, raw, "secret")
			if strings.HasPrefix(tc.op, "workflows.") {
				require.Contains(t, raw, pluginTicketRevision(h.readTask("test.md")))
				if tc.op != "workflows.history" {
					require.Contains(t, raw, `"commit":"abc"`)
				}
			}
		})
	}
}

func TestPluginResourceEmptyWorkflow(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, "plain", h.taskMD("plain", "open", "one-stage"))
	seedPluginEventTicket(h, d, "graph", `---
id: graph
status: paused
graph_state: {version: 1, execution_id: exec, revision: 1}
---
# Graph
`)
	for _, tc := range []struct{ id, op, extra string }{
		{"plain", "workflows.get", ""},
		{"plain", "workflows.waits", ""},
		{"plain", "workflows.history", ""},
		{"graph", "workflows.waits", `,"execution_id":"exec","wait":null,"wait_history":[]`},
		{"graph", "workflows.history", `,"execution_id":"exec","transitions":null,"overrides":null,"previous_executions":null`},
	} {
		t.Run(tc.id+"/"+tc.op, func(t *testing.T) {
			rev := pluginTicketRevision(h.readTask(tc.id + ".md"))
			want := fmt.Sprintf(`{"id":%q,"source":"primary","revision":%q%s}`, tc.id, rev, tc.extra)
			got := readPluginResource(t, d, tc.op, fmt.Sprintf(`{"id":%q}`, tc.id))
			require.JSONEq(t, want, got)
		})
	}
}

func TestPluginResourceConfigReads(t *testing.T) {
	h := newHarness(t)
	h.cfg.Environment = map[string]string{"TOKEN": "secret"}
	h.cfg.Projects = map[string]config.Project{"demo": {Path: h.repoDir}}
	h.cfg.Agents["agent1"] = config.Agent{Binary: "secret", Args: []string{"secret"}, Environment: h.cfg.Environment}
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Nodes: []config.WorkflowNode{{ID: "check", Type: "check", Command: "secret"}}}}
	d := h.newDaemon(h.cfg)
	for op, name := range map[string]string{"projects.list": "demo", "agents.list": "agent1", "pipelines.list": "graph"} {
		raw := readPluginResource(t, d, op, `{}`)
		require.Contains(t, raw, `"name":"`+name+`"`)
		require.NotContains(t, raw, "secret")
		if op == "pipelines.list" {
			require.Contains(t, raw, `"inputs":null`)
		}
	}
}

func TestPluginResourceAutomationReads(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	run, err := d.RunAutomation(def.ID, "request", json.RawMessage(`{"private":"secret"}`))
	require.NoError(t, err)
	for _, op := range []string{"automations.list", "automations.get", "automations.history"} {
		input := fmt.Sprintf(`{"id":%q}`, def.ID)
		if op == "automations.list" {
			input = `{}`
		}
		raw := readPluginResource(t, d, op, input)
		require.Contains(t, raw, def.ID)
		require.Contains(t, raw, `"revision":"`)
		require.NotContains(t, raw, def.Prompt)
		require.NotContains(t, raw, "secret")
		if op == "automations.history" {
			require.Contains(t, raw, run.InvocationID)
		}
	}
}
