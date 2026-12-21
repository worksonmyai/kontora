package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginDaemonCommandsWithInvalidDraft(t *testing.T) {
	dir := t.TempDir()
	const row = `{"name":"ci","path":"ci.lua","bundled":false,"status":"error","last_error":"bad config",
  "calls":8,"errors":3,"timeouts":1,"state_resets":0,"events_dropped":2,"callback_failures":1,
  "events":["status_changed"],"subscriptions":[{"id":"ci/observe","event":"note_added","durable":false},{"id":"ci/save","event":"ticket_created","durable":true}],
  "active_runtime":{"install_id":"runtime1","name":"builds","version":"2","api_version":2,
    "source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
  "reload_error":{"message":"bad config","scope":"config"},"last_registry_queue_delay_ms":4.5,"last_event_queue_delay_ms":0}`
	var reloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			fmt.Fprintf(w, `{"tickets_dir":%q}`, dir)
		case "GET /api/plugins":
			fmt.Fprint(w, "["+row+"]")
		case "POST /api/plugins/ci/reload":
			reloads.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	path := filepath.Join(dir, "config.yaml")
	text := fmt.Sprintf("agents: {claude: {binary: 'true'}}\ndefault_agent: missing\ntickets_dir: %q\nweb: {port: %s}\n", dir, port)
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

	out, err := runCLI(t, nil, "plugin", "list", "--config", path)
	require.NoError(t, err, out)
	var rows []json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.NotEmpty(t, rows)
	require.JSONEq(t, row, string(rows[0]))
	out, err = runCLI(t, nil, "plugin", "reload", "ci", "--config", path)
	require.NoError(t, err, out)
	require.EqualValues(t, 1, reloads.Load())
}
