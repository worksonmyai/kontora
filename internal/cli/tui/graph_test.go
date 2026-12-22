package tui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func tuiGraphTicket() web.TicketInfo {
	return web.TicketInfo{ID: "graph", Title: "Graph work", Kontora: true, Status: "paused", Stage: "work", Body: "ticket body",
		GraphDefinition: &app.GraphDefinitionView{Version: 2, Entry: "work", Nodes: []app.GraphNodeView{{ID: "unused", Type: "agent", Template: "code"}, {ID: "work", Type: "agent", Template: "code"}}},
		GraphExecution:  &app.GraphExecutionView{ExecutionID: "exec", CurrentNode: "work", CurrentTemplate: "code", Visit: 2, VisitID: "exec.2", Loops: []app.GraphLoopView{{NodeID: "again", Used: 1, Max: 2}}, Transitions: []ticket.GraphTransition{{From: "again", Port: "repeat", To: "work", Revision: 4}}},
		History:         []web.HistoryInfo{{Stage: "work", Run: 0, NodeVisitID: "exec.1", VisitAttempt: 1}, {Stage: "work", Run: 1, NodeVisitID: "exec.1", VisitAttempt: 2}, {Stage: "work", Run: 2, NodeVisitID: "exec.2", VisitAttempt: 1}}}
}

func TestGraphDetailActualExecutionAndVisitNavigation(t *testing.T) {
	info := tuiGraphTicket()
	m := newDetailModel(info, 160, 60)
	assert.Contains(t, m.View(), "exec.2 · attempt 1")
	assert.Contains(t, m.ticketContent(), "again.repeat -> work")
	assert.Contains(t, m.ticketContent(), "loop again: 1 / 2")
	m.ticket.GraphExecution.Loops[0].Max = 0
	assert.Contains(t, m.ticketContent(), "loop again: 1 / unknown")
	assert.NotContains(t, m.View(), "unused ->")
	assert.False(t, canSkipStage(info))
	require.Len(t, m.logTargets, 3)
	for i, target := range m.logTargets {
		assert.Equal(t, "work", target.stage)
		assert.Equal(t, i, target.run)
	}
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	request := cmd().(fetchLogsRequest)
	assert.Equal(t, 1, request.target.run)
	assert.True(t, request.target.graph)
	assert.Contains(t, m.selectedLogTarget().label, "visit exec.1 · attempt 2")
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	assert.Equal(t, 2, cmd().(fetchLogsRequest).target.run)
	assert.Contains(t, m.selectedLogTarget().label, "visit exec.2 · attempt 1")
}

func TestGraphTUISkipShortcutDirectsOperatorsToCLI(t *testing.T) {
	for _, tc := range []struct {
		name       string
		active     bool
		wait       *ticket.WorkflowWait
		needsPause bool
	}{
		{name: "active execution", active: true, needsPause: true},
		{name: "armed wait", wait: &ticket.WorkflowWait{Kind: "human"}, needsPause: true},
		{name: "disarmed wait", wait: &ticket.WorkflowWait{Kind: "human", Disarmed: true}},
		{name: "paused execution"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := tuiGraphTicket()
			info.ExecutionActive = tc.active
			info.GraphExecution.Wait = tc.wait
			src := &mockSource{connected: true}
			m := newModel(src)
			m.list.width, m.list.height = 160, 60
			m.list.setTickets([]web.TicketInfo{info}, 0)
			require.NotNil(t, m.list.selected())
			m.detail = newDetailModel(info, 160, 60)
			key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}
			for _, view := range []viewState{viewList, viewDetail} {
				m.view = view
				hint := "change graph nodes in CLI"
				if tc.needsPause {
					hint = "pause, wait for execution to stop, then use CLI"
				}
				assert.Contains(t, m.View(), hint)
				assert.NotContains(t, m.View(), "s skip")
				next, cmd := m.Update(key)
				require.Nil(t, cmd)
				updated := next.(model)
				err := updated.list.err
				if view == viewDetail {
					err = updated.detail.err
				}
				assert.ErrorContains(t, err, "kontora skip or kontora set-stage in the CLI")
				if tc.needsPause {
					assert.ErrorContains(t, err, "pause first. Wait for execution to stop")
				} else {
					assert.ErrorContains(t, err, "wait for execution to stop. Use kontora view")
				}
			}
			assert.Empty(t, src.actions)
		})
	}
}

func TestGraphTUIShowsLiveActionLogTarget(t *testing.T) {
	info := tuiGraphTicket()
	info.Status, info.ExecutionActive = "in_progress", true
	info.GraphDefinition.Nodes[1] = app.GraphNodeView{ID: "work", Type: "action", Mode: "ci/package", Timeout: "1m0s"}
	m := newDetailModel(info, 160, 60)
	require.Len(t, m.logTargets, 4)
	target := m.logTargets[3]
	assert.Equal(t, "work", target.stage)
	assert.Contains(t, target.label, "· live")
	assert.Contains(t, m.ticketContent(), "work [action] · mode ci/package · timeout 1m0s")
}

type graphSource struct {
	mockSource
	calls    []int
	restarts int
	logsErr  error
}

func (s *graphSource) FetchLogs(_, _ string) (string, error) {
	return s.logs, s.logsErr
}

func (s *graphSource) FetchRunLogs(_, _ string, run int) (string, error) {
	s.calls = append(s.calls, run)
	return "visit-specific transcript", nil
}
func (s *graphSource) RestartWorkflow(string) error { s.restarts++; return nil }

func TestGraphTUIRestartUsesConfiguredEntryAndRequiresConfirmation(t *testing.T) {
	src := &graphSource{}
	src.connected = true
	m := newModel(src)
	m.view = viewDetail
	m.detail = newDetailModel(tuiGraphTicket(), 160, 60)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	require.Nil(t, cmd)
	m = next.(model)
	assert.True(t, m.detail.choosingEntry)
	assert.Contains(t, m.View(), "fresh execution and counters")
	assert.Zero(t, src.restarts)
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.NoError(t, cmd().(actionResultMsg).err)
	assert.Equal(t, 1, src.restarts)
	assert.False(t, next.(model).detail.choosingEntry)
}

func TestGraphTUIFetchesExactRunAndDropsOvertakenLogResponse(t *testing.T) {
	src := &graphSource{}
	src.connected = true
	m := newModel(src)
	m, cmd := m.openDetail(tuiGraphTicket())
	require.NotNil(t, cmd)
	response := cmd().(logsMsg)
	assert.Equal(t, []int{0}, src.calls)
	m.detail.logStage = 2
	next, _ := m.Update(response)
	assert.Empty(t, next.(model).detail.logContent)
	response = m.fetchLogsCmd(m.detail.ticket.ID, m.detail.selectedLogTarget())().(logsMsg)
	next, _ = m.Update(response)
	assert.Equal(t, "visit-specific transcript", next.(model).detail.logContent)
}

func TestGraphTUIShowsLatestConditionLogWithoutAnAttempt(t *testing.T) {
	info := tuiGraphTicket()
	info.Stage, info.Status = "choose", "in_progress"
	info.Attempt = 2
	info.GraphExecution.CurrentNode = info.Stage
	condition := config.WorkflowNode{ID: "choose", Type: "condition", Command: "test -f ready"}
	plain := config.WorkflowNode{ID: "plain", Type: "condition"}
	graph := &config.WorkflowGraph{Nodes: []config.WorkflowNode{condition, plain}}
	info.GraphDefinition = app.BuildGraphDefinition(graph)
	cfg := &config.Config{TicketsDir: t.TempDir(), LogsDir: t.TempDir(), Pipelines: map[string]config.PipelineDefinition{
		"workflow": {Graph: graph},
	}}
	require.NoError(t, os.WriteFile(filepath.Join(cfg.TicketsDir, "graph.md"), []byte(`---
id: graph
pipeline: workflow
stage: choose
status: in_progress
graph_state: {execution_id: exec, visit: 2, visit_id: exec.2}
---
`), 0o600))
	var out bytes.Buffer
	require.NoError(t, cli.View(cfg, info.ID, &out))
	assert.Contains(t, out.String(), "node:      choose")
	assert.Contains(t, out.String(), "visit:     2 (exec.2)")
	assert.NotContains(t, out.String(), "attempt:")
	logDir := filepath.Join(cfg.LogsDir, info.ID, "conditions")
	require.NoError(t, os.MkdirAll(logDir, 0o700))
	require.NoError(t, os.WriteFile(session.LogPath(cfg.LogsDir, info.ID, "work"), []byte("unrelated log"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "choose.00000000000000000011-a.log"), []byte("evaluation output"), 0o600))

	m := newModel(&fileSource{cfg: cfg})
	m, _ = m.openDetail(info)
	assert.Contains(t, m.detail.View(), "Evaluating")
	assert.NotContains(t, m.detail.View(), "attempt")
	assert.Contains(t, m.detail.ticketContent(), "command test -f ready")
	require.Len(t, m.detail.logTargets, len(info.History)+1)
	m.detail.logStage = len(info.History)
	target := m.detail.selectedLogTarget()
	assert.Equal(t, "choose · latest evaluation", target.label)
	assert.Equal(t, "evaluation output", m.fetchLogsCmd(info.ID, target)().(logsMsg).content)
	require.NoError(t, os.Remove(filepath.Join(logDir, "choose.00000000000000000011-a.log")))
	_, cmd := m.detail.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	request := cmd().(fetchLogsRequest)
	assert.True(t, target.same(request.target))
	assert.Equal(t, "No condition log found.\n", m.fetchLogsCmd(request.id, request.target)().(logsMsg).content)
}

func TestGraphTUIRefreshesSelectedConditionLogOnRetry(t *testing.T) {
	for _, tc := range []struct {
		name, initial string
		logErr        error
	}{
		{"prior output", "first evaluation", nil},
		{"no local log yet", "No condition log found.\n", nil},
		{"no remote log yet", "log not found", errors.New("log not found")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := tuiGraphTicket()
			info.Stage = "choose"
			info.GraphExecution.CurrentNode = info.Stage
			info.GraphDefinition.Nodes = append(info.GraphDefinition.Nodes, app.GraphNodeView{ID: info.Stage, Type: "condition", Command: "test -f ready"})
			src := &graphSource{}
			src.connected, src.logs, src.logsErr = true, tc.initial, tc.logErr
			m := newModel(src)
			m, _ = m.openDetail(info)
			m.detail.logStage = len(info.History)
			runReconcileCmd(&m, applyReconcileMsg(&m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}}))
			require.Equal(t, tc.initial, m.detail.logContent)

			info.Status = "in_progress"
			src.detail = info
			cmd := applyReconcileMsg(&m, taskUpdatedMsg{Type: "ticket_updated", Ticket: info})
			require.Empty(t, m.detail.logContent)
			runReconcileCmd(&m, cmd)
			require.Equal(t, tc.initial, m.detail.logContent)

			src.logs, src.logsErr = "retry output", nil
			cmd = applyReconcileMsg(&m, tickMsg{})
			batch := cmd().(tea.BatchMsg)
			require.Len(t, batch, 3, "config, condition log, next tick")
			runReconcileCmd(&m, batch[1])
			require.Equal(t, "retry output", m.detail.logContent)

			cmd = applyReconcileMsg(&m, tickMsg{})
			older := cmd().(tea.BatchMsg)[1]()
			cmd = applyReconcileMsg(&m, tickMsg{})
			require.Len(t, cmd().(tea.BatchMsg), 2, "do not start another poll while the log read is pending")
			info.Status = "paused"
			src.logs = "retry output with final lines"
			runReconcileCmd(&m, applyReconcileMsg(&m, taskRefreshedMsg{info: info, seq: m.refreshSeq}))
			require.Equal(t, "retry output with final lines", m.detail.logContent)
			applyReconcileMsg(&m, older)
			require.Equal(t, "retry output with final lines", m.detail.logContent)
			require.Equal(t, "choose · latest evaluation", m.detail.selectedLogTarget().label)
			cmd = applyReconcileMsg(&m, tickMsg{})
			require.Len(t, cmd().(tea.BatchMsg), 2, "paused conditions do not poll")
		})
	}
}

func TestGraphCreatePreviewUsesEntryNotFirstDefinitionNode(t *testing.T) {
	info := tuiGraphTicket()
	m := newCreateModel(web.ConfigInfo{Pipelines: []string{"repair"}, PipelineInfos: []web.PipelineInfo{{Name: "repair", GraphDefinition: info.GraphDefinition}}}, 160, 50)
	m.fields[fieldPipeline].SetValue("repair")
	assert.Contains(t, m.View(), "configured entry: work")
	assert.Equal(t, "repair", m.request().Pipeline)
}

func TestArtifactPreviewAndDetail(t *testing.T) {
	info := tuiGraphTicket()
	info.GraphDefinition.Nodes[1] = app.GraphNodeView{ID: "work", Type: "artifact", Title: "Replay", Runtime: "react"}
	info.GraphExecution.WorkResult = &ticket.GraphResult{NodeID: "review", VisitID: "exec.1", InvocationID: "original", Outcome: "complete", Verdict: "approved"}
	m := newCreateModel(web.ConfigInfo{PipelineInfos: []web.PipelineInfo{{Name: "report", GraphDefinition: info.GraphDefinition}}}, 160, 50)
	m.fields[fieldPipeline].SetValue("report")
	assert.Contains(t, m.View(), `artifact · "Replay" runtime react`)
	detail := newDetailModel(info, 160, 60).ticketContent()
	assert.Contains(t, detail, `work [artifact] · "Replay" runtime react`)
	assert.Contains(t, detail, "work: review · visit exec.1 · invocation original · complete · verdict approved")
}

func TestGraphFileLogsNeverSubstituteSharedStageLog(t *testing.T) {
	dir := t.TempDir()
	ticketsDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ticketsDir, "graph.md"), []byte(`---
id: graph
kontora: true
status: paused
stage: work
graph_state:
  execution_id: exec
  visit_id: exec.2
  visit: 2
history:
  - {stage: work, run: 0, node_visit_id: exec.1}
  - {stage: work, run: 1, node_visit_id: exec.1}
  - {stage: work, run: 2, node_visit_id: exec.2}
---
# Graph
`), 0600))
	src := &fileSource{cfg: &config.Config{LogsDir: dir, TicketsDir: ticketsDir}}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "graph"), 0700))
	require.NoError(t, os.WriteFile(session.LogPath(dir, "graph", "work"), []byte("wrong visit"), 0600))
	missing, err := src.FetchRunLogs("graph", "work", 1)
	require.NoError(t, err)
	assert.Contains(t, missing, "No structured record")
	assert.NotContains(t, missing, "wrong visit")
	require.NoError(t, os.WriteFile(session.GraphLogPath(dir, "graph", "work", "exec.2"), []byte("exact check visit"), 0600))
	exact, err := src.FetchRunLogs("graph", "work", 2)
	require.NoError(t, err)
	assert.Equal(t, "exact check visit", exact)
	require.NoError(t, os.WriteFile(session.GraphLogPath(dir, "graph", "work", "exec.1"), []byte("later retry"), 0600))
	stale, err := src.FetchRunLogs("graph", "work", 0)
	require.NoError(t, err)
	assert.Contains(t, stale, "No exact transcript")
	assert.NotContains(t, stale, "later retry\n")
	data, err := json.Marshal(logfmt.Tape{Version: 1, Events: []logfmt.Event{{Kind: "text", Text: "second visit"}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(session.EventsPath(dir, "graph", "work", 2), data, 0600))
	content, err := src.FetchRunLogs("graph", "work", 2)
	require.NoError(t, err)
	assert.Contains(t, content, "second visit")
}
