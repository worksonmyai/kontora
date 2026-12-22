package web

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"net/http"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type TicketFieldPatch struct {
	FieldRevision  string         `json:"field_revision"`
	SchemaRevision string         `json:"schema_revision"`
	Set            map[string]any `json:"set,omitempty"`
	Unset          []string       `json:"unset,omitempty"`
}

func (p *TicketFieldPatch) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain TicketFieldPatch
	return jsonv2.UnmarshalDecode(dec, (*plain)(p), pluginwire.TicketFieldNumbers(dec.Options()))
}

type TicketFieldState struct {
	FieldRevision  string         `json:"field_revision"`
	SchemaRevision string         `json:"schema_revision"`
	Fields         map[string]any `json:"fields"`
	Invalid        []string       `json:"invalid,omitempty"`
	Conflict       bool           `json:"conflict,omitempty"`
}

type ticketFieldService interface {
	AppliedTicketFields() pluginwire.TicketFieldCatalog
	GetTicketFields(string) (TicketFieldState, error)
	PatchTicketFields(context.Context, string, TicketFieldPatch) (TicketFieldState, error)
}

func (s *Server) registerTicketFields(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ticket-fields", s.handleTicketFields)
	mux.HandleFunc("POST /api/tickets/query-fields", s.handleListTicketFields)
	mux.HandleFunc("GET /api/tickets/{id}/fields", s.handleTicketFields)
	mux.HandleFunc("PUT /api/tickets/{id}/fields", s.handleTicketFields)
}

func (s *Server) handleListTicketFields(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(interface {
		ListTicketsWithFields(context.Context, bool, pluginwire.TicketFieldQuery) ([]TicketInfo, error)
	})
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "ticket fields are unavailable")
		return
	}
	var req struct {
		pluginwire.TicketFieldQuery
		IncludeHidden bool `json:"include_hidden"`
	}
	if err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, 512<<10), &req, jsonv2.RejectUnknownMembers(true), rejectJSONNull); err != nil || !req.Active() {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket field query")
		return
	}
	rows, err := svc.ListTicketsWithFields(r.Context(), req.IncludeHidden, req.TicketFieldQuery)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (s *Server) handleTicketFields(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(ticketFieldService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "ticket fields are unavailable")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		catalog := svc.AppliedTicketFields()
		writeJSON(w, http.StatusOK, map[string]any{"fields": catalog, "schema_revision": catalog.Revision()})
		return
	}
	if !ticket.IsSafeID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket ID")
		return
	}
	var state TicketFieldState
	var err error
	if r.Method == http.MethodPut {
		var patch TicketFieldPatch
		if err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, 512<<10), &patch, jsonv2.RejectUnknownMembers(true), rejectJSONNull); err != nil || patch.FieldRevision == "" || patch.SchemaRevision == "" {
			writeJSONError(w, http.StatusBadRequest, "provide a field patch with field_revision and schema_revision")
			return
		}
		state, err = svc.PatchTicketFields(r.Context(), id, patch)
	} else {
		state, err = svc.GetTicketFields(id)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}
