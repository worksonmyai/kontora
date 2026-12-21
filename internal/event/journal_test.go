package event

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func journalDelivery(id string) Delivery {
	return Delivery{
		Subscription: "ci/builds", Identity: "digest",
		Event: Event{ID: id, Kind: TicketUpdated, TicketID: "foo", Plugin: "other", ViaPlugin: true,
			TriggerChain: []string{"automation", "plugin:other"}, At: time.Now().UTC()},
	}
}

func TestJournalCrashAtReplacement(t *testing.T) {
	for _, create := range []bool{false, true} {
		for _, tc := range []struct{ point, state string }{
			{"before-intent", ""}, {"after-intent", "cancelled"}, {"before-replace", "cancelled"},
			{"after-replace", "pending"}, {"before-commit", "pending"}, {"after-commit", "pending"}, {"ambiguous", "quarantined"},
		} {
			t.Run(fmt.Sprintf("create=%t/%s", create, tc.point), func(t *testing.T) {
				board := t.TempDir()
				dir, path := filepath.Join(board, "journal"), filepath.Join(board, "foo.md")
				var before []byte
				if !create {
					before = []byte("old")
					require.NoError(t, os.WriteFile(path, before, 0600))
				}
				after := []byte("new")
				j, err := OpenJournal(dir, board)
				require.NoError(t, err)
				crash := errors.New("power lost")
				j.Checkpoint = func(p string) error {
					if p == tc.point || tc.point == "ambiguous" && p == "after-replace" {
						return crash
					}
					return nil
				}
				d := journalDelivery("first")
				err = j.Replace(path, before, after, []Delivery{d}, func() error { return os.WriteFile(path, after, 0600) })
				require.ErrorIs(t, err, crash)
				require.ErrorIs(t, j.Record([]Delivery{journalDelivery("later")}), crash)
				if tc.point == "ambiguous" {
					require.NoError(t, os.WriteFile(path, []byte("external"), 0600))
				}
				j, err = OpenJournal(dir, board)
				require.NoError(t, err)
				got, ok, err := j.Claim(time.Now())
				require.NoError(t, err)
				require.Equal(t, tc.state == "pending", ok)
				if ok {
					require.Equal(t, d.Event, got.Event)
				}
				rows, err := j.Snapshot()
				require.NoError(t, err)
				if tc.state == "quarantined" {
					require.Equal(t, tc.state, rows[0].State)
				} else if !ok {
					require.Empty(t, rows)
				}
			})
		}
	}
}

func TestJournalSyncWithoutDeliveries(t *testing.T) {
	board := t.TempDir()
	j, err := OpenJournal(filepath.Join(board, "journal"), board)
	require.NoError(t, err)
	path := filepath.Join(board, "foo.md")
	err = j.Replace(path, []byte("old"), []byte("new"), nil, func() error { return nil })
	require.ErrorIs(t, err, os.ErrNotExist, "must sync the replacement before acknowledging it")
}

func TestJournalLostAckAndOrdering(t *testing.T) {
	for _, point := range []string{"before-attempt", "after-attempt", "before-ack", "after-ack"} {
		t.Run(point, func(t *testing.T) {
			board := t.TempDir()
			dir := filepath.Join(board, "journal")
			j, err := OpenJournal(dir, board)
			require.NoError(t, err)
			for _, id := range []string{"one", "two"} {
				require.NoError(t, j.Record([]Delivery{journalDelivery(id)}))
			}
			crash := errors.New("crash")
			j.Checkpoint = func(p string) error {
				if p == point {
					return crash
				}
				return nil
			}
			d, ok, err := j.Claim(time.Now())
			if ok {
				require.Equal(t, "one", d.Event.ID)
				_, other, claimErr := j.Claim(time.Now())
				require.NoError(t, claimErr)
				require.False(t, other)
				var saved Delivery
				saved, err = j.FinishAndReport(d, time.Now(), Outcome{})
				require.Zero(t, saved, "an interrupted save cannot confirm the acknowledgement")
			}
			require.ErrorIs(t, err, crash)
			j, err = OpenJournal(dir, board)
			require.NoError(t, err)
			d, ok, err = j.Claim(time.Now())
			require.NoError(t, err)
			require.True(t, ok)
			if point == "after-ack" {
				require.Equal(t, "two", d.Event.ID)
			} else {
				require.Equal(t, "one", d.Event.ID)
			}
		})
	}
}

func TestJournalRetryAndRedelivery(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	first := journalDelivery("one")
	other := journalDelivery("one")
	other.Subscription = "another/route"
	require.NoError(t, j.Record([]Delivery{first, other, journalDelivery("two")}))
	now := time.Now().UTC()
	for i := 1; i <= maxAttempts; i++ {
		d, ok, err := j.Claim(now)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "one", d.Event.ID)
		require.Equal(t, first.Route, d.Route)
		require.Equal(t, i, d.Attempts)
		saved, err := j.FinishAndReport(d, now, Outcome{Failed: true, RetryAfter: time.Minute})
		require.NoError(t, err)
		if i < maxAttempts {
			require.Equal(t, "pending", saved.State)
			require.Equal(t, now.Add(time.Minute), saved.Next)
		} else {
			require.Equal(t, "failed", saved.State)
			require.Zero(t, saved.Next)
		}
		if i == 1 {
			d, ok, err = j.Claim(now)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, other.Route, d.Route)
			require.NoError(t, j.Finish(d, now, Outcome{}))
		}
		j, err = OpenJournal(dir, board)
		require.NoError(t, err)
		if i < maxAttempts {
			_, ok, err = j.Claim(now.Add(59 * time.Second))
			require.NoError(t, err)
			require.False(t, ok)
		}
		now = now.Add(time.Minute)
	}
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, "failed", rows[0].State)
	require.ErrorIs(t, j.Redeliver(other.Route, "one"), ErrNotRedeliverable)
	require.NoError(t, j.Redeliver(first.Route, "one"))
	require.ErrorIs(t, j.Redeliver(first.Route, "one"), ErrNotRedeliverable)
	d, ok, err := j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, d.Attempts)
	require.Equal(t, "one", d.Event.ID)
	require.NoError(t, j.Finish(d, now, Outcome{}))
	require.NoError(t, j.Reconcile(map[string]string{first.Subscription: "changed"}))
	_, ok, err = j.Claim(now)
	require.NoError(t, err)
	require.False(t, ok)
	rows, err = j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, "quarantined", rows[2].State)
}

func TestJournalLimits(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	err = j.Replace(filepath.Join(board, "foo.md"), nil, []byte("new"), make([]Delivery, maxDeliveries+1), func() error { t.Fatal("overload wrote ticket"); return nil })
	require.ErrorIs(t, err, ErrDeliveryCapacity)
	old := journalDelivery("old")
	require.NoError(t, j.Record([]Delivery{old}))
	require.NoError(t, j.Reconcile(nil))
	require.NoError(t, j.Resolve(old.Route, old.Event.ID, time.Now(), false))
	for i := range retainedRecords + 3 {
		require.NoError(t, j.Record([]Delivery{journalDelivery(fmt.Sprint(i))}))
		d, ok, err := j.Claim(time.Now())
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, j.Finish(d, time.Now(), Outcome{}))
	}
	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, retainedRecords)
	require.Equal(t, "3", rows[0].Event.ID)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{"), 0600))
	_, err = OpenJournal(dir, board)
	require.ErrorContains(t, err, "invalid plugin journal")
}
