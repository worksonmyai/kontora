# Plugins

## Choose a plugin

Kontora plugins are Lua 5.1 scripts. They add notification channels, polling
waits, actions for version 2 workflow graphs, and lifecycle event handlers.
They are separate from coding agent skills and do not add agent tools. The
daemon runs them with its own permissions, without a separate sandbox.

- To use `slack/message` or `github/checks`, start with the bundled scripts.
  Neither is enabled by default. See `kontora skills show config Plugins` for
  setup and `kontora skills show pipelines 'Plugin waits'` for wait routing.
- To inspect the target daemon, run `kontora plugin list` against its web API.
  A bundled entry marked `not_configured` is available but not enabled. Use
  `kontora plugin describe NAME` for the local descriptor, not live status.
- To add a channel type, wait mode, or action, run
  `kontora skills show plugins 'Develop a plugin'`. The sections after it,
  'Lua descriptor', 'Callback inputs' and 'Host functions', are the API
  reference. For ticket events, run
  `kontora skills show plugins 'Subscribe to lifecycle events'`.

Only load scripts the operator trusts. Plugin callbacks can make real requests
or run local commands. Get approval before changing a live config or running
a callback against a real service.

## Develop a plugin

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

Test success, pending results, and errors with local fixtures before using a
real integration. `plugin call` takes `--plugin-with` for plugin settings.
`--with` replaces probe or action `settings`, or delivery `channel.settings`.
For probes and deliveries, omit the field or pass a JSON object. Explicit `null`,
arrays, and scalars are invalid. Supply input such as a frozen `commit` with
`--input`; `plugin call` does not discover it from Git. If the script
has multiple types for the callback, set `mode` or `channel.type` in `--input`.
State is temporary unless you pass `--state-dir`. Give each plugin instance
its own scratch directory. A local call applies defaults. It does not read
wait settings or channel credentials from the configured route. See
`kontora skills show cli 'kontora plugin'`.

## Lua descriptor

Call `k.plugin { ... }` once and return its result. It takes these keys:

| Key | Value |
|-----|-------|
| `name` | Required nonempty string. A configured instance uses its key under `plugins` as the namespace, not this name. |
| `version` | Optional version string. |
| `settings` | Optional field declarations for the plugin's `with` map. |
| `waits` | Optional list of wait modes. Each has `mode`, `ports`, `default_poll` and `probe`, and optionally `doc`, `needs`, `min_poll` and `settings`. |
| `channels` | Optional list of channel types. Each has `type` and `deliver`, and optionally `doc`, `secret` and `settings`. |
| `actions` | Optional list of actions. Each has `name`, `ports` and `run`, and optionally `doc` and `settings`. |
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

## Callback inputs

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
field is an error. A retry of the same visit has the same `visit_id`.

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
  `{status, headers, body}`. An HTTP error status is a result, not an error.
  It does not follow redirects and reads at most 4 MiB of the body. `method`
  defaults to `GET` and `timeout` to `"30s"`.
- `k.exec { cmd, dir, env, stdin, timeout, stdout_tail }` runs `cmd`, a list of
  the executable and its arguments, without a shell. It returns
  `{code, stdout, stderr}`, and a non-zero exit is a result. It keeps the
  first 1 MiB of each stream; `stdout_tail = N` keeps the last N bytes of
  stdout instead. Kontora removes its web and operator token variables from
  the child environment.
- `k.state.get(key)`, `k.state.set(key, value)`, `k.state.delete(key)` and
  `k.state.update(key, fn)` keep JSON values in a file under `plugins_dir` on
  the daemon host, separate for each config key. `update` can call `fn` more
  than once, so keep `fn` free of side effects. Do not store secrets there.

`k.tickets` and `k.automations` need a running daemon. See
`kontora skills show plugins 'Call the daemon from Lua'`.

The runtime is Lua 5.1 with restricted `base`, `string`, `table`, `math` and
`coroutine` libraries. `os` has only `time`, `date`, `clock`, `difftime` and
`getenv`. There is no `io` library, and `require` accepts only `"kontora"`.
Calls to one plugin run one at a time. A probe has up to 60 seconds, subject
to the workflow wait deadline. An action has its node's `timeout`, and an
event handler has 30 seconds. Kontora discards
Lua globals after a callback times out, is canceled or panics, so keep data
that must survive in `k.state`.

## Subscribe to lifecycle events

Add an `on` table to the `k.plugin` declaration. The supported keys are
`ticket_created`, `status_changed`, and `worktree_removed`. Each value is a
function that receives one event table.
Use `e.id` for the event ID and `e.ticket_id` for the ticket ID. For
`status_changed`, `e.from` and `e.to` are the previous and new status. The
table also has `kind`, `at`, `title`, `project`, `repo_path`, `pipeline`,
`stage`, `branch`, `worktree` and `via_plugin`. It has no `plugin` context, so
a handler cannot read the plugin's `with` settings.
Return no value or `nil`. The daemon logs handler errors and does not retry them.

Each plugin processes its events in order. The daemon drops incoming events
when the plugin already has 64 pending. Events do not survive a restart.
Check `events` and `events_dropped` in `kontora plugin list` for the running
subscriptions and the count of events dropped because the queue was full.

`via_plugin` is `true` for `ticket_created` when a plugin host call creates the
ticket, or for `status_changed` when the call changes an observed ticket's
status. If the call moves an externally created ticket before Kontora first
observes it, the `ticket_created` event has `via_plugin: false`. A handler that
skips `via_plugin: true` events can still process that creation.
An immediate passive epic change counts only if the write changes the derived
status. Unrelated events, earlier edits, and later worktree removals stay unmarked.

Previously, Lua handlers never received events with `via_plugin: true`.
Now Kontora skips only the writing plugin for those events. Matching hooks,
automations, and other plugins receive them. Prevent loops between plugins and
across `k.exec`, hooks, and automation runs in your own code.

`plugin call` does not invoke event handlers. Test a subscription with a
scratch daemon and ticket store.

## Call the daemon from Lua

`k.tickets` and `k.automations` work only in a callback with a running daemon.
`plugin call` and local doctor callbacks cannot use these functions.

- Read ticket details with `k.tickets.get(id)`. List board tickets with
  `k.tickets.list()` or include hidden tickets with
  `k.tickets.list { include_hidden = true }`.
- Create a ticket with `k.tickets.create { title = "Review", path = "/repo" }`.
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

## Validate and enable

1. In a scratch config, add the script under `plugins` with `path`. Use its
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
- [Bundled Slack script](https://github.com/worksonmyai/kontora/blob/main/plugins/slack/plugin.lua) and [bundled GitHub script](https://github.com/worksonmyai/kontora/blob/main/plugins/github/plugin.lua): full channel and wait examples. Read them for reference without calling the real services.

The linked pages may describe a newer version than the installed binary.

## Compatibility

Upgrade every daemon and CLI that reads the config or shares the ticket store
before enabling plugins. Check `kontora version` if `kontora skills list` does
not include `plugins`. Use `kontora plugin -h` to check which plugin commands
that binary supports. Do not assume a script from the current site works on
an older binary.
