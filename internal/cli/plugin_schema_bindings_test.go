package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const workflowContractPackage = `
local checks = {version=1,fields={{name='build',type='int',required=true}}}
local decision = {version=2,fields={{name='approved',type='bool',required=true}}}
return k.plugin{name='release',api_version=2,required_features={'workflow_bindings'},
 waits={{mode='review',ports={'pass','fail'},default_poll='1m',
   accepts={checks=checks},produces={pass=decision},
   probe=function(input) return {port='pass',data={approved=input.bindings.checks.build==42}} end}},
 actions={{name='deploy',ports={'done'},accepts={review=decision},produces={done=checks},
   run=function(input) assert(input.bindings.review.approved) return {port='done',data={build=42}} end}}}`

func TestPluginSchemaWorkflowBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin.lua")
	require.NoError(t, os.WriteFile(path, []byte("local k = require('kontora')\n"+workflowContractPackage), 0o600))
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "workflow_bindings")
	require.Equal(t, 2, s.Descriptor.WaitModes[0].Produces["pass"].Version)
	require.Equal(t, 1, *s.Defs["Contract"].Properties["version"].Min)
	public := s.Defs["ContractField"].Properties
	require.Equal(t, schemaRef("ContractField"), s.Defs["Contract"].Properties["fields"].Items)
	require.Equal(t, schemaRef("ContractField"), public["fields"].Items)
	require.Equal(t, schemaRef("ContractField"), public["items"])
	require.NotContains(t, public["type"].Enum, "credential")
	require.Equal(t, map[string]any{"const": true}, public["sensitive"].Not)
	require.Contains(t, s.Defs["Field"].Properties["type"].Enum, "credential")
	for _, name := range []string{"WaitModeDescriptor", "ActionDescriptor"} {
		for _, key := range []string{"produces", "accepts"} {
			p := s.Defs[name].Properties[key]
			require.Equal(t, "#/$defs/Contract", p.Additional.(map[string]any)["$ref"])
		}
	}
	require.Contains(t, s.Defs["ProbeInput_review"].Required, "bindings")
	require.Equal(t, []string{"checks"}, s.Defs["ProbeBindings_review"].Required)
	require.Equal(t, []string{"pass"}, s.Defs["ProbeResult_review___1"].Properties["port"].Enum)
	require.NotContains(t, s.Defs["ProbeResult_review___2"].Properties, "data")
	require.NotContains(t, s.Defs["ProbeResult_review"].Properties, "port")
	require.NotContains(t, s.Defs["ProbeResult_review"].Properties, "data")
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{
		"---@field workflow_bindings boolean",
		"---@field produces? table<string,Kontora.Contract>",
		"---@field accepts? table<string,Kontora.Contract>",
		"---@field probe fun(input: Kontora.ProbeInput_review): Kontora.ProbeResult_review___1|Kontora.ProbeResult_review___2|Kontora.ProbeResult_review|nil",
		"---@field bindings Kontora.ProbeBindings_review",
		"---@field checks Kontora.ProbeBindings_review___1",
		"---@field data? Kontora.ProbeData_review___1",
		"---@field approved boolean",
		"---@field run fun(input: Kontora.ActionInput_deploy): Kontora.ActionResult_deploy___1",
		"---@field review Kontora.ActionBindings_deploy___1",
		"---@field data? Kontora.ActionData_deploy___1",
		"---@field build integer",
	} {
		require.Contains(t, out.String(), line)
	}
}

func TestPluginSequenceWorkflowBindings(t *testing.T) {
	out, err := runPackageFixture(t, workflowContractPackage, `{"version":2,"steps":[
 {"method":"probe","input":{"bindings":{"checks":{"build":42}}},"result":{"port":"pass","data":{"approved":true}}},
 {"method":"action","input":{"bindings":{"review":{"approved":true}}},"result":{"port":"done","data":{"build":42}}}]}`)
	require.NoError(t, err)
	require.Equal(t, "OK: release (2 steps)\n", out)
	for _, input := range []string{`{}`, `{"bindings":null}`, `{"bindings":{"checks":{"build":"42"}}}`, `{"bindings":{"checks":{"build":42},"extra":{}}}`} {
		_, err := runPackageFixture(t, workflowContractPackage, `{"version":2,"steps":[{"method":"probe","input":`+input+`,"result":{}}]}`)
		require.ErrorContains(t, err, "fixture input.bindings")
	}
}
