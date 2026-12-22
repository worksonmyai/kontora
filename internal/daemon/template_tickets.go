package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.TemplateTicketService = (*Daemon)(nil)

// PreviewTemplateTicket resolves the ticket a template would create. It does
// not generate an ID, write a ticket, upload a file, create a checkout or
// enqueue.
func (d *Daemon) PreviewTemplateTicket(ctx context.Context, req web.TemplateTicketRequest) (web.TemplateTicketPreview, error) {
	_, preview, err := d.planTemplateTicket(ctx, d.config(), req)
	return preview, err
}

// CreateTemplateTicket repeats the preview and creates the ticket only when
// the result still matches the reviewed token.
func (d *Daemon) CreateTemplateTicket(ctx context.Context, req web.TemplateTicketRequest) (web.TicketInfo, error) {
	release, err := d.ordinaryMutationAdmissionContext(ctx, "")
	if err != nil {
		return web.TicketInfo{}, err
	}
	defer release()
	plan, preview, err := d.planTemplateTicket(ctx, d.config(), req)
	if err != nil {
		return web.TicketInfo{}, err
	}
	if len(preview.Blockers) > 0 {
		return web.TicketInfo{}, fmt.Errorf("%w: %s", web.ErrInvalidState, preview.Blockers[0])
	}
	if req.PreviewToken != preview.PreviewToken {
		return web.TicketInfo{}, fmt.Errorf("%w: the board, configuration, fields, inputs or target changed after the preview; preview the ticket again", web.ErrInvalidState)
	}
	return d.publishTicketCreation(ctx, plan)
}

func (d *Daemon) planTemplateTicket(ctx context.Context, cfg *config.Config, req web.TemplateTicketRequest) (*ticketCreationPlan, web.TemplateTicketPreview, error) {
	tmpl, ok := cfg.Templates[req.Template]
	if !ok {
		return nil, web.TemplateTicketPreview{}, invalidTicketInput("unknown template %q", req.Template)
	}
	if req.Pipeline != "" && req.Pipeline != tmpl.Pipeline {
		return nil, web.TemplateTicketPreview{}, invalidTicketInput("template %q uses workflow %q", req.Template, tmpl.Pipeline)
	}
	create := web.CreateTicketRequest{Template: req.Template, Path: req.Path, Pipeline: tmpl.Pipeline, Agent: req.Agent,
		Status: req.Status, Parent: req.Parent, Inputs: req.Inputs, Fields: req.Fields, SchemaRevision: req.SchemaRevision}
	if err := web.ValidateCreateTicketRequest(ctx, &create); err != nil {
		return nil, web.TemplateTicketPreview{}, invalidTicketInput("%v", err)
	}
	plan, err := planTicketCreation(ctx, cfg, create, d.findBranchHandover(cfg, ""))
	if err != nil {
		return nil, web.TemplateTicketPreview{}, err
	}
	opts := plan.resolved.Opts()
	hostname, _ := os.Hostname()
	var board string
	if identity := d.storeIdentity.Load(); identity != nil {
		board = *identity
	}
	preview := web.TemplateTicketPreview{
		Template: req.Template, Title: opts.Title, Body: opts.Body, Pipeline: opts.Pipeline, Agent: opts.Agent,
		Status: opts.Status, Path: opts.Path, Branch: opts.Branch, BaseBranch: opts.BaseBranch, Parent: opts.Parent,
		Host: hostname, Instance: d.instanceName, Board: board, ConfigRevision: d.configRevision(cfg),
		Fields: plan.req.Fields, SchemaRevision: plan.req.SchemaRevision,
		Inputs: plan.inputs, Pushes: cfg.Pipelines[opts.Pipeline].Pushes, Warnings: []string{}, Blockers: []string{},
	}
	if preview.Inputs == nil {
		preview.Inputs = ticket.InputValues{}
	}
	if name, _, ok := cfg.ProjectFor(opts.Path); ok {
		preview.Project = name
	}
	if id := plan.inputs.CheckoutInputID(); id != "" {
		preview.Checkout = &web.TemplateCheckout{Input: id, Kind: checkoutKind(plan.inputs[id]), Target: checkoutTargetName(plan.inputs[id])}
	}
	if preview.Pushes && preview.Status == string(ticket.StatusTodo) {
		warning := fmt.Sprintf("%s can push changes without asking again.", opts.Pipeline)
		if pr := plan.inputs.PullRequest(); pr != nil {
			warning = fmt.Sprintf("%s pushes to %s on %s#%d without asking again.", opts.Pipeline, pr.Branch, pr.Repo, pr.Number)
		} else if b := plan.inputs.GitBranch(); b != nil {
			warning = fmt.Sprintf("%s can push %s to origin without asking again.", opts.Pipeline, b.Branch)
		}
		preview.Warnings = append(preview.Warnings, "Queued tickets can start within seconds. "+warning)
	}
	if err := plan.resolved.CheckRepository(); err != nil {
		preview.Blockers = append(preview.Blockers, err.Error()+". Save the ticket as a draft or fix the repository.")
	}
	blocker, handover := d.checkoutPreview(ctx, cfg, plan.inputs, opts.Path, "")
	switch {
	case blocker != "" && preview.Status == string(ticket.StatusTodo):
		preview.Blockers = append(preview.Blockers, blocker+" Save the ticket as a draft.")
	case blocker != "":
		preview.Warnings = append(preview.Warnings, blocker+" The draft cannot be queued until the checkout is free.")
	case handover != "":
		preview.Warnings = append(preview.Warnings, handover)
	}
	if len(preview.Blockers) == 0 {
		preview.PreviewToken, err = templatePreviewToken(preview)
		if err != nil {
			return nil, web.TemplateTicketPreview{}, err
		}
	}
	return plan, preview, nil
}

// templatePreviewToken hashes every field the user reviews, so a change to
// the board, configuration revision, inputs or resolved target changes it.
func templatePreviewToken(preview web.TemplateTicketPreview) (string, error) {
	preview.PreviewToken = ""
	preview.Warnings, preview.Blockers = nil, nil
	data, err := json.Marshal(preview)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("kontora-template-preview-v1\x00"), data...))
	return hex.EncodeToString(sum[:]), nil
}
