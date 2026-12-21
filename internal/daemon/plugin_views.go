package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) PluginView(ctx context.Context, req pluginwire.ViewRequest) (pluginwire.ViewResponse, error) {
	var empty pluginwire.ViewResponse
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if req.Source != "primary" {
		return empty, &pluginwire.ResourceError{Code: "denied", Message: "views require the primary source"}
	}
	catalog, err := d.PluginCatalog(ctx, "")
	if err != nil {
		return empty, err
	}
	if req.Board != catalog.Board || req.Revision != catalog.Revision {
		return empty, commandConflict()
	}
	i := slices.IndexFunc(catalog.Views, func(v pluginwire.ViewDescriptor) bool { return v.ID == req.View })
	if i < 0 {
		return empty, &pluginwire.ResourceError{Code: "not_found", Message: "unknown plugin view"}
	}
	desc := catalog.Views[i]
	if err := validateViewTargets(desc.Kind, req.Tickets); err != nil {
		return empty, err
	}
	plugins := d.pluginRuntime.Load().Interactive()
	if pluginCatalogRevision(req.Board, plugins) != req.Revision {
		return empty, commandConflict()
	}
	name, _, _ := strings.CutLast(desc.ID, "/")
	i = slices.IndexFunc(plugins, func(p registry.InteractivePlugin) bool { return p.Name == name })
	if i < 0 {
		return empty, commandConflict()
	}
	p := plugins[i]
	// A config reload can change which statuses appear on the board without replacing a plugin.
	key := pluginViewKey{
		config:     d.configRevision(d.config()),
		revision:   req.Revision,
		view:       req.View,
		tickets:    strings.Join(req.Tickets, "\x00"),
		readsBoard: len(req.Tickets) == 0 && slices.Contains(p.Grants, "tickets.read"),
	}
	// Cache the fully bound local view. Peer access and negotiated features
	// apply to a copy of the result, never to the shared projection.
	// Only the request that renders owns the attempt. The cache and catalog
	// can still discard a validated model before it reaches the caller.
	var c *observe.Collector
	model, err := d.pluginViews.load(ctx, key, func() (view pluginwire.ViewResponse, err error) {
		view, c, err = d.projectView(ctx, desc, req.Tickets, p, catalog.Commands)
		return view, err
	})
	if err != nil {
		decision := pluginwire.Discarded
		if failure, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
			switch failure.Code {
			case "invalid":
				decision = pluginwire.Rejected
			case "unavailable":
				decision = pluginwire.Failed
			}
		}
		c.Finish(pluginwire.Resolution{Decision: decision})
		return empty, err
	}
	if d.configRevision(d.config()) != key.config || pluginCatalogRevision(req.Board, d.pluginRuntime.Load().Interactive()) != req.Revision {
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded})
		return empty, commandConflict()
	}
	c.Finish(pluginwire.Resolution{Decision: pluginwire.Accepted})
	return model, nil
}

func validateViewTargets(kind string, ids []string) error {
	switch {
	case !pluginwire.TicketView(kind):
		if len(ids) != 0 {
			return invalidPluginRead("a board view cannot target individual tickets")
		}
	case kind == "card_badge":
		if len(ids) == 0 || len(ids) > 100 {
			return invalidPluginRead("a card badge requires 1 to 100 visible tickets")
		}
	case len(ids) != 1:
		return invalidPluginRead("a ticket view requires one ticket")
	}
	valid := func(id string) bool { return len(id) <= 255 && ticket.IsSafeID(id) }
	if pluginwire.CheckList("tickets", ids, valid) != nil {
		return invalidPluginRead("invalid or duplicate ticket ID")
	}
	return nil
}

func (d *Daemon) projectView(ctx context.Context, desc pluginwire.ViewDescriptor, ids []string, p registry.InteractivePlugin, commands []pluginwire.CommandDescriptor) (pluginwire.ViewResponse, *observe.Collector, error) {
	var empty pluginwire.ViewResponse
	r := d.pluginRuntime.Load()
	var revisions map[string]string
	if slices.ContainsFunc(commands, func(c pluginwire.CommandDescriptor) bool {
		return c.Scope == "ticket" && slices.Contains(desc.Commands, c.ID)
	}) {
		revisions = make(map[string]string)
	}
	rows, err := d.viewTickets(ctx, desc.Kind, ids, p.Grants, revisions)
	if err != nil {
		return empty, nil, err
	}
	input, err := json.Marshal(struct {
		Tickets []pluginViewTicket `json:"tickets"`
	}{rows})
	if err != nil || len(input) > 2<<20 {
		return empty, nil, &pluginwire.ResourceError{Code: "unavailable", Message: "ticket snapshot exceeds the view input limit"}
	}
	trigger := pluginwire.Trigger{Plugin: p.Name, Kind: "view", Callback: desc.ID}
	if len(ids) == 1 {
		trigger.TicketID = ids[0]
	}
	ctx, c := d.pluginHistory.Start(ctx, trigger)
	data, err := r.Project(ctx, desc.ID, p.Generation, input)
	if ctx.Err() != nil {
		return empty, c, ctx.Err()
	}
	if errors.Is(err, registry.ErrUnavailable) {
		return empty, c, commandConflict()
	}
	if err != nil {
		r.RecordViewFailure(p.Name)
		return empty, c, &pluginwire.ResourceError{Code: "unavailable", Message: "plugin view failed"}
	}
	allowed := make(map[string]bool, len(rows))
	for _, row := range rows {
		allowed[row.ID] = true
	}
	model, err := pluginwire.DecodeView(data, desc, allowed)
	if err != nil {
		r.RecordViewFailure(p.Name)
		return empty, c, invalidPluginRead("plugin returned an invalid view")
	}
	var detail string
	if len(ids) == 1 && desc.Kind != "card_badge" {
		detail = ids[0]
	}
	return pluginwire.BindView(model, desc, commands, detail, revisions), c, nil
}

type pluginViewTicket struct {
	ID             string                  `json:"id"`
	Source         string                  `json:"source"`
	Title          string                  `json:"title"`
	Status         string                  `json:"status"`
	Stage          string                  `json:"stage"`
	Pipeline       string                  `json:"pipeline"`
	Branch         string                  `json:"branch,omitempty"`
	Revision       string                  `json:"revision,omitempty"`
	History        []web.HistoryInfo       `json:"history,omitempty"`
	GraphExecution *web.GraphExecutionInfo `json:"graph_execution,omitempty"`
}

func (d *Daemon) viewTickets(ctx context.Context, kind string, ids, grants []string, revisions map[string]string) ([]pluginViewTicket, error) {
	if !slices.Contains(grants, "tickets.read") {
		if len(ids) != 0 || kind == "queue" || kind == "board_filter" {
			return nil, &pluginwire.ResourceError{Code: "denied", Message: "this view requires tickets.read"}
		}
		return []pluginViewTicket{}, nil
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	cfg := d.config()
	detail := len(ids) == 1 && kind != "card_badge"
	if len(ids) == 0 {
		ids = make([]string, 0, len(d.tickets))
		for id, ts := range d.tickets {
			if primaryBoardVisible(cfg, ts.ticket) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
	}
	rows := make([]pluginViewTicket, len(ids))
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ts := d.tickets[id]
		if ts == nil || !detail && !primaryBoardVisible(cfg, ts.ticket) {
			return nil, &pluginwire.ResourceError{Code: "not_found", Message: "ticket is unavailable for this view"}
		}
		t := ts.ticket
		rows[i] = pluginViewTicket{ID: id, Source: "primary", Title: t.Title(), Status: string(t.Status),
			Stage: t.Stage, Pipeline: t.Pipeline, Branch: t.Branch}
		var revision string
		if detail || revisions != nil {
			revision = pluginTicketRevision(t)
		}
		if revisions != nil {
			revisions[id] = revision
		}
		if detail {
			rows[i].Revision = revision
			if slices.Contains(grants, "runs.read") || slices.Contains(grants, "workflows.read") {
				rows[i].addEvidence(app.BuildView(cfg, t, true), grants)
			}
		}
	}
	return rows, nil
}

func (row *pluginViewTicket) addEvidence(v app.View, grants []string) {
	if slices.Contains(grants, "runs.read") {
		info := web.TicketInfoFromView(app.View{History: v.History})
		row.History = pluginRunHistory(info.History)
	}
	if g := v.GraphExecution; g != nil && slices.Contains(grants, "workflows.read") {
		g.Wait, g.WaitHistory = pluginWaitInfo(g.Wait), pluginWaitHistory(g.WaitHistory)
		g.Wake, g.PreviousExecutions = nil, nil
		row.GraphExecution = g
	}
}

const pluginViewCacheSize = 64

type pluginViewKey struct {
	config                  int64
	revision, view, tickets string
	readsBoard              bool
}

func (k pluginViewKey) includes(id string) bool {
	if k.tickets == "" {
		return k.readsBoard
	}
	for target := range strings.SplitSeq(k.tickets, "\x00") {
		if target == id {
			return true
		}
	}
	return false
}

type pluginViewEntry struct {
	ready   chan struct{}
	expires time.Time
	stale   bool
	data    []byte
	err     error
}

type pluginViewCache struct {
	mu      sync.Mutex
	entries map[pluginViewKey]*pluginViewEntry
}

func (c *pluginViewCache) invalidateTicket(id string) {
	c.invalidateMatching(func(key pluginViewKey) bool { return key.includes(id) })
}

func (c *pluginViewCache) invalidatePlugin(name string) {
	c.invalidateMatching(func(key pluginViewKey) bool {
		instance, _, ok := strings.CutLast(key.view, "/")
		return ok && instance == name
	})
}

func (c *pluginViewCache) invalidateMatching(matches func(pluginViewKey) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, e := range c.entries {
		if !matches(key) {
			continue
		}
		if e.expires.IsZero() {
			// Keep the entry until Lua returns so each edit does not start another worker.
			e.stale = true
		} else {
			delete(c.entries, key)
		}
	}
}

func (c *pluginViewCache) invalidate() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

func (c *pluginViewCache) load(ctx context.Context, key pluginViewKey, render func() (pluginwire.ViewResponse, error)) (pluginwire.ViewResponse, error) {
	var model pluginwire.ViewResponse
	for {
		if err := ctx.Err(); err != nil {
			return model, err
		}
		c.mu.Lock()
		e := c.entries[key]
		if e == nil || !e.expires.IsZero() && !time.Now().Before(e.expires) {
			break
		}
		refresh := e.stale
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return model, ctx.Err()
		case <-e.ready:
		}
		// A refresh can cancel the first HTTP request just as its replacement
		// joins this projection. The replacement still has a live context.
		if refresh || errors.Is(e.err, context.Canceled) || errors.Is(e.err, context.DeadlineExceeded) {
			continue
		}
		if e.err != nil {
			return model, e.err
		}
		// Clients may modify nested components. Never share their slices with another request.
		err := json.Unmarshal(e.data, &model)
		return model, err
	}
	if c.entries == nil {
		c.entries = make(map[pluginViewKey]*pluginViewEntry)
	}
	if len(c.entries) >= pluginViewCacheSize && !c.evict() {
		c.mu.Unlock()
		return model, &pluginwire.ResourceError{Code: "unavailable", Message: "too many plugin views in progress"}
	}
	e := &pluginViewEntry{ready: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	model, err := render()
	if err == nil {
		e.data, err = json.Marshal(model)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A ticket or plugin state write can invalidate the snapshot while Lua runs.
	if c.entries[key] != e || e.stale {
		model, err = pluginwire.ViewResponse{}, &pluginwire.ResourceError{Code: "conflict", Message: "view data changed; request the view again"}
	}
	if err == nil {
		e.expires = time.Now().Add(30 * time.Second)
	} else if c.entries[key] == e {
		delete(c.entries, key)
	}
	e.err = err
	close(e.ready)
	return model, err
}

func (c *pluginViewCache) evict() bool {
	var oldest pluginViewKey
	var expiry time.Time
	for key, e := range c.entries {
		if !e.expires.IsZero() && (expiry.IsZero() || e.expires.Before(expiry)) {
			oldest, expiry = key, e.expires
		}
	}
	if expiry.IsZero() {
		return false
	}
	delete(c.entries, oldest)
	return true
}
