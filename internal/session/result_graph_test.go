package session

import (
	"encoding/json"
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
		WorkflowExecutionID: "workflow-1", NodeVisitID: "visit-2", DefinitionFingerprint: "abc123", AllowOutputs: true}
	env := inv.Env()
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
