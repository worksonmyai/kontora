package lua

import (
	"context"
	_ "embed"
	"fmt"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

//go:embed testdata/invalid.lua
var invalidScript string

func TestLoadDescriptor(t *testing.T) {
	_, desc := loadFixture(t, "build.lua", Options{})
	assert.Equal(t, "ci", desc.Name)
	assert.Equal(t, "1", desc.Version)
	assert.Equal(t, []string{"doctor"}, desc.Capabilities)
	assert.Equal(t, []pluginwire.Field{
		{Name: "api_url", Type: "string", Required: true, Doc: "CI endpoint"},
		{Name: "policy", Type: "string", Enum: []string{"pass", "fail"}, Default: "pass"},
		{Name: "timeout", Type: "duration", Default: "5s"},
		{Name: "attempts", Type: "int", Default: int64(3)},
	}, desc.Settings)
	assert.Equal(t, []pluginwire.WaitModeDescriptor{{
		Mode: "build", Ports: []string{"pass", "fail"}, Needs: []string{"commit", "worktree"},
		DefaultPoll: "1m", MinPoll: "15s", Fields: []pluginwire.Field{
			{Name: "job", Type: "string", Required: true},
			{Name: "ignore", Type: "string_list", Default: []string{"nightly", "lint"}},
		},
	}}, desc.WaitModes)
	assert.Equal(t, []pluginwire.ChannelTypeDescriptor{{Type: "post", Secret: true, Fields: []pluginwire.Field{
		{Name: "thread", Type: "bool", Default: false, Sensitive: true},
	}}}, desc.ChannelTypes)
}

func TestDescriptorAPIVersion(t *testing.T) {
	for _, tc := range []struct {
		field string
		want  int
	}{
		{"", 0},
		{"api_version = nil,", 0},
		{"api_version = 1,", 1},
		{"api_version = '1',", -1},
		{"api_version = 0,", -1},
		{"api_version = false,", -1},
	} {
		t.Run(tc.field, func(t *testing.T) {
			source := fmt.Sprintf(`return require('kontora').plugin {name = 'ci', %s}`, tc.field)
			p, desc, err := Load(t.Context(), scriptFS("api.lua", source), "api.lua", Options{})
			if tc.want < 0 {
				require.ErrorIs(t, err, ErrInvalidDescriptor)
				require.ErrorContains(t, err, "api_version must be the Lua number 1 or nil")
				return
			}
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
			require.Equal(t, tc.want, desc.APIVersion)
		})
	}
}

func TestLoadInvalidDescriptor(t *testing.T) {
	for _, tc := range []struct{ mistake, want string }{
		{"name", "plugin name is required"},
		{"slash", `invalid plugin type "ci/build"`},
		{"empty_mode", `invalid plugin type ""`},
		{"duplicate_type", `duplicate plugin type "build"`},
		{"empty_port", "port name is empty"},
		{"duplicate_port", `duplicate port "pass"`},
		{"timeout_port", `wait mode "build": port "timeout" is reserved`},
		{"released_port", `wait mode "build": port "released" is reserved`},
		{"missing_probe", "requires a probe function"},
		{"wrong_deliver", "deliver must be a function; got boolean"},
		{"need", `unknown need "branch"`},
		{"poll", "default_poll must be a positive duration"},
		{"min_poll", "default_poll must be at least min_poll"},
		{"wrong_settings", "settings array keys must be consecutive integers starting at 1"},
		{"setting_name", "setting name is required"},
		{"setting_type", `unsupported field type "number"`},
		{"duplicate_setting", `duplicate setting "job"`},
		{"bad_flag", "required must be a boolean; got string"},
		{"unknown_option", `unknown key "requireds"`},
		{"wrong_enum", "enum is only allowed for a string setting"},
		{"enum_default", "default is not in the enum"},
		{"bad_bool", "default must be a boolean; got number"},
		{"bad_int", "default must be an integer in [-9007199254740991, 9007199254740991]; got 1.5"},
		{"bad_duration", `default must be a duration string such as "30s"`},
		{"bad_list", "default[1] must be a string; got boolean"},
		{"sparse_list", "default array keys must be consecutive integers starting at 1"},
	} {
		t.Run(tc.mistake, func(t *testing.T) {
			source := fmt.Sprintf("local case = %q\n%s", tc.mistake, invalidScript)
			_, _, err := Load(t.Context(), scriptFS("invalid.lua", source), "invalid.lua", Options{Name: "configured-ci"})
			require.ErrorContains(t, err, tc.want)
			assert.Regexp(t, `invalid\.lua:\d+:`, err.Error())
			assert.ErrorContains(t, err, `plugin "configured-ci"`)
		})
	}
}

func TestLoadRestricted(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"os", `os.execute("ignored")`, "attempt to call a non-function"},
		{"io", `io.open("ignored")`, "attempt to index a non-table"},
		{"dofile", `dofile("ignored")`, "attempt to call a non-function"},
		{"loadfile", `loadfile("ignored")`, "attempt to call a non-function"},
		{"require", `require("ignored")`, `require supports only "kontora"; got "ignored"`},
		{"http", `k.http.request {}`, "k.http.request is only available during a call, not during plugin load"},
		{"exec", `k.exec {}`, "k.exec is only available during a call"},
		{"state get", `k.state.get("ignored")`, "k.state.get is only available during a call"},
		{"state set", `k.state.set("ignored", true)`, "k.state.set is only available during a call"},
		{"state delete", `k.state.delete("ignored")`, "k.state.delete is only available during a call"},
		{"log", `k.log.info("ignored")`, "k.log.info is only available during a call"},
		{"print", `print("ignored")`, "print is only available during a call"},
		{"syntax", `local = "ignored"`, "syntax error"},
		{"missing return", `k.plugin {name = "ci"}`, "return the table from k.plugin"},
		{"raised table", `error({message = 'private'})`, "raised table"},
		{"raised null", `error(k.json.null)`, "raised k.json.null"},
		{"deadline", `while true do end`, context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "local k = require('kontora')\n" + tc.code
			start := time.Now()
			_, _, err := Load(t.Context(), scriptFS("restricted.lua", source), "restricted.lua", Options{})
			require.ErrorContains(t, err, tc.want)
			if tc.name == "deadline" {
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Regexp(t, `restricted\.lua:[12]:`, err.Error())
			} else {
				assert.Regexp(t, `restricted\.lua(?: line)?:2[:(]`, err.Error())
			}
			var luaErr *glua.ApiError
			assert.NotErrorAs(t, err, &luaErr)
			assert.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

func TestLoadDeadlineIncludesRead(t *testing.T) {
	path := "slow.lua"
	inRead, resume := make(chan struct{}), make(chan struct{})
	defer close(resume)
	fsys := slowReadFS{FS: scriptFS(path, `return require('kontora').plugin {name = 'ci'}`), inRead: inRead, resume: resume}
	done := make(chan error, 1)
	go func() {
		p, _, err := Load(t.Context(), fsys, path, Options{})
		if p != nil {
			_ = p.Close(t.Context())
		}
		done <- err
	}()
	select {
	case <-inRead:
	case <-time.After(time.Second):
		t.Fatal("load did not enter ReadFile")
	}
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorContains(t, err, path)
	case <-time.After(2 * time.Second):
		t.Fatal("load did not return while ReadFile was blocked")
	}
}

type slowReadFS struct {
	fs.FS
	inRead chan<- struct{}
	resume <-chan struct{}
}

func (s slowReadFS) ReadFile(name string) ([]byte, error) {
	close(s.inRead)
	<-s.resume
	return fs.ReadFile(s.FS, name)
}

func TestLoadLibraries(t *testing.T) {
	source := `
		local k = require('kontora')
		assert(package == nil and debug == nil and io == nil)
		assert(load == nil and loadstring == nil)
		assert(type(string.find) == 'function' and type(table.sort) == 'function')
		assert(type(math.abs) == 'function' and type(coroutine.create) == 'function')
		local allowed = {time=true, date=true, clock=true, difftime=true, getenv=true}
		for name, fn in pairs(os) do
			assert(allowed[name] and type(fn) == 'function', name)
			allowed[name] = nil
		end
		assert(next(allowed) == nil)
		return k.plugin {name = 'ci'}
	`
	p, _, err := Load(t.Context(), scriptFS("libs.lua", source), "libs.lua", Options{})
	require.NoError(t, err)
	require.NoError(t, p.Close(t.Context()))
}

func TestBugHuntL2PluginGetenvPolicy(t *testing.T) {
	t.Setenv("GH_HOST", "github.example")
	t.Setenv("KONTORA_LUA_EMPTY", "")
	for _, key := range []string{"KONTORA_TOKEN", "KONTORA_WEB_TOKEN", "KONTORA_OPERATOR_TOKEN"} {
		t.Setenv(key, "test-placeholder")
	}
	p := loadHostProbe(t, Options{}, `
		assert(os.getenv("GH_HOST") == "github.example")
		assert(os.getenv("KONTORA_LUA_EMPTY") == nil)
		assert(os.getenv("KONTORA_TOKEN") == nil)
		assert(os.getenv("KONTORA_WEB_TOKEN") == nil)
		assert(os.getenv("KONTORA_OPERATOR_TOKEN") == nil)
	`)
	_, err := hostProbe(t.Context(), t, p, map[string]string{})
	require.NoError(t, err)
}

func scriptFS(path, source string) fs.FS {
	return fstest.MapFS{path: &fstest.MapFile{Data: []byte(source)}}
}

func loadFixture(t *testing.T, path string, opts Options) (*Plugin, pluginwire.Descriptor) {
	t.Helper()
	p, desc, err := Load(t.Context(), os.DirFS("testdata"), path, opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	return p, desc
}
