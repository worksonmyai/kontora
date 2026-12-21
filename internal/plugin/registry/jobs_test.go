package registry

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const registryJobScript = `local k = require('kontora')
return k.plugin{name='example',api_version=2,required_features={'jobs'},permissions={'jobs.run'},
 jobs={{name='scan',step=function(i) return {result=i.args.ref} end}},
 commands={{id='ping',label='Ping',scope='board',run=function() return true end}}}`

func jobSpec(t *testing.T) Spec {
	t.Helper()
	s := callbackSpec(t, registryJobScript)
	s.With = nil
	s.Grants = []string{"jobs.run"}
	return s
}

func TestJobStepPinnedDispatch(t *testing.T) {
	r := newRegistry(t, "", nil)
	spec := jobSpec(t)
	r.Replace(map[string]Spec{"ci": spec})
	p := r.Interactive()[0]
	hash := spec.Runtime.ContentHash()
	require.Equal(t, hex.EncodeToString(hash[:]), p.Digest)
	input := pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{"ref":"main"}`)}
	step, err := r.JobStep(t.Context(), "ci/scan", p.Generation, input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.JobStep{Result: "main"}, step)
	_, err = r.Invoke(t.Context(), "job", "ci/scan", p.Generation, nil)
	require.ErrorIs(t, err, ErrUnavailable)
	for _, id := range []string{"other/scan", "ci/unknown", "scan"} {
		_, err = r.JobStep(t.Context(), id, p.Generation, input)
		require.ErrorIs(t, err, ErrUnavailable)
	}
	noGrant := jobSpec(t)
	noGrant.Grants = nil
	r.Replace(map[string]Spec{"ci": noGrant})
	next := r.Interactive()[0]
	require.Equal(t, p.Digest, next.Digest)
	require.NotEqual(t, p.Identity, next.Identity)
	for _, generation := range []string{p.Generation, next.Generation} {
		_, err = r.JobStep(t.Context(), "ci/scan", generation, input)
		require.ErrorIs(t, err, ErrUnavailable)
	}
}

type lateJobRuntime struct {
	pluginwire.Runtime
	started chan time.Duration
}

func (r lateJobRuntime) JobStep(ctx context.Context, _ string, _ pluginwire.JobInput) (pluginwire.JobStep, error) {
	deadline, _ := ctx.Deadline()
	r.started <- time.Until(deadline)
	<-ctx.Done()
	return pluginwire.JobStep{Result: "late"}, nil
}

func TestJobStepRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		spec := jobSpec(t)
		started := make(chan time.Duration, 2)
		spec.Runtime = lateJobRuntime{spec.Runtime, started}
		r.Replace(map[string]Spec{"ci": spec})
		generation := r.Interactive()[0].Generation
		start := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() {
				step, err := r.JobStep(ctx, "ci/scan", generation, pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{}`)})
				if step.Result != "" {
					t.Error("accepted late result")
				}
				done <- err
			}()
			return done
		}
		ctx, cancel := context.WithCancel(t.Context())
		first := start(ctx)
		require.Equal(t, time.Minute, <-started)
		active := start(t.Context())
		synctest.Wait()
		require.Empty(t, started, "job steps for one instance must serialize")
		_, err := r.Invoke(t.Context(), "command", "ci/ping", generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
			return nil, nil
		})
		require.NoError(t, err, "jobs cannot hold the command slot")
		cancel()
		require.ErrorIs(t, <-first, context.Canceled)
		require.Equal(t, time.Minute, <-started)
		queued := start(t.Context())
		synctest.Wait()
		r.Replace(nil)
		require.ErrorIs(t, <-active, ErrUnavailable)
		require.ErrorIs(t, <-queued, ErrUnavailable)
		require.Empty(t, started)
	})
}
