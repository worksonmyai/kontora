// Package records stores typed plugin records. The daemon owns authorization
// and ticket checks. This package owns validation, revisions and durability.
package records

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const (
	// Format versions the file layout, independently of contract versions.
	Format           = 1
	MaxRecords       = 4096
	MaxSnapshotBytes = 4 << 20
)

// Key identifies a collection's data. Package is checked against the snapshot
// instead of selecting a file, so a different package reports a mismatch
// rather than an empty collection.
type Key struct {
	Owner      string `json:"owner"`
	Package    string `json:"package"`
	Dataset    string `json:"dataset"`
	Collection string `json:"collection"`
}

func (k Key) target() string { return k.Owner + "/" + k.Collection }

// TicketRef names one generation of a primary ticket.
type TicketRef struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
}

// Record values are immutable once a Snapshot holds them.
type Record struct {
	ID       string          `json:"id"`
	Revision string          `json:"revision"`
	Created  time.Time       `json:"created"`
	Updated  time.Time       `json:"updated"`
	Data     json.RawMessage `json:"data"`
	Tickets  []TicketRef     `json:"tickets,omitempty"`

	values map[string]any // Normalized top-level scalars for queries.
}

// Snapshot is one accepted version of a collection. Records are in ID order.
type Snapshot struct {
	Format int    `json:"format"`
	Board  string `json:"board"`
	Key
	Contract pluginwire.Contract `json:"contract"`
	Revision string              `json:"revision"`
	Records  []*Record           `json:"records"`

	byID     map[string]*Record
	byTicket map[TicketRef][]*Record
}

// SnapshotError reports a collection that the host cannot use. Its message
// omits host paths and stored values, because plugins can read it.
type SnapshotError struct {
	Target string
	Reason string
	Err    error // For the daemon log only.
}

func (e *SnapshotError) Error() string {
	return fmt.Sprintf("collection %s: %s", e.Target, e.Reason)
}
func (e *SnapshotError) Unwrap() error { return e.Err }

func decodeSnapshot(data []byte, board string, key Key) (*Snapshot, error) {
	fail := func(reason string, err error) (*Snapshot, error) {
		return nil, &SnapshotError{Target: key.target(), Reason: reason, Err: err}
	}
	var header struct {
		Format int `json:"format"`
	}
	if err := jsonv2.Unmarshal(data, &header); err != nil {
		return fail("snapshot is corrupt", err)
	}
	if header.Format != Format {
		return fail(fmt.Sprintf("snapshot format %d is not supported", header.Format), nil)
	}
	var s Snapshot
	if err := jsonv2.Unmarshal(data, &s, jsonv2.RejectUnknownMembers(true)); err != nil {
		return fail("snapshot is corrupt", err)
	}
	if s.Package != key.Package {
		return fail(fmt.Sprintf("snapshot belongs to package %q, not %q", s.Package, key.Package), nil)
	}
	if s.Board != board || s.Key != key {
		return fail("snapshot belongs to a different board, dataset or owner", nil)
	}
	if err := s.validate(); err != nil {
		return fail("snapshot is corrupt", err)
	}
	return &s, nil
}

func (s *Snapshot) validate() error {
	if s.Revision == "" || len(s.Records) > MaxRecords {
		return fmt.Errorf("invalid revision or record count %d", len(s.Records))
	}
	if err := s.Contract.Validate(); err != nil {
		return err
	}
	previous := ""
	for i, r := range s.Records {
		if r == nil || !pluginwire.ValidRecordID(r.ID) || r.ID <= previous || r.Revision == "" || r.Created.IsZero() || r.Updated.IsZero() {
			return fmt.Errorf("invalid record at index %d", i)
		}
		previous = r.ID
		data, err := s.Contract.ValidateData(r.Data)
		if err != nil {
			return fmt.Errorf("record at index %d: %w", i, err)
		}
		r.Data = data
		if err := validateRefs(r.Tickets); err != nil {
			return fmt.Errorf("record at index %d: %w", i, err)
		}
	}
	return s.index()
}

func validateRefs(refs []TicketRef) error {
	seen := make(map[TicketRef]bool, len(refs))
	for _, ref := range refs {
		if !ticket.IsSafeID(ref.ID) || ref.Generation == "" || seen[ref] {
			return fmt.Errorf("invalid or duplicate ticket reference")
		}
		seen[ref] = true
	}
	if len(refs) > pluginwire.MaxRecordTickets {
		return fmt.Errorf("a record cannot reference more than %d tickets", pluginwire.MaxRecordTickets)
	}
	return nil
}

// index derives every lookup from the records. Nothing derived is stored.
func (s *Snapshot) index() error {
	fields := s.Contract.QueryFields()
	s.byID = make(map[string]*Record, len(s.Records))
	s.byTicket = make(map[TicketRef][]*Record)
	for _, r := range s.Records {
		if r.values == nil {
			values, err := scalarValues(fields, r.Data)
			if err != nil {
				return err
			}
			r.values = values
		}
		s.byID[r.ID] = r
		for _, ref := range r.Tickets {
			s.byTicket[ref] = append(s.byTicket[ref], r)
		}
	}
	return nil
}

func scalarValues(fields pluginwire.TicketFieldCatalog, data json.RawMessage) (map[string]any, error) {
	var raw map[string]any
	if err := jsonv2.Unmarshal(data, &raw, pluginwire.TicketFieldNumbers(jsonv2.DefaultOptionsV2())); err != nil {
		return nil, err
	}
	values := make(map[string]any)
	for name, f := range fields {
		v, ok := raw[name]
		if !ok {
			continue
		}
		value, err := pluginwire.ValidateTicketFieldValue(f.Field, v)
		if err != nil {
			return nil, err
		}
		values[name] = value
	}
	return values, nil
}

func (s *Snapshot) Get(id string) (*Record, bool) {
	r, ok := s.byID[id]
	return r, ok
}

// Select returns the matching records in query order. It resolves field names
// against read, so an importer cannot probe fields its contract omits.
func (s *Snapshot) Select(read pluginwire.Contract, req pluginwire.QueryRecordsRequest, ref *TicketRef) ([]*Record, error) {
	fields := read.QueryFields()
	q := pluginwire.TicketFieldQuery{FieldFilters: req.Filters, FieldSort: req.Sort}
	for _, key := range q.Keys() {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("cannot filter or sort by %q: name a top-level string, int or bool field of the contract", key)
		}
	}
	compiled, err := q.Compile(fields)
	if err != nil {
		return nil, err
	}
	candidates := s.Records
	if ref != nil {
		candidates = s.byTicket[*ref]
	}
	rows := make([]*Record, 0, len(candidates))
	for _, r := range candidates {
		if compiled.Matches(r.values) {
			rows = append(rows, r)
		}
	}
	// Candidates are in ID order, so a stable sort leaves the ID as tie-breaker.
	slices.SortStableFunc(rows, func(a, b *Record) int { return compiled.Compare(a.values, b.values) })
	return rows, nil
}

// Project removes the fields that read does not name.
func (r *Record) Project(read pluginwire.Contract) (json.RawMessage, error) {
	var data map[string]json.RawMessage
	if err := jsonv2.Unmarshal(r.Data, &data); err != nil {
		return nil, err
	}
	maps.DeleteFunc(data, func(name string, _ json.RawMessage) bool {
		return !slices.ContainsFunc(read.Fields, func(f pluginwire.Field) bool { return f.Name == name })
	})
	return json.Marshal(data)
}

// with returns the records with id replaced by next, or removed if next is nil.
func (s *Snapshot) with(id string, next *Record) []*Record {
	i, found := slices.BinarySearchFunc(s.Records, id, func(r *Record, id string) int { return strings.Compare(r.ID, id) })
	out := slices.Clone(s.Records)
	switch {
	case next == nil:
		return slices.Delete(out, i, i+1)
	case found:
		out[i] = next
		return out
	default:
		return slices.Insert(out, i, next)
	}
}
