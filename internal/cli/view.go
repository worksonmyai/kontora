package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// historyStage labels a history row with its stage, marking a run that rewrote
// the ticket from Plannotator annotations rather than doing the stage's work.
func historyStage(h ticket.HistoryEntry) string {
	if h.Kind == ticket.KindAnnotation {
		return h.Stage + " · annotation"
	}
	if h.Kind == ticket.KindAction {
		return "action · " + h.Template
	}
	return h.Stage
}

// Quote strings so empty, absent and control characters stay unambiguous.
func displayTicketField(value any) string {
	switch v := value.(type) {
	case nil:
		return "—"
	case string:
		return strconv.Quote(v)
	case float64: // JSON numbers are safe integers; don't switch to exponents.
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// ViewFields prints the independently guarded ticket field snapshot.
func ViewFields(w io.Writer, state web.TicketFieldState, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(state)
	}
	fmt.Fprintf(w, "Field revision: %s\nSchema revision: %s\n", state.FieldRevision, state.SchemaRevision)
	if state.Conflict {
		fmt.Fprintln(w, "Conflicting plugin_fields storage")
	}
	for _, key := range state.Invalid {
		fmt.Fprintf(w, "%s: invalid\n", key)
	}
	for _, key := range slices.Sorted(maps.Keys(state.Fields)) {
		fmt.Fprintf(w, "%s: %s\n", key, displayTicketField(state.Fields[key]))
	}
	return nil
}

// View prints ticket details to the given writer.
func View(cfg *config.Config, taskID string, w io.Writer) error {
	t, err := readTicketByID(cfg, taskID)
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "%s  %s\n", t.ID, string(t.Status))
	fmt.Fprintf(w, "%s\n", t.Title())

	if t.Pipeline != "" {
		fmt.Fprintf(w, "pipeline:  %s\n", t.Pipeline)

		if pipeline, ok := cfg.Pipelines[t.Pipeline]; ok && !pipeline.IsGraph() && t.GraphState == nil {
			var stages []string
			for _, step := range pipeline.Legacy {
				if step.Stage == t.Stage {
					stages = append(stages, "["+step.Stage+"]")
				} else {
					stages = append(stages, step.Stage)
				}
			}
			fmt.Fprintf(w, "stage:     %s\n", strings.Join(stages, " → "))
		}
	}
	view := app.BuildView(cfg, t, true)
	PrintWorkflow(w, t.ID, t.Stage, view.GraphDefinition, view.GraphExecution)
	if t.Path != "" {
		fmt.Fprintf(w, "path:      %s\n", t.Path)
	}
	if t.Branch != "" {
		fmt.Fprintf(w, "branch:    %s\n", t.Branch)
	}
	if t.BaseBranch != "" {
		fmt.Fprintf(w, "base:      %s\n", t.BaseBranch)
	}
	if agent := app.ResolveViewAgent(cfg, t); agent != "" {
		fmt.Fprintf(w, "agent:     %s\n", agent)
	}
	if t.ScheduledAt != "" {
		fmt.Fprintf(w, "starts:    %s\n", FormatSchedule(t.ScheduledAt))
	}
	if t.IsRunning() && !t.IsPassiveEpic() && t.StartedAt != nil {
		fmt.Fprintf(w, "running:   %s\n", FormatDuration(time.Since(*t.StartedAt)))
	} else if t.StartedAt != nil {
		fmt.Fprintf(w, "started:   %s\n", FormatTimestamp(t.StartedAt))
	}
	if t.InvocationID != "" {
		fmt.Fprintf(w, "invocation: %s\n", t.InvocationID)
	}
	if t.Attempt > 0 && view.GraphExecution == nil {
		fmt.Fprintf(w, "attempt:   %d\n", t.Attempt)
	}
	if t.CompletedAt != nil {
		fmt.Fprintf(w, "completed: %s\n", FormatTimestamp(t.CompletedAt))
	}

	if len(t.History) > 0 {
		fmt.Fprintf(w, "\nHistory:\n")
		for i, h := range t.History {
			outcome := string(h.RunOutcome)
			if outcome == "" {
				outcome = "unknown/unverified"
			}
			fmt.Fprintf(w, "  %s (%s) outcome: %s · runner exit %d", historyStage(h), h.Agent, outcome, h.ExitCode)
			if h.OutcomeReason != "" {
				fmt.Fprintf(w, " · %s", h.OutcomeReason)
			}
			if h.InvocationID != "" {
				fmt.Fprintf(w, " · invocation %s", h.InvocationID)
			}
			if h.WorkflowExecutionID != "" {
				fmt.Fprintf(w, " · execution %s · visit %s", h.WorkflowExecutionID, h.NodeVisitID)
				if !t.IsImportedHistory(i) {
					printArtifactRevision(w, h)
				}
			}
			fmt.Fprintln(w)
		}
	}

	if t.LastError != "" {
		fmt.Fprintf(w, "\n%s\n", styleFail.Render(fmt.Sprintf("⚠ Last error: %s", t.LastError)))
	}

	fmt.Fprintf(w, "\n%s", t.Body)
	return nil
}

// Use the saved page, not today's definition: a restart can rename a node's
// report or reuse the same filename for a different invocation.
func printArtifactRevision(w io.Writer, h ticket.HistoryEntry) {
	if h.Kind != "" || h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 || h.InvocationID == "" || h.NodeVisitID == "" ||
		h.Outputs == nil || len(h.Outputs.Documents) != 1 || len(h.Captures) != 1 {
		return
	}
	doc, capture := h.Outputs.Documents[0], h.Captures[0]
	if doc.Kind == "kontora-page-v1" && capture.Output == "documents" && capture.Index == 0 && capture.Path == doc.Path &&
		capture.ID != "" && capture.SHA256 != "" && strings.EqualFold(capture.SHA256, doc.SHA256) {
		fmt.Fprintf(w, " · artifact %q · capture %s", doc.Title, capture.ID)
	}
}

func ViewJSON(cfg *config.Config, taskID string, w io.Writer) error {
	t, err := readTicketByID(cfg, taskID)
	if err != nil {
		return err
	}
	v := app.BuildView(cfg, t, true)
	info := web.TicketInfoFromView(v)
	info.BodyHash = ticket.BodyHash(t.Body)
	info.CanEdit, info.CanControl = v.OwnershipAllowsMutation, v.OwnershipAllowsMutation
	return json.NewEncoder(w).Encode(info)
}

// ViewBody prints the ticket's stored markdown body and nothing else: no
// metadata, no styling, and no relation sections. It is the counterpart of
// `kontora update --body-file`, so a caller can read a body out, edit it, and
// write it back without the round trip changing anything.
func ViewBody(cfg *config.Config, taskID string, w io.Writer) error {
	t, err := readTicketByID(cfg, taskID)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, t.Body)
	return err
}

// ViewNotes prints from the Notes heading, optionally starting at the Nth-last
// note. It prints nothing for a ticket without notes.
func ViewNotes(cfg *config.Config, taskID string, last int, w io.Writer) error {
	t, err := readTicketByID(cfg, taskID)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, ticket.NotesTail(t.Body, last))
	return err
}

func readTicketByID(cfg *config.Config, taskID string) (*ticket.Ticket, error) {
	tasksDir := config.ExpandTilde(cfg.TicketsDir)
	resolvedID, err := resolveTaskID(tasksDir, taskID)
	if err != nil {
		return nil, err
	}
	t, err := ticket.ParseFile(filepath.Join(tasksDir, resolvedID+".md"))
	if err != nil {
		return nil, fmt.Errorf("reading ticket: %w", err)
	}
	return t, nil
}
