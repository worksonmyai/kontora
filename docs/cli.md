# CLI Reference

Use the CLI to create tickets, control runs, and inspect results: `kontora <command> [flags] [arguments]`.

Follow [Getting started](getting-started.md) for your first ticket and run. Run `kontora --help` or `kontora help` for the command list.

## Common flags

| Flag | Applies to | Description |
|------|-----------|-------------|
| `--config PATH` | every command that reads the config | Path to the config file. Defaults to `$KONTORA_CONFIG`, then `./.kontora/config.yaml`, then `$XDG_CONFIG_HOME/kontora/config.yaml`, then `~/.config/kontora/config.yaml`. |
| `--tickets-dir PATH` | every command that reads the local ticket store | Overrides `tickets_dir`. The highest precedence there is: above `$KONTORA_TICKETS_DIR`, `$TICKETS_DIR` and the config file. Ignored in remote mode, where the daemon owns the store. |
| `--url URL` | every command that can drive a daemon | Remote daemon URL. A non-empty value switches the command into [remote mode](#remote-mode). Defaults to `$KONTORA_URL`. |
| `--token TOKEN` | the same commands | Bearer token for the remote daemon. Defaults to `$KONTORA_TOKEN`. |

Put flags before the ticket ID, title, or other positional arguments. Both `-flag` and `--flag` work. `new`, `note` and `summary` check the words of their text: a word that names one of the command's own flags, such as `--status`, makes the command fail instead of becoming part of the title or note.

Use `kontora help COMMAND [SUBCOMMAND]` or `kontora COMMAND [SUBCOMMAND] -h` for syntax and flags. Help does not need config, a ticket store, or a daemon. The `Reference:` line points to the [built-in reference](#kontora-skills) for your installed version. The `Docs:` line links to a page in the official docs. If there is no more specific page, it links to the online CLI reference. Kontora prints the URL without opening the page.

## Ticket IDs

Commands that take a `TICKET_ID` accept a unique prefix, except `result` and the `ticket` subcommands, which require exact IDs. For example, `kontora view kon-q` finds `kon-q88f`. An ambiguous prefix is an error. If the exact local file exists but cannot be read or has the wrong ID, Kontora reports the file error instead of trying longer matches.

See [Shell completions](configuration.md#shell-completions) for ticket ID suggestions and how they select a store.

## Environment variables

| Variable | Read by | Description |
|----------|---------|-------------|
| `KONTORA_CONFIG` | every command | Config file path. The daemon exports it to the agents it spawns, so `kontora note` inside a worktree writes to the daemon's own config. |
| `KONTORA_URL` | client commands | Remote daemon URL; setting it turns on remote mode. |
| `KONTORA_TOKEN` | client commands | Default bearer token for remote connections. Local CLI and TUI connections use it unless `web.token` is a nonempty literal. It takes precedence over a [web token file](configuration.md#web-token-file). |
| `KONTORA_WEB_TOKEN` | `kontora start` only | The daemon trims the value at startup. If nonblank, it overrides a literal or [file-backed `web.token`](configuration.md#web-token-file). |
| `KONTORA_TICKETS_DIR` | every command that reads the local ticket store | Overrides `tickets_dir` from the config file. The daemon exports its resolved value to the agents it spawns. |
| `TICKETS_DIR` | the same commands | Compatibility alias for the standalone `ticket` CLI. Read only when `KONTORA_TICKETS_DIR` is unset or blank. |
| `KONTORA_AGENT` | `kontora note` | The configured name of the agent the run belongs to. The daemon exports it to the agents it spawns, so an agent's own note is signed with the name it runs as. `--author` outranks it. |
| `KONTORA_STAGE` | agents and hooks | The stage the run belongs to. |
| `KONTORA_TICKET_ID` | stage agents and lifecycle commands | Current ticket; blocks `done`, `cancel`, `move`, `pause`, `retry`, `skip`, `set-stage`, `schedule`, `workflow-restart`, and `release` on that ticket. Stage agents also cannot run `archive`, `plugin run`, `plugin cancel-job`, `plugin redeliver`, `plugin resolve-delivery` or the [restricted plugin store commands](#kontora-plugin). They cannot publish deployment receipts with `release`. |
| `KONTORA_RESULT_VERSION` | `result`, `wait` | Bound protocol: `1` for legacy supervised runs, `2` for graph agents, `3` for wake-enabled graph agents. |
| `KONTORA_WAKE_MAX` | `result`, `wait` | Captured positive wake allowance for version 3. |
| `KONTORA_CHECK_TIMEOUT` | `result`, `wait` | Captured positive probe timeout as a Go duration for version 3. |
| `KONTORA_WORKFLOW_EXECUTION_ID` | graph results and command conditions | Current workflow execution identity. |
| `KONTORA_NODE_VISIT_ID` | graph results | Current executable visit identity, retained on retry. |
| `KONTORA_DEFINITION_FINGERPRINT` | graph results | Bound effective workflow definition fingerprint. |
| `KONTORA_RESULT_VERDICTS` | graph results | JSON array of this node's declared verdicts. |
| `KONTORA_ARTIFACT_DIR` | `artifact`, `result` and Pi | Private directory outside the checkout for one artifact invocation. The daemon sets it. |
| `KONTORA_RESULT_ALLOW_OUTPUTS` | `result` and Pi | The daemon sets `1` for graph agent and artifact nodes and in-place follow-ups. Do not set it in agent or check configuration. |
| `KONTORA_ALLOW_STAGE_FAILURE` | `result` and Pi | The daemon sets `1` for supervised list steps and graph agents. Only these invocations can report `failed`. |
| `KONTORA_EXIT_CODE_COMPLETION` | graph results and Pi | The daemon sets `1` for an invocation bound to `completion: exit_code`. Set the mode in the workflow definition, not the environment. |
| `KONTORA_INVOCATION_ID` | `result` | Identity of this physical invocation; changes on retry and resume-to-fresh fallback. |
| `KONTORA_RESULT_TICKET` | `result` | Exact ticket identity bound to this invocation. |
| `KONTORA_RESULT_STAGE` | `result` | Stage identity bound to this invocation. |
| `KONTORA_RESULT_FILE` | `result` | Absolute path to the immutable per-invocation result artifact. |
| `KONTORA_RESULT_WORKTREE` | `result` | The daemon sets the invocation's worktree for graph agent nodes and in-place actions. `result` copies reported files from inside it. Do not set it in agent or check configuration. |
| `KONTORA_PAGER` | `view`, `logs`, `activity` | Pager command, split on whitespace the way `$EDITOR` is. Used only when stdout is a terminal, so a redirect or a pipe is never paged. Set but blank turns paging off. |
| `TICKET_PAGER` | the same commands | Read when `KONTORA_PAGER` is unset, so a `ticket` user's setting carries over. |
| `PAGER` | the same commands | The last fallback before the config's `pager`. |

The tickets dir is resolved `--tickets-dir` → `$KONTORA_TICKETS_DIR` → `$TICKETS_DIR` → `tickets_dir:` → `~/.kontora/tickets`, and the pager `$KONTORA_PAGER` → `$TICKET_PAGER` → `$PAGER` → `pager:` → none.

The ticket directory environment variables override the config file. A stray export can change which store a command reads. If the daemon's service environment lacks that variable, the daemon may use a different store. `kontora doctor` names the source that won and warns when the two disagree.

### Command condition environment

The daemon sets `KONTORA_WORKFLOW_EXECUTION_ID` and the following variables for
[command conditions](configuration.md#command-conditions). The `KONTORA_LAST_*`
values refer to the latest agent, check or plugin action result. Neither a condition nor an artifact replaces that result.
Unavailable `KONTORA_LAST_*` values are empty strings.

| Variable | Value |
|----------|-------|
| `KONTORA_WORKTREE` | Path to the existing ticket worktree. |
| `KONTORA_REPO_PATH` | Path to the source repository. |
| `KONTORA_BRANCH` | Ticket branch. |
| `KONTORA_BASE_BRANCH` | Ticket base branch, otherwise the detected repository default, or empty if detection fails. |
| `KONTORA_LAST_NODE` | Producer node ID. |
| `KONTORA_LAST_OUTCOME` | Producer outcome. |
| `KONTORA_LAST_EXIT_CODE` | Producer exit code, if available. |
| `KONTORA_LAST_VERDICT` | Accepted agent verdict, if available. |
| `KONTORA_LAST_LOG` | Expected absolute producer log path. The file may not exist. |

## Local daemon connections

Without a remote URL, commands that need the daemon require `web.enabled` and
connect over loopback. The local CLI and TUI use a nonempty literal `web.token`,
then `KONTORA_TOKEN`, then the [web token file](configuration.md#web-token-file).
Set `KONTORA_TOKEN` if this user cannot read the file. With
[`web.trust_loopback`](configuration.md#skip-the-token-on-this-machine), most
commands need no token.

On the initial connection, the CLI checks `/api/config` to verify that the
daemon serves the requested `tickets_dir`. If verification fails, the command
exits instead of falling back to ticket files.

Explicit [remote mode](#remote-mode) uses `--token` or `KONTORA_TOKEN`, not
`web.token`. It does not check local `tickets_dir`.

With [native Pocket ID](remote.md#sign-in-with-pocket-id), configure a daemon
token for CLI and TUI requests. The same token rules apply. Requests must
reach the daemon over a real loopback connection and use a loopback `Host`.
Forwarded client IP headers do not make a connection local.

## Tickets

### Plugin ticket fields

Use `INSTANCE/NAME` from the selected daemon's applied schema. A rejected
reload leaves the previous schema in effect. These operations require a
[matching local daemon](#local-daemon-connections) or a direct remote connection
to the owning daemon. They never fall back to file access or an older API.
Ordinary offline edits preserve [stored fields](tickets.md#plugin-ticket-fields).

```sh
kontora new --status open --field triage/priority=high "Check the release"
kontora ls --field triage/priority=high --field triage/priority=urgent --sort-field triage/priority:desc
kontora view --fields --json TICKET_ID
kontora update --field triage/priority=urgent TICKET_ID
kontora update --unset-field triage/priority TICKET_ID
```

Use literal strings, decimal integers or `true` and `false` as declared. On
writes, name each key only once. An empty string is a value if the schema
allows it. To remove a value, use `--unset-field`.

### `kontora ls`

Lists tickets. On a local terminal with no flags it opens the kanban TUI. Remote mode prints a table unless you pass `--tui`. Filters, `--json`, `--static`, `--closed` and `--archived` select printed output and conflict with `--tui`. Done, cancelled and legacy `closed` tickets are hidden unless `--closed` is given; archived ones need `--archived`.

| Flag | Description |
|------|-------------|
| `--closed` | Include done, cancelled and legacy `closed` tickets. |
| `--archived` | Include archived tickets. |
| `--status STATUS` | Only tickets in this status. Naming a hidden status shows it, so `--status done` needs no `--closed` and `--status archived` no `--archived`. |
| `--project NAME` | Only tickets for this configured project. |
| `--path PATH` | Only tickets for this repository path. |
| `--ready` | Only `todo` kontora tickets whose dependencies are all closed. |
| `--blocked` | Only `todo` kontora tickets waiting on a dependency. |
| `--attention` | Only tickets in `human_review` or with a live agent question. Requires the daemon. |
| `--field KEY=VALUE` | Match a typed field. Repeat a key for alternatives. Different keys must all match. |
| `--has-field KEY` / `--missing-field KEY` | Require a valid value or its absence. Repeatable. |
| `--show-field KEY` | Add a column or include the key in JSON `fields`. Repeatable. |
| `--sort-field KEY[:asc\|:desc]` | Sort by one field and show it. Defaults to ascending. |
| `--limit N` | Print at most N tickets after filtering and sorting. |
| `--json` | Print JSON instead of a table. |
| `--static` | Print the static table even on a terminal. |
| `--tui` | Open the interactive board on a terminal. Press `x` for plugin views and commands when connected. The file fallback cannot run commands. |

`--ready` and `--blocked` select opposite sets and cannot be combined; passing both exits non-zero. By default both follow scheduler order, oldest `created` first. Other listings default to status, then most recently touched. `--sort-field` uses that order to break ties. Missing and invalid values sort last in either direction. Only declared filterable or sortable fields support the respective options. All field options select printed output and require the daemon.

Use `kontora ls --json --attention` to poll for tickets that need a person.
Without a remote URL, the command requires a [matching local daemon](#local-daemon-connections).
If it cannot read the daemon, it exits non-zero without falling back to ticket files.
Do not combine `--attention` with `--status`, `--ready`, `--blocked`, `--closed` or `--archived`.

The static table has ID, status, title, project, stage, agent, and the ids blocking the ticket.

`--json` prints an array of objects with `id`, `title`, `status`, `execution_active`, `kontora`, `path`, `project`, `pipeline`, `stage`, `agent`, `created_at`, `started_at`, `completed_at`, `scheduled_at`, `deps`, `links`, `parent`, `kind`, `epic_execution`, `child_order`, `branch`, `base_branch`, `ready` and `blockers`. `epic_execution: "agent"` identifies an activated supervisor. `child_order` is stored display order, not membership; use each child's `parent` to find members. It never carries the ticket body; `kontora view --body` is what prints that. `deps`, `links` and `blockers` are always arrays, and an empty result is `[]`, so a script can iterate without a nil check.

The listing omits `scheduled_at` when empty.

Listings from the daemon (field options, `--attention` or remote mode) also report
[live questions](api.md#live-agent-questions) with `waiting_for_input`,
`waiting_since`, `waiting_tool` and `waiting_question`. The fields are omitted
when empty. Listings from ticket files do not have waiting fields.

The local TUI uses the daemon API only after verifying that its advertised `tickets_dir` identifies the requested local directory. Requested paths can be relative, contain `~`, or use symlinks. Automatic discovery accepts only loopback addresses, `localhost`, or wildcard addresses normalized to loopback. It does not use proxies or follow redirects.

If verification fails, the TUI opens the requested files in read-only file mode.
File mode disables ticket actions and terminal attachment. Older daemons without
`tickets_dir` identity also trigger file mode. To attach, connect to the daemon
serving this board, or use `kontora attach TICKET_ID` with the daemon's local
config. When connected with that config, the TUI reads the socket and window
from the same local launch journal as `kontora attach`.

Initial verification does not bind a long-lived TUI to one daemon. If a config refresh detects a different board, the TUI disables attachment until you restart it.

Explicit remote mode (`--url` or `KONTORA_URL`) does not require local directory identity. Remote mode asks the daemon for every ticket, including the hidden statuses, and applies the same filters locally, so a flag means the same thing on both sides.

### `kontora search [flags] QUERY`

Matches QUERY against every ticket file in `tickets_dir`, frontmatter block and body alike, and prints the matching lines grouped by ticket. Every status is searched, archived included, so this is the only command that can find a closed ticket by what is written in it. Local only: it reads the files directly and needs no daemon.

QUERY is a [Go regular expression](https://pkg.go.dev/regexp/syntax). Case follows ripgrep's smart-case rule: an all-lowercase query matches case-insensitively, and a query holding an uppercase letter matches case-sensitively. A query that starts with `-` needs `--` in front of it, as in `kontora search -- -race`.

Because the match runs over the raw markdown, frontmatter keys kontora does not own are searchable too: `kontora search 'priority: 2'` finds them. The one thing not in the file is the project name, which comes from the config; a query matching a configured project name reports that project's tickets with a synthetic `project` line.

| Flag | Description |
|------|-------------|
| `-i` | Case-insensitive match, overriding smart-case. |
| `-s` | Case-sensitive match, overriding smart-case. |
| `-F` | Treat the query as a literal string, not a regex. |
| `-l` | Print matching ticket IDs only, one per line, for piping into `xargs`. |
| `-m N` | Show at most N matching lines per ticket. Defaults to 5; `0` shows all. |
| `--body` | Search the markdown body only, skipping the frontmatter. Project names are not matched either: a project name is in neither. |
| `--json` | Print a JSON array of results instead of the grouped listing. |
| `--status STATUS` | Only search tickets with this status. A status that is neither built in nor configured is a warning on stderr, since a ticket written by another tool may carry any status. |
| `--project NAME` | Only search tickets for this configured project. An unknown name is an error. |
| `--path PATH` | The same, by repository path. |
| `--pipeline NAME` | Only search tickets for this pipeline. An unknown name is an error. |
| `--agent NAME` | Only search tickets carrying this agent override. An unknown name is an error. |

Each `--json` object holds `id`, `title`, `status`, `stage`, `pipeline`, `agent`, `path`, `project`, `file`, `total` and a `matches` array of `{line, field, text, start, end}`. `line` is the 1-based file line, `0` for the synthetic project match; `start` and `end` are byte offsets of the match inside `text`; `total` counts every match found, the project match included, so it exceeds `len(matches)` when `-m` cut them. `-m` never cuts the project match, which is the reason the ticket is in the results at all.

`-l` and `--json`, and `-i` and `-s`, cannot be combined. The exit status is 0 whether or not anything matched, unlike grep: a script that needs the difference reads the output, for example `test -n "$(kontora search -l worktree)"`.

A ticket whose frontmatter cannot be parsed is reported on stderr with the count and the parse error, rather than dropped, so a malformed ticket does not silently disappear from a search that should have found it. Only files the query matches are parsed, so a malformed ticket the query is nowhere in stays quiet.

`^` and `$` are line anchors, so `kontora search '^status: done'` matches the frontmatter line rather than the whole file. Note that a query matching a configured project name also matches the `kontora: true` marker line in every ticket kontora manages, so it returns most of the store.

### `kontora new [flags] TITLE`

Creates a ticket and prints its ID. Locally, omitting `--path` with `--parent EPIC_ID` uses the resolved parent epic's stored `path`. Without `--parent`, it uses the current git root. An explicit `--path` always wins. Remote mode still requires `--path` on the daemon host, even with `--parent`. API creation (`POST /api/tickets`) likewise requires `path`.

| Flag | Description |
|------|-------------|
| `--path PATH` | Repository the ticket works in. |
| `--pipeline NAME` | Explicit pipeline, or `none` to skip all pipeline defaults and run standalone. |
| `--agent NAME` | Agent to use, or `none` to skip the project default. |
| `--notify STATUSES` | Comma-separated statuses. Omit to inherit project then global status defaults; `""` or `none` stores persistent Off (`notify: []`). Epic creation skips defaults. |
| `--notify-channels NAMES` | Comma-separated channel names; `none` silences delivery. |
| `--branch NAME` | Work branch name. Defaults to `<branch_prefix>/<title-slug>-<ticket-id>`. With `branch_naming.mode: off` or a title that yields no slug, uses `<branch_prefix>/<ticket-id>`. |
| `--base-branch NAME` | Branch the work branch starts from. Defaults to the repository's default branch. |
| `--status STATUS` | `open` or `todo`. Defaults to `todo`. |
| `--kind KIND` | `epic` for a ticket that groups others. See [Epics](tickets.md#epics). |
| `--parent TICKET_ID` | Epic to file the new ticket under. Takes an id or a unique prefix, and is refused when it names no ticket or a ticket that is not an epic. |
| `--at TIME` | Schedule pickup for an instant: RFC 3339 (`2099-09-01T09:00:00+02:00`) or a local wall time (`"2099-09-01 09:00"`). |
| `--after DURATION` | Schedule pickup this long from now, e.g. `90m`, `24h`, `3d`, `2w`. |
| `--description-file PATH` | Read the markdown that follows the generated `# <title>` heading from a file, or `-` for stdin. |
| `--template ID` | Create from a [ticket template](configuration.md#ticket-templates) through the daemon. Takes no title. |
| `--field KEY=VALUE` | Set a plugin ticket field before pickup. Repeatable. Included in template preview, separate from `--input`. |
| `--input ID=VALUE` | Template input. Repeat for each input. |
| `--input-file ID=PATH` | Template `text` or `textarea` input read whole from a local file. |
| `--file ID=PATH` | Attach a local file to a template `file` input. See [attached files](#attached-files). |
| `--quiet` | Print only the new ticket ID. |

Use `--status open` to save a draft. Kontora writes the ticket once, so the daemon never sees it as `todo`. Draft creation also skips the repository check.

Local `new` without a template or typed fields writes a file and relies on automatic pickup. Remote `new`, `new --field` and `new --template` create tickets through the daemon. The daemon queues a dependency-ready `todo` ticket even with `auto_pick_up: false`.

For ordinary tickets, an explicit `--pipeline` wins. Otherwise Kontora uses the
matching project's `epic_child_pipeline` for a child of any actual epic, passive or
agent. It then falls back to the project's `pipeline`, global `default_pipeline`,
and standalone execution. A missing or ordinary-ticket parent never qualifies for
the child default. Project matching uses the selected path and remains lexical.
`--pipeline none` does not change independent agent resolution.

Notification precedence is explicit request, saved ticket choice, project `notify`,
then `notifications.default_statuses` (initially unset). Lists do not merge.
Defaults also apply at explicit initialization/starts of unset older or imported tickets.
Saved lists, including `notify: []` for Off, survive later default changes.

Older versions deleted Off choices. Select Off again where needed and upgrade all
participating clients and daemons. See [notifications](tickets.md#notifications)
for start operations, compatibility, and Pi-only `waiting`.

`--kind epic` creates a passive epic in `open` and skips the repository check. It accepts `--agent` without starting it. It cannot be combined with a pipeline, `--parent`, `--at`, `--after` or `--status todo`. Creation never starts a supervisor. The daemon derives passive status from children. Use `kontora run EPIC_ID` to activate a supervisor; see [Epics](tickets.md#epics).

`--at` and `--after` create the ticket `open` with a [`scheduled_at`](tickets.md#scheduled-pickup) stamp, in the same single write. An explicit empty value is an error. They cannot be combined with each other, or with `--status todo`: the schedule is what moves the ticket to `todo`. An `--at` already in the past is refused, and a scheduled ticket has its repository checked at creation the way a `todo` one does, because nobody is watching when it starts.

#### Create from a template

```sh
kontora new --template implement-handoff --path ~/projects/astra-l --input feature="Chat settings" --input dry_run=false --status open
```

`--template` always goes through the selected daemon: the local daemon for this
config, after the [board check](#local-daemon-connections), or the remote one.
Without a daemon the command fails. It does not fall back to a local write.
Ordinary `kontora new TITLE` still works offline.

The command runs the same [preview](#kontora-template-command) first, then
creates the ticket with the preview's token. Without `--status`, the ticket is
an `open` draft. The daemon refuses the creation if the board, the config, the
inputs or the target changed in between. The command does not retry. If the
daemon cannot be reached during creation, the command reports an unknown result:
check the board before you run it again.

The template sets the title, description and workflow, and its checkout input
sets the branches. A title or `--pipeline`, `--branch`, `--base-branch`,
`--kind`, `--at`, `--after`, `--notify`, `--notify-channels` or
`--description-file` is an error. An unknown input ID or one given twice is an
error too. Write booleans as `true` or `false` and a branch as
`PROJECT:BRANCH`. Write a pull request, or a pull request reference, as its
URL, as `PROJECT:BRANCH` for the pull request whose head is that branch, or as
the ID of a ticket whose saved pull request or branch names it. When several
pull requests match, the command lists their links and stops; pass one of them.
The CLI looks up pull requests and branches through the daemon the way the web
form does. A preview with `--status todo` reports a checkout that is checked
out elsewhere or held by another ticket as a blocker; save a draft instead. In local mode, a template without a
checkout input uses the current git root when `--path` is omitted. Remote mode
needs `--path` on the daemon host. `--quiet` prints only the ID. Warnings go to
stderr.

#### Attached files

```sh
kontora new --template implement-handoff --path ~/projects/astra-l --file handoff=~/Downloads/chat-settings.zip
```

`--file ID=PATH` fills a `file` input from a regular file on the machine that
runs the command. Links and special files are refused. The preview reads only
the file's name, size and SHA-256. Creation then streams the bytes to the daemon,
which keeps them only if they match. If the file changed after the preview, the
creation fails and no ticket is written. A file can be at most 100 MiB.

The daemon keeps the bytes in its private `attachments_dir`, outside the board
and every Git checkout. Each run of a workflow that declares the input gets a
fresh verified copy under the ticket's log directory. Its path is
`{{ .Ticket.Inputs.ID.Path }}` in the prompt. Kontora never unpacks or runs the
file. If the stored bytes are missing or changed, the ticket pauses before any
hook runs. Archiving keeps the files. Deleting the ticket, with `kontora delete`
or in the web UI, removes them and their copies. A file input cannot be changed
or removed after creation, and a ticket with files cannot be claimed from
another board.

### `kontora view TICKET_ID`

Prints the ticket's status, pipeline position, effective agent, and body. A ticket's `agent` overrides the stage agent except on [artifact nodes](configuration.md#artifact-nodes) with `agent_source`.

| Flag | Description |
|------|-------------|
| `--fields` | Read only typed values, diagnostics and revisions from the daemon. Accepts `--json`, not `--body`, `--notes` or `--last`. |
| `--body` | Print only the stored markdown body: no metadata, no styling, no synthesized relation sections. |
| `--notes` | Print stored markdown from the `## Notes` heading through the end of the body, including later sections. |
| `--last N` | Print from the start of the Nth-last note through the end of the body. Requires a positive integer and implies `--notes`. |
| `--json` | Print ticket detail as JSON. Cannot be combined with `--body`, `--notes`, or `--last`. |

```sh
kontora view TICKET_ID
kontora view --body TICKET_ID
kontora view --notes TICKET_ID
kontora view --last 5 TICKET_ID
```

Legacy notes without bylines also count. If N exceeds the note count, `--last N` prints the whole Notes section, including its `## Notes` heading. Both note views retain trailing sections, including old review text outside Notes. If the ticket has no Notes section, both print nothing and exit 0. Combining `--body` with `--notes` or `--last` fails with a usage error.

`--body` prints the body after the closing frontmatter delimiter. To edit only the description, use `update --description-file` instead of reading and replacing the body.

`--notes` is for a reader that needs the history, not the plan. A long ticket's full output can exceed an agent's tool-output limit; the notes alone are usually much shorter.

The default output goes through the [pager](#environment-variables) when one is set and stdout is a terminal. `--body`, `--notes`, `--last`, and `--json` never use a pager.

For graph tickets, `view` lists nodes in definition order and shows the saved
node separately from the configured entry. Local `--json` reads the ticket file
and config. It reports `can_edit` and `can_control` from ticket ownership metadata,
just as the daemon's `GET /api/tickets/{id}` does.

Use remote `--json` for fields the local view does not fill in:

- Dependency readiness (`ready` and `blockers`) and resolved ticket relations.
- Live agent questions (`waiting_*`), plugin release eligibility (`plugin_release`),
  and annotation eligibility (`can_annotate`).
- The run preview (`run_preview`), branch preview (`auto_branch`), and cached
  merge information (`merge_state` and `merge_target`).
- File update time (`updated_at`), project and epic membership (`project` and
  `epic_child`), and note author types and reactions.

```sh
kontora view --json TICKET_ID | jq -r '.graph_definition.nodes[]?.id'
kontora view --json TICKET_ID | jq -r '(.graph_execution.current_node // .stage // "") | select(length > 0)'
```

If the second command prints no node, no node has been stored. The configured
starting node is `.graph_definition.entry`.

### `kontora edit TICKET_ID`

Opens the ticket file in `$EDITOR`. Local only.

### `kontora update TICKET_ID [flags]`

Changes frontmatter fields or the body of an existing ticket. At least one flag is required.
For [plugin ticket fields](#plugin-ticket-fields), submit a separate update with
one or more `--field KEY=VALUE` or `--unset-field KEY` flags. The daemon saves
all changes together or none. To guard a decision based on an earlier read,
pass both `--expected-field-revision REV` and `--expected-schema-revision REV`
using `field_revision` and `schema_revision` from `view --fields --json`.
Otherwise the CLI reads both revisions just before saving. On conflict, inspect
the latest fields rather than dropping the checks.

For the ordinary settings below, empty values clear fields except `--notify ""`, which stores persistent Off.

| Flag | Description |
|------|-------------|
| `--description-file PATH` | Replace the description from a file, or `-` for stdin. Keeps the Notes section and everything after it. |
| `--body-file PATH` | Replace the entire body from a file, or `-` for stdin. |
| `--expected-body-hash HASH` | With `--body-file` alone, replace only if the current body matches this SHA-256 digest. |
| `--pipeline NAME` | Set the pipeline (`""` or `none` clears it). |
| `--path PATH` | Set the repository path. |
| `--agent NAME` | Set the agent override (`""` or `none` clears it). |
| `--notify STATUSES` | Set comma-separated statuses (`""` or `none` stores persistent Off as `notify: []`). |
| `--notify-channels NAMES` | Set comma-separated channels (`""` removes the override; `none` silences delivery). |
| `--branch NAME` | Set the work branch (`""` clears it). |
| `--base-branch NAME` | Set the base branch (`""` clears it). |

For a description edit, include the title heading and leave out `## Notes`. The CLI preserves the latest notes, including notes added after you read the ticket.

```sh
kontora update --description-file ./description.md TICKET_ID
kontora view --json TICKET_ID > ./reviewed-ticket.json
kontora update --body-file ./body.md --expected-body-hash "$(jq -r '.body_hash' ./reviewed-ticket.json)" TICKET_ID
```

Prepare `body.md` from the `body` in the same reviewed JSON. On success, the guarded command prints the saved `body_hash` as JSON. A hash mismatch refuses the replacement. Read the ticket again before deciding whether to retry. An older daemon may not support description-only or guarded edits. The CLI reports an error and does not retry as an unguarded replacement. `--body-file` without the hash still replaces everything, including notes.

For ordinary updates, if the CLI can acquire the selected config's daemon lock, it holds the lock through the disk edit. If the daemon holds the lock, the CLI verifies the daemon's store and resolves the ticket ID from local files before sending the edit. If the CLI cannot verify the store or resolve the ticket ID, it refuses the edit.

An edit that changes the pipeline must leave the saved state compatible with the target.
For example, Kontora refuses to move a graph execution to a list or standalone run,
or a legacy cursor or schedule to a graph. If the assignment is incompatible,
Kontora saves none of the requested changes. Edits that leave the pipeline name
unchanged do not run this check. Local `update --pipeline` uses the daemon's applied
config after verifying that it serves the selected ticket store. The CLI uses the
config on disk only when it can acquire the local daemon lock. If the daemon is
running but its API is unavailable, use the dashboard or stop the daemon before
editing the assignment. See [Migrate a pipeline safely](workflow-migration.md).

A passive epic's brief is editable in every status. An activated agent epic uses ordinary edit restrictions while running or terminal. Epics never accept a pipeline.

### `kontora delete TICKET_ID -f`

Deletes the ticket's markdown file. `-f` or `--yes` is required. The worktree is not cleaned up; cancel the ticket first if you want the normal cleanup path.

Local delete refuses if a launch is still reserved or the running daemon may still own the execution. Deleting an epic locally leaves its children's `parent` references unchanged. Use remote mode, the dashboard, or the API to clear those references during deletion. No child ticket is deleted.

### `kontora init TICKET_ID [flags]`

Marks an existing ticket `kontora: true`. For ordinary tickets, local `init` can prompt for a pipeline and status. Specify both in scripts. Remote `init` never prompts.

| Flag | Description |
|------|-------------|
| `--path PATH` | Repository path. Required locally if the ticket has none. Remote `init` always requires a path on the daemon host, including for epics. |
| `--pipeline NAME` | Pipeline to run, or `none` for a standalone ticket. |
| `--agent NAME` | Agent to use, or `none` to skip the project default. |
| `--stage NAME` | Starting legacy stage. Graphs must start at their configured entry node; arbitrary starting nodes are refused. |
| `--status STATUS` | `open` or `todo`. For ordinary tickets, local `init` asks and remote `init` defaults to `todo`. Pass `--status open` to keep a draft. |

For ordinary tickets, pipeline precedence is explicit request, stored nonempty
pipeline, project `epic_child_pipeline` for an actual epic child, project `pipeline`,
global `default_pipeline`. The child default applies under passive
and agent epics. Initialization resolves actual membership before filling a blank
pipeline. Agent defaults remain independent.

If the pipeline remains blank, local `init` opens the pipeline picker, or errors if no pipelines are configured.
Pass `--pipeline none` for standalone execution.

`--pipeline none` leaves a blank pipeline for this request. Kontora does not store
the opt-out; a later initialization can fill the blank unless you pass `none` again.
Config changes, reparenting, and path edits do not replace stored pipelines.
To change a compatible assignment, use [`kontora update --pipeline`](#kontora-update-ticket_id-flags).
For a migration, use a fresh draft or initialize an uninitialized draft without
saved execution or schedule state. See [Migrate a pipeline safely](workflow-migration.md).

For an epic, explicit `--status todo` activates a supervisor. The epic's project must set `epic_child_pipeline`, and every child must use the epic's repository. Omit `--pipeline` and `--stage`; use `--agent` to select the supervisor. Passive epic initialization without explicit `--status todo` is refused. Starting an epic through local `init` requires a running daemon, so it queues the supervisor even with `auto_pick_up: false`.

Remote `init` requires `--pipeline` for ordinary tickets and rejects `--stage`. For a new pipeline, execution starts at the first legacy stage or the graph's entry. Remote `init` queues dependency-ready `todo` tickets even with `auto_pick_up: false`. Local `init` on an ordinary ticket relies on automatic pickup. Initializing a [scheduled](tickets.md#scheduled-pickup) ticket as `todo` drops the timestamp; `--status open` keeps it.

## Lifecycle

### `kontora run TICKET_ID`

Requests a run for an `open` or `todo` ticket. Requires a running daemon; see [local daemon connections](#local-daemon-connections). If a dependency blocks the ticket, `run` lists the blockers and leaves the ticket in `todo` outside the queue. With `auto_pick_up: false`, run `kontora run TICKET_ID` again after the last blocker clears. See [dependency-aware scheduling](tickets.md#dependency-aware-scheduling).

If you moved a running graph ticket to `open`, `run` first checks that the
previous invocation stopped and clears it, as `retry` does. If the daemon cannot
confirm the stop, the ticket stays `open` and nothing is queued.

On a passive epic, `run` activates a supervisor and writes `epic_execution: agent`.
Activation requires one Git repository for the epic and every child. Set
`epic_child_pipeline` on the epic's project. Activation and the epic's Run and
Retry paths retarget `open` or `todo` children with no recorded run activity or
pending annotation. Kontora resets initialized children to the pipeline entry
stage and clears the stage on uninitialized children. Other children keep their
pipelines. Local Move and Plannotator rework do not retarget children.

The supervisor runs on its own branch without a pipeline, in short turns. It
waits for children and answers by yielding; Kontora starts the next turn. It
publishes only when the operator records a `pull_request` decision on the epic
page; otherwise delivery stays local. Children do not publish. Successful
completion goes to `human_review`. See [Epics](tickets.md#epics) for review,
approval limits, and upgrade requirements.

### `kontora schedule TICKET_ID`

Sets or clears the time the daemon moves an `open` ticket to `todo`. Requires a running daemon; see [local daemon connections](#local-daemon-connections) and [scheduled pickup](tickets.md#scheduled-pickup).

| Flag | Description |
|------|-------------|
| `--at TIME` | An instant: RFC 3339 (`2099-09-01T09:00:00+02:00`) or a local wall time (`"2099-09-01 09:00"`), read in the calling machine's zone. A date with no time or a local time skipped by a daylight-saving transition is refused. Use an explicit offset to disambiguate a repeated hour. Stored normalized to UTC. An instant already in the past is refused. |
| `--after DURATION` | A duration from now, e.g. `90m`, `24h`, `3d` or `2w`. Go's duration units plus `d` (24 hours) and `w` (168 hours); composite forms such as `1w2d3h` work. Resolved on the calling machine's clock. |
| `--clear` | Remove the schedule. The ticket stays `open`. |

Exactly one of the three is required. An explicit empty `--at` or `--after` is an error. Scheduling a `todo` ticket returns it to `open` and drops it from the ready queue; the timestamp is what puts it back. Setting a schedule is refused on a running, closed or archived ticket, and while a Plannotator session or a pending annotation owns the ticket. `--clear` is refused only while the ticket is running, so a timestamp left behind anywhere can be removed without editing the file.

`kontora run` clears the timestamp and sets `todo` in one write. The daemon queues the ticket only if its dependencies allow it.

### `kontora pause TICKET_ID`

Stops a running ticket and parks it in `paused`.
On a durable graph wait, disarms automatic progress without resetting its deadline.
A ticket that already closed cannot be paused; use `retry` to reopen it.
On an agent epic, pause stops only the supervisor. Running children continue.

### `kontora retry TICKET_ID`

For legacy execution, resets an initialized ticket to `todo` with the attempt counter cleared.
At an executable graph node, repeats the same visit with a fresh invocation, preserving
execution identity, visit identity, incoming handoff, and loop counts. For example,
an ordinary failure with no agent or artifact `failed` edge or check `fail` edge pauses at that visit.
Retry is refused at an `end` node, even if its status is `paused`. Use [`set-stage`](#kontora-set-stage-ticket_id-stage_or_node) to select a
node in the current execution, or [`workflow-restart`](#kontora-workflow-restart-ticket_id)
to start at entry with a fresh execution. Retry is also refused for tickets in
`in_progress`, `todo`, or `archived`, and for passive epics.

For an eligible durable graph wait, retry re-arms the same wait without resetting
its deadline or bypassing release conditions. For a paused command condition,
retry reruns only the command with the same producer evidence. Check the pause
reason and the log at `<logs_dir>/<id>/conditions/<node>.<evaluation_id>.log`.

A detached `HEAD` can prevent Kontora from registering a deployment wait after
an agent stage completes. If registration fails, the ticket pauses at the deployment
node. Kontora saves the cause in `last_error` and keeps the completed run and its
outputs in `history`. It records no wait or required commit.

Restore the expected branch in the ticket's worktree, then send `kontora retry TICKET_ID`
to the running daemon. The daemon verifies the checkout and registers the wait for
its `HEAD` commit without rerunning the agent. Neither offline retry nor
`kontora move TICKET_ID todo` can register the wait.

For interrupted runs, use the dashboard's **Retry** or **Run again**, or send
`kontora retry` to the running daemon with [`--url` or `KONTORA_URL`](remote.md#connect-from-the-cli).
The daemon handles cleanup as part of the request. If the previous work is
still active or the daemon cannot confirm it stopped, the request reports the
blocker and does not start replacement work. A missing tmux window alone does
not prove that detached processes stopped.

If the daemon lock blocks a local retry, `kontora retry` verifies that the
local daemon serves the same board before sending the request. If verification
or the request fails, the CLI does not fall back to editing the ticket file.

Offline retry only updates the ticket file. It cannot clear interrupted executions
and refuses if a launch is still reserved. Use a daemon-backed retry for
interrupted executions and paused command conditions.
With `auto_pick_up: false`, follow an eligible offline retry of executable work
with `kontora run TICKET_ID`. Daemon-backed retry queues dependency-ready work
even with automatic pickup off.

Queueing does not mean the run has started. Before preparing a replacement
worktree, the daemon checks any recorded failure shell and closes it if it can
verify the shell's identity. If the daemon cannot verify termination, the worktree
stays reserved. See [ticket terminal recovery](configuration.md#upgrading-ticket-terminal-recovery).

### `kontora workflow-restart TICKET_ID`

Requires a running daemon.

```sh
kontora workflow-restart TICKET_ID
```

`workflow-restart` starts a new execution at `entry` under the ticket's current
graph name. It does not change the pipeline assignment or migrate legacy state.
It resets visit and loop counters, but retains history, sidecar numbering and the
existing worktree. It invalidates old wait IDs. Earlier actions can run again;
restarting does not undo their effects or discard files. See
[Migrate a pipeline safely](workflow-migration.md) for rollback steps.
A restart at entry uses the same daemon cleanup as Retry. If prior work is
active or its termination is uncertain, the daemon reports the blocker and
refuses replacement. Use workflow restart when a changed definition can no longer
continue the saved execution.

```sh
kontora workflow-restart --from fix-review --preview TICKET_ID
kontora workflow-restart --from fix-review TICKET_ID
```

Use `--preview` with `--from NODE` to print the same plan without restarting.

`--from NODE` starts the new execution at `NODE` under the current definition.
The command prints the node's configured exits and applies the preview without
asking for confirmation. If the first node that runs differs from `NODE`, the
command shows it too. Earlier nodes are skipped, not marked complete. Loop
counters start at zero, so starting at a loop spends one repeat. The previous
execution stays in `graph_state.previous_executions`. The `graph_state.start_node`
field records where the new execution began. If the first node to run is an
agent with `handoff: previous`, the command warns that there is no earlier output
to pass.

The ticket must have a saved execution. The target can be an agent, artifact, check,
action, loop or wait. The daemon refuses any target that can reach a condition
without producing the result it needs. A path to a node that binds `delivery.commit`
or `previous.outputs` also needs a preceding work producer in the new execution.
For plugin `bindings`, every path to the consumer must take the configured producer
port in the new execution. Start at or before the producer. Unlike a restart at
entry, `--from` does not cancel a wait or clear recovery records. An active wait, queued
continuation, running probe or pending recovery record blocks the request.
Unresolved dependencies block a restart that would run an executable node.
If the daemon is too old for `--from`, the CLI reports that an upgrade is needed.
It does not restart at entry.

To select a node without resetting the execution, use [`set-stage`](#kontora-set-stage-ticket_id-stage_or_node).
Plannotator refuses both diff review and annotation for graph tickets. Upgrade all
CLI and daemon binaries sharing config or tickets together. Recovery
does not promise exactly-once shell or hook effects, host-power-loss durability,
or containment of arbitrary detached processes.

### `kontora release`

Both forms require a running daemon, locally or through `--url`. No offline fallback exists.
They print the accepted receipt ID. Use stable request/event IDs when retrying uncertain responses.

For a declared human wait, use **Release wait** in the live web ticket detail and enter a reason. The receipt confirms acceptance; check the recorded execution to see whether the graph advanced.

For a human or plugin wait, inspect current detail through `GET /api/tickets/{id}` or the TUI. Copy `graph_execution.execution_id`, `graph_execution.wait.id` and `graph_execution.revision` from the inspected state:

```sh
kontora release --execution-id EXECUTION_ID --wait-id WAIT_ID --revision N \
  --request-id APPROVAL_ID --reason "Approved" -- TICKET_ID
```

All five flags are required. Keep `--` before a ticket ID that starts with `-`.
For a plugin wait, also pass `--port PORT` before `--`, such as `--port pass` for
`github/checks`. The release template lists ports with outgoing edges. Omit
`--port` for human waits. A manual release cannot supply plugin `data`. If a later
node requires that result, the graph pauses before calling the node.

Send the request to the daemon that holds the ticket's claim. If you copied the
template from a remote `kontora view`, use the same daemon URL and authentication
options.

Use the original full ticket ID for retries. Identical retries return the stored
receipt; changing the port or any other request field under the same ID conflicts.
A new request with stale wait identity or revision fails. Refetch and inspect before deciding what to do.
A stage agent cannot release its own ticket.

For deployment evidence, supply no ticket or manual-release flags:

```sh
kontora release --repo /srv/projects/app --environment production \
  --rev "$DEPLOYED_COMMIT" --event-id "$DEPLOYMENT_ID"
```

All four flags are required. `--repo` must name a checkout on the daemon host,
not its `.git` or Git common directory. Use the ticket's captured worktree path.
`--rev` must be the full lowercase commit ID actually deployed (40 or 64 hexadecimal characters),
not `HEAD`, a branch, tag, or abbreviated hash. Capture that commit in the deployment process;
do not resolve a possibly changed `HEAD` afterward. Deployment release is refused from stage-agent context.

Kontora freezes the required worktree commit when a deployment wait begins.
Receipts match repository identity, exact environment, and equal/descendant deployed commits using local history.
Kontora does not fetch, merge or deploy. Unsupported Git options, missing objects,
and uncertain ancestry fail closed. Non-equal commits require complete, non-shallow history.
Historical receipts can satisfy waits registered later and multiple matching tickets.
They prove a deployment occurred, not what is currently deployed after a rollback.

Acceptance is persisted before acknowledgement. It does not promise an immediate agent start;
dependencies, capacity, ownership and recovery still apply. Existing daemon access controls apply;
shared-token or unauthenticated access is not verified named approval.
See [wait controls and persistence](tickets.md#durable-workflow-waits).

### `kontora cancel TICKET_ID` / `kontora done TICKET_ID`

Move the ticket to `cancelled` or `done`. The daemon stops any running agent and removes a clean worktree, but preserves uncommitted changes. The branch remains. Neither command commits or merges changes.

For an active graph wait, cancel invalidates wake authority and stops the probe.
`done`, ordinary moves, run, schedule and init cannot bypass the wait.
Delete and transfer require cancellation first. Workflow restart invalidates old wait IDs;
recovery requirements still apply.

### `kontora move TICKET_ID STATUS`

Sets ticket status directly without advancing the pipeline. Valid values are
`open`, `todo`, `paused`, `human_review`, `done`, `cancelled`, and any custom
status from `statuses:`. To reach a status by advancing to a graph end, see
[`skip`](#kontora-skip-ticket_id). For `archived`, use
[`kontora archive`](#kontora-archive-days-n).

If an `open` graph ticket still has an invocation, `kontora move TICKET_ID todo`
uses the local daemon for the selected board. The daemon checks that the prior
run stopped before it clears the invocation and queues the same visit.

### `kontora skip TICKET_ID`

For legacy lists, an intermediate skip sets the next stage to `todo`. Remote
and dashboard skips queue dependency-ready work even with `auto_pick_up: false`.
Local legacy skip only updates the file. After an intermediate local skip, use
`kontora run TICKET_ID` if automatic pickup is off. A final legacy skip marks
the ticket done without recording a successful run. Local legacy skip refuses
if a launch is still reserved or the running daemon may still own the execution.

For graphs, the owning daemon follows the `complete` port for an agent or the
`pass` port for a check. The daemon can skip an action or condition only if all
its ports lead to the same node. It cannot skip a wait, loop, or end node.
The destination must be executable or an `end`. Otherwise, use `set-stage` to
choose an executable node. You cannot skip to an action that requires
`delivery.commit`, `previous.outputs` or plugin `bindings`. Run the producer first.

A skip to an executable node queues dependency-ready work even with automatic
pickup off. A skip to an end applies its configured status and keeps the
worktree. Both destinations clear `scheduled_at` and `last_error`. Neither
records a run or a selected edge.

If the response is uncertain, inspect the saved node before trying again. A repeated skip can advance the graph again.

### `kontora set-stage TICKET_ID STAGE_OR_NODE`

Selects a named legacy stage or an executable graph node ID. It preserves status, attempt, and schedule. It does not retry or queue the ticket. A ticket already in `todo` remains eligible for pickup.

For graphs, only selecting the current executable visit is a no-op. Any other
selection creates a new visit in the same execution, even if the graph visited
that node before. The target does not need an incoming edge from the current
node. You cannot select a new visit at an action that requires `delivery.commit`,
`previous.outputs` or plugin `bindings`. A new selection clears earlier plugin results
from consideration. Use `kontora view TICKET_ID` to find node IDs and `kontora retry TICKET_ID`
to run a selection on a paused ticket.

Before `skip` or `set-stage`, pause running work or an armed workflow wait.
Wait for the agent or probe to stop and close any active Plannotator review.
Pause disarms the wait. The override that changes the node retires the wait.
The daemon refuses graph overrides while prior work or a wait transition remains
unresolved. Legacy `set-stage` can still update the file without a daemon when
no live work owns it.

### `kontora note TICKET_ID [TEXT]` / `kontora summary TICKET_ID [TEXT]`

Append a note, or set the ticket's summary. Positional text remains supported. Without text arguments, both commands read stdin and remove trailing LF characters. Put flags before the ticket ID: a word after it that names one of the command's flags is refused.

Prefer Pi's `kontora_note({text: string})` and `kontora_summary({text: string})` tools when available. Kontora's injected extension binds both tools to the current ticket, regardless of checkpoint settings. Tool restrictions still apply. Other agents and the dashboard assistant use stdin.

Native tools reject blank text, embedded NUL, and text above 32,768 UTF-8 bytes. They pass text literally to the CLI without a shell. Native payloads appear in process arguments, so use stdin for large or process-list-sensitive text.

For stdin submission, use a file-writing tool to create unique scratch files outside the repository. Submit the files with redirection:

```sh
kontora note TICKET_ID < /absolute/path/note.md
kontora summary TICKET_ID < /absolute/path/summary.txt
```

Replace `TICKET_ID` and each example path with the actual ticket ID and scratch path. Do not embed generated text in shell arguments or payload-bearing shell commands. Do not create the files with `echo` or `printf`. Redirection keeps shell syntax in the file from being evaluated.

If a launched submission fails or lacks acknowledgement, its write outcome may be unknown. Read the ticket before resubmitting; do not retry or switch methods automatically.

Notes trim surrounding whitespace and reject empty text. Adding or editing a note shifts headings outside fenced code only as needed to make the shallowest heading at least h3. Relative heading levels stay the same, capped at h6. Notes whose shallowest heading is h3 or deeper need no shift. Backtick and tilde fenced code stays unchanged; Kontora appends a closing fence if needed.

Outside fenced code, a line beginning with `# ` or `## ` at column zero ends the Notes section.

Outside fenced code, only date-led bold-only lines or lines matching the full `at · author · id` grammar open notes. The first `·` field must start with `YYYY-MM-DD` for the date-led rule. The full grammar permits empty `at` and author fields, plus optional `re:<id>` and `edited` flags. Other bold text, such as `**Verification:**`, stays in the note. When adding or editing note text, Kontora stores byline-like bold lines with outer `__` delimiters instead of `**`. Both render as bold.

Existing tickets are not migrated. Full-body writes do not normalize note text. See [Notes](tickets.md#notes) for the stored format.

Summaries preserve spaces and internal newlines; the command does not force them onto one line or truncate them. At stage completion, the daemon captures the summary on the ticket and its `history` entry. Stage capture cuts text above 4,000 bytes at a UTF-8 boundary and appends `\n[truncated]`. A new stage clears the ticket's summary.

| Flag | Description |
|------|-------------|
| `--author NAME` | Who the note is from. Defaults to `$KONTORA_AGENT`, which the daemon exports to every agent it spawns, and then to the config's [`author`](configuration.md#top-level-fields). |
| `--reply-to NOTE_ID` | The 4-character id of the note this replies to. One level only: replying to a reply is refused. |

These note flags must precede the ticket ID:

```sh
kontora note --reply-to NOTE_ID TICKET_ID < /absolute/path/note.md
```

### `kontora phase-complete TICKET_ID --completed TEXT --next TEXT`

Signals a boundary between two top-level ticket phases. Agents call it, not people. It appends one record to the sidecar named by `KONTORA_CHECKPOINT_FILE` and prints what the agent should do next; it reads no config and talks to no daemon.

| Flag | Description |
|------|-------------|
| `--completed TEXT` | The phase that just finished, e.g. `Phase 2: Expose the estimator`. Required. |
| `--next TEXT` | The phase to begin next. Required. |

The daemon sets `KONTORA_CHECKPOINT_FILE` only for runs whose agent has a positive `checkpoint_compaction_tokens`. Without it the command records nothing, prints that checkpoint compaction is off for the run, and exits 0, so an agent that calls it in an unrelated run is not derailed.

## Relations

A ticket carries two relation lists in its frontmatter. `deps` names the tickets it waits on, and the daemon will not run it until every one of them is `human_review`, `done`, `cancelled`, `archived`, or legacy `closed`. See [dependency-aware scheduling](tickets.md#dependency-aware-scheduling). `links` is a symmetric "related" list that means nothing to the scheduler.

All four verbs reject a missing ID and a ticket related to itself, and leave every file unchanged when they do. Repeating a call that has nothing left to do succeeds and writes nothing.

### `kontora dep TICKET_ID DEPENDENCY_ID`

Makes `TICKET_ID` wait on `DEPENDENCY_ID`. Only the dependent ticket is written; the reverse edge is derived when it is read. A dependency that would close a cycle is rejected, and the error names the cycle.

### `kontora undep TICKET_ID DEPENDENCY_ID`

Drops the dependency edge.

### `kontora link TICKET_ID TICKET_ID...`

Relates the first ticket to each of the others. It does not relate the others to each other.

Both sides of a link are written, and two markdown files cannot be written together. If the second write fails, the error names both tickets and says which one was already changed; running the same command again repairs the missing side.

### `kontora unlink TICKET_ID TICKET_ID...`

Removes the relation between the first ticket and each of the others, on both sides.

### `kontora ticket COMMAND`

These commands use the daemon and print JSON. In local mode they verify that the daemon serves the selected ticket store. Pass `--url` and `--token` for a remote daemon. IDs and source IDs must be exact; the CLI does not expand prefixes or try other sources.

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

- `sources` lists secondary sources. The primary source is always named `primary`.
- `lookup` searches metadata with `--scope all` or `--scope primary`. Use local `search` to match markdown or frontmatter with a regular expression.
- `detail` reads one ticket, including a primary ticket with the ID `archived`.
- `claim` requires the revision from the reviewed secondary detail. A stale revision or an occupied primary ID refuses the claim. The CLI does not refresh or retry.
- `archive` and `restore` affect one primary ticket. The daemon checks closed status and decides the restored status.
- `reparent` and `unparent` affect primary membership. A stale `--expected-parent` fails without clearing the newer parent. Older daemons without conditional unparent support cannot clear the parent through this command.

A stage agent cannot use these mutations on its own ticket. Dashboard assistant auto-approval does not cover them.

### `kontora template COMMAND`

These commands read [ticket templates](configuration.md#ticket-templates) from
the daemon. In local mode they verify that the daemon serves the selected ticket
store. Pass `--url` and `--token` for a remote daemon. Template IDs must be exact.

```sh
kontora template list --json
kontora template show --json implement-handoff
kontora template preview --path ~/projects/astra-l --input feature="Chat settings" implement-handoff
```

- `list` prints each template's ID, name, workflow and description.
- `show` prints the template with its inputs. The workflow's inputs come first, then the template's own. It also prints the template's group, its allowed projects and each input's default. `--json` prints them as `group`, `projects`, `defaults`, `workflow_inputs` and `template_inputs`.
- `preview` prints the ticket the template would create: the machine and board, workflow, status, target, warnings, blockers and the rendered brief. It takes the same `--path`, `--input`, `--input-file`, `--file`, `--status`, `--agent` and `--parent` flags as [`kontora new --template`](#create-from-a-template). It creates no ticket, checkout, upload or queue entry. `--json` prints the [preview response](api.md#template-tickets).

An older daemon without template preview makes the command fail. It does not fall back to ordinary creation.

### `kontora archive --days N`

Marks every `done` or `cancelled` ticket whose file has not been modified for at least N days as `archived`, which hides it everywhere while keeping the file. `--days` is required and must be positive. Local only.

| Flag | Description |
|------|-------------|
| `--days N` | Required. Age threshold in days, measured on the file's modification time. |
| `--dry-run` | List what would be archived and write nothing. |
| `--path PATH` | Only archive tickets for this repository path. |
| `--project NAME` | The same, by configured project name. |
| `--status STATUS` | Only archive one of `done`, `cancelled` or `closed`. |
| `-y`, `--yes` | Skip the confirmation prompt. Required when stdin is not a terminal. |

Apply uses only the candidates printed by the same invocation, including with `--yes`. If any candidate changes before the preflight, apply refuses before saving any ticket. A save error reports any tickets already archived; it does not roll them back. A separate `--dry-run` does not pin the candidates for a later invocation.

If the selected config's daemon is running, apply sends the reviewed tickets to it through [`POST /api/tickets/archive`](api.md#archive). The command checks the connection before it asks for confirmation. If the web API is disabled or the daemon serves another `tickets_dir`, stop the daemon to archive from disk. Without a daemon, apply writes the files itself and holds the daemon lock until it finishes. This does not cover daemons started from other config directories or external file sync.

Each ticket the sweep archives records `archived_from` (the closed status it held), `archived_at`, and `archived_by: sweep`. The web UI writes the same three when a ticket is archived by hand, so a swept ticket restores from its Archive view the same way.

## Inspecting a run

### `kontora logs [--stage NAME] [--run N] TICKET_ID`

Prints the agent's log. With `--stage`, a missing log does not fall back to another stage's log. Without `--stage` it shows the most recent one, falling back to the ticket's run history when there are no log files. Goes through the [pager](#environment-variables) when one is set and stdout is a terminal.

Use `--stage NAME --run 0` for the first retained occurrence of a stage. Exact run selection requires a daemon, including in local mode. Missing evidence and daemon responses that cannot confirm the exact stage and occurrence are errors; the CLI does not show the latest log instead.

Graph logs retain each invocation at `<node>.<visit-id>.<invocation-id>.log`,
with fallback to older visit logs. Probe diagnostics use `waits/<wait-id>/<poll-id>.log`
under the ticket's log directory; the wait projection includes the log reference and a truncated output excerpt.

Live raw stage logs captured through tmux are limited to 16 MiB (16,777,216 bytes) per file.
Kontora keeps the first bytes and drains later terminal output without writing it.
Existing bytes count toward the limit; capture truncates an oversized raw log to 16 MiB when it opens the file.
If capture encounters a file error, Kontora discards further raw output but continues draining the terminal.
For agents without structured sessions, configured failure patterns scan the full current attempt independently of the display log, including discarded bytes and retries.
A successful exit waits for the scan result; missing or incomplete scans fail the run instead of advancing it.
Structured-session error detection keeps its existing policy.
The limit does not cap structured session JSONL, activity sidecars, or logs materialized from session records after the agent exits.

### `kontora activity [--stage NAME] [--run N] [--json] TICKET_ID`

Prints one stage run's structured transcript: the agent's messages and tool calls, one per line. Falls back to the plaintext log for agents that write no session record. Needs a running daemon. An explicit `--run` requires `--stage`. With a stage and no run number, the default is occurrence zero.

`--json` prints the daemon response without a pager, including `source` and `stale` when present. Text output uses the [pager](#environment-variables) when one is set and stdout is a terminal.

### `kontora sessions [flags] TICKET_ID`

Prints the files behind the ticket's runs: by default the agent's own session
JSONL, which is the transcript another tool would read. Lists local runs in
history order, then files no row claims. Skips imported history.

| Flag | Description |
|------|-------------|
| `--stage NAME` | Only this stage, and the annotation runs that borrowed its name. |
| `--run N` | Only this run number within the stage (0 or greater). Drops the stage log and the unattributed files, neither of which has a run number. |
| `--logs` | Print the stage log paths in place of the session files. Combines with `--events`. |
| `--events` | Print the activity sidecar paths in place of the session files. Combines with `--logs`. |
| `--all` | Print all three for every run. |

The columns are stage, run, artifact, path, and, when there is something to say
about the row, a reason or a note. The path column holds `-` when nothing on
this machine matches, so a fourth-field filter in `awk` gives the files that
exist. In the run column, `-` marks the stage log, which is per stage, and `?`
marks a file no run claims, including the session of the stage running now.

```text
plan       0  session  /Users/a/.claude/projects/-Users-a-projects-kontora/2f1e0c7a-….jsonl
implement  0  session  /Users/a/.kontora/logs/kon-q88f/pi-sessions/implement/01JC9….jsonl
implement  1  session  /Users/a/.kontora/logs/kon-q88f/pi-sessions/implement/01JC9….jsonl  resumed: same file as run 0
implement  2  session  -  no session recorded (run predates session_ref)
review     0  session  -  session file missing: no /Users/a/.claude/projects/*/9a2c….jsonl
ship       0  session  -  agent "shell-runner" writes no session
```

Three things worth knowing about the rows:

- **A resumed run shares its file with the run it continued.** Claude's
  `--resume` and pi's `--session` both append to the existing JSONL, so one
  file can back several runs. The second row above says so rather than
  pretending the run has a file of its own.
- **A run that predates the `session_ref` field cannot be resolved back.** For
  those tickets the command falls back to what is still on disk: a Claude
  stage's last run is recovered from its session record, and a pi stage's
  transcripts are listed with `?` in the run column, because nothing says which
  file belongs to which run. The rest of such a ticket is gone for good: Claude
  runs other than the last of each stage, the run each pi file belongs to, and
  any run by an agent that is neither Claude nor pi.
- **A run is never dropped.** A row with no path prints the reason instead,
  because a missing row reads as "this stage never ran".

For legacy runs, `--logs` prints one row per stage: each run overwrites `<stage>.log`.
Graph log lookup retains invocation-qualified logs, with older visit-log fallback.
`--events` is per run.

Local only. Every path names a file on the machine that runs the command. In
remote mode the daemon's path either does not exist here or, if the caller runs
kontora too, holds another ticket's bytes.

### `kontora changes TICKET_ID`

Prints the commits on the ticket's branch and the per-file line counts against its base. Needs a running daemon. Uncommitted and untracked files are not included; inspect them in the ticket's worktree.

### `kontora stats [flags]`

Prints the figures the dashboard's Stats page shows: throughput, median cycle time, first-pass rate, and per-stage, per-agent and per-project breakdowns. Needs a running daemon.

| Flag | Description |
|------|-------------|
| `--range RANGE` | `1d`, `1w`, `30d`, `90d` or `all`. Defaults to `90d`. |
| `--project NAME` | Only count tickets for this configured project. |
| `--pipeline NAME` | Only count tickets for this pipeline. |
| `--json` | Print the daemon response as JSON. |

## Automations

`kontora automation` manages agent automations through the daemon API. It does not create tickets.
Every operation needs a running daemon, including local reads and schedule preview. There is no offline fallback to runtime storage.
An explicit `--url` works without a local configuration file.
Parent and child help work offline: `kontora automation -h` and `kontora automation update -h`.

Every child accepts `--config PATH`, `--url URL`, `--token TOKEN`, and `--operator-token TOKEN`.
The credentials default to `KONTORA_TOKEN` and `KONTORA_OPERATOR_TOKEN`, respectively.
The client sends bearer and operator credentials independently for HTTP and terminal connections.
Automation commands do not accept `--tickets-dir`.

`REF` is a full automation ID (`aut-` followed by 32 lowercase hexadecimal characters) or an exact configuration key.
Display names and abbreviated IDs are not accepted. Keys resolve through the active definition list, without ticket lookup.
For retained history after deletion, use the original full ID. A recreated key identifies a different definition.

Every child except interactive `attach` accepts `--json`. JSON stdout contains API objects, without status prose or request diagnostics.
List and history output preserve availability and pagination envelopes. Empty collections remain `[]`; unknown cost and statistics remain `null`.
`ls --json` prints the availability envelope when HTTP 200 reports unavailable storage.
The CLI explains the error on stderr and exits nonzero.
HTTP errors produce diagnostics and a nonzero exit without JSON stdout.
Human output distinguishes disabled automatic runs from a run's execution phase and unknown cost from zero.

### `kontora automation ls [flags]`

List definitions in key order, including their full IDs, enabled state, run phase, schedule, timezone, agent, and last outcome.

| Flag | Description |
|------|-------------|
| `--state STATE` | `all` (default), `enabled`, or `paused`. |
| `--query TEXT` | Case-insensitive substring across searchable definition fields. |
| `--project NAME` | Exact configured project filter. |
| `--agent NAME` | Exact agent filter. |

### `kontora automation view REF [flags]`

Show the complete specification and prompt, revision, schedule, event triggers, current and last runs, statistics, and cost coverage.

### `kontora automation new [flags]`

Create a scheduled definition in the daemon's YAML configuration. Automatic runs default to disabled.
Read the prompt from a local file or stdin with `--prompt-file -`.

```bash
kontora automation new \
  --name "Morning repository report" \
  --prompt-file ./report-prompt.md \
  --path /srv/projects/app \
  --agent claude \
  --schedule "0 9 * * 1-5" \
  --timezone Europe/Berlin
```

| Flag | Description |
|------|-------------|
| `--name NAME` | Required display name. |
| `--prompt-file FILE` | Required local file containing the Go prompt template; `-` reads stdin. |
| `--path PATH` | Required repository path on the daemon host. |
| `--agent NAME` | Required configured agent name. |
| `--schedule SCHEDULE` | Required numeric five-field cron or whole-minute interval, such as `30m`. Minimum: `1m`. |
| `--key KEY` | Lowercase kebab-case configuration key. Derived from the name when omitted. |
| `--model MODEL` | Optional model override for a supported agent. |
| `--timezone ZONE` | IANA timezone; defaults to `UTC`. |
| `--workspace MODE` | `worktree` (default) or `repo`. |
| `--overlap POLICY` | `skip` (default), `queue`, or `replace`. Queue keeps one pending run. |
| `--timeout DURATION` | Positive run timeout; defaults to `30m`. |
| `--bot-id ID` | Attach a bot profile. |
| `--unattended` | Grant supported board writes to future attached runs. Defaults to false. |
| `--enabled` | Enable automatic runs; defaults to false. Use `--enabled=false` to set false explicitly. |
| `--request-id ID` | Stable request identity for retries. Generated once when omitted. |

### `kontora automation update REF [flags]`

Change only explicitly supplied fields. The CLI fetches the definition, merges your changes, and submits the complete specification.
Accepts all specification flags from `new` except `--key`: `--name`, `--prompt-file`, `--path`, `--agent`, `--model`,
`--schedule`, `--timezone`, `--workspace`, `--overlap`, `--timeout`, `--enabled`,
`--bot-id`, and `--unattended`. Use `--bot-id ''` to detach a bot. Changing the
attachment clears the unattended grant.
At least one field is required. `--model ''` clears the override; `--enabled=false` disables automatic runs.
Use `--schedule ''` to remove a schedule if event triggers are already set.
Update preserves event triggers. Edit them in the [daemon configuration](automations.md#event-triggers) or through the API.
The key is immutable. Update does not accept `--request-id`.

`--revision N` sets a positive expected revision. Without it, the CLI uses the fetched definition's revision.
Delete, pause, and resume use the same revision policy.
A stale revision fails without an automatic retry or overwrite. Inspect the current definition before deciding whether to repeat the change.

```bash
kontora automation update morning-report --model '' --enabled=false
kontora automation update morning-report --prompt-file - < ./revised-prompt.md
```

### `kontora automation duplicate REF [flags]`

Copy the specification, including event triggers, into a new definition. Automatic runs default to disabled, even if the source is enabled.
Accepts `--name NAME`, `--key KEY`, `--enabled`, and `--request-id ID`.
The default name is `<name> (copy)`; the server derives the key when omitted.
Retry with unchanged source inputs and the same request ID. Changed inputs under that identity must remain a conflict.

### `kontora automation delete REF --yes [flags]`

Delete the definition and request termination of unfinished work. Historical runs and logs remain.
`--yes` or `-f` is required before any deletion request. Accepts `--revision N`.
JSON confirmation contains the resolved `id` and `deleted` status.

### `kontora automation pause REF [flags]`

Disable schedules and event triggers without cancelling accepted runs. Manual runs remain available while paused.
Accepts `--revision N`.

### `kontora automation resume REF [flags]`

Enable schedules and event triggers without replaying missed slots or events. Accepts `--revision N`.

### `kontora automation run REF [flags]`

Request a manual run, including while paused. Accepts `--request-id ID` and `--input-file FILE`.
The optional file must contain one JSON value and be at most 64 KiB. Use `--input-file -` to read standard input.
The returned phase, outcome, and result describe the accepted request, not proof of completion.
Overlap policy can queue or skip the request.

Creation, duplication, and manual runs print a request ID to stderr before sending. Manual runs also print the resolved full automation ID.
After an uncertain response, retry with the same automation ID, request ID, and input. The CLI does not retry mutations automatically.
An explicit `--request-id` on `run` requires the original full automation ID, never a key.
This prevents a retry from launching a recreated definition with the same key.

```bash
kontora automation run aut-0123456789abcdef0123456789abcdef \
  --request-id report-2026-11-11 --input-file ./input.json
```

### `kontora automation stop REF --run N [flags]`

Request termination of the specified positive run number. The command never switches to another current run.
A returned `stopping` or `recovery_required` phase does not prove termination. Inspect the returned phase and outcome.

### `kontora automation runs REF [flags]`

Read one page of history. `--offset N` defaults to `0`; `--limit N` defaults to `20` and accepts `1` through `200`.
Rows include run number, trigger, phase, outcome, timestamps, result, exit codes, and nullable cost.
New runs can shift offset pages; pagination does not promise a snapshot.
Use the original full ID for a deleted definition.

### `kontora automation logs REF --run N [flags]`

Read composed logs for a positive run number. Human output includes timestamp, source, kind, and text.
`--json` prints structured logs. `--raw` prints the endpoint's text unchanged, without styling, paging, or status prose.
`--raw` and `--json` are mutually exclusive. Raw logs are composed text, not the original terminal capture.
Use the original full ID to read retained logs after deletion.

### `kontora automation preview --schedule VALUE [flags]`

Show the server's schedule description and four future occurrences, using the daemon's clock.
`--timezone ZONE` defaults to `UTC`. Preview does not change configuration and has no offline mode.

```bash
kontora automation preview --schedule '0 9 * * 1-5' --timezone Europe/Berlin
```

### `kontora automation terminal REF --run N [flags]`

Inspect server-resolved terminal metadata for a positive run number. The server controls terminal eligibility and identity checks.
This command does not attach or construct a local tmux target.

### `kontora automation attach REF [flags]`

Attach read-only to the current run. `--run N` selects an exact positive run number; `--rw` enables input.
With `--run`, the client does not require a live definition, so retained IDs can reach eligible terminals after deletion.
The daemon resolves and verifies the saved terminal target. Queued, completed, or unavailable runs have no attachable terminal.
This command is interactive and has no `--json` flag.

See [Automations](automations.md) for results, overlap, and recovery.

### `kontora attach [--rw] TICKET_ID`

Local attach accepts verified running terminals and retained failure shells. It
does not require the web API. Remote CLI attach requires a running ticket and
streams the terminal through the daemon. Both modes are read-only unless you pass
`--rw`.

In local mode, omit the ticket ID to open a picker. The picker may list a retained
failure shell after the agent has released its slot. Kontora refuses to attach
if it cannot verify the recorded window, even if a window with the same name
exists.

`kontora attach [--rw] AUTOMATION_ID` attaches to the automation's current run using its full ID (`aut-` followed by 32 lowercase hexadecimal characters).
The daemon resolves and verifies the saved terminal target. Arbitrary session names are not accepted.
A queued, completed, or unavailable run has no attachable terminal.
Top-level `attach` also accepts `--operator-token TOKEN`, defaulting to `KONTORA_OPERATOR_TOKEN`.
Use `kontora automation attach REF --run N` to select an exact run or use a configuration key.

### `kontora review TICKET_ID` / `kontora annotate TICKET_ID`

Kontora refuses both [Plannotator](https://plannotator.ai) commands for graph tickets. Use `kontora changes TICKET_ID` to inspect committed changes instead.

For other tickets, `review` opens the diff in `human_review` and `annotate` opens the ticket markdown in `open`. The window opens on the daemon host, even in remote mode.

## Artifact commands

`kontora artifact` works offline without a daemon. Use `--dir` for local work.
Otherwise, the commands that write or check files use `KONTORA_ARTIFACT_DIR`.
See [Artifacts](artifacts.md) for a complete example and the source-only viewer.

### `kontora artifact list [NAME|STYLE|library]`

List the catalog version, templates, specialized examples, formats, styles, components and motion patterns.

- `kontora artifact list feature-overview` shows how to try the main example, including the keyboard controls and narrow layout.
- `kontora artifact list recovery-replay` shows a specialized example of `scenario-simulator`.
- `kontora artifact list blueprint` shows the art direction for one style.
- `kontora artifact list library` prints the HTML and TSX examples and the motion reference.

### `kontora artifact gallery [--dir PATH]`

Write `gallery.html` with the bundled examples and print its path. This replaces
any previous gallery in that directory. The gallery does not load ticket data.

### `kontora artifact init [--dir PATH] NAME`

Create `source.html` from a template, specialized example or `presentation-deck`. The command refuses to overwrite
an existing source. Replace the sample data before submitting a page.

### `kontora artifact build [--dir PATH] [--runtime NAME] [--style NAME] [--title TEXT] [SOURCE]`

Compile `SOURCE` or the output directory's `source.html`. The default runtime,
`auto`, selects `html` if the first nonblank character is `<`. Otherwise it
selects `react`, which expects a TSX component with a default export. The
style defaults to `native`. In an artifact node, the build uses the resolved
node title from `KONTORA_ARTIFACT_TITLE`. If you supply `--title`, it must match.
Outside a workflow, the title defaults to `Artifact`.

The command replaces `page.html` and prints one JSON document entry with
`title`, `kind`, `path` and `sha256`. Building does not submit a result.

### `kontora artifact check [--dir PATH] [--runtime NAME] [--style NAME] [SOURCE]`

Recompile with the same source, runtime and style. Fail if the bytes differ
from `page.html`. The command does not run the page, check types or verify
interactions and layout.

## Supervised results

<a id="kontora-supervisor-command"></a>
### `kontora supervisor COMMAND`

Runs one operation for the current epic supervisor turn: `inspect`, `create`,
`set-base`, `start`, `retry`, `takeover` or `publish`. It works only inside a turn,
with the credential Kontora supplies in `KONTORA_SUPERVISOR_URL` and
`KONTORA_SUPERVISOR_TOKEN`, and only on the epic's own children. Every write needs
`--request-id`; repeating a request with the same ID returns the first result.
Run `kontora skills show cli "kontora supervisor"` for flags and rules.

### `kontora publish-review --markdown report.md [--image shot.png] [--repo owner/repo --pr 123]`

For projects with `review_evidence: true`, a legacy agent can stage one report when Kontora sets `KONTORA_REVIEW_STAGING_FILE`. Use paths relative to the worktree. Repeat `--image` for up to four PNGs. Keep the files until the run ends. `staged` means Kontora received the paths. Only a successful run can publish the report.

```sh
kontora publish-review --markdown out/review.md --image out/after.png --repo example/project --pr 42
```

Supply `--repo` and a positive `--pr` together or omit both. No ticket ID, daemon token or upload is needed. A fresh launch after a refused resume gets a new staging file. Only the selected launch can publish.

For graph agents, use `kontora result` instead. In a `complete` result's [delivery outputs](#delivery-outputs), mark the report document with `"kind":"review"` and list screenshots as local PNG artifacts. Without that marker, Kontora selects a single unambiguous `.md` or `.markdown` path. To associate a PR, include `outputs.pull_request` with a URL like `https://github.com/example/project/pull/42`. Kontora never guesses from prose or a branch.

Both paths share the [review limits](configuration.md#review-evidence). A missing or invalid optional report doesn't change the run outcome. Normal result validation still applies.

### `kontora result [--input-file /absolute/path/result.json] TICKET_ID`

Submit the current invocation's terminal result. Without `--input-file`, read JSON
from stdin. Put flags before the ticket ID. This command requires daemon-supplied
invocation context; outside a bound invocation it fails rather than succeeding as
a no-op. Do not set these variables yourself or use another invocation's context.
The daemon binds result variables after configured agent environment merging.

```json
{
  "outcome": "blocked",
  "summary": "Required native-device evidence is unavailable.",
  "next_step": "Provide device access or explicitly change the proof-first requirement."
}
```

Version 1 accepts only `outcome`, `summary`, and optional `next_step`.
Graph agent nodes use version 2, or version 3 when `wake` is configured, and additionally accept `verdict`. A complete
result must include a declared verdict when the node defines `verdicts`;
undeclared verdicts are refused. For example:

```json
{"outcome":"complete","summary":"Review found required fixes","verdict":"changes_requested"}
```

This completes the review node; it does not mean the ticket is accepted. A
condition can compare the verdict and follow an explicit rework loop. Graph
agents require reports by default, independently of epic membership. An agent
without `verdicts` or `wake` can use [`completion: exit_code`](configuration.md#workflow-graphs).
The fallback applies only to a live run with a confirmed normal stop and
successful safety checks. Kontora must have observed neither a report nor a
pending question. An invalid, unreadable, or previously observed report prevents
fallback. Kontora refuses exit-code nodes for children of activated epics.
Check nodes use observed process exit codes instead of agent results. Invocation,
workflow execution, visit and fingerprint identity come from daemon-bound
context, never user payload fields.

Versions 1 and 2 accept outcomes `complete` and `blocked`. Version 3 also accepts
`waiting`, with a typed `wait` object. Version 4 is for epic supervisor turns. It
accepts `yield` (with `next_step` and a `question` object, a `children` array, or
both), `complete` (with an `evidence` object) and `blocked`, and forbids `verdict`
and `wait`. See [`kontora supervisor`](#kontora-supervisor-command). `summary` must be nonblank;
`blocked` and `waiting` require nonblank `next_step`. Waiting forbids `verdict`,
and other outcomes forbid `wait`.
Payloads must be valid UTF-8 JSON, at most 32 KiB, with no NULs, duplicate or
unknown fields, invalid Unicode, or trailing content. Field names are case-sensitive.
Incompatible context versions are rejected. Invocation identity is not a payload
field. Use a file-writing tool to create a unique scratch file outside the repo,
then submit it; do not interpolate generated JSON into shell commands.

Pi also exposes `kontora_result({outcome, summary, next_step?, verdict?, outputs?})`,
independently of checkpoint compaction. It submits through the CLI without a shell
and checks the acknowledgement. The CLI accepts identical resubmissions. A
conflicting submission cannot replace the first result. A late result cannot
finalize a replacement invocation. Notes, summaries, final prose, question
markers, and phase checkpoints are not terminal results.

#### Report a stage failure

When the stage failed and Kontora should apply its failure policy, submit:

```json
{"outcome":"failed","summary":"The migration still fails on an empty database."}
```

Only supervised list steps and graph agents can report `failed`, including
agents with `completion: exit_code`. Supply only `outcome` and a nonblank
`summary`. Omit `next_step`, `verdict`, `outputs` and `wait`. Use `blocked`
for required intervention. For an expected review decision, use `complete`
with the declared verdict.

After runner checks pass, Kontora applies `on_failure` or follows the graph's
`failed` edge even on exit 0. Without that edge, the graph pauses at the same
visit. Ordinary list steps still signal failure with a nonzero exit.

#### Delivery outputs

A `complete` result can include `outputs` for a graph agent (version 2 or 3)
or an in-place follow-up (version 2). Kontora records follow-up reports separately.
They cannot supply [workflow inputs](configuration.md#plugin-workflow-inputs).
Omit `outputs` if there is nothing verified to report. Use a single object for
`commit` and `pull_request`. Each other kind is a nonempty ordered list of
objects. Omit unused kinds and optional fields. All entry fields are nonblank
strings. If any entry is invalid, Kontora rejects the entire result.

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

```json
{
  "outcome": "complete",
  "summary": "Verified the pull request, test run, and report references.",
  "outputs": {
    "commit": {
      "sha": "bd1234567890abcdef1234567890abcdef123456",
      "subject": "Record delivery references"
    },
    "pull_request": {
      "url": "https://github.com/example/project/pull/42",
      "base_branch": "main",
      "head_branch": "feature/change",
      "head_sha": "bd1234567890abcdef1234567890abcdef123456"
    },
    "ci": [{
      "name": "Tests",
      "url": "https://ci.example.org/runs/42",
      "sha": "bd1234567890abcdef1234567890abcdef123456",
      "status": "passed"
    }],
    "documents": [
      {"title": "Review notes", "path": "out/review.md"},
      {"title": "Test report", "url": "https://docs.example.org/reports/42"}
    ]
  }
}
```

Use a single-line commit subject, valid Git branch names, and full Git SHAs
(40 or 64 hex digits). Use the revision the provider tested or published.
A pull request URL must have the form `https://github.com/OWNER/REPO/pull/NUMBER`.
`head_sha` records the pull request head when checked, not the eventual merge
commit. For a push, `repository` is the destination repository's HTTPS URL, not
a local remote name.

CI status is a snapshot: `queued`, `running`, `passed`, `failed`, `cancelled`,
`skipped`, or `other`. A completed inspection can report a failed CI run.
Use 64 hex digits for `sha256`.

Use RFC 3339 for `expires_at` and `deployed_at`, with uppercase `T` and either
uppercase `Z` or a numeric offset. Fractional seconds are allowed. Leap seconds
are not supported.

URLs can point to any provider unless the field requires a GitHub pull request.
Use absolute HTTPS URLs with a host and without credentials or query strings.
Omit signed or secret-bearing links rather than editing them. Local `path`
values must be clean, slash-separated paths relative to the worktree without
traversal. Kontora never opens a reported URL.

[Artifact nodes](configuration.md#artifact-nodes) reserve `kind: kontora-page-v1`.
A complete version 2 result must supply exactly one `outputs.documents` entry
from `kontora artifact build` and no other outputs. `kontora result` must copy
and verify `page.html` from `KONTORA_ARTIFACT_DIR`. The board lists these pages
under **Artifacts**, separately from ordinary delivery files.

For ordinary files, `kontora result` copies each `artifacts` or `documents` entry that names a
regular file inside the worktree before it publishes the result, so the file
stays available after the worktree is removed. The worktree is the one
`KONTORA_RESULT_WORKTREE` names. A copy is at most 100 MiB, and one result
keeps at most 250 MiB. There is no limit for a ticket or a board; deleting the
ticket removes its copies. A missing path, a directory, a symbolic link that
leaves the worktree or a file over the limit stays a reference only. If an
artifact declares `sha256` and the file's bytes differ, the whole result is
rejected. The captured bytes come from the agent: the agent runs the command
and controls its environment, and a hard link can name a file outside the
worktree. Kontora checks only that the bytes it serves are the bytes that were
copied, not where they came from or whether they are safe. The copy sits next to the result file under `logs_dir`, so the
command still needs no daemon. The acknowledgement then includes
`captured_files`. Resubmitting the same result keeps the first copy. When the
daemon accepts the result, it checks each copy again and lists it in the run's
`history[].captures`. A daemon older than this version passes no worktree and
nothing is copied.

Kontora records outputs in `history[].outputs` in ticket detail and
`kontora view --json` only after successful finalization. Outputs belong to the
invocation that reported them. The [Done badge](api.md#ticket-branch-fields) can
use a saved `commit` or `pull_request` from the current workflow execution. A
[GitHub checks wait](plugins.md#wait-for-the-pushed-commit) with
`commit_source: delivery` selects its commit from those fields in the preceding
work producer's report, even across artifact nodes. Neither feature uses the output lists.

Reporting does not authorize writes or trigger publication. A deployment output
records a past observation and cannot replace the receipt needed to release a
deployment wait.

On resume or retry, check for existing delivery work before repeating a write.
For the same invocation, the CLI ignores JSON object key order when comparing
reports. Changing list order changes the result and conflicts with the first
accepted submission.

In the web UI, **Deliverables** lists outputs from completed runs, including
runs from previous executions. Find it on **Overview** for active tickets,
**Summary** for archived tickets, and **Ticket** on phones. Each item shows the
latest run that reported it.

On desktop and on archived tickets, open **Workflow** and select a node to see
its outputs for the displayed execution. For active tickets on phones, open
**Workflow graph**, then expand **Full trace and runs** to see each run's outputs.

Select a shortened SHA to copy the full value. If copying fails, select the value
in the **Full SHA** field. Pull request links open GitHub. The web UI does not
check GitHub for updates.

Deliverables also lists `artifacts` and `documents`, newest run first; an item
from an earlier workflow execution says so. A captured image (PNG, JPEG, GIF,
WebP) or video (MP4, WebM) shows a preview, and every captured file has a
**Download** link. A path without a capture is shown as text and never read. A
reported URL is a link you open yourself; the page never requests it. Imported
history and tickets from a secondary folder show no previews or downloads.

Activated epic supervisor turns and their children, including rework, must report.
Non-graph passive-epic children and unrelated tickets, annotations, and
assistant-only runs retain their existing result requirements. `complete` means the assigned current
stage is complete, not the whole ticket or human acceptance. Review completion
can still leave fixes for later stages. Fixture work is not complete if the
stage still requires production foundations or other acceptance evidence.

Before reporting `blocked`, try permitted fixes and finish independent work. If
a reply could unblock required work, ask one concrete question through an
enabled live tool and wait within the stage deadline. If no reply channel
exists or the obstacle remains, report `blocked` in either completion mode.
The summary explains what you tried. `next_step` says what would let the work
resume. A live question holds a worker slot and does not extend the deadline.
See [live question limits](workflow-migration.md#live-questions-during-the-trial).

After runner checks pass, a graph agent's `blocked` result follows its
[optional `blocked` edge](configuration.md#workflow-graphs). Without that edge,
the result pauses the same visit. An invalid graph report pauses the visit. A
missing required graph report also pauses it unless the exception below applies.
In a non-graph supervised run, a valid `blocked` result pauses the stage. A
clean exit with a missing or invalid required report also pauses it. If Kontora
observed a report that later disappeared, the stage pauses regardless of exit
code. These pauses keep the worktree and do not spend a retry or enter `back`.
Otherwise, a normal nonzero exit without a provider error follows the legacy
step's `on_failure` policy.

If Pi reaches its output limit without text or a tool call, check `history` in
`kontora view --json ID`. Look for `run_outcome: failed`, `exit_code: 0` and
an `outcome_reason` that mentions the output limit.

An eligible [Pi output limit](configuration.md#pi-output-limits) or
[Claude dropped stream](configuration.md#claude-dropped-streams)
follows `on_failure` in a list or `failed` in a graph, even on exit `0`.
Without a `failed` edge, the graph pauses at the same visit. Kontora must confirm
that the live pipeline agent stopped. The report must be absent and Kontora
must never have observed it. Kontora closes report submission for that
invocation before applying the failure policy. An exit-code node still
requires a normal exit. A retry reuses the worktree. Kontora does not promise to resume the conversation.

A complete report cannot override execution or provider failures, hooks, or
epic child validation.

The daemon owns lifecycle transitions. Do not mark your own ticket done. See
[recovery](configuration.md#supervised-recovery) for interrupted runs and
[Epics](tickets.md#epics) for questions and approval rules.

Upgrade `kontora` CLI readers and writers first. Verify that every agent's launch
environment resolves the upgraded binary before starting the new daemon. The
new daemon advertises the new list keys even with old stage prompts. Older result
validators reject those keys. Update configured stage prompts last, between
workflow runs. Stage prompts are part of the workflow fingerprint, and parked
waits cannot adopt a changed fingerprint.

Before rolling back, back up ticket files that contain the new output lists.
An older daemon can read those tickets but silently drops the lists when it
rewrites their history.

Verify the effective Pi and Claude instructions before enabling autonomous local
commits. Do not use rollout to restart live epics or migrate existing ticket state.

### `kontora resource [--slots N] [--timeout DURATION] NAME -- COMMAND [ARG ...]`

Limit concurrent use of a local resource across worktrees. For example, run
`kontora resource --timeout 5m ios-simulator -- ./test-ui` only for the test
command, so other tickets can still compile. Do not wrap a command that
already takes the same lock.

The default pool has one slot. Use the same `--slots` value (1 to 64) for
all clients of a pool. Names start with an ASCII letter or digit and contain
up to 64 ASCII letters, digits, `_` or `-`. Each slot uses an exclusive
`flock` on `~/.kontora/resources/NAME/slot-N.lock`, numbered from zero.
Do not remove the files while clients use the pool. The command replaces
Kontora and inherits the lock descriptor. Use a foreground command that
keeps inherited descriptors open. The last process to close the descriptor
releases the slot, including any descendants that inherit it.

This command always runs locally. It does not read the config or contact the
daemon. Queueing counts against the current stage deadline. The default wait
is 15 minutes. `--timeout 0` tries once. A queue timeout exits 75 without
starting the command. Once started, the command determines the exit status.

### `kontora wait`

Publish a terminal waiting result for a wake-enabled graph invocation:

```sh
kontora wait --check 'test -f DONE' --poll 10m \
  --deadline "$DEADLINE" --next "Read the collected data and report the result."
kontora wait --until "$VERIFY_AT" --next "Repeat the production checks."
```

No ticket argument is accepted. The command derives ticket, invocation, result path,
workflow execution, visit, fingerprint, and wake policy from daemon-bound environment.
It needs no ticket lookup, config, daemon connection, or lifecycle write permission.
Do not set invocation variables yourself. `KONTORA_RESULT_VERSION` must be `3`.

- Pass exactly one of `--check COMMAND` and `--until TIME`. The value must not be blank. Do not repeat `--check`.
- Checks require positive `--poll DURATION` and absolute `--deadline TIME`.
- Timers reject `--poll` and `--deadline`.
- `--next TEXT` is required and nonblank.
- Optional `--summary TEXT` replaces the default timer/check summary.

Poll intervals use Go durations, such as `10m`, not `d` or `w` units.
Times use RFC 3339 with a timezone; fractional seconds are supported.
Expired times remain valid requests; the daemon applies timer/deadline precedence.

The equivalent version 3 payload for `kontora result` is:

```json
{
  "outcome": "waiting",
  "summary": "Waiting for data.",
  "next_step": "Read the collected data and report the result.",
  "wait": {
    "kind": "check",
    "command": "test -f DONE",
    "poll": 600000000000,
    "deadline": "2099-09-01T07:00:00Z"
  }
}
```

`wait.kind` is `check` or `timer`. A check requires only `kind`, `command`,
positive `poll`, and `deadline`; a timer requires only `kind` and `until`.
JSON `poll` is a Go `time.Duration`: integer nanoseconds, not a string, fraction,
or exponent. Times are RFC 3339 strings. Unknown, duplicate, null, wrong-kind,
and incorrectly typed fields are rejected.

Pi exposes `kontora_wait({check?, poll?, deadline?, until?, next, summary?})` only for version 3.
Its `poll` and time parameters are strings in CLI format. It shares terminal-publication
exclusion with `kontora_result`; successful publication prevents later tool calls.
Publication acknowledges the immutable result, not a committed suspension.
The daemon must confirm successful execution and required hooks before parking.
A conflicting terminal result cannot replace the accepted one.

After commitment, an agent stays at the same executable visit. Timer, readiness,
error or deadline starts a fresh invocation with frozen wake context and continuation instructions.
This consumes neither failure retry nor loop allowance. Wait probe commands must
be trusted and safe to repeat. They run with the daemon's permissions, without a sandbox.
See [configuration and probe outcomes](configuration.md#durable-waits).
Upgrade sharing clients and daemons before wait configuration, result v3, or state v2.
Existing no-wait fingerprints and v1/v2 result contracts remain compatible.

## Analysis

### `kontora estimate-compaction [flags]`

Projects token savings from checkpoint compaction by replaying completed Pi session traces. Read-only: it scans JSONL files and writes nothing. Local only.

| Flag | Description |
|------|-------------|
| `--logs-dir PATH` | Path to the logs directory. Defaults to the config's `logs_dir`. When provided, the config file is not required. |
| `--stage NAME` | Pipeline stage to analyze. Defaults to `implement`. |
| `--thresholds LIST` | Comma-separated token thresholds to evaluate, e.g. `100000,150000,200000`. Defaults to `100000,125000,150000,200000,250000`. |
| `--top N` | Number of top sessions to include in the report. Defaults to `20`. |

The report includes:

- Coverage includes scanned and eligible sessions. It also counts `branch_summary`, `no_usage`, `unreadable`, `broken_chain`, `has_compaction`, and `live_resume` exclusions. A session is treated as live when a resume marker identifies it or its latest recorded activity is less than 15 minutes old. This check uses timestamps inside the JSONL, so copying old sessions does not mark them as live.
- Calibration shows the summary ratio, summary output tokens, and post-compaction context. Each statistic includes its sample count and low, median, and high values. Without a usable post-compaction sample, the report prints no token-reduction figures.
- Scenarios show projected compaction counts and raw-token reductions for `CAL P25`, `CAL P50`, and `CAL P75`. These labels are calibration percentiles, not reduction bounds. `CAL P25` uses smaller summaries and post-compaction contexts and usually projects the largest reduction; `CAL P75` uses larger values and usually projects the smallest. The scenarios replay the recorded call sequence. They do not predict changed agent behavior.
- Top sessions rank session files by projected median raw-token reduction at the lowest requested threshold. Each row includes the ticket, stage, and session filename so retries remain distinguishable.
- Limits state why the report does not estimate implementation quality or cost. They cover changed tool calls, cache identity, and pricing.

Example:

```text
kontora estimate-compaction \
  --stage implement \
  --thresholds 100000,125000,150000,200000,250000 \
  --top 20
```

## Daemon and configuration

### `kontora start [flags]`

Runs the daemon in the foreground. Only one instance per config directory: a second one exits on the file lock. Local only.

| Flag | Description |
|------|-------------|
| `--address HOST` | Single web server bind address. Overrides `web.host` or `web.listen_hosts`. |
| `--port PORT` | Web server port, overriding `web.port`. |
| `--pocket-id-config PATH` | Enable native Pocket ID browser sign-in with an absolute path to the [private Pocket ID config file](configuration.md#pocket-id-config-file). Overrides `pocket_id`. |

The daemon reads a [web token file](configuration.md#web-token-file) only at
startup. It skips the read if the listener is disabled or a nonblank
`KONTORA_WEB_TOKEN` overrides the file. Restart the daemon to apply a new token.

Native sign-in requires an enabled web listener and one HTTPS board hostname
in `web.allowed_hosts`. The public HTTPS route must use port 443. The daemon
can listen on a different port. Native sign-in cannot run with restricted
authority mode or bb embedding (`web.bb_origin`). Restart the daemon to apply
updated Pocket ID credentials. Omit both `pocket_id` and `--pocket-id-config`
for legacy shared-token or OAuth2 Proxy setups.

### `kontora setup [--agent | --recipe NAME]`

All setup modes are local-only. Plain `setup` runs the interactive wizard to write a fresh config. `setup --agent` prints a brief for a coding agent without writing a config. The brief describes the schema the installed version accepts.

`setup --recipe NAME` prints only the named YAML fragment to stdout. Choose `implement-review`, `plan-only`, or an opt-in graph: `implement-test-review`, `review-pages` or `plan-page`. Preview needs no terminal and does not read or edit the config, create tickets, or start work. Do not combine `--recipe` with `--agent` or `--config`.

`review-pages` generates a walkthrough and a recovery replay after review. Releasing its human wait allows a local commit. `plan-page` generates a plan and one proposal page, then stops at `human_review`. See [Artifacts](artifacts.md#add-two-pages-to-a-workflow) for the review branches and an example graph.

Before merging `implement-test-review`, simulate or preflight with `--recipe`. After merging, preflight with `--config FILE --pipeline NAME`. Verify the real test command separately; neither mode runs it.

Replace `YOUR_AGENT` with a configured agent name in each step, agent node or artifact node. Create `stages:` or `pipelines:` if absent. Otherwise, copy only the recipe entries under each key. Keep existing entries and rename any colliding recipe entry, updating any references to renamed stages. Keep one YAML document and run `kontora doctor`. See [Adding a starter recipe](configuration.md#adding-a-starter-recipe).

For `implement-test-review`, replace the `tests` node's fail-closed `exit 2` and the repair prompt's `YOUR_TEST_COMMAND` with the same trusted test command for the target repository. Use exit `0` for pass, `1` only for repairable test failures, and another nonzero exit for other failures. The recipe is not installed by the wizard or Docker and does not change any defaults. Create a draft from the target repository (or pass `--path`), explicitly selecting the pipeline or its new name:

```sh
kontora new --status open --pipeline implement-test-review "Try the test-and-review graph"
```

The draft does not queue work. For a real run, inspect the draft, commands, hooks, and agent permissions before `kontora run TICKET_ID`. The loop can enter `repair` twice per execution. Retrying the same visit does not spend another repeat. A normally completed check with an exit other than `0` or `1`, an accepted agent failure, `changes_requested`, repair-budget exhaustion, or wait timeout routes to `inspection` (`paused`). Ordinary Retry cannot leave an end node. Launch errors, interruptions, and invalid agent reports can pause at the current visit.

An `approved` agent verdict parks the ticket at a 24-hour human wait, blocking dependents. **Release wait** permits continuation to `handoff` (`human_review`), which resolves the dependency and retains the worktree. Neither release nor the agent verdict approves a particular diff or authorizes publication. The recipe prompts prohibit commits, pushes, and PRs; prompts do not isolate the filesystem or restrict tool permissions.

### `kontora workflow-simulate`

```sh
kontora workflow-simulate --recipe implement-test-review --scenario scenario.json
kontora workflow-simulate --recipe implement-test-review --preflight
kontora workflow-simulate --config /path/to/config.yaml --pipeline implement-test-review --preflight
```

Use `--recipe implement-test-review` to simulate the built-in graph with a synthetic agent.
For `review-pages`, `plan-page` or your own graph, supply the merged config with
`--config FILE --pipeline NAME`. Choose exactly one mode: `--scenario FILE` or
`--preflight`. The command is offline even with `KONTORA_URL` set. It never runs
agents, checks, condition commands, hooks, or Git. It does not contact the daemon
or create a config, tickets, worktrees, or logs. With `--config`, Kontora runs
the top-level Lua code in each configured plugin to obtain its descriptor.
It does not invoke plugin callbacks.

A scenario is a JSON array of ordered events. Each event names an executable node,
command condition, or declared wait in `node`. Event errors use a one-based index.
Field names match regardless of case. Each field can appear only once per event.

- An artifact event such as `{"node":"walkthrough"}` models a successful run.
  Use `"outcome":"failed"` to model failure. The simulation does not build a page
  and keeps the preceding work result for later conditions.
- Agent and check events accept `outcome: complete` or `failed` and an integer
  `exit_code` from `0` to `255`. Checks require an exit code; agents default to
  zero. If omitted, `outcome` defaults to `complete` for zero and `failed` otherwise.
- Check events route by exit code, reject `failed` with zero, and cannot supply a
  verdict. Ordinary failure without an agent `failed` or check `fail` edge
  pauses at that node without taking an edge. Agent events model outcomes, not
  the runtime decision to accept a report or use the exit-code fallback.
- Agent verdicts must be declared. A successful agent event must include a verdict
  if the node declares any. An agent event with `outcome: blocked` must omit
  `verdict`. It takes the `blocked` edge if configured. Otherwise the simulation
  stops at that node with status `paused` and exits nonzero.
- Action events use `node` and an outgoing `port`, for example `{"node":"package","port":"uploaded"}`.
- Wait events use `wait`, not `port`. For a plugin wait, supply a declared port,
  for example `{"node":"checks","wait":"pass"}`. For a human or deployment wait,
  use `released`. Any wait with a timeout also accepts `timeout`.
- Omit `outcome`, `exit_code` and `verdict` for actions and waits. A successful
  agent, action or non-timeout plugin probe can include [delivery outputs](#delivery-outputs).
- For an API 2 action or plugin wait, supply `data` on a port that declares
  `produces`. Use a JSON object that matches the port's contract. Omit `data`
  for a manual release or timeout. An explicit `null` is invalid.

A command condition event supplies only `node` and `exit_code`, for example
`{"node":"has-notes","exit_code":0}`. Do not supply `outcome`, `verdict`, or
`wait`. A `when` condition needs no event.

For example, save this as `scenario.json` to try one repair and a human release:

```json
[
  {"node": "implement"},
  {"node": "tests", "exit_code": 1},
  {"node": "repair"},
  {"node": "tests", "exit_code": 0},
  {"node": "review", "verdict": "approved"},
  {"node": "release", "wait": "released"}
]
```

For a plugin action followed by a wait that binds `delivery.commit`, supply the
report on the action. The trace names the producer and the selected commit:

```json
[
  {"node":"package", "port":"uploaded", "outputs":{
    "commit":{"sha":"0123456789abcdef0123456789abcdef01234567", "subject":"Build package"}}},
  {"node":"checks", "wait":"pass"}
]
```

A probe's outputs belong to the wait transition. They do not replace the
preceding work producer's report. To test missing evidence, omit `outputs` and
stop the scenario after `package`. The graph pauses at `checks` before the probe.
For a complete example, run `kontora skills show plugins 'Test a workflow action'`.

For the [release example](plugin-development.md#configure-a-simulated-release),
save this as `release.json`:

```json
[
  {"node":"report", "outputs":{"commit":{
    "sha":"0123456789abcdef0123456789abcdef01234567", "subject":"Build release"}}},
  {"node":"ci", "wait":"pass", "data":{
    "commit":"0123456789abcdef0123456789abcdef01234567", "check":"build", "url":"https://ci.example.org/42"}},
  {"node":"approve", "wait":"approved", "data":{
    "commit":"0123456789abcdef0123456789abcdef01234567", "wait_id":"wait-3", "expires":4102444800}},
  {"node":"deploy", "port":"done"}
]
```

```sh
kontora workflow-simulate --config config.yaml --pipeline release --scenario release.json
```

Each `Binding` line names the producer, port and synthetic run or wait ID.
The trace omits the contents of `data`. Simulation checks the contracts and
routing. It does not check the deployment plugin's rules for approval or expiry.
To model a manual release, remove `data` from `approve` and omit the `deploy`
event. The graph pauses at `deploy` and names the missing `approval` binding.
In a loop, an earlier approval cannot replace a missing result.

Read the `Final:` line. An end, a wait, missing scenario input and a pause for
missing evidence or an ordinary failure without a failure edge all exit zero.
A rejected transition, including an unexpected node or extra event after a
pause or end, exits nonzero.

Preflight explores agent verdicts that can fit in a result file, ordinary agent
failures, and configured `blocked` edges. It explores representative check exits
in `0..255`, both command condition exits `0` and `1`, and declared release and
timeout paths. For plugin `bindings`, preflight lists each source node and port.
It assumes that the port supplies valid `data`. Use a scenario to test the values
or their absence.
Preflight reports incompatible condition inputs with the preceding result (if any)
and a witness path from entry. It warns if a reached condition never takes one
of its branches.

For a fresh ticket, preflight assumes there is no checkout until an agent, artifact, check,
or action completes. It warns with a witness path if a deployment wait or a plugin wait that
needs `worktree`, `commit` or `delivery.commit` can be reached before then.
It can warn about a producer that cannot supply a required report, but cannot
verify a real report or Git ancestry. Preflight assumes each
earlier wait can release or time out. It does not look for a checkout. At runtime,
an existing checkout can let the wait start; it does not release the wait.

Warnings and ordinary failures that pause for lack of a failure edge do not
fail preflight. A rejected path or unfinished exploration after 4,096 interpreter
steps (**inconclusive**) exits nonzero. Preflight does not read tickets, check
saved assignments, or test commands, prompts, result submission, runtime
failures, agent suspension, or release authority. It does not change which
configs the daemon accepts. For a migration example, see
[Migrate a pipeline safely](workflow-migration.md#preflight-the-graph).

### `kontora doctor`

Checks the config, required tools (`git`, `tmux`), agent binaries, project repositories, Plannotator, plugin descriptors, and the web port. It also reports plugin reload errors if the local daemon's web API is available. Exits non-zero when a hard prerequisite fails. Missing directories and an occupied port are warnings. Local only.

Doctor runs graph preflight. It warns when a path reaches a wait that needs a
checkout before an agent, artifact, check, or action completes.

For each entry in [`remote_servers`](configuration.md#remote-servers), doctor
connects to the server and checks its token and board ID. All these checks share
a 5-second limit. A failure is a warning because the server can be asleep. Doctor
also warns if other users can read the entry's token file.

Pass `--run-plugin-doctor` only if you trust the config and its scripts. The flag lets plugin callbacks run local commands and make HTTP requests. Temporary `k.state` keeps plugin state separate from the daemon's state. It does not isolate other effects.

### `kontora plugin`

Start with the [Lua plugin guide](plugin-guide.md). Run `kontora plugin -h` to browse commands by task. For one command, try `kontora help plugin new` or `kontora skills show cli 'kontora plugin new'`.

With `KONTORA_URL` set, the CLI rejects `plugin state` and the local store commands: `app`, `install`, `installed`, `dependencies`, `disable`, `uninstall`, `export`, `import` and `rollback`. Run them on the store host with `KONTORA_URL` unset. Stage agents cannot use `app`, `install`, `disable`, `uninstall`, `export` or `import`, even locally.
Use `plugin test` to execute Lua offline and `workflow-simulate` to check graph routing separately.

| Command | What it does |
|---------|--------------|
| `kontora plugin list` | Print live plugin status, errors, and counters as JSON. Includes unconfigured bundled plugins. |
| `kontora plugin reload NAME` | Ask the daemon to reload its config and all configured scripts. `NAME` must be known to the daemon. A CLI-only `not_configured` entry does not qualify. |
| `kontora plugin describe NAME\|PATH` | Print the Lua descriptor as JSON. |
| `kontora plugin check PATH` | Check the script and descriptor. Warn if a wait mode has `min_poll` below 10 seconds. |
| `kontora plugin call NAME\|PATH METHOD` | Run `probe`, `action`, `deliver`, or `doctor` locally. Add `--fixture FILE` to run offline. `event` requires `--fixture`. |
| `kontora plugin new --package DIR --template KIND` | Create an API 2 package and a working fixture. The directory must not exist. |
| `kontora plugin new [--wait\|--channel\|--action] PATH` | Write a legacy `.lua` script. Defaults to a wait plugin. Refuses an existing file. |
| `kontora plugin test DIR` | Run all `tests/**/*.json` fixtures in path order, including files directly under `tests/`. Each file starts with fresh state. An empty suite fails. |
| `kontora plugin test PACKAGE FILE` | Run one offline [callback sequence](plugin-fixture-operations.md#callback-sequences) from a version 2 JSON fixture. |
| `kontora plugin lint PACKAGE` | Validate the package and declarations without calling handlers. Warn about unrestricted execution and short poll intervals. |
| `kontora plugin diff OLD NEW` | Compare two local packages. Exit with status 1 for potentially incompatible declarations. |
| `kontora plugin schema [--lua] [NAME\|PATH]` | Print the API 2 schema or Lua language server definitions. Optionally include a package's public fields. |
| `kontora plugin dev DIR` | Serve a disposable [fixture preview](plugin-development.md#preview-a-package-with-local-libraries) on loopback. Reload the page after edits. Stop with Ctrl+C. |
| `kontora plugin state inspect DIR` | Print local state metadata, not values. Use the instance directory containing `state.json`. |
| `kontora plugin state migrate DIR --from N --to N [--changes FILE]` | [Migrate offline](plugins.md#migrate-stored-state) after stopping the daemon. Print the backup path. |
| `kontora plugin pack PATH --output FILE` | Check pinned local libraries, write a new archive and print its SHA-256. |
| `kontora plugin verify FILE [--sha256 DIGEST]` | Check an archive and print its digest. |
| `kontora plugin install FILE --sha256 DIGEST` | Install with an independently obtained digest. Set `--plugins-dir` to the daemon's absolute plugin directory if it differs from the default. |
| `kontora plugin installed [--plugins-dir DIR] [--config FILE] [--json]` | Supply a store or config. Repeat `--config` to check saved references across a shared store. |
| `kontora plugin app INSTANCE --config FILE --prefix PREFIX --project PROJECT --agent AGENT [--automations] [--apply DIGEST]` | Stop the daemon. [Preview additions](plugins.md#review-the-proposed-workflow) from an installed, digest-pinned instance. Repeat with the preview digest to back up and update the config. |
| `kontora plugin dependencies NAME --config FILE [--json]` | List packaged libraries, configured providers, siblings and consumers without running Lua. |
| `kontora plugin disable NAME --config FILE [--apply]` | Preview removal from the first config. Apply saves a private backup. Repeat `--config` for shared stores. |
| `kontora plugin uninstall DIGEST --plugins-dir DIR --config FILE [--apply --exclusive --backup FILE]` | Stop every consumer and supply every config. Preview or remove one archive after backup. See [restore instructions](plugins.md#maintain-a-local-package-store). |
| `kontora plugin export --config FILE --output FILE` | Write a new installation manifest and print its digest. |
| `kontora plugin import FILE --archives-dir DIR --plugins-dir DIR --sha256 DIGEST` | Verify a trusted manifest and digest-named archives. Use a fresh unwatched store. Configure local credentials, grants and settings separately. |
| `kontora plugin rollback DIGEST` | Verify a previously installed archive under `--plugins-dir`. Like `install`, this prints the `package` setting without changing config. |

`plugin app` requires one saved config. It copies templates, stages and graph pipelines into operator-owned YAML. `--automations` also copies automations with automatic starts disabled. Manual and plugin starts remain possible. Review the prompts, executable steps and activation warnings. Assistant requires human approval even for a preview. Neither preview nor apply starts or reloads the daemon.

### Test a package offline

Choose `action`, [`application`](plugin-development.md#build-an-application), `channel`, `command`, `hook`, `schedule`, `subscription`, `view` or `wait` for `--template`. For example:

```sh
kontora plugin new --package ./report --template action
kontora plugin lint ./report
kontora plugin test ./report
kontora plugin test ./report ./report/tests/action.json
```

`test`, `lint` and `diff` use local API 2 paths, including single Lua files. They ignore configured aliases and never contact the daemon. A single file needs an explicit fixture for `test`.

Before upgrading, run `kontora plugin diff ./old ./new`. Review removed declarations, new permissions, changed fields and workflow ports. A new optional setting alone does not fail the comparison. The command compares declarations, not handler behavior. Neither `lint` nor `diff` checks your settings, grants, provider bindings, stored state or workflow routes.

### Daemon plugin commands

Use `--url` and `--token` or a local daemon connection for `list`, `reload` and the commands below. Set up authentication before running commands, recovering results or inspecting diagnostics and deliveries. An anonymous connection to an open board is insufficient.

| Command | What it does |
|---------|--------------|
| `kontora plugin catalog [--ticket ID]` | Show the applied catalog for this client. Includes job launchers. Use the web board or connected TUI for paged and rich views. Include the exact primary ticket ID to get its revision. |
| `kontora plugin run PLUGIN/COMMAND [--ticket ID] [--args JSON]` | Submit a command with an argument object. Check the effects before using `--confirm`. |
| `kontora plugin request REQUEST_ID` | Read a saved outcome without dispatching the command again. |
| `kontora plugin jobs` | List retained jobs on the owning daemon, newest first. |
| `kontora plugin job JOB_ID` | Show status, attempt count and any progress or result. |
| `kontora plugin cancel-job JOB_ID` | Cancel an unfinished job and print its status. A finished job keeps its result. |
| `kontora plugin inspect [NAME]` | Show applied versions, permissions, grants, subscriptions, drops by queue, durable backlog and [runtime counters](api.md#plugin-diagnostics). |
| `kontora plugin history NAME [--limit N] [--cursor CURSOR]` | List recent attempts for one configured plugin, newest first. |
| `kontora plugin failures [--limit N] [--cursor CURSOR]` | List attempts with `failed: true` across all plugins, including refusals, retries and discarded results. |
| `kontora plugin trace TRACE_ID` | Show timings and host operations for one exact `trace_id` from an attempt. |
| `kontora plugin explain --ticket ID` | Compare the exact primary ticket's saved workflow state with recent attempts. |
| `kontora plugin permissions NAME` | Compare the package's permission requests and effective grants. |
| `kontora plugin logs NAME` | Show recent host diagnostics. These omit Lua output and raw callback errors. |
| `kontora plugin deliveries` | List durable lifecycle, [topic and webhook](configuration.md#plugin-event-delivery) deliveries with attempt counts and states. Completed rows can disappear before the 24-hour retry window ends. |
| `kontora plugin redeliver PLUGIN/SUBSCRIPTION EVENT_ID` | Retry an exhausted delivery. Check external effects first. |
| `kontora plugin resolve-delivery PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm` | After reconciling a quarantine, copy its `identity` from `plugin deliveries`. Records cancellation without invoking the plugin. |

`history`, `failures`, `trace` and `explain` are read-only and print JSON. `history` and `failures` accept `--limit` from 1 to 100 (default 50). For the next page, pass `next_cursor` to `--cursor` on the same command. If the cursor expires, start again without it. A daemon restart clears [attempt history](plugins.md#inspect-plugin-attempts).

`explain` puts the saved ticket state in `saved`. `current_wait_history` is `matched`, `missing` or `no_plugin_wait`. Only probes matching both the execution ID and wait ID appear in `current_wait_attempts`. All other attempts go in `historical_attempts`. If `history_expired` is true, the CLI could not finish paging through history.

For a [job launch](plugins.md#recover-a-job), `complete` on the command receipt means the daemon accepted the job. Pass `result.job_id` to `kontora plugin job`. After a lost reply or restart, look up the original request on the same daemon. After a lost cancellation reply, check the job before retrying.

Stage agents cannot invoke `plugin run`, `plugin cancel-job`, `plugin redeliver` or `plugin resolve-delivery`, even for another ticket. Assistant requires human approval for resolution even in auto mode.

Use `--revision` and `--target-revision` to require the catalog and ticket revisions you inspected. Omit `--target-revision` for board commands. To supply your own request ID, pass `--request-id ID`. Before dispatch, `run` prints the request ID and any revisions you omitted to stderr.

After a disconnect, use `kontora plugin request REQUEST_ID` first. A `failed` receipt with `error.code: "refused"` gives the command's public reason for declining before any possible effect. An `uncertain` result means the provider might already have applied the effect. Check the provider before issuing a new request.

For an identical retry, pass the original `--request-id`, `--revision` and, for ticket commands, `--target-revision`. Keep the command, ticket, arguments and confirmation unchanged. The daemon returns the saved outcome even after a ticket edit or plugin removal. If the daemon has no receipt, it rejects stale revisions. Inspect the catalog and ticket again before starting a new request.

If `plugin list` shows `status: error`, read `last_error`.
The daemon can still be serving the previous runtime. If a reload request times
out, check `plugin list` before retrying. The daemon may have applied the change.

### Local plugin calls

For `describe` and `call`, use a configured name, a bundled name, a package directory, or a script path. For single-file API 2 packages, pass `package:./ci.lua` to `check`, `describe` and `call`. A plain `.lua` path selects the trusted legacy loader. A configured name takes priority over a file with the same name. Use `./ci.lua` to select the file directly, including when the config is invalid.

Only call scripts you trust. Callbacks can use host modules, including commands and HTTP. State is temporary unless you pass `--state-dir PATH`.

Test a [Pi evidence tool](plugin-development.md#explain-accepted-evidence) with `kontora plugin test docs/examples/plugins/forge-ci docs/examples/plugins/forge-ci/tests/explain.json`. `plugin run` cannot call a stage tool. Only the active Pi invocation receives its credential.

For one offline call, pass `--fixture FILE` with a version 1 fixture and an explicit path or bundled plugin name. For API 2 callbacks that need grants, use `plugin test`. Fixture mode does not read config or resolve configured aliases. Do not combine `--fixture` with `--config`, `--input`, `--state-dir`, `--with`, or `--plugin-with`. See [Test a callback offline](plugin-development.md#test-a-callback-offline) for the fixture format.

For an ordinary `plugin call`, `--plugin-with JSON` replaces the configured plugin-level settings. Descriptor defaults still apply. Use `--with JSON` for wait, action, or channel settings. With `doctor`, use either `--plugin-with` or its alias `--with`.

`--input JSON` takes probe fields such as `commit`, action fields such as `invocation_id`, or a delivery object with `channel` and `event`. For `probe` and `action`, set `mode` if the script declares more than one choice for that method. For `deliver`, set `channel.type` if the script declares more than one channel.

```sh
kontora plugin new --action ./example-action.lua
kontora plugin call ./example-action.lua action
```

An action returns a declared `port` and can include `summary` and `output`. API 2 actions and completed probes can also return structured `outputs`.

A callback error prints a JSON error and exits 1. Argument, script-load, and
fixture errors go to stderr and leave stdout empty. If the callback also
fails, a transcript mismatch or unused expectation takes precedence.

A `fail` row from `plugin call ... doctor` is a result, not a call error.
Lua `print` and `k.log` output go to stderr.

See [Plugins](plugins.md) for setup and [Plugin development](plugin-development.md)
for the Lua API and a test example.

### `kontora config` / `kontora config get KEY` / `kontora config edit`

In local mode, `config` reads the saved configuration and applies defaults.
It masks literal `web.token` values and shows file references without resolving
them. In remote mode it lists the daemon's pipelines, agents and custom statuses.

`config get` reads one setting from the running daemon and prints one JSON
scalar followed by a newline:

```sh
kontora config get max_concurrent_agents
```

| Key | Running value |
|-----|---------------|
| `max_concurrent_agents` | Worker limit, not a count of active runs. |
| `auto_pick_up` | Whether eligible queued tickets can start automatically. |
| `assistant.autonomy` | Fallback permission mode for new ordinary chats, not the open chat's mode. |
| `assistant.stream` | Whether new turns request streaming, not whether a reply streamed. |

Use `--url` or `KONTORA_URL` to select a remote daemon. If it requires a token,
use `--token` or `KONTORA_TOKEN`. Without a URL, the CLI reads connection details
from `--config` or the default config path. It checks that the daemon serves the
board from `tickets_dir`, after applying the first nonblank override from
`KONTORA_TICKETS_DIR` or `TICKETS_DIR`, in that order.

The command exits nonzero without printing a value if the key is unknown, the
request fails, or the daemon does not report the setting. The assistant settings
require a configured chat agent. The command never falls back to saved YAML values.

`config edit` opens the config in `$EDITOR`. Use it to change a web token file
reference, which is read-only in guided Settings.

In local mode, the editor saves directly to disk. The daemon validates the
saved config on reload or startup.

In remote mode, `config edit` validates the draft before upload. This checks the
token file path's form without opening the file. The daemon validates plugin
settings before saving and reloading.

## Utilities

### `kontora fmt`

Reads Claude Code stream-json on stdin and prints it as readable text. Takes no flags and talks to nothing, so it works with `KONTORA_URL` set.

### `kontora skills`

Prints the reference topics embedded in the binary: `cli`, `tickets`, `pipelines`, `config`, `plugins` and `artifacts`. Use these topics offline for examples that match your installed version. Use the online guides for walkthroughs. `kontora skills -h` lists the topics and links to this page. The command reads neither the config file nor the ticket store, so it works in remote mode and before `kontora setup`.

```bash
kontora skills list                 # the topics, one line each
kontora skills list cli             # that topic's section headings
kontora skills show tickets         # the whole topic as markdown
kontora skills show artifacts       # build and submit an offline page
kontora skills show cli "kontora new"   # one section of it
kontora skills show plugins 'Choose a plugin'
kontora skills show plugins 'Test a workflow action'
```

The section argument matches a `##` or `###` heading: exactly first, then as a unique case-insensitive substring, so `show cli "kontora new"` prints `## kontora new`. An ambiguous name prints the candidates and exits 1, as does an unknown topic. A bare `new` is ambiguous because it also matches `kontora automation new`.

For the installed [workflow migration reference](workflow-migration.md), run
`kontora skills show pipelines 'Migrate a pipeline safely'`.

### `kontora completion <shell>`

Prints a completion script for Bash, Fish, or Zsh. The script suggests commands, flags, and ticket IDs.

Kontora reads ticket records directly from the selected store or remote daemon.
The suggestions include closed tickets. In local mode, the lookup uses the last
`--config` and `--tickets-dir` values. In remote mode, it uses `KONTORA_URL` and
`KONTORA_TOKEN` from the environment. If you pass `--url` or `--token`, even with
an empty value, completion skips the ticket lookup. Bash also skips the lookup
when it cannot parse the flags without evaluating shell expressions.

```bash
kontora completion fish > ~/.config/fish/completions/kontora.fish
kontora completion zsh  > ~/.zsh/completions/_kontora   # dir must be in $fpath before compinit
kontora completion bash > ~/.local/share/bash-completion/completions/kontora
```

See [Shell completions](configuration.md#shell-completions) for the per-shell install steps.

### `kontora version`

Prints the version.

## Remote mode

Setting `--url` or `KONTORA_URL` points supported client commands at a daemon over HTTP instead of the local files. See [Remote access](remote.md) for daemon-side setup.

The HTTPS board hostname in native Pocket ID mode is for browsers. A daemon
bearer token does not authenticate CLI requests there. Use the
[local daemon connection](#local-daemon-connections) instead.

Supported: `ls`, `view`, `new`, `init`, `update`, `delete`, `run`, `schedule`, `pause`, `retry`, `workflow-restart`, `release`, `cancel`, `done`, `move`, `skip`, `set-stage`, `note`, `summary`, `dep`, `undep`, `link`, `unlink`, `logs`, `activity`, `changes`, `stats`, all `ticket`, `template` and `automation` subcommands, `review`, `annotate`, `config`, `attach` and [daemon plugin commands](#daemon-plugin-commands), including `plugin list` and `plugin reload`. With `KONTORA_URL` set, the CLI rejects [plugin state and store commands](#kontora-plugin). Other `plugin` commands run locally.

Rejected, because they act on local files: `edit`, `search`, `archive`, `estimate-compaction`, `sessions`, `doctor`, `start`, `setup`.

Unaffected, because they touch neither the daemon nor a config file: `resource`, `fmt`, `skills`, `completion`, `version`, `help`, `phase-complete`, invocation-bound `result` and `wait`.

Paths passed to `--path` name locations on the daemon host, not on the caller's machine.

If the connection fails before the CLI sends a change, the error says that the
daemon is not reachable. If the CLI sent the change but got no reply, the
command fails with `The change may have been saved` and names what to check.
Check the ticket or the board before you run the command again.
