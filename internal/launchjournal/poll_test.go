package launchjournal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestReconciliationRechecksHeldChangedAndNewLaunches(t *testing.T) {
	root := t.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(t, err)
	stopped := Record{TicketID: "tst-old", Generation: "first", State: Stopped}
	debug := Record{TicketID: "tst-shell", Generation: "live", State: DebugShell, Window: tmux.WindowIdentity{WindowID: "@1"}}
	require.NoError(t, j.Replace(nil, stopped))
	require.NoError(t, j.Replace(nil, debug))

	// Simulate scans before and after the timestamp resolution window.
	got, err := j.listForReconciliation(nil, time.Time{})
	require.NoError(t, err)
	require.Equal(t, []Record{debug}, got)
	require.Empty(t, j.stopped.files)
	got, err = j.listForReconciliation(nil, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, []Record{debug}, got)
	require.Len(t, j.stopped.files, 1)
	require.Contains(t, j.stopped.files, stopped.TicketID)
	// With no files old enough to enter the cache, only a hit can keep the stamp.
	got, err = j.listForReconciliation(nil, time.Time{})
	require.NoError(t, err)
	require.Equal(t, []Record{debug}, got)
	require.Contains(t, j.stopped.files, stopped.TicketID)
	got, err = j.List()
	require.NoError(t, err)
	require.ElementsMatch(t, []Record{stopped, debug}, got)
	got, err = j.ListForReconciliation(map[string]bool{stopped.TicketID: true})
	require.NoError(t, err)
	require.ElementsMatch(t, []Record{stopped, debug}, got)

	_, err = j.listForReconciliation(nil, time.Now().Add(time.Minute))
	require.NoError(t, err)
	other, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(t, err)
	replacement := Record{TicketID: stopped.TicketID, Generation: "second", State: Intent}
	fresh := Record{TicketID: "tst-new", Generation: "third", State: Intent}
	require.NoError(t, other.Replace(&stopped, replacement))
	require.NoError(t, other.Replace(nil, fresh))
	require.ErrorIs(t, j.Guard(stopped.TicketID, "", "", ""), ErrReserved)
	require.ErrorIs(t, j.Replace(&stopped, stopped), ErrChanged)
	got, err = j.ListForReconciliation(nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []Record{replacement, fresh, debug}, got)
	require.Empty(t, j.stopped.files)
}

func TestReconciliationRechecksCachedLaunchPath(t *testing.T) {
	for _, change := range []string{"corrupt in place", "replace with same size and mtime", "symlink", "delete"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			j, err := Open(root, root, filepath.Join(root, "lock"))
			require.NoError(t, err)
			r := Record{TicketID: "tst-old", Generation: "first", State: Stopped}
			require.NoError(t, j.Replace(nil, r))
			_, err = j.listForReconciliation(nil, time.Now().Add(time.Minute))
			require.NoError(t, err)
			path := filepath.Join(j.root, j.scope.key(), r.TicketID+".json")
			switch change {
			case "corrupt in place":
				require.NoError(t, os.WriteFile(path, []byte("{"), 0600))
			case "replace with same size and mtime":
				info, err := os.Stat(path)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path+".new", make([]byte, info.Size()), 0600))
				require.NoError(t, os.Chtimes(path+".new", info.ModTime(), info.ModTime()))
				require.NoError(t, os.Rename(path+".new", path))
			case "symlink":
				require.NoError(t, os.Rename(path, path+".backup"))
				require.NoError(t, os.Symlink(path+".backup", path))
			case "delete":
				require.NoError(t, os.Remove(path))
				_, err = j.ListForReconciliation(nil)
				require.NoError(t, err)
				require.Empty(t, j.stopped.files)
				return
			}
			_, err = j.ListForReconciliation(nil)
			require.ErrorContains(t, err, path)
			require.ErrorContains(t, j.Guard("another", "", "", ""), path)
		})
	}
}

func TestReconciliationRechecksForeignEvidenceAndLegacyConflicts(t *testing.T) {
	root := t.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(t, err)
	r := Record{TicketID: "tst-old", State: Stopped, Generation: "first"}
	require.NoError(t, j.Replace(nil, r))
	foreign := j.scope
	foreign.Board += "-elsewhere"
	writeK1Entry(t, j, foreign, entry{Version: 1, Scope: foreign, Record: r})
	dir := filepath.Join(j.root, foreign.key())
	broken := filepath.Join(dir, "tst-broken.json")
	require.NoError(t, os.WriteFile(broken, []byte("{"), 0600))
	_, err = j.listForReconciliation(nil, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, r.TicketID+".json")))
	_, err = j.ListForReconciliation(nil)
	require.ErrorContains(t, err, broken)
	require.NoError(t, os.Remove(broken))

	legacy := j.scope
	legacy.Instance = "old-host"
	r.State = Intent
	writeK1Entry(t, j, legacy, entry{Version: 1, Scope: legacy, Record: r})
	_, err = j.ListForReconciliation(nil)
	require.ErrorIs(t, err, ErrReserved)
}

func BenchmarkReconciliationHistory(b *testing.B) {
	root := b.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(b, err)
	dir := filepath.Join(j.root, j.scope.key())
	require.NoError(b, os.MkdirAll(dir, 0700))
	for i := range 1000 {
		r := Record{TicketID: fmt.Sprintf("tst-%04d", i), State: Stopped, Generation: "first"}
		data, err := json.Marshal(entry{Version: 1, Scope: j.scope, Record: r})
		require.NoError(b, err)
		require.NoError(b, os.WriteFile(filepath.Join(dir, r.TicketID+".json"), data, 0600))
	}
	b.Run("full", func(b *testing.B) {
		for b.Loop() {
			_, err := j.List()
			require.NoError(b, err)
		}
	})
	b.Run("poll", func(b *testing.B) {
		_, err := j.listForReconciliation(nil, time.Now().Add(time.Minute))
		require.NoError(b, err)
		for b.Loop() {
			_, err := j.ListForReconciliation(nil)
			require.NoError(b, err)
		}
	})
}
