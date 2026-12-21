package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func isServerAttachment(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/servers/")
	source, operation, _ := strings.Cut(rest, "/")
	return ok && strings.HasPrefix(source, "server-") && operation == "attachments"
}

// Register the same explicit operations at both ends. In particular, a peer
// cannot use another server's forwarding routes or its folder handlers.
func (s *Server) registerPeerOperations(mux *http.ServeMux, receiving bool) {
	route := func(method, path string, handler http.HandlerFunc, returnsTicket bool) {
		if receiving {
			mux.HandleFunc(method+" "+peerPrefix+path, handler)
			return
		}
		mux.HandleFunc(method+" /api/servers/{source}/"+path, func(w http.ResponseWriter, r *http.Request) {
			s.forwardPeerOperation(w, r, returnsTicket)
		})
	}
	route("GET", "config", s.handleConfig, false)
	route("GET", "pr-lookup", s.handlePRLookup, false)
	route("GET", "branch-lookup", s.handleBranchLookup, false)
	route("POST", "templates/preview", s.handleTemplatePreview, false)
	route("POST", "templates/create", s.handleTemplateCreate, true)
	route("POST", "attachments", s.handleStageAttachment, false)
	route("POST", "tickets", s.handleCreateTicket, true)
	route("GET", "tickets/{id}", s.handleGetTicket, true)
	route("GET", "tickets/{id}/activity", s.handleGetActivity, false)
	route("GET", "tickets/{id}/logs", s.handleGetLogs, false)
	route("GET", "tickets/{id}/changes", s.handleGetChanges, false)
	route("GET", "tickets/{id}/review-outcome", s.handleBoardReviewOutcome, true)
	route("POST", "tickets/{id}/review-complete", s.handleReviewComplete, true)
	route("PUT", "tickets/{id}/edit", s.handleEditTicket, true)
	route("PATCH", "tickets/{id}/notes/{noteID}", s.handleEditNote, true)
	route("DELETE", "tickets/{id}/notes/{noteID}", s.handleDeleteNote, true)
	route("POST", "tickets/{id}/notes/{noteID}/reactions", s.handleAddReaction, true)
	route("DELETE", "tickets/{id}/notes/{noteID}/reactions/{emoji}", s.handleDropReaction, true)
	route("GET", "tickets/{id}/files/{attachment}", s.handleTicketAttachment, false)
	for action, handler := range map[string]http.HandlerFunc{
		"init": s.handleInit, "run": s.handleRun, "pause": s.handlePause, "retry": s.handleRetry, "move": s.handlePeerMove,
		"schedule": s.handleSchedule, "skip": s.handlePeerSkip, "set-stage": s.handleSetStage, "note": s.handleAddNote, "summary": s.handleSetSummary,
	} {
		route("POST", "tickets/{id}/"+action, handler, true)
	}
	if receiving {
		mux.HandleFunc("GET "+peerPrefix+"tickets/{id}/terminal", s.handleTerminalWS)
	} else {
		mux.HandleFunc("GET /api/servers/{source}/tickets/{id}/terminal", s.relayPeerTerminal)
		mux.HandleFunc("GET /api/servers/", http.NotFound)
	}
}

type peerTransitionService interface {
	MovePeerTicket(ctx context.Context, id, status string) error
	SkipPeerStage(ctx context.Context, id, expectedKind string) (TicketInfo, error)
}

func (s *Server) handlePeerMove(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(peerTransitionService)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.handleStatusChange(w, r, func(id, status string) error {
		return svc.MovePeerTicket(r.Context(), id, status)
	})
}

func (s *Server) handlePeerSkip(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(peerTransitionService)
	if !ok {
		http.NotFound(w, r)
		return
	}
	handleStageChange(w, r, func(id, expectedKind string) (TicketInfo, error) {
		return svc.SkipPeerStage(r.Context(), id, expectedKind)
	})
}

func (s *Server) livePeer(w http.ResponseWriter, source string) *PeerClient {
	p := s.peers[source]
	if p == nil {
		writeJSONError(w, http.StatusNotFound, "unknown server")
		return nil
	}
	if svc, ok := s.svc.(remoteService); ok && !slices.ContainsFunc(svc.RemoteSources(), func(info TicketSourceInfo) bool { return info.ID == source && info.Available }) {
		writeJSONError(w, http.StatusServiceUnavailable, "server offline")
		return nil
	}
	return p
}

func (s *Server) forwardPeerOperation(w http.ResponseWriter, r *http.Request, returnsTicket bool) {
	source, id := r.PathValue("source"), r.PathValue("id")
	w.Header().Set("X-Kontora-Not-Sent", "1")
	p := s.livePeer(w, source)
	if p == nil {
		return
	}
	suffix, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/servers/"+source+"/")
	if !ok || id != "" && !ticket.IsSafeID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid server request")
		return
	}
	// Older owners ignore unknown creation parameters. Refuse field data
	// before forwarding, even on the legacy routes shared with peers.
	switch r.Pattern {
	case "POST /api/servers/{source}/tickets", "POST /api/servers/{source}/templates/preview", "POST /api/servers/{source}/templates/create":
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, templateRequestLimit))
		var probe legacyCreationParams
		if err != nil || json.Unmarshal(data, &probe) != nil || probe.Fields != nil || probe.SchemaRevision != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid peer creation request; ticket fields require a direct connection")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, p.base+suffix, r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid server request")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid server query")
		return
	}
	query.Del("token")
	req.URL.RawQuery = query.Encode()
	req.ContentLength = r.ContentLength
	// A non-nil body with zero length makes Transport send a chunked write.
	if r.ContentLength == 0 {
		req.Body = http.NoBody
	}
	for _, key := range []string{"Content-Type", "If-Match", "If-None-Match"} {
		if value := r.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	// Once forwarding starts, a lost reply can hide a successful write.
	w.Header().Del("X-Kontora-Not-Sent")
	resp, err := p.do(req)
	if err != nil {
		if errors.Is(err, errPeerRefused) {
			w.Header().Set("X-Kontora-Not-Sent", "1")
		}
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Cache-Control", "no-store")
	if returnsTicket && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var t TicketInfo
		decoder := json.NewDecoder(resp.Body)
		if decoder.Decode(&t) != nil || decoder.Decode(new(any)) != io.EOF || !ticket.IsSafeID(t.ID) || id != "" && id != t.ID || t.Source != "" {
			writeJSONError(w, http.StatusBadGateway, "unexpected server ticket")
			return
		}
		t.Source = source
		t.CanClaim, t.CanAnnotate = false, false
		t.BotActions = nil
		writeJSON(w, resp.StatusCode, t)
		return
	}
	// Never serve an upstream error page as active content on the board origin.
	w.Header().Set("Content-Type", "application/json")
	if r.PathValue("attachment") != "" && resp.StatusCode == http.StatusOK {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	for _, key := range []string{"Content-Disposition", "ETag", "X-Kontora-SHA256"} {
		if value := resp.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}
