package web

import "sync"

// SSEBroker manages Server-Sent Events subscriptions and broadcasting.
// Subscribers receive TicketEvents on a buffered channel. When a client's
// channel is full, the subscription closes so the client can resynchronize.
type SSEBroker struct {
	mu            sync.Mutex
	clients       map[chan TicketEvent]struct{}
	replay        *sseReplay
	replayReaders int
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

// Broadcast sends an event to all subscribed clients. If a client's
// channel is full, that subscription closes without blocking other clients.
func (b *SSEBroker) Broadcast(event TicketEvent) {
	event.Ticket.trimEventOutputs()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.replay != nil {
		b.enqueueReplayLocked(&event)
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
