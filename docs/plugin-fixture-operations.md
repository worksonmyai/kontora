# Plugin fixture operations

Start with [a callback sequence](#callback-sequences), [test a topic receiver](#test-a-topic-receiver) or script [a ticket write](#script-an-api-2-write), [HTTP](#http) or [a command](#commands). Check `kontora version` and `kontora plugin test -h` before using the examples.

The fixture's `expect` array lists the effects of one callback in order. Each
entry has an `op`, a `request`, and exactly one of `result` or `error`. Indexes
in fixture errors start at 1. An unexpected call fails the fixture even if the
Lua script catches the error. The fixture also fails if any entry is left unused.

Request objects match without regard to key order. Arrays match in order.
Numbers match the JSON spelling that the host receives. For example, `1.0`
never matches `1`. Field names are case-sensitive. If Lua rejects arguments
before reaching a scripted host, the rejected call consumes no entry.

Use synthetic data. Scripted results do not update a real board or exercise the daemon's ticket validation, automation admission or crash recovery.

## Callback sequences

`version` selects the fixture format. Use `kontora plugin call TARGET METHOD --fixture FILE` for one callback with a version 1 fixture. For API 2, use `kontora plugin test PACKAGE FILE` with a version 2 fixture. From the repository root:

```sh
kontora plugin test docs/examples/plugins/forge-ci docs/examples/plugins/forge-ci/tests/checks.json
```

The [example](examples/plugins/forge-ci/tests/checks.json) probes a commit, checks the failed queue, refreshes the same commit and checks that the queue is empty. The last step expects a refusal for a ticket with no CI report. No service needs to listen on the example URL. A fixture cannot use the daemon, live environment, network or executables. `grants` enables only the requested operations on the fixture hosts.

Set `version` to `2` and supply `steps` (1 to 256). Optional fields are `plugin_with`, `state`, `grants`, `env` and `clock`. The clock starts at the Unix epoch unless you give an RFC 3339 timestamp. Each step runs in a fresh worker with the same in-memory state. `advance` moves the UTC clock forward before a callback, for example `"5s"`. It does not fire schedules automatically.

| `method` | How to select and call it |
| --- | --- |
| `probe`, `action`, `deliver`, `doctor`, `event` | Use the same [input as for one call](plugin-development.md#test-a-callback-offline). Select with `input.mode` or `input.channel.type`, never a step `id`. Supply `with` for probe, action or delivery settings. |
| `command` | Set `id` to the local command ID. Put `request_id`, `args` and, for ticket commands, `ticket_id` and `revision` inside `input`. Set `input.confirmed` if required. See the [command and panel fixture](plugin-development.md#test-the-command-and-panel-together). |
| `view` | Give the view `id` and `input.tickets` snapshot. Use one primary ticket for a panel or tab. Supply only evidence permitted by the grants. |
| `job` | Set `id` to the local job name. Supply `input.args`, a positive `input.attempt` and an optional `input.checkpoint` object. See [job fixtures](#test-a-page-and-a-job). |
| `telegram_render`, `telegram_click` | Set `id` to the local handler name. Supply the [callback input](plugin-development.md#handle-a-telegram-review). Check `result.heading` and `result.done`, or `result.complete`. A declined render returns `{"declined": true, "done": false}`. No host calls are allowed. |
| `tool` | Set `id` to the local tool name. Supply `input.snapshot` and `input.args` as objects. Check `result.text`. No host calls are allowed. See [Forge CI](examples/plugins/forge-ci/tests/explain.json). |
| `hook`, `schedule` | Set `id` to a declared callback. Supply hook context in `input`. The schedule uses the fixture clock. |
| `subscription` | Set the step `id` to the local subscription ID. Put the event fields directly in `input`, including `input.id` for the event ID. Lua receives `input.event`. |
| `retry` | Use the same subscription `id` and `advance` to the retry time. A permanent failure has no retry. |

Give each step its own ordered `expect` array. Use `result` for an exact JSON comparison or `error` for an expected callback failure, for example `{"contains":"retry later","retry_after":"5s","permanent":false}`. A transcript mismatch still fails the test. For a declared command refusal, match `"error": {"contains": "refused: This ticket has no reported CI commit"}`. The runner uses the declared public message only if the command returned before any possible effect. Use `state` to check selected keys after the callback and `absent` to check deleted keys. The runner reports the failing step without printing actual host arguments.

API 2 resource operations such as `tickets.query`, `runs.outputs` and `workflows.history` take the Lua options object directly as `request`. Supply the JSON value returned by the host or a structured error, for example `{"code":"conflict","message":"revision changed"}`. See `kontora plugin schema` for the operations and fields. For `tickets.create`, omit `request_id` from the expectation if Lua also omits it. The fixture generates `fixture-N`, where `N` is the expectation number across all steps, starting at 1. The live daemon uses random IDs.

### Test a page and a job

From the Kontora checkout, run the [Release Center](examples/plugins/release-center/plugin.lua) fixtures:

```sh
pkg=docs/examples/plugins/release-center
kontora plugin test "$pkg" "$pkg/tests/views.json"
kontora plugin test "$pkg" "$pkg/tests/readiness.json"
kontora plugin test "$pkg" "$pkg/tests/not-ready.json"
kontora plugin dev "$pkg"
```

The [view fixture](examples/plugins/release-center/tests/views.json) supplies two pages and checks a launch from the second page. Grant `tickets.read`. Supply only the selected `input.tickets`, up to the view's `page_size`. The runner does not select rows from a board. Include `input.page` in the expected view result as `page`:

```json
{"query":{"text":"release","project":"demo","status":"open","sort":"title"},"snapshot":"board-1","total":3,"next":"next-page"}
```

For the next step, copy `next` to `query.cursor`. Use a synthetic snapshot and cursor. For a command, copy the last page and bound control into `input.inspection`. Use the fixture package name in qualified IDs, such as `release-center/list`. With `jobs.run` and confirmation, `scan` returns `{"job_id":"fixture-scan-1"}` for `request_id: "scan-1"`. The runner simulates the receipt only. It never schedules a job.

Test each invocation separately with `method: "job"`. Grant `jobs.run` and `provider.http:readiness`. The only allowed expectations are bodyless `GET` or `HEAD` calls to granted providers. For example, the [readiness fixture](examples/plugins/release-center/tests/readiness.json) starts with this step:

```json
{
  "method":"job", "id":"readiness", "input":{"args":{},"attempt":1},
  "expect":[{
    "op":"http.request",
    "request":{"provider":"readiness","method":"GET","path":"/checks/1","headers":{},"body":""},
    "result":{"status":200,"headers":{},"body":"{\"ready\":true}"}
  }],
  "result":{"checkpoint":{"first_ready":true},"progress":"Checked 1 of 2"}
}
```

Copy the checkpoint into the next step's `input.checkpoint`. Set `attempt` to 2, expect `/checks/2` and assert `"result":{"result":"Ready"}`. To simulate a retry, increase `attempt` without advancing the checkpoint. The [negative case](examples/plugins/release-center/tests/not-ready.json) checks `Not ready`.

`plugin dev` renders the fixture pages and asserted job progress and results on loopback. The preview is read-only. It does not expose checkpoints or contact the configured service.

### Test a row action and expiry

Run `kontora plugin test docs/examples/plugins/release-slots`. The [fixture](examples/plugins/release-slots/tests/reserve.json) reserves a slot with an atomic batch. Its view has two controls with the same ticket and command but different presets. Advancing the clock by an hour changes the first control's choices. The old confirmation fails, while the other region's control still works.

Set `input.inspection` on the command step to the qualified `view`, original `tickets` if present and complete bound `control`. The runner compares it with the last view step and a fresh render over the same tickets. Supply `revision` on a detail ticket to check a changed revision. Board snapshots have no per-ticket revision. Versioned fixtures use the same quotas and expiry rules as disk storage.

For a [report view](plugin-development.md#bind-a-view-to-a-saved-report), give the view one ticket with `revision` and `review`. Set `review.id`, `project`, `stage` and zero-based `run` inside the review object. Copy `review.id` to the command's `input.inspection.report_id`. Do not supply `input.review` on the command. The runner adds it after checking the inspection. Run `kontora plugin test ./plugins/github-review` from the checkout for examples.

### Script a topic publication

For [a publisher](plugin-development.md#publish-a-topic), include `events.publish:build` in `grants`. Match the request and supply an acceptance in the step's `expect` list:

```json
[{"op":"events.emit","request":{"topic":"build","request_id":"build-42","data":{"commit":"abc","status":"passed"}},"result":{"event_id":"evt-42"}}]
```

The fixture does not route the event. Test the receiver separately.

### Test a topic receiver

Save this as `notify.json` in the Kontora checkout root. [Forge CI](examples/plugins/forge-ci/plugin.lua) records the event ID without changing the workflow result.

```json
{
  "version": 2,
  "grants": ["events.subscribe:build", "state.write"],
  "steps": [{
    "method": "subscription",
    "id": "notify",
    "input": {
      "id": "evt-42", "kind": "build", "version": 1,
      "data": {"commit": "abc", "status": "passed"}
    },
    "state": {"last_notification": "evt-42"}
  }]
}
```

```sh
kontora plugin test docs/examples/plugins/forge-ci notify.json
```

The outer `version` selects the fixture format. `input.version` must match the topic contract. The runner wraps the event for Lua, so `handle(input)` reads `input.event.id` and `input.event.data`. Do not add an `event` wrapper in the fixture.

### Script an API 2 write

For the [ticket note callback](plugin-development.md#api-2-permissions-and-resources), request `tickets.note` in Lua and include it in fixture `grants`. If the command receives ticket `demo-1`, revision `r1` and request ID `note-1`, the step's `expect` array is:

```json
[
  {
    "op": "tickets.note",
    "request": {
      "id": "demo-1", "source": "primary", "revision": "r1",
      "request_id": "note-1", "text": "Checked by the release team"
    },
    "result": {"id": "demo-1", "source": "primary", "revision": "r2"}
  }
]
```

Except for creation, the fixture requires `id`, `source: "primary"`, `revision` and `request_id` on writes. A note accepts exactly one nonblank `text` or `body` and an optional `parent`. The fixture rejects unknown note fields. It does not change a ticket or compare the revision with a live board. To model a conflict, replace `result` with `"error": {"code":"conflict","message":"revision changed"}`. Check how the callback handles it. To test permission denial, remove the grant and omit the expectation. The worker refuses the call before it reaches the scripted host.

### Script a record call

`k.records` calls use the same format. Include `records.read:issues` or `records.write:issues` in the fixture `grants`:

```json
[
  {
    "op": "records.get",
    "request": {"collection": "issues", "id": "acme/app#7"},
    "error": {"code": "not_found", "message": "record not found"}
  },
  {
    "op": "records.put",
    "request": {
      "collection": "issues", "id": "acme/app#7", "request_id": "first", "create": true,
      "data": {"title": "Login fails", "status": "open"}
    },
    "result": {"id": "acme/app#7", "revision": "r1"}
  }
]
```

The fixture checks the request, the shape of the result and the exact grants. It rejects `tickets` in a result, `link`, `unlink` and the `ticket` filter without `tickets.read`. It does not store records, sort them or check `data` against the collection's declaration. Use `conflict`, `uncertain` and `unavailable` errors to test those cases. The [tracker](examples/plugins/tracker/tests/publish.json) and [triage-reader](examples/plugins/triage-reader/tests/next.json) fixtures are complete examples.

The table below describes the legacy call shapes.

## Ticket and automation hosts

| `op` | `request` fields | `result` |
| --- | --- | --- |
| `tickets.get` | `id` (string) | Ticket object |
| `tickets.list` | `options` (object, `{}` if omitted in Lua) | Array of ticket objects |
| `tickets.create` | `request` (object) | Ticket object |
| `tickets.note` | `id`, `body` (strings) | `null` |
| `tickets.move` | `id`, `status` (strings) | `null` |
| `tickets.run` | `id` (string) | `null` |
| `automations.run` | `key` (string), `options` (object, `{}` if omitted in Lua) | Automation run object |

Supply the result fields that your callback uses. For `tickets.list` and
`tickets.create`, the inner object matches the Lua table as JSON. For
`automations.run`, `options` accepts only `request_id` (string) and `input`
(any JSON value), both optional. Use a nonempty `error` string to raise a Lua
error instead of returning a result.

## HTTP

Use `http.request` for `k.http.request`. For a named provider, put `provider.http:ci` in fixture `grants`. Match the request before the host adds credentials:

```json
{"provider":"ci","path":"/checks/123","method":"GET","headers":{"Accept":"application/json"},"body":""}
```

Named requests match the header spelling and **string values** from Lua. Use `{}` for no headers. The worker checks the [allowed headers](plugin-development.md#http-requests) and rejects `1xx` and `3xx` responses except `304`. Direct requests return redirects. Neither follows them.

For direct requests, match all of these fields:

| Request field | Value |
| --- | --- |
| `method` | Effective method string. The default is `GET`. |
| `url` | URL string from Go's HTTP request. |
| `host` | Host from the request URL, including the port if present. Only legacy scripts can override it with a different `Host` header. |
| `headers` | Object of header names to arrays of strings. Use Go's header spelling, such as `Content-Type` and `Etag`. Omit `Host`. Legacy requests include any authorization derived from the URL. Use `{}` for no headers. |
| `body` | Body string, or `""` for no body. |

API 2 rejects credentials in the URL. To test a bearer token, supply a synthetic `env.CI_TOKEN` and grant `credential:CI_TOKEN` and the exact HTTP origin. Set `headers = { Authorization = "Bearer " .. k.credentials.get("CI_TOKEN") }` in Lua. For `env.CI_TOKEN` set to `fake`, expect `"headers":{"Authorization":["Bearer fake"]}`.

Neither fixture dials a server or uses a cookie jar. For both, `result` requires an integer `status` (100 to 999), a
`headers` object of names to arrays of strings, and a `body` string. Use `{}`
and `""` for empty headers and body. Set an optional `body_error` string to
simulate a read error after the supplied bytes. The supported values are
`read failed`, `connection refused`, `network timeout`, `context canceled`, and
`context deadline exceeded`. Lua sees response header names in Go's spelling
as well. For status `101`, the API 2 worker rejects the protocol upgrade. A legacy script receives an empty `body` and no `body_error`.

An `error` string simulates a failure before response headers. Use
`transport failed` or one of the classified failures above, except `read failed`.

## Commands

Use `exec` for `k.exec`. For a named profile, put `provider.exec:checks` in fixture `grants` and match `{"profile":"checks","args":["--version"]}`. The fixture does not look up an executable or start a
process. Match all of these fields:

| Request field | Value |
| --- | --- |
| `cmd` | Nonempty array of argument strings, starting with the executable name or path. |
| `dir` | Directory string, or `""` if omitted. |
| `env` | Object of explicit environment overrides with string values. Use `{}` if none. The object never includes inherited values or a generated `PWD`. |
| `stdin` | Input string, or `""` if omitted. |
| `timeout` | Requested duration as formatted by Go, such as `"1m0s"` for Lua `"60s"`. Use `"0s"` if omitted. The call deadline does not change this value. |
| `stdout_tail` | Requested byte count as an integer, or `0` if omitted. |

The `result` object requires an integer `code` (0 to 255) and strings `stdout`
and `stderr`. Supply the output the callback should receive, including any
truncation. Use a nonempty `error` string to raise a Lua error instead.

## Environment and state

The optional fixture `env` object maps environment variable names to strings.
`os.getenv` reads only this object. Missing and empty strings return `nil`.
Version 1 leaves the clock and local time zone unchanged.

The optional `state` object sets the initial values of `k.state`. A missing key
returns `nil`; a key with a JSON `null` value returns `k.json.null`. State changes
stay in memory and do not write to the plugin's state directory.
