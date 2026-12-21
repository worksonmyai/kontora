package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	publicationPullRequest = "pull_request"
	publicationLocal       = "local"
	// Child events wake parked supervisors directly. The interval only catches
	// changes no event reports, such as a dependency resolved on another board.
	supervisorReconcileInterval = 30 * time.Second
)

func (d *Daemon) signalSupervisors() {
	if d.supervisorWake == nil {
		return
	}
	select {
	case d.supervisorWake <- struct{}{}:
	default:
	}
}

func (d *Daemon) supervisorLoop(ctx context.Context) {
	ticker := time.NewTicker(supervisorReconcileInterval)
	defer ticker.Stop()
	for {
		d.reconcileSupervisors(ctx)
		select {
		case <-ctx.Done():
			return
		case <-d.supervisorWake:
		case <-ticker.C:
		}
	}
}

// reconcileSupervisors wakes parked epics that can make progress and
// re-admits accepted wakes whose queue entry did not survive a restart.
func (d *Daemon) reconcileSupervisors(ctx context.Context) {
	d.mu.Lock()
	var parked []string
	for id, ts := range d.tickets {
		t := ts.ticket
		if !t.IsAgentEpic() || t.SupervisorState == nil || d.supervisorBusyLocked(id) {
			continue
		}
		switch {
		case t.Status == ticket.StatusPaused && t.SupervisorState.Armed():
			parked = append(parked, id)
		case t.Status == ticket.StatusTodo && t.SupervisorState.Ready != nil && !d.queued[id]:
			d.enqueue(t)
		}
	}
	d.mu.Unlock()
	for _, id := range parked {
		if ctx.Err() != nil {
			return
		}
		d.wakeSupervisor(ctx, id)
	}
}

// supervisorBusyLocked reports any execution, claim or retained reservation.
// A wake must never start a replacement while the previous turn may run.
func (d *Daemon) supervisorBusyLocked(id string) bool {
	_, running := d.running[id]
	_, retained := d.recoveredReservations[id]
	_, live := d.liveRuns[id]
	return running || retained || live || d.executions[id] != nil || d.launchBlocksRecovery(id)
}

func (d *Daemon) wakeSupervisor(ctx context.Context, id string) {
	woke := false
	err := d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if !t.IsAgentEpic() || t.Status != ticket.StatusPaused || !t.SupervisorState.Armed() || t.InvocationID != "" || d.supervisorBusyLocked(id) {
			return nil
		}
		reason, err := d.supervisorWakeReasonLocked(repo, t)
		if err != nil || reason == "" {
			return err
		}
		if err := admitSupervisorTurn(t, reason); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		d.enqueue(t)
		woke = true
		return nil
	})
	if err != nil {
		d.ticketLog(id).Warn("supervisor wake check failed", "err", err)
		return
	}
	if woke {
		d.broadcastTicketUpdateLocking(id)
	}
}

func admitSupervisorTurn(t *ticket.Ticket, reason string) error {
	state := supervisorStateOf(t)
	state.Wait = nil
	state.Ready = &ticket.SupervisorReady{Reason: reason, At: time.Now().UTC()}
	if err := setSupervisorState(t, state); err != nil {
		return err
	}
	if err := t.SetField("status", string(ticket.StatusTodo)); err != nil {
		return err
	}
	return t.SetField("last_error", "")
}

// supervisorWakeReasonLocked compares watched children with their baseline.
// Only outcome changes count, so note edits and stage progress cannot loop.
func (d *Daemon) supervisorWakeReasonLocked(repo app.MutationRepository, epic *ticket.Ticket) (string, error) {
	state := epic.SupervisorState
	if state.Undelivered() {
		return "operator replied", nil
	}
	for _, watch := range state.Wait.Children {
		child, err := repo.Get(watch.ID)
		var current string
		switch {
		case err == nil:
			// Read dependencies from disk like the turn baseline, so the two agree.
			ready := d.dependenciesReadyLocked(child.Ticket, func(id string) *ticket.Ticket {
				if dep, err := repo.Get(id); err == nil {
					return dep.Ticket
				}
				return nil
			})
			current = supervisorWakeState(supervisorChildState(child.Ticket, epic.ID, ready))
		case isNotFound(err):
			current = supervisorChildState(nil, epic.ID, false)
		default:
			return "", err
		}
		if current != watch.State {
			return fmt.Sprintf("child %s changed from %s to %s", watch.ID, watch.State, current), nil
		}
	}
	return "", nil
}

func isNotFound(err error) bool {
	return errors.Is(err, app.ErrNotFound)
}

// SupervisorReply saves one answer and, when the wait is armed, queues a turn.
func (d *Daemon) SupervisorReply(id string, req web.SupervisorReplyRequest) (web.SupervisorReplyResult, error) {
	release, err := d.ordinaryMutationAdmissionContext(context.Background(), id)
	if err != nil {
		return web.SupervisorReplyResult{}, err
	}
	defer release()
	var result web.SupervisorReplyResult
	err = d.withTicketMutation(func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if !t.IsAgentEpic() || t.SupervisorState == nil {
			return fmt.Errorf("%w: %s has no supervisor question", web.ErrInvalidState, id)
		}
		state := t.SupervisorState.Clone()
		if saved := state.Answered(req.QuestionID, req.Revision); saved != nil {
			if saved.Answer != req.Answer {
				return fmt.Errorf("%w: this question already has a different answer", web.ErrInvalidState)
			}
			result = replyResult(*saved, true, false)
			return nil
		}
		q := state.Question
		if q == nil || q.ID != req.QuestionID || q.Revision != req.Revision {
			return fmt.Errorf("%w: the supervisor question changed; reload the epic", web.ErrInvalidState)
		}
		decision := ticket.SupervisorDecision{QuestionID: q.ID, Revision: q.Revision, Question: q.Text, Answer: req.Answer,
			RequestID: req.RequestID, Operator: req.Operator, AnsweredAt: time.Now().UTC()}
		state.Decisions = append(state.Decisions, decision)
		if err := setSupervisorState(t, state); err != nil {
			return err
		}
		// Pause wins: a disarmed wait or a stopped epic only stores the answer.
		queued := t.Status == ticket.StatusPaused && state.Armed() && !d.supervisorBusyLocked(id)
		if queued {
			if err := admitSupervisorTurn(t, "operator replied"); err != nil {
				return err
			}
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		if queued {
			d.enqueue(t)
		}
		result = replyResult(decision, false, queued)
		return nil
	})
	if err != nil {
		return web.SupervisorReplyResult{}, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(id)
	d.signalSupervisors()
	return result, nil
}

func replyResult(d ticket.SupervisorDecision, duplicate, queued bool) web.SupervisorReplyResult {
	return web.SupervisorReplyResult{QuestionID: d.QuestionID, Revision: d.Revision, Answer: d.Answer,
		AnsweredAt: d.AnsweredAt, Duplicate: duplicate, Queued: queued}
}

// SupervisorPublication records the operator's delivery decision. It never
// starts a turn; the next turn reads it.
func (d *Daemon) SupervisorPublication(id string, req web.SupervisorPublicationRequest) (*ticket.SupervisorPublication, error) {
	release, err := d.ordinaryMutationAdmissionContext(context.Background(), id)
	if err != nil {
		return nil, err
	}
	defer release()
	var repoPath, remoteURL string
	if req.Decision == publicationPullRequest {
		d.mu.Lock()
		if ts := d.tickets[id]; ts != nil {
			repoPath = ts.ticket.Path
		}
		d.mu.Unlock()
		if repoPath == "" {
			return nil, fmt.Errorf("%w: %s has no repository path", web.ErrInvalidState, id)
		}
		if remoteURL, err = gitOutput(expandTilde(repoPath), "remote", "get-url", req.Remote); err != nil {
			return nil, fmt.Errorf("%w: remote %s: %v", web.ErrInvalidState, req.Remote, err)
		}
	}
	var out *ticket.SupervisorPublication
	err = d.withTicketMutation(func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if !t.IsAgentEpic() {
			return fmt.Errorf("%w: %s is not an activated epic", web.ErrInvalidState, id)
		}
		state := supervisorStateOf(t)
		if p := state.Publication; p != nil && p.RequestID == req.RequestID {
			if p.Decision != req.Decision || p.Remote != req.Remote || p.Repository != req.Repository || p.Head != req.Head || p.Base != req.Base {
				return fmt.Errorf("%w: request_id was used for a different decision", web.ErrInvalidState)
			}
			out = p
			return nil
		}
		if branch := epicBranch(d.config(), t); req.Decision == publicationPullRequest && req.Head != branch {
			return fmt.Errorf("%w: head must be the epic branch %s", web.ErrInvalidState, branch)
		}
		if t.Path != repoPath {
			return fmt.Errorf("%w: the epic's repository changed; reload the epic", web.ErrInvalidState)
		}
		next := &ticket.SupervisorPublication{Decision: req.Decision, Remote: req.Remote, RemoteURL: remoteURL, Repository: req.Repository,
			Head: req.Head, Base: req.Base, RequestID: req.RequestID, Operator: req.Operator, DecidedAt: time.Now().UTC()}
		// The same destination keeps its pull request across rework.
		if p := state.Publication; p != nil && p.Decision == publicationPullRequest && samePublicationDestination(p, next) {
			next.PullRequest, next.Pushed = p.PullRequest, p.Pushed
		}
		state.Publication = next
		if err := setSupervisorState(t, state); err != nil {
			return err
		}
		out = next
		return repo.Save(st)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(id)
	return out, nil
}

// epicBranch is the branch the epic has, or the one its first run will create.
func epicBranch(cfg *config.Config, t *ticket.Ticket) string {
	if strings.TrimSpace(t.Branch) != "" {
		return ticketBranch(cfg, t)
	}
	return autoTicketBranch(cfg, t)
}

func samePublicationDestination(a, b *ticket.SupervisorPublication) bool {
	return a.Remote == b.Remote && a.RemoteURL == b.RemoteURL && a.Repository == b.Repository && a.Head == b.Head && a.Base == b.Base
}

// disarmSupervisorLocked applies operator Pause to a parked or queued turn.
// Running children are not touched.
func (d *Daemon) disarmSupervisorLocked(t *ticket.Ticket) (bool, error) {
	if !t.IsAgentEpic() || t.SupervisorState == nil || t.IsRunning() {
		return false, nil
	}
	state := t.SupervisorState.Clone()
	switch {
	case t.Status == ticket.StatusPaused && state.Armed():
		state.Wait.Disarmed = true
	case t.Status == ticket.StatusTodo && state.Ready != nil:
		if err := t.SetField("status", string(ticket.StatusPaused)); err != nil {
			return false, err
		}
		d.removeQueuedLocked(t.ID)
	default:
		return false, nil
	}
	return true, setSupervisorState(t, state)
}

// resumeSupervisor is explicit Resume: it replaces any wait with a ready turn.
func resumeSupervisor(t *ticket.Ticket) error {
	if !t.IsAgentEpic() || t.SupervisorState == nil {
		return nil
	}
	state := t.SupervisorState.Clone()
	state.Wait = nil
	state.Ready = &ticket.SupervisorReady{Reason: "operator resumed", At: time.Now().UTC()}
	return setSupervisorState(t, state)
}

func supervisorInfo(t *ticket.Ticket) *web.SupervisorInfo {
	if !t.IsAgentEpic() {
		return nil
	}
	state := t.SupervisorState.Clone()
	if state == nil {
		state = &ticket.SupervisorState{}
	}
	info := &web.SupervisorInfo{Turns: state.Turns, Summary: state.Summary, Handoff: state.Handoff,
		Question: state.PendingQuestion(), Decisions: state.Decisions, Publication: state.Publication,
		Retries: state.Retries, Takeovers: state.Takeovers, Verified: state.Verified}
	if state.Ready != nil {
		info.Ready = state.Ready.Reason
	}
	if w := state.Wait; w != nil && t.Status == ticket.StatusPaused {
		info.Watching, info.Disarmed = w.Children, w.Disarmed
		info.Waiting = "children"
		if info.Question != nil {
			info.Waiting = "reply"
		}
	}
	return info
}

// supervisorReservation keeps a parked epic's branch and worktree from another
// ticket's use until the epic leaves its wait.
func supervisorReservation(t *ticket.Ticket) *ticket.SupervisorWait {
	if !t.IsAgentEpic() || t.SupervisorState == nil || t.SupervisorState.Wait == nil || t.Status != ticket.StatusPaused {
		return nil
	}
	if w := t.SupervisorState.Wait; w.Repository != "" && w.Branch != "" {
		return w
	}
	return nil
}
