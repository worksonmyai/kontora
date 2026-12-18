package pluginwire

import (
	"encoding/json"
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

func TestPackagePermissions(t *testing.T) {
	for _, s := range []string{
		"tickets.read", "tickets.write", "tickets.run", "automations.run", "state.read", "state.write",
		"env:HOME", "credential:CI_TOKEN", "http:https://ci.example.org", "http:http://[::1]:8080", "exec:/usr/bin/git", "exec:*",
	} {
		require.True(t, ValidPermission(s), s)
	}
	for _, s := range []string{
		"", "ticket.read", "tickets.*", "state", "env:", "credential:*", "env:KEY=bad", "env:2KEY",
		"http:ftp://ci", "http:https://ci/", "http:https://ci:0", "http:https://ci:99999", "http:https://*.test",
		"http:https://user:pass@ci", "http:https://ci?x=y", "http:https://ci#fragment", "http:https://ci/endpoint",
		"exec:git", "exec:/bin/*", "exec:/../bin/git", "exec:/bin/git\x00",
	} {
		require.False(t, ValidPermission(s), s)
	}
}
