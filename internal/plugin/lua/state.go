package lua

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	glua "github.com/yuin/gopher-lua"
)

func (v *vm) stateModule(dir string) *glua.LTable {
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
				var err error
				data, err = v.json.encode(ctx, L.Get(2))
				if err != nil {
					L.RaiseError("k.state.set: %s", err)
				}
				var value any
				if err := jsonv2.Unmarshal(data, &value, decodeLuaNumbers); err != nil {
					L.RaiseError("k.state.set: %s", err)
				}
			}
			value, err := stateAccess(ctx, dir, op, string(key), data)
			if err != nil {
				L.RaiseError("k.state.%s: %s", op, err)
			}
			if op != "get" {
				return 0
			}
			if value == nil {
				L.Push(glua.LNil)
				return 1
			}
			decoded, err := v.json.decode(ctx, value)
			if err != nil {
				L.RaiseError("k.state.get: decode state file %q: %s", stateFilePath(dir), err)
			}
			L.Push(decoded)
			return 1
		}))
	}
	return mod
}

var stateDirs = struct {
	sync.Mutex
	active map[chan struct{}]os.FileInfo
}{active: make(map[chan struct{}]os.FileInfo)}

// Directory identity survives the first write and atomic replacement of state.json.
func lockStateDir(ctx context.Context, dir os.FileInfo) (func(), error) {
	for ctx.Err() == nil {
		stateDirs.Lock()
		var done chan struct{}
		for wait, other := range stateDirs.active {
			if os.SameFile(dir, other) {
				done = wait
				break
			}
		}
		if done == nil {
			done = make(chan struct{})
			stateDirs.active[done] = dir
			stateDirs.Unlock()
			return func() {
				stateDirs.Lock()
				delete(stateDirs.active, done)
				close(done)
				stateDirs.Unlock()
			}, nil
		}
		stateDirs.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return nil, ctx.Err()
}

func stateFilePath(dir string) string {
	if !os.IsPathSeparator(dir[len(dir)-1]) {
		dir += string(filepath.Separator)
	}
	return dir + "state.json"
}

func stateAccess(ctx context.Context, dir, op, key string, data json.RawMessage) (json.RawMessage, error) {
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
		result.value, result.err = stateTransaction(ctx, stateFilePath(dir), op, key, data)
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

func stateTransaction(ctx context.Context, path, op, key string, data json.RawMessage) (json.RawMessage, error) {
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
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if op != "set" {
			return nil, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("write state file %q: %w", target, err)
		}
		info, err = os.Stat(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("read state directory for %q: %w", target, err)
	}
	release, err := lockStateDir(ctx, info)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values, err := readState(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("read state file %q: %w", target, err)
	}
	switch op {
	case "get":
		return values[key], nil
	case "set":
		values[key] = data
	case "delete":
		if _, ok := values[key]; !ok {
			return nil, nil
		}
		delete(values, key)
	}
	if err := writeState(ctx, dir, target, values); err != nil {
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
	if err := jsonv2.UnmarshalRead(contextReader{ctx, file}, &values); err != nil {
		return nil, err
	}
	if values == nil {
		return nil, errors.New("state file must contain a JSON object")
	}
	return values, nil
}

func writeState(ctx context.Context, dir, path string, values map[string]json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = jsonv2.MarshalWrite(file, values, jsonv2.Deterministic(true), jsontext.WithIndent("  "))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
