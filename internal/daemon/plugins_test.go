package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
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
	require.Equal(t, []string{"my-ci/build"}, d.ListPlugins()[0].WaitModes)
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
	require.Equal(t, "loaded", d.ListPlugins()[0].State)
	out, err = probe("other")
	require.NoError(t, err)
	require.Equal(t, "other-2", out.Summary)

	before := d.config()
	require.NoError(t, atomicWriteFile(path, bad, 0o600))
	require.Eventually(t, func() bool {
		statuses := r.List()
		return len(statuses) == 2 && statuses[0].State == "error" && strings.Contains(statuses[0].LastError, "my-ci.lua:12") &&
			statuses[1].State == "loaded"
	}, 5*time.Second, 10*time.Millisecond)
	require.Same(t, before, d.config())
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
