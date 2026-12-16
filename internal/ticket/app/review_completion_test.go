package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestCompleteReviewStatusEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change bool
	}{
		{name: "unchanged"},
		{name: "changed before entering the mutation", change: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "tst-review"
			repo := newMemRepo()
			repo.add(id, "---\nid: tst-review\nstatus: human_review\nfinal_summary: Reviewed result\nlast_error: Previous attempt\n---\n# Review\n")
			runtime := &spyRuntime{}
			svc := New(Static(testCfg()), repo, runtime)
			reviewed := repo.tickets[id].Ticket
			revision, err := ReviewRevision(reviewed)
			require.NoError(t, err)
			require.NotEmpty(t, revision)
			if tc.change {
				repo.beforeMutation = func() {
					require.NoError(t, reviewed.SetField("final_summary", "Revised result"))
				}
			}

			result, err := svc.CompleteReview(id, revision, nil)
			stored := repo.tickets[id].Ticket
			if tc.change {
				require.ErrorIs(t, err, ErrInvalidState)
				require.Empty(t, repo.saved)
				require.Equal(t, &spyRuntime{}, runtime)
				require.Equal(t, ticket.StatusHumanReview, stored.Status)
				require.Equal(t, "Revised result", stored.FinalSummary)
				return
			}
			require.NoError(t, err)
			require.Equal(t, Result{ID: id, Status: string(ticket.StatusDone)}, result)
			require.NotNil(t, stored.CompletedAt)
			require.Empty(t, stored.LastError)
			require.Equal(t, "Reviewed result", stored.FinalSummary)
			require.Equal(t, []string{id}, repo.saved)
			require.Equal(t, &spyRuntime{reconciled: []string{id}, updated: []string{id}}, runtime)
		})
	}
}
