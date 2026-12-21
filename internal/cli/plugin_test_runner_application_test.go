package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginSequenceReleaseCenter(t *testing.T) {
	const dir = "../../docs/examples/plugins/release-center"
	var out bytes.Buffer
	require.NoError(t, TestPluginDir(t.Context(), &out, dir))
	require.Contains(t, out.String(), "OK: release-center")
	page, err := renderDevPackage(t.Context(), dir)
	require.NoError(t, err)
	for _, want := range []string{"2 of 3 tickets", "Project: demo", "<button disabled>Next", "<button disabled>Previous", "<td>Release UI</td>", "<button disabled>Scan readiness release-center/scan", "Release review", "Checked 1 of 2", "<pre>Ready</pre>", "<pre>Not ready</pre>"} {
		require.Contains(t, string(page), want)
	}
	for _, private := range []string{"first_ready", "/checks/", "board-1", "next-page", "fixture-scan-1"} {
		require.NotContains(t, string(page), private)
	}
}

const fixturePagePackage = `return k.plugin{name='demo',api_version=2,required_features={'view_queries','jobs'},
 permissions={'tickets.read','jobs.run'},
 jobs={{name='check',step=function() error('must not run on launch') end}},
 commands={{id='start',label='Start',scope='board',confirmation='Check?',job='check'}},
 views={{id='list',kind='page',label='List',commands={'start'},query={page_size=1,filters={'text'},sort={'title'}},
 render=function(i)
  assert(i.page.query.sort == 'title' and i.page.query.text == 'release')
  return {components={{type='button',command='start'}}}
 end}}}`

func TestPluginSequencePageInspection(t *testing.T) {
	const page = `{"query":{"text":"release","sort":"title"},"snapshot":"abc","total":1}`
	const view = `{"method":"view","input":{"tickets":[{"id":"demo-1"}],"page":{"query":{"text":" Release "},"snapshot":"abc","total":1}}}`
	const command = `{"method":"command","input":{"confirmed":true,"request_id":"r1","inspection":{"view":"demo/list","page":` + page + `,"control":{"type":"button","command":"demo/start"}}}`
	const prefix = `{"version":2,"grants":["tickets.read","jobs.run"],"steps":[`
	const refused = `,"error":{"contains":"inspected view control"}}`
	steps := []string{view}
	for _, old := range []string{strings.Replace(command, "abc", "stale", 1), strings.Replace(command, "release", "other", 1), strings.Replace(command, `"page":`+page+`,`, "", 1)} {
		steps = append(steps, old+refused)
	}
	steps = append(steps, command+`,"result":{"job_id":"fixture-r1"}}`)
	_, err := runPackageFixture(t, fixturePagePackage, prefix+strings.Join(steps, ",")+`]}`)
	require.NoError(t, err)
	for _, tc := range []struct{ from, to, want string }{
		{`"text"`, `"status"`, "view filter"},
		{`"query":{`, `"query":{"sort":"created_at",`, "view sort"},
		{view, `{"method":"view"}`, "requires a page"},
		{view, `{"method":"view","input":{"tickets":[{"id":"a"},{"id":"b"}],"page":{"query":{},"snapshot":"abc","total":2}}}`, "page_size"},
		{`"confirmed":true`, `"confirmed":false`, "confirmation"},
		{`,"jobs.run"`, ``, "requires jobs.run"},
	} {
		data := strings.Replace(prefix+view+`,`+command+`}]}`, tc.from, tc.to, 1)
		_, err := runPackageFixture(t, fixturePagePackage, data)
		require.ErrorContains(t, err, tc.want)
	}
}

func TestPluginSequenceJobLauncherArgs(t *testing.T) {
	const launcher = `{id='start',label='Start',scope='board',confirmation='Check?',job='check',
 fields={{name='repo',type='string',required=true},{name='branch',type='string',default='main'}}}`
	const script = `return k.plugin{name='demo',api_version=2,required_features={'jobs'},permissions={'jobs.run'},
 jobs={{name='check',step=function(i) return {result=i.args.repo .. ':' .. i.args.branch} end}},
 commands={` + launcher + `}}`
	const fixture = `{"version":2,"grants":["jobs.run"],"steps":[{"method":"job","id":"demo/check",
 "input":{"attempt":1,"args":{"repo":"demo"}},"result":{"result":"demo:main"}}]}`
	_, err := runPackageFixture(t, script, fixture)
	require.NoError(t, err)
	for _, tc := range []struct{ args, want string }{
		{`{}`, "repo is required"},
		{`{"repo":false}`, "job args for launcher"},
		{`{"repo":"demo","extra":1}`, "unknown with field"},
	} {
		_, err := runPackageFixture(t, script, strings.Replace(fixture, `{"repo":"demo"}`, tc.args, 1))
		require.ErrorContains(t, err, tc.want)
	}
	_, err = runPackageFixture(t, strings.Replace(script, launcher, "", 1), fixture)
	require.ErrorContains(t, err, "no launcher")

	other := strings.NewReplacer("'start'", "'other'", "'main'", "'next'").Replace(launcher)
	shared := strings.Replace(script, launcher, other+","+launcher, 1)
	_, err = runPackageFixture(t, shared, fixture)
	require.ErrorContains(t, err, "conflicting launcher defaults")
	_, err = runPackageFixture(t, shared, strings.Replace(fixture, `"repo":"demo"`, `"repo":"demo","branch":"main"`, 1))
	require.NoError(t, err)
	_, err = runPackageFixture(t, strings.Replace(shared, "'repo'", "'project'", 1), fixture)
	require.NoError(t, err)
}

func TestPluginDevSamplePage(t *testing.T) {
	dir := filepath.Dir(writePackageScript(t, `return k.plugin{name='demo',api_version=2,required_features={'view_queries','rich_views'},
 permissions={'tickets.read'},views={{id='list',kind='page',label='List',features={'rich_views'},query={page_size=2,sort={'title'}},
 render=function(i)
  assert(i.page.total == 1 and i.page.query.sort == 'title')
  return {components={{type='tabs',children={{type='tab',label='Review',children={
   {type='code',text='first\nsecond'}
  }}}},
   {type='timeline',children={{type='event',label='Changes',children={
    {type='diff',lines={{kind='remove',text='old'},{kind='add',text='new & improved'}}}
   }}}}
  }}
 end}}}`))
	page, err := renderDevPackage(t.Context(), dir)
	require.NoError(t, err)
	for _, want := range []string{"Sample board", "1 of 1 tickets", "Review", "<pre><code>first\nsecond</code></pre>", "<ol><li>", "Changes", "- old\n+ new &amp; improved"} {
		require.Contains(t, string(page), want)
	}
}
