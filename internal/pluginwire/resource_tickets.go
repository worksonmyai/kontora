package pluginwire

import (
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
)

type TicketChange struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Revision string `json:"revision,omitempty"`
	Status   string `json:"status,omitempty"`
}

type TicketPage struct {
	Tickets        []TicketInfo `json:"tickets"`
	Total          int          `json:"total"`
	Cursor         string       `json:"cursor,omitempty"`
	SchemaRevision string       `json:"schema_revision,omitempty"`
}

type TicketInfo struct {
	Fields               map[string]any        `json:"fields,omitempty"`
	FieldRevision        string                `json:"field_revision,omitempty"`
	SchemaRevision       string                `json:"schema_revision,omitempty"`
	Source               string                `json:"source"`
	Revision             string                `json:"revision"`
	CanEdit              bool                  `json:"can_edit"`
	CanControl           bool                  `json:"can_control"`
	CanClaim             bool                  `json:"can_claim"`
	MoveStatuses         []string              `json:"move_statuses,omitempty"`
	RefusalReason        string                `json:"refusal_reason,omitempty"`
	ClaimWarnings        []string              `json:"claim_warnings,omitempty"`
	BotActions           []BotTicketAction     `json:"bot_actions,omitempty"`
	ID                   string                `json:"id"`
	Title                string                `json:"title"`
	Status               string                `json:"status"`
	ExecutionActive      bool                  `json:"execution_active"`
	Kontora              bool                  `json:"kontora"`
	Stage                string                `json:"stage"`
	Pipeline             string                `json:"pipeline"`
	Template             string                `json:"template,omitempty"`
	Inputs               ticket.InputValues    `json:"inputs,omitempty"`
	FollowUp             *ticket.FollowUp      `json:"follow_up,omitempty"`
	FollowUpLinkMissing  bool                  `json:"follow_up_link_missing,omitempty"`
	EpicChild            bool                  `json:"epic_child"`
	Path                 string                `json:"path"`
	Project              string                `json:"project,omitempty"`
	Agent                string                `json:"agent"`
	AgentOverride        bool                  `json:"agent_override,omitempty"`
	Attempt              int                   `json:"attempt"`
	InvocationID         string                `json:"invocation_id,omitempty"`
	CreatedAt            *time.Time            `json:"created_at,omitempty"`
	StartedAt            *time.Time            `json:"started_at,omitempty"`
	FinishedAt           *time.Time            `json:"finished_at,omitempty"`
	UpdatedAt            *time.Time            `json:"updated_at,omitempty"`
	Branch               string                `json:"branch,omitempty"`
	BaseBranch           string                `json:"base_branch,omitempty"`
	AutoBranch           string                `json:"auto_branch,omitempty"`
	MergeState           string                `json:"merge_state,omitempty"`
	MergeTarget          string                `json:"merge_target,omitempty"`
	MergeViaEpic         bool                  `json:"merge_via_epic,omitempty"`
	ClaimedBy            string                `json:"claimed_by,omitempty"`
	ScheduledAt          string                `json:"scheduled_at,omitempty"`
	CanAnnotate          bool                  `json:"can_annotate,omitempty"`
	LaunchDelay          string                `json:"launch_delay,omitempty"`
	WaitingForInput      bool                  `json:"waiting_for_input,omitempty"`
	WaitingSince         *time.Time            `json:"waiting_since,omitempty"`
	WaitingTool          string                `json:"waiting_tool,omitempty"`
	WaitingQuestion      string                `json:"waiting_question,omitempty"`
	WorkflowCardProgress *WorkflowCardProgress `json:"workflow_card_progress,omitempty"`
	Supervisor           *SupervisorInfo       `json:"supervisor,omitempty"`
	Stages               []string              `json:"stages,omitempty"`
	OutputsRevision      string                `json:"outputs_revision,omitempty"`
	Body                 string                `json:"body,omitempty"`
	BodyHash             string                `json:"body_hash,omitempty"`
	EditRevision         string                `json:"edit_revision,omitempty"`
	ReviewRevision       string                `json:"review_revision,omitempty"`
	Description          *string               `json:"description,omitempty"`
	DescriptionTail      *string               `json:"description_tail,omitempty"`
	Summary              string                `json:"summary,omitempty"`
	FinalSummary         string                `json:"final_summary,omitempty"`
	Notes                []NoteInfo            `json:"notes,omitempty"`
	DocumentDeferred     bool                  `json:"document_deferred,omitempty"`
	NoteCount            *int                  `json:"note_count,omitempty"`
	ArchivedFrom         string                `json:"archived_from,omitempty"`
	ArchivedAt           *time.Time            `json:"archived_at,omitempty"`
	ArchivedBy           string                `json:"archived_by,omitempty"`
	ArchiveNote          string                `json:"archive_note,omitempty"`
	Notify               []string              `json:"notify,omitzero"`
	NotifyChannels       []string              `json:"notify_channels,omitempty"`
	Ready                bool                  `json:"ready,omitempty"`
	Blockers             []string              `json:"blockers,omitempty"`
	Deps                 []TicketRef           `json:"deps,omitempty"`
	Links                []TicketRef           `json:"links,omitempty"`
	Parent               *TicketRef            `json:"parent,omitempty"`
	Blocks               []TicketRef           `json:"blocks,omitempty"`
	Children             []TicketChild         `json:"children,omitempty"`
	Kind                 string                `json:"kind,omitempty"`
	EpicExecution        string                `json:"epic_execution,omitempty"`
	ChildOrder           []string              `json:"child_order,omitempty"`
}

type TicketRef struct {
	Source string `json:"source,omitempty"`
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
}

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

type NoteInfo struct {
	ID         string         `json:"id,omitempty"`
	At         string         `json:"at,omitempty"`
	Author     string         `json:"author,omitempty"`
	AuthorKind string         `json:"author_kind,omitempty"`
	ParentID   string         `json:"parent_id,omitempty"`
	Edited     bool           `json:"edited,omitempty"`
	Text       string         `json:"text"`
	Reactions  []ReactionInfo `json:"reactions,omitempty"`
}

type ReactionInfo struct {
	Emoji  string   `json:"emoji"`
	Actors []string `json:"actors"`
}

type WorkflowCardProgress struct {
	Index int    `json:"index"`
	Total int    `json:"total"`
	Done  []bool `json:"done"`
}

type SupervisorInfo struct {
	Branch      string                         `json:"branch,omitempty"`
	Waiting     string                         `json:"waiting,omitempty"`
	Disarmed    bool                           `json:"disarmed,omitempty"`
	Ready       string                         `json:"ready,omitempty"`
	Turns       int                            `json:"turns,omitempty"`
	Summary     string                         `json:"summary,omitempty"`
	Handoff     string                         `json:"handoff,omitempty"`
	Question    *ticket.SupervisorQuestion     `json:"question,omitempty"`
	Decisions   []ticket.SupervisorDecision    `json:"decisions,omitempty"`
	Watching    []ticket.SupervisorWatch       `json:"watching,omitempty"`
	Publication *ticket.SupervisorPublication  `json:"publication,omitempty"`
	Retries     []string                       `json:"retries,omitempty"`
	Takeovers   []string                       `json:"takeovers,omitempty"`
	Verified    *ticket.SupervisorVerification `json:"verified,omitempty"`
}

type BotTicketAction struct {
	BotID    string          `json:"bot_id"`
	Name     string          `json:"name"`
	ID       string          `json:"id"`
	Action   string          `json:"action"`
	Digest   string          `json:"digest"`
	Source   BotActionSource `json:"source"`
	Outcome  string          `json:"outcome"`
	TicketID string          `json:"ticket_id,omitempty"`
	Result   any             `json:"result,omitempty"`
	At       time.Time       `json:"at"`
}

type BotActionSource struct {
	Turn         int    `json:"turn,omitempty"`
	AutomationID string `json:"automation_id,omitempty"`
	Run          uint64 `json:"run,omitempty"`
}
