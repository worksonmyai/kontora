package assistant

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestDashboardTicketCommandAuthority(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    Decision
		auto    Verdict
	}{
		{"ticket sources", DecisionRead, VerdictAllow},
		{"ticket lookup --scope all title", DecisionRead, VerdictAllow},
		{"ticket detail --source team same", DecisionRead, VerdictAllow},
		{"ticket claim --source team --revision reviewed same", DecisionUnknown, VerdictPark},
		{"ticket archive --source primary same", DecisionUnknown, VerdictPark},
		{"ticket restore --source primary same", DecisionUnknown, VerdictPark},
		{"ticket reparent --source primary same epic-a", DecisionUnknown, VerdictPark},
		{"ticket unparent --source primary --expected-parent epic-a same", DecisionUnknown, VerdictPark},
		{"ticket detail --source team same --url http://127.0.0.1:1234", DecisionConnectionOverride, VerdictDeny},
	} {
		t.Run(tc.command, func(t *testing.T) {
			effect := Classify("Bash", map[string]any{"command": "kontora " + tc.command})
			require.Equal(t, tc.want, effect)
			require.Equal(t, tc.auto, Resolve(config.AutonomyAuto, effect))
			if tc.want == DecisionUnknown {
				require.Equal(t, VerdictDeny, Resolve(config.AutonomyRead, effect))
			}
		})
	}
}
