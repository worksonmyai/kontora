package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/tmux"
)

func loadAttachTestConfig(t *testing.T, board string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	data := fmt.Sprintf("tickets_dir: %q\nlogs_dir: %q\nweb:\n  enabled: false\nagents:\n  claude:\n    binary: claude\n", board, filepath.Join(dir, "logs"))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	return cfg
}

func TestRecordedAttachmentAndDebugShellReservation(t *testing.T) {
	if path := os.Getenv("KONTORA_TEST_NATIVE_ATTACH_CONFIG"); path != "" {
		cfg, err := config.Load(path)
		require.NoError(t, err)
		require.NoError(t, Attach(cfg, "tst-001", false))
		return
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not in PATH")
	}
	tmp, err := os.MkdirTemp("/tmp", "kt")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", tmp)
	call := func(args ...string) {
		t.Helper()
		out, err := exec.Command("tmux", args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	call("-f", "/dev/null", "new-session", "-d", "-s", "agent", "-n", "tst-001", "--", "/bin/sleep", "60")
	t.Cleanup(func() { _ = exec.Command("tmux", "-N", "kill-server").Run() })
	id, err := tmux.ResolveExactWindowIdentity(context.Background(), "agent", "tst-001")
	require.NoError(t, err)
	call("new-session", "-d", "-s", "viewer", "--", "/bin/sleep", "60")
	call("link-window", "-s", id.WindowID, "-t", "=viewer:")
	call("rename-window", "-t", id.WindowID, "renamed")
	call("kill-session", "-t", id.SessionID)
	call("new-session", "-d", "-s", "agent", "-n", "tst-001", "--", "/bin/sleep", "60")
	replacement, err := tmux.ResolveExactWindowIdentity(context.Background(), "agent", "tst-001")
	require.NoError(t, err)
	cfg := loadAttachTestConfig(t, t.TempDir())
	t.Setenv("TMUX", "/tmp/unrelated.sock,1,1")
	writeTicket(t, cfg.TicketsDir, "tst-001.md", "---\nid: tst-001\nstatus: failed\n---\n# Failure shell\n")
	j, err := ticketLaunchJournal(cfg)
	require.NoError(t, err)
	require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: "tst-001", Generation: "1", State: launchjournal.DebugShell, Window: id}))

	target, err := resolveAttach(cfg, "tst-001")
	require.NoError(t, err)
	assert.Equal(t, id, target.record.Window)
	items, err := buildAttachItems(cfg)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, target, items[0].target)
	require.ErrorIs(t, Delete(cfg, "tst-001"), launchjournal.ErrReserved)

	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRecordedAttachmentAndDebugShellReservation$")
	cmd.Env = append(os.Environ(), "TERM=xterm", "KONTORA_TEST_NATIVE_ATTACH_CONFIG="+filepath.Join(filepath.Dir(cfg.DaemonLockPath()), "config.yaml"))
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 80, Rows: 24})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptmx.Close() })
	output := make(chan string, 1)
	go func() {
		var captured bytes.Buffer
		_, _ = io.Copy(&captured, ptmx)
		output <- captured.String()
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var client string
	for client == "" {
		select {
		case err := <-done:
			t.Fatalf("native attach exited before detach: %v: %s", err, <-output)
		case <-ctx.Done():
			t.Fatal("native attach client not found")
		case <-time.After(30 * time.Millisecond):
			out, err := exec.Command("tmux", "-S", id.SocketPath, "list-clients", "-f", "#{m:kontora-native-view-*,#{session_name}}", "-F", "#{client_tty} #{window_id}").Output()
			fields := strings.Fields(string(out))
			if err == nil && len(fields) == 2 && fields[1] == id.WindowID {
				client = fields[0]
			}
		}
	}
	call("-S", id.SocketPath, "detach-client", "-t", client)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("native attach did not exit after detach")
	}
	out, err := exec.Command("tmux", "-S", id.SocketPath, "list-sessions", "-f", "#{m:kontora-native-view-*,#{session_name}}", "-F", "#{session_id}").Output()
	require.NoError(t, err)
	assert.Empty(t, out, "native attach must clean up its viewer after detach")

	// A session hook deletes the ticket while OpenViewer is creating its link.
	// The retained shell still exists, but it no longer authorizes attachment.
	path := filepath.Join(cfg.TicketsDir, "tst-001.md")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	call("-S", id.SocketPath, "set-hook", "-g", "after-new-session", fmt.Sprintf("run-shell 'rm -- %q'", path))
	err = attachRecordedWindow(cfg, target, false)
	call("-S", id.SocketPath, "set-hook", "-gu", "after-new-session")
	require.ErrorIs(t, err, launchjournal.ErrChanged)
	require.ErrorIs(t, err, os.ErrNotExist)
	out, err = exec.Command("tmux", "-S", id.SocketPath, "list-sessions", "-f", "#{m:kontora-native-view-*,#{session_name}}", "-F", "#{session_id}").Output()
	require.NoError(t, err)
	assert.Empty(t, out, "refusing attachment must clean up the viewer")
	present, err := tmux.InspectWindowIdentity(id)
	require.NoError(t, err)
	require.True(t, present, "refusing attachment must not kill the shell")
	require.NoError(t, os.WriteFile(path, original, 0o600))

	next := target.record
	next.Generation = "replacement"
	require.NoError(t, j.Replace(&target.record, next))
	require.ErrorIs(t, recheckAttachTarget(cfg, target), launchjournal.ErrChanged, "the same tmux window is insufficient")

	require.NoError(t, tmux.KillWindowIdentity(id))
	_, err = resolveAttach(cfg, "tst-001")
	require.ErrorIs(t, err, launchjournal.ErrNoTerminal)
	items, err = buildAttachItems(cfg)
	require.NoError(t, err)
	assert.Empty(t, items)
	present, err = tmux.InspectWindowIdentity(replacement)
	require.NoError(t, err)
	assert.True(t, present)
	require.NoError(t, Delete(cfg, "tst-001"))
}

func TestAttachmentReportsVerificationError(t *testing.T) {
	cfg := loadAttachTestConfig(t, t.TempDir())
	writeTicket(t, cfg.TicketsDir, "tst-001.md", "---\nid: tst-001\nstatus: failed\n---\n# Ticket\n")
	j, err := ticketLaunchJournal(cfg)
	require.NoError(t, err)
	// A live PID, but an inaccessible socket: inspection can't prove absence.
	id := tmux.WindowIdentity{SocketPath: filepath.Join(t.TempDir(), "missing.sock"), ServerPID: os.Getpid(), ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
	require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: "tst-001", Generation: "1", State: launchjournal.DebugShell, Window: id}))
	for _, taskID := range []string{"tst-001", ""} {
		err := Attach(cfg, taskID, false)
		require.ErrorContains(t, err, "cannot verify terminal for ticket tst-001")
		require.ErrorIs(t, err, process.ErrTerminationUncertain)
		require.NotErrorIs(t, err, launchjournal.ErrNoTerminal)
	}
	cfg.LogsDir = ""
	require.ErrorContains(t, Attach(cfg, "tst-001", false), "cannot open launch journal for ticket tst-001")
}
