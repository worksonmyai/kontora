package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
)

func (p *Plugin) run(ctx context.Context, req request) (message, error) {
	started := time.Now()
	exe, err := os.Executable()
	if err != nil {
		return message{}, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(ctx, exe, helperArg)
	cmd.Dir = "/"
	// The race runtime otherwise sleeps for a second at every worker exit.
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return message{}, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return message{}, err
	}
	if err := cmd.Start(); err != nil {
		return message{}, err
	}
	// Lua checks the load deadline between instructions. The parent also stops
	// a worker stuck in the compiler or a library function.
	timer := time.AfterFunc(loadBudget, func() { cancel(context.DeadlineExceeded) })
	m, err := p.exchange(ctx, req, in, out, timer, started)
	timer.Stop()
	if err != nil {
		cancel(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	select {
	case exit := <-wait:
		if cause := context.Cause(ctx); cause != nil {
			if errors.Is(err, process.ErrTerminationUncertain) {
				return message{}, err
			}
			return message{}, cause
		}
		if exit != nil {
			return message{}, fmt.Errorf("plugin worker exited: %w", exit)
		}
		return m, nil
	case <-time.After(2 * time.Second):
		return message{}, errors.Join(err, process.ErrTerminationUncertain)
	}
}

func (p *Plugin) exchange(ctx context.Context, req request, in io.Writer, out io.Reader, timer *time.Timer, started time.Time) (message, error) {
	if err := writeFrame(in, p.setup, maxPackageFrame); err != nil {
		return message{}, err
	}
	// The verified package is immutable, but time can advance between fixture steps.
	if p.opts.FixtureClock != nil {
		if err := send(in, p.opts.FixtureClock); err != nil {
			return message{}, err
		}
	}
	var loaded message
	if err := receive(out, maxFrame, &loaded); err != nil {
		return message{}, fmt.Errorf("read plugin worker descriptor: %w", err)
	}
	timer.Stop()
	if err := loaded.result(nil); err != nil {
		return message{}, err
	}
	if req.Method != "load" && !bytes.Equal(loaded.Data, p.descriptor) {
		return message{}, errors.New("package descriptor changed during worker reset; reload the plugin")
	}
	collector := observe.From(ctx)
	collector.Phase(ctx, "startup", time.Since(started))
	sent := time.Now()
	if err := send(in, req); err != nil {
		return message{}, err
	}
	if req.Method == "load" {
		return loaded, nil
	}
	var entered, possibleEffect bool
	var enteredAt time.Time
	calls := 0
	for {
		var m message
		if err := receive(out, maxFrame, &m); err != nil {
			return message{}, fmt.Errorf("read plugin worker result: %w", err)
		}
		switch m.Type {
		case "result":
			if entered {
				collector.Phase(ctx, "handler", time.Since(enteredAt))
			}
			return m.callbackResult(req, entered, possibleEffect)
		case "entered":
			if entered {
				return message{}, errors.New("duplicate worker handler entry")
			}
			entered = true
			enteredAt = time.Now()
			lua.MarkCallbackAttempt(ctx)
			collector.Phase(ctx, "handler_entry", enteredAt.Sub(sent))
			continue
		case "host":
			if !entered || calls >= maxHostCalls {
				return message{}, errors.New("unexpected or excessive worker host calls")
			}
		default:
			return message{}, errors.New("unexpected worker message")
		}
		calls++
		// A handler can catch a host error even if the operation took effect.
		possibleEffect = possibleEffect || hostMayHaveEffect(m.Op)
		if err := p.serve(ctx, req, m, in); err != nil {
			return message{}, err
		}
	}
}

func (p *Plugin) serve(ctx context.Context, req request, m message, in io.Writer) error {
	kind := req.Method
	if kind == "invoke" {
		kind = req.Kind
	}
	// Tools and Telegram handlers have no host operations. Reject the frame before dispatch, including logs.
	if isolatedKind(kind) || kind == "job" && (req.Method != "job" || !p.allowed["jobs.run"] || m.Op != "provider.http") {
		return errDenied
	}
	allowed := p.allowed
	if kind == "view" {
		allowed = map[string]bool{"state.read": p.allowed["state.read"]}
	}
	type reply struct {
		value any
		err   error
	}
	started := time.Now()
	done := make(chan reply, 1)
	go func() {
		var r reply
		defer func() {
			if failure := recover(); failure != nil {
				r.err = fmt.Errorf("plugin host panic: %v", failure)
			}
			done <- r
		}()
		if r.err = p.life.Err(); r.err != nil {
			return
		}
		// Job frames never reach the general dispatcher, even when another
		// callback in this package has broader permissions.
		if kind == "job" {
			r.value, r.err = providerHTTP(ctx, p.opts, allowed, m.Data, true)
			return
		}
		if def, known := pluginwire.LookupResource(m.Op); known && !def.AllowsCallback(kind) {
			r.err = &pluginwire.ResourceError{Code: "denied", Message: m.Op + ": permission denied"}
			return
		}
		switch m.Op {
		case "log":
			r.err = replayLog(ctx, p.opts.Logger, m.Data)
		case "events.emit":
			r.value, r.err = p.emit(ctx, req, m.Data)
		default:
			r.value, r.err = parentCall(ctx, p.opts, allowed, m.Op, m.Data)
		}
	}()
	var r reply
	select {
	case r = <-done:
	case <-ctx.Done():
		// The host owns cleanup of any process it started. Give it time to
		// report whether the command stopped before returning to the workflow.
		select {
		case r = <-done:
		case <-time.After(2 * time.Second):
			observeHost(ctx, m.Op, started, nil, ctx.Err())
			return errors.Join(ctx.Err(), process.ErrTerminationUncertain)
		}
	}
	observeHost(ctx, m.Op, started, r.value, r.err)
	if errors.Is(r.err, process.ErrTerminationUncertain) {
		return r.err
	}
	data, err := json.Marshal(response(r.value, r.err))
	if err != nil {
		return err
	}
	return writeFrame(in, data, maxHostReply)
}
