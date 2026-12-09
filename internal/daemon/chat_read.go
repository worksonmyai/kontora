package daemon

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) broadcastChatUpdated() {
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "assistant_chat_updated"})
	}
}

// A read snapshot names the rows the client could see. A run can finish after
// a higher-numbered run, and time alone cannot identify the replies a client saw.
type chatReadSnapshot struct {
	Thread   string   `json:"thread"`
	Receipts []string `json:"receipts,omitempty"`
}

func (d *Daemon) signChatSnapshot(data []byte) []byte {
	mac := hmac.New(sha256.New, d.assistant.readKey[:])
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func (d *Daemon) chatReadThrough(id string, receipts []string) string {
	data, _ := json.Marshal(chatReadSnapshot{Thread: id, Receipts: receipts})
	return base64.RawURLEncoding.EncodeToString(append(data, d.signChatSnapshot(data)...))
}

func (d *Daemon) MarkChatRead(id, readThrough string) error {
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	cfg := d.config()
	store := d.assistantThreadStore(cfg, id)
	thread, err := store.Load(id)
	if err != nil {
		return assistantErr(err)
	}
	if thread.Purpose == assistant.PurposeBot {
		if _, ok := cfg.Bots[thread.BotID]; !ok {
			return web.ErrAssistantNotFound
		}
	}

	raw, err := base64.RawURLEncoding.DecodeString(readThrough)
	if err != nil || len(raw) <= sha256.Size {
		return web.ErrChatReadSnapshot
	}
	data, mac := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	var snapshot chatReadSnapshot
	if !hmac.Equal(mac, d.signChatSnapshot(data)) || json.Unmarshal(data, &snapshot) != nil || snapshot.Thread != id {
		return web.ErrChatReadSnapshot
	}
	if len(snapshot.Receipts) == 0 {
		return nil
	}
	read, err := store.LoadReadReceipts(id)
	if err != nil {
		return err
	}
	changed := false
	for _, key := range snapshot.Receipts {
		if !read[key] {
			read[key], changed = true, true
		}
	}
	if !changed {
		return nil
	}
	if err := store.SaveReadReceipts(id, read); err != nil {
		return err
	}
	d.broadcastChatUpdated()
	return nil
}

func botChatRuns(runs []automation.Run, state bot.State) []web.BotChatRun {
	questions := make(map[bot.RunRef]string, len(state.Questions))
	for _, q := range state.Questions {
		questions[q.RunRef] = q.Text
	}
	cards := make([]web.BotChatRun, 0)
	for _, run := range runs {
		if run.Phase != "terminal" || run.Outcome == "skipped" || run.CompletedAt.IsZero() {
			continue
		}
		q := questions[bot.RunRef{AutomationID: run.AutomationID, Run: run.N}]
		if strings.TrimSpace(run.Result) == "" && strings.TrimSpace(q) == "" {
			continue
		}
		cards = append(cards, web.BotChatRun{
			AutomationID: run.AutomationID, N: run.N, At: run.CompletedAt.UTC(),
			Name: run.Spec.Name, Result: run.Result, Question: q,
		})
	}
	slices.SortFunc(cards, func(a, b web.BotChatRun) int {
		if cmp := a.At.Compare(b.At); cmp != 0 {
			return cmp
		}
		if cmp := strings.Compare(a.AutomationID, b.AutomationID); cmp != 0 {
			return cmp
		}
		return cmp.Compare(a.N, b.N)
	})
	return cards
}

func (d *Daemon) enrichChatActivity(store *assistant.Store, thread assistant.Thread, tape logfmt.Tape, info *web.AssistantActivityInfo) {
	var cards []web.BotChatRun
	if thread.Purpose == assistant.PurposeBot {
		// The question is stored before the run can reach its terminal phase.
		// Read runs first so a card cannot pick up a completion without its question.
		runs, err := d.botRuns(thread.BotID)
		if err == nil {
			var state bot.State
			if len(runs) > 0 {
				state, err = d.bots().Load(thread.BotID)
			}
			if err == nil {
				cards = botChatRuns(runs, state)
				info.Runs = &cards
			}
		}
	}
	read, err := store.LoadReadReceipts(thread.ID)
	if err != nil {
		return
	}
	unread, first, receipts := chatUnread(tape.Events, cards, read, true)
	info.Unread, info.FirstUnread = new(unread), first
	info.ReadThrough = d.chatReadThrough(thread.ID, receipts)
}

func (d *Daemon) chatUnreadSummary(cfg *config.Config, thread assistant.Thread, cards []web.BotChatRun) int {
	read, err := d.assistantThreadStore(cfg, thread.ID).LoadReadReceipts(thread.ID)
	if err != nil {
		return 0
	}
	var tape logfmt.Tape
	if thread.SessionID != "" || len(thread.BotSessions) > 0 {
		stamp, _ := d.assistant.sampleActivity(thread.ID)
		var version string
		tape, _, version, err = d.readCurrentChatTape(cfg, thread, stamp)
		if err == nil {
			_, err = d.prependBotHistory(cfg, thread, &tape, version)
		}
		if err != nil {
			tape = logfmt.Tape{}
		}
	}
	unread, _, _ := chatUnread(tape.Events, cards, read, false)
	return unread
}

// Count only recorded replies. The displayed tape index can move when Claude
// appends a main-session event before subagent rows, and tool results can change
// existing rows. Neither change should mark a different reply as read.
func chatUnread(events []logfmt.Event, runs []web.BotChatRun, read map[string]bool, snapshot bool) (n int, first string, receipts []string) {
	seen := make(map[[16]byte]int)
	var at, firstAt time.Time
	var hasTime bool
	for i, event := range events {
		if snapshot && event.Time != nil {
			hasTime = true
			if event.Time.After(at) {
				at = *event.Time
			}
		}
		if event.Kind != "text" || event.Subagent || strings.TrimSpace(event.Text) == "" {
			continue
		}
		if !snapshot && len(read) == 0 {
			n++
			continue
		}
		var keyData []byte
		if event.Time != nil {
			keyData = event.Time.UTC().AppendFormat(keyData, time.RFC3339Nano)
		}
		keyData = append(append(keyData, 0), event.Text...)
		digest := sha256.Sum256(keyData)
		hash := [16]byte(digest[:16])
		ordinal := seen[hash]
		seen[hash]++
		key := "e" + base64.RawURLEncoding.EncodeToString(hash[:])
		if ordinal > 0 {
			key += ":" + strconv.Itoa(ordinal)
		}
		if read[key] {
			continue
		}
		n++
		if snapshot {
			receipts = append(receipts, key)
			if first == "" {
				first, firstAt = "e"+strconv.Itoa(i), at
			}
		}
	}
	firstRun := true
	for _, run := range runs {
		key := fmt.Sprintf("r%s:%d", run.AutomationID, run.N)
		if read[key] {
			continue
		}
		n++
		if snapshot {
			receipts = append(receipts, key)
			// With no timestamps the transcript puts run cards before all tape events.
			if firstRun && (first == "" || !hasTime || run.At.UnixMilli() <= firstAt.UnixMilli()) {
				first = key
			}
			firstRun = false
		}
	}
	return n, first, receipts
}
