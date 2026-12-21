package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowContractDeclarations(t *testing.T) {
	checks := Contract{Version: 1, Fields: []Field{{Name: "sha", Type: "string", Required: true}}}
	d := Descriptor{
		APIVersion: 2, RequiredFeatures: []string{"workflow_bindings"}, PackageIdentity: "local-install",
		WaitModes: []WaitModeDescriptor{{Mode: "poll", Ports: []string{"pass"}, Produces: map[string]Contract{"pass": checks}}},
		Actions:   []ActionDescriptor{{Name: "deploy", Ports: []string{"done"}, Accepts: map[string]Contract{"checks": checks}}},
	}
	require.NoError(t, d.ValidateRequirements())
	require.NoError(t, d.ValidateWorkflowDeclarations())
	encoded, err := json.Marshal(d)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "local-install")
	var loaded Descriptor
	require.NoError(t, json.Unmarshal(encoded, &loaded))
	require.Equal(t, d.WaitModes, loaded.WaitModes)
	require.Equal(t, d.Actions, loaded.Actions)
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateWorkflowDeclarations(), "require API 2")
	d.APIVersion = 2
	d.Actions[0].Accepts = map[string]Contract{"other/name": checks}
	require.ErrorContains(t, d.ValidateWorkflowDeclarations(), "invalid binding name")
	d.Actions[0].Accepts = nil
	for _, port := range []string{"", "other", "released", "timeout", "not local"} {
		d.WaitModes[0].Produces = map[string]Contract{port: checks}
		require.ErrorContains(t, d.ValidateWorkflowDeclarations(), "port")
	}
}

func TestWorkflowContractFields(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field Field
		want  string
	}{
		{"sensitive", Field{Type: "string", Sensitive: true}, "sensitive"},
		{"credential", Field{Type: "credential"}, "credentials"},
		{"nested", Field{Type: "object", Fields: []Field{{Name: "key", Type: "credential"}}}, "credentials"},
		{"list", Field{Type: "list", Items: &Field{Type: "string", Sensitive: true}}, "sensitive"},
		{"bad pattern", Field{Type: "string", Pattern: "["}, "pattern"},
		{"bad default", Field{Type: "int", Default: "0"}, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.field.Name = "value"
			c := Contract{Version: 1, Fields: []Field{tc.field}}
			require.ErrorContains(t, c.Validate(), tc.want)
			data, err := c.ValidateData(json.RawMessage(`{}`))
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, data)
		})
	}
	c := Contract{Version: 2, Fields: []Field{
		{Name: "status", Type: "string", Enum: []string{"pass", "fail"}, Required: true},
		{Name: "report", Type: "list", Items: &Field{Type: "object", Fields: []Field{
			{Name: "ok", Type: "bool", Required: true}, {Name: "build", Type: "int", Min: new(1), Default: 1},
		}}},
	}}
	data, err := c.ValidateData(json.RawMessage(`{"status":"pass","report":[{"ok":false}]}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"pass","report":[{"ok":false,"build":1}]}`, string(data))
	for _, raw := range []string{
		``, `null`, `false`, `[]`, `{}`, `{"status":null}`, `{"status":"no"}`, `{"status":"pass"}[]`,
		`{"status":"pass","extra":1}`, `{"status":"pass","status":"fail"}`, `{"status":"pass","report":[{}]}`,
		`{"status":"pass","report":[{"ok":"true"}]}`, `{"status":"pass","report":[{"ok":true,"build":0}]}`,
		`{"status":"pass","report":[{"ok":true,"extra":1}]}`, `{"status":"pass","report":[{"ok":true,"build":9007199254740992}]}`,
	} {
		data, err := c.ValidateData(json.RawMessage(raw))
		require.Error(t, err, raw)
		require.Nil(t, data)
	}
}

func TestWorkflowContractEquality(t *testing.T) {
	a := Contract{Version: 1, Fields: []Field{
		{Name: "status", Type: "string", Enum: []string{"pass", "fail"}},
		{Name: "build", Type: "int", Default: int64(3)},
	}}
	b := Contract{Version: 1, Fields: []Field{
		{Name: "build", Type: "int", Default: float64(3), Doc: "Build number"},
		{Name: "status", Type: "string", Enum: []string{"fail", "pass"}},
	}}
	require.True(t, a.Equal(b))
	require.Equal(t, "pass", a.Fields[0].Enum[0])
	b.Version++
	require.False(t, a.Equal(b))
	b.Version--
	b.Fields[0].Min = new(0)
	require.False(t, a.Equal(b))
	b.Fields[0].Min = nil
	b.Fields[0].Default = 4
	require.False(t, a.Equal(b))
}

func TestWorkflowBindingLimits(t *testing.T) {
	c := Contract{Version: 1, Fields: []Field{{Name: "text", Type: "string", Default: "fallback"}}}
	full := json.RawMessage(`{"text":"` + strings.Repeat("x", MaxResultDataBytes-len(`{"text":""}`)) + `"}`)
	produces := map[string]Contract{"done": c}
	data, err := ValidateResultData(produces, "done", full)
	require.NoError(t, err)
	require.Len(t, data, MaxResultDataBytes)
	data, err = ValidateResultData(produces, "done", nil)
	require.NoError(t, err)
	require.Nil(t, data)
	_, err = c.ValidateData(append(full, ' '))
	require.ErrorContains(t, err, "32 KiB")
	accepts := map[string]Contract{"a": c, "b": c}
	values := map[string]json.RawMessage{"a": full, "b": full}
	_, err = ValidateBindings(accepts, values)
	require.NoError(t, err)
	accepts["c"] = c
	values["c"] = json.RawMessage(`{}`)
	_, err = ValidateBindings(accepts, values)
	require.ErrorContains(t, err, "64 KiB")
	values["b"] = json.RawMessage(`{}`)
	c.Fields[0].Default = strings.Repeat("x", MaxResultDataBytes/2)
	_, err = ValidateBindings(accepts, values)
	require.ErrorContains(t, err, "64 KiB")
	c.Fields[0].Default = strings.Repeat("x", MaxResultDataBytes)
	_, err = c.ValidateData(json.RawMessage(`{}`))
	require.ErrorContains(t, err, "32 KiB")
}
