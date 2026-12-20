package daemon

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.ArchiveQueryService = (*Daemon)(nil)

// ArchiveCount reads only primary ticket statuses. Opening phone More need
// not resolve projects or agents, format titles, or inspect run history.
func (d *Daemon) ArchiveCount(ctx context.Context) (int, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return 0, err
	}
	defer d.mu.Unlock()
	return d.archiveCountLocked(), ctx.Err()
}

func (d *Daemon) archiveCountLocked() int {
	count := 0
	for _, ts := range d.tickets {
		if ts.ticket.ID != "" && ts.ticket.Status == ticket.StatusArchived {
			count++
		}
	}
	return count
}

func (d *Daemon) QueryArchive(ctx context.Context, req web.ArchiveQueryRequest) (web.ArchiveQueryResponse, error) {
	rows, err := d.listArchivedTickets(ctx)
	if err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	return queryArchive(ctx, rows, req)
}

type archiveFields struct {
	status, project, pipeline, agent, branch string
}

func (f archiveFields) value(key string) string {
	switch key {
	case "status":
		return f.status
	case "project":
		return f.project
	case "pipeline":
		return f.pipeline
	case "agent":
		return f.agent
	case "branch":
		return f.branch
	default:
		return ""
	}
}

func queryArchive(ctx context.Context, rows []web.ArchivedTicketInfo, req web.ArchiveQueryRequest) (web.ArchiveQueryResponse, error) {
	result := web.ArchiveQueryResponse{Total: len(rows), Tickets: []web.ArchivedTicketInfo{}}
	facets := map[string]map[string]struct{}{
		"status": {}, "project": {}, "pipeline": {}, "agent": {},
	}
	tokens := make(map[string][]web.ArchiveToken)
	for _, token := range req.Tokens {
		if token.Key != "project" || !token.Exact {
			token.Value = archiveLower(token.Value)
		}
		tokens[token.Key] = append(tokens[token.Key], token)
	}
	text := archiveLower(req.Text)
	type archiveMatch struct {
		index   int
		project string
		id      string
		label   string
		number  int64
	}
	matches := make([]archiveMatch, 0, len(rows))
	for i, row := range rows {
		if err := ctx.Err(); err != nil {
			return web.ArchiveQueryResponse{}, err
		}
		// Match the old browser's basename fallback, including its treatment
		// of empty and slash-only paths.
		if row.Project == "" {
			row.Project = row.Path
			if trimmed := strings.TrimRight(row.Path, "/"); trimmed != "" {
				row.Project = trimmed[strings.LastIndexByte(trimmed, '/')+1:]
			}
		}
		fields := archiveFields{status: row.Status, project: row.Project, pipeline: row.Pipeline, agent: row.Agent, branch: row.Branch}
		if fields.status == "" {
			fields.status = "unknown"
		}
		for key, values := range facets {
			if value := fields.value(key); value != "" {
				values[value] = struct{}{}
			}
		}
		var archived int64
		if row.ArchivedAt != nil {
			// The browser's Date only retains milliseconds.
			archived = row.ArchivedAt.UnixMilli()
		}
		if !archiveMatches(row, fields, archived, req, text, tokens) {
			continue
		}
		id := archiveLower(row.ID)
		label, number := archiveSortValue(row, fields, id, req.SortKey, archived)
		matches = append(matches, archiveMatch{index: i, project: row.Project, id: id, label: label, number: number})
	}
	result.Shown = len(matches)
	result.Facets = web.ArchiveFacets{
		Status: archiveFacetValues(facets["status"]), Project: archiveFacetValues(facets["project"]),
		Pipeline: archiveFacetValues(facets["pipeline"]), Agent: archiveFacetValues(facets["agent"]),
	}
	offset := max(req.Offset, 0)
	if offset >= len(matches) {
		return result, ctx.Err()
	}
	slices.SortFunc(matches, func(a, b archiveMatch) int {
		order := cmp.Compare(a.number, b.number)
		if order == 0 {
			order = archiveCompare(a.label, b.label)
		}
		if order == 0 {
			// Ties always break on ID, in ascending order. Raw IDs make
			// pagination deterministic even if two differ only in case.
			if order = archiveCompare(a.id, b.id); order != 0 {
				return order
			}
			return strings.Compare(rows[a.index].ID, rows[b.index].ID)
		}
		if req.SortDir != "asc" {
			return -order
		}
		return order
	})
	limit := req.Limit
	if limit <= 0 {
		limit = web.ArchivePageMax
	}
	size := min(limit, web.ArchivePageMax, len(matches)-offset)
	result.Tickets = make([]web.ArchivedTicketInfo, size)
	for i, m := range matches[offset : offset+size] {
		result.Tickets[i] = rows[m.index]
		result.Tickets[i].Project = m.project
	}
	return result, ctx.Err()
}

func archiveSortValue(row web.ArchivedTicketInfo, fields archiveFields, id, key string, archived int64) (string, int64) {
	switch key {
	case "id":
		return id, 0
	case "title":
		return archiveLower(row.Title), 0
	case "project":
		return archiveLower(fields.project), 0
	case "status":
		return archiveLower(fields.status), 0
	case "wall":
		return "", int64(row.WallSeconds)
	default:
		return "", archived
	}
}

func archiveMatches(row web.ArchivedTicketInfo, fields archiveFields, archived int64, req web.ArchiveQueryRequest, text string, tokens map[string][]web.ArchiveToken) bool {
	if (req.CutoffMS != nil && (row.ArchivedAt == nil || archived < *req.CutoffMS)) ||
		!archivePick(req.Status, fields.status) || (req.Project != "" && req.Project != fields.project) ||
		!archivePick(req.Agent, fields.agent) || !archivePick(req.Pipeline, fields.pipeline) ||
		!archiveTokensMatch(fields, tokens) {
		return false
	}
	return text == "" || slices.ContainsFunc([]string{row.ID, row.Title, fields.branch, fields.project, fields.agent},
		func(field string) bool { return strings.Contains(archiveLower(field), text) })
}

func archivePick(want, value string) bool { return want == "" || want == "all" || want == value }

func archiveTokensMatch(fields archiveFields, tokens map[string][]web.ArchiveToken) bool {
	for key, choices := range tokens {
		raw := fields.value(key)
		fold := archiveLower(raw)
		if !slices.ContainsFunc(choices, func(token web.ArchiveToken) bool {
			if !token.Exact {
				return strings.Contains(fold, token.Value)
			}
			if key == "project" {
				return raw == token.Value
			}
			return fold == token.Value
		}) {
			return false
		}
	}
	return true
}

func archiveFacetValues(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	slices.SortFunc(out, archiveCompare)
	return out
}

// ECMAScript compares strings by UTF-16 code unit. Supplementary characters
// sort before the upper part of the BMP, not after it as in UTF-8.
func archiveCompare(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] == b[i] {
			continue
		}
		if a[i] >= 0xee && b[i] >= 0xee {
			if supplementaryA, supplementaryB := a[i] >= 0xf0, b[i] >= 0xf0; supplementaryA != supplementaryB {
				return cmp.Compare(b[i], a[i])
			}
		}
		return cmp.Compare(a[i], b[i])
	}
	return cmp.Compare(len(a), len(b))
}

// JavaScript lowercases dotted I to two code points and uses final sigma at
// the end of a word. Go's simple Unicode case mapping does neither.
func archiveLower(s string) string {
	if !strings.ContainsAny(s, "İΣ") {
		return strings.ToLower(s)
	}
	var out strings.Builder
	out.Grow(len(s))
	cased := false
	for i, r := range s {
		switch r {
		case 'İ':
			out.WriteString("i\u0307")
		case 'Σ':
			if cased && !archiveStartsWithCased(s[i+utf8.RuneLen(r):]) {
				out.WriteRune('ς')
			} else {
				out.WriteRune('σ')
			}
		default:
			out.WriteRune(unicode.ToLower(r))
		}
		if !archiveCaseIgnorable(r) {
			cased = archiveCased(r)
		}
	}
	return out.String()
}

func archiveStartsWithCased(s string) bool {
	for _, r := range s {
		if !archiveCaseIgnorable(r) {
			return archiveCased(r)
		}
	}
	return false
}

func archiveCased(r rune) bool {
	return unicode.IsOneOf([]*unicode.RangeTable{unicode.Lu, unicode.Ll, unicode.Lt, unicode.Other_Lowercase, unicode.Other_Uppercase}, r)
}

func archiveCaseIgnorable(r rune) bool {
	switch r {
	case '\'', '.', ':', '·', '·', '\u055f', '\u05f4', '‘', '’', '․', '‧', '\ufe13', '\ufe52', '\ufe55', '\uff07', '\uff0e', '\uff1a':
		return true
	}
	return unicode.IsOneOf([]*unicode.RangeTable{unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk}, r)
}
