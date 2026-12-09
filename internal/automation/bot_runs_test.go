package automation

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestBotRunAdmissionFreezesContextPrivately(t *testing.T) {
	s, id, now := openTestStore(t)
	spec := testSpec()
	spec.BotID, spec.Unattended = "review", true
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	bot := BotContext{ID: "review", Name: "Reviewer", Brief: "private brief", MemoryRevision: 7, Memory: "private memory"}
	want := bot
	accepted, replay, err := s.AllocateWithOptions(id, "manual", "first", time.Time{}, time.Time{}, now, AllocationOptions{
		Prepare: func(r Run) (PreparedRun, error) {
			require.Equal(t, spec.BotID, r.Spec.BotID)
			require.True(t, r.Spec.Unattended)
			return PreparedRun{Bot: &bot, LogPath: "private.log", ResultPath: "result.json"}, nil
		},
	})
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, &want, accepted.Bot)
	require.Equal(t, "result.json", accepted.ResultPath)
	bot.Memory = "mutated callback value"
	accepted.Bot.Brief = "mutated returned value"
	_, err = s.UpdateRun(id, accepted.N, func(run *Run) error { run.Bot.Memory = "try to edit"; return nil })
	require.ErrorIs(t, err, ErrConflict)
	row, err := s.Get(id)
	require.NoError(t, err)
	require.Equal(t, &want, row.CurrentRun.Bot)
	require.Equal(t, row.Revision, row.CurrentRun.DefinitionRevision)
	for _, v := range []any{row.CurrentRun, row, []Run{*row.CurrentRun}} {
		public, err := json.Marshal(v)
		require.NoError(t, err)
		require.NotContains(t, string(public), `"bot":`)
		require.NotContains(t, string(public), want.Brief)
		require.NotContains(t, string(public), want.Memory)
	}
	require.Contains(t, string(s.data), `"bot":`)
	require.Contains(t, string(s.data), `"memory_revision":7`)

	// A later attachment does not relabel old runs. Receipts and history also
	// survive deleting the automation and reopening the private store.
	spec.BotID, spec.Unattended = "other", false
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	_, _, err = s.AllocateWithOptions(id, "manual", "other", time.Time{}, time.Time{}, now, AllocationOptions{
		Prepare: func(r Run) (PreparedRun, error) { return PreparedRun{Bot: &BotContext{ID: r.Spec.BotID}}, nil },
	})
	require.NoError(t, err)
	require.NoError(t, s.Reconcile(nil, now))
	root, scope := filepath.Dir(s.dir), s.state.Scope
	require.NoError(t, s.Close())
	s, err = Open(root, scope)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	replayed, found, err := s.AllocateWithOptions(id, "manual", "first", time.Time{}, time.Time{}, now, AllocationOptions{
		Prepare: func(Run) (PreparedRun, error) { t.Fatal("receipt re-froze context"); return PreparedRun{}, nil },
	})
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, &want, replayed.Bot)
	require.Equal(t, row.Revision, replayed.DefinitionRevision)
	runs, err := s.BotRuns("review")
	require.NoError(t, err)
	require.Equal(t, []Run{replayed}, runs)
}

func TestPreparationFailureKeepsEarlierRunsAndAdvancesCursor(t *testing.T) {
	s, id, now := openTestStore(t)
	spec := testSpec()
	spec.BotID, spec.Overlap = "review", "replace"
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	prepare := func(r Run) (PreparedRun, error) { return PreparedRun{Bot: &BotContext{ID: r.Spec.BotID}}, nil }
	first, _, err := s.AllocateWithOptions(id, "manual", "running", time.Time{}, time.Time{}, now, AllocationOptions{Prepare: prepare})
	require.NoError(t, err)
	first, err = s.UpdateRun(id, first.N, func(run *Run) error { run.Phase, run.StartedAt = "running", now; return nil })
	require.NoError(t, err)
	var queued []Run
	for _, request := range []string{"pending", "queued"} {
		run, _, err := s.AllocateWithOptions(id, "manual", request, time.Time{}, time.Time{}, now, AllocationOptions{Prepare: prepare})
		require.NoError(t, err)
		queued = append(queued, run)
	}
	row, err := s.Get(id)
	require.NoError(t, err)
	next := row.Next.Add(time.Hour)
	run, replay, err := s.AllocateWithOptions(id, "schedule", "", row.Next, next, row.Next, AllocationOptions{
		Decide: func(string, []Run) Admission {
			return Admission{Supersede: []uint64{queued[0].N}, StopQueued: []uint64{queued[1].N}}
		},
		Prepare: func(Run) (PreparedRun, error) { return PreparedRun{}, errors.New("cannot load bot context") },
	})
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, "terminal", run.Phase)
	require.Equal(t, "failed", run.Outcome)
	require.Equal(t, "cannot load bot context", run.Result)
	require.Equal(t, row.Next, run.CompletedAt)
	for _, want := range append(queued, first) {
		saved, err := s.GetRun(id, want.N)
		require.NoError(t, err)
		require.Equal(t, want, saved)
	}
	updated, err := s.Get(id)
	require.NoError(t, err)
	require.Equal(t, next, updated.Next)
	cached, found, err := s.Allocate(id, "schedule", "", row.Next, next, next)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, run, cached)
}

func TestAutomationGrantDoesNotFollowBotID(t *testing.T) {
	s, id, now := openTestStore(t)
	spec := testSpec()
	for _, marshal := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		b, err := marshal(spec)
		require.NoError(t, err)
		require.NotContains(t, string(b), "bot_id")
		require.NotContains(t, string(b), "unattended")
	}
	spec.BotID, spec.Unattended = "before", true
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	before, err := s.Get(id)
	require.NoError(t, err)
	spec.BotID = "after"
	require.ErrorContains(t, s.Reconcile(map[string]Spec{"nightly": spec}, now), "clear unattended")
	spec.BotID = ""
	require.ErrorContains(t, s.Reconcile(map[string]Spec{"nightly": spec}, now), "unattended requires bot_id")
	spec.BotID, spec.Unattended = "after", false
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	after, err := s.Get(id)
	require.NoError(t, err)
	require.Equal(t, before.Revision+1, after.Revision)
	require.False(t, after.Unattended)
	require.Equal(t, "after", after.BotID)

	// An explicit new grant must also be separate when the old bot had none.
	spec.BotID, spec.Unattended = "third", true
	require.ErrorIs(t, s.Reconcile(map[string]Spec{"nightly": spec}, now), ErrValidation)
	unchanged, err := s.Get(id)
	require.NoError(t, err)
	require.Equal(t, after.Revision, unchanged.Revision)
	require.Equal(t, after.BotID, unchanged.BotID)
	require.False(t, unchanged.Unattended)
	spec.Unattended = false
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	spec.Unattended = true
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	granted, err := s.Get(id)
	require.NoError(t, err)
	require.Equal(t, "third", granted.BotID)
	require.True(t, granted.Unattended)
}
