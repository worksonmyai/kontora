package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.ArchiveQueryService = (*Daemon)(nil)

// ArchiveCount uses the primary archive index so opening phone More does not
// need to build archive rows.
func (d *Daemon) ArchiveCount(ctx context.Context) (int, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return 0, err
	}
	defer d.mu.Unlock()
	return d.archiveCountLocked(), ctx.Err()
}

func (d *Daemon) archiveCountLocked() int {
	return len(d.ticketIndexes.archived)
}

func (d *Daemon) QueryArchive(ctx context.Context, req web.ArchiveQueryRequest) (web.ArchiveQueryResponse, error) {
	rows, err := d.listArchivedTickets(ctx)
	if err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	return queryArchive(ctx, rows, req)
}

type archiveAgentFacts struct {
	row                             int
	stage, epicExecution, lastAgent string
	kind                            ticket.Kind
	kontora                         bool
}

func (a archiveAgentFacts) resolve(cfg *config.Config, row *web.ArchivedTicketInfo) string {
	t := ticket.Ticket{Agent: row.Agent, Pipeline: row.Pipeline, Stage: a.stage,
		Kontora: a.kontora, Kind: a.kind, EpicExecution: a.epicExecution}
	// Built-in rework uses only the last nonempty agent from history.
	if a.lastAgent != "" {
		t.History = []ticket.HistoryEntry{{Agent: a.lastAgent}}
	}
	return app.ResolveViewAgent(cfg, &t)
}

func (d *Daemon) listArchivedTickets(ctx context.Context) ([]web.ArchivedTicketInfo, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	cfg := d.config()
	rows := make([]web.ArchivedTicketInfo, 0, d.archiveCountLocked())
	var agents []archiveAgentFacts
	for _, ts := range d.ticketIndexes.archived {
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return nil, err
		}
		t := ts.ticket
		row := web.ArchivedTicketInfo{ID: t.ID, Title: t.Title(), Path: t.Path, Branch: t.Branch,
			Pipeline: t.Pipeline, Agent: t.Agent, Status: string(t.ArchivedFrom), ArchivedBy: t.ArchivedBy,
			WallSeconds: historyWallSeconds(t.History)}
		// Use only accepted state; a live file's mtime may not match the cached ticket.
		switch {
		case t.ArchivedAt != nil:
			row.ArchivedAt = new(*t.ArchivedAt)
		case !ts.modTime.IsZero():
			row.ArchivedAt = new(ts.modTime)
		}
		// A graph node can ignore the ticket's agent. Standalone work can use the default.
		if _, pipeline := cfg.Pipelines[t.Pipeline]; pipeline || t.Agent == "" && t.Pipeline == "" && t.Kontora {
			a := archiveAgentFacts{row: len(rows), stage: t.Stage, epicExecution: t.EpicExecution, kind: t.Kind, kontora: t.Kontora}
			if cfg.ReworkIsBuiltin && t.Stage == config.ReworkStageName && t.Agent == "" {
				for _, h := range slices.Backward(t.History) {
					if h.Agent != "" {
						a.lastAgent = h.Agent
						break
					}
				}
			}
			agents = append(agents, a)
		}
		rows = append(rows, row)
	}
	d.mu.Unlock()

	projects := make(map[string]string)
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := &rows[i]
		project, ok := projects[row.Path]
		if !ok {
			project, _, _ = cfg.ProjectFor(row.Path)
			projects[row.Path] = project
		}
		row.Project = project
	}
	for _, a := range agents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := &rows[a.row]
		row.Agent = a.resolve(cfg, row)
	}
	return rows, ctx.Err()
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

type archiveMatch struct {
	index   int
	project string
	id      string
	label   string
	number  int64
}

func projectArchivePage(dst, rows []web.ArchivedTicketInfo, matches []archiveMatch) {
	for i, m := range matches {
		dst[i] = rows[m.index]
		dst[i].Project = m.project
	}
}

func queryArchive(ctx context.Context, rows []web.ArchivedTicketInfo, req web.ArchiveQueryRequest) (web.ArchiveQueryResponse, error) {
	if err := req.Validate(); err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	result := web.ArchiveQueryResponse{Total: len(rows)}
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
	if req.Pages == 0 && req.Offset >= len(matches) {
		result.Tickets = []web.ArchivedTicketInfo{}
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
	if req.Pages > 0 {
		req.Text = text
		req.Tokens = make([]web.ArchiveToken, 0, len(req.Tokens))
		for _, choices := range tokens {
			req.Tokens = append(req.Tokens, choices...)
		}
		return archiveBatch(ctx, req, rows, matches, result)
	}
	size := min(cmp.Or(req.Limit, web.ArchivePageMax), len(matches)-req.Offset)
	result.Tickets = make([]web.ArchivedTicketInfo, size)
	projectArchivePage(result.Tickets, rows, matches[req.Offset:req.Offset+size])
	return result, ctx.Err()
}

const archiveBatchMaxBytes = 2 << 20

// A revision identifies the effective search, not how much of it the client
// has loaded. Token order and repeated identical choices do not affect matches.
func archiveCriteria(q web.ArchiveQueryRequest) web.ArchiveQueryRequest {
	q.Offset, q.Limit, q.Pages, q.Revisions, q.Snapshot = 0, 0, 0, nil, ""
	q.SortKey, q.SortDir = cmp.Or(q.SortKey, "archived"), cmp.Or(q.SortDir, "desc")
	q.Status, q.Pipeline, q.Agent = cmp.Or(q.Status, "all"), cmp.Or(q.Pipeline, "all"), cmp.Or(q.Agent, "all")
	slices.SortFunc(q.Tokens, func(a, b web.ArchiveToken) int {
		if a.Exact != b.Exact {
			if a.Exact {
				return 1
			}
			return -1
		}
		return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Value, b.Value))
	})
	q.Tokens = slices.Compact(q.Tokens)
	return q
}

func archiveBatch(ctx context.Context, req web.ArchiveQueryRequest, rows []web.ArchivedTicketInfo, matches []archiveMatch, result web.ArchiveQueryResponse) (web.ArchiveQueryResponse, error) {
	// Keep the criteria as a prefix for every page hash. The snapshot also
	// includes the global counts, facets and every page outside this request.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(archiveCriteria(req)); err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	prefix := buf.Len()
	if err := enc.Encode(result); err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	snapshot := sha256.New()
	snapshot.Write(buf.Bytes())
	// The three batch fields add at most 128 bytes, including the 64-byte
	// snapshot and up to 19 decimal digits for next_offset.
	remaining := archiveBatchMaxBytes - (buf.Len() - prefix) - 128
	batch := &web.ArchiveBatch{Pages: make([]web.ArchivePage, 0, req.Pages)}
	result.ArchiveBatch = batch
	var scratch [web.ArchivePageMax]web.ArchivedTicketInfo
	for offset := 0; offset < result.Shown; offset += web.ArchivePageMax {
		if err := ctx.Err(); err != nil {
			return web.ArchiveQueryResponse{}, err
		}
		end := min(offset+web.ArchivePageMax, result.Shown)
		page := web.ArchivePage{Offset: offset, Tickets: scratch[:end-offset]}
		projectArchivePage(page.Tickets, rows, matches[offset:end])
		buf.Truncate(prefix)
		if err := enc.Encode(page); err != nil {
			return web.ArchiveQueryResponse{}, err
		}
		digest := sha256.Sum256(buf.Bytes())
		snapshot.Write(digest[:])
		i := len(batch.Pages)
		if offset < req.Offset || i == req.Pages || (i > 0 && remaining <= 0) {
			continue
		}
		page.Revision = hex.EncodeToString(digest[:])
		// The encoded newline accounts for the comma between pages.
		size := buf.Len() - prefix + len(page.Revision)
		if req.Revisions != nil && req.Revisions[i] == page.Revision {
			page.Tickets, page.Unchanged = nil, true
			buf.Truncate(prefix)
			if err := enc.Encode(page); err != nil {
				return web.ArchiveQueryResponse{}, err
			}
			size = buf.Len() - prefix
		}
		// Always send the first page. After the first page that does not
		// fit, only the snapshot still needs the rest of the rows.
		if i > 0 && size > remaining {
			remaining = 0
			continue
		}
		remaining -= size
		page.Tickets = slices.Clone(page.Tickets)
		batch.Pages = append(batch.Pages, page)
		batch.NextOffset = end
	}
	if batch.NextOffset == result.Shown {
		batch.NextOffset = 0
	}
	if err := ctx.Err(); err != nil {
		return web.ArchiveQueryResponse{}, err
	}
	batch.Snapshot = hex.EncodeToString(snapshot.Sum(nil))
	if req.Snapshot != "" && req.Snapshot != batch.Snapshot {
		return web.ArchiveQueryResponse{}, web.ErrArchiveSnapshot
	}
	return result, nil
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
