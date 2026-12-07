package web

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
)

const (
	TicketLookupSearchMax = 40
	TicketLookupRefsMax   = 64
	ticketLookupBodyMax   = 32 << 10
)

const (
	TicketLookupSearch     = "search"
	TicketLookupRefs       = "refs"
	TicketLookupAggregates = "aggregates"
	TicketLookupEpics      = "epics"
	TicketLookupEpic       = "epic"

	TicketLookupAllSources     = "all"
	TicketLookupPrimary        = "primary"
	TicketLookupEpicCandidates = "epic_candidates"
)

// TicketLookupService is optional so clients and services that only use the
// original ticket routes do not need to implement the scoped reads.
type TicketLookupService interface {
	LookupTickets(context.Context, TicketLookupRequest) (TicketLookupResponse, error)
}

type TicketLookupRequest struct {
	Mode    string              `json:"mode"`
	Scope   string              `json:"scope,omitempty"`
	Query   string              `json:"query,omitempty"`
	Filters TicketLookupFilters `json:"filters,omitzero"`
	Limit   int                 `json:"limit,omitempty"`
	Refs    []TicketLookupRef   `json:"refs,omitempty"`
	EpicID  string              `json:"epic_id,omitempty"`
}

type TicketLookupRef struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

type TicketLookupTerm struct {
	Value string `json:"value"`
	Exact bool   `json:"exact,omitempty"`
}

type TicketLookupTimeRange struct {
	Start *int64 `json:"start,omitempty"` // Unix milliseconds; omitted edges are unbounded.
	End   *int64 `json:"end,omitempty"`
}

// Terms of one kind widen the match; different kinds narrow it. The browser
// resolves its local calendar ranges before sending them to the daemon.
type TicketLookupFilters struct {
	Project []TicketLookupTerm      `json:"project,omitempty"`
	Agent   []TicketLookupTerm      `json:"agent,omitempty"`
	Epic    []TicketLookupTerm      `json:"epic,omitempty"`
	Machine []TicketLookupTerm      `json:"machine,omitempty"`
	Is      []string                `json:"is,omitempty"`
	Active  []TicketLookupTimeRange `json:"active,omitempty"`
}

// TicketLookupRow is a navigation/reference hint, not a document snapshot or
// permission to send a lifecycle command.
type TicketLookupRow struct {
	Source          string     `json:"source"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Status          string     `json:"status"`
	Kontora         bool       `json:"kontora"`
	ExecutionActive bool       `json:"execution_active"`
	Kind            string     `json:"kind,omitempty"`
	EpicExecution   string     `json:"epic_execution,omitempty"`
	Stage           string     `json:"stage"`
	Pipeline        string     `json:"pipeline"`
	Agent           string     `json:"agent"`
	Path            string     `json:"path"`
	Project         string     `json:"project,omitempty"`
	Parent          *TicketRef `json:"parent,omitempty"`
}

type TicketLookupResponse struct {
	Tickets    []TicketLookupRow   `json:"tickets,omitzero"`
	Total      *int                `json:"total,omitempty"`
	Aggregates *TicketLookupCounts `json:"aggregates,omitempty"`
	Epics      []TicketEpicLookup  `json:"epics,omitzero"`
	Epic       *TicketEpicLookup   `json:"epic,omitempty"`
}

type TicketLookupCounts struct {
	Statuses map[string]int                `json:"statuses"`
	Projects map[string]TicketProjectCount `json:"projects"`
	Agents   map[string]int                `json:"agents"`
}

type TicketProjectCount struct {
	Total   int `json:"total"`
	Running int `json:"running"`
}

type TicketEpicLookup struct {
	Ticket      TicketInfo        `json:"ticket"`
	Counts      map[string]int    `json:"counts"`
	ActiveCount int               `json:"active_count"`
	Meter       []string          `json:"meter"`             // status of each displayed segment, in child order
	Next        *TicketRef        `json:"next,omitempty"`    // ID only in mode "epics"
	Holder      *TicketRef        `json:"holder,omitempty"`  // ID only in mode "epics"
	Children    []TicketEpicChild `json:"children,omitzero"` // present only in mode "epic"
}

type TicketEpicChild struct {
	TicketInfo
	StageIndex  int        `json:"stage_index,omitempty"`
	StageCount  int        `json:"stage_count,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func (s *Server) handleTicketLookup(w http.ResponseWriter, r *http.Request) {
	req, err := decodeTicketLookup(w, r)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "ticket lookup body too large")
		} else {
			writeJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	svc, ok := s.svc.(TicketLookupService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "ticket lookup unavailable")
		return
	}
	result, err := svc.LookupTickets(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
}

func decodeTicketLookup(w http.ResponseWriter, r *http.Request) (TicketLookupRequest, error) {
	var req TicketLookupRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ticketLookupBodyMax))
	if err != nil {
		return req, err
	}
	var fields map[string]json.RawMessage
	if err := jsonv2.Unmarshal(data, &fields); err != nil || fields == nil {
		return req, errors.New("expected one JSON object")
	}
	if err := jsonv2.Unmarshal(data, &req, jsonv2.RejectUnknownMembers(true)); err != nil {
		return req, fmt.Errorf("invalid ticket lookup: %w", err)
	}
	allowed := map[string]bool{"mode": true}
	switch req.Mode {
	case TicketLookupSearch:
		allowed["scope"], allowed["query"], allowed["filters"], allowed["limit"] = true, true, true, true
		allowed["epic_id"] = req.Scope == TicketLookupEpicCandidates
	case TicketLookupRefs:
		allowed["refs"] = true
	case TicketLookupEpic:
		allowed["epic_id"] = true
	case TicketLookupAggregates, TicketLookupEpics:
	default:
		return req, errors.New("unknown ticket lookup mode")
	}
	for key, value := range fields {
		if !allowed[key] || bytes.Equal(value, []byte("null")) {
			return req, fmt.Errorf("invalid %s field for %s lookup", key, req.Mode)
		}
	}
	return req, req.Validate()
}

func validLookupID(value string) bool {
	return len(value) <= 255 && ticket.IsSafeID(value)
}

// Validate limits search and reference inputs for both HTTP and in-process callers.
func (req TicketLookupRequest) Validate() error {
	switch req.Mode {
	case TicketLookupSearch:
		if req.Limit < 1 || req.Limit > TicketLookupSearchMax || len(req.Query) > 512 || len(req.Refs) != 0 {
			return errors.New("invalid ticket search query or limit")
		}
		switch req.Scope {
		case TicketLookupAllSources, TicketLookupPrimary:
			if req.EpicID != "" {
				return errors.New("unexpected epic ID")
			}
		case TicketLookupEpicCandidates:
			if !validLookupID(req.EpicID) {
				return errors.New("epic candidate search requires an epic ID")
			}
		default:
			return errors.New("unknown ticket search scope")
		}
		return req.Filters.validate()
	case TicketLookupRefs, TicketLookupAggregates, TicketLookupEpics, TicketLookupEpic:
		if req.Scope != "" || req.Query != "" || req.Limit != 0 || !req.Filters.empty() {
			return errors.New("unexpected ticket search fields")
		}
		if req.Mode == TicketLookupRefs {
			if req.EpicID != "" || len(req.Refs) == 0 || len(req.Refs) > TicketLookupRefsMax {
				return errors.New("invalid ticket reference batch size")
			}
			for _, ref := range req.Refs {
				if !validLookupID(ref.ID) || !validLookupID(ref.Source) {
					return errors.New("ticket refs require a valid source and ID")
				}
			}
		} else if len(req.Refs) != 0 || (req.Mode == TicketLookupEpic && !validLookupID(req.EpicID)) ||
			(req.Mode != TicketLookupEpic && req.EpicID != "") {
			return errors.New("invalid epic or aggregate scope")
		}
		return nil
	default:
		return errors.New("unknown ticket lookup mode")
	}
}

func (f TicketLookupFilters) empty() bool {
	return len(f.Project)+len(f.Agent)+len(f.Epic)+len(f.Machine)+len(f.Is)+len(f.Active) == 0
}

func (f TicketLookupFilters) validate() error {
	if len(f.Project)+len(f.Agent)+len(f.Epic)+len(f.Machine)+len(f.Is)+len(f.Active) > 24 {
		return errors.New("too many ticket search filters")
	}
	for _, terms := range [][]TicketLookupTerm{f.Project, f.Agent, f.Epic, f.Machine} {
		for _, term := range terms {
			if strings.TrimSpace(term.Value) == "" || len(term.Value) > 256 {
				return errors.New("invalid ticket search filter value")
			}
		}
	}
	for _, flag := range f.Is {
		switch flag {
		case "needs-input", "unmerged", "retry", "scheduled":
		default:
			return errors.New("unknown ticket search flag")
		}
	}
	for _, bounds := range f.Active {
		if bounds.Start == nil && bounds.End == nil || bounds.Start != nil && bounds.End != nil && *bounds.Start > *bounds.End {
			return errors.New("invalid ticket activity range")
		}
	}
	return nil
}
