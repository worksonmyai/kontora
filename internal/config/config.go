package config

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pluginwire"

	"gopkg.in/yaml.v3"
)

type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	dur, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = dur
	return nil
}

func (d Duration) MarshalYAML() (any, error) {
	return d.String(), nil
}

// PerAgent is a setting that may differ between agents. It reads either a bare
// value that applies to every agent, or a map from agent name or agent kind to
// a value, because a setting is not always portable: a model name that claude
// takes as "haiku" is "anthropic/claude-haiku-4-5" to pi.
type PerAgent struct {
	Any     string
	ByAgent map[string]string
}

func (m *PerAgent) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		return value.Decode(&m.Any)
	}
	if value.Kind == yaml.MappingNode {
		return value.Decode(&m.ByAgent)
	}
	return fmt.Errorf("invalid value on line %d: want one value or a map of agent name or agent kind to a value", value.Line)
}

// MarshalYAML keeps `kontora config` output loadable: the printed config is
// decoded with KnownFields(true), so a shape this type cannot read back would
// make the output a broken paste target.
func (m PerAgent) MarshalYAML() (any, error) {
	if len(m.ByAgent) > 0 {
		return m.ByAgent, nil
	}
	if m.Any != "" {
		return m.Any, nil
	}
	return nil, nil
}

// For returns the value configured for one agent, or "" when none applies.
// An exact agent name wins over the agent's kind, so a map can name one agent
// among several of the same kind.
func (m PerAgent) For(agentName string, a Agent) string {
	if v, ok := m.ByAgent[agentName]; ok {
		return v
	}
	if kind := a.Kind(); kind != "" {
		if v, ok := m.ByAgent[kind]; ok {
			return v
		}
	}
	return m.Any
}

type Config struct {
	lockPath                  string
	catalog                   Catalog
	assistantWorkdirDefaulted bool

	TicketsDir                   string                        `yaml:"tickets_dir"`
	SecondaryTicketsDirs         []SecondaryTicketsDir         `yaml:"secondary_tickets_dirs"`
	BranchPrefix                 string                        `yaml:"branch_prefix"`
	BranchNaming                 BranchNaming                  `yaml:"branch_naming"`
	WorktreesDir                 string                        `yaml:"worktrees_dir"`
	LogsDir                      string                        `yaml:"logs_dir"`
	AttachmentsDir               string                        `yaml:"attachments_dir,omitempty"`
	PluginsDir                   string                        `yaml:"plugins_dir,omitempty"`
	Plugins                      map[string]Plugin             `yaml:"plugins,omitempty"`
	TicketFields                 pluginwire.TicketFieldCatalog `yaml:"-" json:"-"` // Immutable after validation.
	Editor                       string                        `yaml:"editor"`
	Pager                        string                        `yaml:"pager"`
	DefaultAgent                 string                        `yaml:"default_agent"`
	DefaultPipeline              string                        `yaml:"default_pipeline"`
	MinFreeDiskMiB               *int                          `yaml:"min_free_disk_mib"`
	MaxConcurrentAgents          int                           `yaml:"max_concurrent_agents"`
	MaxConcurrentEpicSupervisors int                           `yaml:"max_concurrent_epic_supervisors"`
	AutoPickUp                   *bool                         `yaml:"auto_pick_up"`
	InstanceName                 string                        `yaml:"instance_name"`
	InstanceColor                string                        `yaml:"instance_color,omitempty"`
	InstanceNameSynthetic        bool                          `yaml:"-"`
	Author                       string                        `yaml:"author"`
	TmuxSession                  string                        `yaml:"tmux_session"`
	Web                          Web                           `yaml:"web"`
	PocketIDConfigPath           string                        `yaml:"pocket_id,omitempty"`
	RemoteServers                []RemoteServer                `yaml:"remote_servers,omitempty" json:"-"`
	RemoteAccess                 RemoteAccess                  `yaml:"remote_access,omitempty" json:"-"`
	Agents                       map[string]Agent              `yaml:"agents"`
	Stages                       map[string]Stage              `yaml:"stages"`
	Pipelines                    map[string]PipelineDefinition `yaml:"pipelines"`
	Templates                    map[string]TicketTemplate     `yaml:"templates,omitempty"`
	Projects                     map[string]Project            `yaml:"projects"`
	Automations                  map[string]automation.Spec    `yaml:"automations"`
	Bots                         map[string]BotProfile         `yaml:"bots,omitempty"`
	Statuses                     []string                      `yaml:"statuses"`
	Environment                  map[string]string             `yaml:"environment"`
	Hooks                        Hooks                         `yaml:"hooks"`
	Plannotator                  Plannotator                   `yaml:"plannotator"`
	Assistant                    Assistant                     `yaml:"assistant"`
	Metrics                      Metrics                       `yaml:"metrics"`
	Notifications                Notifications                 `yaml:"notifications"`

	// SummaryModel selects the model the final summary pass runs with, resolved
	// against the agent that ran the last stage. It is one top-level field rather
	// than a per-stage one because the final summary is the only pass that spawns
	// an agent of its own: a run summary is written in-band by the stage agent.
	SummaryModel PerAgent `yaml:"summary_model"`

	// SummaryEffort selects the reasoning effort of that same pass, resolved the
	// same way. It overrides the agent's own effort.
	SummaryEffort PerAgent `yaml:"summary_effort"`

	SummaryPrompt string `yaml:"summary_prompt,omitempty"`

	// SystemPrompt replaces the built-in brief appended to every stage agent's
	// own system prompt. See defaultStageBrief for what the built-in one states.
	// Agents that take no such flag are given nothing either way.
	SystemPrompt string `yaml:"system_prompt"`

	// ResumePrompt replaces the built-in prompt sent to an agent whose stage a
	// daemon restart interrupted. It is a stage prompt template with the same
	// `{{ .Ticket.* }}` fields.
	ResumePrompt string `yaml:"resume_prompt"`

	// AnnotationPrompt replaces the built-in prompt sent to the run a submitted
	// set of Plannotator annotations schedules. It is a stage prompt template. See
	// defaultAnnotationPrompt for the restrictions the built-in one states.
	AnnotationPrompt string `yaml:"annotation_prompt"`

	// ReworkIsBuiltin is true when the rework stage was injected by
	// applyDefaults. It flips to false when the user defines their own
	// `stages.rework:` block, signalling the daemon to leave routing to the
	// user's pipeline/on_success config.
	ReworkIsBuiltin bool `yaml:"-"`

	// RuntimeRevision orders snapshots published by the daemon. It is not saved to disk.
	RuntimeRevision int64 `yaml:"-"`
}

const (
	BranchNamingModeOff  = "off"
	BranchNamingModeSlug = "slug"

	// BranchNamingModeDefault is the mode an unset branch_naming.mode means.
	BranchNamingModeDefault = BranchNamingModeSlug
)

type BranchNaming struct {
	Mode string `yaml:"mode"`
}

type Plannotator struct {
	Binary     string   `yaml:"binary"`
	Timeout    Duration `yaml:"timeout"`
	ReviewsDir string   `yaml:"reviews_dir"`
}

// The autonomy modes an assistant thread can run in. They gate write-classified
// tool calls at the agent's tool boundary, not by prompt convention.
const (
	// AutonomyRead denies every write.
	AutonomyRead = "read"
	// AutonomyAsk holds a write until the user approves or skips it.
	AutonomyAsk = "ask"
	// AutonomyAuto allows a write without asking. Deleting a ticket is still
	// held: it is the one write with no cheap undo.
	AutonomyAuto = "auto"
)

// Autonomies lists the modes in escalating order, which is the order the UI
// offers them in.
var Autonomies = []string{AutonomyRead, AutonomyAsk, AutonomyAuto}

// Assistant configures the dashboard's assistant pane. An empty Agent disables
// model turns, but the companion inbox can run without one.
//
// The agent must be one whose Kind() is known, because a thread is one agent
// session — the first turn mints a session id and every later turn resumes it,
// and only claude and pi take flags for that.
type Assistant struct {
	Agent  string `yaml:"agent"`
	Model  string `yaml:"model"`
	Effort string `yaml:"effort"`
	// Workdir is the working directory every turn of every thread runs in.
	// Claude keys its session files by working directory, so a thread whose cwd
	// moved between turns could not resume. Defaults to TicketsDir.
	Workdir string `yaml:"workdir"`
	// Timeout bounds one turn.
	Timeout Duration `yaml:"timeout"`
	// Autonomy is the mode a new thread starts in.
	Autonomy string `yaml:"autonomy"`
	// Prompt replaces the built-in system brief.
	Prompt string `yaml:"prompt"`
	// Stream asks the agent for the message as it writes it, so the pane
	// renders prose before it completes. Unset means on: an opt-out, because a
	// claude that does not know the flag fails every turn and needs an escape
	// hatch.
	Stream    *bool     `yaml:"stream"`
	Companion Companion `yaml:"companion"`
}

// Companion configures observation independently of the assistant agent.
type Companion struct {
	Enabled bool   `yaml:"enabled"`
	Name    string `yaml:"name"`
}

// Enabled reports whether an assistant agent was chosen.
func (a Assistant) Enabled() bool { return a.Agent != "" }

func (a Assistant) StreamEnabled() bool { return a.Stream == nil || *a.Stream }

// Metrics configures OTLP metric export. Disabled by default: the daemon
// builds a no-op meter provider and records nothing.
type Metrics struct {
	Enabled *bool `yaml:"enabled"`
	// Endpoint is a bare host:port or a full URL. Empty leaves the address to
	// the SDK's own OTEL_EXPORTER_OTLP_* handling.
	Endpoint string            `yaml:"endpoint"`
	Headers  map[string]string `yaml:"headers"`
	Interval Duration          `yaml:"interval"`
	// Insecure sends over plain HTTP. An explicit scheme on Endpoint decides
	// instead; see ResolveInsecure.
	Insecure bool `yaml:"insecure"`
}

// EndpointScheme returns the URL scheme Endpoint states explicitly, lowercased,
// or "" for an empty endpoint or a bare host:port. url.Parse cannot tell those
// apart: it reads "localhost:4318" as scheme "localhost".
func (m Metrics) EndpointScheme() string {
	scheme, _, ok := strings.Cut(m.Endpoint, "://")
	if !ok {
		return ""
	}
	return strings.ToLower(scheme)
}

// ResolveInsecure reports whether the exporter talks plain HTTP, and whether
// the endpoint contradicts the insecure field. An explicit scheme wins, the
// same way the scheme of OTEL_EXPORTER_OTLP_ENDPOINT wins inside the exporter.
// Only `https://` together with `insecure: true` counts as a contradiction:
// insecure's zero value is false, so a plain `http://` endpoint under an unset
// insecure is the ordinary case, not a disagreement.
func (m Metrics) ResolveInsecure() (insecure, conflict bool) {
	switch m.EndpointScheme() {
	case "http":
		return true, false
	case "https":
		return false, m.Insecure
	default:
		return m.Insecure, false
	}
}

// Notifications configures outbound notification of ticket status changes.
// Which statuses a notification is sent for is per ticket, in its notify:
// frontmatter; this section says where they go and which origins may send.
type Notifications struct {
	Enabled    *bool `yaml:"enabled"`
	AllChanges bool  `yaml:"all_changes"`
	// Timeout bounds one delivery attempt, Attempts caps how many are made, and
	// Backoff is the wait before the second one, doubled for each after it.
	//
	// Attempts is a pointer so an explicit 0 is refused rather than replaced by
	// the default: somebody writing it means "do not retry", which is 1.
	Timeout  Duration                 `yaml:"timeout"`
	Attempts *int                     `yaml:"attempts"`
	Backoff  Duration                 `yaml:"backoff"`
	Channels map[string]NotifyChannel `yaml:"channels"`
	// Default names the channels a notification goes to when neither the ticket
	// nor its project names one.
	Default []string `yaml:"default"`
	// DefaultStatuses applies when neither the ticket nor its project chooses statuses.
	DefaultStatuses OptionalStatusList `yaml:"default_statuses,omitempty"`
}

// OptionalStatusList preserves explicit Off ([]) separately from an unset default.
type OptionalStatusList []string

func (s OptionalStatusList) IsZero() bool { return s == nil }

// Channel types a notification can be delivered over.
const (
	NotifyTelegram   = "telegram"
	NotifyMattermost = "mattermost"
	NotifyWebhook    = "webhook"
)

type NotifyChannel struct {
	Type string `yaml:"type"`
	// SecretEnv and SecretFile name where the credential comes from. What the
	// credential is depends on the type: the bot token for telegram, the whole
	// incoming-webhook URL for mattermost, an optional bearer token for
	// webhook. At most one of the two.
	SecretEnv  string            `yaml:"secret_env"`
	SecretFile string            `yaml:"secret_file"`
	URL        string            `yaml:"url"`              // webhook
	Method     string            `yaml:"method"`           // webhook, default POST
	Headers    map[string]string `yaml:"headers"`          // webhook
	ChatID     string            `yaml:"chat_id"`          // telegram
	Channel    string            `yaml:"channel"`          // mattermost override
	Review     *TelegramReview   `yaml:"review,omitempty"` // telegram
	With       json.RawMessage   `yaml:"-" json:"with,omitempty"`
	// The built-in channel decoder accepts Secret so validation can recommend
	// secret_env or secret_file.
	Secret string `yaml:"secret,omitempty"`
}

type Web struct {
	Enabled     *bool        `yaml:"enabled"`
	Host        string       `yaml:"host,omitempty"`
	ListenHosts []netip.Addr `yaml:"listen_hosts,omitempty"`
	Port        int          `yaml:"port"`
	// Theme is live-reloadable. An unset preference follows the browser's device.
	Theme string `yaml:"theme,omitempty"`
	// Token configures bearer authentication for /api/ and /ws/. An unset
	// source leaves the listener open unless KONTORA_WEB_TOKEN is set.
	Token WebTokenSource `yaml:"token"`
	// AllowedHosts extends the set of Host header values the server answers.
	// Loopback, the configured bind addresses and the machine hostname are always
	// accepted; anything else (a tailnet name, a reverse proxy's hostname) has
	// to be listed here or the request is refused as a DNS rebinding attempt.
	AllowedHosts []string `yaml:"allowed_hosts"`
	BBOrigin     string   `yaml:"bb_origin,omitempty"`
	// TrustLoopback lets direct loopback requests skip the token. A TCP proxy
	// on this machine makes its remote clients look like loopback ones.
	TrustLoopback bool `yaml:"trust_loopback,omitempty"`
}

const WebThemeSystem = "system"

func ValidateWebTheme(theme string) error {
	switch theme {
	case WebThemeSystem, "light", "dark":
		return nil
	default:
		return errors.New("web.theme must be system, light, or dark")
	}
}

// ThemePreference also supplies the default for configs constructed in Go.
func (w Web) ThemePreference() string {
	if ValidateWebTheme(w.Theme) != nil {
		return WebThemeSystem
	}
	return w.Theme
}

type Agent struct {
	Binary      string            `yaml:"binary"`
	Args        []string          `yaml:"args"`
	Environment map[string]string `yaml:"environment"`
	// FailurePatterns are regexes checked against agent output. A match pauses
	// the ticket even when the agent exited cleanly.
	// When unset, DefaultFailurePatterns apply; set an explicit list to override
	// them, or [] to disable pattern matching. Claude and pi also get structural
	// detection from their session JSONL regardless.
	FailurePatterns []string `yaml:"failure_patterns"`
	// Effort is the reasoning effort every stage this agent runs starts from,
	// unless the stage overrides it. Only claude and pi take a flag for it; any
	// other agent rejects the field at load.
	Effort string `yaml:"effort"`
	// Resume, when false, makes every stage this agent runs start a new
	// conversation even after a daemon restart interrupted one. Unset means
	// resume is on for Claude and pi, the two CLIs whose resume flags Kontora
	// knows. Any other agent ignores this field and always starts fresh.
	Resume *bool `yaml:"resume"`
	// CheckpointCompactionTokens enables phase-boundary compaction for pi and
	// claude when positive. Zero disables it.
	CheckpointCompactionTokens int `yaml:"checkpoint_compaction_tokens,omitempty"`
}

// wrapperBinaries are launcher commands that run the real agent binary after
// a "--" separator (e.g. `nono run --profile pi -- pi ...`, `op run -- pi ...`).
var wrapperBinaries = map[string]bool{"nono": true, "op": true}

// effectiveBinary returns the binary that actually runs the agent. When the
// configured binary is a known wrapper, the first argument after the "--"
// separator is the real agent binary.
func (a Agent) effectiveBinary() string {
	if !wrapperBinaries[filepath.Base(a.Binary)] {
		return a.Binary
	}
	for i, arg := range a.Args {
		if arg == "--" && i+1 < len(a.Args) {
			return a.Args[i+1]
		}
	}
	return a.Binary
}

func (a Agent) IsClaude() bool {
	return filepath.Base(a.effectiveBinary()) == "claude"
}

func (a Agent) IsPi() bool {
	return filepath.Base(a.effectiveBinary()) == "pi"
}

// The agent CLIs Kontora knows the flags of. Any other agent has no kind.
const (
	AgentKindClaude = "claude"
	AgentKindPi     = "pi"
)

// Kind reports which CLI an agent runs, or "" when it is one Kontora does not
// know how to pass flags to.
func (a Agent) Kind() string {
	switch {
	case a.IsClaude():
		return AgentKindClaude
	case a.IsPi():
		return AgentKindPi
	}
	return ""
}

// effortFlag returns the flag this agent's CLI takes a reasoning effort on, or
// "" for an agent Kontora does not know the flags of.
func (a Agent) effortFlag() string {
	switch a.Kind() {
	case AgentKindClaude:
		return "--effort"
	case AgentKindPi:
		return "--thinking"
	}
	return ""
}

// agentArgsStart returns the index in Args where the arguments of the agent
// binary itself begin: everything after a wrapper's "--" separator, because the
// ones before it belong to nono or op. A wrapper without a separator owns
// nothing, which leaves the whole list to the agent.
func (a Agent) agentArgsStart() int {
	if !wrapperBinaries[filepath.Base(a.Binary)] {
		return 0
	}
	for i, arg := range a.Args {
		if arg == "--" {
			return i + 1
		}
	}
	return 0
}

// argsModel returns the model the agent's own arguments select, or "" when they
// select none.
func (a Agent) argsModel() string {
	args := a.Args[a.agentArgsStart():]
	for i, arg := range args {
		if arg == "--model" && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(arg, "--model="); ok {
			return v
		}
	}
	return ""
}

// argsEffort returns the reasoning effort the agent's own arguments select, or
// "" when they select none. The counterpart of argsModel for the flag this
// agent's CLI takes the level on.
func (a Agent) argsEffort() string {
	flag := a.effortFlag()
	if flag == "" {
		return ""
	}
	args := a.Args[a.agentArgsStart():]
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(arg, flag+"="); ok {
			return v
		}
	}
	return ""
}

// effortFor applies the fallbacks ArgsWith applies to a reasoning effort: the
// agent's own when the caller resolved none, and none at all for an agent whose
// CLI takes no flag for it.
func (a Agent) effortFor(effort string) string {
	if a.effortFlag() == "" {
		return ""
	}
	return cmp.Or(effort, a.Effort)
}

// Effective reports the model and the reasoning effort an invocation with these
// overrides actually runs with. An empty override falls back to the agent's own
// key, then to what its arguments already select; an agent whose CLI takes no
// effort flag runs with none. Both are empty only when nothing selects one,
// which is the agent CLI's own default rather than a value Kontora passes.
//
// The argument fallbacks live here rather than in ArgsWith, which returns the
// arguments untouched when it has nothing to select. Resolving them there would
// make it strip a flag the user already ordered and append it again, changing
// argument order for no change in what the CLI receives.
func (a Agent) Effective(model, effort string) (effModel, effEffort string) {
	effModel = cmp.Or(model, a.argsModel())
	if a.effortFlag() == "" {
		return effModel, ""
	}
	return effModel, cmp.Or(effort, a.Effort, a.argsEffort())
}

// ArgsWith returns the agent's arguments with the model and the reasoning
// effort selected. It replaces the configured `--model <v>`/`--model=<v>` and
// the same two forms of the effort flag rather than appending a second pair, so
// the result does not depend on how each CLI resolves a repeated flag. Only the
// segment after a wrapper's "--" is rewritten. The match is exact, so pi's
// `--models` cycling list is left alone.
//
// An empty effort falls back to the agent's own, so an agent default reaches
// every path that builds arguments. An effort for an agent that takes no flag
// for it is dropped here: Validate rejects the agent's own, and the caller,
// which knows the agent, rejects one a stage resolved.
func (a Agent) ArgsWith(model, effort string) []string {
	effort = a.effortFor(effort)
	effortFlag := a.effortFlag()
	if model == "" && effort == "" {
		return slices.Clone(a.Args)
	}

	agentOwned := a.agentArgsStart()
	out := make([]string, 0, len(a.Args)+4)
	out = append(out, a.Args[:agentOwned]...)
	for i := agentOwned; i < len(a.Args); i++ {
		switch arg := a.Args[i]; {
		case model != "" && arg == "--model":
			i++ // its value goes with it
		case model != "" && strings.HasPrefix(arg, "--model="):
		case effort != "" && arg == effortFlag:
			i++
		case effort != "" && strings.HasPrefix(arg, effortFlag+"="):
		default:
			out = append(out, arg)
		}
	}
	if model != "" {
		out = append(out, "--model", model)
	}
	if effort != "" {
		out = append(out, effortFlag, effort)
	}
	return out
}

// CheckEffort reports whether the agent can run the given model and reasoning
// effort together. It resolves the pair the way ArgsWith does, so an empty
// effort falls back to the agent's own and an empty model to the one the
// agent's arguments select.
//
// The one pair Kontora rejects is a pi effort against a model pattern that
// already carries a `:<level>` suffix. Both set pi's thinking level, and one
// config saying it twice is more likely a mistake than an order the user wants
// pi to resolve on its own.
func (a Agent) CheckEffort(model, effort string) error {
	model, effort = a.Effective(model, effort)
	if effort == "" || !a.IsPi() {
		return nil
	}
	// pi reads a pattern as `[provider/]id[:<thinking>]`, so only a colon after
	// the last path separator is a thinking level.
	id := model[strings.LastIndex(model, "/")+1:]
	if _, level, ok := strings.Cut(id, ":"); ok {
		return fmt.Errorf("effort %q and model %q both set pi's thinking level (%q): drop one", effort, model, level)
	}
	return nil
}

type Stage struct {
	Prompt  string   `yaml:"prompt"`
	Timeout Duration `yaml:"timeout"`
	// Model overrides the model the stage's agent runs with, so a cheap stage
	// need not duplicate an agent entry to change model.
	Model PerAgent `yaml:"model"`
	// Effort overrides the agent's own reasoning effort for the same reason.
	Effort      PerAgent          `yaml:"effort"`
	PluginTools map[string]string `yaml:"plugin_tools,omitempty" json:"plugin_tools,omitempty"`
}

// NoneSentinel is the literal pipeline or agent value that opts a ticket out of
// its project's default. Validate rejects a pipeline or an agent named "none",
// so the sentinel can never collide with a real definition.
const NoneSentinel = "none"

// ClearNone maps the sentinel to a blank value and passes everything else
// through, so every command that takes a pipeline or an agent name reads "none"
// the same way: leave the field empty.
func ClearNone(value string) string {
	if value == NoneSentinel {
		return ""
	}
	return value
}

// Project names a repository and the defaults that apply to its tickets.
// Every default is optional; an entry may set any of them, or none.
type Project struct {
	Path              string       `yaml:"path"`
	GitHubRepo        string       `yaml:"github_repo,omitempty"`
	ReviewEvidence    bool         `yaml:"review_evidence,omitempty"`
	Pipeline          string       `yaml:"pipeline"`
	EpicChildPipeline string       `yaml:"epic_child_pipeline"`
	Agent             string       `yaml:"agent"`
	ArtifactAgent     string       `yaml:"artifact_agent,omitempty"`
	Prefix            string       `yaml:"prefix"`
	BranchPrefix      string       `yaml:"branch_prefix"`
	BranchNaming      BranchNaming `yaml:"branch_naming"`
	Hooks             Hooks        `yaml:"hooks"`
	// Notify overrides global status defaults, including an explicit empty list.
	Notify OptionalStatusList `yaml:"notify,omitempty"`
	// NotifyChannels overrides notifications.default for tickets in this
	// repository. The sole entry "none" silences the project even when a global
	// default is set.
	NotifyChannels []string `yaml:"notify_channels"`
}

// Lifecycle events a hook can be attached to. The set is closed: an event name
// is a map key, so only validateHookSet can reject an unknown one.
const (
	HookWorktreeCreated = "worktree_created"
	HookStageStart      = "stage_start"
	HookStageEnd        = "stage_end"
	HookTicketCreated   = "ticket_created"
	HookStatusChanged   = "status_changed"
	HookWorktreeRemoved = "worktree_removed"
)

// What a hook's failure does to the ticket.
const (
	HookOnFailurePause = "pause"
	HookOnFailureWarn  = "warn"
)

const defaultHookTimeout = 5 * time.Minute

// hookOnFailureDefaults resolve an unset on_failure. A hook that prepares a run
// pauses the ticket when it fails, because the run would otherwise start
// without what it asked for; one that follows a run only warns, because the
// stage is already over and its outcome belongs to the pipeline.
var hookOnFailureDefaults = map[string]string{
	HookWorktreeCreated: HookOnFailurePause,
	HookStageStart:      HookOnFailurePause,
	HookStageEnd:        HookOnFailureWarn,
	HookTicketCreated:   HookOnFailureWarn,
	HookStatusChanged:   HookOnFailureWarn,
	HookWorktreeRemoved: HookOnFailureWarn,
}

func isAsyncHook(event string) bool {
	switch event {
	case HookTicketCreated, HookStatusChanged, HookWorktreeRemoved:
		return true
	default:
		return false
	}
}

// Hooks maps a lifecycle event to the commands that run at it, in order.
type Hooks map[string][]Hook

// Hook is one shell command run by /bin/sh at a lifecycle event.
type Hook struct {
	// Name labels the hook in logs and in the error a failure records. A hook
	// without one is labelled "<event>[<index>]".
	Name      string   `yaml:"name"`
	Run       string   `yaml:"run"`
	Timeout   Duration `yaml:"timeout"`
	OnFailure string   `yaml:"on_failure"`
}

// Fatal reports whether a failure of this hook at event pauses the ticket.
// It falls back to the event default rather than reading an unset on_failure as
// "warn", because a config built in memory never runs applyDefaults.
func (h Hook) Fatal(event string) bool {
	return h.onFailureOrDefault(event) == HookOnFailurePause
}

// onFailureOrDefault is the single place an unset on_failure is resolved, so
// applyDefaults and Fatal cannot drift apart.
func (h Hook) onFailureOrDefault(event string) string {
	if h.OnFailure == "" {
		return hookOnFailureDefaults[event]
	}
	return h.OnFailure
}

// TimeoutOrDefault returns the timeout this hook runs under, falling back for
// the same reason Fatal does.
func (h Hook) TimeoutOrDefault() time.Duration {
	if h.Timeout.Duration == 0 {
		return defaultHookTimeout
	}
	return h.Timeout.Duration
}

func (h Hooks) applyDefaults() {
	for event, hooks := range h {
		for i := range hooks {
			hooks[i].Timeout.Duration = hooks[i].TimeoutOrDefault()
			hooks[i].OnFailure = hooks[i].onFailureOrDefault(event)
		}
	}
}

type Pipeline []PipelineStep

type PipelineStep struct {
	Stage         string `yaml:"stage"`
	Agent         string `yaml:"agent"`
	OnSuccess     string `yaml:"on_success"`
	OnFailure     string `yaml:"on_failure"`
	MaxRetries    int    `yaml:"max_retries"`
	RunningStatus string `yaml:"running_status,omitempty"`
	FinalOutcome  bool   `yaml:"final_outcome,omitempty"`
}

// EffectiveRunningStatus also supplies the default for configs constructed in Go.
func (s PipelineStep) EffectiveRunningStatus() string {
	if s.RunningStatus == "" {
		return "in_progress"
	}
	return s.RunningStatus
}

// ErrNotFound is returned by Load when the config file does not exist.
var ErrNotFound = errors.New("config not found")

// osHostname is indirected so tests can exercise the instance_name fallback
// when hostname lookup fails.
var osHostname = os.Hostname

// osUsername is indirected for the same reason as osHostname: the author
// default reads the OS user, which a test cannot rely on.
var osUsername = func() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

func Load(path string, options ...LoadOption) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return nil, err
	}
	defer f.Close()
	cfg, err := LoadReader(f, options...)
	if err != nil {
		return nil, err
	}
	cfg.lockPath = DaemonLockPathForConfig(path)
	return cfg, nil
}

// DaemonLockPath returns the path to `lock` beside the loaded config file,
// or an empty string if no file was loaded.
func (c *Config) DaemonLockPath() string { return c.lockPath }

// DaemonLockPathForConfig locates the lock without loading the config.
func DaemonLockPathForConfig(path string) string { return filepath.Join(filepath.Dir(path), "lock") }

func LoadReader(r io.Reader, options ...LoadOption) (*Config, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if err := validateGraphAliases(&document); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if err := validateConfigSettingsYAML(&document); err != nil {
		return nil, err
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("parsing config: %w", err)
		}
		return nil, errors.New("parsing config: expected one YAML document")
	}
	cfg.applyDefaults()
	var opts loadOptions
	for _, option := range options {
		option(&opts)
	}
	if opts.sourceHash != nil {
		*opts.sourceHash = sha256.Sum256(data)
	}
	if err := cfg.ValidateWithResolver(opts.resolve); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Inspect effective YAML nodes before the typed decoder can coerce scalars or
// skip null values for security settings.
func validateConfigSettingsYAML(document *yaml.Node) error {
	var fields struct {
		Stages map[string]struct {
			PluginTools yaml.Node `yaml:"plugin_tools"`
		}
		PocketID      yaml.Node `yaml:"pocket_id"`
		RemoteServers yaml.Node `yaml:"remote_servers"`
		RemoteAccess  yaml.Node `yaml:"remote_access"`
		Web           struct{ Theme, Token yaml.Node }
	}
	if err := document.Decode(&fields); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	for name, stage := range fields.Stages {
		tools := yamlTarget(&stage.PluginTools)
		if !tools.IsZero() && (tools.ShortTag() != "!!map" || !yamlStrings(tools, make(map[*yaml.Node]bool))) {
			return fmt.Errorf("stage %q: plugin_tools must map string aliases to plugin/tool names", name)
		}
	}
	if err := validateRemoteYAML(&fields.RemoteServers, &fields.RemoteAccess); err != nil {
		return err
	}
	if path := unalias(&fields.PocketID); !path.IsZero() && (path.Kind != yaml.ScalarNode || path.ShortTag() != "!!str" ||
		strings.TrimSpace(path.Value) == "" || strings.ContainsAny(path.Value, "\x00\r\n")) {
		return errors.New("pocket_id must be a nonempty path to a private Pocket ID YAML file")
	}
	if token := unalias(&fields.Web.Token); token.ShortTag() == "!!null" && token.Kind != yaml.ScalarNode && !token.IsZero() {
		return invalidWebTokenSource()
	}
	theme := unalias(&fields.Web.Theme)
	if theme.IsZero() {
		return nil
	}
	if theme.Kind != yaml.ScalarNode || theme.ShortTag() != "!!str" {
		return errors.New("web.theme must be a string (system, light, or dark)")
	}
	return ValidateWebTheme(theme.Value)
}

// ServerTokenEnvVar overrides web.token at daemon startup. The daemon never
// uses the client credential KONTORA_TOKEN for its listener.
const ServerTokenEnvVar = "KONTORA_WEB_TOKEN"

// TicketsDirEnvVar overrides tickets_dir for every kontora process, not just the
// daemon: a shell that exports it must get the same store from `kontora ls` and
// from the `kontora note` an agent runs inside a worktree.
const TicketsDirEnvVar = "KONTORA_TICKETS_DIR"

// LegacyTicketsDirEnvVar is the unprefixed name the standalone `ticket` CLI
// used. Honoured second, so a shell that still exports it keeps working during a
// migration and KONTORA_TICKETS_DIR wins when both are set.
const LegacyTicketsDirEnvVar = "TICKETS_DIR"

// ApplyEnvOverrides folds the process-wide environment over a loaded config and
// returns the variable that set tickets_dir, or "" when the file's value stands.
//
// It is deliberately not called from LoadReader. LoadReader also parses config
// text that is only being validated, and this package's own tests would start
// reading whatever the developer exported.
func (c *Config) ApplyEnvOverrides() string {
	for _, name := range []string{TicketsDirEnvVar, LegacyTicketsDirEnvVar} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			c.SetEffectiveTicketsDir(ExpandTilde(v))
			return name
		}
	}
	return ""
}

// SetTicketsDir applies a command-line tickets dir, which outranks both the
// environment and the file. A blank value leaves the config alone, so callers
// can pass an unset flag straight through.
func (c *Config) SetTicketsDir(dir string) {
	if v := strings.TrimSpace(dir); v != "" {
		c.SetEffectiveTicketsDir(ExpandTilde(v))
	}
}

// SetEffectiveTicketsDir assigns a resolved board directory without altering the
// path. An explicitly configured Assistant workdir is independent of the board.
func (c *Config) SetEffectiveTicketsDir(dir string) {
	c.TicketsDir = dir
	if c.assistantWorkdirDefaulted || c.Assistant.Workdir == "" {
		c.Assistant.Workdir = dir
		c.assistantWorkdirDefaulted = true
	}
}

func (c *Config) applyDefaults() {
	c.applyCoreDefaults()
	c.applyServiceDefaults()
	c.applyAutomationDefaults()

	// Agents with no explicit failure_patterns get the built-in defaults. A nil
	// slice means the key was absent; an explicit [] (non-nil, empty) opts out.
	for name, agent := range c.Agents {
		if agent.FailurePatterns == nil {
			agent.FailurePatterns = DefaultFailurePatterns
			c.Agents[name] = agent
		}
	}

	// project is a copy of the entry, but Hooks is a map, so the defaults land
	// on the entries the config keeps.
	c.Hooks.applyDefaults()
	for _, project := range c.Projects {
		project.Hooks.applyDefaults()
	}

	if _, ok := c.Stages[ReworkStageName]; !ok {
		if c.Stages == nil {
			c.Stages = map[string]Stage{}
		}
		c.Stages[ReworkStageName] = defaultReworkStage()
		c.ReworkIsBuiltin = true
	}

	// human_review used to be shipped as a custom status in the default config.
	// Drop it from user-declared statuses so old configs keep loading after it
	// became a built-in.
	c.Statuses = slices.DeleteFunc(c.Statuses, func(s string) bool { return s == "human_review" })
}

// applyCoreDefaults fills the paths, the scheduler and the identity of this
// daemon.
func (c *Config) applyCoreDefaults() {
	c.applyDaemonConnectionDefaults()
	if c.WorktreesDir == "" {
		c.WorktreesDir = "~/.kontora/worktrees"
	}
	if c.LogsDir == "" {
		c.LogsDir = "~/.kontora/logs"
	}
	if c.AttachmentsDir == "" {
		c.AttachmentsDir = "~/.kontora/attachments"
	}
	if c.PluginsDir == "" {
		c.PluginsDir = DefaultPluginsDir
	}
	if c.BranchPrefix == "" {
		c.BranchPrefix = "kontora"
	}
	if c.BranchNaming.Mode == "" {
		c.BranchNaming.Mode = BranchNamingModeDefault
	}
	if c.DefaultAgent == "" {
		if _, ok := c.Agents["claude"]; ok {
			c.DefaultAgent = "claude"
		} else if len(c.Agents) == 1 {
			for name := range c.Agents {
				c.DefaultAgent = name
			}
		}
	}
	if c.MinFreeDiskMiB == nil {
		c.MinFreeDiskMiB = new(2048)
	}
	if c.MaxConcurrentAgents == 0 {
		c.MaxConcurrentAgents = 3
	}
	if c.MaxConcurrentEpicSupervisors == 0 {
		c.MaxConcurrentEpicSupervisors = 4
	}
	if c.AutoPickUp == nil {
		c.AutoPickUp = new(true)
	}
	if c.InstanceName == "" {
		// The instance name identifies this daemon when several run against the
		// same synced tickets_dir. Default to the hostname; fall back to
		// "default" when the OS can't report one. Two machines that share a
		// hostname must set instance_name explicitly, or the claim protection
		// can't tell them apart.
		if host, err := osHostname(); err == nil && host != "" {
			c.InstanceName = host
		} else {
			c.InstanceName = "default"
			c.InstanceNameSynthetic = true
		}
	}
	if c.TmuxSession == "" {
		c.TmuxSession = defaultTmuxSession
	}
	if c.Author == "" {
		// The author signs notes written by a person: the web composer and a
		// bare `kontora note`. An agent's own note is signed by KONTORA_AGENT
		// instead, so this only has to name the human at the keyboard.
		if name, err := osUsername(); err == nil {
			c.Author = name
		}
	}
	if c.Web.Theme == "" {
		c.Web.Theme = WebThemeSystem
	}
}

// applyServiceDefaults fills the settings of the parts the daemon runs
// alongside the pipeline: plannotator, the assistant and metrics.
func (c *Config) applyServiceDefaults() {
	if c.Plannotator.Binary == "" {
		c.Plannotator.Binary = "plannotator"
	}
	if c.Plannotator.Timeout.Duration == 0 {
		c.Plannotator.Timeout.Duration = 30 * time.Minute
	}
	if c.Plannotator.ReviewsDir == "" {
		c.Plannotator.ReviewsDir = "~/.kontora/plannotator-reviews"
	}

	if c.Assistant.Workdir == "" {
		c.Assistant.Workdir = c.TicketsDir
		c.assistantWorkdirDefaulted = true
	}
	if c.Assistant.Autonomy == "" {
		c.Assistant.Autonomy = AutonomyAsk
	}
	if c.Assistant.Timeout.Duration == 0 {
		c.Assistant.Timeout.Duration = 10 * time.Minute
	}
	if c.Assistant.Companion.Name == "" {
		c.Assistant.Companion.Name = "Kotik"
	}

	if c.Metrics.Enabled == nil {
		c.Metrics.Enabled = new(false)
	}
	if c.Metrics.Interval.Duration == 0 {
		c.Metrics.Interval.Duration = 60 * time.Second
	}

	// Unlike metrics this defaults to on: it costs nothing until a ticket names
	// a status, and every other way of turning it off (no channels, no default,
	// notify_channels: [none]) is already available.
	if c.Notifications.Enabled == nil {
		c.Notifications.Enabled = new(true)
	}
	if c.Notifications.Timeout.Duration == 0 {
		c.Notifications.Timeout.Duration = 10 * time.Second
	}
	if c.Notifications.Attempts == nil {
		c.Notifications.Attempts = new(3)
	}
	if c.Notifications.Backoff.Duration == 0 {
		c.Notifications.Backoff.Duration = time.Second
	}
	for name, ch := range c.Notifications.Channels {
		if ch.Type != NotifyWebhook {
			continue
		}
		// Uppercased, not only defaulted: http.NewRequest accepts "post" and
		// sends it literally, and a server that answers 501 to that looks like
		// a 4xx nobody retries.
		ch.Method = strings.ToUpper(cmp.Or(ch.Method, http.MethodPost))
		c.Notifications.Channels[name] = ch
	}
}

var validStatusNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// defaultTmuxSession duplicates tmux.DefaultSessionName because config imports
// no internal packages. Change both together.
const defaultTmuxSession = "kontora"

// validTmuxSessionRe rejects the characters tmux itself cannot address (`.`,
// `:`) and the ones that would break out of the wait-for channel name, which
// the daemon interpolates raw into a JSON string and a shell command. A leading
// `-` is rejected too: the session name starts the channel name, and tmux reads
// `tmux wait-for -S -x-tst-001` as an unknown flag, so the Stop hook could never
// signal an interactive agent's completion.
var validTmuxSessionRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$`)

// TmuxSessionName returns the tmux session this config addresses. It is the
// single place an empty value becomes the default, so the daemon, CLI, TUI, and
// web cannot disagree. Configs built in memory never run applyDefaults, which
// is why the fallback lives here and not at each caller.
func (c *Config) TmuxSessionName() string {
	if c.TmuxSession == "" {
		return defaultTmuxSession
	}
	return c.TmuxSession
}

var builtinStatuses = map[string]bool{
	"open": true, "todo": true, "in_progress": true,
	"paused": true, "human_review": true, "done": true, "cancelled": true,
	"archived": true,
}

var reservedKeywords = map[string]bool{
	"next": true, "retry": true, "back": true, "pause": true,
}

// IsCustomStatus returns true if s is a user-defined custom status.
func (c *Config) IsCustomStatus(s string) bool {
	return slices.Contains(c.Statuses, s)
}

// IsKnownStatus reports whether s is a built-in status or a configured custom
// one. A ticket may still carry any other string: tickets written by other
// tools are read as they are, not rejected.
func (c *Config) IsKnownStatus(s string) bool {
	return builtinStatuses[s] || c.IsCustomStatus(s)
}

// BoardStatusOrder are the built-in statuses that map to a board column, in
// column order. archived is intentionally excluded: archived tickets are hidden
// from the board. It is ordered rather than a set so a caller counting tickets
// per status reports them the way the board reads.
var BoardStatusOrder = []string{
	"open", "todo", "in_progress", "paused", "human_review", "done", "cancelled",
}

// boardStatuses is the lookup form of BoardStatusOrder, derived so the two
// cannot disagree.
var boardStatuses = func() map[string]bool {
	m := make(map[string]bool, len(BoardStatusOrder))
	for _, s := range BoardStatusOrder {
		m[s] = true
	}
	return m
}()

// IsBoardStatus reports whether s maps to a board column (a non-archived
// built-in status or a configured custom status). Tickets with any other
// status (e.g. foreign "closed"/"tombstone") are hidden from the board list.
func (c *Config) IsBoardStatus(s string) bool {
	return boardStatuses[s] || c.IsCustomStatus(s)
}

// editableStatuses are the built-in statuses in which a ticket may be edited.
// in_progress is excluded because an agent owns the file, and the terminal
// statuses because the work is over.
var editableStatuses = map[string]bool{
	"open": true, "todo": true, "paused": true, "human_review": true,
}

// StatusAllowsEdit reports whether a ticket in status s may have its body and
// frontmatter edited: by `kontora update`, by the web API, or by an annotation
// pass, which ends in a ticket-body edit. One set, so the CLI, the daemon and
// the dashboard cannot disagree about when a ticket is editable.
func (c *Config) StatusAllowsEdit(s string) bool {
	return editableStatuses[s] || c.IsCustomStatus(s)
}

func (c *Config) validateConcurrency() error {
	if c.MinFreeDiskMiB != nil && *c.MinFreeDiskMiB < 0 {
		return fmt.Errorf("min_free_disk_mib must not be negative")
	}
	if c.MaxConcurrentAgents < 0 {
		return fmt.Errorf("max_concurrent_agents must not be negative")
	}
	if c.MaxConcurrentEpicSupervisors < 0 {
		return fmt.Errorf("max_concurrent_epic_supervisors must not be negative")
	}
	return nil
}

func (c *Config) Validate() error {
	if err := c.validateConcurrency(); err != nil {
		return err
	}
	if err := validateBranchNamingMode(c.BranchNaming.Mode); err != nil {
		return err
	}
	if err := c.Web.ValidateConnection(); err != nil {
		return err
	}
	if err := c.validateRemoteConnections(); err != nil {
		return err
	}
	if err := ValidateBBOrigin(c.Web.BBOrigin); err != nil {
		return err
	}
	if err := ValidateWebTheme(cmp.Or(c.Web.Theme, WebThemeSystem)); err != nil {
		return err
	}
	if err := validateInstanceColor(c.InstanceColor); err != nil {
		return fmt.Errorf("instance_color: %w", err)
	}
	// These delimiters would break a note's Markdown byline (ticket.validNoteAuthor).
	if strings.ContainsAny(c.Author, "·\n\r") || strings.Contains(c.Author, "**") {
		return errors.New("author must not contain ·, a newline, or **")
	}
	if c.Plannotator.Timeout.Duration < 0 {
		return fmt.Errorf("plannotator.timeout %s must not be negative", c.Plannotator.Timeout)
	}

	if _, ok := c.Agents[c.DefaultAgent]; !ok {
		if c.DefaultAgent == "" {
			return fmt.Errorf("default_agent: could not infer (set it explicitly or name an agent \"claude\")")
		}
		return fmt.Errorf("default_agent %q: not found in agents", c.DefaultAgent)
	}

	if c.DefaultPipeline != "" {
		if _, ok := c.Pipelines[c.DefaultPipeline]; !ok {
			return fmt.Errorf("default_pipeline %q: unknown pipeline", c.DefaultPipeline)
		}
	}

	if !validTmuxSessionRe.MatchString(c.TmuxSession) {
		return fmt.Errorf("tmux_session %q: must be 1-64 characters from [A-Za-z0-9_-] and must not start with %q", c.TmuxSession, "-")
	}

	if err := c.validateAgents(); err != nil {
		return err
	}

	for _, validate := range []func() error{c.validatePluginSources, c.validatePluginSettings, c.validateMetrics, c.validateNotifications, c.validateAssistant, c.validateStages, c.validateSummaryAgentKeys} {
		if err := validate(); err != nil {
			return err
		}
	}

	// Validate custom statuses.
	seen := make(map[string]bool, len(c.Statuses))
	for _, s := range c.Statuses {
		if !validStatusNameRe.MatchString(s) {
			return fmt.Errorf("custom status %q: must match [a-z][a-z0-9_]*", s)
		}
		if builtinStatuses[s] {
			return fmt.Errorf("custom status %q: clashes with built-in status", s)
		}
		if reservedKeywords[s] {
			return fmt.Errorf("custom status %q: clashes with reserved keyword", s)
		}
		if s == notify.StatusWaiting {
			return fmt.Errorf("custom status %q: reserved for waiting notifications", s)
		}
		if seen[s] {
			return fmt.Errorf("custom status %q: duplicate", s)
		}
		seen[s] = true
	}

	if err := c.validatePipelines(); err != nil {
		return err
	}
	if err := c.validateTicketTemplates(); err != nil {
		return err
	}

	if err := c.validateHooks(); err != nil {
		return err
	}

	if err := c.validateBots(); err != nil {
		return err
	}
	if err := c.validateAutomations(); err != nil {
		return err
	}
	return c.validateProjects()
}

func (c *Config) validateAgents() error {
	// Agents in name order so two invalid ones always produce the same error.
	for _, name := range slices.Sorted(maps.Keys(c.Agents)) {
		agent := c.Agents[name]
		if name == NoneSentinel {
			return fmt.Errorf("agent %q: name is reserved for the project-default opt-out", name)
		}
		if agent.Binary == "" {
			return fmt.Errorf("agent %q: binary is required", name)
		}
		for _, p := range agent.FailurePatterns {
			if _, err := regexp.Compile(p); err != nil {
				return fmt.Errorf("agent %q: invalid failure_pattern %q: %w", name, p, err)
			}
		}
		if agent.Effort != "" && agent.Kind() == "" {
			return fmt.Errorf("agent %q: sets effort %q, which %s takes no flag for", name, agent.Effort, agent.Binary)
		}
		if agent.CheckpointCompactionTokens < 0 {
			return fmt.Errorf("agent %q: checkpoint_compaction_tokens %d must not be negative", name, agent.CheckpointCompactionTokens)
		}
		if agent.CheckpointCompactionTokens > 0 && !agent.IsPi() && !agent.IsClaude() {
			return fmt.Errorf("agent %q: sets checkpoint_compaction_tokens, which only pi and claude accept", name)
		}
	}
	return nil
}

// validateHooks checks both scopes, projects in name order so the error always
// names the same project whatever order the YAML map decoded in.
func (c *Config) validateHooks() error {
	if err := validateHookSet("hooks", c.Hooks); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(c.Projects)) {
		if err := validateHookSet(fmt.Sprintf("project %q hooks", name), c.Projects[name].Hooks); err != nil {
			return err
		}
	}
	return nil
}

var hookEvents = []string{HookWorktreeCreated, HookStageStart, HookStageEnd, HookTicketCreated, HookStatusChanged, HookWorktreeRemoved}

func validateHookSet(scope string, hooks Hooks) error {
	for _, event := range slices.Sorted(maps.Keys(hooks)) {
		if !slices.Contains(hookEvents, event) {
			return fmt.Errorf("%s: unknown event %q (must be one of %s)", scope, event, strings.Join(hookEvents, ", "))
		}
		for i, h := range hooks[event] {
			if strings.TrimSpace(h.Run) == "" {
				return fmt.Errorf("%s %s[%d]: run is required", scope, event, i)
			}
			if h.OnFailure != HookOnFailurePause && h.OnFailure != HookOnFailureWarn {
				return fmt.Errorf("%s %s[%d]: invalid on_failure %q (must be %s or %s)",
					scope, event, i, h.OnFailure, HookOnFailurePause, HookOnFailureWarn)
			}
			if h.OnFailure == HookOnFailurePause && isAsyncHook(event) {
				return fmt.Errorf("%s %s[%d]: on_failure must be %s for asynchronous hooks", scope, event, i, HookOnFailureWarn)
			}
			if h.Timeout.Duration < 0 {
				return fmt.Errorf("%s %s[%d]: timeout %s must not be negative", scope, event, i, h.Timeout)
			}
		}
	}
	return nil
}

func validateSummaryPrompt(prompt string) error {
	if strings.ContainsRune(prompt, '\x00') {
		return fmt.Errorf("summary_prompt contains NUL")
	}
	if strings.Contains(prompt, "{{") {
		return fmt.Errorf("summary_prompt is plain text and cannot contain {{")
	}
	if len(prompt) > 4*1024 {
		return fmt.Errorf("summary_prompt must not exceed 4 KiB")
	}
	return nil
}

func (c *Config) SummaryPromptFor(pipeline string) string {
	if graph := c.Pipelines[pipeline].Graph; graph != nil && strings.TrimSpace(graph.SummaryPrompt) != "" {
		return graph.SummaryPrompt
	}
	if strings.TrimSpace(c.SummaryPrompt) != "" {
		return c.SummaryPrompt
	}
	return ""
}

func (c *Config) validatePipelines() error {
	if err := validateSummaryPrompt(c.SummaryPrompt); err != nil {
		return err
	}
	// Build valid on_success/on_failure sets dynamically.
	validOnSuccess := map[string]bool{"next": true, "done": true, "human_review": true}
	validOnFailure := map[string]bool{"retry": true, "back": true, "pause": true, "human_review": true}
	for _, s := range c.Statuses {
		validOnSuccess[s] = true
		validOnFailure[s] = true
	}

	for name, definition := range c.Pipelines {
		if name == NoneSentinel {
			return fmt.Errorf("pipeline %q: name is reserved for the project-default opt-out", name)
		}
		if err := validateInputDefinitions(definition.Inputs, false); err != nil {
			return fmt.Errorf("pipeline %q: %w", name, err)
		}
		if definition.IsGraph() {
			if definition.Legacy != nil {
				return fmt.Errorf("pipeline %q: cannot contain both legacy stages and a graph", name)
			}
			if err := c.validateWorkflow(definition.Graph); err != nil {
				return fmt.Errorf("pipeline %q: %w", name, err)
			}
			continue
		}
		pipeline := definition.Legacy
		if len(pipeline) == 0 {
			return fmt.Errorf("pipeline %q: must have at least one stage", name)
		}
		seenStages := make(map[string]int, len(pipeline))
		for i, step := range pipeline {
			if prev, ok := seenStages[step.Stage]; ok {
				return fmt.Errorf("pipeline %q stage %d: duplicate stage %q (first used at stage %d)", name, i, step.Stage, prev)
			}
			seenStages[step.Stage] = i
			if err := c.validateLegacyStep(step); err != nil {
				return fmt.Errorf("pipeline %q stage %d: %w", name, i, err)
			}
			// A step names both the stage and the agent, so the pair can be
			// rejected here. The same pair reached through a ticket's own agent
			// field is only visible at spawn time, and pauses the ticket.
			stepAgent := c.Agents[step.Agent]
			stageModel := c.Stages[step.Stage].Model.For(step.Agent, stepAgent)
			stageEffort := c.Stages[step.Stage].Effort.For(step.Agent, stepAgent)
			if stepAgent.Kind() == "" {
				if stageModel != "" {
					return fmt.Errorf("pipeline %q stage %d: stage %q sets model %q, which agent %q (%s) takes no flag for",
						name, i, step.Stage, stageModel, step.Agent, stepAgent.Binary)
				}
				if stageEffort != "" {
					return fmt.Errorf("pipeline %q stage %d: stage %q sets effort %q, which agent %q (%s) takes no flag for",
						name, i, step.Stage, stageEffort, step.Agent, stepAgent.Binary)
				}
			}
			if err := stepAgent.CheckEffort(stageModel, stageEffort); err != nil {
				return fmt.Errorf("pipeline %q stage %d: stage %q: %w", name, i, step.Stage, err)
			}
			if status := step.EffectiveRunningStatus(); status != "in_progress" && (status == "closed" || builtinStatuses[status] || reservedKeywords[status] || !c.IsCustomStatus(status)) {
				return fmt.Errorf("pipeline %q stage %d: invalid running_status %q (use in_progress or a declared custom status other than closed)", name, i, status)
			}
			if !validOnSuccess[step.OnSuccess] {
				return fmt.Errorf("pipeline %q stage %d: invalid on_success %q (must be next, done, or a custom status)", name, i, step.OnSuccess)
			}
			if step.FinalOutcome && step.OnSuccess == "next" {
				return fmt.Errorf("pipeline %q stage %d: final_outcome cannot be used with on_success: next", name, i)
			}
			if !validOnFailure[step.OnFailure] {
				return fmt.Errorf("pipeline %q stage %d: invalid on_failure %q (must be retry, back, pause, or a custom status)", name, i, step.OnFailure)
			}
			if step.OnFailure == "back" && i == 0 {
				return fmt.Errorf("pipeline %q stage %d: on_failure=back not allowed on first stage", name, i)
			}
		}
		last := pipeline[len(pipeline)-1]
		if last.OnSuccess == "next" {
			return fmt.Errorf("pipeline %q: last stage must not have on_success=next, got %q", name, last.OnSuccess)
		}
	}
	return nil
}

func (c *Config) validateLegacyStep(step PipelineStep) error {
	stage, ok := c.Stages[step.Stage]
	if !ok {
		return fmt.Errorf("unknown stage %q", step.Stage)
	}
	if len(stage.PluginTools) != 0 {
		return fmt.Errorf("stage %q: plugin_tools require a graph agent node", step.Stage)
	}
	if _, ok := c.Agents[step.Agent]; !ok {
		return fmt.Errorf("unknown agent %q", step.Agent)
	}
	return nil
}

// Standalone runs and annotation runs use these names as storage keys.
func reservedStageKey(name string) bool {
	return name == "default" || name == "annotation" || strings.HasSuffix(name, "-annotation")
}

func (c *Config) validateStages() error {
	for _, name := range slices.Sorted(maps.Keys(c.Stages)) {
		stage := c.Stages[name]
		if reservedStageKey(name) {
			return fmt.Errorf("stage %q: name is reserved", name)
		}
		if stage.Timeout.Duration < 0 {
			return fmt.Errorf("stage %q: timeout %s must not be negative", name, stage.Timeout)
		}
		if name == ReworkStageName && len(stage.PluginTools) != 0 {
			return fmt.Errorf("stage %q: plugin_tools are not available for rework", name)
		}
		if err := c.validateToolSelections(stage); err != nil {
			return fmt.Errorf("stage %q: %w", name, err)
		}
		if err := c.validateAgentKeys("model", stage.Model); err != nil {
			return fmt.Errorf("stage %q: %w", name, err)
		}
		if err := c.validateAgentKeys("effort", stage.Effort); err != nil {
			return fmt.Errorf("stage %q: %w", name, err)
		}
	}
	return nil
}

func (c *Config) validateSummaryAgentKeys() error {
	if err := c.validateAgentKeys("model", c.SummaryModel); err != nil {
		return fmt.Errorf("summary_model: %w", err)
	}
	if err := c.validateAgentKeys("effort", c.SummaryEffort); err != nil {
		return fmt.Errorf("summary_effort: %w", err)
	}
	return nil
}

func (c *Config) validateAgentKeys(field string, m PerAgent) error {
	for _, key := range slices.Sorted(maps.Keys(m.ByAgent)) {
		if _, ok := c.Agents[key]; ok {
			continue
		}
		if key == AgentKindClaude || key == AgentKindPi {
			continue
		}
		return fmt.Errorf("%s %q: neither a configured agent nor an agent kind (%s, %s)",
			field, key, AgentKindClaude, AgentKindPi)
	}
	return nil
}

// validateMetrics checks the export settings that only matter once export is
// on. A disabled section is left alone: nothing reads it, and rejecting a
// half-written one would keep the daemon from starting over a subsystem the
// user has switched off.
func (c *Config) validateMetrics() error {
	if c.Metrics.Enabled == nil || !*c.Metrics.Enabled {
		return nil
	}
	if c.Metrics.Interval.Duration <= 0 {
		return fmt.Errorf("metrics.interval %s: must be positive", c.Metrics.Interval)
	}
	// An empty endpoint hands the address to the SDK's OTEL_EXPORTER_OTLP_*
	// handling, and a bare host:port is resolved against metrics.insecure. Only
	// a stated scheme can be wrong.
	switch scheme := c.Metrics.EndpointScheme(); scheme {
	case "", "http", "https":
		return nil
	default:
		return fmt.Errorf("metrics.endpoint %q: scheme %q is not supported (use http or https, or a bare host:port)", c.Metrics.Endpoint, scheme)
	}
}

// validateNotifications checks the channels and the default list. Unlike
// metrics it is checked whether or not it is enabled: a channel is only ever
// reached because a ticket names it, so a half-written one would fail silently
// at the moment somebody was relying on it.
func (c *Config) validateNotifications() error {
	if a := c.Notifications.Attempts; a != nil && (*a < 1 || *a > 10) {
		return fmt.Errorf("notifications.attempts %d: must be between 1 and 10 (1 sends once and does not retry)", *a)
	}
	if c.Notifications.Timeout.Duration < 0 {
		return fmt.Errorf("notifications.timeout %s: must be positive", c.Notifications.Timeout)
	}
	if c.Notifications.Backoff.Duration < 0 {
		return fmt.Errorf("notifications.backoff %s: must be positive", c.Notifications.Backoff)
	}

	// Name order so two invalid channels always produce the same error.
	for _, name := range slices.Sorted(maps.Keys(c.Notifications.Channels)) {
		if err := c.validateNotifyChannel(name, c.Notifications.Channels[name]); err != nil {
			return err
		}
	}

	if err := c.ValidateNotifyFields(c.Notifications.DefaultStatuses, nil); err != nil {
		return fmt.Errorf("notifications.default_statuses: %w", err)
	}
	if err := c.checkNotifyChannelList("notifications.default", c.Notifications.Default); err != nil {
		return err
	}
	for _, project := range slices.Sorted(maps.Keys(c.Projects)) {
		scope := fmt.Sprintf("project %q notify_channels", project)
		if err := c.checkNotifyChannelList(scope, c.Projects[project].NotifyChannels); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateNotifyChannel(name string, ch NotifyChannel) error {
	if name == NoneSentinel {
		return fmt.Errorf("notifications.channels %q: name is reserved for the opt-out", name)
	}
	if ch.Secret != "" {
		return fmt.Errorf("notifications.channels %q: secret must not be written in the config; use secret_env or secret_file", name)
	}
	if ch.SecretEnv != "" && ch.SecretFile != "" {
		return fmt.Errorf("notifications.channels %q: set secret_env or secret_file, not both", name)
	}
	hasSecret := ch.SecretEnv != "" || ch.SecretFile != ""
	if IsPluginType(ch.Type) {
		if err := c.validatePluginChannel(ch, hasSecret); err != nil {
			return fmt.Errorf("notifications.channels %q: %w", name, err)
		}
		return nil
	}
	if len(ch.With) != 0 {
		return fmt.Errorf("notifications.channels %q: with requires a plugin channel type", name)
	}
	if ch.Review != nil && ch.Type != NotifyTelegram {
		return fmt.Errorf("notifications.channels %q: review requires type %s", name, NotifyTelegram)
	}

	switch ch.Type {
	case NotifyTelegram:
		if !hasSecret {
			return fmt.Errorf("notifications.channels %q: telegram needs the bot token in secret_env or secret_file", name)
		}
		if ch.ChatID == "" {
			return fmt.Errorf("notifications.channels %q: telegram needs chat_id", name)
		}
		if err := c.validateTelegramReview(ch); err != nil {
			return fmt.Errorf("notifications.channels %q: review: %w", name, err)
		}
	case NotifyMattermost:
		if !hasSecret {
			return fmt.Errorf("notifications.channels %q: mattermost needs the incoming-webhook URL in secret_env or secret_file", name)
		}
	case NotifyWebhook:
		if ch.URL == "" {
			return fmt.Errorf("notifications.channels %q: webhook needs url", name)
		}
		if err := validateNotifyURL(name, ch.URL); err != nil {
			return err
		}
		if err := validateNotifyMethod(name, ch.Method); err != nil {
			return err
		}
		if err := validateNotifyHeaders(name, ch.Headers); err != nil {
			return err
		}
	case "":
		return fmt.Errorf("notifications.channels %q: type is required (%s, %s, %s or <plugin-key>/<type>)", name, NotifyTelegram, NotifyMattermost, NotifyWebhook)
	default:
		return fmt.Errorf("notifications.channels %q: unknown type %q (use %s, %s, %s or <plugin-key>/<type>)", name, ch.Type, NotifyTelegram, NotifyMattermost, NotifyWebhook)
	}
	return nil
}

// validateNotifyURL rejects a scheme nothing can post to, the way
// validateMetrics rejects one on the OTLP endpoint. Unlike that endpoint this
// one is always a full URL, so a missing scheme is an error too.
func validateNotifyURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("notifications.channels %q: invalid url %q: %w", name, raw, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("notifications.channels %q: url %q: scheme %q is not supported (use http or https)", name, raw, u.Scheme)
	}
}

// notifyMethods are the methods a webhook may be posted with. Anything else is
// either a body-less method or something no receiver expects.
var notifyMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch}

func validateNotifyMethod(name, method string) error {
	if method == "" || slices.Contains(notifyMethods, strings.ToUpper(method)) {
		return nil
	}
	return fmt.Errorf("notifications.channels %q: method %q is not supported (use %s)",
		name, method, strings.Join(notifyMethods, ", "))
}

// validateNotifyHeaders rejects two header names that differ only in case.
// net/http canonicalizes a header name when it sets it, so the two would land
// on one header and only one of the values would go out.
func validateNotifyHeaders(name string, headers map[string]string) error {
	seen := make(map[string]string, len(headers))
	for _, k := range slices.Sorted(maps.Keys(headers)) {
		canon := http.CanonicalHeaderKey(k)
		if first, dup := seen[canon]; dup {
			return fmt.Errorf("notifications.channels %q: headers %q and %q are the same header", name, first, k)
		}
		seen[canon] = k
	}
	return nil
}

// checkNotifyChannelList validates one place a channel list is written. "none"
// is the opt-out and means nothing beside a channel name, so a list that has
// both is a mistake either way it is read.
func (c *Config) checkNotifyChannelList(scope string, names []string) error {
	for _, name := range names {
		if name == NoneSentinel {
			if len(names) > 1 {
				return fmt.Errorf("%s: %q silences the list and cannot be combined with a channel", scope, NoneSentinel)
			}
			continue
		}
		if _, ok := c.Notifications.Channels[name]; !ok {
			return fmt.Errorf("%s: unknown channel %q", scope, name)
		}
	}
	return nil
}

// validateAssistant checks companion settings even without a model agent.
func (c *Config) validateAssistant() error {
	a := c.Assistant
	if a.Companion.Name != "" && (strings.TrimSpace(a.Companion.Name) == "" || utf8.RuneCountInString(a.Companion.Name) > 64) {
		return fmt.Errorf("assistant.companion.name: must be 1-64 characters and not blank")
	}
	if strings.ContainsFunc(a.Companion.Name, unicode.IsControl) {
		return fmt.Errorf("assistant.companion.name: must not contain control characters")
	}
	if a.Agent == "" {
		return nil
	}
	agent, ok := c.Agents[a.Agent]
	if !ok {
		return fmt.Errorf("assistant.agent %q: not found in agents", a.Agent)
	}
	if agent.Kind() == "" {
		return fmt.Errorf("assistant.agent %q: runs %s, and the assistant only supports claude and pi (they are the CLIs that take a session id, which one chat needs)", a.Agent, agent.Binary)
	}
	if !slices.Contains(Autonomies, a.Autonomy) {
		return fmt.Errorf("assistant.autonomy %q: must be one of %s", a.Autonomy, strings.Join(Autonomies, ", "))
	}
	if a.Timeout.Duration <= 0 {
		return fmt.Errorf("assistant.timeout %s: must be positive", a.Timeout)
	}
	if a.Effort != "" && agent.effortFlag() == "" {
		return fmt.Errorf("assistant.effort %q: agent %q runs %s, which takes no flag for it", a.Effort, a.Agent, agent.Binary)
	}
	if err := agent.CheckEffort(a.Model, a.Effort); err != nil {
		return fmt.Errorf("assistant: %w", err)
	}
	return nil
}

// validateProjects checks entries in name order so the duplicate-path error
// always names the same pair, whatever order the YAML map decoded in.
func (c *Config) validateProjects() error {
	pathOwner := make(map[string]string, len(c.Projects))
	repoOwner := make(map[string]string, len(c.Projects))
	for _, name := range slices.Sorted(maps.Keys(c.Projects)) {
		p := c.Projects[name]
		if p.Path == "" {
			return fmt.Errorf("project %q: path is required", name)
		}
		if p.GitHubRepo != "" && !githubrepo.ValidSlug(p.GitHubRepo) {
			return fmt.Errorf("project %q: github_repo must be a GitHub owner/repo", name)
		}
		if repo := p.GitHubRepository(name); repo != "" {
			if owner, ok := repoOwner[repo]; ok {
				return fmt.Errorf("project %q: github_repo %q duplicates project %q", name, repo, owner)
			}
			repoOwner[repo] = name
		}
		if p.Pipeline != "" {
			if _, ok := c.Pipelines[p.Pipeline]; !ok {
				return fmt.Errorf("project %q: unknown pipeline %q", name, p.Pipeline)
			}
		}
		if p.EpicChildPipeline == NoneSentinel {
			return fmt.Errorf("project %q: epic_child_pipeline must name a pipeline, not %q", name, NoneSentinel)
		}
		if p.EpicChildPipeline != "" {
			if _, ok := c.Pipelines[p.EpicChildPipeline]; !ok {
				return fmt.Errorf("project %q: epic_child_pipeline: unknown pipeline %q", name, p.EpicChildPipeline)
			}
		}
		if p.Agent != "" {
			if _, ok := c.Agents[p.Agent]; !ok {
				return fmt.Errorf("project %q: unknown agent %q", name, p.Agent)
			}
		}
		if _, ok := c.Agents[p.ArtifactAgent]; p.ArtifactAgent != "" && !ok {
			return fmt.Errorf("project %q: unknown artifact_agent %q", name, p.ArtifactAgent)
		}
		if slices.Contains(p.Notify, NoneSentinel) {
			return fmt.Errorf("project %q notify: %q is not a status; use notify_channels: [none] to silence the project", name, NoneSentinel)
		}
		if err := c.ValidateNotifyFields(p.Notify, nil); err != nil {
			return fmt.Errorf("project %q notify: %w", name, err)
		}
		if err := validateTicketPrefix(p.Prefix); err != nil {
			return fmt.Errorf("project %q: %w", name, err)
		}
		if err := validateBranchNamingMode(p.BranchNaming.Mode); err != nil {
			return fmt.Errorf("project %q: %w", name, err)
		}
		// ProjectFor matches on the normalized path, so two entries that expand
		// to the same directory would make the lookup pick one at random.
		norm := NormalizeRepoPath(p.Path)
		if owner, ok := pathOwner[norm]; ok {
			return fmt.Errorf("project %q: path %s duplicates project %q", name, norm, owner)
		}
		pathOwner[norm] = name
	}
	return nil
}

// ResolveFilterPath resolves the repository path a command filters on: the one
// given directly, or the path of the named project. An unknown project name is
// an error rather than a run that matches nothing, since a typo would otherwise
// look like "nothing is there". Callers prefix the error with their own verb.
func (c *Config) ResolveFilterPath(path, project string) (string, error) {
	if project == "" {
		return path, nil
	}
	if path != "" {
		return "", errors.New("path and project cannot be combined")
	}
	p, ok := c.Projects[project]
	if !ok {
		return "", fmt.Errorf("unknown project %q", project)
	}
	return p.Path, nil
}

// ProjectFor returns the project configured for repoPath. Both sides are
// compared after tilde expansion and filepath.Clean, so "~/projects/kontora",
// the same directory written in absolute form, and a trailing slash all reach
// the same entry.
//
// Only the complete path matches. A ticket pointing at a subdirectory of a
// configured project does not inherit that project's defaults, and symlinks are
// not resolved: a silent ancestor match would be hard to predict.
func (c *Config) ProjectFor(repoPath string) (string, Project, bool) {
	if len(c.Projects) == 0 || repoPath == "" {
		return "", Project{}, false
	}
	want := NormalizeRepoPath(repoPath)
	for name, p := range c.Projects {
		if NormalizeRepoPath(p.Path) == want {
			return name, p, true
		}
	}
	return "", Project{}, false
}

// ResolveTicketDefaults resolves the pipeline and agent for a ticket in repoPath.
// For epic children, a blank pipeline takes the project's epic_child_pipeline first.
// Other blank pipelines take the project's pipeline, then default_pipeline.
// A blank agent takes the project's agent, regardless of epicChild.
// The literal "none" clears either field and skips its defaults independently.
func (c *Config) ResolveTicketDefaults(repoPath, pipeline, agent string, epicChild bool) (resolvedPipeline, resolvedAgent string) {
	pipelineOptOut := pipeline == NoneSentinel
	pipeline = ClearNone(pipeline)
	agentOptOut := agent == NoneSentinel
	agent = ClearNone(agent)

	if _, project, ok := c.ProjectFor(repoPath); ok {
		if pipeline == "" && !pipelineOptOut {
			if epicChild {
				pipeline = project.EpicChildPipeline
			}
			if pipeline == "" {
				pipeline = project.Pipeline
			}
		}
		if agent == "" && !agentOptOut {
			agent = project.Agent
		}
	}
	if pipeline == "" && !pipelineOptOut {
		pipeline = c.DefaultPipeline
	}
	return pipeline, agent
}

// HooksFor returns the hooks that run for event on a ticket in repoPath: the
// top-level ones first, then those of the project that owns the path. A path
// that matches no project runs the top-level hooks alone.
func (c *Config) HooksFor(repoPath, event string) []Hook {
	hooks := slices.Clone(c.Hooks[event])
	if _, project, ok := c.ProjectFor(repoPath); ok {
		hooks = append(hooks, project.Hooks[event]...)
	}
	return hooks
}

// BranchPrefixFor returns the branch prefix branches for repoPath are named
// with: the prefix of the project that owns the path, or the top-level
// branch_prefix when the project sets none or the path belongs to no project.
func (c *Config) BranchPrefixFor(repoPath string) string {
	_, project, _ := c.ProjectFor(repoPath)
	prefix, _ := c.BranchSettings(project)
	return prefix
}

// ValidateNotifyFields accepts nil and empty lists. A resolved channel is
// not required: callers may configure routing later.
func (c *Config) ValidateNotifyFields(statuses, channels []string) error {
	for _, s := range statuses {
		if s == NoneSentinel {
			return fmt.Errorf("%q cannot be used in notification status lists; use [] to disable subscriptions", s)
		}
		if s != notify.StatusWaiting && !c.IsKnownStatus(s) {
			return fmt.Errorf("no ticket ever reaches status %q", s)
		}
	}
	for _, name := range channels {
		if name == NoneSentinel {
			if len(channels) > 1 {
				return fmt.Errorf("%q silences the list and cannot be combined with a channel", NoneSentinel)
			}
			continue
		}
		if _, ok := c.Notifications.Channels[name]; !ok {
			return fmt.Errorf("no channel named %q is configured", name)
		}
	}
	return nil
}

// NotifyDefaultFor copies project status defaults, falling back to global defaults.
// Existing tickets do not inherit status defaults at send time.
func (c *Config) NotifyDefaultFor(repoPath string) []string {
	if _, project, ok := c.ProjectFor(repoPath); ok && project.Notify != nil {
		return slices.Clone(project.Notify)
	}
	return slices.Clone(c.Notifications.DefaultStatuses)
}

// NotifyChannelsFor resolves which channels a ticket's notification goes to:
// the ticket's own list, else its project's, else notifications.default. A list
// holding "none" resolves to no channels, so a project or a ticket can opt out
// of a default set above it. Validation refuses "none" beside a channel name in
// the config; a ticket names its own channels and is never validated, so the
// opt-out wins there rather than being ignored.
func (c *Config) NotifyChannelsFor(repoPath string, ticketChannels []string) []string {
	lists := [][]string{ticketChannels}
	if _, project, ok := c.ProjectFor(repoPath); ok {
		lists = append(lists, project.NotifyChannels)
	}
	lists = append(lists, c.Notifications.Default)

	for _, list := range lists {
		if len(list) == 0 {
			continue
		}
		if slices.Contains(list, NoneSentinel) {
			return nil
		}
		return slices.Clone(list)
	}
	return nil
}

// TicketPrefixFor returns the ticket-ID prefix new tickets for repoPath are
// named with: the prefix pinned by the project that owns the path, or "" when
// the path belongs to no project or the project pins none. An empty result
// leaves the caller to derive a prefix from the directory name.
func (c *Config) TicketPrefixFor(repoPath string) string {
	if _, project, ok := c.ProjectFor(repoPath); ok {
		return project.Prefix
	}
	return ""
}

// validateTicketPrefix rejects a pinned prefix that could not be part of a
// ticket ID. The prefix opens a filename, so anything outside [a-z0-9] is
// refused rather than sanitized: a silently rewritten prefix would not be the
// one the config asked for.
func validateTicketPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	for i := range len(prefix) {
		c := prefix[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		return fmt.Errorf("prefix %q must be lowercase letters and digits only", prefix)
	}
	return nil
}

// BranchNamingFor returns the branch naming mode for repoPath. A project mode
// overrides the top-level mode. Empty in-memory configs use the default mode.
func (c *Config) BranchNamingFor(repoPath string) BranchNaming {
	_, project, _ := c.ProjectFor(repoPath)
	_, naming := c.BranchSettings(project)
	return naming
}

// BranchSettings applies the overrides from an already resolved project.
func (c *Config) BranchSettings(project Project) (string, BranchNaming) {
	prefix := project.BranchPrefix
	if prefix == "" {
		prefix = c.BranchPrefix
	}
	mode := project.BranchNaming.Mode
	if mode == "" {
		mode = c.BranchNaming.Mode
	}
	if mode == "" {
		mode = BranchNamingModeDefault
	}
	return prefix, BranchNaming{Mode: mode}
}

func validateBranchNamingMode(mode string) error {
	switch mode {
	case "", BranchNamingModeOff, BranchNamingModeSlug:
		return nil
	default:
		return fmt.Errorf("branch_naming.mode %q: must be %q or %q", mode, BranchNamingModeOff, BranchNamingModeSlug)
	}
}

// NormalizeRepoPath is the form in which repository paths are compared: tilde
// expanded and cleaned. Clients that must match a project against a path typed
// by a user need the same form, since only the daemon host knows its home
// directory.
func NormalizeRepoPath(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Clean(ExpandTilde(path))
}

// ExpandTilde replaces a leading ~/ with the user's home directory.
func ExpandTilde(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	// Cleaning symlink/.. here would change the directory the path identifies.
	return home + path[1:]
}
