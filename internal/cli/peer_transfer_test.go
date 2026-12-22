package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

func TestPeerTransferBlocksOfflineMutationAndFolderClaim(t *testing.T) {
	const operation = "abcd1234-1234-4000-8000-0123456789ab"
	const id = "tst-held"
	source, destination := t.TempDir(), t.TempDir()
	cfg := testConfig(source)
	path := filepath.Join(source, id+".md")
	data := []byte("---\nid: tst-held\nstatus: open\n---\n# Original\n")
	require.NoError(t, os.WriteFile(path, data, 0o644))
	repo := store.NewDiskRepo(source)
	st, err := repo.Get(id)
	require.NoError(t, err)
	revision, err := store.Revision(source, id)
	require.NoError(t, err)
	claim := store.TransferRequest{SourceDir: source, DestinationDir: destination, ID: id, Revision: revision}
	for _, dir := range []string{source, destination} {
		require.NoError(t, ticket.SetPeerTransfer(dir, id, operation))
		for _, check := range []func(string, string) (bool, error){store.HasPendingTransfer, store.HasPendingTransferForScan} {
			pending, err := check(dir, id)
			require.NoError(t, err)
			require.True(t, pending)
			pending, err = check(dir, "other")
			require.NoError(t, err)
			require.False(t, pending)
		}
		if dir == source {
			candidates, err := store.NewArchiveDiskRepo(dir).List()
			require.NoError(t, err)
			require.Empty(t, candidates)
			require.ErrorIs(t, repo.Save(st), ticket.ErrPeerTransfer)
			require.ErrorIs(t, Edit(dir, "unused", "tst-h"), ticket.ErrPeerTransfer)
			require.ErrorIs(t, Delete(cfg, "tst-h"), ticket.ErrPeerTransfer)
		}
		_, err := store.Transfer(claim)
		require.ErrorContains(t, err, "pending transfer")
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, data, got)
		require.NoFileExists(t, filepath.Join(destination, id+".md"))
		require.NoError(t, ticket.ClearPeerTransfer(dir, id, operation))
	}
}

func TestDepartedIDCannotDeleteLongerPrefixMatch(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(dir)
	writeTicket(t, dir, "tst-longer.md", "---\nid: tst-longer\nstatus: open\n---\n# Other\n")
	require.NoError(t, ticket.SetPeerTransfer(dir, "tst-long", "abcd1234-1234-4000-8000-0123456789ab"))
	require.ErrorIs(t, Delete(cfg, "tst-long"), ticket.ErrPeerTransfer)
	require.FileExists(t, filepath.Join(dir, "tst-longer.md"))
}
