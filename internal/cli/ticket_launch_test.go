package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func configureTestAPI(cfg *config.Config, srv *httptest.Server) {
	cfg.Web.Host, cfg.Web.Port = "127.0.0.1", srv.Listener.Addr().(*net.TCPAddr).Port
	cfg.Web.Enabled = new(true)
}

func TestLocalLaunchFreeMutationsKeepFileSemantics(t *testing.T) {
	repo := initTestRepo(t)
	for _, mode := range []string{"offline", "headless", "web enabled"} {
		t.Run(mode, func(t *testing.T) {
			cfg := loadAttachTestConfig(t, t.TempDir())
			defaults := testConfig(cfg.TicketsDir)
			cfg.Pipelines, cfg.Stages, cfg.Agents = defaults.Pipelines, defaults.Stages, defaults.Agents
			cfg.AutoPickUp = new(false)
			if mode != "offline" {
				holdDaemonLock(t, cfg.DaemonLockPath())
			}
			var requests atomic.Int32
			if mode == "web enabled" {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: cfg.TicketsDir})
				}))
				defer srv.Close()
				configureTestAPI(cfg, srv)
			}
			for _, id := range []string{"tst-retry", "tst-skip", "tst-stage"} {
				writeTicket(t, cfg.TicketsDir, id+".md", fmt.Sprintf("---\nid: %s\nstatus: paused\nkontora: true\npipeline: default\nstage: code\nattempt: 3\npath: %q\n---\n# Ticket\n", id, repo))
			}
			read := func(id string) *ticket.Ticket {
				t.Helper()
				got, err := ticket.ParseFile(filepath.Join(cfg.TicketsDir, id+".md"))
				require.NoError(t, err)
				return got
			}
			require.NoError(t, Retry(cfg, "tst-ret"))
			assert.Equal(t, ticket.StatusTodo, read("tst-retry").Status)
			assert.Zero(t, read("tst-retry").Attempt)
			require.NoError(t, Skip(cfg, "tst-ski"))
			assert.Equal(t, ticket.StatusTodo, read("tst-skip").Status)
			assert.Equal(t, "review", read("tst-skip").Stage)
			require.NoError(t, SetStage(cfg, "tst-sta", "review"))
			assert.Equal(t, ticket.StatusPaused, read("tst-stage").Status)
			assert.Equal(t, 3, read("tst-stage").Attempt)
			assert.Equal(t, "review", read("tst-stage").Stage)

			writeTicket(t, cfg.TicketsDir, "epic-001.md", "---\nid: epic-001\nstatus: open\nkind: epic\n---\n# Epic\n")
			writeTicket(t, cfg.TicketsDir, "child-001.md", "---\nid: child-001\nstatus: open\nparent: epic-001\n---\n# Child\n")
			require.NoError(t, Delete(cfg, "epic"))
			require.NoFileExists(t, filepath.Join(cfg.TicketsDir, "epic-001.md"))
			assert.Equal(t, "epic-001", read("child-001").Parent)
			assert.Zero(t, requests.Load(), "local file actions must not call queueing or orphaning endpoints")
		})
	}
}

func TestLocalMutationChecksLaunchInsideBoardTransaction(t *testing.T) {
	cfg := loadAttachTestConfig(t, t.TempDir())
	holdDaemonLock(t, cfg.DaemonLockPath())
	writeTicket(t, cfg.TicketsDir, "tst-001.md", "---\nid: tst-001\nstatus: todo\n---\n# Ticket\n")
	j, err := ticketLaunchJournal(cfg)
	require.NoError(t, err)
	deleted := make(chan error, 1)
	require.NoError(t, ticket.WithBoardMutation(cfg.TicketsDir, func() error {
		go func() { deleted <- Delete(cfg, "tst-001") }()
		return j.Replace(nil, launchjournal.Record{TicketID: "tst-001", Generation: "1", State: launchjournal.Intent})
	}))
	require.ErrorIs(t, <-deleted, launchjournal.ErrReserved)
	require.FileExists(t, filepath.Join(cfg.TicketsDir, "tst-001.md"))
}

func TestK1LocalMutationKeepsLaunchReservationAfterRename(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
	}{{name: "offline"}, {name: "daemon active", active: true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadAttachTestConfig(t, t.TempDir())
			cfg.InstanceName = "old-host"
			const id = "tst-kone"
			writeTicket(t, cfg.TicketsDir, id+".md", "---\nid: tst-kone\nstatus: todo\n---\n# Ticket\n")
			j, err := ticketLaunchJournal(cfg)
			require.NoError(t, err)
			require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: id, Instance: cfg.InstanceName, Generation: "pending", State: launchjournal.Intent}))
			if tc.active {
				holdDaemonLock(t, cfg.DaemonLockPath())
			}
			cfg.InstanceName = "new-host"
			require.ErrorIs(t, Delete(cfg, id), launchjournal.ErrReserved)
			require.FileExists(t, filepath.Join(cfg.TicketsDir, id+".md"))
		})
	}
}

func TestLocalMutationDoesNotTreatPastClaimAsLaunchFree(t *testing.T) {
	cfg := loadAttachTestConfig(t, t.TempDir())
	holdDaemonLock(t, cfg.DaemonLockPath())
	const body = "---\nid: tst-001\nstatus: paused\nkontora: true\nstarted_at: 2026-03-16T12:00:00Z\n---\n# Ticket\n"
	writeTicket(t, cfg.TicketsDir, "tst-001.md", body)
	cfg.Web.Enabled = new(false)
	require.ErrorContains(t, Retry(cfg, "tst-001"), "local daemon API disabled")
	for _, run := range []func(*config.Config, string) error{Skip, Delete} {
		require.ErrorContains(t, run(cfg, "tst-001"), "cannot safely change ticket tst-001 locally")
	}
	data, err := os.ReadFile(filepath.Join(cfg.TicketsDir, "tst-001.md"))
	require.NoError(t, err)
	assert.Equal(t, body, string(data))
}

func TestLiveWaitRetryUsesVerifiedDaemon(t *testing.T) {
	const body = `---
id: %q
status: paused
kontora: true
stage: ci
graph_state:
  version: 2
  execution_id: execution
  revision: 3
  wait:
    id: wait
    execution_id: execution
    node_id: ci
    kind: github/checks
    phase: pending
    disarmed: true
---
# Ticket
`
	for _, tc := range []struct {
		name, id, wantError string
		otherBoard          bool
	}{
		{name: "verified board", id: "tst-001"},
		{name: "hand-edited ID", id: "tst-?ci#1%2F"},
		{name: "daemon refuses", id: "tst-001", wantError: "wait probe is still active"},
		{name: "other board", id: "tst-001", wantError: "does not match requested board", otherBoard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadAttachTestConfig(t, t.TempDir())
			holdDaemonLock(t, cfg.DaemonLockPath())
			filename, body := tc.id+".md", fmt.Sprintf(body, tc.id)
			writeTicket(t, cfg.TicketsDir, filename, body)
			board := cfg.TicketsDir
			if tc.otherBoard {
				board = t.TempDir()
			}
			var verified, retried atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
				verified.Add(1)
				_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
			})
			mux.HandleFunc("POST /api/tickets/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.id, r.PathValue("id"))
				assert.Positive(t, verified.Load())
				retried.Add(1)
				if tc.wantError != "" {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.wantError})
				} else {
					w.WriteHeader(http.StatusNoContent)
				}
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			configureTestAPI(cfg, srv)

			err := Retry(cfg, "tst")
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
			if tc.otherBoard {
				assert.Zero(t, retried.Load())
			} else {
				assert.EqualValues(t, 1, retried.Load())
			}
			data, err := os.ReadFile(filepath.Join(cfg.TicketsDir, filename))
			require.NoError(t, err)
			assert.Equal(t, body, string(data))
		})
	}
}

func TestLocalGraphStageActionsRequireVerifiedDaemon(t *testing.T) {
	for _, tc := range []struct{ name, fields, wantError string }{
		{name: "configured graph", fields: "pipeline: graph\n"},
		{name: "saved graph without definition", fields: "graph_state: {version: 1}\n"},
		{name: "wrong board", fields: "pipeline: graph\n", wantError: "does not match requested board"},
		{name: "offline", fields: "pipeline: graph\n", wantError: "local daemon API disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadAttachTestConfig(t, t.TempDir())
			cfg.Pipelines = map[string]config.PipelineDefinition{"graph": {Graph: &config.WorkflowGraph{Version: 2}}}
			const filename = "tst-001.md"
			body := "---\nid: tst-001\nstatus: paused\nkontora: true\n" + tc.fields + "---\n# Ticket\n"
			writeTicket(t, cfg.TicketsDir, filename, body)
			var verified, posted atomic.Int32
			board := cfg.TicketsDir
			if tc.name == "wrong board" {
				board = t.TempDir()
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
				verified.Add(1)
				_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
			})
			mux.HandleFunc("POST /api/tickets/tst-001/{action}", func(w http.ResponseWriter, r *http.Request) {
				assert.Positive(t, verified.Load())
				assert.Equal(t, web.StagePipelineGraph, r.URL.Query().Get(web.ExpectedStagePipelineKind))
				posted.Add(1)
				switch r.PathValue("action") {
				case "set-stage":
					var payload map[string]string
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
					assert.Equal(t, map[string]string{"stage": "review"}, payload)
				case "skip":
					assert.Zero(t, r.ContentLength)
				default:
					t.Errorf("unexpected action: %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			configureTestAPI(cfg, srv)
			if tc.name == "offline" {
				cfg.Web.Enabled = new(false)
			}
			for _, err := range []error{SetStage(cfg, "tst", "review"), Skip(cfg, "tst")} {
				if tc.wantError == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, "requires the owning daemon")
					require.ErrorContains(t, err, tc.wantError)
				}
			}
			if tc.wantError == "" {
				assert.EqualValues(t, 2, posted.Load())
			} else {
				assert.Zero(t, posted.Load())
			}
			data, err := os.ReadFile(filepath.Join(cfg.TicketsDir, filename))
			require.NoError(t, err)
			assert.Equal(t, body, string(data))
		})
	}
}

func TestLocalRetryUsesDaemonForInterruptedWorkflow(t *testing.T) {
	cfg := loadAttachTestConfig(t, t.TempDir())
	holdDaemonLock(t, cfg.DaemonLockPath())
	const id = "tst-001"
	const body = "---\nid: tst-001\nstatus: paused\nkontora: true\ninvocation_id: interrupted\n---\n# Ticket\n"
	writeTicket(t, cfg.TicketsDir, id+".md", body)
	var retries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: cfg.TicketsDir})
		case "POST /api/tickets/" + id + "/retry":
			retries.Add(1)
			_, _ = w.Write([]byte(`{"id":"tst-001","status":"todo"}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	configureTestAPI(cfg, srv)
	require.NoError(t, Retry(cfg, "tst"))
	require.EqualValues(t, 1, retries.Load())
	data, err := os.ReadFile(filepath.Join(cfg.TicketsDir, id+".md"))
	require.NoError(t, err)
	assert.Equal(t, body, string(data))
}

func TestLockConflictDoesNotClaimMismatchedDaemonOwnsBoard(t *testing.T) {
	cfg := loadAttachTestConfig(t, t.TempDir())
	holdDaemonLock(t, cfg.DaemonLockPath())
	other := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/config", r.URL.Path)
		_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: other})
	}))
	defer srv.Close()
	configureTestAPI(cfg, srv)
	writeTicket(t, cfg.TicketsDir, "tst-001.md", "---\nid: tst-001\nstatus: paused\nkontora: true\nstarted_at: 2026-03-16T12:00:00Z\n---\n# Ticket\n")
	err := SetStage(cfg, "tst", "review")
	require.ErrorContains(t, err, fmt.Sprintf("daemon lock %q is held; cannot use the daemon API for board %q", cfg.DaemonLockPath(), cfg.TicketsDir))
	require.ErrorContains(t, err, "does not match requested board")
}
