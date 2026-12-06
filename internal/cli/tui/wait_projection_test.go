package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

func TestDurableWaitDetailDiagnosticsAndReleaseInstructions(t *testing.T) {
	info := tuiGraphTicket()
	info.History[0].RunOutcome = "waiting"
	info.History[1].VisitAttempt = 1
	info.GraphExecution.WakeCount = 2
	info.GraphExecution.Wait = &ticket.WorkflowWait{ID: "wait", Kind: "human", Phase: "pending", Deadline: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), PollCount: 3, Output: "pending sign-off", Next: "Resume review"}
	info.GraphExecution.WaitHistory = []ticket.WorkflowWait{{ID: "past", Kind: "timer", Receipt: &ticket.WorkflowReceipt{ID: "accepted"}}}
	detail := newDetailModel(info, 160, 70)
	require.True(t, isWaiting(info))
	require.Contains(t, detail.logTargets[0].label, "Waiting")
	require.Contains(t, detail.logTargets[1].label, "attempt 1 · continuation")
	require.Contains(t, detail.View(), "Waiting")
	content := detail.ticketContent()
	for _, expected := range []string{"polls 3", "pending sign-off", "deadline: 2026-01-01", "wake count: 2", "Resume review", "kontora release graph --execution-id exec --wait-id wait", "historical wait: past", "receipt: accepted"} {
		require.Contains(t, content, expected)
	}
	require.NotContains(t, detail.hints(), "r retry")
	source := &graphSource{}
	source.connected = true
	m := newModel(source)
	m.view, m.detail = viewDetail, detail
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	require.Nil(t, cmd)
	require.ErrorContains(t, next.(model).detail.err, "workflow is waiting")
}

func TestPluginWaitDetailAndNodeFields(t *testing.T) {
	info := tuiGraphTicket()
	info.GraphDefinition.Nodes = append(info.GraphDefinition.Nodes,
		app.GraphNodeView{ID: "signal", Type: "wait", Mode: "deployment", Environment: "staging"},
		app.GraphNodeView{ID: "ci", Type: "wait", Mode: "github/checks"},
		app.GraphNodeView{ID: "equals", Type: "condition", When: &app.GraphConditionView{Field: "exit_code", Equals: 0}},
		app.GraphNodeView{ID: "not-equals", Type: "condition", When: &app.GraphConditionView{Field: "verdict", NotEquals: "needs review"}},
		app.GraphNodeView{ID: "in", Type: "condition", When: &app.GraphConditionView{Field: "exit_code", In: []any{1, 2}}},
	)
	content := newDetailModel(info, 160, 70).ticketContent()
	for _, want := range []string{
		"work [agent] template=code\n",
		"signal [wait] · mode deployment · environment staging\n",
		"ci [wait] · mode github/checks\n",
		"equals [condition] · when exit_code = 0\n",
		"not-equals [condition] · when verdict != \"needs review\"\n",
		"in [condition] · when exit_code in [1, 2]\n",
	} {
		require.Contains(t, content, want)
	}
}

func TestPluginReleaseTemplateFitsNarrowDetail(t *testing.T) {
	const executionID = "0c7cae79-dcf4-44c8-970c-687d36f6de50"
	const waitID = "201e2e8b-b772-49c3-9324-baf2f35c9ab7"
	info := tuiGraphTicket()
	info.ID = "-graph"
	info.GraphDefinition.Edges = []app.GraphEdgeView{
		{From: app.GraphPortView{Node: "ci", Port: "pass"}, To: "work"},
		{From: app.GraphPortView{Node: "ci", Port: "fail"}, To: "work"},
		{From: app.GraphPortView{Node: "ci", Port: "timeout"}, To: "work"},
	}
	info.GraphExecution.ExecutionID = executionID
	info.GraphExecution.Revision = 42
	info.GraphExecution.Wait = &ticket.WorkflowWait{ID: waitID, NodeID: "ci", Kind: "github/checks", Phase: "pending"}
	detail := newDetailModel(info, 60, 50)
	lines := strings.Split(detail.View(), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	require.Contains(t, strings.Join(lines, "\n"), strings.Join([]string{
		"release template:",
		`  kontora release \`,
		`  --execution-id '` + executionID + `' \`,
		`  --wait-id '` + waitID + `' \`,
		`  --revision 42 \`,
		`  --request-id REQUEST \`,
		`  --reason REASON \`,
		`  --port PORT \`,
		`  -- '-graph'`,
		"ports:     pass, fail, timeout",
		"Choose a listed port for PORT.",
		"Replace REQUEST with a unique request ID.",
		"Replace REASON with a shell-quoted reason.",
	}, "\n"))
}
