package daemon

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// An inspection is local to this daemon lifetime. Identical Lua buttons must
// not be transferable by replacing the enclosing inspection's report ID.
var reportBindingKey = []byte(rand.Text())

func reportBinding(req pluginwire.ViewRequest, revision string, review *pluginwire.ReviewReport) string {
	mac := hmac.New(sha256.New, reportBindingKey)
	_ = json.NewEncoder(mac).Encode([]any{req, revision, review})
	return hex.EncodeToString(mac.Sum(nil))
}

func (d *Daemon) PluginView(ctx context.Context, req pluginwire.ViewRequest) (pluginwire.ViewResponse, error) {
	model, _, err := d.pluginView(ctx, req, nil)
	return model, err
}

func (d *Daemon) pluginView(ctx context.Context, req pluginwire.ViewRequest, inspection *pluginwire.ControlInspection) (pluginwire.ViewResponse, *pluginwire.ReviewReport, error) {
	var empty pluginwire.ViewResponse
	if err := ctx.Err(); err != nil {
		return empty, nil, err
	}
	if req.Source != "primary" {
		return empty, nil, &pluginwire.ResourceError{Code: "denied", Message: "views require the primary source"}
	}
	catalog, err := d.pluginCatalog(ctx, "", req.Features)
	if err != nil {
		return empty, nil, err
	}
	desc, err := requestedView(req, catalog)
	if err != nil {
		return empty, nil, err
	}
	return d.renderPluginView(ctx, req, inspection, catalog, desc)
}

func requestedView(req pluginwire.ViewRequest, catalog pluginwire.PluginCatalog) (pluginwire.ViewDescriptor, error) {
	var empty pluginwire.ViewDescriptor
	if req.Board != catalog.Board || req.Revision != catalog.Revision {
		return empty, commandConflict()
	}
	i := slices.IndexFunc(catalog.Views, func(v pluginwire.ViewDescriptor) bool { return v.ID == req.View })
	if i < 0 {
		return empty, &pluginwire.ResourceError{Code: "not_found", Message: "unknown plugin view"}
	}
	desc := catalog.Views[i]
	if desc.Query == nil && req.Query != nil {
		return empty, invalidPluginRead("view does not accept a query")
	}
	if err := validateViewTargets(desc.Kind, req.Tickets); err != nil {
		return empty, err
	}
	if slices.Contains(desc.Features, "review_report") != (req.ReportID != "") {
		return empty, invalidPluginRead("report_id is required for review report views and forbidden for other views")
	}
	return desc, nil
}

func (d *Daemon) renderPluginView(ctx context.Context, req pluginwire.ViewRequest, inspection *pluginwire.ControlInspection, catalog pluginwire.PluginCatalog, desc pluginwire.ViewDescriptor) (pluginwire.ViewResponse, *pluginwire.ReviewReport, error) {
	var empty pluginwire.ViewResponse
	var err error
	plugins := d.pluginRuntime.Load().Interactive()
	if pluginCatalogRevision(req.Board, plugins) != req.Revision {
		return empty, nil, commandConflict()
	}
	name, _, _ := strings.CutLast(desc.ID, "/")
	i := slices.IndexFunc(plugins, func(p registry.InteractivePlugin) bool { return p.Name == name })
	if i < 0 {
		return empty, nil, commandConflict()
	}
	p := plugins[i]
	// A config reload can change which statuses appear on the board without replacing a plugin.
	cfg := d.config()
	key := pluginViewKey{
		config:     d.configRevision(cfg),
		revision:   req.Revision,
		view:       req.View,
		reportID:   req.ReportID,
		tickets:    strings.Join(req.Tickets, "\x00"),
		readsBoard: len(req.Tickets) == 0 && slices.Contains(p.Grants, "tickets.read"),
	}
	var page *pluginViewPage
	var boardVersion uint64
	if desc.Query != nil {
		boardVersion = d.pluginViews.boardVersion.Load()
		page, err = d.selectViewPage(ctx, req, desc.Query)
		if err != nil {
			return empty, nil, err
		}
		if inspection != nil && (inspection.Page == nil || *inspection.Page != page.page) {
			return empty, nil, staleViewPage()
		}
		key.snapshot, key.cursor = page.page.Snapshot, page.page.Query.Cursor
	}
	var review *pluginwire.ReviewReport
	if req.ReportID != "" {
		if desc.Kind != "workflow_evidence" || web.PluginPeer(ctx).Client != "" {
			return empty, nil, &pluginwire.ResourceError{Code: "denied", Message: "review reports require a local workflow evidence view"}
		}
		if !slices.Contains(p.Grants, "tickets.read") {
			return empty, nil, &pluginwire.ResourceError{Code: "denied", Message: "this view requires tickets.read"}
		}
		// Check the receipt even on a cache hit: it can disappear independently
		// of the ticket, plugin, and config revisions.
		review, err = d.verifiedReview(req.Tickets[0], req.ReportID)
		if err != nil {
			return empty, nil, err
		}
		// The durable package identity includes the applied provider policy.
		review.ProviderRevision = p.Identity
	}
	if inspection != nil {
		// Expiry can change the available choices without a state write.
		d.pluginViews.invalidateMatching(func(k pluginViewKey) bool { return k == key })
	}
	// Cache the fully bound local view. Peer access and negotiated features
	// apply to a copy of the result, never to the shared projection.
	// Only the request that renders owns the attempt. The cache and catalog
	// can still discard a validated model before it reaches the caller.
	var c *observe.Collector
	model, err := d.pluginViews.load(ctx, key, func() (view pluginwire.ViewResponse, err error) {
		view, c, err = d.projectView(ctx, desc, req.Tickets, p, catalog.Commands, review, page)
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
		return empty, nil, err
	}
	if page != nil && d.pluginViews.boardVersion.Load() != boardVersion {
		current, err := d.selectViewPage(ctx, req, desc.Query)
		if err != nil || current.page != page.page {
			c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded})
			if err != nil {
				return empty, nil, err
			}
			return empty, nil, staleViewPage()
		}
	}
	if d.configRevision(d.config()) != key.config || pluginCatalogRevision(req.Board, d.pluginRuntime.Load().Interactive()) != req.Revision {
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded})
		return empty, nil, commandConflict()
	}
	if review != nil {
		model.BindReportControls(reportBinding(req, model.TargetRevisions[req.Tickets[0]], review))
		// Views never get filesystem paths. A command with config.read can
		// compare this snapshot with each live projects.list response.
		if inspection != nil && slices.Contains(p.Grants, "config.read") {
			review.ProjectPath = config.NormalizeRepoPath(cfg.Projects[review.Project].Path)
		}
	}
	c.Finish(pluginwire.Resolution{Decision: pluginwire.Accepted})
	return model, review, nil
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

func (d *Daemon) projectView(ctx context.Context, desc pluginwire.ViewDescriptor, ids []string, p registry.InteractivePlugin, commands []pluginwire.CommandDescriptor, review *pluginwire.ReviewReport, page *pluginViewPage) (pluginwire.ViewResponse, *observe.Collector, error) {
	var empty pluginwire.ViewResponse
	r := d.pluginRuntime.Load()
	var revisions map[string]string
	if slices.ContainsFunc(commands, func(c pluginwire.CommandDescriptor) bool {
		return c.Scope == "ticket" && slices.Contains(desc.Commands, c.ID)
	}) {
		revisions = make(map[string]string)
	}
	var rows []pluginwire.ViewTicket
	var metadata *pluginwire.ViewPage
	var err error
	if page != nil {
		rows, err = d.pageTickets(ctx, page.entries, revisions)
		metadata = &page.page
	} else {
		rows, err = d.viewTickets(ctx, desc.Kind, ids, p.Grants, revisions)
	}
	if err != nil {
		return empty, nil, err
	}
	if review != nil {
		rows[0].Review = review
	}
	input, err := json.Marshal(struct {
		Tickets []pluginwire.ViewTicket `json:"tickets"`
		Page    *pluginwire.ViewPage    `json:"page,omitempty"`
	}{rows, metadata})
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
	if err == nil {
		err = pluginwire.ValidateViewControls(model, desc, commands)
	}
	if err != nil {
		r.RecordViewFailure(p.Name)
		return empty, c, invalidPluginRead("plugin returned an invalid view")
	}
	var detail string
	if len(ids) == 1 && desc.Kind != "card_badge" {
		detail = ids[0]
	}
	response := pluginwire.BindView(model, desc, commands, detail, revisions)
	response.Page = metadata
	return response, c, nil
}

func (d *Daemon) viewTickets(ctx context.Context, kind string, ids, grants []string, revisions map[string]string) ([]pluginwire.ViewTicket, error) {
	if !slices.Contains(grants, "tickets.read") {
		if len(ids) != 0 || kind == "queue" || kind == "board_filter" {
			return nil, &pluginwire.ResourceError{Code: "denied", Message: "this view requires tickets.read"}
		}
		return []pluginwire.ViewTicket{}, nil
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
	rows := make([]pluginwire.ViewTicket, len(ids))
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ts := d.tickets[id]
		if ts == nil || !detail && !primaryBoardVisible(cfg, ts.ticket) {
			return nil, &pluginwire.ResourceError{Code: "not_found", Message: "ticket is unavailable for this view"}
		}
		t := ts.ticket
		rows[i] = pluginwire.ViewTicket{ID: id, Source: "primary", Title: t.Title(), Status: string(t.Status),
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
				addPluginViewEvidence(&rows[i], app.BuildView(cfg, t, true), grants)
			}
		}
	}
	return rows, nil
}

func addPluginViewEvidence(row *pluginwire.ViewTicket, v app.View, grants []string) {
	if slices.Contains(grants, "runs.read") {
		info := web.TicketInfoFromView(app.View{History: v.History})
		row.History = pluginRunHistory(info.History)
	}
	if g := v.GraphExecution; g != nil && slices.Contains(grants, "workflows.read") {
		row.GraphExecution = &pluginwire.ViewExecution{
			GraphExecution: pluginGraphExecution(g), WaitHistory: pluginWaitHistory(g.WaitHistory),
			Transitions: pluginTransitions(g.Transitions), Overrides: pluginOverrides(g.Overrides),
		}
	}
}

const pluginViewCacheSize = 64

type pluginViewKey struct {
	config                            int64
	revision, view, tickets, reportID string
	readsBoard                        bool
	snapshot, cursor                  string
}

func (k pluginViewKey) includes(id string) bool {
	if k.tickets == "" {
		return k.readsBoard && k.snapshot == ""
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
	publication  sync.Mutex
	boardVersion atomic.Uint64
	mu           sync.Mutex
	entries      map[pluginViewKey]*pluginViewEntry
}

// Writers hold d.mu until the new index is visible. A job that inspected the
// previous version must publish its receipt before this point or inspect again.
func (c *pluginViewCache) changingBoard() {
	c.publication.Lock()
	c.boardVersion.Add(1)
	c.publication.Unlock()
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
		if err == nil && model.ExpiresAt != 0 && model.ExpiresAt <= time.Now().Unix() {
			model = pluginwire.ViewResponse{}
			continue
		}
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
	if c.entries[key] != e || e.stale || model.ExpiresAt != 0 && model.ExpiresAt <= time.Now().Unix() {
		model, err = pluginwire.ViewResponse{}, &pluginwire.ResourceError{Code: "conflict", Message: "view data changed; request the view again"}
	}
	if err == nil {
		e.expires = time.Now().Add(30 * time.Second)
		if model.ExpiresAt != 0 && model.ExpiresAt <= e.expires.Unix() {
			e.expires = time.Unix(model.ExpiresAt, 0)
		}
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
