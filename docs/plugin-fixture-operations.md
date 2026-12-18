# Plugin fixture operations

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

Use `plugin call --fixture` for one version 1 callback. For API 2, run a package with a version 2 fixture. From the repository root:

```sh
kontora plugin test docs/examples/plugins/forge-ci docs/examples/plugins/forge-ci/tests/checks.json
```

The [example](examples/plugins/forge-ci/tests/checks.json) probes a commit, checks the failed queue, refreshes the same commit, then checks that the queue is empty. No service needs to listen on the example URL. A fixture cannot use the daemon, live environment, network or executables. `grants` enables only the requested operations on the fixture hosts.

Set `version` to `2` and supply `steps` (1 to 256). Optional fields are `plugin_with`, `state`, `grants`, `env` and `clock`. The clock starts at the Unix epoch unless you give an RFC 3339 timestamp. Each step runs in a fresh worker with the same in-memory state. `advance` moves the UTC clock forward before a callback, for example `"5s"`. It does not fire schedules automatically.

| `method` | How to select and call it |
| --- | --- |
| `probe`, `action`, `deliver`, `doctor`, `event` | Use the same `input` as for one call. Supply `with` for probe, action or delivery settings. |
| `command` | Set `id` to the local command ID. Give `input.request_id`, `args` and, for ticket commands, `ticket_id` and `revision`. Set `confirmed` if required. |
| `view` | Give the view `id` and `input.tickets` snapshot. Use one primary ticket for a panel or tab. Supply only evidence permitted by the grants. |
| `hook`, `schedule` | Set `id` to a declared callback. Supply hook context in `input`. The schedule uses the fixture clock. |
| `subscription` | Supply the subscription `id` and event in `input`. Use an event ID to check duplicate attempts. |
| `retry` | Use the same subscription `id` and `advance` to the retry time. A permanent failure has no retry. |

Give each step its own ordered `expect` array. Use `result` for an exact JSON comparison or `error` for an expected callback failure, for example `{"contains":"retry later","retry_after":"5s","permanent":false}`. A transcript mismatch still fails the test. Use `state` to check selected keys after the callback and `absent` to check deleted keys. The runner reports the failing step without printing actual host arguments.

API 2 resource operations such as `tickets.query`, `runs.outputs` and `workflows.history` take the Lua options object directly as `request`. Supply the JSON value returned by the host or a structured error, for example `{"code":"conflict","message":"revision changed"}`. See `kontora plugin schema` for the operations and fields. For `tickets.create`, omit `request_id` from the expectation if Lua also omits it. The fixture generates `fixture-N`, where `N` is the expectation number across all steps, starting at 1. The live daemon uses random IDs.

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

Use `http.request` for `k.http.request`. Match all of these fields:

| Request field | Value |
| --- | --- |
| `method` | Effective method string. The default is `GET`. |
| `url` | URL string from Go's HTTP request. |
| `host` | Host from the request URL, including the port if present. A nonempty `Host` header overrides this value. |
| `headers` | Object of header names to arrays of strings. Use Go's header spelling, such as `Content-Type` and `Etag`. The object excludes `Host` and includes any authorization derived from the URL. Use `{}` for no headers. |
| `body` | Body string, or `""` for no body. |

The fixture uses the normal HTTP response reader. It does not dial or use a
cookie jar. The `result` object requires an integer `status` (100 to 999), a
`headers` object of names to arrays of strings, and a `body` string. Use `{}`
and `""` for empty headers and body. Set an optional `body_error` string to
simulate a read error after the supplied bytes. The supported values are
`read failed`, `connection refused`, `network timeout`, `context canceled`, and
`context deadline exceeded`. Lua sees response header names in Go's spelling
as well. For status `101`, the API 2 worker rejects the protocol upgrade. A legacy script receives an empty `body` and no `body_error`.

An `error` string simulates a failure before response headers. Use
`transport failed` or one of the classified failures above, except `read failed`.

## Commands

Use `exec` for `k.exec`. The fixture does not look up an executable or start a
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
