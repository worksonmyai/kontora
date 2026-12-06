package config

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bugHuntConfigBase = "agents: {claude: {binary: claude}}\n"

func TestBugHuntF1AssistantWorkdirOverrides(t *testing.T) {
	t.Setenv(TicketsDirEnvVar, "/env-board")
	t.Setenv(LegacyTicketsDirEnvVar, "/legacy-board")
	for _, tc := range []struct{ name, field, wantFile, wantEnv, wantFlag, wantPinned string }{
		{"omitted", "", "/file-board", "/env-board", "/flag-board", "/frozen-board "},
		{"explicit", "assistant: {workdir: ~/assistant}\n", "~/assistant", "~/assistant", "~/assistant", "~/assistant"},
		{"explicit same as board", "assistant: {workdir: /file-board}\n", "/file-board", "/file-board", "/file-board", "/file-board"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(bugHuntConfigBase + "tickets_dir: /file-board\n" + tc.field))
			require.NoError(t, err)
			assert.Equal(t, tc.wantFile, cfg.Assistant.Workdir)
			assert.Equal(t, TicketsDirEnvVar, cfg.ApplyEnvOverrides())
			assert.Equal(t, tc.wantEnv, cfg.Assistant.Workdir)
			cfg.SetTicketsDir(" /flag-board ")
			assert.Equal(t, tc.wantFlag, cfg.Assistant.Workdir)
			cfg.SetTicketsDir("")
			assert.Equal(t, tc.wantFlag, cfg.Assistant.Workdir)
			cfg.SetEffectiveTicketsDir("/frozen-board ")
			assert.Equal(t, tc.wantPinned, cfg.Assistant.Workdir)
		})
	}
}

func TestBugHuntF2ConnectionValidationParity(t *testing.T) {
	for _, tc := range []struct {
		name, web, field string
		port             int
	}{
		{"default port", "web: {port: 0}\n", "", 8080},
		{"max port", "web: {port: 65535, token: local-token}\n", "", 65535},
		{"negative port", "web: {port: -1}\n", "web.port", 0},
		{"oversized port", "web: {port: 65536}\n", "web.port", 0},
		{"multiline token", "web:\n  token: |-\n    copied\n    from file\n", "web.token", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := bugHuntConfigBase + tc.web
			full, fullErr := LoadReader(strings.NewReader(input))
			conn, connErr := ReadDaemonConnection(strings.NewReader(input))
			if tc.field != "" {
				require.ErrorContains(t, fullErr, tc.field)
				assert.EqualError(t, connErr, fullErr.Error())
				return
			}
			require.NoError(t, fullErr)
			require.NoError(t, connErr)
			assert.Equal(t, tc.port, full.Web.Port)
			assert.Equal(t, full.Web.Port, conn.Web.Port)
			assert.Equal(t, full.Web.Token, conn.Web.Token)
		})
	}
}

func TestBugHuntF3ConfigAuthorByline(t *testing.T) {
	for _, author := range []string{"Ops · Team", "**Ops**", "Ops\nTeam", "Ops\rTeam"} {
		_, err := LoadReader(strings.NewReader(bugHuntConfigBase + fmt.Sprintf("author: %q\n", author)))
		require.ErrorContains(t, err, "author must not contain")
	}
	cfg, err := LoadReader(strings.NewReader(bugHuntConfigBase + "author: Ops Team\n"))
	require.NoError(t, err)
	assert.Equal(t, "Ops Team", cfg.Author)
}

func TestBugHuntF4ReservedStatuses(t *testing.T) {
	for _, status := range []string{"pause", "waiting"} {
		_, err := LoadReader(strings.NewReader(bugHuntConfigBase + "statuses: [" + status + "]\n"))
		require.ErrorContains(t, err, fmt.Sprintf("custom status %q", status))
		assert.ErrorContains(t, err, "reserved")
	}
	_, err := LoadReader(strings.NewReader(bugHuntConfigBase + `
notifications: {default_statuses: [waiting]}
statuses: [waiting_for_qa]
stages: {build: {prompt: Build}}
pipelines:
  main:
    - {stage: build, agent: claude, running_status: waiting_for_qa, on_success: done, on_failure: pause}
`))
	require.NoError(t, err)
}

func TestBugHuntF5Timeouts(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"stages: {build: {timeout: -30m}}\n", `stage "build": timeout`},
		{"plannotator: {timeout: -1s}\n", "plannotator.timeout"},
	} {
		_, err := LoadReader(strings.NewReader(bugHuntConfigBase + tc.yaml))
		require.ErrorContains(t, err, tc.want)
		assert.ErrorContains(t, err, "must not be negative")
	}
	cfg, err := LoadReader(strings.NewReader(bugHuntConfigBase + "stages: {build: {timeout: 0s}}\nplannotator: {timeout: 0s}\n"))
	require.NoError(t, err)
	assert.Zero(t, cfg.Stages["build"].Timeout.Duration)
	assert.Equal(t, 30*time.Minute, cfg.Plannotator.Timeout.Duration)
}

func TestBugHuntF6ReservedStageKeys(t *testing.T) {
	for _, name := range []string{"default", "annotation", "review-annotation"} {
		_, err := LoadReader(strings.NewReader(bugHuntConfigBase + "stages: {" + name + ": {prompt: Review}}\n"))
		require.ErrorContains(t, err, fmt.Sprintf("stage %q: name is reserved", name))
	}
	cfg, err := LoadReader(strings.NewReader(bugHuntConfigBase + `
stages: {rework: {prompt: Rework}}
pipelines:
  main:
    - {stage: rework, agent: claude, on_success: done, on_failure: pause}
`))
	require.NoError(t, err)
	assert.False(t, cfg.ReworkIsBuiltin)
	assert.Equal(t, "Rework", cfg.Stages[ReworkStageName].Prompt)
}
