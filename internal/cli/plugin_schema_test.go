package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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
	require.Contains(t, root.AllOf, &pluginType{
		If:   schemaProperty("tools", &pluginType{MinItems: new(1)}),
		Then: schemaProperty("required_features", &pluginType{Contains: &pluginType{Enum: []string{"plugin_tools"}}}),
	})
	require.ElementsMatch(t, []string{"api_version", "name", "version", "min_host_version", "required_features", "state_version", "permissions", "settings", "ticket_fields", "actions", "channels", "waits", "commands", "jobs", "tools", "telegram_handlers", "views", "web_views", "hooks", "schedules", "subscriptions", "topics", "collections", "collection_reads", "doctor", "on"}, slices.Collect(maps.Keys(root.Properties)))
	for _, tc := range []struct{ group, callback string }{
		{"actions", "run"}, {"waits", "probe"}, {"channels", "deliver"}, {"jobs", "step"},
		{"tools", "run"}, {"telegram_handlers", "render"}, {"telegram_handlers", "on_click"}, {"views", "render"}, {"hooks", "run"}, {"schedules", "run"}, {"subscriptions", "handle"},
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
	require.NotContains(t, command.Required, "run")
	require.NotContains(t, command.Required, "job")
	require.Equal(t, []*pluginType{{Required: []string{"run"}}, {Required: []string{"job"}}}, command.OneOf)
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
	require.Contains(t, s.Host["http.request"].Permission, "provider.http:NAME")
	require.Contains(t, s.Host["http.request"].Signature, "{provider: string, path: string, method?: string")
	require.Contains(t, s.Host["http.request"].Signature, "|{url: string")
	require.Contains(t, s.Host["exec"].Permission, "provider.exec:NAME")
	require.Contains(t, s.Host["exec"].Signature, "{profile: string, args: string[]")
	require.Contains(t, s.Host["exec"].Signature, "|{cmd: string[]")

	// Compare the help to the actual worker surface without calling any host function.
	path := filepath.Join(t.TempDir(), "api.lua")
	require.NoError(t, os.WriteFile(path, []byte(`local k = require('kontora')
local names = {}
for key,value in pairs(k) do
  if type(value) == 'table' then
    for method in pairs(value) do table.insert(names,key..'.'..method) end
  else table.insert(names,key) end
end
return k.plugin{name='api',api_version=2,version=table.concat(names,','),
  permissions={'provider.http:ci','provider.exec:checks'}}`), 0o600))
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var got pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	require.ElementsMatch(t, strings.Split(got.Descriptor.Version, ","), slices.Collect(maps.Keys(s.Host)))
	require.Equal(t, []string{"provider.http:ci", "provider.exec:checks"}, got.Descriptor.Permissions)
}

func TestPluginSchemaResources(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", "", false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", "", true))
	text := out.String()
	for _, op := range pluginwire.ResourceDefinitions() {
		call := s.Host[op.Name]
		permission := op.Grant
		if op.Records() {
			permission += ":COLLECTION"
		}
		require.Equal(t, permission, call.Permission, op.Name)
		require.Equal(t, op.NarrowGrant, call.NarrowPermission, op.Name)
		require.Equal(t, op.Mutation, call.Mutation, op.Name)
		require.Equal(t, schemaRef(op.Request.Name()), call.Request, op.Name)
		result := op.Response
		if result.Kind() == reflect.Slice {
			result = result.Elem()
		}
		for _, typ := range []reflect.Type{op.Request, result} {
			var keys, required []string
			for _, field := range reflect.VisibleFields(typ) {
				key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
				if key == "" || key == "-" {
					continue
				}
				keys = append(keys, key)
				if options == "" {
					required = append(required, key)
				}
			}
			d := s.Defs[typ.Name()]
			require.ElementsMatch(t, keys, slices.Collect(maps.Keys(d.Properties)), op.Name)
			require.ElementsMatch(t, required, d.Required, op.Name)
		}
		lua := "Kontora." + result.Name()
		if op.Response.Kind() == reflect.Slice {
			lua += "[]"
		}
		if op.Nullable {
			lua += "|Kontora.JSONNull"
		}
		require.Equal(t, lua, call.Response.luaType(), op.Name)
		require.True(t, strings.HasSuffix(call.Signature, "): "+lua), call.Signature)
		module, method, _ := strings.Cut(op.Name, ".")
		_, class, _ := strings.Cut(text, "---@class Kontora."+module+"\n")
		class, _, _ = strings.Cut(class, "\n\n")
		require.Contains(t, class, "---@field "+method+" "+call.Signature, op.Name)
	}
	require.Equal(t, "fun(id: string|Kontora.GetTicketRequest): Kontora.TicketInfo", s.Host["tickets.get"].Signature)
	require.Equal(t, "fun(options?: Kontora.ListTicketsRequest): Kontora.TicketInfo[]", s.Host["tickets.list"].Signature)
	require.Equal(t, "fun(options: Kontora.RunRequest): Kontora.Outputs|Kontora.JSONNull", s.Host["runs.outputs"].Signature)
	require.Equal(t, "null", s.Defs["JSONNull"].Type)
	require.Equal(t, "Kontora.JSONNull", s.Host["json.null"].Signature)
	require.Equal(t, []string{"primary"}, s.Defs["NoteRequest"].Properties["source"].Enum)
	require.NotContains(t, s.Defs["TicketInfo"].Properties, "graph_execution")
	require.NotContains(t, s.Defs["WorkflowWait"].Properties, "probe_error")
	for _, tc := range []struct {
		name, field string
		value       *pluginType
		required    bool
	}{
		{"WorkflowWaits", "wait", schemaRef("WorkflowWait"), false},
		{"WorkflowHistory", "transitions", &pluginType{Type: "array", Items: schemaRef("GraphTransition")}, false},
		{"WorkflowHistory", "overrides", &pluginType{Type: "array", Items: schemaRef("GraphOverride")}, false},
		{"WorkflowHistory", "previous_executions", &pluginType{Type: "array", Items: schemaRef("GraphEvidence")}, false},
		{"TicketCostInfo", "cost_usd", &pluginType{Type: "string"}, true},
		{"StageCost", "cost_usd", &pluginType{Type: "string"}, true},
		{"RunCost", "cost_usd", &pluginType{Type: "string"}, true},
		{"RunCost", "history_index", &pluginType{Type: "integer"}, true},
	} {
		d := s.Defs[tc.name]
		require.Equal(t, tc.required, slices.Contains(d.Required, tc.field), "%s.%s", tc.name, tc.field)
		require.Equal(t, []*pluginType{tc.value, schemaRef("JSONNull")}, d.Properties[tc.field].OneOf, "%s.%s", tc.name, tc.field)
	}
	require.Equal(t, schemaRef("WorkflowWait"), s.Defs["GraphExecution"].Properties["wait"])
	require.Equal(t, schemaRef("Outputs"), s.Defs["RunInfo"].Properties["outputs"])
	for _, line := range []string{
		"---@field note fun(options: Kontora.NoteRequest): Kontora.TicketChange # Requires tickets.note or tickets.write",
		"---@field waits fun(options: Kontora.ReadRequest): Kontora.WorkflowWaits",
		"---@field wait? Kontora.WorkflowWait|Kontora.JSONNull\n", "---@field poll? integer\n",
		"---@field transitions? Kontora.GraphTransition[]|Kontora.JSONNull\n",
		"---@field overrides? Kontora.GraphOverride[]|Kontora.JSONNull\n",
		"---@field previous_executions? Kontora.GraphEvidence[]|Kontora.JSONNull\n",
		"---@field history_index integer|Kontora.JSONNull\n",
		"---@field cost_usd string|Kontora.JSONNull\n", "---@field outputs? Kontora.Outputs\n",
		"---@field model_usage? table<string,Kontora.TokenUsage>\n",
	} {
		require.True(t, strings.Contains(text, line), "missing %s", line)
	}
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
return k.plugin{name='ci',api_version=2,settings=fields,permissions={'provider.http:ci','provider.exec:checks'},
  waits={{mode='poll',settings=fields,default_poll='1m',probe=unused}},
  actions={{name='report',ports={'done'},settings=fields,run=unused}},
  channels={{type='post',settings=fields,deliver=unused}},
  commands={{id='refresh-ci',label='Refresh',scope='ticket',fields=fields,result=fields,
    refusals={no_report='No CI report.'},run=unused},
    {id='refresh_ci',label='Refresh all',scope='board',fields={{name='all',type='bool'}},
     result={{name='count',type='int'}},run=unused}}}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := fmt.Appendf(nil, `agents: {claude: {binary: 'true'}}
plugins_dir: %q
plugins:
  checks:
    package: ci.lua
    with: {token: PRIVATE_CONFIG}
    providers:
      http: {ci: {origin: 'https://private.invalid', methods: [GET], credential: PRIVATE_CREDENTIAL}}
      exec: {checks: {binary: /PRIVATE_TOOL, args: [[list]], env: {KEY: PRIVATE_ENV}}}
`, dir)
	require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))
	var out bytes.Buffer
	require.NoError(t, DescribePlugin(t.Context(), &out, cfgPath, "checks"))
	require.NotContains(t, out.String(), "PRIVATE_")
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, cfgPath, "checks", false))
	require.NotContains(t, out.String(), "PRIVATE_")
	require.NotContains(t, out.String(), "private.invalid")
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
	commands := s.Defs["Descriptor"].Properties["commands"].Items.OneOf
	require.Equal(t, []*pluginType{schemaRef("CommandDescriptor_refresh__ci"), schemaRef("CommandDescriptor_refresh_ci")}, commands)
	for _, tc := range []struct{ group, key, id, callback, input, property, fields string }{
		{"waits", "mode", "poll", "probe", "ProbeInput_poll", "settings", "WaitSettings_poll"},
		{"actions", "name", "report", "run", "ActionInput_report", "settings", "ActionSettings_report"},
		{"channels", "type", "post", "deliver", "Channel_post", "settings", "ChannelSettings_post"},
		{"commands", "id", "refresh-ci", "run", "CommandInput_refresh__ci", "args", "CommandArgs_refresh__ci"},
	} {
		variant := s.Defs["Descriptor"].Properties[tc.group].Items.OneOf[0]
		props := s.Defs[strings.TrimPrefix(variant.Ref, "#/$defs/")].Properties
		require.Equal(t, []string{tc.id}, props[tc.key].Enum)
		require.Contains(t, props[tc.callback].Lua, "Kontora."+tc.input)
		require.Equal(t, schemaRef(tc.fields), s.Defs[tc.input].Properties[tc.property])
		require.Equal(t, schemaRef("PluginContext"), s.Defs[tc.input].Properties["plugin"])
	}
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", "package:"+path, true))
	text := out.String()
	require.NotContains(t, text, "PRIVATE_")
	require.Contains(t, text, "---@field refusals? table<string,string>")
	require.Contains(t, text, "---@field refuse fun(id: string): userdata # API 2 commands only")
	for _, line := range []string{
		"---@field commands? (Kontora.CommandDescriptor_refresh__ci|Kontora.CommandDescriptor_refresh_ci)[]",
		"---@field run fun(input: Kontora.CommandInput_refresh__ci): Kontora.CommandResult_refresh__ci|userdata\n",
		"---@field run fun(input: Kontora.CommandInput_refresh_ci): Kontora.CommandResult_refresh_ci\n",
		"---@field args Kontora.CommandArgs_refresh__ci\n",
		"---@field args Kontora.CommandArgs_refresh_ci\n",
		"---@field settings Kontora.ChannelSettings_post\n",
		"---@field settings Kontora.ActionSettings_report\n",
		"---@field settings Kontora.WaitSettings_poll\n",
	} {
		require.True(t, strings.Contains(text, line), "missing %s", line)
	}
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
