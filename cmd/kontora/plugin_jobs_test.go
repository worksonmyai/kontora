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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginJobsCLI(t *testing.T) {
	const running = `{"id":"J-1","request_id":"R-1","plugin":"ci","job":"scan","status":"running","attempt":2,"progress":"2 of 4"}`
	const complete = `{"id":"J-1","request_id":"R-1","plugin":"ci","job":"scan","status":"complete","attempt":3,"result":"ready"}`
	const cancelled = `{"id":"J-2","request_id":"R-2","plugin":"ci","job":"scan","status":"cancelled","attempt":0}`
	const receipt = `{"request_id":"R-1","status":"complete","result":{"job_id":"J-1"}}`
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/catalog":
			assert.Equal(t, "jobs", r.Header.Get("X-Kontora-Plugin-Features"))
			if posts.Load() != 0 {
				fmt.Fprint(w, `{"board":"b","revision":"new","commands":[]}`)
				return
			}
			fmt.Fprint(w, `{"board":"b","revision":"v1","commands":[{"id":"ci/start","scope":"board","job":"scan","confirmation":"Start scan?"}]}`)
		case "POST /api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			if posts.Add(1) == 1 {
				assert.Equal(t, []string{"jobs"}, req.Features)
			} else {
				assert.Nil(t, req.Features)
			}
			assert.Equal(t, "v1", req.Revision)
			assert.Equal(t, "R-1", req.RequestID)
			assert.True(t, req.Confirmed)
			fmt.Fprint(w, receipt)
		case "GET /api/plugins/requests/R-1":
			fmt.Fprint(w, receipt)
		case "GET /api/plugins/jobs":
			fmt.Fprint(w, "["+running+"]")
		case "GET /api/plugins/jobs/J-1":
			fmt.Fprint(w, strings.TrimSuffix(complete, "}")+`,"checkpoint":"private"}`)
		case "POST /api/plugins/jobs/J-2/cancel":
			fmt.Fprint(w, cancelled)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=credential"}
	out, err := runCLI(t, env, "plugin", "run", "ci/start")
	require.Error(t, err)
	require.Contains(t, out, "Start scan?")
	for range 2 {
		out, stderr, err := runCLISeparated(t, env, nil, "plugin", "run", "ci/start", "--confirm", "--revision=v1", "--request-id=R-1")
		require.NoError(t, err, stderr)
		require.JSONEq(t, receipt, out)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"request", "R-1"}, receipt},
		{[]string{"jobs"}, "[" + running + "]"},
		{[]string{"job", "J-1"}, complete},
		{[]string{"cancel-job", "J-2"}, cancelled},
	} {
		out, err := runCLI(t, env, append([]string{"plugin"}, tc.args...)...)
		require.NoError(t, err, out)
		require.JSONEq(t, tc.want, out)
	}
	require.EqualValues(t, 2, posts.Load())
}

func TestPluginJobRemovalBlockers(t *testing.T) {
	dir := t.TempDir()
	plugins := filepath.Join(dir, "plugins")
	source, archive := filepath.Join(dir, "ci.lua"), filepath.Join(dir, "ci.tar")
	require.NoError(t, os.WriteFile(source, []byte(`error("never load")`), 0600))
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	rel, err := packagefs.Install(archive, digest, plugins)
	require.NoError(t, err)
	path := filepath.Join(dir, "config.yaml")
	other := filepath.Join(t.TempDir(), "other.yaml")
	base := fmt.Sprintf("agents: {claude: {binary: claude}}\ntickets_dir: %s\nlogs_dir: %s/logs\nplugins_dir: %s\n", t.TempDir(), dir, plugins)
	configured := base + "plugins: {ci: {package: " + rel + "}}\n"
	require.NoError(t, os.WriteFile(path, []byte(configured), 0600))
	require.NoError(t, os.WriteFile(other, []byte(base), 0600))
	// The current config no longer serves the board on which this job ran.
	store := jobs.Store{LockPath: config.DaemonLockPathForConfig(path), Board: strings.Repeat("a", 64)}
	status := pluginwire.JobStatus{ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", RequestID: "request-1", Plugin: "ci", Job: "scan", Status: "paused"}
	job := jobs.Record{
		JobStatus: status,
		Board:     store.Board, Command: "ci/start", Nonce: strings.Repeat("B", 26), Identity: strings.Repeat("c", 64),
		Digest: digest, Args: json.RawMessage(`{}`), Created: time.Now(), Updated: time.Now(),
	}
	require.NoError(t, store.Save(job))
	out, err := runCLI(t, nil, "plugin", "disable", "ci", "--config", path, "--apply")
	requirePluginExit1(t, err, out)
	require.Contains(t, out, job.ID)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, configured, string(got))

	require.NoError(t, os.WriteFile(path, []byte(base), 0600)) // manual edit
	backup := filepath.Join(dir, "backup.tar")
	args := []string{"plugin", "uninstall", strings.ToUpper(digest), "--config", other, "--config", path, "--plugins-dir", plugins, "--apply", "--exclusive", "--backup", backup}
	out, err = runCLI(t, nil, args...)
	requirePluginExit1(t, err, out)
	require.Contains(t, out, job.ID)
	require.FileExists(t, filepath.Join(plugins, rel))
	require.NoFileExists(t, backup)
	job.Status = "cancelled"
	require.NoError(t, store.Save(job))
	out, err = runCLI(t, nil, args...)
	require.NoError(t, err, out)
	require.FileExists(t, backup)
	require.NoFileExists(t, filepath.Join(plugins, rel))
}
