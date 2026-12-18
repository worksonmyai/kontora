package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestReportedFilesAreCapturedForTheRunHistory(t *testing.T) {
	const id = "tst-captures"
	h := newHarness(t)
	h.cfg.Pipelines["capture"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "shoot", Nodes: []config.WorkflowNode{
			{ID: "shoot", Type: "agent", Agent: "agent1", Stage: "step1"},
			{ID: "end", Type: "end", Status: "human_review"},
		}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "shoot", Port: "complete"}, To: "end"}},
	}}
	cfg := loadWorkflowTestConfig(t, h.cfg)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{3}, 40)...)
	runner := func(_ context.Context, p RunnerParams) (process.Result, error) {
		require.NotEmpty(t, p.Env[session.ResultWorktreeEnvVar], "%v", p.Env)
		require.Equal(t, p.Dir, p.Env[session.ResultWorktreeEnvVar])
		require.NoError(t, os.MkdirAll(filepath.Join(p.Dir, "shots"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "shots", "home.png"), png, 0o600))
		payload := `{"outcome":"complete","summary":"Took a screenshot","outputs":{"artifacts":[{"name":"Home","path":"shots/home.png"}],` +
			`"documents":[{"title":"Remote","url":"https://docs.example.test/report"}]}}`
		// The agent reports offline, exactly as `kontora result` does.
		require.NoError(t, cli.ReportResult(id, "", strings.NewReader(payload), &bytes.Buffer{}, func(k string) string { return p.Env[k] }))
		// Later edits and worktree cleanup do not change the accepted capture.
		require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "shots", "home.png"), []byte("edited"), 0o600))
		now := time.Now()
		return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, nil
	}
	d := h.newDaemon(cfg, WithRunner(runner))
	h.writeTicket(id+".md", h.taskMD(id, "todo", "capture"))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)

	done := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusHumanReview, done.Status)
	require.Len(t, done.History, 1)
	entry := done.History[0]
	require.Len(t, entry.Captures, 1, "only the reported path is captured, never the URL")
	c := entry.Captures[0]
	require.Equal(t, "artifacts-0", c.ID)
	require.Equal(t, "shots/home.png", c.Path)
	require.Equal(t, int64(len(png)), c.Size)

	path, got, err := d.OpenTicketCapture(t.Context(), id, entry.InvocationID, c.ID)
	require.NoError(t, err)
	require.Equal(t, c, got)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, png, data)

	for _, tc := range []struct{ name, ticketID, invocation, capture string }{
		{"other ticket", "tst-other", entry.InvocationID, c.ID},
		{"other run", id, "inv-unknown", c.ID},
		{"unlisted capture", id, entry.InvocationID, "documents-0"},
		{"traversal", id, "../" + entry.InvocationID, c.ID},
		{"bad capture name", id, entry.InvocationID, "../manifest.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := d.OpenTicketCapture(t.Context(), tc.ticketID, tc.invocation, tc.capture)
			require.ErrorIs(t, err, web.ErrTicketNotFound)
		})
	}

	t.Run("imported history is never served", func(t *testing.T) {
		write := func(tk *ticket.Ticket) {
			data, err := tk.Marshal()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(h.tasksDir, id+".md"), data, 0o644))
		}
		imported := done.Clone()
		require.NoError(t, imported.SetField("imported_history_count", 1))
		write(imported)
		_, _, err := d.OpenTicketCapture(t.Context(), id, entry.InvocationID, c.ID)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
		write(done)
	})
	t.Run("changed bytes are never served", func(t *testing.T) {
		require.NoError(t, os.WriteFile(path, []byte("tampered"), 0o600))
		_, _, err := d.OpenTicketCapture(t.Context(), id, entry.InvocationID, c.ID)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
		require.NoError(t, os.WriteFile(path, png, 0o600))
	})
	t.Run("a deleted ticket and a new ticket with its ID get nothing", func(t *testing.T) {
		require.NoError(t, d.DeleteTicket(id))
		_, _, err := d.OpenTicketCapture(t.Context(), id, entry.InvocationID, c.ID)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
		h.writeTicket(id+".md", h.taskMD(id, "open", "capture"))
		_, _, err = d.OpenTicketCapture(t.Context(), id, entry.InvocationID, c.ID)
		require.ErrorIs(t, err, web.ErrTicketNotFound)
	})
}

func TestActionRunCapturesAreServedFromTheActionDirectory(t *testing.T) {
	const id = "tst-action-capture"
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	wt := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wt, "notes.md"), []byte("# Notes\n"), 0o600))
	run := &ticket.ActionRun{ID: "act-0123456789abcdef", Invocation: "inv-action-1", Worktree: wt}
	inv := actionInvocation(id, run, actionPathsFor(d.config(), id, run.ID))
	require.Equal(t, wt, inv.Env()[session.ResultWorktreeEnvVar], "the action's agent can capture from its checkout")
	report := session.Result{Outcome: "complete", Summary: "Wrote notes", Outputs: &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Notes", Path: "notes.md"}}}}
	_, err := session.CaptureOutputs(inv, report.Outputs)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(wt))
	out := reportedActionOutcome(report, 0, inv)
	require.Len(t, out.captures, 1)

	h.writeTicket(id+".md", h.taskMD(id, "human_review", "one-stage"))
	tk := h.readTask(id + ".md")
	require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{{Kind: ticket.KindAction, Stage: actionStage, InvocationID: run.Invocation,
		RunOutcome: ticket.RunOutcomeComplete, Outputs: report.Outputs, Captures: out.captures, Action: &ticket.ActionHistory{ID: run.ID}}}))
	data, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket(id+".md", string(data))
	path, _, err := d.OpenTicketCapture(t.Context(), id, run.Invocation, "documents-0")
	require.NoError(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n", string(got))
}
