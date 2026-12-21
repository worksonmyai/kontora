package jobs

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func sampleRecord(s Store) Record {
	now := time.Now().UTC()
	return Record{
		ID: rand.Text(), RequestID: "request", Job: "scan", Plugin: "ci", Status: "queued", Progress: "Starting", Attempt: 1,
		Board: s.Board, Command: "ci/start", Nonce: rand.Text(), Identity: strings.Repeat("b", 64), Digest: strings.Repeat("c", 64),
		Args: json.RawMessage(`{"build":9007199254740993}`), Checkpoint: json.RawMessage(`{"page":"<private>"}`), Created: now, Updated: now, Next: now.Add(time.Hour), Failures: 1,
	}
}

func TestJobStore(t *testing.T) {
	s := Store{LockPath: filepath.Join(t.TempDir(), "owner.lock"), Board: strings.Repeat("0", 64)}
	rows, err := s.List()
	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoDirExists(t, root(s.LockPath))
	r := sampleRecord(s)
	require.NoError(t, s.Save(r))
	path := filepath.Join(s.dir(), r.ID+".json")
	for name, mode := range map[string]os.FileMode{path: 0o600, s.dir(): 0o700, root(s.LockPath): 0o700} {
		info, err := os.Stat(name)
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode().Perm())
	}
	rows, err = s.List()
	require.NoError(t, err)
	require.Equal(t, []Record{r}, rows)
	r.Status, r.Result, r.Checkpoint = "complete", "Passed", nil
	require.NoError(t, s.Save(r))
	got, err := s.Get(r.ID)
	require.NoError(t, err)
	require.Equal(t, r, got)
	require.Error(t, s.Remove("../escape"))
	require.NoError(t, s.Remove(r.ID))
	require.NoFileExists(t, path)
}

func TestJobStoreRejectsUnsafeState(t *testing.T) {
	s := Store{LockPath: filepath.Join(t.TempDir(), "daemon.lock"), Board: strings.Repeat("1", 64)}
	for _, change := range []func(*Record){
		func(r *Record) { r.Board = strings.Repeat("2", 64) },
		func(r *Record) { r.ID = "../escape" },
		func(r *Record) { r.Status = "done" },
		func(r *Record) { r.Progress = "\x1b[31mred" },
		func(r *Record) {
			r.Args = json.RawMessage(`{"key":"` + strings.Repeat("x", pluginwire.MaxResultDataBytes) + `"}`)
		},
		func(r *Record) { r.Checkpoint = json.RawMessage(`{"key":1,"key":2}`) },
	} {
		r := sampleRecord(s)
		change(&r)
		require.Error(t, s.Save(r))
	}
	require.NoDirExists(t, root(s.LockPath))
	require.NoError(t, os.Symlink(t.TempDir(), root(s.LockPath)))
	require.Error(t, s.Save(sampleRecord(s)))
	_, err := Blockers(s.LockPath, "ci", "")
	require.Error(t, err)
	require.NoError(t, os.Remove(root(s.LockPath)))
	r := sampleRecord(s)
	require.NoError(t, s.Save(r))
	path := filepath.Join(s.dir(), r.ID+".json")
	require.NoError(t, os.WriteFile(path, []byte(`{}`), 0o600))
	_, err = Blockers(s.LockPath, "ci", "")
	require.Error(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink("outside", path))
	_, err = s.List()
	require.Error(t, err)
}

func TestJobBlockersAcrossOwnerBoards(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "daemon.lock")
	s := Store{LockPath: lock, Board: strings.Repeat("1", 64)}
	r := sampleRecord(s)
	r.Status = "prepared"
	require.NoError(t, s.Save(r))
	s.Board = strings.Repeat("2", 64)
	other := sampleRecord(s)
	other.Digest = strings.Repeat("d", 64)
	other.Plugin, other.Command, other.Status = "other", "other/start", "paused"
	require.NoError(t, s.Save(other))
	for _, tc := range []struct {
		instance, digest string
		count            int
	}{
		{"ci", other.Digest, 2}, {"ci", r.Digest, 1}, {"", other.Digest, 1}, {"", "", 0}, {"unknown", "", 0},
	} {
		got, err := Blockers(lock, tc.instance, tc.digest)
		require.NoError(t, err)
		require.Len(t, got, tc.count)
		require.NotContains(t, strings.Join(got, " "), "private")
	}
	other.Status = "cancelled"
	require.NoError(t, s.Save(other))
	got, err := Blockers(lock, "other", other.Digest)
	require.NoError(t, err)
	require.Empty(t, got)
}
