package web

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	// A stalled subscriber must not hold its subscription open.
	peerFrameTimeout = 30 * time.Second
	// The first frame holds the whole board on one line.
	peerLineLimit = 32 << 20
	// Owners send a heartbeat every 10 seconds.
	peerIdleTimeout = 35 * time.Second
)

type remoteService interface {
	PrimaryCards() []TicketInfo
	RemoteSources() []TicketSourceInfo
	RemoteCards(source string) ([]TicketInfo, bool)
}

func (s *Server) handleRemoteCards(w http.ResponseWriter, r *http.Request) {
	source := r.PathValue("source")
	svc, ok := s.svc.(remoteService)
	if !ok || s.peers[source] == nil {
		writeSecondaryError(w, ErrTicketSourceNotFound)
		return
	}
	cards, live := svc.RemoteCards(source)
	if !live {
		writeSecondaryError(w, ErrTicketSourceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, secondaryTicketList{Tickets: cards})
}

func (s *Server) handlePeerCards(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(remoteService)
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, svc.PrimaryCards())
}

func (s *Server) handlePeerEvents(w http.ResponseWriter, r *http.Request) {
	events, unsubscribe := s.broker.subscribePrimary()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	frame := ": ready\n\n"
	for {
		if _, err := io.WriteString(w, frame); err != nil || controller.Flush() != nil {
			return
		}
		select {
		case <-s.peerStop.Done():
			return
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			frame = ": alive\n\n"
		case changes := <-events:
			data, err := json.Marshal(changes)
			if err != nil {
				return
			}
			frame = "data: " + string(data) + "\n\n"
		}
	}
}

// The first frame on a connection replaces the client's board. Each later frame
// lists only the cards that differ from what this connection last sent.
type peerCardUpdate struct {
	Reset   bool         `json:"reset,omitempty"`
	Cards   []TicketInfo `json:"cards,omitempty"`
	Removed []string     `json:"removed,omitempty"`
	PeerChanges
}

// The owner compares whole boards because one write can change other cards, such
// as a dependent's blockers, without an event for them.
type peerCardDiff struct {
	sent map[string][]byte
}

func (d *peerCardDiff) next(cards []TicketInfo, changes PeerChanges) (peerCardUpdate, error) {
	update := peerCardUpdate{Reset: d.sent == nil, PeerChanges: changes}
	current := make(map[string][]byte, len(cards))
	for _, card := range cards {
		compared := card
		if release := card.PluginRelease; release != nil {
			// The countdown changes on every read.
			compared.PluginRelease = &PluginReleaseInfo{ConfigRevision: release.ConfigRevision}
		}
		data, err := json.Marshal(compared)
		if err != nil {
			return update, err
		}
		current[card.ID] = data
		if !bytes.Equal(d.sent[card.ID], data) {
			update.Cards = append(update.Cards, card)
		}
	}
	for id := range d.sent {
		if _, ok := current[id]; !ok {
			update.Removed = append(update.Removed, id)
		}
	}
	d.sent = current
	return update, nil
}

func (u *peerCardUpdate) empty() bool {
	return !u.Reset && !u.Config && len(u.Cards)+len(u.Removed)+len(u.Tickets) == 0
}

func (s *Server) handlePeerCardStream(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(remoteService)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// Subscribe before reading the board, so a change during the read sends another frame.
	events, unsubscribe := s.broker.subscribePrimary()
	defer unsubscribe()
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Vary", "Accept-Encoding")
	var out io.Writer = w
	flush := func() error { return nil }
	if acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		zw, _ := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(w)
		defer func() {
			_ = zw.Close()
			gzipWriterPool.Put(zw)
		}()
		out, flush = zw, zw.Flush
	}
	send := func(frame string) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(peerFrameTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
		_, err := io.WriteString(out, frame+"\n\n")
		return err == nil && flush() == nil && controller.Flush() == nil
	}
	var diff peerCardDiff
	sendCards := func(changes PeerChanges) bool {
		update, err := diff.next(svc.PrimaryCards(), changes)
		if err != nil {
			return false
		}
		if update.empty() {
			return true
		}
		data, err := json.Marshal(update)
		return err == nil && send("data: "+string(data))
	}
	if !sendCards(PeerChanges{}) {
		return
	}
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	for {
		var ok bool
		select {
		case <-s.peerStop.Done():
			return
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			ok = send(": alive")
		case changes := <-events:
			ok = sendCards(changes)
		}
		if !ok {
			return
		}
	}
}

func (s *Server) Peer(source string) *PeerClient { return s.peers[source] }

func (p *PeerClient) cards(ctx context.Context) (map[string]TicketInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := p.get(ctx, "cards")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var cards []TicketInfo
	decoder := json.NewDecoder(resp.Body)
	if resp.StatusCode != http.StatusOK || decoder.Decode(&cards) != nil || cards == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid server snapshot")
	}
	result := make(map[string]TicketInfo, len(cards))
	if err := p.addCards(result, cards); err != nil {
		return nil, err
	}
	return result, nil
}

func (p *PeerClient) addCards(board map[string]TicketInfo, cards []TicketInfo) error {
	seen := make(map[string]bool, len(cards))
	for _, card := range cards {
		if card.Source != "" || card.ID == "" || seen[card.ID] {
			return errors.New("invalid server ticket")
		}
		seen[card.ID] = true
		card.Source = "server-" + p.board
		card.CanClaim, card.CanAnnotate = false, false
		card.BotActions = nil
		board[card.ID] = card
	}
	return nil
}

func (p *PeerClient) openPluginStream(ctx context.Context) (io.ReadCloser, error) {
	resp, err := p.get(ctx, "plugins/events")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		resp.Body.Close()
		return nil, errors.New("server does not support live plugins")
	}
	return resp.Body, nil
}

// A nil change is a heartbeat, distinct from a legacy {} catalog refresh.
// Decode only PluginChange: an owner cannot supply the source or event type.
func scanPluginEvents(body io.Reader, cancel context.CancelFunc, send func(*pluginwire.PluginChange) bool) {
	timeout := time.AfterFunc(peerIdleTimeout, cancel)
	defer timeout.Stop()
	scanner := newPeerScanner(body)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		var change *pluginwire.PluginChange
		if !strings.HasPrefix(line, ":") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok || json.Unmarshal([]byte(data), &change) != nil || change == nil {
				return
			}
		}
		timeout.Reset(peerIdleTimeout)
		if !send(change) {
			return
		}
	}
}

// WatchPlugins owns one subscription for the daemon, independent of both
// card synchronization and any operator's direct events request.
func (p *PeerClient) WatchPlugins(ctx context.Context, publish func(TicketEvent)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := p.openPluginStream(ctx)
	if err != nil {
		return
	}
	defer stream.Close()
	// The owner subscribes before flushing the successful response headers.
	ticket := TicketInfo{Source: "server-" + p.board}
	p.pluginsConnected.Store(true)
	publish(TicketEvent{Type: "server_plugins_connected", Ticket: ticket})
	scanPluginEvents(stream, cancel, func(change *pluginwire.PluginChange) bool {
		if change != nil {
			publish(TicketEvent{Type: "server_plugins_updated", Ticket: ticket, PluginChange: *change})
		}
		return true
	})
	p.pluginsConnected.Store(false)
	publish(TicketEvent{Type: "server_plugins_disconnected", Ticket: ticket})
}

func newPeerScanner(body io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, peerLineLimit)
	return scanner
}

// scanPeerFrames calls frame with the JSON of each data line and cancels the
// connection when it ends or goes quiet.
func scanPeerFrames(body io.Reader, cancel context.CancelFunc, frame func([]byte) bool) {
	defer cancel()
	timeout := time.AfterFunc(peerIdleTimeout, cancel)
	defer timeout.Stop()
	scanner := newPeerScanner(body)
	for scanner.Scan() {
		timeout.Reset(peerIdleTimeout)
		line := scanner.Bytes()
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok || !frame(data) {
			return
		}
	}
}

var (
	errNoCardStream = errors.New("server does not support card differences")
	errCardRetry    = errors.New("retry requested")
)

// Watch keeps a copy of the owner's board until the connection ends. It never
// changes a published map.
func (p *PeerClient) Watch(ctx context.Context, retry <-chan struct{}, publish func(map[string]TicketInfo, PeerChanges)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Losing the card stream also ends writable viewers, even if their sockets still work.
	p.watchMu.Lock()
	p.disconnected = ctx.Done()
	p.watchMu.Unlock()
	var opening PeerChanges
	for {
		err := p.watchCards(ctx, retry, opening, publish)
		switch {
		case errors.Is(err, errNoCardStream):
			return p.watchSnapshots(ctx, retry, publish)
		case !errors.Is(err, errCardRetry):
			return err
		}
		// Settings can change between the two streams.
		opening.Config = true
	}
}

// watchCards applies the owner's differences. The first frame replaces the board.
func (p *PeerClient) watchCards(ctx context.Context, retry <-chan struct{}, opening PeerChanges, publish func(map[string]TicketInfo, PeerChanges)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := p.get(ctx, "cards/stream") //nolint:bodyclose // Closed below. The reading goroutine hides it from the linter.
	if err != nil {
		return err
	}
	defer stream.Body.Close()
	if stream.StatusCode == http.StatusNotFound {
		return errNoCardStream
	}
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		return errors.New("server does not support live cards")
	}
	updates := make(chan peerCardUpdate)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanPeerFrames(stream.Body, cancel, func(data []byte) bool {
			var update peerCardUpdate
			if json.Unmarshal(data, &update) != nil {
				return false
			}
			select {
			case updates <- update:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	defer func() { cancel(); <-done }()
	var board map[string]TicketInfo
	for {
		select {
		case <-ctx.Done():
			return errors.New("connection lost")
		case <-retry:
			return errCardRetry
		case update := <-updates:
			changes := update.PeerChanges
			switch {
			case update.Reset:
				board, changes.Config = make(map[string]TicketInfo, len(update.Cards)), changes.Config || opening.Config
			case board == nil:
				return errors.New("invalid server snapshot")
			default:
				board = maps.Clone(board)
			}
			if err := p.addCards(board, update.Cards); err != nil {
				return err
			}
			for _, id := range update.Removed {
				delete(board, id)
			}
			publish(board, changes)
		}
	}
}

// watchSnapshots supports owners without the card stream. It subscribes before
// the first read. A single pending signal covers all changes during a read,
// including ones whose events the server coalesced.
func (p *PeerClient) watchSnapshots(ctx context.Context, retry <-chan struct{}, publish func(map[string]TicketInfo, PeerChanges)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := p.get(ctx, "events") //nolint:bodyclose // Closed below. The reading goroutine hides it from the linter.
	if err != nil {
		return err
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		return errors.New("server does not support live cards")
	}
	changed := make(chan PeerChanges, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanPeerFrames(stream.Body, cancel, func(data []byte) bool {
			var changes PeerChanges
			if json.Unmarshal(data, &changes) != nil {
				return false
			}
			queuePeerChanges(changed, changes)
			return true
		})
	}()
	defer func() { cancel(); <-done }()
	var changes PeerChanges
	for {
		cards, err := p.cards(ctx)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.New("connection lost")
		}
		publish(cards, changes)
		select {
		case <-ctx.Done():
			return errors.New("connection lost")
		case changes = <-changed:
		case <-retry:
			changes = PeerChanges{}
		}
	}
}
