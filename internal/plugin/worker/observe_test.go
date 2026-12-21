package worker

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
)

func observeWorker(t *testing.T) (context.Context, func() pluginwire.Trace) {
	t.Helper()
	r := observe.New(nil)
	ctx, collector := r.Start(t.Context(), pluginwire.Trigger{Plugin: "ci"})
	return ctx, func() pluginwire.Trace {
		t.Helper()
		collector.Finish(pluginwire.Resolution{})
		history, err := r.History(pluginwire.HistoryQuery{})
		require.NoError(t, err)
		require.Len(t, history.Attempts, 1)
		trace, err := r.Trace(history.Attempts[0].TraceID)
		require.NoError(t, err)
		return trace
	}
}

func TestWorkerSlotTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, finish := observeWorker(t)
		p := Plugin{life: ctx, slot: make(chan struct{}, 1)}
		p.slot <- struct{}{}
		ctx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
		defer cancel()
		_, err := p.Action(ctx, pluginwire.ActionInput{})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, map[string]float64{"worker_queue": 25}, finish().PhasesMS)
	})
}

func TestWorkerLateHostReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, finish := observeWorker(t)
		ctx, cancel := context.WithTimeout(ctx, time.Millisecond)
		defer cancel()
		release := make(chan struct{})
		p := Plugin{life: t.Context(), allowed: map[string]bool{"exec:/test": true}}
		p.opts.Exec = func(context.Context, lua.ExecRequest) (lua.ExecResult, error) {
			<-release
			return lua.ExecResult{Stdout: "SECRET_LATE_REPLY"}, nil
		}
		err := p.serve(ctx, request{}, message{Op: "exec", Data: []byte(`{"Args":["/test"]}`)}, io.Discard)
		before := finish()
		close(release)
		synctest.Wait()
		require.ErrorIs(t, err, process.ErrTerminationUncertain)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Len(t, before.Host, 1)
		require.Equal(t, pluginwire.Timeout, before.Host[0].Status)
		require.Equal(t, before, finish())
	})
}

func TestWorkerEntryAndExitTiming(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames int
		want   map[string]float64
	}{
		{"exit during startup", 0, map[string]float64{}},
		{"exit before entry", 1, map[string]float64{"startup": 3}},
		{"exit after entry", 2, map[string]float64{"startup": 3, "handler_entry": 5}},
		{"completed", 3, map[string]float64{"startup": 3, "handler_entry": 5, "handler": 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, finish := observeWorker(t)
				entries := 0
				ctx = lua.WithCallbackAttempt(ctx, func() { entries++ })
				p := Plugin{setup: []byte(`{}`), descriptor: []byte(`{}`)}
				out, writer := io.Pipe()
				defer out.Close()
				go func() {
					defer writer.Close()
					frames := []message{{Type: "result", Data: p.descriptor}, {Type: "entered"}, {Type: "result"}}
					delays := []time.Duration{3 * time.Millisecond, 5 * time.Millisecond, 7 * time.Millisecond}
					for i, m := range frames[:tc.frames] {
						time.Sleep(delays[i])
						if err := send(writer, m); err != nil {
							t.Error(err)
							return
						}
					}
				}()
				timer := time.NewTimer(loadBudget)
				defer timer.Stop()
				_, err := p.exchange(ctx, request{Method: "action"}, io.Discard, out, timer, time.Now())
				if tc.frames < 3 {
					require.ErrorIs(t, err, io.EOF)
				} else {
					require.NoError(t, err)
				}
				if tc.frames >= 2 {
					require.Equal(t, 1, entries)
				} else {
					require.Zero(t, entries)
				}
				trace := finish()
				require.Equal(t, tc.want, trace.PhasesMS)
				_, entered := tc.want["handler_entry"]
				require.Equal(t, entered, trace.HandlerEntered)
			})
		})
	}
}
