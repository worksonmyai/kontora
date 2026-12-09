package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBotConfigReferences(t *testing.T) {
	base := `default_agent: pi
agents:
  pi: {binary: pi}
  shell: {binary: sh}
projects:
  repo: {path: /tmp/bot-config-example}
`
	for _, tc := range []struct{ name, extra, wantErr string }{
		{"old board", "", ""},
		{"configured bot", "bots: {scout: {name: Scout, agent: pi, project: repo}}", ""},
		{"invalid id", "bots: {Scout: {name: Scout, agent: pi}}", "invalid ID"},
		{"unknown agent", "bots: {scout: {name: Scout, agent: missing}}", "configured Claude or Pi"},
		{"unsupported agent", "bots: {scout: {name: Scout, agent: shell}}", "configured Claude or Pi"},
		{"unknown project", "bots: {scout: {name: Scout, agent: pi, project: missing}}", "unknown project"},
		{"unknown automation bot", "automations: {report: {bot_id: missing}}", "unknown bot"},
		{"unattached grant", "automations: {report: {unattended: true}}", "requires bot_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tc.extra + "\n"))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.extra == "" {
				require.Empty(t, cfg.Bots)
			} else {
				require.Equal(t, BotProfile{Name: "Scout", Project: "repo", Agent: "pi"}, cfg.Bots["scout"])
			}
		})
	}
}
