package observe

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginHistoryRetention(t *testing.T) {
	r := New(nil)
	trigger := pluginwire.Trigger{Plugin: "ci", Kind: "probe"}
	var active []*Collector
	for range maxActive {
		ctx, c := r.Start(t.Context(), trigger)
		require.Same(t, c, From(ctx))
		active = append(active, c)
	}
	_, excess := r.Start(t.Context(), trigger)
	require.Nil(t, excess)
	excess.Finish(pluginwire.Resolution{})
	for _, c := range active {
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Pending})
	}
	first, err := r.History(pluginwire.HistoryQuery{Limit: 1})
	require.NoError(t, err)
	require.EqualValues(t, 1, first.Omitted)
	require.NotEmpty(t, first.NextCursor)
	for range maxAttempts {
		_, c := r.Start(t.Context(), trigger)
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded})
	}
	require.Len(t, r.entries, maxAttempts)
	require.EqualValues(t, maxActive, r.evicted)
	_, err = r.History(pluginwire.HistoryQuery{Cursor: first.NextCursor})
	require.ErrorIs(t, err, ErrExpired)
	_, err = r.Trace(first.NextCursor)
	require.ErrorIs(t, err, ErrExpired)
	long := strings.Repeat("a", 512)
	trigger.Callback = long + "/" + long
	trigger.TicketID, trigger.Workflow, trigger.ExecutionID, trigger.NodeID = long, long, long, long
	trigger.InvocationID, trigger.WaitID, trigger.EventID = long, long, long
	for range maxAttempts {
		ctx, c := r.Start(t.Context(), trigger)
		c.Runtime(long, long)
		for range maxHost {
			c.Host(ctx, "tickets.get", time.Second, pluginwire.OK, 0)
		}
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Accepted})
	}
	require.Less(t, len(r.entries), maxAttempts)
	require.LessOrEqual(t, r.bytes, maxBytes)
	require.Positive(t, r.bytes)
}

func TestPluginHistoryUnreadFailureEvicted(t *testing.T) {
	r := New(nil)
	add := func(decision pluginwire.Reason) {
		_, c := r.Start(t.Context(), pluginwire.Trigger{Plugin: "ci"})
		c.Finish(pluginwire.Resolution{Decision: decision})
	}
	add(pluginwire.Failed)
	for range maxAttempts - 2 {
		add(pluginwire.Accepted)
	}
	add(pluginwire.Failed)
	q := pluginwire.HistoryQuery{Limit: 1, Failures: true}
	first, err := r.History(q)
	require.NoError(t, err)
	require.NotEmpty(t, first.NextCursor)
	q.Cursor = first.NextCursor
	add(pluginwire.Accepted)
	_, err = r.History(q)
	require.ErrorIs(t, err, ErrExpired)
}

func TestPluginHistoryIdentifiers(t *testing.T) {
	r := New(nil)
	const url = "https://example.invalid/?token=secret"
	// Lua strings can point into a much larger script or result.
	part := strings.Repeat("x", 20<<20)[:3]
	_, c := r.Start(t.Context(), pluginwire.Trigger{
		Plugin: part, Kind: "probe", Callback: "ci/check", TicketID: url, Workflow: url,
		ExecutionID: url, NodeID: url, InvocationID: url, WaitID: url, EventID: url,
	})
	c.Runtime(part, url)
	c.Finish(pluginwire.Resolution{Decision: pluginwire.Released, Port: part, Policy: url})
	h, err := r.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Len(t, h.Attempts, 1)
	a := h.Attempts[0]
	require.Equal(t, pluginwire.Trigger{Plugin: part, Kind: "probe", Callback: "ci/check"}, a.Trigger)
	require.Empty(t, a.Version)
	require.Empty(t, a.Policy)
	for _, field := range []string{a.Plugin, a.InstallID, a.Port} {
		require.Equal(t, part, field)
		require.False(t, unsafe.StringData(part) == unsafe.StringData(field))
	}
	trace, err := r.Trace(a.TraceID)
	require.NoError(t, err)
	require.Equal(t, a, trace.Attempt)
}

func TestPluginHistoryIsolation(t *testing.T) {
	r := New(nil)
	ctx, c := r.Start(t.Context(), pluginwire.Trigger{Plugin: "ci", RequestID: "https://secret"})
	c.Host(ctx, "secret", time.Second, pluginwire.Denied, 0)
	for range maxHost {
		c.Host(ctx, "tickets.get", time.Second, pluginwire.OK, 0)
	}
	c.Outcome(pluginwire.OK)
	c.Finish(pluginwire.Resolution{Decision: pluginwire.Discarded})
	h, err := r.History(pluginwire.HistoryQuery{Failures: true})
	require.NoError(t, err)
	require.Len(t, h.Attempts, 1)
	id := h.Attempts[0].TraceID
	before, err := r.Trace(id)
	require.NoError(t, err)
	require.Empty(t, before.RequestID)
	require.Len(t, before.Host, maxHost)
	require.Equal(t, "other", before.Host[0].Operation)
	require.Equal(t, 1, before.HostOmitted)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			_, other := r.Start(ctx, pluginwire.Trigger{Plugin: "other"})
			c.Host(ctx, "http", time.Second, pluginwire.Error, 500)
			c.Finish(pluginwire.Resolution{Decision: pluginwire.Accepted})
			other.Finish(pluginwire.Resolution{Decision: pluginwire.Accepted})
			snapshot, err := r.Trace(id)
			if err != nil {
				t.Error(err)
				return
			}
			snapshot.PhasesMS["host"] = 0
			snapshot.Host[0].Operation = "changed"
			if _, err := r.History(pluginwire.HistoryQuery{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	after, err := r.Trace(id)
	require.NoError(t, err)
	require.Equal(t, before, after)
	h, err = r.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Len(t, h.Attempts, 33)
	other, err := r.Trace(h.Attempts[0].TraceID)
	require.NoError(t, err)
	require.Empty(t, other.Host)
}
