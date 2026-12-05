package slack_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestBundledDescriptor(t *testing.T) {
	require.Contains(t, bundled.Names(), "slack")
	stateDir := t.TempDir()
	disk, err := configload.LoadScript(t.Context(), "slack", "plugin.lua", stateDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, disk.Runtime.Close(context.Background())) })
	embedded, err := configload.LoadScript(t.Context(), "slack", "", stateDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, embedded.Runtime.Close(context.Background())) })

	assert.Equal(t, disk.Descriptor, embedded.Descriptor)
}

func TestDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, body, retryAfter, wantErr string
		status                          int
		permanent                       bool
		delay                           time.Duration
	}{
		{name: "success", body: `{"ok":true,"ts":"1730000000.000001"}`},
		{name: "unknown channel", body: `{"ok":false,"error":"channel_not_found"}`, wantErr: "channel_not_found", permanent: true},
		{name: "not in channel", body: `{"ok":false,"error":"not_in_channel"}`, wantErr: "not_in_channel", permanent: true},
		{name: "invalid auth", body: `{"ok":false,"error":"invalid_auth"}`, wantErr: "invalid_auth", permanent: true},
		{name: "internal error", body: `{"ok":false,"error":"internal_error"}`, wantErr: "internal_error"},
		{name: "locked thread", body: `{"ok":false,"error":"restricted_action_thread_locked"}`, wantErr: "restricted_action_thread_locked", permanent: true},
		{name: "reply rejected", body: `{"ok":false,"error":"cannot_reply_to_message"}`, wantErr: "cannot_reply_to_message", permanent: true},
		{name: "missing error code", body: `{"ok":false}`, wantErr: "ok=false without a string error code"},
		{name: "non-string error code", body: `{"ok":false,"error":42}`, wantErr: "ok=false without a string error code"},
		{name: "missing ok", body: `{}`, wantErr: "missing boolean ok"},
		{name: "string ok", body: `{"ok":"true"}`, wantErr: "missing boolean ok"},
		{name: "HTTP rate limit", status: http.StatusTooManyRequests, body: "too many requests", retryAfter: "30", wantErr: "rate limited", delay: 30 * time.Second},
		{name: "API rate limit", body: `{"ok":false,"error":"ratelimited"}`, retryAfter: "12", wantErr: "ratelimited", delay: 12 * time.Second},
		{name: "rate limit without delay", status: http.StatusTooManyRequests, wantErr: "rate limited"},
		{name: "HTTP unauthorized", status: http.StatusUnauthorized, wantErr: "HTTP 401", permanent: true},
		{name: "HTTP server error", status: http.StatusServiceUnavailable, wantErr: "HTTP 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/chat.postMessage", r.URL.Path)
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				assert.Equal(t, "Bearer test-bot-token", r.Header.Get("Authorization"))
				var body map[string]any
				if assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
					assert.Equal(t, map[string]any{"channel": "C0123ABCD", "text": "A &amp; B &lt; C &gt; D"}, body)
				}
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			p := loadSlack(t, t.TempDir())
			err := p.Deliver(t.Context(), slackChannel(srv.URL+"/api/", "C0123ABCD", false), pluginwire.Event{
				Ticket: "kon-a1b2", Text: "A & B < C > D",
			})
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			var callErr *lua.CallError
			require.ErrorAs(t, err, &callErr)
			assert.Equal(t, tc.permanent, callErr.Permanent)
			assert.Equal(t, tc.delay, callErr.RetryAfter)
		})
	}
}

func TestThreads(t *testing.T) {
	const ticketID, channelID = "kon-a1b2", "C0123ABCD"
	const originalTS, replacementTS = "1730000000.000001", "1730000000.000002"
	steps := []struct {
		name, ticket, channel, wantThread, responseTS string
		reload, expire, disableThread                 bool
	}{
		{name: "parent", ticket: ticketID, channel: channelID, responseTS: originalTS},
		{name: "reply", ticket: ticketID, channel: channelID, wantThread: originalTS},
		{name: "reply after reload", ticket: ticketID, channel: channelID, reload: true, wantThread: originalTS},
		{name: "separate ticket", ticket: "kon-other", channel: channelID, responseTS: "1730000000.000003"},
		{name: "separate channel", ticket: ticketID, channel: "COTHER", responseTS: "1730000000.000004"},
		{name: "threads disabled", ticket: ticketID, channel: channelID, disableThread: true},
		{name: "parent after expiry", ticket: ticketID, channel: channelID, expire: true, responseTS: replacementTS},
		{name: "reply to new parent", ticket: ticketID, channel: channelID, wantThread: replacementTS},
	}
	var posts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(posts.Add(1)) - 1
		if !assert.Less(t, i, len(steps), "unexpected Slack request") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step := steps[i]
		var body map[string]string
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		want := map[string]string{"channel": step.channel, "text": step.name}
		if step.wantThread != "" {
			want["thread_ts"] = step.wantThread
		}
		assert.Equal(t, want, body)
		_, _ = fmt.Fprintf(w, `{"ok":true,"ts":%q}`, step.responseTS)
	}))
	t.Cleanup(srv.Close)

	stateDir := t.TempDir()
	statePath := filepath.Join(stateDir, "state.json")
	p := loadSlack(t, stateDir)
	for i, step := range steps {
		if step.reload {
			require.NoError(t, p.Close(t.Context()))
			p = loadSlack(t, stateDir)
		}
		if step.expire {
			threads := readThreads(t, statePath)
			require.Len(t, threads, 3)
			for _, thread := range threads {
				thread.(map[string]any)["created_at"] = time.Now().Add(-31 * 24 * time.Hour).Unix()
			}
			writeThreads(t, statePath, threads)
		}
		ch := slackChannel(srv.URL, step.channel, !step.disableThread)
		require.NoError(t, p.Deliver(t.Context(), ch, pluginwire.Event{Ticket: step.ticket, Text: step.name}), step.name)
		require.EqualValues(t, i+1, posts.Load(), step.name)
		if step.expire {
			assert.Len(t, readThreads(t, statePath), 1, "expired threads for other tickets and channels are also removed")
		}
	}
}

func TestThreadStateFailureAfterAcceptedPost(t *testing.T) {
	for _, tc := range []struct {
		name, response, warning string
		breakState              bool
	}{
		{"write fails", `{"ok":true,"ts":"1.0"}`, "could not save thread state", true},
		{"timestamp missing", `{"ok":true}`, "Slack chat.postMessage returned ok=true without a non-empty string in ts for the parent message", false},
		{"timestamp empty", `{"ok":true,"ts":""}`, "without a non-empty string in ts", false},
		{"timestamp not a string", `{"ok":true,"ts":1}`, "without a non-empty string in ts", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "slack")
			var posts atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				if tc.breakState {
					assert.NoError(t, os.Symlink("missing/path", dir))
				}
				_, _ = fmt.Fprint(w, tc.response)
			}))
			t.Cleanup(srv.Close)

			var log strings.Builder
			p := loadSlack(t, dir)
			p.Attach(slog.New(slog.NewTextHandler(&log, nil)), nil)
			err := p.Deliver(t.Context(), slackChannel(srv.URL, "C123", true), pluginwire.Event{Ticket: "kon-one", Text: "started"})
			require.NoError(t, err)
			assert.EqualValues(t, 1, posts.Load())
			assert.Contains(t, log.String(), tc.warning)
		})
	}
}

func TestMalformedThreadState(t *testing.T) {
	const channelID, ticketID, parentTS = "C123", "kon-valid", "1.0"
	threads := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		threads <- body["thread_ts"]
		_, _ = fmt.Fprint(w, `{"ok":true,"ts":"2.0"}`)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name       string
		threads    func(string) any
		wantThread string
	}{
		{"bad records", func(key string) any {
			return map[string]any{
				key:                 map[string]any{"ts": parentTS, "created_at": time.Now().Unix()},
				"missing date":      map[string]any{"ts": "3.0"},
				"wrong date type":   map[string]any{"ts": "4.0", "created_at": "recent"},
				"empty timestamp":   map[string]any{"ts": "", "created_at": time.Now().Unix()},
				"wrong record type": 10,
			}
		}, parentTS},
		{"bad map", func(string) any { return true }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			key, err := json.Marshal([]string{srv.URL + "/chat.postMessage", channelID, ticketID})
			require.NoError(t, err)
			writeThreads(t, path, tc.threads(string(key)))
			p := loadSlack(t, dir)
			require.NoError(t, p.Deliver(t.Context(), slackChannel(srv.URL, channelID, true), pluginwire.Event{Ticket: ticketID, Text: "updated"}))
			assert.Equal(t, tc.wantThread, <-threads)
			assert.Len(t, readThreads(t, path), 1)
		})
	}
}

func TestConcurrentParentsPreserveBothThreads(t *testing.T) {
	firstArrived, secondSaved := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		switch body["text"] {
		case "first parent":
			close(firstArrived)
			select {
			case <-secondSaved:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1.0"}`)
		case "second parent":
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"2.0"}`)
		case "first reply":
			assert.Equal(t, "1.0", body["thread_ts"])
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "second reply":
			assert.Equal(t, "2.0", body["thread_ts"])
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	first, second := loadSlack(t, dir), loadSlack(t, dir)
	channel := slackChannel(srv.URL, "C123", true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- first.Deliver(ctx, channel, pluginwire.Event{Ticket: "kon-first", Text: "first parent"})
	}()
	select {
	case <-firstArrived:
	case <-ctx.Done():
		t.Fatal("first request did not reach Slack")
	}
	require.NoError(t, second.Deliver(ctx, channel, pluginwire.Event{Ticket: "kon-second", Text: "second parent"}))
	close(secondSaved)
	require.NoError(t, <-done)
	assert.Len(t, readThreads(t, filepath.Join(dir, "state.json")), 2)
	require.NoError(t, first.Deliver(ctx, channel, pluginwire.Event{Ticket: "kon-first", Text: "first reply"}))
	require.NoError(t, second.Deliver(ctx, channel, pluginwire.Event{Ticket: "kon-second", Text: "second reply"}))
}

func writeThreads(t *testing.T, path string, threads any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"threads": threads})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func readThreads(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var state struct {
		Threads map[string]any `json:"threads"`
	}
	require.NoError(t, json.Unmarshal(data, &state))
	return state.Threads
}

func loadSlack(t *testing.T, stateDir string) *lua.Plugin {
	t.Helper()
	p, _, err := lua.Load(t.Context(), os.DirFS("."), "plugin.lua", lua.Options{StateDir: stateDir})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	return p
}

func slackChannel(apiURL, channel string, thread bool) lua.Channel {
	return lua.Channel{
		Type: "slack/message", Secret: "test-bot-token",
		Settings: json.RawMessage(fmt.Sprintf(`{"channel":%q,"thread":%t}`, channel, thread)),
		Plugin:   lua.PluginContext{Settings: json.RawMessage(fmt.Sprintf(`{"api_url":%q}`, apiURL))},
	}
}
