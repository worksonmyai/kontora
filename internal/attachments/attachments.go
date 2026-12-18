// Package attachments keeps files that users attach to tickets. The store is
// private to one board and lives outside the ticket directory and every Git
// checkout. A file is reachable only through the manifest of the ticket
// generation that published it, so a deleted ticket, another board or a
// replacement ticket with the same ID cannot read it.
package attachments

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits apply to the bytes Kontora keeps, not to what a client may hold.
const (
	MaxFileBytes   int64 = 100 << 20
	MaxTicketBytes int64 = 250 << 20
	MaxBoardBytes  int64 = 2 << 30
	// StagingTTL is how long an upload waits for the ticket that names it.
	StagingTTL = time.Hour
	// PublishGrace keeps a fresh manifest whose ticket file is not written
	// yet out of the abandoned-publication sweep.
	PublishGrace = 10 * time.Minute
	maxNameBytes = 255
)

var (
	ErrNotFound = errors.New("attachment not found")
	ErrTooLarge = errors.New("attachment exceeds the size limit")
	ErrCorrupt  = errors.New("attachment bytes do not match the recorded digest")
	ErrInvalid  = errors.New("invalid attachment")
)

var (
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idPattern     = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Meta describes a file by its content. Name is a display name only; no
// path is ever derived from it except for the per-invocation copy.
type Meta struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"media_type,omitempty"`
}

// Validate checks the metadata a client declares before any byte is read.
func (m Meta) Validate() error {
	if err := ValidName(m.Name); err != nil {
		return err
	}
	if m.Size < 0 {
		return fmt.Errorf("%w: negative size", ErrInvalid)
	}
	if m.Size > MaxFileBytes {
		return fmt.Errorf("%w: %s is %d bytes; the limit is %d", ErrTooLarge, m.Name, m.Size, MaxFileBytes)
	}
	if !digestPattern.MatchString(m.SHA256) {
		return fmt.Errorf("%w: sha256 must be 64 lowercase hex digits", ErrInvalid)
	}
	if strings.ContainsAny(m.MediaType, "\r\n") || len(m.MediaType) > 255 {
		return fmt.Errorf("%w: media type", ErrInvalid)
	}
	return nil
}

// ValidName accepts a plain file name: no directory, no control character
// and no name that a shell or file system treats specially.
func ValidName(name string) error {
	switch {
	case name == "", name == ".", name == "..", len(name) > maxNameBytes, !utf8.ValidString(name):
		return fmt.Errorf("%w: file name %q", ErrInvalid, name)
	case strings.ContainsAny(name, `/\`), strings.HasPrefix(name, "-"), strings.TrimSpace(name) != name:
		return fmt.Errorf("%w: file name %q", ErrInvalid, name)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: file name %q", ErrInvalid, name)
		}
	}
	return nil
}

// Store holds one board's files.
type Store struct {
	root string
}

// Open returns the store for a board under dir. The board identity, not
// the configured path, selects it, so two spellings of one board share a
// store and two boards never do.
func Open(dir, boardIdentity string) (*Store, error) {
	if dir == "" || boardIdentity == "" {
		return nil, fmt.Errorf("attachment store needs a directory and a board identity")
	}
	sum := sha256.Sum256([]byte("kontora-board\x00" + boardIdentity))
	root := filepath.Join(dir, hex.EncodeToString(sum[:12]))
	for _, sub := range []string{"", "staging", "tickets"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &Store{root: root}, nil
}

// Root returns the store directory.
func (s *Store) Root() string { return s.root }

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// generationDir keys a ticket's files by its ID and generation, the value
// that changes when the ID is reused.
func (s *Store) generationDir(ticketID, generation string) (string, error) {
	if ticketID == "" || generation == "" || strings.ContainsAny(ticketID, `/\`) || ticketID == "." || ticketID == ".." {
		return "", fmt.Errorf("%w: ticket identity", ErrInvalid)
	}
	sum := sha256.Sum256([]byte(generation))
	return filepath.Join(s.root, "tickets", ticketID, hex.EncodeToString(sum[:8])), nil
}

// Staged is an upload that waits for publication.
type Staged struct {
	UploadID string    `json:"upload_id"`
	Meta     Meta      `json:"meta"`
	Created  time.Time `json:"created"`
}

// Stage copies r into private storage. It refuses the upload unless the
// bytes match the declared size and digest. Nothing is staged on error.
func (s *Store) Stage(r io.Reader, want Meta, now time.Time) (Staged, error) {
	if err := want.Validate(); err != nil {
		return Staged{}, err
	}
	used, err := s.Usage()
	if err != nil {
		return Staged{}, err
	}
	if used+want.Size > MaxBoardBytes {
		return Staged{}, fmt.Errorf("%w: the board's attachment store is full (%d of %d bytes used)", ErrTooLarge, used, MaxBoardBytes)
	}
	id, err := newID()
	if err != nil {
		return Staged{}, err
	}
	dir := filepath.Join(s.root, "staging")
	part := filepath.Join(dir, id+".part")
	if err := writeVerified(part, io.LimitReader(r, want.Size+1), want); err != nil {
		return Staged{}, err
	}
	staged := Staged{UploadID: id, Meta: want, Created: now.UTC()}
	if err := writeJSON(filepath.Join(dir, id+".json"), staged); err != nil {
		_ = os.Remove(part)
		return Staged{}, err
	}
	if err := os.Rename(part, filepath.Join(dir, id+".blob")); err != nil {
		_ = os.Remove(part)
		_ = os.Remove(filepath.Join(dir, id+".json"))
		return Staged{}, err
	}
	return staged, syncDir(dir)
}

// Lookup returns a staged upload that has not expired.
func (s *Store) Lookup(uploadID string, now time.Time) (Staged, error) {
	if !idPattern.MatchString(uploadID) {
		return Staged{}, fmt.Errorf("%w: upload %q", ErrNotFound, uploadID)
	}
	var staged Staged
	data, err := os.ReadFile(filepath.Join(s.root, "staging", uploadID+".json"))
	if err == nil {
		err = json.Unmarshal(data, &staged)
	}
	if err != nil || staged.UploadID != uploadID || now.Sub(staged.Created) > StagingTTL {
		return Staged{}, fmt.Errorf("%w: upload %s is missing or expired; upload the file again", ErrNotFound, uploadID)
	}
	return staged, nil
}

// Attachment is a published file.
type Attachment struct {
	ID string `json:"id"`
	Meta
}

type manifest struct {
	Ticket     string                `json:"ticket"`
	Generation string                `json:"generation"`
	Files      map[string]Attachment `json:"files"`
	Published  time.Time             `json:"published"`
}

// Publish binds staged uploads to a ticket generation. Every byte is read
// and checked again, then the manifest is written and synced. Call it
// before the ticket file is published, and Remove the generation if that
// publication fails.
func (s *Store) Publish(ticketID, generation string, uploads map[string]Staged, now time.Time) (map[string]Attachment, error) {
	dir, err := s.generationDir(ticketID, generation)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, up := range uploads {
		total += up.Meta.Size
	}
	if total > MaxTicketBytes {
		return nil, fmt.Errorf("%w: the ticket's files total %d bytes; the limit is %d", ErrTooLarge, total, MaxTicketBytes)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		return nil, fmt.Errorf("%w: ticket %s already has published files", ErrInvalid, ticketID)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m := manifest{Ticket: ticketID, Generation: generation, Files: map[string]Attachment{}, Published: now.UTC()}
	out := make(map[string]Attachment, len(uploads))
	for input, up := range uploads {
		id, err := newID()
		if err != nil {
			return nil, s.abandon(dir, err)
		}
		src := filepath.Join(s.root, "staging", up.UploadID+".blob")
		if err := verifyFile(src, up.Meta); err != nil {
			return nil, s.abandon(dir, err)
		}
		if err := os.Rename(src, filepath.Join(dir, id)); err != nil {
			return nil, s.abandon(dir, err)
		}
		_ = os.Remove(filepath.Join(s.root, "staging", up.UploadID+".json"))
		a := Attachment{ID: id, Meta: up.Meta}
		m.Files[id] = a
		out[input] = a
	}
	if err := syncDir(dir); err != nil {
		return nil, s.abandon(dir, err)
	}
	if err := writeJSON(filepath.Join(dir, "manifest.json"), m); err != nil {
		return nil, s.abandon(dir, err)
	}
	return out, nil
}

func (s *Store) abandon(dir string, cause error) error {
	_ = os.RemoveAll(dir)
	return cause
}

// Remove drops one generation, for example after a failed publication.
func (s *Store) Remove(ticketID, generation string) error {
	dir, err := s.generationDir(ticketID, generation)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// RemoveTicket revokes every generation of a ticket ID.
func (s *Store) RemoveTicket(ticketID string) error {
	if _, err := s.generationDir(ticketID, "x"); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.root, "tickets", ticketID))
}

// Path returns the verified file of an attachment that the ticket
// generation published with exactly this metadata.
func (s *Store) Path(ticketID, generation, attachmentID string, want Meta) (string, error) {
	if !idPattern.MatchString(attachmentID) {
		return "", ErrNotFound
	}
	dir, err := s.generationDir(ticketID, generation)
	if err != nil {
		return "", err
	}
	var m manifest
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil || m.Ticket != ticketID || m.Generation != generation {
		return "", ErrNotFound
	}
	got, ok := m.Files[attachmentID]
	if !ok || got.Meta != want {
		return "", ErrNotFound
	}
	path := filepath.Join(dir, attachmentID)
	if err := verifyFile(path, want); err != nil {
		return "", err
	}
	return path, nil
}

// Materialize copies a verified attachment to dst, which must not exist.
// The copy is checked while it is written and removed if it does not match.
func (s *Store) Materialize(ticketID, generation, attachmentID string, want Meta, dst string) error {
	src, err := s.Path(ticketID, generation, attachmentID, want)
	if err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeVerified(dst, f, want)
}

// Usage counts every kept and staged byte.
func (s *Store) Usage() (int64, error) {
	var total int64
	err := filepath.WalkDir(s.root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// Sweep removes expired uploads, interrupted publications and generations
// that no live ticket owns. live reports whether the ticket file with this
// ID still has this generation; an error means the owner is unknown, and
// the generation is kept. Kept generations are reported in the error.
func (s *Store) Sweep(now time.Time, live func(ticketID, generation string) (bool, error)) error {
	staging := filepath.Join(s.root, "staging")
	entries, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) > StagingTTL {
			_ = os.Remove(filepath.Join(staging, e.Name()))
		}
	}
	tickets, err := os.ReadDir(filepath.Join(s.root, "tickets"))
	if err != nil {
		return err
	}
	var kept []error
	for _, t := range tickets {
		gens, err := os.ReadDir(filepath.Join(s.root, "tickets", t.Name()))
		if err != nil {
			continue
		}
		for _, g := range gens {
			dir := filepath.Join(s.root, "tickets", t.Name(), g.Name())
			var m manifest
			data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			missing := errors.Is(err, os.ErrNotExist)
			if err == nil {
				err = json.Unmarshal(data, &m)
			}
			info, statErr := g.Info()
			young := statErr == nil && now.Sub(info.ModTime()) < PublishGrace
			switch {
			case err != nil && young:
				// A publication may still be writing this generation.
			case missing:
				// Publish writes the manifest last, so this one never finished.
				_ = os.RemoveAll(dir)
			case err != nil:
				kept = append(kept, fmt.Errorf("keeping %s: reading its manifest: %w", dir, err))
			case m.Ticket != t.Name():
				_ = os.RemoveAll(dir)
			case now.Sub(m.Published) <= PublishGrace:
			default:
				owned, err := live(m.Ticket, m.Generation)
				switch {
				case err != nil:
					kept = append(kept, fmt.Errorf("keeping the files of %s: %w", m.Ticket, err))
				case !owned:
					_ = os.RemoveAll(dir)
				}
			}
		}
	}
	return errors.Join(kept...)
}

func writeVerified(path string, r io.Reader, want Meta) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), r)
	syncErr := f.Sync()
	closeErr := f.Close()
	switch {
	case copyErr != nil:
		return fmt.Errorf("%w: %v", ErrInvalid, copyErr)
	case n > want.Size:
		return fmt.Errorf("%w: %s is larger than the declared %d bytes", ErrTooLarge, want.Name, want.Size)
	case n != want.Size:
		return fmt.Errorf("%w: received %d of %d bytes for %s", ErrInvalid, n, want.Size, want.Name)
	case hex.EncodeToString(h.Sum(nil)) != want.SHA256:
		return fmt.Errorf("%w: %s", ErrCorrupt, want.Name)
	case syncErr != nil:
		return syncErr
	}
	return closeErr
}

func verifyFile(path string, want Meta) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, want.Name)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrCorrupt, want.Name)
	}
	if info.Size() != want.Size {
		return fmt.Errorf("%w: %s", ErrCorrupt, want.Name)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want.SHA256 {
		return fmt.Errorf("%w: %s", ErrCorrupt, want.Name)
	}
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
