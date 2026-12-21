package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestStartupConfigMaintenanceRace(t *testing.T) {
	board := filepath.Join(t.TempDir(), "tickets")
	path := bugHuntCLIConfig(t, board)
	lock, err := os.OpenFile(config.DaemonLockPathForConfig(path), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer lock.Close()
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

	// Force the losing interleaving without sleeps: startup loads while
	// maintenance owns the lock, then maintenance commits before Run.
	startup := loadConfigOrSetup(path)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	next := path + ".next"
	require.NoError(t, os.WriteFile(next, append(raw, '#', '\n'), 0o600))
	require.NoError(t, os.Rename(next, path))
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))

	// A missing auth file prevents a live daemon if the check regresses.
	err = runDaemon(startup, "", filepath.Join(t.TempDir(), "missing"), nil)
	require.ErrorContains(t, err, "changed during startup")
	require.NoDirExists(t, board)
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
}
