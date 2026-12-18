package cli

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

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

func discoverPlugins(client *remote.Client, target string) (pluginwire.PluginCatalog, error) {
	if target != "" && (!ticket.IsSafeID(target) || strings.TrimSpace(target) != target || strings.ContainsFunc(target, unicode.IsControl)) {
		return pluginwire.PluginCatalog{}, errors.New("--ticket requires an exact primary ticket ID")
	}
	catalog, err := client.PluginCatalog(target)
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
			return writePluginJSON(w, map[string]any{"name": name, "permissions": plugin.Permissions, "grants": plugin.Grants})
		default:
			return writePluginJSON(w, plugin)
		}
	}
	return fmt.Errorf("unknown configured plugin %q", name)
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
