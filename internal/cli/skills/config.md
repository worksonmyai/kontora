# Configuration

One YAML file. Unknown fields are rejected, so a typo fails to load rather than
being ignored. In local mode, `kontora config` reads the saved configuration,
applies defaults, masks literal `web.token` values, and shows file references
without resolving them. In remote mode it lists the daemon's pipelines, agents
and custom statuses.

`--config` selects the file explicitly. Otherwise Kontora uses `$KONTORA_CONFIG`,
then an existing `./.kontora/config.yaml`, then `$XDG_CONFIG_HOME/kontora/config.yaml`
(or `~/.config/kontora/config.yaml` when `XDG_CONFIG_HOME` is unset).
Kontora reads one file, without merging.

This topic names every top-level field. Nested blocks, such as `hooks` and
`web`, have their own sections.
Use `kontora config get KEY` to read a supported setting from the running daemon.
See `kontora skills show cli "kontora config"` for the supported keys.
For setup and examples, see the [Configuration reference](https://worksonmyai.github.io/kontora/configuration/).

## Top-level fields

| Field | Default | Description |
|-------|---------|-------------|
| `tickets_dir` | `~/.kontora/tickets` | Where the ticket markdown files live. |
| `worktrees_dir` | `~/.kontora/worktrees` | Where git worktrees are created. |
| `logs_dir` | `~/.kontora/logs` | Where agent logs, assistant chats and plugin logs are stored. |
| `attachments_dir` | `~/.kontora/attachments` | Storage for file inputs. Requires a restart. |
| `plugins_dir` | `~/.kontora/plugins` | Base for relative plugin paths, installed packages and local state. Requires a restart. |
| `plugins` | none | Named Lua scripts or packages. See Plugins. |
| `pocket_id` | none | Private Pocket ID YAML path, absolute or relative to the selected config directory. Enables native sign-in at startup. |
| `remote_servers` | `[]` | Other boards whose primary tickets this board can display and control. See Remote boards. |
| `remote_access` | unset | This board's ID and the clients allowed to control its primary tickets. See Remote boards. |
| `branch_prefix` | `kontora` | Prefix of a ticket's work branch. A project can override it. |
| `branch_naming` | `mode: slug` | How a ticket with an empty `branch` is named. `off` uses `<prefix>/<id>`. |
| `default_agent` | inferred | Agent for tickets with no pipeline. Defaults to `claude` when an agent has that name, otherwise the only agent. |
| `default_pipeline` | — | Pipeline fallback after applicable project defaults. Must name a configured pipeline. |
| `min_free_disk_mib` | `2048` | Before claiming a ticket, check free MiB on the ticket, log and worktree volumes. Low space or a read error delays launch. Retry after 5 seconds, doubling to 1 minute. Zero disables the check. Negative values are invalid. |
| `max_concurrent_agents` | `3` | Maximum worker runs at once, excluding epic supervisors. Zero or omission uses `3`; negative values are rejected. Reloads live without stopping running workers. |
| `max_concurrent_epic_supervisors` | `4` | Maximum epic supervisors in a separate pool. Zero or omission uses `4`; negative values are rejected. Reloads live without stopping running supervisors. |
| `auto_pick_up` | `true` | Automatically claim eligible `todo` tickets. Reloads live. Disabling it does not stop explicit runs, pipeline continuations, recovery, or scheduled automations. |
| `instance_name` | hostname | Identifies this daemon in the web board and when several daemons share a synced `tickets_dir`. Written to `claimed_by`. |
| `instance_color` | based on `instance_name` | Color for the browser tab and desktop header: `indigo`, `cyan`, `amber`, `green`, `rose`, or `mauve`. |
| `tmux_session` | `kontora` | The tmux session agent windows go in. |
| `statuses` | — | Extra statuses for parking or a step's `running_status`. |
| `environment` | — | Environment variables set for every agent process. |
| `secondary_tickets_dirs` | none | Extra ticket folders. Each entry is a path string or a mapping with `path` and optional `name` and `color` strings. |
| `author` | the OS user | Name a person's notes are signed with. An agent's notes use `$KONTORA_AGENT`. |
| `editor` | `$EDITOR`, then `vi` | Editor for `kontora edit` and `kontora config edit`. |
| `pager` | none | Pager for `view`, `logs` and `activity` on a terminal. `$KONTORA_PAGER`, `$TICKET_PAGER` and `$PAGER` win over it. |
| `system_prompt`, `resume_prompt`, `annotation_prompt` | built-in | Prompt overrides. See Prompts and summaries. |
| `summary_model`, `summary_effort` | none | Model and effort of the ticket summary pass. See Prompts and summaries. |
| `summary_prompt` | built-in | Instructions for the ticket summary pass. Graph pipelines can override it. |
| `hooks` | none | Shell commands at worktree, stage, and ticket events. See hooks. |
| `automations` | none | Scheduled agent runs without tickets. See automations. |
| `bots` | none | Named specialists with their own chats and learned notes. See bots. |
| `templates` | none | Named starting points for new tickets. See Ticket templates. |
| `agents`, `stages`, `pipelines`, `projects` | none | See their sections. |
| `notifications`, `web`, `assistant`, `plannotator`, `metrics` | see section | See their sections. |

For `tickets_dir`, precedence is `--tickets-dir`, then `$KONTORA_TICKETS_DIR`,
then `$TICKETS_DIR`, then the config.

All paths take `~`, expanded at runtime rather than at load.

Epic supervisors can add four agent processes beyond the default three workers.
A supervisor waiting for children does not occupy a worker slot. The queue
chooses the oldest eligible ticket whose pool has capacity. Unconfirmed
termination retains the reservation in the pool that started the process.
Creation leaves epics passive. Activate explicitly with `kontora run EPIC_ID`
or init with `--status todo`. The epic and children must share one Git repository.
See `kontora skills show config Compatibility` before activating epics.

## Remote boards

- On the client board, add a `remote_servers` entry with `name`, `url` and
  `token_file`. Set `id` if the display name differs from the owner's `remote_access.id`.
  Use an HTTPS origin without a trailing slash. The default `transport: https`
  also allows HTTP on loopback.
- For HTTP over Tailscale, set `transport: tailnet-http` on both the server entry
  and the owner's matching client entry. Use `http://` with a Tailscale IP, not
  a hostname. The owner must listen on its Tailscale IP and cannot use native
  Pocket ID. Kontora checks the destination and source IP ranges, not the tunnel.
- On the ticket owner, set `remote_access.id` and list each client under
  `remote_access.clients` with `name` and `token_file`. The two files for one
  direction must contain the same token. Use absolute or `~/` paths. Never
  reuse a web token or the token for the reverse direction.
- Client boards can move idle tickets in either direction by default. Upgrade both
  machines before moving tickets. Set `ticket_transfer: off` on the server's client
  entry to disable moves. Do not also list the other board as a secondary folder.
- Grant access only to trusted boards. Their operators can start agents and use
  writable terminals even with `plugin_access: off` (the default). Set `plugin_access`
  on the owner's client entry to `views` or `commands` for additional plugin access.

Edit these fields on disk and restart the affected daemons. Then run
`kontora doctor` on the client board to test each server connection. See
[Remote setup](https://worksonmyai.github.io/kontora/remote/#use-one-board-for-several-servers).

## agents

Map of agent name to the binary that runs it. Any CLI that takes a prompt can
be an agent; the rendered prompt is appended as the last argument.

```yaml
agents:
  claude:
    binary: claude
    args: ["--dangerously-skip-permissions", "--model", "sonnet"]
```

| Field | Description |
|-------|-------------|
| `binary` | Executable name or path. Required. |
| `args` | Arguments before the prompt. |
| `environment` | Variables for this agent only, merged over the top-level map. |
| `effort` | Reasoning effort every invocation starts from. Only `claude` and `pi` take a flag for it. |
| `failure_patterns` | Regexes checked against assistant text in Claude and Pi sessions. Matches cannot span separate session records or cross a tool call. Kontora ignores tool output. For agents without sessions, Kontora checks the raw attempt output. The display-log limit does not affect either check. A match pauses the ticket even on a clean exit. `[]` disables pattern matching, but structured Claude and Pi session checks remain active. |
| `resume` | `false` makes every stage start a new conversation, even after a restart interrupted one. |
| `checkpoint_compaction_tokens` | Positive turns on phase-boundary compaction for `pi` and `claude`. |

An agent name is what a pipeline step, a ticket's `agent` field and
`assistant.agent` all refer to.

Kontora resolves `binary` as an executable and passes `args` literally.
Shell functions and aliases do not apply. Configure wrappers explicitly in
`binary` and `args`.

Pi requires terminal UI mode in tmux for graph nodes, epic supervisors and supervised children.
Kontora rejects `--print`, `-p`, `--mode json` and `--mode rpc` at launch.

An agent without `failure_patterns` uses these defaults. They match provider
and agent error output, not source code or prose. A list you set replaces them,
so copy the defaults you want to keep.

```
(?im)^\s*API Error:
(?i)Please run /login
(?i)usage limit reached
(?i)You've hit your (usage )?limit
(?i)Prompt is too long
(?i)insufficient_quota
(?i)exceeded your current quota
(?i)Rate limit reached for
```

## stages and pipelines

`stages:` maps a stage name to its prompt template, timeout, model and effort.
A graph stage can also select up to eight read-only `plugin_tools` from API 2
packages. Each graph agent node using it needs matching `bindings`, a Pi agent
and a web listener reachable over loopback. Legacy steps and `rework` cannot use
these tools. See `kontora skills show pipelines Stages`.

`pipelines:` maps each name to either a legacy ordered step list or a version 2
workflow graph. Legacy steps name a stage, agent and success/failure policies.
A legacy step's `max_retries` defaults to `0` when omitted.
With `on_failure: retry` and no retry budget, the first failure pauses the ticket.

Graphs declare `version: 2`, `entry`, `nodes`, and `edges`. Each edge uses
`from: {node: NODE_ID, port: PORT}` and `to: NODE_ID`. Node types are `agent`,
`check`, `condition`, `loop`, `wait`, `action`, and `end`. See
`kontora skills show pipelines 'Workflow graphs'` for the fields of each type.
Execution is sequential and follows edges, never the YAML node list order.
Distinct agent nodes can share one stage template. Each required port needs
exactly one edge. Agent nodes require `complete`; `failed` and `blocked` are
optional. Check nodes require `pass`; `fail` is optional. If an ordinary failure
has no `failed` or `fail` edge, the visit pauses. Retry can run it again.
Every cycle must cross `loop.repeat` and include
an executable. A loop's positive `max` limits its repeat transitions for the
whole execution. Graph aliases, merge keys and unknown fields are refused.

A condition takes exactly one of `when` or `command`. A `when` condition on
`verdict` or `exit_code` reads only the latest executable result on the current path. A missing, stale, or
incompatible result pauses execution. `verdict` requires a successful agent result
with a declared verdict. `exit_code` requires a check result and integer comparison values.

In each `when`, give exactly one of `equals`, `not_equals`, or `in` a non-null
value. For result comparisons, `null` counts as omitted. Ticket field comparisons
reject `null`. Use nonblank strings for `verdict`
comparisons. For `not_equals` and `in`, those strings cannot contain NUL characters.
An `in` list must be nonempty and cannot contain duplicates.

Select optional plugin fields next to `entry` with, for example,
`ticket_fields: {urgency: triage/priority}`. Compare the saved value with
`when: {field: ticket_fields.urgency, equals: urgent}`. Absence never matches,
even with `not_equals`. Use `.TicketFields.urgency` as untrusted prompt data.
Retry and daemon restarts keep the execution snapshot; `workflow-restart`
captures current values. See `kontora skills show pipelines 'Workflow graphs'`.

A command condition takes a nonblank shell command and an optional positive
`timeout` (default `1m`). A fresh execution cannot reach a command condition
before running an agent, check or action. Before the first executable, validation
follows only a loop's `repeat` edge. A command condition is a control node.
It does not satisfy the executable requirement for cycles. Exit `0` takes
`"true"`, exit `1` takes `"false"`, and other exits, timeouts, or runner errors
pause. The command must not change anything.
See `kontora skills show pipelines 'Command conditions'` for permissions and recovery.

See `kontora skills show pipelines 'Workflow graphs'` for complete YAML and
node fields. Do not use a legacy stage-list editor to author graphs. To adopt a
graph without changing existing assignments, see `kontora skills show pipelines 'Migrate a pipeline safely'`.

Graph agents require invocation-bound version 2 results by default, or version 3
with `wake`. An agent node with `verdicts` requires one declared verdict for a
complete result. An agent node without `verdicts` or `wake` can opt into
`completion: exit_code`. Children of activated epics cannot use that mode.
The fallback applies only to a live run with a confirmed normal stop, successful
safety checks, no observed report, and no observed pending question. An invalid or
unreadable report prevents fallback, as does a previously observed report that
has disappeared. With the fallback, exit `0` takes `complete`. A normal nonzero
exit takes `failed` if configured or pauses the visit. After runner checks pass,
a valid `blocked` result takes its edge if configured or pauses the same visit.

The ticket's `stage` is a node ID. The daemon stores the execution, revision,
fingerprint, visits and loop counts in `graph_state`.
After a definition change, the next pickup continues at the saved node. It
pauses if the new graph cannot hold the saved node, loop counts or last result,
or if the execution has a saved wait or frozen action inputs.
`retry` preserves executable identity and loop counts and is refused at `end`.
At a paused command condition, `retry` preserves producer evidence and reruns
only the command. For stopped graph tickets, `skip` and `set-stage` require the
owning daemon. Use `kontora view --json TICKET_ID` to inspect nodes and the saved cursor.

`kontora workflow-restart ID` requires the daemon. It creates a new execution at
entry with fresh visit and loop counters. It retains history and the worktree.
The daemon handles cleanup for Retry and Restart. If it cannot confirm the prior
work stopped, it reports the blocker and refuses replacement. Offline retry
cannot clear interrupted executions. Use the dashboard or a daemon-backed CLI retry.
Graph annotations and Plannotator rework are deferred and refused.

See `kontora skills show config Compatibility` before enabling graphs or adding
command conditions, `not_equals`, or `in`.

## Durable waits

Agent nodes in version 2 graphs opt in with `wake: {max: 12, check_timeout: 60s}`.
`wake.max` is required and positive; it bounds wakes within one executable visit, not polls.
Omitted or zero `check_timeout` uses `60s`; negative values are invalid.

Declared nodes use `type: wait`, `mode: human` or `deployment`, and optional `timeout`.
Deployment requires `environment`; human waits cannot set it.
Human and deployment waits need a `released` edge. A positive timeout also requires
a `timeout` edge. Omitted or zero timeout has no deadline or timeout edge. Negative
timeouts are invalid. Durations use Go units: `168h`, not `7d`.
For plugin waits, see `kontora skills show pipelines 'Plugin waits'`.

Use `{{ with .Wake }}` … `{{ end }}` to read `.Reason`, `.Output`, `.Count`, `.Next`, and `.WaitID`.
`.Receipt` is optional and is absent on timer and probe wakes. Guard receipt fields separately
inside the `.Wake` block: `{{ with .Receipt }}{{ .ID }}{{ end }}`.
Kontora appends the wake handoff automatically.
Context stays frozen for the continuation and its retries, not unrelated later nodes.
`{{ fileOptional "RESULTS.md" }}` returns empty text only for an absent file;
other read errors fail rendering, as with `file`.

See `kontora skills show pipelines 'Durable waits'` for wait behavior, recovery and storage.
For shared boards, see `kontora skills show config Compatibility`.

## Ticket templates

`templates:` maps a template ID to `name`, `pipeline`, `title`, `body`, and
optional `description` and `inputs`. The web UI lists templates in New ticket
and the command palette, and `kontora template list` prints them. Edit them in
`config.yaml`.

A workflow can declare `inputs:` and `pushes:`. Put a legacy workflow's step
list under `stages:` to add either field. An input has an `id`, `label`, `type`
and optional `required` and `placeholder`. Types are `text`, `textarea`
(multiline, not allowed in a title), `choice` (needs `options`), `boolean`
(stores `true` or `false`), `url` (syntax check only), `ticket` (an exact ID
on the board, no relation), `file` (uploaded on creation, stored under
`attachments_dir`, a verified copy per run at `.Ticket.Inputs.ID.Path`, never
unpacked or run; cannot be edited later or claimed from another board),
`github_pr` (add `mode: reference` for a pull request the workflow reads
about: forks and merged PRs are allowed, it never selects the checkout, and it
is rechecked against GitHub before each stage) and `git_branch`. A workflow can declare
at most one `github_pr` or `git_branch` input. A template can add every type
except those two. `pushes: true` warns before a ticket is queued.

`group:` lists the template under a heading. `projects:` (project keys)
limits it to tickets whose resolved path is in one of those projects; the
daemon checks after any PR or branch lookup. `defaults:` fills inputs a new
ticket omits (strings, or true/false for a boolean). Settings > templates edits
each template as YAML.

`sources:` (`ticket`, `commit`, `pull_request`) offers a template as a
follow-up in ticket details. `modes:` is `linked` (default: an Open draft with
`follow_up` and a link to the source) and/or `in_place` (one agent in the
source ticket's checkout; only from Human review or Done with a clean, idle
recorded checkout; no `github_pr`, `git_branch` or `file` inputs). An in-place
action sets `action_run` on the ticket, which blocks retry, moves, review,
archive, deletion and cleanup until it ends, also for offline CLI commands.

For pull request lookups, set `github_repo: owner/repo` unless the project key already names that repository.
The project path must be a checkout of that repository, with the same fetch
and push destination at `origin`. Sign in to `gh` on the daemon host.

See the [example config](https://worksonmyai.github.io/kontora/configuration/#ticket-templates).

## projects

Map of project name to a repository and the defaults its tickets get.

```yaml
projects:
  kontora:
    path: ~/projects/kontora
    pipeline: default
    epic_child_pipeline: default
    agent: claude
```

| Field | Description |
|-------|-------------|
| `path` | Repository directory. Required. |
| `github_repo` | GitHub `owner/repo` for pull request lookups. Defaults to the project key if it has this format. Repository names must be unique across projects, ignoring case. |
| `review_evidence` | Save optional review reports and PNGs from new agent runs. Defaults to `false`. Does not require `github_repo`. |
| `pipeline` | Ordinary pipeline default at creation or initialization for this path. |
| `epic_child_pipeline` | Pipeline default for ordinary children of any actual epic, passive or agent. Required for epic activation, Run, and Retry. If unset, ordinary child creation and initialization fall back to `pipeline`. |
| `agent` | Default agent for the same. |
| `prefix` | Pin the ticket id prefix instead of deriving it from the directory name. |
| `branch_prefix`, `branch_naming` | Override the top-level branch settings. |
| `hooks` | Lifecycle hooks scoped to this project. |
| `notify` | Optional status default before global `notifications.default_statuses`. `[]` means Off. |
| `notify_channels` | Channel override before `notifications.default`; `[none]` silences delivery. |

Anyone with board access can read saved evidence. Disabling `review_evidence`
stops collection and report plugin views. It does not erase history or revoke
file access. See `kontora skills show pipelines 'Review evidence'` for capture rules.

The name is what `--project` on `ls`, `search`, `archive` and `stats` matches.
Two projects may not resolve to the same directory. Matching is lexical after
`~` expansion and cleaning; linked worktrees and symlinks do not gain a match.

Set `epic_child_pipeline` to a pipeline that commits locally without publishing.
Activation and the epic's Run and Retry paths retarget `open` or `todo` children
with no recorded run activity or pending annotation. Other children keep their
pipelines. Local Move and Plannotator rework do not retarget children. See
`kontora skills show tickets Epics` for stage resets and
`kontora skills show pipelines "Default selection"` for pipeline precedence.

A project's `agent` becomes a ticket-level override for every pipeline step except
artifact nodes with `agent_source`. Leave it unset to keep each step's configured agent.
Set `artifact_agent` to a configured agent name for nodes with `agent_source: project`.
Without that setting or a matching project, those workflows cannot start.

Project `pipeline` and `epic_child_pipeline` must name configured pipelines; neither accepts
`none`. No pipeline or agent may be named `none`.

Browser inheritance omits `pipeline`; standalone sends `none`. The backend resolves
current defaults at submission, independently of the preview snapshot.
See `kontora skills show config Compatibility` before adding `epic_child_pipeline`.

## hooks

Hooks run shell commands at events in a ticket's life. Use a hook to copy a
gitignored file, such as `.env`, into a fresh worktree before the agent starts.

```yaml
hooks:
  worktree_created:
    - name: copy env file
      run: cp "$KONTORA_REPO_PATH/.env" .env
      timeout: 30s
projects:
  myrepo:
    path: ~/projects/myrepo
    hooks:
      stage_start:
        - run: make deps
          on_failure: warn
```

| Event | When it runs |
|-------|--------------|
| `worktree_created` | After the daemon creates a worktree, before the agent starts. It does not run for a worktree that a stage reuses, unless an earlier hook failure left that worktree half prepared. |
| `stage_start` | Before a stage agent, graph check, or graph action starts. An agent resume after daemon restart can run the hook again. |
| `stage_end` | When the daemon finalizes a stage agent, graph check, or graph action, before the pipeline chooses the next step. |
| `ticket_created` | When the daemon first sees a new ticket. |
| `status_changed` | When the daemon sees a new status on a ticket, including from a file edit. |
| `worktree_removed` | After the daemon successfully removes a ticket's worktree. |

For graph checks and actions, `stage_end` runs on normal finalization, including
ordinary failures. It does not run during interruption recovery, including after
a timeout.

The last three events run in the background. Startup scan and recovery do not
run these hooks. The daemon drops new hook events when 64 are pending and does
not replay pending events on restart. These hooks do not affect workflow
fingerprints.

| Field | Default | Description |
|-------|---------|-------------|
| `run` | required | Command line for `/bin/sh -c`. |
| `name` | `<event>[<index>]` | Label in the logs and in a recorded failure. |
| `timeout` | `5m` | The command stops after this long. |
| `on_failure` | `warn` for `stage_end` and background hooks, `pause` otherwise | `pause` pauses the ticket and skips the rest of the event's hooks. `warn` logs the failure and continues. Background hooks accept only `warn`. |

Top-level hooks run first, then the hooks of the project that matches the
ticket's path. Hooks in one list run in order, one at a time. An annotation run
fires no stage hooks. Background hooks run in the ticket's repository, or in
`tickets_dir` if the ticket has no repository path. Other hooks run in the worktree.

Every hook gets the daemon's environment plus `KONTORA_EVENT`,
`KONTORA_TICKET_ID`, `KONTORA_TICKET_FILE`, `KONTORA_WORKTREE`,
`KONTORA_REPO_PATH`, `KONTORA_BRANCH`, `KONTORA_STAGE`, `KONTORA_AGENT`,
`KONTORA_PROJECT` and `KONTORA_RUN_OUTCOME`. `status_changed` gets the old and
new statuses in `KONTORA_FROM_STATUS` and `KONTORA_TO_STATUS`. `ticket_created`
sets `KONTORA_TO_STATUS` to the initial status. `worktree_removed` sets
`KONTORA_WORKTREE` to the removed path. `stage_end` also gets
`KONTORA_EXIT_CODE`, the runner's exit status. An automation hook also gets
`KONTORA_AUTOMATION_ID` and `KONTORA_RUN_NUMBER`. Its ticket variables are
empty. The top-level `environment:` map does not apply to hooks. `run` is not a
template.

When a `stage_end` hook fails under `pause`, Kontora records the stage's
history and next stage as the pipeline decided, then sets the status to
`paused`. Hook output goes to
`<logs_dir>/<ticket-id>/hooks/hooks.log`, not to the stage log, so it cannot
match an agent's `failure_patterns`. A hook runs with the same trust as an
agent binary: anyone who can edit the config can run commands as you.

## bots

The **Bots** page uses this profile map. It works without the ordinary Assistant.
A bot turn requires a running web listener with a token from `web.token` or `KONTORA_WEB_TOKEN`.

```yaml
bots:
  scout:
    name: Scout
    agent: pi
    project: app
    brief: Review the queue and suggest what to work on next.
```

The key is permanent. Use a lowercase letter first, then lowercase letters,
digits, or hyphens, up to 63 characters. `agent` is a configured Claude or Pi
agent. `project`, when set, is the default project for new tickets created
through bot tools. `brief` is separate from the bot's learned notes. Detach all
automations before deleting a bot. A deleted ID cannot be reused.

## automations

An automation runs an agent with a saved prompt and repository. It can start on
a schedule, on an event, or on request, even with `auto_pick_up: false`. It
creates no ticket and uses no pipeline, but it shares agent capacity with
tickets. The CLI, dashboard and API edit this block through the daemon. See
`kontora skills show cli 'kontora automation'`.

```yaml
automations:
  morning-report:
    name: Morning repository report
    prompt: |
      Inspect recent changes in {{ .Automation.Path }}.
      Write a report for run {{ .Run.Number }}.
      {{ if .LastRun.Number }}Previous result: {{ .LastRun.Result }}{{ end }}
    path: ~/projects/app
    agent: claude
    schedule: "0 9 * * 1-5"
    timezone: Europe/Berlin
    workspace: worktree
    overlap: skip
    timeout: 30m
    enabled: false
```

The key is lowercase kebab-case. Kontora also assigns an ID: `aut-` plus 32
lowercase hexadecimal characters. `name`, `prompt` and `path` are required.
Set `schedule`, at least one `on` trigger, or both. `agent` defaults to
`default_agent`. `enabled` controls schedules and event triggers and defaults
to `false`. Direct run requests still work when disabled.

`bot_id` attaches a profile without changing the automation's agent, prompt,
repository, or schedule. Runs use the profile brief and learned notes from
admission. `unattended: true` allows supported board writes through bot tools.
It defaults to false and requires `bot_id`. A duplicate starts without a grant.

`on` is a list of lifecycle event triggers. Set `event` to `ticket_created`,
`status_changed`, or `worktree_removed`. Use `project` to match a configured
project. Use `from` and `to` to filter `status_changed` by status. Both take
a list, even for one status:
`on: [{event: status_changed, project: app, to: [cancelled]}]`.

A run started by an event has `.Run.Trigger` set to `event`. `.Run.Input`
holds the event: `id`, `kind`, `ticket_id`, `title`, `from`, `to`, `project`,
`repo_path`, `pipeline`, `stage`, `branch`, `worktree`, `at` and `via_plugin`.
For example, `{{ .Run.Input.ticket_id }}` is the ticket ID.
`{{ .Run.InputJSON }}` is the same event as JSON text.

`schedule` is numeric five-field cron, such as `0 9 * * 1-5`, or a whole-minute
interval, such as `90m` or `2h`. Seconds, named fields and descriptors such as
`@daily` are invalid. `timezone` takes an IANA name and defaults to `UTC`;
`Local` is invalid. A slot that the daemon reaches more than one minute late is
recorded as skipped, and missed slots are not replayed. A run accepted at its
slot can still wait for agent capacity.

| `overlap` | What happens to a new request while a run is unfinished |
|-----------|---------------------------------------------------------|
| `skip` (default) | It is recorded as skipped. |
| `queue` | It waits as the one pending run. Further requests are skipped. |
| `replace` | The current run stops, and the newest request runs. |

`workspace: worktree` (default) creates a fresh worktree on branch
`auto/<key>-<n>`. Kontora removes it after the run if it has no commits or
changes. `workspace: repo` runs in the repository checkout, and the changes stay
there.

The prompt is a Go template with three contexts:

| Context | Fields |
|---------|--------|
| `.Automation` | `ID`, `Key`, `Name`, `Path`, `Agent`, `Model`, `Schedule`, `Timezone`, `Workspace`, `Overlap`, `Timeout`, `Enabled` |
| `.Run` | `Number`, `InvocationID`, `Branch`, `Date`, `Trigger`, `ScheduledFor`, `AcceptedAt`, `StartedAt`, `CompletedAt`, `Outcome`, `Result`, `ExitCode`, `Cost`, `Input`, `InputJSON` |
| `.LastRun` | The same fields for the previous executed run. Zero values before the first run. |

`{{ file "NAME" }}` and `{{ fileOptional "NAME" }}` read from the run's working
directory. Ticket fields are not available.

The agent must publish a result with
`kontora result --input-file /absolute/path/result.json AUTOMATION_ID`. A zero
exit without a result is a failed run. So are a `blocked` result, a nonzero
exit and a timeout. A prompt does not limit what the agent can do, so configure
the agent's own permissions for unattended runs.

## Plugins

To enable the bundled Slack plugin:

```yaml
plugins:
  slack: {}
```

Omit both `path` and `package` for the bundled `slack` or `github` script.
Use `path` for unversioned or API 1 scripts and `package` for API 2. For
example, if `dev/flags` is a package that reads and writes its own state:

```yaml
plugins_dir: ~/.kontora/plugins
plugins:
  my-ci:
    path: my-ci.lua
  flags:
    package: dev/flags
    grants: [state.read, state.write]
```

Relative paths need an absolute `plugins_dir` after `~/` expansion. `package`
selects a single script, a directory with `plugin.lua`, or `packages/<sha256>`
from an offline install. A key such as `flags` qualifies commands, views,
channels and modes. Never combine `package` and `path`.

Only packages accept `grants`. Start with none. Allow only the permissions
that the package requests and the operator approves. Match strings exactly:
`http:https://ci.example.org` permits one origin, not redirects or subdomains.
`credential:CI_TOKEN` and `env:CI_TOKEN` are different grants. `exec:*` gives
full host trust. See [Plugin grants](https://worksonmyai.github.io/kontora/configuration/#plugin-grants).
Workers isolate failures, not hostile code. Legacy scripts run inside the daemon.

For `provider.http:ci`, set `providers.http.ci` on the package instead of adding a grant:
`{origin: https://ci.example.org, methods: [GET], credential: CI_TOKEN}`.
The parent attaches the bearer token. For `provider.exec:checks`, set
`providers.exec.checks` with `binary`, allowed `args` lists and fixed `env`.
Replacing a binding changes the package identity. Finish workflows that use
that package's result bindings before replacing it.

For Release Center, configure `plugins.releases.package` with the installed `packages/<sha256>` path.
Set `grants: [tickets.read, jobs.run]`. Bind `providers.http.readiness` to a test origin with `methods: [GET]`.
A job can repeat a step after a crash. Use a provider that allows only repeatable `GET` or `HEAD` reads.
A mixed read/write binding blocks jobs. Finish or cancel jobs before changing the instance.

`app.yaml` belongs in the package. Do not add it as a config key. Use `plugin app` offline to review
and copy definitions into ordinary YAML. See `kontora skills show plugins 'Manage installed packages'`.

Put each use's settings in its own `with`: plugin, channel, action or wait.
Set required fields even when they have defaults. For a credential, supply the
name, never its value. Web Settings uses the applied API 2 declarations. On a
save conflict, read the newer file and reapply edits. If the file was saved but
reload failed, fix it before restarting. The raw YAML is not redacted.

The daemon reloads on config, script or module edits. Use `kontora plugin reload NAME`
only for a plugin the daemon already knows. An invalid edit leaves the previous
config and runtimes in place. Check `kontora plugin list` and `kontora doctor`.
Script logs normally go to
`<logs_dir>/plugins/<name>.log`.

For `slack/message`, configure the bot token with `secret_env` or `secret_file`
and set `with: {channel: C0123ABCD, thread: true}`. `thread` defaults to `true`.
For `github/checks`, see `kontora skills show pipelines 'Plugin waits'`.
For new API 2 code, see `kontora skills show plugins 'Build an API 2 package'`.
For a complete action, fixture and graph, run `kontora skills show plugins 'Test a workflow action'`.

## notifications

Status defaults and delivery routes are separate:

```yaml
notifications:
  default_statuses: [paused, human_review, waiting] # Optional; initially unset.
```

Status selection uses the first applicable list, without merging:

1. Explicit request.
2. Saved ticket `notify`.
3. Project `notify`.
4. Global `notifications.default_statuses`.
5. No subscription.

An empty status list means persistent Off. Missing, null, or blank ticket statuses
are unset. Project and global defaults accept known statuses and `waiting`, never
`none`, even as a custom status. Config export preserves missing versus empty lists.

Defaults apply at ordinary creation and explicit initialization/starts, including
unset older/imported tickets. Starts include run, retry, move to `todo`, advancing
skip, workflow restart, and reviewer-requested rework or annotation runs.
Initialization uses the final path. Epic creation skips defaults; activation
applies them only to the supervisor, not its children.
Startup, imports, reloads, automatic pickup, stage progression, and wakes do not add subscriptions.
Saved choices survive default changes.

Settings edits global statuses with shared presets or custom lists and reloads live.
Start dialogs preselect saved choices or effective defaults. Untouched forms follow
path/config changes and omit `notify`; saved or edited choices submit explicit arrays.
Start dialogs require loaded config and a route, explicit silence, or Off.
Channel-only edits keep unset statuses unset.
There is no dashboard reset-to-default action. Remove stored `notify` manually to restore default eligibility.

`notify: []` stays Off across starts and returns `[]` through the ticket API.
See `kontora skills show config Compatibility` before rolling out notification defaults or persistent Off
on a shared board, or to restore a deleted Off choice.

Routes still use ticket `notify_channels`, project `notify_channels`, then
`notifications.default`. `notify_channels: []` removes an override; `[none]` silences it.
`enabled` controls delivery; `all_changes` includes command/API/dashboard/file status changes.
Neither switch changes status defaults. Defaults validate without channels, but delivery needs a route.
`waiting` covers only live Pi questions, not Claude questions or durable workflow wakes.
Channels are in `kontora skills show config 'Notification channels'`.

## Notification channels

A channel is a named delivery target under `notifications.channels`. Ticket and
project `notify_channels` and `notifications.default` refer to these names.

```yaml
notifications:
  channels:
    tg:
      type: telegram
      secret_env: KONTORA_TELEGRAM_TOKEN
      chat_id: "123456789"
    mm:
      type: mattermost
      secret_file: ~/.config/kontora/mattermost-webhook
    ops:
      type: webhook
      url: https://ops.example.com/kontora
      headers:
        X-Team: platform
  default: [tg]
```

| Field | Applies to | Description |
|-------|-----------|-------------|
| `type` | all | `telegram`, `mattermost`, `webhook`, or a configured `<plugin-key>/<type>`. |
| `secret_env` | all | Environment variable that holds the credential. |
| `secret_file` | all | File that holds the credential. Set at most one of `secret_env` and `secret_file`. |
| `with` | plugin | Settings declared by the channel type. Omit only if the channel type has no required settings. Plugin channels accept only `type`, `secret_env`, `secret_file`, and `with`. |
| `chat_id` | telegram | Chat the bot posts to. Required. |
| `review` | telegram | `{allowed_user_ids: ["123456"], handler: PLUGIN/HANDLER}`. Send the Final Outcome with a **Done** button. `handler` is optional. |
| `channel` | mattermost | Overrides the channel of the incoming webhook. |
| `url` | webhook | `http` or `https` endpoint. Required. |
| `method` | webhook | `POST` (default), `PUT` or `PATCH`. |
| `headers` | webhook | Extra request headers. |

The credential is the bot token for `telegram`, the whole incoming-webhook URL
for `mattermost`, and an optional bearer token for `webhook`. The config cannot
hold a credential itself: `secret:` is rejected at load. `kontora doctor`
checks that each channel's credential resolves, without printing it.

With `review`, a `human_review` message waits up to 2 minutes and 10 seconds for
the Final Outcome. Only the listed numeric user IDs can press **Done**, and
`chat_id` must be numeric. Without a usable outcome, or if it is too long for one
message, there is no button. The button is refused after the ticket or channel
changes, after 24 hours, and after a daemon restart. Use a bot that no webhook or
other program reads: the daemon logs a conflict but does not remove the webhook.

`mattermost` posts `{"text": ...}`, plus `channel` when set. A Slack incoming
webhook accepts the same body, so use `type: mattermost` with the Slack webhook
URL in `secret_env` and no `channel`. The bundled `slack/message` plugin uses a
bot token and a channel ID instead.

`webhook` posts JSON with `ticket`, `to`, `at` and `text`, and also `from`,
`title`, `stage`, `branch`, `repo_path`, `project`, `summary`, `last_error` and
`question` when they are not empty. `text` is the message the chat channels
send. The URL is written in the config, so use `mattermost` or a plugin channel
when the URL itself is the secret.

| Field | Default | Description |
|-------|---------|-------------|
| `enabled` | `true` | `false` builds no channels. |
| `all_changes` | `false` | Also notify for status changes made by commands, the API, the dashboard and file edits. |
| `default` | `[]` | Channels used when neither the ticket nor its project names one. |
| `timeout` | `10s` | Limit for one delivery attempt. |
| `attempts` | `3` | Attempts per notification, from 1 to 10. |
| `backoff` | `1s` | Wait before the second attempt, doubled after each further attempt. |

Built-in channels retry transport errors, `429` and `5xx` responses, but not
other `4xx` responses. Plugin channels use the script's error classification and
can extend the retry delay. Notifications are not stored or replayed.

## statuses

```yaml
statuses: [needs_qa, blocked_on_design]
```

Extra statuses a ticket can be parked in, beyond `open`, `todo`,
`in_progress`, `paused`, `human_review`, `done`, `cancelled` and `archived`.
`next`, `retry`, `back`, `pause`, and the notification pseudo-status `waiting` are reserved.
A pipeline step's `on_success` or `on_failure` can name one, and
`kontora move ID STATUS` can put a ticket there. These actions park work and
never start an agent. A step can instead set `running_status` to a declared
custom name to run its agent in that column. Omission means `in_progress`;
other built-ins, legacy `closed` and reserved policy names are invalid.

The daemon claims from `todo`, then writes the actual custom status and a ticket
`running_status` snapshot together. An ordinary status assignment clears the
snapshot, including same-name parking. The active agent keeps its slot and branch
reservation. `timeout: 0s` disables only Kontora's stage timeout. The agent owns
polling in a legacy custom-active step. For daemon-managed probes without an idle
agent, use graph durable waits instead.

Active runs keep their captured status after reload. Removed declarations leave
only display-only fallback columns; they do not authorize new move destinations.
See `kontora skills show config Compatibility` before enabling `running_status`.

## Prompts and summaries

| Field | Default | Description |
|-------|---------|-------------|
| `system_prompt` | built-in brief | Added to the system prompt of every `claude` and `pi` stage agent. It replaces the built-in brief and is not a template. |
| `resume_prompt` | built-in | Sent instead of the stage prompt when a daemon restart interrupted the stage and the agent resumes its conversation. Same template fields as a stage prompt. |
| `annotation_prompt` | built-in | Prompt of the run that rewrites a ticket from Plannotator annotations. Same template fields as a stage prompt. |
| `summary_model` | none | Model of the pass that writes `final_summary`, resolved for the agent that ran the last stage. One value or a per-agent map, as for a stage `model`. |
| `summary_effort` | none | Reasoning effort of the same pass, in the same two forms. |
| `summary_prompt` | built-in | Replaces the pass's writing instructions. The ticket and run data stay delimited, and Kontora still requests summary text only. |

`summary_prompt` is plain text, accepts up to 4 KiB, and cannot contain `{{`.
Blank values count as unset. A graph pipeline's nonblank `summary_prompt`
overrides the top-level value. A successful terminal run with
`final_outcome: true` and summary text skips the pass.

## web

```yaml
web:
  enabled: true
  host: 127.0.0.1
  port: 8080
  token: ""
  allowed_hosts: []
```

The daemon's dashboard and HTTP API.

| Field | Default | Description |
|-------|---------|-------------|
| `enabled` | `true` | Start the dashboard and the HTTP API with the daemon. |
| `host` | `127.0.0.1` | Single bind address. Omit when using `listen_hosts`. |
| `listen_hosts` | unset | List of distinct IPv4 or IPv6 addresses, without brackets, ports, zones, or wildcards. |
| `port` | `8080` | Listen port shared by all addresses. |
| `token` | `""` | Daemon token as a literal string or file reference. In native Pocket ID mode, it grants loopback bearer access only. |
| `trust_loopback` | `false` | Let clients on this machine connect without the token. Requires a restart and cannot be used with native Pocket ID. |
| `allowed_hosts` | `[]` | Extra `Host` header values the server answers. |
| `bb_origin` | `""` | Exact loopback bb origin, including port, allowed to frame `/embed/bb`. Requires a restart and cannot be used with native Pocket ID. With a legacy shared token, every accepted host can serve `/embed/bb`; a remote daemon needs HTTPS. |
| `theme` | `system` | Dashboard theme: `system`, `light` or `dark`. |

In legacy shared-token mode, the daemon token protects `/api/*` and `/ws/*`.
Without a token in that mode most routes need no credentials. Plugin command
invocation, request lookup, job inspection and cancellation, diagnostics, delivery inspection, redelivery and resolution
still require authentication. With native Pocket ID, the HTTPS board requires
a browser session even if no token is set.

Local commands such as `run` and `changes` require `web.enabled`. The local
CLI and TUI connect to `web.port` over loopback. They use a nonempty literal
`web.token`, then `KONTORA_TOKEN`, then the web token file. If `web.host` is `0.0.0.0`, the CLI connects to `127.0.0.1`. If
`web.host` is `::`, the daemon listens on the IPv6 wildcard and the local CLI
connects to `::1`. With `web.listen_hosts`, the local CLI, TUI and Assistant
callbacks prefer the first loopback address in the list. Restart after changing
bind addresses. If an address fails to bind, the daemon serves the others and
retries the failed one in the background until it binds.

Before acting, the CLI reads `/api/config` and checks that the daemon serves
the same directory as the CLI's effective `tickets_dir`. A symlink to the same
directory counts as a match. The daemon keeps using the directory it resolved
at startup, even if the configured symlink points elsewhere later.

With native Pocket ID, configure a daemon token for CLI and TUI access. The
daemon accepts that bearer token only over a real loopback connection with a
loopback `Host`. The HTTPS board hostname does not accept a bearer token.

In legacy shared-token mode, use `--url` or `KONTORA_URL` if the daemon listens
only on a non-loopback address. This also applies on the daemon host. Supply
the token with `--token` or `KONTORA_TOKEN` if the daemon requires one.

With `trust_loopback`, a request needs no token if it comes from a loopback
address, uses a loopback `Host`, and has no forwarding header or other
credential. Every process on the machine can then use the board, start agents
and act on connected servers. Raw Settings also shows it a literal `web.token`,
so use a token file. Do not set it if a reverse proxy, a TCP tunnel or
a container on the machine can reach the daemon. Plugin operations that require
authentication still need the token. Bots cannot run with this setting.

### Web token file

```yaml
web:
  token: { file: /run/secrets/kontora-web-token }
```

The mapping must contain exactly one key, `file`, with a nonblank string path.
Use an absolute path or a path beginning with `~/`. The daemon resolves the
path on its host using the daemon user's home directory for `~/`. Keep the
file outside the checkout and restrict access to the daemon user and administrators.

The daemon trims `KONTORA_WEB_TOKEN` at startup. If nonblank, it overrides the
YAML token and the daemon skips the file read. The daemon also skips the read
if the listener is disabled. A selected file must be regular and at most 8 KiB.
Symlinks to regular files are allowed. After trimming surrounding whitespace, the
token must be nonempty and contain only printable ASCII characters without spaces.
If the daemon cannot read a valid token from the selected file, startup fails.

Config and draft validation check the path's form without opening the file.
Raw Settings shows saved YAML, including any literal still in it. It never
inserts the token resolved from a file reference or the service environment.
Guided Settings shows the reference as read-only. Use `kontora config edit`
to change it. To rotate the token, replace the file and restart the daemon.
A reload keeps the startup token.

## plannotator

```yaml
plannotator:
  binary: plannotator
  timeout: 30m
  reviews_dir: ~/.kontora/plannotator-reviews
```

`kontora review` opens the branch diff of a `human_review` ticket in
Plannotator. `kontora annotate` opens the markdown of an `open` ticket. The
daemon resolves `binary` on its own `PATH`. `timeout` is how long a session
can stay open before Kontora cancels it. Submitted review feedback moves the
ticket to the built-in
`rework` stage, whose prompt reads it with `{{ plannotatorReview }}`. Submitted
annotations queue one run with `annotation_prompt`, which reads them with
`{{ plannotatorAnnotations }}`. Graph pipelines refuse both.

## metrics

```yaml
metrics:
  enabled: true
  endpoint: localhost:4318
  insecure: true
  interval: 60s
```

Metrics are off by default. When enabled, the daemon pushes OTLP/HTTP metrics
to `endpoint`: stage runs and durations, pipeline transitions, agent failures,
token spend and scheduler state. There is no `/metrics` scrape route. An empty
`endpoint` uses `OTEL_EXPORTER_OTLP_ENDPOINT`. With a bare `host:port`,
`insecure: true` sends plain HTTP. A scheme in `endpoint` decides the transport
by itself. `headers` adds request headers for a collector that needs them. A
collector that is down never blocks ticket work.

## Secondary ticket folders

```yaml
tickets_dir: ~/.kontora/tickets
secondary_tickets_dirs:
  - path: ~/shared/team-tickets
    name: studio
  - ~/shared/backlog
```

`tickets_dir` is the primary board. The dashboard tags secondary tickets with a
machine name. It uses `name`, the most common non-empty remote `claimed_by`,
or the basename of the resolved folder path, in that order. Claims from this
daemon are ignored. The lexicographically first name wins a tie. While a folder
is unavailable, the running daemon keeps its last resolved name. If the daemon
has never read the folder, it uses the configured name or the resolved basename.
Explicit names must be non-blank and have no newline. Edit names in YAML and
restart the daemon to apply changes.

The daemon never runs, recovers, schedules or derives epic statuses in a secondary
folder. Agent counts use only `tickets_dir`. A primary dependency whose ID is not in the
primary folder can resolve to a unique ticket in a secondary folder. Discovery
is not recursive. A missing folder shows as unavailable and does not stop the
primary board.

## assistant

The dashboard's assistant pane supports ordinary chats and the optional Kotik
companion inbox.

```yaml
assistant:
  agent: claude
  model: sonnet
  effort: medium
  workdir: ~/.kontora/tickets
  timeout: 10m
  autonomy: ask
  prompt: ""
  stream: true
  companion:
    enabled: false
    name: Kotik
```

| Field | Default | Description |
|-------|---------|-------------|
| `agent` | none | Which `agents:` entry runs model turns. Empty disables chat, not an enabled companion inbox. Its binary must be `claude` or `pi`. |
| `model`, `effort` | the agent's own | Applied the way a stage's are. |
| `workdir` | effective `tickets_dir` | The directory every turn runs in. Fixed when a chat opens. If omitted, it follows ticket directory environment and command-line overrides. |
| `timeout` | `10m` | Bounds one turn. |
| `autonomy` | `ask` | The mode a new chat starts in: `read`, `ask` or `auto`. |
| `prompt` | built-in | Replaces the ordinary chat brief, not the companion brief. |
| `stream` | `true` | Whether new turns request streaming. This setting does not tell you whether a specific reply streamed. |
| `companion.enabled` | `false` | Enable ticket observation without requiring a model or open browser. |
| `companion.name` | `Kotik` | At most 64 Unicode characters; no blank names or control characters. An empty value uses `Kotik`. |

Ordinary chat autonomy is enforced at the agent's tool boundary, not by asking
the agent to behave. A tool call with no rule counts as a change, so a mode can
only ever be stricter than expected.

| Mode | Reads | Changes | Deleting a ticket |
|------|-------|---------|-------------------|
| `read` | run | refused | refused |
| `ask` | run | held for approval | held |
| `auto` | run | run | held |

### Companion

Set `assistant.companion.enabled: true` to enable Kotik. Kontora validates the
name even without an assistant agent or when observation is disabled. The daemon
owns one shared inbox and read state across devices. It tracks questions, paused tickets,
human review, recent completions and changes since an explicit caught-up
checkpoint. Reading attention does not answer questions or change tickets.

The inbox works without `assistant.agent`; only AI actions need that setting.
Startup, polling, reload and browser reconnection never start model turns.
Briefings, investigations and follow-ups require an explicit user request.
Each request accepts at most five selected tickets and 32 KiB of server-built
evidence. Kontora saves evidence before model admission. Capture metadata and
omissions remain visible when the chat reopens. Source changes mark explanations
outdated instead of changing historical answers or current attention.

Companion chats deny every tool call and autonomy escalation, regardless of
`assistant.autonomy` or `assistant.prompt`. They cannot run commands, inspect
arbitrary files, mutate tickets, answer agents, execute approvals or send
outbound messages. Existing notifications remain separate. Kontora enforces
these restrictions through runtime hooks with a trusted configured agent.
This is not an OS sandbox against malicious binaries or installed extensions.

Attention lives at `<logs_dir>/companion/<daemon-scope>/state.json`, scoped by
normalized daemon-lock and ticket-directory paths. The inbox retains all active
items plus at most 500 inactive records, with inactive records kept at most
30 days. A corrupt, unsupported or unavailable store reports degraded health
and preserves the existing file. Kontora refuses read-state updates it cannot
save; task execution and notifications continue.

Polling can miss short-lived transitions, and offline history is incomplete.
A question that disappears is no longer observed, not proven answered.

## Reloading

The daemon watches its config file, plugin scripts and package files. `SIGHUP`
reloads them too. `agents`,
`stages`, `pipelines`, `templates`, `projects`, `automations`, `bots`, `statuses`, `environment`, `hooks`,
`instance_color`, `web.theme`,
`auto_pick_up`, `default_agent`, `default_pipeline`, the branch settings,
`author`, `system_prompt`, `resume_prompt`, `annotation_prompt`, `summary_model`,
`summary_effort`, `summary_prompt`, `notifications`, `plugins`, and `assistant` all reload live.
The `plannotator` block reloads live except for `plannotator.reviews_dir`.
The CLI reads `editor` and `pager` on the next command.
Run settings apply to the next run, never to one already going.
Pipeline defaults affect later creation and initialization, not existing assignments.
Initialization preserves stored nonempty pipelines.
Notification defaults affect later ordinary creation and explicit initialization/starts,
not saved choices or automatic lifecycle transitions.
An invalid child-pipeline reference rejects the reload and keeps the running config.

`min_free_disk_mib` reloads live. Raising it can delay new launches until more
space is available. It does not stop running agents.

`max_concurrent_agents` and `max_concurrent_epic_supervisors` reload live.
Raising a limit lets queued work start. Lowering a limit does not stop running
agents; new work waits until usage falls below the limit.

Enabling `auto_pick_up` queues existing eligible `todo` tickets. Disabling it
stops automatic starts, including tickets already queued. Explicit runs,
pipeline continuations, recovery, and scheduled automations remain possible.

Disabling the companion stops observation and blocks new companion requests without deleting stored
data. An already-running requested turn remains stoppable.

These need a restart: `tickets_dir`, `secondary_tickets_dirs`, `worktrees_dir`,
`logs_dir`, `attachments_dir`, `plugins_dir`, `instance_name`, `tmux_session`, `plannotator.reviews_dir`,
the `web` block except for `web.theme`, and the whole `metrics` block. A reload
keeps the running value and logs a warning naming each ignored field. A file
that fails to load leaves the running configuration in place.

Live reload rejects a switch between a legacy list and a graph under the same pipeline name.
Keep the existing definition and add the other format under a new name.

Changes to `remote_servers`, `remote_access` or `pocket_id` reject the entire
reload or Raw Settings save. Stop the daemon, edit `config.yaml` directly and
restart to apply these changes.

## Compatibility

- Web token files: Upgrade the daemon and all clients that read the config before
  adding a file reference. Older versions reject the mapping. Set `KONTORA_TOKEN`
  for local users who cannot read the file. Remove `KONTORA_WEB_TOKEN` from the
  daemon's startup environment if you want the file to take effect.
- Epic defaults: Upgrade all clients and daemon binaries that read the config before adding
  `epic_child_pipeline`. Older strict-YAML loaders reject the key.
- Epic activation: See `kontora skills show tickets Compatibility` for mixed versions.
- Workflow graphs and durable waits: See `kontora skills show pipelines Compatibility`.
- Plugins: Upgrade all daemons and CLI binaries that read the config or share the
  ticket store before adding `plugins`, `plugins_dir`, plugin channels, or plugin waits.
  For API 2, upgrade before using `package`, `grants` or node `inputs`. Resolve
  pending deliveries before changing a package. See `kontora skills show plugins Compatibility`.
- Graph conditions: Upgrade the daemon and every CLI that reads the config before
  adding command conditions. Older versions reject `command` on `condition` nodes.
  Versions that support only `equals` also reject `not_equals` and `in`.
- Custom `running_status`: Upgrade every CLI and daemon sharing the store before enabling the setting.
  Older config loaders reject the key. Older clients treat custom-active tickets as parked work.
  Existing parked tickets are not activated or migrated.
- Branch inputs: Upgrade every daemon and CLI that reads the config or shares the
  ticket store before adding a `git_branch` input. Older config loaders reject the
  type, and older versions read a saved branch input as an empty pull request.
- Notification defaults and Off: Upgrade all participating clients and daemons.
  Older writers can delete the empty-list marker. Older loaders reject `default_statuses`.
  Tickets whose Off choice was deleted inherit at their next explicit start unless the user selects Off again.
