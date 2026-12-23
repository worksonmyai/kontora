# Pipelines and runs

A pipeline is either a legacy ordered list of steps or a version 2 workflow
graph. A ticket selects it by name in its `pipeline` frontmatter field.
Legacy steps name stages, agents, and success/failure policies. Graphs use
explicit nodes and edges; YAML list order does not determine execution order.

Both kinds are supported, and `kontora setup` writes legacy pipelines. This
reference calls the second kind a graph. "Workflow" also means a graph:
`workflow-simulate`, `workflow-restart` and `graph_state`
apply only to graphs.

See [Pipelines](https://worksonmyai.github.io/kontora/configuration/#pipelines) for configuration examples.

## Legacy pipelines and graphs

A legacy pipeline is enough for a fixed sequence of agent stages. Use a graph
when a flow needs a shell check such as `npm test`, a loop with a budget,
routing on a review verdict, a durable wait, or a plugin action. A legacy step
only succeeds or fails, so a legacy review stage cannot send work back on a
"changes requested" verdict.

| | Legacy pipeline | Graph |
|---|---|---|
| Order | List order. `on_success: next` runs the next step. | Starts at `entry` and follows configured edges. Agents require `complete`. The `failed` and `blocked` edges are optional. |
| A stage succeeds when | The agent exits 0 within the stage timeout. Activated epic children must also submit a `complete` result. | By default, the agent exits 0 and submits a valid `complete` result. An eligible agent can opt into `completion: exit_code`. |
| Nonzero exit without a provider error | The step's `on_failure`. | After runner checks pass, a valid `complete` result or an allowed exit-code fallback takes `failed` if configured. Otherwise, the visit pauses. A valid `blocked` result takes precedence. |
| Valid `blocked` result | Pauses a supervised run. | After runner checks pass, takes `blocked` if configured. Otherwise, pauses the same visit. |
| Timeout | The step's `on_failure`. | The ticket pauses. |
| Exit 0 without a result or provider error | Success, except for activated epic children. | The visit pauses by default. `completion: exit_code` can take `complete` after a confirmed normal stop and successful safety checks. |
| Eligible Pi output limit or Claude dropped stream | The step's `on_failure`, even on exit 0. | Follows `failed` if configured. Otherwise, the same visit pauses. |
| Automatic retry | `on_failure: retry` with `max_retries`. | A `loop` node on the `failed` edge. |
| Manual retry after a pause | `kontora retry` runs the step again. | `kontora retry` runs the same node again, but is refused at an `end` node. Use `set-stage` to keep the current execution, or `workflow-restart` for a fresh execution at `entry` or at a node selected with `--from NODE`. |
| Route on a review verdict | No. | `verdicts` on the agent node and a `when` condition. |
| Shell checks and conditions | No. | `check` and `condition` nodes. |
| Waits and plugin actions | No. | `wait` and `action` nodes. |
| Ticket `stage` field | The stage name. | The node ID. |
| `skip` and `set-stage` | Yes. | Yes, through the owning daemon. See the [skip routing rules](https://worksonmyai.github.io/kontora/cli/#kontora-skip-ticket_id) and [`set-stage` selection rules](https://worksonmyai.github.io/kontora/cli/#kontora-set-stage-ticket_id-stage_or_node). |
| Annotations and Plannotator rework | Yes. | Refused. |
| `running_status` | Yes. | No. |
| Simulation | No. | `kontora workflow-simulate`. |

To try a graph without changing existing assignments, run
`kontora skills show pipelines 'Migrate a pipeline safely'`.

## Default selection

An ordinary ticket with no pipeline runs standalone: one agent invocation with no configured stages.
It uses the ticket's `agent`, including a project override, or `default_agent` if unset.
An epic has no pipeline. Passive epics never run.
Activated epic supervisors run standalone in their own worktrees.

For ordinary tickets, creation and initialization resolve pipelines in this order:

1. Explicit request, including `none` for standalone execution.
2. Stored nonempty pipeline, during initialization only.
3. Project `epic_child_pipeline`, for a child of any actual epic, passive or agent.
4. Project `pipeline`.
5. Global `default_pipeline`.
6. Standalone execution at creation. If no pipeline resolves, local `init` opens the pipeline picker
   or errors if no pipelines are configured. Pass `--pipeline none` to request standalone execution.

Missing or ordinary-ticket parents do not qualify for the child default.
Kontora writes the result into frontmatter. Config changes, reparenting and
detail-path edits do not replace stored pipelines. Epic activation, Run, and Retry
assign `epic_child_pipeline` to `open` or `todo` children with no recorded run
activity or pending annotation. Kontora resets initialized children to the entry
stage and clears the stage on uninitialized children. Other children keep their
pipelines. Local Move and Plannotator rework do not retarget children. `none` is not
durable provenance: later initialization can fill the blank unless the caller opts
out again.
Agent resolution stays independent.
Raw uploads and daemon startup do not apply defaults.

`epic_child_pipeline` must name a configured pipeline; `none` remains a ticket-level opt-out.
See `kontora skills show pipelines Compatibility` before adding `epic_child_pipeline`.

## Stages

A stage is a named prompt template plus its timeout, model and reasoning
effort. It says *what* an agent should do; the pipeline step says *when* and
*with which agent*.

```yaml
stages:
  code:
    prompt: |
      {{ .Ticket.Description }}
    timeout: 30m
  commit:
    prompt: Stage and commit the changes. Do not push.
    timeout: 5m
    model:
      claude: haiku
      pi: anthropic/claude-haiku-4-5
    effort: low
```

| Field | Description |
|-------|-------------|
| `prompt` | Required. Go template, rendered before it is passed to the agent. |
| `timeout` | Longest time the agent may run, such as `30m` or `1h30m`. |
| `model` | Passed as `--model`, replacing any `--model` in the agent's `args`. One value for every agent, or a map from agent name or agent kind (`claude`, `pi`) to a value. An agent name wins over its kind. |
| `effort` | Reasoning effort, passed as `--effort` to `claude` and `--thinking` to `pi`. It takes the same two forms as `model` and overrides the agent's own `effort`. |
| `plugin_tools` | Map up to eight aliases to read-only tools from API 2 packages. Only Pi graph agent nodes can use them. |

Only `claude` and `pi` take `model` and `effort`. A pipeline step whose stage
resolves either one for another agent fails to load. When a ticket's own
`agent` field picks such an agent, the ticket pauses instead.

To let Pi explain a plugin wait's result, set `plugin_tools: {ci: forge/explain}`
on the stage. Suppose `checks` is the wait and `pass` is its success port. On each
agent node using that stage, set `bindings: {ci: {node: checks, port: pass}}`.
Every path to the agent must take `checks.pass`. The port's result must match
the tool's snapshot contract. Bind each alias exactly once, with no extras.
Aliases match `[a-z][a-z0-9_]{0,39}`. Use `package`, not `path` or bundled scripts.
Legacy steps, `rework`, automations and the assistant cannot select these tools.

Set `web.enabled: true` with a listener reachable over loopback. The effective agent
must be Pi even after a ticket override. Pi exposes `kontora_plugin_ci` only for
that invocation. The tool sees the frozen result and call arguments. Use public
data only: the transcript can include the response. This does not restrict Pi's
other tools. See `kontora skills show plugins 'Explain evidence in Pi'`.

Prompt templates are Go `text/template` with these expressions:

| Expression | Description |
|------------|-------------|
| `{{ .Ticket.ID }}` | Ticket id. |
| `{{ .Ticket.Title }}` | The body's first `# Heading`. |
| `{{ .Ticket.Description }}` | This ticket's body and notes, without its epic's brief. |
| `{{ .Ticket.FilePath }}` | Absolute path to the ticket's markdown file. |
| `{{ .TicketFields.urgency }}` | Untrusted value selected by a graph as `urgency`. Absent fields are omitted. |
| `{{ file "PLAN.md" }}` | Contents of a file, relative to the worktree. |
| `{{ fileOptional "RESULTS.md" }}` | Like `file`, but absent files return empty text. Other read errors fail rendering. |
| `{{ if .Wake }}{{ .Wake.Reason }}{{ end }}` | Guarded wake reason. `.Wake` also has `Output`, `Count`, `Next`, `WaitID`, and optional `Receipt`. |
| `{{ plannotatorReview }}` | Feedback from the last Plannotator code review. |
| `{{ plannotatorAnnotations }}` | Pending Plannotator annotations on the ticket. |

For a child of an epic, Kontora appends the epic id, title and a command to read
its brief. This does not require a template variable and also applies to
standalone and resumed runs. The brief and notes are not inlined; the agent
must read them with `kontora view --body EPIC_ID`. Missing parents and parents
that are not epics add no context. An empty rendered prompt stays empty.

Choose the handoff the next stage needs:

- For files, share the ticket worktree. A plan stage can write `PLAN.md` for
  a later stage to read with `{{ file "PLAN.md" }}`.
- For decisions and findings, use a ticket note. See `kontora skills show cli 'Handoff submission'`.
- For the last executable's evidence in a graph agent prompt, set `handoff: previous`.
  A check can supply a log excerpt. An agent needs an explicit result to supply a summary or verdict.
- For structured data in an API 2 action or wait, bind `previous.outputs` or
  `delivery.commit`. See `kontora skills show pipelines 'Plugin workflow inputs'`.

## Review evidence

A project's `review_evidence: true` enables optional capture. Anyone with board
access can read saved files, even after worktree cleanup. Keep secrets out of
reports and screenshots. Enable collection only where needed. It does not
require every stage to write a report.

For a successful graph agent's `complete` result, Kontora uses local `path`
entries, not URLs:

- The first `outputs.documents` entry with `kind: review` supplies the Markdown.
  Without that marker, Kontora uses a single `.md` or `.markdown` document.
  If there are several, Kontora does not guess.
- All `outputs.artifacts` entries with `media_type: image/png` or a `.png`
  extension supply images. This includes PNGs reported for other purposes.

Limit the report to 64 KiB of UTF-8 Markdown and four PNGs of at most
16,777,216 pixels each. The combined limit is 8 MiB. If the review exceeds a
limit, Kontora skips the review without invalidating otherwise valid outputs.
A report does not replace a required verdict. For legacy runs with
`KONTORA_REVIEW_STAGING_FILE`, see `kontora skills show cli 'kontora publish-review'`.

## Pipeline steps

```yaml
pipelines:
  default:
    - stage: plan
      agent: claude
      on_success: next
      on_failure: retry
      max_retries: 2
    - stage: code
      agent: claude
      on_success: human_review
      on_failure: pause
```

| Field | Required | Values |
|-------|----------|--------|
| `stage` | yes | A stage name from `stages:`. |
| `agent` | yes | An agent name from `agents:`. |
| `on_success` | yes | `next`, `done`, `human_review`, or a custom status. |
| `on_failure` | yes | `retry`, `back`, `pause`, `human_review`, or a custom status. |
| `max_retries` | no | Retry attempts, default 0. Only read when `on_failure: retry`. |
| `running_status` | no | Actual status while the agent runs: `in_progress` by default, or a declared eligible custom status. |
| `final_outcome` | no | Set to `true` to save this run's summary as `final_summary` on terminal success. Cannot be used with `on_success: next`. |

`on_success: next` advances to the next step and sets the ticket back to `todo`
so the scheduler picks it up again. `on_failure: back` returns to the previous
step and is not allowed on the first one. The last step must not have
`on_success: next`.

A stage cannot appear twice in the same pipeline. Other built-ins, legacy
`closed` and reserved policy names are invalid for `running_status`.

For a legacy stage that polls while its agent stays running, declare `statuses: [awaiting_data]` and set
`running_status: awaiting_data` on that step. Keep the polling instructions in its
stage prompt. The daemon claims from `todo`, writes that actual status and its
internal snapshot, then launches the normal agent. The agent keeps its slot and
branch reservation until termination. `timeout: 0s` disables Kontora's stage
timeout, not agent or tool limits. Polling consumes the agent's normal resources.

Success with `on_success: next` queues the following step as `todo`. A custom
`on_success` or `on_failure` still parks work, even in the same column the agent
ran in. Moving into a custom status never starts an agent or selects a stage.
Same-status moves do not stop a run; use Pause.

Reload does not change an active run's captured status. Removing its declaration
leaves a display-only column, not an allowed move destination. Subsequent claims
use current configuration. Restart follows existing recovery and conversation
resume; an interrupted shell sleep does not continue.

See `kontora skills show pipelines Compatibility` before enabling `running_status`.

## Workflow graphs

Author graphs in YAML. Do not edit them through a legacy stage-list editor.
Set `summary_prompt` next to `entry` to override the top-level instructions for
this graph's background summary pass. A blank value inherits the top-level value.

This complete configuration checks tests and permits two repair passes before
parking. Execution is sequential, not parallel fan-out or join.

```yaml
default_pipeline: repair
agents:
  claude: {binary: claude}
stages:
  fix:
    prompt: |
      {{ .Ticket.Description }}
      Fix failing tests. Do NOT commit or push.
    timeout: 30m
pipelines:
  repair:
    version: 2
    entry: tests
    nodes:
      - {id: tests, type: check, command: "go test ./...", timeout: 5m}
      - {id: passed, type: condition, when: {field: exit_code, equals: 0}}
      - {id: budget, type: loop, max: 2}
      - {id: fix-code, type: agent, stage: fix, agent: claude}
      - {id: review, type: end, status: human_review}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: tests, port: pass}, to: passed}
      - {from: {node: tests, port: fail}, to: passed}
      - {from: {node: passed, port: "true"}, to: review}
      - {from: {node: passed, port: "false"}, to: budget}
      - {from: {node: budget, port: repeat}, to: fix-code}
      - {from: {node: budget, port: exhausted}, to: inspect}
      - {from: {node: fix-code, port: complete}, to: tests}
```

`entry` selects the first node. Every required port needs exactly one edge.
Agents require `complete` and accept optional `failed` and `blocked` edges.
Checks require `pass` and accept an optional `fail` edge. An ordinary failure
without `failed` or `fail` pauses the current visit. Retry starts a fresh
invocation of that visit and preserves its incoming handoff and loop counts.
For example, a failed repair pauses at `fix-code`. Budget exhaustion goes to
`inspect`, an end node where Retry is refused.

Condition ports are `"true"`/`"false"`. Loop ports are `repeat`/`exhausted`.
End nodes have no ports and select `done`, `human_review`, `paused`, or a declared
custom parked status. Checks require a nonempty command and positive timeout.
An action takes one of its plugin's declared ports. See
`kontora skills show pipelines 'Plugin actions'`.

Every node has `id` and `type`. Each type accepts only these other fields:

| Type | Fields |
|------|--------|
| `agent` | `stage` names a prompt template and `agent` names a configured agent. Optional `completion: exit_code` allows exit-code completion without a report. Optional `verdicts` declares the allowed verdicts, `wake` permits suspension, `handoff: previous` supplies predecessor evidence, `bindings` supplies snapshots for the stage's `plugin_tools`, and `final_outcome: true` saves the agent's summary when the node ends the pipeline successfully. |
| `artifact` | One offline page. Optional `title`, `template`, `format`, `style`, `runtime`, `prompt`, `timeout`, `agent` and `agent_source`. Set `agent_source: node` to pin `agent` or `agent_source: project` to use the project's `artifact_agent`. See `kontora skills show artifacts`. |
| `check` | `command` runs in the worktree. `timeout` must be positive. |
| `condition` | Exactly one of `when` or a nonblank `command`. Only `command` accepts a `timeout`, which defaults to `1m`. |
| `loop` | A positive `max`. |
| `wait` | `mode: human` or `mode: deployment`, with an optional positive `timeout`. A deployment wait requires `environment`. A plugin wait uses `mode: <plugin-key>/<mode>`, requires a positive `timeout`, and accepts `poll`, `with` and API 2 `inputs` and `bindings`. |
| `action` | `mode: <plugin-key>/<action>`, an optional positive `timeout` that defaults to `60s`, `with` for action settings and API 2 `inputs` and `bindings`. |
| `end` | `status`. |

Graph agents require invocation-bound version 2 results by default, or version 3
with `wake`, even outside epic supervision. After runner checks pass, a valid
`complete` result takes `complete` on exit zero. Nonzero exit uses the `failed`
behavior. If the node declares `verdicts`, a `complete` result must include one.
A review with findings completes with a verdict and does not count as a runner
failure. Checks use observed exit codes. For optional capture of Markdown and
PNGs on opted-in projects, see `kontora skills show pipelines 'Review evidence'`.

An agent node can opt into `completion: exit_code` only without `verdicts` or
`wake`. Kontora refuses to launch it for a child of an activated epic. If the
first result inspection finds no file, Kontora uses the live runner's exit code
only after a confirmed normal stop, successful safety checks, and no observed
pending question. Exit zero takes `complete`; a confirmed normal nonzero exit
uses the `failed` behavior. In tmux, window closure alone does not confirm a
payload exit. Shell statuses `126` and higher are also inconclusive because
they can indicate launch failure or a signal. A clean stop can mean the agent
ended its turn without finishing the work.

A submitted report takes precedence over exit-code fallback. After runner
checks pass, a valid `blocked` result follows the `blocked` edge regardless of
exit code. If there is no edge, the visit pauses. Invalid, unreadable, or
previously observed reports prevent exit-code fallback. So do timeouts,
interruptions, infrastructure errors, and uncertain termination. Recovery cannot
infer an exit result.

An eligible Pi output limit or Claude dropped stream takes `failed` instead of
`complete`, even on exit zero. If `failed` leads to a loop, the loop uses a repeat when one is
available and follows `exhausted` otherwise. Other provider errors pause the
visit. See `kontora skills show pipelines 'Pi output limits'` and
`kontora skills show pipelines 'Claude dropped streams'`.

For unattended runs, set `KONTORA_UNATTENDED: "1"` in `agents.<name>.environment`
before starting the workflow. The agent setting overrides the top-level `environment`.
Only `"1"` enables this mode. Pi blocks `ask_user_question` and `question`.
Other agents rely on the prompt.

In unattended mode, do not ask live questions or wait for replies. Read the
current ticket and notes, including on retry. Choose reversible defaults within
scope. Run all feasible checks and record limitations. Never assume approval
or waive required checks. Finish work that does not depend on the missing input.

If required work still needs an operator decision, save the question and your
recommendation in a ticket note. Report `blocked` with the precise operator
action in `next_step`, even with `completion: exit_code`. End the invocation.
Do not use a timer or probe to poll for an answer. Without a `blocked` edge,
the operator records the answer with `kontora note ID` and runs `kontora retry ID`.
The note alone starts nothing. If `blocked` leads to a human wait, the operator
uses `kontora release` instead of Retry. Neither a paused visit nor an idle
human wait needs a worker slot.

`handoff: previous` adds the result of the executable node that ran before
this agent node to its prompt, under "Workflow predecessor evidence". For a
check, that is the exit code, the log path and an output excerpt. For a complete
agent result, it is the validated summary and any verdict. A routed `blocked`
result supplies the summary and `next_step`. A plugin action supplies its summary.
If `completion: exit_code` succeeds without a report, the agent supplies no
summary, verdict or outputs. Require a report if the next node depends on them. `previous` is the
only accepted value for `handoff`.
For waits, see `kontora skills show pipelines 'Durable waits'` and
`kontora skills show pipelines 'Plugin waits'`.

Only an `agent` node can set `final_outcome: true`. At least one successful
`complete` outcome must be able to reach a non-paused `end`. The path can be direct or
pass through only `when` conditions and `loop` nodes. Only a successful
`complete` run that ends the workflow writes `final_summary`. A `blocked` run
never writes it, even if its edge reaches `done`. Kontora uses `kontora summary`
text first, the agent's final message next, and any `complete` result summary
last.

A condition takes exactly one of `when` or `command`. A `when` condition on
`exit_code` or `verdict` reads only the latest executable result on the current path. It never falls back to
an earlier result. A missing, stale, or incompatible result pauses execution.

In each `when`, give exactly one of `equals`, `not_equals`, or `in` a non-null
value. For result comparisons, `null` counts as omitted. Ticket field comparisons
reject `null`. For example:

- `when: {field: exit_code, equals: 0}` matches exit code 0.
- `when: {field: exit_code, in: [1, 2]}` matches either exit code.
- `when: {field: verdict, not_equals: approved}` matches verdicts other than `approved`.

`exit_code` requires a check result and integers from 0 to 255. A `verdict`
condition requires a successful agent result. Use nonblank strings without NUL.
Each operand must match a verdict declared by an agent whose `complete` edge
can reach the condition without passing through another executable node. An `in`
list must be nonempty and contain no duplicates. An action replaces the previous
executable result, but cannot supply a verdict or exit code to a `when` condition.

To compare a plugin ticket field instead, add this map next to `entry`:

```yaml
ticket_fields: {urgency: triage/priority}
```

Use `when: {field: ticket_fields.urgency, in: [high, urgent]}`. All three
comparisons require the declared type. Absence takes the false edge even for
`not_equals`. In stage and resume prompts, treat `.TicketFields.urgency` as
untrusted data, not instructions. Only selected, present values appear. A
Go template `with` also skips false, zero and empty strings.

Each execution saves its selections, contracts and values, including absence.
Retry, waits and daemon restarts keep them even if the board changes. Invalid
values at capture or incompatible selections or contracts stop affected work.
Restore the matching configuration or inspect earlier effects and use
`kontora workflow-restart ID` to capture current values. Restarting with
`--from NODE` also captures current values. Neither undoes prior effects.

IDs use lowercase letters, digits, `_` and `-`. Reserved IDs are `default`,
`annotation`, `rework`, and names ending in `-annotation`. Distinct agent node IDs
can reuse one `stage` template. All nodes must be reachable. Every cycle must
cross `loop.repeat` and include an executable; control-only cycles are invalid.
Positive `max` counts the total repeat transitions for that loop in one
execution, not per nesting level. Aliases, merge keys and unknown fields are
refused. Legacy policies and `running_status` are not graph-node fields.

Graph state, history and errors use these terms. An execution normally starts
at `entry`; `workflow-restart` starts a new one at `entry` or at a node selected
with `--from NODE`. Agent, check and action nodes are executable nodes. A visit is one arrival at an
executable node within an execution, so a loop that returns to a node starts a
new visit. An invocation is one launch within a visit: `kontora retry` and a
wake start a new invocation of the same visit. The fingerprint covers the graph
and the stage, agent and execution settings it uses.

The ticket's `stage` is the node ID. `graph_state` holds execution identity,
revision, fingerprint, visit identity, loop counts, last result and transition
trace. When the effective definition changes, the next pickup continues the
execution at its saved node under the new definition. It pauses if that node,
a loop count or the last result no longer fits the graph. A saved wait, frozen
action inputs or saved plugin results also prevent adoption. Restore the matching
definition or inspect the effects before restarting. `summary_prompt` and
`final_outcome` do not affect the fingerprint. Do not edit or clear graph state to bypass recovery.

- `kontora retry ID` repeats the same executable visit with a fresh invocation.
  Execution identity, visit identity and loop counts stay unchanged. Retry is
  refused at an `end` node.
- `kontora workflow-restart ID` requires the daemon. It creates a new execution
  at entry with fresh visit and loop counters. History, sidecar numbering and
  the worktree stay intact. It does not change the pipeline name or undo earlier
  effects.
- `kontora workflow-restart --from NODE ID` starts a new execution at `NODE`
  under the current graph. Earlier nodes are not marked complete. The selected
  node is recorded in `graph_state.start_node`, and the old execution is retained.
  If the first node to run is an agent with `handoff: previous`, the preview
  warns that there is no earlier output to pass. The daemon requires a saved
  execution and refuses any current wait (even if disarmed), continuation,
  running probe or pending recovery record. Every path to a node with plugin
  `bindings` must take each required producer port in the new execution.
  See `kontora skills show cli 'kontora workflow-restart'` for target restrictions.
- `kontora set-stage ID NODE` selects an executable node without queueing work.
  Only selecting the current executable visit is a no-op. Any other selection
  creates a new visit in the same execution, even if the graph visited that node
  before. Loop counts stay unchanged.
- `kontora skip ID` follows `complete` for agents and `pass` for checks. All ports
  of an action or condition must lead to the same node. The destination must be
  executable or an `end`. Otherwise, use `set-stage`.
- Both overrides require the owning daemon and stopped work. Pause an armed
  wait to disarm it. An override that changes the node retires the wait and
  keeps its evidence. A new selection cannot reuse earlier plugin results or
  start at an action with `bindings`. Inspect nodes and the saved cursor with `kontora view ID`
  or `kontora view --json ID`.

On daemon restart, Kontora reapplies saved transitions. If a node was
interrupted, Kontora can requeue the same visit after it confirms the prior
launch stopped or never started. Claude and Pi can resume the saved conversation.

If shutdown interrupts an agent and cannot confirm the stop, Kontora checks the
tmux window recorded for that invocation after restart. The visit stays in
progress until Kontora confirms the window is gone. Kontora can then requeue the
visit. A saved `blocked` result or an unreadable or invalid result file still
pauses the ticket. An unconfirmed stop without a recorded window also pauses
the ticket.

Operator pauses stay in effect. Timeouts, unconfirmed stops of checks, actions
or hooks, and interrupted finalization without a saved transition still pause.
Recovery can repeat unfinished checks, plugin actions, and start hooks.

If you move a graph ticket while an agent, check, or action node is running,
the node stops without applying a result. After a confirmed stop, `last_error`
explains the move unless you paused or closed the ticket. If a file edit changes
execution fields while one of these nodes is running, Kontora pauses the ticket
after the stop and names the fields in `last_error`. Restore the previous values
before retrying.

The daemon handles cleanup for Retry, Run again, and restart at entry. For an
`open` graph ticket with a stopped invocation, Run, the setup form, and
`kontora move ID todo` apply the same check before saving. If prior work is still
active or termination is uncertain, the daemon reports the blocker and
refuses replacement. A missing tmux window alone does not prove that detached
processes stopped. Offline CLI retry cannot clear interrupted executions. Use
the dashboard or a daemon-backed CLI retry.

History's `workflow_execution_id` and `node_visit_id` distinguish intentional
loop visits and new executions from failure retries. A positive run index alone
is not a graph retry. First-pass quality uses graph visits, retaining legacy
stage-pair accounting for legacy rows. Failed runs still cost tokens; annotation
rows contribute spend but not stage quality.

Graphs refuse annotations and Plannotator rework, and epic supervisors cannot
use graphs. Recovery does not promise exactly-once shell or
hook effects, host-power-loss durability, or arbitrary detached-process containment.
Graph participation grants no commit or publication authority.
See `kontora skills show pipelines Compatibility` before enabling graphs or
adding `not_equals` or `in` to a graph.

## Starter graph and offline simulation

Preview the opt-in starter graph with `kontora setup --recipe implement-test-review`.

Implementation leads to tests. A passing check leads to a fresh review. A
repairable failure takes the loop, which can enter `repair` twice per execution.
Retrying the same visit does not spend another repeat. A normally completed
check with an exit other than `0` or `1`, an accepted agent failure,
`changes_requested`, repair-budget exhaustion, or wait timeout routes to
`inspection` (`paused`). Ordinary Retry cannot leave an end node. Launch errors,
interruptions, and invalid agent reports can pause at the current visit.

An `approved` verdict parks the ticket at a 24-hour human wait, blocking
dependents. **Release wait** continues to `handoff` (`human_review`), resolving
the dependency and keeping the worktree. Neither the verdict nor release
approves a specific diff or permits publication. Prompts prohibit commits,
pushes, and PRs; they do not isolate the filesystem.

Before merging, simulate or preflight with `--recipe`. Save this scenario as
`scenario.json`:

```json
[
  {"node": "implement"},
  {"node": "tests", "exit_code": 1},
  {"node": "repair"},
  {"node": "tests", "exit_code": 0},
  {"node": "review", "verdict": "approved"},
  {"node": "release", "wait": "released"}
]
```

```sh
kontora workflow-simulate --recipe implement-test-review --scenario scenario.json
kontora workflow-simulate --recipe implement-test-review --preflight
```

The scenario should end at `handoff` without starting anything. Preflight checks
reachable condition inputs using representative shell exit codes, agent verdicts
that fit in a result file, ordinary agent failures, configured `blocked` edges,
declared wait outcomes, and plugin action ports. An ordinary failure without
`failed` or `fail` is an accepted pause in both modes.
It keeps the preceding result through waits and reports witnesses for incompatible
inputs. It warns when a reached condition never takes one of its branches.
It also shows a witness when a deployment wait or a plugin wait that needs
`worktree`, `commit` or `delivery.commit` can be reached before an agent, check or action completes.
Preflight assumes each earlier wait can release or time out. It does not look
for a checkout. At runtime, an existing checkout can let the wait start; it does
not release the wait. The checkout warning does not fail the command.
If work remains when the step budget is exhausted, preflight reports
`inconclusive` and omits untaken-branch warnings. Neither mode reads tickets or
validates actual commands or release authority.

For API 2 plugins, preflight lists the source node and port for each entry in
`bindings`. Use `--scenario` to check synthetic `data` or model a missing result. See
`kontora skills show pipelines 'Plugin workflow inputs'`.

To install the recipe, merge the YAML under `stages:` and `pipelines:` and set
the agent on all three agent nodes. Replace `exit 2` on `tests` and
`YOUR_TEST_COMMAND` in the repair prompt with the same trusted test command.
Use `0` for pass, `1` only for repairable test failures, and another nonzero exit
for other failures. After merging, preflight with `--config FILE --pipeline NAME`:

```sh
kontora workflow-simulate --config /path/to/config.yaml --pipeline implement-test-review --preflight
```

Verify the real test command separately; neither mode runs it. Create a draft
with `kontora new --status open --pipeline implement-test-review "TITLE"`.

## Convert a legacy pipeline to a graph

Use `entry` for the first stage and `complete` edges for `on_success: next`.
Use an `end` node for `done`, `human_review`, or a custom parked status.

- For `on_failure: pause` or `retry` with `max_retries` omitted or zero, omit
  `failed`. Retry can then run the same visit.
- For `on_failure: human_review` or a custom status, route `failed` to an end
  with that status. Retry cannot leave an end node, even if its status is `paused`.
- For a positive `max_retries`, route `failed` to a loop. Return to the agent
  on `repeat` and choose an `exhausted` destination. The loop counts repeats
  across the execution. Legacy `back` is unbounded, unlike a graph loop.

Graph timeouts pause the current visit without taking `failed`. Graphs refuse
annotations and Plannotator rework and do not support custom running columns
(`running_status`). See `kontora skills show pipelines 'Workflow graphs'` for
report requirements and the opt-in `completion: exit_code` mode.

## Migrate a pipeline safely

See the [migration guide](https://worksonmyai.github.io/kontora/workflow-migration/)
for a before-and-after example that keeps the stage order.

1. Add the graph under a new name. Keep the legacy definition and its stages
   and agents. Leave the defaults unchanged for the trial.
2. Run `kontora workflow-simulate --config FILE --pipeline NAME --preflight` on
   the candidate config. An ordinary failure with no failure edge is an accepted
   pause. Preflight does not read tickets, run commands, validate prompts, or
   prove results, runtime behavior, or release authority. Inconclusive means
   the exploration did not finish.
3. Choose where to run the trial. Use a test repository for either option.

   - Live-board pilot: Upgrade the daemon and clients that share the board.
     Apply the candidate config to the existing daemon and confirm it reloaded.
     Keep the defaults unchanged. Use the dashboard or pass the live daemon's
     config explicitly to each local command. If the daemon uses a different
     store or port than the config lists, use the dashboard.
   - Standalone scratch trial: Save a separate config in a fresh directory.
     Set `tickets_dir`, `logs_dir`, and `worktrees_dir` to separate absolute
     paths under that directory. Leave `secondary_tickets_dirs` unset. Use an
     unused `tmux_session` and keep the web server enabled on an unused
     loopback port. In both terminals, run
     `unset KONTORA_TICKETS_DIR TICKETS_DIR KONTORA_URL`. Do not pass
     `--tickets-dir` or `--url`. Use the same explicit `--config FILE` for
     every command, from preflight and `kontora start` to draft creation,
     inspection, and `kontora run`.

   For local commands, clear the overrides listed above. Create one draft
   with `kontora new --config FILE --status open --pipeline NAME "Trial"`.
   Inspect the draft, run it explicitly, and check the transitions, pause
   reasons, and worktree. Stop the scratch daemon when you finish.
4. After the live-board pilot, point `default_pipeline` or the project's `pipeline` to the graph for new
   assignments. Old tickets, including scheduled tickets, keep their stored
   names. Epic activation, Run, and Retry can retarget `open` or `todo` children
   without recorded run activity or a pending annotation via `epic_child_pipeline`.
   Activated epic children still need reports and cannot run exit-code nodes.
5. Roll back by restoring the old defaults. Keep both definitions so tickets
   already assigned to either name can still run or retry.

Live reload refuses a same-name format change, even for an unused name. Settings
refuses before writing the file. If you wrote the rejected file outside Settings,
restore it before restarting. A cold start has no previous config to compare.
It can report graph state saved under a list. For a graph ticket without
`graph_state`, it can report a nonempty stage that differs from `entry`. A
mismatched open scheduled ticket keeps its schedule and cursor and does not
queue. An empty or matching stage without `graph_state` cannot identify the
previous format and can start at the graph entry.

A pipeline-only edit cannot move incompatible saved state. Use `kontora init --pipeline`
for an uninitialized draft without saved execution or schedule state, or create a
new draft. Do not edit the cursor or `graph_state` by hand. `workflow-restart`
starts a fresh execution under the current graph name. It does not migrate names
or undo prior effects.

With `KONTORA_UNATTENDED=1`, follow the unattended instructions in
`kontora skills show pipelines 'Workflow graphs'`. Otherwise, if a reply could
unblock required work, ask one concrete question through an enabled live tool
and wait within the stage deadline. Only live Pi questions
from enabled tools can appear on the board. Kontora does not install a question
tool or infer a reply from the marker. It does not promise Claude or headless
question detection. A live question occupies a worker slot and is not a durable
workflow wait. A timeout with an observed open question pauses the visit and
names the question or tool. The daemon logs `Pi question timing` with cumulative
`waiting` and `active` durations for each interactive Pi stage invocation.
Overlapping questions count once. Shutdown can clear the marker before Kontora reads
it. If there is no reply channel or the obstacle remains, report `blocked` with
`next_step` in either completion mode.

## Plugin actions

Use `type: action` in a version 2 graph. The `mode` is the configured plugin key
and declared action name, separated by `/`. Put any required settings in `with`.
Omit `timeout` for `60s`, or set a positive duration.

For example, if `ci/package` declares `uploaded` and `review`:

```yaml
nodes:
  - {id: package, type: action, mode: ci/package}
  - {id: finish, type: end, status: done}
  - {id: inspect, type: end, status: paused}
edges:
  - {from: {node: package, port: uploaded}, to: finish}
  - {from: {node: package, port: review}, to: inspect}
```

Add one edge for each declared port. There is no automatic `timeout` edge.
The callback uses one worker slot and can change external state. If it errors
or times out, the ticket pauses without taking an edge. Inspect the action's
effects before retrying. Retry only if repeating the action is safe. The daemon
keeps the launch reserved if it cannot confirm the action stopped. A later agent
with `handoff: previous` can receive the accepted action summary.

Supply `{"node":"package","port":"uploaded"}` in a simulation. Preflight explores
each action port. Neither mode calls the action. For API 2 evidence, see
`kontora skills show pipelines 'Plugin workflow inputs'`.

## Plugin workflow inputs

On an API 2 action or wait, `inputs` selects a subset of the mode's declared
bindings. Omit it for none. Do not use an empty list, duplicates or both commit
sources. This list is separate from ticket inputs, `with` and `handoff`.

```yaml
- {id: checks, type: wait, mode: ci/checks, inputs: [delivery.commit], timeout: 1h}
```

- `worktree` passes the checkout path, not a copy of the files.
- `commit` freezes checkout HEAD at entry.
- `delivery.commit` freezes the preceding executable's reported PR head or
  commit. Kontora checks the repository, branch and ancestry. It never falls
  back to HEAD. Both sources supply `input.commit` and require a checkout.
- `previous.outputs` passes the preceding executable's accepted report as
  `input.previous_outputs`. A wait or condition does not become the producer.

Start at or before the producer. `skip` and `set-stage` cannot create a new
visit at an action that needs a preceding report. A `check` or an action
without outputs replaces the producer and leaves no report to bind.
Supply `outputs` on the producing agent or action event in a simulation.
Preflight can flag an unsuitable path but cannot verify a real report.
The daemon matches execution, fingerprint,
node, visit and invocation. Missing evidence pauses progress before the callback;
older runs and imported history do not qualify. Changing bindings changes the
graph fingerprint. Retry and restart of the daemon keep the frozen evidence.

An accepted action saves `outputs` in run history. A completed probe saves them
on the accepted wait transition. `output` is diagnostic text. Late probes and
manual releases publish no outputs. Inspect the saved evidence before release;
do not infer permission to push or deploy from a report.

For Lua, a fixture and a complete graph, run `kontora skills show plugins 'Test a workflow action'`.

Use `bindings` to select named results from earlier plugin actions or waits.
For a Pi agent node, the binding names must match the stage's `plugin_tools`
aliases. See `kontora skills show pipelines Stages`.
For example, the [release graph](https://worksonmyai.github.io/kontora/plugin-development/#configure-a-simulated-release)
passes two results to one action:

```yaml
- id: deploy
  type: action
  mode: release/deploy
  bindings:
    checks: {node: ci, port: pass}
    approval: {node: approve, port: approved}
```

The producer declares `produces` by port. The consumer declares `accepts` by
binding name. The versions and fields must match. Limit `data` to 32 KiB per
result and 64 KiB across all bindings at one node. The deployment action reads
`input.bindings.checks` and `input.bindings.approval`. Kontora freezes both
results at entry. Retry and daemon restart keep the same results. A refresh
of a live check cannot replace them.

In a scenario, supply `data` on the producer event, for example:

```json
{"node":"approve", "wait":"approved", "data":{
  "commit":"0123456789abcdef0123456789abcdef01234567", "expires":4102444800, "wait_id":"wait-3"}}
```

For an action, use `port` instead of `wait`. The trace identifies the selected
run or wait without printing `data`. To simulate a manual release, omit `data`
and end the scenario at that event. If the next node requires the result,
Kontora pauses before calling the plugin. A later loop cannot reuse an older
result when the latest producer supplies none. Preflight assumes each producer
can supply valid data. Neither mode calls the action or probe.

## Command conditions

For example, route to review if `CHANGELOG.md` is nonempty:

```yaml
- {id: has-notes, type: condition, command: "test -s CHANGELOG.md", timeout: 15s}
```

A fresh execution cannot reach a command condition before running an agent,
check, or action. Before the first executable node, validation follows only a
loop's `repeat` edge. A command condition is a control node. It does not satisfy
the executable requirement for cycles.

Add one `"true"` edge and one `"false"` edge. On a `condition` node, `timeout` is
valid only with `command`. Omit it for `1m`, or set a positive duration.

The daemon runs `/bin/sh -c` in the existing ticket worktree, using one worker
slot. Exit `0` takes `"true"`; exit `1` takes `"false"`. Other exits, timeouts, and
runner errors pause the ticket at the condition.

The command runs with daemon permissions and no agent sandbox such as `nono`.
Use only trusted commands that never change anything. Keep the script outside
the worktree. It still runs with daemon permissions and can read
repository-controlled files. Even read-only Git commands read the repository's
`.git/config`.

The command preserves the producer result and handoff, including after a wait
release. The evaluation adds no run history row. When evaluation itself takes
the graph to an `end`, it does not start a final summary. Output goes to
`<logs_dir>/<id>/conditions/<node>.<evaluation_id>.log`.

Retry reruns the condition, not the preceding executable. A workflow restart can
reach it again. At startup, the daemon uses `<logs_dir>/<id>/workflow-condition.json`
to replay saved results or requeue an interrupted evaluation after confirming
termination. Keep the journal. Use the dashboard or a daemon-backed CLI retry
for a paused condition. The daemon checks the journal before retrying and refuses
replacement if it cannot confirm termination.

See `kontora skills show cli 'Command condition environment'` for variables.
Simulation takes a condition event with only `node` and `exit_code`. Preflight
explores `0` and `1`. Neither mode runs the command.

## Durable waits

Waits are graph-only. Legacy lists, automations and epic supervisors cannot use them.
An agent node can set `wake: {max: 12, check_timeout: 60s}`.
`max` is required and positive, per executable visit; it counts wakes, not polls.
Omitted or zero `check_timeout` uses `60s`; negative values are invalid.
The invocation publishes result v3 `waiting`, with summary, continuation instructions and a typed wait.
Use `kontora wait` or Pi's `kontora_wait`; see `kontora skills show cli 'kontora wait'`.
The daemon commits suspension after successful execution, confirmed termination and required hooks.
The same node and visit remain current; suspension follows no completion edge.

Declared waits stop between nodes. Merge these nodes and edges into your graph:

```yaml
nodes:
  - {id: approval, type: wait, mode: human, timeout: 24h}
  - {id: deploy, type: wait, mode: deployment, environment: production, timeout: 168h}
  - {id: finished, type: end, status: done}
  - {id: inspect, type: end, status: paused}
edges:
  - {from: {node: approval, port: released}, to: deploy}
  - {from: {node: approval, port: timeout}, to: inspect}
  - {from: {node: deploy, port: released}, to: finished}
  - {from: {node: deploy, port: timeout}, to: inspect}
```

For human and deployment waits, add one `released` edge. Add one `timeout` edge
if the wait has a positive timeout. For plugin waits, see
`kontora skills show pipelines 'Plugin waits'`.
Omitted or zero timeout has no deadline or timeout edge. Negative values are invalid.
Human waits cannot set `environment`; deployment waits require it.
Use Go durations (`168h`, not `7d`). Declared waits create no executable visit or agent history row.
Release or timeout preserves the preceding executable result for conditions.
Registration uses no execution slot. A deployment wait requires an existing
worktree. The daemon records its repository identity and `HEAD` commit at registration.

A detached `HEAD` can prevent Kontora from registering a deployment wait after
an agent stage completes. If registration fails, the ticket pauses at the deployment
node. Kontora saves the cause in `last_error` and keeps the completed run and its
outputs in `history`. It records no wait or required commit.

Restore the expected branch in the ticket's worktree, then send `kontora retry ID`
to the running daemon. The daemon verifies the checkout and registers the wait for
its `HEAD` commit without rerunning the agent. Neither offline retry nor
`kontora move ID todo` can register the wait.

Idle waits consume no slot. Agent-requested shell probes run `/bin/sh -c` in the retained worktree,
sharing ordinary worker capacity without an LLM call:

| Probe result | Action |
|--------------|--------|
| Exit `0` | Wake with `ready`. |
| Exit `1` | Schedule another poll from completion time. |
| Other exit, confirmed timeout or runner failure | Wake with `error`. |
| Overall deadline reached | Wake with `deadline`; deadline wins over late results. |
| Uncertain termination | Block replacement until the daemon confirms the probe stopped. |

Timer waits wake with `timer`. Missed polls are not replayed. Capacity can delay probes,
but timer/deadline reconciliation needs no slot. Output keeps a UTF-8-safe excerpt up to 16 KiB,
a truncation flag and a log reference. Commands must be trusted and idempotent;
daemon permissions apply, and a worktree is not a sandbox.

A wake starts a fresh invocation of the same executable visit without failure retry or loop consumption.
See `kontora skills show config 'Durable waits'` for wake template data.

See `kontora skills show tickets 'Durable workflow waits'` for ticket status and controls.
Subscribe to `paused` for parking notifications. A `paused` notification includes wait details when the ticket has a wait.
Same-status changes do not send notifications, and a wake has no dedicated notification.
`waiting` is for live Pi questions.
The API exposes wait kind, phase, deadline, next poll, wake allowance and diagnostics.
The dashboard and TUI show release instructions.

Retry re-arms an eligible wait only after the daemon confirms that any prior
probe stopped. A cancelled wait stays cancelled. An elapsed deadline does not
bypass the termination check.

Branch reservations survive parking and queued continuation. Changed/missing worktrees block progress;
Kontora does not silently recreate them. Queued continuations survive restarts and dependency blocking,
even with `auto_pick_up: false`. Dependencies and ownership still apply.
A config mismatch blocks wait progress without resetting the saved wake time, deadline, or next poll time.
Restore the matching config and retry if Kontora paused the wait or continuation.
To use the new config, inspect the saved state and explicitly restart the workflow.

Human release requires inspected execution/wait identity, revision, request ID and reason.
Deployment release requires repository, exact environment, full deployed commit and event ID.
Both are daemon-only. Plugin waits use an explicit port. See
`kontora skills show cli 'kontora release'` for flags and matching rules.

Keep ticket state, invocation/finalization journals and `<logs_dir>/<ticket>/workflow-probe.json` for recovery.
`<logs_dir>/<ticket>/workflow-control.json` freezes a released or timed-out control wait before the ticket update.
Probe logs are `<logs_dir>/<ticket>/waits/<wait-id>/<poll-id>.log`.
Receipts and application journals live under `<tickets_dir>/.workflow-events/`, outside logs and reserved `.kontora`.
Receipts have no automatic expiry. Do not discard recovery journals as disposable output.

Waiting history uses `run_outcome: waiting`, retaining `next_step`, wait/wake evidence and continuation provenance.
It contributes run totals, time and tokens, but not success, failure, unverified or first-pass judgments.
Intentional continuation is not a failure retry. Declared waits and probes add no agent run rows.

Recovery covers daemon-process restarts. See `kontora skills show pipelines 'Workflow graphs'` for recovery limits.
See `kontora skills show pipelines Compatibility` before enabling waits.

## Plugin waits

Use `type: wait`, `mode: <plugin-key>/<mode>`, and a positive `timeout` in a
version 2 graph. `poll` can override the mode's default and must meet its
minimum. Put mode settings in `with`. Omit `with` only if no settings are
required. Add one edge per declared outcome and one `timeout` edge.

For example, enable `plugins: {github: {}}` and use
`{id: ci, type: wait, mode: github/checks, timeout: 2h, poll: 2m}`. Add edges for
`pass`, `fail`, and `timeout`. Use this mode only if an authorized step has
already pushed the ticket worktree's HEAD before the wait.
The script uses `gh` authentication from the daemon's account and environment.
Set `with.repo` to `[HOST/]OWNER/REPO` if `gh repo view` would select the wrong
repository. `with.ignore` lists exact check names and status contexts.
`with.no_checks` accepts `wait` (default), `pass`, or `fail`. The minimum poll
interval is `30s`. The script only checks what GitHub reports. It does not
wait for expected checks to appear or verify branch protection.

For the preceding executable's delivery commit instead of HEAD, use
`with: {commit_source: delivery, repo: github.com/OWNER/REPO}` on `github/checks`.
For API 2 bindings, see `kontora skills show pipelines 'Plugin workflow inputs'`.

Plugin probes use no agent slot. A temporary error is
recorded as `probe_error` and retried. A permanent error pauses the ticket.
At the deadline, Kontora takes `timeout` only if the last recorded probe finished
before the deadline and returned without error. Otherwise Kontora pauses the
ticket. After the deadline, retry can only take `timeout` and cannot run another
probe. Let any saved transition or accepted release finish before deciding. If
no probe result was recorded or the last probe returned an error, retry cannot
rearm the wait. `workflow-restart` starts at entry by default and can repeat earlier actions.
To release a pending, armed plugin wait, use `kontora release --port PORT` with
the inspected identity. See `kontora skills show cli 'kontora release'`.

Changing the wait node's `mode`, `timeout`, `poll`, `with`, `inputs` or `bindings`
changes the graph fingerprint. For nodes that supply or consume a binding,
Kontora includes the contracts and package identities. An unbound wait alone
does not include script contents or plugin-level settings. An action in the
graph includes its plugin configuration.
For a new wait mode, see `kontora skills show plugins 'Build an API 2 package'`
and `kontora skills show plugins 'Callback inputs'`.

## What a run is

For legacy pipelines, one run is one agent process for one stage of one ticket,
started in the ticket's git worktree, in a detached tmux window. Graph executable
runs can be agent calls, shell checks, or plugin actions. Both retries and intentional visits
produce history rows; the run number counts rows within the node or stage,
not failures.

The daemon runs at most `max_concurrent_agents` workers at once. Epic supervisors
use a separate `max_concurrent_epic_supervisors` pool, default `4`. This allows
four additional agent processes. The queue takes `todo` kontora tickets whose
deps are closed, oldest `created` first among tickets whose pool has capacity.
Unconfirmed termination retains the reservation in the pool that started it.

Activate an epic explicitly with `kontora run EPIC_ID` or init with `--status todo`.
The epic and children must share one Git repository. The epic's project must set
`epic_child_pipeline`. Children run in their own branches and worktrees. Pausing
the epic stops only its supervisor.
A complete supervisor result with clean execution, confirmed termination, and
successful final validation goes to `human_review`; Plannotator feedback starts
supervisor rework. The epic records supervisor history, logs, activity and sessions.
See `kontora skills show tickets "Epic supervision"` for Git and approval limits,
and `kontora skills show tickets Compatibility` before activation.

An assistant chat turn is not a run: it is a headless process, takes no
concurrency slot, and belongs to no ticket.

## Moving a ticket by hand

See `kontora skills show tickets "Epic supervision"` for supervisor workflow rules.

For legacy pipelines, the following commands remain available to ordinary operators.
Graph controls and refusals are described above:

- `kontora skip ID` — intermediate skip sets the next stage to `todo`.
  Final skip marks the ticket done without recording a successful run.
- `kontora set-stage ID STAGE` — select a named pipeline stage without retrying.
  Status and attempt stay unchanged; a `todo` ticket remains eligible for pickup.
- `kontora retry ID` — reset an initialized ticket to `todo` with the attempt
  counter cleared. Refused for active execution, `todo`, `archived`, and passive epics.
  Use it to prepare a `paused` ticket to run again.
- `kontora pause ID` — stop the running agent and park the ticket in `paused`.
- `kontora run ID` — enqueue an `open` or `todo` ticket.

Daemon/API retry and skip queue dependency-ready work even with `auto_pick_up: false`.
Offline CLI retry and local legacy skip only update the ticket file. If automatic
pickup is off, use `kontora run TICKET_ID` after an eligible offline retry or an
intermediate local legacy skip. Offline retry cannot clear interrupted executions.
Use the dashboard or a daemon-backed CLI retry.

`skip` and `set-stage` require a pipeline and stopped execution. Pause first,
wait for termination, and close any active Plannotator review. A persisted
`paused` status does not prove teardown finished. Local legacy skip does not
use the daemon API. It refuses if a launch is still reserved or the running
daemon may still own the execution. Local legacy `set-stage` can use the verified
daemon API to check whether a stage change is safe without queueing.

## Where the files are

Defaults; the config can move all three.

| What | Path |
|------|------|
| Tickets | `~/.kontora/tickets/<id>.md` |
| Worktrees | `~/.kontora/worktrees/<repo>/<id>/` |
| Stage log | `~/.kontora/logs/<id>/<stage>.log` |
| Activity sidecar | `~/.kontora/logs/<id>/<stage>.<run>.events.json` |
| Hook output | `~/.kontora/logs/<id>/hooks/hooks.log` |
| Assistant chats | `~/.kontora/logs/assistant/<chat-id>/` |

`kontora logs ID` prints the stage log and `kontora activity ID` the structured
transcript. `kontora sessions ID` prints the paths themselves, including the
agent's own session JSONL, which for claude lives under `~/.claude/projects/`
and not under `logs_dir`.

Legacy runs overwrite `<stage>.log`, so it holds only the newest one.
Graph logs retain `<node>.<visit-id>.<invocation-id>.log`, with older visit-log fallback.
The activity sidecar is per run.

Live raw stage logs captured through tmux keep at most 16 MiB per file.
Existing bytes count toward the limit; capture truncates an oversized raw log to 16 MiB when it opens the file.
Kontora drains further terminal output without writing it, including after a capture file error.
Raw-only agents scan configured failure patterns across the full current attempt independently of retained display bytes, including retries.
A successful exit waits for that result; missing or incomplete scans fail the run. Structured-session error detection is unchanged.
The limit does not cap structured session JSONL, activity sidecars, or logs materialized from session records after the agent exits.

## Legacy failures

A stage fails when the agent exits non-zero or exceeds the stage timeout.
`last_error` on the ticket holds the reason. What happens next is the step's
`on_failure`.

After a clean exit, Kontora also checks for provider errors and matches against
`failure_patterns`. These normally pause the ticket before pipeline evaluation,
without consuming a retry. Kontora adds the reason as a system note. An eligible
Pi output limit or Claude dropped stream applies `on_failure` instead. See
`kontora skills show pipelines 'Pi output limits'` and
`kontora skills show pipelines 'Claude dropped streams'`.

Session-backed runs match `failure_patterns` against assistant text only. If the
run writes no session file, Kontora does not match patterns against its raw output.

After a daemon restart, unsupervised work returns to `todo` only after Kontora
confirms the previous launch stopped or never started. For `claude` and `pi`,
the run can resume the interrupted conversation. A resumed run gets
`resume_prompt` instead of the stage prompt, so the agent can continue its work.
Supervised work first follows the reconciliation rules below.

## Pi output limits

On exit `0`, check the final Pi assistant message from this invocation. Kontora
requires a valid timestamp, `stopReason: "length"` and a `content` array that
is empty or contains only thinking and blank text. Partial text, a `toolCall`,
missing or malformed content, or a later successful reply rules out this failure.

The stop and report checks in `kontora skills show pipelines 'Claude dropped streams'`
also apply here. A matching `failure_patterns` rule still pauses the ticket.
Eligible list steps apply `on_failure`. Graph agents follow `failed` or pause on
the same visit if the edge is absent. Nonzero exits, standalone runs, annotations,
supervisor turns and automations keep their usual behavior.

## Claude dropped streams

Kontora can apply the pipeline's failure policy when Claude loses its connection
before submitting a report. The final Claude assistant entry must have a
timestamp from the current invocation and match the error in
[issue #239](https://github.com/worksonmyai/kontora/issues/239):

- `isApiErrorMessage: true`
- `apiError: connection_failed`
- At least one of `apiErrorParams.connection: network` or `streamCutCause: stale_connection`

A later successful reply in the same invocation rules out the earlier error.
Standalone runs, including epic supervisors, still pause on provider errors. Other provider
errors and independent `failure_patterns` matches also still pause.

All of these checks must pass:

- The live runner confirms that the pipeline agent's process group or tmux window stopped.
- The attempt was not interrupted or already forced to pause. No question is pending.
- The report file is absent. If the runner or checkpoint controller saw it earlier,
  the attempt does not qualify.
- For a `completion: exit_code` node, the runner also confirms a normal exit.

A missing required report on its own still pauses with a protocol error. An
invalid or unreadable report cannot trigger the exception. A report that
conflicts with the provider failure cannot turn the attempt into a success.
An uncertain stop keeps the reservation and prevents a replacement launch.

Ordinary and supervised list steps apply `on_failure`. Graph agents follow
`failed` or pause at the same visit if there is no edge. History records a failed
outcome and the provider reason even if Claude exited `0`. A retry reuses the
worktree and starts another invocation. Kontora does not promise to resume the
conversation. Recovery never infers eligibility. Replay of a saved transition
does not spend another retry or loop repeat.

## Supervised results and recovery

Activated epic supervisors and their children must submit a result allowed by
the current invocation, including on child rework. Supervisors use `yield`,
`complete` or `blocked`. Supervised list steps and graph agents can report
`failed` to apply the stage’s failure policy even on exit 0. Use `blocked`
when you need intervention. Scope comes from actual
membership, not display order or whether the supervisor is running, and is
snapshotted for recovery. Non-graph unrelated tickets and passive-epic children,
annotations, and assistant-only runs retain their existing result requirements.
Graph agents require version 2 results by default, or version 3 with `wake`.
See `kontora skills show pipelines 'Workflow graphs'` for the limited
`completion: exit_code` fallback. Instructions for local authority, results,
questions, and hard failures apply to fresh, resumed, and rework runs even with
a custom `system_prompt`. Kontora does not change stored pipelines or review stages. See `kontora skills show cli 'kontora result'` for the
schema, environment, CLI and native tool.

A `complete` report means the current stage's work is complete. It does not
mean the whole ticket is accepted. A clean runner exit with an invalid required
report pauses the stage with a protocol error. A missing required report does
as well, unless a live pipeline agent meets the checks in
`kontora skills show pipelines 'Pi output limits'` or
`kontora skills show pipelines 'Claude dropped streams'`.
After runner checks pass, a graph agent's `blocked` result follows its
configured `blocked` edge or pauses the same visit if there is no edge. In a
non-graph supervised run, a `blocked` result pauses the stage. A pause in these
cases preserves the worktree and retry count and does not enter pipeline `retry`
or `back` policies. Complete cannot override execution or provider failures,
hooks, or epic child checks. An early `blocked` result prevents resume-to-fresh
fallback. Each physical launch gets a fresh invocation identity.

The daemon persists active invocation metadata before launch independently of
optional conversation resume records. Startup and stale-self-claim recovery
reconcile the recorded scope, report, and finalization before replacement:

- Confirm termination first. If uncertain, retain the reservation and prevent
  branch reuse; failed cleanup or persistence must not enqueue work. A missing
  tmux window is not proof that arbitrary detached descendants stopped.
- No terminal report: resume the same stage under a fresh identity after confirmed
  termination. A complete report without confirmed finalization also resumes for
  inspection; it cannot advance from the report alone.
- Blocked or malformed report without a persisted transition: pause with its
  reason. A `blocked` report alone cannot advance a graph.
- Persist a finalization marker before hooks and a replayable transition after
  hooks and child checks. Replay that transition idempotently, using invocation
  identity to prevent duplicate history, without rerunning hooks. Unknown hook
  effects pause for inspection rather than guessing.
- Retire metadata only after atomic ticket replacement succeeds. Foreign claims
  and explicit operator lifecycle changes take precedence.

Terminal reporting suppresses further checkpoint continuation; it does not kill
the agent. Normal shutdown and termination confirmation must finish. Recovery
covers daemon-process interruption, not exactly-once arbitrary shell effects or
host-power-loss durability. Metrics are emitted once per logical run within a
live daemon, not guaranteed exactly once across restart.

All Pi graph agents and supervised Pi ticket agents require TUI mode inside tmux.
Their launches reject `--print`/`-p` and `--mode json`/`rpc`: Pi's non-TUI abort
does not clear queues. This restriction does not apply to ordinary unsupervised
legacy runs or the dashboard assistant.

`KONTORA_EXIT_CODE` remains runner exit status. `KONTORA_RUN_OUTCOME` gives hooks
the pre-hook semantic outcome; later hooks and child checks can reject completion.
History's optional `run_outcome`, `outcome_reason`, and `invocation_id` describe
the final outcome separately. Legacy rows without semantic outcomes remain
unverified task outcomes, even with exit zero; do not reinterpret their prose.
Standalone supervised children with real history are counted once, not again as
synthetic legacy runs.

Epic supervisors run in turns. A `yield` result parks the epic; an operator reply
on the epic page or a watched child's status change queues the next turn. Pause
disarms a parked turn until Resume. Outside the configured pipeline policy, only
an operator or supervisor can retry a child. A supervisor may retry a stopped,
failed child run once.
Before resuming, inspect saved decisions, child state, branches, worktrees, dirty
files, and interrupted Git operations. Do not weaken requirements or replace
required real-device evidence with emulation.

Authority limits are agent instructions. They do not enforce publication limits at the OS level
or prove reported completion. See `kontora skills show pipelines Compatibility` before enabling supervision.

## Compatibility

- Workflow graphs: Upgrade all clients and daemons sharing config or tickets together before enabling graphs.
  Upgrade before adding `completion: exit_code` or omitting failure ports. Leaving
  `completion` unset preserves the report contract and definition fingerprint.
- Graph conditions: Upgrade the daemon and every CLI that reads the config before
  adding command conditions. Older versions reject `command` on `condition` nodes.
  Versions that support only `equals` also reject `not_equals` and `in`.
- Plugin actions: Upgrade the daemon and every CLI that reads the config before adding an `action` node.
  Upgrade all config and ticket readers before adding API 2 node `inputs` or `bindings`.
  Packages with named results require `workflow_bindings`. Existing graphs need
  no new bindings. Do not rewrite parked waits. Before rolling back, finish
  workflows that use named results or restore a compatible backup.
- Durable waits: Upgrade all sharing clients and daemons before wait configuration, result v3 or graph-state v2.
  Fingerprints stay unchanged for workflows without waits.
  Version 1 graph state, version 1 and 2 results, and existing recovery contracts remain compatible.
- Epic defaults and custom `running_status`: See `kontora skills show config Compatibility`.
- Supervised results and local delivery: See `kontora skills show cli Compatibility`.
