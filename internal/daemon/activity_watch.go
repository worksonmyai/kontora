package daemon

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// The agent and the tmux log sink write outside the daemon. Sample metadata
// once for all viewers. A burst must leave room for ticket events in the
// broker's 64 slots, even on boards with a high concurrency limit.
const (
	activityInterval = 400 * time.Millisecond
	activityBatch    = 8
)

type activitySource struct {
	stage     string
	run       int
	startedAt time.Time
	logPath   string
	piDir     string
	claudeDir string
	sessionID string
}

func (d *Daemon) activitySourceLocked(id string) (activitySource, bool) {
	ts := d.tickets[id]
	if ts == nil {
		return activitySource{}, false
	}
	if lr, ok := d.liveRuns[id]; ok {
		s := activitySource{stage: lr.stage, run: lr.run, startedAt: lr.startedAt}
		switch {
		case lr.params.SessionID != "":
			s.sessionID = lr.params.SessionID
			s.claudeDir = session.ClaudeConfigDir(lr.params.Env)
		case lr.params.SessionDir != "":
			s.piDir = lr.params.SessionDir
		default:
			// If setup failed, the shared stage log can still name an older run.
			s.logPath = cmp.Or(lr.rawPath, lr.params.LogFile)
			if s.logPath == "" {
				return activitySource{}, false
			}
		}
		return s, true
	}
	// Graph checks and actions write invocation logs without registering an agent.
	t := ts.ticket
	if d.running[id] == nil || !t.IsRunning() || t.GraphState == nil || !ticket.IsSafeID(t.ID) ||
		!ticket.IsSafeID(t.Stage) || !ticket.IsSafeID(t.GraphState.VisitID) || !ticket.IsSafeID(t.InvocationID) {
		return activitySource{}, false
	}
	return activitySource{logPath: graphLogPath(d.config(), t)}, true
}

type activitySample struct {
	source   activitySource
	path     string
	file     os.FileInfo
	piDir    os.FileInfo
	children string
}

func (s activitySource) sample(prev activitySample) (activitySample, error) {
	next := activitySample{source: s, path: s.logPath}
	switch {
	case s.piDir != "":
		// A retry shares its directory with previous attempts. Don't pin a
		// file that qualified only because of the one-second timestamp slack.
		next.piDir, _ = os.Stat(s.piDir)
		if prev.source == s && prev.file != nil && !prev.file.ModTime().Before(s.startedAt) && sameInitialFile(prev.piDir, next.piDir) {
			next.path = prev.path
		} else {
			next.path = newestSessionFileSince(s.piDir, s.startedAt)
		}
	case s.sessionID != "":
		if prev.source == s && prev.file != nil {
			next.path = prev.path
		} else {
			next.path = s.claudePath()
		}
	}
	if next.path == "" {
		return next, nil
	}
	stat := os.Stat
	if s.logPath != "" {
		stat = os.Lstat
	}
	info, err := stat(next.path)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return next, nil
	}
	if err != nil {
		return next, err
	}
	next.file = info
	if s.sessionID != "" {
		_, next.children, err = transcriptSubagents(next.path)
	}
	return next, err
}

// ClaudeFiles globs every project's entire history. Until Claude creates
// the session, check only the expected filename in each project.
func (s activitySource) claudePath() string {
	if !session.SafeRef(session.KindClaude, s.sessionID) {
		return ""
	}
	root := filepath.Join(expandTilde(s.claudeDir), "projects")
	projects, _ := os.ReadDir(root)
	for _, project := range projects {
		path := filepath.Join(root, project.Name(), s.sessionID+".jsonl")
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

func (s activitySample) hasOutput() bool {
	return s.children != "" || s.file != nil && s.file.Size() > 0
}

func (s activitySample) changed(prev activitySample) bool {
	// The first sample can already contain output written since the browser's
	// initial read. Creating the empty capture alone changes nothing.
	if now, before := s.hasOutput(), prev.hasOutput(); !now || !before {
		return now != before
	}
	return s.source != prev.source || s.path != prev.path || s.children != prev.children || !sameInitialFile(s.file, prev.file)
}

type activityWatcher struct {
	last map[string]activitySample
	next string
}

func (d *Daemon) activityLoop(ctx context.Context) {
	var watcher activityWatcher
	tick := time.NewTicker(activityInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			watcher.poll(ctx, d)
		}
	}
}

func (d *Daemon) activitySources() map[string]activitySource {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.liveRuns) == 0 && len(d.running) == 0 {
		return nil
	}
	sources := make(map[string]activitySource, len(d.liveRuns))
	for id := range d.liveRuns {
		if s, ok := d.activitySourceLocked(id); ok {
			sources[id] = s
		}
	}
	for id := range d.running {
		if _, registered := d.liveRuns[id]; registered {
			continue
		}
		if s, ok := d.activitySourceLocked(id); ok {
			sources[id] = s
		}
	}
	return sources
}

func (w *activityWatcher) poll(ctx context.Context, d *Daemon) {
	if !d.broker.HasSubscribers() {
		*w = activityWatcher{}
		return
	}
	sources := d.activitySources()
	if len(sources) == 0 {
		*w = activityWatcher{}
		return
	}
	if w.last == nil {
		w.last = make(map[string]activitySample)
	}
	for id := range w.last {
		if _, ok := sources[id]; !ok {
			delete(w.last, id)
		}
	}
	ids := slices.Sorted(maps.Keys(sources))
	start, _ := slices.BinarySearch(ids, w.next)
	for i := range min(activityBatch, len(ids)) {
		if ctx.Err() != nil {
			return
		}
		id := ids[(start+i)%len(ids)]
		w.next = ids[(start+i+1)%len(ids)]
		prev := w.last[id]
		next, err := sources[id].sample(prev)
		if err != nil {
			continue
		}
		w.last[id] = next
		if !next.changed(prev) {
			continue
		}
		// The runner can finish or retry while the filesystem calls are in flight.
		d.mu.Lock()
		if current, ok := d.activitySourceLocked(id); ok && current == next.source && ctx.Err() == nil {
			d.broker.Broadcast(web.TicketEvent{Type: "activity_updated", Ticket: web.TicketInfo{ID: id}})
		}
		d.mu.Unlock()
	}
}
