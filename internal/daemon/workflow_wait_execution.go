package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

type workflowProbe struct {
	waitID, pollID string
	branchKey      string
	cancel         context.CancelFunc
	retained       bool
}
type workflowProbeJob struct {
	snapshot *ticket.Ticket
	path     string
}
type workflowProbeJournal struct {
	Snapshot    *ticket.Ticket       `json:"-"`
	TicketID    string               `json:"ticket_id"`
	ExecutionID string               `json:"execution_id"`
	WaitID      string               `json:"wait_id"`
	PollID      string               `json:"poll_id"`
	Revision    uint64               `json:"revision"`
	Path        string               `json:"path"`
	Repository  string               `json:"repository"`
	Branch      string               `json:"branch"`
	RepoPath    string               `json:"repo_path"`
	Fingerprint string               `json:"fingerprint"`
	Phase       string               `json:"phase"`
	Active      *ticket.GraphState   `json:"active"`
	After       *ticket.GraphState   `json:"after,omitempty"`
	Result      *workflowProbeResult `json:"result,omitempty"`
	Status      ticket.Status        `json:"status,omitempty"`
	LastError   string               `json:"last_error,omitempty"`
}

type workflowProbeResult struct {
	ExitCode    int       `json:"exit_code"`
	Stopped     bool      `json:"stopped"`
	Failed      bool      `json:"failed"`
	Interrupted bool      `json:"interrupted"`
	CompletedAt time.Time `json:"completed_at"`
	Output      string    `json:"output"`
	Truncated   bool      `json:"truncated"`
	LogPath     string    `json:"log_path"`
}

func workflowProbePath(cfg *config.Config, id string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), id, "workflow-probe.json")
}
func saveWorkflowProbe(cfg *config.Config, j *workflowProbeJournal) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	path := workflowProbePath(cfg, j.TicketID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0600)
}
func (d *Daemon) workflowProbeActiveLocked(id string) bool { _, ok := d.workflowProbes[id]; return ok }

// The launch record blocks progress until stop is confirmed. Then the probe
// journal still blocks progress until recovery has handled the poll's outcome.
func (d *Daemon) workflowProbeRecoveryPendingLocked(id string) bool {
	if d.launchHeld[id] != nil || d.launchBlocksRecovery(id) {
		return true
	}
	_, err := os.Lstat(workflowProbePath(d.config(), id))
	return !errors.Is(err, os.ErrNotExist)
}

func (d *Daemon) cancelWorkflowProbeLocked(id string) {
	if p := d.workflowPluginPolls[id]; p != nil {
		p.cancel()
	}
	if p := d.workflowProbes[id]; p != nil && p.cancel != nil {
		p.cancel()
	}
}
func (d *Daemon) queueWorkflowProbe(t *ticket.Ticket, path string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.workflowProbes == nil {
		d.workflowProbes = make(map[string]*workflowProbe)
	}
	if d.workflowProbeActiveLocked(t.ID) || d.workflowProbeRecoveryPendingLocked(t.ID) {
		return
	}
	for _, job := range d.workflowProbeJobs {
		if job.snapshot.ID == t.ID {
			return
		}
	}
	d.workflowProbeJobs = append(d.workflowProbeJobs, &workflowProbeJob{snapshot: t.Clone(), path: path})
	d.queueCond.Broadcast()
}
func (d *Daemon) runWorkflowProbe(ctx context.Context, job *workflowProbeJob) bool {
	var cfg *config.Config
	snapshot := job.snapshot
	w := workflowWait(snapshot)
	if w == nil || !d.ownsControlSource(snapshot, w) {
		return true
	}
	pollID := newSessionID()
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.mu.Lock()
	if d.workflowProbes == nil {
		d.workflowProbes = make(map[string]*workflowProbe)
	}
	if d.workflowProbeActiveLocked(snapshot.ID) || d.workflowProbeRecoveryPendingLocked(snapshot.ID) {
		d.mu.Unlock()
		return true
	}
	p := &workflowProbe{waitID: w.ID, pollID: pollID, cancel: cancel, branchKey: w.Repository + "\x00" + w.Branch}
	d.workflowProbes[snapshot.ID] = p
	d.mu.Unlock()
	stopped := true
	defer func() {
		d.mu.Lock()
		if !stopped {
			p.retained = true
		} else if d.workflowProbes[snapshot.ID] == p {
			delete(d.workflowProbes, snapshot.ID)
		}
		d.mu.Unlock()
		d.signalWorkflowWait()
	}()
	journal := &workflowProbeJournal{TicketID: snapshot.ID, ExecutionID: snapshot.GraphState.ExecutionID, WaitID: w.ID, PollID: pollID,
		Path: job.path, Repository: w.Repository, Branch: w.Branch, RepoPath: snapshot.Path, Fingerprint: snapshot.GraphState.DefinitionFingerprint, Phase: "launched"}
	retry := currentWorkflowWaitKey(snapshot)
	var launched *ticket.Ticket
	err := d.withTicketMutationScope(probeCtx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		cfg = d.config()
		if _, err := d.checkWorkflowWaitSnapshot(cfg, snapshot, job.path, st); err != nil {
			return err
		}
		if d.workflowProbeRecoveryPendingLocked(snapshot.ID) {
			return errExecutionChanged
		}
		t := st.Ticket
		state := t.GraphState.Clone()
		current := state.Wait
		now := d.waitNow()
		if state.Revision >= math.MaxUint64-1 {
			return errors.New("workflow probe needs two graph revisions")
		}
		if current.Disarmed || current.Phase != "pending" || now.Before(current.NextPoll) || (!current.Deadline.IsZero() && !now.Before(current.Deadline)) {
			return errExecutionChanged
		}
		if err := validateWaitWorkspace(t, current); err != nil {
			return err
		}
		if err := d.GuardTicketLaunch(t.ID, current.Repository, current.Branch, launchWorktreePath(current.Worktree)); err != nil {
			return err
		}
		if err := checkWaitFile(repo, st); err != nil {
			return err
		}
		if !current.Deadline.IsZero() && !d.waitNow().Before(current.Deadline) {
			return errExecutionChanged
		}
		st.GuardFile = true
		state.Revision++
		current.Phase, current.PollID = "probing", pollID
		pending := t.GraphState
		if err := t.SetField("graph_state", state); err != nil {
			return err
		}
		journal.Revision, journal.Active = state.Revision, state
		if err := saveWorkflowProbe(cfg, journal); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			if cleanupErr := d.undoUnstartedProbeLocked(cfg, repo, journal, pending, &retry); cleanupErr != nil {
				return errors.Join(err, cleanupErr)
			}
			return err
		}
		launched = t.Clone()
		return nil
	})
	if err != nil {
		if !errors.Is(err, errExecutionChanged) && probeCtx.Err() == nil {
			workflowEventsMu.Lock()
			d.deferWorkflowWaitRetry(retry)
			workflowEventsMu.Unlock()
			d.ticketLog(snapshot.ID).Error("prepare workflow probe", "err", err)
		}
		return true
	}
	d.broadcastTicketUpdateLocking(snapshot.ID)
	stopped = d.runPreparedWorkflowProbe(ctx, probeCtx, cfg, launched, journal)
	return stopped
}

func (d *Daemon) runPreparedWorkflowProbe(ctx, probeCtx context.Context, cfg *config.Config, snapshot *ticket.Ticket, journal *workflowProbeJournal) bool {
	w, pollID := snapshot.GraphState.Wait, journal.PollID
	timeout := workflowProbeTimeout(cfg, snapshot)
	logPath := filepath.Join(expandTilde(cfg.LogsDir), snapshot.ID, "waits", w.ID, pollID+".log")
	result, runErr := d.runTicketLaunch(probeCtx, snapshot, journal.Path, RunnerParams{Binary: "/bin/sh", Args: []string{"-c", w.Command}, Dir: w.Worktree, Timeout: timeout,
		TicketID: snapshot.ID, AttemptID: pollID, SessionName: d.tmuxSession, RequireTermination: true, LogFile: logPath,
		Env: agentEnv(cfg, config.Agent{}, d.configPath, "", snapshot.Stage, snapshot.ID)}, ticketLaunchBinding{poll: pollID})
	uncertain := errors.Is(runErr, process.ErrTerminationUncertain) || result.Termination == process.TerminationUnknown
	output, truncated := workflowProbeOutput(logPath)
	if output == "" && runErr != nil {
		output = runErr.Error()
	}
	journal.Result = &workflowProbeResult{ExitCode: result.ExitCode, Stopped: !uncertain, Failed: runErr != nil || result.Interruption != nil || result.Termination == process.TerminationNotStarted, Interrupted: ctx.Err() != nil, CompletedAt: d.waitNow(), Output: output, Truncated: truncated, LogPath: logPath}
	journal.Phase = "stopped"
	if uncertain {
		journal.Phase = "recovery_required"
	}
	if saveErr := saveWorkflowProbe(cfg, journal); saveErr != nil {
		d.pauseWorkflowProbeRecovery(snapshot, journal.Path, "could not save the previous workflow probe's stop record")
		return false
	}
	snapshot = freshWorkflowProbeTicket(snapshot, journal.Path)
	err := d.commitWorkflowProbeResult(snapshot, journal.Path, journal)
	if uncertain || (err != nil && !errors.Is(err, errExecutionChanged)) {
		if err != nil {
			d.pauseWorkflowProbeRecovery(snapshot, journal.Path, "could not save the previous workflow probe's result")
		}
		return false
	}
	if errors.Is(err, errExecutionChanged) {
		// A new owner can still replay the stopped poll for the same wait.
		current, readErr := ticket.ParseFile(journal.Path)
		w := workflowWait(current)
		if readErr == nil && current.ID == snapshot.ID && d.ownsControlSource(current, journal.Active.Wait) && (w == nil || w.PollID != pollID) {
			_ = os.Remove(workflowProbePath(cfg, snapshot.ID))
		}
	}
	return true
}

// Only the worker that has not called the runner can prove this poll never started.
// A save can fail after publication, so check both files before retiring the poll.
func (d *Daemon) undoUnstartedProbeLocked(cfg *config.Config, repo app.MutationRepository, j *workflowProbeJournal, pending *ticket.GraphState, retry *workflowWaitKey) error {
	data, err := os.ReadFile(workflowProbePath(cfg, j.TicketID))
	if err != nil {
		return err
	}
	want, err := json.Marshal(j)
	if err != nil || !bytes.Equal(data, want) {
		return errExecutionChanged
	}
	// A failed plugin sync can also prevent the rollback write until restart.
	j.Phase, j.After = "not_started", pending.Clone()
	j.After.Revision = j.Revision + 1
	if err := saveWorkflowProbe(cfg, j); err != nil {
		return err
	}
	st, err := repo.Get(j.TicketID)
	if err != nil {
		return err
	}
	t := st.Ticket
	if err := d.restoreUnstartedProbe(t, st.FilePath, j, func(next *ticket.Ticket) error {
		st.Ticket, st.GuardFile = next, true
		err := repo.Save(st)
		if errors.Is(err, ticket.ErrPublished) {
			fresh, readErr := repo.Get(j.TicketID)
			if readErr == nil && reflect.DeepEqual(fresh.Ticket.GraphState, j.After) && d.ownsControlSource(fresh.Ticket, j.Active.Wait) {
				d.setTicketState(t.ID, fresh.Ticket, fresh.FilePath)
				return nil
			}
		}
		return err
	}); err != nil {
		return err
	}
	*retry = currentWorkflowWaitKey(t)
	return nil
}

func (d *Daemon) restoreUnstartedProbe(t *ticket.Ticket, path string, j *workflowProbeJournal, save func(*ticket.Ticket) error) error {
	w := workflowWait(t)
	if w == nil || !d.ownsControlSource(t, w) || !workflowProbeMatches(t, path, j) || t.IsRunning() || t.InvocationID != "" ||
		j.After == nil || j.After.Wait == nil || j.After.Wait.ID != w.ID || j.WaitID != w.ID || j.Revision == math.MaxUint64 {
		return errExecutionChanged
	}
	pending := j.After.Clone()
	pending.Revision = j.Revision - 1
	switch {
	case reflect.DeepEqual(t.GraphState, j.Active):
		next := t.Clone()
		if err := next.SetField("graph_state", j.After.Clone()); err != nil {
			return err
		}
		if err := save(next); err != nil {
			return err
		}
		*t = *next
		d.broadcastTicketUpdate(t.ID)
	case reflect.DeepEqual(t.GraphState, pending), reflect.DeepEqual(t.GraphState, j.After):
	default:
		return errExecutionChanged
	}
	return d.retireWorkflowProbeLocked(d.config(), t.ID, j.PollID)
}

func (d *Daemon) commitWorkflowProbeResult(snapshot *ticket.Ticket, path string, journal *workflowProbeJournal) error {
	for {
		journal.Active, journal.Revision = snapshot.GraphState.Clone(), snapshot.GraphState.Revision
		_, err := d.patchWorkflowWait(snapshot, path, func(t *ticket.Ticket) error {
			current := t.GraphState.Wait
			if current.PollID != journal.PollID || current.Phase != "probing" {
				return errExecutionChanged
			}
			if err := d.applyWorkflowProbeResult(t, journal.Result); err != nil {
				return err
			}
			journal.Phase, journal.After, journal.Status, journal.LastError = "result", t.GraphState.Clone(), t.Status, t.LastError
			if !journal.Result.Stopped {
				journal.Phase = "recovery_required"
			}
			return saveWorkflowProbe(d.config(), journal)
		})
		if !errors.Is(err, errExecutionChanged) {
			if err == nil && journal.Result.Stopped {
				_ = os.Remove(workflowProbePath(d.config(), journal.TicketID))
			}
			return err
		}
		// Pause can change the revision after the final read without changing the poll that owns this result.
		next := freshWorkflowProbeTicket(snapshot, path)
		if next.GraphState.Revision <= snapshot.GraphState.Revision || next.GraphState.Wait.PollID != journal.PollID || next.GraphState.Wait.Phase != "probing" {
			return err
		}
		snapshot = next
	}
}

func workflowProbeTimeout(cfg *config.Config, t *ticket.Ticket) time.Duration {
	if graph := cfg.Pipelines[t.Pipeline].Graph; graph != nil {
		if node, ok := graph.Node(t.Stage); ok && node.Wake != nil && node.Wake.CheckTimeout.Duration > 0 {
			return node.Wake.CheckTimeout.Duration
		}
	}
	return time.Minute
}

func freshWorkflowProbeTicket(snapshot *ticket.Ticket, path string) *ticket.Ticket {
	current, err := ticket.ParseFile(path)
	if err != nil || current.GraphState == nil || current.GraphState.Wait == nil {
		return snapshot
	}
	if current.GraphState.ExecutionID != snapshot.GraphState.ExecutionID || current.GraphState.Wait.ID != snapshot.GraphState.Wait.ID || current.Path != snapshot.Path || current.Branch != snapshot.Branch || current.Pipeline != snapshot.Pipeline || current.GraphState.DefinitionFingerprint != snapshot.GraphState.DefinitionFingerprint {
		return snapshot
	}
	return current
}

func (d *Daemon) applyWorkflowProbeResult(t *ticket.Ticket, r *workflowProbeResult) error {
	s, w := t.GraphState, t.GraphState.Wait
	w.Output, w.OutputTruncated, w.LogPath = r.Output, r.Truncated, r.LogPath
	w.PollCount++
	switch {
	case !r.Stopped:
		w.Phase, w.Disarmed = "recovery_required", true
		if err := t.SetField("graph_state", s); err != nil {
			return err
		}
		return t.SetField("last_error", "cannot confirm the previous workflow probe stopped")
	case w.Disarmed || r.Interrupted:
		w.Phase, w.PollID = "pending", ""
		w.NextPoll = r.CompletedAt.Add(w.Poll)
	case !w.Deadline.IsZero() && !r.CompletedAt.Before(w.Deadline):
		return d.applyWaitReason(t, "deadline")
	case r.Failed:
		return d.applyWaitReason(t, "error")
	case r.ExitCode == 1:
		w.Phase, w.PollID = "pending", ""
		w.NextPoll = r.CompletedAt.Add(w.Poll)
	case r.ExitCode == 0:
		return d.applyWaitReason(t, "ready")
	default:
		return d.applyWaitReason(t, "error")
	}
	return t.SetField("graph_state", s)
}
func (d *Daemon) pauseWorkflowProbeRecovery(snapshot *ticket.Ticket, path, reason string) {
	_ = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		t := st.Ticket
		w, before := workflowWait(t), workflowWait(snapshot)
		if w == nil || before == nil || !d.ownsControlSource(t, w) || st.FilePath != path || t.GraphState.ExecutionID != snapshot.GraphState.ExecutionID || w.ID != before.ID {
			return errExecutionChanged
		}
		s := t.GraphState.Clone()
		s.Revision++
		s.Wait.Phase, s.Wait.Disarmed = "recovery_required", true
		_ = t.SetField("graph_state", s)
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", reason)
		st.GuardFile = true
		return repo.Save(st)
	})
}

func workflowProbeOutput(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16*1024+1))
	if err != nil {
		return "", false
	}
	truncated := len(data) > 16*1024
	if truncated {
		data = data[:16*1024]
		for len(data) > 0 && !utf8.Valid(data) {
			data = data[:len(data)-1]
		}
	}
	output := strings.ToValidUTF8(string(data), "�")
	if len(output) > 16*1024 {
		output = output[:16*1024]
		for !utf8.ValidString(output) {
			output = output[:len(output)-1]
		}
		truncated = true
	}
	return output, truncated
}
func (d *Daemon) recoverWorkflowProbes() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recoverWorkflowProbesLocked("")
}

func (d *Daemon) recoverWorkflowProbesLocked(onlyID string) {
	defer d.signalWorkflowWait()
	for id, ts := range d.tickets {
		// Until the launch reconciler confirms stop, its reservation owns
		// capacity; don't take a second slot or rewrite a replayable result.
		if p := d.workflowProbes[id]; onlyID != "" && onlyID != id || p != nil && !p.retained || d.launchBlocksRecovery(id) {
			continue
		}
		data, err := os.ReadFile(workflowProbePath(d.config(), id))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		// A claim can change after the initial scan or during launch inspection.
		t, readErr := ticket.ParseFile(ts.filePath)
		if readErr != nil || t.ID != id {
			continue
		}
		var j workflowProbeJournal
		decoded := err == nil && json.Unmarshal(data, &j) == nil && j.TicketID == id && j.Active != nil && j.Active.Wait != nil
		w := workflowWait(t)
		if w == nil && decoded {
			w = j.Active.Wait
		}
		if w == nil || !d.ownsControlSource(t, w) {
			continue
		}
		d.setTicketState(id, t, ts.filePath)
		d.reconcileRecoveredWorkflowProbeLocked(id, t, ts.filePath, &j, decoded)
	}
}

func (d *Daemon) reconcileRecoveredWorkflowProbeLocked(id string, t *ticket.Ticket, path string, j *workflowProbeJournal, decoded bool) {
	w := workflowWait(t)
	valid := decoded && workflowProbeMatches(t, path, j)
	if w == nil {
		if decoded {
			d.reconcileProbeWithoutWaitLocked(id, t, j, valid)
		}
		return
	}
	if decoded && j.Phase == "not_started" {
		if err := d.restoreUnstartedProbe(t, path, j, func(next *ticket.Ticket) error {
			return d.writeTicketLocked(next, path, notify.OriginDaemon)
		}); err != nil {
			d.ticketLog(id).Error("restore unstarted workflow probe", "err", err)
		}
		return
	}
	valid = valid && j.WaitID == w.ID && j.Repository == w.Repository
	saved := false
	save := func(next *ticket.Ticket) error {
		err := d.writeTicketLocked(next, path, notify.OriginDaemon)
		saved = saved || err == nil
		return err
	}
	defer func() {
		if saved {
			// Replay copies the accepted state into the cached ticket in place.
			d.installTicketLocked(id, d.tickets[id])
		}
	}()
	replay := valid && j.After != nil
	if valid && j.After == nil {
		replay = d.canApplyStoppedProbe(t, j)
		// Git can block while another daemon claims the ticket. Check again before replay or pause.
		fresh, err := ticket.ParseFile(path)
		if err != nil || !d.ownsControlSource(fresh, w) || executionOf(fresh) != executionOf(t) || !reflect.DeepEqual(fresh.GraphState, t.GraphState) {
			return
		}
		*t = *fresh
	}
	if replay && d.replayWorkflowProbeLocked(t, j, save) {
		d.releaseRecoveredProbeLocked(id, j.PollID)
		return
	}
	d.retainRecoveredProbeLocked(id, w, j.PollID)
	if w.Phase == "recovery_required" && w.Disarmed {
		return
	}
	state := t.GraphState.Clone()
	if valid && j.Active != nil && state.Revision+1 == j.Revision {
		state = j.Active.Clone()
	}
	state.Wait.Phase, state.Wait.Disarmed = "recovery_required", true
	state.Revision++
	next := t.Clone()
	_ = next.SetField("graph_state", state)
	_ = next.SetField("status", string(ticket.StatusPaused))
	reason := "previous workflow probe did not finish; Retry checks whether it stopped"
	if err := config.ValidateWorkflowFields(d.config().Pipelines[t.Pipeline].Graph, state); err != nil {
		reason = err.Error()
	}
	_ = next.SetField("last_error", reason)
	if save(next) == nil {
		*t = *next
	}
}

func (d *Daemon) reconcileProbeWithoutWaitLocked(id string, t *ticket.Ticket, j *workflowProbeJournal, valid bool) {
	if valid && workflowProbeMatchesRetiredWait(t, j) && (j.Phase == "not_started" || d.workflowProbeStopped(j)) {
		if err := d.retireWorkflowProbeLocked(d.config(), id, j.PollID); err != nil {
			d.ticketLog(id).Error("remove stopped workflow probe", "err", err)
		}
	} else {
		d.retainRecoveredProbeLocked(id, j.Active.Wait, j.PollID)
	}
}

func (d *Daemon) canRetryProbeLocked(id string, j *workflowProbeJournal) bool {
	if j.TicketID != id || j.Active == nil || j.Active.Wait == nil || j.PollID == "" || d.launchHeld[id] != nil || d.launchBlocksRecovery(id) {
		return false
	}
	if p := d.workflowProbes[id]; p != nil {
		if !p.retained || p.pollID != j.PollID {
			return false
		}
		// The launch reconciler owns the reservation until it hands off the stopped poll.
		if launches := d.launches.Load(); launches != nil {
			r, err := launches.Load(id)
			if !errors.Is(err, os.ErrNotExist) && (err != nil || r.Poll == p.pollID) {
				return false
			}
		}
	}
	return j.Phase == "not_started" || j.Result != nil && j.Result.Stopped
}

// Ownership can return after startup, or after the runner has saved its result.
// A journal alone does not prove that the process stopped.
func (d *Daemon) retryWorkflowProbe(ctx context.Context, key workflowWaitKey) {
	id := key.ticketID
	err := d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		data, err := os.ReadFile(workflowProbePath(d.config(), id))
		if err != nil {
			return err
		}
		var j workflowProbeJournal
		if err := json.Unmarshal(data, &j); err != nil {
			return err
		}
		if !d.canRetryProbeLocked(id, &j) {
			return nil
		}
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		w := workflowWait(t)
		if w == nil || !d.ownsControlSource(t, w) || t.IsRunning() || t.InvocationID != "" || !workflowProbeMatches(t, st.FilePath, &j) ||
			w.ID != j.WaitID || w.Repository != j.Repository || w.ID != key.waitID || t.GraphState.ExecutionID != key.executionID {
			return nil
		}
		save := func(next *ticket.Ticket) error {
			st.Ticket, st.GuardFile = next, true
			return repo.Save(st)
		}
		if j.Phase == "not_started" {
			return d.restoreUnstartedProbe(t, st.FilePath, &j, save)
		}
		if j.After == nil {
			if !d.canApplyStoppedProbe(t, &j) {
				return nil
			}
			if err := checkWaitFile(repo, st); err != nil {
				return err
			}
		}
		if !d.replayWorkflowProbeLocked(t, &j, save) {
			return fmt.Errorf("could not replay stopped poll %s", j.PollID)
		}
		if st.Ticket == t {
			// The result was already on disk, but the watcher may not have seen it.
			d.setTicketState(id, t, st.FilePath)
		}
		d.releaseRecoveredProbeLocked(id, j.PollID)
		d.broadcastTicketUpdate(id)
		return nil
	})
	if err != nil && ctx.Err() == nil && !errors.Is(err, os.ErrNotExist) {
		d.deferWorkflowWaitRetry(key)
		d.ticketLog(id).Error("recover workflow probe", "err", err)
	}
}

func (d *Daemon) canApplyStoppedProbe(t *ticket.Ticket, j *workflowProbeJournal) bool {
	w := t.GraphState.Wait
	return j.Result != nil && j.Result.Stopped && j.After == nil && w.PollID == j.PollID && w.Phase == "probing" && d.validateWaitProgress(t, w) == nil
}

func (d *Daemon) replayWorkflowProbeLocked(t *ticket.Ticket, j *workflowProbeJournal, save func(*ticket.Ticket) error) bool {
	if j.After == nil {
		next := t.Clone()
		state := next.GraphState.Clone()
		state.Revision++
		_ = next.SetField("graph_state", state)
		if d.applyWorkflowProbeResult(next, j.Result) == nil {
			j.Active, j.Revision = t.GraphState.Clone(), t.GraphState.Revision
			j.After, j.Status, j.LastError, j.Phase = next.GraphState.Clone(), next.Status, next.LastError, "result"
			if saveWorkflowProbe(d.config(), j) == nil && save(next) == nil {
				*t = *next
				_ = os.Remove(workflowProbePath(d.config(), t.ID))
				return true
			}
		}
	}
	if j.After == nil {
		return false
	}
	if reflect.DeepEqual(t.GraphState, j.After) && t.Status == j.Status && t.LastError == j.LastError {
		if j.Phase != "recovery_required" {
			_ = os.Remove(workflowProbePath(d.config(), t.ID))
			return true
		}
	} else if reflect.DeepEqual(t.GraphState, j.Active) {
		if !reflect.DeepEqual(j.Active.TicketFields, j.After.TicketFields) ||
			config.ValidateWorkflowFields(d.config().Pipelines[t.Pipeline].Graph, j.After) != nil {
			return false
		}
		next := t.Clone()
		_ = next.SetField("graph_state", j.After.Clone())
		_ = next.SetField("status", string(j.Status))
		_ = next.SetField("last_error", j.LastError)
		if save(next) == nil {
			*t = *next
			if j.Phase != "recovery_required" {
				_ = os.Remove(workflowProbePath(d.config(), t.ID))
				return true
			}
		}
	}
	return false
}

func (d *Daemon) retainRecoveredProbeLocked(id string, w *ticket.WorkflowWait, pollID string) {
	if d.workflowProbes == nil {
		d.workflowProbes = make(map[string]*workflowProbe)
	}
	if !d.workflowProbeActiveLocked(id) {
		d.workflowProbes[id] = &workflowProbe{waitID: w.ID, pollID: pollID, retained: true, branchKey: w.Repository + "\x00" + w.Branch}
		d.sem.used++
	}
}
func (d *Daemon) releaseRecoveredProbeLocked(id, pollID string) {
	if p := d.workflowProbes[id]; p != nil && p.retained && p.pollID == pollID {
		delete(d.workflowProbes, id)
		d.sem.used--
		d.queueCond.Broadcast()
	}
}

func workflowProbeMatches(t *ticket.Ticket, path string, j *workflowProbeJournal) bool {
	return t.GraphState != nil && j.TicketID == t.ID && j.ExecutionID == t.GraphState.ExecutionID &&
		sameJournalTicketPath(j.Path, path) && j.RepoPath == t.Path && j.Branch == t.Branch &&
		j.Fingerprint == t.GraphState.DefinitionFingerprint && workflowFieldsDigest(j.Active) == workflowFieldsDigest(t.GraphState)
}

func workflowProbeMatchesRetiredWait(t *ticket.Ticket, j *workflowProbeJournal) bool {
	return slices.ContainsFunc(t.GraphState.WaitHistory, func(w ticket.WorkflowWait) bool {
		return w.ID == j.WaitID && w.ExecutionID == j.ExecutionID && w.Repository == j.Repository && (w.PollID == "" || w.PollID == j.PollID)
	})
}

func (d *Daemon) workflowProbeStopped(j *workflowProbeJournal) bool {
	if j.Result != nil && j.Result.Stopped {
		return true
	}
	if j.PollID == "" {
		return false
	}
	launches, err := d.ticketLaunchJournal()
	if err != nil {
		return false
	}
	r, err := launches.Load(j.TicketID)
	return err == nil && r.State == launchjournal.Stopped && r.Poll == j.PollID &&
		(r.Instance == "" || r.Instance == d.instanceName)
}

func (d *Daemon) reconcileProbeForRunLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket) error {
	t := st.Ticket
	p := d.workflowProbes[t.ID]
	if p != nil && !p.retained {
		return fmt.Errorf("%w: wait for the previous workflow probe to stop", web.ErrInvalidState)
	}
	data, err := os.ReadFile(workflowProbePath(cfg, t.ID))
	if err != nil {
		return fmt.Errorf("%w: read previous workflow probe: %v", web.ErrInvalidState, err)
	}
	var j workflowProbeJournal
	if json.Unmarshal(data, &j) != nil || !workflowProbeMatches(t, st.FilePath, &j) || j.PollID == "" ||
		(p != nil && (p.pollID != j.PollID || p.waitID != j.WaitID)) {
		return fmt.Errorf("%w: previous probe journal does not match the workflow", web.ErrInvalidState)
	}
	if !d.workflowProbeStopped(&j) {
		return fmt.Errorf("%w: previous workflow probe is not confirmed stopped", web.ErrInvalidState)
	}
	if w := workflowWait(t); w != nil {
		if w.ID != j.WaitID || w.Repository != j.Repository || (w.PollID != "" && w.PollID != j.PollID) || t.GraphState.Revision < j.Revision {
			return fmt.Errorf("%w: previous probe journal does not match the workflow wait", web.ErrInvalidState)
		}
		if w.Disarmed && d.canApplyStoppedProbe(t, &j) && d.replayWorkflowProbeLocked(t, &j, func(next *ticket.Ticket) error {
			return repo.Save(&app.StoredTicket{Ticket: next, FilePath: st.FilePath})
		}) {
			return d.retireWorkflowProbeLocked(cfg, t.ID, j.PollID)
		}
		committed := reflect.DeepEqual(t.GraphState, j.After) && t.Status == j.Status && j.Phase != "recovery_required"
		if !committed && (w.Phase != "pending" || !w.Disarmed || w.PollID != "") {
			if t.GraphState.Revision >= math.MaxUint64-1 {
				return fmt.Errorf("%w: graph revision overflow", web.ErrInvalidState)
			}
			state := t.GraphState.Clone()
			state.Revision++
			state.Wait.Phase, state.Wait.Disarmed, state.Wait.PollID = "pending", true, ""
			if err := t.SetField("graph_state", state); err != nil {
				return err
			}
			if err := repo.Save(st); err != nil {
				return err
			}
		}
	} else if !workflowProbeMatchesRetiredWait(t, &j) {
		return fmt.Errorf("%w: previous probe journal does not match a retired workflow wait", web.ErrInvalidState)
	}
	return d.retireWorkflowProbeLocked(cfg, t.ID, j.PollID)
}

func (d *Daemon) retireWorkflowProbeLocked(cfg *config.Config, id, pollID string) error {
	if err := os.Remove(workflowProbePath(cfg, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	d.releaseRecoveredProbeLocked(id, pollID)
	d.signalWorkflowWait()
	return nil
}
