package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// A continuation is valid only on the owner that rendered the page.
var pluginPageKey = []byte(rand.Text())

type pluginViewPage struct {
	page    pluginwire.ViewPage
	entries []boardEntry
}

func normalizeViewQuery(desc *pluginwire.ViewQuery, input *pluginwire.PageQuery) (pluginwire.PageQuery, error) {
	var q pluginwire.PageQuery
	if input != nil {
		q = *input
	}
	q.Text = strings.ToLower(strings.TrimSpace(q.Text))
	q.Project = strings.TrimSpace(q.Project)
	q.Status = strings.TrimSpace(q.Status)
	for name, value := range map[string]string{"text": q.Text, "project": q.Project, "status": q.Status} {
		if value != "" && (!slices.Contains(desc.Filters, name) || len(value) > 512 || strings.IndexFunc(value, unicode.IsControl) >= 0) {
			return q, invalidPluginRead("unsupported or invalid view filter: " + name)
		}
	}
	if q.Sort == "" && len(desc.Sort) > 0 {
		q.Sort = desc.Sort[0]
	}
	if q.Sort != "" && !slices.Contains(desc.Sort, q.Sort) {
		return q, invalidPluginRead("unsupported view sort")
	}
	return q, nil
}

func (d *Daemon) captureViewEntries(ctx context.Context) (boardSnapshot, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return boardSnapshot{}, err
	}
	defer d.mu.Unlock()
	s := boardSnapshot{cfg: d.config(), primary: make([]boardEntry, 0, len(d.ticketIndexes.nonarchived))}
	for _, entry := range d.ticketIndexes.nonarchived {
		if err := ctx.Err(); err != nil {
			return boardSnapshot{}, err
		}
		if entry.record.visible(s.cfg) {
			s.primary = append(s.primary, entry)
		}
	}
	return s, nil
}

func (d *Daemon) selectViewPage(ctx context.Context, req pluginwire.ViewRequest, desc *pluginwire.ViewQuery) (*pluginViewPage, error) {
	q, err := normalizeViewQuery(desc, req.Query)
	if err != nil {
		return nil, err
	}
	s, err := d.captureViewEntries(ctx)
	if err != nil {
		return nil, err
	}
	// Reuse the case-folding buffer instead of allocating a copy of every
	// mixed-case title on the board.
	needle := []byte(q.Text)
	var folded []byte
	contains := func(s string) bool {
		folded = folded[:0]
		for _, r := range s {
			folded = utf8.AppendRune(folded, unicode.ToLower(r))
		}
		return bytes.Contains(folded, needle)
	}
	matches := s.primary[:0]
	for _, entry := range s.primary {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := &entry.record.card
		if q.Status != "" && r.Status != q.Status || q.Project != "" && s.project(r.Path).name != q.Project {
			continue
		}
		if q.Text != "" && !contains(r.ID) && !contains(r.Title) {
			continue
		}
		matches = append(matches, entry)
	}
	slices.SortFunc(matches, func(a, b boardEntry) int {
		x, y := &a.record.card, &b.record.card
		var order int
		switch q.Sort {
		case "title":
			order = strings.Compare(x.Title, y.Title)
		case "created_at":
			switch {
			case x.CreatedAt != nil && y.CreatedAt != nil:
				order = x.CreatedAt.Compare(*y.CreatedAt)
			case x.CreatedAt != nil:
				return -1
			case y.CreatedAt != nil:
				return 1
			}
		}
		return cmp.Or(order, strings.Compare(x.ID, y.ID))
	})
	snapshot, err := viewQuerySnapshot(ctx, req, d.configRevision(s.cfg), q, matches)
	if err != nil {
		return nil, err
	}
	start := 0
	if q.Cursor != "" {
		prefix, _, _ := strings.Cut(q.Cursor, ".")
		start, err = strconv.Atoi(prefix)
		if err != nil || start <= 0 || start >= len(matches) || q.Cursor != viewPageCursor(snapshot, start) {
			return nil, staleViewPage()
		}
	}
	end := min(start+desc.PageSize, len(matches))
	page := pluginwire.ViewPage{Query: q, Total: len(matches), Snapshot: snapshot}
	if end < len(matches) {
		page.Next = viewPageCursor(snapshot, end)
	}
	// Don't retain the board-sized backing array during projection.
	return &pluginViewPage{page: page, entries: slices.Clone(matches[start:end])}, nil
}

func staleViewPage() error {
	return &pluginwire.ResourceError{Code: "conflict", Message: "stale page; refresh the view"}
}

func viewPageCursor(snapshot string, offset int) string {
	prefix := strconv.Itoa(offset) + "."
	mac := hmac.New(sha256.New, pluginPageKey)
	mac.Write([]byte(prefix + snapshot))
	return prefix + hex.EncodeToString(mac.Sum(nil))
}

// Hash the ordered projection, not just IDs: even an edit that leaves a row
// in place can change what the reader is confirming. Stream one row at a time.
func viewQuerySnapshot(ctx context.Context, req pluginwire.ViewRequest, config int64, q pluginwire.PageQuery, entries []boardEntry) (string, error) {
	q.Cursor = ""
	mac := hmac.New(sha256.New, pluginPageKey)
	enc := json.NewEncoder(mac)
	if err := enc.Encode([]any{req.Board, req.Revision, config, req.View, q}); err != nil {
		return "", err
	}
	var row struct {
		pluginwire.ViewTicket
		Created, Updated *time.Time
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		row.ViewTicket = pageTicket(entry)
		row.Created, row.Updated = entry.record.card.CreatedAt, entry.updatedAt
		if err := enc.Encode(&row); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func pageTicket(entry boardEntry) pluginwire.ViewTicket {
	r := &entry.record.card
	return pluginwire.ViewTicket{ID: r.ID, Source: "primary", Title: r.Title, Status: r.Status, Stage: r.Stage, Pipeline: r.Pipeline, Branch: r.Branch}
}

func (d *Daemon) pageTickets(ctx context.Context, entries []boardEntry, revisions map[string]string) ([]pluginwire.ViewTicket, error) {
	rows := make([]pluginwire.ViewTicket, len(entries))
	for i, entry := range entries {
		rows[i] = pageTicket(entry)
	}
	if revisions == nil {
		return rows, nil
	}
	// Never pair an old row with a newer revision, even if the status hasn't
	// changed. Clone under the lock and marshal only selected tickets outside it.
	selected := make([]*ticket.Ticket, len(entries))
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	for i, entry := range entries {
		id := rows[i].ID
		if d.ticketIndexes.nonarchived[id] != entry || d.tickets[id] == nil {
			d.mu.Unlock()
			return nil, staleViewPage()
		}
		selected[i] = d.tickets[id].ticket.Clone()
	}
	d.mu.Unlock()
	for _, t := range selected {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		revisions[t.ID] = pluginTicketRevision(t)
		if revisions[t.ID] == "" {
			return nil, staleViewPage()
		}
	}
	return rows, nil
}
