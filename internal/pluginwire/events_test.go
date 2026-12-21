package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEmitRequest(t *testing.T) {
	r := EmitRequest{Topic: "build", RequestID: "CI:main_2.1-3", Data: json.RawMessage(`{"commit":"abc"}`)}
	require.NoError(t, r.Validate())
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	require.JSONEq(t, `{"topic":"build","request_id":"CI:main_2.1-3","data":{"commit":"abc"}}`, string(raw))
	raw, err = json.Marshal(EventAcceptance{EventID: "evt-1"})
	require.NoError(t, err)
	require.JSONEq(t, `{"event_id":"evt-1"}`, string(raw))

	for _, id := range []string{"", "x/y", "x y", "a\x00", "é", "x\n", strings.Repeat("a", 129)} {
		r.RequestID = id
		require.ErrorContains(t, r.Validate(), "request_id", "%q", id)
	}
	r.RequestID = strings.Repeat("z", 128)
	require.NoError(t, r.Validate())
	r.RequestID = "0"
	for _, data := range []string{"", "null", "[]", "42", `"text"`, `{`, `{} {}`, `{"key":1,"key":2}`, "{\"x\":\"\xff\"}"} {
		r.Data = json.RawMessage(data)
		require.ErrorContains(t, r.Validate(), "JSON object", "%q", data)
	}
	r.Data = json.RawMessage(strings.Repeat(" ", MaxResultDataBytes-2) + "{}")
	require.NoError(t, r.Validate())
	r.Data = append(r.Data, ' ')
	require.ErrorContains(t, r.Validate(), "32 KiB")
}

func TestTopicPermissions(t *testing.T) {
	for _, name := range []string{"build", "ci-ready", "ci_ready_1", strings.Repeat("a", MaxLocalIDLength)} {
		require.True(t, ValidPermission("events.publish:"+name))
		require.True(t, ValidPermission("events.subscribe:"+name))
	}
	for _, name := range []string{
		"", "*", "Build", "ci/build", "ci:done", strings.Repeat("a", MaxLocalIDLength+1),
		"ticket_created", "status_changed", "worktree_removed", "ticket_updated", "note_added", "worktree_created",
		"stage_started", "stage_completed", "stage_failed", "wait_entered", "wait_released", "workflow_completed",
		"outputs_published", "automation_completed", "stage_start", "stage_end",
	} {
		require.False(t, ValidPermission("events.publish:"+name), name)
		require.False(t, ValidPermission("events.subscribe:"+name), name)
		r := EmitRequest{Topic: name, RequestID: "req", Data: json.RawMessage(`{}`)}
		require.ErrorContains(t, r.Validate(), "topic", name)
	}
}

func TestTopicSubscriptionWireFormat(t *testing.T) {
	d := Descriptor{
		APIVersion: 2, RequiredFeatures: []string{"plugin_events"}, Permissions: []string{"events.subscribe:build"},
		Topics: map[string]Contract{"build": {Version: 1, Fields: []Field{{Name: "commit", Type: "string", Required: true}}}},
		Subscriptions: []SubscriptionDescriptor{
			{ID: "observe", Event: "ticket_created"},
			{ID: "refresh", Topic: "build", Durable: true},
		},
	}
	require.NoError(t, d.ValidateRequirements())
	require.NoError(t, d.ValidateEventDeclarations())
	raw, err := json.Marshal(d)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	require.JSONEq(t, `{"build":{"version":1,"fields":[{"name":"commit","type":"string","required":true}]}}`, string(fields["topics"]))
	require.JSONEq(t, `[{"id":"observe","event":"ticket_created","durable":false},{"id":"refresh","topic":"build","durable":true}]`, string(fields["subscriptions"]))
	var loaded Descriptor
	require.NoError(t, json.Unmarshal(raw, &loaded))
	require.Equal(t, d, loaded)
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateEventDeclarations(), "require API 2")
}
