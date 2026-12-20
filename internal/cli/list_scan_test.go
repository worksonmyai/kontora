package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestLocalItemsOrderedScanBeforeLimit(t *testing.T) {
	cfg := listFixture(t, "a-blocked todo dep=z-open", "b-ready todo dep=z-archived", "c-ready todo dep=external")
	want := []string{"a-blocked", "b-ready", "c-ready"}
	for i := range 40 {
		id := fmt.Sprintf("task-%02d", i)
		writeTicket(t, cfg.TicketsDir, id+".md", fmt.Sprintf("---\nid: %s\nstatus: open\n---\n# %s\n", id, id))
		want = append(want, id)
	}
	writeTicket(t, cfg.TicketsDir, "z-archived.md", "---\nid: z-archived\nstatus: archived\n---\n")
	writeTicket(t, cfg.TicketsDir, "z-open.md", "---\nid: z-open\nstatus: open\n---\n")
	want = append(want, "z-archived", "z-open")
	writeTicket(t, cfg.TicketsDir, "external.md", "malformed")
	writeTicket(t, cfg.TicketsDir, "no-id.md", "---\nstatus: todo\n---\n")
	writeTicket(t, cfg.TicketsDir, "z-open 2.md", "---\nid: z-open\nstatus: done\n---\n")
	secondary := listFixture(t, "external done", "z-open done", "z-archived open")
	cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: secondary.TicketsDir}}

	items, err := LocalItems(cfg)
	require.NoError(t, err)
	var ids []string
	for _, item := range items {
		ids = append(ids, item.ID)
		if strings.HasPrefix(item.ID, "task-") {
			require.Equal(t, item.ID, item.Title)
		}
	}
	require.Equal(t, want, ids)
	require.Equal(t, []string{"b-ready", "c-ready"}, listIDs(t, cfg, ListOpts{Ready: true}))
	require.Equal(t, []string{"b-ready"}, listIDs(t, cfg, ListOpts{Ready: true, Limit: 1}))
	require.Equal(t, []string{"a-blocked"}, listIDs(t, cfg, ListOpts{Blocked: true, Limit: 1}))
}
