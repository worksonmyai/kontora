package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type bootstrapMockService struct {
	mockService
	revision      int64
	reload        bool
	queries       []BoardQueryRequest
	result        BoardQueryResponse
	activityReads int
}

func (s *bootstrapMockService) ConfigRevision() int64 { return s.revision }

func (s *bootstrapMockService) QueryBoard(_ context.Context, q BoardQueryRequest) BoardQueryResponse {
	s.queries = append(s.queries, q)
	if s.reload {
		s.revision++
	}
	return s.result
}

func (s *bootstrapMockService) BoardActivity() BoardActivity {
	s.activityReads++
	return BoardActivity{}
}

const bootstrapBody = `{"config_revision":12,"board":{"view":"desktop","source":"team","windows":[{"column":"done","limit":5}]}}`

func bootstrapRequestForTest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/bootstrap", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestBootstrapBoard(t *testing.T) {
	result := BoardQueryResponse{
		Windows: []BoardPage{{Column: "done", Total: 8, Continue: "next", Tickets: []TicketInfo{{ID: "task", Source: "team"}}}},
		Total:   8,
		BoardActivity: BoardActivity{
			StatusCounts: map[string]int{"in_progress": 3}, RunningAgents: 2,
			AgentRunning: map[string]int{"dev": 3}, GlobalNeedsInput: 1,
		},
	}
	for _, tc := range []struct {
		name, origin string
		bearer       bool
		status       int
	}{
		{name: "missing credentials", status: http.StatusUnauthorized},
		{name: "cross-origin session", origin: "https://other.example", status: http.StatusForbidden},
		{name: "same-origin session", origin: "http://127.0.0.1:8080", status: http.StatusOK},
		{name: "shared bearer", bearer: true, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &bootstrapMockService{revision: 12, result: result}
			s, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "board-secret", nil, "test", slog.Default())
			require.NoError(t, err)
			r := bootstrapRequestForTest(bootstrapBody)
			if tc.bearer {
				r.Header.Set("Authorization", "Bearer board-secret")
			}
			if tc.origin != "" {
				r.AddCookie(&http.Cookie{Name: tokenCookieName, Value: s.browserSession(time.Now())})
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			s.httpSrv.Handler.ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status != http.StatusOK {
				assert.Empty(t, svc.queries)
				return
			}
			assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			assert.Equal(t, []BoardQueryRequest{{View: "desktop", Source: "team", Windows: []BoardWindow{{Column: "done", Limit: 5}}}}, svc.queries)
			assert.Zero(t, svc.activityReads)
			board, err := json.Marshal(svc.result)
			require.NoError(t, err)
			assert.JSONEq(t, `{"config_revision":12,"board":`+string(board)+`}`, w.Body.String())
		})
	}
}

func TestBootstrapInvalidRequest(t *testing.T) {
	q := BoardQueryRequest{View: "desktop"}
	cursor := q.Continuation(BoardWindow{Column: "done"}, 5, [32]byte{})
	for _, tc := range []struct{ name, body string }{
		{"empty", ""},
		{"null", `null`},
		{"no board", `{"config_revision":12}`},
		{"null board", `{"config_revision":12,"board":null}`},
		{"no revision", `{"board":{"view":"desktop"}}`},
		{"null revision", `{"config_revision":null,"board":{"view":"desktop"}}`},
		{"negative revision", `{"config_revision":-1,"board":{"view":"desktop"}}`},
		{"fractional revision", `{"config_revision":12.5,"board":{"view":"desktop"}}`},
		{"string revision", `{"config_revision":"12","board":{"view":"desktop"}}`},
		{"extra field", `{"config_revision":12,"activity":true,"board":{"view":"desktop"}}`},
		{"wrong case", `{"config_revision":12,"board":{"View":"desktop"}}`},
		{"duplicate field", `{"config_revision":12,"board":{"view":"phone-home","view":"desktop"}}`},
		{"null filter", `{"config_revision":12,"board":{"view":"desktop","text":null}}`},
		{"bad view", `{"config_revision":12,"board":{"view":"archive"}}`},
		{"bad filter", `{"config_revision":12,"board":{"view":"desktop","flags":["unknown"]}}`},
		{"bad window", `{"config_revision":12,"board":{"view":"desktop","windows":[{"column":"done","limit":101}]}}`},
		{"unknown window field", `{"config_revision":12,"board":{"view":"desktop","windows":[{"column":"done","limit":1,"other":1}]}}`},
		{"retry", `{"config_revision":12,"board":{"view":"desktop","retry":true}}`},
		{"continuation", `{"config_revision":12,"board":{"view":"desktop","windows":[{"column":"done","limit":5,"continue":"` + cursor + `"}]}}`},
		{"projection", `{"config_revision":12,"board":{"view":"desktop","projection":"review_ids"}}`},
		{"trailing object", bootstrapBody + `{}`},
		{"too large", bootstrapBody + strings.Repeat(" ", boardRequestMax)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &bootstrapMockService{revision: 12}
			s := Server{svc: svc}
			w := httptest.NewRecorder()
			s.handleBootstrap(w, bootstrapRequestForTest(tc.body))
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Empty(t, svc.queries)
		})
	}
}

func TestBootstrapConflict(t *testing.T) {
	for _, tc := range []struct {
		name          string
		revision      int64
		reload, stale bool
		queries       int
	}{
		{"already changed", 13, false, false, 0},
		{"reload during query", 12, true, false, 1},
		{"stale board", 12, false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &bootstrapMockService{revision: tc.revision, reload: tc.reload, result: BoardQueryResponse{Stale: tc.stale}}
			s := Server{svc: svc}
			w := httptest.NewRecorder()
			s.handleBootstrap(w, bootstrapRequestForTest(bootstrapBody))
			assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			assert.NotContains(t, w.Body.String(), `"board":`)
			assert.Len(t, svc.queries, tc.queries)
		})
	}
}
