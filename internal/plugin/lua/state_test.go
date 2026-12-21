package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stateTestHost struct {
	fakeLuaHost
	changed func()
}

func (h *stateTestHost) PluginStateChanged() { h.changed() }

func TestStateReplacementLostAcknowledgement(t *testing.T) {
	for _, failure := range []string{"cancel", "directory sync"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := stateFilePath(dir)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lock, err := os.Open(dir)
			require.NoError(t, err)
			defer lock.Close()
			var calls int
			host := &stateTestHost{changed: func() {
				calls++
				data, err := os.ReadFile(path)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"key":1}`, string(data))
				if failure == "cancel" {
					cancel()
				} else {
					assert.NoError(t, lock.Close())
				}
			}}
			if failure == "cancel" {
				opts := Options{StateDir: dir, Host: host}
				_, err = opts.AccessState(ctx, "set", "key", json.RawMessage(`1`), nil)
				require.ErrorIs(t, err, context.Canceled)
				// Cancellation may return before the writer releases the lock.
				writer, err := lockStateDir(t.Context(), dir)
				require.NoError(t, err)
				require.NoError(t, writer.Close())
			} else {
				s := stateData{Values: map[string]json.RawMessage{"key": []byte(`1`)}}
				write, err := s.prepareWrite()
				require.NoError(t, err)
				err = writeState(ctx, lock, path, write, host, nil)
				require.ErrorIs(t, err, os.ErrClosed)
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestStateModulePersistsAcrossLoads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plugin")
	opts := Options{StateDir: dir}
	p := loadHostProbe(t, opts, `
		assert(k.state.get("thread") == nil)
		k.state.delete("missing")
		k.state.set("explicit_nil", nil)
		k.state.set("thread", {ts = "1.1", tags = k.json.array({}), deleted = k.json.null})
		k.state.update("thread", function(thread)
			assert(thread.ts == "1.1")
			thread.ts = "1.2"
			return thread
		end)
		k.state.update("thread", function() end)
	`)
	_, err := hostProbe(t.Context(), t, p, map[string]string{})
	require.NoError(t, err)
	path := filepath.Join(dir, "state.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"explicit_nil":null,"thread":{"ts":"1.2","tags":[],"deleted":null}}`, string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Zero(t, info.Mode().Perm()&0o077)

	reloaded := loadHostProbe(t, opts, `
		local thread = k.state.get("thread")
		assert(k.state.get("explicit_nil") == k.json.null)
		k.state.delete("explicit_nil")
		assert(thread.deleted == k.json.null)
		assert(k.json.encode(thread.tags) == "[]")
		k.state.delete("thread")
		assert(k.state.get("thread") == nil)
		return {summary = thread.ts}
	`)
	got, err := hostProbe(t.Context(), t, reloaded, map[string]string{})
	require.NoError(t, err)
	assert.Equal(t, "1.2", got.Summary)
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(data))
}

func TestStateModuleErrors(t *testing.T) {
	for _, tc := range []struct {
		name, file, body, wantErr string
		wantPath                  bool
	}{
		{"missing value", `{"thread":"stored"}`, `k.state.set("thread")`, "state value is required", false},
		{"function", `{"thread":"stored"}`, `k.state.set("thread", function() end)`, "cannot encode Lua function", false},
		{"cycle", `{"thread":"stored"}`, `local x = {}; x.ref = x; k.state.set("thread", x)`, "cyclic table", false},
		{"integer out of range", `{"thread":"stored"}`, `k.state.set("thread", 9007199254740992)`, "JSON integers must be in", false},
		{"invalid stored number", `{"thread":9007199254740992}`, `k.state.get("thread")`, "JSON integers must be in", true},
		{"update error", `{"thread":"stored"}`, `k.state.update("thread", function() error("callback failed") end)`, "callback failed", false},
		{"update invalid value", `{"thread":"stored"}`, `k.state.update("thread", function() return function() end end)`, "cannot encode Lua function", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.file), 0o600))
			p := loadHostProbe(t, Options{StateDir: dir}, tc.body)
			_, err := hostProbe(t.Context(), t, p, map[string]string{})
			requireTemporaryHostError(t, err, tc.wantErr)
			if tc.wantPath {
				assert.ErrorContains(t, err, path)
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.file, string(data))
		})
	}
}

func TestBugHuntL3PluginStateArchivesCorruption(t *testing.T) {
	for _, tc := range []struct{ name, file, body string }{
		{"empty", "", `k.state.get("thread")`},
		{"truncated", `{"thread":`, `k.state.set("thread", "new")`},
		{"malformed", `{"thread": value}`, `k.state.update("thread", function() error("unexpected update") end)`},
		{"null", `null`, `k.state.get("thread")`},
		{"array", `[]`, `k.state.get("thread")`},
		{"duplicate key", `{"thread":1,"thread":2}`, `k.state.delete("thread")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			prior := path + ".corrupt-prior"
			require.NoError(t, os.WriteFile(prior, []byte("previous contents"), 0o600))
			require.NoError(t, os.WriteFile(path, []byte(tc.file), 0o600))
			p := loadHostProbe(t, Options{StateDir: dir}, tc.body)
			_, err := hostProbe(t.Context(), t, p, map[string]string{})
			requireTemporaryHostError(t, err, "original preserved at")
			require.ErrorContains(t, err, path)
			require.NoFileExists(t, path)
			backups, globErr := filepath.Glob(path + ".corrupt-*")
			require.NoError(t, globErr)
			require.Len(t, backups, 2)
			for _, backup := range backups {
				data, readErr := os.ReadFile(backup)
				require.NoError(t, readErr)
				if backup == prior {
					require.Equal(t, "previous contents", string(data))
				} else {
					require.ErrorContains(t, err, backup)
					require.Equal(t, tc.file, string(data))
				}
			}

			p = loadHostProbe(t, Options{StateDir: dir}, `
				assert(k.state.get("thread") == nil)
				k.state.update("thread", function(current)
					assert(current == nil)
					return "recovered"
				end)
				assert(k.state.get("thread") == "recovered")
			`)
			_, err = hostProbe(t.Context(), t, p, map[string]string{})
			require.NoError(t, err)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.JSONEq(t, `{"thread":"recovered"}`, string(data))
		})
	}
}

func TestBugHuntL3PluginStateLeavesNonRegularFileAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	require.NoError(t, os.Mkdir(path, 0o700))
	p := loadHostProbe(t, Options{StateDir: dir}, `k.state.set("thread", "new")`)
	_, err := hostProbe(t.Context(), t, p, map[string]string{})
	requireTemporaryHostError(t, err, "state file must be a regular file")
	require.DirExists(t, path)
	backups, err := filepath.Glob(path + ".corrupt-*")
	require.NoError(t, err)
	require.Empty(t, backups)
}

func TestStateModuleWriteErrorIncludesPath(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "broken")
	require.NoError(t, os.Symlink("missing/deeper", dir))
	p := loadHostProbe(t, Options{StateDir: dir}, `k.state.set("thread", "new")`)
	_, err := hostProbe(t.Context(), t, p, map[string]string{})
	requireTemporaryHostError(t, err, fmt.Sprintf("write state file %q", filepath.Join(dir, "state.json")))
}

func TestStateModuleConcurrentRuntimes(t *testing.T) {
	root := t.TempDir()
	base, alias := filepath.Join(root, "base"), filepath.Join(root, "alias")
	require.NoError(t, os.Mkdir(base, 0o700))
	require.NoError(t, os.Symlink("base", alias))
	dir := filepath.Join(base, "plugin")
	const body = `
		k.state.set(input.ticket_id, true)
		k.state.update("tickets", function(tickets)
			tickets = tickets or {}
			tickets[input.ticket_id] = true
			return tickets
		end)
	`
	first := loadHostProbe(t, Options{StateDir: dir}, body)
	second := loadHostProbe(t, Options{StateDir: filepath.Join(alias, "plugin")}, body)
	for i, p := range []*Plugin{first, second} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			for j := range 12 {
				key := fmt.Sprintf("%d/%d", i, j)
				_, err := p.Probe(t.Context(), ProbeInput{Mode: "test", TicketID: key})
				require.NoError(t, err)
			}
		})
	}
	t.Cleanup(func() {
		s, err := readState(context.Background(), filepath.Join(dir, "state.json"))
		require.NoError(t, err)
		assert.Len(t, s.Values, 25)
		var tickets map[string]bool
		require.NoError(t, json.Unmarshal(s.Values["tickets"], &tickets))
		assert.Len(t, tickets, 24)
	})
}

func TestStateModuleFollowsFileSymlink(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, os.Mkdir("plugin", 0o700))
	path := filepath.Join("plugin", "state.json")
	target := filepath.Join("..", "other", "state.json")
	require.NoError(t, os.Symlink(target, path))
	opts := Options{StateDir: "plugin"}
	reader := loadHostProbe(t, opts, `
		assert(k.state.get("thread") == nil)
		k.state.delete("thread")
	`)
	_, err := hostProbe(t.Context(), t, reader, map[string]string{})
	require.NoError(t, err)
	assert.NoDirExists(t, "other")

	writer := loadHostProbe(t, opts, `k.state.set("thread", "new")`)
	_, err = hostProbe(t.Context(), t, writer, map[string]string{})
	require.NoError(t, err)
	link, err := os.Readlink(path)
	require.NoError(t, err)
	assert.Equal(t, target, link)
	data, err := os.ReadFile(filepath.Join("other", "state.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"thread":"new"}`, string(data))
}

func TestStateModuleDeadlineWaitingForFile(t *testing.T) {
	root := t.TempDir()
	dir, dirLink, fileLink := filepath.Join(root, "state"), filepath.Join(root, "dirlink"), filepath.Join(root, "filelink")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.Symlink("state", dirLink))
	require.NoError(t, os.Mkdir(fileLink, 0o700))
	require.NoError(t, os.Symlink("../state/state.json", filepath.Join(fileLink, "state.json")))
	lock, err := os.Open(dir)
	require.NoError(t, err)
	defer lock.Close()
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

	for _, alias := range []string{dirLink, fileLink, filepath.Join(root, "STATE")} {
		t.Run(filepath.Base(alias), func(t *testing.T) {
			if _, err := os.Stat(alias); os.IsNotExist(err) {
				t.Skip("filesystem is case-sensitive")
			}
			p := loadHostProbe(t, Options{StateDir: alias}, `k.state.set("thread", "new")`)
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			_, err := hostProbe(ctx, t, p, map[string]string{})
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.NoFileExists(t, filepath.Join(dir, "state.json"))
		})
	}
}
