package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLegacyDescriptorJSON(t *testing.T) {
	d := Descriptor{
		Name: "ci", Settings: []Field{}, ChannelTypes: []ChannelTypeDescriptor{}, Capabilities: []string{},
		WaitModes: []WaitModeDescriptor{{Mode: "checks", Ports: []string{"pass"}, Needs: []string{}, DefaultPoll: "1m", MinPoll: "0s", Fields: []Field{}}},
		Actions:   []ActionDescriptor{{Name: "post", Ports: []string{"done"}, Fields: []Field{}}},
	}
	data, err := json.Marshal(d)
	require.NoError(t, err)
	require.JSONEq(t, `{
	  "name":"ci","version":"","settings":[],"channel_types":[],"capabilities":[],
	  "wait_modes":[{"mode":"checks","ports":["pass"],"needs":[],"default_poll":"1m","min_poll":"0s","fields":[]}],
	  "actions":[{"name":"post","ports":["done"],"fields":[]}]
	}`, string(data))
}

func TestCommandRefusalsJSON(t *testing.T) {
	for _, refusals := range []string{``, `,"refusals":{"no_report":"No CI report."}`} {
		data := `{"id":"refresh","label":"Refresh","scope":"ticket","fields":[],"result":[]` + refusals + `}`
		var command CommandDescriptor
		require.NoError(t, json.Unmarshal([]byte(data), &command))
		require.NoError(t, command.Validate())
		encoded, err := json.Marshal(command)
		require.NoError(t, err)
		require.JSONEq(t, data, string(encoded))
	}
}

func TestCommandRefusalsValidation(t *testing.T) {
	for _, tc := range []struct{ id, message, want string }{
		{"no_report", "No CI report.", ""},
		{strings.Repeat("a", 64), strings.Repeat("✓", 512), ""},
		{"", "No report.", "invalid id"},
		{"Bad", "No report.", "invalid id"},
		{"no__report", "No report.", "invalid id"},
		{strings.Repeat("a", 65), "No report.", "invalid id"},
		{"bad", "", "plain text"},
		{"bad", "\u00a0", "plain text"},
		{"bad", " Invalid", "plain text"},
		{"bad", "\xff", "plain text"},
		{"bad", "Line\nbreak", "plain text"},
		{"bad", "\x1b[31mBad", "plain text"},
		{"bad", "<script>", "plain text"},
		{"bad", "javascript:alert(1)", "plain text"},
		{"bad", strings.Repeat("✓", 513), "plain text"},
	} {
		command := CommandDescriptor{Label: "Refresh", Scope: "ticket", Refusals: map[string]string{tc.id: tc.message}}
		err := command.Validate()
		if tc.want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, tc.want, "%q: %.32q", tc.id, tc.message)
		}
	}
}

func TestPackagePermissions(t *testing.T) {
	for _, s := range []string{
		"tickets.read", "tickets.write", "tickets.run", "automations.run", "state.read", "state.write",
		"provider.http:ci", "provider.exec:checks", "tickets.note", "tickets.edit", "tickets.pause", "tickets.relations",
		"env:HOME", "credential:CI_TOKEN", "http:https://ci.example.org", "http:http://[::1]:8080", "exec:/usr/bin/git", "exec:*",
		"records.read:issues", "records.write:open-issues",
	} {
		require.True(t, ValidPermission(s), s)
	}
	for _, s := range []string{
		"", "ticket.read", "tickets.*", "state", "env:", "credential:*", "env:KEY=bad", "env:2KEY",
		"http:ftp://ci", "http:https://ci/", "http:https://ci:0", "http:https://ci:99999", "http:https://*.test",
		"http:https://user:pass@ci", "http:https://ci?x=y", "http:https://ci#fragment", "http:https://ci/endpoint",
		"provider.http:", "provider.http:ci:other", "provider.exec:*", "provider.http:CI",
		"records.read", "records.read:*", "records.read:tracker/issues", "records.write:", "records.delete:issues",
		"exec:git", "exec:/bin/*", "exec:/../bin/git", "exec:/bin/git\x00",
	} {
		require.False(t, ValidPermission(s), s)
	}
}
