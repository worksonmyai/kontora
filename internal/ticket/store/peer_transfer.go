package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
)

type PeerStore struct {
	Dir, LogsDir, Client string
}

type PeerPacket struct {
	ID, Operation, Revision, Previous, Binding string
	Markdown, Reactions                        []byte
	Settings                                   ticket.TransferSettings
}

// Keep the receipts after a round trip. A late retry must return the old
// outcome without touching the current ticket or its admission marker.
type peerJournal struct {
	Current    map[string]string
	Operations map[string]*peerReceipt
}

type peerReceipt struct {
	ID, Client, State, Hash, Created string
	Source                           bool
}

// The packet stays immutable. Publish uses the bytes the user reviewed even
// if the daemon restarts with different settings.
type peerPayload struct {
	PeerPacket
	Normalized []byte
	LogInode   uint64
}

type peerTxn struct {
	PeerStore
	root string
	peerJournal
	peerPayload
	receipt *peerReceipt
	created string
}

var peerTicketName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var peerOperationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func safePeerID(id string) bool {
	// These directories hold logs for the whole daemon. Withdrawal moves
	// the entire ticket directory, including on case-insensitive volumes.
	switch strings.ToLower(id) {
	case "assistant", "attempts", "automations", "bots", "companion", "plugins", "ticket-launches-v1":
		return false
	}
	return ticket.IsSafeID(id) && peerTicketName.MatchString(id)
}

// Apply requires the board mutation lock and exclusive routing admission.
func (s PeerStore) Apply(action string, p PeerPacket, validate func(*ticket.Ticket) error) (PeerPacket, string, error) {
	if !safePeerID(p.ID) || s.Client == "" || s.Dir == "" || s.LogsDir == "" {
		return PeerPacket{}, "", errors.New("invalid peer transfer identity")
	}
	switch action {
	case "snapshot", "preview":
	case "stage", "withdraw", "status", "publish", "abort", "cancel":
		if !peerOperationID.MatchString(p.Operation) {
			return PeerPacket{}, "", errors.New("invalid peer transfer operation")
		}
	default:
		return PeerPacket{}, "", errors.New("unknown peer transfer action")
	}
	x := &peerTxn{PeerStore: s, PeerPacket: p}
	create := action == "stage" || action == "withdraw" || action == "cancel" || action == "abort"
	if err := x.open(create); err != nil {
		return PeerPacket{}, "", err
	}
	if action == "snapshot" || action == "preview" {
		err := x.prepare(action == "snapshot", validate)
		return x.PeerPacket, "", err
	}
	x.receipt = x.Operations[p.Operation]
	if x.receipt != nil {
		if err := x.resume(action, p); err != nil {
			return PeerPacket{}, "", err
		}
	} else {
		switch action {
		case "status":
			return PeerPacket{}, "unknown", nil
		case "cancel", "abort":
			return p, "aborted", x.rejectLateRequest(action == "cancel")
		case "stage", "withdraw":
			if p.Binding == "" || len(p.Markdown) == 0 || p.Revision == "" {
				return PeerPacket{}, "", errors.New("missing reviewed peer transfer packet")
			}
			source := action == "withdraw"
			if err := x.prepare(source, validate); err != nil {
				return PeerPacket{}, "", err
			}
			if !reflect.DeepEqual(p, x.PeerPacket) {
				return PeerPacket{}, "", errors.New("source ticket or previous transfer changed")
			}
			if err := x.reserve(source); err != nil {
				return PeerPacket{}, "", err
			}
		default:
			return PeerPacket{}, "", errors.New("unknown peer transfer operation")
		}
	}
	state, err := x.advance(action)
	return x.PeerPacket, state, err
}

func (x *peerTxn) prepare(source bool, validate func(*ticket.Ticket) error) error {
	previous := x.Current[x.ID]
	if previous != "" {
		prior := x.Operations[previous]
		if prior == nil || prior.ID != x.ID || prior.Client != x.Client ||
			source && prior.State != "completed" || !source && prior.State != "withdrawn" {
			return errors.New("ticket belongs to another transfer")
		}
	}
	if !source && x.Previous != previous {
		return errors.New("ticket does not match the previous export")
	}
	if !source && previous != "" {
		if err := x.checkMarker(previous); err != nil {
			return err
		}
	} else if pending, err := HasPendingTransfer(x.Dir, x.ID); err != nil {
		return err
	} else if pending {
		return fmt.Errorf("ticket %s has a pending transfer", x.ID)
	}
	if source {
		x.Previous = previous
		if err := x.snapshot(); err != nil {
			return err
		}
	} else {
		if err := x.checkVacant(); err != nil {
			return err
		}
		if x.Revision != revisionOf(x.Markdown, x.Reactions, x.Reactions != nil) {
			return errors.New("ticket revision does not match transfer packet")
		}
	}
	return x.validateTicket(source, validate)
}

func (x *peerTxn) validateTicket(source bool, validate func(*ticket.Ticket) error) error {
	t, err := ticket.ParseBytes(x.Markdown)
	if err != nil {
		return err
	}
	if t.ID != x.ID {
		return errors.New("ticket id does not match transfer packet")
	}
	if t.Created != nil {
		x.created = t.Created.UTC().Format(time.RFC3339Nano)
	}
	if prior := x.Operations[x.Previous]; prior != nil && prior.Created != x.created {
		return errors.New("ticket creation time differs from the previous transfer")
	}
	if err := ticket.RejectImportedOwnership(t); err != nil {
		return err
	}
	if err := ticket.RefuseActionRun(t, "transfer"); err != nil {
		return err
	}
	if t.Kind == ticket.KindEpic || len(t.Inputs.Files()) != 0 || t.Status == ticket.StatusArchived {
		return errors.New("epics, archived tickets and tickets with file inputs cannot move between servers")
	}
	if t.IsRunning() || t.InvocationID != "" || t.AnnotationReturnStatus != "" || t.HasWorkflowWaitAuthority() || t.Status == ticket.StatusTodo || t.ScheduledAt != "" {
		return errors.New("only idle, unscheduled tickets can move between servers")
	}
	if !source {
		x.Normalized, err = normalizeTransfer(t, x.Markdown, x.Settings)
		if err != nil {
			return err
		}
	}
	t.FilePath = filepath.Join(x.Dir, x.ID+".md")
	if validate != nil {
		return validate(t)
	}
	return nil
}

func (x *peerTxn) reserve(source bool) error {
	x.receipt = &peerReceipt{ID: x.ID, Client: x.Client, Source: source, Created: x.created}
	if err := x.preflight(); err != nil {
		return err
	}
	data, err := json.Marshal(x.peerPayload)
	if err != nil {
		return err
	}
	if err := writePeerFile(x.packetPath(), data); err != nil {
		return err
	}
	x.receipt.Hash = digest(data)
	x.Current[x.ID] = x.Operation
	x.Operations[x.Operation] = x.receipt
	if err := x.save("reserving"); err != nil {
		return err
	}
	if err := ticket.SetPeerTransfer(x.Dir, x.ID, x.Operation); err != nil {
		return err
	}
	if source {
		return x.save("withdrawing")
	}
	return x.save("staged")
}

// The other daemon may still be sending the original request. Persist the
// refusal without reserving the ticket or replacing its last successful move.
func (x *peerTxn) rejectLateRequest(source bool) error {
	data, err := json.Marshal(x.peerPayload)
	if err != nil {
		return err
	}
	if err := writePeerFile(x.packetPath(), data); err != nil {
		return err
	}
	x.receipt = &peerReceipt{ID: x.ID, Client: x.Client, Source: source, Hash: digest(data)}
	x.Operations[x.Operation] = x.receipt
	return x.save("aborted")
}

func (x *peerTxn) resume(action string, p PeerPacket) error {
	r := x.receipt
	if r.ID != x.ID || r.Client != x.Client || action != "status" && r.Source != (action == "withdraw" || action == "cancel") {
		return errors.New("peer transfer operation belongs to another ticket, direction or client")
	}
	data, _, err := readTransferFile(x.packetPath(), false)
	if err != nil {
		return err
	}
	var saved peerPayload
	if digest(data) != r.Hash || json.Unmarshal(data, &saved) != nil || saved.ID != p.ID || saved.Operation != p.Operation {
		return errors.New("invalid saved peer transfer packet")
	}
	if action != "status" {
		// Publication after a lost reply only has the lookup key. When a
		// caller repeats the full command, it must match the saved packet.
		lookup := action != "stage" && action != "withdraw" && p.Markdown == nil && p.Reactions == nil &&
			p.Revision == "" && p.Previous == "" && p.Settings.IsZero()
		if !lookup && !reflect.DeepEqual(saved.PeerPacket, p) {
			return errors.New("peer transfer packet changed")
		}
	}
	x.peerPayload = saved
	return nil
}

func (x *peerTxn) advance(action string) (string, error) {
	switch state := x.receipt.State; state {
	case "completed", "withdrawn", "aborted":
		return state, nil
	}
	if x.Current[x.ID] != x.Operation {
		return "", errors.New("peer transfer no longer owns ticket")
	}
	switch x.receipt.State {
	case "staged", "publishing", "withdrawing", "captured":
		if err := x.checkMarker(x.Operation); err != nil {
			return "pending", err
		}
	}
	switch x.receipt.State {
	case "reserving":
		// The daemon did not commit to withdrawal or acknowledge staging.
		// Status must not start a withdrawal after a crash in this window.
		if err := x.restoreMarker(); err != nil {
			return "", err
		}
		delete(x.Operations, x.Operation)
		return "unknown", x.save("")
	case "staged":
		switch action {
		case "abort":
			if err := x.save("aborting"); err != nil {
				return "", err
			}
		case "publish":
			if err := x.checkVacant(); err != nil {
				return "", err
			}
			if err := x.save("publishing"); err != nil {
				return "", err
			}
		case "stage":
			return "staged", x.checkVacant()
		default:
			return "staged", nil
		}
	case "withdrawing":
		if err := x.capture(); err != nil {
			return "pending", err
		}
		if err := x.save("captured"); err != nil {
			return "pending", err
		}
	}
	if x.receipt.State == "publishing" {
		if err := x.publish(); err != nil {
			return "pending", err
		}
		if err := x.save("published"); err != nil {
			return "pending", err
		}
	}
	switch x.receipt.State {
	case "aborting":
		if err := x.restoreMarker(); err != nil {
			return "", err
		}
		return "aborted", x.save("aborted")
	case "captured", "published":
		if err := x.cleanup(); err != nil {
			return "pending", err
		}
		if x.receipt.Source {
			return "withdrawn", x.save("withdrawn")
		}
		if err := ticket.ClearPeerTransfer(x.Dir, x.ID, x.Operation); err != nil {
			return "pending", err
		}
		return "completed", x.save("completed")
	default:
		return "", errors.New("invalid peer transfer state")
	}
}

func (x *peerTxn) restoreMarker() error {
	x.Current[x.ID] = x.Previous
	if !x.receipt.Source && x.Previous != "" {
		if err := x.checkMarker(x.Operation); err != nil && x.checkMarker(x.Previous) != nil {
			return err
		}
		return ticket.SetPeerTransfer(x.Dir, x.ID, x.Previous)
	}
	return ticket.ClearPeerTransfer(x.Dir, x.ID, x.Operation)
}
