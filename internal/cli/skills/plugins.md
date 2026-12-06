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
  `kontora skills show plugins 'Develop a plugin'`. For ticket events, run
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
real integration. `plugin call` takes `--plugin-with` for plugin settings and
`--with` for wait, action, or channel settings. Supply input such as a frozen `commit`
with `--input`; `plugin call` does not discover it from Git. If the script
has multiple types for the callback, set `mode` or `channel.type` in `--input`.
State is temporary unless you pass `--state-dir`. A local call applies defaults
but does not validate the whole config. See `kontora skills show cli 'kontora plugin'`.

## Subscribe to lifecycle events

Add an `on` table to the `k.plugin` declaration. The supported keys are
`ticket_created`, `status_changed`, and `worktree_removed`. Each value is a
function that receives one event table.
Use `e.id` for the event ID and `e.ticket_id` for the ticket ID. For
`status_changed`, `e.from` and `e.to` are the previous and new status.
Return no value or `nil`. The daemon logs handler errors and does not retry them.

Each plugin processes its events in order. The daemon drops incoming events
when the plugin already has 64 pending. Events do not survive a restart.
Check `events` and `events_dropped` in `kontora plugin list` for the running
subscriptions and the count of events dropped because the queue was full.

While a daemon-backed plugin host write is in progress, all plugin handlers miss
events published during that interval, including unrelated events. Hooks and
automations can still receive them. `plugin call` does not invoke event handlers.
Test a subscription with a scratch daemon and ticket store.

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
4. After the operator approves, apply the config on the daemon host. Check
   `kontora plugin list` for reload errors. A failed reload keeps the previous
   config and runtime. Changing `plugins_dir` requires a daemon restart.

## References and examples

- [Plugin development](https://worksonmyai.github.io/kontora/plugin-development/): Lua descriptor, callback inputs, host modules, and runtime limits.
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
