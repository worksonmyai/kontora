package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/stats"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
)

// mockService implements TicketService for handler tests.
type mockService struct {
	setStageStage  *string
	scheduleReq    *ScheduleTicketRequest
	tickets        []TicketInfo
	getTicket      *TicketInfo
	getErr         error
	actionFn       func(id string) error
	createFn       func(req CreateTicketRequest) (TicketInfo, error)
	uploadFn       func(content []byte) (TicketInfo, error)
	deleteFn       func(id string) error
	initFn         func(id string, req InitTicketRequest) error
	updateFn       func(id string, req UpdateTicketRequest) error
	noteFn         func(id string, req AddNoteRequest) error
	editNoteFn     func(id, noteID, text string) error
	deleteNoteFn   func(id, noteID string) error
	reactionFn     func(id, noteID, emoji, actor string, on bool) error
	summaryFn      func(id, text string) error
	logsFn         func(LogQuery) (string, error)
	activityFn     func(q ActivityQuery) (ActivityInfo, error)
	statsFn        func(q StatsQuery) (StatsInfo, error)
	costFn         func(id string) (TicketCostInfo, error)
	changesFn      func(id string) (ChangesInfo, error)
	chainFn        func(id string) (ChainInfo, error)
	reviewFn       func(id string) error
	annotateFn     func(id string) error
	relationFn     func(verb, id string, related []string) error
	archivedList   []ArchivedTicketInfo
	archiveFn      func(id, note string) error
	restoreFn      func(id string) error
	relationCalls  []string
	listOpts       []ListTicketsOptions
	rawConfig      string
	rawConfigErr   error
	putRawConfigFn func(content string) error
	putThemeFn     func(theme string) error
	configInfo     ConfigInfo

	assistantConfig    AssistantConfigInfo
	assistantThreads   []AssistantThreadInfo
	assistantThreadErr error
	assistantCreateFn  func(req CreateAssistantThreadRequest) (AssistantThreadInfo, error)
	assistantDeleteFn  func(id string) error
	assistantActFn     func(q AssistantActivityQuery) (AssistantActivityInfo, error)
	assistantPartFn    func(id string) (AssistantPartialInfo, error)
	assistantMsgFn     func(id string, req AssistantMessageRequest) error
	assistantStopFn    func(id string) error
	assistantGateFn    func(gateID string, approve bool) error
	assistantAskFn     func(req AssistantGateAskRequest) (AssistantGateAskResponse, error)
	assistantCalls     []string
}

func (m *mockService) AssistantConfig() AssistantConfigInfo { return m.assistantConfig }

func (m *mockService) ListAssistantThreads() ([]AssistantThreadInfo, error) {
	if m.assistantThreadErr != nil {
		return nil, m.assistantThreadErr
	}
	return m.assistantThreads, nil
}

func (m *mockService) CreateAssistantThread(req CreateAssistantThreadRequest) (AssistantThreadInfo, error) {
	if m.assistantCreateFn != nil {
		return m.assistantCreateFn(req)
	}
	return AssistantThreadInfo{ID: "t1", Autonomy: req.Autonomy}, nil
}

func (m *mockService) GetAssistantThread(id string) (AssistantThreadInfo, error) {
	if m.assistantThreadErr != nil {
		return AssistantThreadInfo{}, m.assistantThreadErr
	}
	for _, t := range m.assistantThreads {
		if t.ID == id {
			return t, nil
		}
	}
	return AssistantThreadInfo{}, ErrAssistantNotFound
}

func (m *mockService) DeleteAssistantThread(id string) error {
	m.assistantCalls = append(m.assistantCalls, "delete "+id)
	if m.assistantDeleteFn != nil {
		return m.assistantDeleteFn(id)
	}
	return nil
}

func (m *mockService) MarkChatRead(_, _ string) error { return nil }

func (m *mockService) AssistantActivity(q AssistantActivityQuery) (AssistantActivityInfo, error) {
	if m.assistantActFn != nil {
		return m.assistantActFn(q)
	}
	return AssistantActivityInfo{}, nil
}

func (m *mockService) AssistantPartial(id string) (AssistantPartialInfo, error) {
	if m.assistantPartFn != nil {
		return m.assistantPartFn(id)
	}
	return AssistantPartialInfo{}, nil
}

func (m *mockService) PostAssistantMessage(id string, req AssistantMessageRequest) error {
	m.assistantCalls = append(m.assistantCalls, "message "+id+" "+req.Text)
	if m.assistantMsgFn != nil {
		return m.assistantMsgFn(id, req)
	}
	return nil
}

func (m *mockService) StopAssistantTurn(id string) error {
	m.assistantCalls = append(m.assistantCalls, "stop "+id)
	if m.assistantStopFn != nil {
		return m.assistantStopFn(id)
	}
	return nil
}

func (m *mockService) ResolveAssistantGate(gateID string, approve bool) error {
	m.assistantCalls = append(m.assistantCalls, fmt.Sprintf("gate %s %t", gateID, approve))
	if m.assistantGateFn != nil {
		return m.assistantGateFn(gateID, approve)
	}
	return nil
}

func (m *mockService) AskAssistantGate(req AssistantGateAskRequest) (AssistantGateAskResponse, error) {
	if m.assistantAskFn != nil {
		return m.assistantAskFn(req)
	}
	return AssistantGateAskResponse{Allow: true}, nil
}

func (m *mockService) ListTickets(opts ListTicketsOptions) []TicketInfo {
	m.listOpts = append(m.listOpts, opts)
	return m.tickets
}
func (m *mockService) RunningAgents() int { return 0 }
func (m *mockService) GetTicket(id string) (TicketInfo, error) {
	if m.getErr != nil {
		return TicketInfo{}, m.getErr
	}
	if m.getTicket != nil {
		return *m.getTicket, nil
	}
	for _, t := range m.tickets {
		if t.ID == id {
			return t, nil
		}
	}
	return TicketInfo{}, ErrTicketNotFound
}
func (m *mockService) CreateTicket(req CreateTicketRequest) (TicketInfo, error) {
	if m.createFn != nil {
		return m.createFn(req)
	}
	return TicketInfo{}, nil
}
func (m *mockService) UploadTicket(content []byte) (TicketInfo, error) {
	if m.uploadFn != nil {
		return m.uploadFn(content)
	}
	return TicketInfo{}, nil
}
func (m *mockService) GetConfig() ConfigInfo { return m.configInfo }

func (m *mockService) ThemePreference() string {
	if m.configInfo.Theme == "" {
		return "system"
	}
	return m.configInfo.Theme
}

func (m *mockService) PutThemePreference(theme string) (ThemeSnapshot, error) {
	if m.putThemeFn != nil {
		if err := m.putThemeFn(theme); err != nil {
			return ThemeSnapshot{}, err
		}
	}
	return ThemeSnapshot{Preference: theme, Revision: 42}, nil
}
func (m *mockService) DeleteTicket(id string) error {
	if m.deleteFn != nil {
		return m.deleteFn(id)
	}
	return nil
}
func (m *mockService) PauseTicket(id string) error     { return m.actionFn(id) }
func (m *mockService) RetryTicket(id string) error     { return m.actionFn(id) }
func (m *mockService) WorkflowRestart(id string) error { return m.actionFn(id) }
func (m *mockService) RunTicket(id string) error       { return m.actionFn(id) }
func (m *mockService) ScheduleTicket(id string, req ScheduleTicketRequest) error {
	if m.scheduleReq != nil {
		*m.scheduleReq = req
	}
	return m.actionFn(id)
}
func (m *mockService) ChangeTicketStage(id string, target *string, _ string) (TicketInfo, error) {
	if m.setStageStage != nil && target != nil {
		*m.setStageStage = *target
	}
	if err := m.actionFn(id); err != nil {
		return TicketInfo{}, err
	}
	return m.GetTicket(id)
}
func (m *mockService) MoveTicket(id string, _ string) error      { return m.actionFn(id) }
func (m *mockService) ListArchivedTickets() []ArchivedTicketInfo { return m.archivedList }
func (m *mockService) ArchiveTicket(id string, note string) error {
	if m.archiveFn != nil {
		return m.archiveFn(id, note)
	}
	return nil
}
func (m *mockService) RestoreTicket(id string) error {
	if m.restoreFn != nil {
		return m.restoreFn(id)
	}
	return nil
}
func (m *mockService) AddNote(id string, req AddNoteRequest) error {
	if m.noteFn != nil {
		return m.noteFn(id, req)
	}
	return nil
}
func (m *mockService) EditNote(id, noteID, text string) error {
	if m.editNoteFn != nil {
		return m.editNoteFn(id, noteID, text)
	}
	return nil
}
func (m *mockService) DeleteNote(id, noteID string) error {
	if m.deleteNoteFn != nil {
		return m.deleteNoteFn(id, noteID)
	}
	return nil
}
func (m *mockService) SetReaction(id, noteID, emoji, actor string, on bool) error {
	if m.reactionFn != nil {
		return m.reactionFn(id, noteID, emoji, actor, on)
	}
	return nil
}
func (m *mockService) SetSummary(id string, text string) error {
	if m.summaryFn != nil {
		return m.summaryFn(id, text)
	}
	return nil
}

// relation records the call and delegates to relationFn, so one field covers
// all four verbs.
func (m *mockService) relation(verb, id string, related []string) error {
	m.relationCalls = append(m.relationCalls, verb+" "+id+" "+strings.Join(related, ","))
	if m.relationFn != nil {
		return m.relationFn(verb, id, related)
	}
	return nil
}

func (m *mockService) AddDependency(id string, dependencyID string) error {
	return m.relation("dep", id, []string{dependencyID})
}

func (m *mockService) RemoveDependency(id string, dependencyID string) error {
	return m.relation("undep", id, []string{dependencyID})
}

func (m *mockService) LinkTickets(id string, relatedIDs []string) error {
	return m.relation("link", id, relatedIDs)
}

func (m *mockService) UnlinkTickets(id string, relatedIDs []string) error {
	return m.relation("unlink", id, relatedIDs)
}

func (m *mockService) SetParent(id string, parentID string) error {
	return m.relation("parent", id, []string{parentID})
}

func (m *mockService) ClearParent(id string) error {
	return m.relation("unparent", id, nil)
}

func (m *mockService) SetChildOrder(id string, children []string) error {
	return m.relation("children", id, children)
}

func (m *mockService) InitTicket(id string, req InitTicketRequest) error {
	if m.initFn != nil {
		return m.initFn(id, req)
	}
	return nil
}
func (m *mockService) UpdateTicket(id string, req UpdateTicketRequest) error {
	if m.updateFn != nil {
		return m.updateFn(id, req)
	}
	return nil
}
func (m *mockService) GetLogs(q LogQuery) (string, error) {
	if m.logsFn != nil {
		return m.logsFn(q)
	}
	return "", nil
}
func (m *mockService) GetActivity(q ActivityQuery) (ActivityInfo, error) {
	if m.activityFn != nil {
		return m.activityFn(q)
	}
	return ActivityInfo{}, nil
}
func (m *mockService) GetStats(q StatsQuery) (StatsInfo, error) {
	if m.statsFn != nil {
		return m.statsFn(q)
	}
	return StatsInfo{}, nil
}
func (m *mockService) GetTicketCost(id string) (TicketCostInfo, error) {
	if m.costFn != nil {
		return m.costFn(id)
	}
	return TicketCostInfo{}, nil
}
func (m *mockService) GetChanges(id string) (ChangesInfo, error) {
	if m.changesFn != nil {
		return m.changesFn(id)
	}
	return ChangesInfo{}, nil
}
func (m *mockService) GetChain(id string) (ChainInfo, error) {
	if m.chainFn != nil {
		return m.chainFn(id)
	}
	return ChainInfo{}, nil
}
func (m *mockService) GetRawConfig() (string, error) {
	return m.rawConfig, m.rawConfigErr
}
func (m *mockService) PutRawConfig(content string) error {
	if m.putRawConfigFn != nil {
		return m.putRawConfigFn(content)
	}
	return nil
}
func (m *mockService) Subscribe() (<-chan TicketEvent, func()) { return nil, func() {} }
func (m *mockService) ResolveTicketTerminal(_ string) (tmux.WindowIdentity, error) {
	return tmux.WindowIdentity{}, ErrTicketNotFound
}

// The two plannotator passes have separate hooks, and an unwired one fails
// rather than passing: a route pointing at the wrong pass has to be visible.
func (m *mockService) StartPlannotatorReview(id string) error {
	if m.reviewFn != nil {
		return m.reviewFn(id)
	}
	return fmt.Errorf("unexpected code review of %s", id)
}
func (m *mockService) StartPlannotatorAnnotate(id string) error {
	if m.annotateFn != nil {
		return m.annotateFn(id)
	}
	return fmt.Errorf("unexpected annotation of %s", id)
}

// --- GET /api/tickets ---

func TestHandleListTickets_Empty(t *testing.T) {
	srv := startHandlerTestServer(t, &mockService{})

	res := get(t, srv, "/api/tickets")
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, "application/json", res.contentType)
	assert.JSONEq(t, `{"tickets":[],"running_agents":0}`, res.body)
}

func TestHandleListTickets_WithTickets(t *testing.T) {
	started := time.Date(2026, 3, 7, 10, 0, 0, 0, time.UTC)
	svc := &mockService{
		tickets: []TicketInfo{
			{ID: "t-001", Title: "Do thing", Status: "in_progress", Stage: "code", Pipeline: "default", Path: "~/projects/myrepo", Agent: "claude", Attempt: 0, StartedAt: &started, Stages: []string{"plan", "code"}},
			{ID: "t-002", Title: "Other thing", Status: "todo", Stage: "plan", Pipeline: "default"},
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result struct{ Tickets []TicketInfo }
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Len(t, result.Tickets, 2)
	assert.Equal(t, "t-001", result.Tickets[0].ID)
	assert.Equal(t, "in_progress", result.Tickets[0].Status)
	assert.Equal(t, []string{"plan", "code"}, result.Tickets[0].Stages)
}

// --- GET /api/tickets/{id} ---

func TestHandleGetTicket_Found(t *testing.T) {
	svc := &mockService{
		tickets: []TicketInfo{{ID: "t-001", Title: "Do thing", Status: "in_progress", Body: "ticket body here"}},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-001")
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, "application/json", res.contentType)

	var tkt TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &tkt))
	assert.Equal(t, "t-001", tkt.ID)
	assert.Equal(t, "ticket body here", tkt.Body)
}

type overviewService struct{ *mockService }

func (s overviewService) GetTicketOverview(id string) (TicketInfo, error) {
	if id == "review" {
		return TicketInfo{ID: id, DocumentDeferred: true, NoteCount: new(0), Summary: "ready"}, nil
	}
	return s.GetTicket(id)
}

func TestHandleGetTicketViews(t *testing.T) {
	const description = "\n# Issue å\r\n\r\n"
	const tail = "## Notes\r\n\r\nold notes\n## Audit\nkept"
	srv := startHandlerTestServer(t, overviewService{&mockService{tickets: []TicketInfo{
		{ID: "review", Body: description + tail, Description: new(description), DescriptionTail: new(tail)},
		{ID: "archived", Body: description + tail, Description: new(description), DescriptionTail: new(tail)},
		{ID: "legacy", Body: "only body"},
	}}})
	for _, tc := range []struct {
		path, body string
		deferred   bool
	}{
		{"/api/tickets/review", description + tail, false},
		{"/api/tickets/review?view=compact", "", false},
		{"/api/tickets/review?view=overview", "", true},
		{"/api/ticket/archived?view=overview", "", false},
		{"/api/tickets/legacy?view=compact", "only body", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := get(t, srv, tc.path)
			require.Equal(t, http.StatusOK, res.statusCode)
			var got TicketInfo
			require.NoError(t, json.Unmarshal([]byte(res.body), &got))
			require.Equal(t, tc.body, got.Body)
			require.Equal(t, tc.deferred, got.DocumentDeferred)
			if tc.deferred {
				require.Equal(t, new(0), got.NoteCount)
				require.Nil(t, got.Description)
			} else if tc.body == "" {
				require.Equal(t, description+tail, *got.Description+*got.DescriptionTail)
			}
		})
	}
	require.Equal(t, http.StatusBadRequest, get(t, srv, "/api/tickets/review?view=unknown").statusCode)
}

func TestHandleGetTicket_NotFound(t *testing.T) {
	svc := &mockService{getErr: ErrTicketNotFound}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/nonexistent")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- GET /api/tickets/{id}/cost ---

func TestHandleGetTicketCost(t *testing.T) {
	zero := "0.000000"
	tests := []struct {
		name       string
		costFn     func(string) (TicketCostInfo, error)
		wantStatus int
		wantBody   string
	}{
		{
			name: "wire format keeps null distinct from zero",
			costFn: func(id string) (TicketCostInfo, error) {
				return TicketCostInfo{
					ID: id, CostUSD: &zero, PricedRuns: 1, TrackedRuns: 2,
					Stages: []TicketCostStageInfo{{Name: "zero", CostUSD: &zero, PricedRuns: 1, TrackedRuns: 1}},
					Runs: []TicketCostRunInfo{
						{HistoryIndex: nil, Stage: "missing", Run: 0, Model: "unknown", CostUSD: nil},
						{HistoryIndex: new(1), Stage: "zero", Run: 0, Model: "claude-haiku-4-5", ModelSource: "sidecar", ResolvedModel: "anthropic/claude-haiku-4.5", CostUSD: &zero},
					},
				}, nil
			},
			wantStatus: http.StatusOK,
			wantBody:   `{"id":"kon-c1","cost_usd":"0.000000","priced_runs":1,"tracked_runs":2,"stages":[{"name":"zero","cost_usd":"0.000000","priced_runs":1,"tracked_runs":1}],"runs":[{"history_index":null,"stage":"missing","run":0,"model":"unknown","cost_usd":null},{"history_index":1,"stage":"zero","run":0,"model":"claude-haiku-4-5","model_source":"sidecar","resolved_model":"anthropic/claude-haiku-4.5","cost_usd":"0.000000"}]}`,
		},
		{
			name:       "unknown ticket",
			costFn:     func(string) (TicketCostInfo, error) { return TicketCostInfo{}, ErrTicketNotFound },
			wantStatus: http.StatusNotFound,
			wantBody:   `{"error":"ticket not found"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := startHandlerTestServer(t, &mockService{costFn: tc.costFn})
			res := get(t, srv, "/api/tickets/kon-c1/cost")
			assert.Equal(t, tc.wantStatus, res.statusCode)
			assert.JSONEq(t, tc.wantBody, res.body)
		})
	}
}

// --- DELETE /api/tickets/{id} ---

func TestHandleDeleteTicket_Success(t *testing.T) {
	svc := &mockService{
		deleteFn: func(id string) error {
			assert.Equal(t, "t-001", id)
			return nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := del(t, srv, "/api/tickets/t-001")
	assert.Equal(t, http.StatusNoContent, res.statusCode)
	assert.Empty(t, strings.TrimSpace(res.body))
}

func TestHandleDeleteTicket_NotFound(t *testing.T) {
	svc := &mockService{
		deleteFn: func(_ string) error { return ErrTicketNotFound },
	}
	srv := startHandlerTestServer(t, svc)

	res := del(t, srv, "/api/tickets/missing")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleDeleteTicket_RequiresConfirmation(t *testing.T) {
	srv := startHandlerTestServer(t, &mockService{})

	res := delNoConfirm(t, srv, "/api/tickets/t-001")
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "missing delete confirmation")
}

// --- POST /api/tickets/{id}/pause ---

func TestHandlePause_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Title: "Do thing", Status: "paused"}
	svc := &mockService{
		tickets:  []TicketInfo{tkt},
		actionFn: func(_ string) error { return nil },
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/pause", "")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "t-001", result.ID)
}

func TestHandlePause_NotFound(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrTicketNotFound }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/pause", "")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandlePause_InvalidState(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrInvalidState }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/pause", "")
	assert.Equal(t, http.StatusConflict, res.statusCode)
}

// --- POST /api/tickets/{id}/retry ---

func TestHandleRetry_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Status: "todo"}
	svc := &mockService{
		tickets:  []TicketInfo{tkt},
		actionFn: func(_ string) error { return nil },
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/retry", "")
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestHandleRetry_NotFound(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrTicketNotFound }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/retry", "")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- POST /api/tickets/{id}/skip ---

func TestHandleSkip_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Status: "todo", Stage: "step2"}
	svc := &mockService{
		tickets:  []TicketInfo{tkt},
		actionFn: func(_ string) error { return nil },
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/skip", "")
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestHandleSkip_NotFound(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrTicketNotFound }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/skip", "")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- POST /api/tickets/{id}/set-stage ---

func TestHandleSetStage_Success(t *testing.T) {
	var capturedStage string
	tkt := TicketInfo{ID: "t-001", Status: "todo", Stage: "review"}
	svc := &mockService{
		tickets:       []TicketInfo{tkt},
		actionFn:      func(_ string) error { return nil },
		setStageStage: &capturedStage,
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/set-stage", `{"stage":"review"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "t-001", result.ID)
	assert.Equal(t, "review", result.Stage)
	assert.Equal(t, "review", capturedStage)
}

func TestHandleSetStage_NotFound(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrTicketNotFound }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/set-stage", `{"stage":"implement"}`)
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleSetStage_InvalidStage(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrInvalidState }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/set-stage", `{"stage":"nonexistent"}`)
	assert.Equal(t, http.StatusConflict, res.statusCode)
}

func TestHandleSetStage_BadJSON(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return nil }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/set-stage", `{bad json}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleSetStage_MissingStage(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return nil }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/set-stage", `{}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

// --- POST /api/tickets/{id}/schedule ---

func TestHandleSchedule(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		actionErr  error
		wantStatus int
		wantReq    ScheduleTicketRequest
	}{
		{
			name:       "an instant is passed through",
			body:       `{"scheduled_at":"2026-09-01T09:00:00Z"}`,
			wantStatus: http.StatusOK,
			wantReq:    ScheduleTicketRequest{ScheduledAt: "2026-09-01T09:00:00Z"},
		},
		{
			name:       "a clear is passed through",
			body:       `{"clear":true}`,
			wantStatus: http.StatusOK,
			wantReq:    ScheduleTicketRequest{Clear: true},
		},
		{
			name:       "an empty body names neither",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "clear and an instant contradict",
			body:       `{"clear":true,"scheduled_at":"2026-09-01T09:00:00Z"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "malformed JSON",
			body:       `{bad json}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "an unknown ticket",
			body:       `{"scheduled_at":"2026-09-01T09:00:00Z"}`,
			actionErr:  ErrTicketNotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "a refused state",
			body:       `{"scheduled_at":"2026-09-01T09:00:00Z"}`,
			actionErr:  ErrInvalidState,
			wantStatus: http.StatusConflict,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured ScheduleTicketRequest
			svc := &mockService{
				tickets:     []TicketInfo{{ID: "t-001", Status: "open", ScheduledAt: "2026-09-01T09:00:00Z"}},
				actionFn:    func(_ string) error { return tc.actionErr },
				scheduleReq: &captured,
			}
			srv := startHandlerTestServer(t, svc)

			res := post(t, srv, "/api/tickets/t-001/schedule", tc.body)
			assert.Equal(t, tc.wantStatus, res.statusCode)
			if tc.wantStatus != http.StatusOK {
				return
			}
			assert.Equal(t, tc.wantReq, captured)

			var result TicketInfo
			require.NoError(t, json.Unmarshal([]byte(res.body), &result))
			assert.Equal(t, "2026-09-01T09:00:00Z", result.ScheduledAt)
		})
	}
}

// --- POST /api/tickets/{id}/note ---

func TestHandleAddNote_Success(t *testing.T) {
	var gotID string
	var gotReq AddNoteRequest
	tkt := TicketInfo{ID: "t-001", Status: "todo"}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
		noteFn: func(id string, req AddNoteRequest) error {
			gotID, gotReq = id, req
			return nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/note", `{"text":"ack","author":"claude","parent":"q88f"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, "t-001", gotID)
	assert.Equal(t, AddNoteRequest{Text: "ack", Author: "claude", Parent: "q88f"}, gotReq)
}

func TestHandleAddNote_MissingText(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/note", `{}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleAddNote_BadJSON(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/note", `{bad}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleAddNote_ServiceErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "unknown ticket", err: ErrTicketNotFound, want: http.StatusNotFound},
		{name: "unknown parent note", err: ErrNoteNotFound, want: http.StatusNotFound},
		{name: "reply to a reply", err: ErrNoteNested, want: http.StatusConflict},
		{name: "author breaks the byline", err: ticket.ErrNoteAuthor, want: http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &mockService{noteFn: func(string, AddNoteRequest) error { return tc.err }}
			srv := startHandlerTestServer(t, svc)

			res := post(t, srv, "/api/tickets/t-001/note", `{"text":"hi"}`)
			assert.Equal(t, tc.want, res.statusCode)
		})
	}
}

// --- PATCH /api/tickets/{id}/notes/{noteID} ---

func TestHandleEditNote(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var gotID, gotNote, gotText string
		svc := &mockService{
			tickets: []TicketInfo{{ID: "t-001"}},
			editNoteFn: func(id, noteID, text string) error {
				gotID, gotNote, gotText = id, noteID, text
				return nil
			},
		}
		srv := startHandlerTestServer(t, svc)

		res := patch(t, srv, "/api/tickets/t-001/notes/q88f", `{"text":"revised"}`)
		assert.Equal(t, http.StatusOK, res.statusCode)
		assert.Equal(t, []string{"t-001", "q88f", "revised"}, []string{gotID, gotNote, gotText})
	})

	t.Run("bad json", func(t *testing.T) {
		srv := startHandlerTestServer(t, &mockService{})
		res := patch(t, srv, "/api/tickets/t-001/notes/q88f", `{bad}`)
		assert.Equal(t, http.StatusBadRequest, res.statusCode)
	})

	t.Run("missing text", func(t *testing.T) {
		srv := startHandlerTestServer(t, &mockService{})
		res := patch(t, srv, "/api/tickets/t-001/notes/q88f", `{}`)
		assert.Equal(t, http.StatusBadRequest, res.statusCode)
	})

	t.Run("unknown note", func(t *testing.T) {
		svc := &mockService{editNoteFn: func(string, string, string) error { return ErrNoteNotFound }}
		srv := startHandlerTestServer(t, svc)
		res := patch(t, srv, "/api/tickets/t-001/notes/zzzz", `{"text":"x"}`)
		assert.Equal(t, http.StatusNotFound, res.statusCode)
	})
}

// --- DELETE /api/tickets/{id}/notes/{noteID} ---

func TestHandleDeleteNote(t *testing.T) {
	t.Run("success without a confirm header", func(t *testing.T) {
		var gotID, gotNote string
		svc := &mockService{
			tickets: []TicketInfo{{ID: "t-001"}},
			deleteNoteFn: func(id, noteID string) error {
				gotID, gotNote = id, noteID
				return nil
			},
		}
		srv := startHandlerTestServer(t, svc)

		res := delNoConfirm(t, srv, "/api/tickets/t-001/notes/q88f")
		assert.Equal(t, http.StatusOK, res.statusCode)
		assert.Equal(t, []string{"t-001", "q88f"}, []string{gotID, gotNote})
	})

	t.Run("unknown note", func(t *testing.T) {
		svc := &mockService{deleteNoteFn: func(string, string) error { return ErrNoteNotFound }}
		srv := startHandlerTestServer(t, svc)
		res := delNoConfirm(t, srv, "/api/tickets/t-001/notes/zzzz")
		assert.Equal(t, http.StatusNotFound, res.statusCode)
	})
}

// --- note reactions ---

func TestHandleReactions(t *testing.T) {
	type call struct {
		id, noteID, emoji, actor string
		on                       bool
	}

	t.Run("add", func(t *testing.T) {
		var got call
		svc := &mockService{
			tickets: []TicketInfo{{ID: "t-001"}},
			reactionFn: func(id, noteID, emoji, actor string, on bool) error {
				got = call{id, noteID, emoji, actor, on}
				return nil
			},
		}
		srv := startHandlerTestServer(t, svc)

		res := post(t, srv, "/api/tickets/t-001/notes/q88f/reactions", `{"emoji":"\ud83d\udc4d","actor":"alexander"}`)
		assert.Equal(t, http.StatusOK, res.statusCode)
		assert.Equal(t, call{"t-001", "q88f", "\U0001F44D", "alexander", true}, got)
	})

	t.Run("drop decodes the emoji from the path", func(t *testing.T) {
		var got call
		svc := &mockService{
			tickets: []TicketInfo{{ID: "t-001"}},
			reactionFn: func(id, noteID, emoji, actor string, on bool) error {
				got = call{id, noteID, emoji, actor, on}
				return nil
			},
		}
		srv := startHandlerTestServer(t, svc)

		res := delNoConfirm(t, srv, "/api/tickets/t-001/notes/q88f/reactions/%F0%9F%91%8D")
		assert.Equal(t, http.StatusOK, res.statusCode)
		assert.Equal(t, call{"t-001", "q88f", "\U0001F44D", "", false}, got)
	})

	t.Run("missing emoji", func(t *testing.T) {
		srv := startHandlerTestServer(t, &mockService{})
		res := post(t, srv, "/api/tickets/t-001/notes/q88f/reactions", `{}`)
		assert.Equal(t, http.StatusBadRequest, res.statusCode)
	})

	t.Run("bad json", func(t *testing.T) {
		srv := startHandlerTestServer(t, &mockService{})
		res := post(t, srv, "/api/tickets/t-001/notes/q88f/reactions", `{bad}`)
		assert.Equal(t, http.StatusBadRequest, res.statusCode)
	})

	t.Run("malformed emoji", func(t *testing.T) {
		svc := &mockService{reactionFn: func(string, string, string, string, bool) error { return ticket.ErrNoteEmoji }}
		srv := startHandlerTestServer(t, svc)
		res := post(t, srv, "/api/tickets/t-001/notes/q88f/reactions", `{"emoji":"x y"}`)
		assert.Equal(t, http.StatusBadRequest, res.statusCode)
	})

	t.Run("unknown note", func(t *testing.T) {
		svc := &mockService{reactionFn: func(string, string, string, string, bool) error { return ErrNoteNotFound }}
		srv := startHandlerTestServer(t, svc)
		res := post(t, srv, "/api/tickets/t-001/notes/zzzz/reactions", `{"emoji":"\ud83d\udc4d"}`)
		assert.Equal(t, http.StatusNotFound, res.statusCode)
	})
}

// --- POST /api/tickets/{id}/summary ---

func TestHandleSetSummary_Success(t *testing.T) {
	var gotID, gotText string
	tkt := TicketInfo{ID: "t-001", Status: "human_review"}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
		summaryFn: func(id, text string) error {
			gotID, gotText = id, text
			return nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/summary", `{"text":"implemented the fix"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, "t-001", gotID)
	assert.Equal(t, "implemented the fix", gotText)
}

func TestHandleSetSummary_MissingText(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/summary", `{}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleSetSummary_NotFound(t *testing.T) {
	svc := &mockService{summaryFn: func(_, _ string) error { return ErrTicketNotFound }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-404/summary", `{"text":"hi"}`)
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- GET /api/tickets/{id}/changes ---

func TestHandleGetChanges_Success(t *testing.T) {
	svc := &mockService{changesFn: func(id string) (ChangesInfo, error) {
		return ChangesInfo{
			Base:    "main",
			Branch:  "kontora/" + id,
			Commits: []CommitInfo{{SHA: "abc1234", Subject: "add feature"}},
			Files:   []FileChangeInfo{{Path: "a.go", Added: 10, Deleted: 2}},
		}, nil
	}}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-001/changes")
	require.Equal(t, http.StatusOK, res.statusCode)

	var changes ChangesInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &changes))
	assert.Equal(t, "main", changes.Base)
	assert.Equal(t, "kontora/t-001", changes.Branch)
	require.Len(t, changes.Commits, 1)
	assert.Equal(t, "add feature", changes.Commits[0].Subject)
	require.Len(t, changes.Files, 1)
	assert.Equal(t, FileChangeInfo{Path: "a.go", Added: 10, Deleted: 2}, changes.Files[0])
}

type openingChangesMock struct{ mockService }

func (m *openingChangesMock) GetOpeningChanges(id string) (OpeningChanges, error) {
	switch id {
	case "t-404":
		return OpeningChanges{}, ErrTicketNotFound
	case "t-arch":
		return OpeningChanges{}, nil
	}
	return OpeningChanges{ID: id, Path: "~/repo", Base: "main", Branch: "feature"}, nil
}

func TestHandleGetOpeningChanges(t *testing.T) {
	srv := startAuthTestServer(t, &openingChangesMock{}, "board-secret")
	for _, tc := range []struct {
		id     string
		noAuth bool
		status int
	}{
		{"t-001", true, http.StatusUnauthorized},
		{"t-001", false, http.StatusOK},
		{"t-404", false, http.StatusNotFound},
		{"t-arch", false, http.StatusNoContent},
	} {
		headers := map[string]string{}
		if !tc.noAuth {
			headers["Authorization"] = "Bearer board-secret"
		}
		res := getWithHeaders(t, srv, "/api/tickets/"+tc.id+"/changes?view=opening", headers)
		require.Equal(t, tc.status, res.statusCode)
		if tc.status == http.StatusOK {
			assert.Equal(t, "private, no-store", res.headers.Get("Cache-Control"))
			assert.JSONEq(t, `{"id":"t-001","path":"~/repo","base_branch":"","base":"main","branch":"feature","files":null,"commits":null}`, res.body)
		}
	}
}

func TestHandleGetChanges_NotFound(t *testing.T) {
	svc := &mockService{changesFn: func(_ string) (ChangesInfo, error) {
		return ChangesInfo{}, ErrTicketNotFound
	}}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-404/changes")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- GET /api/tickets/{id}/chain ---

func TestHandleGetChain_Success(t *testing.T) {
	svc := &mockService{chainFn: func(id string) (ChainInfo, error) {
		return ChainInfo{
			ID:         id,
			Verdict:    "blocked",
			Position:   3,
			PathLength: 4,
			Goal:       "pca-uvby",
			Total:      6,
			Done:       2,
			Cycle:      []string{},
			Nodes: []ChainNode{
				{ID: "pca-qv0y", Title: "protocol", Status: "paused", Direction: "upstream", OnCriticalPath: true, HoldsChain: true},
				{ID: id, Title: "self", Status: "todo", Depth: 2, Direction: "self", OnCriticalPath: true, WaitsOn: ChainWaits{Open: 1, Total: 3}},
			},
		}, nil
	}}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/pca-d3q9/chain")
	require.Equal(t, http.StatusOK, res.statusCode)

	var chain ChainInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &chain))
	assert.Equal(t, "pca-d3q9", chain.ID)
	assert.Equal(t, "blocked", chain.Verdict)
	assert.Equal(t, 3, chain.Position)
	assert.Equal(t, 4, chain.PathLength)
	assert.Equal(t, "pca-uvby", chain.Goal)
	assert.Equal(t, 6, chain.Total)
	assert.Equal(t, 2, chain.Done)
	require.Len(t, chain.Nodes, 2)
	assert.True(t, chain.Nodes[0].HoldsChain)
	assert.Equal(t, "upstream", chain.Nodes[0].Direction)
	assert.Equal(t, ChainWaits{Open: 1, Total: 3}, chain.Nodes[1].WaitsOn)
}

func TestHandleGetChain_NotFound(t *testing.T) {
	svc := &mockService{chainFn: func(_ string) (ChainInfo, error) {
		return ChainInfo{}, ErrTicketNotFound
	}}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-404/chain")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

// --- POST /api/tickets/{id}/move ---

func TestHandleMove_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Status: "todo"}
	svc := &mockService{
		tickets:  []TicketInfo{tkt},
		actionFn: func(_ string) error { return nil },
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/move", `{"status":"paused"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestHandleMove_InvalidStatus(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return ErrInvalidState }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/move", `{"status":"invalid"}`)
	assert.Equal(t, http.StatusConflict, res.statusCode)
}

func TestHandleMove_BadJSON(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return nil }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/move", `{bad json}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleMove_MissingStatus(t *testing.T) {
	svc := &mockService{actionFn: func(_ string) error { return nil }}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/move", `{}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

// --- Archive: list, archive, restore ---

func TestHandleArchiveEndpoints(t *testing.T) {
	archivedAt := time.Date(2026, 8, 20, 9, 12, 0, 0, time.UTC)
	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		svc        *mockService
		wantStatus int
		// wantBody are substrings the response must carry.
		wantBody []string
		// wantNote is the note the handler must have passed on, checked only
		// for the archive route.
		wantNote string
	}{
		{
			name:   "the list carries the row fields",
			method: http.MethodGet,
			path:   "/api/tickets/archived",
			svc: &mockService{archivedList: []ArchivedTicketInfo{{
				ID: "t-001", Title: "Old work", Project: "web", Pipeline: "default",
				Agent: "claude", Branch: "kontora/t-001", Status: "done",
				WallSeconds: 900, ArchivedAt: &archivedAt, ArchivedBy: "sweep",
			}}},
			wantStatus: http.StatusOK,
			wantBody: []string{
				`"id":"t-001"`, `"title":"Old work"`, `"project":"web"`,
				`"pipeline":"default"`, `"agent":"claude"`, `"branch":"kontora/t-001"`,
				`"status":"done"`, `"wall_seconds":900`,
				`"archived_at":"2026-08-20T09:12:00Z"`, `"archived_by":"sweep"`,
			},
		},
		{
			name:       "an empty archive answers an empty array",
			method:     http.MethodGet,
			path:       "/api/tickets/archived",
			svc:        &mockService{},
			wantStatus: http.StatusOK,
			wantBody:   []string{`{"tickets":[]}`},
		},
		{
			name:   "archiving a done ticket answers the updated ticket",
			method: http.MethodPost,
			path:   "/api/tickets/t-001/archive",
			body:   `{"note":"superseded by t-244"}`,
			svc: &mockService{tickets: []TicketInfo{{
				ID: "t-001", Status: "archived", ArchivedFrom: "done",
				ArchivedAt: &archivedAt, ArchivedBy: "web", ArchiveNote: "superseded by t-244",
			}}},
			wantStatus: http.StatusOK,
			wantBody:   []string{`"archived_from":"done"`, `"archive_note":"superseded by t-244"`},
			wantNote:   "superseded by t-244",
		},
		{
			name:       "an empty body archives without a note",
			method:     http.MethodPost,
			path:       "/api/tickets/t-001/archive",
			svc:        &mockService{tickets: []TicketInfo{{ID: "t-001", Status: "archived"}}},
			wantStatus: http.StatusOK,
		},
		{
			name:       "archiving a ticket that is not closed is a conflict",
			method:     http.MethodPost,
			path:       "/api/tickets/t-001/archive",
			body:       `{}`,
			svc:        &mockService{archiveFn: func(string, string) error { return ErrInvalidState }},
			wantStatus: http.StatusConflict,
		},
		{
			name:       "a malformed archive body is rejected",
			method:     http.MethodPost,
			path:       "/api/tickets/t-001/archive",
			body:       `{bad json}`,
			svc:        &mockService{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "restoring answers the updated ticket",
			method:     http.MethodPost,
			path:       "/api/tickets/t-001/restore",
			svc:        &mockService{tickets: []TicketInfo{{ID: "t-001", Status: "cancelled"}}},
			wantStatus: http.StatusOK,
			wantBody:   []string{`"status":"cancelled"`},
		},
		{
			name:       "restoring a ticket that is not archived is a conflict",
			method:     http.MethodPost,
			path:       "/api/tickets/t-001/restore",
			svc:        &mockService{restoreFn: func(string) error { return ErrInvalidState }},
			wantStatus: http.StatusConflict,
		},
		{
			name:       "restoring an unknown ticket is a 404",
			method:     http.MethodPost,
			path:       "/api/tickets/t-404/restore",
			svc:        &mockService{restoreFn: func(string) error { return ErrTicketNotFound }},
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotNote string
			if tc.svc.archiveFn == nil {
				tc.svc.archiveFn = func(_, note string) error {
					gotNote = note
					return nil
				}
			}
			srv := startHandlerTestServer(t, tc.svc)

			var res httpResult
			if tc.method == http.MethodGet {
				res = get(t, srv, tc.path)
			} else {
				res = post(t, srv, tc.path, tc.body)
			}
			assert.Equal(t, tc.wantStatus, res.statusCode)
			for _, want := range tc.wantBody {
				assert.Contains(t, res.body, want)
			}
			if tc.wantNote != "" {
				assert.Equal(t, tc.wantNote, gotNote)
			}
		})
	}
}

// A chunked request declares no Content-Length, so an optional body cannot be
// recognised by the length alone.
func TestHandleArchive_ChunkedEmptyBody(t *testing.T) {
	var gotNote string
	svc := &mockService{
		tickets:   []TicketInfo{{ID: "t-001", Status: "archived"}},
		archiveFn: func(_, note string) error { gotNote = note; return nil },
	}
	srv := startHandlerTestServer(t, svc)

	// The wrapper hides *strings.Reader from NewRequest, so it cannot size the
	// body; TransferEncoding then pins the request to chunked. The handler sees
	// ContentLength -1 with nothing to read, which a length check reads as a
	// body that failed to parse.
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://%s/api/tickets/t-001/archive", srv.Addr()),
		struct{ io.Reader }{strings.NewReader("")})
	require.NoError(t, err)
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, gotNote)
}

// A ticket whose id is literally "archived" is shadowed by the archive list
// route, which is the documented cost of that path. Every other route still
// reaches it.
func TestHandleArchived_ShadowsATicketNamedArchived(t *testing.T) {
	svc := &mockService{
		tickets:      []TicketInfo{{ID: "archived", Status: "done"}},
		archivedList: []ArchivedTicketInfo{},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/archived")
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, `{"tickets":[]}`, strings.TrimSpace(res.body))

	exact := get(t, srv, "/api/ticket/archived")
	require.Equal(t, http.StatusOK, exact.statusCode)
	var row TicketInfo
	require.NoError(t, json.Unmarshal([]byte(exact.body), &row))
	assert.Equal(t, "archived", row.ID)
	assert.Equal(t, "done", row.Status)
}

// --- POST /api/tickets (create) ---

func TestHandleCreateTicket_Success(t *testing.T) {
	svc := &mockService{
		createFn: func(req CreateTicketRequest) (TicketInfo, error) {
			return TicketInfo{ID: "tst-001", Title: req.Title, Status: "todo", Path: req.Path, Pipeline: req.Pipeline}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket","path":"~/projects/myrepo","pipeline":"default"}`)
	assert.Equal(t, http.StatusCreated, res.statusCode)

	var tkt TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &tkt))
	assert.Equal(t, "tst-001", tkt.ID)
	assert.Equal(t, "My ticket", tkt.Title)
	assert.Equal(t, "~/projects/myrepo", tkt.Path)
}

func TestHandleCreateTicket_MissingTitle(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "title is required")
}

func TestHandleCreateTicket_MissingPath(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "path is required")
}

func TestHandleCreateTicket_BadJSON(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{bad json}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleCreateTicket_InvalidStatus(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket","path":"~/projects/myrepo","status":"bogus"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "status must be")
}

func TestHandleCreateTicket_NewlineInTitle(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"legit\nstatus: running","path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "newlines")
}

// TestHandleCreateTicket_BaseBranch covers format validation of base_branch on
// creation. Whether the branch exists is checked further in by CheckRepo, which
// needs the repository path.
func TestHandleCreateTicket_BaseBranch(t *testing.T) {
	cases := []struct {
		name       string
		baseBranch string
		wantStatus int
	}{
		{name: "plain name", baseBranch: "develop", wantStatus: http.StatusCreated},
		{name: "remote-tracking name", baseBranch: "origin/develop", wantStatus: http.StatusCreated},
		{name: "trimmed", baseBranch: "  develop  ", wantStatus: http.StatusCreated},
		{name: "space inside", baseBranch: "bad name", wantStatus: http.StatusBadRequest},
		{name: "leading dash", baseBranch: "-nope", wantStatus: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			svc := &mockService{
				createFn: func(req CreateTicketRequest) (TicketInfo, error) {
					got = req.BaseBranch
					return TicketInfo{ID: "tst-001", BaseBranch: req.BaseBranch}, nil
				},
			}
			srv := startHandlerTestServer(t, svc)

			body := fmt.Sprintf(`{"title":"t","path":"~/repo","base_branch":%q}`, tc.baseBranch)
			res := post(t, srv, "/api/tickets", body)
			assert.Equal(t, tc.wantStatus, res.statusCode)

			if tc.wantStatus == http.StatusCreated {
				assert.Equal(t, strings.TrimSpace(tc.baseBranch), got, "handler should trim before passing on")
				var tkt TicketInfo
				require.NoError(t, json.Unmarshal([]byte(res.body), &tkt))
				assert.Equal(t, strings.TrimSpace(tc.baseBranch), tkt.BaseBranch)
			} else {
				assert.Contains(t, res.body, "invalid base branch name")
				assert.Equal(t, "", got, "no ticket should have been created")
			}
		})
	}
}

// --- POST /api/tickets/{id}/init ---

func TestHandleInit_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Title: "My ticket", Status: "open", Kontora: false}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
	}
	svc.initFn = func(_ string, req InitTicketRequest) error {
		assert.Equal(t, "default", req.Pipeline)
		assert.Equal(t, "~/projects/myrepo", req.Path)
		svc.tickets[0].Kontora = true
		svc.tickets[0].Status = "todo"
		svc.tickets[0].Pipeline = req.Pipeline
		svc.tickets[0].Path = req.Path
		return nil
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default","path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "t-001", result.ID)
	assert.True(t, result.Kontora)
	assert.Equal(t, "todo", result.Status)
	assert.Equal(t, "default", result.Pipeline)
	assert.Equal(t, "~/projects/myrepo", result.Path)
}

func TestHandleInit_NoPipeline(t *testing.T) {
	svc := &mockService{}
	svc.initFn = func(_ string, req InitTicketRequest) error {
		assert.Equal(t, "", req.Pipeline)
		assert.Equal(t, "~/projects/myrepo", req.Path)
		return nil
	}
	svc.getTicket = &TicketInfo{ID: "t-001", Kontora: true, Status: "todo", Path: "~/projects/myrepo"}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestHandleInit_MissingPath(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "path is required")
}

func TestHandleInit_NewlineInFields(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default\nstatus: running","path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "newlines")
}

func TestHandleInit_BadJSON(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{bad json}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleInit_NotFound(t *testing.T) {
	svc := &mockService{
		initFn: func(_ string, _ InitTicketRequest) error {
			return ErrTicketNotFound
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default","path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleInit_AlreadyInitialized(t *testing.T) {
	svc := &mockService{
		initFn: func(_ string, _ InitTicketRequest) error {
			return ErrInvalidState
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default","path":"~/projects/myrepo"}`)
	assert.Equal(t, http.StatusConflict, res.statusCode)
}

// --- PUT /api/tickets/{id} (update) ---

func TestHandleUpdateTicket_Success(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Title: "My ticket", Status: "open", Body: "old body"}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
	}
	svc.updateFn = func(id string, req UpdateTicketRequest) error {
		assert.Equal(t, "t-001", id)
		require.NotNil(t, req.Body)
		assert.Equal(t, "new body", *req.Body)
		svc.tickets[0].Body = *req.Body
		return nil
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"body":"new body"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "t-001", result.ID)
	assert.Equal(t, "new body", result.Body)
}

func TestHandleUpdateTicket_Description(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       *string
		status     int
	}{
		{name: "replace", body: `{"description":"new prefix"}`, want: new("new prefix"), status: http.StatusOK},
		{name: "clear", body: `{"description":""}`, want: new(""), status: http.StatusOK},
		{name: "omitted", body: `{}`, status: http.StatusOK},
		{name: "null", body: `{"description":null}`, status: http.StatusOK},
		{name: "null description with body", body: `{"body":"replacement","description":null}`, status: http.StatusOK},
		{name: "null body with description", body: `{"body":null,"description":"prefix"}`, want: new("prefix"), status: http.StatusOK},
		{name: "both null", body: `{"body":null,"description":null}`, status: http.StatusOK},
		{name: "both fields", body: `{"body":"full","description":"prefix"}`, status: http.StatusBadRequest},
		{name: "both empty", body: `{"body":"","description":""}`, status: http.StatusBadRequest},
		{name: "delimiter", body: `{"description":"new\n## Notes\ntext"}`, status: http.StatusBadRequest},
		{name: "padded delimiter", body: `{"description":" \t## Notes \r\n"}`, status: http.StatusBadRequest},
		{name: "wrong type", body: `{"description":false}`, status: http.StatusBadRequest},
		{name: "full body still allowed", body: `{"body":"new\n## Notes\ntext"}`, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			svc := &mockService{tickets: []TicketInfo{{ID: "t-001", Description: tc.want, DescriptionTail: new("")}}}
			svc.updateFn = func(id string, req UpdateTicketRequest) error {
				called = true
				assert.Equal(t, "t-001", id)
				assert.Equal(t, tc.want, req.Description)
				return nil
			}
			srv := startHandlerTestServer(t, svc)
			res := put(t, srv, "/api/tickets/t-001", tc.body)
			assert.Equal(t, tc.status, res.statusCode)
			assert.Equal(t, tc.status == http.StatusOK, called)
			if tc.want != nil && called {
				var result TicketInfo
				require.NoError(t, json.Unmarshal([]byte(res.body), &result))
				assert.Equal(t, tc.want, result.Description)
				require.NotNil(t, result.DescriptionTail)
				assert.Empty(t, *result.DescriptionTail)
			}
		})
	}
}

func TestHandleUpdateTicket_NotFound(t *testing.T) {
	svc := &mockService{
		updateFn: func(_ string, _ UpdateTicketRequest) error {
			return ErrTicketNotFound
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/nonexistent", `{"body":"new body"}`)
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleUpdateTicket_InvalidState(t *testing.T) {
	svc := &mockService{
		updateFn: func(_ string, _ UpdateTicketRequest) error {
			return ErrInvalidState
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"body":"new body"}`)
	assert.Equal(t, http.StatusConflict, res.statusCode)
}

func TestHandleUpdateTicket_BadJSON(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{bad json}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
}

func TestHandleUpdateTicket_NewlineInPipeline(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"pipeline":"default\nstatus: running"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "newlines")
}

func TestHandleUpdateTicket_NewlineInPath(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"path":"~/projects\nstatus: running"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "newlines")
}

func TestHandleUpdateTicket_AgentSuccess(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Title: "My ticket", Status: "open", Agent: "opus"}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
	}
	svc.updateFn = func(id string, req UpdateTicketRequest) error {
		assert.Equal(t, "t-001", id)
		require.NotNil(t, req.Agent)
		assert.Equal(t, "opus", *req.Agent)
		svc.tickets[0].Agent = *req.Agent
		return nil
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"agent":"opus"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "opus", result.Agent)
}

func TestHandleUpdateTicket_AgentClear(t *testing.T) {
	tkt := TicketInfo{ID: "t-001", Title: "My ticket", Status: "open", Agent: "opus"}
	svc := &mockService{
		tickets: []TicketInfo{tkt},
	}
	svc.updateFn = func(_ string, req UpdateTicketRequest) error {
		require.NotNil(t, req.Agent)
		assert.Equal(t, "", *req.Agent)
		svc.tickets[0].Agent = ""
		return nil
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"agent":""}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "", result.Agent)
}

func TestHandleUpdateTicket_AgentUnknown(t *testing.T) {
	svc := &mockService{
		updateFn: func(_ string, _ UpdateTicketRequest) error {
			return fmt.Errorf("%w %q", ErrUnknownAgent, "bad-agent")
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"agent":"bad-agent"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "unknown agent")
}

func TestHandleUpdateTicket_AgentNewline(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/tickets/t-001", `{"agent":"claude\nevil"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "newlines")
}

// TestHandleUpdateTicket_BaseBranch covers base_branch on update. Only the
// name's format is checked here: a branch that does not exist is accepted,
// because whether it exists depends on the repository at the ticket's path,
// which can change after the update. The daemon fails at worktree creation and
// pauses the ticket instead.
func TestHandleUpdateTicket_BaseBranch(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantValue  string
	}{
		{name: "set", body: `{"base_branch":"develop"}`, wantStatus: http.StatusOK, wantValue: "develop"},
		{name: "clear", body: `{"base_branch":""}`, wantStatus: http.StatusOK, wantValue: ""},
		{name: "trimmed", body: `{"base_branch":"  develop  "}`, wantStatus: http.StatusOK, wantValue: "develop"},
		{
			name:       "branch that does not exist is still accepted",
			body:       `{"base_branch":"devlop"}`,
			wantStatus: http.StatusOK,
			wantValue:  "devlop",
		},
		{name: "malformed", body: `{"base_branch":"bad name"}`, wantStatus: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tkt := TicketInfo{ID: "t-001", Title: "My ticket", Status: "open", BaseBranch: "existing"}
			svc := &mockService{tickets: []TicketInfo{tkt}}
			svc.updateFn = func(_ string, req UpdateTicketRequest) error {
				require.NotNil(t, req.BaseBranch)
				svc.tickets[0].BaseBranch = *req.BaseBranch
				return nil
			}
			srv := startHandlerTestServer(t, svc)

			res := put(t, srv, "/api/tickets/t-001", tc.body)
			assert.Equal(t, tc.wantStatus, res.statusCode)

			if tc.wantStatus != http.StatusOK {
				assert.Contains(t, res.body, "invalid base branch name")
				assert.Equal(t, "existing", svc.tickets[0].BaseBranch, "existing value must be untouched")
				return
			}
			var result TicketInfo
			require.NoError(t, json.Unmarshal([]byte(res.body), &result))
			assert.Equal(t, tc.wantValue, result.BaseBranch)
		})
	}
}

// --- POST /api/tickets/upload ---

func TestHandleUploadTickets_SingleFile(t *testing.T) {
	svc := &mockService{
		uploadFn: func(_ []byte) (TicketInfo, error) {
			return TicketInfo{ID: "upl-001", Title: "Uploaded ticket", Status: "open"}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := postMultipart(t, srv, "/api/tickets/upload", map[string][]byte{
		"ticket.md": []byte("---\nid: upl-001\n---\n# Uploaded ticket\n"),
	})
	assert.Equal(t, http.StatusCreated, res.statusCode)

	var result struct {
		Tickets []TicketInfo
		Errors  []struct{ File, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Len(t, result.Tickets, 1)
	assert.Equal(t, "upl-001", result.Tickets[0].ID)
	assert.Empty(t, result.Errors)
}

func TestHandleUploadTickets_MultipleWithPartialFailure(t *testing.T) {
	callCount := 0
	svc := &mockService{
		uploadFn: func(_ []byte) (TicketInfo, error) {
			callCount++
			if callCount == 2 {
				return TicketInfo{}, fmt.Errorf("invalid ticket file: missing title")
			}
			return TicketInfo{ID: fmt.Sprintf("upl-%03d", callCount), Title: "Ticket", Status: "open"}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := postMultipart(t, srv, "/api/tickets/upload", map[string][]byte{
		"good1.md": []byte("---\nid: t1\n---\n# Good 1\n"),
		"bad.md":   []byte("---\nid: t2\n---\nno heading\n"),
		"good2.md": []byte("---\nid: t3\n---\n# Good 2\n"),
	})
	assert.Equal(t, http.StatusCreated, res.statusCode)

	var result struct {
		Tickets []TicketInfo
		Errors  []struct{ File, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Len(t, result.Tickets, 2)
	assert.Len(t, result.Errors, 1)
}

func TestHandleUploadTickets_RequiresConfirmHeader(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", "ticket.md")
	require.NoError(t, err)
	_, err = part.Write([]byte("---\nid: upl-001\n---\n# Uploaded\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	resp, err := http.Post(fmt.Sprintf("http://%s/api/tickets/upload", srv.Addr()), w.FormDataContentType(), &buf)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(body), "missing upload confirmation")
}

func TestHandleUploadTickets_NoFiles(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := postMultipart(t, srv, "/api/tickets/upload", map[string][]byte{})
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "no files")
}

func TestHandleUploadTickets_NonMdFile(t *testing.T) {
	svc := &mockService{}
	srv := startHandlerTestServer(t, svc)

	res := postMultipart(t, srv, "/api/tickets/upload", map[string][]byte{
		"readme.txt": []byte("not a markdown ticket"),
	})
	assert.Equal(t, http.StatusBadRequest, res.statusCode)

	var result struct {
		Tickets []TicketInfo
		Errors  []struct{ File, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Empty(t, result.Tickets)
	assert.Len(t, result.Errors, 1)
	assert.Contains(t, result.Errors[0].Error, ".md")
}

func TestHandleUploadTickets_InvalidContent(t *testing.T) {
	svc := &mockService{
		uploadFn: func(_ []byte) (TicketInfo, error) {
			return TicketInfo{}, fmt.Errorf("invalid ticket file: bad frontmatter")
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := postMultipart(t, srv, "/api/tickets/upload", map[string][]byte{
		"bad.md": []byte("no frontmatter at all"),
	})
	assert.Equal(t, http.StatusBadRequest, res.statusCode)

	var result struct {
		Tickets []TicketInfo
		Errors  []struct{ File, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Empty(t, result.Tickets)
	assert.Len(t, result.Errors, 1)
}

// --- GET /api/tickets/{id}/logs ---

func TestHandleGetLogs_Success(t *testing.T) {
	svc := &mockService{
		logsFn: func(q LogQuery) (string, error) {
			assert.Equal(t, LogQuery{ID: "t-001", Stage: "plan"}, q)
			return "plan stage log output", nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-001/logs?stage=plan")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result map[string]string
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "plan stage log output", result["content"])
}

func TestHandleGetLogs_NoStage(t *testing.T) {
	svc := &mockService{
		logsFn: func(q LogQuery) (string, error) {
			assert.Equal(t, LogQuery{ID: "t-001"}, q)
			return "latest log output", nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-001/logs")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result map[string]string
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "latest log output", result["content"])
}

func TestHandleGetLogs_NotFound(t *testing.T) {
	svc := &mockService{
		logsFn: func(LogQuery) (string, error) {
			return "", ErrTicketNotFound
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/nonexistent/logs")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleGetLogs_LogNotFound(t *testing.T) {
	svc := &mockService{
		logsFn: func(LogQuery) (string, error) {
			return "", ErrLogNotFound
		},
	}
	srv := startHandlerTestServer(t, svc)

	for _, suffix := range []string{"?stage=nonexistent", "?stage=plan&run=0"} {
		res := get(t, srv, "/api/tickets/t-001/logs"+suffix)
		assert.Equal(t, http.StatusNotFound, res.statusCode)
	}
}

func TestHandleGetLogs_PathTraversal(t *testing.T) {
	svc := &mockService{
		logsFn: func(q LogQuery) (string, error) {
			assert.Equal(t, LogQuery{ID: "t-001", Stage: "passwd"}, q)
			return "", ErrLogNotFound
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/tickets/t-001/logs?stage=../../etc/passwd")
	assert.Equal(t, http.StatusNotFound, res.statusCode)
}

func TestHandleGetLogs_RawSelectors(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  LogQuery
	}{
		{"stage=plan..review&run=0", LogQuery{ID: "t-001", Stage: "plan..review", Run: new(0)}},
		{"stage=plan&run=2", LogQuery{ID: "t-001", Stage: "plan", Run: new(2)}},
		{"stage=plan&run=000", LogQuery{ID: "t-001", Stage: "plan", Run: new(0)}},
		{"stage=plan&run=002", LogQuery{ID: "t-001", Stage: "plan", Run: new(2)}},
		{"stage=plan&run=" + strconv.Itoa(math.MaxInt-1), LogQuery{ID: "t-001", Stage: "plan", Run: new(math.MaxInt - 1)}},
		{"stage=plan&run=" + strconv.Itoa(math.MaxInt), LogQuery{ID: "t-001", Stage: "plan", Run: new(math.MaxInt)}},
		{"stage=plan&run=0" + strconv.Itoa(math.MaxInt), LogQuery{ID: "t-001", Stage: "plan", Run: new(math.MaxInt)}},
		{"stage=plan..review&stage_only=true", LogQuery{ID: "t-001", Stage: "plan..review", StageOnly: true}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			srv := startHandlerTestServer(t, &mockService{logsFn: func(q LogQuery) (string, error) {
				assert.Equal(t, tc.want, q)
				return "raw output", nil
			}})
			res := get(t, srv, "/api/tickets/t-001/logs?"+tc.query)
			assert.Equal(t, http.StatusOK, res.statusCode)
			if tc.want.Run != nil {
				assert.JSONEq(t, fmt.Sprintf(`{"content":"raw output","stage":%q,"run":%d}`, tc.want.Stage, *tc.want.Run), res.body)
			} else {
				assert.JSONEq(t, `{"content":"raw output"}`, res.body)
			}
		})
	}
}

func TestHandleGetLogs_RejectsInvalidExactQuery(t *testing.T) {
	for _, query := range []string{
		"run=0", "stage=&run=0", "stage=plan&stage=review&run=0",
		"stage=../plan&run=0", "stage=plan&run", "stage=plan&run=",
		"stage=plan&run=-1", "stage=plan&run=-0", "stage=plan&run=%2B1",
		"stage=plan&run=+1", "stage=plan&run=1.5", "stage=plan&run=auto",
		"stage=plan&run=%2B0", "stage=plan&run=-00",
		"stage=plan&run=%201", "stage=plan&run=1%20", "stage=plan&run=1%09",
		"stage=plan&run=1_0", "stage=plan&run=0x10", "stage=plan&run=1e2",
		"stage=plan&run=1%002", "stage=plan&run=%D9%A1",
		"stage=plan&run=%ZZ", "stage=plan&run=0&run=1", "stage=plan&run=0&run=0",
		"stage=plan&run=" + strconv.Itoa(math.MinInt),
		"stage=plan&run=" + strconv.FormatUint(uint64(math.MaxInt)+1, 10),
		"stage=plan&run=99999999999999999999999999999",
		"stage=plan%5Creview&run=0", "stage=plan%00review&run=0",
		"stage_only=true", "stage=plan&stage_only=false", "stage=plan&stage_only=true&run=0",
		"stage=plan&stage_only=true&stage_only=true", "stage=plan&stage=plan&stage_only=true",
	} {
		t.Run(query, func(t *testing.T) {
			srv := startHandlerTestServer(t, &mockService{logsFn: func(LogQuery) (string, error) {
				t.Error("invalid exact request reached the service")
				return "wrong output", nil
			}})
			res := get(t, srv, "/api/tickets/t-001/logs?"+query)
			assert.Equal(t, http.StatusBadRequest, res.statusCode)
			switch query {
			case "stage=plan&run=0&run=1":
				assert.JSONEq(t, `{"error":"Pass run exactly once as a non-negative integer"}`, res.body)
			case "stage=plan&stage=review&run=0":
				assert.JSONEq(t, `{"error":"run requires exactly one valid stage parameter"}`, res.body)
			}
		})
	}
}

// --- GET /api/tickets/{id}/activity ---

func TestHandleGetActivityTailBytes(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  int
		valid bool
	}{
		{raw: "", valid: true}, {raw: "?log_tail_bytes=0", valid: true},
		{raw: "?log_tail_bytes=262144", want: 262144, valid: true},
		{raw: "?log_tail_bytes=1048576", want: 1048576, valid: true},
		{raw: "?log_tail_bytes=-1"}, {raw: "?log_tail_bytes=1048577"},
		{raw: "?log_tail_bytes=abc"}, {raw: "?log_tail_bytes=1.5"},
		{raw: "?log_tail_bytes="}, {raw: "?log_tail_bytes=9999999999999999999999999"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			called := false
			srv := startHandlerTestServer(t, &mockService{activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				called = true
				assert.Equal(t, tc.want, q.LogTailBytes)
				return ActivityInfo{Source: "log", Content: "suffix", ContentStart: 100, ContentSize: 106, ContentTruncated: true, ETag: `"tail"`}, nil
			}})
			res := getWithHeaders(t, srv, "/api/tickets/t-001/activity"+tc.raw, nil)
			if !tc.valid {
				assert.Equal(t, http.StatusBadRequest, res.statusCode)
				assert.False(t, called)
				return
			}
			assert.True(t, called)
			assert.Equal(t, http.StatusOK, res.statusCode)
			assert.Contains(t, res.body, `"content_start":100`)
			assert.Contains(t, res.body, `"content_size":106`)
			assert.Contains(t, res.body, `"content_truncated":true`)
			assert.Equal(t, `"tail"`, res.etag)
		})
	}
}

func TestHandleGetActivity(t *testing.T) {
	page := func(q ActivityQuery) (ActivityInfo, error) {
		read := logfmt.Event{Kind: "tool", Tool: "Read", ResultState: logfmt.ResultOK, Result: strings.Repeat("sample", 100)}
		info := ActivityInfo{Source: "events", ETag: `"snapshot"`, Tape: &logfmt.Tape{
			Totals: logfmt.Usage{Input: 42}, Events: []logfmt.Event{
				{Kind: "model"}, {Kind: "text", Text: "note"}, read, read, read, {Kind: "text", Text: "last"},
			},
		}}
		info.TrimEvents(q)
		return info, nil
	}
	cases := []struct {
		name       string
		query      string
		headers    map[string]string
		activityFn func(q ActivityQuery) (ActivityInfo, error)
		wantStatus int
		wantETag   string
		assert     func(t *testing.T, body string)
	}{
		{
			name: "defer large captures by absolute position", query: "?limit=2&results=defer", activityFn: page,
			wantStatus: http.StatusOK, wantETag: `"snapshot"`,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.Equal(t, []int{4}, got.DeferredResults)
				assert.Empty(t, got.Tape.Events[0].Result)
				assert.Equal(t, logfmt.ResultOK, got.Tape.Events[0].ResultState)
			},
		},
		{
			name: "retrieve one capture", query: "?limit=1&before=5", activityFn: page,
			headers: map[string]string{"If-Match": `"snapshot"`}, wantStatus: http.StatusOK, wantETag: `"snapshot"`,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				require.Len(t, got.Tape.Events, 1)
				assert.Equal(t, 4, got.Offset)
				assert.Equal(t, strings.Repeat("sample", 100), got.Tape.Events[0].Result)
			},
		},
		{
			name: "last events retain absolute positions and totals", query: "?limit=2", activityFn: page,
			wantStatus: http.StatusOK, wantETag: `"snapshot"`,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				require.Len(t, got.Tape.Events, 2)
				assert.Equal(t, "last", got.Tape.Events[1].Text)
				assert.Equal(t, 42, got.Tape.Totals.Input)
				assert.Equal(t, 4, got.Offset)
				assert.Equal(t, 2, got.PriorReads)
				assert.Equal(t, 1, got.StepStart)
			},
		},
		{
			name: "earlier page excludes before", query: "?limit=200&before=4", activityFn: page,
			headers: map[string]string{"If-Match": `"snapshot"`}, wantStatus: http.StatusOK, wantETag: `"snapshot"`,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				require.Len(t, got.Tape.Events, 4)
				assert.Zero(t, got.Offset)
				assert.Equal(t, "note", got.Tape.Events[1].Text)
			},
		},
		{
			name: "changed snapshot cannot supply an earlier page", query: "?limit=200&before=4", activityFn: page,
			headers: map[string]string{"If-Match": `"old"`}, wantStatus: http.StatusPreconditionFailed,
		},
		{name: "zero limit", query: "?limit=0", wantStatus: http.StatusBadRequest},
		{name: "missing validator", query: "?limit=200&before=4", wantStatus: http.StatusBadRequest},
		{name: "conflicting cursors", query: "?limit=200&after=2", wantStatus: http.StatusBadRequest},
		{
			name:  "structured tape",
			query: "?stage=review&run=1",
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				assert.Equal(t, "t-001", q.ID)
				assert.Equal(t, "review", q.Stage)
				assert.Equal(t, 1, q.Run)
				return ActivityInfo{
					Source: "events", Stage: q.Stage, Run: q.Run,
					Tape: &logfmt.Tape{Version: logfmt.TapeVersion, Agent: "claude"},
				}, nil
			},
			wantStatus: http.StatusOK,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.Equal(t, "events", got.Source)
				assert.Equal(t, 1, got.Run)
				assert.False(t, got.Live)
				require.NotNil(t, got.Tape)
				assert.Equal(t, "claude", got.Tape.Agent)
			},
		},
		{
			name:  "plaintext fallback marked stale",
			query: "?stage=review&run=0",
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				return ActivityInfo{Source: "log", Stage: q.Stage, Run: q.Run, Stale: true, Content: "raw log"}, nil
			},
			wantStatus: http.StatusOK,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.Equal(t, "log", got.Source)
				assert.True(t, got.Stale)
				assert.Equal(t, "raw log", got.Content)
				assert.Nil(t, got.Tape)
			},
		},
		{
			name:  "a live run carries its cursor and validator",
			query: "?stage=review&run=2&after=7",
			headers: map[string]string{
				"If-None-Match": `"prev"`,
			},
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				assert.Equal(t, 7, q.After)
				assert.Equal(t, `"prev"`, q.IfNoneMatch)
				return ActivityInfo{
					Source: "events", Stage: q.Stage, Run: q.Run, Live: true, Offset: 5,
					Tape: &logfmt.Tape{Version: logfmt.TapeVersion, Agent: "claude"},
					ETag: `"next"`,
				}, nil
			},
			wantStatus: http.StatusOK,
			wantETag:   `"next"`,
			assert: func(t *testing.T, body string) {
				assert.Contains(t, body, `"live":true`)
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.Equal(t, 5, got.Offset)
			},
		},
		{
			name:  "a live run with nothing written yet is an empty 200",
			query: "?stage=review&run=0",
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				return ActivityInfo{Source: "log", Stage: q.Stage, Run: q.Run, Live: true}, nil
			},
			wantStatus: http.StatusOK,
			assert: func(t *testing.T, body string) {
				var got ActivityInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.True(t, got.Live)
				assert.Empty(t, got.Content)
				assert.Nil(t, got.Tape)
			},
		},
		{
			name:    "an unchanged transcript is 304 with the validator",
			query:   "?stage=review&run=1",
			headers: map[string]string{"If-None-Match": `"same"`},
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				assert.Equal(t, `"same"`, q.IfNoneMatch)
				return ActivityInfo{NotModified: true, ETag: `"same"`}, nil
			},
			wantStatus: http.StatusNotModified,
			wantETag:   `"same"`,
			assert: func(t *testing.T, body string) {
				assert.Empty(t, body)
			},
		},
		{
			name:  "run defaults to zero",
			query: "?stage=review",
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				assert.Equal(t, 0, q.Run)
				assert.Equal(t, 0, q.After)
				return ActivityInfo{Source: "log", Run: q.Run}, nil
			},
			wantStatus: http.StatusOK,
		},
		{
			name:  "path traversal is stripped to a basename",
			query: "?stage=../../etc/passwd",
			activityFn: func(q ActivityQuery) (ActivityInfo, error) {
				assert.Equal(t, "passwd", q.Stage)
				return ActivityInfo{}, ErrLogNotFound
			},
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "unknown ticket",
			query:      "?stage=review",
			activityFn: func(ActivityQuery) (ActivityInfo, error) { return ActivityInfo{}, ErrTicketNotFound },
			wantStatus: http.StatusNotFound,
		},
		{
			name:  "negative run is rejected before the service is reached",
			query: "?stage=review&run=-1",
			activityFn: func(ActivityQuery) (ActivityInfo, error) {
				t.Fatal("service must not be called for an invalid run")
				return ActivityInfo{}, nil
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:  "non-integer run is rejected before the service is reached",
			query: "?stage=review&run=abc",
			activityFn: func(ActivityQuery) (ActivityInfo, error) {
				t.Fatal("service must not be called for an invalid run")
				return ActivityInfo{}, nil
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:  "negative after is rejected before the service is reached",
			query: "?stage=review&after=-1",
			activityFn: func(ActivityQuery) (ActivityInfo, error) {
				t.Fatal("service must not be called for an invalid cursor")
				return ActivityInfo{}, nil
			},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startHandlerTestServer(t, &mockService{activityFn: tc.activityFn})
			res := getWithHeaders(t, srv, "/api/tickets/t-001/activity"+tc.query, tc.headers)
			assert.Equal(t, tc.wantStatus, res.statusCode)
			assert.Equal(t, tc.wantETag, res.etag)
			if tc.assert != nil {
				tc.assert(t, res.body)
			}
		})
	}
}

// --- GET /api/stats ---

func TestHandleGetStats(t *testing.T) {
	cases := []struct {
		name       string
		query      string
		wantStatus int
		wantQuery  *StatsQuery
		assert     func(t *testing.T, body string)
	}{
		{
			name:       "default range",
			query:      "",
			wantStatus: http.StatusOK,
			wantQuery:  &StatsQuery{Days: 98},
			assert: func(t *testing.T, body string) {
				var got StatsInfo
				require.NoError(t, json.Unmarshal([]byte(body), &got))
				assert.Equal(t, 12, got.Totals.Shipped)
				assert.Equal(t, 2, got.Live.Running)

				// Decoded as a map rather than back into the same struct, so the
				// wire names the page reads are pinned by something other than the
				// tags that wrote them.
				var raw map[string]any
				require.NoError(t, json.Unmarshal([]byte(body), &raw))
				totals, _ := raw["totals"].(map[string]any)
				assert.Equal(t, float64(1300), totals["tokens_in"])
				assert.Equal(t, float64(200), totals["tokens_out"])
				assert.Equal(t, float64(50), totals["tokens_cache_create"])
				assert.Equal(t, float64(250), totals["tokens_cache_read"])
				buckets, _ := raw["buckets"].([]any)
				require.Len(t, buckets, 1)
				bucket, _ := buckets[0].(map[string]any)
				assert.Equal(t, "2026-08-09", bucket["start"])
				assert.Equal(t, float64(1300), bucket["tokens_in"])
				assert.Equal(t, float64(200), bucket["tokens_out"])
				assert.Equal(t, float64(50), bucket["tokens_cache_create"])
				assert.Equal(t, float64(250), bucket["tokens_cache_read"])
			},
		},
		{
			name:       "range and filters reach the service",
			query:      "?range=30d&project=kontora&pipeline=default&field=test%2Fready",
			wantStatus: http.StatusOK,
			wantQuery:  &StatsQuery{Days: 35, Project: "kontora", Pipeline: "default", Field: "test/ready"},
		},
		{
			name:       "all range",
			query:      "?range=all",
			wantStatus: http.StatusOK,
			wantQuery:  &StatsQuery{Days: 182},
		},
		{
			// The short windows are cut to the day, not rounded up to whole weeks
			// the way the longer ones are.
			name:       "one day range",
			query:      "?range=1d",
			wantStatus: http.StatusOK,
			wantQuery:  &StatsQuery{Days: 1},
		},
		{
			name:       "one week range",
			query:      "?range=1w",
			wantStatus: http.StatusOK,
			wantQuery:  &StatsQuery{Days: 7},
		},
		{
			name:       "unknown range is rejected before aggregating",
			query:      "?range=bogus",
			wantStatus: http.StatusBadRequest,
		},
		{
			// Each distinct pair keys a cached payload, so an unbounded name is
			// a way to mint entries, not a project anyone configured.
			name:       "an over-long filter is rejected before aggregating",
			query:      "?range=30d&project=" + strings.Repeat("A", 129),
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen *StatsQuery
			svc := &mockService{statsFn: func(q StatsQuery) (StatsInfo, error) {
				seen = &q
				counts := stats.TokenCounts{
					TokensIn: 1300, TokensOut: 200, TokensCacheCreate: 50, TokensCacheRead: 250,
				}
				return StatsInfo{
					Buckets: []stats.Bucket{{Start: "2026-08-09", Done: 3, TokenCounts: counts}},
					Totals:  stats.Totals{Shipped: 12, TokenCounts: counts},
					Live:    stats.Live{Running: 2, Slots: 3},
				}, nil
			}}
			srv := startHandlerTestServer(t, svc)
			res := get(t, srv, "/api/stats"+tc.query)
			assert.Equal(t, tc.wantStatus, res.statusCode)
			assert.Equal(t, tc.wantQuery, seen)
			if tc.assert != nil {
				tc.assert(t, res.body)
			}
		})
	}
}

// --- GET /api/config ---

func TestHandleConfig(t *testing.T) {
	svc := &mockService{
		configInfo: ConfigInfo{
			Theme:     "dark",
			Revision:  42,
			Pipelines: []string{"default", "review"},
			Agents:    []string{"opus", "sonnet"},
			AgentInfos: []AgentInfo{
				{Name: "opus", Model: "claude-opus-4-6", Effort: "high"},
				{Name: "sonnet", Model: "", Effort: ""},
			},
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/config")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var cfg ConfigInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &cfg))
	assert.Equal(t, "dark", cfg.Theme)
	assert.Equal(t, int64(42), cfg.Revision)
	assert.Contains(t, res.body, `"theme":"dark"`)
	assert.Equal(t, []string{"default", "review"}, cfg.Pipelines)
	assert.Equal(t, []string{"opus", "sonnet"}, cfg.Agents, "the legacy agent name list remains in the response")
	assert.Equal(t, []AgentInfo{
		{Name: "opus", Model: "claude-opus-4-6", Effort: "high"},
		{Name: "sonnet", Model: "", Effort: ""},
	}, cfg.AgentInfos)
	assert.Contains(t, res.body, `"model":"","effort":""`, "empty effective defaults must be explicit JSON strings")
}

// --- GET/PUT /api/config/raw ---

func TestHandleGetRawConfig(t *testing.T) {
	svc := &mockService{rawConfig: "tickets_dir: ~/x\nmax_concurrent_agents: 2\n"}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/config/raw")
	assert.Equal(t, http.StatusOK, res.statusCode)

	var body struct {
		Content string `json:"content"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &body))
	assert.Equal(t, "tickets_dir: ~/x\nmax_concurrent_agents: 2\n", body.Content)
}

func TestHandleGetRawConfig_NoPath(t *testing.T) {
	svc := &mockService{rawConfigErr: ErrConfigPathNotSet}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/config/raw")
	assert.Equal(t, http.StatusNotImplemented, res.statusCode)
}

func TestHandlePutRawConfig_NoPath(t *testing.T) {
	svc := &mockService{
		putRawConfigFn: func(_ string) error { return ErrConfigPathNotSet },
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/config/raw", `{"content":"max_concurrent_agents: 5\n"}`)
	assert.Equal(t, http.StatusNotImplemented, res.statusCode)
}

func TestHandlePutRawConfig_Success(t *testing.T) {
	var got string
	svc := &mockService{
		putRawConfigFn: func(content string) error {
			got = content
			return nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/config/raw", `{"content":"max_concurrent_agents: 5\n"}`)
	assert.Equal(t, http.StatusNoContent, res.statusCode)
	assert.Equal(t, "max_concurrent_agents: 5\n", got)
}

func TestHandlePutRawConfig_Invalid(t *testing.T) {
	svc := &mockService{
		putRawConfigFn: func(_ string) error {
			return fmt.Errorf("%w: bad agent", ErrInvalidConfig)
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := put(t, srv, "/api/config/raw", `{"content":"nonsense"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "invalid config")
}

type conditionalRawConfigService struct {
	*mockService
	putRawConfigIfFn func(content, expected string) error
}

func (m *conditionalRawConfigService) PutRawConfigIf(content, expected string) error {
	return m.putRawConfigIfFn(content, expected)
}

func TestHandlePutRawConfig_ReloadErrorWraps(t *testing.T) {
	reason := fmt.Errorf("reconcile: %w", automation.ErrConflict)
	err := &ConfigSavedReloadError{Err: reason}
	assert.EqualError(t, err, "config saved but reload failed: "+reason.Error())
	assert.ErrorIs(t, err, reason)
	assert.ErrorIs(t, err, automation.ErrConflict)
	var got *ConfigSavedReloadError
	require.ErrorAs(t, fmt.Errorf("apply config: %w", err), &got)
	assert.Same(t, err, got)
}

type configMutationOutcome struct {
	name string
	err  error
	want int
	code string
}

func configMutationOutcomes() []configMutationOutcome {
	reloadFailure := &ConfigSavedReloadError{Err: errors.New("reload unavailable")}
	reloadConflict := &ConfigSavedReloadError{Err: fmt.Errorf("reconcile: %w", automation.ErrConflict)}
	return []configMutationOutcome{
		{name: "success", want: http.StatusNoContent},
		{name: "no path", err: ErrConfigPathNotSet, want: http.StatusNotImplemented},
		{name: "invalid", err: fmt.Errorf("%w: bad agent", ErrInvalidConfig), want: http.StatusBadRequest},
		{name: "pre-write conflict", err: fmt.Errorf("%w: config changed", automation.ErrConflict), want: http.StatusConflict},
		{name: "write failure", err: errors.New("write unavailable"), want: http.StatusInternalServerError},
		{name: "reload failure", err: reloadFailure, want: http.StatusInternalServerError, code: "config_saved_reload_failed"},
		{name: "reload conflict", err: reloadConflict, want: http.StatusInternalServerError, code: "config_saved_reload_failed"},
		{name: "wrapped reload conflict", err: fmt.Errorf("apply config: %w", reloadConflict), want: http.StatusInternalServerError, code: "config_saved_reload_failed"},
	}
}

func TestHandlePutRawConfig_Outcomes(t *testing.T) {
	for _, conditional := range []bool{false, true} {
		for _, tc := range configMutationOutcomes() {
			t.Run(fmt.Sprintf("conditional=%t/%s", conditional, tc.name), func(t *testing.T) {
				calls := 0
				mock := &mockService{putRawConfigFn: func(content string) error {
					assert.False(t, conditional, "conditional writes must not fall back to unconditional writes")
					assert.Equal(t, "updated", content)
					calls++
					return tc.err
				}}
				var svc TicketService = mock
				body := `{"content":"updated"}`
				if conditional {
					svc = &conditionalRawConfigService{mockService: mock, putRawConfigIfFn: func(content, expected string) error {
						assert.Equal(t, "updated", content)
						assert.Equal(t, "original", expected)
						calls++
						return tc.err
					}}
					body = `{"content":"updated","expected_content":"original"}`
				}
				srv := startHandlerTestServer(t, svc)
				res := put(t, srv, "/api/config/raw", body)
				assert.Equal(t, tc.want, res.statusCode)
				assert.Equal(t, 1, calls)
				if tc.err == nil {
					assert.Empty(t, res.body)
					return
				}
				want := map[string]string{"error": tc.err.Error()}
				if tc.code != "" {
					want["code"] = tc.code
				}
				var got map[string]string
				require.NoError(t, json.Unmarshal([]byte(res.body), &got))
				assert.Equal(t, want, got)
				assert.Equal(t, "application/json", res.contentType)
			})
		}
	}
}

func TestHandlePutRawConfig_ConditionalUnavailable(t *testing.T) {
	svc := &mockService{putRawConfigFn: func(string) error {
		t.Error("conditional write must not fall back to unconditional write")
		return nil
	}}
	srv := startHandlerTestServer(t, svc)
	res := put(t, srv, "/api/config/raw", `{"content":"updated","expected_content":"original"}`)
	assert.Equal(t, http.StatusServiceUnavailable, res.statusCode)
	assert.JSONEq(t, `{"error":"conditional config writes unavailable"}`, res.body)
}

func TestHandlePutRawConfig_BadJSON(t *testing.T) {
	srv := startHandlerTestServer(t, &mockService{})

	res := put(t, srv, "/api/config/raw", `{not json`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "invalid JSON body")
}

func TestHandlePutThemePreference_Validation(t *testing.T) {
	srv := startHandlerTestServer(t, &mockService{putThemeFn: func(string) error {
		t.Error("invalid requests must not call the service")
		return nil
	}})
	const shape = "Send one JSON object up to 4096 bytes with only a string `theme` field."
	const mode = "`theme` must be `system`, `light`, or `dark`."
	for _, tc := range []struct{ name, body, wantError string }{
		{"malformed", `{not json`, shape},
		{"missing", `{}`, shape},
		{"empty", `{"theme":""}`, mode},
		{"null", `{"theme":null}`, shape},
		{"non-string", `{"theme":true}`, shape},
		{"unknown mode", `{"theme":"auto"}`, mode},
		{"uppercase", `{"theme":"Dark"}`, mode},
		{"whitespace", `{"theme":" dark "}`, mode},
		{"wrong field name", `{"Theme":"dark"}`, shape},
		{"extra field", `{"theme":"dark","content":"draft"}`, shape},
		{"extra document", `{"theme":"dark"} {}`, shape},
		{"oversize", `{"theme":"dark"}` + strings.Repeat(" ", 4096), shape},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := put(t, srv, "/api/config/theme", tc.body)
			assert.Equal(t, http.StatusBadRequest, res.statusCode)
			assert.Contains(t, res.body, tc.wantError)
			assert.Equal(t, "application/json", res.contentType)
		})
	}
}

func TestHandlePutThemePreference_Outcomes(t *testing.T) {
	check := func(mode string, tc configMutationOutcome) {
		t.Run(mode+"/"+tc.name, func(t *testing.T) {
			var gotTheme string
			srv := startHandlerTestServer(t, &mockService{putThemeFn: func(theme string) error {
				gotTheme = theme
				return tc.err
			}})
			res := put(t, srv, "/api/config/theme", fmt.Sprintf(`{"theme":%q}`, mode))
			assert.Equal(t, mode, gotTheme)
			assert.Equal(t, tc.want, res.statusCode)
			if tc.err == nil {
				assert.Empty(t, res.body)
				assert.Equal(t, mode, res.headers.Get("X-Kontora-Theme"))
				assert.Equal(t, "42", res.headers.Get("X-Kontora-Config-Revision"))
				return
			}
			assert.Empty(t, res.headers.Get("X-Kontora-Config-Revision"))
			var body map[string]string
			require.NoError(t, json.Unmarshal([]byte(res.body), &body))
			assert.Equal(t, tc.err.Error(), body["error"])
			assert.Equal(t, tc.code, body["code"])
		})
	}
	for _, tc := range configMutationOutcomes() {
		check("dark", tc)
	}
	for _, mode := range []string{"system", "light"} {
		check(mode, configMutationOutcome{name: "success", want: http.StatusNoContent})
	}
}

func TestHandleCreateTicket_WithAgent(t *testing.T) {
	svc := &mockService{
		createFn: func(req CreateTicketRequest) (TicketInfo, error) {
			assert.Equal(t, "opus", req.Agent)
			return TicketInfo{ID: "tst-001", Title: req.Title, Status: "todo", Agent: req.Agent}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket","path":"~/projects/myrepo","agent":"opus"}`)
	assert.Equal(t, http.StatusCreated, res.statusCode)

	var tkt TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &tkt))
	assert.Equal(t, "opus", tkt.Agent)
}

func TestHandleCreateTicket_WithBody(t *testing.T) {
	svc := &mockService{
		createFn: func(req CreateTicketRequest) (TicketInfo, error) {
			assert.Equal(t, "Ticket description here", req.Body)
			return TicketInfo{ID: "tst-001", Title: req.Title, Status: "todo", Path: req.Path, Body: req.Body}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket","path":"~/projects/myrepo","body":"Ticket description here"}`)
	assert.Equal(t, http.StatusCreated, res.statusCode)

	var tkt TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &tkt))
	assert.Equal(t, "Ticket description here", tkt.Body)
}

func TestHandleCreateTicket_UnknownAgent(t *testing.T) {
	svc := &mockService{
		createFn: func(_ CreateTicketRequest) (TicketInfo, error) {
			return TicketInfo{}, fmt.Errorf("%w %q", ErrUnknownAgent, "bad-agent")
		},
	}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets", `{"title":"My ticket","path":"~/projects/myrepo","agent":"bad-agent"}`)
	assert.Equal(t, http.StatusBadRequest, res.statusCode)
	assert.Contains(t, res.body, "unknown agent")
}

func TestHandleInit_WithAgent(t *testing.T) {
	svc := &mockService{}
	svc.initFn = func(_ string, req InitTicketRequest) error {
		assert.Equal(t, "opus", req.Agent)
		return nil
	}
	svc.getTicket = &TicketInfo{ID: "t-001", Kontora: true, Status: "todo", Agent: "opus"}
	srv := startHandlerTestServer(t, svc)

	res := post(t, srv, "/api/tickets/t-001/init", `{"pipeline":"default","path":"~/projects/myrepo","agent":"opus"}`)
	assert.Equal(t, http.StatusOK, res.statusCode)

	var result TicketInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &result))
	assert.Equal(t, "opus", result.Agent)
}

func TestHandleInit_Branch(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantBranch string
		wantBase   *string
	}{
		{
			name:       "base branch is passed through trimmed",
			body:       `{"path":"~/projects/myrepo","base_branch":"  release/next  "}`,
			wantStatus: http.StatusOK,
			wantBase:   new("release/next"),
		},
		{
			name:       "empty base branch clears the saved base",
			body:       `{"path":"~/projects/myrepo","base_branch":""}`,
			wantStatus: http.StatusOK,
			wantBase:   new(""),
		},
		{
			name:       "invalid base branch is rejected",
			body:       `{"path":"~/projects/myrepo","base_branch":"bad branch"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "branch is passed through trimmed",
			body:       `{"pipeline":"default","path":"~/projects/myrepo","branch":"  feat/login  "}`,
			wantStatus: http.StatusOK,
			wantBranch: "feat/login",
		},
		{
			name:       "invalid branch is rejected",
			body:       `{"pipeline":"default","path":"~/projects/myrepo","branch":"bad branch"}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &mockService{}
			var got InitTicketRequest
			svc.initFn = func(_ string, req InitTicketRequest) error {
				got = req
				return nil
			}
			svc.getTicket = &TicketInfo{ID: "t-001", Kontora: true, Status: "todo"}
			srv := startHandlerTestServer(t, svc)

			res := post(t, srv, "/api/tickets/t-001/init", tc.body)
			assert.Equal(t, tc.wantStatus, res.statusCode)
			assert.Equal(t, tc.wantBranch, got.Branch)
			assert.Equal(t, tc.wantBase, got.BaseBranch)
		})
	}
}

// --- GET /api/events (SSE) ---

func TestHandleSSE_StreamsEvents(t *testing.T) {
	broker := NewSSEBroker()
	srv := startHandlerTestServerWithBroker(t, &mockService{}, broker)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/events", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	// Wait for the handler to subscribe to the broker.
	require.Eventually(t, func() bool {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		return len(broker.clients) > 0
	}, time.Second, 5*time.Millisecond)

	// Broadcast an event.
	broker.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "t-001", Status: "in_progress"}})

	// Read the SSE event from the response body.
	scanner := bufio.NewScanner(resp.Body)
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if line == "" {
			break // End of SSE event (blank line delimiter).
		}
	}

	require.Len(t, lines, 3) // "event: ...", "data: ...", ""
	assert.Equal(t, "event: ticket_updated", lines[0])
	assert.True(t, strings.HasPrefix(lines[1], "data: "))

	var tkt TicketInfo
	require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &tkt))
	assert.Equal(t, "t-001", tkt.ID)
	assert.Equal(t, "in_progress", tkt.Status)
}

// The event types handleSSE does not serialise as a bare TicketInfo.
func TestHandleSSE_EventPayloads(t *testing.T) {
	tests := []struct {
		name  string
		event TicketEvent
		want  string
	}{
		{
			name: "a plannotator event names its ticket and outcome",
			event: TicketEvent{
				Type:    "plannotator_finished",
				Ticket:  TicketInfo{ID: "t-001"},
				Outcome: PlannotatorOutcomeRework,
			},
			want: `{"ticket_id":"t-001","outcome":"rework","message":""}`,
		},
		{
			// A zero TicketInfo would read as an event about a ticket with an
			// empty id. The reload is about the config, not a ticket.
			name:  "a config reload carries no ticket",
			event: TicketEvent{Type: "config_reloaded"},
			want:  `{}`,
		},
		{
			name:  "plugin invalidation has no ticket payload",
			event: TicketEvent{Type: "plugins_updated"},
			want:  `{}`,
		},
		{
			name:  "companion invalidation has no ticket or inbox payload",
			event: TicketEvent{Type: "companion_updated", Ticket: TicketInfo{ID: "not-in-payload"}},
			want:  `{}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			broker := NewSSEBroker()
			srv := startHandlerTestServerWithBroker(t, &mockService{}, broker)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/events", nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			require.Eventually(t, func() bool {
				broker.mu.Lock()
				defer broker.mu.Unlock()
				return len(broker.clients) > 0
			}, time.Second, 5*time.Millisecond)

			broker.Broadcast(tc.event)

			scanner := bufio.NewScanner(resp.Body)
			var lines []string
			for scanner.Scan() {
				line := scanner.Text()
				lines = append(lines, line)
				if line == "" {
					break
				}
			}
			require.Len(t, lines, 3)
			assert.Equal(t, "event: "+tc.event.Type, lines[0])
			assert.JSONEq(t, tc.want, strings.TrimPrefix(lines[1], "data: "))
		})
	}
}

func TestHandleSSE_Disconnect(t *testing.T) {
	broker := NewSSEBroker()
	srv := startHandlerTestServerWithBroker(t, &mockService{}, broker)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/events", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	// Wait for the handler to subscribe.
	require.Eventually(t, func() bool {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		return len(broker.clients) > 0
	}, time.Second, 5*time.Millisecond)

	// Cancel context to simulate client disconnect.
	cancel()
	resp.Body.Close()

	// Give the handler time to clean up.
	require.Eventually(t, func() bool {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		return len(broker.clients) == 0
	}, time.Second, 5*time.Millisecond)

	// Broadcast should not panic after client disconnects.
	broker.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "t-001"}})
}

// --- POST /api/tickets/{id}/plannotator-review and -annotate ---

func TestHandlePlannotator(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		wantStatus   int
		wantContains string
	}{
		{name: "accepted", err: nil, wantStatus: http.StatusAccepted},
		{name: "not found", err: ErrTicketNotFound, wantStatus: http.StatusNotFound, wantContains: "ticket not found"},
		{name: "in flight", err: ErrPlannotatorInFlight, wantStatus: http.StatusConflict, wantContains: "already open for this ticket"},
		{name: "invalid state", err: ErrInvalidState, wantStatus: http.StatusConflict, wantContains: "invalid state"},
		{name: "binary missing", err: ErrPlannotatorBinary, wantStatus: http.StatusInternalServerError, wantContains: "plannotator not installed"},
		{name: "other error", err: fmt.Errorf("disk on fire"), wantStatus: http.StatusInternalServerError, wantContains: "disk on fire"},
	}

	for _, endpoint := range []string{"plannotator-review", "plannotator-annotate"} {
		for _, tc := range tests {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				pass := func(id string) error {
					assert.Equal(t, "t-001", id)
					return tc.err
				}
				svc := &mockService{}
				if endpoint == "plannotator-review" {
					svc.reviewFn = pass
				} else {
					svc.annotateFn = pass
				}
				srv := startHandlerTestServer(t, svc)

				res := post(t, srv, "/api/tickets/t-001/"+endpoint, "")
				assert.Equal(t, tc.wantStatus, res.statusCode)
				if tc.wantContains != "" {
					assert.Contains(t, res.body, tc.wantContains)
				}
			})
		}
	}
}

// --- helpers ---

type httpResult struct {
	statusCode  int
	contentType string
	etag        string
	headers     http.Header
	body        string
}

func startHandlerTestServer(t *testing.T, svc TicketService) *Server {
	t.Helper()
	return startHandlerTestServerWithBroker(t, svc, NewSSEBroker())
}

func startHandlerTestServerWithBroker(t *testing.T, svc TicketService, broker *SSEBroker) *Server {
	t.Helper()
	return startTestServer(t, svc, broker, "", tmux.DefaultSessionName)
}

func get(t *testing.T, srv *Server, path string) httpResult {
	t.Helper()
	return getWithHeaders(t, srv, path, nil)
}

func getWithHeaders(t *testing.T, srv *Server, path string, headers map[string]string) httpResult {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s%s", srv.Addr(), path), nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{
		statusCode:  resp.StatusCode,
		contentType: resp.Header.Get("Content-Type"),
		etag:        resp.Header.Get("ETag"),
		headers:     resp.Header,
		body:        string(body),
	}
}

func put(t *testing.T, srv *Server, path string, jsonBody string) httpResult {
	t.Helper()
	var bodyReader io.Reader
	if jsonBody != "" {
		bodyReader = strings.NewReader(jsonBody)
	}
	req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("http://%s%s", srv.Addr(), path), bodyReader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), headers: resp.Header, body: string(body)}
}

func patch(t *testing.T, srv *Server, path string, jsonBody string) httpResult {
	t.Helper()
	var bodyReader io.Reader
	if jsonBody != "" {
		bodyReader = strings.NewReader(jsonBody)
	}
	req, err := http.NewRequest(http.MethodPatch, fmt.Sprintf("http://%s%s", srv.Addr(), path), bodyReader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

func postMultipart(t *testing.T, srv *Server, path string, files map[string][]byte) httpResult {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for name, content := range files {
		part, err := w.CreateFormFile("files", name)
		require.NoError(t, err)
		_, err = part.Write(content)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s%s", srv.Addr(), path), &buf)
	require.NoError(t, err)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-Kontora-Confirm", "upload-tickets")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

func post(t *testing.T, srv *Server, path string, jsonBody string) httpResult {
	t.Helper()
	var bodyReader io.Reader
	if jsonBody != "" {
		bodyReader = strings.NewReader(jsonBody)
	}
	resp, err := http.Post(fmt.Sprintf("http://%s%s", srv.Addr(), path), "application/json", bodyReader)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

func del(t *testing.T, srv *Server, path string) httpResult {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, fmt.Sprintf("http://%s%s", srv.Addr(), path), nil)
	require.NoError(t, err)
	req.Header.Set("X-Kontora-Confirm", "delete-ticket-file")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

func delNoConfirm(t *testing.T, srv *Server, path string) httpResult {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, fmt.Sprintf("http://%s%s", srv.Addr(), path), nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

// --- relation endpoints ---

func TestHandleRelations(t *testing.T) {
	cases := []struct {
		name string
		path string
		// put is set for the child-order route, which replaces a list rather
		// than adding one edge.
		put        bool
		body       string
		relationFn func(verb, id string, related []string) error
		wantStatus int
		wantCall   string
	}{
		{
			name:       "dep passes the single id through",
			path:       "/api/tickets/t-001/dep",
			body:       `{"related":["t-002"]}`,
			wantStatus: http.StatusOK,
			wantCall:   "dep t-001 t-002",
		},
		{
			name:       "undep passes the single id through",
			path:       "/api/tickets/t-001/undep",
			body:       `{"related":["t-002"]}`,
			wantStatus: http.StatusOK,
			wantCall:   "undep t-001 t-002",
		},
		{
			name:       "link passes every id through",
			path:       "/api/tickets/t-001/link",
			body:       `{"related":["t-002","t-003"]}`,
			wantStatus: http.StatusOK,
			wantCall:   "link t-001 t-002,t-003",
		},
		{
			name:       "unlink passes every id through",
			path:       "/api/tickets/t-001/unlink",
			body:       `{"related":["t-002"]}`,
			wantStatus: http.StatusOK,
			wantCall:   "unlink t-001 t-002",
		},
		{
			name:       "an empty related list is refused",
			path:       "/api/tickets/t-001/link",
			body:       `{"related":[]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "an empty id is refused",
			path:       "/api/tickets/t-001/link",
			body:       `{"related":[""]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a dependency relates exactly two tickets",
			path:       "/api/tickets/t-001/dep",
			body:       `{"related":["t-002","t-003"]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid JSON is refused",
			path:       "/api/tickets/t-001/dep",
			body:       `{bad json}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "an unknown ticket is a 404",
			path:       "/api/tickets/t-001/dep",
			body:       `{"related":["ghost"]}`,
			relationFn: func(string, string, []string) error { return ErrTicketNotFound },
			wantStatus: http.StatusNotFound,
			wantCall:   "dep t-001 ghost",
		},
		{
			name:       "a refused cycle is a 409",
			path:       "/api/tickets/t-001/dep",
			body:       `{"related":["t-002"]}`,
			relationFn: func(string, string, []string) error { return ErrInvalidState },
			wantStatus: http.StatusConflict,
			wantCall:   "dep t-001 t-002",
		},
		{
			name:       "parent names the epic",
			path:       "/api/tickets/t-001/parent",
			body:       `{"parent":"epc-100"}`,
			wantStatus: http.StatusOK,
			wantCall:   "parent t-001 epc-100",
		},
		{
			name:       "an empty parent is refused",
			path:       "/api/tickets/t-001/parent",
			body:       `{"parent":""}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a nested epic is a 409",
			path:       "/api/tickets/t-001/parent",
			body:       `{"parent":"epc-100"}`,
			relationFn: func(string, string, []string) error { return ErrInvalidState },
			wantStatus: http.StatusConflict,
			wantCall:   "parent t-001 epc-100",
		},
		{
			name:       "unparent takes no body",
			path:       "/api/tickets/t-001/unparent",
			wantStatus: http.StatusOK,
			wantCall:   "unparent t-001 ",
		},
		{
			name:       "the child order is replaced whole",
			path:       "/api/tickets/epc-100/children",
			put:        true,
			body:       `{"children":["t-002","t-001"]}`,
			wantStatus: http.StatusOK,
			wantCall:   "children epc-100 t-002,t-001",
		},
		{
			name:       "an empty child order clears it",
			path:       "/api/tickets/epc-100/children",
			put:        true,
			body:       `{"children":[]}`,
			wantStatus: http.StatusOK,
			wantCall:   "children epc-100 ",
		},
		{
			name:       "an empty child id is refused",
			path:       "/api/tickets/epc-100/children",
			put:        true,
			body:       `{"children":["t-002",""]}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &mockService{
				tickets:    []TicketInfo{{ID: "t-001", Status: "todo"}, {ID: "epc-100", Status: "open", Kind: "epic"}},
				relationFn: tc.relationFn,
			}
			srv := startHandlerTestServer(t, svc)

			send := post
			if tc.put {
				send = put
			}
			res := send(t, srv, tc.path, tc.body)
			assert.Equal(t, tc.wantStatus, res.statusCode)
			if tc.wantCall == "" {
				assert.Empty(t, svc.relationCalls, "a rejected request must not reach the service")
				return
			}
			assert.Equal(t, []string{tc.wantCall}, svc.relationCalls)
		})
	}
}
