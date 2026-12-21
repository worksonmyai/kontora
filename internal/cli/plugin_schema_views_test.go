package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginSchemaViewControls(t *testing.T) {
	path := writePackageScript(t, fixtureControlsPackage)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	require.NotContains(t, out.String(), "PRIVATE_TOKEN")
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "view_controls")
	view := s.Defs["ViewDescriptor"]
	require.Equal(t, []string{"view_controls", "review_report", "view_queries", "rich_views"}, view.Properties["features"].Items.Enum)
	require.Equal(t, []string{"pick"}, view.Properties["commands"].Items.Enum)
	require.Equal(t, []string{"view_controls"}, s.Descriptor.Views[0].Features)
	var supported []string
	for _, kind := range view.Properties["kind"].Enum {
		d := pluginwire.ViewDescriptor{ID: "test", Kind: kind, Label: "Test", Features: []string{"view_controls"}}
		if d.Validate(nil) == nil {
			supported = append(supported, kind)
		}
	}
	require.ElementsMatch(t, supported, view.Then.Properties["kind"].Enum)
	component := s.Defs["Component"].Properties
	require.Contains(t, component["type"].Enum, "chart")
	require.Equal(t, 200, *component["page_size"].Max)
	require.Equal(t, "boolean", component["searchable"].Type)
	require.Equal(t, "boolean", component["sortable"].Type)
	require.Equal(t, []*pluginType{schemaRef("RowAction_pick")}, component["actions"].Items.OneOf)
	action := s.Defs["RowAction_pick"]
	require.ElementsMatch(t, []string{"type", "ticket", "row", "command"}, action.Required)
	require.NotContains(t, action.Properties, "children")
	require.Equal(t, 1, *action.Properties["row"].Min)
	require.ElementsMatch(t, []string{"button", "form"}, action.Properties["type"].Enum)
	require.Equal(t, []string{"pick"}, action.Properties["command"].Enum)
	require.Equal(t, schemaRef("ControlPreset_pick"), action.Properties["preset"])
	require.Equal(t, schemaRef("ControlChoices_pick"), action.Properties["choices"])
	preset, choices := s.Defs["ControlPreset_pick"], s.Defs["ControlChoices_pick"]
	require.Empty(t, preset.Required)
	require.NotContains(t, preset.Properties, "token")
	require.Equal(t, 3, *preset.Properties["build"].Max)
	require.Len(t, choices.Properties, 1)
	require.True(t, choices.Properties["channel"].UniqueItems)
	require.Equal(t, []string{"beta", "stable"}, choices.Properties["channel"].Items.Enum)

	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{
		`---@field features? ("view_controls"|"review_report"|"view_queries"|"rich_views")[]`, `---@field actions? Kontora.RowAction_pick[]`,
		`---@field row integer`, `---@field command "pick"`, `---@field preset? Kontora.ControlPreset_pick`,
		`---@field choices? Kontora.ControlChoices_pick`, `---@field disabled_reason? string`,
		`---@field channel? ("beta"|"stable")[]`, `---@field page_size? integer`,
	} {
		require.Contains(t, out.String(), line)
	}
	require.NotContains(t, out.String(), "PRIVATE_TOKEN")
}

func TestPluginSchemaStateStore(t *testing.T) {
	path := writePackageScript(t, `return k.plugin{name='store',api_version=2,state_version=3,required_features={'state_store'}}`)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "state_store")
	require.Equal(t, 3, s.Descriptor.StateVersion)
	version := s.Defs["Descriptor"].Properties["state_version"]
	require.Equal(t, "integer", version.Type)
	require.Equal(t, 0, *version.Min)
	require.Equal(t, 1<<53-1, *version.Max)
	batch, scan := s.Host["state.batch"], s.Host["state.scan"]
	require.Equal(t, "state.write", batch.Permission)
	require.True(t, batch.Mutation)
	require.Equal(t, 256, *batch.Request.MaxItems)
	require.Equal(t, []*pluginType{schemaRef("StateSet"), schemaRef("StateDelete")}, batch.Request.Items.OneOf)
	require.ElementsMatch(t, []string{"op", "key", "value"}, s.Defs["StateSet"].Required)
	require.Equal(t, 1, *s.Defs["StateSet"].Properties["ttl"].Min)
	require.NotContains(t, s.Defs["StateDelete"].Properties, "ttl")
	require.NotContains(t, s.Defs["StateDelete"].Properties, "value")
	require.Equal(t, "state.read", scan.Permission)
	require.False(t, scan.Mutation)
	require.Equal(t, "string", scan.Request.Type)
	require.Equal(t, schemaRef("StateEntry"), scan.Response.Items)
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{
		`---@field state_version? integer`, `---@field scan fun(prefix: string): Kontora.StateEntry[]`,
		`---@field batch fun(changes: (Kontora.StateSet|Kontora.StateDelete)[])`,
		`---@field value boolean|number|string|table|Kontora.JSONNull`, `---@field ttl? integer`,
	} {
		require.Contains(t, out.String(), line)
	}
}

func TestPluginLintAndDiffViewState(t *testing.T) {
	const script = `return k.plugin{name='demo',api_version=2,state_version=1,required_features={'state_store','view_controls'},
	 views={{id='summary',label='Summary',kind='page',render=function() error('must not render') end}}}`
	original := writePackageScript(t, script)
	for _, tc := range []struct{ name, old, next, want string }{
		{"migration", "state_version=1", "state_version=2", "changed state_version"},
		{"restore flat format", "state_version=1,", "", "changed state_version"},
		{"view capability", "kind='page'", "kind='page',features={'view_controls'}", `added views["summary"].features["view_controls"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			next := writePackageScript(t, strings.Replace(script, tc.old, tc.next, 1))
			require.ErrorContains(t, DiffPlugins(t.Context(), &out, original, next), "incompatible")
			require.Contains(t, out.String(), "incompatible: "+tc.want)
		})
	}
	var out bytes.Buffer
	bad := writePackageScript(t, strings.Replace(script, "'state_store',", "", 1))
	require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), "state_store")
	bad = writePackageScript(t, strings.Replace(fixtureControlsPackage, "required_features={'view_controls'},", "", 1))
	require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), "required_features")
	bad = writePackageScript(t, strings.Replace(script, "kind='page'", "kind='card_badge',features={'view_controls'}", 1))
	require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), "card_badge")
}
