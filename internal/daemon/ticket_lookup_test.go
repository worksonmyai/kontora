package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func newTicketLookupDaemon(t *testing.T) *Daemon {
	t.Helper()
	d := &Daemon{
		tickets: make(map[string]*ticketState), instanceName: "Local machine",
		secondary: map[string]*secondaryCatalog{
			"team": {source: web.TicketSourceInfo{Name: "Team machine", Available: true}, board: map[string]web.TicketInfo{
				"same": {ID: "same", Title: "Remote match", Status: "done", Body: "not a lookup field", Revision: "local-document"},
			}},
			"offline": {source: web.TicketSourceInfo{Name: "Offline"}, board: map[string]web.TicketInfo{
				"same": {ID: "same", Title: "Stale match", Status: "done"},
			}},
		},
	}
	d.cfg.Store(&config.Config{Projects: map[string]config.Project{"API": {Path: "/repos/api"}},
		DefaultAgent: "builder", Agents: map[string]config.Agent{"builder": {Binary: "true"}}})
	add := func(id, title, fields string) {
		doc := "---\nid: " + id + "\n" + fields + "\n---\n# " + title + "\n\nFull body is not a lookup field."
		parsed, err := ticket.ParseBytes([]byte(doc))
		require.NoError(t, err)
		d.installTicketLocked(id, &ticketState{ticket: parsed, modTime: time.UnixMilli(12345)})
	}
	add("same", "Primary match", "status: open\npath: /repos/api\nkontora: true\nagent: builder")
	add("old", "Archived match", "status: archived\npath: /repos/api\nkontora: true\nparent: epic-a")
	add("epic-a", "Alpha", "status: paused\nkind: epic\npath: /repos/api\nchildren: [review, retained, paused]")
	add("epic-b", "Beta", "status: open\nkind: epic")
	add("review", "Review match", "status: human_review\nparent: epic-a\npath: /repos/api\nkontora: true")
	add("paused", "Paused child", "status: paused\nparent: epic-a")
	add("running", "Running child", "status: in_progress\nparent: epic-a\npath: /repos/api\nkontora: true\nagent: builder")
	add("foreign", "Other candidate", "status: other\nparent: epic-b")
	return d
}

func TestTicketLookupSearchAndRefs(t *testing.T) {
	d := newTicketLookupDaemon(t)
	ctx := t.Context()
	q := web.TicketLookupRequest{Mode: "search", Scope: "all", Query: "match", Limit: 2}
	got, err := d.LookupTickets(ctx, q)
	require.NoError(t, err)
	require.Equal(t, 3, *got.Total)
	require.Len(t, got.Tickets, 2)
	for _, row := range got.Tickets {
		assert.NotEmpty(t, row.Source)
	}
	q.Query = "same"
	got, err = d.LookupTickets(ctx, q)
	require.NoError(t, err)
	require.Equal(t, 2, *got.Total)
	assert.Equal(t, "primary", got.Tickets[0].Source)
	assert.Equal(t, "team", got.Tickets[1].Source)

	q.Query, q.Scope, q.EpicID = "", "epic_candidates", "epic-a"
	q.Filters = web.TicketLookupFilters{Project: []web.TicketLookupTerm{{Value: "API", Exact: true}},
		Active: []web.TicketLookupTimeRange{{Start: new(int64(12345)), End: new(int64(12345))}}}
	got, err = d.LookupTickets(ctx, q)
	require.NoError(t, err)
	require.Len(t, got.Tickets, 1)
	assert.Equal(t, "same", got.Tickets[0].ID)
	q.Filters.Project[0].Value = "api"
	got, err = d.LookupTickets(ctx, q)
	require.NoError(t, err)
	assert.Zero(t, *got.Total)
	q.EpicID = "same"
	_, err = d.LookupTickets(ctx, q)
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	got, err = d.LookupTickets(ctx, web.TicketLookupRequest{Mode: "refs", Refs: []web.TicketLookupRef{
		{Source: "team", ID: "same"}, {Source: "offline", ID: "same"}, {Source: "primary", ID: "same"},
		{Source: "primary", ID: "old"}, {Source: "team", ID: "old"}, {Source: "team", ID: "same"},
	}})
	require.NoError(t, err)
	require.Len(t, got.Tickets, 3)
	assert.Equal(t, "Remote match", got.Tickets[0].Title)
	assert.Equal(t, "Primary match", got.Tickets[1].Title)
	assert.Equal(t, "archived", got.Tickets[2].Status)
}

func TestTicketLookupServerSearchAndRefs(t *testing.T) {
	d := newTicketLookupDaemon(t)
	source := web.TicketSourceInfo{ID: "server-build", Kind: "server", Name: "Studio", Available: true}
	d.publishRemote(source, map[string]web.TicketInfo{
		"same": {ID: "same", Source: source.ID, Title: "Studio match", Status: "building", Kontora: true,
			ExecutionActive: true, WaitingForInput: true, Agent: "builder", Project: "API", CanControl: true},
		"draft": {ID: "draft", Source: source.ID, Status: "open"},
	})
	lookup := func(q web.TicketLookupRequest) web.TicketLookupResponse {
		t.Helper()
		result, err := d.LookupTickets(t.Context(), q)
		require.NoError(t, err)
		return result
	}
	q := web.TicketLookupRequest{Mode: "search", Scope: "all", Query: "same", Limit: 1}
	result := lookup(q)
	assert.Equal(t, 3, *result.Total)
	require.Len(t, result.Tickets, 1)
	assert.Equal(t, source.ID, result.Tickets[0].Source, "rank all sources before applying the limit")
	q.Scope = "primary"
	assert.Equal(t, 1, *lookup(q).Total)
	q.Scope, q.Query, q.Limit = "all", "", 10
	q.Filters.Machine = []web.TicketLookupTerm{{Value: "studio", Exact: true}}
	q.Filters.Is = []string{"needs-input"}
	waiting := lookup(q)
	require.Len(t, waiting.Tickets, 1)
	assert.Equal(t, "Studio match", waiting.Tickets[0].Title)
	q.Filters.Is = nil
	q.Filters.Machine[0].Value = "unlisted"
	drafts := lookup(q).Tickets
	require.Len(t, drafts, 3)
	for _, row := range drafts {
		assert.Equal(t, "open", row.Status)
	}
	assert.Equal(t, 1, lookup(web.TicketLookupRequest{Mode: "aggregates"}).Aggregates.Agents["builder"])

	refs := web.TicketLookupRequest{Mode: "refs", Refs: []web.TicketLookupRef{
		{Source: source.ID, ID: "same"}, {Source: "team", ID: "same"}, {Source: "primary", ID: "same"},
		{Source: source.ID, ID: "same"}, {Source: source.ID, ID: "review"}, {Source: "primary", ID: "draft"},
	}}
	rows := lookup(refs).Tickets
	require.Len(t, rows, 3)
	assert.Equal(t, "Studio match", rows[0].Title)
	assert.Equal(t, source.ID, rows[0].Source)
	assert.Equal(t, "Remote match", rows[1].Title)
	assert.Equal(t, "Primary match", rows[2].Title)
	source.Available = false
	d.publishRemote(source, nil)
	assert.Equal(t, rows[1:], lookup(refs).Tickets)
	q.Filters = web.TicketLookupFilters{Is: []string{"needs-input"}}
	assert.Zero(t, *lookup(q).Total)
}

func TestTicketLookupExactIDUsesBrowserFolding(t *testing.T) {
	d := newTicketLookupDaemon(t)
	d.installTicketLocked("ς", &ticketState{ticket: &ticket.Ticket{ID: "ς", Body: "# σ", Status: ticket.StatusPaused}})
	d.installTicketLocked("σ", &ticketState{ticket: &ticket.Ticket{ID: "σ", Status: ticket.StatusDone}})
	out, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: "search", Scope: "primary", Query: "Σ", Limit: 2})
	require.NoError(t, err)
	require.Len(t, out.Tickets, 2)
	assert.Equal(t, "σ", out.Tickets[0].ID)
	assert.Equal(t, "ς", out.Tickets[1].ID)
}

func TestTicketLookupAggregatesAndEpics(t *testing.T) {
	d := newTicketLookupDaemon(t)
	for i := range 15 {
		id := fmt.Sprintf("extra-%02d", i)
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Parent: "epic-b", Status: ticket.StatusOpen}})
	}
	read := func(mode, id string) web.TicketLookupResponse {
		out, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: mode, EpicID: id})
		require.NoError(t, err)
		return out
	}
	counts := read("aggregates", "").Aggregates
	assert.Equal(t, map[string]int{"open": 1, "in_progress": 1, "human_review": 1}, counts.Statuses)
	assert.Equal(t, web.TicketProjectCount{Total: 4, Running: 1}, counts.Projects["API"])
	assert.Equal(t, 1, counts.Agents["builder"])

	rail := read("epics", "").Epics
	require.Len(t, rail, 2)
	assert.Equal(t, "epic-a", rail[0].Ticket.ID)
	assert.Equal(t, &web.TicketRef{ID: "running"}, rail[0].Next)
	assert.Equal(t, &web.TicketRef{ID: "review"}, rail[0].Holder)
	assert.Equal(t, []string{"human_review", "paused", "in_progress"}, rail[0].Meter)
	assert.Equal(t, 1, rail[0].ActiveCount)
	assert.Equal(t, map[string]int{"human_review": 1, "paused": 1, "in_progress": 1}, rail[0].Counts)
	assert.Empty(t, rail[0].Ticket.ChildOrder)
	assert.Nil(t, rail[0].Children)
	assert.Len(t, rail[1].Meter, 14)
	assert.Equal(t, 15, rail[1].Counts["open"])
	railJSON, err := json.Marshal(rail)
	require.NoError(t, err)
	for _, excluded := range []string{`"children"`, `"child_order"`, `"id":"paused"`, `"Paused child"`, `"Running child"`, `"Review match"`, `"extra-00"`, `"foreign"`, `"retained"`} {
		assert.NotContains(t, string(railJSON), excluded)
	}

	page := read("epic", "epic-a").Epic
	require.Len(t, page.Children, 3)
	assert.Equal(t, []string{"review", "retained", "paused"}, page.Ticket.ChildOrder)
	assert.Equal(t, rail[0].Meter, page.Meter)
	assert.Equal(t, &web.TicketRef{ID: "running", Title: "Running child", Status: "in_progress", Source: "primary"}, page.Next)
	assert.Equal(t, "review", page.Children[0].ID)
	assert.Equal(t, "Review match", page.Children[0].Title)
	assert.Equal(t, "paused", page.Children[1].ID)
	assert.Equal(t, "Paused child", page.Children[1].Title)
	assert.Equal(t, "running", page.Children[2].ID)
	assert.Equal(t, "primary", page.Children[2].Source)
	assert.Empty(t, page.Children[2].Body)
	assert.Empty(t, page.Children[2].History)
}

func TestTicketLookupEpicChildLifecycleState(t *testing.T) {
	d := newTicketLookupDaemon(t)
	paused := d.tickets["paused"].ticket
	paused.Kontora, paused.Stage, paused.Attempt = true, "review", 2
	paused.InvocationID, paused.ClaimedBy = "invocation-2", "owner"
	paused.GraphState = &ticket.GraphState{
		Version: 1, ExecutionID: "execution-1", Revision: 5, VisitID: "execution-1.3", Visit: 3,
		Transitions:        []ticket.GraphTransition{{From: "start", Port: "ok", To: "review"}},
		Wait:               &ticket.WorkflowWait{ID: "wait-1"},
		WaitHistory:        []ticket.WorkflowWait{{ID: "old-wait"}},
		PreviousExecutions: []ticket.GraphEvidence{{ExecutionID: "old-execution"}},
	}
	d.installTicketLocked("paused", d.tickets["paused"])
	d.tickets["same"].ticket.Parent = "epic-a"
	d.installTicketLocked("same", d.tickets["same"])

	out, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: "epic", EpicID: "epic-a"})
	require.NoError(t, err)
	byID := make(map[string]web.TicketEpicChild)
	for _, row := range out.Epic.Children {
		byID[row.ID] = row
	}
	assert.True(t, byID["same"].CanAnnotate)
	exact, err := d.GetTicket("paused")
	require.NoError(t, err)
	row := byID["paused"]
	assert.Equal(t, exact.Stage, row.Stage)
	assert.Equal(t, exact.Attempt, row.Attempt)
	assert.Equal(t, exact.InvocationID, row.InvocationID)
	assert.Equal(t, exact.ClaimedBy, row.ClaimedBy)
	assert.Equal(t, exact.CanAnnotate, row.CanAnnotate)
	require.NotNil(t, exact.GraphExecution)
	require.NotEmpty(t, exact.GraphExecution.Transitions)
	require.NotEmpty(t, exact.GraphExecution.WaitHistory)
	require.NotEmpty(t, exact.GraphExecution.PreviousExecutions)
	exact.GraphExecution.Transitions, exact.GraphExecution.WaitHistory, exact.GraphExecution.PreviousExecutions = nil, nil, nil
	assert.Equal(t, exact.GraphExecution, row.GraphExecution)
}
