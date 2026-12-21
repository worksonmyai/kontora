package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const reviewReportPackage = `local function check(r)
  assert(r.project == 'demo' and r.stage == 'build' and not r.files and not r.markdown)
  if r.id == 'report-a' then
    assert(r.run == 0 and r.head == 'abc' and r.external.repository == 'org/demo' and r.external.review_id == '42')
  else
    assert(r.id == 'report-b' and r.run == 1 and r.head == nil and r.external == nil)
  end
end
return k.plugin{name='demo',api_version=2,required_features={'view_controls','review_report'},permissions={'tickets.read'},
  commands={{id='refresh',label='Refresh',scope='ticket',result={{name='selected',type='string'}},
    run=function(i)
      assert(not i.args.review and not i.inspection)
      if i.review then check(i.review) end
      return {selected=i.review and i.review.id or 'none'}
    end}},
  views={{id='report',kind='workflow_evidence',label='Report',features={'view_controls','review_report'},commands={'refresh'},
    render=function(i)
      check(i.tickets[1].review)
      return {components={{type='button',command='refresh'}}}
    end}}}`

func TestPluginSequenceReviewReport(t *testing.T) {
	dir := filepath.Dir(writePackageScript(t, reviewReportPackage))
	var out bytes.Buffer
	err := TestPlugin(t.Context(), &out, dir, "../plugin/fixture/testdata/review-report.json")
	require.NoError(t, err)
	require.Equal(t, "OK: demo (7 steps)\n", out.String())
}

func TestPluginSequenceReviewScope(t *testing.T) {
	const view = `{"version":2,"grants":["tickets.read"],"steps":[{"method":"view","input":{"tickets":[{"id":"one","revision":"v1","review":{"id":"a","stage":"build","run":1,"project":"demo"}}]}}]}`
	for _, tc := range []struct{ script, data, want string }{
		{strings.Replace(reviewReportPackage, ",features={'view_controls','review_report'}", "", 1), view, "review_report"},
		{reviewReportPackage, strings.Replace(view, `"revision":"v1",`, "", 1), "revision"},
		{reviewReportPackage, strings.Replace(view, `"run":1`, `"run":1,"markdown":"private"`, 1), "markdown"},
		{reviewReportPackage, `{"version":2,"grants":["tickets.read"],"steps":[{"method":"command","input":{"request_id":"fake","ticket_id":"one","revision":"v1","review":{"id":"forged"}}}]}`, "review"},
	} {
		_, err := runPackageFixture(t, tc.script, tc.data)
		require.ErrorContains(t, err, tc.want)
	}
}

func TestPluginSchemaReviewReport(t *testing.T) {
	path := writePackageScript(t, reviewReportPackage)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "review_report")
	for _, name := range []string{"ViewTicket", "CommandInput", "CommandInput_refresh"} {
		require.Equal(t, schemaRef("ReviewReport").Ref, s.Defs[name].Properties["review"].Ref)
		require.NotContains(t, s.Defs[name].Required, "review")
	}
	require.ElementsMatch(t, []string{"id", "run", "stage", "project"}, s.Defs["ReviewReport"].Required)
	require.Len(t, s.Defs["ReviewReport"].Properties, 9)
	for _, field := range []string{"project_revision", "provider_revision", "project_path"} {
		require.Equal(t, "string", s.Defs["ReviewReport"].Properties[field].Type)
	}
	require.Equal(t, "integer", s.Defs["ViewModel"].Properties["expires_at"].Type)
	require.Equal(t, "integer", s.Defs["ReviewReport"].Properties["run"].Type)
	require.Equal(t, schemaRef("ReviewReference"), s.Defs["ReviewReport"].Properties["external"])
	require.ElementsMatch(t, []string{"repository", "review_id"}, s.Defs["ReviewReference"].Required)
	require.Equal(t, "boolean", s.Defs["ProjectInfo"].Properties["review_evidence"].Type)
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{"---@field review? Kontora.ReviewReport", "---@field external? Kontora.ReviewReference", "---@field review_id string", "---@field review_evidence boolean"} {
		require.Contains(t, out.String(), line)
	}
}
