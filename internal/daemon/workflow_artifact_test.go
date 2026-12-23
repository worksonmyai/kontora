package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/artifact"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func artifactTestGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "review", Nodes: []config.WorkflowNode{
		{ID: "review", Type: "agent", Stage: "step1", Agent: "agent1", Verdicts: []string{"approve", "changes"}, FinalOutcome: true},
		{ID: "walkthrough", Type: "artifact", Template: "feature-review"},
		{ID: "recovery", Type: "artifact", Prompt: "Follow {{ .Unexpanded }} through restart.", Style: "blueprint", Agent: "agent2", Timeout: config.Duration{Duration: 5 * time.Minute}},
		{ID: "approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		{ID: "repair", Type: "agent", Agent: "agent1", Stage: "step2", Handoff: config.WorkflowHandoffPrevious, FinalOutcome: true},
		{ID: "accept", Type: "end", Status: "human_review"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "review", Port: "complete"}, To: "walkthrough"},
		{From: config.WorkflowPort{Node: "walkthrough", Port: "complete"}, To: "recovery"},
		{From: config.WorkflowPort{Node: "recovery", Port: "complete"}, To: "approved"},
		{From: config.WorkflowPort{Node: "approved", Port: "true"}, To: "accept"},
		{From: config.WorkflowPort{Node: "approved", Port: "false"}, To: "repair"},
		{From: config.WorkflowPort{Node: "repair", Port: "complete"}, To: "accept"},
	}}
}

func artifactReport(title string, page []byte) session.Result {
	return session.Result{Outcome: "complete", Summary: title + " page ready", Outputs: &runoutput.Outputs{Documents: []runoutput.Document{{
		Title: title, Path: "page.html", Kind: "kontora-page-v1", SHA256: fmt.Sprintf("%x", sha256.Sum256(page)),
	}}}}
}

func TestWorkflowArtifactFingerprintAndPreview(t *testing.T) {
	h := newHarness(t)
	g := &config.WorkflowGraph{Version: 2, Entry: "page", Nodes: []config.WorkflowNode{
		{ID: "page", Type: "artifact"}, {ID: "end", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "page", Port: "complete"}, To: "end"}}}
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: g}
	cfg := loadWorkflowTestConfig(t, h.cfg)
	d := h.newDaemon(cfg)
	path := h.writeTicket("tst-preview.md", h.taskMD("tst-preview", "open", "graph"))
	tk := h.readTask("tst-preview.md")
	fingerprint := func(graph *config.WorkflowGraph) string {
		fp, err := workflowFingerprint(cfg, tk, graph)
		require.NoError(t, err)
		return fp
	}
	resolved := cfg.Pipelines["graph"].Graph
	fp := fingerprint(resolved)
	require.Equal(t, fp, fingerprint(g), "implicit and resolved settings agree")
	for _, change := range []func(*config.WorkflowNode){
		func(n *config.WorkflowNode) { n.Title = "Other" },
		func(n *config.WorkflowNode) { n.Prompt = "Other" },
		func(n *config.WorkflowNode) { n.Runtime = "react" },
		func(n *config.WorkflowNode) { n.Format = "presentation-deck" },
		func(n *config.WorkflowNode) { n.Style = "blueprint" },
		func(n *config.WorkflowNode) { n.Template = "plan-studio" },
		func(n *config.WorkflowNode) { n.Agent = "agent2" },
		func(n *config.WorkflowNode) { n.Timeout.Duration = time.Hour },
	} {
		original := resolved.Nodes[0]
		change(&resolved.Nodes[0])
		require.NotEqual(t, fp, fingerprint(resolved))
		resolved.Nodes[0] = original
	}
	cfg.Stages["page"] = config.Stage{Prompt: "unrelated"}
	require.Equal(t, fp, fingerprint(resolved))
	for _, override := range []string{"", "agent2"} {
		tk.Agent = override
		preview := d.buildRunPreview(cfg, tk, path)
		require.Empty(t, preview.Error)
		require.Equal(t, []string{"page"}, preview.Stages)
		require.Equal(t, "artifact", preview.Kind)
		if override == "" {
			require.Equal(t, cfg.DefaultAgent, preview.Agent)
		} else {
			require.Equal(t, override, preview.Agent)
		}
	}
	resolved.Nodes[0].AgentSource, resolved.Nodes[0].Agent = "project", ""
	require.Contains(t, d.buildRunPreview(cfg, tk, path).Error, "artifact_agent")
	cfg.Projects = map[string]config.Project{"repo": {Path: h.repoDir, ArtifactAgent: "agent1"}}
	tk.Agent = "agent2"
	preview := d.buildRunPreview(cfg, tk, path)
	require.Empty(t, preview.Error)
	require.Equal(t, "agent1", preview.Agent)
	require.Equal(t, "agent2", preview.SavedAgent)
	pinned := fingerprint(resolved)
	cfg.Projects["other"] = config.Project{Path: h.wtDir, ArtifactAgent: "agent2"}
	require.Equal(t, pinned, fingerprint(resolved))
	cfg.Projects["repo"] = config.Project{Path: h.repoDir, ArtifactAgent: "agent2"}
	require.NotEqual(t, pinned, fingerprint(resolved))
	cfg.Projects["repo"] = config.Project{Path: h.repoDir, ArtifactAgent: "agent1"}
	cfg.Agents["agent1"] = config.Agent{Binary: "pi", Effort: "high"}
	require.NotEqual(t, pinned, fingerprint(resolved))
}

func TestWorkflowArtifactScratchRequiresStop(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	rec := f.rec
	rec.NodeKind = "artifact"
	inv := &rec.Invocation
	inv.Verdicts, inv.AllowOutputs, inv.Worktree = nil, true, f.h.wtDir
	inv.ArtifactDir = inv.ResultPath + ".artifact"
	inv.ArtifactTitle = "Step 2"
	require.NoError(t, prepareArtifactDir(*inv))
	require.Error(t, prepareArtifactDir(*inv), "never reuse scratch")
	require.NoError(t, saveExecution(f.h.cfg, rec))
	f.d.windows.list = func(string) ([]string, error) { return []string{f.tkt.ID}, nil }
	f.d.windows.kill = func(string, string) error { return process.ErrTerminationUncertain }
	got := f.reconcile(t)
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.DirExists(t, inv.ArtifactDir)
	f.d.windows.list = nil
	f.reconcile(t)
	require.DirExists(t, inv.ArtifactDir)
	f.d.windows.list = func(string) ([]string, error) { return nil, nil }
	f.reconcile(t)
	require.NoDirExists(t, inv.ArtifactDir)
	inv.ArtifactDir = filepath.Join(inv.Worktree, "results", "file.artifact")
	require.ErrorContains(t, prepareArtifactDir(*inv), "outside the checkout")
	require.NoDirExists(t, filepath.Dir(inv.ArtifactDir))
}

func TestWorkflowArtifactJournalEvidence(t *testing.T) {
	s := &ticket.GraphState{WorkResult: &ticket.GraphResult{NodeID: "review", InvocationID: "accepted"},
		WorkHandoff: &ticket.GraphHandoff{InvocationID: "accepted", Summary: "review"}}
	rec := &executionRecord{GraphBefore: s}
	tk := &ticket.Ticket{GraphState: s.Clone()}
	require.True(t, executionGraphMatches(tk, rec))
	for _, change := range []func(*ticket.GraphState){
		func(g *ticket.GraphState) { g.WorkResult.InvocationID = "other" },
		func(g *ticket.GraphState) { g.WorkHandoff.Summary = "other" },
	} {
		tk.GraphState = s.Clone()
		change(tk.GraphState)
		require.False(t, executionGraphMatches(tk, rec))
		require.NotEqual(t, workflowFieldsDigest(s), workflowFieldsDigest(tk.GraphState))
	}
}

func TestWorkflowArtifactExecution(t *testing.T) {
	for _, verdict := range []string{"approve", "changes"} {
		t.Run(verdict, func(t *testing.T) {
			h := newHarness(t)
			graph := artifactTestGraph()
			body := h.taskMD("tst-page", "todo", "graph")
			if verdict == "changes" {
				graph.Nodes[2].AgentSource, graph.Nodes[2].Agent = "project", ""
				h.cfg.Projects = map[string]config.Project{"repo": {Path: h.repoDir, ArtifactAgent: "agent2"}}
				body = strings.Replace(body, "status: todo", "status: todo\nagent: agent1", 1)
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			h.cfg.Agents["agent2"] = config.Agent{Binary: "pi", Effort: "high"}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			pages := make(map[string][]byte)
			for _, name := range []string{"feature-review", "recovery-replay"} {
				source, err := artifact.Example(name)
				require.NoError(t, err)
				pages[name], err = artifact.Build(source, "auto", "blueprint")
				require.NoError(t, err)
			}
			var checkout string
			runner := func(_ context.Context, p RunnerParams) (process.Result, error) {
				now := time.Now()
				stop := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				if err != nil {
					return stop, err
				}
				checkout = p.Dir
				args := strings.Join(p.Args, " ")
				report := session.Result{Outcome: "complete", Summary: "review finding"}
				switch inv.Stage {
				case "review":
					assert.Empty(t, inv.ArtifactDir)
					report.Verdict = verdict
					report.Outputs = &runoutput.Outputs{Issues: []runoutput.Issue{{Title: "issue", URL: "https://example.test/1"}}}
				case "repair":
					assert.Empty(t, inv.ArtifactDir)
					assert.Contains(t, args, `Validated verdict: "changes"`)
					assert.Contains(t, args, `Validated summary: "review finding"`)
					assert.NotContains(t, args, "page ready")
					report.Summary = "repair complete"
				case "walkthrough", "recovery":
					assert.Equal(t, inv.ResultPath+".artifact", inv.ArtifactDir)
					assert.Equal(t, p.Dir, inv.Worktree)
					assert.True(t, inv.AllowOutputs && inv.AllowStageFailure)
					assert.Equal(t, 2, inv.Version)
					assert.NotNil(t, p.TerminalReported)
					info, err := os.Stat(inv.ArtifactDir)
					if err != nil {
						return stop, err
					}
					assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
					for _, text := range []string{"Test ticket tst-page", "{{ .Literal }}", "KONTORA_ARTIFACT_DIR", "kontora-page-v1", "review finding", "https://example.test/1", `Validated verdict: "` + verdict + `"`} {
						assert.Contains(t, args, text)
					}
					assert.NotContains(t, args, "## Delivery outputs")
					page, title := pages["feature-review"], "Walkthrough"
					if inv.Stage == "recovery" {
						page, title = pages["recovery-replay"], "Recovery"
						assert.Equal(t, "agent2", p.Env[config.AgentEnvVar])
						assert.Contains(t, args, "--thinking high")
						assert.Equal(t, 5*time.Minute, p.Timeout)
						assert.Contains(t, args, "Follow {{ .Unexpanded }} through restart.")
						assert.Contains(t, args, artifact.StyleDirection("blueprint"))
					} else {
						assert.Contains(t, args, artifact.StyleDirection("native"))
						assert.Contains(t, args, artifact.Recipes["change-review"].Use)
						assert.Equal(t, "agent1", p.Env[config.AgentEnvVar])
					}
					report = artifactReport(title, page)
					if err := os.WriteFile(filepath.Join(inv.ArtifactDir, "page.html"), page, 0o600); err != nil {
						return stop, err
					}
					if _, err := session.CaptureOutputs(inv, report.Outputs); err != nil {
						return stop, err
					}
				}
				_, err = inv.PublishResult(report)
				return stop, err
			}
			var summaries summarySpawns
			d := h.newDaemon(cfg, WithRunner(runner), WithFinalSummarySpawner(summaries.spawner("unexpected")))
			h.writeTicket("tst-page.md", body+"{{ .Literal }}\n")
			stop := runDaemon(t, d)
			tk := h.waitForStatus("tst-page.md", ticket.StatusHumanReview, 12*time.Second)
			stop()
			require.Empty(t, summaries.all())
			require.Empty(t, deliveryGit(t, checkout, "status", "--porcelain"))
			if verdict == "changes" {
				require.Len(t, tk.History, 4)
				require.Equal(t, "agent1", tk.Agent)
				require.Equal(t, "agent2", tk.History[2].Agent)
				require.Equal(t, "agent1", tk.History[3].Agent)
				require.Equal(t, "repair", tk.History[3].Stage)
				require.Equal(t, "repair complete", tk.FinalSummary)
			} else {
				require.Len(t, tk.History, 3)
				require.Equal(t, "review finding", tk.FinalSummary)
			}
			for i, name := range []string{"feature-review", "recovery-replay"} {
				history := tk.History[i+1]
				require.Len(t, history.Captures, 1)
				require.Contains(t, history.Summary, "page ready")
				path := filepath.Join(h.logsDir, tk.ID, "results", history.InvocationID+".json")
				require.NoDirExists(t, path+".artifact")
				file, err := session.CapturePath(path, history.Captures[0])
				require.NoError(t, err)
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				require.Equal(t, pages[name], data)
			}
		})
	}
}

func TestWorkflowArtifactFailedReplay(t *testing.T) {
	inv := session.Invocation{ID: "attempt", Stage: "page", WorkflowExecutionID: "workflow", NodeVisitID: "workflow.3", DefinitionFingerprint: "definition"}
	before := &ticket.GraphState{ExecutionID: inv.WorkflowExecutionID, VisitID: inv.NodeVisitID,
		Transitions: []ticket.GraphTransition{{From: "page", Port: "complete", To: "work"}, {From: "work", Port: "complete", To: "page"}}}
	tr := &executionTransition{Stage: "page", Status: ticket.StatusPaused, GraphState: before.Clone(),
		History: ticket.HistoryEntry{Stage: inv.Stage, InvocationID: inv.ID, WorkflowExecutionID: inv.WorkflowExecutionID,
			NodeVisitID: inv.NodeVisitID, DefinitionFingerprint: inv.DefinitionFingerprint, RunOutcome: ticket.RunOutcomeFailed}}
	rec := &executionRecord{NodeKind: "artifact", Invocation: inv, GraphBefore: before, Transition: tr}
	tk := &ticket.Ticket{GraphState: before}
	require.NoError(t, verifyArtifactTransition(tk, rec))
	tr.Status = ticket.StatusTodo
	rec.RestartRecovery = true
	require.NoError(t, verifyArtifactTransition(tk, rec))
	rec.RestartRecovery = false
	tr.Stage = "repair"
	tr.GraphState.Transitions = append(tr.GraphState.Transitions,
		ticket.GraphTransition{From: "page", Port: "failed", To: "route"},
		ticket.GraphTransition{From: "route", Port: "true", To: "repair"})
	require.NoError(t, verifyArtifactTransition(tk, rec))
	tr.History.Outputs = &runoutput.Outputs{}
	require.ErrorContains(t, verifyArtifactTransition(tk, rec), "outputs")
	tr.History.Outputs = nil
	tr.History.RunOutcome = ticket.RunOutcomeProtocolError
	require.ErrorContains(t, verifyArtifactTransition(tk, rec), "edge")
}

func TestWorkflowArtifactCaptureRecovery(t *testing.T) {
	for _, mode := range []string{"missing", "corrupt", "replay", "changed after transition", "changed outcome", "changed edge", "missing edge", "finalizing"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			rec := f.rec
			rec.NodeKind = "artifact"
			inv := &rec.Invocation
			inv.Verdicts, inv.AllowOutputs, inv.Worktree = nil, true, f.h.wtDir
			inv.ArtifactDir = inv.ResultPath + ".artifact"
			inv.ArtifactTitle = "Step 2"
			require.NoError(t, prepareArtifactDir(*inv))
			page := []byte("<html>immutable revision</html>")
			report := artifactReport("Step 2", page)
			require.NoError(t, os.WriteFile(filepath.Join(inv.ArtifactDir, "page.html"), page, 0o600))
			if mode != "missing" {
				_, err := session.CaptureOutputs(*inv, report.Outputs)
				require.NoError(t, err)
			}
			_, err := inv.PublishResult(report)
			require.NoError(t, err)
			corrupt := func() {
				cs, err := session.VerifyArtifact(*inv, report.Outputs)
				require.NoError(t, err)
				file, err := session.CapturePath(inv.ResultPath, cs[0])
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(file, []byte(strings.Repeat("X", len(page))), 0o600))
			}
			if mode == "corrupt" {
				corrupt()
			}
			now := time.Now().Truncate(time.Second)
			run := agentRun{Result: process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}}
			classifyExecution(rec, &run, "")
			if mode == "missing" || mode == "corrupt" {
				require.Equal(t, "protocol_error", run.Outcome)
				require.Nil(t, run.Outputs)
				require.Empty(t, run.Captures)
				return
			}
			require.Equal(t, "complete", run.Outcome)
			require.NoError(t, f.d.beginFinalization(f.h.cfg, rec, run))
			if mode == "finalizing" {
				got := f.reconcile(t)
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Empty(t, got.History)
				require.NoDirExists(t, inv.ArtifactDir)
				return
			}
			after := f.tkt.Clone()
			require.NoError(t, after.SetField("status", "todo"))
			appendRunHistory(after, run, rec.Agent, inv.Stage, rec.Run)
			after.GraphState.Revision++
			after.GraphState.Visit++
			after.GraphState.VisitID = "visit-5"
			after.GraphState.Transitions = []ticket.GraphTransition{{From: inv.Stage, Port: "complete", To: "next", Revision: after.GraphState.Revision}}
			require.NoError(t, after.SetField("graph_state", after.GraphState))
			require.NoError(t, after.SetField("stage", "next"))
			require.NoError(t, persistTransition(f.h.cfg, rec, after))
			switch mode {
			case "changed outcome":
				rec.Transition.History.RunOutcome = ticket.RunOutcomeFailed
				rec.Transition.History.Outputs, rec.Transition.History.Captures = nil, nil
			case "changed edge":
				rec.Transition.GraphState.Transitions[0].Port = "failed"
			case "missing edge":
				rec.Transition.GraphState.Transitions = nil
			}
			require.NoError(t, saveExecution(f.h.cfg, rec))
			if mode == "changed after transition" {
				corrupt()
				recheckArtifactAfterHooks(&run)
				require.Equal(t, "protocol_error", run.Outcome)
				require.Empty(t, run.Captures)
			}
			got := f.reconcile(t)
			require.NoDirExists(t, inv.ArtifactDir)
			if mode == "changed outcome" || mode == "changed edge" || mode == "missing edge" {
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Contains(t, got.LastError, "artifact transition")
				require.Empty(t, got.History)
				require.Equal(t, inv.Stage, got.Stage)
				return
			}
			if mode == "changed after transition" {
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Contains(t, got.LastError, "artifact capture")
				require.Empty(t, got.History)
				return
			}
			require.Equal(t, ticket.StatusTodo, got.Status)
			require.Len(t, got.History, 1)
			require.Equal(t, run.Captures, got.History[0].Captures)
			require.NoError(t, saveExecution(f.h.cfg, rec))
			replayed := f.reconcile(t)
			require.Equal(t, got.History, replayed.History)
			require.Equal(t, got.GraphState, replayed.GraphState)
			_, err = session.VerifyArtifact(*inv, report.Outputs)
			require.NoError(t, err)
		})
	}
}
