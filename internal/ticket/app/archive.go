package app

import (
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// archivableStatuses are the closed statuses the sweep accepts as input.
var archivableStatuses = map[ticket.Status]bool{
	ticket.StatusDone:         true,
	ticket.StatusCancelled:    true,
	ticket.StatusLegacyClosed: true,
}

// ArchiveOptions controls the archive use-case.
type ArchiveOptions struct {
	// Days is the age threshold. A ticket is eligible only when its file mtime
	// is at or before now-Days. Must be >= 1.
	Days int
	// Path, when set, limits the run to tickets whose repository path is this
	// one. Both sides are compared after tilde expansion and cleaning, and only
	// the complete path matches, as in config.ProjectFor.
	Path string
	// Project names a configured project whose path to filter on. It selects
	// the same tickets as Path and may not be combined with it.
	Project string
	// Status, when set, narrows the run to one closed status: done, cancelled,
	// or the legacy closed. Empty means all three.
	Status ticket.Status
}

// ArchiveEntry describes one ticket an archive run selected.
type ArchiveEntry struct {
	ID string
	// Title is the first markdown heading of the body, empty when there is none.
	Title string
	// Path is the ticket's repository path, empty when the ticket has no path
	// field.
	Path string
	// Status is the closed status the ticket had before the run: done,
	// cancelled, or legacy closed.
	Status ticket.Status
}

// ArchiveResult holds successful writes, even when a later save fails.
type ArchiveResult struct {
	Archived []ArchiveEntry // in save order, epics first
}

// IDs returns the archived ticket IDs, in the order of Archived.
func (r ArchiveResult) IDs() []string {
	if len(r.Archived) == 0 {
		return nil
	}
	ids := make([]string, len(r.Archived))
	for i, e := range r.Archived {
		ids[i] = e.ID
	}
	return ids
}

// WithArchived adds the tickets already archived to an error from a later save.
func (r ArchiveResult) WithArchived(err error) error {
	if len(r.Archived) == 0 {
		return err
	}
	return fmt.Errorf("archived before failure: %s: %w", strings.Join(r.IDs(), ", "), err)
}

// ArchiveFingerprint identifies the bytes and metadata of a regular ticket file.
type ArchiveFingerprint struct {
	Digest     [sha256.Size]byte
	ModifiedAt time.Time
	Mode       os.FileMode
}

func (f ArchiveFingerprint) Matches(other ArchiveFingerprint) bool {
	return f.Digest == other.Digest && f.Mode == other.Mode && f.ModifiedAt.Equal(other.ModifiedAt)
}

// Revision is an opaque form of the fingerprint for the daemon API.
func (f ArchiveFingerprint) Revision() string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%x %d %d", f.Digest, f.ModifiedAt.UnixNano(), f.Mode)))
}

type archiveCandidate struct {
	entry       ArchiveEntry
	fingerprint ArchiveFingerprint
}

// ArchivePreview holds the exact files the sweep can apply. The rendered
// entries are copies, so callers cannot change the approved set.
type ArchivePreview struct {
	candidates []archiveCandidate
}

func (p ArchivePreview) Entries() []ArchiveEntry {
	entries := make([]ArchiveEntry, len(p.candidates))
	for i, candidate := range p.candidates {
		entries[i] = candidate.entry
	}
	return entries
}

// Targets returns the reviewed tickets in the form ArchiveTickets accepts.
func (p ArchivePreview) Targets() []ArchiveTarget {
	targets := make([]ArchiveTarget, len(p.candidates))
	for i, candidate := range p.candidates {
		targets[i] = ArchiveTarget{ID: candidate.entry.ID, Revision: candidate.fingerprint.Revision()}
	}
	return targets
}

func (s *Service) PreviewArchive(opts ArchiveOptions) (ArchivePreview, error) {
	return s.previewArchive(opts, time.Now(), archiveFingerprint)
}

func (s *Service) ApplyArchive(preview ArchivePreview) (ArchiveResult, error) {
	return s.applyArchive(preview, time.Now(), archiveFingerprint)
}

func archiveFingerprint(st *StoredTicket) (ArchiveFingerprint, error) {
	if st.ArchiveFingerprint == nil {
		return ArchiveFingerprint{}, fmt.Errorf("missing exact file snapshot for %s", st.FilePath)
	}
	return *st.ArchiveFingerprint, nil
}

// archivePath resolves the repository path an archive run filters on. An
// unknown project name is an error rather than a run that matches nothing,
// since a typo would otherwise look like "no tickets are old enough".
func (s *Service) archivePath(opts ArchiveOptions) (string, error) {
	path, err := s.cfg().ResolveFilterPath(opts.Path, opts.Project)
	if err != nil {
		return "", fmt.Errorf("archive: %w", err)
	}
	return path, nil
}

type archiveFingerprintReader func(*StoredTicket) (ArchiveFingerprint, error)

func (s *Service) previewArchive(opts ArchiveOptions, now time.Time, fingerprint archiveFingerprintReader) (ArchivePreview, error) {
	if opts.Days < 1 {
		return ArchivePreview{}, fmt.Errorf("archive: days must be a positive number, got %d", opts.Days)
	}
	if opts.Status != "" && !archivableStatuses[opts.Status] {
		return ArchivePreview{}, fmt.Errorf("archive: status must be %s, %s or %s, got %q",
			ticket.StatusDone, ticket.StatusCancelled, ticket.StatusLegacyClosed, opts.Status)
	}
	filterPath, err := s.archivePath(opts)
	if err != nil {
		return ArchivePreview{}, err
	}

	cutoff := now.AddDate(0, 0, -opts.Days)
	wantPath := config.NormalizeRepoPath(filterPath)
	stored, err := s.repo.List()
	if err != nil {
		return ArchivePreview{}, err
	}

	var preview ArchivePreview
	for _, st := range stored {
		t := st.Ticket
		if !ticket.IsSafeID(t.ID) || !ticket.IsCanonicalPath(st.FilePath, t.ID) || !archivableStatuses[t.Status] {
			continue
		}
		if opts.Status != "" && t.Status != opts.Status || t.ActionRun != nil {
			continue
		}
		if wantPath != "" && config.NormalizeRepoPath(t.Path) != wantPath {
			continue
		}
		snapshot, err := fingerprint(st)
		if err != nil {
			return ArchivePreview{}, err
		}
		if snapshot.ModifiedAt.After(cutoff) {
			continue
		}
		preview.candidates = append(preview.candidates, archiveCandidate{
			entry:       ArchiveEntry{ID: t.ID, Title: t.Title(), Path: t.Path, Status: t.Status},
			fingerprint: snapshot,
		})
	}
	slices.SortFunc(preview.candidates, func(a, b archiveCandidate) int {
		return strings.Compare(a.entry.ID, b.entry.ID)
	})
	return preview, nil
}

func (s *Service) applyArchive(preview ArchivePreview, now time.Time, fingerprint archiveFingerprintReader) (ArchiveResult, error) {
	candidates := make(map[string]archiveCandidate, len(preview.candidates))
	ids := make([]string, len(preview.candidates))
	for i, candidate := range preview.candidates {
		ids[i] = candidate.entry.ID
		candidates[candidate.entry.ID] = candidate
	}
	return s.archiveBatch(ids, now, func(repo MutationRepository, id string) (*StoredTicket, error) {
		st, err := repo.Get(id)
		if err != nil {
			return nil, fmt.Errorf("archive preview changed for %s: %w; run archive again", id, err)
		}
		current, err := fingerprint(st)
		if err != nil {
			return nil, err
		}
		candidate := candidates[id]
		if st.Ticket.ID != id || !ticket.IsCanonicalPath(st.FilePath, id) || st.Ticket.Status != candidate.entry.Status || !current.Matches(candidate.fingerprint) {
			return nil, archivePreviewChanged(id)
		}
		return st, nil
	})
}

func archivePreviewChanged(id string) error {
	return fmt.Errorf("%w: archive preview changed for %s; run archive again", ErrInvalidState, id)
}

// ArchiveTarget names one ticket for ArchiveTickets. An empty Revision accepts
// the current file.
type ArchiveTarget struct {
	ID       string
	Revision string
}

// ArchiveTickets archives closed tickets of any age. It checks all of them
// before the first save, so one refusal leaves every file unchanged.
func (s *Service) ArchiveTickets(targets []ArchiveTarget) (ArchiveResult, error) {
	revisions := make(map[string]string, len(targets))
	ids := make([]string, len(targets))
	for i, target := range targets {
		ids[i] = target.ID
		revisions[target.ID] = target.Revision
	}
	return s.archiveBatch(ids, time.Now(), func(repo MutationRepository, id string) (*StoredTicket, error) {
		st, err := repo.Get(id)
		if err != nil {
			return nil, fmt.Errorf("ticket %s: %w", id, err)
		}
		if want := revisions[id]; want != "" {
			current, err := archiveFingerprint(st)
			if err != nil {
				return nil, err
			}
			if current.Revision() != want {
				return nil, archivePreviewChanged(id)
			}
		}
		// An editor does not take the board lock and can still write before the save.
		st.GuardFile = true
		return st, nil
	})
}

func (s *Service) archiveBatch(ids []string, now time.Time, read func(MutationRepository, string) (*StoredTicket, error)) (ArchiveResult, error) {
	var result ArchiveResult
	if len(ids) == 0 {
		return result, nil
	}
	err := s.repo.WithMutation(func(repo MutationRepository) error {
		ready := make([]*StoredTicket, 0, len(ids))
		entries := make([]ArchiveEntry, 0, len(ids))
		for _, id := range ids {
			st, err := read(repo, id)
			if err != nil {
				return err
			}
			t := st.Ticket
			if err := ordinary(st); err != nil {
				return err
			}
			if err := refuseAction(t, "archive"); err != nil {
				return err
			}
			if err := requireArchivable(t); err != nil {
				return err
			}
			entries = append(entries, ArchiveEntry{ID: t.ID, Title: t.Title(), Path: t.Path, Status: t.Status})
			if err := setArchiveFields(t, t.Status, now, ArchivedBySweep, ""); err != nil {
				return fmt.Errorf("archiving %s: %w", id, err)
			}
			ready = append(ready, st)
		}
		// Archiving a child makes the daemon rewrite its parent epic, unless the
		// epic is already archived.
		for _, epics := range []bool{true, false} {
			for i, st := range ready {
				if (st.Ticket.Kind == ticket.KindEpic) != epics {
					continue
				}
				if err := repo.Save(st); err != nil {
					return fmt.Errorf("saving %s: %w", st.Ticket.ID, err)
				}
				result.Archived = append(result.Archived, entries[i])
			}
		}
		return nil
	})
	for _, entry := range result.Archived {
		s.runtime.ReconcileDependencies(entry.ID)
		s.runtime.BroadcastUpdated(entry.ID)
	}
	return result, err
}

func requireArchivable(t *ticket.Ticket) error {
	if archivableStatuses[t.Status] {
		return nil
	}
	return fmt.Errorf("%w: cannot archive ticket %s in status %s (only %s, %s or %s can be archived)",
		ErrInvalidState, t.ID, t.Status, ticket.StatusDone, ticket.StatusCancelled, ticket.StatusLegacyClosed)
}

// The values archived_by carries, naming which surface archived the ticket.
const (
	ArchivedBySweep = "sweep"
	ArchivedByWeb   = "web"
)

// setArchiveFields writes status: archived plus the four-field archive stamp.
// from is the closed status the ticket is leaving, which a restore writes back.
func setArchiveFields(t *ticket.Ticket, from ticket.Status, at time.Time, by, note string) error {
	fields := []struct {
		key   string
		value any
	}{
		{"status", string(ticket.StatusArchived)},
		{"archived_from", string(from)},
		{"archived_at", at.UTC()},
		{"archived_by", by},
	}
	for _, f := range fields {
		if err := t.SetField(f.key, f.value); err != nil {
			return fmt.Errorf("setting %s: %w", f.key, err)
		}
	}
	// An absent note is no note, not an empty one: the rail renders the section
	// only when the field is there.
	if note == "" {
		return t.DeleteField("archive_note")
	}
	return t.SetField("archive_note", note)
}

// ArchiveTicket archives one closed ticket on purpose, recording the status it
// held, when, who asked (by) and an optional note. Unlike the sweep it ignores
// the ticket's age. A ticket in any other status is refused rather than
// archived, so the board cannot lose a ticket that is still being worked on.
func (s *Service) ArchiveTicket(id, note, by string) (Result, error) {
	return s.archiveTicket(id, note, by, time.Now())
}

func (s *Service) archiveTicket(id, note, by string, now time.Time) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) {
		st, err := scoped.mutationTicket(id)
		if err != nil {
			return Result{}, err
		}

		t := st.Ticket
		if err := refuseAction(t, "archive"); err != nil {
			return Result{}, err
		}
		if err := requireArchivable(t); err != nil {
			return Result{}, err
		}

		if err := setArchiveFields(t, t.Status, now, by, note); err != nil {
			return Result{}, err
		}
		if err := scoped.repo.Save(st); err != nil {
			return Result{}, err
		}

		scoped.runtime.ReconcileDependencies(id)
		scoped.runtime.BroadcastUpdated(id)
		return Result{ID: id, Status: string(ticket.StatusArchived)}, nil
	})
}

// RestoreTicket returns an archived ticket to the status it held before, and
// removes the archive stamp. A ticket archived before the stamp existed, or one
// whose archived_from names a status the config no longer maps to a board
// column, restores to done: stranding it in archived with no way out would be
// worse than putting it in the wrong column.
func (s *Service) RestoreTicket(id string) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) {
		st, err := scoped.mutationTicket(id)
		if err != nil {
			return Result{}, err
		}

		t := st.Ticket
		if t.Status != ticket.StatusArchived {
			return Result{}, fmt.Errorf("%w: ticket %s is not archived (status %s)", ErrInvalidState, id, t.Status)
		}

		target := t.ArchivedFrom
		if !scoped.cfg().IsBoardStatus(string(target)) {
			target = ticket.StatusDone
		}

		if err := t.SetField("status", string(target)); err != nil {
			return Result{}, fmt.Errorf("setting status: %w", err)
		}
		for _, key := range []string{"archived_from", "archived_at", "archived_by", "archive_note"} {
			if err := t.DeleteField(key); err != nil {
				return Result{}, fmt.Errorf("clearing %s: %w", key, err)
			}
		}
		if err := scoped.repo.Save(st); err != nil {
			return Result{}, err
		}

		scoped.runtime.ReconcileDependencies(id)
		scoped.runtime.BroadcastUpdated(id)
		return Result{ID: id, Status: string(target)}, nil
	})
}
