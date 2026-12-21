package web

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/companion"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func (s *Server) handleListTickets(w http.ResponseWriter, r *http.Request) {
	tickets := s.svc.ListTickets(ListTicketsOptions{
		IncludeHidden: r.URL.Query().Get("all") == "true",
	})
	if tickets == nil {
		tickets = []TicketInfo{}
	}
	automationRunning := 0
	if svc, ok := s.svc.(interface{ AutomationRunningAgents() int }); ok {
		automationRunning = svc.AutomationRunningAgents()
	}
	writeJSON(w, http.StatusOK, struct {
		Tickets                 []TicketInfo `json:"tickets"`
		RunningAgents           int          `json:"running_agents"`
		AutomationRunningAgents int          `json:"automation_running_agents,omitempty"`
	}{tickets, s.svc.RunningAgents(), automationRunning})
}

type ticketOverviewService interface {
	GetTicketOverview(id string) (TicketInfo, error)
}

func (s *Server) handleGetTicket(w http.ResponseWriter, r *http.Request) {
	get := s.svc.GetTicket
	if svc, ok := s.svc.(ReviewCompletionService); ok {
		get = svc.GetTicketDetail
	}
	view := r.URL.Query().Get("view")
	switch view {
	case "", "compact":
	case "overview":
		if svc, ok := s.svc.(ticketOverviewService); ok {
			get = svc.GetTicketOverview
		}
	default:
		writeJSONError(w, http.StatusBadRequest, "view must be compact or overview")
		return
	}
	tkt, err := get(r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if view != "" && tkt.Description != nil && tkt.DescriptionTail != nil {
		// SplitDescription preserves every byte, including the separator before Notes.
		tkt.Body = ""
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleGetTicketCost(w http.ResponseWriter, r *http.Request) {
	cost, err := s.svc.GetTicketCost(r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cost)
}

func (s *Server) handleDeleteTicket(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Kontora-Confirm") != "delete-ticket-file" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing delete confirmation"})
		return
	}
	id := r.PathValue("id")
	if err := s.svc.DeleteTicket(id); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	s.handleAction(w, r, func(id string) error { return s.svc.PauseTicket(id) })
}

func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	s.handleAction(w, r, func(id string) error { return s.svc.RetryTicket(id) })
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	s.handleAction(w, r, func(id string) error { return s.svc.RunTicket(id) })
}

func (s *Server) handleSkip(w http.ResponseWriter, r *http.Request) {
	handleStageChange(w, r, func(id, expectedKind string) (TicketInfo, error) {
		return s.svc.ChangeTicketStage(id, nil, expectedKind)
	})
}

func (s *Server) handleSetStage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Stage string `json:"stage"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Stage == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stage is required"})
		return
	}

	handleStageChange(w, r, func(id, expectedKind string) (TicketInfo, error) {
		return s.svc.ChangeTicketStage(id, &body.Stage, expectedKind)
	})
}

func handleStageChange(w http.ResponseWriter, r *http.Request, change func(id, expectedKind string) (TicketInfo, error)) {
	expectedKind := r.URL.Query().Get(ExpectedStagePipelineKind)
	if expectedKind != "" && expectedKind != StagePipelineGraph && expectedKind != StagePipelineLegacy {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected_pipeline_kind must be graph or legacy"})
		return
	}
	tkt, err := change(r.PathValue("id"), expectedKind)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

// handleSchedule sets or clears a ticket's pickup time. The daemon normalizes
// the timestamp, so the response carries what was actually stored.
func (s *Server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var body ScheduleTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	switch {
	case body.Clear && body.ScheduledAt != "":
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "clear and scheduled_at contradict each other"})
		return
	case !body.Clear && body.ScheduledAt == "":
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scheduled_at is required (or clear: true)"})
		return
	}

	if err := s.svc.ScheduleTicket(id, body); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleAddNote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var body AddNoteRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}

	if err := s.svc.AddNote(id, body); err != nil {
		writeServiceError(w, err)
		return
	}
	s.writeTicket(w, id)
}

func (s *Server) handleEditNote(w http.ResponseWriter, r *http.Request) {
	id, noteID := r.PathValue("id"), r.PathValue("noteID")

	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}

	if err := s.svc.EditNote(id, noteID, body.Text); err != nil {
		writeServiceError(w, err)
		return
	}
	s.writeTicket(w, id)
}

func (s *Server) handleDeleteNote(w http.ResponseWriter, r *http.Request) {
	id, noteID := r.PathValue("id"), r.PathValue("noteID")
	if err := s.svc.DeleteNote(id, noteID); err != nil {
		writeServiceError(w, err)
		return
	}
	s.writeTicket(w, id)
}

func (s *Server) handleAddReaction(w http.ResponseWriter, r *http.Request) {
	id, noteID := r.PathValue("id"), r.PathValue("noteID")

	var body struct {
		Emoji string `json:"emoji"`
		Actor string `json:"actor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Emoji == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "emoji is required"})
		return
	}

	if err := s.svc.SetReaction(id, noteID, body.Emoji, body.Actor, true); err != nil {
		writeServiceError(w, err)
		return
	}
	s.writeTicket(w, id)
}

// handleDropReaction takes the emoji from the path, where it arrives
// percent-encoded and PathValue has already decoded it.
func (s *Server) handleDropReaction(w http.ResponseWriter, r *http.Request) {
	id, noteID, emoji := r.PathValue("id"), r.PathValue("noteID"), r.PathValue("emoji")
	if emoji == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "emoji is required"})
		return
	}
	if err := s.svc.SetReaction(id, noteID, emoji, r.URL.Query().Get("actor"), false); err != nil {
		writeServiceError(w, err)
		return
	}
	s.writeTicket(w, id)
}

// writeTicket answers a mutation with the whole ticket, which is what lets the
// page replace its copy wholesale.
func (s *Server) writeTicket(w http.ResponseWriter, id string) {
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleSetSummary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}

	if err := s.svc.SetSummary(id, body.Text); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	s.handleStatusChange(w, r, s.svc.MoveTicket)
}

func (s *Server) handleStatusChange(w http.ResponseWriter, r *http.Request, move func(id, status string) error) {
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Status == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status is required"})
		return
	}

	s.handleAction(w, r, func(id string) error { return move(id, body.Status) })
}

func (s *Server) handleListArchived(w http.ResponseWriter, _ *http.Request) {
	tickets := s.svc.ListArchivedTickets()
	if tickets == nil {
		tickets = []ArchivedTicketInfo{}
	}
	writeJSON(w, http.StatusOK, struct {
		Tickets []ArchivedTicketInfo `json:"tickets"`
	}{tickets})
}

func (s *Server) handleArchive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var body struct {
		Note string `json:"note"`
	}
	// The note is optional, so an empty request body archives without one. EOF
	// rather than a ContentLength check: a chunked request declares no length,
	// and its empty body is just as valid.
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	if err := s.svc.ArchiveTicket(id, body.Note); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	s.handleAction(w, r, func(id string) error { return s.svc.RestoreTicket(id) })
}

func (s *Server) handleAddDependency(w http.ResponseWriter, r *http.Request) {
	s.handleRelation(w, r, true, func(id string, related []string) error {
		return s.svc.AddDependency(id, related[0])
	})
}

func (s *Server) handleRemoveDependency(w http.ResponseWriter, r *http.Request) {
	s.handleRelation(w, r, true, func(id string, related []string) error {
		return s.svc.RemoveDependency(id, related[0])
	})
}

func (s *Server) handleLink(w http.ResponseWriter, r *http.Request) {
	s.handleRelation(w, r, false, s.svc.LinkTickets)
}

func (s *Server) handleUnlink(w http.ResponseWriter, r *http.Request) {
	s.handleRelation(w, r, false, s.svc.UnlinkTickets)
}

func (s *Server) handleSetParent(w http.ResponseWriter, r *http.Request) {
	var body ParentRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Parent == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "parent is required"})
		return
	}
	s.handleAction(w, r, func(id string) error { return s.svc.SetParent(id, body.Parent) })
}

func (s *Server) handleClearParent(w http.ResponseWriter, r *http.Request) {
	s.clearParent(w, r, true)
}

func (s *Server) handleClearParentIf(w http.ResponseWriter, r *http.Request) {
	s.clearParent(w, r, false)
}

func (s *Server) clearParent(w http.ResponseWriter, r *http.Request, allowUnconditional bool) {
	var body struct {
		ExpectedParent string `json:"expected_parent"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if !allowUnconditional {
		decoder.DisallowUnknownFields()
	}
	switch err := decoder.Decode(&body); {
	case errors.Is(err, io.EOF):
		if allowUnconditional {
			s.handleAction(w, r, s.svc.ClearParent)
			return
		}
	case err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF:
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ExpectedParent == "" {
		writeJSONError(w, http.StatusBadRequest, "expected_parent is required")
		return
	}
	if !allowUnconditional && !ticket.IsSafeID(body.ExpectedParent) {
		writeJSONError(w, http.StatusBadRequest, "expected_parent must be an exact epic ID")
		return
	}
	svc, ok := s.svc.(interface {
		ClearParentIf(id, expectedParent string) error
	})
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "conditional unparent unavailable")
		return
	}
	s.handleAction(w, r, func(id string) error { return svc.ClearParentIf(id, body.ExpectedParent) })
}

func (s *Server) handleSetChildOrder(w http.ResponseWriter, r *http.Request) {
	var body ChildOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if slices.Contains(body.Children, "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "child ids must not be empty"})
		return
	}
	s.handleAction(w, r, func(id string) error { return s.svc.SetChildOrder(id, body.Children) })
}

// handleRelation decodes a relation request and answers with the changed
// ticket. single is true for the dependency verbs, which relate exactly two
// tickets.
func (s *Server) handleRelation(w http.ResponseWriter, r *http.Request, single bool, mutate func(id string, related []string) error) {
	id := r.PathValue("id")

	var body RelationRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if len(body.Related) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "related is required"})
		return
	}
	if slices.Contains(body.Related, "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "related ids must not be empty"})
		return
	}
	if single && len(body.Related) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a dependency relates exactly one ticket"})
		return
	}

	if err := mutate(id, body.Related); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request, action func(string) error) {
	id := r.PathValue("id")
	if err := action(id); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func decodeCreationWithFields(w http.ResponseWriter, r *http.Request, dst any, fields *map[string]any, revision *string) error {
	body := http.MaxBytesReader(w, r.Body, templateRequestLimit)
	if err := jsonv2.UnmarshalRead(body, dst, jsonv2.RejectUnknownMembers(true), pluginwire.TicketFieldNumbers(rejectJSONNull)); err != nil {
		return errors.New("invalid ticket creation request")
	}
	if len(*fields) == 0 || *revision == "" {
		return errors.New("provide non-empty fields and schema_revision")
	}
	return nil
}

// Shadow field-aware parameters to reject even null values on legacy and
// peer routes, while leaving unrelated extension keys alone.
type legacyCreationParams struct {
	CreateTicketRequest
	Fields         json.RawMessage `json:"fields"`
	SchemaRevision json.RawMessage `json:"schema_revision"`
}

func (s *Server) handleCreateTicket(w http.ResponseWriter, r *http.Request) {
	var req CreateTicketRequest
	if strings.HasSuffix(r.Pattern, "/with-fields") {
		if err := decodeCreationWithFields(w, r, &req, &req.Fields, &req.SchemaRevision); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Template != "" {
			writeJSONError(w, http.StatusBadRequest, "preview template tickets with /api/templates/preview/with-fields first")
			return
		}
	} else {
		var legacy legacyCreationParams
		if err := json.NewDecoder(r.Body).Decode(&legacy); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if legacy.Fields != nil || legacy.SchemaRevision != nil {
			writeJSONError(w, http.StatusBadRequest, "ticket fields require direct creation with /with-fields")
			return
		}
		req = legacy.CreateTicketRequest
	}
	if err := ValidateCreateTicketRequest(r.Context(), &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var tkt TicketInfo
	var err error
	if svc, ok := s.svc.(interface {
		CreateTicketContext(context.Context, CreateTicketRequest) (TicketInfo, error)
	}); ok {
		tkt, err = svc.CreateTicketContext(r.Context(), req)
	} else {
		tkt, err = s.svc.CreateTicket(req)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tkt)
}

func (s *Server) handleInit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var req InitTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path is required"})
		return
	}
	if containsNewline(req.Pipeline) || containsNewline(req.Path) || containsNewline(req.Agent) || containsNewline(req.Status) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "fields must not contain newlines"})
		return
	}
	if req.Status != "" && req.Status != "todo" && req.Status != "open" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status must be 'todo' or 'open'"})
		return
	}
	req.Branch = strings.TrimSpace(req.Branch)
	if req.Branch != "" && !validBranchName(req.Branch) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid branch name"})
		return
	}

	if err := s.svc.InitTicket(id, req); err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleUpdateTicket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var req UpdateTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := req.ValidateDescription(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.Pipeline != nil && containsNewline(*req.Pipeline) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pipeline must not contain newlines"})
		return
	}
	if req.Path != nil && containsNewline(*req.Path) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path must not contain newlines"})
		return
	}
	if req.Agent != nil && containsNewline(*req.Agent) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent must not contain newlines"})
		return
	}
	if req.Branch != nil {
		trimmed := strings.TrimSpace(*req.Branch)
		req.Branch = &trimmed
		if trimmed != "" && !validBranchName(trimmed) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid branch name"})
			return
		}
	}
	// Format only. Whether the base exists depends on the repository at the
	// ticket's path, which can change after an update, so it is left to the
	// daemon: worktree.Create fails and pauses the ticket with the git error.
	if req.BaseBranch != nil {
		trimmed := strings.TrimSpace(*req.BaseBranch)
		req.BaseBranch = &trimmed
		if trimmed != "" && !validBranchName(trimmed) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base branch name"})
			return
		}
	}

	var err error
	if svc, ok := s.svc.(interface {
		UpdateTicketContext(context.Context, string, UpdateTicketRequest) error
	}); ok {
		err = svc.UpdateTicketContext(r.Context(), id, req)
	} else {
		err = s.svc.UpdateTicket(id, req)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	tkt, err := s.svc.GetTicket(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tkt)
}

func (s *Server) handleReplaceTicketBody(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !ticket.IsSafeID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid ticket ID")
		return
	}
	var req TicketBodyReplacementRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid guarded body request")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc, ok := s.svc.(TicketBodyReplacementService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "guarded body replacement is unavailable")
		return
	}
	result, err := svc.ReplaceTicketBody(r.Context(), id, req)
	if errors.Is(err, ticket.ErrBodyChanged) {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleUploadTickets(w http.ResponseWriter, r *http.Request) {
	// multipart/form-data is a CORS-simple content type, so unlike the JSON
	// routes this one is forgeable from another site without a preflight. The
	// header is not, which is the same reason the delete route asks for one.
	if r.Header.Get("X-Kontora-Confirm") != "upload-tickets" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing upload confirmation"})
		return
	}

	const maxRequestSize = 10 << 20 // 10 MB
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestSize)

	if err := r.ParseMultipartForm(maxRequestSize); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart form"})
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no files provided"})
		return
	}

	type uploadError struct {
		File  string `json:"file"`
		Error string `json:"error"`
	}

	var tickets []TicketInfo
	var errs []uploadError

	for _, fh := range files {
		if !strings.HasSuffix(strings.ToLower(fh.Filename), ".md") {
			errs = append(errs, uploadError{File: fh.Filename, Error: "file must have .md extension"})
			continue
		}

		f, err := fh.Open()
		if err != nil {
			errs = append(errs, uploadError{File: fh.Filename, Error: "failed to read file"})
			continue
		}
		content, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			errs = append(errs, uploadError{File: fh.Filename, Error: "failed to read file"})
			continue
		}

		info, err := s.svc.UploadTicket(content)
		if err != nil {
			errs = append(errs, uploadError{File: fh.Filename, Error: err.Error()})
			continue
		}
		tickets = append(tickets, info)
	}

	if tickets == nil {
		tickets = []TicketInfo{}
	}

	status := http.StatusCreated
	if len(tickets) == 0 {
		status = http.StatusBadRequest
	}

	writeJSON(w, status, struct {
		Tickets []TicketInfo  `json:"tickets"`
		Errors  []uploadError `json:"errors"`
	}{tickets, errs})
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid logs query"})
		return
	}
	q := LogQuery{ID: r.PathValue("id"), Stage: params.Get("stage")}
	runs, hasRun := params["run"]
	if values, present := params["stage_only"]; present {
		if len(values) != 1 || values[0] != "true" || hasRun {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Pass stage_only=true exactly once and omit run"})
			return
		}
		if len(params["stage"]) != 1 || !session.ValidLogStage(q.Stage) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stage_only requires exactly one valid stage parameter"})
			return
		}
		q.StageOnly = true
	} else if hasRun {
		raw := params.Get("run")
		run, err := strconv.Atoi(raw)
		if len(runs) != 1 || err != nil || strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Pass run exactly once as a non-negative integer"})
			return
		}
		if len(params["stage"]) != 1 || !session.ValidLogStage(q.Stage) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run requires exactly one valid stage parameter"})
			return
		}
		q.Run = new(run)
	} else if q.Stage != "" {
		q.Stage = filepath.Base(q.Stage)
	}
	content, err := s.svc.GetLogs(q)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if q.Run != nil {
		writeJSON(w, http.StatusOK, struct {
			Content string `json:"content"`
			Stage   string `json:"stage"`
			Run     int    `json:"run"`
		}{Content: content, Stage: q.Stage, Run: *q.Run})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

func (s *Server) handleGetActivity(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	stage := r.URL.Query().Get("stage")
	if stage != "" {
		stage = filepath.Base(stage)
	}
	run := 0
	if raw := r.URL.Query().Get("run"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run must be a non-negative integer"})
			return
		}
		run = n
	}
	after := 0
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "after must be a non-negative integer"})
			return
		}
		after = n
	}
	tail := 0
	if values, present := r.URL.Query()["log_tail_bytes"]; present {
		n, err := strconv.Atoi(values[0])
		if err != nil || n < 0 || n > MaxLogTailBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "log_tail_bytes must be an integer between 0 and 1048576"})
			return
		}
		tail = n
	}
	limit, before, err := activityWindow(r.URL.Query(), r.Header.Get("If-Match"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	activity, err := s.svc.GetActivity(ActivityQuery{
		Limit:        limit,
		Before:       before,
		LogTailBytes: tail,
		ID:           id,
		Stage:        stage,
		Run:          run,
		After:        after,
		IfNoneMatch:  r.Header.Get("If-None-Match"),
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if tag := r.Header.Get("If-Match"); tag != "" && tag != activity.ETag {
		writeJSONError(w, http.StatusPreconditionFailed, "Activity changed. Reload the transcript.")
		return
	}
	if activity.ETag != "" {
		w.Header().Set("ETag", activity.ETag)
	}
	if activity.NotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if activity.Tape != nil && activity.ETag != "" && r.URL.Query().Get("results") == "defer" {
		activity.deferToolResults()
	}
	writeJSON(w, http.StatusOK, activity)
}

func (a *ActivityInfo) deferToolResults() {
	// Keep small results inline. A second request costs more than a short answer.
	for i, event := range a.Tape.Events {
		if event.Kind != "tool" || len(event.Result) <= 256 || event.Result == event.Summary {
			continue
		}
		if len(a.DeferredResults) == 0 {
			tape := *a.Tape
			tape.Events = slices.Clone(tape.Events)
			a.Tape = &tape
		}
		a.DeferredResults = append(a.DeferredResults, a.Offset+i)
		a.Tape.Events[i].Result = ""
	}
}

func activityWindow(q url.Values, tag string) (limit, before int, err error) {
	if !q.Has("limit") && !q.Has("before") {
		return 0, 0, nil
	}
	limit, err = strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || q.Has("after") {
		return 0, 0, errors.New("limit must be a positive integer and cannot be combined with after")
	}
	if q.Has("before") {
		before, err = strconv.Atoi(q.Get("before"))
		if err != nil || before <= 0 || tag == "" {
			return 0, 0, errors.New("before must be a positive integer and requires If-Match")
		}
	}
	return limit, before, nil
}

// TrimEvents applies the requested window when the reader returned the full tape.
func (a *ActivityInfo) TrimEvents(q ActivityQuery) {
	if q.Limit <= 0 || a.Tape == nil || a.Offset != 0 {
		return
	}
	tape := *a.Tape
	end := len(tape.Events)
	if q.Before > 0 {
		end = min(end, q.Before)
	}
	start := max(0, end-q.Limit)
	// Keep the first command's step and read group identifiable across pages.
	if start > 0 && tape.Events[start].Kind == "tool" {
		a.StepStart = start
		for a.StepStart > 0 && tape.Events[a.StepStart-1].Kind == "tool" {
			a.StepStart--
		}
		if a.StepStart > 0 && tape.Events[a.StepStart-1].Kind == "text" {
			a.StepStart--
		}
		for i := start; i >= 0; i-- {
			e := tape.Events[i]
			if e.Kind != "tool" || !strings.EqualFold(e.Tool, "read") || e.ResultState != logfmt.ResultOK {
				break
			}
			a.PriorReads = start - i
		}
	}
	a.Offset = start
	tape.Events = tape.Events[start:end]
	a.Tape = &tape
}

// statsRanges maps a range chip to its window length in days. The client alone
// picks these values, so an unrecognised one is a bug and is rejected rather
// than defaulted. Project and pipeline are not matched against the config: the
// chips come from one the client fetched earlier, and a reload can retire a
// project between the fetch and the query. Their length is bounded though —
// each distinct pair keys a cached payload, and a name that long is not one.
var statsRanges = map[string]int{"1d": 1, "1w": 7, "30d": 35, "90d": 98, "all": 182}

const statsFilterMax = 128

func (s *Server) handleGetStats(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "90d"
	}
	days, ok := statsRanges[rng]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "range must be one of 1d, 1w, 30d, 90d, all"})
		return
	}
	project, pipeline := r.URL.Query().Get("project"), r.URL.Query().Get("pipeline")
	if len(project) > statsFilterMax || len(pipeline) > statsFilterMax {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "project and pipeline must be at most 128 characters"})
		return
	}
	field := r.URL.Query().Get("field")
	if field != "" && peerIdentity(r.Context()).Name != "" {
		writeJSONError(w, http.StatusForbidden, "ticket fields require a direct connection")
		return
	}
	info, err := s.svc.GetStats(StatsQuery{
		Field:    field,
		Days:     days,
		Project:  project,
		Pipeline: pipeline,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// The resolved base can differ from the ticket's base_branch. The browser
// needs the original fields to match an early comparison to the exact read.
type OpeningChanges struct {
	ChangesInfo
	ID         string `json:"id"`
	Path       string `json:"path"`
	BaseBranch string `json:"base_branch"`
}

type openingChangesService interface {
	GetOpeningChanges(id string) (OpeningChanges, error)
}

func (s *Server) handleGetChanges(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.URL.Query().Get("view") == "opening" {
		w.Header().Set("Cache-Control", "private, no-store")
		svc, ok := s.svc.(openingChangesService)
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		result, err := svc.GetOpeningChanges(id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if result.ID == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	changes, err := s.svc.GetChanges(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, changes)
}

func (s *Server) handleGetChain(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	chain, err := s.svc.GetChain(id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, chain)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	// Capture the position before the read so a concurrent reload is replayed.
	if s.broker != nil {
		w.Header().Set("X-Kontora-Event-Cursor", s.broker.cursor())
		w.Header().Set("Cache-Control", "private, no-store")
	}
	info := s.svc.GetConfig()
	if peerIdentity(r.Context()).Name != "" {
		info.TicketFields, info.TicketFieldRevision = nil, ""
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleGetRawConfig(w http.ResponseWriter, _ *http.Request) {
	content, err := s.svc.GetRawConfig()
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

func (s *Server) handlePutRawConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content         string  `json:"content"`
		ExpectedContent *string `json:"expected_content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	var err error
	if body.ExpectedContent != nil {
		if svc, ok := s.svc.(interface{ PutRawConfigIf(string, string) error }); ok {
			err = svc.PutRawConfigIf(body.Content, *body.ExpectedContent)
		} else {
			writeJSONError(w, http.StatusServiceUnavailable, "conditional config writes unavailable")
			return
		}
	} else {
		err = s.svc.PutRawConfig(body.Content)
	}
	writeConfigMutationResult(w, err)
}

func (s *Server) handlePutThemePreference(w http.ResponseWriter, r *http.Request) {
	var body map[string]*string
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := dec.Decode(&body); err != nil || len(body) != 1 || body["theme"] == nil || !errors.Is(dec.Decode(new(json.RawMessage)), io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "Send one JSON object up to 4096 bytes with only a string `theme` field.")
		return
	}
	theme := *body["theme"]
	if err := config.ValidateWebTheme(theme); err != nil {
		writeJSONError(w, http.StatusBadRequest, "`theme` must be `system`, `light`, or `dark`.")
		return
	}
	snapshot, err := s.svc.PutThemePreference(theme)
	if err == nil {
		w.Header().Set("X-Kontora-Theme", snapshot.Preference)
		w.Header().Set("X-Kontora-Config-Revision", strconv.FormatInt(snapshot.Revision, 10))
	}
	writeConfigMutationResult(w, err)
}

func writeConfigMutationResult(w http.ResponseWriter, err error) {
	if err != nil {
		if _, ok := errors.AsType[*ConfigSavedReloadError](err); ok {
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error": err.Error(),
				"code":  "config_saved_reload_failed",
			})
			return
		}
		writeAutomationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if query.Get("cursor") == "1" {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"cursor": s.broker.cursor()})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// EventSource reconnects to the original URL with a newer Last-Event-ID.
	after := r.Header.Get("Last-Event-ID")
	if after != "" || query.Has("after") || err != nil {
		if after == "" && err == nil && len(query["after"]) == 1 {
			after = query.Get("after")
		}
		s.broker.streamAfter(r.Context(), w, flusher, after, query.Get("startup") == "1")
		return
	}

	ch, unsub := s.broker.Subscribe()
	defer unsub()
	flusher.Flush()

	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, _ := json.Marshal(ssePayload(&ev))
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) handlePlannotatorReview(w http.ResponseWriter, r *http.Request) {
	writePlannotatorResult(w, s.svc.StartPlannotatorReview(r.PathValue("id")))
}

func (s *Server) handlePlannotatorAnnotate(w http.ResponseWriter, r *http.Request) {
	writePlannotatorResult(w, s.svc.StartPlannotatorAnnotate(r.PathValue("id")))
}

func writePlannotatorResult(w http.ResponseWriter, err error) {
	if err == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrTicketNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrInvalidState), errors.Is(err, ErrPlannotatorInFlight):
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONError sends an error in the {"error": ...} shape every client
// parses: the CLI's decodeError and the UI both read that field and otherwise
// show a bare status code.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func containsNewline(s string) bool {
	return strings.ContainsAny(s, "\n\r")
}

func writeServiceError(w http.ResponseWriter, err error) {
	if lookupErr, ok := errors.AsType[*PRLookupError](err); ok {
		writePRLookupError(w, lookupErr)
		return
	}
	if lookupErr, ok := errors.AsType[*BranchLookupError](err); ok {
		writeBranchLookupError(w, lookupErr)
		return
	}
	switch {
	case errors.Is(err, attachments.ErrTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrTicketNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrLogNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrNoteNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrNoteNested):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ticket.ErrNoteEmpty), errors.Is(err, ticket.ErrNoteAuthor),
		errors.Is(err, ticket.ErrNoteEmoji), errors.Is(err, ticket.ErrNoteUnaddressable):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalidSchedule), errors.Is(err, ErrInvalidWorkflowRelease):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalidState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalidNotify):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrUnknownAgent):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrUnknownPipeline):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrDeleteRejected):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalidConfig):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrConfigPathNotSet):
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantDisabled):
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantGateNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, companion.ErrStorageUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantActivityUnavailable):
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantAtCapacity):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantStale), errors.Is(err, ErrChatReadSnapshot):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAssistantGateDenied):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}
