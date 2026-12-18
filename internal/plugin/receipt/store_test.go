package receipt

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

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
