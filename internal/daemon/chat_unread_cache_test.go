package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/web"
)

func unreadTestChat(t testing.TB, d *Daemon, i int, contents string) (assistant.Thread, string) {
	t.Helper()
	thread := assistant.Thread{ID: fmt.Sprintf("chat%04d", i), Kind: config.AgentKindPi, SessionID: "session", Turns: 1}
	store := d.assistantStore(d.config())
	require.NoError(t, store.Save(thread))
	dir, err := store.PiSessionDir(thread.ID)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "s.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return thread, path
}

func TestChatUnreadCacheBeyondTapeLimit(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.assistantConfig("pi"))
	const chats = transcriptCacheEntries + 1
	first, path := unreadTestChat(t, d, 0, piChatReply)
	for i := 1; i < chats; i++ {
		unreadTestChat(t, d, i, piChatReply)
	}
	var parses atomic.Int32
	d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) {
		parses.Add(1)
		return parseTranscript(r, pi)
	}
	check := func(firstUnread int) {
		t.Helper()
		rows, err := d.ListAssistantThreads()
		require.NoError(t, err)
		require.Len(t, rows, chats)
		require.Equal(t, firstUnread, rows[0].Unread)
		for _, row := range rows[1:] {
			require.Equal(t, 1, row.Unread)
		}
	}
	info := chatActivityUnread(t, d, first.ID, 1, "e0")
	check(1)
	clock := d.transcripts.clock
	check(1)
	require.Equal(t, clock, d.transcripts.clock, "a warm list must not access the cached tapes")
	require.EqualValues(t, chats, parses.Load())
	require.Len(t, d.transcripts.entries, transcriptCacheEntries)
	require.NoError(t, d.MarkChatRead(first.ID, info.ReadThrough))
	check(0)
	dir, err := d.assistantStore(d.config()).Dir(first.ID)
	require.NoError(t, err)
	receipts := filepath.Join(dir, "read.json")
	st, err := os.Stat(receipts)
	require.NoError(t, err)
	data, err := os.ReadFile(receipts)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(receipts+".new", []byte(strings.Replace(string(data), `"e`, `"z`, 1)), 0o600))
	require.NoError(t, os.Chtimes(receipts+".new", st.ModTime(), st.ModTime()))
	require.NoError(t, os.Rename(receipts+".new", receipts))
	check(1)
	require.NoError(t, os.WriteFile(receipts, []byte("{torn"), 0o600))
	check(0)
	require.NoError(t, os.Remove(receipts))
	check(1)
	require.EqualValues(t, chats, parses.Load(), "only the receipts changed")
	chatActivityUnread(t, d, first.ID, 1, "e0")
	require.EqualValues(t, chats+1, parses.Load(), "the summary must not pin the first tape")
	appendFile(t, path, piChatReply)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			rows, err := d.ListAssistantThreads()
			if assert.NoError(t, err) && assert.Len(t, rows, chats) {
				assert.Equal(t, 2, rows[0].Unread)
			}
		})
	}
	wg.Wait()
	check(2)
	require.EqualValues(t, chats+2, parses.Load())
}

func TestChatUnreadCacheStrictDiscovery(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("claude")
	d := h.newDaemon(cfg)
	thread := assistant.Thread{ID: "chat0000", Kind: config.AgentKindClaude, Agent: "assistant", SessionID: "session", Turns: 1}
	require.NoError(t, d.assistantStore(cfg).Save(thread))
	check := func(n int) {
		t.Helper()
		rows, err := d.ListAssistantThreads()
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, n, rows[0].Unread)
	}
	setRoot := func(contents string) string {
		t.Helper()
		root := t.TempDir()
		cfg.Agents[thread.Agent] = config.Agent{Binary: "claude", Environment: map[string]string{"CLAUDE_CONFIG_DIR": root}}
		path := filepath.Join(root, "projects", "a", "session.jsonl")
		appendFile(t, path, contents)
		return path
	}
	setRoot(claudeTextJSONL("one"))
	check(1)
	check(1)
	path := setRoot(claudeTextJSONL("one") + claudeTextJSONL("two"))
	check(2)
	other := filepath.Join(filepath.Dir(filepath.Dir(path)), "b", "session.jsonl")
	appendFile(t, other, claudeTextJSONL("ambiguous"))
	check(0)
	require.NoError(t, os.Remove(other))
	check(2)
	child := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-01.jsonl")
	appendFile(t, child, claudeTextJSONL("delegated"))
	check(2)
	appendFile(t, child, strings.Repeat("x", 2<<20))
	check(0)
	require.NoError(t, os.Remove(child))
	check(2)
	st, err := os.Stat(path)
	require.NoError(t, err)
	if _, ok := identityOf(st); ok {
		require.NoError(t, os.WriteFile(path, []byte(claudeTextJSONL("one")+claudeTextJSONL("   ")), 0o600))
		require.NoError(t, os.Chtimes(path, st.ModTime(), st.ModTime()))
		check(1)
	}
	require.NoError(t, os.Truncate(path, 0))
	check(0)
	appendFile(t, path, claudeTextJSONL("new"))
	check(1)
	require.NoError(t, os.Remove(path))
	check(0)
}

func TestChatUnreadCacheUnstableAndFailedReads(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.assistantConfig("pi"))
	thread, path := unreadTestChat(t, d, 0, piChatReply)
	parses := 0
	d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) {
		parses++
		if parses == 1 {
			return logfmt.Tape{}, io.ErrUnexpectedEOF
		}
		tape, err := parseTranscript(r, pi)
		if parses == 2 {
			appendFile(t, path, piChatReply)
		}
		return tape, err
	}
	for _, n := range []int{0, 1, 2, 2} {
		require.Equal(t, n, d.chatUnreadSummary(d.config(), thread, nil))
		if n < 2 {
			require.Empty(t, d.unread.entries)
		}
	}
	require.Equal(t, 3, parses)
	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(path, 0))
		require.Zero(t, d.chatUnreadSummary(d.config(), thread, nil))
		require.NoError(t, os.Chmod(path, 0o600))
		require.Equal(t, 2, d.chatUnreadSummary(d.config(), thread, nil))
	}
}

func TestChatUnreadCacheBotRotationAndCards(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	cfg.Bots = map[string]config.BotProfile{"scout": {Agent: "assistant"}}
	d := h.newDaemon(cfg)
	thread := assistant.Thread{ID: assistant.BotChatID("scout"), Purpose: assistant.PurposeBot, BotID: "scout", Kind: config.AgentKindPi, SessionID: "first"}
	store := d.botChatStore(cfg)
	require.NoError(t, store.Save(thread))
	dir, err := store.PiSessionDir(thread.ID)
	require.NoError(t, err)
	first := filepath.Join(dir, "first", "s.jsonl")
	second := filepath.Join(dir, "second", "s.jsonl")
	appendFile(t, first, piChatReply)
	info := chatActivityUnread(t, d, thread.ID, 1, "e0")
	require.NoError(t, d.MarkChatRead(thread.ID, info.ReadThrough))
	read, err := store.LoadReadReceipts(thread.ID)
	require.NoError(t, err)
	read["rjob:2"] = true
	require.NoError(t, store.SaveReadReceipts(thread.ID, read))
	card := web.BotChatRun{AutomationID: "job", N: 2}
	check := func(n int) {
		t.Helper()
		require.Equal(t, n, d.chatUnreadSummary(cfg, thread, []web.BotChatRun{card}))
	}
	check(0)
	thread.BotSessions = []assistant.BotSession{{Kind: thread.Kind, ID: "first"}}
	thread.SessionID = "second"
	appendFile(t, second, piChatReply)
	check(1) // The duplicate in the second session has its own receipt.
	card.N = 1
	check(2)
	appendFile(t, first, piChatReply)
	check(3)
	other := filepath.Join(dir, "first", "ambiguous.jsonl")
	appendFile(t, other, piChatReply)
	check(1) // A failed history read drops all replies but keeps the card.
	require.NoError(t, os.Remove(other))
	check(3)
	require.NoError(t, os.Remove(first))
	check(1)
	appendFile(t, first, piChatReply+piChatReply)
	check(3)
	require.NoError(t, os.Remove(second))
	check(1) // The current session was already visible to the activity reader.
	d = h.newDaemon(cfg)
	check(2) // Before the first activity read, a missing session can be a new turn.
}

func TestChatUnreadCacheBounds(t *testing.T) {
	var c chatUnreadCache
	for i := range chatUnreadEntries {
		c.store(fmt.Sprint(i), &cachedUnread{})
	}
	require.NotNil(t, c.get("0"))
	c.store("next", &cachedUnread{})
	require.Len(t, c.entries, chatUnreadEntries)
	require.NotNil(t, c.get("0"))
	require.Nil(t, c.get("1"))
	for i := range 3 {
		c.store(fmt.Sprint(i), &cachedUnread{sessions: []unreadSession{{replies: make([][16]byte, chatUnreadBytes/32)}}})
		require.LessOrEqual(t, c.bytes, chatUnreadBytes)
	}
	require.Len(t, c.entries, 1)
	require.NotNil(t, c.get("2"))
}

// The 30 parsed tapes exceed the transcript cache's byte limit. Each poll
// visits the threads in the same order, so reading every tape evicts the next one.
func BenchmarkListAssistantThreadsUnread(b *testing.B) {
	const chats, replies = 30, 1000
	line := strings.Replace(piChatReply, "I found another ticket.", strings.Repeat("x", 1024), 1)
	contents := strings.Repeat(line, replies)
	for _, n := range []int{0, 990} {
		b.Run(fmt.Sprintf("read=%d", n), func(b *testing.B) {
			d := &Daemon{assistant: newAssistantState()}
			d.cfg.Store(&config.Config{LogsDir: b.TempDir()})
			tape, err := parseTranscript(strings.NewReader(contents), true)
			require.NoError(b, err)
			_, _, keys := chatUnread(tape.Events, nil, nil, true)
			require.Len(b, keys, replies)
			read := make(map[string]bool, n)
			for _, key := range keys[:n] {
				read[key] = true
			}
			for i := range chats {
				thread, _ := unreadTestChat(b, d, i, contents)
				if n != 0 {
					require.NoError(b, d.assistantStore(d.config()).SaveReadReceipts(thread.ID, read))
				}
			}
			rows, err := d.ListAssistantThreads()
			require.NoError(b, err)
			require.Len(b, rows, chats)
			require.Less(b, len(d.transcripts.entries), chats)
			b.ReportAllocs()
			for b.Loop() {
				rows, err = d.ListAssistantThreads()
				if err != nil || len(rows) != chats || rows[0].Unread != replies-n {
					b.Fatalf("unexpected chat list: %v, %v", rows, err)
				}
			}
		})
	}
}
