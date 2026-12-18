package lua

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	glua "github.com/yuin/gopher-lua"
)

type callbackKey struct{ kind, id string }

type callback struct {
	fn      *glua.LFunction
	timeout time.Duration
}

func (p *Plugin) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	key := callbackKey{kind, p.localType(id)}
	execState := new(execCallState)
	ctx = context.WithValue(ctx, execCallKey{}, execState)
	var result json.RawMessage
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
		err := v.invoke(handler.fn, []any{settingsOrEmpty(input)}, 1, func(value glua.LValue) error {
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
	return result, nil
}
