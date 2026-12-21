package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

const (
	commit   = "0123456789abcdef0123456789abcdef01234567"
	checkURL = "https://github.com/owner/repo/actions/runs/123/job/456"

	apiRepo     = "/repos/owner/repo"
	apiCommit   = apiRepo + "/commits/" + commit
	apiRuns     = apiCommit + "/check-runs?per_page=100&page=1&filter=latest"
	apiStatuses = apiCommit + "/statuses?per_page=100&page=1"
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
	assert.Zero(t, embedded.Descriptor.APIVersion)
	assert.Empty(t, embedded.Descriptor.Permissions)
	require.Len(t, embedded.Descriptor.WaitModes, 1)
	wait := embedded.Descriptor.WaitModes[0]
	assert.Equal(t, "checks", wait.Mode)
	assert.Equal(t, []string{"pass", "fail"}, wait.Ports)
	assert.Equal(t, []string{"worktree", "commit"}, wait.Needs)
	assert.Nil(t, wait.Inputs)
	assert.Equal(t, "2m", wait.DefaultPoll)
	assert.Equal(t, "30s", wait.MinPoll)
	i := slices.IndexFunc(wait.Fields, func(field pluginwire.Field) bool { return field.Name == "commit_source" })
	require.NotEqual(t, -1, i)
	assert.Equal(t, "worktree", wait.Fields[i].Default)
	assert.Equal(t, []string{"worktree", "delivery"}, wait.Fields[i].Enum)
}

type apiResponse struct {
	status int
	body   string
}

func loadGitHubPackage(t *testing.T, responses map[string]apiResponse) configload.LoadedPlugin {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, ok := responses[r.RequestURI]
		if !ok || r.Method != http.MethodGet {
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.RequestURI)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.status)
		fmt.Fprint(w, response.body)
	}))
	t.Cleanup(server.Close)
	entry := config.Plugin{
		Package: "plugin.lua",
		Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
			"github": {Origin: server.URL, Methods: []string{http.MethodGet}},
		}},
	}
	p, err := configload.LoadConfigured(t.Context(), "ci", entry.Package, entry, lua.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Runtime.Close(context.Background())) })
	return p
}

func TestPackageDescriptor(t *testing.T) {
	_, err := configload.LoadConfigured(t.Context(), "ci", "plugin.lua", config.Plugin{Package: "plugin.lua"}, lua.Options{})
	require.ErrorContains(t, err, "provider.http:github")

	p := loadGitHubPackage(t, nil)
	require.Equal(t, 2, p.Descriptor.APIVersion)
	require.Equal(t, []string{"provider.http:github"}, p.Descriptor.Permissions)
	require.Empty(t, p.Descriptor.Settings)
	require.Len(t, p.Descriptor.WaitModes, 1)
	wait := p.Descriptor.WaitModes[0]
	require.Empty(t, wait.Needs)
	require.Equal(t, []string{"commit", "delivery.commit"}, wait.Inputs)
	for _, settings := range []string{`{}`, `{"repo":"owner/repo"}`, `{"repo":"github.com/owner/repo","commit_source":"delivery"}`} {
		_, err := pluginwire.ValidateFields(wait.Fields, json.RawMessage(settings))
		require.Error(t, err, settings)
	}
}

func TestPackageFrozenCommit(t *testing.T) {
	const repo = "github.com/owner/repo"
	for _, tc := range []struct {
		name, sha, repo, deliveryRepo, runs, port, wantErr string
	}{
		{name: "missing binding", repo: repo, wantErr: "Bind commit or delivery.commit"},
		{name: "short commit", sha: commit[:10], repo: repo, wantErr: "Bind commit or delivery.commit"},
		{name: "no host discovery", sha: commit, repo: "owner/repo", wantErr: "HOST/OWNER/REPO"},
		{name: "no repository traversal", sha: commit, repo: "github.com/owner/..", wantErr: "HOST/OWNER/REPO"},
		{name: "pull request repository ignores case", sha: commit, repo: repo, deliveryRepo: "GitHub.com/Owner/Repo", runs: `[]`, port: "pass"},
		{name: "fork with same commit", sha: commit, repo: "github.com/fork/repo", deliveryRepo: repo, wantErr: "with.repo must match"},
		{name: "same name on another host", sha: commit, repo: "git.example/owner/repo", deliveryRepo: repo, wantErr: "with.repo must match"},
		{name: "pending", sha: commit, repo: repo, runs: `[{"name":"lint","status":"queued"}]`},
		{name: "empty result policy", sha: commit, repo: repo, runs: `[]`, port: "pass"},
		{name: "failed", sha: commit, repo: repo, runs: `[{"id":456,"name":"lint","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"details_url":"` + checkURL + `"}]`, port: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var responses map[string]apiResponse
			if tc.wantErr == "" {
				responses = map[string]apiResponse{
					apiRuns:     {200, `{"check_runs":` + tc.runs + `}`},
					apiStatuses: {200, `[]`},
				}
			}
			p := loadGitHubPackage(t, responses)
			got, err := p.Runtime.Probe(t.Context(), pluginwire.ProbeInput{
				Mode: "ci/checks", Commit: tc.sha, DeliveryRepository: tc.deliveryRepo,
				Settings: json.RawMessage(fmt.Sprintf(`{"repo":%q,"no_checks":"pass"}`, tc.repo)),
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var callErr *pluginwire.CallError
				require.ErrorAs(t, err, &callErr)
				require.True(t, callErr.Permanent)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.port, got.Port)
			if tc.port == "fail" {
				require.Equal(t, "- lint (failure) "+checkURL, got.Output)
				require.Equal(t, &runoutput.Outputs{CI: []runoutput.CIRun{{
					Name: "GitHub checks", SHA: commit, Status: "failed", URL: "https://" + repo + "/commit/" + commit,
				}}}, got.Outputs)
			} else {
				require.Nil(t, got.Outputs)
			}
		})
	}
}

func TestPackageCheckPages(t *testing.T) {
	const passed = `{"name":"test","status":"completed","conclusion":"success"}`
	const failed = `{"context":"integration","state":"failure"}`
	fullPage := `{"check_runs":` + page(slices.Repeat([]string{passed}, 100)...) + `}`
	nextPage := apiCommit + "/check-runs?per_page=100&page=2&filter=latest"
	missing := apiResponse{422, `{"message":"No commit found for SHA: ` + commit + `"}`}
	for _, tc := range []struct {
		name          string
		responses     map[string]apiResponse
		port, wantErr string
		permanent     bool
	}{
		{name: "status failure after two pages", responses: map[string]apiResponse{
			apiRuns: {200, fullPage}, nextPage: {200, `{"check_runs":[]}`}, apiStatuses: {200, page(failed)},
		}, port: "fail"},
		{name: "missing commit", responses: map[string]apiResponse{
			apiRuns: {404, `{}`}, apiRepo: {200, `{}`}, apiCommit: missing,
		}, port: "pass"},
		{name: "missing after valid rows", responses: map[string]apiResponse{
			apiRuns: {200, fullPage}, nextPage: missing,
		}, wantErr: "GitHub reported the commit missing"},
		{name: "denied repository", responses: map[string]apiResponse{
			apiRuns: {404, `{}`}, apiRepo: {403, `{"message":"Forbidden"}`},
		}, wantErr: "GitHub repository owner/repo: HTTP 403", permanent: true},
		{name: "rate limit", responses: map[string]apiResponse{
			apiRuns: {403, `{"message":"API rate limit exceeded"}`},
		}, wantErr: "HTTP 403"},
		{name: "other validation failure", responses: map[string]apiResponse{
			apiRuns: {422, `{"message":"Validation failed"}`},
		}, wantErr: "HTTP 422"},
		{name: "malformed JSON", responses: map[string]apiResponse{apiRuns: {200, `{"check_runs":[]`}}, wantErr: "Invalid JSON"},
		{name: "projected runs", responses: map[string]apiResponse{apiRuns: {200, `[]`}}, wantErr: "Expected an array"},
		{name: "malformed statuses", responses: map[string]apiResponse{
			apiRuns: {200, `{"check_runs":[]}`}, apiStatuses: {200, `{}`},
		}, wantErr: "Expected an array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := loadGitHubPackage(t, tc.responses)
			got, err := p.Runtime.Probe(t.Context(), pluginwire.ProbeInput{
				Mode: "ci/checks", Commit: commit, Settings: json.RawMessage(`{"repo":"github.com/owner/repo","no_checks":"pass"}`),
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var callErr *pluginwire.CallError
				require.ErrorAs(t, err, &callErr)
				require.Equal(t, tc.permanent, callErr.Permanent)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.port, got.Port)
		})
	}
}

func TestPackageDoctor(t *testing.T) {
	p := loadGitHubPackage(t, map[string]apiResponse{"/rate_limit": {401, `{"message":"Bad credentials"}`}})
	rows, err := p.Runtime.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.Equal(t, []pluginwire.DoctorRow{{Name: "GitHub API", Level: "fail", Detail: "GET /rate_limit: HTTP 401"}}, rows)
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
	const noChecksPass = `,"no_checks":"pass"`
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
		{name: "malformed projected JSON", settings: noChecksPass, extra: map[string]ghResponse{
			checkPage(1): {stdout: `[{`},
		}, wantErr: "Invalid JSON from gh api check-runs page 1"},
		{name: "projected runs object", settings: noChecksPass, extra: map[string]ghResponse{
			checkPage(1): {stdout: `{"check_runs":[]}`},
		}, wantErr: "Expected an array in projected output from gh api check-runs page 1"},
		{name: "projected statuses object", settings: noChecksPass, extra: map[string]ghResponse{
			statusPage(1): {stdout: `{}`},
		}, wantErr: "Expected an array in projected output from gh api statuses page 1"},
		{name: "malformed raw check runs on later page", settings: noChecksPass, runs: slices.Repeat([]string{passed}, 100), extra: map[string]ghResponse{
			checkPage(2): {stderr: "Expected check_runs to be an array", code: 1},
		}, wantErr: "gh api check-runs page 2 exited with code 1: Expected check_runs to be an array"},
		{name: "malformed raw statuses", settings: noChecksPass, extra: map[string]ghResponse{
			statusPage(1): {stderr: "Expected a top-level array", code: 1},
		}, wantErr: "gh api statuses page 1 exited with code 1: Expected a top-level array"},
		{name: "null run row", settings: noChecksPass, runs: []string{`null`}, wantErr: "Expected an object from gh api check-runs page 1 row 1"},
		{name: "array status row", settings: noChecksPass, statuses: []string{`[]`}, wantErr: "Expected an object from gh api statuses page 1 row 1"},
		{name: "blank run name", settings: noChecksPass, runs: []string{`{"name":" ","status":"completed","conclusion":"success"}`}, wantErr: "Invalid name"},
		{name: "unknown run status", settings: noChecksPass, runs: []string{`{"name":"build","status":"unknown"}`}, wantErr: "Invalid status"},
		{name: "completed run without conclusion", settings: noChecksPass, runs: []string{`{"name":"build","status":"completed","conclusion":null}`}, wantErr: "Invalid conclusion"},
		{name: "ignored run with invalid conclusion", settings: noChecksPass + `,"ignore":["test"]`, runs: []string{`{"name":"test","status":"completed","conclusion":"unknown"}`}, wantErr: "Invalid conclusion"},
		{name: "running check with completed conclusion", settings: noChecksPass, runs: []string{`{"name":"build","status":"in_progress","conclusion":"success"}`}, wantErr: "Invalid conclusion"},
		{name: "ignored running check with empty conclusion", settings: `,"ignore":["test"],"no_checks":"fail"`, runs: []string{`{"name":"test","status":"in_progress","conclusion":""}`}, wantErr: "Invalid conclusion from gh api check-runs page 1 row 1"},
		{name: "non-string context", settings: noChecksPass, statuses: []string{`{"context":1,"state":"success"}`}, wantErr: "Invalid context"},
		{name: "missing commit status state", settings: noChecksPass, statuses: []string{`{"context":"integration"}`}, wantErr: "Invalid state"},
		{name: "older invalid status still rejected", settings: noChecksPass, statuses: slices.Repeat([]string{`{"context":"integration","state":"success"}`}, 100), extra: map[string]ghResponse{
			statusPage(2): {stdout: page(`{"context":"integration","state":"unknown"}`)},
		}, wantErr: "Invalid state from gh api statuses page 2 row 1"},
		{name: "unknown commit on later check run page", settings: noChecksPass + `,"ignore":["test"]`, runs: slices.Repeat([]string{passed}, 100), extra: map[string]ghResponse{
			checkPage(2): unknownSHA,
		}, wantErr: "gh api check-runs page 2: GitHub reported the commit missing, but an earlier response in this probe returned valid checks"},
		{name: "unknown commit on statuses endpoint", settings: noChecksPass + `,"ignore":["test"]`, runs: []string{passed}, extra: map[string]ghResponse{
			statusPage(1): notFound, apiArgs("", "--silent"): {}, apiArgs("/commits/"+commit, "--silent"): notFound,
		}, wantErr: "gh api statuses page 1: GitHub reported the commit missing, but an earlier response in this probe returned valid checks"},
		{name: "unknown commit on later statuses page", settings: noChecksPass, statuses: slices.Repeat([]string{otherFailure}, 100), extra: map[string]ghResponse{
			statusPage(2): unknownSHA,
		}, wantErr: "gh api statuses page 2: GitHub reported the commit missing, but an earlier response in this probe returned valid checks"},
		{name: "other validation errors are temporary", extra: map[string]ghResponse{
			checkPage(1): {stderr: "gh: Validation Failed (HTTP 422)", code: 1},
		}, wantErr: "Validation Failed"},
		{name: "unknown repository", extra: map[string]ghResponse{
			statusPage(1): notFound, apiArgs("", "--silent"): notFound,
		}, wantErr: "gh api repository owner/repo exited with code 1: gh: Not Found (HTTP 404)", permanent: true},
		{name: "endpoint 404 for a known commit", extra: map[string]ghResponse{
			checkPage(1): notFound, apiArgs("", "--silent"): {}, apiArgs("/commits/"+commit, "--silent"): {},
		}, wantErr: "gh api check-runs page 1 exited with code 1"},
		{name: "repository access denied", extra: map[string]ghResponse{
			checkPage(1): denied, apiArgs("", "--silent"): denied,
		}, wantErr: "gh api repository owner/repo exited with code 1: gh: Resource protected by organization SAML enforcement.", permanent: true},
		{name: "only check endpoint access denied", extra: map[string]ghResponse{
			checkPage(1): denied, apiArgs("", "--silent"): {},
		}, wantErr: "gh api check-runs page 1 exited with code 1: gh: Resource protected by organization SAML enforcement."},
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
				assert.Empty(t, got.Port)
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

func TestOptionalLogBudget(t *testing.T) {
	actions := fmt.Sprintf(`{"name":"lint","status":"completed","conclusion":"failure","details_url":%q,"app":"github-actions","job":"456"}`, checkURL)
	status := `{"context":"integration","state":"error"}`
	logCommand := ghArgs("run", "view", "--repo", "github.com/owner/repo", "--job", "456", "--log-failed")
	for _, tc := range []struct {
		name        string
		timeout     time.Duration
		requestLogs bool
	}{
		{name: "skip near deadline", timeout: 2 * time.Second},
		{name: "slow request ends before deadline", timeout: 4 * time.Second, requestLogs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, log := fakeGH(t, map[string]ghResponse{
				checkPage(1):  {stdout: page(actions)},
				statusPage(1): {stdout: page(status)},
				logCommand:    {hang: tc.requestLogs, stdout: "LOG END"},
			})
			p := loadGitHub(t, bin, t.TempDir())
			input := lua.ProbeInput{
				Mode: "github/checks", Commit: commit, Worktree: t.TempDir(),
				Settings: json.RawMessage(`{"repo":"github.com/owner/repo"}`),
			}
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			got, err := p.Probe(ctx, input)
			require.NoError(t, err)
			assert.Equal(t, "fail", got.Port)
			assert.Equal(t, "2 of 2 checks failed", got.Summary)

			calls, err := os.ReadFile(log)
			require.NoError(t, err)
			want := "- lint (failure) " + checkURL + "\n- integration (error)"
			if tc.requestLogs {
				assert.Contains(t, string(calls), logCommand)
				want += "\n\nFailed steps: lint\nGitHub Actions logs unavailable."
			} else {
				assert.NotContains(t, string(calls), logCommand)
			}
			assert.Equal(t, want, got.Output)
		})
	}
}

func TestPageProjections(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq is required to test the gh --jq expressions")
	}
	bin, log := fakeGH(t, map[string]ghResponse{
		checkPage(1):  {stdout: "[]"},
		statusPage(1): {stdout: "[]"},
	})
	p := loadGitHub(t, bin, t.TempDir())
	_, err = p.Probe(t.Context(), lua.ProbeInput{
		Mode: "github/checks", Commit: commit, Worktree: t.TempDir(),
		Settings: json.RawMessage(`{"repo":"github.com/owner/repo"}`),
	})
	require.NoError(t, err)
	calls, err := os.ReadFile(log)
	require.NoError(t, err)
	projections := map[string]string{}
	for call := range strings.SplitSeq(strings.TrimSpace(string(calls)), "\n") {
		prefix, filter, ok := strings.Cut(call, ghArgs("--jq", ""))
		require.True(t, ok, "missing --jq in %q", call)
		projections[prefix+ghArgs("--jq")] = filter
	}

	for _, tc := range []struct {
		name, command, raw, projected, wantErr string
	}{
		{name: "array check runs page", command: checkPage(1), raw: `[]`, wantErr: "Expected check_runs to be an array"},
		{name: "missing check_runs", command: checkPage(1), raw: `{}`, wantErr: "Expected check_runs to be an array"},
		{name: "null check_runs", command: checkPage(1), raw: `{"check_runs":null}`, wantErr: "Expected check_runs to be an array"},
		{name: "object check_runs", command: checkPage(1), raw: `{"check_runs":{}}`, wantErr: "Expected check_runs to be an array"},
		{name: "null run row", command: checkPage(1), raw: `{"check_runs":[null]}`, wantErr: "Expected an object row"},
		{name: "empty check_runs", command: checkPage(1), raw: `{"total_count":0,"check_runs":[]}`, projected: `[]`},
		{name: "check run", command: checkPage(1), raw: `{"check_runs":[{"id":456,"name":"lint","status":"completed","conclusion":"failure","app":{"slug":"github-actions"}}]}`,
			projected: `[{"name":"lint","status":"completed","conclusion":"failure","html_url":null,"details_url":null,"app":"github-actions","job":"456"}]`},
		{name: "object statuses", command: statusPage(1), raw: `{}`, wantErr: "Expected a top-level array"},
		{name: "null statuses", command: statusPage(1), raw: `null`, wantErr: "Expected a top-level array"},
		{name: "array status row", command: statusPage(1), raw: `[[]]`, wantErr: "Expected an object row"},
		{name: "empty statuses", command: statusPage(1), raw: `[]`, projected: `[]`},
		{name: "commit status", command: statusPage(1), raw: `[{"id":9,"context":"integration","state":"success"}]`,
			projected: `[{"context":"integration","state":"success","target_url":null}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := projections[tc.command]
			require.NotEmpty(t, filter)
			cmd := exec.CommandContext(t.Context(), jq, "-c", filter)
			cmd.Stdin = strings.NewReader(tc.raw)
			output, err := cmd.CombinedOutput()
			if tc.wantErr != "" {
				require.Error(t, err, "%s", output)
				require.Contains(t, string(output), tc.wantErr)
				return
			}
			require.NoError(t, err, "%s", output)
			require.JSONEq(t, tc.projected, string(output))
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
	assert.Equal(t, 2, strings.Count(string(calls), checkPage(1)+ghArgs("")))
	assert.Equal(t, 1, strings.Count(string(calls), otherRuns+ghArgs("")))
}

func TestRepositorySelection(t *testing.T) {
	discovered := ghResponse{stdout: `{"nameWithOwner":"owner/repo","url":"https://git.example/owner/repo"}`}
	for _, tc := range []struct {
		name, repo, envHost, wantHost, wantErr string
		view                                   ghResponse
		delivery                               bool
	}{
		{name: "explicit host takes precedence", repo: "github.com/owner/repo", envHost: "git.example", wantHost: "github.com"},
		{name: "delivery uses explicit host", delivery: true, repo: "git.example/owner/repo", envHost: "github.com", wantHost: "git.example"},
		{name: "delivery refuses repo discovery", delivery: true, envHost: "github.com", wantErr: "delivery requires with.repo in HOST/OWNER/REPO format"},
		{name: "delivery refuses host discovery", delivery: true, repo: "owner/repo", envHost: "github.com", wantErr: "delivery requires with.repo in HOST/OWNER/REPO format"},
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
			bin, log := fakeGH(t, responses)
			p := loadGitHub(t, bin, t.TempDir(), "GH_HOST="+tc.envHost, "CLICOLOR_FORCE=1")
			settings := fmt.Sprintf(`{"repo":%q,"no_checks":"pass"`, tc.repo)
			if tc.delivery {
				settings += `,"commit_source":"delivery"`
			}
			got, err := p.Probe(t.Context(), lua.ProbeInput{
				Mode: "github/checks", Commit: commit, Worktree: t.TempDir(),
				Settings: json.RawMessage(settings + "}"),
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var callErr *lua.CallError
				require.ErrorAs(t, err, &callErr)
				assert.True(t, callErr.Permanent)
				if tc.delivery {
					require.NoFileExists(t, log)
				}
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
	return apiArgs(fmt.Sprintf("/commits/%s/check-runs?per_page=100&page=%d&filter=latest", commit, n), "--jq")
}

func statusPage(n int) string {
	return apiArgs(fmt.Sprintf("/commits/%s/statuses?per_page=100&page=%d", commit, n), "--jq")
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
	hang                       bool
}

func fakeGH(t *testing.T, responses map[string]ghResponse) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "calls")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	var script strings.Builder
	fmt.Fprintf(&script, "#!/bin/sh\nargs=$(printf '\\037%%s' \"$@\")\nprintf '%%s\\n' \"$args\" >> %s\ncase \"$args\" in\n", quote(log))
	for command, response := range responses {
		pattern := quote(command)
		if strings.HasSuffix(command, ghArgs("--jq")) {
			pattern += quote(ghArgs("")) + "*"
		}
		fmt.Fprintf(&script, "%s)\n", pattern)
		if response.hang {
			script.WriteString("exec /bin/sleep 30;;\n")
			continue
		}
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
