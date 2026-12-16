package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebListenHosts(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, wantLocal, wantError string
		wantHosts                        []string
	}{
		{name: "default", yaml: "web: {}", wantHosts: []string{"127.0.0.1"}, wantLocal: "127.0.0.1"},
		{name: "legacy", yaml: "web: {host: localhost}", wantHosts: []string{"localhost"}, wantLocal: "localhost"},
		{name: "first loopback", yaml: `web: {listen_hosts: [100.64.0.10, "0:0:0:0:0:0:0:1", 127.0.0.1]}`,
			wantHosts: []string{"100.64.0.10", "::1", "127.0.0.1"}, wantLocal: "::1"},
		{name: "no loopback", yaml: "web: {listen_hosts: [100.64.0.10, 192.0.2.1]}",
			wantHosts: []string{"100.64.0.10", "192.0.2.1"}, wantLocal: "100.64.0.10"},
		{name: "merge", yaml: `web: {<<: {listen_hosts: [127.0.0.1, "::1"]}}`,
			wantHosts: []string{"127.0.0.1", "::1"}, wantLocal: "127.0.0.1"},
		{name: "empty", yaml: "web: {listen_hosts: []}", wantError: "web.listen_hosts needs at least one IP address"},
		{name: "conflict", yaml: "web: {host: 127.0.0.1, listen_hosts: [100.64.0.10]}", wantError: "set either web.host or web.listen_hosts"},
		{name: "duplicate", yaml: `web: {listen_hosts: ["::1", "0:0:0:0:0:0:0:1"]}`, wantError: `duplicate address "::1"`},
		{name: "IPv4 wildcard", yaml: "web: {listen_hosts: [0.0.0.0]}", wantError: "web.listen_hosts needs a specific"},
		{name: "IPv6 wildcard", yaml: `web: {listen_hosts: ["::"]}`, wantError: "web.listen_hosts needs a specific"},
		{name: "multicast", yaml: "web: {listen_hosts: [224.0.0.1]}", wantError: "web.listen_hosts needs a specific"},
		{name: "mapped", yaml: `web: {listen_hosts: ["::ffff:127.0.0.1"]}`, wantError: "web.listen_hosts needs a specific"},
		{name: "scoped", yaml: `web: {listen_hosts: ["fe80::1%en0"]}`, wantError: "web.listen_hosts needs a specific"},
		{name: "hostname", yaml: "web: {listen_hosts: [localhost]}", wantError: "localhost"},
		{name: "IP with port", yaml: `web: {listen_hosts: ["127.0.0.1:8080"]}`, wantError: "127.0.0.1:8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := "agents: {pi: {binary: pi}}\n" + tc.yaml + "\n"
			full, fullErr := LoadReader(strings.NewReader(input))
			conn, connErr := ReadDaemonConnection(strings.NewReader(input))
			if tc.wantError != "" {
				require.ErrorContains(t, fullErr, tc.wantError)
				require.ErrorContains(t, connErr, tc.wantError)
				return
			}
			require.NoError(t, fullErr)
			require.NoError(t, connErr)
			assert.Equal(t, full.Web.ListenHosts, conn.Web.ListenHosts)
			assert.Equal(t, tc.wantHosts, full.Web.BindHosts())
			assert.Equal(t, tc.wantLocal, conn.Web.LocalClientHost())
		})
	}
}
