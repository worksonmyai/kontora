package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/session"
)

func TestReportGraphResult(t *testing.T) {
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tt := range []struct {
			name, outcome, jsonVerdict string
			flag, declarations         []string
			valid                      bool
		}{
			{"JSON verdict", "complete", "changes", nil, []string{"approve", "changes"}, true},
			{"flag verdict", "complete", "", []string{"changes"}, []string{"approve", "changes"}, true},
			{"matching flag", "complete", "changes", []string{"changes"}, []string{"changes"}, true},
			{"conflicting flag", "complete", "changes", []string{"approve"}, []string{"approve", "changes"}, false},
			{"missing verdict", "complete", "", nil, []string{"approve"}, false},
			{"undeclared verdict", "complete", "changes", nil, []string{"approve"}, false},
			{"undeclared flag", "complete", "", []string{"changes"}, []string{"approve"}, false},
			{"blank flag", "complete", "", []string{" "}, []string{"approve"}, false},
			{"multiple flags", "complete", "", []string{"approve", "changes"}, []string{"approve"}, false},
			{"no declarations", "complete", "", nil, nil, true},
			{"no declarations with verdict", "complete", "changes", nil, nil, false},
			{"blocked without verdict", "blocked", "", nil, []string{"approve"}, true},
			{"blocked with verdict", "blocked", "changes", nil, []string{"changes"}, true},
		} {
			t.Run(tt.name+"/v"+string(rune('0'+version)), func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version, inv.ID, inv.Stage, inv.Verdicts = version, "inv-2", "review", tt.declarations
				env := inv.Env()
				payload := `{"outcome":"` + tt.outcome + `","summary":"Review finished","next_step":"Provide access"`
				if tt.jsonVerdict != "" {
					payload += `,"verdict":"` + tt.jsonVerdict + `"`
				}
				payload += `}`
				var out bytes.Buffer
				for range 2 {
					out.Reset()
					err := ReportResult(inv.TicketID, "", strings.NewReader(payload), &out, func(k string) string { return env[k] }, tt.flag...)
					if !tt.valid {
						require.Error(t, err)
						assert.Empty(t, out.String())
						assert.NoFileExists(t, inv.ResultPath)
						return
					}
					require.NoError(t, err)
				}
				result, err := session.ReadResult(inv.ResultPath, inv.Version)
				require.NoError(t, err)
				verdict := tt.jsonVerdict
				if len(tt.flag) != 0 {
					verdict = tt.flag[0]
				}
				assert.Equal(t, verdict, result.Verdict)
				assert.Contains(t, out.String(), `"invocation_id":"inv-2"`)
				if verdict != "" {
					assert.Contains(t, out.String(), `"verdict":"`+verdict+`"`)
				}
			})
		}
	}
}

func TestReportStageFailure(t *testing.T) {
	const payload = `{"outcome":"failed","summary":"Migration failed"}`
	t.Run("automation", func(t *testing.T) {
		inv := session.Invocation{Version: 1, ID: "inv-auto", AutomationID: "auto-1", RunNumber: 1, ResultPath: filepath.Join(t.TempDir(), "result.json")}
		env := inv.Env()
		err := ReportResult(inv.AutomationID, "", strings.NewReader(payload), &bytes.Buffer{}, func(k string) string { return env[k] })
		require.ErrorContains(t, err, "cannot report a stage failure")
		require.NoFileExists(t, inv.ResultPath)
	})
	for _, version := range []int{1, 2, 3, 4} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			inv := waitInvocation(t)
			inv.Version, inv.Verdicts = version, []string{"approve"}
			var out bytes.Buffer
			submit := func(data string, flags ...string) error {
				out.Reset()
				env := inv.Env()
				return ReportResult(inv.SubjectID(), "", strings.NewReader(data), &out, func(k string) string { return env[k] }, flags...)
			}
			require.Error(t, submit(payload))
			inv.AllowStageFailure = true
			if version == 4 {
				require.Error(t, submit(payload))
				return
			}
			for _, field := range []string{`"next_step":""`, `"verdict":"approve"`, `"outputs":{"commit":` + outputCommit + `}`, `"wait":{"kind":"timer","until":"2099-01-01T00:00:00Z"}`, `"reason":"bad"`} {
				require.Error(t, submit(strings.TrimSuffix(payload, "}")+","+field+"}"), field)
			}
			require.Error(t, submit(payload, "approve"))
			require.Error(t, submit(strings.ReplaceAll(payload, "Migration failed", " ")))
			require.NoFileExists(t, inv.ResultPath)
			for range 2 {
				require.NoError(t, submit(payload))
				assert.JSONEq(t, `{"accepted":true,"invocation_id":"inv-wait","outcome":"failed"}`, out.String())
			}
			require.ErrorContains(t, submit(strings.ReplaceAll(payload, "Migration failed", "Other")), "conflicting")
		})
	}
}

func TestReportGraphResultFileAndConflict(t *testing.T) {
	inv := session.Invocation{Version: session.GraphResultVersion, ID: "inv-2", TicketID: "kon-test", Stage: "review",
		ResultPath: filepath.Join(t.TempDir(), "result.json"), Verdicts: []string{"approve", "changes"}}
	env := inv.Env()
	getenv := func(k string) string { return env[k] }
	inputFile := filepath.Join(t.TempDir(), "input.json")
	require.NoError(t, os.WriteFile(inputFile, []byte(`{"outcome":"complete","summary":"Review done","verdict":"changes"}`), 0o600))
	var out bytes.Buffer
	require.NoError(t, ReportResult(inv.TicketID, inputFile, nil, &out, getenv))
	assert.JSONEq(t, `{"accepted":true,"invocation_id":"inv-2","outcome":"complete","verdict":"changes"}`, out.String())
	before, err := os.ReadFile(inv.ResultPath)
	require.NoError(t, err)
	out.Reset()
	err = ReportResult(inv.TicketID, "", strings.NewReader(`{"outcome":"complete","summary":"Review done","verdict":"approve"}`), &out, getenv)
	require.ErrorContains(t, err, "conflicting")
	assert.Empty(t, out.String())
	after, err := os.ReadFile(inv.ResultPath)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

const (
	outputSHA     = "0123456789abcdef0123456789abcdef01234567"
	outputHeadSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789ABCDEF"
	outputCommit  = `{"sha":"` + outputSHA + `","subject":"Ship \"typed\" output 雪"}`
	outputPR      = `{"url":"https://github.com/acme/widget/pull/42","base_branch":"main","head_branch":"feature/delivery","head_sha":"` + outputHeadSHA + `"}`
	outputObjects = `"commit":` + outputCommit + `,"pull_request":` + outputPR
	outputsBoth   = `{` + outputObjects + `}`

	outputCIRun      = `{"name":"Test","url":"https://ci.example.test/1","sha":"` + outputSHA + `","status":"passed"}`
	outputArtifact   = `{"name":"Binary","path":"dist/app.tgz"}`
	outputDocA       = `{"title":"Guide","path":"docs/guide.md"}`
	outputDocB       = `{"title":"Notes","url":"https://docs.example.test/notes"}`
	outputIssue      = `{"title":"Bug","url":"https://tracker.example.test/1"}`
	outputPush       = `{"repository":"https://git.example.test/acme/widget","branch":"topic/ship","sha":"` + outputSHA + `"}`
	outputPreview    = `{"url":"https://preview.example.test/1","sha":"` + outputSHA + `"}`
	outputDeployment = `{"environment":"staging","sha":"` + outputSHA + `","url":"https://deploy.example.test/1"}`
	outputRelease    = `{"tag":"v1","sha":"` + outputSHA + `","url":"https://releases.example.test/v1"}`
	outputLists      = `"ci":[` + outputCIRun + `],"artifacts":[` + outputArtifact + `],"documents":[` + outputDocA + `,` + outputDocB + `],` +
		`"issues":[` + outputIssue + `],"pushes":[` + outputPush + `],"previews":[` + outputPreview + `],` +
		`"deployments":[` + outputDeployment + `],"releases":[` + outputRelease + `]`
	outputsMixed = `{` + outputObjects + `,` + outputLists + `}`
)

func TestReportGraphResultOutputs(t *testing.T) {
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tt := range []struct{ name, outputs string }{
			{"omitted", ""},
			{"commit only", `,"outputs":{"commit":` + outputCommit + `}`},
			{"pull request only", `,"outputs":{"pull_request":` + outputPR + `}`},
			{"both", `,"outputs":` + outputsBoth},
			{"CI only", `,"outputs":{"ci":[` + outputCIRun + `]}`},
			{"artifacts only", `,"outputs":{"artifacts":[` + outputArtifact + `]}`},
			{"documents only", `,"outputs":{"documents":[` + outputDocA + `,` + outputDocB + `]}`},
			{"issues only", `,"outputs":{"issues":[` + outputIssue + `]}`},
			{"pushes only", `,"outputs":{"pushes":[` + outputPush + `]}`},
			{"previews only", `,"outputs":{"previews":[` + outputPreview + `]}`},
			{"deployments only", `,"outputs":{"deployments":[` + outputDeployment + `]}`},
			{"releases only", `,"outputs":{"releases":[` + outputRelease + `]}`},
			{"mixed", `,"outputs":` + outputsMixed},
		} {
			t.Run(fmt.Sprintf("v%d/%s", version, tt.name), func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version, inv.Verdicts = version, []string{"approve"}
				inv.AllowOutputs = true
				env := inv.Env()
				getenv := func(k string) string { return env[k] }
				payload := `{"outcome":"complete","summary":"Review done","verdict":"approve"` + tt.outputs + `}`
				inputFile := filepath.Join(t.TempDir(), "input.json")
				require.NoError(t, os.WriteFile(inputFile, []byte(payload), 0o600))
				var out bytes.Buffer
				const ack = `{"accepted":true,"invocation_id":"inv-wait","outcome":"complete","verdict":"approve"}`
				require.NoError(t, ReportResult(inv.TicketID, inputFile, nil, &out, getenv))
				assert.JSONEq(t, ack, out.String())
				before, err := os.ReadFile(inv.ResultPath)
				require.NoError(t, err)
				assert.JSONEq(t, payload, string(before))

				// Idempotence is based on decoded fields, not the input bytes or source.
				out.Reset()
				require.NoError(t, ReportResult(inv.TicketID, "", strings.NewReader("\n"+payload), &out, getenv))
				assert.JSONEq(t, ack, out.String())
				after, err := os.ReadFile(inv.ResultPath)
				require.NoError(t, err)
				assert.Equal(t, before, after)
			})
		}
	}
}

func TestReportGraphResultOutputConflicts(t *testing.T) {
	const envelope = `{"outcome":"complete","summary":"Done"`
	const published = envelope + `,"outputs":` + outputsMixed + `}`
	const docs = outputDocA + `,` + outputDocB
	const reorderedDocKeys = `{"path":"docs/guide.md","title":"Guide"},{"url":"https://docs.example.test/notes","title":"Notes"}`
	reordered := `{"outputs":{` + strings.Replace(outputLists, docs, reorderedDocKeys, 1) + `,` + outputObjects + `},"summary":"Done","outcome":"complete"}`
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			inv := waitInvocation(t)
			inv.Version = version
			inv.AllowOutputs = true
			env := inv.Env()
			getenv := func(k string) string { return env[k] }
			var out bytes.Buffer
			require.NoError(t, ReportResult(inv.TicketID, "", strings.NewReader(published), &out, getenv))
			before, err := os.ReadFile(inv.ResultPath)
			require.NoError(t, err)
			// Use a known old mtime to catch an in-place rewrite of otherwise identical bytes.
			old := time.Unix(1, 0)
			require.NoError(t, os.Chtimes(inv.ResultPath, old, old))
			beforeInfo, err := os.Stat(inv.ResultPath)
			require.NoError(t, err)
			assertUnchanged := func(t *testing.T) {
				t.Helper()
				after, err := os.ReadFile(inv.ResultPath)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				afterInfo, err := os.Stat(inv.ResultPath)
				require.NoError(t, err)
				assert.True(t, os.SameFile(beforeInfo, afterInfo), "result file was replaced")
				assert.True(t, beforeInfo.ModTime().Equal(afterInfo.ModTime()), "result file was rewritten")
			}
			t.Run("reordered object keys", func(t *testing.T) {
				out.Reset()
				require.NoError(t, ReportResult(inv.TicketID, "", strings.NewReader(reordered), &out, getenv))
				assert.JSONEq(t, `{"accepted":true,"invocation_id":"inv-wait","outcome":"complete"}`, out.String())
				assertUnchanged(t)
			})
			for _, tt := range []struct{ name, payload string }{
				{"changed commit", strings.Replace(published, `Ship \"typed\" output 雪`, "Different subject", 1)},
				{"changed pull request", strings.Replace(published, "/pull/42", "/pull/43", 1)},
				{"reversed list", strings.Replace(published, docs, outputDocB+`,`+outputDocA, 1)},
				{"omitted outputs", envelope + `}`},
			} {
				t.Run(tt.name, func(t *testing.T) {
					out.Reset()
					err := ReportResult(inv.TicketID, "", strings.NewReader(tt.payload), &out, getenv)
					require.ErrorContains(t, err, "conflicting result already published")
					assert.Empty(t, out.String())
					assertUnchanged(t)
				})
			}
		})
	}
}

func TestReportGraphResultRejectsMalformedOutputs(t *testing.T) {
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tt := range []struct{ name, raw, message string }{
			{"null", `null`, "outputs must be a JSON object"},
			{"array", `[]`, "outputs must be a JSON object"},
			{"empty", `{}`, "outputs requires at least one delivery output"},
			{"unknown output", `{"tag":"v1"}`, "unknown outputs field"},
			{"duplicate outputs", outputsBoth + `,"outputs":` + outputsBoth, "duplicate result field"},
			{"duplicate output kind", `{"commit":` + outputCommit + `,"commit":` + outputCommit + `}`, "duplicate outputs field"},
			{"null commit", `{"commit":null}`, "outputs.commit must be a JSON object"},
			{"missing SHA", `{"commit":{"subject":"Ship"}}`, "outputs.commit requires nonblank sha"},
			{"missing subject", `{"commit":{"sha":"` + outputSHA + `"}}`, "outputs.commit requires nonblank subject"},
			{"unknown commit field", `{"commit":{"sha":"` + outputSHA + `","subject":"Ship","branch":"main"}}`, "unknown outputs.commit field"},
			{"duplicate nested field", `{"commit":{"sha":"` + outputSHA + `","subject":"Ship","subject":"Ship"}}`, "duplicate outputs.commit field"},
			{"non-string subject", `{"commit":{"sha":"` + outputSHA + `","subject":42}}`, "outputs.commit subject"},
			{"invalid Unicode", `{"commit":{"sha":"` + outputSHA + `","subject":"\ud800"}}`, "outputs.commit subject"},
			{"short SHA", `{"commit":{"sha":"abc123","subject":"Ship"}}`, "outputs.commit.sha"},
			{"multiline subject", `{"commit":{"sha":"` + outputSHA + `","subject":"Ship\nMore"}}`, "outputs.commit.subject"},
			{"missing head SHA", `{"pull_request":{"url":"https://github.com/acme/widget/pull/42","base_branch":"main","head_branch":"feature/delivery"}}`, "outputs.pull_request requires nonblank head_sha"},
			{"invalid pull request URL", `{"pull_request":` + strings.Replace(outputPR, "github.com", "example.test", 1) + `}`, "outputs.pull_request.url"},
			{"invalid base branch", `{"pull_request":` + strings.Replace(outputPR, `"main"`, `"bad..branch"`, 1) + `}`, "valid base_branch and head_branch"},
			{"invalid head branch", `{"pull_request":` + strings.Replace(outputPR, "feature/delivery", "feature//delivery", 1) + `}`, "valid base_branch and head_branch"},
			{"nonhex head SHA", `{"pull_request":` + strings.Replace(outputPR, outputHeadSHA, strings.Repeat("z", 64), 1) + `}`, "outputs.pull_request.head_sha"},
		} {
			t.Run(fmt.Sprintf("v%d/%s", version, tt.name), func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version = version
				inv.AllowOutputs = true
				env := inv.Env()
				payload := `{"outcome":"complete","summary":"Done","outputs":` + tt.raw + `}`
				var out bytes.Buffer
				err := ReportResult(inv.TicketID, "", strings.NewReader(payload), &out, func(k string) string { return env[k] })
				require.ErrorContains(t, err, tt.message)
				assert.Empty(t, out.String())
				assert.NoFileExists(t, inv.ResultPath)
			})
		}
	}
}

func TestReportGraphResultRejectsInvalidListEntries(t *testing.T) {
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tc := range []struct{ name, kind, first, second string }{
			{"null entry", "ci", outputCIRun, `null`},
			{"path traversal", "artifacts", outputArtifact, `{"name":"Binary","path":"../app.tgz"}`},
			{"numeric title", "documents", outputDocA, `{"title":42,"path":"guide.md"}`},
			{"insecure URL", "issues", outputIssue, `{"title":"Bug","url":"http://tracker.example.test/1"}`},
			{"unmatched host bracket", "issues", outputIssue, `{"title":"Bug","url":"https://tracker.example.test]/1"}`},
			{"local remote name", "pushes", outputPush, `{"repository":"origin","branch":"main","sha":"` + outputSHA + `"}`},
			{"invalid expiration", "previews", outputPreview, `{"url":"https://preview.example.test/2","sha":"` + outputSHA + `","expires_at":"tomorrow"}`},
			{"blank environment", "deployments", outputDeployment, `{"environment":" ","sha":"` + outputSHA + `","url":"https://deploy.example.test/2"}`},
			{"unknown field", "releases", outputRelease, `{"tag":"v2","sha":"` + outputSHA + `","url":"https://releases.example.test/v2","unknown":true}`},
		} {
			t.Run(fmt.Sprintf("v%d/%s/%s", version, tc.kind, tc.name), func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version, inv.AllowOutputs = version, true
				env := inv.Env()
				payload := fmt.Sprintf(`{"outcome":"complete","summary":"Done","outputs":{"commit":%s,"%s":[%s,%s]}}`, outputCommit, tc.kind, tc.first, tc.second)
				var out bytes.Buffer
				err := ReportResult(inv.TicketID, "", strings.NewReader(payload), &out, func(k string) string { return env[k] })
				require.ErrorContains(t, err, "outputs."+tc.kind+"[1]")
				assert.Empty(t, out.String())
				assert.NoFileExists(t, inv.ResultPath)
			})
		}
	}
}

func TestReportGraphResultOutputListSizeLimit(t *testing.T) {
	const prefix = `{"outcome":"complete","summary":"Done","outputs":{"documents":[{"path":"guide.md","title":"雪`
	const suffix = `"}]}}`
	const overhead = len(prefix) + len(suffix)
	titlePadding := strings.Repeat("x", session.MaxResultBytes-overhead)
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tc := range []struct {
			name, payload string
			wantError     bool
		}{
			{"at byte limit", prefix + titlePadding + suffix, false},
			{"one byte over limit", prefix + titlePadding + "x" + suffix, true},
		} {
			t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version, inv.AllowOutputs = version, true
				env := inv.Env()
				var out bytes.Buffer
				err := ReportResult(inv.TicketID, "", strings.NewReader(tc.payload), &out, func(k string) string { return env[k] })
				if tc.wantError {
					require.ErrorContains(t, err, fmt.Sprintf("result exceeds %d bytes", session.MaxResultBytes))
					assert.Empty(t, out.String())
					assert.NoFileExists(t, inv.ResultPath)
					return
				}
				require.NoError(t, err)
				assert.JSONEq(t, `{"accepted":true,"invocation_id":"inv-wait","outcome":"complete"}`, out.String())
				data, err := os.ReadFile(inv.ResultPath)
				require.NoError(t, err)
				require.Len(t, data, session.MaxResultBytes)
				assert.JSONEq(t, tc.payload, string(data))
			})
		}
	}
}

func TestReportResultRejectsOutputsOutsideCompleteGraphTicket(t *testing.T) {
	for _, tt := range []struct {
		name, fields, message    string
		version                  int
		automation, allowOutputs bool
	}{
		{"linear stage", `"outcome":"complete"`, "unknown result field", session.ResultVersion, false, false},
		{"epic supervisor", `"outcome":"complete"`, "unknown result field", session.SupervisorResultVersion, false, false},
		{"graph automation", `"outcome":"complete"`, "outputs require a graph agent invocation", session.GraphResultVersion, true, false},
		{"graph check v2", `"outcome":"complete"`, "outputs require a graph agent invocation", session.GraphResultVersion, false, false},
		{"graph check v3", `"outcome":"complete"`, "outputs require a graph agent invocation", session.WaitResultVersion, false, false},
		{"blocked v2", `"outcome":"blocked","next_step":"Grant access"`, "outputs require a complete graph result", session.GraphResultVersion, false, true},
		{"blocked v3", `"outcome":"blocked","next_step":"Grant access"`, "outputs require a complete graph result", session.WaitResultVersion, false, true},
		{"waiting v3", `"outcome":"waiting","next_step":"Resume checks","wait":{"kind":"timer","until":"2099-01-01T00:00:00Z"}`, "outputs require a complete graph result", session.WaitResultVersion, false, true},
	} {
		for _, fixture := range []struct{ name, raw string }{
			{"singleton outputs", outputsBoth},
			{"list outputs", `{` + outputLists + `}`},
		} {
			t.Run(tt.name+"/"+fixture.name, func(t *testing.T) {
				inv := waitInvocation(t)
				inv.Version, inv.AllowOutputs = tt.version, tt.allowOutputs
				if tt.automation {
					inv.TicketID, inv.Stage, inv.AutomationID, inv.RunNumber = "", "", "auto-test", 7
				}
				env := inv.Env()
				payload := `{` + tt.fields + `,"summary":"Review","outputs":` + fixture.raw + `}`
				var out bytes.Buffer
				err := ReportResult(inv.SubjectID(), "", strings.NewReader(payload), &out, func(k string) string { return env[k] })
				require.ErrorContains(t, err, tt.message)
				assert.Empty(t, out.String())
				assert.NoFileExists(t, inv.ResultPath)
			})
		}
	}
}

func TestReportLegacyResultRejectsVerdict(t *testing.T) {
	for _, flag := range []bool{false, true} {
		t.Run(map[bool]string{false: "JSON", true: "flag"}[flag], func(t *testing.T) {
			inv := session.Invocation{Version: session.ResultVersion, ID: "inv-1", TicketID: "kon-test", Stage: "review",
				ResultPath: filepath.Join(t.TempDir(), "result.json")}
			env := inv.Env()
			payload := `{"outcome":"complete","summary":"Done","verdict":"approve"}`
			var flags []string
			if flag {
				payload = `{"outcome":"complete","summary":"Done"}`
				flags = []string{"approve"}
			}
			var out bytes.Buffer
			err := ReportResult(inv.TicketID, "", strings.NewReader(payload), &out, func(k string) string { return env[k] }, flags...)
			require.Error(t, err)
			assert.Empty(t, out.String())
			assert.NoFileExists(t, inv.ResultPath)
		})
	}
}
