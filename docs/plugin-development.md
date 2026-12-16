# Plugin development

A Kontora plugin is one Lua 5.1 script. Plugins can declare web views,
notification channels, polling waits, workflow actions, lifecycle event handlers,
and a diagnostic callback. See [Plugins](plugins.md) for configuration and bundled examples.

## Start a script

```sh
kontora plugin new --wait ./my-ci.lua
kontora plugin check ./my-ci.lua
kontora plugin describe ./my-ci.lua
```

`new` defaults to the wait template. Use `--channel` for a notification template or `--action` for an action template. The parent directory must exist. `new` refuses to overwrite an existing file. `check` loads the script, validates its descriptor, and warns about `min_poll` values below `10s`. `describe` prints the descriptor as JSON. Both commands execute the script's top level without calling handlers.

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
| `api_version` | Optional Lua number `1`. Omit it or set it to `nil` for the unversioned contract. |
| `settings` | Optional list of field declarations for the plugin's `with` map. |
| `waits` | Optional list of wait mode declarations. |
| `channels` | Optional list of channel type declarations. |
| `actions` | Optional list of action declarations. |
| `web_views` | Optional list of [web view declarations](#add-a-human-review-queue). |
| `on` | Optional table that maps lifecycle event names to handler functions. |
| `doctor` | Optional `function(plugin)` that returns diagnostic rows. |

Use nonempty names without `/` for wait `mode`, channel `type`, and action `name`. Names must be unique across all three lists. If you configure this script under `plugins.ci`, the mode is `ci/build` even though the script declares `name = "my-ci"`.

API version 1 adds `api_version = 1` to the plugin context for probe, action,
delivery, doctor, and lifecycle callbacks. Lifecycle handlers get that context
in `e.plugin`. It does not change lifecycle data for hooks or automations.
Upgrade the daemon and CLI before adding `api_version` to a script. Older
binaries reject the descriptor key. `version` identifies the script release;
`kontora_version` identifies the binary.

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

### Poll a wait mode

| Wait key | Value |
|----------|-------|
| `mode` | Required local mode name. |
| `doc` | Optional description string. |
| `ports` | List of outcome names. Names must be nonempty and unique. `released` and `timeout` are reserved. Each declared port and the daemon's `timeout` port need one graph edge. |
| `needs` | Optional list containing `worktree`, `commit`, or both. `worktree` requires a ticket worktree. `commit` also freezes the repository and HEAD commit at wait entry. |
| `default_poll` | Required positive duration string, at least `min_poll`. |
| `min_poll` | Nonnegative duration string. Defaults to `"0s"`. |
| `settings` | Optional field declarations for the wait node's `with` map. |
| `probe` | Required `function(input)`. The function reads external state and returns the next action. |

A probe receives plugin context in `input.plugin`: `{name, instance, kontora_version, settings}`. The name is the config key, or the declared name when calling a script by path. The input also has:

- `mode` (qualified), `settings` (node settings with defaults), `wait_id`, `ticket_id`, `node_id`, `execution_id` and `poll_count` (prior completed attempts).
- `entered_at` and `deadline` as timestamp strings.
- `worktree`, `repo_path`, `repository`, `branch`, `base_branch`, and `commit` when available. `worktree` is the ticket checkout. `repo_path` is the ticket's repository path with `~` expanded. `repository` is the resolved local Git common directory, not a remote name. `commit` is the commit frozen at wait entry.

Return `nil` or omit `port` to keep polling. A result table accepts only `port`, `summary`, `output`, and `retry_after`. Return a declared port to finish the wait. `retry_after` is a nonnegative duration string and can extend the poll interval.

`plugin call` prints nonempty `summary` and `output` as separate fields. The daemon puts the first line of `summary` before `output` and limits the combined text to 16 KiB. If the daemon takes a port automatically and continues to an agent, the combined text is available as `{{ .Wake.Output }}`. Manual release does not forward probe output.

A probe must be safe to repeat and must not change the system it checks. For example, read a build result without triggering or acknowledging a build. A local cache is fine if a repeated probe still gives a valid result. If the daemon stops before saving an answer, the next daemon may repeat the probe.

### Run an action

| Action key | Value |
|------------|-------|
| `name` | Required local action name. A script configured under `plugins.ci` with `name = "report"` in its action declaration provides the mode `ci/report`. |
| `doc` | Optional description string. |
| `ports` | At least one outcome name. Names must be nonempty and unique. `released` and `timeout` are reserved. |
| `settings` | Optional field declarations for the action node's `with` map. |
| `run` | Required `function(input)`. |

`input.plugin` contains plugin context. `input.mode` is the qualified action name. `input.settings` contains the action settings with defaults.

- `ticket_id`, `node_id`, `execution_id`, `visit_id`, and `invocation_id` identify the workflow and the call.
- `worktree`, `repo_path`, `branch`, and `base_branch` describe the ticket checkout when available. `repo_path` is the source repository path with `~` expanded.

Return exactly one table. Set `port` to a declared outcome. The only other fields are optional strings `summary` and `output`. `nil`, an undeclared port, and extra fields are errors. Raise an error if the action cannot report an outcome.

`run` can change external state. If you retry an action, it can perform the same operation again. Use `visit_id` to identify the same visit across retries. Check whether an interrupted call already changed the external system before retrying.

### Subscribe to lifecycle events

Add an `on` table to the plugin declaration. For example:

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

Each handler receives one event table. For API version 1, `e.plugin` contains
the plugin context, including plugin settings with defaults. Unversioned scripts
have no `e.plugin` field. The other fields are:

- `id` is the event ID. `kind` is one of the event names above. `at` is a UTC timestamp string.
- `ticket_id`, `title`, `project`, `repo_path`, `pipeline`, `stage`, `branch`, and `worktree` describe the ticket. `from` and `to` describe its status. String fields without a value are empty strings.
- `via_plugin` is `true` when a plugin host write produced the event.

Return no value or `nil` as the first result. Kontora ignores any later results. If the handler raises an error, Kontora logs the failure without retrying. Each plugin processes its events in order. Its queue holds up to 64 pending events. If the queue is full, Kontora drops the incoming event. Kontora does not save or replay events after a restart. Do not use a handler for work that must happen on every event.

Previously, Lua handlers never received events with `via_plugin: true`. Now Kontora skips only the plugin that performed the [host write](#work-with-tickets-and-automations). Matching hooks, automations, and other plugins receive those events.

A plugin host call can mark `ticket_created` when it creates a ticket, or `status_changed` when it changes the status of an observed ticket. An immediate passive epic change counts only if the write changes the derived status. If a plugin moves an externally created ticket before Kontora first observes it, the `ticket_created` event has `via_plugin: false`. A handler that skips `via_plugin: true` events can still process that creation. A note that exposes an earlier status edit does not mark that change either.

Attribution stops when Kontora finishes the write and its immediate epic derivation. Unrelated edits and later worktree removals stay unmarked. Plugins must prevent loops between subscribers and across `k.exec`, hooks, and automation runs.

`kontora plugin describe` lists the subscribed event names in `events`. Use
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

The functions below work inside `probe`, `run`, `deliver`, `doctor`, and `on` handlers. They reject calls at script load time. `k.plugin` itself is available only during load.

| Function | Contract |
|----------|----------|
| `k.json.encode(value)`, `k.json.decode(text)` | Convert JSON values to and from Lua. An empty table encodes as `{}`. Use `k.json.array(t)` to mark a dense list, including an empty one. JSON `null` decodes to `k.json.null`, which is distinct from `nil`. |
| `k.log.debug/info/warn/error(message, attrs)` | Pass a message string. Optional `attrs` is a table with string keys. `print(...)` writes an info message. |
| `k.duration(text)` | Parse a duration such as `"2m"` and return seconds as a number. |
| `k.remaining_time()` | Return the seconds left before the callback deadline, including fractions, or `nil` if there is no deadline. Leave time to return the result when timing optional work. |
| `k.permanent(message)`, `k.retry_after(delay, message)` | Create error values to pass to `error(...)`. |

The daemon writes callback messages to the [plugin log](plugins.md#reload-and-troubleshoot). `plugin call` writes them to stderr. `kontora doctor --run-plugin-doctor` reports diagnostic rows and discards callback log messages.

The JSON bridge requires valid UTF-8 and limits nesting to 128 levels. Decoding rejects integers outside ±(2^53 − 1) and nonintegers that would round to an integer. Use strings for larger IDs.

### HTTP requests

`k.http.request { url, method, headers, body, timeout }` requires `url`. `method` defaults to `GET`. Headers are a string-to-string table; `body` is a string. `timeout` defaults to `"30s"`. Set a positive duration to override it. The HTTP request cannot extend the callback's deadline.

The result has `status`, `headers`, and `body`. A body-read failure can return partial bytes and `body_error`. The function reads at most the first 4 MiB and does not set `body_error` just because it reached that limit. HTTP errors and redirects return a result. The function does not follow redirects. Failures before response headers raise a temporary error. Response header names use HTTP capitalization (for example `Retry-After`). Repeated values are joined with `, ` except `Set-Cookie`, which is a list.

### Run a command

`k.exec { cmd, dir, env, stdin, timeout, stdout_tail }` requires a nonempty `cmd` list with the executable followed by arguments. Kontora does not run a shell. It looks up bare executable names in absolute `PATH` entries. `dir` sets the working directory. `env` overrides inherited variables; Kontora removes its named web and operator token variables from the child environment. `stdin` supplies a string. A positive `timeout` can give the command an earlier deadline than the callback.

The result has `code`, `stdout`, and `stderr`. Nonzero exits still return a result. Startup and timeout failures raise errors. Kontora captures the first 1 MiB per stream by default. Set `stdout_tail` to an integer N from 1 to 1048576 to keep up to the last N bytes of stdout, with invalid UTF-8 removed. Cancellation stops the command's process group.

### Store state

State is local to the daemon host and separate for each config key. For ordinary lowercase names, the file is `<plugins_dir>/<name>/state.json`. Kontora uses an encoded directory for names that could collide on disk. Writes use a temporary file and rename. Treat the state as storage for JSON data, not secrets.

- `k.state.get(key)` reads a string key; a missing key returns `nil`.
- `k.state.set(key, value)` saves a JSON value. `k.state.delete(key)` removes it.
- `k.state.update(key, fn)` reads the current value and calls `fn(current)`. Return the new value to save it, or `nil` to leave it unchanged. Kontora may rerun `fn` if another writer changed the key. Keep the function free of side effects.

### Work with tickets and automations

These functions run against the daemon in daemon callbacks. Fixture calls use
scripted responses. The functions raise an error at script load and during
ordinary local calls, including local doctor callbacks.

| Function | Contract |
|----------|----------|
| `k.tickets.get(id)` | Return the ticket details for the full ID. |
| `k.tickets.list(options)` | Return an array of tickets. Omit `options` for board tickets only. Set `include_hidden = true` to include tickets such as archived tickets. |
| `k.tickets.create(request)` | Create a ticket and return its details. Pass a table with `title` and `path`. See `POST /api/tickets` in [Web API](api.md) for optional fields. |
| `k.tickets.note(id, body)` | Add a note with author `plugin:<name>`, where `<name>` is the plugin's config key. |
| `k.tickets.move(id, status)` | Change a ticket's status. |
| `k.tickets.run(id)` | Queue a ticket to run. |
| `k.automations.run(key, options)` | Start an automation by its config key and return the run with trigger `plugin`. The optional `options` table accepts a string `request_id` and a JSON-compatible `input`. The automation prompt can read the input as `.Run.Input`. |

`note`, `move`, and `run` on `k.tickets` return no values. Host failures raise Lua errors. Use a full ticket ID for every `id` argument. A probe or action cannot move or run its own ticket.

Kontora can call a probe more than once. Put ticket writes in an action or event handler. If a probe starts an automation, reuse the same `request_id` and `input` for each attempt to start the same run.

## Test a callback offline

Run one callback with `kontora plugin call TARGET METHOD --fixture FILE`.
`TARGET` must be a `.lua` file or an embedded plugin name. Fixture mode does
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

Use trusted Lua. A fixture does not test daemon event delivery, ticket policy,
or persistence. It dispatches no follow-up events. The clock and random values
are not fixed. Use synthetic data for requests, responses, and settings.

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

- Kontora runs plugins inside the daemon, with gopher-lua (Lua 5.1). There is no separate process or security sandbox. Trust plugins as you would a shell hook. Ordinary `plugin call` also gives the script host access and can make real requests or run programs.
- The runtime opens restricted base, `string`, `table`, `math`, and `coroutine` libraries. `os` only exposes `time`, `date`, `clock`, `difftime`, and `getenv`. There is no `io`, `package`, `debug`, `dofile`, `loadfile`, or `collectgarbage`. `require` only accepts `"kontora"`.
- Config loads can run the script's top level to read the descriptor. Load has a 1-second deadline and cannot use the host functions. Keep the descriptor deterministic: a runtime reset checks it against the original.
- Calls run one at a time per plugin, including across reloads. Different plugins can run in parallel. Time spent waiting for a turn counts against the deadline. Probes have up to 60 seconds, subject to the workflow wait deadline. Actions use the workflow node timeout, or 60 seconds for `plugin call`. Event handlers have 30 seconds. Doctor callbacks and local delivery calls have 10 seconds. Daemon deliveries use the notification attempt timeout.
- Globals persist between calls. Kontora discards the Lua state if an active callback is canceled, hits its deadline, or recovers from a Go panic. The next call recreates it from the loaded script. A timeout while waiting for a turn or a shorter HTTP or command timeout does not reset the state by itself. Use `k.state` for data that must survive a reset.
- The runtime limits stack and registry sizes. There is no Lua heap limit. A script that exhausts memory can stop the daemon.
