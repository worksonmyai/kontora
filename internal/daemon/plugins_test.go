package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDaemonReloadsPluginScripts(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "my-ci.lua")
	otherPath := filepath.Join(dir, "other.lua")
	script := func(summary string) []byte {
		return fmt.Appendf(nil, `
local count = 0
return require('kontora').plugin {
  name = 'example', version = '1',
  waits = {{mode = 'build', default_poll = '1m', min_poll = '1s', ports = {'pass'},
    probe = function()
      count = count + 1
      print('hello')
      return { summary = %q .. count }
    end}},
}`, summary)
	}
	base := fmt.Sprintf("plugins_dir: %q\n", dir)
	configText := func(extra string) string { return h.yaml(configOpts{extra: base + extra}) }
	require.NoError(t, os.WriteFile(path, script("before-"), 0o600))
	require.NoError(t, os.WriteFile(otherPath, script("other-"), 0o600))
	d := h.newDaemonWithConfig(t, configText("plugins: {my-ci: {path: my-ci.lua}, other: {path: other.lua}}\n"))

	// The startup load already owns a working runtime even if the script changes before Run.
	bad := []byte(strings.Repeat("\n", 11) + "local = 1")
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	require.NoError(t, os.WriteFile(path, bad, 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-errCh)
	})
	require.Eventually(t, func() bool {
		r := d.plugins()
		if r == nil {
			return false
		}
		statuses := d.ListPlugins()
		return len(statuses) == 2 && statuses[0].State == "error" && strings.Contains(statuses[0].LastError, "my-ci.lua:12")
	}, 5*time.Second, 10*time.Millisecond)
	failed := d.ListPlugins()[0]
	require.Equal(t, []string{"my-ci/build"}, failed.WaitModes)
	require.Equal(t, &registry.ReloadError{Message: failed.LastError, Scope: "plugin"}, failed.ReloadError)
	require.Empty(t, failed.FailedPath)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(script("before-"))), failed.ActiveRuntime.SourceSHA256)
	require.Equal(t, "example", failed.ActiveRuntime.Name)
	require.Equal(t, "my-ci/build", d.GetConfig().WaitModes[0].Mode)
	nextPluginEvent := func() {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case event := <-events:
				if event.Type == "plugins_updated" {
					return
				}
			case <-deadline:
				t.Fatal("missing plugins_updated event")
			}
		}
	}
	nextPluginEvent()
	r := d.plugins()
	probe := func(name string) (pluginwire.ProbeResult, error) {
		return r.Probe(t.Context(), pluginwire.ProbeInput{Mode: name + "/build"})
	}
	out, err := probe("my-ci")
	require.NoError(t, err)
	require.Equal(t, "before-1", out.Summary)
	out, err = probe("other")
	require.NoError(t, err)
	require.Equal(t, "other-1", out.Summary)
	log, err := os.ReadFile(filepath.Join(h.logsDir, "plugins", "my-ci.log"))
	require.NoError(t, err)
	require.Contains(t, string(log), "hello")

	require.NoError(t, atomicWriteFile(path, script("after-"), 0o600))
	require.Eventually(t, func() bool {
		out, err := probe("my-ci")
		return err == nil && strings.HasPrefix(out.Summary, "after-")
	}, 5*time.Second, 10*time.Millisecond)
	loaded := d.ListPlugins()[0]
	require.Equal(t, "loaded", loaded.State)
	require.Nil(t, loaded.ReloadError)
	require.NotEqual(t, failed.ActiveRuntime.InstallID, loaded.ActiveRuntime.InstallID)
	out, err = probe("other")
	require.NoError(t, err)
	require.Equal(t, "other-2", out.Summary)

	before := d.config()
	unsupported := strings.Replace(string(script("unsupported-")), "version = '1'", "version = '1', api_version = 2", 1)
	require.NoError(t, atomicWriteFile(path, []byte(unsupported), 0o600))
	require.Eventually(t, func() bool {
		statuses := r.List()
		return len(statuses) == 2 && statuses[0].State == "error" && strings.Contains(statuses[0].LastError, "api_version must be the Lua number 1") &&
			statuses[1].State == "loaded"
	}, 5*time.Second, 10*time.Millisecond)
	require.Same(t, before, d.config())
	rejected := r.List()[0]
	require.Equal(t, loaded.ActiveRuntime, rejected.ActiveRuntime)
	require.Equal(t, "plugin", rejected.ReloadError.Scope)
	require.Empty(t, rejected.FailedPath)
	out, err = probe("my-ci")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(out.Summary, "after-"), out.Summary)

	h.writeConfigAtomic(t, configText("plugins: {other: {path: other.lua}}\n"))
	require.Eventually(t, func() bool {
		statuses := r.List()
		return len(statuses) == 1 && statuses[0].Name == "other"
	}, 5*time.Second, 10*time.Millisecond)
	_, err = probe("my-ci")
	require.ErrorIs(t, err, registry.ErrUnavailable)

	newDir := t.TempDir()
	target := filepath.Join(newDir, "replacement.lua")
	h.writeConfigAtomic(t, configText(fmt.Sprintf("plugins: {my-ci: {path: %q}}\n", target)))
	require.Eventually(t, func() bool {
		for _, status := range r.List() {
			if status.Name == "my-ci" && status.State == "error" && status.Path == target {
				return strings.Contains(h.logBuf.String(), "replacement.lua")
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, atomicWriteFile(target, script("replacement-"), 0o600))
	require.Eventually(t, func() bool {
		out, err := probe("my-ci")
		return err == nil && strings.HasPrefix(out.Summary, "replacement-")
	}, 5*time.Second, 10*time.Millisecond)
	require.NotEqual(t, loaded.ActiveRuntime.InstallID, r.List()[0].ActiveRuntime.InstallID)
	require.Nil(t, r.List()[0].ReloadError)
}

func TestPluginPackageReload(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "provider")
	module := filepath.Join(root, "lib", "checks", "version.lua")
	require.NoError(t, os.MkdirAll(filepath.Dir(module), 0o700))
	require.NoError(t, os.WriteFile(module, []byte(`return 'first'`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "plugin.lua"), []byte(`
local version = require('checks.version')
return require('kontora').plugin {
  name='provider', version=version, api_version=2, permissions={'tickets.read'},
  commands={{id='version', label='Version', scope='board', result={{name='version', type='string'}},
    run=function() return {version=version} end}},
  views={{id='info', kind='page', label='Info',
    render=function() return {components={{type='text',text=version}}} end}},
  subscriptions={{id='changed', event='worktree_removed', durable=true,
    handle=function() assert(version=='second') end}},
  waits={{mode='build', default_poll='1m', min_poll='1s', ports={'pass'},
    probe=function() return {summary=version} end}},
}`), 0o600))
	configText := func(grants string) string {
		return h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: provider, grants: [%s]}}\n", dir, grants)})
	}
	d := h.newDaemonWithConfig(t, configText("tickets.read"))
	// The module can change after the startup load but before the daemon starts watching it.
	require.NoError(t, atomicWriteFile(module, []byte(`return 'second'`), 0o600))
	runDaemon(t, d)
	wait := func(match func(registry.Status) bool) registry.Status {
		t.Helper()
		var status registry.Status
		require.Eventually(t, func() bool {
			rows := d.ListPlugins()
			if len(rows) != 1 || rows[0].ActiveRuntime == nil {
				return false
			}
			status = rows[0]
			return match(status)
		}, 5*time.Second, 20*time.Millisecond)
		return status
	}
	assertReload := func(status registry.Status, decision pluginwire.Reason) {
		t.Helper()
		require.Eventually(t, func() bool {
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "ci"})
			if err != nil {
				return false
			}
			for _, a := range history.Attempts {
				if a.Kind == "reload" && a.InstallID == status.ActiveRuntime.InstallID && a.Decision == decision {
					return a.Version == status.ActiveRuntime.Version && a.Outcome == ""
				}
			}
			return false
		}, 5*time.Second, 20*time.Millisecond)
	}
	loaded := wait(func(s registry.Status) bool { return s.ActiveRuntime.Version == "second" })
	require.Equal(t, []string{"tickets.read"}, loaded.Grants)
	catalog, err := d.PluginCatalog(t.Context(), "")
	require.NoError(t, err)
	require.NoError(t, atomicWriteFile(module, []byte(`local =`), 0o600))
	failed := wait(func(s registry.Status) bool { return s.State == "error" })
	require.Equal(t, loaded.ActiveRuntime, failed.ActiveRuntime)
	assertReload(failed, pluginwire.Failed)
	require.Equal(t, "ci/build", d.GetConfig().WaitModes[0].Mode)
	waitForPluginSummary(t, d, "second")
	cmd, err := d.RunPlugin(t.Context(), pluginwire.CommandRequest{
		Board: catalog.Board, Revision: catalog.Revision, Source: "primary", Command: "ci/version", RequestID: "version",
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"version":"second"}`, string(cmd.Result))
	view, err := d.PluginView(t.Context(), pluginwire.ViewRequest{
		Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: "ci/info",
	})
	require.NoError(t, err)
	require.Equal(t, []pluginwire.Component{{Type: "text", Text: "second"}}, view.Components)
	require.NoError(t, d.publishPluginObservation(event.Event{Kind: event.WorktreeRemoved, TicketID: "tst-reload"}))
	require.Eventually(t, func() bool {
		rows, err := d.PluginDeliveries(t.Context())
		return err == nil && len(rows) == 1 && rows[0].Subscription == "ci/changed" && rows[0].State == "acked"
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, atomicWriteFile(module, []byte(`return 'third'`), 0o600))
	fixed := wait(func(s registry.Status) bool { return s.ActiveRuntime.Version == "third" })
	require.NotEqual(t, loaded.ActiveRuntime.InstallID, fixed.ActiveRuntime.InstallID)
	assertReload(fixed, pluginwire.Applied)
	added := filepath.Join(root, "lib", "new", "extra.lua")
	require.NoError(t, os.MkdirAll(filepath.Dir(added), 0o700))
	require.NoError(t, atomicWriteFile(added, []byte(`return {}`), 0o600))
	wait(func(s registry.Status) bool { return s.ActiveRuntime.SourceSHA256 != fixed.ActiveRuntime.SourceSHA256 })
	require.NoError(t, os.Remove(added))
	removed := wait(func(s registry.Status) bool { return s.ActiveRuntime.SourceSHA256 == fixed.ActiveRuntime.SourceSHA256 })

	h.writeConfigAtomic(t, configText(""))
	revoked := wait(func(s registry.Status) bool { return len(s.Grants) == 0 })
	require.NotEqual(t, removed.ActiveRuntime.InstallID, revoked.ActiveRuntime.InstallID)
	require.Equal(t, removed.ActiveRuntime.SourceSHA256, revoked.ActiveRuntime.SourceSHA256)
	require.NoError(t, os.Remove(module))
	failed = wait(func(s registry.Status) bool { return s.State == "error" })
	require.Equal(t, revoked.ActiveRuntime, failed.ActiveRuntime)
	waitForPluginSummary(t, d, "third")
	require.NoError(t, atomicWriteFile(module, []byte(`return 'fourth'`), 0o600))
	wait(func(s registry.Status) bool { return s.ActiveRuntime.Version == "fourth" })
}

func TestPluginSubscriptionReload(t *testing.T) {
	for _, tc := range []struct {
		name, edit, wantState string
		fail                  bool
	}{
		{name: "unchanged", wantState: "pending"},
		{name: "reordered grants", edit: "reorder", wantState: "pending"},
		{name: "new settings", edit: "settings", wantState: "quarantined"},
		{name: "new source", edit: "source", wantState: "quarantined"},
		{name: "failed quarantine on replacement", edit: "source", fail: true},
		{name: "failed quarantine on removal", edit: "remove", fail: true},
		{name: "operator reconciles after removal", edit: "remove", wantState: "quarantined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			const source = `return require('kontora').plugin{
  name='ci',api_version=2,permissions={'state.read','state.write'},
  settings={{name='label',type='string'}},
  subscriptions={{id='watch',event='worktree_removed',durable=true,
    handle=function(i) assert(i.plugin.settings.label=='first') end}},
}`
			path := writePluginEventScript(t, source)
			cfg := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q, grants: [state.read, state.write], with: {label: first}}}\n", t.TempDir(), path)})
			d := h.newDaemonWithConfig(t, cfg)
			startScheduleRegistry(t, d)
			require.NoError(t, d.openPluginJournal(h.tasksDir))
			if tc.fail {
				d.pluginJournal.Checkpoint = func(point string) error {
					if point == "before-quarantine" {
						return os.ErrPermission
					}
					return nil
				}
			}
			e := event.Event{Kind: event.WorktreeRemoved, TicketID: "tst-reload"}
			require.NoError(t, d.publishPluginObservation(e))
			before := d.config()
			routes := d.pluginSubscriptions.Load()
			installed := d.ListPlugins()[0].ActiveRuntime
			switch tc.edit {
			case "reorder":
				h.writeConfig(t, strings.Replace(cfg, "state.read, state.write", "state.write, state.read", 1))
			case "settings":
				h.writeConfig(t, strings.Replace(cfg, "label: first", "label: second", 1))
			case "source":
				require.NoError(t, os.WriteFile(path, []byte(source+"\n-- changed"), 0o600))
			case "remove":
				h.writeConfig(t, h.yaml(configOpts{}))
			}
			if tc.fail {
				err := d.ReloadPlugin(t.Context(), "ci")
				require.ErrorIs(t, err, os.ErrPermission)
				require.ErrorContains(t, err, "reconciling plugin subscriptions")
				require.Same(t, before, d.config())
				require.Same(t, routes, d.pluginSubscriptions.Load())
				status := d.ListPlugins()[0]
				require.Equal(t, installed, status.ActiveRuntime)
				require.NotNil(t, status.ReloadError)
				require.NoError(t, d.invokeSubscription(t.Context(), routes.byID["ci/watch"], e, 1))
				return
			}
			require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
			rows, err := d.PluginDeliveries(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, tc.wantState, rows[0].State)
			row := rows[0]
			require.Equal(t, routes.byID["ci/watch"].Identity, row.Identity)
			if tc.edit == "remove" {
				require.Empty(t, d.pluginSubscriptions.Load().byID)
				resolve := func(identity string) error {
					return d.ResolvePluginDelivery(t.Context(), row.Subscription, row.EventID, identity)
				}
				require.ErrorContains(t, resolve("stale"), "conflict")
				require.NoError(t, resolve(row.Identity))
				require.ErrorContains(t, resolve(row.Identity), "conflict")
				rows, err = d.PluginDeliveries(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, "cancelled", rows[0].State)
				require.NotZero(t, rows[0].ResolvedAt)
				require.Equal(t, "operator reconciled", rows[0].Resolution)
				return
			}
			s := d.pluginSubscriptions.Load().byID["ci/watch"]
			require.Equal(t, d.ListPlugins()[0].ActiveRuntime.InstallID, s.generation)
			require.Equal(t, tc.wantState == "pending", s.Identity == routes.byID["ci/watch"].Identity)
		})
	}
}

func TestRejectedReloadKeepsPendingSubscription(t *testing.T) {
	h, d, _, _ := automationFixture(t)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	s := pluginSubscription{Subscription: "ci/watch", Identity: "current", name: "ci", kind: event.WorktreeRemoved}
	routes := &pluginSubscriptions{byID: map[string]pluginSubscription{s.Subscription: s}, durable: []pluginSubscription{s}}
	d.pluginSubscriptions.Store(routes)
	require.NoError(t, d.publishPluginObservation(event.Event{Kind: s.kind, TicketID: "tst-reload"}))

	before, err := d.PluginDeliveries(t.Context())
	require.NoError(t, err)
	require.Len(t, before, 1)
	row := before[0]
	var checked bool
	d.pluginJournal.Checkpoint = func(point string) error {
		if point == "after-quarantine" {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- d.ResolvePluginDelivery(ctx, row.Subscription, row.EventID, row.Identity) }()
			select {
			case err := <-result:
				require.ErrorIs(t, err, context.DeadlineExceeded)
				checked = true
			case <-time.After(time.Second):
				t.Error("resolution did not wait for reload with the caller's context")
			}
		}
		return nil
	}
	next := *d.config()
	next.Automations = map[string]automation.Spec{"invalid": {}}
	err = d.publishReloadConfig(&next, nil, func() { t.Fatal("installed a rejected candidate") })
	require.True(t, checked)
	require.ErrorContains(t, d.ResolvePluginDelivery(t.Context(), row.Subscription, row.EventID, row.Identity), "conflict")
	require.ErrorIs(t, err, automation.ErrValidation)
	require.Same(t, routes, d.pluginSubscriptions.Load())
	rows, err := d.PluginDeliveries(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "pending", rows[0].State)
}

func TestPluginReloadDiagnosticsForConfigFailure(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "ci.lua")
	source := []byte(`return require('kontora').plugin {name='example', version='1', api_version=1,
  settings={{name='label', type='string', default='unset'}},
  doctor=function(p) return {{level='ok', name='label', detail=p.settings.label}} end,
}`)
	require.NoError(t, os.WriteFile(path, source, 0o600))
	configText := func(label string) string {
		return h.yaml(configOpts{extra: fmt.Sprintf("plugins: {ci: {path: %q, with: {label: %q}}}\n", path, label)})
	}
	initial := configText("first")
	d := h.newDaemonWithConfig(t, initial)
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	before := d.ListPlugins()[0]
	require.Equal(t, 1, before.ActiveRuntime.APIVersion)
	require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
	require.Equal(t, before, d.ListPlugins()[0])

	draft := initial + "broken: [\n"
	require.ErrorIs(t, d.PutRawConfig(draft), web.ErrInvalidConfig)
	require.Equal(t, before, d.ListPlugins()[0])
	h.writeConfigAtomic(t, draft)
	require.Error(t, d.ReloadPlugin(t.Context(), "ci"))
	failed := d.ListPlugins()[0]
	require.Equal(t, "error", failed.State)
	require.NotEmpty(t, failed.LastError)
	require.Equal(t, &registry.ReloadError{Message: failed.LastError, Scope: "config"}, failed.ReloadError)
	require.Equal(t, before.ActiveRuntime, failed.ActiveRuntime)
	require.Empty(t, failed.FailedPath)

	h.writeConfigAtomic(t, initial)
	require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
	require.Equal(t, before, d.ListPlugins()[0])
	h.writeConfigAtomic(t, configText("second"))
	require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
	after := d.ListPlugins()[0]
	require.NotEqual(t, before.ActiveRuntime.InstallID, after.ActiveRuntime.InstallID)
	require.Equal(t, before.ActiveRuntime.SourceSHA256, after.ActiveRuntime.SourceSHA256)
	rows, err := d.plugins().Doctor(t.Context(), "ci")
	require.NoError(t, err)
	require.Equal(t, []pluginwire.DoctorRow{{Level: "ok", Name: "label", Detail: "second"}}, rows)
}

func TestPluginReloadFailureAttribution(t *testing.T) {
	for _, tc := range []struct {
		name, edit, wantError, candidate, scope, failedPath string
		legacyNamed                                         bool
	}{
		{name: "path extension", edit: "plugins: {ci: {path: invalid.txt}}\n", wantError: `plugin "ci": path must name a .lua file`, candidate: "ci", scope: "plugin"},
		{name: "path resolution on restart", edit: "plugins_dir: relative\nplugins: {ci: {path: ci.lua}}\n", wantError: `plugin "ci" (ci.lua): plugins_dir must be absolute`, candidate: "ci", scope: "plugin"},
		{name: "settings", edit: "plugins: {ci: {path: ci.lua, with: {label: false}}}\n", wantError: `plugin "ci": with.label must have type string`, candidate: "ci", scope: "plugin"},
		{name: "new candidate settings", edit: "plugins: {new: {path: ci.lua, with: {label: false}}}\n", wantError: `plugin "new": with.label must have type string`, candidate: "new", scope: "plugin"},
		{name: "global validation", edit: "max_concurrent_epic_supervisors: -1\n", wantError: "max_concurrent_epic_supervisors must not be negative", scope: "config"},
		{name: "script load", edit: "plugins: {ci: {path: missing.lua}}\n", wantError: `plugin "ci"`, candidate: "ci", scope: "plugin", failedPath: "missing.lua", legacyNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "ci.lua")
			require.NoError(t, os.WriteFile(path, []byte(`return require('kontora').plugin {
  name='example', version='1', settings={{name='label', type='string'}},
}`), 0o600))
			initial := fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {path: ci.lua}, other: {path: ci.lua}}\n", dir)
			mp, collect := h.manualMetrics()
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: initial}), WithMeterProvider(mp))
			stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
			require.NoError(t, err)
			d.startupPlugins = nil
			t.Cleanup(stop)
			before := d.ListPlugins()
			require.Len(t, before, 2)
			activeConfig := d.config()

			h.writeConfig(t, h.yaml(configOpts{extra: tc.edit}))
			err = d.ReloadPlugin(t.Context(), "ci")
			require.ErrorContains(t, err, tc.wantError)
			require.Same(t, activeConfig, d.config())
			statuses := d.ListPlugins()
			if tc.candidate == "new" {
				require.Len(t, statuses, 3)
				require.Equal(t, registry.Status{
					Name: "new", Path: "ci.lua", State: "error", LastError: err.Error(),
					ReloadError: &registry.ReloadError{Message: err.Error(), Scope: "plugin"},
				}, statuses[1])
				statuses = []registry.Status{statuses[0], statuses[2]}
			}
			require.Len(t, statuses, 2)
			for i, want := range before {
				if !tc.legacyNamed || want.Name == tc.candidate {
					want.State, want.LastError = "error", err.Error()
				}
				if want.Name == tc.candidate && tc.failedPath != "" {
					want.FailedPath = filepath.Join(dir, tc.failedPath)
				}
				if tc.scope == "config" || want.Name == tc.candidate {
					want.ReloadError = &registry.ReloadError{Message: err.Error(), Scope: tc.scope}
				}
				require.Equal(t, want, statuses[i])
			}

			diagnostics, err := d.PluginDiagnostics(t.Context())
			require.NoError(t, err)
			require.Len(t, diagnostics.Plugins, 2)
			for _, p := range diagnostics.Plugins {
				if tc.scope == "config" || p.Name == tc.candidate {
					require.Equal(t, tc.scope, p.ReloadErrorScope)
				} else {
					require.Empty(t, p.ReloadErrorScope)
					require.Equal(t, "loaded", p.Status)
				}
			}
			h.writeConfig(t, h.yaml(configOpts{extra: initial}))
			require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
			require.Equal(t, before, d.ListPlugins())
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1, "clearing a reload error did not install a runtime")
			failure := history.Attempts[0]
			require.Equal(t, pluginwire.Failed, failure.Decision)
			require.Equal(t, tc.candidate, failure.Plugin)
			if tc.candidate == "ci" {
				require.Equal(t, before[0].ActiveRuntime.InstallID, failure.InstallID)
			} else {
				require.Empty(t, failure.InstallID)
			}
			stop()
			reloads := collect()["kontora.plugin.reloads"]
			if tc.legacyNamed {
				require.Equal(t, map[string]int64{"ci": 2, "other": 1}, sumByAttr(t, reloads, "plugin"))
				require.EqualValues(t, 1, sumByAttr(t, reloads, "result")["error"])
			} else {
				require.Equal(t, map[string]int64{"ci": 2, "other": 2}, sumByAttr(t, reloads, "plugin"))
				require.EqualValues(t, 2, sumByAttr(t, reloads, "result")["error"])
			}
		})
	}
}

func TestManualPluginReloadPublishesEventsWithoutWatcher(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "ci.lua")
	require.NoError(t, os.WriteFile(path, versionedPluginScript("1"), 0o600))
	var cancelActive context.CancelFunc
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {ci: {path: %q}}\n", path)}), WithConfigOverride(func(*config.Config) {
		if cancelActive != nil {
			cancelActive()
		}
	}))
	// Start only the registry. Running the daemon would let a watcher reload
	// the script first, so the event might not come from the manual request.
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()

	require.NoError(t, atomicWriteFile(path, versionedPluginScript("2"), 0o600))
	before := d.config()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	checked := make(chan struct{})
	request := &reloadRequestContext{Context: ctx, checked: sync.OnceFunc(func() { close(checked) })}
	result := make(chan error, 1)
	d.reloadMu.Lock()
	go func() { result <- d.ReloadPlugin(request, "ci") }()
	select {
	case <-checked:
	case <-time.After(5 * time.Second):
		d.reloadMu.Unlock()
		t.Fatal("reload did not start waiting")
	}
	cancel()
	d.reloadMu.Unlock()
	require.ErrorIs(t, <-result, context.Canceled)
	require.Same(t, before, d.config())
	require.Empty(t, events)

	// Disconnect after the reload starts. It still publishes the new plugin.
	active, cancelActive := context.WithCancel(t.Context())
	t.Cleanup(cancelActive)
	require.NoError(t, d.ReloadPlugin(active, "ci"))
	require.ErrorIs(t, active.Err(), context.Canceled)
	waitForPluginSummary(t, d, "2")
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type == "plugins_updated" {
				return
			}
		case <-deadline:
			t.Fatal("manual reload did not publish plugins_updated")
		}
	}
}

// Record that ReloadPlugin has checked the request before waiting for reloadMu.
type reloadRequestContext struct {
	context.Context
	checked func()
}

func (c *reloadRequestContext) Err() error {
	err := c.Context.Err()
	c.checked()
	return err
}

func TestPluginReloadWatchesLatestDraft(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{}))
	runDaemon(t, d)

	abandonedDir := mustEvalDir(t, t.TempDir())
	h.writeConfigAtomic(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {abandoned: {path: %q}}\n", filepath.Join(abandonedDir, "ci.lua"))}))
	require.Eventually(t, func() bool {
		statuses := d.plugins().List()
		return len(statuses) == 1 && statuses[0].Name == "abandoned" && statuses[0].State == "error"
	}, 5*time.Second, 10*time.Millisecond)

	path := filepath.Join(t.TempDir(), "publish.lua")
	require.NoError(t, os.WriteFile(path, []byte(`return require('kontora').plugin {name='example', version='1'}`), 0o600))
	h.writeConfigAtomic(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins: {active: {path: %q}}
notifications:
  channels:
    ci: {type: active/post}
`, path)}))
	require.Eventually(t, func() bool {
		return strings.Contains(h.logBuf.String(), "active/post")
	}, 5*time.Second, 10*time.Millisecond)
	require.Empty(t, d.plugins().List())
	d.reloadMu.Lock()
	watched := d.configWatch.watcher.Dirs()
	d.reloadMu.Unlock()
	require.NotContains(t, watched, abandonedDir)

	require.NoError(t, atomicWriteFile(path, []byte(`return require('kontora').plugin {
  name='example', version='1', channels={{type='post', deliver=function() end}},
}`), 0o600))
	require.Eventually(t, func() bool {
		statuses := d.plugins().List()
		return len(statuses) == 1 && statuses[0].Name == "active" && statuses[0].State == "loaded"
	}, 5*time.Second, 10*time.Millisecond)
}

func versionedPluginScript(version string) []byte {
	return fmt.Appendf(nil, `return require('kontora').plugin {name='example', version=%q,
  waits={{mode='build', default_poll='1m', min_poll='1s', ports={'pass'}, probe=function() return {summary=%q} end}},
}`, version, version)
}

func TestPluginReloadDetectsChangesDuringLoad(t *testing.T) {
	for _, scenario := range []string{"save", "retarget"} {
		t.Run(scenario, func(t *testing.T) {
			h := newReloadHarness(t)
			initialDir := t.TempDir()
			path := filepath.Join(initialDir, "ci.lua")
			require.NoError(t, os.WriteFile(path, versionedPluginScript("1"), 0o600))
			update := func() error { return atomicWriteFile(path, versionedPluginScript("2"), 0o600) }
			if scenario == "retarget" {
				link := filepath.Join(t.TempDir(), "link")
				replacementDir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(replacementDir, "ci.lua"), versionedPluginScript("2"), 0o600))
				require.NoError(t, os.Symlink(initialDir, link))
				require.NoError(t, os.Symlink(replacementDir, link+".new"))
				path = filepath.Join(link, "ci.lua")
				update = func() error { return os.Rename(link+".new", link) }
			}
			var edit sync.Once
			written := make(chan error, 1)
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{}), WithConfigOverride(func(cfg *config.Config) {
				if _, ok := cfg.Plugins["ci"]; ok {
					edit.Do(func() { written <- update() })
				}
			}))
			runDaemon(t, d)
			h.writeConfigAtomic(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {ci: {path: %q}}\n", path)}))
			select {
			case err := <-written:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("config did not reload")
			}
			waitForPluginSummary(t, d, "2")
		})
	}
}

func waitForPluginSummary(t *testing.T, d *Daemon, summary string) {
	t.Helper()
	require.Eventually(t, func() bool {
		result, err := d.plugins().Probe(t.Context(), pluginwire.ProbeInput{Mode: "ci/build"})
		return err == nil && result.Summary == summary
	}, 5*time.Second, 10*time.Millisecond)
}

func TestPluginReloadFollowsPathChanges(t *testing.T) {
	for _, scenario := range []string{"replaced parent", "retargeted directory link", "case-insensitive spelling", "lost watch"} {
		t.Run(scenario, func(t *testing.T) {
			h := newReloadHarness(t)
			root := t.TempDir()
			originalDir := filepath.Join(root, "original")
			require.NoError(t, os.Mkdir(originalDir, 0o700))
			original := filepath.Join(originalDir, "Probe.lua")
			require.NoError(t, os.WriteFile(original, versionedPluginScript("1"), 0o600))
			path := original
			switch scenario {
			case "retargeted directory link":
				link := filepath.Join(root, "link")
				require.NoError(t, os.Symlink(originalDir, link))
				path = filepath.Join(link, "Probe.lua")
			case "case-insensitive spelling":
				path = filepath.Join(originalDir, "probe.lua")
				if _, err := os.Stat(path); os.IsNotExist(err) {
					t.Skip("filesystem is case-sensitive")
				} else {
					require.NoError(t, err)
				}
			}
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {ci: {path: %q}}\n", path)}))
			runDaemon(t, d)
			require.Eventually(t, func() bool {
				return strings.Contains(h.logBuf.String(), "watching directories for config and plugin reloads")
			}, 5*time.Second, 10*time.Millisecond)

			target := original
			switch scenario {
			case "replaced parent":
				require.NoError(t, os.Rename(originalDir, filepath.Join(root, "moved")))
			case "retargeted directory link":
				newDir := filepath.Join(t.TempDir(), "missing", "new")
				link := filepath.Join(root, "link.new")
				require.NoError(t, os.Symlink(newDir, link))
				require.NoError(t, os.Rename(link, filepath.Dir(path)))
				target = filepath.Join(newDir, "Probe.lua")
			case "lost watch":
				dir := mustEvalDir(t, originalDir)
				d.reloadMu.Lock()
				err := d.configWatch.watcher.Remove(dir)
				d.reloadMu.Unlock()
				require.NoError(t, err)
			}
			if scenario == "replaced parent" || scenario == "retargeted directory link" {
				require.Eventually(t, func() bool {
					statuses := d.plugins().List()
					return len(statuses) == 1 && statuses[0].State == "error"
				}, 5*time.Second, 10*time.Millisecond)
				require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
			}
			for _, version := range []string{"2", "3"} {
				require.NoError(t, atomicWriteFile(target, versionedPluginScript(version), 0o600))
				waitForPluginSummary(t, d, version)
			}
		})
	}
}

func TestPluginRegistryDrainsDuringWorkerShutdown(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "ci.lua")
	require.NoError(t, os.WriteFile(path, versionedPluginScript("1"), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins: {ci: {path: %q}}\n", path)}))
	unblock := make(chan struct{})
	releaseWorker := sync.OnceFunc(func() { close(unblock) })
	d.background.Go(func() { <-unblock })
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		releaseWorker()
		require.NoError(t, <-errCh)
	})
	require.Eventually(t, func() bool {
		return strings.Contains(h.logBuf.String(), "daemon started")
	}, 5*time.Second, 10*time.Millisecond)
	r := d.plugins()
	require.Len(t, r.List(), 1)
	cancel()
	require.Eventually(t, func() bool { return len(r.List()) == 0 }, time.Second, 10*time.Millisecond)
}

type fakePluginRegistry struct {
	registry.Caller
	probe func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error)
}

func (f *fakePluginRegistry) Probe(ctx context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
	return f.probe(ctx, input)
}

func (f *fakePluginRegistry) List() []registry.Status {
	return []registry.Status{{Name: "fake", State: "loaded"}}
}

func TestDaemonUsesInjectedPluginRegistry(t *testing.T) {
	h := newHarness(t)
	fake := &fakePluginRegistry{}
	d := h.newDaemon(h.cfg, WithPluginRegistry(fake))
	stop := runDaemon(t, d)
	require.Same(t, fake, d.plugins())
	require.Equal(t, []registry.Status{{Name: "fake", State: "loaded"}}, d.plugins().List())
	stop()
}
