package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func TestPluginSchema(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "unused", "", false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Equal(t, 2, s.API)
	require.Equal(t, pluginwire.HostFeatures(), s.Features)
	require.Nil(t, s.Descriptor)
	require.Equal(t, "#/$defs/Descriptor", s.Ref)
	root := s.Defs["Descriptor"]
	require.ElementsMatch(t, []string{"name", "api_version"}, root.Required)
	require.Equal(t, 2, root.Properties["api_version"].Const)
	require.ElementsMatch(t, []string{"api_version", "name", "version", "min_host_version", "required_features", "permissions", "settings", "actions", "channels", "waits", "commands", "views", "web_views", "hooks", "schedules", "subscriptions", "doctor", "on"}, slices.Collect(maps.Keys(root.Properties)))
	for _, tc := range []struct{ group, callback string }{
		{"actions", "run"}, {"waits", "probe"}, {"channels", "deliver"}, {"commands", "run"},
		{"views", "render"}, {"hooks", "run"}, {"schedules", "run"}, {"subscriptions", "handle"},
	} {
		name := strings.TrimPrefix(root.Properties[tc.group].Items.Ref, "#/$defs/")
		require.NotEmpty(t, root.Properties[tc.group].Description, tc.group)
		require.Contains(t, s.Defs[name].Required, tc.callback, name)
		require.Contains(t, s.Defs[name].Properties[tc.callback].Lua, "fun(", name)
	}
	for _, name := range []string{"ActionDescriptor", "WaitModeDescriptor"} {
		inputs := s.Defs[name].Properties["inputs"].Items.Enum
		require.Contains(t, inputs, "delivery.commit")
		require.NoError(t, pluginwire.CheckList("inputs", inputs, pluginwire.ValidWorkflowInput))
	}
	for _, kind := range s.Defs["SubscriptionDescriptor"].Properties["event"].Enum {
		require.NoError(t, (pluginwire.SubscriptionDescriptor{Event: kind}).Validate())
	}
	for _, name := range []string{"ActionInput", "ProbeInput"} {
		require.Contains(t, s.Defs[name].Properties["previous_outputs"].Description, "previous.outputs")
		require.Contains(t, s.Defs[name].Properties["commit"].Description, "delivery.commit")
	}
	command := s.Defs["CommandDescriptor"]
	require.Contains(t, command.Properties, "refusals")
	require.NotContains(t, command.Required, "refusals")
	require.Equal(t, false, command.Additional)
	refusals := command.Properties["refusals"]
	require.Equal(t, "object", refusals.Type)
	require.Equal(t, pluginwire.LocalIDPattern, refusals.PropertyNames.Pattern)
	require.Equal(t, 64, *refusals.PropertyNames.MaxLength)
	message := refusals.Additional.(map[string]any)
	require.Equal(t, "string", message["type"])
	require.Equal(t, float64(1), message["minLength"])
	require.Equal(t, float64(512), message["maxLength"])
	graphic := regexp.MustCompile(message["pattern"].(string))
	markup := regexp.MustCompile(message["not"].(map[string]any)["pattern"].(string))
	for _, text := range []string{
		"No report.", "A", "Нет данных", "a\u00a0b", "1 < 2", "", " padded", "trailing\u00a0",
		"two\twords", "zero\u200bwidth", "<b>bad</b>", "JavaScript :alert()", "data:IMAGE/SVG+xml",
	} {
		cmd := pluginwire.CommandDescriptor{Label: "Check", Scope: "board", Refusals: map[string]string{"absent": text}}
		accepted := graphic.MatchString(text) && !markup.MatchString(text)
		require.Equal(t, cmd.Validate() == nil, accepted, "refusal %q", text)
	}
	require.Contains(t, command.Properties["run"].Lua, "table|userdata")
	require.Equal(t, "fun(id: string): userdata", s.Host["refuse"].Signature)
	require.Contains(t, s.Host["refuse"].Description, "API 2 commands only")
	require.Contains(t, s.Host["refuse"].Description, "opaque refusal")
	require.Contains(t, s.Defs["Component"].Properties["type"].Enum, "ticket_list")
	require.Contains(t, s.Defs["ViewDescriptor"].Properties["kind"].Enum, "card_badge")
	require.Contains(t, s.Defs["LifecycleEvent"].Properties, "revision")
	require.NotContains(t, s.Defs["LifecycleEvent"].Properties, "-")
	require.Equal(t, "#/$defs/Outputs", s.Defs["ProbeResult"].Properties["outputs"].Ref)
	require.Equal(t, "#/$defs/CIRun", s.Defs["Outputs"].Properties["ci"].Items.Ref)
	require.Equal(t, "#/$defs/Field", s.Defs["Field"].Properties["items"].Ref)
	require.ElementsMatch(t, []string{"source", "id", "revision", "request_id", "wait_id", "execution_id", "reason"}, s.Defs["ReleaseRequest"].Required)
	for op, call := range s.Host {
		if grant, write := pluginwire.ResourcePermissions(op); grant != "" {
			require.Equal(t, grant, call.Permission, op)
			require.Equal(t, write, call.Mutation, op)
		}
	}

	// Compare the help to the actual worker surface without calling any host function.
	path := filepath.Join(t.TempDir(), "api.lua")
	require.NoError(t, os.WriteFile(path, []byte(`local k = require('kontora')
local names = {}
for key,value in pairs(k) do
  if type(value) == 'table' then
    for method in pairs(value) do table.insert(names,key..'.'..method) end
  else table.insert(names,key) end
end
return k.plugin{name='api',api_version=2,version=table.concat(names,',')}`), 0o600))
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var got pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	require.ElementsMatch(t, strings.Split(got.Descriptor.Version, ","), slices.Collect(maps.Keys(s.Host)))
}

func TestPluginSchemaPublicPackage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	const script = `local k = require('kontora')
local fields = {
  {name='token',type='credential',default='PRIVATE_KEY'},
  {name='mode',type='string',sensitive=true,enum={'PRIVATE_MODE','b'},default='PRIVATE_MODE'},
  {name='headers',type='list',default={{value='PRIVATE_NESTED'}},items={type='object',fields={
    {name='value',type='string',sensitive=true,default='PRIVATE_VALUE'}}}},
  {name='retry-count',doc='Retry limit\nfor checks',type='int',min=0,max=5,default=3},
  {name='branch',type='string',enum={'main','next'},required=true},
}
local function unused() error('must not run') end
return k.plugin{name='ci',api_version=2,settings=fields,
  waits={{mode='poll',settings=fields,default_poll='1m',probe=unused}},
  actions={{name='report',ports={'done'},settings=fields,run=unused}},
  channels={{type='post',settings=fields,deliver=unused}},
  commands={{id='refresh-ci',label='Refresh',scope='ticket',fields=fields,result=fields,
    refusals={no_report='No CI report.'},run=unused}}}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := fmt.Appendf(nil, "agents: {claude: {binary: 'true'}}\nplugins_dir: %q\nplugins: {checks: {package: ci.lua, with: {token: PRIVATE_CONFIG}}}\n", dir)
	require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))
	var out bytes.Buffer
	require.NoError(t, DescribePlugin(t.Context(), &out, cfgPath, "checks"))
	require.NotContains(t, out.String(), "PRIVATE_")
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, cfgPath, "checks", false))
	require.NotContains(t, out.String(), "PRIVATE_")
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Equal(t, "ci", s.Descriptor.Name)
	require.True(t, s.Descriptor.Commands[0].Result[0].Sensitive)
	require.Equal(t, map[string]string{"no_report": "No CI report."}, s.Descriptor.Commands[0].Refusals)
	for _, name := range []string{"Settings", "WaitSettings_poll", "ActionSettings_report", "ChannelSettings_post", "CommandArgs_refresh__ci", "CommandResult_refresh__ci"} {
		d := s.Defs[name]
		require.Equal(t, []string{"branch"}, d.Required)
		require.True(t, d.Properties["headers"].Sensitive)
		require.Equal(t, float64(3), d.Properties["retry-count"].Default)
		require.Equal(t, 5, *d.Properties["retry-count"].Max)
		require.Equal(t, "Retry limit\nfor checks", d.Properties["retry-count"].Description)
	}
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", "package:"+path, true))
	text := out.String()
	require.NotContains(t, text, "PRIVATE_")
	require.Contains(t, text, "---@field refusals? table<string,string>")
	require.Contains(t, text, "---@field refuse fun(id: string): userdata # API 2 commands only")
	require.Contains(t, text, "---@field run fun(input: Kontora.CommandInput): table|userdata")
	for _, want := range []string{"---@meta", "---@field plugin fun(declaration: Kontora.Descriptor)", "---@field settings Kontora.Settings", "---@class Kontora.CommandResult_refresh__ci", `---@field ["retry-count"]? integer # Retry limit for checks (default: 3)`, `---@field branch "main"|"next"`, "---@field previous_outputs? Kontora.Outputs", "---@field retry_after? string", "---@field release fun(options: Kontora.ReleaseRequest)", "---@field workflow_inputs boolean", "return k"} {
		require.Contains(t, text, want)
	}
	for _, ref := range regexp.MustCompile(`Kontora\.\w+`).FindAllString(text, -1) {
		require.Contains(t, text, "---@class "+ref+"\n")
	}
	state := glua.NewState()
	defer state.Close()
	_, err := state.LoadString(text)
	require.NoError(t, err)
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, cfgPath, "checks", true))
	require.Equal(t, text, out.String())
}

func TestPluginSchemaRejectsLegacyScript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.lua")
	require.NoError(t, os.WriteFile(path, []byte(`return require('kontora').plugin{name='legacy'}`), 0o600))
	var out bytes.Buffer
	require.ErrorContains(t, PluginSchema(t.Context(), &out, "", path, false), "package requires api_version = 2")
	require.Empty(t, out.String())
}
