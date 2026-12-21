package cli

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

type PluginRunOptions struct {
	Ticket, Args, RequestID  string
	Revision, TargetRevision string
	Confirmed                bool
}

func validPluginTicketID(id string) bool {
	return ticket.IsSafeID(id) && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

func discoverPlugins(client *remote.Client, target string) (pluginwire.PluginCatalog, error) {
	if target != "" && !validPluginTicketID(target) {
		return pluginwire.PluginCatalog{}, errors.New("--ticket requires an exact primary ticket ID")
	}
	catalog, err := client.PluginCatalogWithFeatures(target, []string{"jobs"})
	if err != nil {
		return catalog, err
	}
	if catalog.Board == "" || catalog.Revision == "" || strings.ContainsFunc(catalog.Revision, unicode.IsControl) {
		return catalog, errors.New("the daemon did not return a valid board and catalog revision")
	}
	if target != "" && (catalog.TargetRevision == "" || strings.ContainsFunc(catalog.TargetRevision, unicode.IsControl)) {
		return catalog, errors.New("the daemon did not return a valid ticket revision")
	}
	return catalog, nil
}

func PluginCatalog(client *remote.Client, target string, w io.Writer) error {
	catalog, err := discoverPlugins(client, target)
	if err != nil {
		return err
	}
	return writePluginJSON(w, catalog)
}

func (o PluginRunOptions) request(catalog pluginwire.PluginCatalog, name string) (pluginwire.CommandRequest, error) {
	req := pluginwire.CommandRequest{
		Board: catalog.Board, Revision: catalog.Revision, Source: "primary", Ticket: o.Ticket,
		Command: name, Args: json.RawMessage(o.Args), Confirmed: o.Confirmed, RequestID: o.RequestID,
	}
	if o.Revision != "" && o.Revision != catalog.Revision {
		// The current catalog may no longer list the command. The daemon checks the
		// original revisions against the receipt and rejects stale first attempts.
		if o.RequestID != "" && (o.Ticket == "") == (o.TargetRevision == "") {
			req.Revision, req.TargetRevision = o.Revision, o.TargetRevision
			return req, nil
		}
		return req, errors.New("the plugin catalog changed; inspect it again with kontora plugin catalog")
	}
	i := slices.IndexFunc(catalog.Commands, func(c pluginwire.CommandDescriptor) bool { return c.ID == name })
	if i < 0 {
		return req, fmt.Errorf("unknown plugin command %q; see kontora plugin catalog", name)
	}
	cmd := catalog.Commands[i]
	if cmd.Job != "" {
		req.Features = []string{"jobs"}
	}
	switch cmd.Scope {
	case "board":
		if o.Ticket != "" || o.TargetRevision != "" {
			return req, errors.New("a board command does not accept --ticket or --target-revision")
		}
	case "ticket":
		if o.Ticket == "" {
			return req, errors.New("a ticket command requires --ticket")
		}
		if o.RequestID == "" && o.TargetRevision != "" && o.TargetRevision != catalog.TargetRevision {
			return req, errors.New("the ticket changed; inspect it again before running the command")
		}
		req.TargetRevision = cmp.Or(o.TargetRevision, catalog.TargetRevision)
	default:
		return req, fmt.Errorf("unsupported command scope %q", cmd.Scope)
	}
	// The daemon applies defaults from the private schema. Send only the caller's arguments.
	if _, err := pluginwire.ValidateFields(cmd.Fields, req.Args); err != nil {
		return req, fmt.Errorf("--args: %w", err)
	}
	if cmd.Confirmation != "" && !o.Confirmed {
		flags := "--confirm --revision " + QuoteShellArg(catalog.Revision)
		if req.TargetRevision != "" {
			flags += " --target-revision " + QuoteShellArg(req.TargetRevision)
		}
		return req, fmt.Errorf("%q requires confirmation: %q. To accept, repeat with %s", name, cmd.Confirmation, flags)
	}
	return req, nil
}

func RunPlugin(client *remote.Client, name string, opts PluginRunOptions, w, diagnostics io.Writer) error {
	plugin, command, _ := strings.Cut(name, "/")
	if plugin == "" || !pluginwire.ValidLocalID(command) {
		return errors.New("plugin run requires PLUGIN/COMMAND")
	}
	if opts.Args == "" {
		opts.Args = "{}"
	}
	if args := json.RawMessage(opts.Args); !args.IsValid() || args.Kind() != '{' {
		return errors.New("--args must be a JSON object with unique keys")
	}
	if opts.RequestID != "" && !web.ValidPluginRequestID(opts.RequestID) {
		return errors.New("invalid plugin request ID")
	}
	catalog, err := discoverPlugins(client, opts.Ticket)
	if err != nil {
		return err
	}
	req, err := opts.request(catalog, name)
	if err != nil {
		return err
	}
	if req.RequestID == "" {
		req.RequestID = rand.Text()
	}
	// A disconnect can leave the command running. Print the ID and any revisions
	// the CLI chose so the caller can repeat the same request.
	recovery := "request_id: " + req.RequestID + "\n"
	if opts.Revision == "" {
		recovery += "revision: " + req.Revision + "\n"
	}
	if opts.TargetRevision == "" && req.TargetRevision != "" {
		recovery += "target_revision: " + req.TargetRevision + "\n"
	}
	if _, err := io.WriteString(diagnostics, recovery); err != nil {
		return err
	}
	response, err := client.RunPlugin(req)
	if err != nil {
		return fmt.Errorf("%w (request lookup: kontora plugin request -- %s)", err, req.RequestID)
	}
	if err := writeCommandResponse(w, response); err != nil {
		return err
	}
	if response.Status == "uncertain" {
		return fmt.Errorf("command outcome uncertain; inspect kontora plugin request -- %s before retrying", req.RequestID)
	}
	if response.Status == "failed" {
		return errors.New("plugin command failed")
	}
	return nil
}

func PluginDiagnostics(client *remote.Client, sub, name string, w io.Writer) error {
	diagnostics, err := client.PluginDiagnostics()
	if err != nil {
		return err
	}
	if sub == "inspect" && name == "" {
		return writePluginJSON(w, diagnostics)
	}
	for _, plugin := range diagnostics.Plugins {
		if plugin.Name != name {
			continue
		}
		switch sub {
		case "logs":
			return writePluginJSON(w, plugin.Logs)
		case "permissions":
			out := map[string]any{"name": name, "permissions": plugin.Permissions, "grants": plugin.Grants}
			if len(plugin.Providers) != 0 {
				out["providers"] = plugin.Providers
			}
			return writePluginJSON(w, out)
		default:
			return writePluginJSON(w, plugin)
		}
	}
	return fmt.Errorf("unknown configured plugin %q", name)
}

func PluginHistory(client *remote.Client, q pluginwire.HistoryQuery, w io.Writer) error {
	page, err := client.PluginHistory(q)
	if err != nil {
		return err
	}
	return writePluginJSON(w, page)
}

func PluginTrace(client *remote.Client, id string, w io.Writer) error {
	trace, err := client.PluginTrace(id)
	if err != nil {
		return err
	}
	return writePluginJSON(w, trace)
}

// Decode only saved identifiers, scheduling and status. Ticket detail also
// contains command lines, probe output, errors, inputs and earlier executions.
type pluginTicketState struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	Pipeline       string `json:"pipeline,omitempty"`
	Stage          string `json:"stage,omitempty"`
	GraphExecution *struct {
		ExecutionID string `json:"execution_id"`
		Revision    uint64 `json:"revision"`
		CurrentNode string `json:"current_node"`
		Wait        *struct {
			ID          string    `json:"id"`
			ExecutionID string    `json:"execution_id,omitempty"`
			NodeID      string    `json:"node_id,omitempty"`
			Kind        string    `json:"kind"`
			Phase       string    `json:"phase"`
			PollCount   int       `json:"poll_count"`
			Disarmed    bool      `json:"disarmed"`
			RequestedAt time.Time `json:"requested_at,omitzero"`
			Until       time.Time `json:"until,omitzero"`
			Deadline    time.Time `json:"deadline,omitzero"`
			NextPoll    time.Time `json:"next_poll,omitzero"`
		} `json:"wait,omitempty"`
	} `json:"graph_execution,omitempty"`
}

type pluginExplanation struct {
	Saved               pluginTicketState    `json:"saved"`
	HistoryStartedAt    time.Time            `json:"history_started_at,omitzero"`
	HistoryExpired      bool                 `json:"history_expired,omitempty"`
	Omitted             uint64               `json:"omitted"`
	Evicted             uint64               `json:"evicted"`
	CurrentWaitHistory  string               `json:"current_wait_history"`
	CurrentWaitAttempts []pluginwire.Attempt `json:"current_wait_attempts"`
	HistoricalAttempts  []pluginwire.Attempt `json:"historical_attempts"`
}

func PluginExplain(client *remote.Client, id string, w io.Writer) error {
	if !validPluginTicketID(id) || !utf8.ValidString(id) || len(id) > 255 {
		return errors.New("--ticket requires an exact primary ticket ID")
	}
	saved, err := readPluginTicketState(client, id)
	if err != nil {
		return err
	}
	// A probe can release one wait and start another while we page. Retry
	// once from the newest page rather than mixing evidence across waits.
	for range 2 {
		out := pluginExplanation{Saved: saved, CurrentWaitAttempts: []pluginwire.Attempt{}, HistoricalAttempts: []pluginwire.Attempt{}}
		if err := out.loadAttempts(client); err != nil {
			return err
		}
		latest, err := readPluginTicketState(client, id)
		if err != nil {
			return err
		}
		if reflect.DeepEqual(saved, latest) {
			out.Saved.filterIdentifiers()
			return writePluginJSON(w, out)
		}
		saved = latest
	}
	return errors.New("ticket changed while reading plugin history; retry the explanation")
}

// Ticket frontmatter can contain free-form text even in identifier fields.
func (s *pluginTicketState) filterIdentifiers() {
	s.Status = pluginwire.DiagnosticID(s.Status)
	s.Pipeline = pluginwire.DiagnosticID(s.Pipeline)
	s.Stage = pluginwire.DiagnosticID(s.Stage)
	if g := s.GraphExecution; g != nil {
		g.ExecutionID = pluginwire.DiagnosticID(g.ExecutionID)
		g.CurrentNode = pluginwire.DiagnosticID(g.CurrentNode)
		if wait := g.Wait; wait != nil {
			wait.ID = pluginwire.DiagnosticID(wait.ID)
			wait.ExecutionID = pluginwire.DiagnosticID(wait.ExecutionID)
			wait.NodeID = pluginwire.DiagnosticID(wait.NodeID)
			wait.Kind = pluginwire.DiagnosticCallback(wait.Kind)
			wait.Phase = pluginwire.DiagnosticID(wait.Phase)
		}
	}
}

func readPluginTicketState(client *remote.Client, id string) (pluginTicketState, error) {
	var saved pluginTicketState
	raw, err := client.ScopedTicket(web.TicketLookupPrimary, id)
	if err != nil {
		return saved, err
	}
	if err := jsonv2.Unmarshal(raw, &saved); err != nil || saved.ID != id {
		return pluginTicketState{}, errors.New("invalid saved ticket state")
	}
	return saved, nil
}

// Other callbacks can fill a whole page before the newest probe. Never
// infer a missing attempt from the first page or from the saved poll count.
func (out *pluginExplanation) loadAttempts(client *remote.Client) error {
	var executionID, waitID string
	out.CurrentWaitHistory = "no_plugin_wait"
	if g := out.Saved.GraphExecution; g != nil && g.Wait != nil && ticket.IsPluginWaitKind(g.Wait.Kind) {
		out.CurrentWaitHistory = "missing"
		if g.ExecutionID == g.Wait.ExecutionID {
			executionID, waitID = g.ExecutionID, g.Wait.ID
		}
	}
	q := pluginwire.HistoryQuery{TicketID: out.Saved.ID, Limit: 100}
	seen := make(map[string]bool)
	// The daemon retains at most 1,000 attempts, or ten full pages.
	for range 10 {
		page, err := client.PluginHistory(q)
		if remote.IsPluginHistoryExpired(err) {
			out.HistoryExpired = true
			return nil
		}
		if err != nil {
			return err
		}
		out.HistoryStartedAt, out.Omitted, out.Evicted = page.StartedAt, page.Omitted, page.Evicted
		for _, a := range page.Attempts {
			if a.TicketID != q.TicketID {
				return errors.New("daemon returned plugin history for a different ticket")
			}
			if a.Kind == "probe" && executionID != "" && a.ExecutionID == executionID && waitID != "" && a.WaitID == waitID {
				out.CurrentWaitHistory = "matched"
				out.CurrentWaitAttempts = append(out.CurrentWaitAttempts, a)
			} else {
				out.HistoricalAttempts = append(out.HistoricalAttempts, a)
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		if seen[page.NextCursor] {
			return errors.New("daemon repeated a plugin history cursor")
		}
		seen[page.NextCursor] = true
		q.Cursor = page.NextCursor
	}
	return errors.New("daemon returned too many plugin history pages")
}

func PluginJobs(client *remote.Client, w io.Writer) error {
	rows, err := client.PluginJobs()
	if err != nil {
		return err
	}
	return writePluginJSON(w, rows)
}

func PluginJob(client *remote.Client, id string, cancel bool, w io.Writer) error {
	operation := client.PluginJob
	if cancel {
		operation = client.CancelPluginJob
	}
	job, err := operation(id)
	if err != nil {
		return err
	}
	return writePluginJSON(w, job)
}

func PluginDeliveries(client *remote.Client, w io.Writer) error {
	rows, err := client.PluginDeliveries()
	if err != nil {
		return err
	}
	return writePluginJSON(w, rows)
}

func PluginRequest(client *remote.Client, id string, w io.Writer) error {
	response, err := client.PluginRequest(id)
	if err != nil {
		return err
	}
	return writeCommandResponse(w, response)
}

func writeCommandResponse(w io.Writer, response pluginwire.CommandResponse) error {
	if len(response.Result) != 0 {
		if err := pluginwire.ValidateDisplayJSON(response.Result); err != nil {
			return fmt.Errorf("invalid plugin result: %w", err)
		}
	}
	return writePluginJSON(w, response)
}
