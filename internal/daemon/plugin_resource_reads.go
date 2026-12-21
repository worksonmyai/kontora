package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Use the same bytes as app.ReviewRevision, including fields that the plugin cannot see.
func pluginTicketRevision(t *ticket.Ticket) string {
	data, err := t.Marshal()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type pluginReadTarget = pluginwire.ReadRequest

func invalidPluginRead(message string) error {
	return &pluginwire.ResourceError{Code: "invalid", Message: message}
}

func decodePluginRead(input json.RawMessage, options any) error {
	input = bytes.TrimSpace(input)
	if len(input) == 0 || input[0] != '{' {
		return invalidPluginRead("expected an options object")
	}
	if err := jsonv2.Unmarshal(input, options, jsonv2.RejectUnknownMembers(true)); err != nil {
		return invalidPluginRead(err.Error())
	}
	return nil
}

func (h *pluginHost) readResource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	value, err := h.readResourceValue(ctx, op, input)
	if ctx.Err() != nil {
		return nil, &pluginwire.ResourceError{Code: "cancelled", Message: ctx.Err().Error()}
	}
	if err == nil {
		var data []byte
		data, err = json.Marshal(value)
		if err == nil {
			return data, nil
		}
	}
	if resourceErr, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
		return nil, resourceErr
	}
	if errors.Is(err, web.ErrTicketNotFound) || errors.Is(err, web.ErrLogNotFound) || errors.Is(err, automation.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil, &pluginwire.ResourceError{Code: "not_found", Message: op + ": resource not found"}
	}
	// Store errors can include host paths and the contents of malformed files.
	return nil, &pluginwire.ResourceError{Code: "unavailable", Message: op + ": resource unavailable", RetryAfter: time.Second}
}

func (h *pluginHost) readResourceValue(ctx context.Context, op string, input json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d := h.d
	switch op {
	case "tickets.get":
		return h.pluginGetTicket(ctx, input)
	case "tickets.query":
		return h.pluginQueryTickets(ctx, input)
	case "tickets.list":
		var options pluginwire.ListTicketsRequest
		if err := decodePluginRead(input, &options); err != nil {
			return nil, err
		}
		return d.pluginListTickets(ctx, options.IncludeHidden)
	case "runs.get", "runs.outputs", "runs.activity":
		return d.pluginReadRun(ctx, op, input)
	case "projects.list", "pipelines.list", "agents.list", "automations.list":
		var options pluginwire.ListRequest
		if err := decodePluginRead(input, &options); err != nil {
			return nil, err
		}
		if options.Source != "" && options.Source != "primary" {
			return nil, invalidPluginRead("this resource is only available on the primary source")
		}
		return d.pluginListConfig(op)
	}
	var target pluginReadTarget
	if err := decodePluginRead(input, &target); err != nil {
		return nil, err
	}
	if !ticket.IsSafeID(target.ID) {
		return nil, invalidPluginRead("a valid id is required")
	}
	switch op {
	case "runs.cost", "automations.get", "automations.history":
		if target.Source != "" && target.Source != "primary" {
			return nil, invalidPluginRead("this resource is only available on the primary source")
		}
		switch op {
		case "runs.cost":
			cost, err := d.GetTicketCost(target.ID)
			return pluginTicketCost(cost), err
		case "automations.get":
			def, err := d.GetAutomation(target.ID)
			return pluginAutomationInfo(def), err
		default:
			runs, err := d.AutomationRuns(target.ID)
			rows := make([]pluginwire.AutomationRun, len(runs))
			for i, run := range runs {
				rows[i] = pluginRunInfo(run)
			}
			return rows, err
		}
	case "runs.list", "workflows.get", "workflows.waits", "workflows.history":
		info, err := d.pluginReadTicket(ctx, target)
		if err != nil {
			return nil, err
		}
		switch op {
		case "runs.list":
			return pluginRunHistory(info.History), nil
		default:
			return pluginWorkflowInfo(op, info), nil
		}
	default:
		return nil, invalidPluginRead("unknown resource operation")
	}
}

// Authorize before looking up the schema or the ticket, and recheck after
// reading: reload can revoke a callback while the board query runs unlocked.
func (h *pluginHost) checkFieldRead(ctx context.Context, source string, q pluginwire.TicketFieldQuery) error {
	if !q.Active() {
		return nil
	}
	keys := q.Keys()
	if len(keys) == 0 || source != "" && source != "primary" {
		return invalidPluginRead("select ticket fields on the primary source")
	}
	return h.authorizeTicketFieldReads(ctx, keys)
}

func (h *pluginHost) pluginGetTicket(ctx context.Context, input json.RawMessage) (any, error) {
	var opts pluginwire.GetTicketRequest
	if err := decodePluginRead(input, &opts); err != nil {
		return nil, err
	}
	if !ticket.IsSafeID(opts.ID) {
		return nil, invalidPluginRead("a valid id is required")
	}
	q := pluginwire.TicketFieldQuery{Fields: opts.Fields, SchemaRevision: opts.SchemaRevision}
	if err := h.checkFieldRead(ctx, opts.Source, q); err != nil {
		return nil, err
	}
	info, err := h.d.pluginReadTicketFields(ctx, pluginReadTarget{ID: opts.ID, Source: opts.Source}, q)
	if err != nil {
		return nil, err
	}
	if err := h.checkFieldRead(ctx, opts.Source, q); err != nil {
		return nil, err
	}
	return pluginTicketRead(info, len(q.Fields) != 0), nil
}

func (d *Daemon) pluginReadTicket(ctx context.Context, target pluginReadTarget) (web.TicketInfo, error) {
	return d.pluginReadTicketFields(ctx, target, pluginwire.TicketFieldQuery{})
}

func (d *Daemon) pluginReadTicketFields(ctx context.Context, target pluginReadTarget, q pluginwire.TicketFieldQuery) (web.TicketInfo, error) {
	if target.Source != "" && target.Source != "primary" {
		// A claim preview would resolve the secondary ticket against the primary checkout.
		return d.secondaryMutationResult(target.Source, target.ID)
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return web.TicketInfo{}, err
	}
	defer d.mu.Unlock()
	ts := d.tickets[target.ID]
	if ts == nil {
		return web.TicketInfo{}, web.ErrTicketNotFound
	}
	cfg := d.config()
	dir := expandTilde(cfg.TicketsDir)
	if filepath.Clean(ts.filePath) == filepath.Join(dir, target.ID+".md") {
		st, err := store.NewDiskRepo(dir).GetRegular(target.ID)
		if err != nil {
			return web.TicketInfo{}, err
		}
		ts = newTicketState(st.Ticket, st.FilePath)
	}
	info := d.buildTicketDetailLocked(cfg, ts)
	if q.Active() {
		compiled, err := q.Compile(cfg.TicketFields)
		if err != nil {
			if q.SchemaRevision != "" && q.SchemaRevision != cfg.TicketFields.Revision() {
				return web.TicketInfo{}, &pluginwire.ResourceError{Code: "conflict", Message: err.Error()}
			}
			return web.TicketInfo{}, invalidPluginRead(err.Error())
		}
		state := fieldState(ts.ticket, cfg.TicketFields)
		info.Fields = compiled.Select(state.Fields)
		info.FieldRevision, info.SchemaRevision = state.FieldRevision, state.SchemaRevision
	}
	info.Source, info.Revision = "primary", pluginTicketRevision(ts.ticket)
	if info.Revision == "" {
		return web.TicketInfo{}, errors.New("cannot compute ticket revision")
	}
	return info, nil
}

func (d *Daemon) pluginListTickets(ctx context.Context, includeHidden bool) ([]pluginwire.TicketInfo, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	cfg := d.config()
	rows := make([]pluginwire.TicketInfo, 0, len(d.tickets))
	for _, ts := range d.tickets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !includeHidden && !cfg.IsBoardStatus(string(ts.ticket.Status)) && !ts.ticket.IsRunning() {
			continue
		}
		row := d.buildTicketInfo(cfg, ts, false)
		row.Source, row.Revision = "primary", pluginTicketRevision(ts.ticket)
		if row.Revision == "" {
			return nil, errors.New("cannot compute ticket revision")
		}
		rows = append(rows, pluginTicketInfo(row))
	}
	return rows, nil
}

// Use only the captured board rows. A same-status edit after filtering can
// change either membership or ordering as well as the full ticket revision.
func pluginTicketRows(ctx context.Context, tickets []web.TicketInfo, selected bool) ([]pluginwire.TicketInfo, error) {
	rows := make([]pluginwire.TicketInfo, len(tickets))
	for i, row := range tickets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if row.Source == "" || row.Source == "primary" {
			row.Source, row.Revision = "primary", row.SnapshotRevision
		}
		if row.Revision == "" {
			return nil, errors.New("cannot compute ticket revision")
		}
		rows[i] = pluginTicketRead(row, selected)
	}
	return rows, nil
}

func (h *pluginHost) pluginQueryTickets(ctx context.Context, input json.RawMessage) (any, error) {
	d := h.d
	opts := pluginwire.QueryTicketsRequest{Limit: 50}
	if err := decodePluginRead(input, &opts); err != nil {
		return nil, err
	}
	if err := h.checkFieldRead(ctx, opts.Source, opts.TicketFieldQuery); err != nil {
		return nil, err
	}
	if opts.Source == "" {
		opts.Source = "primary"
	} else if opts.Source != "primary" {
		if _, err := d.secondaryConfig(opts.Source); err != nil {
			return nil, err
		}
	}
	exact := func(value string) []web.BoardToken {
		if value == "" {
			return nil
		}
		return []web.BoardToken{{Value: value, Exact: true}}
	}
	q := web.BoardQueryRequest{View: "desktop", Source: opts.Source, Text: opts.Text, Column: opts.Column,
		TicketFieldQuery: opts.TicketFieldQuery, PluginSnapshot: true,
		Project: exact(opts.Project), Agent: exact(opts.Agent), Epic: exact(opts.Epic), Flags: opts.Flags,
		Windows: []web.BoardWindow{{Column: ":results", Limit: opts.Limit, Continue: opts.Cursor}}}
	if err := q.Validate(); err != nil {
		return nil, invalidPluginRead(err.Error())
	}
	res := d.QueryBoard(ctx, q)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := h.checkFieldRead(ctx, opts.Source, opts.TicketFieldQuery); err != nil {
		return nil, err
	}
	if res.FieldError != "" && !res.Stale {
		return nil, invalidPluginRead(res.FieldError)
	}
	if res.Stale || len(res.Windows) != 1 {
		return nil, &pluginwire.ResourceError{Code: "conflict", Message: "board results changed; restart from the first page"}
	}
	page := res.Windows[0]
	rows, err := pluginTicketRows(ctx, page.Tickets, len(opts.Fields) != 0)
	if err != nil {
		return nil, err
	}
	return pluginwire.TicketPage{Tickets: rows, Total: page.Total, Cursor: page.Continue, SchemaRevision: res.SchemaRevision}, nil
}

func (d *Daemon) pluginReadRun(ctx context.Context, op string, input json.RawMessage) (any, error) {
	var opts pluginwire.RunRequest
	if err := decodePluginRead(input, &opts); err != nil {
		return nil, err
	}
	if !ticket.IsSafeID(opts.ID) || opts.InvocationID == "" && (!session.SafeStage(opts.Stage) || opts.Run == nil || *opts.Run < 0) ||
		opts.InvocationID != "" && (opts.Stage != "" || opts.Run != nil) {
		return nil, invalidPluginRead("provide id and either invocation_id or stage and a nonnegative run")
	}
	if op == "runs.activity" && opts.Source != "" && opts.Source != "primary" {
		return nil, invalidPluginRead("activity is only available on the primary source")
	}
	info, err := d.pluginReadTicket(ctx, pluginReadTarget{ID: opts.ID, Source: opts.Source})
	if err != nil {
		return nil, err
	}
	for _, row := range pluginRunHistory(info.History) {
		if opts.InvocationID != "" && row.InvocationID != opts.InvocationID || opts.InvocationID == "" && (row.Stage != opts.Stage || row.Run != *opts.Run) {
			continue
		}
		switch op {
		case "runs.outputs":
			return row.Outputs, nil
		case "runs.activity":
			if row.Imported {
				return nil, web.ErrLogNotFound
			}
			return d.pluginActivity(opts.ID, row.Stage, row.Run)
		default:
			return row, nil
		}
	}
	if op == "runs.activity" && opts.InvocationID == "" {
		snapshot, err := d.snapshotStageRun(opts.ID, opts.Stage, *opts.Run)
		if err != nil {
			return nil, err
		}
		if snapshot.liveMatch {
			return d.pluginActivity(opts.ID, opts.Stage, *opts.Run)
		}
	}
	return nil, &pluginwire.ResourceError{Code: "not_found", Message: "run not found"}
}

func (d *Daemon) pluginActivity(id, stage string, run int) (pluginwire.ActivityInfo, error) {
	if !session.SafeStage(stage) {
		return pluginwire.ActivityInfo{}, invalidPluginRead("invalid stage")
	}
	activity, err := d.GetActivity(web.ActivityQuery{ID: id, Stage: stage, Run: run, LogTailBytes: 1})
	if err != nil {
		return pluginwire.ActivityInfo{}, err
	}
	return pluginActivityInfo(activity), nil
}

func pluginWorkflowInfo(op string, info web.TicketInfo) any {
	g := info.GraphExecution
	release := (*pluginwire.PluginReleaseInfo)(info.PluginRelease)
	switch op {
	case "workflows.waits":
		out := pluginwire.WorkflowWaits{ID: info.ID, Source: info.Source, Revision: info.Revision, PluginRelease: release}
		if g != nil {
			out.ExecutionID, out.Wait, out.WaitHistory = g.ExecutionID, pluginWaitInfo(g.Wait), pluginWaitHistory(g.WaitHistory)
		}
		return out
	case "workflows.history":
		out := pluginwire.WorkflowHistory{ID: info.ID, Source: info.Source, Revision: info.Revision, PluginRelease: release}
		if g == nil {
			return out
		}
		out.ExecutionID, out.Transitions, out.Overrides = g.ExecutionID, pluginTransitions(g.Transitions), pluginOverrides(g.Overrides)
		if g.PreviousExecutions != nil {
			out.PreviousExecutions = make([]pluginwire.GraphEvidence, len(g.PreviousExecutions))
		}
		for i, p := range g.PreviousExecutions {
			out.PreviousExecutions[i] = pluginwire.GraphEvidence{
				ExecutionID: p.ExecutionID, DefinitionFingerprint: p.DefinitionFingerprint, StartNode: p.StartNode,
				NodeTemplates: p.NodeTemplates, LoopLimits: p.LoopLimits, LoopCounts: p.LoopCounts,
				Transitions: pluginTransitions(p.Transitions), Overrides: pluginOverrides(p.Overrides),
				Wait: pluginWaitInfo(p.Wait), WakeCount: p.WakeCount, WaitHistory: pluginWaitHistory(p.WaitHistory), Continuation: p.Continuation,
			}
		}
		return out
	default:
		out := pluginwire.WorkflowInfo{ID: info.ID, Source: info.Source, Revision: info.Revision, PluginRelease: release}
		if g != nil {
			out.ExecutionID, out.GraphExecution = g.ExecutionID, new(pluginGraphExecution(g))
		}
		return out
	}
}

func (d *Daemon) pluginListConfig(op string) (any, error) {
	switch op {
	case "projects.list":
		// The web config can infer a repository from the project key. Plugins
		// need the explicit mapping and opt-in from the same config snapshot.
		projects := d.config().Projects
		rows := make([]pluginwire.ProjectInfo, 0, len(projects))
		for _, name := range slices.Sorted(maps.Keys(projects)) {
			p := projects[name]
			rows = append(rows, pluginwire.ProjectInfo{
				Name: name, Path: p.Path, ResolvedPath: config.NormalizeRepoPath(p.Path),
				GitHubRepo: p.GitHubRepo, ReviewEvidence: p.ReviewEvidence,
				Pipeline: p.Pipeline, EpicChildPipeline: p.EpicChildPipeline, Agent: p.Agent,
				BranchPrefix: p.BranchPrefix, NotifyChannels: p.NotifyChannels, Notify: p.Notify,
			})
		}
		return rows, nil
	case "agents.list":
		agents := d.GetConfig().AgentInfos
		rows := make([]pluginwire.AgentInfo, len(agents))
		for i, a := range agents {
			rows[i] = pluginwire.AgentInfo(a)
		}
		return rows, nil
	case "pipelines.list":
		pipelines := d.GetConfig().PipelineInfos
		rows := make([]pluginwire.PipelineInfo, len(pipelines))
		for i, p := range pipelines {
			rows[i] = pluginPipelineInfo(p)
		}
		return rows, nil
	default:
		defs, err := d.ListAutomations()
		rows := make([]pluginwire.AutomationInfo, len(defs))
		for i, def := range defs {
			rows[i] = pluginAutomationInfo(def)
		}
		return rows, err
	}
}

func pluginAutomationInfo(def automation.Definition) pluginwire.AutomationInfo {
	row := pluginwire.AutomationInfo{Source: "primary", ID: def.ID, Key: def.Key, Name: def.Name, Revision: strconv.FormatUint(def.Revision, 10),
		Project: def.Project, Agent: def.Agent, Enabled: def.Enabled, Running: def.Running, Schedule: def.Schedule, Timezone: def.Timezone, Next: def.Next}
	if def.CurrentRun != nil {
		row.CurrentRun = new(pluginRunInfo(*def.CurrentRun))
	}
	if def.LastRun != nil {
		row.LastRun = new(pluginRunInfo(*def.LastRun))
	}
	return row
}

func pluginRunInfo(run automation.Run) pluginwire.AutomationRun {
	return pluginwire.AutomationRun{Source: "primary", AutomationID: run.AutomationID, N: run.N, Revision: strconv.FormatUint(run.Revision, 10),
		InvocationID: run.InvocationID, Phase: run.Phase, Outcome: run.Outcome, Trigger: run.Trigger, AcceptedAt: run.AcceptedAt,
		StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, ExitCode: run.ExitCode, Cost: run.Cost}
}
