const activityTape = `
<div class="activity-tape flex min-w-0 flex-col gap-px">
  <template x-if="!tapeEvents().length && !activity.live">
    <p class="font-mono text-xs text-tx-3">This run produced no recorded activity.</p>
  </template>
  <template x-if="hiddenTapeEventCount() > 0">
    <button type="button" data-activity-earlier @click="loadEarlierTapeEvents()"
            class="activity-disclosure self-start my-2 font-mono text-[11px] text-tx-3 border border-surface-700 rounded-md px-3 py-1 hover:text-tx hover:border-surface-600"
            x-text="'load earlier events (' + hiddenTapeEventCount() + ' hidden)'"></button>
  </template>
  <template x-for="row in activityRows()" :key="row.key">
    <div tabindex="-1" :data-activity-row="row.key" :data-activity-start="row.idx" :data-activity-end="row.end">
      <template x-if="row.count">
        <button type="button" class="activity-disclosure activity-tool activity-group text-left" data-activity-disclosure
                :aria-expanded="row.expanded" @click="expandedTools[row.key] = !row.expanded">
          <span class="activity-chevron" aria-hidden="true"></span>
          <span class="font-bold text-tx" x-text="row.count + ' reads'"></span>
          <span class="text-tx-3" x-show="row.earlier" x-text="row.earlier + ' not yet shown'"></span>
        </button>
      </template>
      <template x-if="row.ev?.kind === 'model'">
        <div class="flex items-center gap-3 py-2">
          <span class="font-mono text-[10.5px] px-2 py-[2px] rounded-full border border-surface-700 text-tx-faint break-all" x-text="row.ev.model"></span>
          <span class="flex-1 h-px bg-surface-700/70"></span>
          <span class="font-mono text-[10.5px] text-tx-faint" x-text="eventTime(row.ev)"></span>
        </div>
      </template>
      <template x-if="row.ev?.kind === 'text'">
        <div class="flex gap-3 py-1">
          <span x-show="!tapePartial('time')" class="shrink-0 w-[46px] font-mono text-[10.5px] text-tx-faint" x-text="eventTime(row.ev)"></span>
          <div class="flex-1 min-w-0 border-l-2 border-accent/45 pl-3">
            <p class="m-0 text-[14.5px] leading-[1.6] text-tx [text-wrap:pretty] whitespace-pre-wrap [overflow-wrap:anywhere]" x-text="row.ev.text"></p>
          </div>
        </div>
      </template>
      <template x-if="row.ev?.kind === 'tool'">
        <div class="activity-call" :class="{ 'activity-call-grouped': row.groupKey, 'activity-call-failed': toolFailed(row.ev) }">
          <button type="button" class="activity-disclosure activity-tool text-left" data-activity-disclosure
                  :aria-expanded="toolExpanded(row.ev, row.idx)" @click="toggleTool(row.ev, row.idx, row.groupKey)">
            <span class="activity-chevron" aria-hidden="true"></span>
            <span class="activity-target">
              <span class="font-bold text-accent-bright" x-text="row.ev.tool"></span>
              <span class="truncate text-tx" x-text="activityToolTarget(row.ev)"></span>
            </span>
            <span class="activity-outcome font-semibold" :class="toolFailed(row.ev) ? 'text-err' : (row.ev.result_state === 'ok' ? 'text-ok' : 'text-tx-3')" x-text="activityToolOutcome(row.ev)"></span>
            <span class="activity-time text-tx-3" x-text="eventTime(row.ev)"></span>
          </button>
          <template x-if="toolExpanded(row.ev, row.idx)">
            <div class="activity-capture">
              <template x-if="activityToolInput(row.ev)">
                <div>
                  <p><span x-text="row.ev.input ? 'Input' : 'Argument preview'"></span> <span x-show="row.ev.input_truncated">(clipped)</span></p>
                  <pre x-text="activityToolInput(row.ev)"></pre>
                </div>
              </template>
              <div>
                <p>Result <span x-show="row.ev.truncated">(clipped)</span></p>
                <pre x-text="activityToolResult(row.ev)"></pre>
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
</div>`;

export function kontoraActivityMarkup() {
  return { activityTapeMarkup: activityTape };
}
