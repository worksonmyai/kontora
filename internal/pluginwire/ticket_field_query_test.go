package pluginwire

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTicketFieldJSONNumbers(t *testing.T) {
	catalog := TicketFieldCatalog{"sample/rank": {TicketField: TicketField{Field: Field{Name: "rank", Type: "int"}, Filterable: true}}}
	for _, token := range []string{"1", "1.0000000000000001", "1.0", "1e-400"} {
		t.Run(token, func(t *testing.T) {
			patch := json.RawMessage(`{"id":"abc-1234","source":"primary","revision":"r","request_id":"req","field_revision":"f","schema_revision":"s","set":{"sample/rank":` + token + `}}`)
			_, err := DecodeResourceWrite("tickets.patch_fields", patch)
			if token == "1" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "safe integer")
			}
			for _, operand := range []string{`"equals":` + token, `"in":[` + token + `]`} {
				var q QueryTicketsRequest
				require.NoError(t, jsonv2.Unmarshal([]byte(`{"field_filters":[{"key":"sample/rank",`+operand+`}]}`), &q))
				compiled, err := q.Compile(catalog)
				if token == "1" {
					require.NoError(t, err)
					require.True(t, compiled.Matches(map[string]any{"sample/rank": 1}))
				} else {
					require.ErrorContains(t, err, "safe integer")
				}
			}
		})
	}
}

func TestTicketFieldQuery(t *testing.T) {
	const key = "sample/rank"
	for _, tc := range []struct {
		field         Field
		first, second any
	}{
		{Field{Name: "rank", Type: "string", Enum: []string{"z", "a"}}, "z", "a"},
		{Field{Name: "rank", Type: "int"}, 2, 10},
		{Field{Name: "rank", Type: "bool"}, false, true},
		{Field{Name: "rank", Type: "string"}, "", "b"},
	} {
		t.Run(tc.field.Type, func(t *testing.T) {
			c := TicketFieldCatalog{key: {TicketField: TicketField{Field: tc.field, Filterable: true, Sortable: true}}}
			a, b := map[string]any{key: tc.first}, map[string]any{key: tc.second}
			q := TicketFieldQuery{Fields: []string{key}, FieldSort: &TicketFieldSort{Key: key}, SchemaRevision: c.Revision()}
			for _, desc := range []bool{false, true} {
				q.FieldSort.Desc = desc
				compiled, err := q.Compile(c)
				require.NoError(t, err)
				require.Equal(t, desc, compiled.Compare(a, b) > 0)
				require.Negative(t, compiled.Compare(a, nil))
				require.Positive(t, compiled.Compare(nil, b))
				require.Zero(t, compiled.Compare(nil, nil))
			}
			for _, filter := range []TicketFieldFilter{{Key: key, Equals: tc.first}, {Key: key, In: []any{tc.first}}, {Key: key, Present: new(true)}} {
				q.FieldFilters = []TicketFieldFilter{filter}
				compiled, err := q.Compile(c)
				require.NoError(t, err)
				require.True(t, compiled.Matches(a))
				require.False(t, compiled.Matches(nil))
				require.Equal(t, filter.Present != nil, compiled.Matches(b))
				require.Equal(t, a, compiled.Select(map[string]any{key: tc.first, "other/field": true}))
			}
			for _, filter := range []TicketFieldFilter{{Key: key, Equals: []int{1}}, {Key: key, In: []any{}}, {Key: key, Present: new(false), Equals: tc.first}, {Key: "unknown"}} {
				q.FieldFilters = []TicketFieldFilter{filter}
				_, err := q.Compile(c)
				require.Error(t, err)
			}
			q.FieldFilters = nil
			q.SchemaRevision = "old"
			_, err := q.Compile(c)
			require.ErrorContains(t, err, "schema changed")
		})
	}
}
