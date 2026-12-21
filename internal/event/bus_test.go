package event

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for consumer")
		var zero T
		return zero
	}
}

func TestObserve(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seed   string
		status string
		forget bool
		kind   Kind
		from   string
		write  PluginWrite
		plugin string
	}{
		{name: "startup seeds without publishing", seed: "todo"},
		{name: "ticket appears", status: "todo", kind: TicketCreated},
		{name: "plugin creation", status: "todo", kind: TicketCreated, write: PluginWrite{"writer", TicketCreated}, plugin: "writer"},
		{name: "plugin changes status on an unseen ticket", status: "done", kind: TicketCreated, write: PluginWrite{"writer", StatusChanged}},
		{name: "status changes", seed: "todo", status: "done", kind: StatusChanged, from: "todo"},
		{name: "plugin changes status", seed: "todo", status: "done", kind: StatusChanged, from: "todo", write: PluginWrite{"writer", StatusChanged}, plugin: "writer"},
		{name: "creation provenance does not mark status", seed: "todo", status: "done", kind: StatusChanged, from: "todo", write: PluginWrite{"writer", TicketCreated}},
		{name: "status stays the same", seed: "todo", status: "todo", write: PluginWrite{"writer", StatusChanged}},
		{name: "forgotten ticket reappears", seed: "todo", forget: true, status: "todo", kind: TicketCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := New(Options{})
			defer b.Stop()
			out := make(chan Event, 4)
			b.SetConsumers([]Consumer{{Name: "test", Handle: func(_ context.Context, e Event) error { out <- e; return nil }}})
			if tc.seed != "" {
				b.Observe(Event{TicketID: "test-1", To: tc.seed}, PluginWrite{})
			}
			b.Publish(Event{ID: "before-start", Kind: WorktreeRemoved})
			b.Start(t.Context())
			if tc.forget {
				b.Forget("test-1")
			}
			if tc.status != "" {
				b.Observe(Event{TicketID: "test-1", To: tc.status, Project: "acme"}, tc.write)
			}
			b.Publish(Event{ID: "end", Kind: WorktreeRemoved})
			if tc.kind != "" {
				got := receive(t, out)
				require.NotEmpty(t, got.ID)
				require.False(t, got.At.IsZero())
				require.Equal(t, Event{
					ID: got.ID, At: got.At, Kind: tc.kind, TicketID: "test-1",
					From: tc.from, To: tc.status, Project: "acme", ViaPlugin: tc.plugin != "", Plugin: tc.plugin,
				}, got)
			}
			require.Equal(t, "end", receive(t, out).ID)
		})
	}
}

func TestQueueOverflowAndReload(t *testing.T) {
	var mu sync.Mutex
	results := map[string]int64{}
	b := New(Options{OnResult: func(name, result string, count int64) {
		mu.Lock()
		defer mu.Unlock()
		results[name+":"+result] += count
	}})
	defer b.Stop()

	entered := make(chan Event, 1)
	release := make(chan struct{})
	oldOut, newOut, fastOut := make(chan string, queueCapacity), make(chan string, 1), make(chan Event, 1)
	slow := Consumer{Name: "slow", Handle: func(ctx context.Context, e Event) error {
		if e.TicketID == "block" {
			entered <- e
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return errors.New("test failure")
		}
		oldOut <- e.ID
		return nil
	}}
	fast := Consumer{
		Name:   "fast",
		Accept: func(e Event) bool { return e.TicketID == "block" },
		Handle: func(_ context.Context, e Event) error { fastOut <- e; return nil },
	}
	b.SetConsumers([]Consumer{slow, fast})
	b.Start(t.Context())
	b.Publish(Event{Kind: WorktreeRemoved, TicketID: "block"})
	require.Equal(t, receive(t, entered), receive(t, fastOut))
	before := b.QueueStats("slow")
	require.True(t, before.HasQueueDelay)

	for i := range queueCapacity + 2 {
		b.Publish(Event{ID: fmt.Sprint(i), Kind: WorktreeRemoved})
	}
	require.Equal(t, QueueStats{Dropped: 2, LastQueueDelay: before.LastQueueDelay, HasQueueDelay: true}, b.QueueStats("slow"))
	require.Zero(t, b.Dropped("fast"))
	snapshot := b.QueueStatsSnapshot()
	require.Equal(t, map[string]QueueStats{"slow": b.QueueStats("slow"), "fast": b.QueueStats("fast")}, snapshot)
	delete(snapshot, "slow")
	require.EqualValues(t, 2, b.Dropped("slow"))

	slow.Handle = func(_ context.Context, e Event) error { newOut <- e.ID; return nil }
	b.SetConsumers([]Consumer{slow, fast})
	close(release)
	for i := range queueCapacity {
		require.Equal(t, fmt.Sprint(i), receive(t, oldOut))
	}
	b.Publish(Event{ID: "after-reload", Kind: WorktreeRemoved})
	require.Equal(t, "after-reload", receive(t, newOut))
	b.SetConsumers([]Consumer{fast})
	removed := b.QueueStatsSnapshot()
	require.EqualValues(t, 2, removed["slow"].Dropped)
	b.SetConsumers([]Consumer{slow, fast})
	require.Equal(t, removed, b.QueueStatsSnapshot())
	b.Stop()
	require.Equal(t, map[string]int64{"slow:dropped": 2, "slow:ok": 65, "slow:error": 1, "fast:ok": 1}, results)
}

func TestQueueDelayAtDequeue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(Options{})
		defer b.Stop()
		release := make(chan struct{})
		out := make(chan QueueStats, 2)
		b.SetConsumers([]Consumer{{Name: "slow", Handle: func(ctx context.Context, e Event) error {
			out <- b.QueueStats("slow")
			if e.ID == "hold" {
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				return nil
			}
			return errors.New("test handler error")
		}}})
		b.Start(t.Context())
		require.False(t, b.QueueStats("slow").HasQueueDelay)
		b.Publish(Event{ID: "hold", At: time.Unix(1, 0)})
		require.Equal(t, QueueStats{HasQueueDelay: true}, receive(t, out))
		b.Publish(Event{ID: "queued", At: time.Unix(1, 0)})
		time.Sleep(2 * time.Second)
		require.Equal(t, QueueStats{HasQueueDelay: true}, b.QueueStats("slow"))
		close(release)
		require.Equal(t, QueueStats{HasQueueDelay: true, LastQueueDelay: 2 * time.Second}, receive(t, out))
	})
}

func TestDiscardedDeliveryDoesNotRecordQueueDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(Options{})
		defer b.Stop()
		out := make(chan string, 2)
		b.SetConsumers([]Consumer{{Name: "slow", Handle: func(ctx context.Context, e Event) error {
			out <- e.ID
			<-ctx.Done()
			return ctx.Err()
		}}})
		b.Start(t.Context())
		b.Publish(Event{ID: "hold"})
		require.Equal(t, "hold", receive(t, out))
		before := b.QueueStats("slow")
		require.True(t, before.HasQueueDelay)
		b.Publish(Event{ID: "discard"})
		time.Sleep(2 * time.Second)
		b.SetConsumers(nil)
		synctest.Wait()
		require.Empty(t, out)
		require.Equal(t, before, b.QueueStats("slow"))
	})
}
