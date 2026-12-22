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

// PrimaryCards captures the board under d.mu and builds the cards after releasing it.
func (d *Daemon) PrimaryCards() []web.TicketInfo {
	// Without a window, the capture skips the state that only cards need.
	q := web.BoardQueryRequest{Source: "primary", Windows: []web.BoardWindow{{}}}
	s := d.captureBoard(context.Background(), &q, false)
	cards := make([]web.TicketInfo, 0, len(s.primary))
	for _, entry := range s.primary {
		cards = append(cards, s.card(&boardRow{primary: entry.record, updatedAt: entry.modTime()}))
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

// The browser replay buffer holds 64 events. A larger burst makes every browser reload.
const maxRemoteCardEvents = 32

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
	if !source.Available {
		if old.source != source {
			d.broker.Broadcast(web.TicketEvent{Type: "ticket_sources_changed"})
		}
		return
	}
	var events []web.TicketEvent
	for id, card := range board {
		if _, changed := changes.Tickets[id]; changed || !reflect.DeepEqual(old.board[id], card) {
			events = append(events, web.TicketEvent{Type: "secondary_ticket_updated", Ticket: card})
		}
	}
	for id, card := range old.board {
		if _, ok := board[id]; !ok {
			events = append(events, web.TicketEvent{Type: "secondary_ticket_deleted", Ticket: card})
		}
	}
	// Browsers can cache plugin panels for passive epics even though neither snapshot includes a card.
	for id := range changes.Tickets {
		_, visible := board[id]
		_, wasVisible := old.board[id]
		if id != "" && !visible && !wasVisible {
			events = append(events, web.TicketEvent{Type: "server_ticket_invalidated", Ticket: web.TicketInfo{Source: source.ID, ID: id}})
		}
	}
	// Both events make a browser reread the board, the open ticket and its plugin panels.
	reload := !old.source.Available || len(events) > maxRemoteCardEvents
	if reload || old.source != source {
		d.broker.Broadcast(web.TicketEvent{Type: "ticket_sources_changed"})
	}
	if reload || changes.Config {
		d.broker.Broadcast(web.TicketEvent{Type: "server_config_reloaded", Ticket: web.TicketInfo{Source: source.ID}})
	}
	if !reload {
		for _, event := range events {
			d.broker.Broadcast(event)
		}
	}
	for id, ready := range changes.Tickets {
		if _, visible := board[id]; visible && ready {
			d.broker.Broadcast(web.TicketEvent{Type: "terminal_ready", Ticket: web.TicketInfo{Source: source.ID, ID: id}})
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
			log := d.log.With("server", server.Name)
			for ctx.Err() == nil {
				err := client.Watch(ctx, retry, func(cards map[string]web.TicketInfo, changes web.PeerChanges) {
					delay = time.Second
					if !source.Available {
						log.Info("remote server connected")
					}
					source.Available, source.Error = true, ""
					d.publishRemoteChanges(source, cards, changes)
				})
				if ctx.Err() != nil {
					return
				}
				// Retries repeat the same reason. Log only the first one.
				if source.Available {
					log.Warn("remote server disconnected", "reason", err)
				} else if source.Error != err.Error() {
					log.Warn("remote server unavailable", "reason", err)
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
