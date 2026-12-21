package lua

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	glua "github.com/yuin/gopher-lua"
)

// Compile even lazy imports before the worker publishes the descriptor. Only require runs module code.
func compileModules(ctx context.Context, name string, files map[string][]byte) (map[string]*glua.FunctionProto, error) {
	if files == nil {
		return nil, nil
	}
	modules := make(map[string]*glua.FunctionProto)
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasPrefix(path, "lib/") || !strings.HasSuffix(path, ".lua") {
			continue
		}
		chunk, err := compileChunk(ctx, name, path, files[path])
		if err != nil {
			return nil, err
		}
		modules[path] = chunk
	}
	return modules, nil
}

func packageRequire(k *glua.LTable, modules map[string]*glua.FunctionProto) glua.LGFunction {
	loaded := map[string]glua.LValue{"kontora": k}
	loading := make(map[string]bool)
	return func(L *glua.LState) int {
		name := L.CheckString(1)
		if value, ok := loaded[name]; ok {
			L.Push(value)
			return 1
		}
		if modules == nil {
			L.RaiseError("require supports only %q; got %q", "kontora", name)
		}
		path := "lib/" + strings.ReplaceAll(name, ".", "/") + ".lua"
		chunk, ok := modules[path]
		if !ok || strings.ContainsAny(name, `/\`) || loading[name] {
			L.RaiseError("unknown or cyclic package module %q", name)
		}
		loading[name] = true
		defer delete(loading, name)
		L.Push(L.NewFunctionFromProto(chunk))
		L.Push(glua.LString(name))
		L.Call(1, 1)
		if L.Get(-1) == glua.LNil {
			L.Pop(1)
			L.Push(glua.LTrue)
		}
		loaded[name] = L.Get(-1)
		return 1
	}
}

// The state module binds this method before the daemon calls SetHost.
func (o *Options) AccessState(ctx context.Context, op, key string, data, previous json.RawMessage) (json.RawMessage, error) {
	r, err := newStateOperation(o.StateVersion, op, key, data, previous)
	if err != nil {
		return nil, err
	}
	observer, _ := o.Host.(stateObserver)
	if o.MemoryState != nil {
		return o.memoryAccess(ctx, r, observer)
	}
	return o.stateAccess(ctx, r, observer)
}

func (o Options) Execute(ctx context.Context, request ExecRequest) (ExecResult, error) {
	if o.Exec != nil {
		return o.Exec(ctx, request)
	}
	return runLiveExec(ctx, []string{}, request)
}
