package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAction(t *testing.T) {
	source := `local k = require('kontora')
return k.plugin {name='script', actions={{
  name='report', doc='Send a report', ports={'done', 'skipped'},
  settings={{name='label', type='string', default='test'}},
  run=function(i)
    assert(i.plugin.name == 'ci' and i.plugin.settings.region == 'local')
    assert(i.mode == 'ci/report' and next(i.settings) == nil)
    assert(i.ticket_id == 'ticket' and i.node_id == 'node' and i.execution_id == 'execution')
    assert(i.visit_id == 'visit' and i.invocation_id == 'invocation')
    assert(i.worktree == '/tree' and i.repo_path == '/repo')
    assert(i.branch == 'topic' and i.base_branch == 'main')
    k.log.info('reporting')
    return {port='done', summary='sent', output='report text'}
  end,
}}}`
	p, desc := loadActionScript(t, source, Options{Name: "ci"})
	require.Equal(t, []pluginwire.ActionDescriptor{{
		Name: "report", Doc: "Send a report", Ports: []string{"done", "skipped"},
		Fields: []pluginwire.Field{{Name: "label", Type: "string", Default: "test"}},
	}}, desc.Actions)
	got, err := p.Action(t.Context(), ActionInput{
		Plugin: PluginContext{Name: "ci", Settings: json.RawMessage(`{"region":"local"}`)}, Mode: "ci/report",
		TicketID: "ticket", NodeID: "node", ExecutionID: "execution", VisitID: "visit", InvocationID: "invocation",
		Worktree: "/tree", RepoPath: "/repo", Branch: "topic", BaseBranch: "main",
	})
	require.NoError(t, err)
	require.Equal(t, ActionResult{Port: "done", Summary: "sent", Output: "report text"}, got)
}

func TestActionDeclarationErrors(t *testing.T) {
	for _, tc := range []struct{ name, declaration, want string }{
		{"missing name", `{ports={'done'}, run=fn}`, `invalid plugin type ""`},
		{"slash in name", `{name='other/report', ports={'done'}, run=fn}`, `invalid plugin type "other/report"`},
		{"missing ports", `{name='report', run=fn}`, `requires at least one port`},
		{"empty ports", `{name='report', ports={}, run=fn}`, `requires at least one port`},
		{"empty port", `{name='report', ports={''}, run=fn}`, `port name is empty`},
		{"duplicate port", `{name='report', ports={'done', 'done'}, run=fn}`, `duplicate port "done"`},
		{"timeout port", `{name='report', ports={'timeout'}, run=fn}`, `port "timeout" is reserved`},
		{"released port", `{name='report', ports={'released'}, run=fn}`, `port "released" is reserved`},
		{"missing run", `{name='report', ports={'done'}}`, `requires a run function`},
		{"wrong run type", `{name='report', ports={'done'}, run=true}`, `run must be a function`},
		{"unknown key", `{name='report', ports={'done'}, run=fn, needs={'commit'}}`, `unknown key "needs"`},
		{"duplicate with wait", `{name='wait', ports={'done'}, run=fn}`, `duplicate plugin type "wait"`},
		{"duplicate with channel", `{name='post', ports={'done'}, run=fn}`, `duplicate plugin type "post"`},
		{"duplicate action", `{name='report', ports={'done'}, run=fn}, {name='report', ports={'done'}, run=fn}`, `duplicate plugin type "report"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fmt.Sprintf(`local k = require('kontora')
local function fn() end
return k.plugin {name='script',
  waits={{mode='wait', default_poll='1m', probe=fn}},
  channels={{type='post', deliver=fn}},
  actions={%s},
}`, tc.declaration)
			_, _, err := Load(t.Context(), scriptFS("action.lua", source), "action.lua", Options{})
			require.ErrorContains(t, err, tc.want)
			require.ErrorIs(t, err, ErrInvalidDescriptor)
		})
	}
}

func TestActionResultErrors(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"absent", `return`, `exactly one result`},
		{"multiple", `return {port='done'}, nil`, `exactly one result`},
		{"nil", `return nil`, `result must be a Lua table`},
		{"array", `return {'done'}`, `result must be a Lua table with string keys`},
		{"missing port", `return {summary='sent'}`, `action result requires a port`},
		{"empty port", `return {port=''}`, `action result requires a port`},
		{"unknown port", `return {port='failed'}`, `returned undeclared port "failed"`},
		{"wrong port type", `return {port=true}`, `unmarshal JSON boolean into Go string`},
		{"wrong output type", `return {port='done', output={}}`, `unmarshal JSON object into Go string`},
		{"unknown member", `return {port='done', retry_after='1m'}`, `unknown object member name "retry_after"`},
		{"null", `return {port='done', summary=k.json.null}`, `result field "summary" must not be null`},
		{"invalid UTF-8", `return {port='done', output=string.char(255)}`, `invalid UTF-8`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := loadActionScript(t, actionScript(tc.body), Options{})
			got, err := p.Action(t.Context(), ActionInput{Mode: "report"})
			require.ErrorContains(t, err, tc.want)
			require.Regexp(t, `action\.lua:\d+:`, err.Error())
			require.ErrorAs(t, err, new(*CallError))
			require.Zero(t, got)
		})
	}
}

func TestActionDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		deadline, run time.Duration
	}{
		{name: "fallback", run: time.Minute},
		{name: "earlier caller deadline", deadline: time.Second, run: time.Second},
		{name: "later caller deadline", deadline: 90 * time.Second, run: 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := httpTestTransport(func(req *http.Request) (*http.Response, error) {
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				p, _ := loadActionScript(t, actionScript(`k.http.request {url='https://example.invalid/', timeout='2m'}`),
					Options{HTTPClient: &http.Client{Transport: transport}})
				ctx := t.Context()
				if tc.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.deadline)
					defer cancel()
				}
				start := time.Now()
				got, err := p.Action(ctx, ActionInput{Mode: "report"})
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Zero(t, got)
				require.Equal(t, tc.run, time.Since(start))
			})
		})
	}
}

func actionScript(body string) string {
	return fmt.Sprintf(`local k = require('kontora')
return k.plugin {name='script', actions={{name='report', ports={'done'}, run=function(i) %s end}}}`, body)
}

func loadActionScript(t *testing.T, source string, opts Options) (*Plugin, pluginwire.Descriptor) {
	t.Helper()
	p, desc, err := Load(t.Context(), scriptFS("action.lua", source), "action.lua", opts)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	return p, desc
}
