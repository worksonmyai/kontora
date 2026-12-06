package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DefaultSessionName is the default tmux session name used by the daemon.
const DefaultSessionName = "kontora"

// ChannelName returns the tmux wait-for channel name for a ticket. wait-for
// channels are global to the tmux server, so the session name scopes them:
// without it, two daemons running the same ticket ID would signal each other.
func ChannelName(sessionName, ticketID string) string {
	return sessionName + "-" + ticketID
}

// CompactChannelName returns the tmux wait-for channel a Claude PostCompact
// hook signals. It is separate from ChannelName so a compaction landing does
// not look like the end of a turn.
//
// scope names the run the channel belongs to. tmux holds a signal sent while
// nobody waits and hands it to the next waiter, so without it a compaction that
// landed after a previous run gave up on it would be read as this run's.
func CompactChannelName(sessionName, ticketID, scope string) string {
	name := ChannelName(sessionName, ticketID) + "-compact"
	if scope != "" {
		name += "-" + scope
	}
	return name
}

// WindowTarget matches literal session/window names without pane syntax.
// For names containing dots, resolve an exact WindowIdentity instead.
func WindowTarget(sessionName, ticketID string) string {
	return "=" + sessionName + ":=" + ticketID
}

// sendKeysCmd builds a send-keys invocation detached from any client. Without
// -c, tmux resolves a target client for send-keys and refuses the whole command
// with "client is read-only" when that client attached with -r. The daemon has
// no client of its own, so tmux picks whichever one happens to be attached, and
// the web terminal, `kontora attach` and the TUI all attach read-only: a viewer
// open anywhere on the server would otherwise break every send into every
// window. A -c naming no client is not an error for send-keys.
func sendKeysCmd(args ...string) *exec.Cmd {
	return exec.Command("tmux", append([]string{"send-keys", "-c", "/dev/null"}, args...)...)
}

// SendKeys sends keystrokes to a ticket's tmux window.
func SendKeys(sessionName, ticketID, keys string) error {
	if strings.Contains(ticketID, ".") {
		id, err := ResolveExactWindowIdentity(context.Background(), sessionName, ticketID)
		if err != nil {
			return err
		}
		return (identityTmux{id}).SendKeys(keys)
	}
	out, err := sendKeysCmd("-t", WindowTarget(sessionName, ticketID), keys, "Enter").CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux send-keys: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// sendKeysEnterDelay separates a literal send from its Enter. Without a gap the
// agent's TUI can read the text and the newline as one burst and take it as a
// pasted line instead of a submitted one.
const sendKeysEnterDelay = 150 * time.Millisecond

// SendKeysLiteral types text into a ticket's tmux window as text rather than as
// key names, then submits it. SendKeys is the wrong call for anything but a
// fixed keystroke: tmux reads words like "Enter" or "C-c" in its argument as
// the keys they name, so prompt text would arrive mangled.
func SendKeysLiteral(sessionName, ticketID, text string) error {
	if strings.Contains(ticketID, ".") {
		id, err := ResolveExactWindowIdentity(context.Background(), sessionName, ticketID)
		if err != nil {
			return err
		}
		return (identityTmux{id}).SendLiteral(text)
	}
	target := WindowTarget(sessionName, ticketID)
	out, err := sendKeysCmd("-t", target, "-l", "--", text).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux send-keys -l: %s: %w", strings.TrimSpace(string(out)), err)
	}
	time.Sleep(sendKeysEnterDelay)
	out, err = sendKeysCmd("-t", target, "Enter").CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux send-keys Enter: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// KillWindow destroys a ticket's tmux window.
func KillWindow(sessionName, ticketID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if strings.Contains(ticketID, ".") {
		id, err := ResolveExactWindowIdentity(ctx, sessionName, ticketID)
		if err != nil {
			return err
		}
		return KillWindowIdentity(id)
	}
	out, err := exec.CommandContext(ctx, "tmux", "kill-window", "-t", WindowTarget(sessionName, ticketID)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux kill-window: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// HasWindow preserves the bool-only API. Use InspectWindow when absence must be verified.
func HasWindow(sessionName, ticketID string) bool {
	present, err := InspectWindow(sessionName, ticketID)
	return err == nil && present
}

// InspectWindow compares exact names. Query failures do not count as absence.
func InspectWindow(sessionName, windowName string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Without -u, tmux replaces the tab separator with an underscore under the C locale.
	out, err := exec.CommandContext(ctx, "tmux", "-u", "list-windows", "-a", "-F", "#{session_name}\t#{window_name}").CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(out))
		if tmuxRejected(ctx, err) && isServerMissing(message) {
			return false, nil
		}
		return false, fmt.Errorf("inspecting tmux window: %s: %w", message, err)
	}
	if len(out) == 0 {
		return false, nil
	}
	found := false
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		if session, _, ok := strings.Cut(line, "\t"); !ok || session == "" || strings.Count(line, "\t") != 1 {
			return false, fmt.Errorf("inspecting tmux window: malformed record %q", line)
		}
		found = found || line == sessionName+"\t"+windowName
	}
	return found, nil
}

// SocketPath discovers the socket of an existing session without ever starting
// a server. The global -N flag (before display-message) disables server startup.
func SocketPath(ctx context.Context, sessionName string) (string, error) {
	if sessionName == "" {
		return "", fmt.Errorf("tmux socket: session name is empty")
	}
	// display-message can succeed for a missing target with an empty session
	// context. Check the returned name as well as using an exact session target.
	out, err := exec.CommandContext(ctx, "tmux", "-N", "display-message", "-p", "-t", "="+sessionName+":", "#{session_name}:#{socket_path}").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("tmux socket: %s: %w", strings.TrimSpace(string(out)), err)
	}
	name, path, ok := strings.Cut(strings.TrimSuffix(string(out), "\n"), ":")
	if !ok || name != sessionName {
		return "", fmt.Errorf("tmux socket: session %q not found", sessionName)
	}
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
		return "", fmt.Errorf("tmux socket: invalid absolute socket path %q", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("tmux socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("tmux socket: %q is not a socket", path)
	}
	return path, nil
}

// ListWindows returns names of all windows in the given tmux session.
func ListWindows(sessionName string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "-u", "list-windows", "-t", "="+sessionName, "-F", "#{window_name}").CombinedOutput()
	if err != nil {
		if tmuxRejected(ctx, err) && isSessionMissing(string(out), sessionName) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmux list-windows: %s: %w", strings.TrimSpace(string(out)), err)
	}

	var windows []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			windows = append(windows, line)
		}
	}
	return windows, nil
}

// PipePaneTo captures raw PTY output up to 16 MiB, then drains without writing.
func PipePaneTo(sessionName, ticketID, logPath string) error {
	if strings.Contains(ticketID, ".") {
		id, err := ResolveExactWindowIdentity(context.Background(), sessionName, ticketID)
		if err != nil {
			return err
		}
		return (identityTmux{id}).pipePane(logPath)
	}
	pipeCmd, err := paneLogCommand(logPath)
	if err != nil {
		return err
	}
	out, err := exec.Command("tmux", "pipe-pane", "-t", WindowTarget(sessionName, ticketID), pipeCmd).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux pipe-pane: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// newWindow creates a tmux window for a ticket, lazily creating the session
// if it doesn't exist yet.
func newWindow(sessionName, ticketID, dir, script string) error {
	_, _, err := createWindow(sessionName, ticketID, dir, script, nil)
	return err
}

// mayHaveCreated is false only if no command could have created the window.
func createWindow(session, window, dir, script string, printArgs []string) (out []byte, mayHaveCreated bool, err error) {
	// tmux may fall back to $HOME if its -c directory is missing.
	if dir != "" {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, false, fmt.Errorf("tmux working directory: %w", err)
		}
		if !info.IsDir() {
			return nil, false, fmt.Errorf("tmux working directory %q is not a directory", dir)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	create := func(args ...string) ([]byte, bool, error) {
		cmdArgs := append([]string{"-u"}, args...)
		cmdArgs = append(cmdArgs, printArgs...)
		cmdArgs = append(cmdArgs, "-n", window, "-c", dir, "--", script)
		cmd := exec.CommandContext(ctx, "tmux", cmdArgs...)
		if args[0] == "new-session" {
			cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8")
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("tmux %s: %s: %w", args[0], strings.TrimSpace(string(out)), errors.Join(err, ctx.Err()))
		}
		return out, cmd.Process != nil, err
	}
	newWindow := func() ([]byte, bool, error) {
		out, started, err := create("new-window", "-d", "-t", "="+session+":")
		missing := tmuxRejected(ctx, err) && isSessionMissing(string(out), session)
		return out, started && !missing, err
	}
	out, mayHaveCreated, err = newWindow()
	if mayHaveCreated || !tmuxRejected(ctx, err) {
		return out, mayHaveCreated, err
	}
	out, started, err := create("new-session", "-d", "-s", session)
	message := strings.TrimSpace(string(out))
	if tmuxRejected(ctx, err) {
		if message == "duplicate session: "+session {
			return newWindow()
		}
		if isServerMissing(message) {
			return out, false, err
		}
	}
	return out, started, err
}

func tmuxRejected(ctx context.Context, err error) bool {
	var status *exec.ExitError
	return ctx.Err() == nil && errors.As(err, &status) && status.ExitCode() == 1
}

func isSessionMissing(output, session string) bool {
	message := strings.TrimSpace(output)
	return message == "can't find session: "+session || message == "no current target" || isServerMissing(message)
}

func isServerMissing(message string) bool {
	if strings.ContainsAny(message, "\r\n") {
		return false
	}
	return message == "no sessions" || strings.HasPrefix(message, "no server running on ") ||
		(strings.HasPrefix(message, "error connecting to ") && strings.HasSuffix(message, " (No such file or directory)"))
}

// writeInteractiveWrapper creates a temporary executable script that gates
// on a file (when gateFile is non-empty) then exec's cmd, replacing the
// shell process. Used for interactive agents (e.g. Claude) where completion
// is signaled via hooks rather than exit code capture.
func writeInteractiveWrapper(cmd []string, gateFile string, env map[string]string, pathDirs []string) (string, error) {
	f, err := os.CreateTemp("", "kontora-wrapper-*.sh")
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("unset CLAUDECODE\n")
	writeEnvExports(&b, env)
	// Claude can signal idle while background work is still running.
	b.WriteString("export CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1\n")
	writePathAppend(&b, pathDirs)
	writeLaunchWait(&b, gateFile)
	b.WriteString("exec ")
	for _, arg := range cmd {
		b.WriteString(shellQuote(arg))
		b.WriteByte(' ')
	}
	b.WriteByte('\n')

	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// writeStandardWrapper creates a temporary executable script that runs cmd,
// writes $? to exitFile, and self-deletes. Used for non-interactive agents
// where completion is detected by polling the exit file.
func writeStandardWrapper(cmd []string, exitFile, gateFile string, env map[string]string, pathDirs []string, requireTermination bool) (string, error) {
	f, err := os.CreateTemp("", "kontora-wrapper-*.sh")
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("unset CLAUDECODE\n")
	writeEnvExports(&b, env)
	writePathAppend(&b, pathDirs)
	writeLaunchWait(&b, gateFile)
	for _, arg := range cmd {
		b.WriteString(shellQuote(arg))
		b.WriteByte(' ')
	}
	b.WriteByte('\n')
	b.WriteString("_EC=$?\n")
	fmt.Fprintf(&b, "echo $_EC > %s\n", shellQuote(exitFile))
	fmt.Fprintf(&b, "rm -f %s\n", shellQuote(f.Name()))
	if !requireTermination {
		b.WriteString("if [ $_EC -ne 0 ]; then exec \"${SHELL:-/bin/sh}\"; fi\n")
	}

	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func writeLaunchWait(b *strings.Builder, readyFile string) {
	if readyFile == "" {
		return
	}
	// If the daemon stops before releasing the wrapper, never start the payload.
	b.WriteString("_WAIT=0\n")
	fmt.Fprintf(b, "while [ ! -f %s ]; do\n", shellQuote(readyFile))
	b.WriteString("  if [ \"$_WAIT\" -ge 600 ]; then rm -f -- \"$0\"; exit 125; fi\n")
	b.WriteString("  _WAIT=$((_WAIT + 1))\n  sleep 0.05\ndone\n")
	fmt.Fprintf(b, "rm -f -- %s\n", shellQuote(readyFile))
}

var validEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// writeEnvExports writes "export KEY=VALUE" lines to the builder, sorted for
// deterministic script output. Keys that don't match [A-Za-z_][A-Za-z0-9_]*
// are skipped to prevent shell injection.
func writeEnvExports(b *strings.Builder, env map[string]string) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !validEnvKey.MatchString(k) {
			continue
		}
		fmt.Fprintf(b, "export %s=%s\n", k, shellQuote(env[k]))
	}
}

// writePathAppend appends dirs to $PATH. The expansion is left to the script so
// the shell tmux started the wrapper with keeps whatever PATH its own config
// built; these directories only cover what that PATH is missing.
func writePathAppend(b *strings.Builder, dirs []string) {
	if len(dirs) == 0 {
		return
	}
	b.WriteString(`export PATH="$PATH"`)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		b.WriteString(":" + shellQuote(dir))
	}
	b.WriteByte('\n')
}

// shellQuote wraps s in single quotes, escaping embedded single quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
