package daemon

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestBugHuntO2ThemeChangesOnlyLocalBytes(t *testing.T) {
	const rest = "\nagents:\n  claude:\n    binary: claude\n\n# Keep this break.\nstages:\n  build:\n    prompt: |\n      Keep this indentation.\n"
	for _, tc := range []struct{ name, before, after string }{
		{"quoted", "web:\n  theme: 'light'  # keep inline\n  enabled: false\n" + rest, "web:\n  theme: 'dark'  # keep inline\n  enabled: false\n" + rest},
		{"flow scalar", "web: {token: 'tést', theme: \"light\"}\n" + rest, "web: {token: 'tést', theme: \"dark\"}\n" + rest},
		{"insert block", "web: # keep header\n\n    # keep field comment\n    enabled: false\n    # keep footer\n" + rest, "web: # keep header\n    theme: dark\n\n    # keep field comment\n    enabled: false\n    # keep footer\n" + rest},
		{"empty block", "web: # keep header\n" + rest, "web: # keep header\n  theme: dark\n" + rest},
		{"absent web", rest, rest + "web:\n  theme: dark\n"},
		{"crlf", strings.ReplaceAll(rest+"web:\n  enabled: false\n", "\n", "\r\n"), strings.ReplaceAll(rest+"web:\n  theme: dark\n  enabled: false\n", "\n", "\r\n")},
		{"no final newline", rest + "web:\n  theme: system", rest + "web:\n  theme: dark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after, err := themeYAML([]byte(tc.before), "dark")
			require.NoError(t, err)
			assert.Equal(t, tc.after, string(after))
			beforeCfg, err := config.LoadReader(strings.NewReader(tc.before))
			require.NoError(t, err)
			afterCfg, err := config.LoadReader(strings.NewReader(string(after)))
			require.NoError(t, err)
			beforeCfg.Web.Theme = "dark"
			assert.Equal(t, beforeCfg, afterCfg)
		})
	}
}

func TestBugHuntO2ThemeComplexLayoutFallback(t *testing.T) {
	for _, input := range []string{
		"web: {enabled: false}\nagents: {claude: {binary: claude}}\n",
		"---\n# keep this comment\nagents: {claude: {binary: claude}}\n...\n",
	} {
		after, err := themeYAML([]byte(input), "dark")
		require.NoError(t, err)
		beforeCfg, err := config.LoadReader(strings.NewReader(input))
		require.NoError(t, err)
		afterCfg, err := config.LoadReader(strings.NewReader(string(after)))
		require.NoError(t, err)
		beforeCfg.Web.Theme = "dark"
		assert.Equal(t, beforeCfg, afterCfg)
	}
}
