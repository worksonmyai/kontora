package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPluginRecoveryBlockers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
	board := t.TempDir()
	path := filepath.Join(home, "custom.yaml")
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "agents: {claude: {binary: claude}}\ntickets_dir: %s\nlogs_dir: %s\n", board, filepath.Join(home, "logs")), 0600))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.Pipelines = map[string]config.PipelineDefinition{"flow": {Graph: &config.WorkflowGraph{Nodes: []config.WorkflowNode{{ID: "publish", Type: "action", Mode: "forge/publish"}, {ID: "gate", Type: "wait", Mode: "forge/gate"}}}}}
	check := func(name string) string {
		t.Helper()
		rows, err := PluginRecoveryBlockers(cfg, path, name)
		require.NoError(t, err)
		return strings.Join(rows, "\n")
	}
	require.Empty(t, check("forge"))
	require.NoDirExists(t, filepath.Join(home, ".kontora", "automations"))
	write := func(id, stage string, s *ticket.GraphState) {
		t.Helper()
		tk := ticket.Ticket{ID: id, Status: ticket.StatusPaused, Pipeline: "flow", Stage: stage, GraphState: s}
		data, err := yaml.Marshal(tk)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(board, id+".md"), fmt.Appendf(nil, "---\n%s---\n", data), 0600))
	}
	wait := ticket.WorkflowWait{ID: "wait-1", Kind: "forge/gate", Phase: "pending", ExecutionID: "exec-1"}
	write("tst-wait", "gate", &ticket.GraphState{ExecutionID: "exec-1", Wait: &wait})
	graph := cfg.Pipelines["flow"].Graph
	fingerprint, err := workflowFingerprint(cfg, &ticket.Ticket{}, graph)
	require.NoError(t, err)
	write("tst-action", "publish", &ticket.GraphState{ExecutionID: "exec-2", DefinitionFingerprint: fingerprint})
	got := check("forge")
	for _, id := range []string{"tst-wait", "wait-1", "tst-action", "exec-2"} {
		require.Contains(t, got, id)
	}
	require.Empty(t, check("for"))
	graph.Nodes[0].Mode = "other/publish"
	_, err = PluginRecoveryBlockers(cfg, path, "forge")
	require.ErrorContains(t, err, "tst-action")
	graph.Nodes[0].Mode = "forge/publish"
	require.NoError(t, os.WriteFile(filepath.Join(board, "bad.md"), []byte("invalid"), 0600))
	_, err = PluginRecoveryBlockers(cfg, path, "forge")
	require.ErrorContains(t, err, "bad")
}

func TestPluginRecoveryInvocation(t *testing.T) {
	f := workflowActionFixture(t)
	cfg := f.h.cfg
	graph := cfg.Pipelines[f.tkt.Pipeline].Graph
	graph.Nodes[0] = config.WorkflowNode{ID: f.tkt.Stage, Type: "action", Mode: "forge/build"}
	fingerprint, err := workflowFingerprint(cfg, f.tkt, graph)
	require.NoError(t, err)
	f.rec.NodeKind = "action"
	f.rec.GraphBefore.DefinitionFingerprint = fingerprint
	f.rec.Invocation.DefinitionFingerprint = fingerprint
	require.NoError(t, saveExecution(cfg, f.rec))
	c := recoveryInspection{cfg: cfg, name: "forge"}
	require.NoError(t, c.logs())
	require.Len(t, c.blockers, 1)
	graph.Nodes[0].Mode = "other/build"
	require.ErrorContains(t, c.logs(), f.rec.Invocation.ID)
}

func TestPluginRecoveryRelease(t *testing.T) {
	dir := t.TempDir()
	id := workflowEventKey("human", "request-1")
	receipt := &ticket.WorkflowReceipt{ID: id, RequestID: "request-1"}
	w := ticket.WorkflowWait{ID: "wait-1", Kind: "forge/gate", Receipt: receipt}
	source := workflowReleaseSource{TicketID: "tst-gate", WaitID: w.ID, ExecutionID: "exec", Revision: 1}
	app := &workflowEventApplication{workflowReleaseSource: source, After: pipeline.GraphAdvance{State: &ticket.GraphState{Revision: 2, ExecutionID: "exec", WaitHistory: []ticket.WorkflowWait{w}}}}
	e := &workflowEvent{Version: 1, Kind: "plugin", TicketID: app.TicketID, Receipt: receipt, Human: &web.WorkflowReleaseRequest{RequestID: "request-1", Reason: "ok", Port: "approved", WaitID: w.ID, ExecutionID: "exec", Revision: 1}, Applications: []*workflowEventApplication{app}}
	path := filepath.Join(dir, "plugin-example", id+".json")
	for _, applied := range []bool{false, true} {
		app.Applied = applied
		require.NoError(t, saveWorkflowEvent(path, e))
		c := recoveryInspection{name: "forge"}
		require.NoError(t, c.releases(dir))
		if applied {
			require.Empty(t, c.blockers)
		} else {
			require.Len(t, c.blockers, 1)
			for _, value := range []string{"tst-gate", "wait-1", "request-1", id} {
				require.Contains(t, c.blockers[0], value)
			}
		}
	}
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0600))
	c := recoveryInspection{name: "forge"}
	require.Error(t, c.releases(dir))
}

func TestPluginRecoveryFrozenHook(t *testing.T) {
	_, d, def, cfg := frozenAutomationFixture(t, "repo")
	run := freezeTestAutomation(t, d, def, cfg, "freeze")
	launch, err := readAutomationLaunch(run)
	require.NoError(t, err)
	launch.Hooks["before_run"] = []hook.Spec{{Name: "forge/prepare", PluginIdentity: "shared"}, {Name: "forge2/post", PluginIdentity: "shared"}}
	data, err := json.Marshal(launch)
	require.NoError(t, err)
	path := filepath.Join(launch.Paths.Dir, "launch.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	c := recoveryInspection{name: "forge"}
	require.NoError(t, c.launch(run))
	require.Len(t, c.blockers, 1)
	require.Contains(t, c.blockers[0], run.InvocationID)
	require.Contains(t, c.blockers[0], "forge/prepare")
	require.NoError(t, os.WriteFile(path, append([]byte(`{"hooks":{},`), data[1:]...), 0600))
	require.Error(t, c.launch(run))
}
