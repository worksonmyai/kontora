package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTicketEditorMutation(t *testing.T) {
	for _, board := range []string{"primary", "secondary"} {
		t.Run(board, func(t *testing.T) {
			h := newHarness(t)
			dir := h.tasksDir
			if board == "secondary" {
				dir = t.TempDir()
				h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
			}
			const original = "---\nid: same\nstatus: open\npipeline: one-stage\n---\n# Original \r\n\n## Notes\n\nold\n"
			path := filepath.Join(dir, "same.md")
			require.NoError(t, os.WriteFile(path, []byte(original), 0o644))
			d := h.newDaemon(h.cfg)
			get := func() (web.TicketInfo, error) { return d.GetTicketDetail("same") }
			edit := func(req web.EditTicketRequest) (web.TicketInfo, error) { return d.EditTicket(t.Context(), "same", req) }
			if board == "secondary" {
				stop, err := d.startSecondary(t.Context())
				require.NoError(t, err)
				defer stop()
				source := d.ListTicketSources()[0].ID
				get = func() (web.TicketInfo, error) { return d.GetSecondaryTicket(source, "same") }
				edit = func(req web.EditTicketRequest) (web.TicketInfo, error) {
					return d.EditSecondaryTicket(source, "same", req)
				}
			} else {
				d.installTicketLocked("same", newTicketState(h.readTask("same.md"), path))
			}
			before, err := get()
			require.NoError(t, err)
			require.NotEmpty(t, before.EditRevision)
			if board == "primary" {
				overview, err := d.GetTicketOverview("same")
				require.NoError(t, err)
				require.Equal(t, before.EditRevision, overview.EditRevision)
			}
			write := func(text string) {
				t.Helper()
				require.NoError(t, ticket.WithOfflineWrite(dir, func() error { return os.WriteFile(path, []byte(text), 0o644) }))
			}
			read := func() string {
				t.Helper()
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				return string(data)
			}
			for _, change := range []struct{ old, replacement string }{
				{"pipeline: one-stage", "pipeline: two-stage"},
				{"status: open", "status: open\npath: /other"},
				{"status: open", "status: open\nagent: agent1"},
				{"status: open", "status: open\nbranch: other"},
				{"status: open", "status: open\nbase_branch: main"},
				{"Original ", "Original"},
			} {
				changed := strings.Replace(original, change.old, change.replacement, 1)
				write(changed)
				_, err := edit(web.EditTicketRequest{ExpectedEditRevision: before.EditRevision, Description: new("# Stale")})
				require.ErrorIs(t, err, web.ErrInvalidState, change)
				require.Equal(t, changed, read())
			}
			if board == "primary" {
				running := strings.Replace(original, "status: open", "status: in_progress", 1)
				write(running)
				_, err := edit(web.EditTicketRequest{ExpectedEditRevision: before.EditRevision, Description: new("# Running")})
				require.ErrorIs(t, err, web.ErrInvalidState)
				require.Equal(t, running, read())
			}
			const extra = "\nnew note\r\n## Later\nkeep  \r\n"
			write(original + extra)
			_, err = edit(web.EditTicketRequest{ExpectedEditRevision: before.EditRevision, Description: new("# Invalid"), Agent: new("missing")})
			require.ErrorIs(t, err, web.ErrUnknownAgent)
			_, err = edit(web.EditTicketRequest{ExpectedEditRevision: before.EditRevision, Pipeline: new("missing"), Path: &h.repoDir})
			require.ErrorIs(t, err, web.ErrUnknownPipeline)
			require.Equal(t, original+extra, read())
			result, err := edit(web.EditTicketRequest{
				ExpectedEditRevision: before.EditRevision, Description: new("# Mixed"),
				Pipeline: new("two-stage"), Path: &h.repoDir, Agent: new("agent2"),
				Branch: new("work"), BaseBranch: new("main"),
			})
			require.NoError(t, err)
			require.Equal(t, new("# Mixed\n"), result.Description)
			require.Equal(t, new("## Notes\n\nold\n"+extra), result.DescriptionTail)
			require.Equal(t, *result.Description+*result.DescriptionTail, result.Body)
			require.Equal(t, "two-stage", result.Pipeline)
			require.Equal(t, h.repoDir, result.Path)
			require.Equal(t, "agent2", result.Agent)
			require.True(t, result.AgentOverride)
			require.Equal(t, "work", result.Branch)
			require.Equal(t, "main", result.BaseBranch)
			require.NotEmpty(t, result.EditRevision)
			require.NotEqual(t, before.EditRevision, result.EditRevision)
			fresh, err := get()
			require.NoError(t, err)
			require.Equal(t, result.EditRevision, fresh.EditRevision)
			require.Equal(t, result.Body, fresh.Body)
			require.Equal(t, result.Revision, fresh.Revision)

			type outcome struct {
				info web.TicketInfo
				err  error
			}
			results := make(chan outcome, 2)
			for _, text := range []string{"# Left", "# Right"} {
				go func() {
					info, err := edit(web.EditTicketRequest{ExpectedEditRevision: result.EditRevision, Description: &text})
					results <- outcome{info, err}
				}()
			}
			winner, loser := <-results, <-results
			if winner.err != nil {
				winner, loser = loser, winner
			}
			require.NoError(t, winner.err)
			require.ErrorIs(t, loser.err, web.ErrInvalidState)
			stored, err := ticket.ParseFile(path)
			require.NoError(t, err)
			require.Equal(t, winner.info.Body, stored.Body)
			require.Equal(t, winner.info.EditRevision, stored.EditRevision())
			require.Equal(t, result.DescriptionTail, winner.info.DescriptionTail)
		})
	}
}

func TestTicketEditorReturnsCommitBeforeNextObservation(t *testing.T) {
	d, source, dir := secondaryRefreshFixture(t, map[string]string{"subject": secondaryDocument("subject", "Before", "")})
	before, err := d.GetSecondaryTicket(source, "subject")
	require.NoError(t, err)
	o := &d.secondary[source].observer
	o.wait()
	observe := o.observe
	var writeErr error
	o.observe = func() (map[string]web.TicketInfo, error) {
		writeErr = ticket.WithOfflineWrite(dir, func() error {
			later := secondaryDocument("subject", "Next edit", "")
			return os.WriteFile(filepath.Join(dir, "subject.md"), []byte(later), 0o644)
		})
		return observe()
	}
	saved, err := d.EditSecondaryTicket(source, "subject", web.EditTicketRequest{
		ExpectedEditRevision: before.EditRevision, Description: new("# My edit\n"),
	})
	o.wait()
	require.NoError(t, err)
	require.NoError(t, writeErr)
	require.Equal(t, "My edit", saved.Title)
	require.Equal(t, new("# My edit\n"), saved.Description)
	later, err := ticket.ParseFile(filepath.Join(dir, "subject.md"))
	require.NoError(t, err)
	require.Equal(t, "Next edit", later.Title())
	require.NotEqual(t, later.EditRevision(), saved.EditRevision)
	require.NotEqual(t, before.EditRevision, saved.EditRevision)
}

func TestTicketEditorSaveRereadsWholeFile(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	for board, mutate := range map[string]func(func(app.MutationRepository) error) error{
		"primary":   d.withTicketMutation,
		"secondary": store.NewSecondaryRepo(h.tasksDir).WithMutation,
	} {
		t.Run(board, func(t *testing.T) {
			const original = "---\nid: draft\nstatus: open\n---\n# Title\n## Notes\n"
			for _, changed := range []string{original + "\nintervening note\n", strings.Replace(original, "status: open", "status:  open", 1)} {
				path := h.writeTicket("draft.md", original)
				err := mutate(func(repo app.MutationRepository) error {
					st, err := repo.Get("draft")
					if err != nil {
						return err
					}
					st.GuardFile = true
					if err := st.Ticket.SetDescription("# Draft"); err != nil {
						return err
					}
					// Simulate a text editor that does not take the board lock.
					if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
						return err
					}
					return repo.Save(st)
				})
				require.ErrorIs(t, err, app.ErrInvalidState)
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, changed, string(data))
			}
		})
	}
}
