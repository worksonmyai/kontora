package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestDelete_RemovesFile(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-001.md", `---
id: tst-001
status: open
---
# Ticket
`)

	require.NoError(t, Delete(&config.Config{TicketsDir: dir}, "tst-001"))

	_, err := os.Stat(filepath.Join(dir, "tst-001.md"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestDelete_PrefixMatch(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-001.md", `---
id: tst-001
status: open
---
# Ticket
`)

	require.NoError(t, Delete(&config.Config{TicketsDir: dir}, "tst"))

	_, err := os.Stat(filepath.Join(dir, "tst-001.md"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestDelete_RefusesActionReservation(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-001.md", `---
id: tst-001
status: human_review
action_run:
  id: act-00000000000000aa
  state: recovery_required
---
# Ticket
`)

	err := Delete(&config.Config{TicketsDir: dir}, "tst-001")
	require.ErrorIs(t, err, ticket.ErrActionReserved)
	assert.FileExists(t, filepath.Join(dir, "tst-001.md"))
}

func TestDelete_NotFound(t *testing.T) {
	dir := t.TempDir()
	require.Error(t, Delete(&config.Config{TicketsDir: dir}, "nonexistent"))
}

func TestDelete_RevokesAttachedFiles(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{TicketsDir: dir, AttachmentsDir: t.TempDir(), LogsDir: t.TempDir()}
	logs := filepath.Join(cfg.LogsDir, "tst-001")
	for _, path := range []string{
		"files/inv/handoff/a.zip", "results/inv.json", "results/inv.json.files/artifacts-0",
		"results/inv.json.artifact/.capture-123/documents-0",
		"actions/act-1/result.json.files/documents-0", "actions/act-1/agent.log",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(logs, path)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(logs, path), []byte("x"), 0o600))
	}
	identity, err := config.DirectoryIdentity(dir)
	require.NoError(t, err)
	files, err := attachments.Open(cfg.AttachmentsDir, identity)
	require.NoError(t, err)
	data := []byte("PK\x03\x04")
	sum := sha256.Sum256(data)
	meta := attachments.Meta{Name: "a.zip", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	staged, err := files.Stage(bytes.NewReader(data), meta, time.Now())
	require.NoError(t, err)
	published, err := files.Publish("tst-001", "gen", map[string]attachments.Staged{"handoff": staged}, time.Now())
	require.NoError(t, err)
	writeTicket(t, dir, "tst-001.md", "---\nid: tst-001\nstatus: open\n---\n# Ticket\n")

	require.NoError(t, Delete(cfg, "tst-001"))

	_, err = files.Path("tst-001", "gen", published["handoff"].ID, meta)
	assert.ErrorIs(t, err, attachments.ErrNotFound)
	for _, gone := range []string{
		"files", "results/inv.json.files", "results/inv.json.artifact",
		"actions/act-1/result.json.files",
	} {
		assert.NoDirExists(t, filepath.Join(logs, gone))
	}
	assert.FileExists(t, filepath.Join(logs, "results/inv.json"), "result records and logs stay")
	assert.FileExists(t, filepath.Join(logs, "actions/act-1/agent.log"))
}
