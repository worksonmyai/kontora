package lua

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAPI2PageInput(t *testing.T) {
	const source = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, required_features={'view_queries','rich_views'},
  permissions={'tickets.read'}, views={
    {id='list',kind='page',label='List',toolbar=true,features={'rich_views'},
     query={filters={'text','project','status'},sort={'title','created_at'},page_size=1},
     render=function(input)
       assert(k.features.view_queries and k.features.rich_views and #input.tickets == 1)
       local page = input.page
       assert(page.query.text == 'release' and page.query.sort == 'title' and page.query.cursor == 'before')
       assert(page.next == 'after' and page.snapshot == 'snapshot' and page.total == 3)
       return {components={{type='code',text=input.tickets[1].title}}}
     end},
    {id='legacy',kind='page',label='Legacy',render=function(input)
       assert(input.page == nil)
       return input
     end},
  }}`
	p, d, err := loadAPI2(t, source)
	require.NoError(t, err)
	require.True(t, d.Views[0].Toolbar)
	require.Equal(t, &pluginwire.ViewQuery{Filters: []string{"text", "project", "status"}, Sort: []string{"title", "created_at"}, PageSize: 1}, d.Views[0].Query)
	require.Nil(t, d.Views[1].Query)
	input, err := json.Marshal(map[string]any{
		"tickets": []pluginwire.ViewTicket{{Title: "Release 1"}},
		"page":    pluginwire.ViewPage{Query: pluginwire.PageQuery{Text: "release", Sort: "title", Cursor: "before"}, Next: "after", Snapshot: "snapshot", Total: 3},
	})
	require.NoError(t, err)
	out, err := p.Invoke(t.Context(), "view", "list", input)
	require.NoError(t, err)
	require.JSONEq(t, `{"components":[{"type":"code","text":"Release 1"}]}`, string(out))
	out, err = p.Invoke(t.Context(), "view", "legacy", json.RawMessage(`{"tickets":[]}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"tickets":[]}`, string(out))
	for _, tc := range []struct{ from, to, want string }{
		{"'view_queries','rich_views'", "'rich_views'", "view_queries"},
		{"'view_queries','rich_views'", "'view_queries'", "rich_views"},
		{"'tickets.read'", "", "tickets.read"},
		{"kind='page'", "kind='ticket_tab'", "page"},
		{"toolbar=true", "toolbar=1", "boolean"},
		{"page_size=1", "page_size=1.5", "integer"},
		{"page_size=1", "page_size=101", "page_size"},
		{"page_size=1", "page_size=1,extra=true", "unknown key"},
		{"'created_at'", "'other'", "sort"},
		{"'project'", "false", "filters"},
	} {
		_, _, err := loadAPI2(t, strings.Replace(source, tc.from, tc.to, 1))
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.to)
		require.ErrorContains(t, err, tc.want, tc.to)
	}
}

const jobPackage = `local k = require('kontora')
local count = 0
local function scan(input)
  assert(k.features.jobs and count == 0)
  count = count + 1
  assert(not pcall(k.state.set, 'count', count))
  if input.attempt == 1 then
    assert(input.checkpoint == nil)
    return {checkpoint={branch=input.args.branch},progress='Checking'}
  end
  return {result='Checked ' .. input.checkpoint.branch}
end
return k.plugin{name='ci',api_version=2,required_features={'jobs'},permissions={'jobs.run','state.write'},
  jobs={{name='scan',step=scan}},
  commands={{id='start',label='Start',scope='board',confirmation='Start scan?',job='scan',
    fields={{name='branch',type='string'}}}}}`

func TestAPI2JobStep(t *testing.T) {
	p, d, err := loadAPI2(t, jobPackage)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.JobDescriptor{{Name: "scan"}}, d.Jobs)
	require.Equal(t, "scan", d.Commands[0].Job)
	_, err = p.Invoke(t.Context(), "command", "start", nil)
	require.ErrorContains(t, err, "unknown command callback")
	_, err = p.Invoke(t.Context(), "job", "scan", nil)
	require.ErrorContains(t, err, "JobStep")
	input := pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{"branch":"main"}`)}
	step, err := p.JobStep(t.Context(), "builds/scan", input)
	require.NoError(t, err)
	require.Equal(t, "Checking", step.Progress)
	require.JSONEq(t, `{"branch":"main"}`, string(step.Checkpoint))
	input.Attempt, input.Checkpoint = 2, step.Checkpoint
	step, err = p.JobStep(t.Context(), "scan", input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.JobStep{Result: "Checked main"}, step)
	_, err = p.JobStep(t.Context(), "other/scan", input)
	require.ErrorContains(t, err, "unknown job callback")
	for _, invalid := range []pluginwire.JobInput{
		{Args: input.Args},
		{Attempt: 1, Args: json.RawMessage(`[]`)},
		{Attempt: 2, Args: input.Args, Checkpoint: json.RawMessage(`null`)},
	} {
		_, err := p.JobStep(t.Context(), "scan", invalid)
		require.Error(t, err)
	}
}

func TestAPI2InvalidJobDeclarations(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{
		{"'jobs'", "'commands'", "required_features"},
		{"'jobs.run',", "", "jobs.run"},
		{"job='scan'", "job='scan',run=scan", "both run and job"},
		{"job='scan'", "job='scan',result={{name='job_id',type='string',sensitive=true}}", "result is reserved"},
		{"job='scan'", "job='scan',result={}", "result is reserved"},
		{"job='scan'", "job='missing'", "unknown job"},
		{"job='scan'", "job=''", "job"},
		{"job='scan'", "job=false", "job"},
		{"scope='board'", "scope='ticket'", "board"},
		{"confirmation='Start scan?',", "", "confirmation"},
		{"step=scan", "run=scan", "step function"},
		{"step=scan", "step='scan'", "step"},
		{"step=scan", "step=scan,extra=true", "unknown key"},
		{"name='scan'", "name='start'", "duplicate id"},
	} {
		_, _, err := loadAPI2(t, strings.Replace(jobPackage, tc.from, tc.to, 1))
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.to)
		require.ErrorContains(t, err, tc.want, tc.to)
	}
}

func TestAPI2InvalidJobStep(t *testing.T) {
	for _, result := range []string{
		`nil`, `{}`, `{result='ok'}, {}`, `{result='ok',checkpoint={}}`, `{result='',checkpoint={}}`,
		`{checkpoint=42}`, `{checkpoint={n=1e30}}`, `{checkpoint=k.json.null}`, `{checkpoint={},progress=1}`,
		`{result='ok',extra=true}`, `{result='<script>'}`, `{result=false}`,
	} {
		source := strings.Replace(jobPackage, "step=scan", "step=function() return "+result+" end", 1)
		p, _, err := loadAPI2(t, source)
		require.NoError(t, err)
		step, err := p.JobStep(t.Context(), "scan", pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{}`)})
		require.Error(t, err, result)
		require.Zero(t, step, result)
	}
}
