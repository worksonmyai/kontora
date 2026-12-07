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
	HTTPClient      *http.Client
	Host            pluginwire.Host
	Env             []string            // nil uses os.Environ()
	LookupEnv       func(string) string // nil uses the filtered process environment
	Exec            func(context.Context, ExecRequest) (ExecResult, error)
	MemoryState     *MemoryState // overrides StateDir
	Logger          *slog.Logger
	CallStackSize   int
	RegistryMaxSize int
}

type Plugin struct {
	path    string
	opts    Options
	hash    [sha256.Size]byte
	onReset func()
	// VM resets reuse this compiled chunk. Only a new Load rereads the script.
	chunk      *glua.FunctionProto
	descriptor []byte
	logSlot    chan struct{}
	lock       chan struct{}
	vm         *vm
}

type vm struct {
	L        *glua.LState
	logger   *slog.Logger
	logSlot  chan struct{}
	inCall   bool
	panicked error
	waits    map[string]portHandler
	actions  map[string]portHandler
	events   map[event.Kind]*glua.LFunction
	channels map[string]*glua.LFunction
	doctor   *glua.LFunction
	json     jsonValues
}

type portHandler struct {
	fn    *glua.LFunction
	ports []string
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
	stmts, err := parse.Parse(contextReader{ctx, bytes.NewReader(source)}, sourcePath)
	if ctx.Err() != nil {
		return nil, desc, fmt.Errorf("load %s: %s:1: %w", sourceName, sourcePath, ctx.Err())
	}
	if err != nil {
		if syntax, ok := errors.AsType[*parse.Error](err); ok {
			line := syntax.Pos.Line
			if line < 1 {
				line = bytes.Count(source, []byte{'\n'}) + 1
			}
			return nil, desc, &sourceError{name: opts.Name, path: sourcePath, line: line, message: strings.TrimSpace(syntax.Message), err: err}
		}
		return nil, desc, fmt.Errorf("load %s: %w", sourceName, err)
	}
	chunk, err := glua.Compile(stmts, sourcePath)
	if err != nil {
		if compile, ok := errors.AsType[*glua.CompileError](err); ok {
			return nil, desc, &sourceError{name: opts.Name, path: sourcePath, line: compile.Line, message: compile.Message, err: err}
		}
		return nil, desc, fmt.Errorf("load %s: %w", sourceName, err)
	}
	p := &Plugin{path: sourcePath, opts: opts, hash: sha256.Sum256(source), chunk: chunk, logSlot: make(chan struct{}, 1), lock: make(chan struct{}, 1)}
	state, desc, err := p.start(ctx)
	if err != nil {
		return nil, pluginwire.Descriptor{}, err
	}
	p.vm = state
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
	k := v.openLibraries(p.opts)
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

func (v *vm) openLibraries(opts Options) *glua.LTable {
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
		default:
			osLib.RawSet(name, glua.LNil)
		}
	})
	osLib.RawSetString("getenv", L.NewFunction(pluginGetenv(opts.LookupEnv)))

	k := L.NewTable()
	L.SetGlobal("require", L.NewFunction(func(L *glua.LState) int {
		name := L.CheckString(1)
		if name != "kontora" {
			L.RaiseError("require supports only %q; got %q", "kontora", name)
		}
		L.Push(k)
		return 1
	}))
	v.registerBaseModules(k)
	v.registerHostModules(k, opts)
	return k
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

func (v *vm) callOnly(name string, fn glua.LGFunction) *glua.LFunction {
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

func (v *vm) registerHostModules(k *glua.LTable, opts Options) {
	k.RawSetString("http", v.httpModule(opts.HTTPClient))
	k.RawSetString("exec", v.callOnly("k.exec", execCommand(opts.Env, opts.Exec)))
	k.RawSetString("state", v.stateModule(opts.StateDir, opts.MemoryState))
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
	return nil
}

func (p *Plugin) discard() {
	if v := p.vm; v != nil {
		p.vm = nil
		v.L.Close()
	}
}

var errClosed = errors.New("plugin is closed")
