package lua

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	glua "github.com/yuin/gopher-lua"
)

type stateStore func(ctx context.Context, op, key string, data, previous json.RawMessage) (json.RawMessage, error)

func (v *vm) stateModule(opts *Options) *glua.LTable {
	access := opts.State
	location := "memory state"
	if access == nil {
		access = opts.AccessState
		if opts.MemoryState == nil && opts.StateDir != "" {
			location = fmt.Sprintf("state file %q", stateFilePath(opts.StateDir))
		}
	}
	stateKey := func(L *glua.LState, prefix bool) string {
		key, ok := L.Get(1).(glua.LString)
		if !ok {
			L.ArgError(1, "state key must be a string")
		}
		// Check before the worker encodes the request. JSON would replace invalid UTF-8 bytes.
		if opts.StateVersion > 0 && (!prefix || key != "") {
			if err := checkStateKey(string(key)); err != nil {
				L.ArgError(1, err.Error())
			}
		}
		return string(key)
	}
	mod := v.L.NewTable()
	mod.RawSetString("batch", v.callOnly("k.state.batch", func(L *glua.LState) int {
		if opts.StateVersion <= 0 || L.GetTop() != 1 {
			L.RaiseError("k.state.batch requires a positive state_version and one array of operations")
		}
		changes := L.CheckTable(1)
		if changes.Len() > maxBatchOps {
			L.RaiseError("state batch exceeds %d operations", maxBatchOps)
		}
		if changes.Len() == 0 && checkArray(changes, 0) == nil {
			changes = v.json.markArray(L.NewTable())
		}
		data := v.encodeStateValue(L, changes, "batch")
		if len(data) > maxBatchBytes {
			L.RaiseError("state batch exceeds %d bytes", maxBatchBytes)
		}
		markCommandEffect(L.Context())
		if _, err := access(L.Context(), "batch", "", data, nil); err != nil {
			L.RaiseError("k.state.batch: %s", err)
		}
		return 0
	}))
	for _, op := range []string{"get", "set", "delete", "scan"} {
		mod.RawSetString(op, v.callOnly("k.state."+op, func(L *glua.LState) int {
			if op == "scan" && (opts.StateVersion <= 0 || L.GetTop() != 1) {
				L.RaiseError("k.state.scan requires a positive state_version and one prefix")
			}
			key := stateKey(L, op == "scan")
			ctx := L.Context()
			var data json.RawMessage
			if op == "set" {
				if L.GetTop() < 2 {
					L.ArgError(2, "state value is required")
				}
				data = v.encodeStateValue(L, L.Get(2), op)
			}
			if op == "set" || op == "delete" {
				markCommandEffect(ctx)
			}
			value, err := access(ctx, op, key, data, nil)
			if err != nil {
				L.RaiseError("k.state.%s: %s", op, err)
			}
			if op != "get" && op != "scan" {
				return 0
			}
			L.Push(v.decodeStateValue(L, value, location, op))
			return 1
		}))
	}
	mod.RawSetString("update", v.callOnly("k.state.update", func(L *glua.LState) int {
		return v.updateState(L, access, location, stateKey(L, false), L.CheckFunction(2))
	}))
	return mod
}

func (v *vm) encodeStateValue(state *glua.LState, value glua.LValue, op string) json.RawMessage {
	data, err := v.json.encode(state.Context(), value)
	if err != nil {
		state.RaiseError("k.state.%s: %s", op, err)
	}
	var check any
	if err := jsonv2.Unmarshal(data, &check, decodeLuaNumbers); err != nil {
		state.RaiseError("k.state.%s: %s", op, err)
	}
	return data
}

func (v *vm) decodeStateValue(state *glua.LState, data json.RawMessage, location, op string) glua.LValue {
	if data == nil {
		return glua.LNil
	}
	depth := jsonDepth
	if op == "scan" {
		// The result array and each entry wrap a value that get can already decode.
		depth += 2
	}
	value, err := unmarshalLuaJSON(data)
	if err != nil {
		state.RaiseError("k.state.%s: decode %s: %s", op, location, err)
	}
	decoded, err := v.json.fromGo(state.Context(), value, depth)
	if err != nil {
		state.RaiseError("k.state.%s: decode %s: %s", op, location, err)
	}
	return decoded
}

var (
	// ErrStateChanged must survive the package worker round trip so the Lua
	// updater can retry with the current value, without holding a lock across Lua.
	ErrStateChanged = errors.New("state changed during update")
	errCorruptState = errors.New("corrupt plugin state")
)

// The callback runs without the state lock. Retry if another writer changed the key.
func (v *vm) updateState(state *glua.LState, access stateStore, location, key string, update *glua.LFunction) int {
	ctx := state.Context()
	var err error
	for range 8 {
		var previous json.RawMessage
		previous, err = access(ctx, "get", key, nil, nil)
		if err != nil {
			break
		}
		state.Push(update)
		state.Push(v.decodeStateValue(state, previous, location, "update"))
		state.Call(1, 1)
		value := state.Get(-1)
		state.Pop(1)
		if value == glua.LNil {
			return 0
		}
		data := v.encodeStateValue(state, value, "update")
		markCommandEffect(ctx)
		_, err = access(ctx, "update", key, data, previous)
		if !errors.Is(err, ErrStateChanged) {
			break
		}
	}
	if err != nil {
		state.RaiseError("k.state.update: %s", err)
	}
	return 0
}

// Lock the directory because rename replaces the state file's inode.
func lockStateDir(ctx context.Context, dir string) (*os.File, error) {
	file, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return file, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
			timer.Stop()
		default:
			_ = file.Close()
			return nil, err
		}
	}
	_ = file.Close()
	return nil, ctx.Err()
}

func stateFilePath(dir string) string {
	if !os.IsPathSeparator(dir[len(dir)-1]) {
		dir += string(filepath.Separator)
	}
	return dir + "state.json"
}

type stateObserver interface{ PluginStateChanged() }

// The daemon checks the active version and commits the first rename under
// its publication lock. Never hold that lock during file preparation or sync.
type stateInitializer interface {
	InitializePluginState(ctx context.Context, version int, commit func() error) error
}

func (o Options) stateAccess(ctx context.Context, r stateOperation, observer stateObserver) (json.RawMessage, error) {
	if o.StateDir == "" {
		return nil, errors.New("state directory is not configured")
	}
	type outcome struct {
		value   json.RawMessage
		err     error
		failure any
	}
	done := make(chan outcome, 1)
	if o.FixtureClock != nil {
		o.FixtureClock = new(*o.FixtureClock)
	}
	// The worker holds the state lock even if cancellation has released the VM.
	go func() {
		var result outcome
		defer func() {
			result.failure = recover()
			done <- result
		}()
		result.value, result.err = o.stateTransaction(ctx, r, observer)
	}()
	select {
	case result := <-done:
		if result.failure != nil {
			panic(result.failure)
		}
		return result.value, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (o Options) stateTransaction(ctx context.Context, r stateOperation, observer stateObserver) (json.RawMessage, error) {
	path := stateFilePath(o.StateDir)
	target, err := resolveStateFile(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("resolve state file %q: %w", path, err)
	}
	dir, _ := filepath.Split(target)
	if dir == "" {
		dir = "."
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.op == "get" || r.op == "scan" {
		s, err := readState(ctx, target)
		if err == nil {
			if err := s.checkVersion(o.StateVersion); err != nil {
				return nil, err
			}
			value, _, err := s.run(r, o.stateNow())
			return value, err
		}
		if o.StateVersion > 0 || !errors.Is(err, errCorruptState) {
			return nil, fmt.Errorf("read state file %q: %w", target, err)
		}
		// Re-read with the lock held before archiving: another call may have repaired it.
	} else if r.op != "delete" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("write state file %q: %w", target, err)
		}
	}
	lock, err := lockStateDir(ctx, dir)
	if (r.op == "get" || r.op == "delete") && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock state directory for %q: %w", target, err)
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := readState(ctx, target)
	if err != nil {
		readErr := fmt.Errorf("read state file %q: %w", target, err)
		if o.StateVersion > 0 || !errors.Is(err, errCorruptState) {
			return nil, readErr
		}
		backup, archiveErr := archiveState(ctx, lock, target)
		if backup != "" {
			readErr = fmt.Errorf("%w; original preserved at %q", readErr, backup)
		}
		// Report the corruption to this caller rather than silently using empty state.
		return nil, errors.Join(readErr, archiveErr)
	}
	if err := s.checkVersion(o.StateVersion); err != nil {
		return nil, err
	}
	var firstVersion *int
	if s.Values == nil {
		firstVersion = &o.StateVersion
	}
	s.Version = o.StateVersion
	value, changed, err := s.run(r, o.stateNow())
	if err != nil || !changed {
		return value, err
	}
	write, err := s.prepareWrite()
	if err != nil {
		return nil, err
	}
	if err := writeState(ctx, lock, target, write, observer, firstVersion); err != nil {
		return nil, fmt.Errorf("write state file %q: %w", target, err)
	}
	return nil, nil
}

// Follow the final symlink so rename replaces its target, not the link.
func resolveStateFile(ctx context.Context, path string) (string, error) {
	for range 40 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		link, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(link) {
			dir, _ := filepath.Split(path)
			link = dir + link
		}
		path = link
	}
	return "", syscall.ELOOP
}

func readState(ctx context.Context, path string) (stateData, error) {
	var s stateData
	if err := ctx.Err(); err != nil {
		return s, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, errors.New("state file must be a regular file")
	}
	dec := jsontext.NewDecoder(contextReader{ctx, file})
	s.size = info.Size()
	if dec.PeekKind() == '[' {
		err := s.decodeVersioned(dec)
		return s, err
	}
	err = jsonv2.UnmarshalDecode(dec, &s.Values)
	if err == nil {
		_, err = dec.ReadToken()
		if err == nil || s.Values == nil {
			return s, fmt.Errorf("%w: expected one state document", errCorruptState)
		}
		if errors.Is(err, io.EOF) {
			return s, nil
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return s, ctxErr
	}
	_, syntax := errors.AsType[*jsontext.SyntacticError](err)
	_, semantic := errors.AsType[*jsonv2.SemanticError](err)
	if syntax || semantic || errors.Is(err, io.EOF) {
		return s, fmt.Errorf("%w: %w", errCorruptState, err)
	}
	return s, err
}

func (s *stateData) decodeVersioned(dec *jsontext.Decoder) error {
	if s.size > maxStateBytes {
		return fmt.Errorf("state exceeds %d bytes", maxStateBytes)
	}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	// Keep the legacy repair for an empty array. A newer envelope must stay in place.
	if dec.PeekKind() == ']' {
		return errCorruptState
	}
	if err := jsonv2.UnmarshalDecode(dec, s, jsonv2.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("invalid versioned state: %w", err)
	}
	if end, err := dec.ReadToken(); err != nil || end.Kind() != ']' {
		return errors.New("invalid versioned state envelope")
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) || s.Version <= 0 || s.Version > maxLuaInteger || s.Values == nil {
		return errors.New("invalid versioned state")
	}
	for key, deadline := range s.Expires {
		if _, ok := s.Values[key]; !ok || deadline.IsZero() {
			return errors.New("invalid state expiry")
		}
	}
	return s.checkQuotas()
}

func archiveState(ctx context.Context, dir *os.File, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	reserve, err := os.CreateTemp(dir.Name(), "state.json.corrupt-*")
	if err != nil {
		return "", fmt.Errorf("reserve corrupt state backup: %w", err)
	}
	backup := reserve.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(backup)
		}
	}()
	if err := reserve.Close(); err != nil {
		return "", fmt.Errorf("close corrupt state backup: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(path, backup); err != nil {
		return "", fmt.Errorf("archive corrupt state at %q: %w", backup, err)
	}
	cleanup = false
	if err := dir.Sync(); err != nil {
		return backup, fmt.Errorf("sync state directory after archiving corrupt state: %w", err)
	}
	return backup, nil
}

func (s stateData) prepareWrite() (func(io.Writer) error, error) {
	if s.Version == 0 {
		return func(w io.Writer) error {
			return jsonv2.MarshalWrite(w, s.Values, jsonv2.Deterministic(true), jsontext.WithIndent("  "))
		}, nil
	}
	encoded, err := s.encodeVersioned()
	if err != nil {
		return nil, err
	}
	return func(w io.Writer) error {
		_, err := w.Write(encoded)
		return err
	}, nil
}

func writeState(ctx context.Context, dir *os.File, path string, write func(io.Writer) error, observer stateObserver, firstVersion *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir.Name(), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = write(file)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	commit := func() error { return os.Rename(file.Name(), path) }
	if host, ok := observer.(stateInitializer); ok && firstVersion != nil {
		err = host.InitializePluginState(ctx, *firstVersion, commit)
	} else {
		err = commit()
	}
	if err != nil {
		return err
	}
	// Readers see the replacement even if the caller has left or the directory sync fails.
	if observer != nil {
		observer.PluginStateChanged()
	}
	if err := dir.Sync(); err != nil {
		return err
	}
	return ctx.Err()
}
