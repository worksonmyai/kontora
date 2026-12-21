package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const api2Example = `
local k = require('kontora')
return k.plugin {
  name = 'ci', version = '1.3.0', api_version = 2,
  min_host_version = '0.42.0', required_features = {'commands', 'views'},
  permissions = {'tickets.read', 'state.write', 'http:https://ci.example.org'},
  waits = {{mode='checks', inputs={'delivery.commit'}, default_poll='30s', probe=function() end}},
  actions = {{name='publish', inputs={'worktree','commit','previous.outputs'}, ports={'done'}, run=function() end}},
  commands = {{
    id='refresh', label='Refresh checks', scope='ticket', confirmation='Refresh this ticket?',
    timeout='5s', effects={'state.write'},
    refusals={no_report='No CI report.', ['not-ready']='Not ready yet.'},
    fields={{name='branch', type='string', required=true}},
    result={{name='summary', type='string'}},
    run=function(input)
      assert(k.features.views and not k.features.unknown)
      return {summary='Updated ' .. input.branch}
    end,
  }},
  views = {{id='checks-panel', kind='ticket_panel', label='Checks', commands={'refresh'},
    render=function(input) return {text=input.summary, checks=input.checks} end}},
  hooks = {{id='before-start', event='stage_start', on_failure='pause',
    run=function(input) return input.stage=='test' end}},
  schedules = {{id='poll', schedule='5m', timezone='UTC', run=function() end}},
  subscriptions = {{id='index', event='ticket_created', durable=true,
    handle=function(input) return {ack=input.id} end}},
}`

func loadAPI2(t *testing.T, source string) (*Plugin, pluginwire.Descriptor, error) {
	t.Helper()
	opts := Options{Name: "builds", PackageFiles: map[string][]byte{"plugin.lua": []byte(source)}}
	p, d, err := Load(t.Context(), scriptFS("plugin.lua", source), "plugin.lua", opts)
	if p != nil {
		t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	}
	return p, d, err
}

func TestAPI2Declarations(t *testing.T) {
	p, d, err := loadAPI2(t, api2Example)
	require.NoError(t, err)
	require.Equal(t, 2, d.APIVersion)
	require.Equal(t, "1.3.0", d.Version)
	require.Equal(t, []string{"commands", "views"}, d.RequiredFeatures)
	require.Equal(t, "0.42.0", d.MinHostVersion)
	require.NoError(t, d.CheckHost("v0.42.0"))
	require.NoError(t, d.CheckHost("0.44.0"))
	require.ErrorContains(t, d.CheckHost("v0.42.0-rc.1"), "requires Kontora")
	require.ErrorContains(t, d.CheckHost("dev"), "requires Kontora")
	require.Equal(t, []string{"tickets.read", "state.write", "http:https://ci.example.org"}, d.Permissions)
	require.Equal(t, []string{"delivery.commit"}, d.WaitModes[0].Inputs)
	require.Equal(t, []string{"worktree", "commit", "previous.outputs"}, d.Actions[0].Inputs)
	require.Equal(t, []pluginwire.CommandDescriptor{{
		ID: "refresh", Label: "Refresh checks", Scope: "ticket", Confirmation: "Refresh this ticket?",
		Timeout: "5s", Effects: []string{"state.write"},
		Refusals: map[string]string{"no_report": "No CI report.", "not-ready": "Not ready yet."},
		Fields:   []pluginwire.Field{{Name: "branch", Type: "string", Required: true}},
		Result:   []pluginwire.Field{{Name: "summary", Type: "string"}},
	}}, d.Commands)
	require.Equal(t, []pluginwire.ViewDescriptor{{ID: "checks-panel", Kind: "ticket_panel", Label: "Checks", Commands: []string{"refresh"}}}, d.Views)
	require.Equal(t, []pluginwire.HookDescriptor{{ID: "before-start", Event: "stage_start", OnFailure: "pause"}}, d.Hooks)
	require.Equal(t, []pluginwire.ScheduleDescriptor{{ID: "poll", Schedule: "5m", Timezone: "UTC"}}, d.Schedules)
	require.Equal(t, []pluginwire.SubscriptionDescriptor{{ID: "index", Event: "ticket_created", Durable: true}}, d.Subscriptions)
	for _, tc := range []struct{ kind, id, in, out string }{
		{"command", "builds/refresh", `{"branch":"main"}`, `{"summary":"Updated main"}`},
		{"view", "checks-panel", `{"summary":"OK","checks":[]}`, `{"text":"OK","checks":[]}`},
		{"hook", "before-start", `{"stage":"test"}`, `true`},
		{"schedule", "poll", "", `null`},
		{"subscription", "index", `{"id":"evt1"}`, `{"ack":"evt1"}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			out, err := p.Invoke(t.Context(), tc.kind, tc.id, json.RawMessage(tc.in))
			require.NoError(t, err)
			require.JSONEq(t, tc.out, string(out))
		})
	}
	for _, id := range []string{"ci/refresh", "builds/builds/refresh", "checks-panel", "unknown"} {
		_, err := p.Invoke(t.Context(), "command", id, nil)
		require.ErrorContains(t, err, "unknown command callback")
	}
}

func TestAPI2RequiresPackage(t *testing.T) {
	_, _, err := Load(t.Context(), scriptFS("script.lua", api2Example), "script.lua", Options{})
	require.ErrorIs(t, err, ErrInvalidDescriptor)
	require.ErrorContains(t, err, "requires package")
	for _, legacy := range []string{"", "api_version=1,"} {
		script := "return require('kontora').plugin{name='ci'," + legacy + "}"
		_, _, err := loadAPI2(t, script)
		require.ErrorIs(t, err, ErrInvalidDescriptor)
		require.ErrorContains(t, err, "requires api_version = 2")
		for _, extra := range []string{"permissions={}", "commands={}", "actions={{name='ok',inputs={},ports={'pass'},run=function() end}}"} {
			source := "return require('kontora').plugin{name='ci'," + legacy + extra + "}"
			_, _, err := Load(t.Context(), scriptFS("legacy.lua", source), "legacy.lua", Options{})
			require.ErrorIs(t, err, ErrInvalidDescriptor)
			require.ErrorContains(t, err, "unknown key")
		}
	}
}

func TestAPI2InvalidDeclarations(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{`min_host_version='bad'`, "min_host_version"},
		{`min_host_version=''`, "min_host_version"},
		{`required_features={'unknown'}`, "required_features"},
		{`required_features={'commands','commands'}`, "duplicate"},
		{`permissions={'http:https://ci.invalid/path'}`, "permissions"},
		{`commands={{id='other/run',run=f}}`, "invalid id"},
		{`commands={{id='run',label='Test',scope='ticket'}}`, "requires a run function"},
		{`commands={{id='run',run=f,scope='global',label='Test'}}`, "scope"},
		{`commands={{id='run',run=f,scope='board',label='Test',extra=true}}`, "unknown key"},
		{`commands={{id='run',run=f,scope='board',label='Test',timeout='0s'}}`, "timeout"},
		{`commands={{id='run',run=f,scope='board',label='Test',result={{name='x',type='bad'}}}}`, "result"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals='none'}}`, "refusals must be a table"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={'Bad'}}}`, "refusals must have string keys and string values"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={ok='OK', [false]='Bad'}}}`, "refusals must have string keys and string values"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={bad=42}}}`, "refusals must have string keys and string values"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={bad={}}}}`, "refusals must have string keys and string values"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={['other/id']='Bad'}}}`, "invalid id"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={bad='   '}}}`, "plain text"},
		{`commands={{id='run',run=f,scope='board',label='Test',refusals={bad='<b>Bad</b>'}}}`, "plain text"},
		{`hooks={{id='start',event='stage_start',run=f,refusals={bad='Bad'}}}`, "unknown key"},
		{`commands={{id='run',run=f,scope='board',label='Test'}}, hooks={{id='run',run=f,event='stage_end'}}`, "duplicate id"},
		{`views={{id='panel',render=f,kind='page',label='Test',commands={'missing'}}}`, "missing"},
		{`views={{id='panel',render=f,kind='unknown',label='Test'}}`, "unknown view kind"},
		{`views={{id='panel',render=f,kind='page',label='Bad\027'}}`, "label"},
		{`hooks={{id='start',event='stage_start',on_failure='ignore',run=f}}`, "on_failure"},
		{`hooks={{id='start',event='ticket_created',run=f}}`, "unknown hook event"},
		{`schedules={{id='poll',schedule='2s',run=f}}`, "interval"},
		{`schedules={{id='poll',schedule='1m',timezone='Local',run=f}}`, "timezone"},
		{`subscriptions={{id='evt',event='bad',handle=f}}`, "unknown subscription event"},
		{`subscriptions={{id='evt',event='ticket_created',handle=f,durable=1}}`, "durable"},
		{`waits={{mode='build',inputs={'branch'},default_poll='1m',probe=f}}`, "inputs"},
		{`waits={{mode='build',needs={},default_poll='1m',probe=f}}`, "declare inputs and bind them on the node"},
		{`waits={{mode='build',needs='commit',default_poll='1m',probe=f}}`, "declare inputs and bind them on the node"},
		{`actions={{name='build',needs={'commit'},ports={'ok'},run=f}}`, "declare inputs and bind them on the node"},
		{`actions={{name='build',inputs={'commit','commit'},ports={'ok'},run=f}}`, "duplicate"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			source := fmt.Sprintf("local function f() end; return require('kontora').plugin{name='ci',api_version=2,%s}", tc.field)
			_, _, err := loadAPI2(t, source)
			require.ErrorIs(t, err, ErrInvalidDescriptor)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAPI2InvokeFailure(t *testing.T) {
	p, _, err := loadAPI2(t, `local k = require('kontora')
return k.plugin{name='ci',api_version=2,schedules={
  {id='loop', schedule='1m',timeout='5ms',run=function() while true do end end},
  {id='retry',schedule='1m',run=function() error(k.retry_after('5s','retry')) end},
  {id='bad',schedule='1m',run=function() return function() end end},
}}`)
	require.NoError(t, err)
	_, err = p.Invoke(t.Context(), "schedule", "loop", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = p.Invoke(t.Context(), "schedule", "retry", nil)
	var ce *CallError
	require.ErrorAs(t, err, &ce)
	require.Equal(t, 5*time.Second, ce.RetryAfter)
	_, err = p.Invoke(t.Context(), "schedule", "bad", nil)
	require.ErrorContains(t, err, "cannot encode Lua function")
}
