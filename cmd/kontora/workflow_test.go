package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/daemon"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowRestartUsesDaemon(t *testing.T) {
	for _, mode := range []string{"remote", "local"} {
		t.Run(mode, func(t *testing.T) {
			board := t.TempDir()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == "/api/config" {
					assert.Equal(t, "local", mode)
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == "/api/tickets" {
					_, _ = fmt.Fprint(w, `{"tickets":[{"id":"graph-123","title":"Graph"}]}`)
					return
				}
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"error":"not found"}`)
					return
				}
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/tickets/graph-123/workflow-restart", r.URL.Path)
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer srv.Close()
			args := []string{"workflow-restart", "graph-"}
			if mode == "remote" {
				args = append(args, "--url", srv.URL)
			} else {
				cfg := filepath.Join(t.TempDir(), "config.yaml")
				// No ticket files exist locally. Even prefix resolution must
				// use the daemon's store rather than guessing from local files.
				content := fmt.Sprintf("tickets_dir: %q\nagents:\n  claude:\n    binary: true\nweb:\n  host: 127.0.0.1\n  port: %d\n", board, srv.Listener.Addr().(*net.TCPAddr).Port)
				require.NoError(t, os.WriteFile(cfg, []byte(content), 0o600))
				args = append(args, "--config", cfg)
			}
			out, err := runCLI(t, nil, args...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "graph-123")
			assert.Contains(t, out, "workflow restarted")
		})
	}
}

func TestWorkflowRecoverCommandRemoved(t *testing.T) {
	out, err := runCLI(t, nil, "workflow-recover", "--help")
	require.Error(t, err, out)
	assert.Contains(t, out, "workflow-restart")
	assert.NotContains(t, out, "workflow-recover")
}

func TestWorkflowRestartValidation(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"workflow-restart", "graph-1", "extra"}, "unexpected argument"},
		{[]string{"workflow-restart", "--tickets-dir", "/tmp/unused", "graph-1"}, "flag provided but not defined"},
		{[]string{"workflow-restart", "--from", " ", "graph-1"}, "--from requires a node ID"},
	} {
		t.Run(fmt.Sprint(tc.args), func(t *testing.T) {
			out, err := runCLI(t, nil, tc.args...)
			require.Error(t, err)
			assert.Contains(t, out, tc.want)
		})
	}
}

func TestWorkflowViewNodesAndCursor(t *testing.T) {
	for _, tc := range []struct {
		name, stored, current string
		ownershipMarker       bool
	}{
		{name: "no cursor"},
		{name: "stored entry", stored: "check"},
		{name: "selected node", stored: "check", current: "check"},
		{name: "imported ownership marker", ownershipMarker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfgPath, ticketPath := localConditionFixture(t, t.TempDir())
			const body = "# Workflow\n\n## Notes\n\none\n"
			frontmatter := "---\nid: " + localConditionID + "\nkontora: true\nstatus: paused\npipeline: graph\n"
			if tc.ownershipMarker {
				frontmatter += "managed: null\n"
			}
			tkt, err := ticket.ParseBytes([]byte(frontmatter + "---\n" + body))
			require.NoError(t, err)
			if tc.stored != "" {
				require.NoError(t, tkt.SetField("stage", tc.stored))
			}
			if tc.current != "" {
				require.NoError(t, tkt.SetField("graph_state", &ticket.GraphState{
					Version: 1, ExecutionID: "execution", Revision: 9, DefinitionFingerprint: "fingerprint", Visit: 1, VisitID: "execution.1",
					Overrides: []ticket.GraphOverride{{Kind: "set-stage", From: "no", To: tc.current, Revision: 9}},
					PreviousExecutions: []ticket.GraphEvidence{{
						ExecutionID: "previous", Overrides: []ticket.GraphOverride{{Kind: "skip", From: "choose", To: "yes", Revision: 5}},
					}},
				}))
			}
			data, err := tkt.Marshal()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(ticketPath, data, 0600))
			url := startWorkflowTestServer(t, cfgPath)
			var details []web.TicketInfo
			for _, mode := range [][]string{{"--config", cfgPath}, {"--url", url}} {
				args := append([]string{"view", localConditionID}, mode...)
				out, err := runCLI(t, nil, args...)
				require.NoError(t, err, out)
				assert.Contains(t, out, "workflow:  graph (entry check)")
				assert.Contains(t, out, "Nodes (definition order):\n  check (check)\n  choose (condition)\n  yes (end) status done\n  no (end) status paused")
				if tc.current == "" {
					assert.Contains(t, out, "execution: not started")
					if tc.stored != "" {
						assert.Contains(t, out, "stored node: check")
					} else {
						assert.NotContains(t, out, "stored node:")
					}
				} else {
					assert.Contains(t, out, "node:      check")
					assert.Contains(t, out, "Operator overrides for execution previous:\n  skip: choose -> yes (revision 5)")
					assert.Contains(t, out, "Operator overrides for execution execution:\n  set-stage: no -> check (revision 9)")
				}
				out, err = runCLI(t, []string{"PAGER=false"}, append(args, "--json")...)
				require.NoError(t, err, out)
				var info web.TicketInfo
				require.NoError(t, json.Unmarshal([]byte(out), &info))
				assert.Equal(t, !tc.ownershipMarker, info.CanEdit)
				assert.Equal(t, !tc.ownershipMarker, info.CanControl)
				assert.Equal(t, body, info.Body)
				assert.Equal(t, tc.stored, info.Stage)
				require.NotNil(t, info.GraphDefinition)
				assert.Equal(t, "check", info.GraphDefinition.Entry)
				if tc.current == "" {
					assert.NotContains(t, out, `"graph_execution"`)
				} else {
					require.NotNil(t, info.GraphExecution)
					assert.Equal(t, tc.current, info.GraphExecution.CurrentNode)
				}
				details = append(details, info)
			}
			local, remote := details[0], details[1]
			assert.Equal(t, remote.GraphDefinition, local.GraphDefinition)
			assert.Equal(t, remote.GraphExecution, local.GraphExecution)
			assert.Nil(t, local.UpdatedAt)
			assert.NotNil(t, remote.UpdatedAt)
		})
	}
}

func startWorkflowTestServer(t *testing.T, cfgPath string) string {
	t.Helper()
	conf, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	cfg, err := config.LoadReader(bytes.NewReader(conf))
	require.NoError(t, err)
	cfg.Web.Enabled = new(false)
	cfg.AutoPickUp = new(false)
	cfg.WorktreesDir = t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := daemon.New(cfg, daemon.WithLogger(log), daemon.WithRunner(daemon.DirectRunner),
		daemon.WithLockPath(filepath.Join(t.TempDir(), "lock")), daemon.WithAutomationRoot(t.TempDir()), daemon.WithSkipOrphanCleanup())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	require.Eventually(t, func() bool {
		_, err := d.GetTicket(localConditionID)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	srv, err := web.New(d, web.NewSSEBroker(), "127.0.0.1", 0, "", nil, "", log)
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		assert.NoError(t, srv.Shutdown(ctx))
	})
	return "http://" + srv.Addr()
}

func TestSkipConfirmsWithoutClaimingAnotherStage(t *testing.T) {
	for _, mode := range []string{"local legacy", "remote graph"} {
		t.Run(mode, func(t *testing.T) {
			_, cfgPath, ticketPath := localConditionFixture(t, t.TempDir())
			conf, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			var args []string
			var fields string
			if mode == "local legacy" {
				conf = append(conf, []byte(`  legacy:
    - {stage: write, agent: fake, on_success: done, on_failure: pause}
stages:
  write: {prompt: Write}
`)...)
				fields = "pipeline: legacy\nstage: write\n"
				args = []string{"--config", cfgPath}
			} else {
				conf = []byte(strings.NewReplacer("port: pass}, to: choose", "port: pass}, to: yes", "port: fail}, to: no", "port: fail}, to: choose").Replace(string(conf)))
				fields = "pipeline: graph\n"
			}
			require.NoError(t, os.WriteFile(cfgPath, conf, 0o600))
			require.NoError(t, os.WriteFile(ticketPath, []byte("---\nid: "+localConditionID+"\nkontora: true\nstatus: paused\n"+fields+"---\n# Skip from the last stage\n"), 0o600))
			if mode == "remote graph" {
				args = []string{"--url", startWorkflowTestServer(t, cfgPath)}
			}
			out, err := runCLI(t, nil, append([]string{"skip", localConditionID}, args...)...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "skip applied")
			assert.NotContains(t, out, "next stage")
			got, err := ticket.ParseFile(ticketPath)
			require.NoError(t, err)
			assert.Equal(t, ticket.StatusDone, got.Status)
		})
	}
}

func TestWorkflowRemoteDisplay(t *testing.T) {
	var out bytes.Buffer
	printRemoteTicket(&out, web.TicketInfo{ID: "graph-1", Stage: "write", Pipeline: "graph",
		GraphDefinition: &app.GraphDefinitionView{Version: 2, Entry: "write"},
		GraphExecution: &app.GraphExecutionView{ExecutionID: "execution", Revision: 8, CurrentNode: "write", CurrentTemplate: "code", Visit: 4, VisitID: "execution.4",
			Loops: []app.GraphLoopView{{NodeID: "budget", Used: 3, Max: 3, Exhausted: true}}},
	})
	for _, want := range []string{"node:      write", "template:  code", "execution: execution (revision 8)", "budget 3/3 (exhausted)"} {
		assert.Contains(t, out.String(), want)
	}
	assert.NotContains(t, out.String(), "Stage:")
	out.Reset()
	printRemoteConfig(&out, web.ConfigInfo{PipelineInfos: []web.PipelineInfo{{Name: "graph", GraphDefinition: &app.GraphDefinitionView{Entry: "write", Nodes: []app.GraphNodeView{{ID: "write"}}}}}})
	assert.Contains(t, out.String(), "graph · entry write · 1 nodes")
}

func TestWorkflowRestartFromCommand(t *testing.T) {
	for _, tc := range []struct {
		name    string
		older   bool
		wantOut []string
		wantErr string
	}{
		{name: "current daemon", wantOut: []string{"start:  fix-review (agent)", "exits:  complete -> review, failed -> stop", "warning: fix-review runs without a handoff", "workflow restarted at fix-review (todo)"}},
		{name: "older daemon", older: true, wantErr: "does not support restarting from a node; upgrade"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/tickets":
					_, _ = fmt.Fprint(w, `{"tickets":[{"id":"graph-123","title":"Graph"}]}`)
				case tc.older:
					http.NotFound(w, r)
				case r.URL.Path == "/api/tickets/graph-123/workflow-restart-preview":
					assert.Equal(t, "fix-review", r.URL.Query().Get("node"))
					_, _ = fmt.Fprint(w, `{"node":"fix-review","node_type":"agent","exits":[{"port":"complete","to":"review"},{"port":"failed","to":"stop"}],"first":"fix-review","first_type":"agent","status":"todo","preview_token":"token","warnings":["fix-review runs without a handoff"]}`)
				case r.Method == http.MethodPost && r.URL.Path == "/api/tickets/graph-123/workflow-restart-from":
					var body web.WorkflowRestartFromRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: "token"}, body)
					_, _ = fmt.Fprint(w, `{"id":"graph-123","status":"todo"}`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"error":"not found"}`)
				}
			}))
			defer srv.Close()
			out, err := runCLI(t, nil, "workflow-restart", "--from", " fix-review ", "graph-", "--url", srv.URL)
			assert.NotContains(t, calls, "POST /api/tickets/graph-123/workflow-restart", "a selected-node request never restarts at entry")
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, out, tc.wantErr)
				return
			}
			require.NoError(t, err, out)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}
