package daemon

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestSelectDelivery(t *testing.T) {
	state := &ticket.GraphState{ExecutionID: "current", DefinitionFingerprint: "definition"}
	report := ticket.HistoryEntry{
		WorkflowExecutionID: state.ExecutionID, DefinitionFingerprint: state.DefinitionFingerprint,
		Stage: "push", NodeVisitID: "current.1", InvocationID: "invocation", RunOutcome: ticket.RunOutcomeComplete,
		Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: prTestSHA, Subject: "Deliver change"}},
	}
	verify := report
	verify.Stage, verify.NodeVisitID, verify.InvocationID, verify.Outputs = "verify", "current.2", "later", nil
	latest := verify
	latest.Outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: prTestSHA2, Subject: "Deliver later change"}}
	listOnly := verify
	listOnly.Outputs = &runoutput.Outputs{Pushes: []runoutput.Push{{Repository: "https://github.com/owner/repo", Branch: "topic", SHA: prTestSHA2}}}
	failed := report
	failed.RunOutcome = ticket.RunOutcomeFailed
	failedExit := report
	failedExit.ExitCode = 1
	previous := report
	previous.WorkflowExecutionID = "previous"
	changed := report
	changed.DefinitionFingerprint = "different"
	annotation := report
	annotation.Kind = ticket.KindAnnotation

	for _, tc := range []struct {
		name                 string
		history              []ticket.HistoryEntry
		imported             int
		producer             ticket.HistoryEntry
		wantBadge, wantCheck string
	}{
		{name: "producer", history: []ticket.HistoryEntry{report}, producer: report, wantBadge: prTestSHA, wantCheck: prTestSHA},
		{name: "latest delivery", history: []ticket.HistoryEntry{report, latest}, producer: latest, wantBadge: prTestSHA2, wantCheck: prTestSHA2},
		{name: "intervening executable", history: []ticket.HistoryEntry{report, verify}, producer: verify, wantBadge: prTestSHA},
		{name: "list-only output", history: []ticket.HistoryEntry{report, listOnly}, producer: listOnly, wantBadge: prTestSHA},
		{name: "imported", history: []ticket.HistoryEntry{report, verify}, imported: 1, producer: report},
		{name: "old execution", history: []ticket.HistoryEntry{previous}, producer: previous},
		{name: "different definition", history: []ticket.HistoryEntry{changed}, producer: changed, wantBadge: prTestSHA},
		{name: "annotation", history: []ticket.HistoryEntry{annotation}, producer: annotation},
		{name: "failed outcome", history: []ticket.HistoryEntry{failed}, producer: report},
		{name: "nonzero exit", history: []ticket.HistoryEntry{failedExit}, producer: report},
		{name: "other node", history: []ticket.HistoryEntry{report}, producer: withDeliveryHistoryIdentity(report, "other", report.NodeVisitID, report.InvocationID), wantBadge: prTestSHA},
		{name: "other visit", history: []ticket.HistoryEntry{report}, producer: withDeliveryHistoryIdentity(report, report.Stage, "other", report.InvocationID), wantBadge: prTestSHA},
		{name: "other invocation", history: []ticket.HistoryEntry{report}, producer: withDeliveryHistoryIdentity(report, report.Stage, report.NodeVisitID, "other"), wantBadge: prTestSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk := &ticket.Ticket{History: tc.history, ImportedHistoryCount: tc.imported}
			require.Equal(t, tc.wantBadge, selectDelivery(tk, state, nil).commit.SHA)
			p := tc.producer
			result := &ticket.GraphResult{NodeID: p.Stage, VisitID: p.NodeVisitID, InvocationID: p.InvocationID, Outcome: string(p.RunOutcome), ExitCode: &p.ExitCode}
			require.Equal(t, tc.wantCheck, selectDelivery(tk, state, result).commit.SHA)
		})
	}
}

func withDeliveryHistoryIdentity(row ticket.HistoryEntry, node, visit, invocation string) ticket.HistoryEntry {
	row.Stage, row.NodeVisitID, row.InvocationID = node, visit, invocation
	return row
}
