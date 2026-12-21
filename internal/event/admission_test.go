package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func admissionDelivery(id string) Delivery {
	d := journalDelivery(id)
	d.Event.Kind, d.Event.Version = "build", 1
	d.Event.Data = json.RawMessage(`{"commit":"abc"}`)
	d.WakeMode = "ci/checks"
	return d
}

func openAdmissionJournal(t *testing.T, board string) *Journal {
	t.Helper()
	j, err := OpenJournal(filepath.Join(board, "journal"), board)
	require.NoError(t, err)
	return j
}

func claimAdmission(t *testing.T, j *Journal) Delivery {
	t.Helper()
	d, ok, err := j.Claim(time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	return d
}

func TestJournalAdmissionCrash(t *testing.T) {
	for _, point := range []string{"before-commit", "after-commit"} {
		t.Run(point, func(t *testing.T) {
			board := t.TempDir()
			j := openAdmissionJournal(t, board)
			crash := errors.New("power lost")
			j.Checkpoint = func(p string) error {
				if p == point {
					return crash
				}
				return nil
			}
			first := admissionDelivery("first")
			second := first
			second.Route = Route{Subscription: "audit/notify", Identity: "second"}
			second.WakeMode = ""
			id, err := j.Admit("ci", "request", "hash", []Delivery{first, second})
			require.ErrorIs(t, err, crash)
			require.Empty(t, id)
			retry := admissionDelivery("retry")
			_, err = j.Admit("ci", "request", "hash", []Delivery{retry})
			require.ErrorIs(t, err, crash)

			j = openAdmissionJournal(t, board)
			id, err = j.Admit("ci", "request", "hash", []Delivery{retry})
			require.NoError(t, err)
			want := []Delivery{first, second}
			if point == "before-commit" {
				want = []Delivery{retry}
			}
			require.Equal(t, want[0].Event.ID, id)
			for _, d := range want {
				got := claimAdmission(t, j)
				require.Equal(t, d.Route, got.Route)
				require.Equal(t, d.Event, got.Event)
				require.Equal(t, d.WakeMode, got.WakeMode)
				require.NoError(t, j.Finish(got, time.Now(), Outcome{}))
			}
			_, ok, err := j.Claim(time.Now())
			require.NoError(t, err)
			require.False(t, ok)
		})
	}
}

func TestJournalAdmissionConcurrentRetry(t *testing.T) {
	j := openAdmissionJournal(t, t.TempDir())
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 16)
	prepared := 0
	for i := range cap(results) {
		go func() {
			id, err := j.AdmitFunc("ci", "request", "hash", func() ([]Delivery, error) {
				prepared++
				return []Delivery{admissionDelivery(fmt.Sprint(i))}, nil
			})
			results <- result{id, err}
		}()
	}
	var accepted string
	for i := range cap(results) {
		r := <-results
		require.NoError(t, r.err)
		if i == 0 {
			accepted = r.id
		}
		require.Equal(t, accepted, r.id)
	}
	require.Equal(t, 1, prepared)
	_, err := j.AdmitFunc("ci", "request", "different", func() ([]Delivery, error) {
		t.Fatal("conflicting retry must not prepare new deliveries")
		return nil, nil
	})
	require.ErrorIs(t, err, ErrAdmissionConflict)
	id, err := j.Admit("webhook", "request", "different", []Delivery{admissionDelivery("other")})
	require.NoError(t, err)
	require.Equal(t, "other", id)
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, accepted, rows[0].Event.ID)
}

func TestJournalAdmissionCompaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		board := t.TempDir()
		j := openAdmissionJournal(t, board)
		_, err := j.Admit("ci", "request", "hash", []Delivery{admissionDelivery("first")})
		require.NoError(t, err)
		// Fill the history while the admission is still pending. Reopening must keep both.
		for i := range retainedRecords {
			d := journalDelivery(fmt.Sprint(i))
			d.State = "acked"
			r := record{Sequence: uint64(i + 2), Deliveries: []Delivery{d}}
			data, err := json.Marshal(r)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(j.dir, r.name()), data, 0600))
		}
		j = openAdmissionJournal(t, board)
		crash := errors.New("power lost")
		j.Checkpoint = func(p string) error {
			if p == "after-compact" {
				return crash
			}
			return nil
		}
		require.NoError(t, j.Finish(claimAdmission(t, j), time.Now(), Outcome{}))
		require.ErrorIs(t, j.Record([]Delivery{journalDelivery("later")}), crash)
		time.Sleep(24*time.Hour - time.Nanosecond)
		j = openAdmissionJournal(t, board)
		rows, err := j.Snapshot()
		require.NoError(t, err)
		require.Len(t, rows, retainedRecords)
		require.Equal(t, "0", rows[0].Event.ID)
		path := filepath.Join(j.dir, record{Sequence: 1}.name())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(data), "commit")
		retry := []Delivery{admissionDelivery("retry")}
		id, err := j.Admit("ci", "request", "hash", retry)
		require.NoError(t, err)
		require.Equal(t, "first", id)
		_, err = j.Admit("ci", "request", "changed", retry)
		require.ErrorIs(t, err, ErrAdmissionConflict)
		_, ok, err := j.Claim(time.Now())
		require.NoError(t, err)
		require.False(t, ok)

		time.Sleep(time.Nanosecond)
		id, err = j.Admit("ci", "request", "changed", retry)
		require.NoError(t, err)
		require.Equal(t, "retry", id)
		require.NoFileExists(t, path)
		require.Equal(t, "retry", claimAdmission(t, openAdmissionJournal(t, board)).Event.ID)
	})
}

func TestJournalAdmissionReload(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprint(commit), func(t *testing.T) {
			board := t.TempDir()
			j := openAdmissionJournal(t, board)
			original := admissionDelivery("first")
			_, err := j.Admit("ci", "request", "hash", []Delivery{original})
			require.NoError(t, err)
			original.Event.Data[0] = 'x'
			original.Event.TriggerChain[0] = "mutated"
			retry := admissionDelivery("retry")
			retry.Identity = "changed"
			finish, err := j.PrepareReconcile(map[string]string{retry.Subscription: retry.Identity})
			require.NoError(t, err)
			require.NotNil(t, finish)
			require.NoError(t, finish(commit))
			j = openAdmissionJournal(t, board)
			id, err := j.Admit("ci", "request", "hash", []Delivery{retry})
			require.NoError(t, err)
			require.Equal(t, "first", id)
			rows, err := j.Snapshot()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, original.Route, rows[0].Route)
			require.Equal(t, retry.Event.Data, rows[0].Event.Data)
			require.Equal(t, retry.Event.TriggerChain, rows[0].Event.TriggerChain)
			d, ok, err := j.Claim(time.Now())
			require.NoError(t, err)
			require.Equal(t, !commit, ok)
			if commit {
				require.Equal(t, "quarantined", rows[0].State)
			} else {
				require.Equal(t, original.Route, d.Route)
			}
		})
	}
}

func TestJournalStaleAcknowledgement(t *testing.T) {
	board := t.TempDir()
	j := openAdmissionJournal(t, board)
	_, err := j.Admit("ci", "request", "hash", []Delivery{admissionDelivery("first")})
	require.NoError(t, err)
	old := claimAdmission(t, j)
	old.Event.Data[0] = 'x'
	require.NoError(t, j.Finish(old, time.Now(), Outcome{Failed: true, Permanent: true}))
	require.NoError(t, j.Redeliver(old.Route, old.Event.ID))
	current := claimAdmission(t, j)
	require.Equal(t, old.Attempts, current.Attempts)
	require.Error(t, j.Finish(old, time.Now(), Outcome{}))
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Error(t, j.Finish(rows[0], time.Now(), Outcome{}))
	j = openAdmissionJournal(t, board)
	replay := claimAdmission(t, j)
	require.Equal(t, current.Event, replay.Event)
	require.Error(t, j.Finish(current, time.Now(), Outcome{}))
	require.NoError(t, j.Finish(replay, time.Now(), Outcome{}))
	require.Error(t, j.Finish(replay, time.Now(), Outcome{}))
}

func TestJournalAdmissionLimits(t *testing.T) {
	j := openAdmissionJournal(t, t.TempDir())
	d := admissionDelivery("first")
	large := d
	large.Event.Data = json.RawMessage(`{"value":"` + strings.Repeat("a", maxRecordBytes) + `"}`)
	for _, invalid := range [][]Delivery{nil, {d, d}, {large}, {{}}, make([]Delivery, maxDeliveries+1)} {
		_, err := j.Admit("ci", "request", "hash", invalid)
		require.Error(t, err)
	}
	_, err := j.Admit("ci", "request", "hash", []Delivery{d})
	require.NoError(t, err)
	// Fill the remaining slots without syncing thousands of receipt files.
	for i := 1; i < maxAdmissions; i++ {
		a := *j.records[0].Admission
		a.RequestID, a.EventID = fmt.Sprint(i), fmt.Sprint(i)
		j.sequence++
		j.records = append(j.records, record{Sequence: j.sequence, Admission: &a, Deliveries: []Delivery{}})
	}
	_, err = j.Admit("ci", "new", "hash", []Delivery{d})
	require.ErrorIs(t, err, ErrDeliveryCapacity)
	id, err := j.Admit("ci", "request", "hash", []Delivery{d})
	require.NoError(t, err)
	require.Equal(t, "first", id)
	_, err = j.Admit("ci", "request", "different", []Delivery{d})
	require.ErrorIs(t, err, ErrAdmissionConflict)
	require.NoError(t, j.Record([]Delivery{journalDelivery("lifecycle")}))
}
