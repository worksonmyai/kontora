package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type reviewCompletionMock struct {
	*mockService
	complete func(id string, req ReviewCompleteRequest) (TicketInfo, error)
}

func (m *reviewCompletionMock) GetTicketDetail(id string) (TicketInfo, error) {
	info, err := m.GetTicket(id)
	info.ReviewRevision = "reviewed"
	return info, err
}

func (m *reviewCompletionMock) CompleteReview(_ context.Context, id string, req ReviewCompleteRequest) (TicketInfo, error) {
	return m.complete(id, req)
}

func TestReviewCompleteAPI(t *testing.T) {
	const path = "/api/tickets/tst-review"
	const valid = `{"review_revision":"reviewed"}`
	for _, tc := range []struct {
		name, body  string
		path        string
		serviceErr  error
		status      int
		withoutImpl bool
	}{
		{name: "success", body: valid, status: http.StatusOK},
		{name: "conflict", body: valid, serviceErr: ErrInvalidState, status: http.StatusConflict},
		{name: "missing service", body: valid, withoutImpl: true, status: http.StatusServiceUnavailable},
		{name: "unsafe ID", path: "/api/tickets/bad%2Fid", body: valid, status: http.StatusBadRequest},
		{name: "bodyless", status: http.StatusBadRequest},
		{name: "truncated", body: `{"review_revision":`, status: http.StatusBadRequest},
		{name: "array", body: `[]`, status: http.StatusBadRequest},
		{name: "null body", body: `null`, status: http.StatusBadRequest},
		{name: "missing field", body: `{}`, status: http.StatusBadRequest},
		{name: "null revision", body: `{"review_revision":null}`, status: http.StatusBadRequest},
		{name: "numeric revision", body: `{"review_revision":123}`, status: http.StatusBadRequest},
		{name: "blank revision", body: `{"review_revision":" \t\n"}`, status: http.StatusBadRequest},
		{name: "NUL", body: `{"review_revision":"reviewed\u0000"}`, status: http.StatusBadRequest},
		{name: "unknown field", body: `{"review_revision":"reviewed","force":true}`, status: http.StatusBadRequest},
		{name: "case variant", body: `{"REVIEW_REVISION":"reviewed"}`, status: http.StatusBadRequest},
		{name: "duplicate", body: `{"review_revision":"old","review_revision":"reviewed"}`, status: http.StatusBadRequest},
		{name: "trailing object", body: valid + `{}`, status: http.StatusBadRequest},
		{name: "oversize", body: valid + strings.Repeat(" ", 64<<10), status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			base := &mockService{tickets: []TicketInfo{{ID: "tst-review", Status: "human_review", FinalSummary: "Reviewed result"}}}
			var svc TicketService = base
			if !tc.withoutImpl {
				svc = &reviewCompletionMock{mockService: base, complete: func(id string, req ReviewCompleteRequest) (TicketInfo, error) {
					calls++
					require.Equal(t, "tst-review", id)
					require.Equal(t, "reviewed", req.ReviewRevision)
					return TicketInfo{ID: id, Status: "done", FinalSummary: "Reviewed result"}, tc.serviceErr
				}}
			}
			server, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "", nil, "", slog.Default())
			require.NoError(t, err)
			request := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				server.httpSrv.Handler.ServeHTTP(w, r)
				return w
			}
			target := path
			if tc.path != "" {
				target = tc.path
			}
			res := request(http.MethodPost, target+"/review-complete", tc.body)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			if tc.status == http.StatusOK || tc.serviceErr != nil {
				require.Equal(t, 1, calls)
			} else {
				require.Zero(t, calls)
			}
			if tc.status == http.StatusOK {
				body := res.Body.String()
				require.JSONEq(t, `"done"`, mustJSONField(t, body, "status"))
				require.JSONEq(t, `"Reviewed result"`, mustJSONField(t, body, "final_summary"))
				require.NotContains(t, body, `"review_revision"`)
				detail := request(http.MethodGet, path, "")
				require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
				require.JSONEq(t, `"reviewed"`, mustJSONField(t, detail.Body.String(), "review_revision"))
				require.NotContains(t, request(http.MethodGet, "/api/tickets", "").Body.String(), `"review_revision"`)
			}
		})
	}
}
