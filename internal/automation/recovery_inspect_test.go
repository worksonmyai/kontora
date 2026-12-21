package automation

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/event"
)

func TestPluginRecoverySnapshot(t *testing.T) {
	s, id, now := openTestStore(t)
	root, scope := filepath.Dir(s.dir), s.state.Scope
	first, _, err := s.Allocate(id, "manual", "first", time.Time{}, time.Time{}, now)
	require.NoError(t, err)
	run, _, err := s.AllocateWithOptions(id, "manual", "second", time.Time{}, time.Time{}, now, AllocationOptions{
		Decide: func(string, []Run) Admission { return Admission{Supersede: []uint64{first.N}} },
		Completion: func(r Run) []event.Delivery {
			route := event.Route{Subscription: "forge/run", Identity: "v1"}
			return []event.Delivery{{Route: route, Event: event.Event{ID: "done", Kind: event.AutomationCompleted, AutomationID: id, RunID: "1", InvocationID: r.InvocationID, RunOutcome: r.Outcome, At: r.CompletedAt}}}
		},
	})
	require.NoError(t, err)
	path := filepath.Join(s.dir, "state.json")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0400))
	runs, pending, err := InspectRecovery(root, scope, "forge")
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, run.InvocationID, runs[0].InvocationID)
	require.Len(t, pending, 1)
	require.Equal(t, "done", pending[0].ID)
	_, other, err := InspectRecovery(root, scope, "for")
	require.NoError(t, err)
	require.Empty(t, other)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0400), info.Mode().Perm())
	require.NoError(t, os.Remove(path))
	_, _, err = InspectRecovery(root, scope, "forge")
	require.Error(t, err)
	missing := filepath.Join(root, "absent")
	_, _, err = InspectRecovery(missing, scope, "forge")
	require.NoError(t, err)
	require.NoDirExists(t, missing)
}
