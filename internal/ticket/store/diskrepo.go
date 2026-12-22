package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

// DiskRepo reads and writes tickets as markdown files in a directory.
type DiskRepo struct {
	dir              string
	archiveSnapshots bool
}

// NewDiskRepo creates a DiskRepo for the given tickets directory.
// The path is expanded (tilde resolved) on construction.
func NewDiskRepo(ticketsDir string) *DiskRepo {
	return &DiskRepo{dir: config.ExpandTilde(ticketsDir)}
}

// NewArchiveDiskRepo reads only exact regular ticket files and records the
// raw file fingerprints needed by the bulk archive preview and apply.
func NewArchiveDiskRepo(ticketsDir string) *DiskRepo {
	return &DiskRepo{dir: config.ExpandTilde(ticketsDir), archiveSnapshots: true}
}

// Resolve checks the exact file first. A read or identity error on that file
// must not select a different ticket through prefix matching.
func (r *DiskRepo) Resolve(idOrPrefix string) (string, error) {
	if !ticket.IsSafeID(idOrPrefix) {
		return "", fmt.Errorf("unsafe ticket id %q", idOrPrefix)
	}
	// A departed exact ID must not resolve to a different ticket by prefix.
	if err := ticket.CheckPeerTransfer(r.dir, idOrPrefix); err != nil {
		return "", err
	}
	path := filepath.Join(r.dir, idOrPrefix+".md")
	info, err := os.Lstat(path)
	if err == nil {
		// Check the target after detecting the entry so a broken symlink cannot
		// turn into a prefix match.
		if info.Mode()&os.ModeSymlink != 0 {
			info, err = os.Stat(path)
			if err != nil {
				return "", fmt.Errorf("reading ticket %s: %w", idOrPrefix, err)
			}
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("reading ticket %s: %s is not a regular file", idOrPrefix, path)
		}
		st, err := r.Get(idOrPrefix)
		if err != nil {
			return "", err
		}
		if st.Ticket.ID != idOrPrefix {
			return "", fmt.Errorf("ticket file %s has id %q, want %q", path, st.Ticket.ID, idOrPrefix)
		}
		return idOrPrefix, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("reading ticket %s: %w", idOrPrefix, err)
	}

	stored, err := r.List()
	if err != nil {
		return "", err
	}

	var prefixMatches []string
	for _, st := range stored {
		id := st.Ticket.ID
		if id == idOrPrefix {
			return id, nil
		}
		if strings.HasPrefix(id, idOrPrefix) {
			prefixMatches = append(prefixMatches, id)
		}
	}

	return PickPrefixMatch(idOrPrefix, prefixMatches)
}

// PickPrefixMatch returns the single ticket a prefix names. Several matches are
// an error rather than a silent pick of the first one, because the same
// resolution backs `delete` and `cancel`: a prefix that grew ambiguous as
// tickets were added must not quietly act on a different ticket than last time.
func PickPrefixMatch(idOrPrefix string, matches []string) (string, error) {
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("ticket %q not found", idOrPrefix)
	case 1:
		return matches[0], nil
	default:
		sorted := slices.Clone(matches)
		slices.Sort(sorted)
		return "", fmt.Errorf("ticket %q is ambiguous: matches %s", idOrPrefix, strings.Join(sorted, ", "))
	}
}

func (r *DiskRepo) Get(id string) (*app.StoredTicket, error) {
	return r.get(id, r.archiveSnapshots)
}

// GetRegular refuses symlinks and special files even if they replace the ticket after routing admission.
func (r *DiskRepo) GetRegular(id string) (*app.StoredTicket, error) {
	return r.get(id, true)
}

func (r *DiskRepo) get(id string, regularOnly bool) (*app.StoredTicket, error) {
	if !ticket.IsSafeID(id) {
		return nil, fmt.Errorf("unsafe ticket id %q", id)
	}
	path := filepath.Join(r.dir, id+".md")
	if regularOnly {
		st, err := readRegularTicket(path, id, r.archiveSnapshots)
		if err != nil {
			return nil, fmt.Errorf("reading ticket %s: %w", id, err)
		}
		return st, nil
	}
	t, err := ticket.ParseFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading ticket %s: %w", id, err)
	}
	return &app.StoredTicket{Ticket: t, FilePath: path}, nil
}

func (r *DiskRepo) List() ([]*app.StoredTicket, error) {
	paths, err := ticket.ListFiles(r.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var result []*app.StoredTicket
	for _, path := range paths {
		if r.archiveSnapshots {
			id := strings.TrimSuffix(filepath.Base(path), ".md")
			if ticket.CheckPeerTransfer(r.dir, id) != nil {
				continue
			}
			st, err := r.Get(id)
			if err == nil {
				result = append(result, st)
			}
			continue
		}
		t, err := ticket.ParseFile(path)
		if err != nil {
			continue
		}
		if !ticket.IsCanonicalPath(path, t.ID) {
			continue
		}
		result = append(result, &app.StoredTicket{Ticket: t, FilePath: path})
	}
	return result, nil
}

func readRegularTicket(path, id string, snapshot bool) (*app.StoredTicket, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// Do not follow a symlink or block on a FIFO if the file is replaced after Lstat.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s changed while opening it", path)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.ModTime().Equal(after.ModTime()) || opened.Mode() != after.Mode() || int64(len(raw)) != after.Size() {
		return nil, fmt.Errorf("%s changed while reading it", path)
	}
	t, err := ticket.ParseBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if t.ID != id {
		return nil, fmt.Errorf("ticket file %s has id %q, want %q", path, t.ID, id)
	}
	t.FilePath = path
	st := &app.StoredTicket{Ticket: t, FilePath: path, FileDigest: sha256.Sum256(raw)}
	if snapshot {
		st.ArchiveFingerprint = &app.ArchiveFingerprint{Digest: st.FileDigest, ModifiedAt: after.ModTime(), Mode: after.Mode()}
	}
	return st, nil
}

func (r *DiskRepo) WithMutation(fn func(app.MutationRepository) error) error {
	return ticket.WithOfflineWrite(r.dir, func() error {
		return fn(diskMutationRepository{MutationRepository: r, disk: r})
	})
}

func (r *DiskRepo) Save(st *app.StoredTicket) error {
	return r.WithMutation(func(scoped app.MutationRepository) error {
		return scoped.Save(st)
	})
}

// Reads always hit disk, including after another Save within the same scope.
// Save must not call WriteOffline, which would acquire the mutation lock again.
type diskMutationRepository struct {
	app.MutationRepository
	disk *DiskRepo
}

func (r diskMutationRepository) Get(id string) (*app.StoredTicket, error) {
	if err := ticket.CheckPeerTransfer(r.disk.dir, id); err != nil {
		return nil, err
	}
	return r.disk.GetRegular(id)
}

func (r diskMutationRepository) Save(st *app.StoredTicket) error {
	if st == nil || st.Ticket == nil {
		return fmt.Errorf("missing ticket")
	}
	if err := ticket.CheckBoardControl(r.disk.dir); err != nil {
		return err
	}
	if err := ticket.RejectImportedOwnership(st.Ticket); err != nil {
		return err
	}
	if !ticket.IsSafeID(st.Ticket.ID) || filepath.Clean(filepath.Dir(st.FilePath)) != filepath.Clean(r.disk.dir) || !ticket.IsCanonicalPath(st.FilePath, st.Ticket.ID) {
		return fmt.Errorf("ticket path outside repository")
	}
	current, err := r.Get(st.Ticket.ID)
	if err != nil {
		return err
	}
	if err := st.CheckFilePrecondition(current); err != nil {
		return err
	}
	if err := st.CheckReviewPrecondition(current.Ticket); err != nil {
		return err
	}
	if st.ArchiveFingerprint != nil && (current.ArchiveFingerprint == nil || !current.ArchiveFingerprint.Matches(*st.ArchiveFingerprint)) {
		return fmt.Errorf("archive preview changed for %s; run archive again", st.Ticket.ID)
	}
	if err := ticket.RejectImportedOwnership(current.Ticket); err != nil {
		return err
	}
	out, err := st.Ticket.Marshal()
	if err != nil {
		return fmt.Errorf("marshalling ticket: %w", err)
	}
	// Preserve WriteOffline's validation of the actual serialized document.
	parsed, err := ticket.ParseBytes(out)
	if err != nil {
		return err
	}
	if err := ticket.RejectImportedOwnership(parsed); err != nil {
		return err
	}
	if parsed.ID != st.Ticket.ID {
		return fmt.Errorf("ticket id does not match destination")
	}
	return os.WriteFile(st.FilePath, out, 0o644)
}
