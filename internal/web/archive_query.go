package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const (
	archiveRequestMax  = 64 << 10
	ArchivePageMax     = 100
	ArchiveBatchMax    = 20
	archiveRevisionMax = 128
)

var ErrArchiveSnapshot = errors.New("archive changed; restart the query")

// ArchiveToken is one parsed Archive search term. Repeats of one key widen
// the search; different keys narrow it.
type ArchiveToken struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Exact bool   `json:"exact,omitempty"`
}

// ArchiveQueryRequest selects primary Archive rows using parsed filters.
// A missing filter (or "all" for status, pipeline and agent) is unrestricted.
// CutoffMS is an inclusive lower bound on the archive date.
// Pages requests a batch starting at Offset. Revisions are relative to that
// offset. An empty revision requests the full page.
type ArchiveQueryRequest struct {
	Text      string         `json:"text,omitempty"`
	Tokens    []ArchiveToken `json:"tokens,omitempty"`
	Status    string         `json:"status,omitempty"`
	Project   string         `json:"project,omitempty"`
	Pipeline  string         `json:"pipeline,omitempty"`
	Agent     string         `json:"agent,omitempty"`
	CutoffMS  *int64         `json:"cutoff_ms,omitempty"`
	SortKey   string         `json:"sort_key,omitempty"`
	SortDir   string         `json:"sort_dir,omitempty"`
	Offset    int            `json:"offset,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	Pages     int            `json:"pages,omitempty"`
	Revisions []string       `json:"revisions,omitempty"`
	Snapshot  string         `json:"snapshot,omitempty"`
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
	Tickets []ArchivedTicketInfo `json:"tickets,omitzero"`
	Total   int                  `json:"total"`
	Shown   int                  `json:"shown"`
	Facets  ArchiveFacets        `json:"facets"`
	*ArchiveBatch
}

type ArchiveBatch struct {
	Snapshot   string        `json:"snapshot"`
	Pages      []ArchivePage `json:"pages"`
	NextOffset int           `json:"next_offset"`
}

type ArchivePage struct {
	Offset    int                  `json:"offset"`
	Revision  string               `json:"revision"`
	Tickets   []ArchivedTicketInfo `json:"tickets,omitempty"`
	Unchanged bool                 `json:"unchanged,omitempty"`
}

type ArchiveCountResponse struct {
	Count int `json:"count"`
}

func (q ArchiveQueryRequest) validatePaging() error {
	if q.Offset < 0 || q.Limit < 0 || q.Limit > ArchivePageMax {
		return fmt.Errorf("invalid archive page: offset must be nonnegative and limit at most %d", ArchivePageMax)
	}
	if q.Pages < 0 || q.Pages > ArchiveBatchMax {
		return fmt.Errorf("pages must be between 1 and %d", ArchiveBatchMax)
	}
	if q.Pages == 0 && (q.Revisions != nil || q.Snapshot != "") {
		return fmt.Errorf("archive revisions and snapshot require pages")
	}
	if q.Pages > 0 && (q.Offset%ArchivePageMax != 0 || (q.Limit != 0 && q.Limit != ArchivePageMax)) {
		return fmt.Errorf("archive batches require an offset divisible by %d and a limit of %d", ArchivePageMax, ArchivePageMax)
	}
	if q.Revisions != nil && len(q.Revisions) != q.Pages {
		return fmt.Errorf("expected one revision per archive page")
	}
	if len(q.Snapshot) > archiveRevisionMax {
		return fmt.Errorf("archive snapshot is too long")
	}
	for _, revision := range q.Revisions {
		if len(revision) > archiveRevisionMax {
			return fmt.Errorf("archive revision is too long")
		}
	}
	return nil
}

// Validate checks filters and page bounds for HTTP and in-process callers.
func (q ArchiveQueryRequest) Validate() error {
	if err := q.validatePaging(); err != nil {
		return err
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

// Keep omitted fields distinct from explicit zero and null. Legacy requests
// allow limit:0, but a batch only accepts the fixed page size.
type archiveQueryBody struct {
	ArchiveQueryRequest
	Pages     json.RawMessage `json:"pages"`
	Limit     json.RawMessage `json:"limit"`
	Offset    json.RawMessage `json:"offset"`
	Revisions json.RawMessage `json:"revisions"`
	Snapshot  json.RawMessage `json:"snapshot"`
}

func (b *archiveQueryBody) decodePaging() bool {
	q := &b.ArchiveQueryRequest
	if b.Limit != nil && json.Unmarshal(b.Limit, &q.Limit) != nil {
		return false
	}
	if b.Offset != nil && json.Unmarshal(b.Offset, &q.Offset) != nil {
		return false
	}
	if b.Pages == nil {
		return b.Revisions == nil && b.Snapshot == nil
	}
	if json.Unmarshal(b.Pages, &q.Pages) != nil || q.Pages <= 0 {
		return false
	}
	if (b.Limit != nil && q.Limit == 0) || string(b.Offset) == "null" {
		return false
	}
	if b.Snapshot != nil && (string(b.Snapshot) == "null" || json.Unmarshal(b.Snapshot, &q.Snapshot) != nil) {
		return false
	}
	if b.Revisions != nil {
		var revisions []*string
		if json.Unmarshal(b.Revisions, &revisions) != nil || revisions == nil || len(revisions) > ArchiveBatchMax {
			return false
		}
		q.Revisions = make([]string, len(revisions))
		for i, revision := range revisions {
			if revision == nil {
				return false
			}
			q.Revisions[i] = *revision
		}
	}
	return true
}

func (s *Server) handleArchiveQuery(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(ArchiveQueryService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Archive query is unavailable")
		return
	}
	var body *archiveQueryBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, archiveRequestMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body == nil || dec.Decode(new(any)) != io.EOF || !body.decodePaging() {
		writeJSONError(w, http.StatusBadRequest, "Invalid archive query JSON")
		return
	}
	req := body.ArchiveQueryRequest
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := svc.QueryArchive(r.Context(), req)
	if errors.Is(err, ErrArchiveSnapshot) {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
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
