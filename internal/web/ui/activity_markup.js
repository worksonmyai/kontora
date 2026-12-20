import { activityList, activityPage } from './activity_pages.js';

const pageStart = `
<template x-for="page in pages" :key="page.key">
  <div x-data="activityPage()" x-effect="watchPage(virtual)" :style="spacer ? { height: spacer + 'px' } : {}">
    <template x-if="!spacer"><div>`;
const pageEnd = `</div></template></div></template>`;

const commandParts = parts => `<span class="activity-command-prefix" x-text="${parts}.prefix"></span><strong class="activity-command-program" x-text="${parts}.program"></strong><span x-text="${parts}.rest"></span>`;

const commandBlock = `
<div class="activity-command-block" x-data="activityList()" x-effect="syncActivityRows(step.tools)">
  ${pageStart}
  <template x-for="row in page.items" :key="row.key">
    <div tabindex="-1" :data-activity-row="row.key" :data-activity-start="row.idx" :data-activity-end="row.end">
      <template x-if="row.count">
        <button type="button" class="activity-disclosure activity-read-group" data-activity-disclosure="group"
                :aria-expanded="row.expanded" @click="expandedTools[step.key] = true; expandedTools[row.key] = !row.expanded">
          <span class="activity-chevron" aria-hidden="true"></span>
          <strong x-text="row.count + ' reads'"></strong>
          <span class="text-tx-3" x-show="row.earlier" x-text="row.earlier + ' not yet shown'"></span>
        </button>
      </template>
      <template x-if="row.ev">
        <div class="activity-call" x-data="{ get chainOpen() { return toolExpanded(row.ev, row.idx) } }"
             :class="{ 'activity-call-grouped': row.groupKey, 'activity-call-failed': toolFailed(row.ev) }">
          <div class="activity-command-controls">
            <button type="button" class="activity-disclosure activity-command" data-activity-disclosure="command"
                    :aria-expanded="chainOpen" :title="activityToolInput(row.ev)" @click="toggleTool(row.ev, row.idx, row.groupKey, step.key)">
              <span class="activity-command-time" x-text="eventTime(row.ev)"></span>
              <span class="activity-command-text">
                <template x-if="activityToolIsBash(row.ev)">
                  <span>
                    <template x-if="!chainOpen">
                      <span class="activity-command-preview" x-data="{ get preview() { return activityCommandPreview(row.ev) } }">${commandParts('preview')}</span>
                    </template>
                    <template x-if="chainOpen">
                      <span>
                        <template x-for="(line, i) in activityCommandLines(row.ev)" :key="i">
                          <span class="activity-command-line">
                            <span class="activity-command-mark" :aria-hidden="i === 0" x-text="line.mark"></span>
                            <span>${commandParts('line')}</span>
                          </span>
                        </template>
                      </span>
                    </template>
                  </span>
                </template>
                <template x-if="!activityToolIsBash(row.ev)">
                  <span class="activity-command-other" :class="chainOpen ? 'activity-command-line' : 'activity-command-preview'">
                    <strong class="activity-tool-name" x-text="row.ev.tool"></strong>
                    <span x-text="activityToolTarget(row.ev)"></span>
                  </span>
                </template>
              </span>
              <span class="activity-command-status" :class="row.running ? 'activity-running' : 'text-err'"
                    x-text="row.running ? 'running' : (toolFailed(row.ev) ? 'Failed' : '')"></span>
            </button>
            <template x-if="chainOpen">
              <button type="button" class="activity-disclosure activity-capture-toggle" data-activity-disclosure="capture"
                      aria-label="Captured input and result" title="Captured input and result"
                      :aria-expanded="activityCaptureExpanded(row.ev, row.idx)" @click="toggleActivityCapture(row.ev, row.idx, step.key)">
                <span class="activity-chevron" aria-hidden="true"></span>
              </button>
            </template>
          </div>
          <template x-if="chainOpen && activityCaptureExpanded(row.ev, row.idx)">
            <div class="activity-capture" x-effect="loadActivityResult(row.ev, row.idx)">
              <template x-if="activityToolInput(row.ev)">
                <div>
                  <p><span x-text="row.ev.input ? 'Input' : 'Argument preview'"></span> <span x-show="row.ev.input_truncated">(clipped)</span></p>
                  <pre x-text="activityToolInput(row.ev)"></pre>
                </div>
              </template>
              <div>
                <p>Result <span x-show="row.ev.truncated">(clipped)</span></p>
                <pre x-text="activityToolResult(row.ev)"></pre>
                <template x-if="row.ev.resultError"><button type="button" class="underline" @click="loadActivityResult(row.ev, row.idx, true)">Retry result</button></template>
              </div>
              <template x-if="row.ev.truncated && row.ev.result && row.ev.summary && row.ev.summary !== row.ev.result">
                <div>
                  <p>Summary</p>
                  <pre x-text="row.ev.summary"></pre>
                </div>
              </template>
            </div>
          </template>
        </div>
      </template>
    </div>
  </template>
  ${pageEnd}
</div>`;

const activityTape = `
<div class="activity-tape" x-data="activityList()" x-effect="syncActivityRows(activitySteps())">
  <div class="activity-toolbar" x-show="activity.live || commandSteps.length">
    <p class="text-xs text-tx-3" x-show="activity.live">Run in progress. Recorded outcome and summary appear when it completes.</p>
    <button type="button" class="activity-disclosure activity-expand-all" x-show="commandSteps.length"
            @click="toggleActivitySteps(commandSteps)" x-text="commandSteps.every(step => activityStepExpanded(step)) ? 'Collapse all' : 'Expand all'"></button>
  </div>
  <template x-if="!pages.length && !activity.live">
    <p class="font-mono text-xs text-tx-3">This run produced no recorded activity.</p>
  </template>
  <template x-if="hiddenTapeEventCount() > 0">
    <button type="button" data-activity-earlier @click="loadEarlierTapeEvents()" :aria-disabled="activityEarlierLoading"
            class="activity-disclosure my-2 font-mono text-[11px] text-tx-3 border border-surface-700 rounded-md px-3 py-1 hover:text-tx hover:border-surface-600"
            x-text="activityEarlierLoading ? 'Loading earlier events…' : activityEarlierError ? 'Could not load earlier events. Retry' : 'load earlier events (' + hiddenTapeEventCount() + ' hidden)'"></button>
  </template>
  ${pageStart}
  <template x-for="step in page.items" :key="step.key">
    <div>
      <template x-if="step.model">
        <div class="flex items-center gap-3 py-2">
          <span class="font-mono text-[10.5px] px-2 py-[2px] rounded-full border border-surface-700 text-tx-faint break-all" x-text="step.ev.model"></span>
          <span class="flex-1 h-px bg-surface-700/70"></span>
          <span class="font-mono text-[10.5px] text-tx-faint" x-text="eventTime(step.ev)"></span>
        </div>
      </template>
      <template x-if="!step.model">
        <div class="activity-step" tabindex="-1" :data-activity-row="step.key" :data-activity-start="step.idx" :data-activity-end="step.end"
             x-data="{ get stepOpen() { return activityStepExpanded(step) } }">
          <span class="activity-step-time" x-text="eventTime(step.ev)"></span>
          <div class="activity-rail" aria-hidden="true">
            <span class="activity-dot" :class="{ 'activity-dot-opening': !step.note, 'activity-dot-failed': step.failed, 'activity-dot-live': step.live }"></span>
            <span x-show="step.hasNext" class="activity-rail-line"></span>
          </div>
          <div class="activity-step-body">
            <template x-if="step.note">
              <p class="activity-note"><template x-for="(part, i) in activityNoteParts(step.ev.text)" :key="i"><span><template x-if="part.code"><code x-text="part.text"></code></template><template x-if="!part.code"><span x-text="part.text"></span></template></span></template></p>
            </template>
            <p class="activity-note activity-note-opening" x-show="!step.note">Opening commands</p>
            <template x-if="step.count">
              <button type="button" class="activity-disclosure activity-step-toggle" data-activity-disclosure="step"
                      :aria-expanded="stepOpen" @click="expandedTools[step.key] = !stepOpen">
                <span class="activity-chevron" aria-hidden="true"></span>
                <strong class="text-tx-2" x-text="step.count + (step.count === 1 ? ' command' : ' commands')"></strong>
                <span class="activity-step-programs activity-summary-part" x-show="step.programs.length" x-text="activityProgramList(step.programs)"></span>
                <span class="activity-step-duration activity-summary-part" x-show="step.duration" x-text="step.duration"></span>
                <strong class="activity-summary-part text-err" x-show="step.failed" x-text="step.failed + ' failed'"></strong>
                <strong class="activity-summary-part text-st-progress" x-show="step.live">running</strong>
              </button>
            </template>
            <span x-show="step.live && !step.count" class="text-xs font-semibold text-st-progress">running</span>
            <template x-if="step.count && stepOpen">${commandBlock}</template>
          </div>
        </div>
      </template>
    </div>
  </template>
  ${pageEnd}
</div>`;

export function kontoraActivityMarkup() {
  return { activityTapeMarkup: activityTape, activityList, activityPage };
}
