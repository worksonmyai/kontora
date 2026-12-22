package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const topicPackage = `
return k.plugin{name='ci',api_version=2,required_features={'plugin_events'},
  permissions={'events.publish:build','events.subscribe:build','state.write','workflows.release'},
  topics={build={version=2,fields={{name='commit',type='string',required=true},{name='attempt',type='int',default=1}}}},
  commands={{id='publish',scope='board',label='Publish',result={{name='id',type='string',required=true}},run=function(i)
    local ok, res = pcall(k.events.emit,{topic='build',request_id=i.request_id,data={commit='abc'}})
    if not ok then return {id=res.code} end
    return {id=res.event_id}
  end}},
  subscriptions={
    {id='refresh',topic='build',durable=true,handle=function(i)
      assert(i.event.id == 'evt' and i.event.kind == 'build' and i.event.version == 2)
      assert(i.event.data.commit == 'abc' and i.event.data.attempt == 1)
      local ok, err = pcall(k.events.emit,{topic='build',request_id='loop',data=i.event.data})
      assert(not ok and err.code == 'denied')
      ok, err = pcall(k.workflows.release,{id='a',source='primary',revision='rev',request_id='release',
        execution_id='ex',wait_id='w',port='pass',reason='Received a notification'})
      assert(not ok and err.code == 'denied')
      if i.attempt == 1 then error(k.retry_after('5s','retry later')) end
      k.state.set('commit', i.event.data.commit)
    end},
    {id='observe',event='stage_completed',handle=function(i)
      assert(i.event.kind == 'stage_completed' and not i.event.data and not i.event.version)
    end}
  }}`

func TestPluginSequenceEmit(t *testing.T) {
	const data = `{"version":2,"grants":["events.publish:build"],"steps":[
  {"method":"command","input":{"request_id":"ci-1"},"expect":[{"op":"events.emit",
    "request":{"topic":"build","request_id":"ci-1","data":{"commit":"abc","attempt":1}},
    "result":{"event_id":"evt"}}],"result":{"id":"evt"}},
  {"method":"command","input":{"request_id":"ci-2"},"expect":[{"op":"events.emit",
    "request":{"topic":"build","request_id":"ci-2","data":{"commit":"abc","attempt":1}},
    "error":{"code":"conflict","message":"ID already used"}}],"result":{"id":"conflict"}}]}`
	out, err := runPackageFixture(t, topicPackage, data)
	require.NoError(t, err)
	require.Equal(t, "OK: ci (2 steps)\n", out)
	_, err = runPackageFixture(t, topicPackage, strings.Replace(data, `"abc"`, `"private"`, 1))
	require.ErrorContains(t, err, "fixture expectation 1 (events.emit): request did not match")
	require.NotContains(t, err.Error(), "private")
	_, err = runPackageFixture(t, topicPackage, `{"version":2,"steps":[
  {"method":"command","input":{"request_id":"ci-1"},"result":{"id":"denied"}}]}`)
	require.NoError(t, err)
}

func TestDocumentedForgeTopicReceiver(t *testing.T) {
	doc, err := os.ReadFile("../../docs/plugin-fixture-operations.md")
	require.NoError(t, err)
	_, section, ok := strings.Cut(string(doc), "### Test a topic receiver\n")
	require.True(t, ok)
	_, block, ok := strings.Cut(section, "```json\n")
	require.True(t, ok)
	fixture, _, ok := strings.Cut(block, "\n```")
	require.True(t, ok)
	path := filepath.Join(t.TempDir(), "notify.json")
	require.NoError(t, os.WriteFile(path, []byte(fixture), 0o600))
	var out bytes.Buffer
	require.NoError(t, TestPlugin(t.Context(), &out, "../../docs/examples/plugins/forge-ci", path))
	require.Equal(t, "OK: forge-ci (1 steps)\n", out.String())
}

func TestPluginSequenceTopic(t *testing.T) {
	out, err := runPackageFixture(t, topicPackage, `{"version":2,"grants":["events.subscribe:build","events.publish:build","state.write","workflows.release"],"steps":[
  {"method":"subscription","id":"refresh","input":{"id":"evt","data":{"commit":"abc"}},
    "error":{"contains":"retry later","retry_after":"5s"},"absent":["commit"]},
  {"method":"retry","id":"refresh","advance":"5s","state":{"commit":"abc"}},
  {"method":"subscription","id":"observe","input":{"id":"legacy"}}]}`)
	require.NoError(t, err)
	require.Equal(t, "OK: ci (3 steps)\n", out)
	for _, tc := range []struct{ name, id, fields, want string }{
		{"wrong kind", "refresh", `,"kind":"other","data":{"commit":"abc"}`, "matching kind"},
		{"wrong version", "refresh", `,"version":1,"data":{"commit":"abc"}`, "input.version"},
		{"missing data", "refresh", "", "input.data"},
		{"invalid data", "refresh", `,"data":{"commit":1}`, "input.data"},
		{"lifecycle data", "observe", `,"data":{}`, "require a topic subscription"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"version":2,"grants":["events.subscribe:build"],"steps":[
  {"method":"subscription","id":%q,"input":{"id":"evt"%s}}]}`, tc.id, tc.fields)
			_, err := runPackageFixture(t, topicPackage, data)
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err = runPackageFixture(t, topicPackage, `{"version":2,"steps":[
  {"method":"subscription","id":"refresh","input":{"id":"evt","data":{"commit":"abc"}}}]}`)
	require.ErrorContains(t, err, "requires events.subscribe:build")
}

func TestPluginSchemaTopics(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", "", false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "plugin_events")
	call := s.Host["events.emit"]
	require.Equal(t, "events.publish:TOPIC", call.Permission)
	require.True(t, call.Mutation)
	require.Equal(t, schemaRef("EmitRequest"), call.Request)
	require.Equal(t, schemaRef("EventAcceptance"), call.Response)
	require.ElementsMatch(t, []string{"topic", "request_id", "data"}, s.Defs["EmitRequest"].Required)
	require.Equal(t, "object", s.Defs["EmitRequest"].Properties["data"].Type)
	require.Equal(t, []string{"event_id"}, s.Defs["EventAcceptance"].Required)
	topics := s.Defs["Descriptor"].Properties["topics"]
	require.Equal(t, "#/$defs/Contract", topics.Additional.(map[string]any)["$ref"])
	sub := s.Defs["SubscriptionDescriptor"]
	require.NotContains(t, sub.Required, "event")
	require.Equal(t, topics.PropertyNames, sub.Properties["topic"])
	require.Len(t, sub.OneOf, 2)
	require.Equal(t, []string{"topic", "durable"}, sub.OneOf[1].Required)
	require.NotContains(t, s.Defs["LifecycleEvent"].Properties, "data")
	require.NotContains(t, s.Defs["OnEvent"].Properties, "version")

	path := writePackageScript(t, topicPackage)
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var pkg pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &pkg))
	require.Equal(t, 2, pkg.Descriptor.Topics["build"].Version)
	require.Equal(t, schemaRef("TopicData_build"), pkg.Defs["EmitRequest_build"].Properties["data"])
	require.Equal(t, []string{"commit"}, pkg.Defs["TopicData_build"].Required)
	require.Equal(t, schemaRef("TopicEvent_build"), pkg.Defs["SubscriptionInput_refresh"].Properties["event"])
	require.Equal(t, 2, pkg.Defs["TopicEvent_build"].Properties["version"].Const)
	require.Contains(t, pkg.Defs["TopicEvent_build"].Required, "data")
	require.Equal(t, schemaRef("LifecycleEvent"), pkg.Defs["SubscriptionInput_observe"].Properties["event"])
	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, line := range []string{
		"---@field plugin_events boolean", "---@field topics? table<string,Kontora.Contract>",
		"---@field emit fun(options: Kontora.EmitRequest_build): Kontora.EventAcceptance",
		"---@field event_id string", `---@field topic "build"`, "---@field durable true",
		"---@field handle fun(input: Kontora.SubscriptionInput_refresh)",
		"---@field event Kontora.TopicEvent_build", `---@field kind "build"`, "---@field version 2",
		"---@field data Kontora.TopicData_build", "---@field commit string", "---@field attempt? integer",
	} {
		require.Contains(t, out.String(), line)
	}
}

func TestPluginSchemaPublishableTopics(t *testing.T) {
	path := writePackageScript(t, `local c = {version=1,fields={{name='commit',type='string'}}}
return k.plugin{name='ci',api_version=2,topics={start=c,finish=c,build=c},
  permissions={'events.publish:start','events.subscribe:build','events.publish:finish'},
  subscriptions={{id='refresh',topic='build',durable=true,handle=function() end}}}`)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	require.Contains(t, out.String(), "---@field emit fun(options: Kontora.EmitRequest_finish|Kontora.EmitRequest_start): Kontora.EventAcceptance")
	require.NotContains(t, out.String(), "Kontora.EmitRequest_build")
	require.Contains(t, out.String(), "---@field event Kontora.TopicEvent_build")
}

func TestPluginLintAndDiffTopics(t *testing.T) {
	path := writePackageScript(t, topicPackage)
	var out bytes.Buffer
	require.NoError(t, LintPlugin(t.Context(), &out, path))
	require.Contains(t, out.String(), "event routes and webhooks")
	bad := writePackageScript(t, strings.Replace(topicPackage, "durable=true", "durable=false", 1))
	require.ErrorContains(t, LintPlugin(t.Context(), &out, bad), "durable")
	const recordPackage = `local k = require('kontora')
return k.plugin{name='tracker',api_version=2,required_features={'collections'},permissions={'records.read:issues','records.write:issues'},
  collections={{id='issues',version=1,fields={{name='title',type='string'}}}}}`
	for _, tc := range []struct{ name, old, next, want string }{
		{"documentation", "name='commit'", "name='commit',doc='SHA'", "No declaration changes"},
		{"version", "version=2,fields", "version=3,fields", `incompatible: changed topics["build"]`},
		{"optional field", "fields={{", "fields={{name='branch',type='string'},{", `incompatible: changed topics["build"]`},
		{"permission", "'events.publish:build',", "", `incompatible: removed permissions["events.publish:build"]`},
		{"record permission", "'records.read:issues',", "", `incompatible: removed permissions["records.read:issues"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := topicPackage
			if !strings.Contains(source, tc.old) {
				source = recordPackage
			}
			require.Contains(t, source, tc.old)
			var out bytes.Buffer
			err := DiffPlugins(t.Context(), &out, writePackageScript(t, source), writePackageScript(t, strings.Replace(source, tc.old, tc.next, 1)))
			if strings.HasPrefix(tc.want, "incompatible") {
				require.ErrorContains(t, err, "incompatible")
			} else {
				require.NoError(t, err)
			}
			require.Contains(t, out.String(), tc.want)
		})
	}
}
