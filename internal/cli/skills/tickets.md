# Tickets

A ticket is one markdown file with YAML frontmatter, in `tickets_dir`. There is
no database: the files are the state.

See the [Tickets reference](https://worksonmyai.github.io/kontora/tickets/) for the file format and lifecycle.

Never edit a ticket file by hand while the daemon runs. The daemon owns those
files and a hand edit races it. Use the CLI verbs, which go through the daemon
when `KONTORA_URL` is set.

Kontora lists every file with an `id`, whether or not it has `kontora: true`.
A file with no `id` is an ordinary note and is hidden. A ticket without
`kontora: true` shows as `not a kontora ticket` and no agent runs for it until
`kontora init` sets the flag.

## Example

```yaml
---
id: kon-q88f
kontora: true
status: todo
pipeline: default
path: ~/projects/kontora
created: 2026-02-25T19:39:45Z
---
# Add GoReleaser to kontora

Automate GitHub Releases with zig cc cross-compilation.
```

## User-set fields

Set at creation, by `kontora new`, `kontora init` or `kontora update`, or by
hand before the ticket runs.

| Field | Required | Description |
|-------|----------|-------------|
| `id` | yes | `<prefix>-<4 alphanumerics>`, e.g. `kon-q88f`. |
| `status` | yes | Defaults to `todo` for ordinary tickets. A passive epic derives status from children; an agent epic tracks its supervisor. |
| `kind` | no | `epic` for a shared brief that groups tickets. Absent for ordinary work. |
| `epic_execution` | no | Empty for passive grouping; `agent` after explicit activation. Invalid on ordinary tickets. |
| `path` | yes | Repository the ticket works in. `~` is expanded at runtime. |
| `pipeline` | no | Configured pipeline name, stored at creation or initialization. Empty means standalone with the ticket's agent or `default_agent`. |
| `agent` | no | Agent override for this ticket. Replaces the stage agent except on artifact nodes with `agent_source`. |
| `base_branch` | no | Branch the work branch starts from for an ordinary ticket, or the pull request's base branch for a PR ticket. Empty means the repository's default branch. |
| `template` | no | ID of the template used to create the ticket. |
| `inputs` | no | Workflow input IDs mapped to values. Edit pull request inputs in the dashboard. |
| `created` | no | RFC 3339 timestamp. Set by `kontora new`. |
| `scheduled_at` | no | RFC 3339 instant at which the daemon moves an `open` ticket to `todo`. See the scheduled pickup section. |
| `deps` | no | Ids this ticket waits on. |
| `links` | no | Ids of related tickets. |
| `parent` | no | Epic id. Set with `kontora new --parent ID`, or change through the web UI or parent API. |
| `children` | no | An epic's preferred display order of child ids. Membership comes from each child's `parent`. |

For ordinary tickets, creation and initialization store resolved defaults in
frontmatter. See `kontora skills show pipelines "Default selection"` for pipeline precedence and opt-outs.
Passive epics skip these defaults at creation. They reject pipelines but accept an explicit agent without starting it.
Activation resolves the supervisor agent without assigning the supervisor a pipeline.

For tickets with a pull request input, the daemon fetches the PR's head branch
from `origin` before preparing the worktree. `path`, `branch`, and `base_branch`
must match the saved input and project. Edit the input to change the pull request.

Any field not listed here is preserved through a round trip. The daemon does
not remove or overwrite fields it does not recognise.

## Plugin ticket fields

Use `kontora view --fields --json ID` on the owning daemon's primary board.
An API 2 field such as `triage/priority` is public ticket metadata, not a
secret or a scheduling instruction. It never adopts a top-level `priority`.
The versioned `plugin_fields` block in Markdown stores each instance's schema
identity, version and values. Offline edits preserve it. Disabling a package
hides the values until the same instance has a compatible declaration again.

Set values before pickup with `kontora new --field triage/priority=urgent` and
a title. For an editable ticket use a separate `kontora update --field` or
`--unset-field` patch. False, zero and an allowed empty string are not absence.
Do not patch running or managed tickets. On a conflict, compare the latest
fields with your draft. For incompatible data, restore the matching declaration
or explicitly migrate the data. Never overwrite an unknown `plugin_fields` key.

Use `kontora skills show cli 'kontora ls'` for filter and sort options. The
board and Stats reflect current values, not the values when work ran.

## Scheduled pickup

`scheduled_at` is the instant an `open` ticket becomes `todo`:

```yaml
status: open
scheduled_at: "2099-09-01T07:00:00Z"
```

Write it with `kontora schedule TICKET_ID --at TIME | --after DURATION`, or
create it that way with `kontora new --after 24h`. `--at` takes RFC 3339 or a
local wall time such as `"2099-09-01 09:00"`; `--after` takes Go's duration
units plus `d` and `w`, so `3d` and `2w` work. Both normalize the instant to
UTC and refuse one already in the past. `kontora schedule TICKET_ID --clear`
removes it and leaves the ticket open.

At the deadline the daemon writes `status: todo` and removes `scheduled_at` in
one save. It does not bypass the usual rules: with `auto_pick_up: false` the
ticket waits in `todo` for an explicit `kontora run`, and an unresolved
dependency keeps it out of the queue until that dependency closes.

Schedules are rebuilt from the ticket files at startup, so one whose deadline
passed while the daemon was down is promoted when it comes back. A value the
RFC 3339 parser rejects is left alone, so a typo leaves the ticket open.

`kontora run` clears the timestamp and queues the ticket if its dependencies allow it.
Other moves off `open` also clear the timestamp: `retry`, `skip`, `move`, an
`init` that queues the ticket, and parking it for an annotation run. An uploaded `.md` file loses
any `scheduled_at` it carries.

## Daemon-managed fields

Written by the daemon as a ticket progresses. Never set them by hand.

| Field | Description |
|-------|-------------|
| `kontora` | `true` makes ordinary tickets and activated agent epics eligible to run. Set by `kontora new` or `kontora init`. |
| `stage` | Legacy stage name or current graph node ID. Graphs start at `entry`. |
| `graph_state` | Daemon-owned execution ID, revision, fingerprint, visits, loops and trace. Version 2 also retains waits, wakes, wait history and continuation intent. |
| `attempt` | Retry counter for the current stage. Reset on advance or back. |
| `started_at` | When the current stage started. |
| `running_status` | Internal snapshot for a custom-active stage, matching its actual `status`. Empty for default execution and parked work. |
| `completed_at` | When the ticket became `done`. |
| `branch` | The worktree's git branch. |
| `history` | One record per completed stage run. |
| `last_error` | Message from the last failed stage run. |
| `summary` | Summary of the run that ended most recently. Cleared when a new stage starts. |
| `final_summary` | Summary of the whole ticket. A successful terminal run with `final_outcome: true` can supply it directly. Otherwise, a background pass can write it after a successful pipeline exit or successful Plannotator rework on a legacy pipeline. The background pass uses `summary_prompt` if set. |
| `claimed_by` | The daemon `instance_name` that last picked the ticket up. |

## Status lifecycle

This lifecycle describes ordinary tickets. Passive epics summarize their children.
Agent epics track their supervisor and finish successful runs in `human_review`.
See `kontora skills show tickets Epics`.

```
open -> todo -> in_progress -> done ------> archived
                    |                          ^
             paused / cancelled ---------------+
```

| Status | Meaning |
|--------|---------|
| `open` | Drafted, not ready for the daemon to pick up. A `scheduled_at` stamp moves it to `todo` at a set time. |
| `todo` | Ready. The scheduler takes it in creation order once its deps are closed. |
| `in_progress` | An agent is working on it now. |
| `paused` | Paused by a policy or user, or parked in a durable graph wait shown as Waiting. A paused status alone does not prove that the previous work stopped. |
| `human_review` | Parked for a person to look at. Reached by a stage policy or `kontora move`. Releases the tickets that depend on it. |
| `done` | Every pipeline stage completed. |
| `cancelled` | Cancelled by a person. |
| `archived` | An old closed ticket, hidden everywhere, file kept. Terminal. |
| `closed` | Read-only compatibility with the external `ticket` CLI. No kontora command writes it. |

A config may declare extra statuses under `statuses:`. A stage's `on_success`
or `on_failure` can park a ticket in one, and `kontora move` can put a ticket
there. These actions never start an agent.

A pipeline step's `running_status` can instead run the agent under a custom
status. Claim writes the actual `status` and the ticket's internal `running_status`
snapshot together. Only a matching eligible custom pair is active; a mismatched
snapshot is stale. Legacy `in_progress` remains active without a snapshot.
Ordinary status assignments clear the snapshot, even when the name stays the same.
Notes and summaries preserve it. Do not edit the snapshot by hand.

Active custom tickets keep running controls, editing restrictions, concurrency
slots and branch reservations. Pause and Cancel work normally. A same-status
manual move does not stop execution; use Pause. Status entry never selects a stage.
The agent owns any polling; `timeout: 0s` disables only Kontora's stage timeout.
Restart uses normal recovery and conversation resume, not an interrupted shell sleep.

List, detail, SSE and CLI JSON expose derived `execution_active`. It describes
lifecycle, not proof of process liveness or completed teardown. Actual status
continues to determine columns and filters. An active snapshot remains recognized
if its declaration disappears; its fallback column is display-only.

See `kontora skills show tickets Compatibility` before enabling `running_status`.

The daemon picks up ordinary tickets and agent epics with `kontora: true` and
`status: todo`. A passive epic is never picked up, even if its file says `todo`.

## Durable workflow waits

A wait stores `status: paused` plus `graph_state.wait`, shown as Waiting.
It does not use `waiting_for_input`, which remains for live agent questions.
See `kontora skills show pipelines 'Durable waits'` for wait behavior, release and recovery.

| Control | Active-wait behavior |
|---------|----------------------|
| Pause | Disarm progress without changing identity or deadline. |
| Retry | Re-arm the same eligible wait without resetting its deadline. |
| Run, move, schedule, init, done | Cannot bypass the wait. |
| Cancel | Invalidate wake authority and stop the probe. |
| Workflow restart | New execution/wait IDs; retain history and worktree. |
| Delete or transfer | Refuse until cancellation. |
| Upload | Strip resumable graph/wait authority; import an open draft. |

The daemon checks that an interrupted probe stopped before Retry can re-arm the
wait or Restart can replace the execution. If the probe is still active or
termination is uncertain, the daemon reports the blocker and refuses replacement.
Offline retry cannot clear interrupted executions. Use the dashboard or a
daemon-backed CLI retry.

See `kontora skills show tickets Compatibility` before enabling waits on a shared board.

## Relations

`deps` names the tickets this one waits on. The scheduler holds the ticket in
`todo` until every id in `deps` names a ticket that is `human_review`, `done`,
`cancelled`, `archived` or legacy `closed`. `human_review` releases dependents
because the agent's work is done and only a person's verdict is left. Any other
status blocks, and so does an id with no file behind it.

A `human_review` dependency's commits are usually not merged yet. When the
dependent's worktree lacks the tip of such a dependency's `branch`, the prompt
names the branch and commit under `## Unmerged dependencies`. Kontora does not
merge it.

`links` is a symmetric "related" list and means nothing to the scheduler.
`parent` names the epic that groups a ticket. Create a child with
`kontora new --parent EPIC_ID`. To move an existing ticket into or out of an
epic, use the daemon and full IDs:

```sh
kontora ticket reparent --source primary TICKET_ID EPIC_ID
kontora ticket unparent --source primary --expected-parent EPIC_ID TICKET_ID
```

`unparent` refuses to clear a different parent.

`blocks` is the reverse of `deps`. Child membership is the reverse of `parent`.
Both are derived on read. The epic's stored `children` list controls display
order only: it does not add members or set execution order. Use `deps` for
execution prerequisites.

Readiness is derived on every read. It is not a status: there is no `blocked`
status, and a ticket waiting on a dependency stays `todo`. With `auto_pick_up: true`,
closing the last dependency queues the waiting ticket. With `auto_pick_up: false`,
repeat a blocked `kontora run TICKET_ID` after the last dependency clears.
Saved graph continuations still queue automatically.

A cycle never starts an agent: every ticket on it waits on one that is not
closed. `kontora dep` refuses to create a new cycle.

Write these with `kontora dep`, `kontora undep`, `kontora link` and
`kontora unlink`.

## Epics

Use an epic for a shared brief spanning separately executable tickets. Its body
holds the goal, design, decisions and success criteria. Each child remains an
ordinary ticket with its own agent and pipeline.

See `kontora skills show pipelines "Default selection"` for `epic_child_pipeline` eligibility
and what happens to stored assignments after reparenting.

API `epic_child` is an ephemeral preview snapshot, not frontmatter or authoritative
default resolution. Browser inheritance omits `pipeline`; standalone sends `none`.
The backend resolves the current default at submission.

Child-agent prompts include the epic id, title and a command to read its brief.
The agent must run `kontora view --body EPIC_ID` before starting work. The brief
and notes are not inlined. This applies to pipeline stages, standalone runs and
resumed runs. Missing parents and parents that are not epics add no context;
an empty prompt stays empty.

An epic has `kind: epic` and no pipeline. It starts passive, with no
`epic_execution` value, worktree or run history. Agent and branch settings can be stored before activation. Existing epics
stay passive until explicitly activated. Epics cannot nest.

```sh
kontora new --kind epic --status open --path ~/projects/myrepo --description-file brief.md "Add authentication"
kontora new --parent EPIC_ID --status open "Implement the login API"
```

Replace `EPIC_ID` with the id returned by the first command. Do not pass
`--pipeline`, `--at`, `--after` or `--parent` when creating an epic.
The children remain open until explicitly queued.

When local child creation uses `--parent` without `--path`, the child inherits
its epic's stored `path`, not the current Git root. An explicit `--path` wins
and may name another repository for a passive epic.
Omit `--pipeline` to use the configured default.
Remote and API creation still require a daemon-host path, even with a parent.

The daemon derives a passive epic's status whenever its children change.
Archived children are ignored. Apply these rules in order:

| Remaining children | Epic status |
|--------------------|-------------|
| Any `todo`, `in_progress`, `paused`, `human_review` or custom-active child | `in_progress` |
| No children, or any child outside `done`, `closed` and `cancelled` | `open` |
| All children terminal, with at least one `done` or legacy `closed` child | `done` |
| All children `cancelled` | `cancelled` |

A passive epic refuses retry, pause, skip, schedule and manual status changes.
Its brief stays editable in every status through
`kontora update EPIC_ID --body-file FILE`. Archiving stops status derivation;
restoring through the web UI resumes it.

Activate the epic with `kontora run EPIC_ID`, the dashboard's Run action, or
explicit `kontora init EPIC_ID --status todo`. Remote `init` also requires
`--path` with the repository path on the daemon host. Activation writes
`epic_execution: agent` and queues a supervisor. Creation and draft edits never
activate it. The epic and every child must use the same Git repository.
Linked worktrees and symlink paths to that repository are allowed. Passive
epics can group different repositories until activation.

Set `epic_child_pipeline` on the epic's project before activation. Choose a
pipeline that commits locally and does not publish. Activation and the epic's
Run and Retry paths retarget `open` or `todo` children with no recorded run
activity or pending annotation. Kontora resets initialized children to the
pipeline entry stage and clears the stage on uninitialized children. It notes
each change. Other children keep their pipelines. Local Move and Plannotator
rework do not retarget children.

The supervisor runs standalone, without a pipeline, in the epic's own branch
and worktree, in short turns. A turn that must wait for children or an answer
yields; the epic parks without a supervisor slot and keeps its worktree. Kontora
queues the next turn when the operator answers on the epic page or a watched
child reaches an outcome: paused, `human_review`, `done`, `cancelled`,
`archived`, moved out of the epic, or dependencies ready. A child start or stage
advance does not wake it. Delivery stays local unless the operator records a
`pull_request` publication decision on the epic page.
Pausing the epic stops only its supervisor and disarms a parked turn until Resume.
Children already running continue; pause them separately if needed.
Agent epics use ordinary edit restrictions while running or terminal.

A complete supervisor result with clean execution, confirmed termination, and
successful final validation parks the epic in `human_review`, never directly
in `done`. Kontora requires a nonempty child set, with every child `done`,
legacy `closed` or `human_review`. Cancelled and archived children do not pass.
That check does not prove integration, verification claims or human acceptance.
Review the combined epic diff. Plannotator feedback starts supervisor rework.
Every supervisor run records history, summaries, logs, activity and session
references on the epic.

Supervisors use `max_concurrent_epic_supervisors`, default `4`, separately from
`max_concurrent_agents`. This allows four additional agent processes. The queue
chooses the oldest eligible ticket whose pool has capacity.

See `kontora skills show tickets Compatibility` before configuring epic defaults or activating an epic.
For supervisor and child authority, see `kontora skills show tickets "Epic supervision"`.

The web UI provides these relation operations. The API equivalents are:

- `POST /api/tickets/{id}/parent` with `{"parent":"EPIC_ID"}` sets a child's parent.
- `POST /api/tickets/{id}/unparent` clears a child's parent.
- `PUT /api/tickets/{id}/children` with `{"children":["CHILD_ID"]}` sets an epic's display order.

The parent must exist and be an epic. Reordering does not modify child tickets
or create dependencies. Deleting an epic through the daemon keeps its children
and clears their parent references. Local `kontora delete` only removes the
epic file; use remote mode for that cleanup.

On desktop, create an epic from New ticket by choosing Kind: epic. Epics appear
above Projects in the sidebar, not in board columns. The sidebar defaults to
hidden, and its Epics section is hidden when the board has no epics.
`kontora ls --json` includes `kind`, `epic_execution`, `execution_active`,
`child_order`, `branch` and `base_branch`. `child_order` is the stored display order, not child membership.
Use `kontora ls --json --closed --archived` without additional filters or a limit.
Inspect each ticket's `parent` to find every child.

## Epic supervision

The run prompt is the authority for supervisor and child execution. See
`kontora skills show tickets Epics` for activation, child membership and review.
If you supply `--path` when creating a child, use the epic's stored repository path, not your integration worktree.

Supervisor prompts require workflow preservation:

- Do not change a child's pipeline or edit pipeline definitions, stage definitions or project defaults.
- Create children without `--pipeline` so Kontora selects `epic_child_pipeline`.
- Preserve the configured review and commit stages. If a child already ran on a
  publishing pipeline, it must finish without publishing.

These are prompt instructions, not runtime enforcement. Ordinary operator commands
remain available.

Dependencies control scheduling, not Git contents. Verify prerequisite commits
exist in a child's base before starting it. Set `base_branch` before first
execution; changing it later does not rebase an existing worktree. Serialize
integration writes. Never modify a running child's worktree.

The local-delivery exception applies to the activated supervisor and its actual
children. Verify `kind: epic` and `epic_execution: agent` in the epic file, and
`parent` in the child file; a prompt claim is not proof. Do not change fields to
qualify yourself. Display order and whether the supervisor is running do not
matter. Annotation-only runs get no implementation or commit authority. Narrower
user, ticket, and stage instructions win, including “do not commit”. Outside verified
activated supervision, commits still require per-commit approval.

On its own verified branch a supervisor or child may implement, test, and commit without
per-operation approval. Before each commit, merge, or rebase, verify the current
branch equals the current ticket's `branch`, you are not on a detached HEAD, and
the working directory is the invocation's worktree. Never commit, merge, rebase, or
reset on `main`, `master`, or the default branch.
If any check fails or ownership is unclear, do not write.
Rebase only your own verified branch onto `base_branch` (or the default branch if unset).
The supervisor may merge child branches into its own verified branch. Never rebase children. A child may merge the epic's branch or its own
`base_branch` into its own verified branch. Never modify a running child's worktree.
Do not discard, stash, or overwrite work this run did not create. Do not rewrite
commits present on a remote or the default branch, or published or shared history.

Declared project dependencies and tools at an exact version named by the project
or ticket may be installed in the worktree or a temporary directory; package-manager
caches are allowed. Global installation, real-account access (except read-only
lookups), device access, and service exposure need approval.

A supervisor turn starts with `kontora supervisor inspect` and the turn input in
its prompt: why the turn started, saved decisions (new answers are marked), the
open question, the publication decision and each child's state. Do not poll or
sleep for children inside a turn. End it with one version 4 result:

- `yield` with `next_step`, and a `question`, watched `children`, or both. Ask at
  most one question, only when the answer changes required work, with a
  recommendation. Repeat an open question with the same text to keep it open.
  Never ask about delivery.
- `complete` with `evidence`: the epic branch head, the verification that ran,
  and for each counted child a commit in that head or a disposition.
- `blocked` with the exact recovery step, for failures no reply can fix.

Choose reversible defaults and record them in `assumption:` notes on the ticket.
Try permitted fixes and continue independent work. Children ask only about
obstacles that would otherwise stop required work. Do not waive required checks.
Submit `blocked` only when these steps cannot resolve the obstacle. Name the next
step needed to resume.

Change children only through `kontora supervisor` (create, set-base, start,
retry, takeover), each with a unique `--request-id`. Retry requires explicit
operator action, except that a supervisor may retry a stopped, failed child run
once with `kontora supervisor retry`; Kontora refuses a second retry of that child
in every later turn. Leave durable waits to the workflow. Take over only after
the retried run has also failed and stopped and the child has no wait or recovery
restriction. Finish and verify its work on the integration branch, then run
`kontora supervisor takeover CHILD --commit SHA`; Kontora marks the child `done`.
Each turn inspects saved decisions, child results and interrupted Git work.

Distinguish code or test failures from checks the local environment cannot run.
Record an environment limitation once; repeat that setup only after it changes.
Read existing CI workflows and saved decisions. Use approved CI when it covers
a missing check; remote writes still need specific user approval.

When the operator defers verification to CI or final cutover, intermediate stages
may complete once their remaining assigned work is done. Preserve the configured
review, fix, and commit stages and their commit or push restrictions. Record each
missing check, where it will run, and the exact commit or tree it verifies. A draft
pull request is a verification handoff, not acceptance. Missing checks remain
unverified until matching results exist.

Supervisor turns submit the version 4 result above. Children must submit a
result allowed by the current invocation, including on resume and rework,
regardless of a custom `system_prompt`. Supervised list steps and graph agents
can report `failed` to apply the stage’s failure policy. Use `blocked` when
you need intervention. Stage completion is not whole-ticket
acceptance. Missing/invalid reports after clean execution pause the same stage;
notes and exit zero are not substitutes. Unrelated tickets, passive-epic children,
annotations, and assistant-only runs retain their existing requirements. See
`kontora skills show cli 'kontora result'` for schema, environment, and transports.

Only the supervisor publishes, and only with `kontora supervisor publish` after
the operator records a `pull_request` decision on the epic page. Kontora checks
completion, the remote URL and the head, pushes the epic branch, and reuses the
one PR for that destination on rework. Do not push or run `gh` yourself.
Children do not publish epic work by any route, including pushes, PRs, releases,
and artifact uploads. A pipeline name, stage prompt, or activation does not
authorize publication. Every other off-machine write needs specific approval for
the action and destination. Read-only lookups remain allowed.

## Body

Everything after the closing `---` is markdown. The first `# Heading` is the
ticket title, available to a stage prompt as `{{ .Ticket.Title }}`; the whole
body is `{{ .Ticket.Description }}`.

`kontora note` appends an entry under a `## Notes` heading. That is how one
stage leaves something for the next, because the next stage's prompt usually
includes the whole body.

Kontora writes each note with a bold byline of timestamp, author and a 4-character id,
`**2026-03-06T12:00:00Z · claude · q88f**`, with `· re:<id>` on a reply and
`· edited` on one whose text was replaced.

Outside fenced code, a bold-only line opens a note only under either rule:

- Its first `·`-separated field starts with a `YYYY-MM-DD` date.
- It matches the full `at · author · id` grammar, with only optional
  `re:<id>` and `edited` flags after the id. Both `at` and author may be empty,
  as in `** ·  · cd34**`.

A bare date-led timestamp still opens a legacy note without an author or stored
id. Other bold-only lines, such as `**Verification:**`, remain note text.

Adding or editing a note shifts headings outside fences only when the shallowest
heading is h1 or h2. That heading becomes h3. Relative levels stay the same,
capped at h6. Notes whose shallowest heading is h3 or deeper need no shift.
Backtick and tilde fenced code stays unchanged; Kontora appends a closing fence
if needed.
Byline-like bold lines outside fences use outer `__` instead of `**` when stored.
Both render as bold. Outside fenced code, a line beginning with `# ` or `## `
at column zero ends the Notes section. Inside fences, those lines do not end
Notes, and bold-only lines do not open notes.

Existing tickets are not migrated. Full-body writes do not normalize note text.
Old sections after Notes stay visible in the description editor's read-only area.
`kontora view --notes TICKET_ID` prints from `## Notes` through the body's end.
`kontora view --last 5 TICKET_ID` starts at the beginning of the fifth-last note
and keeps later sections. Legacy notes without bylines also count.
`--last N` implies `--notes` and requires a positive integer.
If N exceeds the note count, output includes the whole section and `## Notes`.
Without a Notes section, both commands print nothing and exit 0. Neither flag
can be combined with `--body`. Both views are unpaged in local and remote mode.

Reactions live in `<ticket-id>.notes.json` beside the ticket file, not in the
body, so what you receive in a prompt stays readable.

## Ticket ID format

`<prefix>-<4 random alphanumerics>`, e.g. `kon-q88f`.

The prefix is derived from the directory name in the ticket's `path`: the first
alphanumeric of each `-` or `_` separated segment, lowercased and joined. A
name yielding fewer than two of them uses its own first three alphanumerics
instead. `kontora` gives `kon`, `deployment_tools` gives `dt`, `sigil` gives
`sig`. A project can pin a prefix with `prefix:` in its config entry.

## History

Each finalized stage run appends a record:

```yaml
history:
  - stage: plan
    agent: claude-opus
    model: haiku
    effort: low
    exit_code: 0
    started_at: 2026-03-01T10:01:00Z
    completed_at: 2026-03-01T10:05:00Z
    session_kind: claude
    session_ref: 2f1e0c7a-9b3e-4d21-8f77-0c1a5e6b2d44
```

Supervised records may also have `run_outcome`, `outcome_reason`, and
`invocation_id`. `exit_code` is runner exit status (synthesized for interactive
Claude), not task delivery. `-1` means recovery could not observe the runner
status. The semantic outcome is final after hooks and child
checks; blocked with exit zero is not completed delivery. Legacy entries without
`run_outcome` remain unverified task outcomes: do not infer completion from their
exit codes or prose. Summaries, statistics, metrics, and CLI/browser views must
preserve that distinction. A standalone supervised child's real history is not
also counted as a synthetic legacy run.

Graph rows retain execution, visit, fingerprint and template provenance.
A suspended agent records `run_outcome: waiting`, with `next_step`, `wait`, `wake`,
and `continuation` evidence when applicable. Waiting contributes run totals, time and tokens,
but not success, failure, unverified counts or first-pass judgments.
Intentional continuation is not a failure retry. Declared waits and probes create no agent rows.
Graph logs retain `<node>.<visit-id>.<invocation-id>.log`, with fallback for older visit logs.

`model` and `effort` are what the run resolved to, not what the agent reported
running as. `session_kind` and `session_ref` name the agent's own session file;
`kontora sessions` turns them back into paths. Both are absent for an agent
that is neither claude nor pi.

## Compatibility

- Epic activation: Upgrade every daemon and client sharing the ticket directory before activation.
  Older versions treat all epics as passive and can overwrite supervisor status.
  Do not run mixed versions against activated epics.
- Epic defaults and custom `running_status`: See `kontora skills show config Compatibility`.
- Durable waits: See `kontora skills show pipelines Compatibility`.
