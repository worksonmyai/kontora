package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const applicationDeclarations = `return k.plugin{
 name='demo',api_version=2,required_features={'jobs','view_queries','rich_views'},permissions={'tickets.read','jobs.run'},
 jobs={{name='scan',step=function() error('must not step') end}},
 commands={{id='start',label='Scan',scope='board',confirmation='Start?',job='scan',fields={{name='branch',type='string',required=true}}},
           {id='refresh',label='Refresh',scope='board',run=function() error('must not run') end}},
 views={{id='releases',kind='page',label='Releases',toolbar=true,features={'rich_views'},
         query={filters={'text','project'},sort={'title','created_at'},page_size=50},render=function() error('must not render') end}}
}`

func TestPluginSchemaApplication(t *testing.T) {
	path := writePackageScript(t, applicationDeclarations)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Subset(t, s.Features, []string{"jobs", "view_queries", "rich_views"})
	require.True(t, s.Descriptor.Views[0].Toolbar)
	require.Equal(t, 50, s.Descriptor.Views[0].Query.PageSize)
	defs := s.Defs
	query := defs["ViewQuery"].Properties
	require.Equal(t, pluginwire.MaxViewPageSize, *query["page_size"].Max)
	require.Equal(t, 1, *query["page_size"].Min)
	require.True(t, query["filters"].UniqueItems)
	require.True(t, query["sort"].UniqueItems)
	require.NoError(t, (pluginwire.ViewQuery{Filters: query["filters"].Items.Enum, Sort: query["sort"].Items.Enum, PageSize: 1}).Validate())
	require.Equal(t, schemaRef("ViewPage"), defs["ViewInput"].Properties["page"])
	require.NotContains(t, defs["ViewModel"].Properties, "page")
	require.Equal(t, []string{"context", "add", "remove"}, defs["DiffLine"].Properties["kind"].Enum)
	require.Subset(t, defs["Component"].Properties["type"].Enum, []string{"section", "tabs", "tab", "timeline", "event", "code", "diff"})
	require.Equal(t, schemaRef("DiffLine"), defs["Component"].Properties["lines"].Items)
	require.Equal(t, []*pluginType{{Required: []string{"checkpoint"}}, {Required: []string{"result"}}}, defs["JobStep"].OneOf)
	require.Equal(t, schemaRef("CommandArgs_start"), defs["JobInput_scan"].Properties["args"])
	require.Equal(t, []string{"scan"}, defs["CommandDescriptor_start"].Properties["job"].Enum)
	require.Subset(t, defs["CommandDescriptor_start"].Required, []string{"job", "confirmation"})
	require.NotContains(t, defs["CommandDescriptor_start"].Properties, "run")
	require.NotContains(t, defs["CommandDescriptor_refresh"].Properties, "job")
	require.Contains(t, defs["CommandDescriptor_refresh"].Required, "run")
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, field := range []string{
		`jobs? Kontora.JobDescriptor_scan[]`, `step fun(input: Kontora.JobInput_scan): Kontora.JobStep`,
		`args Kontora.CommandArgs_start`, `checkpoint? table`, `job "scan"`, `run fun(input: Kontora.CommandInput_refresh)`,
		`query? Kontora.ViewQuery`, `page? Kontora.ViewPage`, `toolbar? boolean`, `lines? Kontora.DiffLine[]`,
		`kind "context"|"add"|"remove"`, `filters? ("text"|"project"|"status")[]`, `sort? ("title"|"created_at")[]`,
	} {
		require.Contains(t, out.String(), "---@field "+field)
	}
}

func TestPluginSchemaSharedJob(t *testing.T) {
	s := newPluginSchema()
	s.addPackage(pluginwire.Descriptor{
		Jobs: []pluginwire.JobDescriptor{{Name: "scan"}},
		Commands: []pluginwire.CommandDescriptor{
			{ID: "start", Job: "scan", Scope: "board", Confirmation: "Start?"},
			{ID: "retry", Job: "scan", Scope: "board", Confirmation: "Retry?"},
		},
	})
	args := s.Defs["JobInput_scan"].Properties["args"]
	require.Equal(t, []*pluginType{schemaRef("CommandArgs_start"), schemaRef("CommandArgs_retry")}, args.AnyOf)
	require.Equal(t, "Kontora.CommandArgs_start|Kontora.CommandArgs_retry", args.luaType())
}

func TestPluginLintAndDiffApplication(t *testing.T) {
	original := writePackageScript(t, applicationDeclarations)
	var out bytes.Buffer
	require.NoError(t, LintPlugin(t.Context(), &out, original))
	for _, tc := range []struct{ old, next, want string }{
		{"'jobs',", "", "required_features"}, {",'jobs.run'", "", "jobs.run"},
		{"'view_queries',", "", "view_queries"}, {"'tickets.read',", "", "tickets.read"},
		{",'rich_views'", "", "rich_views"}, {"page_size=50", "page_size=101", "page_size"},
		{"job='scan'", "job='other'", "unknown job"}, {"scope='board'", "scope='ticket'", "board"},
		{"confirmation='Start?',", "", "confirmation"}, {"job='scan'", "job='scan',run=function() end", "run"},
	} {
		bad := writePackageScript(t, strings.Replace(applicationDeclarations, tc.old, tc.next, 1))
		require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), tc.want, tc.old)
	}
	for _, tc := range []struct{ old, next, want string }{
		{"'scan'", "'verify'", `removed jobs["scan"]`},
		{"'scan'", "'verify'", `changed commands["start"].job`},
		{"'text',", "", `removed views["releases"].query.filters["text"]`},
		{"page_size=50", "page_size=10", `changed views["releases"].query.page_size`},
		{"toolbar=true", "toolbar=false", `changed views["releases"].toolbar`},
	} {
		out.Reset()
		next := writePackageScript(t, strings.ReplaceAll(applicationDeclarations, tc.old, tc.next))
		require.ErrorContains(t, DiffPlugins(t.Context(), &out, original, next), "incompatible")
		require.Contains(t, out.String(), "incompatible: "+tc.want)
	}
}
