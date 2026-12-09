# Migrate a pipeline safely

Add the workflow graph under a new name. Keep the legacy pipeline and its stage and agent definitions. A ticket stores the pipeline name, so both definitions can run on the same board.

## Add the graph alongside the list

This example runs `implement`, then `review`, then parks the ticket in `human_review`. Both runs use the same worktree. The prompts do not authorize a commit or push.

The example defines `implement-review` as a legacy list. On a live board, merge the graph into the board's config. For a standalone scratch trial, save both YAML blocks in a new `migration.yaml`. Do not replace the live config with the example.

```yaml
default_agent: claude
default_pipeline: implement-review
agents:
  claude: {binary: claude}
stages:
  implement:
    prompt: |
      {{ .Ticket.Description }}
      Implement the requested change. Do not commit or push.
    timeout: 30m
  review:
    prompt: |
      Review the diff against the ticket. Record findings in the ticket notes.
      Do not edit repository files, commit, or push.
    timeout: 10m
pipelines:
  implement-review:
    - stage: implement
      agent: claude
      on_success: next
      on_failure: pause
    - stage: review
      agent: claude
      on_success: human_review
      on_failure: retry
      max_retries: 0
```

Add the block below under the same `pipelines:` key. Keep `implement-review` and leave `default_pipeline` unchanged for the trial.

```yaml
  implement-review-graph:
    version: 2
    entry: implement
    nodes:
      - {id: implement, type: agent, stage: implement, agent: claude, completion: exit_code}
      - {id: review, type: agent, stage: review, agent: claude}
      - {id: handoff, type: end, status: human_review}
    edges:
      - {from: {node: implement, port: complete}, to: review}
      - {from: {node: review, port: complete}, to: handoff}
```

The `complete` edges preserve the stage order. The graph reuses both prompt templates. It stores a node ID in `stage` and saves the graph execution in `graph_state`.

- Both legacy failure policies pause without an automatic retry. In the graph, omit `failed` on an agent or `fail` on a check to pause on ordinary failure. Retry starts a fresh invocation of the same visit and preserves its incoming handoff and loop counts. A `paused` end node also parks the ticket. Retry cannot leave an end node.
- `implement` opts into `completion: exit_code`. If no result file exists at the first check and the live runner stops normally, zero takes `complete`. Nonzero takes `failed` if configured or pauses the visit. The fallback requires the runner and other safety checks to pass without an observed pending question. A zero status can mean the agent ended its turn. It does not prove that the work is finished.
- `review` uses the default report mode. It needs a valid result bound to the invocation as well as a zero exit to take `complete`. A review with findings can still report `complete`: it completed the review. The example sends every completed review to a person.
- A submitted result takes precedence over the exit fallback. After runner checks pass, a valid `blocked` result follows a configured `blocked` edge or pauses the same visit. An invalid or unreadable result never triggers the fallback. Neither do timeouts, interruptions, uncertain termination, launch failures, or failed provider or hook checks. Recovery cannot infer success from a missing result.

Use `completion: exit_code` only for agent nodes that need neither `verdicts` nor `wake`. An activated epic's child still needs an invocation-bound result. Kontora refuses to launch an exit-code node for that child. In tmux, window closure alone does not confirm a payload exit. Shell statuses `126` and higher are also inconclusive because they can indicate launch failure or a signal.

A graph timeout pauses at the current visit without taking the ordinary failure route. A graph loop can model positive `max_retries`, but the loop counts repeats across the execution. Legacy `back` has no limit. Graph cycles need a bounded loop. See the [policy mapping](configuration.md#convert-a-legacy-pipeline-to-a-graph) before moving more stages.

Graphs do not support Plannotator rework, annotations, or custom running columns (`running_status`). Keep a legacy pipeline for tickets that need these features.

## Preflight the graph

Set `CONFIG` to the absolute path of the complete candidate config. For a live board, use a copy of the proposed config before applying it. For a scratch trial, [set up the isolated `migration.yaml`](#try-it-in-a-standalone-scratch-board) first.

```sh
kontora workflow-simulate --config "$CONFIG" --pipeline implement-review-graph --preflight
```

The example exits zero and reports `Paused at "implement"` and `Paused at "review"`. Preflight accepts both paths: an ordinary failure pauses when there is no failure edge. An inconclusive result means the exploration did not finish.

Preflight does not read tickets, check saved assignments, or run agents, commands, hooks, or Git. It cannot verify prompt behavior, result submission at runtime, or release authority. Test real commands and prompts separately. See the [simulation reference](cli.md#kontora-workflow-simulate) for the paths preflight explores.

## Run one trial ticket

Use local mode for the commands below. In each terminal, clear the ticket-store
and remote URL overrides. Do not pass `--tickets-dir` or `--url`.

```sh
unset KONTORA_TICKETS_DIR TICKETS_DIR KONTORA_URL
```

### Pilot on a live board

Upgrade the daemon and all clients that share the config or ticket store. After preflight, apply the candidate config to the live daemon and confirm that it reloaded. Keep both pipeline names and leave the defaults unchanged.

Use the live board's dashboard or run the commands below on the daemon host. For the commands, set `CONFIG` to the absolute path of the running daemon's config. Verify that the config points to the store and port the daemon uses. If daemon overrides make them differ, use the dashboard instead.

### Try it in a standalone scratch board

Save `migration.yaml` in a new scratch directory outside the live board's config and data directories. Set `tickets_dir`, `logs_dir`, and `worktrees_dir` to separate absolute paths under the scratch directory. Leave `secondary_tickets_dirs` unset. Set `tmux_session` to an unused name. Keep the web server enabled and set `web.host` to `127.0.0.1`. Set `web.port` to an unused port so `kontora run` can reach the scratch daemon.

In both terminals, set `CONFIG` to the same absolute path to the scratch `migration.yaml`. Use the same explicit `--config "$CONFIG"` for every Kontora command in the scratch trial, including preflight.

After preflight, start the scratch daemon in one terminal. Keep it running while you create and run the draft in the other terminal.

```sh
kontora start --config "$CONFIG"
```

### Create and inspect the draft

1. Create an open draft in a test repository. Select the graph explicitly. Use an ordinary ticket outside an activated epic.

    ```sh
    kontora new --config "$CONFIG" --status open --path /path/to/test-repo --pipeline implement-review-graph "Try the review graph"
    ```

2. Add a small task to the draft. Check that its pipeline is `implement-review-graph`. Replace `TICKET_ID` with the ID from `kontora new`.

    ```sh
    kontora edit --config "$CONFIG" TICKET_ID
    kontora view --config "$CONFIG" TICKET_ID
    kontora run --config "$CONFIG" TICKET_ID
    ```

3. Check the recorded transitions and the worktree. Confirm that `implement` runs before `review`. On success, check that the ticket parks at `handoff` in `human_review`. On a pause, inspect the reason before you retry.

    ```sh
    kontora view --config "$CONFIG" TICKET_ID
    ```

If you started the scratch daemon, stop it with Ctrl-C when you finish. A scratch trial does not change the live board's defaults.

### Live questions during the trial

If a reply could unblock required work, the agent should ask one concrete question through an available live tool and wait within the stage deadline. Answer in the running terminal. The same invocation continues without a graph transition. If no reply channel exists or the reply does not resolve the obstacle, the agent should report `blocked` with an exact `next_step`, even in exit-code mode.

Kontora can show live Pi questions when an enabled tool supplies one. Kontora does not install a question tool or promise dashboard detection for Claude or headless runners. The marker records an observed question. It does not confirm an answer.

A stage timeout pauses the visit without taking an edge. If the question marker still shows an open question when the runner stops, the pause reason includes the question text or names the tool. Pi leaves open question markers in place at shutdown and clears a marker when its last question tool returns.

A live question still occupies a worker slot and does not extend the stage deadline. It is separate from a [durable workflow wait](configuration.md#durable-waits).

## Switch defaults and keep old tickets running

After the live-board pilot, point `default_pipeline` or the matching project's `pipeline` at the new name. These defaults apply to new assignments at creation or initialization. They do not replace stored nonempty pipeline names. Existing tickets, including scheduled tickets, keep their legacy definition.

Review `epic_child_pipeline` separately. It takes precedence over project and global defaults for epic children. Epic activation, Run, and Retry can retarget `open` or `todo` children with no recorded run activity or pending annotation. For those children, Kontora resets an initialized ticket to the new entry stage and clears an uninitialized ticket's stage. Other children keep their pipelines. Keep a report-based pipeline for children of activated epics.

Do not use a pipeline-only edit to convert a saved execution. Kontora refuses incompatible assignments, such as moving a graph execution to a list. It also refuses to carry a legacy cursor or schedule into a graph. To use the graph for work that has not started, create a fresh draft. If you have an uninitialized draft without saved execution or schedule state, you can use `kontora init --pipeline` instead. Do not edit `stage` or `graph_state` by hand.

## Roll back without changing either definition

Restore the previous defaults and keep both names. Newly assigned work uses the restored defaults. Tickets already on the graph keep their assignment and can finish there. Keep each definition as long as a ticket may need to run or retry it.

[`workflow-restart`](cli.md#kontora-workflow-restart-ticket_id) starts a new execution under the ticket's current graph name. It does not migrate names or translate a legacy cursor. It resets visit and loop counters but keeps the worktree and history. Earlier actions can run again. A restart does not undo changes to files, commits, or other side effects.

### Why not reuse the name?

A live reload rejects a list-to-graph or graph-to-list change under an existing name, even if no tickets use it. The daemon keeps its current config. Settings **Save & Reload** refuses the change before writing the file. If an external edit already wrote the rejected file, restore it before restarting the daemon.

On a cold start, the daemon has no previous config to compare. It can report graph state saved under a list. For a graph ticket without `graph_state`, it can also report a nonempty stage that differs from `entry`. If that ticket is open and scheduled, the diagnostic names the ticket, pipeline, saved stage, and entry. Kontora leaves the timestamp and cursor in place and does not queue the ticket.

Without graph state, an empty stage or a stage that matches the entry does not identify the old format. Such a ticket can start at the graph entry. Do not restart the daemon to bypass a live reload refusal.

For the installed reference, run:

```sh
kontora skills show pipelines 'Migrate a pipeline safely'
```
