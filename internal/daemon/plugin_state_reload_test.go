package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Stop an actual legacy probe after its temporary file is ready to rename.
type pausedStateHost struct {
	*pluginHost
	ready, resume chan struct{}
}

func (h *pausedStateHost) InitializePluginState(ctx context.Context, version int, commit func() error) error {
	close(h.ready)
	select {
	case <-h.resume:
		return h.pluginHost.InitializePluginState(ctx, version, commit)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestPluginStateFirstWriteDuringReload(t *testing.T) {
	for _, tc := range []struct {
		name        string
		version     int
		reloadFirst bool
	}{
		{"legacy write first", 0, false},
		{"package write first", 1, false},
		{"reload first", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			dir := t.TempDir()
			stateDir := filepath.Join(dir, "ci")
			const script = `local k = require('kontora')
return k.plugin{name='ci', %s waits={{mode='save', default_poll='1m', ports={'pass'},
 probe=function() k.state.set('saved', true) return {summary='saved'} end}}}`
			write := func(version int) string {
				t.Helper()
				decl, entry := "", "path: probe.lua"
				if version > 0 {
					decl = fmt.Sprintf("api_version=2, state_version=%d, required_features={'state_store'}, permissions={'state.write'},", version)
					entry = "package: probe.lua, grants: [state.write]"
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "probe.lua"), fmt.Appendf(nil, script, decl), 0o600))
				return h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {%s}}\n", dir, entry)})
			}
			d := h.newDaemonWithConfig(t, write(tc.version))
			before := d.config()
			original := d.startupPlugins["ci"].Runtime
			stop, err := d.startPlugins(t.Context(), before, d.startupPlugins)
			require.NoError(t, err)
			d.startupPlugins = nil
			t.Cleanup(stop)
			identity := d.ListPlugins()[0].ActiveRuntime
			h.writeConfig(t, write(tc.version+1))
			probe := func() error {
				_, err := d.plugins().Probe(t.Context(), pluginwire.ProbeInput{Mode: "ci/save"})
				return err
			}
			if !tc.reloadFirst {
				// Overrides run after the candidate passes the load-time version check.
				d.configOverride = func(*config.Config) { require.NoError(t, probe()) }
				require.ErrorContains(t, d.reloadConfig(), fmt.Sprintf("stored state version %d", tc.version))
				require.Same(t, before, d.config())
				status := d.ListPlugins()[0]
				require.Equal(t, identity, status.ActiveRuntime)
				require.NotNil(t, status.ReloadError)
				require.Equal(t, "plugin", status.ReloadError.Scope)
				require.NoError(t, probe())
				require.NoError(t, lua.CheckStateVersion(t.Context(), stateDir, tc.version))
				return
			}

			host := &pausedStateHost{&pluginHost{d: d, name: "ci"}, make(chan struct{}), make(chan struct{})}
			original.SetHost(host)
			done := make(chan error, 1)
			go func() { done <- probe() }()
			select {
			case <-host.ready:
			case err := <-done:
				t.Fatalf("probe finished before publication: %v", err)
			}
			err = d.reloadConfig()
			close(host.resume)
			require.NoError(t, err)
			require.ErrorContains(t, <-done, "state version changed")
			require.NoFileExists(t, filepath.Join(stateDir, "state.json"))
			require.NoError(t, probe())
			info, err := lua.InspectState(t.Context(), stateDir)
			require.NoError(t, err)
			require.Equal(t, 1, info.Version)
		})
	}
}
