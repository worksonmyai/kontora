package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

// testSession groups windows on the isolated test server set up by TestMain.
var testSession = fmt.Sprintf("kontora-tmuxtest-%d", os.Getpid())

func TestMain(m *testing.M) {
	// The test executable also runs the sink that pipe-pane starts.
	if len(os.Args) >= 2 && os.Args[1] == "pty-log-sink" {
		if len(os.Args) != 3 && len(os.Args) != 4 {
			os.Exit(2)
		}
		if err := DrainPaneLog(os.Stdin, os.Args[2], os.Args[3:]...); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// A separate session alone still shares the developer's live server. Clear
	// the inherited socket and use a short private directory (macOS sun_path
	// is limited to about 104 bytes) for every integration test in this package.
	dir, err := os.MkdirTemp("/tmp", "kt")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for key, value := range map[string]string{"TMUX": "", "TMUX_TMPDIR": dir} {
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			_ = os.RemoveAll(dir)
			os.Exit(1)
		}
	}
	// Keep the private server alive between tests that remove their last window.
	if _, err := exec.LookPath("tmux"); err == nil {
		out, err := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-s", testSession+"-anchor", "--", "sleep", "3600").CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "starting test tmux server: %s: %v\n", out, err)
			_ = exec.Command("tmux", "-N", "kill-server").Run()
			_ = os.RemoveAll(dir)
			os.Exit(1)
		}
	}
	code := m.Run()
	_ = exec.Command("tmux", "-N", "kill-server").Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func skipIfNoTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not in PATH")
	}
}

func waitForWindow(t *testing.T, ticketID string, want bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if HasWindow(testSession, ticketID) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for window %s exists=%v", ticketID, want)
}

// startTestWindow creates a tmux window in the test session running cmd in dir.
// Lazily creates the session if it doesn't exist.
func startTestWindow(t *testing.T, ticketID, dir string, cmd ...string) {
	t.Helper()
	if exec.Command("tmux", "has-session", "-t", "="+testSession).Run() != nil {
		args := make([]string, 0, 8+len(cmd))
		args = append(args, "new-session", "-d", "-s", testSession, "-n", ticketID, "-c", dir, "--")
		args = append(args, cmd...)
		out, err := exec.Command("tmux", args...).CombinedOutput()
		require.NoError(t, err, "tmux new-session: %s", strings.TrimSpace(string(out)))
	} else {
		args := make([]string, 0, 7+len(cmd))
		args = append(args, "new-window", "-t", "="+testSession+":", "-n", ticketID, "-c", dir, "--")
		args = append(args, cmd...)
		out, err := exec.Command("tmux", args...).CombinedOutput()
		require.NoError(t, err, "tmux new-window: %s", strings.TrimSpace(string(out)))
	}
}

func TestDetachedWindowCreation(t *testing.T) {
	skipIfNoTmux(t)
	t.Setenv("LC_ALL", "C")
	session := "detached-" + randomSuffix()
	out, err := exec.Command("tmux", "new-session", "-d", "-s", session, "-n", "selected", "--", "sleep", "60").CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-session", "-t", "="+session).Run() })
	cmd := exec.Command("tmux", "attach-session", "-t", "="+session)
	cmd.Env = append(os.Environ(), "TERM=xterm")
	ptmx, err := pty.Start(cmd)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptmx.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	require.Eventually(t, func() bool {
		out, _ := exec.Command("tmux", "display-message", "-p", "-t", "="+session+":", "#{session_attached}").Output()
		return strings.TrimSpace(string(out)) == "1"
	}, 5*time.Second, 20*time.Millisecond)

	dir := t.TempDir()
	require.NoError(t, newWindow(session, "ordinary", dir, "sleep 60"))
	id, err := newWindowIdentity(session, "stable", dir, "sleep 60")
	require.NoError(t, err)
	present, err := InspectWindowIdentity(id)
	require.NoError(t, err)
	require.True(t, present)
	out, err = exec.Command("tmux", "display-message", "-p", "-t", "="+session+":", "#{window_name}").CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "selected\n", string(out))
	fresh := session + "-fresh"
	id, err = newWindowIdentity(fresh, "first", dir, "sleep 60")
	require.NoError(t, err)
	t.Cleanup(func() { _ = KillWindowIdentity(id) })
}

func TestDetachedWindowCreationRetriesOnlyConfirmedRejections(t *testing.T) {
	for _, tc := range []struct {
		name, windowReply, sessionReply, retryReply, wantCalls string
		wantErr                                                string
		uncertain                                              bool
	}{
		{name: "session race", windowReply: "can't find session: jobs", sessionReply: "duplicate session: jobs", wantCalls: "new-window\nnew-session\nnew-window\n"},
		{name: "server with no sessions", windowReply: "no current target", wantCalls: "new-window\nnew-session\n"},
		{name: "rejected fallback", windowReply: "no current target", sessionReply: "no server running on /tmp/jobs", wantCalls: "new-window\nnew-session\n", wantErr: "no server running"},
		{name: "rejected final retry", windowReply: "no current target", sessionReply: "duplicate session: jobs", retryReply: "no current target", wantCalls: "new-window\nnew-session\nnew-window\n", wantErr: "no current target"},
		{name: "ambiguous fallback", windowReply: "no current target", sessionReply: "server disconnected", wantCalls: "new-window\nnew-session\n", wantErr: "server disconnected", uncertain: true},
		{name: "ambiguous reply", windowReply: "server disconnected", wantCalls: "new-window\n", wantErr: "server disconnected", uncertain: true},
		{name: "permission error", windowReply: "error connecting to /tmp/jobs (Permission denied)", wantCalls: "new-window\n", wantErr: "Permission denied", uncertain: true},
		{name: "contradictory reply", windowReply: "can't find session: jobs\ncreated a window", wantCalls: "new-window\n", wantErr: "created a window", uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(`#!/bin/sh
[ "$1" = -u ] && [ "$3" = -d ] || exit 99
printf '%s\n' "$2" >> "$TMUX_TEST_CALLS"
case "$2" in
new-session) reply="$TMUX_TEST_SESSION_REPLY" ;;
new-window)
    if grep -q '^new-session$' "$TMUX_TEST_CALLS"; then
        reply="$TMUX_TEST_RETRY_REPLY"
    else
        reply="$TMUX_TEST_WINDOW_REPLY"
    fi ;;
*) exit 99 ;;
esac
if [ -n "$reply" ]; then printf '%s\n' "$reply" >&2; exit 1; fi
printf '/tmp/jobs\t10\t20\t$1\t@2\n'
`), 0o755))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("TMUX_TEST_CALLS", calls)
			t.Setenv("TMUX_TEST_WINDOW_REPLY", tc.windowReply)
			t.Setenv("TMUX_TEST_SESSION_REPLY", tc.sessionReply)
			t.Setenv("TMUX_TEST_RETRY_REPLY", tc.retryReply)
			id, err := newWindowIdentity("jobs", "test", dir, "true")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Equal(t, tc.uncertain, errors.Is(err, process.ErrTerminationUncertain))
				assert.Empty(t, id)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "@2", id.WindowID)
			}
			out, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Equal(t, tc.wantCalls, string(out))
		})
	}
}

func TestUnreleasedWrapperExitsWithoutStartingPayload(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Symlink("/usr/bin/true", filepath.Join(dir, "sleep")))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprintf("interactive=%v", interactive), func(t *testing.T) {
			marker := filepath.Join(dir, "started")
			cmd := []string{"/usr/bin/touch", marker}
			ready, exit := filepath.Join(dir, "ready"), filepath.Join(dir, "exit")
			var path string
			var err error
			if interactive {
				path, err = writeInteractiveWrapper(dir, cmd, "", ready, nil, nil)
			} else {
				path, err = writeStandardWrapper(dir, cmd, exit, ready, nil, nil, false)
			}
			require.NoError(t, err)
			t.Cleanup(func() { _ = os.Remove(path) })
			var status *exec.ExitError
			require.ErrorAs(t, exec.Command(path).Run(), &status)
			assert.Equal(t, 125, status.ExitCode())
			assert.NoFileExists(t, marker)
			assert.NoFileExists(t, exit)
			assert.NoFileExists(t, path)
		})
	}
}

func TestChannelName(t *testing.T) {
	assert.Equal(t, "kontora-tst-001", ChannelName(DefaultSessionName, "tst-001"))
}

func TestWindowTarget(t *testing.T) {
	assert.Equal(t, "=kontora:=tst-001", WindowTarget(DefaultSessionName, "tst-001"))
}

func TestSendKeys(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-sk-" + randomSuffix()
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.txt")

	// Start a window running a shell that waits for commands.
	// SendKeys sends a command that creates a file, proving keystrokes arrive.
	startTestWindow(t, ticketID, dir, "sh")
	t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })
	waitForWindow(t, ticketID, true, 5*time.Second)
	// Give the shell inside tmux a moment to initialize.
	time.Sleep(300 * time.Millisecond)

	require.NoError(t, SendKeys(testSession, ticketID, "echo SENDKEYS_OK > "+outFile))

	// Wait for the command to execute and write the file.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(outFile); err == nil && strings.Contains(string(data), "SENDKEYS_OK") {
			return // success
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for SendKeys output file")
}

func TestCompactChannelName(t *testing.T) {
	assert.Equal(t, "kontora-tst-001-compact", CompactChannelName(DefaultSessionName, "tst-001", ""))
	assert.Equal(t, "kontora-tst-001-compact-code-2", CompactChannelName(DefaultSessionName, "tst-001", "code-2"))
}

// TestSendKeysUnderReadOnlyClient covers the failure that paused live tickets:
// tmux resolves a target client for send-keys and refuses the command when that
// client attached with -r, whatever window the send targets. Runs on its own
// tmux server, because a read-only client on the default one would break a
// daemon running beside the test.
func TestSendKeysUnderReadOnlyClient(t *testing.T) {
	skipIfNoTmux(t)
	// Not t.TempDir(): it embeds the test name, and the socket tmux puts under
	// TMUX_TMPDIR then overruns the ~104-byte sun_path limit on macOS.
	tmpdir, err := os.MkdirTemp("", "kt")
	require.NoError(t, err)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", tmpdir)

	session := "kontora-rotest-" + randomSuffix()
	t.Cleanup(func() {
		_ = exec.Command("tmux", "kill-session", "-t", "="+session).Run()
		_ = os.RemoveAll(tmpdir)
	})

	ticketID := "test-ro-" + randomSuffix()
	dir := t.TempDir()

	out, err := exec.Command("tmux", "new-session", "-d", "-s", session, "-n", ticketID, "-c", dir, "--", "sh").CombinedOutput()
	require.NoError(t, err, "tmux new-session: %s", strings.TrimSpace(string(out)))
	time.Sleep(300 * time.Millisecond)

	// Control mode attaches without a pty, and -r is what marks the client
	// read-only. Its stdin stays open so the client stays attached.
	attach := exec.Command("tmux", "-C", "attach-session", "-t", WindowTarget(session, ticketID), "-r")
	stdin, err := attach.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, attach.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = attach.Process.Kill()
		_ = attach.Wait()
	})
	requireReadOnlyClient(t)

	cases := []struct {
		name string
		send func(marker, path string) error
	}{
		{
			name: "SendKeys",
			send: func(marker, path string) error {
				return SendKeys(session, ticketID, "echo "+marker+" > "+path)
			},
		},
		{
			name: "SendKeysLiteral",
			send: func(marker, path string) error {
				return SendKeysLiteral(session, ticketID, "echo '"+marker+" Enter' > "+path)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outFile := filepath.Join(dir, tc.name+".txt")
			require.NoError(t, tc.send(tc.name+"_OK", outFile))
			requireFileContains(t, outFile, tc.name+"_OK", 5*time.Second)
		})
	}
}

func TestSendKeysUnderReadOnlyClientKeepsParentServer(t *testing.T) {
	skipIfNoTmux(t)

	testBinary, err := os.Executable()
	require.NoError(t, err)

	socket := "kontora-parenttest-" + randomSuffix()
	session := "kontora-parenttest-" + randomSuffix()
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

	exitFile := filepath.Join(t.TempDir(), "exit")
	script := fmt.Sprintf(
		"%s -test.run=^TestSendKeysUnderReadOnlyClient$ -test.count=1; printf '%%s' $? > %s; sleep 30",
		shellQuote(testBinary),
		shellQuote(exitFile),
	)
	out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", session, "-n", "runner", "--", "/bin/sh", "-c", script).CombinedOutput()
	require.NoError(t, err, "tmux new-session: %s", strings.TrimSpace(string(out)))

	requireFileContains(t, exitFile, "0", 10*time.Second)
	require.NoError(t, exec.Command("tmux", "-L", socket, "has-session", "-t", "="+session).Run())
}

// requireReadOnlyClient waits for an attaching client to show up as read-only,
// so a send that runs before the attach lands cannot pass by accident.
func requireReadOnlyClient(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command("tmux", "list-clients", "-F", "#{client_readonly}").Output()
		if err == nil && strings.Contains(string(out), "1") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for a read-only tmux client")
}

func requireFileContains(t *testing.T, path, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in %s", want, path)
}

func TestSendKeysLiteral(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-skl-" + randomSuffix()
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.txt")

	startTestWindow(t, ticketID, dir, "sh")
	t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })
	waitForWindow(t, ticketID, true, 5*time.Second)
	time.Sleep(300 * time.Millisecond)

	// "Enter" in the text proves the literal form: SendKeys would read it as
	// the key and submit an incomplete command.
	require.NoError(t, SendKeysLiteral(testSession, ticketID, "echo 'Enter C-c' > "+outFile))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(outFile); err == nil && strings.Contains(string(data), "Enter C-c") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for SendKeysLiteral output file")
}

func TestKillWindow(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-kill-" + randomSuffix()
	startTestWindow(t, ticketID, t.TempDir(), "sleep", "999")

	waitForWindow(t, ticketID, true, 5*time.Second)

	require.NoError(t, KillWindow(testSession, ticketID))

	waitForWindow(t, ticketID, false, 5*time.Second)
}

func TestListWindows(t *testing.T) {
	skipIfNoTmux(t)

	suffix := randomSuffix()
	taskID1 := "test-list1-" + suffix
	taskID2 := "test-list2-" + suffix

	dir := t.TempDir()

	startTestWindow(t, taskID1, dir, "sleep", "999")
	startTestWindow(t, taskID2, dir, "sleep", "999")
	t.Cleanup(func() {
		_ = KillWindow(testSession, taskID1)
		_ = KillWindow(testSession, taskID2)
	})

	waitForWindow(t, taskID1, true, 5*time.Second)
	waitForWindow(t, taskID2, true, 5*time.Second)

	windows, err := ListWindows(testSession)
	require.NoError(t, err)

	assert.Contains(t, windows, taskID1)
	assert.Contains(t, windows, taskID2)
}

func TestPipePaneTo(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-pipe-" + randomSuffix()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "nested dir", "output '雪 $(printf bad) #{pid}.log")
	gate := filepath.Join(dir, "gate")
	script, err := writeInteractiveWrapper(dir, []string{"sh", "-c", "echo KONTORA_TEST_OUTPUT; sleep 1"}, "", gate, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(script) })
	startTestWindow(t, ticketID, dir, script)
	t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })

	require.NoError(t, PipePaneTo(testSession, ticketID, logPath))
	require.NoError(t, os.WriteFile(gate, []byte("go"), 0o644))
	requireFileContains(t, logPath, "KONTORA_TEST_OUTPUT", 5*time.Second)
	waitForWindow(t, ticketID, false, 5*time.Second)
}

func TestWriteInteractiveWrapper(t *testing.T) {
	cases := []struct {
		name     string
		cmd      []string
		gateFile string
		env      map[string]string
		pathDirs []string
		wantExec bool
		wantGate bool
		wantPath string
	}{
		{
			name:     "with gate",
			cmd:      []string{"claude", "--dangerously-skip-permissions", "do stuff"},
			gateFile: "/tmp/gate",
			wantExec: true,
			wantGate: true,
		},
		{
			name:     "without gate",
			cmd:      []string{"claude", "prompt"},
			gateFile: "",
			wantExec: true,
			wantGate: false,
		},
		{
			name:     "with env",
			cmd:      []string{"claude", "prompt"},
			env:      map[string]string{"FOO": "bar", "BAZ": "qux", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "0"},
			wantExec: true,
		},
		{
			name:     "path dirs are appended, not substituted",
			cmd:      []string{"claude", "prompt"},
			pathDirs: []string{"/home/u/.local/bin", "/opt/homebrew/bin"},
			wantExec: true,
			wantPath: `export PATH="$PATH":'/home/u/.local/bin':'/opt/homebrew/bin'`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, err := writeInteractiveWrapper(t.TempDir(), tc.cmd, "", tc.gateFile, tc.env, tc.pathDirs)
			require.NoError(t, err)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			script := string(data)

			assert.Contains(t, script, "exec ")
			assert.NotContains(t, script, "echo $?")
			if tc.wantGate {
				assert.Contains(t, script, "/tmp/gate")
			} else {
				assert.NotContains(t, script, "while [")
			}
			for k, v := range tc.env {
				assert.Contains(t, script, fmt.Sprintf("export %s='%s'", k, v))
			}
			assert.Less(t, strings.LastIndex(script, "export CLAUDE_CODE_DISABLE_BACKGROUND_TASKS='0'"), strings.Index(script, "export CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"))
			assert.Less(t, strings.Index(script, "export CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"), strings.Index(script, "exec "))
			if tc.wantPath != "" {
				assert.Contains(t, script, tc.wantPath)
			} else {
				assert.NotContains(t, script, "export PATH")
			}
		})
	}
}

// A PATH the config set must survive the append: the script adds to it rather
// than writing its own list over it.
func TestWriteInteractiveWrapper_PathAppendFollowsEnvExport(t *testing.T) {
	path, err := writeInteractiveWrapper(t.TempDir(), []string{"claude"}, "", "", map[string]string{"PATH": "/from/config"}, []string{"/home/u/.local/bin"})
	require.NoError(t, err)
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	script := string(data)

	assert.Less(t, strings.Index(script, "export PATH='/from/config'"), strings.Index(script, `export PATH="$PATH"`))
}

func TestWriteStandardWrapper(t *testing.T) {
	cases := []struct {
		name               string
		env                map[string]string
		pathDirs           []string
		wantPath           string
		requireTermination bool
	}{
		{name: "no env"},
		{name: "with env", env: map[string]string{"KEY": "value"}},
		{name: "required termination disables debug shell", requireTermination: true},
		{
			name:     "with path dirs",
			pathDirs: []string{"/home/u/.local/bin"},
			wantPath: `export PATH="$PATH":'/home/u/.local/bin'`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, err := writeStandardWrapper(t.TempDir(), []string{"echo", "hello"}, "/tmp/exit", "", tc.env, tc.pathDirs, tc.requireTermination)
			require.NoError(t, err)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			script := string(data)

			assert.Contains(t, script, "'echo' 'hello'")
			assert.Contains(t, script, "_EC=$?")
			assert.Contains(t, script, "echo $_EC > '/tmp/exit'")
			if tc.requireTermination {
				assert.NotContains(t, script, `exec "${SHELL:-/bin/sh}"`)
			} else {
				assert.Contains(t, script, `exec "${SHELL:-/bin/sh}"`)
			}
			for k, v := range tc.env {
				assert.Contains(t, script, fmt.Sprintf("export %s='%s'", k, v))
			}
			if tc.wantPath != "" {
				assert.Contains(t, script, tc.wantPath)
			} else {
				assert.NotContains(t, script, "export PATH")
			}
		})
	}
}

func TestWriteEnvExports_InvalidKeys(t *testing.T) {
	var b strings.Builder
	writeEnvExports(&b, map[string]string{
		"VALID_KEY":      "good",
		"ALSO_VALID1":    "good",
		"bad;rm -rf /":   "injected",
		"$(evil)":        "injected",
		"has space":      "injected",
		"":               "empty",
		"123_STARTS_NUM": "injected",
		"_UNDERSCORE_OK": "good",
	})
	script := b.String()

	assert.Contains(t, script, "export VALID_KEY='good'")
	assert.Contains(t, script, "export ALSO_VALID1='good'")
	assert.Contains(t, script, "export _UNDERSCORE_OK='good'")
	assert.NotContains(t, script, "rm -rf")
	assert.NotContains(t, script, "evil")
	assert.NotContains(t, script, "has space")
	assert.NotContains(t, script, "123_STARTS_NUM")
}

// --- Runner tests ---

func TestRunExitCode(t *testing.T) {
	skipIfNoTmux(t)

	cases := []struct {
		name               string
		binary             string
		wantExitCode       int
		requireTermination bool
	}{
		{"success", "true", 0, false},
		{"failure", "false", 1, false},
		{"required success", "true", 0, true},
		{"required failure", "false", 1, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ticketID := "test-r-" + tc.name + "-" + randomSuffix()
			t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })
			result, err := Run(context.Background(), RunParams{
				SessionName:        testSession,
				Binary:             tc.binary,
				Dir:                t.TempDir(),
				TicketID:           ticketID,
				RequireTermination: tc.requireTermination,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.wantExitCode, result.ExitCode)
			assert.True(t, result.NormalExit)
			if tc.requireTermination {
				assert.Equal(t, process.TerminationWindowGone, result.Termination)
				present, inspectErr := InspectWindow(testSession, ticketID)
				require.NoError(t, inspectErr)
				assert.False(t, present)
			}
			assert.False(t, result.StartedAt.IsZero(), "StartedAt is zero")
			assert.False(t, result.ExitedAt.IsZero(), "ExitedAt is zero")
		})
	}
}

func TestRunTimeout(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-rtmo-" + randomSuffix()
	result, err := Run(context.Background(), RunParams{
		SessionName: testSession,
		Binary:      "sleep",
		Args:        []string{"999"},
		Dir:         t.TempDir(),
		Timeout:     500 * time.Millisecond,
		TicketID:    ticketID,
	})
	require.Error(t, err)
	assert.Equal(t, -1, result.ExitCode)

	waitForWindow(t, ticketID, false, 5*time.Second)
}

func TestRunContextCancel(t *testing.T) {
	skipIfNoTmux(t)

	ctx, cancel := context.WithCancel(context.Background())
	ticketID := "test-rctx-" + randomSuffix()

	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()

	result, err := Run(ctx, RunParams{
		SessionName: testSession,
		Binary:      "sleep",
		Args:        []string{"999"},
		Dir:         t.TempDir(),
		TicketID:    ticketID,
	})
	require.Error(t, err)
	assert.Equal(t, -1, result.ExitCode)

	waitForWindow(t, ticketID, false, 5*time.Second)
}

func TestRunLogCapture(t *testing.T) {
	skipIfNoTmux(t)

	for _, tc := range []struct {
		name               string
		locale             string
		requireTermination bool
		wantCode           int
		captureFailure     bool
	}{
		{name: "inherited locale"},
		{name: "C locale", locale: "C"},
		{name: "required failure retains logs not shell", requireTermination: true, wantCode: 7},
		{name: "capture failure preserves the check exit code", requireTermination: true, wantCode: 1, captureFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.locale != "" {
				t.Setenv("LC_ALL", tc.locale)
				t.Setenv("TMUX", "")
				// Even an empty TMUX makes tmux use UTF-8.
				require.NoError(t, os.Unsetenv("TMUX"))
			}
			dir := t.TempDir()
			logPath := filepath.Join(dir, "test.log")
			if tc.captureFailure {
				require.NoError(t, os.Mkdir(logPath, 0o700))
			}
			ticketID := "test-rlog-" + randomSuffix()
			t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })

			result, err := Run(context.Background(), RunParams{
				SessionName:        testSession,
				Binary:             "sh",
				Args:               []string{"-c", fmt.Sprintf("echo RUNNER_LOG_TEST; sleep 1; exit %d", tc.wantCode)},
				Dir:                dir,
				TicketID:           ticketID,
				LogFile:            logPath,
				WaitForLog:         tc.requireTermination,
				RequireTermination: tc.requireTermination,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.wantCode, result.ExitCode)
			if tc.requireTermination {
				assert.Equal(t, process.TerminationWindowGone, result.Termination)
			}

			if tc.captureFailure {
				require.ErrorContains(t, result.LogCaptureError, "incomplete")
				return
			}
			require.NoError(t, result.LogCaptureError)
			data, err := os.ReadFile(logPath)
			require.NoError(t, err)
			assert.Contains(t, string(data), "RUNNER_LOG_TEST")
		})
	}
}

func randomSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func TestRunWindowVanished(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-rvan-" + randomSuffix()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := Run(ctx, RunParams{
		SessionName: testSession,
		Binary:      "sleep",
		Args:        []string{"999"},
		Dir:         t.TempDir(),
		TicketID:    ticketID,
		OnReady:     func() { require.NoError(t, KillWindow(testSession, ticketID)) },
	})
	require.ErrorContains(t, err, "vanished")
	assert.Equal(t, -1, result.ExitCode)
}

func TestRunInteractiveWindowVanished(t *testing.T) {
	skipIfNoTmux(t)

	// Keep a dummy window alive so the session survives the kill,
	// forcing the windowGone poll path instead of hookFired.
	anchor := "test-rivan-anchor-" + randomSuffix()
	startTestWindow(t, anchor, t.TempDir(), "sleep", "999")
	t.Cleanup(func() { _ = KillWindow(testSession, anchor) })

	ticketID := "test-rivan-" + randomSuffix()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := Run(ctx, RunParams{
		SessionName:        testSession,
		Binary:             "sleep",
		Args:               []string{"999"},
		Dir:                t.TempDir(),
		TicketID:           ticketID,
		Interactive:        true,
		ObservePayloadExit: true,
		IdleChannel:        "idle-" + randomSuffix(),
		MinDuration:        -1,
		OnReady:            func() { require.NoError(t, KillWindow(testSession, ticketID)) },
	})
	require.NoError(t, err)
	assert.Equal(t, 1, result.ExitCode)
	assert.False(t, result.NormalExit)
}

func TestRunInteractiveTimeout(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-rito-" + randomSuffix()
	channel := "idle-" + randomSuffix()
	result, err := Run(context.Background(), RunParams{
		SessionName: testSession,
		Binary:      "sleep",
		Args:        []string{"999"},
		Dir:         t.TempDir(),
		Timeout:     500 * time.Millisecond,
		TicketID:    ticketID,
		Interactive: true,
		IdleChannel: channel,
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, -1, result.ExitCode)
	assert.Equal(t, process.TerminationWindowGone, result.Termination)

	waitForWindow(t, ticketID, false, 5*time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	require.Error(t, exec.CommandContext(ctx, "tmux", "wait-for", channel).Run())
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded, "teardown must not latch a synthetic hook")
}

func TestRunInteractiveMinDuration(t *testing.T) {
	skipIfNoTmux(t)

	ticketID := "test-rimd-" + randomSuffix()
	channel := "idle-" + randomSuffix()

	// Signal quickly — simulates agent crash on startup.
	go func() {
		time.Sleep(500 * time.Millisecond)
		_ = exec.Command("tmux", "wait-for", "-S", channel).Run()
	}()

	t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })

	result, err := Run(context.Background(), RunParams{
		SessionName: testSession,
		Binary:      "sleep",
		Args:        []string{"999"},
		Dir:         t.TempDir(),
		Timeout:     10 * time.Second,
		TicketID:    ticketID,
		Interactive: true,
		IdleChannel: channel,
	})
	require.ErrorContains(t, err, "exited too quickly")
	assert.Equal(t, 1, result.ExitCode)
}

func TestRunInteractiveWaitFor(t *testing.T) {
	skipIfNoTmux(t)

	for _, tc := range []struct {
		name, finish string
		observe      bool
		code         int
		normal       bool
	}{
		{name: "synthetic status", finish: "exit 0"},
		{name: "confirmed success", finish: "exit 0", observe: true, normal: true},
		{name: "confirmed failure", finish: "exit 7", observe: true, code: 7, normal: true},
		{name: "signal after slash exit", finish: `kill -TERM "$$"`, observe: true, code: 143},
		{name: "no payload status after slash exit", finish: `tmux kill-pane -t "$TMUX_PANE"`, observe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ticketID := "test-riwf-" + randomSuffix()
			channel := "idle-" + randomSuffix()
			t.Cleanup(func() { _ = KillWindow(testSession, ticketID) })

			result, err := Run(t.Context(), RunParams{
				SessionName:        testSession,
				Binary:             "/bin/sh",
				Args:               []string{"-c", `tmux wait-for -S "$1" && IFS= read -r line && [ "$line" = /exit ] || exit 99; ` + tc.finish, "agent", channel},
				Dir:                t.TempDir(),
				Timeout:            10 * time.Second,
				TicketID:           ticketID,
				Interactive:        true,
				ObservePayloadExit: tc.observe,
				IdleChannel:        channel,
				MinDuration:        -1,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.code, result.ExitCode)
			assert.Equal(t, tc.normal, result.NormalExit)
			assert.Equal(t, process.TerminationWindowGone, result.Termination)
		})
	}
}
