package registry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func observeAttempt(t *testing.T, kind string) (context.Context, func(pluginwire.Reason) pluginwire.Trace) {
	t.Helper()
	r := observe.New(nil)
	ctx, c := r.Start(t.Context(), pluginwire.Trigger{Plugin: "ci", Kind: kind})
	return ctx, func(decision pluginwire.Reason) pluginwire.Trace {
		t.Helper()
		c.Finish(pluginwire.Resolution{Decision: decision})
		h, err := r.History(pluginwire.HistoryQuery{})
		require.NoError(t, err)
		require.Len(t, h.Attempts, 1)
		trace, err := r.Trace(h.Attempts[0].TraceID)
		require.NoError(t, err)
		return trace
	}
}

func TestObservedInvokeIncludesGenerationLookup(t *testing.T) {
	r := newRegistry(t, "", nil)
	r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
	generation := r.Interactive()[0].Generation
	ctx, finish := observeAttempt(t, "hook")
	// synctest time cannot advance while a goroutine waits on a mutex.
	r.mu.Lock()
	time.AfterFunc(50*time.Millisecond, r.mu.Unlock)
	_, err := r.Invoke(ctx, "hook", "ci/hook", generation, func(_ context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"plugin": info})
	})
	require.NoError(t, err)
	trace := finish(pluginwire.Accepted)
	require.GreaterOrEqual(t, trace.PhasesMS["registry_queue"], 25.0)
	require.Nil(t, r.List()[0].LastRegistryQueueDelayMS, "the callback slot was never busy")
}

func TestObservedActionHandlerEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		r.Replace(map[string]Spec{"ci": loadSpec(t, actionFailureScript, "ci.lua", "")})
		action := r.PrepareAction("ci/report")
		preflight := errors.New("action was not recorded")
		for _, beforeErr := range []error{preflight, nil} {
			ctx, finish := observeAttempt(t, "action")
			_, err := action(ctx, pluginwire.ActionInput{TicketID: "raise"}, func(context.Context) error {
				time.Sleep(5 * time.Millisecond)
				return beforeErr
			})
			trace := finish(pluginwire.Failed)
			require.Equal(t, pluginwire.Error, trace.Outcome)
			require.Equal(t, beforeErr == nil, trace.HandlerEntered)
			if beforeErr != nil {
				require.ErrorIs(t, err, preflight)
				require.NotContains(t, trace.PhasesMS, "handler_entry")
			} else {
				require.ErrorContains(t, err, "handler error")
				require.Equal(t, 5.0, trace.PhasesMS["handler_entry"])
			}
		}
		status := r.List()[0]
		require.EqualValues(t, 2, status.Calls)
		require.EqualValues(t, 2, status.Errors)
		require.EqualValues(t, 1, status.CallbackFailures)
	})
}

func TestObservedDispatchAcrossReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "ci.lua", "")})
		old := r.List()[0].ActiveRuntime
		activeCtx, finishActive := observeAttempt(t, "probe")
		release := make(chan struct{})
		active := holdProbe(activeCtx, r, "ci", release)
		synctest.Wait()

		input := pluginwire.ProbeInput{Mode: "ci/build"}
		prepared := r.PrepareProbe(input)
		pinnedCtx, finishPinned := observeAttempt(t, "probe")
		pinned := startProbe(func() (pluginwire.ProbeResult, error) { return prepared(pinnedCtx) })
		queuedCtx, finishQueued := observeAttempt(t, "probe")
		queued := startProbe(func() (pluginwire.ProbeResult, error) { return r.Probe(queuedCtx, input) })
		cancelCtx, finishCanceled := observeAttempt(t, "probe")
		cancelCtx, cancel := context.WithCancel(cancelCtx)
		defer cancel()
		canceled := startProbe(func() (pluginwire.ProbeResult, error) { return r.Probe(cancelCtx, input) })
		synctest.Wait()
		time.Sleep(2 * time.Second)
		replacement := strings.Replace(testScript, "version = '1'", "version = '2'", 1)
		r.Replace(map[string]Spec{"ci": loadSpec(t, replacement, "ci.lua", "")})
		next := r.List()[0].ActiveRuntime
		require.NotEqual(t, old.InstallID, next.InstallID)
		cancel()
		require.ErrorIs(t, (<-canceled).err, context.Canceled)
		aborted := finishCanceled(pluginwire.Discarded)
		require.Equal(t, old.InstallID, aborted.InstallID)
		require.Equal(t, pluginwire.Canceled, aborted.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 2000}, aborted.PhasesMS)
		time.Sleep(time.Second)
		close(release)

		require.NoError(t, (<-active).err)
		a := finishActive(pluginwire.Discarded)
		require.Equal(t, old.InstallID, a.InstallID)
		require.Equal(t, old.Version, a.Version)
		require.Equal(t, pluginwire.OK, a.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 0, "execution": 3000, "handler_entry": 3000}, a.PhasesMS)

		require.ErrorIs(t, (<-pinned).err, ErrUnavailable)
		p := finishPinned(pluginwire.Discarded)
		require.Equal(t, old.InstallID, p.InstallID)
		require.Equal(t, pluginwire.Unavailable, p.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 3000}, p.PhasesMS)

		require.NoError(t, (<-queued).err)
		q := finishQueued(pluginwire.Accepted)
		require.Equal(t, next.InstallID, q.InstallID)
		require.Equal(t, "2", q.Version)
		require.Equal(t, pluginwire.OK, q.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 3000, "execution": 0, "handler_entry": 0}, q.PhasesMS)
		require.EqualValues(t, 3, r.List()[0].Calls)
		require.EqualValues(t, 1, r.List()[0].Errors)
	})
}

func TestObservedStaleGeneration(t *testing.T) {
	r := newRegistry(t, "", nil)
	r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
	old := r.Interactive()[0].Generation
	r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript+"--edit")})
	for _, tc := range []struct{ kind, phase string }{{"hook", "registry_queue"}, {"view", "projection_queue"}} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx, finish := observeAttempt(t, tc.kind)
			var err error
			if tc.kind == "view" {
				_, err = r.Project(ctx, "ci/card", old, nil)
			} else {
				_, err = r.Invoke(ctx, "hook", "ci/hook", old, nil)
			}
			require.ErrorIs(t, err, ErrUnavailable)
			trace := finish(pluginwire.Discarded)
			require.Equal(t, old, trace.InstallID)
			require.Empty(t, trace.Version)
			require.Equal(t, pluginwire.Unavailable, trace.Outcome)
			require.Contains(t, trace.PhasesMS, tc.phase)
			require.NotContains(t, trace.PhasesMS, "execution")
		})
	}
	require.Zero(t, r.List()[0].Calls)
}

type retiringProjection struct {
	pluginwire.Runtime
	budget chan time.Duration
}

func (p retiringProjection) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	deadline, _ := ctx.Deadline()
	p.budget <- time.Until(deadline)
	out, err := p.Runtime.Invoke(ctx, kind, id, input)
	<-ctx.Done() // The render completed, but retirement beat registry cleanup.
	return out, err
}

func TestObservedProjectionDiscardedDuringCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		spec := callbackSpec(t, callbackScript)
		budget := make(chan time.Duration, 1)
		spec.Runtime = retiringProjection{spec.Runtime, budget}
		r.Replace(map[string]Spec{"ci": spec})
		old := r.List()[0].ActiveRuntime
		ctx, finish := observeAttempt(t, "view")
		done := make(chan error, 1)
		var out json.RawMessage
		go func() {
			var err error
			out, err = r.Project(ctx, "ci/card", old.InstallID, nil)
			done <- err
		}()
		synctest.Wait()
		require.Equal(t, 3*time.Second, <-budget)
		time.Sleep(time.Second)
		replacement := strings.Replace(callbackScript, "version='1'", "version='2'", 1)
		r.Replace(map[string]Spec{"ci": callbackSpec(t, replacement)})
		require.ErrorIs(t, <-done, ErrUnavailable)
		require.Nil(t, out)
		trace := finish(pluginwire.Discarded)
		require.Equal(t, old.InstallID, trace.InstallID)
		require.Equal(t, old.Version, trace.Version)
		require.Equal(t, pluginwire.OK, trace.Outcome)
		require.Equal(t, pluginwire.Discarded, trace.Decision)
		require.Equal(t, map[string]float64{"projection_queue": 0, "execution": 1000}, trace.PhasesMS)
		status := r.List()[0]
		require.NotEqual(t, old.InstallID, status.ActiveRuntime.InstallID)
		require.EqualValues(t, 1, status.Calls)
		require.Zero(t, status.Errors)
		require.Zero(t, status.CallbackFailures)
	})
}
