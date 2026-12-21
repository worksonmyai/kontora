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
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/web"
)

const cliFieldCatalog = `{"schema_revision":"s1","fields":{
	"p/level":{"name":"level","type":"string","enum":["low","high"],"filterable":true,"sortable":true},
	"p/size":{"name":"size","type":"int","filterable":true,"sortable":true},
	"p/flag":{"name":"flag","type":"bool","filterable":true},
	"p/text":{"name":"text","type":"string","filterable":true}}}`

func TestTicketFieldCommands(t *testing.T) {
	const state = `{"field_revision":"r1","schema_revision":"s1","fields":{"p/flag":false,"p/size":0,"p/text":""},"invalid":["p/level"]}`
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tickets":
			_, _ = io.WriteString(w, `{"tickets":[{"id":"t-1"}]}`)
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, cliFieldCatalog)
		case "GET /api/tickets/t-1/fields":
			_, _ = io.WriteString(w, state)
		case "POST /api/tickets/with-fields":
			assert.JSONEq(t, `{"title":"New","status":"todo","path":"/repo","schema_revision":"s1","fields":{"p/flag":false,"p/size":0,"p/text":"a=b","p/level":"high"}}`, string(body))
			_, _ = io.WriteString(w, `{"id":"t-1"}`)
		case "PUT /api/tickets/t-1/fields":
			if puts.Add(1) == 1 {
				assert.JSONEq(t, `{"field_revision":"r1","schema_revision":"s1","set":{"p/flag":false,"p/size":0,"p/text":""},"unset":["p/level"]}`, string(body))
				_, _ = io.WriteString(w, state)
				return
			}
			assert.JSONEq(t, `{"field_revision":"old","schema_revision":"s1","unset":["p/flag"]}`, string(body))
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"stale fields"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL}
	out, err := runCLI(t, env, "new", "--quiet", "--path", "/repo", "--status", "todo", "--field", "p/flag=false", "--field", "p/size=0", "--field", "p/text=a=b", "--field", "p/level=high", "New")
	require.NoError(t, err, out)
	assert.Equal(t, "t-1\n", out)
	out, err = runCLI(t, env, "view", "t-1", "--fields", "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, state, out)
	out, err = runCLI(t, env, "view", "t-1", "--fields")
	require.NoError(t, err, out)
	assert.Contains(t, out, "p/flag: false\np/size: 0\np/text: \"\"")
	assert.Contains(t, out, "p/level: invalid")
	out, err = runCLI(t, env, "update", "t-1", "--field", "p/flag=false", "--field", "p/size=0", "--field", "p/text=", "--unset-field", "p/level")
	require.NoError(t, err, out)
	assert.Contains(t, out, "t-1 updated")
	out, err = runCLI(t, env, "update", "t-1", "--unset-field", "p/flag", "--expected-field-revision", "old", "--expected-schema-revision", "s1")
	require.Error(t, err, out)
	assert.Contains(t, out, "stale fields")
	for _, args := range [][]string{
		{"new", "--path", "/repo", "--field", "p/size=1.5", "Bad"},
		{"new", "--path", "/repo", "--field", "p/flag=1", "Bad"},
		{"update", "t-1", "--field", "p/flag=false", "--field", "p/level=bad"},
		{"update", "t-1", "--field", "p/flag=true", "--unset-field", "p/flag"},
		{"update", "t-1", "--field", "p/flag=true", "--agent="},
		{"update", "t-1", "--unset-field", "p/text", "--expected-schema-revision", "s1"},
		{"update", "t-1", "--unset-field", "p/text", "--expected-schema-revision", "old", "--expected-field-revision", "r1"},
		{"view", "t-1", "--fields", "--body"},
		{"ls", "--sort-field", "p/flag"},
		{"ls", "--show-field", "p/unknown"},
	} {
		out, err := runCLI(t, env, args...)
		require.Error(t, err, "%v: %s", args, out)
	}
	assert.EqualValues(t, 2, puts.Load())
}

func TestTicketFieldConflictIsReadOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tickets":
			_, _ = io.WriteString(w, `{"tickets":[{"id":"t-1"}]}`)
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, cliFieldCatalog)
		case "GET /api/tickets/t-1/fields":
			_, _ = io.WriteString(w, `{"schema_revision":"s1","conflict":true}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL}
	out, err := runCLI(t, env, "view", "t-1", "--fields")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Conflicting plugin_fields storage")
	out, err = runCLI(t, env, "update", "t-1", "--field", "p/flag=true")
	require.Error(t, err, out)
	assert.Contains(t, out, "conflicting plugin_fields storage")
}

func TestTicketFieldNewInheritsLocalParentPath(t *testing.T) {
	board := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
		case "GET /api/tickets":
			_, _ = io.WriteString(w, `{"tickets":[{"id":"epic-123"}]}`)
		case "GET /api/tickets/epic-1":
			http.NotFound(w, r)
		case "GET /api/tickets/epic-123":
			_, _ = io.WriteString(w, `{"id":"epic-123","kind":"epic","path":"/parent/repo"}`)
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, cliFieldCatalog)
		case "POST /api/tickets/with-fields":
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"title":"Child","parent":"epic-123","path":"/parent/repo","fields":{"p/flag":true},"schema_revision":"s1"}`, string(body))
			_, _ = io.WriteString(w, `{"id":"child-1"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	content := fmt.Sprintf("tickets_dir: %q\nweb: {host: 127.0.0.1, port: %d}\n", board, srv.Listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, os.WriteFile(cfg, []byte(content), 0o600))
	out, err := runCLI(t, nil, "new", "--quiet", "--config", cfg, "--parent", "epic-1", "--field", "p/flag=true", "Child")
	require.NoError(t, err, out)
	assert.Equal(t, "child-1\n", out)
	out, err = runCLI(t, nil, "new", "--url", srv.URL, "--parent", "epic-1", "--field", "p/flag=true", "Child")
	require.Error(t, err, out)
	assert.Contains(t, out, "remote new requires --path")
}

func TestTicketFieldListSelectedDaemon(t *testing.T) {
	board := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: board})
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, cliFieldCatalog)
		case "POST /api/tickets/query-fields":
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"include_hidden":true,"schema_revision":"s1","fields":["p/size"],
				"field_filters":[{"key":"p/size","present":true},{"key":"p/text","present":false},{"key":"p/flag","equals":false},{"key":"p/level","in":["low","high"]}],
				"field_sort":{"key":"p/size","desc":true}}`, string(body))
			_, _ = io.WriteString(w, `[
				{"id":"t-hidden","status":"archived","fields":{"p/size":12}},
				{"id":"t-block","kontora":true,"status":"todo","ready":false,"fields":{"p/size":10}},
				{"id":"t-z","kontora":true,"status":"todo","ready":true,"fields":{"p/size":2}},
				{"id":"t-a","kontora":true,"status":"todo","ready":true,"fields":{"p/size":0}}]`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	// The rejected draft is not the schema source. --tickets-dir still has to match.
	content := fmt.Sprintf("tickets_dir: %q\nplugins: {p: {path: missing.lua}}\npipelines: [invalid]\nweb: {host: 127.0.0.1, port: %d}\n", t.TempDir(), srv.Listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, os.WriteFile(cfg, []byte(content), 0o600))
	args := []string{"ls", "--config", cfg, "--tickets-dir", board, "--field", "p/flag=false", "--field", "p/level=low", "--field", "p/level=high", "--has-field", "p/size", "--missing-field", "p/text", "--show-field", "p/size", "--sort-field", "p/size:desc", "--ready", "--limit", "1"}
	out, err := runCLI(t, nil, append(args, "--json")...)
	require.NoError(t, err, out)
	var items []cli.ListItem
	require.NoError(t, json.Unmarshal([]byte(out), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "t-z", items[0].ID)
	assert.Equal(t, float64(2), items[0].Fields["p/size"])
	out, err = runCLI(t, nil, args...)
	require.NoError(t, err, out)
	assert.Contains(t, out, "p/size")
	assert.Contains(t, out, "t-z")
	out, err = runCLI(t, nil, "ls", "--config", cfg, "--show-field", "p/size")
	require.Error(t, err)
	assert.Contains(t, out, "does not match requested board")
}

func TestTicketFieldTemplateRequiresConfirmedPreview(t *testing.T) {
	fixture := readTemplateParityFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			_, _ = w.Write(fixture.Config)
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, cliFieldCatalog)
		case "POST /api/templates/preview", "POST /api/templates/preview/with-fields":
			var req web.TemplateTicketRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, map[string]any{"p/flag": false}, req.Fields)
			assert.Equal(t, "s1", req.SchemaRevision)
			_, _ = io.WriteString(w, `{"preview_token":"token"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	out, err := runCLI(t, nil, "new", "--url", srv.URL, "--template", "implement-handoff", "--input", "feature=a", "--path", "/repo", "--field", "p/flag=false")
	require.Error(t, err)
	assert.Contains(t, out, "preview did not confirm")
}

func TestTicketFieldsNoOfflineFallback(t *testing.T) {
	board := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfg, fmt.Appendf(nil, "tickets_dir: %q\nweb: {enabled: false}\n", board), 0o600))
	for _, args := range [][]string{
		{"new", "--config", cfg, "--path", "/repo", "--field", "p/flag=true", "New"},
		{"update", "--config", cfg, "t-1", "--unset-field", "p/flag"},
		{"view", "--config", cfg, "t-1", "--fields"},
		{"ls", "--config", cfg, "--field", "p/flag=false"},
	} {
		out, err := runCLI(t, nil, args...)
		require.Error(t, err, out)
		assert.Contains(t, out, "local daemon API disabled")
	}
	files, err := os.ReadDir(board)
	require.NoError(t, err)
	assert.Empty(t, files)
}
