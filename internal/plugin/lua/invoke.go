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
	if kind == "tool" {
		return p.invokeTool(ctx, id, input)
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
