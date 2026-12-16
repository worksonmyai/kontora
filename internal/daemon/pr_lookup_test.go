package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

const (
	prTestSHA  = "0123456789abcdef0123456789abcdef01234567"
	prTestSHA2 = "abcdef0123456789abcdef0123456789abcdef01"
	prTestURL  = "https://github.com/example/repo/pull/42"
)

func stubPRLookupGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	capture := filepath.Join(dir, "argv")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(`#!/bin/sh
printf '%s\n' "$@" > "$KONTORA_TEST_PR_ARGV"
printf '%s\n' "$*" >> "$KONTORA_TEST_PR_ARGV.calls"
if [ "$GH_PROMPT_DISABLED" != 1 ]; then
  exit 1
fi
if [ "$KONTORA_TEST_PR_WAIT" = 1 ]; then
  exec /bin/sleep 5
fi
if [ -n "$KONTORA_TEST_PR_PROCEED" ]; then
  while [ ! -f "$KONTORA_TEST_PR_PROCEED" ]; do /bin/sleep 0.02; done
fi
if [ -n "$KONTORA_TEST_PR_ERROR" ]; then
  printf '%s\n' "$KONTORA_TEST_PR_ERROR" >&2
  exit 1
fi
printf '%s\n' "$KONTORA_TEST_PR_RESPONSE"
`), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KONTORA_TEST_PR_ARGV", capture)
	t.Setenv("KONTORA_TEST_PR_WAIT", "")
	t.Setenv("KONTORA_TEST_PR_PROCEED", "")
	t.Setenv("KONTORA_TEST_PR_ERROR", "")
	return capture
}

func setPRLookupReply(t *testing.T, number int, state, headRepo, headRef, baseRef, sha, title string, merged bool) {
	t.Helper()
	setPRLookupRepoReply(t, number, state, headRepo, "Example/Repo", headRef, baseRef, sha, title, merged)
}

func setPRLookupRepoReply(t *testing.T, number int, state, headRepo, baseRepo, headRef, baseRef, sha, title string, merged bool) {
	t.Helper()
	response, err := json.Marshal(map[string]any{
		"number": number, "state": state, "merged": merged, "title": title,
		"head": map[string]any{"ref": headRef, "sha": sha, "repo": map[string]string{"full_name": headRepo}},
		"base": map[string]any{"ref": baseRef, "repo": map[string]string{"full_name": baseRepo}},
	})
	require.NoError(t, err)
	t.Setenv("KONTORA_TEST_PR_RESPONSE", string(response))
}

func TestPRLookupCanonicalizesAndUsesConfiguredRepo(t *testing.T) {
	capture := stubPRLookupGH(t)
	cfg := &config.Config{Projects: map[string]config.Project{"local": {GitHubRepo: "Example/Repo", Path: "~/known/repo"}}}
	setPRLookupReply(t, 42, "open", "Example/Repo", "feature/trace", "main", strings.ToUpper(prTestSHA), "Author title", false)
	result := lookupPullRequest(t.Context(), cfg, " http://WWW.GitHub.com/Example/Repo/pull/0042/files?path=/fake#diff ")
	require.Equal(t, "found", result.Status, result.Error)
	require.Equal(t, prTestURL, result.PR.URL)
	require.Equal(t, "example/repo", result.PR.Repo)
	require.Equal(t, 42, result.PR.Number)
	require.Equal(t, "Author title", result.PR.Title)
	require.Equal(t, "feature/trace", result.PR.Head)
	require.Equal(t, "main", result.PR.Base)
	require.Equal(t, prTestSHA, result.PR.SHA)
	require.Equal(t, "open", result.PR.State)
	require.Equal(t, "~/known/repo", result.PR.Path)
	require.Equal(t, "local", result.PR.Project)
	args, err := os.ReadFile(capture)
	require.NoError(t, err)
	require.Equal(t, "api\n--hostname\ngithub.com\n--method\nGET\nrepos/example/repo/pulls/42\n", string(args))
}

func TestPRLookupRejectsOtherURLsAndUnconfiguredReposWithoutGH(t *testing.T) {
	capture := stubPRLookupGH(t)
	cfg := &config.Config{Projects: map[string]config.Project{"example/repo": {Path: "~/known/repo"}}}
	for _, raw := range []string{
		"", "example/repo#42", "github.com.example.com/example/repo/pull/42", "github.com:443/example/repo/pull/42",
		"https://name@github.com/example/repo/pull/42", "https://github.com@example.com/example/repo/pull/42",
		"https://github.com/ex%61mple/repo/pull/42", "https://github.com/example/repo%2Fother/pull/42",
		"https://github.com/example/../pull/42", "https://github.com/example/repo/pull/42%2Ffiles",
		"https://github.com/example/repo/pull/42bad", "https://github.com/example/repo/pull/-1",
		"https://github.com/example/repo/pull/0", "https://github.com/example/repo/pull/999999999999999999999999999",
		"ssh://github.com/example/repo/pull/42", "https://github.com/example/repo/issue/42", "github.com/example/repo/pull/42/foo\\bar",
	} {
		t.Run(raw, func(t *testing.T) {
			result := lookupPullRequest(t.Context(), cfg, raw)
			require.Equal(t, "invalid", result.Status)
			require.NotEmpty(t, result.Error)
			require.Nil(t, result.PR)
		})
	}
	result := lookupPullRequest(t.Context(), cfg, "github.com/elsewhere/repo/pull/42")
	require.Equal(t, "unconfigured", result.Status)
	_, err := os.Stat(capture)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPRLookupClassifiesGitHubStatesAndSanitizesFailures(t *testing.T) {
	stubPRLookupGH(t)
	cfg := &config.Config{Projects: map[string]config.Project{"EXAMPLE/Repo": {Path: "~/repo"}}}
	for _, tc := range []struct {
		state, want, headRepo, headRef, sha, stderr string
		merged                                      bool
	}{
		{state: "open", headRepo: "example/repo", headRef: "feature/trace", sha: prTestSHA, want: "found"},
		{state: "closed", merged: true, want: "merged"},
		{state: "closed", want: "closed"},
		{state: "open", headRepo: "outside/repo", headRef: "patch-1", sha: prTestSHA, want: "fork"},
		{state: "open", headRepo: "example/repo", headRef: "-flag", sha: prTestSHA, want: "network"},
		{state: "open", headRepo: "example/repo", headRef: "feature..trace", sha: prTestSHA, want: "network"},
		{state: "open", headRepo: "example/repo", headRef: "refs/heads/another", sha: prTestSHA, want: "network"},
		{state: "open", headRepo: "example/repo", headRef: "MAIN", sha: prTestSHA, want: "network"},
		{state: "open", headRepo: "example/repo", headRef: "feature/trace", sha: "0123456", want: "network"},
		{stderr: "gh: Not Found (HTTP 404)", want: "notfound"},
		{stderr: "gh: Bad credentials (HTTP 401)", want: "auth"},
		{stderr: "To get started with GitHub CLI, please run: gh auth login", want: "auth"},
		{stderr: "gh: network failure", want: "network"},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", tc.want, tc.headRef, tc.stderr), func(t *testing.T) {
			setPRLookupReply(t, 42, tc.state, tc.headRepo, tc.headRef, "main", tc.sha, "PR title", tc.merged)
			if tc.stderr != "" {
				t.Setenv("KONTORA_TEST_PR_ERROR", tc.stderr+"\nprivate-token-xyz")
			}
			result := lookupPullRequest(t.Context(), cfg, prTestURL)
			require.Equal(t, tc.want, result.Status, result.Error)
			require.NotContains(t, result.Error, "private-token-xyz")
			if tc.want == "fork" {
				require.Equal(t, "outside/repo", result.PR.Fork)
			}
		})
	}

	t.Setenv("KONTORA_TEST_PR_WAIT", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	result := lookupPullRequest(ctx, cfg, prTestURL)
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, "network", result.Status)
}
