package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
)

const (
	commit   = "0123456789abcdef0123456789abcdef01234567"
	checkURL = "https://github.com/owner/repo/actions/runs/123/job/456"
)

func TestBundledDescriptor(t *testing.T) {
	require.Contains(t, bundled.Names(), "github")
	stateDir := t.TempDir()
	disk, err := configload.LoadScript(t.Context(), "github", "plugin.lua", stateDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, disk.Runtime.Close(context.Background())) })
	embedded, err := configload.LoadScript(t.Context(), "github", "", stateDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, embedded.Runtime.Close(context.Background())) })

	assert.Equal(t, disk.Descriptor, embedded.Descriptor)
	require.Len(t, embedded.Descriptor.WaitModes, 1)
	wait := embedded.Descriptor.WaitModes[0]
	assert.Equal(t, "checks", wait.Mode)
	assert.Equal(t, []string{"pass", "fail"}, wait.Ports)
	assert.Equal(t, []string{"worktree", "commit"}, wait.Needs)
	assert.Equal(t, "2m", wait.DefaultPoll)
	assert.Equal(t, "30s", wait.MinPoll)
}

func TestProbe(t *testing.T) {
	passed := `{"name":"test","status":"completed","conclusion":"success"}`
	lint := fmt.Sprintf(`{"name":"lint","status":"completed","conclusion":"failure","details_url":%q}`, checkURL)
	actions := strings.TrimSuffix(lint, "}") + `,"app":"github-actions","job":"456"}`
	otherFailure := `{"context":"integration","state":"error","target_url":"https://ci.example/integration"}`
	progress := `{"name":"build","status":"in_progress","conclusion":null}`
	notFound := ghResponse{stderr: "gh: Not Found (HTTP 404)", code: 1}
	unknownSHA := ghResponse{stderr: "gh: No commit found for SHA: " + commit + " (HTTP 422)", code: 1}
	denied := ghResponse{stderr: "gh: Resource protected by organization SAML enforcement. (HTTP 403)", code: 1}
	logCommand := ghArgs("run", "view", "--repo", "github.com/owner/repo", "--job", "456", "--log-failed")
	const failureListLimit = "... 2 more failed checks omitted"
	longURL := "https://ci.example/" + strings.Repeat("a", 8000)
	for _, tc := range []struct {
		name                   string
		runs, statuses         []string
		settings               string
		extra                  map[string]ghResponse
		port, summary, wantErr string
		output, absent         []string
		permanent              bool
	}{
		{name: "checks running", runs: append(slices.Repeat([]string{passed}, 11), progress, progress, progress), summary: "3 of 14 checks running"},
		{name: "queued check and pending status take precedence over failure", runs: []string{lint, `{"name":"queued","status":"queued"}`}, statuses: []string{`{"context":"external","state":"pending"}`}, summary: "2 of 3 checks running"},
		{name: "one failure", runs: []string{lint, passed}, port: "fail", summary: "1 of 2 checks failed", output: []string{"lint", checkURL}},
		{name: "all checks ignored", runs: []string{`{"name":"codecov","status":"completed","conclusion":"failure"}`}, settings: `,"ignore":["codecov"],"no_checks":"fail"`, port: "pass", summary: "No failures among non-ignored checks"},
		{name: "neutral and skipped pass", runs: []string{passed, `{"name":"optional","status":"completed","conclusion":"neutral"}`, `{"name":"docs","status":"completed","conclusion":"skipped"}`}, port: "pass"},
		{name: "other failed conclusions", runs: []string{`{"name":"cancelled job","status":"completed","conclusion":"cancelled"}`, `{"name":"slow job","status":"completed","conclusion":"timed_out","html_url":"https://ci.example/slow"}`, `{"name":"manual job","status":"completed","conclusion":"action_required"}`}, port: "fail", output: []string{"cancelled job", "slow job", "https://ci.example/slow", "manual job"}},
		{name: "default no checks", summary: "No checks for " + commit},
		{name: "no checks pass", settings: `,"no_checks":"pass"`, port: "pass"},
		{name: "no checks fail", settings: `,"no_checks":"fail"`, port: "fail"},
		{name: "unknown commit", extra: map[string]ghResponse{
			checkPage(1): notFound, apiArgs("", "--silent"): {}, apiArgs("/commits/"+commit, "--silent"): notFound,
		}, summary: "No checks for " + commit},
		{name: "unknown SHA response on check runs", extra: map[string]ghResponse{
			checkPage(1): unknownSHA,
		}, settings: `,"no_checks":"pass"`, port: "pass", summary: "No checks for " + commit},
		{name: "unknown SHA response on commit lookup", extra: map[string]ghResponse{
			statusPage(1): notFound, apiArgs("", "--silent"): {}, apiArgs("/commits/"+commit, "--silent"): unknownSHA,
		}, settings: `,"no_checks":"fail"`, port: "fail", summary: "No checks for " + commit},
		{name: "other validation errors are temporary", extra: map[string]ghResponse{
			checkPage(1): {stderr: "gh: Validation Failed (HTTP 422)", code: 1},
		}, wantErr: "Validation Failed"},
		{name: "unknown repository", extra: map[string]ghResponse{
			statusPage(1): notFound, apiArgs("", "--silent"): notFound,
		}, wantErr: "gh api repository owner/repo exited with code 1: gh: Not Found (HTTP 404)", permanent: true},
		{name: "endpoint 404 for a known commit", extra: map[string]ghResponse{
			checkPage(1): notFound, apiArgs("", "--silent"): {}, apiArgs("/commits/"+commit, "--silent"): {},
		}, wantErr: "gh api check-runs exited with code 1"},
		{name: "repository access denied", extra: map[string]ghResponse{
			checkPage(1): denied, apiArgs("", "--silent"): denied,
		}, wantErr: "gh api repository owner/repo exited with code 1: gh: Resource protected by organization SAML enforcement.", permanent: true},
		{name: "only check endpoint access denied", extra: map[string]ghResponse{
			checkPage(1): denied, apiArgs("", "--silent"): {},
		}, wantErr: "gh api check-runs exited with code 1: gh: Resource protected by organization SAML enforcement."},
		{name: "repository visibility lookup rate limited", extra: map[string]ghResponse{
			checkPage(1): notFound, apiArgs("", "--silent"): {stderr: "gh: You have exceeded a secondary rate limit. (HTTP 403)", code: 1},
		}, wantErr: "secondary rate limit"},
		{name: "rate limited", extra: map[string]ghResponse{
			checkPage(1): {stderr: "gh: API rate limit exceeded (HTTP 403)", code: 1},
		}, wantErr: "API rate limit exceeded"},
		{name: "check run on next page", runs: slices.Repeat([]string{passed}, 100), extra: map[string]ghResponse{
			checkPage(2): {stdout: page(lint)},
		}, port: "fail", summary: "1 of 101 checks failed", output: []string{"lint"}},
		{name: "latest status supersedes previous report across pages", statuses: slices.Repeat([]string{`{"context":"integration","state":"success"}`}, 100), extra: map[string]ghResponse{
			statusPage(2): {stdout: page(otherFailure, `{"context":"deploy","state":"pending"}`)},
		}, summary: "1 of 2 checks running"},
		{name: "failed commit status", statuses: []string{otherFailure}, port: "fail", output: []string{"integration", "https://ci.example/integration"}},
		{name: "failed job logs keep their tail and other checks", runs: []string{actions}, statuses: []string{otherFailure}, extra: map[string]ghResponse{
			logCommand: {stdout: "LOG START\n" + strings.Repeat("€", 7000) + "\nLOG END"},
		}, port: "fail", output: []string{"lint", checkURL, "integration", "Failed steps: lint", "LOG END"}, absent: []string{"LOG START"}},
		{name: "failed log request keeps fail port", runs: []string{actions}, extra: map[string]ghResponse{
			logCommand: {stderr: "could not read job logs", code: 1},
		}, port: "fail", output: []string{"lint", checkURL, "GitHub Actions logs unavailable"}},
		{name: "job logs larger than host capture", runs: []string{actions}, extra: map[string]ghResponse{
			logCommand: {stdout: strings.Repeat("€", 350000) + "\nLOG END"},
		}, port: "fail", output: []string{"lint", checkURL, "LOG END"}},
		{name: "log tail can contain invalid UTF-8", runs: []string{actions}, extra: map[string]ghResponse{
			logCommand: {stdout: "\xff\nLOG END"},
		}, port: "fail", output: []string{"lint", checkURL, "LOG END"}},
		{name: "omits whole entries when failure list is full", runs: []string{
			fmt.Sprintf(`{"name":"first check","status":"completed","conclusion":"failure","details_url":%q}`, longURL+"/first"),
			fmt.Sprintf(`{"name":"second check","status":"completed","conclusion":"failure","details_url":%q}`, longURL+"/second"),
			fmt.Sprintf(`{"name":"third check","status":"completed","conclusion":"failure","details_url":%q}`, longURL+"/third"),
			fmt.Sprintf(`{"name":"fourth check","status":"completed","conclusion":"failure","details_url":%q}`, longURL+"/fourth"),
		}, port: "fail", output: []string{longURL + "/first", longURL + "/second", failureListLimit}, absent: []string{"third check", "fourth check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string]ghResponse{
				checkPage(1):  {stdout: page(tc.runs...)},
				statusPage(1): {stdout: page(tc.statuses...)},
			}
			maps.Copy(responses, tc.extra)
			bin, _ := fakeGH(t, responses)
			p := loadGitHub(t, bin, t.TempDir())
			got, err := p.Probe(t.Context(), lua.ProbeInput{
				Mode: "github/checks", Commit: commit, Worktree: t.TempDir(),
				Settings: json.RawMessage(`{"repo":"github.com/owner/repo"` + tc.settings + `}`),
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var callErr *lua.CallError
				require.ErrorAs(t, err, &callErr)
				assert.Equal(t, tc.permanent, callErr.Permanent)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.port, got.Port)
			if tc.summary != "" {
				assert.Equal(t, tc.summary, got.Summary)
			}
			for _, text := range tc.output {
				assert.Contains(t, got.Output, text)
			}
			for _, text := range tc.absent {
				assert.NotContains(t, got.Output, text)
			}
			assert.LessOrEqual(t, len(got.Summary)+1+len(got.Output), 16*1024)
			assert.True(t, utf8.ValidString(got.Output))
		})
	}
}

func TestRepositoryDiscoveryCache(t *testing.T) {
	view := ghArgs("repo", "view", "--json", "nameWithOwner,url")
	resultFile := filepath.Join(t.TempDir(), "repo.json")
	setRemote := func(repo, host string) {
		t.Helper()
		data := fmt.Sprintf(`{"nameWithOwner":%q,"url":%q}`, repo, "https://"+host+"/"+repo)
		require.NoError(t, os.WriteFile(resultFile, []byte(data), 0o600))
	}
	setRemote("owner/repo", "github.com")
	otherRuns := onRepository(checkPage(1), "git.example", "owner/other")
	bin, log := fakeGH(t, map[string]ghResponse{
		view:          {stdoutFile: resultFile},
		checkPage(1):  {stdout: `[{"name":"old","status":"completed","conclusion":"success"}]`},
		statusPage(1): {stdout: "[]"},
		otherRuns:     {stdout: `[{"name":"new","status":"completed","conclusion":"failure"}]`},
		onRepository(statusPage(1), "git.example", "owner/other"): {stdout: "[]"},
	})
	stateDir := t.TempDir()
	p := loadGitHub(t, bin, stateDir)
	input := lua.ProbeInput{Mode: "github/checks", Commit: commit, Worktree: t.TempDir(), WaitID: "first"}
	got, err := p.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, "pass", got.Port)
	require.NoError(t, p.Close(t.Context()))

	setRemote("owner/other", "git.example")
	p = loadGitHub(t, bin, stateDir)
	got, err = p.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, "pass", got.Port, "the same wait keeps its selected repository across reloads")
	input.WaitID = "second"
	got, err = p.Probe(t.Context(), input)
	require.NoError(t, err)
	require.Equal(t, "fail", got.Port, "a new wait resolves the current repository in the reused worktree")
	assert.Contains(t, got.Output, "new")

	calls, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(calls), view+"\n"))
	assert.Equal(t, 2, strings.Count(string(calls), checkPage(1)+"\n"))
	assert.Equal(t, 1, strings.Count(string(calls), otherRuns+"\n"))
}

func TestRepositorySelection(t *testing.T) {
	discovered := ghResponse{stdout: `{"nameWithOwner":"owner/repo","url":"https://git.example/owner/repo"}`}
	for _, tc := range []struct {
		name, repo, envHost, wantHost, wantErr string
		view                                   ghResponse
	}{
		{name: "explicit host takes precedence", repo: "github.com/owner/repo", envHost: "git.example", wantHost: "github.com"},
		{name: "GH_HOST for a bare repo", repo: "owner/repo", envHost: "git.example", wantHost: "git.example"},
		{name: "gh default enterprise host for a bare repo", repo: "owner/repo", view: discovered, wantHost: "git.example"},
		{name: "invalid repo setting", repo: "bad/owner/repo/trailing", wantErr: "Invalid with.repo; expected [HOST/]OWNER/REPO."},
		{name: "invalid GH_HOST", repo: "owner/repo", envHost: "https://git.example", wantErr: "Invalid GH_HOST; expected a GitHub hostname."},
		{name: "unsupported discovered repo", view: ghResponse{stdout: `{"nameWithOwner":"owner/repo","url":"file:///owner/repo"}`}, wantErr: "gh repo view returned an unsupported repository name or URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GH_HOST", tc.envHost)
			responses := map[string]ghResponse{}
			if tc.wantHost != "" {
				responses[onRepository(checkPage(1), tc.wantHost, "owner/repo")] = ghResponse{stdout: "[]"}
				responses[onRepository(statusPage(1), tc.wantHost, "owner/repo")] = ghResponse{stdout: "[]"}
			}
			if tc.view.stdout != "" {
				args := []string{"repo", "view", "--json", "nameWithOwner,url"}
				if tc.repo != "" {
					args = append(args, tc.repo)
				}
				responses[ghArgs(args...)] = tc.view
			}
			bin, _ := fakeGH(t, responses)
			p := loadGitHub(t, bin, t.TempDir(), "GH_HOST="+tc.envHost, "CLICOLOR_FORCE=1")
			got, err := p.Probe(t.Context(), lua.ProbeInput{
				Mode: "github/checks", Commit: commit, Worktree: t.TempDir(),
				Settings: json.RawMessage(fmt.Sprintf(`{"repo":%q,"no_checks":"pass"}`, tc.repo)),
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var callErr *lua.CallError
				require.ErrorAs(t, err, &callErr)
				assert.True(t, callErr.Permanent)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "pass", got.Port)
		})
	}
}

func TestDoctor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		absent bool
		auth   ghResponse
		levels []string
	}{
		{name: "logged in", levels: []string{"ok", "ok"}},
		{name: "not logged in", auth: ghResponse{code: 1}, levels: []string{"ok", "fail"}},
		{name: "missing executable", absent: true, levels: []string{"fail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, _ := fakeGH(t, map[string]ghResponse{ghArgs("--version"): {stdout: "gh version test\n"}, ghArgs("auth", "status"): tc.auth})
			path := filepath.Join(bin, "custom-gh")
			if !tc.absent {
				require.NoError(t, os.Rename(filepath.Join(bin, "gh"), path))
			}
			p := loadGitHub(t, bin, t.TempDir())
			rows, err := p.Doctor(t.Context(), lua.PluginContext{Settings: json.RawMessage(fmt.Sprintf(`{"gh":%q}`, path))})
			require.NoError(t, err)
			require.Len(t, rows, len(tc.levels))
			assert.Equal(t, "gh executable", rows[0].Name)
			if len(rows) == 2 {
				assert.Equal(t, "gh auth status", rows[1].Name)
			}
			for i, level := range tc.levels {
				assert.Equal(t, level, rows[i].Level)
				assert.NotEmpty(t, rows[i].Detail)
			}
		})
	}
}

func checkPage(n int) string {
	return apiArgs(fmt.Sprintf("/commits/%s/check-runs?per_page=100&page=%d&filter=latest", commit, n),
		"--jq", ".check_runs | map({name,status,conclusion,html_url,details_url,app:.app.slug,job:(.id | tostring)})")
}

func statusPage(n int) string {
	return apiArgs(fmt.Sprintf("/commits/%s/statuses?per_page=100&page=%d", commit, n), "--jq", "map({context,state,target_url})")
}

func apiArgs(path string, args ...string) string {
	return ghArgs(append([]string{"api", "--hostname", "github.com", "repos/owner/repo" + path}, args...)...)
}

func onRepository(command, host, repo string) string {
	return strings.Replace(command, ghArgs("github.com", "repos/owner/repo"), ghArgs(host, "repos/"+repo), 1)
}

func ghArgs(args ...string) string { return "\x1f" + strings.Join(args, "\x1f") }

func page(items ...string) string { return "[" + strings.Join(items, ",") + "]" }

type ghResponse struct {
	stdout, stderr, stdoutFile string
	code                       int
}

func fakeGH(t *testing.T, responses map[string]ghResponse) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "calls")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	var script strings.Builder
	fmt.Fprintf(&script, "#!/bin/sh\nargs=$(printf '\\037%%s' \"$@\")\nprintf '%%s\\n' \"$args\" >> %s\ncase \"$args\" in\n", quote(log))
	for command, response := range responses {
		fmt.Fprintf(&script, "%s)\n", quote(command))
		switch {
		case response.stdoutFile != "":
			fmt.Fprintf(&script, "/bin/cat %s\n", quote(response.stdoutFile))
		case response.stdout != "":
			script.WriteString("if [ \"$CLICOLOR_FORCE\" = 1 ]; then printf '\\033[31m'; fi\n")
			fmt.Fprintf(&script, "printf '%%s' %s\n", quote(response.stdout))
		}
		fmt.Fprintf(&script, "printf '%%s' %s >&2; exit %d;;\n", quote(response.stderr), response.code)
	}
	script.WriteString("*) printf 'Unexpected gh command in %s: %s\\n' \"$PWD\" \"$*\" >&2; exit 99;;\nesac\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(script.String()), 0o700))
	return dir, log
}

func loadGitHub(t *testing.T, bin, stateDir string, env ...string) *lua.Plugin {
	t.Helper()
	p, _, err := lua.Load(t.Context(), os.DirFS("."), "plugin.lua", lua.Options{
		Name: "github", StateDir: stateDir, Env: append([]string{"PATH=" + bin}, env...),
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	return p
}
