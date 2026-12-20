package daemon

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"unsafe"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

// A chat list can visit more tapes than the transcript cache holds. Keep
// only reply identities so new receipts and bot runs need no tape at all.
const (
	chatUnreadEntries = 1024
	chatUnreadBytes   = 8 << 20
)

type unreadSession struct {
	source  [32]byte
	replies [][16]byte
}

type cachedUnread struct {
	sessions []unreadSession
	receipts fileIdentity
	cards    [32]byte
	count    int
	bytes    int
	used     uint64
}

func (e *cachedUnread) matches(prev *cachedUnread) bool {
	return prev != nil && e.receipts == prev.receipts && e.cards == prev.cards &&
		slices.EqualFunc(e.sessions, prev.sessions, func(a, b unreadSession) bool { return a.source == b.source })
}

// Only the eviction counters change after publication. No file reads run
// under the cache lock.
type chatUnreadCache struct {
	mu      sync.Mutex
	entries map[string]*cachedUnread
	bytes   int
	clock   uint64
}

func (c *chatUnreadCache) get(id string) *cachedUnread {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[id]
	if entry != nil {
		c.clock++
		entry.used = c.clock
	}
	return entry
}

func (c *chatUnreadCache) store(id string, entry *cachedUnread) {
	entry.bytes = len(id) + int(unsafe.Sizeof(*entry)) + len(entry.sessions)*int(unsafe.Sizeof(unreadSession{}))
	for _, session := range entry.sessions {
		entry.bytes += cap(session.replies) * 16
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*cachedUnread)
	}
	if old := c.entries[id]; old != nil {
		c.bytes -= old.bytes
		delete(c.entries, id)
	}
	if entry.bytes > chatUnreadBytes {
		return
	}
	for len(c.entries) >= chatUnreadEntries || c.bytes+entry.bytes > chatUnreadBytes {
		var oldest string
		age := ^uint64(0)
		for k, e := range c.entries {
			if e.used < age {
				oldest, age = k, e.used
			}
		}
		c.bytes -= c.entries[oldest].bytes
		delete(c.entries, oldest)
	}
	c.clock++
	entry.used = c.clock
	c.entries[id] = entry
	c.bytes += entry.bytes
}

// Open on hits too. A receipt file that the store can no longer read must
// not validate a previous count. The zero identity means no receipts yet.
func chatReceiptVersion(store *assistant.Store, id string) (fileIdentity, bool) {
	dir, err := store.Dir(id)
	if err != nil {
		return fileIdentity{}, false
	}
	f, err := os.Open(filepath.Join(dir, "read.json"))
	if err != nil {
		return fileIdentity{}, os.IsNotExist(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fileIdentity{}, false
	}
	return identityOf(info)
}

func chatRunVersion(cards []web.BotChatRun) [32]byte {
	if len(cards) == 0 {
		return [32]byte{}
	}
	h := sha256.New()
	for _, card := range cards {
		fmt.Fprintf(h, "%q:%d;", card.AutomationID, card.N)
	}
	return [32]byte(h.Sum(nil))
}

func (d *Daemon) chatUnreadSummary(cfg *config.Config, thread assistant.Thread, cards []web.BotChatRun) int {
	if thread.SessionID == "" && len(thread.BotSessions) == 0 && len(cards) == 0 {
		return 0
	}
	prev := d.unread.get(thread.ID)
	sessions, stable := d.unreadSessions(cfg, thread, prev)
	store := d.assistantThreadStore(cfg, thread.ID)
	version, known := chatReceiptVersion(store, thread.ID)
	next := &cachedUnread{sessions: sessions, receipts: version, cards: chatRunVersion(cards)}
	if stable && known && next.matches(prev) {
		return prev.count
	}
	var read map[string]bool
	if !known || version != (fileIdentity{}) {
		var err error
		read, err = store.LoadReadReceipts(thread.ID)
		if err != nil {
			return 0
		}
	}
	next.count, _, _ = chatUnread(nil, cards, read, false)
	// Identical replies can span rotated sessions. Assign ordinals in the
	// order that prependBotHistory displays the combined history.
	var replies chatReplies
	for _, session := range next.sessions {
		if len(read) == 0 {
			next.count += len(session.replies)
			continue
		}
		for _, hash := range session.replies {
			if !read[replies.key(hash)] {
				next.count++
			}
		}
	}
	if stable && known {
		if after, ok := chatReceiptVersion(store, thread.ID); ok && after == version {
			d.unread.store(thread.ID, next)
		}
	}
	return next.count
}

func (d *Daemon) unreadSessions(cfg *config.Config, thread assistant.Thread, prev *cachedUnread) ([]unreadSession, bool) {
	if thread.SessionID == "" && len(thread.BotSessions) == 0 {
		return nil, true
	}
	// A bot can rotate away from an admitted turn that never wrote a file.
	// The current session may be missing only until activity has seen it.
	allowMissing := false
	if thread.Purpose == assistant.PurposeBot {
		stamp, _ := d.assistant.sampleActivity(thread.ID)
		allowMissing = !stamp.sessionSeen
	}
	sessions := make([]unreadSession, len(thread.BotSessions)+1)
	stable := true
	for i := range sessions {
		session := thread
		past := i < len(thread.BotSessions)
		if past {
			session.Kind, session.SessionID = thread.BotSessions[i].Kind, thread.BotSessions[i].ID
		}
		var old unreadSession
		if prev != nil && i < len(prev.sessions) {
			old = prev.sessions[i]
		}
		current, ok, err := d.unreadSession(cfg, session, past || allowMissing, old)
		if err != nil {
			// Activity cannot assemble a partial history. Run cards still count.
			return nil, false
		}
		sessions[i] = current
		stable = stable && ok
	}
	return sessions, stable
}

func (d *Daemon) unreadSession(cfg *config.Config, thread assistant.Thread, allowMissing bool, prev unreadSession) (unreadSession, bool, error) {
	path, err := d.assistantSessionPathStrict(cfg, thread)
	if allowMissing && (assistantMissingSessionDir(err, thread) || (path == "" && err == nil)) {
		return unreadSession{}, true, nil
	}
	if err != nil {
		return unreadSession{}, false, err
	}
	if path == "" {
		return unreadSession{}, false, web.ErrAssistantActivityUnavailable
	}
	var current unreadSession
	tape, version, err := d.transcripts.readShared(path, thread.Kind == config.AgentKindPi, nil, func(key string) bool {
		current.source = sha256.Sum256([]byte(key))
		return current.source == prev.source
	})
	if err != nil {
		return unreadSession{}, false, err
	}
	if version != "" && current.source == prev.source {
		return prev, true, nil
	}
	var replies chatReplies
	for _, event := range tape.Events {
		if hash, ok := replies.hash(event); ok {
			current.replies = append(current.replies, hash)
		}
	}
	return current, version != "", nil
}
