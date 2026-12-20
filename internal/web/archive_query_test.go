package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type archiveQueryStub struct {
	*mockService
	queries []ArchiveQueryRequest
	count   int
	batch   *ArchiveBatch
	err     error
}

func (s *archiveQueryStub) QueryArchive(_ context.Context, req ArchiveQueryRequest) (ArchiveQueryResponse, error) {
	s.queries = append(s.queries, req)
	if req.Pages > 0 {
		return ArchiveQueryResponse{Total: 250, Shown: 201, ArchiveBatch: s.batch}, s.err
	}
	return ArchiveQueryResponse{
		Tickets: []ArchivedTicketInfo{{ID: "arc-a", Title: "Old work", Status: "done"}}, Total: 3, Shown: 2,
		Facets: ArchiveFacets{Status: []string{"done", "unknown"}, Project: []string{}, Pipeline: []string{}, Agent: []string{}},
	}, nil
}

func (s *archiveQueryStub) ArchiveCount(context.Context) (int, error) { return s.count, nil }

func TestArchiveQueryHandler(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"default", `{}`, http.StatusOK},
		{"legacy zero limit", `{"limit":0}`, http.StatusOK},
		{"filtered page", `{"text":"old work","tokens":[{"key":"project","value":"Core API","exact":true}],"status":"done","cutoff_ms":123,"sort_key":"title","sort_dir":"asc","offset":1,"limit":1}`, http.StatusOK},
		{"empty", ``, http.StatusBadRequest},
		{"null", `null`, http.StatusBadRequest},
		{"array", `[]`, http.StatusBadRequest},
		{"trailing object", `{} {}`, http.StatusBadRequest},
		{"unknown field", `{"source":"secondary"}`, http.StatusBadRequest},
		{"bad offset", `{"offset":-1}`, http.StatusBadRequest},
		{"bad limit", `{"limit":101}`, http.StatusBadRequest},
		{"zero pages", `{"pages":0}`, http.StatusBadRequest},
		{"negative pages", `{"pages":-1}`, http.StatusBadRequest},
		{"too many pages", `{"pages":21}`, http.StatusBadRequest},
		{"non-integer pages", `{"pages":1.5}`, http.StatusBadRequest},
		{"null pages", `{"pages":null}`, http.StatusBadRequest},
		{"misaligned batch", `{"pages":1,"offset":99}`, http.StatusBadRequest},
		{"null batch offset", `{"pages":1,"offset":null}`, http.StatusBadRequest},
		{"short batch limit", `{"pages":1,"limit":50}`, http.StatusBadRequest},
		{"zero batch limit", `{"pages":1,"limit":0}`, http.StatusBadRequest},
		{"revisions without pages", `{"revisions":["rev"]}`, http.StatusBadRequest},
		{"snapshot without pages", `{"snapshot":"old"}`, http.StatusBadRequest},
		{"missing revision", `{"pages":2,"revisions":["rev"]}`, http.StatusBadRequest},
		{"extra revision", `{"pages":1,"revisions":["rev",""]}`, http.StatusBadRequest},
		{"null revisions", `{"pages":1,"revisions":null}`, http.StatusBadRequest},
		{"null revision", `{"pages":1,"revisions":[null]}`, http.StatusBadRequest},
		{"invalid revision", `{"pages":1,"revisions":[123]}`, http.StatusBadRequest},
		{"long revision", `{"pages":1,"revisions":["` + strings.Repeat("a", archiveRevisionMax+1) + `"]}`, http.StatusBadRequest},
		{"null snapshot", `{"pages":1,"snapshot":null}`, http.StatusBadRequest},
		{"bad snapshot", `{"pages":1,"snapshot":{}}`, http.StatusBadRequest},
		{"long snapshot", `{"pages":1,"snapshot":"` + strings.Repeat("a", archiveRevisionMax+1) + `"}`, http.StatusBadRequest},
		{"bad sort key", `{"sort_key":"pipeline"}`, http.StatusBadRequest},
		{"bad direction", `{"sort_dir":"up"}`, http.StatusBadRequest},
		{"unknown token", `{"tokens":[{"key":"machine","value":"local"}]}`, http.StatusBadRequest},
		{"empty token", `{"tokens":[{"key":"agent","value":""}]}`, http.StatusBadRequest},
		{"oversized", `{"text":"` + strings.Repeat("a", archiveRequestMax) + `"}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &archiveQueryStub{mockService: &mockService{}}
			s := &Server{svc: stub}
			w := httptest.NewRecorder()
			s.handleArchiveQuery(w, httptest.NewRequest(http.MethodPost, "/api/archive/query", strings.NewReader(tc.body)))
			require.Equal(t, tc.status, w.Code)
			if tc.status != http.StatusOK {
				require.Empty(t, stub.queries)
				require.Contains(t, w.Body.String(), `"error"`)
				return
			}
			require.Len(t, stub.queries, 1)
			if tc.name == "filtered page" {
				require.Equal(t, ArchiveQueryRequest{
					Text: "old work", Tokens: []ArchiveToken{{Key: "project", Value: "Core API", Exact: true}},
					Status: "done", CutoffMS: new(int64(123)), SortKey: "title", SortDir: "asc", Offset: 1, Limit: 1,
				}, stub.queries[0])
			}
			require.JSONEq(t, `{"tickets":[{"id":"arc-a","title":"Old work","status":"done","wall_seconds":0}],"total":3,"shown":2,"facets":{"status":["done","unknown"],"project":[],"pipeline":[],"agent":[]}}`, w.Body.String())
		})
	}
}

func TestArchiveBatchHandler(t *testing.T) {
	stub := &archiveQueryStub{mockService: &mockService{}, batch: &ArchiveBatch{
		Snapshot: "current", Pages: []ArchivePage{
			{Offset: 100, Revision: "a", Unchanged: true},
			{Offset: 200, Revision: "b", Tickets: []ArchivedTicketInfo{{ID: "end"}}},
		},
	}}
	s := &Server{svc: stub}
	query := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handleArchiveQuery(w, httptest.NewRequest(http.MethodPost, "/api/archive/query", strings.NewReader(body)))
		return w
	}
	w := query(`{"pages":2,"offset":100,"limit":100,"revisions":["a",""],"snapshot":"current","text":"test"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []ArchiveQueryRequest{{Pages: 2, Offset: 100, Limit: 100, Revisions: []string{"a", ""}, Snapshot: "current", Text: "test"}}, stub.queries)
	require.JSONEq(t, `{"total":250,"shown":201,"facets":{"status":null,"project":null,"pipeline":null,"agent":null},"snapshot":"current","next_offset":0,"pages":[
		{"offset":100,"revision":"a","unchanged":true},
		{"offset":200,"revision":"b","tickets":[{"id":"end","title":"","status":"","wall_seconds":0}]}
	]}`, w.Body.String())

	stub.batch.Pages = []ArchivePage{}
	w = query(`{"pages":20,"offset":300}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"pages":[]`)
	require.NotContains(t, w.Body.String(), `"tickets"`)

	stub.err = ErrArchiveSnapshot
	w = query(`{"pages":1,"offset":100,"snapshot":"stale"}`)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), `"error"`)
	require.NotContains(t, w.Body.String(), `"pages"`)
}

func TestArchiveCountHandler(t *testing.T) {
	stub := &archiveQueryStub{mockService: &mockService{}, count: 7}
	s := &Server{svc: stub}
	w := httptest.NewRecorder()
	s.handleArchiveCount(w, httptest.NewRequest(http.MethodGet, "/api/archive/count", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"count":7}`, w.Body.String())
	require.Empty(t, stub.queries, "count must not load a list")
}

func TestArchiveHandlersRequireOptionalService(t *testing.T) {
	s := &Server{svc: &mockService{archivedList: []ArchivedTicketInfo{{ID: "legacy"}}}}
	for _, tc := range []struct {
		method, path string
		handler      http.HandlerFunc
	}{
		{http.MethodPost, "/api/archive/query", s.handleArchiveQuery},
		{http.MethodGet, "/api/archive/count", s.handleArchiveCount},
	} {
		w := httptest.NewRecorder()
		tc.handler(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`)))
		require.Equal(t, http.StatusNotImplemented, w.Code, tc.path)
	}
}
