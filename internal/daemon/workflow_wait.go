package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/frontmatter"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

type WorkflowWaitTimer interface {
	C() <-chan time.Time
	Stop() bool
}
type WorkflowWaitClock interface {
	Now() time.Time
	NewTimer(time.Duration) WorkflowWaitTimer
}
type realWorkflowWaitClock struct{}
type realWorkflowWaitTimer struct{ *time.Timer }

func (realWorkflowWaitClock) Now() time.Time { return time.Now() }
func (realWorkflowWaitClock) NewTimer(d time.Duration) WorkflowWaitTimer {
	return realWorkflowWaitTimer{time.NewTimer(d)}
}
func (t realWorkflowWaitTimer) C() <-chan time.Time { return t.Timer.C }
func WithWorkflowWaitClock(clock WorkflowWaitClock) Option {
	return func(d *Daemon) { d.workflowClock = clock }
}
func (d *Daemon) waitNow() time.Time {
	if d.workflowClock == nil {
		return time.Now()
	}
	return d.workflowClock.Now()
}
func (d *Daemon) signalWorkflowWait() {
	select {
	case d.workflowWaitWake <- struct{}{}:
	default:
	}
}

type workflowWaitKey struct {
	ticketID, executionID, waitID string
	revision                      uint64
}

func currentWorkflowWaitKey(t *ticket.Ticket) workflowWaitKey {
	s := t.GraphState
	return workflowWaitKey{t.ID, s.ExecutionID, s.Wait.ID, s.Revision}
}

func (d *Daemon) deferWorkflowWaitRetry(key workflowWaitKey) {
	if d.workflowWaitRetries == nil {
		d.workflowWaitRetries = make(map[workflowWaitKey]time.Time)
	}
	d.workflowWaitRetries[key] = d.waitNow().Add(time.Second)
	d.signalWorkflowWait()
}

func workflowStateVersion(graph *config.WorkflowGraph) int {
	return pipeline.GraphStateVersion(graph)
}
func workflowWait(t *ticket.Ticket) *ticket.WorkflowWait {
	if t == nil || t.GraphState == nil || t.GraphState.Wait == nil || t.Status == ticket.StatusCancelled || t.Status == ticket.StatusArchived || t.Status == ticket.StatusDone {
		return nil
	}
	return t.GraphState.Wait
}
func workflowReservation(t *ticket.Ticket) *ticket.WorkflowWait {
	if w := workflowWait(t); w != nil {
		return w
	}
	if t != nil && t.GraphState != nil && t.GraphState.Continuation && len(t.GraphState.WaitHistory) > 0 && t.Status != ticket.StatusCancelled && t.Status != ticket.StatusDone && t.Status != ticket.StatusArchived {
		return &t.GraphState.WaitHistory[len(t.GraphState.WaitHistory)-1]
	}
	return nil
}
func (d *Daemon) ownsWorkflowReservation(t *ticket.Ticket) bool {
	w := workflowReservation(t)
	return w != nil && d.ownsControlSource(t, w)
}
func (d *Daemon) foreignWorkflowContinuation(t *ticket.Ticket) bool {
	if t.GraphState == nil || !t.GraphState.Continuation {
		return false
	}
	if w := workflowReservation(t); w != nil {
		return !d.ownsControlSource(t, w)
	}
	return d.claimedElsewhere(t)
}
func workflowWaitArmed(t *ticket.Ticket, w *ticket.WorkflowWait) bool {
	return !w.Disarmed && w.Phase != "recovery_required" && (t.GraphState.Wait != nil || t.Status == ticket.StatusTodo)
}
func retainFinishedWait(s *ticket.GraphState) {
	if s.Wait != nil {
		s.WaitHistory = append(s.WaitHistory, *s.Wait.Clone())
		s.Wait = nil
	}
	s.Continuation = false
}
func validateWaitWorkspace(t *ticket.Ticket, w *ticket.WorkflowWait) error {
	if w.Worktree == "" || w.Repository == "" || w.Branch == "" || t.Branch != w.Branch {
		return fmt.Errorf("workflow wait workspace identity is missing or changed")
	}
	common, err := worktree.CommonDir(expandTilde(t.Path))
	if err != nil || common != w.Repository {
		return fmt.Errorf("workflow wait repository identity changed: %v", err)
	}
	path, err := worktree.FindWorktreeForBranch(expandTilde(t.Path), w.Branch)
	if err != nil || path == "" {
		return fmt.Errorf("workflow wait worktree is missing: %v", err)
	}
	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("workflow wait worktree is unavailable: %w", err)
	}
	expected, err := filepath.EvalSymlinks(w.Worktree)
	if err != nil || actual != expected {
		return fmt.Errorf("workflow wait worktree identity changed")
	}
	common, err = worktree.CommonDir(w.Worktree)
	if err != nil || common != w.Repository {
		return fmt.Errorf("workflow wait worktree repository changed")
	}
	return nil
}

func (d *Daemon) agentWaitAdvance(t *ticket.Ticket, rec *executionRecord, run agentRun) pipeline.GraphAdvance {
	s := t.GraphState.Clone()
	after := pipeline.GraphAdvance{Stage: t.Stage, State: s, Status: ticket.StatusPaused}
	if run.WaitRequest == nil || s.Revision == math.MaxUint64 || rec.Invocation.WakeMax <= s.WakeCount {
		after.Reason = "invalid suspension or exhausted wake allowance"
		return after
	}
	retainFinishedWait(s)
	s.Version = 2
	s.Revision++
	r := run.WaitRequest
	now := d.waitNow()
	w := &ticket.WorkflowWait{ID: newSessionID(), Kind: r.Kind, Phase: "pending", ExecutionID: s.ExecutionID, NodeID: t.Stage,
		VisitID: s.VisitID, InvocationID: rec.Invocation.ID, RequestedAt: now, Until: r.Until, Deadline: r.Deadline,
		Command: r.Command, Poll: r.Poll, Next: run.NextStep, Worktree: rec.Worktree, Repository: rec.RepoCommonDir, Branch: t.Branch}
	if r.Kind == "check" {
		w.NextPoll = now
	}
	s.Wait = w
	return after
}

func (d *Daemon) finishControlAdvance(t *ticket.Ticket, after pipeline.GraphAdvance) error {
	prepareActionAdvance(d.config(), t, &after, false)
	return d.installControlAdvance(t, after)
}

// A pending control wait never creates a physical invocation or a history row.
func (d *Daemon) installControlAdvance(t *ticket.Ticket, after pipeline.GraphAdvance) error {
	before := t.Clone()
	if err := d.prepareControlWait(t, &after); err != nil {
		return err
	}
	if after.Wait != nil {
		w := after.State.Wait
		_ = t.SetField("branch", w.Branch)
		if ticket.IsPluginWaitKind(w.Kind) {
			_ = t.SetField("claimed_by", d.instanceName)
		}
	}
	if err := installGraphAdvance(t, after); err != nil {
		return err
	}
	if after.Status == ticket.StatusDone {
		_ = t.SetField("completed_at", d.waitNow())
		if err := d.persistControlCleanup(t); err != nil {
			return err
		}
	}
	return d.persistControlTransition(before, t)
}

func (d *Daemon) prepareControlWait(t *ticket.Ticket, after *pipeline.GraphAdvance) error {
	if after.Wait == nil || after.State.Wait != nil {
		return nil
	}
	w, err := d.armControlWait(t, after.Wait, after.State)
	if err != nil {
		arming := &waitArmingError{node: after.Wait.ID, err: err}
		if _, ok := errors.AsType[*waitInputError](err); !ok {
			return arming
		}
		// Keep the producer's result even when the next wait cannot bind its inputs.
		w.Disarmed = true
		if len(after.Wait.Inputs) != 0 {
			w.Inputs = &ticket.WorkflowInputs{Bindings: slices.Clone(after.Wait.Inputs), Producer: after.State.Producer.Clone()}
		}
		after.Reason = arming.Error() + "; use workflow-restart to arm the wait again"
	}
	after.State.Version, after.State.Wait = 2, w
	return nil
}

type waitArmingError struct {
	node string
	err  error
}

func (e *waitArmingError) Error() string {
	return fmt.Sprintf("arm workflow wait %q: %v", e.node, e.err)
}
func (e *waitArmingError) Unwrap() error { return e.err }

func (d *Daemon) armControlWait(t *ticket.Ticket, node *config.WorkflowNode, state *ticket.GraphState) (*ticket.WorkflowWait, error) {
	cfg := d.config()
	branch := effectiveClaimBranch(cfg, t)
	repo := expandTilde(t.Path)
	deliveryRepo, err := node.GitHubDeliveryRepo()
	if err != nil {
		return nil, err
	}
	common, err := worktree.CommonDir(repo)
	var path string
	if err == nil {
		if holder, exists := d.branchHolderLocked(common + "\x00" + branch); exists && holder != t.ID {
			return nil, fmt.Errorf("branch reserved by ticket %s", holder)
		}
		path, err = controlWaitCheckout(repo, common, branch)
	}
	if err != nil && deliveryRepo == "" && len(node.Inputs) == 0 && len(node.Bindings) == 0 {
		return nil, err
	}
	// Entry human waits need no checkout; repository identity still reserves the branch.
	if path == "" && node.Mode == "deployment" {
		return nil, fmt.Errorf("deployment wait requires an existing worktree")
	}
	now := d.waitNow()
	w := &ticket.WorkflowWait{ID: newSessionID(), Kind: node.Mode, Phase: "pending", ExecutionID: state.ExecutionID,
		NodeID: node.ID, VisitID: state.VisitID, RequestedAt: now, Worktree: path, Repository: common, Branch: branch,
		Environment: node.Environment, DeliveryCommitRequired: deliveryRepo != "", FrozenBindings: maps.Clone(state.FrozenBindings)}
	if node.Timeout.Duration > 0 {
		w.Deadline = now.Add(node.Timeout.Duration)
	}
	if err != nil {
		return w, &waitInputError{err}
	}
	if node.Mode == "deployment" {
		if pr := t.PullRequest(); pr != nil {
			ctx := context.Background()
			if err := d.checkStoredPullRequestCheckout(ctx, cfg, t, repo, path, pr); err != nil {
				return nil, err
			}
			if err := worktree.CheckPullRequestHead(ctx, path, pr.Head); err != nil {
				return nil, err
			}
		}
		if b := t.GitBranch(); b != nil {
			if err := d.checkStoredTicketCheckout(cfg, t, repo, path); err != nil {
				return nil, err
			}
			if err := worktree.CheckBranchHead(context.Background(), path, b.SHA); err != nil {
				return nil, err
			}
		}
		w.Repository, w.RequiredCommit, err = worktree.DeploymentEvidence(repo, path)
	} else if ticket.IsPluginWaitKind(node.Mode) {
		err = armPluginWait(cfg, *node, t, state, w, now, deliveryRepo)
	}
	return w, err
}

func controlWaitCheckout(repo, common, branch string) (string, error) {
	path, err := worktree.FindWorktreeForBranch(repo, branch)
	if err != nil || path == "" {
		return "", err
	}
	// Git can list a deleted checkout until it prunes the registration.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("workflow wait worktree is unavailable: %w", err)
	}
	checkoutRepo, err := worktree.CommonDir(path)
	if err != nil {
		return "", fmt.Errorf("workflow wait worktree is unavailable: %w", err)
	}
	if checkoutRepo != common {
		return "", fmt.Errorf("workflow wait worktree belongs to a different repository")
	}
	return path, nil
}

func (d *Daemon) patchWorkflowWait(snapshot *ticket.Ticket, path string, patch func(*ticket.Ticket) error) (*ticket.Ticket, error) {
	return d.patchWorkflowWaitContext(context.Background(), snapshot, path, patch)
}

func (d *Daemon) patchWorkflowWaitContext(ctx context.Context, snapshot *ticket.Ticket, path string, patch func(*ticket.Ticket) error) (*ticket.Ticket, error) {
	return d.patchWorkflowWaitGraphContext(ctx, snapshot, path, func(t *ticket.Ticket, _ *config.WorkflowGraph) error { return patch(t) })
}

func (d *Daemon) patchWorkflowWaitGraph(snapshot *ticket.Ticket, path string, patch func(*ticket.Ticket, *config.WorkflowGraph) error) (*ticket.Ticket, error) {
	return d.patchWorkflowWaitGraphContext(context.Background(), snapshot, path, patch)
}

func (d *Daemon) patchWorkflowWaitGraphContext(ctx context.Context, snapshot *ticket.Ticket, path string, patch func(*ticket.Ticket, *config.WorkflowGraph) error) (*ticket.Ticket, error) {
	var saved *ticket.Ticket
	err := d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		t := st.Ticket
		graph, err := d.checkWorkflowWaitSnapshot(d.config(), snapshot, path, st)
		if err != nil {
			return err
		}
		s := t.GraphState.Clone()
		s.Revision++
		_ = t.SetField("graph_state", s)
		if err := patch(t, graph); err != nil {
			return err
		}
		if err := t.SetField("graph_state", t.GraphState); err != nil {
			return err
		}
		st.GuardFile = true
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = t.Clone()
		return nil
	})
	if err == nil {
		d.broadcastTicketUpdateLocking(snapshot.ID)
	}
	return saved, err
}

// A sync can replace the ticket during Git inspection despite the board lock.
func checkWaitFile(repo app.MutationRepository, st *app.StoredTicket) error {
	current, err := repo.Get(st.Ticket.ID)
	if err != nil {
		return err
	}
	if current.FilePath != st.FilePath || current.FileDigest != st.FileDigest {
		return errExecutionChanged
	}
	return nil
}

func (d *Daemon) checkWorkflowWaitSnapshot(cfg *config.Config, snapshot *ticket.Ticket, path string, st *app.StoredTicket) (*config.WorkflowGraph, error) {
	t := st.Ticket
	w, before := workflowWait(t), workflowWait(snapshot)
	if w == nil || before == nil || st.FilePath != path || t.Path != snapshot.Path || t.Branch != snapshot.Branch || t.Pipeline != snapshot.Pipeline || !d.ownsControlSource(t, w) || t.IsRunning() || t.InvocationID != "" ||
		t.GraphState.ExecutionID != snapshot.GraphState.ExecutionID || t.GraphState.Revision != snapshot.GraphState.Revision || w.ID != before.ID || w.ExecutionID != t.GraphState.ExecutionID || w.NodeID != t.Stage || t.GraphState.Revision == math.MaxUint64 {
		return nil, errExecutionChanged
	}
	if t.GraphState.DefinitionFingerprint != snapshot.GraphState.DefinitionFingerprint ||
		!maps.Equal(w.FrozenBindings, before.FrozenBindings) || !sameWorkflowEvidence(t.GraphState, snapshot.GraphState) {
		return nil, errExecutionChanged
	}
	if workflowControlPending(cfg, t.ID) || w.Kind != before.Kind ||
		(ticket.IsPluginWaitKind(w.Kind) && (ticketBase(t) != ticketBase(snapshot) || w.RequiredCommit != before.RequiredCommit)) {
		return nil, errExecutionChanged
	}
	graph, err := validatedWaitGraph(cfg, t)
	if err != nil {
		return nil, err
	}
	if _, err := loadExecution(cfg, t.ID); !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("workflow invocation journal must retire before wait progress")
	}
	return graph, nil
}

func (d *Daemon) enqueueWorkflowContinuation(t *ticket.Ticket) {
	if t == nil || t.Status != ticket.StatusTodo || !d.ownsWorkflowReservation(t) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts, ok := d.tickets[t.ID]; ok && d.ownsWorkflowReservation(ts.ticket) && ts.ticket.GraphState.Continuation {
		d.enqueue(ts.ticket)
	}
}
func wakeWorkflowAgent(t *ticket.Ticket, reason string) error {
	s, w := t.GraphState, t.GraphState.Wait
	s.WakeCount++
	s.Wake = &ticket.WakeContext{Reason: reason, Output: w.Output, Count: s.WakeCount, Next: w.Next, WaitID: w.ID, Receipt: w.Receipt.Clone()}
	s.Continuation = true
	w.Phase = "ready"
	w.PollID = ""
	if err := t.SetField("graph_state", s); err != nil {
		return err
	}
	_ = t.SetField("last_error", "")
	return t.SetField("status", string(ticket.StatusTodo))
}
func (d *Daemon) applyWaitReason(t *ticket.Ticket, reason string) error {
	w := t.GraphState.Wait
	if w.Kind == "human" || w.Kind == "deployment" {
		after := pipeline.ReleaseGraphWait(d.config().Pipelines[t.Pipeline].Graph, t.Stage, t.GraphState, "timeout")
		if after.Rejected {
			return fmt.Errorf("release wait: %s", after.Reason)
		}
		if after.Next != nil || after.Condition != nil {
			after.State.Continuation = true
		}
		if after.Condition != nil || (after.Next != nil && after.Next.Type == "agent") {
			after.State.Wake = &ticket.WakeContext{Reason: reason, WaitID: w.ID}
		}
		return d.finishControlAdvance(t, after)
	}
	return wakeWorkflowAgent(t, reason)
}
func (d *Daemon) workflowControlOnlyLocked(t *ticket.Ticket) bool {
	graph := d.config().Pipelines[t.Pipeline].Graph
	if graph == nil || t.InvocationID != "" {
		return false
	}
	stage := t.Stage
	if stage == "" {
		stage = graph.Entry
	}
	node, ok := graph.Node(stage)
	return ok && (node.Type == "wait" || node.Type == "end")
}
func (d *Daemon) workflowWaitLoop(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	// One worker and one coalesced request keep deployment Git-history checks
	// off the timer path without queuing a scan for every wake.
	events := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-events:
				d.reconcileWorkflowEventsContext(ctx)
			}
		}
	}()
	defer func() { cancel(); <-done }()
	for ctx.Err() == nil {
		d.reconcileControlTransitions()
		next := d.reconcileWorkflowWaits(ctx)
		d.reconcileControlCleanup()
		select {
		case events <- struct{}{}:
		default:
		}
		clock := d.workflowClock
		if clock == nil {
			clock = realWorkflowWaitClock{}
		}
		timer := clock.NewTimer(max(next.Sub(d.waitNow()), 10*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		case <-d.workflowWaitWake:
		}
		timer.Stop()
	}
}
func (d *Daemon) workflowProbeQueuedLocked(id string) bool {
	for _, job := range d.workflowProbeJobs {
		if job.snapshot.ID == id {
			return true
		}
	}
	return false
}

// A live probe still needs the deadline timer so it can be cancelled. A
// recovered probe cannot be cancelled; wait for its recovery handoff instead.
func (d *Daemon) workflowWaitRecoveryPendingLocked(id string) bool {
	if p := d.workflowProbes[id]; p != nil {
		return p.retained
	}
	return d.workflowProbeRecoveryPendingLocked(id)
}

func (d *Daemon) nextWorkflowWaitLocked(now time.Time, releases workflowReleaseIndex) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	delay := time.Minute
	for key, at := range d.workflowWaitRetries {
		if !at.After(now) {
			delete(d.workflowWaitRetries, key)
			continue
		}
		if ts := d.tickets[key.ticketID]; ts != nil {
			if w := workflowReservation(ts.ticket); w != nil && !d.ownsControlSource(ts.ticket, w) {
				continue
			}
		}
		delay = min(delay, max(at.Sub(now), 10*time.Millisecond))
	}
	for id, ts := range d.tickets {
		w := workflowWait(ts.ticket)
		if w == nil || !d.ownsControlSource(ts.ticket, w) || w.Disarmed || ts.ticket.IsRunning() || w.Phase == "ready" || w.Phase == "recovery_required" || d.workflowWaitRecoveryPendingLocked(id) {
			continue
		}
		if d.waitDecisionSaved(ts.ticket, ts.filePath, releases) || d.workflowWaitRetries[currentWorkflowWaitKey(ts.ticket)].After(now) {
			continue
		}
		deadline := w.Deadline
		if ticket.IsPluginWaitKind(w.Kind) {
			if p := d.workflowPluginPolls[id]; p != nil && p.callCtx.Err() != nil {
				deadline = time.Time{}
			}
		}
		times := []time.Time{deadline, w.Until}
		if !d.workflowProbeActiveLocked(id) && !d.workflowProbeQueuedLocked(id) && d.workflowPluginPolls[id] == nil {
			times = append(times, w.NextPoll)
		}
		for _, at := range times {
			if !at.IsZero() {
				delay = min(delay, max(at.Sub(now), 10*time.Millisecond))
			}
		}
	}
	return delay
}
func (d *Daemon) reconcileWorkflowWaits(ctx context.Context) time.Time {
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	releases := d.reconcileWorkflowWaitsLocked(ctx)
	now := d.waitNow()
	return now.Add(d.nextWorkflowWaitLocked(now, releases))
}

func (d *Daemon) reconcileWorkflowWaitsLocked(ctx context.Context) workflowReleaseIndex {
	snapshots, recoveries := d.snapshotWorkflowWaits()
	for _, key := range recoveries {
		if ctx.Err() == nil && !d.workflowWaitRetries[key].After(d.waitNow()) {
			d.retryWorkflowProbe(ctx, key)
		}
	}
	var releases workflowReleaseIndex
	for _, ts := range snapshots {
		if w := workflowWait(ts.ticket); w != nil && (w.Kind == "human" || w.Kind == "deployment") && workflowWaitArmed(ts.ticket, w) {
			releases = d.indexAcceptedWaitReleases()
			break
		}
	}
	slices.SortFunc(snapshots, func(a, b *ticketState) int {
		if a.ticket.ID < b.ticket.ID {
			return -1
		}
		if a.ticket.ID > b.ticket.ID {
			return 1
		}
		return 0
	})
	for _, ts := range snapshots {
		if ctx.Err() != nil {
			break
		}
		t, w := ts.ticket, workflowReservation(ts.ticket)
		if !workflowWaitArmed(t, w) || d.waitDecisionSaved(t, ts.filePath, releases) {
			continue
		}
		now := d.waitNow()
		if t.GraphState.Wait != nil && d.workflowWaitRetries[currentWorkflowWaitKey(t)].After(now) {
			continue
		}
		if err := d.validateWaitProgress(t, w); err != nil {
			d.pauseInvalidWorkflowWait(t, ts.filePath, err.Error())
			continue
		}
		if t.GraphState.Continuation {
			d.enqueueWorkflowContinuation(t)
			continue
		}
		now = d.waitNow()
		reason := ""
		if !w.Deadline.IsZero() && !now.Before(w.Deadline) {
			reason = "deadline"
		} else if w.Kind == "timer" && !now.Before(w.Until) {
			reason = "timer"
		}
		if d.workflowPollInFlight(t.ID, reason != "") {
			continue
		}
		if reason != "" {
			d.expireWorkflowWait(t, ts.filePath, reason)
			continue
		}
		if !now.Before(w.NextPoll) {
			switch {
			case w.Kind == "check":
				d.queueWorkflowProbe(t, ts.filePath)
			case ticket.IsPluginWaitKind(w.Kind) && w.Phase == "pending":
				d.startPluginWaitPoll(ctx, t, ts.filePath)
			}
		}
	}
	return releases
}

func (d *Daemon) expireWorkflowWait(t *ticket.Ticket, path, reason string) {
	plugin := ticket.IsPluginWaitKind(t.GraphState.Wait.Kind)
	saved, err := d.patchWorkflowWaitGraph(t, path, func(current *ticket.Ticket, graph *config.WorkflowGraph) error {
		// Recheck under the mutation lock: the wait scan may have
		// taken its snapshot before a probe reserved the ticket.
		if d.workflowProbeActiveLocked(current.ID) || d.workflowProbeRecoveryPendingLocked(current.ID) {
			return errExecutionChanged
		}
		if plugin {
			if d.pluginReleasePending(t) {
				return errExecutionChanged
			}
			return d.expirePluginWait(current, graph)
		}
		// Another daemon can accept a release after the shared scan. This
		// callback holds the board lock; t has the checked, pre-increment revision.
		if err := d.checkWaitHasNoBoardReceipt(t, path); err != nil {
			return err
		}
		err := d.applyWaitReason(current, reason)
		if arming, ok := errors.AsType[*waitArmingError](err); ok {
			return disarmDeclaredWait(current, fmt.Sprintf("workflow wait timeout: %v. After fixing the destination, use Retry on this ticket to resume the timeout path.", arming))
		}
		return err
	})
	if err == nil {
		delete(d.workflowWaitRetries, currentWorkflowWaitKey(t))
		d.enqueueWorkflowContinuation(saved)
	} else if !errors.Is(err, errExecutionChanged) {
		d.deferWorkflowWaitRetry(currentWorkflowWaitKey(t))
		d.ticketLog(t.ID).Error("expire workflow wait", "err", err)
	}
}

func (d *Daemon) workflowPollInFlight(id string, expiring bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	active, pluginPoll := d.workflowProbes[id], d.workflowPluginPolls[id]
	if expiring {
		if pluginPoll != nil {
			// Stop the call, but let its worker apply an on-time result.
			pluginPoll.cancelCall()
		}
		if active != nil && active.cancel != nil {
			active.cancel()
		}
	}
	return active != nil || pluginPoll != nil
}

func (d *Daemon) snapshotWorkflowWaits() ([]*ticketState, []workflowWaitKey) {
	d.mu.Lock()
	defer d.mu.Unlock()
	canPoll := func(id, waitID string) bool {
		ts := d.tickets[id]
		if ts == nil {
			return false
		}
		w := workflowWait(ts.ticket)
		return w != nil && w.ID == waitID && !w.Disarmed && d.ownsControlSource(ts.ticket, w)
	}
	for id, p := range d.workflowProbes {
		if p.cancel != nil && !canPoll(id, p.waitID) {
			p.cancel()
		}
	}
	for id, p := range d.workflowPluginPolls {
		if !canPoll(id, p.waitID) {
			p.cancel()
		}
	}
	var snapshots []*ticketState
	var recoveries []workflowWaitKey
	for id, ts := range d.tickets {
		t := ts.ticket
		if !d.ownsWorkflowReservation(t) || t.IsRunning() || t.InvocationID != "" {
			continue
		}
		if d.workflowWaitRecoveryPendingLocked(id) {
			if w := workflowWait(t); w != nil && w.Kind == "check" && w.Phase != "recovery_required" {
				recoveries = append(recoveries, currentWorkflowWaitKey(t))
			}
			continue
		}
		snapshots = append(snapshots, &ticketState{ticket: t.Clone(), filePath: ts.filePath})
	}
	return snapshots, recoveries
}

func (d *Daemon) waitDecisionSaved(t *ticket.Ticket, path string, releases workflowReleaseIndex) bool {
	w := workflowWait(t)
	if w == nil {
		return false
	}
	switch {
	case w.Kind == "human" || w.Kind == "deployment":
		return releases.err != nil || releases.owns(t, path) || workflowControlPending(d.config(), t.ID)
	case ticket.IsPluginWaitKind(w.Kind):
		return workflowControlPending(d.config(), t.ID) || d.pluginReleasePending(t)
	default:
		return false
	}
}

func (d *Daemon) checkWaitHasNoBoardReceipt(t *ticket.Ticket, path string) error {
	if w := workflowWait(t); w != nil && (w.Kind == "human" || w.Kind == "deployment") {
		if err := d.checkAcceptedWaitRelease(t, path, ""); err != nil {
			if errors.Is(err, web.ErrInvalidState) {
				return errExecutionChanged
			}
			return err
		}
	}
	return nil
}

func validatedWaitGraph(cfg *config.Config, t *ticket.Ticket) (*config.WorkflowGraph, error) {
	graph := cfg.Pipelines[t.Pipeline].Graph
	if err := config.ValidateWorkflowFields(graph, t.GraphState); err != nil {
		return nil, err
	}
	if graph != nil {
		if fingerprint, err := workflowFingerprint(cfg, t, graph); err == nil && fingerprint == t.GraphState.DefinitionFingerprint {
			return graph, nil
		}
	}
	return nil, fmt.Errorf("workflow definition changed; restore it before continuing")
}

func (d *Daemon) validateWaitProgress(t *ticket.Ticket, w *ticket.WorkflowWait) error {
	graph, err := validatedWaitGraph(d.config(), t)
	if err != nil {
		return err
	}
	if t.GraphState.Wait != nil {
		if err := app.ValidateWorkflowWaitEvidence(graph, t, t.GraphState); err != nil {
			return err
		}
	}
	return validateWaitWorkspaceProgress(t, w)
}

func validateWaitWorkspaceProgress(t *ticket.Ticket, w *ticket.WorkflowWait) error {
	if w.Worktree != "" || (w.Kind != "human" && w.Kind != "deployment" && !ticket.IsPluginWaitKind(w.Kind)) {
		return validateWaitWorkspace(t, w)
	}
	common, err := worktree.CommonDir(expandTilde(t.Path))
	if err != nil || common != w.Repository || w.Branch != t.Branch {
		return fmt.Errorf("workflow wait workspace identity changed")
	}
	return nil
}
func (d *Daemon) pauseInvalidWorkflowWait(snapshot *ticket.Ticket, path, reason string) {
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		t := st.Ticket
		w, before := workflowReservation(t), workflowReservation(snapshot)
		if w == nil || before == nil || st.FilePath != path || t.Path != snapshot.Path || t.Branch != snapshot.Branch || t.Pipeline != snapshot.Pipeline || t.Stage != snapshot.Stage ||
			w.ID != before.ID || t.GraphState.ExecutionID != snapshot.GraphState.ExecutionID || t.GraphState.Revision != snapshot.GraphState.Revision || t.IsRunning() {
			return errExecutionChanged
		}
		if !d.ownsControlSource(t, w) || workflowControlPending(d.config(), t.ID) || (ticket.IsPluginWaitKind(w.Kind) && d.pluginReleasePending(t)) {
			return errExecutionChanged
		}
		if err := d.checkWaitHasNoBoardReceipt(t, st.FilePath); err != nil {
			return err
		}
		s := t.GraphState.Clone()
		s.Revision++
		if s.Wait != nil {
			s.Wait.Disarmed = true
		}
		_ = t.SetField("graph_state", s)
		_ = t.SetField("last_error", reason)
		_ = t.SetField("status", string(ticket.StatusPaused))
		d.cancelWorkflowProbeLocked(t.ID)
		st.GuardFile = true
		return repo.Save(st)
	})
	if err == nil {
		d.broadcastTicketUpdateLocking(snapshot.ID)
	}
}

// workflowWorktreeHolder explains why a workflow wait, an action or a workflow
// probe holds the worktree at path. Anything it cannot check counts as a
// holder. Cleanup also runs inside recovery's mutex, so it reads durable
// reservations.
func (d *Daemon) workflowWorktreeHolder(repoPath, path string) error {
	unknown := func(err error) error {
		return fmt.Errorf("cannot check the workflow reservations of the worktree: %w", err)
	}
	common, err := worktree.CommonDir(repoPath)
	if err != nil {
		return unknown(err)
	}
	target, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return unknown(err)
	}
	owns := func(w *ticket.WorkflowWait) (bool, error) {
		if w == nil || w.Repository != common {
			return false, nil
		}
		candidate := w.Worktree
		if candidate == "" {
			var err error
			if candidate, err = worktree.FindWorktreeForBranch(repoPath, w.Branch); err != nil {
				return true, err
			}
		}
		if candidate == "" {
			return false, nil
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if errors.Is(err, os.ErrNotExist) {
			// A path that does not exist cannot name the existing target.
			return false, nil
		}
		return err != nil || resolved == target, err
	}
	held := func(holder string, err error) error {
		if err != nil {
			return unknown(fmt.Errorf("%s: %w", holder, err))
		}
		return fmt.Errorf("worktree is reserved by %s", holder)
	}
	entries, err := os.ReadDir(expandTilde(d.config().TicketsDir))
	if err != nil {
		return unknown(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		t, readErr := ticket.ParseFile(filepath.Join(expandTilde(d.config().TicketsDir), entry.Name()))
		if errors.Is(readErr, frontmatter.ErrNoFrontmatter) {
			// A file without frontmatter, such as a note kept beside the
			// tickets, is not a ticket and holds no wait.
			continue
		}
		if readErr != nil {
			return unknown(readErr)
		}
		if owned, err := owns(workflowReservation(t)); owned {
			return held("the workflow wait of ticket "+t.ID, err)
		}
		if a := t.ActionRun; a != nil {
			if owned, err := owns(&ticket.WorkflowWait{Repository: a.Repository, Worktree: a.Worktree, Branch: a.Branch}); owned {
				return held(fmt.Sprintf("action %s of ticket %s", a.ID, t.ID), err)
			}
		}
	}
	journals, err := filepath.Glob(filepath.Join(expandTilde(d.config().LogsDir), "*", "workflow-probe.json"))
	if err != nil {
		return unknown(err)
	}
	for _, journal := range journals {
		data, readErr := os.ReadFile(journal)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return unknown(readErr)
		}
		var j workflowProbeJournal
		if err := json.Unmarshal(data, &j); err != nil {
			return unknown(fmt.Errorf("%s: %w", journal, err))
		}
		if j.Active != nil {
			if owned, err := owns(j.Active.Wait); owned {
				return held("the workflow probe of ticket "+j.TicketID, err)
			}
		}
	}
	return nil
}

func controlCleanupPath(cfg *config.Config, id string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), id, "workflow-cleanup.json")
}
func (d *Daemon) persistControlCleanup(t *ticket.Ticket) error {
	// Agent finalization already journals its cleanup; this also covers release-only completion.
	data, err := t.Marshal()
	if err != nil {
		return err
	}
	path := controlCleanupPath(d.config(), t.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0600)
}
func (d *Daemon) reconcileControlCleanup() {
	d.mu.Lock()
	candidates := make(map[string]string)
	for id, ts := range d.tickets {
		if ts.ticket.Status == ticket.StatusDone && ts.ticket.GraphState != nil {
			candidates[id] = ts.filePath
		}
	}
	d.mu.Unlock()
	for id, filePath := range candidates {
		d.reconcileTicketControlCleanup(id, filePath)
	}
}

func (d *Daemon) reconcileTicketControlCleanup(id, filePath string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.config()
	path := controlCleanupPath(cfg, id)
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	saved, err := ticket.ParseBytes(data)
	if err != nil || saved.ID != id || saved.Status != ticket.StatusDone || saved.GraphState == nil || !d.controlCleanupCurrentLocked(saved) {
		return
	}
	current := d.readTerminalCleanupTicketLocked(saved, filePath)
	if current == nil {
		return
	}
	d.cleanupWorktreeLocked(d.ticketLog(id), current, "")
	remaining, err := worktree.FindWorktreeForBranch(expandTilde(current.Path), ticketBranch(cfg, current))
	if err == nil && remaining == "" {
		_ = os.Remove(path)
	}
}

// controlCleanupCurrentLocked reports whether snapshot is still the saved,
// finished execution. Requires d.mu, which a restart holds while it saves.
func (d *Daemon) controlCleanupCurrentLocked(snapshot *ticket.Ticket) bool {
	ts, ok := d.tickets[snapshot.ID]
	return ok && ts.ticket.Status == ticket.StatusDone && !graphExecutionChanged(snapshot, ts.ticket)
}
