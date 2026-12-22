package pluginwire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResourceDefinitions(t *testing.T) {
	defs := ResourceDefinitions()
	require.Len(t, defs, 38)
	seen := make(map[string]bool)
	for _, d := range defs {
		require.False(t, seen[d.Name], d.Name)
		seen[d.Name] = true
		got, found := LookupResource(d.Name)
		require.True(t, found, d.Name)
		require.Equal(t, d, got)
		allowed := map[string]bool{d.Grant: true}
		if d.Records() {
			require.False(t, ValidPermission(d.Grant), "%s needs an exact collection", d.Name)
			require.False(t, d.Granted(allowed), d.Name)
			allowed = map[string]bool{d.Grant + ":issues": true}
		} else {
			require.True(t, ValidPermission(d.Grant), d.Name)
		}
		if d.Name == "tickets.patch_fields" {
			require.False(t, d.Granted(allowed))
			allowed["tickets.fields.write:triage/priority"] = true
		}
		require.True(t, d.Granted(allowed), d.Name)
		require.False(t, d.Granted(nil), d.Name)
		if d.NarrowGrant != "" {
			require.True(t, ValidPermission(d.NarrowGrant), d.Name)
			require.True(t, d.Granted(map[string]bool{d.NarrowGrant: true}), d.Name)
		}
		require.Equal(t, reflect.Struct, d.Request.Kind(), d.Name)
		require.NotEmpty(t, d.Request.Name(), d.Name)
		r := d.Response
		if r.Kind() == reflect.Slice {
			r = r.Elem()
		}
		require.Equal(t, reflect.Struct, r.Kind(), d.Name)
		require.NotEmpty(t, r.Name(), d.Name)
		require.False(t, d.AllowsCallback("view"), d.Name)
		require.False(t, d.AllowsCallback("unrecognized"), d.Name)
		for callback := range strings.FieldsSeq("action probe event deliver doctor hook command schedule subscription") {
			require.True(t, d.AllowsCallback(callback), "%s / %s", d.Name, callback)
		}
	}
	defs[0].Grant = "replaced"
	require.NotEqual(t, defs[0], ResourceDefinitions()[0])
}

func TestResourcePermissions(t *testing.T) {
	for _, tc := range []struct {
		grant string
		write bool
		ops   string
	}{
		{"tickets.read", false, "tickets.get tickets.list tickets.query"},
		{"tickets.write", true, "tickets.create tickets.update tickets.patch_fields tickets.depend tickets.undepend tickets.link tickets.unlink tickets.parent tickets.pause tickets.note"},
		{"tickets.run", true, "tickets.run tickets.schedule tickets.retry tickets.complete_review"},
		{"runs.read", false, "runs.get runs.list runs.outputs runs.activity runs.cost"},
		{"workflows.read", false, "workflows.get workflows.waits workflows.history"},
		{"workflows.release", true, "workflows.release"},
		{"automations.read", false, "automations.get automations.list automations.history"},
		{"automations.run", true, "automations.run automations.stop"},
		{"records.read", false, "records.get records.query"},
		{"records.write", true, "records.put records.delete"},
		{"config.read", false, "projects.list pipelines.list agents.list"},
		{"", false, "tickets.move tickets.write runs.delete provider.http provider.exec unknown"},
	} {
		for op := range strings.FieldsSeq(tc.ops) {
			grant, mutation := ResourcePermissions(op)
			require.Equal(t, tc.grant, grant, op)
			require.Equal(t, tc.write, mutation, op)
		}
	}
	unknown, ok := LookupResource("")
	require.False(t, ok)
	require.False(t, unknown.Granted(map[string]bool{"": true}))
}

func TestTicketFieldPermissions(t *testing.T) {
	for _, prefix := range []string{"tickets.fields.read:", "tickets.fields.write:"} {
		for _, key := range []string{"triage/priority", "Team.A/ready", "qa/rank-2"} {
			require.True(t, ValidPermission(prefix+key), key)
		}
		for _, key := range []string{"", "priority", "*", "*/priority", "triage/*", "triage/", "../priority", "triage/a/b", "triage/Bad", " triage/ready", strings.Repeat("a", MaxLocalIDLength+1) + "/ready"} {
			require.False(t, ValidPermission(prefix+key), key)
		}
	}
	d, _ := LookupResource("tickets.patch_fields")
	require.False(t, d.Granted(map[string]bool{"tickets.edit": true, "tickets.fields.write:triage/priority": true}))
	require.False(t, d.Granted(map[string]bool{"tickets.write": true, "tickets.fields.read:triage/priority": true}))
}

func TestResourceResponseNullability(t *testing.T) {
	for _, tc := range []struct{ op, valid, invalid string }{
		{"tickets.get", `{}`, `{"description":null}`},
		{"tickets.list", `[{"parent":{"id":"a"}}]`, `[{"parent":null}]`},
		{"runs.get", `{"outputs":{}}`, `{"outputs":null}`},
		{"runs.activity", `{"tape":{"events":[{}]}}`, `{"tape":{"events":[{"usage":null}]}}`},
		{"runs.cost", `{"cost_usd":null,"stages":[{"cost_usd":null}],"runs":[{"cost_usd":null,"history_index":null}]}`, `{"runs":[{"run":null}]}`},
		{"workflows.waits", `{"wait":null}`, `{"wait_history":null}`},
		{"workflows.get", `{"graph_execution":{}}`, `{"graph_execution":{"wait":null}}`},
		{"workflows.history", `{"transitions":null,"overrides":null,"previous_executions":null}`, `{"transitions":[null]}`},
		{"workflows.history", `{"previous_executions":[{}]}`, `{"previous_executions":[{"transitions":null}]}`},
		{"automations.get", `{"current_run":{}}`, `{"current_run":{"exit_code":null}}`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			d, ok := LookupResource(tc.op)
			require.True(t, ok)
			require.NoError(t, d.ValidateResponse(json.RawMessage(tc.valid)))
			require.ErrorContains(t, d.ValidateResponse(json.RawMessage(tc.invalid)), "unexpected null")
		})
	}
}

func TestResourceResponseTypes(t *testing.T) {
	for _, tc := range []struct {
		op, valid, invalid string
	}{
		{"tickets.get", `{"notes":[{"text":"hello"}]}`, `{"notes":[{"text":4}]}`},
		{"tickets.note", `{"revision":"2"}`, `{"revision":2}`},
		{"tickets.list", `[{"title":"draft"}]`, `[null]`},
		{"tickets.query", `{"tickets":[],"total":0}`, `{"tickets":[{"history":[]}]}`},
		{"runs.list", `[]`, `null`},
		{"runs.get", `{"run":0}`, `{"run":null}`},
		{"runs.outputs", `null`, `{"ci":[{"sha":42}]}`},
		{"runs.activity", `{"tape":{"events":[{"tool":"read"}]}}`, `{"tape":{"events":[{"input":"hidden"}]}}`},
		{"runs.cost", `{"cost_usd":null}`, `{"cost_usd":1.25}`},
		{"workflows.get", `{"graph_execution":{"wait":{"poll":1000}}}`, `{"graph_execution":{"wait":{"command":"hidden"}}}`},
		{"workflows.waits", `{"wait":null,"wait_history":[]}`, `{"wait":{"inputs":{"outputs":{}}}}`},
		{"workflows.history", `{"transitions":null,"previous_executions":null}`, `{"transitions":[{"revision":"2"}]}`},
		{"automations.history", `[{"n":1}]`, `[{"input":{}}]`},
		{"pipelines.list", `[{"inputs":null}]`, `[{"inputs":[]}]`},
		{"agents.list", `[{"name":"review"}]`, `[{"binary":"hidden"}]`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			d, ok := LookupResource(tc.op)
			require.True(t, ok)
			require.NoError(t, d.ValidateResponse(json.RawMessage(tc.valid)))
			require.Error(t, d.ValidateResponse(json.RawMessage(tc.invalid)))
		})
	}
}
