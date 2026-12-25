# API Reference

In legacy shared-token mode, `/api/*` and `/ws/*` require the daemon token
when one is configured. Send it in `Authorization: Bearer`. Browser clients
can use the `kontora_token` cookie or `token` query parameter. Without a token
in legacy mode, most routes require no credentials. The same applies to clients
on the daemon host with [`web.trust_loopback`](configuration.md#skip-the-token-on-this-machine).
In both cases, plugin diagnostics,
[commands](#plugin-commands), [jobs](#plugin-jobs) and [durable deliveries](#plugin-deliveries),
including their status reads, require authentication even on loopback.

With native Pocket ID, the HTTPS board hostname requires a browser session.
Kontora accepts a daemon bearer token only over a real loopback connection
with a loopback `Host`. The static UI and `GET /health` remain public.

The [peer API](#peer-api) under `/api/peer/` requires a separate token.

API responses are JSON unless noted otherwise. Send `Content-Type: application/json` for JSON request bodies; ticket uploads use `multipart/form-data`.
Host and origin checks apply independently of authentication, including when no token is configured.
See [Remote access](remote.md) and [Host and origin checks](configuration.md#host-and-origin-checks) for setup and restrictions.

With `KONTORA_URL` and `KONTORA_TOKEN` set, this read-only request fetches statistics:

```bash
curlie GET "${KONTORA_URL%/}/api/stats" "Authorization:Bearer $KONTORA_TOKEN"
```

When the web server is enabled, the following endpoints are exposed:

| Endpoint | Description |
|----------|-------------|
| `GET /` | Static dashboard UI. |
| `GET /api/tickets` | List all board tickets (JSON). `?all=true` adds the ones whose status has no board column: archived, legacy `closed`, and any foreign status. |
| `POST /api/tickets` | Create a new ticket (JSON body: `title`, `path`, optional `pipeline`, `agent`, `status`, `body`, `branch`, `base_branch`, `scheduled_at`, `kind`, `parent`, `notify`, `notify_channels`). The daemon queues dependency-ready `todo` tickets even with `auto_pick_up: false`. The notify fields are arrays; an absent `notify` inherits project then global status defaults for ordinary tickets, while `[]` stores persistent Off. Unknown statuses or channels return 400. A `scheduled_at` creates the ticket `open` and cannot be combined with another status; one that is malformed or already past answers 400. |
| `GET /api/tickets/{id}` | Get [ticket details](#ticket-detail-views) as JSON. The reserved `archived` path lists Archive rows. |
| `GET /api/ticket/{id}` | Get one primary ticket, including a ticket with the ID `archived`. |
| `POST /api/bootstrap` | Read the first board windows and global activity counts for the applied config revision. See [Board startup](#board-startup). |
| `GET /api/ticket-fields` | Discover [plugin ticket fields](#plugin-ticket-fields) and the applied schema revision. |
| `GET /api/tickets/{id}/fields` | Read typed values, diagnostics and edit revisions. |
| `PUT /api/tickets/{id}/fields` | Set or clear fields in one guarded patch. |
| `POST /api/tickets/with-fields` | Create an ordinary ticket with typed fields before pickup. |
| `POST /api/tickets/query-fields` | List primary tickets with typed filters, ordering and selected fields. |
| `POST /api/board/query` | Read card pages and counts. See [Board query](#board-query). |
| `GET /api/board/activity` | Read [board activity counts](#board-query) without card pages. |
| `POST /api/tickets/lookup` | Search for tickets, resolve source-qualified references, or read epic and Settings counts. See [Ticket lookup](#ticket-lookup). |
| `GET /api/tickets/{id}/cost` | Estimate the cost of finished tracked runs from their activity sidecars and the bundled model-price catalog. |
| `GET /api/tickets/{id}/activity` | Get a run's structured activity, with a plaintext log fallback. Accepts `stage`, `run`, `limit`, `before`, `results`, `log_tail_bytes`, and `after` (for live activity); supports `ETag`/`If-None-Match` revalidation. |
| `DELETE /api/tickets/{id}` | Delete the ticket markdown file without worktree cleanup. Requires `X-Kontora-Confirm: delete-ticket-file`. Only deletes files inside `tickets_dir`. |
| `POST /api/tickets/{id}/run` | Queue a ticket. For an `open` graph ticket moved during a run, confirm the prior invocation stopped and clear it before queueing. Refuse if the stop is unconfirmed. On a passive epic, explicitly activate a supervisor. See [Epics](#epics). |
| `POST /api/tickets/{id}/pause` | Pause a running ticket. On an agent epic, stop only its supervisor; running children continue. |
| `POST /api/tickets/{id}/retry` | Retry eligible stopped work. The daemon handles cleanup and refuses replacement if it cannot confirm termination. Graph retry keeps the executable visit and loop counts, repeats a paused command condition, retries deployment wait registration, or re-arms an eligible wait. Refused at an `end` node. |
| `POST /api/tickets/{id}/workflow-restart` | Start a new graph execution at entry (`{}` body), retaining history and worktree. The daemon checks the prior execution before starting a replacement. |
| `GET /api/tickets/{id}/workflow-restart-preview?node=NODE` | Preview a new execution at `NODE`. Returns the node's exits and a `preview_token`. |
| `POST /api/tickets/{id}/workflow-restart-from` | Apply a preview (`{"node":"NODE","preview_token":"TOKEN"}` body). Returns the saved ticket. |
| `POST /api/tickets/{id}/workflow-release` | Release a declared human or plugin wait using inspected execution/wait identity and revision. See [durable releases](#durable-wait-releases). |
| `POST /api/workflow-events/deployment` | Record immutable deployment evidence for matching present or future waits. See [durable releases](#durable-wait-releases). |
| `POST /api/tickets/{id}/skip` | Skip the current stage or graph node. No request body. |
| `POST /api/tickets/{id}/set-stage` | Select a stage or executable graph node (`{"stage": "..."}` body). |
| `POST /api/tickets/{id}/schedule` | Set or clear the ticket's future pickup time (`{"scheduled_at": "<RFC 3339>"}` or `{"clear": true}` body). A `scheduled_at` that is malformed or already past answers 400. Clearing is refused only while the ticket is running. Answers the updated ticket. See [scheduled pickup](tickets.md#scheduled-pickup). |
| `POST /api/tickets/{id}/move` | Set ticket status (`{"status": "..."}` body). |
| `GET /api/tickets/{id}/review-outcome` | Read the current primary ticket's status, title, control permission and review outcome. See [Review completion](#review-completion). |
| `POST /api/tickets/{id}/review-complete` | Move an inspected ticket to Done if its review revision still matches. See [Review completion](#review-completion). |
| `GET /api/tickets/archived` | List every primary Archive row. The response is unchanged for existing clients. |
| `GET /api/archive/count` | Count primary archived tickets. Returns `{"count": 123}` without rows. |
| `POST /api/archive/query` | Read one Archive page or refresh several pages together. See [Archive](#archive). |
| `GET /api/stats` | Aggregate ticket and run statistics (JSON). Optional filters: `range` (`1d`, `1w`, `30d`, `90d`, or `all`; default `90d`), `project`, and `pipeline`. |
| `GET /api/today` | Read today's primary-board activity and any cached briefing. Accepts an optional `project` filter. |
| `POST /api/today/briefing` | Write or replace the briefing for today's board or the optional `project` filter. |
| `POST /api/tickets/archive` | Archive several closed tickets together. See [Archive](#archive). |
| `POST /api/tickets/{id}/archive` | Archive a closed ticket (optional `{"note": "..."}` body). |
| `POST /api/tickets/{id}/restore` | Return an archived ticket to the status it was archived from. |
| `GET /api/config` | Available pipelines, agents, and projects (JSON). `agents` remains the sorted agent-name list; `agent_infos` adds sorted `{name, model, effort}` metadata for each agent. `bot_agents` lists the configured agents that can run bot chats. The top-level `default_pipeline` exposes the global pipeline default. Projects are sorted by name and carry `name`, `path`, `resolved_path` (`~` expanded), `pipeline`, `epic_child_pipeline`, `agent`, optional `notify`, and `notify_channels`. Optional top-level `default_notify` exposes `notifications.default_statuses`. `channels` and `default_channels` are the configured notification channel names and `notifications.default`; names only, never a chat id or a webhook URL. |
| `GET /api/whats-new` | Read bundled release highlights. Optional `since` is the last acknowledged version. Returns `version` and any `releases` newer than `since` through the running version, newest first. Without a valid `since`, returns only `version`. Returns `{}` for a development build, prerelease, or no upgrade. |
| `GET /api/config/raw` | Read the full on-disk YAML configuration as JSON `content`, without redaction. See [Raw configuration](#raw-configuration). |
| `PUT /api/config/raw` | Validate, replace, and reload the configuration using `content` and optional `expected_content`. See [Raw configuration](#raw-configuration). |
| `GET /api/plugins` | List plugin runtime status and counters. See [Plugins](#plugins). |
| `GET /api/plugins/catalog` | Discover applied commands, views and settings forms. Add `?ticket=ID` for a ticket revision. See [Plugin catalog](#plugin-catalog). |
| `POST /api/plugins/view` | Render a [read-only view](#plugin-views) over a primary board snapshot. |
| `POST /api/plugins/run` | Invoke a [plugin command](#plugin-commands). Requires authentication. |
| `GET /api/plugins/requests/{id}` | Read a [command receipt](#plugin-commands) without repeating the command. Requires authentication. |
| `GET /api/plugins/jobs` | List retained [plugin jobs](#plugin-jobs). Requires authentication. |
| `GET /api/plugins/jobs/{id}` | Read one job's status, progress and result. Requires authentication. |
| `POST /api/plugins/jobs/{id}/cancel` | Cancel an unfinished job. Requires authentication. |
| `GET /api/plugins/diagnostics` | Inspect [applied runtimes, grants and queues](#plugin-diagnostics). Requires authentication. |
| `GET /api/plugins/history` | List [recent plugin attempts](#plugin-attempts). Requires authentication. |
| `GET /api/plugins/traces/{trace_id}` | Inspect [one attempt](#plugin-attempts), including timings and host operations. Requires authentication. |
| `POST /api/plugin-tools` | Call a [Pi stage tool](#plugin-tools) over loopback with an invocation credential. |
| `POST /api/plugin-webhooks/{plugin}/{endpoint}` | Accept a [signed plugin webhook](#plugin-webhooks). Requires a configured endpoint and signature. |
| `GET /api/plugins/deliveries` | Inspect [durable subscription deliveries](#plugin-deliveries). Requires authentication. |
| `POST /api/plugins/redeliver` | Requeue one [failed delivery](#plugin-deliveries). Requires authentication. |
| `POST /api/plugins/resolve-delivery` | Record [operator reconciliation](#plugin-deliveries) without replay. Requires authentication. |
| `POST /api/plugins/{name}/reload` | Reload the config and scripts for the running daemon. See [Plugins](#plugins). |
| `GET /api/tickets/{id}/logs` | Get uncapped raw logs, optionally by `stage` or by exact `stage` and `run`. |
| `GET /api/tickets/{id}/activity` | Get structured stage activity or plaintext fallback. Supports `stage`, `run`, `limit`, `before`, `results`, `after`, and `log_tail_bytes`. |
| `POST /api/tickets/{id}/summary` | Set the ticket's `summary` field (`{"text": "..."}` body). |
| `GET /api/tickets/{id}/changes` | Commits and changed files on the ticket's branch relative to its `base_branch`, or the repo's default branch when unset. Empty payload when the ticket has no branch or the branch was deleted. With `?view=opening`, the response also includes `id`, `path` and the original `base_branch`. The board checks these fields and `branch` against the ticket it opens in parallel. Archived tickets return 204 for this view. |
| `GET /api/tickets/{id}/chain` | The dependency chain through the ticket: everything it transitively waits on, itself, and everything that transitively waits on it. |
| `POST /api/tickets/{id}/init` | Initialize a ticket or save run settings on an initialized `open` ticket (`path`, optional `pipeline`, `agent`, `branch`, `base_branch`, `status`, `notify`, `notify_channels`). `path` is required even for epics. Omit `base_branch` to keep the saved base or send `""` to use the repository default. For ordinary tickets, `status` defaults to `todo` and the daemon queues dependency-ready work even with `auto_pick_up: false`. `open` leaves the ticket a draft and keeps its `scheduled_at` if set. For an `open` graph ticket moved during a run, confirm the prior invocation stopped and clear it before saving. Refuse if the stop is unconfirmed. Omitted `notify` preserves a saved choice or resolves project then global defaults when unset; `[]` stores Off. Defaults use the final requested path. See [notifications](tickets.md#notifications). |
| `POST /api/tickets/{id}/dep` | Make the ticket wait on another one (`{"related": ["<id>"]}` body, exactly one id). |
| `POST /api/tickets/{id}/undep` | Drop a dependency edge (`{"related": ["<id>"]}` body, exactly one id). |
| `POST /api/tickets/{id}/link` | Relate the ticket to each id in `{"related": [...]}`, on both sides. |
| `POST /api/tickets/{id}/unlink` | Remove the relation between the ticket and each id in `{"related": [...]}`. |
| `POST /api/tickets/{id}/parent` | Set a child's epic (`{"parent":"EPIC_ID"}`). Agent epics require the same repository. |
| `POST /api/tickets/{id}/unparent` | Clear a child's parent. Send `{"expected_parent":"epic-id"}` to require that parent, or omit the body for an unconditional clear. A mismatch returns 409. |
| `POST /api/tickets/{id}/unparent-if` | Clear a child's parent only if `{"expected_parent":"EPIC_ID"}` matches. Use this route when a client must refuse older daemons that ignore the field on `/unparent`. |
| `PUT /api/tickets/{id}/children` | Set an epic's display order (`{"children":["CHILD_ID"]}`). Does not change membership or execution order. |
| `PUT /api/tickets/{id}` | Update an editable ticket's description, full body or frontmatter fields (`description`, `body`, `pipeline`, `path`, `agent`, `branch`, `base_branch`, `notify`, `notify_channels`). An absent notify key leaves that field unchanged. `notify: []` stores persistent Off; `notify_channels: []` removes the route override. Unknown statuses or channels return 400. See [notifications](tickets.md#notifications). |
| `PUT /api/tickets/{id}/edit` | Save [editor changes](#guarded-ticket-edits) only if the edit revision matches. |
| `PUT /api/tickets/{id}/body` | Replace the full body only if the expected body hash matches. See [Description and full-body updates](#description-and-full-body-updates). |
| `POST /api/tickets/upload` | Import tickets from raw `.md` file content (multipart form). Requires `X-Kontora-Confirm: upload-tickets`. Every uploaded ticket arrives as an `open` draft: the status is clamped, and any `scheduled_at` and `supervisor_state` are dropped. |
| `POST /api/tickets/{id}/plannotator-review` | Open the ticket's branch diff in Plannotator. Requires a non-graph ticket in `human_review`. Submitted feedback routes the ticket to the built-in rework stage. See [plannotator](configuration.md#plannotator). |
| `POST /api/tickets/{id}/plannotator-annotate` | Open the ticket's own markdown in Plannotator. Requires a non-graph ticket in `open`. Submitted annotations set `kontora: true` and schedule a run that rewrites the ticket. |
| `GET /api/assistant` | Whether the [assistant](configuration.md#assistant) is configured: `enabled`, and when it is, `agent`, `kind`, `model`, `autonomy` and `workdir`. `enabled: false` carries a `hint` naming what to set, which is what the pane shows in place of its composer. |
| `GET /api/assistant/companion` | Companion health, revision, current attention and recent changes. Available without `assistant.agent`. |
| `PATCH /api/assistant/companion` | Record an explicit caught-up checkpoint (`{"revision": 12}`). |
| `PATCH /api/assistant/companion/items/{id}` | Set shared read state using the item's revision (`{"revision": 7, "read": true}`). |
| `POST /api/assistant/companion/messages` | Request a briefing, investigation or follow-up. See [Companion](#companion). |
| `GET /api/assistant/threads` | The chat history, most recently used first. |
| `POST /api/assistant/threads` | Open a chat (optional `{"autonomy": "read"\|"ask"\|"auto"}`; the configured default otherwise). Answers 201 with the chat. |
| `GET /api/assistant/threads/{id}` | One chat and the messages posted to it. |
| `DELETE /api/assistant/threads/{id}` | Drop a chat and its transcript. |
| `GET /api/assistant/threads/{id}/activity` | Read a chat's messages, transcript, live reply, and pending approvals. Use `limit=N` for the latest events, `after=N` for updates, or `limit=0` for status only. Supports `ETag`/`If-None-Match`; retry on 503. |
| `GET /api/assistant/threads/{id}/stream` | Server-Sent Events stream of the message being written, pushed as it grows. Answers 204 when nothing is running and nothing was typed. |
| `POST /api/assistant/threads/{id}/messages` | Post an ordinary chat message (`{"text": "...", "autonomy": "..."}`). Answers 202: the reply arrives through the activity poll. Companion-purpose threads reject this route. |
| `POST /api/assistant/threads/{id}/stop` | Cancel the turn the chat is running. |
| `POST /api/assistant/gate/{gid}` | Answer a change the assistant is waiting on (`{"decision": "approve"\|"skip"}`). |
| `POST /api/assistant/gate/ask` | The agent side of the tool gate, called by the claude `PreToolUse` hook and the pi `tool_call` handler. Authenticated by the per-turn secret in the agent's environment, not by the web token alone. Blocks while a change waits on the user. |
| `GET /api/automations` | Definition list and availability. See [Automations](#automations). |
| `POST /api/automations` | Create a configuration entry with a persistent request identity. |
| `POST /api/automations/preview` | Validate a schedule and return four future timestamps and a description. |
| `GET /api/automations/{id}` | Full automation definition and statistics. |
| `PUT /api/automations/{id}` | Replace editable fields using the current revision. |
| `DELETE /api/automations/{id}` | Remove the configuration entry and stop unfinished work. |
| `POST /api/automations/{id}/run` | Request a manual run with an idempotency identity. |
| `POST /api/automations/{id}/stop` | Stop a specific run. |
| `POST /api/automations/{id}/pause` | Disable future scheduled runs. |
| `POST /api/automations/{id}/resume` | Enable future scheduled runs. |
| `GET /api/automations/{id}/runs` | Paginated run history, newest first. |
| `GET /api/automations/{id}/runs/{n}/log` | Structured and raw logs; `?raw=1` downloads plain text. |
| `GET /api/automations/{id}/runs/{n}/terminal` | Resolve the run's terminal identity on the server. |
| `GET /ws/automations/{id}/{n}` | WebSocket terminal for a server-resolved automation run. |
| `GET /api/events` | Server-Sent Events stream of ticket updates and config, companion, automation, and plugin invalidations. |
| `GET /ws/terminal/{id}` | WebSocket terminal for a verified running window or retained failure shell. Read-only by default; `rw=1` enables input. See [Terminal streams](#terminal-streams). |
| `GET /health` | Health check (returns 200). |

Each `agent_infos` entry in `GET /api/config` reports the model and effort that Kontora detects. Kontora reads the agent's `effort` field and supported CLI flags. Pipeline and stage overrides are not applied. Both response fields are always present. An empty value means Kontora detected no setting.

Notification status arrays preserve the difference between unset and Off:

- In `GET /api/config`, omitted `default_notify` or project `notify` means unset; `[]` means Off.
- In ticket responses, explicit `notify: []` remains an empty array. Do not treat it as an omitted preference.
- On creation or initialization, an explicit request wins over saved statuses, then project `notify`, then global `default_notify`.
- Ordinary updates do not apply defaults. Explicit starts apply defaults only when saved statuses are unset, including older/imported tickets.

See [notifications](tickets.md#notifications) for start behavior, persistent Off compatibility, and Pi-only `waiting`.
Status defaults do not change channel routing, delivery enablement, or `all_changes`.

`GET /api/config` also exposes optional runtime identity:

| Field | Meaning |
|-------|---------|
| `instance_name` | The running daemon’s instance name. It labels the local machine in the web board and matches primary tickets in machine filters. Primary cards have no machine tag. |
| `instance_name_synthetic` | `true` when the daemon uses `default` for claims because neither a configured name nor a hostname was available. |
| `hostname` | The machine hostname, omitted if unavailable. |
| `instance_color` | The configured machine color. Omitted when the web board should pick a color based on the name. |
| `tickets_dir` | Absolute directory for the running ticket store, with symlinks resolved. Omitted if unavailable. |
| `tmux_session` | The running daemon's tmux session name. |
| `tmux_socket` | The existing server's absolute socket path, discovered in the background. Omitted until discovery succeeds or if the session disappears. Discovery does not start a server. |

The daemon captures directory identity when it opens the store. Retargeting a
store symlink or editing restart-only settings does not change that identity.
Socket discovery does not delay config responses.

The local TUI verifies the board through `/api/config`. With the daemon's local
config, it reads the socket and window from the local launch journal. It does not
need the advertised `tmux_session` or `tmux_socket`. If the initial connection
does not report a matching `tickets_dir`, the TUI opens read-only file mode. If
a refresh detects a different board later, the TUI disables attachment until
you restart it. Explicit remote clients do not require these identity fields.

### Stats

`GET /api/stats?field=triage%2Fpriority` adds `field` and `field_counts` to
break down `totals.shipped` by one declared enum or boolean. Counts use the
**current** values of done and archived tickets completed in the selected
range, subject to project and pipeline filters. Each entry has `value` and
`count`, in enum order or `false` then `true`, including zero counts. The last
entry has `value: null` for missing or invalid values. A field edit can change
the breakdown without changing the shipped total.

`GET /api/stats` caches each result for 10 seconds. For completed runs, Stats checks the ticket's log directory before reusing usage totals. New, removed or replaced files change the directory. Edits to file contents in place can take five minutes plus the result cache interval to appear. Today and ticket cost requests still check the files directly.

### Today

Today uses the daemon's local calendar day. Activity from secondary ticket
sources is not included. Spend is estimated from recorded token usage and
known prices. The hourly chart shows measured time waiting on current live
questions. Completed runs do not have a full history of live waits.

`GET /api/today` never calls the assistant. `POST /api/today/briefing` uses the
configured assistant model and sends aggregate counts, without ticket text. The
briefing runs without tools. It requires a direct Claude or Pi executable and
supported provider credentials in the daemon or agent environment. If the
assistant cannot write a briefing, Today still shows the live counts.

A successful write returns the briefing. The daemon keeps it in memory by day
and project. An unknown project returns `400`. A concurrent write returns
`409`, and an unavailable assistant returns `503`.

### Running settings

`GET /api/config` includes an optional `settings` object with values from the
running configuration. The keys and JSON types are:

| Key | Type |
|-----|------|
| `max_concurrent_agents` | integer |
| `auto_pick_up` | boolean |
| `assistant.autonomy` | string |
| `assistant.stream` | boolean |

The daemon omits both assistant keys when no chat agent is configured. A
reported `false` or `0` is a value; an omitted key is unavailable.

### Plugins

When configured plugins provide these declarations, `GET /api/config` returns
them from the applied config:

| Field | Entry |
|-------|-------|
| `channel_types` | `{type, plugin, secret, fields}`. `secret` says whether the type requires a credential. |
| `wait_modes` | `{mode, plugin, fields, ports, needs, inputs, default_poll, min_poll}`. Legacy `needs` and API 2 `inputs` are optional. The graph must add an edge for `timeout` to the declared ports. |
| `action_modes` | `{mode, plugin, fields, ports, inputs}`. `ports` lists the outcomes declared by the action. `inputs` is optional. |
| `web_views` | `{plugin, id, kind, label}`. `id` is local to the configured plugin. The supported `kind` is `human_review_queue`. Render `label` as text. |

For API 2 result bindings, `wait_modes` and `action_modes` can also include `produces` by port and `accepts` by binding name. Each entry describes a `version` and `fields`. Routine ticket events omit the result objects and frozen values.

`type` and `mode` are qualified names. `plugin` is the config key. `inputs`
lists the [workflow inputs](configuration.md#plugin-workflow-inputs) the mode
supports, not the ones selected on a particular node. See [Plugin catalog](#plugin-catalog)
for the field schema and API 2 views. The [Human review queue](plugin-development.md#add-a-human-review-queue)
still uses `web_views` from `GET /api/config`.

`GET /api/plugins` returns an array of status objects. Each includes `name`
(the config key), `bundled`, and `status` (`loaded` or `error`). An entry may
include `path`, `channel_types`, `wait_modes` and `actions` (qualified action modes).
Two optional arrays describe the active [lifecycle event handlers](plugin-development.md#subscribe-to-lifecycle-events).
A rejected reload leaves both arrays unchanged.

- `events` lists only the event names in the `on` table, such as `status_changed`.
- `subscriptions` lists API 2 declarations. Each entry has a qualified `id` (`PLUGIN/SUBSCRIPTION`), an `event` or `topic` name and a `durable` boolean. `false` means best-effort delivery.

| Field | Meaning |
|-------|---------|
| `active_runtime` | The runtime selected for new calls. Contains an opaque `install_id`, the script's declared `name` and `version`, the hex `source_sha256` of the script or package, and `api_version` if declared. The install ID changes when Kontora replaces the runtime. An unchanged or failed reload or a Lua VM reset keeps the ID. A callback can still be running on the previous runtime. A failed install with no prior runtime omits this field. |
| `reload_error` | The last reload failure affecting this entry, with `message` and `scope`. The scope is `plugin` for a named candidate or `config` for a config-wide failure. A config-wide failure does not add a row when no plugin is installed. A successful reload clears the error. A draft rejected before saving does not set it. |
| `calls`, `errors`, `timeouts` | Registry attempts and their errors or deadlines, including timeouts while waiting for a slot. Unavailable calls do not increment these counters. |
| `callback_failures` | Calls that reached the Lua handler and returned an error. This includes invalid callback results and deadlines after entry, but excludes declared refusals, load errors and queue timeouts. |
| `state_resets` | Lua VM resets. |
| `last_registry_queue_delay_ms` | Time spent waiting for a busy registry slot, including waits that end in cancellation or timeout. If a notification switches plugins while waiting, each wait belongs to the plugin the notification waited for. |
| `last_event_queue_delay_ms` | Time in the shared `on` queue, in milliseconds. This includes events rejected as stale after dequeue. Events dropped or discarded before dequeue do not produce samples. |
| `events_dropped` | Deliveries rejected by the plugin's full `on` queue or full best-effort subscription queues since daemon startup. Each queue counts separately. Durable failures and retries do not count. |

Each queue delay shows the last sample Kontora observed for that queue. The two
samples can come from different calls. Kontora omits each delay until it has a
sample.

Registry counters survive runtime replacement for the same key. Removing the
key and adding it again starts new registry counters. The event bus keeps
`events_dropped` for the configured name until the daemon restarts, even if a
reload removes a queue, restores it or switches a subscription to durable delivery.

Path and settings validation can still set the legacy `status` and `last_error`
fields on every active row. If validation rejects a named candidate, its row
gets the `reload_error`.

If `failed_path` is present, it identifies the rejected script and `path`
still points to the running script. A failed edit at the same path does not
set `failed_path`.
The endpoint does not include unconfigured bundled scripts; the CLI adds them to `plugin list`.

`POST /api/plugins/{name}/reload` takes no body. The name must appear in daemon
status. A CLI-only `not_configured` entry does not qualify. The daemon reloads
the full config and all configured scripts. Success returns `204`; an unknown
name returns `404`. The daemon returns `409` if it rejects the reload and keeps
the previous config, runtimes, and event subscriptions. Both endpoints return
`503` if the plugin service is unavailable. After a transport failure, check
plugin status before retrying: the reload can finish after the client disconnects.

#### Plugin catalog

`GET /api/plugins/catalog` returns the applied API 2 declarations, not the
contents of a draft config. The response has opaque strings `board` and
`revision`, plus three arrays (possibly empty):

| Array | Entry |
|-------|-------|
| `commands` | `id`, `label`, `scope` (`board` or `ticket`), argument `fields` and `result` fields. Optional `effects` (strings), `confirmation` (text) and `timeout` (duration string). |
| `views` | `id`, `label`, `kind` and optional `commands` (allowed command IDs). |
| `forms` | `kind` (`plugin`, `channel`, `action` or `wait`), `id` and `fields` for a `with` map. Only declarations with settings have forms. |

On the owning daemon, advertise only the features your client supports. For example, send `X-Kontora-Plugin-Features: view_queries,rich_views,jobs` on the catalog request. Include the same names in the JSON `features` array on `view` and `run`. The daemon omits unsupported pages, rich views, job commands and views that need those commands. Peer access does not include these features.

A page can declare `toolbar: true` and a `query` with `filters`, `sort` and `page_size`. A view with `rich_views` in `features` can return [structured components](plugin-development.md#build-an-application). A command with `job` names a local job. Use the command's qualified `id` to launch it.

IDs use the configured key, for example `ci/refresh`. A `plugin` form uses the
key alone. Match other forms by channel `type` or node `mode`, not the channel
name or node ID. Fields have `name`, `type` and optional `doc`, `required`,
`default`, `enum`, `sensitive`, `min`, `max`, `min_length`, `max_length`,
`pattern`, `min_items` and `max_items`. Objects have `fields`; lists have an
`items` schema. The catalog omits configured values and sensitive defaults.
Edit the corresponding `with` in [raw configuration](#raw-configuration) with
`expected_content`. The catalog revision cannot guard a config save.

Add `?ticket=t-1` for the exact primary ticket's `target_revision`. Copy these
identifiers unchanged into requests. Refetch the catalog after a reload or
reconnect. A rejected reload leaves the previous catalog active.

The catalog and view routes follow normal board access rules. Command,
receipt, job, diagnostic, history, trace and delivery routes require operator
authentication. They return `401` on a legacy board with no token. Bot,
supervisor and worker credentials do not grant operator access. With Pocket ID,
browser POSTs need the board's exact `Origin`.

These routes send `Cache-Control: no-store`. The `run`, `view`, `redeliver` and `resolve-delivery`
POSTs accept up to 512 KiB of JSON (`413` above that). Unknown fields, duplicate
keys and unexpected parameters return `400`. Commands and views require
`source: "primary"` (`403` for another source). For a connected server, use
[remote plugin routes](#remote-plugins) and keep `source: "primary"` in the body.

#### Plugin diagnostics

`GET /api/plugins/diagnostics` returns `plugins`, an array keyed by configured
`name`. Compare `declared_name`, `version`, `api_version`, `source_sha256` and
`install_id` with the release you expected. `permissions` lists what the
package requested. `grants` lists what it can use, subject to callback scope.
For named bindings, `providers` maps each permission to the allowed HTTP `methods` and optional `authenticated` marker, or the number of executable `argument_forms`.
Diagnostics omit origins, credentials, executable paths, arguments and environment values.

`reload_error_scope` identifies a failed candidate (`plugin`) or a failed
config reload (`config`). An unrelated candidate failure leaves this field absent.

`events`, `subscriptions` and `events_dropped` match `GET /api/plugins`.
The optional `queue_drops` array breaks down the total by `queue`, for example
`{"queue":"subscription:ci/watch","dropped":2,"historical":true}`.
`historical` means the queue no longer handles best-effort deliveries.
Dropped events have no callback trace.

`calls`, `errors`, `timeouts`, `worker_resets`, `retries`, `uncertain_commands`
and `view_failures` are runtime counters. They do not
replace request lookup after a restart. `logs` contains up to 32 recent
host summaries with UTC timestamps, without Lua output or raw callback errors.
`pending`, `failed`, `quarantined` and `queue_age_seconds` come from the
delivery journal. Age measures the time since the oldest pending event,
including work in progress or waiting for a retry.

#### Plugin attempts

`GET /api/plugins/history?plugin=ci&ticket=t-1&failures=true` lists completed
attempts, newest first. All parameters are optional:

- `plugin` and `ticket` match the exact configured name and ticket ID.
- `failures=true` selects `failed: true`. `false` (default) includes all attempts.
- `limit` accepts 1 to 100 (default 50). For the next page, pass `next_cursor` as `cursor` with the same filters.

The response contains `attempts` and optional `next_cursor`. Three fields
cover the whole daemon: `started_at` (when recording began), `omitted`
(attempts never stored) and `evicted` (attempts removed to meet
[retention limits](plugins.md#inspect-plugin-attempts)).

Each attempt has `trace_id`, `plugin`, `kind`, `started_at`, `elapsed_ms`,
`decision` and `failed`. Optional fields identify the runtime (`install_id`,
`version`), `callback` and trigger, such as `ticket_id`, `execution_id`,
`wait_id`, `request_id` or `event_id`. Reloads have their own `kind: "reload"`.
A config-wide failure produces one entry with an empty `plugin`. Clearing a
reload error without replacing the runtime does not produce an `applied` entry.

`handler_entered: true` means the daemon observed entry into the Lua handler.
Without that signal, `outcome` describes dispatch and can include a preflight error.
`failed` covers both the call `outcome` and the daemon's `decision`.
For example, `outcome: "ok"` with `decision: "discarded"` counts as a failure.
Depending on the decision, the daemon can include `next_poll`, `port`,
`retry_at` or `policy`.

`GET /api/plugins/traces/{trace_id}` takes the exact `trace_id` without filters.
It returns the attempt fields plus:

- `phases_ms`: milliseconds by phase. Missing timings mean unavailable, not zero.
- `host`: operations with `operation`, `duration_ms`, `status` and optional `http_status`. The field is `null` if empty.
- `host_omitted`: the number of operations beyond the limit.

Traces omit arguments, payloads, URLs, credentials, Lua output and raw errors.
The daemon omits free-form identifiers and versions from traces. Each identifier
can contain up to 512 ASCII letters, digits, periods, underscores, plus signs or
hyphens. Plugin names also allow internal spaces. A slash separates a callback's
plugin and local ID.

Invalid IDs and unknown, repeated or invalid filters return `400`.
A missing trace or a cursor outside the retained matches returns `410`.
Restart the query without `cursor`. An empty result returns `200` with `attempts: []`.

#### Plugin commands

Inspect the command, effects and target first. If `confirmation` is present,
show that text and send `confirmed: true` only after approval. For example,
`POST /api/plugins/run` for a ticket command takes:

```json
{
  "board": "<board>", "revision": "<catalog revision>", "source": "primary",
  "command": "ci/refresh", "ticket": "t-1", "target_revision": "<ticket revision>",
  "request_id": "refresh-92f1", "args": {}, "confirmed": true
}
```

Omit both `ticket` and `target_revision` for a board command. `args` defaults
to `{}` and must be an object of at most 32 KiB. Choose a fresh `request_id`
per operation on this board (1–128 ASCII letters, digits, `_` or `-`). Keep it
before sending. The daemon checks the revisions again after waiting for the
plugin. A stale request can return `409` before admission or a recorded
`failed` result with `error.code: "conflict"` after admission. Inspect the new
catalog and ticket before confirming a new request.

Both `run` and `GET /api/plugins/requests/{id}` return `200` with `request_id`
and `status`. Check `status` even on HTTP success:

- `complete`: `result` contains the validated public result fields.
- `failed`: `error` includes `code` and `message`. With `code: "refused"`, the command returned a declared refusal before any possible effect. The public message comes from the command's `refusals` map. For other errors, inspect effects before retrying.
- `uncertain`: no reliable result yet. The operation may still be running or
  may have taken effect. Check the receipt again and inspect the target and
  provider before doing anything that might repeat the effect.

A disconnect does not cancel an admitted command. Look up the original ID on
that board (`404` if no receipt exists). Repeating the identical request returns
the stored outcome, even after a ticket edit or plugin removal. Reusing the ID
with changed input returns `409`. Never issue a new ID just to recover a response.

#### Plugin jobs

Launch a job through its confirmed board command. A `complete` command receipt with `result.job_id` means the daemon accepted the job. The job can still fail. After a lost reply, look up the original `request_id` on the owning daemon. Use `result.job_id` for subsequent job requests.

`GET /api/plugins/jobs` returns an array, newest first. `GET /api/plugins/jobs/{id}` returns one entry. For example:

```json
{"id":"<job ID>","request_id":"scan-42","plugin":"releases","job":"readiness","status":"complete","attempt":2,"result":"Ready"}
```

`attempt` counts step invocations, including retries. `progress` and `result` are optional plain text. The response omits arguments and checkpoints. Expect `prepared`, `queued`, `running` or `paused` before a terminal status of `complete`, `failed` or `cancelled`.

Send `POST /api/plugins/jobs/{id}/cancel` without a body. The response shows the resulting status. Cancellation leaves terminal jobs unchanged. None of these routes accept query parameters. After the daemon prunes a finished job, lookup returns `404`. The original receipt still identifies that job. See [job recovery](plugins.md#recover-a-job).

#### Plugin views

`POST /api/plugins/view` takes the catalog identity and a qualified view ID:

```json
{"board":"<board>","revision":"<catalog revision>","source":"primary","view":"ci/badge","tickets":["t-1","t-2"]}
```

| `kind` | `tickets` |
|--------|-----------|
| `card_badge` | Batch 1–100 distinct visible primary ticket IDs. Match components by `ticket`, not position. |
| `ticket_panel`, `ticket_tab`, `workflow_evidence` | Exactly one primary ticket ID. |
| `page`, `board_filter`, `queue`, `today_widget`, `settings`, `command_menu` | Omit. |

For a page with a declared `query`, send only supported filters and sort keys. For example:

```json
{
  "board":"<board>","revision":"<catalog revision>","source":"primary",
  "view":"releases/list","features":["view_queries","rich_views","jobs"],
  "query":{"text":"release","project":"demo","status":"todo","sort":"title"}
}
```

The response adds `page` with the normalized `query`, opaque `snapshot`, matching `total` and optional `next`. For the next page, copy `page.query` and set `query.cursor` to `page.next`. Omit the cursor after changing filters or sort. Never combine snapshots. On `409` or reconnect, discard the cursor and pending confirmation. Fetch the catalog and start from the first page.

For an action on a paged view, copy the complete `page` into `inspection.page` alongside `view` and `control`. The daemon rechecks the page before dispatch. Even a title edit can move a ticket off the page without changing its status.

For a `workflow_evidence` view with the `review_report` feature, also send `"report_id":"<history[].review.id>"`. Omit it for other views. This placement is local only. For a returned control, copy the same ID into `inspection.report_id` alongside the original `view`, `tickets` and `control`. Keep the opaque `control.report_binding` from that response. If the view returns `expires_at` (Unix seconds), mark the snapshot stale at that time, even while the pane stays open. The daemon rechecks the primary ticket, revision, report and project at dispatch. Never supply a repository or URL as the target. Discard responses after switching reports, even on the same ticket.

The response contains `components` and, for ticket commands, a `target_revisions` map keyed by ticket ID.
Use the revision from that response for `target_revision`. Never replace it with a newer catalog value.
If the revision is missing or stale, refresh the view and ask for confirmation again.
Standalone queue actions require a listed selection. Table actions name their own ticket. Board commands omit both target fields.

Render `text`, `badge`, `stat`,
`key_value`, `table`, `ticket_list`, `progress`, `link`, `button` and `form`
with client controls. Treat strings as text, never HTML or terminal commands.
A button or form names a command; rendering it does not invoke that command.
Views read snapshots, not live provider data. On `409`, discard the stale
response and refresh the catalog and view. Ignore responses for a ticket or
view the user has left.

For a view with `features: ["view_controls"]`, support the [extended components](plugin-development.md#add-row-actions) or omit the view. Render `chart` as a table if needed. Keep each action's original `row` even when the displayed order changes.

For commands opened from such a view, include `inspection` in `POST /api/plugins/run`. Set `view` to the qualified view ID, `tickets` to the original view request's IDs if present and `control` to the complete bound button or form from the response. For example:

```json
{"view":"slots/slots","control":{"type":"form","row":1,"ticket":"ci-1","command":"slots/reserve","label":"Reserve east","preset":{"region":"east"},"choices":{"window":["evening"]}}}
```

Include the preset values and selected choices in `args`. Never submit a disabled control. Refresh and compare the entire control before dispatch, including choices and `disabled_reason`. A changed control needs new confirmation even when the ticket revision matches. The daemon checks the control against a fresh projection. A mismatch returns `409` before admission or a failed receipt if the command was already queued. Direct commands do not require a view inspection.

#### Plugin tools

The injected Pi extension calls `POST /api/plugin-tools` for a [selected alias](configuration.md#read-only-pi-tools). The endpoint requires loopback and the invocation's dedicated bearer token. An operator token, cookie or peer credential cannot substitute for it. Never copy the invocation token to another client.

The JSON request contains `ticket_id`, `invocation_id`, `visit_id`, `tool` (the alias) and `args` (an object). The daemon supplies the accepted snapshot. Success returns `{"text":"..."}`. The request limit is 16 KiB, including up to 8 KiB of arguments. The server accepts up to 32 requests per second across invocations.

The credential cannot authorize other routes. A scope mismatch, terminal report, cancellation, runner exit or package replacement prevents further calls. The client must not retry with operator credentials.

#### Plugin webhooks

Send `POST /api/plugin-webhooks/{plugin}/{endpoint}` directly to the daemon with the [endpoint configuration](configuration.md#plugin-event-delivery). Use `Content-Type: application/json` and an uncompressed JSON object of at most 32 KiB matching the subscription's topic. For `forge/updates`, the object is `{"commit":"<full SHA>","status":"passed"}`. Do not send an operator token.

Sign the following bytes with HMAC-SHA256 using the key named by `secret_env`. Each `\n` represents one LF byte. Append the exact request body after the last LF. Do not reformat the JSON after signing.

```text
v1\n{plugin}/{endpoint}\n{timestamp}\n{delivery_id}\n{body}
```

Send each header once:

- `X-Kontora-Timestamp`: decimal Unix seconds within five minutes of the daemon clock.
- `X-Kontora-Delivery-ID`: 1 to 128 ASCII letters, digits, underscores or hyphens. Keep it unique within the endpoint.
- `X-Kontora-Signature`: `sha256=` followed by the hex digest.

`202` with `{"event_id":"..."}` confirms that the daemon saved the event and its route. The subscription receives the validated data without request headers. It cannot release a workflow wait. A matching notification can advance the next poll, but the probe still checks the frozen commit.

Retry lost responses with the same delivery ID and body. Refresh the timestamp and signature as needed. For 24 hours, a duplicate returns the original ID and a changed body under that ID returns `409`. Invalid data returns `400`, bad signatures return `401`, and oversized bodies return `413`. The daemon limits webhook requests to 60 per second across endpoints. Respect `Retry-After` on `429` or `503` (admission unavailable).

#### Plugin deliveries

`GET /api/plugins/deliveries` returns one row per retained durable subscription
delivery, not one per attempt. It excludes notification sends. Each row has `subscription`
(`PLUGIN/SUBSCRIPTION`), stored subscription `identity`, `event_id`, `kind`, `state`, `attempts`, `created` and
optional `reason` and `next` (retry time). Times use RFC 3339. The event payload
is not included. `pending` includes in-flight attempts and scheduled retries.
`acked` means the daemon recorded success. `failed` means automatic retries
stopped. `quarantined` means the write was ambiguous or the subscription changed.

After checking for an existing external effect and fixing the cause, send the
exact pair from a `failed` row to `POST /api/plugins/redeliver`:

```json
{"subscription":"ci/index","event_id":"evt-1"}
```

`204` means requeued, not delivered. The attempt count resets and the event ID
stays the same. `409` means the subscription identity or state no longer matches,
or the journal cannot admit another attempt. Refetch the list after a conflict or disconnect.

For a quarantine, first reconcile the ticket and any external effect. Only then
send the stored identity to `POST /api/plugins/resolve-delivery`, even if the
plugin is no longer installed:

```json
{"subscription":"ci/index","event_id":"evt-1","identity":"<stored identity>","confirmed":true}
```

`204` records `state: cancelled`, `resolution: operator reconciled` and
`resolved_at` until the journal prunes the completed record. No callback runs.
`409` means the request did not identify one inactive quarantine or the daemon
could not rule out pending automation recovery. See [delivery recovery](configuration.md#plugin-event-delivery).

### Raw configuration

`GET /api/config/raw` returns `{"content":"<YAML>"}` containing the daemon's on-disk configuration.
The response is not redacted and can include tokens, webhook URLs, and other credentials stored in the file.
Treat the response as sensitive.

`PUT /api/config/raw` accepts a JSON object:

- `content` is the complete replacement YAML, not a partial update.
- Optional `expected_content` must exactly match the current file contents. A mismatch returns `409` without saving.
  Omitting it or sending `null` does not protect against changes since the client's last read.

PUT validates a single YAML document before saving and reloading it. Invalid configuration returns `400`; success returns `204`.
There is no check-only mode: a `check` field or query parameter does not prevent saving.
PUT rejects changes to `remote_access` or `remote_servers` before saving. Edit them on disk and restart the daemon.
Other [restart-only settings](configuration.md#what-needs-a-restart) keep their running values until restart.
If reload fails after saving, PUT returns `500` with this response:

```json
{
  "error": "config saved but reload failed: <reason>",
  "code": "config_saved_reload_failed"
}
```

The file contains the submitted YAML, but the daemon could not reload it.
This response is `500` even if the reload failure wraps a conflict.
A `409` response means the daemon refused the write before saving.
The `code` field is additive; older clients still report failure through the unchanged `error` field.
Clients can use the submitted YAML as their saved baseline, but must show the reload failure.
To retry applying the configuration, send an explicit conditional PUT with the saved YAML as `expected_content`.
Do not automatically retry after a transport failure or an unrecognized response: the save outcome is uncertain.
A successful reload does not remove the restart requirement for restart-only settings.

### Bots

Bot operator routes use the board's normal authentication. Bot execution
credentials cannot call these routes or approve an Assistant action.

| Method and path | Behavior |
|-----------------|----------|
| `GET /api/bots` | Return `{available, bots}`. Each row has the profile fields and activity counts. |
| `GET /api/bots/{botID}` | Get the `chat` summary, attached definitions, retained runs, terminal questions, action receipts, and memory history. `chat.latest_message` and `chat.latest_reply` contain previews when available. |
| `PUT /api/bots/{botID}` | Create or edit a profile with `name`, `agent`, optional `brief`, and optional `project`. Set `create_only: true` to get `409` if the profile already exists. |
| `DELETE /api/bots/{botID}` | Delete an unattached profile and retire its ID. |
| `GET /api/bots/{botID}/chat` | Get the bot's chat in the Assistant format. The chat has one stable `id` per bot. Opening it does not start a turn. |
| `POST /api/bots/{botID}/chat/messages` | Send a message with `text`, `submission_id`, and optional `autonomy`, `context`, and `question`. Returns `202` on admission or a matching retry. |
| `GET /api/bots/{botID}/chat/activity` | Read messages, transcript events, and pending approvals in the Assistant activity format. |
| `GET /api/bots/{botID}/chat/stream` | Stream the current reply in the Assistant stream format. |
| `POST /api/bots/{botID}/chat/stop` | Stop the bot's current chat turn. |
| `POST /api/bots/{botID}/memory/undo` | Restore `revision` as a new revision. `expected` must match the current revision. |
| `POST /api/bots/{botID}/runs/{automationID}/{n}/followup` | Return a chat draft for a run with `followup_available: true`. Supply `answer` to save an answer to that run's question. This route never sends the draft. |

List rows include `open_questions`, `chat_turns`, `automation_count`, `last_activity`,
`run_outcomes`, and `running`. `run_outcomes` holds up to 14 entries in run order, oldest first.
`automations_updated` signals changes to bot activity as well as automation activity.

To discuss a run, send `context: {"automation_id":"…","run":1}` for a retained,
finished run owned by the bot. Chat and activity responses include the same `context` on
admitted messages, with `question` if the message answers a question. Get the run
name and result from the bot detail. Reuse the same `submission_id`, text,
run context, and question when retrying a Send. Changing a message under the
same submission ID returns `409`.

The follow-up route returns `{text, context}` and, for a saved answer, `question`
and `submission_id`. Send those fields with the saved text to link the answer
to the admitted turn. Saving an answer does not restart the automation or make a
model request. The question stays open until Send admits the turn. The detail
response includes each question's `id`, `answer`, `sent`, and, once sent, `turn`.
Ticket `bot_actions`, receipts, and memory revisions name their source as `{turn}`
or `{automation_id, run}`.

The next Send uses the current bot settings. If the agent, launcher settings,
model, or effort change, the bot starts a new runtime session. The chat still
shows earlier turns. The new session gets the current brief and memory, but it
does not replay messages from earlier sessions.

The runtime receives a short-lived bearer credential for `POST /api/bot-tool`
and the bot tool's Model Context Protocol route at `POST /api/bot-mcp`. Tool
requests supply `name`, `request_id`, and `arguments` (a JSON object encoded as
a string). Do not reuse a request ID for different arguments in one execution.
If a receipt reports `uncertain`, check the board before submitting another write.

### Automations

See [Automations](automations.md) for timing, overlap, workspaces, and recovery.
All automation routes use the existing shared-token, Host, and origin protections.
Without a configured token or authority mode, ordinary local access remains available.
With authority mode enabled, automation routes require an operator credential in `X-Kontora-Operator-Token`.
Worker attempt capabilities cannot read or mutate automations.

Send `Content-Type: application/json` for request bodies.
Automation handlers accept one JSON object, limited to 512 KiB, and reject unknown fields and trailing JSON values.
The limit allows JSON escaping of a 65,536-byte prompt.
Errors use `{"error":"..."}`:

| Status | Meaning |
|--------|---------|
| `400` | Invalid fields, schedule, JSON, run number, or pagination. |
| `404` | Definition or run not found. |
| `409` | Stale revision, conflicting request identity, or an external configuration change. |
| `503` | Automation storage unavailable. |

#### Definitions and creation

`GET /api/automations` returns `{"available":true,"definitions":[...]}`.
An empty list is `[]`, never `null`.
If the optional service or storage is unavailable, the list still returns `200`:

```json
{"available":false,"error":"automation storage unavailable","definitions":[]}
```

Other management and history routes return `503` when unavailable. Stateless preview remains available.
`GET /api/automations/{id}` returns a definition directly.

`POST /api/automations` accepts:

```json
{
  "request_id": "report-creation-1",
  "key": "morning-report",
  "definition": {
    "name": "Morning repository report",
    "prompt": "Inspect recent changes and report potential regressions.",
    "path": "/srv/projects/app",
    "agent": "claude",
    "model": "",
    "schedule": "0 9 * * 1-5",
    "on": [{"event":"status_changed","from":["human_review"],"to":["done"]}],
    "timezone": "Europe/Berlin",
    "workspace": "worktree",
    "overlap": "skip",
    "timeout": "30m",
    "enabled": false
  }
}
```

`key` is optional. An omitted key is derived from the name.
Explicit keys must use lowercase kebab-case, start with a letter, and contain at most 100 bytes.
`request_id` must be nonblank and at most 200 bytes. Keep it unchanged when retrying the same creation.
Matching retries return the recorded definition; different inputs with the same identity return `409`.
Success returns `201`, including on a retry.

The fields shown inside `definition` are editable, along with optional `bot_id`
and `unattended`. An unattended grant requires a bot attachment. Changing an
existing attachment clears its grant; grant writes in a separate update.
Defaults are `timezone: UTC`, `workspace: worktree`, `overlap: skip`, `timeout: 30m`, and `enabled: false`.
Use a configured agent and repository. A model override requires a supported agent.
`workspace` is `worktree` or `repo`; `overlap` is `skip`, `queue`, or `replace`.
Set `schedule`, a nonempty `on` list, or both. See [schedules](automations.md#schedules) for numeric cron and whole-minute intervals.
`on` accepts up to 16 [event triggers](automations.md#event-triggers). Each trigger has an `event`, optional `project`, and optional status lists `from` and `to`.
Only `status_changed` accepts status filters.
Read-only fields such as `id`, `revision`, `next`, and terminal targets are not accepted inside `definition`.

Responses embed the specification and add:

| Field | Meaning |
|-------|---------|
| `id`, `key`, `revision`, `created_at` | Server identity, configuration key, editable revision, and creation time. |
| `next`, `next_runs`, `schedule_human` | Schedule cursor, future timestamps, and a readable description. |
| `project` | Matching configured project. |
| `running`, `current_run`, `last_run` | Current execution state and run summaries. |
| `runs_total`, `success_rate`, `avg_wall` | Run count, nullable success percentage, and nullable average wall time in seconds. |
| `spend_30d`, `priced_runs`, `tracked_runs` | Nullable decimal cost estimate and its coverage counts. Unknown cost is not zero. |

`PUT /api/automations/{id}` accepts `{"revision":7,"definition":{...}}`.
Send the complete editable specification and current nonzero revision. PUT is not a partial update.
Success returns `200` with the updated definition.
Cursor advancement does not change the editable revision. Clients cannot set the cursor.
A stale revision or changed configuration returns `409` without overwriting the file.
Refetch and compare saved fields with the draft before retrying.

`DELETE /api/automations/{id}` accepts `{"revision":7}` and returns `204`.
Deletion removes the YAML entry and stops unfinished work. Historical runs and artifacts remain.

`POST /api/automations/{id}/pause` and `/resume` accept `{"revision":7}` and return the updated definition with `200`.
Pause changes `enabled`, which disables schedules and event triggers without cancelling accepted runs.
Resume selects a future schedule slot, if configured, and accepts new matching events.

#### Schedule preview

`POST /api/automations/preview` accepts:

```json
{"schedule":"0 9 * * 1-5","timezone":"Europe/Berlin"}
```

`timezone` defaults to `UTC`. Use an IANA name; `Local` is invalid.
Numeric five-field cron and intervals of at least one whole minute are supported.
`1m`, `90m`, and `2h` are valid; `30s`, `90s`, and `@daily` are invalid.
Success returns `200` with four RFC 3339 timestamps and a readable description:

```json
{"occurrences":["2030-01-02T09:00:00+01:00","2030-01-03T09:00:00+01:00","2030-01-04T09:00:00+01:00","2030-01-07T09:00:00+01:00"],"human":"weekdays at 09:00"}
```

Timestamps are after the current server time. Preview does not save a definition or start a run.

#### Runs and logs

`POST /api/automations/{id}/run` returns a Run with `202`. Send a nonblank `request_id` of at most 200 bytes and optional `input`:

```json
{"request_id":"manual-run-1","input":{"ref":"main","include_tests":true}}
```

`input` can be any JSON value and is limited to 64 KiB. The entire request body is still limited to 512 KiB.
Matching retries return the same run without another launch. Reusing the request identity with changed input returns `409`.
Manual requests work while paused and follow the saved overlap policy.
A `202` response means accepted, not completed; overlap can produce a skipped run.

`POST /api/automations/{id}/stop` accepts `{"n":12}` and returns the run with `202`.
The positive run number selects the target. Stopping does not prove termination; inspect the returned phase and subsequent history.

`GET /api/automations/{id}/runs?offset=0&limit=20` returns `{"runs":[],"total":0}`.
History is newest first. `offset` defaults to `0`; `limit` defaults to `20` and must be between `1` and `200`.
An offset beyond the last run returns `[]` with the unchanged total.
Invalid, negative, overflowing, or repeated pagination parameters return `400`.

Run fields include:

- `automation_id`, `key`, `n`, `revision`, and `invocation_id`.
- `phase`: `queued`, `preparing`, `running`, `stopping`, `terminal`, or `recovery_required`.
- `outcome`: empty until terminal, then `complete`, `failed`, or `skipped`.
- `trigger`: `schedule`, `manual`, `event`, or `plugin`; `scheduled_for`, `accepted_at`, `started_at`, and `completed_at` timestamps.
- `input`: the JSON value supplied for the run, including the event for an event-triggered run. Omitted when absent.
- Nullable `exit_code`, `observed_exit_code`, and decimal-string `cost`; `result` contains the summary or failure reason.

Operator responses can also expose the frozen `spec`, workspace, branch, artifact paths, and exact terminal metadata.
These fields are server-owned. Clients cannot select process targets through mutation bodies.

`GET /api/automations/{id}/runs/{n}/log` returns `{"lines":[...],"raw":"..."}`.
Each line contains `at`, `source` (`kontora` or `agent`), `kind`, and `text`.
Kinds are `lifecycle`, `text`, `tool_call`, `tool_result`, `success`, `warning`, and `error`.
`?raw=1` returns `text/plain; charset=utf-8` instead.

`GET /api/automations/{id}/runs/{n}/terminal` resolves the saved target.
`GET /ws/automations/{id}/{n}` opens its terminal WebSocket. `rw=1` enables input; the default is read-only.
The server verifies the saved terminal identity. Client-supplied session or window names do not select a target.

The `automations_updated` Server-Sent Events event contains `{}`.
Refetch definitions and visible history after invalidation or reconnect, without replacing unsaved drafts.

### Terminal streams

`GET /ws/terminal/{id}` accepts `cols` and `rows` for the initial terminal size
(default 80 by 24, maximum 1000 each). Without `stream=pane`, binary frames contain
the tmux-rendered attach stream. Existing CLI clients can keep using that protocol.

With `stream=pane`, binary frames contain the agent pane's raw terminal output.
The first frame describes a snapshot, for example
`{"type":"reset","cols":200,"rows":50,"bytes":12100,"more":true}`.
Read `bytes` bytes from the following binary frames. Apply the reset, size and
snapshot together so the browser does not show a blank screen or partial history.
The next binary frame resumes live output. A pane size change or an output queue
overflow starts another snapshot. Binary frames are at most 32 KiB.

The first snapshot includes the visible screen and up to 128 rows of history.
`more` is true if tmux has older rows. Otherwise the server omits it.

Clients send JSON text messages:

- `{"type":"resize","cols":200,"rows":50}` requests a new size for the shared pane.
  The most recent viewer to request a size controls that pane's dimensions.
  The browser requests a size only when its own terminal host changes size.
  A reset from another viewer's resize does not cause a request. When the browser
  reconnects, the URL contains the current size of its terminal host instead of the
  last shared grid. On open, the browser requests a size only if the host changed
  while the socket connected.
- `{"type":"history"}` requests a new snapshot with up to 5000 rows of history.
  The server uses this depth for the rest of the connection and ignores repeated requests.
- `{"type":"mode","rw":true}` enables input on the current pane stream. The server
  checks the ticket's terminal identity again before enabling input. Set `rw` to
  `false` to return to read-only mode. Neither change requires a new connection.
- `{"type":"input","data":"hello\n"}` sends UTF-8 input when the stream is writable.
  The `rw=1` query parameter sets the initial mode. Read-only streams discard input.

Pane-stream clients must suppress replies to `CSI c`, `CSI > c`, `CSI n`,
`CSI ? n`, `CSI $ p`, `CSI ? $ p` and `DCS $ q`.
Suppress OSC 4/10/11/12 only when every colour specification is `?`.
The browser registers xterm.js parser handlers for these queries. tmux answers
supported queries itself; unmatched palette queries remain unanswered.
Focus reports remain input.

The browser retains up to 5000 scrollback rows in the normal buffer on mobile and
desktop. When you scroll back, the browser requests older rows if the snapshot
reported `more`. On mobile, read-only vertical touch gestures do not send input,
change input permission, focus the terminal or request a pane size.
Incoming output continues while you read history.
The mobile Jump to live button returns to the bottom without reconnecting.
Terminal history does not change Activity's follow setting.

Alternate screens have no local screen history. The browser does not expose the
hidden normal buffer as alternate-screen history. On mobile, View Activity opens
the current run's transcript, not an older selected run. If the current run is not yet
addressable, the browser reports that Activity is unavailable. Activity cannot
replay previous terminal screens or recover erased output.

A snapshot replaces the buffer after pending writes finish. If you are reading
history, the browser looks for the same top line after a snapshot or a synchronized
redraw that clears scrollback. If the line has changed, the browser uses the previous
distance from the bottom when possible. Reconnecting or opening another subject
starts at the latest output.
Scrollback is not durable history and does not bound the browser's total memory.

On desktop, switching to another detail tab or putting the browser tab in the
background keeps a ticket or supervisor Session stream open for 60 seconds.
If you return within that time, the same socket and
terminal show the output that arrived while the tab was hidden. After 60 seconds,
the browser closes a read-only stream that is connected and idle. The browser keeps
xterm.js, and the daemon removes the tmux viewer. When you return to Session, the
browser opens one new stream. Its reset replaces the local history and reading
position. Its size request can resize the shared pane for other viewers. The browser
keeps the stream open for writable sessions, history review, input that is still
being sent and live questions. It checks these conditions again when the 60 seconds
end. A disconnect, a new stream or another subject cancels the timer. After a real
disconnect, Retry is still necessary. Phone layouts and automation terminals do
not use this timer.

Appearance settings include a Terminal renderer choice for the browser. The
browser stores it in `localStorage` under `kontora-terminal-renderer`. It never
writes the choice to `config.yaml` and other browsers do not see it.

- Auto, the default, uses the WebGL renderer. If WebGL cannot load, the terminal
  uses the DOM renderer. After a lost WebGL context, the browser tries WebGL one
  more time. If the context is lost again, the terminal uses the DOM renderer
  until the browser builds a new terminal or the choice changes. The socket stays
  connected and Unicode 11 widths remain.
- DOM uses the DOM renderer and never requests a WebGL context.

A changed choice applies the next time a terminal opens. A retained terminal keeps
its buffer and changes only its renderer.

Snapshots cannot restore the current text attributes, saved cursor, character sets
or custom tab stops from tmux.
With tmux before 3.7, snapshots also reset bracketed paste and synchronized output
because tmux does not expose those modes.

### Remote servers

Use the current board's credentials and origin. `GET /api/ticket-sources` lists
[configured servers](remote.md#use-one-board-for-several-servers) with
`kind: "server"` and an `id` of `server-<board ID>`. Use that ID as `{source}`.
For example, `GET /api/servers/server-studio/tickets/abc` reads Studio's `abc`.
`GET /api/tickets/abc` always reads the local ticket. Match ticket responses by
`(source, id)` before applying them. Check `can_edit` and `can_control` before
offering actions.

Prefix these paths with `/api/servers/{source}/`. Use the same request bodies
and query parameters as on the owner's board. The owner checks each operation.

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `tickets` | Read the latest snapshot of the owner's primary cards as `{"tickets": [...], "archived_count": 0}`. |
| `GET` | `config`, `pr-lookup`, `branch-lookup` | Load the owner's choices and validate inputs. |
| `POST` | `attachments`, `templates/preview`, `templates/create`, `tickets` | Stage files, preview a template or create a ticket. |
| `GET` | `tickets/{id}`, `tickets/{id}/files/{attachment}` | Read ticket details or an attachment. |
| `GET` | `tickets/{id}/runs/{invocation}/files/{capture}`, `tickets/{id}/cost` | Read a captured result file or the cost estimate. |
| `PUT` | `tickets/{id}/edit` | Save a [guarded edit](#guarded-ticket-edits). |
| `POST` | `tickets/{id}/{action}` | Use `init`, `run`, `pause`, `retry`, `move`, `schedule`, `skip`, `set-stage`, `note` or `summary`. |
| `GET` | `tickets/{id}/activity`, `tickets/{id}/logs`, `tickets/{id}/changes` | Read output and changes. Keep activity cursors and ETags separate for each source, ticket and run. |
| `GET` | `tickets/{id}/terminal` | Upgrade to a WebSocket using the [ticket terminal protocol](#terminal-streams). Disconnecting closes only the viewer. |
| `GET` | `tickets/{id}/review-outcome` | Inspect the owner's current outcome and `review_revision`. |
| `POST` | `tickets/{id}/review-complete` | Send the inspected revision for [review completion](#review-completion). On `409`, inspect the new outcome. |
| `POST` | `tickets/{id}/workflow-release` | Release a [durable wait](#durable-wait-releases). The receipt records the client's name from the owner's config as the operator. |
| `GET` | `tickets/{id}/workflow-restart-preview` | Preview a restart from a node. |
| `POST` | `tickets/{id}/workflow-restart`, `tickets/{id}/workflow-restart-from` | Start a new graph execution at entry or from the previewed node. |
| `POST` | `tickets/{id}/archive`, `tickets/{id}/restore` | Archive a closed ticket or restore it. |
| `DELETE` | `tickets/{id}` | Delete the ticket. Requires the same `X-Kontora-Confirm` header as a local delete. |

[Note edits and reactions](#notes) also use the same paths relative to this
prefix. [Remote plugins](#remote-plugins) require separate access. Folder
routes, Claim and bulk actions are unavailable here.
Only `review-complete` can finish Human review on a server. The owner rejects
`move` to Done and `skip` on the last stage while the ticket is in Human review.
It also rejects a restart that would move the ticket from Human review to Done.

An unknown source returns `404`. An offline server returns `503`. If the owner
runs an older version without the operation, the board returns `501` and asks
you to upgrade Kontora on that server.

If the board cannot reach the owner or the owner refuses the connection, the
board returns `502`. The `error` names the configured host and the reason, for
example `Connection refused by studio.example.com:8443` or
`studio.example.com:8443 rejected the token`. It never contains the token.

`X-Kontora-Not-Sent: 1` means the operation did not start. Fix the cause and
send the request again. A `502` without this header means the result is unknown.
Read the same source and ticket before acting again. Never replay a write or
terminal input automatically.

The board waits for the start of the owner's reply for a limited time:

| Request | Limit |
|---------|-------|
| Reads | 30 seconds |
| `pr-lookup`, `branch-lookup` | 45 seconds |
| Writes | 90 seconds |
| Attachment uploads | 2 minutes |

After the reply starts, the rest of it must arrive within 2 minutes.

#### Ticket transfers

Send JSON to `POST /api/transfers/{action}` on the dashboard. Use `primary` for
one of `source` and `destination`, and a configured `server-<id>` for the other.
A [transfer](remote.md#move-an-existing-ticket-between-machines) changes ownership.
The ticket `move` endpoint only changes status.

| Action | Request and result |
|--------|--------------------|
| `capabilities` | Send `source` and `destination`. Offer a move only for `enabled: true`. |
| `prepare` | For an Open workflow ticket with an interrupted run, send `source`, `destination`, `id` and the current `invocation_id`. The owner verifies that the run stopped before clearing the invocation. This writes the source ticket without moving or running it. Reload the ticket before previewing. |
| `preview` | Send `source`, `destination`, `id` and optional Claim `settings`. Review the destination `ticket`, `revision` and `review`. Repeat after changing settings. |
| `confirm` | Send the same fields, both reviewed values and a fresh UUID in `operation`. Save the operation ID before sending. |
| `status` | Send `source`, `destination`, `id` and the original `operation`. Use this after a lost response. |

A `pending` result is not proof of failure. Status can finish publication after
the source has withdrawn the ticket. If withdrawal never started, status cancels
the reservation and returns `409`. A `completed` move does not start a run.
Read the destination again before sending a separate run request.

#### Peer API

Only daemons use `/api/peer/v1/`. Each request, including a terminal upgrade,
requires `Authorization: Bearer <peer token>` and `X-Kontora-Board: <owner ID>`.
The owner echoes its ID in `X-Kontora-Board`. The client does not forward browser
cookies or follow redirects. An invalid token returns `401`, a wrong board ID
returns `403` and an unsupported version returns `404`.

The owner returns `403` if the transport is not allowed. By default, use HTTPS
or a loopback connection with a loopback `Host`. Plain HTTP from a Tailscale IP
requires [transport: tailnet-http](configuration.md#remote-servers) for the
authenticated client. The owner checks the connection address, not forwarded
client headers. Owners with native Pocket ID accept only loopback connections
with a loopback `Host`.

The peer API uses the relative paths above except for `GET tickets`.
`GET /api/peer/v1/cards/stream` sends the owner's primary cards as server-sent
events. The first event replaces the client's board:

```text
data: {"reset":true,"cards":[{"id":"abc"},{"id":"def"}]}
```

Real cards contain all card fields. Each later event lists only the differences:

```text
data: {"cards":[{"id":"abc"}],"removed":["def"],"tickets":{"abc":true,"def":false},"config":true}
```

- `cards` contains each new or changed card in full.
- `removed` lists the cards to delete.
- `tickets` lists the tickets that changed. `true` means the terminal is ready.
  Refresh open details even if the event contains no card for the ticket.
- `config: true` means the owner reloaded its settings.

After reconnecting, use the new first event. The owner keeps no history of
earlier events. It compresses this stream and other peer replies with gzip if
the client accepts it.

If the owner returns `404` for the stream, it runs an older version. Subscribe
to `GET /api/peer/v1/events` before reading `GET /api/peer/v1/cards`. The cards
endpoint returns an array of all primary cards. Read it again after reconnecting
and on each event. Events contain only `tickets` and `config`. Current owners
still support both endpoints for older clients.

#### Remote plugins

Operators use `/api/servers/{source}/plugins/` with the current board's
credentials. Daemons use `/api/peer/v1/plugins/` with [peer credentials](#peer-api).
The owner checks the authenticated client's [plugin access](configuration.md#remote-plugin-access)
on each request. The default is `off`. Upgrade both daemons before enabling access.

| Method | Path under either prefix | Minimum access |
|--------|--------------------------|----------------|
| `GET` | `catalog` or `catalog?ticket=ID` | `views` |
| `POST` | `view` | `views` |
| `GET` | `events` | `views` |
| `POST` | `run` | `commands` |
| `GET` | `requests/{id}?board=<board>` | `commands` |

Keep these identifiers separate:

- `{source}` selects a directly configured server, for example `server-studio`.
  The daemon sends `X-Kontora-Board: studio` to that owner.
- `board` is the opaque value from that owner's plugin catalog. Copy it into
  both POST bodies. For receipt lookup, URL-encode the original `board` as a
  required query parameter. Omit it on local `GET /api/plugins/requests/{id}`.
- `source` in both bodies must be `"primary"`. The ticket must belong to the
  owner. You cannot target a folder or another server through the owner.

The catalog includes `protocol: 1`, `operations`, `features`, `packages`
(`name`, `version`, `status`), `board`, `revision`, `views` and `commands`.
Offer commands only if `operations` includes `run` and `requests`.
With `commands` access, `?ticket=ID` also returns `target_revision`.
The owner excludes views with the `review_report` feature and every command
listed by those views, even if another view lists the same command.
The owner omits settings forms, grants, logs and raw errors. An incompatible
catalog disables plugins only for that server.

Use the [view body](#plugin-views) for `card_badge`, `ticket_panel`,
`ticket_tab` and `workflow_evidence` only. Batch badges by owner, up to 100
IDs per request. On catalog and view reads, only daemons send
`X-Kontora-View-Features`. The header lists optional features separated by
commas. Without the header, the owner uses only the baseline components.
To request extended controls, send `X-Kontora-View-Features: view_controls`
on both reads. Check `features` in the catalog and on the view descriptor
before using presets, choices, row actions or charts. The owner removes
unavailable controls and unused target bindings. With `views` access, the
owner removes all command controls.

Use the [ticket command body and receipt format](#plugin-commands) unchanged.
For a view command, keep the exact `target_revisions[ticket]` from that view.
The owner checks ticket scope and revisions before admission and again after
waiting for the plugin. On conflict, refresh the view and ask for confirmation
again. The owner limits execution to one minute. For `run`, the connecting
daemon waits up to 75 seconds and the browser waits up to 85 seconds.

Before sending, save the source, plugin board, ticket, command and `request_id`.
Do not save the arguments. If the reply is missing or invalid, look up the original
request on the same source. Never replay `run` automatically or try the local
route. The owner separates receipts and downstream writes by `remote_access.id`,
plugin board and authenticated client name. The response keeps the original `request_id`.

Lookup still works after plugin removal, but requires current `commands` access.
See [Check status](remote.md#recover-a-plugin-command) for browser recovery.

The connecting daemon subscribes to `GET /api/peer/v1/plugins/events`
separately from card events. Each `data` frame contains a [plugin change](#ticket-event-stream)
from the owner. The owner never forwards changes from another server.

On `GET /api/servers/{source}/plugins/catalog`, `connected` reports whether
the daemon had that subscription when it started the read. Card updates can
continue with `connected: false`. Disable commands until the stream reconnects
and you refresh the catalog and visible views.

### Secondary ticket sources

Use `/api/sources/{source}/` only for secondary folders. Supply the configured
source ID, never a filesystem path.

| Endpoint | Description |
|----------|-------------|
| `GET /api/ticket-sources` | Secondary folders and [servers](#remote-servers) with `id`, `path`, `name`, `available`, `error` and optional `instance_color`. Servers have an empty `path`. The list excludes the primary source. |
| `GET /api/sources/{source}/tickets` | Secondary tickets across all statuses. |
| `GET /api/sources/{source}/tickets/{id}` | Source-local detail, relations, revision, and capabilities. |
| `PUT /api/sources/{source}/tickets/{id}` | Existing editable fields, regardless of status. Rejects unknown or lifecycle fields. |
| `PUT /api/sources/{source}/tickets/{id}/edit` | Save [editor changes](#guarded-ticket-edits) in this source only. |
| `POST /api/sources/{source}/tickets/{id}/claim` | Claim into primary using `{"revision":"REVIEWED_REVISION"}` and optional `settings`. Returns primary detail without starting execution. |

The secondary list returns a JSON array of all tickets if you omit `archived`.
Use `?archived=exclude` to omit tickets with `status: archived`, or
`?archived=include` to return all tickets. Both options return
`{"tickets": [...], "archived_count": N}`, where `N` is the total number of
archived tickets in the source. If supplied, `archived` must appear once and be
`include` or `exclude`. Empty, unsupported, or repeated values return HTTP 400.

Source-qualified note, reaction, summary, dependency, link, parent, and child-order
routes use the same suffixes and request bodies as primary routes. Relationships
resolve only within that source. Lifecycle and artifact routes are refused; they do
not fall back to primary tickets with the same ID.

Secondary payloads add `source`, `revision`, `can_edit`, `can_control`, `can_claim`,
`refusal_reason`, and `claim_warnings`. Capabilities are advisory; each mutation
rechecks permissions and stored state. `can_control` is false for secondary tickets.
Unavailable sources refuse edits and Claim. Controlled boards remain browse-only.

Claim checks both boards under local locks and refuses revision changes, running
markers, unsafe files, destination collisions, and reserved primary identities.
For ordinary tickets, `settings` can include `pipeline`, `agent`, `path`, `branch`,
`base_branch`, `notify`, and `notify_channels`. Omit fields you want to keep. Set
`pipeline` to `none` or `""` for a single run without stages. Set `notify` to `[]`
to turn off notifications, or `notify_channels` to `[]` to use the default channels.
Claim validates edits against the destination daemon’s config and writes them only
to the destination file. It returns `run_preview` for edited, enrolled tickets.
See [Claim rules and coordination limits](tickets.md#claim-from-a-secondary-folder).
Imported history rows expose `imported: true`; activity lookup refuses those runs,
and cost/statistics enrichment excludes them without reusing their run indexes.

See [secondary ticket folders](configuration.md#secondary-ticket-folders) for
how Kontora resolves `name` and the [ticket event stream](#ticket-event-stream)
for updates.

Assistant message requests naming a secondary `source` are refused before agent
admission. Secondary-context assistant workflows are unsupported.

### Execution activity

Ticket list, detail, SSE and child payloads include the derived boolean
`execution_active`. Local CLI JSON projections expose it too. Clients use it for
running controls and live output, not for column placement or status filtering.
`status` remains the actual stored value, including a custom `running_status`.

Two tickets can report `status: "awaiting_data"` while only one is active.
The daemon recognizes custom activity from a matching frontmatter snapshot,
independently of the current configuration. Legacy `in_progress` remains active.
Passive epic rollups are not agent processes.

`execution_active` describes ticket lifecycle, not operating-system process
liveness. Pause clears activity before teardown necessarily finishes; existing
execution and ownership protections still apply. `can_edit` describes ownership
permission, not full lifecycle editability. Activity can change in an SSE update
without any change to `status`, including completion into the same custom column.

Active tickets remain listed after their status declaration disappears. Their
fallback column is display-only: `/move` still rejects undeclared destinations.
A move response contains the authoritative ticket, including activity; moving to
a custom status parks work and never launches a stage. The snapshot is not an
editable API field. Upgrade all CLI and daemon binaries sharing the ticket store
before enabling custom running statuses.

### Graph workflows

Author version 2 node/edge definitions in [YAML](configuration.md#workflow-graphs).
Execution is sequential; node array order is not execution order. Graph ticket
`stage` values are node IDs, not reusable stage template names or ordinal steps.
Ticket payloads expose `graph_definition` (entry, typed nodes and explicit edges)
and `graph_execution` (execution ID, revision, fingerprint, current node/template,
visit identity, loop usage, last result and selected edges). Detail includes the
transition trace. These are projections of daemon-owned `graph_state`, not
editable update fields. Do not derive ordinal progress from definition arrays.

`agent` is the effective agent for the current stage. When `agent_override` is true, use `saved_agent` to edit the ticket's stored override. An artifact node with `agent_source: node` or `agent_source: project` can run a different agent. The project setting is `artifact_agent`.

Ticket lists, detail responses, and `ticket_updated` events can include
`workflow_card_progress` with an `index`, a `total`, and a `done` flag for each
work node. For example, `{"index": 3, "total": 4, "done": [true, true, false, false]}`
means the run is at the fourth of four work nodes and skipped the third. The
index starts at zero.

Work nodes are the agents, checks, and actions reachable from entry, with at
least two in total. They are listed so that every edge points forward, except
an edge that returns to an earlier node and closes a loop. Where edges allow
more than one order, work nodes keep their declaration order. A node is done
when the saved trace of the current execution leaves it at least once, so a
retry or a loop can move the index back while later nodes stay done.

The field requires an active primary claim outside recovery, and the claimed
node must be a work node. Progress uses the definition at pickup, so a config
reload does not change it during the claim. If a new snapshot omits the field,
clients clear the previous position.

Graph history adds `workflow_execution_id`,
`node_visit_id`, `definition_fingerprint`, and agent `template` provenance.
A history row can include `outputs` from an accepted graph agent or plugin
action. An accepted plugin probe reports `outputs` on the wait transition in
`graph_execution.transitions[]`, not a new run. Pending or late probes and
manual releases do not publish outputs. The API returns single objects for
`commit` and `pull_request` and ordered lists of objects for the other kinds.
It omits unreported kinds and optional fields. `kontora view --json` exposes
the same data.

`ticket_updated` omits captures, output lists, transition outputs and the
outputs nested in wait inputs. It can include run `commit` and `pull_request`
summaries within a shared 32 KiB budget, newest first. Refetch
`GET /api/tickets/{id}` when `outputs_revision` changes or disappears, even if
the run count is unchanged.

| Key | Fields per object | Optional fields |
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

Example `history[].outputs`:

```json
{
  "commit": {
    "sha": "bd1234567890abcdef1234567890abcdef123456",
    "subject": "Record delivery references"
  },
  "artifacts": [
    {"name": "Test log", "path": "out/test.log", "media_type": "text/plain"},
    {"name": "Report", "url": "https://ci.example.org/reports/42"}
  ],
  "deployments": [{
    "environment": "staging",
    "sha": "bd1234567890abcdef1234567890abcdef123456",
    "url": "https://staging.example.org/deployments/42",
    "deployed_at": "2026-03-01T10:00:00Z"
  }]
}
```

Outputs are read-only references from that invocation. A deployment output is
neither a live status check nor a workflow receipt.

A reported path that `kontora result` copied is listed in `history[].captures`
with `id` (such as `artifacts-0`), `output`, `index`, `path`, `size`, `sha256`
and `media_type`. Other paths are references only and can stop working when
Kontora removes the worktree.

| Endpoint | Description |
|----------|-------------|
| `GET /api/tickets/{id}/runs/{invocation}/files/{capture}` | Download a captured file. Add `?view=1` to show a PNG, JPEG, GIF, WebP, MP4 or WebM file inline. |

The daemon serves a capture only if the ticket is on its primary board, a local
(not imported) successful history entry with the matching run key lists it, and
the bytes still match its size and SHA-256. Otherwise it returns `404`. The
bytes, not the reported media type, decide whether `?view=1` is inline; every
other file is `application/octet-stream` with `Content-Disposition:
attachment`. Responses carry `Content-Security-Policy: default-src 'none';
sandbox`, `Cache-Control: no-store` and `X-Kontora-SHA256`. The route needs the
web token. See the [result contract](cli.md#delivery-outputs)
for validation rules and upgrade and rollback instructions.

**Saved review evidence.** Ticket detail can include `history[].review` with `id`, `project`, `recorded_at`, optional observed `head` and optional `external` (`repository` and a string `review_id`). `markdown` and optional `images[]` are capture IDs, not paths. Use the file route above for each ID from the selected row:

| Run | `{invocation}` | Capture metadata |
|-----|----------------|------------------|
| Graph | `history[].invocation_id` | `history[].captures` |
| Legacy | `history[].review.id` | `history[].review.captures` |

Every review file read requires a local receipt matching the ticket and run. A deleted or replaced ticket, imported history, missing receipt or any missing or corrupt report file yields `404`. Don't substitute another run. Checks use [plugin views](#plugin-views) and commands, not a separate checks endpoint.

Wait-capable `graph_execution` also exposes `wait`, `wake`, `wake_count`, and
`continuation`. Detail includes `wait_history` and retained evidence from previous executions.
The wait includes its ID, kind, phase, absolute times, poll count, output,
`output_truncated`, `log_path`, continuation instructions, workspace identity, and any receipt.
For plugin waits, `graph_execution.wait.poll` is the effective interval in integer
nanoseconds. The API omits this field when the effective interval is zero. The
wait can also include `next_poll`, `probe_summary`, and `probe_error`.
`graph_execution.wait.inputs` can show the frozen `bindings`, `producer`,
`repository`, `commit` and `outputs`. Do not substitute the current checkout
or a newer run for that evidence when inspecting a wait.
An armed plugin wait that matches the active workflow can include `plugin_release` on the ticket if this daemon owns the wait.
Its `config_revision` matches `/api/config`, and `remaining_ms` measures time to the deadline on the daemon clock.
This projection is for CLI guidance. The daemon still checks release requests when it receives them.
`graph_definition.nodes[].poll` is the configured override as a duration string,
including `"0s"` for an explicit zero. The API omits the override when unset.
These nodes can also include `with`, with sensitive settings masked. These
fields are read-only projections, not accepted mutation fields.

Durable waits use `status: "paused"`, presented as Waiting from graph metadata.
They are distinct from `waiting_for_input`, which describes live agent questions.
Parking notifications remain status-based `paused` subscriptions; `waiting` is for Pi questions.
Same-status changes and every wake do not necessarily send notifications.

`POST /api/tickets/{id}/workflow-restart` accepts `{}`. It creates a new execution
at entry with fresh visit and loop counters. History, sidecar indexes and the
existing worktree stay intact. Restart invalidates old wait IDs and does not undo
prior effects. For retry and restart at entry, the daemon clears eligible
recovery records only after it confirms the previous work is no longer active.
If work is still active or termination is uncertain, the daemon returns
`409 Conflict` with the blocker. It does not start a replacement.

`GET /api/tickets/{id}/workflow-restart-preview?node=NODE` reads the current
definition and ticket without writing anything. The response is `no-store`:

```json
{"node":"fix-review","node_type":"agent","exits":[{"port":"complete","to":"review"},{"port":"failed","to":"stop"}],
 "first":"fix-review","first_type":"agent","status":"todo","execution_id":"OLD_EXECUTION","preview_token":"TOKEN"}
```

`exits` lists the node's configured edges. `first` names the first executable
node or wait. The response omits `first` if traversal reaches an end node first.
If `first` names an agent with `handoff: previous`, `warnings` explains why it
runs without a handoff: the new execution has no earlier node output.

`POST /api/tickets/{id}/workflow-restart-from` accepts
`{"node":"NODE","preview_token":"TOKEN"}` and returns the saved ticket before
pickup can move the cursor. Both fields are required and nonempty. The token
binds the preview to the config revision, the node and the saved ticket. The
daemon still checks whether the restart can proceed. If the config revision or
ticket changes, the POST returns `409 Conflict`. Request a new preview instead
of resending the token.

Both endpoints require a saved execution. A wait, continuation, probe, plugin
poll, claim or recovery record can still own that execution. If so, the endpoints
return `409 Conflict`. The same status applies to end nodes, conditions and
start nodes that can reach a condition without its required result. Unresolved
dependencies block a restart that would run an executable node.

If the new execution starts with a wait, the daemon arms it before saving. A
deployment wait requires an existing worktree. Older daemons answer `404` or
`405` for the selected-node routes instead of restarting at entry.

Ordinary graph retry repeats the same executable identity with a fresh physical
invocation, preserving execution ID, visit ID and loop counts. Retry at an `end`
node is refused. Use `set-stage` to select an executable node in the current
execution, or `workflow-restart` to start at entry with a fresh execution.
Plannotator refuses both diff review and annotation for graph tickets.

`POST /api/tickets/{id}/set-stage` takes an executable node ID in `stage`.
It preserves status, attempt, schedule, worktree, and run history. Only selecting
the current executable visit is a no-op. Any other selection creates a new visit
in the same execution, even if the graph visited that node before. The request
does not enqueue a run.

`POST /api/tickets/{id}/skip` uses `complete` for agents and `pass` for checks.
For actions and conditions, all ports must lead to the same node. Wait, loop,
and end nodes cannot be skipped. A direct executable destination becomes
`todo`. The daemon queues it if dependencies are ready, even with automatic
pickup off. A direct end applies its configured status without removing the
worktree. Both destinations clear `scheduled_at` and `last_error`. Other
routes return `409 Conflict`.

Both routes require stopped work. Pause an armed wait before changing nodes.
Pause disarms the wait. The override that changes the node retires the wait
without deleting its evidence. The daemon returns `409 Conflict` if work or a
wait transition is unresolved.
Ticket detail and `kontora view --json` show overrides under
`graph_execution.overrides` with `kind`, `from`, `to`, and `revision`. Overrides
do not appear as selected edges or new run history rows.

On a paused [command condition](configuration.md#command-conditions), retry
reruns the command without repeating the preceding agent or check. The daemon
checks any condition journal before retrying.

Command conditions preserve `last_result` and handoff evidence. A declared wait
release can lead to a command condition without replacing that evidence. The
evaluation adds no run history row. When evaluation itself takes the graph to
an `end`, it does not start a final summary. Its log is
`<logs_dir>/<id>/conditions/<node>.<evaluation_id>.log` on the daemon host.
In ticket detail, `graph_execution.transitions[].evaluation_id` matches
`<evaluation_id>` in the log filename. A paused evaluation that takes no edge
has no transition entry.

A detached `HEAD` can prevent the daemon from registering a deployment wait after
an agent stage completes. If registration fails, ticket detail shows `status: paused`,
the deployment node in `stage` and the cause in `last_error`. The completed run
and its outputs stay in `history`. The response omits `graph_execution.wait`, so
there is no required commit yet.

Restore the expected branch in the ticket's worktree, then send `POST /api/tickets/{id}/retry`.
The daemon verifies the checkout and registers the wait for its `HEAD` commit
without rerunning the agent. Neither offline retry nor `POST /api/tickets/{id}/move`
with `{"status":"todo"}` can register the wait.

On a pending wait, pause disarms automatic progress and retry re-arms the same wait.
Neither resets its absolute deadline. If a plugin wait's deadline expired without
a successful last probe, retry is refused; use `workflow-restart` after inspection.
Run, move, schedule, init and done cannot bypass a wait. Cancel invalidates wake
authority and stops the probe; restart invalidates old wait IDs.
Deletion and transfer require cancellation first. Upload strips resumable graph/wait authority.
Retry and restart cannot replace a probe unless the daemon confirms it stopped.
An elapsed deadline does not bypass that check. Ready continuations retain enqueue
intent across restarts and dependency blocking, even with `auto_pick_up: false`.

Statistics distinguish intentional graph visits from retries by execution and
visit provenance, not `run > 0`. First-pass denominators use graph visits;
legacy rows retain ticket/stage accounting. Unknown semantic outcomes are never
verified completions, and failed runs still contribute measured spend.
`run_outcome: "waiting"` contributes run totals, time and token spend, but not
success, failure, unverified counts or first-pass judgments. `continuation` distinguishes
an intentional wake from a failure retry. History can retain `verdict`, `next_step`,
`wait`, and `wake` evidence. Declared waits and probes do not create agent run rows.
Graph logs retain invocation identity, with fallback for older visit logs.

Upgrade all sharing clients and daemons before wait configuration, result v3, or graph-state v2.
Unchanged no-wait fingerprints, v1 state and v1/v2 result/recovery contracts remain compatible.
No endpoint promises exactly-once arbitrary shell effects or
containment of arbitrary detached processes. A missing terminal window is not
proof of termination.

### Durable wait releases

Releases require the daemon. Agent waits use invocation-bound result v3 through
`kontora wait` or Pi's `kontora_wait`, not an HTTP wait-submission endpoint.
See [result schema](cli.md#kontora-wait) and [wait configuration](configuration.md#durable-waits).

`POST /api/tickets/{id}/workflow-release` requires these five fields:

```json
{
  "execution_id": "EXECUTION_ID",
  "wait_id": "WAIT_ID",
  "revision": 7,
  "request_id": "approval-1",
  "reason": "Approved"
}
```

Read ticket detail first. Send the exact execution ID, wait ID, and numeric revision inspected.
A new release requires a pending, armed human or plugin wait. Omit `port` for a
human wait, which always takes `released`. For a new plugin release, send an
explicit outgoing `port` such as `"pass"` to the daemon listed in the ticket's
`claimed_by`. Expired deadlines, changed definitions, unresolved journals or
recovery prevent a new release. If the selected destination wait cannot start,
for example because a required checkout is missing, the daemon returns `409`.
It does not record a receipt or change the ticket.

An identical retry with the same ticket and request ID returns the stored
receipt. Reusing the request ID with a changed payload, including `port`,
returns `409`. A new stale request also returns `409`. Do not automatically
replace a stale revision with the newest one.

`POST /api/workflow-events/deployment` takes no ticket and requires all four fields:

```json
{
  "repository": "/srv/projects/app",
  "environment": "production",
  "commit": "0123456789abcdef0123456789abcdef01234567",
  "event_id": "deployment-1"
}
```

Replace the sample commit with the full lowercase commit ID actually deployed.
`repository` is a repository path on the daemon host; `commit` is 40 or 64 hexadecimal characters.
Refs, `HEAD`, tags and abbreviated hashes are invalid. An identical event-ID retry
returns the stored receipt; changed payloads under that ID return `409`.

At deployment-wait entry, Kontora freezes repository identity and the worktree HEAD commit.
A receipt matches the same repository, exact environment, and an equal/descendant deployed commit.
Git reads use `--no-lazy-fetch` and `--no-replace-objects`. Kontora does not fetch,
merge, deploy, or infer equivalence from cherry-picked content. Unsupported options,
missing objects and uncertain ancestry fail closed. Non-equal commits require complete, non-shallow history.
Historical receipts can satisfy waits created later, including several tickets.
They prove a deployment occurred, not the environment's current state after a rollback.

Both routes accept one flat JSON object, at most 64 KiB. Field names are case-sensitive.
Unknown, duplicate, null, missing or incorrectly typed fields and trailing JSON are rejected.
Success returns `200` with a receipt: `id`, `request_id`, `accepted_at`, and
applicable `reason`, `operator`, `repository`, `environment`, and `commit` fields.
Malformed input returns `400`; missing tickets return `404`; state/evidence conflicts return `409`.
An unavailable daemon release service returns `503`.

A receipt confirms durable acceptance, not that a ticket advanced. A deployment
receipt remains available even if a matching ticket's destination wait cannot
start. A failed deployment destination check saves no ticket application and does
not set `last_error`. If a saved application fails while its source is still
current, the daemon attempts to record the failure in the ticket's `last_error`
and retries after a delay.
Receipts and application journals live under `<tickets_dir>/.workflow-events/`, outside
logs and the reserved `.kontora` directory. They have no automatic expiry.
Wait state, invocation/finalization journals and `<logs_dir>/<ticket>/workflow-probe.json`
are also needed for recovery. Probe output uses `waits/<wait-id>/<poll-id>.log` in that log directory.
Do not discard recovery journals as ordinary disposable output.

Existing daemon authentication and access controls apply; there is no new approval identity model.
The server records `OperatorIdentity` when available. Clients cannot supply `operator`.
Shared-token or unauthenticated access must not be presented as verified named approval.
Wait probe commands must be trusted and safe to repeat. They run with the
daemon's permissions, without a sandbox.
Recovery covers daemon-process interruption, not exactly-once shell effects or host-power-loss durability.

### Activity previews and export

`GET /api/tickets/{id}/activity?stage=review&run=0&log_tail_bytes=262144`
returns structured activity when available. Otherwise, it returns a plaintext
suffix of at most 262,144 bytes. The suffix starts at a complete UTF-8 character.

`log_tail_bytes` is optional. Omitted or zero returns the full plaintext content.
The maximum is 1,048,576 bytes (1 MiB). Invalid, negative, empty, or over-limit
values return 400. The limit does not change structured tapes or event cursors.

For structured activity, add `limit=200` to request the last 200 events. The
response includes totals for the whole run. `offset` is the index of the first
returned event, or zero when omitted. If a page starts inside a command group,
`step_start` identifies the start of the step and `prior_reads` counts earlier
successful reads in the same group. Both default to zero.

To load an earlier page, keep `limit`, set `before` to the current `offset` and
send the previous `ETag` as `If-Match`. The page ends just before that index.
If the transcript changed, the server returns 412. Request a new snapshot
without `before` or `If-Match` rather than joining pages from different runs.
If no validator is available, increase `limit` to request a larger snapshot.
`limit` and `before` must be positive integers. Do not combine them with `after`.
For live polls, add the first loaded page's `offset` to the stable prefix length
of the events you hold. Omit `limit` and `before` for the poll.

Add `results=defer` to a ticket activity request to omit large tool results.
`deferred_results` lists their absolute event indexes. The server keeps small
results inline and returns all results if the snapshot has no validator.
For event `i`, repeat the request with `limit=1`, `before=i+1` and `If-Match`
set to the snapshot's `ETag`. Omit `results` and `after`. For example, use
`limit=1&before=43` for event 42. A 412 means the snapshot has changed.
Refresh the transcript before requesting the result again.

Plaintext responses include these metadata fields when their values are nonzero:

- `content_start`: byte offset of `content` within the full log.
- `content_size`: full log size in bytes.
- `content_truncated`: `true` when the response omits earlier bytes.

Treat omitted metadata fields as zero or `false`. A suffix can contain fewer
bytes than requested when the byte boundary splits a UTF-8 character.

Activity responses carry an `ETag` when the selected artifact can be validated.
An unchanged `If-None-Match` request returns 304. Validators distinguish runs,
sources, plaintext preview limits, live/stale state, and file replacements.
Structured pages and deferred results share the snapshot validator. Do not send
`If-None-Match` when requesting a different page or switching result formats.
Unchanged plaintext previews validate without reading the full log.
Full plaintext reads also fingerprint content for evidence capture.

A sidecar or live session takes priority over plaintext, even when the plaintext
file has not changed. A missing named stage never returns another stage's activity.
Imported runs have no local activity and return 404.

For live ticket tapes and Assistant activity, including idle threads, set
`after` to the stable prefix length of the tape you already hold. Stop before
the first tool event where `result_state`, `summary`, and `result` are all
absent or empty, unless its index appears in `deferred_results`. Add the page's
`offset` when starting from a partial tape. The server can reduce `after` to its own stable prefix length.
Send the last `ETag` for that tape as `If-None-Match`. If the supplied validator
does not identify the current tape revision, the server sends the full tape.
A changed `ETag` within the same revision can still return a suffix. For live
Pi sessions, the server can send the full tape if it cannot verify that the
session still starts with the same records. Without `If-None-Match`, the server
cannot detect a revision mismatch and uses `after` as usual. To force a full
tape, omit `If-None-Match` and set `after=0`.

Replace the tape from the returned `offset` onward, treating an omitted offset
as zero. A 304 leaves the tape unchanged. Completed ticket runs ignore `after`
and can return plaintext if no sidecar exists.

Tool events can include `input`, the recorded Read, Write, or Edit path or Bash
command. `input_truncated` marks a capture clipped at the 4 KiB input limit.
A matched Pi result has a `result_state` even without text: `ok` for
`isError: false`, `error` for `isError: true`, and `unknown` when `isError` is
absent, null, or not a JSON boolean. Unmatched calls omit the state. On older
tapes, result text alone does not verify success. The existing `arg`, `summary`,
`result`, `truncated`, and `is_error` fields still apply.

`GET /api/tickets/{id}/logs` returns uncapped raw output as `{"content":"…"}`.
For an exact export, pass both `stage` and `run`. `run` is the zero-based
occurrence of that stage (including `run=0`), not a stored attempt number.
The response includes `stage` and `run` alongside `content`. A response that
omits either field does not confirm the requested occurrence.
A registered live occurrence uses its capture. A recorded occurrence uses its
retained capture or its invocation-specific graph log. The server does not use
Activity tapes or shared stage or graph visit logs for exact export. Invalid
values or duplicate selectors return 400. Imported occurrences and occurrences
without a retained capture return 404, even if Activity shows a preview.

To export the latest evaluation log for a command condition, pass its node ID
as `stage` and omit `run`. With or without `stage_only=true`, the server returns
200 if the log exists and 404 if it is missing. The server does not fall back
to other logs or ticket history.

For other log requests that omit both `run` and `stage_only`, the server uses
CLI selection. If `stage` resolves to a graph log, a missing file returns 404.
Otherwise, the server tries the named stage, then the newest ticket log by
modification time, then ticket history. The newest log can belong to another
stage. If none exists, `content` says `no logs found`.
Pass `stage` and `run` for an exact export instead of using a truncated
Activity preview.

To export the latest log for a named stage only, pass `stage` and
`stage_only=true` and omit `run`. This log may contain output from a different
run of the named stage. If the stage has no log, the server returns 404. It does
not return another stage's log or ticket history.

The daemon reuses parsed live session files across response-only changes.
The cache retains at most 32 entries and 32 MiB of accounted content. Oversized
tapes bypass the cache. These limits do not bound process heap or change parser
capture limits. Each response receives detached events, timestamps, usage, and
`Partial` slices before cursor slicing.

### Stage changes

`skip` and `set-stage` return 409 while execution or Plannotator review owns the ticket.
Pause first, wait for termination, and close the review. A `paused` response alone does not confirm teardown finished.

Both commands support legacy lists and graphs. For graphs, see the
[graph routing and selection rules](#graph-workflows).

For legacy lists, `skip` queues the next stage or marks the ticket done at the
final stage without recording a successful run. `set-stage` leaves status and
attempt unchanged and does not retry. An existing `todo` ticket remains eligible
for pickup.

A successful `retry` response does not mean work has started. The daemon can
queue a run, register a deployment wait or re-arm an eligible wait. It checks
for previous work before preparing a replacement workspace. If termination is uncertain, the daemon
reports the blocker and keeps its execution reservations.

### Epics

`POST /api/tickets` with `kind: "epic"` creates a passive epic in `open`.
Creation never starts an agent. A passive epic can store agent and branch settings,
but has no pipeline, worktree or run history. Their status summarizes children, and their brief stays
editable in every status. Epics cannot nest.

`POST /api/tickets/{id}/run` explicitly activates a passive epic. To activate it
through `POST /api/tickets/{id}/init`, supply the daemon-host path and explicit
`todo` status, for example `{"path":"/srv/projects/myrepo","status":"todo"}`.
Omit pipeline and stage.
Activation writes `epic_execution: "agent"`, resolves the supervisor agent and
queues the epic. The epic and every child must use the same Git repository.
Linked worktrees and symlink paths to that repository are allowed. Passive epics
can group different repositories until activation. Draft edits never activate them.

Ticket payloads include `kind`, `epic_execution`, `branch` and `base_branch`.
`epic_execution: "agent"` distinguishes an activated epic from passive grouping.
`child_order` is the stored display order. Detail payloads also include the
derived `children` array; membership comes from each child's `parent`.
The CLI's `ls --json` exposes the execution and Git fields and `child_order` too.

`TicketInfo.epic_child` is a derived boolean on list, detail and event payloads.
It is true for an ordinary ticket whose parent is an epic in the daemon's current
index, regardless of passive or agent execution. It is an ephemeral preview
snapshot, never stored frontmatter or authoritative default resolution.
Creation and initialization resolve actual membership themselves.

The supervisor runs standalone, without a pipeline, in the epic's own branch and worktree.
The epic's project must set `epic_child_pipeline`. Activation and the epic's Run
and Retry paths retarget `open` or `todo` children with no recorded run activity
or pending annotation. Kontora resets initialized children to the pipeline entry
stage and clears the stage on uninitialized children. Other children keep their
pipelines. Local Move and Plannotator rework do not retarget children.
Children keep their own branches, worktrees and commits. Pause stops only the
supervisor; running children continue. Agent epics use ordinary edit restrictions while
running or terminal. A complete supervisor result with clean execution, confirmed
termination, and successful final validation parks the epic in `human_review`,
never directly in `done`. Kontora requires a nonempty child set, with every child
`done`, legacy `closed` or `human_review`. Cancelled and archived children do not
pass. This does not prove integration, verification claims or human acceptance.
Plannotator reviews the combined epic diff; feedback starts supervisor rework.
The epic records supervisor history, summaries, logs, activity and sessions.

Supervisors use `max_concurrent_epic_supervisors`, default `4`, separately from
worker capacity. This permits four additional agent processes. Dependencies
control scheduling, not the commits present in a child's Git base. Local delivery
is limited to an activated supervisor and its actual children, after verification
of ticket fields, the current ticket's branch, non-detached HEAD, and invocation
worktree. Narrower user, ticket, and stage instructions win; annotation runs get
no implementation authority. A run may commit on its own verified branch and
rebase only that branch onto its base (default branch if unset). A supervisor may
merge child branches into its own branch, not rebase children; a child may merge
the epic's branch or its own base into its own branch. Never write on `main`,
`master`, or the default branch, modify a running child's worktree, discard
unrelated work, or rewrite remote/default-branch or published/shared history.
Declared dependencies and project/ticket-pinned tools may be set up in worktrees
or temporary directories (including package-manager caches). Global installation,
real-account/device access, and service exposure require approval.

The supervisor runs in turns. A turn that waits ends with a `yield` result; the
epic parks (`paused`, no `last_error`) without holding a supervisor slot, and the
ticket's `supervisor` object explains the wait. Kontora queues the next turn when
the operator answers the open question or a watched child reaches an outcome
(paused, `human_review`, `done`, `cancelled`, `archived`, moved out of the epic,
or dependencies ready). A start or stage advance does not wake it.
Supervisors and children try permitted fixes and continue independent work. Do
not waive required checks or replace required device evidence with emulation.
Submit `blocked` only when these steps cannot resolve the obstacle. Outside the
configured pipeline policy, only an operator or supervisor can retry a child.
A supervisor may retry a stopped, failed child run once through
`kontora supervisor retry`. Durable waits and recovery restrictions still apply.
Pause disarms a parked or queued turn. A reply sent after Pause is saved and
starts nothing until Resume.

Only a recorded `pull_request` publication decision permits the supervisor to
push the epic branch and open one PR at the approved destination, through
`kontora supervisor publish`. Kontora checks child completion, the remote URL and
the head before it pushes. Children skip prohibited publication and continue
permitted work. A decision does not cover merging, deployment, unrelated
publication, or another destination. Read-only lookups remain allowed. Kontora
enforces the destination and completion checks only inside `kontora supervisor
publish`. The other authority limits are agent instructions, not an OS security
boundary: the supervisor can still run `git` and `gh`, edit its own epic file, and
call this API when no web token is configured or `web.trust_loopback` is set.

#### Supervisor fields

Ticket responses for an activated epic carry `supervisor`:

| Field | Meaning |
|---|---|
| `branch` | The epic branch, existing or the one the first run creates. A `pull_request` decision must name it as `head`. |
| `waiting` | `reply` (an open question) or `children` while a turn is parked. Absent otherwise. |
| `disarmed` | Pause applied to the parked turn. Replies are saved but start nothing until Resume. |
| `ready` | Why the next turn is queued, such as `operator replied`. |
| `question` | The open question: `id`, `revision`, `text`, `recommendation`, `asked_at`. |
| `decisions` | Saved answers: `question_id`, `revision`, `question`, `answer`, `operator`, `answered_at`, `delivered`. |
| `watching` | Watched children with the state seen when the turn parked. |
| `publication` | The publication decision, with `pull_request` and `pushed` after publication. |
| `turns`, `summary`, `handoff`, `retries`, `takeovers`, `verified` | Turn count, the last turn's result, children retried or taken over, and the verified head. |

#### POST /api/tickets/{id}/supervisor/reply

Answers the open question. Body: `{"question_id", "revision", "answer", "request_id"}`.
`answer` is at most 16 KiB. The response is `{"question_id", "revision", "answer",
"answered_at", "duplicate", "queued"}`. `queued` is true when the reply started a
turn; it is false while Pause holds the epic or an earlier turn may still run.
The same answer to the same question returns `duplicate: true` and saves nothing.
A different answer to an answered question, or an answer to a question that is no
longer open, returns 409.

#### POST /api/tickets/{id}/supervisor/publication

Records the delivery decision. Body: `{"decision": "local", "request_id"}`, or
`{"decision": "pull_request", "remote", "repository", "head", "base", "request_id"}`
with `repository` as `owner/name` and `head` equal to `supervisor.branch`. The
response is the saved decision, with `remote_url` set to the remote's URL at that
time; a remote that does not exist is refused. Publish refuses once the remote
URL differs. The decision does not start a turn. A new decision for the same
destination keeps the recorded pull request URL. Kontora opens the pull request
for `owner/name` on the host that `gh` uses by default.

Supervisor tools use `POST /api/supervisor-tool` with a per-turn `ksup_` credential
that Kontora issues to the running turn. That credential is refused on every
other route, and the operator token is refused on this one.

Record local environment limitations once and use approved CI when it covers the
missing checks. An operator's verification deferral permits intermediate stages
to complete without bypassing review, fix, or commit stages. Record each missing
check, its execution location, and the exact commit or tree it verifies. Missing
verification remains unverified; a draft pull request is not acceptance.
Supervisor prompts prohibit changing, clearing or replacing child pipelines and
editing pipeline definitions, stage definitions or project pipeline defaults.
Supervisors must omit pipeline overrides when creating children. They must not bypass the
workflow through `init`, stage skipping, direct file edits or pause/retry sequences.
They must not substitute another pipeline. These are prompt instructions, not
runtime enforcement or restrictions on ordinary operator APIs.
A default pipeline does not authorize commits or publication.
See [Epics](tickets.md#epics) for integration rules and safety limits.

Upgrade every daemon and client sharing the ticket directory before activation.
Older versions treat all epics as passive and can overwrite supervisor status.
Do not run mixed versions against activated epics.

### Supervised outcomes and recovery

Activated epic supervisor turns require an invocation-bound version 4 result
(`yield`, `complete` or `blocked`). Their actual children, including child rework,
require invocation-bound results. This is not an additional
HTTP lifecycle endpoint: agents use Pi's `kontora_result` or `kontora result`
with daemon-bound execution context. See [schema, environment, and CLI transport](cli.md#supervised-results).
Non-graph unrelated tickets and passive-epic children, annotations, and
assistant-only runs retain their existing result requirements. Graph agent nodes
use version 2 results, or version 3 with `wake`. A report is optional with
`completion: exit_code`. Completing a stage is not whole-ticket
completion or human acceptance.

Only supervised list steps and graph agents can submit a failure such as
`{"outcome":"failed","summary":"The migration still fails on an empty database."}`.
After runner checks pass, Kontora applies `on_failure` or follows the `failed`
edge. Without that edge, the graph pauses at the same visit. History records
`run_outcome: failed`, the summary in `outcome_reason` and the actual `exit_code`,
even `0`. The report counts as a stage failure, not a provider error.
A report alone does not prove that the runner stopped after a restart.

After runner checks pass, a graph agent's `blocked` result follows its
configured `blocked` edge or pauses the same visit if there is no edge. A
`blocked` history row does not by itself mean the ticket paused. In a non-graph
supervised run, a `blocked` result pauses the stage. A clean exit with a missing
or invalid required report also pauses it. These pauses preserve the worktree
and retry count. Complete reports do not override execution or provider
failures, hooks, or child validation.

An eligible [Pi output limit](configuration.md#pi-output-limits) or
[Claude dropped stream](configuration.md#claude-dropped-streams)
applies the list step's `on_failure` policy or follows the graph agent's
`failed` edge. This applies to live pipeline agents, including supervised
children. A graph with no `failed` edge pauses on the same visit. A retry
reuses the worktree. Kontora does not promise to resume the conversation.
The Pi output-limit rule does not apply to standalone runs, annotations,
supervisor turns, automations or nonzero exits. Other provider errors still pause.

History exposes optional `run_outcome`, `outcome_reason`, and `invocation_id`
separately from `exit_code` (runner exit status, or `-1` when recovery could not
observe it). Both failures record `run_outcome: failed` and the original exit
code. If Pi reached the output limit without text or a tool call, `exit_code`
is `0` and `outcome_reason` mentions the output limit. Stage metrics count
a failure. If the policy pauses the ticket or parks it for review, `last_error`
keeps the provider reason alongside any graph routing reason.

Outcomes are final after hooks and child checks.
Rows without semantic outcomes are legacy, unverified task outcomes; exit zero
or old prose must not be reinterpreted as verified completion. The same distinction
applies to summaries, statistics, and metrics. Standalone supervised runs with
real history are not also counted as synthetic legacy runs.

Recovery reconciles invocation metadata, reports, and finalization before
replacement. It confirms termination first; uncertainty retains reservations and
prevents branch reuse. Recovery cannot advance a graph from a result report
alone or infer eligibility for either provider failure. A marker precedes hooks, and the
daemon saves a replayable transition after hooks and child checks. Replay uses
invocation identity to avoid duplicate history. It does not rerun hooks or
spend another retry or loop repeat. Unknown hook effects pause for
inspection. Atomic ticket replacement must succeed before metadata is retired.
Foreign ownership and operator lifecycle changes take precedence. See
[recovery rules](configuration.md#supervised-recovery) for all interrupted states.
This covers daemon-process recovery, not exactly-once shell effects, exactly-once
telemetry across restart, or host-power-loss durability. Upgrade CLI and daemon
together; do not restart live epics or migrate ticket state as part of rollout.

### Companion

The companion endpoints use the same authentication as the other web endpoints.
`GET /api/assistant/companion` returns a snapshot with:

- `enabled`, `name`, `ai_available` and a configuration `hint` when needed;
- `health` and an `error` when storage is degraded;
- `revision`, the snapshot revision, and `caught_up`, the saved checkpoint;
- `observed_at`, the last observation time;
- `items`, the current attention and retained inactive records, including read
  state and item revisions.

The inbox and read state are shared across devices, not isolated per person.
The snapshot remains available without a configured model agent. Only requested
AI actions need `assistant.agent`.

`PATCH /api/assistant/companion` requires `{"revision": 12}`, using the snapshot
revision the user explicitly caught up to.
`PATCH /api/assistant/companion/items/{id}` requires `{"revision": 7, "read": true}`
or `read: false`, using that item's revision. Both return the updated snapshot.
If an item revision is stale, refetch before retrying. Neither operation changes a
ticket, answers a question or completes a review. Storage failures refuse
updates that cannot be saved; task execution and notifications continue.

`POST /api/assistant/companion/messages` accepts:

```json
{
  "kind": "investigation",
  "text": "Why is this ticket paused?",
  "ticket_ids": ["kon-example"]
}
```

`kind` must be `briefing`, `investigation` or `followup`.
`text` must be non-blank and at most 32 KiB (32,768 UTF-8 bytes).
`ticket_ids` accepts at most five tickets. An investigation requires at least one; other request kinds can omit it. Optional `thread_id`
continues a companion-purpose thread; omitting it creates one. An accepted
request returns 202 with the thread, including its ID. Use the existing thread,
activity, stream, Stop and delete endpoints for the conversation.

Kontora builds evidence server-side and saves it before starting the model.
Each request has a 32 KiB evidence limit. Capture metadata includes times,
source revisions, observation windows, omissions and an outdated marker when
sources change. Metadata remains available during streaming and after reopening
the chat. Historical explanations do not change current attention.

Companion threads have immutable `purpose: "companion"`. The ordinary message
route rejects them, so clients cannot bypass evidence capture. Companion turns
deny every tool call and autonomy escalation. They cannot mutate tickets,
execute approvals or send outbound messages. Enforcement uses runtime hooks
with a trusted configured agent, not an OS sandbox.

After successful persistence, `GET /api/events` sends a payload-free
`companion_updated` invalidation. Clients must refetch the snapshot on connection,
reconnection, focus and a periodic fallback. The event stream is not an inbox
history. Startup, observation, reload and reconnection never start model turns.

The store retains all active items plus at most 500 inactive records, each no
older than 30 days. Degraded health means the store cannot provide normal
persistence guarantees. Disabling the companion on reload retains data and
blocks new requests; an already-running requested turn remains stoppable.
Polling can miss short-lived transitions, and offline events are not a complete
history. A disappeared question is not proof that someone answered it.
See [companion configuration](configuration.md#companion-inbox-and-requested-explanations).

### Cost estimates

`GET /api/tickets/{id}/cost` returns the known ticket subtotal and its coverage:

```json
{
  "id": "kon-example",
  "cost_usd": "0.012345",
  "priced_runs": 2,
  "tracked_runs": 3,
  "stages": [
    {"name": "implement", "cost_usd": "0.012345", "priced_runs": 2, "tracked_runs": 3}
  ],
  "runs": [
    {
      "history_index": 0,
      "stage": "implement",
      "run": 0,
      "model": "openai-codex/gpt-5.6-sol",
      "model_source": "sidecar",
      "sidecar_model": "openai-codex/gpt-5.6-sol",
      "history_model": "openai/gpt-5.6-sol",
      "resolved_model": "openai/gpt-5.6-sol",
      "cost_usd": "0.012345"
    },
    {"history_index": 1, "stage": "implement", "run": 1, "cost_usd": null}
  ]
}
```

Every `cost_usd` is a decimal US-dollar string or `null`. A measured free run
returns `"0.000000"`. An unpriced run returns `null`. A ticket or stage with
partial coverage returns its known subtotal and reports fewer `priced_runs`
than `tracked_runs`. Its subtotal is `null` only when none of its runs can be
priced. `sidecar_model` and `history_model` preserve the source values when
present; `model` is the value chosen for resolution. An unknown ticket returns
404.

Run sidecars are matched by their position among all rows for a stage. This also
covers old History rows and annotation rows whose stored `run` field does not
identify the sidecar. `history_index` addresses the row in the ticket's History
array. It is `null` for the synthetic `default` run of an ended standalone
ticket, which has a sidecar but no History row.

Kontora calculates estimates from fresh input, output, cache-read, and
cache-write tokens. It uses the sidecar model first and the History model as a
fallback. Kontora leaves a run unpriced if:

- usage is missing or partial;
- the stage name is empty, `.`, `..`, or contains `/` or `\`;
- the model is unknown;
- a token count is negative; or
- a used token category has no rate.

The bundled catalog is a snapshot of OpenRouter's [Models
API](https://openrouter.ai/docs/api/api-reference/models/list-all-models-and-their-properties).
Model pricing data is provided by [OpenRouter](https://openrouter.ai/). The
snapshot uses standard top-provider text-token rates and ignores conditional
long-context, time-window, request, tool, and media prices. Kontora applies the
snapshot in the current binary to old runs, so an estimate can change after an
upgrade and is not a bill.

The estimate excludes calls that do not write complete activity sidecars. This
includes final-summary runs, the Plannotator subprocess, and nested Pi tool
calls. If a sidecar records a model change, Kontora prices the entire run at the
final recorded model because the sidecar stores one run total, not totals per
model.

Maintainers can refresh the committed offline snapshot with:

```bash
make model-prices
```

The command fetches the OpenRouter Models API, validates and sorts the retained
records, then replaces `internal/pricing/catalog.json` atomically. Builds and
tests never fetch the catalog.

### Chat history

For Assistant and bot chat activity, `limit=200` requests the last 200 transcript
events. Messages and bot run cards remain available separately in the response.
`offset` identifies the first returned event. If any earlier event has a timestamp,
`prior_time` gives the latest such timestamp for ordering messages and run cards.
Increase `limit` without `If-None-Match` to replace the window with more history.
`limit` requires `after=0` or no `after`. Without either parameter, the server
returns the full transcript.

Use `limit=0` for `running` and the pending approval, if any. Keep the validator
for this status request separate from the transcript validator.

### The message being written

`GET /api/assistant/threads/{id}/activity` normally includes three fields for the message
the agent is writing before its session file records it: `partial`, the text so
far; `partial_gen`, bumped when a new block starts, so a reader replaces rather
than appends; and `partial_tool`, the tool call whose arguments are still being
generated. Generation numbers restart for each turn and do not identify a turn.
The daemon removes `partial` only when the current turn's transcript suffix
contains the text. The same response includes the recorded text. An identical
reply from an earlier turn does not remove the current partial. If the daemon
cannot establish the transcript boundary or source, it keeps the partial.
A turn that ends without recording its message keeps `partial` alongside
`running: false`. Partial text and turn identity stay in daemon memory.

Activity reads return 503 with `Retry-After: 1` when transcript discovery is
inaccessible or ambiguous, a read fails, or the sampled turn changes during I/O.
A turn that is still preparing its metadata also returns 503. These responses
carry no activity validator and must not replace the last usable transcript.
Missing history returns an empty tape only for an established new or pre-session
thread. Missing history after a usable transcript is unavailable, not empty.
An unknown thread still returns 404.

Clients must retain the transcript, cursor, and validator during temporary read
failures. A successful 200 or 304 clears read-recovery state. The browser makes
at most four automatic read retries before offering manual Retry. Authentication
failures, deletion, and requests for a retired selection do not enter that loop.

`GET /api/assistant/threads/{id}/stream` pushes the same text at roughly ten
frames a second, so a reader sees it as typing rather than in 1.5s steps. It is
an enhancement over the poll: a client that cannot open it still renders growing
`partial` text from successive polls.

```
event: reset   data: {"gen":3,"text":"<everything so far>","tool":""}
event: delta   data: {"gen":3,"text":"<suffix since the last frame>"}
event: tool    data: {"gen":3,"name":"Bash"}
event: end     data: {}     # the block stopped growing; the text stays
event: done    data: {}     # the turn is over and the server is closing
: keepalive                 # after 20s of silence
```

A `reset` arrives on connect and again whenever `gen` changes; a client ignores
a `delta` whose `gen` it does not hold. The connection answers 204, rather than
opening, when nothing is running and nothing was typed: `EventSource` does not
retry a 204, so a stale pane stops asking. Like `GET /api/events`, the response
is never gzipped.

Clients must serialize activity reads with the stream because stream events do
not carry turn identity. Before each read, apply accepted frames, invalidate the
old stream callbacks, and close the connection. Keep streaming closed through
response decoding and any coalesced reads. On a successful read, adopt the current
snapshot before reconnecting. After a retryable failure, retain the last usable
state; the failure alone does not prevent reconnection. Reconnect only if the
current thread still needs partial updates; an empty settled snapshot must not
replay earlier text. Token updates pause during reads.

For ordinary tickets, `POST /api/tickets` and `POST /api/tickets/{id}/init` resolve
`pipeline` in this order:

1. An explicit request value, including `none` for standalone execution.
2. A stored nonempty pipeline, on initialization only.
3. The matching project's `epic_child_pipeline`, when the resolved parent is an actual epic.
4. The matching project's `pipeline`.
5. The global `default_pipeline`.
6. Standalone execution.

Project matching uses the final request-overridden `path`. Passive and agent epics
both qualify as parents; missing or ordinary-ticket parents do not. Epics themselves
never receive a pipeline. See [projects](configuration.md#projects) for lexical path matching.

An omitted or blank `agent` preserves the stored agent during initialization, then
uses the project agent default. Pipeline and agent selection are independent:
`"pipeline":"none"` does not skip agent resolution. The literal `none` clears the
selected field and skips its defaults for this request. Kontora stores a blank,
not durable opt-out provenance. A later initialization can fill it unless the
caller sends `none` again.

Browser inheritance omits `pipeline`; explicit standalone sends `"pipeline":"none"`.
A named choice sends the configured name, even when it equals the inherited preview.
Browser choice tokens such as `pipeline:NAME` are not API pipeline names.
The backend resolves current defaults rather than trusting a preview snapshot.

`PUT /api/tickets/{id}` treats `none` as "clear this field" and applies no defaults.

Existing assignments are not migrated when config or membership changes. Changing
`path` in ticket details preserves the stored pipeline; retarget it explicitly.

Plannotator refuses annotation and diff review for graph tickets with HTTP 409.

Both Plannotator endpoints return 202 when they accept a session. They report the
outcome as a `plannotator_finished` event on `GET /api/events`. They return 404
for an unknown ticket and 500 if the `plannotator` binary is not installed. They
also return 409 if the ticket's status does not allow the requested action or
if a Plannotator session is already open for the ticket. `GET /api/tickets` and
`GET /api/tickets/{id}` include `can_annotate`, which follows the same eligibility
rules as the annotation endpoint.

## Live agent questions

`GET /api/tickets`, `GET /api/tickets/{id}` and `ticket_updated` events include
these fields while the daemon knows of a live question:

| Field | Meaning |
|-------|---------|
| `launch_delay` | On a `todo` ticket detail, the daemon's current disk space warning, if any. This does not change the ticket's dependencies or stored error. |
| `waiting_for_input` | `true` while the agent is waiting for an answer. |
| `waiting_since` | RFC 3339 time the agent started waiting, or when the daemon first observed the wait if the reported time was missing or invalid. |
| `waiting_tool` | The name of the tool that asked the question. |
| `waiting_question` | The question text, when available. |

The daemon keeps this state in memory. Ticket files do not store it. Empty
fields are omitted. A [durable workflow wait](#durable-wait-releases) does not
set `waiting_for_input`.

## Ticket detail views

`GET /api/tickets/{id}` and `GET /api/ticket/{id}` return full primary ticket details by default. Use the second path for a ticket named `archived`. Both accept an optional `view`:

- `compact` omits `body` when the response includes both `description` and `description_tail`. Concatenate these fields in order without changing whitespace to recover the exact body.
- `overview` requests the summary without the document. The ticket must be a non-running `human_review` or `done` ticket with a summary and at least one history entry. Epics and other ineligible tickets get the compact view instead.

When `document_deferred` is true, the response omits `body`, `description`, `description_tail` and `notes`. `note_count` counts top-level notes, not replies. Read `?view=compact` before displaying or editing the document. Do not treat omitted fields as empty strings or empty lists.

Both views retain the full run history in its original order, permissions and `body_hash`. The same eligibility checks apply to `review_revision` as for full details. An unknown view returns 400.

## Ticket event stream

`GET /api/events` reports changes over SSE. It is not an initial snapshot or a durable
change log. `ticket_updated` carries the changed ticket's projection;
`ticket_deleted` removes that ticket. Both folders and servers use
`secondary_ticket_updated` and `secondary_ticket_deleted`. Key these events by
`(source, id)`. An unchanged folder observation emits no ticket updates.
When a source's `name`, `available` or `error` changes, the daemon emits
`ticket_sources_changed`. Refresh `GET /api/ticket-sources` on this event.
`server_config_reloaded` names the `source` whose settings changed or whose
connection reopened. Discard its cached settings and previews.
When a server connects or more than 32 of its cards change at once, the daemon
sends one `ticket_sources_changed` and one `server_config_reloaded` instead of
one event for each card. Read the board and any open details again. Match
`terminal_ready` by `(source, id)` before reconnecting a viewer.
`activity_updated` sends only `{"id":"..."}` when the daemon detects a change
in a running ticket's output. Refresh the visible Activity page for that primary
ticket. The event is a hint. Keep polling while the run is live because the
agent can change output between samples or while the stream is disconnected.
`config_reloaded` signals a new config snapshot. Refresh `GET /api/config` and
`GET /api/plugins/catalog`.

Live and replayed `plugins_updated` events use the same data:

- `{"kind":"state","plugin":"forge"}` means the daemon replaced the state file
  for the configured instance `forge`. Refresh only that instance's views.
  Match the whole key, so `forge-extra` keeps its views and drafts. The event
  contains no state keys, values, credentials or command arguments. It can
  arrive even if the caller did not receive a successful write response.
- `{}` signals a catalog refresh, including a failed reload. For this or any
  missing or unrecognized scope, refresh that owner's catalog and views.
  Read `GET /api/plugins` for runtime status. Older clients can refresh
  everything on either event.

Use the connection to identify the owner. Never route a request by a field in
the event. Pass the owner and change to `pluginRefresh(owner, change)` in the
web client or `refreshPlugins(owner, change)` in the TUI. The local adapters
use `primary`. Go clients read `TicketEvent.PluginChange` (`pluginwire.PluginChange`),
not `TicketEvent.Ticket`. When combining events, keep every changed instance.

For [remote plugins](#remote-plugins), the connecting daemon adds `source`
from the configured connection. For example, `server_plugins_updated` can contain
`{"source":"server-studio","change":{"kind":"state","plugin":"forge"}}`.
Refresh only Studio's `forge` views. An empty `change` refreshes Studio's
catalog and views. `server_plugins_disconnected` and `server_plugins_connected`
use the same envelope with `change: {}`. For server ticket edits and deletions,
use `(source, id)` from the secondary ticket events even if the catalog did not
change. Folder events do not affect plugin views.

If a changed server ticket had no card before or after the change, the daemon
sends `server_ticket_invalidated` with only `source` and `id`. For example,
a passive epic can have an open panel without a card. Refresh the matching
detail and plugin views without adding a card.

Ticket update events omit `body`, `description`, and `description_tail`.
Fetch `GET /api/tickets/{id}` for primary detail, `GET /api/sources/{source}/tickets/{id}`
for folders or `GET /api/servers/{source}/tickets/{id}` for servers.
Do not replace a loaded document with an event. An omitted body field does not
mean the description was cleared.

By default each subscriber has a 64-event queue. Overflow disconnects that
subscriber. After connecting or reconnecting, refetch the open lists and detail.
Do not overwrite newer events with an older snapshot.

To overlap a read with subscription, get a cursor first. `GET /api/events?cursor=1`
returns `{"cursor":"..."}`. `GET /api/config` also returns a cursor in the
`X-Kontora-Event-Cursor` header, captured before reading the configuration.
Connect to `GET /api/events?after=<cursor>` to replay intervening events and
then receive live events. The `Last-Event-ID` header takes precedence over
`after`. Treat both IDs as opaque. With `startup=1`, a `caught_up` event marks
the end of the initial replay. Repeat any read that overlapped a relevant event.

The daemon keeps at most 64 encoded events and 1 MiB of replay data in memory.
If the cursor expires, the daemon restarts or the reader falls behind, the
stream sends `reset` and closes. Discard speculative results and start over
with a fresh snapshot. Replay cannot replace an audit log.

Relations ride both ticket payloads as arrays of `{id, title, status}`. `GET /api/tickets` carries the id alone; `GET /api/tickets/{id}` and the SSE ticket updates also carry the title and status of every ticket the daemon still has on disk, and add the two derived reverse edges: `blocks`, the tickets whose `deps` name this one, and `children`, the tickets whose `parent` names it. `blocks` is sorted by id. Epic children follow the stored display order, then creation order. Both are absent from the list payload. Dependency refs may include `source` when they resolve in a configured secondary folder. Other relations remain folder-local. A ref with no title and no status has no resolved match. See [Relations](tickets.md#relations).

`GET /api/tickets/{id}/chain` is the derived view of the same edges. It walks the whole primary store, so archived tickets and statuses with no board column stay in the graph. Unique secondary prerequisites appear as leaf nodes with their title, status, and `source`; their own relations are not traversed. Use the source-qualified ticket endpoint to open them. Secondary nodes cannot be run or resumed by the primary daemon. `nodes` is sorted roots to goal with `depth` monotonic non-decreasing, and every upstream node comes before the ticket itself, which comes before every downstream node. Each node carries `depth`, `direction` (`upstream`, `self` or `downstream`), `on_critical_path`, `holds_chain`, `waits_on` (`{open, total}` over that node's own `deps`, including the deps outside the chain) and `missing`. At most one node has `holds_chain` set: the node the chain waits on. While a dep blocks the ticket that is an unresolved dep upstream with no unresolved dep of its own, so it names work that can start now; while nothing blocks the ticket it is the first unresolved node from the ticket onward along the critical path, which is the ticket itself until it closes. A chain whose nodes are all resolved has no such node.

`verdict` is `blocked`, `ready` or `cycle`. It reports the deps alone rather than the ticket's own status, so a `done` ticket with closed deps reads `ready`. `position`, `path_length` and `goal` place the ticket on the critical path. On `cycle` the ids on the cycle are in `cycle`, `nodes` is empty, and `position`, `path_length` and `goal` are zero: a graph with a cycle has no order to draw. `total` is the true node count and `nodes` is capped at 200, so a `total` larger than the length of `nodes` means the payload was trimmed; the critical path is kept whatever the cap. `done` counts the nodes that no longer block, which includes the ones in `human_review` and the cancelled and archived ones. A node whose id names no ticket file has `missing: true` with an empty `title` and `status`. An unknown ticket id returns 404.

A `children` entry carries more than the other relation arrays, so a sub-ticket row renders without another request: `stage`, `stage_index` and `stage_count` for the child's position in its own pipeline, and `started_at` and `completed_at` for its wall time. `stage_index` is 1-based and absent when the child's stage is not in its pipeline. The timestamps bound the child's whole run, first pickup to last exit, rather than the current stage. `execution_active` identifies default and custom-active children; `completed_at` is absent while the child is active.

Both ticket payloads include `project`, the configured project that matches the ticket's path. Kontora derives `ready` and `blockers` on each read. `ready` is true when no dependency blocks the ticket. `blockers` lists the IDs of unresolved dependencies. See [dependency-aware scheduling](tickets.md#dependency-aware-scheduling).

`POST /api/tickets/{id}/run` returns the ticket. If `blockers` is nonempty, the ticket stays in `todo` outside the queue. With `auto_pick_up: false`, repeat the run request after the last blocker clears.

The four relation endpoints take the same body, `{"related": [...]}`, and answer with the changed ticket. They return 400 for an empty list, an empty id, or more than one id on the two dependency verbs; 404 for an id no ticket answers; and 409 when the ticket is related to itself or when a dependency would close a cycle, with the cycle named in the error. A rejected call writes no file. Repeating a call that has nothing left to do returns 200 and writes nothing.

A link is written to both tickets, one file at a time, because two markdown files cannot be written together. When the second write fails the error names both tickets and which one was already changed, and repeating the request repairs the missing side.

## Review completion

Read `GET /api/tickets/{id}/review-outcome` with the full primary ticket ID.
The response contains `id`, `title`, `status` and `can_control`. For a ticket in
`human_review`, it includes the Final Outcome (`final_summary`) if present.
Eligible tickets also include an opaque `review_revision` from the same fresh
file read. Full ticket details from `GET /api/ticket/{id}` include the same
revision. It covers the frontmatter and body, so even an unrelated edit can
invalidate it. Use the revision from the outcome you inspected, not a board
card or an event.

To move the reviewed ticket to Done, send `POST /api/tickets/{id}/review-complete`:

```json
{"review_revision":"..."}
```

The ticket must still be in `human_review`, have a Final Outcome, and have no
active execution or wait. If the revision is stale or the ticket is no longer
eligible, Kontora returns `409 Conflict` without applying the Done transition or
its side effects. Read the ticket again and inspect the outcome before another
attempt.

Kontora checks the revision when it rereads the file to save the change. The
board lock only protects writers that take it. A direct file edit after that
read can still race the write.

If the POST result is unknown, check the status on the same board. Read
`GET /api/ticket/{id}` locally or `GET /api/servers/{source}/tickets/{id}`
for a [remote server](#remote-servers). The original request may have succeeded. Do not
replay the POST automatically or fall back to `/move`. Require a fresh inspection
before offering another completion.

## Plugin ticket fields

Connect directly to the owning daemon. [Plugin ticket fields](tickets.md#plugin-ticket-fields)
apply to its primary board, not peers or secondary folders. `GET /api/ticket-fields`
returns `fields` keyed by `instance/name` and an opaque `schema_revision`. Each
entry has `identity`, `version`, `name`, `type` (`string`, `int` or `bool`) and
any constraints, `label`, `filterable` and `sortable` options. All fields are
optional. Use JSON scalars of the declared type, not quoted numbers or booleans.

When fields are declared, `GET /api/config` includes the same map and revision
as `ticket_fields` and `ticket_field_revision`. The direct [plugin catalog](#plugin-catalog)
also exposes them with `X-Kontora-Plugin-Features: ticket_fields`.

### Read or edit values

`GET /api/tickets/{id}/fields` returns `fields` (valid values, possibly `null`
when empty), `field_revision` and `schema_revision`. `invalid` lists incompatible
keys without their raw values. `conflict: true` indicates unreadable or ambiguous
storage. Do not treat either diagnostic as permission to overwrite the data.

Copy both revisions into `PUT /api/tickets/{id}/fields`. For example:

```json
{
  "field_revision": "<from the ticket>",
  "schema_revision": "<from the same read>",
  "set": {"triage/priority": "urgent", "triage/flag": false},
  "unset": ["triage/count"]
}
```

Supply at least one change. Name a key once. `unset` removes a value; `null`
is invalid. Success returns the new field state. A bad key or value rejects
the entire patch. Stale revisions, incompatible storage and running or managed
tickets return `409`. Re-read before reconciling changes. These revisions are
independent of description edits and Notes. A `ticket_updated` event signals
clients to refresh; it does not carry the field values.

API 2 callbacks need both requested permissions and matching operator grants.
`tickets.read` plus `tickets.fields.read:triage/priority` allows selecting,
filtering and sorting that key. Only the declaring instance can call
`k.tickets.patch_fields` for it, with `tickets.write` and
`tickets.fields.write:triage/priority`. Callback restrictions still apply.
Lua writes also require the inspected ticket `revision`, `id`, `source: "primary"`
and a stable `request_id`. Repeating the same request returns the recorded outcome.

### Create with values

For `POST /api/tickets/with-fields`, add a nonempty `fields` object such as
`{"triage/priority":"urgent"}` and `schema_revision` to the ordinary creation
request. For [template tickets](#template-tickets), use both `/with-fields`
routes below instead. Do not retry on a legacy route if a server lacks support.

## Guarded ticket edits

Read the ticket before editing. Use `GET /api/ticket/{id}` or `GET /api/tickets/{id}` on the primary board. For folders, use `GET /api/sources/{source}/tickets/{id}`. For servers, use `GET /api/servers/{source}/tickets/{id}`. If `document_deferred` is true, fetch `?view=compact` first. Keep the opaque `edit_revision` from the detail response.

Send `PUT /api/tickets/{id}/edit`, `PUT /api/sources/{source}/tickets/{id}/edit` or `PUT /api/servers/{source}/tickets/{id}/edit` to the same source. Copy `edit_revision` into `expected_edit_revision` and include only the fields you changed. For example, replace the revision below with the value you received:

```json
{
  "expected_edit_revision": "revision-from-detail",
  "description": "# Revised title\n\nNew description.\n",
  "branch": "work/revised-title"
}
```

Include at least one of `description`, `pipeline`, `path`, `agent`, `branch` or `base_branch`. The server rejects nulls, duplicate keys and other fields, including `body`, `inputs` and `notify`, with 400. The usual edit permissions and field checks still apply.

The revision covers all six fields, including the exact whitespace before `## Notes`. Changes to Notes or later sections alone do not invalidate the revision. The server keeps the latest tail when it applies the edit. If any file bytes change between that read and the save-time check, the server refuses the write.

On success, the server returns 200 with the full saved ticket and its `edit_revision`. Use those values for the next edit. A stale revision or a conflicting file change returns 409. Fetch the ticket again and compare your draft with the current fields. If the server omits `edit_revision` or lacks the `/edit` route, do not retry through the generic update route.

## Description and full-body updates

On the generic ticket update routes, send `{"description":"# Title\n\nNew description.\n\n"}` to replace the prefix before the first recognized `## Notes` line. Recognition ignores surrounding whitespace. The server preserves everything from that heading onward, including later sections and unknown note formatting. Description and note writes share a transaction, so a stale description draft cannot remove acknowledged notes.

- Omitted or null `description` makes no description-only update; an empty string clears the prefix.
- A description containing a recognized `## Notes` line returns 400.
- A request with non-null `body` and non-null `description` returns 400.
- If a nonempty replacement lacks a final newline before an existing tail, the server inserts one.

`body` remains an explicit replacement of the whole document, including notes. Existing CLI full-body updates keep that behavior. Stage prompts still receive the entire body.

For a guarded full-body replacement, send `PUT /api/tickets/{id}/body` with `body` and `expected_body_hash`. Use the lowercase SHA-256 digest from `body_hash` in the primary ticket detail. The digest covers the exact stored body bytes after the frontmatter. The daemon checks the hash and saves the replacement in one mutation. A mismatch returns 409. A successful response returns `body_hash` from the saved body, without another read. Lists and events omit the hash.

Use the exact detail endpoint, `GET /api/ticket/{id}`, to check for description support before sending `description`. Older responses can omit `description` and `description_tail`. If the dedicated body endpoint is unsupported, do not resend the replacement as a generic ticket update.

Full and compact detail responses include `description` and `description_tail`, even when empty. Board lists and ticket events omit both fields. `description_tail` runs from the `## Notes` heading through the end of the body, including later sections. Remote `kontora view --notes TICKET_ID` prints that field without a pager. Remote `kontora view --last 5 TICKET_ID` prints from the start of the fifth-last note in `body` and retains later sections. Legacy notes without bylines also count. See [view flags](cli.md#kontora-view-ticket_id) for limits and conflicts.

Browser editors use [guarded ticket edits](#guarded-ticket-edits) and show the protected tail read-only. Saves for one ticket remain ordered across closing and reopening its editor. If a save conflicts or the browser cannot confirm it, the editor stops queued saves and keeps the draft for review. Copy the draft before reloading the page. A reload discards unsaved drafts. Generic updates do not check `edit_revision`.

## Pull request inputs

`GET /api/pr-lookup` looks up a GitHub pull request from the daemon. Name it
with exactly one of:

| Query | Finds |
|-------|-------|
| `url=LINK` | The pull request at that link. |
| `project=NAME&branch=BRANCH` | Pull requests of the project's `github_repo` whose head is exactly `BRANCH` in that repository. |
| `source=TICKET` | The pull request a ticket on this board saved: its pull request input or reference, then the pull request its current workflow execution delivered, then its project and branch. Notes and descriptions are never searched for links. |

Add `mode=reference` for a [reference](configuration.md#pull-request-references)
lookup, which also accepts forks, closed and merged pull requests. Add
`ticket=ID` when you edit that ticket's input, so its own checkout does not
count as a conflict.

`status: found` includes a `pr` object with the PR link, repository, number,
head branch, base branch, commit SHA, state and matching project path. A
reference lookup adds `head_repo`, and `fork` when the head repository differs.
`source` says how the pull request was found: `link`, `branch`, `input` or
`delivery`. When several pull requests match, `status` is `ambiguous` and
`matches` lists them, newest first. Look one up by its link. For a checkout
lookup, `blocker` explains why the checkout cannot start now, for example
because the branch is checked out elsewhere or another ticket holds it. Such a
ticket can only be saved as a draft. A Done ticket's checkout that the new
ticket can [take over](tickets.md#take-over-the-checkout-of-a-done-ticket) is not a
blocker. The template preview adds a warning that names that checkout
instead. For a lookup that cannot be used, read
`status` and `error`. `unverifiable` means GitHub no longer names the head
repository.

To create a ticket with a pull request input, send that input's ID and the
link, commit SHA, and base branch from the lookup:

```json
{
  "template": "inspect-pr",
  "status": "open",
  "inputs": {
    "pull_request": {
      "url": "https://github.com/example-org/widget-api/pull/42",
      "head": "1234567890abcdef1234567890abcdef12345678",
      "base": "main",
      "expected_branch": "feature/widget",
      "expected_path": "~/projects/widget-api"
    }
  }
}
```

The daemon uses `template` to set the title, body, and workflow. For creation
without a template, use the usual title, body, and `pipeline` fields. The
daemon takes `path`, `branch`, and `base_branch` from GitHub and the configured
project. A text input takes a JSON string.

Use the same input shape with `PUT /api/tickets/{id}`. Include `pipeline` in
that request to switch workflows and set missing inputs together. If the PR's
commit or base changed since lookup, the daemon returns `409` with
`status: changed` and the current `pr`. Send `expected_branch` and
`expected_path` to also detect changes to the head branch and project path.
Review the new values before resending.

Creating a ticket as `todo`, queueing a draft with `POST /api/tickets/{id}/run`
or a move to `todo`, changing the pull request or branch of a `todo` ticket,
and a template preview with `status: todo` check the checkout again. They
return `409`, or a preview blocker, when the origin URL does not match the
repository, the branch is checked out in another worktree that the ticket
cannot take over, or another ticket is queued, active or running on it. Pickup
checks the daemon's reservations again before it creates the worktree or runs
a hook.

A reference input takes the link and the reviewed `sha` from a reference
lookup, plus optional `head_repo` and `state`. The daemon stores it as
`type: github_pr_ref`. It never sets `path`, `branch` or `base_branch`:

```json
{"upstream": {"url": "https://github.com/example-org/widget-api/pull/7",
  "sha": "1234567890abcdef1234567890abcdef12345678", "head_repo": "someone/widget-api", "state": "merged"}}
```

If the reference's head commit, head repository or state changed since the
lookup, or the lookup fails, the daemon returns the lookup result with `input`
set to the reference's input ID, so a client can show it in that input.

## Branch inputs

`GET /api/branch-lookup?project=NAME&branch=BRANCH&base=BASE` looks up a branch
in a configured project. `project` is a key under `projects:` in the config,
not a path. `base` is optional; without it the daemon uses the default branch
of `origin`. When you edit a saved ticket's input, add `ticket=ID`: that
ticket's own worktree of the branch then does not count as `occupied`. A
completed lookup returns HTTP 200. Read `status`:

| `status` | Meaning |
|----------|---------|
| `found` | `branch` holds `project`, `path`, `branch`, `source`, `sha`, `origin_sha`, `base` and `base_sha`. |
| `invalid` | The branch or base is not a valid branch name, or the project path is not the root of a Git checkout. |
| `unsafe` | The branch is `main`, `master`, the default branch or the base, is a symbolic ref locally or on `origin`, or differs from a local branch only in letter case. |
| `missing` | The branch is not local or on `origin`, or the base is not on `origin`. |
| `behind`, `diverged` | The local branch does not contain the `origin` branch. |
| `occupied` | The branch is checked out in another worktree, and it is not a Done ticket's checkout that the new ticket can take over. |
| `unknown` | `origin` has commits the checkout has not fetched, so Kontora cannot compare them with the local branch. The lookup never fetches. Run `git fetch origin` in the project and look up again. |
| `unconfigured` | No project has that name. |
| `network` | `origin` could not be read. Retry. |

To create a ticket with a branch input, send the `branch` object from the
lookup as the input value:

```json
{
  "template": "resolve-branch",
  "status": "open",
  "inputs": {
    "target": {
      "project": "widget-api",
      "path": "~/projects/widget-api",
      "branch": "feature/widget",
      "source": "local",
      "sha": "1234567890abcdef1234567890abcdef12345678",
      "origin_sha": "",
      "base": "main",
      "base_sha": "abcdef1234567890abcdef1234567890abcdef12"
    }
  }
}
```

The daemon repeats the lookup and sets `path`, `branch` and `base_branch` from
it. If any value changed since the lookup, it returns `409` with
`status: changed` and the current `branch`. Other lookup failures return `409`
with the same body as the lookup, or `400` for `invalid`. Review the new values
before resending. Use the same input shape with `PUT /api/tickets/{id}`. On a
`PUT`, the ticket's own recorded worktree of the branch is not `occupied`.

A saved ticket stores the input with `type: git_branch` and without `path`.
Its `path`, `branch` and `base_branch` follow the input. The daemon refuses a
direct change to them, and a workflow switch or transfer that would detach or
replace the input, with `400` or `409`. A refused request changes nothing.

`GET /api/config` lists available `templates` and includes `inputs` and
`pushes` in workflow entries under `pipeline_infos`. For a legacy workflow,
`stage_agents` lists the configured agent for each entry in `stages`, in the
same order.

## Template tickets

Use the preview and create routes together to create a ticket from a template. The web form and
`kontora new --template` use them, so both show the same result for the same
inputs. Older clients can still send `template` to `POST /api/tickets`.

| Endpoint | Description |
|----------|-------------|
| `POST /api/templates/preview` | Resolve the ticket without creating it. Returns `200` with the preview. |
| `POST /api/templates/create` | Create the previewed ticket. Requires `preview_token`. Returns `201` with the ticket. |
| `POST /api/templates/preview/with-fields` | Also require a nonempty `fields` map and `schema_revision`. The preview includes both. |
| `POST /api/templates/create/with-fields` | Repeat both alongside `preview_token`. A value or schema change requires a new preview. |

All take `template` and the optional `path`, `pipeline`, `agent`, `status`,
`parent` and `inputs`. A `pipeline` must name the template's workflow. The
template renders the title and description, so `title`, `body`, `description`,
`kind`, `branch`, `base_branch` and `scheduled_at` return `400`. So do unknown
fields, a key that occurs twice anywhere in the body, and an unknown or invalid
input. Input values use the same JSON as `POST /api/tickets`: a string for
text, `textarea`, `choice`, `url` and `ticket` inputs, `true` or `false` for a
`boolean`, and the lookup objects above for pull request and branch inputs. A
`file` input is `{"name", "size", "sha256"}` in the preview. On creation, add
the `upload` ID from [`POST /api/attachments`](#attached-files). A client cannot
send an attachment `id`.

```json
{
  "template": "implement-handoff",
  "path": "~/projects/astra-l",
  "inputs": {"feature": "Chat settings", "dry_run": false}
}
```

The preview has `title`, `body`, `pipeline`, `agent`, `status`, `path`,
`project`, `branch`, `base_branch`, `parent`, `checkout` (the input that selects
the checkout, if any), `host`, `instance`, `board`, `config_revision`, the
normalized `inputs`, `pushes`, `warnings`, `blockers` and `preview_token`.
Without an explicit `status`, the ticket is an `open` draft. A preview does not
generate an ID, write a ticket, create a checkout or queue anything.

`blockers` lists what prevents creation at the requested status, for example a
path that is not a Git repository when `status` is `todo`. While a blocker
remains, the preview has no `preview_token` and creation returns `409`. A
draft skips the repository check.

The token covers the board, the configuration revision and every resolved field
of the preview. Creation resolves the ticket again and returns `409` if the
result differs, for example after a config reload, an input change or a new
pull request head. Preview again and review the result. The token is a
stale-state check. It grants no permission. A client must not retry a creation
whose result it did not receive. It must check the board first.

## Follow-ups

| Endpoint | Description |
|----------|-------------|
| `POST /api/follow-ups/preview` | Resolve a follow-up without creating a ticket, reserving a checkout or starting an agent. |
| `POST /api/follow-ups/start` | Start the previewed follow-up. Requires `preview_token`. |
| `POST /api/tickets/{id}/actions/{action}/stop` | Stop an in-place action this daemon runs. |
| `POST /api/tickets/{id}/actions/{action}/release` | Settle an action whose termination is unknown. Body `{"confirm_stopped": true}`. |
| `GET /api/tickets/{id}/actions/{action}/log` | The end of the action's agent log, as plain text. |

The request has `source` (a ticket ID), `mode` (`linked` or `in_place`),
`template`, and the optional `delivery`, `agent` and `inputs`. `delivery` names
one report of the source: `{"kind": "commit", "invocation", "sha"}` or
`{"kind": "pull_request", "invocation", "url"}`, where `invocation` is the
history entry's `invocation_id`. The template and the source decide the title,
body, path, status and branches, so `title`, `body`, `description`, `path`,
`pipeline`, `status`, `parent`, `branch` and `base_branch` return `400`, as do
unknown fields and repeated keys. A delivery that the source no longer records
returns `409`; the daemon never substitutes another one.

The preview is the [template preview](#template-tickets) plus `mode`,
`source`, `delivery`, and for `in_place` the `worktree` and `head` it would run
in. A blocked in-place preview lists `alternatives`, which is `["linked"]` when
the checkout is missing. The token also covers the whole source ticket except
its `links`, so any other change to it after the preview returns `409`.

A linked start returns `201` with `{"mode": "linked", "id", "status"}`. If the
reciprocal link fails, the draft exists and `link_error` says why. Linking the
two tickets again repairs it. A retry with the same token returns `200`,
`"existing": true` and the same draft. An in-place start returns `200` with
`{"mode": "in_place", "id", "status", "action"}`. The source shows the
reservation in `action_run` and, after the action, a history entry with
`"kind": "action"` and `action` (`id`, `worktree`, `branch`, `head`,
`result_head`, `dirty`). A follow-up's detail has `follow_up_link_missing`
while the link is incomplete.

## Attached files

| Endpoint | Description |
|----------|-------------|
| `POST /api/attachments?name=&size=&sha256=` | Upload the bytes for a `file` input. Optional `media_type`. Returns `201` with `upload_id`. |
| `GET /api/tickets/{id}/files/{attachment}` | Download a file of the ticket. |

The upload body is the raw file with `Content-Type: application/octet-stream`
and a `Content-Length` equal to `size`. The daemon keeps the bytes only if the
size and SHA-256 match, and returns `400` otherwise. It returns `413` when a
file, ticket or board limit is reached. An upload expires after an hour unless a
creation uses it. Uploading creates no ticket.

A download returns the stored bytes as `application/octet-stream` with
`Content-Disposition: attachment` and an `X-Kontora-SHA256` header. It returns
`404` unless the ticket exists on this daemon's primary board, names that
attachment and is the same ticket the file was created for. A deleted ticket,
another board and a new ticket that reuses the ID get no bytes. Stored bytes
that fail verification are never served. Both routes need the web token.

## Ticket branch fields

When `branch` is empty, `GET /api/tickets` and `GET /api/tickets/{id}` include `auto_branch`. It shows the branch the daemon would assign at pickup for the ticket's path and current [branch naming](configuration.md#branch-naming) mode. The daemon does not store `auto_branch`.

Ticket lists, detail responses, and `ticket_updated` events include `merge_state` and `merge_target` only for primary Done tickets with a branch and a known state. `merge_target` names the resolved base.

For local Git checks, an explicit `base_branch` must resolve to a local branch or a tracking ref such as `origin/main`. If the base resolves to a local branch, the daemon also checks `origin/<base>` when present. Without an explicit base, the daemon uses `origin/HEAD` or falls back to the checked-out branch. It does not use this fallback if the checked-out branch is the ticket branch. If the inferred default has no local branch, the daemon can use its tracking ref alone. The daemon does not fetch refs to compute merge state.

The state is `merged` if any checked base meets one of these conditions:

- The base contains the ticket branch tip. This includes branches with no commits ahead of the base.
- The base matches every ahead commit's patch, ignoring empty commits. The daemon skips this check if the ticket branch has a merge commit ahead of the base.
- One non-merge commit on the base matches the ticket branch's combined patch since the common ancestor.
- A commit on the base after the common ancestor has the same title as the ticket branch tip. The daemon ignores a trailing PR number such as ` (#123)` when comparing titles.

If the direct check reports `unmerged`, the daemon also checks the parent agent epic if both tickets use the same checkout path. The epic's local branch must contain the child branch tip. The epic branch must also match its own base by ancestry or patch. A title match alone does not count. On success, the daemon returns `merge_state: merged` and `merge_via_epic: true`, with the epic's base as `merge_target`.

The daemon can also use the latest successful delivery report with a `commit` or `pull_request` in the current workflow execution. It skips imported history and can use reports from before a workflow definition change.

- If the local ticket branch is missing, the daemon checks the saved pull request head for that branch or the saved commit. Only local ancestry or matching patches prove a merge in this case. A title match alone does not count.
- If local Git cannot prove a merge, the daemon can verify a saved pull request with a read-only GitHub request. The configured project and ticket checkout must share a Git common directory. GitHub must report a merge. The pull request number, head repository, head branch, head SHA, and base branch must match the delivery report. An explicit local base must match by name. A tracking base, such as `origin/main`, must track the pull request's repository and base branch. If the local ticket branch exists, its tip must match the saved head SHA. A verified merge uses the pull request base as `merge_target`.

GitHub lookups run during background refresh, not during board or ticket reads. An open or closed-unmerged pull request, a mismatch, or a request failure leaves the local result unchanged.

If the checked commit and base share history and no check finds a match, the state is `unmerged`. Without enough evidence to decide, the API omits all merge fields. Uncommitted changes do not affect the result.

## Board startup

The browser uses `POST /api/bootstrap` at startup and when a ticket event requires both visible board rows and global counters. After `GET /api/config`, send its `revision` and the visible [board query](#board-query):

```json
{"config_revision":123,"board":{"view":"desktop","windows":[{"column":"open","limit":50}]}}
```

The response contains `config_revision` and `board`. The board includes the first card pages and the same global counters as `GET /api/board/activity`. Filters do not narrow those counters. Use ordinary board queries for later pages, source retries and review projections. A 409 means the configuration or board changed. Reload the config and rebuild the query.

The browser starts this read alongside [event replay](#ticket-event-stream) from the config cursor. It waits for `caught_up` before using the response. If the route, filters, config or tickets changed during replay, it reads the current data again. Do not reuse the response on a later navigation.

## Board query

`POST /api/board/query` reads the current board without changing tickets. For example:

```json
{
  "view": "desktop",
  "project": [{"value": "api", "exact": true}],
  "activity": [{"from_ms": 1796565600000}],
  "windows": [{"column": "done", "limit": 50}]
}
```

The API applies the filters before sorting and paging. The `machine` filter does not restrict `open` tickets. Other filters still apply. Omit `activity` for Any time. Each range needs at least one inclusive Unix millisecond bound. An omitted edge stays open. Repeated ranges match if any range contains the latest valid update, finish, start, or creation time. The client resolves local dates before sending ranges.

To query [plugin ticket fields](#plugin-ticket-fields), use the primary source.
For example, show priority on cards and match either of two enum values:

```json
{
  "view": "desktop", "source": "primary",
  "fields": ["triage/priority"],
  "field_filters": [{"key": "triage/priority", "in": ["high", "urgent"]}],
  "field_sort": {"key": "triage/priority", "desc": true},
  "windows": [{"column": "open", "limit": 50}]
}
```

Only `fields` selects values for the response. All filters must match. Each needs a
filterable `key` and exactly one of `equals`, `in` (1–64 choices) or `present`
(boolean). `present: false` matches tickets without a valid value. Use at most
64 selected fields and 64 filters. One sortable `field_sort.key` orders tickets
within sections, ascending unless `desc` is true. Missing and invalid values
come last in either direction. The same filters and order apply to review IDs.
Include the returned `schema_revision` on continuations. On `409`, refresh the
schema and start over.

For an unpaged array, `POST /api/tickets/query-fields` takes just `fields`,
`field_filters`, `field_sort`, `schema_revision` and optional `include_hidden`
(to include archived and other hidden statuses). Use at least one field option.

For the Human review queue, send `projection: "review_ids"` and `windows: []` with the desktop filters or the phone's `human_review` column filters. Omit `retry`, `excluded` and `activity_facets`. The response lists matching primary `review_ids` in one snapshot. On the phone, each entry in `groups` describes the next `count` IDs. Reorder groups using the board's locale. If the list exceeds 10,000 IDs or 1 MiB of IDs and group keys, the server returns `{"paged":true}` instead. Use ordinary board pages in that case.

The response can include `first_outcome` for `review_ids[0]`, with the same fields as [the review outcome endpoint](#review-completion). Use it only if the ID still comes first after sorting and no update or reconnect interrupted the read. Otherwise fetch that outcome separately. Read each subsequent outcome when the reviewer advances.

Each window accepts a limit from 1 to 100. Send its `continue` value with the same window column and group. Keep the query fields unchanged, including `day`, `time_zone`, and `group_by`. `retry` and `excluded` can change. The API returns 409 if the window's ordered ticket identities changed. Start over at the first page. The API does not keep a fixed snapshot across requests.

The response reports column, source, and facet counts before limiting rows. Column `unfiltered` counts respect only the source selection. Facet counts omit the filter for that facet. `statuses` lists additional columns from folders and servers. Check `sources[].available` before treating counts as complete. The response excludes rows and counts from unavailable sources. Set `retry: true` to request a refresh of the selected sources. The query does not wait for servers to reconnect.

Paused cards can include `pause_hint`. It previews the current blocked or waiting run's next step, then falls back to the reason or `last_error`. Open the ticket for the full text.

For `desktop`, `columns.<column>.states` counts matching cards by display state across all pages of `open`, `in_progress`, `human_review`, and `done`. The API omits zero counts. For example, `in_progress` lists cards in this order: `waiting`, `running`, `queued`, `paused`, `idle`. A ticket with status `in_progress` and no active execution counts as `idle`. A review becomes `stale` after seven days.

For `desktop`, `project_status` breaks down the project facet totals into `running`, `open`, and `human_review`. `has_running` reports whether the project has any running tickets in available sources, regardless of board filters. The API omits zero counts and false flags.

`phone-home` reports `:progress` and `:input` totals even without preview windows. Each status column includes `states` counts across all matching pages, including custom statuses. The `:input` preview lists tickets that need a reply. The `:progress` preview groups the remaining tickets by state: running, paused, queued, then idle. To filter the whole list, set `state_pick` to `running`, `paused`, `queued`, `idle`, `scheduled`, `stale`, or `unmerged` and request the `:results` window. `running` excludes tickets that need a reply.

`phone-column` supports `group_by: "project"` or `"day"`. For day grouping, send `day` as `YYYY-MM-DD` and `time_zone` as an IANA time zone name. `project_pick` and `agent_pick` narrow the phone view independently of the search tokens. Send excluded primary IDs in `excluded` to find which still match `:eligible`. The response lists those IDs in `eligible_excluded` without changing the order, totals, or continuations.

For a `phone-column` window that requests the full column without `group`,
`ticket_groups` lists the group key for each entry in `tickets`, in the same
order. If a matching ticket changes groups between pages, the continuation expires.

`GET /api/board/activity` counts primary tickets and tickets on available servers in `status_counts` and `global_needs_input`. `running_agents` and `agent_running` count only local workers.

## Ticket lookup

`POST /api/tickets/lookup` takes a `mode`. It does not return a ticket directory.

| Mode | Request and response |
| --- | --- |
| `search` | Send `query`, a `limit` from 1 to 40, and `scope`: `all`, `primary`, or `epic_candidates`. The last scope also needs `epic_id`. Returns `tickets` and the matching `total`. |
| `refs` | Send `refs` with up to 64 `{source, id}` pairs. The source for a local ticket is `primary`. Returns found `tickets` in request order. The API does not look in another source for a missing ID. |
| `aggregates` | Returns counts by status for managed primary tickets. For each configured project, returns total and running primary tickets. Returns running managed primary tickets by agent. |
| `epics` | Returns primary epic summaries in `epics`. The meter lists up to 14 child statuses in order. `next` and `holder` include only IDs. |
| `epic` | Send `epic_id`. Returns one `epic` with child membership and the stored child order. |

Search with `scope: "all"` and reference lookups include server cards. Results omit ticket bodies and Claim revisions. Results and totals exclude unavailable sources. A missing reference does not prove that the ticket was deleted. Read the exact ticket for detail and before reviewing a Claim.

## Archive

`POST /api/archive/query` accepts text, parsed tokens, and exact `status`, `project`, `pipeline`, and `agent` filters. Omitted or empty filters are unrestricted. `status`, `pipeline`, and `agent` also accept `all` to mean unrestricted; for `project`, `all` matches a project named `all`. The optional `cutoff_ms` is an inclusive lower bound in Unix milliseconds: tickets archived at or after it match. Omit it for no date filter. Archive time comes from `archived_at`, or the file modification time if the archive stamp is missing. By default, rows are sorted by archive time, newest first (`sort_key: "archived"`, `sort_dir: "desc"`). The response lists the requested `offset` and `limit` window in `tickets`; `offset` defaults to 0 and an omitted or zero `limit` defaults to the maximum of 100. `shown` counts matches before paging. `total` and `facets` describe the full primary Archive. On the primary event stream, `ticket_restored` identifies a ticket that left Archive, including after a file edit. A `ticket_updated` or `ticket_deleted` event with `status: "archived"` also indicates a change to Archive results.

To refresh several pages together, include `pages` (1 to 20) in `POST /api/archive/query`. Use an `offset` divisible by 100. Omit `limit` or set it to 100. For example, `{"offset":0,"pages":6}` requests up to 600 matches.

The batch response returns `pages` instead of `tickets`. Each page includes `offset`, `revision` and `tickets`. To reuse pages, send `revisions` with one string per requested page, starting at `offset`. Use an empty string for a page you do not have. A matching page returns `unchanged: true` instead of its rows. The server still returns HTTP 200 with current `total`, `shown` and `facets`.

The server can stop a batch early to keep the response near 2 MiB. It always includes the first available page. `next_offset` gives the next unread position, or zero at the end. To continue, send the same filters, sort and cutoff, with the returned `snapshot` and `next_offset` as the new `offset`. A 409 means the results changed. Restart without `snapshot` rather than joining different versions. Omit `snapshot` when checking for changes to retained pages.

`POST /api/tickets/{id}/archive` sets `status: archived` and writes four frontmatter fields: `archived_from`, the closed status the ticket held; `archived_at`; `archived_by`, which is `web` here and `sweep` for [`kontora archive`](cli.md); and `archive_note` when the body carried one. It answers 409 unless the ticket is `done`, `cancelled` or the legacy `closed`, and writes no file when it refuses. An archived ticket keeps its file, its branch and its logs, and leaves `GET /api/tickets` — `?all=true` still lists it, and `GET /api/tickets/{id}` still answers it, with the four fields on the payload.

`POST /api/tickets/archive` archives several closed tickets in one request:

```json
{"tickets": [{"id": "kon-a1"}, {"id": "kon-a2"}]}
```

It writes the same fields as the single route, with `archived_by: sweep` and no note. The response is `{"archived": ["kon-a1", "kon-a2"]}`. The daemon checks every ticket before it writes any file. If one is missing (404) or cannot be archived (409), the request archives none. An empty list, a repeated ID or an unknown field returns 400. A body over 1 MiB returns 413. If a write fails partway, the error names the tickets already archived, and the daemon does not roll them back.

Each entry also accepts an optional `revision`. `kontora archive` sends it so that the daemon refuses a ticket file that changed after the preview. It is an opaque hash of the file's contents, modification time and mode, and no API response returns it.

`POST /api/tickets/{id}/restore` writes `archived_from` back into `status` and removes all four fields. A ticket archived before those fields existed, or one whose `archived_from` names a status that is no longer a board column, restores to `done` rather than staying stranded in `archived`. It answers 409 for a ticket that is not archived.

`GET /api/tickets/archived` answers `{"tickets": [...]}`. Each row carries `id`, `title`, `project`, `pipeline`, `agent`, `branch`, `path`, `archived_at`, `archived_by`, a `status` holding the ticket's `archived_from`, and `wall_seconds`: the interval from the first history entry's `started_at` to the last `completed_at`, so it spans every run rather than the newest one. A ticket with no `archived_at` reports its file mtime instead, which is the date the sweep's own cutoff uses. The row's `agent` uses the same resolution as ticket views. An explicit override wins, followed by a matching pipeline stage's agent. If built-in `rework` is absent from an existing pipeline, resolution uses the latest nonempty history agent, then the configured default. Managed tickets without a pipeline use the configured default, except passive epics. Unknown pipelines and other unmatched stages have no default fallback. The path is more specific than `GET /api/tickets/{id}`, so a ticket whose id is literally `archived` is unreachable by that one path; every other route still reaches it.

Assistant model-turn endpoints answer 501 when no `assistant.agent` is configured.
The companion snapshot and inbox updates do not require one.
Requests for an unknown chat return 404.
Posting another message to a chat whose turn is still running returns 409.
A chat keeps its original agent. Repointing or removing that agent makes later
messages return 409; an agent session cannot resume on another CLI. Start a new
chat instead. The daemon's global turn cap returns 503, independently of any
single chat.

`POST /api/assistant/gate/{gid}` answers 404 after the change is answered or its
turn ends, so a stale card cannot resolve twice. `POST /api/assistant/gate/ask`
answers 403 when the per-turn nonce does not match the chat's current turn.
Only the agent-side `/gate/ask` route checks that nonce. The approval route
uses shared web authentication and Host/origin checks, not the nonce.
Local processes are trusted, including with a tokenless loopback daemon.
Tool approval is not an OS sandbox.

## Notes

A ticket's notes live in the `## Notes` section of its markdown body, so a stage prompt that interpolates the body carries them. See [Notes](tickets.md#notes) for the on-disk format.

| Endpoint | Description |
|----------|-------------|
| `POST /api/tickets/{id}/note` | Append a note (`{"text": "...", "author": "...", "parent": "<note-id>"}`; `author` and `parent` optional). |
| `PATCH /api/tickets/{id}/notes/{noteID}` | Replace one note's text (`{"text": "..."}`). The note's byline gains the `edited` flag. |
| `DELETE /api/tickets/{id}/notes/{noteID}` | Delete one note and its replies. |
| `POST /api/tickets/{id}/notes/{noteID}/reactions` | Add one actor's reaction (`{"emoji": "👍", "actor": "..."}`; `actor` optional). |
| `DELETE /api/tickets/{id}/notes/{noteID}/reactions/{emoji}` | Drop it again. The emoji is percent-encoded in the path (`👍` is `%F0%9F%91%8D`); an optional `?actor=` names whose reaction to drop. |

All five answer 200 with the whole ticket, so a caller replaces its copy rather than reconciling, and all five broadcast a `ticket_updated` event.

Appending or replacing note text trims surrounding whitespace and normalizes headings outside fenced code. Headings shift only when the shallowest heading is h1 or h2, making it h3. Relative levels stay the same, capped at h6. Notes whose shallowest heading is h3 or deeper need no shift. Backtick and tilde fenced code stays unchanged; the server appends a closing fence if needed. Outside fences, a line beginning with `# ` or `## ` at column zero ends the Notes section. Inside fences, those lines do not end Notes, and bold-only lines do not open notes.

Outside fences, a bold-only line opens a note under either rule:

- Its first `·`-separated field starts with `YYYY-MM-DD`.
- It matches the full `at · author · id` grammar, followed only by optional `re:<id>` and `edited` flags. Both `at` and author may be empty, as in `** ·  · cd34**`.

Other bold-only lines remain note text. On append or replacement, byline-like lines in note text use outer `__` instead of `**` when stored. Both render as bold.

Existing tickets are not migrated. Old sections after Notes remain in `description_tail`, outside the parsed `notes` array. Full-body writes through `body`, creation, upload or transfer do not normalize note text.

Every note the daemon writes carries a 4-character `id`, unique within the ticket, which is what `{noteID}` names. A note written before the format carried one is addressed as `#<index>` — its position in `notes` — and acting on it mints a real id in the same write. An id no note carries answers 404.

An empty `author` signs as the daemon's configured [`author`](configuration.md#top-level-fields), and so does an empty reaction `actor`. An author containing `·`, a newline or `**` is rejected with 400: the separator is what holds the byline together.

A `parent` makes the note a reply. One level only: a `parent` naming a note that is itself a reply answers 409 and writes nothing. Deleting a note deletes its replies with it.

Full and compact ticket responses and the SSE `ticket_updated` event include `notes` when present. `GET /api/tickets` omits both notes and body. Each entry is `{id, at, author, author_kind, parent_id, edited, text, reactions}`. `at` is the byline's first field when the full grammar matches; it may be empty. Kontora writes RFC3339 timestamps. For a date-led legacy byline that does not match the full grammar, `at` holds the entire inner text, without an author or stored id. The daemon derives `author_kind` from the configuration. It returns `system` for `kontora`, `agent` for a configured agent name and `human` for other authors. Notes without an author omit this field.

Reactions are stored in `<tickets_dir>/<ticket-id>.notes.json`, never in the ticket body, so the body stays readable to the agent that receives it in a stage prompt. The sidecar is invisible to ticket listing and to the file watcher, a missing one reads as no reactions, and `DELETE /api/tickets/{id}` removes it with the ticket file. A ticket copied without its sidecar keeps its conversation and loses its reactions.

Deleting a note needs no `X-Kontora-Confirm` header. That guard exists for the ticket file, whose deletion is unrecoverable across the whole store.

## Base branch validation

`base_branch` names the branch a ticket's worktree is cut from. See [Base branch](tickets.md#base-branch) for what the field means.

Both `POST /api/tickets` and `PUT /api/tickets/{id}` check the name's format and return 400 with `invalid base branch name` when it is malformed. Only creation checks that the branch exists, and it fails before writing the ticket file. A create request with `"status":"open"` skips that check, because an open ticket is not ready to run. An update accepts a name that resolves to nothing, because the repository at the ticket's `path` can change afterwards; the failure surfaces when the daemon builds the worktree and pauses the ticket.

The format check accepts any valid git branch name, which includes tag-shaped names such as `v1.0`. Restricting the base to real branches happens during resolution, not during format validation.
