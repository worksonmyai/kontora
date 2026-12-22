package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"

	"github.com/worksonmyai/kontora/internal/ticket"
)

const transferPacketLimit = 32 << 20

var transferOperation = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type transferService interface {
	PeerTransfer(context.Context, string, string, TransferPacket) (TransferResult, error)
}

func decodeTransfer(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(new(any)) == io.EOF
}

func (q TransferRequest) peer() string {
	switch {
	case q.Source == "primary" && q.Destination != "primary":
		return q.Destination
	case q.Destination == "primary" && q.Source != "primary":
		return q.Source
	}
	return ""
}

func (q TransferRequest) valid(action string) bool {
	if action == "prepare" {
		return ticket.IsSafeID(q.ID) && q.InvocationID != "" && q.Operation == "" && q.Revision == "" && q.Review == "" && q.Settings.IsZero()
	}
	if q.InvocationID != "" {
		return false
	}
	if action == "capabilities" {
		return q.ID == "" && q.Operation == "" && q.Revision == "" && q.Review == "" && q.Settings.IsZero()
	}
	if !ticket.IsSafeID(q.ID) {
		return false
	}
	switch action {
	case "preview":
		return q.Operation == "" && q.Review == ""
	case "snapshot":
		return q.valid("preview") || q.valid("confirm")
	case "confirm", "stage", "withdraw":
		return transferOperation.MatchString(q.Operation) && q.Revision != "" && q.Review != ""
	case "status", "publish", "abort", "cancel":
		return transferOperation.MatchString(q.Operation)
	}
	return false
}

func (p TransferPacket) validFor(board, action string) bool {
	q := p.Request
	if q.peer() != board || !q.valid(action) || p.Previous != "" && !transferOperation.MatchString(p.Previous) {
		return false
	}
	switch action {
	case "prepare", "snapshot":
		return q.Source == board && p.Markdown == nil && p.Reactions == nil && p.Previous == ""
	case "withdraw":
		return q.Source == board && len(p.Markdown) > 0
	case "cancel":
		return q.Source == board && p.Markdown == nil && p.Reactions == nil && p.Previous == ""
	case "preview", "stage":
		return q.Destination == board && q.Revision != "" && len(p.Markdown) > 0
	case "publish", "abort":
		return q.Destination == board
	case "status", "capabilities":
		return p.Markdown == nil && p.Reactions == nil && p.Previous == ""
	}
	return false
}

func (s *Server) handlePeerTransfer(w http.ResponseWriter, r *http.Request) {
	client := peerIdentity(r.Context())
	if client.Name == "" || (client.TicketTransfer != "" && client.TicketTransfer != "move") {
		writeJSONError(w, http.StatusForbidden, "This client cannot move tickets. Set ticket_transfer: move under remote_access.clients on this server.")
		return
	}
	svc, ok := s.svc.(transferService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Ticket transfers require the daemon.")
		return
	}
	var packet TransferPacket
	action := r.PathValue("action")
	if !decodeTransfer(w, r, transferPacketLimit, &packet) || !packet.validFor("server-"+s.boardID, action) {
		writeJSONError(w, http.StatusBadRequest, "invalid peer transfer")
		return
	}
	if action == "capabilities" {
		writeJSON(w, http.StatusOK, TransferResult{Reply: TransferReply{Enabled: true}})
		return
	}
	result, err := svc.PeerTransfer(r.Context(), "client-"+client.Name, action, packet)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// A daemon rejection differs from a lost reply. Only the former can justify
// removing a staged ticket after a failed withdrawal.
type transferRejection struct{ error }

func (p *PeerClient) transfer(ctx context.Context, action string, packet TransferPacket) (TransferResult, error) {
	var result TransferResult
	data, err := json.Marshal(packet)
	if err != nil || len(data) > transferPacketLimit {
		return result, errors.New("invalid or oversized ticket transfer")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, peerReadLimit, errPeerDeadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"transfers/"+action, bytes.NewReader(data))
	if err != nil {
		return result, errors.New("invalid peer request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.doWith(&p.operationClient, req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return result, fmt.Errorf("%s does not support ticket transfers. Upgrade Kontora on %s", p.name, p.name)
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, transferPacketLimit))
	if resp.StatusCode != http.StatusOK {
		var reply TransferReply
		if dec.Decode(&reply) != nil || dec.Decode(new(any)) != io.EOF || reply.Error == "" {
			return result, fmt.Errorf("%s returned HTTP %d", p.name, resp.StatusCode)
		}
		if resp.StatusCode == http.StatusConflict {
			return result, transferRejection{errors.New(reply.Error)}
		}
		return result, errors.New(reply.Error)
	}
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || result.Reply.Error != "" && result.Reply.State != "pending" {
		return TransferResult{}, errors.New("unexpected ticket transfer reply")
	}
	return result, nil
}
