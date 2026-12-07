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
	for _, run := range []func(*config.Config, string) error{Retry, Skip, Delete} {
		require.ErrorContains(t, run(cfg, "tst-001"), "cannot safely change ticket tst-001 locally")
	}
	data, err := os.ReadFile(filepath.Join(cfg.TicketsDir, "tst-001.md"))
	require.NoError(t, err)
	assert.Equal(t, body, string(data))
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
