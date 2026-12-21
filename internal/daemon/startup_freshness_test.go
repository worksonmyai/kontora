package daemon

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestStartupConfigFreshnessUnderLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := []byte("# original\n")
	// Use a regular file as the board so an accepted snapshot stops at
	// prepareStartup rather than launching a live daemon.
	board := filepath.Join(dir, "board")
	require.NoError(t, os.WriteFile(board, nil, 0o600))
	newDaemon := func() *Daemon {
		return New(&config.Config{TicketsDir: board}, WithConfigPath(path),
			WithLockPath(config.DaemonLockPathForConfig(path)), WithStartupConfigHash(sha256.Sum256(raw)))
	}

	owner := newDaemon()
	lock, err := owner.acquireLock()
	require.NoError(t, err)
	err = newDaemon().Run(t.Context())
	owner.releaseLock(lock)
	require.ErrorContains(t, err, "lock held")

	require.ErrorIs(t, newDaemon().Run(t.Context()), os.ErrNotExist)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	require.ErrorContains(t, newDaemon().Run(t.Context()), "creating tickets dir")
}
