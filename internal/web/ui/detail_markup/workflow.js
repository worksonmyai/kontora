import { deliverablesMarkup } from './deliverables.js';

const TRACE_TEXT = 'whitespace-pre-wrap break-words';

const ARTIFACT_LINK = `
  <button type="button" class="workflow-link text-left font-semibold underline underline-offset-2 [overflow-wrap:anywhere]"
          :class="isMobile && 'inline-flex min-h-11 items-center'"
          :data-artifact-open="page.node" :data-artifact-invocation="page.invocation"
          @click="openArtifact(page, { node: page.node, trigger: $event.currentTarget })" x-text="page.title"></button>
  <span class="workflow-muted" x-text="'Run ' + page.run"></span>`;

const RUN_ROWS = (rows, { artifacts = false } = {}) => `
  <ul>
    <template x-for="row in ${rows}" :key="row.key">
      <li class="py-1" data-workflow-run>
        <span x-text="row.label"></span>
        <span x-show="row.history.run_outcome" x-text="' · ' + runOutcomeLabel(row.history)"></span>
        <span x-show="Number.isInteger(row.history.exit_code)" x-text="' · exit ' + row.history.exit_code"></span>
        <span x-show="row.history.verdict" x-text="' · verdict ' + row.history.verdict"></span>
        <button type="button" x-show="workflowCanOpenRun(selectedTicket, row)" @click="openWorkflowRun(row)"
                class="text-accent underline" :aria-label="'Open Activity: ' + row.label">Activity</button>
        ${artifacts ? `<template x-for="page in [workflowRunArtifact(row)].filter(Boolean)" :key="page.key">
          <div>${ARTIFACT_LINK}</div>
        </template>` : ''}
        <p x-show="row.history.outcome_reason" x-text="row.history.outcome_reason"></p>
        ${deliverablesMarkup('isMobile ? runDeliverables(row) : []', { heading: 'h4', showSource: false })}
      </li>
    </template>
  </ul>`;

const PREVIOUS_RUNS = () => `
  <template x-for="previous in selectedTicket?.graph_execution?.previous_executions || []" :key="previous.execution_id">
    <details>
      <summary x-text="'Previous execution: ' + workflowShortID(previous.execution_id) + (previous.start_node ? ' · started at ' + previous.start_node : '')" :title="previous.execution_id"></summary>
      <pre class="${TRACE_TEXT}" x-text="workflowTraceText(previous)"></pre>
      <pre x-show="previous.wait" class="${TRACE_TEXT}" x-text="workflowWaitText(previous.wait, 'Retained wait')"></pre>
      ${deliverablesMarkup('waitDeliverables(previous)', { heading: 'h4' })}
      ${RUN_ROWS('workflowRunRows(selectedTicket, previous)')}
    </details>
  </template>`;

const EXECUTION_HISTORY = `
    <template x-if="selectedTicket?.graph_execution && !selectedTicket._graphDetailPending">
      <details>
        <summary>Full trace and runs</summary>
        <pre class="${TRACE_TEXT}" x-text="workflowTraceText(selectedTicket?.graph_execution) || 'No transitions recorded.'"></pre>
        ${deliverablesMarkup('isMobile ? waitDeliverables(selectedTicket?.graph_execution) : []', { heading: 'h4' })}
        ${RUN_ROWS('workflowRunRows(selectedTicket, selectedTicket?.graph_execution)', { artifacts: true })}
        ${PREVIOUS_RUNS()}
      </details>
    </template>`;

// Shared by the desktop inspector and the phone picker. It shows only a
// preview the operator requested; confirming submits that preview once.
const RESTART_FROM_CONFIRM = node => `
  <template x-for="p in [workflowRestartPreviewFor(${node})].filter(Boolean)" :key="p.key + p.node">
    <div class="workflow-restart-confirm" role="group" :aria-label="'Restart from ' + p.node" data-workflow-restart-confirm>
      <p x-show="p.loading" role="status">Loading the restart preview…</p>
      <p x-show="p.error" role="alert" class="text-warn" x-text="p.error"></p>
      <template x-if="p.preview">
        <div class="workflow-restart-preview">
          <p class="font-bold text-tx-hi" x-text="'Start a new execution at ' + p.preview.node + (isServer(selectedTicket) ? ' on ' + sourceName(selectedTicket) : '')"></p>
          <p x-text="'Configured exits: ' + workflowRestartExitsText(p.preview)"></p>
          <p x-show="p.preview.first && p.preview.first !== p.preview.node" x-text="'First to run: ' + p.preview.first"></p>
          <template x-for="warning in p.preview.warnings || []" :key="warning">
            <p class="text-warn" x-text="warning"></p>
          </template>
          <ul>
            <li>Earlier nodes are skipped. They are not rerun or marked complete.</li>
            <li>Loop counters start at zero. The worktree, branch, history and previous trace are kept.</li>
            <li>Restarting does not undo earlier commits, pushes or plugin actions.</li>
          </ul>
        </div>
      </template>
      <div class="workflow-restart-actions">
        <button type="button" class="workflow-restart" x-show="p.preview" :disabled="lifecycleBusy(selectedTicket)"
                @click="confirmWorkflowRestartFrom()" x-text="'Restart from ' + p.node"></button>
        <button type="button" class="workflow-restart-cancel" @click="cancelWorkflowRestartPreview()">Cancel</button>
      </div>
    </div>
  </template>`;

const PLUGIN_RELEASE_RECIPE = (when = 'true') => `
    <template x-for="recipe in [${when} && workflowPluginReleaseRecipe()].filter(Boolean)" :key="recipe.key">
      <div x-data="workflowPluginReleaseExpiry()" x-effect="setExpiry(recipe.expiresAt)">
        <template x-if="!expired">
          <div>
            <p x-text="recipe.machine ? 'On ' + recipe.machine + ', run:' : 'Release from the CLI'"></p>
            <pre class="${TRACE_TEXT}" x-text="recipe.command"></pre>
            <p>Replace <code>PORT</code> with one quoted port as shown:</p>
            <ul>
              <template x-for="port in recipe.ports" :key="port">
                <li><code class="${TRACE_TEXT}" x-text="port"></code></li>
              </template>
            </ul>
            <p>Use a shell-quoted reason. Choose a unique request ID for each new release. If the result is uncertain, retry the same command unchanged.</p>
            <p>For a remote board, set <code>--url</code> or <code>KONTORA_URL</code> to that daemon's base URL. Authenticate with <code>KONTORA_TOKEN</code> or <code>--token</code> if required.</p>
          </div>
        </template>
      </div>
    </template>`;

export const DETAIL_WORKFLOW_TRACE = `
  <section aria-label="Workflow graph" class="detail-shared text-xs text-tx-3" data-workflow-trace>
    <p class="font-bold text-tx-2">Recorded execution</p>
    <p x-show="selectedTicket?._graphDetailPending" x-text="ticketDetailRefreshError ? 'Execution detail unavailable.' : 'Recorded execution details have not loaded yet'"></p>
    <p x-show="!selectedTicket?.graph_execution && !selectedTicket?._graphDetailPending">No recorded execution.</p>
    <p x-show="selectedTicket?.last_error" class="${TRACE_TEXT} text-warn" x-text="selectedTicket?.last_error"></p>
    <pre x-show="selectedTicket?.graph_execution" class="${TRACE_TEXT}" x-text="workflowCursorText(selectedTicket)"></pre>
    <template x-if="selectedTicket?.graph_execution?.wait">
      <div class="py-1">
        <p class="font-bold" x-text="'Waiting: ' + selectedTicket?.graph_execution?.wait?.kind"></p>
        <p x-show="selectedTicket?.graph_execution?.wait?.deadline" x-text="'Deadline: ' + selectedTicket?.graph_execution?.wait?.deadline"></p>
        <p x-show="selectedTicket?.graph_execution?.wait?.next" x-text="selectedTicket?.graph_execution?.wait?.next"></p>
        <p x-show="selectedTicket && selectedTicket.status !== 'archived' && !isFolder(selectedTicket) && !workflowInspectedWait()" class="${TRACE_TEXT}" x-text="workflowReleaseInstructions(selectedTicket)"></p>
        ${PLUGIN_RELEASE_RECIPE()}
        <details :open="workflowWaitEvidenceOpen()">
          <summary @click="workflowClickWaitEvidence(selectedTicket?.graph_execution?.wait, $event)">Wait details and probe evidence</summary>
          <pre class="${TRACE_TEXT}" x-text="workflowWaitText(selectedTicket?.graph_execution?.wait)"></pre>
        </details>
      </div>
    </template>
    <template x-if="selectedTicket?.status !== 'archived'">
      <div>
        <template x-for="inspected in (workflowReleaseForm() ? [workflowReleaseForm()] : [])" :key="inspected">
          <form x-data="{ reason: '' }" @submit.prevent="releaseWorkflowWait(inspected, reason, $el)" class="flex flex-wrap items-end gap-2 py-1">
            <label class="flex flex-col gap-1">
              Release reason
              <input type="text" required x-model="reason" :disabled="lifecycleBusy(selectedTicket)" class="border border-edge-input bg-surface-900 rounded px-2 py-1 text-tx-2">
            </label>
            <button type="submit" :disabled="!reason.trim() || lifecycleBusy(selectedTicket)" class="border border-edge-input rounded px-2 py-1 text-tx-2">Release wait</button>
            <span>Allows the workflow to continue; does not approve a diff.</span>
          </form>
        </template>
        <template x-for="message in workflowReleaseMessages()" :key="message">
          <p role="status" x-text="message"></p>
        </template>
        <button type="button" x-show="workflowCanRefreshRelease()" :disabled="lifecycleBusy(selectedTicket)"
                @click="workflowRefreshRelease()" class="text-accent underline">Refresh wait details</button>
      </div>
    </template>
    ${EXECUTION_HISTORY}
    <details>
      <summary>Current configuration</summary>
      <p>These nodes and edges describe the configured graph. They do not prove which path a run took.</p>
      <pre class="${TRACE_TEXT}" x-text="workflowConfigText(workflowCurrentDefinition(selectedTicket))"></pre>
    </details>
    <form x-show="selectedTicket?.status !== 'archived' && workflowRestartNodes().length" x-data="{ restartNode: '' }"
          @submit.prevent="openWorkflowRestartPreview(restartNode)" class="workflow-restart-picker" data-workflow-restart-picker>
      <label>
        Restart from node
        <select x-model="restartNode" @change="cancelWorkflowRestartPreview()" class="border border-edge-input bg-surface-900 rounded px-2 py-1 text-tx-2">
          <option value="">Choose a node</option>
          <template x-for="node in workflowRestartNodes()" :key="node.id">
            <option :value="node.id" x-text="node.id + ' · ' + node.type"></option>
          </template>
        </select>
      </label>
      <button type="submit" :disabled="!restartNode || lifecycleBusy(selectedTicket)" class="border border-edge-input rounded px-2 py-1 text-tx-2">Preview restart</button>
    </form>
    ${RESTART_FROM_CONFIRM('workflowRestartPreview?.node')}
    <button type="button" x-show="canRestartGraph()" @click="restartGraphWorkflow()" class="text-warn">Restart at configured entry</button>
  </section>`;

export const DETAIL_WORKFLOW_RELEASE = `
  <template x-for="band in [workflowReleaseBand()].filter(Boolean)" :key="ticketKey(selectedTicket)">
    <section class="workflow-release" aria-label="Workflow release" :data-state="band.state">
      <div class="workflow-release-status" role="status">
        <span class="waiting-chip"><span class="waiting-dot" aria-hidden="true"></span><span x-text="band.label"></span></span>
        <span class="workflow-release-node" x-text="band.node"></span>
        <p x-text="band.message"></p>
        <span class="workflow-release-meta" x-show="band.meta" x-text="band.meta"></span>
      </div>
      <template x-for="inspected in (band.form ? [band.form] : [])" :key="inspected">
        <form x-data="{ reason: '' }" @submit.prevent="releaseWorkflowWait(inspected, reason, $el)" class="workflow-release-actions">
          <input type="text" required aria-label="Release reason" placeholder="Reason, e.g. checked the diff locally"
                 x-model="reason" :disabled="lifecycleBusy(selectedTicket)">
          <button type="submit" class="workflow-release-submit" :disabled="!reason.trim() || lifecycleBusy(selectedTicket)"
                  x-text="band.state === 'pending' ? 'Releasing…' : 'Release wait' + (band.machine ? ' on ' + band.machine : '')"></button>
          <span class="workflow-release-help"><template x-if="band.target"><span>Continues to <code x-text="band.target"></code>. </span></template>Doesn't approve the diff.</span>
          <button type="button" class="workflow-release-copy" :disabled="lifecycleBusy(selectedTicket)" @click="workflowCopyReleaseCommand(band.command)"
                  x-text="workflowCopiedCommand === band.command ? '✓ copied' : '⧉ copy CLI command'"></button>
        </form>
      </template>
      <div class="workflow-release-actions" x-show="workflowCanRefreshRelease() || band.state === 'disarmed'">
        <button class="workflow-release-action" type="button" x-show="workflowCanRefreshRelease()" :disabled="lifecycleBusy(selectedTicket)"
                @click="workflowRefreshRelease()">↻ refresh wait</button>
        <span class="workflow-release-meta" x-show="workflowCanRefreshRelease()"
              x-text="band.state === 'conflict' ? 'Reloads the execution' : 'Looks for a receipt matching the request'"></span>
        <button class="workflow-release-action" type="button" x-show="band.state === 'disarmed'" :disabled="!!selectedTicket?._graphDetailPending"
                :aria-expanded="workflowWaitEvidenceOpen()" @click="workflowToggleWaitEvidence()"
                x-text="workflowWaitEvidenceOpen() ? 'hide evidence' : 'show evidence'"></button>
      </div>
      <p x-show="band.error" class="workflow-release-meta" role="status" x-text="band.error"></p>
      <template x-for="warning in band.warnings" :key="warning"><p class="workflow-release-meta" role="status" x-text="warning"></p></template>
    </section>
  </template>`;

const FACTS = entries => `
  <dl class="workflow-facts">
    <template x-for="([label, value, note]) in ${entries}" :key="label">
      <div class="contents"><dt x-text="label"></dt><dd><span x-text="value"></span> <span class="workflow-muted" x-show="note" x-text="note"></span></dd></div>
    </template>
  </dl>`;

const PAUSE_ICON = '<svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="4.7"/><path d="M2.7 9.3l6.6-6.6"/></svg>';
const PAUSE_STUB = `<svg width="32" height="12" viewBox="0 0 32 12" aria-hidden="true"><path stroke-dasharray="2 3" d="M0 6h17"/><circle cx="25" cy="6" r="4.7"/><path d="M21.7 9.3l6.6-6.6"/></svg>`;

const TRACE_TABLE = `
  <section class="rail-card workflow-trace" aria-label="Trace" x-show="selectedTicket?.graph_execution">
    <header class="workflow-trace-header">
      <h3 class="side-label">Trace</h3>
      <span x-text="(selectedTicket?.graph_execution?.transitions?.length || 0) + ((selectedTicket?.graph_execution?.transitions?.length || 0) === 1 ? ' transition' : ' transitions') + ' · revision ' + selectedTicket?.graph_execution?.revision"></span>
      <button type="button" class="workflow-link" :disabled="!workflowTraceText(selectedTicket?.graph_execution)"
              @click="workflowCopy(workflowTraceText(selectedTicket?.graph_execution), 'Trace')">Copy as text</button>
    </header>
    <p class="workflow-trace-start" x-show="selectedTicket?.graph_execution?.start_node" x-text="'Started at ' + selectedTicket?.graph_execution?.start_node + ' (selected node)'"></p>
    <div class="workflow-trace-scroll" tabindex="0" role="region" aria-label="Workflow transitions">
      <table class="workflow-trace-table" aria-label="Workflow transitions">
        <thead><tr><th scope="col">Rev</th><th scope="col">Transition</th><th scope="col">Result</th><th scope="col">Time</th></tr></thead>
        <tbody>
          <template x-for="row in graph.trace.rows" :key="row.key">
            <tr :data-state="row.state" :data-selected="row.from === inspectedNode?.id">
              <td x-text="row.key === 'live' ? 'now' : 'r' + row.revision"></td>
              <td><span class="workflow-trace-transition">
                <i class="workflow-trace-marker" :data-type="row.type" :data-numbered="!!row.order" aria-hidden="true" x-text="row.order || ''"></i>
                <span x-text="row.from"></span><span class="workflow-muted" x-show="row.port" x-text="row.port + ' →'"></span><span x-show="row.to" x-text="row.to"></span>
              </span></td>
              <td :class="{ 'workflow-verdict': row.verdict && row.verdict !== 'approved' }" x-text="row.result || '—'"></td>
              <td x-text="row.duration || '—'"></td>
            </tr>
          </template>
          <tr x-show="!graph.trace.rows.length"><td colspan="4">No transitions recorded.</td></tr>
        </tbody>
        <tfoot><tr><th scope="row">Total</th><td x-text="graph.trace.runLabel + ' · ' + graph.trace.decisions"></td><td></td><td x-text="graph.trace.duration || '—'"></td></tr></tfoot>
      </table>
    </div>
  </section>`;

export const DETAIL_WORKFLOW = `
  <section class="workflow-pane" aria-label="Workflow graph" data-workflow-graph
           x-data="{ get graph() { return workflowGraph(selectedTicket) }, get inspectedNode() { return workflowInspectedNode(this.graph) } }">
    <header class="workflow-graph-header">
      <div class="workflow-heading">
        <div class="workflow-heading-title">
          <h2 class="side-label">Workflow</h2>
          <template x-for="status in [workflowPaneStatus(selectedTicket, graph)].filter(Boolean)" :key="status.state">
            <span class="waiting-chip" :data-state="status.state"><span class="waiting-dot" aria-hidden="true"></span><span x-text="status.label"></span></span>
          </template>
        </div>
        <p class="workflow-summary" x-show="selectedTicket?.graph_execution && !selectedTicket._graphDetailPending">
          <span x-text="workflowPaneSummary(selectedTicket, graph)"></span>
          <template x-if="workflowPanePR(selectedTicket)">
            <span> · <a class="workflow-link" :href="workflowPanePR(selectedTicket).url" target="_blank" rel="noopener noreferrer" x-text="'PR #' + workflowPanePR(selectedTicket).number"></a></span>
          </template>
        </p>
      </div>
      <div class="workflow-header-actions">
        <template x-if="!selectedTicket?._graphDetailPending && selectedTicket?.graph_execution?.execution_id">
          <span class="workflow-execution-id">
            <span :title="selectedTicket.graph_execution.execution_id" x-text="workflowShortID(selectedTicket.graph_execution.execution_id) + ' · revision ' + selectedTicket.graph_execution.revision"></span>
            <button type="button" class="workflow-link workflow-copy-id" aria-label="Copy execution ID" title="Copy execution ID"
                    @click="workflowCopy(selectedTicket.graph_execution.execution_id, 'Execution ID')">
              <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" aria-hidden="true"><rect x="5.5" y="5.5" width="8" height="8" rx="1"/><path d="M3.5 10.5h-1v-8h8v1"/></svg>
            </button>
          </span>
        </template>
        <button class="workflow-button" type="button" x-show="currentView !== 'archive' && canRestartGraph()"
                :disabled="lifecycleBusy(selectedTicket) || !!selectedTicket?._graphDetailPending" @click="restartGraphWorkflow()"
                :data-tip-t="'Starts a new execution at ' + (graph.entry || 'the configured entry') + ' with fresh loop counters. History and worktree are kept.'">Restart at entry</button>
      </div>
    </header>
    <p x-show="graph.unmatched" class="workflow-notice">Some recorded transitions are missing from the current configuration. See the full trace below.</p>
    <p x-show="selectedTicket?.last_error" class="workflow-notice" x-text="selectedTicket?.last_error"></p>
    <div class="workflow-graph-body">
      <div class="workflow-graph-card" x-show="graph.nodes.length" :style="{ '--canvas-width': graph.width + 'px' }">
        <div class="workflow-graph-viewport" role="region" aria-label="Workflow nodes" tabindex="0">
          <div class="workflow-canvas" :style="{width: graph.width + 'px', height: graph.height + 'px'}">
          <template x-for="entry in graph.nodes.filter(n => n.id === graph.entry)" :key="entry.id">
            <div class="workflow-entry" :style="{left: entry.x + 'px', top: (entry.y - entry.h / 2) + 'px'}" aria-hidden="true">
              Entry<svg width="10" height="13" viewBox="0 0 10 13"><path d="M5 0v8M2 7l3 5 3-5"/></svg>
            </div>
          </template>
          <template x-for="edge in graph.edges" :key="edge.key">
            <div class="workflow-edge" :data-state="edge.state">
              <svg :width="graph.width" :height="graph.height" aria-hidden="true" focusable="false">
                <path :d="edge.d"></path><polygon :points="edge.arrow"></polygon>
              </svg>
              <span class="workflow-edge-label" x-show="!edge.quiet" :data-side="edge.labelSide" :style="{left: edge.labelX + 'px', top: edge.labelY + 'px'}" x-text="edge.label"></span>
            </div>
          </template>
          <template x-for="node in graph.nodes" :key="node.id">
            <div class="workflow-node-position" :data-type="node.type" :data-exit-side="node.exitSide"
                 :style="{left: node.x + 'px', top: node.y + 'px', width: node.w + 'px', height: node.h + 'px'}">
              <button type="button" class="workflow-node" :data-node="node.id" :data-type="node.type" :data-state="node.state" :data-live="node.live"
                      :aria-pressed="inspectedNode?.id === node.id" :aria-current="node.current ? 'step' : null"
                      :aria-label="[node.id, node.typeLabel, node.statusLabel.replaceAll('_', ' '), node.order.length ? 'step ' + node.order.join(', ') : ''].filter(Boolean).join(', ')"
                      :title="[node.id, node.detail, node.duration].filter(Boolean).join(' · ')" @click="workflowSelectNode(node.id)">
                <template x-if="!['condition', 'loop', 'end'].includes(node.type)">
                  <span class="workflow-node-shape workflow-node-box">
                    <span class="workflow-order" aria-hidden="true" x-text="node.order.join('·')"></span>
                    <span class="workflow-node-lines">
                      <span class="workflow-node-row"><strong x-text="node.id"></strong><span class="workflow-node-duration" x-text="node.duration || '—'"></span></span>
                      <span class="workflow-node-row"><span class="workflow-node-sub" :class="{ 'workflow-verdict': node.verdict && node.verdict !== 'approved' && !node.live }" x-text="node.detail"></span>
                        <span class="workflow-pips" aria-hidden="true">
                          <template x-for="visit in node.visits.filter(v => v.attempts.length > 1)" :key="visit.key">
                            <span class="workflow-pip-group workflow-pip-retry">
                              <template x-for="a in visit.attempts" :key="a.key"><i :data-state="a.state" :title="a.outcome"></i></template>
                            </span>
                          </template>
                        </span>
                      </span>
                    </span>
                  </span>
                </template>
                <template x-if="node.type === 'condition' || node.type === 'loop'">
                  <span class="workflow-node-control">
                    <span class="workflow-node-shape"><span x-show="node.type === 'loop'" x-text="node.counter"></span></span>
                    <span class="workflow-node-label" :data-side="node.labelSide" aria-hidden="true">
                      <strong x-text="node.id"></strong><span x-text="node.sub"></span>
                      <span class="workflow-route" x-show="node.routed && node.type === 'condition'" x-text="node.routed"></span>
                      <span class="workflow-verdict" x-show="node.type === 'loop' && node.exhausted">exhausted</span>
                    </span>
                  </span>
                </template>
                <template x-if="node.type === 'end'">
                  <span class="workflow-node-shape workflow-node-end"><i aria-hidden="true"></i><strong x-text="node.id"></strong><span class="workflow-node-sub" x-text="node.status ? '· ' + node.status : ''"></span></span>
                </template>
              </button>
              <span class="workflow-exits" x-show="node.exits.length">
                <template x-for="exit in node.exits" :key="exit.port">
                  <span class="workflow-exit" role="img" :data-state="exit.state" :title="exit.port + ' → ' + exit.to + ', pauses the ticket'" :aria-label="exit.port + ' → ' + exit.to + ', pauses the ticket'">${PAUSE_STUB}</span>
                </template>
              </span>
            </div>
          </template>
          </div>
        </div>
        <div class="workflow-legend" aria-label="Graph legend">
          <span><i data-key="ran" aria-hidden="true"></i>ran, in order</span>
          <span><i data-key="failed" aria-hidden="true"></i>failed</span>
          <span><i data-key="current" aria-hidden="true"></i>current</span>
          <span><i data-key="idle" aria-hidden="true"></i>not taken</span>
          <span><i data-key="next" aria-hidden="true"></i>possible next</span>
          <span x-show="graph.inspection">${PAUSE_ICON}<span x-text="'failure pauses at ' + graph.inspection"></span></span>
          <span>unlabelled edges = complete</span>
        </div>
      </div>
      <div class="workflow-graph-rail">
      <aside class="rail-card workflow-inspector" aria-label="Node inspector">
        <p x-show="selectedTicket?._graphDetailPending" x-text="ticketDetailRefreshError ? 'Execution detail unavailable.' : 'Recorded execution details have not loaded yet'"></p>
        <p x-show="!graph.nodes.length">No graph is configured for this pipeline.</p>
        <template x-for="node in [inspectedNode].filter(Boolean)" :key="node.id">
          <div class="workflow-inspector-content" :data-state="node.state" :data-live="node.live"
               x-data="{ get latestPage() { return nodeArtifact(node) } }">
            <header class="workflow-inspector-header">
              <h3 x-text="node.id"></h3><span class="workflow-type" x-text="node.typeLabel"></span>
              <span class="waiting-chip"><span class="waiting-dot" aria-hidden="true"></span><span x-text="node.live ? 'running' : node.statusLabel.replaceAll('_', ' ')"></span></span>
            </header>
            <p class="workflow-step" x-show="node.step" x-text="node.step"></p>
            <template x-if="node.live && graph.trace.workingOn">
              <div class="workflow-working-on">
                <div><h4 class="side-label">Working on</h4>
                  <span x-text="'from ' + graph.trace.workingOn.node + ' · r' + graph.trace.workingOn.revision"></span>
                  <span class="workflow-verdict" x-show="graph.trace.workingOn.verdict" x-text="graph.trace.workingOn.verdict"></span>
                </div>
                <p x-text="graph.trace.workingOn.reason"></p>
              </div>
            </template>
            <template x-if="!node.live && node.last?.reason">
              <div><h4 class="side-label">Outcome</h4><p class="workflow-outcome" x-text="node.last.reason"></p></div>
            </template>
            <p x-show="!node.last?.reason && (!node.live || !graph.trace.workingOn)" x-text="node.description"></p>
            <template x-for="page in [latestPage].filter(Boolean)" :key="page.key">
              <div>
                <h4 class="side-label" x-text="node.last?.row?.history.invocation_id === page.invocation ? 'Artifact' : 'Last successful artifact'"></h4>
                ${ARTIFACT_LINK}
              </div>
            </template>
            ${deliverablesMarkup('nodeDeliverables(node)', { heading: 'h4' })}
            ${FACTS('node.facts')}
            <section x-show="node.ports.length" class="workflow-port-section" aria-label="Exits">
              <h4 class="side-label">Exits</h4>
              <ul class="workflow-ports">
                <template x-for="port in node.ports" :key="port.port + ':' + port.to">
                  <li :data-state="port.state"><i aria-hidden="true"></i><span x-text="port.port"></span><span class="workflow-muted" aria-hidden="true">→</span><strong x-text="port.to"></strong>
                    <span class="workflow-port-status" x-text="[
                      port.state === 'taken' || port.state === 'fail' ? 'taken' + (port.revision == null ? '' : ' · r' + port.revision) : '',
                      port.pauses ? 'pauses the ticket' : port.next ? (port.port === 'complete' || port.port === 'pass' ? 'next on success' : 'possible next') : '',
                    ].filter(Boolean).join(' · ')"></span>
                  </li>
                </template>
              </ul>
            </section>
            <div class="workflow-inspector-actions" x-show="currentView !== 'archive' && (node.live || node.last?.row && workflowCanOpenRun(selectedTicket, node.last.row) || workflowCanRestartFrom(node))">
              <button type="button" class="workflow-button workflow-button-link" x-show="node.live && hasLiveTerminal(selectedTicket)" @click="switchTab('session')">Watch session</button>
              <button type="button" class="workflow-button workflow-button-link" x-show="node.last?.row && workflowCanOpenRun(selectedTicket, node.last.row)" @click="openWorkflowRun(node.last.row)">Open activity <span aria-hidden="true">↗</span></button>
              <button type="button" class="workflow-button" x-show="(node.live && ticketCanControl(selectedTicket) || workflowCanRestartFrom(node)) && !workflowRestartPreviewFor(node.id)?.preview && !workflowRestartPreviewFor(node.id)?.loading"
                      :disabled="node.live || lifecycleBusy(selectedTicket)" @click="openWorkflowRestartPreview(node.id)" x-text="'Restart from ' + node.id"></button>
              <span x-show="node.live && ticketCanControl(selectedTicket)">Restart is available once the run stops.</span>
            </div>
            <template x-if="currentView !== 'archive' && workflowCanRestartFrom(node)">
              <div class="workflow-restart-from">${RESTART_FROM_CONFIRM('node.id')}</div>
            </template>
            <div class="workflow-inspector-records" x-show="!selectedTicket?._graphDetailPending && (node.showVisits || node.decisions.length || !node.visits.length)">
              <p x-show="node.current && currentView !== 'archive' && !isFolder(selectedTicket) && selectedTicket?.graph_execution?.wait?.kind !== 'human' && selectedTicket?.graph_execution?.wait"
                 x-text="workflowReleaseInstructions(selectedTicket)"></p>
              ${PLUGIN_RELEASE_RECIPE('node.current')}
              <h4 class="side-label" x-show="node.showVisits" x-text="node.visits.length + (node.visits.length === 1 ? ' visit' : ' visits')"></h4>
              <template x-for="visit in node.showVisits ? node.visits : []" :key="visit.key">
                <article class="workflow-visit">
                  <div class="workflow-visit-header"><strong :title="visit.id" x-text="workflowShortID(visit.id)"></strong><span x-text="visit.meta"></span></div>
                  <template x-for="a in visit.attempts" :key="a.key">
                    <div class="workflow-attempt" :data-state="a.state">
                      <div class="workflow-attempt-header">
                        <span x-show="visit.attempts.length > 1" x-text="'attempt ' + a.number + (a.continuation ? ' (continuation)' : '')"></span>
                        <span class="workflow-attempt-outcome" x-text="a.outcome.replaceAll('_', ' ')"></span>
                        <span class="workflow-result" x-show="a.result" x-text="a.result"></span>
                        <button type="button" x-show="a.row && workflowCanOpenRun(selectedTicket, a.row)" @click="openWorkflowRun(a.row)"
                                :aria-label="a.row ? 'Open Activity: ' + a.row.label : null">activity ↗</button>
                      </div>
                      <template x-for="page in [latestPage && a.row && a.row.history.invocation_id !== latestPage.invocation && workflowRunArtifact(a.row)].filter(Boolean)" :key="page.key">
                        <div>${ARTIFACT_LINK}</div>
                      </template>
                      <p x-show="a.reason" x-text="a.reason"></p>
                      <template x-if="a.evidence.length">
                        <details class="workflow-wait-evidence" :open="workflowWaitEvidenceOpen(a.wait)">
                          <summary @click="workflowClickWaitEvidence(a.wait, $event)">Wait evidence</summary>
                          ${FACTS('a.evidence')}
                        </details>
                      </template>
                    </div>
                  </template>
                </article>
              </template>
              <h4 class="side-label" x-show="node.decisions.length" x-text="node.decisions.length + (node.decisions.length === 1 ? ' decision' : ' decisions')"></h4>
              <template x-for="decision in node.decisions" :key="decision.key">
                <div class="workflow-visit workflow-attempt" :data-state="decision.tone">
                  <div class="workflow-attempt-header"><span x-text="'r' + decision.revision"></span><span class="workflow-result" x-text="decision.port"></span><span x-text="'→ ' + decision.to"></span></div>
                  <span x-show="decision.result" x-text="decision.result"></span>
                </div>
              </template>
              <p x-show="!node.visits.length && !node.decisions.length" x-text="!selectedTicket?.graph_execution ? 'No recorded execution.' : node.state === 'idle' ? 'Not reached in this execution.' : node.current ? 'Current execution node.' : 'No visit details recorded.'"></p>
            </div>
          </div>
        </template>
      </aside>
      <div class="workflow-recorded text-xs text-tx-3" x-show="!selectedTicket?._graphDetailPending">
        ${TRACE_TABLE}
      </div>
      </div>
    </div>
    <div class="workflow-recorded text-xs text-tx-3" x-show="!selectedTicket?._graphDetailPending">
      <details x-show="graph.trace.unmatchedRuns.length">
        <summary>Runs without a recorded transition</summary>
        ${RUN_ROWS('graph.trace.unmatchedRuns')}
      </details>
      <details x-show="selectedTicket?.graph_execution?.previous_executions?.length">
        <summary>Previous executions</summary>
        ${PREVIOUS_RUNS()}
      </details>
      <details>
        <summary><span>Current configuration</span> <span class="workflow-muted">Configured nodes and exits</span></summary>
        <pre class="${TRACE_TEXT}" x-text="workflowConfigText(workflowCurrentDefinition(selectedTicket))"></pre>
      </details>
      <details x-show="selectedTicket?.graph_execution">
        <summary><span>Debug info</span> <span class="workflow-muted">Execution ID, cursor and recorded results</span></summary>
        <p class="${TRACE_TEXT}" x-text="workflowCursorText(selectedTicket)"></p>
        <pre class="${TRACE_TEXT}" x-show="workflowTraceDetails(selectedTicket?.graph_execution)" x-text="workflowTraceDetails(selectedTicket?.graph_execution)"></pre>
      </details>
      <details x-show="selectedTicket?.graph_execution?.wait && !graph.nodes.some(n => n.id === graph.current)" :open="workflowWaitEvidenceOpen()">
        <summary @click="workflowClickWaitEvidence(selectedTicket?.graph_execution?.wait, $event)">Current wait evidence</summary>
        <pre class="${TRACE_TEXT}" x-text="workflowWaitText(selectedTicket?.graph_execution?.wait)"></pre>
      </details>
    </div>
  </section>`;
