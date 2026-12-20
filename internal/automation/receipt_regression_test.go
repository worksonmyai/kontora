package automation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func reopenTestStore(t *testing.T, s *Store) *Store {
	t.Helper()
	require.NoError(t, s.Close())
	reopened, err := Open(filepath.Dir(s.dir), s.state.Scope)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	return reopened
}

func TestSnapshotMaxInputRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, char string }{
		{"line separator", "\u2028"},
		{"paragraph separator", "\u2029"},
		{"HTML", "<&>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, now := openTestStore(t)
			body := strings.Repeat(tc.char, (MaxInputSize-2)/len(tc.char))
			input := json.RawMessage(`"` + body + strings.Repeat("x", MaxInputSize-2-len(body)) + `"`)
			require.Len(t, input, MaxInputSize)
			run, _, err := s.Allocate(id, "manual", "max", time.Time{}, time.Time{}, now, Admission{Input: input})
			require.NoError(t, err)
			require.True(t, bytes.Contains(s.data, input), "snapshot changed the admitted input bytes")
			s = reopenTestStore(t, s)
			got, err := s.GetRun(id, run.N)
			require.NoError(t, err)
			require.Equal(t, input, got.Input)
		})
	}
}

func TestLegacySnapshotWithExpandedInput(t *testing.T) {
	s, id, now := openTestStore(t)
	input := json.RawMessage(`"` + strings.Repeat("\u2028\u2029", 10000) + `\\u2028"`)
	run, _, err := s.Allocate(id, "manual", "legacy", time.Time{}, time.Time{}, now, Admission{Input: input})
	require.NoError(t, err)
	var old bytes.Buffer
	enc := json.NewEncoder(&old)
	enc.SetEscapeHTML(false)
	legacy := s.copyState()
	key := requestReceiptPrefix(id, "manual") + "legacy"
	legacy.Receipts[id+"/request/legacy"] = legacy.Receipts[key]
	delete(legacy.Receipts, key)
	require.NoError(t, enc.Encode(legacy))
	require.Greater(t, bytes.Count(old.Bytes(), []byte(`\u2028`)), 10000)
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, "state.json"), old.Bytes(), 0600))
	s = reopenTestStore(t, s)
	retry, replayed, err := s.Allocate(id, "manual", "legacy", time.Time{}, time.Time{}, now, Admission{Input: input})
	require.NoError(t, err)
	require.True(t, replayed)
	require.Equal(t, run, retry)
	// The first write after opening a legacy file must use the restored input,
	// even though the historical run itself has not changed.
	_, _, err = s.Allocate(id, "manual", "next", time.Time{}, time.Time{}, now)
	require.NoError(t, err)
	requireFullSnapshot(t, s)
}

func TestInputReplaySemantics(t *testing.T) {
	for _, tc := range []struct {
		name, first, retry string
		match              bool
	}{
		{"HTTP escapes and object order", `{"z":["<&>","✓"],"a":"/"}`, `{"\u0061":"\/","z":["\u003c\u0026\u003e","\u2713"]}`, true},
		{"exact decimals", `{"n":900719925474099300e-2,"z":-0}`, `{"n":9007199254740993.00,"z":0e90000}`, true},
		{"huge exponents", `10e123456789012345678901234567890`, `1e123456789012345678901234567891`, true},
		{"huge negative exponents", `10e-123456789012345678901234567891`, `1e-123456789012345678901234567890`, true},
		{"adjacent large integers", `9007199254740992`, `9007199254740993`, false},
		{"fractional precision", `0.00000000000000000000000001`, `0`, false},
		{"array order", `[1,2]`, `[2,1]`, false},
		{"explicit null and absent", `null`, ``, false},
		{"explicit null and empty array", `null`, `[]`, false},
		{"duplicate names", `{"k":1,"x":0,"k":2}`, `{"x":0.0,"\u006b":1.0,"k":2}`, true},
		{"different duplicate member", `{"k":1,"k":2}`, `{"k":0,"k":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, now := openTestStore(t)
			allocate := func(input string) (Run, bool, error) {
				return s.Allocate(id, "manual", "retry", time.Time{}, time.Time{}, now, Admission{Input: json.RawMessage(input)})
			}
			first, replayed, err := allocate(tc.first)
			require.NoError(t, err)
			require.False(t, replayed)
			s = reopenTestStore(t, s)
			retry, replayed, err := allocate(tc.retry)
			if tc.match {
				require.NoError(t, err)
				require.True(t, replayed)
				require.Equal(t, first, retry)
			} else {
				require.ErrorIs(t, err, ErrConflict)
			}
		})
	}
}

func TestReceiptNamespacesAndLegacyReplay(t *testing.T) {
	for _, tc := range []struct{ internal, caller string }{{"event", "manual"}, {"schedule", "manual"}} {
		for _, shape := range []string{"caller first", "internal first", "legacy caller first", "legacy internal first"} {
			t.Run(tc.internal+"/"+shape, func(t *testing.T) {
				s, id, now := openTestStore(t)
				request := tc.internal + ":123"
				at := time.Time{}
				if tc.internal == "schedule" {
					at = now
					request = "schedule:" + at.Format(time.RFC3339Nano)
				}
				allocate := func(trigger string) (Run, bool, error) {
					slot := time.Time{}
					if trigger == "schedule" {
						slot = at
					}
					return s.Allocate(id, trigger, request, slot, time.Time{}, now)
				}
				first, second := tc.internal, tc.caller
				if strings.Contains(shape, "caller first") {
					first, second = second, first
				}
				a, replay, err := allocate(first)
				require.NoError(t, err)
				require.False(t, replay)
				if strings.HasPrefix(shape, "legacy") {
					st := s.copyState()
					key := requestReceiptPrefix(id, first) + request
					st.Receipts[id+"/request/"+request] = st.Receipts[key]
					delete(st.Receipts, key)
					require.NoError(t, s.save(st))
					s = reopenTestStore(t, s)
				}
				b, replay, err := allocate(second)
				require.NoError(t, err)
				require.False(t, replay)
				require.NotEqual(t, a.N, b.N)
				s = reopenTestStore(t, s)
				for _, want := range []Run{a, b} {
					got, replay, err := allocate(want.Trigger)
					require.NoError(t, err)
					require.True(t, replay)
					require.Equal(t, want, got)
				}
			})
		}
	}
}
