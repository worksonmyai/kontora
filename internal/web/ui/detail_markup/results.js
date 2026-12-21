// Recorded evidence and committed-file statistics, independent of top-level summary.
export const DETAIL_RUN_EVIDENCE = `
<section class="detail-run-evidence detail-shared" aria-label="Selected run evidence">
  <template x-if="detailSelectedRun()"><div class="flex flex-col gap-2">
    <div class="flex flex-wrap items-baseline gap-2 text-xs"><strong class="text-tx-2" x-text="historyLabel(detailSelectedRun())"></strong><span :class="runOutcomeClass(detailSelectedRun())" x-text="runOutcomeLabel(detailSelectedRun())"></span><span class="text-tx-3" x-text="formatElapsed(detailSelectedRun().started_at, detailSelectedRun().completed_at)"></span><span class="font-mono text-tx-3" :title="costTooltip(detailSelectedRunCost())" x-text="costLabel(detailSelectedRunCost())"></span></div>
    <p x-show="detailSelectedRun().outcome_reason" class="text-xs text-tx-3 whitespace-pre-wrap" x-text="detailSelectedRun().outcome_reason"></p>
    <div x-show="detailSelectedRun().summary" class="ticket-prose ticket-read text-sm" x-effect="setProse($el, detailSelectedRun().summary || '')"></div>
    <p x-show="historyProvenance(detailSelectedRun())" class="text-xs text-tx-3 whitespace-pre-wrap" x-text="historyProvenance(detailSelectedRun())"></p>
    <p x-show="detailSelectedRun().imported || isFolder(selectedTicket)" class="text-xs text-tx-3">Imported history is readable here. Local terminal, transcript and stage logs are not available for this record.</p>
  </div></template>
  <p x-show="!detailSelectedRun() && executionActive(outputSubject())" class="text-xs text-tx-3">Run in progress. Recorded outcome and summary appear when it completes.</p>
  <p x-show="!detailSelectedRun() && !executionActive(outputSubject()) && !outputRuns().length" class="text-xs text-tx-3">No recorded runs yet.</p>
</section>`;

const REVIEW_EVIDENCE = `
<template x-if="reviewOwner() && (reviewRows().length || reviewChoice?.owner === reviewOwner())">
  <section data-review-evidence aria-label="Review evidence" class="flex flex-col gap-3 min-w-0 text-sm [overflow-wrap:anywhere]">
    <h3 class="side-label">Review evidence</h3>
    <div class="flex flex-wrap items-center gap-2">
      <select aria-label="Review report" class="min-w-0 max-w-full min-h-11 rounded-md border border-edge-input bg-surface-900 px-2 text-sm text-tx"
              @change="reviewChoice = { owner: reviewOwner(), id: $event.target.value }">
        <template x-if="!selectedReviewID"><option value="" disabled selected>Report unavailable</option></template>
        <template x-for="row in reviewRows()" :key="row.scope">
          <option :value="row.report.id" :selected="row.report.id === selectedReviewID" x-text="row.label + ' · ' + formatAbsDate(row.report.recorded_at)"></option>
        </template>
      </select>
      <button type="button" x-show="selectedReviewID" @click="openActivity(reviewSelection().stage, reviewSelection().run)" class="min-h-11 text-accent">Open run</button>
    </div>
    <p x-show="!selectedReviewID" role="alert" class="text-warn">The selected report is no longer available.</p>
    <template x-for="row in reviewRows().filter(r => r.scope === selectedReviewScope)" :key="row.scope">
      <div class="flex flex-col gap-3 min-w-0">
        <div class="flex flex-wrap items-baseline gap-2 text-xs text-tx-3">
          <strong :class="row.historical ? 'text-warn' : 'text-tx-2'" x-text="row.historical ? 'Historical evidence' : 'Saved evidence'"></strong>
          <span x-text="row.stage + ' · run ' + (row.run + 1)"></span>
          <time :datetime="row.report.recorded_at" x-text="formatAbsDate(row.report.recorded_at)"></time>
          <template x-if="row.pr"><a :href="row.pr.url" target="_blank" rel="noopener noreferrer" class="text-accent" x-text="row.pr.repo + ' #' + row.pr.number"></a></template>
          <span x-show="row.report.head" class="font-mono break-all" x-text="'Checkout HEAD: ' + row.report.head"></span>
        </div>
        <div x-html="reviewPluginHTML()" @click="pluginViewClick($event)"></div>
        <p x-show="reviewLoading" role="status" class="text-tx-3">Loading saved report…</p>
        <p x-show="reviewUnavailable" role="alert" class="text-warn">Saved report unavailable. <button type="button" class="underline" @click="syncReviewEvidence()">Retry report</button></p>
        <div class="ticket-prose ticket-read overflow-x-auto" x-html="reviewHTML"></div>
        <template x-for="(url, i) in row.images" :key="url">
          <div x-data="{ failed: false }">
            <a x-show="!failed" :href="url" target="_blank" rel="noopener noreferrer"><img class="max-w-full rounded-md" :alt="'Review screenshot ' + (i + 1)" @error="failed = true" :src="url"></a>
            <p x-show="failed" class="text-warn" x-text="'Review screenshot ' + (i + 1) + ' unavailable.'"></p>
          </div>
        </template>
      </div>
    </template>
  </section>
</template>`;

export const DETAIL_CHANGES = `
<section class="detail-changes detail-shared flex flex-col gap-4" aria-label="Changes">
  <div class="flex flex-wrap items-center gap-3"><h2 class="side-label">Changes</h2><span x-show="canCompareChanges() && ticketChanges?.base" class="text-xs text-tx-3" x-text="'vs ' + ticketChanges?.base"></span><button type="button" x-show="canCompareChanges()" :disabled="ticketChangesLoading" @click="fetchChanges(ticketKey(selectedTicket))" class="ml-auto text-xs text-accent">Refresh changes</button></div>
  ${REVIEW_EVIDENCE}
  <p x-show="isFolder(selectedTicket)" class="text-xs text-tx-3">Changes are unavailable for tickets from other folders.</p>
  <p x-show="selectedTicket && !isFolder(selectedTicket) && !selectedTicket.branch" class="text-sm text-tx-3">This ticket has no branch yet.</p>
  <p x-show="!isFolder(selectedTicket) && selectedTicket?.branch && !selectedTicket.path" class="text-sm text-tx-3">Cannot compare commits: no repository path is stored for this ticket.</p>
  <template x-if="canCompareChanges() && ticketChangesLoading"><p role="status" class="text-sm text-tx-3">Loading changes…</p></template>
  <div x-show="canCompareChanges() && ticketChangesError" role="alert" class="text-sm text-err"><p class="whitespace-pre-wrap" x-text="ticketChangesError"></p><button type="button" :disabled="ticketChangesLoading" @click="fetchChanges(ticketKey(selectedTicket))" class="underline">Retry changes</button></div>
  <template x-if="canCompareChanges() && !ticketChangesLoading && !ticketChangesError"><div class="flex flex-col gap-4">
    <p x-show="!ticketChanges?.commits?.length && !ticketChanges?.files?.length" class="text-sm text-tx-3" x-text="diffEmptyText()"></p>
    <template x-if="ticketChanges?.commits?.length"><div class="flex flex-col gap-2"><h3 class="side-label">Commits</h3><template x-for="c in ticketChanges.commits" :key="c.sha"><div class="detail-commit"><span class="font-mono text-xs text-tx-3" x-text="c.sha"></span><span class="text-sm text-tx-2" x-text="c.subject"></span></div></template></div></template>
    <template x-if="ticketChanges?.files?.length"><div class="flex flex-col gap-2"><div class="flex flex-wrap gap-3 text-xs"><h3 class="side-label" x-text="churn().count + ' changed files'"></h3><span class="font-mono text-ok" x-text="'+' + churn().added"></span><span class="font-mono text-err" x-text="'−' + churn().deleted"></span></div><template x-for="f in ticketChanges.files" :key="f.path"><div class="detail-file font-mono text-xs"><span class="text-tx-2" x-text="f.path"></span><span class="text-ok" x-text="'+' + f.added"></span><span class="text-err" x-text="'−' + f.deleted"></span></div></template></div></template>
  </div></template>
  <template x-if="showReviewWorktree()"><section class="flex flex-col gap-2 text-sm text-tx-3">
    <h3 class="side-label">Review the worktree</h3>
    <dl class="flex flex-col gap-2">
      <div><dt>Repository</dt><dd class="font-mono select-text break-all" x-text="selectedTicket.path || 'No repository path stored for this ticket.'"></dd></div>
      <div><dt>Branch</dt><dd class="font-mono select-text break-all" x-text="selectedTicket.branch || 'No branch stored for this ticket.'"></dd></div>
    </dl>
    <template x-if="selectedTicket.path && selectedTicket.branch"><div class="flex flex-col gap-2">
      <p>On the daemon host, run <code>git worktree list</code> from the repository above. Find the worktree for the stored branch.</p>
      <p>In that worktree, run <code>git status --short</code> and <code>git diff HEAD</code>. Inspect untracked files separately.</p>
      <p>An empty committed comparison does not mean the worktree is clean. If Git lists no matching worktree, the browser cannot verify uncommitted changes.</p>
    </div></template>
  </section></template>
</section>`;

export const DETAIL_BLOCKER = `
<template x-if="summaryBlocker">
  <section class="summary-blocker" aria-label="Run blocker" x-data="{ get blocker() { return summaryBlocker || {} } }">
    <div class="summary-blocker-status">
      <span class="summary-blocker-dot" aria-hidden="true"></span>
      <h2 x-text="(blocker.outcome === 'waiting' ? 'Waiting' : 'Blocked') + ' after ' + blocker.attempts + (blocker.attempts === 1 ? ' attempt' : ' attempts')"></h2>
      <span x-show="blocker.errorKind" class="font-mono text-[11px] text-tx-log" x-text="blocker.errorKind"></span>
    </div>
    <div x-show="blocker.nextStep">
      <h3 class="side-label">Next step</h3>
      <p class="summary-blocker-next" x-text="blocker.nextStep"></p>
    </div>
    <div x-show="blocker.why" class="summary-blocker-why">
      <h3 class="side-label">Why it stopped</h3>
      <p x-text="blocker.why"></p>
    </div>
  </section>
</template>`;

// Desktop runs rail: one compact row per run. The row's words carry the state
// (an outcome other than complete, live, a verdict), so color is never the only
// signal. The full outcome text lives on the Overview, not here.
export const DETAIL_RUNS = `
<section class="runs-rail" aria-labelledby="runs-rail-title" x-data="{ runs: [], currentRunKey: '' }"
         x-effect="runs = railRuns()">
  <div class="runs-rail-head"><h2 id="runs-rail-title" class="side-label">Runs</h2><span class="num font-mono text-[10.5px] text-tx-log" x-text="runs.length"></span></div>
  <ol class="runs-rail-list" x-effect="currentRunKey = railRunKey()">
    <template x-for="row in runs" :key="row.key">
      <li><button type="button" class="run-row" :data-run-key="row.key" :aria-current="row.key === currentRunKey ? 'true' : null" :aria-label="runRowAria(row)" @click="pickRailRun(row)">
        <span class="run-row-line">
          <span class="run-row-dot" :data-state="row.state" aria-hidden="true"></span>
          <span class="run-row-name" x-text="row.name"></span>
          <span x-show="row.live" class="run-row-tag" data-live>live</span>
          <span x-show="row.latest" class="run-row-tag">latest</span>
          <span class="flex-1"></span>
          <span class="run-row-time num" x-text="row.time"></span>
          <span class="run-row-cost num" :title="costTooltip(row.cost)" x-text="costLabel(row.cost)"></span>
        </span>
        <span class="run-row-meta" :title="row.metaTitle" x-text="row.meta"></span>
        <span x-show="!row.live && row.outcome !== 'complete'" class="run-row-outcome" :class="runOutcomeClass({ run_outcome: row.outcome })" x-text="row.outcome"></span>
        <span x-show="row.verdict" class="run-row-verdict" x-text="row.verdict"></span>
      </button></li>
    </template>
  </ol>
</section>`;

export const DETAIL_HISTORY = `
<section class="detail-history detail-shared flex flex-col gap-2" aria-label="Run history">
  <h2 class="side-label">History</h2>
  <template x-for="(h, hi) in selectedTicket?.history || []" :key="hi"><button type="button" @click="openActivity(h.stage, historyArtifactRun(hi))" :disabled="isFolder(selectedTicket) || serverOffline(selectedTicket)" class="detail-reference text-left" x-data="{ get overviewBlocker() { return isMobile && detailTab === 'ticket' ? summaryBlocker : null } }">
    <span class="flex flex-wrap items-baseline gap-2 text-xs"><span :class="runOutcomeClass(h)" x-text="runOutcomeLabel(h)"></span><span class="text-tx-2" x-text="historyLabel(h)"></span><span x-show="h.imported" class="text-tx-3">Imported</span><span class="font-mono text-tx-3" :title="costTooltip(ticketRunCost(hi))" x-text="!isSecondary(selectedTicket) && !h.imported ? costLabel(ticketRunCost(hi)) : ''"></span></span>
    <span class="detail-reference-meta"><span x-text="'runner exit ' + h.exit_code"></span><span x-text="formatElapsed(h.started_at, h.completed_at)"></span><span x-text="historySettings(h)"></span></span>
    <span x-show="h.outcome_reason && overviewBlocker?.historyIndex !== hi" class="text-xs text-tx-3" x-text="overviewBlocker?.nextStep ? whyStopped(h) : h.outcome_reason"></span><span x-show="h.invocation_id" class="text-xs text-tx-3 break-all" x-text="'Invocation ' + h.invocation_id"></span>
    <span x-show="isFolder(selectedTicket) || h.imported" class="text-xs text-tx-3" x-text="[h.started_at, h.completed_at].filter(Boolean).map(at => formatAbsDate(at)).join(' / ')"></span>
    <span x-show="(isFolder(selectedTicket) || h.imported) && h.summary" class="text-sm text-tx-3 whitespace-pre-wrap" x-text="h.summary"></span><span x-data="{ get provenance() { return historyProvenance(h, { showNext: overviewBlocker?.historyIndex !== hi && (!overviewBlocker?.nextStep || overviewBlocker.nextStep !== h.next_step?.trim()) }) } }" x-show="provenance" class="text-xs text-tx-3 whitespace-pre-wrap" x-text="provenance"></span>
  </button></template>
</section>`;
