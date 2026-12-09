package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type ticketLookupTestService struct {
	TicketService
	lookup func(TicketLookupRequest) (TicketLookupResponse, error)
}

func (s ticketLookupTestService) LookupTickets(_ context.Context, req TicketLookupRequest) (TicketLookupResponse, error) {
	return s.lookup(req)
}

func TestTicketLookupUI(t *testing.T) {
	if out, err := nodeTest(t, "ticket_lookup.test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("node ticket lookup tests failed: %v\n%s", err, out)
	}
}

func TestTicketLookupStrictRequest(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
	}{
		{"search", `{"mode":"search","scope":"all","query":"font","limit":6,"filters":{"project":[{"value":"UI","exact":true}],"active":[{"start":0}]}}`, http.StatusOK},
		{"blank candidate search", `{"mode":"search","scope":"epic_candidates","epic_id":"epic-a","limit":24}`, http.StatusOK},
		{"qualified refs", `{"mode":"refs","refs":[{"source":"primary","id":"same"},{"source":"team","id":"same"}]}`, http.StatusOK},
		{"aggregates", `{"mode":"aggregates"}`, http.StatusOK},
		{"epics", `{"mode":"epics"}`, http.StatusOK},
		{"one epic", `{"mode":"epic","epic_id":"epic-a"}`, http.StatusOK},
		{"missing limit", `{"mode":"search","scope":"all"}`, http.StatusBadRequest},
		{"too many results", `{"mode":"search","scope":"all","limit":41}`, http.StatusBadRequest},
		{"oversized query", `{"mode":"search","scope":"all","limit":5,"query":"` + strings.Repeat("q", 513) + `"}`, http.StatusBadRequest},
		{"extra null", `{"mode":"refs","refs":[{"source":"primary","id":"a"}],"limit":null}`, http.StatusBadRequest},
		{"wrong mode field even when empty", `{"mode":"aggregates","query":""}`, http.StatusBadRequest},
		{"unknown filter", `{"mode":"search","scope":"all","limit":5,"filters":{"flags":[]}}`, http.StatusBadRequest},
		{"case matters", `{"mode":"search","scope":"all","Limit":5}`, http.StatusBadRequest},
		{"duplicate key", `{"mode":"search","scope":"all","limit":4,"limit":5}`, http.StatusBadRequest},
		{"duplicate nested key", `{"mode":"refs","refs":[{"source":"first","source":"second","id":"a"}]}`, http.StatusBadRequest},
		{"trailing value", `{"mode":"epics"}[]`, http.StatusBadRequest},
		{"bad activity range", `{"mode":"search","scope":"all","limit":5,"filters":{"active":[{"start":20,"end":10}]}}`, http.StatusBadRequest},
		{"Today flags", `{"mode":"search","scope":"all","limit":5,"filters":{"is":["shipped-today","waiting","scheduled-today","failed-today","running"]}}`, http.StatusOK},
		{"bad flag", `{"mode":"search","scope":"all","limit":5,"filters":{"is":["shipped"]}}`, http.StatusBadRequest},
		{"no refs", `{"mode":"refs","refs":[]}`, http.StatusBadRequest},
		{"unqualified ref", `{"mode":"refs","refs":[{"id":"a"}]}`, http.StatusBadRequest},
		{"invalid id", `{"mode":"refs","refs":[{"source":"primary","id":"../a"}]}`, http.StatusBadRequest},
		{"oversized ref batch", `{"mode":"refs","refs":[` + strings.Repeat(`{"source":"primary","id":"a"},`, 64) + `{"source":"primary","id":"a"}]}`, http.StatusBadRequest},
		{"oversized body", strings.Repeat(" ", ticketLookupBodyMax) + `{"mode":"epics"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			s := Server{svc: ticketLookupTestService{lookup: func(req TicketLookupRequest) (TicketLookupResponse, error) {
				called = true
				require.NotEmpty(t, req.Mode)
				return TicketLookupResponse{}, nil
			}}}
			rec := httptest.NewRecorder()
			s.handleTicketLookup(rec, httptest.NewRequest(http.MethodPost, "/api/tickets/lookup", strings.NewReader(tc.body)))
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.status == http.StatusOK, called)
		})
	}
}

func TestTicketLookupResponse(t *testing.T) {
	for _, tc := range []struct {
		body string
		out  TicketLookupResponse
		want string
	}{
		{`{"mode":"search","scope":"primary","limit":6}`, TicketLookupResponse{Tickets: []TicketLookupRow{}, Total: new(0)}, `{"tickets":[],"total":0}`},
		{`{"mode":"refs","refs":[{"source":"primary","id":"unknown"}]}`, TicketLookupResponse{Tickets: []TicketLookupRow{}}, `{"tickets":[]}`},
		{`{"mode":"refs","refs":[{"source":"team","id":"a"}]}`, TicketLookupResponse{Tickets: []TicketLookupRow{{Source: "team", ID: "a", Title: "Found", Status: "open"}}},
			`{"tickets":[{"source":"team","id":"a","title":"Found","status":"open","kontora":false,"execution_active":false,"stage":"","pipeline":"","agent":"","path":""}]}`},
		{`{"mode":"epics"}`, TicketLookupResponse{Epics: []TicketEpicLookup{}}, `{"epics":[]}`},
	} {
		s := Server{svc: ticketLookupTestService{lookup: func(TicketLookupRequest) (TicketLookupResponse, error) { return tc.out, nil }}}
		rec := httptest.NewRecorder()
		s.handleTicketLookup(rec, httptest.NewRequest(http.MethodPost, "/api/tickets/lookup", strings.NewReader(tc.body)))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.JSONEq(t, tc.want, rec.Body.String())
	}
	s := Server{svc: ticketLookupTestService{lookup: func(TicketLookupRequest) (TicketLookupResponse, error) {
		return TicketLookupResponse{}, ErrTicketNotFound
	}}}
	rec := httptest.NewRecorder()
	s.handleTicketLookup(rec, httptest.NewRequest(http.MethodPost, "/api/tickets/lookup", strings.NewReader(`{"mode":"epic","epic_id":"not-found"}`)))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.True(t, json.Valid(rec.Body.Bytes()))
}
