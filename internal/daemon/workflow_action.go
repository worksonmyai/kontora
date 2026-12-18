package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func prepareActionAdvance(cfg *config.Config, t *ticket.Ticket, after *pipeline.GraphAdvance, firstPickup bool) {
	node := after.Next
	if node == nil || node.Type != "action" {
		return
	}
	if err := bindActionInputs(cfg, t, after.State, *node, firstPickup); err != nil {
		// Keep the accepted transition. A retry must not fill in missing inputs from a later HEAD.
		after.State.Inputs = &ticket.WorkflowInputs{Bindings: slices.Clone(node.Inputs), Producer: after.State.Producer.Clone()}
		after.Next, after.Status = nil, ticket.StatusPaused
		after.Reason = fmt.Sprintf("freeze inputs for action %q: %v; use workflow-restart", node.ID, err)
	}
}

func bindActionInputs(cfg *config.Config, t *ticket.Ticket, state *ticket.GraphState, node config.WorkflowNode, firstPickup bool) error {
	if len(node.Inputs) == 0 || state.Inputs != nil {
		return nil
	}
	var path string
	if !slices.Equal(node.Inputs, []string{"previous.outputs"}) {
		if t.Branch == "" {
			if err := t.SetField("branch", effectiveClaimBranch(cfg, t)); err != nil {
				return err
			}
		}
		var err error
		path, err = worktree.FindWorktreeForBranch(expandTilde(t.Path), t.Branch)
		if err != nil {
			return err
		}
		if path == "" && firstPickup && node.PreviousInput() == "" {
			// Only the first launch can create the checkout before the action runs.
			return nil
		}
	}
	inputs, err := freezeActionInputs(t, state, node.Inputs, path)
	if err != nil {
		return err
	}
	state.Inputs = inputs
	return nil
}

func freezeActionInputs(t *ticket.Ticket, state *ticket.GraphState, bindings []string, path string) (*ticket.WorkflowInputs, error) {
	inputs, err := freezeWorkflowInputs(t, state, bindings, path)
	if err != nil {
		return nil, err
	}
	if inputs.Repository != "" {
		inputs.Worktree, inputs.Branch = launchWorktreePath(path), t.Branch
	}
	return inputs, nil
}

func validateSavedActionInputs(t *ticket.Ticket, graph *config.WorkflowGraph) error {
	s := t.GraphState
	if s == nil || s.Wait != nil {
		return nil
	}
	node, ok := graph.Node(t.Stage)
	if !ok || node.Type != "action" || (len(node.Inputs) == 0 && s.Inputs == nil && s.Producer == nil) {
		return nil
	}
	return validateActionInputs(t, node)
}

// Check before worktree preparation can create a checkout or run hooks in a different one.
func checkSavedActionCheckout(t *ticket.Ticket) error {
	s := t.GraphState
	if s == nil || s.Wait != nil || s.Inputs == nil || s.Inputs.Repository == "" {
		return nil
	}
	path, err := worktree.FindWorktreeForBranch(expandTilde(t.Path), s.Inputs.Branch)
	if err != nil {
		return err
	}
	if launchWorktreePath(path) != s.Inputs.Worktree {
		return errors.New("workflow action worktree changed since entry; restore the checkout or use workflow-restart")
	}
	return nil
}

func validateActionInputs(t *ticket.Ticket, node config.WorkflowNode) error {
	state := t.GraphState
	i := state.Inputs
	if i == nil || !slices.Equal(i.Bindings, node.Inputs) || !reflect.DeepEqual(i.Producer, state.Producer) ||
		(node.PreviousInput() != "" && i.Producer == nil) {
		return errors.New("action inputs do not match the saved visit; use workflow-restart")
	}
	if i.Repository != "" && (i.Worktree == "" || i.Branch == "" || i.Branch != t.Branch) {
		return errors.New("workflow action worktree or branch is missing or changed since entry; use workflow-restart")
	}
	if node.PreviousInput() != "" {
		outputs := workflowProducerOutputs(t, state)
		if outputs == nil || (slices.Contains(node.Inputs, "previous.outputs") && !i.Outputs.Equal(outputs)) {
			return errors.New("action requires the preceding executable's accepted outputs; use workflow-restart")
		}
		if err := session.ValidateOutputs(outputs); err != nil {
			return fmt.Errorf("invalid producer outputs: %w; use workflow-restart", err)
		}
		if node.PreviousInput() == "delivery.commit" {
			delivery := selectDelivery(t, state, state.Producer)
			if delivery.commitSHA(t.Branch) != i.Commit || (delivery.pullRequest.URL != "" && delivery.pullRequest.HeadBranch != t.Branch) {
				return errors.New("delivery.commit does not match the preceding executable's report; use workflow-restart")
			}
		}
	}
	for _, binding := range node.Inputs {
		switch binding {
		case "commit", "delivery.commit":
			if i.Commit == "" || i.Repository == "" {
				return fmt.Errorf("%s requires a commit frozen at entry; use workflow-restart", binding)
			}
		case "worktree":
			if i.Repository == "" {
				return errors.New("worktree requires a repository frozen at entry; use workflow-restart")
			}
		}
	}
	return nil
}

func (d *Daemon) freezeEntryActionInputs(ctx context.Context, t *ticket.Ticket, path, checkout string, node config.WorkflowNode, rec *executionRecord) error {
	if node.Type != "action" || len(node.Inputs) == 0 {
		return nil
	}
	if !reflect.DeepEqual(t.GraphState.Inputs, rec.GraphBefore.Inputs) {
		return errors.New("workflow action inputs changed during checkout preparation")
	}
	if t.GraphState.Inputs != nil {
		return nil
	}
	inputs, err := freezeActionInputs(t, t.GraphState, node.Inputs, checkout)
	if err != nil {
		return err
	}
	saved, err := d.patchExecution(ctx, t, path, func(current *ticket.Ticket) error {
		current.GraphState.Inputs = inputs
		return current.SetField("graph_state", current.GraphState)
	})
	if err != nil {
		return err
	}
	*t = *saved
	rec.GraphBefore.Inputs = inputs.Clone()
	return nil
}

func applyActionLaunchInputs(cfg *config.Config, t *ticket.Ticket, node config.WorkflowNode, input *pluginwire.ActionInput) error {
	plugin, _, _ := strings.CutLast(node.Mode, "/")
	if len(node.Inputs) != 0 || cfg.Plugins[plugin].Package != "" {
		input.Worktree = ""
	}
	if len(node.Inputs) == 0 {
		return nil
	}
	if err := validateActionInputs(t, node); err != nil {
		return err
	}
	frozen := t.GraphState.Inputs
	input.Repository = frozen.Repository
	if slices.Contains(node.Inputs, "worktree") {
		input.Worktree = frozen.Worktree
	}
	if slices.Contains(node.Inputs, "commit") || slices.Contains(node.Inputs, "delivery.commit") {
		input.Commit = frozen.Commit
	}
	if slices.Contains(node.Inputs, "previous.outputs") {
		input.PreviousOutputs = frozen.Outputs.Clone()
	}
	return nil
}

type actionCall func(context.Context, pluginwire.ActionInput, func(context.Context) error) (pluginwire.ActionResult, error)

func (d *Daemon) prepareAction(cfg *config.Config, mode string) (actionCall, error) {
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	if d.config() != cfg {
		return nil, fmt.Errorf("configuration changed before preparing action %q", mode)
	}
	plugin := d.plugins()
	if plugin == nil {
		return nil, fmt.Errorf("no plugin registry for action %q", mode)
	}
	if live, ok := plugin.(*registry.Registry); ok {
		return live.PrepareAction(mode), nil
	}
	return func(ctx context.Context, input pluginwire.ActionInput, before func(context.Context) error) (pluginwire.ActionResult, error) {
		if err := before(ctx); err != nil {
			return pluginwire.ActionResult{}, err
		}
		return plugin.Action(ctx, mode, input)
	}, nil
}

func (d *Daemon) runActionNode(ctx context.Context, cfg *config.Config, t *ticket.Ticket, node config.WorkflowNode, rec *executionRecord, path, repoPath, worktree string, call actionCall) (run agentRun) {
	run = agentRun{Execution: rec, Outcome: "failed", ForcePause: true,
		Result: process.Result{ExitCode: -1, StartedAt: time.Now(), Termination: process.TerminationNotStarted}}
	defer func() { run.Result.ExitedAt = time.Now() }()

	logPath := graphLogPath(cfg, t)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		run.OutcomeReason = "prepare action log: " + err.Error()
		return run
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		run.OutcomeReason = "open action log: " + err.Error()
		return run
	}
	defer func() {
		if err := log.Close(); err != nil {
			d.ticketLog(t.ID).Warn("close action log", "err", err)
		}
	}()

	var j *launchjournal.Journal
	var intent launchjournal.Record
	var invoked bool
	callCtx, cancel := context.WithTimeout(ctx, node.Timeout.Duration)
	defer cancel()
	input := pluginwire.ActionInput{
		Mode: node.Mode, Settings: node.With, TicketID: t.ID, NodeID: node.ID,
		ExecutionID: rec.Invocation.WorkflowExecutionID, VisitID: rec.Invocation.NodeVisitID,
		InvocationID: rec.Invocation.ID, Worktree: worktree, RepoPath: repoPath, Branch: t.Branch, BaseBranch: t.BaseBranch,
	}
	if err := applyActionLaunchInputs(cfg, t, node, &input); err != nil {
		run.OutcomeReason = err.Error()
		return run
	}
	result, err := call(callCtx, input, func(dispatchCtx context.Context) error {
		current := func() bool {
			return d.config() == cfg && d.executionCurrent(dispatchCtx, t, path) && d.config() == cfg
		}
		if !current() {
			return errExecutionChanged
		}
		if err := d.checkTicketLaunchInputs(dispatchCtx, cfg, t, worktree, false); err != nil {
			return err
		}
		if input.Repository != "" {
			if err := checkActionWorkspace(dispatchCtx, t, worktree, input); err != nil {
				return err
			}
		}
		if d.journalRunner || d.launches.Load() != nil {
			var err error
			j, intent, err = d.recordActionLaunch(t, worktree)
			if err != nil {
				return err
			}
		}
		// Lua can start children before it returns any result to the daemon.
		rec.Phase, rec.RunnerTermination = "running", process.TerminationUnknown
		if err := saveExecution(cfg, rec); err != nil {
			return fmt.Errorf("persist action launch: %w", err)
		}
		if !current() {
			return errExecutionChanged
		}
		invoked = true
		d.publishLaunchObservation(d.ticketLaunchEvent(dispatchCtx, cfg, t, event.StageStarted, worktree))
		return nil
	})
	if j != nil && intent.Generation != "" && !errors.Is(err, process.ErrTerminationUncertain) {
		err = errors.Join(err, d.stopActionLaunch(j, intent))
	}
	if errors.Is(err, process.ErrTerminationUncertain) {
		run.Result.Termination, rec.RunnerTermination = process.TerminationUnknown, process.TerminationUnknown
		d.retainUncertainExecution(ctx, t, rec)
	} else if invoked {
		run.Result.Termination = process.TerminationProcessGroupGone
	}
	if callCtx.Err() != nil {
		run.Result.Interruption = callCtx.Err()
	}
	preserveWorkflowInterruption(&run.Result, err)
	if err == nil && result.Outputs != nil {
		err = session.ValidateOutputs(result.Outputs)
	}
	if err != nil {
		run.OutcomeReason = err.Error()
		if _, logErr := fmt.Fprintln(log, run.OutcomeReason); logErr != nil {
			d.ticketLog(t.ID).Warn("write action log", "err", logErr)
		}
		return run
	}
	if _, err := fmt.Fprintf(log, "%s\n%s\n", result.Summary, result.Output); err != nil {
		d.ticketLog(t.ID).Warn("write action log", "err", err)
	}
	summary, _, _ := pluginWaitOutput(result.Summary, "")
	run.Outcome, run.ActionPort, run.OutcomeReason, run.ForcePause = "complete", result.Port, summary, false
	run.Result.ExitCode = 0
	run.Outputs = result.Outputs.Clone()
	return run
}

func checkActionWorkspace(ctx context.Context, t *ticket.Ticket, path string, input pluginwire.ActionInput) error {
	frozen := t.GraphState.Inputs
	if launchWorktreePath(path) != frozen.Worktree || t.Branch != frozen.Branch {
		return errors.New("workflow action worktree or branch changed since entry")
	}
	if err := worktree.CheckBranch(expandTilde(t.Path), path, frozen.Branch); err != nil {
		return err
	}
	common, err := worktree.CommonDir(path)
	if err != nil || common != input.Repository {
		return errors.New("workflow action repository changed since entry")
	}
	if input.Commit != "" {
		return worktree.VerifyCommitID(ctx, path, input.Commit)
	}
	return nil
}
