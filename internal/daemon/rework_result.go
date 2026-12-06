package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func (d *Daemon) pauseReworkUnlessCancelled(ctx context.Context, t *ticket.Ticket, path string, err error) {
	if ctx.Err() == nil {
		d.pauseExecution(ctx, t, path, err.Error())
	}
}

func reworkInterrupted(root, task context.Context, log *slog.Logger) bool {
	if task.Err() == nil {
		return false
	}
	if root.Err() != nil {
		log.Warn("rework: interrupted by shutdown")
	} else {
		log.Info("rework: interrupted by user")
	}
	return true
}

type reworkFeedback struct {
	path string
	info os.FileInfo
	body string
}

func pendingReworkFeedback(dir, id string) (*reworkFeedback, error) {
	if dir == "" || !ticket.IsSafeID(id) {
		return nil, nil
	}
	path := filepath.Join(dir, id+".md")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("review feedback is not a regular file: %s", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return &reworkFeedback{path: path, info: info, body: string(body)}, nil
}

func (d *Daemon) consumeReworkFeedback(log *slog.Logger, feedback *reworkFeedback) {
	if feedback == nil {
		return
	}
	// A second review can publish feedback as soon as the completion is visible.
	// Only remove the file this run read, under the same lock as publication.
	d.mu.Lock()
	defer d.mu.Unlock()
	info, err := os.Lstat(feedback.path)
	if err == nil {
		if !os.SameFile(info, feedback.info) || info.Size() != feedback.info.Size() || !info.ModTime().Equal(feedback.info.ModTime()) {
			return
		}
		err = os.Remove(feedback.path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("rework: removing consumed feedback failed", "path", feedback.path, "err", err)
	}
}

func (d *Daemon) finishRework(ctx context.Context, p spawnAgentParams, run agentRun, current *ticket.Ticket, feedback *reworkFeedback) {
	d.recordValidatedRun(ctx, config.ReworkStageName, p.agentName, current.Pipeline, run)
	if current.Status == ticket.StatusHumanReview {
		d.consumeReworkFeedback(p.log, feedback)
		d.startFinalSummary(ctx, current, handleExitParams{
			log: p.log, cfg: p.cfg, ticketID: p.ticketID, filePath: p.filePath, agentName: p.agentName, repoPath: p.repoPath,
		})
	}
}

func (d *Daemon) finalizeRework(ctx, taskCtx context.Context, p spawnAgentParams, run agentRun, hookErr error, guard exitGuardParams, feedback *reworkFeedback) {
	t, ok := d.readTicketForExit(guard)
	if !ok {
		return
	}
	if hookErr != nil && run.Outcome == "complete" {
		run.Outcome, run.OutcomeReason = "failed", hookErr.Error()
	}
	finish := func(current *ticket.Ticket) { d.finishRework(ctx, p, run, current, feedback) }
	saved, err := d.patchFinalExecution(taskCtx, t, p.filePath, run.Execution, func(current *ticket.Ticket) error {
		summary := runSummary(current.Summary, run.FinalMessage)
		row := ticket.HistoryEntry{Stage: config.ReworkStageName, Agent: p.agentName, Run: p.run,
			Model: run.Model, Effort: run.Effort, ExitCode: run.Result.ExitCode, StartedAt: current.StartedAt, CompletedAt: &run.Result.ExitedAt,
			Summary: summary, SessionKind: run.SessionKind, SessionRef: run.SessionRef, RawLogID: run.RawLogID,
			RunOutcome: ticket.RunOutcome(run.Outcome), OutcomeReason: run.OutcomeReason}
		if run.Execution != nil {
			row.InvocationID = run.Execution.Invocation.ID
		}
		if err := current.SetField("history", append(current.History, row)); err != nil {
			return err
		}
		_ = current.SetField("summary", summary)
		switch {
		case run.pauses():
			_ = current.SetField("status", string(ticket.StatusPaused))
			_ = current.SetField("last_error", run.OutcomeReason)
		case run.Result.ExitCode != 0:
			_ = current.SetField("status", string(ticket.StatusPaused))
			_ = current.SetField("last_error", fmt.Sprintf("rework agent exited with code %d", run.Result.ExitCode))
		case hookErr != nil:
			_ = current.SetField("status", string(ticket.StatusPaused))
			_ = current.SetField("last_error", hookErr.Error())
			appendSystemNote(current, hookErr.Error())
		default:
			_ = current.SetField("status", string(ticket.StatusHumanReview))
			_ = current.SetField("last_error", "")
		}
		return nil
	}, finish)
	if err != nil {
		p.log.Error("rework: write failed", "phase", "exit", "err", err)
		return
	}
	if run.Execution != nil {
		d.completeFinalization(run.Execution, saved)
	} else {
		finish(saved)
	}
}
