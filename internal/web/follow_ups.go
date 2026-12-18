package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// Follow-up modes, matching config.FollowUpLinked and config.FollowUpInPlace.
const (
	FollowUpLinked  = "linked"
	FollowUpInPlace = "in_place"
)

// FollowUpRequest continues work from a ticket or one of its deliveries.
// Linked creates an open draft that records the source. In place runs one
// agent in the source ticket's checkout. The template renders the prompt, so
// neither a title nor a body is accepted. PreviewToken is required to start.
type FollowUpRequest struct {
	Source       string                     `json:"source"`
	Delivery     *ticket.DeliveryRef        `json:"delivery,omitempty"`
	Mode         string                     `json:"mode"`
	Template     string                     `json:"template"`
	Agent        string                     `json:"agent,omitempty"`
	Inputs       map[string]json.RawMessage `json:"inputs,omitempty"`
	PreviewToken string                     `json:"preview_token,omitempty"`
}

// FollowUpPreview is what a follow-up would do. The embedded template
// preview describes the draft or the action prompt. Worktree, Branch and Head
// name the checkout an in-place action would use. Alternatives lists the
// modes still possible when this one is blocked.
type FollowUpPreview struct {
	TemplateTicketPreview
	Mode         string              `json:"mode"`
	Source       string              `json:"source"`
	Delivery     *ticket.DeliveryRef `json:"delivery,omitempty"`
	Worktree     string              `json:"worktree,omitempty"`
	Head         string              `json:"head,omitempty"`
	Alternatives []string            `json:"alternatives,omitempty"`
}

// FollowUpResult reports the ticket a follow-up created or reserved. Existing
// means a retry found the draft an earlier request created. LinkError is set
// when the draft exists but the reciprocal link is incomplete; linking the
// two tickets again repairs it.
type FollowUpResult struct {
	Mode      string `json:"mode"`
	ID        string `json:"id"`
	Status    string `json:"status"`
	Action    string `json:"action,omitempty"`
	Existing  bool   `json:"existing,omitempty"`
	LinkError string `json:"link_error,omitempty"`
}

// FollowUpService previews and starts follow-ups and controls in-place actions.
type FollowUpService interface {
	PreviewFollowUp(context.Context, FollowUpRequest) (FollowUpPreview, error)
	StartFollowUp(context.Context, FollowUpRequest) (FollowUpResult, error)
	StopTicketAction(ctx context.Context, id, action string) error
	ReleaseTicketAction(ctx context.Context, id, action string) error
	TicketActionLog(id, action string) (string, error)
}

func (s *Server) followUpService(w http.ResponseWriter) (FollowUpService, bool) {
	svc, ok := s.svc.(FollowUpService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "follow-ups require the daemon")
	}
	return svc, ok
}

func (s *Server) followUpRequest(w http.ResponseWriter, r *http.Request) (FollowUpService, FollowUpRequest, bool) {
	var req FollowUpRequest
	svc, ok := s.followUpService(w)
	if !ok {
		return nil, req, false
	}
	if err := DecodeFollowUpRequest(http.MaxBytesReader(w, r.Body, templateRequestLimit), &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return nil, req, false
	}
	return svc, req, true
}

func (s *Server) handleFollowUpPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, req, ok := s.followUpRequest(w, r)
	if !ok {
		return
	}
	preview, err := svc.PreviewFollowUp(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleFollowUpStart(w http.ResponseWriter, r *http.Request) {
	svc, req, ok := s.followUpRequest(w, r)
	if !ok {
		return
	}
	if req.PreviewToken == "" {
		writeJSONError(w, http.StatusBadRequest, "preview_token is required; preview the follow-up first")
		return
	}
	result, err := svc.StartFollowUp(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	status := http.StatusCreated
	if result.Existing || result.Mode == FollowUpInPlace {
		status = http.StatusOK
	}
	writeJSON(w, status, result)
}

func (s *Server) handleStopTicketAction(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.followUpService(w)
	if !ok {
		return
	}
	if err := svc.StopTicketAction(r.Context(), r.PathValue("id"), r.PathValue("action")); err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
}

func (s *Server) handleReleaseTicketAction(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.followUpService(w)
	if !ok {
		return
	}
	var body struct {
		ConfirmStopped bool `json:"confirm_stopped"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || !body.ConfirmStopped {
		writeJSONError(w, http.StatusBadRequest, "confirm_stopped must be true: check that the action's agent is no longer running first")
		return
	}
	if err := svc.ReleaseTicketAction(r.Context(), r.PathValue("id"), r.PathValue("action")); err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "released"})
}

func (s *Server) handleTicketActionLog(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.followUpService(w)
	if !ok {
		return
	}
	text, err := svc.TicketActionLog(r.PathValue("id"), r.PathValue("action"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, text)
}

// DecodeFollowUpRequest refuses unknown fields, repeated keys and the fields
// the template or the source ticket decides.
func DecodeFollowUpRequest(body io.Reader, req *FollowUpRequest) error {
	data, err := io.ReadAll(body)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fmt.Errorf("request body exceeds %d bytes", templateRequestLimit)
	}
	if err != nil || !utf8.Valid(data) {
		return errors.New("invalid JSON body")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil || probe == nil {
		return errors.New("expected a JSON object")
	}
	for _, field := range []string{"title", "body", "description", "path", "pipeline", "status", "parent", "branch", "base_branch"} {
		if _, ok := probe[field]; ok {
			return fmt.Errorf("%s cannot be set on a follow-up; the template and the source ticket decide it", field)
		}
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(req); err != nil {
		return fmt.Errorf("invalid follow-up request: %v", err)
	}
	switch {
	case strings.TrimSpace(req.Template) == "":
		return errors.New("template is required")
	case !ticket.IsSafeID(req.Source):
		return errors.New("source must be a ticket ID")
	case req.Mode != FollowUpLinked && req.Mode != FollowUpInPlace:
		return errors.New("mode must be linked or in_place")
	case containsNewline(req.Template) || containsNewline(req.Agent):
		return errors.New("fields must not contain newlines")
	}
	if d := req.Delivery; d != nil {
		switch {
		case d.Kind != ticket.DeliveryCommit && d.Kind != ticket.DeliveryPullRequest:
			return errors.New("delivery kind must be commit or pull_request")
		case strings.TrimSpace(d.Invocation) == "" || containsNewline(d.Invocation) || containsNewline(d.SHA) || containsNewline(d.URL):
			return errors.New("delivery needs the invocation that reported it")
		case d.Kind == ticket.DeliveryCommit && d.SHA == "", d.Kind == ticket.DeliveryPullRequest && d.URL == "":
			return errors.New("delivery needs the reported commit SHA or pull request URL")
		}
	}
	return nil
}
