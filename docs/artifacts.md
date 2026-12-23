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

The shorter example below uses Claude and focuses the replay on a daemon restart. The starter graph lets the agent choose a failure from the review evidence. Choose either this example or the starter graph. Merge the entries into your [configuration](configuration.md#workflow-graphs) without overwriting existing stages or changing your current `default_agent`. Adapt the recovery prompt to the failure you want to explore. Run `kontora doctor`, then select `review-pages` on the ticket.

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
        template: change-review
      - id: recovery
        type: artifact
        template: scenario-simulator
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

### Choose a separate agent for the page

By default, the ticket's agent overrides the node's `agent`. To keep the same page author regardless of the ticket, use `agent_source: node` with `agent: claude` or another configured name.

For a shared workflow, set `artifact_agent` on each project, then add this node and connect its `complete` edge:

```yaml
- id: walkthrough
  type: artifact
  agent_source: project
  template: change-review
```

For example, `projects.site.artifact_agent: designer` selects `designer` for a ticket in the `site` repository. The other nodes still use the ticket's agent. If the path has no matching project or that project lacks `artifact_agent`, Kontora refuses to start the workflow.

## Try the bundled examples

Generate a local gallery in a temporary directory. Open the printed `gallery.html` path in a browser. The gallery runs bundled examples with sample data, never pages from tickets.

```sh
dir=$(mktemp -d)
kontora artifact gallery --dir "$dir"
```

Start with `feature-overview`. Run the sample ticket on Studio. Disconnect Studio and check what the board can still tell you. Reconnect to see the result. The demo never contacts a server.

For a failure simulation, select `scenario-simulator`, then choose `recovery-replay` under **Example**. Move the restart across the write at 40 ms. Compare the queue rows before and after the fix. Select **Phone** to check the narrow layout.

**Suggested** pairs each example with a style. Choose a specific style to keep it as you switch examples. Changing the style restarts the example. **Copy YAML** copies the node with the selected example's style. For a specialized example it copies the parent template and a short `prompt`. Add the node under `nodes` and connect its `complete` edge. If you omit `style` in a workflow, Kontora still uses `native`.

## Choose what to show

Choose a template for the task. Use `feature-overview` to let someone try the feature. Use `change-review` to compare the same input before and after a change. The agent can combine techniques. A demo can reveal the architecture when a reader disconnects a machine, for example. It need not follow a fixed layout. Without a template, the agent chooses the interaction.

Choose the format separately. **Slide deck** requests slides with keyboard navigation inside the same offline HTML file. The gallery shows a bundled example, not a conversion of your page. Select **Preview slide sample** to try the controls without changing the workflow node. This example combines a feature demo with slides. Omit `template` to let the agent choose what goes on the slides.

```yaml
- id: demo
  type: artifact
  template: feature-overview
  format: presentation-deck
  prompt: Let me try a remote run and see who owns the ticket after a disconnect.
```

Catalog version 4 still accepts `feature-review` for `change-review`, `decision-simulator` for `scenario-simulator`, and all previous example names. `template: presentation-deck` still requests slides. Check [active workflows before upgrading](configuration.md#artifact-nodes).

Give the agent the question, evidence and anything that should stay fixed. To review a cache change, ask for a plot of both strategies against hit rate. Let the reader change the cost of a miss and see where the lines cross. Keep the axes fixed. Label estimates separately from measurements.

The style supplies both a stylesheet and art direction. The agent compares the initial view with the state that explains the change. Browser checks depend on the tools available to the agent.

## Build a page locally

Use the [artifact commands](cli.md#artifact-commands) to adapt an example outside a workflow. Start in a fresh directory outside your checkout:

```sh
dir=$(mktemp -d)
kontora artifact list recovery-replay
kontora artifact list blueprint
kontora artifact list library
kontora artifact init --dir "$dir" recovery-replay
kontora artifact build --dir "$dir" --style blueprint --title Recovery
kontora artifact check --dir "$dir" --style blueprint
```

Edit `source.html`, then repeat `build` and `check`. To start with a blank page, skip `init` and write your own `source.html`. Replace the sample job, times and test names with evidence from the ticket and checkout. Label gaps in the evidence. Keep secrets out of the page. Anyone who can read the ticket can read the capture.

For a document or diagram, use HTML with inline CSS and JavaScript. For coordinated views or a simulation, write a TSX component with a default export. Pass its path and `--runtime react` to both commands. Use the bundled React and `@kontora/artifacts` imports. Do not install packages, run project scripts or load remote resources.

`check` recompiles the source and compares the bytes with `page.html`. It does not check types, run scripts or inspect the layout. Fix any reported errors and repeat both commands with the same settings. For a trusted example, compare the initial view with the expected change below. Repeat with the keyboard, a narrow screen and reduced motion. Report any checks you could not run.

In a workflow, use the private directory in `KONTORA_ARTIFACT_DIR` instead of creating one. The agent can inspect the checkout. The instruction to leave it unchanged does not restrict filesystem access. Do not publish the page externally.

For a successful version 2 [result](cli.md#supervised-results), copy the final build's JSON object unchanged into `outputs.documents` as its only entry. Include no other outputs. Kontora verifies `kind: kontora-page-v1`, `path: page.html` and the SHA-256 digest. The file must be a nonempty regular file of at most 100 MiB. A missing or invalid capture cannot take `complete`. Run `kontora skills show artifacts` for the agent instructions.

## Catalog

<!-- BEGIN generated artifact catalog -->

Version `4`. Choose a template for the task and a style for its appearance.

| Template | Suggested style | Use it to | Try this | Expected result |
|---|---|---|---|---|
| `feature-overview` | `paper-cut` | Let the reader try one useful task from start to finish. Label simulated behavior and show what the feature cannot do. | Run the ticket on Studio. Disconnect Studio, reconnect and open the wallpaper. | While disconnected, the board shows only the last known state. Reconnecting reveals the finished job on Studio. |
| `change-review` | `darkroom` | Compare behavior on the same input. Connect each finding to code and tests. Distinguish reported fixes from verified outcomes and open questions. | Select Sailboat. Switch to Before, then back to After. | The old crop shows the lighthouse. Converting the focus to pixels moves the crop 800 px right and brings the boat into frame. |
| `architecture-explorer` | `paper-cut` | Follow one operation through the system. Select a component to see what it owns, what it depends on and what happens if it fails. | Select Lose tile C3. Inspect the offline reader, then turn off Start with edition 7. | The phone keeps the longer route until the new map is complete. Without a previous edition, it has no offline route. |
| `scenario-simulator` | `newsprint` | Change one condition at a time and see how the outcome changes. Keep a baseline in view and let the reader undo the experiment. | Select Frequent retries, then Slow writes. Drag the cursor to compare costs. | Caching saves 12 minutes at 16% retries. Slower writes move the crossing from 10% to 25%, outside the chart. |
| `investigation` | `field-notes` | Reconstruct an incident from independent sources and rewind to check what was known. | Include the roof camera. Rewind to 12:10, then advance five minutes. | The alarm sounded at 12:10. The first photo showing the east vent shut arrives at 12:15. |
| `plan-studio` | `native` | Explore a working design alongside the implementation steps it changes. | Choose Together, Phone and Simulate sale. Move both riders. | Three plan steps change. When 6A sells, the two riders can stay together in 7D and 7C. |
| `benchmark-report` | `signal` | Compare measurements under matched conditions. Inspect individual cases and flag missing or incomparable trials before drawing conclusions. | Choose 16 tracks, then change the percentile from p95 to p50. | At p95, serial mixing takes exactly 4 ms. The pool exceeds the budget by 0.6 ms. At p50, the pool is 1 ms faster. |
| `codebase-tour` | `pixel-lab` | Follow one real input through the files that handle it. Mark the files that every input shares. Let the reader try an edit in the right place and in the wrong one. | Hit the bumper. Choose Edit score.c, then shoot the ramp. | The bumper and the ramp share four of five files. Multiplying in score.c raises the ramp from 1,000 to 5,000 points and fails its test. |
| `concept-explainer` | `paper-cut` | Run a small real input through the mechanism. Let the reader change one part and count what moves. Compare it with the simpler rule it replaces. | Send Ben home. Choose Remainder, then return to Ring and give each chef three spots. | Ten of 12 plates change chef with the remainder rule, six on a ring with one spot per chef and three with three spots. |
| `runbook` | `technical-manual` | Rehearse the steps for one alert. Show what each command returns, how long it takes and where the answer leads. Keep the tempting shortcut available. | Run all four steps. Select the shortcut to restart the compressor first, then run them again. | The standby pump starts after five minutes and the ice recovers. Restarting first takes 12 minutes, and the rink closes at minute 15. |
| `threat-model` | `cinema` | Follow each attacker from the entry point to the asset. Let the reader add a control and see where the route stops. Show what each control leaves open. | Turn on Signed commands and select Stolen tablet. Then turn on Key expires each shift. | Signatures stop the stranger but not the thief, whose tablet holds a key. Signatures and expiring keys together stop both. |
| `release-notes` | `native` | Let the reader try each change in the product itself. Keep the previous version one click away. List what the release leaves out. | Press Play. Switch to 2.9, then return to 3.0 and raise the swing. | In 2.9 every step sits on the grid. At 62% swing, every second step plays 30 ms late. |

| Specialized example | Template | Use it to | Try this | Expected result |
|---|---|---|---|---|
| `design-comparison` | `change-review` | Compare two designs at the same scale without losing landmarks. | Switch to Grayscale. Drag the divider across both junctions and compare the routes. | Only the second turn is marked in Split. Revised shows both turns and a solid route to the dome even without color. |
| `api-migration` | `change-review` | Rehearse a client upgrade against old and new request contracts. | Choose v2, check Past end, then restore the preview. | The server returns 16 kB instead of the full 64 kB loop. A range past the end returns 416. Restoring the preview returns 206. |
| `test-explorer` | `change-review` | Filter a regression suite and inspect the failing assertion and its boundary inputs. | Show Failures. Increase the top padding twice, then reset and compare with Patched. | At 3 px, two accents lose pixels. Both fit with 5 px. The patch reserves enough space at 3 px too. |
| `recovery-replay` | `scenario-simulator` | Move a failure across a boundary and compare recovery on a shared timeline. | Select 100 · Saved, then drag the restart back across 80 and 40 ms. | Both runs skip retry at 100 ms. Only Before duplicates J-417 from 40 through 79 ms. |
| `release-walkthrough` | `scenario-simulator` | Rehearse a staged deployment and decide when to roll back. | Select Expand, fill the buffer, then roll back. | Frame loss reaches 8.6%, above the 1% limit. The rollout stops. Rolling back returns all 24 cameras to version 4.1. |
| `data-migration` | `scenario-simulator` | Rehearse a data move while writes continue. Let the reader insert a row during the copy, switch reads and find what was lost. | Pin a new specimen, finish the backfill and read from the new table. Undo all three, write to both tables and repeat. | The backfill stops at ID 24, so specimen 25 disappears from the website. Writing to both tables keeps all 25. |
| `trace-explorer` | `benchmark-report` | Find the critical path in one trace. Let the reader speed up a span and see how much of the gain reaches the total. | Select fetch north, then undo it. Decode the frames in parallel and respond before the cache write. | Doubling the speed of fetch north saves nothing. The two ordering changes cut 1,200 ms to 850 ms without making any span faster. |

Slide example (`presentation-deck`): Advance to Photos, mark lost detail, then jump to Result. Show the first blend. The exposures preserve different details. The first blend shows the same gull twice. The final blend keeps one gull and the steps.

| Style | Art direction |
|---|---|
| `native` | Make the working object the largest element. Put controls at the point of use and show the result in place. Reserve blue for selection. |
| `blueprint` | Draw a measured cutaway. Align labels to construction lines and mark the critical distance or interval with a dimension line. Keep the reference points fixed. |
| `newsprint` | Lead with the finding in heavy serif type. Set the main figure across columns with a short caption. Use fine rules to separate evidence from commentary. |
| `field-notes` | Draw the subject as a specimen. Pin observations to the relevant parts with fine leaders. Set uncertain interpretations apart in italic margin notes. |
| `observatory` | Frame a wide field with a precise reticle. Keep landmarks visible as the reader focuses on one signal. Use light to mark the selected observation. |
| `swiss-grid` | Set a striking number or shape against a tight grid of small labels. Use an asymmetric split and give red one consistent meaning. |
| `technical-manual` | Pair a parts drawing or code listing with a keyed procedure. Highlight the exact part or line affected by the current step. Align identifiers for scanning. |
| `darkroom` | Use a contact sheet or a single large exposure. Register both versions to the same marks. Let the reader inspect a crop without losing the full frame. |
| `signal` | Treat the view as a calibrated instrument. Align traces to one scale, label its units and move a cursor with the reading. Keep the limit in view. |
| `paper-cut` | Build a scene from flat cut shapes with offset shadows. Separate layers to expose a dependency. Keep the outer silhouette recognizable as the reader explores. |
| `pixel-lab` | Draw original pixel silhouettes on a coarse grid. Step between discrete states. Let each tile stand for a real unit and keep text at full resolution. |
| `cinema` | Compose a wide opening shot around one subject. Cut closer for the turning point, then show its consequence. Keep a visual landmark across cuts and captions short. |

Components in `@kontora/artifacts`: `SplitView`, `Inspector`, `Panel`, `Toolbar`, `Callout`, `Disclosure`, `Badge`, `Metric`, `CommandBar`, `Filter`, `SegmentedControl`, `Toggle`, `Stepper`, `SlideNav`, `Breadcrumbs`, `CodeBlock`, `DiffView`, `EvidenceLink`, `FileTree`, `FindingList`, `DataTable`, `DependencyGraph`, `SequenceDiagram`, `StateMachine`, `Timeline`, `Scrubber`, `Playback`, `BarChart`, `LineChart`, `Sparkline`, `DonutChart`, `Heatmap`, `ProgressBar`, `CompareSlider`, `DeviceFrame`, `Slide`, `Legend`, `EmptyState`, `Checklist`, `KeyValue`.

Motion patterns: `path-draw`, `message-travel`, `branch-change`, `synchronized-scrub`, `timeline-playback`, `diagram-zoom`, `shared-element`, `before-after-wipe`, `chart-transition`, `reorder`, `staged-reveal`, `slide-transition`.

<!-- END generated artifact catalog -->
