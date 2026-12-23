# kontora CLI

Use `kontora <command> [flags] [arguments]` to create tickets, control runs,
and inspect results. Both `-flag` and `--flag` work. Use
`kontora help COMMAND [SUBCOMMAND]` or `kontora COMMAND [SUBCOMMAND] -h`
without a board or daemon. The `Reference:` line tells you
which section to read. The `Docs:` line links to a page in the official docs.
If there is no more specific page, it links to the online CLI reference.

For your first ticket and run, see [Getting started](https://worksonmyai.github.io/kontora/getting-started/).
For the online command list and examples, see the [CLI reference](https://worksonmyai.github.io/kontora/cli/).

Put flags before positional arguments. For `new`, put them before the title;
for `edit`, before the ticket ID.
For `note` and `summary`, put all flags before the ticket ID, including when using stdin.
`new`, `note` and `summary` check the words of their text. A word that names
one of the command's own flags, such as `--status`, makes the command fail
instead of becoming part of the text.

Verbs that take a `TICKET_ID` accept a unique prefix, except `result` and the
`ticket` subcommands, which require exact IDs. `kontora view kon-q` can find
`kon-q88f`. An ambiguous prefix is an error. If the exact local file is invalid,
Kontora reports the file error instead of choosing a longer ID.

Exit codes: 0 on success, non-zero on failure with the reason on stderr. A
search that matches nothing still exits 0.

## Common tasks

Replace `TICKET_ID`, the `/absolute/path/...` values and the other
placeholders with real values.

Create a draft from a description file, read it, then start it:

```sh
kontora new --status open --quiet --path /absolute/path/to/repo \
  --description-file /absolute/path/brief.md "Add a health check endpoint"
kontora view --body TICKET_ID
kontora run TICKET_ID
```

`--quiet` prints only the new ID. Without `--status open`, this ticket defaults
to `todo` and can start before you read it. Remote `new` can start it even
with `auto_pick_up: false`.

Make one ticket wait for another:

```sh
kontora dep SECOND_ID FIRST_ID
```

`SECOND_ID` stays in `todo` until `FIRST_ID` is `human_review`, `done`,
`cancelled` or `archived`. `kontora ls --blocked` lists the `todo` tickets that
still wait.

Find out why a ticket stopped:

```sh
kontora view TICKET_ID
kontora view --last 3 TICKET_ID
kontora logs TICKET_ID
kontora activity TICKET_ID
```

`view` prints the status, stage, run history and last error. `--last 3` prints
the three newest notes. `logs` prints the newest stage log. `activity` prints
one run's transcript and needs a running daemon.

Review a ticket in `human_review`, then close it:

```sh
kontora view TICKET_ID
kontora changes TICKET_ID
git -C /absolute/path/to/repo worktree list
git -C /absolute/path/to/worktree status --short
kontora done TICKET_ID
```

`view` prints the repository `path` and the `branch`. Find the worktree of that
branch in `git worktree list`. `changes` shows committed work only and needs a
running daemon, so check the worktree for uncommitted and untracked files.
`done` does not commit, merge or push the work. The `kontora done` section
says what cleanup keeps.

Send a ticket back for another pass:

```sh
kontora note TICKET_ID < /absolute/path/feedback.md
kontora retry TICKET_ID
```

Write the feedback file with a file-writing tool. `retry` sets the ticket back
to `todo` at its current stage. In local mode with `auto_pick_up: false`,
follow it with `kontora run TICKET_ID`. A graph workflow at an `end` node
refuses `retry`. For such a ticket, use `kontora workflow-restart TICKET_ID`,
which starts the graph again at its entry node.

Start work later:

```sh
kontora schedule TICKET_ID --after 2h
kontora new --after 24h --path /absolute/path/to/repo "Rerun the nightly checks"
```

List the tickets in `human_review` or `paused`:

```sh
kontora ls --json --status human_review
kontora ls --json --status paused
```

## If you are a stage agent

When `KONTORA_TICKET_ID` is set, this process is the agent running that ticket's
current stage. On your own ticket, `done`, `cancel`, `move`, `pause`, `retry`,
`skip`, `set-stage`, `schedule`, `workflow-restart`, and `release` are refused.
Kontora also refuses `archive` and deployment `release` from stage agents.
`plugin run` and `plugin redeliver` are unavailable even for another ticket.
Only an operator can use `plugin resolve-delivery`. Stage agents cannot use
`plugin cancel-job`, `plugin app`, `plugin install`, `plugin disable`, `plugin uninstall`, `plugin export` or `plugin import`.
Do not work around the restrictions. Kontora owns the next status.

Follow the run prompt. For unsupervised legacy stages, exit 0 on success and
non-zero on failure. Graph agents normally require a result (v2, or v3 with
`wake`). Only eligible `completion: exit_code` nodes allow fallback. Activated
epic supervisors and their children always require an explicit result. See
`kontora skills show cli 'kontora result'`.

Use `kontora wait` only when the invocation permits it; publication does not directly change ticket status.

Record what you did with `note` and `summary` through the Handoff submission
method below. Neither command has the lifecycle restriction.

## Handoff submission

Prefer Pi's `kontora_note({text: string})` and
`kontora_summary({text: string})` tools when available. Kontora's injected
extension binds them to the current ticket; do not supply a ticket ID.
Availability requires ticket context, not checkpoint compaction. Tool
restrictions still apply. The dashboard assistant does not receive these tools.

Native tools reject blank text, embedded NUL, and text above 32,768 UTF-8 bytes.
They pass text literally without shell evaluation. The CLI still applies the
normalization described under `kontora note` and `kontora summary`.
Native text appears in process arguments. Use stdin for large or sensitive text.

If native tools are unavailable, or stdin is needed:

1. Use your file-writing tool to create unique scratch files outside the repository.
2. Put the note or summary text in the corresponding file.
3. Submit the file through stdin using the commands below.

```sh
kontora note TICKET_ID < /absolute/path/note.md
kontora summary TICKET_ID < /absolute/path/summary.txt
```

Replace `TICKET_ID` and each example path with the actual ticket ID and scratch path.
Do not embed generated text in shell arguments or payload-bearing shell commands.
Do not create the files with `echo` or `printf`.

If a launched submission fails or lacks acknowledgement, read the ticket before resubmitting.
Run `kontora view --json TICKET_ID`. Check `id`, then inspect `body` for the note or `summary` for the saved summary.
The write outcome may be unknown. Do not retry automatically or switch submission methods automatically.

## kontora publish-review

```sh
kontora publish-review --markdown ./review.md --image ./after.png --repo owner/repo --pr 123
```

Only use this when the launch supplies `KONTORA_REVIEW_STAGING_FILE`.
Pass one Markdown report (up to 64 KiB), up to four PNGs with repeated
`--image` flags (8 MiB total including Markdown), and optionally both `--repo`
and `--pr`. Paths are relative to the worktree root. The command stages one
local manifest of paths, not file contents. Leave the files in place through
completion. `staged` does not guarantee publication or complete the run.
No ticket ID, daemon connection or operator credentials are needed.

For graph runs with result capture, use `kontora result` instead: report the
Markdown under `outputs.documents` with `kind` set to `review` and PNGs
under `outputs.artifacts` with `media_type` set to `image/png`. Prefer a
structured `outputs.pull_request`
when available.

## kontora result

```sh
kontora result --input-file /absolute/path/result.json TICKET_ID
kontora result TICKET_ID < /absolute/path/result.json
```

Mandatory for activated epic supervisors and their actual children, including
fresh, resumed, and rework runs. Unrelated tickets, passive-epic children,
annotations, and assistant-only runs retain their existing requirements.
Graph agent nodes require invocation-bound results by default: version 2, or
version 3 with `wake`. A node without `verdicts` or `wake` can opt into
`completion: exit_code`. Children of activated epics cannot use that mode.
The fallback applies only after a confirmed normal stop of a live run. Safety
checks must pass. Kontora must have observed neither a report nor a pending
question. An invalid, unreadable, or previously observed report prevents fallback.

Automation runs always require a result. Pass the automation ID in place of the
ticket ID: `kontora result --input-file /absolute/path/result.json AUTOMATION_ID`.
A zero exit without a result is a failed run.

`--verdict VALUE` sets the verdict for result version 2 or 3. If the JSON also
has a `verdict`, the two must match.

Prefer Pi's `kontora_result({outcome, summary, next_step?, verdict?, outputs?})` tool when available;
it is independent of checkpoint compaction and binds the current invocation.
Otherwise create a unique scratch JSON file outside the repository with a
file-writing tool, then use the CLI above. Put flags before the ticket ID. Do not
interpolate generated payloads into shell commands. Without `--input-file`, the
CLI reads stdin; the input-file path must be absolute.

```json
{"outcome":"blocked","summary":"Required device evidence is unavailable.","next_step":"Provide device access or explicitly change the requirement."}
```

Versions 1 and 2 accept `complete` and `blocked`. Version 3 also accepts `waiting`.
Only supervised list steps and graph agents get `KONTORA_ALLOW_STAGE_FAILURE=1`.
They can report a failure with exactly these fields:

```json
{"outcome":"failed","summary":"The migration still fails on an empty database."}
```

After runner checks pass, `failed` applies `on_failure` or takes the `failed`
edge even on exit 0, including `completion: exit_code`. Without that edge the
graph pauses at the same visit. Ordinary list steps need a nonzero exit.
Use `blocked` for required intervention and `complete` with a declared verdict
for an expected review decision.

Version 4 is for epic supervisor turns. It accepts `yield`, `complete` and `blocked`,
and forbids `verdict` and `wait`. See `kontora supervisor` below.
`summary` must be nonblank;
`blocked` also requires nonblank `next_step`. `complete` means this stage's assigned
work, not the whole ticket. A review stage can complete while fixes remain.
Fixture work alone is not complete when production foundations or other required
evidence remain. Optional `next_step` may be omitted for complete.
Versions 2 and 3 also accept `verdict`; completion requires one of the node's declared verdicts when configured.
Version 3 waiting requires nonblank `next_step` and a typed `wait`, and forbids `verdict`.
Other outcomes forbid `wait`.
The limit is 32 KiB of valid UTF-8 JSON. Field names are case-sensitive;
NULs, invalid Unicode, duplicate/unknown fields and trailing content are rejected.

Use `outputs` only on a `complete` result for a graph agent (v2 or v3) or
an in-place follow-up (v2). Follow-up reports stay separate from the graph.
Report verified metadata from authorized work. On resume or retry, check for
existing delivery work before repeating a write. Omit unused kinds and optional
fields. Use nonblank strings for every field. `commit` and `pull_request` are
single objects. The other kinds are nonempty ordered lists of objects:

| Key | Required fields per object | Optional fields |
| --- | --- | --- |
| `commit` | `sha`, `subject` | |
| `pull_request` | `url`, `base_branch`, `head_branch`, `head_sha` | |
| `ci` | `name`, `url`, `sha`, `status` | |
| `artifacts` | `name`, exactly one of `url` or `path` | `media_type`, `sha256` |
| `documents` | `title`, exactly one of `url` or `path` | `kind` |
| `issues` | `title`, `url` | |
| `pushes` | `repository`, `branch`, `sha` | |
| `previews` | `url`, `sha` | `environment`, `expires_at` |
| `deployments` | `environment`, `sha`, `url` | `deployed_at` |
| `releases` | `tag`, `sha`, `url` | `version` |

If the project sets `review_evidence: true`, a graph agent can include a review
in the `complete` result. Use paths relative to the worktree root. For example,
the `outputs` object can contain:

```json
{
  "documents": [{"title":"Review", "kind":"review", "path":"review.md"}],
  "artifacts": [{"name":"Settings", "media_type":"image/png", "path":"settings.png"}]
}
```

Keep the Markdown within 64 KiB and include at most four PNGs (8 MiB total
including Markdown). If you verified a pull request, add `outputs.pull_request`.
Anyone with board access can read saved files. Keep secrets out of them.
Do not use `kontora publish-review` for graph runs. See
`kontora skills show pipelines 'Review evidence'` for selection rules and limits.

Use full Git SHAs (40 or 64 hex digits), valid branch names, and a single-line
commit subject. Use `https://github.com/OWNER/REPO/pull/NUMBER` for a pull request.
Report the head SHA you checked, not the eventual merge commit. Report the
provider's tested or published revision. For CI, use `queued`, `running`,
`passed`, `failed`, `cancelled`, `skipped`, or `other` for the status you observed.
For a push, use the destination repository's HTTPS URL, not a local remote name.
Use 64 hex digits for SHA-256. For RFC 3339 timestamps, use uppercase `T` and
either uppercase `Z` or a numeric offset. Do not use leap seconds.

Use absolute HTTPS URLs with a host and without credentials or query strings.
Omit signed or secret-bearing links rather than editing them. Use clean,
slash-separated paths relative to the worktree without traversal. `kontora result`
copies each reported regular file (up to 100 MiB, 250 MiB per result) before it
publishes the result, so the file outlives the worktree. A missing path, a
directory or a file over the limit stays a reference. A declared `sha256` that
does not match the file rejects the result. Kontora never opens a reported URL.

The daemon saves outputs in `history[].outputs` only after successful
finalization. The Done badge can use a saved `commit` or `pull_request` from the
current workflow execution. A `github/checks` wait with
`with.commit_source: delivery` selects its commit from those fields in the
preceding executable's report. For that wait, set `commit.sha` to the pushed
commit unless you report its pull request head. Neither feature uses the output
lists.

Reporting an output grants no write permission and cannot publish anything or
release a deployment wait. Object key order does not affect an equivalent
resubmission, but list order does.

For rollout, upgrade CLI readers and writers first, then the daemon. Older
validators reject the new list keys. Update configured stage prompts last,
between workflow runs. Before rolling back, back up tickets with output lists.
An older daemon drops the lists when it rewrites ticket history.

The daemon supplies `KONTORA_RESULT_VERSION` (`1`, `2`, `3`, or `4`), `KONTORA_INVOCATION_ID`,
`KONTORA_RESULT_TICKET`, `KONTORA_RESULT_STAGE`, and absolute `KONTORA_RESULT_FILE`
after configured environment merging. Graph context also binds `KONTORA_WORKFLOW_EXECUTION_ID`,
`KONTORA_NODE_VISIT_ID`, `KONTORA_DEFINITION_FINGERPRINT` and JSON `KONTORA_RESULT_VERDICTS`.
The daemon sets `KONTORA_RESULT_ALLOW_OUTPUTS=1` for graph agent nodes and in-place follow-ups.
Version 3 adds positive `KONTORA_WAKE_MAX` and `KONTORA_CHECK_TIMEOUT` (Go duration).
The daemon sets `KONTORA_EXIT_CODE_COMPLETION=1` for `completion: exit_code`.
Configure that mode in the workflow definition, not the environment.
Do not override invocation identity. Missing context or an incompatible version is an error.
Each physical launch gets a fresh identity, including retry and resume-to-fresh
fallback. Check acknowledgement. The CLI accepts identical resubmissions and
rejects conflicting replacements. Old results cannot finalize newer work.

Notes, summaries, final prose, questions, and phase checkpoints are not terminal
results. After runner checks pass, a graph agent's valid `blocked` result
follows its configured `blocked` edge or pauses the same visit if there is no
edge. An invalid graph report pauses the visit. A missing required graph report
also pauses it unless the exception below applies. In a non-graph supervised
run, a valid `blocked` result pauses the stage. A clean exit with a missing or
invalid required report also pauses it. If Kontora observed a report that
later disappeared, the stage pauses regardless of exit code. These pauses
keep the worktree and do not spend a retry or enter `back`. Otherwise, a normal
nonzero exit without a provider error follows the legacy step's `on_failure`
policy.

If Pi reaches its output limit without text or a tool call, check `history` in
`kontora view --json ID`. Look for `run_outcome: failed`, `exit_code: 0` and
an `outcome_reason` that mentions the output limit.

An eligible Pi output limit or Claude dropped stream follows `on_failure` in a list or `failed` in
a graph, even on exit `0`. Without a `failed` edge, the graph pauses at the same
visit. Kontora must confirm that the live pipeline agent stopped. The report
must be absent and Kontora must never have observed it. Kontora closes report
submission for that invocation before applying the failure policy. An exit-code
node still requires a normal exit. See `kontora skills show pipelines 'Pi output limits'`
and `kontora skills show pipelines 'Claude dropped streams'`
for the full checks. A retry reuses the worktree. Kontora does not promise to
resume the conversation.

A `complete` report cannot override execution or provider errors, hooks, or epic
child checks.
Do not change your own lifecycle status.

For a supervisor turn, use `yield` to wait for children or an operator decision.
Follow `kontora skills show tickets 'Epic supervision'` instead of waiting in the same invocation.

For other runs, use `blocked` as a last resort. The user cannot answer a stopped run, and
retrying without a change usually hits the same obstacle. Try permitted fixes
and finish independent work. If a live reply could unblock required work, ask
one concrete question before reporting `blocked`. Say what decision, access,
or evidence you need. Explain what you tried. If there is a choice, explain the
options and costs and say what you recommend. Wait for the reply in the same
invocation, within the stage deadline.
Continue if the reply resolves the obstacle. For a ticket, save the question
and answer together immediately and confirm the save.

Do not weaken requirements or substitute emulation for required device evidence.
If no live reply is possible or the obstacle remains, report `blocked` in either
completion mode. Describe what you tried in `summary`. Say what would let the
work resume in `next_step`. A paused run needs an explicit Retry. Saving an
answer, reading a notification, or dismissing attention does not retry it.
On Retry inspect saved decisions, current children, worktrees, dirty files, and
interrupted Git operations. See `kontora skills show cli Compatibility` for supervised results.

## kontora supervisor

```sh
kontora supervisor inspect
kontora supervisor create --request-id ID --title TITLE [--body-file /abs/body.md] [--base BRANCH] [--dep CHILD]...
kontora supervisor set-base CHILD BRANCH --request-id ID
kontora supervisor start CHILD --request-id ID
kontora supervisor retry CHILD --request-id ID
kontora supervisor takeover CHILD --commit SHA --request-id ID [--note TEXT]
kontora supervisor publish --request-id ID --title TITLE --body-file /abs/body.md
```

Only an epic supervisor turn can run these commands. The daemon supplies
`KONTORA_SUPERVISOR_URL` and `KONTORA_SUPERVISOR_TOKEN` for the current
invocation; the credential stops working when the turn ends. Every write
re-reads the target and refuses a ticket that is not a child of this epic.

Each write needs a unique `--request-id`. The epic records a receipt for it, so
a repeat with the same ID and arguments returns the first result and does not
act twice. Reuse an ID only when the outcome of the first request is unknown.

- `set-base` works only before the child's first execution.
- `retry` is the one automatic retry of a child whose run failed and stopped.
  It refuses a child that still runs, has a workflow wait or needs recovery.
  A second retry of the same child is refused in every later turn.
- `takeover` is allowed only after that retry also failed. It requires the
  commit in the epic branch that carries the child's work and marks the child done.
- `publish` needs the operator's `pull_request` publication decision on the epic
  page. It checks that the remote still has the URL saved with the decision and
  points at the approved repository, and that the head is the epic branch. It pushes the branch, and reuses an open pull
  request for the same head and base before it opens one.

A supervisor turn ends with a version 4 result:

```json
{"outcome":"yield","summary":"Started two children.","next_step":"Integrate both when they finish.","children":["kon-a1","kon-a2"]}
{"outcome":"yield","summary":"Need a scope decision.","next_step":"Apply the answer.","question":{"text":"Keep the old API?","recommendation":"Yes, for one release."}}
{"outcome":"complete","summary":"Integrated all children.","evidence":{"head":"FULL_SHA","verification":"go test ./... passed","children":[{"id":"kon-a1","commit":"SHA"},{"id":"kon-a2","disposition":"Verified compatibility; no code change needed."}]}}
```

`yield` requires `next_step` and a `question`, watched `children`, or both. The
epic parks: it uses no supervisor slot and keeps its branch and worktree.
Kontora queues the next turn when the operator answers or a watched child
changes. `complete` requires at least one child. Every child must be `done`,
legacy `closed` or `human_review`. Cancelled and archived children block
completion, even with a disposition. In `evidence`, supply the epic branch
`head`, the `verification` you ran and every child's ID with either a commit
in that head or a disposition. Successful completion moves the epic to `human_review`.

## kontora resource

`kontora resource [--slots 2] [--timeout 15m] NAME -- COMMAND [ARG ...]`

Run only the scarce part of a task in a local pool. The default is one slot.
Use the same size (1 to 64) for every caller of a name. Names start with
an ASCII letter or digit and contain up to 64 letters, digits, `_` or `-`.
The command runs directly, without a shell. It inherits the lock descriptor.
Use foreground commands that keep inherited descriptors open. A descendant
that keeps the descriptor open will also keep the slot.

Each user has independent pools per host under `~/.kontora/resources/`.
This command ignores remote mode, needs no daemon and does not change tickets.
Waiting for a slot counts against the current stage deadline. `--timeout 0`
tries once. A queue timeout exits 75 without starting the command. Otherwise
the command's exit status passes through.

## kontora wait

```sh
kontora wait --check 'test -f DONE' --poll 10m \
  --deadline "$DEADLINE" --next "Read the collected data and report the result."
kontora wait --until "$VERIFY_AT" --next "Repeat the production checks."
```

Takes no positional arguments. Requires daemon-bound result version 3 and graph wake capabilities.
Ticket, result path and execution identity come from invocation environment, never a lookup.
It needs no config, daemon connection or lifecycle write permission. Do not set invocation variables yourself.

- Pass exactly one of `--check COMMAND` and `--until TIME`. The value must not be blank. Do not repeat `--check`.
- Checks require positive `--poll DURATION` and absolute `--deadline TIME`.
- Timers reject `--poll` and `--deadline`.
- `--next TEXT` is required and nonblank.
- Optional `--summary TEXT` replaces the default timer/check summary.

CLI poll values use Go durations (`10m`, not `d`/`w`). Times use RFC 3339 with timezone,
including fractional seconds. Expired times remain valid; the daemon applies deadline/timer precedence.
Equivalent `kontora result` input:

```json
{"outcome":"waiting","summary":"Waiting for data.","next_step":"Read the data.","wait":{"kind":"check","command":"test -f DONE","poll":600000000000,"deadline":"2099-09-01T07:00:00Z"}}
```

A typed `WaitRequest` uses `kind: check` with `command`, positive `poll` and `deadline`,
or `kind: timer` with only `until`. JSON `poll` is integer Go-duration nanoseconds,
not a string, fraction or exponent. Times are RFC 3339 strings.
Unknown, duplicate, null, wrong-kind or incorrectly typed fields are rejected.

Pi exposes `kontora_wait({check?, poll?, deadline?, until?, next, summary?})` only for v3.
Poll/time parameters are strings in CLI format. It shares terminal-publication exclusion with `kontora_result`;
successful publication prevents later tool calls. The acknowledgement confirms immutable publication, not committed suspension.
Successful runner termination and required hooks must finish before the daemon parks the wait.
A conflicting result cannot replace the first terminal publication.

See `kontora skills show pipelines 'Durable waits'` for probe permissions, outcomes and recovery.
See `kontora skills show cli Compatibility` before enabling waits.

## Command condition environment

For a command condition, the daemon exports:

- `KONTORA_WORKTREE`, `KONTORA_REPO_PATH`: existing ticket worktree and source repository paths.
- `KONTORA_BRANCH`: ticket branch.
- `KONTORA_BASE_BRANCH`: ticket base branch, otherwise the detected repository
  default, or empty if detection fails.
- `KONTORA_WORKFLOW_EXECUTION_ID`: current execution identity.
- `KONTORA_LAST_NODE`, `KONTORA_LAST_OUTCOME`: latest agent, check or action node and its outcome.
- `KONTORA_LAST_EXIT_CODE`, `KONTORA_LAST_VERDICT`: that producer's exit code and
  accepted verdict, when available.
- `KONTORA_LAST_LOG`: expected absolute producer log path. The file may not exist.

Unavailable `KONTORA_LAST_*` values are empty strings.

See `kontora skills show pipelines 'Command conditions'` for command permissions and routing.

## Common flags

- `--config PATH` — config file. Defaults to `$KONTORA_CONFIG`, then
  `./.kontora/config.yaml`, then `$XDG_CONFIG_HOME/kontora/config.yaml`, then
  `~/.config/kontora/config.yaml`.
- `--tickets-dir PATH` — overrides `tickets_dir`. Ignored in remote mode.
- `--url URL` — remote daemon URL. Non-empty switches on remote mode. Defaults
  to `$KONTORA_URL`.
- `--token TOKEN` — bearer token for the remote daemon. Defaults to
  `$KONTORA_TOKEN`.
- `--operator-token TOKEN` — operator credential for every `automation` child
  and top-level `attach`. Defaults to `$KONTORA_OPERATOR_TOKEN`. The client
  sends bearer and operator credentials independently, including terminal connections.

## Remote mode

See [Remote access](https://worksonmyai.github.io/kontora/remote/) to configure the daemon and connect a client.

`KONTORA_URL` (or `--url`) points client commands at a daemon over HTTP.
Remote mode uses `--token` or `KONTORA_TOKEN`, not `web.token`. It does not
check local `tickets_dir`. Paths in `--path` name directories on the daemon host.

If a remote command fails with `The change may have been saved`, the CLI sent
the change but got no reply. Check the ticket or the board before you
run the command again.

Without a URL, commands that need the daemon, such as `run` and `changes`,
require `web.enabled` and connect over loopback. The local CLI and TUI use a
nonempty literal `web.token`, then `KONTORA_TOKEN`, then the web token file.
Set `KONTORA_TOKEN` if this user cannot read the file. With
`web.trust_loopback`, most commands need no token.

Before acting, local clients check `/api/config` for the same ticket directory.
A symlink to the same directory counts as a match. If verification fails, a
command that requires the daemon exits. The TUI opens in read-only file mode.

With native Pocket ID, configure a daemon token for CLI and TUI access. Use
it on a real loopback connection with a loopback `Host`. Forwarded client IP
headers do not count. Do not point `--url` or `KONTORA_URL` at the HTTPS board
hostname, which does not accept a bearer token.

In legacy shared-token mode, use `--url` or `KONTORA_URL` if the daemon listens
only on a non-loopback address. This also applies on the daemon host. If the
daemon requires a bearer token, supply it with `--token` or `KONTORA_TOKEN`.

Supported: `ls`, `view`, `new`, `init`, `update`, `delete`, `run`, `schedule`,
`pause`, `retry`, `cancel`, `done`, `move`, `skip`, `set-stage`, `note`,
`summary`, `dep`, `undep`, `link`, `unlink`, `logs`, `activity`, `changes`,
`stats`, `workflow-restart`, `release`, all `ticket`, `template` and `automation` subcommands,
`review`, `annotate`, `config`, `attach`. For `plugin`, the daemon commands are
`list`, `reload`, `catalog`, `run`, `request`, `jobs`, `job`, `cancel-job`, `inspect`, `permissions`, `logs`,
`history`, `failures`, `trace`, `explain`, `deliveries`, `redeliver` and
`resolve-delivery`. With `KONTORA_URL` set, the CLI rejects `plugin state` and
the local store commands: `app`, `install`, `installed`, `dependencies`, `disable`,
`uninstall`, `export`, `import` and `rollback`. Other `plugin` commands run locally.

Rejected, because they act on local files: `edit`, `search`, `archive`,
`estimate-compaction`, `sessions`, `doctor`, `start`, `setup`.

Unaffected, because they read neither config nor daemon: `resource`, `fmt`, `completion`,
`version`, `help`, `phase-complete`, `skills`, invocation-bound `result` and `wait`.

## HTTP API

In legacy shared-token mode, the API uses the first credential present:
`Authorization: Bearer TOKEN`, the `kontora_token` cookie, then `?token=TOKEN`.
Open `/?token=TOKEN` in the browser to set or refresh the cookie.
In native Pocket ID mode, the HTTPS board hostname requires a Pocket ID
session cookie for `/api/` and `/ws/`. Bearer tokens, legacy cookies, and
query tokens do not authenticate requests there. `GET /health` is public.

| Read endpoint | Returns |
| --- | --- |
| `GET /api/tickets` | Primary tickets in board columns or with an active execution. Add `?all=true` for all primary tickets. |
| `GET /api/tickets/{id}` | Ticket details. |
| `GET /api/tickets/{id}/logs` | Raw run logs. |
| `GET /api/tickets/{id}/activity` | Structured run activity, with raw logs as a fallback. |
| `GET /api/tickets/{id}/changes` | Commits and files changed on the ticket branch. |
| `GET /api/tickets/{id}/chain` | The ticket's dependency chain. |
| `GET /api/tickets/{id}/cost` | Estimated cost of finished, priced runs, with counts of tracked and priced runs. |
| `GET /api/tickets/archived` | Archived ticket summaries. |
| `GET /api/config` | Pipelines, agents, projects, and daemon identity fields when available. |
| `GET /api/stats` | Ticket and run statistics. |
| `GET /api/events` | By default, streams changes without an initial snapshot or replay. Fetch a snapshot after connecting or reconnecting. For optional cursor replay, see the API reference. |

Ticket list, detail and `ticket_updated` event payloads report live questions
with `waiting_for_input`, `waiting_since`, `waiting_tool` and `waiting_question`.
Use the CLI to make changes. See the [API reference](https://worksonmyai.github.io/kontora/api/)
for the full endpoints and payloads.

## kontora ls

On the selected daemon's primary board, use `--field triage/priority=urgent`.
Repeat a key for alternatives. Use `--has-field KEY` or `--missing-field KEY`
for presence, `--show-field KEY` for a column and `--sort-field KEY:desc` to
sort. The sort key also appears in the output. The default direction is
ascending. Missing and invalid values come last. Different keys must all match.
Field options never fall back to file access.

`kontora ls [flags]` lists tickets. On a local terminal with no flags it opens
the kanban TUI. Remote mode prints a table unless you pass `--tui`. Do not
combine `--tui` with filters or output flags. Use `--json` when parsing.

- `--closed` — include done, cancelled and legacy `closed`.
- `--archived` — include archived.
- `--status STATUS` — only this status. Naming a hidden status shows it, so
  `--status done` needs no `--closed`.
- `--project NAME` — only this configured project.
- `--path PATH` — only this repository path.
- `--ready` — only `todo` kontora tickets whose deps are all closed.
- `--blocked` — only `todo` kontora tickets waiting on a dep.
- `--attention` — only tickets in `human_review` or with a live question. Reads
  from the daemon and never falls back to ticket files. Cannot be combined with
  `--status`, `--ready`, `--blocked`, `--closed` or `--archived`.
- `--limit N` — print at most N.
- `--json` — print JSON.
- `--static` — print the table even on a terminal.

```sh
kontora ls --json
kontora ls --json --closed --archived
kontora ls --static --ready --project myrepo
```

`--ready` and `--blocked` cannot be combined. `--json` prints an array of
objects with `id`, `title`, `status`, `execution_active`, `kontora`, `path`,
`project`, `pipeline`, `stage`, `agent`, `created_at`, `started_at`,
`completed_at`, `scheduled_at`, `deps`, `links`, `parent`, `kind`,
`epic_execution`, `child_order`, `branch`, `base_branch`, `ready` and
`blockers`. `epic_execution: "agent"` identifies a supervisor.
`child_order` is stored display order, not membership. Read each child's `parent`
across the complete listing to find all children. The listing omits the ticket body.

The object omits an empty `path`, `project`, `pipeline`, `stage`, `agent`,
`parent`, `scheduled_at` or timestamp. `stage` is `standalone` for a ticket
without a pipeline. Kontora derives `ready` and `blockers` on every read.
`ready` means something only for a `todo` ticket.

Daemon listings report live questions with `waiting_for_input: true`,
`waiting_since`, `waiting_tool` and `waiting_question`. Empty waiting fields
are omitted. Listings from ticket files do not have waiting fields.

One object, for a paused ticket:

```json
{
  "id": "app-q88f",
  "title": "Add a health check endpoint",
  "status": "paused",
  "execution_active": false,
  "kontora": true,
  "path": "/home/me/projects/app",
  "pipeline": "default",
  "stage": "implement",
  "agent": "claude",
  "created_at": "2026-11-27T09:00:00Z",
  "started_at": "2026-11-27T09:01:00Z",
  "deps": [],
  "links": [],
  "kind": "",
  "epic_execution": "",
  "child_order": [],
  "branch": "kontora/add-health-check-endpoint-app-q88f",
  "base_branch": "",
  "ready": true,
  "blockers": []
}
```

## Polling for ticket attention

Run this read-only command at each polling interval. The dashboard assistant
can run it in read mode without approval.

```sh
kontora ls --json --attention
```

The JSON array lists tickets in the daemon's primary store that are in
`human_review` or have `waiting_for_input: true`. Only Pi runs report live questions.
A parked workflow alone does not set the flag. If neither condition matches,
the command prints `[]`.

Plain local `ls --json` reads ticket files and cannot see live questions.
To poll a specific daemon, use `--url` or `KONTORA_URL`.
If the daemon requires a token, use `--token` or `KONTORA_TOKEN`.
Without a remote URL, the command requires a matching local daemon.
If it cannot read the daemon, it exits non-zero without a list.

Polling can miss short-lived changes between reads. Use `hooks` for worktree
or stage actions. For scheduled agent runs, use Automations (see
`kontora skills show cli 'kontora automation'`).

## kontora search

`kontora search [flags] QUERY` — match a Go regular expression against every
ticket file, frontmatter and body alike, and print the matching lines grouped
by ticket. Every status is searched, archived included. Local only.

Case follows ripgrep's smart-case rule. A query starting with `-` needs `--`
in front of it: `kontora search -- -race`.

- `-i` / `-s` — force case-insensitive / case-sensitive. Cannot be combined.
- `-F` — literal string, not a regex.
- `-l` — print matching ticket IDs only.
- `-m N` — at most N matching lines per ticket, default 5, `0` for all.
- `--body` — search the body only, not the frontmatter.
- `--json` — print JSON. Cannot be combined with `-l`.
- `--status`, `--project`, `--path`, `--pipeline`, `--agent` — narrow the set.

```sh
kontora search -l --status paused 'timeout|deadline'
kontora search -F --body 'go test ./...'
```

Exits 0 whether or not anything matched.

## kontora new

Use `--field triage/priority=urgent` to set a value before pickup. Repeat
`--field` for other keys. This requires the selected daemon.

`kontora new [flags] TITLE` — create a ticket and print its id.
Locally, omitting `--path` with `--parent EPIC_ID` uses the resolved parent epic's
stored `path`. Without `--parent`, it uses the current git root.
An explicit `--path` always wins. Remote mode still requires `--path` on the
daemon host, even with `--parent`. API creation likewise requires `path`.

Project defaults use the selected path and lexical matching. An explicit
`--pipeline` wins; otherwise an ordinary ticket under any actual epic uses project
`epic_child_pipeline`, then project `pipeline`, global `default_pipeline`, then
standalone execution. Passive and agent epics both qualify. A missing or
ordinary-ticket parent does not qualify. `--pipeline none` skips pipeline defaults
without changing independent agent resolution.

Notification precedence is explicit request, saved ticket choice, project `notify`,
then `notifications.default_statuses` (initially unset). Lists do not merge.
Defaults also apply at explicit initialization/starts of unset older or imported tickets.
Saved choices, including `notify: []` for Off, survive default changes.

See `kontora skills show config notifications` for start operations and Pi-only `waiting`.
See `kontora skills show config Compatibility` before rolling out notification defaults or persistent Off
on a shared board, or to restore a deleted Off choice.

- `--path PATH` — repository the ticket works in.
- `--pipeline NAME` — pipeline to run, or `none` for a standalone ticket.
- `--agent NAME` — agent to use, or `none` to skip the project default.
- `--notify STATUSES`: comma-separated statuses. Omit to inherit project then global status defaults;
  `""` or `none` stores persistent Off (`notify: []`). Epic creation skips defaults.
- `--notify-channels NAMES`: comma-separated channel names; `none` silences delivery.
- `--branch NAME` — work branch name.
- `--base-branch NAME` — branch the work branch starts from.
- `--status STATUS`: `open` or `todo`. Defaults to `todo` for ordinary tickets;
  epics accept only `open` and default to it.
- `--kind epic`: create a passive shared brief. Creation never starts a supervisor.
- `--parent EPIC_ID`: create an ordinary ticket under an existing epic. Accepts
  a unique id prefix. Epics cannot have parents.
- `--at TIME` — schedule pickup for an instant: RFC 3339, or a local wall time
  such as `"2099-09-01 09:00"`.
- `--after DURATION` — schedule pickup this long from now, e.g. `90m`, `24h`,
  `3d`, `2w`.
- `--description-file PATH` — read the body from a file, `-` for stdin.
- `--template ID` — create from a ticket template through the daemon. Takes no
  title, `--pipeline`, branch, kind, schedule, notify or description flags.
- `--input ID=VALUE` — template input, repeatable. Booleans are `true` or
  `false`, a branch is `PROJECT:BRANCH`. A pull request (or reference) is its
  URL, `PROJECT:BRANCH` for its head branch, or a ticket ID whose saved PR or
  branch names it. Several matches list their links; pass one.
- `--input-file ID=PATH` — text or textarea input read whole from a local file.
- `--file ID=PATH` — attach a regular local file to a `file` input. Preview
  reads only its size and SHA-256. Creation uploads it; a changed file fails.
- `--quiet` — print only the new ticket id.

With `--template`, the command previews through the selected daemon and then
creates with the preview token. Without `--status` the ticket is an `open`
draft. It never falls back to offline creation and never retries. If the
daemon refuses with a changed preview, run `kontora template preview` and
review it. If the result is unknown, check the board before you retry.

```sh
kontora template show implement-handoff
kontora new --template implement-handoff --path /absolute/path/to/repo --input feature="Chat settings" --quiet
```

Use `--description-file` for anything longer than a line. The body is written
after a generated `# <title>` heading.

Use `--status open` to save a draft. The daemon never sees it as `todo`.
Local `new` without a template or typed fields relies on automatic pickup.
Remote `new`, `new --field` and `new --template` use the daemon, which queues a dependency-ready `todo` ticket
even with `auto_pick_up: false`.

With `--kind epic`, omit pipeline, parent and schedule flags. `--agent` selects
the future supervisor without starting it. Project defaults are skipped.
The daemon derives the passive epic's status from its children; its brief remains editable.
Use `kontora run EPIC_ID` later to activate a supervisor.

```sh
kontora new --kind epic --status open --path ~/projects/myrepo --description-file brief.md "Add authentication"
kontora new --parent EPIC_ID --status open "Implement the login API"
```

Replace `EPIC_ID` with the new epic's id. The example uses local mode and inherits
the epic's stored repository path. `--parent` groups the child; it does
not queue it or create dependencies. See `kontora skills show tickets Epics`.

`--at` and `--after` reject explicit empty values. They write `status: open`
and `scheduled_at` together. Neither combines with the other, or with `--status todo`, and neither
accepts an instant already in the past. A scheduled ticket has its repository
checked at creation the way a `todo` one does.

## kontora view

`kontora view --fields --json ID` reads only typed fields, diagnostics and
the field and schema revisions from the selected daemon.

`kontora view [--body | --notes | --last N | --json] TICKET_ID` prints the ticket's
status, pipeline position, effective agent and body by default. A ticket's
`agent` overrides the stage agent except on artifact nodes with `agent_source`.

| Flag | Description |
|------|-------------|
| `--body` | Print only the stored markdown after the frontmatter, exactly what `kontora update --body-file` writes back. |
| `--notes` | Print from the `## Notes` heading through the end of the body, including later sections. |
| `--last N` | Print from the start of the Nth-last note through the end of the body. N must be a positive integer; implies `--notes`. |
| `--json` | Print ticket detail as JSON without a pager. Cannot be combined with `--body`, `--notes`, or `--last`. |

```sh
kontora view TICKET_ID
kontora view --body TICKET_ID
kontora view --notes TICKET_ID
kontora view --last 5 TICKET_ID
```

Legacy notes without bylines also count.
If N exceeds the note count, `--last N` prints the whole section, including
`## Notes`. Both note views keep trailing sections, including old review text.
Without a Notes section, both print nothing and exit 0. Combining `--body` with
`--notes` or `--last` fails with a usage error. All three flags print unstyled
markdown without a pager in local and remote mode.

`--notes` prints only the body from its `## Notes` heading to the end, unstyled
and unpaged. Use it when you need the ticket history and the full output is too
long to read in one tool call.

For graphs, the default view lists all nodes in definition order and shows the
saved node separately from the configured entry. These commands work locally
and remotely:

```sh
kontora view --json TICKET_ID | jq -r '.graph_definition.nodes[]?.id'
kontora view --json TICKET_ID | jq -r '(.graph_execution.current_node // .stage // "") | select(length > 0)'
```

If the second command prints no node, no node has been stored. The starting node
is `.graph_definition.entry`.

Default output for a paused ticket. `stage:` lists the pipeline's stages and
puts the current one in brackets. `unknown/unverified` marks a run with no
recorded outcome:

```text
app-q88f  paused
Add a health check endpoint
pipeline:  default
stage:     [implement]
path:      /home/me/projects/app
branch:    kontora/add-health-check-endpoint-app-q88f
agent:     claude
started:   16h ago
attempt:   1

History:
  implement (claude) outcome: unknown/unverified · runner exit 1

⚠ Last error: agent exited with code 1

# Add a health check endpoint

Serve `GET /healthz` with status 200.
```

## kontora edit

`kontora edit TICKET_ID` — open the ticket file in `$EDITOR`. Local only, and
interactive: never run it from an agent.

## kontora update

Use `--field KEY=VALUE` and `--unset-field KEY` in a separate update on the
selected daemon. To apply the patch only to the versions you inspected, pass
both `--expected-field-revision` and `--expected-schema-revision` from
`kontora view --fields --json ID`. Otherwise the CLI reads both before saving.

`kontora update TICKET_ID [flags]` — change frontmatter fields or the body. At
least one flag is required. `--field KEY=` sets an empty string if allowed.
For ordinary settings, empty values clear fields except `--notify ""`, which
stores persistent Off.

- `--description-file PATH`: replace the prefix from a file, or `-` for stdin. Include the title heading; omit `## Notes`.
- `--body-file PATH`: replace the whole body from a file, or `-` for stdin. This replaces notes too.
- `--expected-body-hash HASH`: with `--body-file`, require the SHA-256 digest from reviewed `view --json` detail. Cannot be combined with frontmatter updates.
- `--pipeline NAME` — set the pipeline (`""` or `none` clears it).
- `--path PATH` — set the repository path.
- `--agent NAME` — set the agent override (`""` or `none` clears it).
- `--notify STATUSES`: set comma-separated statuses (`""` or `none` stores persistent Off as `notify: []`).
- `--notify-channels NAMES`: set comma-separated channels (`""` removes the override;
  `none` silences delivery).
- `--branch NAME` — set the work branch (`""` clears it).
- `--base-branch NAME` — set the base branch (`""` clears it).

```sh
kontora update --description-file /absolute/path/description.md TICKET_ID
kontora view --json TICKET_ID > /absolute/path/reviewed.json
kontora update --body-file /absolute/path/body.md \
  --expected-body-hash "$(jq -r '.body_hash' /absolute/path/reviewed.json)" TICKET_ID
```

Prefer description-only edits. They preserve all bytes from `## Notes` onward,
including notes added after inspection. For an intentional full replacement,
prepare the body from the same JSON detail you use for the hash. Guarded success
prints the saved `body_hash` as JSON. If the hash changed, inspect the latest
body before editing again. Never drop the hash to retry. Older daemons that do
not support either safe form return an error; the CLI does not fall back.

The CLI holds the selected config's daemon lock through an offline prose or
pipeline edit. If the daemon holds the lock, the CLI verifies the daemon's store
and resolves the ticket ID from local files before sending the edit. If either
step fails, the CLI refuses the edit. If a pipeline change cannot preserve the
saved cursor or schedule, Kontora saves none of the requested fields.

A passive epic's brief is editable in every status, including `in_progress`. Agent epics and ordinary tickets reject edits while
running or terminal. Epics never accept a pipeline. There
are no `--kind` or `--parent` update flags. Use `kontora ticket reparent` or
`kontora ticket unparent` to change epic membership.

## kontora delete

`kontora delete TICKET_ID -f` — delete the ticket's markdown file. `-f` or
`--yes` is required. The worktree is not cleaned up; cancel the ticket first if
you want the normal cleanup path.

For an epic, use remote mode (`--url` or `KONTORA_URL`) so the daemon clears
its children's parent references before deletion. The children are kept. Local
mode only deletes the epic file and leaves those references unchanged. Local
delete refuses if a launch is still reserved or the running daemon may still
own the ticket's execution.

## kontora init

`kontora init TICKET_ID [flags]` — mark an existing ticket file `kontora: true`
so the daemon can run it. Local `init` can prompt for a pipeline and status.
Specify both for ordinary tickets in scripts. Remote `init` never prompts.

- `--path PATH` — repository path. Required locally if the ticket has none.
  Remote `init` always requires a path on the daemon host, including for epics.
- `--pipeline NAME` — pipeline, or `none` for a standalone ticket.
- `--agent NAME` — agent, or `none` to skip the project default.
- `--stage NAME` — starting legacy stage. Graphs must start at `entry`; arbitrary starting nodes are refused.
- `--status STATUS` — `open` or `todo`. For ordinary tickets, local `init`
  asks and remote `init` defaults to `todo`. Use `--status open` for a draft.

```sh
kontora init TICKET_ID --path /absolute/path/to/repo --pipeline default --status open
```

For ordinary tickets, pipeline precedence is explicit request, stored nonempty
pipeline, project `epic_child_pipeline` for an actual epic child, project `pipeline`,
global `default_pipeline`. Initialization resolves actual membership
before filling a blank pipeline, for both passive and agent epics.

If the pipeline remains blank, local `init` opens the pipeline picker, or errors if no pipelines are configured.
Pass `--pipeline none` for standalone execution.

`--pipeline none` stores a blank for this request, not durable opt-out provenance.
A later initialization can fill it unless the caller opts out again. Agent
resolution stays independent. Config changes, reparenting, and path edits do not
replace stored pipelines.

For an epic, explicit `--status todo` activates a supervisor. Omit `--pipeline`
and `--stage`; `--agent` selects the supervisor. Passive epic initialization
without explicit `--status todo` is refused. Activation requires the epic and
every child to use the same Git repository. The epic's project must set
`epic_child_pipeline`.
Local `init` requires a running daemon when starting an epic.
It queues the supervisor even with `auto_pick_up: false`.

Remote `init` requires `--pipeline` for ordinary tickets and rejects `--stage`.
It queues dependency-ready `todo` tickets even with `auto_pick_up: false`.
Local `init` on an ordinary ticket relies on automatic pickup.

## kontora run

`kontora run TICKET_ID` — enqueue an `open` or `todo` ticket. Needs a running
daemon. If a dependency blocks the ticket, `run` lists the blockers and leaves
the ticket in `todo` outside the queue. With `auto_pick_up: false`, run
`kontora run TICKET_ID` again after the last blocker clears.

If you moved a running graph ticket to `open`, `run` checks that the previous
invocation stopped and clears it, as `retry` does. If the daemon cannot confirm
the stop, the ticket stays `open` and nothing is queued.

On a passive epic, this explicitly activates a supervisor and writes
`epic_execution: agent`. Creation and draft edits never activate it. The epic
and every child must use the same Git repository. The epic's project must set
`epic_child_pipeline`. Activation and the epic's Run and Retry paths retarget
`open` or `todo` children with no recorded run activity or pending annotation.
Other children keep their pipelines. Local Move and Plannotator rework do not
retarget children. The supervisor runs standalone in its own branch and
worktree. Success parks the epic in `human_review`.

See `kontora skills show tickets Epics` for review, rework and capacity, and
`kontora skills show tickets "Epic supervision"` for workflow rules and authority limits.
See `kontora skills show cli Compatibility` before activation.

## kontora schedule

`kontora schedule TICKET_ID --at TIME | --after DURATION | --clear` — set or
clear the time the daemon moves an `open` ticket to `todo`. Needs a running
daemon. Exactly one of the three flags is required.

- `--at TIME` — an RFC 3339 instant or a local wall time such as
  `"2099-09-01 09:00"`, stored normalized to UTC. A date with no time, a local
  time skipped by a daylight-saving transition, and an instant already in the
  past are refused. Use an explicit offset to disambiguate a repeated hour.
- `--after DURATION` — a duration from now (Go's units plus `d` and `w`, so
  `3d` and `1w2d3h` both work), resolved on this machine's clock.
- `--clear` — remove the schedule. The ticket stays `open`.

```sh
kontora schedule TICKET_ID --at "2099-09-01 09:00"
kontora schedule TICKET_ID --after 3d
kontora schedule TICKET_ID --clear
```

Scheduling a `todo` ticket returns it to `open` and drops it from the queue.
Setting a schedule is refused on a running, closed or archived ticket, and while
a Plannotator session or a pending annotation owns it; `--clear` is refused only
while the ticket is running. `kontora run` clears the schedule and sets `todo`.
The daemon queues the ticket only if its dependencies allow it.

## kontora pause

`kontora pause TICKET_ID` — stop a running ticket and park it in `paused`. A
ticket that already closed cannot be paused. Refused on your own ticket.
On an agent epic, this stops only the supervisor. Running children continue.
On a durable graph wait, disarms progress without resetting its deadline.

## kontora retry

For legacy execution, `kontora retry TICKET_ID` resets an initialized ticket to
`todo` and clears the attempt counter. Refused for `in_progress`, `todo`, `archived`, passive
epics, and your own ticket.

Graph retry preserves execution and visit identity and loop counts. A new launch
gets a fresh invocation ID. Retry at an `end` node is refused. Retry re-arms an
eligible wait without resetting its deadline or bypassing release conditions.
At a paused command condition, retry reruns only the command with the same producer evidence.
Check the pause reason and `<logs_dir>/<id>/conditions/<node>.<evaluation_id>.log`.

A detached `HEAD` can prevent Kontora from registering a deployment wait after
an agent stage completes. If registration fails, the ticket pauses at the deployment
node. Kontora saves the cause in `last_error` and keeps the completed run and its
outputs in `history`. It records no wait or required commit.

Restore the expected branch in the ticket's worktree, then send `kontora retry TICKET_ID`
to the running daemon. The daemon verifies the checkout and registers the wait for
its `HEAD` commit without rerunning the agent. Neither offline retry nor
`kontora move TICKET_ID todo` can register the wait.

For interrupted runs, use **Retry** or **Run again** in the dashboard, or send
`kontora retry` to the running daemon with `--url` or `KONTORA_URL`.
The daemon handles cleanup as part of the request. If the previous work is still
active or termination is uncertain, the daemon reports the blocker and refuses replacement.

If the daemon lock blocks a local retry, `kontora retry` verifies that the
local daemon serves the same board before sending the request. If verification
or the request fails, the CLI does not fall back to editing the ticket file.

Offline retry only updates the ticket file. It cannot clear interrupted executions
and refuses if a launch is still reserved.
Use a daemon-backed retry for interrupted executions and paused command conditions.
With `auto_pick_up: false`, follow an eligible offline retry of executable work
with `kontora run TICKET_ID`. Daemon-backed retry queues dependency-ready work
even with automatic pickup off.

## kontora workflow-restart

`kontora workflow-restart TICKET_ID` requires the daemon. It creates a new graph
execution at entry and resets visit and loop counters. It invalidates old wait
IDs and retains history and worktree. It does not undo prior effects.
Restart uses the same daemon cleanup as Retry. It reports what is still active
or uncertain and refuses replacement if the daemon cannot confirm termination.

`kontora workflow-restart --from NODE TICKET_ID` starts the new execution at
`NODE`. It prints the node's configured exits and applies the preview without
asking for confirmation. Earlier nodes are skipped, not marked complete. The
current graph decides where each exit leads. If the first node to run is an
agent with `handoff: previous`, the command warns that there is no earlier output
to pass.

Use `kontora workflow-restart --from NODE --preview TICKET_ID` to print the same plan without restarting.

The ticket must have a saved execution. The daemon refuses end nodes,
conditions and targets with a path to a condition without its required result.
A path to `delivery.commit` or `previous.outputs` also needs a preceding
executable in the new execution. Start at or before the report producer.
`--from` refuses active waits, queued continuations, running probes and pending
recovery records. Unresolved dependencies block a restart that would run an
executable node. If the daemon is too old for `--from`, the CLI reports that an
upgrade is needed and does not restart at entry.

See `kontora skills show pipelines 'Workflow graphs'` for recovery limits.

## kontora release

Both forms require the daemon and print the receipt ID. No offline fallback exists.
Inspect the current state before releasing a human or plugin wait.
`kontora view TICKET_ID` prints a `release:` line, or a `release template:` line
for a plugin wait, with the current IDs and revision filled in. The same state
is in `GET /api/tickets/{id}` and the TUI as `graph_execution.execution_id`,
`graph_execution.wait.id` and `graph_execution.revision`:

```sh
kontora release --execution-id EXECUTION_ID --wait-id WAIT_ID --revision N \
  --request-id APPROVAL_ID --reason "Approved" TICKET_ID
```

For a plugin wait, add `--port PORT`, for example `--port pass` for `github/checks`.
Use a port with an outgoing edge on the wait node. Send the request to the
claiming daemon. Omit `--port` for human waits, which always take `released`.

The five flags shown in the example are required for both types of wait.
Use a unique request ID for each manual release on the board.
Use the original full ticket ID and payload for an identical retry. The daemon returns the stored receipt.
A conflicting request ID or a new request with a stale revision fails.
A stage agent cannot release its own ticket.

Deployment release takes no ticket or manual release flags:

```sh
kontora release --repo /srv/projects/app --environment production \
  --rev "$DEPLOYED_COMMIT" --event-id "$DEPLOYMENT_ID"
```

All four flags are required. `--repo` must name a checkout on the daemon host,
not its `.git` or Git common directory. Use the ticket's captured worktree path.
`--rev` is the full lowercase commit ID actually deployed (40 or 64 hexadecimal characters).
Refs, `HEAD`, tags and abbreviated hashes are invalid. Capture the deployed commit during deployment;
do not resolve a possibly changed HEAD afterward. Deployment release is refused from stage-agent context.

Matching requires the same repository, exact environment and equal/descendant deployed commit, using local evidence only.
Kontora does not fetch, merge or deploy. Missing objects, unsupported Git options and uncertain ancestry fail closed.
Non-equal commits require complete, non-shallow history; cherry-picked content is not equivalent.
Historical receipts can satisfy later waits and several tickets. They do not prove current environment state after rollback.
Acceptance is persisted before acknowledgement, not proof of immediate continuation.
Existing daemon access controls apply; shared-token/unauthenticated access is not verified named approval.

See `kontora skills show pipelines 'Durable waits'` for receipt and recovery storage.

## kontora done

`kontora done TICKET_ID` — move the ticket to `done`, stopping any running
agent and cleaning up its worktree. Refused when the ticket is the one this
process is a stage of; the pipeline sets the status on exit.

Cleanup removes the worktree only when it has no uncommitted or untracked
files. A worktree with such files stays for inspection. The branch always
stays. Kontora does not commit, merge or push the work.

## kontora cancel

`kontora cancel TICKET_ID` — move the ticket to `cancelled`, stopping any
running agent and cleaning up its worktree. Refused on your own ticket, like
`done`. Cleanup keeps the branch and any worktree with uncommitted or
untracked files, as for `done`.

## kontora move

`kontora move TICKET_ID STATUS` sets ticket status directly without advancing
the pipeline. It accepts `open`, `todo`, `paused`, `human_review`, `done`,
`cancelled`, and custom statuses from `statuses:`. To advance to a graph end
that applies its configured status, see [`skip`](#kontora-skip). For `archived`,
use `kontora archive`. Refused on your own ticket, whatever the target status:
the run's history entry is lost with it.

```sh
kontora move TICKET_ID human_review
```

If an `open` graph ticket still has an invocation, `kontora move TICKET_ID todo`
uses the local daemon for the selected board. The daemon checks that the prior
run stopped before it clears the invocation and queues the same visit.

## kontora skip

`kontora skip TICKET_ID` advances a legacy list to the next stage or marks the
ticket done at the final stage. Local legacy skip only updates the file. After
an intermediate local legacy skip, use `kontora run TICKET_ID` if automatic
pickup is off. Local legacy skip refuses if a launch is still reserved or the
running daemon may still own the execution.

For graphs, the owning daemon follows `complete` for agents and `pass` for
checks. It skips an action or condition only if all ports lead to the same
node. It cannot skip a wait, loop, or end node. The destination must be
executable or an `end`. You cannot skip to an action that requires
`delivery.commit` or `previous.outputs`. Run the producer first.
A skip to an end applies its configured status and keeps the worktree. Both
graph destinations clear `scheduled_at` and `last_error`.

Skip never records a successful run. Daemon-backed skip queues dependency-ready
work even with `auto_pick_up: false`. If a graph skip response is uncertain,
inspect the saved node before repeating the command.

## kontora set-stage

`kontora set-stage TICKET_ID STAGE_OR_NODE` selects a legacy stage or an
executable graph node. Status, attempt, and schedule stay unchanged. The command
never queues work, but a `todo` ticket remains eligible for pickup. A graph
selection requires the owning daemon. Only selecting the current executable
visit is a no-op. Any other selection creates a new visit in the same execution,
even if the graph visited that node before. Use `kontora view` to find node IDs
and `kontora retry` to run a paused selection. You cannot start a new visit
at an action that requires `delivery.commit` or `previous.outputs`.

Both commands are refused on your own ticket. Pause running work or an armed
workflow wait first. Wait for agents and probes to stop and close active
Plannotator reviews. Pause disarms the wait. The override that changes the node
retires the wait. If a journal still owns the previous work or wait transition,
the daemon refuses the override.

## kontora note

`kontora note TICKET_ID [TEXT]` — append a note under the body's `## Notes`
section. Positional text remains supported. Without text arguments, it reads
stdin and removes trailing LF characters. Notes also trim surrounding whitespace
and reject empty text. For literal submission, use the Handoff submission
method: `kontora skills show cli "Handoff submission"`.

This is how you leave something for the next stage to read: a stage prompt
containing `{{ .Ticket.Description }}` gets the whole body, notes included.

Adding or editing note text shifts headings outside fenced code only when the
shallowest heading is h1 or h2. That heading becomes h3. Relative levels stay
the same, capped at h6. Notes whose shallowest heading is h3 or deeper need no
shift. Backtick and tilde fenced code stays unchanged; Kontora appends a closing fence
if needed. Outside fenced code, a line beginning with `# ` or `## ` at column
zero ends the Notes section. Inside fences, those lines do not end Notes, and
bold-only lines do not open notes.

Kontora writes each note with a byline containing its timestamp, author and 4-character id:
`**2026-03-06T12:00:00Z · claude · q88f**`. Outside fences, a bold-only line
opens a note only if its first `·` field starts with `YYYY-MM-DD`, or if it
matches the full `at · author · id` grammar. That grammar permits empty `at`
and author fields, plus optional `re:<id>` and `edited` flags. For example,
`** ·  · cd34**` is a byline. `**Verification:**` stays note text.
On add or edit, byline-like bold lines in note text use outer `__` instead of
`**` when stored. Both render as bold.

Existing tickets are not migrated. Full-body writes do not normalize note text.
Use `kontora view --notes TICKET_ID` to include old sections after Notes.

Under the daemon, the author defaults to `$KONTORA_AGENT`, the name of the
agent for the run, so you do not have to pass it.

| Flag | Description |
|------|-------------|
| `--author NAME` | Override the author. |
| `--reply-to NOTE_ID` | Reply to that note. One level only: replying to a reply is refused. |

Put both flags before the ticket ID, including when using stdin:

```sh
kontora note --reply-to NOTE_ID TICKET_ID < /absolute/path/note.md
```

A flag written after the ticket ID is refused.

## kontora summary

`kontora summary TICKET_ID [TEXT]` — set the ticket's summary.
Positional text remains supported. Without text arguments, it reads stdin and
removes trailing LF characters. Summaries preserve spaces and internal newlines;
the command does not shorten them or force them onto one line.

Use the Handoff submission method for literal text:
`kontora skills show cli "Handoff submission"`.

```sh
kontora summary TICKET_ID < /absolute/path/summary.txt
```

The daemon clears the summary when a new stage starts. At stage completion,
it captures the summary on the ticket and its `history` entry. Stage capture
cuts text above 4,000 bytes at a UTF-8 boundary and appends `\n[truncated]`.

## kontora dep

`kontora dep TICKET_ID DEPENDENCY_ID` — make `TICKET_ID` wait on
`DEPENDENCY_ID`. Only the dependent ticket is written; the reverse edge
(`blocks`) is derived on read. A dependency that would close a cycle is
rejected and the error names the cycle.

```sh
kontora dep SECOND_ID FIRST_ID
```

`SECOND_ID` stays in `todo` until `FIRST_ID` is `human_review`, `done`,
`cancelled`, `archived` or legacy `closed`. See
`kontora skills show tickets Relations`.

## kontora undep

`kontora undep TICKET_ID DEPENDENCY_ID` — drop the dependency edge.

## kontora link

`kontora link TICKET_ID TICKET_ID...` — relate the first ticket to each of the
others, and not the others to each other. Both sides of each link are written.

```sh
kontora link TICKET_ID OTHER_ID THIRD_ID
```

## kontora unlink

`kontora unlink TICKET_ID TICKET_ID...` — remove the relation between the first
ticket and each of the others, on both sides.

## kontora ticket

Requires the daemon. These commands print JSON. Local requests verify the selected
store; remote requests use `--url` and `--token`. Use exact ticket and source IDs.
The CLI does not expand prefixes or fall back to another source.

```sh
kontora ticket sources
kontora ticket lookup --scope all "health check"
kontora ticket detail --source SOURCE_ID TICKET_ID
kontora ticket claim --source SOURCE_ID --revision REVIEWED_REVISION TICKET_ID
kontora ticket archive --source primary --note "No longer needed" TICKET_ID
kontora ticket restore --source primary TICKET_ID
kontora ticket reparent --source primary TICKET_ID EPIC_ID
kontora ticket unparent --source primary --expected-parent EPIC_ID TICKET_ID
```

`sources` lists secondary folders. Use `primary` for the primary store.
`lookup` searches metadata in `all` or `primary` scope. Use `search` for local
body and frontmatter matching. Read `detail` in the selected source before Claim.
If the revision changed or the primary ID is occupied, Claim refuses without an
automatic refresh or retry.

Archive and restore use the daemon's closed and prior-status rules. Conditional
unparent refuses a stale parent or an older daemon that cannot enforce the
condition. A stage agent cannot use these mutations on its own ticket. Dashboard
assistant auto-approval does not cover them.

## kontora template

Requires the daemon. Local requests verify the selected store; remote requests
use `--url` and `--token`. Template IDs must be exact.

```sh
kontora template list --json
kontora template show --json implement-handoff
kontora template preview --path /absolute/path/to/repo --input feature="Chat settings" implement-handoff
```

`show` lists the workflow inputs, then the template inputs, with types and
whether each is required. `preview` takes the same flags as
`kontora new --template` and prints the machine, board, workflow, status,
target, warnings, blockers and rendered brief. It creates nothing. An older
daemon without template preview makes the command fail.

## kontora archive

`kontora archive --days N [flags]` — mark every `done`, `cancelled` or legacy
`closed` ticket whose file has not been modified for at least N days as
`archived`, which hides it everywhere and keeps the file. Local only.

- `--days N` — required, positive. Age threshold on the file's mtime.
- `--dry-run` — list what would be archived, write nothing.
- `--path PATH` / `--project NAME` — limit to one repository. Not combinable.
- `--status STATUS` — one of `done`, `cancelled`, `closed`.
- `-y`, `--yes` — skip the confirmation prompt. Required when stdin is not a
  terminal, so an agent must pass it or the run fails.

```sh
kontora archive --days 30 --dry-run
kontora archive --days 30 --yes
```

Apply uses the candidates from that invocation's preview. Any changed candidate
causes refusal before the first save. A later write failure reports earlier
saves and does not roll them back. A separate dry run does not pin the set.
Apply refuses while the selected config's daemon holds its lock. Daemons using
other config directories and external sync are outside this check.

## kontora logs

`kontora logs [--stage NAME] [--run N] TICKET_ID` — print the agent's plaintext log.
An explicit `--stage` does not fall back to another stage's log.
Without `--stage` it shows the most recent one. Paged only on a terminal.
Graph logs retain `<node>.<visit-id>.<invocation-id>.log`, with older visit-log fallback.
Probe output is `<logs_dir>/<ticket>/waits/<wait-id>/<poll-id>.log`; wait projections retain a log reference.

```sh
kontora logs TICKET_ID
kontora logs --stage implement TICKET_ID
kontora logs --stage implement --run 0 TICKET_ID
```

`--run` needs a stage and a daemon. `--run 0` selects the first occurrence.
Missing captures and daemon responses that cannot confirm the exact occurrence
are errors. The CLI does not return the latest log as a substitute.

## kontora activity

`kontora activity [--stage NAME] [--run N] [--json] TICKET_ID` — print one stage run's
structured transcript: the agent's messages and tool calls, one per line.
Falls back to the plaintext log for agents that write no session record. Needs
a running daemon. An explicit `--run` requires `--stage`. With a stage and no
run, the default is occurrence zero. `--json` prints the daemon response without
a pager. Inspect `source` and `stale` before treating plaintext as run evidence.

```sh
kontora activity --json --stage implement --run 2 TICKET_ID
```

## kontora sessions

`kontora sessions [flags] TICKET_ID` — print the files behind the ticket's
runs, skipping imported history. Columns are stage, run, artifact, path, and a
reason when the path is `-`. Local only: every path names a file on this
machine.

- `--stage NAME` — only this stage.
- `--run N` — only this run number within the stage (0 or greater).
- `--logs` — stage log paths instead of session files.
- `--events` — activity sidecar paths instead of session files.
- `--all` — all three for every run.

In the run column, `-` marks the per-stage log and `?` a file no run claims.

## kontora changes

`kontora changes TICKET_ID` — print the commits on the ticket's branch and the
per-file line counts against its base. Needs a running daemon.
Uncommitted and untracked files are not included; inspect them in the ticket's worktree.

## kontora stats

`kontora stats [flags]` — print throughput, median cycle time, first-pass rate,
and per-stage, per-agent and per-project breakdowns. Needs a running daemon.

- `--range RANGE` — `1d`, `1w`, `30d`, `90d` or `all`. Defaults to `90d`.
- `--project NAME` — only this configured project.
- `--pipeline NAME` — only this pipeline.
- `--json`: print the daemon response as JSON.

```sh
kontora stats --range 1w --project myrepo
```

## kontora automation

`kontora automation COMMAND [flags]` manages agent automations without tickets.
An automation runs an agent with a saved prompt and repository. It can start on a schedule, on an event, or on request.
See [Automations](https://worksonmyai.github.io/kontora/automations/) for setup and examples.
See `kontora skills show config automations` for the YAML, schedule syntax, overlap policies, workspaces, and prompt data.
All operations use the daemon API, including local reads and schedule preview.
There is no offline fallback to runtime storage. An explicit `--url` works without
local configuration. Parent and child `-h` work offline.

Every child accepts `--config PATH`, `--url URL`, `--token TOKEN`, and
`--operator-token TOKEN`. Credentials default to `KONTORA_TOKEN` and
`KONTORA_OPERATOR_TOKEN`. HTTP and terminal connections send both independently.
Automation commands do not accept `--tickets-dir` or use ticket ID resolution.

`REF` accepts full automation IDs (`aut-` plus 32 lowercase hexadecimal characters)
or exact configuration keys only. Display names and abbreviated IDs are rejected.
Keys resolve from active definitions. After deletion, use the original full ID
for retained history and logs; a recreated key identifies a different definition.

Every noninteractive child accepts `--json`. Stdout contains API objects;
request identities and diagnostics go to stderr. List and history keep availability
and pagination envelopes. Empty collections remain `[]`; unknown costs and
statistics remain `null`.
`ls --json` prints the availability envelope when HTTP 200 reports unavailable storage.
The CLI explains the error on stderr and exits nonzero.
HTTP errors produce diagnostics and a nonzero exit without JSON stdout.
Human output distinguishes scheduling state from execution phase and unknown cost from zero.

## kontora automation ls

`kontora automation ls [flags]` lists definitions in key order, including full ID,
key, name, enabled state, run phase, schedule, timezone, next occurrence, agent,
and last outcome.

- `--state STATE` — `all` (default), `enabled`, or `paused`.
- `--query TEXT` — case-insensitive substring across searchable definition fields.
- `--project NAME` / `--agent NAME` — exact project or agent filters.

## kontora automation view

`kontora automation view REF [flags]` shows the complete specification, prompt,
revision, schedule, event triggers, current and last runs, statistics, and cost coverage.

## kontora automation new

`kontora automation new [flags]` creates a scheduled definition in the daemon's YAML.
Automatic runs default to disabled.

- `--name NAME` — required display name.
- `--prompt-file FILE` — required local prompt template file; `-` reads stdin.
- `--path PATH` — required repository path on the daemon host.
- `--agent NAME` — required configured agent.
- `--schedule VALUE` — required numeric five-field cron or whole-minute interval.
- `--key KEY` — configuration key; derived from the name when omitted.
- `--model MODEL` — optional supported model override.
- `--timezone ZONE` — IANA timezone, default `UTC`.
- `--workspace MODE` — `worktree` (default) or `repo`.
- `--overlap POLICY` — `skip` (default), `queue`, or `replace`.
- `--timeout DURATION` — positive duration, default `30m`.
- `--bot-id ID` — optional bot profile to attach.
- `--unattended` — grant supported board writes to runs with a bot attached; default false.
- `--enabled` — enable automatic runs, default false. `--enabled=false` sets false explicitly.
- `--request-id ID` — stable request identity, generated once when omitted.

```sh
kontora automation preview --schedule "0 9 * * 1-5" --timezone Europe/Berlin
kontora automation new --name "Morning report" --path /absolute/path/to/repo \
  --agent claude --schedule "0 9 * * 1-5" --timezone Europe/Berlin \
  --prompt-file /absolute/path/prompt.md
```

Creation, duplication, and manual runs print the request ID to stderr before
sending. Mutations do not retry automatically. Keep the identity after an
uncertain response and repeat the same inputs with the same request ID.

## kontora automation update

`kontora automation update REF [flags]` changes only explicitly supplied fields.
Accepts every specification flag from `new` except the immutable `--key`:
`--name`, `--prompt-file`, `--path`, `--agent`, `--model`, `--schedule`,
`--timezone`, `--workspace`, `--overlap`, `--timeout`, `--bot-id`,
`--unattended`, and `--enabled`.
At least one field is required. The CLI fetches the definition, preserves omitted
fields, and submits the complete specification. `--model ''` clears the override;
`--enabled=false` disables automatic runs. `--prompt-file -` reads stdin.
Update preserves event triggers. Use `--schedule ''` to remove a schedule if event triggers are already set.
`--bot-id ''` detaches the bot. Attach or change the bot first, then grant writes
with `--unattended=true` in a separate update. Use `--unattended=false` to revoke
the grant. Update does not accept `--request-id`.

`--revision N` supplies a positive expected revision. Otherwise the CLI uses the
fetched revision. Delete, pause, and resume use the same policy. Stale revisions
fail without an automatic retry or overwrite. Inspect the definition before
repeating a change.

## kontora automation duplicate

`kontora automation duplicate REF [flags]` copies the specification into a new,
disabled definition. The copy keeps the event triggers and bot attachment.
It does not keep an unattended grant. Accepts `--name NAME`, `--key KEY`, `--enabled`, and
`--request-id ID`. The default name is `<name> (copy)`; the server derives the key
when omitted. Retry with unchanged source inputs and the same request ID.
Changed inputs under the same request ID remain a conflict.

## kontora bot-tool

An attached automation uses `kontora bot-tool [--request-id ID] OPERATION 'JSON-ARGUMENTS'`
with its execution credential. The daemon supplies the connection; the command
has no shared-token or offline fallback. For example:

```sh
kontora bot-tool memory.read '{}'
kontora bot-tool question.submit '{"text":"Which report should I prioritize?"}'
```

Automation runs cannot write memory through bot tools. Only runs with an active
unattended grant can change the board through these tools. If you omit the request
ID, the command prints one to standard error before sending. To retry within one
execution, pass the original ID, operation, and exact JSON text, including spaces.
If the outcome is uncertain, check the board first.

## kontora automation delete

`kontora automation delete REF --yes [flags]` deletes the definition and requests
termination of unfinished work. Historical runs and logs remain.
`--yes` or `-f` is required before a deletion request. Accepts `--revision N`.
JSON confirmation contains the resolved `id` and `deleted` status.

## kontora automation pause

`kontora automation pause REF [flags]` disables schedules and event triggers without
cancelling accepted runs. Manual runs remain available while paused.
Accepts `--revision N`.

## kontora automation resume

`kontora automation resume REF [flags]` enables schedules and event triggers without
replaying missed slots or events. Accepts `--revision N`.

## kontora automation run

`kontora automation run REF [flags]` requests a manual run, including while paused.
Accepts `--request-id ID` and `--input-file FILE`. The file must contain one JSON
value and be at most 64 KiB. Use `--input-file -` to read stdin.
The response describes the accepted request, not proof of completion.
The overlap policy can queue or skip the request.

Manual runs print the resolved full automation ID and request ID to stderr before
sending. After an uncertain response, retry with that original identity pair
and the same input.
An explicit `--request-id` requires the original full automation ID, never a key.
A recreated key could otherwise launch a different definition.

## kontora automation stop

`kontora automation stop REF --run N [flags]` requests termination of an exact
positive run number. It never switches to another current run.
The returned `stopping` or `recovery_required` phase does not prove termination.
Inspect the returned phase and outcome rather than assuming the run stopped.

## kontora automation runs

`kontora automation runs REF [flags]` reads one history page.
`--offset N` defaults to `0`; `--limit N` defaults to `20` and accepts `1` through `200`.
Rows include number, trigger, phase, outcome, timestamps, result, exit codes, and
nullable cost. New runs can shift later pages; pagination does not promise a snapshot.
Use the original full ID to read retained history after deletion.

## kontora automation logs

`kontora automation logs REF --run N [flags]` reads composed logs for a positive
run number. Human output includes timestamp, source, kind, and text.
`--json` prints structured logs. `--raw` prints unchanged endpoint text without
styling, paging, or status prose. `--raw` and `--json` are mutually exclusive.
Raw logs are composed text, not original terminal capture.
Use the original full ID for retained logs after deletion.

## kontora automation preview

`kontora automation preview --schedule VALUE [--timezone ZONE] [flags]` returns
the server's schedule description and four future occurrences using the daemon's
clock. The timezone defaults to `UTC`. Preview does not change configuration and
has no offline mode.

## kontora automation terminal

`kontora automation terminal REF --run N [flags]` inspects server-resolved
terminal metadata for a positive run number. The server verifies terminal identity
and eligibility. The command does not attach or construct a local tmux target.

## kontora automation attach

`kontora automation attach REF [--run N] [--rw] [flags]` attaches read-only to the
current run. `--run N` selects an exact positive run number without requiring a
live definition. The server verifies the saved terminal identity and eligibility.
Queued, completed, or unavailable runs have no attachable terminal.
`--rw` enables input. There is no `--json` flag.
Interactive: never run attachment from an agent.

## kontora attach

`kontora attach [--rw] TICKET_ID` — attach to the running ticket's terminal:
the tmux window locally, a WebSocket in remote mode. Read-only unless `--rw`.
Interactive: it takes over the terminal, so never run it from an agent.
For automations, `kontora attach AUTOMATION_ID` accepts a full ID and selects the
current run through the daemon. `--operator-token TOKEN` defaults to
`KONTORA_OPERATOR_TOKEN`. Use `kontora automation attach REF --run N` for an exact
run or a configuration key.

## kontora review

`kontora review TICKET_ID` — open the ticket's diff in Plannotator. The daemon
spawns the binary, so in remote mode the window opens on the daemon host. The
ticket must be in `human_review`. Plannotator refuses graph tickets. Use
`kontora changes TICKET_ID` to inspect committed changes instead.

## kontora annotate

`kontora annotate TICKET_ID` — open the ticket's markdown in Plannotator, on
the daemon host in remote mode. Requires a non-graph ticket in `open`.

## kontora phase-complete

`kontora phase-complete TICKET_ID --completed TEXT --next TEXT` — signal a
boundary between two ticket phases from inside a checkpointing run. Agents call
it, not people. It reads no config and talks to no daemon.

Without `KONTORA_CHECKPOINT_FILE` in the environment it records nothing, says
checkpoint compaction is off for the run, and exits 0.

## kontora estimate-compaction

`kontora estimate-compaction [flags]` — project token savings from checkpoint
compaction by replaying completed pi session traces. Read-only, local only.

- `--logs-dir PATH` — logs directory. Defaults to the config's `logs_dir`.
- `--stage NAME` — stage to analyse. Defaults to `implement`.
- `--thresholds LIST` — comma-separated token thresholds.
- `--top N` — sessions in the report. Defaults to 20.

## kontora start

`kontora start [--address HOST] [--port PORT] [--pocket-id-config PATH]` runs
the daemon in the foreground. One instance per config directory; a second
exits on the file lock. Local only, and it does not return.

`--address` starts one listener and overrides `web.host` or `web.listen_hosts`.
`--port` overrides the shared `web.port`.

The daemon reads a `web.token` file reference only at startup. It skips the
read if the web listener is disabled or `KONTORA_WEB_TOKEN` is nonblank after
trimming. Restart the daemon to apply a new token. See
`kontora skills show config 'Web token file'` for the file requirements.

Set `pocket_id` in `config.yaml` to enable native Pocket ID browser sign-in.
Use an absolute path or a path relative to the selected config directory.
`--pocket-id-config PATH` overrides the setting and requires an absolute path.
Keep the owner-only YAML file outside Git. Set `issuer_url`,
`client_id`, and `client_secret`. For each credential, use a YAML string or
`{file: /absolute/path}` to read from an owner-only regular file. Both forms
accept one nonblank UTF-8 line with no control characters or Unicode line
separators. A final LF or CRLF is optional. On macOS, neither the YAML file
nor a referenced file can have an extended access control list (ACL).
The daemon loads these files at startup. Restart it to rotate credentials.

Native sign-in requires `web.enabled: true` and one HTTPS board hostname
in `web.allowed_hosts`. The public HTTPS route must use port 443. The daemon
can listen on a different port. Native sign-in cannot run with restricted
authority mode or bb embedding (`web.bb_origin`). Omit both `pocket_id` and
`--pocket-id-config` to keep legacy shared-token access or an existing OAuth2
Proxy deployment. See
[Native Pocket ID setup](https://worksonmyai.github.io/kontora/remote/#sign-in-with-pocket-id).

## kontora artifact

Use `kontora artifact list [NAME|STYLE|library]` for the index, an example's interaction checks, art direction or library examples. Set
`KONTORA_ARTIFACT_DIR` to a private absolute path outside the checkout or pass
`--dir PATH`. An artifact node supplies the directory for its invocation.

- `kontora artifact init NAME` creates `source.html` from a template, specialized example or `presentation-deck`.
- `kontora artifact build --title TITLE [--runtime auto|html|react] [--style STYLE] [SOURCE]` writes `page.html` and prints the document metadata.
- `kontora artifact check [--runtime auto|html|react] [--style STYLE] [SOURCE]` compares a fresh build with the saved page. Use the same options and source. This does not run the page or check TypeScript types.
- `kontora artifact gallery` writes `gallery.html` with the bundled examples.

See `kontora skills show artifacts` for authoring and reporting a revision.

## kontora setup

`kontora setup [--agent | --recipe NAME]` — all setup modes are local-only.
Plain `setup` runs the interactive wizard to write a fresh config.
`setup --agent` prints the setup brief without writing a config.

Use `kontora setup --recipe NAME` to print only the named YAML fragment. Choose
`implement-review`, `plan-only`, `implement-test-review`, `review-pages` or `plan-page`.
Preview needs no terminal and does not read or change the config, create tickets,
or start work. Do not combine it with `--agent` or `--config`.

To install a recipe, replace `YOUR_AGENT` with a configured agent name in each step
or agent node. Merge the entries under `stages:` and `pipelines:` without replacing
existing entries. Rename collisions and update references to renamed stages. For
`implement-test-review`, replace the `tests` node's `exit 2` and the repair
prompt's `YOUR_TEST_COMMAND` with the same trusted test command. Use `0` for
pass, `1` only for repairable test failures, and another nonzero exit for other
failures. Keep one YAML document and run `kontora doctor` after the merge.

Select a recipe explicitly on a draft, for example
`kontora new --status open --pipeline implement-test-review "TITLE"`.
Run the example from the target repository's main checkout or pass `--path`.
Use `--pipeline plan-only` for a plan without implementation. If you renamed a
pipeline, select it by its new name.

## kontora workflow-simulate

`kontora workflow-simulate --recipe implement-test-review --scenario scenario.json`

`kontora workflow-simulate --config /path/to/config.yaml --pipeline NAME --preflight`

For a scenario on a graph that selects ticket fields, pass `--ticket FILE`
with a Markdown ticket. Use a copy without `graph_state` to simulate a new
execution. Preflight explores possible field values and does not take a ticket.

Choose one source (the built-in graph recipe or an explicit config and graph
pipeline) and one mode (`--scenario FILE` or `--preflight`). The command is
read-only and offline, ignoring `KONTORA_URL`. It never runs checks, condition
commands, hooks, Git, or agents. It never opens a ticket store or makes worktrees or logs.
With `--config`, Kontora runs the top-level Lua code in each configured plugin
to obtain its descriptor. It does not invoke plugin callbacks.

A scenario is a JSON array. Each event names an executable node, command condition,
or declared wait in `node`. Event errors use a one-based index. Field names match
regardless of case. Each field can appear only once per event. Agent and check
events accept `outcome: complete` or `failed` and an integer `exit_code` from
`0` to `255`. Checks require an exit code; agents default to zero. Omitted
outcome defaults to `complete` for zero and `failed` otherwise. Checks route by
exit code, reject `failed` with zero, and cannot supply a verdict. A successful
agent must supply a declared verdict if the node declares any. An agent can also
use `outcome: blocked` without a verdict. The simulation follows the `blocked`
edge if configured. Without that edge, the simulator rejects the event,
prints `status=paused` and exits nonzero.

- For an action, supply `node` and `port`, for example `{"node":"package","port":"uploaded"}`.
- For a wait, use `wait`, not `port`: `{"node":"checks","wait":"pass"}`.
  Human and deployment waits accept `released`. Plugin waits accept a declared
  port. Any wait with a timeout also accepts `timeout`.
- A successful agent, action or non-timeout plugin probe can include `outputs`.
  Put them on the producer event, not the consumer. A wait's outputs attach to
  its transition and do not replace the preceding executable's report.
  See `kontora skills show plugins 'Test a workflow action'` for an example.

Omit `outcome`, `exit_code` and `verdict` on actions and waits. A command
condition event supplies only `node` and `exit_code`, for example
`{"node":"has-notes","exit_code":0}`.
A `when` condition needs no event.

Inspect `Final:` for the node, stop reason and status. An end, a pause, a wait
or missing scenario input can all exit zero. Missing required `outputs` can
pause the consumer before its callback. A rejected transition exits nonzero.

Preflight models graph routes, including action ports, declared waits and
command condition exits `0` and `1`. It shows paths to incompatible conditions,
producers that cannot supply a required report, and waits that need a checkout
before any agent, check or action completes. It does not inspect a real checkout.
At runtime, an existing checkout can let the wait start; it does not release the wait.

Preflight warnings alone do not cause a nonzero exit. Rejections
and inconclusive exploration (more than 4,096 interpreter steps needed) exit
nonzero. Preflight does not test real execution, suspension, or release authority.
See the `pipelines` skill for a starter scenario.

## kontora doctor

`kontora doctor` checks the config, `git`, `tmux`, agent binaries, project
repositories, Plannotator, plugin descriptors, and the web port. It also reports
plugin reload errors if the local daemon's web API is available. Exits non-zero
when a hard prerequisite fails. Missing directories and an occupied port are
warnings. Local only.

For each entry in `remote_servers`, doctor connects to the server and checks its
token and board ID. All these checks share a 5-second limit. A failure is a
warning because the server can be asleep. Doctor also warns if other users can
read the entry's token file.

Pass `--run-plugin-doctor` only if you trust the config and its scripts. The flag
lets plugin callbacks run local commands and make HTTP requests. Temporary
`k.state` keeps plugin state separate from the daemon's state. It does not
isolate other effects.

## kontora plugin

Use `kontora plugin -h` to browse commands by task. For one command and its flags,
run `kontora skills show cli 'kontora plugin new'`, replacing `new` with the command name.

`kontora plugin list` prints live plugin status, errors, and counters as JSON.
It includes unconfigured bundled plugins. If `status` is `error`, read
`last_error`. The daemon can still be serving the previous runtime.

`kontora plugin reload NAME` asks the daemon to reload its config and all
configured scripts. Both commands require a reachable daemon web API and
accept `--url` and `--token`. `NAME` must be known to the daemon. A CLI-only
`not_configured` entry does not qualify. If reload times out, check `plugin list`
before retrying. The daemon may have applied the change.

`kontora plugin catalog [--ticket ID]` includes job launchers but omits paged and rich views.
In the connected TUI, press `x` for plugins or `X` on the board for toolbar pages.
`plugin run PLUGIN/COMMAND` can change tickets or
contact an external service. Inspect the target, effects and confirmation
first. Keep the request ID and any revisions `run` prints to stderr.
After a disconnect, check `plugin request REQUEST_ID` first. Code `refused`
means the command declined before any possible effect. For an identical
retry, reuse the original `--request-id`, `--revision` and, for ticket commands,
`--target-revision`. See `kontora skills show plugins 'Run a command'`.

For a job launcher, a `complete` receipt means the daemon accepted the job.
Use `kontora plugin jobs` to list retained jobs on the owning daemon.
Pass `result.job_id` to `kontora plugin job JOB_ID` for progress and the final result.
Use `kontora plugin cancel-job JOB_ID` to stop unfinished work. Check status after a lost reply.
All three commands require operator authentication.

Live diagnostics require operator authentication. Use `plugin inspect [NAME]`,
`plugin permissions NAME` and `plugin logs NAME` for the applied runtime.
These read-only commands print JSON:

- `kontora plugin history NAME` lists recent attempts for one plugin, newest first.
- `kontora plugin failures` lists attempts with `failed: true` across all plugins.
- `kontora plugin trace TRACE_ID` shows timings and host operations for one `trace_id`.
- `kontora plugin explain --ticket ID` compares the exact primary ticket's saved wait with recent probes.

`history` and `failures` accept `--limit N` (1 to 100, default 50) and
`--cursor CURSOR` from `next_cursor`. If the cursor expires, start again without it.
See `kontora skills show plugins 'Inspect plugin attempts'` for recovery.

Stage agents cannot invoke `plugin run`, `plugin cancel-job`, `plugin redeliver` or `plugin resolve-delivery`.
Inspect `plugin deliveries` before considering
`plugin redeliver PLUGIN/SUBSCRIPTION EVENT_ID`. Redelivery can repeat effects.
After reconciling a quarantine, an operator can record cancellation without replay:
`plugin resolve-delivery PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm`.
Copy the stored `identity` from `plugin deliveries`. Assistant requires human approval even in auto mode.

These subcommands run locally. For new Lua code, read
`kontora skills show plugins 'Build an API 2 package'` and
`kontora skills show plugins 'Test a workflow action'`.

| Command | What it does |
|---------|--------------|
| `kontora plugin schema [--lua] [NAME\|PATH]` | Print API 2 signatures and permissions, optionally with a local package's declarations, as JSON or Lua. |
| `kontora plugin new --package DIR --template KIND` | Create an API 2 package and fixture in a new directory. Choose `action`, `application`, `channel`, `command`, `hook`, `schedule`, `subscription`, `view` or `wait`. |
| `kontora plugin test DIR` | Run `tests/**/*.json` in path order. Each fixture starts with fresh state. An empty suite fails. |
| `kontora plugin test PACKAGE FILE` | Test a local API 2 path with one version 2 JSON fixture. |
| `kontora plugin lint PACKAGE` | Check API 2 declarations offline without running handlers. |
| `kontora plugin diff OLD NEW` | Compare API 2 declarations. Exit with status 1 on potentially incompatible changes. |
| `kontora plugin dev DIR` | Preview the fixture board on loopback without live configuration. |
| `kontora plugin state inspect DIR` | Inspect a local instance's `state.json` without showing values. |
| `kontora plugin state migrate DIR --from N --to N [--changes FILE]` | Stop the daemon first. Migrate offline and print the backup path. |
| `kontora plugin pack PATH --output FILE` | Verify local dependency pins and pack a local package. |
| `kontora plugin verify FILE [--sha256 DIGEST]` | Check an archive. |
| `kontora plugin install FILE --sha256 DIGEST` | Install without activating. Use an independently verified digest. Set `--plugins-dir` if the daemon uses a nondefault store. |
| `kontora plugin installed [--plugins-dir DIR] [--config FILE] [--json]` | Inspect a local store. Repeat `--config` for saved references. Use `plugin inspect` for applied status. |
| `kontora plugin app INSTANCE --config FILE --prefix PREFIX --project PROJECT --agent AGENT [--automations] [--apply DIGEST]` | Stop the daemon. Preview a pinned instance's additions. Repeat with the preview digest to save a backup and add the reviewed YAML. See `kontora skills show plugins 'Manage installed packages'`. |
| `kontora plugin dependencies NAME --config FILE [--json]` | Show libraries, provider bindings and consumers without Lua. |
| `kontora plugin disable NAME --config FILE [--apply]` | Offline only. Preview or back up and remove one API 2 entry from the first config. |
| `kontora plugin uninstall DIGEST --plugins-dir DIR --config FILE [--apply --exclusive --backup FILE]` | Stop all consumers, supply every config and use a new backup outside the store. Reinstall the backup before restoring config. |
| `kontora plugin export --config FILE --output FILE` | Write the selection without settings, grants or credentials. |
| `kontora plugin import FILE --archives-dir DIR --plugins-dir DIR --sha256 DIGEST` | Verify a trusted manifest and digest-named archives before installing into a fresh unwatched store. Set up bindings locally. |
| `kontora plugin rollback DIGEST` | Verify an installed version under `--plugins-dir` and print the setting to restore. |
| `kontora plugin describe NAME\|PATH` | Print the Lua descriptor as JSON. |
| `kontora plugin check PATH` | Check the script and descriptor. Warn if `min_poll` is below 10 seconds. |
| `kontora plugin call NAME\|PATH METHOD` | Run `probe`, `action`, `deliver`, or `doctor`. Add `--fixture FILE` to run offline. `event` requires `--fixture`. |
| `kontora plugin new [--wait\|--channel\|--action] PATH` | Write a legacy `.lua` script. Defaults to a wait plugin. Refuses an existing file. |

`test`, `lint` and `diff` take local API 2 paths, not configured aliases.
They cannot verify your settings, grants, provider bindings, stored state or workflow routes.

For `describe` and `call`, use a configured name, bundled name or local path.
A configured name takes priority over a file with the same name. For `check`,
`describe` and `call`, pass `./ci` for a directory or `package:./ci.lua` for a
single API 2 file. A plain `./ci.lua` selects the legacy loader.

Only call scripts you trust. Callbacks can use host modules, including commands
and HTTP. State is temporary unless you pass `--state-dir PATH`.

For a single offline callback, use `--fixture FILE` with a version 1 fixture
and an explicit path or bundled name. Prefer `plugin test` for API 2. The call
ignores config and uses scripted hosts. Do not pass `--config`, `--input`,
`--state-dir`, `--with`, or `--plugin-with`. See
`kontora skills show plugins 'Test a callback offline'`.

For an ordinary `call`, `--plugin-with JSON` replaces the configured plugin-level settings.
Descriptor defaults still apply. Use `--with JSON` for wait, action, or channel settings.
With `doctor`, use either `--plugin-with` or its alias `--with`.

`--input JSON` takes probe fields such as `commit`, action fields such as
`invocation_id`, or a delivery object with `channel` and `event`. For `probe`
and `action`, set `mode` if the script declares more than one choice for that
method. For `deliver`, set `channel.type` if the script declares more than one
channel. An action returns a declared `port` and can include `summary` and `output`.
API 2 actions and completed probes can also return structured `outputs`.

A callback error prints a JSON error and exits 1. Argument, script-load, and
fixture errors go to stderr and leave stdout empty. If the callback also
fails, a transcript mismatch or unused expectation takes precedence.

A `fail` row from `plugin call ... doctor` is a result, not a call error.
Lua `print` and `k.log` output go to stderr.

```sh
kontora plugin new --action ./example-action.lua
kontora plugin check ./example-action.lua
kontora plugin call ./example-action.lua action
```

See `kontora skills show plugins` for setup, local authoring examples, and links
to the script API.

## kontora config

In local mode, `kontora config` reads the saved configuration and applies
defaults. It masks literal `web.token` values and shows file references without
resolving them. In remote mode it lists the daemon's pipelines, agents and custom
statuses.

`kontora config get KEY` reads one setting from the running daemon and prints
one JSON scalar. Use `--url` or `KONTORA_URL` to select a remote daemon. If it
requires a token, use `--token` or `KONTORA_TOKEN`. Without a URL, the CLI reads
connection details from `--config` or the default config path. It checks that
the daemon serves the board from `tickets_dir`, after applying the first nonblank
override from `KONTORA_TICKETS_DIR` or `TICKETS_DIR`, in that order. The command
never falls back to saved YAML values.

| Key | Running value |
|-----|---------------|
| `max_concurrent_agents` | Worker limit, not a count of active runs. |
| `auto_pick_up` | Whether eligible queued tickets can start automatically. |
| `assistant.autonomy` | Fallback permission mode for new ordinary chats, not the open chat's mode. |
| `assistant.stream` | Whether new turns request streaming, not whether a reply streamed. |

The assistant settings require a configured chat agent. If the key is unknown,
the value is unavailable, or the request fails, the command exits nonzero and
prints no value.

`kontora config edit` opens the config in `$EDITOR`. Use it to change a web
token file reference, which is read-only in guided Settings. In local mode, the
editor saves directly to disk. The daemon validates the saved config on reload
or startup. In remote mode, the CLI validates the draft before upload. This
checks the token file path's form without opening the file. The command is
interactive and classified as a change. Do not run it from an agent.

## kontora skills

`kontora skills list` — print the reference topics, one line each.
`kontora skills list TOPIC` — print that topic's section headings.
`kontora skills show TOPIC` — print the whole topic as markdown.
`kontora skills show TOPIC SECTION` — print one section.

SECTION matches a heading exactly first, then as a unique case-insensitive
substring, so `kontora skills show cli "kontora new"` prints `## kontora new`.
An ambiguous match prints the candidates and exits 1; so does an unknown topic.
A bare `new` is ambiguous because it also matches `kontora automation new`.

Reads neither config nor ticket store, so it works in remote mode and before
`kontora setup`.

## kontora fmt

`kontora fmt` — read Claude stream-json on stdin and print it as readable text.
Takes no flags and talks to nothing.

## kontora completion

`kontora completion <bash|fish|zsh>` prints a script that suggests commands,
flags, and ticket IDs. Kontora reads ticket records from the selected local
store or remote daemon. Suggestions include closed tickets. In local mode,
the last `--config` and `--tickets-dir` values select the store. In remote
mode, completion uses `KONTORA_URL` and `KONTORA_TOKEN` from the environment.
If you pass `--url` or `--token`, even with an empty value, completion skips
the ticket lookup.

## kontora version

`kontora version` — print the version.

## kontora help

`kontora help` prints the command list. Use `kontora help COMMAND [SUBCOMMAND]` without a board connection. `kontora <verb> -h` prints that verb's
synopsis, description, flags and section name in this topic, and exits without
doing anything. Put `-h` right after the verb: `kontora note kon-1 -h` fails
because `-h` comes after the ticket ID. Use `kontora note -h`, without a ticket
ID.

## Compatibility

- Supervised results and local delivery: Upgrade the CLI and daemon together. Before enabling local commits
  without per-commit approval, check that the prompt each supervised Pi or Claude run receives contains the
  local-delivery rules in Epic supervision. Do not restart live epics or migrate ticket state during the upgrade.
- Command conditions: Older versions reject `command` on `condition` nodes.
  Upgrade the daemon and every CLI that reads the config before adding them.
- Durable waits: See `kontora skills show pipelines Compatibility` for result v3 and graph-state v2.
- Notification defaults and Off: See `kontora skills show config Compatibility`.
- Epic activation: See `kontora skills show tickets Compatibility`.
