package lua

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	glua "github.com/yuin/gopher-lua"
)

func (v *vm) registerBaseModules(k *glua.LTable) {
	v.json = newJSONValues(v.L)
	k.RawSetString("json", v.jsonModule())
	k.RawSetString("log", v.logModule())
	k.RawSetString("permanent", v.callOnly("k.permanent", func(L *glua.LState) int {
		return pushError(L, raisedError{message: L.CheckString(1), permanent: true})
	}))
	k.RawSetString("retry_after", v.callOnly("k.retry_after", func(L *glua.LState) int {
		after, err := retryDelay(L.CheckString(1))
		if err != nil {
			L.RaiseError("%s", err)
		}
		return pushError(L, raisedError{message: L.CheckString(2), retryAfter: after})
	}))
	k.RawSetString("duration", v.callOnly("k.duration", func(L *glua.LState) int {
		value := L.CheckString(1)
		d, err := time.ParseDuration(value)
		if err != nil {
			L.RaiseError("k.duration expects a duration string such as %q; got %q", "30s", value)
		}
		L.Push(glua.LNumber(d.Seconds()))
		return 1
	}))
	k.RawSetString("remaining_time", v.callOnly("k.remaining_time", func(L *glua.LState) int {
		if deadline, ok := L.Context().Deadline(); ok {
			L.Push(glua.LNumber(max(0, time.Until(deadline).Seconds())))
		} else {
			L.Push(glua.LNil)
		}
		return 1
	}))
	v.L.SetGlobal("print", v.callOnly("print", v.print))
}

func refuse(state *glua.LState) int {
	command, _ := state.Context().Value(commandKey{}).(*commandCall)
	id, ok := state.Get(1).(glua.LString)
	if command == nil || !ok || state.GetTop() != 1 || command.refusals[string(id)] == "" {
		state.RaiseError("k.refuse expects a refusal ID declared on the current command")
	}
	value := state.NewUserData()
	value.Value = refusalID(id)
	state.Push(value)
	return 1
}

func pushError(state *glua.LState, e raisedError) int {
	value := state.NewUserData()
	value.Value = e
	state.Push(value)
	return 1
}

func (v *vm) jsonModule() *glua.LTable {
	mod := v.L.NewTable()
	mod.RawSetString("null", v.json.null)
	mod.RawSetString("array", v.callOnly("k.json.array", func(L *glua.LState) int {
		L.Push(v.json.markArray(L.CheckTable(1)))
		return 1
	}))
	mod.RawSetString("encode", v.callOnly("k.json.encode", func(L *glua.LState) int {
		data, err := v.json.encode(L.Context(), L.Get(1))
		if err != nil {
			L.RaiseError("%s", err)
		}
		L.Push(glua.LString(data))
		return 1
	}))
	mod.RawSetString("decode", v.callOnly("k.json.decode", func(L *glua.LState) int {
		value, err := v.json.decode(L.Context(), []byte(L.CheckString(1)))
		if err != nil {
			L.RaiseError("%s", err)
		}
		L.Push(value)
		return 1
	}))
	return mod
}

func (v *vm) logModule() *glua.LTable {
	mod := v.L.NewTable()
	for name, level := range map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
	} {
		mod.RawSetString(name, v.callOnly("k.log."+name, func(L *glua.LState) int {
			msg := L.CheckString(1)
			attrs := v.logAttrs(L)
			markCommandEffect(L.Context())
			v.log(L, level, msg, attrs)
			return 0
		}))
	}
	return mod
}

func (v *vm) logAttrs(state *glua.LState) []slog.Attr {
	if state.Get(2) == glua.LNil {
		return nil
	}
	t, ok := state.Get(2).(*glua.LTable)
	if !ok || t.Metatable == v.json.array || t.Len() != 0 {
		state.RaiseError("log attributes must be a Lua table with string keys, not an array")
	}
	fields, err := v.json.toGo(state.Context(), t, make(map[*glua.LTable]bool), jsonDepth)
	if err != nil {
		state.RaiseError("log attributes: %s", err)
	}
	object := fields.(map[string]any)
	attrs := make([]slog.Attr, 0, len(object))
	for _, key := range slices.Sorted(maps.Keys(object)) {
		attrs = append(attrs, slog.Any(key, object[key]))
	}
	return attrs
}

// Disabled logs may never reach the parent. Lua can also catch a publish error after the host accepts an event.
func markCommandEffect(ctx context.Context) {
	if command, ok := ctx.Value(commandKey{}).(*commandCall); ok {
		command.possibleEffect = true
	}
}

func (v *vm) log(state *glua.LState, level slog.Level, msg string, attrs []slog.Attr) {
	ctx := state.Context()
	logger := v.logger
	if logger == nil || ctx.Err() != nil {
		return
	}
	// A sink can ignore cancellation. Drop new entries while an expired write is still blocked.
	slot := v.logSlot
	select {
	case slot <- struct{}{}:
	default:
		return
	}
	done := make(chan any, 1)
	go func(ctx context.Context) {
		defer func() {
			failure := recover()
			<-slot
			done <- failure
		}()
		logger.LogAttrs(ctx, level, msg, attrs...)
	}(ctx)
	select {
	case failure := <-done:
		if failure != nil {
			panic(failure)
		}
	case <-ctx.Done():
		state.RaiseError("%s", ctx.Err())
	}
}

func (v *vm) print(state *glua.LState) int {
	markCommandEffect(state.Context())
	if v.logger != nil {
		values := make([]string, state.GetTop())
		for i := range values {
			values[i] = state.ToStringMeta(state.Get(i + 1)).String()
		}
		v.log(state, slog.LevelInfo, strings.Join(values, "\t"), nil)
	}
	return 0
}
