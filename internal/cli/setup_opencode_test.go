package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestSetupOpenCodeConfig(t *testing.T) {
	m := initialSetupModel()
	m.agentChecked = map[string]bool{"opencode": true}
	m = updateSetup(m, "enter")
	cfg, err := config.LoadReader(strings.NewReader(buildConfigYAML(m.answers())))
	require.NoError(t, err)
	agent := cfg.Agents["opencode"]
	assert.Equal(t, "opencode", agent.Binary)
	assert.Equal(t, []string{"run", "--"}, agent.Args)
	assert.Empty(t, agent.FailurePatterns)
}
