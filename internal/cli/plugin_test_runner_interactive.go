package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
		Board     string          `json:"board"`
		RequestID string          `json:"request_id"`
		TicketID  string          `json:"ticket_id"`
		Revision  string          `json:"revision"`
		Confirmed bool            `json:"confirmed"`
		Args      json.RawMessage `json:"args"`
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
	out, err := r.invoke(ctx, "command", id, map[string]any{
		"args": args, "request_id": input.RequestID, "ticket_id": input.TicketID, "revision": input.Revision,
		"source": "primary", "board": input.Board,
	})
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

// The fixture supplies the snapshot, not a list of IDs to resolve on a board.
type fixtureViewTicket struct {
	ID             string                  `json:"id"`
	Source         string                  `json:"source"`
	Title          string                  `json:"title"`
	Status         string                  `json:"status"`
	Stage          string                  `json:"stage"`
	Pipeline       string                  `json:"pipeline"`
	Branch         string                  `json:"branch,omitempty"`
	Revision       string                  `json:"revision,omitempty"`
	History        []web.HistoryInfo       `json:"history,omitempty"`
	GraphExecution *web.GraphExecutionInfo `json:"graph_execution,omitempty"`
}

func (r *pluginTestRunner) view(ctx context.Context, step fixture.Step) error {
	id, desc, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Views, func(d pluginwire.ViewDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	var input struct {
		Tickets []fixtureViewTicket `json:"tickets"`
	}
	input.Tickets = []fixtureViewTicket{}
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	allowed, err := r.viewTickets(input.Tickets, desc.Kind)
	if err != nil {
		return err
	}
	snapshot, err := json.Marshal(input)
	if err != nil || len(snapshot) > 2<<20 {
		return errors.New("invalid or oversized view snapshot")
	}
	data, err := r.registry.Project(ctx, id, r.plugin.Generation, snapshot)
	if err != nil {
		return r.seq.CheckStep(ctx, step, nil, err)
	}
	desc.ID, desc.Commands = id, slices.Clone(desc.Commands)
	for i, command := range desc.Commands {
		desc.Commands[i] = r.plugin.Name + "/" + command
	}
	model, err := pluginwire.DecodeView(data, desc, allowed)
	return r.seq.CheckStep(ctx, step, model, err)
}

func (r *pluginTestRunner) viewTickets(rows []fixtureViewTicket, kind string) (map[string]bool, error) {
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
		t.Source = "primary"
		allowed[t.ID] = true
	}
	return allowed, nil
}
