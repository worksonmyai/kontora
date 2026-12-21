package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	sseReplayCount = 64
	sseReplayBytes = 1 << 20
)

// The first cursor request enables replay. Both replay and live reads use the
// same ring, so a broadcast cannot fall between a replay and a subscription.
// SSEBroker.mu protects the ring. A new cursor skips all prior broadcasts,
// even if the worker has not encoded them yet.
type sseReplay struct {
	generation string
	first      uint64 // oldest slot still available
	ready      uint64 // next slot to encode
	end        uint64 // next slot to write
	slots      [sseReplayCount]sseSlot
	bytes      int // frame capacity; pending payloads share the same slots until encoding finishes
	changed    chan struct{}
}

type sseSlot struct {
	name    string
	payload any
	frame   []byte
}

func (b *SSEBroker) cursor() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.replay == nil {
		b.replay = &sseReplay{generation: rand.Text()}
	}
	return b.replay.cursor(b.replay.end)
}

func (h *sseReplay) cursor(seq uint64) string {
	return h.generation + "." + strconv.FormatUint(seq, 10)
}

func (h *sseReplay) discardFirst() {
	slot := &h.slots[h.first%sseReplayCount]
	h.bytes -= cap(slot.frame)
	*slot = sseSlot{}
	h.first++
}

// The daemon can hold its ticket lock during Broadcast. One worker encodes
// each event once, outside both locks, and exits when the queue drains.
func (b *SSEBroker) enqueueReplayLocked(event *TicketEvent) {
	h := b.replay
	if h.end-h.first == sseReplayCount {
		h.discardFirst()
	}
	h.slots[h.end%sseReplayCount] = sseSlot{name: event.Type, payload: ssePayload(event)}
	if h.ready == h.end {
		go b.encodeReplay()
	}
	h.end++
}

func (b *SSEBroker) encodeReplay() {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.replay
	for h.ready < h.end {
		seq := max(h.first, h.ready)
		slot := &h.slots[seq%sseReplayCount]
		pending := *slot
		b.mu.Unlock()
		frame := pending.encode(h.cursor(seq + 1))
		b.mu.Lock()

		h.ready = seq + 1
		if seq >= h.first { // A burst can reuse the slot during encoding.
			*slot = sseSlot{frame: frame}
			h.bytes += cap(frame)
			// If encoding fails, all earlier cursors have a gap.
			for h.first < h.ready && (frame == nil || h.bytes > sseReplayBytes) {
				h.discardFirst()
			}
		}
		if h.changed != nil {
			close(h.changed)
			h.changed = nil
		}
	}
}

func ssePayload(ev *TicketEvent) any {
	switch ev.Type {
	case "plugins_updated":
		return ev.PluginChange
	case "server_plugins_connected", "server_plugins_disconnected", "server_plugins_updated":
		return struct {
			Source string                  `json:"source"`
			Change pluginwire.PluginChange `json:"change"`
		}{ev.Ticket.Source, ev.PluginChange}
	case "config_reloaded", "companion_updated", "automations_updated", "assistant_chat_updated":
		// An empty TicketInfo would look like an update for a ticket with no ID.
		return struct{}{}
	case "server_ticket_invalidated":
		return TicketLookupRef{Source: ev.Ticket.Source, ID: ev.Ticket.ID}
	case "ticket_bot_actions_updated", "activity_updated":
		return map[string]string{"id": ev.Ticket.ID}
	}
	if strings.HasPrefix(ev.Type, "plannotator_") {
		return map[string]string{"ticket_id": ev.Ticket.ID, "outcome": ev.Outcome, "message": ev.Message}
	}
	return ev.Ticket
}

func (s sseSlot) encode(id string) []byte {
	var frame bytes.Buffer
	frame.WriteString("event: ")
	frame.WriteString(s.name)
	frame.WriteString("\ndata: ")
	if err := json.NewEncoder(&frame).Encode(s.payload); err != nil {
		return nil
	}
	frame.WriteString("id: ")
	frame.WriteString(id)
	frame.WriteString("\n\n")
	return frame.Bytes()
}

// Readers check the next slot and start waiting under the same lock.
// Two nil results mean the reader has fallen behind the oldest slot.
func (b *SSEBroker) nextFrame(seq uint64) ([]byte, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.replay
	if seq < h.first {
		return nil, nil
	}
	if seq < h.ready {
		return h.slots[seq%sseReplayCount].frame, nil
	}
	if h.changed == nil {
		h.changed = make(chan struct{})
	}
	return nil, h.changed
}

func (b *SSEBroker) replayPositions(cursor string) (seq, snapshot uint64, valid bool) {
	_, suffix, _ := strings.Cut(cursor, ".")
	seq, err := strconv.ParseUint(suffix, 10, 64)
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.replay
	if err != nil || h == nil || seq < h.first || seq > h.end || cursor != h.cursor(seq) {
		return 0, 0, false
	}
	return seq, h.end, true
}

func (b *SSEBroker) streamAfter(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, cursor string, startup bool) {
	seq, snapshot, valid := b.replayPositions(cursor)
	if valid {
		b.mu.Lock()
		b.replayReaders++
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			b.replayReaders--
			b.mu.Unlock()
		}()
	}
	flusher.Flush()

	for valid {
		if ctx.Err() != nil {
			return
		}
		frame, changed := b.nextFrame(seq)
		if frame == nil && changed == nil {
			break
		}
		// The browser can use its speculative reads once all events
		// between the config snapshot and this subscription have arrived.
		if startup && seq == snapshot {
			if _, err := io.WriteString(w, "event: caught_up\ndata: {}\n\n"); err != nil {
				return
			}
			flusher.Flush()
			startup = false
		}
		if changed != nil {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			}
		}
		if _, err := w.Write(frame); err != nil {
			return
		}
		flusher.Flush()
		seq++
	}
	// Do not advance Last-Event-ID past a gap. The client must get a new
	// cursor before it starts a replacement snapshot.
	_, _ = io.WriteString(w, "event: reset\ndata: {}\n\n")
	flusher.Flush()
}
