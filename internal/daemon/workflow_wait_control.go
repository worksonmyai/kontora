package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

type workflowControlTransition struct {
	TicketID       string             `json:"ticket_id"`
	Path           string             `json:"path"`
	RepoPath       string             `json:"repo_path"`
	Branch         string             `json:"branch"`
	BaseBranch     string             `json:"base_branch,omitempty"`
	ClaimedBy      string             `json:"claimed_by,omitempty"`
	Pipeline       string             `json:"pipeline"`
	Stage          string             `json:"stage"`
	ExecutionID    string             `json:"execution_id"`
	WaitID         string             `json:"wait_id"`
	BeforeRevision uint64             `json:"before_revision"`
	After          *ticket.GraphState `json:"after"`
	AfterStage     string             `json:"after_stage"`
	Status         ticket.Status      `json:"status"`
	CompletedAt    *time.Time         `json:"completed_at,omitempty"`
	LastError      string             `json:"last_error"`
}

func workflowControlPath(cfg *config.Config, id string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), id, "workflow-control.json")
}

// Treat the control journal as pending until its absence is confirmed.
func workflowControlPending(cfg *config.Config, id string) bool {
	_, err := os.Lstat(workflowControlPath(cfg, id))
	return !errors.Is(err, os.ErrNotExist)
}

func (d *Daemon) persistControlTransition(before, after *ticket.Ticket) error {
	w := workflowWait(before)
	if w == nil || (w.Kind != "human" && w.Kind != "deployment" && !ticket.IsPluginWaitKind(w.Kind)) || before.InvocationID != "" || before.GraphState.Revision == 0 || after.GraphState.ExecutionID != before.GraphState.ExecutionID {
		return nil
	}
	j := workflowControlTransition{TicketID: before.ID, Path: filepath.Join(expandTilde(d.config().TicketsDir), before.ID+".md"), RepoPath: before.Path, Branch: before.Branch, Pipeline: before.Pipeline, Stage: before.Stage, ExecutionID: before.GraphState.ExecutionID, WaitID: w.ID, BeforeRevision: before.GraphState.Revision - 1, After: after.GraphState.Clone(), AfterStage: after.Stage, Status: after.Status, CompletedAt: after.CompletedAt, LastError: after.LastError}
	if ticket.IsPluginWaitKind(w.Kind) {
		j.BaseBranch = ticketBase(before)
	}
	if before.ClaimedBy != after.ClaimedBy {
		j.ClaimedBy = after.ClaimedBy
	}
	path := workflowControlPath(d.config(), before.ID)
	if data, readErr := os.ReadFile(path); readErr == nil {
		var previous workflowControlTransition
		if json.Unmarshal(data, &previous) != nil {
			return fmt.Errorf("unreadable workflow control transition")
		}
		current, parseErr := ticket.ParseFile(j.Path)
		if parseErr != nil {
			return parseErr
		}
		if !reflect.DeepEqual(current.GraphState, previous.After) && previous.ExecutionID == j.ExecutionID && previous.WaitID == j.WaitID {
			return fmt.Errorf("workflow control transition awaits reconciliation")
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0600)
}

func (j *workflowControlTransition) matches(t *ticket.Ticket, path string) bool {
	return sameJournalTicketPath(j.Path, path) && t.Path == j.RepoPath && t.Branch == j.Branch && t.Pipeline == j.Pipeline && t.GraphState != nil && t.GraphState.ExecutionID == j.ExecutionID
}

func (j *workflowControlTransition) matchesSource(t *ticket.Ticket, w *ticket.WorkflowWait) bool {
	return w != nil && w.ID == j.WaitID && t.Stage == j.Stage && t.GraphState.Revision == j.BeforeRevision &&
		!t.IsRunning() && t.InvocationID == "" && (!ticket.IsPluginWaitKind(w.Kind) || ticketBase(t) == j.BaseBranch)
}

func (d *Daemon) ownsControlSource(t *ticket.Ticket, w *ticket.WorkflowWait) bool {
	return !t.HasOwnershipMetadata() && !d.claimedElsewhere(t) && (!ticket.IsPluginWaitKind(w.Kind) || t.ClaimedBy == d.instanceName)
}

var errControlReplayNotOwned = errors.New("workflow control source is not owned by this daemon")

func (d *Daemon) reconcileControlTransitions() {
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	d.reconcileControlTransitionsLocked()
}

func (d *Daemon) reconcileControlTransitionsLocked() {
	cfg := d.config()
	entries, err := os.ReadDir(expandTilde(cfg.LogsDir))
	if err != nil {
		return
	}
	for _, entry := range entries {
		id := entry.Name()
		if !ticket.IsSafeID(id) || (!entry.IsDir() && entry.Type()&os.ModeSymlink == 0) {
			continue
		}
		path := workflowControlPath(cfg, id)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var j workflowControlTransition
		if json.Unmarshal(data, &j) != nil || j.TicketID != id || j.After == nil {
			continue
		}
		key := workflowWaitKey{j.TicketID, j.ExecutionID, j.WaitID, j.BeforeRevision}
		if d.workflowWaitRetries[key].After(d.waitNow()) {
			continue
		}
		var saved *ticket.Ticket
		var removeErr error
		err = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
			// Check and remove under the same lock used to write the journal.
			if err := checkControlJournal(path, data); err != nil {
				return err
			}
			t, err := d.replayControlTransition(repo, &j)
			if err != nil && !errors.Is(err, errExecutionChanged) {
				return err
			}
			saved = t
			removeErr = os.Remove(path)
			return nil
		})
		switch {
		case err != nil && !errors.Is(err, errExecutionChanged) && !errors.Is(err, app.ErrNotFound) && !errors.Is(err, errControlReplayNotOwned):
			d.deferWorkflowWaitRetry(key)
			d.ticketLog(j.TicketID).Error("replay workflow transition", "path", path, "err", err)
			d.reportControlReplayError(&j, path, data, err)
		case removeErr != nil && !errors.Is(removeErr, os.ErrNotExist):
			d.deferWorkflowWaitRetry(key)
			d.ticketLog(j.TicketID).Error("remove workflow control journal", "path", path, "err", removeErr)
		default:
			delete(d.workflowWaitRetries, key)
		}
		if saved != nil {
			d.enqueueWorkflowContinuation(saved)
			d.broadcastTicketUpdateLocking(saved.ID)
		}
	}
}

func checkControlJournal(path string, want []byte) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return errExecutionChanged
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(data, want) {
		return errExecutionChanged
	}
	return nil
}

func (d *Daemon) replayControlTransition(repo app.MutationRepository, j *workflowControlTransition) (*ticket.Ticket, error) {
	st, err := repo.Get(j.TicketID)
	if err != nil {
		return nil, err
	}
	t := st.Ticket
	if !j.matches(t, st.FilePath) {
		return nil, errExecutionChanged
	}
	if reflect.DeepEqual(t.GraphState, j.After) && t.Stage == j.AfterStage && t.Status == j.Status {
		return t.Clone(), nil
	}
	w := workflowWait(t)
	if !j.matchesSource(t, w) {
		return nil, errExecutionChanged
	}
	if !d.ownsControlSource(t, w) {
		return nil, errControlReplayNotOwned
	}
	if err := d.validateWaitProgress(t, w); err != nil {
		return nil, err
	}
	if next := j.After.Wait; next != nil && !next.Disarmed {
		if err := app.ValidateWorkflowWaitEvidence(d.config().Pipelines[t.Pipeline].Graph, t, j.After); err != nil {
			return nil, fmt.Errorf("arm workflow wait %q: %w", next.NodeID, err)
		}
	}
	if err := t.SetField("graph_state", j.After.Clone()); err != nil {
		return nil, err
	}
	_ = t.SetField("stage", j.AfterStage)
	_ = t.SetField("status", string(j.Status))
	_ = t.SetField("last_error", j.LastError)
	if j.ClaimedBy != "" {
		_ = t.SetField("claimed_by", j.ClaimedBy)
	}
	if j.CompletedAt != nil {
		_ = t.SetField("completed_at", j.CompletedAt)
	}
	if err := repo.Save(st); err != nil {
		return nil, err
	}
	return t.Clone(), nil
}

func (d *Daemon) reportControlReplayError(j *workflowControlTransition, path string, data []byte, cause error) {
	reason := fmt.Sprintf("replay saved workflow transition: %v", cause)
	var saved bool
	// Reload the ticket to write only last_error at the source revision, without any staged replay edits.
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		if err := checkControlJournal(path, data); err != nil {
			return err
		}
		st, err := repo.Get(j.TicketID)
		if err != nil {
			return err
		}
		t := st.Ticket
		w := workflowWait(t)
		if !j.matches(t, st.FilePath) || !j.matchesSource(t, w) || !d.ownsControlSource(t, w) || t.LastError == reason {
			return nil
		}
		if err := t.SetField("last_error", reason); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if saved {
		d.broadcastTicketUpdateLocking(j.TicketID)
	} else if err != nil && !errors.Is(err, errExecutionChanged) && !errors.Is(err, app.ErrNotFound) {
		d.ticketLog(j.TicketID).Error("record workflow control replay failure in ticket last_error", "err", err)
	}
}
