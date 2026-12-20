package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type boardReviewMock struct {
	boardMockService
	reads []string
	err   error
}

func (m *boardReviewMock) GetBoardReviewOutcome(_ context.Context, id string) (BoardReviewOutcome, error) {
	m.reads = append(m.reads, id)
	return BoardReviewOutcome{ID: id, Title: "Check", Status: "human_review", CanControl: true,
		FinalSummary: "Verified", ReviewRevision: "current"}, m.err
}

func TestBoardReviewOutcomes(t *testing.T) {
	svc := &boardReviewMock{}
	srv := startAuthTestServer(t, svc, "board-secret")
	const query = `{"view":"desktop","projection":"review_ids"}`
	const ids = `"review_ids":["a","b"],"groups":[{"key":"project:","order":0,"count":2}]`
	const outcome = `{"id":"a","title":"Check","status":"human_review","can_control":true,"final_summary":"Verified","review_revision":"current"}`
	for _, tc := range []struct {
		name   string
		body   string
		noAuth bool
		err    error
		status int
		want   string
		reads  []string
	}{
		{name: "first only", body: query, status: 200, want: `{` + ids + `,"first_outcome":` + outcome + `}`, reads: []string{"a"}},
		{name: "missing first keeps the queue", body: query, err: ErrTicketNotFound, status: 200, want: `{` + ids + `}`, reads: []string{"a"}},
		{name: "empty", body: `{"view":"desktop","projection":"review_ids","source":"team"}`, status: 200, want: `{"review_ids":[]}`},
		{name: "paged", body: `{"view":"desktop","projection":"review_ids","text":"oversized"}`, status: 200, want: `{"paged":true}`},
		{name: "outcome", status: 200, want: outcome, reads: []string{"a"}},
		{name: "missing", err: ErrTicketNotFound, status: 404, reads: []string{"a"}},
		{name: "outcome requires auth", noAuth: true, status: 401},
		{name: "queue requires auth", body: query, noAuth: true, status: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc.err, svc.reads = tc.err, nil
			method, path := http.MethodGet, "/api/tickets/a/review-outcome"
			if tc.body != "" {
				method, path = http.MethodPost, "/api/board/query"
			}
			r := httptest.NewRequest(method, "http://"+srv.Addr()+path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			if !tc.noAuth {
				r.Header.Set("Authorization", "Bearer board-secret")
			}
			w := httptest.NewRecorder()
			srv.httpSrv.Handler.ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, tc.reads, svc.reads)
			if tc.want != "" {
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				require.JSONEq(t, tc.want, w.Body.String())
			}
		})
	}
}
