# Plugin development

Write plugins in Lua 5.1. Use an API 2 package for new integrations. Existing unversioned and API 1 scripts still work as single files. See [Plugins](plugins.md) for installation, bundled examples and rollback.

[Start an API 2 package](#start-an-api-2-package), [test offline](#test-a-callback-offline), [look up permissions](#api-2-permissions-and-resources) or [port a script](#port-a-script-to-api-2).

## Choose an extension

Use a [graph check](configuration.md#workflow-graphs) for a command that passes or fails. Use a condition to route a review verdict. Neither needs Lua.

| Task | Declaration |
| --- | --- |
| Perform a step and choose an outgoing edge | An [action](#run-an-action). Make retries safe. |
| Poll an external service until it reports an outcome | A [wait](#poll-a-wait-mode). Keep the probe safe to repeat. |
| Let someone refresh a ticket panel | A [command and view](#add-commands-and-views). The command updates state and the view reads it. |
| Show checks for a selected report | A local [review report view](#bind-a-view-to-a-saved-report). |
| Explain a workflow result to a Pi agent | A [read-only tool](#explain-accepted-evidence) bound to a graph node and port. |
| Notify another package | A [topic](#publish-a-topic) and a durable subscription. |
| Decide whether a stage may start | A [hook](#choose-a-background-callback-or-hook). A subscription cannot stop a launch. |
| Show a searchable ticket list or resume a read-only scan | An [application page or job](#build-an-application). |
| Observe events or run periodic Lua without an agent | A [subscription or schedule](#choose-a-background-callback-or-hook). |
| Send a routed notification | A [channel](#deliver-a-notification). |

For a complete action, fixture, graph and scenario without a source checkout, run `kontora skills show plugins 'Test a workflow action'`.

## Inspect the installed API

Check `kontora version` and `kontora plugin -h` before using examples from a newer release. Run `kontora plugin schema` on each host to check feature support without loading a plugin:

```sh
kontora plugin schema | jq '.api_version, .features'
kontora plugin schema | jq '.host["tickets.note"], .["$defs"].NoteRequest'
kontora plugin schema | jq '.["$defs"] | {CommandDescriptor, CommandInput, ViewInput, ViewModel}'
```

`host` lists Lua functions. `$defs` describes declarations and data types. `x-lua` gives callback signatures. With a package path, `schema` also loads its public declarations. Use `--lua` for editor definitions. The schema describes the table you pass to `k.plugin`, not a fixture or the JSON from `plugin describe`.

## Start an API 2 package

Create a package with a passing fixture in a new directory outside the daemon's watched paths:

```sh
kontora plugin new --package ./report --template action
kontora plugin lint ./report
kontora plugin test ./report
```

Choose `action`, `application`, `channel`, `command`, `hook`, `schedule`, `subscription`, `view` or `wait`. `test` runs all JSON fixtures under `tests/` in path order. Each file starts with fresh state. An empty suite fails. Before an upgrade, compare declarations with `kontora plugin diff OLD NEW`. These offline checks cannot verify live provider access.

For a separate command and panel example, save this as `flags/plugin.lua`. The command changes a flag in plugin state, not the ticket. The panel reads that state without running the command.

```lua
local k = require("kontora")

return k.plugin {
  name = "flags", version = "1.0.0", api_version = 2,
  required_features = { "commands", "views" },
  permissions = { "tickets.read", "state.read", "state.write" },
  commands = {{
    id = "set", label = "Set flag", scope = "ticket",
    effects = { "Save the flag in plugin state" },
    fields = {{ name = "flag", type = "string", required = true,
                enum = { "watch", "clear" } }},
    result = {{ name = "saved", type = "string", required = true }},
    run = function(input)
      k.state.set(input.ticket_id, input.args.flag)
      return { saved = input.args.flag }
    end,
  }},
  views = {{
    id = "panel", kind = "ticket_panel", label = "Flag", commands = { "set" },
    render = function(input)
      local id = input.tickets[1].id
      return { components = {
        { type = "badge", text = k.state.get(id) or "clear" },
        { type = "form", command = "set", ticket = id },
      } }
    end,
  }},
}
```

```sh
kontora plugin check ./flags
kontora plugin describe ./flags
kontora plugin schema --lua ./flags
```

`check` and `describe` evaluate the entry point, not the handlers. For a single API 2 file, pass `package:./flags.lua` to `check`, `describe` or `call`. A bare script path selects the legacy runtime **before** Lua runs. `schema` and `test` always use the package worker. In YAML use `package: flags.lua`, not the CLI prefix. [Enable the example](plugins.md#install-an-api-2-package) with the three grants above.

Keep `plugin.lua` at the package root. Put optional modules under `lib/` and test data under `tests/`. The worker compiles every Lua module under `lib/` before activation. A syntax error rejects the package even if no callback has imported that module yet. `require("ci.client")` runs `lib/ci/client.lua` from the same package snapshot on first use. There is no system module search. Cyclic imports fail. An [application](#build-an-application) can include `app.yaml` and `prompts/*.md`. A source directory can also contain [pinned libraries](#preview-a-package-with-local-libraries) under `deps/` and `dependencies.json`. Keep the archive, editor files and generated definitions outside it.

The limit is 256 files totaling 4 MiB. Relative names are at most 100 bytes. Start each path segment with an ASCII letter, digit or underscore; later characters can also include `.` and `-`. Avoid symlinks, parent traversal and duplicate paths, including names differing only in case. Test data counts toward the limit and the digest. Never include real credentials.

### Test the command and panel together

Save this as `flags/tests/panel.json`. The fixture supplies the ticket snapshot, grants and initial command arguments. No board or credentials are needed.

```json
{
  "version": 2,
  "grants": ["tickets.read", "state.read", "state.write"],
  "steps": [
    {
      "method": "command", "id": "set",
      "input": {"request_id": "set-1", "ticket_id": "demo-1", "revision": "r1", "args": {"flag": "watch"}},
      "result": {"saved": "watch"},
      "state": {"demo-1": "watch"}
    },
    {
      "method": "view", "id": "panel",
      "input": {"tickets": [{"id": "demo-1", "revision": "r1"}]},
      "result": {"components": [
        {"type": "badge", "text": "watch"},
        {"type": "form", "command": "flags/set", "ticket": "demo-1"}
      ]}
    }
  ]
}
```

```sh
kontora plugin test ./flags ./flags/tests/panel.json
```

Expect `OK: flags (2 steps)`. Each callback runs in a fresh worker. The panel sees `watch` because the fixture shares state across steps. The Lua form names the local command `set`. The expected response uses `flags/set` because the fixture qualifies commands with the package name. On a daemon the config key sets that prefix. See [fixture operations](plugin-fixture-operations.md#callback-sequences) for host calls and error cases.

### Preview a package with local libraries

From the repository root, try the [release slots example](examples/plugins/release-slots/plugin.lua). It reserves a window in local plugin state. It cannot deploy anything.

```sh
kontora plugin test docs/examples/plugins/release-slots
kontora plugin dev docs/examples/plugins/release-slots
```

Open the printed loopback address. Each fixture supplies its own tickets, provider responses, clock and state. Without fixtures the preview tries a sample board. The preview shows read-only results, not a live daemon. Edit the package, then refresh the page. A failed reload keeps the last successful page. Stop with Ctrl+C.

The [manifest](examples/plugins/release-slots/dependencies.json) maps `lib/slots.lua` to the reviewed source `deps/slots.lua` and its SHA-256. To share a library, copy it into each source tree under `deps/`. Set `libraries` in `dependencies.json` to an object keyed by the destination `lib/` path. Each value needs `path` and `sha256`. Use `shasum -a 256 deps/slots.lua` from the package directory to check the file. After a change, review the new source before updating the pin.

Do not also create the destination file. Loading and packing resolve the library in memory. An unlisted source or a wrong digest prevents both operations. The archive includes the manifest and the resolved `lib/` files, not `deps/`. Verification and activation recheck the library digests. Nothing downloads modules or imports code from another instance.

## Start a script

```sh
kontora plugin new --wait ./my-ci.lua
kontora plugin check ./my-ci.lua
kontora plugin describe ./my-ci.lua
```

Without `--package`, `new` creates a legacy script and defaults to the wait template. Use `--channel` for a notification template or `--action` for an action template. The parent directory must exist. `new` refuses to overwrite an existing file. `check` loads the script, validates its descriptor, and warns about `min_poll` values below `10s`. `describe` prints the descriptor as JSON. Both commands execute the script's top level without calling handlers.

For the installed binary's authoring guide and starter examples, run `kontora skills show plugins 'Develop a plugin'`.

## Declare the plugin

Import `require("kontora")` and return the table from exactly one call to `k.plugin { ... }`:

```lua
local k = require("kontora")

return k.plugin {
  name = "my-ci",
  version = "1",
  waits = {
    {
      mode = "build",
      ports = { "pass" },
      default_poll = "1m",
      min_poll = "15s",
      probe = function(input)
        return { port = "pass", summary = "Example passed" }
      end,
    },
  },
}
```

| Plugin key | Value |
|------------|-------|
| `name` | Required nonempty string. The config key under `plugins` sets the namespace in a configured instance. |
| `version` | Optional version string for the plugin. |
| `api_version` | Lua number `2` for `package`. For `path`, use `1` or omit it for the unversioned contract. |
| `settings` | Optional list of field declarations for the plugin's `with` map. |
| `ticket_fields` | API 2. Optional public [ticket field declarations](#declare-ticket-fields). Require the `ticket_fields` feature. |
| `collections`, `collection_reads` | API 2. Optional [typed records](#share-typed-records) that this package owns, and records it reads from another package. Require the `collections` feature. |
| `waits` | Optional list of wait mode declarations. |
| `channels` | Optional list of channel type declarations. |
| `actions` | Optional list of action declarations. |
| `web_views` | Optional list of [web view declarations](#add-a-human-review-queue). |
| `on` | Optional table that maps lifecycle event names to handler functions. |
| `doctor` | Optional `function(plugin)` that returns diagnostic rows. |
| `min_host_version` | API 2. Minimum Kontora release, for example `"0.42.0"`. An unversioned development build cannot satisfy a minimum. |
| `required_features` | API 2. List of features the host must support. |
| `permissions` | API 2. List of [requested host permissions](#api-2-permissions-and-resources). |
| `commands`, `views` | API 2. Lists of [interactive commands and read-only views](#add-commands-and-views). |
| `jobs` | API 2. List of [resumable read-only jobs](#write-a-job-step). |
| `tools` | API 2. [Read-only callbacks for Pi stages](#explain-accepted-evidence). |
| `state_version` | API 2. Positive integer for [versioned state](#store-state). Omit for the legacy format. |
| `subscriptions`, `hooks`, `schedules` | API 2. Lists of [event handlers, synchronous decisions and scheduled callbacks](#choose-a-background-callback-or-hook). |
| `telegram_handlers` | API 2. List of [handlers for Telegram review messages](#handle-a-telegram-review). |
| `topics` | API 2. Map each [topic name](#publish-a-topic) to a version and public fields. |

Use nonempty names without `/` for wait `mode`, channel `type`, and action `name`. Names must be unique across all three lists. If you configure this script under `plugins.ci`, the mode is `ci/build` even though the script declares `name = "my-ci"`.

API 2 uses one namespace for these names and the IDs of commands, views, hooks, schedules and subscriptions. Use up to 64 characters matching `[a-z][a-z0-9]*([-_][a-z0-9]+)*`. Refer to local IDs inside the descriptor. Use `PLUGIN/ID` in the workflow or client. Unknown keys, duplicate IDs and invalid command references fail validation.

Both numbered APIs include `api_version` in plugin context. `version` names your release; `kontora_version` identifies the host. Neither is the package SHA-256 or the running instance's `active_runtime.install_id`.

For optional features, check `k.features.views` or another feature in a callback. The feature table is available after declaration, not while building the descriptor. Supported names are `actions`, `channels`, `collections`, `commands`, `durable_events`, `events`, `hooks`, `jobs`, `permissions`, `plugin_events`, `plugin_tools`, `providers`, `review_report`, `rich_views`, `schedules`, `state_store`, `telegram_handlers`, `ticket_fields`, `view_controls`, `view_queries`, `views`, `waits`, `workflow_bindings` and `workflow_inputs`. A feature is not a grant. Unknown required features prevent loading.

### Settings fields

Each `settings` list describes the `with` map at that level. In the JSON descriptor, each wait, channel, and action lists its settings under `fields`.

| Field key | Value |
|-----------|-------|
| `name` | Required nonempty key, unique in this list. |
| `type` | Required: `string`, `bool`, `int`, `duration`, or `string_list`. Integers fit within ±(2^53 − 1). Durations are strings such as `"30s"`. String lists preserve order. |
| `required` | If `true`, the config must set the field even if the descriptor has a default. |
| `default` | Value of the declared type to use when the setting is absent at call time. |
| `enum` | Nonempty list of allowed values, for `string` only. If present, `default` must match one of them. |
| `sensitive` | If `true`, `kontora config` masks the setting. The value is still stored in YAML. Do not put credentials in `with`. |
| `doc` | Optional description string. |

API 2 adds these types and constraints to settings, command `fields` and command `result`:

- `object` takes a nonempty `fields` list. `list` takes one `items` declaration without `name`, `required` or `default`. Nest at most 16 levels.
- `int` accepts `min` and `max`. `string` accepts `min_length`, `max_length` and a Go regular expression in `pattern`. `list` and `string_list` accept `min_items` and `max_items`.
- `credential` holds a name such as `CI_TOKEN`. Resolve it in a callback with `k.credentials.get(input.plugin.settings.token)` for a plugin setting named `token`. This needs `credential:CI_TOKEN` in both permission lists. It does not grant `os.getenv` access.

```lua
settings = {
  { name = "token", type = "credential", required = true },
  { name = "jobs", type = "list", min_items = 1, items = {
    type = "object", fields = {
      { name = "name", type = "string", required = true, pattern = "^[a-z0-9-]+$" },
      { name = "limit", type = "int", min = 1, max = 10, default = 3 },
    },
  } },
},
```

The applied catalog supplies field metadata for plugin, channel, action and wait forms. It omits sensitive defaults, including those in nested settings. Masking does not protect literals in source or YAML.

### Declare ticket fields

Use `ticket_fields` for public metadata that follows the ticket, not for
credentials, package settings or private state. The [triage package](https://github.com/worksonmyai/kontora/tree/main/docs/examples/plugins/triage)
adds this declaration to `k.plugin`:

```lua
required_features = { "ticket_fields", "commands" },
ticket_fields = {{
  name = "priority", type = "string", label = "Priority",
  enum = { "low", "normal", "high", "urgent" },
  filterable = true, sortable = true,
}},
```

Declare up to 64 distinct local names per instance. Use `string` (optionally
with `enum` or length constraints), `int` (optionally with `min` and `max`)
or `bool`. Fields are optional, without defaults. Values must match the type;
`false`, `0` and an allowed empty string are present values. `label`, `doc`,
`filterable` and `sortable` do not change the value contract. Ascending enum
sort follows declaration order, so `urgent` sorts first in descending order.

Test from the repository root without a daemon:

```sh
kontora plugin test docs/examples/plugins/triage
```

Expect both fixtures to pass. `tests/denied.json` checks that `tickets.read`
alone cannot query priority. `tests/next.json` checks the exact
`tickets.query` request from the `next` board command. One reply gives the
first of three matching drafts; the other has no matches. The command reports
the total and, if present, the first ticket ID and priority. It does not
schedule work. The example uses the **instance key** `triage` in both the
query and permission. If you change it, update those references, the fixture,
grants and [graph selections](configuration.md#select-ticket-fields) together.

**Read.** Request `tickets.read` and `tickets.fields.read:triage/priority`
and obtain both grants, even in the declaring package. Another instance can
request the same pair. Select values explicitly:

```lua
local row = k.tickets.get { id = id, source = "primary", fields = { "triage/priority" } }
local priority = (row.fields or {})["triage/priority"]
```

`tickets.query` accepts the same `fields` list, `field_filters` (one of
`equals`, `["in"]` or `present` per predicate) and one `field_sort` with `key`
and optional `desc`. Filtering or sorting alone also requires the exact read
grant but does not select the value. Repeat `schema_revision` with `cursor`
on subsequent pages. API 1 and ordinary view snapshots do not receive these
values.

**Write.** Only the declaring instance can use `k.tickets.patch_fields`.
Request and obtain `tickets.write` and the exact `tickets.fields.write:INSTANCE/NAME`
for every changed field. The example command deliberately requests neither.
After approval, use the inspected row, not a fresh read:

```lua
k.tickets.patch_fields {
  id = row.id, source = "primary", revision = row.revision,
  field_revision = row.field_revision, schema_revision = row.schema_revision,
  request_id = input.request_id, set = { ["triage/priority"] = "urgent" },
}
```

Use `unset = { "triage/priority" }` instead of `set` to clear it. A stale
revision or invalid member rejects the whole patch. Retry an identical write
with the same request ID. Ownership, editability and callback restrictions
still apply. `ticket_updated` reports the change without the field values.

**Upgrade and rollback.** Test the new package and compare its declarations
with the deployed version. Back up tickets and retain the old package, config
and graph. The [stored namespace](tickets.md#plugin-ticket-fields) uses the
instance key, descriptor `name` and host field format version, not the release
string or archive digest. Installing a package never adopts a user's `priority`
key. Restore compatible declarations or explicitly migrate incompatible data;
rolling back Lua or `k.state` does not roll back tickets. A changed selection
or contract cannot replace a running graph's snapshot. Restore the matching
config or inspect earlier effects before an explicit [workflow restart](configuration.md#select-ticket-fields).

### Share typed records

Use `collections` for objects that have their own external ID, such as issues
in a tracker. Use `ticket_fields` for a value that belongs to one ticket, and
`k.state` for data that no other package should read. Records are not
encrypted. Do not store credentials in them.

The [tracker package](https://github.com/worksonmyai/kontora/tree/main/docs/examples/plugins/tracker)
owns a collection and exports part of it:

```lua
required_features = { "collections", "commands" },
permissions = { "records.read:issues", "records.write:issues", "tickets.read" },
collections = {{
  id = "issues", version = 1,
  fields = { title, status, rank, { name = "sync_note", type = "string" } },
  exports = {{ version = 1, fields = { title, status, rank } }},
}},
```

`fields` uses the same declarations as [plugin settings](#settings-fields),
without `sensitive` fields and credentials. An export selects top-level fields.
Each selected field must match the stored declaration. A package can declare
16 collections, each with 8 exports.

The [triage-reader package](https://github.com/worksonmyai/kontora/tree/main/docs/examples/plugins/triage-reader)
copies the exported contract under an alias of its own:

```lua
permissions = { "records.read:issues", "tickets.read" },
collection_reads = {
  issues = { version = 1, fields = { title, status, rank } },
},
```

The operator selects the dataset and the owner in the
[config](configuration.md#plugin-records). Lua code only uses the local
collection ID or alias. A config whose import does not match an export of the
owner is rejected.

Test both packages from the repository root without a daemon:

```sh
kontora plugin test docs/examples/plugins/tracker
kontora plugin test docs/examples/plugins/triage-reader
```

**Read.** `get` returns one record. `query` returns `records`, `total`, the
collection `revision` and an optional `cursor`:

```lua
local page = k.records.query {
  collection = "issues", limit = 20, ticket = ticket_id,
  filters = {{ key = "status", equals = "open" }},
  sort = { key = "rank" },
}
```

You can filter and sort by any top-level `string`, `int` or `bool` field in
your contract. Integers sort as numbers. Records without the sort field come
last, and the external ID breaks ties. `limit` is 1 to 100 and defaults to 50.
Large records can end a page early, so always check `cursor`. Repeat the same
query with it. If any record in the collection changed, the call fails with
`conflict`. Restart from the first page.

**Write.** `put` replaces all of a record's data. Read the record first:

```lua
k.records.put {
  collection = "issues", id = record.id, revision = record.revision,
  request_id = input.request_id, data = { title = "Login fails", status = "closed" },
}
```

- For a new record, set `create = true` instead of `revision`. If the record exists, the call fails with `conflict`.
- Every change gives the record a new revision, including a deletion followed by a new record with the same ID. An old revision always fails with `conflict`.
- `delete` needs `collection`, `id`, `revision` and `request_id`.
- An ID is 1 to 256 bytes of text without control characters or surrounding spaces. It can contain `/` and `#`.
- Use request IDs as for [other writes](#api-2-permissions-and-resources). A retry needs the current write grant. `unavailable` and `cancelled` mean that nothing changed, so you can send the same request with the same ID again. After `uncertain`, read the record by its external ID to see whether the change was saved.

There are no transactions across records, collections, tickets or state.

**Tickets.** A record can reference up to 32 primary tickets. `link` and
`unlink` on `put` change the references, and an update without them keeps the
existing ones. They need `tickets.read`:

```lua
link = {{ id = ticket.id, source = "primary", revision = ticket.revision }},
unlink = {{ id = old.id, generation = old.generation }},
```

Use the ticket revision you inspected. Kontora refuses a stale revision, a
ticket in transfer and a ticket without a `created` time. The reference stays
in the record. It does not change the ticket file, its `deps` or `links`, or
whether the ticket is ready.

Each entry in `record.tickets` has an `id`, a `generation` and `resolved`.
`resolved` is `false` if the ticket was deleted or moved to another board, or
if a new ticket now uses its ID. Archiving and restoring a ticket keeps the
reference. Without `tickets.read`, a caller gets records without `tickets` and
cannot use the `ticket` filter.

**Restrictions.** Views, tools and job steps cannot call `k.records`. Use a
command, schedule or subscription. Commands from a
[connected server](plugins.md#use-a-plugin-on-a-connected-server) cannot use
records either. A change does not notify readers.

**Upgrade.** To add a field, increase `version` and declare the new field as
optional and without a default. Kontora rejects a reload if the new
declaration cannot read the stored records: a removed or changed field, a new
required field, or a lower version. After the first write under the new
version, the previous package cannot read the collection. Back up the
[records](configuration.md#plugin-records) before you upgrade. Keep an old
export while consumers still import it.

### Add commands and views

A workflow action returns a port. A command runs only on user request. A [job launcher](#write-a-job-step) returns a job ID. An ordinary command returns an object matching `result` (`{}` for no fields). The [flag example](#start-an-api-2-package) shows `fields`, `result` and a form bound to its command.

- Set `scope` to `board` or `ticket`. Supply `id`, `label` and either `run` or `job`. Optional `effects` are descriptions, not permissions. Set `confirmation` to a prompt to require explicit approval. `timeout` is a positive duration, capped at one minute.
- `run(input)` receives `plugin`, `board`, `source`, `request_id` and `args` with defaults applied. For ticket commands, `ticket_id` and `revision` identify the inspected ticket. The daemon checks the applied catalog and ticket revision again after waiting for the plugin. These checks do not lock the ticket during Lua execution.
- Keep arguments and results within 32 KiB each. Return plain display text, not markup or terminal escapes. Sensitive result fields are withheld from clients. Do not return secrets.
- Repeating the same request returns its recorded outcome. Reusing the ID with different input conflicts. Pass a stable key to external services that support deduplication. A timeout or lost acknowledgement does not prove that no effect occurred. See [command recovery](plugins.md#use-commands-and-views).

A command can declare public reasons for declining a request, for example `refusals = { no_report = "This ticket has no reported CI commit" }`. Use a local ID and a plain text message. Return `k.refuse("no_report")` directly from `run`. Do not raise it with `error` or put it inside the result object.

The host records `failed` with code `refused` only after a clean return with no host calls except known resource reads. A refusal after a write, HTTP request, exec, log, state access or other host call leaves the outcome `uncertain`, even if `pcall` caught an error. A permanent error stops retries where applicable. It does not prove that the command had no effect.

A view declares `id`, `kind`, `label`, `render` and optionally `commands`, a list of its own plugin's command IDs. `render(input)` gets `input.tickets`, **not** plugin settings or a live daemon client. With `state.read`, it can also use `k.state.get` on a snapshot. Even with other grants, a view cannot call resource methods, write state, read credentials or environment values, execute programs or make HTTP requests. Fetch external data in a command, subscription or schedule and cache it in state.

| View kind | Ticket snapshot |
|-----------|-----------------|
| `card_badge` | A batch of 1–100 visible primary tickets. Set `ticket` on each top-level component. |
| `ticket_panel`, `ticket_tab`, `workflow_evidence` | One primary ticket with `revision`. `runs.read` adds run history and `workflows.read` adds graph execution data when available. |
| `queue`, `board_filter` | Visible primary tickets. Return a `ticket_list` with the selected IDs in display order. |
| `page` with `query` | One [page of matching tickets](#build-an-application). Requires `tickets.read`. |
| Unpaged `page`, `today_widget`, `settings`, `command_menu` | Visible primary tickets with `tickets.read`, otherwise an empty list. |

The first three rows require `tickets.read`. Rows include `id`, `source`, `title`, `status`, `stage`, `pipeline` and, when available, `branch`. Only refer to IDs in the snapshot. Projections have a three-second deadline and can be cached for 30 seconds. Keep them deterministic.

Return `{ components = ... }`. For an empty view use `k.json.array({})` as the list. Clients render the controls; do not send HTML, scripts or escape sequences.

| Component `type` | Content |
|------------------|---------|
| `text`, `badge`, `stat`, `key_value` | `label`, `text` or `value` strings. Optional `tone`: `ok`, `warn`, `error` or `neutral`. |
| `progress` | `value` as an integer string from `"0"` to `"100"`. |
| `table` | `columns` (1–16 headings) and `rows` of matching string cells, up to 200 rows. |
| `ticket_list` | `tickets`, up to 200 unique ticket IDs. |
| `link` | An absolute HTTPS `url` without credentials or a query string. |
| `button`, `form` | A `command` listed by this view. The host collects arguments and confirmation. |

A ticket command uses the control's `ticket`, then the nearest ancestor's `ticket`, then the requested detail ticket. For a standalone queue control, the selected ID must appear in a `ticket_list` and match any fixed target. Board commands ignore ticket IDs. Only the host adds `target_revisions` to the response.

Use `children` for nesting. Stay within four component levels, 256 components, 4 KiB per string and 256 KiB for the model. The older `web_views` key below has a separate, fixed schema.

### Build an application

Start with a working package outside the daemon's watched directories:

```sh
kontora plugin new --package ./my-app --template application
kontora plugin lint ./my-app
kontora plugin test ./my-app
kontora plugin dev ./my-app
```

[Release Center](examples/plugins/release-center/plugin.lua) combines a page, a ticket tab and a job. You can use each feature separately. Connect directly to the owning daemon from the web board or connected TUI. Older clients and peer boards cannot use these extensions.

#### Page tickets before rendering

Add `view_queries` to `required_features` and `tickets.read` to `permissions`. Set `query` on a `page`. Release Center also requires `view_controls` for the scan button's inspection:

```lua
{
  id = "list", kind = "page", label = "Release Center", toolbar = true,
  query = { filters = { "text", "project", "status" },
            sort = { "title", "created_at" }, page_size = 2 },
  features = { "view_controls" }, commands = { "scan" }, render = list,
}
```

`toolbar` adds a shortcut. `query.page_size` selects 1–100 rows before Lua runs. In contrast, [table controls](#add-row-actions) only page through rows Lua already returned.

The daemon filters visible, nonarchived primary tickets. `text` matches part of the title or ID without regard to case. `project` and `status` match exactly. The first declared sort key is the default. The daemon sorts in ascending order and breaks ties by ticket ID.

`input.tickets` contains only the selected rows. `input.page` contains the normalized `query`, matching `total`, opaque `snapshot` and optional `next` cursor. Without `query`, the renderer gets its original input without `page`. Lua cannot fetch another page. The host checks [the inspected page](api.md#plugin-views) again before running a control.

#### Group related information

Add `rich_views` to `required_features` and to `features` on a `page` or `ticket_tab`. Use plain text. Omit HTML, scripts, terminal escapes and file paths. The host renders the components on desktop and phone. The TUI displays the content in sequence.

| `type` | Content |
| --- | --- |
| `section` | A `label` and nonempty `children`. |
| `tabs`, `timeline` | Optional `label` and one or more `tab` or `event` children, respectively. |
| `tab`, `event` | A `label` and nonempty `children`. Use only inside the matching parent. |
| `code` | Nonblank `text`. Can include newlines and tabs. |
| `diff` | `lines` with 1–200 entries, each with `kind` (`context`, `add` or `remove`) and single-line `text`. |

#### Write a job step

Add `jobs` to `required_features`. Request `jobs.run` and any named HTTP provider the job needs. The operator must grant `jobs.run` and [bind the provider](configuration.md#plugin-providers). Declare a confirmed board command with a local `job` name instead of `run`:

```lua
commands = {{ id = "scan", label = "Scan readiness", scope = "board",
  confirmation = "Run both readiness checks?", job = "readiness" }},
jobs = {{ name = "readiness", step = readiness }},
```

Each `step(input)` runs in a fresh worker. `input.args` contains the validated arguments. Use public values only. `input.attempt` counts invocations, including retries. Choose the next operation from `input.checkpoint`, not the attempt number. The first invocation has no checkpoint.

- To continue, return a JSON object as `checkpoint`, for example `{ checkpoint = { first_ready = true }, progress = "Checked 1 of 2" }`.
- To finish, return a nonblank string, for example `{ result = "Ready" }`. Never return both `checkpoint` and `result`.

Keep the checkpoint and result within 32 KiB each. Use plain text for the result and optional `progress` (up to 512 characters). Keep credentials and provider responses out of saved data and display text.

A step can only make bodyless `GET` or `HEAD` requests through a dedicated named provider. Even a `GET` fails if the binding also permits writes. No direct URLs, state access, logging, ticket calls or executables are available. Choose endpoints safe to call again after a crash. Keep mutations in workflow actions with explicit approval and recovery.

The daemon runs at most four steps concurrently and one per instance. It allows 60 seconds per step, three retries per failed step and 1,024 attempts within 24 hours per job. It accepts up to 64 unfinished jobs. See [offline job fixtures](plugin-fixture-operations.md#test-a-page-and-a-job) and [recovery](plugins.md#recover-a-job).

#### Propose board configuration

Put an optional [app.yaml](examples/plugins/release-center/app.yaml) at the package root. Use `version: 1` independently of the Lua API version. The operator reviews these additions separately from package installation.

- In `templates`, name a local pipeline and omit `projects`. In `pipelines`, use version 2 graphs. Agent nodes name a local stage and omit `agent`.
- In `stages`, use `prompt` or `prompt_file: prompts/review.md`. The CLI copies text from verified files directly under `prompts/`. It parses stage prompts without executing helpers.
- Use `self/NAME` for plugin action and wait modes and for stage tools. The CLI substitutes the instance name. Built-in `human` and `deployment` waits keep their names.
- Optional `automations` can also use `prompt_file`. Leave the path, agent and trigger project to the operator. Do not request a bot or unattended access.

The operator [selects the prefix, project and agent](plugins.md#review-the-proposed-workflow). For example, `--prefix rel` turns `ship` into `rel-ship`. Keep the Lua IDs local. The prefix does not change `scan` or `list`.

### Bind a view to a saved report

The owner's web board shows the panel in **Changes**. Connected boards cannot use `review_report` views or any commands they reference, even through another view.

For this panel, add `review_report` and `view_controls` to `required_features` alongside `views` and `commands`. Request `tickets.read`. Declare the view with `kind = "workflow_evidence"`, `features = { "view_controls", "review_report" }` and `commands = { "refresh" }` for a ticket-scoped command.

Read `input.tickets[1].review` in `render` and `input.review` in the inspected command. The host supplies `id`, `project`, `stage`, zero-based `run`, `project_revision`, `provider_revision`, optional `head` and optional `external = { repository, review_id }`. The ID in `review_id` is a string. This contract exposes neither report text nor files. A direct command has no inspected report; don't guess the latest one.

Render from state only. Include the ticket, report ID and both opaque revisions in cache keys so a project or provider change can't reuse the old snapshot. Set `expires_at` on the view to the snapshot deadline in Unix seconds. Don't extend it when rendering cached data.

With `config.read`, the inspected command also gets `input.review.project_path`. Compare it with the path from `k.projects.list({})` and check `review_evidence` and `github_repo` before contacting a provider. Don't trust command arguments for the association.

See [GitHub Review](plugins.md#github-review) for the grants. Its [offline fixtures](plugin-fixture-operations.md#test-a-row-action-and-expiry) copy the selected report ID into the command's `input.inspection.report_id`. Run `kontora plugin test ./plugins/github-review` from the checkout.

### Add row actions

Add `view_controls` to the package's `required_features` and set `features = { 'view_controls' }` on each view that uses the extension. Supported kinds are `page`, `queue`, `ticket_panel`, `ticket_tab` and `workflow_evidence`.

- A `table` can set `searchable = true`, `sortable = true` and `page_size` from 1 to 200. Clients search, sort and page through the same snapshot. Use `chart` with `columns` and `rows` for data that clients can display as a table.
- Put `button` or `form` controls in `table.actions`. Each needs a one-based `row` in the original table, a snapshot `ticket` and a ticket `command`. A row action does not use the queue selection. Do not nest controls within it.
- On a control, set `preset` to lock public string, integer or boolean arguments. Set `choices` to offer nonempty lists of strings for other public string fields. The selected values must match the command schema. Use `disabled_reason` to explain why an action is unavailable.

The [example](examples/plugins/release-slots/plugin.lua) offers two region presets for the same ticket and command. The clients and daemon check the inspected control again before dispatch. Direct commands can still run outside a view. Check business rules in `run` before applying any effect.

### Add a Human review queue

Add `web_views` to `k.plugin`:

```lua
web_views = {
  { id = "review", kind = "human_review_queue", label = "Review outcomes" },
},
```

Each entry requires exactly three string fields:

| Field | Value |
|-------|-------|
| `id` | A lowercase slug that starts with a letter, such as `review-outcomes`. It must be unique within the configured plugin. The key under `plugins` and the `id` identify the view together. |
| `kind` | `human_review_queue`, the only supported kind. |
| `label` | A single-line label of 1 to 64 characters without surrounding whitespace. Kontora renders it as text. |

Kontora owns the queue's placement, filters, order, and controls. The declaration
cannot supply URLs, callbacks, or browser code.

Upgrade every Kontora process that loads the script, including the daemon and
local CLI, before enabling `web_views`. Older versions reject the key.

Download [`review-outcomes.lua`](examples/plugins/review-outcomes.lua) and check
it with `kontora plugin check ./review-outcomes.lua`. Copy the script to your
`plugins_dir` and add it to the [plugin config](plugins.md#enable-a-plugin):

```yaml
plugins:
  review-outcomes:
    path: review-outcomes.lua
```

The board reads the applied `web_views` from [`GET /api/config`](api.md#plugins).
A successful reload updates the board without a page reload. Removing a view
hides its launcher and closes any review session opened from that view. If
Kontora rejects the reload, the previous config and views stay active.

Open **Review outcomes** from the primary **Human review** column on desktop or
phone. If several views are enabled, select **Review views** and choose one.
The queue uses the column's filters and board order when you open it. It includes
matching primary tickets from all pages. Tickets that enter the column later do
not join the open session.

The queue shows one **Final Outcome** at a time. **Skip** advances without
changing the ticket. The skipped ticket can appear in the next session.
For eligible tickets, **Mark done** uses [conditional review completion](api.md#review-completion).
If a ticket has no Final Outcome, you can select **Open ticket** or **Skip**,
but **Mark done** is unavailable.

### Bind workflow inputs and publish outputs

In API 2, `inputs` in an action or wait declaration lists what it **supports**. The graph node selects a nonempty subset or omits `inputs` for none. Declaring a name in Lua alone does not bind it. Reject missing inputs in the handler if your provider requires them.

| Node binding | What the handler receives |
|--------------|----------------------------|
| `worktree` | `input.worktree`, the ticket checkout path. The files are not snapshotted. |
| `commit` | `input.commit`, the checkout's HEAD at entry. |
| `delivery.commit` | `input.commit`, the preceding executable's reported pull request head or commit SHA. |
| `previous.outputs` | `input.previous_outputs`, the preceding executable's accepted delivery outputs. |

Bind only one commit source. Both require a checkout, but neither gives Lua the checkout path without `worktree`. For `delivery.commit`, the commit must exist and be HEAD or an ancestor. A pull request report must match the ticket branch and repository. For a pull request, probes also receive `input.delivery_repository` as `github.com/owner/repo`. Check it before querying the provider. A fork can have the same commit. For non-GitHub repositories, report `outputs.commit`.

For example, add this wait to an API 2 package configured as `ci`. Request and grant `http:https://ci.example.org`. This example expects a JSON object with `sha` and `status` at the check URL:

```lua
waits = {{
  mode = "checks", inputs = { "commit", "delivery.commit" },
  ports = { "pass", "fail" }, default_poll = "1m", min_poll = "30s",
  probe = function(input)
    if not input.commit then error(k.permanent("Bind a commit source")) end
    local url = "https://ci.example.org/checks/" .. input.commit
    local res = k.http.request { url = url, timeout = "10s" }
    if res.status ~= 200 or res.body_error then error("Cannot read checks") end
    local check = k.json.decode(res.body)
    if check.sha ~= input.commit then error("Wrong check revision") end
    if check.status == "running" or check.status == "queued" then return nil end
    if check.status ~= "passed" and check.status ~= "failed" then
      error("Unknown check status")
    end
    return {
      port = check.status == "passed" and "pass" or "fail",
      outputs = { ci = {{ name = "build", url = url,
                          sha = input.commit, status = check.status }} },
    }
  end,
}},
```

Put this node after the executable that reports the push. Add edges for `pass`, `fail` and `timeout`:

```yaml
- id: checks
  type: wait
  mode: ci/checks
  inputs: [delivery.commit]
  timeout: 1h
```

Kontora matches the producer by execution, graph fingerprint, node, visit and invocation. A wait or condition does not become the preceding executable. A check or action **does**, even if it reports no outputs. Kontora never searches older runs for a missing report. It saves the producer history and pauses before calling the consumer if required evidence is missing or invalid. Bindings affect the graph fingerprint. The selected evidence stays with the destination visit or wait across retries, reloads and restarts. A later checkout change cannot substitute another commit. An action that needs a checkout must retry on its original path and branch. Agent handoff is separate.

`output` is diagnostic text. API 2 actions and completed probes can also return `outputs`, a nonempty [delivery report](cli.md#delivery-outputs) of at most 32 KiB. Unknown fields and invalid values fail validation. Kontora records accepted action outputs in run history and completed probe outputs on the wait transition. A pending probe cannot return outputs. Stale or interrupted results publish nothing. Timeout and manual release do not create probe outputs or bypass saved input checks. A report is evidence, not permission to publish or deploy.

### Try the Forge CI package

The [Forge CI entry point](examples/plugins/forge-ci/plugin.lua) combines a wait and a refresh command. Start with the [offline sequence](plugin-fixture-operations.md#callback-sequences) to test it without a server. Copy the whole `docs/examples/plugins/forge-ci/` directory, including [the checks module](examples/plugins/forge-ci/lib/checks.lua) and [the views module](examples/plugins/forge-ci/lib/views.lua), to `dev/forge-ci` under `plugins_dir`.

```yaml
plugins:
  forge:
    package: dev/forge-ci
    providers:
      http:
        ci:
          origin: http://127.0.0.1:8081
          methods: [GET]
    grants:
      - state.read
      - state.write
      - tickets.read
      - workflows.read
      - runs.read
```

Use the node above with `mode: forge/checks` and `inputs: [delivery.commit]`. This example uses a different response format from the short probe above. Serve `GET /checks/SHA` at the loopback origin with a response such as `{"name":"compile","status":"failed","url":"https://example.org/build/1"}`. The other statuses are `pending` and `passed`. To change origins, update `providers.http.ci.origin` and reload the config. For an authenticated provider, add `credential: CI_TOKEN` next to `methods`. Set the token in the daemon environment. The archive stays the same.

The card badge, ticket panel and failed-checks queue read cached state. `forge/refresh` queries the active wait's frozen commit or a saved CI report and updates the display cache. It neither takes a workflow port nor replaces accepted outputs. A live result can therefore differ from the saved evidence.

To test the installed example from a source checkout, run `make test-browser-install` first. The command below uses a temporary board, a loopback provider and Chromium. It checks the workflow across a daemon restart and refreshes the same report separately from the CLI, connected TUI, desktop and phone.

```sh
env -u KONTORA_TICKETS_DIR -u TICKETS_DIR KONTORA_TEST_BROWSER=1 PLAYWRIGHT_BROWSERS_PATH="${XDG_CACHE_HOME:-$HOME/.cache}/kontora-playwright" go test ./internal/daemon -run '^TestForge(CI|Clients)$' -count=1
```

### Pass results between plugins

The release example adds [approval](examples/plugins/approval/plugin.lua) and [deployment](examples/plugins/release/plugin.lua) to Forge CI. The deployment action needs both the original check and the decision for that commit. It never queries the live check or reads another package's state.

Use the API 2 feature `workflow_bindings` for these results. Keep `inputs` for built-in values such as `delivery.commit` and `outputs` for delivery reports.

1. Declare the output port in Lua, for example `produces = { pass = checks }`. Forge CI returns `data = { commit = check.sha, check = check.name, url = check.url }` on `pass`.
2. Declare each required binding in the consumer, for example `accepts = { checks = checks }`. Both packages define `checks` with the same positive integer `version` and [fields](#settings-fields). Do not include sensitive fields or credentials.
3. In YAML, bind each name to a node and port. The consumer reads the object directly, for example `input.bindings.checks.commit`. Keep each result within 32 KiB and all bindings for one consumer within 64 KiB.

Kontora checks that every path to the consumer passes through the declared producer port, including paths from a restart node. Kontora saves the results in the ticket and freezes each selection at the consumer's entry. Retries and daemon restarts keep those selections. A manual release cannot provide `data`. If a required result is missing, Kontora pauses before calling the consumer. It never substitutes a decision from a previous loop.

Upgrade the daemon and CLI before adding `bindings`. The graph fingerprint includes the bindings, contracts and identities of participating packages. Finish active workflows before replacing those packages.

#### Configure a simulated release

Run the three packages offline from a source checkout. The fixtures supply the clock, workflow snapshots and HTTP responses.

```sh
kontora plugin test docs/examples/plugins/forge-ci
kontora plugin test docs/examples/plugins/approval
kontora plugin test docs/examples/plugins/release
```

For a scratch board, copy all three directories from `docs/examples/plugins/` to `dev/` under `plugins_dir`. Use the [Forge CI response format](#try-the-forge-ci-package) with `"status":"passed"`. Point `deploy` at a fake provider only. The example uses an agent to report the current commit without pushing it.

```yaml
plugins:
  forge:
    package: dev/forge-ci
    grants: [state.read, state.write, tickets.read, workflows.read, runs.read]
    providers:
      http:
        ci: {origin: "http://127.0.0.1:8081", methods: [GET]}
  approval:
    package: dev/approval
    grants: [state.read, state.write, workflows.read]
  release:
    package: dev/release
    providers:
      http:
        deploy: {origin: "http://127.0.0.1:8082", methods: [POST]}
agents:
  claude: {binary: claude}
stages:
  report:
    prompt: |
      Report HEAD in outputs.commit.sha and its subject in outputs.commit.subject.
      Do not edit files, commit or push.
    timeout: 5m
pipelines:
  release:
    version: 2
    entry: report
    nodes:
      - {id: report, type: agent, stage: report, agent: claude}
      - {id: ci, type: wait, mode: forge/checks, inputs: [delivery.commit], timeout: 1h}
      - id: approve
        type: wait
        mode: approval/approve
        timeout: 1h
        bindings:
          checks: {node: ci, port: pass}
      - id: deploy
        type: action
        mode: release/deploy
        bindings:
          checks: {node: ci, port: pass}
          approval: {node: approve, port: approved}
      - {id: review, type: end, status: human_review}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: report, port: complete}, to: ci}
      - {from: {node: report, port: failed}, to: stop}
      - {from: {node: ci, port: pass}, to: approve}
      - {from: {node: ci, port: fail}, to: stop}
      - {from: {node: ci, port: timeout}, to: stop}
      - {from: {node: approve, port: approved}, to: deploy}
      - {from: {node: approve, port: timeout}, to: stop}
      - {from: {node: deploy, port: done}, to: review}
```

After the first `approval/approve` probe, inspect the wait ID and the full commit SHA in its summary. Replace `TICKET_ID`, `WAIT_ID` and `SHA` below:

```sh
kontora view --json TICKET_ID | jq '.graph_execution.wait | {id, kind, probe_summary}'
kontora plugin run approval/approve-release --ticket TICKET_ID --args '{"wait_id":"WAIT_ID","commit":"SHA"}'
```

Review the prompt. To approve, repeat the command with the confirmation and revision flags it prints. If the ticket changed, inspect it again. The command records approval for one hour. Only the next successful probe can publish the decision on `approved`.

The action checks the commit, approval expiry and operation IDs before sending `POST /deploy`. The JSON body contains `commit`, `checks`, `approval` and `operation`. The action sends `execution_id:visit_id` as both `operation` and the `Idempotency-Key` header. The fake provider must record one deployment per key and return a 2xx response for an identical retry. If the response goes missing, inspect the provider before retrying. See the [retry fixture](examples/plugins/release/tests/deploy.json).

### Explain accepted evidence

A [Pi stage](configuration.md#read-only-pi-tools) can ask what the workflow accepted, even if a later refresh changed the provider's report. Add `plugin_tools` to `required_features`. In [Forge CI](examples/plugins/forge-ci/plugin.lua), `passed` is the same versioned contract that `checks` declares for `pass`:

```lua
tools = {{
  id = 'explain', label = 'Explain CI', description = 'Show the accepted check and commit.',
  fields = {{ name = 'detail', type = 'bool' }}, snapshot = passed,
  run = function(input)
    local check = input.snapshot
    local text = check.check .. ' passed for commit ' .. check.commit
    if input.args.detail then return text .. ' ' .. check.url end
    return text
  end,
}},
```

Use public `string`, `int` or `bool` arguments without defaults. `run` receives only `snapshot` and `args`. Return nonblank plain text. Both arguments and output have an 8 KiB limit. The daemon allows three seconds per call and 32 calls per invocation across all selected tools.

Do not call the host, even for logging, settings, state, time or credentials. Other callbacks' grants do not apply. Test with [synthetic evidence](examples/plugins/forge-ci/tests/explain.json) before enabling the tool.

### Handle a Telegram review

A [Telegram review channel](configuration.md#review-from-telegram) works without Lua. Add a handler to set a heading or to decide when **Done** is available. Add `telegram_handlers` to `required_features`:

```lua
telegram_handlers = {{
  id = 'outcome',
  render = function(input)
    return k.telegram.review { heading = 'Ready for review', done = input.can_complete }
  end,
  on_click = function(input)
    if input.outcome:find('Blocked:', 1, true) then return nil end
    return k.telegram.complete_review()
  end,
}},
```

Both callbacks are required. Set `review.handler` on the channel to `PLUGIN/outcome`.

| Callback | Input | Return |
|----------|-------|--------|
| `render` | `ticket.id`, `ticket.title`, `outcome`, `can_complete` | `k.telegram.review{heading=..., done=...}`. The heading is one line of up to 200 plain-text characters. `nil` declines. |
| `on_click` | `ticket.id`, `ticket.title`, `outcome`, `user_id` | `k.telegram.complete_review()`. `nil` declines. |

Kontora adds the ticket, the Final Outcome and the button label. It calls `on_click` only after it checks the bot, chat, message and user. `complete_review` takes no arguments: it applies to the tapped message. Kontora then checks the ticket revision again before it writes.

If `render` declines or fails, Kontora sends the outcome without **Done**. If `on_click` declines or fails, the ticket does not change and the user can tap again. If the plugin reloads after the message, Kontora refuses the tap and removes the button.

Each callback has three seconds and cannot call the host, even for logging, settings, state, time or credentials. The [Telegram Review package](https://github.com/worksonmyai/kontora/tree/main/plugins/telegram-review) is a complete example with fixtures.

### Poll a wait mode

| Wait key | Value |
|----------|-------|
| `mode` | Required local mode name. |
| `doc` | Optional description string. |
| `ports` | List of outcome names. Names must be nonempty and unique. `released` and `timeout` are reserved. Each declared port and the daemon's `timeout` port need one graph edge. |
| `inputs` | API 2. Supported [workflow inputs](#bind-workflow-inputs-and-publish-outputs). |
| `produces`, `accepts` | API 2. [Result contracts](#pass-results-between-plugins) by port and binding name, respectively. |
| `needs` | Legacy scripts only. Optional list containing `worktree`, `commit`, or both. `worktree` requires a ticket worktree. `commit` also freezes the repository and HEAD commit at wait entry. |
| `default_poll` | Required positive duration string, at least `min_poll`. |
| `min_poll` | Nonnegative duration string. Defaults to `"0s"`. |
| `settings` | Optional field declarations for the wait node's `with` map. |
| `probe` | Required `function(input)`. The function reads external state and returns the next action. |

A probe receives plugin context in `input.plugin`: `{name, instance, kontora_version, settings}` plus `api_version` for numbered APIs. The name is the config key, or the declared name when calling a script by path. The input also has:

- `mode` (qualified), `settings` (node settings with defaults), `wait_id`, `ticket_id`, `node_id`, `execution_id` and `poll_count` (prior completed attempts).
- `entered_at` and `deadline` as timestamp strings.
- `worktree`, `repo_path`, `repository`, `branch`, `base_branch`, and `commit` when available. `worktree` is the ticket checkout. `repo_path` is the ticket's repository path with `~` expanded. `repository` is the resolved local Git common directory, not a remote name. `commit` is the commit frozen at wait entry.

Return `nil` or omit `port` to keep polling. A result table accepts `port`, `summary`, `output`, `retry_after` and, for completed API 2 probes, `outputs` and `data`. Return a declared port to finish the wait. `retry_after` is a nonnegative duration string and can extend the poll interval.

`plugin call` prints nonempty `summary` and `output` as separate fields. The daemon puts the first line of `summary` before `output` and limits the combined text to 16 KiB. If the daemon takes a port automatically and continues to an agent, the combined text is available as `{{ .Wake.Output }}`. Manual release does not forward probe output.

A probe must be safe to repeat and must not change the system it checks. For example, read a build result without triggering or acknowledging a build. A local cache is fine if a repeated probe still gives a valid result. If the daemon stops before saving an answer, the next daemon may repeat the probe.

### Run an action

| Action key | Value |
|------------|-------|
| `name` | Required local action name. A script configured under `plugins.ci` with `name = "report"` in its action declaration provides the mode `ci/report`. |
| `doc` | Optional description string. |
| `ports` | At least one outcome name. Names must be nonempty and unique. `released` and `timeout` are reserved. |
| `inputs` | API 2. Supported [workflow inputs](#bind-workflow-inputs-and-publish-outputs). |
| `produces`, `accepts` | API 2. [Result contracts](#pass-results-between-plugins) by port and binding name, respectively. |
| `settings` | Optional field declarations for the action node's `with` map. |
| `run` | Required `function(input)`. |

`input.plugin` contains plugin context. `input.mode` is the qualified action name. `input.settings` contains the action settings with defaults.

- `ticket_id`, `node_id`, `execution_id`, `visit_id`, and `invocation_id` identify the workflow and the call.
- `worktree`, `repo_path`, `branch`, and `base_branch` describe the ticket checkout when available. `repo_path` is the source repository path with `~` expanded.

Return exactly one table. Set `port` to a declared outcome. You can also return strings `summary` and `output`. API 2 supports a structured `outputs` report and `data` for a declared port. `nil`, an undeclared port, and extra fields are errors. Raise an error if the action cannot report an outcome.

`run` can change external state. If you retry an action, it can perform the same operation again. Use `visit_id` to identify the same visit across retries. Check whether an interrupted call already changed the external system before retrying.

### Publish a topic

Use `plugin_events` for asynchronous notifications. For data that determines whether a deployment runs, [bind accepted results](#pass-results-between-plugins) instead.

This publisher matches `forge/notify` in the [Forge CI package](examples/plugins/forge-ci/plugin.lua). Set up [both grants and the route](configuration.md#plugin-event-delivery) on the board.

```lua
local k = require('kontora')
local fields = {
  { name = 'commit', type = 'string', required = true },
  { name = 'status', type = 'string', required = true, enum = { 'pending', 'passed', 'failed' } },
}
return k.plugin {
  name = 'source', api_version = 2, required_features = { 'plugin_events' },
  permissions = { 'events.publish:build' },
  topics = { build = { version = 1, fields = fields } },
  commands = {{
    id = 'announce', label = 'Announce build', scope = 'board', fields = fields,
    result = {{ name = 'event_id', type = 'string', required = true }},
    run = function(input)
      return k.events.emit { topic = 'build', request_id = input.request_id, data = input.args }
    end,
  }},
}
```

Only actions, commands and schedules can emit. Give each logical request a stable ID of 1 to 128 ASCII letters, digits or `:._-`. The ID belongs to one publisher instance and topic. Reuse it for retries, including after a lost response. A different payload under the same ID conflicts. Limit `data` to a public JSON object of 32 KiB. Do not include credentials or sensitive fields.

Declare the same `topics.build` contract on the receiver. Request `events.subscribe:build` and declare a subscription with `topic = 'build'` and `durable = true` instead of `event`. Read `input.event.kind`, `input.event.version`, `input.event.data` and `input.event.id`. Lifecycle names are reserved. A topic handler cannot emit another event or release a workflow wait.

The returned `event_id` confirms that the daemon saved the data and selected subscriptions together. It does not confirm delivery. Retries within 24 hours return the original ID without adding work, even if the operator has since changed the route. Handlers can see the same ID more than once.

[Test the Forge CI receiver offline](plugin-fixture-operations.md#test-a-topic-receiver). Set `input.id` and `input.data` directly in the subscription step. The runner wraps the event for Lua.

### Choose a background callback or hook

Use `subscriptions` to react to an observation, `hooks` to decide whether execution should proceed, and `schedules` for periodic work. These API 2 declarations take a unique `id` and an optional positive `timeout` capped at one minute. Callbacks receive `input.plugin` with settings and API version.

```lua
subscriptions = {{
  id = "track", event = "outputs_published", durable = true,
  handle = function(input)
    local e = input.event
    k.log.info("Outputs published", { event = e.id, attempt = input.attempt })
  end,
}},
hooks = {{
  id = "guard", event = "stage_start", on_failure = "pause", timeout = "5s",
  run = function(input)
    return input.stage ~= "publish" or input.branch ~= "main"
  end,
}},
schedules = {{
  id = "heartbeat", schedule = "5m", timezone = "UTC",
  run = function(input) k.log.info("Scheduled", { at = input.scheduled_for }) end,
}},
```

**Subscriptions.** `handle` gets `input.attempt` (starting at 1) and `input.event`. Use one event per declaration:

- Tickets: `ticket_created`, `status_changed`, `ticket_updated`, `note_added`.
- Execution: `worktree_created`, `worktree_removed`, `stage_started`, `stage_completed`, `stage_failed`, `wait_entered`, `wait_released`, `workflow_completed`, `outputs_published`.
- Automations: `automation_completed`.

Events include `id`, `kind`, `at` and relevant references such as `ticket_id`, `revision`, `note_id`, `execution_id`, `visit_id`, `invocation_id`, `wait_id`, `port`, `automation_id` and `run_id`. They do not copy note bodies or reports. Use granted reads to inspect the referenced data. `via_plugin` marks plugin writes. Kontora skips the writer and plugins already in the trigger chain. Guard against cycles through other systems too.

By default, delivery is best effort. With `durable = true`, the daemon records delivery with its own ticket writes. For external edits and Git observations, durability starts when this daemon records the observation; several edits may appear as one. Ordering is per subscription on this daemon and board, not global. A crash after an effect but before acknowledgement can repeat the **same event ID**. Use that ID, not the attempt number, to deduplicate the effect.

Return normally to acknowledge. Raise an error to fail; returning `false` does not request a retry. Temporary failures retry with exponential delay starting at one second, up to six attempts. `k.retry_after` can extend the delay; `k.permanent` stops retries. Pending retries hold up later deliveries for that subscription. Failed deliveries remain available for inspection and explicit redelivery. Ambiguous writes and changed subscriptions can be quarantined. See [migration and rollback](plugins.md#migrate-one-plugin-at-a-time) before changing a durable subscriber.

**Hooks.** Global and project shell hooks run first, then packages in configured key order, then hooks in declaration order. Use `worktree_created`, `stage_start` or `stage_end`. The input includes `id`, `event`, `source`, `ticket_id`, `worktree`, `repo_path`, `branch`, `stage`, `agent`, `project` and `run_outcome`, plus `exit_code` or automation identifiers when available. Return `nil` or `true` to allow, `false` to refuse. An error or malformed decision fails the hook. A missing field returns Lua `nil`, but an explicit JSON `null` fails the hook. `on_failure` defaults to `pause` before launch and `warn` for `stage_end`. A background subscription cannot veto a launch.

**Schedules.** Use a positive whole-minute interval or a numeric five-field cron expression and an optional IANA `timezone` (default `UTC`). `run` gets `id`, `source`, `scheduled_for` and `request_id`. No agent starts. The daemon records admission before dispatch. It does not retry accepted slots after a crash, even if the callback never began. It skips overlapping slots and those more than a minute late rather than building a backlog.

### Subscribe to lifecycle events

The original `on` table remains best effort in both APIs. Unlike `subscriptions`, it passes the event directly. For example:

```lua
local k = require("kontora")

return k.plugin {
  name = "review-log",
  on = {
    status_changed = function(e)
      k.log.info("Ticket status changed", {
        ticket_id = e.ticket_id, from = e.from, to = e.to,
      })
    end,
  },
}
```

| Event | When Kontora publishes it |
|-------|---------------------------|
| `ticket_created` | Kontora first observes a new ticket. `from` is empty and `to` is the initial status. Tickets found at startup do not emit creation events. |
| `status_changed` | Kontora observes a change to an existing ticket's status. `from` and `to` are the previous and new status. |
| `worktree_removed` | Kontora removes a ticket worktree. `worktree` is the path it removed. `from` and `to` are empty. |

Each handler receives one event table. For API versions 1 and 2, `e.plugin` contains
the plugin context, including plugin settings with defaults. Unversioned scripts
have no `e.plugin` field. The other fields are:

- `id` is the event ID. `kind` is one of the event names above. `at` is a UTC timestamp string.
- `ticket_id`, `title`, `project`, `repo_path`, `pipeline`, `stage`, `branch`, and `worktree` describe the ticket. `from` and `to` describe its status. String fields without a value are empty strings.
- `via_plugin` is `true` when a plugin host write produced the event.

Return no value or `nil` as the first result. Kontora ignores any later results. If the handler raises an error, Kontora logs the failure without retrying. Each plugin processes its events in order. Its queue holds up to 64 pending events. If the queue is full, Kontora drops the incoming event. Kontora does not save or replay events after a restart. Do not use a handler for work that must happen on every event.

A plugin does not receive its own [host write](#work-with-tickets-and-automations). Other subscribers can receive events with `via_plugin: true`.

A plugin host call can mark `ticket_created` when it creates a ticket, or `status_changed` when it changes the status of an observed ticket. An immediate passive epic change counts only if the write changes the derived status. If a plugin moves an externally created ticket before Kontora first observes it, the `ticket_created` event has `via_plugin: false`. A handler that skips `via_plugin: true` events can still process that creation. A note that exposes an earlier status edit does not mark that change either.

Unrelated edits stay unmarked. Do not rely on `via_plugin` alone for loop prevention.

`kontora plugin describe` lists `on` event names in `events` and API 2 subscriptions in `subscriptions`. For a legacy script, use
[`plugin call ... event --fixture`](#test-a-callback-offline) to test one handler.
Use a scratch daemon and ticket store to test event delivery.

### Deliver a notification

| Channel key | Value |
|-------------|-------|
| `type` | Required local channel type. |
| `doc` | Optional description string. |
| `secret` | If `true`, the config must provide `secret_env` or `secret_file`. |
| `settings` | Optional field declarations for the channel's `with` map. |
| `deliver` | Required `function(channel, event)`. Return no values on success, not even `nil`. Raise an error on failure. |

`channel` has `plugin` (the context table), `name`, `type` (qualified), `settings` (channel settings with defaults), and `secret` when a credential is available. `event` has `kind` (`status` or `waiting`), `ticket`, `from`, `to`, `at`, `title`, `stage`, `branch`, `repo_path`, `project`, `summary`, `last_error`, `question`, and `text`. `ticket` is the ticket ID string. For a `waiting` event, `from` is absent and `to` is `"waiting"`. Other optional values can also be absent. `text` is the notification text rendered by Kontora. `at` is a timestamp string.

### Report diagnostics

`doctor(plugin)` receives the plugin context directly. Return a list of `{level, name, detail}` rows. Use `ok`, `warn`, or `fail` for `level`. Both `plugin call` and configured `doctor` require a nonempty string `name` and an explicit string `detail`. An empty detail is valid. Configured `doctor` sets `plugin.kontora_version` to the binary version.

Older binaries could accept missing `name` or `detail` fields and pass an empty version to configured doctor callbacks.

### Raise errors

- `error("message")` reports a temporary error. The daemon records the error and can poll again before the [wait deadline](configuration.md#plugin-waits). Notifications can retry under their delivery policy.
- `error(k.retry_after("30s", "message"))` reports a temporary error with a minimum delay before retry.
- `error(k.permanent("message"))` pauses a wait or stops retries for the notification. A permanent error does not take a wait's `fail` port. Return that port for a completed check with a failed outcome.

Lua errors include the script location. Do not put credentials in errors, logs, callback results, or diagnostic rows.

## Host functions

Call host functions inside callbacks, not at load time. `k.plugin` itself is available only during load. Packages also need the relevant grants. [Views](#add-commands-and-views) have a narrower read-only context.

| Function | Contract |
|----------|----------|
| `k.json.encode(value)`, `k.json.decode(text)` | Convert JSON values to and from Lua. An empty table encodes as `{}`. Use `k.json.array(t)` to mark a dense list, including an empty one. JSON `null` decodes to `k.json.null`, which is distinct from `nil`. |
| `k.log.debug/info/warn/error(message, attrs)` | Pass a message string. Optional `attrs` is a table with string keys. `print(...)` writes an info message. |
| `k.duration(text)` | Parse a duration such as `"2m"` and return seconds as a number. |
| `k.remaining_time()` | Return the seconds left before the callback deadline, including fractions, or `nil` if there is no deadline. Leave time to return the result when timing optional work. |
| `k.permanent(message)`, `k.retry_after(delay, message)` | Create error values to pass to `error(...)`. |

The daemon writes callback messages to the [plugin log](plugins.md#reload-and-troubleshoot). `plugin call` writes them to stderr. `kontora doctor --run-plugin-doctor` reports diagnostic rows and discards callback log messages.

The JSON bridge requires valid UTF-8 and limits nesting to 128 levels. Decoding rejects integers outside ±(2^53 − 1) and nonintegers that would round to an integer. Use strings for larger IDs.

### API 2 permissions and resources

List exact permission strings in `k.plugin { permissions = { ... } }`. The operator chooses [grants](plugins.md#choose-grants) independently. Kontora checks the intersection in the parent process. A package loaded by local path has no configured grants. Use a configured alias for a live local call; daemon resources still require a daemon callback or a scripted fixture.

| Permission | What it allows |
|------------|----------------|
| `state.read`, `state.write` | `k.state.get` and `k.state.set`/`delete`, respectively. `update` needs both. |
| `env:NAME` | `os.getenv("NAME")`. Missing, empty or denied values return `nil`. |
| `credential:NAME` | `k.credentials.get("NAME")`. The live daemon looks up the named environment variable. Check for an empty value. |
| `provider.http:ci` | `k.http.request { provider = "ci", path = "/checks/123", method = "GET" }` uses the operator's origin and optional bearer credential. Do not set `url`, `Host` or `Authorization`. The host refuses redirects. |
| `provider.exec:checks` | `k.exec { profile = "checks", args = { "--version" } }` uses the operator's executable and fixed environment. The entire argument list must match an allowed form. |
| `http:https://ci.example.org` | `k.http.request` to that exact origin. Include a nondefault port explicitly. No paths, trailing slash or wildcards in the permission. |
| `exec:/absolute/path` | `k.exec` with that exact executable and no environment overrides. Arguments are not restricted. `exec:*` allows unrestricted execution and environment overrides. |
| `tickets.read` | `k.tickets.get`, `list`, `query`. Also required for paged views. |
| `tickets.fields.read:INSTANCE/NAME` | With `tickets.read`, select, filter or sort by this [ticket field](#declare-ticket-fields). |
| `tickets.fields.write:INSTANCE/NAME` | With `tickets.write`, use `k.tickets.patch_fields` as the declaring instance. |
| `records.read:NAME` | `k.records.get` and `query` on one [collection](#share-typed-records). `NAME` is a local collection ID or an import alias. |
| `records.write:NAME` | `k.records.put` and `delete` on a collection this package declares. An alias cannot be written. |
| `jobs.run` | Launch a declared [read-only job](#write-a-job-step) from a confirmed board command. |
| `tickets.note`, `tickets.edit`, `tickets.pause` | `k.tickets.note`, `update` or `pause`, respectively. |
| `tickets.relations` | `k.tickets.depend`, `undepend`, `link`, `unlink` and `parent`. |
| `tickets.write` | `k.tickets.create`, `update`, `note`, `depend`, `undepend`, `link`, `unlink`, `parent`, `pause`. |
| `tickets.run` | `k.tickets.run`, `schedule`, `retry`, `complete_review`. Creating a non-`open` ticket also needs this grant. |
| `runs.read` | `k.runs.list`, `get`, `outputs`, `activity`, `cost`. Activity omits log content and tool inputs and responses. |
| `workflows.read`, `workflows.release` | `k.workflows.get`, `waits`, `history` for reads. `k.workflows.release` for an inspected wait. |
| `automations.read`, `automations.run` | `k.automations.list`, `get`, `history` for reads. `run` and `stop` for an identified automation. |
| `config.read` | `k.projects.list`, `k.pipelines.list`, `k.agents.list` return summaries, not raw credentials or environment values. |

Use a single options table, even for an empty request like `k.agents.list {}`. The exceptions are `k.tickets.get(id)` and `k.tickets.list()` (which also accepts `{ include_hidden = true }`). Use full IDs. Unknown options fail.

```lua
local page = k.tickets.query { source = "primary", column = "open", limit = 20 }
for _, ticket in ipairs(page.tickets) do
  k.log.info("Draft", { id = ticket.id })
end
```

`query` returns `tickets`, `total` and an optional `cursor`. Repeat the same filters with that cursor for the next page. Filters also include `text`, `project`, `agent`, `epic` and `flags`. On a stale page, restart at the first page. For `k.runs.outputs { id = id, invocation_id = invocation }`, use the invocation from run history, or replace `invocation_id` with `stage` and zero-based `run`. Ticket reads alone do not include run history or graph state.

**Writes.** For a command that only adds a note, request and grant `tickets.note` instead of `tickets.write`. Use the inspected revision directly:

```lua
run = function(input)
  k.tickets.note {
    id = input.ticket_id, source = input.source, revision = input.revision,
    request_id = input.request_id, text = "Checked by the release team",
  }
  return {}
end,
```

- Except for creation, pass `id`, `source = "primary"`, `revision` (a string from the inspected resource) and `request_id`. Secondary sources are read-only. Ownership and workflow controls still apply. Probes, actions and hooks cannot control their own ticket; notes are an exception.
- `k.tickets.create { title = "Investigate", path = repo }` makes an unscheduled `open` draft. It returns an ID, source, status and revision. Supply your own `request_id` if creation might be retried; otherwise the host generates one. Schedule the draft separately with `scheduled_at`, or call `k.tickets.run` explicitly.
- Use `related = { other_id }` for a dependency or link, `parent = ""` to clear a parent, and `complete_review` for an inspected review. There is no API 2 `move`.
- `tickets.note` requires exactly one nonblank `text` or `body`. The daemon and fixture reject unknown note fields. Set `parent` to reply to a note. The result includes `id`, `source` and the new `revision`. A second write cannot reuse the original revision.
- Give each distinct resource write a distinct, stable `request_id` (1–128 bytes) within the configured plugin. Reuse it only with the same operation and input, including revision. The daemon records both successes and errors. If the daemon writes a ticket but cannot confirm the save, it returns `uncertain`. A duplicate with no recorded outcome also returns `uncertain` instead of repeating the write. Check the target before deciding what to do next.
- Use `pcall` to catch a resource error. Read `err.code`, `err.message` and, when present, `err.retry_after`. For `conflict`, inspect the changed resource before making a new decision. Do not retry with a fresh revision just to bypass the check.

#### Select the revision for a write

Inspect the target before asking for approval. Keep the inspected values for the approved operation. Do not fetch a newer revision just before writing.

| Operation | Inspect | Pass to the write |
| --- | --- | --- |
| `workflows.release` | `w = k.workflows.waits { id = ticket_id }` | `id = w.id`, `revision = w.revision`, `execution_id = w.execution_id`, `wait_id = w.wait.id` and a nonblank `reason`. |
| `automations.run` | `a = k.automations.get { id = automation_id }` | `id = a.id`, `revision = a.revision` and optional `input`. Use the automation ID, not its config key. |
| `automations.stop` | Inspect `r = a.current_run` for that automation. | `id = r.automation_id`, `n = r.n`, `revision = r.revision`. This is the run revision, not the definition revision. |

Each write also needs `source = "primary"` and its own `request_id`. Revisions are strings. Do not stop a different run if the inspected one finished.

`workflows.waits` returns an object. If `w.wait` is not a table, there is no active wait to release. Omit `port` for a human wait. For a plugin wait, pass the approved port. No other wait kind supports manual release. The receipt confirms acceptance. Read the workflow again to check that the transition took effect.

### HTTP requests

For a direct request, `k.http.request { url, method, headers, body, timeout }` requires `url`. For a named request, replace `url` with `provider` and `path`. `method` defaults to `GET`. Headers are a string-to-string table; `body` is a string. `timeout` defaults to `"30s"`. Set a positive duration to override it. The HTTP request cannot extend the callback's deadline.

Neither form follows redirects. Both return `4xx` and `5xx` responses for Lua to handle.

- Direct requests return `3xx` responses. API 2 requires the exact origin grant and rejects URL credentials, a different `Host` and protocol upgrades (`101`).
- Named providers reject `1xx` and all `3xx` except `304 Not Modified`. Use only `Accept`, `Content-Type`, `User-Agent`, `Idempotency-Key`, `If-Match`, `If-None-Match`, `If-Modified-Since` and `If-Unmodified-Since`. The host supplies any configured bearer token.

The result has `status`, `headers`, and `body`. If the body read fails, the result includes the status, any partial bytes and `body_error`. Check the status before retrying a write. The server may already have accepted it. The function reads at most the first 4 MiB and does not set `body_error` just because it reached that limit. Failures before response headers raise a temporary error. Response header names use HTTP capitalization (for example `Retry-After`). Repeated values are joined with `, ` except `Set-Cookie`, which is a list.

### Run a command

For direct execution, `k.exec { cmd, dir, env, stdin, timeout, stdout_tail }` requires a nonempty `cmd` list with the executable followed by arguments. Kontora does not run a shell. `dir` sets the working directory. Legacy scripts can look up bare names in absolute `PATH` entries. Their `env` overrides inherited variables; Kontora removes its named web and operator token variables from the child environment. API 2 starts with an empty environment. Use an absolute executable path and check the [execution grant](#api-2-permissions-and-resources). `stdin` supplies a string. A positive `timeout` can give the command an earlier deadline than the callback.

The result has `code`, `stdout`, and `stderr`. Nonzero exits still return a result. Startup and timeout failures raise errors. Kontora captures the first 1 MiB per stream by default. Set `stdout_tail` to an integer N from 1 to 1048576 to keep up to the last N bytes of stdout, with invalid UTF-8 removed. Cancellation stops the command's process group.

### Store state

State is local to the daemon host and separate for each config key. For ordinary lowercase names, the file is `<plugins_dir>/<name>/state.json`. Kontora uses an encoded directory for names that could collide on disk. Writes use a temporary file and rename. Treat the state as storage for JSON data, not secrets.

- `k.state.get(key)` reads a string key; a missing key returns `nil`.
- `k.state.set(key, value)` saves a JSON value. `k.state.delete(key)` removes it.
- `k.state.update(key, fn)` reads the current value and calls `fn(current)`. Return the new value to save it, or `nil` to leave it unchanged. Kontora may rerun `fn` if another writer changed the key. Keep the function free of side effects.

For atomic changes and expiry, require `state_store` and declare `state_version = 1` on a new package. Use [offline migration](plugins.md#migrate-stored-state) for an existing file.

```lua
k.state.batch({
  {op='set', key='slot:east', value=input.ticket_id, ttl=3600},
  {op='delete', key='slot:west'},
})
for _, entry in ipairs(k.state.scan('slot:')) do
  -- entry.key and entry.value come from the same snapshot.
end
```

`scan` needs `state.read`. It returns matching keys in byte order. An empty prefix selects all keys. `batch` needs `state.write`. Changes apply in order, all or none. One write refreshes only this instance's views. Reads before the batch are not part of its transaction. Use `update` for a concurrent read and write of one key.

A `set` can specify `ttl` from 1 to 31,536,000 whole seconds. A replacement without `ttl` clears the old expiry. Reads omit expired keys. A view keeps its original snapshot while it renders. The next write removes expired entries from disk. Expiry alone does not publish an event.

Versioned stores allow 4,096 keys, 1–256 UTF-8 bytes per key, 256 KiB per value and 2 MiB for the encoded file. A batch can contain up to 256 operations and 1 MiB of JSON. These limits do not change the legacy file format.

### Work with tickets and automations

These signatures are for **unversioned and API 1 scripts**. For packages, use [API 2 permissions and resources](#api-2-permissions-and-resources). Daemon callbacks use the live board. Fixture calls use scripted responses. These functions raise an error at script load and during ordinary local calls, including local doctor callbacks.

| Function | Contract |
|----------|----------|
| `k.tickets.get(id)` | Return the ticket details for the full ID. |
| `k.tickets.list(options)` | Return an array of tickets. Omit `options` for board tickets only. Set `include_hidden = true` to include tickets such as archived tickets. |
| `k.tickets.create(request)` | Create a ticket and return its details. For a draft, pass `{ title = "Review", path = repo, status = "open" }`. Unlike API 2, an ordinary unscheduled ticket defaults to `todo` and can start immediately. See [Web API](api.md) for optional fields. |
| `k.tickets.note(id, body)` | Add a note with author `plugin:<name>`, where `<name>` is the plugin's config key. |
| `k.tickets.move(id, status)` | Change a ticket's status. |
| `k.tickets.run(id)` | Queue a ticket to run. |
| `k.automations.run(key, options)` | Start an automation by its config key and return the run with trigger `plugin`. The optional `options` table accepts a string `request_id` and a JSON-compatible `input`. The automation prompt can read the input as `.Run.Input`. |

`note`, `move`, and `run` on `k.tickets` return no values. Host failures raise Lua errors. Use a full ticket ID for every `id` argument. A probe or action cannot move or run its own ticket.

Kontora can call a probe more than once. Put ticket writes in an action or event handler. If a probe starts an automation, reuse the same `request_id` and `input` for each attempt to start the same run.

## Port a script to API 2

1. Copy the script to `plugin.lua` in a clean directory, set `api_version = 2` and check its local IDs. Keep the old source unchanged for rollback. The loader chooses the runtime from the source, not by inspecting the version after running Lua.
2. Move top-level host calls into handlers. Replace globals used across calls with `k.state`. Request only the permissions each integration needs. Replace inherited environment and `PATH` assumptions with named lookups and explicit executable paths.
3. Convert positional writes to the revision-checked requests above. Keep `on` for best-effort handling or convert to `subscriptions` and read `input.event`. Design for duplicates before setting `durable = true`.
4. API 2 rejects `needs` even when the list is empty. Replace wait `needs` with supported `inputs` and bind them on each consuming graph node. For example, a legacy wait needing both the path and HEAD uses `inputs = { "worktree", "commit" }` in Lua and `inputs: [worktree, commit]` in YAML. Leave the bundled GitHub wait's `with.commit_source` intact; it does not require migrating existing graphs.
5. Test successful and denied calls, missing reports and repeated requests. Validate the candidate config and simulate the affected routes before [switching sources](plugins.md#migrate-one-plugin-at-a-time). Do not change the graph under a parked wait to test a migration.

## Test a callback offline

For packages, run `kontora plugin test PACKAGE FILE.json` to exercise a callback sequence offline. Pass a local package path, not a configured alias. See [Plugin fixture operations](plugin-fixture-operations.md) for the fixture format. Use `kontora plugin schema [--lua] [PACKAGE]` for the machine-readable contract or Lua editor definitions. Keep generated files outside the package.

For one callback with a version 1 fixture, run `kontora plugin call TARGET METHOD --fixture FILE`.
Use an explicit path or a bundled plugin name. For API 2 callbacks that need grants, use `plugin test` instead. Fixture mode does
not read config, look up aliases or credentials, connect to a daemon, make
network requests, or start commands. State stays in memory. `os.getenv` reads
only the fixture's `env` object.

Download [`status-note.lua`](examples/plugins/status-note.lua) and its
[`status-note.json`](examples/plugins/status-note.json) fixture. The script
reads a ticket, starts an automation, and adds a note. The fixture supplies
all three responses without changing a board:

```sh
kontora plugin call ./status-note.lua event --fixture ./status-note.json
```

The command prints `{}` on success. A fixture is one regular JSON file up to
4 MiB. Use `version: 1` and an `input` object. Choose the input for the method:

| Method | `input` |
|--------|---------|
| `probe`, `action` | The callback input fields above, except `plugin` and `settings`. |
| `deliver` | `channel` and `event` objects. `channel` accepts `name`, `type`, and a literal `secret`. A channel that declares `secret = true` needs a nonempty string. Use a synthetic value. The fixture does not accept `secret_env` or `secret_file`. |
| `event` | A lifecycle event with `id`, `ticket_id`, a UTC `at` timestamp, and a subscribed `kind`. Omit `via_plugin` or set it to `false`. Do not include `plugin`. |
| `doctor` | `{}`. |

Use local names from the descriptor in `input.mode` or `input.channel.type`,
without a plugin name prefix. If you qualify a selector for a `.lua` file,
use the script's declared `name` as the prefix, not its filename. For `probe`
or `action`, set `input.mode` if the script declares multiple choices for
that method. For `deliver`, set `input.channel.type` if it declares multiple
channel types.

Use `plugin_with` for plugin settings. Use `with` for the selected probe,
action, or channel settings. Kontora checks both against the descriptor before
applying defaults. Supply required fields even when they have defaults.

The optional `expect` list scripts host effects in call order. See [Plugin
fixture operations](plugin-fixture-operations.md) for request and result shapes,
and for the optional `env` and `state` objects. An unexpected call or unused
expectation fails the fixture. Fixture errors go to stderr with no JSON result.
If the transcript matches, the command prints the usual result or callback error.

Use trusted Lua and synthetic data. A single `plugin call` fixture does not test daemon event delivery, ticket policy or persistence. It dispatches no follow-up events.

## Check a plugin and test live hosts

| Command | What it verifies |
|---------|------------------|
| `kontora plugin check PATH` | Loads the script's top level and validates its descriptor. It does not read the configured route or call probe, delivery, or doctor handlers. |
| `kontora plugin call NAME\|PATH METHOD` | Runs one real callback with the inputs you supply. Assert the returned port, diagnostic row, or captured request. A valid `fail` row from `plugin call … doctor` is data and does not make the command fail. |
| `kontora doctor --config FILE` | Checks local prerequisites and the configured scripts, settings, and graphs. Plain `doctor` skips plugin callbacks. `--run-plugin-doctor` runs diagnostic callbacks in temporary plugin state. A `fail` row then makes `doctor` fail. |
| `kontora workflow-simulate --config FILE --pipeline NAME` | Loads the config and reads descriptors from the scripts' top level. Use `--scenario FILE` for one sequence of synthetic events or `--preflight` to explore modeled routes. Neither mode runs callbacks, checks, agents, or Git. |

`plugin call NAME` reads the named plugin's `with` settings. It does not look up a wait node's settings, a notification route, or a channel credential. `--plugin-with` replaces the plugin settings. `--with` replaces probe `settings` or delivery `channel.settings` from `--input`. Use JSON objects for settings, or omit them. Pass synthetic evidence, such as a frozen `commit`, through `--input`. A call applies descriptor defaults. Use configured `doctor` to validate field types and required settings.

Use a new scratch `--state-dir` for each plugin instance you test. The flag names the state directory itself. A script path and a configured alias share state if you point them at the same directory. To test persistence, reuse the directory only for repeated calls to the same instance. If you omit the flag, each call uses temporary state.

Temporary state does not restrict HTTP or command execution. Use trusted scripts, replace external commands with fixtures, and point HTTP requests at loopback before running a callback. Opt-in `doctor` callbacks have the same access to the host.

### Assert a GitHub verdict with a fake `gh`

Open a fresh shell with `kontora`, `jq`, and Python 3 on `PATH`. Run all three recipes in that shell. Configured `doctor` also checks for Git and tmux. No daemon is needed.

```sh
unset KONTORA_CONFIG KONTORA_URL KONTORA_TICKETS_DIR TICKETS_DIR
scratch=$(mktemp -d /tmp/kontora-plugin.XXXXXX) || exit 1
mkdir -p "$scratch/state/github" "$scratch/state/slack"

cat > "$scratch/gh" <<'SH'
#!/bin/sh
case "$*" in
  '--version') printf '%s\n' 'gh version 0.0.0 (fixture)' ;;
  'auth status') exit 0 ;;
  'api --hostname fixture.invalid repos/example/demo/commits/abc123/check-runs?per_page=100&page=1&filter=latest --jq '*)
    printf '%s\n' '[{"name":"lint","status":"completed","conclusion":"failure","app":"fixture","job":"1"}]' ;;
  'api --hostname fixture.invalid repos/example/demo/commits/abc123/statuses?per_page=100&page=1 --jq '*)
    printf '%s\n' '[]' ;;
  *) printf '%s\n' "unexpected gh arguments: $*" >&2; exit 1 ;;
esac
SH
chmod +x "$scratch/gh"

cat > "$scratch/plugins.yaml" <<EOF
tickets_dir: "$scratch/tickets"
logs_dir: "$scratch/logs"
worktrees_dir: "$scratch/worktrees"
plugins_dir: "$scratch/plugins"
web: {enabled: false}
agents:
  fixture: {binary: git}
plugins:
  github:
    with: {gh: "$scratch/gh"}
  slack:
    with: {api_url: "http://127.0.0.1:1/api"}
EOF

kontora plugin call github probe --config "$scratch/plugins.yaml" \
  --state-dir "$scratch/state/github" --with '{"repo":"fixture.invalid/example/demo"}' \
  --input '{"commit":"abc123"}' > "$scratch/verdict.json"
jq -e '.port == "fail" and .summary == "1 of 1 checks failed" and .output == "- lint (failure)"' \
  "$scratch/verdict.json"
```

The fake `gh` returns projected JSON without evaluating `--jq`. The recipe checks that the plugin returns the `fail` port. It does not test the projection or GitHub authentication. The explicit `HOST/OWNER/REPO` skips repository discovery. The local call supplies the frozen commit directly, so it needs no checkout. A daemon wait still requires a ticket checkout.

### Assert a Slack payload on loopback

The fixture binds to `127.0.0.1` on a free port. Pass that URL with `--plugin-with`. Supply a fake `channel.secret` and synthetic `event` with `--input`. The fixture checks the request path, fake authorization header, and escaped message text.

```sh
python3 - "$scratch" <<'PY'
import json
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import subprocess
import sys
from threading import Thread

scratch = Path(sys.argv[1])
requests = []

class SlackFixture(BaseHTTPRequestHandler):
    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        requests.append((self.path, self.headers['Authorization'], payload))
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.end_headers()
        self.wfile.write(b'{"ok":true}')

with HTTPServer(('127.0.0.1', 0), SlackFixture) as server:
    worker = Thread(target=server.serve_forever)
    worker.start()
    try:
        subprocess.run([
            'kontora', 'plugin', 'call', 'slack', 'deliver',
            '--config', str(scratch / 'plugins.yaml'),
            '--state-dir', str(scratch / 'state/slack'),
            '--plugin-with', json.dumps({'api_url': f'http://127.0.0.1:{server.server_port}/api'}),
            '--with', '{"channel":"CFIXTURE","thread":false}',
            '--input', '{"channel":{"secret":"fixture-token"},'
                       '"event":{"ticket":"fixture-1","text":"CI <failed> & waiting"}}',
        ], check=True)
    finally:
        server.shutdown()
        worker.join()

assert requests == [('/api/chat.postMessage', 'Bearer fixture-token', {
    'channel': 'CFIXTURE', 'text': 'CI &lt;failed&gt; &amp; waiting',
})], requests
print('Slack payload matched')
PY
```

### Compare wait entry with and without a checkout

Both pipelines use the same `github/checks` wait. The `direct` pipeline enters the wait without a check. On a fresh ticket, the daemon cannot arm a GitHub wait without a checkout. A ticket with an existing checkout can enter the wait directly. A wait that needs neither `worktree` nor `commit`, such as the `plugin new --wait` starter, can also start a fresh ticket.

The `after-check` pipeline starts with a `check` node. In a real run against a Git repository, Kontora prepares a ticket checkout before it runs `git rev-parse HEAD`. The GitHub wait freezes the checkout's HEAD at entry. The check does not push a commit.

```sh
cp "$scratch/plugins.yaml" "$scratch/config.yaml"
cat >> "$scratch/config.yaml" <<'YAML'
pipelines:
  direct:
    version: 2
    entry: ci
    nodes:
      - {id: ci, type: wait, mode: github/checks, timeout: 5m, with: {repo: fixture.invalid/example/demo}}
      - {id: review, type: end, status: human_review}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: ci, port: pass}, to: review}
      - {from: {node: ci, port: fail}, to: inspect}
      - {from: {node: ci, port: timeout}, to: inspect}
  after-check:
    version: 2
    entry: checkout
    nodes:
      - {id: checkout, type: check, command: git rev-parse HEAD, timeout: 1m}
      - {id: ci, type: wait, mode: github/checks, timeout: 5m, with: {repo: fixture.invalid/example/demo}}
      - {id: review, type: end, status: human_review}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: checkout, port: pass}, to: ci}
      - {from: {node: checkout, port: fail}, to: inspect}
      - {from: {node: ci, port: pass}, to: review}
      - {from: {node: ci, port: fail}, to: inspect}
      - {from: {node: ci, port: timeout}, to: inspect}
YAML

kontora doctor --config "$scratch/config.yaml"
kontora doctor --config "$scratch/config.yaml" --run-plugin-doctor

printf '%s\n' '[{"node":"ci","wait":"fail"}]' > "$scratch/direct.json"
printf '%s\n' '[{"node":"checkout","exit_code":0},{"node":"ci","wait":"fail"}]' > "$scratch/after-check.json"
for pipeline in direct after-check; do
  kontora workflow-simulate --config "$scratch/config.yaml" --pipeline "$pipeline" \
    --scenario "$scratch/$pipeline.json"
  kontora workflow-simulate --config "$scratch/config.yaml" --pipeline "$pipeline" --preflight
done
```

The scratch config disables the web API so `doctor` does not query an existing local daemon. Do not start a daemon for this test. Doctor can warn about a stopped daemon or missing scratch directories.

Both scenarios reach `inspect`. Neither runs `git rev-parse HEAD` or proves the daemon can arm the wait. If preflight warns about a path to a wait without a preceding checkout, treat the warning as advisory. A simulation does not inspect existing ticket checkouts. Opt-in `doctor` runs the GitHub diagnostic against the fake `gh`. Its authentication result does not verify a real login.

Remove the scratch directory when you finish.

### Test the build status example

Download [`build-status.lua`](examples/plugins/build-status.lua) to your working directory. It polls a build API with a read-only `GET`. Use an absolute base URL starting with `http://` or `https://`, without a query or fragment. Use ASCII letters, digits, underscores, or hyphens in job names. The API must return a compact JSON status response under 4 MiB, including any `detail` field. Serve `{"state":"passed"}` at `/builds/linux/abc123` for this test:

```sh
kontora plugin check ./build-status.lua
kontora plugin call ./build-status.lua probe --plugin-with '{"api_url":"http://127.0.0.1:8080"}' --with '{"job":"linux"}' --input '{"commit":"abc123"}'
```

The second command prints a JSON result with `"port": "pass"`. A `404` is a temporary error that reports the HTTP status. In a repository checkout, run `go test ./cmd/kontora -run '^TestDocumentedPluginExample$'` to try the script without starting a separate HTTP server.

### Test a plugin action

To try an action that does not change anything:

```sh
kontora plugin new --action ./example-action.lua
kontora plugin call ./example-action.lua action
```

The starter returns `{"port":"done","summary":"example action completed"}`.

Use local mode or channel type names in `--input`. For `probe` or `action`,
set `mode` if the script declares multiple choices for that method. For
`deliver`, set `channel.type` if it declares multiple channel types. If you
qualify a selector for a `.lua` file, use the script's declared `name` as the
prefix, not its filename.

See the [`plugin call` reference](cli.md#kontora-plugin) for flags and output.

## Runtime limits and trust

Both runtimes use gopher-lua (Lua 5.1) with restricted base, `string`, `table`, `math` and `coroutine` libraries. `os` exposes `time`, `date`, `clock`, `difftime` and `getenv`. There is no `io`, `package`, `debug`, `dofile`, `loadfile` or `collectgarbage`. Top-level evaluation has a one-second Lua deadline. Keep the descriptor deterministic. Trust authors as you would a shell hook; ordinary local calls can have real effects.

**API 2 packages.** On Linux and macOS, the host starts a fresh worker for validation and for each callback. It checks the descriptor against the loaded snapshot before dispatch. Neither Lua globals nor the module cache survive a call. Workers have process, time, memory and message limits, including a 256 MiB peak memory check and at most 512 host calls per callback. These are failure limits, not a security sandbox.

The daemon serializes ordinary calls for each plugin. Subscriptions and schedules share a separate background slot. Views and job steps each have a separate slot. These groups can overlap; use `k.state.update` for concurrent changes. Package probes and actions have at most 60 seconds, and a shorter workflow deadline still applies. `on` handlers have 30 seconds. Package delivery and doctor calls have at most 10 seconds. Leave time for queuing, host calls and returning the result.

**Legacy scripts.** `require` only accepts `"kontora"`. Scripts run in the daemon or CLI process with no separate Lua heap limit. Calls run one at a time per plugin. Actions use the workflow node timeout, or 60 seconds for `plugin call`. Daemon deliveries use the notification attempt timeout. Globals can persist until replacement or a runtime reset. Cancellation, a callback deadline or a recovered Go panic can discard the Lua state. Use `k.state` for data that must survive a reset.
