package lua

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPackageFieldDefaults(t *testing.T) {
	const source = `
local fields = {
  {name='jobs', type='list', min_items=1, max_items=2, default={{id='ci', labels={}}},
   items={type='object', fields={
     {name='id', type='string', required=true, pattern='^[a-z]+$', min_length=1, max_length=10},
     {name='retries', type='int', min=0, max=3, default=0},
     {name='labels', type='list', items={type='string'}, default={}},
     {name='opts', type='object', fields={{name='strict', type='bool', default=false}}, default={}},
   }}},
  {name='key', type='credential', default='CI_TOKEN'},
}
return require('kontora').plugin{name='ci', api_version=2, settings=fields,
  commands={{id='refresh', label='Refresh', scope='board', fields=fields, run=function() end}}}
`
	_, desc, err := loadAPI2(t, source)
	require.NoError(t, err)
	require.Equal(t, desc.Settings, desc.Commands[0].Fields)
	raw, err := json.Marshal(desc)
	require.NoError(t, err)
	var decoded pluginwire.Descriptor
	require.NoError(t, json.Unmarshal(raw, &decoded))
	got, err := pluginwire.ValidateFields(decoded.Settings, nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"jobs":[{"id":"ci","retries":0,"labels":[],"opts":{"strict":false}}],"key":"CI_TOKEN"}`, string(got))
}

func TestInvalidPackageFields(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{`type='list', items={type='string', foo=true}`, `unknown key "foo"`},
		{`type='list', items={type='string'}, default={[2]='x'}`, "consecutive integers"},
		{`type='list', items={type='int', min=1}, default={0}`, "default[1]"},
		{`type='int', min=1.5`, "min must be an integer"},
		{`type='object', fields={{name='x', type='string'}, {name='x', type='string'}}`, "duplicate setting"},
		{`type='object', fields={{name='x', type='string'}}, default={secret='private-value'}`, "unknown field"},
		{`type='duration', sensitive=true, default='private-value'`, "invalid sensitive"},
		{`type='credential', default='private-value'`, "credential name"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			source := `return require('kontora').plugin{name='ci',api_version=2,settings={{name='v',` + tc.field + `}}}`
			_, _, err := loadAPI2(t, source)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "private-value")
		})
	}
	const cycle = `local f={type='list'}; f.items=f; return require('kontora').plugin{name='ci',api_version=2,settings={{name='x',type='list',items=f}}}`
	_, _, err := loadAPI2(t, cycle)
	require.ErrorContains(t, err, "field nesting")
}

func TestLegacyScriptRejectsFieldExtensions(t *testing.T) {
	for _, group := range []string{
		`settings={{name='x',type='int',min=0}}`,
		`channels={{type='post',deliver=function() end,settings={{name='x',type='credential'}}}}`,
		`actions={{name='refresh',ports={'pass'},run=function() end,settings={{name='x',type='list',items={type='bool'}}}}}`,
	} {
		source := `return require('kontora').plugin{name='ci',api_version=1,` + group + `}`
		_, _, err := Load(t.Context(), scriptFS("legacy.lua", source), "legacy.lua", Options{})
		require.ErrorContains(t, err, "require api_version = 2")
	}
}
