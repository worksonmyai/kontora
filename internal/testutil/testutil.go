package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// InitRepo creates a temporary git repository with an initial empty commit.
func InitRepo(t *testing.T) string {
	return InitRepoWithBranch(t, "main")
}

// InitRepoWithBranch creates a temporary git repository on the given branch.
func InitRepoWithBranch(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	runGit("init", "-b", branch)

	cfg, err := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = cfg.WriteString("\n[user]\n\tname = Test\n\temail = test@test.com\n[commit]\n\tgpgsign = false\n")
	closeErr := cfg.Close()
	require.NoError(t, err)
	require.NoError(t, closeErr)

	runGit("commit", "--allow-empty", "-m", "init")
	return dir
}
