// Package launchjournal stores ticket terminal ownership independently of
// ticket files, workflow results, automation state, and resume records.
package launchjournal

import (
	"crypto/sha256"
	"encoding/hex"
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
	Instance     string              `json:"instance,omitempty"`
	ClaimOwner   string              `json:"claim_owner,omitempty"`
	ClaimBinding ClaimBinding        `json:"claim_binding,omitzero"`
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

// ClaimBinding describes the unlaunched claim, not any preceding window
// whose tombstone happens to share the same record.
type ClaimBinding struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Worktree   string `json:"worktree"`
	Pipeline   string `json:"pipeline"`
	Stage      string `json:"stage"`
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
	scope   scope
	root    string
	stopped stoppedCache
}

// Open resolves the local board and lock scope without creating a journal.
func Open(logsDir, board, lockPath string) (*Journal, error) {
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
	return &Journal{scope: scope{Board: board, Lock: lockPath}, root: filepath.Join(logsDir, "ticket-launches-v1")}, nil
}

func (s scope) key() string {
	key, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(key))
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
	e, err := j.load(id)
	return e.Record, err
}

func (j *Journal) load(id string) (entry, error) {
	if !ticket.IsSafeID(id) {
		return entry{}, errors.New("invalid ticket id")
	}
	records, err := j.find(id, nil)
	if err != nil {
		return entry{}, err
	}
	if len(records) == 0 {
		return entry{}, os.ErrNotExist
	}
	return records[0], nil
}

func (j *Journal) List() ([]Record, error) {
	return j.list(nil)
}

func (j *Journal) list(p *poll) ([]Record, error) {
	entries, err := j.find("", p)
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, len(entries))
	for _, e := range entries {
		records = append(records, e.Record)
	}
	return records, nil
}

// Legacy directories included the mutable instance name in their hash. Read
// them only when their persisted scope agrees with both local paths and the
// directory hash. A competing generation must not be hidden by a tombstone.
func (j *Journal) find(id string, p *poll) ([]entry, error) {
	dirs, err := os.ReadDir(j.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []entry
	scan := &journalScan{seen: make(map[string]bool), poll: p}
	for _, d := range dirs {
		if len(d.Name()) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(d.Name()); err != nil {
			continue
		}
		dir := filepath.Join(j.root, d.Name())
		if !d.IsDir() {
			return nil, fmt.Errorf("invalid ticket launch directory %s", dir)
		}
		entries, err := j.findInDir(dir, id, scan)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if err := scan.visit(j.root, e.TicketID); err != nil {
				return nil, err
			}
			if e.Instance == "" {
				e.Instance = e.Scope.Instance
			}
			if e.ClaimOwner == "" && e.ClaimStarted != "" {
				e.ClaimOwner = e.Scope.Instance
			}
			records = append(records, e)
		}
	}
	return records, nil
}

type journalScan struct {
	seen map[string]bool
	poll *poll
}

func (s *journalScan) visit(root, id string) error {
	if s.seen[id] {
		return fmt.Errorf("%w: multiple launch journals for %s under %s", ErrReserved, id, root)
	}
	s.seen[id] = true
	return nil
}

func (j *Journal) findInDir(dir, id string, scan *journalScan) ([]entry, error) {
	if id != "" {
		path := filepath.Join(dir, id+".json")
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		var e entry
		if err == nil {
			e, err = readEntry(dir, id, info.Mode())
		}
		if err == nil {
			if j.matches(e.Scope) {
				return []entry{e}, nil
			}
			return nil, nil
		}
		if filepath.Base(dir) != j.scope.key() {
			if _, foreign, scanErr := j.scanDir(dir, id, nil); foreign && scanErr == nil {
				return nil, nil
			}
		}
		return nil, fmt.Errorf("read ticket launch %s: %v", path, err)
	}
	entries, _, err := j.scanDir(dir, "", scan)
	return entries, err
}

func (j *Journal) matches(s scope) bool { return s.Board == j.scope.Board && s.Lock == j.scope.Lock }

// A valid sibling can prove a directory belongs to another board: all entries
// that agree with the directory hash necessarily have the same scope. Never
// use a malformed or misplaced entry as evidence, and never skip our own hash.
func (j *Journal) scanDir(dir, skip string, scan *journalScan) (entries []entry, foreign bool, firstErr error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, fmt.Errorf("read ticket launch directory %s: %v", dir, err)
	}
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || (skip != "" && name == skip) {
			continue
		}
		e, omitted, err := j.scanEntry(scan, dir, name, f.Type())
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if omitted {
			// A stopped launch still conflicts with a second generation in a legacy directory.
			if err := scan.visit(j.root, name); err != nil {
				return nil, false, err
			}
			continue
		}
		if e.Scope.Board != j.scope.Board && filepath.Base(dir) != j.scope.key() {
			return nil, true, nil
		}
		if skip == "" && j.matches(e.Scope) {
			entries = append(entries, e)
		}
	}
	return entries, false, firstErr
}

func readEntry(dir, id string, mode os.FileMode) (entry, error) {
	path := filepath.Join(dir, id+".json")
	if !mode.IsRegular() {
		return entry{}, fmt.Errorf("invalid nonregular ticket launch %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return entry{}, fmt.Errorf("read ticket launch %s: %v", path, err)
	}
	return decodeEntry(dir, id, path, data)
}

func decodeEntry(dir, id, path string, data []byte) (entry, error) {
	var e entry
	if err := json.Unmarshal(data, &e); err != nil {
		return entry{}, fmt.Errorf("read ticket launch %s: %w", path, err)
	}
	if !filepath.IsAbs(e.Scope.Board) || !filepath.IsAbs(e.Scope.Lock) || e.Scope.key() != filepath.Base(dir) {
		return entry{}, fmt.Errorf("invalid ticket launch scope in %s", path)
	}
	if e.Version != 1 || e.TicketID != id {
		return entry{}, fmt.Errorf("invalid ticket launch entry in %s", path)
	}
	if err := validate(e.Record); err != nil {
		return entry{}, fmt.Errorf("read ticket launch %s: %w", path, err)
	}
	return e, nil
}

// Replace checks the previous record and durably replaces it. The caller must
// hold the daemon lock and serialize writers. A nil previous record requires
// absence. After external I/O, pass the full record observed before that I/O.
func (j *Journal) Replace(previous *Record, next Record) error {
	if err := validate(next); err != nil {
		return err
	}
	current, err := j.load(next.TicketID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if previous == nil && err == nil || previous != nil && (err != nil || current.Record != *previous) {
		return ErrChanged
	}
	// Reuse a legacy record's location so an interrupted update cannot leave
	// two competing generations or a gap in its reservation.
	s := j.scope
	if err == nil {
		s = current.Scope
	}
	dir := filepath.Join(j.root, s.key())
	if err := mkdirDurable(dir); err != nil {
		return err
	}
	data, err := json.Marshal(entry{Version: 1, Scope: s, Record: next})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".launch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, next.TicketID+".json")); err != nil {
		return err
	}
	return syncDir(dir)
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
		return fmt.Errorf("%w: %s (%s, generation %s); inspect %s", ErrReserved, r.TicketID, r.State, r.Generation, j.root)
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
