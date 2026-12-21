package web

import (
	"sync"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// SSEBroker manages Server-Sent Events subscriptions and broadcasting.
// Subscribers receive TicketEvents on a buffered channel. When a client's
// channel is full, the subscription closes so the client can resynchronize.
type SSEBroker struct {
	mu             sync.Mutex
	clients        map[chan TicketEvent]struct{}
	primaryChanges map[chan PeerChanges]struct{}
	pluginChanges  map[chan pluginChanges]struct{}
	replay         *sseReplay
	replayReaders  int
}

func NewSSEBroker() *SSEBroker {
	return &SSEBroker{
		clients: make(map[chan TicketEvent]struct{}),
	}
}

// HasSubscribers lets the daemon skip sampling live output when no one is listening.
func (b *SSEBroker) HasSubscribers() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.clients) > 0 || b.replayReaders > 0
}

// Subscribe returns a channel that receives broadcast events and an
// unsubscribe function. The caller must call unsubscribe when done.
func (b *SSEBroker) Subscribe() (<-chan TicketEvent, func()) {
	ch := make(chan TicketEvent, 64)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()

	unsubscribe := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.clients[ch]; ok {
			delete(b.clients, ch)
			close(ch)
		}
	}
	return ch, unsubscribe
}

// A note reaction and a ready terminal need not change the card.
type PeerChanges struct {
	Tickets map[string]bool `json:"tickets,omitempty"` // true if the terminal became ready
	Config  bool            `json:"config,omitempty"`
}

// Each channel has one writer. Merge into the pending batch only after taking
// it back from the channel, so the reader always owns an immutable snapshot.
func queuePeerChanges(ch chan PeerChanges, next PeerChanges) {
	select {
	case pending := <-ch:
		pending.Config = pending.Config || next.Config
		if pending.Tickets == nil {
			pending.Tickets = next.Tickets
		} else {
			for id, ready := range next.Tickets {
				pending.Tickets[id] = pending.Tickets[id] || ready
			}
		}
		next = pending
	default:
	}
	ch <- next
}

func (b *SSEBroker) subscribePrimary() (<-chan PeerChanges, func()) {
	ch := make(chan PeerChanges, 1)
	b.mu.Lock()
	if b.primaryChanges == nil {
		b.primaryChanges = make(map[chan PeerChanges]struct{})
	}
	b.primaryChanges[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() { b.mu.Lock(); delete(b.primaryChanges, ch); b.mu.Unlock() }
}

type pluginChanges map[string]pluginwire.PluginChange

func (b *SSEBroker) subscribePlugins() (<-chan pluginChanges, func()) {
	ch := make(chan pluginChanges, 1)
	b.mu.Lock()
	if b.pluginChanges == nil {
		b.pluginChanges = make(map[chan pluginChanges]struct{})
	}
	b.pluginChanges[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() { b.mu.Lock(); delete(b.pluginChanges, ch); b.mu.Unlock() }
}

// As with card changes, take back the pending batch before merging. A full
// refresh covers every instance, including later updates in the same batch.
func queuePluginChange(ch chan pluginChanges, change pluginwire.PluginChange) {
	var pending pluginChanges
	select {
	case pending = <-ch:
	default:
	}
	if pending == nil || change.Plugin == "" {
		pending = pluginChanges{change.Plugin: change}
	} else if _, full := pending[""]; !full {
		pending[change.Plugin] = change
	}
	ch <- pending
}

// Broadcast sends an event to all subscribed clients. If a client's
// channel is full, that subscription closes without blocking other clients.
func (b *SSEBroker) Broadcast(event TicketEvent) {
	event.Ticket.trimEventOutputs()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.replay != nil {
		b.enqueueReplayLocked(&event)
	}
	if event.Ticket.Source == "" {
		switch event.Type {
		case "plugins_updated":
			for ch := range b.pluginChanges {
				queuePluginChange(ch, event.PluginChange)
			}
		case "ticket_updated", "ticket_deleted", "ticket_restored", "terminal_ready", "config_reloaded":
			for ch := range b.primaryChanges {
				changes := PeerChanges{Config: event.Type == "config_reloaded"}
				if !changes.Config && event.Ticket.ID != "" {
					changes.Tickets = map[string]bool{event.Ticket.ID: event.Type == "terminal_ready"}
				}
				queuePeerChanges(ch, changes)
			}
		}
	}
	for ch := range b.clients {
		select {
		case ch <- event:
		default:
			delete(b.clients, ch)
			close(ch)
		}
	}
}
