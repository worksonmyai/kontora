package automation

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAllocationDispositionSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		name               string
		decision           func(uint64) Admission
		oldPhase, newPhase string
	}{
		{"skip", func(uint64) Admission { return Admission{SkipReason: "overlap"} }, "queued", "terminal"},
		{"supersede", func(n uint64) Admission { return Admission{Supersede: []uint64{n}} }, "terminal", "queued"},
		{"stop queued", func(n uint64) Admission { return Admission{StopQueued: []uint64{n}} }, "stopping", "queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, now := openTestStore(t)
			first, _, err := s.Allocate(id, "manual", "first", time.Time{}, time.Time{}, now)
			require.NoError(t, err)
			second, _, err := s.Allocate(id, "manual", "second", time.Time{}, time.Time{}, now.Add(time.Second), tc.decision(first.N))
			require.NoError(t, err)
			require.Equal(t, tc.newPhase, second.Phase)
			root, scope := filepath.Dir(s.dir), s.state.Scope
			require.NoError(t, s.Close())
			reopened, err := Open(root, scope)
			require.NoError(t, err)
			defer func() { require.NoError(t, reopened.Close()) }()
			old, err := reopened.GetRun(id, first.N)
			require.NoError(t, err)
			require.Equal(t, tc.oldPhase, old.Phase)
			replay, found, err := reopened.Allocate(id, "manual", "second", time.Time{}, time.Time{}, now.Add(time.Minute))
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, tc.newPhase, replay.Phase)
			if tc.newPhase == "terminal" {
				require.Equal(t, "skipped", replay.Outcome)
			}
			if tc.oldPhase == "stopping" {
				require.Equal(t, "replaced by a newer run", old.StopReason)
			}
		})
	}
}

func TestSkippedBotRunDoesNotPrepare(t *testing.T) {
	s, id, now := openTestStore(t)
	spec := testSpec()
	spec.BotID = "review"
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	row, err := s.Get(id)
	require.NoError(t, err)
	run, replay, err := s.AllocateWithOptions(id, "manual", "skip", time.Time{}, time.Time{}, now, AllocationOptions{
		Decide: func(string, []Run) Admission { return Admission{SkipReason: "overlap"} },
		Prepare: func(Run) (PreparedRun, error) {
			t.Fatal("skipped run must not freeze bot context or launch artifacts")
			return PreparedRun{}, nil
		},
	})
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, "terminal", run.Phase)
	require.Equal(t, "skipped", run.Outcome)
	require.Equal(t, "overlap", run.Result)
	require.Equal(t, row.Revision, run.DefinitionRevision)
	require.Nil(t, run.Bot)
}

func TestAllocateDecidingSerializesPromotion(t *testing.T) {
	for _, promoteFirst := range []bool{false, true} {
		name := "replace before promotion"
		if promoteFirst {
			name = "promote before replacement"
		}
		t.Run(name, func(t *testing.T) {
			s, id, now := openTestStore(t)
			first, _, err := s.Allocate(id, "manual", "first", time.Time{}, time.Time{}, now)
			require.NoError(t, err)
			promote := func() error {
				_, err := s.UpdateRun(id, first.N, func(r *Run) error {
					if r.Phase != "queued" {
						return ErrConflict
					}
					r.Phase, r.StartedAt = "preparing", now
					return nil
				})
				return err
			}
			if promoteFirst {
				require.NoError(t, promote())
			}
			promotion := make(chan error, 1)
			second, replay, err := s.AllocateDeciding(id, "event", "event:replace", time.Time{}, time.Time{}, now, nil, func(_ string, unfinished []Run) Admission {
				if !promoteFirst {
					attempted := make(chan struct{})
					go func() {
						close(attempted)
						promotion <- promote()
					}()
					<-attempted
				}
				if unfinished[0].Phase == "queued" {
					return Admission{StopQueued: []uint64{unfinished[0].N}}
				}
				return Admission{}
			})
			require.NoError(t, err)
			require.False(t, replay)
			previous, err := s.GetRun(id, first.N)
			require.NoError(t, err)
			if promoteFirst {
				require.Equal(t, "preparing", previous.Phase)
			} else {
				require.ErrorIs(t, <-promotion, ErrConflict)
				require.Equal(t, "stopping", previous.Phase)
			}
			replayed, found, err := s.AllocateDeciding(id, "event", "event:replace", time.Time{}, time.Time{}, now, nil, func(string, []Run) Admission {
				t.Fatal("receipt replay should not recompute overlap")
				return Admission{}
			})
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, second, replayed)
		})
	}
}

func TestAutomationIDNamespace(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"aut-1234", false},
		{"aut-0123456789abcdef0123456789abcdef", true},
		{"aut-0123456789ABCDEF0123456789ABCDEF", false},
		{"kon-0123456789abcdef0123456789abcdef", false},
	} {
		t.Run(tc.id, func(t *testing.T) { require.Equal(t, tc.want, IsID(tc.id)) })
	}
}
