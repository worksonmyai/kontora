package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func BenchmarkOrdinaryMutation2332(b *testing.B) {
	cfg := &config.Config{
		TicketsDir: b.TempDir(), LogsDir: b.TempDir(), WorktreesDir: b.TempDir(),
		DefaultAgent: "agent", AutoPickUp: new(false), MaxConcurrentAgents: 4,
	}
	body := strings.Repeat("Check the response and write a regression test for the missing field.\n", 32)
	for i := range 2331 {
		id := fmt.Sprintf("task-%04d", i)
		data := fmt.Appendf(nil, `---
id: %s
kontora: true
status: archived
created: 2026-03-05T23:29:44Z
path: /example/repository
agent: agent
history:
  - stage: code
    started_at: 2026-03-06T09:10:00Z
    completed_at: 2026-03-06T09:30:00Z
    exit_code: 0
    summary: Added tests for missing fields.
---
# Ticket %d

%s`, id, i, body)
		require.NoError(b, os.WriteFile(filepath.Join(cfg.TicketsDir, id+".md"), data, 0o600))
	}
	const id = "task-edit"
	path := filepath.Join(cfg.TicketsDir, id+".md")
	data := []byte("---\nid: " + id + "\nstatus: open\nkontora: true\n---\n# Original\n")
	require.NoError(b, os.WriteFile(path, data, 0o600))
	d := New(cfg, WithLogger(discardLogger()))
	require.NoError(b, d.initialScan(cfg.TicketsDir))
	original := d.tickets[id]
	require.NoError(b, ticket.CheckOrdinaryWrite(cfg.TicketsDir))
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"CheckOrdinaryWrite", func() error { return ticket.CheckOrdinaryWrite(cfg.TicketsDir) }},
		{"AddNote", func() error { return d.AddNote(id, web.AddNoteRequest{Text: "New note"}) }},
		{"UpdateTicket", func() error { return d.UpdateTicket(id, web.UpdateTicketRequest{Body: new("# Edited\n")}) }},
		{"MoveDone", func() error { return d.MoveTicket(id, "done") }},
		{"MoveTodo", func() error { return d.MoveTicket(id, "todo") }},
		{"RunTicket", func() error { return d.RunTicket(id) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				d.mu.Lock()
				d.removeQueuedLocked(id)
				d.installTicketLocked(id, original)
				d.mu.Unlock()
				require.NoError(b, os.WriteFile(path, data, 0o600))
				b.StartTimer()
				require.NoError(b, tc.run())
			}
		})
	}
}
