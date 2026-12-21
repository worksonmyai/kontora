package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing/fstest"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const helperArg = "--kontora-private-plugin-worker"

// Run before main so the daemon, CLI and tests all use their own executable.
func init() {
	if len(os.Args) != 2 || os.Args[1] != helperArg {
		return
	}
	os.Clearenv()
	if err := runChild(); err != nil {
		m := response(nil, err)
		m.Reset = true
		if send(os.Stdout, m) != nil {
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func runChild() error {
	if err := setLimits(); err != nil {
		return fmt.Errorf("set plugin worker limits: %w", err)
	}
	var s setup
	if err := receive(os.Stdin, maxPackageFrame, &s); err != nil {
		return err
	}
	opts := lua.Options{
		Name: s.Name, SourcePath: s.SourcePath, PackageFiles: s.Files,
		CallStackSize: s.CallStackSize, RegistryMaxSize: s.RegistryMaxSize,
		Env: []string{},
	}
	if s.FixtureClock {
		// Only this private fixture process uses UTC for Lua calendar conversions.
		time.Local = time.UTC
		opts.FixtureClock = new(lua.FixtureClock)
		if err := receive(os.Stdin, maxFrame, opts.FixtureClock); err != nil {
			return err
		}
	}
	// Lua captures the host functions during load. Keep the bridge closed until
	// the parent has checked the descriptor and sent the callback request.
	var active, possibleEffect bool
	childOptions(&opts, func(op string, input, output any) error {
		if !active {
			return errors.New("host calls are disabled during plugin load")
		}
		// Lua can catch a frame error before the parent sees the call.
		possibleEffect = possibleEffect || hostMayHaveEffect(op)
		return callParent(op, input, output)
	})
	fsys := fstest.MapFS{"plugin.lua": {Data: s.Files["plugin.lua"]}}
	p, desc, err := lua.Load(context.Background(), fsys, "plugin.lua", opts)
	if err != nil {
		return err
	}
	if err := send(os.Stdout, response(desc, nil)); err != nil {
		return err
	}
	var req request
	if err := receive(os.Stdin, maxFrame, &req); err != nil {
		return err
	}
	if req.Method == "load" {
		return nil
	}
	ctx, cancel := context.WithDeadline(context.Background(), req.Deadline)
	defer cancel()
	ctx = lua.WithCallbackAttempt(ctx, func() {
		if err := send(os.Stdout, message{Type: "entered"}); err != nil {
			os.Exit(1)
		}
	})
	active = true
	var reset bool
	p.Attach(childLogger(req.Log), func() { reset = true })
	value, err := req.invoke(ctx, p)
	if refusal, ok := err.(*pluginwire.CommandRefusal); ok && !reset {
		return send(os.Stdout, refusalResult(refusal.ID, possibleEffect))
	}
	m := response(value, err)
	m.Reset = reset
	return send(os.Stdout, m)
}

func (r request) invoke(ctx context.Context, p *lua.Plugin) (any, error) {
	switch r.Method {
	case "action":
		return p.Action(ctx, *r.Action)
	case "probe":
		return p.Probe(ctx, *r.Probe)
	case "event":
		return nil, p.HandleEvent(ctx, *r.Event, *r.Plugin)
	case "deliver":
		return nil, p.Deliver(ctx, *r.Channel, *r.Delivery)
	case "doctor":
		return p.Doctor(ctx, *r.Plugin)
	case "job":
		return p.JobStep(ctx, r.ID, *r.Job)
	case "invoke":
		return p.Invoke(ctx, r.Kind, r.ID, r.Input)
	default:
		return nil, fmt.Errorf("unknown worker method %q", r.Method)
	}
}

func callParent(op string, input, output any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	if err := send(os.Stdout, message{Type: "host", Op: op, Data: data}); err != nil {
		return err
	}
	var m message
	if err := receive(os.Stdin, maxHostReply, &m); err != nil {
		return err
	}
	return m.result(output)
}
