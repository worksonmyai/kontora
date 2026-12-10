package session

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeSupervisorResult(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	tests := []struct {
		name, input string
		valid       bool
	}{
		{"yield question", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":"Q?","recommendation":"R"}}`, true},
		{"yield children", `{"outcome":"yield","summary":"s","next_step":"n","children":["kon-a","kon-b"]}`, true},
		{"yield both", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":"Q?"},"children":["kon-a"]}`, true},
		{"complete", `{"outcome":"complete","summary":"s","evidence":{"head":"` + head + `","verification":"make test","children":[{"id":"kon-a","commit":"abcdef1"},{"id":"kon-b","disposition":"no code"}]}}`, true},
		{"blocked", `{"outcome":"blocked","summary":"s","next_step":"n"}`, true},
		{"yield empty", `{"outcome":"yield","summary":"s","next_step":"n"}`, false},
		{"yield empty children", `{"outcome":"yield","summary":"s","next_step":"n","children":[]}`, false},
		{"yield without next step", `{"outcome":"yield","summary":"s","children":["kon-a"]}`, false},
		{"yield duplicate child", `{"outcome":"yield","summary":"s","next_step":"n","children":["kon-a","kon-a"]}`, false},
		{"yield unsafe child", `{"outcome":"yield","summary":"s","next_step":"n","children":["../x"]}`, false},
		{"yield blank question", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":" "}}`, false},
		{"question unknown field", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":"Q","id":"x"}}`, false},
		{"question duplicate field", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":"Q","text":"R"}}`, false},
		{"question null text", `{"outcome":"yield","summary":"s","next_step":"n","question":{"text":null}}`, false},
		{"complete without evidence", `{"outcome":"complete","summary":"s"}`, false},
		{"complete bad head", `{"outcome":"complete","summary":"s","evidence":{"head":"main","verification":"v","children":[]}}`, false},
		{"complete commit and disposition", `{"outcome":"complete","summary":"s","evidence":{"head":"` + head + `","verification":"v","children":[{"id":"kon-a","commit":"abcdef1","disposition":"x"}]}}`, false},
		{"complete neither", `{"outcome":"complete","summary":"s","evidence":{"head":"` + head + `","verification":"v","children":[{"id":"kon-a"}]}}`, false},
		{"complete missing children", `{"outcome":"complete","summary":"s","evidence":{"head":"` + head + `","verification":"v"}}`, false},
		{"complete with question", `{"outcome":"complete","summary":"s","question":{"text":"Q"},"evidence":{"head":"` + head + `","verification":"v","children":[]}}`, false},
		{"blocked with children", `{"outcome":"blocked","summary":"s","next_step":"n","children":["kon-a"]}`, false},
		{"verdict", `{"outcome":"blocked","summary":"s","next_step":"n","verdict":"x"}`, false},
		{"waiting", `{"outcome":"waiting","summary":"s","next_step":"n"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeResult([]byte(tt.input), SupervisorResultVersion)
			if !tt.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "result.json")
			_, err = PublishResult(path, got, SupervisorResultVersion)
			require.NoError(t, err)
			dup, err := PublishResult(path, got, SupervisorResultVersion)
			require.NoError(t, err)
			assert.True(t, dup)
			back, err := ReadResult(path, SupervisorResultVersion)
			require.NoError(t, err)
			assert.True(t, ResultsEqual(got, back))
		})
	}
	_, err := DecodeResult([]byte(`{"outcome":"yield","summary":"s","next_step":"n","children":["kon-a"]}`), ResultVersion)
	require.Error(t, err, "version 1 must not accept supervisor fields")
}

func TestSupervisorInvocationEnv(t *testing.T) {
	inv := Invocation{Version: SupervisorResultVersion, ID: "inv-1", TicketID: "epc-a", Stage: "default", ResultPath: filepath.Join(t.TempDir(), "r.json")}
	env := inv.Env()
	got, err := InvocationFromEnv(func(k string) string { return env[k] })
	require.NoError(t, err)
	assert.Equal(t, inv, got)
	require.NoError(t, ValidateInvocationResult(Result{Outcome: OutcomeYield, Summary: "s", NextStep: "n", Children: []string{"c"}}, got))
	env[ResultAutomationEnvVar], env[ResultRunNumberEnvVar], env[ResultTicketEnvVar], env[ResultStageEnvVar] = "auto", "1", "", ""
	_, err = InvocationFromEnv(func(k string) string { return env[k] })
	require.Error(t, err)
}
