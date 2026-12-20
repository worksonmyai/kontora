package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

const reviewTestID = "tst-review"

func reviewTestTicket(h *testHarness, status, fields string) string {
	return strings.Replace(h.taskMD(reviewTestID, status, "one-stage"), "\n---\n", "\n"+fields+"---\n", 1)
}

func TestTicketOverview(t *testing.T) {
	const summary = "summary: checked\nfinal_summary: All checks passed\n"
	const history = "history:\n  - stage: step1\n    summary: first\n  - stage: step1\n    summary: second\n"
	const notes = "\n## Notes\n\n**2026-08-26T09:10:00Z · a · a1b2**\n\nParent\n\n**2026-08-26T09:20:00Z · b · b2c3 · re:a1b2**\n\nReply\n\n## Audit\n\nKeep this.\n"
	for _, tc := range []struct {
		name, status, fields, body string
		deferDocument              bool
		count                      int
	}{
		{"review with replies", "human_review", summary + history, notes, true, 1},
		{"done without notes", "done", summary + history, "", true, 0},
		{"no history", "done", summary, notes, false, 0},
		{"no summary", "human_review", history, notes, false, 0},
		{"active", "in_progress", summary + history, notes, false, 0},
		{"paused", "paused", summary + history, notes, false, 0},
		{"epic", "done", "kind: epic\n" + summary + history, notes, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, tc.status, tc.fields))
			// Simulate an edit the watcher has not observed yet.
			h.writeTicket(reviewTestID+".md", reviewTestTicket(h, tc.status, tc.fields)+tc.body)
			full, err := d.GetTicketDetail(reviewTestID)
			require.NoError(t, err)
			got, err := d.GetTicketOverview(reviewTestID)
			require.NoError(t, err)
			if tc.deferDocument {
				full.DocumentDeferred = true
				full.NoteCount = &tc.count
				full.Body, full.Description, full.DescriptionTail, full.Notes = "", nil, nil, nil
			}
			require.Equal(t, full, got)
		})
	}
}

func TestReviewCompleteRejectsChangedSnapshotWithoutEffects(t *testing.T) {
	for _, tc := range []struct {
		name, field, value string
	}{
		{name: "Final Outcome alone", field: "final_summary", value: "Revised result"},
		{name: "status", field: "status", value: "open"},
		{name: "unprojected frontmatter", field: "custom_field", value: "updated"},
		{name: "live agent without a ticket edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, "human_review", "final_summary: Reviewed result\ncustom_field: original\n"))
			path := h.taskPath(reviewTestID + ".md")
			stored := h.readTask(reviewTestID + ".md")
			checkout, _ := createRetentionCheckout(t, h, d, stored)
			detail, err := d.GetTicketDetail(reviewTestID)
			require.NoError(t, err)
			require.Equal(t, "Reviewed result", detail.FinalSummary)
			require.NotEmpty(t, detail.ReviewRevision)

			runCtx, stopRun := context.WithCancel(t.Context())
			defer stopRun()
			if tc.field == "" {
				d.running[reviewTestID] = stopRun
				busy, err := d.GetTicketDetail(reviewTestID)
				require.NoError(t, err)
				require.Empty(t, busy.ReviewRevision)
			} else {
				require.NoError(t, stored.SetField(tc.field, tc.value))
				saveWorkflowWaitTestTicket(t, path, stored)
				require.Equal(t, detail.BodyHash, ticket.BodyHash(stored.Body))
				if tc.field != "status" {
					require.Equal(t, ticket.StatusHumanReview, stored.Status)
				}
			}
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			stat, err := os.Stat(path)
			require.NoError(t, err)
			pluginEvents := capturePluginEvents(t, d)
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()

			_, err = d.CompleteReview(t.Context(), reviewTestID, web.ReviewCompleteRequest{ReviewRevision: detail.ReviewRevision})
			require.ErrorIs(t, err, web.ErrInvalidState)
			if tc.field != "" {
				fresh, err := d.GetTicketDetail(reviewTestID)
				require.NoError(t, err)
				require.Equal(t, stored.FinalSummary, fresh.FinalSummary)
				require.Equal(t, string(stored.Status), fresh.Status)
				if tc.field == "status" {
					require.Empty(t, fresh.ReviewRevision)
				} else {
					revision, err := app.ReviewRevision(stored)
					require.NoError(t, err)
					require.NotEqual(t, detail.ReviewRevision, revision)
					require.Equal(t, revision, fresh.ReviewRevision)
				}
			}
			d.background.Wait()
			require.DirExists(t, checkout)
			require.NoError(t, runCtx.Err())
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			current, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, os.SameFile(stat, current))
			require.Equal(t, stat.ModTime(), current.ModTime())
			require.Empty(t, events)
			d.events.Publish(event.Event{ID: "end"})
			require.Equal(t, "end", receivePluginEvent(t, pluginEvents, "end").ID)
		})
	}
}

func TestReviewCompleteRejectsEditDuringMutation(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, "human_review", "final_summary: Reviewed result\n"))
	path := h.taskPath(reviewTestID + ".md")
	stored := h.readTask(reviewTestID + ".md")
	detail, err := d.GetTicketDetail(reviewTestID)
	require.NoError(t, err)
	require.NotEmpty(t, detail.ReviewRevision)
	checkout, _ := createRetentionCheckout(t, h, d, stored)
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	pluginEvents := capturePluginEvents(t, d)

	require.NoError(t, stored.SetField("final_summary", "Revised result"))
	before, err := stored.Marshal()
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), terminalTransitionKey{}, reviewTestID)
	_, err = d.buildServiceContext(ctx).CompleteReview(reviewTestID, detail.ReviewRevision, func(current *ticket.Ticket) error {
		require.NoError(t, d.checkReviewExecutionLocked(current))
		// An editor does not take Kontora's board lock.
		return os.WriteFile(path, before, 0o644)
	})
	require.ErrorIs(t, err, app.ErrInvalidState)
	d.background.Wait()
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.DirExists(t, checkout)
	require.Empty(t, events)
	d.events.Publish(event.Event{ID: "end"})
	require.Equal(t, "end", receivePluginEvent(t, pluginEvents, "end").ID)
}

func TestReviewCompleteTransitionsToDoneOnce(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, "human_review", "final_summary: Reviewed result\nlast_error: Previous attempt\n"))
	checkout, _ := createRetentionCheckout(t, h, d, h.readTask(reviewTestID+".md"))
	pluginEvents := capturePluginEvents(t, d)
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()

	detail, err := d.GetTicketDetail(reviewTestID)
	require.NoError(t, err)
	require.NotEmpty(t, detail.ReviewRevision)
	rows := d.ListTickets(web.ListTicketsOptions{})
	require.Len(t, rows, 1)
	require.Empty(t, rows[0].ReviewRevision)
	d.broadcastTicketUpdateLocking(reviewTestID)
	require.Len(t, events, 1)
	update := <-events
	require.Empty(t, update.Ticket.ReviewRevision)

	req := web.ReviewCompleteRequest{ReviewRevision: detail.ReviewRevision}
	response, err := d.CompleteReview(t.Context(), reviewTestID, req)
	require.NoError(t, err)
	require.Equal(t, detail.ID, response.ID)
	require.Equal(t, "done", response.Status)
	require.Equal(t, detail.FinalSummary, response.FinalSummary)
	require.NotNil(t, response.FinishedAt)
	require.Empty(t, response.ReviewRevision)
	require.Empty(t, response.LastError)
	d.background.Wait()
	require.NoDirExists(t, checkout)
	require.Len(t, events, 1)
	updated := <-events
	require.Equal(t, "ticket_updated", updated.Type)
	require.Equal(t, "done", updated.Ticket.Status)
	changed := receivePluginEvent(t, pluginEvents, "Done status change")
	require.Equal(t, event.StatusChanged, changed.Kind)
	require.Equal(t, reviewTestID, changed.TicketID)
	require.Equal(t, "human_review", changed.From)
	require.Equal(t, "done", changed.To)
	require.Equal(t, event.WorktreeRemoved, receivePluginEvent(t, pluginEvents, "worktree removal").Kind)

	_, err = d.CompleteReview(t.Context(), reviewTestID, req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	stored := h.readTask(reviewTestID + ".md")
	require.Equal(t, ticket.StatusDone, stored.Status)
	require.Equal(t, response.FinishedAt, stored.CompletedAt)
	require.Empty(t, events)
	d.events.Publish(event.Event{ID: "end"})
	require.Equal(t, "end", receivePluginEvent(t, pluginEvents, "end").ID)
}

func TestReviewCompleteIneligibleTicket(t *testing.T) {
	const outcome = "final_summary: Reviewed result\n"
	for _, tc := range []struct {
		name, status, fields string
		secondary            bool
	}{
		{name: "missing Final Outcome", status: "human_review", fields: "summary: Run summary only\n"},
		{name: "blank Final Outcome", status: "human_review", fields: "final_summary: '  '\n"},
		{name: "workflow wait", status: "human_review", fields: outcome + "graph_state: {wait: {id: wait, phase: pending}}\n"},
		{name: "workflow continuation", status: "human_review", fields: outcome + "graph_state: {continuation: true}\n"},
		{name: "invocation", status: "human_review", fields: outcome + "invocation_id: retained\n"},
		{name: "other daemon claim", status: "human_review", fields: outcome + "claimed_by: different-daemon\n"},
		{name: "managed ticket", status: "human_review", fields: outcome + "managed: {}\n"},
		{name: "passive epic", status: "human_review", fields: outcome + "kind: epic\n"},
		{name: "not in review", status: "open", fields: outcome},
		{name: "secondary", status: "human_review", fields: outcome, secondary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.secondary {
				h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: t.TempDir()}}
			}
			d := h.newDaemon(h.cfg)
			content := reviewTestTicket(h, tc.status, tc.fields)
			var detail web.TicketInfo
			var path string
			if tc.secondary {
				path = filepath.Join(h.cfg.SecondaryTicketsDirs[0].Path, reviewTestID+".md")
				require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
				stop, err := d.startSecondary(t.Context())
				require.NoError(t, err)
				defer stop()
				source := d.ListTicketSources()[0].ID
				detail, err = d.GetSecondaryTicket(source, reviewTestID)
				require.NoError(t, err)
				require.NotEmpty(t, detail.Revision)
				_, err = d.GetTicketDetail(reviewTestID)
				require.ErrorIs(t, err, web.ErrTicketNotFound)
			} else {
				seedPluginEventTicket(h, d, reviewTestID, content)
				path = h.taskPath(reviewTestID + ".md")
				var err error
				detail, err = d.GetTicketDetail(reviewTestID)
				require.NoError(t, err)
			}
			require.Equal(t, tc.status, detail.Status)
			require.Empty(t, detail.ReviewRevision)

			stored, err := ticket.ParseFile(path)
			require.NoError(t, err)
			data, err := stored.Marshal()
			require.NoError(t, err)
			revision := fmt.Sprintf("%x", sha256.Sum256(data))
			_, err = d.CompleteReview(t.Context(), reviewTestID, web.ReviewCompleteRequest{ReviewRevision: revision})
			require.ErrorIs(t, err, web.ErrInvalidState)
			current, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, content, string(current))
		})
	}
}
