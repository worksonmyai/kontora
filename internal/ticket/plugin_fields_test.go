package ticket

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func pluginTicket(t *testing.T, fields string) *Ticket {
	t.Helper()
	got, err := ParseBytes([]byte("---\nid: tst-fields\npriority: 2\n" + fields + "\n---\n# Body\n\n## Notes\n\nKeep this.\n"))
	require.NoError(t, err)
	return got
}

func TestPluginFieldPreservation(t *testing.T) {
	const fields = `custom: &shared {a: 1}
copy: *shared
plugin_fields:
  format: kontora/v1
  instances:
    disabled:
      identity: other
      version: 3
      values:
        priority: 8 # someone else's priority
    triage:
      identity: schema
      version: 1
      values:
        before: 0
        # important
        priority: low # keep
        after: false
        unknown: [a, b] # future
        remove: hello
    future: {custom: opaque}`
	original := pluginTicket(t, fields)
	before, err := original.Marshal()
	require.NoError(t, err)
	clone := original.Clone()
	require.NoError(t, clone.PatchPluginFields("triage", "schema", 1, map[string]any{"priority": "urgent"}, []string{"remove"}))
	after, err := clone.Marshal()
	require.NoError(t, err)
	want := strings.Replace(string(before), "priority: low", "priority: urgent", 1)
	require.Equal(t, strings.Replace(want, "        remove: hello\n", "", 1), string(after))
	require.Equal(t, original.EditRevision(), clone.EditRevision())
	require.NotEqual(t, original.PluginFieldRevision(), clone.PluginFieldRevision())
	unchanged, err := original.Marshal()
	require.NoError(t, err)
	require.Equal(t, before, unchanged)

	got, err := ParseBytes(after)
	require.NoError(t, err)
	rev := got.PluginFieldRevision()
	require.Equal(t, clone.PluginFieldRevision(), rev)
	require.NoError(t, got.SetDescription("New description"))
	require.NoError(t, got.SetField("status", StatusTodo))
	require.Equal(t, rev, got.PluginFieldRevision())
	ns, err := got.PluginFields()
	require.NoError(t, err)
	require.Equal(t, 8, ns["disabled"].Values["priority"])
	require.Equal(t, map[string]any{"before": 0, "priority": "urgent", "after": false, "unknown": nil}, ns["triage"].Values)
	ns["triage"].Values["before"] = 1
	fresh, err := got.PluginFields()
	require.NoError(t, err)
	require.Equal(t, 0, fresh["triage"].Values["before"])
}

func TestPluginFieldUnsetPreservesTrailingBlock(t *testing.T) {
	got := pluginTicket(t, `plugin_fields:
  format: kontora/v1
  instances:
    triage:
      identity: schema
      version: 1
      values:
        text: |
          keep
        remove: true`)
	require.NoError(t, got.PatchPluginFields("triage", "schema", 1, nil, []string{"remove"}))
	data, err := got.Marshal()
	require.NoError(t, err)
	again, err := ParseBytes(data)
	require.NoError(t, err)
	ns, err := again.PluginFields()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"text": "keep\n"}, ns["triage"].Values)
	require.Equal(t, got.PluginFieldRevision(), again.PluginFieldRevision())
}

func TestPluginFieldScalarsAndClear(t *testing.T) {
	got := pluginTicket(t, "")
	rev := got.PluginFieldRevision()
	require.NotEmpty(t, rev)
	require.NoError(t, got.PatchPluginFields("triage", "schema", 1, nil, []string{"missing"}))
	require.Equal(t, rev, got.PluginFieldRevision())
	values := map[string]any{"empty": "", "count": 0, "flag": false, "literal": "false", "date": "2026-01-01", "multiline": "x\n---\ny\n", "integer": "123", "merge": "<<"}
	require.NoError(t, got.PatchPluginFields("triage", "schema", 1, values, nil))
	require.NoError(t, got.PatchPluginFields("second", "other", 2, map[string]any{"count": 4}, nil))
	data, err := got.Marshal()
	require.NoError(t, err)
	again, err := ParseBytes(data)
	require.NoError(t, err)
	require.Equal(t, got.PluginFieldRevision(), again.PluginFieldRevision())
	ns, err := again.PluginFields()
	require.NoError(t, err)
	require.Equal(t, PluginFieldNamespace{Identity: "schema", Version: 1, Values: values}, ns["triage"])
	require.NoError(t, again.PatchPluginFields("second", "other", 2, nil, []string{"count"}))
	ns, err = again.PluginFields()
	require.NoError(t, err)
	require.Empty(t, ns["second"].Values)
	require.Equal(t, values, ns["triage"].Values)
}

func TestPluginFieldInvalidLeavesStayDistinctFromMissing(t *testing.T) {
	got := pluginTicket(t, `plugin_fields:
  format: kontora/v1
  instances:
    triage:
      identity: schema
      version: 1
      values:
        nested: {private: raw}
        fraction: 3.5
        date: 2026-01-01
        empty: null
        custom: !private text
        valid: "007"`)
	ns, err := got.PluginFields()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"nested": nil, "fraction": nil, "date": nil, "empty": nil, "custom": nil, "valid": "007"}, ns["triage"].Values)
	require.NoError(t, got.PatchPluginFields("triage", "schema", 1, map[string]any{"fraction": 3}, nil))
	data, err := got.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(data), "fraction: 3\n")
	require.Contains(t, string(data), "nested: {private: raw}")
	require.Contains(t, string(data), "custom: !private text")
}

func TestPluginFieldRefusesAmbiguousOrIncompatibleEdits(t *testing.T) {
	const prefix = "plugin_fields:\n  format: kontora/v1\n  instances:\n    triage:\n      identity: schema\n      version: 1\n      values: "
	for name, fields := range map[string]string{
		"private":             "plugin_fields: {priority: low}",
		"future":              strings.Replace(prefix, "v1", "v2", 1) + "{}",
		"identity":            strings.Replace(prefix, "schema", "other", 1) + "{}",
		"version":             strings.Replace(prefix, "version: 1", "version: 2", 1) + "{}",
		"tagged":              "plugin_fields: !local {format: kontora/v1, instances: {}}",
		"root merge":          "<<: {plugin_fields: {mine: true}}",
		"alias":               "custom: &values {priority: low}\n" + prefix + "*values",
		"anchor":              prefix + "{priority: &shared low}\ncopy: *shared",
		"merge":               prefix + "{<<: {priority: low}}",
		"duplicate":           prefix + "{priority: low, 'priority': high}",
		"duplicate namespace": prefix + "{}\n    triage: {}",
		"duplicate metadata":  prefix + "{}\n      version: 1",
		"ambiguous key":       prefix + "{!local priority: low}",
	} {
		t.Run(name, func(t *testing.T) {
			got := pluginTicket(t, fields)
			before, err := got.Marshal()
			require.NoError(t, err)
			require.ErrorContains(t, got.PatchPluginFields("triage", "schema", 1, map[string]any{"priority": "urgent"}, nil), "plugin_fields")
			after, err := got.Marshal()
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestPluginFieldPatchAtomicAndBounded(t *testing.T) {
	got := pluginTicket(t, "")
	require.NoError(t, got.PatchPluginFields("disabled", "other", 1, map[string]any{"large": strings.Repeat("x", 33<<10)}, nil))
	require.NoError(t, got.PatchPluginFields("triage", "schema", 1, map[string]any{"old": true}, nil))
	before := got.PluginFieldRevision()
	for _, invalid := range []any{nil, 1.5, []string{"x"}, strings.Repeat("y", 32<<10)} {
		err := got.PatchPluginFields("triage", "schema", 1, map[string]any{"first": 2, "second": invalid}, []string{"old"})
		require.Error(t, err)
		require.Equal(t, before, got.PluginFieldRevision())
	}
	require.Error(t, got.PatchPluginFields("triage", "schema", 1, map[string]any{"old": false}, []string{"old"}))
	require.Equal(t, before, got.PluginFieldRevision())
	oversized := pluginTicket(t, "plugin_fields: {format: kontora/v1, instances: {custom: "+strings.Repeat("x", 64<<10)+"}}")
	_, err := oversized.PluginFields()
	require.ErrorContains(t, err, "64 KiB")
	require.ErrorContains(t, oversized.PatchPluginFields("triage", "schema", 1, map[string]any{"count": 0}, nil), "64 KiB")
	require.NoError(t, oversized.SetField("status", StatusTodo))
}
