package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginDevCommand(t *testing.T) {
	source := filepath.Join(t.TempDir(), "plugin.lua")
	require.NoError(t, os.WriteFile(source, []byte("invalid"), 0o600))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "plugin dev DIR"},
		{[]string{source}, "requires a package directory"},
		{[]string{source, source}, "unexpected argument"},
		{[]string{"--config", source}, "flag provided but not defined"},
		{[]string{"--listen", "0.0.0.0:0", source}, "flag provided but not defined"},
	} {
		out, err := runCLI(t, nil, append([]string{"plugin", "dev"}, tc.args...)...)
		require.Error(t, err, out)
		require.Contains(t, out, tc.want)
	}
}
