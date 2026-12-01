// Package launchjournal stores ticket terminal ownership independently of
// ticket files, workflow results, automation state, and resume records.
package launchjournal

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
)

type State string

const (
	Intent     State = "intent"
	Created    State = "created"
	Ready      State = "terminal_ready"
	DebugShell State = "debug_shell"
	Stopped    State = "stopped"
)

var (
	ErrChanged    = errors.New("ticket launch generation changed")
	ErrReserved   = errors.New("ticket launch still reserves its resources")
	ErrNoTerminal = errors.New("no verified ticket terminal")
)

// Stopped records provide stop or non-start evidence on restart, even if the
// workflow result was not committed. They reserve nothing and may be replaced
// by the next intent.
type Record struct {
	TicketID     string              `json:"ticket_id"`
	Generation   string              `json:"generation"`
	State        State               `json:"state"`
	Window       tmux.WindowIdentity `json:"window,omitzero"`
	Repository   string              `json:"repository,omitempty"` // git common dir
	Branch       string              `json:"branch,omitempty"`
	Worktree     string              `json:"worktree,omitempty"`
	Supervisor   bool                `json:"supervisor,omitempty"`
	Started      string              `json:"ticket_started,omitempty"`
	ClaimStarted string              `json:"claim_without_launch,omitempty"`
	Invocation   string              `json:"invocation_id,omitempty"`
	Evaluation   string              `json:"evaluation_id,omitempty"`
	Poll         string              `json:"poll_id,omitempty"`
}

func (r Record) HasWindow() bool    { return r.Window != (tmux.WindowIdentity{}) }
func (r Record) ReservesSlot() bool { return r.State != DebugShell && r.State != Stopped }

type scope struct {
	Board    string `json:"board"`
	Lock     string `json:"lock"`
	Instance string `json:"instance"`
}

type entry struct {
	Version int   `json:"version"`
	Scope   scope `json:"scope"`
	Record
}

type Journal struct {
	scope scope
	dir   string
}

// Open resolves the daemon's scope without creating a journal. Pass the same
// board, daemon lock path and instance as daemon start (not the tmux session).
func Open(logsDir, board, lockPath, instance string) (*Journal, error) {
	if logsDir == "" || board == "" || lockPath == "" {
		return nil, errors.New("ticket launch journal needs logs, board and daemon lock paths")
	}
	board, err := canonicalPath(board)
	if err != nil {
		return nil, fmt.Errorf("resolve ticket launch board: %w", err)
	}
	lockPath, err = canonicalPath(lockPath)
	if err != nil {
		return nil, fmt.Errorf("resolve ticket launch lock: %w", err)
	}
	logsDir, err = canonicalPath(logsDir)
	if err != nil {
		return nil, fmt.Errorf("resolve ticket launch logs: %w", err)
	}
	s := scope{Board: board, Lock: lockPath, Instance: instance}
	key, _ := json.Marshal(s)
	return &Journal{scope: s, dir: filepath.Join(logsDir, "ticket-launches-v1", fmt.Sprintf("%x", sha256.Sum256(key)))}, nil
}

func canonicalPath(path string) (string, error) {
	path = config.ExpandTilde(path)
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = wd + string(filepath.Separator) + path
	}
	return resolveExistingPrefix(path)
}

// The lock and logs directory may not exist when running offline. Resolve the
// existing prefix first, preserving symlink traversal through '..'.
func resolveExistingPrefix(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
		return "", err // a dangling symlink is not a missing path component
	}
	separator := strings.LastIndexByte(path, filepath.Separator)
	if separator < 0 || path == string(filepath.Separator) {
		return "", err
	}
	parent := path[:separator]
	if parent == "" {
		parent = string(filepath.Separator)
	}
	resolved, err = resolveExistingPrefix(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, path[separator+1:]), nil
}

func (j *Journal) path(id string) string { return filepath.Join(j.dir, id+".json") }

func validate(r Record) error {
	if !ticket.IsSafeID(r.TicketID) || r.Generation == "" {
		return errors.New("invalid ticket launch generation")
	}
	switch r.State {
	case Intent:
		if !r.HasWindow() {
			return nil
		}
	case Created, Ready, DebugShell:
		if r.HasWindow() {
			return nil
		}
	case Stopped:
		return nil
	}
	return errors.New("invalid ticket launch state or identity")
}

// Load returns os.ErrNotExist when the ticket has no journal in this scope.
func (j *Journal) Load(id string) (Record, error) {
	if !ticket.IsSafeID(id) {
		return Record{}, errors.New("invalid ticket id")
	}
	path := j.path(id)
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, err
	}
	var e entry
	if err := json.Unmarshal(data, &e); err != nil {
		return Record{}, fmt.Errorf("read ticket launch %s: %w", path, err)
	}
	if e.Version != 1 || e.Scope != j.scope || e.TicketID != id {
		return Record{}, fmt.Errorf("invalid ticket launch scope in %s", path)
	}
	return e.Record, validate(e.Record)
}

func (j *Journal) List() ([]Record, error) {
	entries, err := os.ReadDir(j.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []Record
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		r, err := j.Load(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

// Replace checks the previous record and durably replaces it. The caller must
// hold the daemon lock and serialize writers. A nil previous record requires
// absence. After external I/O, pass the full record observed before that I/O.
func (j *Journal) Replace(previous *Record, next Record) error {
	if err := validate(next); err != nil {
		return err
	}
	current, err := j.Load(next.TicketID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if previous == nil && err == nil || previous != nil && (err != nil || current != *previous) {
		return ErrChanged
	}
	if err := mkdirDurable(j.dir); err != nil {
		return err
	}
	data, err := json.Marshal(entry{Version: 1, Scope: j.scope, Record: next})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(j.dir, ".launch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), j.path(next.TicketID)); err != nil {
		return err
	}
	return syncDir(j.dir)
}

func mkdirDurable(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(dir)
	if err := mkdirDurable(parent); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDir(parent)
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Guard is read-only and fails closed before destructive offline operations.
// Hold the corresponding daemon lock through the operation. repository is the
// git common dir; worktree is the particular worktree path (either may be empty
// for a ticket-only operation). Guard never infers safety from a window name.
func (j *Journal) Guard(ticketID, repository, branch, worktree string) error {
	for _, path := range []*string{&repository, &worktree} {
		if *path == "" {
			continue
		}
		canonical, err := canonicalPath(*path)
		if err != nil {
			return err
		}
		*path = canonical
	}
	records, err := j.List()
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.State == Stopped || r.TicketID != ticketID && !r.Protects(repository, branch, worktree) {
			continue
		}
		if r.State == DebugShell {
			present, err := tmux.InspectWindowIdentity(r.Window)
			if err == nil && !present {
				if current, err := j.Load(r.TicketID); err != nil || current != r {
					return errors.Join(ErrChanged, err)
				}
				continue
			}
		}
		return fmt.Errorf("%w: %s (%s); inspect %s", ErrReserved, r.TicketID, r.State, j.path(r.TicketID))
	}
	return nil
}

func (r Record) Protects(repository, branch, worktree string) bool {
	return repository != "" && branch != "" && r.Repository == repository && r.Branch == branch ||
		worktree != "" && r.Worktree == worktree
}

// Resolve verifies an attachable identity and checks its generation again. A
// missing or unverified record is never a reason to fall back to a name.
func (j *Journal) Resolve(id string) (tmux.WindowIdentity, error) {
	return j.ResolveWith(id, tmux.InspectWindowIdentity)
}

func (j *Journal) ResolveWith(id string, inspect func(tmux.WindowIdentity) (bool, error)) (tmux.WindowIdentity, error) {
	r, err := j.Load(id)
	if err != nil || (r.State != Ready && r.State != DebugShell) {
		return tmux.WindowIdentity{}, errors.Join(ErrNoTerminal, err)
	}
	present, err := inspect(r.Window)
	if err != nil || !present {
		return tmux.WindowIdentity{}, errors.Join(ErrNoTerminal, err)
	}
	if current, err := j.Load(id); err != nil || current != r {
		return tmux.WindowIdentity{}, errors.Join(ErrNoTerminal, ErrChanged, err)
	}
	return r.Window, nil
}
