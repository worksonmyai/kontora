package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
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
	mod := v.L.NewTable()
	for _, op := range []string{"get", "set", "delete"} {
		mod.RawSetString(op, v.callOnly("k.state."+op, func(L *glua.LState) int {
			key, ok := L.Get(1).(glua.LString)
			if !ok {
				L.ArgError(1, "state key must be a string")
			}
			ctx := L.Context()
			var data json.RawMessage
			if op == "set" {
				if L.GetTop() < 2 {
					L.ArgError(2, "state value is required")
				}
				data = v.encodeStateValue(L, L.Get(2), op)
			}
			value, err := access(ctx, op, string(key), data, nil)
			if err != nil {
				L.RaiseError("k.state.%s: %s", op, err)
			}
			if op != "get" {
				return 0
			}
			L.Push(v.decodeStateValue(L, value, location, op))
			return 1
		}))
	}
	mod.RawSetString("update", v.callOnly("k.state.update", func(L *glua.LState) int {
		key, ok := L.Get(1).(glua.LString)
		if !ok {
			L.ArgError(1, "state key must be a string")
		}
		return v.updateState(L, access, location, string(key), L.CheckFunction(2))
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
	decoded, err := v.json.decode(state.Context(), data)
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

func stateAccess(ctx context.Context, dir, op, key string, data, previous json.RawMessage, observer stateObserver) (json.RawMessage, error) {
	if dir == "" {
		return nil, errors.New("state directory is not configured")
	}
	type outcome struct {
		value   json.RawMessage
		err     error
		failure any
	}
	done := make(chan outcome, 1)
	// The worker holds the state lock even if cancellation has released the VM.
	go func() {
		var result outcome
		defer func() {
			result.failure = recover()
			done <- result
		}()
		result.value, result.err = stateTransaction(ctx, stateFilePath(dir), op, key, data, previous, observer)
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

func stateTransaction(ctx context.Context, path, op, key string, data, previous json.RawMessage, observer stateObserver) (json.RawMessage, error) {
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
	if op == "get" {
		values, err := readState(ctx, target)
		if err == nil {
			return values[key], nil
		}
		if !errors.Is(err, errCorruptState) {
			return nil, fmt.Errorf("read state file %q: %w", target, err)
		}
		// Re-read with the lock held before archiving: another call may have repaired it.
	} else if op != "delete" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("write state file %q: %w", target, err)
		}
	}
	lock, err := lockStateDir(ctx, dir)
	if (op == "get" || op == "delete") && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock state directory for %q: %w", target, err)
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values, err := readState(ctx, target)
	if err != nil {
		readErr := fmt.Errorf("read state file %q: %w", target, err)
		if !errors.Is(err, errCorruptState) {
			return nil, readErr
		}
		backup, archiveErr := archiveState(ctx, lock, target)
		if backup != "" {
			readErr = fmt.Errorf("%w; original preserved at %q", readErr, backup)
		}
		// Report the corruption to this caller rather than silently using empty state.
		return nil, errors.Join(readErr, archiveErr)
	}
	switch op {
	case "get":
		return values[key], nil
	case "update":
		if !bytes.Equal(values[key], previous) {
			return nil, ErrStateChanged
		}
		fallthrough
	case "set":
		values[key] = data
	case "delete":
		if _, ok := values[key]; !ok {
			return nil, nil
		}
		delete(values, key)
	}
	if err := writeState(ctx, lock, target, values, observer); err != nil {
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

func readState(ctx context.Context, path string) (map[string]json.RawMessage, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]json.RawMessage), nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("state file must be a regular file")
	}
	var values map[string]json.RawMessage
	err = jsonv2.UnmarshalRead(contextReader{ctx, file}, &values)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		_, syntax := errors.AsType[*jsontext.SyntacticError](err)
		_, semantic := errors.AsType[*jsonv2.SemanticError](err)
		if syntax || semantic {
			return nil, fmt.Errorf("%w: %w", errCorruptState, err)
		}
		return nil, err
	}
	if values == nil {
		return nil, fmt.Errorf("%w: state file must contain a JSON object", errCorruptState)
	}
	return values, nil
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

func writeState(ctx context.Context, dir *os.File, path string, values map[string]json.RawMessage, observer stateObserver) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir.Name(), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = jsonv2.MarshalWrite(file, values, jsonv2.Deterministic(true), jsontext.WithIndent("  "))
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
	if err := os.Rename(file.Name(), path); err != nil {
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
