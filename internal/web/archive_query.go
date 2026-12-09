package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const (
	archiveRequestMax = 64 << 10
	ArchivePageMax    = 100
)

// ArchiveToken is one parsed Archive search term. Repeats of one key widen
// the search; different keys narrow it.
type ArchiveToken struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Exact bool   `json:"exact,omitempty"`
}

// ArchiveQueryRequest selects a page of primary Archive rows using parsed filters.
// A missing filter (or "all" for status, pipeline and agent) is unrestricted.
// CutoffMS is an inclusive lower bound on the archive date.
type ArchiveQueryRequest struct {
	Text     string         `json:"text,omitempty"`
	Tokens   []ArchiveToken `json:"tokens,omitempty"`
	Status   string         `json:"status,omitempty"`
	Project  string         `json:"project,omitempty"`
	Pipeline string         `json:"pipeline,omitempty"`
	Agent    string         `json:"agent,omitempty"`
	CutoffMS *int64         `json:"cutoff_ms,omitempty"`
	SortKey  string         `json:"sort_key,omitempty"`
	SortDir  string         `json:"sort_dir,omitempty"`
	Offset   int            `json:"offset,omitempty"`
	Limit    int            `json:"limit,omitempty"`
}

// ArchiveFacets lists the available pills across the whole archive, regardless
// of the search and page. Empty choices ("Any") are supplied by the UI.
type ArchiveFacets struct {
	Status   []string `json:"status"`
	Project  []string `json:"project"`
	Pipeline []string `json:"pipeline"`
	Agent    []string `json:"agent"`
}

type ArchiveQueryResponse struct {
	Tickets []ArchivedTicketInfo `json:"tickets"`
	Total   int                  `json:"total"`
	Shown   int                  `json:"shown"`
	Facets  ArchiveFacets        `json:"facets"`
}

type ArchiveCountResponse struct {
	Count int `json:"count"`
}

// Validate checks filters and page bounds for HTTP and in-process callers.
func (q ArchiveQueryRequest) Validate() error {
	if q.Offset < 0 || q.Limit < 0 || q.Limit > ArchivePageMax {
		return fmt.Errorf("invalid archive page: offset must be nonnegative and limit at most %d", ArchivePageMax)
	}
	switch q.SortKey {
	case "", "archived", "wall", "id", "title", "project", "status":
	default:
		return fmt.Errorf("invalid archive sort key")
	}
	switch q.SortDir {
	case "", "asc", "desc":
	default:
		return fmt.Errorf("invalid archive sort direction")
	}
	if len(q.Tokens) > 128 {
		return fmt.Errorf("too many archive tokens")
	}
	for _, tok := range q.Tokens {
		switch tok.Key {
		case "project", "agent", "pipeline", "status", "branch":
		default:
			return fmt.Errorf("invalid archive token key")
		}
		if tok.Value == "" {
			return fmt.Errorf("archive token value must not be empty")
		}
	}
	return nil
}

// ArchiveQueryService is optional; the legacy list is not used as a fallback.
type ArchiveQueryService interface {
	QueryArchive(context.Context, ArchiveQueryRequest) (ArchiveQueryResponse, error)
	ArchiveCount(context.Context) (int, error)
}

func (s *Server) handleArchiveQuery(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(ArchiveQueryService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Archive query is unavailable")
		return
	}
	var req *ArchiveQueryRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, archiveRequestMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req == nil || dec.Decode(new(any)) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "Invalid archive query JSON")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := svc.QueryArchive(r.Context(), *req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleArchiveCount(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(ArchiveQueryService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Archive count is unavailable")
		return
	}
	count, err := svc.ArchiveCount(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ArchiveCountResponse{Count: count})
}
