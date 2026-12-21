package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type notificationPluginRegistry struct {
	fakePluginRegistry
	deliver func(pluginwire.Channel, pluginwire.Event) error
}

func (r *notificationPluginRegistry) Deliver(_ context.Context, ch pluginwire.Channel, e pluginwire.Event) error {
	return r.deliver(ch, e)
}

func TestPluginNotifications(t *testing.T) {
	const secret = "xoxb-123"
	t.Setenv("KONTORA_TEST_PLUGIN_TOKEN", secret)
	for _, tt := range []struct {
		name     string
		waiting  bool
		status   string
		failure  error
		recover  bool
		attempts int
		result   string
		log      string
	}{
		{name: "status recovers", failure: errors.New("try again"), recover: true, attempts: 2, result: notify.ResultOK, log: "notification sent"},
		{name: "question", waiting: true, attempts: 1, result: notify.ResultOK, log: "notification sent"},
		{name: "custom waiting status", status: notify.StatusWaiting, attempts: 1, result: notify.ResultOK, log: "notification sent"},
		{name: "no runtime", failure: registry.ErrUnavailable, attempts: 2, result: notify.ResultFailed, log: "plugin unavailable"},
		{name: "route refused", failure: registry.ErrNotificationRouteChanged, attempts: 1, result: notify.ResultStoppedOnReload, log: "notification stopped on reload"},
		{name: "permanent error with secret", failure: &pluginwire.CallError{Permanent: true, Err: errors.New("invalid token " + secret + ": " + secret)}, attempts: 1, result: notify.ResultFailed, log: "invalid token [redacted]: [redacted]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			logs := &syncBuffer{}
			var events []pluginwire.Event
			var channels []pluginwire.Channel
			fake := &notificationPluginRegistry{deliver: func(ch pluginwire.Channel, e pluginwire.Event) error {
				channels = append(channels, ch)
				events = append(events, e)
				if tt.recover && len(events) > 1 {
					return nil
				}
				return tt.failure
			}}
			with := json.RawMessage(`{"room":"testing"}`)
			cfg := h.cfg
			cfg.Notifications = config.Notifications{
				Attempts: new(2), Backoff: config.Duration{Duration: time.Millisecond},
				Channels: map[string]config.NotifyChannel{"team": {Type: "fake/post", With: with, SecretEnv: "KONTORA_TEST_PLUGIN_TOKEN"}},
			}
			d, collect := h.newMetricsDaemon(cfg, WithPluginRegistry(fake), WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
			stop := runDaemon(t, d)

			f := notify.Fields{Title: "Example", Stage: "code", Branch: "topic", RepoPath: "/repo", Project: "demo", Summary: "summary", LastError: "last error"}
			want := pluginwire.Event{
				Kind: "status", Ticket: "n-1", From: "in_progress", To: "done",
				Title: f.Title, Stage: f.Stage, Branch: f.Branch, RepoPath: f.RepoPath,
				Project: f.Project, Summary: f.Summary, LastError: f.LastError,
				Text: "n-1: done (was in_progress)\nExample\nproject: demo | stage: code | branch: topic\nlast error\nsummary",
			}
			if tt.waiting {
				f.Question = "Which one?"
				want.Kind, want.From, want.To, want.Question = "waiting", "", notify.StatusWaiting, f.Question
				want.Text = "n-1: waiting\nExample\nproject: demo | stage: code | branch: topic\nWhich one?\nlast error\nsummary"
				d.notifier.Waiting("n-1", []string{notify.StatusWaiting}, []string{"team"}, f)
			} else {
				if tt.status != "" {
					want.To = tt.status
					want.Text = strings.Replace(want.Text, ": done", ": "+tt.status, 1)
				}
				obs := notify.Observation{Origin: notify.OriginDaemon, ID: "n-1", Status: "in_progress", Want: []string{want.To}, Channels: []string{"team"}, Fields: f}
				d.notifier.Observe(obs)
				obs.Status = want.To
				d.notifier.Observe(obs)
			}
			require.Eventually(t, func() bool { return strings.Contains(logs.String(), tt.log) }, 2*time.Second, 5*time.Millisecond)
			stop()

			require.Len(t, events, tt.attempts)
			assert.False(t, events[0].At.IsZero())
			want.At = events[0].At
			for i, event := range events {
				assert.Equal(t, want, event)
				assert.Equal(t, pluginwire.Channel{Name: "team", Type: "fake/post", Settings: with, Secret: secret}, channels[i])
			}
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "fake", TicketID: "n-1"})
			require.NoError(t, err)
			require.Len(t, history.Attempts, tt.attempts)
			last := history.Attempts[0]
			assert.Equal(t, tt.attempts, last.Attempt)
			assert.True(t, last.RetryAt.IsZero())
			if tt.result == notify.ResultOK {
				assert.Equal(t, pluginwire.Accepted, last.Decision)
				assert.Equal(t, pluginwire.OK, last.Outcome)
			} else {
				assert.Equal(t, pluginwire.Stopped, last.Decision)
				assert.True(t, last.Failed)
			}
			if tt.attempts == 2 {
				first := history.Attempts[1]
				assert.Equal(t, pluginwire.Retry, first.Decision)
				assert.NotEqual(t, last.TraceID, first.TraceID)
				assert.False(t, first.RetryAt.IsZero())
			}
			assert.NotContains(t, logs.String(), secret)
			metric := collect()["kontora.notifications.sent"]
			assert.Equal(t, map[string]int64{tt.result: 1}, sumByAttr(t, metric, "result"))
			assert.Equal(t, map[string]int64{"team": 1}, sumByAttr(t, metric, "channel"))
		})
	}
}

func TestPluginNotificationTracePrivacy(t *testing.T) {
	t.Setenv("KONTORA_TEST_PLUGIN_TOKEN", "private-token")
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "chat.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k = require('kontora')
return k.plugin {
  name = 'chat', version = '1',
  channels = {{type = 'post', secret = true, settings = {{name = 'room', type = 'string', required = true}},
    deliver = function(channel, event)
      error(k.retry_after('25ms', 'private-error ' .. channel.secret .. ' ' .. channel.settings.room .. ' ' .. event.text))
    end}},
}`), 0o600))
	mp, collect := h.manualMetrics()
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins: {chat: {path: %q}}
notifications:
  attempts: 2
  backoff: 1ms
  channels:
    team: {type: chat/post, secret_env: KONTORA_TEST_PLUGIN_TOKEN, with: {room: private-room}}
`, path)}), WithMeterProvider(mp))
	stop := runDaemon(t, d)
	d.notifier.Waiting("n-1", []string{notify.StatusWaiting}, []string{"team"}, notify.Fields{Question: "private-question"})
	require.Eventually(t, func() bool {
		return strings.Contains(h.logBuf.String(), "private-error [redacted] private-room")
	}, 5*time.Second, 5*time.Millisecond)
	stop()

	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "chat", TicketID: "n-1"})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	last, first := history.Attempts[0], history.Attempts[1]
	assert.Equal(t, pluginwire.Retry, first.Decision)
	assert.GreaterOrEqual(t, first.RetryAt.Sub(first.StartedAt), 25*time.Millisecond)
	assert.False(t, last.StartedAt.Before(first.RetryAt))
	assert.Equal(t, pluginwire.Stopped, last.Decision)
	assert.True(t, last.RetryAt.IsZero())
	for i, row := range history.Attempts {
		assert.Equal(t, pluginwire.Trigger{Plugin: "chat", Kind: "notification", Callback: "chat/post", TicketID: "n-1", Attempt: 2 - i}, row.Trigger)
		assert.Equal(t, pluginwire.Error, row.Outcome)
		assert.NotEmpty(t, row.InstallID)
		trace, err := d.pluginHistory.Trace(row.TraceID)
		require.NoError(t, err)
		assert.Contains(t, trace.PhasesMS, "registry_queue")
		data, err := json.Marshal(trace)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "private-")
	}
	data, err := json.Marshal(history)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "private-")
	assert.NotContains(t, fmt.Sprint(collect()), "private-")
}

func TestBundledSlackNotification(t *testing.T) {
	const id, ts, token = "kon-a1b2", "1730000000.000001", "test-bot-token"
	t.Setenv("KONTORA_TEST_SLACK_TOKEN", token)
	h := newReloadHarness(t)
	srv, requests := notifyWireServer(t, http.StatusOK, fmt.Sprintf(`{"ok":true,"ts":%q}`, ts))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins:
  slack:
    with: {api_url: %q}
notifications:
  default: [team]
  channels:
    team:
      type: slack/message
      secret_env: KONTORA_TEST_SLACK_TOKEN
      with: {channel: C0123ABCD}
`, t.TempDir(), srv.URL)}))
	runDaemon(t, d)
	h.writeTicket(id+".md", notifyTaskMD(h.testHarness, id, "todo", "one-stage", []string{"in_progress", "done"}, nil))
	h.waitForStatus(id+".md", ticket.StatusDone, 10*time.Second)
	require.Eventually(t, func() bool { return len(requests()) == 2 }, 5*time.Second, 10*time.Millisecond)

	for i, req := range requests() {
		assert.Equal(t, http.MethodPost, req.method)
		assert.Equal(t, "/chat.postMessage", req.path)
		assert.Equal(t, "Bearer "+token, req.header.Get("Authorization"))
		var body map[string]string
		require.NoError(t, json.Unmarshal(req.body, &body))
		assert.Equal(t, "C0123ABCD", body["channel"])
		if i == 0 {
			assert.Contains(t, body["text"], id+": in_progress (was todo)")
			assert.NotContains(t, body, "thread_ts")
		} else {
			assert.Contains(t, body["text"], id+": done (was in_progress)")
			assert.Equal(t, ts, body["thread_ts"])
		}
	}
}

func TestSavePluginChannelCredentialWithMergedSettings(t *testing.T) {
	for _, mode := range []string{"none", "file"} {
		t.Run(mode, func(t *testing.T) {
			h := newReloadHarness(t)
			path := filepath.Join(t.TempDir(), "chat.lua")
			require.NoError(t, os.WriteFile(path, []byte(`
local k = require('kontora')
return k.plugin {
  name = 'chat', version = '1',
  channels = {{type = 'post', settings = {{name = 'room', type = 'string', required = true}},
    deliver = function() end}},
}`), 0o600))
			initial := h.yaml(configOpts{extra: fmt.Sprintf(`plugins: {chat: {path: %q}}
notifications:
  <<:
    channels:
      team:
        <<: {type: chat/post, secret_env: OLD_TOKEN, with: {room: dev}}
      alerts: {type: webhook, url: 'https://alerts.example.invalid'}
  default: [team, alerts]
`, path)})
			d := h.newDaemonWithConfig(t, initial)
			before := d.config().Notifications
			clearEnv := `        secret_env: ""` + "\n"
			file := ""
			if mode == "file" {
				file = filepath.Join(t.TempDir(), "token")
				require.NoError(t, os.WriteFile(file, []byte("new-token"), 0o600))
				clearEnv += fmt.Sprintf("        secret_file: %q\n", file)
			}
			updated := strings.Replace(initial, "      alerts:", clearEnv+"      alerts:", 1)
			require.NoError(t, d.PutRawConfigIf(updated, initial))
			want := before.Channels["team"]
			want.SecretEnv, want.SecretFile = "", file
			after := d.config().Notifications
			assert.Equal(t, want, after.Channels["team"])
			assert.Equal(t, before.Channels["alerts"], after.Channels["alerts"])
			assert.Equal(t, before.Default, after.Default)
		})
	}
}

func TestPluginNotificationReloadWithLua(t *testing.T) {
	for _, tt := range []struct {
		name, kind, field, value string
		fromWebhook, toWebhook   bool
	}{
		{name: "script only", kind: "post", field: "room", value: "dev"},
		{name: "script and channel", kind: "send", field: "queue", value: "prod"},
		{name: "Lua to webhook", toWebhook: true},
		{name: "webhook to Lua", kind: "post", field: "room", value: "dev", fromWebhook: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newReloadHarness(t)
			entered := make(chan string, 1)
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case entered <- r.URL.Path:
				default:
				}
				<-resume
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(oldServer.Close)
			defer release()
			srv, requests := notifyWireServer(t, http.StatusOK, "ok")
			script := func(kind, field, url, tail string) string {
				return fmt.Sprintf(`
local k = require('kontora')
return k.plugin {
  name = 'chat', version = '1',
  channels = {{type = %q, settings = {{name = %q, type = 'string', required = true}},
    deliver = function(channel, event)
      k.http.request {method = 'POST', url = %q .. '/' .. channel.settings[%q], body = k.json.encode(event)}
      %s
    end}, {type = 'private', secret = true, deliver = function() end}},
}`, kind, field, url, field, tail)
			}
			luaChannel := func(kind, field, value string) string {
				return fmt.Sprintf("{type: chat/%s, with: {%s: %s}}", kind, field, value)
			}
			webhook := func(url string) string { return fmt.Sprintf("{type: webhook, url: %q}", url) }
			yaml := func(path, channel string) string {
				return h.yaml(configOpts{extra: fmt.Sprintf(`plugins: {chat: {path: %q}}
notifications:
  attempts: 2
  backoff: 1ms
  channels:
    team: %s
`, path, channel)})
			}
			path := filepath.Join(t.TempDir(), "chat.lua")
			require.NoError(t, os.WriteFile(path, []byte(script("post", "room", oldServer.URL, "error('try again')")), 0o600))
			initial, oldPath := luaChannel("post", "room", "dev"), "/dev"
			if tt.fromWebhook {
				initial, oldPath = webhook(oldServer.URL), "/"
			}
			logs := &syncBuffer{}
			d := h.newDaemonWithConfig(t, yaml(path, initial), WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
			payload, err := json.Marshal(d.GetConfig())
			require.NoError(t, err)
			var info map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(payload, &info))
			assert.JSONEq(t, `[
				{"type":"chat/post","plugin":"chat","secret":false,"fields":[{"name":"room","type":"string","required":true}]},
				{"type":"chat/private","plugin":"chat","secret":true,"fields":[]}
			]`, string(info["channel_types"]))
			runDaemon(t, d)
			state := d.notifier.(liveNotifier).state
			channel := func() notify.Channel {
				state.mu.Lock()
				defer state.mu.Unlock()
				return state.channels["team"].channel
			}
			original := channel()
			send := func(id string) {
				obs := notify.Observation{Origin: notify.OriginDaemon, ID: id, Status: "todo", Want: []string{"done"}, Channels: []string{"team"}}
				d.notifier.Observe(obs)
				obs.Status = "done"
				d.notifier.Observe(obs)
			}
			send("retry")
			select {
			case got := <-entered:
				require.Equal(t, oldPath, got)
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for the first request to the old route at %q", oldPath)
			}
			send("queued")

			replacement := webhook(srv.URL)
			if !tt.toWebhook {
				if tt.kind != "post" {
					path = filepath.Join(filepath.Dir(path), "next.lua")
				}
				require.NoError(t, atomicWriteFile(path, []byte(script(tt.kind, tt.field, srv.URL, "")), 0o600))
				replacement = luaChannel(tt.kind, tt.field, tt.value)
			}
			if replacement != initial {
				h.writeConfigAtomic(t, yaml(path, replacement))
			}
			require.NoError(t, d.reloadConfig())
			if replacement == initial {
				assert.Same(t, original.(pluginChannel).channel, channel().(pluginChannel).channel,
					"script reload must reuse the resolved channel definition")
			}
			release()

			require.Eventually(t, func() bool {
				return strings.Contains(logs.String(), `msg="notification sent" channel=team ticket=queued`)
			}, 5*time.Second, 5*time.Millisecond, "%s", logs.String())
			got := requests()
			require.Len(t, got, 1)
			assert.Equal(t, "/"+tt.value, got[0].path)
			var event pluginwire.Event
			require.NoError(t, json.Unmarshal(got[0].body, &event))
			if !tt.toWebhook {
				assert.Equal(t, notify.EventStatus, event.Kind)
			}
			assert.Equal(t, "queued: done (was todo)", event.Text)
			assert.Contains(t, logs.String(), `msg="notification stopped on reload" channel=team ticket=retry`)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "retry"})
			require.NoError(t, err)
			if tt.fromWebhook {
				assert.Empty(t, history.Attempts)
			} else {
				require.Len(t, history.Attempts, 1)
				assert.Equal(t, pluginwire.Stopped, history.Attempts[0].Decision)
				assert.True(t, history.Attempts[0].RetryAt.IsZero())
			}
		})
	}
}
