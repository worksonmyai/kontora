package cli

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowReleaseFlags(t *testing.T) {
	for _, tc := range []struct {
		name, execution, wait, revision, request, reason string
		fail                                             bool
	}{
		{"complete", "exec", "wait", "7", "request", "Approved", false},
		{"zero revision", "exec", "wait", "0", "request", "Approved", false},
		{"missing execution", "", "wait", "7", "request", "Approved", true},
		{"missing wait", "exec", "", "7", "request", "Approved", true},
		{"missing revision", "exec", "wait", "", "request", "Approved", true},
		{"negative revision", "exec", "wait", "-1", "request", "Approved", true},
		{"overflow revision", "exec", "wait", "18446744073709551616", "request", "Approved", true},
		{"missing request", "exec", "wait", "7", "", "Approved", true},
		{"missing reason", "exec", "wait", "7", "request", " ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := ParseWorkflowRelease(tc.execution, tc.wait, tc.revision, tc.request, tc.reason, "")
			if tc.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.execution, req.ExecutionID)
			assert.Equal(t, tc.wait, req.WaitID)
			assert.Equal(t, tc.request, req.RequestID)
			assert.Equal(t, tc.reason, req.Reason)
		})
	}
}

func cliWorkflowConfig() *config.Config {
	return &config.Config{Pipelines: map[string]config.PipelineDefinition{
		"graph": {Graph: &config.WorkflowGraph{Version: 2, Entry: "write", Nodes: []config.WorkflowNode{
			{ID: "stop", Type: "end", Status: "paused"},
			{ID: "write", Type: "agent", Stage: "code", Agent: "coder"},
			{ID: "budget", Type: "loop", Max: 3},
		}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "budget", Port: "repeat"}, To: "write"}}}},
	}}
}

func TestWorkflowInitSelection(t *testing.T) {
	cfg := cliWorkflowConfig()
	for _, tc := range []struct {
		stage string
		fail  bool
	}{{"", false}, {"write", false}, {"stop", true}, {"code", true}} {
		t.Run(tc.stage, func(t *testing.T) {
			stage, err := startingStage(cfg, "graph", EnableOpts{Stage: tc.stage})
			if tc.fail {
				require.ErrorContains(t, err, "entry")
			} else {
				require.NoError(t, err)
				assert.Equal(t, "write", stage)
			}
		})
	}
	assert.Equal(t, []string{"graph · entry write · 3 nodes"}, pipelineDescs(cfg, []string{"graph"}))
}

func TestWorkflowViewUsesActualTransitions(t *testing.T) {
	cfg := cliWorkflowConfig()
	cfg.TicketsDir = t.TempDir()
	tkt, err := ticket.ParseBytes([]byte("---\nid: graph-1\nkontora: true\npipeline: graph\nstage: write\nstatus: paused\nattempt: 1\nlast_error: inspected\n---\n# Graph\n"))
	require.NoError(t, err)
	require.NoError(t, tkt.SetField("graph_state", &ticket.GraphState{
		Version: 1, ExecutionID: "execution", Revision: 9, DefinitionFingerprint: "fingerprint",
		Visit: 3, VisitID: "execution.3", LoopCounts: map[string]int{"budget": 2},
		NodeTemplates: map[string]string{"write": "code"}, LoopLimits: map[string]int{"budget": 3},
		Transitions: []ticket.GraphTransition{
			{From: "budget", Port: "repeat", To: "write", LoopCount: 1, Revision: 4},
			{From: "write", Port: "blocked", To: "budget", Revision: 8},
			{From: "budget", Port: "repeat", To: "write", LoopCount: 2, Revision: 8},
		},
		Overrides: []ticket.GraphOverride{{Kind: "set-stage", From: "stop", To: "write", Revision: 9}},
	}))
	data, err := tkt.Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.TicketsDir, "graph-1.md"), data, 0o600))
	var out bytes.Buffer
	require.NoError(t, View(cfg, "graph-1", &out))
	for _, want := range []string{"execution: execution (revision 9)", "node:      write", "template:  code", "visit:     3 (execution.3)", "attempt:   1 (within this visit)", "budget 2/3", "loop count 1", "loop count 2", "write.blocked -> budget", "inspected", "set-stage: stop -> write (revision 9)", "Nodes (definition order):", "stop (end)", "budget (loop)"} {
		assert.Contains(t, out.String(), want)
	}
	assert.NotContains(t, out.String(), "Transitions:\n  stop")
	assert.NotContains(t, out.String(), "stage:     ")
}

func TestWorkflowArtifactProjection(t *testing.T) {
	graph := &config.WorkflowGraph{Nodes: []config.WorkflowNode{{ID: "story", Type: "artifact", Title: "New title", Template: "feature-overview", Style: "blueprint", Format: "presentation-deck"}}}
	opts := PluginAppOptions{Agent: "operator"}
	graph.Nodes[0].AgentSource = "project"
	require.ErrorContains(t, opts.bindGraph(graph, nil), "operator-bound")
	graph.Nodes[0].AgentSource = ""
	require.NoError(t, opts.bindGraph(graph, nil))
	require.Equal(t, "operator", graph.Nodes[0].Agent)
	require.ErrorContains(t, opts.bindGraph(graph, nil), "operator-bound")
	var out bytes.Buffer
	PrintWorkflow(&out, "example", "story", app.BuildGraphDefinition(graph), &app.GraphExecutionView{
		WorkResult: &ticket.GraphResult{NodeID: "review", InvocationID: "work", VisitID: "exec.1", Outcome: "complete", Verdict: "changes_requested"},
	})
	require.Contains(t, out.String(), `story (artifact) "New title" template feature-overview style blueprint runtime auto format presentation-deck`)
	require.Contains(t, out.String(), "review · visit exec.1 · invocation work · complete · verdict changes_requested")
	digest := strings.Repeat("a", 64)
	h := ticket.HistoryEntry{Stage: "story", WorkflowExecutionID: "exec", NodeVisitID: "exec.2", InvocationID: "page", RunOutcome: ticket.RunOutcomeComplete,
		Outputs:  &runoutput.Outputs{Documents: []runoutput.Document{{Kind: "kontora-page-v1", Path: "page.html", Title: "Old title", SHA256: digest}}},
		Captures: []runoutput.Capture{{ID: "documents-0", Path: "page.html", Output: "documents", SHA256: digest}}}
	out.Reset()
	printArtifactRevision(&out, h)
	require.Equal(t, ` · artifact "Old title" · capture documents-0`, out.String())
	h.RunOutcome = ticket.RunOutcomeFailed
	out.Reset()
	printArtifactRevision(&out, h)
	require.Empty(t, out.String())
}

func TestWorkflowDefinitionHasNoPositionalProgress(t *testing.T) {
	cfg := cliWorkflowConfig()
	view := app.BuildView(cfg, &ticket.Ticket{Pipeline: "graph", Stage: "write"}, true)
	var out bytes.Buffer
	PrintWorkflow(&out, "graph-1", view.Stage, view.GraphDefinition, view.GraphExecution)
	assert.Contains(t, out.String(), "execution: not started")
	assert.Contains(t, out.String(), "stored node: write")
	assert.Contains(t, out.String(), "workflow:  graph (entry write)")
	assert.Contains(t, out.String(), "write (agent) template code")
	assert.Contains(t, out.String(), "budget.repeat -> write")
	assert.NotContains(t, out.String(), "0%")
}

func TestWorkflowWaitDisplay(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ kind, want string }{{"check", "completed polls 2"}, {"human", "--wait-id wait --revision 7"}, {"ci/checks", "output:    probe output"}, {"deployment", "--environment 'production'\\''$HOME`exit 91`$(exit 92)' --rev DEPLOYED_FULL_COMMIT --event-id EVENT_ID"}} {
		t.Run(tc.kind, func(t *testing.T) {
			var out bytes.Buffer
			wait := &ticket.WorkflowWait{ID: "wait", Kind: tc.kind, Environment: "production'$HOME`exit 91`$(exit 92)", Phase: "pending", Deadline: at, NextPoll: at, PollCount: 2, Next: "Read evidence", Output: "probe output", OutputTruncated: true}
			if ticket.IsPluginWaitKind(tc.kind) {
				wait.ProbeError = "plugin unavailable"
			}
			PrintWorkflow(&out, "graph-1", "", nil, &app.GraphExecutionView{ExecutionID: "exec", Revision: 7, WakeCount: 1, Wait: wait})
			if wait.ProbeError != "" {
				assert.Contains(t, out.String(), "probe error: plugin unavailable")
				assert.NotContains(t, out.String(), "kontora release")
				assert.Contains(t, out.String(), "Probe output was truncated to fit the 16 KiB limit.")
				assert.NotContains(t, out.String(), "output:    truncated")
				assert.NotContains(t, out.String(), "inspect the probe log")
				assert.NotContains(t, out.String(), "summary:")
				assert.NotContains(t, out.String(), "next poll:")
			}
			for _, want := range []string{"Waiting:", tc.want, "2030-01-01T00:00:00Z", "Read evidence", "probe output", "truncated", "wakes:     1"} {
				assert.Contains(t, out.String(), want)
			}
		})
	}
}

func TestWorkflowPluginReleaseDisplay(t *testing.T) {
	def := &app.GraphDefinitionView{}
	for _, port := range []string{"pass", "fail", "timeout"} {
		def.Edges = append(def.Edges, app.GraphEdgeView{From: app.GraphPortView{Node: "ci", Port: port}})
	}
	def.Edges = append(def.Edges, app.GraphEdgeView{From: app.GraphPortView{Node: "other", Port: "released"}})
	for _, tc := range []struct {
		name, phase string
		disarmed    bool
		deadlineIn  time.Duration
		wantHint    bool
	}{
		{"armed", "pending", false, time.Minute, true},
		{"disarmed", "pending", true, time.Minute, false},
		{"probing", "probing", false, time.Minute, false},
		{"expired", "pending", false, -time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			wait := &ticket.WorkflowWait{ID: "wait", NodeID: "ci", Kind: "github/checks", Phase: tc.phase, Disarmed: tc.disarmed, Deadline: time.Now().Add(tc.deadlineIn)}
			PrintWorkflow(&out, "graph-1", "", def, &app.GraphExecutionView{ExecutionID: "exec", Revision: 7, Wait: wait})
			if tc.wantHint {
				assert.Contains(t, out.String(), "release template: kontora release --execution-id 'exec' --wait-id 'wait' --revision 7 --request-id REQUEST --reason REASON --port PORT -- 'graph-1'")
				assert.Contains(t, out.String(), "ports:     pass, fail, timeout\n")
				assert.Contains(t, out.String(), "Choose a listed port for PORT.\nReplace REQUEST with a unique request ID.\nReplace REASON with a shell-quoted reason.")
				assert.NotContains(t, out.String(), "--url")
			} else {
				assert.NotContains(t, out.String(), "kontora release")
			}
		})
	}
}

func TestWorkflowPluginProbeDisplay(t *testing.T) {
	poll := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, summary, combined, output string
	}{
		{name: "multiline output only", combined: "first line\nsecond line", output: "first line\nsecond line"},
		{name: "explicit summary and output", summary: "short", combined: "short\nfirst line\nsecond line", output: "first line\nsecond line"},
		{name: "summary only", summary: "short", combined: "short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			wait := &ticket.WorkflowWait{Kind: "ci/checks", Phase: "pending", Deadline: poll.Add(time.Minute), NextPoll: poll,
				Poll: 17 * time.Second, ProbeSummary: tc.summary, Output: tc.combined, PollCount: 2}
			PrintWorkflow(&out, "graph-1", "", nil, &app.GraphExecutionView{Wait: wait})
			got := out.String()
			assert.Contains(t, got, "poll interval: 17s")
			assert.Contains(t, got, "next poll: 2030-01-01T00:00:00Z (completed polls 2)")
			if tc.summary == "" {
				assert.NotContains(t, got, "summary:")
			} else {
				assert.Contains(t, got, "summary:   "+tc.summary+"\n")
			}
			if tc.output == "" {
				assert.NotContains(t, got, "output:")
			} else {
				assert.Contains(t, got, "output:    "+tc.output+"\n")
			}
		})
	}
}

func TestWorkflowWaitRetryAdvice(t *testing.T) {
	const (
		restart  = "use workflow-restart"
		retry    = "Use retry after resolving the cause."
		recovery = "Use daemon-backed retry to check whether the previous probe stopped."
		stop     = "Wait for the probe to stop, then inspect the ticket again."
	)
	for _, tc := range []struct {
		name, kind, phase, probeError, advice string
		deadlineIn                            time.Duration
		pollCount                             int
		timeoutOnly                           bool
	}{
		{name: "expired without probe", phase: "pending", deadlineIn: -time.Minute, advice: restart, timeoutOnly: true},
		{name: "expired with probe error", phase: "pending", deadlineIn: -time.Minute, pollCount: 2, probeError: "unavailable", advice: restart, timeoutOnly: true},
		{name: "expired after error-free probe", phase: "pending", deadlineIn: -time.Minute, pollCount: 2, advice: retry, timeoutOnly: true},
		{name: "before deadline", phase: "pending", deadlineIn: time.Minute, pollCount: 2, probeError: "unavailable", advice: retry},
		{name: "built-in wait expired", kind: "check", phase: "pending", deadlineIn: -time.Minute, advice: retry},
		{name: "probe stopping", kind: "check", phase: "probing", deadlineIn: time.Minute, advice: stop},
		{name: "requires recovery", kind: "check", phase: "recovery_required", deadlineIn: time.Minute, advice: recovery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "ci/checks"
			}
			wait := &ticket.WorkflowWait{ID: "wait-ci", Kind: kind, Phase: tc.phase, Disarmed: true,
				Deadline: time.Now().Add(tc.deadlineIn), PollCount: tc.pollCount, ProbeError: tc.probeError}
			var out bytes.Buffer
			PrintWorkflow(&out, "graph-1", "", nil, &app.GraphExecutionView{Wait: wait})
			got := out.String()
			assert.Contains(t, got, tc.advice)
			for _, other := range []string{retry, restart, recovery, stop} {
				if other != tc.advice {
					assert.NotContains(t, got, other)
				}
			}
			assert.Equal(t, tc.timeoutOnly, strings.Contains(got, "Only the timeout edge remains for retry; no more probes will run."))
			if tc.timeoutOnly {
				assert.Contains(t, got, "Let any saved transition or accepted release finish before deciding what to do.")
			}
			if tc.advice == restart {
				assert.Contains(t, got, "Retry requires the last recorded probe to have returned without error.")
				assert.Contains(t, got, "Restart starts at the workflow entry and can repeat earlier actions.")
			}
		})
	}
}

func TestWorkflowRetainedWaitEvidence(t *testing.T) {
	poll := time.Now().Add(time.Minute)
	execution := &app.GraphExecutionView{
		ExecutionID: "current",
		WaitHistory: []ticket.WorkflowWait{{ID: "current-history", NodeID: "ci", Kind: "ci/checks", Phase: "released", PollCount: 2,
			Poll: 17 * time.Second, ProbeSummary: "current summary", Output: "current summary\ncurrent evidence"}},
		PreviousExecutions: []ticket.GraphEvidence{{
			ExecutionID: "previous",
			Wait: &ticket.WorkflowWait{ID: "previous-wait", NodeID: "ci", Kind: "ci/checks", Phase: "pending",
				NextPoll: poll, Deadline: poll.Add(time.Minute), ProbeError: "previous probe error", LogPath: "/scratch/probe.log"},
			WaitHistory: []ticket.WorkflowWait{{ID: "previous-history", NodeID: "ci", Kind: "ci/checks", Phase: "released",
				Output: "previous evidence", OutputTruncated: true}},
		}},
	}
	definition := &app.GraphDefinitionView{Entry: "ci", Edges: []app.GraphEdgeView{{From: app.GraphPortView{Node: "ci", Port: "pass"}, To: "done"}}}
	var out bytes.Buffer
	PrintWorkflow(&out, "graph-1", "", definition, execution)
	got := out.String()
	for _, want := range []string{
		"Historical wait: ci/checks (released, node ci, wait current-history)", "poll interval: 17s", "2 completed",
		"summary:   current summary", "output:    current evidence",
		"Previous execution: previous\nHistorical wait: ci/checks (pending, node ci, wait previous-wait)",
		"probe error: previous probe error", "probe log: /scratch/probe.log",
		"Historical wait: ci/checks (released, node ci, wait previous-history)", "output:    previous evidence", "Probe output was truncated",
	} {
		assert.Contains(t, got, want)
	}
	for _, live := range []string{"Waiting:", "next poll:", "progress:", "kontora release"} {
		assert.NotContains(t, got, live)
	}
}

func TestWorkflowLoopLimitDisplay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		max   int
		limit string
	}{{"saved limit", 3, "3"}, {"missing snapshot", 0, "unknown"}} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			PrintWorkflow(&out, "graph-1", "", nil, &app.GraphExecutionView{Loops: []app.GraphLoopView{{NodeID: "budget", Used: 2, Max: tc.max}}})
			assert.Contains(t, out.String(), "budget 2/"+tc.limit)
		})
	}
}

func TestWorkflowControlsRequireDaemon(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	host, port, err := net.SplitHostPort(u.Host)
	require.NoError(t, err)
	server.Close()
	cfg := cliWorkflowConfig()
	cfg.TicketsDir = t.TempDir()
	cfg.Web.Host = host
	cfg.Web.Port, err = strconv.Atoi(port)
	require.NoError(t, err)
	path := filepath.Join(cfg.TicketsDir, "graph-1.md")
	original := []byte("---\nid: graph-1\nstatus: paused\npipeline: graph\n---\n# Graph\n")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	probeError := "cannot verify daemon board: GET " + server.URL + "/api/config:"
	assert.ErrorContains(t, WorkflowRestart(cfg, "graph-1"), probeError)
	_, err = WorkflowRelease(cfg, "graph-1", web.WorkflowReleaseRequest{ExecutionID: "execution", WaitID: "wait", RequestID: "request", Reason: "Approved"})
	assert.ErrorContains(t, err, probeError)
	_, err = DeploymentRelease(cfg, web.DeploymentReleaseRequest{Repository: "/repo", Environment: "production", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EventID: "deployment"})
	assert.ErrorContains(t, err, probeError)
	_, err = os.Stat(filepath.Join(cfg.TicketsDir, ".workflow-events"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, got)
}

func TestWorkflowUpdateCannotDiscardIdentity(t *testing.T) {
	cfg := cliWorkflowConfig()
	cfg.Pipelines["legacy"] = config.PipelineDefinition{Legacy: config.Pipeline{{Stage: "code"}}}
	for _, pipeline := range []string{"legacy", "", "none"} {
		t.Run(pipeline, func(t *testing.T) {
			cfg.TicketsDir = t.TempDir()
			tkt, err := ticket.ParseBytes([]byte("---\nid: graph-1\nstatus: paused\npipeline: graph\nstage: write\n---\n# Graph\n"))
			require.NoError(t, err)
			require.NoError(t, tkt.SetField("graph_state", &ticket.GraphState{Version: 1, ExecutionID: "execution"}))
			data, err := tkt.Marshal()
			require.NoError(t, err)
			path := filepath.Join(cfg.TicketsDir, "graph-1.md")
			require.NoError(t, os.WriteFile(path, data, 0o600))
			err = Update(cfg, "graph-1", web.UpdateTicketRequest{Pipeline: &pipeline})
			require.ErrorIs(t, err, app.ErrInvalidState)
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, data, got)
		})
	}
}

func TestWorkflowRestartCommandMetadata(t *testing.T) {
	for _, command := range Commands {
		if command.Name != "workflow-restart" {
			continue
		}
		assert.True(t, command.Remote)
		assert.True(t, command.Config)
		assert.True(t, command.TicketID)
		assert.False(t, command.Store, "daemon-only actions must not advertise --tickets-dir")
		return
	}
	t.Fatal("workflow-restart is missing from the command table")
}
