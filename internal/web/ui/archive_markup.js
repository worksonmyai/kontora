const backIcon = '<svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>';
const archiveIcon = '<svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="4" rx="1"/><path d="M5 8v11h14V8M10 12h4"/></svg>';
const copyIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M4 15V6a2 2 0 0 1 2-2h9"/></svg>';
const restoreIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 3-6.7M3 4v5h5"/></svg>';

export const ARCHIVE_ACTIONS = `
<button type="button" class="btn-outline" @click="archiveCopyText(selectedTicket?.id)">${copyIcon}Copy ID</button>
<button type="button" class="btn-accent" :disabled="archiveDetailLoading && !archiveRows.some(row => row.id === selectedTicket?.id)"
        @click="isMobile ? archiveMobileRestore(selectedTicket.id) : archiveRestore(selectedTicket.id)">
  ${restoreIcon}<span x-text="isMobile ? 'Restore' : 'Restore to board'"></span>
</button>`;

const project = `<span x-show="archiveDetailProject()" class="mobile-ticket-project min-w-0 text-tx-2">
  <i class="archive-project-dot" :data-pipe-color="archiveProjectColor({ project: archiveDetailProject() })" aria-hidden="true"></i>
  <span x-text="archiveDetailProject()"></span>
</span>`;

const banner = `<p class="archive-readonly"><span aria-hidden="true">${archiveIcon}</span><span>
  <strong class="text-tx-hi font-semibold" x-text="archiveStamp()"></strong>
  It's read-only here. Restore it to the board to edit it or run it again.
</span></p>`;

const title = `<h1 class="mobile-ticket-title text-xl font-semibold text-tx-hi [overflow-wrap:anywhere]">
  <span x-show="splitTitleTag(selectedTicket?.title).tag" class="title-tag"
        :data-pipe-color="pipelineColorByName(splitTitleTag(selectedTicket?.title).tag)"
        x-text="'[' + splitTitleTag(selectedTicket?.title).tag + ']'"></span>
  <span x-text="splitTitleTag(selectedTicket?.title).rest || selectedTicket?.id"></span>
</h1>`;
const attribution = `
<div x-show="detailBotFiler()" x-html="detailBotAttributionMarkup"></div>
<div x-show="selectedTicket?.template" x-html="detailTemplateAttributionMarkup"></div>`;

const tab = (panel, label, attrs = '') => `<button type="button" :class="isMobile ? 'mobile-tab' : 'archive-tab'"
  @click="archiveSelectTab('${panel}')" :aria-pressed="archiveTab === '${panel}'" ${attrs}>${label}</button>`;

const stageStrip = `
<div class="stage-ribbon px-6 pb-4" x-show="!archiveDetailLoading">
  <div class="stage-ribbon-stages" x-show="stageRibbon().length">
    <div class="stage-ribbon-viewport" tabindex="0" role="region" aria-label="Ticket stages">
      <template x-for="seg in stageRibbon()" :key="seg.name">
        <button type="button" class="stage-ribbon-card flex flex-col gap-1 min-w-[116px] basis-0" :style="'flex-grow:' + (seg.seconds || 1)"
                :disabled="!seg.runs" @click="archiveSelectRun(seg.name, seg.run)" :title="seg.name"
                :aria-label="[seg.name, mobileStageState(seg), seg.meta, seg.runs ? seg.runs + (seg.runs === 1 ? ' run' : ' runs') : '', costTooltip(seg.cost)].filter(Boolean).join(', ')">
          <span class="stage-ribbon-label font-mono text-[11.5px] text-tx-2 whitespace-nowrap">
            <span x-show="seg.state === 'done'" class="text-st-done" aria-hidden="true">✓</span>
            <span class="stage-ribbon-name" x-text="seg.name"></span>
            <span x-show="seg.runs > 1" class="text-tx-log" x-text="'×' + seg.runs"></span>
          </span>
          <span class="font-mono text-[10.5px] text-tx-log" x-text="[seg.stopped && mobileStageState(seg), seg.meta, costLabel(seg.cost)].filter(Boolean).join(' · ')"></span>
          <span class="mt-auto w-full h-1 rounded-full" :class="seg.stopped ? 'bg-st-paused/50' : seg.state === 'done' ? 'bg-st-done/60' : 'bg-surface-700'"></span>
        </button>
      </template>
    </div>
  </div>
  <dl class="stage-ribbon-totals">
    <template x-for="m in archiveMeters()" :key="m.k">
      <div class="flex flex-col gap-[3px]">
        <dt class="side-label" x-text="m.k"></dt>
        <dd class="font-mono text-sm text-tx-hi num" :title="m.title || ''" x-text="m.v"></dd>
      </div>
    </template>
  </dl>
</div>`;

const phoneStages = `
<section class="mobile-ticket-stages" x-show="stageRibbon().length" aria-label="Ticket stages">
  <div class="mobile-ticket-section-head"><h2>Stages</h2><small x-text="archiveStageCaption(stageRibbon())"></small></div>
  <ul class="mobile-ios-inset mobile-ios-running-stages">
    <template x-for="seg in stageRibbon()" :key="seg.name">
      <li :data-stage-state="seg.state">
        <span class="mobile-ticket-stage-disc" aria-hidden="true"><span x-show="seg.state === 'done'">✓</span></span>
        <span class="mobile-ticket-stage-label" x-text="seg.name"></span>
        <span x-show="seg.state === 'done'" class="sr-only">Complete</span>
        <small x-text="[seg.stopped && mobileStageState(seg), seg.meta].filter(Boolean).join(' · ')"></small>
      </li>
    </template>
  </ul>
</section>`;

const detailFields = `
<section class="archive-rail-fields">
  <h2 class="side-label mb-3">Details</h2>
  <dl class="grid grid-cols-[auto_minmax(0,1fr)] items-start gap-x-4 gap-y-2 font-mono text-[11.5px] text-tx-2">
    <dt>ID</dt><dd x-text="selectedTicket?.id"></dd>
    <dt>Project</dt><dd x-text="archiveDetailProject() || '—'"></dd>
    <dt>Workflow</dt><dd x-text="selectedTicket?.pipeline || '—'"></dd>
    <dt>Agent</dt><dd x-text="selectedTicket?.agent || '—'"></dd>
    <dt>Branch</dt><dd x-text="selectedTicket?.branch || '—'"></dd>
    <dt>Repository</dt><dd x-text="selectedTicket?.path || '—'"></dd>
    <dt>Archived</dt><dd><time :datetime="selectedTicket?.archived_at" x-text="archiveDetailDate()"></time><span x-show="selectedTicket?.archived_by" x-text="' · ' + selectedTicket?.archived_by"></span></dd>
    <template x-for="meter in isMobile ? archiveMeters() : []" :key="meter.k">
      <div class="contents"><dt class="capitalize" x-text="meter.k"></dt><dd :title="meter.title || ''" x-text="meter.v"></dd></div>
    </template>
  </dl>
  <div x-show="selectedTicket?.branch" class="flex flex-wrap gap-2 mt-3">
    <button type="button" class="btn-outline" @click="archiveCopyText(selectedTicket?.branch)">Copy branch</button>
    <button type="button" class="btn-outline" @click="archiveCopyText(selectedTicket.id + ' · ' + selectedTicket.branch)">Copy ID and branch</button>
  </div>
  <div x-show="selectedTicket?.archive_note" class="mt-4">
    <h3 class="side-label mb-2">Archive note</h3>
    <p class="text-[13px] text-tx-2 whitespace-pre-wrap" x-text="selectedTicket?.archive_note"></p>
  </div>
</section>`;

export const ARCHIVE_DETAIL = `
<section class="archive-detail" :class="isMobile && 'mobile-detail archive-detail-phone'" :data-panel="archiveTab" aria-label="Archived ticket"
         x-effect="if (isMobile && archiveTab === 'summary') archiveSelectTab('ticket')">
  <template x-if="isMobile">
    <header class="mobile-detail-header border-0">
      <div class="mobile-detail-route mobile-ticket-route archive-phone-route">
        <button type="button" x-ref="archiveDetailBack" aria-label="Back to archive" @click="archiveBackToList()">${backIcon}</button>
        <div class="mobile-ticket-identity">
          <span class="mobile-ticket-id" x-text="selectedTicket?.id"></span>
          <span class="mobile-ticket-status" :data-status="archiveDetailStatus()" x-text="archiveMobileStatus(archiveDetailStatus())"></span>
        </div>
      </div>
    </header>
  </template>
  <template x-if="!isMobile">
    <div class="archive-detail-top shrink-0">
      ${banner}
      <div class="flex flex-col gap-2.5 px-6 py-4">
        <div class="flex flex-wrap items-center gap-2.5 text-[12px]">
          <span class="status-chip" :data-status="archiveDetailStatus()" x-text="archiveMobileStatus(archiveDetailStatus())"></span>
          ${project}
          <span x-show="selectedTicket?.pipeline" class="pipe-tag" :data-pipe-color="pipelineColorByName(selectedTicket?.pipeline)" x-text="selectedTicket?.pipeline"></span>
        </div>
        ${title}
        ${attribution}
        <div class="ticket-meta">
          <dl class="ticket-meta-list">
            <div class="ticket-meta-item" x-show="selectedTicket?.agent">
              <dt>agent</dt><dd><span class="ticket-meta-value" :title="selectedTicket?.agent" x-text="selectedTicket?.agent"></span></dd>
            </div>
            <div class="ticket-meta-item" x-show="selectedTicket?.path">
              <dt>repo</dt><dd><span class="ticket-meta-path" :title="selectedTicket?.path"><bdi dir="ltr" x-text="selectedTicket?.path"></bdi></span></dd>
            </div>
            <div class="ticket-meta-item">
              <dt>branch</dt><dd><span class="ticket-meta-value" :title="selectedTicket?.branch" x-text="selectedTicket?.branch || '—'"></span></dd>
            </div>
            <div class="ticket-meta-item" x-show="selectedTicket?.created_at">
              <dt>created</dt><dd x-text="selectedTicket?.created_at ? formatAbsDate(selectedTicket.created_at) : ''"></dd>
            </div>
          </dl>
        </div>
      </div>
      ${stageStrip}
    </div>
  </template>
  <div class="archive-detail-body" :class="isMobile && 'mobile-detail-body'">
    <nav class="archive-detail-tabs" :class="isMobile && 'mobile-detail-tabs'" aria-label="Archived ticket panels"
         :style="mobileTicketTabsStyle()" x-effect="if (isMobile) revealMobileTab($el, archiveTab)">
      ${tab('summary', 'Summary', 'x-show="!isMobile"')}
      ${tab('ticket', '<span x-text="isMobile ? \'Ticket\' : \'Description\'"></span>')}
      ${tab('activity', '<span x-text="isMobile ? \'Output\' : \'Activity\'"></span>', 'x-show="isMobile"')}
      ${tab('notes', 'Notes <span class="mobile-tab-count" x-text="noteCount() || \'\'"></span>')}
      ${tab('activity', 'Activity <span class="mobile-tab-count" x-text="selectedTicket?.history?.length || \'\'"></span>', 'x-show="!isMobile"')}
      ${tab('details', '<span x-text="isMobile ? \'Changes\' : \'Details\'"></span>', 'data-archive-details-tab')}
      ${tab('workflow', 'Workflow', 'x-show="showWorkflowGraph(selectedTicket)"')}
      <template x-if="artifactGroups().length">
        ${tab('artifacts', 'Artifacts <span class="mobile-tab-count" x-text="artifactGroups().length"></span>')}
      </template>
    </nav>
    <div x-ref="archiveContent" class="archive-detail-content">
      <div x-show="archiveDetailLoading" class="flex items-center gap-3 p-4 text-sm text-tx-3" role="status">
        <span class="loading-spinner" aria-hidden="true"></span>Loading ticket…
      </div>
      <template x-if="!archiveDetailLoading && archiveTab === 'ticket'">
        <div class="archive-description" :class="isMobile && 'mobile-ticket-overview mobile-ticket-pane'">
          <template x-if="isMobile">
            <div class="flex flex-col gap-4">
              ${title}
              <div class="mobile-ticket-status-line">
                <span class="archive-status-pill mobile-ticket-status" :data-status="archiveDetailStatus()" x-text="archiveMobileStatus(archiveDetailStatus())"></span>
                ${project}
                <span x-show="selectedTicket?.pipeline" class="mobile-ticket-pipeline" x-text="selectedTicket?.pipeline"></span>
                <span x-show="selectedTicket?.agent" class="mobile-ticket-agent" x-text="selectedTicket?.agent"></span>
              </div>
              ${attribution}
              ${banner}
              ${phoneStages}
            </div>
          </template>
          <template x-if="isMobile && ticketDeliverables().length"><div x-html="detailDeliverablesMarkup"></div></template>
          <section aria-label="Description">
            <div x-show="isMobile" class="mobile-ticket-section-head mb-2"><h2>Description</h2></div>
            <div class="ticket-prose ticket-read ticket-desc" x-effect="setProse($el, archiveDescription())"></div>
            <div x-show="archiveDescriptionTail()" class="ticket-prose ticket-read mt-4" x-effect="setProse($el, archiveDescriptionTail())"></div>
            <p x-show="!archiveDescription().trim() && !archiveDescriptionTail().trim()" class="text-sm text-tx-3">No ticket description.</p>
            <button type="button" x-show="selectedTicket?.notes?.length && descriptionHasNotes(selectedTicket)" class="archive-notes-link" @click="archiveSelectTab('notes')">Notes on this ticket are on the Notes tab.</button>
          </section>
          <div x-show="selectedTicket?.bot_actions?.length" x-html="detailBotActionsMarkup"></div>
        </div>
      </template>
      <template x-if="!archiveDetailLoading && archiveTab === 'summary'">
        <div class="archive-detail-inset max-w-[760px] flex flex-col gap-4">
          <div x-show="finalSummary()" class="final-card">
            <div class="final-card-head"><span class="final-card-dot"></span><h2 class="final-card-name">Final outcome</h2></div>
            <div class="ticket-prose final-card-body" x-effect="setSummaryProse($el, finalSummary())"></div>
          </div>
          <template x-if="ticketDeliverables().length"><div x-html="detailDeliverablesMarkup"></div></template>
          <div x-show="selectedTicket?.summary && selectedTicket.summary !== finalSummary()" class="ticket-prose ticket-read" x-effect="setSummaryProse($el, selectedTicket?.summary || '')"></div>
          <p x-show="!finalSummary() && !selectedTicket?.summary" class="text-sm text-tx-3">No ticket summary was recorded.</p>
          <p x-show="selectedTicket?.last_error" class="text-sm text-err whitespace-pre-wrap" x-text="selectedTicket?.last_error"></p>
        </div>
      </template>
      <template x-if="!archiveDetailLoading && archiveTab === 'notes'">
        <div class="h-full">
          <template x-if="selectedTicket?.notes?.length"><div class="h-full" x-html="detailNotesMarkup"></div></template>
          <p x-show="!selectedTicket?.notes?.length" class="archive-detail-inset text-sm text-tx-3">No notes were recorded.</p>
        </div>
      </template>
      <template x-if="archiveTab === 'workflow' && showWorkflowGraph(selectedTicket)"><div x-html="detailWorkflowMarkup"></div></template>
      <template x-if="!archiveDetailLoading && archiveTab === 'artifacts'">
        <div class="h-full" data-detail-scroll="artifacts" x-html="artifactPanelMarkup"></div>
      </template>
      <template x-if="!archiveDetailLoading && archiveTab === 'activity'">
        <div class="archive-detail-inset flex flex-col gap-3">
          <div class="flex flex-wrap items-center gap-x-4 gap-y-2 text-[12px] text-tx-3">
            <label x-show="outputRuns().length" class="flex items-center gap-2 min-w-0">Run
              <select aria-label="Run" class="min-w-0 max-w-full bg-surface-900 border border-edge-input rounded-md px-2 py-1"
                      @change="const run = outputRuns().find(run => run.key === $event.target.value); if (run) archiveSelectRun(run.stage, run.run)">
                <template x-for="run in outputRuns()" :key="run.key"><option :value="run.key" :selected="run.key === outputRunKey()" x-text="run.label"></option></template>
              </select>
            </label>
            <span x-show="tapeTokens(activity?.tape)" class="font-mono" x-text="tapeTokens(activity?.tape) + ' tokens'"></span>
          </div>
          <div x-html="detailRunEvidenceMarkup"></div>
          <div x-show="activityHistoryRecord()" class="flex flex-wrap gap-2 font-mono text-[11px] text-tx-3">
            <span x-show="Number.isInteger(activityHistoryRecord()?.exit_code)" x-text="'Runner exit ' + activityHistoryRecord()?.exit_code"></span>
            <span x-show="activityHistoryRecord()?.invocation_id" x-text="'Invocation ' + activityHistoryRecord()?.invocation_id"></span>
            <span x-show="activityHistoryRecord()?.imported" x-text="[activityHistoryRecord()?.started_at, activityHistoryRecord()?.completed_at].filter(Boolean).map(at => formatAbsDate(at)).join(' / ')"></span>
          </div>
          <p x-show="activityLoading" role="status" class="text-sm text-tx-3">Loading activity…</p>
          <div x-show="activityError" role="alert" class="text-sm text-err">
            <span x-text="activityError"></span> <button type="button" class="underline" @click="fetchActivity(activityStage, activityRun)">Retry activity</button>
          </div>
          <p x-show="activity?.stale" class="text-xs text-warn">No structured record was kept for this run. Showing the latest output for its stage.</p>
          <template x-if="activity?.tape"><div x-html="activityTapeMarkup"></div></template>
          <template x-if="activity?.content">
            <details :open="!activity?.tape" class="archive-log">
              <summary class="text-sm text-tx-3" x-text="activity?.content_truncated ? 'Log tail' : 'Plain text log'"></summary>
              <pre class="mt-2 p-3 rounded-lg bg-surface-deep font-mono text-xs leading-relaxed text-tx-log whitespace-pre-wrap break-words" x-effect="setLogHTML($el, activity?.content || '')"></pre>
            </details>
          </template>
          <p x-show="!activityLoading && !activityError && activityStage && !importedRun(activityStage, activityRun) && !(activity?.content || activity?.tape?.events?.length)" class="text-sm text-tx-3">No log was retained for this run.</p>
        </div>
      </template>
    </div>
    <aside x-ref="archiveRail" class="archive-detail-rail" aria-label="Archived ticket details">
      <template x-if="!archiveDetailLoading">
        <div class="archive-rail-content">
          ${detailFields}
          <div class="archive-rail-changes">
            <template x-if="selectedTicket?.branch"><div x-html="detailChangesMarkup"></div></template>
            <section x-show="!selectedTicket?.branch" aria-label="Changes">
              <h2 class="side-label mb-2">Changes</h2>
              <p class="text-[13px] leading-relaxed text-tx-3">This ticket never had a branch, so there are no commits to show.</p>
            </section>
          </div>
        </div>
      </template>
    </aside>
  </div>
  <template x-if="isMobile"><footer class="mobile-detail-actions" x-html="archiveActionsMarkup"></footer></template>
</section>`;
