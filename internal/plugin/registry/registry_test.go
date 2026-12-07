package registry

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const testScript = `
local k = require('kontora')
local count = 0
return k.plugin {
  name = 'script', version = '1',
  settings = {{name = 'label', type = 'string', default = 'default'}},
  waits = {{mode = 'build', ports = {'pass'}, default_poll = '1m', min_poll = '1s',
    settings = {{name = 'suffix', type = 'string', default = '!'}},
    probe = function(i)
      if i.ticket_id == 'loop' then while true do end end
      count = count + 1
      print('hello')
      k.log.debug('from log')
      return {port = 'pass', summary = i.plugin.settings.label .. count .. i.settings.suffix}
    end}},
  channels = {{type = 'post', secret = true, deliver = function(channel, event)
    if event.text == 'fail' then error(k.permanent('invalid ' .. channel.secret .. ': ' .. channel.secret)) end
    assert(channel.plugin.name == 'ci')
  end}},
  doctor = function(p) return {{level = 'ok', name = p.instance, detail = p.kontora_version}} end,
}
`

func loadSpec(t *testing.T, script, path, with string) Spec {
	t.Helper()
	p, desc, err := lua.Load(t.Context(), fstest.MapFS{path: &fstest.MapFile{Data: []byte(script)}}, path, lua.Options{Name: "ci"})
	require.NoError(t, err)
	return Spec{Path: path, Descriptor: desc, With: json.RawMessage(with), Runtime: p}
}

func newRegistry(t *testing.T, logsDir string, rec *metrics.Recorder) *Registry {
	t.Helper()
	r := New(t.Context(), "studio", "dev", logsDir, nil, rec)
	t.Cleanup(func() { require.NoError(t, r.Close(context.Background())) })
	return r
}

func TestActionDispatch(t *testing.T) {
	const script = `
local k = require('kontora')
return k.plugin {
  name = 'script',
  settings = {{name='prefix', type='string', default='unset'}},
  actions = {{name='report', ports={'done'},
    settings = {{name='suffix', type='string', default='!'}},
    run = function(i)
      assert(i.mode == 'ci/report')
      assert(i.plugin.name == 'ci' and i.plugin.instance == 'studio' and i.plugin.kontora_version == 'dev')
      return {port='done', summary=i.plugin.settings.prefix .. i.invocation_id .. i.settings.suffix}
    end}},
}
`
	r := newRegistry(t, "", nil)
	var caller Caller = r
	r.Replace(map[string]Spec{"ci": loadSpec(t, script, "ci.lua", `{"prefix":"invocation "}`)})
	for _, tc := range []struct{ name, settings, want string }{
		{"default", ``, "invocation ident!"},
		{"override", `{"suffix":"?"}`, "invocation ident?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := caller.Action(t.Context(), "ci/report", pluginwire.ActionInput{
				Mode: "ignored", Plugin: pluginwire.PluginContext{Name: "ignored"},
				Settings: json.RawMessage(tc.settings), InvocationID: "ident",
			})
			require.NoError(t, err)
			require.Equal(t, pluginwire.ActionResult{Port: "done", Summary: tc.want}, got)
		})
	}
	_, err := caller.Action(t.Context(), "missing/report", pluginwire.ActionInput{})
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = caller.Action(t.Context(), "ci/missing", pluginwire.ActionInput{})
	require.ErrorContains(t, err, `unknown action mode "ci/missing"`)
	_, err = caller.Action(t.Context(), "ci/report", pluginwire.ActionInput{Settings: json.RawMessage(`[]`)})
	require.ErrorContains(t, err, "plugin settings must be a JSON object")
	require.Equal(t, []Status{{Name: "ci", Path: "ci.lua", State: "loaded", Calls: 4, Errors: 2, Actions: []string{"ci/report"}}}, caller.List())
	r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "ci.lua", "")})
	require.Empty(t, caller.List()[0].Actions)
}

func TestCallsAndStatus(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	rec, err := metrics.NewWithProvider(provider)
	require.NoError(t, err)
	logs := t.TempDir()
	r := newRegistry(t, logs, rec)
	r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "ci.lua", `{"label":"test"}`)})

	input := pluginwire.ProbeInput{Mode: "ci/build"}
	out, err := r.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.ProbeResult{Port: "pass", Summary: "test1!"}, out)
	log, err := os.ReadFile(filepath.Join(logs, "plugins", "ci.log"))
	require.NoError(t, err)
	require.Contains(t, string(log), "hello")
	require.Contains(t, string(log), "from log")

	rows, err := r.Doctor(t.Context(), "ci")
	require.NoError(t, err)
	require.Equal(t, []pluginwire.DoctorRow{{Level: "ok", Name: "studio", Detail: "dev"}}, rows)
	channel := pluginwire.Channel{Type: "ci/post", Secret: "dummy-secret"}
	require.NoError(t, r.Deliver(t.Context(), channel, pluginwire.Event{}))
	err = r.Deliver(t.Context(), channel, pluginwire.Event{Text: "fail"})
	callErr, ok := errors.AsType[*pluginwire.CallError](err)
	require.True(t, ok)
	require.True(t, callErr.Permanent)
	require.NotContains(t, err.Error(), channel.Secret)
	require.Contains(t, err.Error(), "[redacted]: [redacted]")

	_, err = r.Probe(t.Context(), pluginwire.ProbeInput{Mode: "missing/build"})
	require.ErrorIs(t, err, ErrUnavailable)
	require.EqualError(t, err, `plugin "missing" is not loaded`)

	r.ReloadFailed("ci", "ci.lua", errors.New("ci.lua:12: syntax error"))
	require.Equal(t, []Status{{Name: "ci", Path: "ci.lua", State: "error", Calls: 4, Errors: 1, LastError: "ci.lua:12: syntax error", ChannelTypes: []string{"ci/post"}, WaitModes: []string{"ci/build"}}}, r.List())
	out, err = r.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, "test2!", out.Summary)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	input.TicketID = "loop"
	_, err = r.Probe(ctx, input)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	status := r.List()[0]
	require.Equal(t, int64(6), status.Calls)
	require.Equal(t, int64(2), status.Errors)
	require.Equal(t, int64(1), status.Timeouts)
	require.Equal(t, int64(1), status.StateResets)

	require.NoError(t, r.Close(t.Context()))
	var snapshot metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &snapshot))
	metricsByName := make(map[string]metricdata.Aggregation)
	for _, scope := range snapshot.ScopeMetrics {
		for _, m := range scope.Metrics {
			metricsByName[m.Name] = m.Data
		}
	}
	gotCalls := map[[3]string]int64{}
	for _, dp := range metricsByName["kontora.plugin.calls"].(metricdata.Sum[int64]).DataPoints {
		name, _ := dp.Attributes.Value("plugin")
		method, _ := dp.Attributes.Value("method")
		result, _ := dp.Attributes.Value("result")
		gotCalls[[3]string{name.AsString(), method.AsString(), result.AsString()}] = dp.Value
	}
	require.Equal(t, map[[3]string]int64{
		{"ci", "probe", "ok"}: 2, {"ci", "probe", "timeout"}: 1,
		{"ci", "doctor", "ok"}: 1, {"ci", "deliver", "ok"}: 1, {"ci", "deliver", "error"}: 1,
		{"missing", "probe", "unavailable"}: 1,
	}, gotCalls)
	var durationCount uint64
	for _, dp := range metricsByName["kontora.plugin.call.duration"].(metricdata.Histogram[float64]).DataPoints {
		durationCount += dp.Count
	}
	require.Equal(t, uint64(7), durationCount)
	gotReloads := map[string]int64{}
	for _, dp := range metricsByName["kontora.plugin.reloads"].(metricdata.Sum[int64]).DataPoints {
		name, _ := dp.Attributes.Value("plugin")
		require.Equal(t, "ci", name.AsString())
		result, _ := dp.Attributes.Value("result")
		gotReloads[result.AsString()] = dp.Value
	}
	require.Equal(t, map[string]int64{"ok": 1, "error": 1}, gotReloads)
}

func TestReplaceIdentity(t *testing.T) {
	for _, tc := range []struct{ name, script, path, with, summary string }{
		{"unchanged", testScript, "ci.lua", "", "default2!"},
		{"new settings", testScript, "ci.lua", `{"label":"new"}`, "new1!"},
		{"new path", testScript, "renamed.lua", "", "default1!"},
		{"new content", strings.Replace(testScript, "default'", "changed'", 1), "ci.lua", "", "changed1!"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRegistry(t, "", nil)
			r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "ci.lua", "")})
			input := pluginwire.ProbeInput{Mode: "ci/build"}
			_, err := r.Probe(t.Context(), input)
			require.NoError(t, err)
			r.ReloadFailed("ci", "ci.lua", errors.New("broken"))
			r.Replace(map[string]Spec{"ci": loadSpec(t, tc.script, tc.path, tc.with)})
			out, err := r.Probe(t.Context(), input)
			require.NoError(t, err)
			require.Equal(t, tc.summary, out.Summary)
			require.Equal(t, []Status{{Name: "ci", Path: tc.path, State: "loaded", Calls: 2, ChannelTypes: []string{"ci/post"}, WaitModes: []string{"ci/build"}}}, r.List())
		})
	}
}

func TestReplaceChangedDescriptorWithSameSource(t *testing.T) {
	const env = "KONTORA_REGISTRY_TEST_PORT"
	script := "local port = os.getenv('" + env + "')\n" + strings.ReplaceAll(testScript, "'pass'", "port")
	r := newRegistry(t, "", nil)
	t.Setenv(env, "pass")
	old := loadSpec(t, script, "ci.lua", "")
	r.Replace(map[string]Spec{"ci": old})
	input := pluginwire.ProbeInput{Mode: "ci/build"}
	out, err := r.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.ProbeResult{Port: "pass", Summary: "default1!"}, out)

	t.Setenv(env, "fail")
	next := loadSpec(t, script, "ci.lua", "")
	require.Equal(t, old.Runtime.ContentHash(), next.Runtime.ContentHash())
	r.Replace(map[string]Spec{"ci": next})
	out, err = r.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.ProbeResult{Port: "fail", Summary: "default1!"}, out)
	require.EqualValues(t, 2, r.List()[0].Calls)
}

func TestReloadFailurePathsAndStaleRows(t *testing.T) {
	r := newRegistry(t, "", nil)
	r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "active.lua", "")})
	input := pluginwire.ProbeInput{Mode: "ci/build"}
	_, err := r.Probe(t.Context(), input)
	require.NoError(t, err)
	r.ReloadFailed("ci", "draft.lua", errors.New("syntax error"))
	want := Status{Name: "ci", Path: "active.lua", FailedPath: "draft.lua", State: "error", Calls: 1, LastError: "syntax error", ChannelTypes: []string{"ci/post"}, WaitModes: []string{"ci/build"}}
	require.Equal(t, []Status{want}, r.List())
	out, err := r.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, "default2!", out.Summary)
	want.Calls++

	r.ReloadFailed("new", "new.lua", errors.New("missing file"))
	require.Equal(t, []Status{want, {Name: "new", Path: "new.lua", State: "error", LastError: "missing file"}}, r.List())
	r.ReloadFailed("other", "other.lua", errors.New("bad descriptor"))
	require.Equal(t, []Status{want, {Name: "other", Path: "other.lua", State: "error", LastError: "bad descriptor"}}, r.List())
	r.ReloadFailed("", "", errors.New("bad config"))
	want.FailedPath = ""
	want.LastError = "bad config"
	require.Equal(t, []Status{want}, r.List())
}

type probeOutcome struct {
	result pluginwire.ProbeResult
	err    error
}

func startProbe(invoke func() (pluginwire.ProbeResult, error)) <-chan probeOutcome {
	ch := make(chan probeOutcome, 1)
	go func() {
		result, err := invoke()
		ch <- probeOutcome{result, err}
	}()
	return ch
}

func holdProbe(ctx context.Context, r *Registry, finish <-chan struct{}) <-chan probeOutcome {
	return startProbe(func() (pluginwire.ProbeResult, error) {
		return call(ctx, r, "ci", "probe", nil, nil, func(ctx context.Context, e *entry, p pluginwire.PluginContext) (pluginwire.ProbeResult, error) {
			select {
			case <-finish:
				return e.Runtime.Probe(ctx, pluginwire.ProbeInput{Mode: "ci/build", Plugin: p, Settings: json.RawMessage(`{"suffix":"!"}`)})
			case <-ctx.Done():
				return pluginwire.ProbeResult{}, ctx.Err()
			}
		})
	})
}

func TestDispatchAcrossGenerations(t *testing.T) {
	for _, change := range []string{"replace", "remove and re-add", "remove"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRegistry(t, "", nil)
				old := loadSpec(t, testScript, "ci.lua", "")
				r.Replace(map[string]Spec{"ci": old})
				finish := make(chan struct{})
				active := holdProbe(t.Context(), r, finish)
				synctest.Wait()

				probe := func() (pluginwire.ProbeResult, error) {
					return r.Probe(t.Context(), pluginwire.ProbeInput{Mode: "ci/build"})
				}
				queued := startProbe(probe)
				prepared := r.PrepareProbe(pluginwire.ProbeInput{Mode: "ci/build"})
				pinned := startProbe(func() (pluginwire.ProbeResult, error) { return prepared(t.Context()) })
				synctest.Wait()
				assertQueued(t, queued)
				assertQueued(t, pinned)

				if change != "replace" {
					r.Replace(nil)
					_, err := probe()
					require.ErrorIs(t, err, ErrUnavailable)
				}
				if change == "remove" {
					close(finish)
					require.NoError(t, (<-active).err)
					require.ErrorIs(t, (<-queued).err, ErrUnavailable)
					require.ErrorIs(t, (<-pinned).err, ErrUnavailable)
					return
				}

				r.Replace(map[string]Spec{"ci": loadSpec(t, testScript, "ci.lua", `{"label":"new"}`), "other": loadSpec(t, testScript, "other.lua", "")})
				later := startProbe(probe)
				synctest.Wait()
				assertQueued(t, queued)
				assertQueued(t, later)
				_, err := r.Doctor(t.Context(), "other")
				require.NoError(t, err)

				close(finish)
				require.ErrorIs(t, (<-pinned).err, ErrUnavailable)
				first, next, last := <-active, <-queued, <-later
				require.NoError(t, first.err)
				require.Equal(t, "default1!", first.result.Summary)
				require.NoError(t, next.err)
				require.NoError(t, last.err)
				require.ElementsMatch(t, []string{"new1!", "new2!"}, []string{next.result.Summary, last.result.Summary})
				synctest.Wait()
				_, err = old.Runtime.Probe(t.Context(), pluginwire.ProbeInput{Mode: "ci/build"})
				require.ErrorContains(t, err, "plugin is closed")
			})
		})
	}
}

func TestWaitingNotificationCannotUseReloadedChannelAndRuntime(t *testing.T) {
	for _, change := range []string{"runtime", "credential", "remove and re-add", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRegistry(t, "", nil)
				channel := &pluginwire.Channel{Name: "team", Type: "ci/post", Secret: "old-token"}
				publish := func(script string, ch *pluginwire.Channel) (route *NotificationRoute) {
					r.ReplaceWithNotifications(map[string]Spec{"ci": loadSpec(t, script, "ci.lua", "")},
						map[string]*pluginwire.Channel{"team": ch}, func(routes map[string]*NotificationRoute) { route = routes["team"] })
					return route
				}
				original := publish(testScript, channel)
				finish := make(chan struct{})
				active := holdProbe(t.Context(), r, finish)
				synctest.Wait()

				queued := make(chan error, 1)
				go func() { queued <- r.DeliverNotification(t.Context(), original, pluginwire.Event{Ticket: "old"}) }()
				synctest.Wait()
				require.Empty(t, queued, "delivery must wait for the probe")

				script := testScript
				switch change {
				case "runtime":
					script = strings.Replace(testScript, "assert(channel.plugin.name == 'ci')", "assert(event.ticket == 'new')", 1)
				case "credential":
					next := *channel
					next.Secret = "new-token"
					channel = &next
				case "remove and re-add":
					r.ReplaceWithNotifications(nil, nil, nil)
				}
				next := publish(script, channel)
				synctest.Wait()
				if change == "unchanged" {
					require.Same(t, original, next)
					require.Empty(t, queued)
				} else {
					require.NotSame(t, original, next)
					require.Len(t, queued, 1, "reload must release the stale waiter without waiting for the slot")
					require.ErrorIs(t, <-queued, ErrNotificationRouteChanged)
					require.ErrorIs(t, r.DeliverNotification(t.Context(), original, pluginwire.Event{}), ErrNotificationRouteChanged)
				}
				close(finish)
				require.NoError(t, (<-active).err)
				if change == "unchanged" {
					require.NoError(t, <-queued)
				}
				require.NoError(t, r.DeliverNotification(t.Context(), next, pluginwire.Event{Ticket: "new"}))
			})
		})
	}
}

func assertQueued(t *testing.T, ch <-chan probeOutcome) {
	t.Helper()
	select {
	case out := <-ch:
		t.Fatalf("call completed before dispatch: %+v", out)
	default:
	}
}

func TestQueuedCallDeadlineAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, shutdown := context.WithCancel(t.Context())
		defer shutdown()
		r := New(ctx, "studio", "dev", "", nil, nil)
		t.Cleanup(func() { require.NoError(t, r.Close(context.Background())) })
		old := loadSpec(t, testScript, "ci.lua", "")
		r.Replace(map[string]Spec{"ci": old})
		active := holdProbe(t.Context(), r, nil)
		synctest.Wait()

		deadline, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		input := pluginwire.ProbeInput{Mode: "ci/build"}
		_, err := r.Probe(deadline, input)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, []Status{{Name: "ci", Path: "ci.lua", State: "loaded", Calls: 1, Errors: 1, Timeouts: 1, ChannelTypes: []string{"ci/post"}, WaitModes: []string{"ci/build"}}}, r.List())

		queued := startProbe(func() (pluginwire.ProbeResult, error) { return r.Probe(t.Context(), input) })
		synctest.Wait()
		assertQueued(t, queued)
		shutdown()
		_, err = r.Probe(t.Context(), input)
		for _, err := range []error{(<-queued).err, err} {
			require.ErrorIs(t, err, ErrUnavailable)
			require.EqualError(t, err, `plugin "ci" is unavailable: registry is shutting down`)
		}
		require.ErrorIs(t, (<-active).err, context.Canceled)
		require.NoError(t, r.Close(t.Context()))
		_, err = old.Runtime.Probe(t.Context(), input)
		require.ErrorContains(t, err, "plugin is closed")
	})
}

func TestPluginLogOwnership(t *testing.T) {
	logs := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(logs, alias))
	script := strings.Replace(testScript, "doctor = function(p) return", "doctor = function(p) print(p.settings.label) return", 1)
	primary := newRegistry(t, logs, nil)
	primary.Replace(map[string]Spec{
		"ci": loadSpec(t, script, "ci.lua", `{"label":"primary-lower"}`),
		"CI": loadSpec(t, script, "ci.lua", `{"label":"primary-upper"}`),
	})
	secondary := newRegistry(t, alias, nil)
	secondary.Replace(map[string]Spec{"ci": loadSpec(t, script, "ci.lua", `{"label":"secondary-only"}`)})
	_, err := primary.Doctor(t.Context(), "ci")
	require.NoError(t, err)
	_, err = primary.Doctor(t.Context(), "CI")
	require.NoError(t, err)
	_, err = secondary.Doctor(t.Context(), "ci")
	require.NoError(t, err)

	root := filepath.Join(logs, "plugins")
	lower := filepath.Join(root, "ci.log")
	upper := filepath.Join(root, pluginLogName("CI"))
	fallback, err := filepath.Glob(filepath.Join(root, ".registry-*", "ci.log"))
	require.NoError(t, err)
	require.Len(t, fallback, 1)
	for _, pair := range [][2]string{{lower, "primary-lower"}, {upper, "primary-upper"}, {fallback[0], "secondary-only"}} {
		data, err := os.ReadFile(pair[0])
		require.NoError(t, err)
		require.True(t, strings.HasSuffix(string(data), " msg="+pair[1]+"\n"))
		require.Equal(t, 1, strings.Count(string(data), "\n"))
	}

	require.NoError(t, os.Truncate(lower, logLimit))
	_, err = secondary.Doctor(t.Context(), "ci")
	require.NoError(t, err)
	require.NoFileExists(t, lower+".1")
	_, err = primary.Doctor(t.Context(), "ci")
	require.NoError(t, err)
	require.FileExists(t, lower+".1")
	require.NoFileExists(t, fallback[0]+".1")

	require.NoError(t, primary.Close(t.Context()))
	next := newRegistry(t, logs, nil)
	next.Replace(map[string]Spec{"ci": loadSpec(t, script, "ci.lua", `{"label":"next-owner"}`)})
	_, err = next.Doctor(t.Context(), "ci")
	require.NoError(t, err)
	_, err = primary.logFiles["ci"].Write([]byte("late write\n"))
	require.ErrorIs(t, err, os.ErrClosed)
	data, err := os.ReadFile(lower)
	require.NoError(t, err)
	require.Contains(t, string(data), "next-owner")
	require.NotContains(t, string(data), "late write")
}

func TestLogRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugins", "ci.log")
	f := &logFile{path: path}
	_, err := f.Write([]byte("first\n"))
	require.NoError(t, err)
	require.NoError(t, os.Truncate(path, logLimit))
	_, err = f.Write([]byte("second\n"))
	require.NoError(t, err)
	first, err := os.Stat(path + ".1")
	require.NoError(t, err)
	require.EqualValues(t, logLimit, first.Size())
	require.NoError(t, os.Truncate(path, logLimit))
	_, err = f.Write([]byte("third\n"))
	require.NoError(t, err)
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 2)
	log, err := os.ReadFile(path + ".1")
	require.NoError(t, err)
	require.Equal(t, "second\n", string(log[:7]))
	log, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "third\n", string(log))
}
