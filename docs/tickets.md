# Ticket Format

Tickets are markdown files with YAML frontmatter. They live in the directory specified by `tickets_dir` in the [configuration](configuration.md). Any tool that can write a markdown file — a text editor, Obsidian, a script — is a valid client.

For your first ticket and run, follow [Getting started](getting-started.md). This page describes the ticket file format and lifecycle.

Kontora lists every valid ticket file that has an `id`, even when the file does not have `kontora: true`. Files without an `id` are treated as ordinary notes and are hidden. Tickets without `kontora: true` are shown with a `not a kontora ticket` marker and must be initialized before Kontora will run an agent for them.

Deleting the markdown file removes the ticket from the daemon and web UI, but does not clean up any git worktree. If you want the normal cleanup path, cancel the ticket before deleting its file.

## Example

```yaml
---
id: kon-q88f
kontora: true
status: todo
path: ~/projects/kontora
created: 2026-02-25T19:39:45Z
---
# Add GoReleaser to kontora

Automate GitHub Releases with zig cc cross-compilation.
```

## Description editing

The ordinary ticket editor and epic brief editor change only the text before the first `## Notes` line. Surrounding whitespace on that line is ignored. The editors show everything from that heading onward as read-only content, including later sections. Use note actions to change notes. Use `kontora update TICKET_ID --body-file FILE` to edit later sections or intentionally replace the entire body, including notes.

Description saves merge with the current stored tail inside a transaction. They preserve note formatting and identities even if the browser has not received a note event. Saves for the same ticket remain ordered when its editor closes and reopens. Acknowledgements do not replace text typed after submission. Failed drafts remain in the current browser page; reloading the page loses them. Separate browser sessions do not detect conflicting description edits.

The whole body, including notes and later sections, remains available to stage prompts.

## Move between servers

When [ticket transfers](remote.md#move-an-existing-ticket-between-machines) are enabled,
you can move an idle ticket between the local board and a directly connected server.
Unqueue it or clear its schedule first. Active runs, workflow waits, pending annotations,
unresolved launches, managed tickets, archived tickets, epics and tickets with file inputs
cannot move. A ticket with the same ID on the destination blocks the move.

The ticket keeps its ID, description, notes, reactions, custom fields and history.
The destination opens it without the old workflow position. Earlier runs appear as
imported history. The old machine keeps its logs, sessions, worktrees and unpushed
changes. Moving the ticket back does not resume a previous agent session.

Related tickets stay on the original board. Check dependencies and links: a reference
can be missing or resolve to a different ticket on the destination.

## Claim from a secondary folder

Configured [secondary folders](configuration.md#secondary-ticket-folders) appear on
the web board beside primary tickets. Machine tags show where tickets came from.
Find the folder path in desktop tag tooltips, command palette results, or the
phone ticket detail. Secondary tickets support description, execution settings,
notes, reactions, summary, and folder-local relationship edits in every status.
They cannot run, change stage, schedule, initialize, archive, restore, delete, or
open an agent-backed review through this daemon.

Use **Set status** or drag an idle secondary ticket to **Open**, **Human review**,
**Done**, **Cancelled**, or a configured custom column. The ticket stays in its
source folder. Changing status clears any scheduled pickup. The source daemon
can still react to the change, for example by unblocking a dependent ticket.
Active runs, workflow waits, managed tickets, and passive epics cannot change
status from a secondary folder.

Open a secondary ticket and select **Run here…** to review the transfer and the
local run settings. On the desktop board, dragging to **In progress** opens the
same confirmation. The ticket stays in its source folder until you confirm.

For enrolled tickets, select **Edit** to change the workflow, agent, repository
path, branch, base branch, or notifications. **Reset** restores the saved settings.
The run starts at the beginning of the selected workflow.

**Move only** moves the ticket and its reaction sidecar into this daemon’s tickets
folder under the same ID. **Move & run** also requests a run. Both save any edits
in the destination file. If the run request fails, the ticket stays in the
destination folder.

If the saved workflow is not configured here, select a workflow in the dialog or
use **Move & set up** to choose one after the move. Tickets that are not enrolled
in Kontora also use **Move & set up**. Epics offer **Move here** only.

The browser saves the editor first. If saving fails, the move stops and the draft
is kept. The move requires the revision the browser reviewed and refuses:

- Active execution, including custom running statuses, stale `in_progress`, invocation markers, or pending annotations.
- Managed tickets or controlled source boards.
- Symlinked or nonregular ticket and sidecar files.
- Destination ticket, reaction, log, or reserved execution identities.
- Changes to the source since the reviewed revision.

A stale `claimed_by` alone does not prevent the move. The destination is set to
`open`, and runtime, scheduling, archive, and current error/log fields are cleared.
An agent epic keeps its supervisor's saved answers and turn history, but loses its
publication decision, tool receipts, wait and verified head; record the
publication decision again on the destination board.
Enrollment, custom fields, relationships, summaries, notes, and history are kept.
A move on its own never starts an agent. A passive epic resumes normal
derived-status handling in primary storage.

The move does not transfer dependencies, links, parents, or children. Links, parents, and
children remain folder-local. Primary dependencies can resolve a unique match in a
configured secondary folder. The confirmation warns about missing references and primary namesakes.
Imported history retains its summaries and timestamps, but does not use primary logs
or costs. `imported_history_count` marks that history prefix. Later local stage runs
keep distinct indexes. Source worktrees, logs, sessions, and journals are not moved.

Transfers use ordered local locks, private backups, and no-overwrite publication.
Startup recovers pending transfers before primary discovery. Unresolved conflicts
retain recoverable files, exclude the destination identity from execution, and log
the transfer location for investigation. Do not remove these backups before resolving
the conflict.

All local writers must use an updated Kontora binary for coordination. Older binaries,
arbitrary editors, and independently synced machines can bypass the locks. The move
checks stored markers, not remote process health; manually clearing runtime markers
can defeat that protection.

## Frontmatter fields

### User-defined fields

Set these fields when creating a ticket, manually or with `kontora new`. Both `kontora new` and `kontora update` accept `--notify` and `--notify-channels`. The dashboard, [API](#notifications), and hand edits also support these fields.

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `id` | yes | — | Unique identifier, format `<prefix>-<4 alphanum>` (e.g., `kon-q88f`). |
| `status` | yes | `todo` | Current ticket status (see [Status lifecycle](#status-lifecycle)). On a passive epic it is derived from the children. On an agent epic it tracks the supervisor. |
| `kind` | no | — | `epic` for a ticket that groups others; absent for ordinary work. See [Epics](#epics). |
| `epic_execution` | no | — | Empty for a passive epic; `agent` after explicit activation. Invalid on ordinary tickets. See [Epics](#epics). |
| `pipeline` | no | — | Configured pipeline name, stored at creation or initialization using the [default precedence](configuration.md#projects). Empty means standalone execution with the ticket's agent or `default_agent`. |
| `agent` | no | — | Override the agent for this ticket. Applies to standalone tickets and every stage except [artifact nodes](configuration.md#artifact-nodes) with `agent_source`. Filled in at creation from a matching [project](configuration.md#projects) when one is configured and no agent is given. |
| `path` | yes | — | Path to the repository (supports `~`, e.g., `~/projects/kontora`). |
| `base_branch` | no | — | Branch the ticket's work branch starts from. Empty means the repository's default branch. See [Base branch](#base-branch). |
| `created` | no | — | RFC 3339 timestamp. Set automatically by `kontora new`. |
| `scheduled_at` | no | — | RFC 3339 instant at which the daemon moves an `open` ticket to `todo`. See [Scheduled pickup](#scheduled-pickup). |
| `deps` | no | — | Ids of the tickets this one waits on. The scheduler holds the ticket back until every one of them is resolved; see [Relations](#relations). |
| `links` | no | — | Ids of related tickets. See [Relations](#relations). |
| `parent` | no | — | Id of the epic this ticket belongs to. See [Relations](#relations). |
| `children` | no | — | On an epic, the manual order of its sub-tickets. Order only; membership is what each child's `parent` says. See [Epics](#epics). |
| `notify` | no | — | Subscribed statuses. Unset inherits defaults at creation or explicit initialization/start; `[]` is persistent Off. See [Notifications](#notifications). |
| `notify_channels` | no | — | Channels this ticket's notifications go to, above the project's and the global default. See [Notifications](#notifications). |

#### Relations

`deps`, `links` and `parent` name other tickets. On the **Ticket** tab, **Depends on** shows what the ticket is waiting for and how many direct dependencies are done. **Related** shows `links`, and **Unblocks** shows the derived `blocks`. Select a known ticket to open it. On desktop the parent appears in the breadcrumb between **Board** and the open ticket’s ID.

`deps` and `links` are written by [`kontora dep`, `kontora undep`, `kontora link` and `kontora unlink`](cli.md#relations). Set `parent` with `kontora new --parent`, `kontora ticket reparent` or the epic page. Clear it with `kontora ticket unparent`. Only `deps` controls scheduling, through [dependency-aware scheduling](#dependency-aware-scheduling). `parent` supplies epic context and can select a creation or initialization default; it does not set execution order.

```yaml
deps: [kon-a1b2]
links: [kon-c3d4, kon-e5f6]
parent: kon-9zzz
```

Both the flow form above and a block sequence are read. The relationship block marks a missing ticket ID as **not found**. The frontmatter still points to that ID, but there is nothing to open.

Two more relations are derived on read rather than stored, because each edge is written on the other ticket alone. `blocks` is the reverse of `deps`: the tickets whose `deps` name this one. `children` is the reverse of `parent`: the tickets whose `parent` names this one. They are read by scanning every ticket file, so both cover tickets the board hides.

`children` renders as a sub-ticket tree at the top of the ticket tab, one row per child with its title, id, stage and elapsed time, and a `3 of 5` rollup counting the children that are `done`. The tree draws 12 rows before it offers a reveal for the rest, and a click on a row opens that child. A ticket with no children draws no tree.

#### Epics

An epic has `kind: epic` and no pipeline. Its body holds the shared brief, design, decisions and success criteria for its children.

An epic starts passive, with no `epic_execution` value. A passive epic runs no agent and creates no branch, worktree or run history. Its status summarizes its children. Existing epics stay passive until explicitly started.

```yaml
id: kon-e7c1
kontora: true
kind: epic
status: in_progress      # derived, written back by the daemon
path: ~/projects/kontora
children: [kon-b12e, kon-c04d, kon-9b31]   # order only
```

Create an epic and an open child:

```bash
kontora new --kind epic --status open "Add authentication"
kontora new --parent EPIC_ID --status open "Implement the login API"
```

Replace `EPIC_ID` with the ID printed by the first command. In remote mode, add `--path` with the repository path on the daemon host to both commands.

To move an existing ticket into an epic or remove it, use the daemon and full IDs:

```bash
kontora ticket reparent --source primary TICKET_ID EPIC_ID
kontora ticket unparent --source primary --expected-parent EPIC_ID TICKET_ID
```

`unparent` refuses to clear a different parent. Both child creation and reparenting require an existing epic. Epics cannot nest.

An ordinary child of any actual epic can use the matching project's
`epic_child_pipeline`. This applies under passive and agent epics, independently of
supervisor activation. Missing or ordinary-ticket parents do not qualify.

Pipeline precedence at creation or initialization is:

1. Explicit request, including `none` for standalone execution.
2. Stored nonempty pipeline, during initialization only.
3. Project `epic_child_pipeline`, for an actual epic child.
4. Project `pipeline`.
5. Global `default_pipeline`.
6. Standalone execution.

Kontora stores the resolved pipeline in the ticket, not a live link to a default.
Config changes, reparenting and detail-path edits do not replace stored pipelines. `none` stores a blank, not a
separate opt-out flag. The desktop ticket page’s **Run…** confirmation uses the
managed draft’s saved settings. If you open the full setup form instead, for
example with **Run…** from the card menu, a managed draft with no stored pipeline
preselects **none (single run, no stages)** so it stays standalone. You can select
the inherited default instead. Unmanaged tickets with no stored pipeline still
default to inheritance, and direct initialization requests can fill a blank unless
they pass `none`. Agent resolution stays independent of the pipeline opt-out.

`epic_child` in API responses is an ephemeral membership snapshot for previews.
It is not frontmatter or authoritative default resolution. Browser inheritance omits
`pipeline`; explicit standalone sends `none`. Creation and initialization resolve the
current default at submission.

For a child ticket, Kontora adds the epic id, title and a brief-reading command to each non-empty agent prompt. This includes pipeline stages, standalone runs and resumed runs. The agent is instructed to run `kontora view --body EPIC_ID` before starting and keep its work scoped to the child. The brief and notes are not copied into the prompt. Missing parents and parents that are not epics add no context.

The daemon rewrites a passive epic's status whenever its children change. Archived children are ignored. Any child in `todo`, `in_progress`, `paused` or `human_review`, or active in a custom status, gives `in_progress`. Otherwise, terminal children with at least one `done` or legacy `closed` give `done`. All remaining children `cancelled` gives `cancelled`; anything else, including no children, gives `open`.

A passive epic's brief stays editable in every status. Manual status changes, pause, retry, skip and schedule are refused. Archiving stops status derivation; restoring resumes it.

Open the epic from the Board sidebar and select **start epic**, or select **Start epic…** on its ticket page. Submit the setup form with **Start epic**. From the CLI, use `kontora run EPIC_ID` or `kontora init EPIC_ID --status todo`. Remote `init` also requires `--path` with the repository path on the daemon host. Activation writes `epic_execution: agent` and queues the epic. Creating an epic, editing its brief or changing its children does not activate it. The epic and every child must name the same Git repository. Linked worktrees and symlink paths to that repository are allowed. Passive epics can group different repositories until activation.

Before activation, set `epic_child_pipeline` on the epic's project. Choose a
pipeline that commits locally without publishing. Activation and the epic's Run
and Retry paths retarget `open` or `todo` children with no recorded run activity
or pending annotation. Kontora resets initialized children to the pipeline entry
stage and clears the stage on uninitialized children. It records each change in a
system note. Other children keep their pipelines. Local Move and Plannotator rework
do not retarget children.

The supervisor runs standalone in the epic's branch and worktree. It creates
children without `--pipeline` to use the project default. It must not change
child pipelines, edit project defaults or bypass review stages. Each child runs
in its own branch and worktree. Display order does not set execution order.

The supervisor runs in short turns. Each turn inspects the epic, starts or
integrates children, and ends with one result: `yield`, `complete` or `blocked`.
A `yield` parks the epic: its status is `paused` with no `last_error`, and
`supervisor_state.wait` names the children it watches and the open question, if
any. A parked epic uses no supervisor slot. It keeps its branch and worktree, and
no other ticket can claim that branch while it waits. Kontora queues the next turn
in the same worktree when the operator answers the question or a watched child
reaches an outcome: it pauses, reaches `human_review`, `done`, `cancelled` or
`archived`, leaves the epic, or its dependencies become ready. Starting a child,
its stage advances and edits to its notes or summary do not wake the epic. Queued
turns run with `auto_pick_up: false`, like an explicit Run.

The epic page has a Supervisor tab. It shows why the epic waits, the questions and
answers, the watched children and the publication decision. Answer the open
question there; the same answer sent twice is saved once, and an answer to an
older question is refused. Kontora records turn state in the epic's
`supervisor_state` field; do not edit it by hand.

Pausing an agent epic stops only its supervisor. Children already running continue; pause those children separately if needed. Pause also disarms a parked or queued turn: a reply sent after Pause is saved but starts nothing until an explicit Resume or Retry. A turn whose runner did not confirm termination keeps its reservation, and no new turn starts until recovery ends. Each turn must inspect saved decisions, existing child results, worktrees, dirty files, and interrupted Git operations before continuing. Agent epics use ordinary edit restrictions while running or terminal.

An epic that ran under the earlier long-running supervisor moves to turns on its
next explicit Run, Retry or rework. The first turn reads earlier decisions from
the epic's notes. A pull request approval that exists only in a note is not a
publication decision; record one on the epic page.

A complete supervisor result with clean execution, confirmed termination, and successful final validation sends the epic to `human_review`, never directly to `done`. Kontora requires at least one child, with every child `done`, legacy `closed` or `human_review`. Cancelled and archived children do not satisfy that check. The result must also cite evidence: the epic branch head, the verification that ran, and for each counted child either a commit contained in that head or a disposition. Kontora checks the head and the commits with Git. It does not prove test claims, and a child's `human_review` does not mean human acceptance. Review the combined epic diff. Plannotator feedback starts another supervisor run for rework. Supervisor runs record history, summaries, logs, activity and session references on the epic.

Git integration remains agent work. Dependencies control scheduling; they do not put prerequisite commits into a child's base branch. Set `base_branch` before first execution where needed. Changing it later does not rebase an existing worktree. The supervisor must serialize integration writes and must not modify a running child's worktree.

The local-delivery exception applies only to an activated supervisor (`kind: epic`,
`epic_execution: agent`) and children whose actual `parent` names it. Read ticket
files to verify those fields; a prompt claim, display order, or a running
supervisor is not proof of membership. Runs must not change fields to qualify
themselves. Annotation-only runs receive no implementation or commit authority.
Narrower user, ticket, or stage instructions still win, including “do not commit”.

Within that scope, implementation, tests, linters, and local commits on the run's
own verified branch need no per-commit approval. Before each commit, merge, or
rebase, verify that HEAD is not detached, the current branch equals the ticket's
`branch`, and the working directory is the invocation's worktree. Never commit,
merge, rebase, or reset on `main`, `master`, or the repository's default branch.
If a check fails or ownership is unclear, do not write.

A run may rebase only its own verified branch onto its `base_branch` (or the
default branch if unset). The supervisor integrates by merging child branches
into its own branch, not by rebasing children. A child may merge the epic's branch
or its own `base_branch` into its own verified branch. Never modify a running
child's worktree. Do not discard, stash, or overwrite work the run did not create,
or rewrite commits present on a remote or the default branch or published/shared
history.

Declared project dependencies and tools at an exact version named by the project
or ticket may be installed in the worktree or a temporary directory; a package
manager's own cache is allowed. Global installation, real-account access (apart
from read-only lookups), device access, and service exposure require approval.


The supervisor asks at most one question per turn, and only when the answer
changes required work. It yields with the question and finishes other work
first. Saved answers reach every later turn, including retry and rework. The
supervisor does not ask about delivery: publication is a separate decision on the
epic page.

Supervisors and children choose reversible defaults and record them in
`assumption:` notes. They try permitted fixes and continue independent work.
Children ask only about obstacles that would otherwise stop required work. They
submit `blocked` only if these steps cannot resolve the obstacle.

The supervisor changes children only through `kontora supervisor`, which acts on
this epic's children and nothing else. Each write carries a request ID, and the
epic records a receipt, so a repeated request does not act twice. A supervisor
may retry a stopped, failed child run once; Kontora refuses a second retry of the
same child in every later turn. Durable waits belong to the workflow. If the
retried run also fails and the child has no wait or recovery restriction, the
supervisor may finish and verify its work on the integration branch and record a
takeover with the integrating commit. Kontora then marks the child `done`.

A local environment failure is not a code or test failure. Record the limitation
once; retry the unavailable setup only after the environment changes. Inspect
existing CI workflows and saved decisions. Use approved CI when it covers a
missing check. Remote writes still require specific user approval.

An operator may defer verification to CI or final cutover. Intermediate stages
can then complete once their remaining assigned work is done. Keep the configured
review, fix, and commit stages, including stage-specific commit or push restrictions.
Record each missing check, its execution location, and the exact commit or tree
it verifies. A draft pull request is a verification handoff, not acceptance.
Missing checks remain unverified until matching results exist.

Supervisor turns submit a version 4 result (`yield`, `complete` or `blocked`).
Children of activated epics must submit a result allowed by the current
invocation, including on resume and rework. Supervised list steps and graph
agents can report `failed` to apply the stage’s failure policy. Use `blocked`
when you need intervention. A custom `system_prompt` does not change the rules. Missing
or invalid results after a clean run pause the same stage; notes or exit zero do
not substitute for a report. Non-graph unrelated tickets and passive-epic
children, annotations, and assistant-only runs retain their existing
requirements. Graph agent nodes independently require version 2 results, or version 3 with `wake`.
See [Supervised results](cli.md#supervised-results) for schema and transports.

Only the supervisor may publish the epic branch, and only through `kontora
supervisor publish`. It needs a `pull_request` publication decision recorded on
the epic page: remote, repository (`owner/name`), head (the epic branch) and base.
Recording the decision does not start a turn, and saves the remote's current URL.
Before it pushes, Kontora checks the completion rules, that the remote still has
that URL and points at the approved repository, and that the head is the epic
branch. If the remote URL changes, record the decision again. It reuses the pull request it opened before for
the same destination, or an open one for the same head and base, and opens one
otherwise. Rework pushes to the same branch and pull request. Without a decision,
or with `local`, the combined result stays local. Children do not publish epic
work by any route, including pushes, PRs, releases, and artifact uploads. Every
other off-machine write needs specific approval for the action and destination. A
pipeline name, stage prompt or activation does not grant approval. Read-only
lookups remain allowed.

Kontora enforces the destination and completion checks only on the `kontora
supervisor publish` path. The other limits are agent instructions, not runtime
enforcement or an OS security boundary. The supervisor's worktree still has `git`
and `gh`, and it can edit its own epic file. If no web token is configured or
`web.trust_loopback` is set, it can also call the publication endpoint.

Supervisors use a separate pool: `max_concurrent_epic_supervisors`, default `4`, in addition to `max_concurrent_agents`. At default settings, epics can add four agent processes beyond the worker limit. The queue chooses the oldest eligible ticket whose pool has capacity.

Upgrade all clients and daemon binaries that read the config before adding
`epic_child_pipeline`; older strict-YAML loaders reject the key.
Upgrade every daemon and client sharing the ticket directory before activating an epic. Older versions treat all epics as passive and can overwrite supervisor status through child rollups. Do not run mixed versions against activated epics.

`children` orders the sub-tickets and nothing else. Membership is what each child's `parent` says, so an id here that names no child is ignored on read, and a child the list does not name sorts after every child it does, by `created`. Dragging a row on the epic page writes this one list, and writes no child file.

Deleting an epic through the dashboard or API, including CLI remote mode, clears each child's `parent`. Local `kontora delete` and direct file deletion leave those references unchanged. No child file is deleted or archived.

#### Base branch

Kontora normally cuts a ticket's worktree from the repository's default branch. Set `base_branch` to start it somewhere else:

```yaml
base_branch: develop
```

The value must name a branch. Kontora looks it up as a local branch first (`refs/heads/develop`) and then as a remote-tracking branch (`refs/remotes/origin/develop`), so both `develop` and `origin/develop` work. Tags, raw commit SHAs, and revision expressions such as `HEAD~1` are rejected, even when the name looks like a branch: a `v1.0` tag does not resolve unless a `v1.0` branch also exists.

For tickets without a pull request or branch input, Kontora does not run `git fetch`, so `base_branch: develop` uses the local refs. A branch that exists only on the remote does not resolve.

The base applies once, when the worktree is first created. Changing `base_branch` afterwards does not move, recreate, or rebase the work branch, because that could discard the agent's work. It does change how later human reviews are built: the review diff is measured from the merge-base of the work branch and the resolved base, so a ticket based on `develop` shows only the agent's commits and not `develop`'s.

`base_branch` must not name the ticket's own work branch. That combination fails worktree creation and pauses the ticket. Without the check, git would silently check the base branch out and the agent would commit onto it.

When `base_branch` is set through `kontora new` or `POST /api/tickets` without a pull request or branch input, Kontora checks that the branch exists before writing the ticket file. The check is skipped for a ticket created with `status: open`, which is not ready to run and never reaches the repository check. A hand-written ticket or a value set through `kontora update` is not checked up front either, because the repository at `path` can change afterwards. Such a value surfaces later: `git worktree add` fails, the daemon pauses the ticket, and the resolution error is written to `last_error`.

#### Notifications

`notify` lists the statuses that trigger notifications for this ticket.
Kontora selects the first applicable list, without merging:

1. The explicit request.
2. The ticket's saved `notify`.
3. The [project's `notify`](configuration.md#projects).
4. Global [`notifications.default_statuses`](configuration.md#notification-defaults), initially unset.
5. No subscription.

An empty list (`notify: []`) is persistent Off at every level.
Missing, null, or blank ticket statuses are unset.
Saved choices survive later default changes.

Defaults are copied at ordinary creation and explicit initialization/starts, including older or imported tickets.
Explicit starts include run, retry, move to `todo`, advancing skip, workflow restart, and reviewer-requested rework or annotation runs.
Initialization uses the final requested path. Epic creation skips defaults; explicit activation applies them only to the supervisor.
Imports, daemon startup, config reloads, automatic pickup, stage progression, and wakes do not add subscriptions.

```yaml
notify: [human_review, done]
notify_channels: [tg]
```

Both a single status (`notify: done`) and a list are read. Any status works, including a [custom one](configuration.md#top-level-fields), plus the pseudo-status `waiting`.

By default, only a transition the daemon decided on its own sends. Set `notifications.all_changes: true` to also send for commands, API calls, dashboard actions, and file edits. The switch reloads live and does not distinguish people from agents or scripts. Eligible changes enqueue one notification per channel; unchanged statuses and derived epic statuses stay silent. The watcher can combine rapid file edits into one observed change.

A ticket's first sighting is always silent. With the switch on, a later crash-recovery change to `todo` or a recovery pause can send if the ticket lists that status.

A `done` notification includes the ticket's per-run `summary`, not `final_summary`. If the background pass writes `final_summary`, it does so after the notification fires.

Durable graph waits remain `paused`, displayed as Waiting from graph metadata.
Their parking notifications use `notify: [paused]`, with wait context when eligible.
They do not use the `waiting` subscription. Same-status changes and every wake are not guaranteed notifications.

`waiting` fires when a running agent blocks on a question, once per question rather than once per poll. It works for `pi` agents only: the marker behind it is published by the pi extension Kontora injects, so `notify: [waiting]` on a claude ticket never fires. The marker is polled every two seconds, so a question answered faster than that is legitimately never seen.

`notify_channels` names where this ticket's notifications go. It is resolved as the first non-empty of the ticket's list, its project's, and `notifications.default`; `none` in the list silences the ticket while leaving its `notify:` list readable, and the same channel twice is one message. See [notifications](configuration.md#notifications) for the channels themselves.

Three things that would otherwise make a ticket quiet with no explanation are warned about when the daemon reads it, at startup and on every later edit, and then ignored: a status in `notify` that nothing reaches, a channel name nothing answers to, and a `notify:` list that resolves to no channel at all. A malformed `notify:` value makes the whole ticket unparseable, the same as a malformed `deps:`.

Both fields are editable from the web UI. The setup form uses **notify me**; the **Details** disclosure on the **Ticket** tab uses **Notify**. The row has three presets: off, when it needs me (`[paused, human_review, waiting]`), and when it is finished (`[human_review, done]`). The full status set is behind `custom`.

The forms submitted with **Set up and run** or **Start epic** preselect the saved choice or the effective project/global default.
Untouched forms follow path and config changes, then omit `notify` so the backend resolves current defaults.
Saved or user-selected choices stay selected and submit an explicit array, including `[]` for Off.
Changing only channels does not select Off or stop the form from following status defaults.

The start dialog blocks submission until configuration loads.
If selected statuses have no route, the dialog explains the missing route instead of silently selecting Off.
Add a channel under [`notifications.channels`](configuration.md#notifications), or explicitly choose Off to start without notifications.
Choosing Off stores `notify: []`. With no configured channels, it also removes obsolete channel overrides.
With configured channels, Off keeps the ticket's channel choices. Channel changes reload without a restart.

The row states one inherited channel instead of asking for it. If no inherited route exists, the channel picker appears. The dashboard refuses to save or start until the ticket has a route, is silenced, or turns notifications off. The row in **Details** is editable only where the API accepts a frontmatter edit. A running ticket shows its setting but cannot change it because the agent owns the file.

The API accepts `notify` and `notify_channels` on creation, initialization, and update.
Omitted `notify` follows defaults at creation; initialization preserves a saved choice or resolves defaults when unset.
On update, omission leaves statuses unchanged. `notify: []` always stores Off and remains an empty array in ticket responses.
For `notify_channels`, omission preserves the override and `[]` removes it.
Changing only channels in **Details** leaves unset statuses unset.

The CLI flags take comma-separated lists.
On creation or update, `--notify ""` or `--notify none` stores `notify: []`.
`--notify-channels ""` removes the channel override; `--notify-channels none` writes `[none]` to silence delivery.
The CLI and API reject unknown statuses and channels; `none` is allowed only alone in a channel list.
API validation failures return 400. Hand edits instead produce daemon warnings.
Status choices do not change routing, `notifications.enabled`, or `notifications.all_changes`.

Older versions deleted `notify` when you chose Off, so historical Off choices cannot be recovered.
After you configure defaults, those tickets inherit at their next explicit start unless you select Off again.
Upgrade all participating clients and daemons: older writers can delete the new empty-list marker.
There is no reset-to-default action in the dashboard. Remove the stored `notify` field manually to restore default eligibility.

#### Create from the web board

**New ticket** opens a dialog over the board, or a full-screen sheet on a phone. Type a title and a description. The **Project**, **Workflow**, **Agent** and **Branch** buttons under them show what the ticket inherits. Select a button to change its value. For **Project**, pick a configured project, or type a repository path on the daemon host and press Enter. **File** shows the Markdown file that Kontora will write.

The footer sets when the ticket starts:

- **Draft** saves an Open ticket without running it. On the desktop ticket page, select **Run…** to review the saved settings, then select **Run**, or **Queue** if a dependency blocks it. Imported and scheduled tickets open the setup form instead; submit it with **Set up and run**.
- **Queue** moves the ticket to Todo and requests pickup, even when automatic pickup is off. If a dependency blocks pickup and automatic pickup is off, request a run again when the ticket is ready.
- **Schedule** keeps the ticket Open until a time. Pick a preset, or type a date and time or a delay such as `24h`. Choosing **Draft** or **Queue** again clears the time.

Press ⌘Enter or Ctrl+Enter to submit from anywhere in the dialog.

#### Create a ticket from a template

In **New ticket**, select **Blank ticket** in the header or press T. Search for
a [template](configuration.md#ticket-templates) and fill in its inputs. The
picker says whether the template's workflow may push. Optional inputs stay
hidden until you add them with their **+** buttons. The daemon renders the
preview: the title and brief, the
workflow, the machine and board, the target and any warnings. Editing an input
requests a new preview. Kontora ignores an answer to an earlier request.
**Save draft** or **Queue ticket** creates exactly the previewed ticket. If the
board, the config or the target changed after the preview, Kontora refuses the
creation and shows the new preview. Review it and submit again. From a terminal,
use [`kontora new --template`](cli.md#create-from-a-template). It runs the same
preview.

The ticket stores its values in `inputs`. A `textarea` value keeps its newlines
and indentation, a `boolean` keeps an explicit `false`, and a `ticket` input
keeps only the ID:

```yaml
template: implement-handoff
inputs:
  dry_run: false
  example: |-
    def handler():
        return 1
  source: kon-abcd
```

A ticket input is a reference. It does not set `parent`, `deps` or `links`.
Only a pull request or branch input selects the checkout.

Input edits and workflow switches use the same checks. Switching to a workflow
that requires an input the ticket lacks fails unless the same edit sets the
input. Changing an input invalidates an earlier review confirmation.

A `file` input takes a file from your computer. The browser computes its
SHA-256 for the preview and uploads the bytes only when you create the ticket.
The ticket stores the file's metadata. The daemon keeps the bytes, and each run
gets a fresh copy outside the checkout. The ticket detail view offers the file
as a download. A file cannot be replaced later, so a workflow switch that needs a
new file fails. See [file inputs](configuration.md#file-inputs).

```yaml
inputs:
  handoff:
    type: file
    id: 2f0c4e5b8a9d4c1e9b7a6d5c4b3a2f10
    name: chat-settings.zip
    size: 48213
    sha256: 4a1f…
```

#### Create a ticket from a pull request

In **New ticket**, pick a [template](configuration.md#ticket-templates) or a
workflow that asks for a pull request. Paste an open GitHub pull request link,
or enter `project:branch` or the ID of a ticket that has a pull request. If
several pull requests match, pick one from the list. Kontora fills in the
repository path, head branch, and base branch from GitHub. Check the preview
and save a draft or queue the ticket. If the pull request has changed since
lookup, review the new values before creating the ticket.

If the branch is checked out in another worktree, or another ticket is queued
or running on it, the lookup says so. You can save a draft, but queueing it
fails until the checkout is free. A Done ticket's checkout does not block the
ticket: the new ticket can [take it over](#take-over-the-checkout-of-a-done-ticket).
A pull request reference, which a workflow
declares with `mode: reference`, accepts forks and merged pull requests and
never changes the ticket's checkout.

A link such as `/?template=inspect-pr&pr=https://github.com/example-org/widget-api/pull/42`
opens the form with those values. Opening the link does not create a ticket.

The ticket keeps its template ID in `template` and its values in `inputs`.
The pull request supplies the path and both branches. To change them in the
board, edit the pull request input instead of the run settings. If the ticket
already has a checkout for a different branch or repository, create a new
ticket instead. Changing the PR updates an unchanged template description.
Kontora does not overwrite your edits to that description.

At pickup, Kontora checks that the PR is still open and uses the same head and
base branches. It fetches the head branch from `origin`. If the branch cannot
be fetched, the ticket pauses instead of starting from the default branch.
The Changes view still needs the base branch in your local refs.

#### Continue work from a ticket

Ticket details show **Follow up…** when a [template has
`sources`](configuration.md#follow-ups). A commit or pull request in
Deliverables has its own **Follow up…** for templates that accept that
delivery. Both open **New ticket** with the source fixed. Nothing changes until
you confirm the daemon's preview.

- **New linked ticket** creates an Open draft. Its `follow_up` field names the
  source and the selected delivery, and the two tickets are linked. The draft
  gets its own checkout when it runs. If the link fails part-way, the draft
  says so; choose **Repair link**. Submitting the same preview again returns
  the same draft.
- **Run here** runs one agent in the source ticket's checkout. The preview
  shows the checkout, branch and HEAD it will use. It refuses a ticket that is
  not in Human review or Done, a missing or changed checkout, local changes,
  and a branch another run holds. A missing checkout offers a linked ticket
  instead.

While an action runs, the ticket's `action_run` field reserves the ticket and
its checkout, also against offline CLI commands. Retry, moves, review
completion, archive, deletion and worktree cleanup wait until it ends. The
action gets its own history entry with `kind: action`, its own invocation, log
and outputs, and the HEAD and local changes it left. The ticket returns to
Human review, keeps its checkout, earlier history and final outcome, and
needs a new review. **Stop action** stops a running action. If the daemon
restarts, it settles the reservation before it picks up work: it accepts a
result the agent published, and never starts the agent again. If it cannot
confirm that the agent stopped, the action shows **needs recovery**; check
that the agent is gone, then choose **Release action**.

#### Create a ticket from an existing branch

In **New ticket**, pick a template or a workflow that asks for a branch. Choose
a configured project and type the branch name. Leave **base** empty
to use the default branch of `origin`. Press Enter or select **Check branch**.
The summary shows the commit where the checkout starts, whether that commit is
local or from `origin`, and the base commit. Editing any of the three fields
clears the result until you check again.

The input is stored like this:

```yaml
path: ~/projects/widget-api
branch: feature/widget
base_branch: main
inputs:
  target:
    type: git_branch
    project: widget-api
    branch: feature/widget
    source: local
    sha: 1234567890abcdef1234567890abcdef12345678
    base: main
    base_sha: abcdef1234567890abcdef1234567890abcdef12
```

`path`, `branch` and `base_branch` follow the input. To change them, edit the
input in **Inputs**. Kontora refuses an edit that would move a ticket with a
checkout to a different branch or project. You can check the same branch again
after the ticket has a worktree, for example to save its new tip. A valid edit
regenerates an unchanged template description and keeps notes. Kontora refuses
a workflow switch between a pull request and a branch input if the template
cannot render the new input into the brief, unless the same edit replaces the
description.

Before the first checkout, Kontora repeats the lookup. If the branch moved, was
deleted, or is now checked out somewhere else, or if the base on `origin` no
longer contains the saved base commit, the ticket pauses before an agent starts.
Check and save the input again to continue. If a Done ticket's checkout holds
the branch, the ticket [takes it over](#take-over-the-checkout-of-a-done-ticket)
instead of pausing. Kontora never creates the branch from the base and never
resets an existing branch.

The base commit is fetched into the repository for the merge, but Kontora does
not move the local base branch or `origin/BASE`. A private ref keeps the base
commit until the worktree is removed, and a retry fetches it again if it is
missing. Before each stage, Kontora
checks that the worktree is the one it recorded for the ticket, is on the saved
branch and still contains the starting commit. A hook that switches the branch
or resets past the starting commit pauses the ticket. On retry, Kontora reuses
the recorded worktree and keeps local commits and an interrupted merge.
Cleanup removes the worktree and keeps the branch. Kontora does not push the
branch unless the workflow does. Another ticket without a pull request or
branch input cannot reuse this worktree for the same branch name; its run
pauses.

#### Take over the checkout of a Done ticket

A ticket with a pull request or branch input runs in its own checkout of the
branch, and Git allows only one checkout of a branch. When the worktree of a
Done ticket holds the branch, the new ticket takes that worktree over when it
starts. Kontora moves it with `git worktree move` to the new ticket's worktree
path and records it as the new ticket's checkout. Ignored files, such as
installed dependencies and build output, move with it. Both tickets get a note
with the old and the new path. The ticket preview says which checkout moves.

Kontora takes over the checkout only if all of these are true:

- The ticket that holds it is Done, and no run, review, action, workflow wait
  or board transfer holds that ticket.
- Kontora recorded the checkout for that ticket.
- The checkout has no uncommitted changes and no untracked files. No merge or
  rebase is in progress, and Git does not report the checkout as locked or
  prunable.
- Nothing exists at the new ticket's worktree path.
- The branch passes the checks for a new checkout. For a pull request, the
  local branch must be at the pull request head on `origin`. For a branch
  input, the branch must still be at the saved commit.

If a condition is false, the preview gives the reason, and a ticket that
starts anyway pauses with it. A ticket in Human review keeps its checkout
until you move it to Done.

The `worktree_created` hooks run for the moved checkout. The `worktree_removed`
hooks do not run for the Done ticket, and its later cleanup does not remove the
moved checkout.

#### Scheduled pickup

`scheduled_at` holds the instant an `open` ticket becomes `todo`:

```yaml
status: open
scheduled_at: "2099-09-01T07:00:00Z"
```

Write it with [`kontora schedule`](cli.md#kontora-schedule-ticket_id), with `kontora new --at`/`--after`, or from the dashboard: the ticket detail panel, the schedule scope in the command palette, **Schedule for later** on the new-ticket page, or the phone's schedule sheet. Kontora stores the instant in UTC with second precision.

Enter a date and local time (`2099-09-01 09:00`) or a delay (`90m`, `24h`, `3d`, `2w`). The CLI also accepts RFC 3339 instants such as `2099-09-01T09:00:00+02:00`. A date without a time is not enough. The new-ticket page requires a future time when you submit. If you type a delay there, the preview shows the delay rather than a fixed timestamp: the browser measures it from submission.

A scheduled ticket stays in Open until it is due. Its card shows the pickup time in your time zone. The schedule does not reserve an agent or guarantee a start time.

At or after that instant the daemon writes `status: todo` and removes `scheduled_at` in one save, then hands the ticket to the ordinary pickup rules. It does not bypass them:

- With [`auto_pick_up: false`](configuration.md#top-level-fields), request a run with **Run now** in the ticket menu or with `kontora run`.
- With automatic pickup on, [dependency-aware scheduling](#dependency-aware-scheduling) queues the ticket when all its dependencies are resolved.

The daemon rebuilds its wake-ups from the ticket files at startup, so a schedule survives a restart. One whose deadline passed while the daemon was down is promoted on the first pass after the initial scan.

A promotion is deferred, not lost, while a run or a Plannotator session owns the ticket; it happens once that ends. A value the RFC 3339 parser rejects is left alone and shown as it stands, so a hand-edited typo leaves the ticket open rather than starting it at an instant nobody asked for.

`kontora run` on a scheduled ticket removes the timestamp and sets `status: todo` in the same save. The daemon queues a dependency-ready ticket even with `auto_pick_up: false`. Every other lifecycle move off `open` drops the timestamp too: `retry`, `skip`, `move`, an `init` that queues the ticket, and parking the ticket for an [annotation run](configuration.md#plannotator). Each of them has already answered the question the schedule was asking. An uploaded `.md` file loses any `scheduled_at` it carries, for the same reason the upload is clamped to `open`: it arrives as a draft, not as a run request.

#### Automations

[Automations](automations.md) run agents directly from entries under `automations:` in the daemon's YAML configuration.
They do not create tickets, inherit ticket pipelines, or use ticket lifecycle controls.
Each automation run has its own number, result, terminal, and logs.

Use `scheduled_at` for one-time promotion of an existing ticket.
Use an automation for a recurring prompt or a manual run of that saved prompt.
Automations share agent capacity with tickets, but their enabled schedules and manual requests work with `auto_pick_up: false`.

Pause disables future scheduled runs without cancelling accepted runs. Stop targets an automation run; deletion stops its unfinished work.
Overlap policies are `skip`, `queue`, and `replace`. Queue keeps at most one pending run; replacement waits for confirmed termination.
Ticket deletion does not affect automation history or receipts.

### Daemon-managed fields

These are set and updated by the daemon as the ticket progresses through its pipeline. Do not edit them manually while the daemon is running.

| Field | Description |
|-------|-------------|
| `kontora` | Boolean. When `true`, the daemon may manage and execute this ticket. Tickets without `kontora: true` are still listed, but are not auto-picked up and cannot be run/retried/skipped until initialized. Set by `kontora init`. |
| `stage` | Legacy pipeline stage name, or graph node ID. A new graph starts at its configured `entry`. |
| `graph_state` | Graph execution identity, revision, fingerprint, visits, loop counts, last result and trace. Version 2 also retains waits, wake context, wait history and queued continuation intent. Do not edit it to restart work. |
| `attempt` | Retry counter for the current stage. Reset to 0 on advance/back. |
| `started_at` | When the current stage started. |
| `running_status` | Snapshot of a custom-active stage's actual status. Written atomically with `status` on claim; absent or empty for default execution and parked tickets. |
| `completed_at` | When the ticket finished (status became `done`). |
| `branch` | Git worktree branch. Set it before pickup to choose the name. If empty, the default is `<prefix>/<title-slug>-<ticket-id>`; [`branch_naming`](configuration.md#branch-naming) mode `off` uses `<prefix>/<ticket-id>`. The daemon stores a slug name before worktree creation and stores the ID-derived name after worktree creation succeeds. |
| `history` | List of completed stage records. |
| `imported_history_count` | Number of history entries imported by Claim. Imported rows never use local artifact or cost enrichment. |
| `last_error` | Error message from a failed run or a workflow error, such as a failure to register a deployment wait. |
| `summary` | Summary of the stage run that ended most recently: the text the agent wrote with `kontora summary`, or its final session message as a fallback. Cleared when a new stage starts; each stage keeps its own copy on its `history` entry. |
| `final_summary` | Summary of the whole ticket. A successful terminal run with [`final_outcome: true`](configuration.md#final-outcomes) can supply it directly. Otherwise, a background pass can write it after a successful pipeline exit or successful Plannotator rework on a legacy pipeline. A new run clears the field. |
| `follow_up` | The ticket and delivery a linked follow-up continues, and the key of the confirmed preview. See [Continue work from a ticket](#continue-work-from-a-ticket). |
| `action_run` | Set while an in-place action reserves the ticket and its checkout: its ID, template, agent, state (`reserved`, `running` or `recovery_required`), checkout and HEAD. Do not remove it while the agent may still run. |
| `claimed_by` | The daemon [`instance_name`](configuration.md) that last picked up the ticket. The daemon writes it with the execution claim and checks it during default or custom-active execution. Graph Retry and Restart at `entry` also check it on stopped tickets. |

The background pass requires at least two history entries with a nonempty summary
or outcome reason. Annotation runs do not count. The last stage's agent reads the
ticket and those history entries without tools. The agent has two minutes to
respond. By default, the summary explains what the ticket asked for and what was
done. A ticket with only a title gets the description of the work alone.
Set [`summary_prompt`](configuration.md#the-stage-brief) to change these instructions.
If the pass fails, Kontora logs the error and leaves `final_summary` empty.

### Custom fields

Any field not listed above is preserved through round-trips. The daemon will not overwrite or remove fields it doesn't recognize:

```yaml
---
id: poi-q88f
status: todo
pipeline: default
type: ticket
priority: 2
tags: [ui, backend]
---
```

### Plugin ticket fields

An API 2 package can add optional fields to the primary board. The key is the
configured instance and field name, such as `triage/priority`. The `priority: 2`
above still belongs to you. Neither it nor `another/priority` supplies a value
for `triage/priority`. Sorting by priority does not change pickup order.

On desktop or phone, add values under **Ticket fields** when creating an
ordinary or template ticket, or edit them in ticket detail. A template preview
includes your choices. The daemon saves them before
pickup. Leave a field unset to omit it, or clear a saved value to remove it.
`false`, `0` and an allowed empty string are values, not ways to clear a field.
Fields are public ticket data. Never put secrets in them.

Connect directly to the owning daemon, not through a peer board or a secondary
folder. Running and managed tickets cannot take field edits. If another editor
saves fields or the applied schema changes, the daemon rejects the entire patch.
Compare your draft with the latest values before reapplying changes. Description
edits and Notes use separate checks. See [CLI examples](cli.md#plugin-ticket-fields).

In the board filters, choose a field and match a value, presence or absence.
Add another value for the same key to match either. Choose **Sort by field**
to order the results. Saved views remember both choices. The package decides
which fields support each option. Filters apply before counts and paging,
including in Human review. Within each section, ascending
order is numeric for integers, `false` before `true` for booleans, declaration
order for enums and lexical order for other strings. Missing and invalid values
sort last in either direction. Ties keep the usual order. [Stats](api.md#stats) groups shipped
tickets by **current** enum or boolean value, including missing values and
archived tickets in scope. Changing a field can change a breakdown for an earlier period.

Kontora stores the values in Markdown. For example, an instance named `triage`
of a package named `review-tools` might write:

```yaml
plugin_fields:
  format: kontora/v1
  instances:
    triage:
      identity: review-tools
      version: 1
      values:
        priority: urgent
```

`version` identifies the field format, not the package release. The encoded
`plugin_fields` block, including inactive instances and comments, is limited to
64 KiB. Offline edits, upload, archive, restore and transfer preserve the data.
Disabling the package hides its values. Restoring a compatible declaration under
the same instance key makes them visible again.

Kontora does not adopt an unmarked `plugin_fields` key or rewrite incompatible
values on read. The ticket stays readable. Use `kontora view --fields --json ID`
to identify conflicting storage or invalid keys without exposing invalid values.
Restore the matching declaration or explicitly migrate the data before editing
the affected fields. Avoid duplicate keys, anchors, aliases and merges in the block.

## Body

Everything after the closing `---` is the ticket body. It's standard markdown.

The first `# Heading` is treated as the ticket title and is available in prompt templates as `{{ .Ticket.Title }}`. The full body is available as `{{ .Ticket.Description }}`.

## Status lifecycle

```
open → todo → in_progress → done ──────→ archived
                   ↓                       ↑
            paused / cancelled ────────────┘
```

| Status | Meaning |
|--------|---------|
| `open` | Drafted but not ready for the daemon to pick up. A [`scheduled_at`](#scheduled-pickup) stamp moves it to `todo` at a set time. |
| `todo` | Ready for the daemon. The scheduler picks it up in creation order, once its `deps` are resolved. |
| `in_progress` | An agent is currently working on it. |
| `paused` | Paused by a policy or user, or parked in a durable graph wait shown as Waiting. A paused status alone does not prove that the previous work stopped. |
| `human_review` | Parked for a person to look at, by a stage policy or `kontora move`. The agent's work is finished, so this releases the tickets that depend on it. |
| `done` | All pipeline stages completed successfully. |
| `cancelled` | Manually cancelled by the user. |
| `archived` | An old closed ticket, hidden from the main views. Terminal; still on disk. |
| `closed` | Read-only compatibility. Tickets written by the external ticket CLI carry it. Kontora reads it as closed: it releases dependents, `kontora ls --closed` shows it, and the archive sweep accepts it. No command writes it. |

The daemon only picks up tickets that have both `kontora: true` and `status: todo`. A non-Kontora ticket can still appear in any status column, but Kontora will not start or resume work on it until you initialize it. To pause a running Kontora ticket, use `kontora pause <id>` or set `status: paused` in the file — the daemon will detect the change and stop the agent.

### Active and parked custom statuses

A pipeline step can set [`running_status`](configuration.md#running-in-a-custom-column)
to a declared custom status. The daemon stores that actual status while its agent
runs. A ticket with `status: awaiting_data` and `running_status: awaiting_data` is
active; another ticket with the same status but no matching snapshot is parked.
Legacy `in_progress` tickets remain active without a snapshot.

The snapshot is internal metadata, not a user setting. Ordinary status assignments
clear it, even when the status name stays unchanged. Notes and summary updates
preserve it. A stale mismatched snapshot does not make the ticket active.

Custom-active tickets support Pause, Cancel, live output and attachment, with the
same editing and stage-change restrictions as ordinary running tickets. They keep
their slot and branch reservation and block dependencies. A false
`execution_active` API field after Pause does not prove the process stopped.

`on_success` and `on_failure` custom destinations still park tickets. Moving into
a custom column never starts a stage. Same-status manual moves do not stop an
agent; use Pause. Config removal does not erase an active snapshot: the ticket
stays visible in a display-only column until execution ends. Restart uses normal
recovery and resume behavior, not a continuation of an interrupted shell sleep.

Upgrade all CLI and daemon binaries sharing the store before enabling custom
running statuses. Existing parked tickets need no migration and are not activated.

## Graph workflow lifecycle

A [version 2 graph](configuration.md#workflow-graphs) uses explicit nodes and
edges. `stage` is the current node ID, even when several nodes reuse one stage
template. YAML list order does not select the next node. Conditions and finite
loops run sequentially, with at most one executable node active per ticket.
Reaching an `end` node parks or completes the ticket in that node's status.

`graph_state.execution_id` identifies one traversal. `visit_id` identifies an
executable node visit, and `loop_counts` tracks each loop's consumed allowance.
Saved `node_templates` and `loop_limits` describe the execution's configuration,
not the latest configuration. Older evidence without saved limits shows `unknown`
until admission verifies the matching configuration.
At an executable node, Retry repeats the same visit with a fresh invocation.
It keeps execution identity, visit identity and loop counts. To retry from an
`end` node, first use `kontora set-stage TICKET_ID NODE_ID` to select an
executable node. The selection records a new visit without running it.

The owning daemon records `set-stage` and `skip` under `graph_state.overrides`,
separately from transitions and run history. The override preserves execution
identity and loop counts. Pause armed waits before overriding a node. Kontora
keeps the previous wait in `wait_history` but does not let it advance the ticket.
To find node IDs and the saved cursor, use `kontora view TICKET_ID` or
`kontora view --json TICKET_ID`.

A daemon restart keeps the execution, current visit, and loop counts. Kontora
can requeue an interrupted visit once it confirms the previous launch stopped
or never started. It reapplies a saved transition instead of rerunning the node.

If shutdown interrupts an agent and cannot confirm the stop, Kontora checks the
tmux window recorded for that invocation after restart. The visit stays in
progress until Kontora confirms the window is gone. Kontora can then requeue the
visit. A saved `blocked` result or an unreadable or invalid result file still
pauses the ticket. An unconfirmed stop without a recorded window also pauses
the ticket.

Operator pauses stay in effect. Timeouts, unconfirmed stops of checks, actions
or hooks, and interrupted finalization without a saved transition still pause
for inspection.

If you move a graph ticket while an agent, check, or action node is running,
the node stops without applying a result. After a confirmed stop, `last_error`
explains the move unless you paused or closed the ticket. If a file edit changes
execution fields while one of these nodes is running, Kontora pauses the ticket
after the stop and names the fields in `last_error`. Restore the previous values
before retrying.

`kontora workflow-restart TICKET_ID` starts a new execution at `entry` with fresh
visit and loop counters. It retains history and the existing worktree. It does
not undo prior effects.

For **Retry**, **Run again**, and restart at `entry`, the daemon handles cleanup
and clears eligible recovery records once it confirms the prior work stopped.
For an `open` graph ticket with a stopped invocation, **Run**, the setup form,
and `kontora move TICKET_ID todo` apply the same check before saving.
For an interrupted workflow invocation, a change to `instance_name` does not
prevent recovery when the local journal matches the old claim and confirms it
stopped. If work is active or termination is uncertain, the daemon reports the
blocker and refuses replacement.

If no execution record remains, graph Retry and restart at `entry` clear a
former `claimed_by` only when the local launch journal has a stopped record
with the same claim owner and `started_at`. This includes claims that never
launched. If Retry re-arms a plugin wait, the daemon saves its current name so
it can resume polling and check the deadline.

If the owning daemon still uses the name in `claimed_by`, run the control
there. After a rename, Retry and restart at `entry` cannot clear the former
claim without a matching journal record.

A missing tmux window does not prove that detached processes stopped. Offline
retry cannot clear interrupted executions. Use the dashboard or a
[daemon-backed CLI retry](cli.md#kontora-retry-ticket_id).

`kontora workflow-restart --from NODE TICKET_ID` starts the new execution at a
selected node and records it in `graph_state.start_node`. Earlier nodes are
skipped. The previous execution remains in `graph_state.previous_executions`.
If the first node to run is an agent with `handoff: previous`, the preview warns
that there is no earlier output to pass.

On desktop, select a node in the Workflow tab and click **Restart from NODE**
to preview the restart. The graph numbers visits in execution order. Select a
node to see its outcome and exits, or use **Copy as text** in **Trace** to copy
the recorded transitions.

On a phone, open the Workflow disclosure. Choose a node under **Restart from
node** and tap **Preview restart**. Check the node's configured exits, then
confirm with **Restart from NODE**. The daemon refuses the restart while a
wait, continuation, claim or recovery record still owns the execution. If the
ticket or config changes after the preview, request a new preview before confirming.

Plannotator refuses both diff review and annotation for graph tickets. Upgrade all
clients and daemons sharing config or ticket storage together.
Neither recovery nor restart guarantees exactly-once
shell effects or containment of arbitrary detached processes.

### Command conditions

A [command condition](configuration.md#command-conditions) keeps the latest
agent or check result and any handoff evidence. Releasing a declared wait can
continue to a command condition with the same evidence.

The daemon writes command output to
`<logs_dir>/<id>/conditions/<node>.<evaluation_id>.log`, where `<id>` is the ticket
ID. The graph trace records the selected edge. In ticket detail,
`graph_execution.transitions[].evaluation_id` matches `<evaluation_id>` in the
log filename. A paused evaluation that takes no edge has no transition entry.

The evaluation leaves the producer's run record intact and adds no run history
row. When condition evaluation itself takes the graph to an `end`, it does not
start a final summary. A later agent follows the normal summary rules.

If the command pauses the ticket, inspect the log and pause reason before retrying.
The daemon uses `<logs_dir>/<id>/workflow-condition.json` to reconcile interrupted
evaluations, including saved results. Keep that journal for automatic replay and
cleanup. An eligible retry reruns the condition with the same producer evidence.
It does not rerun the agent or check.

### Unattended agent runs

By default, an agent can ask a live question. The agent holds its worker slot
while it waits, and the stage deadline still applies. To run without live
questions, set `KONTORA_UNATTENDED` to `"1"` in the agent's `environment`:

```yaml
agents:
  batch:
    binary: pi
    environment:
      KONTORA_UNATTENDED: "1"
```

Select `batch` for the node or ticket. For an existing agent, add the variable
to its current `environment`. The agent setting overrides the top-level
`environment`. Use `"0"` to keep an agent interactive. Choose the setting before
starting a graph. Changing the environment changes the workflow fingerprint.

Kontora tells the agent to finish independent work, run feasible checks and
record unavailable checks. The setting grants no approval and changes no
acceptance requirements. Pi also refuses `ask_user_question` and `question`
before they can wait. Other agents rely on the prompt.

If a required decision is missing, the graph agent saves a ticket note and
reports `blocked` with the exact request in `next_step`. Once the run stops,
the operator can answer without keeping an agent running:

- Without a `blocked` edge, the ticket pauses at the same visit. Record the
  answer with `kontora note TICKET_ID` and then run `kontora retry TICKET_ID`.
  The note alone does not restart work. Retry starts a new invocation.
- If `blocked` leads to a [human wait](#durable-workflow-waits), record the
  decision and use [release](cli.md#kontora-release). Retry does not release
  the wait. Other `blocked` edges follow the configured graph.

For interactive Pi stages, the daemon logs `Pi question timing` at runner exit.
`waiting` counts time with at least one open question. `active` is the rest of
that invocation's elapsed time, including startup and other tools. If a timeout
leaves a question open, the pause reason includes both durations and the tool.

### Durable workflow waits

[Wait-enabled graphs](configuration.md#durable-waits) can park an agent at the same
node and executable visit, or stop at a declared human/deployment wait.
Waiting uses `status: paused` with `graph_state.wait`, not a new status.
`waiting_for_input` remains reserved for a running agent's live question.
The API exposes wait kind, phase, deadline, next poll, wake allowance, and diagnostics.
Probe output keeps a UTF-8-safe excerpt up to 16 KiB, a truncation flag and log reference.
The dashboard and TUI also show release instructions. Idle waits use no execution slot.
Active wait probes share worker capacity and do not call an agent.

Wait state retains absolute times, poll identity/count, continuation instructions,
workspace identity, and accepted receipts. A wake queues a fresh physical invocation;
it does not take a completion edge, consume a failure retry, or traverse a loop.
Queued continuation intent survives restarts and dependency blocking, including with `auto_pick_up: false`.
Dependencies and workspace ownership still apply. The parked branch remains reserved;
do not delete or change its worktree manually.

| Control | Effect on an active wait |
|---------|--------------------------|
| Pause | Disarms automatic progress, preserving identity and absolute deadline. |
| Retry | Re-arms the same eligible wait without resetting its deadline. |
| Run, move, schedule, init, done | Cannot bypass the wait. |
| Cancel | Invalidates wake authority and stops an active probe. |
| Workflow restart at `entry` | Creates a new execution and invalidates old wait IDs; history and worktree remain. |
| Delete or Claim/transfer | Refused until the active wait is cancelled. |
| Upload | Strips resumable graph/wait authority; imports an open draft. |

If a probe was interrupted, the daemon confirms it stopped before Retry can
re-arm the wait or Restart can replace the execution. A cancelled wait stays
cancelled. Neither Pause nor an expired deadline proves that a probe stopped.
Changed effective configuration blocks progress without resetting saved timestamps.

A detached `HEAD` can prevent Kontora from registering a deployment wait after
an agent stage completes. If registration fails, the ticket pauses with `stage`
set to the deployment node. Kontora saves the cause in `last_error` and keeps the
completed run and its outputs in `history`. `graph_state.pending_deployment`
identifies the completed invocation, its route and the original checkout.
There is no `graph_state.wait` or required commit yet.

Restore the expected branch in the ticket's worktree, then use
[Retry](cli.md#kontora-retry-ticket_id) with the daemon running. The daemon verifies
the checkout and registers the wait for its `HEAD` commit without rerunning the
agent. Neither offline retry nor moving the ticket to `todo` can register the wait.

Human release requires the inspected ticket, execution ID, wait ID, revision,
a stable request ID, and a reason. Both [release forms](cli.md#kontora-release)
require the daemon; there is no offline release fallback.
Deployment release records the full commit actually deployed, repository, environment, and event ID.
A receipt matches the same repository and exact environment when the required commit
is equal to, or an ancestor of, the deployed commit. Kontora uses local Git history only.
It does not fetch, deploy, merge, or treat cherry-picked content as equivalent.
Missing objects, unsupported Git options, and uncertain ancestry fail closed.

Deployment receipts are historical evidence. They can release matching waits registered later,
and one receipt can release several waits. They do not prove current environment state after a rollback.
Identical request retries return the stored receipt; conflicting reuse and new stale requests fail.
A successful response acknowledges persisted acceptance, not necessarily immediate continuation.
Existing access controls apply. Recorded operator identity is present only when available;
shared-token or unauthenticated access does not identify a verified named approver.

Keep these files together when backing up or diagnosing waits:

- Ticket `graph_state`, including `wait`, `wake`, `wait_history`, and `continuation`.
- Invocation/finalization journals and `<logs_dir>/<ticket>/workflow-probe.json`.
- `<logs_dir>/<ticket>/workflow-control.json`, which freezes a released or timed-out control wait before the ticket update.
- Probe output at `<logs_dir>/<ticket>/waits/<wait-id>/<poll-id>.log`.
- Release receipts and application journals under `<tickets_dir>/.workflow-events/`.

Do not remove logs or journals needed for recovery. `.workflow-events` is outside
disposable logs and the reserved `.kontora` directory. Receipts have no automatic expiry.
Recovery replays committed transitions rather than resetting wait timing.
These guarantees cover daemon-process restarts, not exactly-once shell effects or host-power-loss durability.
Commands must be trusted and idempotent; daemon subprocess permissions apply, without a sandbox.
Upgrade all sharing daemons and clients before wait configuration, result v3, or graph-state v2.
Unchanged no-wait fingerprints and existing v1 state/v1-v2 result contracts remain compatible.

## Dependency-aware scheduling

The daemon starts an agent for a `kontora: true` ticket in `todo` only when every id in its `deps` names a ticket that no longer holds work: `human_review`, `done`, `cancelled`, `archived`, or the legacy `closed` that tickets from the external ticket CLI carry. `human_review` releases dependents because the agent has finished and only a person's verdict is left; the review can still send the ticket back, and a dependent that is already running then keeps going. Every other status blocks, including a custom one. So does an id with no ticket file, because nothing on disk says whether that work is finished.

A dependency in `human_review` usually has commits that nobody merged yet, so the dependent's worktree does not contain them. When a `human_review` dependency has a local `branch` whose tip the dependent's worktree lacks, Kontora names that branch and its commit in the dependent's prompt under `## Unmerged dependencies`. It does not merge the branch.

Primary dependencies first look for the exact ID in `tickets_dir`. If absent, they
look in configured secondary folders. A unique match supplies its status, including
completed work in another folder. A primary namesake always takes precedence, even
when unfinished. Duplicate secondary IDs, missing tickets, and unavailable sources
do not release work. Secondary prerequisites appear with their title, status, and
source in the dependency chain, but their own relations stay within their folder.
Kontora never starts a secondary ticket to satisfy a dependency.

Readiness is derived on every read. It is not a status and is not written to any file: there is no `blocked` status, and a ticket waiting on a dependency stays `todo`.

The queue reacts to the whole store, not just to edits of the waiting ticket:

- With `auto_pick_up: true`, closing the last dependency queues the waiting ticket. This includes changes in configured secondary folders.
- With `auto_pick_up: false`, a blocked `kontora run` does not reserve a place in the queue. Run `kontora run TICKET_ID` again after the last blocker clears. Saved graph continuations still queue automatically.
- Adding a dependency to a queued ticket drops it from the queue again. A ticket that is already running is left alone: an edge added mid-run does not interrupt it.
- Deleting a resolved dependency blocks its dependents again, because the id now names nothing.
- Readiness is checked twice, once when the ticket joins the queue and once when the agent is about to be spawned, which closes the gap between the two.

A cycle never starts an agent. Every ticket on it waits on another ticket that is not closed, so none of them is ever ready. `kontora dep` refuses to create a new cycle, but one that arrived through hand-edited files or file sync resolves this way rather than by an error.

Ready tickets run oldest `created` first among tickets whose capacity pool has a free slot. Workers and epic supervisors use separate pools. Two tickets created at the same time run in id order.

## Running on multiple machines

When a `tickets_dir` is synced across machines (iCloud, Syncthing, ...), two daemons can see the same tickets. File sync is eventually consistent, so there is no cross-machine lock; instead each daemon records its [`instance_name`](configuration.md) in `claimed_by` when it picks a ticket up, and consults that claim before acting on a default or custom-active ticket:

- **Crash recovery** on startup checks tickets whose `claimed_by` is empty or matches this daemon. It can requeue eligible work only after it verifies that the prior execution stopped or never started. It leaves another instance's claim alone.
- **During a run**, if a foreign claim arrives through sync, the daemon cancels its own agent and leaves the file untouched. The losing worktree is kept (it may hold unpushed commits).
- **Both sides can briefly claim** the same `todo` ticket within the sync window. Once sync settles, one claim wins and the other daemon yields. The owning daemon reconciles a stale claim before it can requeue work.

There is no automatic takeover based on claim age or a heartbeat. If the owning
machine goes offline mid-run, restart its daemon so it can check the prior
execution. Do not set `status: todo` to bypass that check. Two machines with the
same hostname must set distinct `instance_name` values so Kontora can tell them apart.
For claims recorded before an instance rename, see
[ticket terminal recovery](configuration.md#upgrading-ticket-terminal-recovery).

`archived` is a terminal built-in status for closed tickets. Archived tickets are hidden from `kontora ls` (including `--closed`), the TUI, and the WebUI board, but their markdown files are kept on disk. The daemon never enqueues an archived ticket, and a live transition to `archived` stops any running agent and cleans up its worktree, just like `done`/`cancelled`. It cannot be set as a custom status, and `move` still refuses it in both directions: archiving and restoring have their own verbs.

A ticket reaches `archived` through the `kontora archive` sweep (below), through the WebUI's Archive item on a `done` or `cancelled` ticket's card and detail menus, or by editing a file's `status` field. The sweep and the WebUI write the same four fields, so a swept ticket and one archived from the UI are the same thing. A file edited by hand carries only what was typed into it, and the restore fallback below is what covers a ticket that arrived in `archived` without them:

```yaml
status: archived
archived_from: done      # the closed status held before archiving
archived_at: 2026-08-26T09:12:00Z
archived_by: web         # "web" or "sweep"
archive_note: superseded by kon-244
```

Restoring is the WebUI's Archive view, from a row or from the open ticket: it writes `archived_from` back into `status` and removes all four fields. A ticket archived before those fields existed, or one whose `archived_from` names a status that is no longer a board column, restores to `done` rather than staying stranded.

## Archiving old tickets

```bash
kontora archive --days 30            # archive done/cancelled tickets untouched for 30+ days
kontora archive --days 30 --yes      # skip the confirmation prompt
kontora archive --days 30 --dry-run  # list what would be archived, write nothing
kontora archive --days 30 --path ~/projects/kontora  # limit the run to one repository
kontora archive --days 30 --project kontora          # the same, by configured project name
kontora archive --days 7 --status cancelled          # sweep cancelled tickets sooner than done ones
```

`kontora archive --days N` marks every `done`, `cancelled` or legacy `closed` ticket whose markdown file was last modified at or before `now - N days` as `archived`. The cutoff uses the file's modification time (the same value the WebUI shows as "updated"), because cancelled tickets have no `completed_at`. `--days` is required and must be a positive number.

The command works with or without a running daemon. A running daemon archives the reviewed tickets itself and cleans up their worktrees, as it does when you archive one ticket.

Every run first prints a table of the matching tickets, with the ID, the closed status, the title taken from the ticket's first markdown heading, and the repository path. `--dry-run` stops there and changes nothing. Otherwise the command asks `Archive N tickets? [y/N]` and archives only on `y` or `yes`; any other answer leaves every file alone. `-y`/`--yes` archives without asking. When stdin is not a terminal, the prompt cannot be answered, so a run that would write files fails and asks for `--yes` instead.

`--path` limits the run to tickets whose `path` field is that repository. Both sides are compared after tilde expansion and cleaning, so `~/projects/kontora`, the same directory in absolute form, and a trailing slash all select the same tickets. Only the complete path matches: a ticket pointing at a subdirectory of the given path is left alone, as is a ticket with no `path` field.

`--project NAME` selects the same tickets through the `path` of a project in the config `projects` map, so the path does not have to be typed. A name that is not configured is an error, because a typo would otherwise look like a run where nothing was old enough. `--path` and `--project` cannot be combined.

`--status` narrows the run to one closed status: `done`, `cancelled`, or the legacy `closed` that tickets from the external ticket CLI carry. Any other value is rejected. Without it all three are archived. The sweep only ever writes `archived`; no command writes `closed`, and every ticket it archives gets the four archive fields above, with `archived_by: sweep`.

## History

The daemon appends a record to `history` after each stage run is finalized:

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
  - stage: code
    agent: claude-sonnet
    exit_code: 1
    started_at: 2026-03-01T10:06:00Z
    completed_at: 2026-03-01T10:15:00Z
    session_kind: pi
    session_ref: pi-sessions/code/01JC9F3K7Q.jsonl
```

Supervised history may also carry `run_outcome`, `outcome_reason`, and
`invocation_id`. These describe the final semantic outcome, its reason, and the
physical invocation, separately from `exit_code` (runner exit status, synthesized
for interactive Claude). An exit code of `-1` means recovery could not observe
the runner status. Outcomes are finalized after hooks and epic child
checks, not merely copied from the submitted report. A blocked run with exit zero
is not completed delivery. Histories without `run_outcome` remain unverified task
outcomes: preserve their runner status without inferring completion from exit
codes or old prose. CLI, browser, summaries, statistics, and metrics must keep
this distinction. Standalone supervised children record real history and must
not also be counted as synthetic legacy runs.

Graph history also records `workflow_execution_id`, `node_visit_id`,
`definition_fingerprint`, and `template` for agent nodes.
`stage` is the node ID; `template` is the reusable agent stage name. The graph's
`last_result` retains the latest executable verdict and exit code. Check nodes
record their observed runner outcome without pretending to be agent calls.
Control-node transitions live in the graph trace rather than fake process rows.

A suspended agent records `run_outcome: waiting`. History retains `verdict`,
`next_step`, `wait`, `wake`, and `continuation` evidence when applicable.
Waiting rows contribute run totals, time and token spend, but are neither success,
failure nor unverified outcomes. They are excluded from first-pass judgments.
Intentional continuation does not count as a failure retry. Declared waits and probes
create no agent run rows. Graph logs use
`<logs_dir>/<ticket>/<node>.<visit-id>.<invocation-id>.log`, with older visit-log fallback.

An intentional loop revisit has a new `node_visit_id`. A workflow restart has a
new `workflow_execution_id`. Repeated attempts of the same executable visit keep
both identities and get fresh `invocation_id` values. Statistics use execution
and visit provenance to distinguish revisits from failure retries; a positive
`run` index alone is not a graph retry. First-pass quality is measured per graph
visit, with legacy ticket/stage accounting retained for rows without graph
provenance. Unknown semantic outcomes remain unverified. Token spend still
includes failed and annotation runs; annotation rows do not count as stage runs.
History and sidecar indexes are retained across workflow restart, not reset to
zero with the new traversal counters. Imported history remains excluded from
local artifact and cost enrichment.

`model` and `effort` are what the agent ran with for that run, resolved from the
stage override, then the agent's own key, then the flags in the agent's `args`.
An absent key means nothing selected one and the agent used its CLI's own
default. They are not what the agent reported running as: an agent given
`model: opus` can report `claude-opus-4-6`.

`session_kind` and `session_ref` name the agent's own session JSONL for that
run. `kontora sessions` turns them back into paths; see
[the CLI reference](cli.md#kontora-sessions-flags-ticket_id). Both are absent
when the run wrote no session Kontora can point at, which is every run by an
agent that is neither Claude nor pi, and every run recorded before the two
fields existed.

The reference is an identifier rather than a path, because a path would name a
file on one machine and ticket files travel between them. For `claude` it is the
session UUID Kontora minted, resolved against
`$CLAUDE_CONFIG_DIR/projects/*/<uuid>.jsonl`; for `pi` it is the file's path
relative to `<logs_dir>/<ticket-id>`, because pi names its own file. Read on the
wrong machine, an identifier visibly resolves to nothing, while an absolute path
often points at a real file holding another run's bytes.

`session_kind` is recorded rather than derived from `agent`, because `agent` is a
config name and the config that gave it a kind can be edited or gone by the time
the row is read.

## Notes

Use `kontora note` to append a note under a `## Notes` section in the body. The next stage can read the note through `{{ .Ticket.Description }}`. The web UI also has a `notes` tab on the ticket page. **Copy Markdown** on a note or reply copies its stored Markdown without the byline, also on a read-only ticket. If the browser refuses the clipboard, the Markdown appears in a read-only field to select by hand. Copying sends nothing to the daemon.

Read notes with `kontora view --notes TICKET_ID`, or recent notes with `kontora view --last 5 TICKET_ID`. Both print stored markdown without a pager, locally or remotely, and retain later sections through the end of the body.

`--last N` implies `--notes` and requires a positive integer. It starts at the beginning of the Nth-last note. Legacy notes without bylines also count. If N exceeds the note count, it prints the whole section, including `## Notes`. A ticket without that section prints nothing and exits 0. Neither flag can be combined with `--body`.

Prefer Pi's `kontora_note({text: string})` tool when available; it targets the current ticket. Otherwise, use a file-writing tool to create a unique scratch file outside the repository. Submit the file through stdin:

```sh
kontora note TICKET_ID < /absolute/path/note.md
```

Replace `TICKET_ID` and the example path with the actual ticket ID and scratch path. Do not put generated text in shell arguments or payload-bearing shell commands. Do not create the file with `echo` or `printf`. Put flags such as `--author` and `--reply-to` before the ticket ID.

Positional text remains supported. Stdin removes trailing LF characters, and notes trim surrounding whitespace.

Adding or editing a note normalizes its text so headings and byline-like text cannot split the note:

- Outside fenced code, headings shift only when the shallowest heading is h1 or h2. That heading becomes h3.
- Those headings shift by the same amount, preserving relative levels, except that levels above h6 become h6. Notes whose shallowest heading is h3 or deeper need no shift.
- Backtick and tilde fenced code stays unchanged. If a fence remains open at the end, Kontora appends a closing fence.
- A bold-only line outside fenced code that matches the byline rule below uses outer `__` instead of `**` when stored. Both render as bold.

Outside fenced code, a line beginning with `# ` or `## ` at column zero ends the Notes section. Inside fences, those lines do not end Notes, and bold-only lines do not open notes.

Existing tickets are not migrated. Old sections after Notes remain in the description editor's read-only area and in `kontora view --notes TICKET_ID`. Full-body writes, including `update --body-file` and API `body`, do not normalize note text.

For summaries, prefer `kontora_summary({text: string})` when available, or submit a scratch file through stdin:

```sh
kontora summary TICKET_ID < /absolute/path/summary.txt
```

Summaries preserve spaces and internal newlines after stdin removes trailing LF characters. The CLI does not truncate summaries; later stage capture cuts text above 4,000 bytes and appends `\n[truncated]`. See the [CLI reference](cli.md#kontora-note-ticket_id-text-kontora-summary-ticket_id-text) for native input limits and process-list visibility.

Kontora writes each note as a bold byline followed by its text. The byline is a `·`-separated field list: timestamp, author, note id, then optional flags.

```
## Notes

**2026-03-06T12:00:00Z · developer · q88f**

Use the existing search index, don't create a new one.

**2026-03-06T12:04:10Z · claude · a1b2 · re:q88f**

Done — reusing internal/search.

**2026-03-06T12:30:00Z · kontora · n3x0 · edited**

paused: stage-end hook failed
```

The id is 4 lowercase alphanumerics, unique within the ticket, and it is what the [note endpoints](api.md#notes) address. `re:<id>` makes the note a reply to that id; one level only, so a reply cannot be replied to, and deleting a note deletes its replies with it. `edited` marks a note whose text was replaced.

The author is a plain name and cannot contain `·`, a newline or `**`. Kontora signs its own notes `kontora`, an agent signs with its configured name from `$KONTORA_AGENT`, and a person signs with the [`author`](configuration.md#top-level-fields) config field. A ticket that pauses gets a `kontora` note carrying the reason, which is why a pause shows up in the conversation rather than as a lifecycle row.

Outside fenced code, a bold-only line opens a note only when either condition holds:

- Its first `·`-separated field starts with a `YYYY-MM-DD` date.
- It matches the full `at · author · id` grammar, with only the optional `re:<id>` and `edited` flags after the id. Both `at` and author may be empty, as in `** ·  · cd34**`.

Other bold-only lines, such as `**Verification:**`, remain note text. A date-led byline that does not match the full grammar still opens a legacy note. Its entire inner text becomes `at`, with no author or stored id. For example, `**2026-03-06T12:00:00Z**` still parses. Such a note is addressed by position (`#0`, `#1`) until an action mints a real id in the same write.

Reactions are not in the body. They live in `<tickets_dir>/<ticket-id>.notes.json` beside the ticket file, so the body stays readable to the agent that receives it in a stage prompt. A ticket copied without that file keeps its conversation and loses its reactions.

## Ticket ID format

IDs are `<prefix>-<4 random alphanumeric chars>` (e.g., `poi-q88f`).

The prefix comes from the directory name (the ticket's `path` field): the first alphanumeric character of each `-` or `_` separated segment, lowercased and joined, with no length limit. A name that yields fewer than two of them uses its own first 3 alphanumerics instead, so a single-word repository still gets a readable prefix.

| Directory | Prefix |
|-----------|--------|
| `alpha-lib` | `al` |
| `customer-portal-app` | `cpa` |
| `build_tools` | `bt` |
| `demo-17-sample-client-sdk` | `d1scs` |
| `kontora` | `kon` |
| `sample` | `sam` |

A project can pin a prefix instead of deriving one, with [`prefix`](configuration.md#projects) in its config entry.

CLI commands accept prefix matches: `kontora done kon` resolves to the ticket with ID `kon-q88f` if it's the only match.

## Creating tickets

**With the CLI:**

```bash
kontora new "Fix the search index"                              # uses current git root
kontora new --path ~/projects/kontora "Fix the search index"      # explicit path
```

**Manually:** Create a `.md` file in `tickets_dir` with the frontmatter above. The daemon watches the directory and lists valid ticket files with an `id`. It only picks up new `status: todo` tickets automatically when they also have `kontora: true`; otherwise they remain visible as `not a kontora ticket` until initialized.
