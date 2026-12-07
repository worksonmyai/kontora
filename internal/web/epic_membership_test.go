package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type expectedParentService struct {
	mockService
	parent string
	calls  int
}

func (s *expectedParentService) ClearParentIf(id, expected string) error {
	s.calls++
	if id != "child" || expected != s.parent {
		return ErrInvalidState
	}
	s.parent = ""
	return nil
}

func TestUnparentExpectedParent(t *testing.T) {
	svc := &expectedParentService{parent: "epic-b"}
	svc.getTicket = &TicketInfo{ID: "child"}
	server := &Server{svc: svc}
	request := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/tickets/child/unparent", strings.NewReader(body))
		r.SetPathValue("id", "child")
		w := httptest.NewRecorder()
		server.handleClearParent(w, r)
		return w.Code
	}

	require.Equal(t, http.StatusBadRequest, request(`{}`))
	require.Equal(t, http.StatusBadRequest, request(`{"expected_parent":"epic-b"} {}`))
	require.Zero(t, svc.calls)
	require.Equal(t, http.StatusConflict, request(`{"expected_parent":"epic-a"}`))
	require.Equal(t, "epic-b", svc.parent)
	require.Equal(t, http.StatusOK, request(`{"expected_parent":"epic-b"}`))
	require.Empty(t, svc.parent)
	require.Equal(t, 2, svc.calls)
	require.Empty(t, svc.relationCalls, "conditional requests must not use the unguarded write")
	require.Equal(t, http.StatusOK, request(""))
	require.Equal(t, 2, svc.calls)
	require.Len(t, svc.relationCalls, 1, "bodyless requests keep the legacy behavior")
}
