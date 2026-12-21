package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestBoardFieldRequests(t *testing.T) {
	const query = `{"view":"desktop","fields":["test/rank"],"field_filters":[{"key":"test/ready","equals":false},{"key":"test/rank","equals":1.0000000000000001},{"key":"test/rank","in":[1,1e-400]}],"field_sort":{"key":"test/rank","desc":true},"schema_revision":"catalog"}`
	for _, bootstrap := range []bool{false, true} {
		svc := &bootstrapMockService{revision: 12, result: BoardQueryResponse{SchemaRevision: "catalog"}}
		s := &Server{svc: svc}
		send := func(body string, peer bool) *httptest.ResponseRecorder {
			handle := s.handleBoardQuery
			if bootstrap {
				body = `{"config_revision":12,"board":` + body + `}`
				handle = s.handleBootstrap
			}
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			if peer {
				r = r.WithContext(context.WithValue(r.Context(), peerContextKey{}, config.RemoteClient{Name: "peer"}))
			}
			w := httptest.NewRecorder()
			handle(w, r)
			return w
		}
		require.Equal(t, http.StatusForbidden, send(query, true).Code)
		for _, body := range []string{
			`{"view":"desktop","source":"team","fields":["test/rank"]}`,
			`{"view":"desktop","plugin_snapshot":true}`,
			`{"view":"desktop","field_filters":[{"key":"test/rank","equals":null}]}`,
			`{"view":"desktop","field_sort":{"key":"test/rank","desc":true,"desc":false}}`,
		} {
			require.Equal(t, http.StatusBadRequest, send(body, false).Code)
		}
		require.Empty(t, svc.queries)
		w := send(query, false)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"schema_revision":"catalog"`)
		require.Len(t, svc.queries, 1)
		q := svc.queries[0]
		require.Equal(t, []string{"test/rank"}, q.Fields)
		require.Equal(t, false, q.FieldFilters[0].Equals)
		require.Equal(t, json.Number("1.0000000000000001"), q.FieldFilters[1].Equals)
		require.Equal(t, []any{json.Number("1"), json.Number("1e-400")}, q.FieldFilters[2].In)
		require.True(t, q.FieldSort.Desc)
		require.Equal(t, "catalog", q.SchemaRevision)
		require.False(t, q.PluginSnapshot)
		svc.result.FieldError = "invalid field"
		require.Equal(t, http.StatusBadRequest, send(query, false).Code)
		svc.result.Stale = true
		require.Equal(t, http.StatusConflict, send(query, false).Code)
	}
}
