package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestReloadPluginWebViews(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "review.lua")
	writeDeclaration := func(declaration string) {
		t.Helper()
		source := `return require('kontora').plugin {name='script-name'` + declaration + `}`
		require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	}
	writeDeclaration("")
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {configured: {path: review.lua}}\n", dir)}))
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	reload := func() error { return d.ReloadPlugin(t.Context(), "configured") }
	appliedViews := func() []config.PluginWebViewInfo { return d.GetConfig().WebViews }
	empty := []config.PluginWebViewInfo{}
	require.Equal(t, empty, appliedViews())

	const review = `{id='review', kind='human_review_queue', label='Review outcomes'}`
	writeDeclaration(`, web_views={` + review + `}`)
	require.Equal(t, empty, appliedViews())
	require.NoError(t, reload())
	want := []config.PluginWebViewInfo{{Plugin: "configured", ID: "review", Kind: "human_review_queue", Label: "Review outcomes"}}
	require.Equal(t, want, appliedViews())
	payload, err := json.Marshal(d.GetConfig())
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &fields))
	require.JSONEq(t, `[{"plugin":"configured","id":"review","kind":"human_review_queue","label":"Review outcomes"}]`, string(fields["web_views"]))

	for _, tc := range []struct{ name, declaration, wantError string }{
		{"unknown kind", `{{id='review', kind='custom', label='Review'}}`, `unknown kind "custom"`},
		{"duplicate ID", `{` + review + `, ` + review + `}`, `duplicate id "review"`},
		{"function label", `{{id='review', kind='human_review_queue', label=function() return 'Review' end}}`, "label must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeDeclaration(`, web_views=` + tc.declaration)
			require.ErrorContains(t, reload(), tc.wantError)
			require.Equal(t, want, appliedViews())
		})
	}

	writeDeclaration(`, web_views={{id='review', kind='human_review_queue', label='Review results'}}`)
	require.NoError(t, reload())
	want[0].Label = "Review results"
	require.Equal(t, want, appliedViews())

	writeDeclaration("")
	require.NoError(t, reload())
	require.Equal(t, empty, appliedViews())
}
