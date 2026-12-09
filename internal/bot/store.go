package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

var ErrConflict = errors.New("bot state changed")

// ErrNotDurable means the new state is visible, but syncing its directory failed.
var ErrNotDurable = errors.New("bot state replaced without confirmed durability")

const MaxText = 64 << 10

type Source struct {
	ThreadID     string `json:"thread_id,omitempty"`
	Turn         int    `json:"turn,omitempty"`
	AutomationID string `json:"automation_id,omitempty"`
	Run          uint64 `json:"run,omitempty"`
}

type Revision struct {
	Revision uint64    `json:"revision"`
	Text     string    `json:"text"`
	Source   Source    `json:"source"`
	At       time.Time `json:"at"`
}

type Receipt struct {
	ID       string          `json:"id"`
	Action   string          `json:"action"`
	Digest   string          `json:"digest"`
	Source   Source          `json:"source"`
	Outcome  string          `json:"outcome"`
	TicketID string          `json:"ticket_id,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	At       time.Time       `json:"at"`
}

type RunRef struct {
	AutomationID string `json:"automation_id"`
	Run          uint64 `json:"run"`
}

type Question struct {
	RunRef
	Text     string `json:"text"`
	Answer   string `json:"answer,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
}

type State struct {
	Memory    []Revision        `json:"memory,omitempty"`
	Receipts  []Receipt         `json:"receipts,omitempty"`
	Questions []Question        `json:"questions,omitempty"`
	Followups map[string]RunRef `json:"followups,omitempty"`
}

func (s State) Current() Revision {
	if len(s.Memory) == 0 {
		return Revision{}
	}
	return s.Memory[len(s.Memory)-1]
}

func (s State) Question(ref RunRef) (Question, bool) {
	i := slices.IndexFunc(s.Questions, func(q Question) bool { return q.RunRef == ref })
	if i < 0 {
		return Question{}, false
	}
	return s.Questions[i], true
}

// Store belongs to one board. A running daemon holds Lock for the lifetime
// of its access to the namespace; mu serializes operations within that daemon.
type Store struct {
	root string
	mu   sync.Mutex
}

func NewStore(root string) *Store { return &Store{root: root} }

// Lock acquires the bot state namespace before startup reconciliation, even
// when no bots are configured yet. Close the file to release the lock; never
// unlink it, since contenders must lock the same inode.
func (s *Store) Lock() (*os.File, error) {
	if err := s.ensurePrivateDir(); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(s.root, ".owner.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*os.File, error) { return nil, errors.Join(err, lock.Close()) }
	info, err := lock.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return fail(errors.New("bot state lock must be a private regular file"))
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fail(fmt.Errorf("bot state directory is already owned: %s: %w", s.root, err))
		}
		return fail(err)
	}
	return lock, nil
}

func (s *Store) Reconcile(ids []string, dryRun bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	registry := make(map[string]bool)
	if err := s.read("profiles", &registry); err != nil {
		return err
	}
	changed := false
	for _, id := range ids {
		active, seen := registry[id]
		if seen && !active {
			return fmt.Errorf("%w: bot ID %q was deleted; choose a different ID", ErrConflict, id)
		}
		if !seen {
			changed, registry[id] = true, true
		}
	}
	for id, active := range registry {
		if active && !slices.Contains(ids, id) {
			changed, registry[id] = true, false
		}
	}
	if changed && !dryRun {
		return s.write("profiles", registry)
	}
	return nil
}

func (s *Store) Load(id string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(id)
}

func (s *Store) load(id string) (State, error) {
	if id == "" || strings.ContainsAny(id, "/\\\x00") {
		return State{}, errors.New("invalid bot ID")
	}
	var state State
	err := s.read("bot-"+id, &state)
	return state, err
}

func (s *Store) Update(id string, fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.load(id)
	if err != nil {
		return err
	}
	if err := fn(&state); err != nil {
		return err
	}
	return s.write("bot-"+id, state)
}

func (s *Store) WriteMemory(id string, expected uint64, text string, source Source) (Revision, error) {
	if !ValidText(text) {
		return Revision{}, errors.New("invalid learned notes")
	}
	return s.changeMemory(id, expected, source, func(State) (string, error) { return text, nil })
}

func (s *Store) UndoMemory(id string, expected, restore uint64) (Revision, error) {
	return s.changeMemory(id, expected, Source{}, func(s State) (string, error) {
		if restore == 0 {
			return "", nil
		}
		if restore > uint64(len(s.Memory)) {
			return "", fmt.Errorf("%w: memory revision %d does not exist", ErrConflict, restore)
		}
		return s.Memory[restore-1].Text, nil
	})
}

func (s *Store) changeMemory(id string, expected uint64, source Source, text func(State) (string, error)) (Revision, error) {
	var next Revision
	err := s.Update(id, func(state *State) error {
		if state.Current().Revision != expected {
			return fmt.Errorf("%w: current memory revision is %d", ErrConflict, state.Current().Revision)
		}
		value, err := text(*state)
		if err != nil {
			return err
		}
		next = Revision{Revision: expected + 1, Text: value, Source: source, At: time.Now().UTC()}
		state.Memory = append(state.Memory, next)
		return nil
	})
	return next, err
}

func ValidText(text string) bool {
	return len(text) <= MaxText && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func (s *Store) read(name string, dst any) error {
	path := filepath.Join(s.root, name+".json")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("bot state file must be a private regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := json.NewDecoder(f).Decode(dst); err != nil {
		return fmt.Errorf("decode bot state: %w", err)
	}
	return nil
}

func (s *Store) ensurePrivateDir() error {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(s.root)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("bot state directory must be private: %s", s.root)
	}
	return nil
}

func (s *Store) write(name string, src any) error {
	if err := s.ensurePrivateDir(); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.root, ".bot-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(src)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := os.Rename(f.Name(), filepath.Join(s.root, name+".json")); err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		return errors.Join(ErrNotDurable, err)
	}
	return nil
}

// DecodeArgs rejects unknown fields and extra JSON values in tool arguments.
func DecodeArgs(data json.RawMessage, dst any) error {
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	if len(data) > MaxText || data[0] != '{' {
		return errors.New("tool arguments must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("tool arguments must contain one JSON object")
	}
	return nil
}
