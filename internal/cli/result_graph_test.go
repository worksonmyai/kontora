package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	outputsBoth   = `{"commit":` + outputCommit + `,"pull_request":` + outputPR + `}`
)

func TestReportGraphResultOutputs(t *testing.T) {
	for _, version := range []int{session.GraphResultVersion, session.WaitResultVersion} {
		for _, tt := range []struct{ name, outputs string }{
			{"omitted", ""},
			{"commit only", `,"outputs":{"commit":` + outputCommit + `}`},
			{"pull request only", `,"outputs":{"pull_request":` + outputPR + `}`},
			{"both", `,"outputs":` + outputsBoth},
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
	const published = envelope + `,"outputs":` + outputsBoth + `}`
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
			for _, tt := range []struct{ name, payload string }{
				{"changed commit", strings.Replace(published, `Ship \"typed\" output 雪`, "Different subject", 1)},
				{"changed pull request", strings.Replace(published, "/pull/42", "/pull/43", 1)},
				{"omitted outputs", envelope + `}`},
			} {
				t.Run(tt.name, func(t *testing.T) {
					out.Reset()
					err := ReportResult(inv.TicketID, "", strings.NewReader(tt.payload), &out, getenv)
					require.ErrorContains(t, err, "conflicting result already published")
					assert.Empty(t, out.String())
					after, err := os.ReadFile(inv.ResultPath)
					require.NoError(t, err)
					assert.Equal(t, before, after)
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
			{"empty", `{}`, "outputs requires commit or pull_request"},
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

func TestReportResultRejectsOutputsOutsideCompleteGraphTicket(t *testing.T) {
	for _, tt := range []struct {
		name, fields, message string
		version               int
		automation            bool
	}{
		{"legacy", `"outcome":"complete"`, "unknown result field", session.ResultVersion, false},
		{"supervisor", `"outcome":"complete"`, "unknown result field", session.SupervisorResultVersion, false},
		{"graph automation", `"outcome":"complete"`, "outputs require a graph agent invocation", session.GraphResultVersion, true},
		{"graph check", `"outcome":"complete"`, "outputs require a graph agent invocation", session.GraphResultVersion, false},
		{"blocked v2", `"outcome":"blocked","next_step":"Grant access"`, "outputs require a complete graph result", session.GraphResultVersion, false},
		{"blocked v3", `"outcome":"blocked","next_step":"Grant access"`, "outputs require a complete graph result", session.WaitResultVersion, false},
		{"waiting v3", `"outcome":"waiting","next_step":"Resume checks","wait":{"kind":"timer","until":"2099-01-01T00:00:00Z"}`, "outputs require a complete graph result", session.WaitResultVersion, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inv := waitInvocation(t)
			inv.Version = tt.version
			if tt.automation {
				inv.TicketID, inv.Stage, inv.AutomationID, inv.RunNumber = "", "", "auto-test", 7
			}
			env := inv.Env()
			payload := `{` + tt.fields + `,"summary":"Review","outputs":` + outputsBoth + `}`
			var out bytes.Buffer
			err := ReportResult(inv.SubjectID(), "", strings.NewReader(payload), &out, func(k string) string { return env[k] })
			require.ErrorContains(t, err, tt.message)
			assert.Empty(t, out.String())
			assert.NoFileExists(t, inv.ResultPath)
		})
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
