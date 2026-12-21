package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func forgeFixture(t *testing.T, edits map[string]map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS("../../docs/examples/plugins/forge-ci")))
	for name, changes := range edits {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		src := string(data)
		for from, to := range changes {
			require.Equal(t, 1, strings.Count(src, from), from)
			src = strings.Replace(src, from, to, 1)
		}
		require.NoError(t, os.WriteFile(path, []byte(src), 0600))
	}
	return dir
}

func operatorPlugins(d *Daemon) remoteActionAPI {
	return remoteActionAPI{base: "http://" + *d.webAddr.Load() + "/api/plugins/", token: d.config().Web.Token.Literal}
}

func pluginTraces(t *testing.T, d *Daemon, secrets ...string) []pluginwire.Trace {
	t.Helper()
	api := operatorPlugins(d)
	var history pluginwire.History
	read := func(path string, out any) {
		t.Helper()
		data := api.request(t, "GET", path, nil, 200, out)
		for _, secret := range secrets {
			require.NotContains(t, string(data), secret)
		}
	}
	read("history", &history)
	require.Empty(t, history.NextCursor)
	var traces []pluginwire.Trace
	for _, a := range history.Attempts {
		var trace pluginwire.Trace
		read("traces/"+a.TraceID, &trace)
		require.Equal(t, a, trace.Attempt)
		traces = append(traces, trace)
	}
	return traces
}

func requireForgeRefresh(t *testing.T, d *Daemon, id, requestID string) {
	t.Helper()
	// Receipt lookup can see Finish before the owner publishes the command trace.
	deadline := time.After(5 * time.Second)
	var commands []pluginwire.Trace
	for len(commands) == 0 {
		for _, a := range pluginTraces(t, d) {
			if a.Kind == "command" && a.Callback == "forge/refresh" {
				commands = append(commands, a)
			}
		}
		if len(commands) == 0 {
			select {
			case <-deadline:
				t.Fatal("missing Forge refresh trace")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	require.Len(t, commands, 1)
	a := commands[0]
	require.Equal(t, id, a.TicketID)
	require.NotEmpty(t, a.RequestID)
	if requestID != "" {
		require.Equal(t, requestID, a.RequestID)
	}
	require.True(t, a.HandlerEntered)
	require.Equal(t, pluginwire.Complete, a.Decision)
	var providers []pluginwire.HostOperation
	for _, op := range a.Host {
		if op.Operation == "provider.http" {
			providers = append(providers, op)
		}
	}
	require.Len(t, providers, 1, "%+v", a)
	require.Equal(t, 200, providers[0].HTTPStatus)
}

func TestForgeRemoteClients(t *testing.T) {
	clients := []string{"disconnect", "views"}
	if os.Getenv("KONTORA_TEST_BROWSER") == "1" {
		clients = append(clients, "desktop", "phone")
	}
	for _, client := range clients {
		t.Run(client, func(t *testing.T) {
			laptop, studio := remoteActionHarnesses(t)
			sha := eventTestGit(t, studio.repoDir, "rev-parse", "HEAD")
			source := "../../docs/examples/plugins/forge-ci"
			if client == "disconnect" || client == "views" {
				source = forgeFixture(t, map[string]map[string]string{"plugin.lua": {
					`"plugin_tools",`:       `"plugin_tools", "view_controls",`,
					`run = checks.refresh,`: `fields = {{name="branch",type="string",required=true}}, run = function(i) assert(i.args.branch=="main"); return checks.refresh(i) end,`,
					`render = views.panel,`: `features={"view_controls"}, render=function(i)
      return {components={{type="text", text="Checks", children={{type="button", label="Refresh", command="refresh", preset={branch="main"}}}}}}
    end,`,
				}})
			}
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			var local, remote atomic.Int32
			install := func(h *testHarness, calls *atomic.Int32, status string) string {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "GET", r.Method)
					assert.Equal(t, "/checks/"+sha, r.RequestURI)
					if calls.Add(1) == 1 && h == studio && client == "disconnect" {
						close(entered)
						<-release
					}
					fmt.Fprintf(w, `{"name":"compile","status":%q,"url":"https://example.org/build/1"}`, status)
				}))
				t.Cleanup(provider.Close)
				installForgeSource(t, h, provider.URL, source)
				h.cfg.Web.Enabled = new(true)
				history := fmt.Sprintf("history:\n  - stage: step1\n    run_outcome: complete\n    outputs:\n      ci: [{name: compile, status: failed, sha: %q, url: 'https://example.org/build/1'}]\n", sha)
				raw := strings.Replace(h.taskMD("same", "open", "one-stage"), "Test ticket", h.cfg.InstanceName, 1)
				raw = strings.Replace(raw, "created:", history+"created:", 1)
				h.writeTicket("same.md", raw)
				return raw
			}
			before := install(laptop, &local, "failed")
			install(studio, &remote, "passed")
			defer unblock()
			require.Equal(t, laptop.cfg.Plugins["forge"].Package, studio.cfg.Plugins["forge"].Package)
			connectRemote(t, laptop, studio, "")
			access := "commands"
			if client == "views" {
				access = "views"
			}
			studio.cfg.RemoteAccess.Clients[0].PluginAccess = access
			owner := newPeerChecksDaemon(t, studio)
			runDaemonWithTimeout(t, owner, 90*time.Second)
			board, api := startPeerChecksClient(t, laptop, studio, "http://"+*owner.webAddr.Load())
			var cat pluginwire.PeerCatalog
			api.request(t, "GET", "catalog?ticket=same", nil, 200, &cat)
			require.Contains(t, cat.Features, "view_controls")
			require.Equal(t, owner.pluginBoard(), cat.Board)
			var requestID string
			switch client {
			case "views", "disconnect":
				view := pluginwire.ViewRequest{View: "forge/panel", Source: "primary", Tickets: []string{"same"}, Board: cat.Board, Revision: cat.Revision}
				var model pluginwire.ViewResponse
				api.request(t, "POST", "view", view, 200, &model)
				require.Len(t, model.Components, 1)
				if client == "views" {
					require.Empty(t, model.Components[0].Children)
					require.Empty(t, model.TargetRevisions)
					require.Empty(t, cat.TargetRevision)
					require.Zero(t, remote.Load())
					return
				}
				require.Len(t, model.Components[0].Children, 1)
				control := model.Components[0].Children[0]
				require.Equal(t, "main", control.Preset["branch"])
				req := pluginwire.CommandRequest{
					Command: control.Command, RequestID: "old", Confirmed: true, Source: "primary",
					Ticket: control.Ticket, Board: cat.Board, Revision: cat.Revision,
					TargetRevision: model.TargetRevisions[control.Ticket], Args: json.RawMessage(`{"branch":"main"}`),
					Inspection: &pluginwire.ControlInspection{View: view.View, Tickets: view.Tickets, Control: control},
				}
				require.NotEmpty(t, req.TargetRevision)
				require.NoError(t, owner.AddNote("same", web.AddNoteRequest{Text: "edited"}))
				calls := owner.ListPlugins()[0].Calls
				api.request(t, "POST", "run", req, 409, nil)
				require.Equal(t, calls, owner.ListPlugins()[0].Calls)
				require.Zero(t, remote.Load())
				api.request(t, "POST", "view", view, 200, &model)
				require.NotEqual(t, req.TargetRevision, model.TargetRevisions[req.Ticket])
				req.TargetRevision = model.TargetRevisions[req.Ticket]
				req.RequestID = "refresh"
				requestID = req.RequestID
				req.Inspection.Control = model.Components[0].Children[0]
				lostForgeReply(t, api, req, entered, unblock, sha)
			default:
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				out, err := exec.CommandContext(ctx, "node", "../web/testdata/forge_browser.mjs", "http://"+*board.webAddr.Load(), client, sha, "remote").CombinedOutput()
				require.NoError(t, err, string(out))
			}
			require.EqualValues(t, 1, remote.Load())
			require.Zero(t, local.Load())
			data, err := os.ReadFile(filepath.Join(laptop.tasksDir, "same.md"))
			require.NoError(t, err)
			require.Equal(t, before, string(data))
			requireForgeRefresh(t, owner, "same", requestID)
		})
	}
}

func lostForgeReply(t *testing.T, api remoteActionAPI, req pluginwire.CommandRequest, entered <-chan struct{}, unblock func(), sha string) {
	t.Helper()
	body, err := json.Marshal(req)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, api.base+"run", bytes.NewReader(body))
	require.NoError(t, err)
	post.Header.Set("Authorization", "Bearer "+api.token)
	post.Header.Set("Content-Type", "application/json")
	done := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(post)
		if res != nil {
			res.Body.Close()
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("command returned before provider: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	lookup := func() pluginwire.CommandResponse {
		var res pluginwire.CommandResponse
		api.request(t, "GET", "requests/"+req.RequestID+"?board="+req.Board, nil, 200, &res)
		require.Equal(t, req.RequestID, res.RequestID)
		return res
	}
	require.Equal(t, "uncertain", lookup().Status)
	unblock()
	deadline := time.After(5 * time.Second)
	saved := lookup()
	for saved.Status == "uncertain" {
		select {
		case <-deadline:
			t.Fatal("owner never completed the admitted command")
		case <-time.After(20 * time.Millisecond):
			saved = lookup()
		}
	}
	require.Equal(t, "complete", saved.Status)
	require.Contains(t, string(saved.Result), "compile passed "+sha)
	require.Equal(t, saved, lookup())
}
