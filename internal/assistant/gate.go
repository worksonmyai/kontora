package assistant

import (
	"sync"
	"time"
)

// Call is one tool call the gate intercepted.
type Call struct {
	ThreadID string   `json:"thread_id"`
	Tool     string   `json:"tool"`
	Arg      string   `json:"arg,omitempty"`
	Kind     Decision `json:"kind"`
}

// Pending is a parked call as the UI reads it.
type Pending struct {
	ID string `json:"id"`
	Call
	AskedAt time.Time `json:"asked_at"`
}

type parked struct {
	pending Pending
	done    chan bool
	order   uint64
}

// Gate holds the write-classified tool calls waiting on a person. The daemon
// keeps one; each parked call blocks the agent's tool boundary until the UI
// answers or the wait times out.
type Gate struct {
	mu        sync.Mutex
	pending   map[string]*parked
	timeout   time.Duration
	nextID    func() string
	nextOrder uint64
}

// NewGate returns a gate whose parked calls are denied after timeout. A
// non-positive timeout leaves them parked until the turn ends.
func NewGate(timeout time.Duration) *Gate {
	return &Gate{
		pending: make(map[string]*parked),
		timeout: timeout,
		nextID:  NewID,
	}
}

// Park holds a call and returns its id and a channel carrying the answer: true
// to run the call, false to refuse it. The channel always yields, so the caller
// blocked on it is never stranded.
func (g *Gate) Park(c Call) (string, <-chan bool) {
	g.mu.Lock()
	g.nextOrder++
	p := &parked{
		pending: Pending{ID: g.nextID(), Call: c, AskedAt: time.Now()},
		done:    make(chan bool, 1),
		order:   g.nextOrder,
	}
	g.pending[p.pending.ID] = p
	g.mu.Unlock()

	if g.timeout > 0 {
		// A person who never answers is a refusal, not an open subprocess. The
		// timer is not held: answering removes the entry, so a timer that fires
		// after an answer names nothing and does nothing.
		time.AfterFunc(g.timeout, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.pending[p.pending.ID] == p {
				g.answerLocked(p, false)
			}
		})
	}
	return p.pending.ID, p.done
}

// Resolve answers the visible call, not a queued or already-answered call.
func (g *Gate) Resolve(id string, approve bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pending[id]
	if p == nil || p != g.firstLocked(p.pending.ThreadID) {
		return false
	}
	g.answerLocked(p, approve)
	return true
}

// Cancel refuses a specific parked call, even if it is not visible yet.
// Unlike Resolve, this is for request cleanup, not operator decisions.
func (g *Gate) Cancel(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.pending[id]; p != nil {
		g.answerLocked(p, false)
	}
}

// Pending reports the oldest parked call for a thread. Concurrent hooks must
// not replace the approval card while a person is reading it.
func (g *Gate) Pending(threadID string) (Pending, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.firstLocked(threadID); p != nil {
		return p.pending, true
	}
	return Pending{}, false
}

func (g *Gate) firstLocked(threadID string) *parked {
	var first *parked
	for _, p := range g.pending {
		if p.pending.ThreadID == threadID && (first == nil || p.order < first.order) {
			first = p
		}
	}
	return first
}

// Clear refuses every call still parked for a thread. The daemon calls it when
// a turn ends, so a card left on screen cannot resolve into an agent that is
// no longer running.
func (g *Gate) Clear(threadID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.pending {
		if p.pending.ThreadID == threadID {
			g.answerLocked(p, false)
		}
	}
}

func (g *Gate) answerLocked(p *parked, approve bool) {
	delete(g.pending, p.pending.ID)
	p.done <- approve
	close(p.done)
}
