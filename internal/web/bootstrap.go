package web

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
)

type bootstrapService interface {
	boardQueryService
	ConfigRevision() int64
}

type bootstrapRequest struct {
	ConfigRevision *int64            `json:"config_revision"`
	Board          BoardQueryRequest `json:"board"`
}

func (req *bootstrapRequest) validate() error {
	if req.ConfigRevision == nil || *req.ConfigRevision < 0 {
		return errors.New("config_revision must be a non-negative integer")
	}
	if req.Board.Retry {
		return errors.New("bootstrap cannot retry a source")
	}
	for _, window := range req.Board.Windows {
		if window.Continue != "" {
			return errors.New("bootstrap cannot continue a board window")
		}
	}
	return req.Board.Validate()
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	svc, ok := s.svc.(bootstrapService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Board bootstrap is unavailable")
		return
	}
	var req bootstrapRequest
	body := http.MaxBytesReader(w, r.Body, boardRequestMax)
	if err := jsonv2.UnmarshalRead(body, &req, jsonv2.RejectUnknownMembers(true), rejectJSONNull); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid bootstrap JSON")
		return
	}
	if err := req.validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// A reload can change the columns the browser used to build the query.
	const changed = "Configuration changed; reload the configuration and retry"
	revision := *req.ConfigRevision
	if svc.ConfigRevision() != revision {
		writeJSONError(w, http.StatusConflict, changed)
		return
	}
	board := svc.QueryBoard(r.Context(), req.Board)
	if svc.ConfigRevision() != revision {
		writeJSONError(w, http.StatusConflict, changed)
		return
	}
	if board.Stale {
		writeJSONError(w, http.StatusConflict, "Board results changed; restart from the first page")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ConfigRevision int64              `json:"config_revision"`
		Board          BoardQueryResponse `json:"board"`
	}{revision, board})
}
