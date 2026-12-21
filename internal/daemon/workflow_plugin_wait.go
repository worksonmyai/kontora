package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/worktree"
)

type pluginWaitPoll struct {
	waitID     string
	cancel     context.CancelFunc
	callCtx    context.Context
	cancelCall context.CancelFunc
}

func pluginWaitMode(cfg *config.Config, kind string) (*config.PluginWaitMode, error) {
	catalog := cfg.PluginCatalog()
	if catalog == nil {
		return nil, fmt.Errorf("plugin wait %q requires a catalog", kind)
	}
	mode, err := catalog.WaitMode(kind)
	if err != nil {
		return nil, err
	}
	if mode == nil {
		return nil, fmt.Errorf("no descriptor for plugin wait %q", kind)
	}
	return mode, nil
}

func requirePluginWorktree(w *ticket.WorkflowWait, required bool) error {
	if w.Worktree == "" && required {
		return fmt.Errorf("plugin wait %q requires a worktree with branch %q checked out", w.Kind, w.Branch)
	}
	return nil
}

func armPluginWait(cfg *config.Config, node config.WorkflowNode, t *ticket.Ticket, state *ticket.GraphState, w *ticket.WorkflowWait, now time.Time, deliveryRepo string) error {
	mode, err := pluginWaitMode(cfg, node.Mode)
	if err != nil {
		return err
	}
	w.Poll = mode.DefaultPoll
	if node.Poll != nil {
		w.Poll = node.Poll.Duration
	}
	w.NextPoll = now
	if _, err := app.ValidateWorkflowBindings(cfg.Pipelines[t.Pipeline].Graph, t, state, node); err != nil {
		return &waitInputError{err}
	}
	if len(node.Inputs) != 0 {
		inputs, err := freezeWorkflowInputs(t, state, node.Inputs, w.Worktree)
		if err != nil {
			return &waitInputError{err}
		}
		inputs.DeliveryRepository = workflowDeliveryRepository(t, state, node)
		w.Inputs = inputs
		w.RequiredCommit = inputs.Commit
		return nil
	}
	// Legacy descriptors declare requirements outside the graph. A reload can change them while the wait is parked.
	needsCommit := deliveryRepo != "" || slices.Contains(mode.Needs, "commit")
	if err := requirePluginWorktree(w, needsCommit || slices.Contains(mode.Needs, "worktree")); err != nil {
		return deliveryWaitArmingError(deliveryRepo, err)
	}
	if !needsCommit {
		if len(mode.Needs) != 0 {
			w.Inputs = &ticket.WorkflowInputs{Bindings: slices.Clone(mode.Needs), Repository: w.Repository}
		}
		return nil
	}
	repository, commit, err := worktree.DeploymentEvidence(expandTilde(t.Path), w.Worktree)
	if err != nil {
		return deliveryWaitArmingError(deliveryRepo, err)
	}
	if deliveryRepo != "" {
		commit, err = freezeGitHubDeliveryCommit(t, state, w, deliveryRepo, commit)
		if err != nil {
			return deliveryWaitArmingError(deliveryRepo, err)
		}
	}
	w.Repository, w.RequiredCommit = repository, commit
	w.Inputs = &ticket.WorkflowInputs{Bindings: slices.Clone(mode.Needs), Repository: repository, Commit: commit}
	if deliveryRepo != "" {
		w.Inputs.Bindings = []string{"delivery.commit"}
		w.Inputs.Producer = state.LastResult.Clone()
	}
	return nil
}

type waitInputError struct{ error }

func deliveryWaitArmingError(deliveryRepo string, err error) error {
	if deliveryRepo != "" {
		return &waitInputError{err}
	}
	return err
}

func freezeGitHubDeliveryCommit(t *ticket.Ticket, state *ticket.GraphState, w *ticket.WorkflowWait, repo, head string) (string, error) {
	missing := "GitHub checks in delivery mode require a commit or pull request from the preceding executable"
	if state.LastResult == nil {
		return "", errors.New(missing)
	}
	delivery := selectDelivery(t, state, state.LastResult)
	if delivery == (deliveryEvidence{}) {
		return "", errors.New(missing)
	}
	if err := delivery.validate(); err != nil {
		return "", fmt.Errorf("invalid delivery output: %w", err)
	}
	if pr := delivery.pullRequest; pr != (runoutput.PullRequest{}) {
		link, ok := parseGitHubPRURL(pr.URL)
		if !ok || !strings.EqualFold(repo, "github.com/"+link.repo) || pr.HeadBranch != w.Branch {
			return "", fmt.Errorf("delivery pull request must match repository %q and ticket branch %q", repo, w.Branch)
		}
	}
	sha := delivery.commitSHA(w.Branch)
	if sha == head {
		return sha, nil
	}
	ctx := context.Background()
	if err := worktree.VerifyCommitID(ctx, w.Worktree, sha); err != nil {
		return "", fmt.Errorf("cannot verify delivery commit %s in the ticket worktree: %w", sha, err)
	}
	if ok, err := worktree.IsCommitAncestor(ctx, w.Worktree, sha, head); err != nil {
		return "", fmt.Errorf("cannot verify delivery commit ancestry: %w", err)
	} else if !ok {
		return "", fmt.Errorf("delivery commit %s is not an ancestor of the ticket worktree HEAD", sha)
	}
	return sha, nil
}

// A parked plugin wait needs an owner in the same save that re-arms it.
// Unlike an executable node, it will not pass through agent pickup.
func claimRearmedPluginWait(instance string, before, after *ticket.Ticket) error {
	w := workflowWait(after)
	if after.ClaimedBy != "" || after.Status != ticket.StatusPaused || w == nil || !ticket.IsPluginWaitKind(w.Kind) || w.Disarmed || w.Phase != "pending" {
		return nil
	}
	previous := workflowWait(before)
	if previous == nil || !previous.Disarmed || previous.Kind != w.Kind || previous.ID != w.ID ||
		before.GraphState.ExecutionID != after.GraphState.ExecutionID || before.GraphState.Revision+1 != after.GraphState.Revision {
		return fmt.Errorf("%w: cannot claim a different workflow wait during Retry", app.ErrInvalidState)
	}
	return after.SetField("claimed_by", instance)
}

func pluginWaitWakeTime(t *ticket.Ticket, mode, commit string, now time.Time) time.Time {
	w := workflowWait(t)
	if w == nil || t.Status != ticket.StatusPaused || w.Kind != mode || w.RequiredCommit != commit || w.Disarmed || w.Phase != "pending" {
		return time.Time{}
	}
	// Older waits only saved NextPoll. A retry delay can account for the entire interval.
	if w.PollNotBefore.IsZero() {
		return time.Time{}
	}
	if now.Before(w.PollNotBefore) {
		now = w.PollNotBefore
	}
	if !now.Before(w.NextPoll) || !now.Before(w.Deadline) {
		return time.Time{}
	}
	return now
}

func (d *Daemon) wakePluginWait(ctx context.Context, mode, commit string) error {
	if !ticket.IsPluginWaitKind(mode) || commit == "" {
		return nil
	}
	if err := lockWithContext(ctx, &workflowEventsMu); err != nil {
		return err
	}
	defer workflowEventsMu.Unlock()

	now := d.waitNow()
	var matches []*ticketState
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return err
	}
	for id, ts := range d.tickets {
		t := ts.ticket
		if d.workflowPluginPolls[id] != nil || pluginWaitWakeTime(t, mode, commit, now).IsZero() ||
			!d.ownsControlSource(t, t.GraphState.Wait) || d.workflowWaitRetries[currentWorkflowWaitKey(t)].After(now) {
			continue
		}
		matches = append(matches, &ticketState{ticket: t.Clone(), filePath: ts.filePath})
	}
	d.mu.Unlock()

	// The notification changes the schedule. The ticket keeps the ancestry of the run that entered the wait.
	ctx = context.WithValue(ctx, botTriggerChainKey{}, []string{})
	var errs []error
	for _, ts := range matches {
		_, err := d.patchWorkflowWaitContext(ctx, ts.ticket, ts.filePath, func(current *ticket.Ticket) error {
			at := pluginWaitWakeTime(current, mode, commit, d.waitNow())
			if at.IsZero() || d.pluginReleasePending(ts.ticket) {
				return errExecutionChanged
			}
			// Saving the ticket signals the wait scheduler. Only the scheduler starts probes.
			current.GraphState.Wait.NextPoll = at
			return nil
		})
		if err != nil && !errors.Is(err, errExecutionChanged) && !errors.Is(err, app.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func pluginWaitProbeContext(pollCtx context.Context, t *ticket.Ticket, remaining time.Duration) (context.Context, context.CancelFunc) {
	ctx := context.WithValue(pollCtx, botTriggerChainKey{}, t.RunTriggerChain())
	return context.WithTimeout(ctx, min(remaining, registry.ProbeBudget))
}

func (d *Daemon) startPluginWaitPoll(ctx context.Context, t *ticket.Ticket, path string) {
	var paused bool
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		if d.workflowPluginPolls[t.ID] != nil || ctx.Err() != nil {
			return errExecutionChanged
		}
		st, err := repo.Get(t.ID)
		if err != nil {
			return err
		}
		cfg := d.config()
		graph, err := d.checkWorkflowWaitSnapshot(cfg, t, path, st)
		if err != nil {
			return err
		}
		w := st.Ticket.GraphState.Wait
		node, ok := graph.Node(st.Ticket.Stage)
		now := d.waitNow()
		if !ok || node.Mode != w.Kind || w.Disarmed || w.Phase != "pending" || now.Before(w.NextPoll) || !now.Before(w.Deadline) {
			return errExecutionChanged
		}
		if d.pluginReleasePending(st.Ticket) {
			return errExecutionChanged
		}
		bindings, err := pluginWaitBindings(cfg, graph, st.Ticket, node)
		if err != nil {
			st.Ticket.GraphState.Revision++
			if err := disarmDeclaredWait(st.Ticket, err.Error()); err != nil {
				return err
			}
			paused = true
			return repo.Save(st)
		}
		// Convert the wait clock deadline to a real context timeout.
		remaining := w.Deadline.Sub(d.waitNow())
		pollCtx, cancel := context.WithCancel(ctx)
		callCtx, cancelCall := pluginWaitProbeContext(pollCtx, st.Ticket, remaining)
		d.workflowPluginPolls[t.ID] = &pluginWaitPoll{waitID: w.ID, cancel: cancel, callCtx: callCtx, cancelCall: cancelCall}
		input := pluginwire.ProbeInput{
			Mode: w.Kind, Settings: node.With, Bindings: bindings, WaitID: w.ID, TicketID: t.ID, NodeID: w.NodeID,
			ExecutionID: w.ExecutionID, PollCount: w.PollCount, EnteredAt: w.RequestedAt, Deadline: w.Deadline,
			Worktree: w.Worktree, RepoPath: expandTilde(t.Path), Repository: w.Repository,
			Branch: w.Branch, BaseBranch: ticketBase(st.Ticket), Commit: w.RequiredCommit,
		}
		if node.PreviousInput() == "delivery.commit" {
			input.DeliveryRepository = w.Inputs.DeliveryRepository
		}
		if slices.Contains(node.Inputs, "previous.outputs") {
			input.PreviousOutputs = w.Inputs.Outputs.Clone()
		}
		plugin, _, _ := strings.CutLast(node.Mode, "/")
		if (len(node.Inputs) != 0 || cfg.Plugins[plugin].Package != "") && !slices.Contains(node.Inputs, "worktree") {
			input.Worktree = ""
		}
		probe := d.preparePluginProbe(input)
		snapshot := st.Ticket.Clone()
		d.background.Go(func() {
			defer cancel()
			defer func() {
				d.mu.Lock()
				delete(d.workflowPluginPolls, t.ID)
				d.mu.Unlock()
				d.signalWorkflowWait()
			}()
			d.pollPluginWait(pollCtx, callCtx, cfg, snapshot, path, probe)
		})
		return nil
	})
	if err == nil && paused {
		d.broadcastTicketUpdateLocking(t.ID)
	} else if err != nil && !errors.Is(err, errExecutionChanged) {
		d.ticketLog(t.ID).Error("start plugin wait probe", "err", err)
	}
}

func pluginWaitBindings(cfg *config.Config, graph *config.WorkflowGraph, t *ticket.Ticket, node config.WorkflowNode) (map[string]json.RawMessage, error) {
	if err := app.ValidateWorkflowWaitEvidence(graph, t, t.GraphState); err != nil {
		return nil, err
	}
	w := t.GraphState.Wait
	mode, err := pluginWaitMode(cfg, w.Kind)
	if err != nil {
		return nil, err
	}
	needsCommit := slices.Contains(mode.Needs, "commit")
	if err := requirePluginWorktree(w, needsCommit || slices.Contains(mode.Needs, "worktree")); err != nil {
		return nil, fmt.Errorf("%w; use workflow-restart to arm the wait again", err)
	}
	if w.RequiredCommit == "" && needsCommit {
		return nil, fmt.Errorf("plugin wait %q requires a commit frozen at entry; use workflow-restart to arm the wait again", w.Kind)
	}
	return pipeline.ValidateFrozenBindings(t.GraphState, node)
}

type pluginProbeFunc func(context.Context) (pluginwire.ProbeResult, error)

func (d *Daemon) preparePluginProbe(input pluginwire.ProbeInput) pluginProbeFunc {
	plugins := d.plugins()
	if live, ok := plugins.(*registry.Registry); ok {
		return live.PrepareProbe(input)
	}
	return func(ctx context.Context) (pluginwire.ProbeResult, error) {
		if plugins == nil {
			return pluginwire.ProbeResult{}, fmt.Errorf("no plugin registry for %q", input.Mode)
		}
		return plugins.Probe(ctx, input)
	}
}

func (d *Daemon) pollPluginWait(ctx, callCtx context.Context, cfg *config.Config, t *ticket.Ticket, path string, probe pluginProbeFunc) {
	if ctx.Err() != nil {
		return
	}
	var c *observe.Collector
	var result pluginwire.ProbeResult
	probeErr := callCtx.Err()
	if probeErr == nil {
		if err := d.checkPluginWaitLaunchInputs(callCtx, cfg, t); err != nil {
			probeErr = &pluginwire.CallError{Permanent: true, Err: err}
		} else {
			w := t.GraphState.Wait
			plugin, _, _ := strings.CutLast(w.Kind, "/")
			callCtx, c = d.pluginHistory.Start(callCtx, pluginwire.Trigger{
				Plugin: plugin, Kind: "probe", Callback: w.Kind, TicketID: t.ID, Workflow: t.Pipeline,
				ExecutionID: w.ExecutionID, NodeID: w.NodeID, WaitID: w.ID, Attempt: w.PollCount + 1,
			})
			result, probeErr = probe(callCtx)
		}
	}
	completedAt := d.waitNow()
	resolution := pluginwire.Resolution{Decision: pluginwire.Discarded}
	defer func() {
		c.Outcome(pluginProbeOutcome(probeErr))
		c.Finish(resolution)
	}()
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	if ctx.Err() != nil || d.config() != cfg {
		return
	}
	var expired bool
	saved, err := d.patchWorkflowWaitGraph(t, path, func(current *ticket.Ticket, graph *config.WorkflowGraph) error {
		w := current.GraphState.Wait
		if ctx.Err() != nil || w.Disarmed || w.Phase != "pending" || d.pluginReleasePending(t) {
			return errExecutionChanged
		}
		if err := validateWaitWorkspaceProgress(current, w); err != nil {
			return disarmDeclaredWait(current, err.Error())
		}
		if !completedAt.Before(w.Deadline) {
			expired = true
			return d.expirePluginWait(current, graph)
		}
		return d.applyPluginWaitResult(current, graph, result, probeErr, completedAt)
	})
	if err == nil {
		// A deadline transition does not accept the late probe's result.
		if !expired {
			before, after := t.GraphState.Wait, saved.GraphState.Wait
			switch {
			case after == nil || after.ExecutionID != before.ExecutionID || after.ID != before.ID:
				resolution = pluginwire.Resolution{Decision: pluginwire.Released, Port: result.Port}
			case after.Disarmed:
				resolution.Decision = pluginwire.Disarmed
			default:
				resolution = pluginwire.Resolution{Decision: pluginwire.Pending, NextPoll: after.PluginNextPoll()}
			}
		}
		d.enqueueWorkflowContinuation(saved)
	} else {
		resolution.Decision = pluginWorkflowSaveFailure(err)
		if errors.Is(err, errExecutionChanged) {
			return
		}
		if !completedAt.Before(t.GraphState.Wait.Deadline) {
			d.deferWorkflowWaitRetry(currentWorkflowWaitKey(t))
		}
		d.ticketLog(t.ID).Error("save plugin wait result", "err", err)
	}
}

func pluginProbeOutcome(err error) pluginwire.Reason {
	switch {
	case err == nil:
		return pluginwire.OK
	case errors.Is(err, registry.ErrUnavailable):
		return pluginwire.Unavailable
	case errors.Is(err, context.DeadlineExceeded):
		return pluginwire.Timeout
	case errors.Is(err, context.Canceled):
		return pluginwire.Canceled
	default:
		return pluginwire.Error
	}
}

func (d *Daemon) checkPluginWaitLaunchInputs(ctx context.Context, cfg *config.Config, t *ticket.Ticket) error {
	if err := validateWorkflowLaunchInputs(cfg, t); err != nil {
		return err
	}
	if !t.HasCheckoutInput() {
		return nil
	}
	// Plugin waits can observe a frozen commit without running code from a checkout.
	if path := t.GraphState.Wait.Worktree; path != "" {
		return d.checkTicketLaunchInputs(ctx, cfg, t, path, false)
	}
	pr := t.PullRequest()
	if pr == nil {
		return nil
	}
	if err := worktree.ValidatePullRequestBranches(pr.Branch, pr.Base); err != nil {
		return err
	}
	return worktree.CheckPullRequestOrigin(ctx, expandTilde(t.Path), pr.Repo)
}

func (d *Daemon) applyPluginWaitResult(t *ticket.Ticket, graph *config.WorkflowGraph, result pluginwire.ProbeResult, probeErr error, now time.Time) error {
	w := t.GraphState.Wait
	w.PollCount++
	var retryAfter time.Duration
	if probeErr != nil {
		w.ProbeError = probeErr.Error()
		if callErr, ok := errors.AsType[*pluginwire.CallError](probeErr); ok {
			if callErr.Permanent {
				return disarmDeclaredWait(t, w.ProbeError)
			}
			retryAfter = callErr.RetryAfter
		}
	} else {
		w.ProbeError = ""
		w.ProbeSummary, w.Output, w.OutputTruncated = pluginWaitOutput(result.Summary, result.Output)
		if result.Port != "" {
			return d.releasePluginWait(t, graph, result.Port, result.Outputs, result.Data)
		}
		if len(result.Data) != 0 {
			return disarmDeclaredWait(t, "a pending probe cannot publish result data")
		}
		retryAfter = result.RetryAfter
	}
	mode, err := pluginWaitMode(d.config(), w.Kind)
	if err != nil {
		return disarmDeclaredWait(t, err.Error())
	}
	minimum := max(mode.MinPoll, retryAfter)
	w.PollNotBefore = now.Add(minimum)
	w.NextPoll = now.Add(max(w.Poll, minimum))
	return nil
}

func (d *Daemon) expirePluginWait(t *ticket.Ticket, graph *config.WorkflowGraph) error {
	w := t.GraphState.Wait
	if w.ProbeError != "" {
		return disarmDeclaredWait(t, w.ProbeError)
	}
	if w.PollCount == 0 {
		return disarmDeclaredWait(t, "plugin wait reached its deadline without a completed probe")
	}
	return d.releasePluginWait(t, graph, "timeout", nil, nil)
}

func disarmDeclaredWait(t *ticket.Ticket, reason string) error {
	t.GraphState.Wait.Disarmed = true
	if err := t.SetField("graph_state", t.GraphState); err != nil {
		return err
	}
	if err := t.SetField("last_error", reason); err != nil {
		return err
	}
	return t.SetField("status", string(ticket.StatusPaused))
}

func (d *Daemon) releasePluginWait(t *ticket.Ticket, graph *config.WorkflowGraph, port string, outputs *runoutput.Outputs, data json.RawMessage) error {
	w := t.GraphState.Wait
	if err := app.ValidateWorkflowWaitEvidence(graph, t, t.GraphState); err != nil {
		return disarmDeclaredWait(t, err.Error())
	}
	after := pipeline.ReleaseGraphWaitWithData(graph, t.Stage, t.GraphState, port, data)
	if after.Rejected {
		return disarmDeclaredWait(t, fmt.Sprintf("release plugin wait through %q: %s", port, after.Reason))
	}
	if outputs != nil {
		if port == "timeout" {
			return disarmDeclaredWait(t, "a workflow timeout cannot publish probe outputs")
		}
		if err := session.ValidateOutputs(outputs); err != nil {
			return disarmDeclaredWait(t, fmt.Sprintf("invalid probe outputs: %v", err))
		}
		// A single release can also follow conditions and loops. Only the wait edge owns the probe outputs.
		after.State.Transitions[len(t.GraphState.Transitions)].Outputs = outputs.Clone()
	}
	if after.Next != nil || after.Condition != nil {
		after.State.Continuation = true
	}
	if after.Condition != nil || (after.Next != nil && after.Next.Type == "agent") {
		after.State.Wake = &ticket.WakeContext{Reason: port, Output: w.Output, WaitID: w.ID}
	}
	err := d.finishControlAdvance(t, after)
	if arming, ok := errors.AsType[*waitArmingError](err); ok {
		return disarmDeclaredWait(t, fmt.Sprintf("release plugin wait through %q: %v", port, arming))
	}
	return err
}

func pluginWaitOutput(summary, output string) (string, string, bool) {
	if i := strings.IndexAny(summary, "\r\n"); i >= 0 {
		summary = summary[:i]
	}
	if summary != "" {
		if output == "" {
			output = summary
		} else {
			output = summary + "\n" + output
		}
	}
	const limit = 16 * 1024
	if len(output) <= limit {
		return summary, output, false
	}
	end := limit
	for !utf8.RuneStart(output[end]) {
		end--
	}
	return summary[:min(len(summary), end)], output[:end], true
}
