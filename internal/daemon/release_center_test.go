package daemon

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestReleaseCenterLostReply(t *testing.T) {
	h := newReloadHarness(t)
	ctx := t.Context()
	var calls atomic.Int32
	secondCheck := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		switch calls.Add(1) {
		case 1:
			assert.Equal(t, "/checks/1", r.RequestURI)
		case 2:
			// Stop after the first checkpoint, with the second GET in flight.
			assert.Equal(t, "/checks/2", r.RequestURI)
			close(secondCheck)
			<-r.Context().Done()
			return
		case 3:
			assert.Equal(t, "/checks/2", r.RequestURI, "restart should resume from the checkpoint")
		default:
			t.Errorf("unexpected provider request: %s %s", r.Method, r.RequestURI)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ready":true}`))
	}))
	t.Cleanup(provider.Close)

	dir := t.TempDir()
	archive, store := filepath.Join(dir, "release-center.tar"), filepath.Join(dir, "plugins")
	digest, err := packagefs.Pack("../../docs/examples/plugins/release-center", archive)
	require.NoError(t, err)
	installed, err := packagefs.Install(archive, digest, store)
	require.NoError(t, err)
	h.writeConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
projects: {demo: {path: %q}}
plugins_dir: %q
plugins:
  releases:
    package: %q
    grants: [tickets.read, jobs.run]
    providers:
      http:
        readiness: {origin: %q, methods: [GET]}
`, h.repoDir, store, installed, provider.URL)}))
	maintenance := cli.PluginMaintenance{Configs: []string{h.configPath}}
	opts := cli.PluginAppOptions{Instance: "releases", Prefix: "rel", Project: "demo", Agent: "agent1"}
	preview, err := maintenance.App(opts)
	require.NoError(t, err)
	for _, name := range []string{"rel-draft", "rel-review", "rel-ship"} {
		require.Contains(t, preview, name)
	}
	_, reviewed, ok := strings.Cut(preview, "Preview digest: ")
	require.True(t, ok)
	maintenance.Apply, opts.Digest = true, reviewed
	_, err = maintenance.App(opts)
	require.NoError(t, err)

	start := func() (*Daemon, func()) {
		t.Helper()
		cfg, plugins, err := (configload.Loader{}).LoadPlugins(ctx, h.configPath)
		require.NoError(t, err)
		require.Equal(t, "rel-ship", cfg.Templates["rel-draft"].Pipeline)
		d := h.newDaemon(cfg, WithLoadedPlugins(plugins), WithConfigPath(h.configPath), WithLockPath(config.DaemonLockPathForConfig(h.configPath)))
		return d, runDaemon(t, d)
	}
	tickets := map[string]string{}
	for id, title := range map[string]string{"a": "Release C", "b": "Release A", "c": "Release B", "d": "Unrelated"} {
		md := strings.Replace(h.taskMD(id, "open", "rel-ship"), "Test ticket "+id, title, 1)
		tickets[h.writeTicket(id+".md", md)] = md
	}
	d, stop := start()
	features := []string{"view_queries", "rich_views", "jobs"}
	catalog, err := d.pluginCatalog(ctx, "", features)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(catalog.Views, func(v pluginwire.ViewDescriptor) bool {
		return v.ID == "releases/list" && v.Kind == "page" && v.Toolbar
	}))
	require.True(t, slices.ContainsFunc(catalog.Commands, func(c pluginwire.CommandDescriptor) bool {
		return c.ID == "releases/scan" && c.Scope == "board" && c.Confirmation != "" && c.Job == "readiness"
	}))
	view := pluginwire.ViewRequest{Features: features, Board: catalog.Board, Revision: catalog.Revision, Source: "primary",
		View: "releases/list", Query: &pluginwire.PageQuery{Text: "release", Project: "demo", Status: "open", Sort: "title"}}
	first, err := d.PluginView(ctx, view)
	require.NoError(t, err)
	require.NotNil(t, first.Page)
	require.Equal(t, 3, first.Page.Total)
	require.NotEmpty(t, first.Page.Next)
	require.Equal(t, [][]string{{"b", "Release A"}, {"c", "Release B"}}, releaseCenterRows(t, first.Components))
	view.Query.Cursor = first.Page.Next
	last, err := d.PluginView(ctx, view)
	require.NoError(t, err)
	require.NotNil(t, last.Page)
	require.Empty(t, last.Page.Next)
	require.Equal(t, [][]string{{"a", "Release C"}}, releaseCenterRows(t, last.Components))
	details, err := d.PluginView(ctx, pluginwire.ViewRequest{Features: features, Board: catalog.Board, Revision: catalog.Revision,
		Source: "primary", View: "releases/details", Tickets: []string{"a"}})
	require.NoError(t, err)
	require.NotEmpty(t, details.Components)
	require.Zero(t, calls.Load(), "opening views must not start a scan")

	var scan pluginwire.Component
	pluginwire.WalkControls(last.Components, func(c pluginwire.Component) {
		if c.Command == "releases/scan" {
			scan = c
		}
	})
	require.NotEmpty(t, scan.Command)
	req := pluginwire.CommandRequest{Features: features, Board: catalog.Board, Revision: catalog.Revision, Source: "primary",
		Command: scan.Command, RequestID: rand.Text(), Confirmed: true,
		Inspection: &pluginwire.ControlInspection{View: view.View, Page: last.Page, Control: scan}}
	checked, err := d.checkCommand(ctx, req)
	require.NoError(t, err)
	d.mu.Lock()
	original := d.tickets["a"].modTime
	d.refreshTicketModTimeLocked("a", original.Add(time.Second))
	d.mu.Unlock()
	input, err := json.Marshal(req)
	require.NoError(t, err)
	_, err = d.admitPluginJob(req, checked, input)
	require.ErrorIs(t, err, errJobPageChanged)
	_, err = d.RunPlugin(ctx, req)
	require.ErrorContains(t, err, "conflict")
	_, err = d.PluginRequest(ctx, req.RequestID)
	require.ErrorContains(t, err, "not_found")
	d.mu.Lock()
	d.refreshTicketModTimeLocked("a", original)
	d.mu.Unlock()
	_, err = d.RunPlugin(ctx, req) // The client loses the reply and has only its request ID.
	require.NoError(t, err)
	select {
	case <-secondCheck:
	case <-time.After(10 * time.Second):
		t.Fatal("scan did not reach the second readiness check")
	}
	before, err := d.PluginJobs(ctx)
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.Equal(t, req.RequestID, before[0].RequestID)
	require.NotEmpty(t, before[0].Progress)
	stop()

	restarted, stop := start()
	reply, err := restarted.PluginRequest(ctx, req.RequestID)
	require.NoError(t, err)
	require.Equal(t, "complete", reply.Status)
	require.JSONEq(t, fmt.Sprintf(`{"job_id":%q}`, before[0].ID), string(reply.Result))
	req.Features = nil
	require.Equal(t, before[0].ID, launchJob(t, restarted, req), "replay without a launcher in the client catalog")
	completed := awaitJob(t, restarted, before[0].ID, "complete")
	require.Equal(t, "Ready", completed.Result)
	panel, err := restarted.PluginJobs(ctx)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.JobStatus{completed}, panel)
	stop()

	// No approval, workflow transition or deployment request accompanies readiness.
	require.EqualValues(t, 3, calls.Load())
	files, err := filepath.Glob(filepath.Join(h.tasksDir, "*.md"))
	require.NoError(t, err)
	require.Len(t, files, len(tickets))
	for path, original := range tickets {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, original, string(got), path)
	}
}

func releaseCenterRows(t *testing.T, components []pluginwire.Component) [][]string {
	t.Helper()
	var rows [][]string
	for _, c := range components {
		if c.Type == "table" {
			for _, row := range c.Rows {
				require.GreaterOrEqual(t, len(row), 2)
				rows = append(rows, row[:2])
			}
		}
		rows = append(rows, releaseCenterRows(t, c.Children)...)
	}
	return rows
}
