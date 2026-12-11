package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// The fixture checks the CLI arguments and emits raw output without an OpenCode
// install or a provider. The JSON shapes come from the tagged run renderers:
// https://github.com/anomalyco/opencode/blob/v2.5.1/packages/cli/src/run/noninteractive.ts
// https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/cli/cmd/run.ts
func TestOpenCodeRunOutputAndExitStatus(t *testing.T) {
	dockerConfig, err := config.Load("../../docker/kontora/config.yaml")
	require.NoError(t, err)
	defaults := dockerConfig.Agents["opencode"]
	require.Equal(t, []string{"run", "--"}, defaults.Args)

	tests := []struct {
		name     string
		json     bool
		output   string
		exitCode int
	}{
		{
			name: "v2 formatted output after a retry",
			output: `! retrying (attempt 1): Rate limit reached for fixture-model
Updated the fixture.
`,
		},
		{
			name: "v2 JSON after a retry and background work",
			json: true,
			output: `{"type":"retry","timestamp":1,"sessionID":"ses_fixture","messageID":"msg_fixture","attempt":1,"nextRetryAt":2001,"error":{"type":"provider.rate-limit","message":"Rate limit reached for fixture-model"}}
{"type":"background_wait","timestamp":2,"sessionID":"ses_fixture","jobs":[{"id":"sh_fixture","kind":"shell","title":"Check fixture"}]}
{"type":"text","timestamp":3,"sessionID":"ses_fixture","part":{"id":"prt_fixture","sessionID":"ses_fixture","messageID":"msg_fixture","type":"text","text":"Updated the fixture.","time":{"start":2,"end":3}}}
`,
		},
		{
			name: "v2 terminal JSON error",
			json: true,
			output: `{"type":"error","timestamp":1,"sessionID":"ses_fixture","error":{"type":"unknown","message":"Fixture failed"}}
`,
			exitCode: 1,
		},
		{
			name: "v1 terminal JSON error",
			json: true,
			output: `{"type":"error","timestamp":1,"sessionID":"ses_fixture","error":{"name":"UnknownError","data":{"message":"Fixture failed"}}}
`,
			exitCode: 1,
		},
	}

	const script = `#!/bin/sh
[ "$1" = run ] || exit 90
shift
if [ "$FIXTURE_JSON" = true ]; then
    [ "$1" = --format ] && [ "$2" = json ] || exit 91
    shift 2
fi
[ "$#" -eq 2 ] && [ "$1" = -- ] || exit 92
case "$2" in
    '- Inspect the fixture for tst-opencode'*) ;;
    *) exit 93 ;;
esac
printf '%s' "$FIXTURE_OUTPUT"
exit "$FIXTURE_EXIT"
`

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			agent := defaults
			agent.Binary = filepath.Join(t.TempDir(), "opencode")
			require.NoError(t, os.WriteFile(agent.Binary, []byte(script), 0o700))
			if tc.json {
				agent.Args = slices.Insert(slices.Clone(agent.Args), 1, "--format", "json")
			}
			agent.Environment = map[string]string{
				"FIXTURE_JSON":   strconv.FormatBool(tc.json),
				"FIXTURE_OUTPUT": tc.output,
				"FIXTURE_EXIT":   strconv.Itoa(tc.exitCode),
			}
			h.cfg.Agents["agent1"] = agent
			h.cfg.Stages["step1"] = config.Stage{Prompt: "- Inspect the fixture for {{ .Ticket.ID }}"}
			d := h.newDaemon(h.cfg)

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			errCh := runDaemonReady(ctx, t, d)
			const id = "tst-opencode"
			h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
			wantStatus := ticket.StatusDone
			if tc.exitCode != 0 {
				wantStatus = ticket.StatusPaused
			}
			result := h.waitForStatus(id+".md", wantStatus, 5*time.Second)
			cancel()
			require.NoError(t, <-errCh)

			require.Len(t, result.History, 1)
			assert.Equal(t, tc.exitCode, result.History[0].ExitCode)
			assert.Empty(t, result.History[0].SessionRef)
			output, err := os.ReadFile(stageLogPath(h.cfg, id, "step1"))
			require.NoError(t, err)
			assert.Equal(t, tc.output, string(output))
			assert.NoFileExists(t, stageEventsPath(h.cfg, id, "step1", 0))
		})
	}
}
