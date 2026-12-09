package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

func TestRunBeforeReleaseFailsClosed(t *testing.T) {
	skipIfNoTmux(t)
	for _, interactive := range []bool{false, true} {
		for _, mode := range []string{"veto", "canceled", "release veto"} {
			t.Run(fmt.Sprintf("interactive=%v/%s", interactive, mode), func(t *testing.T) {
				dir := t.TempDir()
				shared := filepath.Join(dir, "shared tmp's")
				require.NoError(t, os.Mkdir(shared, 0o777))
				require.NoError(t, os.Chmod(shared, 0o777|os.ModeSticky))
				t.Setenv("TMPDIR", shared)
				marker := filepath.Join(dir, "started")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				authorityErr := errors.New("claim changed")
				var id WindowIdentity
				called, checkedRelease := false, false
				result, err := Run(ctx, RunParams{
					SessionName: testSession, TicketID: "release-" + randomSuffix(), Dir: dir,
					Binary: "/usr/bin/touch", Args: []string{marker}, LogFile: filepath.Join(dir, "pane.log"),
					Interactive: interactive, IdleChannel: "idle-" + randomSuffix(),
					Env: map[string]string{"KONTORA_BOT_TOKEN": "live-credential"},
					OnWindowCreated: func(created WindowIdentity) error {
						id = created
						t.Cleanup(func() { _ = KillWindowIdentity(id) })
						return nil
					},
					BeforeRelease: func() error {
						called = true
						assert.Equal(t, "1", controlTmux(t, "display-message", "-p", "-t", id.WindowID, "#{pane_pipe}"))
						launch, err := filepath.Glob(filepath.Join(shared, "kontora-launch-*"))
						require.NoError(t, err)
						require.Len(t, launch, 1)
						info, err := os.Stat(launch[0])
						require.NoError(t, err)
						assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
						files, err := os.ReadDir(launch[0])
						require.NoError(t, err)
						require.Len(t, files, 1, "gate and exit files must initially be absent")
						wrapper := filepath.Join(launch[0], files[0].Name())
						info, err = os.Stat(wrapper)
						require.NoError(t, err)
						assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
						raw, err := os.ReadFile(wrapper)
						require.NoError(t, err)
						assert.Contains(t, string(raw), "export KONTORA_BOT_TOKEN='live-credential'")
						assert.NoFileExists(t, marker)
						switch mode {
						case "canceled":
							cancel()
						case "veto":
							return authorityErr
						}
						return nil
					},
					WithLaunchRelease: func(release func() error) error {
						require.True(t, called)
						checkedRelease = true
						if mode == "release veto" {
							return authorityErr
						}
						return release()
					},
					OnReady: func() { t.Error("run became ready despite launch veto") },
				})
				if mode == "canceled" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorIs(t, err, authorityErr)
				}
				assert.True(t, called)
				assert.Equal(t, mode != "veto", checkedRelease)
				assert.Equal(t, process.TerminationWindowGone, result.Termination)
				present, err := InspectWindowIdentity(id)
				require.NoError(t, err)
				assert.False(t, present)
				assert.NoFileExists(t, marker)
				launch, err := filepath.Glob(filepath.Join(shared, "kontora-launch-*"))
				require.NoError(t, err)
				assert.Empty(t, launch)
			})
		}
	}
}

func TestRunDuringPipeSetup(t *testing.T) {
	skipIfNoTmux(t)
	realTmux, err := exec.LookPath("tmux")
	require.NoError(t, err)
	for _, interactive := range []bool{false, true} {
		for _, mode := range []string{"failed-verified", "failed-unverified", "canceled"} {
			t.Run(fmt.Sprintf("interactive=%v/%s", interactive, mode), func(t *testing.T) {
				dir := t.TempDir()
				marker := filepath.Join(dir, "started")
				state := filepath.Join(dir, "pipe-installed")
				logPath := filepath.Join(dir, "pane.log")
				t.Setenv("TEST_TMUX_REAL", realTmux)
				t.Setenv("TEST_TMUX_STATE", state)
				t.Setenv("TEST_TMUX_LOG", logPath)
				t.Setenv("TEST_TMUX_MODE", mode)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(`#!/bin/sh
case "$*" in
  *"'pipe-pane'"*)
    "$TEST_TMUX_REAL" "$@" || exit $?
    # pipe-pane can return before the log sink creates its file.
    while [ ! -f "$TEST_TMUX_LOG" ]; do sleep 0.01; done
    : > "$TEST_TMUX_STATE"
    if [ "$TEST_TMUX_MODE" = canceled ]; then
      while [ ! -f "$TEST_TMUX_STATE.ack" ]; do sleep 0.01; done
      exit 0
    fi
    echo 'lost pipe-pane reply' >&2
    exit 1 ;;
  *"list-windows -a"*)
    if [ "$TEST_TMUX_MODE" = failed-unverified ] && [ -f "$TEST_TMUX_STATE" ]; then
      echo 'could not inspect window' >&2
      exit 1
    fi ;;
esac
exec "$TEST_TMUX_REAL" "$@"
`), 0o755))
				originalPath := os.Getenv("PATH")
				t.Setenv("PATH", dir+string(os.PathListSeparator)+originalPath)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if mode == "canceled" {
					go func() {
						ticker := time.NewTicker(10 * time.Millisecond)
						defer ticker.Stop()
						for {
							select {
							case <-ctx.Done():
								return
							case <-ticker.C:
								if _, err := os.Stat(state); err == nil {
									cancel()
									_ = os.WriteFile(state+".ack", nil, 0o600)
									return
								}
							}
						}
					}()
				}
				var id WindowIdentity
				result, err := Run(ctx, RunParams{
					SessionName: testSession, TicketID: "pipe-" + randomSuffix(), Dir: dir,
					Binary: "/usr/bin/touch", Args: []string{marker}, LogFile: logPath,
					Interactive: interactive, IdleChannel: "idle-" + randomSuffix(),
					OnWindowCreated: func(created WindowIdentity) error {
						id = created
						t.Cleanup(func() {
							// Use the original client so the shim cannot deny cleanup.
							_ = exec.Command(realTmux, "-S", id.SocketPath, "-N", "if-shell", "-F", id.serverGuard(), "kill-window -t "+id.WindowID).Run()
						})
						return nil
					},
					BeforeRelease: func() error { t.Error("launch continued after interrupted pipe setup"); return nil },
					OnReady:       func() { t.Error("launch became ready after interrupted pipe setup") },
				})
				if mode == "canceled" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorContains(t, err, "lost pipe-pane reply")
				}
				if mode == "failed-unverified" {
					require.ErrorIs(t, err, process.ErrTerminationUncertain)
					assert.Equal(t, process.TerminationUnknown, result.Termination)
				} else {
					require.NotErrorIs(t, err, process.ErrTerminationUncertain)
					assert.Equal(t, process.TerminationWindowGone, result.Termination)
					t.Setenv("PATH", originalPath)
					present, err := InspectWindowIdentity(id)
					require.NoError(t, err)
					assert.False(t, present)
				}
				assert.NoFileExists(t, marker)
			})
		}
	}
}
