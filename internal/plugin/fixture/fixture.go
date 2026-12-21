// Package fixture scripts the Lua hosts for offline plugin callbacks.
package fixture

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"syscall"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const maxSize = 4 << 20

type Fixture struct {
	Input      json.RawMessage
	PluginWith json.RawMessage
	With       json.RawMessage

	version int
	env     map[string]string
	state   *lua.MemoryState

	mu     sync.Mutex
	expect []expectation
	offset int
	next   int
	failed error
}

type envelope struct {
	Version    int             `json:"version"`
	Input      json.RawMessage `json:"input"`
	PluginWith json.RawMessage `json:"plugin_with"`
	With       json.RawMessage `json:"with"`
	State      json.RawMessage `json:"state"`
	Env        json.RawMessage `json:"env"`
	Expect     json.RawMessage `json:"expect"`
}

func Load(path string) (*Fixture, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plugin fixture %q: %w", path, err)
	}
	fixture, err := load(data)
	if err != nil {
		return nil, fmt.Errorf("plugin fixture %q: %w", path, err)
	}
	return fixture, nil
}

func readFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("fixture must be a regular file")
	}
	// The path may now point to a pipe. Recheck the opened file without blocking.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("fixture must be a regular file")
	}
	if info.Size() > maxSize {
		return nil, errors.New("fixture exceeds 4 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err == nil && len(data) > maxSize {
		return nil, errors.New("fixture exceeds 4 MiB")
	}
	return data, err
}

func load(data []byte) (*Fixture, error) {
	var input envelope
	if err := jsonv2.Unmarshal(data, &input, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if input.Version != 1 {
		return nil, errors.New("version must be 1")
	}
	return newFixture(input)
}

func newFixture(input envelope) (*Fixture, error) {
	if !hasKind(input.Input, '{') {
		return nil, errors.New("input must be a JSON object")
	}
	for _, field := range []struct {
		name string
		data json.RawMessage
	}{
		{"plugin_with", input.PluginWith}, {"with", input.With}, {"env", input.Env}, {"state", input.State},
	} {
		if field.data != nil && !hasKind(field.data, '{') {
			return nil, fmt.Errorf("%s must be a JSON object", field.name)
		}
	}
	env, err := parseEnv(input.Env)
	if err != nil {
		return nil, err
	}
	var initial map[string]json.RawMessage
	if input.State != nil {
		if err := jsonv2.Unmarshal(input.State, &initial); err != nil {
			return nil, fmt.Errorf("state: %w", err)
		}
	}
	state, err := lua.NewMemoryState(initial)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	expect, err := parseExpectations(input.Expect, input.Version, 0)
	if err != nil {
		return nil, err
	}
	return &Fixture{Input: input.Input, PluginWith: input.PluginWith, With: input.With,
		version: input.Version, env: env, state: state, expect: expect}, nil
}

// Options installs the fixture hosts before the Lua script loads. VM resets reuse the same state and transcript.
func (f *Fixture) Options() lua.Options {
	return lua.Options{
		ProviderHTTP: func(_ context.Context, req pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
			res, err := f.match("http.request", map[string]any{
				"method": req.Method, "provider": req.Provider, "path": req.Path, "headers": req.Headers, "body": string(req.Body),
			})
			r := res.http
			return lua.HTTPResult{Status: r.Status, Headers: r.Headers, Body: []byte(r.Body), BodyError: r.BodyError}, err
		},
		ProviderExec: func(_ context.Context, req pluginwire.ProviderExecRequest) (lua.ExecResult, error) {
			res, err := f.match("exec", req)
			return res.exec, err
		},
		HTTPClient:  &http.Client{Transport: fixtureTransport{f}},
		Host:        fixtureHost{f},
		LookupEnv:   func(key string) string { return f.env[key] },
		Exec:        f.exec,
		MemoryState: f.state,
	}
}

// Check reports the first mismatch even if Lua caught the host error.
func (f *Fixture) Check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed != nil {
		return f.failed
	}
	if f.next < len(f.expect) {
		return fmt.Errorf("fixture expectation %d (%s): not used (%d remaining)", f.next+1, f.expect[f.next].op, len(f.expect)-f.next)
	}
	return nil
}
