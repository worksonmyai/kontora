package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

func fakeMonitorServer(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_TMUX_DIR", dir)
	t.Setenv("TEST_SERVER_PID", fmt.Sprint(os.Getpid()))
	return dir
}

type monitorOutcome struct {
	interactive bool
	result      process.Result
	err         error
}

func waitForMonitorFile(t *testing.T, dir, name string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}, 3*time.Second, 5*time.Millisecond)
}

func TestRunSharedWindowMonitor(t *testing.T) {
	dir := fakeMonitorServer(t, `
if [ "$2" = new-window ]; then
  while [ "$1" != -n ]; do shift; done
  printf '/fake/socket\t%s\t1\t$%s\t@%s\n' "$TEST_SERVER_PID" "$2" "$2"
  exit 0
fi
case "$5" in
  if-shell) exec sleep 30 ;;
  display-message)
    printf q >> "$TEST_TMUX_DIR/queries"
    while [ ! -f "$TEST_TMUX_DIR/release" ]; do sleep 0.01; done
    printf '%s\t1\n' "$TEST_SERVER_PID" ;;
  *) exit 99 ;;
esac
`)
	const runs = 6
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{}, runs)
	done := make(chan monitorOutcome, runs)
	for i := range runs {
		go func() {
			p := RunParams{
				Binary: "/bin/true", TicketID: fmt.Sprint(i), SessionName: fmt.Sprintf("session-%d", i),
				StableWindowIdentity: true, RequireTermination: true, Interactive: i%2 == 0,
				IdleChannel: fmt.Sprintf("idle-%d", i), MinDuration: -1,
				OnReady: func() { ready <- struct{}{} },
			}
			result, err := Run(ctx, p)
			done <- monitorOutcome{p.Interactive, result, err}
		}()
	}
	for range runs {
		select {
		case <-ready:
		case result := <-done:
			t.Fatalf("run ended before all launches: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// Hold the first query open across two ticks. A per-run poller would
	// have started one client for each window by then.
	waitForMonitorFile(t, dir, "queries")
	time.Sleep(2 * pollInterval)
	calls, err := os.ReadFile(filepath.Join(dir, "queries"))
	require.NoError(t, err)
	assert.Equal(t, "q", string(calls))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0o600))
	for range runs {
		out := <-done
		if out.interactive {
			assert.NoError(t, out.err)
			assert.Equal(t, 1, out.result.ExitCode)
		} else {
			assert.ErrorContains(t, out.err, "vanished")
		}
		assert.Equal(t, process.TerminationWindowGone, out.result.Termination)
	}
	calls, err = os.ReadFile(filepath.Join(dir, "queries"))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(calls), runs+1, "each run must verify termination independently")
}

func TestRunCancelDuringSharedInspection(t *testing.T) {
	dir := fakeMonitorServer(t, `
if [ "$2" = new-window ]; then
  printf '/fake/socket\t%s\t1\t$1\t@1\n' "$TEST_SERVER_PID"
  exit 0
fi
case "$5" in
  display-message)
    if [ ! -f "$TEST_TMUX_DIR/started" ]; then
      : > "$TEST_TMUX_DIR/started"
      exec sleep 30
    fi
    printf '%s\t1\n' "$TEST_SERVER_PID"
    if [ ! -f "$TEST_TMUX_DIR/killed" ]; then
      : > "$TEST_TMUX_DIR/verified"
      printf '@1\n'
    fi ;;
  if-shell)
    [ -f "$TEST_TMUX_DIR/verified" ] && [ "$8" = 'kill-window -t @1' ] || exit 99
    : > "$TEST_TMUX_DIR/killed" ;;
  *) exit 99 ;;
esac
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan monitorOutcome, 1)
	go func() {
		result, err := Run(ctx, RunParams{Binary: "/bin/true", TicketID: "cancel", StableWindowIdentity: true})
		done <- monitorOutcome{result: result, err: err}
	}()
	waitForMonitorFile(t, dir, "started")
	cancel()
	select {
	case out := <-done:
		require.ErrorIs(t, out.err, context.Canceled)
		require.NotErrorIs(t, out.err, process.ErrTerminationUncertain)
		require.Equal(t, process.TerminationWindowGone, out.result.Termination)
		require.FileExists(t, filepath.Join(dir, "killed"))
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation waited for the blocked inspection")
	}
}

func TestWindowMonitorNewWindowDuringQuery(t *testing.T) {
	dir := fakeMonitorServer(t, `
printf '%s\t1\n' "$TEST_SERVER_PID"
if [ ! -f "$TEST_TMUX_DIR/started" ]; then
  : > "$TEST_TMUX_DIR/started"
  while [ ! -f "$TEST_TMUX_DIR/release" ]; do sleep 0.01; done
else
  printf '@2\n@2\n'
fi
`)
	id := WindowIdentity{SocketPath: "/fake/socket", ServerPID: os.Getpid(), ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
	first, stop := watchWindow(id, time.Second)
	defer stop()
	waitForMonitorFile(t, dir, "started")

	id.SessionID, id.WindowID = "$2", "@2"
	linked, stopLinked := watchWindow(id, time.Second)
	defer stopLinked()
	id.WindowID = "@3"
	missing, stopMissing := watchWindow(id, time.Second)
	defer stopMissing()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0o600))
	for _, gone := range []<-chan error{first, missing} {
		select {
		case err := <-gone:
			require.NoError(t, err)
		case <-time.After(3 * time.Second):
			t.Fatal("missing window was not reported")
		}
	}
	select {
	case err := <-linked:
		t.Fatalf("old listing reported a newly linked window gone: %v", err)
	default:
	}
}

func TestWindowMonitorRetryPerRun(t *testing.T) {
	dir := fakeMonitorServer(t, `
printf '%s\t1\n' "$TEST_SERVER_PID"
if [ ! -f "$TEST_TMUX_DIR/recovered" ]; then printf '@1\nmalformed\n'; fi
`)
	id := WindowIdentity{SocketPath: "/fake/socket", ServerPID: os.Getpid(), ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
	short, stopShort := watchWindow(id, time.Nanosecond)
	defer stopShort()
	long, stopLong := watchWindow(id, 5*time.Second)
	defer stopLong()
	id.ServerStartedAt++
	otherServer, stopOther := watchWindow(id, time.Nanosecond)
	defer stopOther()
	select {
	case err := <-short:
		require.ErrorIs(t, err, process.ErrTerminationUncertain)
	case <-time.After(3 * time.Second):
		t.Fatal("malformed listing did not exhaust the short retry window")
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "recovered"), nil, 0o600))
	select {
	case err := <-long:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("monitor did not recover")
	}
	select {
	case err := <-otherServer:
		require.ErrorIs(t, err, process.ErrTerminationUncertain)
		require.ErrorContains(t, err, "server identity changed")
	case <-time.After(3 * time.Second):
		t.Fatal("monitor did not check the server start time")
	}
}
