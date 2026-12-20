# Automations

An automation runs an agent with a saved prompt and repository. It can start on a schedule, on an event, or on request.
Each run has its own identity, terminal, and log. It does not create a ticket or inherit a ticket pipeline.
Automations share the daemon's agent capacity with tickets. They work with `auto_pick_up: false`.

## Creating and controlling an automation

Open Automations in the dashboard, use `kontora automation`, or edit `automations:` in the daemon's YAML configuration.
The CLI, dashboard, and [HTTP API](api.md#automations) write the same configuration file through the daemon.
Omitting `enabled` in YAML or API requests leaves automatic runs disabled. The CLI also defaults to disabled.
Review the schedule preview, event triggers, and agent permissions before enabling automatic runs.

The dashboard list (`#/automations`) supports state and text filters.
Detail (`#/automations/<id>`) shows run history, the prompt, and the current terminal.
Use `#/automations/new` to create a definition or `#/automations/<id>/edit` to edit one.
Duplicate creates a separate definition. Delete removes the configuration entry and stops unfinished work; historical runs and logs remain.

Pause disables scheduled runs and event triggers. It does not cancel accepted runs.
Run now also works while paused. Stop targets a specific run, including a queued run.
Resume does not replay missed schedule slots or events.
Use `kontora attach <automation-id>` for the current terminal. Attachment is read-only unless you select read-write mode.

Prompts do not enforce permissions. For example, “do not edit files” does not make an agent read-only.
Configure the agent's permissions for the task.

## CLI workflows

All `kontora automation` commands use the daemon API, including local reads and schedule preview. There is no offline storage fallback.
Use `--url URL` to select a remote daemon without local configuration. `--path` names a repository on the daemon host.
Each child accepts `--config`, `--url`, `--token`, and `--operator-token`.
Credentials default to `KONTORA_TOKEN` and `KONTORA_OPERATOR_TOKEN`; HTTP and terminal connections send both independently.
Parent and child help work without configuration or a daemon.

References accept full automation IDs or exact configuration keys only. Display names and abbreviated IDs are not accepted.
Keys resolve from active definitions. After deletion, use the original full ID to read retained history and logs.
A new definition with the same key has a different ID.

```bash
kontora automation preview --schedule '0 9 * * 1-5' --timezone Europe/Berlin
kontora automation new --name 'Morning report' --key morning-report \
  --prompt-file ./report.md --path /srv/projects/app --agent claude \
  --schedule '0 9 * * 1-5' --timezone Europe/Berlin
kontora automation ls --state paused --query report
kontora automation view morning-report
kontora automation update morning-report --model '' --enabled=false
kontora automation duplicate morning-report --name 'Report experiment'
kontora automation resume morning-report
kontora automation pause morning-report
```

Creation and duplication disable automatic runs by default. `--enabled` enables them; `--enabled=false` sets false explicitly.
`--prompt-file -` reads stdin. Updates preserve omitted fields, including event triggers. The CLI cannot change event triggers.
Update, delete, pause, and resume use revision checks. `--revision N` supplies a positive expected revision; otherwise the CLI uses the fetched revision.
A conflict fails without an automatic retry. Inspect the current definition before repeating a mutation.

```bash
kontora automation run morning-report
kontora automation runs morning-report --offset 0 --limit 20
kontora automation logs morning-report --run 1 --raw
kontora automation terminal morning-report --run 1 --json
kontora automation attach morning-report --run 1
kontora automation stop morning-report --run 1
kontora automation delete morning-report --yes
```

Stop, logs, and terminal inspection require an exact positive run number. Attach selects the current run unless `--run N` is supplied.
Attachment is read-only unless `--rw` is supplied. The daemon verifies terminal identity and eligibility; the CLI does not build local tmux targets.
Stop reports the returned phase and outcome. Acceptance does not prove that termination finished.
Delete requires `--yes` or `-f` and retains history and logs.
If storage becomes unavailable during deletion, the command can fail after saving the configuration change.
Check the saved configuration and verify run state after restoring storage; the daemon could not confirm that stops were requested for unfinished runs.
Unrelated configuration reloads can still succeed.

Creation, duplication, and manual runs accept `--request-id ID`. If omitted, the CLI generates one identity and prints it to stderr before sending.
Manual runs also print the resolved full automation ID. Keep both values after an uncertain response; mutations do not retry automatically.
To supply input for a manual run, use `--input-file ./input.json`. Use `--input-file -` to read standard input instead.
The file must contain one JSON value and be at most 64 KiB. The dashboard's Run now action sends no input.
To retry a manual run, use the original full ID, request ID, and input. An explicit request ID is rejected with a key.
For duplicate retries, keep the source inputs unchanged. Changed inputs with the same request ID remain a conflict.

Every noninteractive child accepts `--json`, with API objects on stdout and diagnostics on stderr.
List and history output keep availability and pagination envelopes. Unavailable storage produces a nonzero exit, even when HTTP returns success.
Unknown costs and statistics remain `null`, rather than zero; empty collections remain `[]`.
History defaults to offset `0` and limit `20`, with limits from `1` through `200`. New runs can shift later pages.
`logs --raw` prints unchanged composed text, not original terminal capture. It cannot be combined with `--json`.
See the [CLI reference](cli.md#automations) for each command's flags and output.

## Configuration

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
    model: ""
    schedule: "0 9 * * 1-5"
    timezone: Europe/Berlin
    workspace: worktree
    overlap: skip
    timeout: 30m
    enabled: false
```

The map key is a lowercase kebab-case name, such as `morning-report`. The server assigns a separate ID: `aut-` followed by 32 lowercase hexadecimal characters.
Required fields are `name`, `prompt`, and `path`. Set `schedule`, at least one `on` trigger, or both.
`agent` defaults to `default_agent` when loading YAML.
A model override requires an agent that supports model selection.
Defaults are `timezone: UTC`, `workspace: worktree`, `overlap: skip`, and `timeout: 30m`.
The timeout must be a positive duration.

Configuration reloads validate the complete file before applying changes.
Dashboard edits preserve unrelated YAML comments and follow a configuration symlink without replacing the link.
Entries with anchors, aliases, or merge keys require a direct configuration edit.
Revision checks and conditional writes refuse stale edits rather than overwrite an external change.

## Attach a bot

Select a bot in the automation editor, set `bot_id: scout` in the YAML, or run
`kontora automation update morning-report --bot-id scout`. The automation keeps
its own agent, repository, prompt, and schedule. Each accepted run receives a
copy of the bot's brief and current learned notes. Edits affect later runs.
Custom launchers for attached runs must read the prompt from standard input.

Attaching a bot does not grant board writes. Enable **Allow unattended board
changes** or set `unattended: true` on the attached definition. From the CLI, run
`kontora automation update morning-report --unattended=true` after attaching the
bot. A duplicate or a changed attachment starts without a grant. Removing the
grant denies subsequent bot tool writes from already running jobs. Editing the
definition also invalidates its running jobs' grant. The grant limits bot tools.
It does not restrict what the agent process can access on the host. A skipped
slot does not run an agent.

A run can use `kontora bot-tool` to call the board. It can read its frozen notes,
but cannot change them. To record a question, use:

```sh
kontora bot-tool question.submit '{"text":"Which branch should I report on?"}'
```

If you omit `--request-id`, the command prints one to standard error before
sending. To retry, use the same ID, operation, and exact JSON text.

The question appears under **Needs you** after the run finishes. Saving an
answer opens the bot's chat with the answer as a draft. Select **Send** to
submit it. The automation run does not restart.

Each bot has one conversation. Answers and **Ask about this run** add a linked
run card to the conversation when you send the message. You can ask about a
retained run after its automation is deleted.

## Schedules

`schedule` accepts numeric five-field cron or a positive whole-minute duration:

```yaml
schedule: "0 9 * * 1-5"  # 09:00, Monday through Friday
timezone: Europe/Berlin
```

```yaml
schedule: 90m
timezone: UTC
```

The minimum interval is one minute. `1m`, `90m`, and `2h` are valid; `30s` and `90s` are invalid.
Cron uses minute, hour, day of month, month, and day of week. Named fields, seconds fields, and descriptors such as `@daily` are invalid.
Use an IANA timezone such as `Europe/Berlin`, `America/New_York`, or `UTC`. `Local` is invalid.
Cron follows timezone clock changes. A nonexistent local time has no run; repeated local times can produce two distinct instants.
Intervals use elapsed time rather than local wall time.
Preview returns four future timestamps without changing configuration.

For definitions with a schedule, creating, enabling, or rescheduling selects a future slot.
Other edits preserve the schedule cursor. Cursor advancement does not change the definition's editable revision.
Recorded schedule receipts prevent the same slot from running twice after a retry or restart.
A slot more than one minute late is recorded as skipped. The daemon advances to a future slot without replaying every missed interval.
The schedule controls acceptance, not the exact launch time: a run can wait for agent capacity.

For a one-time ticket delay, use [`scheduled_at`](tickets.md#scheduled-pickup) instead. It promotes an existing ticket to `todo`.

## Event triggers

Use `on` to start an enabled automation when Kontora observes a ticket lifecycle event. A schedule is optional. In this example, `path` sets the repository for the run.
It does not filter events, so the report runs for matching tickets from any project.

```yaml
automations:
  ticket-report:
    name: Report on completed tickets
    prompt: |
      {{ if eq .Run.Trigger "event" }}
      Summarize the changes for ticket {{ .Run.Input.ticket_id }}.
      {{ else }}
      Summarize recent changes in the repository.
      {{ end }}
    path: ~/projects/app
    agent: claude
    on:
      - event: status_changed
        from: [in_progress, human_review]
        to: [done]
    enabled: true
```

Each definition accepts up to 16 triggers:

| `event` | When it matches |
|---------|-----------------|
| `ticket_created` | Kontora first observes a ticket after startup. Existing tickets do not trigger runs during startup. |
| `status_changed` | Kontora observes a change to a ticket's status. |
| `worktree_removed` | Kontora removes a ticket's worktree. |

Use `from` and `to` only with `status_changed`. Each is a list of known statuses and matches any status in that list.
Omitting a list leaves that side of the change unrestricted. Set `project` to match only events from one configured project.
A matching event starts at most one run per definition, even when several triggers match.
Event delivery is best effort. A full event queue can drop events, and the daemon does not replay past events after restart or resume.

Edit triggers in the daemon's YAML configuration or through the [API](api.md#definitions-and-creation).
The dashboard displays triggers without editing them. Dashboard and CLI updates and duplication preserve existing triggers.

## Overlap

The overlap policy applies to unfinished runs from the same automation, regardless of what started the run.
Only one run executes at a time:

| Policy | New request while a run is unfinished |
|--------|--------------------------------------|
| `skip` | Record the new run as skipped. |
| `queue` | Keep one pending run. Record further requests as skipped while that pending slot is occupied. |
| `replace` | Stop the current run, skip older pending replacements, and keep the newest request. |

A replacement waits until termination of the previous run is confirmed.
Uncertain termination blocks another launch, even after an overlap policy change.

## Workspaces, prompts, and results

`workspace: worktree` creates a fresh worktree at the repository's current commit.
The branch is `auto/<key>-<n>`. Kontora removes a clean, unchanged worktree after the run.
Worktrees with commits or uncommitted changes remain available for inspection.
`workspace: repo` runs directly in the repository checkout. Its changes remain there.
Automation hooks receive automation and run identities without a synthetic ticket identity.

Prompts use Go templates with these contexts:

| Context | Available fields |
|---------|------------------|
| `.Automation` | `ID`, `Key`, `Name`, `Path`, `Agent`, `Model`, `Schedule`, `Timezone`, `Workspace`, `Overlap`, `Timeout`, `Enabled` |
| `.Run` | `Number` (also `N`), `InvocationID`, `Branch`, `Date`, `Trigger`, `ScheduledFor`, `AcceptedAt`, `StartedAt`, `CompletedAt`, `Outcome`, `Result`, `ExitCode`, `Cost`, `Input`, `InputJSON` |
| `.LastRun` | The same run fields for the previous executed terminal run, excluding skipped runs. Zero values before the first execution. |

`{{ file "context.md" }}` reads from the run's working directory.
`.Run.Input` is the decoded JSON value. Go templates compare JSON numbers (`json.Number`) as strings.
For example, use `{{ if eq .Run.Input.retries "2" }}` to match the JSON number `2`.
`.Run.InputJSON` is the JSON text, or an empty string when the run has no input.
For an event run, the input contains event fields such as `id`, `kind`, `ticket_id`, `from`, `to`, `project`, and `at`.
Scheduled runs have no input. Manual and plugin runs can supply input.
Ticket and epic template contexts are not available.
A run freezes its definition, agent command, environment, hooks, timeout, and workspace paths when accepted.
Later configuration changes apply to new runs.

The agent must publish an explicit result with `kontora result --input-file <absolute-json-file> <automation-id>`.
The JSON contains `outcome` (`complete` or `blocked`), `summary`, and `next_step` when blocked.
A zero process exit alone is not completion. Missing or invalid results, blocked results, nonzero exits, and timeouts produce failed runs.
Cancellation before a queued run starts produces `skipped`. Cancellation after execution starts, including during preparation, produces `failed` once termination is confirmed.

## History, logs, and recovery

Runs have a per-key number, an invocation identity, and a revision.
Numbers continue after deletion and recreation of the same key.
Phases are `queued`, `preparing`, `running`, `stopping`, `terminal`, and `recovery_required`.
Only terminal runs have an outcome: `complete`, `failed`, or `skipped`.
Stopping is a request, not proof that the process stopped.

History shows what triggered each run, timestamps, logical and observed exit codes, result text, and estimated cost.
The API and CLI JSON output also expose retained run input. Do not put secrets in input.
Cost is nullable. Missing usage or pricing is unknown, not zero.
Definition statistics report priced and tracked runs so partial spend coverage remains visible.

Structured logs combine Kontora lifecycle events with agent text and tool activity.
Download raw logs from run history or use `kontora automation logs REF --run N --raw`.
The server resolves the live terminal target; clients cannot select arbitrary sessions.

At restart, Kontora inspects unfinished runs and their saved terminal identities.
Interrupted execution is not automatically launched again. Uncertain termination remains `recovery_required` and blocks overlap.
Use Stop to request termination, then check the run phase and outcome. Do not
remove state files to bypass the block.
Hook termination is recorded separately from the agent's tmux window. If a crash leaves hook termination unconfirmed, recovery retains the reservation.
Inspect those hook processes on the daemon host. An absent tmux window does not prove that the hooks stopped.
Automations cannot guarantee exactly-once external effects.

## Storage and backup

Definitions live in the daemon's YAML configuration. Runtime state is machine-local and scoped to that configuration path:

```text
~/.kontora/automations/<scope-hash>/state.json
```

`KONTORA_AUTOMATIONS_ROOT` overrides the state root. Keep it stable across restarts.
A daemon without a configuration path falls back to its primary ticket directory as the scope.
One local daemon owns a scope's lock. A separate lock protects the automation log namespace from another owner.
Lock contention or invalid snapshots makes Automations unavailable without disabling ordinary tickets.
State directories use `0700`; snapshots, lock files, and run artifacts use private file permissions.
Frozen prompts and run input remain plaintext in private state. Run artifacts can also contain rendered prompts.

Plugin run requests are deduplicated by automation ID, configured plugin name, and request ID, separately from manual requests. Keep the plugin name and input unchanged when retrying.
The daemon reads version 2 snapshots and upgrades them to version 3 when it saves the first scoped plugin receipt, or when a manual request would collide with a legacy plugin receipt. Manual receipt keys and their replay behavior are preserved.
Version 2 plugin receipts did not identify the calling plugin. Those runs remain in history, but no plugin can replay their receipts. Reusing an old plugin request ID can create a new run, so check history before retrying a request issued before the upgrade.
Older daemons cannot read version 3. Before upgrading, take a version 2 backup if rollback is needed. Rolling back with that backup loses runtime changes since the backup; changing the version number in place is not a downgrade.

Run artifacts are under `<logs_dir>/automations/<key>/<n>/`.
The composed log is `<logs_dir>/automations/<key>/<n>.log`.
History is retained without automatic pruning. Pagination does not reduce state size.

Before each write, the daemon compares `state.json` with the last snapshot it read or saved.
If the contents differ, the daemon stops using the store to avoid overwriting external changes.
The daemon can reuse the JSON for unchanged runs and receipts in memory. Each save still replaces the complete `state.json` file.

Before backup, finish or stop active agents, then stop the daemon.
Copy the configuration, automation state, logs, and retained worktrees together. Preserve their private permissions.
Restoring YAML alone does not restore run numbers, receipts, or recovery evidence.
Local locks do not coordinate separate machines or copied state roots.
