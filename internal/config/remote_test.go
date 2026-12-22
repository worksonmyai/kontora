package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const remoteBase = "agents: {claude: {binary: claude}}\n"

func TestLoadRemoteConnections(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := LoadReader(strings.NewReader(remoteBase + `
remote_servers:
  - name: studio
    url: https://studio.tailnet.ts.net
    token_file: ~/.kontora/tokens/studio
    color: mauve
  - name: Linux workstation
    id: linux-1
    url: http://[fd7a:115c:a1e0::1]:8081
    transport: tailnet-http
    token_file: /tokens/linux
remote_access:
  id: macbook
  clients:
    - name: studio
      token_file: ~/.kontora/tokens/from-studio
      transport: tailnet-http
      ticket_transfer: move
    - {name: tablet, token_file: /tokens/tablet, plugin_access: off, ticket_transfer: off}
    - {name: desktop, token_file: /tokens/desktop, plugin_access: views}
    - {name: laptop, token_file: /tokens/laptop, plugin_access: commands}
`))
	require.NoError(t, err)
	require.Len(t, cfg.RemoteServers, 2)
	assert.Equal(t, "studio", cfg.RemoteServers[0].BoardID())
	assert.Empty(t, cfg.RemoteServers[0].ID)
	assert.Equal(t, "~/.kontora/tokens/studio", cfg.RemoteServers[0].TokenFile)
	assert.Equal(t, "mauve", cfg.RemoteServers[0].Color)
	assert.Equal(t, "linux-1", cfg.RemoteServers[1].BoardID())
	assert.Equal(t, TailnetHTTP, cfg.RemoteServers[1].Transport)
	require.Equal(t, RemoteAccess{ID: "macbook", Clients: []RemoteClient{
		{Name: "studio", TokenFile: "~/.kontora/tokens/from-studio", Transport: TailnetHTTP, TicketTransfer: "move"},
		{Name: "tablet", TokenFile: "/tokens/tablet", PluginAccess: "off", TicketTransfer: "off"},
		{Name: "desktop", TokenFile: "/tokens/desktop", PluginAccess: "views"},
		{Name: "laptop", TokenFile: "/tokens/laptop", PluginAccess: "commands"},
	}}, cfg.RemoteAccess)
	for i, want := range []string{"off", "off", "views", "commands"} {
		assert.Equal(t, want, cfg.RemoteAccess.Clients[i].EffectivePluginAccess())
	}

	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	again, err := LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, cfg.RemoteServers, again.RemoteServers)
	assert.Equal(t, cfg.RemoteAccess, again.RemoteAccess)
}

func TestLoadRemoteConnectionsWithoutPeers(t *testing.T) {
	for _, input := range []string{"", "remote_servers: []", "remote_access: {id: studio, clients: []}"} {
		cfg, err := LoadReader(strings.NewReader(remoteBase + input))
		require.NoError(t, err)
		assert.Empty(t, cfg.RemoteServers)
		assert.Empty(t, cfg.RemoteAccess.Clients)
		data, err := yaml.Marshal(cfg)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "remote_servers:")
		if cfg.RemoteAccess.ID == "" {
			assert.NotContains(t, string(data), "remote_access:")
		}
	}
}

func TestLoadRemoteConnectionsInvalid(t *testing.T) {
	const server = "{name: studio, url: https://studio, token_file: ~/token}"
	const client = "{name: laptop, token_file: /tokens/laptop}"
	for _, tc := range []struct{ name, input, want string }{
		{"unknown transport", "remote_servers: [{name: studio, url: https://studio, token_file: /token, transport: http}]", "remote_servers[0].transport"},
		{"empty transport", "remote_servers: [{name: studio, url: https://studio, token_file: /token, transport: ''}]", "transport"},
		{"invalid client transport", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, transport: http}]}", "remote_access.clients[0].transport"},
		{"Pocket ID owner", "pocket_id: /pocket.yaml\nremote_access: {id: studio, clients: [{name: laptop, token_file: /token, transport: tailnet-http}]}", "remote_access.clients[0].transport"},
		{"servers mapping", "remote_servers: " + server, "remote_servers"},
		{"null server", "remote_servers: [null]", "remote_servers"},
		{"missing name", "remote_servers: [{url: https://studio, token_file: /token}]", "name"},
		{"boolean name", "remote_servers: [{name: true, url: https://studio, token_file: /token}]", "name"},
		{"multiline label", `remote_servers: [{name: "Mac\nBook", id: mac, url: https://mac, token_file: /token}]`, "name"},
		{"missing URL", "remote_servers: [{name: studio, token_file: /token}]", "url"},
		{"missing token", "remote_servers: [{name: studio, url: https://studio}]", "token_file"},
		{"relative token", "remote_servers: [{name: studio, url: https://studio, token_file: private-value}]", "token_file"},
		{"inline server token", "remote_servers: [{name: studio, url: https://studio, token_file: /token, token: private-value}]", "field token"},
		{"outbound transfer", "remote_servers: [{name: studio, url: https://studio, token_file: /token, ticket_transfer: move}]", "field ticket_transfer"},
		{"invalid transfer", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, ticket_transfer: copy}]}", "remote_access.clients[0].ticket_transfer"},
		{"empty transfer", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, ticket_transfer: ''}]}", "ticket_transfer"},
		{"boolean transfer", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, ticket_transfer: true}]}", "ticket_transfer"},
		{"outbound plugin access", "remote_servers: [{name: studio, url: https://studio, token_file: /token, plugin_access: commands}]", "field plugin_access"},
		{"unexpected server field", "remote_servers: [{name: studio, url: https://studio, token_file: /token, insecure: 'yes'}]", "field insecure"},
		{"bad color", "remote_servers: [{name: studio, url: https://studio, token_file: /token, color: black}]", "color"},
		{"name needs explicit ID", "remote_servers: [{name: Mac Book, url: https://mac, token_file: /token}]", "board ID"},
		{"null ID", "remote_servers: [{name: studio, id: null, url: https://studio, token_file: /token}]", "id"},
		{"unsafe ID", "remote_servers: [{name: studio, id: ../studio, url: https://studio, token_file: /token}]", "board ID"},
		{"duplicate ID", "remote_servers: [" + server + ", {name: other, id: studio, url: https://other, token_file: /token}]", "duplicate board ID"},
		{"duplicate display name", "remote_servers: [" + server + ", {name: Studio, id: other, url: https://other, token_file: /token}]", "duplicate name"},
		{"self by name", "remote_access: {id: studio}\nremote_servers: [" + server + "]", "this board"},
		{"self by ID", "remote_access: {id: here}\nremote_servers: [{name: studio, id: here, url: https://studio, token_file: /token}]", "this board"},
		{"no board ID", "remote_access: {clients: [" + client + "]}", "remote_access.id"},
		{"empty access", "remote_access: {}", "remote_access.id"},
		{"non-string board ID", "remote_access: {id: false}", "remote_access.id"},
		{"bad board ID", "remote_access: {id: host/board}", "remote_access.id"},
		{"clients mapping", "remote_access: {id: studio, clients: " + client + "}", "remote_access.clients"},
		{"null client", "remote_access: {id: studio, clients: [null]}", "clients"},
		{"missing client name", "remote_access: {id: studio, clients: [{token_file: /token}]}", "name"},
		{"duplicate client", "remote_access: {id: studio, clients: [" + client + ", " + client + "]}", "duplicate name"},
		{"missing client token", "remote_access: {id: studio, clients: [{name: laptop}]}", "token_file"},
		{"relative client token", "remote_access: {id: studio, clients: [{name: laptop, token_file: ./private-value}]}", "token_file"},
		{"inline client token", "remote_access: {id: studio, clients: [{name: laptop, token: private-value}]}", "field token"},
		{"inline access token", "remote_access: {id: studio, token: private-value}", "field token"},
		{"plugin access without credential", "remote_access: {id: studio, clients: [{name: laptop, plugin_access: commands}]}", "token_file"},
		{"invalid plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: private-value}]}", "remote_access.clients[0].plugin_access"},
		{"empty plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: ''}]}", "plugin_access"},
		{"null plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: null}]}", "plugin_access"},
		{"boolean plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: false}]}", "plugin_access"},
		{"uppercase plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: Commands}]}", "plugin_access"},
		{"padded plugin access", "remote_access: {id: studio, clients: [{name: laptop, token_file: /token, plugin_access: ' views '}]}", "plugin_access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadReader(strings.NewReader(remoteBase + tc.input))
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "private-value")
		})
	}
}

func TestLoadRemoteServerURL(t *testing.T) {
	for _, tc := range []struct {
		url, transport string
		ok             bool
	}{
		{"http://100.68.187.116:8080", "tailnet-http", true},
		{"http://100.68.187.116:8080", "", false},
		{"http://100.68.187.116:8080", "https", false},
		{"http://[fd7a:115c:a1e0::1]:8080", "tailnet-http", true},
		{"http://[::ffff:100.64.0.1]", "tailnet-http", true},
		{"http://100.128.0.1", "tailnet-http", false},
		{"http://[fd7a:115c:a1e1::1]", "tailnet-http", false},
		{"http://192.168.1.10:8080", "tailnet-http", false},
		{"http://macbook:8080", "tailnet-http", false},
		{"http://macbook.tail1234.ts.net:8080", "tailnet-http", false},
		{"https://studio.example.test", "tailnet-http", false},
		{"https://studio.example.test", "", true}, {"https://studio:8443", "https", true}, {"https://[2001:db8::1]", "", true},
		{"http://localhost", "", true}, {"http://127.0.0.1:8080", "https", true}, {"http://127.0.0.2", "", true}, {"http://[::1]", "", true},
		{"http://studio.example.test", "", false}, {"http://localhost.example.test", "", false}, {"http://192.168.1.1", "", false},
		{"http://0.0.0.0", "", false}, {"http://[::]", "", false}, {"http://[localhost]", "", false}, {"ws://localhost", "", false},
		{"studio", "", false}, {"https://", "", false}, {"https://:443", "", false}, {"https://studio:", "", false},
		{"https://studio:0", "", false}, {"https://studio:65536", "", false}, {"https://studio:private-value", "", false},
		{"https://private-value@studio", "", false}, {"https://user:private-value@studio", "", false},
		{"https://studio/", "", false}, {"https://studio/private-value", "", false}, {"https://studio/%2f", "", false},
		{"https://studio?", "", false}, {"https://studio?private-value", "", false}, {"https://studio#", "", false}, {"https://studio#private-value", "", false},
	} {
		t.Run(tc.url+"/"+tc.transport, func(t *testing.T) {
			input := fmt.Sprintf("remote_servers:\n  - name: studio\n    url: %q\n    token_file: ~/token", tc.url)
			if tc.transport != "" {
				input += "\n    transport: " + tc.transport
			}
			_, err := LoadReader(strings.NewReader(remoteBase + input))
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "remote_servers[0].url")
			require.ErrorContains(t, err, "transport: tailnet-http")
			assert.NotContains(t, err.Error(), "private-value")
		})
	}
}
