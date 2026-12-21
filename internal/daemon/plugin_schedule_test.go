package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
)

func startScheduleRegistry(t *testing.T, d *Daemon) func() {
	t.Helper()
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	return stop
}

func TestPluginScheduleRestart(t *testing.T) {
	h := newReloadHarness(t)
	// Use the daemon's canonical board path even when seeding the first slot
	// with a test clock before starting the scheduler.
	board, err := filepath.EvalSymlinks(h.tasksDir)
	require.NoError(t, err)
	h.tasksDir = board
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k=require('kontora')
return k.plugin{name='ci',api_version=2,permissions={'state.read','state.write'},
 settings={{name='label',type='string',default='build'}},
 schedules={{id='poll',schedule='5m',run=function(i)
   assert(i.plugin.name=='sample' and i.plugin.settings.label=='build')
   assert(i.id=='sample/poll' and i.source=='primary' and i.request_id:match('^schedule%-'))
   local prev=k.state.get('last') or {count=0}
   k.state.set('last',{count=prev.count+1,at=i.scheduled_for})
 end}}}`), 0o600))
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {sample: {package: %q, grants: [state.read, state.write]}}\n", dir, path)})
	first := h.newDaemonWithConfig(t, cfg)
	stop := startScheduleRegistry(t, first)
	plugins := first.pluginRuntime.Load().Interactive()
	s := first.newPluginSchedules()
	due := time.Now().UTC().Add(-5 * time.Second)
	calls, err := s.admit(plugins, due.Add(-5*time.Minute))
	require.NoError(t, err)
	require.Empty(t, calls)
	stop()

	var agents atomic.Int32
	d := h.newDaemonWithConfig(t, cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
		agents.Add(1)
		return process.Result{}, nil
	}))
	stop = runDaemon(t, d)
	require.Eventually(t, func() bool {
		rows := d.ListPlugins()
		return len(rows) == 1 && rows[0].Calls > 0
	}, 5*time.Second, 10*time.Millisecond)
	require.Zero(t, d.ListPlugins()[0].Errors)
	stop()
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "sample"})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 1)
	attempt := history.Attempts[0]
	key := "sample/poll/schedule/" + due.Format(time.RFC3339Nano)
	require.Equal(t, pluginwire.Trigger{Plugin: "sample", Kind: "schedule", Callback: "sample/poll",
		RequestID: fmt.Sprintf("schedule-%x", sha256.Sum256([]byte(key)))}, attempt.Trigger)
	require.Equal(t, pluginwire.OK, attempt.Outcome)
	require.Equal(t, pluginwire.Complete, attempt.Decision)
	state, err := os.ReadFile(filepath.Join(dir, "sample", "state.json"))
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"last":{"count":1,"at":%q}}`, due.Format(time.RFC3339Nano)), string(state))
	require.Zero(t, agents.Load())
	require.Empty(t, d.automationJobs)
	automationAssertNoTickets(t, h.testHarness)

	// An actual new installation ID must still observe the accepted slot.
	restarted := h.newDaemonWithConfig(t, cfg)
	startScheduleRegistry(t, restarted)
	current := restarted.pluginRuntime.Load().Interactive()
	require.NotEqual(t, plugins[0].Generation, current[0].Generation)
	s = restarted.newPluginSchedules()
	calls, err = s.admit(current, due.Add(30*time.Second))
	require.NoError(t, err)
	require.Empty(t, calls)
	require.Equal(t, due, s.receipts["sample/poll"].ScheduledFor)
	require.Equal(t, due.Add(5*time.Minute), s.receipts["sample/poll"].Next)
}

func TestPluginScheduleCrashAtAdmission(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	s := d.newPluginSchedules()
	plugins := []registry.InteractivePlugin{{Name: "ci", Identity: "v1", Descriptor: pluginwire.Descriptor{
		Schedules: []pluginwire.ScheduleDescriptor{{ID: "pull", Schedule: "1m"}},
	}}}
	now := time.Date(2026, 1, 1, 1, 2, 3, 0, time.UTC)
	calls, err := s.admit(nil, now)
	require.NoError(t, err)
	require.Empty(t, calls)
	require.NoDirExists(t, filepath.Join(h.tasksDir, ".plugin-schedules"))
	calls, err = s.admit(plugins, now)
	require.NoError(t, err)
	require.Empty(t, calls)
	for path, perm := range map[string]os.FileMode{filepath.Dir(s.path): 0o700, s.path: 0o600} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, perm, info.Mode().Perm())
	}

	// A failed replacement must not authorize the callback or consume the slot.
	due := now.Add(time.Minute)
	require.NoError(t, os.Rename(s.path, s.path+".old"))
	require.NoError(t, os.Mkdir(s.path, 0o700))
	calls, err = s.admit(plugins, due)
	require.Error(t, err)
	require.Empty(t, calls)
	require.NoError(t, os.Remove(s.path))
	require.NoError(t, os.Rename(s.path+".old", s.path))
	calls, err = d.newPluginSchedules().admit(plugins, due)
	require.NoError(t, err)
	require.Len(t, calls, 1)
	require.Equal(t, due, calls[0].at)

	// Simulate a crash after the sync and before invoking Lua. No retry, even
	// with a backwards clock. Only the following slot can be admitted.
	s = d.newPluginSchedules()
	for _, at := range []time.Time{now, due, due.Add(59 * time.Second)} {
		calls, err = s.admit(plugins, at)
		require.NoError(t, err)
		require.Empty(t, calls)
	}
	calls, err = s.admit(plugins, due.Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, calls, 1)
	require.Equal(t, due.Add(time.Minute), calls[0].at)

	bad := []byte(`{"ci/pull":{"identity":"v1"}}`)
	require.NoError(t, os.WriteFile(s.path, bad, 0o600))
	calls, err = d.newPluginSchedules().admit(plugins, due.Add(2*time.Minute))
	require.ErrorContains(t, err, "invalid plugin schedule receipt")
	require.Empty(t, calls)
	data, err := os.ReadFile(s.path)
	require.NoError(t, err)
	require.Equal(t, bad, data)
}

func TestPluginScheduleMissedAndOverlapping(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	s := d.newPluginSchedules()
	plugins := []registry.InteractivePlugin{{Name: "ci", Identity: "v1", Descriptor: pluginwire.Descriptor{
		Schedules: []pluginwire.ScheduleDescriptor{{ID: "pull", Schedule: "5m"}, {ID: "push", Schedule: "5m"}},
	}}}
	now := time.Date(2026, 1, 1, 1, 2, 3, 0, time.UTC)
	_, err := s.admit(plugins, now)
	require.NoError(t, err)
	calls, err := s.admit(plugins, now.Add(6*time.Minute))
	require.NoError(t, err)
	require.Len(t, calls, 2) // exactly one minute late is still eligible
	done := make(chan struct{})
	s.running["ci/pull"] = done
	calls, err = s.admit(plugins, now.Add(10*time.Minute))
	require.NoError(t, err)
	require.Len(t, calls, 1)
	require.Equal(t, "ci/push", calls[0].id)
	require.Equal(t, "overlap", s.receipts["ci/pull"].Disposition)
	close(done)
	calls, err = s.admit(plugins, now.Add(10*time.Minute+time.Second))
	require.NoError(t, err)
	require.Empty(t, calls)
	s = d.newPluginSchedules()
	calls, err = s.admit(plugins, now.Add(24*time.Hour+2*time.Minute))
	require.NoError(t, err)
	require.Empty(t, calls)
	require.Equal(t, "missed", s.receipts["ci/pull"].Disposition)
	due := now.Add(24*time.Hour + 5*time.Minute)
	calls, err = s.admit(plugins, due)
	require.NoError(t, err)
	require.Len(t, calls, 2)
	require.Equal(t, due, calls[0].at)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Empty(t, history.Attempts, "schedule admission alone does not run a callback")
}

func TestPluginScheduleReload(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "ci.lua")
	write := func(schedule, timezone string) {
		t.Helper()
		source := fmt.Sprintf(`return require('kontora').plugin{name='ci',api_version=2,
 schedules={{id='pull',schedule=%q,timezone=%q,run=function() error('private-schedule-error') end}}}`, schedule, timezone)
		require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	}
	write("1m", "UTC")
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {sample: {package: %q}}\n", path)}))
	startScheduleRegistry(t, d)
	r := d.pluginRuntime.Load()
	s := d.newPluginSchedules()
	now := time.Date(2024, 11, 3, 5, 0, 0, 0, time.UTC)
	_, err := s.admit(r.Interactive(), now)
	require.NoError(t, err)
	for _, invalid := range []struct{ schedule, zone, want string }{
		{"", "UTC", "schedule is required"},
		{"0 0 31 2 *", "UTC", "cron"},
		{"1m", "Not/AZone", "timezone"},
	} {
		write(invalid.schedule, invalid.zone)
		require.ErrorContains(t, d.ReloadPlugin(t.Context(), "sample"), invalid.want)
	}
	calls, err := s.admit(r.Interactive(), now.Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, calls, 1)
	write("30 1 * * *", "America/New_York")
	require.NoError(t, d.ReloadPlugin(t.Context(), "sample"))
	old := calls[0]
	require.ErrorIs(t, d.invokePluginSchedule(t.Context(), r, old), registry.ErrUnavailable)
	calls, err = s.admit(r.Interactive(), now.Add(2*time.Minute))
	require.NoError(t, err)
	require.Empty(t, calls) // the old interval was due, the replacement is not
	// 01:30 occurs twice at the DST fold, with two distinct UTC receipts.
	for _, offset := range []time.Duration{30 * time.Minute, 90 * time.Minute} {
		calls, err = s.admit(r.Interactive(), now.Add(offset))
		require.NoError(t, err)
		require.Len(t, calls, 1)
		require.Equal(t, now.Add(offset), calls[0].at)
	}
	require.Error(t, d.invokePluginSchedule(t.Context(), r, calls[0]))
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "sample", Limit: 2})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	stale := history.Attempts[1]
	require.Equal(t, old.id, stale.Callback)
	require.Equal(t, old.generation, stale.InstallID)
	require.Equal(t, pluginwire.Unavailable, stale.Outcome)
	require.Equal(t, pluginwire.Discarded, stale.Decision)
	failed, err := d.pluginHistory.Trace(history.Attempts[0].TraceID)
	require.NoError(t, err)
	require.Equal(t, calls[0].generation, failed.InstallID)
	require.NotEqual(t, stale.RequestID, failed.RequestID)
	require.Equal(t, pluginwire.Error, failed.Outcome)
	require.Equal(t, pluginwire.Failed, failed.Decision)
	require.NotContains(t, fmt.Sprintf("%+v", failed), "private-schedule-error")
	r.Replace(nil)
	calls, err = s.admit(r.Interactive(), now.Add(24*time.Hour))
	require.NoError(t, err)
	require.Empty(t, calls)
	data, err := os.ReadFile(s.path)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(data))
}
