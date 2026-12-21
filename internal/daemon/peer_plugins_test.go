package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func installPeerChecks(t *testing.T, h *testHarness, version string) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.RequestURI != "/checks/same" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.RequestURI)
		}
		fmt.Fprint(w, h.cfg.InstanceName)
	}))
	t.Cleanup(provider.Close)
	h.cfg.PluginsDir = t.TempDir()
	path := writeHookPlugin(t, h.cfg.PluginsDir, "ci", fmt.Sprintf(`
return k.plugin{name='ci',version=%q,api_version=2,
 permissions={'tickets.read','tickets.write','http:%s'},
 settings={{name='endpoint',type='string',required=true}},
 views={{id='panel',label='Checks',kind='ticket_panel',commands={'refresh'},render=function(i)
   return {components={{type='button',command='refresh',label=i.tickets[1].title}}}
 end}},
 commands={{id='refresh',label='Refresh',scope='ticket',confirmation='Check this revision?',
   fields={{name='label',type='string',required=true}},
   result={{name='summary',type='string',required=true},{name='key',type='string',required=true}},
   run=function(i)
     local t=k.tickets.get(i.ticket_id)
     assert(t.revision==i.revision)
     local response=k.http.request{url=i.plugin.settings.endpoint..'/checks/'..t.id}
     assert(response.status==200)
     local summary=t.title..': '..response.body..' '..i.args.label
     k.tickets.note{id=t.id,source=i.source,revision=i.revision,request_id='literal',text=summary}
     return {summary=summary,key=i.request_id}
   end}}
}`, version, provider.URL))
	grants := []string{"tickets.read", "http:" + provider.URL}
	if h.cfg.InstanceName == "studio" {
		grants = append(grants, "tickets.write")
	}
	h.cfg.Plugins = map[string]config.Plugin{"ci": {
		Package: path, Grants: grants, With: fmt.Appendf(nil, `{"endpoint":%q}`, provider.URL),
	}}
	return &calls
}

func newPeerChecksDaemon(t *testing.T, h *testHarness) *Daemon {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data, err := yaml.Marshal(h.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	cfg.Web.Port = 0
	return h.newDaemon(cfg, WithConfigPath(path), WithLoadedPlugins(plugins))
}

func startPeerChecksClient(t *testing.T, h, studio *testHarness, endpoint string) (*Daemon, remoteActionAPI) {
	t.Helper()
	h.cfg.RemoteServers[0].URL = endpoint
	d := newPeerChecksDaemon(t, h)
	events, stop := d.Subscribe()
	defer stop()
	runDaemonWithTimeout(t, d, 90*time.Second)
	expectRemotePluginEvent(t, events, "server-studio", "connected", pluginwire.PluginChange{})
	waitForStudioCard(t, d, studio, ticket.StatusOpen)
	require.NotNil(t, d.webAddr.Load())
	return d, remoteActionAPI{base: "http://" + *d.webAddr.Load() + "/api/servers/server-studio/plugins/", token: h.cfg.Web.Token.Literal}
}

func inspectPeerChecks(t *testing.T, api remoteActionAPI, label string) pluginwire.CommandRequest {
	t.Helper()
	var catalog pluginwire.PeerCatalog
	api.request(t, "GET", "catalog?ticket=same", nil, http.StatusOK, &catalog)
	require.True(t, catalog.Connected)
	require.Len(t, catalog.Packages, 1)
	require.Equal(t, "2", catalog.Packages[0].Version)
	var view pluginwire.ViewResponse
	api.request(t, "POST", "view", pluginwire.ViewRequest{
		Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: "ci/panel", Tickets: []string{"same"},
	}, http.StatusOK, &view)
	require.Len(t, view.Components, 1)
	button := view.Components[0]
	require.Equal(t, "studio same", button.Label)
	require.Equal(t, "ci/refresh", button.Command)
	require.Equal(t, "same", button.Ticket)
	require.NotEmpty(t, view.TargetRevisions[button.Ticket])
	return pluginwire.CommandRequest{
		Board: catalog.Board, Revision: catalog.Revision, Source: "primary", Ticket: button.Ticket,
		TargetRevision: view.TargetRevisions[button.Ticket], Command: button.Command, Confirmed: true,
		RequestID: "shared", Args: fmt.Appendf(nil, `{"label":%q}`, label),
	}
}

func checkPeerResult(t *testing.T, result pluginwire.CommandResponse, label string) string {
	t.Helper()
	require.Equal(t, "shared", result.RequestID)
	require.Equal(t, "complete", result.Status, "%v", result.Error)
	var value struct{ Summary, Key string }
	require.NoError(t, json.Unmarshal(result.Result, &value))
	require.Equal(t, "studio same: studio "+label, value.Summary)
	require.NotEmpty(t, value.Key)
	require.NotEqual(t, result.RequestID, value.Key)
	return value.Key
}

func TestPeerPluginLostReply(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	linux := remoteHarness(t, "linux")
	linux.cfg.TmuxSession += "-linux"
	localCalls := installPeerChecks(t, laptop, "1")
	ownerCalls := installPeerChecks(t, studio, "2")
	thirdCalls := installPeerChecks(t, linux, "3")
	folder := t.TempDir()
	laptop.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: folder}}
	duplicate := []byte("---\nid: same\nstatus: open\n---\n# Folder copy\n")
	file := filepath.Join(folder, "same.md")
	require.NoError(t, os.WriteFile(file, duplicate, 0o600))
	connectRemote(t, laptop, studio, "")
	connectRemote(t, studio, linux, "")
	studio.cfg.RemoteAccess.Clients[0].PluginAccess = "commands"
	linux.cfg.RemoteAccess.Clients[0].PluginAccess = "commands"
	third := newPeerChecksDaemon(t, linux)
	runDaemon(t, third)
	require.NotNil(t, third.webAddr.Load())
	studio.cfg.RemoteServers[0].URL = "http://" + *third.webAddr.Load()
	owner := newPeerChecksDaemon(t, studio)
	runDaemon(t, owner)
	require.Eventually(t, func() bool {
		cards, live := owner.RemoteCards("server-linux")
		return live && len(cards) == 1 && cards[0].Title == "linux same"
	}, 5*time.Second, 20*time.Millisecond)

	require.NotNil(t, owner.webAddr.Load())
	target, err := url.Parse("http://" + *owner.webAddr.Load())
	require.NoError(t, err)
	var dropped atomic.Int32
	link := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(target) },
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request.URL.Path == "/api/peer/v1/plugins/run" && resp.StatusCode == http.StatusOK {
				dropped.Add(1)
				_ = resp.Body.Close()
				panic(http.ErrAbortHandler)
			}
			return nil
		},
	})
	t.Cleanup(link.Close)
	board, api := startPeerChecksClient(t, laptop, studio, link.URL)
	sources := board.ListTicketSources()
	require.Len(t, sources, 1)
	folderTicket, err := board.GetSecondaryTicket(sources[0].ID, "same")
	require.NoError(t, err)
	require.Equal(t, "Folder copy", folderTicket.Title)
	req := inspectPeerChecks(t, api, "build")
	require.Equal(t, owner.pluginBoard(), req.Board)
	for _, source := range []string{sources[0].ID, "server-linux"} {
		other := remoteActionAPI{base: "http://" + *board.webAddr.Load() + "/api/servers/" + source + "/plugins/", token: api.token}
		other.request(t, "POST", "run", req, http.StatusNotFound, nil)
	}
	api.request(t, "POST", "run", req, http.StatusBadGateway, nil)
	require.EqualValues(t, 1, dropped.Load())
	require.EqualValues(t, 2, owner.ListPlugins()[0].Calls, "one view and one command")

	studio.cfg.Plugins = nil
	data, err := yaml.Marshal(studio.cfg)
	require.NoError(t, err)
	require.NoError(t, atomicWriteFile(owner.configPath, data, 0o600))
	require.NoError(t, owner.reloadConfig())
	require.Empty(t, owner.ListPlugins())
	var receipt pluginwire.CommandResponse
	api.request(t, "GET", "requests/shared?board="+board.pluginBoard(), nil, http.StatusConflict, nil)
	api.request(t, "GET", "requests/shared?board="+req.Board, nil, http.StatusOK, &receipt)
	checkPeerResult(t, receipt, "build")
	require.EqualValues(t, 1, ownerCalls.Load())
	require.Len(t, ticket.ParseNotes(studio.readTask("same.md").Body), 1)
	require.Zero(t, localCalls.Load())
	require.Zero(t, thirdCalls.Load())
	for _, d := range []*Daemon{board, third} {
		require.Zero(t, d.ListPlugins()[0].Calls)
	}
	got, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, duplicate, got)
}

func TestPeerPluginClientIDs(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	tablet := remoteHarness(t, "tablet")
	tablet.cfg.TmuxSession += "-tablet"
	calls := installPeerChecks(t, studio, "2")
	connectRemote(t, laptop, studio, "")
	connectRemote(t, tablet, studio, "")
	clients := studio.cfg.RemoteAccess.Clients
	for i := range clients {
		clients[i].PluginAccess = "commands"
	}
	owner := newPeerChecksDaemon(t, studio)
	stop := runDaemon(t, owner)
	require.NotNil(t, owner.webAddr.Load())
	endpoint := "http://" + *owner.webAddr.Load()
	_, first := startPeerChecksClient(t, laptop, studio, endpoint)
	_, second := startPeerChecksClient(t, tablet, studio, endpoint)
	a := inspectPeerChecks(t, first, "first")
	path := "requests/shared?board=" + a.Board
	var one, two pluginwire.CommandResponse
	first.request(t, "POST", "run", a, http.StatusOK, &one)
	key := checkPeerResult(t, one, "first")
	second.request(t, "GET", path, nil, http.StatusNotFound, nil)
	_, err := owner.PluginRequest(t.Context(), a.RequestID)
	requirePluginWriteError(t, err, "not_found")
	// The first note changed the inspected ticket. The second client cannot replay the first receipt.
	second.request(t, "POST", "run", a, http.StatusConflict, nil)
	b := inspectPeerChecks(t, second, "second")
	require.NotEqual(t, a.TargetRevision, b.TargetRevision)
	second.request(t, "POST", "run", b, http.StatusOK, &two)
	require.NotEqual(t, key, checkPeerResult(t, two, "second"))
	for _, tc := range []struct {
		api  remoteActionAPI
		req  pluginwire.CommandRequest
		want pluginwire.CommandResponse
	}{{first, a, one}, {second, b, two}} {
		var receipt, replay pluginwire.CommandResponse
		tc.api.request(t, "GET", path, nil, http.StatusOK, &receipt)
		require.Equal(t, tc.want, receipt)
		tc.api.request(t, "POST", "run", tc.req, http.StatusOK, &replay)
		require.Equal(t, tc.want, replay)
	}
	notes := ticket.ParseNotes(studio.readTask("same.md").Body)
	require.Len(t, notes, 2)
	require.Equal(t, "studio same: studio first", notes[0].Text)
	require.Equal(t, "studio same: studio second", notes[1].Text)

	// Peer permissions and credentials take effect at startup.
	stop()
	clients[0].PluginAccess = "views"
	require.NoError(t, os.WriteFile(clients[1].TokenFile, []byte("rotated"), 0o600))
	restarted := newPeerChecksDaemon(t, studio)
	runDaemon(t, restarted)
	require.NotNil(t, restarted.webAddr.Load())
	peer := remoteActionAPI{base: "http://" + *restarted.webAddr.Load() + "/api/peer/v1/plugins/"}
	headers := http.Header{"X-Kontora-Board": {"studio"}}
	for _, tc := range []struct {
		token string
		req   pluginwire.CommandRequest
		code  int
	}{{"laptop-to-studio", a, http.StatusForbidden}, {"tablet-to-studio", b, http.StatusUnauthorized}} {
		peer.token = tc.token
		body, _ := peer.requestWithHeaders(t, "GET", path, nil, headers, tc.code, nil)
		require.NotContains(t, string(body), "studio same")
		body, _ = peer.requestWithHeaders(t, "POST", "run", tc.req, headers, tc.code, nil)
		require.NotContains(t, string(body), "studio same")
	}
	peer.token = "rotated"
	var recovered pluginwire.CommandResponse
	peer.requestWithHeaders(t, "GET", path, nil, headers, http.StatusOK, &recovered)
	require.Equal(t, two, recovered)
	require.Zero(t, restarted.ListPlugins()[0].Calls)
	require.EqualValues(t, 2, calls.Load())
}
