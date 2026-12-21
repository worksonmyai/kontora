package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestSSECursorAuth(t *testing.T) {
	srv, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, "secret", nil, "", slog.Default())
	require.NoError(t, err)
	for _, query := range []string{"cursor=1", "after=stale"} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/events?"+query, nil)
		w := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(w, r)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
	require.Nil(t, srv.broker.replay)

	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/events?cursor=1", nil)
	r.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"cursor":"`+srv.broker.cursor()+`"}`, w.Body.String())
	require.Empty(t, srv.broker.clients)
}

// The first flush sends the headers. Each subsequent flush completes one event.
// A negative count lets the handler close the stream after a reset.
func readSSEFrames(t *testing.T, b *SSEBroker, query, lastID string, count int, onFlush func(int)) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/events"+query, nil)
	if lastID != "" {
		r.Header.Set("Last-Event-ID", lastID)
	}
	frames := 0
	w := eventFlushWriter{ResponseRecorder: httptest.NewRecorder(), onFlush: func() {
		if onFlush != nil {
			onFlush(frames)
		}
		if frames == count {
			cancel()
		}
		frames++
	}}
	(&Server{broker: b}).handleSSE(w, r)
	require.NotErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
	return w.Body.String()
}

func wantSSEFrame(event, data, id string) string {
	return fmt.Sprintf("event: %s\ndata: %s\nid: %s\n\n", event, data, id)
}

func TestSSEReplayFollowsLive(t *testing.T) {
	b := NewSSEBroker()
	b.Broadcast(TicketEvent{Type: "plugins_updated"})
	require.Nil(t, b.replay)
	start := b.cursor()
	ticket := TicketInfo{ID: "t-1", Status: "open", Title: "a\nb"}
	b.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: ticket})
	one := b.cursor()
	b.Broadcast(TicketEvent{Type: "config_reloaded", Ticket: ticket})
	two := b.cursor()
	var three, four string
	got := readSSEFrames(t, b, "?after="+start, "", 4, func(n int) {
		switch n {
		case 0:
			b.Broadcast(TicketEvent{Type: "ticket_bot_actions_updated", Ticket: ticket})
			three = b.cursor()
		case 1:
			b.Broadcast(TicketEvent{Type: "plannotator_finished", Ticket: ticket, Outcome: "rework"})
			four = b.cursor()
		}
	})
	data, err := json.Marshal(ticket)
	require.NoError(t, err)
	tail := wantSSEFrame("ticket_bot_actions_updated", `{"id":"t-1"}`, three) +
		wantSSEFrame("plannotator_finished", `{"message":"","outcome":"rework","ticket_id":"t-1"}`, four)
	require.Equal(t, wantSSEFrame("ticket_updated", string(data), one)+wantSSEFrame("config_reloaded", `{}`, two)+tail, got)
	for _, query := range []string{"?after=" + start, ""} {
		require.Equal(t, tail, readSSEFrames(t, b, query, two, 2, nil))
	}
	got = readSSEFrames(t, b, "", "", 1, func(n int) {
		if n == 0 {
			b.Broadcast(TicketEvent{Type: "companion_updated"})
		}
	})
	require.Equal(t, "event: companion_updated\ndata: {}\n\n", got)
	for _, query := range []string{"?after=" + b.cursor(), ""} {
		got = readSSEFrames(t, b, query, "", 1, func(n int) {
			require.True(t, b.HasSubscribers())
			if n == 0 {
				b.Broadcast(TicketEvent{Type: "activity_updated", Ticket: ticket})
			}
		})
		require.False(t, b.HasSubscribers())
		want := "event: activity_updated\ndata: {\"id\":\"t-1\"}\n\n"
		if query != "" {
			want = wantSSEFrame("activity_updated", `{"id":"t-1"}`, b.cursor())
		}
		require.Equal(t, want, got)
	}
}

func TestSSEPluginStateLiveAndReplay(t *testing.T) {
	b := NewSSEBroker()
	start := b.cursor()
	var live, replay string
	got := readSSEFrames(t, b, "", "", 2, func(n int) {
		if n != 0 {
			return
		}
		for _, name := range []string{"ci", "ci-extra"} {
			b.Broadcast(TicketEvent{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: name}, Ticket: TicketInfo{ID: "private"}})
			data := `{"kind":"state","plugin":"` + name + `"}`
			live += "event: plugins_updated\ndata: " + data + "\n\n"
			replay += wantSSEFrame("plugins_updated", data, b.cursor())
		}
	})
	require.Equal(t, live, got)
	require.Equal(t, replay, readSSEFrames(t, b, "?after="+start, "", 2, nil))
}

func TestSSEServerTicketInvalidationLiveAndReplay(t *testing.T) {
	b := NewSSEBroker()
	start := b.cursor()
	const event = "server_ticket_invalidated"
	const data = `{"source":"server-studio","id":"epc-a"}`
	got := readSSEFrames(t, b, "", "", 1, func(n int) {
		if n == 0 {
			b.Broadcast(TicketEvent{Type: event, Ticket: TicketInfo{Source: "server-studio", ID: "epc-a", Title: "Private"}})
		}
	})
	require.Equal(t, "event: "+event+"\ndata: "+data+"\n\n", got)
	require.Equal(t, wantSSEFrame(event, data, b.cursor()), readSSEFrames(t, b, "?after="+start, "", 1, nil))
}

func TestSSEReplayIdleReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewSSEBroker()
		srv := &Server{broker: b}
		start := b.cursor()
		b.Broadcast(TicketEvent{Type: "config_reloaded"})
		first := wantSSEFrame("config_reloaded", `{}`, b.cursor())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		readers := []*httptest.ResponseRecorder{httptest.NewRecorder(), httptest.NewRecorder()}
		for _, w := range readers {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/events?after="+start, nil)
			go srv.handleSSE(w, r)
		}
		synctest.Wait()
		for _, w := range readers {
			require.Equal(t, first, w.Body.String())
		}
		b.Broadcast(TicketEvent{Type: "plugins_updated"})
		synctest.Wait()
		cancel()
		synctest.Wait()
		for _, w := range readers {
			require.Equal(t, first+wantSSEFrame("plugins_updated", `{}`, b.cursor()), w.Body.String())
		}
	})
}

func TestSSEStartupSnapshot(t *testing.T) {
	b := NewSSEBroker()
	config := httptest.NewRecorder()
	(&Server{broker: b, svc: &mockService{}}).handleConfig(config, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	cursor := config.Header().Get("X-Kontora-Event-Cursor")
	require.Equal(t, b.cursor(), cursor)
	b.Broadcast(TicketEvent{Type: "plugins_updated"})
	got := readSSEFrames(t, b, "?startup=1&after="+cursor, "", 2, nil)
	require.Equal(t, "event: plugins_updated\ndata: {}\nid: "+b.cursor()+"\n\nevent: caught_up\ndata: {}\n\n", got)
}

const resetSSEFrame = "event: reset\ndata: {}\n\n"

func TestSSEReplayInvalidCursor(t *testing.T) {
	b := NewSSEBroker()
	cursor := b.cursor()
	generation, _, _ := strings.Cut(cursor, ".")
	require.Equal(t, resetSSEFrame, readSSEFrames(t, NewSSEBroker(), "", cursor, -1, nil))
	for _, tc := range []struct{ name, query, header string }{
		{"empty", "?after=", ""},
		{"invalid escape", "?after=%zz", ""},
		{"duplicate", "?after=" + cursor + "&after=" + cursor, ""},
		{"other daemon", "?after=" + NewSSEBroker().cursor(), ""},
		{"future", "?after=" + generation + ".1", ""},
		{"leading zero", "?after=" + generation + ".00", ""},
		{"overflow", "?after=" + generation + ".18446744073709551616", ""},
		{"bad header overrides query", "?after=" + cursor, "bad-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, resetSSEFrame, readSSEFrames(t, b, tc.query, tc.header, -1, nil))
		})
	}
}

func TestSSEReplayGap(t *testing.T) {
	large := strings.Repeat("x", sseReplayBytes/2)
	for _, tc := range []struct {
		name   string
		count  int
		ticket TicketInfo
	}{
		{"count", sseReplayCount + 1, TicketInfo{}},
		{"bytes", 2, TicketInfo{Title: large}},
		{"oversized event", 1, TicketInfo{Title: large + large}},
		{"encoding error", 1, TicketInfo{UpdatedAt: new(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewSSEBroker()
			start := b.cursor()
			for range tc.count {
				b.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: tc.ticket})
			}
			fresh := b.cursor()
			b.Broadcast(TicketEvent{Type: "plugins_updated"})
			require.Equal(t, wantSSEFrame("plugins_updated", `{}`, b.cursor()), readSSEFrames(t, b, "?after="+fresh, "", 1, nil))
			require.Equal(t, resetSSEFrame, readSSEFrames(t, b, "?after="+start, "", -1, nil))
		})
	}
}

func TestSSEReplaySlowReader(t *testing.T) {
	b := NewSSEBroker()
	start := b.cursor()
	b.Broadcast(TicketEvent{Type: "config_reloaded"})
	one := b.cursor()
	got := readSSEFrames(t, b, "?after="+start, "", -1, func(n int) {
		if n == 1 {
			for range sseReplayCount + 1 {
				b.Broadcast(TicketEvent{Type: "plugins_updated"})
			}
		}
	})
	require.Equal(t, wantSSEFrame("config_reloaded", `{}`, one)+resetSSEFrame, got)
}

func TestSSEReplayConcurrentBroadcasts(t *testing.T) {
	b := NewSSEBroker()
	ordinary, unsubscribe := b.Subscribe()
	defer unsubscribe()
	start := b.cursor()
	var wg sync.WaitGroup
	for i := range sseReplayCount {
		wg.Go(func() {
			b.Broadcast(TicketEvent{Type: "ticket_bot_actions_updated", Ticket: TicketInfo{ID: fmt.Sprint(i)}})
		})
	}
	wg.Wait()
	got := readSSEFrames(t, b, "?after="+start, "", sseReplayCount, nil)
	frames := strings.Split(strings.TrimSuffix(got, "\n\n"), "\n\n")
	require.Len(t, frames, sseReplayCount)
	for _, frame := range frames {
		require.Contains(t, frame, `data: {"id":"`+(<-ordinary).Ticket.ID+`"}`)
	}
}
