package event

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func journalBatch(start, count int) []Delivery {
	rows := make([]Delivery, count)
	for i := range rows {
		rows[i] = journalDelivery(fmt.Sprint(start + i))
	}
	return rows
}

func TestJournalPendingCapacity(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	now := time.Now().UTC()
	failed := journalDelivery("failed")
	require.NoError(t, j.Record([]Delivery{failed}))
	d, ok, err := j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, j.Finish(d, now, Outcome{Failed: true, Permanent: true}))

	for i := 0; i < 4096; i += 1024 {
		batch := journalBatch(i, 1024)
		if i == 0 {
			batch[1].Subscription = "other/builds"
			batch[2].Subscription = "other/builds"
		}
		require.NoError(t, j.Record(batch))
	}
	d, ok, err = j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, j.Finish(d, now, Outcome{Failed: true, RetryAfter: time.Hour}))
	active, ok, err := j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "other/builds", active.Subscription)
	routes := map[string]string{failed.Subscription: failed.Identity}
	finish, err := j.PrepareReconcile(routes)
	require.NoError(t, err)
	require.NotNil(t, finish)
	require.ErrorIs(t, j.Record([]Delivery{journalDelivery("during-reload")}), ErrDeliveryCapacity)
	_, err = j.Admit("publisher", "request", "hash", []Delivery{journalDelivery("during-reload")})
	require.ErrorIs(t, err, ErrDeliveryCapacity)
	require.ErrorIs(t, j.Redeliver(failed.Route, failed.Event.ID), ErrDeliveryCapacity)
	require.NoError(t, finish(false))
	require.ErrorIs(t, j.Record([]Delivery{journalDelivery("extra")}), ErrDeliveryCapacity)
	require.ErrorIs(t, j.Redeliver(failed.Route, failed.Event.ID), ErrDeliveryCapacity)
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 4097)
	require.Equal(t, "failed", rows[0].State)
	require.Equal(t, 1, rows[0].Attempts)
	require.Equal(t, now.Add(time.Hour), rows[1].Next)

	require.NoError(t, j.Finish(active, now, Outcome{}))
	require.NoError(t, j.Redeliver(failed.Route, failed.Event.ID))
	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	require.ErrorIs(t, j.Record([]Delivery{journalDelivery("extra")}), ErrDeliveryCapacity)
	d, ok, err = j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, failed.Event.ID, d.Event.ID)
	require.Equal(t, 1, d.Attempts)

	finish, err = j.PrepareReconcile(routes)
	require.NoError(t, err)
	require.NotNil(t, finish)
	require.NoError(t, finish(true))
	require.NoError(t, j.Record([]Delivery{journalDelivery("after-reload")}))
	require.ErrorIs(t, j.Record([]Delivery{journalDelivery("extra")}), ErrDeliveryCapacity)
}

func TestJournalUnfinishedRowCapacity(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	for i := range 7 {
		batch := journalBatch(i*1024, 1024)
		for k := range batch {
			batch[k].State = "failed"
			if i == 0 {
				batch[k].State = "acked"
			}
		}
		if i == 0 {
			batch[0].State, batch[1].State = "quarantined", "quarantined"
			batch[0].Reason, batch[1].Reason = "ambiguous ticket replacement", "ambiguous ticket replacement"
		}
		require.NoError(t, j.save(record{Sequence: uint64(i + 1), Deliveries: batch}, "commit"))
	}
	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	require.NoError(t, j.Record(journalBatch(7168, 1024)))
	extra := []Delivery{journalDelivery("extra")}
	err = j.Replace(filepath.Join(board, "foo.md"), nil, []byte("new"), extra, func() error {
		t.Fatal("full journal wrote a ticket")
		return nil
	})
	require.ErrorIs(t, err, ErrDeliveryCapacity)
	route := extra[0].Route
	require.NoError(t, j.Redeliver(route, "1024"), "redelivery reuses a row")
	require.NoError(t, j.Resolve(route, "0", time.Now(), false))
	require.ErrorIs(t, j.Record(extra), ErrDeliveryCapacity, "the second quarantine still needs the entire record")
	require.NoError(t, j.Resolve(route, "1", time.Now(), false))
	require.NoError(t, j.Record(journalBatch(8192, 1024)))

	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	require.ErrorIs(t, j.Record(extra), ErrDeliveryCapacity)
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 8192+1024)
	require.Equal(t, "cancelled", rows[0].State)
	require.Equal(t, "cancelled", rows[1].State)
	require.Equal(t, "acked", rows[2].State)
	require.Equal(t, "pending", rows[1024].State)
	require.Equal(t, "failed", rows[1025].State)
}

func TestJournalOpenOverCapacity(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	for i := range 9 {
		batch := journalBatch(i*1024, 1024)
		for k := range batch {
			batch[k].State = "pending"
		}
		require.NoError(t, j.save(record{Sequence: uint64(i + 1), Deliveries: batch}, "commit"))
	}
	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	require.ErrorIs(t, j.Record([]Delivery{journalDelivery("extra")}), ErrDeliveryCapacity)
	rows, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, 9*1024)
	d, ok, err := j.Claim(time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "0", d.Event.ID)
}
