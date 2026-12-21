package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPocketIDBoardHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hosts []string
		want  string
	}{
		{"single DNS hostname", []string{"Board.Example.TEST"}, "board.example.test"},
		{"no hosts", nil, ""},
		{"multiple hosts", []string{"board.example.test", "other.example.test"}, ""},
		{"scheme", []string{"https://board.example.test"}, ""},
		{"port", []string{"board.example.test:443"}, ""},
		{"path", []string{"board.example.test/login"}, ""},
		{"wildcard", []string{"*.example.test"}, ""},
		{"trailing dot", []string{"board.example.test."}, ""},
		{"surrounding spaces", []string{" board.example.test "}, ""},
		{"IPv4", []string{"10.0.0.1"}, ""},
		{"IPv6", []string{"[::1]"}, ""},
		{"legacy IPv4", []string{"0x7f.1"}, ""},
		{"integer IPv4", []string{"0x7f000001"}, ""},
		{"localhost", []string{"LOCALHOST"}, ""},
		{"localhost subdomain", []string{"board.localhost"}, ""},
		{"empty label", []string{"board..test"}, ""},
		{"non-ASCII label", []string{"K.test"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pocketIDBoardHost(config.Web{Enabled: new(true), AllowedHosts: tc.hosts})
			require.Equal(t, tc.want, got)
			if tc.want == "" {
				require.ErrorContains(t, err, "exactly one DNS hostname in web.allowed_hosts")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// The daemon uses the real discovery constructor. Trust just this in-process
// TLS fixture through the default transport; these tests cannot run in parallel.
func pocketIDIssuer(t *testing.T, status int) string {
	t.Helper()
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			http.Error(w, "private-discovery-body", status)
			return
		}
		base := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"jwks_uri": base + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	}))
	t.Cleanup(issuer.Close)
	original := http.DefaultTransport
	http.DefaultTransport = issuer.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = original })
	return issuer.URL
}

func writePocketIDConfig(t *testing.T, issuer string) string {
	t.Helper()
	dir := t.TempDir()
	secret := filepath.Join(dir, "client-secret")
	require.NoError(t, os.WriteFile(secret, []byte("resolved-private-secret\n"), 0o600))
	path := filepath.Join(dir, "pocket-id.yaml")
	data := fmt.Sprintf("issuer_url: %s\nclient_id: inline-private-id\nclient_secret: {file: %q}\n", issuer, secret)
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	return path
}

func markRestrictedPocketIDBoard(t *testing.T, dir string) {
	t.Helper()
	control := filepath.Join(dir, ".kontora")
	require.NoError(t, os.MkdirAll(control, 0o700))
	// The daemon must refuse ordinary access even if control state is corrupt.
	require.NoError(t, os.WriteFile(filepath.Join(control, "authority.json"), []byte("{}"), 0o600))
}

func TestDaemon_PocketIDStartupFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"missing credentials", "Pocket ID config: could not read file"},
		{"disabled web", "enable web.enabled to use Pocket ID"},
		{"missing hostname", "web.allowed_hosts"},
		{"bb embedding", "cannot use Pocket ID with web.bb_origin"},
		{"trusted loopback", "cannot use Pocket ID with web.trust_loopback"},
		{"restricted authority", "cannot use Pocket ID with restricted authority"},
		{"unverifiable authority", "cannot verify Pocket ID board authority"},
		{"discovery failure", "Pocket ID discovery"},
		{"flag overrides configured path", "Pocket ID discovery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Web = config.Web{Enabled: new(true), Host: "127.0.0.1", AllowedHosts: []string{"board.example.test"}}
			path := filepath.Join(t.TempDir(), "not-present.yaml")
			switch tc.name {
			case "disabled web":
				h.cfg.Web.Enabled = new(false)
			case "missing hostname":
				h.cfg.Web.AllowedHosts = nil
			case "bb embedding":
				h.cfg.Web.BBOrigin = "http://127.0.0.1:8888"
			case "trusted loopback":
				h.cfg.Web.TrustLoopback = true
			case "restricted authority":
				markRestrictedPocketIDBoard(t, h.tasksDir)
			case "unverifiable authority":
				require.NoError(t, os.WriteFile(filepath.Join(h.tasksDir, ".kontora"), nil, 0o600))
			case "discovery failure":
				path = writePocketIDConfig(t, pocketIDIssuer(t, http.StatusBadGateway))
			}
			h.cfg.PocketIDConfigPath = path
			var opts []Option
			if tc.name == "flag overrides configured path" {
				opts = append(opts, WithPocketIDConfig(writePocketIDConfig(t, pocketIDIssuer(t, http.StatusBadGateway))))
			}
			d := h.newDaemon(h.cfg, opts...)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := d.Run(ctx)
			require.ErrorContains(t, err, tc.want)
			if tc.name == "restricted authority" {
				require.ErrorIs(t, err, ticket.ErrManaged)
			} else {
				require.NotErrorIs(t, err, ticket.ErrManaged)
				require.NotContains(t, err.Error(), "restricted authority")
			}
			for _, secret := range []string{"inline-private-id", "resolved-private-secret", "private-discovery-body"} {
				require.NotContains(t, err.Error(), secret)
			}
			require.Nil(t, d.webAddr.Load())
			require.Nil(t, d.launches.Load(), "failed setup must stop before daemon recovery")
		})
	}
}

const pocketIDTestWeb = "web:\n  enabled: true\n  allowed_hosts: [board.example.test]\n"

func TestDaemon_PocketIDConfigMutationGuards(t *testing.T) {
	h := newReloadHarness(t)
	initial := strings.Replace(h.yaml(configOpts{}), "web:\n  enabled: false\n", pocketIDTestWeb, 1)
	initial += "\npocket_id: /startup-only.yaml\n"
	d := h.newDaemonWithConfig(t, initial)
	before := d.config()
	root := t.TempDir()
	restrictedDir := filepath.Join(root, "actual", "board")
	child := filepath.Join(root, "actual", "child")
	require.NoError(t, os.MkdirAll(child, 0o700))
	require.NoError(t, os.Symlink(child, filepath.Join(root, "link")))
	require.NoError(t, os.Mkdir(filepath.Join(root, "board"), 0o700))
	markRestrictedPocketIDBoard(t, restrictedDir)
	unverifiableDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(unverifiableDir, ".kontora"), nil, 0o600))
	for _, tc := range []struct{ name, old, next, want string }{
		{"remove Pocket ID", "pocket_id: /startup-only.yaml\n", "", "change pocket_id in the config file while the daemon is stopped"},
		{"change Pocket ID", "/startup-only.yaml", "/new.yaml", "change pocket_id in the config file while the daemon is stopped"},
		{"disable web", "enabled: true", "enabled: false", "enable web.enabled to use Pocket ID"},
		{"remove hostname", "allowed_hosts: [board.example.test]", "allowed_hosts: []", "exactly one DNS hostname"},
		{"add hostname", "allowed_hosts: [board.example.test]", "allowed_hosts: [board.example.test, other.example.test]", "exactly one DNS hostname"},
		{"change hostname", "board.example.test", "other.example.test", "cannot change the Pocket ID board hostname"},
		{"enable bb embedding", "allowed_hosts: [board.example.test]", "allowed_hosts: [board.example.test]\n  bb_origin: http://127.0.0.1:8888", "cannot use Pocket ID with web.bb_origin"},
		{"trust loopback", "allowed_hosts: [board.example.test]", "allowed_hosts: [board.example.test]\n  trust_loopback: true", "cannot use Pocket ID with web.trust_loopback"},
		{"switch to a restricted board", h.tasksDir, restrictedDir, "cannot use Pocket ID with restricted authority"},
		{"resolve symlink before parent component", h.tasksDir, root + "/link/../board", "cannot use Pocket ID with restricted authority"},
		{"unverifiable board authority", h.tasksDir, unverifiableDir, "cannot verify Pocket ID board authority"},
		{"missing board directory", h.tasksDir, filepath.Join(root, "missing"), "cannot verify Pocket ID board authority"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { h.writeConfig(t, initial) })
			draft := strings.Replace(initial, tc.old, tc.next, 1)
			err := d.PutRawConfigIf(draft, initial)
			require.ErrorIs(t, err, web.ErrInvalidConfig)
			require.ErrorContains(t, err, tc.want)
			raw, err := d.GetRawConfig()
			require.NoError(t, err)
			require.Equal(t, initial, raw, "invalid save must not change the file")

			h.writeConfig(t, draft)
			err = d.reloadConfig()
			require.ErrorContains(t, err, tc.want)
			if tc.want == "cannot use Pocket ID with restricted authority" {
				require.ErrorIs(t, err, ticket.ErrManaged)
			} else {
				require.NotErrorIs(t, err, ticket.ErrManaged)
			}
			require.Same(t, before, d.config(), "invalid reload must not publish the draft")
		})
	}
}

func TestDaemon_PocketIDCannotEnableOnLiveBoard(t *testing.T) {
	h := newReloadHarness(t)
	initial := h.yaml(configOpts{})
	d := h.newDaemonWithConfig(t, initial)
	draft := initial + "\npocket_id: ./pocket-id.yaml\n"
	err := d.PutRawConfigIf(draft, initial)
	require.ErrorIs(t, err, web.ErrInvalidConfig)
	require.ErrorContains(t, err, "change pocket_id")
	raw, err := d.GetRawConfig()
	require.NoError(t, err)
	require.Equal(t, initial, raw)

	h.writeConfig(t, draft)
	require.ErrorContains(t, d.reloadConfig(), "change pocket_id")
	require.Empty(t, d.config().PocketIDConfigPath)
}

func TestDaemon_PocketIDConfigMutationAllowsResolvedOrdinaryBoard(t *testing.T) {
	h := newReloadHarness(t)
	initial := strings.Replace(h.yaml(configOpts{}), "web:\n  enabled: false\n", pocketIDTestWeb, 1)
	d := h.newDaemonWithConfig(t, initial, WithPocketIDConfig("/startup-only.yaml"))
	root := t.TempDir()
	dir := filepath.Join(root, "actual", "board")
	child := filepath.Join(root, "actual", "child")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Mkdir(child, 0o700))
	require.NoError(t, os.Symlink(child, filepath.Join(root, "link")))
	markRestrictedPocketIDBoard(t, filepath.Join(root, "board"))

	draft := strings.Replace(initial, h.tasksDir, root+"/link/../board", 1)
	require.NoError(t, d.PutRawConfigIf(draft, initial))
	raw, err := d.GetRawConfig()
	require.NoError(t, err)
	require.Equal(t, draft, raw)
	require.Equal(t, h.tasksDir, d.config().TicketsDir, "changing the board requires restart")
}

func TestDaemon_PocketIDAssistantReadiness(t *testing.T) {
	privatePath := writePocketIDConfig(t, pocketIDIssuer(t, http.StatusOK))
	for _, tc := range []struct {
		name, host, token, wantHint string
		blockListen, generated      bool
	}{
		{name: "no configured bearer", host: "127.0.0.1", generated: true},
		{name: "configured bearer has trailing whitespace", host: "127.0.0.1", token: "local-token \t", generated: true},
		{name: "listener failed to bind", host: "127.0.0.1", token: "local-token", blockListen: true, wantHint: "loopback listener"},
		{name: "loopback", host: "127.0.0.1", token: "local-token"},
		{name: "wildcard", host: "0.0.0.0", token: "local-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.assistantConfig("pi")
			cfg.Web = config.Web{
				Enabled: new(true), Host: tc.host, AllowedHosts: []string{"board.example.test"},
				Token: config.WebTokenSource{Literal: tc.token},
			}
			if tc.blockListen {
				ln, err := net.Listen("tcp4", "127.0.0.1:0")
				require.NoError(t, err)
				t.Cleanup(func() { _ = ln.Close() })
				cfg.Web.Port = ln.Addr().(*net.TCPAddr).Port
			}
			stub := &stubTurns{turns: make(chan spawnedTurn, 1)}
			d := h.newDaemon(cfg, WithPocketIDConfig(privatePath), WithTurnSpawner(stub.spawn))
			stop := runDaemon(t, d)
			thread, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
			require.NoError(t, err)

			info := d.AssistantConfig()
			err = d.PostAssistantMessage(thread.ID, web.AssistantMessageRequest{Text: "list tickets"})
			if tc.wantHint != "" {
				require.False(t, info.Enabled)
				require.Contains(t, info.Hint, tc.wantHint)
				require.ErrorIs(t, err, web.ErrAssistantDisabled)
				require.ErrorContains(t, err, tc.wantHint)
				stored, err := d.assistantThreadStore(d.config(), thread.ID).Load(thread.ID)
				require.NoError(t, err)
				require.Zero(t, stored.Turns)
				require.False(t, d.assistant.isRunning(thread.ID))
				require.Empty(t, stub.turns)
				return
			}
			require.True(t, info.Enabled)
			require.NoError(t, err)
			turn := stub.next(t)
			bearer := turn.env[assistantTokenEnv]
			require.NotEmpty(t, bearer)
			if tc.generated {
				require.NotEqual(t, strings.TrimSpace(tc.token), bearer)
			} else {
				require.Equal(t, tc.token, bearer)
			}

			client := &http.Client{Timeout: 3 * time.Second}
			t.Cleanup(client.CloseIdleConnections)
			for _, call := range []struct {
				host, token string
				status      int
			}{
				{token: bearer, status: http.StatusOK},
				{status: http.StatusUnauthorized},
				{host: "board.example.test", token: bearer, status: http.StatusUnauthorized},
			} {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, turn.env[assistantURLEnv]+"/api/assistant", nil)
				require.NoError(t, err)
				if call.host != "" {
					req.Host = call.host
					req.Header.Set("X-Forwarded-Proto", "https")
				}
				if call.token != "" {
					req.Header.Set("Authorization", "Bearer "+call.token)
				}
				resp, err := client.Do(req)
				require.NoError(t, err)
				_ = resp.Body.Close()
				require.Equal(t, call.status, resp.StatusCode, "request host %s, bearer supplied: %t", req.Host, call.token != "")
				require.Equal(t, "pocket-id", resp.Header.Get("X-Kontora-Auth-Mode"))
			}

			stop()
			require.False(t, d.AssistantConfig().Enabled)
		})
	}
}

func TestDaemon_PocketIDAssistantRejectsNonLoopbackListener(t *testing.T) {
	h := newHarness(t)
	stub := &stubTurns{turns: make(chan spawnedTurn, 1)}
	d := h.newDaemon(h.assistantConfig("pi"), WithPocketIDConfig("/startup-only.yaml"), WithTurnSpawner(stub.spawn))
	d.webToken = "local-token"
	d.webAddr.Store(new("192.0.2.1:9090"))
	thread, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
	require.NoError(t, err)
	info := d.AssistantConfig()
	require.False(t, info.Enabled)
	require.Contains(t, info.Hint, "loopback listener")
	err = d.PostAssistantMessage(thread.ID, web.AssistantMessageRequest{Text: "list tickets"})
	require.ErrorIs(t, err, web.ErrAssistantDisabled)
	require.ErrorContains(t, err, "loopback listener")
}

func TestDaemon_PocketIDRawSettingsAndReload(t *testing.T) {
	h := newReloadHarness(t)
	initial := strings.Replace(h.yaml(configOpts{}), "web:\n  enabled: false\n", pocketIDTestWeb, 1)
	privatePath := writePocketIDConfig(t, pocketIDIssuer(t, http.StatusOK))
	h.configPath = filepath.Join(filepath.Dir(privatePath), "config.yaml")
	initial += "\npocket_id: ./pocket-id.yaml\n"
	d := h.newDaemonWithConfig(t, initial, WithWebTokenOverride("local-token"),
		WithConfigOverride(func(cfg *config.Config) { cfg.Web.Port = 0 }))
	runDaemon(t, d)
	addr := d.webAddr.Load()
	require.NotNil(t, addr)
	client := &http.Client{Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	getRaw := func(host string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+*addr+"/api/config/raw", nil)
		require.NoError(t, err)
		req.Host = host
		if host == "board.example.test" {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		req.Header.Set("Authorization", "Bearer local-token")
		response, err := client.Do(req)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, want, response.StatusCode, "%s", body)
		require.Equal(t, "pocket-id", response.Header.Get("X-Kontora-Auth-Mode"))
		if want != http.StatusOK {
			return ""
		}
		var raw map[string]string
		require.NoError(t, json.Unmarshal(body, &raw))
		return raw["content"]
	}
	getRaw("board.example.test", http.StatusUnauthorized)
	require.Equal(t, initial, getRaw(*addr, http.StatusOK))
	for _, marker := range []string{privatePath, "inline-private-id", "resolved-private-secret"} {
		require.NotContains(t, h.logBuf.String(), marker)
	}

	// A raw save and its reload must keep using the startup client and must
	// not even look at the private YAML or its credential files.
	require.NoError(t, os.Remove(privatePath))
	changed := strings.Replace(initial, "max_concurrent_agents: 4", "max_concurrent_agents: 7", 1)
	require.NoError(t, d.PutRawConfigIf(changed, initial))
	require.Equal(t, 7, d.config().MaxConcurrentAgents)
	getRaw("board.example.test", http.StatusUnauthorized)
	require.Equal(t, changed, getRaw(*addr, http.StatusOK))
}
