package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
)

func TestAPI2WorkflowOutputErrors(t *testing.T) {
	p, _, err := loadAPI2(t, `local k = require('kontora')
local function report(i) return {port='done', outputs=i.settings.outputs} end
return k.plugin{name='ci', api_version=2,
  actions={{name='report', ports={'done'}, run=report}},
  waits={{mode='checks', ports={'done'}, default_poll='30s', probe=report}},
}`)
	require.NoError(t, err)
	for _, tc := range []struct{ name, raw, want string }{
		{"null", `null`, `field "outputs" must not be null`},
		{"array", `[]`, "outputs must be a JSON object"},
		{"empty", `{}`, "at least one delivery output"},
		{"unknown key", `{"Commit":{}}`, `unknown outputs field "Commit"`},
		{"empty commit alongside valid document", `{"commit":{},"documents":[{"title":"Guide","path":"guide.md"}]}`, "outputs.commit requires nonblank sha"},
		{"unknown field", `{"documents":[{"title":"Guide","path":"guide.md","extra":1}]}`, `unknown outputs.documents[0] field "extra"`},
		{"null optional field", `{"documents":[{"title":"Guide","path":"guide.md","url":null}]}`, "outputs.documents[0] url"},
		{"unsafe URL", `{"issues":[{"title":"Bug","url":"https://token@host/1"}]}`, "outputs.issues[0].url"},
		{"invalid status", `{"ci":[{"name":"compile","url":"https://ci.example/1","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"success"}]}`, "outputs.ci[0].status"},
		{"oversized", `{"documents":[{"title":"` + strings.Repeat("x", session.MaxResultBytes) + `","path":"x"}]}`, "result exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := json.RawMessage(`{"outputs":` + tc.raw + `}`)
			a, err := p.Action(t.Context(), ActionInput{Mode: "report", Settings: settings})
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, a)
			w, err := p.Probe(t.Context(), ProbeInput{Mode: "checks", Settings: settings})
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, w)
		})
	}
}

func TestAPI2ProbeOutputsRequireCompletion(t *testing.T) {
	p, _, err := loadAPI2(t, `local k = require('kontora')
return k.plugin{name='ci', api_version=2, waits={{mode='checks', ports={'fail'}, default_poll='30s', probe=function(i)
  if i.poll_count == 0 then return {retry_after='1m', output='running'} end
  return {port=i.settings.port, outputs={issues={{title='Broken build', url='https://ci.example/1'}}}}
end}}}`)
	require.NoError(t, err)
	in := ProbeInput{Mode: "checks"}
	pending, err := p.Probe(t.Context(), in)
	require.NoError(t, err)
	require.Equal(t, ProbeResult{Output: "running", RetryAfter: time.Minute}, pending)
	in.PollCount++
	for _, tc := range []struct{ port, want string }{{"", "completed probe"}, {"released", "undeclared port"}, {"timeout", "undeclared port"}} {
		in.Settings = fmt.Appendf(nil, `{"port":%q}`, tc.port)
		result, err := p.Probe(t.Context(), in)
		require.ErrorContains(t, err, tc.want)
		require.Zero(t, result)
	}
	in.Settings = json.RawMessage(`{"port":"fail"}`)
	result, err := p.Probe(t.Context(), in)
	require.NoError(t, err)
	require.Equal(t, ProbeResult{Port: "fail", Outputs: &runoutput.Outputs{Issues: []runoutput.Issue{{Title: "Broken build", URL: "https://ci.example/1"}}}}, result)
}

func TestAPI2ProbeCannotPublishAfterUncertainExit(t *testing.T) {
	const script = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, waits={{mode='checks', ports={'pass'}, default_poll='30s', probe=function()
  pcall(k.exec, {cmd={'test'}})
  return {port='pass', outputs={documents={{title='Guide', path='guide.md'}}}}
end}}}`
	p, _ := loadActionScript(t, script, Options{PackageFiles: map[string][]byte{"action.lua": []byte(script)},
		Exec: func(context.Context, ExecRequest) (ExecResult, error) {
			return ExecResult{}, process.ErrTerminationUncertain
		},
	})
	result, err := p.Probe(t.Context(), ProbeInput{Mode: "checks"})
	require.ErrorIs(t, err, process.ErrTerminationUncertain)
	require.Zero(t, result)
}

func TestLegacyWorkflowOutputs(t *testing.T) {
	for _, version := range []string{"", "api_version=1,"} {
		source := `local k = require('kontora')
local function report(i)
  assert(i.previous_outputs == nil)
  if i.mode == 'report' then assert(i.commit == nil and i.repository == nil) end
  return {port='done', outputs={documents={{title='Guide', path='guide.md'}}}}
end
return k.plugin{name='ci', ` + version + `
  actions={{name='report', ports={'done'}, run=report}},
  waits={{mode='checks', ports={'done'}, default_poll='30s', probe=report}},
}`
		p, _ := loadActionScript(t, source, Options{})
		info := PluginContext{APIVersion: 2}
		prev := &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: "Original"}}
		a, err := p.Action(t.Context(), ActionInput{Plugin: info, Mode: "report", PreviousOutputs: prev, Commit: prev.Commit.SHA, Repository: "/repo"})
		require.ErrorContains(t, err, `unknown object member name "outputs"`)
		require.Zero(t, a)
		w, err := p.Probe(t.Context(), ProbeInput{Plugin: info, Mode: "checks", PreviousOutputs: prev})
		require.ErrorContains(t, err, `unknown object member name "outputs"`)
		require.Zero(t, w)
	}
}
