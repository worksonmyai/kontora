package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/prompt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// The result and immutable captures are siblings of the disposable source
// directory. Never reuse an earlier invocation's workspace or the checkout.
func prepareArtifactDir(inv session.Invocation) error {
	parent := filepath.Dir(inv.ArtifactDir)
	// The results directory need not exist yet. Check its nearest ancestor
	// before creating anything through a configured or symlinked log path.
	base := parent
	for {
		resolved, err := filepath.EvalSymlinks(base)
		if err == nil {
			base = resolved
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(base) == base {
			return err
		}
		base = filepath.Dir(base)
	}
	checkout, err := filepath.EvalSymlinks(inv.Worktree)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(checkout, base)
	if err != nil || filepath.IsLocal(rel) {
		return errors.New("artifact directory must be outside the checkout")
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	return os.Mkdir(inv.ArtifactDir, 0o700)
}

// Call only after the runner is confirmed stopped. Recovery validates both
// paths against LogsDir and the journaled invocation ID before reaching here.
func cleanupArtifactDir(rec *executionRecord) {
	if rec.NodeKind == "artifact" && rec.Invocation.ArtifactDir == rec.Invocation.ResultPath+".artifact" {
		_ = os.RemoveAll(rec.Invocation.ArtifactDir)
	}
}

func artifactWorkHistory(t *ticket.Ticket, s *ticket.GraphState) *ticket.HistoryEntry {
	r := s.WorkResult
	if r == nil {
		return nil
	}
	for i, h := range slices.Backward(t.History) {
		if !t.IsImportedHistory(i) && h.Kind == "" && h.WorkflowExecutionID == s.ExecutionID &&
			h.DefinitionFingerprint == s.DefinitionFingerprint && h.Stage == r.NodeID &&
			h.NodeVisitID == r.VisitID && h.InvocationID == r.InvocationID {
			return &t.History[i]
		}
	}
	return nil
}

func artifactRunPrompt(cfg *config.Config, node config.WorkflowNode, t *ticket.Ticket, context string) string {
	// Only the fixed ticket template is rendered. The task brief and evidence
	// are literal strings, even if they contain template expressions.
	var b strings.Builder
	b.WriteString(node.ArtifactPrompt())
	b.WriteString("\n\n")
	b.WriteString(context)
	s := t.GraphState
	h := artifactWorkHistory(t, s)
	if h == nil {
		b.WriteString("\n\nNo accepted predecessor evidence for this execution.")
		return b.String()
	}
	handoff := s.WorkHandoff
	if handoff == nil {
		handoff = &ticket.GraphHandoff{ExecutionID: s.ExecutionID, NodeID: h.Stage, VisitID: h.NodeVisitID,
			InvocationID: h.InvocationID, Summary: h.OutcomeReason, Verdict: h.Verdict, NextStep: h.NextStep}
		if producer, ok := cfg.Pipelines[t.Pipeline].Graph.Node(h.Stage); ok && producer.Type == "check" &&
			session.SafeInvocationID(h.InvocationID) && session.SafeInvocationID(h.NodeVisitID) {
			log := session.GraphLogPath(expandTilde(cfg.LogsDir), t.ID, h.Stage, h.NodeVisitID, h.InvocationID)
			output, available, truncated := readGraphHandoffOutput(log)
			handoff.Check = &ticket.GraphCheckHandoff{ExitCode: h.ExitCode, LogPath: log, Output: output, OutputAvailable: available, OutputTruncated: truncated}
		}
	}
	b.WriteString(prompt.PreviousHandoff(handoff))
	fmt.Fprintf(&b, "Outcome: %q, exit code: %d\n", h.RunOutcome, h.ExitCode)
	if h.Outputs != nil {
		data, _ := json.Marshal(h.Outputs)
		fmt.Fprintf(&b, "Reported outputs: %s\n", data)
	}
	return b.String()
}

// Artifact summaries belong to their own rows. Restore the work summary that
// pickup cleared, and promote it only along the same paths allowed by config.
func restoreArtifactSummary(t *ticket.Ticket, graph *config.WorkflowGraph, run agentRun) error {
	h := artifactWorkHistory(t, run.Execution.GraphBefore)
	if h == nil {
		return t.SetField("summary", "")
	}
	if err := t.SetField("summary", h.Summary); err != nil {
		return err
	}
	producer, ok := graph.Node(h.Stage)
	if !ok || !producer.FinalOutcome || h.RunOutcome != ticket.RunOutcomeComplete || !graphTerminalSuccess(producer, t.Status, run) {
		return nil
	}
	for _, edge := range slices.Backward(t.GraphState.Transitions) {
		n, ok := graph.Node(edge.From)
		switch {
		case !ok:
			return nil
		case n.ID == h.Stage && edge.Port == "complete":
			return writeFinalOutcome(t, h.Summary, agentRun{Outcome: "complete", OutcomeReason: h.OutcomeReason})
		case n.Type == "artifact" && edge.Port == "complete", n.Type == "condition" && n.When != nil, n.Type == "loop":
			continue
		default:
			return nil
		}
	}
	return nil
}

// Hooks run between result classification and graph advancement. They cannot
// authorize a page that no longer matches the original accepted capture.
func recheckArtifactAfterHooks(run *agentRun) {
	if run.Outcome != "complete" || run.ForcePause {
		return
	}
	captures, err := session.VerifyArtifact(run.Execution.Invocation, run.Outputs)
	if err != nil || !reflect.DeepEqual(run.Captures, captures) {
		run.Outcome, run.OutcomeReason = "protocol_error", "artifact capture changed during stage_end"
		run.Outputs, run.Captures = nil, nil
	}
}

// Never recapture from scratch on replay. The journal must describe exactly
// the saved revision, including the capture ID and the digest of its bytes.
func verifyArtifactTransition(t *ticket.Ticket, rec *executionRecord) error {
	if rec.NodeKind != "artifact" {
		return nil
	}
	h := rec.Transition.History
	inv := rec.Invocation
	if rec.Transition.GraphState.ExecutionID != inv.WorkflowExecutionID || h.InvocationID != inv.ID ||
		h.Stage != inv.Stage || h.WorkflowExecutionID != inv.WorkflowExecutionID ||
		h.NodeVisitID != inv.NodeVisitID || h.DefinitionFingerprint != inv.DefinitionFingerprint {
		return errors.New("artifact transition identity changed")
	}
	for _, existing := range t.History {
		if existing.InvocationID == inv.ID && !reflect.DeepEqual(existing, h) {
			return errors.New("artifact history conflicts with the saved transition")
		}
	}
	if err := verifyArtifactEdge(rec); err != nil || h.RunOutcome != ticket.RunOutcomeComplete {
		return err
	}
	if h.ExitCode != 0 {
		return errors.New("complete artifact transition has nonzero exit code")
	}
	captures, err := session.VerifyArtifact(inv, h.Outputs)
	if err != nil {
		return fmt.Errorf("artifact capture: %w", err)
	}
	if !reflect.DeepEqual(h.Captures, captures) {
		return errors.New("artifact capture changed since finalization")
	}
	return nil
}

func verifyArtifactEdge(rec *executionRecord) error {
	h, inv := rec.Transition.History, rec.Invocation
	before, after := rec.GraphBefore, rec.Transition.GraphState
	// Only the first new edge belongs to this invocation. Later edges may
	// traverse controls, and an older visit may have taken a different port.
	n := len(before.Transitions)
	if len(after.Transitions) < n || n > 0 && !reflect.DeepEqual(before.Transitions, after.Transitions[:n]) {
		return errors.New("artifact transition path changed")
	}
	if h.RunOutcome != ticket.RunOutcomeComplete && (h.Outputs != nil || len(h.Captures) != 0) {
		return errors.New("non-complete artifact transition contains outputs or captures")
	}
	if len(after.Transitions) == n {
		paused := rec.Transition.Status == ticket.StatusPaused && (h.RunOutcome == ticket.RunOutcomeFailed ||
			h.RunOutcome == ticket.RunOutcomeBlocked || h.RunOutcome == ticket.RunOutcomeProtocolError)
		retry := rec.RestartRecovery && rec.Transition.Status == ticket.StatusTodo && h.RunOutcome == ticket.RunOutcomeFailed
		if (!paused && !retry) || rec.Transition.Stage != inv.Stage || after.VisitID != inv.NodeVisitID {
			return errors.New("artifact transition has no matching edge")
		}
		return nil
	}
	edge := after.Transitions[n]
	if edge.From != inv.Stage || edge.Port != string(h.RunOutcome) ||
		(h.RunOutcome != ticket.RunOutcomeComplete && h.RunOutcome != ticket.RunOutcomeFailed) {
		return errors.New("artifact transition edge does not match outcome")
	}
	return nil
}
