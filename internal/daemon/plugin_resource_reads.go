package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/logfmt"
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

type pluginReadTarget struct {
	ID     string `json:"id"`
	Source string `json:"source,omitempty"`
}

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
	case "tickets.query":
		return d.pluginQueryTickets(ctx, input)
	case "tickets.list":
		var options struct {
			IncludeHidden bool `json:"include_hidden"`
		}
		if err := decodePluginRead(input, &options); err != nil {
			return nil, err
		}
		return d.pluginListTickets(ctx, options.IncludeHidden)
	case "runs.get", "runs.outputs", "runs.activity":
		return d.pluginReadRun(ctx, op, input)
	case "projects.list", "pipelines.list", "agents.list", "automations.list":
		var options struct {
			Source string `json:"source"`
		}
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
			return d.GetTicketCost(target.ID)
		case "automations.get":
			def, err := d.GetAutomation(target.ID)
			return pluginAutomationInfo(def), err
		default:
			runs, err := d.AutomationRuns(target.ID)
			rows := make([]pluginAutomationRun, len(runs))
			for i, run := range runs {
				rows[i] = pluginRunInfo(run)
			}
			return rows, err
		}
	case "tickets.get", "runs.list", "workflows.get", "workflows.waits", "workflows.history":
		info, err := d.pluginReadTicket(ctx, target)
		if err != nil {
			return nil, err
		}
		switch op {
		case "tickets.get":
			return pluginTicketInfo(info), nil
		case "runs.list":
			return pluginRunHistory(info.History), nil
		default:
			return pluginWorkflowInfo(op, info), nil
		}
	default:
		return nil, invalidPluginRead("unknown resource operation")
	}
}

func (d *Daemon) pluginReadTicket(ctx context.Context, target pluginReadTarget) (web.TicketInfo, error) {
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
	info.Source, info.Revision = "primary", pluginTicketRevision(ts.ticket)
	if info.Revision == "" {
		return web.TicketInfo{}, errors.New("cannot compute ticket revision")
	}
	return info, nil
}

// Run history and graph state have separate grants in API 2.
func pluginTicketInfo(info web.TicketInfo) web.TicketInfo {
	info.GraphDefinition, info.GraphExecution, info.PluginRelease = nil, nil, nil
	info.History, info.ActionRun, info.RunPreview = nil, nil, nil
	info.LastLog, info.LastError, info.PauseHint = "", "", ""
	if info.Source != "primary" {
		info.CanClaim, info.CanEdit, info.CanControl = false, false, false
		info.ClaimWarnings, info.MoveStatuses, info.RefusalReason = nil, nil, ""
	}
	return info
}

func (d *Daemon) pluginListTickets(ctx context.Context, includeHidden bool) ([]web.TicketInfo, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	cfg := d.config()
	rows := make([]web.TicketInfo, 0, len(d.tickets))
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

func (d *Daemon) pluginTicketRows(ctx context.Context, rows []web.TicketInfo) ([]web.TicketInfo, error) {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	cfg := d.config()
	for i, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if row.Source == "" || row.Source == "primary" {
			ts := d.tickets[row.ID]
			if ts == nil || string(ts.ticket.Status) != row.Status {
				return nil, &pluginwire.ResourceError{Code: "conflict", Message: "ticket list changed; restart from the first page"}
			}
			// Never pair an earlier projection with a later revision.
			row = d.primaryBoardInfo(cfg, ts)
			row.CanEdit = row.CanControl
			row.Source, row.Revision = "primary", pluginTicketRevision(ts.ticket)
		}
		if row.Revision == "" {
			return nil, errors.New("cannot compute ticket revision")
		}
		rows[i] = pluginTicketInfo(row)
	}
	return rows, nil
}

func (d *Daemon) pluginQueryTickets(ctx context.Context, input json.RawMessage) (any, error) {
	var opts struct {
		Source  string   `json:"source"`
		Text    string   `json:"text"`
		Column  string   `json:"column"`
		Project string   `json:"project"`
		Agent   string   `json:"agent"`
		Epic    string   `json:"epic"`
		Flags   []string `json:"flags"`
		Limit   int      `json:"limit"`
		Cursor  string   `json:"cursor"`
	}
	opts.Limit = 50
	if err := decodePluginRead(input, &opts); err != nil {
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
		Project: exact(opts.Project), Agent: exact(opts.Agent), Epic: exact(opts.Epic), Flags: opts.Flags,
		Windows: []web.BoardWindow{{Column: ":results", Limit: opts.Limit, Continue: opts.Cursor}}}
	if err := q.Validate(); err != nil {
		return nil, invalidPluginRead(err.Error())
	}
	res := d.QueryBoard(ctx, q)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if res.Stale || len(res.Windows) != 1 {
		return nil, &pluginwire.ResourceError{Code: "conflict", Message: "board results changed; restart from the first page"}
	}
	page := res.Windows[0]
	rows, err := d.pluginTicketRows(ctx, page.Tickets)
	if err != nil {
		return nil, err
	}
	return struct {
		Tickets []web.TicketInfo `json:"tickets"`
		Total   int              `json:"total"`
		Cursor  string           `json:"cursor,omitempty"`
	}{rows, page.Total, page.Continue}, nil
}

func pluginRunHistory(history []web.HistoryInfo) []web.HistoryInfo {
	rows := make([]web.HistoryInfo, len(history))
	// Older tickets stored zero for every run. GetActivity and GetTicketCost count stage occurrences.
	counts := make(map[string]int)
	for i, row := range history {
		row.Run = counts[row.Stage]
		counts[row.Stage]++
		row.Wait, row.Wake, row.Captures = nil, nil, nil
		rows[i] = row
	}
	return rows
}

func (d *Daemon) pluginReadRun(ctx context.Context, op string, input json.RawMessage) (any, error) {
	var opts struct {
		pluginReadTarget
		Stage        string `json:"stage"`
		Run          *int   `json:"run"`
		InvocationID string `json:"invocation_id"`
	}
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
	info, err := d.pluginReadTicket(ctx, opts.pluginReadTarget)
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

func (d *Daemon) pluginActivity(id, stage string, run int) (web.ActivityInfo, error) {
	if !session.SafeStage(stage) {
		return web.ActivityInfo{}, invalidPluginRead("invalid stage")
	}
	activity, err := d.GetActivity(web.ActivityQuery{ID: id, Stage: stage, Run: run, LogTailBytes: 1})
	if err != nil {
		return web.ActivityInfo{}, err
	}
	// Logs, tool arguments and responses can contain credentials. Expose timing and usage only.
	activity.Content = ""
	if activity.Tape != nil {
		tape := *activity.Tape
		tape.Events = make([]logfmt.Event, len(activity.Tape.Events))
		for i, e := range activity.Tape.Events {
			tape.Events[i] = logfmt.Event{Time: e.Time, Kind: e.Kind, Tool: e.Tool, Model: e.Model, ResultState: e.ResultState, IsError: e.IsError, Usage: e.Usage}
		}
		activity.Tape = &tape
	}
	return activity, nil
}

func pluginWorkflowInfo(op string, info web.TicketInfo) any {
	result := map[string]any{"id": info.ID, "source": info.Source, "revision": info.Revision}
	if info.PluginRelease != nil {
		result["plugin_release"] = info.PluginRelease
	}
	if info.GraphExecution == nil {
		return result
	}
	g := *info.GraphExecution
	g.Wait = pluginWaitInfo(g.Wait)
	g.Wake = nil
	result["execution_id"] = g.ExecutionID
	switch op {
	case "workflows.waits":
		result["wait"] = g.Wait
		result["wait_history"] = pluginWaitHistory(g.WaitHistory)
	case "workflows.history":
		previous := slices.Clone(g.PreviousExecutions)
		for i := range previous {
			p := &previous[i]
			p.Wait, p.Wake = pluginWaitInfo(p.Wait), nil
			p.WaitHistory = pluginWaitHistory(p.WaitHistory)
		}
		result["transitions"] = g.Transitions
		result["overrides"] = g.Overrides
		result["previous_executions"] = previous
	default:
		g.Transitions, g.Overrides, g.PreviousExecutions, g.WaitHistory = nil, nil, nil, nil
		result["graph_execution"] = g
	}
	return result
}

func pluginWaitInfo(w *ticket.WorkflowWait) *ticket.WorkflowWait {
	if w == nil {
		return nil
	}
	out := w.Clone()
	out.Command, out.LogPath, out.Output, out.ProbeError = "", "", "", ""
	if out.Inputs != nil {
		out.Inputs.Outputs = nil
	}
	return out
}

func pluginWaitHistory(history []ticket.WorkflowWait) []ticket.WorkflowWait {
	rows := make([]ticket.WorkflowWait, len(history))
	for i := range history {
		rows[i] = *pluginWaitInfo(&history[i])
	}
	return rows
}

func (d *Daemon) pluginListConfig(op string) (any, error) {
	switch op {
	case "projects.list":
		return d.GetConfig().Projects, nil
	case "agents.list":
		return d.GetConfig().AgentInfos, nil
	case "pipelines.list":
		rows := d.GetConfig().PipelineInfos
		for i := range rows {
			rows[i].Inputs = nil
			if g := rows[i].GraphDefinition; g != nil {
				for j := range g.Nodes {
					n := &g.Nodes[j]
					n.Command, n.With, n.When = "", nil, nil
				}
			}
		}
		return rows, nil
	default:
		defs, err := d.ListAutomations()
		rows := make([]pluginAutomation, len(defs))
		for i, def := range defs {
			rows[i] = pluginAutomationInfo(def)
		}
		return rows, err
	}
}

type pluginAutomation struct {
	Source     string               `json:"source"`
	ID         string               `json:"id"`
	Key        string               `json:"key"`
	Name       string               `json:"name"`
	Revision   string               `json:"revision"`
	Project    string               `json:"project"`
	Agent      string               `json:"agent"`
	Enabled    bool                 `json:"enabled"`
	Running    bool                 `json:"running"`
	Schedule   string               `json:"schedule"`
	Timezone   string               `json:"timezone"`
	Next       time.Time            `json:"next,omitzero"`
	CurrentRun *pluginAutomationRun `json:"current_run,omitempty"`
	LastRun    *pluginAutomationRun `json:"last_run,omitempty"`
}

func pluginAutomationInfo(def automation.Definition) pluginAutomation {
	row := pluginAutomation{Source: "primary", ID: def.ID, Key: def.Key, Name: def.Name, Revision: strconv.FormatUint(def.Revision, 10),
		Project: def.Project, Agent: def.Agent, Enabled: def.Enabled, Running: def.Running, Schedule: def.Schedule, Timezone: def.Timezone, Next: def.Next}
	if def.CurrentRun != nil {
		row.CurrentRun = new(pluginRunInfo(*def.CurrentRun))
	}
	if def.LastRun != nil {
		row.LastRun = new(pluginRunInfo(*def.LastRun))
	}
	return row
}

type pluginAutomationRun struct {
	Source       string    `json:"source"`
	AutomationID string    `json:"automation_id"`
	N            uint64    `json:"n"`
	Revision     string    `json:"revision"`
	InvocationID string    `json:"invocation_id"`
	Phase        string    `json:"phase"`
	Outcome      string    `json:"outcome"`
	Trigger      string    `json:"trigger"`
	AcceptedAt   time.Time `json:"accepted_at"`
	StartedAt    time.Time `json:"started_at,omitzero"`
	CompletedAt  time.Time `json:"completed_at,omitzero"`
	ExitCode     *int      `json:"exit_code,omitempty"`
	Cost         *string   `json:"cost,omitempty"`
}

func pluginRunInfo(run automation.Run) pluginAutomationRun {
	return pluginAutomationRun{Source: "primary", AutomationID: run.AutomationID, N: run.N, Revision: strconv.FormatUint(run.Revision, 10),
		InvocationID: run.InvocationID, Phase: run.Phase, Outcome: run.Outcome, Trigger: run.Trigger, AcceptedAt: run.AcceptedAt,
		StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, ExitCode: run.ExitCode, Cost: run.Cost}
}
