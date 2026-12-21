package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestReviewAccess(t *testing.T) {
	const id = "tst-access"
	h := newHarness(t)
	h.cfg.Projects = reviewTestProject(h.repoDir)
	path := h.writeTicket(id+".md", h.taskMD(id, "done", "one-stage"))
	tk := h.readTask(id + ".md")
	wt := t.TempDir()
	writeReviewFiles(t, wt, "review.md", false)
	stage := filepath.Join(wt, "stage")
	require.NoError(t, (session.ReviewStage{Markdown: "review.md", Images: []string{"screen.png"},
		External: &session.ReviewExternalRef{Repo: "acme/widget", PR: 42}}).Write(stage))
	legacy, err := saveReview(h.cfg, tk, wt, "pilot", agentRun{ReviewStage: stage}, "review", 0)
	require.NoError(t, err)
	require.NotNil(t, legacy)

	inv := session.Invocation{ID: "inv-access", Worktree: wt, ResultPath: filepath.Join(h.logsDir, id, "results", "inv-access.json")}
	out := &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Review", Path: "review.md"}}, Artifacts: []runoutput.Artifact{{Name: "Screen", Path: "screen.png"}, {Name: "Other", Path: "other.txt"}}}
	require.NoError(t, os.WriteFile(filepath.Join(wt, "other.txt"), []byte("ordinary output"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "review.md"), []byte("# Second\n"), 0600))
	_, err = session.CaptureOutputs(inv, out)
	require.NoError(t, err)
	caps, err := session.ReadCaptures(inv, out)
	require.NoError(t, err)
	graph, err := saveReview(h.cfg, tk, wt, "pilot", agentRun{Execution: &executionRecord{Invocation: inv}, Outputs: out, Captures: caps}, "review", 1)
	require.NoError(t, err)
	require.NotNil(t, graph)
	require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{
		{Stage: "review", Review: legacy},
		{Stage: "review", Run: 1, InvocationID: inv.ID, RunOutcome: ticket.RunOutcomeComplete, Outputs: out, Captures: caps, Review: graph},
	}))
	original, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket(id+".md", string(original))
	require.NoError(t, os.RemoveAll(wt))
	// Deleting the valid ticket ID .reviews must not delete any report.
	require.NoError(t, os.RemoveAll(filepath.Join(h.logsDir, ".reviews")))
	// No in-memory ticket, worktree, stage or execution record survives.
	d := h.newDaemon(h.cfg)
	t.Run("board sharing logs", func(t *testing.T) {
		cfg := *h.cfg
		cfg.TicketsDir = t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfg.TicketsDir, id+".md"), original, 0600))
		other := h.newDaemon(&cfg)
		_, err := other.verifiedReview(id, legacy.ID)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
		_, _, err = other.OpenTicketCapture(t.Context(), id, inv.ID, graph.Markdown)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
	})
	t.Run("stripped graph review", func(t *testing.T) {
		changed := h.readTask(id + ".md")
		changed.History[1].Review = nil
		require.NoError(t, changed.SetField("history", changed.History))
		require.NoError(t, changed.DeleteField("created"))
		data, err := changed.Marshal()
		require.NoError(t, err)
		t.Cleanup(func() { h.writeTicket(id+".md", string(original)) })
		h.writeTicket(id+".md", string(data))
		for _, capture := range []string{graph.Markdown, graph.Images[0]} {
			_, _, err := d.OpenTicketCapture(t.Context(), id, inv.ID, capture)
			require.ErrorIs(t, err, web.ErrTicketNotFound)
		}
	})
	_, _, err = d.OpenTicketCapture(t.Context(), id, inv.ID, "artifacts-1")
	require.NoError(t, err, "ordinary captures in the same graph result do not need a receipt")
	_, err = d.verifiedReview(id, inv.ID)
	require.Error(t, err, "an invocation ID must not select a report")
	const other = "tst-copy"
	h.writeTicket(other+".md", strings.ReplaceAll(string(original), id, other))
	_, err = d.verifiedReview(other, legacy.ID)
	require.Error(t, err)
	_, _, err = d.OpenTicketCapture(t.Context(), other, legacy.ID, legacy.Markdown)
	require.ErrorIs(t, err, web.ErrTicketNotFound)

	for _, tc := range []struct {
		r                *ticket.ReviewEvidence
		key, text, wrong string
		run              int
	}{
		{legacy, legacy.ID, "# Review\n", "inv-unknown", 0},
		{graph, inv.ID, "# Second\n", graph.ID, 1},
	} {
		r := tc.r
		report, err := d.verifiedReview(id, r.ID)
		require.NoError(t, err)
		want := &pluginwire.ReviewReport{ID: r.ID, Stage: "review", Run: tc.run, Head: r.Head, Project: "pilot"}
		if tc.run == 0 {
			want.External = &pluginwire.ReviewReference{Repository: "acme/widget", ReviewID: "42"}
		}
		require.NotEmpty(t, report.ProjectRevision)
		want.ProjectRevision = report.ProjectRevision
		require.Equal(t, want, report)
		md, _, err := d.OpenTicketCapture(t.Context(), id, tc.key, r.Markdown)
		require.NoError(t, err)
		text, err := os.ReadFile(md)
		require.NoError(t, err)
		require.Equal(t, tc.text, string(text))
		image, _, err := d.OpenTicketCapture(t.Context(), id, tc.key, r.Images[0])
		require.NoError(t, err)
		_, _, err = d.OpenTicketCapture(t.Context(), id, tc.wrong, r.Markdown)
		require.ErrorIs(t, err, web.ErrTicketNotFound)

		denied := func(t *testing.T) {
			t.Helper()
			_, err := d.verifiedReview(id, r.ID)
			require.Error(t, err)
			_, _, err = d.OpenTicketCapture(t.Context(), id, tc.key, r.Markdown)
			require.ErrorIs(t, err, web.ErrTicketNotFound)
		}
		for name, file := range map[string]string{"receipt": filepath.Join(reviewRoot(h.cfg), r.ID, "receipt"), "image": image, "markdown": md} {
			t.Run(tc.key+"/"+name, func(t *testing.T) {
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, os.WriteFile(file, data, 0600)) })
				require.NoError(t, os.WriteFile(file, bytes.Repeat([]byte{'x'}, len(data)), 0600))
				denied(t)
				require.NoError(t, os.Truncate(file, 0))
				denied(t)
				require.NoError(t, os.Remove(file))
				denied(t)
			})
		}
		for name, change := range map[string]func(*ticket.Ticket) error{
			"missing generation": func(tk *ticket.Ticket) error { return tk.DeleteField("created") },
			"imported":           func(tk *ticket.Ticket) error { return tk.SetField("imported_history_count", 2) },
			"failed": func(tk *ticket.Ticket) error {
				tk.History[tc.run].RunOutcome = ticket.RunOutcomeFailed
				return tk.SetField("history", tk.History)
			},
			"nonzero exit": func(tk *ticket.Ticket) error {
				tk.History[tc.run].ExitCode = 1
				return tk.SetField("history", tk.History)
			},
			"changed association": func(tk *ticket.Ticket) error {
				tk.History[tc.run].Review.Head = "forged"
				return tk.SetField("history", tk.History)
			},
		} {
			t.Run(tc.key+"/"+name, func(t *testing.T) {
				changed := h.readTask(id + ".md")
				require.NoError(t, change(changed))
				data, err := changed.Marshal()
				require.NoError(t, err)
				t.Cleanup(func() { h.writeTicket(id+".md", string(original)) })
				h.writeTicket(id+".md", string(data))
				denied(t)
			})
		}
		require.NoError(t, os.Remove(path))
		denied(t)
		h.writeTicket(id+".md", strings.Replace(string(original), "2026-01-01", "2026-01-02", 1))
		denied(t)
		h.writeTicket(id+".md", string(original))
	}

	for _, tc := range []struct {
		name     string
		projects map[string]config.Project
		allowed  bool
	}{
		{"removed", nil, false},
		{"disabled", map[string]config.Project{"pilot": {Path: h.repoDir}}, false},
		{"renamed", map[string]config.Project{"other": {Path: h.repoDir, ReviewEvidence: true}}, false},
		{"repository checked by Lua", map[string]config.Project{"pilot": {Path: h.repoDir, ReviewEvidence: true, GitHubRepo: "other/repo"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *h.cfg
			cfg.Projects = tc.projects
			d.cfg.Store(&cfg)
			_, err := d.verifiedReview(id, legacy.ID)
			require.Equal(t, tc.allowed, err == nil)
		})
	}
}

func TestReviewHistoryProjection(t *testing.T) {
	tk := &ticket.Ticket{Kontora: true, ImportedHistoryCount: 1, History: []ticket.HistoryEntry{
		{Review: &ticket.ReviewEvidence{ID: "imported"}},
		{Review: &ticket.ReviewEvidence{ID: "local", Images: []string{"artifacts-0"}}},
	}}
	v := app.BuildView(&config.Config{}, tk, true)
	require.Nil(t, v.History[0].Review)
	require.Equal(t, tk.History[1].Review, v.History[1].Review)
	tk.History[1].Review.Images[0] = "changed"
	data, err := json.Marshal(web.TicketInfoFromView(v).History)
	require.NoError(t, err)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal(data, &rows))
	require.NotContains(t, rows[0], "review")
	require.Equal(t, "local", rows[1]["review"].(map[string]any)["id"])
	require.Contains(t, string(data), "artifacts-0")
}
