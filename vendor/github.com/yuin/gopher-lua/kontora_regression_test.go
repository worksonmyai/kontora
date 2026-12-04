package lua

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNativePanicObserver(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   string
		thread bool
	}{
		{"pcall", `assert(not pcall(explode))`, false},
		{"xpcall", `assert(not xpcall(explode, function(e) return e end))`, false},
		{"xpcall handler", `assert(not xpcall(function() error({}) end, explode))`, false},
		{"resume", `assert(not coroutine.resume(coroutine.create(function() explode() end)))`, true},
		{"wrap", `assert(not pcall(coroutine.wrap(function() explode() end)))`, true},
		{"Go entry", `assert(not pcall(coroutine.wrap(explode)))`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			L := NewState()
			defer L.Close()
			cause := errors.New("native panic")
			L.Register("explode", func(*LState) int { panic(cause) })
			var observed []*ApiError
			var failedThread *LState
			L.SetPanicHandler(func(state *LState, err error) {
				failedThread = state
				observed = append(observed, err.(*ApiError))
			})
			fn, err := L.Load(strings.NewReader(tc.code), "observer.lua")
			if err != nil {
				t.Fatal(err)
			}
			L.Push(fn)
			if err := L.PCall(0, 0, nil); err != nil {
				t.Fatal(err)
			}
			if len(observed) != 1 || (failedThread != L) != tc.thread {
				t.Fatalf("observed %d panics; child thread = %v", len(observed), failedThread != L)
			}
			api := observed[0]
			if api.Type != ApiErrorPanic || api.PanicValue != cause || !errors.Is(api, cause) ||
				!strings.Contains(api.StackTrace, "observer.lua:1") {
				t.Fatalf("incorrect panic diagnostics: %#v", api)
			}
			if err := L.DoString(`assert(not pcall(function() error({}) end))
				assert(not coroutine.resume(coroutine.create(function() error('lua') end)))`); err != nil {
				t.Fatal(err)
			}
			if len(observed) != 1 {
				t.Fatalf("observer called for ordinary Lua error: %v", observed)
			}
		})
	}
}

func TestErrorUnwindUpvalues(t *testing.T) {
	for _, minimize := range []bool{false, true} {
		L := NewState(Options{MinimizeStackMemory: minimize})
		L.Register("raise", func(L *LState) int { L.RaiseError("from Go"); return 0 })
		L.Register("explode", func(*LState) int { panic("from Go") })
		err := L.DoString(`
			local caller = 1
			local function getcaller() return caller end
			local abandoned, handler, child
			local function inner()
				local x = 20
				abandoned = function() return x end
				raise()
			end
			assert(not pcall(inner))
			caller = 2
			assert(getcaller() == 2 and abandoned() == 20)
			assert(not pcall(function() error({}) end))
			caller = 3
			assert(getcaller() == 3)
			assert(not xpcall(inner, function()
				local x = 30
				handler = function() return x end
				assert(not pcall(inner))
				x = 31
				assert(handler() == 31)
				explode()
			end))
			caller = 4
			assert(getcaller() == 4 and abandoned() == 20 and handler() == 31)
			local function coro()
				local x = 40
				child = function() return x end
				assert(not pcall(inner))
				x = 41
				explode()
			end
			local running = coroutine.create(coro)
			assert(not coroutine.resume(running))
			assert(coroutine.status(running) == 'dead' and child() == 41)
			assert(not pcall(coroutine.wrap(coro)))
			caller = 5
			assert(getcaller() == 5 and child() == 41)
		`)
		L.Close()
		if err != nil {
			t.Fatalf("minimize stack memory = %v: %v", minimize, err)
		}
	}
}

func TestGoCoroutineEntryTransfer(t *testing.T) {
	L := NewState()
	defer L.Close()
	L.Register("entry", func(L *LState) int {
		L.Push(L.Get(2))
		L.Push(L.Get(1))
		return 2
	})
	L.Register("empty", func(*LState) int { return 0 })
	if err := L.DoString(`
		local co = coroutine.create(entry)
		local ok, a, b = coroutine.resume(co, 1, 2)
		assert(ok and a == 2 and b == 1 and coroutine.status(co) == 'dead')
		assert(coroutine.running() == nil)
		a, b = coroutine.wrap(entry)(1, 2)
		assert(a == 2 and b == 1)
		assert(select('#', coroutine.resume(coroutine.create(empty))) == 1)
		assert(select('#', coroutine.wrap(empty)()) == 0)
		local y = coroutine.wrap(coroutine.yield)
		assert(y(3) == 3 and y(4) == 4 and not pcall(y))
		local outer
		outer = coroutine.create(function()
			local inner = coroutine.create(function() assert(not coroutine.resume(outer)) end)
			assert(coroutine.resume(inner))
		end)
		assert(coroutine.resume(outer))
	`); err != nil {
		t.Fatal(err)
	}
	th, _ := L.NewThread()
	status, err, values := L.Resume(th, L.GetGlobal("entry").(*LFunction), LNumber(1), LNumber(2))
	if status != ResumeOK || err != nil || len(values) != 2 || values[0] != LNumber(2) || values[1] != LNumber(1) {
		t.Fatalf("Go resume: %v, %v, %v", status, err, values)
	}
}

func TestWrapErrorTraceAndContext(t *testing.T) {
	L := NewState()
	defer L.Close()
	L.SetCoroutineContextInheritance(true)
	type key struct{}
	obj := L.NewUserData()
	L.Register("raise_typed", func(L *LState) int {
		if L.Context() == nil || L.Context().Value(key{}) != "resume" {
			L.RaiseError("wrong coroutine context")
		}
		L.Error(obj, 0)
		return 0
	})
	created, cancel := context.WithCancel(context.Background())
	defer cancel()
	L.SetContext(created)
	fn, err := L.Load(strings.NewReader(`wrapped = coroutine.wrap(function()
	coroutine.yield()
	raise_typed()
end)
wrapped()`), "child.lua")
	if err != nil {
		t.Fatal(err)
	}
	L.Push(fn)
	if err := L.PCall(0, 0, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	L.SetContext(context.WithValue(context.Background(), key{}, "resume"))
	err = L.DoString(`wrapped()`)
	api, ok := err.(*ApiError)
	if !ok || api.Object != obj || !strings.Contains(api.StackTrace, "child.lua:3") {
		t.Fatalf("wrap did not retain the child's error object and trace: %#v", err)
	}
	if err := L.DoString(`local ok, err = pcall(wrapped); assert(not ok and err:find('dead'))`); err != nil {
		t.Fatal(err)
	}
}
