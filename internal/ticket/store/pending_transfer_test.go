package store

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPendingTransferRejectsUnsafeRoot(t *testing.T) {
	for _, kind := range []string{"file", "symlink", "dangling symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			pending, err := HasPendingTransferForScan(dir, "held")
			require.NoError(t, err)
			require.False(t, pending)
			root := filepath.Join(dir, transferDirectory)
			switch kind {
			case "file":
				require.NoError(t, os.WriteFile(root, []byte("unsafe"), 0o600))
			case "symlink":
				require.NoError(t, os.Symlink(t.TempDir(), root))
			case "dangling symlink":
				require.NoError(t, os.Symlink(filepath.Join(dir, "missing"), root))
			}
			pending, err = HasPendingTransfer(dir, "held")
			require.Error(t, err)
			assert.False(t, pending)
			pending, err = HasPendingTransferForScan(dir, "held")
			require.Error(t, err)
			assert.False(t, pending)
		})
	}
}

func TestBugHuntT1TransferDiscoveryDistinguishesStraysFromCorruption(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, transferDirectory)
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("metadata"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(root, "empty"), 0o700))
	otherDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(otherDir, "record.json"), []byte("unrelated"), 0o600))
	require.NoError(t, os.Symlink(otherDir, filepath.Join(root, "unrelated-link")))

	blocked, err := RecoverTransfers(dir)
	require.NoError(t, err)
	require.Empty(t, blocked)
	pending, err := HasPendingTransfer(dir, "held")
	require.NoError(t, err)
	require.False(t, pending)

	for _, tc := range []struct {
		name   string
		create func(string) error
	}{
		{"non-directory transaction", func(txn string) error { return os.WriteFile(txn, nil, 0o600) }},
		{"symlink transaction", func(txn string) error { return os.Symlink(t.TempDir(), txn) }},
		{"symlink record", func(txn string) error {
			if err := os.Mkdir(txn, 0o700); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(otherDir, "record.json"), filepath.Join(txn, "record.json"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			txn := filepath.Join(root, "transfer-"+hex.EncodeToString([]byte("held"))+"-fixture")
			require.NoError(t, tc.create(txn))
			t.Cleanup(func() { require.NoError(t, os.RemoveAll(txn)) })
			blocked, err := RecoverTransfers(dir)
			require.Error(t, err)
			assert.Equal(t, map[string]bool{"held": true}, blocked)
			_, err = HasPendingTransfer(dir, "held")
			require.Error(t, err)
			pending, err := HasPendingTransfer(dir, "other")
			require.NoError(t, err)
			assert.False(t, pending)
		})
	}
}

func TestPendingTransferAdmission(t *testing.T) {
	for _, tc := range []struct {
		name    string
		record  bool
		id      string
		refused bool
		token   string
	}{
		{name: "unrecorded staging", id: "held"},
		{name: "corrupt record", record: true, id: "held", refused: true},
		{name: "unrelated corrupt transfer", record: true, id: "other"},
		{name: "unidentified corrupt transfer", record: true, id: "other", token: "unidentified", refused: true},
		{name: "unidentified staging", id: "other", token: "unidentified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			token := tc.token
			if token == "" {
				token = "transfer-" + hex.EncodeToString([]byte("held")) + "-test"
			}
			txn := filepath.Join(dir, transferDirectory, token)
			require.NoError(t, os.MkdirAll(txn, 0o700))
			if tc.record {
				require.NoError(t, os.WriteFile(filepath.Join(txn, "record.json"), []byte("invalid"), 0o600))
			}
			pending, err := HasPendingTransfer(dir, tc.id)
			assert.False(t, pending)
			if tc.refused {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
