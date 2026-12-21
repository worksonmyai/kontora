package daemon

import (
	"log/slog"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// Bind both result-capable and legacy launches before the runner starts.
// Only the latter need a separate staging destination.
func prepareLaunchReview(p spawnAgentParams, t *ticket.Ticket, env map[string]string) (owner, stage string) {
	if p.annotation || p.supervisorTurn != nil {
		return "", ""
	}
	if _, project, ok := p.cfg.ProjectFor(t.Path); !ok || !project.ReviewEvidence {
		return "", ""
	}
	owner = reviewOwner(p.cfg, t)
	if owner == "" || p.graphState != nil || env[session.ResultFileEnvVar] != "" {
		return owner, ""
	}
	return owner, prepareReviewStage(p.log, env)
}

// Leave the submission file absent until written.
func prepareReviewStage(log *slog.Logger, env map[string]string) string {
	root, err := filepath.Abs(os.TempDir())
	if err != nil {
		log.Warn("resolve review staging root", "err", err)
		return ""
	}
	dir, err := os.MkdirTemp(root, "kontora-review-*")
	if err != nil {
		log.Warn("prepare review staging directory", "err", err)
		return ""
	}
	path := filepath.Join(dir, "review.json")
	env[session.ReviewStagingFileEnvVar] = path
	return path
}

func (attempt *agentAttempt) takeReviewStage(path *string) {
	if attempt.ok && attempt.started {
		// Keep the selected launch's submission through stage_end hooks.
		attempt.run.ReviewStage, *path = *path, ""
	}
}

// Only pass the daemon-created path, never a path from the submission.
func cleanupReviewStage(log *slog.Logger, path string) {
	if path != "" {
		if err := os.RemoveAll(filepath.Dir(path)); err != nil {
			log.Warn("remove review staging directory", "err", err)
		}
	}
}
