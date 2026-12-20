package ticket

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkCheckOrdinaryWrite(b *testing.B) {
	dir := b.TempDir()
	body := strings.Repeat("Check the response and write a regression test for the missing field.\n", 32)
	for i := range 2332 {
		id := fmt.Sprintf("task-%04d", i)
		data := fmt.Appendf(nil, "---\nid: %s\nstatus: archived\nkontora: true\ncreated: 2026-03-05T23:29:44Z\npath: /example/repository\nhistory:\n  - stage: code\n    exit_code: 0\n    summary: Added tests.\n---\n# Ticket\n%s", id, body)
		require.NoError(b, os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600))
	}
	b.Run("Cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ordinaryDigests.Lock()
			clear(ordinaryDigests.seen)
			ordinaryDigests.Unlock()
			require.NoError(b, CheckOrdinaryWrite(dir))
		}
	})
	b.Run("Warm", func(b *testing.B) {
		require.NoError(b, CheckOrdinaryWrite(dir))
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, CheckOrdinaryWrite(dir))
		}
	})
}

func TestOrdinaryWriteRechecksMarkdown(t *testing.T) {
	dir := t.TempDir()
	for i := range 40 {
		id := fmt.Sprintf("task-%02d", i)
		data := fmt.Appendf(nil, "---\nid: %s\nstatus: archived\n---\n# Ticket\n", id)
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600))
	}
	const original = "---\nid: task-08\ncustom1: null\n---\n# Copy\n"
	path := filepath.Join(dir, "task-08 2.md")
	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, CheckOrdinaryWrite(dir))
	for _, key := range []string{"managed", `"manag\u0065d"`, "'managed'"} {
		changed := strings.Replace(original, "custom1", key, 1)
		require.NoError(t, os.WriteFile(path, []byte(changed), 0o600))
		require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
		require.ErrorIs(t, CheckOrdinaryWrite(dir), ErrManaged)
		require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
		require.NoError(t, CheckOrdinaryWrite(dir))
	}
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(filepath.Join(dir, "task-08.md"), path))
	require.ErrorIs(t, CheckOrdinaryWrite(dir), syscall.ELOOP)
	require.NoError(t, os.Remove(path))
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	require.ErrorContains(t, CheckOrdinaryWrite(dir), "unsafe nonregular ticket file")
}

func TestRoutingStillChecksImportedTickets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "other.md")
	require.NoError(t, os.WriteFile(path, []byte("---\nid: other\nmanaged: {}\n---\n# Imported\n"), 0o600))
	_, err := LockOrdinaryRouting(dir)
	require.ErrorIs(t, err, ErrManaged)
	_, err = LockTransferSource(dir)
	require.ErrorIs(t, err, ErrManaged)
	require.NoError(t, os.Remove(path))
	release, err := LockOrdinaryPreflight(dir)
	require.NoError(t, err)
	defer release()
	_, err = LockTransferSource(dir)
	require.ErrorIs(t, err, ErrManaged)
}

func TestOrdinaryWriteReportsFirstErrorInFileOrder(t *testing.T) {
	dir := t.TempDir()
	for i := range 40 {
		id := fmt.Sprintf("task-%02d", i)
		text := "not a ticket"
		if i >= 5 {
			text = "---\nid: " + id + "\nmanaged: {}\n---\n# Ticket\n"
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(text), 0o600))
	}
	for range 10 {
		err := CheckOrdinaryWrite(dir)
		require.ErrorIs(t, err, ErrManaged)
		require.ErrorContains(t, err, "task-05")
	}
}
