package tmux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/process"
)

// IdleAction is what the daemon wants done when an interactive agent goes idle.
type IdleAction int

const (
	// IdleFinish ends the run: the runner sends /exit and waits for the window
	// to close. It is what every run does without an OnIdle callback.
	IdleFinish IdleAction = iota
	// IdlePrompt types the decision's Continuation and waits for the agent to
	// go idle again.
	IdlePrompt
	// IdleCompact types /compact with the decision's CompactInstructions, waits
	// for the compaction to land, then types the Continuation.
	IdleCompact
)

// IdleEvent is what the runner knows when it asks for a decision.
type IdleEvent struct {
	// CompactErr is set when the compaction the previous decision asked for did
	// not land. The run is unharmed: the agent still holds its full context, so
	// the decision maker records the failure and carries on.
	CompactErr error
}

// IdleDecision is the answer OnIdle gives.
type IdleDecision struct {
	Action IdleAction
	// CompactInstructions is appended to /compact, telling the agent what the
	// summary must preserve. Only read for IdleCompact.
	CompactInstructions string
	// Continuation is the prompt typed after a compaction, or on its own for
	// IdlePrompt. Read for both.
	Continuation string
}

// DefaultCompactTimeout bounds how long the runner waits for a compaction it
// asked for. Compaction summarises the whole conversation, so it is slow; past
// this the run continues uncompacted rather than stalling.
const DefaultCompactTimeout = 5 * time.Minute

// compactDrainTimeout is how long a compact wait must stay blocked before it
// counts as holding no latched signal. tmux answers a latched channel
// at once, so this only has to cover the round trip to the server.
const compactDrainTimeout = 250 * time.Millisecond

// idleTmux is the tmux surface the idle loop drives. Tests substitute a stub
// for it so the loop's decisions can be exercised without a tmux server.
type idleTmux interface {
	SendKeys(keys string) error
	SendLiteral(text string) error
	InspectWindow() (bool, error)
	KillWindow() error
	WaitFor(ctx context.Context, channel string) error
	WaitWindowExit(ctx context.Context, timeout time.Duration) error
}

// windowTmux drives a real ticket window.
type windowTmux struct {
	session  string
	ticketID string
}

func (w windowTmux) SendKeys(keys string) error { return SendKeys(w.session, w.ticketID, keys) }
func (w windowTmux) SendLiteral(text string) error {
	return SendKeysLiteral(w.session, w.ticketID, text)
}
func (w windowTmux) InspectWindow() (bool, error) { return InspectWindow(w.session, w.ticketID) }
func (w windowTmux) KillWindow() error            { return KillWindow(w.session, w.ticketID) }

func (w windowTmux) WaitFor(context.Context, string) error {
	return errors.New("interactive wait requires a recorded tmux server")
}

func (w windowTmux) WaitWindowExit(ctx context.Context, timeout time.Duration) error {
	return waitForWindowExit(ctx, w.InspectWindow, timeout)
}

func (w identityTmux) WaitFor(ctx context.Context, channel string) error {
	// Address the launch's socket and check its server ID inside tmux before
	// arming the wait. The socket alone can point at a replacement server.
	guard := fmt.Sprintf("#{&&:#{==:#{pid},%d},#{==:#{start_time},%d}}", w.id.ServerPID, w.id.ServerStartedAt)
	out, err := w.id.command(ctx, "if-shell", "-F", guard, "wait-for "+shellQuote(channel), "display-message -p kontora-server-identity-changed").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	if len(out) != 0 {
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// idleLoop is the wake/decide/act cycle of an interactive run. It blocks until
// the agent signals it is idle, asks p.OnIdle what to do, and either types what
// the decision asks for and waits again, or sends /exit and returns.
func idleLoop(ctx context.Context, tm idleTmux, p RunParams, startedAt time.Time) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	// Cancelling the wait-for client is enough; signalling here would leave a
	// synthetic idle latched on the server if the client had already exited.
	defer cancel()

	windowGone, stopWatching := watchIdleWindow(ctx, tm, p.inspectRetryWindow())
	defer stopWatching()

	hookFired := make(chan error, 1)
	arm := func() {
		go func() { hookFired <- tm.WaitFor(ctx, p.IdleChannel) }()
	}
	arm()

	// Carried into the next decision so the daemon learns that the compaction it
	// asked for never landed.
	var compactErr error
	first := true

	for {
		select {
		case err := <-hookFired:
			if ctx.Err() != nil {
				return -1, errors.Join(ctx.Err(), stopWindow(tm))
			}
			if err != nil {
				return -1, interactiveStop(tm, fmt.Errorf("tmux wait-for: %w", err))
			}

			// The window is gone while the run is still ours to end: the agent
			// was killed or crashed after signalling. Reporting that as a
			// success would advance the pipeline over work that stopped
			// halfway, and a signal left latched by an earlier turn makes it
			// race the windowGone poller below for who reports it.
			present, err := inspectWithRetry(ctx, tm, p.inspectRetryWindow())
			if ctx.Err() != nil {
				return -1, errors.Join(ctx.Err(), stopWindow(tm))
			}
			if err != nil {
				return -1, errors.Join(process.ErrTerminationUncertain, err)
			}
			if !present {
				return 1, unexpectedWindowExit(p, startedAt, first)
			}

			// Later signals are turns ending, however fast they came.
			if first {
				first = false
				if err := checkMinDuration(p, startedAt); err != nil {
					return 1, interactiveStop(tm, err)
				}
			}

			decision := IdleDecision{Action: IdleFinish}
			if !p.terminalReported() && p.OnIdle != nil {
				decision = p.OnIdle(ctx, IdleEvent{CompactErr: compactErr})
			}
			compactErr = nil
			if ctx.Err() != nil {
				return -1, errors.Join(ctx.Err(), stopWindow(tm))
			}
			if p.terminalReported() {
				decision.Action = IdleFinish
			}
			if decision.Action == IdleCompact {
				compactErr = compact(ctx, tm, p.CompactChannel, decision.CompactInstructions, p.compactTimeout())
			}
			if ctx.Err() != nil {
				return -1, errors.Join(ctx.Err(), stopWindow(tm))
			}
			// A terminal result may have arrived while the decision or compaction
			// was in flight. Recheck at the continuation boundary, then use the
			// normal /exit flow rather than killing the reporting agent.
			if p.terminalReported() {
				decision.Action = IdleFinish
			}
			if decision.Action == IdleFinish {
				stopWatching()
				return finishIdle(ctx, tm)
			}

			if err := tm.SendLiteral(decision.Continuation); err != nil {
				return -1, errors.Join(ctx.Err(), interactiveStop(tm, fmt.Errorf("sending continuation prompt: %w", err)))
			}
			arm()

		case inspectErr := <-windowGone:
			if ctx.Err() != nil {
				return -1, errors.Join(ctx.Err(), stopWindow(tm))
			}
			if inspectErr != nil {
				return -1, errors.Join(process.ErrTerminationUncertain, inspectErr)
			}
			return 1, unexpectedWindowExit(p, startedAt, first)

		case <-ctx.Done():
			stopWatching()
			return -1, interactiveStop(tm, ctx.Err())
		}
	}
}

func watchIdleWindow(ctx context.Context, tm idleTmux, retryWindow time.Duration) (<-chan error, func()) {
	if w, ok := tm.(identityTmux); ok {
		return watchWindow(w.id, retryWindow)
	}
	ctx, cancel := context.WithCancel(ctx)
	gone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		failures := inspectFailures{window: retryWindow}
		for {
			select {
			case <-ticker.C:
				present, err := tm.InspectWindow()
				if !failures.tolerate(err) && (err != nil || !present) {
					gone <- err
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return gone, cancel
}

func inspectWithRetry(ctx context.Context, tm idleTmux, window time.Duration) (bool, error) {
	failures := inspectFailures{window: window}
	for {
		present, err := tm.InspectWindow()
		if !failures.tolerate(err) {
			return present, err
		}
		select {
		case <-ctx.Done():
			return present, err
		case <-time.After(pollInterval):
		}
	}
}

func finishIdle(ctx context.Context, tm idleTmux) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, interactiveStop(tm, err)
	}
	if err := tm.SendKeys("/exit"); err != nil {
		return -1, errors.Join(ctx.Err(), interactiveStop(tm, fmt.Errorf("sending /exit after hook: %w", err)))
	}
	waitErr := tm.WaitWindowExit(ctx, 5*time.Second)
	if err := ctx.Err(); err != nil {
		return -1, interactiveStop(tm, err)
	}
	if waitErr != nil {
		// A forced stop is still a failure, even when it verifies absence.
		return -1, interactiveStop(tm, fmt.Errorf("waiting for tmux window to close after /exit: %w", waitErr))
	}
	return 0, nil
}

func interactiveStop(tm idleTmux, cause error) error {
	stopErr := stopWindow(tm)
	if !errors.Is(stopErr, process.ErrTerminationUncertain) && errors.Is(cause, process.ErrTerminationUncertain) {
		// A prior command or query may have failed, but the verified stop now
		// supplies termination evidence. Keep the error, not the uncertainty.
		cause = errors.New(cause.Error())
	}
	return errors.Join(cause, stopErr)
}

func unexpectedWindowExit(p RunParams, startedAt time.Time, first bool) error {
	if first {
		return checkMinDuration(p, startedAt)
	}
	return nil
}

// compact types /compact and waits for the agent's PostCompact hook to signal.
// A compaction that errors or never lands is reported, not fatal: the caller
// continues the run on the uncompacted conversation.
func compact(ctx context.Context, tm idleTmux, channel, instructions string, timeout time.Duration) error {
	if channel == "" {
		return errors.New("no PostCompact hook channel for this launch")
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	landed, err := armCompactWait(waitCtx, tm, channel)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("waiting for compaction: %w", err)
	}

	text := "/compact"
	if instructions != "" {
		text += " " + instructions
	}
	if err := tm.SendLiteral(text); err != nil {
		return fmt.Errorf("sending /compact: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-landed:
		if err != nil {
			return fmt.Errorf("waiting for compaction: %w", err)
		}
		return nil
	case <-timer.C:
		return fmt.Errorf("compaction did not finish within %s", timeout)
	case <-ctx.Done():
		return fmt.Errorf("waiting for compaction: %w", ctx.Err())
	}
}

// checkMinDuration reports an agent that signaled before it could have done any
// work. A MinDuration of -1 disables the check.
func checkMinDuration(p RunParams, startedAt time.Time) error {
	minDur := p.MinDuration
	if minDur == 0 {
		minDur = MinInteractiveDuration
	}
	if minDur <= 0 {
		return nil
	}
	if dur := time.Since(startedAt); dur < minDur {
		return fmt.Errorf("interactive agent exited too quickly (%s < %s)", dur.Truncate(time.Millisecond), minDur)
	}
	return nil
}

// armCompactWait starts the wait for this compaction's PostCompact signal and
// clears any signal still latched on the channel. tmux holds a wait-for -S sent
// while nobody waits and hands it to the next waiter, so a compaction that
// landed after its wait timed out, an auto-compaction, or a hand-typed /compact
// would otherwise read as this one landing. Anything latched now is older than
// the /compact about to be typed, so a wait that returns within
// compactDrainTimeout is discarded and armed again.
//
// The wait that outlives the drain window is the one returned. Killing it and
// arming a fresh one would leave the killed client registered in tmux, where it
// takes the next signal and a fast PostCompact hook is lost.
func armCompactWait(ctx context.Context, tm idleTmux, channel string) (<-chan error, error) {
	for {
		landed := make(chan error, 1)
		go func() { landed <- tm.WaitFor(ctx, channel) }()
		select {
		case err := <-landed:
			if err != nil {
				return nil, err
			}
		case <-time.After(compactDrainTimeout):
			return landed, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
