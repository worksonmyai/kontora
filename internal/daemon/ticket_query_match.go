package daemon

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func ticketQueryPathBasename(path string) string {
	if strings.TrimRight(path, "/") == "" {
		return path
	}
	return filepath.Base(path)
}

func ticketQueryEpicID(t web.TicketInfo) string {
	if t.Kind == string(ticket.KindEpic) {
		return t.ID
	}
	if t.Parent != nil {
		return t.Parent.ID
	}
	return ""
}

func ticketQueryTextMatches(t web.TicketInfo, basename, foldedQuery string, extraFields ...string) bool {
	if foldedQuery == "" {
		return true
	}
	matches := func(field string) bool { return strings.Contains(archiveLower(field), foldedQuery) }
	return matches(t.Title) || matches(t.ID) || matches(basename) || matches(t.Pipeline) || slices.ContainsFunc(extraFields, matches)
}

func ticketQueryTermMatches(rawField, foldedField, value string, exact, exactCase bool) bool {
	if exact && exactCase {
		return rawField == value
	}
	foldedValue := archiveLower(value)
	if exact {
		return foldedField == foldedValue
	}
	return strings.Contains(foldedField, foldedValue)
}
