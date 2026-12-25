package app

import (
	"crypto/sha256"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// The archive option tests use an in-memory repository and synthetic mtimes.
func archiveForTest(s *Service, opts ArchiveOptions, dryRun bool, now time.Time, stat func(string) (os.FileInfo, error)) (ArchiveResult, error) {
	fingerprint := func(st *StoredTicket) (ArchiveFingerprint, error) {
		info, err := stat(st.FilePath)
		if err != nil {
			return ArchiveFingerprint{}, err
		}
		raw, err := st.Ticket.Marshal()
		if err != nil {
			return ArchiveFingerprint{}, err
		}
		return ArchiveFingerprint{Digest: sha256.Sum256(raw), ModifiedAt: info.ModTime(), Mode: info.Mode()}, nil
	}
	preview, err := s.previewArchive(opts, now, fingerprint)
	if err != nil {
		return ArchiveResult{}, err
	}
	if dryRun {
		return ArchiveResult{Archived: preview.Entries()}, nil
	}
	return s.applyArchive(preview, now, fingerprint)
}

func TestArchiveBulkReportsPartialSave(t *testing.T) {
	stat := func(string) (os.FileInfo, error) {
		return fakeFileInfo{modTime: archiveNow.AddDate(0, 0, -40)}, nil
	}
	for _, tc := range []struct {
		name  string
		apply func(*Service) (ArchiveResult, error)
	}{
		{name: "offline sweep", apply: func(svc *Service) (ArchiveResult, error) {
			return archiveForTest(svc, ArchiveOptions{Days: 30}, false, archiveNow, stat)
		}},
		{name: "daemon request", apply: func(svc *Service) (ArchiveResult, error) {
			return svc.ArchiveTickets([]ArchiveTarget{{ID: "first"}, {ID: "second"}, {ID: "third"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMemRepo()
			for _, id := range []string{"first", "second", "third"} {
				repo.add(id, "---\nid: "+id+"\nstatus: done\n---\n# Reviewed\n")
			}
			saveFailure := errors.New("disk full")
			repo.saveErrFor = map[string]error{"second": saveFailure}
			rt := &spyRuntime{}

			result, err := tc.apply(New(Static(testCfg()), repo, rt))
			require.ErrorIs(t, err, saveFailure)
			assert.ErrorContains(t, err, "saving second")
			assert.ErrorContains(t, result.WithArchived(err), "archived before failure: first: ")
			assert.Equal(t, []string{"first"}, result.IDs())
			assert.Equal(t, []string{"first"}, rt.updated)
			assert.Equal(t, ticket.StatusArchived, repo.tickets["first"].Ticket.Status)
			assert.Equal(t, ticket.StatusDone, repo.tickets["second"].Ticket.Status)
			assert.Equal(t, ticket.StatusDone, repo.tickets["third"].Ticket.Status)
		})
	}
}
