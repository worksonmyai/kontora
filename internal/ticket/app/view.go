package app

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// View is the domain-level projection of a ticket.
// Adapters (HTTP handlers, TUI renderers) convert from this.
type View struct {
	Managed *ticket.ManagedOwnership
	// OwnershipAllowsMutation is false even for an empty or null managed marker.
	OwnershipAllowsMutation bool

	ID              string
	Title           string
	Status          string
	ExecutionActive bool
	Kontora         bool
	Stage           string
	Pipeline        string
	Template        string
	Inputs          ticket.InputValues
	FollowUp        *ticket.FollowUp
	ActionRun       *ticket.ActionRun
	Path            string
	Agent           string
	AgentOverride   bool
	SavedAgent      string
	Attempt         int
	InvocationID    string
	CreatedAt       *time.Time
	StartedAt       *time.Time
	CompletedAt     *time.Time
	// FinishedAt is when the ticket last stopped running, derived from the
	// history. Unlike the file mtime it does not move when the markdown is
	// edited. See FinishedAt for the precedence rule.
	FinishedAt *time.Time
	Branch     string
	BaseBranch string
	ClaimedBy  string
	// ScheduledAt is the raw scheduled_at frontmatter value, so a malformed
	// hand edit is shown rather than hidden. It is a board field, not a
	// detail-only one: an Open card renders it.
	ScheduledAt     string
	GraphDefinition *GraphDefinitionView
	GraphExecution  *GraphExecutionView
	Stages          []string
	History         []HistoryView
	Body            string
	Description     *string
	DescriptionTail *string
	LastError       string
	LastLog         string
	Summary         string
	// FinalSummary is the ticket-level outcome, not the latest run's summary.
	FinalSummary string
	// Notify and NotifyChannels are the ticket's own notification fields as
	// written in the frontmatter: which statuses ask to be told about, and
	// where. Neither is resolved here — an empty NotifyChannels means the
	// ticket defers to its project and the global default, which is a
	// different thing from naming none.
	Notify         []string
	NotifyChannels []string
	// Deps, Links and Parent are the relation ids as written in the frontmatter.
	// They are ids only: resolving one to a title needs the whole store, which
	// this projection does not see.
	Deps   []string
	Links  []string
	Parent string
	// Kind is the ticket's kind field, empty for ordinary work and "epic" for
	// a ticket that groups others. Children is the epic's manual child order.
	Kind          string
	EpicExecution string
	Children      []string
	// The archive stamp, all empty unless Status is archived. ArchivedFrom is
	// the closed status the ticket held before it was archived.
	ArchivedFrom string
	ArchivedAt   *time.Time
	ArchivedBy   string
	ArchiveNote  string
}

// FinishedAt is when a ticket last stopped running: the completed_at of the
// newest history entry that carries one, and the frontmatter completed_at when
// no run recorded a finish. It is nil for a ticket that never ran.
//
// The board orders HUMAN REVIEW by it. The file mtime cannot do that job: a
// note, a status change or a `ticket link` bumps the mtime, and the card would
// jump to the top of the column without anything having run.
func FinishedAt(t *ticket.Ticket) *time.Time {
	for _, h := range slices.Backward(t.History) {
		if h.CompletedAt != nil {
			return h.CompletedAt
		}
	}
	return t.CompletedAt
}

// HistoryView is a single history entry in a View.
type HistoryView struct {
	WorkflowExecutionID   string
	NodeVisitID           string
	DefinitionFingerprint string
	Template              string
	VisitAttempt          int
	Imported              bool
	Verdict               string
	NextStep              string
	Wake                  *ticket.WakeContext
	Wait                  *ticket.WorkflowWait
	Outputs               *runoutput.Outputs
	Captures              []runoutput.Capture
	Review                *ticket.ReviewEvidence
	Continuation          bool
	RunOutcome            string
	OutcomeReason         string
	InvocationID          string
	Stage                 string
	Agent                 string
	Model                 string
	Effort                string
	ExitCode              int
	Run                   int
	StartedAt             *time.Time
	CompletedAt           *time.Time
	Summary               string
	Kind                  string
	SessionReused         bool
	Action                *ticket.ActionHistory
}

// GraphDefinitionView describes topology, not an execution order.
type GraphDefinitionView struct {
	Version int             `json:"version"`
	Entry   string          `json:"entry"`
	Nodes   []GraphNodeView `json:"nodes"`
	Edges   []GraphEdgeView `json:"edges"`
}

type GraphNodeView struct {
	ID           string              `json:"id"`
	Type         string              `json:"type"`
	Template     string              `json:"template,omitempty"`
	Title        string              `json:"title,omitempty"`
	Style        string              `json:"style,omitempty"`
	Runtime      string              `json:"runtime,omitempty"`
	Format       string              `json:"format,omitempty"`
	Agent        string              `json:"agent,omitempty"`
	AgentSource  string              `json:"agent_source,omitempty"`
	Verdicts     []string            `json:"verdicts,omitempty"`
	Command      string              `json:"command,omitempty"`
	Timeout      string              `json:"timeout,omitempty"`
	When         *GraphConditionView `json:"when,omitempty"`
	Max          int                 `json:"max,omitempty"`
	Status       string              `json:"status,omitempty"`
	Wake         *GraphWakeView      `json:"wake,omitempty"`
	Mode         string              `json:"mode,omitempty"`
	Poll         string              `json:"poll,omitempty"`
	With         json.RawMessage     `json:"with,omitempty"`
	Environment  string              `json:"environment,omitempty"`
	Handoff      string              `json:"handoff,omitempty"`
	FinalOutcome bool                `json:"final_outcome,omitempty"`
}

func (n GraphNodeView) Executable() bool {
	return (config.WorkflowNode{Type: n.Type}).Executable()
}

type GraphWakeView struct {
	Max          int    `json:"max"`
	CheckTimeout string `json:"check_timeout"`
}

type GraphConditionView struct {
	Field     string `json:"field"`
	Equals    any    `json:"equals,omitempty"`
	NotEquals any    `json:"not_equals,omitempty"`
	In        []any  `json:"in,omitempty"`
}

type GraphEdgeView struct {
	From GraphPortView `json:"from"`
	To   string        `json:"to"`
}

type GraphPortView struct {
	Node string `json:"node"`
	Port string `json:"port"`
}

type GraphLoopView struct {
	NodeID string `json:"node_id"`
	Used   int    `json:"used"`
	// Older executions can lack saved loop limits. Zero means unknown.
	Max       int  `json:"max,omitempty"`
	Exhausted bool `json:"exhausted"`
}

type GraphExecutionView struct {
	Version               int                      `json:"version"`
	ExecutionID           string                   `json:"execution_id"`
	Revision              uint64                   `json:"revision"`
	DefinitionFingerprint string                   `json:"definition_fingerprint"`
	StartNode             string                   `json:"start_node,omitempty"`
	CurrentNode           string                   `json:"current_node"`
	CurrentTemplate       string                   `json:"current_template,omitempty"`
	VisitID               string                   `json:"visit_id,omitempty"`
	Visit                 uint64                   `json:"visit"`
	Attempt               int                      `json:"-"`
	LastResult            *ticket.GraphResult      `json:"last_result,omitempty"`
	WorkResult            *ticket.GraphResult      `json:"work_result,omitempty"`
	SelectedEdges         []ticket.GraphTransition `json:"selected_edges,omitempty"`
	Loops                 []GraphLoopView          `json:"loops,omitempty"`
	// Full traces are detail-only; selected edges contain one row per port.
	Wait               *ticket.WorkflowWait     `json:"wait,omitempty"`
	Wake               *ticket.WakeContext      `json:"wake,omitempty"`
	WakeCount          int                      `json:"wake_count,omitempty"`
	WaitHistory        []ticket.WorkflowWait    `json:"wait_history,omitempty"`
	Continuation       bool                     `json:"continuation,omitempty"`
	WaitAuthority      bool                     `json:"wait_authority"`
	AtEnd              bool                     `json:"at_end"`
	Transitions        []ticket.GraphTransition `json:"transitions,omitempty"`
	Overrides          []ticket.GraphOverride   `json:"overrides,omitempty"`
	PreviousExecutions []ticket.GraphEvidence   `json:"previous_executions,omitempty"`
	omitAttempt        bool
}

func (v GraphExecutionView) HasAttempt() bool { return !v.omitAttempt }

type graphExecutionJSON GraphExecutionView

type graphExecutionWire struct {
	*graphExecutionJSON
	Attempt *int `json:"attempt,omitempty"`
}

func (v GraphExecutionView) MarshalJSON() ([]byte, error) {
	wire := graphExecutionWire{graphExecutionJSON: (*graphExecutionJSON)(&v)}
	if v.HasAttempt() {
		wire.Attempt = &v.Attempt
	}
	return json.Marshal(wire)
}

func (v *GraphExecutionView) UnmarshalJSON(data []byte) error {
	wire := graphExecutionWire{graphExecutionJSON: (*graphExecutionJSON)(v)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	v.omitAttempt = wire.Attempt == nil
	v.Attempt = 0
	if wire.Attempt != nil {
		v.Attempt = *wire.Attempt
	}
	return nil
}

func BuildGraphDefinition(graph *config.WorkflowGraph) *GraphDefinitionView {
	return BuildGraphDefinitionWithCatalog(graph, nil)
}

// BuildGraphDefinitionWithCatalog masks plugin node settings unless the descriptor marks them public.
func BuildGraphDefinitionWithCatalog(graph *config.WorkflowGraph, catalog config.Catalog) *GraphDefinitionView {
	if graph == nil {
		return nil
	}
	v := &GraphDefinitionView{Version: graph.Version, Entry: graph.Entry,
		Nodes: make([]GraphNodeView, 0, len(graph.Nodes)), Edges: make([]GraphEdgeView, 0, len(graph.Edges))}
	for _, n := range graph.Nodes {
		node := GraphNodeView{ID: n.ID, Type: n.Type, Template: n.Stage, Agent: n.Agent,
			Verdicts: slices.Clone(n.Verdicts), Command: n.Command, Max: n.Max, Status: n.Status,
			Mode: n.Mode, Environment: n.Environment, Handoff: n.Handoff, FinalOutcome: n.FinalOutcome}
		if n.Type == "artifact" {
			// As with stage prompts, keep the authoring brief out of board data.
			node.Title, node.Template, node.AgentSource = n.ArtifactTitle(), n.Template, n.AgentSource
			node.Format = n.ArtifactFormat()
			node.Style, node.Runtime = n.Style, cmp.Or(n.Runtime, "auto")
		}
		if n.Type == "action" || (n.Type == "wait" && ticket.IsPluginWaitKind(n.Mode)) {
			node.With = projectPluginNodeSettings(n, catalog)
		}
		if n.Poll != nil {
			node.Poll = n.Poll.String()
		}
		if n.Wake != nil {
			node.Wake = &GraphWakeView{Max: n.Wake.Max, CheckTimeout: n.Wake.CheckTimeout.String()}
		}
		if n.Timeout.Duration != 0 {
			node.Timeout = n.Timeout.String()
		}
		if n.When != nil {
			node.When = &GraphConditionView{Field: n.When.Field, Equals: n.When.Equals,
				NotEquals: n.When.NotEquals, In: slices.Clone(n.When.In)}
		}
		v.Nodes = append(v.Nodes, node)
	}
	for _, e := range graph.Edges {
		v.Edges = append(v.Edges, GraphEdgeView{From: GraphPortView{Node: e.From.Node, Port: e.From.Port}, To: e.To})
	}
	return v
}

func projectPluginNodeSettings(node config.WorkflowNode, catalog config.Catalog) json.RawMessage {
	if len(node.With) == 0 {
		return nil
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(node.With, &values) != nil || values == nil {
		return nil
	}
	fields, _ := node.PluginFields(catalog)
	public := make(map[string]bool, len(fields))
	for _, field := range fields {
		public[field.Name] = !field.Sensitive
	}
	for name := range values {
		if !public[name] {
			values[name] = json.RawMessage(`"<redacted>"`)
		}
	}
	redacted, _ := json.Marshal(values)
	return redacted
}

// BuildView owns a clone, so projecting a schedule cannot alter the saved evidence.
func projectWait(w *ticket.WorkflowWait, active bool) *ticket.WorkflowWait {
	if w == nil {
		return nil
	}
	w.FrozenBindings = nil
	if ticket.IsPluginWaitKind(w.Kind) {
		if active {
			w.NextPoll = w.PluginNextPoll()
		} else {
			w.NextPoll = time.Time{}
		}
	}
	return w
}

func projectGraphHistory(edges []ticket.GraphTransition, waits []ticket.WorkflowWait) {
	for i := range edges {
		edges[i].PluginResult = nil
	}
	for i := range waits {
		projectWait(&waits[i], false)
	}
}

func buildGraphExecution(t *ticket.Ticket, detail bool, node config.WorkflowNode) *GraphExecutionView {
	s := t.GraphState
	if s == nil {
		return nil
	}
	wait, wake, lastResult := s.Wait, s.Wake, s.LastResult
	if !detail {
		wait, wake, lastResult = wait.Clone(), wake.Clone(), lastResult.Clone()
	}
	v := &GraphExecutionView{Version: s.Version, ExecutionID: s.ExecutionID, Revision: s.Revision,
		DefinitionFingerprint: s.DefinitionFingerprint, StartNode: s.StartNode, CurrentNode: t.Stage, CurrentTemplate: s.NodeTemplates[t.Stage], VisitID: s.VisitID,
		Visit: s.Visit, LastResult: lastResult, WorkResult: s.WorkResult.Clone(), omitAttempt: node.CommandCondition(),
		WaitAuthority: t.HasWorkflowWaitAuthority(), AtEnd: node.Type == "end",
		Wait: projectWait(wait, t.Status == ticket.StatusPaused), Wake: wake, WakeCount: s.WakeCount, Continuation: graphVisitContinuation(t)}
	if v.HasAttempt() {
		v.Attempt = graphVisitAttempt(t)
	}
	selected := make(map[GraphPortView]int)
	exhausted := make(map[string]bool)
	for _, edge := range s.Transitions {
		edge.PluginResult = nil
		key := GraphPortView{Node: edge.From, Port: edge.Port}
		if i, ok := selected[key]; ok {
			v.SelectedEdges[i] = edge
		} else {
			selected[key] = len(v.SelectedEdges)
			v.SelectedEdges = append(v.SelectedEdges, edge)
		}
		if edge.Port == "exhausted" {
			exhausted[edge.From] = true
		}
	}
	if v.CurrentTemplate == "" {
		for _, row := range slices.Backward(t.History) {
			if row.Kind == "" && row.WorkflowExecutionID == s.ExecutionID && row.NodeVisitID == s.VisitID &&
				row.DefinitionFingerprint == s.DefinitionFingerprint && row.Stage == t.Stage {
				v.CurrentTemplate = row.Template
				break
			}
		}
	}
	for id, limit := range s.LoopLimits {
		v.Loops = append(v.Loops, GraphLoopView{NodeID: id, Used: s.LoopCounts[id], Max: max(0, limit), Exhausted: exhausted[id]})
	}
	for id, used := range s.LoopCounts {
		if _, known := s.LoopLimits[id]; !known {
			v.Loops = append(v.Loops, GraphLoopView{NodeID: id, Used: used, Exhausted: exhausted[id]})
		}
	}
	slices.SortFunc(v.Loops, func(a, b GraphLoopView) int { return strings.Compare(a.NodeID, b.NodeID) })
	if !detail {
		for i := range v.SelectedEdges {
			v.SelectedEdges[i].Outputs = v.SelectedEdges[i].Outputs.Clone()
		}
	}
	if detail {
		projectGraphHistory(s.Transitions, s.WaitHistory)
		for i := range s.PreviousExecutions {
			previous := &s.PreviousExecutions[i]
			projectWait(previous.Wait, false)
			projectGraphHistory(previous.Transitions, previous.WaitHistory)
		}
		v.WaitHistory = s.WaitHistory
		v.Transitions = s.Transitions
		v.Overrides = s.Overrides
		v.PreviousExecutions = slices.Clone(s.PreviousExecutions)
		for i := range v.PreviousExecutions {
			v.PreviousExecutions[i].TicketFields = nil
		}
	}
	return v
}

func graphVisitAttempt(t *ticket.Ticket) int {
	attempt := 0
	for _, row := range t.History {
		if row.WorkflowExecutionID == t.GraphState.ExecutionID && row.NodeVisitID == t.GraphState.VisitID && row.Kind == "" && (!row.Continuation || attempt == 0) {
			attempt++
		}
	}
	if (!t.IsRunning() && t.Status != ticket.StatusTodo || graphVisitContinuation(t)) && attempt > 0 {
		attempt--
	}
	return attempt
}

// A bound continuation consumes the pending flag before it runs. Its wake and
// the most recent waiting row still identify it until that invocation finishes.
func graphVisitContinuation(t *ticket.Ticket) bool {
	s := t.GraphState
	if !s.Continuation && !t.IsRunning() {
		return false
	}
	if s.Wake == nil {
		return s.Continuation
	}
	for _, row := range slices.Backward(t.History) {
		if row.Kind == "" && row.WorkflowExecutionID == s.ExecutionID && row.NodeVisitID == s.VisitID {
			return row.RunOutcome == ticket.RunOutcomeWaiting && row.Wait != nil && row.Wait.ID == s.Wake.WaitID
		}
	}
	return s.Continuation
}

// ResolveViewAgent shares BuildView's agent rules without cloning preserved ticket YAML.
func ResolveViewAgent(cfg *config.Config, t *ticket.Ticket) string {
	return resolveViewAgent(cfg, t.Path, t.Pipeline, t.Stage, t.Agent, t.Kontora && !t.IsPassiveEpic(), func() string {
		return lastViewAgent(t)
	})
}

func lastViewAgent(t *ticket.Ticket) string {
	for _, h := range slices.Backward(t.History) {
		if h.Agent != "" {
			return h.Agent
		}
	}
	return ""
}

func resolveViewAgent(cfg *config.Config, path, pipeline, stage, agent string, standalone bool, lastAgent func() string) string {
	if definition, ok := cfg.Pipelines[pipeline]; ok && definition.IsGraph() {
		resolved, err := definition.ResolveFor(cfg, path, stage, agent)
		if err != nil {
			return ""
		}
		return resolved.Agent
	}
	if agent != "" {
		return agent
	}
	if pipelineCfg, ok := cfg.Pipelines[pipeline]; ok {
		for _, step := range pipelineCfg.Legacy {
			if step.Stage == stage {
				return step.Agent
			}
		}
		// Keep the built-in stage's fallback in sync with the daemon's reworkAgent.
		if cfg.ReworkIsBuiltin && stage == config.ReworkStageName {
			if last := lastAgent(); last != "" {
				return last
			}
			return cfg.DefaultAgent
		}
	} else if standalone && pipeline == "" {
		return cfg.DefaultAgent
	}
	return ""
}

// BuildView projects a ticket into a View using config for agent/stage resolution.
// When detail is false (the list/board projection) the heavy detail-only fields
// (History, LastError, LastLog, Body) are left empty; the board cards never read
// them. The detail endpoint and SSE ticket_updated events pass detail=true.
func BuildView(cfg *config.Config, t *ticket.Ticket, detail bool) View {
	return buildView(cfg, t, detail, detail)
}

// BuildOverview keeps every run in order because the UI uses history positions for logs and costs.
func BuildOverview(cfg *config.Config, t *ticket.Ticket) View {
	return buildView(cfg, t, true, false)
}

// BoardRecord retains only list inputs. Its nested values are read-only after publication.
type BoardRecord struct {
	ID, Title, Status, Kind, EpicExecution string
	Path, Pipeline, Stage, ScheduledAt     string
	Branch, Parent                         string
	CreatedAt, StartedAt, FinishedAt       *time.Time
	Attempt                                int
	Kontora, ExecutionActive, PassiveEpic  bool
	OwnershipAllowsMutation                bool
	agent, lastAgent                       string
	extra                                  *boardViewExtras
}

type boardViewExtras struct {
	template, invocationID, baseBranch, claimedBy string
	archivedFrom, archivedBy, archiveNote         string
	archivedAt                                    *time.Time
	inputs                                        ticket.InputValues
	followUp                                      *ticket.FollowUp
	actionRun                                     *ticket.ActionRun
	graph                                         *GraphExecutionView
	deps, links, children, notify, channels       []string
}

func boardFields(t *ticket.Ticket) BoardRecord {
	passive := t.IsPassiveEpic()
	return BoardRecord{ID: t.ID, Title: t.Title(), Status: string(t.Status), Kind: string(t.Kind), EpicExecution: t.EpicExecution,
		Path: t.Path, Pipeline: t.Pipeline, Stage: t.Stage, ScheduledAt: t.ScheduledAt, Branch: t.Branch, Parent: t.Parent,
		CreatedAt: t.Created, StartedAt: t.StartedAt, FinishedAt: FinishedAt(t), Attempt: t.Attempt,
		Kontora: t.Kontora, ExecutionActive: t.IsRunning() && !passive, PassiveEpic: passive,
		OwnershipAllowsMutation: !t.HasOwnershipMetadata(), agent: t.Agent}
}

func boardExtras(t *ticket.Ticket) boardViewExtras {
	return boardViewExtras{template: t.Template, invocationID: t.InvocationID, baseBranch: t.BaseBranch, claimedBy: t.ClaimedBy,
		archivedFrom: string(t.ArchivedFrom), archivedBy: t.ArchivedBy, archiveNote: t.ArchiveNote, archivedAt: t.ArchivedAt,
		inputs: t.Inputs, followUp: t.FollowUp, actionRun: t.ActionRun,
		deps: t.Deps, links: t.Links, children: t.Children, notify: t.Notify.Statuses, channels: t.NotifyChannels}
}

func (e *boardViewExtras) empty() bool {
	return e.template == "" && e.invocationID == "" && e.baseBranch == "" && e.claimedBy == "" &&
		e.archivedFrom == "" && e.archivedBy == "" && e.archiveNote == "" && e.archivedAt == nil &&
		e.inputs == nil && e.followUp == nil && e.actionRun == nil && e.graph == nil &&
		e.deps == nil && e.links == nil && e.children == nil && e.notify == nil && e.channels == nil
}

func (r *BoardRecord) baseView() View {
	v := View{ID: r.ID, Title: r.Title, Status: r.Status, Kind: r.Kind, EpicExecution: r.EpicExecution,
		Path: r.Path, Pipeline: r.Pipeline, Stage: r.Stage, ScheduledAt: r.ScheduledAt, Branch: r.Branch, Parent: r.Parent,
		CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Attempt: r.Attempt,
		Kontora: r.Kontora, ExecutionActive: r.ExecutionActive, OwnershipAllowsMutation: r.OwnershipAllowsMutation, AgentOverride: r.agent != "", SavedAgent: r.agent}
	if e := r.extra; e != nil {
		v.Template, v.InvocationID, v.BaseBranch, v.ClaimedBy = e.template, e.invocationID, e.baseBranch, e.claimedBy
		v.ArchivedFrom, v.ArchivedBy, v.ArchiveNote, v.ArchivedAt = e.archivedFrom, e.archivedBy, e.archiveNote, e.archivedAt
		v.Inputs, v.FollowUp, v.ActionRun, v.GraphExecution = e.inputs, e.followUp, e.actionRun, e.graph
		v.Deps, v.Links, v.Children, v.Notify, v.NotifyChannels = e.deps, e.links, e.children, e.notify, e.channels
	}
	return v
}

func configureView(cfg *config.Config, v *View, passiveEpic bool) config.WorkflowNode {
	var node config.WorkflowNode
	if pipelineCfg, ok := cfg.Pipelines[v.Pipeline]; ok {
		stages := make([]string, len(pipelineCfg.Legacy))
		for i, step := range pipelineCfg.Legacy {
			stages[i] = step.Stage
		}
		v.Stages = stages
		if pipelineCfg.Graph != nil {
			v.Stages = nil
			v.GraphDefinition = BuildGraphDefinitionWithCatalog(pipelineCfg.Graph, cfg.PluginCatalog())
			for i, n := range pipelineCfg.Graph.Nodes {
				if n.AgentSource == "project" {
					v.GraphDefinition.Nodes[i].Agent, _ = n.ArtifactAgent(cfg, v.Path, v.SavedAgent)
				}
			}
			node, _ = pipelineCfg.Graph.Node(v.Stage)
		}
	}
	// A passive epic has no pipeline and gets no stage ribbon.
	if v.Kontora && v.Pipeline == "" && len(v.Stages) == 0 && !passiveEpic {
		v.Stages = []string{"default"}
		if v.Kind == string(ticket.KindEpic) && v.EpicExecution == ticket.EpicExecutionAgent {
			v.Stage = "default"
		}
	}
	return node
}

func NewBoardRecord(t *ticket.Ticket) BoardRecord {
	r := boardFields(t)
	r.Title = strings.Clone(r.Title)
	r.CreatedAt, r.StartedAt, r.FinishedAt = copyViewTime(r.CreatedAt), copyViewTime(r.StartedAt), copyViewTime(r.FinishedAt)
	if t.Agent == "" && t.Stage == config.ReworkStageName {
		r.lastAgent = lastViewAgent(t)
	}
	extra := boardExtras(t)
	extra.graph = buildGraphExecution(t, false, config.WorkflowNode{})
	if !extra.empty() {
		extra.archivedAt = copyViewTime(extra.archivedAt)
		extra.deps, extra.links, extra.children = slices.Clone(extra.deps), slices.Clone(extra.links), slices.Clone(extra.children)
		extra.notify, extra.channels = slices.Clone(extra.notify), slices.Clone(extra.channels)
		extra.inputs, extra.followUp, extra.actionRun = extra.inputs.Clone(), extra.followUp.Clone(), extra.actionRun.Clone()
		r.extra = &extra
	}
	return r
}

func (r *BoardRecord) NeedsCardState() bool {
	return r.ExecutionActive || r.Parent != "" || r.extra != nil && len(r.extra.deps) != 0
}

func copyViewTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	return new(*at)
}

func (r *BoardRecord) Agent(cfg *config.Config) string {
	return resolveViewAgent(cfg, r.Path, r.Pipeline, r.Stage, r.agent, r.Kontora && !r.PassiveEpic, func() string { return r.lastAgent })
}

func (r *BoardRecord) View(cfg *config.Config) View {
	v := r.baseView()
	v.Agent = r.Agent(cfg)
	node := configureView(cfg, &v, r.PassiveEpic)
	if graph := v.GraphExecution; graph != nil {
		projected := *graph
		projected.AtEnd, projected.omitAttempt = node.Type == "end", node.CommandCondition()
		if projected.omitAttempt {
			projected.Attempt = 0
		}
		v.GraphExecution = &projected
	}
	return v
}

func buildView(cfg *config.Config, t *ticket.Ticket, detail, document bool) View {
	t = t.Clone()
	r := boardFields(t)
	extra := boardExtras(t)
	r.extra = &extra
	v := r.baseView()
	v.Managed, v.CompletedAt = t.Managed, t.CompletedAt
	v.Agent = ResolveViewAgent(cfg, t)
	node := configureView(cfg, &v, t.IsPassiveEpic())
	v.GraphExecution = buildGraphExecution(t, detail, node)

	if detail {
		if len(t.History) > 0 {
			visitAttempts := make(map[string]int)
			v.History = make([]HistoryView, len(t.History))
			for i, h := range t.History {
				visitKey := h.WorkflowExecutionID + "/" + h.NodeVisitID
				visitAttempt := 0
				if h.NodeVisitID != "" && h.Kind == "" {
					if !h.Continuation || visitAttempts[visitKey] == 0 {
						visitAttempts[visitKey]++
					}
					visitAttempt = visitAttempts[visitKey]
				}
				v.History[i] = HistoryView{
					WorkflowExecutionID:   h.WorkflowExecutionID,
					NodeVisitID:           h.NodeVisitID,
					DefinitionFingerprint: h.DefinitionFingerprint,
					Template:              h.Template,
					VisitAttempt:          visitAttempt,
					Imported:              t.IsImportedHistory(i),
					Stage:                 h.Stage,
					Agent:                 h.Agent,
					Model:                 h.Model,
					Effort:                h.Effort,
					ExitCode:              h.ExitCode,
					Verdict:               h.Verdict,
					NextStep:              h.NextStep,
					Wake:                  h.Wake,
					Wait:                  projectWait(h.Wait, false),
					Outputs:               h.Outputs.Clone(),
					Captures:              slices.Clone(h.Captures),
					Continuation:          h.Continuation,
					RunOutcome:            string(h.RunOutcome),
					OutcomeReason:         h.OutcomeReason,
					InvocationID:          h.InvocationID,
					Run:                   h.Run,
					StartedAt:             h.StartedAt,
					CompletedAt:           h.CompletedAt,
					Summary:               h.Summary,
					Kind:                  h.Kind,
					SessionReused:         h.SessionReused,
					Action:                h.Action.Clone(),
				}
				if !v.History[i].Imported {
					v.History[i].Review = h.Review.Clone()
				}
			}
		}
		v.LastError = t.LastError
		v.LastLog = t.LastLog
		v.Summary = t.Summary
		v.FinalSummary = t.FinalSummary
	}
	if document {
		v.Body = t.Body
		description, tail := ticket.SplitDescription(t.Body)
		v.Description = &description
		v.DescriptionTail = &tail
	}

	return v
}
