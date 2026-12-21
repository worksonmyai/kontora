package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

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

func (h *pluginHost) writeResource(ctx context.Context, op string, input json.RawMessage, scope string) (json.RawMessage, error) {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return nil, err
	}
	req, err := pluginwire.DecodeResourceWrite(op, input)
	if err != nil {
		return nil, err
	}
	// Workflow releases and automation starts keep their own receipts. The scoped ID
	// exceeds the 128-byte limit for local writes and fits the 200-byte automation limit.
	if scope != "" {
		req.RequestID = scope + fmt.Sprintf("%x", sha256.Sum256([]byte(req.RequestID)))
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
	return json.Marshal(pluginwire.TicketChange{ID: req.ID, Source: req.Source, Revision: guard.revisions[req.ID]})
}

func (h *pluginHost) createPluginTicket(ctx context.Context, r pluginwire.ResourceWrite) (json.RawMessage, error) {
	var req web.CreateTicketRequest
	if err := r.DecodeOptions(&req); err != nil {
		return nil, err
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
	return json.Marshal(pluginwire.TicketChange{ID: info.ID, Source: r.Source, Status: info.Status, Revision: info.Revision})
}

func (h *pluginHost) changePluginTicket(ctx context.Context, op string, r pluginwire.ResourceWrite) error {
	d, id := h.d, r.ID
	switch op {
	case "tickets.note":
		return d.addNote(ctx, id, web.AddNoteRequest{Text: r.Note.Text, Parent: r.Note.Parent, Author: "plugin:" + h.name})
	case "tickets.update":
		return d.updatePluginTicket(ctx, r)
	case "tickets.patch_fields":
		var patch web.TicketFieldPatch
		if err := r.DecodeOptions(&patch); err != nil {
			return err
		}
		// Return only the usual TicketChange, never the operator's field state.
		_, err := d.PatchTicketFields(ctx, id, patch)
		return err
	default:
		return d.controlPluginTicket(ctx, op, r)
	}
}

// authorizeTicketFieldReads checks every projected, filtered and sorted key.
// Call outside d.mu with the Resource context, before inspecting any fields
// and again before returning the snapshot if a reload could have intervened.
func (h *pluginHost) authorizeTicketFieldReads(ctx context.Context, keys []string) error {
	return h.authorizeTicketFields(ctx, "read", keys)
}

func (h *pluginHost) authorizeTicketFields(ctx context.Context, access string, keys []string) error {
	d := h.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.checkActiveFieldCaller(ctx); err != nil {
		return err
	}
	denied := &pluginwire.ResourceError{Code: "denied", Message: "ticket field permission denied"}
	if ctx.Value(resourceInstanceKey{}) != h.name {
		return denied
	}
	// Interactive grants are the intersection of requested permissions and
	// operator grants. Never combine one generation's requests with another's grants.
	for _, p := range d.pluginRuntime.Load().Interactive() {
		if p.Name != h.name || !slices.Contains(p.Grants, "tickets."+access) {
			continue
		}
		for _, key := range keys {
			if access == "write" && !strings.HasPrefix(key, h.name+"/") || !slices.Contains(p.Grants, "tickets.fields."+access+":"+key) {
				return denied
			}
		}
		return nil
	}
	return denied
}

func (d *Daemon) updatePluginTicket(ctx context.Context, r pluginwire.ResourceWrite) error {
	var req web.UpdateTicketRequest
	if err := r.DecodeOptions(&req); err != nil {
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

func (d *Daemon) controlPluginTicket(ctx context.Context, op string, r pluginwire.ResourceWrite) error {
	id := r.ID
	switch op {
	case "tickets.depend", "tickets.undepend", "tickets.link", "tickets.unlink":
		var req web.RelationRequest
		if err := r.DecodeOptions(&req); err != nil {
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
		if err := r.DecodeOptions(&req); err != nil {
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
		if err := r.DecodeOptions(&req); err != nil {
			return err
		}
		if req.Clear == (req.ScheduledAt != "") {
			return errors.New("specify either scheduled_at or clear: true")
		}
		return d.scheduleTicket(ctx, id, req)
	}
	if err := r.DecodeOptions(&struct{}{}); err != nil {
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

func (h *pluginHost) releasePluginWorkflow(ctx context.Context, r pluginwire.ResourceWrite) (json.RawMessage, error) {
	var opts struct {
		ExecutionID string `json:"execution_id"`
		WaitID      string `json:"wait_id"`
		Port        string `json:"port"`
		Reason      string `json:"reason"`
	}
	if err := r.DecodeOptions(&opts); err != nil {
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
	receipt, err := h.d.workflowRelease(ctx, r.ID, req)
	return marshalHostResult((*pluginwire.WorkflowReceipt)(receipt), err)
}

func (h *pluginHost) writePluginAutomation(ctx context.Context, op string, r pluginwire.ResourceWrite) (json.RawMessage, error) {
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
		if err := r.DecodeOptions(&start); err != nil {
			return nil, err
		}
	} else {
		if err := r.DecodeOptions(&stop); err != nil {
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
