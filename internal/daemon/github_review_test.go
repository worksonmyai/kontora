package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestGitHubReviewArchive(t *testing.T) {
	const (
		id       = "tst-github-review"
		head     = "0123456789abcdef0123456789abcdef01234567"
		advanced = "abcdef0123456789abcdef0123456789abcdef01"
		pull     = "/repos/acme/widget/pulls/42"
		commit   = "/repos/acme/widget/commits/" + head
		checks   = commit + "/check-runs?per_page=100&page=1"
		statuses = commit + "/statuses?per_page=100&page=1"
	)
	var mu sync.Mutex
	var requests []string
	var pulls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.RequestURI)
		if r.Method != http.MethodGet || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("Cookie")) != 0 {
			t.Error("expected anonymous GET")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.RequestURI {
		case pull:
			sha := head
			pulls++
			if pulls == 4 { // The second refresh races a push at its final head check.
				sha = advanced
			}
			fmt.Fprintf(w, `{"number":42,"head":{"sha":%q,"repo":{"full_name":"acme/widget"}},"base":{"repo":{"full_name":"acme/widget"}}}`, sha)
		case checks:
			fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":1,"name":"build","head_sha":%q,"status":"completed","conclusion":"success","app":{"id":12}}]}`, head)
		case statuses:
			fmt.Fprintf(w, `[{"id":2,"context":"test","sha":%q,"state":"success"}]`, head)
		default:
			t.Errorf("unexpected provider request: %s", r.RequestURI)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	requireRefreshes := func(n int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, requests, 4*n)
		for i := 0; i < len(requests); i += 4 {
			require.Equal(t, pull, requests[i])
			require.ElementsMatch(t, []string{checks, statuses}, requests[i+1:i+3])
			require.Equal(t, pull, requests[i+3])
		}
	}

	h := newReloadHarness(t)
	h.cfg.Projects = reviewTestProject(h.repoDir)
	archive := filepath.Join(t.TempDir(), "github-review.tar")
	digest, err := packagefs.Pack("../../plugins/github-review", archive)
	require.NoError(t, err)
	h.cfg.PluginsDir = t.TempDir()
	pkg, err := packagefs.Install(archive, digest, h.cfg.PluginsDir)
	require.NoError(t, err)
	h.cfg.Plugins = map[string]config.Plugin{"github-review": {
		Package: pkg,
		Grants:  []string{"tickets.read", "config.read", "state.read", "state.write"},
		Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
			"github": {Origin: server.URL, Methods: []string{http.MethodGet}},
		}},
	}}
	h.cfg.Web.Enabled = new(false)
	configText := func() string {
		t.Helper()
		data, err := yaml.Marshal(h.cfg)
		require.NoError(t, err)
		return string(data)
	}

	// Two accepted reports share the project, PR and checkout but not a snapshot.
	path := h.writeTicket(id+".md", h.taskMD(id, "done", "one-stage"))
	tk := h.readTask(id + ".md")
	writeReviewFiles(t, h.repoDir, "review.md", false)
	var history []ticket.HistoryEntry
	for run := range 2 {
		stage := filepath.Join(t.TempDir(), "stage")
		report := session.ReviewStage{
			Markdown: "review.md", Images: []string{"screen.png"},
			External: &session.ReviewExternalRef{Repo: "acme/widget", PR: 42},
		}
		require.NoError(t, report.Write(stage))
		r, err := saveReview(h.cfg, tk, h.repoDir, "pilot", agentRun{ReviewStage: stage}, "step1", run)
		require.NoError(t, err)
		require.NotNil(t, r)
		require.NotEmpty(t, r.Head)
		history = append(history, ticket.HistoryEntry{Stage: "step1", Run: run, Review: r})
	}
	require.NoError(t, tk.SetField("history", history))
	before, err := tk.Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, before, 0o600))
	d := h.newDaemonWithConfig(t, configText(), WithDebounce(time.Hour))
	runDaemon(t, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, id)
	require.NoError(t, err)
	require.Len(t, catalog.Commands, 1)
	require.Equal(t, "github-review/refresh", catalog.Commands[0].ID)
	require.Equal(t, "ticket", catalog.Commands[0].Scope)
	require.Len(t, catalog.Views, 1)
	require.Equal(t, "github-review/checks", catalog.Views[0].ID)
	require.Equal(t, "workflow_evidence", catalog.Views[0].Kind)
	require.ElementsMatch(t, []string{"view_controls", "review_report"}, catalog.Views[0].Features)

	inspect := func(run int) (string, pluginwire.CommandRequest) {
		t.Helper()
		view := pluginwire.ViewRequest{
			Board: catalog.Board, Revision: catalog.Revision, Source: "primary",
			View: catalog.Views[0].ID, Tickets: []string{id}, ReportID: history[run].Review.ID,
		}
		model, err := d.PluginView(ctx, view)
		require.NoError(t, err)
		var text []string
		var button pluginwire.Component
		for _, c := range model.Components {
			text = append(text, c.Text)
			if c.Type == "button" {
				button = c
			}
		}
		require.NotEmpty(t, button.ReportBinding)
		require.Equal(t, pluginwire.Component{Type: "button", Label: "Refresh checks", Command: "github-review/refresh", Ticket: id, ReportBinding: button.ReportBinding}, button)
		if strings.Contains(strings.Join(text, "\n"), "Checks: passed") {
			require.InDelta(t, time.Now().Add(2*time.Minute).Unix(), model.ExpiresAt, 10)
		} else {
			require.Zero(t, model.ExpiresAt)
		}
		return strings.Join(text, "\n"), pluginwire.CommandRequest{
			Board: view.Board, Revision: view.Revision, Source: view.Source,
			Ticket: id, TargetRevision: model.TargetRevisions[id], Command: button.Command,
			Inspection: &pluginwire.ControlInspection{View: view.View, Tickets: view.Tickets, ReportID: view.ReportID, Control: button},
		}
	}
	refresh := func(req pluginwire.CommandRequest, requestID, want string) {
		t.Helper()
		req.RequestID = requestID
		out, err := d.RunPlugin(ctx, req)
		require.NoError(t, err)
		require.Equal(t, "complete", out.Status, "%v", out.Error)
		require.JSONEq(t, fmt.Sprintf(`{"status":%q}`, want), string(out.Result))
	}

	text, req := inspect(0)
	require.Contains(t, text, "Not fetched")
	// Both reports have exactly the same Lua button. Only the host binding differs.
	forged := req
	inspection := *req.Inspection
	inspection.ReportID = history[1].Review.ID
	forged.RequestID, forged.Inspection = "swapped", &inspection
	_, err = d.RunPlugin(ctx, forged)
	require.ErrorContains(t, err, "conflict")
	requireRefreshes(0)
	refresh(req, "first", "passed")
	text, req = inspect(0)
	require.Contains(t, text, "Checks: passed")
	require.Contains(t, text, history[0].Review.Head)
	require.Contains(t, text, head)
	require.Contains(t, text, "Mismatch")
	refresh(req, "still-fresh", "passed") // New command, not a receipt replay.

	text, req = inspect(1)
	require.Contains(t, text, "Not fetched")
	requireRefreshes(1)
	refresh(req, "second", "stale")
	text, _ = inspect(1)
	require.Contains(t, text, "Checks: stale")
	require.Contains(t, text, advanced)
	require.Contains(t, text, head)
	require.NotContains(t, text, "passed")
	text, _ = inspect(0)
	require.Contains(t, text, "Checks: passed")
	requireRefreshes(2)

	// Changing only the provider must not reuse the previous provider's pass.
	other := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(other.Close)
	switchProvider := func(origin string) {
		t.Helper()
		h.cfg.Plugins["github-review"].Providers.HTTP["github"] = pluginwire.HTTPProvider{Origin: origin, Methods: []string{http.MethodGet}}
		h.writeConfigAtomic(t, configText())
		require.NoError(t, d.reloadConfig())
		catalog, err = d.PluginCatalog(ctx, id)
		require.NoError(t, err)
	}
	switchProvider(other.URL)
	text, _ = inspect(0)
	require.Contains(t, text, "Not fetched")
	switchProvider(server.URL)
	text, req = inspect(0)
	require.Contains(t, text, "Checks: passed")

	// Reload after inspection. Keep review evidence enabled, revoking only the mapping.
	project := h.cfg.Projects["pilot"]
	project.GitHubRepo = ""
	h.cfg.Projects["pilot"] = project
	h.writeConfigAtomic(t, configText())
	require.NoError(t, d.reloadConfig())
	req.RequestID = "old-mapping"
	_, err = d.RunPlugin(ctx, req)
	require.ErrorContains(t, err, "conflict")
	text, req = inspect(0)
	require.Contains(t, text, "Not fetched", "a revoked mapping must hide the old snapshot even before dispatch")
	refresh(req, "removed", "unavailable")
	text, _ = inspect(0)
	require.NotContains(t, text, "passed")
	requireRefreshes(2)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after, "viewing and refreshing must not change accepted evidence or workflow state")
}
