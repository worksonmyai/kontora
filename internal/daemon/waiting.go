package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
)

// defaultWaitPollInterval is how often a run's poller stats its marker. The
// extension and the agent process have no channel to the daemon, so the marker
// file is the only signal, and a stat every couple of seconds costs less than
// an fsnotify watcher per concurrent run.
const defaultWaitPollInterval = 2 * time.Second

// waitingState is what the daemon holds for a run whose agent is blocked on a
// question tool. It exists only while that process is alive, so it lives in
// memory rather than in the ticket file: persisting it would leave stale state
// behind after a crash and rewrite the markdown for every question.
type waitingState struct {
	Invocation   string
	RawStartedAt string
	Tool         string
	ToolCallID   string
	Since        time.Time
	Question     string
}

// waitMarker is the on-disk form the pi extension writes.
type waitMarker struct {
	Tool       string `json:"tool"`
	ToolCallID string `json:"tool_call_id"`
	StartedAt  string `json:"started_at"`
	Question   string `json:"question"`
}

// readWaitMarker parses the marker at path, or returns nil when it is absent or
// unreadable. seen stands in for a start time the extension wrote in a form
// this daemon cannot parse, so a badge still gets a clock.
func readWaitMarker(path string, seen time.Time) *waitingState {
	st, _ := loadWaitMarker(path, seen)
	return st
}

func loadWaitMarker(path string, seen time.Time) (*waitingState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m waitMarker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.Tool == "" {
		return nil, errors.New("question marker has no tool")
	}
	since, err := time.Parse(time.RFC3339, m.StartedAt)
	rawStartedAt := m.StartedAt
	if err != nil {
		since = seen
		rawStartedAt = ""
	}
	return &waitingState{
		RawStartedAt: rawStartedAt,
		Tool:         m.Tool,
		ToolCallID:   m.ToolCallID,
		// Normalized so applyWaitMarker's == holds across polls: parsing an
		// offset like +02:00 builds a fresh location each time, and the ticker's
		// own time carries a monotonic reading. Either would compare unequal to
		// itself and rebroadcast the same wait every tick.
		Since:    since.UTC(),
		Question: m.Question,
	}, nil
}

func (d *Daemon) watchAgentQuestion(ticketID, path string) func() {
	if path == "" {
		return func() {}
	}
	// A run killed mid-question can leave a marker for the next run to read.
	os.Remove(path)
	stop := d.startWaitWatcher(ticketID, path)
	return func() {
		stop()
		d.clearWaiting(ticketID)
		os.Remove(path)
	}
}

// startWaitWatcher polls one run's marker until the returned stop function is
// called. stop does not return until the poller has, so a caller that clears
// the ticket's waiting state right after cannot have a tick already in flight
// put it straight back.
func (d *Daemon) startWaitWatcher(ticketID, path string) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.watchWaitMarker(ctx, ticketID, path)
	}()
	return func() {
		cancel()
		<-done
	}
}

// watchWaitMarker follows one run's marker until ctx ends.
func (d *Daemon) watchWaitMarker(ctx context.Context, ticketID, path string) {
	invocation := newSessionID()
	ticker := time.NewTicker(d.waitPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			st := readWaitMarker(path, now)
			if st != nil {
				st.Invocation = invocation
			}
			d.applyWaitMarker(ticketID, st)
		}
	}
}

// applyWaitMarker stores what the poller read and broadcasts when anything a
// reader can see has changed, including a second question replacing the first.
func (d *Daemon) applyWaitMarker(ticketID string, st *waitingState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	prev, had := d.waiting[ticketID]
	// Tracked per tool call for the whole run rather than against the previous
	// marker: the pi extension rewrites the marker back to an older still-open
	// question when a newer one is answered, and the previous marker alone
	// reads that as a new question. Question text changing under one tool call
	// is the same question reworded, and clearing the marker is never a new
	// one.
	newQuestion := st != nil && !d.waitAnnounced[ticketID][st.ToolCallID]
	if st == nil {
		// The run is no longer blocked. Its answered questions go with it: the
		// next run's tool call IDs are its own.
		delete(d.waitAnnounced, ticketID)
		if !had {
			return
		}
		delete(d.waiting, ticketID)
	} else {
		// An unparseable started_at falls back to the poll's own time, which
		// differs every tick. Carrying the first one forward keeps the badge's
		// clock growing and the same wait from rebroadcasting every 2s.
		if had && prev.Tool == st.Tool && prev.ToolCallID == st.ToolCallID && prev.Question == st.Question {
			st.Since = prev.Since
		}
		if had && prev == *st {
			return
		}
		d.waiting[ticketID] = *st
	}
	if newQuestion {
		if d.waitAnnounced == nil {
			d.waitAnnounced = make(map[string]map[string]bool)
		}
		if d.waitAnnounced[ticketID] == nil {
			d.waitAnnounced[ticketID] = make(map[string]bool)
		}
		d.waitAnnounced[ticketID][st.ToolCallID] = true
		d.notifyWaitingLocked(ticketID, *st)
	}
	d.broadcastTicketUpdate(ticketID)
}

// notifyWaitingLocked sends the waiting pseudo-status for one new question.
// It reads the ticket out of d.tickets under the lock applyWaitMarker already
// holds, because the poller has only the ticket ID.
//
// waiting deliberately never enters the dispatcher's remembered-status map: it
// is not a status the ticket ever held, and recording it would make the next
// real status write diff against it.
func (d *Daemon) notifyWaitingLocked(ticketID string, st waitingState) {
	if !d.notifier.Live() {
		return
	}
	ts, ok := d.tickets[ticketID]
	if !ok {
		return
	}
	target := d.notifyTarget(ts.ticket)
	// A question is what the run is blocked on now; the summary and the error
	// belong to the run before it.
	f := target.fields
	f.Summary, f.LastError = "", ""
	f.Question = st.Question
	d.notifier.Waiting(ticketID, target.want, target.channels, f)
}

// pendingWait is the waiting state of a ticket right now, for a caller that has
// to read it before the run's cleanup drops it.
func (d *Daemon) pendingWait(ticketID string) (waitingState, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, ok := d.waiting[ticketID]
	return st, ok
}

func (d *Daemon) finalPendingQuestion(ticketID, path string) *waitingState {
	if path == "" {
		return nil
	}
	// Pi removes the marker when the tool returns, not when the session stops.
	// The last poll may predate either the question or its answer.
	question, err := loadWaitMarker(path, time.Now())
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return question
	}
	st, ok := d.pendingWait(ticketID)
	if !ok {
		return nil
	}
	return &st
}

// clearWaiting drops a ticket's waiting state when its run ends, whatever ended
// it. A ticket that was not waiting is left alone, and broadcasts nothing.
func (d *Daemon) clearWaiting(ticketID string) {
	d.applyWaitMarker(ticketID, nil)
}

// runnerFailureReason is what the ticket pauses with when the runner returns an
// error. A stage deadline that fired while the agent was blocked on a question
// names it: the bare timeout reads as a stuck agent and says nothing about the
// question nobody answered. The original error is kept whole, because existing
// notes and searches match on its text.
//
// The caller snapshots the marker before clearing the run's waiting state.
func runnerFailureReason(runnerErr error, question *waitingState) string {
	reason := "runner failed: " + runnerErr.Error()
	if question == nil || !errors.Is(runnerErr, context.DeadlineExceeded) {
		return reason
	}
	return reason + pendingQuestionSuffix(*question)
}

func pendingQuestionSuffix(st waitingState) string {
	suffix := " (agent was waiting on " + st.Tool
	if st.Question != "" {
		suffix += ": " + st.Question
	}
	return suffix + ")"
}
