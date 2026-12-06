package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

func TestBugHuntDottedTicketWindowUsesExactIdentity(t *testing.T) {
	skipIfNoTmux(t)
	dir := t.TempDir()
	base := "dotted-" + randomSuffix()
	window := base + ".1"
	startTestWindow(t, base, dir, "sleep", "30")
	t.Cleanup(func() { _ = KillWindow(testSession, base) })
	startTestWindow(t, window, dir, "sh")
	t.Cleanup(func() { _ = KillWindow(testSession, window) })
	ctx := context.Background()
	id, err := ResolveExactWindowIdentity(ctx, testSession, window)
	require.NoError(t, err)

	c, err := StartControl(ctx, testSession, window, "dotted-view-"+randomSuffix(), false)
	require.NoError(t, err)
	require.Equal(t, id.WindowID, c.WindowID)
	require.NoError(t, c.Close())

	logPath := filepath.Join(dir, "pane.log")
	require.NoError(t, PipePaneTo(testSession, window, logPath))
	first := filepath.Join(dir, "first.txt")
	require.NoError(t, SendKeys(testSession, window, fmt.Sprintf("echo fixed > %q", first)))
	requireFileContains(t, first, "fixed", 5*time.Second)
	second := filepath.Join(dir, "second.txt")
	require.NoError(t, SendKeysLiteral(testSession, window, fmt.Sprintf("echo 'Enter C-c' > %q; echo marker-for-pipe", second)))
	requireFileContains(t, second, "Enter C-c", 5*time.Second)
	requireFileContains(t, logPath, "marker-for-pipe", 5*time.Second)

	require.NoError(t, KillWindow(testSession, window))
	waitForWindow(t, window, false, 5*time.Second)
	require.True(t, HasWindow(testSession, base))
}

func TestBugHuntLegacyRunnerStopsDottedTicketWindow(t *testing.T) {
	skipIfNoTmux(t)
	base := "legacy-" + randomSuffix()
	window := base + ".1"
	dir := t.TempDir()
	startTestWindow(t, base, dir, "sleep", "30")
	t.Cleanup(func() { _ = KillWindow(testSession, base) })
	t.Cleanup(func() { _ = KillWindow(testSession, window) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result, err := Run(ctx, RunParams{
		SessionName: testSession, TicketID: window, Dir: dir,
		Binary: "sleep", Args: []string{"30"}, OnReady: cancel,
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, process.TerminationWindowGone, result.Termination)
	require.True(t, HasWindow(testSession, base))
}

func TestBugHuntTmuxRefusesMissingWorkingDirectory(t *testing.T) {
	skipIfNoTmux(t)
	window := "missing-dir-" + randomSuffix()
	_, err := newWindowIdentity(testSession, window, filepath.Join(t.TempDir(), "missing"), "sleep 30")
	require.ErrorIs(t, err, os.ErrNotExist)
	require.False(t, HasWindow(testSession, window))
}
