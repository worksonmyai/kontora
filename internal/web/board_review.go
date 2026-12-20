package web

import (
	"context"
	"net/http"
)

// BoardReviewOutcome contains only the fields the queue displays or needs to mark a ticket done.
type BoardReviewOutcome struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	CanControl     bool   `json:"can_control"`
	FinalSummary   string `json:"final_summary,omitempty"`
	ReviewRevision string `json:"review_revision,omitempty"`
}

type boardReviewService interface {
	GetBoardReviewOutcome(context.Context, string) (BoardReviewOutcome, error)
}

func (s *Server) writeBoardReviews(w http.ResponseWriter, r *http.Request, ids BoardReviewIDs) {
	w.Header().Set("Cache-Control", "no-store")
	result := struct {
		BoardReviewIDs
		FirstOutcome *BoardReviewOutcome `json:"first_outcome,omitempty"`
	}{BoardReviewIDs: ids}
	if svc, ok := s.svc.(boardReviewService); ok && !ids.Paged && len(ids.IDs) != 0 {
		// A ticket can disappear after the query. Keep the queue and let the client
		// request the outcome separately so it can skip a missing ticket.
		if first, err := svc.GetBoardReviewOutcome(r.Context(), ids.IDs[0]); err == nil {
			result.FirstOutcome = &first
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleBoardReviewOutcome(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(boardReviewService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Board review outcomes are unavailable")
		return
	}
	outcome, err := svc.GetBoardReviewOutcome(r.Context(), r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}
