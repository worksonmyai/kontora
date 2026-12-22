package ticket

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerTransferAdmission(t *testing.T) {
	const departure = "abcd1234-1234-4000-8000-0123456789ab"
	const arrival = "abcd1234-1234-4000-8000-0123456789ac"
	dir := t.TempDir()
	path := filepath.Join(dir, "held.md")
	data := []byte("---\nid: held\nstatus: open\n---\n# Original\n")
	require.NoError(t, ClearPeerTransfer(dir, "held", departure))
	require.NoError(t, SetPeerTransfer(dir, "held", departure))
	require.NoError(t, CheckBoardControl(dir))
	require.ErrorIs(t, CreateOffline(path, data), ErrPeerTransfer)
	require.ErrorIs(t, WriteOffline(path, data), ErrPeerTransfer)
	require.ErrorIs(t, SetNoteReaction(dir, "held", "n", ":)", "actor", true), ErrPeerTransfer)
	require.ErrorIs(t, RemoveNoteSidecar(dir, "held"), ErrPeerTransfer)
	require.NoFileExists(t, path)
	require.NoFileExists(t, filepath.Join(dir, "held.notes.json"))
	require.NoError(t, CreateOffline(filepath.Join(dir, "other.md"), []byte("---\nid: other\n---\n# Other\n")))

	require.NoError(t, SetPeerTransfer(dir, "held", arrival))
	require.Error(t, ClearPeerTransfer(dir, "held", departure))
	require.ErrorIs(t, CheckPeerTransfer(dir, "held"), ErrPeerTransfer)
	require.NoError(t, ClearPeerTransfer(dir, "held", arrival))
	require.NoError(t, ClearPeerTransfer(dir, "held", arrival))
	require.NoError(t, CreateOffline(path, data))
}

func TestPeerTransferUnsafeMarkers(t *testing.T) {
	const operation = "abcd1234-1234-4000-8000-0123456789ab"
	dir := t.TempDir()
	require.Error(t, SetPeerTransfer(dir, "../escape", operation))
	require.Error(t, SetPeerTransfer(dir, "held", "bad"))
	root := filepath.Join(dir, peerMarkerDir)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, root))
	require.Error(t, CheckPeerTransfer(dir, "held"))
	require.Error(t, SetPeerTransfer(dir, "held", operation))
	require.Error(t, ClearPeerTransfer(dir, "held", operation))
	require.NoFileExists(t, filepath.Join(outside, "held"))
	require.NoError(t, os.Remove(root))
	require.NoError(t, os.Mkdir(root, 0o700))
	target := filepath.Join(outside, "marker")
	require.NoError(t, os.WriteFile(target, []byte(operation), 0o600))
	require.NoError(t, os.Symlink(target, filepath.Join(root, "held")))
	require.Error(t, ClearPeerTransfer(dir, "held", operation))
	require.Error(t, SetPeerTransfer(dir, "held", operation))
	require.Error(t, CheckPeerTransfer(dir, "held"))
	require.NoError(t, CheckPeerTransfer(dir, "other"))
}
