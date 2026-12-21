// Package jobs stores private plugin job snapshots. The daemon lock serializes
// writers and offline inspection; receipts on the shared board arbitrate launches.
package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Board is the daemon's hash of the resolved ticket directory and instance.
// Keep snapshots out of the ticket directory, even on a shared board.
type Store struct {
	LockPath string
	Board    string
}

type Record struct {
	pluginwire.JobStatus
	Board      string          `json:"board"`
	Command    string          `json:"command"`
	Nonce      string          `json:"nonce"`
	Identity   string          `json:"identity"`
	Digest     string          `json:"digest"`
	Args       json.RawMessage `json:"args"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	Created    time.Time       `json:"created"`
	Updated    time.Time       `json:"updated"`
	Next       time.Time       `json:"next,omitzero"`
	Failures   int             `json:"failures"`
}

func (r Record) Terminal() bool {
	return r.Status == "complete" || r.Status == "failed" || r.Status == "cancelled"
}

var (
	hash  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	jobID = regexp.MustCompile(`^[A-Z2-7]{26,128}$`)
)

const maxRecordBytes = 256 << 10

func (r Record) valid() bool {
	if !jobID.MatchString(r.ID) || !hash.MatchString(r.Board) || !jobID.MatchString(r.Nonce) || !hash.MatchString(r.Digest) || !hash.MatchString(r.Identity) ||
		r.Plugin == "" || !strings.HasPrefix(r.Command, r.Plugin+"/") || !pluginwire.ValidLocalID(r.Job) || pluginwire.ValidateRequestID(r.RequestID) != nil ||
		r.Created.IsZero() || r.Updated.IsZero() || r.Attempt < 0 || r.Failures < 0 || r.Args.Kind() != '{' || len(r.Args) > pluginwire.MaxResultDataBytes || !r.Args.IsValid() {
		return false
	}
	switch r.Status {
	case "complete":
		return r.Checkpoint == nil && (pluginwire.JobStep{Result: r.Result, Progress: r.Progress}).Validate() == nil
	case "prepared", "running", "queued", "paused", "failed", "cancelled":
		checkpoint := r.Checkpoint
		if checkpoint == nil {
			checkpoint = json.RawMessage(`{}`)
		}
		return r.Result == "" && (pluginwire.JobStep{Checkpoint: checkpoint, Progress: r.Progress}).Validate() == nil
	}
	return false
}

func root(lockPath string) string { return lockPath + ".plugin-jobs" }
func (s Store) dir() string       { return filepath.Join(root(s.LockPath), s.Board) }

// Refuse symlinks, including during maintenance, and never write private state
// into a directory another user can replace entries in.
func privateDir(path string, create bool) error {
	info, err := os.Lstat(path)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
		return syncDir(filepath.Dir(path))
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("not a private plugin jobs directory: %s", path)
	}
	return nil
}

func (s Store) check(create bool) error {
	if s.LockPath == "" || !hash.MatchString(s.Board) {
		return errors.New("invalid plugin jobs scope")
	}
	if err := privateDir(root(s.LockPath), create); err != nil {
		return err
	}
	return privateDir(s.dir(), create)
}

func (s Store) List() ([]Record, error) {
	if err := s.check(false); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		// Unpublished temporary snapshot.
		if strings.HasPrefix(name, ".job-") {
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !jobID.MatchString(id) {
			return nil, fmt.Errorf("unexpected plugin job file %q", name)
		}
		r, err := s.read(id)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s Store) Get(id string) (Record, error) {
	if !jobID.MatchString(id) {
		return Record{}, fs.ErrInvalid
	}
	if err := s.check(false); err != nil {
		return Record{}, err
	}
	return s.read(id)
}

func (s Store) read(id string) (Record, error) {
	path := filepath.Join(s.dir(), id+".json")
	info, err := os.Lstat(path)
	if err != nil {
		return Record{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRecordBytes || info.Mode().Perm()&0o077 != 0 {
		return Record{}, fmt.Errorf("unsafe plugin job file %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, err
	}
	var r Record
	if !json.RawMessage(data).IsValid() || json.Unmarshal(data, &r) != nil || r.Board != s.Board || r.ID != id || !r.valid() {
		return Record{}, fmt.Errorf("invalid plugin job file %s", path)
	}
	return r, nil
}

func (s Store) Save(r Record) error {
	if r.Board != s.Board || !r.valid() {
		return errors.New("invalid plugin job")
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return err
	}
	if data.Len() > maxRecordBytes {
		return errors.New("oversized plugin job")
	}
	if err := s.check(true); err != nil {
		return err
	}
	file, err := os.CreateTemp(s.dir(), ".job-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data.Bytes())
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(s.dir(), r.ID+".json")); err != nil {
		return err
	}
	return syncDir(s.dir())
}

func (s Store) Remove(id string) error {
	if !jobID.MatchString(id) {
		return fs.ErrInvalid
	}
	if err := s.check(false); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir(), id+".json")); err != nil {
		return err
	}
	return syncDir(s.dir())
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Blockers inspects all boards for this lock, not only the current config's
// board. Neither removing an instance nor moving tickets frees its archive.
func Blockers(lockPath, instance, digest string) ([]string, error) {
	if instance == "" && digest == "" {
		return nil, nil
	}
	if lockPath == "" {
		return nil, errors.New("missing plugin jobs lock path")
	}
	if err := privateDir(root(lockPath), false); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	boards, err := os.ReadDir(root(lockPath))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, board := range boards {
		store := Store{LockPath: lockPath, Board: board.Name()}
		rows, err := store.List()
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !r.Terminal() && (instance != "" && r.Plugin == instance || digest != "" && r.Digest == digest) {
				out = append(out, fmt.Sprintf("%s plugin job %s (%s/%s)", r.Status, r.ID, r.Plugin, r.Job))
			}
		}
	}
	return out, nil
}
