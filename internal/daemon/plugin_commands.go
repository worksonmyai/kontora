package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/plugin/receipt"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (h *pluginHost) PluginStateChanged() {
	h.d.pluginViews.invalidatePlugin(h.name)
	if h.d.broker != nil {
		h.d.broker.Broadcast(web.TicketEvent{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: h.name}})
	}
}

func (d *Daemon) pluginBoard() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(d.instanceName+"\x00"+expandTilde(d.config().TicketsDir))))
}

func pluginCatalogRevision(board string, plugins []registry.InteractivePlugin) string {
	h := sha256.New()
	h.Write([]byte(board))
	for _, p := range plugins {
		fmt.Fprintf(h, "\x00%s\x00%s", p.Name, p.Generation)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (d *Daemon) PluginCatalog(ctx context.Context, id string) (pluginwire.PluginCatalog, error) {
	return d.pluginCatalog(ctx, id, web.PluginFeatures(ctx))
}

// TicketFieldCatalog pairs the applied schema with the registry snapshot the
// operator inspected. A reload between the two reads requires a fresh catalog.
func (d *Daemon) TicketFieldCatalog(revision string) (pluginwire.TicketFieldCatalog, error) {
	d.mu.Lock()
	r := d.pluginRuntime.Load()
	if r == nil || revision != pluginCatalogRevision(d.pluginBoard(), r.Interactive()) {
		d.mu.Unlock()
		return nil, commandConflict()
	}
	fields := d.config().TicketFields
	d.mu.Unlock()
	if fields == nil {
		return pluginwire.TicketFieldCatalog{}, nil
	}
	return fields.Clone(), nil
}

func (d *Daemon) pluginCatalog(ctx context.Context, id string, features []string) (pluginwire.PluginCatalog, error) {
	if web.PluginPeer(ctx).Client != "" {
		features = nil
	}
	catalog := pluginwire.PluginCatalog{Board: d.pluginBoard(), Commands: []pluginwire.CommandDescriptor{}, Views: []pluginwire.ViewDescriptor{}, Forms: []pluginwire.SettingsForm{}}
	r := d.pluginRuntime.Load()
	if r == nil {
		return catalog, &pluginwire.ResourceError{Code: "unavailable", Message: "plugin registry unavailable"}
	}
	plugins, packages := r.InteractiveCatalog()
	catalog.Packages = packages
	catalog.Revision = pluginCatalogRevision(catalog.Board, plugins)
	for _, p := range plugins {
		appendPluginCatalog(&catalog, p, features)
	}
	if id != "" {
		rev, err := d.commandTicketRevision(ctx, id)
		if err != nil {
			return catalog, err
		}
		catalog.TargetRevision = rev
	}
	return catalog, nil
}

func appendPluginCatalog(catalog *pluginwire.PluginCatalog, p registry.InteractivePlugin, features []string) {
	prefix := p.Name + "/"
	var hidden []string
	for _, c := range p.Descriptor.Commands {
		if c.Job != "" && (!slices.Contains(features, "jobs") || !slices.Contains(p.Grants, "jobs.run")) {
			hidden = append(hidden, c.ID)
			continue
		}
		c.ID = prefix + c.ID
		c.Fields = pluginwire.PublicFields(c.Fields)
		c.Result = pluginwire.PublicFields(c.Result)
		catalog.Commands = append(catalog.Commands, c)
	}
	for _, v := range p.Descriptor.Views {
		if slices.Contains(v.Features, "review_report") {
			for _, id := range v.Commands {
				catalog.ReportCommands = append(catalog.ReportCommands, prefix+id)
			}
		}
		if v.Query != nil && (!slices.Contains(features, "view_queries") || !slices.Contains(p.Grants, "tickets.read")) ||
			slices.Contains(v.Features, "rich_views") && !slices.Contains(features, "rich_views") ||
			slices.ContainsFunc(v.Commands, func(id string) bool { return slices.Contains(hidden, id) }) {
			continue
		}
		v.ID = prefix + v.ID
		v.Commands = slices.Clone(v.Commands)
		for i, id := range v.Commands {
			v.Commands[i] = prefix + id
		}
		catalog.Views = append(catalog.Views, v)
	}
	form := func(kind, id string, fields []pluginwire.Field) {
		if len(fields) > 0 {
			catalog.Forms = append(catalog.Forms, pluginwire.SettingsForm{Kind: kind, ID: id, Fields: pluginwire.PublicFields(fields)})
		}
	}
	form("plugin", p.Name, p.Descriptor.Settings)
	for _, ch := range p.Descriptor.ChannelTypes {
		form("channel", prefix+ch.Type, ch.Fields)
	}
	for _, a := range p.Descriptor.Actions {
		form("action", prefix+a.Name, a.Fields)
	}
	for _, w := range p.Descriptor.WaitModes {
		form("wait", prefix+w.Mode, w.Fields)
	}
}

func (d *Daemon) commandTicketRevision(ctx context.Context, id string) (string, error) {
	if !ticket.IsSafeID(id) {
		return "", invalidPluginRead("invalid ticket id")
	}
	info, err := d.pluginReadTicket(ctx, pluginReadTarget{ID: id, Source: "primary"})
	if err != nil {
		return "", &pluginwire.ResourceError{Code: "not_found", Message: "ticket is unavailable"}
	}
	return info.Revision, nil
}

func commandOutcome(record receipt.Record) pluginwire.CommandResponse {
	out := pluginwire.CommandResponse{RequestID: record.RequestID, Status: "complete", Result: record.Result, Error: record.Error}
	if record.Finished.IsZero() {
		out.Error = &pluginwire.ResourceError{Code: "uncertain", Message: "no recorded outcome; inspect the effect before issuing another request"}
	}
	if out.Error != nil {
		out.Status = "failed"
		if out.Error.Code == "uncertain" {
			out.Status = "uncertain"
		}
	}
	return out
}

func (d *Daemon) pluginPeerScope(ctx context.Context) (string, error) {
	peer := web.PluginPeer(ctx)
	if peer.Client == "" {
		return "", nil
	}
	if peer.Board != d.pluginBoard() {
		return "", commandConflict()
	}
	// Two owners can use the same instance name and ticket path.
	return fmt.Sprintf("peer:%x:", sha256.Sum256([]byte(peer.Owner+"\x00"+peer.Board+"\x00"+peer.Client))), nil
}

func (d *Daemon) PluginRequest(ctx context.Context, id string) (pluginwire.CommandResponse, error) {
	scope, err := d.pluginPeerScope(ctx)
	if err != nil {
		return pluginwire.CommandResponse{}, err
	}
	record, err := d.pluginReceipts().Lookup(scope+"command:"+d.pluginBoard(), id)
	if errors.Is(err, fs.ErrNotExist) {
		return pluginwire.CommandResponse{}, &pluginwire.ResourceError{Code: "not_found", Message: "command request not found"}
	}
	if err != nil {
		return pluginwire.CommandResponse{}, &pluginwire.ResourceError{Code: "unavailable", Message: "could not read command receipt"}
	}
	return commandOutcome(record), nil
}

func commandConflict() error {
	return &pluginwire.ResourceError{Code: "conflict", Message: "board, catalog or ticket changed; inspect it again"}
}

func (d *Daemon) RunPlugin(ctx context.Context, req pluginwire.CommandRequest) (pluginwire.CommandResponse, error) {
	var empty pluginwire.CommandResponse
	if req.Source != "primary" {
		return empty, &pluginwire.ResourceError{Code: "denied", Message: "commands require the primary source"}
	}
	if req.Board != d.pluginBoard() {
		return empty, commandConflict()
	}
	if !web.ValidPluginRequestID(req.RequestID) {
		return empty, invalidPluginRead("invalid command request ID")
	}
	if len(req.Args) == 0 {
		req.Args = json.RawMessage(`{}`)
	}
	if len(req.Args) > 32<<10 || !req.Args.IsValid() {
		return empty, invalidPluginRead("invalid or oversized arguments")
	}
	identity := req
	identity.Features = nil
	input, err := json.Marshal(identity)
	if err != nil {
		return empty, invalidPluginRead("invalid command request")
	}
	scope, err := d.pluginPeerScope(ctx)
	if err != nil {
		return empty, err
	}
	store, namespace := d.pluginReceipts(), scope+"command:"+req.Board
	// A completed request remains recoverable even after reload, removal or a ticket edit.
	var command checkedPluginCommand
	if _, err = store.Lookup(namespace, req.RequestID); errors.Is(err, fs.ErrNotExist) {
		if command, err = d.checkCommand(ctx, req); err != nil {
			return empty, err
		}
		if command.Job != "" {
			for retries := 0; ; retries++ {
				out, err := d.admitPluginJob(req, command, input)
				if !errors.Is(err, errJobPageChanged) {
					return out, err
				}
				if retries == 2 {
					return empty, staleViewPage()
				}
				// Recheck outside the queue lock. An unrelated edit may leave the page intact.
				command, err = d.checkCommand(ctx, req)
				if err != nil {
					return empty, err
				}
			}
		}
	} else if err != nil {
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "could not read command receipt"}
	}
	record, fresh, err := store.Begin(namespace, req.RequestID, req.Command, input)
	if err != nil {
		if failure, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
			return empty, failure
		}
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "could not record command request"}
	}
	if !fresh {
		return commandOutcome(record), nil
	}
	// Lua can use the ID for provider calls. Keep the original in the receipt and response.
	if scope != "" {
		req.RequestID = fmt.Sprintf("peer:%x", sha256.Sum256([]byte(scope+req.RequestID)))
	}
	// The client may disconnect after admission. The registry still cancels work on shutdown.
	name, _, _ := strings.CutLast(req.Command, "/")
	callCtx, attempt := d.pluginHistory.Start(context.WithoutCancel(ctx), pluginwire.Trigger{
		Plugin: name, Kind: "command", Callback: req.Command, TicketID: req.Ticket, RequestID: record.RequestID,
	})
	result, failure := d.executeCommand(callCtx, req, command)
	if err := store.Finish(namespace, record, result, failure); err == nil {
		record.Result, record.Error, record.Finished = result, failure, time.Now()
	} else {
		d.log.Error("save plugin command outcome", "command", req.Command, "err", err)
	}
	outcome := commandOutcome(record)
	decision := pluginwire.Complete
	switch outcome.Status {
	case "uncertain":
		d.pluginRuntime.Load().RecordCommandUncertain(req.Command)
		decision = pluginwire.Uncertain
	case "failed":
		decision = pluginwire.Failed
	}
	attempt.Finish(pluginwire.Resolution{Decision: decision})
	return outcome, nil
}

var errJobPageChanged = errors.New("board changed during job admission")

// The private snapshot must precede publication on the shared board. A losing
// candidate can never run: its ID is not in the winning receipt.
func (d *Daemon) admitPluginJob(req pluginwire.CommandRequest, c checkedPluginCommand, input json.RawMessage) (pluginwire.CommandResponse, error) {
	var empty pluginwire.CommandResponse
	if len(c.args) > pluginwire.MaxResultDataBytes {
		return empty, invalidPluginRead("oversized job arguments")
	}
	fingerprint, err := receipt.Fingerprint(input)
	if err != nil {
		return empty, invalidPluginRead("invalid job request")
	}
	q := &d.pluginJobs
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.rows == nil || q.failure != nil {
		return empty, jobUnavailable()
	}
	store, namespace := d.pluginReceipts(), "command:"+req.Board
	// Another local launcher may have won while we inspected the control.
	if record, err := store.Lookup(namespace, req.RequestID); err == nil {
		if record.Operation != req.Command || record.Fingerprint != fingerprint {
			return empty, &pluginwire.ResourceError{Code: "conflict", Message: "request_id already used with different input"}
		}
		return commandOutcome(record), nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return empty, jobUnavailable()
	}
	plugins := d.pluginRuntime.Load().Interactive()
	if req.Board != q.store.Board || req.Revision != pluginCatalogRevision(req.Board, plugins) {
		return empty, commandConflict()
	}
	name, _, _ := strings.CutLast(req.Command, "/")
	idx := slices.IndexFunc(plugins, func(p registry.InteractivePlugin) bool {
		return p.Name == name && p.Generation == c.generation && slices.Contains(p.Grants, "jobs.run")
	})
	if idx < 0 {
		return empty, commandConflict()
	}
	if req.Inspection != nil && req.Inspection.Page != nil {
		changed := func() bool {
			return c.boardVersion != d.pluginViews.boardVersion.Load() || c.config != d.configRevision(d.config())
		}
		if changed() {
			return empty, errJobPageChanged
		}
		store.BeforePublish = func() (func(), error) {
			d.pluginViews.publication.Lock()
			if changed() {
				d.pluginViews.publication.Unlock()
				return nil, errJobPageChanged
			}
			return d.pluginViews.publication.Unlock, nil
		}
	}
	if q.full() {
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "plugin job queue is full"}
	}
	now := time.Now().UTC()
	job := jobs.Record{
		RequestID: req.RequestID, Plugin: name, Job: c.Job, Status: "prepared",
		Board: req.Board, Command: req.Command, Nonce: rand.Text(),
		Identity: plugins[idx].Identity, Digest: plugins[idx].Digest, Args: c.args, Created: now, Updated: now, Next: now,
	}
	job.ID = q.admissionID(job, fingerprint)
	if err := q.save(job); err != nil {
		return empty, jobUnavailable()
	}
	result, _ := json.Marshal(map[string]string{"job_id": job.ID})
	record, fresh, err := store.Admit(namespace, req.RequestID, req.Command, input, result)
	if err != nil {
		if errors.Is(err, errJobPageChanged) {
			q.remove(job.ID)
			return empty, errJobPageChanged
		}
		// Publication may have succeeded before a directory sync failed. Keep
		// that candidate for startup reconciliation rather than deleting it.
		if failure, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
			q.remove(job.ID)
			return empty, failure
		}
		q.stop(err)
		return empty, jobUnavailable()
	}
	if !fresh {
		q.remove(job.ID)
	} else {
		q.signal()
	}
	return commandOutcome(record), nil
}

type checkedPluginCommand struct {
	pluginwire.CommandDescriptor
	generation   string
	boardVersion uint64
	config       int64
	args         json.RawMessage
	review       *pluginwire.ReviewReport
}

func (d *Daemon) checkCommand(ctx context.Context, req pluginwire.CommandRequest) (checkedPluginCommand, error) {
	var empty checkedPluginCommand
	r := d.pluginRuntime.Load()
	if r == nil {
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "plugin registry unavailable"}
	}
	plugins := r.Interactive()
	if req.Board != d.pluginBoard() || req.Revision != pluginCatalogRevision(req.Board, plugins) {
		return empty, commandConflict()
	}
	name, local, _ := strings.CutLast(req.Command, "/")
	for _, p := range plugins {
		if p.Name != name {
			continue
		}
		for _, c := range p.Descriptor.Commands {
			if c.ID != local {
				continue
			}
			if web.PluginPeer(ctx).Client != "" && (c.Scope != "ticket" || c.Job != "" || slices.ContainsFunc(p.Descriptor.Views, func(v pluginwire.ViewDescriptor) bool {
				return slices.Contains(v.Features, "review_report") && slices.Contains(v.Commands, local)
			})) {
				return empty, &pluginwire.ResourceError{Code: "denied", Message: "peers can only run ordinary ticket commands"}
			}
			if c.Job != "" && (!slices.Contains(req.Features, "jobs") || !slices.Contains(p.Grants, "jobs.run")) {
				return empty, &pluginwire.ResourceError{Code: "denied", Message: "job launch requires jobs support and jobs.run"}
			}
			if c.Confirmation != "" && !req.Confirmed {
				return empty, &pluginwire.ResourceError{Code: "denied", Message: "confirmation required"}
			}
			if c.Scope == "ticket" {
				revision, err := d.commandTicketRevision(ctx, req.Ticket)
				if err != nil || revision != req.TargetRevision {
					return empty, commandConflict()
				}
			} else if req.Ticket != "" || req.TargetRevision != "" {
				return empty, invalidPluginRead("board command cannot target a ticket")
			}
			args, err := pluginwire.ValidateFields(c.Fields, req.Args)
			if err != nil {
				return empty, invalidPluginRead(err.Error())
			}
			checked := checkedPluginCommand{CommandDescriptor: c, generation: p.Generation, args: args}
			if req.Inspection != nil {
				checked.boardVersion = d.pluginViews.boardVersion.Load()
				checked.config = d.configRevision(d.config())
				var ok bool
				checked.review, ok = d.inspectPluginControl(ctx, &p, req, args)
				if !ok {
					return empty, commandConflict()
				}
			}
			return checked, nil
		}
	}
	return empty, &pluginwire.ResourceError{Code: "not_found", Message: "unknown command"}
}

func (d *Daemon) inspectPluginControl(ctx context.Context, p *registry.InteractivePlugin, req pluginwire.CommandRequest, args json.RawMessage) (*pluginwire.ReviewReport, bool) {
	inspection := req.Inspection
	control := inspection.Control
	views := p.Descriptor.Views
	i := slices.IndexFunc(views, func(v pluginwire.ViewDescriptor) bool { return p.Name+"/"+v.ID == inspection.View })
	if i < 0 || control.Command != req.Command || pluginwire.ValidateControlArgs(control, args) != nil {
		return nil, false
	}
	if inspection.ReportID != "" && (len(inspection.Tickets) != 1 || inspection.Tickets[0] != req.Ticket) {
		return nil, false
	}
	if (views[i].Query != nil) != (inspection.Page != nil) {
		return nil, false
	}
	var query *pluginwire.PageQuery
	if inspection.Page != nil {
		query = &inspection.Page.Query
	}
	model, review, err := d.pluginView(ctx, pluginwire.ViewRequest{
		Board: req.Board, Revision: req.Revision, Source: req.Source,
		View: inspection.View, Tickets: inspection.Tickets, ReportID: inspection.ReportID, Features: req.Features, Query: query,
	}, inspection)
	return review, err == nil && model.TargetRevisions[req.Ticket] == req.TargetRevision && inspection.Matches(model.Components, views[i].Kind, req.Ticket)
}

func (d *Daemon) executeCommand(ctx context.Context, req pluginwire.CommandRequest, c checkedPluginCommand) (json.RawMessage, *pluginwire.ResourceError) {
	limit, err := time.ParseDuration(c.Timeout)
	if err != nil || limit > time.Minute {
		limit = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	started := false
	result, err := d.pluginRuntime.Load().Invoke(ctx, "command", req.Command, c.generation, func(ctx context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		// The callback may have waited in the queue. Reinspect the control and
		// pass exactly the report used to render it, never client-supplied data.
		current, err := d.checkCommand(ctx, req)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(current.review, c.review) {
			return nil, commandConflict()
		}
		input := map[string]any{"plugin": info, "args": current.args, "request_id": req.RequestID, "ticket_id": req.Ticket, "revision": req.TargetRevision, "source": req.Source, "board": req.Board}
		if current.review != nil {
			input["review"] = current.review
		}
		started = true
		return json.Marshal(input)
	})
	if err != nil {
		if !started {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, &pluginwire.ResourceError{Code: "timeout", Message: "command timed out waiting for the plugin"}
			}
			return nil, resourceFailure(commandConflict())
		}
		if refusal, ok := err.(*pluginwire.CommandRefusal); ok && ctx.Err() == nil {
			return nil, refusal.Public(c.CommandDescriptor)
		}
		return nil, &pluginwire.ResourceError{Code: "uncertain", Message: "command did not return a usable response; inspect its effects"}
	}
	validated, err := pluginwire.ValidateFields(c.Result, result)
	if err != nil || len(validated) > 32<<10 || pluginwire.ValidateDisplayJSON(validated) != nil {
		return nil, &pluginwire.ResourceError{Code: "invalid", Message: "command returned an invalid result"}
	}
	var public map[string]json.RawMessage
	if err := json.Unmarshal(validated, &public); err != nil {
		return nil, resourceFailure(err)
	}
	for _, f := range pluginwire.PublicFields(c.Result) {
		if f.Sensitive {
			delete(public, f.Name)
		}
	}
	out, err := json.Marshal(public)
	if err != nil {
		return nil, resourceFailure(err)
	}
	return out, nil
}
