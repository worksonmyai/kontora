package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const toolPackage = `
return k.plugin{name='evidence',api_version=2,required_features={'plugin_tools'},
  permissions={'state.read','credential:TOKEN'},settings={{name='repo',type='string'}},
  tools={{id='explain',label='Explain',description='Show the accepted check.',
    fields={{name='format',type='string',enum={'short','long'},required=true},{name='limit',type='int',min=1}},
    snapshot={version=1,fields={{name='check',type='string',required=true}}},
    run=function(input)
      for key in pairs(input) do assert(key=='snapshot' or key=='args') end
      assert(not pcall(k.state.get,'live'))
      assert(not pcall(k.credentials.get,'TOKEN'))
      assert(not pcall(k.log.info,'hello'))
      assert(not pcall(os.time))
      if input.args.format=='long' then return string.rep('x',8193) end
      return input.snapshot.check:sub(1,input.args.limit)
    end}}}`

func TestPluginSequenceTool(t *testing.T) {
	out, err := runPackageFixture(t, toolPackage, `{"version":2,
  "plugin_with":{"repo":"private"},"state":{"live":"private"},"env":{"TOKEN":"private"},
  "grants":["state.read","credential:TOKEN"],"steps":[
    {"method":"tool","id":"explain","input":{"snapshot":{"check":"compile"},"args":{"format":"short","limit":4}},
     "result":{"text":"comp"}},
    {"method":"tool","input":{"snapshot":{"check":"compile"},"args":{"format":"long"}},
     "error":{"contains":"8 KiB"}}]}`)
	require.NoError(t, err)
	require.Equal(t, "OK: evidence (2 steps)\n", out)

	for _, tc := range []struct{ name, input, want string }{
		{"settings", `"plugin":{},"snapshot":{"check":"ok"},"args":{"format":"short"}`, "unknown"},
		{"missing snapshot", `"args":{"format":"short"}`, "input.snapshot"},
		{"extra evidence", `"snapshot":{"check":"ok","other":"private"},"args":{}`, "input.snapshot"},
		{"missing argument", `"snapshot":{"check":"ok"},"args":{}`, "input.args"},
		{"unknown argument", `"snapshot":{"check":"ok"},"args":{"format":"short","other":"private"}`, "input.args"},
		{"enum", `"snapshot":{"check":"ok"},"args":{"format":"private"}`, "input.args"},
		{"integer", `"snapshot":{"check":"ok"},"args":{"format":"short","limit":"4"}`, "input.args"},
		{"oversized", `"snapshot":{"check":"ok"},"args":{"format":"` + strings.Repeat("a", 8192) + `"}`, "8 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runPackageFixture(t, toolPackage, `{"version":2,"steps":[{"method":"tool","input":{`+tc.input+`}}]}`)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "private")
		})
	}
}

func TestPluginForgeTools(t *testing.T) {
	const path = "../../docs/examples/plugins/forge-ci"
	var out bytes.Buffer
	require.NoError(t, TestPluginDir(t.Context(), &out, path))
	require.Contains(t, out.String(), "tests/explain.json: OK: forge-ci (3 steps)")

	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "plugin_tools")
	require.Contains(t, s.Descriptor.RequiredFeatures, "plugin_tools")
	require.Len(t, s.Descriptor.Tools, 1)
	require.Equal(t, s.Descriptor.WaitModes[0].Produces["pass"], s.Descriptor.Tools[0].Snapshot)
	tool := s.Defs["ToolDescriptor"]
	require.ElementsMatch(t, []string{"id", "label", "description", "snapshot", "run"}, tool.Required)
	require.Equal(t, schemaRef("ToolField"), tool.Properties["fields"].Items)
	field := s.Defs["ToolField"].Properties
	require.ElementsMatch(t, []string{"string", "int", "bool"}, field["type"].Enum)
	require.NotContains(t, field, "default")
	require.Equal(t, map[string]any{"const": true}, field["sensitive"].Not)
	input := s.Defs["ToolInput_explain"]
	require.ElementsMatch(t, []string{"args", "snapshot"}, input.Required)
	require.Len(t, input.Properties, 2)
	require.Equal(t, schemaRef("ToolArgs_explain"), input.Properties["args"])
	require.Equal(t, schemaRef("ToolSnapshot_explain"), input.Properties["snapshot"])
	require.ElementsMatch(t, []string{"check", "commit", "url"}, s.Defs["ToolSnapshot_explain"].Required)
	require.Equal(t, "boolean", s.Defs["ToolArgs_explain"].Properties["detail"].Type)
	require.Empty(t, s.Defs["ToolArgs_explain"].Required)
	require.Equal(t, []string{"text"}, s.Defs["ToolResult"].Required)

	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{
		"---@field tools? Kontora.ToolDescriptor_explain[]",
		"---@field run fun(input: Kontora.ToolInput_explain): string",
		"---@field snapshot Kontora.ToolSnapshot_explain",
		"---@field args Kontora.ToolArgs_explain",
		"---@field detail? boolean",
	} {
		require.Contains(t, out.String(), line)
	}
}

func TestPluginLintAndDiffTools(t *testing.T) {
	path := writePackageScript(t, toolPackage)
	var out bytes.Buffer
	require.NoError(t, LintPlugin(t.Context(), &out, path))
	require.Contains(t, out.String(), "stage tool bindings")
	bad := writePackageScript(t, strings.Replace(toolPackage, "min=1", "min=1,default=2", 1))
	require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), "default")
	for _, tc := range []struct{ name, old, next, want string }{
		{"snapshot docs", "name='check'", "name='check',doc='Name'", "No declaration changes"},
		{"optional argument", "min=1}", "min=1},{name='full',type='bool'}", `added tools["explain"].fields["full"]`},
		{"required argument", "min=1", "min=1,required=true", `incompatible: changed tools["explain"].fields["limit"].required`},
		{"optional snapshot field", "name='check'", "name='url',type='string'},{name='check'", `incompatible: changed tools["explain"].snapshot`},
		{"renamed tool", "id='explain'", "id='report'", `incompatible: removed tools["explain"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := writePackageScript(t, strings.Replace(toolPackage, tc.old, tc.next, 1))
			var out bytes.Buffer
			err := DiffPlugins(t.Context(), &out, path, next)
			if strings.HasPrefix(tc.want, "incompatible") {
				require.ErrorContains(t, err, "incompatible")
			} else {
				require.NoError(t, err)
			}
			require.Contains(t, out.String(), tc.want)
		})
	}
}
