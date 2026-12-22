package pluginwire

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/ticket"
)

const (
	MaxRecordIDBytes     = 256
	MaxRecordTickets     = 32
	MaxRecordPage        = 100
	DefaultRecordPage    = 50
	MaxRecordFilters     = 16
	maxRecordCursorBytes = 512
)

// GetRecordRequest names a collection by its local ID or import alias.
type GetRecordRequest struct {
	Collection string `json:"collection"`
	ID         string `json:"id"`
}

type QueryRecordsRequest struct {
	Collection string              `json:"collection"`
	Filters    []TicketFieldFilter `json:"filters,omitempty"`
	Sort       *TicketFieldSort    `json:"sort,omitempty"`
	Ticket     string              `json:"ticket,omitempty"`
	Limit      int                 `json:"limit,omitempty"`
	Cursor     string              `json:"cursor,omitempty"`
}

// PutRecordRequest replaces all of the record's data. Ticket references change
// only through link and unlink, so an update keeps the other associations.
type PutRecordRequest struct {
	Collection string          `json:"collection"`
	ID         string          `json:"id"`
	RequestID  string          `json:"request_id"`
	Create     bool            `json:"create,omitempty"`
	Revision   string          `json:"revision,omitempty"`
	Data       json.RawMessage `json:"data"`
	Link       []RecordLink    `json:"link,omitempty"`
	Unlink     []RecordTarget  `json:"unlink,omitempty"`
}

type DeleteRecordRequest struct {
	Collection string `json:"collection"`
	ID         string `json:"id"`
	RequestID  string `json:"request_id"`
	Revision   string `json:"revision"`
}

// RecordLink names a ticket as the caller inspected it.
type RecordLink struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Revision string `json:"revision"`
}

// RecordTarget names a stored reference. The ticket may no longer exist.
type RecordTarget struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
}

type RecordTicket struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Resolved   bool   `json:"resolved"`
}

type RecordInfo struct {
	ID        string          `json:"id"`
	Revision  string          `json:"revision"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Data      json.RawMessage `json:"data"`
	Tickets   []RecordTicket  `json:"tickets,omitempty"`
}

type RecordPage struct {
	Records  []RecordInfo `json:"records"`
	Total    int          `json:"total"`
	Cursor   string       `json:"cursor,omitempty"`
	Revision string       `json:"revision"`
}

// RecordChange omits the revision after a deletion.
type RecordChange struct {
	ID       string `json:"id"`
	Revision string `json:"revision,omitempty"`
}

// ValidRecordID accepts opaque external IDs. They never become file names.
func ValidRecordID(id string) bool {
	return id != "" && len(id) <= MaxRecordIDBytes && utf8.ValidString(id) &&
		strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

func checkRecordTarget(collection, id string) error {
	if !ValidLocalID(collection) {
		return errors.New("collection must be a local collection ID or alias")
	}
	if !ValidRecordID(id) {
		return fmt.Errorf("record id must contain 1 to %d bytes of text without control characters or surrounding whitespace", MaxRecordIDBytes)
	}
	return nil
}

func (r GetRecordRequest) validate() error { return checkRecordTarget(r.Collection, r.ID) }

func (r QueryRecordsRequest) validate() error {
	switch {
	case !ValidLocalID(r.Collection):
		return errors.New("collection must be a local collection ID or alias")
	case r.Limit < 0 || r.Limit > MaxRecordPage:
		return fmt.Errorf("limit must be between 1 and %d", MaxRecordPage)
	case len(r.Filters) > MaxRecordFilters:
		return fmt.Errorf("filters cannot exceed %d entries", MaxRecordFilters)
	case len(r.Cursor) > maxRecordCursorBytes:
		return errors.New("invalid cursor")
	case r.Ticket != "" && !ticket.IsSafeID(r.Ticket):
		return errors.New("invalid ticket id")
	}
	return nil
}

func (r PutRecordRequest) validate() error {
	if err := cmp.Or(checkRecordTarget(r.Collection, r.ID), ValidateRequestID(r.RequestID)); err != nil {
		return err
	}
	if r.Create == (r.Revision != "") {
		return errors.New("specify either create = true or the inspected record revision")
	}
	if r.Data.Kind() != '{' {
		return errors.New("data must be an object")
	}
	if len(r.Data) > MaxResultDataBytes {
		return errors.New("data exceeds 32 KiB")
	}
	if len(r.Link) > MaxRecordTickets || len(r.Unlink) > MaxRecordTickets {
		return fmt.Errorf("link and unlink cannot exceed %d tickets", MaxRecordTickets)
	}
	linked := make(map[string]bool)
	for _, l := range r.Link {
		if l.Source != "primary" {
			return &ResourceError{Code: "denied", Message: "records can only reference tickets on the primary source"}
		}
		if !ticket.IsSafeID(l.ID) || strings.TrimSpace(l.Revision) == "" || linked[l.ID] {
			return errors.New("link requires distinct ticket ids with their inspected revisions")
		}
		linked[l.ID] = true
	}
	for _, u := range r.Unlink {
		if !ticket.IsSafeID(u.ID) || u.Generation == "" {
			return errors.New("unlink requires the id and generation of a stored reference")
		}
	}
	return nil
}

func (r DeleteRecordRequest) validate() error {
	if err := cmp.Or(checkRecordTarget(r.Collection, r.ID), ValidateRequestID(r.RequestID)); err != nil {
		return err
	}
	if strings.TrimSpace(r.Revision) == "" {
		return errors.New("revision is required")
	}
	return nil
}

// recordAccess reports the collection and whether the request names tickets.
func recordAccess(request any) (collection string, tickets, ok bool) {
	switch r := request.(type) {
	case *GetRecordRequest:
		return r.Collection, false, true
	case *QueryRecordsRequest:
		return r.Collection, r.Ticket != "", true
	case *PutRecordRequest:
		return r.Collection, len(r.Link)+len(r.Unlink) != 0, true
	case *DeleteRecordRequest:
		return r.Collection, false, true
	}
	return "", false, false
}

// Records reports whether the operation needs a grant for an exact collection.
func (d ResourceDefinition) Records() bool {
	return d.Grant == recordReadGrant || d.Grant == recordWriteGrant
}
