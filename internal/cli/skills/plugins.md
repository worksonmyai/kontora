# Plugins

## Choose a plugin

Kontora plugins use Lua 5.1. They add views, notification channels, workflow
waits and actions, and lifecycle handlers. API 2 packages can also add commands,
synchronous hooks, schedules and read-only tools for opted-in Pi graph stages.
Legacy scripts run in the daemon. API 2 uses separate workers with explicit grants.
Check `kontora version`, `kontora plugin -h` and `kontora plugin schema` on the target host before using newer features.

- To use `slack/message` or `github/checks`, start with the bundled scripts.
  Neither is enabled by default. See `kontora skills show config Plugins` for
  setup and `kontora skills show pipelines 'Plugin waits'` for wait routing.
- To inspect the target daemon, run `kontora plugin list` against its web API.
  A bundled entry marked `not_configured` is available but not enabled. Use
  `kontora plugin describe NAME` for the local descriptor, not live status.
  For recent calls and workflow waits, see `kontora skills show plugins 'Inspect plugin attempts'`.
- For new Lua code, start with `kontora skills show plugins 'Build an API 2 package'`.
  For a complete offline example, run `kontora skills show plugins 'Test a workflow action'`.
  To maintain a legacy script, see
  `kontora skills show plugins 'Develop a plugin'`.
- For a user request, see `kontora skills show plugins 'Run a command'`.
  For background work, see `kontora skills show plugins 'Recover event delivery'`.
- To add a Human review queue, run
  `kontora skills show plugins 'Add a Human review queue'`.

| Task | Use |
|------|-----|
| Run a test command and route by exit code | A graph `check` node. No Lua required. |
| Branch on a review verdict | An `agent` with `verdicts`, then a `condition` on `verdict`. |
| Poll an external service | A `wait` with a repeatable `probe`. A pending wait frees the worker slot. |
| Perform a workflow step and choose an edge | An `action`. Handle retries of the same visit. |
| Page tickets or resume a read-only scan | See `kontora skills show plugins 'Build an application'`. |
| Let a person refresh data from a panel | A `command` to fetch and store data, a `view` to display it. |
| Explain an accepted workflow result to Pi | A graph stage with `plugin_tools`. See `kontora skills show plugins 'Explain evidence in Pi'`. |
| Change a Telegram review message or refuse its **Done** button | A `telegram_handlers` entry. See `kontora skills show plugins 'Handle a Telegram review'`. |
| Show GitHub checks for a saved report | A local `review_report` view. See `kontora skills show plugins 'GitHub Review'`. |
| Notify another package | See `kontora skills show plugins 'Publish a topic'`. |
| Refuse a stage launch | A synchronous `hook` with `on_failure = "pause"`. A `subscription` only observes. |
| Run periodic Lua without an agent | A `schedule`. For a scheduled agent run, see `kontora skills show config automations`. |

Only load scripts the operator trusts. Plugin callbacks can make real requests
or run local commands. Get approval before changing a live config or running
a callback against a real service.

## Build an API 2 package

Create a package in a new directory outside the daemon's watched paths:

```sh
kontora plugin new --package ./report --template action
kontora plugin lint ./report
kontora plugin test ./report
```

Choose `action`, `application`, `channel`, `command`, `hook`, `schedule`, `subscription`,
`view` or `wait`. Each template includes `plugin.lua` and a passing fixture.
Before an upgrade, run `kontora plugin diff OLD NEW` with local package paths.
The command fails on potentially incompatible changes, such as a removed
callback, a new permission or a changed workflow port. It does not compare
handler behavior. Check the operator's grants, provider bindings, settings,
stored state and workflow routes separately.

Read `kontora plugin schema` before writing Lua. With no target it loads no
plugin. Look up `features`, `host` and `$defs`. For example, with `jq`:

```sh
kontora plugin schema | jq '.host["tickets.note"], .["$defs"].NoteRequest'
kontora plugin schema | jq '.["$defs"] | {ActionDescriptor, ActionInput, ActionResult, Outputs}'
```

`x-lua` gives callback signatures. `host` lists functions under `require("kontora")`,
including the permissions they need. The schema describes Lua declarations,
not the JSON printed by `plugin describe` or a test fixture. For example,
write `waits` in Lua even though `describe` prints `wait_modes`.

Use `package` in config, not `path`. Return `k.plugin { name = "ci",
api_version = 2, ... }` from `plugin.lua`. Put modules in `lib/` and fixtures
in `tests/`. `require("checks")` loads `lib/checks.lua` from the same package.
The only built-in module is `kontora`. No host calls during load. Each callback
gets a fresh worker, so keep persistent data in `k.state`, not Lua globals.

- Declare `min_host_version` and `required_features` only when needed. Use
  `k.features` in callbacks for optional features. Keep the release `version`
  separate from `api_version` and the package SHA-256.
- Use distinct local IDs across declarations. Start with a lowercase letter,
  then use lowercase letters, digits and single `-` or `_` separators, up to
  64 characters. A config key such as `ci` qualifies `refresh` as `ci/refresh`.
- Request exact `permissions`. Each host call also needs a matching operator
  grant and must fit the callback's scope. A package path alone grants nothing.
  See `kontora skills show config Plugins` and the [grant list](https://worksonmyai.github.io/kontora/configuration/#plugin-grants).
- For a nested `object` declare `fields`; for a `list` declare `items`. Use
  `credential` for a name, not a secret. Read it with `k.credentials.get(name)`
  and the matching `credential:NAME` grant. Never put secrets in defaults,
  logs, outputs, state or errors.
- In `commands`, declare `id`, `label`, `scope` (`board` or `ticket`), argument
  `fields`, `result` fields and `run(input)` for ordinary commands. For jobs, see
  `kontora skills show plugins 'Build an application'`. Describe `effects`, `confirmation`
  and `timeout` as needed. Validate the target before writes. Use `input.args`
  and return an object matching `result`.
- In `views`, declare `id`, `kind`, `label`, allowed local `commands` and
  `render(input)`. Read the supplied snapshot and granted state only. Return a
  `components` array of host controls. Use `k.json.array({})` for an empty list.
  No HTML, escape sequences, live requests, secrets or writes. See the
  [view kinds and targets](https://worksonmyai.github.io/kontora/api/#plugin-views).
- Commands can declare `refusals = { no_report = "No CI report" }` and
  `return k.refuse("no_report")` after resource reads. After a possible effect,
  even a caught write error, the same refusal leaves the outcome uncertain.
  A permanent error is not a refusal.
- For workflow actions and waits declare supported `inputs`, not `needs`.
  Bind them on each node. See `kontora skills show pipelines 'Plugin workflow inputs'`.
  For `workflow_bindings`, declare `produces` by port and `accepts` by input name.
  Each contract needs a positive integer `version` and public `fields`.
  Return `data` on the declared port. Read the accepted object from
  `input.bindings.checks` for `bindings: {checks: {node: ci, port: pass}}`.
  Use `outputs` for delivery reports. A manual release cannot supply `data`.

For `check`, `describe` and `call`, use `./ci` for a directory or
`package:./ci.lua` for a single API 2 file. A plain `./ci.lua` selects the
legacy loader before Lua runs. In YAML use `package: ci.lua` without the prefix.
`check` and `describe` evaluate the entry point without invoking handlers.
`schema` and `test` always use the package worker when loading source.

Use `kontora plugin schema --lua ./ci` for editor definitions that include
this package's public fields. Keep generated files and archives outside the
package. For a multi-file example with a command, wait and views, see
[Forge CI](https://github.com/worksonmyai/kontora/tree/main/docs/examples/plugins/forge-ci).

## Declare ticket fields

Use an API 2 package for optional public metadata that travels with a ticket.
In `k.plugin`, declare the feature and up to 64 fields per instance:

```lua
required_features = { "ticket_fields" },
ticket_fields = {
  { name = "priority", type = "string", label = "Priority",
    enum = { "low", "normal", "high", "urgent" },
    filterable = true, sortable = true },
},
```

Use `string`, `int` or `bool`. No required fields, defaults, sensitive data or
credentials. Enum order controls ascending sort. The configured instance key
`triage` makes the field `triage/priority`. For storage and compatibility,
see `kontora skills show tickets 'Plugin ticket fields'`.

For a permitted callback, request `tickets.read` and
`tickets.fields.read:triage/priority` and obtain both operator grants. Use
`k.tickets.get { id = id, fields = { "triage/priority" } }` on the primary
board. `k.tickets.query` also accepts `fields`, `field_filters` and `field_sort`.
Require exact read grants even for keys used only to filter or sort. Carry
`schema_revision` with the next `cursor`. API 1 and ordinary reads without a
selection do not receive these values.

Only `triage` can write this field. Request `tickets.write` and
`tickets.fields.write:triage/priority` and get matching grants. Use
`k.tickets.patch_fields` with the inspected `id`, `source = "primary"`,
`revision`, `field_revision`, `schema_revision` and a stable `request_id`.
Supply `set = { ["triage/priority"] = "urgent" }` or
`unset = { "triage/priority" }`. The host checks the active instance, callback
scope and every key. An identical retry returns the recorded outcome.

## Share typed records

Use `collections` for objects with an external ID that other packages can read,
such as tracker issues. Use `ticket_fields` for one value on a ticket and
`k.state` for private data. In `k.plugin`:

```lua
required_features = { "collections" },
permissions = { "records.read:issues", "records.write:issues" },
collections = {{
  id = "issues", version = 1,
  fields = { { name = "title", type = "string", required = true }, { name = "rank", type = "int" } },
  exports = {{ version = 1, fields = { { name = "rank", type = "int" } } }},
}},
```

A reader declares `collection_reads = { tracked = { version = 1, fields = ... } }`
with the exact exported contract and requests `records.read:tracked`. In YAML
the owner needs `datasets: {issues: work}`, and the reader needs
`collection_reads: {tracked: tracker/issues}`. Grant each exact name. There are
no wildcards, and an alias cannot be written.

- `k.records.get { collection = "issues", id = "acme/app#7" }`
- `k.records.query { collection = "issues", filters = {{ key = "rank", present = true }}, sort = { key = "rank" }, limit = 20 }`.
  Continue with `cursor` until it is absent. On `conflict`, restart from the first page.
- `k.records.put` replaces all `data`. Pass `create = true` or the inspected
  `revision`, and a stable `request_id`. `k.records.delete` needs the revision.
- Add `link = {{ id = ID, source = "primary", revision = REVISION }}` or
  `unlink = {{ id = ID, generation = GENERATION }}` to change ticket references.
  These and the `ticket` query filter need `tickets.read`. Check `resolved`.

After `unavailable` or `cancelled`, repeat a write with the same `request_id`.
After `uncertain`, read the external ID before writing again. Call `k.records`
from commands, schedules and subscriptions, not from views, tools or jobs.
Changing the dataset or instance key starts an empty collection. Disabling the
owner keeps the records. For storage, backup and limits, see
[Plugin records](https://worksonmyai.github.io/kontora/configuration/#plugin-records).
From a Kontora checkout, run `kontora plugin test docs/examples/plugins/tracker`.

## Build an application

Create a starter in a new directory outside the daemon's watched paths:

```sh
kontora plugin new --package ./my-app --template application
kontora plugin lint ./my-app
kontora plugin test ./my-app
kontora plugin dev ./my-app
```

The read-only loopback preview runs fixtures without a live daemon or provider. From a Kontora checkout, run
`kontora plugin test docs/examples/plugins/release-center` for the [Release Center example](https://github.com/worksonmyai/kontora/tree/main/docs/examples/plugins/release-center).
The package name is `release-center`. The example config uses `releases` as the instance name.

Use these API 2 features independently on the owning daemon:

- Require `view_queries` and request `tickets.read` for a `page` with
  `query = {filters = {"text","project","status"}, sort = {"title","created_at"}, page_size = 2}`.
  Set `toolbar = true` for a shortcut. Lua gets only the selected `input.tickets` (1–100 per page, or none)
  and `input.page` with `query`, `snapshot`, `total` and optional `next`.
- Include `rich_views` in `required_features` and in a page or ticket tab's `features`.
  Use `section`, `tabs` with `tab` children, `timeline` with `event` children, `code` or `diff`.
  Use plain text without file paths, scripts or terminal escapes.
- Require `jobs` and request `jobs.run`. Declare `jobs = {{name = "readiness", step = readiness}}`.
  Set `job = "readiness"` instead of `run` on a board command with `confirmation`.
  For each `step(input)`, use `input.args` and the last saved `input.checkpoint` if present.
  Return a checkpoint object with optional `progress`, or a final plain text `result`.
  Keep secrets and provider responses out of arguments, checkpoints and display text.

A step can repeat. Never infer progress from `input.attempt`. Each invocation gets a fresh worker and at most 60 seconds.
Only bodyless `GET` or `HEAD` calls to dedicated read-only providers are allowed. No state, ticket, exec or log calls.
For `provider.http:readiness`, bind a GET-only origin. The scan reads `/checks/1` then `/checks/2`.
Two `{"ready":true}` responses produce `Ready`. This does not approve or deploy a release.

For version 2 fixtures, supply the selected rows and `input.page` to `method: "view"`.
Copy the page into the next command's `input.inspection.page` alongside `view` and `control`.
A confirmed launcher returns `job_id: "fixture-<request_id>"` without running the job.
Use `method: "job"` with the local job name as `id` for each step. Supply `args`, positive `attempt`
and any checkpoint in `input`. Grant `jobs.run` and the named provider. Script each `http.request`.
See `tests/views.json`, `tests/readiness.json` and `tests/not-ready.json` in Release Center.

For optional workflow definitions, add `app.yaml` with `version: 1` at the package root.
Use local names for templates, graph pipelines and stages. Use `self/NAME` for plugin modes and tools.
Use `prompt_file: prompts/review.md` instead of an inline prompt. Leave project and agent selection to the operator.
See `kontora skills show plugins 'Manage installed packages'`.

## Preview a package and migrate state

Run `kontora plugin dev DIR` for a read-only loopback preview of package fixtures. Refresh the page after edits. A bad draft leaves the last successful preview visible. Put local dependencies under `deps/`. Pin each source path and SHA-256 to a `lib/` destination in `dependencies.json`. Test and pack `docs/examples/plugins/release-slots` for an example.

Require `view_controls` and set `features = {'view_controls'}` on a page, queue, ticket panel, ticket tab or workflow evidence view. A table action needs its original one-based `row`, a snapshot `ticket` and a local ticket `command`. Use `preset` for fixed arguments, `choices` for string options and `disabled_reason` to block a control. Check the rules in the command too. Test `input.inspection` against the previous view in the same fixture.

Require `state_store` and set a positive `state_version` for `k.state.scan(prefix)` and `k.state.batch(changes)`. Use `state.read` for scans and `state.write` for batches. Each change needs `op` and `key`. A `set` also needs `value` and can include `ttl` in seconds. Use `delete` to remove a key.

Inspect the instance directory with `kontora plugin state inspect DIR`. Stop all writers before `kontora plugin state migrate DIR --from 0 --to 1`. Version 0 is the old format. Add `--changes FILE` for a JSON array of batch operations. Save the backup path. Restore that file as `state.json` before rolling back to an incompatible version.

## Test a workflow action

Use a new scratch directory outside any watched plugin directory. This example
checks whether an agent listed `PLAN.md` in its report. It does not open the
file or assess the plan. It needs no grants, daemon or credentials.

Save `report.lua`:

```lua
local k = require("kontora")
return k.plugin {
  name = "report", api_version = 2,
  actions = {{
    name = "plan", inputs = { "previous.outputs" }, ports = { "listed", "missing" },
    run = function(input)
      local report = input.previous_outputs
      if not report then error(k.permanent("Bind previous.outputs")) end
      for _, doc in ipairs(report.documents or {}) do
        if doc.path == "PLAN.md" then return { port = "listed" } end
      end
      return { port = "missing" }
    end,
  }},
}
```

Save `steps.json`. A fixture supplies callback input directly. Test both
ports and what happens if the graph author omits the binding:

```json
{
  "version": 2,
  "steps": [
    {"method":"action", "input":{"mode":"plan", "previous_outputs":{
      "documents":[{"title":"Plan", "path":"PLAN.md"}]}}, "result":{"port":"listed"}},
    {"method":"action", "input":{"mode":"plan", "previous_outputs":{
      "documents":[{"title":"Notes", "path":"NOTES.md"}]}}, "result":{"port":"missing"}},
    {"method":"action", "input":{"mode":"plan"},
     "error":{"contains":"Bind previous.outputs", "permanent":true}}
  ]
}
```

```sh
kontora plugin check package:./report.lua
kontora plugin test ./report.lua ./steps.json
```

Expect `OK: report (3 steps)`. Now check the routing separately. Save
`config.yaml` and replace `/absolute/path/to/report.lua` with the full path.
The config key `audit` qualifies `plan` as `audit/plan`. The agent is a
placeholder for simulation only.

```yaml
agents: {demo: {binary: synthetic-agent}}
plugins: {audit: {package: /absolute/path/to/report.lua}}
stages:
  draft:
    prompt: Write PLAN.md and list it in outputs.documents. Do not commit or push.
pipelines:
  plan-review:
    version: 2
    entry: draft
    nodes:
      - {id: draft, type: agent, stage: draft, agent: demo}
      - {id: check-plan, type: action, mode: audit/plan, inputs: [previous.outputs]}
      - {id: review, type: end, status: human_review}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: draft, port: complete}, to: check-plan}
      - {from: {node: check-plan, port: listed}, to: review}
      - {from: {node: check-plan, port: missing}, to: inspect}
```

Save `scenario.json`. The simulator never calls `run`. Supply the port you
verified with the fixture:

```json
[
  {"node":"draft", "outputs":{"documents":[{"title":"Plan", "path":"PLAN.md"}]}},
  {"node":"check-plan", "port":"listed"}
]
```

```sh
kontora workflow-simulate --config config.yaml --pipeline plan-review --preflight
kontora workflow-simulate --config config.yaml --pipeline plan-review --scenario scenario.json
```

Check that `draft` supplies `previous.outputs` and the final status is
`human_review`. Then try just `[{"node":"draft"}]`. The graph requests a
report but none exists. Kontora pauses at `check-plan` before calling Lua.
Both simulations exit zero. Inspect the `Final:` line.

## Run a command

Use the connected board, not `plugin call`, which runs a local callback.
The file-only TUI cannot invoke commands. The daemon requires authentication
for invocation and request lookup even on loopback. Never bypass connection
guards or use a bot or supervisor credential. Stage agents cannot run
`plugin run`, `plugin redeliver` or `plugin resolve-delivery`, even for another ticket.

The CLI and TUI connect directly to one daemon. For a command sent through
another board, see `kontora skills show plugins 'Remote ticket commands'`.
Do not use the CLI to repeat it or look up its receipt.

1. Inspect `kontora plugin catalog --ticket ID` for the exact primary ticket.
   For board scope, omit `--ticket`. Review the command, arguments, effects
   and confirmation. A view reads a snapshot; opening it does not refresh CI.
   Web and TUI view commands use the inspected ticket revision. If it changes,
   refresh the view and confirm again. Queue commands use the selected entry.
2. With approval, use `kontora plugin run PLUGIN/COMMAND --ticket ID --args '{}'`
   with the actual arguments. Pin `--revision` and, for ticket scope,
   `--target-revision` to the inspected values. Only use `--confirm` after
   approval of the prompt. On conflict, inspect again instead of forcing a run.
3. Keep the `request_id` printed before dispatch. After a disconnect, use
   `kontora plugin request -- REQUEST_ID` against the same board. The command
   can still finish. Check `status` (`complete`, `failed` or `uncertain`).
   A `failed` receipt with `error.code: "refused"` gives the command's reason
   for declining before any possible effect. Inspect uncertain effects on the board and at the provider. Never generate
   another ID just to recover the result or reuse an ID with different input.

For a job, connect directly to the owning daemon. For example, `kontora plugin run releases/scan`
requires confirmation, no arguments and no ticket. If the page changed or you reconnected,
refresh and inspect the control again. Stage agents cannot launch or cancel jobs.

After a lost reply, look up the original request, even after a restart. A `complete` receipt
means the owner accepted the job. Use `result.job_id` with `kontora plugin job JOB_ID`.
Check **Plugin jobs** on the web board or `kontora plugin jobs` for retained results.
If the job pauses, check the original instance, digest, settings, bindings and grants.
Restore them only if trusted, or use `kontora plugin cancel-job JOB_ID`.
Cancellation stops future steps. The provider might already have received the current request.

## GitHub Review

On the owner's web board, open **Changes** and select a saved report under **Review evidence**. Reading the report needs no plugin. The optional [GitHub Review package](https://worksonmyai.github.io/kontora/plugins/#github-review) adds **Refresh checks** for a public GitHub.com pull request. The project needs `review_evidence: true` and a matching `github_repo`. Use the anonymous GET provider, not `gh` or a token.

Only the refresh command contacts GitHub. It reuses fresh results for two minutes and reads one page per endpoint. Check the fetch time and compare the PR head with the report HEAD. Treat incomplete, stale or unavailable checks as inconclusive. The command cannot approve work or release a wait.

For your own API 2 panel, request `tickets.read`. Include `view_controls` and `review_report` in both `required_features` and the `workflow_evidence` view's `features`. Read `input.tickets[1].review` in the view and `input.review` in its inspected ticket command. These contain metadata, not report text or files. A direct `plugin run` has no selected report. Never infer one from the latest run.

Check `.features` in `kontora plugin schema`. From the Kontora checkout, run `kontora plugin test ./plugins/github-review` offline. Copy `review.id` from the view's ticket to the command's `input.inspection.report_id`. See [report bindings](https://worksonmyai.github.io/kontora/plugin-development/#bind-a-view-to-a-saved-report).

## Remote ticket commands

Only the web board combines servers. First upgrade the ticket owner and
every client that reads its config. Then upgrade the connecting daemon and
reload the web board. Set `remote_access.clients[].plugin_access` on the
owner and restart it after each change.

- `off` (default) leaves card access unchanged and exposes no plugin API.
- `views` shares package status, badges, ticket panels, tabs and workflow
  evidence without command controls.
- `commands` adds eligible ticket commands and receipt lookup for that client.
  Review the owner's grants. A ticket command can change other tickets or
  call a provider. There is no per-command allowlist.

`review_report` views stay local to the owner. The owner excludes every command these views reference, even if another view also uses it. All other ticket commands qualify.

Check the machine and ticket before confirming. The ticket must be primary
on that server. Never substitute a local ticket with the same ID or a ticket
from a secondary folder. Board commands and administration stay local.
Cards can still update while plugin updates are offline. After reconnecting,
inspect the refreshed view and confirm again only if the command was not sent.

If the reply is missing or invalid, return to that server's ticket in the same
browser tab. Select **Check status**, even after a page reload or plugin removal.
The board checks the original request without replaying it. The owner still
requires `commands` access for the original client. If the result is uncertain
or unavailable, check the ticket and provider before requesting another run.
See [remote plugin setup](https://worksonmyai.github.io/kontora/remote/#use-studios-plugins-on-macbook).

## Inspect plugin attempts

Use operator authentication on the target daemon. In **Stats**, select
**Plugins** for read-only host diagnostics. Select a row under **Recent attempts**
for details. **Refresh** reads the latest data without running Lua.

1. Run `kontora plugin explain --ticket ID` with the exact primary ticket ID.
   Check `saved.graph_execution.wait` for `disarmed`, `next_poll` and `deadline`.
   Only probes matching both execution and wait IDs appear in `current_wait_attempts`.
   If `current_wait_history` is `missing`, use the saved state. Do not infer the
   cause from `historical_attempts`.
2. Use `kontora plugin history ci --limit 10` for one configured plugin or
   `kontora plugin failures` for failures across plugins. Copy a `trace_id`.
3. Run `kontora plugin trace TRACE_ID`. Compare the callback `outcome` with the
   daemon's `decision`. For example, `ok` with `discarded` means the daemon
   did not use the result. Timings in `phases_ms` overlap.

Each daemon tracks up to 256 active attempts. It keeps up to 1,000 completed
attempts within 16 MiB and up to 64 host operations per attempt. A restart
clears history. A missing trace does not rule out an external effect.
Check `kontora plugin request REQUEST_ID` for a command or `kontora plugin deliveries`
for a durable event. Verify the effect at the provider before retrying.

## Develop a plugin

The starters below use the legacy script contract. For API 2, see
`kontora skills show plugins 'Build an API 2 package'`.
Create a starter in a scratch directory. The wait template returns `pass`
without Git, credentials, or network access:

```sh
kontora plugin new --wait ./example.lua
kontora plugin check ./example.lua
kontora plugin describe ./example.lua
kontora plugin call ./example.lua probe
```

The notification channel template logs the text to stderr during a local call:

```sh
kontora plugin new --channel ./example-channel.lua
kontora plugin check ./example-channel.lua
kontora plugin call ./example-channel.lua deliver --input '{"event":{"text":"Template test"}}'
```

The action template returns `done` without changing external state:

```sh
kontora plugin new --action ./example-action.lua
kontora plugin call ./example-action.lua action
```

Edit the starter to fit the task:

- Import `require("kontora")` and return `k.plugin { ... }`. Declare plugin,
  wait, channel, and action settings separately. Keep the descriptor deterministic.
  `check` and `describe` execute the script's top level but do not call handlers.
- A `probe(input)` reads external state. Keep it safe to repeat and leave the
  system it checks unchanged. Return `nil` or omit `port` to keep polling.
  Return a declared port for a finished check. Use `needs = { "commit" }` if
  the check needs the ticket's commit frozen at wait entry.
- An action `run(input)` returns a table with a declared `port` and optional
  `summary` and `output` strings. An action that changes external state can
  repeat those changes on retry. Make changes safe to repeat.
- A `deliver(channel, event)` sends `event.text`. Return no values on success.
  If the channel requires a credential, declare `secret = true`, configure
  `secret_env` or `secret_file`, and read `channel.secret`. Keep credentials
  out of `with`, logs, and errors.
- Raise `error("message")` for a temporary failure. `error(k.permanent("message"))`
  stops retries or pauses the wait. Return a normal outcome port such as
  `fail` when a check completed and reported failure.

Test success, pending results, and errors [offline](#test-a-callback-offline)
before using a real integration. Ordinary `plugin call` takes `--plugin-with`
for plugin settings. `--with` replaces probe or action `settings`, or delivery
`channel.settings`.
For probes and deliveries, omit the field or pass a JSON object. Explicit `null`,
arrays, and scalars are invalid. Supply input such as a frozen `commit` with
`--input`; `plugin call` does not discover it from Git. If the script
has multiple types for the callback, set `mode` or `channel.type` in `--input`.
Use local names. If you qualify a selector for a `.lua` file, use the script's
name as the prefix, not its filename.
State is temporary unless you pass `--state-dir`. Give each plugin instance
its own scratch directory. A local call applies defaults. It does not read
wait settings or channel credentials from the configured route. See
`kontora skills show cli 'kontora plugin'`.

## Test a callback offline

For API 2, run `kontora plugin test DIR` to check all `tests/**/*.json` files
in path order. Each file has its own state, clock, grants and delivery journal.
An empty suite fails. To run one fixture, use `kontora plugin test PACKAGE FILE.json`
with a local package path and a version 2 fixture.

Set `grants`, `plugin_with`, synthetic `env`,
initial `state` and `clock` as needed. Supply 1–256 `steps` with `method`,
`input` and expected host calls in `expect`. Select an action or probe with
`input.mode` and a delivery with `input.channel.type`. Use the step's `id`
for commands, views, tools, hooks, schedules and subscriptions. Assert `result`
or `error`, `state` and `absent` keys. Use `advance` to move the shared clock
before a step. Test a durable failure with `subscription`, then `retry` after
the delay. Use `id` for the subscription and `input.id` for the event.
Put `kind`, `version` and `data` for a topic directly in `input`. The runner
wraps the event as `input.event` for Lua. Each step uses offline hosts.
See [Plugin fixture operations](https://worksonmyai.github.io/kontora/plugin-fixture-operations/).

For a complete fixture and graph, run `kontora skills show plugins 'Test a workflow action'`.

For one callback, run `kontora plugin call TARGET METHOD --fixture FILE`.
Use a `.lua` file or an embedded plugin name for a legacy script. Fixture mode
does not read config, contact the daemon, resolve real credentials, connect to
the network or execute the requested commands. Do not combine `--fixture` with `--config`, `--input`, `--state-dir`,
`--with`, or `--plugin-with`.

The JSON fixture needs `version: 1` and an `input` object. Use the callback's
input fields without `plugin` or `settings`. For `deliver`, supply `channel`
and `event` objects and a synthetic `channel.secret` if the type requires it.
For `doctor`, use `{}`. For `event`, set `id`, `ticket_id`, a UTC `at`
timestamp, and a subscribed `kind`. Omit `via_plugin` or set it to `false`.

Use local names in `input.mode` or `input.channel.type`. If you qualify a
selector for a `.lua` file, use the script's declared `name` as the prefix,
not its filename. For `probe` or `action`, set `input.mode` if the script
declares multiple choices for that method. For `deliver`, set
`input.channel.type` if it declares multiple channel types.

Use `plugin_with` for plugin settings and `with` for probe, action, or channel
settings. The fixture checks required fields before applying defaults. The
optional `env` object supplies all values for `os.getenv`. The optional `state`
object sets initial in-memory state.

Use `expect` to script HTTP, exec, ticket, and automation calls. Each entry
contains `op`, `request`, and one of `result` or `error`. An unexpected call or
unused entry fails the fixture, even if Lua catches the error. See the [request
and response shapes](https://worksonmyai.github.io/kontora/plugin-fixture-operations/).

Use trusted Lua and synthetic values. A version 1 fixture does not test the
daemon's policy, event delivery or persistence. It runs one callback without
follow-up events and does not fix clock or random values.

## Lua descriptor

Call `k.plugin { ... }` once and return its result. These are the legacy keys.
For package declarations see `kontora skills show plugins 'Build an API 2 package'`.

| Key | Value |
|-----|-------|
| `name` | Required nonempty string. A configured instance uses its key under `plugins` as the namespace, not this name. |
| `version` | Optional version string for the plugin. |
| `api_version` | Optional Lua number `1` for scripts. Omit it or set it to `nil` for the unversioned contract. Packages require `2`. |
| `settings` | Optional field declarations for the plugin's `with` map. |
| `waits` | Optional list of wait modes. Each has `mode`, `ports`, `default_poll` and `probe`, and optionally `doc`, `needs`, `min_poll` and `settings`. |
| `channels` | Optional list of channel types. Each has `type` and `deliver`, and optionally `doc`, `secret` and `settings`. |
| `actions` | Optional list of actions. Each has `name`, `ports` and `run`, and optionally `doc` and `settings`. |
| `web_views` | Optional list of web views. Each accepts only the string fields `id`, `kind`, and `label`. |
| `on` | Optional table from a lifecycle event name to its handler. |
| `doctor` | Optional `function(plugin)` that returns `{level, name, detail}` rows. `level` is `ok`, `warn` or `fail`. |

A wait `mode`, a channel `type` and an action `name` are nonempty, contain no
`/`, and are unique across all three lists. `released` and `timeout` are
reserved port names. `default_poll` is a positive duration string, at least
`min_poll`, and `min_poll` defaults to `"0s"`. `needs` lists `worktree`,
`commit`, or both. Actions do not accept `needs`.

In Lua, every declaration lists its fields under `settings`. The JSON that
`kontora plugin describe` prints uses other names: `wait_modes`,
`channel_types` and `actions` for the lists, and `fields` for each
declaration's settings.

| Settings key | Value |
|--------------|-------|
| `name` | Required, unique in its list. |
| `type` | Required: `string`, `bool`, `int`, `duration` or `string_list`. A duration is a string such as `"30s"`. |
| `required` | `true` makes the config set the field even when it has a default. |
| `default` | A value of the declared type, used when the setting is absent. |
| `enum` | Allowed values, for `string` only. |
| `sensitive` | `true` masks the value in `kontora config`. The value is still in the YAML, so keep credentials out of `with`. |
| `doc` | Optional description. |

## Add a Human review queue

```lua
local k = require("kontora")

return k.plugin {
  name = "review-outcomes",
  version = "1",
  web_views = {
    { id = "review", kind = "human_review_queue", label = "Review outcomes" },
  },
}
```

Use a lowercase slug that starts with a letter for `id`. The ID must be unique
within the configured plugin. The only supported `kind` is `human_review_queue`.
Use a single-line `label` of 1 to 64 characters without surrounding whitespace.
Kontora renders the label as text and owns the view and its controls.

Before enabling the script, upgrade every Kontora process that loads it,
including the daemon and local CLI. Older versions reject `web_views`.
Save the script under `plugins_dir` and set `plugins.review-outcomes.path`
to its filename. Check the applied `web_views` in `GET /api/config`. Each entry
has `plugin` (the config key), `id`, `kind`, and `label`. A successful reload
updates the board. A rejected reload keeps the previous config and views.

Open **Review outcomes** from the primary **Human review** column. The queue
captures the column's matching primary tickets in board order when it opens.
**Skip** advances in the current session without changing the ticket. A ticket
without a Final Outcome cannot be marked done from the queue.

**Mark done** uses the normal Done transition with the `review_revision` from
exact ticket detail. On `409 Conflict`, read the ticket and inspect it again.
If the result is unknown, read the same ticket to check its status. Do not retry
automatically. See [Review completion](https://worksonmyai.github.io/kontora/api/#review-completion).

## Callback inputs

API version 1 includes `api_version = 1` in every plugin context and adds
`e.plugin` to lifecycle callbacks. Upgrade the daemon and CLI before adding
`api_version` to a script. Older binaries reject the descriptor key.

A wait's `probe(input)` receives:

- `plugin`: `{name, instance, kontora_version, settings}`. `settings` is the
  plugin's `with` map with defaults.
- `mode` (qualified), `settings` (the node's `with` map with defaults),
  `wait_id`, `ticket_id`, `node_id`, `execution_id` and `poll_count`.
- `entered_at` and `deadline` as timestamp strings.
- `worktree`, `repo_path`, `repository`, `branch`, `base_branch` and `commit`
  when available. `commit` is the commit frozen at wait entry.

A probe returns `nil` to keep polling, or a table with `port` and optional
`summary`, `output` and `retry_after`, a duration string.

An action's `run(input)` receives `plugin`, `mode`, `settings`, `ticket_id`,
`node_id`, `execution_id`, `visit_id` and `invocation_id`, plus `worktree`,
`repo_path`, `branch` and `base_branch` when available. It returns one table
with a declared `port` and optional `summary` and `output` strings. Any other
field is an error for legacy actions. A retry of the same visit has the same `visit_id`.

API 2 actions and probes receive bound `worktree`, `commit` and
`previous_outputs` when requested. An action or completed probe can return
structured `outputs` alongside `port`. `output` is diagnostic text. A pending
probe must not return `outputs`. See `kontora skills show pipelines 'Plugin workflow inputs'`.

A channel's `deliver(channel, event)` receives a `channel` table with
`plugin`, `name`, the qualified `type`, `settings`, and `secret` when a
credential is configured. `event` has `kind` (`status` or `waiting`), `ticket`
(the ticket ID), `from`, `to`, `at`, `title`, `stage`, `branch`, `repo_path`,
`project`, `summary`, `last_error`, `question` and `text`. Optional fields can
be absent. `text` is the notification Kontora rendered. Return no values on
success, not even `nil`.

## Host functions

These functions work inside callbacks and event handlers, not while the script
loads:

- `k.json.encode(value)` and `k.json.decode(text)`. `k.json.array(t)` marks a
  list, including an empty one. JSON `null` decodes to `k.json.null`.
- `k.log.debug`, `k.log.info`, `k.log.warn` and `k.log.error(message, attrs)`.
  The daemon writes them to the plugin log. `plugin call` writes them to stderr.
- `k.duration(text)` returns the seconds in a duration such as `"2m"`.
- `k.remaining_time()` returns fractional seconds left before the callback
  deadline, or `nil` if there is no deadline. Leave time to return the result.
- `k.permanent(message)` and `k.retry_after(delay, message)` build values for
  `error(...)`. `k.retry_after` sets a minimum delay before the next attempt.
- `k.http.request { url, method, headers, body, timeout }` returns
  `{status, headers, body}` and `body_error` if the read failed. Check the
  status before retrying a write. The server may already have accepted it.
  It does not follow redirects and reads at most 4 MiB of the body. `method`
  defaults to `GET` and `timeout` to `"30s"`. Direct requests return redirects.
  API 2 direct requests need an exact `http:ORIGIN` grant.
- For a named API 2 provider, replace `url` with `provider` and `path`.
  Request `provider.http:NAME`. The operator sets the origin and optional
  bearer token. Use only `Accept`,
  `Content-Type`, `User-Agent`, `Idempotency-Key`, `If-Match`, `If-None-Match`,
  `If-Modified-Since` and `If-Unmodified-Since`. The host rejects `1xx` and
  all `3xx` except `304`. In fixtures, named request headers have string
  values. Direct request headers and all response headers use arrays of strings.
- `k.exec { cmd, dir, env, stdin, timeout, stdout_tail }` runs `cmd`, a list of
  the executable and its arguments, without a shell. It returns
  `{code, stdout, stderr}`, and a non-zero exit is a result. It keeps the
  first 1 MiB of each stream; `stdout_tail = N` keeps the last N bytes of
  stdout instead. Legacy scripts inherit the host environment except for
  Kontora's web and operator token variables. API 2 starts with an empty
  environment. Use an absolute executable path. Overrides require `exec:*`.
- `k.state.get(key)`, `k.state.set(key, value)`, `k.state.delete(key)` and
  `k.state.update(key, fn)` keep JSON values in a file under `plugins_dir` on
  the daemon host, separate for each config key. `update` can call `fn` more
  than once, so keep `fn` free of side effects. Do not store secrets there.

`k.tickets` and `k.automations` use the running daemon or scripted fixture
hosts. See
`kontora skills show plugins 'Call the daemon from Lua'`.

The runtime is Lua 5.1 with restricted `base`, `string`, `table`, `math` and
`coroutine` libraries. `os` has only `time`, `date`, `clock`, `difftime` and
`getenv`. There is no `io` library. Legacy `require` accepts only `"kontora"`.
API 2 also supports package modules. API 2 views and background subscriptions
and schedules have separate slots from workflow callbacks. Legacy calls to one
plugin run one at a time. A probe has up to 60 seconds, subject
to the workflow wait deadline. An action has its node's `timeout`, and an
event handler has 30 seconds. Kontora discards
Lua globals after a callback times out, is canceled or panics, so keep data
that must survive in `k.state`.

## Subscribe to lifecycle events

For durable API 2 subscriptions, see `kontora skills show plugins 'Recover event delivery'`.
For best-effort handlers, add an `on` table to `k.plugin`. The supported keys are
`ticket_created`, `status_changed`, and `worktree_removed`. Each value is a
function that receives one event table.
Use `e.id` for the event ID and `e.ticket_id` for the ticket ID. For
`status_changed`, `e.from` and `e.to` are the previous and new status. The
table also has `kind`, `at`, `title`, `project`, `repo_path`, `pipeline`,
`stage`, `branch`, `worktree` and `via_plugin`. Both numbered APIs provide plugin
context and settings with defaults in `e.plugin`. Unversioned scripts have no
`e.plugin` field.
Return no value or `nil` as the first result. Kontora ignores later results.
The daemon logs handler errors and does not retry them.

`kontora plugin list` shows the active `on` event names in `events`. It lists
API 2 `subscriptions` separately with `id` (`PLUGIN/SUBSCRIPTION`), `event` or `topic`
and `durable` (`false` for best-effort delivery). A rejected reload keeps the
previous declarations.

The `on` handlers share one queue per plugin. Each best-effort subscription
has its own queue. Each queue holds up to 64 pending events and processes them
in order. A daemon restart discards pending best-effort events.

`plugin list` and `plugin inspect` report the same `events_dropped` total per
plugin name. Each full queue adds one drop per rejected delivery. Removing a
subscription, restoring it or switching to durable delivery keeps earlier drops.
Durable retries and failures do not count. Only a daemon restart resets the total.
`plugin inspect NAME` breaks down `queue_drops` by `plugin:NAME` for `on` and
`subscription:NAME/ID` for best-effort subscriptions. `historical: true` marks
queues no longer in use for best-effort delivery. Dropped events have no trace.

`via_plugin` is `true` for `ticket_created` when a plugin host call creates the
ticket, or for `status_changed` when the call changes an observed ticket's
status. If the call moves an externally created ticket before Kontora first
observes it, the `ticket_created` event has `via_plugin: false`. A handler that
skips `via_plugin: true` events can still process that creation.
An immediate passive epic change counts only if the write changes the derived
status. Unrelated events, earlier edits, and later worktree removals stay unmarked.

Kontora skips the writing plugin and plugins already in the trigger chain.
For example, if one plugin starts a run and another adds a note during a wait
probe, neither receives the note event. This also applies after a daemon restart.
Prevent loops across `k.exec`, hooks and automation runs in your own code.

Use `plugin call ... event --fixture FILE` to test one legacy handler. For
API 2, use `plugin test` with `method: event` for `on` or `method: subscription`
for `subscriptions`. Test real delivery only on an approved scratch board.

## Explain evidence in Pi

Declare `plugin_tools` in `required_features`. Each entry in `tools` needs `id`, `label`, `description`, `snapshot` and `run(input)`. The snapshot contract must match one producer port. Return plain text using only `input.snapshot` and `input.args`. Optional `fields` describe public string, int or bool arguments without defaults. Do not call the host, including logging. Arguments and output each have an 8 KiB limit. The daemon allows three seconds per call and 32 calls per invocation across all selected tools.

Use a graph agent stage with `plugin_tools: {ci: forge/explain}` and set `bindings: {ci: {node: ci, port: pass}}` on the agent node. Enable the loopback web listener. The effective agent must be Pi. Call `kontora_plugin_ci` only in that invocation. For offline tests use `method: tool` and assert `result.text` as in `docs/examples/plugins/forge-ci/tests/explain.json`.

## Handle a Telegram review

A Telegram channel with `review` works without Lua. To change the heading or withhold **Done**, declare `telegram_handlers` in `required_features` and set `review.handler: PLUGIN/HANDLER` on the channel. Each entry in `telegram_handlers` needs `id`, `render(input)` and `on_click(input)`.

`render` reads `input.ticket`, `input.outcome` and `input.can_complete`. Return `k.telegram.review{heading='...', done=true}`. `on_click` also gets `input.user_id`. Return `k.telegram.complete_review()`. Return `nil` from either callback to decline. Kontora inserts the Final Outcome and checks the user, message and ticket revision itself. Lua cannot select a ticket or chat.

A failed or declined `render` sends the outcome without **Done**. A failed or declined `on_click` leaves the ticket unchanged. Each callback has three seconds and cannot call the host, including logging. For offline tests use `method: telegram_render` and `method: telegram_click` as in `plugins/telegram-review/tests/`.

## Publish a topic

Use `plugin_events` for notifications. Declare `topics` with matching versions and public fields on both packages. Request and grant `events.publish:TOPIC` on the sender and `events.subscribe:TOPIC` on the receiver. Set `event_routes` on the publisher to map a topic to a list of `PLUGIN/SUBSCRIPTION` IDs. The receiver uses `topic` instead of `event` and requires `durable = true`.

Only actions, commands and schedules can call `k.events.emit {topic='build', request_id=id, data=report}`. The returned `event_id` confirms admission. Reuse the same request ID and data on retry within 24 hours. Deduplicate delivery by `input.event.id`. A [signed webhook](https://worksonmyai.github.io/kontora/api/#plugin-webhooks) can request an earlier poll, but only the probe chooses the port. Never use a notification as deployment evidence.

Test the [Forge CI receiver](https://worksonmyai.github.io/kontora/plugin-fixture-operations/#test-a-topic-receiver) separately. A scripted `events.emit` returns an acceptance without routing the event.

## Recover event delivery

API 2 lifecycle `subscriptions` entries have `id`, `event`, `handle(input)` and optional
`durable` and `timeout`. Read `input.event`, `input.attempt` and `input.plugin`.
The events are `ticket_created`, `ticket_updated`, `status_changed`, `note_added`,
`worktree_created`, `worktree_removed`, `stage_started`, `stage_completed`,
`stage_failed`, `wait_entered`, `wait_released`, `workflow_completed`,
`outputs_published` and `automation_completed`. Use the IDs to inspect accepted
data. The daemon skips the writer and plugins already in the trigger chain.

Set `durable = true` to journal attempts per daemon and board. External edits
are durable only from the recorded observation. Deduplicate effects using the
subscription and `input.event.id`: a lost acknowledgement can cause a repeat.
Pending attempts run in order per subscription. Raise `k.retry_after` with
`error(...)` for a longer delay. Permanent errors or six failed attempts stop
retries. `on` and non-durable subscriptions do not provide this recovery.

1. On the authenticated target daemon, inspect `kontora plugin deliveries`.
   Check `state`, `reason`, `attempts` and `next`. Let `pending` work finish.
2. For `failed`, check the provider for an existing effect. After fixing the
   cause and getting approval, `kontora plugin redeliver PLUGIN/SUBSCRIPTION EVENT_ID`
   requeues that pair with the same ID. Recheck delivery status.
3. `quarantined` means an ambiguous ticket write or a changed subscription.
   Compare the ticket with the provider and reconcile the effect manually.
   Only then can an operator use the stored `identity` from `plugin deliveries`:
   `kontora plugin resolve-delivery PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm`.
   The daemon records `cancelled` and `resolved_at` without replay, even after removal.
   For `automation_completed`, use the original config path so the daemon can verify
   the terminal run, invocation and pending events in the correct automation store.
   Do not delete the journal or replay against new code.
   Drain outstanding work before changing package contents, settings or grants.

Use `hooks` instead for synchronous `worktree_created`, `stage_start` and
`stage_end` decisions. Lua hooks run after shell hooks. Return `nil` or `true`
to allow, `false` to refuse. JSON `null` fails the hook. Set `on_failure` to `pause` or `warn`.
Use `schedules` for independent callbacks without an agent. The daemon skips
overlapping slots and slots more than one minute late. It records admission
before invoking `run` and does not replay the slot after restart.

## Call the daemon from Lua

Use daemon callbacks or scripted fixture hosts. Ordinary local calls, including
local doctor callbacks, cannot use these resources.

For API 2, look up each operation in `kontora plugin schema` under `host`.
Request its permission in Lua and get the matching operator grant. For example,
a command that only adds a note needs `tickets.note`, not `tickets.write`.
Use the inspected revision. The command below has no result fields:

```lua
run = function(input)
  k.tickets.note {
    id = input.ticket_id, source = input.source, revision = input.revision,
    request_id = input.request_id, text = "Requested a second review",
  }
  return {}
end,
```

Use one options object except for `k.tickets.get(id)` and optional arguments
to `k.tickets.list()`. For writes supply `source = "primary"`, exact `id`,
inspected `revision` and a distinct, stable `request_id` per operation.
On `conflict`, inspect the changed resource. On `uncertain`, check whether the
write took effect. Do not change the revision or request ID to force a retry.

For remote commands, treat `input.request_id` as opaque. The owner scopes
command and resource IDs to `remote_access.id`, the plugin board and the
authenticated client. This includes workflow releases and automation starts.
The browser keeps the original ID.

- `k.tickets.note` requires exactly one nonblank `text` or `body`. Use `parent`
  for a reply. Fixtures check these fields and require the inspected revision.
- `k.tickets.create` takes no `id` or `revision`. Supply a request ID to make
  a repeat identifiable. An ordinary ticket defaults to an unscheduled `open` draft.
- `k.workflows.waits { id = id }` returns an object. For `k.workflows.release`,
  use its `revision`, `execution_id` and `wait.id` as `wait_id`. Give a reason.
  Omit `port` for a human wait. A plugin wait requires a port. A receipt means
  acceptance, not that the workflow has advanced.
- `k.automations.run` takes the definition's ID and revision from
  `k.automations.get { id = id }`. To stop its inspected `current_run`, pass
  the automation ID, the run's `n` and the run's revision to `k.automations.stop`.

See [API 2 resources](https://worksonmyai.github.io/kontora/plugin-development/#api-2-permissions-and-resources).

For unversioned and API 1 scripts:

- Read ticket details with `k.tickets.get(id)`. List board tickets with
  `k.tickets.list()` or include hidden tickets with
  `k.tickets.list { include_hidden = true }`.
- Create a draft with `k.tickets.create { title = "Review", path = "/repo", status = "open" }`.
  Unlike API 2, omitting `status` on an ordinary unscheduled ticket defaults to
  `todo` and can start work immediately.
  Add a note with `k.tickets.note(id, body)`. The note author is `plugin:<name>`,
  where `<name>` is the plugin's config key.
- Use `k.tickets.move(id, status)` to change status and `k.tickets.run(id)` to
  queue a run. A probe or action cannot move or run its own ticket. Use full
  ticket IDs.
- Start an automation by its config key with
  `k.automations.run(key, { request_id = request_id, input = input })`.
  Omit either field or the whole options table. The result is the run, with
  trigger `plugin`.

Kontora can repeat a probe. Put ticket writes in an action or event handler.
If a probe starts an automation, reuse the same `request_id` and `input` for the
same run.

## Manage installed packages

Use `kontora plugin installed --config FILE --json` and `kontora plugin dependencies NAME --config FILE` for saved references. Repeat `--config` for shared stores. Check `plugin inspect` separately for the applied version. A missing version or provider declaration cannot be inferred without Lua.

Installation and import leave the board config unchanged. To copy an application's definitions,
stop the daemon and unset `KONTORA_URL`. Configure a digest-pinned instance first.
For example, with instance `releases`, project `demo` and agent `worker`:

```sh
kontora plugin app releases --config scratch.yaml --prefix rel --project demo --agent worker
```

Review the package identity, requested capabilities, prompts, tools and executable steps.
Check existing tickets for `rel-ship`. They can start when the daemon runs.
`--automations` separately selects automations. Automatic starts are disabled, but manual and plugin starts remain possible.
The CLI adds no grants, providers, hooks or board defaults. Assistant requires approval even for preview.

After approval, repeat the same command with `--apply PREVIEW_DIGEST`, not the archive digest.
If the config, package or selection changes, review again. The CLI backs up the config privately,
adds the reviewed YAML and leaves the daemon stopped. The operator owns these copies.
Upgrades and removal leave them alone. Check `plugin dependencies` for references and remove unwanted copies separately.
Finish or cancel jobs before stopping the owner. Unresolved jobs can block disable and uninstall even after a manual edit.

Only local operators can change the store. Stage agents cannot use `plugin app`, install, disable, uninstall, export or import. If you cannot identify and stop every consumer, inspect only. Older binaries ignore leases. Finish outstanding work and remove consumers before maintenance. Preview `plugin disable NAME --config FILE` before adding `--apply`. Save the reported backup. Preview `plugin uninstall DIGEST --plugins-dir DIR --config FILE` with every config before adding `--apply --exclusive --backup FILE`. Reinstall the outside-store backup with the original digest and restore config separately. Keep state and receipts.

`plugin export --config FILE --output FILE` writes a selection. Transfer the manifest and digest-named archives. Use `plugin import FILE --archives-dir DIR --plugins-dir DIR --sha256 DIGEST` with an independently trusted manifest digest and a fresh unwatched store. Retry the same import after partial failure. Supply local sources, settings, credentials, grants and bindings separately.

## Validate and enable

1. In a scratch config, use `path` for a legacy script or `package` and minimal
   `grants` for API 2. See `kontora skills show config Plugins`. Use the
   config key as the prefix for the wait or action `mode` or the channel `type`.
   For example, the wait starter under `plugins.ci` provides `ci/check`.
2. For a graph wait, set a positive `timeout` and add one edge for each declared
   port plus `timeout`. For a notification channel, configure the delivery route
   under `notifications`. Read `kontora skills show config 'Notification channels'`.
3. Run `kontora doctor --config /absolute/path/to/scratch.yaml` to check the
   configured script and settings. Plain `doctor` does not run plugin callbacks.
4. Use `kontora workflow-simulate --config FILE --pipeline NAME --preflight`
   to explore graph routes. The simulator runs no callbacks or commands and
   does not verify that a ticket has the checkout a wait needs.
5. After the operator approves, apply the config on the daemon host. Check
   `kontora plugin list` for reload errors. A failed reload keeps the previous
   config and runtime. Changing `plugins_dir` requires a daemon restart.

## References and examples

- [Plugin development](https://worksonmyai.github.io/kontora/plugin-development/): Lua reference and offline recipes for fake `gh`, loopback Slack, and graph simulation.
- [Plugins](https://worksonmyai.github.io/kontora/plugins/): setup examples for Slack and GitHub, and reload diagnostics.
- [Build status example](https://github.com/worksonmyai/kontora/blob/main/docs/examples/plugins/build-status.lua): a polling wait with separate plugin and node settings. The development guide shows how to test it against a local HTTP fixture.
- [Review outcomes example](https://github.com/worksonmyai/kontora/blob/main/docs/examples/plugins/review-outcomes.lua): a web view declaration without callbacks.
- [Bundled Slack script](https://github.com/worksonmyai/kontora/blob/main/plugins/slack/plugin.lua) and [bundled GitHub script](https://github.com/worksonmyai/kontora/blob/main/plugins/github/plugin.lua): full channel and wait examples. Read them for reference without calling the real services.

The linked pages may describe a newer version than the installed binary.

## Compatibility

Upgrade every daemon and CLI that reads the config or shares the ticket store
before enabling plugins. Check `kontora version` if `kontora skills list` does
not include `plugins`. Use `kontora plugin -h` to check which plugin commands
that binary supports. Do not assume a script from the current site works on
an older binary.

Upgrade all readers before using `package`, `grants` or workflow node `inputs`.
Leave existing scripts and parked waits unchanged. Verify archives against an
independently obtained SHA-256. Install stores a verified archive. Rollback
verifies an installed version. Both print the `package` setting to apply;
neither activates a version. After approval, restore the verified path, grants
and settings and check the reload. Before downgrading,
finish API 2 workflows, drain deliveries and reconcile uncertain commands on
the newer daemon. Restore compatible config and verify it before stopping.
Keep the state, journal and receipts. See [rollback](https://worksonmyai.github.io/kontora/plugins/#roll-back-a-package-or-downgrade-kontora).
