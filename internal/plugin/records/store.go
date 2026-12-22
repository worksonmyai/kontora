package records

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// ErrPublished means that readers can see the change but its durability is unknown.
var ErrPublished = errors.New("record change published without confirming durability")

const tempPrefix = ".records-"

// Store holds one board's collections for one daemon. The daemon lock keeps
// other processes from writing. An operator can still replace a file, so each
// read compares the file with the cached one.
type Store struct {
	dir, board string

	mu   sync.Mutex
	open map[string]*collection
}

type collection struct {
	path  string
	write sync.Mutex // Serializes changes, including their file I/O.

	mu       sync.Mutex
	info     fs.FileInfo
	snapshot *Snapshot
}

// Open uses root/<hash of board>. It creates no directories until the first write.
func Open(root, board string) (*Store, error) {
	if root == "" || board == "" {
		return nil, errors.New("record storage requires a directory and a board")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(board)))
	s := &Store{dir: filepath.Join(root, digest), board: digest, open: make(map[string]*collection)}
	if err := checkPrivateDirs(root, s.dir); errors.Is(err, fs.ErrNotExist) {
		return s, nil
	} else if err != nil {
		return nil, err
	}
	// Nothing else writes here, so these come from an interrupted write.
	entries, err := os.ReadDir(s.dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), tempPrefix) {
			err = errors.Join(err, os.Remove(filepath.Join(s.dir, entry.Name())))
		}
	}
	return s, err
}

// ReceiptDir keeps outcomes next to the data they describe. Another daemon on
// a shared board has its own records and must not replay these outcomes.
func (s *Store) ReceiptDir() string { return filepath.Join(s.dir, "requests") }

// Prepare creates the private directories that hold snapshots and receipts.
func (s *Store) Prepare() error {
	for _, dir := range []string{filepath.Dir(s.dir), s.dir} {
		if err := os.Mkdir(dir, 0o700); err == nil {
			if err := syncDir(filepath.Dir(dir)); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return checkPrivateDirs(filepath.Dir(s.dir), s.dir)
}

// Scope names the data that a receipt belongs to.
func (k Key) Scope() string {
	data, _ := json.Marshal([]string{k.Owner, k.Dataset, k.Collection})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Store) collection(key Key) *collection {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope := key.Scope()
	c := s.open[scope]
	if c == nil {
		c = &collection{path: filepath.Join(s.dir, scope+".json")}
		s.open[scope] = c
	}
	return c
}

// Load returns the last published snapshot, or an empty one if nothing was
// ever stored. It fails if contract cannot interpret the stored records.
func (s *Store) Load(key Key, contract pluginwire.Contract) (*Snapshot, error) {
	snapshot, err := s.collection(key).load(s, key)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		return &Snapshot{Contract: contract}, nil
	}
	if snapshot.Package != key.Package {
		return nil, &SnapshotError{Target: key.target(), Reason: fmt.Sprintf("snapshot belongs to package %q, not %q", snapshot.Package, key.Package)}
	}
	if !contract.Accepts(snapshot.Contract) {
		return nil, &SnapshotError{Target: key.target(), Reason: fmt.Sprintf(
			"stored contract version %d is incompatible with declared version %d", snapshot.Contract.Version, contract.Version)}
	}
	return snapshot, nil
}

func (c *collection) load(s *Store, key Key) (*Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fail := func(reason string, err error) (*Snapshot, error) {
		return nil, &SnapshotError{Target: key.target(), Reason: reason, Err: err}
	}
	err := checkPrivateDirs(filepath.Dir(s.dir), s.dir)
	var info fs.FileInfo
	if err == nil {
		info, err = os.Lstat(c.path)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist) && c.snapshot == nil:
		return nil, nil
	case errors.Is(err, fs.ErrNotExist):
		return fail("snapshot file is missing; restore it or restart the daemon", err)
	case err != nil:
		return fail("snapshot is unavailable", err)
	}
	if c.snapshot != nil && sameVersion(c.info, info) {
		return c.snapshot, nil
	}
	data, info, err := readPrivate(c.path, info)
	if err != nil {
		return fail("snapshot is unavailable", err)
	}
	snapshot, err := decodeSnapshot(data, s.board, key)
	if err != nil {
		return nil, err
	}
	c.info, c.snapshot = info, snapshot
	return snapshot, nil
}

func sameVersion(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode()
}

type Put struct {
	ID           string
	Create       bool
	Revision     string
	Data         json.RawMessage
	Link, Unlink []TicketRef
}

// Publish runs commit, which replaces the snapshot, after a last access check.
// It must return an error without calling commit to abandon the change.
type Publish func(commit func() error) error

func (s *Store) Put(ctx context.Context, key Key, contract pluginwire.Contract, p Put, publish Publish) (*Record, error) {
	data, err := contract.ValidateData(p.Data)
	if err != nil {
		return nil, invalid(err.Error())
	}
	values, err := scalarValues(contract.QueryFields(), data)
	if err != nil {
		return nil, invalid(err.Error())
	}
	var next *Record
	err = s.change(ctx, key, contract, publish, func(current *Snapshot) ([]*Record, error) {
		prior, exists := current.Get(p.ID)
		switch {
		case p.Create && exists:
			return nil, conflict("record already exists; inspect it before updating")
		case !p.Create && (!exists || prior.Revision != p.Revision):
			return nil, conflict("record changed; inspect it again")
		case !exists && len(current.Records) >= MaxRecords:
			return nil, invalid(fmt.Sprintf("collection cannot exceed %d records", MaxRecords))
		}
		now := time.Now().UTC()
		next = &Record{ID: p.ID, Revision: rand.Text(), Created: now, Updated: now, Data: data, values: values}
		if exists {
			next.Created, next.Tickets = prior.Created, prior.Tickets
		}
		next.Tickets, err = changeRefs(next.Tickets, p.Link, p.Unlink)
		if err != nil {
			return nil, invalid(err.Error())
		}
		return current.with(p.ID, next), nil
	})
	return next, err
}

func (s *Store) Delete(ctx context.Context, key Key, contract pluginwire.Contract, id, revision string, publish Publish) error {
	return s.change(ctx, key, contract, publish, func(current *Snapshot) ([]*Record, error) {
		if prior, ok := current.Get(id); !ok || prior.Revision != revision {
			return nil, conflict("record changed; inspect it again")
		}
		return current.with(id, nil), nil
	})
}

func changeRefs(refs, link, unlink []TicketRef) ([]TicketRef, error) {
	out := slices.Clone(refs)
	for _, ref := range unlink {
		i := slices.Index(out, ref)
		if i < 0 {
			return nil, fmt.Errorf("record does not reference this generation of ticket %s", ref.ID)
		}
		out = slices.Delete(out, i, i+1)
	}
	for _, ref := range link {
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out, validateRefs(out)
}

func (s *Store) change(ctx context.Context, key Key, contract pluginwire.Contract, publish Publish, edit func(*Snapshot) ([]*Record, error)) error {
	c := s.collection(key)
	c.write.Lock()
	defer c.write.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := s.Load(key, contract)
	if err != nil {
		return err
	}
	rows, err := edit(current)
	if err != nil {
		return err
	}
	next := &Snapshot{Format: Format, Board: s.board, Key: key, Contract: contract, Revision: rand.Text(), Records: rows}
	if err := next.index(); err != nil {
		return err
	}
	// encoding/json/v2 omits an empty field default, so the stored contract
	// would no longer equal the declared one.
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(data) > MaxSnapshotBytes {
		return invalid(fmt.Sprintf("collection cannot exceed %d MiB", MaxSnapshotBytes>>20))
	}
	return c.replace(s, data, next, publish)
}

func (c *collection) replace(s *Store, data []byte, next *Snapshot, publish Publish) error {
	if err := s.Prepare(); err != nil {
		return err
	}
	// CreateTemp uses mode 0600.
	file, err := os.CreateTemp(s.dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	var info fs.FileInfo
	if err == nil {
		info, err = file.Stat()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := publish(func() error {
		// Readers must not pair the new file with the old cache entry.
		c.mu.Lock()
		defer c.mu.Unlock()
		if err := os.Rename(file.Name(), c.path); err != nil {
			return err
		}
		c.info, c.snapshot = info, next
		return nil
	}); err != nil {
		return err
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("%w: %w", ErrPublished, err)
	}
	return nil
}

func readPrivate(path string, expected fs.FileInfo) ([]byte, fs.FileInfo, error) {
	if !expected.Mode().IsRegular() || expected.Mode().Perm()&0o077 != 0 || expected.Size() > MaxSnapshotBytes {
		return nil, nil, fmt.Errorf("%s must be a private regular file of at most %d bytes", path, MaxSnapshotBytes)
	}
	// The path can change after Lstat. Do not follow a link or block on a FIFO.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !sameVersion(expected, info) {
		return nil, nil, fmt.Errorf("%s changed while opening it", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSnapshotBytes+1))
	if err == nil && int64(len(data)) != info.Size() {
		err = fmt.Errorf("%s changed while reading it", path)
	}
	return data, info, err
}

func checkPrivateDirs(paths ...string) error {
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%s must be a private directory", path)
		}
	}
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func invalid(message string) error {
	return &pluginwire.ResourceError{Code: "invalid", Message: strings.TrimSpace(message)}
}

func conflict(message string) error {
	return &pluginwire.ResourceError{Code: "conflict", Message: message}
}
