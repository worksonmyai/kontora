package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestFieldListOrderAndVisibility(t *testing.T) {
	rows := []ListItem{
		{ID: "hidden", Status: "done"},
		{ID: "other", Status: "todo", Project: "other"},
		{ID: "z", Status: "todo", Project: "here", Fields: map[string]any{"p/num": 10}},
		{ID: "a", Status: "todo", Project: "here", Fields: map[string]any{"p/num": 2}},
	}
	opts := ListOpts{Project: "here", Limit: 1, FieldQuery: pluginwire.TicketFieldQuery{Fields: []string{"p/num"}}}
	assert.Equal(t, []ListItem{rows[3]}, FilterList(rows, opts).Items, "projection alone keeps ordinary order")
	opts.FieldQuery.FieldSort = &pluginwire.TicketFieldSort{Key: "p/num", Desc: true}
	assert.Equal(t, []ListItem{rows[2]}, FilterList(rows, opts).Items, "filters precede limit in daemon field order")
	opts.Status, opts.Project = "done", ""
	assert.Equal(t, []ListItem{rows[0]}, FilterList(rows, opts).Items, "named status overrides default visibility")
	assert.ErrorContains(t, List(nil, &bytes.Buffer{}, opts), "require the selected daemon")
}

func TestFieldListNonScalarTies(t *testing.T) {
	opts := ListOpts{FieldQuery: pluginwire.TicketFieldQuery{FieldSort: &pluginwire.TicketFieldSort{Key: "p/key"}}}
	rows := []ListItem{
		{ID: "z", Fields: map[string]any{"p/key": map[string]any{"x": true}}},
		{ID: "y", Fields: map[string]any{"p/key": map[string]any{"x": true}}},
		{ID: "b", Fields: map[string]any{"p/key": []any{1}}},
		{ID: "a", Fields: map[string]any{"p/key": []any{1}}},
	}
	assert.Equal(t, []ListItem{rows[1], rows[0], rows[3], rows[2]}, FilterList(rows, opts).Items)
}

func TestTicketFieldDisplay(t *testing.T) {
	fields := []string{"p/num", "p/text", "p/flag", "p/absent", "p/raw", "p/large"}
	items := []ListItem{{ID: "t-1", Status: "todo", Fields: map[string]any{
		"p/num": float64(0), "p/flag": false, "p/text": "", "p/raw": "line\n\x1b[31m", "p/large": float64(123456789),
	}}}
	var out bytes.Buffer
	require.NoError(t, RenderList(Listing{Items: items}, &out, ListOpts{FieldQuery: pluginwire.TicketFieldQuery{Fields: fields}}))
	for _, want := range []string{"p/num", "0", "false", `""`, `"line\n\x1b[31m"`, "123456789"} {
		assert.Contains(t, out.String(), want)
	}
	assert.Equal(t, "—", displayTicketField(nil))
}
