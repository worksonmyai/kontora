package web

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var (
	ErrTodayBriefingUnavailable = errors.New("the assistant is not configured for Today")
	ErrTodayBriefingBusy        = errors.New("a briefing is already being written")
	ErrTodayProject             = errors.New("unknown Today project")
)

type TodayService interface {
	GetToday(project string) (TodayInfo, error)
	RewriteToday(ctx context.Context, project string) (TodayBriefing, error)
}

type TodayInfo struct {
	Start                time.Time      `json:"start"`
	End                  time.Time      `json:"end"`
	UpdatedAt            time.Time      `json:"updated_at"`
	Shipped              int            `json:"shipped"`
	Unmerged             int            `json:"unmerged"`
	Questions            int            `json:"questions"`
	Review               int            `json:"review"`
	Blocked              int            `json:"blocked"`
	OldestWaiting        *time.Time     `json:"oldest_waiting,omitempty"`
	Running              int            `json:"running"`
	Slots                int            `json:"slots"`
	Queued               int            `json:"queued"`
	FailedRuns           int            `json:"failed_runs"`
	FailedAutomations    int            `json:"failed_automations"`
	FailedAutomationID   string         `json:"failed_automation_id,omitempty"`
	ScheduledTickets     int            `json:"scheduled_tickets"`
	ScheduledAutomations int            `json:"scheduled_automations"`
	StageRuns            int            `json:"stage_runs"`
	AutomationRuns       int            `json:"automation_runs"`
	AutomationsAvailable bool           `json:"automations_available"`
	Hours                []TodayHour    `json:"hours"`
	Projects             []TodayProject `json:"projects"`
	Spend                TodaySpend     `json:"spend"`
	BriefingEnabled      bool           `json:"briefing_enabled"`
	Briefing             *TodayBriefing `json:"briefing,omitempty"`
}

type TodayHour struct {
	Start     time.Time `json:"start"`
	Label     string    `json:"label"`
	Working   float64   `json:"working"`
	Waiting   float64   `json:"waiting"`
	Scheduled bool      `json:"scheduled"`
}

type TodayProject struct {
	Name    string `json:"name"`
	Shipped int    `json:"shipped"`
	Waiting int    `json:"waiting"`
	Running int    `json:"running"`
}

type TodaySpendPart struct {
	MicroUSD int64 `json:"micro_usd"`
	Tokens   int64 `json:"tokens"`
	Priced   int   `json:"priced"`
	Unpriced int   `json:"unpriced"`
}

type TodaySpend struct {
	Shipped     TodaySpendPart `json:"shipped"`
	Other       TodaySpendPart `json:"other"`
	Automations TodaySpendPart `json:"automations"`
}

type TodayBriefing struct {
	Headline  string    `json:"headline"`
	Lede      string    `json:"lede"`
	Sections  []string  `json:"sections"`
	WrittenAt time.Time `json:"written_at"`
}

func (s *Server) handleToday(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(TodayService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Today is unavailable on this server")
		return
	}
	project := r.URL.Query().Get("project")
	if r.Method == http.MethodPost {
		brief, err := svc.RewriteToday(r.Context(), project)
		if err != nil {
			s.writeTodayError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, brief)
		return
	}
	info, err := svc.GetToday(project)
	if err != nil {
		s.writeTodayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) writeTodayError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrTodayProject):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrTodayBriefingUnavailable):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrTodayBriefingBusy):
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		s.log.Warn("Today request failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "Today request failed")
	}
}
