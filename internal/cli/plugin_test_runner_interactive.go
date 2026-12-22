package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (r *pluginTestRunner) command(ctx context.Context, step fixture.Step) error {
	id, desc, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Commands, func(d pluginwire.CommandDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	var input struct {
		Board      string                        `json:"board"`
		RequestID  string                        `json:"request_id"`
		TicketID   string                        `json:"ticket_id"`
		Revision   string                        `json:"revision"`
		Confirmed  bool                          `json:"confirmed"`
		Args       json.RawMessage               `json:"args"`
		Inspection *pluginwire.ControlInspection `json:"inspection"`
	}
	input.Board = "fixture"
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	if !web.ValidPluginRequestID(input.RequestID) {
		return errors.New("command requires a valid request_id")
	}
	if desc.Confirmation != "" && !input.Confirmed {
		return errors.New("command requires confirmation")
	}
	if desc.Scope == "ticket" {
		if !ticket.IsSafeID(input.TicketID) || input.Revision == "" {
			return errors.New("ticket command requires ticket_id and revision")
		}
	} else if input.TicketID != "" || input.Revision != "" {
		return errors.New("board command cannot target a ticket")
	}
	if len(input.Args) > 32<<10 {
		return errors.New("command arguments exceed 32 KiB")
	}
	args, err := pluginwire.ValidateFields(desc.Fields, input.Args)
	if err != nil {
		return fmt.Errorf("command args: %w", err)
	}
	callback := map[string]any{
		"args": args, "request_id": input.RequestID, "ticket_id": input.TicketID, "revision": input.Revision,
		"source": "primary", "board": input.Board,
	}
	if input.Inspection != nil {
		if !r.matchesControl(ctx, input.Inspection, id, input.TicketID, input.Revision, args) {
			return r.seq.CheckStep(ctx, step, nil, errors.New("command does not match the inspected view control"))
		}
		if r.inspected.review != nil {
			callback["review"] = r.inspected.review
		}
	}
	if desc.Job != "" {
		if !slices.Contains(r.plugin.Grants, "jobs.run") {
			return errors.New("job launch requires jobs.run")
		}
		if len(args) > pluginwire.MaxResultDataBytes {
			return errors.New("oversized job arguments")
		}
		// Simulate the receipt only. Each worker invocation needs its own
		// explicit job step and provider transcript; never start a queue.
		return r.seq.CheckStep(ctx, step, map[string]string{"job_id": "fixture-" + input.RequestID}, nil)
	}
	out, err := r.invoke(ctx, "command", id, callback)
	if err != nil {
		if refusal, ok := err.(*pluginwire.CommandRefusal); ok {
			err = refusal.Public(desc)
		}
		return r.seq.CheckStep(ctx, step, nil, err)
	}
	validated, err := pluginwire.ValidateFields(desc.Result, out)
	if err != nil || len(validated) > 32<<10 || pluginwire.ValidateDisplayJSON(validated) != nil {
		return r.seq.CheckStep(ctx, step, nil, errors.New("command returned an invalid result"))
	}
	var public map[string]json.RawMessage
	if err := json.Unmarshal(validated, &public); err != nil {
		return err
	}
	for _, field := range pluginwire.PublicFields(desc.Result) {
		if field.Sensitive {
			delete(public, field.Name)
		}
	}
	return r.seq.CheckStep(ctx, step, public, nil)
}

func (r *pluginTestRunner) job(ctx context.Context, step fixture.Step) error {
	id, job, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Jobs, func(d pluginwire.JobDescriptor) string { return d.Name })
	if err != nil {
		return err
	}
	var input pluginwire.JobInput
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	if len(input.Args) > pluginwire.MaxResultDataBytes {
		return errors.New("oversized job arguments")
	}
	input.Args, err = fixtureJobArgs(job.Name, r.plugin.Descriptor.Commands, input.Args)
	if err != nil {
		return err
	}
	result, err := r.registry.JobStep(ctx, id, r.plugin.Generation, input)
	return r.seq.CheckStep(ctx, step, result, err)
}

// A job fixture names the job, not the command. Don't let declaration order
// choose between launchers that would supply different defaults.
func fixtureJobArgs(job string, commands []pluginwire.CommandDescriptor, raw json.RawMessage) (json.RawMessage, error) {
	var args json.RawMessage
	var invalid error
	for _, c := range commands {
		if c.Job != job {
			continue
		}
		validated, err := pluginwire.ValidateFields(c.Fields, raw)
		if err != nil {
			invalid = fmt.Errorf("job args for launcher %q: %w", c.ID, err)
			continue
		}
		if len(validated) > pluginwire.MaxResultDataBytes {
			invalid = errors.New("oversized job arguments")
			continue
		}
		if args != nil && !slices.Equal(args, validated) {
			return nil, fmt.Errorf("job %q has conflicting launcher defaults; supply explicit arguments", job)
		}
		args = validated
	}
	if args != nil {
		return args, nil
	}
	if invalid == nil {
		invalid = fmt.Errorf("job %q has no launcher command", job)
	}
	return nil, invalid
}

func (r *pluginTestRunner) tool(ctx context.Context, step fixture.Step) error {
	id, tool, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Tools, func(d pluginwire.ToolDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	var input pluginwire.ToolInput
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	input.Snapshot, err = tool.Snapshot.ValidateData(input.Snapshot)
	if err != nil {
		return fmt.Errorf("fixture input.snapshot: %w", err)
	}
	input.Args, err = pluginwire.ValidateToolArgs(tool, input.Args)
	if err != nil {
		return fmt.Errorf("fixture input.args: %w", err)
	}
	result, err := r.registry.InvokeTool(ctx, id, r.plugin.Generation, input)
	return r.seq.CheckStep(ctx, step, result, err)
}

func (r *pluginTestRunner) telegram(ctx context.Context, step fixture.Step) error {
	id, _, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.TelegramHandlers, func(d pluginwire.TelegramHandlerDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	if step.Method == pluginwire.TelegramClick {
		var input pluginwire.TelegramClickInput
		if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
			return err
		}
		result, err := r.registry.ClickTelegramReview(ctx, id, r.plugin.Generation, input)
		return r.seq.CheckStep(ctx, step, result, err)
	}
	var input pluginwire.TelegramRenderInput
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	result, err := r.registry.RenderTelegramReview(ctx, id, r.plugin.Generation, input)
	return r.seq.CheckStep(ctx, step, result, err)
}

type fixtureViewInput struct {
	Tickets []pluginwire.ViewTicket `json:"tickets"`
	Page    *pluginwire.ViewPage    `json:"page,omitempty"`
}

type fixtureView struct {
	fixtureViewInput
	desc             pluginwire.ViewDescriptor
	snapshot         json.RawMessage
	allowed          map[string]bool
	detail, revision string
	review           *pluginwire.ReviewReport
	components       []pluginwire.Component
}

// Fixtures supply the selected rows, not a board. Check the host metadata
// against the declaration without inventing cursor signatures or revisions.
func checkFixturePage(desc *pluginwire.ViewQuery, page *pluginwire.ViewPage, rows int) error {
	if desc == nil {
		if page != nil {
			return errors.New("unpaged view cannot receive a page")
		}
		return nil
	}
	if page == nil || rows > desc.PageSize {
		return errors.New("paged view requires a page and at most page_size tickets")
	}
	q := &page.Query
	q.Text = strings.ToLower(strings.TrimSpace(q.Text))
	q.Project, q.Status = strings.TrimSpace(q.Project), strings.TrimSpace(q.Status)
	for name, value := range map[string]string{"text": q.Text, "project": q.Project, "status": q.Status} {
		if value != "" && (!slices.Contains(desc.Filters, name) || len(value) > 512 || strings.IndexFunc(value, unicode.IsControl) >= 0) {
			return fmt.Errorf("unsupported or invalid view filter: %s", name)
		}
	}
	if q.Sort == "" && len(desc.Sort) > 0 {
		q.Sort = desc.Sort[0]
	}
	if q.Sort != "" && !slices.Contains(desc.Sort, q.Sort) {
		return errors.New("unsupported view sort")
	}
	return nil
}

func (r *pluginTestRunner) view(ctx context.Context, step fixture.Step) error {
	r.inspected = nil
	id, desc, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Views, func(d pluginwire.ViewDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	input := fixtureViewInput{Tickets: []pluginwire.ViewTicket{}}
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	if err := checkFixturePage(desc.Query, input.Page, len(input.Tickets)); err != nil {
		return err
	}
	allowed, err := r.viewTickets(input.Tickets, desc)
	if err != nil {
		return err
	}
	snapshot, err := json.Marshal(input)
	if err != nil || len(snapshot) > 2<<20 {
		return errors.New("invalid or oversized view snapshot")
	}
	desc.ID, desc.Commands = id, slices.Clone(desc.Commands)
	for i, command := range desc.Commands {
		desc.Commands[i] = r.plugin.Name + "/" + command
	}
	view := &fixtureView{fixtureViewInput: input, desc: desc, snapshot: snapshot, allowed: allowed}
	switch desc.Kind {
	case "ticket_panel", "ticket_tab", "workflow_evidence":
		row := input.Tickets[0]
		view.detail, view.revision, view.review = row.ID, row.Revision, row.Review
	}
	model, err := r.renderView(ctx, view, nil)
	if err == nil {
		view.components = model.Components
		r.inspected = view
	}
	return r.seq.CheckStep(ctx, step, model, err)
}

func (v *fixtureView) bindsControls() bool {
	return v.Page != nil || slices.Contains(v.desc.Features, "view_controls") || slices.Contains(v.desc.Features, "rich_views")
}

func (r *pluginTestRunner) renderView(ctx context.Context, view *fixtureView, revisions map[string]string) (pluginwire.ViewResponse, error) {
	data, err := r.registry.Project(ctx, view.desc.ID, r.plugin.Generation, view.snapshot)
	if err != nil {
		return pluginwire.ViewResponse{}, err
	}
	model, err := pluginwire.DecodeView(data, view.desc, view.allowed)
	if err != nil {
		return pluginwire.ViewResponse{}, err
	}
	commands := slices.Clone(r.plugin.Descriptor.Commands)
	for i, command := range commands {
		commands[i].ID = r.plugin.Name + "/" + command.ID
		commands[i].Fields = pluginwire.PublicFields(command.Fields)
	}
	if err := pluginwire.ValidateViewControls(model, view.desc, commands); err != nil {
		return pluginwire.ViewResponse{}, err
	}
	if !view.bindsControls() {
		// Existing fixtures expect the original model without inherited ticket IDs.
		return pluginwire.ViewResponse{Components: model.Components}, nil
	}
	response := pluginwire.BindView(model, view.desc, commands, view.detail, revisions)
	response.Page = view.Page
	return response, nil
}

func (r *pluginTestRunner) matchesControl(ctx context.Context, inspection *pluginwire.ControlInspection, id, ticketID, revision string, args json.RawMessage) bool {
	view, control := r.inspected, inspection.Control
	if view == nil || !view.bindsControls() || inspection.View != view.desc.ID || control.Command != id ||
		pluginwire.ValidateControlArgs(control, args) != nil {
		return false
	}
	if (view.Page == nil) != (inspection.Page == nil) || view.Page != nil && *view.Page != *inspection.Page {
		return false
	}
	if view.review != nil {
		if inspection.ReportID != view.review.ID || ticketID != view.detail {
			return false
		}
	} else if inspection.ReportID != "" {
		return false
	}
	var targets []string
	if view.detail != "" {
		targets = []string{view.detail}
		if ticketID != "" && view.revision != "" && revision != view.revision {
			return false
		}
	}
	if !slices.Equal(targets, inspection.Tickets) || !inspection.Matches(view.components, view.desc.Kind, ticketID) {
		return false
	}
	// Board snapshots omit revisions. Bind the command's revision on the fresh
	// render and recheck queue membership independently of other controls.
	current, err := r.renderView(ctx, view, map[string]string{ticketID: revision})
	return err == nil && current.TargetRevisions[ticketID] == revision && inspection.Matches(current.Components, view.desc.Kind, ticketID)
}

func validateFixtureReview(t *pluginwire.ViewTicket, desc pluginwire.ViewDescriptor) error {
	report := t.Review
	if !slices.Contains(desc.Features, "review_report") {
		if report != nil {
			return errors.New("ticket review requires the review_report view feature")
		}
		return nil
	}
	if report == nil || report.ID == "" || report.Run < 0 || report.Stage == "" || report.Project == "" || t.Revision == "" {
		return errors.New("review_report requires a ticket revision and review with id, run, stage and project")
	}
	if ref := report.External; ref != nil && (ref.Repository == "" || ref.ReviewID == "") {
		return errors.New("review.external requires repository and review_id")
	}
	return nil
}

func (r *pluginTestRunner) viewTickets(rows []pluginwire.ViewTicket, desc pluginwire.ViewDescriptor) (map[string]bool, error) {
	kind := desc.Kind
	detail := kind == "ticket_panel" || kind == "ticket_tab" || kind == "workflow_evidence"
	if detail && len(rows) != 1 || kind == "card_badge" && (len(rows) == 0 || len(rows) > 100) {
		return nil, errors.New("wrong number of tickets for view kind")
	}
	grants := r.plugin.Grants
	if (len(rows) > 0 || kind == "queue" || kind == "board_filter") && !slices.Contains(grants, "tickets.read") {
		return nil, errors.New("view requires tickets.read")
	}
	allowed := make(map[string]bool, len(rows))
	for i := range rows {
		t := &rows[i]
		if !ticket.IsSafeID(t.ID) || allowed[t.ID] || t.Source != "" && t.Source != "primary" {
			return nil, errors.New("view requires distinct primary ticket IDs")
		}
		if !detail && t.Revision != "" || t.History != nil && (!detail || !slices.Contains(grants, "runs.read")) ||
			t.GraphExecution != nil && (!detail || !slices.Contains(grants, "workflows.read")) {
			return nil, errors.New("ticket evidence is outside the view scope or grants")
		}
		if err := validateFixtureReview(t, desc); err != nil {
			return nil, err
		}
		t.Source = "primary"
		allowed[t.ID] = true
	}
	return allowed, nil
}
