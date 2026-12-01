package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func readClaudeSettings(p RunnerParams) ([]byte, error) {
	i := slices.Index(p.Args, "--settings")
	if i < 0 || i+1 >= len(p.Args) {
		return nil, fmt.Errorf("Claude launch has no settings file")
	}
	return os.ReadFile(p.Args[i+1])
}

func requireClaudeHookChannels(t *testing.T, data []byte, p RunnerParams, compact bool) {
	t.Helper()
	var settings struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		}
	}
	require.NoError(t, json.Unmarshal(data, &settings))
	require.True(t, p.Interactive)
	require.Regexp(t, `^kontora-[A-Z2-7]+-idle$`, p.IdleChannel)
	for name, matcher := range map[string]string{"Stop": "", "Notification": "idle_prompt"} {
		require.Len(t, settings.Hooks[name], 1)
		entry := settings.Hooks[name][0]
		require.Equal(t, matcher, entry.Matcher)
		require.Len(t, entry.Hooks, 1)
		require.Equal(t, "command", entry.Hooks[0].Type)
		require.Equal(t, "tmux wait-for -S "+p.IdleChannel, entry.Hooks[0].Command)
	}
	if compact {
		require.Regexp(t, `^kontora-[A-Z2-7]+-compact$`, p.CompactChannel)
		require.Len(t, settings.Hooks["PostCompact"], 1)
		hooks := settings.Hooks["PostCompact"][0].Hooks
		require.Len(t, hooks, 1)
		require.Equal(t, "tmux wait-for -S "+p.CompactChannel, hooks[0].Command)
	} else {
		require.Empty(t, p.CompactChannel)
		require.NotContains(t, settings.Hooks, "PostCompact")
	}
}

func TestClaudeHookSettingsRejectUnsafeChannels(t *testing.T) {
	for _, tc := range []struct{ idle, compact string }{
		{"", "compact"},
		{"a; b", ""},
		{"idle", "a$(b)"},
		{"-idle", ""},
		{"idle", "idle"},
	} {
		path, err := writeHooksSettings(tc.idle, tc.compact)
		require.Error(t, err)
		require.Empty(t, path)
	}
}
