package worker

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestWorkerWorkflowBindings(t *testing.T) {
	s := source(`
local checks = {version=1, fields={
  {name='sha',type='string',required=true},
  {name='build',type='int',required=true},
  {name='jobs',type='list',items={type='object',fields={{name='passed',type='bool',required=true}}}},
  {name='attempt',type='int',default=1}
}}
local function report(input)
  assert(k.features.workflow_bindings)
  local c = input.bindings.checks
  assert(c.sha == '000123' and c.build == 42 and c.jobs[1].passed == false and c.attempt == 1)
  if input.ticket_id == 'pending' then return {retry_after='1m'} end
  if input.ticket_id == 'absent' then return {port='pass'} end
  if input.ticket_id == 'pending-data' then return {data=c} end
  if input.ticket_id == 'wrong-port' then return {port='fail',data=c} end
  if input.ticket_id == 'unknown' then return {port='other',data=c} end
  if input.ticket_id == 'invalid' then c.jobs[1].passed = 0 end
  if input.ticket_id == 'extra' then c.extra = 'not public' end
  if input.ticket_id == 'null' then c = k.json.null end
  if input.ticket_id == 'secret' then c.sha = 'Bearer '..k.credentials.get('TOKEN') end
  if input.ticket_id == 'secret-key' then c[k.credentials.get('TOKEN')] = true end
  if input.ticket_id == 'large' then c.sha = string.rep('x', 32768) end
  return {port='pass',data=c,outputs={documents={{title='Log',path='log.txt'}}}}
end
return k.plugin{name='ci',api_version=2,required_features={'workflow_bindings'},permissions={'credential:TOKEN'},
  actions={{name='run',ports={'pass','fail'},accepts={checks=checks},produces={pass=checks},run=report}},
  waits={{mode='poll',ports={'pass','fail'},accepts={checks=checks},produces={pass=checks},default_poll='1m',probe=report}}
}`)
	const secret = `synthetic"<&>`
	p, d, err := Load(t.Context(), s, lua.Options{Name: "test", Credential: func(string) (string, error) { return secret, nil }}, []string{"credential:TOKEN"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	require.True(t, d.WaitModes[0].Produces["pass"].Equal(d.Actions[0].Accepts["checks"]))
	require.Equal(t, 1, d.WaitModes[0].Accepts["checks"].Version)
	const raw = `{"sha":"000123","build":42,"jobs":[{"passed":false}]}`
	bindings := map[string]json.RawMessage{"checks": json.RawMessage(raw)}
	probe := pluginwire.ProbeInput{Mode: "test/poll", Bindings: bindings}
	action := pluginwire.ActionInput{Mode: "test/run", Bindings: bindings}
	entries := 0
	ctx := lua.WithCallbackAttempt(t.Context(), func() { entries++ })
	for _, tc := range []struct{ name, raw, want string }{
		{"missing", "", "missing binding"},
		{"undeclared", raw, "undeclared binding"},
		{"null", `null`, "data must be"},
		{"wrong type", `{"sha":"abc","build":"42"}`, "must have type int"},
		{"extra", `{"sha":"abc","build":42,"extra":false}`, "unknown data field"},
		{"oversized", raw + strings.Repeat(" ", pluginwire.MaxResultDataBytes), "32 KiB"},
	} {
		t.Run("input/"+tc.name, func(t *testing.T) {
			in := map[string]json.RawMessage{}
			if tc.raw != "" {
				in["checks"] = json.RawMessage(tc.raw)
			}
			if tc.name == "undeclared" {
				in["other"] = json.RawMessage(`{}`)
			}
			_, err := p.Probe(ctx, pluginwire.ProbeInput{Mode: probe.Mode, Bindings: in})
			require.ErrorContains(t, err, tc.want)
			_, err = p.Action(ctx, pluginwire.ActionInput{Mode: action.Mode, Bindings: in})
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, entries)
		})
	}
	w, err := p.Probe(ctx, probe)
	require.NoError(t, err)
	require.Equal(t, "pass", w.Port)
	require.NotNil(t, w.Outputs)
	require.JSONEq(t, `{"sha":"000123","build":42,"jobs":[{"passed":false}],"attempt":1}`, string(w.Data))
	action.Bindings = map[string]json.RawMessage{"checks": w.Data}
	a, err := p.Action(ctx, action)
	require.NoError(t, err)
	require.Equal(t, w.Outputs, a.Outputs)
	require.Equal(t, w.Data, a.Data)
	require.Equal(t, 2, entries)
	require.Equal(t, raw, string(bindings["checks"]))
	for _, tc := range []struct{ name, want string }{
		{"pending", ""}, {"absent", ""}, {"pending-data", "completed result"},
		{"wrong-port", "produces"}, {"unknown", "undeclared port"}, {"invalid", "must have type bool"},
		{"extra", "unknown data field"}, {"null", "must not be null"}, {"large", "32 KiB"}, {"secret", "credentials"},
		{"secret-key", "unknown data field"},
	} {
		t.Run("result/"+tc.name, func(t *testing.T) {
			probe.TicketID, action.TicketID = tc.name, tc.name
			w, err := p.Probe(ctx, probe)
			if tc.want == "" {
				require.NoError(t, err)
				require.Nil(t, w.Data)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.NotContains(t, err.Error(), secret)
				require.Zero(t, w)
			}
			if strings.HasPrefix(tc.name, "pending") {
				return
			}
			a, err := p.Action(ctx, action)
			if tc.want == "" {
				require.NoError(t, err)
				require.Nil(t, a.Data)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.NotContains(t, err.Error(), secret)
				require.Zero(t, a)
			}
		})
	}
}
