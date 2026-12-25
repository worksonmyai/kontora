package lua

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	glua "github.com/yuin/gopher-lua"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type callbackKey struct{ kind, id string }

type callback struct {
	fn       *glua.LFunction
	timeout  time.Duration
	refusals map[string]string
	tool     *pluginwire.ToolDescriptor
}

type commandKey struct{}

type commandCall struct {
	refusals       map[string]string
	possibleEffect bool
}

type refusalID string

func (p *Plugin) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	if kind == "job" {
		return nil, errors.New("job callbacks require JobStep")
	}
	if kind == "tool" {
		return p.invokeTool(ctx, id, input)
	}
	if pluginwire.IsTelegramKind(kind) {
		return p.invokeTelegram(ctx, kind, id, input)
	}
	key := callbackKey{kind, p.localType(id)}
	execState := new(execCallState)
	ctx = context.WithValue(ctx, execCallKey{}, execState)
	var result json.RawMessage
	var refusal *pluginwire.CommandRefusal
	err := p.call(ctx, kind+" "+id, time.Minute, func(v *vm) error {
		handler, ok := v.callbacks[key]
		if !ok {
			return fmt.Errorf("unknown %s callback %q", kind, id)
		}
		ctx := v.L.Context()
		if handler.timeout != 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, handler.timeout)
			defer cancel()
			v.L.SetContext(ctx)
		}
		if kind == "command" || kind == "schedule" {
			v.enablePublishing(p)
		}
		var command commandCall
		if kind == "command" {
			command.refusals = handler.refusals
			ctx = context.WithValue(ctx, commandKey{}, &command)
			v.L.SetContext(ctx)
		}
		err := v.invoke(handler.fn, []any{settingsOrEmpty(input)}, 1, func(value glua.LValue) error {
			if data, ok := value.(*glua.LUserData); ok && kind == "command" {
				if id, ok := data.Value.(refusalID); ok && command.refusals[string(id)] != "" {
					if command.possibleEffect {
						return errors.New("uncertain: command refused after a possible effect")
					}
					refusal = &pluginwire.CommandRefusal{ID: string(id)}
					return nil
				}
			}
			// JSON encoding would make an explicit null indistinguishable from nil.
			if kind == "hook" && value != glua.LNil && value.Type() != glua.LTBool {
				return pluginwire.ErrHookDecision
			}
			var err error
			result, err = v.json.encode(ctx, value)
			return err
		})
		if ctx.Err() != nil {
			p.reset()
			return ctx.Err()
		}
		return err
	})
	if execState.uncertain != nil {
		return nil, errors.Join(err, execState.uncertain)
	}
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return nil, refusal
	}
	return result, nil
}

// JobStep runs one declared step without sharing the command VM or host grants.
// Job admission and persistence belong to the caller, not generic Invoke.
func (p *Plugin) JobStep(ctx context.Context, name string, input pluginwire.JobInput) (pluginwire.JobStep, error) {
	if input.Attempt < 1 || input.Args.Kind() != '{' || !input.Args.IsValid() {
		return pluginwire.JobStep{}, errors.New("job input requires a positive attempt and an args object")
	}
	if input.Checkpoint != nil {
		if err := (pluginwire.JobStep{Checkpoint: input.Checkpoint}).Validate(); err != nil {
			return pluginwire.JobStep{}, err
		}
	}
	var step pluginwire.JobStep
	err := p.callIsolated(ctx, callbackKey{"job", p.localType(name)}, time.Minute, func(v *vm, handler callback) error {
		return v.invoke(handler.fn, []any{input}, glua.MultRet, func(value glua.LValue) error {
			table, ok := value.(*glua.LTable)
			if !ok {
				return errors.New("job step must return a table")
			}
			d := declaration{ctx: v.L.Context(), table: table}
			d.checkKeys("checkpoint", "progress", "result")
			step.Progress, step.Result = d.text("progress"), d.text("result")
			if d.err != nil {
				return d.err
			}
			if checkpoint := table.RawGetString("checkpoint"); checkpoint != glua.LNil {
				if table.RawGetString("result") != glua.LNil {
					return errors.New("job step cannot return both checkpoint and result")
				}
				var err error
				step.Checkpoint, err = v.json.encode(d.ctx, checkpoint)
				if err != nil {
					return err
				}
			}
			if err := step.Validate(); err != nil {
				return err
			}
			// Lua can generate numbers outside the range accepted on resume.
			if step.Checkpoint != nil {
				if _, err := unmarshalLuaJSON(step.Checkpoint); err != nil {
					return fmt.Errorf("invalid job checkpoint: %w", err)
				}
			}
			return nil
		})
	})
	if err != nil {
		return pluginwire.JobStep{}, err
	}
	return step, nil
}

func (p *Plugin) callIsolated(ctx context.Context, key callbackKey, timeout time.Duration, invoke func(*vm, callback) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := p.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-p.lock }()
	if p.opts.PackageFiles == nil {
		return fmt.Errorf("%s callbacks require API 2", key.kind)
	}
	// A previous callback can leave settings or credentials in a Lua closure.
	// Share only compiled code and the descriptor, never the running VM or host.
	isolated := &Plugin{
		path: p.path, chunk: p.chunk, modules: p.modules, descriptor: p.descriptor,
		isolatedKind: key.kind, lock: make(chan struct{}, 1),
		opts: Options{
			Name: p.opts.Name, PackageFiles: p.opts.PackageFiles,
			CallStackSize: p.opts.CallStackSize, RegistryMaxSize: p.opts.RegistryMaxSize,
		},
	}
	if key.kind == "job" {
		isolated.opts.ProviderHTTP = p.opts.JobHTTP
	}
	defer isolated.discard()
	return isolated.call(ctx, key.kind+" "+key.id, timeout, func(v *vm) error {
		handler, ok := v.callbacks[key]
		if !ok {
			return fmt.Errorf("unknown %s callback %q", key.kind, key.id)
		}
		return invoke(v, handler)
	})
}
