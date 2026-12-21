package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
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
	for _, card := range cards {
		if card.Source != "" || card.ID == "" || result[card.ID].ID != "" {
			return nil, errors.New("invalid server ticket")
		}
		card.Source = "server-" + p.board
		card.CanClaim, card.CanAnnotate = false, false
		card.BotActions = nil
		result[card.ID] = card
	}
	return result, nil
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
	timeout := time.AfterFunc(35*time.Second, cancel)
	defer timeout.Stop()
	scanner := bufio.NewScanner(body)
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
		timeout.Reset(35 * time.Second)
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

// Watch subscribes before the first read. A single pending signal covers all
// changes during a read, including ones whose events the server coalesced.
func (p *PeerClient) Watch(ctx context.Context, retry <-chan struct{}, publish func(map[string]TicketInfo, PeerChanges)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Losing the card stream also ends writable viewers, even if their sockets still work.
	p.watchMu.Lock()
	p.disconnected = ctx.Done()
	p.watchMu.Unlock()
	stream, err := p.get(ctx, "events")
	if err != nil {
		return err
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		return errors.New("server does not support live cards")
	}
	changed := make(chan PeerChanges, 1)
	done := make(chan struct{})
	go func(body io.Reader) {
		defer close(done)
		defer cancel()
		timeout := time.AfterFunc(35*time.Second, cancel)
		defer timeout.Stop()
		scanner := bufio.NewScanner(body)
		for scanner.Scan() {
			timeout.Reset(35 * time.Second)
			line := scanner.Text()
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}
			data, ok := strings.CutPrefix(line, "data: ")
			var changes PeerChanges
			if !ok || json.Unmarshal([]byte(data), &changes) != nil {
				return
			}
			queuePeerChanges(changed, changes)
		}
	}(stream.Body)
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
