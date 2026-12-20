package automation

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/event"
)

// Compare with a single marshal of the entire snapshot, independent of the
// write cache. Byte equality covers key order, raw input, escaping and framing.
func requireFullSnapshot(t *testing.T, s *Store) {
	t.Helper()
	st := s.state
	opts := json.DefaultOptionsV1()
	encoded := mapSnapshotRuns(st, func(r Run) storedRun {
		if len(r.Input) != 0 {
			opts = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsontext.PreserveRawStrings(true), jsontext.EscapeForHTML(false), jsontext.EscapeForJS(false))
		}
		return storedRun{Run: r, Bot: r.Bot, TriggerChain: r.TriggerChain, DefinitionRevision: r.DefinitionRevision}
	})
	want, err := jsonv2.Marshal(encoded, opts)
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(s.dir, "state.json"))
	require.NoError(t, err)
	require.Equal(t, string(append(want, '\n')), string(got))
	require.Equal(t, got, s.data)
	var decoded snapshot
	require.NoError(t, decodeSnapshot(got, &decoded))
	require.Equal(t, st.Runs, decoded.Runs)
	require.Equal(t, st.Receipts, decoded.Receipts)
}

func TestStoreWritesMatchFullSnapshot(t *testing.T) {
	s, id, now := openTestStore(t)
	spec := testSpec()
	spec.BotID = "review"
	spec.Prompt = "Inspect <a & b>\u2028\u2029"
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec, "other": testSpec()}, now))
	other, err := s.IDForKey("other")
	require.NoError(t, err)
	var zero time.Time
	// A v2 plugin receipt must move to the legacy namespace even if its
	// original key is already in the write cache.
	legacy, _, err := s.Allocate(other, "manual", "other", zero, zero, now)
	require.NoError(t, err)
	st := s.copyState()
	legacy.Trigger = "plugin"
	st.Runs[runKey(other, legacy.N)] = legacy
	st.Receipts[other+"/caller/other"] = receipt{AutomationID: other, N: legacy.N, Trigger: "plugin"}
	require.NoError(t, s.save(st))
	allocate := func(trigger, request string, opts AllocationOptions) Run {
		t.Helper()
		opts.TriggerChain = []string{other, "plugin:source"}
		opts.Prepare = func(Run) (PreparedRun, error) {
			return PreparedRun{Bot: &BotContext{ID: "review", MemoryRevision: 7, Memory: "<&>\u2028"}}, nil
		}
		run, replay, err := s.AllocateWithOptions(id, trigger, request, zero, zero, now, opts)
		require.NoError(t, err)
		require.False(t, replay)
		requireFullSnapshot(t, s)
		return run
	}
	// Insert before, between and after existing keys. The tenth run sorts before the second.
	for _, key := range []string{"z", "a", "b", `\`, `"`, "<", "&", ">", "\u2028", "é"} {
		allocate("manual", key, AllocationOptions{})
	}
	input := json.RawMessage(`{"x":"\u003c","x":1e9999,"n":9007199254740993,"raw":"<&>` + "\u2028\u2029" + `"}`)
	withInput := allocate("event", "raw", AllocationOptions{Input: input})
	require.Equal(t, input, withInput.Input)
	allocate("plugin", "v3", AllocationOptions{Plugin: "source"})
	require.Equal(t, snapshotVersion, s.state.Version)
	allocate("manual", "replace", AllocationOptions{Decide: func(string, []Run) Admission {
		return Admission{Supersede: []uint64{3, 10, 1}, StopQueued: []uint64{5, 4}}
	}})
	_, err = s.UpdateRunWithCompletion(id, 2, func(r *Run) error {
		r.Phase, r.Outcome, r.CompletedAt, r.Result = "terminal", "complete", now, "updated <&>"
		return nil
	}, func(r Run) []event.Delivery {
		return []event.Delivery{{Subscription: "audit/run", Identity: "v1",
			Event: event.Event{ID: "done", Kind: event.AutomationCompleted, At: now, Plugin: "writer", TriggerChain: r.TriggerChain,
				AutomationID: id, RunID: "2", InvocationID: r.InvocationID, RunOutcome: r.Outcome}}}
	})
	require.NoError(t, err)
	requireFullSnapshot(t, s)
	require.NoError(t, s.SetNext(id, now.Add(48*time.Hour)))
	requireFullSnapshot(t, s)
	require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
	requireFullSnapshot(t, s)
	s = reopenTestStore(t, s)
	got, replay, err := s.Allocate(id, "event", "raw", zero, zero, now, Admission{Input: input})
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, withInput, got)
	require.NoError(t, s.SetNext(id, now.Add(72*time.Hour)))
	requireFullSnapshot(t, s)
	require.NoError(t, s.FlushCompletions(func(rows []event.Delivery) error {
		require.Len(t, rows, 1)
		require.Equal(t, "writer", rows[0].Event.Plugin)
		require.Equal(t, withInput.TriggerChain, rows[0].Event.TriggerChain)
		return nil
	}))
	requireFullSnapshot(t, s)
	allocate("manual", "after-reopen", AllocationOptions{})
}

func TestStoreRejectedWriteKeepsHistory(t *testing.T) {
	s, id, now := openTestStore(t)
	var zero time.Time
	first, _, err := s.Allocate(id, "manual", "first", zero, zero, now, Admission{Input: json.RawMessage(`null`)})
	require.NoError(t, err)
	before := bytes.Clone(s.data)
	// The replacement is valid, but it would complete the old run before admission.
	_, _, err = s.Allocate(id, "manual", "second", zero, zero, now.Add(-time.Hour), Admission{Supersede: []uint64{first.N}})
	require.ErrorIs(t, err, ErrValidation)
	// The input alone is valid, but the enclosing snapshot exceeds the JSON depth limit.
	deep := json.RawMessage(strings.Repeat("[", 9999) + "0" + strings.Repeat("]", 9999))
	require.NoError(t, ValidateInput(deep))
	for _, opts := range []AllocationOptions{{TriggerChain: []string{id}}, {Input: deep}} {
		opts.Decide = func(string, []Run) Admission { return Admission{Supersede: []uint64{first.N}} }
		_, _, err = s.AllocateWithOptions(id, "manual", "second", zero, zero, now, opts)
		require.ErrorIs(t, err, ErrValidation)
		require.Equal(t, before, s.data)
		requireFullSnapshot(t, s)
	}
	second, replay, err := s.Allocate(id, "manual", "second", zero, zero, now)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, first.N+1, second.N)
	require.Equal(t, first, s.state.Runs[runKey(id, first.N)])
	requireFullSnapshot(t, s)
}

func TestStoreWriteChecksAllSnapshotBytes(t *testing.T) {
	for _, change := range []string{"truncated", "appended", "same size"} {
		t.Run(change, func(t *testing.T) {
			s, id, now := openTestStore(t)
			spec := testSpec()
			spec.Prompt = strings.Repeat("x", 65536)
			require.NoError(t, s.Reconcile(map[string]Spec{"nightly": spec}, now))
			_, _, err := s.Allocate(id, "manual", "first", time.Time{}, time.Time{}, now)
			require.NoError(t, err)
			path := filepath.Join(s.dir, "state.json")
			data := bytes.Clone(s.data)
			switch change {
			case "truncated":
				data = data[:len(data)-1]
			case "appended":
				data = append(data, ' ')
			case "same size":
				data[len(data)-1] = ' '
			}
			require.NoError(t, os.WriteFile(path, data, 0600))
			// Simulate a filesystem where the cached metadata still matches.
			s.stamp, err = os.Lstat(path)
			require.NoError(t, err)
			_, _, err = s.Allocate(id, "manual", "second", time.Time{}, time.Time{}, now)
			require.ErrorIs(t, err, ErrUnavailable)
			require.ErrorContains(t, err, "snapshot changed")
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, data, got)
		})
	}
}

func BenchmarkStoreWriteHistory(b *testing.B) {
	for _, op := range []string{"allocate", "update"} {
		b.Run(op, func(b *testing.B) {
			s, err := Open(b.TempDir(), "benchmark")
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, s.Close()) })
			now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			spec := testSpec()
			spec.Schedule = "1h"
			spec.Prompt = strings.Repeat("Inspect repository. ", 70)
			require.NoError(b, s.Reconcile(map[string]Spec{"nightly": spec}, now))
			id, err := s.IDForKey("nightly")
			require.NoError(b, err)
			st := s.copyState()
			st.Version = snapshotVersion
			const count = 10_000
			for i := 1; i <= count; i++ {
				run := Run{AutomationID: id, N: uint64(i), Key: "nightly", Revision: 3, InvocationID: "inv-" + newID(),
					Trigger: "manual", Phase: "terminal", Outcome: "complete", AcceptedAt: now, CompletedAt: now, Spec: st.Definitions[id].Spec}
				st.Runs[runKey(id, run.N)] = run
				st.Receipts[requestReceiptPrefix(id, "manual")+strconv.Itoa(i)] = receipt{AutomationID: id, N: run.N, Trigger: "manual"}
			}
			st.Counters["nightly"] = count
			require.NoError(b, s.save(st))
			initialSize := len(s.data)
			b.ReportAllocs()
			i := count
			for b.Loop() {
				i++
				if op == "allocate" {
					_, _, err = s.Allocate(id, "manual", strconv.Itoa(i), time.Time{}, time.Time{}, now)
				} else {
					_, err = s.UpdateRun(id, count, func(r *Run) error { r.Result = strconv.Itoa(i); return nil })
				}
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(initialSize), "initial-B")
		})
	}
}
