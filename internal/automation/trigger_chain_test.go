package automation

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRunTriggerChainSnapshot(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, "chain")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	now := instant("2024-01-01T09:00:00Z")
	require.NoError(t, s.Reconcile(map[string]Spec{"report": testSpec()}, now))
	defs, err := s.List()
	require.NoError(t, err)
	require.Len(t, defs, 1)
	id := defs[0].ID
	ancestor := "aut-0123456789abcdef0123456789abcdef"
	chain := []string{ancestor}
	input := json.RawMessage(`{"trigger_chain":"operator value"}`)
	allocate := func(chain []string) (Run, bool, error) {
		return s.AllocateWithOptions(id, "manual", "request", time.Time{}, time.Time{}, now, AllocationOptions{
			Input: input, TriggerChain: chain,
		})
	}
	for _, invalid := range [][]string{{id}, {ancestor, ancestor}, {"not-an-id"}, {"plugin:"}, {"plugin:../other"}, {"plugin:ci", "plugin:ci"}} {
		_, _, err := allocate(invalid)
		require.ErrorIs(t, err, ErrValidation)
	}
	run, replay, err := allocate(chain)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, []string{ancestor}, run.TriggerChain)
	data, err := json.Marshal(run)
	require.NoError(t, err)
	var public map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &public))
	require.NotContains(t, public, "trigger_chain")
	require.Equal(t, input, public["input"])

	chain[0], run.TriggerChain[0] = id, id
	stored, err := s.GetRun(id, run.N)
	require.NoError(t, err)
	require.Equal(t, []string{ancestor}, stored.TriggerChain)
	_, err = s.UpdateRun(id, run.N, func(r *Run) error { r.TriggerChain = nil; return nil })
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.Close())
	s, err = Open(root, "chain")
	require.NoError(t, err)
	got, replay, err := allocate(nil)
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, run.N, got.N)
	require.Equal(t, []string{ancestor}, got.TriggerChain, "receipt preserves the original chain")
}
