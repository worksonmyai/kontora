package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

var _ web.WorkflowRestartFromService = (*Daemon)(nil)

type workflowRestartPlan struct {
	graph       *config.WorkflowGraph
	fingerprint string
	fields      map[string]ticket.WorkflowField
	preview     web.WorkflowRestartPreview
}

// WorkflowRestartPreview reads the current definition and ticket. It does not
// arm a wait, run a hook or plugin, write execution state or enqueue.
func (d *Daemon) WorkflowRestartPreview(id, node string) (web.WorkflowRestartPreview, error) {
	return d.workflowRestartPreview(context.Background(), id, node)
}

func (d *Daemon) workflowRestartPreview(ctx context.Context, id, node string) (web.WorkflowRestartPreview, error) {
	release, err := d.ordinaryMutationAdmissionContext(ctx, id)
	if err != nil {
		return web.WorkflowRestartPreview{}, err
	}
	defer release()
	var preview web.WorkflowRestartPreview
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		_, plan, err := d.planWorkflowRestartFromLocked(d.config(), repo, id, node)
		preview = plan.preview
		return err
	})
	return preview, mapAppError(err)
}

// WorkflowRestartFrom applies a reviewed preview. It returns the projection
// committed by the save, before pickup can move the cursor.
func (d *Daemon) WorkflowRestartFrom(id string, req web.WorkflowRestartFromRequest) (web.TicketInfo, error) {
	return d.workflowRestartFrom(context.Background(), id, req)
}

func (d *Daemon) workflowRestartFrom(ctx context.Context, id string, req web.WorkflowRestartFromRequest) (web.TicketInfo, error) {
	release, err := d.ordinaryMutationAdmissionContext(ctx, id)
	if err != nil {
		return web.TicketInfo{}, err
	}
	defer release()
	var saved *ticket.Ticket
	var info web.TicketInfo
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		cfg := d.config()
		st, plan, err := d.planWorkflowRestartFromLocked(cfg, repo, id, req.Node)
		if err != nil {
			return err
		}
		if req.PreviewToken == "" || req.PreviewToken != plan.preview.PreviewToken {
			return fmt.Errorf("%w: the ticket or workflow definition changed after the preview; preview the restart again", web.ErrInvalidState)
		}
		t := st.Ticket
		if len(plan.fields) != 0 {
			st.GuardFile = true
		}
		state := &ticket.GraphState{Version: workflowStateVersion(plan.graph), ExecutionID: newSessionID(),
			DefinitionFingerprint: plan.fingerprint, StartNode: req.Node, TicketFields: plan.fields}
		populateWorkflowDisplay(state, plan.graph)
		state.RetainExecution(t.GraphState)
		after := pipeline.StartGraphAt(plan.graph, req.Node, state)
		if after.Rejected {
			return fmt.Errorf("%w: cannot start at node %q: %s", web.ErrInvalidState, req.Node, after.Reason)
		}
		if err := d.commitWorkflowRestartLocked(cfg, repo, st, after); err != nil {
			return err
		}
		saved = t.Clone()
		info = d.buildTicketInfo(cfg, d.tickets[id], true)
		return nil
	})
	if err != nil {
		return web.TicketInfo{}, mapAppError(err)
	}
	d.reconcileWorkflowRestart(saved)
	return info, nil
}

func (d *Daemon) planWorkflowRestartFromLocked(cfg *config.Config, repo app.MutationRepository, id, node string) (*app.StoredTicket, workflowRestartPlan, error) {
	var plan workflowRestartPlan
	st, err := d.workflowActionTicket(repo, id)
	if err != nil {
		return nil, plan, err
	}
	t := st.Ticket
	if err := refuseActionRun(t, "restart the workflow of"); err != nil {
		return nil, plan, err
	}
	if err := d.workflowRestartFromOwnedLocked(cfg, t); err != nil {
		return nil, plan, err
	}
	plan.graph = cfg.Pipelines[t.Pipeline].Graph
	if err := plan.graph.ValidateStart(node); err != nil {
		return nil, plan, fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	plan.fingerprint, err = workflowFingerprint(cfg, t, plan.graph)
	if err != nil {
		return nil, plan, err
	}
	plan.fields, err = config.CaptureWorkflowFields(plan.graph, t)
	if err != nil {
		return nil, plan, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	probe := &ticket.GraphState{Version: workflowStateVersion(plan.graph), ExecutionID: "preview", DefinitionFingerprint: plan.fingerprint, TicketFields: plan.fields}
	after := pipeline.StartGraphAt(plan.graph, node, probe)
	if after.Rejected {
		return nil, plan, fmt.Errorf("%w: cannot start at node %q: %s", web.ErrInvalidState, node, after.Reason)
	}
	// An explicit restart left in todo would wait silently when auto-pickup is off.
	if after.Next != nil && (!pickupDependenciesResolved(cfg, repo, t.Deps) || len(d.blockersLocked(t)) > 0) {
		return nil, plan, fmt.Errorf("%w: ticket is blocked by dependencies; resolve them before restarting", web.ErrInvalidState)
	}
	if after.Wait != nil && after.Wait.Mode == "deployment" {
		path, err := worktree.FindWorktreeForBranch(expandTilde(t.Path), effectiveClaimBranch(cfg, t))
		if err != nil {
			return nil, plan, err
		}
		if path == "" {
			return nil, plan, fmt.Errorf("%w: wait node %s: deployment wait requires an existing worktree", web.ErrInvalidState, after.Wait.ID)
		}
	}
	token, err := workflowRestartToken(d.configRevision(cfg), node, t)
	if err != nil {
		return nil, plan, err
	}
	target, _ := plan.graph.Node(node)
	p := web.WorkflowRestartPreview{Node: node, NodeType: target.Type, Exits: []web.WorkflowRestartExit{},
		Status: string(after.Status), ExecutionID: t.GraphState.ExecutionID, PreviewToken: token}
	for _, edge := range plan.graph.Edges {
		if edge.From.Node == node {
			p.Exits = append(p.Exits, web.WorkflowRestartExit{Port: edge.From.Port, To: edge.To})
		}
	}
	switch {
	case after.Next != nil:
		p.First, p.FirstType, p.Status = after.Next.ID, after.Next.Type, string(ticket.StatusTodo)
		// StartGraphAt never carries a handoff into a new execution.
		if after.Next.Type == "agent" && after.Next.Handoff == config.WorkflowHandoffPrevious {
			p.Warnings = append(p.Warnings, after.Next.ID+" uses handoff: previous, but a restarted execution has no earlier node output, so it runs without a handoff.")
		}
	case after.Wait != nil:
		p.First, p.FirstType = after.Wait.ID, after.Wait.Type
	}
	plan.preview = p
	return st, plan, nil
}

// workflowRestartFromOwnedLocked refuses a ticket whose current execution
// still owns work or the next transition. Unlike entry restart, a selected
// start never cancels a wait.
func (d *Daemon) workflowRestartFromOwnedLocked(cfg *config.Config, t *ticket.Ticket) error {
	id := t.ID
	switch {
	case t.GraphState == nil:
		return fmt.Errorf("%w: restarting from a node requires a saved workflow execution; restart at entry instead", web.ErrInvalidState)
	case t.HasOwnershipMetadata() || d.claimedElsewhere(t):
		return fmt.Errorf("%w: ticket is claimed by another owner", web.ErrInvalidState)
	case t.HasWorkflowWaitAuthority() || t.GraphState.Continuation:
		return fmt.Errorf("%w: a workflow wait or continuation owns the next transition; release it or let it finish before restarting", web.ErrInvalidState)
	case d.workflowProbeActiveLocked(id) || d.workflowPluginPolls[id] != nil:
		return fmt.Errorf("%w: wait for the workflow probe to stop before restart", web.ErrInvalidState)
	}
	_, retained := d.recoveredReservations[id]
	if _, err := loadExecution(cfg, id); !errors.Is(err, os.ErrNotExist) || retained || t.InvocationID != "" ||
		workflowConditionJournalExists(cfg, id) || workflowControlPending(cfg, id) || d.workflowProbeRecoveryPendingLocked(id) {
		return fmt.Errorf("%w: use Restart at entry to check the previous run", web.ErrInvalidState)
	}
	return nil
}

// workflowRestartToken binds a preview to the config revision, the node and
// the saved ticket from the same read.
func workflowRestartToken(revision int64, node string, t *ticket.Ticket) (string, error) {
	data, err := t.Marshal()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(strconv.FormatInt(revision, 10) + "\x00" + node + "\x00"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)), nil
}
