# Plugins

## Choose a plugin

Kontora plugins are Lua 5.1 scripts that add notification channel types or
polling waits for version 2 workflow graphs. They are separate from coding
agent skills and do not add agent tools. The daemon runs them with its own
permissions, without a separate sandbox.

- To use `slack/message` or `github/checks`, start with the bundled scripts.
  Neither is enabled by default. See `kontora skills show config Plugins` for
  setup and `kontora skills show pipelines 'Plugin waits'` for wait routing.
- To inspect the target daemon, run `kontora plugin list` against its web API.
  A bundled entry marked `not_configured` is available but not enabled. Use
  `kontora plugin describe NAME` for the local descriptor, not live status.
- To add a channel type or wait mode, run
  `kontora skills show plugins 'Develop a plugin'`.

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

Edit the starter to fit the task:

- Import `require("kontora")` and return `k.plugin { ... }`. Declare plugin,
  wait, and channel settings separately. Keep the descriptor deterministic.
  `check` and `describe` execute the script's top level but do not call handlers.
- A `probe(input)` reads external state. Keep it safe to repeat and leave the
  system it checks unchanged. Return `nil` or omit `port` to keep polling.
  Return a declared port for a finished check. Use `needs = { "commit" }` if
  the check needs the ticket's commit frozen at wait entry.
- A `deliver(channel, event)` sends `event.text`. Return no values on success.
  If the channel requires a credential, declare `secret = true`, configure
  `secret_env` or `secret_file`, and read `channel.secret`. Keep credentials
  out of `with`, logs, and errors.
- Raise `error("message")` for a temporary failure. `error(k.permanent("message"))`
  stops retries or pauses the wait. Return a normal outcome port such as
  `fail` when a check completed and reported failure.

Test success, pending results, and errors with local fixtures before using a
real integration. `plugin call` takes `--plugin-with` for plugin settings.
`--with` replaces probe `settings` or delivery `channel.settings` from `--input`.
After overrides, omit the field or pass a JSON object. Explicit `null`, arrays,
and scalars are invalid. Supply input such as a frozen `commit` with `--input`.
`plugin call` does not discover it from Git. If the script
has multiple types for the callback, set `mode` or `channel.type` in `--input`.
State is temporary unless you pass `--state-dir`. Give each plugin instance
its own scratch directory. A local call applies defaults. It does not read
wait settings or channel credentials from the configured route. See
`kontora skills show cli 'kontora plugin'`.

## Validate and enable

1. In a scratch config, add the script under `plugins` with `path`. Use its
   config key as the prefix for the wait `mode` or notification channel `type`.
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
