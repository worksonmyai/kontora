package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
)

func TestInspectWindowIdentityEmptyServer(t *testing.T) {
	skipIfNoTmux(t)
	dir, err := os.MkdirTemp("/tmp", "kt")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "tmux.sock")
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", socket, "-N", "kill-server").Run() })
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "tmux", append([]string{"-S", socket, "-f", "/dev/null"}, args...)...).CombinedOutput()
		require.NoError(t, err, "%s", out)
		return out
	}
	out := run("new-session", "-d", "-s", "only-session", "-P", "-F", identityFormat, "--", "sleep", "60")
	id, err := parseWindowIdentity(string(out))
	require.NoError(t, err)
	run("set-option", "-s", "exit-empty", "off")
	run("kill-session", "-t", "=only-session")

	for range 20 {
		present, err := InspectWindowIdentity(id)
		require.NoError(t, err)
		require.False(t, present)
	}
	require.NoError(t, KillWindowIdentity(id))
	require.NoError(t, (identityTmux{id: id}).WaitWindowExit(t.Context(), time.Second))

	id.ServerStartedAt++
	present, err := InspectWindowIdentity(id)
	require.ErrorIs(t, err, process.ErrTerminationUncertain)
	require.False(t, present)
}
