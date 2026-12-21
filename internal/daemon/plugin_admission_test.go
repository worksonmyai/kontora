package daemon

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPluginEventAdmission(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	const topics = `topics={build={version=1,fields={{name='commit',type='string',required=true}}}},`
	publisher := writePluginEventScript(t, `
local k=require('kontora')
return k.plugin{name='publisher',api_version=2,permissions={'events.publish:build'},`+topics+`
  commands={{id='announce',scope='board',label='Announce',
    fields={{name='commit',type='string',required=true}},
    result={{name='event_id',type='string',required=true}},
    run=function(i)
      return k.events.emit{topic='build',request_id='stable',data=i.args}
    end},
    {id='notify',scope='ticket',label='Notify',
     result={{name='event_id',type='string',required=true}},
     run=function()
       return k.events.emit{topic='build',request_id='stable',data={commit='00042'}}
     end}}}`)
	subscriber := writePluginEventScript(t, `
local k=require('kontora')
return k.plugin{name='subscriber',api_version=2,permissions={'events.subscribe:build'},`+topics+`
  subscriptions={{id='record',topic='build',durable=true,handle=function(i)
    assert(i.event.version==1 and i.event.kind=='build' and i.event.data.commit=='00042')
    assert(i.event.trigger_chain==nil and i.event.plugin==nil)
  end}}}`)
	cfg := h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
plugins_dir: %q
plugins:
  source:
    package: %q
    grants: ['events.publish:build']
    event_routes: {build: [first/record]}
  first: {package: %q, grants: ['events.subscribe:build']}
  second: {package: %q, grants: ['events.subscribe:build']}
`, dir, publisher, subscriber, subscriber)})
	start := func(text string) (*Daemon, func()) {
		t.Helper()
		d := h.newDaemonWithConfig(t, text, WithDebounce(time.Hour))
		stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
		require.NoError(t, err)
		t.Cleanup(stop)
		require.NoError(t, d.openPluginJournal(h.tasksDir))
		return d, stop
	}
	d, stop := start(cfg)
	publish := func(ancestor, id, commit string) pluginwire.CommandResponse {
		t.Helper()
		ctx := context.WithValue(t.Context(), botTriggerChainKey{}, []string{ancestor})
		catalog, err := d.PluginCatalog(ctx, "")
		require.NoError(t, err)
		out, err := d.RunPlugin(ctx, pluginwire.CommandRequest{
			Source: "primary", Board: catalog.Board, Revision: catalog.Revision, Command: "source/announce",
			RequestID: id, Args: json.RawMessage(fmt.Sprintf(`{"commit":%q}`, commit)),
		})
		require.NoError(t, err)
		return out
	}
	// No subscription worker is running yet. Publication only waits for durable admission.
	require.NotEqual(t, "complete", publish("plugin:first", "cycle", "00042").Status)
	rows, err := d.pluginJournal.Snapshot()
	require.NoError(t, err)
	require.Empty(t, rows)
	first := publish("plugin:root", "one", "00042")
	require.Equal(t, "complete", first.Status, "%v", first.Error)
	var accepted pluginwire.EventAcceptance
	require.NoError(t, json.Unmarshal(first.Result, &accepted))
	require.NotEmpty(t, accepted.EventID)
	bad := strings.Replace(cfg, "[first/record]", "[first/missing]", 1)
	h.writeConfig(t, bad)
	require.Error(t, d.reloadConfig())
	require.JSONEq(t, string(first.Result), string(publish("plugin:root", "two", "00042").Result))
	changed := strings.Replace(cfg, "[first/record]", "[second/record]", 1)
	h.writeConfig(t, changed)
	require.NoError(t, d.reloadConfig())
	stop()
	d, _ = start(changed)
	// A new publication from second would cycle through the new route. A retry
	// must use the original receipt without rechecking that route.
	require.JSONEq(t, string(first.Result), string(publish("plugin:second", "three", "00042").Result))
	require.NotEqual(t, "complete", publish("plugin:root", "four", "different").Status)
	item, ok, err := d.pluginJournal.Claim(time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, accepted.EventID, item.Event.ID)
	require.Equal(t, "first/record", item.Subscription)
	require.Equal(t, "source", item.Event.Plugin)
	require.Equal(t, []string{"plugin:root", "plugin:source"}, item.Event.TriggerChain)
	ctx := subscriptionContext(t.Context(), "first", item.Event)
	require.Equal(t, []string{"plugin:root", "plugin:source", "plugin:first"}, botTriggerChain(ctx))
	d.deliverPluginEvent(t.Context(), item)
	rows, err = d.pluginJournal.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "acked", rows[0].State)

	// A literal emit ID replays only for the same peer, not another peer or the local publisher.
	seedPluginEventTicket(h.testHarness, d, "tst-build", h.taskMD("tst-build", "open", "one-stage"))
	base := startPluginCommandPeer(t, d)
	catalog, err := d.PluginCatalog(t.Context(), "tst-build")
	require.NoError(t, err)
	notify := func(client, requestID string) string {
		t.Helper()
		out := runPeerPluginCommand(t, base, client, pluginwire.CommandRequest{
			Board: catalog.Board, Source: "primary", Revision: catalog.Revision, TargetRevision: catalog.TargetRevision,
			Ticket: "tst-build", Command: "source/notify", RequestID: requestID,
		})
		require.Equal(t, "complete", out.Status, "%v", out.Error)
		var result pluginwire.EventAcceptance
		require.NoError(t, json.Unmarshal(out.Result, &result))
		require.NotEmpty(t, result.EventID)
		return result.EventID
	}
	peerID := notify("first", "shared")
	require.NotEqual(t, accepted.EventID, peerID)
	require.NotEqual(t, peerID, notify("second", "shared"))
	require.Equal(t, peerID, notify("first", "retry"))
}

func postPluginWebhook(t *testing.T, addr, target, key, deliveryID, body string, want int) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/api/plugin-webhooks/"+target, strings.NewReader(body))
	require.NoError(t, err)
	ts := fmt.Sprint(time.Now().Unix())
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "v1\n%s\n%s\n%s\n%s", target, ts, deliveryID, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kontora-Delivery-ID", deliveryID)
	req.Header.Set("X-Kontora-Timestamp", ts)
	req.Header.Set("X-Kontora-Signature", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, want, resp.StatusCode, "%s", data)
	if want != http.StatusAccepted {
		return ""
	}
	var accepted pluginwire.EventAcceptance
	require.NoError(t, json.Unmarshal(data, &accepted))
	require.NotEmpty(t, accepted.EventID)
	return accepted.EventID
}

func TestPluginWebhookReceiptAfterReload(t *testing.T) {
	h := newReloadHarness(t)
	t.Setenv("OLD_HOOK_KEY", "old-key")
	t.Setenv("NEW_HOOK_KEY", "new-key")
	script := writePluginEventScript(t, `
return require('kontora').plugin{name='ci',api_version=2,
  permissions={'events.subscribe:build','events.subscribe:release'},
  topics={build={version=1,fields={{name='commit',type='string',required=true}}},
          release={version=1,fields={{name='tag',type='string',required=true}}}},
  subscriptions={{id='build',topic='build',durable=true,handle=function() end},
                 {id='release',topic='release',durable=true,handle=function() end}}}`)
	cfg := h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
plugins_dir: %q
plugins:
  ci:
    package: %q
    grants: ['events.subscribe:build','events.subscribe:release']
    webhooks:
      updates: {subscription: build, secret_env: OLD_HOOK_KEY}
`, t.TempDir(), script)})
	d := h.newDaemonWithConfig(t, cfg)
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	post := func(key, id, body string, want int) string {
		t.Helper()
		return postPluginWebhook(t, srv.Addr(), "ci/updates", key, id, body, want)
	}
	const original = `{"commit":"abc"}`
	id := post("old-key", "one", original, http.StatusAccepted)
	h.writeConfig(t, strings.Replace(cfg, "subscription: build, secret_env: OLD_HOOK_KEY", "subscription: release, secret_env: NEW_HOOK_KEY", 1))
	require.NoError(t, d.reloadConfig())
	post("old-key", "one", original, http.StatusUnauthorized)
	require.Equal(t, id, post("new-key", "one", original, http.StatusAccepted))
	post("new-key", "one", `{"commit":"xyz"}`, http.StatusConflict)
	post("new-key", "two", original, http.StatusBadRequest)
	second := post("new-key", "two", `{"tag":"v1"}`, http.StatusAccepted)
	rows, err := d.pluginJournal.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, id, rows[0].Event.ID)
	require.Equal(t, "ci/build", rows[0].Subscription)
	require.Equal(t, second, rows[1].Event.ID)
	require.Equal(t, "ci/release", rows[1].Subscription)
}
