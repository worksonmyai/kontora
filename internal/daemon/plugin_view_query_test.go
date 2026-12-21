package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func newQueryViewDaemon(t *testing.T) (*Daemon, pluginwire.ViewRequest) {
	t.Helper()
	return queryViewDaemonWithEdit(t, nil)
}

func queryViewDaemonWithEdit(t *testing.T, edit func(*Daemon)) (*Daemon, pluginwire.ViewRequest) {
	t.Helper()
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "pages.lua")
	require.NoError(t, os.WriteFile(path, []byte(`local k=require('kontora')
local query={filters={'text','project','status'},sort={'title','created_at'},page_size=2}
local function render(i)
  assert(i.page.query and #i.page.snapshot==64 and i.page.total>=#i.tickets and #i.tickets<=2)
  assert(not pcall(k.tickets.get,'a') and not pcall(k.tickets.query,{}))
  local rows,actions=k.json.array({}),k.json.array({})
  for n,t in ipairs(i.tickets) do
    assert(t.source=='primary' and t.revision==nil and t.history==nil and t.body==nil and t.path==nil)
    rows[n]={t.id}
    actions[n]={type='button',command='pick',row=n,ticket=t.id}
  end
  return {components={{type='table',columns={'ID'},rows=rows,actions=actions},{type='button',command='scan'}}}
end
return k.plugin{name='pages',api_version=2,permissions={'tickets.read'},required_features={'view_queries','view_controls'},
 commands={{id='pick',label='Pick',scope='ticket',confirmation='Pick?',run=function(i) assert(i.ticket_id=='c') return {} end},
           {id='scan',label='Scan',scope='board',run=function() return {} end}},
 views={{id='list',kind='page',label='List',query=query,features={'view_controls'},commands={'pick','scan'},render=render},
        {id='other',kind='page',label='Other',query=query,features={'view_controls'},commands={'pick','scan'},render=render},
        {id='limited',kind='page',label='Limited',query={page_size=1},render=function()
          return {components={{type='button',command='pick',ticket='b'}}}
        end,commands={'pick'}}}}
`), 0o600))
	extra := fmt.Sprintf("projects:\n  demo:\n    path: %q\nplugins_dir: %q\nplugins: {ci: {package: %q, grants: [tickets.read]}}\n", h.repoDir, dir, path)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: extra}))
	if edit != nil {
		p := d.startupPlugins["ci"]
		p.Runtime = invalidatingViewProvider{p.Runtime, func() { edit(d) }}
		d.startupPlugins["ci"] = p
	}
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	for _, row := range []struct{ id, title, status string }{
		{"c", "Build B", "open"}, {"b", "Build A", "open"}, {"a", "Build A", "open"},
		{"d", "Build C", "todo"}, {"e", "Build D", "open"}, {"f", "Other", "open"}, {"hidden", "Build A", "archived"},
	} {
		md := strings.Replace(h.taskMD(row.id, row.status, "one-stage"), "Test ticket "+row.id, row.title, 1)
		if row.id == "e" {
			md = strings.Replace(md, h.repoDir, dir, 1)
		}
		if row.id == "c" {
			md = strings.Replace(md, "2026-", "2025-", 1)
		}
		path := h.writeTicket(row.id+".md", md)
		d.installTicketLocked(row.id, newTicketState(h.readTask(row.id+".md"), path))
	}
	catalog, err := d.PluginCatalog(t.Context(), "")
	require.NoError(t, err)
	require.Empty(t, catalog.Views)
	return d, pluginwire.ViewRequest{Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: "ci/list",
		Features: []string{"view_queries", "rich_views", "jobs"}, Query: &pluginwire.PageQuery{Text: " Build ", Project: "demo", Status: "open"}}
}

func TestPluginPeerHiddenReportCommands(t *testing.T) {
	var catalog pluginwire.PluginCatalog
	appendPluginCatalog(&catalog, registry.InteractivePlugin{Name: "ci", Descriptor: pluginwire.Descriptor{
		Commands: []pluginwire.CommandDescriptor{{ID: "check", Scope: "ticket"}, {ID: "launch", Job: "scan"}},
		Views:    []pluginwire.ViewDescriptor{{ID: "report", Kind: "workflow_evidence", Features: []string{"review_report", "view_controls"}, Commands: []string{"check", "launch"}}},
	}}, nil)
	require.Empty(t, catalog.Views)
	require.Len(t, catalog.Commands, 1)
	require.Empty(t, pluginwire.NewPeerCatalog(catalog, true, nil).Commands)
}

func TestPluginViewQueryPublication(t *testing.T) {
	for _, tc := range []struct {
		id        string
		broadcast bool
	}{{"a", false}, {"f", true}} {
		t.Run(tc.id, func(t *testing.T) {
			d, req := queryViewDaemonWithEdit(t, func(d *Daemon) {
				d.mu.Lock()
				d.removeTicketLocked(tc.id)
				d.mu.Unlock()
				if tc.broadcast {
					d.pluginViews.invalidateTicket(tc.id)
				}
			})
			_, err := d.PluginView(t.Context(), req)
			if tc.id == "a" {
				require.ErrorContains(t, err, "stale page")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestPluginViewQueryPages(t *testing.T) {
	d, req := newQueryViewDaemon(t)
	ctx := t.Context()
	first, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, first.Page)
	require.Equal(t, pluginwire.PageQuery{Text: "build", Project: "demo", Status: "open", Sort: "title"}, first.Page.Query)
	require.Equal(t, 3, first.Page.Total)
	require.NotEmpty(t, first.Page.Next)
	require.Equal(t, [][]string{{"a"}, {"b"}}, first.Components[0].Rows)
	require.Len(t, first.TargetRevisions, 2)
	require.NotContains(t, first.TargetRevisions, "c")
	calls := d.ListPlugins()[0].Calls
	req.Query.Text = "BUILD"
	cached, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.Equal(t, first, cached)
	require.Equal(t, calls, d.ListPlugins()[0].Calls)
	req.Query.Cursor = first.Page.Next
	last, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.Equal(t, first.Page.Snapshot, last.Page.Snapshot)
	require.Equal(t, first.Page.Next, last.Page.Query.Cursor)
	require.Empty(t, last.Page.Next)
	require.Equal(t, [][]string{{"c"}}, last.Components[0].Rows)
	require.Len(t, last.TargetRevisions, 1)
	require.NotEmpty(t, last.TargetRevisions["c"])
	for _, mutate := range []func(*pluginwire.ViewRequest){
		func(r *pluginwire.ViewRequest) { r.Query.Cursor += "x" },
		func(r *pluginwire.ViewRequest) { r.Query.Cursor = "1." + strings.Split(r.Query.Cursor, ".")[1] },
		func(r *pluginwire.ViewRequest) { r.Query.Text = "buil" },
		func(r *pluginwire.ViewRequest) { r.Query.Sort = "created_at" },
		func(r *pluginwire.ViewRequest) { r.View = "ci/other" },
	} {
		bad, q := req, *req.Query
		bad.Query = &q
		mutate(&bad)
		_, err := d.PluginView(ctx, bad)
		require.ErrorContains(t, err, "conflict")
	}
	req.Query.Cursor, req.Query.Sort = "", "created_at"
	byTime, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.Equal(t, [][]string{{"c"}, {"a"}}, byTime.Components[0].Rows)
	req.Query.Text = "not found"
	empty, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.Empty(t, empty.Components[0].Rows)
	require.Zero(t, empty.Page.Total)
	require.Empty(t, empty.Page.Next)
	req.Query = nil
	all, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 6, all.Page.Total)
}

func TestPluginViewQueryPolicy(t *testing.T) {
	d, req := newQueryViewDaemon(t)
	plugin := d.pluginRuntime.Load().Interactive()[0]
	plugin.Grants = nil
	var denied pluginwire.PluginCatalog
	appendPluginCatalog(&denied, plugin, req.Features)
	require.Empty(t, denied.Views)
	peer := newPeerViewClient(t, d, "owner")
	peer("commands", req, http.StatusForbidden)
	req.Features = nil
	_, err := d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "unknown plugin view")
	req.Features = []string{"view_queries"}
	req.View = "ci/limited"
	for _, q := range []pluginwire.PageQuery{{Text: "x"}, {Status: "open"}, {Project: "demo"}, {Sort: "title"}} {
		req.Query = &q
		_, err := d.PluginView(t.Context(), req)
		require.ErrorContains(t, err, "invalid")
	}
	require.Zero(t, d.ListPlugins()[0].Calls)
	// Row b is visible on the board, but it is not on this ID-ordered page.
	req.Query = nil
	_, err = d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "invalid view")

	d.mu.Lock()
	a := d.tickets["a"]
	a.ticket.Body = "# " + strings.Repeat("x", 2<<20)
	d.installTicketLocked("a", a)
	d.mu.Unlock()
	_, err = d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "view input limit")
	require.EqualValues(t, 1, d.ListPlugins()[0].Calls)
}

func TestPluginViewQueryInspection(t *testing.T) {
	d, req := newQueryViewDaemon(t)
	ctx := t.Context()
	first, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	req.Query.Cursor = first.Page.Next
	last, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	control := last.Components[0].Actions[0]
	inspect := &pluginwire.ControlInspection{View: req.View, Control: control, Page: last.Page}
	cmd := pluginwire.CommandRequest{Board: req.Board, Revision: req.Revision, Source: req.Source, Features: req.Features,
		Command: control.Command, Ticket: control.Ticket, TargetRevision: last.TargetRevisions[control.Ticket],
		RequestID: "pick", Confirmed: true, Inspection: inspect}
	for _, page := range []*pluginwire.ViewPage{nil, first.Page, {Query: last.Page.Query, Snapshot: last.Page.Snapshot, Total: 99}} {
		inspect.Page = page
		_, err := d.RunPlugin(ctx, cmd)
		require.ErrorContains(t, err, "conflict")
	}
	inspect.Page = last.Page
	out, err := d.RunPlugin(ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)

	// An edit to a different open ticket moves c to page one. Its target
	// revision is still valid, but neither an old row nor a board button may run.
	d.mu.Lock()
	b := d.tickets["b"]
	b.ticket.Body = "# Build Z"
	d.installTicketLocked("b", b)
	d.mu.Unlock()
	_, err = d.PluginView(ctx, req)
	require.ErrorContains(t, err, "conflict")
	cmd.RequestID = "moved"
	_, err = d.RunPlugin(ctx, cmd)
	require.ErrorContains(t, err, "conflict")
	_, err = d.PluginRequest(ctx, cmd.RequestID)
	require.ErrorContains(t, err, "not_found")
	inspect.Page, inspect.Control = first.Page, first.Components[1]
	cmd.RequestID, cmd.Command, cmd.Ticket, cmd.TargetRevision = "scan", inspect.Control.Command, "", ""
	_, err = d.RunPlugin(ctx, cmd)
	require.ErrorContains(t, err, "conflict")
	req.Query.Cursor = ""
	fresh, err := d.PluginView(ctx, req)
	require.NoError(t, err)
	require.NotEqual(t, first.Page.Snapshot, fresh.Page.Snapshot)
	require.Equal(t, [][]string{{"a"}, {"c"}}, fresh.Components[0].Rows)

	// The disk revision can advance before the board watcher republishes c.
	// The complete page still matches, but the revision alone must veto dispatch.
	path := d.tickets["c"].filePath
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(data, "\nNew note.\n"...), 0o600))
	inspect.Page, inspect.Control = fresh.Page, fresh.Components[0].Actions[1]
	cmd.RequestID, cmd.Command, cmd.Ticket, cmd.TargetRevision = "edited", inspect.Control.Command, "c", fresh.TargetRevisions["c"]
	_, err = d.RunPlugin(ctx, cmd)
	require.ErrorContains(t, err, "conflict")
	_, err = d.PluginRequest(ctx, cmd.RequestID)
	require.ErrorContains(t, err, "not_found")
}

func TestPluginViewQuerySameStatusBeforeRevision(t *testing.T) {
	d, req := newQueryViewDaemon(t)
	page, err := d.selectViewPage(t.Context(), req, &pluginwire.ViewQuery{Filters: []string{"text", "project", "status"}, Sort: []string{"title"}, PageSize: 2})
	require.NoError(t, err)
	d.mu.Lock()
	a := d.tickets["a"]
	a.ticket.Body = "# Build Z"
	d.installTicketLocked("a", a)
	d.mu.Unlock()
	revisions := map[string]string{}
	_, err = d.pageTickets(t.Context(), page.entries, revisions)
	require.ErrorContains(t, err, "conflict")
	require.Empty(t, revisions)
}
