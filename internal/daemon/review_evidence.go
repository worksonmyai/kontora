package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const reviewQuota = 512 << 20

var reviewStorageMu sync.Mutex

func reviewRoot(cfg *config.Config) string {
	// Every child of logs_dir can be a ticket log removed on deletion.
	logs := expandTilde(cfg.LogsDir)
	if abs, err := filepath.Abs(logs); err == nil {
		logs = abs
	}
	return filepath.Clean(logs) + ".reviews"
}

func pullReference(pr runoutput.PullRequest) *ticket.ReviewReference {
	if pr.URL == "" {
		return nil
	}
	u, err := url.Parse(pr.URL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return nil
	}
	repo := parts[0] + "/" + parts[1]
	n, err := strconv.ParseInt(parts[3], 10, 64)
	if !githubrepo.ValidSlug(repo) || err != nil || n <= 0 || strconv.FormatInt(n, 10) != parts[3] {
		return nil
	}
	return &ticket.ReviewReference{Repository: repo, ReviewID: parts[3]}
}

func (d *Daemon) collectLegacyReview(cfg *config.Config, t *ticket.Ticket, wt string, run agentRun, stage string, index int, err error) *ticket.ReviewEvidence {
	if err != nil || !run.canPublishLegacyReview() {
		return nil
	}
	return d.collectReview(cfg, t, wt, run, stage, index)
}

func (d *Daemon) collectGraphReview(ctx context.Context, t *ticket.Ticket, p spawnAgentParams, node config.WorkflowNode, run *agentRun, hooksOK, rejected bool) error {
	if !hooksOK || node.Type != "agent" || run.Outcome != "complete" || run.ForcePause || rejected || run.Outputs == nil {
		return nil
	}
	review := d.collectReview(p.cfg, t, p.wtPath, *run, node.ID, p.run)
	// Finalization detaches cancellation. Don't publish if collection was interrupted.
	if err := ctx.Err(); err != nil {
		d.releaseUnpublishedReview(p.cfg, t.ID, review, run.Execution, nil)
		return err
	}
	run.Review = review
	return nil
}

func (d *Daemon) collectReview(cfg *config.Config, t *ticket.Ticket, wt string, run agentRun, stage string, index int) *ticket.ReviewEvidence {
	project, p, ok := cfg.ProjectFor(t.Path)
	if !ok || !p.ReviewEvidence || (run.ReviewStage == "" && (run.Execution == nil || run.Outputs == nil || len(run.Outputs.Documents) == 0)) {
		return nil
	}
	if run.reviewOwner == "" {
		return nil
	}
	r, err := saveReview(cfg, t, wt, project, run, stage, index)
	if err != nil {
		d.log.Warn("skipping optional review", "ticket", t.ID, "err", err)
	}
	return r
}

// Freeze this identity before launching. Neither a hook's reread nor a
// different board sharing the same logs can supply the owner after the fact.
func reviewOwner(cfg *config.Config, t *ticket.Ticket) string {
	if t.ID == "" || t.Created == nil || t.Created.IsZero() {
		return ""
	}
	board, err := config.DirectoryIdentity(cfg.TicketsDir)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{board, t.ID, t.Path, ticketGeneration(t)}, "\x00"))))
}

// Recheck the launch owner inside the claim-checked mutation. Collection is
// provisional until either history or the durable replay journal owns it.
func (d *Daemon) patchAgentExit(ctx context.Context, cfg *config.Config, snapshot *ticket.Ticket, path string, run *agentRun, patch func(*ticket.Ticket) error, finish func(*ticket.Ticket)) (*ticket.Ticket, error) {
	saved, err := d.patchFinalExecution(ctx, snapshot, path, run.Execution, func(current *ticket.Ticket) error {
		if run.reviewOwner != "" && run.reviewOwner != reviewOwner(d.config(), current) {
			return errExecutionChanged
		}
		return patch(current)
	}, finish)
	d.releaseUnpublishedReview(cfg, snapshot.ID, run.Review, run.Execution, saved)
	return saved, err
}

func (rec *executionRecord) reviewOwnerChanged(cfg *config.Config, t *ticket.Ticket) bool {
	tr := rec.Transition
	return rec.Phase == "transition" && tr != nil && tr.History.Review != nil &&
		(tr.ReviewOwner == "" || tr.ReviewOwner != reviewOwner(cfg, t))
}

func reviewReceipt(owner, invocation string, r *ticket.ReviewEvidence, captures []runoutput.Capture, stage string, index int) ([]byte, error) {
	if owner == "" {
		return nil, errors.New("missing review owner")
	}
	data, err := json.Marshal([]any{owner, invocation, stage, index, r, captures})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

func saveReview(cfg *config.Config, t *ticket.Ticket, wt, project string, run agentRun, stage string, index int) (*ticket.ReviewEvidence, error) {
	owner := reviewOwner(cfg, t)
	if owner == "" || run.reviewOwner != "" && run.reviewOwner != owner {
		return nil, errExecutionChanged
	}
	out, caps := run.Outputs, run.Captures
	r := &ticket.ReviewEvidence{ID: "review-" + rand.Text(), Project: project, RecordedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	var resultPath, invocation string
	if run.ReviewStage != "" {
		staged, ref, err := session.ReadReviewStageWithRef(run.ReviewStage)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		out = staged
		if ref != nil {
			r.External = &ticket.ReviewReference{Repository: ref.Repo, ReviewID: strconv.FormatInt(ref.PR, 10)}
		}
	} else {
		invocation, resultPath = run.Execution.Invocation.ID, run.Execution.Invocation.ResultPath
		r.External = pullReference(out.PullRequest)
	}
	_, r.Head, _ = worktree.DeploymentEvidence(expandTilde(t.Path), wt)
	reviewStorageMu.Lock()
	defer reviewStorageMu.Unlock()
	root := reviewRoot(cfg)
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, r.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	if run.ReviewStage != "" {
		resultPath = filepath.Join(dir, "result.json")
		inv := session.Invocation{ID: r.ID, Worktree: wt, ResultPath: resultPath}
		if _, err := session.CaptureReview(inv, out); err != nil {
			return nil, err
		}
		var err error
		caps, err = session.ReadCaptures(inv, out)
		if err != nil {
			return nil, err
		}
		r.Captures = caps
	}
	md, images, err := session.ReviewFiles(resultPath, out, caps)
	if err != nil || md == "" {
		return nil, err
	}
	r.Markdown, r.Images = md, images
	receipt, err := reviewReceipt(owner, invocation, r, run.Captures, stage, index)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "receipt"), receipt, 0600); err != nil {
		return nil, err
	}
	var used int64
	err = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		used += info.Size()
		if used > reviewQuota {
			return fmt.Errorf("review storage exceeds %d bytes", reviewQuota)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if invocation != "" {
		// Store ownership beside each graph capture, independent of editable
		// ticket metadata. Ordinary outputs in the same result stay accessible.
		var marked []string
		for _, id := range append([]string{r.Markdown}, r.Images...) {
			path := graphReviewMarker(resultPath, id)
			if err := os.Link(filepath.Join(dir, "receipt"), path); err != nil {
				for _, created := range marked {
					_ = os.Remove(created)
				}
				return nil, err
			}
			marked = append(marked, path)
		}
	}
	keep = true
	return r, nil
}

func graphReviewMarker(resultPath, captureID string) string {
	return filepath.Join(session.CaptureDir(resultPath), captureID+".review")
}

// Only reclaim a replay candidate after the superseding journal is durable.
// Journal fields alone must never authorize removal of a directory or marker.
func (d *Daemon) releaseSupersededReview(t *ticket.Ticket, rec *executionRecord, tr *executionTransition) {
	if tr == nil || tr.History.Review == nil || tr.History.InvocationID != rec.Invocation.ID {
		return
	}
	cfg := d.config()
	if validReviewReceipt(cfg, tr.ReviewOwner, tr.History) {
		d.releaseUnpublishedReview(cfg, t.ID, tr.History.Review, rec, t)
	}
}

// A failed ticket save can still leave a durable graph transition. Inspect the
// disk journal, not rec.Transition, which is populated before saveExecution.
func (d *Daemon) releaseUnpublishedReview(cfg *config.Config, id string, r *ticket.ReviewEvidence, rec *executionRecord, saved *ticket.Ticket) {
	if r == nil {
		return
	}
	if saved == nil && rec != nil {
		journal, err := loadExecution(cfg, id)
		if err == nil && journal.Phase == "transition" && journal.Transition != nil {
			if pending := journal.Transition.History.Review; pending != nil && pending.ID == r.ID {
				return
			}
		}
	}
	// A save can fail after replacing the ticket, or recovery can already
	// have committed the transition and retired the journal.
	if saved == nil {
		if st, err := store.NewDiskRepo(expandTilde(cfg.TicketsDir)).GetRegular(id); err == nil {
			saved = st.Ticket
		}
	}
	if saved != nil {
		for _, h := range saved.History {
			if h.Review != nil && h.Review.ID == r.ID {
				return
			}
		}
	}
	reviewStorageMu.Lock()
	defer reviewStorageMu.Unlock()
	if rec != nil {
		for _, capture := range append([]string{r.Markdown}, r.Images...) {
			if session.ValidCaptureID(capture) {
				if err := os.Remove(graphReviewMarker(rec.Invocation.ResultPath, capture)); err != nil && !errors.Is(err, os.ErrNotExist) {
					d.log.Warn("remove unpublished review marker", "ticket", id, "err", err)
				}
			}
		}
	}
	if err := os.RemoveAll(filepath.Join(reviewRoot(cfg), r.ID)); err != nil {
		d.log.Warn("remove unpublished review", "ticket", id, "err", err)
	}
}
