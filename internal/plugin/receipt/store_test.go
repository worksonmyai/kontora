package receipt

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestJobAdmissionRace(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), ".receipts")}
	const namespace = "command:board"
	input := json.RawMessage(`{"confirmed":true}`)
	var wg sync.WaitGroup
	var winners atomic.Int32
	replies := make([]Record, 12)
	for i := range replies {
		wg.Go(func() {
			candidate := json.RawMessage(fmt.Sprintf(`{"job_id":"job-%d"}`, i))
			r, fresh, err := s.Admit(namespace, "request", "ci/check", input, candidate)
			if err != nil {
				t.Error(err)
			}
			if fresh {
				winners.Add(1)
			}
			replies[i] = r
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, winners.Load())
	saved, err := s.Lookup(namespace, "request")
	require.NoError(t, err)
	require.False(t, saved.Finished.IsZero())
	for _, r := range replies {
		require.Equal(t, saved, r)
	}
	_, _, err = s.Admit(namespace, "request", "ci/check", json.RawMessage(`{}`), saved.Result)
	require.ErrorContains(t, err, "different input")
	r, fresh, err := s.Begin(namespace, "request", "ci/check", input)
	require.NoError(t, err)
	require.False(t, fresh)
	require.Equal(t, saved, r)
}

func TestRequestRecovery(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), ".receipts")}
	const namespace = "resource:ci"
	const op = "tickets.update"
	input := json.RawMessage(`{"revision":"a","id":"demo"}`)
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 12 {
		wg.Go(func() {
			_, fresh, err := s.Begin(namespace, "one", op, input)
			if err != nil {
				t.Error(err)
			}
			if fresh {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, admitted.Load())
	reopened := Store{Dir: s.Dir}
	pending, fresh, err := reopened.Begin(namespace, "one", op, json.RawMessage(`{"id":"demo", "revision":"a"}`))
	require.NoError(t, err)
	require.False(t, fresh)
	require.True(t, pending.Finished.IsZero())
	require.NoError(t, s.Finish(namespace, pending, json.RawMessage(`{"saved":true}`), nil))
	for _, tc := range []struct {
		name, op, input string
		conflict        bool
	}{
		{"replay", op, string(input), false},
		{"different input", op, `{"id":"demo","revision":"b"}`, true},
		{"different operation", "tickets.pause", string(input), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, fresh, err := reopened.Begin(namespace, "one", tc.op, json.RawMessage(tc.input))
			require.False(t, fresh)
			if tc.conflict {
				var failure *pluginwire.ResourceError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, "conflict", failure.Code)
				return
			}
			require.NoError(t, err)
			require.False(t, got.Finished.IsZero())
			require.JSONEq(t, `{"saved":true}`, string(got.Result))
		})
	}
}
