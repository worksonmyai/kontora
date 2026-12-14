package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// supervisorTurn is the input snapshot of one supervisor turn. The prompt
// builder fills it; binding and exit read it.
type supervisorTurn struct {
	// children maps each child to the wake state the turn saw. A watched child
	// that moved since then wakes the epic as soon as it parks.
	children map[string]string
	// delivered names the saved answers this turn received in its input.
	delivered []string
}

func decisionKey(id string, revision int) string { return fmt.Sprintf("%s#%d", id, revision) }

func supervisorStateOf(t *ticket.Ticket) *ticket.SupervisorState {
	if t.SupervisorState != nil {
		return t.SupervisorState.Clone()
	}
	return &ticket.SupervisorState{Version: 1}
}

func setSupervisorState(t *ticket.Ticket, state *ticket.SupervisorState) error {
	if state == nil {
		return t.DeleteField("supervisor_state")
	}
	return t.SetField("supervisor_state", state)
}

// supervisorChildState describes a child for the turn input and inspect.
func supervisorChildState(child *ticket.Ticket, epicID string, depsReady bool) string {
	switch {
	case child == nil:
		return "missing"
	case child.Parent != epicID:
		return "detached"
	case child.IsRunning():
		return "running"
	}
	state := string(child.Status)
	if child.Status == ticket.StatusLegacyClosed {
		state = string(ticket.StatusDone)
	}
	if (child.Status == ticket.StatusOpen || child.Status == ticket.StatusTodo) && !depsReady {
		state += ":blocked"
	}
	return state
}

// supervisorWakeState keeps only the child outcomes that can unblock its
// supervisor. Start, stage advances and the run itself stay "active", so a
// supervisor that starts a child and yields is not woken by that run.
func supervisorWakeState(state string) string {
	if strings.HasSuffix(state, ":blocked") {
		return "blocked"
	}
	switch ticket.Status(state) { //nolint:exhaustive // other states are outcomes
	case "running", ticket.StatusOpen, ticket.StatusTodo, ticket.StatusInProgress:
		return "active"
	}
	return state
}

// dependenciesReady resolves dependencies as the scheduler does: the primary
// board from index, other IDs from secondary boards.
func (d *Daemon) dependenciesReady(t *ticket.Ticket, index map[string]*ticket.Ticket) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dependenciesReadyLocked(t, func(id string) *ticket.Ticket { return index[id] })
}

// Must be called with d.mu held.
func (d *Daemon) dependenciesReadyLocked(t *ticket.Ticket, primary func(string) *ticket.Ticket) bool {
	for _, dep := range t.Deps {
		if dep == "" {
			continue
		}
		prerequisite := primary(dep)
		if prerequisite == nil {
			prerequisite = d.externalDependencies[dep].ticket
		}
		if prerequisite == nil || !ticket.IsDependencyResolved(prerequisite.Status) {
			return false
		}
	}
	return true
}

// readTicketIndex parses the store from disk. A child update can precede its watcher event.
func (d *Daemon) readTicketIndex() (map[string]*ticket.Ticket, error) {
	files, err := ticket.ListFiles(expandTilde(d.config().TicketsDir))
	if err != nil {
		return nil, err
	}
	index := make(map[string]*ticket.Ticket, len(files))
	for _, path := range files {
		t, err := ticket.ParseFile(path)
		if err != nil || !ticket.IsCanonicalPath(path, t.ID) {
			continue
		}
		index[t.ID] = t
	}
	return index, nil
}

func epicChildren(index map[string]*ticket.Ticket, epicID string) []*ticket.Ticket {
	var children []*ticket.Ticket
	for _, t := range index {
		if t.Parent == epicID {
			children = append(children, t)
		}
	}
	sort.Slice(children, func(i, j int) bool { return children[i].ID < children[j].ID })
	return children
}

func epicSupervisorRole(id string) string {
	return fmt.Sprintf(`

## Epic supervisor
You supervise epic %s in short turns. Kontora starts a turn when there is work to do and parks the epic between turns.
Do not poll, sleep, or wait for children inside a turn. Kontora wakes you when a watched child stops, finishes or becomes unblocked, or the operator replies. A start or stage advance does not wake you.
Read the installed epic reference by running these commands separately:
  kontora skills show tickets Epics
  kontora skills show tickets "Epic supervision"

### Each turn
1. Inspect: run kontora supervisor inspect. It lists the epic, children, saved decisions, retries, and the publication decision. Read the brief and notes with kontora view.
2. Act on reversible choices within scope. Record them in assumption: notes on the epic.
3. Start independent work. Create children with kontora supervisor create. Set a child's base with kontora supervisor set-base before its first execution. Start a child with kontora supervisor start.
4. Integrate ready children. Merge each child branch that reached human_review or done into your branch. Serialize integration-branch writes.
5. Finish the turn with one result: yield, complete, or blocked.

Every mutating kontora supervisor command needs a unique --request-id. Reuse the same ID only to repeat a request whose outcome is uncertain.
These commands act only on this epic's children. Do not edit pipelines, stage definitions, project defaults, or a child's pipeline.
Dependency readiness does not mean prerequisite code exists in a child's Git base. Verify prerequisites before you start dependent work.
Changing a base does not rebase an existing worktree. Never rebase children or modify a running child's worktree.
Leave durable workflow waits and an intentional child review to the workflow. A child in human_review is not a failure.

### Retry and takeover
Use kontora supervisor retry once for a failed child run that has stopped. Kontora refuses a second automatic retry.
After the retried run also fails and stops, and the child has no wait or recovery restriction, use kontora supervisor takeover: integrate its commits, finish its work on your branch, verify it, then record the takeover.

### Yield
End the turn with yield when you wait for children or need an operator decision. List the children whose progress can unblock work.
Ask at most one question, and only when the answer changes required work. Say what is blocked, give a recommendation, and finish everything else first.
Repeat an earlier question with the same text to keep it open. A yield without a question keeps the current open question.
Do not ask about delivery. Publication is a separate operator decision on the epic page.

### Complete
Report complete when every child that counts is integrated or has a disposition, and the project's checks passed on the combined head.
Children that count are done, closed, or human_review. Completion requires at least one such child; cancelled and archived children do not count.
Cite the combined head and, for each counted child, either a commit contained in that head or a disposition that explains why no commit is needed.

### Deliver
Without a recorded pull_request publication decision, keep the combined result local. Do not push or open a pull request.
With one, run kontora supervisor publish after verification. It checks the destination, pushes the epic branch, and reuses or opens the one pull request.
Do not push or run gh yourself. Do not include local ticket IDs or tracker references in pull request text.

### Blocked
Report blocked only for a failure you cannot safely resolve and that an operator reply cannot fix. Name the exact recovery step.
Do not change your own lifecycle status. Kontora moves a validated complete result to human_review.
`, id)
}

const supervisorResultInstructions = `

## Supervisor turn result
Before ending, submit exactly one result with Pi's kontora_result tool or the CLI:
  kontora result --input-file /absolute/path/result.json TICKET_ID
Write the JSON payload with a file-writing tool in a unique scratch file outside the repository.
Fields: outcome is "yield", "complete" or "blocked"; summary is required.
- yield: next_step (what the next turn should do) and question {"text", "recommendation"}, children (watched child IDs), or both.
- complete: evidence {"head", "verification", "children": [{"id", "commit"} or {"id", "disposition"}]}. head is the full commit ID of your branch.
- blocked: next_step names the exact recovery step.
Missing or invalid results pause the epic. Notes and final prose are not results.
`

// supervisorTurnInput renders saved decisions and current child state.
func supervisorTurnInput(epic *ticket.Ticket, index map[string]*ticket.Ticket, ready func(*ticket.Ticket) bool, turn *supervisorTurn) string {
	state := epic.SupervisorState
	var b strings.Builder
	b.WriteString("\n\n## Supervisor turn\n")
	reason := "explicit run"
	if state != nil && state.Ready != nil {
		reason = state.Ready.Reason
	}
	fmt.Fprintf(&b, "Turn %d. Started because: %s.\n", supervisorTurns(state)+1, reason)
	if state == nil && len(epic.History) > 0 {
		b.WriteString("This epic ran under the earlier long-running supervisor. Earlier decisions are in its notes.\n" +
			"A pull request approval that exists only in notes is not a publication decision. Keep delivery local until the operator records one on the epic page.\n")
	}
	if state != nil && state.Summary != "" {
		fmt.Fprintf(&b, "Previous turn: %s\n", state.Summary)
	}
	if state != nil && state.Handoff != "" {
		fmt.Fprintf(&b, "Handoff: %s\n", state.Handoff)
	}
	b.WriteString("\n### Operator decisions\n")
	if state == nil || len(state.Decisions) == 0 {
		b.WriteString("None saved.\n")
	} else {
		for _, decision := range state.Decisions {
			label := ""
			if !decision.Delivered {
				label = " (new)"
				turn.delivered = append(turn.delivered, decisionKey(decision.QuestionID, decision.Revision))
			}
			fmt.Fprintf(&b, "- Q: %s\n  A%s: %s\n", decision.Question, label, decision.Answer)
		}
	}
	if q := state.PendingQuestion(); q != nil {
		fmt.Fprintf(&b, "\n### Open question\n%s\nNo answer yet. Continue work that does not depend on it.\n", q.Text)
	}
	b.WriteString("\n### Publication decision\n")
	b.WriteString(publicationSummary(state))
	if state != nil && (len(state.Retries) > 0 || len(state.Takeovers) > 0) {
		fmt.Fprintf(&b, "\nAutomatic retries used: %s. Takeovers: %s.\n", listOrNone(state.Retries), listOrNone(state.Takeovers))
	}
	b.WriteString("\n### Children\n")
	children := epicChildren(index, epic.ID)
	if len(children) == 0 {
		b.WriteString("None.\n")
	}
	for _, child := range children {
		childState := supervisorChildState(child, epic.ID, ready(child))
		turn.children[child.ID] = supervisorWakeState(childState)
		fmt.Fprintf(&b, "- %s %q: %s", child.ID, child.Title(), childState)
		if child.Stage != "" {
			fmt.Fprintf(&b, ", stage %s", child.Stage)
		}
		if child.Branch != "" {
			fmt.Fprintf(&b, ", branch %s", child.Branch)
		}
		if child.LastError != "" {
			fmt.Fprintf(&b, ", last error: %s", child.LastError)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func supervisorTurns(state *ticket.SupervisorState) int {
	if state == nil {
		return 0
	}
	return state.Turns
}

func listOrNone(values []string) string {
	if len(values) == 0 {
		return "none"
	}
	return strings.Join(values, ", ")
}

func publicationSummary(state *ticket.SupervisorState) string {
	if state == nil || state.Publication == nil {
		return "None recorded. Keep delivery local; do not ask about it.\n"
	}
	p := state.Publication
	if p.Decision != publicationPullRequest {
		return "Keep delivery local.\n"
	}
	out := fmt.Sprintf("Approved one pull request: remote %s, repository %s, head %s, base %s.\n", p.Remote, p.Repository, p.Head, p.Base)
	if p.PullRequest != "" {
		out += "Existing pull request: " + p.PullRequest + ". Reuse it.\n"
	}
	return out
}

// startSupervisorTurnLocked runs inside the binding mutation: the bound turn
// consumes the ready marker and the answers its input included.
func startSupervisorTurnLocked(t *ticket.Ticket, turn *supervisorTurn) error {
	state := supervisorStateOf(t)
	state.Wait, state.Ready = nil, nil
	if turn != nil {
		for i := range state.Decisions {
			if slices.Contains(turn.delivered, decisionKey(state.Decisions[i].QuestionID, state.Decisions[i].Revision)) {
				state.Decisions[i].Delivered = true
			}
		}
	}
	if state.Question != nil && state.PendingQuestion() == nil {
		if answer := state.Answered(state.Question.ID, state.Question.Revision); answer != nil && answer.Delivered {
			state.Question = nil
		}
	}
	return setSupervisorState(t, state)
}

func classifySupervisorExecution(rec *executionRecord, run *agentRun, failure string) {
	report, absent, err := session.InspectResult(rec.Invocation.ResultPath, session.SupervisorResultVersion)
	run.Reported = !absent
	if err == nil {
		err = session.ValidateInvocationResult(report, rec.Invocation)
	}
	if err == nil {
		run.Supervisor = &report
		run.ResultSummary, run.NextStep = report.Summary, report.NextStep
	}
	switch {
	case err == nil && report.Outcome == "blocked":
		run.Outcome, run.OutcomeReason = "blocked", blockedReportReason(report)
	case failure != "":
		run.Outcome, run.OutcomeReason = "failed", failure
	case run.Result.ExitCode != 0:
		run.Outcome, run.OutcomeReason = "failed", fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)
	case err != nil:
		run.Outcome = "protocol_error"
		if absent {
			run.OutcomeReason = "result protocol: missing current-invocation report"
		} else {
			run.OutcomeReason = "result protocol: " + err.Error()
		}
	case report.Outcome == session.OutcomeYield:
		run.Outcome, run.OutcomeReason = string(ticket.RunOutcomeWaiting), report.Summary
	default:
		run.Outcome, run.OutcomeReason = "complete", report.Summary
	}
}

// supervisorExit is what the daemon decided about a turn before its final write.
type supervisorExit struct {
	err  error
	wait *ticket.SupervisorWait
}

func (d *Daemon) planSupervisorExit(epicID, wtPath, branch string, run agentRun, hookErr error, turn *supervisorTurn) supervisorExit {
	if hookErr != nil || run.Supervisor == nil {
		return supervisorExit{}
	}
	switch run.Outcome {
	case "complete":
		if err := d.epicCompletionError(epicID); err != nil {
			return supervisorExit{err: err}
		}
		return supervisorExit{err: d.verifySupervisorEvidence(epicID, wtPath, branch, run.Supervisor.Evidence)}
	case string(ticket.RunOutcomeWaiting):
		index, err := d.readTicketIndex()
		if err != nil {
			return supervisorExit{err: fmt.Errorf("read epic children: %w", err)}
		}
		// The parked branch stays reserved, so record the identity reservations compare.
		common, err := worktree.CommonDir(wtPath)
		if err != nil {
			return supervisorExit{err: fmt.Errorf("resolve epic repository: %w", err)}
		}
		wait := &ticket.SupervisorWait{ID: newSessionID(), Since: time.Now().UTC(), Repository: common, Branch: branch, Worktree: wtPath}
		for _, id := range run.Supervisor.Children {
			child := index[id]
			if child == nil || child.Parent != epicID {
				return supervisorExit{err: fmt.Errorf("result protocol: watched ticket %s is not a child of this epic", id)}
			}
			// Only the turn's snapshot can mark an outcome as seen.
			baseline, seen := turn.children[id]
			if !seen {
				baseline = supervisorWakeState(supervisorChildState(child, epicID, d.dependenciesReady(child, index)))
				if baseline != "active" && baseline != "blocked" {
					baseline = "active"
				}
			}
			wait.Children = append(wait.Children, ticket.SupervisorWatch{ID: id, State: baseline})
		}
		return supervisorExit{wait: wait}
	}
	return supervisorExit{}
}

// verifySupervisorEvidence checks the cited commits against the epic head.
func (d *Daemon) verifySupervisorEvidence(epicID, wtPath, branch string, evidence *session.SupervisorEvidence) error {
	if evidence == nil {
		return errors.New("completion requires integration evidence")
	}
	head, err := gitOutput(wtPath, "rev-parse", "--verify", branch+"^{commit}")
	if err != nil {
		return fmt.Errorf("resolve epic head: %w", err)
	}
	if !strings.HasPrefix(head, evidence.Head) {
		return fmt.Errorf("evidence head %s is not the epic head %s; verify the current head", evidence.Head, head)
	}
	index, err := d.readTicketIndex()
	if err != nil {
		return fmt.Errorf("read epic children: %w", err)
	}
	cited := make(map[string]session.SupervisorChildEvidence, len(evidence.Children))
	for _, c := range evidence.Children {
		if child := index[c.ID]; child == nil || child.Parent != epicID {
			return fmt.Errorf("evidence names %s, which is not a child of this epic", c.ID)
		}
		cited[c.ID] = c
	}
	for _, child := range epicChildren(index, epicID) {
		switch child.Status { //nolint:exhaustive // only counted children need evidence
		case ticket.StatusDone, ticket.StatusLegacyClosed, ticket.StatusHumanReview:
		default:
			continue
		}
		c, ok := cited[child.ID]
		if !ok {
			return fmt.Errorf("child %s has neither an integrated commit nor a disposition", child.ID)
		}
		if c.Commit == "" {
			continue
		}
		if _, err := gitOutput(wtPath, "merge-base", "--is-ancestor", c.Commit, head); err != nil {
			return fmt.Errorf("child %s commit %s is not in the epic head", child.ID, c.Commit)
		}
	}
	return nil
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// applySupervisorExit is the supervisor counterpart of applySimpleExit.
func applySupervisorExit(t *ticket.Ticket, run *agentRun, hookErr error, plan supervisorExit) error {
	state := supervisorStateOf(t)
	state.Turns++
	state.Ready = nil
	if run.Supervisor != nil {
		state.Summary, state.Handoff = run.Supervisor.Summary, run.Supervisor.NextStep
	}
	_ = t.SetField("summary", runSummary(t.Summary, run.FinalMessage))
	switch {
	case hookErr != nil:
		pauseSupervisor(t, state, hookErr.Error())
		appendSystemNote(t, hookErr.Error())
	case plan.err != nil:
		reason := plan.err.Error()
		if run.Outcome != "complete" {
			run.Outcome = "protocol_error"
		}
		run.OutcomeReason = reason
		pauseSupervisor(t, state, reason)
		appendSystemNote(t, reason)
	case run.Outcome == string(ticket.RunOutcomeWaiting) && plan.wait != nil:
		state.Wait = plan.wait
		if q := run.Supervisor.Question; q != nil {
			if open := state.Question; open == nil || open.Text != q.Text || state.Answered(open.ID, open.Revision) != nil {
				state.Question = &ticket.SupervisorQuestion{ID: newSessionID(), Revision: state.Turns, Text: q.Text, Recommendation: q.Recommendation, AskedAt: time.Now().UTC()}
			} else {
				open.Recommendation = q.Recommendation
			}
		}
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", "")
	case run.Outcome == "complete" && run.Supervisor != nil && run.Supervisor.Evidence != nil:
		state.Wait = nil
		if state.PendingQuestion() == nil {
			state.Question = nil
		}
		state.Verified = &ticket.SupervisorVerification{Head: run.Supervisor.Evidence.Head, Verification: run.Supervisor.Evidence.Verification, At: time.Now().UTC()}
		_ = t.SetField("status", string(ticket.StatusHumanReview))
		_ = t.SetField("stage", "")
		_ = t.SetField("last_error", "")
	default:
		reason := run.OutcomeReason
		if reason == "" {
			reason = fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)
		}
		pauseSupervisor(t, state, reason)
	}
	if run.Outcome == "complete" && t.Status == ticket.StatusPaused {
		run.Outcome = "failed"
	}
	return setSupervisorState(t, state)
}

func pauseSupervisor(t *ticket.Ticket, state *ticket.SupervisorState, reason string) {
	state.Wait = nil
	_ = t.SetField("status", string(ticket.StatusPaused))
	_ = t.SetField("last_error", reason)
}
