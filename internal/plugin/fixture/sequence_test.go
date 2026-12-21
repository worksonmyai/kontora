package fixture_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/fixture"
)

func TestFixtureSequenceValidation(t *testing.T) {
	for _, tc := range []struct{ name, fields, want string }{
		{"empty", `"steps":[]`, "1 to 256 steps"},
		{"unsupported grant", `"grants":["everything"],"steps":[{}]`, "unsupported"},
		{"duplicate grants", `"grants":["state.read","state.read"],"steps":[{}]`, "duplicate"},
		{"unknown field", `"steps":[{"method":"doctor","results":{}}]`, "unknown"},
		{"duplicate step field", `"steps":[{"method":"doctor","method":"probe"}]`, "duplicate"},
		{"backward", `"steps":[{"advance":"-1s"}]`, "nonnegative"},
		{"bad time", `"clock":"tomorrow","steps":[{}]`, "clock"},
		{"conflicting outcomes", `"steps":[{"result":null,"error":{"contains":"failed"}}]`, "both result and error"},
		{"empty error", `"steps":[{"error":{}}]`, "nonempty contains"},
		{"bad transcript", `"steps":[{"expect":null}]`, "expect must be an array"},
		{"tool host call", `"steps":[{"method":"tool","expect":[{"op":"tickets.get","request":{"id":"a"},"result":{}}]}]`, "cannot expect host calls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq, err := fixture.LoadSequence(writeFixture(t, `{"version":2,`+tc.fields+`}`))
			if err == nil {
				err = seq.Begin(seq.Steps[0])
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}
