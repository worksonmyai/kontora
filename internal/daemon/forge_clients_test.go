package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/cli/tui"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestForgeClients(t *testing.T) {
	if addr := os.Getenv("KONTORA_TEST_FORGE_TUI"); addr != "" {
		require.True(t, strings.HasPrefix(addr, "http://127.0.0.1:"))
		require.NoError(t, tui.RunRemote(remote.New(addr, "fixture")))
		return
	}
	clients := []string{"cli", "tui"}
	if os.Getenv("KONTORA_TEST_BROWSER") == "1" {
		clients = append(clients, "desktop", "phone")
	}
	for _, client := range clients {
		t.Run(client, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-forge"
			sha := eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.RequestURI != "/checks/"+sha {
					t.Errorf("unexpected provider request: %s %s", r.Method, r.RequestURI)
					http.NotFound(w, r)
					return
				}
				status := "failed"
				if calls.Add(1) > 1 {
					status = "passed"
				}
				fmt.Fprintf(w, `{"name":"compile","status":%q,"url":"https://example.org/build/1"}`, status)
			}))
			defer provider.Close()
			installForgeCI(t, h, provider.URL)
			// Simulate an existing board that predates installation of the package.
			history := fmt.Sprintf("history:\n  - stage: step1\n    run_outcome: complete\n    outputs:\n      ci: [{name: compile, status: failed, sha: %q, url: 'https://example.org/build/1'}]\n", sha)
			raw := strings.Replace(h.taskMD(id, "open", "one-stage"), "created:", history+"created:", 1)
			path := h.writeTicket(id+".md", raw)
			addr := forgeBoard(t, h)
			api := remote.New(addr, "fixture")
			_, err := remote.New(addr, "").PluginCatalog(id)
			require.Error(t, err)
			var result bytes.Buffer
			run := func(key string) string {
				t.Helper()
				result.Reset()
				opts := cli.PluginRunOptions{Ticket: id, RequestID: key}
				require.NoError(t, cli.RunPlugin(api, "forge/refresh", opts, &result, &result), result.String())
				return result.String()
			}
			require.Contains(t, run("seed"), "compile failed "+sha)
			switch client {
			case "cli":
				first := run("refresh")
				require.Contains(t, first, "compile passed "+sha)
				require.Equal(t, first, run("refresh"))
			case "tui":
				forgeTerminal(t, addr, sha)
			default:
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				out, err := exec.CommandContext(ctx, "node", "../web/testdata/forge_browser.mjs", addr, client, sha).CombinedOutput()
				require.NoError(t, err, string(out))
			}
			require.EqualValues(t, 2, calls.Load(), "only the seed and explicit refresh may contact the provider")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, raw, string(after))
		})
	}
}

func forgeBoard(t *testing.T, h *testHarness) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data, err := yaml.Marshal(h.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	d := h.newDaemon(cfg, WithLoadedPlugins(plugins))
	runDaemonWithTimeout(t, d, 90*time.Second)
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "fixture", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return "http://" + srv.Addr()
}

func forgeTerminal(t *testing.T, addr, sha string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestForgeClients$")
	cmd.Env = []string{"KONTORA_TEST_FORGE_TUI=" + addr, "TERM=xterm-256color", "HOME=" + t.TempDir()}
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 240})
	require.NoError(t, err)
	defer terminal.Close()
	steps := []struct{ text, key string }{{"Test ticket tst-forge", "x"}, {"forge/refresh", "\r"}, {"y run", "y"}, {"compile passed " + sha, "\x03"}}
	var output strings.Builder
	buf := make([]byte, 8192)
	for {
		n, err := terminal.Read(buf)
		output.Write(buf[:n])
		if err != nil {
			break
		}
		if len(steps) > 0 && strings.Contains(ansi.Strip(output.String()), steps[0].text) {
			_, err := terminal.WriteString(steps[0].key)
			require.NoError(t, err)
			steps = steps[1:]
			output.Reset()
		}
	}
	require.NoError(t, cmd.Wait(), ansi.Strip(output.String()))
	require.Empty(t, steps, ansi.Strip(output.String()))
}
