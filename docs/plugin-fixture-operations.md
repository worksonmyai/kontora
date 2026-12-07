# Plugin fixture operations

The fixture's `expect` array lists the effects of one callback in order. Each
entry has an `op`, a `request`, and exactly one of `result` or `error`. Indexes
in fixture errors start at 1. An unexpected call fails the fixture even if the
Lua script catches the error. The fixture also fails if any entry is left unused.

Request objects match without regard to key order. Arrays match in order.
Numbers match the JSON spelling that the host receives. For example, `1.0`
never matches `1`. Field names are case-sensitive. If Lua rejects arguments
before reaching a scripted host, the rejected call consumes no entry.

Use synthetic data in fixtures. Fixtures do not run the daemon's ticket or
automation validation or test persistence or event delivery. Each result is
independent of the other scripted calls.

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
as well. For status `101`, the response reader ignores `body` and `body_error`.
Lua receives an empty `body` and no `body_error`.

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
The clock and local time zone are unchanged.

The optional `state` object sets the initial values of `k.state`. A missing key
returns `nil`; a key with a JSON `null` value returns `k.json.null`. State changes
stay in memory and do not write to the plugin's state directory.
