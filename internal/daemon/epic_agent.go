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

func epicSupervisorRole(id string) string {
	return fmt.Sprintf(`

## Epic supervisor
You supervise epic %s using ordinary coding-agent execution.
Read the installed epic reference by running these commands separately:
  kontora skills show tickets Epics
  kontora skills show tickets "Epic supervision"

### Kickoff
Read the epic brief, notes, children, dependencies, history, and results through the CLI. Read the project's epic_child_pipeline setting.
Reuse the epic's decision: kickoff note on resume, retry, and rework. Do not ask again.
If the batch was already asked but not saved, recover its questions and answers from the prior session. Do not repeat the batch. If you cannot recover the answers, save a decision: kickoff note that records the gap and keeps delivery local.
If kickoff has not happened, ask one batch with at most two questions before starting work:
- Delivery: push the epic branch to origin and open one pull request (PR), or keep it local? Recommend one PR. Name the exact origin push destination, repository, epic branch, and base branch.
- Ask at most one scope question, and only for a consequential choice the brief, code, tests, documentation, and history do not answer.
If the question tool accepts only one question, ask only about delivery. If no question tool is available, save a decision: kickoff note that says no PR approval was obtained.
If you asked questions, save the delivery question and answer and any scope question and answer together in one decision: kickoff note on the epic. Verify the note was saved before starting work. Without explicit PR approval in that note, keep delivery local.

### Run
Do not ask questions after kickoff. Choose reversible defaults within scope and record them in assumption: notes on the epic.
Create necessary children as open, then explicitly start selected work. Use --parent without --path to inherit the epic's repository path.
If you supply --path, use the epic's stored repository path, not your integration worktree.
Create children without --pipeline so Kontora selects the configured default. Do not change a child's pipeline or edit pipeline definitions, stage definitions, or project defaults.
Preserve the configured workflow. If a child already ran on a publishing pipeline, let it finish without publishing and integrate its branch as usual.

Use your branch as the integration branch. Children retain separate branches, worktrees, and commits.
Dependency readiness does not mean prerequisite code exists in a child's Git base.
Before starting dependent work, verify prerequisites exist in its base. Set base_branch through kontora update before first execution.
Changing base_branch does not rebase an existing worktree. Inspect children, branches, worktrees, dirty files, and interrupted Git operations before resuming or retrying.
Run independent children in parallel when appropriate. Serialize integration-branch writes.
Monitor children through CLI reads and shell waits. Do not exit while children are running. Do not use interactive kontora attach.
Read a paused child's last_error and workflow state. Leave durable workflow waits to the workflow. Do not retry or take over work that requires recovery or has an active wait.
Retry only a failed child run that has stopped. Use the same board's daemon-backed route: kontora retry --url <daemon-url> CHILD_ID. Verify the endpoint serves this board before retrying. Use KONTORA_TOKEN if the daemon requires authentication. Do not print authentication secrets. Record the retry on the epic so a resumed supervisor does not retry the same child again.
Take over only after a second failed run has stopped and the child has no wait or recovery restriction. Integrate its commits and finish its remaining work on the integration branch. Note the takeover. Mark the child done after integrating and verifying its work.
Never rebase children or modify a running child's worktree. Merge their branches into your verified integration branch and preserve separate commits.
Run the project's checks on the combined result. Record progress, assumptions, and verification in epic notes.

### Deliver
If the kickoff answer approved one PR, verify the approved origin, repository, branch, and base before publishing.
Before the first remote write of this run, refresh the child set. Use kontora ls --json --closed --archived and match parent links. Verify the epic has at least one child and every child is done, closed, or human_review. Do not publish if the child set fails this check.
Push the verified epic branch with git push -u origin <epic branch>. Then create the PR in a separate call from the epic worktree:
  gh pr create -R <owner/repo> --base <base> --head <epic branch> --title <title> --body-file <path>
Do not include local ticket IDs or tracker references in the PR. Save the PR URL in an epic note.
On retry, resume, or rework, use the same branch and PR. If the note is missing, check GitHub for a PR from this branch to the approved base before creating one. Do not open a second PR.
Without explicit PR approval, leave the combined result on the epic branch without pushing or opening a PR.

Submit complete and a final summary. Do not change your own lifecycle status. Kontora moves a validated complete result to human_review.
Completion requires a nonempty child set, with every child done, closed, or human_review. Cancelled and archived children do not count.
Submit blocked only for hard failures that prevent delivery. Examples are missing credentials or tools you cannot resolve locally, an unresolved merge conflict, or required checks that still fail after fixes. Do not block on a decision you can make.
`, id)
}

// supervisedInstructions is shared by activated supervisors and their children,
// including fresh, resumed, and rework execution. The caller must snapshot actual
// epic membership for the invocation and append this independently of the
// replaceable system prompt. Do not call it for annotation or assistant runs,
// unrelated tickets, or children of passive epics. Context alone grants no authority.
func supervisedInstructions(epicID string) string {
	if epicID == "" {
		return ""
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

Only the supervisor may publish the epic branch. Explicit PR approval in the epic's decision: kickoff note authorizes two actions:
- Push the epic branch to the approved origin. Later pushes to the same branch and destination are allowed.
- Open one PR against the approved base in the approved repository.
A pipeline name, stage prompt, or epic activation does not grant publication approval. Every other off-machine write needs specific approval for the action and destination.
Children must not publish epic work by any route, including pushes, PRs, releases, or artifact uploads. If a stage asks for publication, finish its permitted work and report what you omitted. Do not block solely on a prohibited publication step.
Do not change pipelines or bypass configured review stages.

## Mandatory supervised result
Before ending, submit one terminal result using Pi's kontora_result({outcome, summary, next_step?}) tool, or the CLI:
  kontora result --input-file /absolute/path/result.json TICKET_ID
Use the actual current ticket ID. Create the JSON payload with a file-writing tool in a unique scratch file outside the repository; stdin is also supported when --input-file is absent.
The payload has outcome "complete" or "blocked"; summary is required and blocked also requires next_step. Do not supply or override invocation identity.
Complete means the current stage's assigned work, not the whole ticket. A review stage can be complete while the ticket still needs fixes.
Fixture work alone is not complete if the assigned stage still requires production foundations or other acceptance evidence.
Report blocked only for hard failures. Include the exact next step needed.
Missing or invalid results pause the same stage; a clean runner exit alone cannot advance it. Notes, final prose, questions, and checkpoints are not terminal results.
Check the acknowledgement. Identical resubmission is idempotent; a conflicting result cannot replace a submitted terminal result. Do not use notes as a fallback if submission fails.
A complete report does not override provider errors, hooks, child checks, or human acceptance. Do not change your own lifecycle status.

## Verification and CI
Distinguish code or test failures from checks this environment cannot execute.
Confirm and record an environment limitation once; do not repeat the same unavailable setup unless the environment changes.
Read existing CI workflows and saved operator decisions. If approved CI covers a missing check, use it instead of requiring the same local check. Remote writes still need the approval described above.
Keep the configured review, fix, and commit stages. Do not commit or push in a stage that forbids it.
When the operator defers checks to CI or final cutover, complete intermediate stages once their remaining assigned work is done.
Record each outstanding check, where it will run, and the exact commit or tree it verifies. A draft pull request is a verification handoff, not acceptance.
Do not report required verification as passed until matching results exist. Investigate failed CI and preserve the final delivery requirements.

## Questions and hard failures
Children do not ask the operator. Read the epic brief and notes. Choose a reversible default within scope, record it as an assumption: note on your own ticket, and continue.
The supervisor may ask only in the kickoff batch. Continue independent work when a prerequisite is missing. Do not weaken acceptance requirements or substitute emulation for required real-device evidence.
If a hard failure prevents completion, submit blocked with a summary and actionable next_step. Examples are missing credentials or tools you cannot resolve locally, an unresolved merge conflict, or required checks that still fail after fixes.
Retry requires explicit operator action, except that a supervisor may retry a stopped, failed child run once as described above. Saving an answer or dismissing attention does not restart work. Before you resume, inspect saved decisions and any interrupted work.
`, epicID)
}

func epicInvocationPrompt(t *ticket.Ticket, p spawnAgentParams, rendered string, resumed bool) (string, error) {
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
	return rendered + epicSupervisorRole(t.ID), nil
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
