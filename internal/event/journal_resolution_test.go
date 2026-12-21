package event

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestJournalResolve(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	target, sibling := journalDelivery("one"), journalDelivery("one")
	sibling.Subscription = "other/builds"
	require.NoError(t, j.Record([]Delivery{target, sibling, journalDelivery("two")}))
	now := time.Now().UTC()
	d, ok, err := j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, j.Finish(d, now, Outcome{Failed: true, RetryAfter: time.Hour}))
	require.NoError(t, j.Reconcile(map[string]string{sibling.Subscription: sibling.Identity}))
	want, err := j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, "quarantined", want[0].State)
	require.Equal(t, 1, want[0].Attempts)
	require.NotEmpty(t, want[0].Reason)
	require.Equal(t, now.Add(time.Hour), want[0].Next)

	stale := target.Route
	stale.Identity = "replacement"
	require.ErrorIs(t, j.Resolve(stale, "one", now, false), ErrNotResolvable)
	require.ErrorIs(t, j.Resolve(target.Route, "missing", now, false), ErrNotResolvable)
	require.ErrorIs(t, j.Resolve(target.Route, "one", time.Time{}, false), ErrNotResolvable)
	require.NoError(t, j.Resolve(target.Route, "one", now, false))
	want[0].State, want[0].Next = "cancelled", time.Time{}
	want[0].ResolvedAt, want[0].Resolution = now, "operator reconciled"
	got, err := j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, want, got)

	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	got, err = j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.ErrorIs(t, j.Resolve(target.Route, "one", now, false), ErrNotResolvable)
	require.ErrorIs(t, j.Redeliver(target.Route, "one"), ErrNotRedeliverable)
	d, ok, err = j.Claim(now.Add(2 * time.Hour))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, sibling.Route, d.Route)
	require.NoError(t, j.Finish(d, now, Outcome{}))
	_, ok, err = j.Claim(now.Add(2 * time.Hour))
	require.NoError(t, err)
	require.False(t, ok)

	// A later copy of the event can have the same attempt number.
	require.NoError(t, j.Record([]Delivery{target}))
	d, ok, err = j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, j.Finish(d, now, Outcome{}))
	got, err = j.Snapshot()
	require.NoError(t, err)
	require.Equal(t, want[0], got[0])
	require.Equal(t, "acked", got[len(got)-1].State)
}

func TestJournalResolveRefused(t *testing.T) {
	now := time.Now().UTC()
	target := journalDelivery("one")
	target.State, target.Reason = "quarantined", "subscription removed or changed"
	for _, tc := range []struct {
		name string
		edit func(*Delivery)
	}{
		{"missing subscription", func(d *Delivery) { d.Subscription = "" }},
		{"unqualified subscription", func(d *Delivery) { d.Subscription = "ci" }},
		{"invalid subscription", func(d *Delivery) { d.Subscription = "ci/builds/other" }},
		{"invalid local name", func(d *Delivery) { d.Subscription = "ci/not valid" }},
		{"missing identity", func(d *Delivery) { d.Identity = "" }},
		{"padded identity", func(d *Delivery) { d.Identity = " digest" }},
		{"invalid identity", func(d *Delivery) { d.Identity = "old digest" }},
		{"missing event", func(d *Delivery) { d.Event.ID = "" }},
		{"control character", func(d *Delivery) { d.Event.ID = "a\x00b" }},
		{"missing kind", func(d *Delivery) { d.Event.Kind = "" }},
		{"invalid attempts", func(d *Delivery) { d.Attempts = -1 }},
		{"prior resolution", func(d *Delivery) { d.ResolvedAt = now }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := target
			tc.edit(&d)
			j := Journal{records: []record{{Deliveries: []Delivery{d}}}}
			require.ErrorIs(t, j.Resolve(d.Route, d.Event.ID, now, true), ErrNotResolvable)
			require.Equal(t, d, j.records[0].Deliveries[0])
		})
	}
	t.Run("active", func(t *testing.T) {
		j := Journal{
			records: []record{{Deliveries: []Delivery{target}}},
			active:  map[string]*deliveryClaim{target.Subscription: {eventID: target.Event.ID}},
		}
		require.ErrorIs(t, j.Resolve(target.Route, target.Event.ID, now, true), ErrNotResolvable)
	})
	for _, state := range []string{"pending", "acked", "failed", "quarantined", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			d := target
			d.State = state
			j := Journal{records: []record{{Deliveries: []Delivery{d}}}}
			if state != "quarantined" {
				require.ErrorIs(t, j.Resolve(d.Route, d.Event.ID, now, true), ErrNotResolvable)
			}
			j.records = append(j.records, record{Deliveries: []Delivery{target}})
			require.ErrorIs(t, j.Resolve(d.Route, d.Event.ID, now, true), ErrNotResolvable)
			require.Equal(t, d, j.records[0].Deliveries[0])
			require.Equal(t, target, j.records[1].Deliveries[0])
		})
	}
}

func TestJournalResolveAutomationCompletion(t *testing.T) {
	board := t.TempDir()
	j, err := OpenJournal(filepath.Join(board, "journal"), board)
	require.NoError(t, err)
	d := journalDelivery("completion")
	d.Event.Kind = AutomationCompleted
	require.NoError(t, j.Record([]Delivery{d}))
	require.NoError(t, j.Reconcile(nil))
	require.ErrorIs(t, j.Resolve(d.Route, d.Event.ID, time.Now(), false), ErrNotResolvable)
	require.NoError(t, j.Resolve(d.Route, d.Event.ID, time.Now(), true))
}

func TestJournalResolveInterrupted(t *testing.T) {
	for _, point := range []string{"before-resolve", "after-resolve"} {
		t.Run(point, func(t *testing.T) {
			board := t.TempDir()
			dir := filepath.Join(board, "journal")
			j, err := OpenJournal(dir, board)
			require.NoError(t, err)
			crash := errors.New("power lost")
			j.Checkpoint = func(p string) error {
				if p == point {
					return crash
				}
				return nil
			}
			d := journalDelivery("one")
			require.NoError(t, j.Record([]Delivery{d, journalDelivery("two")}))
			require.NoError(t, j.Reconcile(nil))
			want, err := j.Snapshot()
			require.NoError(t, err)
			now := time.Now().UTC()
			require.ErrorIs(t, j.Resolve(d.Route, "one", now, false), crash)
			require.ErrorIs(t, j.Resolve(d.Route, "two", now, false), crash)
			require.ErrorIs(t, j.Record([]Delivery{journalDelivery("three")}), crash)
			j, err = OpenJournal(dir, board)
			require.NoError(t, err)
			if point == "after-resolve" {
				want[0].State = "cancelled"
				want[0].ResolvedAt, want[0].Resolution = now, "operator reconciled"
			}
			got, err := j.Snapshot()
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}
