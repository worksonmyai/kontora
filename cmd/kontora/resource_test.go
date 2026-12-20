package main

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResourceCommand(t *testing.T) {
	home := t.TempDir()
	env := []string{"HOME=" + home}
	dir := filepath.Join(home, ".kontora", "resources", "ios-simulator")
	lock, err := acquireResource(dir, 1, 0)
	require.NoError(t, err)
	require.NotNil(t, lock)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"busy", []string{"--timeout", "0", "ios-simulator", "--", "/bin/echo", "ran"}, 75},
		{"second slot", []string{"--slots", "2", "ios-simulator", "--", "/bin/sh", "-c", "exit 23"}, 23},
		{"invalid name", []string{"../outside", "--", "/bin/echo", "ran"}, 2},
		{"no slots", []string{"--slots", "0", "another", "--", "/bin/echo", "ran"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLIInDir(t, t.TempDir(), env, nil, append([]string{"resource"}, tc.args...)...)
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, out)
			require.Equal(t, tc.code, exit.ExitCode(), out)
			require.NotContains(t, out, "ran\n")
		})
	}
	require.NoError(t, lock.Close())
	// The second CLI process must see the first process's lock after exec.
	args := []string{"resource", "--timeout", "0", "ios-simulator", "--"}
	both := append(append([]string{}, args...), buildKontora(t))
	both = append(both, args...)
	out, err := runCLIInDir(t, home, env, nil, append(both, "/bin/echo", "ran")...)
	require.Error(t, err)
	require.Contains(t, out, "no slot available")
	out, err = runCLIInDir(t, home, env, nil, append(args, "/bin/echo", "a b", "--flag")...)
	require.NoError(t, err, out)
	require.Equal(t, "a b --flag\n", out)
}
