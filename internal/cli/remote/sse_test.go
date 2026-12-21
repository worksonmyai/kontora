package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestSSEConnectionNotificationsPrecedeEvents(t *testing.T) {
	var opens atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := opens.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: ticket_updated\ndata: {\"id\":\"subject\",\"attempt\":%d}\n\n", n)
		w.(http.Flusher).Flush()
		if n > 1 {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := New(srv.URL, "").Subscribe(ctx)
	for _, want := range []string{SSEConnected, "ticket_updated", SSEDisconnected, SSEConnected, "ticket_updated"} {
		select {
		case event := <-events:
			require.Equal(t, want, event.Type)
			if want != "ticket_updated" {
				require.Empty(t, event.Ticket.ID)
			} else {
				require.Equal(t, "subject", event.Ticket.ID)
				require.Equal(t, int(opens.Load()), event.Ticket.Attempt)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing stream notification or event")
		}
	}
}

func TestSSEPluginChangesAreNotTickets(t *testing.T) {
	data, err := os.ReadFile("../../pluginwire/testdata/plugin_changes.json")
	require.NoError(t, err)
	var frames map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &frames))
	frames["malformed"] = json.RawMessage(`{"kind":"state","plugin":42}`)
	cases := []struct{ name, kind, plugin string }{
		{"state", "state", "ci"}, {"second", "state", "docs"}, {"other", "state", "ci-extra"},
		{"spoofed", "state", "ci"}, {"catalog", "", ""}, {"unknown", "future", "ci"},
		{"missing", "state", ""}, {"invalid", "state", "ci/panel"}, {"malformed", "", ""},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i, tc := range cases {
			_, _ = fmt.Fprintf(w, "event: plugins_updated\ndata: %s\nid: cursor.%d\n\n", frames[tc.name], i)
		}
	}))
	t.Cleanup(srv.Close)
	events := New(srv.URL, "").Subscribe(t.Context())
	require.Equal(t, SSEConnected, (<-events).Type)
	for _, tc := range cases {
		select {
		case ev := <-events:
			require.Equal(t, web.TicketEvent{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: tc.kind, Plugin: tc.plugin}}, ev, tc.name)
		case <-time.After(time.Second):
			t.Fatalf("missing %s event", tc.name)
		}
	}
}

func TestSSEBackpressureCancelsWithoutDroppingBufferedEvents(t *testing.T) {
	sent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 256 {
			_, _ = fmt.Fprintf(w, "event: ticket_updated\ndata: {\"id\":\"subject\",\"attempt\":%d}\n\n", i)
		}
		w.(http.Flusher).Flush()
		close(sent)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := New(srv.URL, "").Subscribe(ctx)
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("server did not send burst")
	}
	require.Eventually(t, func() bool { return len(events) == cap(events) }, time.Second, time.Millisecond)
	select {
	case event := <-events:
		require.Equal(t, SSEConnected, event.Type)
	case <-time.After(time.Second):
		t.Fatal("missing connection notification")
	}
	for i := range 128 {
		select {
		case event := <-events:
			require.Equal(t, i, event.Ticket.Attempt)
		case <-time.After(time.Second):
			t.Fatal("client dropped a ticket event")
		}
	}
	require.Eventually(t, func() bool { return len(events) == cap(events) }, time.Second, time.Millisecond)
	cancel()
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-time.After(time.Second):
			t.Fatal("blocked stream delivery ignored cancellation")
		}
	}
}
