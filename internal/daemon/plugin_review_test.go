package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestPluginProjectReviewOptIn(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{
		"acme/implicit": {Path: h.repoDir},
		"pilot":         {Path: t.TempDir(), GitHubRepo: "Acme/Widget", ReviewEvidence: true},
	}
	raw := readPluginResource(t, h.newDaemon(h.cfg), "projects.list", `{}`)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &rows))
	require.Len(t, rows, 2)
	require.Equal(t, "acme/implicit", rows[0]["name"])
	require.NotContains(t, rows[0], "github_repo")
	require.Equal(t, false, rows[0]["review_evidence"])
	require.Equal(t, "Acme/Widget", rows[1]["github_repo"])
	require.Equal(t, true, rows[1]["review_evidence"])
}

func TestPluginReviewCacheExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache pluginViewCache
		key := pluginViewKey{reportID: "review-1"}
		deadline := time.Now().Add(2 * time.Second).Unix()
		calls := 0
		render := func() (pluginwire.ViewResponse, error) {
			calls++
			if calls == 1 {
				return pluginwire.ViewResponse{ExpiresAt: deadline}, nil
			}
			return pluginwire.ViewResponse{}, nil
		}
		for i := range 3 {
			model, err := cache.load(t.Context(), key, render)
			require.NoError(t, err)
			if i < 2 {
				require.Equal(t, deadline, model.ExpiresAt)
				require.Equal(t, 1, calls)
				time.Sleep(time.Second)
			} else {
				require.Zero(t, model.ExpiresAt)
				require.Equal(t, 2, calls)
			}
		}
		cache.invalidate()
		_, err := cache.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
			return pluginwire.ViewResponse{ExpiresAt: deadline}, nil
		})
		require.ErrorContains(t, err, "conflict")
	})
}

func TestPluginReviewInspection(t *testing.T) {
	const id = "tst-plugin-review"
	h := newHarness(t)
	h.cfg.Projects = reviewTestProject(h.repoDir)
	h.writeTicket(id+".md", h.taskMD(id, "done", "one-stage"))
	tk := h.readTask(id + ".md")
	wt := t.TempDir()
	writeReviewFiles(t, wt, "review.md", false)
	var history []ticket.HistoryEntry
	for run := range 2 {
		stage := filepath.Join(wt, fmt.Sprintf("stage-%d", run))
		require.NoError(t, (session.ReviewStage{Markdown: "review.md", External: &session.ReviewExternalRef{Repo: "acme/widget", PR: 42}}).Write(stage))
		r, err := saveReview(h.cfg, tk, wt, "pilot", agentRun{ReviewStage: stage}, "review", run)
		require.NoError(t, err)
		require.NotNil(t, r)
		history = append(history, ticket.HistoryEntry{Stage: "review", Run: run, Review: r})
	}
	require.NoError(t, tk.SetField("history", history))
	data, err := tk.Marshal()
	require.NoError(t, err)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, id, string(data))
	loadPeerCommandPlugin(t, d, `
local function check(r)
  assert(r.stage=='review' and r.project=='pilot' and r.external.repository=='acme/widget' and r.external.review_id=='42')
  assert(not r.captures and not r.markdown)
  return r.id..':'..r.run
end
return k.plugin{name='ci',api_version=2,permissions={'tickets.read'},required_features={'view_controls','review_report'},
 commands={{id='check',label='Check',scope='ticket',result={{name='selected',type='string'}},
   run=function(i) return {selected=i.review and check(i.review) or 'none'} end}},
 views={{id='ordinary',kind='workflow_evidence',label='Ordinary',render=function(i)
   assert(not i.tickets[1].review) return {components={{type='text',text='ordinary'}}} end},
 {id='report',kind='workflow_evidence',label='Report',features={'view_controls','review_report'},commands={'check'},
   render=function(i) return {components={{type='button',command='check',label=check(i.tickets[1].review)}}} end}}}`, "tickets.read")
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, id)
	require.NoError(t, err)
	view := pluginwire.ViewRequest{Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: "ci/report", Tickets: []string{id}}
	_, err = d.PluginView(ctx, view)
	require.Error(t, err)
	view.ReportID = "review-unknown"
	_, err = d.PluginView(ctx, view)
	require.Error(t, err)
	view.View = "ci/ordinary"
	view.ReportID = history[0].Review.ID
	_, err = d.PluginView(ctx, view)
	require.Error(t, err)
	view.ReportID = ""
	_, err = d.PluginView(ctx, view)
	require.NoError(t, err)
	view.View = "ci/report"
	var control pluginwire.Component
	for _, run := range []int{0, 1, 0} {
		view.ReportID = history[run].Review.ID
		model, err := d.PluginView(ctx, view)
		require.NoError(t, err)
		require.Len(t, model.Components, 1)
		control = model.Components[0]
		require.Equal(t, fmt.Sprintf("%s:%d", view.ReportID, run), control.Label)
	}
	req := pluginwire.CommandRequest{Board: view.Board, Revision: view.Revision, Source: view.Source, Ticket: id,
		TargetRevision: catalog.TargetRevision, Command: control.Command, RequestID: "selected",
		Inspection: &pluginwire.ControlInspection{View: view.View, Tickets: view.Tickets, Control: control}}
	for _, wrong := range []string{"", history[1].Review.ID} {
		req.Inspection.ReportID = wrong
		_, err := d.RunPlugin(ctx, req)
		require.ErrorContains(t, err, "conflict")
	}
	req.Inspection.ReportID = view.ReportID
	peer := remoteActionAPI{base: startPluginCommandPeer(t, d), token: "first"}
	headers := http.Header{"X-Kontora-Board": {"owner"}}
	peer.requestWithHeaders(t, "POST", "view", view, headers, http.StatusForbidden, nil)
	peer.requestWithHeaders(t, "POST", "run", req, headers, http.StatusForbidden, nil)
	direct := req
	direct.RequestID, direct.Inspection = "direct", nil
	out, err := d.RunPlugin(ctx, direct)
	require.NoError(t, err)
	require.JSONEq(t, `{"selected":"none"}`, string(out.Result))
	out, err = d.RunPlugin(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)
	require.JSONEq(t, fmt.Sprintf(`{"selected":%q}`, control.Label), string(out.Result))

	// Remove only the receipt while queued. Neither the ticket revision nor
	// the plugin generation changes, but dispatch must no longer be allowed.
	release := holdPluginCommand(t, d, req.Command)
	defer release()
	req.RequestID = "queued"
	done := make(chan error, 1)
	go func() {
		out, err := d.RunPlugin(ctx, req)
		if err == nil && (out.Error == nil || out.Error.Code != "conflict") {
			err = fmt.Errorf("expected queued conflict, got %+v", out)
		}
		done <- err
	}()
	require.Eventually(t, func() bool {
		_, err := d.PluginRequest(ctx, req.RequestID)
		return err == nil
	}, 4*time.Second, 10*time.Millisecond)
	require.NoError(t, os.Remove(filepath.Join(reviewRoot(h.cfg), view.ReportID, "receipt")))
	_, err = d.PluginView(ctx, view)
	require.Error(t, err, "cache hit must reverify the selected report")
	release()
	require.NoError(t, <-done)
}
