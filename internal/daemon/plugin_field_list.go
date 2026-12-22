package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// The CLI can request hidden dependencies, including archived tickets that
// have no board record. Capture those with the same visibility as ListTickets.
func (d *Daemon) ListTicketsWithFields(ctx context.Context, includeHidden bool, query pluginwire.TicketFieldQuery) ([]web.TicketInfo, error) {
	type row struct {
		info   web.TicketInfo
		raw    map[string]ticket.PluginFieldNamespace
		values map[string]any
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	cfg := d.config()
	rows := make([]row, 0, len(d.tickets))
	for _, ts := range d.tickets {
		if ctx.Err() != nil {
			break
		}
		t := ts.ticket
		if !includeHidden && !cfg.IsBoardStatus(string(t.Status)) && !t.IsRunning() {
			continue
		}
		info := d.buildTicketInfo(cfg, ts, false)
		var raw map[string]ticket.PluginFieldNamespace
		if record := d.ticketIndexes.nonarchived[t.ID].record; record != nil {
			info.FieldRevision, raw = record.fieldRevision, record.fields
		} else {
			info.FieldRevision = t.PluginFieldRevision()
			raw, _ = t.PluginFields()
		}
		rows = append(rows, row{info: info, raw: raw})
	}
	d.mu.Unlock()
	compiled, err := query.Compile(cfg.TicketFields)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	revision := cfg.TicketFields.Revision()
	matches := rows[:0]
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.values, _ = pluginwire.ProjectTicketFields(cfg.TicketFields, r.raw)
		if !compiled.Matches(r.values) {
			continue
		}
		r.info.SchemaRevision = revision
		r.info.Fields = compiled.Select(r.values)
		matches = append(matches, r)
	}
	slices.SortFunc(matches, func(a, b row) int {
		if c := compiled.Compare(a.values, b.values); c != 0 {
			return c
		}
		return strings.Compare(a.info.ID, b.info.ID)
	})
	out := make([]web.TicketInfo, len(matches))
	for i, r := range matches {
		out[i] = r.info
	}
	return out, ctx.Err()
}
