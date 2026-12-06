package automation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBugHuntPluginReceiptIsolation(t *testing.T) {
	for _, tc := range []struct {
		prefix      string
		manualFirst bool
	}{
		{"caller", false}, {"request", false}, {"caller", true}, {"request", true},
	} {
		t.Run(fmt.Sprintf("%s/manual-first=%t", tc.prefix, tc.manualFirst), func(t *testing.T) {
			s, id, now := openTestStore(t)
			var zero time.Time
			request := strings.Repeat("r", 198) + "/1"
			input := json.RawMessage(`{"kind":"sync"}`)
			legacy, _, err := s.Allocate(id, "manual", request, zero, zero, now, Admission{Input: input})
			require.NoError(t, err)
			oldManual, _, err := s.Allocate(id, "manual", "old-manual", zero, zero, now)
			require.NoError(t, err)
			st := s.copyState()
			require.Equal(t, 2, st.Version)
			for req, trigger := range map[string]string{request: "plugin", "old-manual": "manual"} {
				key := id + "/caller/" + req
				require.Contains(t, st.Receipts, key, "new manual receipts retain the v2 key")
				r := st.Receipts[key]
				delete(st.Receipts, key)
				r.Trigger = trigger
				st.Receipts[id+"/"+tc.prefix+"/"+req] = r
			}
			legacy.Trigger = "plugin"
			st.Runs[runKey(id, legacy.N)] = legacy
			require.NoError(t, s.save(st))
			s = reopenTestStore(t, s)

			allocate := func(plugin string, input json.RawMessage) (Run, bool, error) {
				return s.AllocateWithOptions(id, "plugin", request, zero, zero, now, AllocationOptions{Plugin: plugin, Input: input})
			}
			_, _, err = allocate("", input)
			require.ErrorIs(t, err, ErrValidation)
			require.Equal(t, 2, s.state.Version, "reading v2 does not force an upgrade")

			seen := map[uint64]bool{legacy.N: true}
			allocateManual := func() {
				t.Helper()
				run, replay, err := s.Allocate(id, "manual", request, zero, zero, now)
				require.NoError(t, err)
				require.False(t, replay)
				require.False(t, seen[run.N])
				seen[run.N] = true
				require.Equal(t, 3, s.state.Version)
				require.Equal(t, run.N, s.state.Receipts[id+"/caller/"+request].N)
			}
			if tc.manualFirst {
				allocateManual()
			}
			for _, plugin := range []string{"plugins/reviewer", "plugins/build"} {
				run, replay, err := allocate(plugin, input)
				require.NoError(t, err)
				require.False(t, replay)
				require.False(t, seen[run.N])
				seen[run.N] = true
				s = reopenTestStore(t, s)
				require.Equal(t, 3, s.state.Version)
				got, replay, err := allocate(plugin, json.RawMessage(`{ "kind" : "sync" }`))
				require.NoError(t, err)
				require.True(t, replay)
				require.Equal(t, run, got)
				_, _, err = allocate(plugin, json.RawMessage(`{"kind":"other"}`))
				require.ErrorIs(t, err, ErrConflict)
			}
			if !tc.manualFirst {
				allocateManual()
			}
			require.Equal(t, legacy.N, s.state.Receipts[id+"/legacy-plugin/"+request].N)
			got, err := s.GetRun(id, legacy.N)
			require.NoError(t, err)
			require.Equal(t, legacy, got)
			oldKey := id + "/" + tc.prefix + "/old-manual"
			require.Equal(t, oldManual.N, s.state.Receipts[oldKey].N)
			got, replay, err := s.Allocate(id, "manual", "old-manual", zero, zero, now)
			require.NoError(t, err)
			require.True(t, replay)
			require.Equal(t, oldManual, got)

			mislabeled := strings.Replace(string(s.data), `"version":3`, `"version":2`, 1)
			require.ErrorContains(t, decodeSnapshot([]byte(mislabeled), new(snapshot)), "invalid receipt key")
		})
	}
}

func TestBugHuntSchedulingProjection(t *testing.T) {
	s, id, now := openTestStore(t)
	var zero time.Time
	first, _, err := s.Allocate(id, "manual", "first", zero, zero, now)
	require.NoError(t, err)
	second, _, err := s.Allocate(id, "manual", "second", zero, zero, now)
	require.NoError(t, err)
	rows, err := s.SchedulingRows()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, first, rows[0].Ready)
	_, err = s.UpdateRun(id, first.N, func(r *Run) error { r.Phase = "preparing"; return nil })
	require.NoError(t, err)
	ready, err := s.ReadyRun(id)
	require.NoError(t, err)
	require.Zero(t, ready.N)
	_, err = s.UpdateRun(id, first.N, func(r *Run) error {
		r.Phase, r.Outcome, r.CompletedAt = "terminal", "complete", now
		return nil
	})
	require.NoError(t, err)
	s = reopenTestStore(t, s)
	rows, err = s.SchedulingRows()
	require.NoError(t, err)
	require.Equal(t, second, rows[0].Ready)
	runs, err := s.Runs(id)
	require.NoError(t, err)
	require.Len(t, runs, 2)
	require.Equal(t, "complete", runs[1].Outcome)
}

func TestBugHuntSchedulingSnapshotChange(t *testing.T) {
	s, _, _ := openTestStore(t)
	path := filepath.Join(s.dir, "state.json")
	_, err := s.SchedulingRows()
	require.NoError(t, err)
	// Rewriting identical bytes is still allowed, even when metadata changes.
	require.NoError(t, os.WriteFile(path, s.data, 0600))
	_, err = s.SchedulingRows()
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	updated := append(append([]byte(nil), s.data[:len(s.data)-1]...), ' ')
	require.NoError(t, os.WriteFile(path, updated, 0600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	_, err = s.SchedulingRows()
	require.ErrorIs(t, err, ErrUnavailable)
	require.ErrorContains(t, err, "snapshot changed")
	require.NotContains(t, err.Error(), "<nil>")
}

func BenchmarkBugHuntScheduling(b *testing.B) {
	for _, count := range []int{1, 1000} {
		b.Run(fmt.Sprintf("history-%d", count), func(b *testing.B) {
			s, err := Open(b.TempDir(), "benchmark")
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, s.Close()) })
			now := time.Now().UTC()
			spec := testSpec()
			spec.Prompt = strings.Repeat("Inspect repository. ", 200)
			require.NoError(b, s.Reconcile(map[string]Spec{"nightly": spec}, now))
			id, err := s.IDForKey("nightly")
			require.NoError(b, err)
			st := s.copyState()
			for i := 1; i <= count; i++ {
				run := Run{AutomationID: id, N: uint64(i), Key: "nightly", Revision: 1, InvocationID: strconv.Itoa(i),
					Trigger: "manual", Phase: "terminal", Outcome: "complete", AcceptedAt: now, CompletedAt: now, Spec: st.Definitions[id].Spec}
				st.Runs[runKey(id, run.N)] = run
				st.Receipts[requestReceiptPrefix(id, "manual")+strconv.Itoa(i)] = receipt{AutomationID: id, N: run.N, Trigger: "manual"}
			}
			st.Counters["nightly"] = uint64(count)
			require.NoError(b, s.save(st))
			_, err = s.SchedulingRows()
			require.NoError(b, err)

			b.Run("scheduler", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := s.SchedulingRows(); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("list-and-runs", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := s.List(); err != nil {
						b.Fatal(err)
					}
					if _, err := s.Runs(id); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
