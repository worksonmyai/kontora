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

func TestFixtureRecordGrants(t *testing.T) {
	const (
		get    = `{"op":"records.get","request":{"collection":"issues","id":"a"},`
		record = `{"id":"a","revision":"r","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","data":{}`
		ticket = `,"tickets":[{"id":"t","generation":"g","resolved":true}]`
		put    = `{"op":"records.put","request":{"collection":"issues","id":"a","request_id":"r","create":true,"data":{}`
	)
	for _, tc := range []struct{ name, grants, call, want string }{
		{"read", `"records.read:issues"`, get + `"result":` + record + `}}`, ""},
		{"error", `"records.read:issues"`, get + `"error":{"code":"not_found","message":"none"}}`, ""},
		{"other grants", `"state.read","tickets.read","records.write:issues"`, get + `"result":` + record + `}}`, "denied"},
		{"tickets", `"records.read:issues","tickets.read"`, get + `"result":` + record + ticket + `}}`, ""},
		{"hidden tickets", `"records.read:issues"`, get + `"result":` + record + ticket + `}}`, "only with tickets.read"},
		{"hidden page tickets", `"records.read:issues"`, `{"op":"records.query","request":{"collection":"issues"},"result":{"total":1,"revision":"c","records":[` + record + ticket + `}]}}`, "only with tickets.read"},
		{"write", `"records.write:issues"`, put + `},"result":{"id":"a","revision":"r"}}`, ""},
		{"write with read grant", `"records.read:issues"`, put + `},"result":{"id":"a","revision":"r"}}`, "denied"},
		{"link", `"records.write:issues"`, put + `,"link":[{"id":"t","source":"primary","revision":"v"}]},"result":{"id":"a","revision":"r"}}`, "denied"},
		{"secondary link", `"records.write:issues","tickets.read"`, put + `,"link":[{"id":"t","source":"team","revision":"v"}]},"result":{"id":"a","revision":"r"}}`, "primary source"},
		{"result shape", `"records.write:issues"`, put + `},"result":{"id":"a","revision":1}}`, "result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq, err := fixture.LoadSequence(writeFixture(t, `{"version":2,"grants":[`+tc.grants+`],"steps":[{"method":"doctor","expect":[`+tc.call+`]}]}`))
			require.NoError(t, err)
			err = seq.Begin(seq.Steps[0])
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}
