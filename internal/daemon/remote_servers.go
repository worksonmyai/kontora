package daemon

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

// Snapshots are immutable. Never add imported tickets to the scheduler or the folder dependency index.
type remoteBoard struct {
	source web.TicketSourceInfo
	board  map[string]web.TicketInfo
	retry  chan struct{}
}

func (d *Daemon) PrimaryCards() []web.TicketInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.config()
	cards := make([]web.TicketInfo, 0, len(d.tickets))
	for _, ts := range d.tickets {
		if primaryBoardVisible(cfg, ts.ticket) {
			cards = append(cards, d.buildTicketInfo(cfg, ts, false))
		}
	}
	return cards
}

func (d *Daemon) remoteBoards() []remoteBoard {
	d.remoteMu.Lock()
	defer d.remoteMu.Unlock()
	boards := make([]remoteBoard, 0, len(d.remote))
	for _, b := range d.remote {
		boards = append(boards, b)
	}
	slices.SortFunc(boards, func(a, b remoteBoard) int { return strings.Compare(a.source.ID, b.source.ID) })
	return boards
}

func (d *Daemon) RemoteSources() []web.TicketSourceInfo {
	boards := d.remoteBoards()
	sources := make([]web.TicketSourceInfo, 0, len(boards))
	for _, b := range boards {
		sources = append(sources, b.source)
	}
	return sources
}

func (d *Daemon) RemoteCards(source string) ([]web.TicketInfo, bool) {
	d.remoteMu.Lock()
	b := d.remote[source]
	d.remoteMu.Unlock()
	if !b.source.Available {
		return nil, false
	}
	cards := make([]web.TicketInfo, 0, len(b.board))
	for _, card := range b.board {
		cards = append(cards, card)
	}
	return cards, true
}

func (d *Daemon) retryRemote(source string) {
	for _, b := range d.remoteBoards() {
		if source == "" || source == b.source.ID {
			select {
			case b.retry <- struct{}{}:
			default:
			}
		}
	}
}

func (d *Daemon) publishRemote(source web.TicketSourceInfo, board map[string]web.TicketInfo) {
	d.publishRemoteChanges(source, board, web.PeerChanges{})
}

func (d *Daemon) publishRemoteChanges(source web.TicketSourceInfo, board map[string]web.TicketInfo, changes web.PeerChanges) {
	d.remoteMu.Lock()
	if d.remote == nil {
		d.remote = make(map[string]remoteBoard)
	}
	old := d.remote[source.ID]
	if old.retry == nil {
		old.retry = make(chan struct{}, 1)
	}
	if !source.Available {
		board = old.board
	}
	d.remote[source.ID] = remoteBoard{source: source, board: board, retry: old.retry}
	d.remoteMu.Unlock()
	if d.broker == nil {
		return
	}
	if old.source != source {
		d.broker.Broadcast(web.TicketEvent{Type: "ticket_sources_changed"})
	}
	if !source.Available {
		return
	}
	// A brief outage can end before a browser reads the offline source list.
	if changes.Config || !old.source.Available {
		d.broker.Broadcast(web.TicketEvent{Type: "server_config_reloaded", Ticket: web.TicketInfo{Source: source.ID}})
	}
	for id, card := range board {
		ready, changed := changes.Tickets[id]
		if changed || !old.source.Available || !reflect.DeepEqual(old.board[id], card) {
			d.broker.Broadcast(web.TicketEvent{Type: "secondary_ticket_updated", Ticket: card})
		}
		if ready {
			d.broker.Broadcast(web.TicketEvent{Type: "terminal_ready", Ticket: web.TicketInfo{Source: source.ID, ID: id}})
		}
	}
	for id, card := range old.board {
		if _, ok := board[id]; !ok {
			d.broker.Broadcast(web.TicketEvent{Type: "secondary_ticket_deleted", Ticket: card})
		}
	}
	// Browsers can cache plugin panels for passive epics even though neither snapshot includes a card.
	for id := range changes.Tickets {
		_, visible := board[id]
		_, wasVisible := old.board[id]
		if id != "" && !visible && !wasVisible {
			d.broker.Broadcast(web.TicketEvent{Type: "server_ticket_invalidated", Ticket: web.TicketInfo{Source: source.ID, ID: id}})
		}
	}
}

func (d *Daemon) startRemoteServers(srv *web.Server, servers []config.RemoteServer) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	for _, server := range servers {
		source := web.TicketSourceInfo{Kind: "server", ID: "server-" + server.BoardID(), Name: server.Name, InstanceColor: server.Color, Error: "Connecting"}
		d.publishRemote(source, nil)
		d.remoteMu.Lock()
		retry := d.remote[source.ID].retry
		d.remoteMu.Unlock()
		client := srv.Peer(source.ID)
		// Plugins may be disabled or unsupported even when cards are live.
		// Never consume the card worker's retry signal or change its availability.
		workers.Go(func() {
			delay := time.Second
			for ctx.Err() == nil {
				started := time.Now()
				client.WatchPlugins(ctx, d.broker.Broadcast)
				if time.Since(started) >= 30*time.Second {
					delay = time.Second
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
					delay = min(delay*2, 30*time.Second)
				}
			}
		})
		workers.Go(func() {
			delay := time.Second
			for ctx.Err() == nil {
				err := client.Watch(ctx, retry, func(cards map[string]web.TicketInfo, changes web.PeerChanges) {
					delay = time.Second
					source.Available, source.Error = true, ""
					d.publishRemoteChanges(source, cards, changes)
				})
				if ctx.Err() != nil {
					return
				}
				source.Available, source.Error = false, err.Error()
				d.publishRemote(source, nil)
				select {
				case <-ctx.Done():
					return
				case <-retry:
				case <-time.After(delay):
					delay = min(delay*2, 30*time.Second)
				}
			}
		})
	}
	return func() { cancel(); workers.Wait() }
}
