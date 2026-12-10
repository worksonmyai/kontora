package ticket

import (
	"slices"
	"time"
)

// SupervisorState is daemon-owned continuity for an activated epic supervisor
// that runs in short turns. Transcripts stay in run logs, not here.
type SupervisorState struct {
	Version int `yaml:"version" json:"version"`
	// Turns counts finalized turns, including yields.
	Turns int `yaml:"turns,omitempty" json:"turns,omitempty"`
	// Wait is present while the epic is parked after a yield. A disarmed wait
	// keeps its reason but cannot wake the epic until explicit Resume.
	Wait *SupervisorWait `yaml:"wait,omitempty" json:"wait,omitempty"`
	// Ready records why a turn was admitted. The next bound turn clears it.
	Ready *SupervisorReady `yaml:"ready,omitempty" json:"ready,omitempty"`
	// Question is the one open operator question, answered or not.
	Question  *SupervisorQuestion  `yaml:"question,omitempty" json:"question,omitempty"`
	Decisions []SupervisorDecision `yaml:"decisions,omitempty" json:"decisions,omitempty"`
	// Handoff is the previous turn's next_step for the following turn.
	Handoff     string                 `yaml:"handoff,omitempty" json:"handoff,omitempty"`
	Summary     string                 `yaml:"summary,omitempty" json:"summary,omitempty"`
	Publication *SupervisorPublication `yaml:"publication,omitempty" json:"publication,omitempty"`
	// Retries lists children that used their one automatic retry.
	Retries   []string `yaml:"retries,omitempty" json:"retries,omitempty"`
	Takeovers []string `yaml:"takeovers,omitempty" json:"takeovers,omitempty"`
	// Receipts make supervisor child operations idempotent by request ID.
	Receipts []SupervisorReceipt `yaml:"receipts,omitempty" json:"receipts,omitempty"`
	// Verified records the combined head of the last accepted completion.
	Verified *SupervisorVerification `yaml:"verified,omitempty" json:"verified,omitempty"`
}

type SupervisorWait struct {
	ID       string            `yaml:"id" json:"id"`
	Since    time.Time         `yaml:"since" json:"since"`
	Children []SupervisorWatch `yaml:"children,omitempty" json:"children,omitempty"`
	Disarmed bool              `yaml:"disarmed,omitempty" json:"disarmed,omitempty"`
	// Repository, Branch and Worktree identify the parked workspace, which
	// stays reserved while the epic waits.
	Repository string `yaml:"repository,omitempty" json:"repository,omitempty"`
	Branch     string `yaml:"branch,omitempty" json:"branch,omitempty"`
	Worktree   string `yaml:"worktree,omitempty" json:"worktree,omitempty"`
}

// SupervisorWatch is a watched child and the state it had when the wait started.
type SupervisorWatch struct {
	ID    string `yaml:"id" json:"id"`
	State string `yaml:"state" json:"state"`
}

type SupervisorReady struct {
	Reason string    `yaml:"reason" json:"reason"`
	At     time.Time `yaml:"at" json:"at"`
}

type SupervisorQuestion struct {
	ID             string    `yaml:"id" json:"id"`
	Revision       int       `yaml:"revision" json:"revision"`
	Text           string    `yaml:"text" json:"text"`
	Recommendation string    `yaml:"recommendation,omitempty" json:"recommendation,omitempty"`
	AskedAt        time.Time `yaml:"asked_at" json:"asked_at"`
}

// SupervisorDecision is one saved operator answer. Delivered becomes true once
// a turn has received it in its input.
type SupervisorDecision struct {
	QuestionID string    `yaml:"question_id" json:"question_id"`
	Revision   int       `yaml:"revision" json:"revision"`
	Question   string    `yaml:"question" json:"question"`
	Answer     string    `yaml:"answer" json:"answer"`
	RequestID  string    `yaml:"request_id" json:"request_id"`
	Operator   string    `yaml:"operator,omitempty" json:"operator,omitempty"`
	AnsweredAt time.Time `yaml:"answered_at" json:"answered_at"`
	Delivered  bool      `yaml:"delivered,omitempty" json:"delivered,omitempty"`
}

// SupervisorPublication is the operator's structured delivery decision. Only
// Decision "pull_request" with a matching destination permits remote writes.
type SupervisorPublication struct {
	Decision string `yaml:"decision" json:"decision"`
	Remote   string `yaml:"remote,omitempty" json:"remote,omitempty"`
	// RemoteURL is the remote's URL when the decision was recorded. Publish
	// refuses if the remote now points elsewhere, including another host.
	RemoteURL   string    `yaml:"remote_url,omitempty" json:"remote_url,omitempty"`
	Repository  string    `yaml:"repository,omitempty" json:"repository,omitempty"`
	Head        string    `yaml:"head,omitempty" json:"head,omitempty"`
	Base        string    `yaml:"base,omitempty" json:"base,omitempty"`
	RequestID   string    `yaml:"request_id" json:"request_id"`
	Operator    string    `yaml:"operator,omitempty" json:"operator,omitempty"`
	DecidedAt   time.Time `yaml:"decided_at" json:"decided_at"`
	PullRequest string    `yaml:"pull_request,omitempty" json:"pull_request,omitempty"`
	Pushed      string    `yaml:"pushed,omitempty" json:"pushed,omitempty"`
}

type SupervisorReceipt struct {
	RequestID string `yaml:"request_id" json:"request_id"`
	Operation string `yaml:"operation" json:"operation"`
	Target    string `yaml:"target,omitempty" json:"target,omitempty"`
	Digest    string `yaml:"digest" json:"digest"`
	Status    string `yaml:"status" json:"status"`
	Result    string `yaml:"result,omitempty" json:"result,omitempty"`
	// Runs is the target's run count when a retry was recorded. A later run
	// shows that the retry happened even if its receipt stayed pending.
	Runs int       `yaml:"runs,omitempty" json:"runs,omitempty"`
	At   time.Time `yaml:"at" json:"at"`
}

type SupervisorVerification struct {
	Head         string    `yaml:"head" json:"head"`
	Verification string    `yaml:"verification" json:"verification"`
	At           time.Time `yaml:"at" json:"at"`
}

// Armed reports whether a child change or reply may wake the parked epic.
func (s *SupervisorState) Armed() bool {
	return s != nil && s.Wait != nil && !s.Wait.Disarmed
}

// PendingQuestion returns the open question that has no saved answer.
func (s *SupervisorState) PendingQuestion() *SupervisorQuestion {
	if s == nil || s.Question == nil || s.Answered(s.Question.ID, s.Question.Revision) != nil {
		return nil
	}
	return s.Question
}

func (s *SupervisorState) Answered(id string, revision int) *SupervisorDecision {
	if s == nil {
		return nil
	}
	for i := range s.Decisions {
		if s.Decisions[i].QuestionID == id && s.Decisions[i].Revision == revision {
			return &s.Decisions[i]
		}
	}
	return nil
}

// Undelivered reports whether a saved answer has not reached any turn yet.
func (s *SupervisorState) Undelivered() bool {
	return s != nil && slices.ContainsFunc(s.Decisions, func(d SupervisorDecision) bool { return !d.Delivered })
}

func (s *SupervisorState) Receipt(requestID string) *SupervisorReceipt {
	if s == nil {
		return nil
	}
	for i := range s.Receipts {
		if s.Receipts[i].RequestID == requestID {
			return &s.Receipts[i]
		}
	}
	return nil
}

func (s *SupervisorState) Clone() *SupervisorState {
	if s == nil {
		return nil
	}
	out := *s
	if s.Wait != nil {
		w := *s.Wait
		w.Children = slices.Clone(s.Wait.Children)
		out.Wait = &w
	}
	if s.Ready != nil {
		r := *s.Ready
		out.Ready = &r
	}
	if s.Question != nil {
		q := *s.Question
		out.Question = &q
	}
	if s.Publication != nil {
		p := *s.Publication
		out.Publication = &p
	}
	if s.Verified != nil {
		v := *s.Verified
		out.Verified = &v
	}
	out.Decisions = slices.Clone(s.Decisions)
	out.Retries = slices.Clone(s.Retries)
	out.Takeovers = slices.Clone(s.Takeovers)
	out.Receipts = slices.Clone(s.Receipts)
	return &out
}

// Transferable keeps what another board may reuse: operator answers, the open
// question and turn history. Publication approval, receipts, waits and
// verification name this board's workspace, so a transfer drops them.
func (s *SupervisorState) Transferable() *SupervisorState {
	out := s.Clone()
	if out == nil {
		return nil
	}
	out.Wait, out.Ready, out.Publication, out.Receipts, out.Verified = nil, nil, nil, nil, nil
	return out
}
