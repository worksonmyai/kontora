package catalog

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestActionCatalog(t *testing.T) {
	resolve := Resolver(t.Context(), func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) {
		d := pluginwire.Descriptor{Name: "script-name"}
		if name != "empty" {
			d.Actions = []pluginwire.ActionDescriptor{
				{Name: "report", Ports: []string{"done", "skip"}, Fields: []pluginwire.Field{
					{Name: "label", Type: "string", Required: true, Sensitive: true, Enum: []string{"a", "b"}},
				}},
				{Name: "archive", Ports: []string{"done"}},
			}
		}
		return d, nil
	})
	catalog, err := resolve(&config.Config{Plugins: map[string]config.Plugin{"z-ci": {}, "a-ci": {}, "empty": {}}})
	require.NoError(t, err)
	mode, err := catalog.ActionMode("a-ci/report")
	require.NoError(t, err)
	require.Equal(t, &config.PluginActionMode{
		Fields: []config.PluginField{{Name: "label", Type: "string", Required: true, Sensitive: true, Enum: []string{"a", "b"}}},
		Ports:  []string{"done", "skip"},
	}, mode)
	available := catalog.ActionModes()
	var names []string
	for _, action := range available {
		names = append(names, action.Mode)
	}
	require.Equal(t, []string{"a-ci/archive", "a-ci/report", "z-ci/archive", "z-ci/report"}, names)
	require.Equal(t, config.PluginActionModeInfo{Mode: "a-ci/report", Plugin: "a-ci", Fields: mode.Fields, Ports: mode.Ports}, available[1])
	for _, tc := range []struct{ name, want string }{
		{"script-name/report", `plugin "script-name" is not configured`},
		{"empty/report", `plugin "empty" declares none`},
		{"a-ci/unknown", `unknown action mode "a-ci/unknown" (available: a-ci/archive, a-ci/report)`},
	} {
		_, err := catalog.ActionMode(tc.name)
		require.ErrorContains(t, err, tc.want)
	}
}

func TestWebViewCatalogRejectsInvalidDescriptors(t *testing.T) {
	const kind = pluginwire.WebViewKindHumanReviewQueue
	view := pluginwire.WebViewDescriptor{ID: "review", Kind: kind, Label: "Review"}
	for _, tc := range []struct {
		name  string
		views []pluginwire.WebViewDescriptor
		want  string
	}{
		{"invalid slug", []pluginwire.WebViewDescriptor{{ID: "Bad--id", Kind: kind, Label: "Review"}}, "must be a lowercase slug"},
		{"duplicate ID", []pluginwire.WebViewDescriptor{view, view}, `duplicate id "review"`},
		{"unknown kind", []pluginwire.WebViewDescriptor{{ID: "review", Kind: "custom", Label: "Review"}}, `unknown kind "custom"`},
		{"format character", []pluginwire.WebViewDescriptor{{ID: "review", Kind: kind, Label: "Review\u202e outcomes"}}, "plain text"},
		{"line separator", []pluginwire.WebViewDescriptor{{ID: "review", Kind: kind, Label: "Review\u2028outcomes"}}, "plain text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolve := Resolver(t.Context(), func(context.Context, string, string) (pluginwire.Descriptor, error) {
				return pluginwire.Descriptor{Name: "script-name", WebViews: tc.views}, nil
			})
			catalog, err := resolve(&config.Config{Plugins: map[string]config.Plugin{"configured": {}}})
			require.Nil(t, catalog)
			require.ErrorContains(t, err, tc.want)
			var failure *ScriptError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "configured", failure.Name)
		})
	}
}

func TestDiscoverPackageSources(t *testing.T) {
	cfg := &config.Config{PluginsDir: "/plugins", Plugins: map[string]config.Plugin{
		"absolute":  {Package: "/opt/checks.lua"},
		"bundled":   {},
		"dev":       {Package: "local/dev"},
		"installed": {Package: "packages/digest"},
		"legacy":    {Path: "chat.lua"},
	}}
	scripts, err := DiscoverScripts(cfg)
	require.NoError(t, err)
	require.Equal(t, []string{"/opt/checks.lua", "/plugins/local/dev", "/plugins/packages/digest", "/plugins/chat.lua"}, scripts.DiskPaths())
	for _, plugin := range []config.Plugin{
		{Path: "ci.lua", Package: "ci"},
		{Package: "ci", Grants: []string{"unknown"}},
		{Grants: []string{"tickets.write"}},
	} {
		cfg.Plugins["invalid"] = plugin
		partial, err := DiscoverScripts(cfg)
		var failure *config.PluginCandidateError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, "invalid", failure.Name)
		require.Equal(t, scripts.DiskPaths(), partial.DiskPaths())
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name, dir, path, wantPath, wantErr string
		fail, noHome                       bool
	}{
		{name: "bundled"},
		{name: "relative", dir: "/p", path: "my-ci.lua", wantPath: "/p/my-ci.lua"},
		{name: "absolute", dir: "/p", path: "/scripts/test.lua", wantPath: "/scripts/test.lua"},
		{name: "tilde", path: "~/test.lua", wantPath: config.ExpandTilde("~/test.lua")},
		{name: "default directory", path: "test.lua", wantPath: config.ExpandTilde("~/.kontora/plugins/test.lua")},
		{name: "symlink and parent traversal", dir: "/p", path: "link/../test.lua", wantPath: "/p/link/../test.lua"},
		{name: "relative directory", dir: "plugins", path: "test.lua", wantErr: "plugins_dir must be absolute"},
		{name: "tilde script without HOME", dir: "/p", path: "~/test.lua", noHome: true, wantErr: "cannot expand ~/ in path: home directory is not set"},
		{name: "default directory without HOME", path: "test.lua", noHome: true, wantErr: "cannot expand ~/ in plugins_dir: home directory is not set"},
		{name: "describe error", dir: "/p", path: "test.lua", wantPath: "/p/test.lua", fail: true, wantErr: `plugin "my-ci" (/p/test.lua): script failed`},
		{name: "bundled error", fail: true, wantErr: `plugin "my-ci" (bundled): script failed`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noHome {
				t.Setenv("HOME", "")
			}
			called := false
			resolve := Resolver(t.Context(), func(ctx context.Context, name, path string) (pluginwire.Descriptor, error) {
				called = true
				require.Equal(t, t.Context(), ctx)
				require.Equal(t, "my-ci", name)
				require.Equal(t, tc.wantPath, path)
				if tc.fail {
					return pluginwire.Descriptor{}, errors.New("script failed")
				}
				return pluginwire.Descriptor{
					Name: "descriptor-name",
					ChannelTypes: []pluginwire.ChannelTypeDescriptor{{Type: "message", Fields: []pluginwire.Field{
						{Name: "token", Type: "string", Sensitive: true},
					}}},
				}, nil
			})
			catalog, err := resolve(&config.Config{PluginsDir: tc.dir, Plugins: map[string]config.Plugin{"my-ci": {Path: tc.path}}})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Equal(t, tc.fail, called)
				return
			}
			require.NoError(t, err)
			require.True(t, called)
			channel, err := catalog.ChannelType("my-ci/message")
			require.NoError(t, err)
			require.True(t, channel.Fields[0].Sensitive)
			_, err = catalog.ChannelType("my-ci/thread")
			require.ErrorContains(t, err, `unknown channel type "my-ci/thread" (available: my-ci/message)`)
		})
	}
}
