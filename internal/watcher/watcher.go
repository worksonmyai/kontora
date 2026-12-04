package watcher

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

type Op int

const (
	OpChanged Op = iota // create or write
	OpRemoved           // remove or rename
)

type Event struct {
	Path string
	Op   Op
}

// Filter decides whether a path the watcher saw is worth reporting. It runs
// before the debounce, so a rejected path never starts a timer.
type Filter func(path string) bool

type Watcher struct {
	fsw      *fsnotify.Watcher
	events   chan Event
	errors   chan error
	debounce time.Duration
	filter   Filter

	mu     sync.Mutex
	timers map[string]*time.Timer
	batch  bool

	closing   chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// New watches dir and reports debounced events for the paths filter accepts.
// A nil filter reports every path.
func New(dir string, debounce time.Duration, filter Filter) (*Watcher, error) {
	return NewDirs(debounce, filter, dir)
}

func NewDirs(debounce time.Duration, filter Filter, dirs ...string) (*Watcher, error) {
	return newWatcher(debounce, filter, false, dirs)
}

// NewBatch reports one event for a burst of matching changes across any of its watched directories.
func NewBatch(debounce time.Duration, filter Filter) (*Watcher, error) {
	return newWatcher(debounce, filter, true, nil)
}

func newWatcher(debounce time.Duration, filter Filter, batch bool, dirs []string) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		if err := fsw.Add(dir); err != nil {
			fsw.Close()
			return nil, err
		}
	}

	capacity := 64
	if batch {
		capacity = 1
	}
	w := &Watcher{
		fsw:      fsw,
		events:   make(chan Event, capacity),
		errors:   make(chan error, 8),
		debounce: debounce,
		filter:   filter,
		batch:    batch,
		timers:   make(map[string]*time.Timer),
		closing:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	go w.loop()
	return w, nil
}

func (w *Watcher) Events() <-chan Event { return w.events }
func (w *Watcher) Errors() <-chan error { return w.errors }

// Signal schedules a rescan using the same debounce as a batch of file events.
func (w *Watcher) Signal() { w.debounceEmit("", OpChanged) }

func (w *Watcher) Add(dir string) error { return w.fsw.Add(dir) }
func (w *Watcher) Dirs() []string       { return w.fsw.WatchList() }

func (w *Watcher) Remove(dir string) error {
	err := w.fsw.Remove(dir)
	if errors.Is(err, fsnotify.ErrNonExistentWatch) {
		return nil
	}
	return err
}

func (w *Watcher) Close() error {
	w.closeOnce.Do(func() {
		close(w.closing)
		w.closeErr = w.fsw.Close()
		<-w.done
		w.mu.Lock()
		for _, t := range w.timers {
			t.Stop()
		}
		clear(w.timers)
		w.mu.Unlock()
	})
	return w.closeErr
}

func (w *Watcher) loop() {
	defer close(w.done)
	for {
		select {
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.handle(ev)
		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			select {
			case w.errors <- err:
			case <-w.closing:
				return
			}
		}
	}
}

func (w *Watcher) handle(ev fsnotify.Event) {
	path, err := filepath.Abs(ev.Name)
	if err != nil {
		path = ev.Name
	}

	if w.filter != nil && !w.filter(path) {
		return
	}

	var op Op
	switch {
	case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
		op = OpRemoved
	case ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write):
		op = OpChanged
	default:
		return
	}

	w.debounceEmit(path, op)
}

func (w *Watcher) debounceEmit(path string, op Op) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.closing:
		return
	default:
	}

	key := path
	if w.batch {
		key = ""
	}
	if prior := w.timers[key]; prior != nil {
		prior.Stop()
	}

	var timer *time.Timer
	timer = time.AfterFunc(w.debounce, func() {
		w.mu.Lock()
		if w.timers[key] != timer {
			w.mu.Unlock()
			return
		}
		delete(w.timers, key)
		w.mu.Unlock()

		event := Event{Path: path, Op: op}
		if w.batch {
			select {
			case w.events <- event:
			default:
			}
			return
		}
		select {
		case w.events <- event:
		case <-w.closing:
		}
	})
	w.timers[key] = timer
}

// MarkdownFilter accepts paths that end in .md. It is the filter the tickets
// watcher uses.
func MarkdownFilter(path string) bool {
	return strings.HasSuffix(path, ".md")
}

// PathSet accepts only the exact paths given, compared as absolute paths
// without resolving symlinks. That is the same form the watcher reports, so a
// path reached through a symlinked parent still matches. Unrelated paths,
// such as lock files and atomic-write temp files, do not match.
func PathSet(paths ...string) Filter {
	want := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		want[p] = true
	}
	return func(path string) bool { return want[path] }
}
