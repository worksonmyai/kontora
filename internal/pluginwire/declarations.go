package pluginwire

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

type CommandDescriptor struct {
	ID           string            `json:"id"`
	Label        string            `json:"label"`
	Scope        string            `json:"scope"`
	Confirmation string            `json:"confirmation,omitempty"`
	Timeout      string            `json:"timeout,omitempty"`
	Effects      []string          `json:"effects,omitempty"`
	Fields       []Field           `json:"fields"`
	Result       []Field           `json:"result"`
	Refusals     map[string]string `json:"refusals,omitempty"`
}

type ViewDescriptor struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"`
	Commands []string `json:"commands,omitempty"`
}

var ErrHookDecision = errors.New("plugin hook must return nil or a boolean")

type HookDescriptor struct {
	ID        string `json:"id"`
	Event     string `json:"event"`
	OnFailure string `json:"on_failure"`
	Timeout   string `json:"timeout,omitempty"`
}

type ScheduleDescriptor struct {
	ID       string `json:"id"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
}

type SubscriptionDescriptor struct {
	ID      string `json:"id"`
	Event   string `json:"event"`
	Durable bool   `json:"durable"`
	Timeout string `json:"timeout,omitempty"`
}

func HostFeatures() []string {
	return []string{"actions", "channels", "commands", "durable_events", "events", "hooks", "permissions", "schedules", "views", "waits", "workflow_inputs"}
}

func (d Descriptor) ValidateRequirements() error {
	features := HostFeatures()
	if err := CheckList("required_features", d.RequiredFeatures, func(s string) bool { return slices.Contains(features, s) }); err != nil {
		return err
	}
	if d.MinHostVersion != "" && !semver.IsValid("v"+strings.TrimPrefix(d.MinHostVersion, "v")) {
		return fmt.Errorf("invalid min_host_version %q", d.MinHostVersion)
	}
	return nil
}

// The parent knows the release version. The worker starts before main sets it.
func (d Descriptor) CheckHost(version string) error {
	if err := d.ValidateRequirements(); err != nil || d.MinHostVersion == "" {
		return err
	}
	minVersion := "v" + strings.TrimPrefix(d.MinHostVersion, "v")
	host := "v" + strings.TrimPrefix(version, "v")
	if !semver.IsValid(host) || semver.Compare(host, minVersion) < 0 {
		return fmt.Errorf("plugin requires Kontora %s or newer; host version is %q", d.MinHostVersion, version)
	}
	return nil
}

func CheckList(name string, values []string, valid func(string) bool) error {
	seen := make(map[string]bool, len(values))
	for _, s := range values {
		if !valid(s) {
			return fmt.Errorf("%s: unsupported value %q", name, s)
		}
		if seen[s] {
			return fmt.Errorf("%s: duplicate value %q", name, s)
		}
		seen[s] = true
	}
	return nil
}

const (
	LocalIDPattern      = `^[a-z][a-z0-9]*([-_][a-z0-9]+)*$`
	MaxLocalIDLength    = 64
	MaxCommandTextRunes = 512
)

var localID = regexp.MustCompile(LocalIDPattern)

func ValidLocalID(id string) bool { return len(id) <= MaxLocalIDLength && localID.MatchString(id) }

var ErrLegacyNeeds = errors.New("API 2 does not support needs; declare inputs and bind them on the node")

// ValidateWorkflowDeclarations checks what a mode supports. Config validates
// the subset of inputs bound to a particular workflow node.
func (d Descriptor) ValidateWorkflowDeclarations() error {
	validate := func(inputs, needs []string) error {
		if d.APIVersion == 2 {
			if len(needs) != 0 {
				return ErrLegacyNeeds
			}
			return CheckList("inputs", inputs, ValidWorkflowInput)
		}
		if len(inputs) != 0 {
			return errors.New("inputs require API 2")
		}
		for _, need := range needs {
			if need != "worktree" && need != "commit" {
				return fmt.Errorf("unknown need %q: use worktree or commit", need)
			}
		}
		return nil
	}
	for _, w := range d.WaitModes {
		if err := validate(w.Inputs, w.Needs); err != nil {
			return fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
	}
	for _, a := range d.Actions {
		if err := validate(a.Inputs, nil); err != nil {
			return fmt.Errorf("action %q: %w", a.Name, err)
		}
	}
	return nil
}

func ValidWorkflowInput(s string) bool {
	switch s {
	case "worktree", "commit", "delivery.commit", "previous.outputs":
		return true
	}
	return false
}

func (c CommandDescriptor) Validate() error {
	if !validWebViewLabel(c.Label) || !plainDisplayText(c.Label) {
		return fmt.Errorf("label must contain 1 to %d characters of plain text", maxWebViewLabelRunes)
	}
	if c.Scope != "ticket" && c.Scope != "board" {
		return fmt.Errorf("scope must be ticket or board; got %q", c.Scope)
	}
	plain := func(s string) bool {
		return s != "" && strings.TrimSpace(s) == s && utf8.ValidString(s) && utf8.RuneCountInString(s) <= MaxCommandTextRunes &&
			plainDisplayText(s)
	}
	if c.Confirmation != "" && !plain(c.Confirmation) {
		return fmt.Errorf("confirmation must be plain text of at most %d characters", MaxCommandTextRunes)
	}
	for id, message := range c.Refusals {
		if !ValidLocalID(id) {
			return fmt.Errorf("refusals: invalid id %q", id)
		}
		if !plain(message) {
			return fmt.Errorf("refusals[%q] must be nonblank plain text of at most %d characters without surrounding whitespace", id, MaxCommandTextRunes)
		}
	}
	return CheckList("effects", c.Effects, plain)
}

func (v ViewDescriptor) Validate(commands map[string]bool) error {
	if !validWebViewLabel(v.Label) || !plainDisplayText(v.Label) {
		return fmt.Errorf("label must contain 1 to %d characters of plain text", maxWebViewLabelRunes)
	}
	switch v.Kind {
	case "page", "board_filter", "queue", "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence", "today_widget", "settings", "command_menu":
	default:
		return fmt.Errorf("unknown view kind %q", v.Kind)
	}
	return CheckList("commands", v.Commands, func(id string) bool { return commands[id] })
}

func (s SubscriptionDescriptor) Validate() error {
	switch s.Event {
	case "ticket_created", "status_changed", "worktree_removed", "ticket_updated", "note_added", "worktree_created",
		"stage_started", "stage_completed", "stage_failed", "wait_entered", "wait_released", "workflow_completed",
		"outputs_published", "automation_completed":
		return nil
	}
	return fmt.Errorf("unknown subscription event %q", s.Event)
}
