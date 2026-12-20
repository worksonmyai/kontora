package tmux

import (
	"context"
	"sync"
	"time"
)

type serverIdentity struct {
	socketPath string
	pid        int
	startedAt  int64
}

var monitors = struct {
	sync.Mutex
	byServer map[serverIdentity]*windowMonitor
}{byServer: make(map[serverIdentity]*windowMonitor)}

type windowMonitor struct {
	key     serverIdentity
	cancel  context.CancelFunc
	poll    uint64
	watches map[*windowWatch]uint64
}

type windowWatch struct {
	windowID string
	failures inspectFailures
	gone     chan error
}

// watchWindow reports disappearance or a query failure that outlasts this run's
// retry window. Actions and termination checks still query tmux directly.
func watchWindow(id WindowIdentity, retryWindow time.Duration) (<-chan error, func()) {
	key := serverIdentity{id.SocketPath, id.ServerPID, id.ServerStartedAt}
	w := &windowWatch{windowID: id.WindowID, failures: inspectFailures{window: retryWindow}, gone: make(chan error, 1)}
	monitors.Lock()
	defer monitors.Unlock()
	m := monitors.byServer[key]
	if m == nil {
		ctx, cancel := context.WithCancel(context.Background())
		m = &windowMonitor{key: key, cancel: cancel, watches: make(map[*windowWatch]uint64)}
		monitors.byServer[key] = m
		go m.run(ctx, id)
	}
	m.watches[w] = m.poll
	return w.gone, func() {
		monitors.Lock()
		defer monitors.Unlock()
		m.remove(w)
	}
}

func (m *windowMonitor) remove(w *windowWatch) {
	delete(m.watches, w)
	if len(m.watches) == 0 && monitors.byServer[m.key] == m {
		delete(monitors.byServer, m.key)
		m.cancel()
	}
}

func (m *windowMonitor) run(ctx context.Context, id WindowIdentity) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		// A window created during the query can be missing from the reply.
		// Only notify runs that subscribed before the query started.
		monitors.Lock()
		m.poll++
		monitors.Unlock()
		windows, err := inspectServerWindows(ctx, id)
		monitors.Lock()
		for w, joined := range m.watches {
			if joined == m.poll || w.failures.tolerate(err) || windows[w.windowID] {
				continue
			}
			w.gone <- err
			m.remove(w)
		}
		monitors.Unlock()
	}
}
