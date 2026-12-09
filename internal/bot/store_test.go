package bot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryRevisionAndUndo(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store := NewStore(root)
	source := Source{ThreadID: "chat", Turn: 1}
	first, err := store.WriteMemory("scout", 0, "first rule", source)
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.Revision)
	require.Equal(t, source, first.Source)

	errs := make(chan error, 2)
	for _, edit := range []string{"edit A", "edit B"} {
		go func() {
			_, err := store.WriteMemory("scout", first.Revision, edit, source)
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if a == nil {
		a, b = b, a
	}
	require.ErrorIs(t, a, ErrConflict)
	require.NoError(t, b)

	store = NewStore(root)
	state, err := store.Load("scout")
	require.NoError(t, err)
	require.Len(t, state.Memory, 2)
	other, err := store.Load("scribe")
	require.NoError(t, err)
	require.Empty(t, other.Memory)
	undo, err := store.UndoMemory("scout", 2, 1)
	require.NoError(t, err)
	require.Equal(t, uint64(3), undo.Revision)
	require.Equal(t, first.Text, undo.Text)
	fi, err := os.Stat(filepath.Join(root, "bot-scout.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

func TestStoreRejectsUnsafeLockFiles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(t *testing.T, path string)
	}{
		{"symlink", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "other-lock")
			require.NoError(t, os.WriteFile(target, nil, 0o600))
			require.NoError(t, os.Symlink(target, path))
		}},
		{"public file", func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(path, nil, 0o600))
			require.NoError(t, os.Chmod(path, 0o644))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.create(t, filepath.Join(root, ".owner.lock"))
			lock, err := NewStore(root).Lock()
			require.Error(t, err)
			require.Nil(t, lock)
		})
	}
}

func TestProfileDeletionPersists(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store := NewStore(root)
	require.NoError(t, store.Reconcile([]string{"scout"}, false))
	require.NoError(t, store.Reconcile(nil, true))
	require.NoError(t, store.Reconcile([]string{"scout"}, false))
	require.NoError(t, store.Reconcile([]string{"scribe"}, false))
	store = NewStore(root)
	require.ErrorIs(t, store.Reconcile([]string{"scout"}, false), ErrConflict)
	require.NoError(t, store.Reconcile([]string{"scribe"}, false))
}
