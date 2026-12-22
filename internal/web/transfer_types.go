package web

import "github.com/worksonmyai/kontora/internal/ticket"

type TransferRequest struct {
	Source       string                  `json:"source"`
	Destination  string                  `json:"destination"`
	ID           string                  `json:"id"`
	InvocationID string                  `json:"invocation_id,omitempty"`
	Operation    string                  `json:"operation,omitempty"`
	Revision     string                  `json:"revision,omitempty"`
	Review       string                  `json:"review,omitempty"`
	Settings     ticket.TransferSettings `json:"settings,omitzero"`
}

type TransferReply struct {
	Enabled  bool        `json:"enabled,omitempty"`
	State    string      `json:"state,omitempty"`
	Revision string      `json:"revision,omitempty"`
	Review   string      `json:"review,omitempty"`
	Error    string      `json:"error,omitempty"`
	Ticket   *TicketInfo `json:"ticket,omitempty"`
}

// Only the two daemons exchange the document. An absent reactions file differs from an empty one.
type TransferPacket struct {
	Request   TransferRequest `json:"request"`
	Markdown  []byte          `json:"markdown"`
	Reactions []byte          `json:"reactions"`
	Previous  string          `json:"previous,omitempty"`
}

type TransferResult struct {
	Packet *TransferPacket `json:"packet,omitempty"`
	Reply  TransferReply   `json:"reply"`
}
