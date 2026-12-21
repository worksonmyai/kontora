package pluginwire

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTicketFieldDescriptor(t *testing.T) {
	field := TicketField{Name: "rank", Type: "string", Enum: []string{"last", "first"}, Label: "Rank", Filterable: true, Sortable: true}
	d := Descriptor{APIVersion: 2, RequiredFeatures: []string{"ticket_fields"}, TicketFields: []TicketField{field}}
	require.NoError(t, d.ValidateRequirements())
	require.NoError(t, d.ValidateFieldSchemas())
	data, err := json.Marshal(d)
	require.NoError(t, err)
	require.Contains(t, string(data), `"ticket_fields":[{"name":"rank"`)
	var loaded Descriptor
	require.NoError(t, json.Unmarshal(data, &loaded))
	require.Equal(t, d.TicketFields, loaded.TicketFields)

	for _, tc := range []struct {
		name string
		edit func(*TicketField)
	}{
		{"qualified", func(f *TicketField) { f.Name = "other/rank" }},
		{"long", func(f *TicketField) { f.Name = strings.Repeat("a", MaxLocalIDLength+1) }},
		{"markup", func(f *TicketField) { f.Label = "<b>Rank</b>" }},
		{"required", func(f *TicketField) { f.Required = true }},
		{"default", func(f *TicketField) { f.Default = "last" }},
		{"sensitive", func(f *TicketField) { f.Sensitive = true }},
		{"credential", func(f *TicketField) { f.Type, f.Enum = "credential", nil }},
		{"unsupported", func(f *TicketField) { f.Type, f.Enum = "duration", nil }},
		{"duplicate enum", func(f *TicketField) { f.Enum = []string{"a", "a"} }},
		{"bad pattern", func(f *TicketField) { f.Pattern = "[" }},
		{"excluded choice", func(f *TicketField) { f.Pattern = "^last$" }},
		{"bad constraint", func(f *TicketField) { f.Min = new(0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := d
			candidate.TicketFields = []TicketField{field}
			tc.edit(&candidate.TicketFields[0])
			require.Error(t, candidate.ValidateFieldSchemas())
		})
	}
	d.TicketFields = append(d.TicketFields, field)
	require.ErrorContains(t, d.ValidateFieldSchemas(), "duplicate")
	d.TicketFields = make([]TicketField, MaxTicketFields+1)
	require.ErrorContains(t, d.ValidateFieldSchemas(), "exceed")
	d.TicketFields = []TicketField{field}
	d.RequiredFeatures = nil
	require.ErrorContains(t, d.ValidateRequirements(), "required_features")
	require.ErrorContains(t, d.ValidateFieldSchemas(), "required_features")
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateFieldSchemas(), "API 2")
}

func TestTicketFieldScalars(t *testing.T) {
	for _, tc := range []struct {
		field     Field
		low, high any
		invalid   []any
	}{
		{Field{Type: "int", Min: new(0), Max: new(10)}, 0, 10, []any{nil, -1, 11, "0", 1.5, json.Number("1.0"), true}},
		{Field{Type: "bool"}, false, true, []any{nil, "false", 0}},
		{Field{Type: "string", MaxLength: new(1), Pattern: `^[^x]*$`}, "", "é", []any{nil, "xx", "x", "ab", false}},
		{Field{Type: "string", Enum: []string{"z", "a"}}, "z", "a", []any{nil, "Z", "other", 1}},
	} {
		for _, input := range []any{tc.low, tc.high} {
			value, err := ValidateTicketFieldValue(tc.field, input)
			require.NoError(t, err)
			require.Equal(t, input, value)
		}
		for _, input := range tc.invalid {
			value, err := ValidateTicketFieldValue(tc.field, input)
			require.Error(t, err, "%#v", input)
			require.Nil(t, value)
		}
		require.Negative(t, CompareTicketFieldValues(tc.field, tc.low, tc.high))
		require.Positive(t, CompareTicketFieldValues(tc.field, tc.high, tc.low))
		require.Zero(t, CompareTicketFieldValues(tc.field, tc.low, tc.low))
	}
	for _, input := range []any{json.Number("2"), int64(2), float64(2)} {
		v, err := ValidateTicketFieldValue(Field{Type: "int"}, input)
		require.NoError(t, err)
		require.Equal(t, 2, v)
	}
	_, err := ValidateTicketFieldValue(Field{Type: "int"}, maxFieldInteger+1)
	require.Error(t, err)
}

func TestTicketFieldCatalogRevision(t *testing.T) {
	c := TicketFieldCatalog{
		"one/rank":  {Identity: "pkg", Version: TicketFieldVersion, TicketField: TicketField{Field: Field{Name: "rank", Type: "string", Enum: []string{"z", "a"}, MaxLength: new(2)}}},
		"two/count": {Identity: "other", Version: TicketFieldVersion, TicketField: TicketField{Field: Field{Name: "count", Type: "int", Min: new(0)}}},
	}
	rev := c.Revision()
	clone := c.Clone()
	require.Equal(t, rev, clone.Revision())
	slices.Reverse(clone["one/rank"].Enum)
	require.NotEqual(t, rev, clone.Revision())
	*clone["one/rank"].MaxLength = 3
	*clone["two/count"].Min = 1
	delete(clone, "two/count")
	require.Equal(t, rev, c.Revision())
	clone = c.Clone()
	field := clone["one/rank"]
	field.Sortable = true
	clone["one/rank"] = field
	require.NotEqual(t, rev, clone.Revision())
	require.Equal(t, TicketFieldCatalog(nil).Revision(), TicketFieldCatalog{}.Revision())
}
