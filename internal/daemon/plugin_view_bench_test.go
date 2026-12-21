package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const largeViewTickets = 24_000

// Measure the actual payload at the Lua boundary, not a reconstruction of it.
type largeViewRuntime struct {
	pluginwire.Runtime
	inputBytes int
}

func (r *largeViewRuntime) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	r.inputBytes = len(input)
	return r.Runtime.Invoke(ctx, kind, id, input)
}

func largeViewFixture(t testing.TB) (*Daemon, pluginwire.ViewRequest, *largeViewRuntime) {
	t.Helper()
	const script = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, required_features={'view_queries'}, permissions={'tickets.read'},
 views={
  {id='full', kind='page', label='Full', render=function() error('oversized input reached Lua') end},
  {id='paged', kind='page', label='Paged', query={filters={'text'},sort={'title'},page_size=20},
   render=function(i)
    assert(i.page.query.text=='needle' and i.page.query.sort=='title' and #i.tickets==20)
    local ids={}
    for _,t in ipairs(i.tickets) do table.insert(ids,t.id) end
    return {components={{type='text',text=table.concat(ids,',')}}}
   end}
 }}`
	path := filepath.Join(t.TempDir(), "ci.lua")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	entry := config.Plugin{Package: path, Grants: []string{"tickets.read"}}
	plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, lua.Options{})
	require.NoError(t, err)
	runtime := &largeViewRuntime{Runtime: plugin.Runtime}
	plugin.Runtime = runtime
	cfg := &config.Config{TicketsDir: t.TempDir(), LogsDir: t.TempDir(), Plugins: map[string]config.Plugin{"ci": entry}}
	d := New(cfg, WithLockPath(filepath.Join(t.TempDir(), "lock")))
	board := boardQueryFixture(largeViewTickets, 0)
	d.tickets, d.ticketIndexes, d.secondary = board.tickets, board.ticketIndexes, board.secondary
	stop, err := d.startPlugins(t.Context(), cfg, configload.Plugins{"ci": plugin})
	require.NoError(t, err)
	t.Cleanup(stop)
	features := []string{"view_queries", "rich_views", "jobs"}
	catalog, err := d.pluginCatalog(t.Context(), "", features)
	require.NoError(t, err)
	return d, pluginwire.ViewRequest{Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: "ci/paged",
		Features: features, Query: &pluginwire.PageQuery{Text: "needle", Sort: "title"}}, runtime
}

func TestPluginViewLargeBoard(t *testing.T) {
	d, req, runtime := largeViewFixture(t)
	full := fullViewInput(t, d)
	legacy := req
	legacy.View, legacy.Query = "ci/full", nil
	_, err := d.PluginView(t.Context(), legacy)
	require.ErrorContains(t, err, "view input limit")
	require.Zero(t, runtime.inputBytes)

	// boardQueryFixture titles every hundredth primary ticket "Needle <n>".
	var matches []string
	for i := 0; i < largeViewTickets; i += 100 {
		matches = append(matches, fmt.Sprintf("kon-%06d", i))
	}
	slices.SortFunc(matches, func(a, b string) int {
		return strings.Compare(d.tickets[a].ticket.Title(), d.tickets[b].ticket.Title())
	})
	for _, start := range []int{0, 20} {
		runtime.inputBytes = 0
		model, err := d.PluginView(t.Context(), req)
		require.NoError(t, err)
		require.NotNil(t, model.Page)
		require.Equal(t, len(matches), model.Page.Total)
		require.NotEmpty(t, model.Page.Next)
		require.Len(t, model.Components, 1)
		require.Equal(t, strings.Join(matches[start:start+20], ","), model.Components[0].Text)
		require.Positive(t, runtime.inputBytes)
		require.Less(t, runtime.inputBytes, 2<<20)
		t.Logf("full: %d bytes; offset %d: %d bytes", full, start, runtime.inputBytes)
		req.Query.Cursor = model.Page.Next
	}
}

// Reproduce the original page projection through the input limit check. The
// unpaged renderer cannot run on this board, so don't time a cached error.
func fullViewInput(t testing.TB, d *Daemon) int {
	t.Helper()
	rows, err := d.viewTickets(t.Context(), "page", nil, []string{"tickets.read"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(struct {
		Tickets []pluginwire.ViewTicket `json:"tickets"`
	}{rows})
	if err != nil || len(rows) != largeViewTickets || len(input) <= 2<<20 {
		t.Fatalf("full board: %d tickets, %d bytes, error: %v", len(rows), len(input), err)
	}
	return len(input)
}

// Measure the entire in-memory ticket publication, including scheduler lock
// contention. Keep writer allocations out of the uncontended measurement.
func viewBenchmarkWriter(b *testing.B, d *Daemon) func() {
	stop := make(chan struct{})
	done := make(chan []time.Duration, 1)
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		var samples []time.Duration
		for {
			select {
			case <-stop:
				done <- samples
				return
			case <-ticker.C:
				const id = "kon-000001"
				start := time.Now()
				d.mu.Lock()
				state := *d.tickets[id]
				changed := *state.ticket
				changed.Attempt ^= 1
				state.ticket = &changed
				d.installTicketLocked(id, &state)
				d.mu.Unlock()
				samples = append(samples, time.Since(start))
			}
		}
	}()
	return func() {
		close(stop)
		reportBoardBenchPercentiles(b, "write", <-done)
	}
}

func BenchmarkPluginViewLargeBoard(b *testing.B) {
	d, req, runtime := largeViewFixture(b)
	for _, path := range []string{"full", "paged"} {
		for _, mode := range []string{"alone", "writer"} {
			b.Run(path+"/"+mode, func(b *testing.B) {
				if mode == "writer" {
					defer viewBenchmarkWriter(b, d)()
				}
				b.ReportAllocs()
				var size int
				for b.Loop() {
					if path == "full" {
						size = fullViewInput(b, d)
						continue
					}
					// Charge the page for a complete cold request, including Lua.
					d.pluginViews.invalidate()
					runtime.inputBytes = 0
					if _, err := d.PluginView(b.Context(), req); err != nil || runtime.inputBytes == 0 {
						b.Fatalf("paged view: %d bytes, error: %v", runtime.inputBytes, err)
					}
					size = runtime.inputBytes
				}
				b.ReportMetric(float64(size), "input-B/op")
			})
		}
	}
}
