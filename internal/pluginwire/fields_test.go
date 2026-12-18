package pluginwire

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateFieldsDefaults(t *testing.T) {
	fields := []Field{
		{Name: "jobs", Type: "list", MinItems: new(1), MaxItems: new(2), Items: &Field{Type: "object", Fields: []Field{
			{Name: "id", Type: "string", Required: true, MinLength: new(1), MaxLength: new(2), Pattern: `^\pL+$`},
			{Name: "retries", Type: "int", Min: new(0), Max: new(3), Default: 2},
			{Name: "strict", Type: "bool", Default: true},
		}}},
		{Name: "auth", Type: "object", Default: map[string]any{}, Fields: []Field{
			{Name: "key", Type: "credential", Default: "CI_KEY"},
		}},
	}
	before, err := json.Marshal(fields)
	require.NoError(t, err)
	raw := json.RawMessage(`{"jobs":[{"id":"中文","retries":0,"strict":false},{"id":"a"}]}`)
	got, err := ValidateFields(fields, raw)
	require.NoError(t, err)
	require.JSONEq(t, `{"jobs":[{"id":"中文","retries":0,"strict":false},{"id":"a","retries":2,"strict":true}],"auth":{"key":"CI_KEY"}}`, string(got))
	after, err := json.Marshal(fields)
	require.NoError(t, err)
	require.Equal(t, before, after)
	for _, tc := range []struct{ input, want string }{
		{`{"jobs":[{}]}`, "with.jobs[1].id is required"},
		{`{"jobs":[{"id":"a","unknown":true}]}`, `unknown with.jobs[1] field "unknown"`},
		{`{"jobs":[{"id":"a","id":"b"}]}`, "mapping"},
		{`{"jobs":[{"id":"a","retries":2.0}]}`, "with.jobs[1].retries must have type int"},
		{`{"jobs":[{"id":"a","retries":-1}]}`, "at least 0"},
		{`{"jobs":[{"id":"a","retries":4}]}`, "at most 3"},
		{`{"jobs":[{"id":"ab1"}]}`, "pattern"},
		{`{"jobs":[{"id":"abc"}]}`, "length must be at most 2"},
		{`{"jobs":[]}`, "item count must be at least 1"},
		{`{"jobs":[{},{},{}]}`, "item count must be at most 2"},
		{`{"jobs":[null]}`, "must have type object"},
		{`{"auth":{"key":"private-value"}}`, "credential name"},
		{`{"auth":{"key":{"secret":"private-value"}}}`, "must have type credential"},
		{`null`, "mapping"},
		{`{} {}`, "mapping"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := ValidateFields(fields, json.RawMessage(tc.input))
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "private-value")
			require.Nil(t, got)
		})
	}
}

func TestFieldSchemaRejectsInvalidDeclarations(t *testing.T) {
	for _, tc := range []struct {
		field Field
		want  string
	}{
		{Field{Type: "string", Pattern: "["}, "regular expression"},
		{Field{Type: "int", Min: new(1), Max: new(0)}, "invalid field bounds"},
		{Field{Type: "string", MaxLength: new(-1)}, "invalid field bounds"},
		{Field{Type: "bool", Min: new(1)}, "require an int"},
		{Field{Type: "int", Max: new(2), Default: 3}, "default value must be at most 2"},
		{Field{Type: "credential", Default: "secret-value"}, "credential name"},
		{Field{Type: "list"}, "requires items"},
		{Field{Type: "list", Items: &Field{Type: "int", Default: 0}}, "cannot declare"},
		{Field{Type: "object"}, "requires fields"},
		{Field{Type: "object", Fields: []Field{{Name: "x", Type: "int"}, {Name: "x", Type: "int"}}}, "duplicate setting"},
		{Field{Type: "object", Default: map[string]any{}, Fields: []Field{{Name: "x", Type: "int", Required: true}}}, "default.x is required"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			tc.field.Name = "value"
			err := ValidateFieldSchema([]Field{tc.field}, 2)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "secret-value")
		})
	}
	cycle := &Field{Type: "list"}
	cycle.Items = cycle
	require.ErrorContains(t, ValidateFieldSchema([]Field{{Name: "x", Type: "list", Items: cycle}}, 2), "nesting")
}

func TestLegacyFieldContract(t *testing.T) {
	fields := []Field{{Name: "flag", Type: "bool", Required: true, Default: false}}
	raw, err := json.Marshal(fields)
	require.NoError(t, err)
	require.Equal(t, `[{"name":"flag","type":"bool","required":true,"default":false}]`, string(raw))
	_, err = ValidateFields(fields, nil)
	require.EqualError(t, err, "with.flag is required")
	for _, version := range []int{0, 1} {
		require.ErrorContains(t, ValidateFieldSchema([]Field{{Name: "name", Type: "string", MinLength: new(1)}}, version), "api_version = 2")
	}
}
