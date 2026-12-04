package lua

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	glua "github.com/yuin/gopher-lua"
)

func TestDataContractJSONNumbers(t *testing.T) {
	state := glua.NewState()
	defer state.Close()
	j := newJSONValues(state)
	ctx := t.Context()

	// Compare the encoded text, not decoded float64s that could mask rounding.
	value, err := j.decode(ctx, []byte(`{"nums":[9007199254740991,-9007199254740991,9.007199254740991E+15,90071992547409910e-1,9007199254740991.0,0.1]}`))
	require.NoError(t, err)
	out, err := j.encode(ctx, value)
	require.NoError(t, err)
	require.Equal(t, `{"nums":[9007199254740991,-9007199254740991,9007199254740991,9007199254740991,9007199254740991,0.1]}`, string(out))

	for _, token := range []string{"9007199254740992", "-9007199254740993", "9007199254740993.0", "9.007199254740993e15", "1e400"} {
		t.Run(token, func(t *testing.T) {
			_, err := j.decode(ctx, []byte(`{"items":[`+token+`]}`))
			require.ErrorContains(t, err, "[-9007199254740991, 9007199254740991]")
			require.ErrorContains(t, err, "got "+token)
		})
	}
	for _, token := range []string{"9007199254740990.9", "100000000000000001e-17", "1e-400"} {
		_, err := j.decode(ctx, []byte(token))
		require.ErrorContains(t, err, "would round to an integer")
	}
	_, err = j.decode(ctx, []byte(`{"id":1,"id":2}`))
	require.ErrorContains(t, err, "duplicate")
}

func TestDataContractJSONUTF8(t *testing.T) {
	state := glua.NewState()
	defer state.Close()
	j := newJSONValues(state)
	ctx := t.Context()

	object := state.NewTable()
	object.RawSetString("\xfe", glua.LTrue)
	object.RawSetString("\xff", glua.LFalse)
	for _, value := range []glua.LValue{glua.LString("\xff"), object} {
		_, err := j.encode(ctx, value)
		require.ErrorContains(t, err, "UTF-8")
	}
	for _, input := range []string{"\"\xff\"", "{\"\xff\":true}"} {
		_, err := j.decode(ctx, []byte(input))
		require.ErrorContains(t, err, "UTF-8")
	}
	value, err := j.decode(ctx, []byte(`{"日本語":"é"}`))
	require.NoError(t, err)
	out, err := j.encode(ctx, value)
	require.NoError(t, err)
	require.Equal(t, `{"日本語":"é"}`, string(out))
}

func TestDataContractJSONTables(t *testing.T) {
	state := glua.NewState()
	defer state.Close()
	j := newJSONValues(state)
	ctx := t.Context()

	array := state.NewTable()
	array.RawSetInt(2, glua.LTrue)
	j.markArray(array)
	require.EqualError(t, j.checkObject(array), "result must be a Lua table with string keys, not an array")
	require.EqualError(t, j.checkObject(j.markArray(state.NewTable())), "result must be a Lua table with string keys, not an array")
	_, err := j.encode(ctx, array)
	require.EqualError(t, err, "array keys must be consecutive integers starting at 1")
	array.RawSetInt(1, glua.LTrue)
	array.RawSetString("extra", glua.LTrue)
	_, err = j.encode(ctx, array)
	require.EqualError(t, err, "array keys must be consecutive integers starting at 1")

	object := state.NewTable()
	object.RawSet(glua.LTrue, glua.LFalse)
	require.EqualError(t, j.checkObject(object), "result keys must be strings; got boolean")
}

func TestDataContractDescriptorJSONShape(t *testing.T) {
	const path = "descriptor.lua"
	const source = `return require('kontora').plugin {
		name = 'contract', settings = {
			{name = 'low', type = 'int', default = -9007199254740991},
			{name = 'high', type = 'int', default = 9007199254740991},
			{name = 'zero', type = 'int', default = 0},
			{name = 'omitted', type = 'int'},
			{name = 'choice', type = 'string', enum = {'yes'}, default = 'yes'},
			{name = 'offset', type = 'duration', default = '-30s'},
		},
	}`
	p, desc, err := Load(t.Context(), scriptFS(path, source), path, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	out, err := json.Marshal(desc.Settings)
	require.NoError(t, err)
	require.Equal(t, `[{"name":"low","type":"int","default":-9007199254740991},{"name":"high","type":"int","default":9007199254740991},{"name":"zero","type":"int","default":0},{"name":"omitted","type":"int"},{"name":"choice","type":"string","default":"yes","enum":["yes"]},{"name":"offset","type":"duration","default":"-30s"}]`, string(out))
}

func TestDataContractDescriptorErrors(t *testing.T) {
	for _, tc := range []struct{ name, fields, want string }{
		{"too large", `settings = {{name='id', type='int', default=9007199254740992}}`, `default must be an integer in [-9007199254740991, 9007199254740991]; got 9007199254740992`},
		{"too small", `settings = {{name='id', type='int', default=-9007199254740992}}`, `default must be an integer in [-9007199254740991, 9007199254740991]; got -9007199254740992`},
		{"fraction", `settings = {{name='id', type='int', default=1.5}}`, `default must be an integer in [-9007199254740991, 9007199254740991]; got 1.5`},
		{"non-finite", `settings = {{name='id', type='int', default=1/0}}`, `default must be an integer in [-9007199254740991, 9007199254740991]; got +Inf`},
		{"int type", `settings = {{name='id', type='int', default='1'}}`, `default must be a number; got string`},
		{"empty enum", `settings = {{name='mode', type='string', enum={}}}`, `enum must contain at least one string`},
		{"index type", `settings = {{name='mode', type='string', enum={false}}}`, `enum[1] must be a string; got boolean`},
		{"handler type", `doctor = true`, `doctor must be a function; got boolean`},
		{"array item type", `settings = {false}`, `settings[1] must be a table; got boolean`},
		{"field type", `settings = {{name='mode', type='number'}}`, `unsupported field type "number"; use string, bool, int, duration, or string_list`},
		{"non-string key", `[true] = true`, `descriptor keys must be strings; got boolean`},
		{"unknown key", `['true'] = true`, `unknown key "true"`},
		{"duration syntax", `settings = {{name='delay', type='duration', default='30'}}`, `default must be a duration string such as "30s"; got "30"`},
		{"positive poll", `waits = {{mode='build', default_poll='0s', probe=function() end}}`, `default_poll must be a positive duration string such as "30s"; got "0s"`},
		{"nonnegative poll", `waits = {{mode='build', default_poll='30s', min_poll='-1s', probe=function() end}}`, `min_poll must be a nonnegative duration string such as "30s"; got "-1s"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "descriptor.lua"
			source := `return require('kontora').plugin {name='contract', ` + tc.fields + `}`
			_, _, err := Load(t.Context(), scriptFS(path, source), path, Options{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}
