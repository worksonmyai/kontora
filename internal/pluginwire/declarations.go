package pluginwire

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

type CommandDescriptor struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Scope        string   `json:"scope"`
	Confirmation string   `json:"confirmation,omitempty"`
	Timeout      string   `json:"timeout,omitempty"`
	Effects      []string `json:"effects,omitempty"`
	Fields       []Field  `json:"fields"`
	Result       []Field  `json:"result"`
}

type ViewDescriptor struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"`
	Commands []string `json:"commands,omitempty"`
}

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

var localID = regexp.MustCompile(`^[a-z][a-z0-9]*([-_][a-z0-9]+)*$`)

func ValidLocalID(id string) bool { return len(id) <= 64 && localID.MatchString(id) }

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
		return s != "" && strings.TrimSpace(s) == s && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 512 &&
			plainDisplayText(s)
	}
	if c.Confirmation != "" && !plain(c.Confirmation) {
		return fmt.Errorf("confirmation must be plain text of at most 512 characters")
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
