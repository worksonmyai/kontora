package pluginwire

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReviewReport identifies the selected accepted report without exposing its contents or files.
type ReviewReport struct {
	ProjectRevision  string           `json:"project_revision,omitempty"`
	ProviderRevision string           `json:"provider_revision,omitempty"`
	ProjectPath      string           `json:"project_path,omitempty"` // Only for commands with config.read.
	ID               string           `json:"id"`
	Run              int              `json:"run"` // Zero-based within the stage.
	Stage            string           `json:"stage"`
	Project          string           `json:"project"`
	Head             string           `json:"head,omitempty"`
	External         *ReviewReference `json:"external,omitempty"`
}

type ReviewReference struct {
	Repository string `json:"repository"`
	ReviewID   string `json:"review_id"`
}

type ViewTicket struct {
	Review         *ReviewReport  `json:"review,omitempty"`
	ID             string         `json:"id"`
	Source         string         `json:"source"`
	Title          string         `json:"title"`
	Status         string         `json:"status"`
	Stage          string         `json:"stage"`
	Pipeline       string         `json:"pipeline"`
	Branch         string         `json:"branch,omitempty"`
	Revision       string         `json:"revision,omitempty"`
	History        []RunInfo      `json:"history,omitempty"`
	GraphExecution *ViewExecution `json:"graph_execution,omitempty"`
}

type ViewExecution struct {
	GraphExecution
	WaitHistory []WorkflowWait    `json:"wait_history,omitempty"`
	Transitions []GraphTransition `json:"transitions,omitempty"`
	Overrides   []GraphOverride   `json:"overrides,omitempty"`
}

const (
	maxDisplayBytes   = 256 << 10
	maxViewTextBytes  = 4096
	maxViewComponents = 256
	maxViewDepth      = 4
	maxViewColumns    = 16
	maxViewRows       = 200
)

var displayMarkup = regexp.MustCompile(DisplayMarkupPattern())

// Only a component's own text can be a code block, never a preset, label or diff line.
var componentTextPath = regexp.MustCompile(`^/components/[0-9]+(/children/[0-9]+)*/text$`)

// Reject explicit filesystem references, not division operators or HTTPS URLs.
var richFilePath = regexp.MustCompile(`(?i)\bfile:|[/\\]\.\.[/\\]|(?:^|[\s\p{Zs}"'\x60=(])(?:/[^\s/]|//[^\s/]+/|\\\\|[a-z]:[/\\]|~[/\\]|\.\.?[/\\])`)

// JSON Schema patterns have no flags. Spell out case variants so the same
// pattern works in the loader and in validators without inline flags.
func DisplayMarkupPattern() string {
	fold := func(text string) string {
		var b strings.Builder
		for _, r := range text {
			if !unicode.IsLetter(r) {
				b.WriteString(regexp.QuoteMeta(string(r)))
				continue
			}
			b.WriteRune('[')
			b.WriteRune(r)
			for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
				b.WriteRune(next)
			}
			b.WriteRune(']')
		}
		return b.String()
	}
	const space = `[\t\n\f\r ]*`
	return `<[a-zA-ZſK!?/]|\b(?:` + fold("javascript") + `|` + fold("vbscript") + `)` + space + `:|\b` + fold("data:") + space +
		`(?:` + fold("text/html") + `|` + fold("image/svg+xml") + `|` + fold("application/xhtml+xml") + `)`
}

func plainDisplayText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) }) && !displayMarkup.MatchString(s)
}

// ValidateDisplayJSON checks command result keys and values before clients display them.
func ValidateDisplayJSON(data json.RawMessage) error {
	return checkDisplayJSON(data, false, maxDisplayBytes)
}

func checkDisplayJSON(data json.RawMessage, view bool, limit int) error {
	if len(data) > limit {
		return fmt.Errorf("display JSON exceeds %d bytes", limit)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	components := 0
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return errors.New("invalid display JSON")
		}
		if dec.StackDepth() > MaxFieldDepth+1 {
			return errors.New("display JSON is nested too deeply")
		}
		switch {
		case tok.Kind() == '"':
			s := tok.String()
			if view && len(s) > maxViewTextBytes {
				return fmt.Errorf("view text exceeds %d bytes", maxViewTextBytes)
			}
			if view && strings.ContainsAny(s, "\n\t") && componentTextPath.MatchString(string(dec.StackPointer())) {
				// Check the component type after decoding; JSON member order is arbitrary.
				s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\t", " ")
			}
			if !plainDisplayText(s) {
				return errors.New("display JSON contains markup or non-printing characters")
			}
		case view && tok.Kind() == '{' && dec.StackDepth() > 1:
			// Diff lines have their own row budget, like table rows.
			if parent, _ := dec.StackIndex(dec.StackDepth() - 1); parent != '[' || dec.StackPointer().Parent().LastToken() == "lines" {
				continue
			}
			components++
			if components > maxViewComponents {
				return fmt.Errorf("view exceeds %d components", maxViewComponents)
			}
		case view && tok.Kind() == '0':
			// Check the original number before a fractional preset can round to an integer in float64.
			n, err := strconv.ParseInt(tok.String(), 10, 64)
			if err != nil || n < -maxFieldInteger || n > maxFieldInteger {
				return errors.New("view numbers must be safe integers")
			}
		case view && tok.Kind() == 'n':
			return errors.New("view fields must not be null")
		}
		if dec.StackDepth() == 0 {
			break
		}
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after display JSON")
	}
	return nil
}

// DecodeView resolves control names against the applied view and limits ticket references to its snapshot.
func DecodeView(data json.RawMessage, desc ViewDescriptor, tickets map[string]bool) (ViewModel, error) {
	return decodeView(data, desc, tickets, maxDisplayBytes)
}

func decodeView(data json.RawMessage, desc ViewDescriptor, tickets map[string]bool, limit int) (ViewModel, error) {
	if err := checkDisplayJSON(data, true, limit); err != nil {
		return ViewModel{}, err
	}
	var model ViewModel
	if err := jsonv2.Unmarshal(data, &model, jsonv2.RejectUnknownMembers(true)); err != nil {
		return ViewModel{}, fmt.Errorf("invalid view: %w", err)
	}
	if model.Components == nil {
		return ViewModel{}, errors.New("view requires a components array")
	}
	if model.ExpiresAt < 0 || model.ExpiresAt != 0 && !slices.Contains(desc.Features, "review_report") {
		return ViewModel{}, errors.New("expires_at requires a review report and a positive Unix timestamp")
	}
	plugin, id, _ := strings.Cut(desc.ID, "/")
	if plugin == "" || !plainDisplayText(plugin) || !ValidLocalID(id) {
		return ViewModel{}, errors.New("view ID must be qualified")
	}
	if err := desc.validateFeatures(); err != nil {
		return ViewModel{}, err
	}
	v := viewValidator{
		commands: make(map[string]string), tickets: tickets, card: desc.Kind == "card_badge",
		controls: slices.Contains(desc.Features, viewControls),
		rich:     slices.Contains(desc.Features, "rich_views"),
	}
	for _, command := range desc.Commands {
		owner, name, _ := strings.Cut(command, "/")
		if owner != plugin || !ValidLocalID(name) {
			return ViewModel{}, errors.New("view commands must belong to the same plugin")
		}
		v.commands[name] = command
		v.commands[command] = command
	}
	if err := v.components(model.Components, 1, ""); err != nil {
		return ViewModel{}, err
	}
	return model, nil
}

// RevalidateView checks a daemon response against the client's snapshot. Only
// command qualification and inherited ticket IDs can extend the Lua byte budget.
func RevalidateView(response ViewResponse, desc ViewDescriptor, commands []CommandDescriptor, detail string, tickets map[string]bool) (ViewResponse, error) {
	data, err := json.Marshal(ViewModel{Components: response.Components, ExpiresAt: response.ExpiresAt})
	if err != nil {
		return ViewResponse{}, err
	}
	limit := maxDisplayBytes
	if len(data) > limit {
		plugin, _, _ := strings.Cut(desc.ID, "/")
		prefix := plugin + "/"
		encoded, _ := json.Marshal(prefix)
		ticketCommands := viewTicketCommands(desc, commands)
		walkView(response.Components, detail, 1, func(c *Component, parent string) {
			if strings.HasPrefix(c.Command, prefix) {
				limit += len(encoded) - 2 // The command already had JSON quotes.
			}
			if c.Row == 0 && ticketCommands[c.Command] && c.Ticket != "" && c.Ticket == parent {
				id, _ := json.Marshal(c.Ticket)
				limit += len(`,"ticket":`) + len(id)
			}
		})
	}
	model, err := decodeView(data, desc, tickets, limit)
	if err != nil {
		return ViewResponse{}, err
	}
	if err := ValidateViewControls(model, desc, commands); err != nil {
		return ViewResponse{}, err
	}
	return BindView(model, desc, commands, detail, response.TargetRevisions), nil
}

// BindReportControls stamps all controls, including table actions, after Lua validation.
func (v ViewResponse) BindReportControls(binding string) {
	walkView(v.Components, "", 1, func(c *Component, _ string) {
		if c.isControl() {
			c.ReportBinding = binding
		}
	})
}

func viewTicketCommands(desc ViewDescriptor, commands []CommandDescriptor) map[string]bool {
	ticketCommands := make(map[string]bool)
	for _, c := range commands {
		if c.Scope == "ticket" && slices.Contains(desc.Commands, c.ID) {
			ticketCommands[c.ID] = true
		}
	}
	return ticketCommands
}

func walkView(items []Component, parent string, depth int, visit func(*Component, string)) {
	if depth > maxViewDepth {
		return // Revalidation walks the response before decodeView rejects deeper trees.
	}
	for i := range items {
		c := &items[i]
		id := cmp.Or(c.Ticket, parent)
		visit(c, parent)
		for j := range c.Actions {
			visit(&c.Actions[j], "")
		}
		walkView(c.Children, id, depth+1, visit)
	}
}

// BindView resolves controls in a validated model. A row action always names its
// own ticket. Other queue controls must match the selected list entry.
func BindView(model ViewModel, desc ViewDescriptor, commands []CommandDescriptor, detail string, revisions map[string]string) ViewResponse {
	out := ViewResponse{Components: model.Components, ExpiresAt: model.ExpiresAt}
	ticketCommands := viewTicketCommands(desc, commands)
	bind := func(id string) {
		if rev := revisions[id]; id != "" && len(ticketCommands) != 0 && validCallbackText(rev) {
			if out.TargetRevisions == nil {
				out.TargetRevisions = make(map[string]string)
			}
			out.TargetRevisions[id] = rev
		}
	}
	bind(detail)
	walkView(out.Components, detail, 1, func(c *Component, parent string) {
		switch {
		case ticketCommands[c.Command]:
			c.Ticket = cmp.Or(c.Ticket, parent)
			if c.Row != 0 || desc.Kind != "queue" {
				bind(c.Ticket)
			}
		case desc.Kind == "card_badge":
			// Even a board button needs its placement ID. The card menu can
			// also offer an implicit ticket action without a control.
			bind(c.Ticket)
		case c.Command != "":
			c.Ticket = ""
		}
		for _, listed := range c.Tickets {
			bind(listed)
		}
	})
	return out
}

type viewValidator struct {
	commands map[string]string
	tickets  map[string]bool
	card     bool
	controls bool
	rich     bool
}

func (v viewValidator) components(items []Component, depth int, parent string) error {
	if depth > maxViewDepth && len(items) != 0 {
		return fmt.Errorf("view exceeds %d component levels", maxViewDepth)
	}
	for i := range items {
		c := &items[i]
		if (parent == "tabs") != (c.Type == "tab") {
			return fmt.Errorf("components[%d]: invalid tabs/tab nesting", i+1)
		}
		if (parent == "timeline") != (c.Type == "event") {
			return fmt.Errorf("components[%d]: invalid timeline/event nesting", i+1)
		}
		if v.card && depth == 1 && c.Ticket == "" {
			return fmt.Errorf("components[%d]: card badge requires a ticket", i+1)
		}
		if c.Row != 0 {
			return fmt.Errorf("components[%d]: row requires a table action", i+1)
		}
		if err := v.component(c); err != nil {
			return fmt.Errorf("components[%d]: %w", i+1, err)
		}
		for j := range c.Actions {
			if err := v.rowAction(&c.Actions[j], len(c.Rows)); err != nil {
				return fmt.Errorf("components[%d].actions[%d]: %w", i+1, j+1, err)
			}
		}
		if err := v.components(c.Children, depth+1, c.Type); err != nil {
			return fmt.Errorf("components[%d].children: %w", i+1, err)
		}
	}
	return nil
}

func (v viewValidator) component(c *Component) error {
	if c.ReportBinding != "" {
		return errors.New("report binding is assigned by the host")
	}
	switch c.Tone {
	case "", "ok", "warn", "error", "neutral":
	default:
		return errors.New("unsupported tone")
	}
	switch {
	case c.Type != "code" && strings.ContainsAny(c.Text, "\n\t"):
		return errors.New("only code can contain newlines or tabs")
	case c.Lines != nil && c.Type != "diff":
		return errors.New("lines require a diff")
	case c.Ticket != "" && !v.tickets[c.Ticket]:
		return errors.New("ticket is outside the view snapshot")
	case c.URL != "" && c.Type != "link":
		return errors.New("url requires a link")
	case c.Command != "" && !c.isControl():
		return errors.New("command requires a button or form")
	case c.Tickets != nil && c.Type != "ticket_list":
		return errors.New("only a ticket_list can specify tickets")
	case (c.Columns != nil || c.Rows != nil) && c.Type != "table" && c.Type != "chart":
		return errors.New("columns and rows require a table or chart")
	}
	if err := v.controlOptions(c); err != nil {
		return err
	}
	return v.content(c)
}

func (v viewValidator) content(c *Component) error {
	switch c.Type {
	case "section", "tabs", "tab", "timeline", "event", "code", "diff":
		if !v.rich {
			return errors.New("rich components require rich_views")
		}
		return validateRichComponent(c)
	case "text", "badge", "stat", "key_value":
		if strings.TrimSpace(c.Label+c.Text+c.Value) == "" {
			return errors.New("component requires display text")
		}
	case "button", "form":
		command, ok := v.commands[c.Command]
		if !ok {
			return errors.New("control requires a command declared by the view")
		}
		c.Command = command
		// The wire omits empty options. Keep the same control identity after a JSON round trip.
		if len(c.Preset) == 0 {
			c.Preset = nil
		}
		if len(c.Choices) == 0 {
			c.Choices = nil
		}
		if len(c.Children) == 0 {
			c.Children = nil
		}
	case "table", "chart":
		return validateViewTable(c)
	case "ticket_list":
		if len(c.Tickets) > maxViewRows {
			return fmt.Errorf("ticket list exceeds %d entries", maxViewRows)
		}
		return CheckList("tickets", c.Tickets, func(id string) bool { return id != "" && v.tickets[id] })
	case "progress":
		n, err := strconv.ParseUint(c.Value, 10, 8)
		if err != nil || n > 100 || strconv.FormatUint(n, 10) != c.Value {
			return errors.New("progress value must be an integer from 0 to 100")
		}
	case "link":
		if !validViewURL(c.URL) {
			return errors.New("link requires an absolute HTTPS URL without credentials or a query string")
		}
	default:
		return errors.New("unknown component type")
	}
	return nil
}

// UnmarshalJSONFrom distinguishes a blank diff line from missing text.
func (line *DiffLine) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var raw struct {
		Kind string  `json:"kind"`
		Text *string `json:"text"`
	}
	if err := jsonv2.UnmarshalDecode(dec, &raw); err != nil {
		return err
	}
	if raw.Text == nil {
		return errors.New("diff line requires text")
	}
	*line = DiffLine{Kind: raw.Kind, Text: *raw.Text}
	return nil
}

func validateRichComponent(c *Component) error {
	if c.Value != "" || c.Type != "code" && c.Text != "" {
		return errors.New("unexpected rich component content")
	}
	if richFilePath.MatchString(c.Label) || richFilePath.MatchString(c.Text) {
		return errors.New("rich content must not contain file paths")
	}
	switch c.Type {
	case "code":
		if c.Children != nil || strings.TrimSpace(c.Text) == "" {
			return errors.New("code requires text and no children")
		}
	case "diff":
		if c.Children != nil || len(c.Lines) == 0 || len(c.Lines) > maxViewRows {
			return fmt.Errorf("diff requires 1 to %d lines and no children", maxViewRows)
		}
		for i, line := range c.Lines {
			switch line.Kind {
			case "context", "add", "remove":
			default:
				return fmt.Errorf("lines[%d]: invalid diff kind", i+1)
			}
			if richFilePath.MatchString(line.Text) {
				return fmt.Errorf("lines[%d]: file paths are not allowed", i+1)
			}
		}
	default:
		if len(c.Children) == 0 {
			return fmt.Errorf("%s requires children", c.Type)
		}
		optionalLabel := c.Type == "tabs" || c.Type == "timeline"
		if (!optionalLabel || c.Label != "") && strings.TrimSpace(c.Label) == "" {
			return fmt.Errorf("%s requires a non-blank label", c.Type)
		}
	}
	return nil
}

func validateViewTable(c *Component) error {
	if c.PageSize < 0 || c.PageSize > maxViewRows {
		return fmt.Errorf("page_size must be between 0 and %d", maxViewRows)
	}
	if len(c.Columns) == 0 || len(c.Columns) > maxViewColumns || len(c.Rows) > maxViewRows {
		return fmt.Errorf("table requires 1 to %d columns and at most %d rows", maxViewColumns, maxViewRows)
	}
	for _, column := range c.Columns {
		if strings.TrimSpace(column) == "" {
			return errors.New("table column names must not be blank")
		}
	}
	for i, row := range c.Rows {
		if len(row) != len(c.Columns) {
			return fmt.Errorf("rows[%d] must have %d cells", i+1, len(c.Columns))
		}
	}
	return nil
}

func validViewURL(raw string) bool {
	if !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, `\<>"?`) || strings.ContainsFunc(raw, unicode.IsSpace) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || !ValidPermission("http:https://"+u.Host) {
		return false
	}
	// url.Parse decodes percent escapes in the host, path and fragment.
	return plainDisplayText(u.Host) && !strings.ContainsFunc(u.Host, unicode.IsSpace) &&
		plainDisplayText(u.Path) && plainDisplayText(u.Fragment)
}
