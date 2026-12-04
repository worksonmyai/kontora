package lua

import (
	"context"
	"slices"
	"time"

	glua "github.com/yuin/gopher-lua"
)

func checkHostOptions(state *glua.LState, names ...string) *glua.LTable {
	options := state.CheckTable(1)
	options.ForEach(func(key, _ glua.LValue) {
		if err := state.Context().Err(); err != nil {
			state.RaiseError("%s", err)
		}
		name, ok := key.(glua.LString)
		if !ok {
			state.RaiseError("option keys must be strings; got %s", key.Type())
		}
		if !slices.Contains(names, string(name)) {
			state.RaiseError("unknown option %q", name)
		}
	})
	return options
}

func hostOption[T glua.LValue](state *glua.LState, options *glua.LTable, name string) T {
	var zero T
	value := options.RawGetString(name)
	if value == glua.LNil {
		return zero
	}
	if typed, ok := value.(T); ok {
		return typed
	}
	state.RaiseError("%s must be a %s; got %s", name, zero.Type(), value.Type())
	return zero
}

func hostStringMap(state *glua.LState, options *glua.LTable, name string) map[string]string {
	t := hostOption[*glua.LTable](state, options, name)
	if t == nil {
		return nil
	}
	out := make(map[string]string)
	t.ForEach(func(key, value glua.LValue) {
		if err := state.Context().Err(); err != nil {
			state.RaiseError("%s", err)
		}
		k, ok := key.(glua.LString)
		if !ok {
			state.RaiseError("%s keys must be strings; got %s", name, key.Type())
		}
		v, ok := value.(glua.LString)
		if !ok {
			state.RaiseError("%s[%q] must be a string; got %s", name, k, value.Type())
		}
		out[string(k)] = string(v)
	})
	return out
}

func hostTimeout(state *glua.LState, options *glua.LTable, fallback time.Duration) (context.Context, context.CancelFunc) {
	d := fallback
	if options.RawGetString("timeout") != glua.LNil {
		var err error
		d, err = time.ParseDuration(string(hostOption[glua.LString](state, options, "timeout")))
		if err != nil || d <= 0 {
			state.RaiseError("timeout must be a positive duration string such as %q", "30s")
		}
	}
	if d == 0 {
		return context.WithCancel(state.Context())
	}
	return context.WithTimeout(state.Context(), d)
}
