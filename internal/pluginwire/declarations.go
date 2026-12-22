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
	Job          string            `json:"job,omitempty"`
	Confirmation string            `json:"confirmation,omitempty"`
	Timeout      string            `json:"timeout,omitempty"`
	Effects      []string          `json:"effects,omitempty"`
	Fields       []Field           `json:"fields"`
	Result       []Field           `json:"result"`
	Refusals     map[string]string `json:"refusals,omitempty"`
}

type ViewDescriptor struct {
	ID       string     `json:"id"`
	Label    string     `json:"label"`
	Kind     string     `json:"kind"`
	Commands []string   `json:"commands,omitempty"`
	Features []string   `json:"features,omitempty"`
	Query    *ViewQuery `json:"query,omitempty"`
	Toolbar  bool       `json:"toolbar,omitempty"`
}

type ViewQuery struct {
	Filters  []string `json:"filters,omitempty"`
	Sort     []string `json:"sort,omitempty"`
	PageSize int      `json:"page_size"`
}

const MaxViewPageSize = 100

func (q ViewQuery) Validate() error {
	if q.PageSize < 1 || q.PageSize > MaxViewPageSize {
		return fmt.Errorf("page_size must be between 1 and %d", MaxViewPageSize)
	}
	if err := CheckList("filters", q.Filters, func(s string) bool { return s == "text" || s == "project" || s == "status" }); err != nil {
		return err
	}
	return CheckList("sort", q.Sort, func(s string) bool { return s == "title" || s == "created_at" })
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
	Event   string `json:"event,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Durable bool   `json:"durable"`
	Timeout string `json:"timeout,omitempty"`
}

const viewControls = "view_controls"

func HostFeatures() []string {
	return []string{"actions", "channels", "collections", "commands", "durable_events", "events", "hooks", "jobs", "permissions", "plugin_events", "plugin_tools", "providers", "review_report", "rich_views", "schedules", "state_store", telegramHandlers, "ticket_fields", viewControls, "view_queries", "views", "waits", "workflow_bindings", "workflow_inputs"}
}

func (d Descriptor) ValidateRequirements() error {
	features := HostFeatures()
	if err := CheckList("required_features", d.RequiredFeatures, func(s string) bool { return slices.Contains(features, s) }); err != nil {
		return err
	}
	if err := d.checkTicketFieldFeature(); err != nil {
		return err
	}
	if err := d.checkCollectionFeature(); err != nil {
		return err
	}
	if len(d.Tools) != 0 && !slices.Contains(d.RequiredFeatures, "plugin_tools") {
		return errors.New("tools require plugin_tools in required_features")
	}
	if err := d.validateTelegramHandlers(); err != nil {
		return err
	}
	if err := d.validateJobs(); err != nil {
		return err
	}
	for _, view := range d.Views {
		if (len(view.Features) != 0 || view.Query != nil || view.Toolbar) && d.APIVersion != 2 {
			return fmt.Errorf("view %q: features require API 2", view.ID)
		}
		if err := view.validateFeatures(); err != nil {
			return fmt.Errorf("view %q: %w", view.ID, err)
		}
		if view.Query != nil {
			if !slices.Contains(d.RequiredFeatures, "view_queries") {
				return fmt.Errorf("view %q: query requires view_queries in required_features", view.ID)
			}
			if !slices.Contains(d.Permissions, "tickets.read") {
				return fmt.Errorf("view %q: query requires tickets.read in permissions", view.ID)
			}
		}
		for _, feature := range view.Features {
			if !slices.Contains(d.RequiredFeatures, feature) {
				return fmt.Errorf("view %q requires %s in required_features", view.ID, feature)
			}
		}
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
	validate := func(inputs, needs, ports []string, produces, accepts map[string]Contract) error {
		if d.APIVersion == 2 {
			if len(needs) != 0 {
				return ErrLegacyNeeds
			}
			if err := CheckList("inputs", inputs, ValidWorkflowInput); err != nil {
				return err
			}
			return validateContracts(ports, produces, accepts)
		}
		if produces != nil || accepts != nil {
			return errors.New("produces and accepts require API 2")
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
		if err := validate(w.Inputs, w.Needs, w.Ports, w.Produces, w.Accepts); err != nil {
			return fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
	}
	for _, a := range d.Actions {
		if err := validate(a.Inputs, nil, a.Ports, a.Produces, a.Accepts); err != nil {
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

func validCallbackText(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= MaxCommandTextRunes && plainDisplayText(s)
}

func (c CommandDescriptor) Validate() error {
	if !validWebViewLabel(c.Label) || !plainDisplayText(c.Label) {
		return fmt.Errorf("label must contain 1 to %d characters of plain text", maxWebViewLabelRunes)
	}
	if c.Scope != "ticket" && c.Scope != "board" {
		return fmt.Errorf("scope must be ticket or board; got %q", c.Scope)
	}
	if c.Confirmation != "" && !validCallbackText(c.Confirmation) {
		return fmt.Errorf("confirmation must be plain text of at most %d characters", MaxCommandTextRunes)
	}
	if c.Job != "" {
		if !ValidLocalID(c.Job) {
			return fmt.Errorf("invalid job name %q", c.Job)
		}
		if c.Scope != "board" || c.Confirmation == "" {
			return errors.New("job commands require board scope and confirmation")
		}
	}
	for id, message := range c.Refusals {
		if !ValidLocalID(id) {
			return fmt.Errorf("refusals: invalid id %q", id)
		}
		if !validCallbackText(message) {
			return fmt.Errorf("refusals[%q] must be nonblank plain text of at most %d characters without surrounding whitespace", id, MaxCommandTextRunes)
		}
	}
	return CheckList("effects", c.Effects, validCallbackText)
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
	if err := v.validateFeatures(); err != nil {
		return err
	}
	return CheckList("commands", v.Commands, func(id string) bool { return commands[id] })
}

func (v ViewDescriptor) validateFeatures() error {
	if (v.Query != nil || v.Toolbar) && v.Kind != "page" {
		return errors.New("query and toolbar are only supported on page views")
	}
	if v.Query != nil {
		if err := v.Query.Validate(); err != nil {
			return fmt.Errorf("query: %w", err)
		}
	}
	if len(v.Features) == 0 {
		return nil
	}
	switch v.Kind {
	case "page", "queue", "ticket_panel", "ticket_tab", "workflow_evidence":
		return CheckList("features", v.Features, func(feature string) bool {
			switch feature {
			case viewControls:
				return true
			case "review_report":
				return v.Kind == "workflow_evidence" && slices.Contains(v.Features, viewControls)
			case "rich_views":
				return v.Kind == "page" || v.Kind == "ticket_tab"
			case "view_queries":
				return v.Query != nil
			}
			return false
		})
	default:
		return fmt.Errorf("view kind %q does not support view features", v.Kind)
	}
}

func (s SubscriptionDescriptor) Validate() error {
	switch {
	case (s.Event == "") == (s.Topic == ""):
		return errors.New("subscription requires exactly one of event or topic")
	case s.Event != "" && !lifecycleEvent(s.Event):
		return fmt.Errorf("unknown subscription event %q", s.Event)
	case s.Topic != "" && !ValidTopic(s.Topic):
		return fmt.Errorf("invalid or reserved topic %q", s.Topic)
	case s.Topic != "" && !s.Durable:
		return errors.New("topic subscriptions require durable = true")
	}
	return nil
}
