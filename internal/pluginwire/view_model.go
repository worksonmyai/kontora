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

const (
	maxDisplayBytes   = 256 << 10
	maxViewTextBytes  = 4096
	maxViewComponents = 256
	maxViewDepth      = 4
	maxViewColumns    = 16
	maxViewRows       = 200
)

var displayMarkup = regexp.MustCompile(DisplayMarkupPattern())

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
			if !plainDisplayText(s) {
				return errors.New("display JSON contains markup or non-printing characters")
			}
		case view && tok.Kind() == '{' && dec.StackDepth() > 1:
			// Every object below the root is a component. Count them before allocating the tree.
			components++
			if components > maxViewComponents {
				return fmt.Errorf("view exceeds %d components", maxViewComponents)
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
	plugin, id, _ := strings.Cut(desc.ID, "/")
	if plugin == "" || !plainDisplayText(plugin) || !ValidLocalID(id) {
		return ViewModel{}, errors.New("view ID must be qualified")
	}
	v := viewValidator{commands: make(map[string]string), tickets: tickets, card: desc.Kind == "card_badge"}
	for _, command := range desc.Commands {
		owner, name, _ := strings.Cut(command, "/")
		if owner != plugin || !ValidLocalID(name) {
			return ViewModel{}, errors.New("view commands must belong to the same plugin")
		}
		v.commands[name] = command
		v.commands[command] = command
	}
	if err := v.components(model.Components, 1); err != nil {
		return ViewModel{}, err
	}
	return model, nil
}

// RevalidateView checks a daemon response against the client's snapshot. Only
// command qualification and inherited ticket IDs can extend the Lua byte budget.
func RevalidateView(response ViewResponse, desc ViewDescriptor, commands []CommandDescriptor, detail string, tickets map[string]bool) (ViewResponse, error) {
	data, err := json.Marshal(ViewModel{Components: response.Components})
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
			if ticketCommands[c.Command] && c.Ticket != "" && c.Ticket == parent {
				id, _ := json.Marshal(c.Ticket)
				limit += len(`,"ticket":`) + len(id)
			}
		})
	}
	model, err := decodeView(data, desc, tickets, limit)
	if err != nil {
		return ViewResponse{}, err
	}
	return BindView(model, desc, commands, detail, response.TargetRevisions), nil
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
		walkView(c.Children, id, depth+1, visit)
	}
}

// BindView resolves controls in a validated model. Queue clients must also
// match the selected list entry before enabling a ticket command.
func BindView(model ViewModel, desc ViewDescriptor, commands []CommandDescriptor, detail string, revisions map[string]string) ViewResponse {
	out := ViewResponse{Components: model.Components}
	ticketCommands := viewTicketCommands(desc, commands)
	bind := func(id string) {
		if id != "" && revisions[id] != "" && len(ticketCommands) != 0 {
			if out.TargetRevisions == nil {
				out.TargetRevisions = make(map[string]string)
			}
			out.TargetRevisions[id] = revisions[id]
		}
	}
	bind(detail)
	walkView(out.Components, detail, 1, func(c *Component, parent string) {
		switch {
		case ticketCommands[c.Command]:
			c.Ticket = cmp.Or(c.Ticket, parent)
			if desc.Kind != "queue" {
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
}

func (v viewValidator) components(items []Component, depth int) error {
	if depth > maxViewDepth && len(items) != 0 {
		return fmt.Errorf("view exceeds %d component levels", maxViewDepth)
	}
	for i := range items {
		c := &items[i]
		if v.card && depth == 1 && c.Ticket == "" {
			return fmt.Errorf("components[%d]: card badge requires a ticket", i+1)
		}
		if err := v.component(c); err != nil {
			return fmt.Errorf("components[%d]: %w", i+1, err)
		}
		if err := v.components(c.Children, depth+1); err != nil {
			return fmt.Errorf("components[%d].children: %w", i+1, err)
		}
	}
	return nil
}

func (v viewValidator) component(c *Component) error {
	switch c.Tone {
	case "", "ok", "warn", "error", "neutral":
	default:
		return errors.New("unsupported tone")
	}
	switch {
	case c.Ticket != "" && !v.tickets[c.Ticket]:
		return errors.New("ticket is outside the view snapshot")
	case c.URL != "" && c.Type != "link":
		return errors.New("url requires a link")
	case c.Command != "" && c.Type != "button" && c.Type != "form":
		return errors.New("command requires a button or form")
	case c.Tickets != nil && c.Type != "ticket_list":
		return errors.New("only a ticket_list can specify tickets")
	case (c.Columns != nil || c.Rows != nil) && c.Type != "table":
		return errors.New("columns and rows require a table")
	}
	return v.content(c)
}

func (v viewValidator) content(c *Component) error {
	switch c.Type {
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
	case "table":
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

func validateViewTable(c *Component) error {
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
