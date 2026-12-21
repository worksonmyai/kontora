package daemon

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func TestReload_RejectsRemoteChangesBeforeSaveOrPublication(t *testing.T) {
	const servers = "remote_servers: [{name: studio, url: https://studio, token_file: ~/outgoing, color: mauve}]\n"
	const access = "remote_access: {id: laptop, clients: [{name: studio, token_file: ~/incoming}]}\n"
	for _, tc := range []struct{ name, before, after, section string }{
		{"add server", "", servers, "remote_servers"},
		{"remove server", servers, "", "remote_servers"},
		{"server URL", servers, strings.Replace(servers, "https://studio", "https://other", 1), "remote_servers"},
		{"server ID", servers, strings.Replace(servers, "name:", "id: other, name:", 1), "remote_servers"},
		{"server token", servers, strings.Replace(servers, "~/outgoing", "~/replacement", 1), "remote_servers"},
		{"server color", servers, strings.Replace(servers, "mauve", "rose", 1), "remote_servers"},
		{"enable access", "", access, "remote_access"},
		{"disable access", access, "", "remote_access"},
		{"local ID", access, strings.Replace(access, "laptop", "other", 1), "remote_access"},
		{"revoke client", access, "remote_access: {id: laptop, clients: []}\n", "remote_access"},
		{"client token", access, strings.Replace(access, "~/incoming", "~/replacement", 1), "remote_access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			initial := h.yaml(configOpts{extra: tc.before})
			d := h.newDaemonWithConfig(t, initial)
			before := d.config()
			draft := h.yaml(configOpts{extra: tc.after, branchPrefix: "not-applied"})
			for _, err := range []error{d.PutRawConfigIf(draft, initial), d.PutRawConfig(draft)} {
				require.ErrorIs(t, err, web.ErrInvalidConfig)
				assert.ErrorContains(t, err, tc.section)
				assert.ErrorContains(t, err, "restart")
				assert.NotContains(t, err.Error(), "~/replacement")
			}
			raw, err := d.GetRawConfig()
			require.NoError(t, err)
			assert.Equal(t, initial, raw)
			h.writeConfig(t, draft)
			err = d.reloadConfig()
			require.ErrorContains(t, err, tc.section)
			assert.ErrorContains(t, err, "restart")
			assert.NotContains(t, err.Error(), "~/replacement")
			assert.Same(t, before, d.config())

			err = d.PutRawConfigIf(initial, draft)
			require.ErrorIs(t, err, web.ErrInvalidConfig)
			assert.ErrorContains(t, err, tc.section)
			raw, err = d.GetRawConfig()
			require.NoError(t, err)
			assert.Equal(t, draft, raw, "a save must not undo the external edit")
		})
	}
}

func TestReload_AllowsUnchangedRemoteSettingsWithoutReadingTokens(t *testing.T) {
	h := newReloadHarness(t)
	t.Setenv("HOME", t.TempDir())
	const remote = `remote_servers: [{name: studio, url: https://studio, token_file: ~/missing-server}]
remote_access: {id: laptop, clients: [{name: studio, token_file: ~/missing-client}]}
`
	initial := h.yaml(configOpts{extra: remote})
	d := h.newDaemonWithConfig(t, initial)
	before := d.config()
	draft := h.yaml(configOpts{extra: strings.Replace(remote, "name: studio", `name: "studio"`, 1), branchPrefix: "changed"})
	require.NoError(t, d.PutRawConfigIf(draft, initial))
	assert.Equal(t, "changed", d.config().BranchPrefix)
	assert.Equal(t, before.RemoteServers, d.config().RemoteServers)
	assert.Equal(t, before.RemoteAccess, d.config().RemoteAccess)
}
