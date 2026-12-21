package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// yamlQuote wraps a string in double quotes if it contains characters
// that are special in YAML (colons, hashes, brackets, etc.).
// Simple alphanumeric values are left unquoted.
func yamlQuote(s string) string {
	if s == "" || strings.TrimSpace(s) != s || strings.ContainsAny(s, ":#{}&*!|>'\"%@`,[]\\") {
		return fmt.Sprintf("%q", s)
	}
	switch strings.ToLower(s) {
	case "null", "~", "true", "false", "yes", "no", "on", "off":
		return fmt.Sprintf("%q", s)
	}
	return s
}

type NewOpts struct {
	ID       string // Pre-generated ID; if empty, GenerateID is called.
	Path     string
	Pipeline string
	Agent    string
	Status   string
	Title    string
	Body     string
	Branch   string
	// BaseBranch names the branch the work branch starts from. Empty means the
	// repository's default branch.
	BaseBranch string
	// RemoteBase is set after the daemon verifies the base of a pull request or branch input on its remote.
	RemoteBase bool
	// ScheduledAt is an RFC 3339 instant the daemon promotes the ticket at. A
	// scheduled ticket is created open, and the whole file is written once, so a
	// watching daemon never sees it as todo before the schedule is in place.
	ScheduledAt string
	NoEdit      bool
	// Kind is "epic" for a ticket that groups others, empty for ordinary work.
	// An epic is always created open; creation never starts its supervisor.
	Kind string
	// EpicExecution may mark an epic as "agent" without activating it.
	EpicExecution string
	// Parent files the new ticket under an epic.
	Parent string
	// Nil Notify inherits project or global defaults. An explicit empty slice opts out.
	// Channels resolve at send time unless explicitly set.
	Notify         []string
	NotifyChannels []string
}

// New creates a ticket file and optionally opens it in $EDITOR.
func New(cfg *config.Config, opts NewOpts) (string, error) {
	return NewContext(context.Background(), cfg, opts)
}

func NewContext(ctx context.Context, cfg *config.Config, opts NewOpts) (string, error) {
	prepared, err := PrepareNewTicket(cfg, opts)
	if err != nil {
		return "", err
	}
	dir := config.ExpandTilde(cfg.TicketsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating tickets dir: %w", err)
	}
	path := filepath.Join(dir, prepared.ID+".md")
	if err := ticket.CreateOfflineContext(ctx, path, prepared.Data); err != nil {
		return "", fmt.Errorf("writing ticket file: %w", err)
	}
	if !opts.NoEdit {
		if err := Edit(dir, cfg.Editor, prepared.ID); err != nil {
			return prepared.ID, err
		}
	}
	return prepared.ID, nil
}

type PreparedNewTicket struct {
	ID     string
	Data   []byte
	parent *ticket.Ticket
}

// ValidateParent checks the fresh parent against the inputs to repository validation.
// A changed path or execution mode can require another Git lookup outside the lock.
func (p PreparedNewTicket) ValidateParent(parent *ticket.Ticket) error {
	if parent.Kind != ticket.KindEpic {
		return fmt.Errorf("%w: %s is not an epic", app.ErrNotAnEpic, parent.ID)
	}
	if p.parent == nil || parent.ID != p.parent.ID ||
		(parent.IsAgentEpic() && (!p.parent.IsAgentEpic() || parent.Path != p.parent.Path)) {
		return fmt.Errorf("%w: parent %s changed during creation; retry", app.ErrInvalidState, parent.ID)
	}
	return nil
}

func PrepareNewTicket(cfg *config.Config, opts NewOpts) (PreparedNewTicket, error) {
	resolved, err := ResolveNewTicket(cfg, opts)
	if err != nil {
		return PreparedNewTicket{}, err
	}
	if err := resolved.CheckRepository(); err != nil {
		return PreparedNewTicket{}, err
	}
	return resolved.Prepare(cfg)
}

// ResolvedNewTicket is a checked new ticket before Kontora assigns its ID and
// creation time. Resolving it reads the board and config but writes nothing.
type ResolvedNewTicket struct {
	opts   NewOpts
	parent *ticket.Ticket
}

// Opts returns the options with defaults applied.
func (r ResolvedNewTicket) Opts() NewOpts { return r.opts }

func ResolveNewTicket(cfg *config.Config, opts NewOpts) (ResolvedNewTicket, error) {
	if opts.Title == "" {
		return ResolvedNewTicket{}, fmt.Errorf("title is required")
	}
	if opts.ScheduledAt != "" {
		at, err := ticket.ParseSchedule(opts.ScheduledAt)
		if err != nil {
			return ResolvedNewTicket{}, err
		}
		if ticket.SchedulePast(at, time.Now()) {
			return ResolvedNewTicket{}, fmt.Errorf("%s is in the past: %s", ticket.FieldScheduledAt, ticket.FormatSchedule(at))
		}
		opts.ScheduledAt = ticket.FormatSchedule(at)
		if opts.Status == "" {
			opts.Status = "open"
		} else if opts.Status != "open" {
			return ResolvedNewTicket{}, fmt.Errorf("a scheduled ticket is created open, not %q: the schedule is what moves it to todo", opts.Status)
		}
	}
	if err := checkEpicOpts(&opts); err != nil {
		return ResolvedNewTicket{}, err
	}
	parent, err := resolveParent(cfg, &opts)
	if err != nil {
		return ResolvedNewTicket{}, err
	}
	if opts.Path == "" {
		return ResolvedNewTicket{}, fmt.Errorf("-path is required")
	}
	if opts.Status == "" {
		opts.Status = "todo"
	}
	if opts.Status != "open" && opts.Status != "todo" {
		return ResolvedNewTicket{}, fmt.Errorf("status must be \"open\" or \"todo\", got %q", opts.Status)
	}

	opts.resolveDefaults(cfg)
	if err := cfg.ValidateNotifyFields(opts.Notify, opts.NotifyChannels); err != nil {
		return ResolvedNewTicket{}, fmt.Errorf("%w: %v", web.ErrInvalidNotify, err)
	}

	// A name the config does not know would otherwise sit in the frontmatter
	// until the daemon picked the ticket up and paused it.
	if opts.Pipeline != "" {
		if _, ok := cfg.Pipelines[opts.Pipeline]; !ok {
			return ResolvedNewTicket{}, fmt.Errorf("unknown pipeline %q", opts.Pipeline)
		}
	}
	if opts.Agent != "" {
		if _, ok := cfg.Agents[opts.Agent]; !ok {
			return ResolvedNewTicket{}, fmt.Errorf("%w %q", app.ErrUnknownAgent, opts.Agent)
		}
	}
	return ResolvedNewTicket{opts: opts, parent: parent}, nil
}

// CheckRepository runs the read-only repository check for a ticket that can
// start without review.
func (r ResolvedNewTicket) CheckRepository() error {
	opts := r.opts
	// An open ticket is a draft, which is why it skips the check. A scheduled one
	// is a commitment to run unattended, so the repository has to be right now
	// rather than at a pickup nobody is watching.
	if opts.Kind == string(ticket.KindEpic) || (opts.Status == "open" && opts.ScheduledAt == "") {
		return nil
	}
	if opts.RemoteBase {
		return checkRepoCheckout(config.ExpandTilde(opts.Path))
	}
	return CheckRepo(opts.Path, opts.BaseBranch)
}

// Prepare assigns the ID and renders the ticket file.
func (r ResolvedNewTicket) Prepare(cfg *config.Config) (PreparedNewTicket, error) {
	opts := r.opts
	id := opts.ID
	if id == "" {
		var err error
		id, err = GenerateID(cfg, opts.Path)
		if err != nil {
			return PreparedNewTicket{}, fmt.Errorf("generating id: %w", err)
		}
	}

	if !ticket.IsSafeID(id) {
		return PreparedNewTicket{}, fmt.Errorf("unsafe ticket id %q", id)
	}
	content, err := ticketFrontmatter(id, opts, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return PreparedNewTicket{}, err
	}
	return PreparedNewTicket{ID: id, Data: []byte(content), parent: r.parent}, nil
}

// An epic skips the project and top-level defaults: it cannot have a pipeline,
// and supervisor defaults are resolved only when it is explicitly started.
func (opts *NewOpts) resolveDefaults(cfg *config.Config) {
	if opts.Kind == string(ticket.KindEpic) {
		return
	}
	opts.Pipeline, opts.Agent = cfg.ResolveTicketDefaults(opts.Path, opts.Pipeline, opts.Agent, opts.Parent != "")
	if opts.Notify == nil {
		opts.Notify = cfg.NotifyDefaultFor(opts.Path)
	}
}

// ticketFrontmatter renders the whole ticket file. Every optional field is a
// line that is either written or absent: an empty value is not the same as no
// value for the round-trip parser, and a stamped empty field would show up in
// the dashboard as a field somebody set.
func ticketFrontmatter(id string, opts NewOpts, created string) (string, error) {
	line := func(key, value string) string {
		if value == "" {
			return ""
		}
		return fmt.Sprintf("%s: %s\n", key, yamlQuote(value))
	}
	var notifications []byte
	if opts.Notify != nil || len(opts.NotifyChannels) > 0 {
		var statuses *[]string
		if opts.Notify != nil {
			statuses = &opts.Notify
		}
		var err error
		notifications, err = yaml.Marshal(struct {
			Notify         *[]string `yaml:"notify,omitempty,flow"`
			NotifyChannels []string  `yaml:"notify_channels,omitempty,flow"`
		}{statuses, opts.NotifyChannels})
		if err != nil {
			return "", fmt.Errorf("encoding notification fields: %w", err)
		}
	}
	// Quoted rather than passed through line(): the daemon stores the instant
	// quoted, and a round-trip has to leave the line as it found it.
	scheduled := ""
	if opts.ScheduledAt != "" {
		scheduled = fmt.Sprintf("scheduled_at: %q\n", opts.ScheduledAt)
	}
	body := "\n"
	if opts.Body != "" {
		body = "\n" + opts.Body + "\n"
	}
	return fmt.Sprintf("---\nid: %s\nkontora: true\n%s%sstatus: %s\n%s%s%s%s%s%s%spath: %s\ncreated: %s\n---\n# %s\n%s",
		id,
		line("kind", opts.Kind),
		line("epic_execution", opts.EpicExecution),
		yamlQuote(opts.Status),
		line("pipeline", opts.Pipeline),
		line("agent", opts.Agent),
		line("branch", opts.Branch),
		line("base_branch", opts.BaseBranch),
		scheduled,
		line("parent", opts.Parent),
		notifications,
		yamlQuote(opts.Path), created, opts.Title, body), nil
}

// checkEpicOpts validates the epic-only rules and settles the status an epic is
// created with. It takes a pointer because "an epic is created open" is a
// default as well as a rule. A ticket with no kind passes through untouched.
func checkEpicOpts(opts *NewOpts) error {
	if opts.EpicExecution != "" && opts.EpicExecution != ticket.EpicExecutionAgent {
		return fmt.Errorf("unknown epic_execution %q", opts.EpicExecution)
	}
	if opts.Kind == "" {
		if opts.EpicExecution != "" {
			return fmt.Errorf("epic_execution requires kind: epic")
		}
		return nil
	}
	if opts.Kind != string(ticket.KindEpic) {
		return fmt.Errorf("kind must be %q, got %q", ticket.KindEpic, opts.Kind)
	}
	if opts.ScheduledAt != "" {
		return fmt.Errorf("an epic cannot be scheduled; start its supervisor explicitly")
	}
	if config.ClearNone(opts.Pipeline) != "" {
		return fmt.Errorf("an epic has no pipeline")
	}
	opts.Pipeline = ""
	opts.Agent = config.ClearNone(opts.Agent)
	if opts.Parent != "" {
		return fmt.Errorf("epics do not nest")
	}
	switch opts.Status {
	case "":
		opts.Status = "open"
	case "open":
	default:
		return fmt.Errorf("an epic is created open, not %q: creation does not start its supervisor", opts.Status)
	}
	return nil
}

// resolveParent checks the epic a new ticket is filed under and rewrites the
// option to the full id, so -parent takes a prefix the way every other ticket
// argument does. Service.SetParent enforces the same rules on an existing
// ticket; without this the creation path is the way around them, and a bad
// parent reaches the file as a dangling reference nothing reports.
func resolveParent(cfg *config.Config, opts *NewOpts) (*ticket.Ticket, error) {
	if opts.Parent == "" {
		return nil, nil
	}
	repo := store.NewDiskRepo(cfg.TicketsDir)
	parentID, err := repo.Resolve(opts.Parent)
	if err != nil {
		return nil, fmt.Errorf("parent %s: %w", opts.Parent, err)
	}
	st, err := repo.Get(parentID)
	if err != nil {
		return nil, fmt.Errorf("parent %s: %w", parentID, err)
	}
	if st.Ticket.Kind != ticket.KindEpic {
		return nil, fmt.Errorf("%w: %s is not an epic", app.ErrNotAnEpic, parentID)
	}
	if opts.Path == "" {
		opts.Path = st.Ticket.Path
	}
	if err := app.ValidateEpicChildRepository(st.Ticket, &ticket.Ticket{ID: opts.ID, Path: opts.Path}); err != nil {
		return nil, err
	}
	opts.Parent = parentID
	return st.Ticket, nil
}

// ReadDescription reads the markdown a ticket body starts with. The path "-"
// reads stdin, which is how a caller pipes a rendered description in. Trailing
// newlines are trimmed because New adds its own.
func ReadDescription(path string, stdin io.Reader) (string, error) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("reading description: %w", err)
	}
	return strings.TrimRight(string(data), "\n"), nil
}
