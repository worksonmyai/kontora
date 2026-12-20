package web

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
)

type EditTicketRequest struct {
	ExpectedEditRevision string  `json:"expected_edit_revision"`
	Description          *string `json:"description,omitempty"`
	Pipeline             *string `json:"pipeline,omitempty"`
	Path                 *string `json:"path,omitempty"`
	Agent                *string `json:"agent,omitempty"`
	Branch               *string `json:"branch,omitempty"`
	BaseBranch           *string `json:"base_branch,omitempty"`
}

func (r EditTicketRequest) Update() (UpdateTicketRequest, error) {
	if strings.TrimSpace(r.ExpectedEditRevision) == "" || strings.ContainsAny(r.ExpectedEditRevision, "\x00\r\n") {
		return UpdateTicketRequest{}, errors.New("expected_edit_revision is required")
	}
	if r.Description == nil && r.Pipeline == nil && r.Path == nil && r.Agent == nil && r.Branch == nil && r.BaseBranch == nil {
		return UpdateTicketRequest{}, errors.New("specify at least one field to edit")
	}
	req := UpdateTicketRequest{
		Description: r.Description, Pipeline: r.Pipeline, Path: r.Path,
		Agent: r.Agent, Branch: r.Branch, BaseBranch: r.BaseBranch,
	}
	return req, req.ValidateDescription()
}

func (s *Server) handleEditTicket(w http.ResponseWriter, r *http.Request) {
	id, source := r.PathValue("id"), r.PathValue("source")
	if source != "" {
		if _, ok := s.secondaryService(w, r); !ok {
			return
		}
	}
	if !ticket.IsSafeID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket ID")
		return
	}
	var req EditTicketRequest
	if err := jsonv2.UnmarshalRead(r.Body, &req, jsonv2.RejectUnknownMembers(true), rejectJSONNull); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket edit request")
		return
	}
	if _, err := req.Update(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	settings := ticket.TransferSettings{
		Pipeline: req.Pipeline, Path: req.Path, Agent: req.Agent,
		Branch: req.Branch, BaseBranch: req.BaseBranch,
	}
	if err := validateTicketSettingsSyntax(r.Context(), &settings); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Branch, req.BaseBranch = settings.Branch, settings.BaseBranch
	var info TicketInfo
	var err error
	if source != "" {
		svc, ok := s.svc.(interface {
			EditSecondaryTicket(source, id string, req EditTicketRequest) (TicketInfo, error)
		})
		if !ok {
			writeJSONError(w, http.StatusNotImplemented, "guarded secondary edits are unavailable")
			return
		}
		info, err = svc.EditSecondaryTicket(source, id, req)
		if err != nil {
			writeSecondaryError(w, err)
			return
		}
	} else {
		svc, ok := s.svc.(interface {
			EditTicket(context.Context, string, EditTicketRequest) (TicketInfo, error)
		})
		if !ok {
			writeJSONError(w, http.StatusNotImplemented, "guarded edits are unavailable")
			return
		}
		info, err = svc.EditTicket(r.Context(), id, req)
		if err != nil {
			writeServiceError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, info)
}
