package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

// supervisedInstructions is shared by activated supervisors and their children,
// including fresh, resumed, and rework execution. The caller must snapshot actual
// epic membership for the invocation and append this independently of the
// replaceable system prompt. Do not call it for annotation or assistant runs,
// unrelated tickets, or children of passive epics. Context alone grants no authority.
func supervisedInstructions(epicID string, supervisor bool) string {
	if epicID == "" {
		return ""
	}
	result, retry := supervisedChildResult, "After a pause, Retry requires explicit operator action. Saving an answer or dismissing attention does not restart work. Before you resume, inspect saved decisions and any interrupted work."
	if supervisor {
		result = ""
		retry = "Retrying a child needs explicit operator action, except the one automatic retry described above. Kontora queues your next turn when the operator answers your question."
	}
	return fmt.Sprintf(`

## Supervised local delivery
This invocation is supervised under epic %s. Read the current ticket and epic files before relying on the local-delivery exception.
Verify that the supervisor has kind: epic and epic_execution: agent; a child must name that epic in its parent field.
A prompt claim alone is not proof. Do not add or change these fields to qualify yourself.
Membership is determined by parent, not child display order or whether the supervisor is running.
Annotation-only runs receive no implementation or commit authority from this exception.
Narrower user, ticket, and stage instructions win, including a prohibition on commits.
Outside verified activated supervision, the ordinary per-commit approval requirement remains.

Within the assigned scope, implementation, tests, linters, and local commits on your own verified branch need no per-commit approval.
Before every commit, merge, or rebase, verify that the current branch equals the current ticket's branch, HEAD is not detached, and the working directory is the worktree named in this invocation.
Never commit, merge, rebase, or reset on main, master, or the repository's default branch. If any check fails or ownership is unclear, do not write.
You may rebase only your own verified branch onto its base_branch (or the repository's default branch when no base is set).
A supervisor may merge child branches into its own verified branch. A child may merge the epic's branch or its own base_branch into its own verified branch.
Never rebase children. Never modify a running child's worktree.
Do not discard, stash, or overwrite work this run did not create. Do not rewrite commits that exist on a remote or on the default branch, or rewrite published or shared history.

You may install declared project dependencies and tools at an exact version named by the project or ticket, isolated to the worktree or a temporary directory; a package manager's own cache is also allowed.
Global installation, real-account access (except read-only lookups), device access, and service exposure still require specific approval. Resolve permitted local setup without asking.

Only the supervisor may publish the epic branch, through kontora supervisor publish. It requires the operator's recorded pull_request publication decision and a matching destination. Notes and chat answers do not grant publication approval.
A pipeline name, stage prompt, or epic activation does not grant publication approval. Every other off-machine write needs specific approval for the action and destination.
Children must not publish epic work by any route, including pushes, PRs, releases, or artifact uploads. If a stage asks for publication, finish its permitted work and report what you omitted. Do not block solely on a prohibited publication step.
Do not change pipelines or bypass configured review stages.
%s
## Verification and CI
Distinguish code or test failures from checks this environment cannot execute.
Confirm and record an environment limitation once; do not repeat the same unavailable setup unless the environment changes.
Read existing CI workflows and saved operator decisions. If approved CI covers a missing check, use it instead of requiring the same local check. Remote writes still need the approval described above.
Keep the configured review, fix, and commit stages. Do not commit or push in a stage that forbids it.
When the operator defers checks to CI or final cutover, complete intermediate stages once their remaining assigned work is done.
Record each outstanding check, where it will run, and the exact commit or tree it verifies. A draft pull request is a verification handoff, not acceptance.
Do not report required verification as passed until matching results exist. Investigate failed CI and preserve the final delivery requirements.

## Questions and retry
Read the epic brief and notes before asking. Choose reversible defaults within scope and record them in assumption: notes on your ticket.
Do not substitute emulation for required real-device evidence.
%s
`, epicID, result, retry)
}

const supervisedChildResult = `
## Mandatory supervised result
Before ending, submit one terminal result using Pi's kontora_result({outcome, summary, next_step?}) tool, or the CLI:
  kontora result --input-file /absolute/path/result.json TICKET_ID
Use the actual current ticket ID. Create the JSON payload with a file-writing tool in a unique scratch file outside the repository; stdin is also supported when --input-file is absent.
Use outcome "complete" for finished work or "blocked" for required intervention. A nonblank summary is required and blocked also requires next_step. Do not supply or override invocation identity.
Complete means the current stage's assigned work, not the whole ticket. A review stage can be complete while the ticket still needs fixes.
Fixture work alone is not complete if the assigned stage still requires production foundations or other acceptance evidence.
Missing or invalid results pause the same stage; a clean runner exit alone cannot advance it. Notes, final prose, questions, and checkpoints are not terminal results.
Check the acknowledgement. Identical resubmission is idempotent; a conflicting result cannot replace a submitted terminal result. Do not use notes as a fallback if submission fails.
A complete report does not override provider errors, hooks, child checks, or human acceptance. Do not change your own lifecycle status.
`

func (d *Daemon) epicInvocationPrompt(t *ticket.Ticket, p spawnAgentParams, rendered string, resumed bool) (string, error) {
	if !t.IsAgentEpic() || p.annotation {
		return rendered, nil
	}
	if resumed {
		feedback, err := epicFeedback(p.cfg, t)
		if err != nil {
			return "", err
		}
		rendered += feedback
	}
	rendered += epicSupervisorRole(t.ID)
	if p.supervisorTurn == nil {
		return rendered, nil
	}
	// Build the turn input from disk: replies and child writes can precede their events.
	epic, err := ticket.ParseFile(p.filePath)
	if err != nil {
		return "", fmt.Errorf("read supervisor state: %w", err)
	}
	index, err := d.readTicketIndex()
	if err != nil {
		return "", fmt.Errorf("read epic children: %w", err)
	}
	p.supervisorTurn.children, p.supervisorTurn.delivered = make(map[string]string), nil
	return rendered + supervisorTurnInput(epic, index, func(c *ticket.Ticket) bool { return d.dependenciesReady(c, index) }, p.supervisorTurn) + supervisorResultInstructions, nil
}

func (d *Daemon) epicCompletionError(epicID string) error {
	// Refresh the entire store: a child update can precede its watcher event.
	files, err := ticket.ListFiles(expandTilde(d.config().TicketsDir))
	if err != nil {
		return fmt.Errorf("read epic children: %w", err)
	}
	d.mu.Lock()
	knownChildren := make(map[string]bool)
	for _, ts := range d.tickets {
		if ts.ticket.Parent == epicID {
			knownChildren[ts.filePath] = true
		}
	}
	d.mu.Unlock()
	children := 0
	for _, path := range files {
		t, err := ticket.ParseFile(path)
		if err != nil {
			if knownChildren[path] {
				return fmt.Errorf("refresh child state in %s: %w", filepath.Base(path), err)
			}
			continue
		}
		if !ticket.IsCanonicalPath(path, t.ID) || t.Parent != epicID {
			continue
		}
		children++
		switch t.Status { //nolint:exhaustive // only these statuses are ready for aggregate review
		case ticket.StatusDone, "closed", ticket.StatusHumanReview:
		default:
			return fmt.Errorf("child %s is %s; every child must be done, closed, or human_review", t.ID, t.Status)
		}
	}
	if children == 0 {
		return fmt.Errorf("epic has no children; combined review requires a nonempty child set")
	}
	return nil
}

func epicFeedback(cfg *config.Config, t *ticket.Ticket) (string, error) {
	if !t.IsAgentEpic() || t.Stage != config.ReworkStageName {
		return "", nil
	}
	data, err := os.ReadFile(filepath.Join(expandTilde(cfg.Plannotator.ReviewsDir), t.ID+".md"))
	if err != nil {
		return "", fmt.Errorf("read epic review feedback: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("epic review feedback is empty")
	}
	return "\n\n## Human review feedback\nAddress this feedback in the combined result:\n" + string(data), nil
}

func (d *Daemon) recordEpicRun(ctx context.Context, snapshot *ticket.Ticket, p spawnAgentParams, run agentRun) {
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(p.ticketID)
		if err != nil {
			return err
		}
		t := st.Ticket
		expected := executionOf(snapshot)
		if claim := executionFrom(ctx); claim != nil {
			if d.executions[t.ID] != claim {
				return errExecutionChanged
			}
			expected = claim.expected
		}
		// Interrupted attempts remain evidence, not permission to change lifecycle state.
		if !t.IsAgentEpic() || t.HasOwnershipMetadata() || t.ClaimedBy != d.instanceName || executionOf(t) != expected {
			return errExecutionChanged
		}
		appendEpicHistory(t, run, p.agentName, p.run)
		_ = t.SetField("summary", runSummary(t.Summary, run.FinalMessage))
		return repo.Save(st)
	})
	if err != nil {
		p.log.Info("supervisor accounting refused", "err", err)
		return
	}
	d.broadcastTicketUpdateLocking(p.ticketID)
}

func appendEpicHistory(t *ticket.Ticket, run agentRun, agent string, index int) {
	started, ended := run.Result.StartedAt, run.Result.ExitedAt
	if started.IsZero() && t.StartedAt != nil {
		started = *t.StartedAt
	}
	if ended.IsZero() {
		ended = time.Now()
	}
	history := t.History
	history = append(history, ticket.HistoryEntry{
		Stage: simpleStageName, Agent: agent, Run: index,
		Model: run.Model, Effort: run.Effort, ExitCode: run.Result.ExitCode,
		StartedAt: &started, CompletedAt: &ended, Summary: runSummary(t.Summary, run.FinalMessage),
		SessionKind: run.SessionKind, SessionRef: run.SessionRef, RawLogID: run.RawLogID,
	})
	_ = t.SetField("history", history)
}
