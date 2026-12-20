package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
)

func BenchmarkTicketScan2332(b *testing.B) {
	const count = 2332
	cfg := &config.Config{
		TicketsDir: b.TempDir(), LogsDir: b.TempDir(), WorktreesDir: b.TempDir(),
		DefaultAgent: "agent", AutoPickUp: new(true), MaxConcurrentAgents: 4,
	}
	body := strings.Repeat("Check the response and write a regression test for the missing field.\n", 32)
	for i := range count {
		id := fmt.Sprintf("task-%04d", i)
		fields := `status: archived
completed_at: 2026-03-06T09:30:00Z
history:
  - stage: plan
    started_at: 2026-03-06T09:00:00Z
    completed_at: 2026-03-06T09:10:00Z
    exit_code: 0
    summary: Wrote the implementation plan.
  - stage: code
    started_at: 2026-03-06T09:10:00Z
    completed_at: 2026-03-06T09:30:00Z
    exit_code: 0
    summary: Added tests for missing fields.`
		switch i % 10 {
		case 0:
			fields = fmt.Sprintf("status: todo\ndeps: [task-%04d]", i+1)
		case 2:
			fields = "status: open"
		}
		md := fmt.Appendf(nil, `---
id: %s
kontora: true
created: 2026-03-05T23:29:44Z
path: /example/repository
agent: agent
links: [api-change]
%s
---
# Handle a missing field in response %d

%s`, id, fields, i, body)
		require.NoError(b, os.WriteFile(filepath.Join(cfg.TicketsDir, id+".md"), md, 0o600))
	}
	b.Run("LocalItems", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			items, err := cli.LocalItems(cfg)
			require.NoError(b, err)
			require.Len(b, items, count)
		}
	})
	b.Run("InitialScan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			d := New(cfg, WithLogger(discardLogger()))
			require.NoError(b, d.initialScan(cfg.TicketsDir))
			require.Len(b, d.tickets, count)
		}
	})
}
