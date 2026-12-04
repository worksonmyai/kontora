package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDoctorPluginCallbackRequiresOptIn(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, ".kontora")
	require.NoError(t, os.Mkdir(configDir, 0o700))
	cfgPath := filepath.Join(configDir, "config.yaml")
	cfg := fmt.Sprintf(`agents: {claude: {binary: 'true'}}
web: {enabled: false}
plugins_dir: %q
plugins: {ci: {path: ci.lua}}
`, configDir)
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))
	const marker = "DOCTOR_CALLBACK_RAN"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "ci.lua"), []byte(`return require('kontora').plugin {
  name='ci', version='1',
  doctor=function() return {{level='fail', name='Health', detail='`+marker+`'}} end,
}`), 0o600))

	for _, tc := range []struct {
		name string
		args []string
		run  bool
	}{
		{"implicitly discovered config", nil, false},
		{"explicit config", []string{"--config", cfgPath}, false},
		{"explicit false", []string{"--run-plugin-doctor=false"}, false},
		{"opt-in with implicit config", []string{"--run-plugin-doctor"}, true},
		{"opt-in with explicit config", []string{"--config", cfgPath, "--run-plugin-doctor"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLIInDir(t, dir, nil, nil, append([]string{"doctor"}, tc.args...)...)
			require.Regexp(t, `✓ Plugin "ci" descriptor\s+valid`, out)
			if tc.run {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, out)
				require.Equal(t, 1, exit.ExitCode(), out)
				require.Contains(t, out, marker)
			} else {
				require.NoError(t, err, out)
				require.Contains(t, out, "skipped (use --run-plugin-doctor")
				require.NotContains(t, out, marker)
			}
		})
	}
}
