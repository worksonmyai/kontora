package web

import (
	"context"
	"errors"
	"net/http"
	"reflect"
)

type transferCoordinator struct {
	local   transferService
	peer    *PeerClient
	request TransferRequest
}

func (s *Server) handleTransfer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	action := r.PathValue("action")
	switch action {
	case "capabilities", "prepare", "preview", "confirm", "status":
	default:
		writeJSONError(w, http.StatusNotFound, "unknown transfer action")
		return
	}
	var q TransferRequest
	if !decodeTransfer(w, r, templateRequestLimit, &q) || !q.valid(action) || s.peers[q.peer()] == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid transfer request")
		return
	}
	local, ok := s.svc.(transferService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Ticket transfers require the daemon.")
		return
	}
	c := transferCoordinator{local, s.peers[q.peer()], q}
	ctx := r.Context()
	var reply TransferReply
	var err error
	switch action {
	case "capabilities":
		err = c.checkAccess(ctx)
		reply.Enabled = err == nil
	case "prepare":
		if q.Source == "primary" {
			err = c.checkAccess(ctx)
		}
		if err == nil {
			_, err = c.call(ctx, q.Source, "prepare", TransferPacket{Request: q})
		}
	case "preview":
		reply, err = c.preview(ctx)
	case "confirm", "status":
		// A status check may cancel a transfer that never reached the source.
		s.transferMu.Lock()
		defer s.transferMu.Unlock()
		reply, err = c.move(ctx, action == "confirm")
	}
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	if t := reply.Ticket; t != nil && q.Destination != "primary" {
		t.Source = q.Destination
		t.CanClaim, t.CanAnnotate = false, false
		t.BotActions = nil
	}
	writeJSON(w, http.StatusOK, reply)
}

func (c transferCoordinator) call(ctx context.Context, board, action string, packet TransferPacket) (TransferResult, error) {
	if board != "primary" {
		return c.peer.transfer(ctx, action, packet)
	}
	result, err := c.local.PeerTransfer(ctx, c.request.peer(), action, packet)
	if err != nil {
		return TransferResult{}, transferRejection{err}
	}
	return result, nil
}

func (c transferCoordinator) snapshot(ctx context.Context) (TransferPacket, error) {
	q := c.request
	result, err := c.call(ctx, q.Source, "snapshot", TransferPacket{Request: q})
	if err != nil {
		return TransferPacket{}, err
	}
	p := result.Packet
	if p == nil || len(p.Markdown) == 0 || p.Request.Revision == "" || p.Previous != "" && !transferOperation.MatchString(p.Previous) {
		return TransferPacket{}, errors.New("invalid ticket snapshot")
	}
	if q.Revision != "" && q.Revision != p.Request.Revision {
		return TransferPacket{}, errors.New("source ticket changed, review the transfer again")
	}
	q.Revision = p.Request.Revision
	if !reflect.DeepEqual(q, p.Request) {
		return TransferPacket{}, errors.New("unexpected ticket snapshot")
	}
	return *p, nil
}

func (c transferCoordinator) checkAccess(ctx context.Context) error {
	q := TransferRequest{Source: c.request.Source, Destination: c.request.Destination}
	result, err := c.peer.transfer(ctx, "capabilities", TransferPacket{Request: q})
	if err != nil {
		return err
	}
	if !result.Reply.Enabled {
		return errors.New("the server does not allow ticket transfers")
	}
	return nil
}

func (c transferCoordinator) preview(ctx context.Context) (TransferReply, error) {
	// Verify the board ID and permission before sending the document. The
	// browser may skip the capability check or have an outdated answer.
	if c.request.Source == "primary" {
		if err := c.checkAccess(ctx); err != nil {
			return TransferReply{}, err
		}
	}
	packet, err := c.snapshot(ctx)
	if err != nil {
		return TransferReply{}, err
	}
	result, err := c.call(ctx, c.request.Destination, "preview", packet)
	if err != nil {
		return TransferReply{}, err
	}
	r := result.Reply
	if r.Review == "" || r.Revision != packet.Request.Revision || r.Ticket == nil || r.Ticket.ID != c.request.ID || r.Ticket.Source != "" {
		return TransferReply{}, errors.New("unexpected transfer preview")
	}
	return TransferReply{Ticket: r.Ticket, Review: r.Review, Revision: r.Revision}, nil
}

func pendingTransfer(message string) (TransferReply, error) {
	return TransferReply{State: "pending", Error: message}, nil
}

func (q TransferRequest) lookup() TransferPacket {
	return TransferPacket{Request: TransferRequest{ID: q.ID, Source: q.Source, Destination: q.Destination, Operation: q.Operation}}
}

func (c transferCoordinator) status(ctx context.Context, board string) (TransferResult, error) {
	q := c.request
	result, err := c.call(ctx, board, "status", q.lookup())
	if err != nil {
		return TransferResult{}, err
	}
	if result.Reply.State == "unknown" {
		return result, nil
	}
	if result.Packet == nil {
		return TransferResult{}, errors.New("missing transfer receipt")
	}
	saved := result.Packet.Request
	if saved.Source != q.Source || saved.Destination != q.Destination || saved.ID != q.ID || saved.Operation != q.Operation ||
		q.Review != "" && !reflect.DeepEqual(saved, q) {
		return TransferResult{}, errors.New("transfer operation does not match the request")
	}
	return result, nil
}

func (c transferCoordinator) move(ctx context.Context, confirm bool) (TransferReply, error) {
	q := c.request
	dest, err := c.status(ctx, q.Destination)
	if err != nil {
		if confirm {
			return TransferReply{}, err
		}
		return pendingTransfer(err.Error())
	}
	switch dest.Reply.State {
	case "completed":
		return c.completed(dest.Reply)
	case "aborted":
		return TransferReply{}, errors.New("transfer cancelled, review the ticket again")
	case "staged", "unknown":
	default:
		return pendingTransfer("The destination has not finished the transfer.")
	}
	source, err := c.status(ctx, q.Source)
	if err != nil {
		if confirm && dest.Reply.State == "unknown" {
			return TransferReply{}, err
		}
		return pendingTransfer(err.Error())
	}
	if dest.Reply.State == "staged" && source.Reply.State == "withdrawn" {
		if !reflect.DeepEqual(dest.Packet.Request, source.Packet.Request) {
			return pendingTransfer("The boards disagree about the transfer request.")
		}
		return c.publish(ctx, q.lookup())
	}
	if !confirm && (source.Reply.State == "unknown" || source.Reply.State == "aborted") {
		return c.cancelUnstarted(ctx)
	}
	if !confirm || source.Reply.State != "unknown" {
		return pendingTransfer("Waiting for both boards to confirm the transfer.")
	}
	alreadyStaged := dest.Reply.State == "staged"
	reply, err := c.confirm(ctx, alreadyStaged)
	if err != nil && alreadyStaged {
		return pendingTransfer(err.Error())
	}
	return reply, err
}

// Record cancellation on the source first. A delayed withdrawal must not
// succeed after the destination releases its reservation.
func (c transferCoordinator) cancelUnstarted(ctx context.Context) (TransferReply, error) {
	q := c.request
	for _, step := range []struct{ board, action string }{{q.Source, "cancel"}, {q.Destination, "abort"}} {
		result, err := c.call(ctx, step.board, step.action, q.lookup())
		if err != nil {
			return pendingTransfer(err.Error())
		}
		if result.Reply.State != "aborted" {
			return pendingTransfer("The move changed during recovery. Check status again.")
		}
	}
	return TransferReply{}, errors.New("the move did not start, review the original ticket again")
}

func (c transferCoordinator) confirm(ctx context.Context, alreadyStaged bool) (TransferReply, error) {
	q := c.request
	packet, err := c.snapshot(ctx)
	if err != nil {
		return TransferReply{}, err
	}
	// Finish the handoff even if the operator closes the browser after staging.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), peerWriteLimit)
	defer cancel()
	stage, err := c.call(ctx, q.Destination, "stage", packet)
	if err != nil {
		if _, rejected := errors.AsType[transferRejection](err); rejected {
			return TransferReply{}, err
		}
		return pendingTransfer(err.Error())
	}
	if stage.Reply.State != "staged" {
		return pendingTransfer("The destination did not confirm staging.")
	}
	withdrawal, err := c.call(ctx, q.Source, "withdraw", packet)
	if err != nil {
		// An earlier withdrawal may still be in flight after a lost reply.
		// Even a direct rejection can follow a durable write and an I/O error.
		if _, rejected := errors.AsType[transferRejection](err); rejected && !alreadyStaged {
			source, checkErr := c.status(ctx, q.Source)
			if checkErr == nil && source.Reply.State == "unknown" {
				abort, abortErr := c.call(ctx, q.Destination, "abort", packet)
				if abortErr == nil && abort.Reply.State == "aborted" {
					return TransferReply{}, err
				}
			}
		}
		return pendingTransfer(err.Error())
	}
	if withdrawal.Reply.State != "withdrawn" {
		return pendingTransfer("The source did not confirm withdrawal.")
	}
	return c.publish(ctx, packet)
}

func (c transferCoordinator) publish(ctx context.Context, packet TransferPacket) (TransferReply, error) {
	result, err := c.call(ctx, c.request.Destination, "publish", packet)
	if err != nil {
		return pendingTransfer(err.Error())
	}
	return c.completed(result.Reply)
}

func (c transferCoordinator) completed(reply TransferReply) (TransferReply, error) {
	if reply.State != "completed" || reply.Ticket != nil && (reply.Ticket.ID != c.request.ID || reply.Ticket.Source != "") {
		return pendingTransfer("The destination did not confirm publication.")
	}
	return TransferReply{State: "completed", Ticket: reply.Ticket}, nil
}
