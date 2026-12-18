package automation

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/event"
)

var (
	ErrValidation  = errors.New("invalid automation")
	ErrConflict    = errors.New("automation revision or request conflict")
	ErrNotFound    = errors.New("automation not found")
	ErrUnavailable = errors.New("automation storage unavailable")
)

type Spec struct {
	Name       string    `json:"name" yaml:"name"`
	Prompt     string    `json:"prompt" yaml:"prompt"`
	Path       string    `json:"path" yaml:"path"`
	Agent      string    `json:"agent" yaml:"agent"`
	Model      string    `json:"model" yaml:"model"`
	Schedule   string    `json:"schedule" yaml:"schedule"`
	Timezone   string    `json:"timezone" yaml:"timezone"`
	Workspace  string    `json:"workspace" yaml:"workspace"`
	Overlap    string    `json:"overlap" yaml:"overlap"`
	Timeout    string    `json:"timeout" yaml:"timeout"`
	Enabled    bool      `json:"enabled" yaml:"enabled"`
	On         []Trigger `json:"on,omitempty" yaml:"on,omitempty"`
	BotID      string    `json:"bot_id,omitempty" yaml:"bot_id,omitempty"`
	Unattended bool      `json:"unattended,omitempty" yaml:"unattended,omitempty"`
}

const (
	MaxTriggers  = 16
	MaxInputSize = 64 * 1024
)

type Trigger struct {
	Event   string   `json:"event" yaml:"event"`
	To      []string `json:"to,omitempty" yaml:"to,omitempty"`
	From    []string `json:"from,omitempty" yaml:"from,omitempty"`
	Project string   `json:"project,omitempty" yaml:"project,omitempty"`
}

func (t Trigger) validate() error {
	kind := event.Kind(t.Event)
	if kind != event.TicketCreated && kind != event.StatusChanged && kind != event.WorktreeRemoved {
		return validation("unknown event %q", t.Event)
	}
	if (len(t.To) != 0 || len(t.From) != 0) && kind != event.StatusChanged {
		return validation("to and from are only valid for %s", event.StatusChanged)
	}
	for _, statuses := range [][]string{t.To, t.From} {
		for _, status := range statuses {
			if !statusPattern.MatchString(status) {
				return validation("invalid status filter %q", status)
			}
		}
	}
	return nil
}

func (s Spec) Normalize() Spec {
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	if s.Workspace == "" {
		s.Workspace = "worktree"
	}
	if s.Overlap == "" {
		s.Overlap = "skip"
	}
	if s.Timeout == "" {
		s.Timeout = "30m"
	}
	if len(s.On) == 0 {
		s.On = nil
	} else {
		on := slices.Clone(s.On)
		for i := range on {
			if len(on[i].To) == 0 {
				on[i].To = nil
			}
			if len(on[i].From) == 0 {
				on[i].From = nil
			}
		}
		s.On = on
	}
	return s
}

func (s Spec) Equal(other Spec) bool {
	return s.Name == other.Name && s.Prompt == other.Prompt && s.Path == other.Path &&
		s.Agent == other.Agent && s.Model == other.Model && s.Schedule == other.Schedule &&
		s.Timezone == other.Timezone && s.Workspace == other.Workspace && s.Overlap == other.Overlap &&
		s.Timeout == other.Timeout && s.Enabled == other.Enabled && s.BotID == other.BotID && s.Unattended == other.Unattended &&
		slices.EqualFunc(s.On, other.On, func(a, b Trigger) bool {
			return a.Event == b.Event && a.Project == b.Project && slices.Equal(a.To, b.To) && slices.Equal(a.From, b.From)
		})
}

func (s Spec) clone() Spec {
	s.On = slices.Clone(s.On)
	for i := range s.On {
		s.On[i].To = slices.Clone(s.On[i].To)
		s.On[i].From = slices.Clone(s.On[i].From)
	}
	return s
}

func (s Spec) Validate() error {
	s = s.Normalize()
	for _, f := range []struct {
		name, value         string
		limit               int
		multiline, required bool
	}{
		{"name", s.Name, 200, false, true}, {"prompt", s.Prompt, 65536, true, true},
		{"path", s.Path, 4096, false, true}, {"agent", s.Agent, 200, false, true},
		{"model", s.Model, 200, false, false},
	} {
		if !textValid(f.value, f.limit, f.multiline) || (f.required && strings.TrimSpace(f.value) == "") {
			return validation("invalid %s", f.name)
		}
	}
	if s.Unattended && s.BotID == "" {
		return validation("unattended requires bot_id")
	}
	if s.Workspace != "worktree" && s.Workspace != "repo" {
		return validation("workspace must be worktree or repo")
	}
	if s.Overlap != "skip" && s.Overlap != "queue" && s.Overlap != "replace" {
		return validation("overlap must be skip, queue or replace")
	}
	if d, err := time.ParseDuration(s.Timeout); err != nil || d <= 0 {
		return validation("timeout must be a positive duration")
	}
	if s.Schedule == "" && len(s.On) == 0 {
		return validation("a schedule or on trigger is required")
	}
	if len(s.On) > MaxTriggers {
		return validation("on accepts at most %d triggers", MaxTriggers)
	}
	for i, trigger := range s.On {
		if err := trigger.validate(); err != nil {
			return fmt.Errorf("on[%d]: %w", i, err)
		}
	}
	_, err := Compile(s.Schedule, s.Timezone)
	return err
}

type Definition struct {
	Spec
	ID            string      `json:"id"`
	Key           string      `json:"key"`
	Revision      uint64      `json:"revision"`
	CreatedAt     time.Time   `json:"created_at"`
	Next          time.Time   `json:"next"`
	NextRuns      []time.Time `json:"next_runs"`
	ScheduleHuman string      `json:"schedule_human"`
	Project       string      `json:"project"`
	Running       bool        `json:"running"`
	CurrentRun    *Run        `json:"current_run"`
	LastRun       *Run        `json:"last_run"`
	RunsTotal     int         `json:"runs_total"`
	SuccessRate   *float64    `json:"success_rate"`
	AvgWall       *float64    `json:"avg_wall"`
	Spend30d      *string     `json:"spend_30d"`
	PricedRuns    int         `json:"priced_runs"`
	TrackedRuns   int         `json:"tracked_runs"`
}

type EventDefinition struct {
	ID, Key  string
	Revision uint64
	On       []Trigger
}

type SchedulingRow struct {
	ID, Key, Schedule, Timezone string
	Enabled                     bool
	Next                        time.Time
	Ready                       Run
}

type AllocationOptions struct {
	Plugin string
	Input  json.RawMessage
	// TriggerChain contains ancestor automation IDs and plugin:<key> actors.
	TriggerChain []string
	// Callbacks run inside the allocation transaction and must not call the store.
	// Decide receives unfinished runs newest first.
	Decide func(overlap string, unfinished []Run) Admission
	// NumberFloor accounts for existing artifacts outside this store.
	NumberFloor func(key string, spec Spec) uint64
	// Prepare freezes launch inputs for a new, non-skipped run before replacing
	// any older runs. Failure consumes the receipt as a terminal failed run.
	Prepare func(run Run) (PreparedRun, error)
	// Completion selects durable subscribers for each run that ends during admission.
	Completion CompletionFunc
}

type PreparedRun struct {
	Bot                 *BotContext
	LogPath, ResultPath string
}

type Admission struct {
	SkipReason string
	Supersede  []uint64
	StopQueued []uint64
	Input      json.RawMessage
}

type BotContext struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Brief          string `json:"brief"`
	MemoryRevision uint64 `json:"memory_revision"`
	Memory         string `json:"memory"`
}

type Run struct {
	AutomationID     string          `json:"automation_id"`
	Key              string          `json:"key"`
	N                uint64          `json:"n"`
	Revision         uint64          `json:"revision"`
	InvocationID     string          `json:"invocation_id"`
	Phase            string          `json:"phase"`
	Outcome          string          `json:"outcome"`
	Trigger          string          `json:"trigger"`
	ScheduledFor     time.Time       `json:"scheduled_for"`
	AcceptedAt       time.Time       `json:"accepted_at"`
	StartedAt        time.Time       `json:"started_at"`
	CompletedAt      time.Time       `json:"completed_at"`
	ExitCode         *int            `json:"exit_code"`
	ObservedExitCode *int            `json:"observed_exit_code"`
	Result           string          `json:"result"`
	Cost             *string         `json:"cost"`
	Spec             Spec            `json:"spec"`
	Session          string          `json:"session"`
	Window           string          `json:"window"`
	WindowID         string          `json:"window_id"`
	SessionID        string          `json:"session_id"`
	SessionDir       string          `json:"session_dir"`
	Worktree         string          `json:"worktree"`
	Branch           string          `json:"branch"`
	BaseCommit       string          `json:"base_commit"`
	LogPath          string          `json:"log_path"`
	ResultPath       string          `json:"result_path"`
	StopReason       string          `json:"stop_reason"`
	Termination      string          `json:"termination"`
	Input            json.RawMessage `json:"input,omitempty"`
	// TriggerChain is immutable ancestry persisted only in the store snapshot.
	TriggerChain []string `json:"-" yaml:"-"`
	// Private context is serialized only in the store snapshot, not in run responses.
	Bot *BotContext `json:"-" yaml:"-"`
	// DefinitionRevision binds the frozen bot grant to the admitted definition.
	// Revision above changes with the run's lifecycle and cannot serve this purpose.
	DefinitionRevision uint64 `json:"-" yaml:"-"`
}

func ValidateInput(input json.RawMessage) error {
	if len(input) > MaxInputSize {
		return validation("input exceeds 64 KiB")
	}
	if len(input) != 0 && (!utf8.Valid(input) || !json.Valid(input)) {
		return validation("input must be valid JSON")
	}
	return nil
}

type LogLine struct {
	At     time.Time `json:"at"`
	Source string    `json:"source"`
	Kind   string    `json:"kind"`
	Text   string    `json:"text"`
}

var (
	keyPattern    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	statusPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

func ValidateKey(key string) error {
	if len(key) > 100 || !keyPattern.MatchString(key) {
		return validation("key must be a lowercase kebab-case name (max 100 bytes)")
	}
	return nil
}

func validation(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrValidation, fmt.Sprintf(format, args...))
}
func textValid(s string, limit int, multiline bool) bool {
	return utf8.ValidString(s) && len(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\r' && r != '\t'))
	})
}
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func IsID(id string) bool { return validID(id) }

func validID(id string) bool {
	if !strings.HasPrefix(id, "aut-") {
		return false
	}
	b, err := hex.DecodeString(id[4:])
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}
func validInstant(t time.Time) bool { return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 }
func cloneRun(r Run) Run {
	r.Spec = r.Spec.clone()
	r.Input = bytes.Clone(r.Input)
	r.TriggerChain = slices.Clone(r.TriggerChain)
	if r.Bot != nil {
		r.Bot = new(*r.Bot)
	}
	if r.ExitCode != nil {
		r.ExitCode = new(*r.ExitCode)
	}
	if r.ObservedExitCode != nil {
		r.ObservedExitCode = new(*r.ObservedExitCode)
	}
	if r.Cost != nil {
		r.Cost = new(*r.Cost)
	}
	return r
}
