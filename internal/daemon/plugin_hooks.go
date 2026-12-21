package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
)

// Keep global and project shell commands first, then packages by configured
// key (Interactive order), and each package's hooks in declaration order.
func (d *Daemon) appendPluginHooks(specs []hook.Spec, event string) []hook.Spec {
	r := d.pluginRuntime.Load()
	if r == nil {
		return specs
	}
	for _, p := range r.Interactive() {
		for _, h := range p.Descriptor.Hooks {
			if h.Event != event {
				continue
			}
			// Include the registry queue in the worker's callback budget.
			limit, err := time.ParseDuration(h.Timeout)
			if err != nil || limit > time.Minute {
				limit = time.Minute
			}
			id, generation := p.Name+"/"+h.ID, p.Generation
			specs = append(specs, hook.Spec{
				Name: id, Timeout: limit, Fatal: h.OnFailure == config.HookOnFailurePause, PluginIdentity: p.Identity,
				Callback: func(ctx context.Context, hc hook.Context) error {
					return d.invokePluginHook(ctx, r, id, generation, h.OnFailure, hc)
				},
			})
		}
	}
	return specs
}

func (d *Daemon) runFrozenPluginHook(ctx context.Context, spec hook.Spec, hc hook.Context) error {
	for _, current := range d.appendPluginHooks(nil, hc.Event) {
		if current.Name == spec.Name && current.PluginIdentity == spec.PluginIdentity {
			return current.Callback(ctx, hc)
		}
	}
	policy := config.HookOnFailureWarn
	if spec.Fatal {
		policy = config.HookOnFailurePause
	}
	name, _, _ := strings.CutLast(spec.Name, "/")
	_, c := d.pluginHistory.Start(ctx, pluginwire.Trigger{Plugin: name, Kind: "hook", Callback: spec.Name})
	c.Outcome(pluginwire.Unavailable)
	c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded, Policy: policy})
	return registry.ErrUnavailable
}

func (d *Daemon) invokePluginHook(ctx context.Context, r *registry.Registry, id, generation, policy string, hc hook.Context) error {
	name, _, _ := strings.CutLast(id, "/")
	trigger := pluginwire.Trigger{Plugin: name, Kind: "hook", Callback: id, TicketID: hc.TicketID}
	if rec := workflowExecutionFrom(ctx); rec != nil && rec.Invocation.TicketID == hc.TicketID {
		trigger.Workflow, trigger.ExecutionID = rec.Pipeline, rec.Invocation.WorkflowExecutionID
		trigger.NodeID, trigger.InvocationID, trigger.Attempt = rec.TicketStage, rec.Invocation.ID, 1
		if claim := executionFrom(ctx); claim != nil {
			trigger.Attempt = pluginVisitAttempt(claim.snapshot, rec)
		}
	}
	ctx, c := d.pluginHistory.Start(ctx, trigger)
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: hc.TicketID})
	result, err := r.Invoke(ctx, "hook", id, generation, func(ctx context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		if claim := executionFrom(ctx); claim != nil && !d.executionCurrent(ctx, claim.snapshot, hc.TicketFile) {
			return nil, errExecutionChanged
		}
		input := map[string]any{
			"plugin": info, "id": id, "event": hc.Event, "source": "primary",
			"ticket_id": hc.TicketID, "ticket_file": hc.TicketFile, "worktree": hc.Worktree,
			"repo_path": hc.RepoPath, "branch": hc.Branch, "stage": hc.Stage,
			"agent": hc.Agent, "project": hc.Project, "run_outcome": hc.RunOutcome,
		}
		if hc.AutomationID != "" {
			input["automation_id"], input["run_number"] = hc.AutomationID, hc.RunNumber
		}
		if hc.ExitCode != nil {
			input["exit_code"] = *hc.ExitCode
		}
		return json.Marshal(input)
	})
	decision, err := pluginHookDecision(result, err)
	c.Finish(pluginwire.Resolution{Decision: decision, Policy: policy})
	return err
}

func pluginHookDecision(result json.RawMessage, err error) (pluginwire.Reason, error) {
	// The failure becomes ticket markdown. Preserve recovery and timeout
	// signals without copying a Lua traceback or a raised credential.
	switch {
	case errors.Is(err, process.ErrTerminationUncertain):
		return pluginwire.Uncertain, process.ErrTerminationUncertain
	case errors.Is(err, errExecutionChanged):
		return pluginwire.Discarded, errExecutionChanged
	case errors.Is(err, registry.ErrUnavailable):
		return pluginwire.Discarded, registry.ErrUnavailable
	case errors.Is(err, context.DeadlineExceeded):
		return pluginwire.Failed, context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return pluginwire.Discarded, context.Canceled
	case errors.Is(err, pluginwire.ErrHookDecision):
		return pluginwire.Rejected, pluginwire.ErrHookDecision
	case err != nil:
		return pluginwire.Failed, errors.New("plugin callback failed")
	}
	// No return value means success. A boolean lets a hook refuse explicitly;
	// never let a malformed decision authorize a launch.
	switch string(result) {
	case "null", "true":
		return pluginwire.Allowed, nil
	case "false":
		return pluginwire.Refused, errors.New("plugin refused")
	default:
		return pluginwire.Rejected, pluginwire.ErrHookDecision
	}
}
