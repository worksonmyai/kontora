package daemon

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// verifiedReview resolves the selected report afresh from the primary ticket,
// never from a cached view, a secondary source or the latest run by default.
func (d *Daemon) verifiedReview(ticketID, reportID string) (*pluginwire.ReviewReport, error) {
	cfg := d.config()
	st, err := store.NewDiskRepo(expandTilde(cfg.TicketsDir)).GetRegular(ticketID)
	if err != nil {
		return nil, web.ErrTicketNotFound
	}
	t := st.Ticket
	project, p, ok := cfg.ProjectFor(t.Path)
	if !ok || !p.ReviewEvidence {
		return nil, web.ErrTicketNotFound
	}
	for i, h := range t.History {
		r := h.Review
		if t.IsImportedHistory(i) || r == nil || r.ID != reportID || r.Project != project {
			continue
		}
		if _, err := verifiedReviewFiles(cfg, t, h); err != nil {
			return nil, err
		}
		report := &pluginwire.ReviewReport{ID: r.ID, Run: h.Run, Stage: h.Stage, Project: r.Project, Head: r.Head}
		// Views cannot call projects.list. Separate their cached snapshots when the mapping changes.
		mapping := config.NormalizeRepoPath(p.Path) + "\x00" + p.GitHubRepo
		report.ProjectRevision = fmt.Sprintf("%x", sha256.Sum256([]byte(mapping)))
		if r.External != nil {
			report.External = &pluginwire.ReviewReference{Repository: r.External.Repository, ReviewID: r.External.ReviewID}
		}
		return report, nil
	}
	return nil, web.ErrTicketNotFound
}

type reviewFile struct {
	path    string
	capture runoutput.Capture
}

func validReviewReceipt(cfg *config.Config, owner string, h ticket.HistoryEntry) bool {
	r := h.Review
	if r == nil || !strings.HasPrefix(r.ID, "review-") || !session.SafeInvocationID(r.ID) {
		return false
	}
	want, err := reviewReceipt(owner, h.InvocationID, r, h.Captures, h.Stage, h.Run)
	if err != nil {
		return false
	}
	path := filepath.Join(reviewRoot(cfg), r.ID, "receipt")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(want)) {
		return false
	}
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(got, want)
}

// The receipt binds the capture metadata to the original ticket and invocation.
// Verify the entire selected report, not unrelated graph outputs or agent paths.
func verifiedReviewFiles(cfg *config.Config, t *ticket.Ticket, h ticket.HistoryEntry) (map[string]reviewFile, error) {
	r := h.Review
	if h.Kind != "" || h.ExitCode != 0 || !validReviewReceipt(cfg, reviewOwner(cfg, t), h) {
		return nil, web.ErrTicketNotFound
	}
	dir := filepath.Join(reviewRoot(cfg), r.ID)
	resultPath, captures := filepath.Join(dir, "result.json"), r.Captures
	if h.InvocationID != "" {
		if h.RunOutcome != ticket.RunOutcomeComplete || !session.SafeInvocationID(h.InvocationID) {
			return nil, web.ErrTicketNotFound
		}
		resultPath = filepath.Join(expandTilde(cfg.LogsDir), t.ID, "results", h.InvocationID+".json")
		captures = h.Captures
	} else if h.RunOutcome != "" {
		return nil, web.ErrTicketNotFound
	}
	files := make(map[string]reviewFile, 1+len(r.Images))
	for _, id := range append([]string{r.Markdown}, r.Images...) {
		for _, c := range captures {
			if c.ID != id {
				continue
			}
			file, err := session.CapturePath(resultPath, c)
			if err != nil {
				return nil, web.ErrTicketNotFound
			}
			files[id] = reviewFile{file, c}
			break
		}
	}
	if len(files) != 1+len(r.Images) {
		return nil, web.ErrTicketNotFound
	}
	return files, nil
}
