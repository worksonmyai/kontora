package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runApplyDispatcher(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.started
	}, time.Second, time.Millisecond)
}

func TestNotificationApplyAddsChannelsAndKeepsLastSeen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	d := New(Options{})
	runApplyDispatcher(t, d)
	assert.False(t, d.Live())
	d.Observe(Observation{Origin: OriginObserved, ID: "kon-a", Status: "todo"})
	ch := &captureChannel{name: "hook", url: srv.URL}
	d.Apply(Options{Channels: []Channel{ch}})
	assert.True(t, d.Live())
	d.Observe(Observation{Origin: OriginDaemon, ID: "kon-a", Status: "done", Want: []string{"done"}, Channels: []string{"hook"}})
	events := waitForEvents(t, ch, 1)
	require.Len(t, events, 1)
	assert.Equal(t, "todo", events[0].From)

	d.Apply(Options{})
	assert.False(t, d.Live())
	d.Observe(Observation{Origin: OriginObserved, ID: "kon-a", Status: "paused"})
	d.Apply(Options{Channels: []Channel{ch}})
	d.Observe(Observation{Origin: OriginDaemon, ID: "kon-a", Status: "done", Want: []string{"done"}, Channels: []string{"hook"}})
	events = waitForEvents(t, ch, 2)
	require.Len(t, events, 2)
	assert.Equal(t, "paused", events[1].From)
}

func TestNotificationApplyReplacesCredentialsWithoutReplacingQueue(t *testing.T) {
	var oldRequests atomic.Int64
	oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		oldRequests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer oldServer.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	old := &blockingChannel{url: oldServer.URL, release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(old.release) })
	defer release()
	results := make(chan string, 2)
	d := New(Options{
		Channels: []Channel{old}, Queue: 2, Backoff: time.Millisecond,
		OnResult: func(_, result string) { results <- result },
	})
	runApplyDispatcher(t, d)
	d.Waiting("first", []string{StatusWaiting}, []string{"tg"}, Fields{})
	require.Eventually(t, func() bool { return old.calls.Load() == 1 }, time.Second, time.Millisecond)
	d.Waiting("queued", []string{StatusWaiting}, []string{"tg"}, Fields{})

	d.mu.Lock()
	queue := d.workers["tg"].queue
	d.mu.Unlock()
	replacement := &captureChannel{name: "tg", url: srv.URL}
	d.Apply(Options{Channels: []Channel{replacement}, Queue: 20})
	d.mu.Lock()
	assert.Equal(t, queue, d.workers["tg"].queue)
	assert.Equal(t, 2, cap(d.workers["tg"].queue))
	d.mu.Unlock()

	release()
	for _, want := range []string{ResultStoppedOnReload, ResultOK} {
		select {
		case result := <-results:
			assert.Equal(t, want, result)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for delivery result %q", want)
		}
	}
	events := waitForEvents(t, replacement, 1)
	require.Len(t, events, 1)
	assert.Equal(t, "queued", events[0].TicketID)
	assert.EqualValues(t, 1, oldRequests.Load())
}

func TestNotificationApplyPreservesTerminalFailure(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
	}{
		{name: "permanent error", status: http.StatusUnauthorized},
		{name: "last attempt", status: http.StatusServiceUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			resume := make(chan struct{})
			oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-resume
				w.WriteHeader(tt.status)
			}))
			defer oldServer.Close()
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			old := &captureChannel{name: "hook", url: oldServer.URL}
			replacement := &captureChannel{name: "hook", url: oldServer.URL + "/replacement"}
			attempts := 1
			if tt.status == http.StatusUnauthorized {
				attempts = 2
			}
			logs := &syncBuffer{}
			results := make(chan string, 1)
			d := New(Options{
				Channels: []Channel{old}, Attempts: attempts,
				Log:      slog.New(slog.NewTextHandler(logs, nil)),
				OnResult: func(_, result string) { results <- result },
			})
			runApplyDispatcher(t, d)
			d.Waiting("first", []string{StatusWaiting}, []string{"hook"}, Fields{})
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for the first request to the old route")
			}
			d.Apply(Options{Channels: []Channel{replacement}})
			release()

			select {
			case result := <-results:
				assert.Equal(t, ResultFailed, result)
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for the delivery failure")
			}
			assert.Contains(t, logs.String(), fmt.Sprintf("http %d:", tt.status))
			assert.Empty(t, replacement.events())
		})
	}
}

func TestNotificationApplyStopsBackoffWhenRouteChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := &deliverChannel{deliver: func(context.Context, Event) (bool, time.Duration, error) {
			return true, time.Hour, errors.New("try again later")
		}}
		results := make(chan string, 2)
		d := New(Options{Channels: []Channel{old}, OnResult: func(_, result string) { results <- result }})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go d.Run(ctx)
		d.Waiting("first", []string{StatusWaiting}, []string{old.Name()}, Fields{})
		synctest.Wait()

		replacement := &deliverChannel{deliver: func(_ context.Context, e Event) (bool, time.Duration, error) {
			assert.Equal(t, "queued", e.TicketID)
			return false, 0, nil
		}}
		d.Waiting("queued", []string{StatusWaiting}, []string{old.Name()}, Fields{})
		reloadAt := time.Now()
		d.Apply(Options{Channels: []Channel{replacement}})
		assert.Equal(t, ResultStoppedOnReload, <-results)
		assert.Equal(t, ResultOK, <-results)
		assert.Equal(t, reloadAt, time.Now(), "the old backoff must not delay the queued delivery")
	})
}

func TestNotificationApplyRemovesQueuedEventsWithReloadReason(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%t", running), func(t *testing.T) {
			var requests atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			defer srv.Close()
			old := &blockingChannel{url: srv.URL, release: make(chan struct{})}
			unblock := sync.OnceFunc(func() { close(old.release) })
			defer unblock()
			logs := &syncBuffer{}
			var drops, failures, sent atomic.Int64
			d := New(Options{
				Channels: []Channel{old}, Queue: 2,
				Log: slog.New(slog.NewTextHandler(logs, nil)),
				OnResult: func(_, result string) {
					switch result {
					case ResultDropped:
						drops.Add(1)
					case ResultFailed:
						failures.Add(1)
					case ResultOK:
						sent.Add(1)
					}
				},
			})
			if running {
				runApplyDispatcher(t, d)
				d.Waiting("in-flight", []string{StatusWaiting}, []string{"tg"}, Fields{})
				require.Eventually(t, func() bool { return old.calls.Load() == 1 }, time.Second, time.Millisecond)
			}
			d.Waiting("queued-a", []string{StatusWaiting}, []string{"tg"}, Fields{})
			d.Waiting("queued-b", []string{StatusWaiting}, []string{"tg"}, Fields{})
			d.Apply(Options{})
			ch := &captureChannel{name: "tg", url: srv.URL}
			d.Apply(Options{Channels: []Channel{ch}})
			unblock()
			require.Eventually(t, func() bool { return drops.Load() == 2 }, time.Second, time.Millisecond)
			assert.Contains(t, logs.String(), "reason=reload")
			assert.Contains(t, logs.String(), "count=2")
			if running {
				assert.EqualValues(t, 1, failures.Load())
			}
			if !running {
				runApplyDispatcher(t, d)
			}
			d.Waiting("new", []string{StatusWaiting}, []string{"tg"}, Fields{})
			events := waitForEvents(t, ch, 1)
			require.Len(t, events, 1)
			assert.Equal(t, "new", events[0].TicketID)
			require.Eventually(t, func() bool { return sent.Load() == 1 }, time.Second, time.Millisecond)
			assert.EqualValues(t, 1, requests.Load())
		})
	}
}

func TestNotificationApplySettingsSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const oldBackoff, newBackoff = 100 * time.Millisecond, time.Millisecond
		const oldTimeout, newTimeout = 2 * time.Second, 200 * time.Millisecond
		type attemptRecord struct {
			id      string
			timeout time.Duration
			elapsed time.Duration
		}
		start := time.Now()
		var attempts []attemptRecord
		release := make(chan struct{})
		ch := &deliverChannel{deliver: func(ctx context.Context, e Event) (bool, time.Duration, error) {
			deadline, ok := ctx.Deadline()
			assert.True(t, ok)
			attempts = append(attempts, attemptRecord{e.TicketID, time.Until(deadline), time.Since(start)})
			if len(attempts) == 1 {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return true, 0, errors.New("try again")
		}}
		results := make(chan string, 2)
		d := New(Options{
			Channels: []Channel{ch}, Attempts: 2, Backoff: oldBackoff, Timeout: oldTimeout,
			OnResult: func(_, result string) { results <- result },
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go d.Run(ctx)
		d.Waiting("old", []string{StatusWaiting}, []string{ch.Name()}, Fields{})
		synctest.Wait()
		require.Len(t, attempts, 1)

		d.Waiting("queued", []string{StatusWaiting}, []string{ch.Name()}, Fields{})
		d.Apply(Options{Channels: []Channel{ch}, Attempts: 3, Backoff: newBackoff, Timeout: newTimeout})
		close(release)
		assert.Equal(t, ResultFailed, <-results)
		assert.Equal(t, ResultFailed, <-results)
		assert.Equal(t, []attemptRecord{
			{"old", oldTimeout, 0},
			{"old", oldTimeout, oldBackoff},
			{"queued", newTimeout, oldBackoff},
			{"queued", newTimeout, oldBackoff + newBackoff},
			{"queued", newTimeout, oldBackoff + 3*newBackoff},
		}, attempts)
	})
}

func TestNotificationApplyConcurrentObserveAndShutdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for range 10 {
		d := New(Options{})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); d.Run(ctx) }()
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				for j := range 50 {
					if i%2 == 0 {
						channels := []Channel{&captureChannel{name: "hook", url: srv.URL}}
						if j%3 == 0 {
							channels = nil
						}
						d.Apply(Options{Channels: channels, Attempts: j%3 + 1, Backoff: time.Millisecond, Timeout: time.Second})
					} else {
						d.Observe(Observation{Origin: OriginDaemon, ID: "kon-a", Status: fmt.Sprint(j), Want: []string{fmt.Sprint(j)}, Channels: []string{"hook"}})
						d.Waiting("kon-a", []string{StatusWaiting}, []string{"hook"}, Fields{})
						d.Forget("kon-a")
					}
					if j == 25 {
						cancel()
					}
				}
			})
		}
		wg.Wait()
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("dispatcher did not stop")
		}
		d.Apply(Options{Channels: []Channel{&captureChannel{name: "hook", url: srv.URL}}})
		assert.False(t, d.Live())
	}
}
