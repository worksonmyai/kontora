package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/worksonmyai/kontora/internal/ticket"
)

const bulkArchiveRequestMax = 1 << 20

// ArchiveTicketRef names one ticket to archive. If Revision is set, the daemon
// refuses the request when the ticket file no longer matches it.
type ArchiveTicketRef struct {
	ID       string `json:"id"`
	Revision string `json:"revision,omitempty"`
}

type ArchiveTicketsRequest struct {
	Tickets []ArchiveTicketRef `json:"tickets"`
}

func (r ArchiveTicketsRequest) Validate() error {
	if len(r.Tickets) == 0 {
		return errors.New("tickets is required")
	}
	seen := make(map[string]bool, len(r.Tickets))
	for _, ref := range r.Tickets {
		if !ticket.IsSafeID(ref.ID) {
			return fmt.Errorf("invalid ticket ID %q", ref.ID)
		}
		if seen[ref.ID] {
			return fmt.Errorf("duplicate ticket ID %q", ref.ID)
		}
		seen[ref.ID] = true
	}
	return nil
}

type ArchiveTicketsResponse struct {
	Archived []string `json:"archived"`
}

type BulkArchiveService interface {
	ArchiveTickets(ctx context.Context, req ArchiveTicketsRequest) (ArchiveTicketsResponse, error)
}

func (s *Server) handleArchiveTickets(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(BulkArchiveService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Bulk archive is unavailable")
		return
	}
	var req ArchiveTicketsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, bulkArchiveRequestMax))
	dec.DisallowUnknownFields()
	err := dec.Decode(&req)
	if err == nil && dec.Decode(new(any)) != io.EOF {
		err = errors.New("unexpected data after the JSON body")
	}
	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request exceeds %d bytes", tooLarge.Limit))
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := svc.ArchiveTickets(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
