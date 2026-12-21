package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
					return d.invokePluginHook(ctx, r, id, generation, hc)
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
	return registry.ErrUnavailable
}

func (d *Daemon) invokePluginHook(ctx context.Context, r *registry.Registry, id, generation string, hc hook.Context) error {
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
	if err != nil {
		// The failure becomes ticket markdown. Never copy a Lua traceback or
		// a raised credential there, but preserve recovery and timeout signals.
		for _, cause := range []error{process.ErrTerminationUncertain, errExecutionChanged, registry.ErrUnavailable, context.DeadlineExceeded, context.Canceled, pluginwire.ErrHookDecision} {
			if errors.Is(err, cause) {
				return cause
			}
		}
		return errors.New("plugin callback failed")
	}
	// No return value means success. A boolean lets a hook refuse explicitly;
	// never let a malformed decision authorize a launch.
	switch string(result) {
	case "null", "true":
		return nil
	case "false":
		return errors.New("plugin refused")
	default:
		return pluginwire.ErrHookDecision
	}
}
