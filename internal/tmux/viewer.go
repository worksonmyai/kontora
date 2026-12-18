package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Viewer links one physical window in an independent session. Close leaves
// the session in place if it holds the last link to the window.
type Viewer struct {
	identity WindowIdentity
	session  string
	index    string
}

func (v *Viewer) SessionID() string { return v.session }

func (v *Viewer) WindowTarget() string { return v.session + ":" + v.index }

// The guard and action share a command queue, so reconnects cannot reuse IDs.
func (v *Viewer) guardedArgs(target string, args ...string) []string {
	return guardedViewerArgs(target, v.guard(target), args)
}

func (v *Viewer) guard(target string) string {
	id := v.identity
	guard := id.serverGuard()
	if target != "" {
		guard = fmt.Sprintf("#{&&:%s,#{==:#{window_id},%s}}", guard, id.WindowID)
		if target == v.WindowTarget() {
			guard = fmt.Sprintf("#{&&:%s,#{&&:#{==:#{session_id},%s},#{==:#{session_windows},1}}}", guard, v.session)
		}
	}
	return guard
}

// Each command is a fixed argument list. Every argument is quoted, so only
// the separators inserted here can split commands.
func guardedViewerArgs(target, guard string, commands ...[]string) []string {
	command := []string{"if-shell"}
	if target != "" {
		command = append(command, "-t", target)
	}
	list := make([]string, len(commands))
	for i, args := range commands {
		quoted := make([]string, len(args))
		for j, arg := range args {
			quoted[j] = shellQuote(arg)
		}
		list[i] = strings.Join(quoted, " ")
	}
	// A print-only refusal exits zero. Query an impossible numeric session
	// after printing so the tmux client reports failure, including on 3.4.
	const refused = `display-message -p kontora-viewer-identity-changed ; list-windows -t '$-1'`
	return append(command, "-F", guard, strings.Join(list, " ; "), refused)
}

func (v *Viewer) command(ctx context.Context, target string, args ...string) *exec.Cmd {
	return v.guardedCommand(ctx, target, v.guard(target), args)
}

func (v *Viewer) guardedCommand(ctx context.Context, target, guard string, commands ...[]string) *exec.Cmd {
	cmd := v.identity.command(ctx, guardedViewerArgs(target, guard, commands...)...)
	cmd.Env = append(os.Environ(), "TMUX=", "LANG=en_US.UTF-8")
	return cmd
}

func (v *Viewer) run(ctx context.Context, target string, args ...string) (string, error) {
	return v.runGuarded(ctx, target, v.guard(target), args)
}

// runGuarded stops at the first failed command. A failure exits non-zero.
func (v *Viewer) runGuarded(ctx context.Context, target, guard string, commands ...[]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := v.guardedCommand(ctx, target, guard, commands...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("tmux viewer %s: %s: %w", commands[0][0], strings.TrimSpace(string(out)), err)
	}
	return strings.TrimSuffix(string(out), "\n"), err
}

func (v *Viewer) Close() {
	// Never clean up by name when creation did not report a numeric ID.
	if v.session == "" {
		return
	}
	// Look for the target in this session and in other sessions. tmux 3.4
	// counts duplicate links in one session as multiple linked sessions.
	// Keep the guard and kill in the same queue so links cannot change between them.
	isWindow := fmt.Sprintf("#{==:#{window_id},%s}", v.identity.WindowID)
	hasWindow := fmt.Sprintf("#{m:*1*,#{W:%s,%s}}", isWindow, isWindow)
	hasOtherLink := fmt.Sprintf("#{m:*1*,#{S:#{&&:#{!=:#{session_id},%s},%s}}}", v.session, hasWindow)
	guard := fmt.Sprintf("#{&&:%s,#{&&:#{==:#{session_id},%s},#{||:#{==:%s,0},%s}}}",
		v.identity.serverGuard(), v.session, hasWindow, hasOtherLink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = v.identity.command(ctx, guardedViewerArgs(v.session+":", guard, []string{"kill-session", "-t", v.session})...).Run()
}

func OpenViewer(ctx context.Context, id WindowIdentity, name string, cols, rows uint16) (_ *Viewer, err error) {
	if !validViewer(name) {
		return nil, fmt.Errorf("invalid tmux viewer name")
	}
	present, err := InspectWindowIdentity(id)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, fmt.Errorf("terminal window is gone")
	}
	v := &Viewer{identity: id}
	defer func() {
		if err != nil {
			v.Close()
		}
	}()
	out, err := v.run(ctx, id.WindowID, "new-session", "-d", "-P", "-F", "#{session_id}\t#{window_index}",
		"-s", name, "-x", strconv.Itoa(int(cols)), "-y", strconv.Itoa(int(rows)), "--", "/bin/sleep", "300")
	line, _, _ := strings.Cut(out, "\n")
	session, index, _ := strings.Cut(line, "\t")
	if numericID(session, "$") {
		v.session = session
	}
	if err != nil {
		return nil, err
	}
	if v.session == "" {
		return nil, fmt.Errorf("invalid viewer session ID")
	}
	n, err := strconv.ParseUint(index, 10, 32)
	if err != nil || n >= (1<<31) || index != strconv.FormatUint(n, 10) || out != line {
		return nil, fmt.Errorf("invalid viewer window index")
	}
	v.index = index
	if out, err = v.run(ctx, "", "set-option", "-t", v.session+":", "detach-on-destroy", "on"); err != nil || out != "" {
		return nil, fmt.Errorf("cannot configure terminal viewer: %s: %v", out, err)
	}
	if out, err = v.run(ctx, id.WindowID, "link-window", "-k", "-s", id.WindowID, "-t", v.WindowTarget()); err != nil || out != "" {
		return nil, fmt.Errorf("cannot link terminal window: %s: %v", out, err)
	}
	linked, err := v.run(ctx, v.WindowTarget(), "list-windows", "-t", v.session, "-F", "#{window_id}")
	if err != nil || linked != id.WindowID {
		return nil, fmt.Errorf("viewer must contain only the requested window: %q: %v", linked, err)
	}
	return v, nil
}

func (v *Viewer) AttachCommand(ctx context.Context, readWrite, ignoreSize bool) *exec.Cmd {
	args := []string{"attach-session", "-t", v.WindowTarget()}
	if !readWrite && ignoreSize {
		args = append(args, "-r")
	} else if !readWrite {
		args = append(args, "-f", "read-only")
	}
	return v.command(ctx, v.WindowTarget(), args...)
}

func (v *Viewer) Refresh(ctx context.Context, tty string) {
	_, _ = v.run(ctx, v.WindowTarget(), "refresh-client", "-t", tty)
}
