package fixture_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/fixture"
)

func TestFixtureApplicationSteps(t *testing.T) {
	const job = `{"method":"job","id":"scan","input":{"args":{},"attempt":2,"checkpoint":{"index":1}},
		"expect":[{"op":"http.request","request":{"provider":"builds","path":"/status","method":"GET","headers":{},"body":""},"error":"network timeout"}],
		"result":{"checkpoint":{"index":2},"progress":"Two checked"}}`
	const view = `{"method":"view","input":{"tickets":[{"id":"demo-1"}],"page":{"query":{"sort":"created_at"},"snapshot":"abc","total":1}},
		"result":{"components":[{"type":"diff","lines":[{"kind":"add","text":"ok"}]}]}}`
	const grants = `["jobs.run","provider.http:builds","tickets.read"]`
	for _, tc := range []struct{ name, permissions, step, want string }{
		{"resume", grants, job, ""},
		{"complete", grants, `{"method":"job","input":{"args":{},"attempt":1},"result":{"result":"Done"}}`, ""},
		{"no job grant", `[]`, job, "jobs.run"},
		{"unbound", `["jobs.run"]`, job, "granted providers"},
		{"provider write", grants, strings.Replace(job, "GET", "POST", 1), "GET or HEAD"},
		{"bad attempt", grants, strings.Replace(job, `"attempt":2`, `"attempt":0`, 1), "positive attempt"},
		{"bad checkpoint", grants, strings.Replace(job, `{"index":1}`, `[]`, 1), "checkpoint"},
		{"both outcomes", grants, strings.Replace(job, `"progress"`, `"result"`, 1), "exactly one"},
		{"neither outcome", grants, strings.Replace(job, `"checkpoint":{"index":2},`, "", 1), "exactly one"},
		{"unsafe progress", grants, strings.Replace(job, `Two checked`, `<div>`, 1), "plain text"},
		{"page", grants, view, ""},
		{"no tickets grant", `[]`, view, "tickets.read"},
		{"bad sort", grants, strings.Replace(view, "created_at", "assignee", 1), "sort"},
		{"missing query", grants, strings.Replace(view, `"query":{"sort":"created_at"},`, "", 1), "query"},
		{"empty snapshot", grants, strings.Replace(view, `"abc"`, `""`, 1), "snapshot"},
		{"short total", grants, strings.Replace(view, `"total":1`, `"total":0`, 1), "total"},
		{"unknown diff field", grants, strings.Replace(view, `"kind"`, `"html"`, 1), "view response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq, err := fixture.ParseSequence("application", []byte(`{"version":2,"grants":`+tc.permissions+`,"steps":[`+tc.step+`]}`))
			require.NoError(t, err)
			err = seq.Begin(seq.Steps[0])
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}
