// Package assistant holds the pieces the dashboard's assistant pane is built
// from: the chat threads and their on-disk store, the write classifier that
// gates an agent's tool calls, the registry of the calls waiting on a person,
// and the argument list one headless turn runs with.
//
// It takes primitives and config.Agent rather than the whole config, the way
// process, worktree and prompt do; the daemon wires it.
package assistant

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/bot"
)

// Thread is one chat. Ordinary chats pin one agent session. Bot chats
// keep the earlier sessions when a runtime change requires a new one.
type Thread struct {
	// Purpose is fixed at creation. Empty preserves ordinary assistant chats.
	Purpose string `json:"purpose,omitempty"`
	// BotID binds a bot session to its owning profile. RuntimeKey pins the
	// launcher and the allowlisted runtime options without storing credentials.
	BotID      string    `json:"bot_id,omitempty"`
	RuntimeKey string    `json:"runtime_key,omitempty"`
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Agent      string    `json:"agent"`
	Kind       string    `json:"kind"`
	Model      string    `json:"model,omitempty"`
	Effort     string    `json:"effort,omitempty"`
	Cwd        string    `json:"cwd"`
	Autonomy   string    `json:"autonomy"`
	// SessionID is the reference the agent resumes on: a UUID for claude, the
	// project session id for pi. It is minted with the first turn.
	SessionID string `json:"session_id,omitempty"`
	Turns     int    `json:"turns"`
	Writes    int    `json:"writes"`
	// Submissions is bot-only. Save the receipt in the same metadata write as
	// the turn counter, before the runtime can make any board changes.
	Submissions map[string]Submission `json:"submissions,omitempty"`
	BotSessions []BotSession          `json:"bot_sessions,omitempty"`
}

type BotSession struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type RunContext struct {
	bot.RunRef
	Question string `json:"question,omitempty"`
}

// Submission records the user message even if the daemon stops before the turn completes.
type Submission struct {
	Turn    int         `json:"turn"`
	Digest  string      `json:"digest"`
	Text    string      `json:"text"`
	At      time.Time   `json:"at"`
	Context *RunContext `json:"context,omitempty"`
}

// Turn is one user message and what running it did.
type Turn struct {
	N    int    `json:"n"`
	Text string `json:"text"`
	// Context is the page the user was on, as the brief was told it. Recorded
	// so a turn says what the agent knew; the pane does not render it.
	Context   string       `json:"context,omitempty"`
	StartedAt time.Time    `json:"started_at"`
	EndedAt   time.Time    `json:"ended_at,omitzero"`
	ExitCode  int          `json:"exit_code"`
	Error     string       `json:"error,omitempty"`
	Gates     []GateRecord `json:"gates,omitempty"`
}

// GateRecord is one tool call the gate saw and what it answered.
type GateRecord struct {
	Tool     string   `json:"tool"`
	Arg      string   `json:"arg,omitempty"`
	Kind     Decision `json:"kind"`
	Verdict  Verdict  `json:"verdict"`
	Approved bool     `json:"approved,omitempty"`
}

const (
	PurposeCompanion = "companion"
	PurposeBot       = "bot"
	botIDPrefix      = "bot"
)

// IsBotID reports whether the thread ID is in the bot namespace.
func IsBotID(id string) bool { return strings.HasPrefix(id, botIDPrefix) }

func validPurpose(t Thread) bool {
	switch {
	case IsBotID(t.ID):
		return t.Purpose == PurposeBot && t.BotID != ""
	case strings.HasPrefix(t.ID, "k"):
		return t.Purpose == PurposeCompanion && t.BotID == ""
	default:
		return t.Purpose == "" && t.BotID == ""
	}
}

// ErrThreadNotFound is returned for an id no thread directory answers to.
var ErrThreadNotFound = errors.New("assistant thread not found")

// ErrThreadPurpose prevents reusing a session with different authority.
var ErrThreadPurpose = errors.New("assistant thread purpose is immutable")

// threadIDRe is what a directory name under the store root may look like. Ids
// are minted here, but they also arrive from a URL path, so they are checked
// before they reach filepath.Join.
var threadIDRe = regexp.MustCompile(`^[a-z0-9]{4,32}$`)

// ValidID reports whether an id can key a directory.
func ValidID(id string) bool { return threadIDRe.MatchString(id) }

// NewID mints a thread id.
func NewID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x", b[:])
}

// NewCompanionID reserves a namespace disjoint from the general hex IDs.
func NewCompanionID() string { return "k" + NewID() }

// BotChatID is stable within a board's bot store, where bot IDs cannot be reused.
func BotChatID(botID string) string {
	hash := sha256.Sum256([]byte(botID))
	return fmt.Sprintf("%s%x", botIDPrefix, hash[:14])
}

// TitleMax is where a thread title taken from the first message is cut.
const TitleMax = 48

// Title derives a thread title from the first user message.
func Title(text string) string {
	line := strings.TrimSpace(text)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "New chat"
	}
	if len(line) <= TitleMax {
		return line
	}
	return strings.TrimSpace(utf8Prefix(line, TitleMax-1)) + "…"
}

func utf8Prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// Store keeps threads under one root directory, one directory per thread:
//
//	<root>/<thread-id>/thread.json   the metadata above
//	<root>/<thread-id>/read.json     the board's read receipts
//	<root>/<thread-id>/turns.jsonl   one record per user turn
//	<root>/<thread-id>/turn.<n>.log  that turn's captured stdout
//	<root>/<thread-id>/pi-sessions/  a pi thread's transcript
//
// A general claude thread's transcript stays in claude's own config directory, which is
// where claude puts it and where SessionPath looks.
type Store struct{ root string }

// NewStore returns a store rooted at dir. The directory is created lazily.
func NewStore(dir string) *Store { return &Store{root: dir} }

// Root reports the directory the store writes under.
func (s *Store) Root() string { return s.root }

// Dir is the directory holding one thread.
func (s *Store) Dir(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrThreadNotFound
	}
	return filepath.Join(s.root, id), nil
}

// PiSessionDir is where a pi thread's session JSONL is written.
func (s *Store) PiSessionDir(id string) (string, error) {
	dir, err := s.Dir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "pi-sessions"), nil
}

// TurnLogPath is where one turn's captured stdout goes.
func (s *Store) TurnLogPath(id string, n int) (string, error) {
	dir, err := s.Dir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("turn.%d.log", n)), nil
}

// Save writes the thread metadata, replacing what was there.
func (s *Store) Save(t Thread) error { return s.save(t, false) }

// RotateBotSession saves a bot admission without reusing the previous runtime's session.
func (s *Store) RotateBotSession(t Thread) error { return s.save(t, true) }

func (s *Store) save(t Thread, rotate bool) error {
	dir, err := s.Dir(t.ID)
	if err != nil {
		return err
	}
	if !validPurpose(t) {
		return ErrThreadPurpose
	}
	previous, loadErr := s.Load(t.ID)
	if rotate && (loadErr != nil || t.Purpose != PurposeBot || !rotatedBotSession(previous, t)) {
		return ErrThreadPurpose
	}
	if loadErr == nil && (previous.Purpose != t.Purpose || previous.BotID != t.BotID ||
		(t.Purpose == PurposeBot && !rotate && !sameBotSession(previous, t))) {
		return ErrThreadPurpose
	}
	if loadErr != nil && !errors.Is(loadErr, ErrThreadNotFound) {
		return loadErr
	}
	mode := os.FileMode(0o755)
	if t.Purpose == PurposeBot {
		mode = 0o700
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	if t.Purpose == PurposeBot && errors.Is(loadErr, ErrThreadNotFound) {
		// Sync the new chat directory and store entries before admitting turns.
		for _, parent := range []string{s.root, filepath.Dir(s.root)} {
			f, err := os.Open(parent)
			if err != nil {
				return err
			}
			if err := errors.Join(f.Sync(), f.Close()); err != nil {
				return err
			}
		}
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	// Bot metadata also holds admission receipts for turns that can write to
	// the board. Sync it before admitting work and preserve that durability
	// on later metadata updates.
	return writeFileAtomic(filepath.Join(dir, "thread.json"), append(data, '\n'), t.Purpose == PurposeBot)
}

func sameBotSession(a, b Thread) bool {
	return a.Agent == b.Agent && a.Kind == b.Kind && a.RuntimeKey == b.RuntimeKey &&
		a.Model == b.Model && a.Effort == b.Effort && a.Cwd == b.Cwd &&
		(a.SessionID == "" || a.SessionID == b.SessionID) && slices.Equal(a.BotSessions, b.BotSessions)
}

func rotatedBotSession(a, b Thread) bool {
	if a.Cwd != b.Cwd || b.SessionID == "" || b.SessionID == a.SessionID || b.Turns != a.Turns+1 {
		return false
	}
	for _, session := range a.BotSessions {
		if session.ID == b.SessionID {
			return false
		}
	}
	if a.SessionID == "" {
		return slices.Equal(a.BotSessions, b.BotSessions)
	}
	return len(b.BotSessions) == len(a.BotSessions)+1 && slices.Equal(a.BotSessions, b.BotSessions[:len(a.BotSessions)]) &&
		b.BotSessions[len(a.BotSessions)] == (BotSession{Kind: a.Kind, ID: a.SessionID})
}

// Load reads one thread.
func (s *Store) Load(id string) (Thread, error) {
	dir, err := s.Dir(id)
	if err != nil {
		return Thread{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "thread.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Thread{}, ErrThreadNotFound
	}
	if err != nil {
		return Thread{}, err
	}
	var t Thread
	if err := json.Unmarshal(data, &t); err != nil {
		return Thread{}, fmt.Errorf("thread %s: %w", id, err)
	}
	if t.ID != id || !validPurpose(t) {
		return Thread{}, ErrThreadPurpose
	}
	return t, nil
}

// List returns every readable thread, most recently updated first. A directory
// whose thread.json is missing or unparseable is skipped rather than failing
// the listing: one bad thread must not hide the history.
func (s *Store) List() ([]Thread, error) {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return []Thread{}, nil
	}
	if err != nil {
		return nil, err
	}
	threads := make([]Thread, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		t, err := s.Load(e.Name())
		if err != nil {
			continue
		}
		threads = append(threads, t)
	}
	sort.Slice(threads, func(i, j int) bool {
		if threads[i].UpdatedAt.Equal(threads[j].UpdatedAt) {
			return threads[i].ID < threads[j].ID
		}
		return threads[i].UpdatedAt.After(threads[j].UpdatedAt)
	})
	return threads, nil
}

// LoadReadReceipts returns the reply and run identities the board has read.
func (s *Store) LoadReadReceipts(id string) (map[string]bool, error) {
	dir, err := s.Dir(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "read.json"))
	receipts := make(map[string]bool)
	if errors.Is(err, os.ErrNotExist) {
		return receipts, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &receipts); err != nil {
		return nil, err
	}
	if receipts == nil {
		return nil, errors.New("chat read state must be a JSON object")
	}
	return receipts, nil
}

// SaveReadReceipts replaces read state without touching turn metadata. The
// caller serializes read state updates and thread deletion.
func (s *Store) SaveReadReceipts(id string, receipts map[string]bool) error {
	dir, err := s.Dir(id)
	if err != nil {
		return err
	}
	data, err := json.Marshal(receipts)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "read.json"), append(data, '\n'), true)
}

// Delete removes a thread and everything under it.
func (s *Store) Delete(id string) error {
	dir, err := s.Dir(id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return ErrThreadNotFound
	}
	return os.RemoveAll(dir)
}

// AppendTurn adds one record to the thread's turn log.
func (s *Store) AppendTurn(id string, turn Turn) error {
	dir, err := s.Dir(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(turn)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "turns.jsonl"), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > 0 {
		var tail [1]byte
		if _, err := f.ReadAt(tail[:], st.Size()-1); err != nil {
			return err
		}
		// Keep a torn record from swallowing the next complete line.
		if tail[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	_, err = f.Write(append(data, '\n'))
	return err
}

// Turns reads the thread's turn log, oldest first. A line that does not parse
// is skipped: a crash mid-write must not make the whole history unreadable.
func (s *Store) Turns(id string) ([]Turn, error) {
	dir, err := s.Dir(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "turns.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return []Turn{}, nil
	}
	if err != nil {
		return nil, err
	}
	turns := []Turn{}
	for line := range strings.SplitSeq(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var t Turn
		if json.Unmarshal([]byte(line), &t) != nil {
			continue
		}
		turns = append(turns, t)
	}
	return turns, nil
}

// writeFileAtomic writes through a temporary file in the same directory, so a
// reader never sees a half-written thread.json.
func writeFileAtomic(path string, data []byte, durable bool) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if durable {
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !durable {
		return os.Rename(tmp, path)
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return parent.Sync()
}
