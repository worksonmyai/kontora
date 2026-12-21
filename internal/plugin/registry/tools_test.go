package registry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const toolScript = `
local k = require('kontora')
return k.plugin{name='example',api_version=2,required_features={'plugin_tools'},
 settings={{name='label',type='string'}},
 tools={{id='explain', label='Explain CI', description='Show accepted commit',
   fields={{name='short', type='bool'}},
   snapshot={version=1,fields={{name='commit',type='string',required=true}}},
   run=function(i)
     assert(i.plugin==nil and i.settings==nil and i.args.short==true)
     return 'Accepted '..i.snapshot.commit
   end}}}`

func toolInput() pluginwire.ToolInput {
	return pluginwire.ToolInput{Snapshot: json.RawMessage(`{"commit":"00042"}`), Args: json.RawMessage(`{"short":true}`)}
}

func TestLookupAndInvokeTool(t *testing.T) {
	r := workerRegistry(t, toolScript, lua.Options{})
	tool, generation, ok := r.LookupTool("ci/explain")
	require.True(t, ok)
	require.Equal(t, "explain", tool.ID)
	require.Equal(t, "Explain CI", tool.Label)
	require.Equal(t, r.Interactive()[0].Generation, generation)
	for _, name := range []string{"explain", "example/explain", "ci/other", "ci/", "ci/ci/explain"} {
		_, gen, ok := r.LookupTool(name)
		require.False(t, ok)
		require.Empty(t, gen)
		_, err := r.InvokeTool(t.Context(), name, generation, toolInput())
		require.ErrorIs(t, err, ErrUnavailable)
	}
	for _, gen := range []string{"", r.Interactive()[0].Identity} {
		_, err := r.InvokeTool(t.Context(), "ci/explain", gen, toolInput())
		require.ErrorIs(t, err, ErrUnavailable)
	}
	_, err := r.Invoke(t.Context(), "tool", "ci/explain", generation, nil)
	require.ErrorIs(t, err, ErrUnavailable)
	for _, tc := range []struct{ snapshot, args string }{
		{`{"commit":"00042","private":true}`, `{}`},
		{`{}`, `{"short":true}`},
		{`{"commit":"abc"}`, `{"other":true}`},
		{`{"commit":"abc"}`, `{"short":"yes"}`},
		{`{"commit":"abc"}`, strings.Repeat(" ", 8192) + `{}`},
	} {
		_, err := r.InvokeTool(t.Context(), "ci/explain", generation, pluginwire.ToolInput{
			Snapshot: json.RawMessage(tc.snapshot), Args: json.RawMessage(tc.args),
		})
		require.Error(t, err)
	}
	require.Zero(t, r.List()[0].Calls)
	out, err := r.InvokeTool(t.Context(), "ci/explain", generation, toolInput())
	require.NoError(t, err)
	require.Equal(t, "Accepted 00042", out.Text)
	require.EqualValues(t, 1, r.List()[0].Calls)
	require.NoError(t, r.Close(t.Context()))
	_, _, ok = r.LookupTool("ci/explain")
	require.False(t, ok)
}

type delayedTool struct {
	pluginwire.Runtime
	wait func(context.Context)
}

func (d delayedTool) Invoke(ctx context.Context, _, _ string, _ json.RawMessage) (json.RawMessage, error) {
	d.wait(ctx)
	return json.RawMessage(`{"text":"late result"}`), nil
}

type toolOutcome struct {
	result pluginwire.ToolResult
	err    error
}

func startTool(ctx context.Context, r *Registry, generation string) <-chan toolOutcome {
	done := make(chan toolOutcome, 1)
	go func() {
		out, err := r.InvokeTool(ctx, "ci/explain", generation, toolInput())
		done <- toolOutcome{out, err}
	}()
	return done
}

func TestToolRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		spec := callbackSpec(t, toolScript)
		var calls int
		canceled := make(chan struct{})
		release := make(chan struct{})
		spec.Runtime = delayedTool{spec.Runtime, func(ctx context.Context) {
			calls++
			<-ctx.Done()
			close(canceled)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}}
		r.Replace(map[string]Spec{"ci": spec})
		_, old, ok := r.LookupTool("ci/explain")
		require.True(t, ok)
		active := startTool(t.Context(), r, old)
		synctest.Wait()
		queued := startTool(t.Context(), r, old)
		synctest.Wait()
		require.Equal(t, 1, calls)
		require.False(t, r.Replace(map[string]Spec{"ci": callbackSpec(t, toolScript)}))
		_, same, _ := r.LookupTool("ci/explain")
		require.Equal(t, old, same)
		require.True(t, r.Replace(map[string]Spec{"ci": callbackSpec(t, toolScript+"--edit")}))
		_, next, ok := r.LookupTool("ci/explain")
		require.True(t, ok)
		require.NotEqual(t, old, next)
		synctest.Wait()
		<-canceled
		require.ErrorIs(t, (<-queued).err, ErrUnavailable)
		_, err := r.InvokeTool(t.Context(), "ci/explain", old, toolInput())
		require.ErrorIs(t, err, ErrUnavailable)
		fresh := startTool(t.Context(), r, next)
		synctest.Wait()
		require.Empty(t, fresh)
		close(release)
		stale := <-active
		require.ErrorIs(t, stale.err, ErrUnavailable)
		require.Empty(t, stale.result)
		current := <-fresh
		require.NoError(t, current.err)
		require.Equal(t, "Accepted 00042", current.result.Text)
		require.Equal(t, 1, calls)
	})
}

func TestQueuedToolRechecksScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		spec := callbackSpec(t, toolScript)
		release := make(chan struct{})
		var calls int
		spec.Runtime = delayedTool{spec.Runtime, func(ctx context.Context) {
			calls++
			select {
			case <-release:
			case <-ctx.Done():
			}
		}}
		r.Replace(map[string]Spec{"ci": spec})
		_, generation, _ := r.LookupTool("ci/explain")
		first := startTool(t.Context(), r, generation)
		synctest.Wait()
		require.Equal(t, 1, calls)

		allowed := true
		queued := make(chan toolOutcome, 1)
		go func() {
			out, err := r.InvokeToolIfCurrent(t.Context(), "ci/explain", generation, toolInput(), func(context.Context) bool {
				return allowed
			})
			queued <- toolOutcome{out, err}
		}()
		synctest.Wait()
		require.Empty(t, queued)
		allowed = false
		close(release)
		require.NoError(t, (<-first).err)
		stale := <-queued
		require.ErrorIs(t, stale.err, ErrUnavailable)
		require.Empty(t, stale.result)
		require.Equal(t, 1, calls)
		require.EqualValues(t, 1, r.List()[0].Calls)
	})
}

func TestToolDeadlineIncludesQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		spec := callbackSpec(t, toolScript)
		var calls int
		spec.Runtime = delayedTool{spec.Runtime, func(ctx context.Context) {
			calls++
			if calls == 1 {
				time.Sleep(2 * time.Second)
				return
			}
			<-ctx.Done()
		}}
		r.Replace(map[string]Spec{"ci": spec})
		_, generation, _ := r.LookupTool("ci/explain")
		start := time.Now()
		first := startTool(t.Context(), r, generation)
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		out, err := r.InvokeTool(ctx, "ci/explain", generation, toolInput())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Empty(t, out)
		require.Equal(t, 3*time.Second, time.Since(start))
		require.NoError(t, (<-first).err)
		require.Equal(t, 2, calls)
		require.EqualValues(t, 1, r.List()[0].Timeouts)
	})
}
