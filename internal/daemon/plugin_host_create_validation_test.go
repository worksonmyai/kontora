package daemon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBugHuntG1PluginHostCreateValidation(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := d.pluginHost("reviewer")
	valid := web.CreateTicketRequest{Title: "Follow-up", Path: h.repoDir, Status: "open"}
	for _, tc := range []struct {
		name, want string
		edit       func(*web.CreateTicketRequest)
	}{
		{"title", "title is required", func(r *web.CreateTicketRequest) { r.Title = "" }},
		{"path", "path is required", func(r *web.CreateTicketRequest) { r.Path = "" }},
		{"newline", "fields must not contain newlines", func(r *web.CreateTicketRequest) { r.Title = "Draft\nfollow-up" }},
		{"status", "status must be 'todo' or 'open'", func(r *web.CreateTicketRequest) { r.Status = "done" }},
		{"schedule", "is in the past", func(r *web.CreateTicketRequest) { r.ScheduledAt = "2000-01-01T12:00:00Z" }},
		{"branch", "invalid branch name", func(r *web.CreateTicketRequest) { r.Branch = "feature draft" }},
		{"base branch", "invalid base branch name", func(r *web.CreateTicketRequest) { r.BaseBranch = "release branch" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := valid
			tc.edit(&req)
			body, err := json.Marshal(req)
			require.NoError(t, err)
			_, err = host.CreateTicket(t.Context(), body)
			require.ErrorContains(t, err, tc.want)
			files, err := ticket.ListFiles(h.tasksDir)
			require.NoError(t, err)
			require.Empty(t, files)
		})
	}

	valid.Branch = " feature/follow-up "
	valid.BaseBranch = " main "
	valid.Body = "First line\nSecond line"
	body, err := json.Marshal(valid)
	require.NoError(t, err)
	raw, err := host.CreateTicket(t.Context(), body)
	require.NoError(t, err)
	var created web.TicketInfo
	require.NoError(t, json.Unmarshal(raw, &created))
	stored := h.readTask(created.ID + ".md")
	require.Equal(t, "feature/follow-up", stored.Branch)
	require.Equal(t, "main", stored.BaseBranch)
	require.Contains(t, stored.Body, valid.Body)
}
