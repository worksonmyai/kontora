# Artifacts

An `artifact` node asks an agent to make one offline HTML page. For example, a reviewer can request a walkthrough of a change and a replay of a failed job. Each page gets its own entry in the ticket's **Artifacts** tab.

**The board shows HTML source only.** A scripted page could navigate back to the board, even inside a sandboxed frame. Kontora displays the source as text and never runs the page's scripts. **Download** saves the original file. Opening that file in a browser can run untrusted code. Only run pages you trust.

## Find a revision

1. Open an active or archived ticket and select **Artifacts**. The tab appears after the first successful capture.
2. Select an entry to load its latest successful revision. On a phone, use **Back to artifacts** to choose another entry.
3. Use **Revision** to find an earlier run, including runs from a previous workflow execution.
4. Select **Expand** to hide the list and ticket controls. **Exit focus** restores them without losing your place in the source.

The tab counts nodes, not runs. Two nodes with the same title still have separate entries. Rerunning one node adds a revision. If a new run finishes while you read, select **Newer revision available** to switch. A failed retry leaves the last success in the list. If the saved file is missing, the viewer shows **Unavailable** instead of another revision.

To check a particular run, select the node in **Workflow**. The **Node inspector** links to the latest successful run in that execution. Earlier successful runs have their own links. On an active ticket on a phone, open **Ticket**, **Workflow graph**, then **Full trace and runs**. Select the artifact title to open that run's revision. **Back to Workflow** returns to the link. Inspecting the node or opening the list alone never fetches a page.

Only local captures from the primary ticket folder appear here. Imported history, secondary folders and peer servers do not supply pages. Ordinary files in `outputs.artifacts` still appear in [Deliverables](cli.md#delivery-outputs).

## Add two pages to a workflow

This version 2 graph runs two agents in sequence after each review. **Walkthrough** explains the change. **Recovery** follows one job across a restart. Neither page replaces the reviewer's verdict.

- If the reviewer requests changes, `fix-review` receives the review evidence. After one repair, the graph repeats the review and both pages. A second request for changes pauses the workflow.
- If the reviewer approves, a human must release `approval` before `commit` runs. Reading or downloading a page never releases a wait.

Run `kontora setup --recipe review-pages` to print the starter graph. For a plan without implementation or a commit, use `kontora setup --recipe plan-page` instead. Neither command changes existing pipelines.

The shorter example below uses Claude. Choose either this example or the starter graph. Merge the entries into your [configuration](configuration.md#workflow-graphs) without overwriting existing stages or changing your current `default_agent`. Adapt the recovery prompt to the failure you want to explore. Run `kontora doctor`, then select `review-pages` on the ticket.

```yaml
agents:
  claude: {binary: claude}
default_agent: claude
stages:
  implement:
    prompt: |
      {{ .Ticket.Description }}
      Implement the change and run the relevant tests. Do not commit or push.
  review:
    prompt: |
      {{ .Ticket.Description }}
      Inspect the diff and tests without editing. Summarize findings with file locations.
      Report approve or changes as the verdict.
  fix-review:
    prompt: Address the review findings and rerun the tests. Do not commit or push.
  commit:
    prompt: Commit only the reviewed ticket changes locally. Do not push.
pipelines:
  review-pages:
    version: 2
    entry: implement
    nodes:
      - {id: implement, type: agent, stage: implement, agent: claude}
      - id: review
        type: agent
        stage: review
        agent: claude
        verdicts: [approve, changes]
      - id: walkthrough
        type: artifact
        template: feature-review
      - id: recovery
        type: artifact
        template: recovery-replay
        style: blueprint
        prompt: |
          Follow one job through a daemon restart.
          Let me compare recovery before and after the change.
      - {id: approved, type: condition, when: {field: verdict, equals: approve}}
      - {id: repairs, type: loop, max: 1}
      - {id: fix-review, type: agent, stage: fix-review, agent: claude, handoff: previous}
      - {id: inspect, type: end, status: paused}
      - {id: approval, type: wait, mode: human}
      - {id: commit, type: agent, stage: commit, agent: claude}
      - {id: finish, type: end, status: human_review}
    edges:
      - {from: {node: implement, port: complete}, to: review}
      - {from: {node: review, port: complete}, to: walkthrough}
      - {from: {node: walkthrough, port: complete}, to: recovery}
      - {from: {node: recovery, port: complete}, to: approved}
      - {from: {node: approved, port: "false"}, to: repairs}
      - {from: {node: repairs, port: repeat}, to: fix-review}
      - {from: {node: fix-review, port: complete}, to: review}
      - {from: {node: repairs, port: exhausted}, to: inspect}
      - {from: {node: approved, port: "true"}, to: approval}
      - {from: {node: approval, port: released}, to: commit}
      - {from: {node: commit, port: complete}, to: finish}
```

Each visit costs one agent invocation, plus retries. No stage or manual build command is required for either artifact. See [Artifact nodes](configuration.md#artifact-nodes) for defaults, failure handling and restart rules.

## Try the bundled examples

Generate a local gallery in a temporary directory. Open the printed `gallery.html` path in a browser. The gallery runs bundled examples with sample data, never pages from tickets.

```sh
dir=$(mktemp -d)
kontora artifact gallery --dir "$dir"
```

Select `recovery-replay`. Move the restart marker across the write and compare the job IDs. Switch styles, then select **Phone** to check the narrow layout. **Copy YAML** copies a node. Add it under `nodes` and connect its `complete` edge.

## Build a page locally

Use the [artifact commands](cli.md#artifact-commands) to adapt an example outside a workflow. Start in a fresh directory outside your checkout:

```sh
dir=$(mktemp -d)
kontora artifact list recovery-replay
kontora artifact init --dir "$dir" recovery-replay
kontora artifact build --dir "$dir" --style blueprint --title Recovery
kontora artifact check --dir "$dir" --style blueprint
```

Edit `source.html`, then repeat `build` and `check`. Replace the sample job, times and test names with evidence from the ticket and checkout. Label gaps in the evidence. Keep secrets out of the page. Anyone who can read the ticket can read the capture.

For a document or diagram, use HTML with inline CSS and JavaScript. For coordinated views or a simulation, write a TSX component with a default export. Pass its path and `--runtime react` to both commands. Use the bundled React and `@kontora/artifacts` imports. Do not install packages, run project scripts or load remote resources.

`check` recompiles the source and compares the bytes with `page.html`. It does not check types, run scripts or inspect the layout. Fix any reported errors and repeat both commands with the same settings. For a trusted example, compare the initial view with the expected change below. Repeat with the keyboard, a narrow screen and reduced motion. Report any checks you could not run.

In a workflow, use the private directory in `KONTORA_ARTIFACT_DIR` instead of creating one. The agent can inspect the checkout. The instruction to leave it unchanged does not restrict filesystem access. Do not publish the page externally.

For a successful version 2 [result](cli.md#supervised-results), copy the final build's JSON object unchanged into `outputs.documents` as its only entry. Include no other outputs. Kontora verifies `kind: kontora-page-v1`, `path: page.html` and the SHA-256 digest. The file must be a nonempty regular file of at most 100 MiB. A missing or invalid capture cannot take `complete`. Run `kontora skills show artifacts` for the agent instructions.

## Catalog

<!-- BEGIN generated artifact catalog -->

Version `1`. Choose a template for the task and a style for its appearance.

| Template | Use it to | Try this | Expected result |
|---|---|---|---|
| `feature-review` | Connect review findings to a changed request path, code and tests. | Select Receipt, then compare Before with After. | The repair test appears. Before routes to Q-82; After restores Q-81 with the same finding and fixed boxes. |
| `architecture-explorer` | Trace data ownership and failure boundaries between services. | Select Queue, then switch from Dispatch to Recovery. | The queue owns Q-81 in both paths. Recovery reads the journal first and reuses the row. |
| `recovery-replay` | Locate the precise crash interval that produces duplicate work. | Select 100 · Saved, then drag the restart back across 80 and 40 ms. | Both runs skip retry at 100 ms. Only Before duplicates J-417 from 40 through 79 ms. |
| `plan-studio` | Explore a working design alongside the implementation steps it changes. | Choose B · Inspector, Phone and Simulate error, then repair the receipt. | Two steps change for the inspector. The phone sheet gains a recovery action that restores Q-81. |
| `design-comparison` | Compare two treatments of the same interface at identical scale. | Show Revised, then drag the divider and toggle Missing receipt. | Revised exposes Q-81 and its status in the row. The error state offers repair instead of a blind retry. |
| `investigation` | Test competing incident explanations against a correlated event record. | Reveal the queue audit, then hide the daemon log. | The audit identifies two inserts. Without the restart log the reason for the second insert is unconfirmed. |
| `benchmark-report` | Compare latency distributions and check a performance budget under different loads. | Choose Burst, then change the percentile from p95 to p50. | Burst p95 exceeds the 100 ms budget. The median passes; the axis stays fixed. |
| `api-migration` | Rehearse a client upgrade against old and new request contracts. | Choose v2, then omit the key and restore it. | The replay returns Q-81 with 200. A missing key yields 400 without inserting a row. |
| `test-explorer` | Filter a regression suite and inspect the failing assertion and its boundary inputs. | Show Failures, then switch to the patched build and clear the filter. | Two failures remain on baseline. The patch leaves an empty failure list; clearing restores the passing cases. |
| `release-walkthrough` | Walk through a staged deployment with explicit health gates and a rollback drill. | Advance to Canary, simulate a duplicate and roll back. | Canary routes 10% to the new writer. A duplicate blocks expansion; rollback drains the canary but preserves the index. |
| `decision-simulator` | Weigh the cost of duplicate work against an always-on deduplication check. | Load Frequent restarts, then reduce the retry rate to zero. | A keyed insert wins under frequent retries. With no retries its fixed overhead outweighs the savings. |
| `presentation-deck` | Present a short technical argument with diagrams and optional speaker notes. | Advance one slide, open Notes and jump to the last slide. | The gap slide highlights 40–80 ms. The final slide pairs the one-row invariant with its regression test and new notes. |

Styles: `native`, `blueprint`, `newsprint`, `field-notes`, `observatory`, `swiss-grid`, `technical-manual`, `darkroom`, `signal`, `paper-cut`, `pixel-lab`, `cinema`.

Components in `@kontora/artifacts`: `SplitView`, `Inspector`, `Panel`, `Toolbar`, `Callout`, `Disclosure`, `Badge`, `Metric`, `CommandBar`, `Filter`, `SegmentedControl`, `Toggle`, `Stepper`, `SlideNav`, `Breadcrumbs`, `CodeBlock`, `DiffView`, `EvidenceLink`, `FileTree`, `FindingList`, `DataTable`, `DependencyGraph`, `SequenceDiagram`, `StateMachine`, `Timeline`, `Scrubber`, `Playback`, `BarChart`, `LineChart`, `Sparkline`, `DonutChart`, `Heatmap`, `ProgressBar`, `CompareSlider`, `DeviceFrame`, `Slide`, `Legend`, `EmptyState`, `Checklist`, `KeyValue`.

Motion patterns: `path-draw`, `message-travel`, `branch-change`, `synchronized-scrub`, `timeline-playback`, `diagram-zoom`, `shared-element`, `before-after-wipe`, `chart-transition`, `reorder`, `staged-reveal`, `slide-transition`.

<!-- END generated artifact catalog -->
