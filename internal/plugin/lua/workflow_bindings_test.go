package lua

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPI2WorkflowContractDeclarations(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{`accepts='checks'`, "accepts must be a table"},
		{`accepts={c}`, "string keys"},
		{`accepts={checks=false}`, "contract tables"},
		{`accepts={['Bad ID']=c}`, "invalid binding name"},
		{`accepts={checks={fields=c.fields}}`, "version is required"},
		{`accepts={checks={version='1',fields=c.fields}}`, "version must be a number"},
		{`accepts={checks={version=1.5,fields=c.fields}}`, "version must be an integer"},
		{`produces={done={version=0,fields=c.fields}}`, "positive integer"},
		{`produces={done={version=1}}`, "requires fields"},
		{`produces={done={version=1,fields=c.fields,other=true}}`, "unknown key"},
		{`produces={done={version=1,fields={{name='key',type='credential'}}}}`, "credentials"},
		{`produces={done={version=1,fields={{name='x',type='list',items={type='string',sensitive=true}}}}}`, "sensitive"},
		{`produces={fail=c}`, "undeclared port"},
	} {
		_, _, err := loadAPI2(t, `local k = require('kontora')
local c = {version=1,fields={{name='build',type='int'}}}
return k.plugin{name='ci',api_version=2,actions={{name='report',ports={'done'},run=function() end,`+tc.field+`}}}`)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.field)
		require.ErrorContains(t, err, tc.want, tc.field)
	}
}

func TestLegacyWorkflowBindings(t *testing.T) {
	const source = `local k = require('kontora')
local function report(i)
  assert(i.bindings == nil)
  return {port='done',data={build=1}}
end
return k.plugin{name='ci',api_version=1,
  actions={{name='report',ports={'done'},run=report}},
  waits={{mode='checks',ports={'done'},default_poll='1m',probe=report}}}`
	p, _ := loadActionScript(t, source, Options{})
	bindings := map[string]json.RawMessage{"checks": json.RawMessage(`{"build":1}`)}
	_, err := p.Action(t.Context(), ActionInput{Mode: "report", Bindings: bindings})
	require.ErrorContains(t, err, `unknown object member name "data"`)
	_, err = p.Probe(t.Context(), ProbeInput{Mode: "checks", Bindings: bindings})
	require.ErrorContains(t, err, `unknown object member name "data"`)
	for _, field := range []string{"accepts", "produces"} {
		script := `return require('kontora').plugin{name='ci',api_version=1,actions={{name='report',ports={'done'},run=function() end,` + field + `={}}}}`
		_, _, err := Load(t.Context(), scriptFS("legacy.lua", script), "legacy.lua", Options{})
		require.ErrorIs(t, err, ErrInvalidDescriptor)
		require.ErrorContains(t, err, "unknown key")
	}
}
