package worker

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestWorkerConcurrentStateUpdate(t *testing.T) {
	pkg := source(`
local function background()
  k.state.update('count', function(old)
    if old == nil then k.exec{cmd={'/pause','background'}} end
    return (old or 0) + 1
  end)
  return k.state.get('count')
end
return k.plugin{name='ci', api_version=2, permissions={'exec:/pause','state.read','state.write'},
 subscriptions={{id='index', event='ticket_created', handle=background}},
 schedules={{id='poll', schedule='1m', run=background}},
 actions={{name='run', ports={'done'}, run=function()
   k.state.set('count', 1)
   k.exec{cmd={'/pause','action'}}
   return {port='done'}
 end}},
 views={{id='card', kind='card_badge', label='Card', render=function()
   assert(not pcall(k.state.set, 'count', 100))
   return k.state.get('count')
 end}}}`)
	for _, tc := range []struct{ kind, id string }{{"subscription", "index"}, {"schedule", "poll"}} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			started := make(chan string, 2)
			release := make(chan struct{})
			opts := lua.Options{Exec: func(ctx context.Context, req lua.ExecRequest) (lua.ExecResult, error) {
				started <- req.Args[1]
				select {
				case <-release:
					return lua.ExecResult{}, nil
				case <-ctx.Done():
					return lua.ExecResult{}, ctx.Err()
				}
			}}
			if tc.kind == "subscription" {
				opts.StateDir = t.TempDir()
			} else {
				memory, err := lua.NewMemoryState(nil)
				require.NoError(t, err)
				opts.MemoryState = memory
			}
			p, _, err := Load(ctx, pkg, opts, []string{"exec:/pause", "state.read", "state.write"})
			require.NoError(t, err)
			defer p.Close(t.Context())
			await := func(want string, done <-chan error) {
				t.Helper()
				select {
				case got := <-started:
					require.Equal(t, want, got)
				case err := <-done:
					t.Fatalf("%s exited early: %v", want, err)
				case <-ctx.Done():
					t.Fatalf("%s did not start", want)
				}
			}
			// Hold the Lua update between its read and compare-and-swap. The
			// workflow must still write, and a view must see that write immediately.
			bg, fg := make(chan error, 1), make(chan error, 1)
			var result string
			go func() {
				out, err := p.Invoke(ctx, tc.kind, "ci/"+tc.id, nil)
				result = string(out)
				bg <- err
			}()
			await("background", bg)
			go func() {
				_, err := p.Action(ctx, pluginwire.ActionInput{Mode: "ci/run"})
				fg <- err
			}()
			await("action", fg)
			view, err := p.Invoke(ctx, "view", "ci/card", nil)
			require.NoError(t, err)
			require.JSONEq(t, "1", string(view))
			close(release)
			require.NoError(t, <-fg)
			require.NoError(t, <-bg)
			require.JSONEq(t, "2", result, "the worker must retry the conflicting update")
		})
	}
}

func TestWorkerCloseWaitsForBackground(t *testing.T) {
	pkg := source(`return k.plugin{name='ci', api_version=2, permissions={'exec:/pause'},
 schedules={{id='poll', schedule='1m', run=function() k.exec{cmd={'/pause'}} end}}}`)
	started, release := make(chan struct{}), make(chan struct{})
	opts := lua.Options{Exec: func(ctx context.Context, _ lua.ExecRequest) (lua.ExecResult, error) {
		close(started)
		<-ctx.Done()
		<-release
		return lua.ExecResult{}, ctx.Err()
	}}
	p, _, err := Load(t.Context(), pkg, opts, []string{"exec:/pause"})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := p.Invoke(t.Context(), "schedule", "ci/poll", nil)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("schedule did not start")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err = p.Close(ctx)
	close(release)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, <-done, context.Canceled)
	require.NoError(t, p.Close(t.Context()))
	_, err = p.Invoke(t.Context(), "schedule", "ci/poll", nil)
	require.ErrorIs(t, err, context.Canceled)
}
