package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/watcher"
)

func writeDevFile(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

func TestPluginDevFixtureBoard(t *testing.T) {
	live, scratch := t.TempDir(), t.TempDir()
	writeDevFile(t, live, "config.yaml", "not a board: [")
	writeDevFile(t, live, "ci-1.md", "live ticket")
	t.Setenv("KONTORA_CONFIG", filepath.Join(live, "config.yaml"))
	t.Setenv("KONTORA_TICKETS_DIR", live)
	t.Setenv("TICKETS_DIR", live)
	t.Setenv("KONTORA_TOKEN", "live-token")
	t.Setenv("KONTORA_URL", "http://127.0.0.1:1")
	dir := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	writeDevFile(t, dir, "plugin.lua", `local k = require('kontora')
return k.plugin{name='offline',api_version=2,required_features={'providers'},
 permissions={'tickets.read','provider.http:ci','provider.exec:inspect','state.read','state.write',
 'env:KONTORA_CONFIG','env:KONTORA_TICKETS_DIR','env:TICKETS_DIR','env:KONTORA_URL','credential:KONTORA_TOKEN'},
 doctor=function()
  for _, name in ipairs({'KONTORA_CONFIG','KONTORA_TICKETS_DIR','TICKETS_DIR','KONTORA_URL'}) do assert(os.getenv(name) == nil) end
  assert(k.credentials.get('KONTORA_TOKEN') == 'fixture-token')
  assert(k.tickets.get('ci-1').title == 'fixture ticket')
  assert(k.exec{profile='inspect',args={'--version'}}.stdout == 'v1')
  assert(k.state.get('result') == nil)
  k.state.set('result', k.http.request{provider='ci',path='/checks'}.body)
  return {}
 end,
 views={{id='report',label='Report',kind='ticket_panel',render=function(i)
  return {components={{type='table',columns={'Ticket','Check'},rows={{i.tickets[1].id,k.state.get('result')}}}}}
 end}}}`)
	const fixtureData = `{"version":2,"env":{"KONTORA_TOKEN":"fixture-token"},
 "grants":["tickets.read","provider.http:ci","provider.exec:inspect","state.read","state.write",
 "env:KONTORA_CONFIG","env:KONTORA_TICKETS_DIR","env:TICKETS_DIR","env:KONTORA_URL","credential:KONTORA_TOKEN"],
 "steps":[{"method":"doctor","expect":[
  {"op":"tickets.get","request":{"id":"ci-1"},"result":{"title":"fixture ticket"}},
  {"op":"exec","request":{"profile":"inspect","args":["--version"]},"result":{"code":0,"stdout":"v1","stderr":""}},
  {"op":"http.request","request":{"provider":"ci","path":"/checks","method":"GET","headers":{},"body":""},"result":{"status":200,"headers":{},"body":"checks passed"}}
 ]},{"method":"view","input":{"tickets":[{"id":"ci-1","title":"<script>"}]}}]}`
	writeDevFile(t, dir, "tests/a.json", fixtureData)
	writeDevFile(t, dir, "tests/nested/b.json", fixtureData)
	page, err := renderDevPackage(t.Context(), dir)
	require.NoError(t, err)
	for _, want := range []string{"tests/nested/b.json", "offline/report", "&lt;script&gt;", "<td>ci-1</td>", "<td>checks passed</td>", "http.request", "tickets.get"} {
		require.Contains(t, string(page), want)
	}
	for _, private := range []string{"<script>", "fixture-token", "live-token", "live ticket", live, scratch} {
		require.NotContains(t, string(page), private)
	}
	files, err := os.ReadDir(scratch)
	require.NoError(t, err)
	require.Empty(t, files)
	ticket, err := os.ReadFile(filepath.Join(live, "ci-1.md"))
	require.NoError(t, err)
	require.Equal(t, "live ticket", string(ticket))
}

func TestPluginDevForgeCI(t *testing.T) {
	page, err := renderDevPackage(t.Context(), "../../docs/examples/plugins/forge-ci")
	require.NoError(t, err)
	require.Contains(t, string(page), "compile failed 0123456789abcdef")
	require.Contains(t, string(page), "No components")
	require.Contains(t, string(page), "Expected error")
}

func TestPluginDevRejectsScratchInPackage(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, dir, "plugin.lua", `return {}`)
	link := filepath.Join(t.TempDir(), "tmp")
	require.NoError(t, os.Symlink(dir, link))
	sub := filepath.Join(dir, "tests")
	require.NoError(t, os.Mkdir(sub, 0o700))
	t.Chdir(sub)
	for _, tmp := range []string{link, "."} {
		t.Setenv("TMPDIR", tmp)
		err := DevPlugin(t.Context(), io.Discard, dir)
		require.ErrorContains(t, err, "set TMPDIR outside the plugin package")
	}
}

func TestPluginDevRestoresLostWatch(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, dir, "lib/message.lua", `return "hello"`)
	w, err := watcher.NewBatch(time.Millisecond, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, w.Close()) })
	dirs := make(map[string]os.FileInfo)
	lib := filepath.Join(dir, "lib")
	for _, want := range []bool{true, false, true} {
		changed, err := watchDevPackage(w, dir, dirs)
		require.NoError(t, err)
		require.Equal(t, want, changed)
		require.Contains(t, w.Dirs(), lib)
		if !changed {
			require.NoError(t, w.Remove(lib))
		}
	}
}

type devOutput chan string

func (out devOutput) Write(p []byte) (int, error) {
	select {
	case out <- string(p):
	default:
	}
	return len(p), nil
}

func TestPluginDevReload(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, dir, "plugin.lua", `local k = require('kontora')
local message = require('message')
return k.plugin{name='preview',api_version=2,permissions={'tickets.read'},views={{
 id='example',label='Example',kind='page',render=function(i)
 return {components={{type='text',text=message..' '..i.tickets[1].id}}} end}}}`)
	pin := func(text string) {
		t.Helper()
		writeDevFile(t, dir, "dependencies.json", fmt.Sprintf(`{"libraries":{"lib/message.lua":{"path":"deps/pkg/message.lua","sha256":"%x"}}}`, sha256.Sum256([]byte(text))))
	}
	const first, second = `return "first"`, `return "second"`
	writeDevFile(t, dir, "deps/pkg/message.lua", first)
	pin(first)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out, done := make(devOutput, 8), make(chan error, 1)
	go func() { done <- DevPlugin(ctx, out, dir) }()
	var url string
	select {
	case line := <-out:
		url = strings.TrimSpace(strings.TrimPrefix(line, "Plugin preview: "))
	case err := <-done:
		t.Fatalf("preview exited early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("preview did not start")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("preview did not stop")
		}
	})
	require.Regexp(t, `^http://127\.0\.0\.1:[0-9]+/$`, url)
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	for _, tc := range []struct {
		method, host, path string
		code               int
	}{
		{"GET", "other.invalid", "", 404}, {"GET", "", "plugin.lua", 404}, {"POST", "", "", 405},
	} {
		req, err := http.NewRequestWithContext(ctx, tc.method, url+tc.path, nil)
		require.NoError(t, err)
		if tc.host != "" {
			req.Host = tc.host
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, tc.code, resp.StatusCode)
	}
	check := func(want string, rejected bool) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			resp, err := client.Get(url)
			require.NoError(c, err)
			defer resp.Body.Close()
			require.Equal(c, 200, resp.StatusCode)
			require.Equal(c, "no-store", resp.Header.Get("Cache-Control"))
			require.Contains(c, resp.Header.Get("Content-Security-Policy"), "default-src 'none'")
			body, err := io.ReadAll(resp.Body)
			require.NoError(c, err)
			require.Contains(c, string(body), want)
			require.Equal(c, rejected, strings.Contains(string(body), "Reload rejected"))
		}, 6*time.Second, 40*time.Millisecond)
	}
	check("first demo-1", false)
	writeDevFile(t, dir, "deps/pkg/message.lua", second)
	check("first demo-1", true)
	pin(second)
	check("second demo-1", false)
	writeDevFile(t, dir, "tests/nested/view.json", `{`)
	check("second demo-1", true)
	writeDevFile(t, dir, "tests/nested/view.json", `{"version":2,"grants":["tickets.read"],"steps":[{"method":"view","input":{"tickets":[{"id":"fixed-1"}]}}]}`)
	check("second fixed-1", false)
	require.NoDirExists(t, filepath.Join(dir, "lib"))
}
