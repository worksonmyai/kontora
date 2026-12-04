package main

import (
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
	var reloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			fmt.Fprintf(w, `{"tickets_dir":%q}`, dir)
		case "GET /api/plugins":
			fmt.Fprint(w, `[{"name":"ci","status":"loaded"}]`)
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
	require.Contains(t, out, `"name": "ci"`)
	require.Contains(t, out, `"status": "loaded"`)
	out, err = runCLI(t, nil, "plugin", "reload", "ci", "--config", path)
	require.NoError(t, err, out)
	require.EqualValues(t, 1, reloads.Load())
}
