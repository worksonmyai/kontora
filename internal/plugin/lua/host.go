package lua

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func (v *vm) registerDaemonHostModules(k *glua.LTable, p *Plugin) {
	if p.opts.PackageFiles != nil {
		k.RawSetString("exec", v.callOnly("k.exec", packageExec(p.opts)))
		k.RawSetString("events", v.eventsModule(p))
		v.registerResourceModules(k, p)
		return
	}

	module := func(name string) func(string, func(*glua.LState, pluginwire.Host) int) {
		t := v.L.NewTable()
		k.RawSetString(name, t)
		return func(op string, fn func(*glua.LState, pluginwire.Host) int) {
			label := "k." + name + "." + op
			t.RawSetString(op, v.callOnly(label, func(L *glua.LState) int {
				// The daemon can attach the host after the script has loaded.
				host := p.opts.Host
				if host == nil {
					L.RaiseError("%s is unavailable without a running daemon", label)
				}
				return fn(L, host)
			}))
		}
	}

	tickets := module("tickets")
	tickets("get", func(L *glua.LState, host pluginwire.Host) int {
		result, err := host.GetTicket(L.Context(), checkHostString(L, 1))
		return v.pushHostResult(L, result, err)
	})
	tickets("list", func(L *glua.LState, host pluginwire.Host) int {
		options := v.encodeHostTable(L, 1, L.OptTable(1, nil))
		result, err := host.ListTickets(L.Context(), options)
		return v.pushHostResult(L, result, err)
	})
	tickets("create", func(L *glua.LState, host pluginwire.Host) int {
		request := v.encodeHostTable(L, 1, L.CheckTable(1))
		result, err := host.CreateTicket(L.Context(), request)
		return v.pushHostResult(L, result, err)
	})
	tickets("note", func(L *glua.LState, host pluginwire.Host) int {
		return finishHostWrite(L, host.AddNote(L.Context(), checkHostString(L, 1), checkHostString(L, 2)))
	})
	tickets("move", func(L *glua.LState, host pluginwire.Host) int {
		return finishHostWrite(L, host.MoveTicket(L.Context(), checkHostString(L, 1), checkHostString(L, 2)))
	})
	tickets("run", func(L *glua.LState, host pluginwire.Host) int {
		return finishHostWrite(L, host.RunTicket(L.Context(), checkHostString(L, 1)))
	})

	automations := module("automations")
	automations("run", func(L *glua.LState, host pluginwire.Host) int {
		key := checkHostString(L, 1)
		options := L.OptTable(2, nil)
		if options != nil {
			checkHostOptionKeys(L, options, "request_id", "input")
			hostOption[glua.LString](L, options, "request_id")
		}
		request := v.encodeHostTable(L, 2, options)
		// The run echoes input, so check that Lua can read it before starting the run.
		if _, err := unmarshalLuaJSON(request); err != nil {
			L.ArgError(2, err.Error())
		}
		result, err := host.RunAutomation(L.Context(), key, request)
		return v.pushHostResult(L, result, err)
	})
}

func checkHostString(state *glua.LState, arg int) string {
	state.CheckType(arg, glua.LTString)
	return state.CheckString(arg)
}

func (v *vm) encodeHostTable(state *glua.LState, arg int, t *glua.LTable) json.RawMessage {
	if t == nil {
		return json.RawMessage(`{}`)
	}
	if t.Metatable == v.json.array || t.Len() != 0 {
		state.ArgError(arg, "expected a table with string keys, not an array")
	}
	data, err := v.json.encode(state.Context(), t)
	if err != nil {
		state.ArgError(arg, err.Error())
	}
	return data
}

func (v *vm) pushHostResult(state *glua.LState, data json.RawMessage, err error) int {
	if err != nil {
		state.RaiseError("%s", err)
	}
	value, err := v.json.decode(state.Context(), data)
	if err != nil {
		state.RaiseError("decode daemon response: %s", err)
	}
	state.Push(value)
	return 1
}

func finishHostWrite(state *glua.LState, err error) int {
	if err != nil {
		state.RaiseError("%s", err)
	}
	return 0
}

func checkHostOptions(state *glua.LState, names ...string) *glua.LTable {
	options := state.CheckTable(1)
	checkHostOptionKeys(state, options, names...)
	return options
}

func checkHostOptionKeys(state *glua.LState, options *glua.LTable, names ...string) {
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
