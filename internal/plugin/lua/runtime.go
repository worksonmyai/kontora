package lua

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	glua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/parse"
)

const loadTimeout = time.Second

var ErrInvalidDescriptor = errors.New("invalid descriptor")

type Options struct {
	Name            string
	SourcePath      string
	StateDir        string
	StateVersion    int
	PackageFiles    map[string][]byte
	State           stateStore
	Credential      func(string) (string, error)
	Providers       pluginwire.ProviderPolicy
	ProviderHTTP    func(context.Context, pluginwire.ProviderHTTPRequest) (HTTPResult, error)
	JobHTTP         func(context.Context, pluginwire.ProviderHTTPRequest) (HTTPResult, error) // worker bridge only; enforces the job allowlist in the parent
	ProviderExec    func(context.Context, pluginwire.ProviderExecRequest) (ExecResult, error)
	HTTPClient      *http.Client
	HTTPRequest     func(*http.Request) (HTTPResult, error)
	Host            pluginwire.Host
	Env             []string            // nil uses os.Environ()
	LookupEnv       func(string) string // nil uses the filtered process environment
	Exec            func(context.Context, ExecRequest) (ExecResult, error)
	MemoryState     *MemoryState  // overrides StateDir
	FixtureClock    *FixtureClock // fixed for one offline worker, never used for deadlines
	Logger          *slog.Logger
	CallStackSize   int
	RegistryMaxSize int
}

type Plugin struct {
	path    string
	opts    Options
	hash    [sha256.Size]byte
	onReset func()
	// VM resets reuse the compiled entry point and modules.
	chunk        *glua.FunctionProto
	modules      map[string]*glua.FunctionProto
	descriptor   []byte
	publishable  map[string]pluginwire.Contract
	logSlot      chan struct{}
	lock         chan struct{}
	vm           *vm
	isolatedKind string
}

type vm struct {
	L            *glua.LState
	logger       *slog.Logger
	logSlot      chan struct{}
	inCall       bool
	isolatedKind string
	panicked     error
	waits        map[string]portHandler
	actions      map[string]portHandler
	events       map[event.Kind]*glua.LFunction
	channels     map[string]*glua.LFunction
	doctor       *glua.LFunction
	callbacks    map[callbackKey]callback
	emitTopics   map[string]pluginwire.Contract
	credentials  map[string]bool
	json         jsonValues
}

type portHandler struct {
	fn                *glua.LFunction
	ports             []string
	produces, accepts map[string]pluginwire.Contract
}

func Load(ctx context.Context, fsys fs.FS, path string, opts Options) (*Plugin, pluginwire.Descriptor, error) {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	if opts.SourcePath == "" {
		opts.SourcePath = path
	}
	opts.Env = slices.Clone(opts.Env)
	type outcome struct {
		plugin *Plugin
		desc   pluginwire.Descriptor
		err    error
	}
	timedOut := func() (*Plugin, pluginwire.Descriptor, error) {
		return nil, pluginwire.Descriptor{}, fmt.Errorf("load %s: %s:1: %w", pluginSource(opts.Name, opts.SourcePath), opts.SourcePath, ctx.Err())
	}
	if ctx.Err() != nil {
		return timedOut()
	}
	// fs.FS does not accept a context. The worker owns the VM until the caller receives it.
	done := make(chan outcome)
	go func() {
		p, desc, err := load(ctx, fsys, path, opts)
		select {
		case done <- outcome{p, desc, err}:
		case <-ctx.Done():
			if p != nil {
				p.discard()
			}
		}
	}()
	select {
	case result := <-done:
		if ctx.Err() != nil && !errors.Is(result.err, ctx.Err()) {
			if result.plugin != nil {
				result.plugin.discard()
			}
			return timedOut()
		}
		return result.plugin, result.desc, result.err
	case <-ctx.Done():
		return timedOut()
	}
}

func load(ctx context.Context, fsys fs.FS, path string, opts Options) (plugin *Plugin, desc pluginwire.Descriptor, err error) {
	sourcePath := opts.SourcePath
	sourceName := pluginSource(opts.Name, sourcePath)
	defer func() {
		if failure := recover(); failure != nil {
			plugin, desc, err = nil, pluginwire.Descriptor{}, fmt.Errorf("load %s: Go panic: %v", sourceName, failure)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, desc, fmt.Errorf("load %s: %w", sourceName, err)
	}
	source, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, desc, fmt.Errorf("load %s: %w", sourceName, err)
	}
	chunk, err := compileChunk(ctx, opts.Name, sourcePath, source)
	if err != nil {
		return nil, desc, err
	}
	modules, err := compileModules(ctx, opts.Name, opts.PackageFiles)
	if err != nil {
		return nil, desc, err
	}
	p := &Plugin{path: sourcePath, opts: opts, hash: sha256.Sum256(source), chunk: chunk, modules: modules, logSlot: make(chan struct{}, 1), lock: make(chan struct{}, 1)}
	state, desc, err := p.start(ctx)
	if err != nil {
		return nil, pluginwire.Descriptor{}, err
	}
	p.vm = state
	for _, permission := range desc.Permissions {
		if topic, ok := strings.CutPrefix(permission, "events.publish:"); ok {
			if p.publishable == nil {
				p.publishable = make(map[string]pluginwire.Contract)
			}
			p.publishable[topic] = desc.Topics[topic]
		}
	}
	p.descriptor, err = json.Marshal(desc)
	if err != nil {
		p.discard()
		return nil, pluginwire.Descriptor{}, fmt.Errorf("load %s: encode descriptor: %w", sourceName, err)
	}
	if p.opts.Name == "" {
		p.opts.Name = desc.Name
	}
	return p, desc, nil
}

func compileChunk(ctx context.Context, name, path string, source []byte) (*glua.FunctionProto, error) {
	stmts, err := parse.Parse(contextReader{ctx, bytes.NewReader(source)}, path)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("load %s: %s:1: %w", pluginSource(name, path), path, ctx.Err())
	}
	if err != nil {
		if syntax, ok := errors.AsType[*parse.Error](err); ok {
			line := syntax.Pos.Line
			if line < 1 {
				line = bytes.Count(source, []byte{'\n'}) + 1
			}
			return nil, &sourceError{name: name, path: path, line: line, message: strings.TrimSpace(syntax.Message), err: err}
		}
		return nil, fmt.Errorf("load %s: %w", pluginSource(name, path), err)
	}
	chunk, err := glua.Compile(stmts, path)
	if err != nil {
		if compile, ok := errors.AsType[*glua.CompileError](err); ok {
			return nil, &sourceError{name: name, path: path, line: compile.Line, message: compile.Message, err: err}
		}
		return nil, fmt.Errorf("load %s: %w", pluginSource(name, path), err)
	}
	return chunk, nil
}

type sourceError struct {
	name, path string
	line       int
	message    string
	err        error
}

func (e *sourceError) SourceDiagnostic() string {
	return fmt.Sprintf("%s:%d: %s", e.path, e.line, e.message)
}

func (e *sourceError) Error() string {
	if e.name == "" {
		return e.SourceDiagnostic()
	}
	return fmt.Sprintf("loading plugin %q: %s", e.name, e.SourceDiagnostic())
}

func (e *sourceError) Unwrap() error { return e.err }

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

func (p *Plugin) start(ctx context.Context) (_ *vm, desc pluginwire.Descriptor, err error) {
	v := newVM(p.opts)
	v.logSlot = p.logSlot
	v.isolatedKind = p.isolatedKind
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("recovered Go panic: %v", failure)
		}
		if err != nil {
			v.L.Close()
			name := p.opts.Name
			if name == "" {
				name = desc.Name
			}
			err = fmt.Errorf("load %s: %w", pluginSource(name, p.path), err)
		}
	}()

	L := v.L
	L.SetContext(ctx)
	defer L.RemoveContext()
	var declaration *glua.LTable
	location := p.path + ":1:"
	if err := ctx.Err(); err != nil {
		return nil, desc, fmt.Errorf("%s %w", location, err)
	}
	k := v.openLibraries(&p.opts)
	L.SetGlobal("require", L.NewFunction(packageRequire(k, p.modules)))
	v.registerDaemonHostModules(k, p)
	k.RawSetString("plugin", L.NewFunction(func(L *glua.LState) int {
		if v.inCall {
			L.RaiseError("k.plugin is only available during load")
		}
		if declaration != nil {
			L.RaiseError("k.plugin must be called once")
		}
		declaration = L.CheckTable(1)
		location = luaLocation(L, location)
		L.Push(declaration)
		return 1
	}))
	L.Push(L.NewFunctionFromProto(p.chunk))
	err = L.PCall(0, 1, nil)
	if ctxErr := ctx.Err(); ctxErr != nil {
		if err != nil {
			return nil, desc, fmt.Errorf("%w: %v", ctxErr, v.scriptError(err).Err)
		}
		return nil, desc, fmt.Errorf("%s %w", location, ctxErr)
	}
	if v.panicked != nil {
		return nil, desc, v.panicked
	}
	if err != nil {
		return nil, desc, v.scriptError(err).Err
	}
	result := L.Get(-1)
	L.Pop(1)
	if declaration == nil || result != declaration {
		return nil, desc, fmt.Errorf("%s %w: return the table from k.plugin", location, ErrInvalidDescriptor)
	}
	desc, err = v.describe(declaration)
	if err == nil {
		err = v.admit(k, desc, p.opts.PackageFiles != nil)
	}
	declaration = nil
	if err != nil {
		return nil, desc, fmt.Errorf("%s %w passed to k.plugin here: %w", location, ErrInvalidDescriptor, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, desc, fmt.Errorf("%s %w", location, err)
	}
	if p.descriptor != nil {
		current, err := json.Marshal(desc)
		if err != nil {
			return nil, desc, err
		}
		if !bytes.Equal(current, p.descriptor) {
			return nil, desc, fmt.Errorf("%s descriptor changed during VM reset; reload the plugin", location)
		}
	}
	p.opts.StateVersion = desc.StateVersion
	return v, desc, nil
}

func newVM(opts Options) *vm {
	stackSize := opts.CallStackSize
	if stackSize <= 0 {
		stackSize = 128
	}
	registryMax := opts.RegistryMaxSize
	if registryMax <= 0 {
		registryMax = 32768
	}
	L := glua.NewState(glua.Options{
		SkipOpenLibs: true, CallStackSize: stackSize, RegistrySize: min(1024, max(128, registryMax)),
		RegistryMaxSize: registryMax, RegistryGrowStep: 256,
	})
	v := &vm{
		L: L, logger: opts.Logger,
		waits: make(map[string]portHandler), actions: make(map[string]portHandler), channels: make(map[string]*glua.LFunction),
	}
	L.SetCoroutineContextInheritance(true)
	L.SetPanicHandler(func(active *glua.LState, err error) {
		if v.panicked != nil {
			return
		}
		v.panicked = v.scriptError(err).Err
		for thread := active; thread != nil; thread = thread.Parent {
			if location := luaLocation(thread, ""); location != "" {
				v.panicked = fmt.Errorf("%s %w", location, v.panicked)
				break
			}
		}
	})
	return v
}

func (v *vm) openLibraries(opts *Options) *glua.LTable {
	L := v.L
	for _, open := range []glua.LGFunction{glua.OpenBase, glua.OpenString, glua.OpenTable, glua.OpenMath, glua.OpenCoroutine, glua.OpenOs} {
		L.Push(L.NewFunction(open))
		L.Call(0, 0)
	}
	// collectgarbage runs the collector for the whole daemon. Dynamic loading
	// can read and compile code outside the Lua VM's deadline checks.
	for _, name := range []string{"dofile", "load", "loadfile", "loadstring", "module", "_printregs", "collectgarbage"} {
		L.SetGlobal(name, glua.LNil)
	}
	// Restrict the table in place so the Lua module cache holds the same policy.
	osLib := L.GetGlobal("os").(*glua.LTable)
	osLib.ForEach(func(name, _ glua.LValue) {
		switch name {
		case glua.LString("time"), glua.LString("date"), glua.LString("clock"), glua.LString("difftime"):
			// Package code can save a clock function in a local before the callback starts.
			if v.isolatedKind != "" {
				osLib.RawSet(name, v.deniedHostCall("os."+name.String()))
			}
		default:
			osLib.RawSet(name, glua.LNil)
		}
	})
	if v.isolatedKind != "" {
		mathLib := L.GetGlobal("math").(*glua.LTable)
		for _, name := range []string{"random", "randomseed"} {
			mathLib.RawSetString(name, v.deniedHostCall("math."+name))
		}
	} else if opts.FixtureClock != nil {
		opts.FixtureClock.install(L, osLib)
	}
	osLib.RawSetString("getenv", L.NewFunction(pluginGetenv(opts.LookupEnv)))

	k := L.NewTable()
	if opts.PackageFiles != nil {
		// stdout belongs to the worker protocol.
		L.SetGlobal("print", glua.LNil)
		osLib.RawSetString("getenv", v.callOnly("os.getenv", pluginGetenv(opts.LookupEnv)))
		credentials := L.NewTable()
		credentials.RawSetString("get", v.callOnly("k.credentials.get", func(L *glua.LState) int {
			if opts.Credential == nil {
				L.RaiseError("credential access unavailable")
			}
			value, err := opts.Credential(checkHostString(L, 1))
			if err != nil {
				L.RaiseError("%s", err)
			}
			if value != "" && v.credentials != nil {
				v.credentials[value] = true
			}
			L.Push(glua.LString(value))
			return 1
		}))
		k.RawSetString("credentials", credentials)
		k.RawSetString("refuse", v.callOnly("k.refuse", refuse))
		k.RawSetString("telegram", v.telegramModule())
	}
	v.registerBaseModules(k)
	v.registerHostModules(k, opts)
	return k
}

type FixtureClock struct {
	Now     time.Time
	Elapsed time.Duration
}

func (c FixtureClock) install(state *glua.LState, lib *glua.LTable) {
	// Keep the Lua library's date formatting and explicit calendar conversions.
	date := lib.RawGetString("date").(*glua.LFunction).GFunction
	unix := lib.RawGetString("time").(*glua.LFunction).GFunction
	lib.RawSetString("date", state.NewFunction(func(L *glua.LState) int {
		if L.GetTop() == 0 {
			L.Push(glua.LString("%c"))
		}
		if L.GetTop() == 1 {
			L.Push(glua.LNumber(c.Now.Unix()))
		}
		return date(L)
	}))
	lib.RawSetString("time", state.NewFunction(func(L *glua.LState) int {
		if L.Get(1) != glua.LNil {
			return unix(L)
		}
		L.Push(glua.LNumber(c.Now.Unix()))
		return 1
	}))
	lib.RawSetString("clock", state.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(c.Elapsed.Seconds()))
		return 1
	}))
}

func pluginGetenv(lookup func(string) string) glua.LGFunction {
	if lookup == nil {
		lookup = livePluginEnv
	}
	return func(L *glua.LState) int {
		key := L.CheckString(1)
		if key != "" && !strings.ContainsAny(key, "=\x00") {
			if value := lookup(key); value != "" {
				L.Push(glua.LString(value))
				return 1
			}
		}
		L.Push(glua.LNil)
		return 1
	}
}

func livePluginEnv(key string) string {
	// Use the same credential filter as k.exec without fetching blocked values.
	if allowed, err := process.SanitizeEnvironment([]string{key + "="}, nil, nil); err == nil && len(allowed) != 0 {
		return os.Getenv(key)
	}
	return ""
}

func (v *vm) deniedHostCall(name string) *glua.LFunction {
	return v.L.NewFunction(func(L *glua.LState) int {
		if pluginwire.IsTelegramKind(v.isolatedKind) {
			L.RaiseError("%s is denied in Telegram handlers", name)
		}
		L.RaiseError("%s is denied in plugin tools and job steps", name)
		return 0
	})
}

func (v *vm) callOnly(name string, fn glua.LGFunction) *glua.LFunction {
	// Jobs can parse provider JSON and use only the named HTTP bridge.
	if v.isolatedKind != "" {
		if v.isolatedKind != "job" {
			return v.deniedHostCall(name)
		}
		switch name {
		case "k.http.request", "k.json.array", "k.json.encode", "k.json.decode":
		default:
			return v.deniedHostCall(name)
		}
	}
	return v.L.NewFunction(func(L *glua.LState) int {
		if !v.inCall {
			L.RaiseError("%s is only available during a call, not during plugin load", name)
		}
		if err := L.Context().Err(); err != nil {
			L.RaiseError("%s", err)
		}
		return fn(L)
	})
}

func (v *vm) registerHostModules(k *glua.LTable, opts *Options) {
	k.RawSetString("http", v.httpModule(*opts))
	k.RawSetString("exec", v.callOnly("k.exec", execCommand(opts.Env, opts.Exec)))
	k.RawSetString("state", v.stateModule(opts))
}

func pluginSource(name, path string) string {
	if name == "" {
		return fmt.Sprintf("%q", path)
	}
	return fmt.Sprintf("plugin %q (%s)", name, path)
}

func luaLocation(state *glua.LState, fallback string) string {
	for level := 0; ; level++ {
		where := state.Where(level)
		if where == "" {
			return fallback
		}
		if !strings.HasPrefix(where, "[G]:") {
			return where
		}
	}
}

func (p *Plugin) acquire(ctx context.Context) error {
	select {
	case p.lock <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-p.lock
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Plugin) ContentHash() [sha256.Size]byte { return p.hash }

// Attach must run before the first call.
func (p *Plugin) Attach(logger *slog.Logger, onReset func()) {
	p.opts.Logger = logger
	p.vm.logger = logger
	p.onReset = onReset
}

// SetHost must run before the first call.
func (p *Plugin) SetHost(host pluginwire.Host) {
	p.opts.Host = host
}

func (p *Plugin) reset() {
	if p.vm != nil && p.onReset != nil {
		p.onReset()
	}
	p.discard()
}

func (p *Plugin) Close(ctx context.Context) error {
	if err := p.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-p.lock }()
	p.discard()
	p.chunk = nil
	p.modules = nil
	return nil
}

func (p *Plugin) discard() {
	if v := p.vm; v != nil {
		p.vm = nil
		v.L.Close()
	}
}

var errClosed = errors.New("plugin is closed")
