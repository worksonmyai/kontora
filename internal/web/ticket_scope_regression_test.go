package web

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnparentIfRouteRequiresExpectedParent(t *testing.T) {
	const route = "/api/tickets/child/unparent-if"
	svc := &expectedParentService{parent: "epic-b"}
	svc.getTicket = &TicketInfo{ID: "child"}
	handler := secondaryTestHandler(t, svc)
	for _, body := range []string{"", `null`, `{}`, `{"expected_parent":""}`, `{"expected_parent":"../epic-b"}`, `{"expected_parent":"epic-b","extra":true}`, `{"expected_parent":"epic-b"} {}`} {
		t.Run(body, func(t *testing.T) {
			w := secondaryRequest(handler, http.MethodPost, route, body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Zero(t, svc.calls)
			require.Equal(t, "epic-b", svc.parent)
			require.Empty(t, svc.relationCalls)
		})
	}

	w := secondaryRequest(handler, http.MethodPost, route, `{"expected_parent":"epic-a"}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "epic-b", svc.parent)
	w = secondaryRequest(handler, http.MethodPost, route, `{"expected_parent":"epic-b"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, svc.parent)
	require.Equal(t, 2, svc.calls)
	require.Empty(t, svc.relationCalls, "guarded requests must never call the unconditional service")

	legacy := &mockService{getTicket: &TicketInfo{ID: "child"}}
	handler = secondaryTestHandler(t, legacy)
	w = secondaryRequest(handler, http.MethodPost, route, `{"expected_parent":"epic-b"}`)
	require.Equal(t, http.StatusNotImplemented, w.Code, w.Body.String())
	require.Empty(t, legacy.relationCalls)
}
