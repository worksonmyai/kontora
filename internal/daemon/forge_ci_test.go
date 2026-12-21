package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func installForgeCI(t *testing.T, h *testHarness, endpoint string) {
	t.Helper()
	// Permissions are part of the signed-off package, not runtime settings.
	// Pin this test server's ephemeral origin before packing the example.
	source := t.TempDir()
	require.NoError(t, os.CopyFS(source, os.DirFS("../../docs/examples/plugins/forge-ci")))
	entry := filepath.Join(source, "plugin.lua")
	data, err := os.ReadFile(entry)
	require.NoError(t, err)
	data = bytes.Replace(data, []byte("http://127.0.0.1:8081"), []byte(endpoint), 1)
	require.NoError(t, os.WriteFile(entry, data, 0o600))
	archive := filepath.Join(t.TempDir(), "forge-ci.zip")
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	h.cfg.PluginsDir = t.TempDir()
	path, err := packagefs.Install(archive, digest, h.cfg.PluginsDir)
	require.NoError(t, err)
	h.cfg.Plugins = map[string]config.Plugin{"forge": {
		Package: path,
		Grants:  []string{"http:" + endpoint, "state.read", "state.write", "tickets.read", "workflows.read", "runs.read"},
		With:    []byte(fmt.Sprintf(`{"endpoint":%q}`, endpoint)),
	}}
	h.cfg.Web.Enabled = new(false)
}

func TestForgeCI(t *testing.T) {
	h := newHarness(t)
	const id = "tst-forge"
	const link = "https://example.org/build/1"
	sha := eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.RequestURI != "/checks/"+sha {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.RequestURI)
			http.NotFound(w, r)
			return
		}
		status := "passed"
		switch requests.Add(1) {
		case 1:
			time.Sleep(25 * time.Millisecond)
			status = "pending"
		case 2:
			status = "failed"
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name":"compile","status":%q,"url":%q}`, status, link)
	}))
	t.Cleanup(server.Close)
	installForgeCI(t, h, server.URL)
	h.cfg.Pipelines["ci"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "publish",
		Nodes: []config.WorkflowNode{
			{ID: "publish", Type: "agent", Agent: "agent1", Stage: "step1"},
			{ID: "checks", Type: "wait", Mode: "forge/checks", Inputs: []string{"delivery.commit"}, Timeout: config.Duration{Duration: time.Hour}},
			{ID: "inspect", Type: "end", Status: "human_review"},
			{ID: "stop", Type: "end", Status: "paused"},
		},
		Edges: []config.WorkflowEdge{
			conditionTestEdge("publish", "complete", "checks"), conditionTestEdge("publish", "failed", "stop"),
			conditionTestEdge("checks", "pass", "stop"), conditionTestEdge("checks", "timeout", "stop"),
			conditionTestEdge("checks", "fail", "inspect"),
		},
	}}
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	data, err := yaml.Marshal(h.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cfgPath, data, 0o600))
	clock := newWorkflowWaitTestClock()
	start := func() (*Daemon, func()) {
		t.Helper()
		cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), cfgPath)
		require.NoError(t, err)
		d := h.newDaemon(cfg, WithLoadedPlugins(plugins), WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
			report := session.Result{Outcome: "complete", Summary: "Published", Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "Published"}}}
			return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, report)
		}))
		return d, runDaemon(t, d)
	}
	h.writeTicket("tst-unreported.md", h.taskMD("tst-unreported", "open", "ci"))
	path := h.writeTicket(id+".md", h.taskMD(id, "todo", "ci"))
	first, stop := start()
	parked := awaitWorkflowWaitTestTicket(t, h, id, func(tkt *ticket.Ticket) bool {
		w := workflowWait(tkt)
		return w != nil && w.PollCount == 1
	})
	stop()
	wait := workflowWait(parked)
	require.Equal(t, sha, wait.RequiredCommit)
	require.Equal(t, "compile pending "+sha, wait.ProbeSummary, wait.ProbeError)
	require.Len(t, parked.GraphState.Transitions, 1)
	require.Nil(t, parked.GraphState.Transitions[0].Outputs)
	require.EqualValues(t, 1, requests.Load())
	attempts := func(d *Daemon, kind string) []pluginwire.Trace {
		t.Helper()
		page, err := d.PluginHistory(t.Context(), pluginwire.HistoryQuery{Plugin: "forge"})
		require.NoError(t, err)
		var traces []pluginwire.Trace
		for _, row := range page.Attempts {
			if row.Kind != kind {
				continue
			}
			trace, err := d.PluginTrace(t.Context(), row.TraceID)
			require.NoError(t, err)
			data, err := json.Marshal(trace)
			require.NoError(t, err)
			for _, secret := range []string{link, server.URL, sha, "compile pending", "This ticket has no reported"} {
				require.NotContains(t, string(data), secret)
			}
			traces = append(traces, trace)
		}
		return traces
	}
	probes := attempts(first, "probe")
	require.Len(t, probes, 1)
	pending := probes[0]
	require.Equal(t, pluginwire.Pending, pending.Decision)
	require.Equal(t, pluginwire.OK, pending.Outcome)
	require.Equal(t, wait.ID, pending.WaitID)
	require.Equal(t, wait.ExecutionID, pending.ExecutionID)
	require.True(t, pending.NextPoll.Equal(wait.NextPoll))
	require.Contains(t, pending.PhasesMS, "registry_queue")
	require.Contains(t, pending.PhasesMS, "worker_queue")
	require.Contains(t, pending.PhasesMS, "startup")
	var provider pluginwire.HostOperation
	for _, op := range pending.Host {
		if op.Operation == "http" {
			provider = op
		}
	}
	require.Equal(t, 200, provider.HTTPStatus)
	require.GreaterOrEqual(t, provider.DurationMS, 25.0)

	mustGit(t, wait.Worktree, "commit", "--allow-empty", "-m", "Advance checkout")
	require.NotEqual(t, sha, eventTestGit(t, wait.Worktree, "rev-parse", "HEAD"))
	clock.Advance(wait.Poll)
	d, stop := start()
	got := h.waitForStatus(id+".md", ticket.StatusHumanReview, 10*time.Second)
	// Reconciliation invalidates views after removing the journal, under the same lock.
	require.Eventually(t, func() bool {
		workflowEventsMu.Lock()
		defer workflowEventsMu.Unlock()
		return !workflowControlPending(d.config(), id)
	}, 5*time.Second, 10*time.Millisecond)
	requireWorkflowWaitTestIdle(t, d)
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.workflowPluginPolls[id] == nil
	}, 5*time.Second, 10*time.Millisecond, "plugin poll must finish publishing before reading views")
	require.Equal(t, parked.History, got.History)
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, wait.ID, got.GraphState.WaitHistory[0].ID)
	require.Equal(t, wait.Deadline, got.GraphState.WaitHistory[0].Deadline)
	require.Len(t, got.GraphState.Transitions, 2)
	edge := got.GraphState.Transitions[1]
	require.Equal(t, "fail", edge.Port)
	require.Equal(t, &runoutput.Outputs{CI: []runoutput.CIRun{{Name: "compile", Status: "failed", SHA: sha, URL: link}}}, edge.Outputs)
	require.EqualValues(t, 2, requests.Load())

	catalog, err := d.PluginCatalog(t.Context(), id)
	require.NoError(t, err)
	require.Len(t, catalog.Forms, 1)
	require.Equal(t, "forge", catalog.Forms[0].ID)
	require.Len(t, catalog.Forms[0].Fields, 1)
	require.Equal(t, "endpoint", catalog.Forms[0].Fields[0].Name)
	require.Len(t, catalog.Commands, 1)
	require.Equal(t, "forge/refresh", catalog.Commands[0].ID)
	require.Equal(t, "ticket", catalog.Commands[0].Scope)
	require.Empty(t, catalog.Commands[0].Fields)
	view := func(name string, ids ...string) []pluginwire.Component {
		t.Helper()
		model, err := d.PluginView(t.Context(), pluginwire.ViewRequest{
			Board: catalog.Board, Source: "primary", Revision: catalog.Revision, View: "forge/" + name, Tickets: ids,
		})
		require.NoError(t, err)
		return model.Components
	}
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	failed := "compile failed " + sha
	badge := pluginwire.Component{Type: "badge", Ticket: id, Text: failed, Tone: "error"}
	require.Equal(t, []pluginwire.Component{badge}, view("badge", id))
	require.Equal(t, []pluginwire.Component{badge,
		{Type: "link", Label: "Open build", URL: link},
		{Type: "button", Label: "Refresh checks", Command: "forge/refresh", Ticket: id},
	}, view("panel", id))
	require.Equal(t, []pluginwire.Component{{Type: "ticket_list", Tickets: []string{id}, Text: failed, Tone: "error"}}, view("failures"))
	require.EqualValues(t, 2, requests.Load())

	req := pluginwire.CommandRequest{
		Board: catalog.Board, Source: "primary", Revision: catalog.Revision, TargetRevision: catalog.TargetRevision,
		Ticket: id, Command: "forge/refresh", RequestID: "refresh-forge",
	}
	result, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "complete", result.Status, "%v", result.Error)
	passed := "compile passed " + sha
	require.JSONEq(t, fmt.Sprintf(`{"summary":%q}`, passed), string(result.Result))
	replay, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, result, replay)
	require.Equal(t, passed, view("badge", id)[0].Text)
	require.Equal(t, passed, view("panel", id)[0].Text)
	require.Empty(t, view("failures"))
	missing, err := d.PluginCatalog(t.Context(), "tst-unreported")
	require.NoError(t, err)
	req.Ticket, req.TargetRevision, req.RequestID = "tst-unreported", missing.TargetRevision, "no-report"
	refused, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "failed", refused.Status)
	require.Equal(t, &pluginwire.ResourceError{Code: "refused", Message: "This ticket has no reported CI commit"}, refused.Error)
	require.Empty(t, refused.Result)
	d.pluginRuntime.Load().Replace(nil)
	lookup, err := d.PluginRequest(t.Context(), req.RequestID)
	require.NoError(t, err)
	require.Equal(t, refused, lookup)
	replay, err = d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, refused, replay)
	require.EqualValues(t, 3, requests.Load())
	stop()
	probes = attempts(d, "probe")
	require.Len(t, probes, 1, "restart clears earlier attempts")
	require.NotEqual(t, pending.TraceID, probes[0].TraceID)
	require.Equal(t, wait.ID, probes[0].WaitID)
	require.Equal(t, pluginwire.Released, probes[0].Decision)
	require.Equal(t, "fail", probes[0].Port)
	commands := attempts(d, "command")
	require.Len(t, commands, 2, "receipt lookups and replays do not invoke Lua")
	require.Equal(t, "refresh-forge", commands[1].RequestID)
	require.Equal(t, pluginwire.Complete, commands[1].Decision)
	require.Equal(t, pluginwire.Refused, commands[0].Outcome)
	require.Equal(t, pluginwire.Failed, commands[0].Decision)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after, "views and refresh must not rewrite accepted evidence or change workflow state")
}
