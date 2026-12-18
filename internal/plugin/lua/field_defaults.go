package lua

import (
	"context"
	"errors"
	"fmt"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

// The field type distinguishes an empty array from an empty object in Lua.
func nestedDefault(ctx context.Context, f pluginwire.Field, raw glua.LValue) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch x := raw.(type) {
	case glua.LString:
		return string(x), nil
	case glua.LNumber:
		return float64(x), nil
	case glua.LBool:
		return bool(x), nil
	case *glua.LTable:
		switch f.Type {
		case "object":
			out := make(map[string]any)
			var err error
			x.ForEach(func(key, value glua.LValue) {
				if err != nil {
					return
				}
				for _, child := range f.Fields {
					if key == glua.LString(child.Name) {
						out[child.Name], err = nestedDefault(ctx, child, value)
						return
					}
				}
				err = errors.New("default contains an unknown field")
			})
			return out, err
		case "list", "string_list":
			item := f.Items
			if f.Type == "string_list" {
				item = &pluginwire.Field{Type: "string"}
			}
			if item == nil {
				return nil, errors.New("list requires items")
			}
			n := x.Len()
			if err := checkArray(x, n); err != nil {
				return nil, fmt.Errorf("default %w", err)
			}
			out := make([]any, n)
			for i := range out {
				value, err := nestedDefault(ctx, *item, x.RawGetInt(i+1))
				if err != nil {
					return nil, err
				}
				out[i] = value
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("default must have type %s", f.Type)
}
