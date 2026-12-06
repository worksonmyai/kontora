package prompt

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAutomationPromptContextsAndFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("notes"), 0600))
	data := AutomationData{
		Automation: AutomationContext{ID: "aut-one", Key: "report", Name: "Report", Path: "~/repo"},
		Run:        AutomationRunContext{Number: 12, Branch: "auto/report-12", Date: "2024-01-02"},
		LastRun:    AutomationRunContext{StartedAt: time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC), Result: "done"},
	}
	result, err := RenderAutomation(`{{ .Automation.Name }} {{ .Automation.Path }} #{{ .Run.Number }} {{ .Run.Branch }} {{ .Run.Date }} {{ .LastRun.StartedAt.Format "2006-01-02" }} {{ .LastRun.Result }} {{ file "notes.txt" }}`, data, dir)
	require.NoError(t, err)
	require.Equal(t, "Report ~/repo #12 auto/report-12 2024-01-02 2024-01-01 done notes", result)
}

func TestAutomationPromptRunInput(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, raw, template, want string }{
		{"object", `{"job":{"id":9007199254740993},"items":["one","two"]}`, `{{ .Run.Input.job.id }} {{ index .Run.Input.items 1 }} {{ .Run.InputJSON }}`, `9007199254740993 two {"job":{"id":9007199254740993},"items":["one","two"]}`},
		{"array", `["done",true]`, `{{ index .Run.Input 0 }} {{ index .Run.Input 1 }}`, `done true`},
		{"quoted number comparison", `{"retries":2}`, `{{ if eq .Run.Input.retries "2" }}match{{ end }}`, `match`},
		{"null", `null`, `{{ with .Run.Input }}unexpected{{ else }}null{{ end }} {{ .Run.InputJSON }}`, `null null`},
		{"absent", ``, `{{ if .Run.Input }}unexpected{{ else }}no input{{ end }}{{ .Run.InputJSON }}`, `no input`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := AutomationData{Run: AutomationRunContext{InputJSON: tc.raw}}
			got, err := RenderAutomation(tc.template, data, dir)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	data := AutomationData{LastRun: AutomationRunContext{InputJSON: `{"to":"done"}`}}
	got, err := RenderAutomation(`{{ .LastRun.Input.to }} {{ .LastRun.InputJSON }}`, data, dir)
	require.NoError(t, err)
	require.Equal(t, `done {"to":"done"}`, got)
	data.Run.InputJSON = `{} true`
	_, err = RenderAutomation(`{{ .Run.Input }}`, data, dir)
	require.ErrorContains(t, err, "automation run: invalid input JSON")
}

func TestCompileAutomationDoesNotExecute(t *testing.T) {
	for _, text := range []string{`{{ file "/does/not/exist" }}`, `{{ .LastRun.StartedAt.Format "2006" }}`, `{{ index (slice "x" 20) 0 }}`} {
		_, err := CompileAutomation(text)
		require.NoError(t, err)
	}
	_, err := CompileAutomation(`{{ if }}`)
	require.Error(t, err)
	_, err = CompileAutomation(`{{ plannotatorReview }}`)
	require.Error(t, err)
	_, err = RenderAutomation(`{{ file "missing" }}`, AutomationData{}, t.TempDir())
	require.ErrorContains(t, err, `file "missing"`)
	_, err = RenderAutomation(`{{ .Ticket.ID }}`, AutomationData{}, t.TempDir())
	require.Error(t, err)
	rendered, err := RenderAutomation(`{{ if .LastRun.StartedAt.IsZero }}first run{{ end }}`, AutomationData{}, t.TempDir())
	require.NoError(t, err)
	require.Equal(t, "first run", rendered)
}
