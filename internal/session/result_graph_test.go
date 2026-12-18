package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

func TestDecodeGraphResult(t *testing.T) {
	for _, tt := range []struct {
		name, extra string
		valid       bool
	}{
		{"no verdict", "", true},
		{"declared verdict", `,"verdict":"changes"`, true},
		{"unicode verdict", `,"verdict":"готово 🐱"`, true},
		{"blank", `,"verdict":" "`, false},
		{"empty", `,"verdict":""`, false},
		{"null", `,"verdict":null`, false},
		{"number", `,"verdict":1`, false},
		{"duplicate", `,"verdict":"approve","verdict":"changes"`, false},
		{"escaped duplicate", `,"verdict":"approve","ver\u0064ict":"changes"`, false},
		{"case", `,"Verdict":"changes"`, false},
		{"nul", `,"verdict":"a\u0000b"`, false},
		{"surrogate", `,"verdict":"\ud800"`, false},
		{"identity override", `,"node_visit_id":"other"`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := []byte(`{"outcome":"complete","summary":"Review finished"` + tt.extra + `}`)
			result, err := DecodeResult(payload, GraphResultVersion)
			if !tt.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "complete", result.Outcome)
			_, err = DecodeResult(payload)
			assert.Equal(t, tt.extra != "", err != nil)
		})
	}
	for _, version := range []int{0, -1, 4} {
		_, err := DecodeResult([]byte(`{"outcome":"complete","summary":"Done"}`), version)
		require.Error(t, err)
	}
	_, err := DecodeResult(nil, 1, 2)
	require.Error(t, err)
}

func TestDecodeDeliveryOutputs(t *testing.T) {
	sha := strings.Repeat("a", 40)
	headSHA := strings.Repeat("b", 64)
	commit := `{"sha":"` + sha + `","subject":"Record delivery"}`
	pr := `{"url":"https://github.com/example/repo.name/pull/42","base_branch":"main","head_branch":"topic/feature","head_sha":"` + headSHA + `"}`
	combined := `{"commit":` + commit + `,"pull_request":` + pr + `}`
	wantCommit := runoutput.Commit{SHA: sha, Subject: "Record delivery"}
	wantPR := runoutput.PullRequest{URL: "https://github.com/example/repo.name/pull/42", BaseBranch: "main", HeadBranch: "topic/feature", HeadSHA: headSHA}
	for _, tc := range []struct {
		name, payload string
		want          *runoutput.Outputs
	}{
		{"commit", `{"commit":` + commit + `}`, &runoutput.Outputs{Commit: wantCommit}},
		{"pull request", `{"pull_request":` + pr + `}`, &runoutput.Outputs{PullRequest: wantPR}},
		{"both", combined, &runoutput.Outputs{Commit: wantCommit, PullRequest: wantPR}},
		{"null", `null`, nil},
		{"empty", `{}`, nil},
		{"array", `[]`, nil},
		{"unknown key", `{"artifact":{}}`, nil},
		{"duplicate key", `{"commit":` + commit + `,"commi\u0074":` + commit + `}`, nil},
		{"null commit beside valid PR", `{"commit":null,"pull_request":` + pr + `}`, nil},
		{"empty commit beside valid PR", `{"commit":{},"pull_request":` + pr + `}`, nil},
		{"unknown commit field", `{"commit":` + strings.Replace(commit, `"subject"`, `"title"`, 1) + `}`, nil},
		{"duplicate sha", `{"commit":{"sha":"` + sha + `",` + commit[1:] + `}`, nil},
		{"short SHA", `{"commit":` + strings.Replace(commit, sha, sha[:7], 1) + `}`, nil},
		{"nonhex SHA", `{"commit":` + strings.Replace(commit, sha, sha[:39]+"z", 1) + `}`, nil},
		{"blank subject", `{"commit":` + strings.Replace(commit, "Record delivery", " ", 1) + `}`, nil},
		{"multiline subject", `{"commit":` + strings.Replace(commit, "Record delivery", `first\nsecond`, 1) + `}`, nil},
		{"null subject", `{"commit":` + strings.Replace(commit, `"Record delivery"`, `null`, 1) + `}`, nil},
		{"surrogate", `{"commit":` + strings.Replace(commit, "Record delivery", `\ud800`, 1) + `}`, nil},
		{"NUL", `{"commit":` + strings.Replace(commit, "Record delivery", `\u0000`, 1) + `}`, nil},
		{"non-GitHub URL", strings.Replace(combined, "github.com", "github.com.example.com", 1), nil},
		{"insecure URL", strings.Replace(combined, "https://", "http://", 1), nil},
		{"user info in URL", strings.Replace(combined, "https://", "https://user@", 1), nil},
		{"query in URL", strings.Replace(combined, "/pull/42", "/pull/42?x=1", 1), nil},
		{"wrong resource", strings.Replace(combined, "/pull/", "/issues/", 1), nil},
		{"invalid owner", strings.Replace(combined, "/example/", "/-/", 1), nil},
		{"owner too long", strings.Replace(combined, "/example/", "/"+strings.Repeat("a", 40)+"/", 1), nil},
		{"repository too long", strings.Replace(combined, "/repo.name/", "/"+strings.Repeat("b", 101)+"/", 1), nil},
		{"dot repository", strings.Replace(combined, "/repo.name/", "/../", 1), nil},
		{"PR zero", strings.Replace(combined, "/pull/42", "/pull/0", 1), nil},
		{"PR number overflow", strings.Replace(combined, "/pull/42", "/pull/999999999999999999999999", 1), nil},
		{"invalid branch", strings.Replace(combined, "topic/feature", "topic/../feature", 1), nil},
		{"short PR SHA", strings.Replace(combined, headSHA, headSHA[:7], 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{"outcome":"complete","summary":"Delivered","outputs":` + tc.payload + `}`)
			for _, version := range []int{GraphResultVersion, WaitResultVersion} {
				result, err := DecodeResult(payload, version)
				if tc.want == nil {
					require.Error(t, err)
					continue
				}
				require.NoError(t, err)
				require.Equal(t, tc.want, result.Outputs)
				encoded, err := json.Marshal(result)
				require.NoError(t, err)
				assert.JSONEq(t, string(payload), string(encoded))
			}
		})
	}
	for _, version := range []int{ResultVersion, SupervisorResultVersion} {
		_, err := DecodeResult([]byte(`{"outcome":"complete","summary":"Delivered","outputs":`+combined+`}`), version)
		require.ErrorContains(t, err, "unknown result field")
	}
	for _, result := range []string{
		`{"outcome":"blocked","summary":"Stopped","next_step":"Check","outputs":` + combined + `}`,
		`{"outcome":"waiting","summary":"Wait","next_step":"Check","wait":{"kind":"timer","until":"2030-01-02T03:04:05Z"},"outputs":` + combined + `}`,
		`{"outcome":"complete","summary":"Delivered","outputs":` + combined + `,"outputs":` + combined + `}`,
	} {
		_, err := DecodeResult([]byte(result), WaitResultVersion)
		require.ErrorContains(t, err, "outputs")
	}
}

const deliveryListSHA = "0123456789abcdef0123456789abcdef01234567"

func TestDecodeDeliveryOutputLists(t *testing.T) {
	const sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789ABCDEF"
	wantMixed := &runoutput.Outputs{
		Commit:      runoutput.Commit{SHA: deliveryListSHA, Subject: "Ship it"},
		PullRequest: runoutput.PullRequest{URL: "https://github.com/acme/widget/pull/42", BaseBranch: "main", HeadBranch: "topic/ship", HeadSHA: sha256},
		CI: []runoutput.CIRun{
			{Name: "Linux 雪", URL: "https://ci.example.test/runs/2", SHA: deliveryListSHA, Status: "failed"},
			{Name: "macOS", URL: "https://ci.example.test/runs/1", SHA: sha256, Status: "passed"},
		},
		Artifacts: []runoutput.Artifact{
			{Name: "Binary", Path: "dist/app.tar.gz", MediaType: "application/gzip", SHA256: sha256},
			{Name: "Report", URL: "https://[2001:db8::1]:8443/report"},
		},
		Documents: []runoutput.Document{
			{Title: "Guide", URL: "https://docs.example.test/guide#install", Kind: "guide"},
			{Title: "Notes", Path: "docs/notes.md"},
		},
		Issues:      []runoutput.Issue{{Title: "Follow-up", URL: "https://tracker.example.test/issues/2"}},
		Pushes:      []runoutput.Push{{Repository: "https://git.example.test/acme/widget", Branch: "topic/ship", SHA: deliveryListSHA}},
		Previews:    []runoutput.Preview{{URL: "https://preview.example.test/2", SHA: deliveryListSHA, Environment: "review", ExpiresAt: "2030-01-02T03:04:05.123+02:00"}},
		Deployments: []runoutput.Deployment{{Environment: "staging", SHA: deliveryListSHA, URL: "https://deploy.example.test/2", DeployedAt: "2030-01-01T03:04:05Z"}},
		Releases:    []runoutput.Release{{Tag: "v1.2.3", SHA: deliveryListSHA, URL: "https://releases.example.test/v1.2.3", Version: "1.2.3"}},
	}
	type outputCase struct {
		name, fields string
		want         *runoutput.Outputs
	}
	cases := []outputCase{
		{"ci", `"ci":[{"name":"Linux 雪","url":"https://ci.example.test/runs/2","sha":"` + deliveryListSHA + `","status":"failed"},{"name":"macOS","url":"https://ci.example.test/runs/1","sha":"` + sha256 + `","status":"passed"}]`, &runoutput.Outputs{CI: wantMixed.CI}},
		{"artifacts", `"artifacts":[{"name":"Binary","path":"dist/app.tar.gz","media_type":"application/gzip","sha256":"` + sha256 + `"},{"name":"Report","url":"https://[2001:db8::1]:8443/report"}]`, &runoutput.Outputs{Artifacts: wantMixed.Artifacts}},
		{"documents", `"documents":[{"title":"Guide","url":"https://docs.example.test/guide#install","kind":"guide"},{"title":"Notes","path":"docs/notes.md"}]`, &runoutput.Outputs{Documents: wantMixed.Documents}},
		{"issues", `"issues":[{"title":"Follow-up","url":"https://tracker.example.test/issues/2"}]`, &runoutput.Outputs{Issues: wantMixed.Issues}},
		{"pushes", `"pushes":[{"repository":"https://git.example.test/acme/widget","branch":"topic/ship","sha":"` + deliveryListSHA + `"}]`, &runoutput.Outputs{Pushes: wantMixed.Pushes}},
		{"previews", `"previews":[{"url":"https://preview.example.test/2","sha":"` + deliveryListSHA + `","environment":"review","expires_at":"2030-01-02T03:04:05.123+02:00"}]`, &runoutput.Outputs{Previews: wantMixed.Previews}},
		{"deployments", `"deployments":[{"environment":"staging","sha":"` + deliveryListSHA + `","url":"https://deploy.example.test/2","deployed_at":"2030-01-01T03:04:05Z"}]`, &runoutput.Outputs{Deployments: wantMixed.Deployments}},
		{"releases", `"releases":[{"tag":"v1.2.3","sha":"` + deliveryListSHA + `","url":"https://releases.example.test/v1.2.3","version":"1.2.3"}]`, &runoutput.Outputs{Releases: wantMixed.Releases}},
	}
	mixed := []string{
		`"commit":{"sha":"` + deliveryListSHA + `","subject":"Ship it"}`,
		`"pull_request":{"url":"https://github.com/acme/widget/pull/42","base_branch":"main","head_branch":"topic/ship","head_sha":"` + sha256 + `"}`,
	}
	for _, tc := range cases {
		mixed = append(mixed, tc.fields)
	}
	cases = append(cases, outputCase{"mixed", strings.Join(mixed, ","), wantMixed})

	for _, version := range []int{GraphResultVersion, WaitResultVersion} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
				payload := []byte(`{"outcome":"complete","summary":"Delivered","outputs":{` + tc.fields + `}}`)
				result, err := DecodeResult(payload, version)
				require.NoError(t, err)
				require.Equal(t, tc.want, result.Outputs)
				encoded, err := json.Marshal(result)
				require.NoError(t, err)
				assert.JSONEq(t, string(payload), string(encoded))
			})
		}
	}
}

func TestDecodeRejectsInvalidDeliveryOutputLists(t *testing.T) {
	const commit = `"commit":{"sha":"` + deliveryListSHA + `","subject":"Ship it"}`
	for _, tc := range []struct{ name, fields, message string }{
		{"null list", `"ci":null`, "outputs.ci must be an array"},
		{"object instead of list", `"artifacts":{}`, "outputs.artifacts must be an array"},
		{"empty list", `"issues":[]`, "outputs.issues must not be empty"},
		{"scalar entry", `"issues":[1]`, "outputs.issues[0] must be a JSON object"},
		{"null entry after valid entry", `"documents":[{"title":"Guide","path":"guide.md"},null]`, "outputs.documents[1] must be a JSON object"},
		{"unknown field", `"issues":[{"title":"Bug","url":"https://tracker.example.test/1","provider":"tracker"}]`, `unknown outputs.issues[0] field "provider"`},
		{"escaped duplicate field", `"documents":[{"title":"Guide","titl\u0065":"Other","path":"guide.md"}]`, `duplicate outputs.documents[0] field "title"`},
		{"duplicate list", `"documents":[{"title":"Guide","path":"guide.md"}],"docum\u0065nts":[{"title":"Other","path":"other.md"}]`, `duplicate outputs field "documents"`},
		{"numeric title", `"documents":[{"title":1,"path":"guide.md"}]`, "outputs.documents[0] title"},
		{"null title", `"documents":[{"title":null,"path":"guide.md"}]`, "outputs.documents[0] title"},
		{"blank title", `"issues":[{"title":" \t","url":"https://tracker.example.test/1"}]`, "outputs.issues[0].title"},
		{"missing required title", `"issues":[{"url":"https://tracker.example.test/1"}]`, "outputs.issues[0].title"},
		{"invalid Unicode", `"documents":[{"title":"\ud800","path":"guide.md"}]`, "outputs.documents[0] title"},
		{"NUL in text", `"releases":[{"tag":"v1\u0000","sha":"` + deliveryListSHA + `","url":"https://example.test/1"}]`, "outputs.releases[0] tag"},
		{"invalid CI status", `"ci":[{"name":"build","url":"https://ci.example.test/1","sha":"` + deliveryListSHA + `","status":"success"}]`, "outputs.ci[0].status"},
		{"artifact missing reference", `"artifacts":[{"name":"archive"}]`, "outputs.artifacts[0] requires exactly one of url or path"},
		{"artifact with two references", `"artifacts":[{"name":"archive","url":"https://example.test/app.tgz","path":"dist/app.tgz"}]`, "outputs.artifacts[0] requires exactly one of url or path"},
		{"document missing reference", `"documents":[{"title":"Guide"}]`, "outputs.documents[0] requires exactly one of url or path"},
		{"document with two references", `"documents":[{"title":"Guide","url":"https://example.test/guide","path":"guide.md"}]`, "outputs.documents[0] requires exactly one of url or path"},
		{"null optional reference", `"documents":[{"title":"Guide","url":null,"path":"guide.md"}]`, "outputs.documents[0] url"},
		{"blank optional field", `"artifacts":[{"name":"archive","path":"app.tgz","media_type":" "}]`, "outputs.artifacts[0].media_type"},
		{"absolute path", `"artifacts":[{"name":"archive","path":"/tmp/app.tgz"}]`, "outputs.artifacts[0].path"},
		{"path traversal", `"documents":[{"title":"Guide","path":"../guide.md"}]`, "outputs.documents[0].path"},
		{"unclean path", `"documents":[{"title":"Guide","path":"docs/../guide.md"}]`, "outputs.documents[0].path"},
		{"short SHA-256", `"artifacts":[{"name":"archive","path":"app.tgz","sha256":"` + deliveryListSHA + `"}]`, "outputs.artifacts[0].sha256"},
		{"nonhex SHA-256", `"artifacts":[{"name":"archive","path":"app.tgz","sha256":"` + strings.Repeat("z", 64) + `"}]`, "outputs.artifacts[0].sha256"},
		{"insecure URL", `"issues":[{"title":"Bug","url":"http://tracker.example.test/1"}]`, "outputs.issues[0].url"},
		{"missing URL host", `"issues":[{"title":"Bug","url":"https:///issues/1"}]`, "outputs.issues[0].url"},
		{"unmatched host bracket", `"issues":[{"title":"Bug","url":"https://tracker.example.test]:8443/1"}]`, "outputs.issues[0].url"},
		{"non-IP bracketed host", `"issues":[{"title":"Bug","url":"https://[tracker.example.test]/1"}]`, "outputs.issues[0].url"},
		{"invalid port syntax", `"issues":[{"title":"Bug","url":"https://tracker.example.test:abc/1"}]`, "outputs.issues[0].url"},
		{"URL credentials", `"issues":[{"title":"Bug","url":"https://user@tracker.example.test/1"}]`, "outputs.issues[0].url"},
		{"URL query", `"issues":[{"title":"Bug","url":"https://tracker.example.test/1?view=full"}]`, "outputs.issues[0].url"},
		{"local remote name", `"pushes":[{"repository":"origin","branch":"main","sha":"` + deliveryListSHA + `"}]`, "outputs.pushes[0].repository"},
		{"invalid branch", `"pushes":[{"repository":"https://git.example.test/acme/widget","branch":"bad..branch","sha":"` + deliveryListSHA + `"}]`, "outputs.pushes[0].branch"},
		{"invalid expiration", `"previews":[{"url":"https://preview.example.test/1","sha":"` + deliveryListSHA + `","expires_at":"2030-01-02"}]`, "outputs.previews[0].expires_at"},
		{"lowercase time separator", `"previews":[{"url":"https://preview.example.test/1","sha":"` + deliveryListSHA + `","expires_at":"2030-01-02t03:04:05+02:00"}]`, "outputs.previews[0].expires_at must be an RFC 3339 timestamp with uppercase T and Z and no leap seconds"},
		{"lowercase UTC designator", `"previews":[{"url":"https://preview.example.test/1","sha":"` + deliveryListSHA + `","expires_at":"2030-01-02T03:04:05z"}]`, "outputs.previews[0].expires_at must be an RFC 3339 timestamp with uppercase T and Z and no leap seconds"},
		{"invalid deployment time", `"deployments":[{"environment":"staging","url":"https://deploy.example.test/1","sha":"` + deliveryListSHA + `","deployed_at":"2030-01-02T03:04:05"}]`, "outputs.deployments[0].deployed_at"},
		{"leap second", `"deployments":[{"environment":"staging","url":"https://deploy.example.test/1","sha":"` + deliveryListSHA + `","deployed_at":"2016-12-31T23:59:60Z"}]`, "outputs.deployments[0].deployed_at must be an RFC 3339 timestamp with uppercase T and Z and no leap seconds"},
		{"short release SHA", `"releases":[{"tag":"v1","url":"https://example.test/v1","sha":"0123456"}]`, "outputs.releases[0].sha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{"outcome":"complete","summary":"Delivered","outputs":{` + commit + `,` + tc.fields + `}}`)
			for _, version := range []int{GraphResultVersion, WaitResultVersion} {
				result, err := DecodeResult(payload, version)
				require.ErrorContains(t, err, tc.message, "version %d", version)
				assert.Zero(t, result, "version %d", version)
			}
		})
	}
}

func TestValidateGraphResult(t *testing.T) {
	for _, tt := range []struct {
		name, outcome, verdict string
		declared               []string
		valid                  bool
	}{
		{"complete declared", "complete", "changes", []string{"approve", "changes"}, true},
		{"complete missing", "complete", "", []string{"approve"}, false},
		{"complete undeclared", "complete", "changes", []string{"approve"}, false},
		{"exact match", "complete", "Approve", []string{"approve"}, false},
		{"no declaration", "complete", "", nil, true},
		{"unexpected verdict", "complete", "approve", nil, false},
		{"blocked missing", "blocked", "", []string{"approve"}, true},
		{"blocked declared", "blocked", "approve", []string{"approve"}, true},
		{"blocked undeclared", "blocked", "changes", []string{"approve"}, false},
		{"blank declaration", "complete", "", []string{" "}, false},
		{"duplicate declaration", "complete", "approve", []string{"approve", "approve"}, false},
		{"invalid outcome", "success", "approve", []string{"approve"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := Result{Outcome: tt.outcome, Summary: "Done", NextStep: "Provide access", Verdict: tt.verdict}
			err := ValidateGraphResult(result, tt.declared)
			assert.Equal(t, !tt.valid, err != nil, "%v", err)
		})
	}
}

func TestGraphInvocationEnv(t *testing.T) {
	inv := Invocation{Version: GraphResultVersion, ID: "inv-1", TicketID: "kon-test", Stage: "second-review",
		ResultPath: filepath.Join(t.TempDir(), "result.json"), Verdicts: []string{"approve", "changes"},
		WorkflowExecutionID: "workflow-1", NodeVisitID: "visit-2", DefinitionFingerprint: "abc123", AllowOutputs: true, Worktree: "/tmp/worktree"}
	env := inv.Env()
	assert.Equal(t, "/tmp/worktree", env[ResultWorktreeEnvVar])
	for _, bad := range []string{"relative", "/tmp/../x", "/tmp/bad\x00"} {
		_, err := InvocationFromEnv(func(k string) string {
			if k == ResultWorktreeEnvVar {
				return bad
			}
			return env[k]
		})
		require.ErrorContains(t, err, ResultWorktreeEnvVar)
	}
	assert.JSONEq(t, `["approve","changes"]`, env[ResultVerdictsEnvVar])
	got, err := InvocationFromEnv(func(k string) string { return env[k] })
	require.NoError(t, err)
	assert.Equal(t, inv, got)
	assert.Equal(t, "1", env[AllowOutputsEnvVar])
	env[AllowOutputsEnvVar] = "true"
	_, err = InvocationFromEnv(func(k string) string { return env[k] })
	require.ErrorContains(t, err, AllowOutputsEnvVar)
	env[AllowOutputsEnvVar] = "1"
	for _, raw := range []string{"", "null", `{}`, `[null]`, `[1]`, `[""]`, `[" "]`, `["a","a"]`, `["\ud800"]`, `["a\u0000b"]`, `["\u`, "[\"bad\xff\"]"} {
		t.Run(raw, func(t *testing.T) {
			_, err := InvocationFromEnv(func(k string) string {
				if k == ResultVerdictsEnvVar {
					return raw
				}
				return env[k]
			})
			require.Error(t, err)
		})
	}
	for _, key := range []string{WorkflowExecutionIDEnvVar, NodeVisitIDEnvVar, DefinitionFingerprintEnvVar} {
		_, err := InvocationFromEnv(func(k string) string {
			if k == key {
				return "../unsafe"
			}
			return env[k]
		})
		require.Error(t, err)
	}
	inv.Verdicts = nil
	inv.WorkflowExecutionID, inv.NodeVisitID, inv.DefinitionFingerprint = "", "", ""
	env = inv.Env()
	assert.Equal(t, "[]", env[ResultVerdictsEnvVar])
	got, err = InvocationFromEnv(func(k string) string { return env[k] })
	require.NoError(t, err)
	assert.Empty(t, got.Verdicts)
	inv.Version = ResultVersion
	inv.Verdicts = []string{"stale"}
	inv.WorkflowExecutionID, inv.NodeVisitID, inv.DefinitionFingerprint = "stale", "stale", "stale"
	env = inv.Env()
	for _, key := range []string{ResultVerdictsEnvVar, WorkflowExecutionIDEnvVar, NodeVisitIDEnvVar, DefinitionFingerprintEnvVar} {
		assert.Empty(t, env[key])
	}
}

func TestPublishGraphResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	original := []byte(` {"summary":"Review finished","verdict":"changes","outcome":"complete"} `)
	require.NoError(t, os.WriteFile(path, original, 0o600))
	result := Result{Outcome: "complete", Summary: "Review finished", Verdict: "changes"}
	duplicate, err := PublishResult(path, result, GraphResultVersion)
	require.NoError(t, err)
	assert.True(t, duplicate)
	for _, verdict := range []string{"approve", ""} {
		conflict := result
		conflict.Verdict = verdict
		_, err := PublishResult(path, conflict, GraphResultVersion)
		require.ErrorContains(t, err, "conflicting")
	}
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, unchanged)
	_, err = ReadResult(path)
	require.Error(t, err)
	got, err := ReadResult(path, GraphResultVersion)
	require.NoError(t, err)
	assert.Equal(t, result, got)
	fresh := filepath.Join(t.TempDir(), "result.json")
	_, err = PublishResult(fresh, result)
	require.Error(t, err)
	assert.NoFileExists(t, fresh)
	_, err = PublishResult(fresh, result, GraphResultVersion)
	require.NoError(t, err)
	result.Verdict = strings.Repeat("v", MaxResultBytes)
	_, err = PublishResult(filepath.Join(t.TempDir(), "oversize.json"), result, GraphResultVersion)
	require.Error(t, err)
}

func TestPublishDeliveryOutputListSizeLimit(t *testing.T) {
	const overhead = len(`{"outcome":"complete","summary":"Done","outputs":{"documents":[{"title":"","path":"notes.md"}]}}`)
	for _, version := range []int{GraphResultVersion, WaitResultVersion} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			result := Result{Outcome: "complete", Summary: "Done", Outputs: &runoutput.Outputs{Documents: []runoutput.Document{{
				Title: strings.Repeat("x", MaxResultBytes-overhead), Path: "notes.md",
			}}}}
			dir := t.TempDir()
			path := filepath.Join(dir, "result.json")
			duplicate, err := PublishResult(path, result, version)
			require.NoError(t, err)
			assert.False(t, duplicate)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Len(t, data, MaxResultBytes)
			got, err := ReadResult(path, version)
			require.NoError(t, err)
			assert.Equal(t, result, got)

			result.Outputs.Documents[0].Title += "x"
			oversizePath := filepath.Join(dir, "oversize.json")
			_, err = PublishResult(oversizePath, result, version)
			require.ErrorContains(t, err, fmt.Sprintf("result exceeds %d bytes", MaxResultBytes))
			assert.NoFileExists(t, oversizePath)
		})
	}
}

func TestGraphRecordRoundTrip(t *testing.T) {
	for _, graph := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "graph"}[graph], func(t *testing.T) {
			record := Record{Stage: "review", SessionID: "conversation-1"}
			if graph {
				record.WorkflowExecutionID, record.NodeVisitID, record.DefinitionFingerprint = "workflow-1", "visit-2", "abc123"
			}
			data, err := json.Marshal(record)
			require.NoError(t, err)
			if !graph {
				assert.NotContains(t, string(data), "workflow_execution_id")
				assert.NotContains(t, string(data), "node_visit_id")
				assert.NotContains(t, string(data), "definition_fingerprint")
			}
			path := filepath.Join(t.TempDir(), "review.session")
			require.NoError(t, os.WriteFile(path, data, 0o600))
			got, err := ReadRecord(path)
			require.NoError(t, err)
			assert.Equal(t, record, *got)
		})
	}
}
