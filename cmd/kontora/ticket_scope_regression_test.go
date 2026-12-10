package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTicketScopedHTTPReads(t *testing.T) {
	for _, tc := range []struct {
		name, command, method, path, body, response string
		want                                        string
	}{
		{"sources", "sources", "GET", "/api/ticket-sources", "", `[{"id":"team","name":"Team","available":true}]`, `"id":"team"`},
		{"lookup", "lookup same --scope all --limit 4", "POST", "/api/tickets/lookup", `{"mode":"search","scope":"all","query":"same","limit":4}`,
			`{"tickets":[{"id":"same","source":"primary"},{"id":"same","source":"team"}],"total":2}`, `"total":2`},
		{"primary namesake", "detail same --source primary", "GET", "/api/ticket/same", "", `{"id":"same","title":"Primary"}`, `"title":"Primary"`},
		{"secondary namesake", "detail --source team same", "GET", "/api/sources/team/tickets/same", "",
			`{"id":"same","source":"team","title":"Secondary","revision":"reviewed"}`, `"revision":"reviewed"`},
		{"reserved primary ID", "detail archived --source primary", "GET", "/api/ticket/archived", "", `{"id":"archived","status":"done"}`, `"id":"archived"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, tc.method, r.Method)
				assert.Equal(t, tc.path, r.URL.EscapedPath())
				assert.Equal(t, "Bearer fixture-token", r.Header.Get("Authorization"))
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				if tc.body == "" {
					assert.Empty(t, body)
				} else {
					assert.JSONEq(t, tc.body, string(body))
				}
				fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			args := append([]string{"ticket"}, strings.Fields(tc.command)...)
			out, diagnostics, err := runCLISeparated(t, []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=fixture-token"}, nil, args...)
			require.NoError(t, err, diagnostics)
			assert.Empty(t, diagnostics)
			assert.True(t, json.Valid([]byte(out)), out)
			assert.Contains(t, out, tc.want)
			assert.EqualValues(t, 1, requests.Load())
			if tc.name == "lookup" {
				var result web.TicketLookupResponse
				require.NoError(t, json.Unmarshal([]byte(out), &result))
				require.Len(t, result.Tickets, 2)
				assert.Equal(t, "same", result.Tickets[0].ID)
				assert.Equal(t, "same", result.Tickets[1].ID)
				assert.Equal(t, "primary", result.Tickets[0].Source)
				assert.Equal(t, "team", result.Tickets[1].Source)
			}
		})
	}
}

func TestTicketScopedHTTPWrites(t *testing.T) {
	for _, tc := range []struct {
		name, command, path, body, response string
		status                              int
	}{
		{"claim", "claim same --source team --revision reviewed", "/api/sources/team/tickets/same/claim", `{"revision":"reviewed"}`, `{"id":"same","status":"open"}`, http.StatusOK},
		{"claim stale", "claim same --source team --revision reviewed", "/api/sources/team/tickets/same/claim", `{"revision":"reviewed"}`, `{"error":"revision changed"}`, http.StatusConflict},
		{"claim occupied", "claim same --source team --revision reviewed", "/api/sources/team/tickets/same/claim", `{"revision":"reviewed"}`, `{"error":"primary ID is occupied"}`, http.StatusConflict},
		{"archive", "archive archived --source primary --note superseded", "/api/tickets/archived/archive", `{"note":"superseded"}`, `{"id":"archived","status":"archived","archived_from":"cancelled"}`, http.StatusOK},
		{"restore", "restore archived --source primary", "/api/tickets/archived/restore", "", `{"id":"archived","status":"cancelled"}`, http.StatusOK},
		{"reparent", "reparent child epic-b --source primary", "/api/tickets/child/parent", `{"parent":"epic-b"}`, `{"id":"child","parent":{"id":"epic-b"}}`, http.StatusOK},
		{"unparent", "unparent child --source primary --expected-parent epic-b", "/api/tickets/child/unparent-if", `{"expected_parent":"epic-b"}`, `{"id":"child"}`, http.StatusOK},
		{"stale parent", "unparent child --source primary --expected-parent epic-a", "/api/tickets/child/unparent-if", `{"expected_parent":"epic-a"}`, `{"error":"parent changed"}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.path, r.URL.EscapedPath())
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				if tc.body == "" {
					assert.Empty(t, body)
				} else {
					assert.JSONEq(t, tc.body, string(body))
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			args := append([]string{"ticket"}, strings.Fields(tc.command)...)
			out, diagnostics, err := runCLISeparated(t, []string{"KONTORA_URL=" + srv.URL}, nil, args...)
			if tc.status == http.StatusOK {
				require.NoError(t, err, diagnostics)
				assert.JSONEq(t, tc.response, out)
			} else {
				require.Error(t, err)
				assert.Empty(t, out)
				var refusal struct{ Error string }
				require.NoError(t, json.Unmarshal([]byte(tc.response), &refusal))
				require.NotEmpty(t, refusal.Error)
				assert.Contains(t, diagnostics, refusal.Error)
			}
			assert.EqualValues(t, 1, requests.Load(), "the CLI must not look up or retry a mutation")
		})
	}
}

func TestTicketDoesNotFallBack(t *testing.T) {
	for _, tc := range []struct {
		command, path string
		status        int
		response      string
	}{
		{"detail arc --source primary", "/api/ticket/arc", http.StatusNotFound, ""},
		{"detail same --source team", "/api/sources/team/tickets/same", http.StatusNotFound, ""},
		{"detail same --source team", "/api/sources/team/tickets/same", http.StatusOK, `{"id":"same","title":"Wrong source"}`},
		{"detail arc --source primary", "/api/ticket/arc", http.StatusOK, `{"id":"archived","title":"Wrong ID"}`},
		{"archive arc --source primary", "/api/tickets/arc/archive", http.StatusNotFound, ""},
		{"restore arc --source primary", "/api/tickets/arc/restore", http.StatusNotFound, ""},
		{"reparent child epic --source primary", "/api/tickets/child/parent", http.StatusNotFound, ""},
		{"unparent child --source primary --expected-parent epic-b", "/api/tickets/child/unparent-if", http.StatusMethodNotAllowed, ""},
		{"unparent child --source primary --expected-parent epic-b", "/api/tickets/child/unparent-if", http.StatusTemporaryRedirect, ""},
	} {
		t.Run(fmt.Sprintf("%s (%d)", tc.command, tc.status), func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if !assert.Equal(t, tc.path, r.URL.EscapedPath()) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/api/tickets/child/unparent")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			args := append([]string{"ticket"}, strings.Fields(tc.command)...)
			out, _, err := runCLISeparated(t, []string{"KONTORA_URL=" + srv.URL}, nil, args...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.EqualValues(t, 1, requests.Load())
		})
	}
}

func TestTicketRefusesInvalidOrOwnStageWritesBeforeRequests(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, "/api/tickets/self/archive", r.URL.Path)
		fmt.Fprint(w, `{"id":"self","status":"archived"}`)
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, config.TicketEnvVar + "=self-longer", config.StageEnvVar + "=implement"}
	for _, tc := range []struct{ command, want string }{
		{"lookup test", "--scope"},
		{"lookup --scope primary --limit 0", "invalid ticket search"},
		{"detail self", "--source"},
		{"detail --source ../other self", "--source"},
		{"claim self --source primary --revision old", "secondary source"},
		{"claim self --source team", "--revision"},
		{"claim self --source team --revision old --revision new", "--revision must appear only once"},
		{"archive self --source primary --source team", "--source must appear only once"},
		{"archive self", "requires --source primary"},
		{"restore self --source team", "requires --source primary"},
		{"reparent child --source primary", "requires an exact epic ID"},
		{"unparent child --source primary", "requires --expected-parent"},
		{"archive self-longer --source primary", "own ticket"},
		{"restore self-longer --source primary", "own ticket"},
		{"claim self-longer --source team --revision old", "own ticket"},
		{"reparent self-longer epic-a --source primary", "own ticket"},
		{"unparent self-longer --source primary --expected-parent epic-a", "own ticket"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			args := append([]string{"ticket"}, strings.Fields(tc.command)...)
			out, diagnostics, err := runCLISeparated(t, env, nil, args...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, diagnostics, tc.want)
		})
	}
	for _, sub := range []string{"claim", "archive", "restore", "reparent", "unparent"} {
		for _, args := range [][]string{{"ticket", sub, "-h"}, {"help", "ticket", sub}} {
			out, err := runCLI(t, env, args...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "Usage: kontora ticket "+sub)
			assert.Contains(t, out, "A stage agent cannot use this command on its own ticket.")
		}
	}
	assert.Zero(t, requests.Load())

	out, diagnostics, err := runCLISeparated(t, env, nil, "ticket", "archive", "self", "--source", "primary")
	require.NoError(t, err, diagnostics)
	assert.JSONEq(t, `{"id":"self","status":"archived"}`, out)
	assert.EqualValues(t, 1, requests.Load(), "a different exact ID can be a prefix of the stage's own ID")
}

func TestTicketLocalDaemonVerifiesSelectedBoard(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	var probes, lookups, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			probes.Add(1)
			fmt.Fprintf(w, `{"tickets_dir":%q}`, dir)
		case "POST /api/tickets/lookup":
			lookups.Add(1)
			fmt.Fprint(w, `{"tickets":[],"total":0}`)
		case "POST /api/tickets/archived/archive":
			writes.Add(1)
			fmt.Fprint(w, `{"id":"archived","status":"archived"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	data := fmt.Sprintf("tickets_dir: %q\nagents: {test: {binary: \"true\"}}\nweb: {host: %q, port: %s}\n", other, host, port)
	require.NoError(t, os.WriteFile(cfg, []byte(data), 0o600))
	disk := filepath.Join(dir, "archived.md")
	before := []byte("---\nid: archived\nstatus: done\n---\n# Disk copy\n")
	require.NoError(t, os.WriteFile(disk, before, 0o600))

	out, diagnostics, err := runCLISeparated(t, nil, nil, "ticket", "archive", "archived", "--source", "primary", "--config", cfg)
	require.Error(t, err)
	assert.Empty(t, out)
	assert.Contains(t, diagnostics, "does not match requested board")
	assert.Zero(t, writes.Load())

	out, diagnostics, err = runCLISeparated(t, nil, nil, "ticket", "lookup", "--scope", "primary", "--config", cfg, "--tickets-dir", dir)
	require.NoError(t, err, diagnostics)
	assert.JSONEq(t, `{"tickets":[],"total":0}`, out)
	assert.NoDirExists(t, filepath.Join(dir, ".kontora"), "metadata lookup must not take write admission")

	out, diagnostics, err = runCLISeparated(t, nil, nil, "ticket", "archive", "archived", "--source", "primary", "--config", cfg, "--tickets-dir", dir)
	require.NoError(t, err, diagnostics)
	assert.JSONEq(t, `{"id":"archived","status":"archived"}`, out)
	assert.EqualValues(t, 3, probes.Load())
	assert.EqualValues(t, 1, lookups.Load())
	assert.EqualValues(t, 1, writes.Load())
	contents, err := os.ReadFile(disk)
	require.NoError(t, err)
	assert.Equal(t, before, contents, "the CLI must not mutate disk")
}
