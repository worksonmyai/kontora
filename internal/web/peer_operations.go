package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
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

// The wait for the owner's reply to start. A lookup runs gh or git on the
// owner, which gives a branch lookup 30 seconds.
const (
	peerReadLimit   = 30 * time.Second
	peerLookupLimit = 45 * time.Second
	peerWriteLimit  = 90 * time.Second
	// The whole file must reach the owner before it replies.
	peerUploadLimit = 2 * time.Minute
	peerBodyLimit   = 2 * time.Minute
)

type peerOperation struct {
	returnsTicket bool
	limit         time.Duration
}

// Register the same explicit operations at both ends. In particular, a peer
// cannot use another server's forwarding routes or its folder handlers.
func (s *Server) registerPeerOperations(mux *http.ServeMux, receiving bool) {
	route := func(method, path string, handler http.HandlerFunc, op peerOperation) {
		if receiving {
			mux.HandleFunc(method+" "+peerPrefix+path, handler)
			return
		}
		if op.limit == 0 {
			op.limit = peerWriteLimit
			if method == http.MethodGet {
				op.limit = peerReadLimit
			}
		}
		mux.HandleFunc(method+" /api/servers/{source}/"+path, func(w http.ResponseWriter, r *http.Request) {
			s.forwardPeerOperation(w, r, op)
		})
	}
	data, returnsTicket := peerOperation{}, peerOperation{returnsTicket: true}
	route("GET", "config", s.handleConfig, data)
	route("GET", "pr-lookup", s.handlePRLookup, peerOperation{limit: peerLookupLimit})
	route("GET", "branch-lookup", s.handleBranchLookup, peerOperation{limit: peerLookupLimit})
	route("POST", "templates/preview", s.handleTemplatePreview, data)
	route("POST", "templates/create", s.handleTemplateCreate, returnsTicket)
	route("POST", "attachments", s.handleStageAttachment, peerOperation{limit: peerUploadLimit})
	route("POST", "tickets", s.handleCreateTicket, returnsTicket)
	route("GET", "tickets/{id}", s.handleGetTicket, returnsTicket)
	route("GET", "tickets/{id}/activity", s.handleGetActivity, data)
	route("GET", "tickets/{id}/logs", s.handleGetLogs, data)
	route("GET", "tickets/{id}/changes", s.handleGetChanges, data)
	route("GET", "tickets/{id}/review-outcome", s.handleBoardReviewOutcome, returnsTicket)
	route("POST", "tickets/{id}/review-complete", s.handleReviewComplete, returnsTicket)
	route("PUT", "tickets/{id}/edit", s.handleEditTicket, returnsTicket)
	route("PATCH", "tickets/{id}/notes/{noteID}", s.handleEditNote, returnsTicket)
	route("DELETE", "tickets/{id}/notes/{noteID}", s.handleDeleteNote, returnsTicket)
	route("POST", "tickets/{id}/notes/{noteID}/reactions", s.handleAddReaction, returnsTicket)
	route("DELETE", "tickets/{id}/notes/{noteID}/reactions/{emoji}", s.handleDropReaction, returnsTicket)
	route("GET", "tickets/{id}/files/{attachment}", s.handleTicketAttachment, data)
	route("GET", "tickets/{id}/runs/{invocation}/files/{capture}", s.handleTicketCapture, data)
	route("GET", "tickets/{id}/cost", s.handleGetTicketCost, data)
	route("GET", "tickets/{id}/workflow-restart-preview", s.handleWorkflowRestartPreview, data)
	route("POST", "tickets/{id}/workflow-release", s.handleWorkflowRelease, data)
	route("DELETE", "tickets/{id}", s.handleDeleteTicket, data)
	for action, handler := range map[string]http.HandlerFunc{
		"init": s.handleInit, "run": s.handleRun, "pause": s.handlePause, "retry": s.handleRetry, "move": s.handlePeerMove,
		"schedule": s.handleSchedule, "skip": s.handlePeerSkip, "set-stage": s.handleSetStage, "note": s.handleAddNote, "summary": s.handleSetSummary,
		"workflow-restart": s.handlePeerWorkflowRestart, "workflow-restart-from": s.handlePeerWorkflowRestartFrom,
		"archive": s.handleArchive, "restore": s.handleRestore,
	} {
		route("POST", "tickets/{id}/"+action, handler, returnsTicket)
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

// The owner checks a restart from Human review as it checks move and skip.
type peerWorkflowService interface {
	RestartPeerWorkflow(ctx context.Context, id string) error
	RestartPeerWorkflowFrom(ctx context.Context, id string, req WorkflowRestartFromRequest) (TicketInfo, error)
}

func (s *Server) handlePeerWorkflowRestart(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(peerWorkflowService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "workflow restart requires the daemon")
		return
	}
	s.handleAction(w, r, func(id string) error { return svc.RestartPeerWorkflow(r.Context(), id) })
}

func (s *Server) handlePeerWorkflowRestartFrom(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(peerWorkflowService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "workflow restart from a node requires the daemon")
		return
	}
	restartFrom(w, r, func(id string, req WorkflowRestartFromRequest) (TicketInfo, error) {
		return svc.RestartPeerWorkflowFrom(r.Context(), id, req)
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

func (s *Server) forwardPeerOperation(w http.ResponseWriter, r *http.Request, op peerOperation) {
	source, id := r.PathValue("source"), r.PathValue("id")
	w.Header().Set(peerNotSentHeader, "1")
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
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	limit := time.AfterFunc(op.limit, func() { cancel(errPeerDeadline) })
	defer limit.Stop()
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
	for _, key := range []string{"Content-Type", "If-Match", "If-None-Match", "X-Kontora-Confirm"} {
		if value := r.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	// Once forwarding starts, a lost reply can hide a successful write.
	w.Header().Del(peerNotSentHeader)
	resp, err := p.doWith(&p.operationClient, req)
	if err != nil {
		if peerRefused(err) {
			w.Header().Set(peerNotSentHeader, "1")
		}
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	limit.Reset(peerBodyLimit)
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	// Handlers reply in JSON. Only the router of an owner without the route does not.
	if (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) && mediaType != "application/json" {
		w.Header().Set(peerNotSentHeader, "1")
		writeJSONError(w, http.StatusNotImplemented, p.name+" does not support this yet. Upgrade Kontora on "+p.name+".")
		return
	}
	if op.returnsTicket && resp.StatusCode >= 200 && resp.StatusCode < 300 {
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
	setPeerReplyHeaders(w, r, resp, mediaType)
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func setPeerReplyHeaders(w http.ResponseWriter, r *http.Request, resp *http.Response, mediaType string) {
	// Never serve an upstream error page as active content on the board origin.
	w.Header().Set("Content-Type", "application/json")
	if resp.StatusCode == http.StatusOK && r.PathValue("attachment")+r.PathValue("capture") != "" {
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.PathValue("capture") != "" {
			w.Header().Set("Content-Security-Policy", captureCSP)
			if previewTypes[mediaType] {
				w.Header().Set("Content-Type", mediaType)
			}
		}
	}
	for _, key := range []string{"Content-Disposition", "ETag", "X-Kontora-SHA256"} {
		if value := resp.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
}
