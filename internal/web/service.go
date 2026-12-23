package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/stats"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/tmux"
)

var (
	ErrTicketNotFound         = errors.New("ticket not found")
	ErrInvalidState           = errors.New("invalid state transition")
	ErrInvalidWorkflowRelease = errors.New("invalid workflow release")
	// ErrInvalidSchedule is a scheduled_at the daemon will not store: one that
	// is not RFC 3339, or one already in the past. It is a bad request rather
	// than a state conflict, so it answers 400 like the other body errors.
	ErrInvalidSchedule = errors.New("invalid schedule")
	ErrLogNotFound     = errors.New("log not found")
	ErrUnknownAgent    = errors.New("unknown agent")
	// ErrInvalidNotify is a notify: status or a notify_channels: name that
	// nothing would ever match. The chips cannot produce one, but the API is
	// public, and both mistakes are silent at delivery time.
	ErrInvalidNotify       = errors.New("invalid notify")
	ErrUnknownPipeline     = errors.New("unknown pipeline")
	ErrDeleteRejected      = errors.New("delete rejected")
	ErrInvalidConfig       = errors.New("invalid config")
	ErrConfigPathNotSet    = errors.New("config path not configured")
	ErrPlannotatorInFlight = errors.New("plannotator is already open for this ticket")
	ErrPlannotatorBinary   = errors.New("plannotator not installed: https://plannotator.ai")

	// ErrNoteNotFound and ErrNoteNested alias the ticket package's errors so a
	// daemon method can return one unwrapped and still be mapped to a status.
	ErrNoteNotFound = ticket.ErrNoteNotFound
	ErrNoteNested   = ticket.ErrNoteNested

	// ErrAssistantDisabled means no assistant agent is configured. It is the
	// state behind the pane's configure hint, so it answers 501 rather than an
	// error the UI would show as a failure.
	ErrAssistantDisabled = errors.New("assistant is not configured")
	ErrAssistantNotFound = errors.New("assistant thread not found")
	ErrChatReadSnapshot  = errors.New("invalid chat read snapshot; reload chat activity")
	ErrAssistantBusy     = errors.New("this thread is already running a turn")
	// ErrAssistantAtCapacity is the global turn cap, which is not the same
	// refusal as a thread that is already busy: this chat can run, just not yet.
	ErrAssistantAtCapacity = errors.New("too many assistant turns are running; try again in a moment")
	// ErrAssistantActivityUnavailable rejects a sample without replacing the client's last usable transcript.
	ErrAssistantActivityUnavailable = errors.New("assistant activity is temporarily unavailable; try again")
	// ErrAssistantStale is a thread whose agent has been repointed or removed
	// under it. Its session cannot resume on another CLI, so it needs a new chat.
	ErrAssistantStale        = errors.New("this chat's agent has changed")
	ErrAssistantGateNotFound = errors.New("no tool call is waiting on that id")
	// ErrAssistantGateDenied is a gate call whose nonce does not match the one
	// the thread's current turn was started with.
	ErrAssistantGateDenied = errors.New("assistant gate: not this turn's agent")
)

// ConfigSavedReloadError means the configuration was saved but the daemon could not reload it.
type ConfigSavedReloadError struct {
	Err error
}

func (e *ConfigSavedReloadError) Error() string {
	return "config saved but reload failed: " + e.Err.Error()
}

func (e *ConfigSavedReloadError) Unwrap() error { return e.Err }

const (
	ExpectedStagePipelineKind = "expected_pipeline_kind"
	StagePipelineGraph        = "graph"
	StagePipelineLegacy       = "legacy"
)

// TicketService defines the contract between the web layer and the daemon.
// The daemon implements this interface; the web package tests use mocks.
type TicketService interface {
	ListTickets(opts ListTicketsOptions) []TicketInfo
	RunningAgents() int
	GetTicket(id string) (TicketInfo, error)
	CreateTicket(req CreateTicketRequest) (TicketInfo, error)
	GetConfig() ConfigInfo
	// ThemePreference is the running preference: system, light, or dark.
	ThemePreference() string
	DeleteTicket(id string) error
	PauseTicket(id string) error
	RetryTicket(id string) error
	WorkflowRestart(id string) error
	RunTicket(id string) error
	ChangeTicketStage(id string, target *string, expectedKind string) (TicketInfo, error)
	ScheduleTicket(id string, req ScheduleTicketRequest) error
	MoveTicket(id string, newStatus string) error
	ListArchivedTickets() []ArchivedTicketInfo
	ArchiveTicket(id string, note string) error
	RestoreTicket(id string) error
	AddNote(id string, req AddNoteRequest) error
	EditNote(id, noteID, text string) error
	DeleteNote(id, noteID string) error
	SetReaction(id, noteID, emoji, actor string, on bool) error
	SetSummary(id string, text string) error
	InitTicket(id string, req InitTicketRequest) error
	AddDependency(id string, dependencyID string) error
	RemoveDependency(id string, dependencyID string) error
	LinkTickets(id string, relatedIDs []string) error
	UnlinkTickets(id string, relatedIDs []string) error
	SetParent(id string, parentID string) error
	ClearParent(id string) error
	SetChildOrder(id string, children []string) error
	UpdateTicket(id string, req UpdateTicketRequest) error
	UploadTicket(content []byte) (TicketInfo, error)
	GetLogs(q LogQuery) (string, error)
	GetActivity(q ActivityQuery) (ActivityInfo, error)
	GetStats(q StatsQuery) (StatsInfo, error)
	GetTicketCost(id string) (TicketCostInfo, error)
	GetChanges(id string) (ChangesInfo, error)
	GetChain(id string) (ChainInfo, error)
	GetRawConfig() (string, error)
	PutRawConfig(content string) error
	PutThemePreference(theme string) (ThemeSnapshot, error)
	Subscribe() (ch <-chan TicketEvent, unsubscribe func())
	ResolveTicketTerminal(id string) (tmux.WindowIdentity, error)
	StartPlannotatorReview(id string) error
	StartPlannotatorAnnotate(id string) error
	AssistantConfig() AssistantConfigInfo
	ListAssistantThreads() ([]AssistantThreadInfo, error)
	CreateAssistantThread(req CreateAssistantThreadRequest) (AssistantThreadInfo, error)
	GetAssistantThread(id string) (AssistantThreadInfo, error)
	DeleteAssistantThread(id string) error
	AssistantActivity(q AssistantActivityQuery) (AssistantActivityInfo, error)
	MarkChatRead(id, readThrough string) error
	AssistantPartial(id string) (AssistantPartialInfo, error)
	PostAssistantMessage(id string, req AssistantMessageRequest) error
	StopAssistantTurn(id string) error
	ResolveAssistantGate(gateID string, approve bool) error
	AskAssistantGate(req AssistantGateAskRequest) (AssistantGateAskResponse, error)
	CompanionSnapshot() CompanionInfo
	ReadCompanionItem(id string, revision uint64, read bool) (CompanionInfo, error)
	CatchUpCompanion(revision uint64) (CompanionInfo, error)
	PostCompanionMessage(req CompanionMessageRequest) (AssistantThreadInfo, error)
}

var ErrPluginNotFound = errors.New("plugin not found")

type PluginService interface {
	ListPlugins() []registry.Status
	ReloadPlugin(ctx context.Context, name string) error
}

// WorkflowReleaseService is the daemon-only durable release API. A successful
// call acknowledges persisted acceptance, not necessarily a queued continuation.
type WorkflowReleaseService interface {
	WorkflowRelease(id string, req WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error)
	DeploymentRelease(req DeploymentReleaseRequest) (*ticket.WorkflowReceipt, error)
}

// WorkflowRestartFromService starts a new graph execution at a selected
// node. The preview token is a stale-state check that binds a confirmation to
// the reviewed ticket, node and configuration. It grants no permission.
type WorkflowRestartFromService interface {
	WorkflowRestartPreview(id, node string) (WorkflowRestartPreview, error)
	WorkflowRestartFrom(id string, req WorkflowRestartFromRequest) (TicketInfo, error)
}

type ReviewCompletionService interface {
	GetTicketDetail(id string) (TicketInfo, error)
	CompleteReview(ctx context.Context, id string, req ReviewCompleteRequest) (TicketInfo, error)
}

type ReviewCompleteRequest struct {
	ReviewRevision string `json:"review_revision"`
}

func (r ReviewCompleteRequest) Validate() error {
	if strings.TrimSpace(r.ReviewRevision) == "" {
		return errors.New("review_revision is required")
	}
	if strings.ContainsRune(r.ReviewRevision, 0) {
		return errors.New("invalid review_revision")
	}
	return nil
}

type WorkflowRestartFromRequest struct {
	Node         string `json:"node"`
	PreviewToken string `json:"preview_token"`
}

// WorkflowRestartPreview describes the current definition: the selected
// node, its configured exits and the first node the new execution would run
// or wait at. First is empty when traversal reaches an end node.
type WorkflowRestartPreview struct {
	Node         string                `json:"node"`
	NodeType     string                `json:"node_type"`
	Exits        []WorkflowRestartExit `json:"exits"`
	First        string                `json:"first,omitempty"`
	FirstType    string                `json:"first_type,omitempty"`
	Status       string                `json:"status"`
	ExecutionID  string                `json:"execution_id"`
	PreviewToken string                `json:"preview_token"`
	Warnings     []string              `json:"warnings,omitempty"`
}

type WorkflowRestartExit struct {
	Port string `json:"port"`
	To   string `json:"to"`
}

type WorkflowReleaseRequest struct {
	ExecutionID string `json:"execution_id"`
	WaitID      string `json:"wait_id"`
	Revision    uint64 `json:"revision"`
	RequestID   string `json:"request_id"`
	Reason      string `json:"reason"`
	Port        string `json:"port,omitempty"`
	// Operator is transport-established evidence, never a caller-supplied name.
	Operator string `json:"-"`
}

func (r WorkflowReleaseRequest) Validate() error {
	for _, value := range []string{r.ExecutionID, r.WaitID, r.RequestID, r.Reason} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
			return errors.New("execution_id, wait_id, revision, request_id and reason are required")
		}
	}
	if strings.ContainsRune(r.Port, 0) || !utf8.ValidString(r.Port) {
		return errors.New("invalid release port")
	}
	return nil
}

type DeploymentReleaseRequest struct {
	Repository  string `json:"repository"`
	Environment string `json:"environment"`
	Commit      string `json:"commit"`
	EventID     string `json:"event_id"`
	Operator    string `json:"-"`
}

func (r DeploymentReleaseRequest) Validate() error {
	for _, value := range []string{r.Repository, r.Environment, r.EventID} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
			return errors.New("repository, environment, commit and event_id are required")
		}
	}
	if len(r.Commit) != 40 && len(r.Commit) != 64 {
		return errors.New("deployment requires a full lowercase commit ID")
	}
	for _, c := range r.Commit {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return errors.New("deployment requires a full lowercase commit ID")
		}
	}
	return nil
}

// AssistantConfigInfo tells the pane whether assistant model turns are configured.
// Enabled false plus Hint is what ordinary chat's configure state renders instead of a composer.
type AssistantConfigInfo struct {
	Enabled  bool   `json:"enabled"`
	Agent    string `json:"agent,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Model    string `json:"model,omitempty"`
	Autonomy string `json:"autonomy,omitempty"`
	Workdir  string `json:"workdir,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

// AssistantThreadInfo is one chat as the history list and the pane header read
// it. Messages is filled only by the single-thread reads.
type AssistantThreadInfo struct {
	Purpose       string                  `json:"purpose,omitempty"`
	Evidence      []CompanionEvidenceInfo `json:"evidence,omitempty"`
	ID            string                  `json:"id"`
	Title         string                  `json:"title"`
	CreatedAt     time.Time               `json:"created_at"`
	UpdatedAt     time.Time               `json:"updated_at"`
	Agent         string                  `json:"agent,omitempty"`
	Kind          string                  `json:"kind,omitempty"`
	Model         string                  `json:"model,omitempty"`
	Autonomy      string                  `json:"autonomy"`
	Turns         int                     `json:"turns"`
	Writes        int                     `json:"writes"`
	Running       bool                    `json:"running"`
	Unread        int                     `json:"unread"`
	Messages      []AssistantMessage      `json:"messages,omitempty"`
	LatestReply   string                  `json:"latest_reply,omitempty"`
	LatestMessage string                  `json:"latest_message,omitempty"`
}

// AssistantMessage is one user turn. The agent's side of the conversation comes
// from the tape, not from here.
type AssistantMessage struct {
	N       int                   `json:"n"`
	Text    string                `json:"text"`
	At      time.Time             `json:"at"`
	Error   string                `json:"error,omitempty"`
	Context *assistant.RunContext `json:"context,omitempty"`
}

type CreateAssistantThreadRequest struct {
	Autonomy string `json:"autonomy,omitempty"`
}

// AssistantMessageRequest posts one message. A non-empty Autonomy switches the
// thread's mode before the turn runs, which is how the pane's mode selector
// takes effect on the very next message. Context is what the user is looking
// at, one fact per line. It is rendered into that turn's system prompt rather
// than prefixed to the message, so the pane's own bubble stays what the user
// typed.
type AssistantMessageRequest struct {
	Source   string `json:"source,omitempty"`
	Text     string `json:"text"`
	Autonomy string `json:"autonomy,omitempty"`
	Context  string `json:"context,omitempty"`
}

// AssistantActivityQuery is one poll of a thread, running or idle. After is the
// stable prefix length of the tape the caller holds. IfNoneMatch is the last
// validator; a supplied validator from another tape revision resets After.
type AssistantActivityQuery struct {
	BadgeOnly   bool
	ID          string
	After       int
	IfNoneMatch string
}

// AssistantPartialInfo is the cheap read behind the stream. It costs no file:
// the stream reads it ten times a second.
type AssistantPartialInfo struct {
	Running bool
	Gen     int
	Text    string
	Tool    string
	// Sealed stops the caret without ending the connection.
	Sealed bool
}

// AssistantActivityInfo is one poll's answer: the transcript slice, the user
// messages, and any write waiting on the person. They ride together so one
// request drives the tool rows, the prose and the proposal card.
type AssistantActivityInfo struct {
	Evidence []CompanionEvidenceInfo `json:"evidence,omitempty"`
	Running  bool                    `json:"running"`
	Autonomy string                  `json:"autonomy,omitempty"`
	Offset   int                     `json:"offset,omitempty"`
	Tape     *logfmt.Tape            `json:"tape,omitempty"`
	Gate     *assistant.Pending      `json:"gate,omitempty"`
	Messages []AssistantMessage      `json:"messages,omitempty"`
	// Submissions maps bot submission IDs to admitted turn numbers, even while running.
	Submissions map[string]int `json:"submissions,omitempty"`

	Unread      *int          `json:"unread,omitempty"`
	FirstUnread string        `json:"first_unread,omitempty"`
	ReadThrough string        `json:"read_through,omitempty"`
	Runs        *[]BotChatRun `json:"runs,omitempty"`

	// Partial is the message being written, empty once the session file carries
	// it. PartialGen is bumped by a new block, so a reader replaces rather than
	// appends; PartialTool names the call whose arguments are still coming.
	Partial     string `json:"partial,omitempty"`
	PartialGen  int    `json:"partial_gen,omitempty"`
	PartialTool string `json:"partial_tool,omitempty"`

	// ETag and NotModified drive HTTP revalidation and are not part of the
	// payload the client parses.
	ETag        string `json:"-"`
	NotModified bool   `json:"-"`
}

// AssistantGateAskRequest is the agent side of the gate: the claude PreToolUse
// hook and the pi tool_call handler both send it. Nonce is the secret the
// thread's current turn was started with.
type AssistantGateAskRequest struct {
	Thread string         `json:"thread"`
	Nonce  string         `json:"nonce"`
	Tool   string         `json:"tool"`
	Input  map[string]any `json:"input"`
}

// AssistantGateAskResponse is what the agent is told. Reason is stated on a
// refusal so the agent reports it rather than retrying the call.
type AssistantGateAskResponse struct {
	Allow  bool   `json:"allow"`
	Reason string `json:"reason,omitempty"`
}

// AssistantGateRequest is the person's answer at the pane.
type AssistantGateRequest struct {
	Decision string `json:"decision"`
}

// PlannotatorOutcome enumerates the results of a plannotator run.
// The UI uses this to render the finished-state toast.
const (
	PlannotatorOutcomeApproved  = "approved"
	PlannotatorOutcomeRework    = "rework"
	PlannotatorOutcomeCancelled = "cancelled"
	PlannotatorOutcomeError     = "error"
	// PlannotatorOutcomeAnnotated reports submitted ticket annotations: the
	// ticket is parked for a run that rewrites it.
	PlannotatorOutcomeAnnotated = "annotated"
)

type CreateTicketRequest struct {
	Title    string `json:"title"`
	Path     string `json:"path"`
	Pipeline string `json:"pipeline,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Status   string `json:"status,omitempty"`
	Body     string `json:"body,omitempty"`
	Branch   string `json:"branch,omitempty"`
	// BaseBranch names the branch the work branch starts from. Empty means the
	// repository's default branch.
	BaseBranch     string                     `json:"base_branch,omitempty"`
	Template       string                     `json:"template,omitempty"`
	Inputs         map[string]json.RawMessage `json:"inputs,omitempty"`
	Fields         map[string]any             `json:"fields,omitempty"`
	SchemaRevision string                     `json:"schema_revision,omitempty"`
	// ScheduledAt creates the ticket open with a pickup time. It cannot be
	// combined with a Status other than "open".
	ScheduledAt string `json:"scheduled_at,omitempty"`
	// Kind is "epic" for a ticket that groups others. An epic is created open
	// with no pipeline. Agent selects its supervisor without starting it.
	// Parent files the new ticket under one.
	Kind   string `json:"kind,omitempty"`
	Parent string `json:"parent,omitempty"`
	// Nil Notify inherits project or global defaults for ordinary tickets;
	// an empty list opts out.
	// NotifyChannels overrides channel defaults when non-empty.
	Notify         []string `json:"notify,omitzero"`
	NotifyChannels []string `json:"notify_channels,omitzero"`
}

// ScheduleTicketRequest sets or clears a ticket's pickup time. Clear is a
// separate field rather than an empty ScheduledAt so a body that lost its
// timestamp on the way cannot silently cancel a schedule.
type ScheduleTicketRequest struct {
	ScheduledAt string `json:"scheduled_at,omitempty"`
	Clear       bool   `json:"clear,omitempty"`
}

type InitTicketRequest struct {
	Pipeline   string  `json:"pipeline"`
	Path       string  `json:"path"`
	Agent      string  `json:"agent,omitempty"`
	Branch     string  `json:"branch,omitempty"`
	BaseBranch *string `json:"base_branch,omitempty"`
	// Status is "open" or "todo", and defaults to "todo": the web init modal
	// opens as part of a start action, so an init with no status asked for the
	// run. An init that says "open" leaves any schedule the ticket carries.
	Status string `json:"status,omitempty"`
	// Notify names the statuses the ticket asks to be told about, and
	// NotifyChannels where, both as the frontmatter spells them. A key the body
	// leaves out decodes to nil and leaves the ticket's own field alone; `[]`
	// removes it. The string fields above cannot say the difference, which is
	// why an empty one there means "inherit" rather than "clear".
	Notify         []string `json:"notify,omitzero"`
	NotifyChannels []string `json:"notify_channels,omitzero"`
}

// ListTicketsOptions narrows or widens a list response. IncludeHidden adds the
// tickets whose status has no board column: archived, legacy closed, and any
// foreign status. The board never asks for them; a CLI listing that filters or
// resolves an id needs the complete set.
type ListTicketsOptions struct {
	IncludeHidden bool
}

// RelationRequest is the body of the relation endpoints. A dependency call
// names exactly one related ticket; a link call may name several.
type RelationRequest struct {
	Related []string `json:"related"`
}

// ParentRequest names the epic a ticket is filed under.
type ParentRequest struct {
	Parent string `json:"parent"`
}

// ChildOrderRequest is an epic's manual child order. An empty list clears it.
type ChildOrderRequest struct {
	Children []string `json:"children"`
}

type UpdateTicketRequest struct {
	Body        *string                    `json:"body,omitempty"`
	Description *string                    `json:"description,omitempty"`
	Pipeline    *string                    `json:"pipeline,omitempty"`
	Path        *string                    `json:"path,omitempty"`
	Agent       *string                    `json:"agent,omitempty"`
	Branch      *string                    `json:"branch,omitempty"`
	BaseBranch  *string                    `json:"base_branch,omitempty"`
	Inputs      map[string]json.RawMessage `json:"inputs,omitzero"`
	// The notification fields, read the way InitTicketRequest reads them: an
	// absent key leaves the ticket's own alone, `[]` removes it. They need no
	// pointer to tell those apart, which is the only reason the fields above
	// carry one.
	Notify         []string `json:"notify,omitzero"`
	NotifyChannels []string `json:"notify_channels,omitzero"`
}

func (r UpdateTicketRequest) ValidateDescription() error {
	if r.Body != nil && r.Description != nil {
		return errors.New("body and description cannot be combined")
	}
	if r.Description != nil {
		return ticket.ValidateDescription(*r.Description)
	}
	return nil
}

// TicketBodyReplacementService handles guarded replacements for exact primary ticket IDs.
type TicketBodyReplacementService interface {
	ReplaceTicketBody(context.Context, string, TicketBodyReplacementRequest) (TicketBodyReplacement, error)
}

type TicketBodyReplacementRequest struct {
	Body             *string `json:"body"`
	ExpectedBodyHash string  `json:"expected_body_hash"`
}

func (r TicketBodyReplacementRequest) Validate() error {
	if r.Body == nil {
		return errors.New("body is required")
	}
	if !ticket.ValidBodyHash(r.ExpectedBodyHash) {
		return errors.New("expected_body_hash must be a lowercase SHA-256 digest (64 hex characters)")
	}
	return nil
}

type TicketBodyReplacement struct {
	ID       string `json:"id"`
	BodyHash string `json:"body_hash"`
}

type GraphDefinitionInfo = app.GraphDefinitionView
type GraphExecutionInfo = app.GraphExecutionView

type PluginReleaseInfo struct {
	ConfigRevision int64 `json:"config_revision"`
	RemainingMS    int64 `json:"remaining_ms"`
}

type PipelineInfo struct {
	GraphDefinition *GraphDefinitionInfo `json:"graph_definition,omitempty"`
	Name            string               `json:"name"`
	Stages          []string             `json:"stages"`
	// StageAgents follows Stages order for legacy workflows.
	StageAgents []string `json:"stage_agents,omitempty"`
	// MaxRetries is the per-stage retry allowance, positionally aligned with
	// Stages. It is the denominator of the "attempt 2 / 2" meter.
	MaxRetries   []int                    `json:"max_retries,omitempty"`
	DefaultAgent string                   `json:"default_agent,omitempty"`
	Inputs       []config.InputDefinition `json:"inputs"`
	Pushes       bool                     `json:"pushes"`
}

type TemplateInfo struct {
	ID string `json:"id"`
	config.TicketTemplate
}

// LogQuery selects a stage occurrence with Run or the named stage log with
// StageOnly. With neither, it keeps the CLI selection and fallbacks.
type LogQuery struct {
	ID        string
	Stage     string
	Run       *int
	StageOnly bool
}

const MaxLogTailBytes = 1 << 20

// ActivityQuery addresses one stage run. After is the stable prefix length of
// the live session tape the caller holds. IfNoneMatch is the last validator;
// a supplied validator from another tape revision resets After. LogTailBytes
// limits plaintext suffixes; zero returns the full content.
type ActivityQuery struct {
	Limit        int `json:",omitempty"`
	Before       int `json:",omitempty"`
	LogTailBytes int
	ID           string
	Stage        string
	Run          int
	After        int
	IfNoneMatch  string
}

// ActivityInfo is one stage run's transcript. Source is "events" when the tape
// was read from the run's structured record and "log" when the response fell
// back to the shared plaintext log.
//
// Live and Stale are orthogonal. Live means the run is in flight, so the tape
// will grow. Stale means a plaintext fallback whose bytes may describe another
// run of the same stage; a live run reading that shared file is both.
type ActivityInfo struct {
	Source           string       `json:"source"`
	Stage            string       `json:"stage"`
	Run              int          `json:"run"`
	Stale            bool         `json:"stale,omitempty"`
	Live             bool         `json:"live,omitempty"`
	Offset           int          `json:"offset,omitempty"` // index of the first event in Tape.Events
	PriorReads       int          `json:"prior_reads,omitempty"`
	DeferredResults  []int        `json:"deferred_results,omitempty"`
	StepStart        int          `json:"step_start,omitempty"`
	ContentStart     int64        `json:"content_start,omitempty"`
	ContentSize      int64        `json:"content_size,omitempty"`
	ContentTruncated bool         `json:"content_truncated,omitempty"`
	Content          string       `json:"content,omitempty"`
	Tape             *logfmt.Tape `json:"tape,omitempty"`

	// ETag and NotModified drive HTTP revalidation and are not part of the
	// payload the client parses.
	ETag        string `json:"-"`
	NotModified bool   `json:"-"`
}

// StatsQuery bounds one Stats page request. Days is already resolved from the
// range chip the client sent; an empty Project or Pipeline means no filter, and
// a name no ticket carries simply matches nothing.
type StatsQuery struct {
	Days     int
	Project  string
	Pipeline string
	Field    string // Optional current enum or boolean breakdown of shipped tickets.
}

// StatsInfo is the pre-aggregated Stats payload. It is the aggregator's result
// unchanged: the client does no math over it, so there is nothing for the web
// layer to reshape.
type StatsInfo = stats.Result

// TicketCostInfo is one ticket's estimated spend. CostUSD is the known subtotal
// and is nil when no tracked run could be priced. PricedRuns and TrackedRuns
// expose incomplete coverage rather than making that subtotal look complete.
type TicketCostInfo struct {
	ID          string                `json:"id"`
	CostUSD     *string               `json:"cost_usd"`
	PricedRuns  int                   `json:"priced_runs"`
	TrackedRuns int                   `json:"tracked_runs"`
	Stages      []TicketCostStageInfo `json:"stages"`
	Runs        []TicketCostRunInfo   `json:"runs"`
}

// TicketCostStageInfo totals a stage's tracked runs, including annotations and
// the synthetic default run for an ended no-pipeline ticket.
type TicketCostStageInfo struct {
	Name        string  `json:"name"`
	CostUSD     *string `json:"cost_usd"`
	PricedRuns  int     `json:"priced_runs"`
	TrackedRuns int     `json:"tracked_runs"`
}

// HistoryIndex is nil only for the synthetic default run of an ended
// no-pipeline ticket. Model preserves the recorded spelling; ResolvedModel is
// its catalog ID.
type TicketCostRunInfo struct {
	HistoryIndex  *int    `json:"history_index"`
	Stage         string  `json:"stage"`
	Run           int     `json:"run"`
	Model         string  `json:"model,omitempty"`
	ModelSource   string  `json:"model_source,omitempty"`
	ResolvedModel string  `json:"resolved_model,omitempty"`
	SidecarModel  string  `json:"sidecar_model,omitempty"`
	HistoryModel  string  `json:"history_model,omitempty"`
	CostUSD       *string `json:"cost_usd"`
}

// ProjectInfo describes one configured project. Path is the value as written in
// the config file; ResolvedPath is the same path tilde-expanded and cleaned, so
// a browser can match it against an absolute path a user typed without knowing
// the daemon host's home directory.
type ProjectInfo struct {
	GitHubRepo        string `json:"github_repo,omitempty"`
	Name              string `json:"name"`
	Path              string `json:"path"`
	ResolvedPath      string `json:"resolved_path"`
	Pipeline          string `json:"pipeline"`
	EpicChildPipeline string `json:"epic_child_pipeline"`
	Agent             string `json:"agent"`
	ArtifactAgent     string `json:"artifact_agent,omitempty"`
	BranchPrefix      string `json:"branch_prefix,omitempty"`
	// NotifyChannels is the project's own channel list, which sits between a
	// ticket's and the global default. The dashboard resolves the same three
	// the daemon does, because the init modal states the channel for a path
	// that is still being typed.
	NotifyChannels []string `json:"notify_channels,omitempty"`
	Notify         []string `json:"notify,omitzero"`
}

// AgentInfo describes one configured agent. Model and Effort are defaults
// Kontora detects in its supported config fields and CLI flags.
type AgentInfo struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type ThemeSnapshot struct {
	Preference string
	Revision   int64
}

type ConfigInfo struct {
	TicketFields        pluginwire.TicketFieldCatalog `json:"ticket_fields,omitempty"`
	TicketFieldRevision string                        `json:"ticket_field_revision,omitempty"`
	ConfigPath          string                        `json:"config_path,omitempty"`
	LogsDir             string                        `json:"logs_dir,omitempty"`
	// HomeDir is the daemon's home directory used to expand paths starting with ~/.
	HomeDir string `json:"home_dir,omitempty"`
	// Runtime identity describes the running daemon, not pending restart-only edits.
	InstanceName          string `json:"instance_name,omitempty"`
	InstanceNameSynthetic bool   `json:"instance_name_synthetic,omitempty"`
	Hostname              string `json:"hostname,omitempty"`
	InstanceColor         string `json:"instance_color,omitempty"`
	TicketsDir            string `json:"tickets_dir,omitempty"`
	TmuxSession           string `json:"tmux_session,omitempty"`
	TmuxSocket            string `json:"tmux_socket,omitempty"`
	Theme                 string `json:"theme"`
	Revision              int64  `json:"revision"`

	Settings *ConfigSettings `json:"settings,omitempty"`

	// Older peers ignore base_branch on /init and still queue the ticket.
	SupportsInitBaseBranch bool `json:"supports_init_base_branch,omitempty"`

	Pipelines     []string       `json:"pipelines"`
	PipelineInfos []PipelineInfo `json:"pipeline_infos"`
	Templates     []TemplateInfo `json:"templates"`
	// Agents is retained for API compatibility; AgentInfos adds picker metadata
	// in the same sorted order.
	Agents          []string      `json:"agents"`
	AgentInfos      []AgentInfo   `json:"agent_infos"`
	BotAgents       []string      `json:"bot_agents"`
	Projects        []ProjectInfo `json:"projects,omitempty"`
	DefaultAgent    string        `json:"default_agent,omitempty"`
	DefaultPipeline string        `json:"default_pipeline"`
	// Author is the name the web composer signs a note with. The page needs it
	// to tell your own notes from everyone else's.
	Author         string   `json:"author,omitempty"`
	BranchPrefix   string   `json:"branch_prefix"`
	CustomStatuses []string `json:"custom_statuses,omitempty"`
	// Channels lists configured names in sorted order. DefaultChannels mirrors
	// notifications.default and may be ["none"]. Neither includes settings or credentials.
	Channels        []string                       `json:"channels,omitempty"`
	DefaultChannels []string                       `json:"default_channels,omitempty"`
	DefaultNotify   []string                       `json:"default_notify,omitzero"`
	ChannelTypes    []config.PluginChannelTypeInfo `json:"channel_types,omitempty"`
	WaitModes       []config.PluginWaitModeInfo    `json:"wait_modes,omitempty"`
	ActionModes     []config.PluginActionModeInfo  `json:"action_modes,omitempty"`
	WebViews        []config.PluginWebViewInfo     `json:"web_views,omitempty"`
}

// ConfigSettings uses pointers because zero and false are reported values.
type ConfigSettings struct {
	MaxConcurrentAgents *int    `json:"max_concurrent_agents,omitempty"`
	AutoPickUp          *bool   `json:"auto_pick_up,omitempty"`
	AssistantAutonomy   *string `json:"assistant.autonomy,omitempty"`
	AssistantStream     *bool   `json:"assistant.stream,omitempty"`
}

type WorkflowCardProgress struct {
	Index int    `json:"index"`
	Total int    `json:"total"`
	Done  []bool `json:"done"`
}

type TicketInfo struct {
	Fields           map[string]any `json:"fields,omitzero"`
	FieldRevision    string         `json:"field_revision,omitempty"`
	SchemaRevision   string         `json:"schema_revision,omitempty"`
	SnapshotRevision string         `json:"-"` // full primary ticket revision for plugin queries only

	Source        string            `json:"source,omitempty"`
	Revision      string            `json:"revision,omitempty"`
	CanEdit       bool              `json:"can_edit"`
	CanControl    bool              `json:"can_control"`
	CanClaim      bool              `json:"can_claim"`
	MoveStatuses  []string          `json:"move_statuses,omitempty"`
	RefusalReason string            `json:"refusal_reason,omitempty"`
	ClaimWarnings []string          `json:"claim_warnings,omitempty"`
	BotActions    []BotTicketAction `json:"bot_actions,omitempty"`
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	Status        string            `json:"status"`
	// ExecutionActive describes ticket lifecycle, not OS-process liveness.
	ExecutionActive bool               `json:"execution_active"`
	Kontora         bool               `json:"kontora"`
	Stage           string             `json:"stage"`
	Pipeline        string             `json:"pipeline"`
	Template        string             `json:"template,omitempty"`
	Inputs          ticket.InputValues `json:"inputs,omitempty"`
	// FollowUp names the ticket and delivery a linked draft continues.
	FollowUp *ticket.FollowUp `json:"follow_up,omitempty"`
	// ActionRun is set while an in-place action reserves the ticket.
	ActionRun *ticket.ActionRun `json:"action_run,omitempty"`
	// FollowUpLinkMissing reports, in detail only, that the follow-up and its
	// source do not both list each other. Linking them again repairs it.
	FollowUpLinkMissing bool `json:"follow_up_link_missing,omitempty"`
	// EpicChild is a preview from the current index, not default-resolution authority.
	EpicChild bool   `json:"epic_child"`
	Path      string `json:"path"`
	// Project is the configured project whose path is the ticket's, empty when
	// no project matches. It is derived from the config, not stored.
	Project       string     `json:"project,omitempty"`
	Agent         string     `json:"agent"`
	AgentOverride bool       `json:"agent_override,omitempty"`
	SavedAgent    string     `json:"saved_agent,omitempty"`
	Attempt       int        `json:"attempt"`
	InvocationID  string     `json:"invocation_id,omitempty"`
	CreatedAt     *time.Time `json:"created_at,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	// FinishedAt is when the last stage run completed. It is in the board
	// payload as well as the detail one, because the review column orders by
	// it. UpdatedAt is the file mtime and moves on every write to the markdown.
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	Branch       string     `json:"branch,omitempty"`
	BaseBranch   string     `json:"base_branch,omitempty"`
	AutoBranch   string     `json:"auto_branch,omitempty"` // what the daemon would name the branch, set only while Branch is empty
	MergeState   string     `json:"merge_state,omitempty"`
	MergeTarget  string     `json:"merge_target,omitempty"`
	MergeViaEpic bool       `json:"merge_via_epic,omitempty"`
	ClaimedBy    string     `json:"claimed_by,omitempty"`
	// ScheduledAt is the RFC 3339 instant the daemon moves the ticket from open
	// to todo at. It is in the board payload as well as the detail one, because
	// an Open card shows the time it will start.
	ScheduledAt string `json:"scheduled_at,omitempty"`
	// CanAnnotate reports whether the ticket can be opened in Plannotator's
	// annotation UI right now: it is initialized, its status allows an edit, and
	// no annotation run is already pending. Like AutoBranch it is a read-only
	// projection, computed here so the dashboard does not keep its own copy of
	// rules only the daemon can enforce.
	CanAnnotate bool `json:"can_annotate,omitempty"`

	// The running agent is blocked on an interactive question and the stage
	// will sit there until a human answers through the read-write terminal or
	// the stage times out. Like CanAnnotate these are daemon state, not ticket
	// fields: they exist only while the agent process does.
	LaunchDelay     string     `json:"launch_delay,omitempty"`
	WaitingForInput bool       `json:"waiting_for_input,omitempty"`
	WaitingSince    *time.Time `json:"waiting_since,omitempty"`
	WaitingTool     string     `json:"waiting_tool,omitempty"`
	WaitingQuestion string     `json:"waiting_question,omitempty"`

	PauseHint            string                `json:"pause_hint,omitempty"`
	WorkflowCardProgress *WorkflowCardProgress `json:"workflow_card_progress,omitempty"`
	// Supervisor is present for activated epics that ran a supervisor turn.
	Supervisor *SupervisorInfo `json:"supervisor,omitempty"`

	// GetTicket includes RunPreview for managed, unscheduled drafts other than epics.
	RunPreview      *RunPreview          `json:"run_preview,omitempty"`
	GraphDefinition *GraphDefinitionInfo `json:"graph_definition,omitempty"`
	GraphExecution  *GraphExecutionInfo  `json:"graph_execution,omitempty"`
	PluginRelease   *PluginReleaseInfo   `json:"plugin_release,omitempty"`
	Stages          []string             `json:"stages,omitempty"`
	History         []HistoryInfo        `json:"history,omitempty"`
	OutputsRevision string               `json:"outputs_revision,omitempty"`
	Body            string               `json:"body,omitempty"`
	BodyHash        string               `json:"body_hash,omitempty"`
	EditRevision    string               `json:"edit_revision,omitempty"`
	ReviewRevision  string               `json:"review_revision,omitempty"`
	Description     *string              `json:"description,omitempty"`
	DescriptionTail *string              `json:"description_tail,omitempty"`
	LastError       string               `json:"last_error,omitempty"`
	LastLog         string               `json:"last_log,omitempty"`
	Summary         string               `json:"summary,omitempty"`
	// FinalSummary is the ticket-level outcome. Like the other detail fields it
	// is absent from board list payloads, which never render it.
	FinalSummary     string     `json:"final_summary,omitempty"`
	Notes            []NoteInfo `json:"notes,omitempty"`
	DocumentDeferred bool       `json:"document_deferred,omitempty"`
	NoteCount        *int       `json:"note_count,omitempty"`

	// The archive stamp, present only while Status is archived. ArchivedFrom is
	// the closed status the ticket held before it was archived, and is where a
	// restore puts it back.
	ArchivedFrom string     `json:"archived_from,omitempty"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"`
	ArchivedBy   string     `json:"archived_by,omitempty"`
	ArchiveNote  string     `json:"archive_note,omitempty"`

	// Notify and NotifyChannels are the ticket's own notification fields, not
	// the resolved ones: an empty NotifyChannels defers to the project and the
	// global default, and the dashboard resolves those from ConfigInfo.
	Notify         []string `json:"notify,omitzero"`
	NotifyChannels []string `json:"notify_channels,omitempty"`

	// Ready reports that no dependency holds the ticket back, and Blockers names
	// the ones that do. Both are derived on read, not stored, and only mean
	// something for a kontora ticket in todo.
	Ready    bool     `json:"ready,omitempty"`
	Blockers []string `json:"blockers,omitempty"`

	// Relations from the frontmatter: Deps are the tickets this one waits on,
	// Links the symmetric related set, Parent the epic above it. Blocks is the
	// reverse of Deps and is stored nowhere, so it is derived and only present
	// in the detail projection.
	Deps   []TicketRef `json:"deps,omitempty"`
	Links  []TicketRef `json:"links,omitempty"`
	Parent *TicketRef  `json:"parent,omitempty"`
	Blocks []TicketRef `json:"blocks,omitempty"`
	// Children is the reverse of Parent: the tickets whose parent names this
	// one. Like Blocks it is stored nowhere and derived by scanning the store,
	// so it is detail-only. It carries more than a TicketRef because the tree
	// renders each child's stage and elapsed as well as its status.
	Children []TicketChild `json:"children,omitempty"`
	// Kind is the ticket's kind field, empty for ordinary work and "epic" for a
	// ticket that groups others. ChildOrder is the epic's own children list. It
	// is not named children because that name is taken by the derived tree
	// above, which is a different thing: this one orders, it does not decide
	// membership, and it can name an id that is not a child.
	Kind          string   `json:"kind,omitempty"`
	EpicExecution string   `json:"epic_execution,omitempty"`
	ChildOrder    []string `json:"child_order,omitempty"`
}

// RunPreview describes saved settings, not scheduler admission. Stages is the
// configured suffix for a legacy pipeline or the next node for a graph.
// Agent is omitted when the first action does not use one. SavedAgent is the
// ticket's override, which can still apply to later nodes.
type RunPreview struct {
	Stages         []string `json:"stages"`
	Agent          string   `json:"agent,omitempty"`
	SavedAgent     string   `json:"saved_agent,omitempty"`
	Branch         string   `json:"branch"`
	Repo           string   `json:"repo"`
	Error          string   `json:"error,omitempty"`
	Kind           string   `json:"kind,omitempty"`
	ActionMode     string   `json:"action_mode,omitempty"`
	ConfigRevision int64    `json:"config_revision,omitempty"`
}

// IsRunning also accepts legacy daemon responses without execution_active.
func (t TicketInfo) IsRunning() bool {
	if t.Kind == string(ticket.KindEpic) && t.EpicExecution == "" {
		return false
	}
	return t.ExecutionActive || t.Status == string(ticket.StatusInProgress)
}

// TicketRef is one end of a relation. Title and Status are filled in when the
// daemon finds the referenced ticket in its store, which includes tickets the
// board list hides (archived, or a status with no column). A ref with neither
// names a ticket that is not in the tickets dir, or comes from a board list
// payload, which carries ids alone.
type TicketRef struct {
	Source string `json:"source,omitempty"`
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
}

// TicketChild is one sub-ticket in the tree at the top of the ticket tab: a
// TicketRef plus what the tree draws beside the title. StartedAt and CompletedAt
// bound the child's whole run, first pickup to last exit, the way the ticket
// page's own wall time is measured. Ticket.StartedAt alone is rewritten at every
// stage spawn and would report only the last stage. CompletedAt is absent while
// the child runs, which is what tells the page to clock it live instead of
// printing a fixed duration. StageIndex is 1-based, and 0 when the child's stage
// is not in its pipeline.
type TicketChild struct {
	ID              string     `json:"id"`
	Title           string     `json:"title,omitempty"`
	Status          string     `json:"status,omitempty"`
	ExecutionActive bool       `json:"execution_active"`
	Stage           string     `json:"stage,omitempty"`
	StageIndex      int        `json:"stage_index,omitempty"`
	StageCount      int        `json:"stage_count,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

// NoteInfo is one entry from the ticket body's "## Notes" section. At is the
// first byline field when the full grammar matches, or the whole inner text of
// a date-led legacy byline otherwise. It may be empty for minted legacy notes.
// AddNote writes UTC RFC3339 timestamps.
//
// ID is the note's minted 4-character id, or "#<index>" for a note written
// before the format carried one. Both address the note on the mutating routes;
// acting on a "#<index>" note mints it a real id in the same write.
type NoteInfo struct {
	ID     string `json:"id,omitempty"`
	At     string `json:"at,omitempty"`
	Author string `json:"author,omitempty"`
	// AuthorKind is human, agent or system. It is derived from the config, so
	// only the daemon fills it in.
	AuthorKind string         `json:"author_kind,omitempty"`
	ParentID   string         `json:"parent_id,omitempty"`
	Edited     bool           `json:"edited,omitempty"`
	Text       string         `json:"text"`
	Reactions  []ReactionInfo `json:"reactions,omitempty"`
}

// AddNoteRequest is the body of POST /api/tickets/{id}/note. An empty Author
// signs as the configured one; an empty Parent makes a top-level note.
type AddNoteRequest struct {
	Text   string `json:"text"`
	Author string `json:"author,omitempty"`
	Parent string `json:"parent,omitempty"`
}

// ReactionInfo is one emoji chip on a note, read from the ticket's reactions
// sidecar rather than its body.
type ReactionInfo struct {
	Emoji  string   `json:"emoji"`
	Actors []string `json:"actors"`
}

// The kinds NoteInfo.AuthorKind takes.
const (
	AuthorKindHuman  = "human"
	AuthorKindAgent  = "agent"
	AuthorKindSystem = "system"
)

type HistoryInfo struct {
	Verdict               string                 `json:"verdict,omitempty"`
	NextStep              string                 `json:"next_step,omitempty"`
	Wake                  *ticket.WakeContext    `json:"wake,omitempty"`
	Wait                  *ticket.WorkflowWait   `json:"wait,omitempty"`
	Outputs               *runoutput.Outputs     `json:"outputs,omitempty"`
	Captures              []runoutput.Capture    `json:"captures,omitempty"`
	Review                *ticket.ReviewEvidence `json:"review,omitempty"`
	Continuation          bool                   `json:"continuation,omitempty"`
	WorkflowExecutionID   string                 `json:"workflow_execution_id,omitempty"`
	NodeVisitID           string                 `json:"node_visit_id,omitempty"`
	DefinitionFingerprint string                 `json:"definition_fingerprint,omitempty"`
	Template              string                 `json:"template,omitempty"`
	VisitAttempt          int                    `json:"visit_attempt,omitempty"`
	Imported              bool                   `json:"imported,omitempty"`
	RunOutcome            string                 `json:"run_outcome,omitempty"`
	OutcomeReason         string                 `json:"outcome_reason,omitempty"`
	InvocationID          string                 `json:"invocation_id,omitempty"`
	Stage                 string                 `json:"stage"`
	Agent                 string                 `json:"agent,omitempty"`
	// Model and Effort are what Kontora passed the agent, not what the agent
	// reported running as. Absent means Kontora passed no flag.
	Model       string     `json:"model,omitempty"`
	Effort      string     `json:"effort,omitempty"`
	ExitCode    int        `json:"exit_code"`
	Run         int        `json:"run"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	// Kind is empty for a stage run and "annotation" for an annotation run.
	Kind string `json:"kind,omitempty"`
	// SessionReused is set only on an annotation run: true when it continued the
	// session the stage's last run left behind.
	SessionReused bool `json:"session_reused,omitempty"`
	// Action is set on an in-place action run ("kind": "action").
	Action *ticket.ActionHistory `json:"action,omitempty"`
}

// ChangesInfo lists the commits and changed files on a ticket's branch
// relative to the repository's default branch.
type ChangesInfo struct {
	Base    string           `json:"base"`
	Branch  string           `json:"branch"`
	Commits []CommitInfo     `json:"commits"`
	Files   []FileChangeInfo `json:"files"`
	// Remote is the repository's origin as a browsable https URL, with no
	// trailing slash or .git suffix: the web UI turns a "#511" in a summary
	// into a link under it. Empty when the project has no origin, when the
	// origin is not an https or ssh git URL, or when the ticket names no
	// repository.
	Remote string `json:"remote,omitempty"`
}

type CommitInfo struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

type FileChangeInfo struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

// ChainInfo is the dependency chain through one ticket: everything it waits on
// transitively, everything that waits on it, and where it sits on the longest
// path through itself. Derived on every read, stored nowhere.
type ChainInfo struct {
	// ID echoes the ticket the chain was built for, so a response that arrives
	// after the user opened another ticket can be dropped.
	ID string `json:"id"`
	// Verdict is blocked, ready or cycle. It reports the deps alone, never the
	// ticket's own status: a done ticket with closed deps reads ready.
	Verdict string `json:"verdict"`
	// Position is the ticket's 1-based place on the critical path and Goal is
	// that path's last node. Both are zero on a cycle.
	Position   int    `json:"position"`
	PathLength int    `json:"path_length"`
	Goal       string `json:"goal"`
	// Total is the true node count and Done counts the nodes that no longer
	// block. Nodes is capped, so Total > len(Nodes) means the payload was
	// trimmed.
	Total int `json:"total"`
	Done  int `json:"done"`
	// Cycle names the ids on the cycle when Verdict is cycle, and Nodes is then
	// empty: a graph with a cycle has no order to draw.
	Cycle []string    `json:"cycle"`
	Nodes []ChainNode `json:"nodes"`
}

// ChainNode is one ticket in the chain, sorted roots to goal with Depth
// monotonic non-decreasing.
type ChainNode struct {
	Source string `json:"source,omitempty"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Depth  int    `json:"depth"`
	// Direction is upstream, self or downstream.
	Direction      string `json:"direction"`
	OnCriticalPath bool   `json:"on_critical_path"`
	// Resolved is true when the node no longer blocks what depends on it. It is
	// the same rule the daemon schedules on, so the page never has to keep its
	// own list of closed statuses.
	Resolved bool `json:"resolved"`
	// HoldsChain marks the one node the chain is waiting on: an unresolved dep
	// work can start on while something blocks the ticket, and the first
	// unresolved node from the ticket onward while nothing does. A chain whose
	// nodes are all resolved marks none.
	HoldsChain bool       `json:"holds_chain"`
	WaitsOn    ChainWaits `json:"waits_on"`
	// Missing is set for an id no ticket file answers. Title and Status are
	// then empty.
	Missing bool `json:"missing"`
}

// ChainWaits counts a node's own deps, including the ones outside the chain.
type ChainWaits struct {
	Open  int `json:"open"`
	Total int `json:"total"`
}

type TicketEvent struct {
	PluginChange pluginwire.PluginChange `json:"plugin_change,omitzero"`
	Type         string                  `json:"type"`
	Ticket       TicketInfo              `json:"ticket"`
	// Outcome is only populated for plannotator_finished events.
	Outcome string `json:"outcome,omitempty"`
	// Message carries additional context (e.g. spawn failure detail) on
	// plannotator events. Optional.
	Message string `json:"message,omitempty"`
}

// ParseNotes reads the "## Notes" section of a ticket body into the web shape.
// The parsing lives in the ticket package, which owns the byline format; this
// is the projection onto the payload.
func ParseNotes(body string) []NoteInfo {
	notes := ticket.ParseNotes(body)
	if len(notes) == 0 {
		return nil
	}
	out := make([]NoteInfo, len(notes))
	for i, n := range notes {
		out[i] = NoteInfo{
			ID:       n.ID,
			At:       n.At,
			Author:   n.Author,
			ParentID: n.ParentID,
			Edited:   n.Edited,
			Text:     n.Text,
		}
	}
	return out
}

// ticketRefs wraps relation ids as unresolved refs. Titles and statuses are
// added by whoever holds the store; a View sees one ticket.
func ticketRefs(ids []string) []TicketRef {
	if len(ids) == 0 {
		return nil
	}
	refs := make([]TicketRef, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		refs = append(refs, TicketRef{ID: id})
	}
	return refs
}

// ArchivedTicketInfo is one row of the Archive view. It is not a TicketInfo:
// the list renders nine columns and needs none of the stage arrays, relations
// or bodies the board payload carries.
type ArchivedTicketInfo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Project  string `json:"project,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Path     string `json:"path,omitempty"`
	// Status is the ticket's archived_from, empty for one archived before that
	// field existed. It is never "archived", which every row in this list
	// already is.
	Status string `json:"status"`
	// WallSeconds is the interval from the first history entry's started_at to
	// the last completed_at, so it spans every run rather than the newest one.
	// It is derived here because history is detail-only and the wall column
	// needs it on a list row.
	WallSeconds int        `json:"wall_seconds"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	ArchivedBy  string     `json:"archived_by,omitempty"`
}

// TicketInfoFromView converts an app.View to a TicketInfo.
func TicketInfoFromView(v app.View) TicketInfo {
	info := TicketInfo{
		ID:              v.ID,
		Title:           v.Title,
		Status:          v.Status,
		ExecutionActive: v.ExecutionActive,
		Kontora:         v.Kontora,
		Stage:           v.Stage,
		Pipeline:        v.Pipeline,
		Template:        v.Template,
		Inputs:          v.Inputs,
		FollowUp:        v.FollowUp,
		ActionRun:       v.ActionRun,
		Path:            v.Path,
		Agent:           v.Agent,
		AgentOverride:   v.AgentOverride,
		SavedAgent:      v.SavedAgent,
		InvocationID:    v.InvocationID,
		Attempt:         v.Attempt,
		CreatedAt:       v.CreatedAt,
		StartedAt:       v.StartedAt,
		FinishedAt:      v.FinishedAt,
		Branch:          v.Branch,
		BaseBranch:      v.BaseBranch,
		ClaimedBy:       v.ClaimedBy,
		ScheduledAt:     v.ScheduledAt,
		GraphDefinition: v.GraphDefinition,
		GraphExecution:  v.GraphExecution,
		Stages:          v.Stages,
		Body:            v.Body,
		Description:     v.Description,
		DescriptionTail: v.DescriptionTail,
		LastError:       v.LastError,
		LastLog:         v.LastLog,
		Summary:         v.Summary,
		FinalSummary:    v.FinalSummary,
		Notes:           ParseNotes(v.Body),
		Deps:            ticketRefs(v.Deps),
		Links:           ticketRefs(v.Links),
		ArchivedFrom:    v.ArchivedFrom,
		ArchivedAt:      v.ArchivedAt,
		ArchivedBy:      v.ArchivedBy,
		ArchiveNote:     v.ArchiveNote,
		Kind:            v.Kind,
		EpicExecution:   v.EpicExecution,
		ChildOrder:      v.Children,

		Notify:         v.Notify,
		NotifyChannels: v.NotifyChannels,
	}
	if v.Parent != "" {
		info.Parent = &TicketRef{ID: v.Parent}
	}
	if len(v.History) > 0 {
		info.History = make([]HistoryInfo, len(v.History))
		for i, h := range v.History {
			info.History[i] = HistoryInfo{
				Verdict: h.Verdict, NextStep: h.NextStep, Wake: h.Wake.Clone(), Wait: h.Wait.Clone(), Continuation: h.Continuation,
				Outputs:               h.Outputs.Clone(),
				Captures:              h.Captures,
				WorkflowExecutionID:   h.WorkflowExecutionID,
				NodeVisitID:           h.NodeVisitID,
				DefinitionFingerprint: h.DefinitionFingerprint,
				Template:              h.Template,
				VisitAttempt:          h.VisitAttempt,
				Imported:              h.Imported,
				Stage:                 h.Stage,
				Agent:                 h.Agent,
				Model:                 h.Model,
				Effort:                h.Effort,
				ExitCode:              h.ExitCode,
				RunOutcome:            h.RunOutcome,
				OutcomeReason:         h.OutcomeReason,
				InvocationID:          h.InvocationID,
				Run:                   h.Run,
				StartedAt:             h.StartedAt,
				CompletedAt:           h.CompletedAt,
				Summary:               h.Summary,
				Kind:                  h.Kind,
				SessionReused:         h.SessionReused,
				Action:                h.Action,
			}
			if !h.Imported {
				info.History[i].Review = h.Review
			}
		}
	}
	info.OutputsRevision = info.outputsRevision()
	return info
}
