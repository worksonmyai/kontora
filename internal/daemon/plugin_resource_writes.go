package daemon

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

type pluginWriteRequest struct {
	ID        string                     `json:"id"`
	Source    string                     `json:"source"`
	Revision  string                     `json:"revision"`
	RequestID string                     `json:"request_id"`
	Options   map[string]json.RawMessage `json:",embed"`
}

func (r pluginWriteRequest) decode(options any) error {
	for name, raw := range r.Options {
		if string(raw) == "null" {
			return fmt.Errorf("%s cannot be null", name)
		}
	}
	data, err := jsonv2.Marshal(r.Options)
	if err != nil {
		return err
	}
	return jsonv2.Unmarshal(data, options, jsonv2.RejectUnknownMembers(true))
}

type pluginTicketWriteKey struct{}

type pluginTicketWrite struct {
	revisions map[string]string
	self      string
}

// A link writes both tickets. Remember the other end's first read so Save
// also checks for edits to that ticket before it replaces the file.
func (w *pluginTicketWrite) check(d *Daemon, t *ticket.Ticket) error {
	if strings.EqualFold(w.self, t.ID) {
		return &pluginwire.ResourceError{Code: "denied", Message: "a plugin cannot control its own ticket"}
	}
	if t.HasOwnershipMetadata() || d.claimedElsewhere(t) {
		return fmt.Errorf("%w: another instance or orchestrator owns ticket %s", web.ErrInvalidState, t.ID)
	}
	revision := pluginTicketRevision(t)
	if expected, ok := w.revisions[t.ID]; revision == "" || ok && expected != revision {
		return fmt.Errorf("%w: ticket %s changed; inspect it again", web.ErrInvalidState, t.ID)
	}
	w.revisions[t.ID] = revision
	return nil
}

type pluginTicketChange struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Revision string `json:"revision,omitempty"`
	Status   string `json:"status,omitempty"`
}

func (h *pluginHost) writeResource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return nil, err
	}
	var req pluginWriteRequest
	if op == "tickets.create" {
		req.Source = "primary"
	}
	if err := jsonv2.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.RequestID) == "" {
		return nil, errors.New("request_id is required")
	}
	if req.Source == "" {
		return nil, errors.New("source is required")
	}
	if req.Source != "primary" {
		return nil, &pluginwire.ResourceError{Code: "denied", Message: "secondary sources are read-only"}
	}
	if op != "tickets.create" && (req.ID == "" || strings.TrimSpace(req.Revision) == "") {
		return nil, errors.New("id and revision are required")
	}
	if op == "automations.run" || op == "automations.stop" {
		return h.writePluginAutomation(ctx, op, req)
	}
	guard := &pluginTicketWrite{revisions: make(map[string]string)}
	if op != "tickets.note" {
		guard.self = pluginwire.ScopeFrom(ctx).Ticket
	}
	ctx = context.WithValue(ctx, pluginTicketWriteKey{}, guard)
	if op == "tickets.create" {
		return h.createPluginTicket(ctx, req)
	}
	if !ticket.IsSafeID(req.ID) {
		return nil, errors.New("invalid ticket id")
	}
	if strings.EqualFold(guard.self, req.ID) {
		return nil, &pluginwire.ResourceError{Code: "denied", Message: "a plugin cannot control its own ticket"}
	}
	guard.revisions[req.ID] = req.Revision
	if op == "workflows.release" {
		return h.releasePluginWorkflow(ctx, req)
	}
	if err := h.changePluginTicket(ctx, op, req); err != nil {
		return nil, err
	}
	return json.Marshal(pluginTicketChange{ID: req.ID, Source: req.Source, Revision: guard.revisions[req.ID]})
}

func (h *pluginHost) createPluginTicket(ctx context.Context, r pluginWriteRequest) (json.RawMessage, error) {
	var req web.CreateTicketRequest
	if err := r.decode(&req); err != nil {
		return nil, err
	}
	if r.ID != "" || r.Revision != "" {
		return nil, errors.New("creation does not accept id or revision")
	}
	if req.ScheduledAt != "" {
		return nil, errors.New("use tickets.schedule to schedule a draft")
	}
	if req.Status == "" {
		req.Status = string(ticket.StatusOpen)
	}
	if req.Parent != "" && !ticket.IsSafeID(req.Parent) {
		return nil, errors.New("invalid parent ticket id")
	}
	if err := web.ValidateCreateTicketRequest(ctx, &req); err != nil {
		return nil, err
	}
	info, err := h.d.createTicket(ctx, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pluginTicketChange{ID: info.ID, Source: r.Source, Status: info.Status, Revision: info.Revision})
}

func (h *pluginHost) changePluginTicket(ctx context.Context, op string, r pluginWriteRequest) error {
	d, id := h.d, r.ID
	switch op {
	case "tickets.note":
		var req struct {
			Text   string `json:"text"`
			Body   string `json:"body"`
			Parent string `json:"parent"`
		}
		if err := r.decode(&req); err != nil {
			return err
		}
		if _, present := r.Options["body"]; present {
			if _, present := r.Options["text"]; present {
				return errors.New("body and text cannot be combined")
			}
			req.Text = req.Body
		}
		if strings.TrimSpace(req.Text) == "" {
			return errors.New("a note body is required")
		}
		return d.addNote(ctx, id, web.AddNoteRequest{Text: req.Text, Parent: req.Parent, Author: "plugin:" + h.name})
	case "tickets.update":
		return d.updatePluginTicket(ctx, r)
	default:
		return d.controlPluginTicket(ctx, op, r)
	}
}

func (d *Daemon) updatePluginTicket(ctx context.Context, r pluginWriteRequest) error {
	var req web.UpdateTicketRequest
	if err := r.decode(&req); err != nil {
		return err
	}
	if len(r.Options) == 0 {
		return errors.New("specify at least one editable ticket field")
	}
	for _, field := range []*string{req.Pipeline, req.Agent, req.Path} {
		if field != nil && strings.ContainsAny(*field, "\r\n\x00") {
			return errors.New("pipeline, agent and path must not contain newlines or NUL")
		}
	}
	for _, field := range []struct {
		value *string
		name  string
	}{{req.Branch, "branch"}, {req.BaseBranch, "base branch"}} {
		if field.value != nil {
			branch, err := web.ValidateTicketBranch(ctx, *field.value, field.name)
			if err != nil {
				return err
			}
			*field.value = branch
		}
	}
	return d.updateTicket(ctx, r.ID, req)
}

func (d *Daemon) controlPluginTicket(ctx context.Context, op string, r pluginWriteRequest) error {
	id := r.ID
	switch op {
	case "tickets.depend", "tickets.undepend", "tickets.link", "tickets.unlink":
		var req web.RelationRequest
		if err := r.decode(&req); err != nil {
			return err
		}
		for _, other := range req.Related {
			if !ticket.IsSafeID(other) {
				return errors.New("invalid related ticket id")
			}
		}
		if op == "tickets.depend" || op == "tickets.undepend" {
			if len(req.Related) != 1 {
				return errors.New("related must contain one dependency id")
			}
			return d.changeDependency(ctx, id, req.Related[0], op == "tickets.depend")
		}
		return d.changeLinks(ctx, id, req.Related, op == "tickets.link")
	case "tickets.parent":
		var req web.ParentRequest
		if err := r.decode(&req); err != nil {
			return err
		}
		if _, present := r.Options["parent"]; !present {
			return errors.New("parent is required; use an empty string to clear it")
		}
		if req.Parent == "" {
			return d.clearParent(ctx, id)
		}
		if !ticket.IsSafeID(req.Parent) {
			return errors.New("invalid parent ticket id")
		}
		return d.setParent(ctx, id, req.Parent)
	case "tickets.schedule":
		var req web.ScheduleTicketRequest
		if err := r.decode(&req); err != nil {
			return err
		}
		if req.Clear == (req.ScheduledAt != "") {
			return errors.New("specify either scheduled_at or clear: true")
		}
		return d.scheduleTicket(ctx, id, req)
	}
	if err := r.decode(&struct{}{}); err != nil {
		return err
	}
	switch op {
	case "tickets.pause":
		return d.pauseTicketRequest(ctx, id)
	case "tickets.run":
		return d.runTicketRequest(ctx, id)
	case "tickets.retry":
		return d.retryTicket(ctx, id)
	case "tickets.complete_review":
		_, err := d.CompleteReview(ctx, id, web.ReviewCompleteRequest{ReviewRevision: r.Revision})
		return err
	default:
		return errors.New("unknown ticket operation")
	}
}

func (h *pluginHost) releasePluginWorkflow(ctx context.Context, r pluginWriteRequest) (json.RawMessage, error) {
	var opts struct {
		ExecutionID string `json:"execution_id"`
		WaitID      string `json:"wait_id"`
		Port        string `json:"port"`
		Reason      string `json:"reason"`
	}
	if err := r.decode(&opts); err != nil {
		return nil, err
	}
	info, err := h.d.pluginReadTicket(ctx, pluginReadTarget{ID: r.ID, Source: r.Source})
	if err != nil {
		return nil, err
	}
	if info.Revision != r.Revision || info.GraphExecution == nil {
		return nil, workflowReleaseConflict("inspect the current workflow wait before release")
	}
	actor := "plugin:" + h.name
	req := web.WorkflowReleaseRequest{ExecutionID: opts.ExecutionID, WaitID: opts.WaitID, Revision: info.GraphExecution.Revision,
		RequestID: actor + ":" + r.RequestID, Reason: opts.Reason, Port: opts.Port, Operator: actor}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return marshalHostResult(h.d.workflowRelease(ctx, r.ID, req))
}

func (h *pluginHost) writePluginAutomation(ctx context.Context, op string, r pluginWriteRequest) (json.RawMessage, error) {
	revision, err := strconv.ParseUint(r.Revision, 10, 64)
	if !automation.IsID(r.ID) || err != nil || revision == 0 || strconv.FormatUint(revision, 10) != r.Revision {
		return nil, errors.New("invalid automation id or revision")
	}
	var start struct {
		Input json.RawMessage `json:"input"`
	}
	var stop struct {
		N uint64 `json:"n"`
	}
	if op == "automations.run" {
		if err := r.decode(&start); err != nil {
			return nil, err
		}
	} else {
		if err := r.decode(&stop); err != nil {
			return nil, err
		}
		if stop.N == 0 {
			return nil, errors.New("positive run number n is required")
		}
	}
	d := h.d
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return nil, err
	}
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return nil, &pluginwire.ResourceError{Code: "unavailable", Message: "automation storage unavailable", RetryAfter: time.Second}
	}
	var run automation.Run
	if op == "automations.run" {
		var def automation.Definition
		def, err = d.automationStore.Get(r.ID)
		if err == nil && def.Revision != revision {
			err = automation.ErrConflict
		}
		if err == nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			run, err = d.runAutomationLocked(ctx, r.ID, "plugin", r.RequestID, start.Input)
		}
	} else {
		run, err = d.stopAutomationAtRevisionLocked(r.ID, stop.N, "stopped by plugin:"+h.name, revision)
		if err == nil {
			d.automationChanged()
		}
	}
	switch {
	case errors.Is(err, automation.ErrNotFound):
		return nil, &pluginwire.ResourceError{Code: "not_found", Message: "automation or run not found"}
	case errors.Is(err, automation.ErrConflict):
		return nil, &pluginwire.ResourceError{Code: "conflict", Message: err.Error()}
	case err != nil:
		return nil, err
	}
	return json.Marshal(pluginRunInfo(run))
}

func (d *Daemon) schedulePluginTicket(ctx context.Context, id string, cancelSchedule bool, at time.Time) error {
	err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		refuse := d.scheduleSetRefusalLocked
		if cancelSchedule {
			refuse = d.scheduleWriteRefusalLocked
		}
		if err := refuse(id, st.Ticket); err != nil {
			return err
		}
		if err := applyTicketSchedule(st.Ticket, cancelSchedule, at, botTriggerChain(ctx)); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		if !cancelSchedule {
			d.removeQueuedLocked(id)
		}
		delete(d.scheduleRetry, id)
		d.signalSchedule()
		d.broadcastTicketUpdate(id)
		return nil
	})
	return mapAppError(err)
}
