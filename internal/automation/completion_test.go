package automation

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/event"
)

func TestCompletionCommitsWithSupersededRun(t *testing.T) {
	for _, tc := range []struct {
		fault, phase string
		want         []string
	}{
		{fault: "rename", phase: "queued"},
		{fault: "sync_dir", phase: "terminal", want: []string{"done"}},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			s, id, now := openTestStore(t)
			first, _, err := s.Allocate(id, "manual", "first", time.Time{}, time.Time{}, now)
			require.NoError(t, err)
			s.fault = func(stage string) error {
				if stage == tc.fault {
					return errors.New("disk fault")
				}
				return nil
			}
			var completion event.Event
			_, _, err = s.AllocateWithOptions(id, "manual", "replacement", time.Time{}, time.Time{}, now, AllocationOptions{
				Decide: func(string, []Run) Admission { return Admission{Supersede: []uint64{first.N}} },
				Completion: func(r Run) []event.Delivery {
					completion = event.Event{ID: "done", Kind: event.AutomationCompleted, At: r.CompletedAt,
						AutomationID: r.AutomationID, RunID: strconv.FormatUint(r.N, 10), InvocationID: r.InvocationID, RunOutcome: r.Outcome}
					return []event.Delivery{{Subscription: "audit/run", Identity: "v1", Event: completion}}
				},
			})
			require.ErrorIs(t, err, ErrUnavailable)
			_, err = s.CompletionCleared(completion)
			require.ErrorIs(t, err, ErrUnavailable)
			require.NoError(t, s.Close())
			reopened, err := Open(filepath.Dir(s.dir), s.state.Scope)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, reopened.Close()) })
			saved, err := reopened.GetRun(id, first.N)
			require.NoError(t, err)
			require.Equal(t, tc.phase, saved.Phase)
			cleared, err := reopened.CompletionCleared(completion)
			require.NoError(t, err)
			require.False(t, cleared)
			var got []string
			require.NoError(t, reopened.FlushCompletions(func(rows []event.Delivery) error {
				require.Len(t, rows, 1)
				require.Equal(t, first.InvocationID, rows[0].Event.InvocationID)
				got = append(got, rows[0].Event.ID)
				return nil
			}))
			require.Equal(t, tc.want, got)
			cleared, err = reopened.CompletionCleared(completion)
			require.NoError(t, err)
			require.Equal(t, tc.phase == "terminal", cleared)
			completion.InvocationID = "another-invocation"
			cleared, err = reopened.CompletionCleared(completion)
			require.NoError(t, err)
			require.False(t, cleared)
		})
	}
}
