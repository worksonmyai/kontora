package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToolDescriptor(t *testing.T) {
	tool := ToolDescriptor{
		ID: "explain", Label: "Explain CI", Description: "Explain the accepted check.",
		Fields:   []Field{{Name: "detail", Type: "bool"}},
		Snapshot: Contract{Version: 1, Fields: []Field{{Name: "commit", Type: "string", Required: true}}},
	}
	d := Descriptor{APIVersion: 2, RequiredFeatures: []string{"plugin_tools"}, Tools: []ToolDescriptor{tool}}
	require.NoError(t, d.ValidateRequirements())
	require.NoError(t, d.ValidateFieldSchemas())
	data, err := json.Marshal(d)
	require.NoError(t, err)
	var loaded Descriptor
	require.NoError(t, json.Unmarshal(data, &loaded))
	require.Equal(t, d.Tools, loaded.Tools)
	d.RequiredFeatures = nil
	require.ErrorContains(t, d.ValidateRequirements(), "plugin_tools")
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateFieldSchemas(), "require API 2")
	for _, tc := range []struct {
		name string
		edit func(*ToolDescriptor)
	}{
		{"qualified id", func(d *ToolDescriptor) { d.ID = "ci/explain" }},
		{"label", func(d *ToolDescriptor) { d.Label = "<b>CI</b>" }},
		{"description", func(d *ToolDescriptor) { d.Description = " " }},
		{"control", func(d *ToolDescriptor) { d.Description = "CI\x00" }},
		{"snapshot", func(d *ToolDescriptor) { d.Snapshot.Version = 0 }},
		{"credential", func(d *ToolDescriptor) { d.Snapshot.Fields = []Field{{Name: "token", Type: "credential"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := tool
			tc.edit(&candidate)
			require.Error(t, candidate.Validate())
		})
	}
}

func TestToolArgs(t *testing.T) {
	tool := ToolDescriptor{Fields: []Field{
		{Name: "status", Type: "string", Required: true, Enum: []string{"pass", "fail"}},
		{Name: "limit", Type: "int", Min: new(1), Max: new(10)},
		{Name: "verbose", Type: "bool"},
	}}
	for _, raw := range []string{`{"status":"pass"}`, `{"status":"fail","limit":1,"verbose":false}`} {
		args, err := ValidateToolArgs(tool, json.RawMessage(raw))
		require.NoError(t, err)
		require.JSONEq(t, raw, string(args))
	}
	for _, raw := range []string{
		``, `[]`, `null`, `{}`, `{"status":"other"}`, `{"status":"pass","status":"fail"}`,
		`{"status":"pass","verbose":"false"}`, `{"status":"pass","limit":1.5}`,
		`{"status":"pass","limit":0}`, `{"status":"pass","limit":11}`, `{"status":"pass"}{}`,
		`{"status":"pass","private":true}`, `{"status":"pass","verbose":null}`,
	} {
		args, err := ValidateToolArgs(tool, json.RawMessage(raw))
		require.Error(t, err, raw)
		require.Nil(t, args)
		require.NotContains(t, err.Error(), "private")
	}
	for _, f := range []Field{
		{Type: "credential"}, {Type: "duration"}, {Type: "string_list"}, {Type: "string", Sensitive: true},
		{Type: "bool", Default: false}, {Type: "string", Default: ""}, {Type: "int", Default: 0},
		{Type: "list", Items: &Field{Type: "int"}}, {Type: "object", Fields: []Field{{Name: "k", Type: "bool"}}},
	} {
		f.Name = "value"
		_, err := ValidateToolArgs(ToolDescriptor{Fields: []Field{f}}, json.RawMessage(`{}`))
		require.Error(t, err, f)
	}
	args, err := ValidateToolArgs(ToolDescriptor{}, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(args))
}

func TestToolLimits(t *testing.T) {
	tool := ToolDescriptor{Fields: []Field{{Name: "q", Type: "string"}}}
	full := json.RawMessage(`{"q":"` + strings.Repeat("a", 8192-len(`{"q":""}`)) + `"}`)
	args, err := ValidateToolArgs(tool, full)
	require.NoError(t, err)
	require.Len(t, args, 8192)
	_, err = ValidateToolArgs(tool, append(full, ' '))
	require.ErrorContains(t, err, "8 KiB")
	_, err = ValidateToolArgs(tool, json.RawMessage(`{"q":"`+strings.Repeat("&", 2000)+`"}`))
	require.ErrorContains(t, err, "8 KiB")
	require.NoError(t, ToolResult{Text: "Commit abc\nBuild 42 passed"}.Validate())
	text := strings.Repeat("é", 4096)
	require.NoError(t, ToolResult{Text: text}.Validate())
	require.ErrorContains(t, ToolResult{Text: text + "x"}.Validate(), "8 KiB")
	for _, text := range []string{"", " \n", "\x1b[31mred", "\xff", "<script>", "x\x00y"} {
		require.Error(t, ToolResult{Text: text}.Validate())
	}
}
