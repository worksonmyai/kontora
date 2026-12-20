package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/worksonmyai/kontora/internal/config"
)

// A worktree or log directory may not exist until the first launch.
func availableDiskMiB(path string) (uint64, error) {
	var stat unix.Statfs_t
	for {
		err := unix.Statfs(path, &stat)
		if err == nil {
			return stat.Bavail * uint64(stat.Bsize) >> 20, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, os.ErrNotExist) || parent == path {
			return 0, err
		}
		path = parent
	}
}

// Share the backoff across tickets without holding the board lock during statfs.
type launchDiskGuard struct {
	mu      sync.Mutex
	freeMiB func(string) (uint64, error)
	retryAt time.Time
	backoff time.Duration
	notice  atomic.Pointer[string] // Detail reads must not wait on statfs under the board lock.
}

func (g *launchDiskGuard) launchDelay(cfg *config.Config, log *slog.Logger) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cfg.MinFreeDiskMiB != nil && *cfg.MinFreeDiskMiB > 0 {
		if delay := time.Until(g.retryAt); delay > 0 {
			return delay
		}
		for _, dir := range []string{cfg.WorktreesDir, cfg.LogsDir, cfg.TicketsDir} {
			path := expandTilde(dir)
			free, err := g.freeMiB(path)
			if err == nil && free >= uint64(*cfg.MinFreeDiskMiB) {
				continue
			}
			g.backoff = min(time.Minute, max(5*time.Second, 2*g.backoff))
			g.retryAt = time.Now().Add(g.backoff)
			log := log.With("path", path, "min_free_disk_mib", *cfg.MinFreeDiskMiB, "retry_in", g.backoff)
			var notice string
			if err != nil {
				log.Warn("ticket launches deferred: cannot check free disk space", "err", err)
				notice = "The daemon could not check free disk space. Ticket launches will retry automatically."
			} else {
				log.Warn("ticket launches deferred: low disk space", "free_mib", free)
				notice = fmt.Sprintf("Ticket launches need %d MiB free. The daemon found %d MiB and will retry automatically.", *cfg.MinFreeDiskMiB, free)
			}
			g.notice.Store(&notice)
			return g.backoff
		}
	}
	if g.backoff != 0 {
		log.Info("disk space check cleared, resuming ticket launches")
		g.notice.Store(nil)
		g.backoff = 0
		g.retryAt = time.Time{}
	}
	return 0
}
