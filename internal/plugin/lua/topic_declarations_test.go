package lua

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAPI2TopicDeclarations(t *testing.T) {
	p, d, err := loadAPI2(t, `local k = require('kontora')
return k.plugin{name='ci', api_version=2, required_features={'plugin_events'},
  permissions={'events.publish:report','events.subscribe:build'},
  topics={
    report={version=1,fields={{name='passed',type='bool'}}},
    build={version=2,fields={{name='commit',type='string',required=true}}},
  },
  subscriptions={
    {id='observe',event='stage_completed',handle=function() end},
    {id='refresh',topic='build',durable=true,timeout='5s',handle=function(input)
      assert(k.features.plugin_events)
      assert(input.event.kind == 'build' and input.event.version == 2)
      assert(input.event.data.commit == 'abc')
    end},
  }}`)
	require.NoError(t, err)
	require.Equal(t, map[string]pluginwire.Contract{
		"report": {Version: 1, Fields: []pluginwire.Field{{Name: "passed", Type: "bool"}}},
		"build":  {Version: 2, Fields: []pluginwire.Field{{Name: "commit", Type: "string", Required: true}}},
	}, d.Topics)
	require.Equal(t, []pluginwire.SubscriptionDescriptor{
		{ID: "observe", Event: "stage_completed"},
		{ID: "refresh", Topic: "build", Durable: true, Timeout: "5s"},
	}, d.Subscriptions)
	_, err = p.Invoke(t.Context(), "subscription", "refresh", json.RawMessage(`{"event":{"kind":"build","version":2,"data":{"commit":"abc"}}}`))
	require.NoError(t, err)
}

func TestAPI2RejectsInvalidTopics(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{`topics={c}`, "string keys"},
		{`topics={['not/local']=c}`, "invalid or reserved topic"},
		{`topics={ticket_created=c}`, "reserved topic"},
		{`topics={build={fields=c.fields}}`, "version is required"},
		{`topics={build={version=0,fields=c.fields}}`, "positive integer"},
		{`topics={build={version=1,fields={{name='token',type='credential'}}}}`, "credentials"},
		{`topics={build={version=1,fields={{name='key',type='string',sensitive=true}}}}`, "sensitive"},
		{`permissions={'events.publish:build'},topics={other=c}`, "undeclared topic"},
		{`permissions={'events.subscribe:build'}`, "undeclared topic"},
		{`subscriptions={{id='s',handle=f}}`, "exactly one"},
		{`subscriptions={{id='s',topic='build',event='note_added',durable=true,handle=f}}`, "exactly one"},
		{`subscriptions={{id='s',topic='',event='note_added',handle=f}}`, "exactly one"},
		{`subscriptions={{id='s',topic='note_added',durable=true,handle=f}}`, "reserved topic"},
		{`subscriptions={{id='s',topic='build',handle=f}}`, "durable"},
		{`subscriptions={{id='s',topic='build',durable=false,handle=f}}`, "durable"},
		{`topics={other=c},subscriptions={{id='s',topic='build',durable=true,handle=f}}`, "undeclared topic"},
		{`topics={build=c},permissions={'events.publish:build'},subscriptions={{id='s',topic='build',durable=true,handle=f}}`, "events.subscribe:build"},
	} {
		_, _, err := loadAPI2(t, `local k = require('kontora')
local function f() end
local c = {version=1,fields={{name='commit',type='string'}}}
return k.plugin{name='ci',api_version=2,`+tc.field+`}`)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.field)
		require.ErrorContains(t, err, tc.want, tc.field)
	}
	const legacy = `return require('kontora').plugin{name='ci',api_version=1,topics={}}`
	_, _, err := Load(t.Context(), scriptFS("legacy.lua", legacy), "legacy.lua", Options{})
	require.ErrorIs(t, err, ErrInvalidDescriptor)
	require.ErrorContains(t, err, `unknown key "topics"`)
}
