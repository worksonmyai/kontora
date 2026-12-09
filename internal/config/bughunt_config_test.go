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
		token            WebTokenSource
	}{
		{"default port", "web: {port: 0}\n", "", 8080, WebTokenSource{}},
		{"max port", "web: {port: 65535, token: local-token}\n", "", 65535, WebTokenSource{Literal: "local-token"}},
		{"negative port", "web: {port: -1}\n", "web.port", 0, WebTokenSource{}},
		{"oversized port", "web: {port: 65536}\n", "web.port", 0, WebTokenSource{}},
		{"multiline token", "web:\n  token: |-\n    copied\n    from file\n", "web.token", 0, WebTokenSource{}},
		{"legacy scalar coercion", "web: {token: 123}", "", 8080, WebTokenSource{Literal: "123"}},
		{"legacy merge-tagged scalar", "web: {token: !!merge <<}", "", 8080, WebTokenSource{Literal: "<<"}},
		{"legacy null token", "web: {token: null}", "", 8080, WebTokenSource{}},
		{"absolute file", "web: {token: {file: /daemon/secrets/token}}", "", 8080, WebTokenSource{File: "/daemon/secrets/token"}},
		{"home file", "web: {token: {file: ~/.config/token}}", "", 8080, WebTokenSource{File: "~/.config/token"}},
		{"alias to file", "web: {<<: {token: &token {file: /a}}, token: *token}", "", 8080, WebTokenSource{File: "/a"}},
		{"root and web merges", "<<: {web: {<<: [{token: {file: /first}}, {token: {file: /second}}]}}", "", 8080, WebTokenSource{File: "/first"}},
		{"plain non-specific merge", "! <<: {web: {! <<: {token: {file: /active}}}}", "", 8080, WebTokenSource{File: "/active"}},
		{"binary web key", "!!binary d2Vi: {token: {file: /active}}", "", 8080, WebTokenSource{File: "/active"}},
		{"binary token key overrides merged literal", "web: {<<: {token: stale}, !!binary dG9rZW4=: {file: /active}}", "", 8080, WebTokenSource{File: "/active"}},
		{"aliased binary token key", "environment: {TOKEN: &token !!binary dG9rZW4=}\nweb: {? *token : {file: /active}}", "", 8080, WebTokenSource{File: "/active"}},
		{"malformed reference under binary key", "web: {!!binary dG9rZW4=: {file: relative}}", "web.token", 0, WebTokenSource{}},
		{"explicit source wins", "web: {<<: {token: !!null {file: /ignored}}, token: {file: /active}}", "", 8080, WebTokenSource{File: "/active"}},
		{"explicit null wins", "web: {<<: {token: {file: /ignored}}, token: null}", "", 8080, WebTokenSource{}},
		{"empty mapping", "web: {token: {}}", "web.token", 0, WebTokenSource{}},
		{"unknown key", "web: {token: {from: /file}}", "web.token", 0, WebTokenSource{}},
		{"extra key", "web: {token: {file: /file, other: /other}}", "web.token", 0, WebTokenSource{}},
		{"duplicate key", "web: {token: {file: /file, file: /other}}", "web.token", 0, WebTokenSource{}},
		{"inner merge", "web: {token: {<<: {file: /file}}}", "web.token", 0, WebTokenSource{}},
		{"sequence", "web: {token: [{file: /file}]}", "web.token", 0, WebTokenSource{}},
		{"relative file", "web: {token: {file: ./file}}", "web.token", 0, WebTokenSource{}},
		{"blank file", "web: {token: {file: ' '}}", "web.token", 0, WebTokenSource{}},
		{"null file", "web: {token: {file: null}}", "web.token", 0, WebTokenSource{}},
		{"non-string file", "web: {token: {file: 123}}", "web.token", 0, WebTokenSource{}},
		{"null-tagged mapping", "web: {token: !!null {file: /file}}", "web.token", 0, WebTokenSource{}},
		{"alias to null-tagged mapping", "web: {<<: {token: &token !!null {file: /file}}, token: *token}", "web.token", 0, WebTokenSource{}},
		{"merged null-tagged mapping", "<<: {web: {<<: {token: !!null {file: /file}}}}", "web.token", 0, WebTokenSource{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := bugHuntConfigBase + tc.web
			full, fullErr := LoadReader(strings.NewReader(input))
			conn, connErr := ReadDaemonConnection(strings.NewReader(input))
			if tc.field != "" {
				require.ErrorContains(t, fullErr, tc.field)
				require.ErrorContains(t, connErr, tc.field)
				return
			}
			require.NoError(t, fullErr)
			require.NoError(t, connErr)
			assert.Equal(t, tc.port, full.Web.Port)
			assert.Equal(t, full.Web.Port, conn.Web.Port)
			assert.Equal(t, tc.token, full.Web.Token)
			assert.Equal(t, tc.token, conn.Web.Token)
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
