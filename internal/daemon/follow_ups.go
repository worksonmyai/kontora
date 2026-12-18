package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

var _ web.FollowUpService = (*Daemon)(nil)

// followUpPlan is a resolved follow-up. sourceRevision hashes the whole
// source ticket, so any change to it after the preview changes the token.
type followUpPlan struct {
	source         *ticket.Ticket
	sourceRevision string
	template       config.TicketTemplate
	creation       *ticketCreationPlan
	checkout       *actionCheckout
	preview        web.FollowUpPreview
}

// actionCheckout is the recorded checkout an in-place action would use.
type actionCheckout struct {
	repoPath   string
	repository string
	worktree   string
	branch     string
	head       string
}

// PreviewFollowUp resolves a follow-up without creating a ticket, reserving a
// checkout or starting an agent.
func (d *Daemon) PreviewFollowUp(ctx context.Context, req web.FollowUpRequest) (web.FollowUpPreview, error) {
	plan, err := d.planFollowUp(ctx, d.config(), req)
	if err != nil {
		return web.FollowUpPreview{}, err
	}
	return plan.preview, nil
}

// StartFollowUp repeats the preview and acts only when it still matches the
// reviewed token. A linked follow-up creates one open draft per confirmed
// preview: a retry with the same token returns that draft and repairs its link.
func (d *Daemon) StartFollowUp(ctx context.Context, req web.FollowUpRequest) (web.FollowUpResult, error) {
	release, err := d.ordinaryMutationAdmissionContext(ctx, "")
	if err != nil {
		return web.FollowUpResult{}, err
	}
	cfg := d.config()
	plan, err := d.planFollowUp(ctx, cfg, req)
	if err != nil {
		release()
		return web.FollowUpResult{}, err
	}
	if len(plan.preview.Blockers) > 0 {
		release()
		return web.FollowUpResult{}, fmt.Errorf("%w: %s", web.ErrInvalidState, plan.preview.Blockers[0])
	}
	if req.PreviewToken != plan.preview.PreviewToken {
		release()
		return web.FollowUpResult{}, fmt.Errorf("%w: the source ticket, delivery, configuration, inputs or checkout changed after the preview; preview the follow-up again", web.ErrInvalidState)
	}
	if req.Mode == web.FollowUpInPlace {
		defer release()
		return d.startTicketAction(ctx, plan)
	}
	result, err := d.createLinkedFollowUp(ctx, plan)
	release()
	if err != nil {
		return web.FollowUpResult{}, err
	}
	// Link outside the creation scope. Link repairs whichever side is missing.
	link := d.LinkTickets
	if d.linkFollowUp != nil {
		link = d.linkFollowUp
	}
	if err := link(result.ID, []string{plan.source.ID}); err != nil {
		result.LinkError = err.Error()
	}
	return result, nil
}

type existingFollowUp struct{ id string }

func (e *existingFollowUp) Error() string { return "follow-up " + e.id + " already exists" }

func (d *Daemon) createLinkedFollowUp(ctx context.Context, plan *followUpPlan) (web.FollowUpResult, error) {
	creation := plan.creation
	creation.followUp = &ticket.FollowUp{Ticket: plan.source.ID, Delivery: plan.preview.Delivery.Clone(), Key: plan.preview.PreviewToken}
	creation.precheck = func(repo app.MutationRepository) error {
		for id, ts := range d.tickets {
			if f := ts.ticket.FollowUp; f != nil && f.Key == creation.followUp.Key && f.Ticket == plan.source.ID {
				return &existingFollowUp{id: id}
			}
		}
		st, err := repo.Get(plan.source.ID)
		if err != nil {
			return fmt.Errorf("source %s: %w", plan.source.ID, err)
		}
		if revision, err := followUpSourceRevision(st.Ticket); err != nil || revision != plan.sourceRevision {
			return errors.Join(fmt.Errorf("%w: source ticket %s changed after the preview; preview the follow-up again", web.ErrInvalidState, plan.source.ID), err)
		}
		return nil
	}
	info, err := d.publishTicketCreation(ctx, creation)
	if existing, ok := errors.AsType[*existingFollowUp](err); ok {
		return web.FollowUpResult{Mode: web.FollowUpLinked, ID: existing.id, Status: string(ticket.StatusOpen), Existing: true}, nil
	}
	if err != nil {
		return web.FollowUpResult{}, err
	}
	return web.FollowUpResult{Mode: web.FollowUpLinked, ID: info.ID, Status: info.Status}, nil
}

func (d *Daemon) planFollowUp(ctx context.Context, cfg *config.Config, req web.FollowUpRequest) (*followUpPlan, error) {
	d.mu.Lock()
	ts, ok := d.tickets[req.Source]
	var source *ticket.Ticket
	if ok {
		source = ts.ticket.Clone()
	}
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: source %s", web.ErrTicketNotFound, req.Source)
	}
	if err := ticket.RejectImportedOwnership(source); err != nil {
		return nil, fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	tmpl, ok := cfg.Templates[req.Template]
	if !ok {
		return nil, invalidTicketInput("unknown template %q", req.Template)
	}
	kind := config.FollowUpSourceTicket
	if req.Delivery != nil {
		kind = req.Delivery.Kind
		if err := verifyDelivery(source, req.Delivery); err != nil {
			return nil, err
		}
	}
	if !tmpl.AllowsFollowUp(kind, req.Mode) {
		return nil, invalidTicketInput("template %q cannot start a %s follow-up from a %s", req.Template, strings.ReplaceAll(req.Mode, "_", "-"), strings.ReplaceAll(kind, "_", " "))
	}
	revision, err := followUpSourceRevision(source)
	if err != nil {
		return nil, err
	}
	create := web.TemplateTicketRequest{Template: req.Template, Agent: req.Agent, Status: string(ticket.StatusOpen), Inputs: req.Inputs}
	defs := append(slices.Clone(cfg.Pipelines[tmpl.Pipeline].Inputs), tmpl.Inputs...)
	if !slices.ContainsFunc(defs, func(def config.InputDefinition) bool { return config.IsCheckoutInput(def.Type) }) {
		create.Path = source.Path
	}
	creation, preview, err := d.planTemplateTicket(ctx, cfg, create)
	if err != nil {
		return nil, err
	}
	plan := &followUpPlan{source: source, sourceRevision: revision, template: tmpl, creation: creation}
	plan.preview = web.FollowUpPreview{TemplateTicketPreview: preview, Mode: req.Mode, Source: source.ID, Delivery: req.Delivery.Clone()}
	p := &plan.preview
	p.PreviewToken = ""
	if req.Mode == web.FollowUpInPlace {
		d.planActionCheckout(ctx, cfg, plan)
		p.Agent = actionAgent(cfg, tmpl, req.Agent, source)
		if p.Agent == "" {
			p.Blockers = append(p.Blockers, "No agent is configured for this action.")
		} else if _, ok := cfg.Agents[p.Agent]; !ok {
			return nil, fmt.Errorf("%w %q", web.ErrUnknownAgent, p.Agent)
		}
		// An action runs in the source checkout; it creates no ticket.
		p.Status, p.Path, p.Branch, p.BaseBranch, p.Checkout = "", source.Path, plan.checkoutBranch(), "", nil
		p.Warnings = slices.DeleteFunc(p.Warnings, func(w string) bool { return strings.HasPrefix(w, "Queued tickets") })
		if p.Pushes {
			p.Warnings = append(p.Warnings, fmt.Sprintf("%s can push changes; the action runs one agent with the same permissions.", p.Pipeline))
		}
	}
	if len(p.Blockers) == 0 {
		p.PreviewToken, err = followUpToken(*p, revision)
		if err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (p *followUpPlan) checkoutBranch() string {
	if p.checkout != nil {
		return p.checkout.branch
	}
	return ""
}

// verifyDelivery finds the exact stage report the client selected. It never
// substitutes a newer or older delivery for one that is gone.
func verifyDelivery(t *ticket.Ticket, ref *ticket.DeliveryRef) error {
	for i, h := range t.History {
		if t.IsImportedHistory(i) || h.InvocationID != ref.Invocation || h.Outputs == nil ||
			h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 {
			continue
		}
		switch ref.Kind {
		case ticket.DeliveryCommit:
			if h.Outputs.Commit.SHA != "" && strings.EqualFold(h.Outputs.Commit.SHA, ref.SHA) {
				return nil
			}
		case ticket.DeliveryPullRequest:
			if h.Outputs.PullRequest.URL != "" && strings.EqualFold(h.Outputs.PullRequest.URL, ref.URL) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: ticket %s no longer records the selected %s; reload the ticket and choose a delivery again", web.ErrInvalidState, t.ID, strings.ReplaceAll(ref.Kind, "_", " "))
}

// followUpSourceRevision leaves out links: linking a new follow-up changes
// them, and a retry with the same confirmation must still find that draft.
func followUpSourceRevision(t *ticket.Ticket) (string, error) {
	t = t.Clone()
	if err := t.DeleteField("links"); err != nil {
		return "", err
	}
	data, err := t.Marshal()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func followUpToken(preview web.FollowUpPreview, sourceRevision string) (string, error) {
	preview.PreviewToken = ""
	preview.Warnings, preview.Blockers, preview.Alternatives = nil, nil, nil
	data, err := json.Marshal(preview)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("kontora-follow-up-v1\x00"+sourceRevision+"\x00"), data...))
	return hex.EncodeToString(sum[:]), nil
}

// actionAgent is the agent an in-place action runs: the requested one, the
// first agent step of the template's workflow, the source ticket's agent, or
// the default agent.
func actionAgent(cfg *config.Config, tmpl config.TicketTemplate, requested string, source *ticket.Ticket) string {
	if requested != "" && requested != config.NoneSentinel {
		return requested
	}
	definition := cfg.Pipelines[tmpl.Pipeline]
	if definition.IsGraph() {
		if node, ok := definition.Graph.Node(definition.Graph.Entry); ok && node.Agent != "" {
			return node.Agent
		}
		for _, node := range definition.Graph.Nodes {
			if node.Type == "agent" && node.Agent != "" {
				return node.Agent
			}
		}
	} else if len(definition.Legacy) > 0 && definition.Legacy[0].Agent != "" {
		return definition.Legacy[0].Agent
	}
	if source.Agent != "" {
		return source.Agent
	}
	return cfg.DefaultAgent
}

// actionSourceIneligible explains why a ticket cannot run an in-place action.
// The caller holds d.mu.
func (d *Daemon) actionSourceIneligibleLocked(t *ticket.Ticket) string {
	switch {
	case !t.Kontora || t.Kind == ticket.KindEpic:
		return "Only an initialized ticket that is not an epic can run an action in place."
	case t.Status != ticket.StatusHumanReview && t.Status != ticket.StatusDone:
		return fmt.Sprintf("The ticket is %s; an action can run in place only in Human review or Done.", t.Status)
	}
	return d.checkoutUserLocked(t)
}

// checkoutUserLocked names what still uses a ticket and its checkout: an
// action, another instance, a run, a review, a workflow wait or a board
// transfer. The caller holds d.mu.
func (d *Daemon) checkoutUserLocked(t *ticket.Ticket) string {
	_, running := d.running[t.ID]
	_, live := d.liveRuns[t.ID]
	_, reviewing := d.plannotator[t.ID]
	switch {
	case t.ActionRun != nil:
		return fmt.Sprintf("Action %s already holds ticket %s.", t.ActionRun.ID, t.ID)
	case d.claimedElsewhere(t):
		return fmt.Sprintf("Instance %s owns ticket %s.", t.ClaimedBy, t.ID)
	case running || live || reviewing || t.InvocationID != "" || t.IsRunning() || t.HasWorkflowWaitAuthority() || t.AnnotationReturnStatus != "":
		return fmt.Sprintf("Another run, review or workflow wait owns ticket %s.", t.ID)
	case d.checkTransferAdmissionLocked(t.ID) != nil:
		return fmt.Sprintf("A board transfer holds ticket %s.", t.ID)
	}
	return ""
}

// planActionCheckout inspects the source's recorded checkout without
// changing it. A missing checkout offers a linked follow-up instead.
func (d *Daemon) planActionCheckout(ctx context.Context, cfg *config.Config, plan *followUpPlan) {
	p, t := &plan.preview, plan.source
	block := func(reason string, linked bool) {
		p.Blockers = append(p.Blockers, reason)
		if linked && plan.template.AllowsFollowUp(followUpKind(p.Delivery), config.FollowUpLinked) {
			p.Alternatives = []string{web.FollowUpLinked}
		}
	}
	d.mu.Lock()
	reason := d.actionSourceIneligibleLocked(t)
	d.mu.Unlock()
	if reason != "" {
		block(reason, false)
		return
	}
	checkout, err := d.inspectActionCheckout(ctx, cfg, t)
	if errors.Is(err, errActionCheckoutMissing) {
		block(sentence(err.Error())+" Create a linked ticket instead.", true)
		return
	}
	if err != nil {
		block(sentence(err.Error()), false)
		return
	}
	plan.checkout = checkout
	p.Worktree, p.Head = checkout.worktree, checkout.head
	d.mu.Lock()
	holder, occupied := d.branchHolderLocked(checkout.repository + "\x00" + checkout.branch)
	d.mu.Unlock()
	reserved := d.workflowWorktreeHolder(checkout.repoPath, checkout.worktree)
	switch {
	case occupied:
		block(fmt.Sprintf("Ticket %s holds branch %s.", holder, checkout.branch), false)
	case reserved != nil:
		block(sentence(reserved.Error()), false)
	case d.GuardTicketLaunch("", checkout.repository, checkout.branch, checkout.worktree) != nil:
		block("A ticket launch that is not confirmed stopped holds the checkout.", false)
	}
	// A pull request delivery names no commit to compare.
	if ref := p.Delivery; ref != nil && ref.SHA != "" && !strings.EqualFold(ref.SHA, checkout.head) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The checkout is at %s, not at the selected delivery %s.", shortSHA(checkout.head), shortSHA(ref.SHA)))
	}
}

// sentence turns an error message into a blocker sentence.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

func followUpKind(ref *ticket.DeliveryRef) string {
	if ref == nil {
		return config.FollowUpSourceTicket
	}
	return ref.Kind
}

var errActionCheckoutMissing = errors.New("the ticket has no checkout to run in")

// inspectActionCheckout verifies that the recorded checkout still belongs to
// the ticket, is on its branch and has no local changes. It never fetches.
func (d *Daemon) inspectActionCheckout(ctx context.Context, cfg *config.Config, t *ticket.Ticket) (*actionCheckout, error) {
	recorded, err := readTicketCheckout(cfg, t.ID)
	if err != nil {
		return nil, fmt.Errorf("cannot read the ticket's checkout record: %v", err)
	}
	if recorded == nil {
		return nil, errActionCheckoutMissing
	}
	if info, err := os.Stat(recorded.Path); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is gone", errActionCheckoutMissing, recorded.Path)
	}
	_, repoPath, err := d.resolvePath(t)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve the ticket repository: %v", err)
	}
	common, err := worktree.CommonDir(repoPath)
	if err != nil || common != recorded.Repository {
		return nil, fmt.Errorf("the checkout at %s belongs to another repository", recorded.Path)
	}
	if branch := ticketBranch(cfg, t); branch != recorded.Branch {
		return nil, fmt.Errorf("the ticket names branch %s but its checkout was made for %s", branch, recorded.Branch)
	}
	if err := worktree.CheckBranch(repoPath, recorded.Path, recorded.Branch); err != nil {
		return nil, fmt.Errorf("the checkout is not on branch %s: %v", recorded.Branch, err)
	}
	head, dirty, err := checkoutState(ctx, recorded.Path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the checkout state: %v", err)
	}
	if dirty {
		return nil, fmt.Errorf("the checkout at %s has uncommitted changes", recorded.Path)
	}
	return &actionCheckout{repoPath: repoPath, repository: common, worktree: recorded.Path, branch: recorded.Branch, head: head}, nil
}

// checkoutState reports HEAD and whether tracked or untracked files changed.
// Ignored files do not count.
func checkoutState(ctx context.Context, dir string) (head string, dirty bool, err error) {
	head, err = automationGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", false, err
	}
	status, err := automationGit(ctx, dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", false, err
	}
	return head, status != "", nil
}
