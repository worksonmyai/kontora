package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/configload"
)

func writePackageScript(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.lua")
	require.NoError(t, os.WriteFile(path, []byte("local k = require('kontora')\n"+script), 0o600))
	return path
}

func runPackageFixture(t *testing.T, script, data string) (string, error) {
	t.Helper()
	dir := filepath.Dir(writePackageScript(t, script))
	file := filepath.Join(t.TempDir(), "steps.json")
	require.NoError(t, os.WriteFile(file, []byte(data), 0o600))
	var out bytes.Buffer
	err := TestPlugin(t.Context(), &out, dir, file)
	return out.String(), err
}

func TestPluginSequenceExample(t *testing.T) {
	var out bytes.Buffer
	err := TestPlugin(t.Context(), &out, "../../docs/examples/plugins/forge-ci", "../plugin/fixture/testdata/forge-ci.json")
	require.NoError(t, err)
	require.Equal(t, "OK: forge-ci (2 steps)\n", out.String())
}

func TestDocumentedPluginPackages(t *testing.T) {
	writeBlock := func(t *testing.T, dir, text, filename, lang string) string {
		t.Helper()
		_, rest, ok := strings.Cut(text, "`"+filename+"`")
		require.True(t, ok, "missing file %s", filename)
		_, rest, ok = strings.Cut(rest, "```"+lang+"\n")
		require.True(t, ok, "missing %s example for %s", lang, filename)
		code, _, ok := strings.Cut(rest, "\n```")
		require.True(t, ok, "unterminated %s", filename)
		path := filepath.Join(dir, filename)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(code), 0o600))
		return path
	}
	t.Run("triage ticket fields", func(t *testing.T) {
		dir, err := filepath.Abs("../../docs/examples/plugins/triage")
		require.NoError(t, err)
		var out bytes.Buffer
		require.NoError(t, TestPluginDir(t.Context(), &out, dir))
		require.Equal(t, "tests/denied.json: OK: triage (1 steps)\ntests/next.json: OK: triage (2 steps)\n", out.String())

		data, err := os.ReadFile("../../docs/configuration.md")
		require.NoError(t, err)
		text := strings.Replace(string(data), "/absolute/path/to/triage", fmt.Sprintf("%q", dir), 1)
		cfg := writeBlock(t, t.TempDir(), text, "triage.yaml", "yaml")
		graph, _, err := simulationGraph(WorkflowSimulationOptions{Config: cfg, Pipeline: "assess-issue"})
		require.NoError(t, err)
		require.Equal(t, "triage/priority", graph.TicketFields["urgency"])
		schema := graph.FieldSchemas["urgency"]
		require.ElementsMatch(t, []string{"low", "normal", "high", "urgent"}, schema.Enum)
		require.True(t, schema.Filterable)
		require.True(t, schema.Sortable)
	})
	t.Run("shared records", func(t *testing.T) {
		for _, tc := range []struct{ dir, want string }{
			{"tracker", "tests/denied.json: OK: issue-tracker (1 steps)\ntests/publish.json: OK: issue-tracker (2 steps)\n"},
			{"triage-reader", "tests/denied.json: OK: triage-reader (1 steps)\ntests/next.json: OK: triage-reader (2 steps)\n"},
		} {
			var out bytes.Buffer
			require.NoError(t, TestPluginDir(t.Context(), &out, "../../docs/examples/plugins/"+tc.dir))
			require.Equal(t, tc.want, out.String())
		}
		examples, err := filepath.Abs("../../docs/examples/plugins")
		require.NoError(t, err)
		data, err := os.ReadFile("../../docs/configuration.md")
		require.NoError(t, err)
		text := strings.ReplaceAll(string(data), "/absolute/path/to", examples)
		path := writeBlock(t, t.TempDir(), text, "reader", "yaml")
		plugins, err := os.ReadFile(path)
		require.NoError(t, err)
		_, err = configload.LoadReader(strings.NewReader("agents: {claude: {binary: claude}}\n" + string(plugins)))
		require.NoError(t, err)
	})
	t.Run("pinned release slots", func(t *testing.T) {
		const dir = "../../docs/examples/plugins/release-slots"
		var out bytes.Buffer
		require.NoError(t, TestPluginDir(t.Context(), &out, dir))
		require.Equal(t, "tests/reserve.json: OK: release-slots (4 steps)\n", out.String())
		page, err := renderDevPackage(t.Context(), dir)
		require.NoError(t, err)
		require.Contains(t, string(page), "Reserve west")
	})
	t.Run("command and view", func(t *testing.T) {
		data, err := os.ReadFile("../../docs/plugin-development.md")
		require.NoError(t, err)
		dir := t.TempDir()
		entry := writeBlock(t, dir, string(data), "flags/plugin.lua", "lua")
		fixture := writeBlock(t, dir, string(data), "flags/tests/panel.json", "json")
		var out bytes.Buffer
		require.NoError(t, TestPlugin(t.Context(), &out, filepath.Dir(entry), fixture))
		require.Equal(t, "OK: flags (2 steps)\n", out.String())
	})
	t.Run("workflow action", func(t *testing.T) {
		var skill, out bytes.Buffer
		require.NoError(t, Skills(&skill, []string{"show", "plugins", "Test a workflow action"}))
		dir := t.TempDir()
		pkg := writeBlock(t, dir, skill.String(), "report.lua", "lua")
		fixture := writeBlock(t, dir, skill.String(), "steps.json", "json")
		require.NoError(t, TestPlugin(t.Context(), &out, pkg, fixture))
		require.Equal(t, "OK: report (3 steps)\n", out.String())

		text := strings.ReplaceAll(skill.String(), "/absolute/path/to/report.lua", pkg)
		cfg := writeBlock(t, dir, text, "config.yaml", "yaml")
		opts := WorkflowSimulationOptions{Config: cfg, Pipeline: "plan-review", Preflight: true}
		require.NoError(t, WorkflowSimulate(&out, opts))
		opts.Preflight, opts.Scenario = false, writeBlock(t, dir, text, "scenario.json", "json")
		out.Reset()
		require.NoError(t, WorkflowSimulate(&out, opts))
		require.Contains(t, out.String(), `Inputs at "check-plan": previous.outputs (producer "draft"`)
		require.Contains(t, out.String(), "Final: review (end, status=human_review)")

		require.NoError(t, os.WriteFile(opts.Scenario, []byte(`[{"node":"draft"}]`), 0o600))
		out.Reset()
		require.NoError(t, WorkflowSimulate(&out, opts))
		require.Contains(t, out.String(), "Final: check-plan (paused, status=paused): previous.outputs")
	})
}

func TestPluginSequence(t *testing.T) {
	t.Setenv("TOKEN", "live-secret")
	t.Setenv("LIVE", "live-env")
	const script = `
local loaded = os.time()
return k.plugin{name='ci', api_version=2,
  settings={{name='repo',type='string',required=true}},
  permissions={'state.read','state.write','tickets.read','credential:TOKEN','env:LIVE','http:https://ci.invalid','exec:/fixture'},
  commands={{id='refresh',label='Refresh',scope='ticket',confirmation='Refresh?',
    fields={{name='branch',type='string',default='main'}},result={{name='status',type='string',required=true}},
    run=function(i)
      assert(i.plugin.settings.repo == 'demo' and i.args.branch == 'main' and i.request_id == 'r1')
      assert(i.ticket_id == 'a' and i.source == 'primary' and i.revision == 'v1')
      assert(os.getenv('LIVE') == nil and k.credentials.get('TOKEN') == 'fake')
      assert(k.tickets.get('a').title == 'Test')
      assert(k.exec{cmd={'/fixture'}}.stdout == 'ok')
      local response = k.http.request{url='https://ci.invalid/checks',headers={Authorization=k.credentials.get('TOKEN')}}
      k.state.update('n', function(n) return n+1 end)
      k.state.set('status',response.body)
      k.state.delete('old')
      return {status=response.body}
    end}},
  views={{id='panel',label='Panel',kind='ticket_panel',commands={'refresh'},render=function(i)
    assert(i.tickets[1].source == 'primary' and i.tickets[1].id == 'a')
    assert(not pcall(k.state.set,'n',100))
    assert(not pcall(k.credentials.get,'TOKEN'))
    assert(not pcall(k.http.request,{url='https://ci.invalid/checks'}))
    assert(not pcall(k.exec,{cmd={'/fixture'}}))
    return {components={{type='badge',ticket='a',text=k.state.get('status')},{type='button',command='refresh'}}}
  end}},
  hooks={{id='guard',event='stage_start',on_failure='pause',run=function(i)
    assert(i.stage == 'build' and i.event == 'stage_start' and i.id == 'ci/guard')
    return false
  end}},
  schedules={{id='poll',schedule='5m',run=function(i)
    assert(i.id == 'ci/poll' and i.scheduled_for == '2025-01-01T00:05:00Z' and i.request_id:match('^schedule%-'))
    assert(os.clock() == 300 and os.time() == loaded and os.time() == 1735689900)
    assert(os.date('%H:%M') == '00:05' and os.date('!%H:%M',0) == '00:00')
    assert(os.time{year=1970,month=1,day=1,hour=0} == 0)
    k.state.set('status','done')
  end}},
  actions={{name='start',ports={'done'},run=function() return {port='done'} end}},
  waits={{mode='checks',ports={'done'},default_poll='30s',probe=function() return {port=k.state.get('status')} end}}
}`
	const data = `{
  "version":2,"clock":"2025-01-01T00:00:00Z","plugin_with":{"repo":"demo"},
  "state":{"n":2,"old":null},"env":{"TOKEN":"fake"},
  "grants":["state.read","state.write","tickets.read","credential:TOKEN","env:LIVE","http:https://ci.invalid","exec:/fixture"],
  "steps":[
    {"method":"action","result":{"port":"done"},"state":{"old":null}},
    {"method":"command","id":"refresh","input":{"request_id":"r1","ticket_id":"a","revision":"v1","confirmed":true},
     "expect":[
       {"op":"tickets.get","request":{"id":"a"},"result":{"title":"Test"}},
       {"op":"exec","request":{"cmd":["/fixture"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0},"result":{"code":0,"stdout":"ok","stderr":""}},
       {"op":"http.request","request":{"url":"https://ci.invalid/checks","method":"GET","host":"ci.invalid","headers":{"Authorization":["fake"]},"body":""},"result":{"status":200,"headers":{},"body":"failed"}}
     ],"result":{"status":"failed"},"state":{"n":3,"status":"failed"},"absent":["old"]},
    {"method":"view","id":"ci/panel","input":{"tickets":[{"id":"a"}]},"state":{"n":3},
     "result":{"components":[{"type":"badge","text":"failed","ticket":"a"},{"type":"button","command":"ci/refresh"}]}},
    {"method":"hook","input":{"stage":"build"},"error":{"contains":"plugin refused"}},
    {"method":"schedule","advance":"5m","result":null,"state":{"status":"done"}},
    {"method":"probe","result":{"port":"done"}}
  ]
}`
	out, err := runPackageFixture(t, script, data)
	require.NoError(t, err)
	require.Equal(t, "OK: ci (6 steps)\n", out)
}

func TestPluginSequenceHookDecision(t *testing.T) {
	for _, policy := range []string{"pause", "warn"} {
		t.Run(policy, func(t *testing.T) {
			const script = `return k.plugin{name='ci',api_version=2,hooks={{id='policy',event='stage_start',on_failure='%s',
 run=function(i) return k.json.decode(i.stage).allowed end}}}`
			const data = `{"version":2,"steps":[
 {"method":"hook","input":{"stage":"{\"allowed\":null}"},"error":{"contains":"plugin hook must return nil or a boolean"}},
 {"method":"hook","input":{"stage":"{}"},"result":null},
 {"method":"hook","input":{"stage":"{\"allowed\":true}"},"result":true},
 {"method":"hook","input":{"stage":"{\"allowed\":false}"},"error":{"contains":"plugin refused"}}]}`
			_, err := runPackageFixture(t, fmt.Sprintf(script, policy), data)
			require.NoError(t, err)
		})
	}
}

func TestPluginSequenceDelivery(t *testing.T) {
	const script = `return k.plugin{name='ci',api_version=2,permissions={'state.read','state.write'},
  subscriptions={{id='index',event='ticket_created',durable=true,handle=function(i)
    assert(i.event.id == 'evt' and i.event.kind == 'ticket_created' and i.event.at == '1970-01-01T00:00:00Z')
    if i.attempt == 1 then
      k.state.set('id', i.event.id)
      error(k.retry_after('5s','retry later'))
    end
    assert(i.attempt == 2 and k.state.get('id') == i.event.id and os.time() == 5)
    k.state.set('processed',true)
  end}}}`
	const data = `{"version":2,"grants":["state.read","state.write"],"steps":[
    {"method":"subscription","id":"index","input":{"id":"evt","ticket_id":"a"},
     "error":{"contains":"retry later","retry_after":"5s","permanent":false},"state":{"id":"evt"}},
    {"method":"retry","id":"index","advance":"%s","state":{"processed":true}}
  ]}`
	out, err := runPackageFixture(t, script, fmt.Sprintf(data, "5s"))
	require.NoError(t, err)
	require.Equal(t, "OK: ci (2 steps)\n", out)
	out, err = runPackageFixture(t, script, fmt.Sprintf(data, "4s"))
	require.ErrorContains(t, err, "no matching delivery due")
	require.Empty(t, out)
}

func TestPluginSequenceViewEvidence(t *testing.T) {
	const script = `return k.plugin{name='ci',api_version=2,permissions={'tickets.read','workflows.read'},
  views={{id='panel',kind='ticket_panel',label='Panel',render=function(i)
    local g = i.tickets[1].graph_execution
    assert(g.wait.id=='current' and g.transitions[1].port=='pass')
    return {components={{type='text',text='approved'}}}
  end}}}`
	for _, tc := range []struct{ name, graph, hidden string }{
		{"public", `{"wait":{"id":"current"},"transitions":[{"port":"pass"}]}`, ""},
		{"consumer snapshot", `{"wait":{"frozen_bindings":{"ci":{"data":"{}"}}}}`, "frozen_bindings"},
		{"producer result", `{"transitions":[{"plugin_result":{"data":"{}"}}]}`, "plugin_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runPackageFixture(t, script, `{"version":2,"grants":["tickets.read","workflows.read"],"steps":[
				{"method":"view","input":{"tickets":[{"id":"ci-1","graph_execution":`+tc.graph+`}]}}]}`)
			if tc.hidden == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.hidden)
			}
		})
	}
}

func TestPluginSequenceFailures(t *testing.T) {
	const script = `return k.plugin{name='ci',api_version=2,permissions={'state.write','tickets.read'},
  doctor=function() pcall(k.tickets.get,'secret'); return {} end,
  commands={{id='run',label='Run',scope='board',run=function() k.state.set('k',3); return {bad='secret'} end}},
  views={{id='page',kind='page',label='Page',render=function() return {components={{type='text',text='<script>'}}} end}},
  subscriptions={{id='index',event='note_added',durable=true,handle=function() error(k.permanent('not retryable')) end}}
}`
	for _, tc := range []struct{ name, grants, steps, want string }{
		{"denied", `[]`, `{"method":"command","input":{"request_id":"r"},"error":{"contains":"permission denied"},"absent":["k"]}`, ""},
		{"invalid command output", `["state.write"]`, `{"method":"command","input":{"request_id":"r"},"error":{"contains":"invalid result"}}`, ""},
		{"invalid view", `[]`, `{"method":"view","error":{"contains":"markup"}}`, ""},
		{"unmatched host", `["tickets.read"]`, `{"method":"doctor"}`, "unexpected tickets.get"},
		{"unused host", `[]`, `{"method":"doctor","expect":[{"op":"tickets.get","request":{"id":"a"},"result":{}}]}`, "not used"},
		{"bad args", `[]`, `{"method":"command","input":{"request_id":"r","args":{"wrong":2}}}`, "command args"},
		{"missing key", `[]`, `{"method":"doctor","state":{"k":null}}`, "did not match"},
		{"wrong result", `[]`, `{"method":"doctor","result":{"wrong":"secret"}}`, "result did not match"},
		{"wrong method", `[]`, `{"method":"unknown"}`, "unknown fixture method"},
		{"permanent", `[]`, `{"method":"subscription","input":{"id":"evt"},"error":{"contains":"not retryable","permanent":true}},{"method":"retry","advance":"1h"}`, "no matching delivery due"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runPackageFixture(t, script, `{"version":2,"grants":`+tc.grants+`,"steps":[`+tc.steps+`]}`)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "fixture step")
			require.NotContains(t, err.Error(), "secret")
			require.Empty(t, out)
		})
	}
}
