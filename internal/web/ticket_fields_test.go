package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type fieldEditor struct {
	TicketService
	patches []TicketFieldPatch
}

func (*fieldEditor) AppliedTicketFields() pluginwire.TicketFieldCatalog { return nil }
func (*fieldEditor) GetTicketFields(string) (TicketFieldState, error)   { return TicketFieldState{}, nil }
func (e *fieldEditor) PatchTicketFields(_ context.Context, _ string, patch TicketFieldPatch) (TicketFieldState, error) {
	e.patches = append(e.patches, patch)
	return TicketFieldState{Fields: patch.Set}, nil
}

type fieldQueryRecorder struct {
	TicketService
	query pluginwire.TicketFieldQuery
}

func (s *fieldQueryRecorder) ListTicketsWithFields(_ context.Context, _ bool, q pluginwire.TicketFieldQuery) ([]TicketInfo, error) {
	s.query = q
	return nil, nil
}

func TestTicketFieldListPreservesNumbers(t *testing.T) {
	svc := &fieldQueryRecorder{}
	mux := http.NewServeMux()
	(&Server{svc: svc}).registerTicketFields(mux)
	w := httptest.NewRecorder()
	body := `{"field_filters":[{"key":"a/rank","in":[1,1.0000000000000001]}]}`
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/tickets/query-fields", strings.NewReader(body)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, svc.query.FieldFilters, 1)
	require.Equal(t, []any{json.Number("1"), json.Number("1.0000000000000001")}, svc.query.FieldFilters[0].In)
}

func TestTicketFieldEditsRejectAmbiguousInput(t *testing.T) {
	svc := &fieldEditor{}
	mux := http.NewServeMux()
	(&Server{svc: svc}).registerTicketFields(mux)
	for _, body := range []string{
		`{"set":{"a/b":true}}`,
		`{"schema_revision":"s","field_revision":"r","set":{"a/b":false,"a/b":true}}`,
		`{"schema_revision":"s","field_revision":"r","set":{"a/b":null}}`,
		`{"schema_revision":"s","field_revision":"r","body":"test"}`,
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/tickets/abc-1234/fields", strings.NewReader(body)))
		require.Equal(t, http.StatusBadRequest, w.Code, body)
	}
	require.Empty(t, svc.patches)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/tickets/abc-1234/fields", strings.NewReader(`{"schema_revision":"s","field_revision":"r","set":{"a/b":false,"a/rank":1.0000000000000001}}`)))
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, svc.patches, 1)
	require.Equal(t, false, svc.patches[0].Set["a/b"])
	rank := svc.patches[0].Set["a/rank"]
	require.Equal(t, json.Number("1.0000000000000001"), rank)
	_, err := pluginwire.ValidateTicketFieldValue(pluginwire.Field{Type: "int"}, rank)
	require.Error(t, err)
}
