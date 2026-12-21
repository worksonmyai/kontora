package daemon

import (
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// Run history and graph state have separate grants in API 2. A new web field
// must not become visible to plugins just because the board needs it.
func pluginTicketInfo(t web.TicketInfo) pluginwire.TicketInfo {
	row := pluginwire.TicketInfo{
		ID: t.ID, Source: t.Source, Revision: t.Revision, Title: t.Title, Status: t.Status,
		ExecutionActive: t.ExecutionActive, Kontora: t.Kontora, Stage: t.Stage, Pipeline: t.Pipeline,
		Template: t.Template, Inputs: t.Inputs, FollowUp: t.FollowUp, FollowUpLinkMissing: t.FollowUpLinkMissing,
		EpicChild: t.EpicChild, Path: t.Path, Project: t.Project, Agent: t.Agent, AgentOverride: t.AgentOverride,
		Attempt: t.Attempt, InvocationID: t.InvocationID, CreatedAt: t.CreatedAt, StartedAt: t.StartedAt,
		FinishedAt: t.FinishedAt, UpdatedAt: t.UpdatedAt, Branch: t.Branch, BaseBranch: t.BaseBranch,
		AutoBranch: t.AutoBranch, MergeState: t.MergeState, MergeTarget: t.MergeTarget, MergeViaEpic: t.MergeViaEpic,
		ClaimedBy: t.ClaimedBy, ScheduledAt: t.ScheduledAt, CanAnnotate: t.CanAnnotate, LaunchDelay: t.LaunchDelay,
		WaitingForInput: t.WaitingForInput, WaitingSince: t.WaitingSince, WaitingTool: t.WaitingTool, WaitingQuestion: t.WaitingQuestion,
		WorkflowCardProgress: (*pluginwire.WorkflowCardProgress)(t.WorkflowCardProgress),
		Supervisor:           (*pluginwire.SupervisorInfo)(t.Supervisor), Stages: t.Stages, OutputsRevision: t.OutputsRevision,
		Body: t.Body, BodyHash: t.BodyHash, EditRevision: t.EditRevision, ReviewRevision: t.ReviewRevision,
		Description: t.Description, DescriptionTail: t.DescriptionTail, Summary: t.Summary, FinalSummary: t.FinalSummary,
		DocumentDeferred: t.DocumentDeferred, NoteCount: t.NoteCount, ArchivedFrom: t.ArchivedFrom,
		ArchivedAt: t.ArchivedAt, ArchivedBy: t.ArchivedBy, ArchiveNote: t.ArchiveNote,
		Notify: t.Notify, NotifyChannels: t.NotifyChannels, Ready: t.Ready, Blockers: t.Blockers,
		Deps: pluginTicketRefs(t.Deps), Links: pluginTicketRefs(t.Links), Parent: (*pluginwire.TicketRef)(t.Parent),
		Blocks: pluginTicketRefs(t.Blocks), Kind: t.Kind, EpicExecution: t.EpicExecution, ChildOrder: t.ChildOrder,
	}
	if t.Source == "primary" {
		row.CanEdit, row.CanControl, row.CanClaim = t.CanEdit, t.CanControl, t.CanClaim
		row.MoveStatuses, row.RefusalReason, row.ClaimWarnings = t.MoveStatuses, t.RefusalReason, t.ClaimWarnings
	}
	for _, child := range t.Children {
		row.Children = append(row.Children, pluginwire.TicketChild(child))
	}
	for _, n := range t.Notes {
		note := pluginwire.NoteInfo{ID: n.ID, At: n.At, Author: n.Author, AuthorKind: n.AuthorKind,
			ParentID: n.ParentID, Edited: n.Edited, Text: n.Text}
		for _, r := range n.Reactions {
			note.Reactions = append(note.Reactions, pluginwire.ReactionInfo(r))
		}
		row.Notes = append(row.Notes, note)
	}
	for _, a := range t.BotActions {
		action := pluginwire.BotTicketAction{BotID: a.BotID, Name: a.Name, ID: a.ID, Action: a.Action, Digest: a.Digest,
			Source: pluginwire.BotActionSource(a.Source), Outcome: a.Outcome, TicketID: a.TicketID, At: a.At}
		if len(a.Result) != 0 {
			action.Result = a.Result
		}
		row.BotActions = append(row.BotActions, action)
	}
	return row
}

// Only get and query can opt into fields. Their snapshots already contain
// just the selected keys, never all the values consulted by the filter.
func pluginTicketRead(t web.TicketInfo, selected bool) pluginwire.TicketInfo {
	row := pluginTicketInfo(t)
	if selected && t.Source == "primary" {
		row.Fields, row.FieldRevision, row.SchemaRevision = t.Fields, t.FieldRevision, t.SchemaRevision
	}
	return row
}

func pluginTicketRefs(refs []web.TicketRef) []pluginwire.TicketRef {
	rows := make([]pluginwire.TicketRef, len(refs))
	for i, ref := range refs {
		rows[i] = pluginwire.TicketRef(ref)
	}
	return rows
}

func pluginRunHistory(history []web.HistoryInfo) []pluginwire.RunInfo {
	rows := make([]pluginwire.RunInfo, len(history))
	// Older tickets stored zero for every run. GetActivity and GetTicketCost count stage occurrences.
	counts := make(map[string]int)
	for i, r := range history {
		rows[i] = pluginwire.RunInfo{
			Verdict: r.Verdict, NextStep: r.NextStep, Outputs: r.Outputs, Continuation: r.Continuation,
			WorkflowExecutionID: r.WorkflowExecutionID, NodeVisitID: r.NodeVisitID, DefinitionFingerprint: r.DefinitionFingerprint,
			Template: r.Template, VisitAttempt: r.VisitAttempt, Imported: r.Imported, RunOutcome: r.RunOutcome,
			OutcomeReason: r.OutcomeReason, InvocationID: r.InvocationID, Stage: r.Stage, Agent: r.Agent,
			Model: r.Model, Effort: r.Effort, ExitCode: r.ExitCode, Run: counts[r.Stage], StartedAt: r.StartedAt,
			CompletedAt: r.CompletedAt, Summary: r.Summary, Kind: r.Kind, SessionReused: r.SessionReused, Action: r.Action,
		}
		counts[r.Stage]++
	}
	return rows
}

func pluginTicketCost(c web.TicketCostInfo) pluginwire.TicketCostInfo {
	out := pluginwire.TicketCostInfo{ID: c.ID, CostUSD: c.CostUSD, PricedRuns: c.PricedRuns, TrackedRuns: c.TrackedRuns,
		Stages: make([]pluginwire.StageCost, len(c.Stages)), Runs: make([]pluginwire.RunCost, len(c.Runs))}
	for i, stage := range c.Stages {
		out.Stages[i] = pluginwire.StageCost(stage)
	}
	for i, run := range c.Runs {
		out.Runs[i] = pluginwire.RunCost(run)
	}
	return out
}

// Logs, tool arguments and responses can contain credentials. Expose timing and usage only.
func pluginActivityInfo(a web.ActivityInfo) pluginwire.ActivityInfo {
	out := pluginwire.ActivityInfo{Source: a.Source, Stage: a.Stage, Run: a.Run, Stale: a.Stale, Live: a.Live,
		Offset: a.Offset, PriorReads: a.PriorReads, DeferredResults: a.DeferredResults, StepStart: a.StepStart,
		ContentStart: a.ContentStart, ContentSize: a.ContentSize, ContentTruncated: a.ContentTruncated}
	t := a.Tape
	if t == nil {
		return out
	}
	out.Tape = &pluginwire.ActivityTape{Version: t.Version, Agent: t.Agent, Model: t.Model, Totals: pluginwire.TokenUsage(t.Totals),
		UsageRevision: t.UsageRevision, Partial: t.Partial, Truncated: t.Truncated, Events: make([]pluginwire.ActivityEvent, len(t.Events))}
	if len(t.ModelUsage) != 0 {
		out.Tape.ModelUsage = make(map[string]pluginwire.TokenUsage, len(t.ModelUsage))
		for model, usage := range t.ModelUsage {
			out.Tape.ModelUsage[model] = pluginwire.TokenUsage(usage)
		}
	}
	for i, e := range t.Events {
		out.Tape.Events[i] = pluginwire.ActivityEvent{Time: e.Time, Kind: e.Kind, Tool: e.Tool, Model: e.Model,
			ResultState: e.ResultState, IsError: e.IsError, Usage: (*pluginwire.TokenUsage)(e.Usage)}
	}
	return out
}

func pluginGraphExecution(g *web.GraphExecutionInfo) pluginwire.GraphExecution {
	out := pluginwire.GraphExecution{
		Version: g.Version, ExecutionID: g.ExecutionID, Revision: g.Revision, DefinitionFingerprint: g.DefinitionFingerprint,
		StartNode: g.StartNode, CurrentNode: g.CurrentNode, CurrentTemplate: g.CurrentTemplate, VisitID: g.VisitID,
		Visit: g.Visit, LastResult: (*pluginwire.GraphResult)(g.LastResult), SelectedEdges: pluginTransitions(g.SelectedEdges),
		Wait: pluginWaitInfo(g.Wait), WakeCount: g.WakeCount, Continuation: g.Continuation,
		WaitAuthority: g.WaitAuthority, AtEnd: g.AtEnd,
	}
	if g.HasAttempt() {
		out.Attempt = new(g.Attempt)
	}
	for _, loop := range g.Loops {
		out.Loops = append(out.Loops, pluginwire.GraphLoop(loop))
	}
	return out
}

func pluginTransitions(edges []ticket.GraphTransition) []pluginwire.GraphTransition {
	if edges == nil {
		return nil
	}
	rows := make([]pluginwire.GraphTransition, len(edges))
	for i, e := range edges {
		rows[i] = pluginwire.GraphTransition{From: e.From, Port: e.Port, To: e.To, LoopCount: e.LoopCount,
			Revision: e.Revision, EvaluationID: e.EvaluationID, Outputs: e.Outputs}
	}
	return rows
}

func pluginOverrides(overrides []ticket.GraphOverride) []pluginwire.GraphOverride {
	if overrides == nil {
		return nil
	}
	rows := make([]pluginwire.GraphOverride, len(overrides))
	for i, o := range overrides {
		rows[i] = pluginwire.GraphOverride(o)
	}
	return rows
}

func pluginWaitInfo(w *ticket.WorkflowWait) *pluginwire.WorkflowWait {
	if w == nil {
		return nil
	}
	out := &pluginwire.WorkflowWait{
		ID: w.ID, Kind: w.Kind, Phase: w.Phase, ExecutionID: w.ExecutionID, NodeID: w.NodeID, VisitID: w.VisitID,
		InvocationID: w.InvocationID, RequestedAt: w.RequestedAt, Until: w.Until, Deadline: w.Deadline, NextPoll: w.NextPoll,
		Poll: int64(w.Poll), PollID: w.PollID, PollCount: w.PollCount, ProbeSummary: w.ProbeSummary,
		OutputTruncated: w.OutputTruncated, Next: w.Next, Worktree: w.Worktree, Repository: w.Repository,
		Branch: w.Branch, RequiredCommit: w.RequiredCommit, Environment: w.Environment, Disarmed: w.Disarmed,
		Receipt: (*pluginwire.WorkflowReceipt)(w.Receipt), DeliveryCommitRequired: w.DeliveryCommitRequired,
	}
	if in := w.Inputs; in != nil {
		out.Inputs = &pluginwire.WorkflowInputs{Bindings: in.Bindings, DeliveryRepository: in.DeliveryRepository,
			Commit: in.Commit, Repository: in.Repository, Worktree: in.Worktree, Branch: in.Branch,
			Producer: (*pluginwire.GraphResult)(in.Producer)}
	}
	return out
}

func pluginWaitHistory(history []ticket.WorkflowWait) []pluginwire.WorkflowWait {
	rows := make([]pluginwire.WorkflowWait, len(history))
	for i := range history {
		rows[i] = *pluginWaitInfo(&history[i])
	}
	return rows
}

func pluginPipelineInfo(p web.PipelineInfo) pluginwire.PipelineInfo {
	out := pluginwire.PipelineInfo{Name: p.Name, Stages: p.Stages, StageAgents: p.StageAgents,
		MaxRetries: p.MaxRetries, DefaultAgent: p.DefaultAgent, Pushes: p.Pushes}
	g := p.GraphDefinition
	if g == nil {
		return out
	}
	out.GraphDefinition = &pluginwire.GraphDefinition{Version: g.Version, Entry: g.Entry,
		Nodes: make([]pluginwire.GraphNode, len(g.Nodes)), Edges: make([]pluginwire.GraphEdge, len(g.Edges))}
	for i, n := range g.Nodes {
		out.GraphDefinition.Nodes[i] = pluginwire.GraphNode{ID: n.ID, Type: n.Type, Template: n.Template, Agent: n.Agent,
			Verdicts: n.Verdicts, Timeout: n.Timeout, Max: n.Max, Status: n.Status, Wake: (*pluginwire.GraphWake)(n.Wake),
			Mode: n.Mode, Poll: n.Poll, Environment: n.Environment, Handoff: n.Handoff, FinalOutcome: n.FinalOutcome}
	}
	for i, edge := range g.Edges {
		out.GraphDefinition.Edges[i] = pluginwire.GraphEdge{From: pluginwire.GraphPort(edge.From), To: edge.To}
	}
	return out
}
