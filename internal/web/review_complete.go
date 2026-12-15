package web

import (
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func (s *Server) handleReviewComplete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !ticket.IsSafeID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket ID")
		return
	}
	var req ReviewCompleteRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil || jsonv2.Unmarshal(data, &req, jsonv2.RejectUnknownMembers(true)) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid review completion request")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc, ok := s.svc.(ReviewCompletionService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "review completion requires the daemon")
		return
	}
	info, err := svc.CompleteReview(r.Context(), id, req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}
