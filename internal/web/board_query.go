package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const boardRequestMax = 64 << 10
const BoardPageMax = 100

var boardActivityFacetKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// MillisRange uses inclusive bounds. A missing bound is open.
type MillisRange struct {
	From *int64 `json:"from_ms,omitempty"`
	To   *int64 `json:"to_ms,omitempty"`
}

func (r MillisRange) Valid() bool {
	return (r.From != nil || r.To != nil) && (r.From == nil || r.To == nil || *r.From <= *r.To)
}

func (r MillisRange) Contains(ms int64) bool {
	return (r.From == nil || ms >= *r.From) && (r.To == nil || ms <= *r.To)
}

type BoardToken struct {
	Value string `json:"value"`
	Exact bool   `json:"exact,omitempty"`
}

type BoardQueryRequest struct {
	pluginwire.TicketFieldQuery
	PluginSnapshot bool `json:"-"`

	View        string        `json:"view"`
	Text        string        `json:"text,omitempty"`
	Activity    []MillisRange `json:"activity,omitempty"`
	Project     []BoardToken  `json:"project,omitempty"`
	Agent       []BoardToken  `json:"agent,omitempty"`
	Epic        []BoardToken  `json:"epic,omitempty"`
	Machine     []BoardToken  `json:"machine,omitempty"`
	Flags       []string      `json:"flags,omitempty"`
	Source      string        `json:"source,omitempty"`
	Column      string        `json:"column,omitempty"`
	ProjectPick string        `json:"project_pick,omitempty"`
	AgentPick   string        `json:"agent_pick,omitempty"`
	StatePick   string        `json:"state_pick,omitempty"`
	NeedsInput  bool          `json:"needs_input,omitempty"`
	GroupBy     string        `json:"group_by,omitempty"`
	Day         string        `json:"day,omitempty"`
	TimeZone    string        `json:"time_zone,omitempty"`
	Retry       bool          `json:"retry,omitempty"`
	Excluded    []string      `json:"excluded,omitempty"`
	Windows     []BoardWindow `json:"windows"`

	ActivityFacets map[string]MillisRange `json:"activity_facets,omitempty"`
}

// Each phone group covers the next Count IDs. The browser sorts the groups
// with the same locale as the board, keeping the IDs in each group in order.
type BoardReviewIDs struct {
	SchemaRevision string       `json:"schema_revision,omitempty"`
	FieldError     string       `json:"-"`
	Stale          bool         `json:"-"`
	IDs            []string     `json:"review_ids,omitzero"`
	Groups         []BoardGroup `json:"groups,omitempty"`
	Paged          bool         `json:"paged,omitempty"`
}

type BoardWindow struct {
	Column   string `json:"column"`
	Group    string `json:"group,omitempty"`
	Limit    int    `json:"limit"`
	Continue string `json:"continue,omitempty"`
}

type BoardPage struct {
	Column       string       `json:"column"`
	Group        string       `json:"group,omitempty"`
	Tickets      []TicketInfo `json:"tickets"`
	TicketGroups []string     `json:"ticket_groups,omitempty"`
	Total        int          `json:"total"`
	Continue     string       `json:"continue,omitempty"`
}

type BoardCount struct {
	Total      int        `json:"total"`
	Unfiltered int        `json:"unfiltered"`
	Unmerged   int        `json:"unmerged,omitempty"`
	Oldest     *time.Time `json:"oldest,omitempty"`
	// States includes matching cards on later pages.
	States map[string]int `json:"states,omitempty"`
}

type BoardGroup struct {
	Key   string `json:"key"`
	Order int64  `json:"order"`
	Count int    `json:"count"`
}

type BoardProjectStatus struct {
	HasRunning  bool `json:"has_running,omitempty"`
	Running     int  `json:"running,omitempty"`
	Open        int  `json:"open,omitempty"`
	HumanReview int  `json:"human_review,omitempty"`
}

type BoardQueryResponse struct {
	SchemaRevision string `json:"schema_revision,omitempty"`
	FieldError     string `json:"-"`

	Windows      []BoardPage           `json:"windows"`
	Columns      map[string]BoardCount `json:"columns"`
	Statuses     []string              `json:"statuses"`
	Sources      []TicketSourceInfo    `json:"sources"`
	SourceCounts map[string]int        `json:"source_counts"`
	BoardActivity
	Facets           map[string]map[string]int     `json:"facets"`
	ProjectStatus    map[string]BoardProjectStatus `json:"project_status,omitempty"`
	Groups           []BoardGroup                  `json:"groups,omitempty"`
	Total            int                           `json:"total"`
	NeedsInput       int                           `json:"needs_input"`
	Eligible         int                           `json:"eligible"`
	EligibleExcluded []string                      `json:"eligible_excluded"`
	ProjectPickTotal int                           `json:"project_pick_total"`
	Stale            bool                          `json:"-"`
}

type BoardActivity struct {
	StatusCounts     map[string]int `json:"status_counts"`
	RunningAgents    int            `json:"running_agents"`
	AgentRunning     map[string]int `json:"agent_running"`
	GlobalNeedsInput int            `json:"global_needs_input"`
}

func (t TicketInfo) LastActivity() *time.Time {
	var latest *time.Time
	for _, at := range [...]*time.Time{t.UpdatedAt, t.FinishedAt, t.StartedAt, t.CreatedAt} {
		if at != nil && (latest == nil || at.After(*latest)) {
			latest = at
		}
	}
	return latest
}

func (q BoardQueryRequest) MatchesActivity(t TicketInfo) bool {
	if len(q.Activity) == 0 {
		return true
	}
	if latest := t.LastActivity(); latest != nil {
		for _, r := range q.Activity {
			if r.Contains(latest.UnixMilli()) {
				return true
			}
		}
	}
	return false
}

func (q BoardQueryRequest) Validate() error {
	switch q.View {
	case "desktop", "phone-home":
		if q.GroupBy != "" || q.Day != "" || q.TimeZone != "" {
			return fmt.Errorf("grouping requires the phone-column view")
		}
	case "phone-column":
		if q.Column == "" || (q.GroupBy != "day" && q.GroupBy != "project") {
			return fmt.Errorf("phone-column requires a column and a group_by value")
		}
		if q.GroupBy == "day" {
			if _, _, err := q.LocalDay(); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("invalid board view")
	}
	if err := q.validateFilters(); err != nil {
		return err
	}
	return q.validateWindows()
}

func (q BoardQueryRequest) validateFilters() error {
	if q.Active() && q.Source != "" && q.Source != "primary" {
		return fmt.Errorf("ticket fields require the primary source")
	}
	if q.StatePick != "" {
		if q.View != "phone-home" {
			return fmt.Errorf("state_pick requires the phone-home view")
		}
		switch q.StatePick {
		case "running", "paused", "queued", "idle", "scheduled", "stale", "unmerged":
		default:
			return fmt.Errorf("unknown phone state %q", q.StatePick)
		}
	}
	if len(q.Excluded) != 0 && q.View != "phone-column" {
		return fmt.Errorf("exclusions require the phone-column view")
	}
	if len(q.Activity) > 32 || len(q.Flags) > 32 || len(q.Text) > 4096 {
		return fmt.Errorf("too many board query terms")
	}
	for _, tokens := range [][]BoardToken{q.Project, q.Agent, q.Epic, q.Machine} {
		if len(tokens) > 32 {
			return fmt.Errorf("too many board query tokens")
		}
		for _, token := range tokens {
			if token.Value == "" || len(token.Value) > 1024 {
				return fmt.Errorf("invalid board token")
			}
		}
	}
	for _, flag := range q.Flags {
		if !validBoardFlag(flag) {
			return fmt.Errorf("unknown board flag %q", flag)
		}
	}
	for _, r := range q.Activity {
		if !r.Valid() {
			return fmt.Errorf("invalid activity range")
		}
	}
	if q.ActivityFacets != nil && q.View != "desktop" {
		return fmt.Errorf("activity facets require the desktop view")
	}
	if len(q.ActivityFacets) > 32 {
		return fmt.Errorf("too many activity facets")
	}
	for key, r := range q.ActivityFacets {
		if !boardActivityFacetKey.MatchString(key) {
			return fmt.Errorf("invalid activity facet key")
		}
		if !r.Valid() {
			return fmt.Errorf("invalid activity facet range for %q", key)
		}
	}
	return nil
}

func validBoardFlag(flag string) bool {
	switch flag {
	case "needs-input", "unmerged", "retry", "scheduled",
		"shipped-today", "waiting", "scheduled-today", "failed-today", "running":
		return true
	default:
		return false
	}
}

func (q BoardQueryRequest) validateWindows() error {
	if len(q.Windows) > 128 {
		return fmt.Errorf("too many board query windows")
	}
	type windowKey struct{ column, group string }
	seen := make(map[windowKey]bool, len(q.Windows))
	for _, w := range q.Windows {
		key := windowKey{w.Column, w.Group}
		if w.Column == "" || len(w.Column) > 256 || len(w.Group) > 1024 || w.Limit < 1 || w.Limit > BoardPageMax || seen[key] {
			return fmt.Errorf("invalid or duplicate board window")
		}
		if q.View != "phone-column" && w.Group != "" {
			return fmt.Errorf("window groups require the phone-column view")
		}
		if q.View == "phone-column" && w.Column != q.Column && w.Column != ":eligible" {
			return fmt.Errorf("window does not match phone column")
		}
		seen[key] = true
		if _, err := q.PageOffset(w); err != nil {
			return err
		}
	}
	return nil
}

func (q BoardQueryRequest) LocalDay() (time.Time, *time.Location, error) {
	if q.TimeZone == "" || q.TimeZone == "Local" || len(q.TimeZone) > 128 {
		return time.Time{}, nil, fmt.Errorf("invalid time_zone")
	}
	location, err := time.LoadLocation(q.TimeZone)
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("invalid time_zone")
	}
	date, err := time.Parse(time.DateOnly, q.Day)
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("invalid local day")
	}
	day := LocalDayStart(date, location)
	if day.Format(time.DateOnly) != q.Day {
		return time.Time{}, nil, fmt.Errorf("invalid local day")
	}
	return day, location, nil
}

// LocalDayStart takes a calendar date at midnight UTC and finds the first
// instant in loc on or after that date. Local midnight can repeat or not exist.
func LocalDayStart(midnight time.Time, loc *time.Location) time.Time {
	// All IANA UTC offsets are smaller than one day. Within each zone
	// interval, local time is just the instant plus its offset.
	for at := midnight.Add(-24 * time.Hour).In(loc); ; {
		_, offset := at.Zone()
		candidate := midnight.Add(-time.Duration(offset) * time.Second).In(loc)
		if candidate.Before(at) {
			candidate = at
		}
		next := ZoneEnd(at)
		if next.IsZero() || candidate.Before(next) {
			return candidate
		}
		at = next
	}
}

// Go's POSIX timezone rules may return a synthetic year end from ZoneBounds.
// On the last day of a leap year it can be at or before at, so advance to the
// actual UTC year boundary rather than getting stuck on that synthetic bound.
func ZoneEnd(at time.Time) time.Time {
	_, end := at.ZoneBounds()
	if !end.IsZero() && !end.After(at) {
		return time.Date(at.UTC().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC).In(at.Location())
	}
	return end
}

func (q BoardQueryRequest) pageKey(w BoardWindow) [sha256.Size]byte {
	q.Windows, q.Retry, q.Excluded, q.ActivityFacets = nil, false, nil, nil
	payload, _ := json.Marshal(struct {
		Query         BoardQueryRequest
		Column, Group string
	}{q, w.Column, w.Group})
	return sha256.Sum256(payload)
}

func (q BoardQueryRequest) PageOffset(w BoardWindow) (int, error) {
	if w.Continue == "" {
		return 0, nil
	}
	if q.Active() && q.SchemaRevision == "" {
		return 0, fmt.Errorf("continuing a field query requires schema_revision")
	}
	if len(w.Continue) != base64.RawURLEncoding.EncodedLen(36) {
		return 0, fmt.Errorf("invalid board continuation")
	}
	data, err := base64.RawURLEncoding.DecodeString(w.Continue)
	key := q.pageKey(w)
	if err != nil || len(data) != 36 || [16]byte(data[:16]) != [16]byte(key[:16]) {
		return 0, fmt.Errorf("continuation does not match the query and window")
	}
	offset := binary.BigEndian.Uint32(data[16:])
	if offset > math.MaxInt32-BoardPageMax {
		return 0, fmt.Errorf("invalid board offset")
	}
	return int(offset), nil
}

func (q BoardQueryRequest) Continuation(w BoardWindow, offset int, snapshot [sha256.Size]byte) string {
	key := q.pageKey(w)
	var data [36]byte
	copy(data[:16], key[:16])
	binary.BigEndian.PutUint32(data[16:20], uint32(offset))
	copy(data[20:], snapshot[:16])
	return base64.RawURLEncoding.EncodeToString(data[:])
}

type boardQueryService interface {
	QueryBoard(context.Context, BoardQueryRequest) BoardQueryResponse
}

func (s *Server) handleBoardQuery(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(boardQueryService)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Board query is unavailable")
		return
	}
	var req struct {
		BoardQueryRequest
		Projection string `json:"projection"`
	}
	body := http.MaxBytesReader(w, r.Body, boardRequestMax)
	if err := jsonv2.UnmarshalRead(body, &req, jsonv2.RejectUnknownMembers(true), rejectJSONNull); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid board query JSON")
		return
	}
	if denyPeerBoardFields(w, r, req.BoardQueryRequest) {
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Projection != "" {
		if req.Projection != "review_ids" || req.View == "phone-home" || req.Column != "" && req.Column != "human_review" ||
			len(req.Windows) != 0 || req.Retry || len(req.Excluded) != 0 || req.ActivityFacets != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid board projection or options for the Human review queue")
			return
		}
		reviews, ok := svc.(interface {
			QueryBoardReviewIDs(context.Context, BoardQueryRequest) BoardReviewIDs
		})
		if !ok {
			writeJSONError(w, http.StatusNotImplemented, "Board review IDs are unavailable")
			return
		}
		ids := reviews.QueryBoardReviewIDs(r.Context(), req.BoardQueryRequest)
		if boardQueryFailed(w, ids.Stale, ids.FieldError) {
			return
		}
		if req.Active() {
			// The optional first outcome is a second disk read. It might
			// already have a different revision that no longer matches.
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, ids)
			return
		}
		s.writeBoardReviews(w, r, ids)
		return
	}
	result := svc.QueryBoard(r.Context(), req.BoardQueryRequest)
	if boardQueryFailed(w, result.Stale, result.FieldError) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func denyPeerBoardFields(w http.ResponseWriter, r *http.Request, q BoardQueryRequest) bool {
	if q.Active() && (peerIdentity(r.Context()).Name != "" || r.PathValue("source") != "") {
		writeJSONError(w, http.StatusForbidden, "Ticket fields require a direct connection")
		return true
	}
	return false
}

func boardQueryFailed(w http.ResponseWriter, stale bool, fieldError string) bool {
	if stale {
		writeJSONError(w, http.StatusConflict, "Board results changed; restart from the first page")
		return true
	}
	if fieldError != "" {
		writeJSONError(w, http.StatusBadRequest, fieldError)
		return true
	}
	return false
}

func (s *Server) handleBoardActivity(w http.ResponseWriter, _ *http.Request) {
	svc, ok := s.svc.(interface{ BoardActivity() BoardActivity })
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "Board activity is unavailable")
		return
	}
	writeJSON(w, http.StatusOK, svc.BoardActivity())
}
