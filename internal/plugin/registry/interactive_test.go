package registry

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const callbackScript = `
local k = require('kontora')
local function check(i) assert(i.plugin.name=='ci' and i.plugin.settings.label=='build') end
return k.plugin{name='example', version='1', api_version=2,
 settings={{name='label', type='string'}}, permissions={'state.read','state.write'},
 actions={{name='run', ports={'done'}, run=function(i) check(i); return {port='done'} end}},
 hooks={{id='hook', event='stage_start', run=check}},
 subscriptions={{id='subscription', event='ticket_created', handle=check}},
 schedules={{id='schedule', schedule='1m', run=check}},
 views={{id='card', kind='card_badge', label='Card', render=function() return true end}}}
`

func callbackSpec(t *testing.T, script string) Spec {
	t.Helper()
	s := loadSpecWithOptions(t, script, "plugin.lua", `{"label":"build"}`, lua.Options{
		Name: "ci", PackageFiles: map[string][]byte{"plugin.lua": []byte(script)},
	})
	s.ConfiguredPath = "~/plugins/ci"
	s.Grants = []string{"state.write", "state.read"}
	return s
}

func TestInteractiveIdentity(t *testing.T) {
	install := func(t *testing.T, spec Spec) InteractivePlugin {
		t.Helper()
		r := newRegistry(t, "", nil)
		r.Replace(map[string]Spec{"ci": spec})
		return r.Interactive()[0]
	}
	first := install(t, callbackSpec(t, callbackScript))
	restarted := install(t, callbackSpec(t, callbackScript))
	require.Len(t, first.Identity, 64)
	require.Equal(t, first.Identity, restarted.Identity)
	require.NotEqual(t, first.Generation, restarted.Generation)
	require.Equal(t, []string{"state.write", "state.read"}, first.Grants)
	reordered := callbackSpec(t, callbackScript)
	reordered.Grants = []string{"state.read", "state.write"}
	require.Equal(t, first.Identity, install(t, reordered).Identity)
	require.NotEqual(t, first.Identity, install(t, callbackSpec(t, callbackScript+"--edit")).Identity)
	for _, tc := range []struct {
		name string
		edit func(*Spec)
	}{
		{"settings", func(s *Spec) { s.With = json.RawMessage(`{"label":"deploy"}`) }},
		{"grants", func(s *Spec) { s.Grants = s.Grants[:1] }},
		{"declared name", func(s *Spec) { s.Descriptor.Name = "other" }},
		{"version", func(s *Spec) { s.Descriptor.Version = "2" }},
		{"configured path", func(s *Spec) { s.ConfiguredPath = "~/plugins/other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := callbackSpec(t, callbackScript)
			tc.edit(&s)
			require.NotEqual(t, first.Identity, install(t, s).Identity)
		})
	}
}

func TestProviderReloadAndDiagnostics(t *testing.T) {
	spec := func(t *testing.T, methods ...string) Spec {
		t.Helper()
		s := callbackSpec(t, callbackScript)
		s.Descriptor.Permissions = []string{"provider.http:ci", "provider.exec:checks"}
		s.Grants = append(s.Grants, s.Descriptor.Permissions...)
		policy := pluginwire.ProviderPolicy{
			HTTP: map[string]pluginwire.HTTPProvider{
				"ci": {Origin: "https://private.example.org", Methods: methods, Credential: "PRIVATE_TOKEN"},
			},
			Exec: map[string]pluginwire.ExecProfile{
				"checks": {Binary: "/private/checks", Args: [][]string{{"private-arg"}}, Env: map[string]string{"A": "private-value"}},
			},
		}
		var err error
		s.Providers, err = policy.Normalize()
		require.NoError(t, err)
		return s
	}
	r := newRegistry(t, "", nil)
	r.Replace(map[string]Spec{"ci": spec(t, "POST", "GET")})
	initial := r.Interactive()[0]
	require.False(t, r.Replace(map[string]Spec{"ci": spec(t, "GET", "POST", "GET")}))
	require.Equal(t, initial, r.Interactive()[0])
	require.Equal(t, initial.Descriptor.Permissions, r.Diagnostics()[0].Grants)
	providers := r.Diagnostics()[0].Providers
	require.Equal(t, pluginwire.ProviderDiagnostic{Methods: []string{"GET", "POST"}, Authenticated: true}, providers["provider.http:ci"])
	require.Equal(t, 1, providers["provider.exec:checks"].ArgumentForms)
	require.Equal(t, initial.Descriptor.Permissions, r.List()[0].Grants)
	for _, rows := range []any{r.Diagnostics(), r.List()} {
		data, err := json.Marshal(rows)
		require.NoError(t, err)
		require.NotContains(t, string(data), "private")
		require.NotContains(t, string(data), "PRIVATE_TOKEN")
	}

	for _, tc := range []struct {
		name string
		edit func(*pluginwire.HTTPProvider, *pluginwire.ExecProfile)
	}{
		{"origin", func(h *pluginwire.HTTPProvider, _ *pluginwire.ExecProfile) { h.Origin = "https://other.example.org" }},
		{"methods", func(h *pluginwire.HTTPProvider, _ *pluginwire.ExecProfile) { h.Methods = []string{"GET"} }},
		{"credential", func(h *pluginwire.HTTPProvider, _ *pluginwire.ExecProfile) { h.Credential = "OTHER_TOKEN" }},
		{"binary", func(_ *pluginwire.HTTPProvider, e *pluginwire.ExecProfile) { e.Binary = "/other/checks" }},
		{"arguments", func(_ *pluginwire.HTTPProvider, e *pluginwire.ExecProfile) { e.Args[0][0] = "other" }},
		{"environment", func(_ *pluginwire.HTTPProvider, e *pluginwire.ExecProfile) { e.Env["A"] = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := spec(t, "GET", "POST")
			h, e := candidate.Providers.HTTP["ci"], candidate.Providers.Exec["checks"]
			tc.edit(&h, &e)
			candidate.Providers.HTTP["ci"], candidate.Providers.Exec["checks"] = h, e
			require.True(t, r.Replace(map[string]Spec{"ci": candidate}))
			current := r.Interactive()[0]
			require.NotEqual(t, initial.Identity, current.Identity)
			require.NotEqual(t, initial.Generation, current.Generation)
			require.True(t, r.Replace(map[string]Spec{"ci": spec(t, "GET", "POST")}))
			require.Equal(t, initial.Identity, r.Interactive()[0].Identity)
		})
	}
}

func startCallback(ctx context.Context, r *Registry, kind, generation string, prepare func(context.Context)) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := r.Invoke(ctx, kind, "ci/"+kind, generation, func(ctx context.Context, plugin pluginwire.PluginContext) (json.RawMessage, error) {
			if prepare != nil {
				prepare(ctx)
			}
			return json.Marshal(map[string]any{"plugin": plugin})
		})
		done <- err
	}()
	return done
}

func TestBackgroundDispatchSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
		generation := r.Interactive()[0].Generation
		subscription, hook := make(chan struct{}), make(chan struct{})
		bg := startCallback(t.Context(), r, "subscription", generation, func(context.Context) { <-subscription })
		synctest.Wait()
		action := func() error {
			_, err := r.Action(t.Context(), "ci/run", pluginwire.ActionInput{})
			return err
		}
		require.NoError(t, action(), "a subscription cannot hold the workflow slot")
		fg := startCallback(t.Context(), r, "hook", generation, func(context.Context) { <-hook })
		synctest.Wait()
		queued := startCallback(t.Context(), r, "schedule", generation, nil)
		workflow := make(chan error, 1)
		go func() { workflow <- action() }()
		synctest.Wait()
		require.Empty(t, queued)
		require.Empty(t, workflow)
		out, err := r.Project(t.Context(), "ci/card", generation, nil)
		require.NoError(t, err)
		require.JSONEq(t, "true", string(out))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, <-startCallback(ctx, r, "schedule", generation, nil), context.DeadlineExceeded)
		close(subscription)
		require.NoError(t, <-bg)
		require.NoError(t, <-queued)
		require.Empty(t, workflow, "a hook must hold the workflow slot")
		close(hook)
		require.NoError(t, <-fg)
		require.NoError(t, <-workflow)
	})
}

func TestBackgroundDispatchRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(t, "", nil)
		r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
		old := r.Interactive()[0]
		// Simulate cleanup in both slots that outlives cancellation.
		canceled := make(chan struct{}, 2)
		hold := func(ctx context.Context, kind string, release chan struct{}) <-chan error {
			return startCallback(ctx, r, kind, old.Generation, func(ctx context.Context) {
				<-ctx.Done()
				canceled <- struct{}{}
				<-release
			})
		}
		schedule, hook := make(chan struct{}), make(chan struct{})
		activeCtx, finishActive := observeAttempt(t, "schedule")
		bg, fg := hold(activeCtx, "schedule", schedule), hold(t.Context(), "hook", hook)
		synctest.Wait()
		prepared := make(chan struct{}, 1)
		staleCtx, finishStale := observeAttempt(t, "subscription")
		stale := startCallback(staleCtx, r, "subscription", old.Generation, func(context.Context) { prepared <- struct{}{} })
		synctest.Wait()
		require.Empty(t, stale)
		time.Sleep(time.Second)
		r.Replace(nil)
		r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
		next := r.Interactive()[0]
		require.Equal(t, old.Identity, next.Identity)
		fresh := startCallback(t.Context(), r, "subscription", next.Generation, nil)
		synctest.Wait()
		require.Len(t, canceled, 2)
		require.Len(t, stale, 1, "stale waiter must wake before cleanup finishes")
		require.ErrorIs(t, <-stale, ErrUnavailable)
		queued := finishStale(pluginwire.Discarded)
		require.Equal(t, old.Generation, queued.InstallID)
		require.Equal(t, pluginwire.Unavailable, queued.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 1000}, queued.PhasesMS)
		require.Empty(t, prepared)
		require.Empty(t, fresh)
		close(schedule)
		require.ErrorIs(t, <-bg, context.Canceled)
		active := finishActive(pluginwire.Discarded)
		require.Equal(t, old.Generation, active.InstallID)
		require.Equal(t, pluginwire.Canceled, active.Outcome)
		require.Equal(t, map[string]float64{"registry_queue": 0, "execution": 1000}, active.PhasesMS)
		require.NoError(t, <-fresh)
		close(hook)
		require.ErrorIs(t, <-fg, context.Canceled)
		require.NoError(t, r.Close(t.Context()))
	})
}
