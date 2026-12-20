package tmux

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/process"
)

const (
	pollInterval = 100 * time.Millisecond
	// MinInteractiveDuration is how long an interactive agent must stay alive
	// before its exit counts as a real one. A faster exit is reported as an
	// error, because the agent crashed on startup instead of doing any work.
	MinInteractiveDuration = 2 * time.Second
)

// RunParams contains parameters for running a command inside a tmux window.
type RunParams struct {
	Binary   string
	Args     []string
	Dir      string
	Timeout  time.Duration
	TicketID string
	// AttemptID scopes the window name to one execution.
	// Empty preserves the ticket's existing window name.
	AttemptID       string
	SessionName     string // tmux session name; defaults to DefaultSessionName if empty
	LogFile         string
	WaitForLog      bool
	FailurePatterns []string
	logScan         *paneLogScan
	// RequireTermination rejects completion unless the tmux window is confirmed
	// gone. It also disables the noninteractive failure debug shell. Window
	// absence does not prove that detached descendants stopped.
	RequireTermination bool
	// StableWindowIdentity gates launch until identity has been captured.
	// Interactive runs, pane logging or scanning, either launch callback,
	// and an expected identity always enable it.
	StableWindowIdentity bool
	OnWindowCreated      func(WindowIdentity) error
	ExpectedIdentity     *WindowIdentity
	// BeforeRelease runs after log setup, while the wrapper still waits. An
	// error aborts launch and the runner attempts to stop the exact window.
	BeforeRelease func() error
	// WithLaunchRelease can authorize and perform the release under one lock.
	WithLaunchRelease  func(release func() error) error
	ObservePayloadExit bool              // capture the payload status in interactive mode rather than infer it from window closure
	Interactive        bool              // use tmux wait-for + /exit flow for hook-based completion
	SessionID          string            // Claude session ID; daemon uses this for session JSONL materialization
	Env                map[string]string // environment variables to export in the wrapper script
	// PathDirs are appended to $PATH in the wrapper script. tmux starts the
	// wrapper through default-shell, so the script runs after that shell built
	// its own PATH: these are added to it, never substituted for it.
	PathDirs    []string
	OnReady     func()        // called after the tmux window is created
	MinDuration time.Duration // interactive only: treat exits faster than this as crashes; 0 = use default (2s), -1 = disable
	// OnIdle is asked what to do each time an interactive agent signals it is
	// idle. Nil finishes the run on the first signal. It is called with the
	// run's context, and must return once that context is cancelled: the loop
	// is inside the call and cannot act on a shutdown until it does.
	OnIdle func(context.Context, IdleEvent) IdleDecision
	// TerminalReported suppresses checkpoint decisions and continuations once
	// a terminal result exists. It is checked only at idle/continuation
	// boundaries, not polled to kill a running agent. Nil preserves behavior.
	TerminalReported func() bool
	// CompactTimeout bounds the wait for a compaction OnIdle asked for.
	// 0 = DefaultCompactTimeout.
	CompactTimeout time.Duration
	// InspectRetryWindow is how long window queries may fail in a row before
	// the run reports its termination as unconfirmed. 0 = defaultInspectRetryWindow.
	InspectRetryWindow time.Duration
	// IdleChannel and CompactChannel are the per-launch tmux wait-for channels
	// supplied to the agent hooks. Interactive runs require IdleChannel; an
	// empty CompactChannel means there is no PostCompact hook.
	IdleChannel    string
	CompactChannel string
}

// WindowName returns the name used at creation. Hook channels are
// independent of this name.
func (p RunParams) WindowName() string {
	if p.AttemptID == "" {
		return p.TicketID
	}
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
				return r
			}
			return '_'
		}, s)
	}
	// The digest separates identities whose normalized names are the same.
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(p.TicketID), p.TicketID, p.AttemptID)))
	return normalize(p.TicketID) + "--" + normalize(p.AttemptID) + fmt.Sprintf("-%x", digest[:6])
}

func (p RunParams) stableIdentity() bool {
	return p.Interactive || p.StableWindowIdentity || p.OnWindowCreated != nil || p.ExpectedIdentity != nil ||
		p.BeforeRelease != nil || p.WithLaunchRelease != nil || p.LogFile != "" || p.logScan != nil
}

func createRunWindow(p RunParams, script string) (idleTmux, error) {
	if !p.stableIdentity() {
		tm := windowTmux{session: p.session(), ticketID: p.WindowName()}
		return tm, newWindow(p.session(), p.WindowName(), p.Dir, script)
	}
	id, err := newWindowIdentity(p.session(), p.WindowName(), p.Dir, script)
	if err != nil {
		return nil, err
	}
	tm := identityTmux{id: id}
	if p.ExpectedIdentity != nil && *p.ExpectedIdentity != id {
		return tm, fmt.Errorf("created tmux window does not match expected identity")
	}
	if p.OnWindowCreated != nil {
		if err := p.OnWindowCreated(id); err != nil {
			return tm, fmt.Errorf("persisting tmux window identity: %w", err)
		}
	}
	return tm, nil
}

func pipeRunPane(tm idleTmux, p RunParams) error {
	if identity, ok := tm.(identityTmux); ok {
		if p.logScan != nil {
			p.logScan.window = &identity
			return identity.pipePane(p.LogFile, p.logScan.path)
		}
		return identity.pipePane(p.LogFile)
	}
	return PipePaneTo(p.session(), p.WindowName(), p.LogFile)
}

func launchRunWindow(ctx context.Context, p RunParams, script, gate string) (idleTmux, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tm, err := createRunWindow(p, script)
	if err != nil || gate == "" {
		return tm, err
	}
	if err := ctx.Err(); err != nil {
		return tm, err
	}
	if p.LogFile != "" || p.logScan != nil {
		if err := pipeRunPane(tm, p); err != nil {
			return tm, fmt.Errorf("setting up pane logging: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return tm, err
	}
	if p.BeforeRelease != nil {
		if err := p.BeforeRelease(); err != nil {
			return tm, fmt.Errorf("authorizing tmux launch: %w", err)
		}
	}
	release := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Creating the empty file is the release. A later write error would
		// be too late to report that the payload did not start.
		f, err := os.OpenFile(gate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("creating gate signal: %w", err)
		}
		_ = f.Close()
		return nil
	}
	if p.WithLaunchRelease != nil {
		return tm, p.WithLaunchRelease(release)
	}
	return tm, release()
}

func failedRunLaunch(tm idleTmux, startedAt time.Time, err error) (process.Result, error) {
	if tm == nil && !errors.Is(err, process.ErrTerminationUncertain) {
		return notStartedResult(), err
	}
	if _, exact := tm.(identityTmux); !exact {
		// A create with no captured identity cannot safely be cleaned up.
		return process.Result{ExitCode: -1}, err
	}
	result := process.Result{ExitCode: -1, StartedAt: startedAt}
	stopErr := stopWindow(tm)
	result.ExitedAt = time.Now()
	if !errors.Is(stopErr, process.ErrTerminationUncertain) {
		result.Termination = process.TerminationWindowGone
		if errors.Is(err, process.ErrTerminationUncertain) {
			// Setup may have lost a command reply, but the payload was still
			// gated and the exact window is now verified gone.
			err = errors.New(err.Error())
		}
	}
	return result, errors.Join(err, stopErr)
}

func (p RunParams) terminalReported() bool {
	return p.TerminalReported != nil && p.TerminalReported()
}

func (p RunParams) compactTimeout() time.Duration {
	if p.CompactTimeout > 0 {
		return p.CompactTimeout
	}
	return DefaultCompactTimeout
}

func (p RunParams) inspectRetryWindow() time.Duration {
	if p.InspectRetryWindow > 0 {
		return p.InspectRetryWindow
	}
	return defaultInspectRetryWindow
}

func notStartedResult() process.Result {
	return process.Result{ExitCode: -1, ExitedAt: time.Now(), Termination: process.TerminationNotStarted}
}

func (p RunParams) session() string {
	if p.SessionName != "" {
		return p.SessionName
	}
	return DefaultSessionName
}

// Run executes a command inside a tmux window and waits for it to complete.
// Standard mode polls an exit file. Interactive mode waits for a hook signal.
// On the finish decision, the runner requests /exit and requires verified
// window closure. Timeout or cancellation attempts a verified stop. A forced
// stop after /exit is a runner failure even if the window closes.
func Run(ctx context.Context, p RunParams) (process.Result, error) {
	if err := ctx.Err(); err != nil {
		return notStartedResult(), err
	}
	if p.Interactive {
		if p.IdleChannel == "" {
			return notStartedResult(), errors.New("interactive run requires a launch idle channel")
		}
		p.RequireTermination = true
		// The hook must inherit TMUX from its own pane, not a configured
		// override that could route its signal to a different server.
		if _, overridden := p.Env["TMUX"]; overridden {
			p.Env = maps.Clone(p.Env)
			delete(p.Env, "TMUX")
		}
	}
	if p.WaitForLog || len(p.FailurePatterns) > 0 {
		scan, err := newPaneLogScan(p.FailurePatterns)
		if err != nil {
			return notStartedResult(), fmt.Errorf("preparing PTY failure scan: %w", err)
		}
		p.logScan = scan
		defer scan.close()
	}
	// Keep wrappers (which can carry live credentials), the release signal,
	// and the exit file together under a private directory even with a shared TMPDIR.
	launchDir, err := os.MkdirTemp("", "kontora-launch-*")
	if err != nil {
		return notStartedResult(), fmt.Errorf("preparing private tmux launch directory: %w", err)
	}
	defer os.RemoveAll(launchDir)
	var gate string
	if p.stableIdentity() {
		gate = filepath.Join(launchDir, "release")
	}
	var result process.Result
	if p.Interactive {
		result, err = runInteractive(ctx, p, launchDir, gate)
	} else {
		result, err = runStandard(ctx, p, launchDir, gate)
	}
	if p.WaitForLog && err == nil {
		// The pane can disappear before its separate sink finishes writing the capture.
		result.FailurePattern, result.LogCaptureError = p.logScan.wait(ctx)
	} else if p.logScan != nil && result.ExitCode == 0 && err == nil {
		if p.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, result.StartedAt.Add(p.Timeout))
			defer cancel()
		}
		// Successful exits need EOF coverage. Disabling pipe-pane here could drop queued terminal output.
		result.FailurePattern, err = p.logScan.wait(ctx)
	}
	return result, err
}

// runInteractive executes an interactive agent (e.g. Claude) that signals it is
// idle over a tmux wait-for channel. Once the window is up, idleLoop decides
// what each signal means: without an OnIdle callback the first one ends the run
// with /exit.
func runInteractive(ctx context.Context, p RunParams, launchDir, gate string) (process.Result, error) {
	var exitPath string
	if p.ObservePayloadExit {
		exitPath = filepath.Join(launchDir, "exit")
	}
	cmd := append([]string{p.Binary}, p.Args...)
	scriptPath, err := writeInteractiveWrapper(launchDir, cmd, exitPath, gate, p.Env, p.PathDirs)
	if err != nil {
		return notStartedResult(), fmt.Errorf("writing wrapper: %w", err)
	}
	defer os.Remove(scriptPath)

	startedAt := time.Now()
	tm, err := launchRunWindow(ctx, p, shellQuote(scriptPath), gate)
	if err != nil {
		return failedRunLaunch(tm, startedAt, err)
	}

	if p.OnReady != nil {
		p.OnReady()
	}
	if p.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}

	code, err := idleLoop(ctx, tm, p, startedAt)
	result, err := windowResult(tm, code, startedAt, err, p.RequireTermination)
	if err == nil && exitPath != "" {
		if code, ok := readExitFile(exitPath); ok {
			result.ExitCode, result.NormalExit = code, shellConfirmsNormalExit(code)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		result.Interruption = context.DeadlineExceeded
	} else if errors.Is(err, context.Canceled) {
		result.Interruption = context.Canceled
	}
	if err != nil && result.ExitCode == 0 {
		result.ExitCode = -1
	}
	return result, err
}

// runStandard executes a non-interactive command in tmux, polling an exit
// file for the process exit code.
func runStandard(ctx context.Context, p RunParams, launchDir, gate string) (process.Result, error) {
	exitPath := filepath.Join(launchDir, "exit")
	cmd := append([]string{p.Binary}, p.Args...)
	scriptPath, err := writeStandardWrapper(launchDir, cmd, exitPath, gate, p.Env, p.PathDirs, p.RequireTermination)
	if err != nil {
		return notStartedResult(), fmt.Errorf("writing wrapper: %w", err)
	}
	defer os.Remove(scriptPath)

	startedAt := time.Now()
	tm, err := launchRunWindow(ctx, p, shellQuote(scriptPath), gate)
	if err != nil {
		return failedRunLaunch(tm, startedAt, err)
	}

	if p.OnReady != nil {
		p.OnReady()
	}
	if p.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}

	code, err := waitStandardExit(ctx, tm, p, exitPath)
	if ctx.Err() != nil {
		return windowResult(tm, -1, startedAt, errors.Join(ctx.Err(), stopWindow(tm)), p.RequireTermination)
	}
	if err != nil {
		return windowResult(tm, -1, startedAt, err, p.RequireTermination)
	}
	if p.RequireTermination {
		// The wrapper writes its exit file before it exits. Seeing that file
		// alone is not termination evidence, even for a successful command.
		if waitErr := tm.WaitWindowExit(context.Background(), 5*time.Second); waitErr != nil {
			err = errors.Join(process.ErrTerminationUncertain, waitErr)
		}
		if ctx.Err() != nil {
			return windowResult(tm, -1, startedAt, errors.Join(ctx.Err(), err, stopWindow(tm)), p.RequireTermination)
		}
	}
	result, err := windowResult(tm, code, startedAt, err, p.RequireTermination)
	result.NormalExit = shellConfirmsNormalExit(code)
	return result, err
}

func waitStandardExit(ctx context.Context, tm idleTmux, p RunParams, exitPath string) (int, error) {
	var windowGone <-chan error
	if w, ok := tm.(identityTmux); ok {
		gone, stop := watchWindow(w.id, p.inspectRetryWindow())
		defer stop()
		windowGone = gone
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	failures := inspectFailures{window: p.inspectRetryWindow()}
	for {
		select {
		case <-ticker.C:
			if code, done := readExitFile(exitPath); done {
				return code, nil
			}
			if windowGone != nil {
				continue
			}
			present, err := tm.InspectWindow()
			if failures.tolerate(err) || (err == nil && present) {
				continue
			}
			if err != nil {
				return -1, err
			}
		case err := <-windowGone:
			if code, done := readExitFile(exitPath); done {
				return code, nil
			}
			if err != nil {
				return -1, err
			}
		case <-ctx.Done():
			return -1, ctx.Err()
		}
		for range 5 {
			select {
			case <-ctx.Done():
				return -1, ctx.Err()
			case <-time.After(pollInterval):
				if code, ok := readExitFile(exitPath); ok {
					return code, nil
				}
			}
		}
		return -1, fmt.Errorf("tmux window for ticket %q vanished without writing exit code", p.TicketID)
	}
}

var errWindowExitTimeout = errors.New("tmux window exit wait timed out")

// defaultInspectRetryWindow lets a loaded tmux server miss the 5 s limit of
// some window queries. A failed query is not absence evidence, so giving up
// holds the run's reservation until someone recovers it by hand.
const defaultInspectRetryWindow = 2 * time.Minute

// inspectFailures tracks how long window queries have failed in a row.
type inspectFailures struct {
	window time.Duration
	since  time.Time
}

// tolerate reports whether the caller may retry after err. A nil err resets
// the run of failures.
func (f *inspectFailures) tolerate(err error) bool {
	if err == nil {
		f.since = time.Time{}
		return false
	}
	now := time.Now()
	if f.since.IsZero() {
		f.since = now
	}
	return now.Sub(f.since) < f.window
}

// waitForWindowExit only succeeds after an exact query confirms absence.
func waitForWindowExit(ctx context.Context, inspect func() (bool, error), timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		present, err := inspect()
		if err != nil || !present {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%w: window still exists after %s", errWindowExitTimeout, timeout)
		case <-ticker.C:
		}
	}
}

func stopWindow(tm idleTmux) error {
	killErr := tm.KillWindow()
	waitErr := tm.WaitWindowExit(context.Background(), 5*time.Second)
	if waitErr != nil {
		return errors.Join(killErr, process.ErrTerminationUncertain, waitErr)
	}
	if errors.Is(killErr, process.ErrTerminationUncertain) {
		// The kill command could not determine its effect, but the subsequent
		// inspection confirmed that the window is gone.
		return errors.New(killErr.Error())
	}
	return killErr
}

func windowResult(tm idleTmux, code int, startedAt time.Time, err error, requireTermination bool) (process.Result, error) {
	result := process.Result{ExitCode: code, StartedAt: startedAt, ExitedAt: time.Now()}
	present, inspectErr := tm.InspectWindow()
	if inspectErr != nil {
		err = errors.Join(err, process.ErrTerminationUncertain, inspectErr)
	} else if !present {
		result.Termination = process.TerminationWindowGone
	} else if requireTermination {
		err = errors.Join(err, process.ErrTerminationUncertain)
	}
	return result, err
}

// The shell reserves 126 and 127 for launch failures. It can encode a
// signal as a higher status, so those statuses cannot prove a normal exit.
func shellConfirmsNormalExit(code int) bool {
	return code >= 0 && code < 126
}

func readExitFile(path string) (code int, done bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return 0, false
	}
	code, err = strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return code, true
}
