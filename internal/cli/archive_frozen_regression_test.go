package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

type archiveConfirmReader struct{ change func() }

func (r archiveConfirmReader) Read(p []byte) (int, error) {
	r.change()
	return copy(p, "yes\n"), io.EOF
}

func archiveTestConfig(t *testing.T, dir string) (*config.Config, string) {
	t.Helper()
	cfgPath := writeValidConfig(t, t.TempDir())
	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)
	cfg.SetTicketsDir(dir)
	return cfg, cfgPath
}

type archiveFailingWriter struct {
	failAt int
	writes int
	err    error
}

func (w *archiveFailingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		return len(p) / 2, w.err
	}
	return len(p), nil
}

func TestArchiveRefusesApplyOnOutputFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failAt     int
		yes        bool
		readsInput bool
	}{
		{name: "preview heading with --yes", failAt: 1, yes: true},
		{name: "candidate list with --yes", failAt: 2, yes: true},
		{name: "candidate list before prompt", failAt: 2},
		{name: "confirmation prompt", failAt: 3},
		{name: "confirmation newline", failAt: 4, readsInput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg, _ := archiveTestConfig(t, dir)
			writeTicketAged(t, dir, "reviewed", "done", "", "Reviewed", 40)
			path := filepath.Join(dir, "reviewed.md")
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			outputErr := errors.New("output write failed")
			writer := &archiveFailingWriter{failAt: tc.failAt, err: outputErr}
			read := false
			err = Archive(cfg, writer, ArchiveOpts{Days: 30, Yes: tc.yes, In: archiveConfirmReader{change: func() { read = true }}})
			require.ErrorIs(t, err, outputErr)
			assert.Equal(t, tc.failAt, writer.writes)
			assert.Equal(t, tc.readsInput, read)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}

func TestArchiveFrozenApplyDoesNotAddNewlyEligibleTickets(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := archiveTestConfig(t, dir)
	writeTicketAged(t, dir, "reviewed", "done", "", "Reviewed", 40)
	writeTicketAged(t, dir, "new", "done", "", "Not reviewed", 1)
	var output bytes.Buffer
	err := Archive(cfg, &output, ArchiveOpts{Days: 30, In: archiveConfirmReader{change: func() {
		require.Contains(t, output.String(), "reviewed")
		assert.NotContains(t, output.String(), "Not reviewed")
		// Confirm that the prompt holds neither lock.
		lock, err := os.OpenFile(cfg.DaemonLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
		require.NoError(t, err)
		defer lock.Close()
		require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		require.NoError(t, ticket.WithOfflineWrite(dir, func() error {
			old := time.Now().AddDate(0, 0, -80)
			return os.Chtimes(filepath.Join(dir, "new.md"), old, old)
		}))
	}}})
	require.NoError(t, err)
	assert.Contains(t, output.String(), "Archived 1 ticket.")
	saved, err := ticket.ParseFile(filepath.Join(dir, "reviewed.md"))
	require.NoError(t, err)
	assert.Equal(t, ticket.StatusArchived, saved.Status)
	later, err := ticket.ParseFile(filepath.Join(dir, "new.md"))
	require.NoError(t, err)
	assert.Equal(t, ticket.StatusDone, later.Status)
}

func TestArchiveFrozenPreflightsEveryReviewedFile(t *testing.T) {
	for _, mode := range []string{"raw formatting", "mtime", "different stored ID", "malformed", "missing with longer ID", "symlink", "FIFO"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &config.Config{TicketsDir: dir}
			writeTicketAged(t, dir, "first", "done", "", "First", 40)
			writeTicketAged(t, dir, "second", "done", "", "Second", 40)
			first, second := filepath.Join(dir, "first.md"), filepath.Join(dir, "second.md")
			unmodified, err := os.ReadFile(first)
			require.NoError(t, err)
			raw, err := os.ReadFile(second)
			require.NoError(t, err)
			info, err := os.Stat(second)
			require.NoError(t, err)
			var output bytes.Buffer
			err = Archive(cfg, &output, ArchiveOpts{Days: 30, In: archiveConfirmReader{change: func() {
				switch mode {
				case "raw formatting":
					// The parsed ticket and mtime stay the same. Only the raw bytes change.
					require.NoError(t, os.WriteFile(second, bytes.ReplaceAll(raw, []byte("status: done"), []byte("status:    done")), 0o600))
					require.NoError(t, os.Chtimes(second, info.ModTime(), info.ModTime()))
				case "mtime":
					touched := info.ModTime().Add(time.Hour)
					require.NoError(t, os.Chtimes(second, touched, touched))
				case "different stored ID":
					require.NoError(t, os.WriteFile(second, bytes.ReplaceAll(raw, []byte("id: second"), []byte("id: other")), 0o600))
				case "malformed":
					require.NoError(t, os.WriteFile(second, []byte("broken"), 0o600))
				case "missing with longer ID":
					require.NoError(t, os.Remove(second))
					writeTicketAged(t, dir, "second-other", "done", "", "Longer ID", 90)
				case "symlink":
					target := filepath.Join(t.TempDir(), "outside.md")
					require.NoError(t, os.Rename(second, target))
					require.NoError(t, os.Symlink(target, second))
				case "FIFO":
					require.NoError(t, os.Remove(second))
					require.NoError(t, syscall.Mkfifo(second, 0o600))
				}
			}}})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "second")
			assert.NotContains(t, output.String(), "Archived ")
			after, err := os.ReadFile(first)
			require.NoError(t, err)
			assert.Equal(t, unmodified, after, "preflight must check the second candidate before writing the first")
			if mode == "missing with longer ID" {
				longer, err := ticket.ParseFile(filepath.Join(dir, "second-other.md"))
				require.NoError(t, err)
				assert.Equal(t, ticket.StatusDone, longer.Status)
			}
		})
	}
}

func TestArchivePreviewUsesOnlyExactRegularFiles(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	writeTicketAged(t, dir, "reviewed", "done", "", "Reviewed", 40)
	writeTicketAged(t, outside, "linked", "done", "", "Outside the board", 40)
	require.NoError(t, os.Symlink(filepath.Join(outside, "linked.md"), filepath.Join(dir, "linked.md")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "fifo.md"), 0o600))
	writeTicketAged(t, dir, "mismatch", "done", "", "Wrong ID", 40)
	require.NoError(t, os.Rename(filepath.Join(dir, "mismatch.md"), filepath.Join(dir, "different.md")))
	var output bytes.Buffer
	require.NoError(t, Archive(&config.Config{TicketsDir: dir}, &output, ArchiveOpts{Days: 30, DryRun: true}))
	assert.Contains(t, output.String(), "reviewed")
	assert.NotContains(t, output.String(), "linked")
	assert.NotContains(t, output.String(), "Wrong ID")
}

func TestArchiveFrozenApplyRefusesDaemonStartedDuringPrompt(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := archiveTestConfig(t, dir)
	writeTicketAged(t, dir, "reviewed", "done", "", "Reviewed", 40)
	path := filepath.Join(dir, "reviewed.md")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	err = Archive(cfg, io.Discard, ArchiveOpts{Days: 30, In: archiveConfirmReader{change: func() { holdDaemonLock(t, cfgPath) }}})
	require.ErrorContains(t, err, "daemon lock")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	var output bytes.Buffer
	require.NoError(t, Archive(cfg, &output, ArchiveOpts{Days: 30, DryRun: true}))
	assert.Contains(t, output.String(), "reviewed")
}

func TestArchiveReportsUnusableDaemon(t *testing.T) {
	for _, tc := range []struct {
		name, wantErr string
		webDisabled   bool
		wantPrompt    bool
	}{
		{name: "web API disabled", webDisabled: true, wantErr: "web.enabled is false"},
		{name: "daemon without bulk archive", wantPrompt: true, wantErr: "restart it on the current version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg, cfgPath := archiveTestConfig(t, dir)
			holdDaemonLock(t, cfgPath)
			writeTicketAged(t, dir, "reviewed", "done", "", "Reviewed", 40)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: dir})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			configureTestAPI(cfg, srv)
			cfg.Web.Enabled = new(!tc.webDisabled)

			prompted := false
			err := Archive(cfg, io.Discard, ArchiveOpts{Days: 30, In: archiveConfirmReader{change: func() { prompted = true }}})
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, tc.wantPrompt, prompted)
			got, err := ticket.ParseFile(filepath.Join(dir, "reviewed.md"))
			require.NoError(t, err)
			assert.Equal(t, ticket.StatusDone, got.Status)
		})
	}
}

func TestOfflineTicketWriteHoldsConfigLockDuringMutation(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := archiveTestConfig(t, dir)
	failure := errors.New("write failed")
	err := withOfflineTicketWrite(cfg, "edit ticket prose", func() error {
		return ticket.WithOfflineWrite(dir, func() error {
			lock, err := os.OpenFile(cfg.DaemonLockPath(), os.O_RDWR, 0)
			require.NoError(t, err)
			defer lock.Close()
			require.ErrorIs(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
			return failure
		})
	})
	require.ErrorIs(t, err, failure)
	holdDaemonLock(t, cfgPath)
}
