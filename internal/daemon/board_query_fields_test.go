package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func boardFieldFixture(t *testing.T) (*Daemon, func(string, string, map[string]any)) {
	t.Helper()
	d := boardQueryFixture(0, 0)
	catalog := pluginwire.TicketFieldCatalog{}
	for _, f := range []pluginwire.Field{
		{Name: "rank", Type: "int"}, {Name: "ready", Type: "bool"},
		{Name: "size", Type: "string", Enum: []string{"small", "large"}},
	} {
		catalog["test/"+f.Name] = pluginwire.TicketFieldSchema{Identity: "test", Version: 1,
			Field: f, Filterable: true, Sortable: true}
	}
	d.cfg.Store(&config.Config{TicketFields: catalog})
	return d, func(id, path string, fields map[string]any) {
		t.Helper()
		tk, err := ticket.ParseBytes([]byte("---\nstatus: human_review\n---\n# " + id))
		require.NoError(t, err)
		tk.ID, tk.Path = id, path
		require.NoError(t, tk.PatchPluginFields("test", "test", 1, fields, nil))
		d.installTicketLocked(id, &ticketState{ticket: tk})
	}
}

func TestBoardFieldQueryParity(t *testing.T) {
	d, add := boardFieldFixture(t)
	add("a", "/api", map[string]any{"rank": 10, "ready": true, "size": "large"})
	add("b", "/api", map[string]any{"rank": 2, "ready": false, "size": "small"})
	add("c", "/api", map[string]any{"rank": 2, "ready": false, "size": "small"})
	add("d", "/api", nil)
	add("e", "/api", map[string]any{"rank": "invalid", "size": "invalid"})
	d.secondary["team"].board["b"] = web.TicketInfo{ID: "b", Source: "team", Status: "human_review"}
	q := web.BoardQueryRequest{
		Column:  "human_review",
		Windows: []web.BoardWindow{{Column: "human_review", Limit: 2}},
		Fields:  []string{"test/ready"},
	}
	for _, view := range []string{"desktop", "phone-column"} {
		q.View = view
		if view == "phone-column" {
			q.GroupBy = "project"
		}
		for _, key := range []string{"test/rank", "test/size", "test/ready"} {
			for _, desc := range []bool{false, true} {
				q.FieldSort = &pluginwire.TicketFieldSort{Key: key, Desc: desc}
				want := []string{"b", "c", "a", "d", "e"}
				if desc {
					want = []string{"a", "b", "c", "d", "e"}
				}
				reviews := d.QueryBoardReviewIDs(t.Context(), q)
				require.Equal(t, want, reviews.IDs)
				var ids []string
				for {
					require.NoError(t, q.Validate())
					res := d.QueryBoard(t.Context(), q)
					require.Equal(t, reviews.SchemaRevision, res.SchemaRevision)
					require.Equal(t, len(want), res.Total)
					require.Len(t, res.Windows, 1)
					for _, card := range res.Windows[0].Tickets {
						ids = append(ids, card.ID)
						require.NotContains(t, card.Fields, "test/rank")
						require.NotContains(t, card.Fields, "test/size")
						if card.ID == "b" {
							require.Equal(t, false, card.Fields["test/ready"])
						}
					}
					q.SchemaRevision, q.Windows[0].Continue = res.SchemaRevision, res.Windows[0].Continue
					if q.Windows[0].Continue == "" {
						break
					}
				}
				require.Equal(t, want, ids)
			}
		}
	}
	q.FieldFilters = []pluginwire.TicketFieldFilter{{Key: "test/rank", In: []any{2, 10}}, {Key: "test/ready", Equals: false}}
	require.False(t, unfilteredBoardReviews(&q))
	res := d.QueryBoard(t.Context(), q)
	require.Equal(t, 2, res.Columns[q.Column].Total)
	require.Equal(t, 2, res.Facets["project"]["api"])
	require.Equal(t, 2, res.Groups[0].Count)
	require.Equal(t, []string{"b", "c"}, d.QueryBoardReviewIDs(t.Context(), q).IDs)
	q.FieldFilters = []pluginwire.TicketFieldFilter{{Key: "test/rank", Present: new(false)}}
	require.Equal(t, 2, d.QueryBoard(t.Context(), q).Total) // no duplicate secondary ID
	q.FieldFilters[0] = pluginwire.TicketFieldFilter{Key: "test/rank", Equals: "2"}
	require.NotEmpty(t, d.QueryBoard(t.Context(), q).FieldError)
	require.NotEmpty(t, d.QueryBoardReviewIDs(t.Context(), q).FieldError)
}

func TestBoardFieldSnapshotRevisions(t *testing.T) {
	d, add := boardFieldFixture(t)
	add("a", "", map[string]any{"rank": 0})
	original := d.tickets["a"].ticket
	q := web.BoardQueryRequest{View: "desktop", PluginSnapshot: true, Windows: []web.BoardWindow{{Column: ":results", Limit: 5}}}
	plain := d.QueryBoard(t.Context(), q).Windows[0].Tickets[0]
	require.Equal(t, pluginTicketRevision(original), plain.SnapshotRevision)
	require.Empty(t, plain.FieldRevision)
	require.Nil(t, plain.Fields)
	encoded, err := json.Marshal(plain)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), plain.SnapshotRevision)
	q.Fields = []string{"test/rank"}
	q.FieldFilters = []pluginwire.TicketFieldFilter{{Key: "test/rank", Equals: 0}}
	before := d.config()
	res := d.queryBoard(t.Context(), q, func(time.Time) {
		add("a", "", map[string]any{"rank": 1})
		d.cfg.Store(&config.Config{})
	})
	require.Len(t, res.Windows, 1)
	card := res.Windows[0].Tickets[0]
	require.Equal(t, plain.SnapshotRevision, card.SnapshotRevision)
	require.Equal(t, before.TicketFields.Revision(), card.SchemaRevision)
	require.Equal(t, original.PluginFieldRevision(), card.FieldRevision)
	require.Equal(t, 0, card.Fields["test/rank"])
	require.NotEmpty(t, d.QueryBoard(t.Context(), q).FieldError)
	d.cfg.Store(before)
	require.Zero(t, d.QueryBoard(t.Context(), q).Total)
}

func TestBoardFieldReviewPaging(t *testing.T) {
	d, add := boardFieldFixture(t)
	path := "/" + strings.Repeat("a", boardReviewMaxBytes)
	add("a", path, map[string]any{"rank": 10})
	add("b", path, map[string]any{"rank": 2})
	q := web.BoardQueryRequest{
		View:         "phone-column",
		GroupBy:      "project",
		Column:       "human_review",
		FieldSort:    &pluginwire.TicketFieldSort{Key: "test/rank"},
		FieldFilters: []pluginwire.TicketFieldFilter{{Key: "test/rank", Present: new(true)}},
	}
	reviews := d.QueryBoardReviewIDs(t.Context(), q)
	require.True(t, reviews.Paged)
	q.Windows = []web.BoardWindow{{Column: q.Column, Limit: 1}}
	res := d.QueryBoard(t.Context(), q)
	require.Equal(t, "b", res.Windows[0].Tickets[0].ID)
	q.Windows[0].Continue = res.Windows[0].Continue
	require.Error(t, q.Validate())
	require.NotEmpty(t, d.QueryBoard(t.Context(), q).FieldError)
	q.SchemaRevision = reviews.SchemaRevision
	require.NoError(t, q.Validate())
	require.Equal(t, "a", d.QueryBoard(t.Context(), q).Windows[0].Tickets[0].ID)
	add("a", path, map[string]any{"rank": 0})
	require.True(t, d.QueryBoard(t.Context(), q).Stale)
	add("a", path, nil)
	require.True(t, d.QueryBoard(t.Context(), q).Stale)
	add("a", path, map[string]any{"rank": 10})
	next := d.config().TicketFields.Clone()
	f := next["test/size"]
	f.Enum = []string{"large", "small"}
	next["test/size"] = f
	d.cfg.Store(&config.Config{TicketFields: next})
	require.True(t, d.QueryBoard(t.Context(), q).Stale)
	q.Windows = nil
	require.True(t, d.QueryBoardReviewIDs(t.Context(), q).Stale)
}
