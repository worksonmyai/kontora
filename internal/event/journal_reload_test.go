package event

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestJournalPrepareReconcileRollback(t *testing.T) {
	board := t.TempDir()
	dir := filepath.Join(board, "journal")
	j, err := OpenJournal(dir, board)
	require.NoError(t, err)
	failed, pending, retained := journalDelivery("one"), journalDelivery("one"), journalDelivery("one")
	pending.Subscription, retained.Subscription = "ci/reviews", "other/builds"
	require.NoError(t, j.Record([]Delivery{failed, pending, retained}))
	now := time.Now().UTC()
	item, ok, err := j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, j.Finish(item, now, Outcome{Failed: true, Permanent: true}))
	before, err := j.Snapshot()
	require.NoError(t, err)

	finish, err := j.PrepareReconcile(map[string]string{retained.Subscription: retained.Identity})
	require.NoError(t, err)
	require.NotNil(t, finish)
	item, ok, err = j.Claim(now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, retained.Route, item.Route)
	require.NoError(t, j.Finish(item, now, Outcome{}))
	require.NoError(t, finish(false))

	j, err = OpenJournal(dir, board)
	require.NoError(t, err)
	after, err := j.Snapshot()
	require.NoError(t, err)
	require.Len(t, after, 3)
	require.Equal(t, before[:2], after[:2])
	require.Equal(t, "acked", after[2].State)
}
