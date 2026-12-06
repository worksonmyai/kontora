package lua

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

func TestExecCommand(t *testing.T) {
	script := writeExecutable(t, `case "$1" in
	inspect)
		IFS= read -r line
		printf '%s|%s|%s|%s' "$line" "$2" "$DEMO" "$SECOND"
		printf '%s' "$PWD" >&2
		exit 7 ;;
	env) /usr/bin/env ;;
	large)
		/usr/bin/head -c 1048577 /dev/zero | /usr/bin/tr '\000' x
		/usr/bin/head -c 1048577 /dev/zero | /usr/bin/tr '\000' y >&2 ;;
	tail)
		printf 'prefix €end\377'
		printf 'unchanged stderr' >&2 ;;
	esac`)
	dir := t.TempDir()
	p := loadHostProbe(t, Options{Env: []string{
		"PATH=.:" + filepath.Dir(script), "PWD=/old-working-directory", "DEMO=base", "KONTORA_TOKEN=hidden", "KONTORA_WEB_TOKEN=hidden",
	}}, `
		local r = k.exec(input.settings)
		return {summary = tostring(r.code), output = r.stdout .. "\n" .. r.stderr}
	`)
	for _, tc := range []struct {
		name     string
		settings map[string]any
		check    func(*testing.T, ProbeResult)
		wantErr  string
	}{
		{
			name: "exit code, arguments, stdin, env and working directory",
			settings: map[string]any{
				"cmd": []string{filepath.Base(script), "inspect", "a; b"}, "dir": dir,
				"env": map[string]string{"DEMO": "overridden", "SECOND": "new"}, "stdin": "input\n",
			},
			check: func(t *testing.T, got ProbeResult) {
				assert.Equal(t, "7", got.Summary)
				stdout, stderr, _ := strings.Cut(got.Output, "\n")
				assert.Equal(t, "input|a; b|overridden|new", stdout)
				info, err := os.Stat(stderr)
				require.NoError(t, err)
				wantDir, err := os.Stat(dir)
				require.NoError(t, err)
				assert.True(t, os.SameFile(info, wantDir))
			},
		},
		{
			name: "tokens removed from base and overrides",
			settings: map[string]any{
				"cmd": []string{script, "env"}, "env": map[string]string{"KONTORA_OPERATOR_TOKEN": "hidden"},
			},
			check: func(t *testing.T, got ProbeResult) {
				assert.Equal(t, "0", got.Summary)
				assert.Contains(t, got.Output, "DEMO=base\n")
				for _, key := range []string{"KONTORA_TOKEN", "KONTORA_WEB_TOKEN", "KONTORA_OPERATOR_TOKEN"} {
					assert.NotContains(t, got.Output, key+"=")
				}
			},
		},
		{
			name:     "sets PWD for executables that read it directly",
			settings: map[string]any{"cmd": []string{"/usr/bin/env"}, "dir": dir},
			check: func(t *testing.T, got ProbeResult) {
				assert.Contains(t, got.Output, "PWD="+dir+"\n")
			},
		},
		{
			name:     "explicit PWD takes precedence",
			settings: map[string]any{"cmd": []string{"/usr/bin/env"}, "dir": dir, "env": map[string]string{"PWD": "/explicit"}},
			check: func(t *testing.T, got ProbeResult) {
				assert.Contains(t, got.Output, "PWD=/explicit\n")
			},
		},
		{
			name:     "1 MiB per stream",
			settings: map[string]any{"cmd": []string{script, "large"}},
			check: func(t *testing.T, got ProbeResult) {
				assert.Equal(t, "0", got.Summary)
				stdout, stderr, _ := strings.Cut(got.Output, "\n")
				assertHostOutput(t, "stdout", strings.Repeat("x", 1<<20), stdout)
				assertHostOutput(t, "stderr", strings.Repeat("y", 1<<20), stderr)
			},
		},
		{
			name:     "stdout tail removes incomplete and invalid UTF-8",
			settings: map[string]any{"cmd": []string{script, "tail"}, "stdout_tail": 6},
			check: func(t *testing.T, got ProbeResult) {
				assert.Equal(t, "0", got.Summary)
				assert.Equal(t, "end\nunchanged stderr", got.Output)
			},
		},
		{name: "zero stdout tail rejected", settings: map[string]any{"cmd": []string{script}, "stdout_tail": 0}, wantErr: "stdout_tail must be an integer"},
		{name: "too large stdout tail rejected", settings: map[string]any{"cmd": []string{script}, "stdout_tail": (1 << 20) + 1}, wantErr: "stdout_tail must be an integer"},
		{name: "fractional stdout tail rejected", settings: map[string]any{"cmd": []string{script}, "stdout_tail": 1.5}, wantErr: "stdout_tail must be an integer"},
		{name: "shell string rejected", settings: map[string]any{"cmd": "echo text"}, wantErr: "cmd must be a table"},
		{name: "missing executable", settings: map[string]any{"cmd": []string{"missing"}}, wantErr: `executable "missing" not found in absolute PATH directories; relative entries are ignored`},
		{name: "empty executable", settings: map[string]any{"cmd": []string{""}}, wantErr: "cmd[1] must be a nonempty executable name or path"},
		{name: "unknown option", settings: map[string]any{"cmd": []string{script}, "dri": dir}, wantErr: `unknown option "dri"`},
		{name: "invalid environment key", settings: map[string]any{"cmd": []string{script}, "env": map[string]string{"A=B": "x"}}, wantErr: "env keys must be nonempty and must not contain '='"},
		{name: "NUL in environment value", settings: map[string]any{"cmd": []string{script}, "env": map[string]string{"A": "x\x00"}}, wantErr: "env keys and values must not contain NUL bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hostProbe(t.Context(), t, p, tc.settings)
			if tc.wantErr != "" {
				requireTemporaryHostError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			tc.check(t, got)
		})
	}
}

func TestExecCommandGroupCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, redirect, leader string
		cancel, leaderExited   bool
	}{
		{name: "cancel with leader still running", leader: "wait", cancel: true},
		{name: "cancel after leader exits with pipes open", leader: "exit 7", cancel: true, leaderExited: true},
		{name: "clean up remaining child on success", redirect: "</dev/null >/dev/null 2>&1", leader: "exit 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			script := writeExecutable(t, `printf '%s\n' "$$" > "$1"
			(
				printf 'ready' > "$2"
				for delay in 1 2 3 4 5 6 7 8 9 10; do
					[ ! -e "$3" ] || { printf 'survived' > "$2"; exit; }
					/bin/sleep 0.5
				done
			) `+tc.redirect+` &
			while [ ! -s "$2" ]; do /bin/sleep 0.01; done
			`+tc.leader)
			dir := t.TempDir()
			pidPath, childPath, releasePath := filepath.Join(dir, "pid"), filepath.Join(dir, "child"), filepath.Join(dir, "release")
			p := loadHostProbe(t, Options{}, `k.exec(input.settings)`)
			settings := map[string]any{"cmd": []string{script, pidPath, childPath, releasePath}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := hostProbe(ctx, t, p, settings)
				done <- err
			}()
			require.Eventually(t, func() bool {
				data, err := os.ReadFile(childPath)
				return err == nil && string(data) == "ready"
			}, 5*time.Second, 10*time.Millisecond, "child did not signal readiness")
			data, err := os.ReadFile(pidPath)
			require.NoError(t, err)
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			require.NoError(t, err)
			require.Positive(t, pid)
			if tc.cancel {
				if tc.leaderExited {
					observed := make(chan error, 1)
					go func() { observed <- awaitExecExit(pid) }()
					select {
					case err := <-observed:
						require.NoError(t, err)
					case <-time.After(5 * time.Second):
						t.Fatal("leader did not exit")
					}
				}
				cancel()
			}
			select {
			case err := <-done:
				if tc.cancel {
					requireTemporaryHostError(t, err, context.Canceled.Error())
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.NoError(t, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("k.exec did not return after command completion or cancellation")
			}
			require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "leader must be reaped before returning")
			require.NoError(t, os.WriteFile(releasePath, []byte("release"), 0o600))
			require.Never(t, func() bool {
				data, err := os.ReadFile(childPath)
				return err == nil && string(data) == "survived"
			}, time.Second, 10*time.Millisecond, "same-group child survived cleanup")
		})
	}
}

func TestExecDrainsOutputUntilDeadline(t *testing.T) {
	script := writeExecutable(t, `(/bin/sleep 1.2; printf 'late output') & exit 7`)
	p := loadHostProbe(t, Options{}, `
		local r = k.exec(input.settings)
		return {summary = tostring(r.code), output = r.stdout}
	`)
	for _, tc := range []struct {
		name, timeout string
		wantTimeout   bool
	}{
		{name: "late output with nonzero leader exit", timeout: "5s"},
		{name: "deadline while draining", timeout: "100ms", wantTimeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hostProbe(t.Context(), t, p, map[string]any{"cmd": []string{script}, "timeout": tc.timeout})
			if tc.wantTimeout {
				requireTemporaryHostError(t, err, context.DeadlineExceeded.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "7", got.Summary)
			assert.Equal(t, "late output", got.Output)
		})
	}
}

func TestExecReturnsWhileStartupIsBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	blocked, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	go func() {
		_, err := awaitExec(ctx, func(context.Context) (execResult, error) {
			close(blocked)
			<-release
			return execResult{}, nil
		})
		done <- err
	}()
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("command startup worker did not run")
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorIs(t, err, process.ErrTerminationUncertain)
	case <-time.After(2 * execCancelWait):
		t.Fatal("blocked command startup held the call after cancellation")
	}
}

func writeExecutable(t *testing.T, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-command")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+source+"\n"), 0o700))
	return path
}
