import { DETAIL_METADATA } from './detail_markup/metadata.js';
import { DETAIL_INPUTS, DETAIL_TEMPLATE_ATTRIBUTION, DETAIL_WORKFLOW_INPUT_DIALOG } from './detail_markup/inputs.js';
import { DETAIL_RELATIONSHIPS } from './detail_markup/relationships.js';
import { DETAIL_NOTES } from './detail_markup/notes.js';
import { DETAIL_SESSION_CONTROLS } from './detail_markup/session.js';
import { DETAIL_RUN_EVIDENCE, DETAIL_CHANGES, DETAIL_HISTORY, DETAIL_BLOCKER, DETAIL_RUNS } from './detail_markup/results.js';
import { DETAIL_WORKFLOW, DETAIL_WORKFLOW_RELEASE, DETAIL_WORKFLOW_TRACE } from './detail_markup/workflow.js';
import { collectDeliverables, collectWaitDeliverables, deliverablesMarkup, formatCaptureSize } from './detail_markup/deliverables.js';
import { DETAIL_FOLLOW_UP } from './detail_markup/follow_up.js';
import { runSeconds } from './format.js';

const botActionsLink = `:href="botsHash(receipt.bot_id, { tab: 'actions' })" @click.prevent="botsOpen(receipt.bot_id, { tab: 'actions' })"`;
const botSourceLink = `:href="botsSourceHash(receipt.bot_id, receipt.source)" @click.prevent="botsOpenSource(receipt.bot_id, receipt.source)" x-text="botsSourceLabel(receipt.source)"`;
const botTile = size => `<span class="bot-tile bot-tile-${size}" :data-pipe-color="botsIdentityHue(receipt.bot_id)" aria-hidden="true" x-text="botsMonogram(receipt.name || receipt.bot_id)"></span>`;

const DETAIL_BOT_ATTRIBUTION = `
<template x-if="detailBotFiler()">
  <div x-data="{ get receipt() { return detailBotFiler() || {} } }"
       class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[12.5px] text-tx-3 [overflow-wrap:anywhere]">
    ${botTile('inline')}
    <span>Filed by <a ${botActionsLink} class="font-semibold text-tx-hi hover:text-accent hover:underline" x-text="receipt.name || receipt.bot_id"></a></span>
    <template x-if="detailBotHasSource(receipt.source)">
      <span>from <a ${botSourceLink} class="text-accent hover:underline"></a></span>
    </template>
    <span x-show="receipt.at" class="font-mono text-[11px] text-tx-4"><span aria-hidden="true">· </span><time :datetime="receipt.at" x-text="botsAge(receipt.at)"></time></span>
  </div>
</template>`;

const DETAIL_BOT_ACTIONS = `
<template x-if="selectedTicket?.bot_actions?.length">
  <section aria-label="Bot actions" class="[overflow-wrap:anywhere]">
    <div class="flex items-center gap-2.5 mb-1">
      <h2 class="side-label">Bot actions <span class="font-normal text-tx-4" x-text="selectedTicket?.bot_actions?.length"></span></h2>
      <span class="flex-1 h-px bg-surface-700/80" aria-hidden="true"></span>
    </div>
    <ul>
      <template x-for="receipt in selectedTicket?.bot_actions || []" :key="receipt.bot_id + ':' + receipt.id">
        <li class="flex flex-wrap items-center gap-x-2.5 gap-y-1.5 py-[9px] border-b border-surface-700/[.45]">
          ${botTile('xs')}
          <a ${botActionsLink} class="text-[13px] font-semibold text-tx-hi hover:text-accent hover:underline" x-text="receipt.name || receipt.bot_id"></a>
          <code class="rounded border border-edge-input bg-surface-850 px-1.5 py-px font-mono text-[10.5px] text-tx-2" x-text="receipt.action"></code>
          <span class="font-mono text-[11px]" :class="receipt.outcome === 'committed' ? 'text-ok' : 'text-tx-3'" x-text="receipt.outcome"></span>
          <span class="flex-1" aria-hidden="true"></span>
          <template x-if="detailBotHasSource(receipt.source)">
            <a ${botSourceLink} class="font-mono text-[11px] text-accent hover:underline"></a>
          </template>
          <time x-show="receipt.at" :datetime="receipt.at" class="font-mono text-[10.5px] text-tx-4" x-text="botsAge(receipt.at)"></time>
        </li>
      </template>
    </ul>
  </section>
</template>`;

const RUN_STATE = { complete: 'done', failed: 'failed', protocol_error: 'failed', blocked: 'paused', waiting: 'paused' };

// Constant x-html companions, like the Agent picker. No editor, request or
// terminal ownership here; responsive shells mount only one set at a time.
export function kontoraDetailMarkup() {
  return {
    detailMetadataMarkup: DETAIL_METADATA,
    detailInputsMarkup: DETAIL_INPUTS,
    detailTemplateAttributionMarkup: DETAIL_TEMPLATE_ATTRIBUTION,
    detailWorkflowInputDialogMarkup: DETAIL_WORKFLOW_INPUT_DIALOG,
    detailRelationshipsMarkup: DETAIL_RELATIONSHIPS,
    detailNotesMarkup: DETAIL_NOTES,
    detailDocumentStatusMarkup: `
      <div class="flex items-center gap-3 p-4 text-sm text-tx-3" role="status">
        <span x-text="ticketDocumentError || 'Loading description and notes…'"></span>
        <button type="button" x-show="ticketDocumentError" @click="retryTicketDocument()" class="text-accent hover:underline">Retry</button>
      </div>`,
    detailSessionControlsMarkup: DETAIL_SESSION_CONTROLS,
    detailRunEvidenceMarkup: DETAIL_RUN_EVIDENCE,
    detailChangesMarkup: DETAIL_CHANGES,
    detailHistoryMarkup: DETAIL_HISTORY,
    detailRunsMarkup: DETAIL_RUNS,
    detailBlockerMarkup: DETAIL_BLOCKER,
    detailDeliverablesMarkup: deliverablesMarkup('ticketDeliverables()', { followUp: true }),
    detailFollowUpMarkup: DETAIL_FOLLOW_UP,
    detailBotAttributionMarkup: DETAIL_BOT_ATTRIBUTION,
    detailBotActionsMarkup: DETAIL_BOT_ACTIONS,
    detailWorkflowMarkup: DETAIL_WORKFLOW,
    detailWorkflowReleaseMarkup: DETAIL_WORKFLOW_RELEASE,
    detailWorkflowTraceMarkup: DETAIL_WORKFLOW_TRACE,

    // Which ticket's Run settings popover is open. Keyed by ticket so moving
    // to another ticket closes it without a reset hook.
    runSettingsTicket: null,
    // The run the Overview shows, chosen in the runs rail. Keyed by ticket for
    // the same reason; without a choice the Overview shows the latest run.
    overviewRun: null,

    detailBotFiler() {
      return this.selectedTicket?.bot_actions?.find(receipt => receipt.action === 'ticket.create' && receipt.outcome === 'committed');
    },
    detailBotHasSource(source) {
      return !!(source?.turn || (source?.automation_id && source.run));
    },

    ticketDeliverables(ticket = this.selectedTicket) {
      if (!ticket || ticket._graphDetailPending) return [];
      const execution = ticket.graph_execution;
      return [
        ...collectWaitDeliverables(execution),
        ...collectDeliverables(this.historyArtifactRuns(ticket), execution?.execution_id, this.deliverableRunsURL(ticket)),
        ...[...(execution?.previous_executions || [])].reverse().flatMap(prev => collectWaitDeliverables(prev, '', true)),
      ];
    },

    waitDeliverables: collectWaitDeliverables,

    // Visits include hidden single runs and live attempts without history.
    // Never use the ticket-wide latest revision for a restarted execution.
    nodeArtifact(node) {
      if (node.type !== 'artifact') return null;
      for (let i = node.visits.length - 1; i >= 0; i--) {
        const attempts = node.visits[i].attempts;
        for (let j = attempts.length - 1; j >= 0; j--) {
          const page = this.workflowRunArtifact(attempts[j].row);
          if (page?.node === node.id) return page;
        }
      }
      return null;
    },

    nodeDeliverables(node) {
      if (this.selectedTicket?._graphDetailPending) return [];
      const rows = node.visits.flatMap(visit => visit.attempts.map(attempt => attempt.row));
      return [
        ...collectWaitDeliverables(this.selectedTicket?.graph_execution, node.id),
        ...collectDeliverables(rows, '', this.deliverableRunsURL(this.selectedTicket)),
      ];
    },

    runDeliverables(row) {
      return collectDeliverables([row], '', this.deliverableRunsURL(this.selectedTicket));
    },

    // Folder tickets have no route for captured files.
    deliverableRunsURL(ticket) {
      return ticket?.id && !this.isFolder(ticket) ? this.ticketURL(ticket, '/runs/') : '';
    },

    formatCaptureSize,

    detailSelectedRun() {
      if (this.outputTab() === 'session') return null;
      return this.activityHistoryRecord();
    },

    detailSelectedRunCost() {
      const entry = this.detailSelectedRun();
      if (!entry || entry.imported || this.isFolder(this.selectedTicket)) return null;
      const index = (this.outputSubject()?.history || []).indexOf(entry);
      return index < 0 ? null : this.ticketRunCost(index);
    },

    runSettingsShown() {
      const t = this.selectedTicket;
      return !!t && this.runSettingsTicket !== null && this.runSettingsTicket === this.ticketKey(t);
    },

    toggleRunSettings() {
      if (this.runSettingsShown()) {
        this.closeRunSettings();
        return;
      }
      const t = this.selectedTicket;
      if (!t) return;
      this.runSettingsTicket = this.ticketKey(t);
      this._activateTicketPane('run-settings');
    },

    closeRunSettings(focusTrigger = false) {
      if (this.runSettingsTicket === null) return;
      this.runSettingsTicket = null;
      if (focusTrigger) this.$nextTick?.(() => this.$refs?.runSettingsTrigger?.focus());
    },

    // The branch's base for the header: the base the changes were compared
    // against, else the stored base. Empty when neither is known.
    ticketMetaBase() {
      const t = this.selectedTicket;
      if (!t?.branch) return '';
      return (!this.isFolder(t) && this.ticketChanges?.base) || t.base_branch || '';
    },

    // The newest commit on the branch, for the header. The daemon lists
    // commits newest first.
    ticketMetaCommit() {
      const commits = (!this.isFolder(this.selectedTicket) && this.ticketChanges?.commits) || [];
      if (!commits.length) return null;
      return { sha: commits[0].sha, subject: commits[0].subject || '', more: commits.length - 1 };
    },

    // One row per run for the runs rail, oldest first like the stage ribbon,
    // plus the run in flight. The rail is the only list of runs on desktop.
    railRuns() {
      const t = this.selectedTicket;
      if (!t) return [];
      const folder = this.isFolder(t);
      const rows = this.historyArtifactRuns(t).map(row => {
        const h = row.history;
        const outcome = this.runOutcomeLabel(h);
        const seconds = runSeconds(h);
        // The provider prefix repeats on every row; the title keeps it.
        const settings = [(h.model || '').split('/').pop(), h.effort].filter(Boolean).join(' · ');
        const attempt = 'attempt ' + (h.node_visit_id ? (h.visit_attempt || 1) : row.run + 1) + (h.continuation ? ' · continuation' : '');
        return {
          key: row.key, stage: row.stage, run: row.run, historyIndex: row.historyIndex, imported: row.imported, live: false,
          name: h.kind === 'annotation' ? row.stage + ' · annotation' : h.kind === 'action' ? 'action · ' + (h.template || '') : row.stage,
          meta: [attempt, settings, row.imported ? 'imported' : ''].filter(Boolean).join(' · '),
          metaTitle: [this.historyLabel(h), this.historySettings(h)].filter(Boolean).join(' · '),
          outcome, state: RUN_STATE[outcome] || 'unknown',
          time: seconds > 0 ? this.formatSeconds(seconds) : '',
          cost: folder || row.imported ? null : this.ticketRunCost(row.historyIndex),
          verdict: (h.verdict || '').replace(/_/g, ' '),
        };
      });
      const live = this.isFolder(t) || this.serverOffline(t) ? null : this.runningRun();
      if (live) {
        const graph = t.graph_execution;
        rows.push({
          key: live.stage + '#' + live.run, stage: live.stage, run: live.run, historyIndex: null, imported: false, live: true,
          name: live.stage,
          meta: 'attempt ' + (graph ? (graph.attempt || 0) + 1 : live.run + 1),
          metaTitle: '', outcome: 'running', state: 'running',
          time: this.formatDuration(t), cost: null, verdict: '',
        });
      }
      rows.forEach((row, i) => { row.latest = !row.live && i === rows.length - 1; });
      return rows;
    },

    // The ticket this one waits on. While it is queued the line under the
    // header already names the holder, so the strip leaves it out.
    ticketMetaHolder() {
      const holder = this.dependsOn().holder;
      if (!holder || this.queueReason(this.selectedTicket)?.id) return null;
      const known = this.relationKnown(holder);
      return { ref: holder, known, label: holder.id + ' · ' + (known ? this.statusLabel(holder.status) : 'not found') };
    },

    runRowAria(row) {
      return [row.name, row.meta, row.live ? 'running' : row.outcome, row.verdict, row.time,
        this.costLabel(row.cost) && this.costLabel(row.cost) !== '—' ? this.costLabel(row.cost) : ''].filter(Boolean).join(', ');
    },

    // The highlighted row: the run on screen in Activity or the live session,
    // otherwise the run the Overview shows.
    railRunKey() {
      if (this.activeTab === 'activity' || this.activeTab === 'session') {
        const key = this.outputRunKey();
        if (key) return key;
        const target = this.activityTarget();
        return target ? target.stage + '#' + target.run : '';
      }
      return this.overviewRunKey();
    },

    overviewRunKey() {
      const t = this.selectedTicket;
      if (!t) return '';
      const rows = this.historyArtifactRuns(t);
      const picked = this.overviewRun && this.overviewRun.ticket === this.ticketKey(t) ? this.overviewRun.key : '';
      return picked && rows.some(row => row.key === picked) ? picked : (rows.at(-1)?.key || '');
    },

    overviewCard() {
      const t = this.selectedTicket;
      if (!t) return null;
      const rows = this.historyArtifactRuns(t);
      const key = this.overviewRunKey();
      const row = rows.find(r => r.key === key);
      if (!row) return null;
      return { ...this._summaryCard(row), latest: row === rows.at(-1) };
    },

    // A summary set by hand belongs to no run, so it stays above the run.
    overviewTicketSummary() {
      const first = this.summaryCards()[0];
      return first && first.run < 0 ? first : null;
    },

    // A row opens its log while a log is on screen, and its summary otherwise.
    pickRailRun(row) {
      const t = this.selectedTicket;
      if (!t || !row) return;
      if (row.live) {
        if (this.hasLiveTerminal(t)) this.switchTab('session');
        else this.openActivity(row.stage, row.run);
        return;
      }
      this.overviewRun = { ticket: this.ticketKey(t), key: row.key };
      // An action keeps its own log, which the Overview links to.
      if (this.historyArtifactRuns(t).find(r => r.key === row.key)?.history?.kind === 'action') {
        if (this.activeTab !== 'summary' && this.showSummaryTab()) this.switchTab('summary');
        return;
      }
      const toLog = this.activeTab === 'activity' || this.activeTab === 'session' || !this.showSummaryTab();
      if (toLog && !this.isFolder(t) && !this.serverOffline(t)) this.openActivity(row.stage, row.run);
      else if (this.activeTab !== 'summary' && this.showSummaryTab()) this.switchTab('summary');
    },

    // Whether the rail takes its column. In a live session the rail is the
    // Details drawer instead. The rail always holds the Details block, so a
    // ticket with no runs still has one.
    railVisible() {
      return this.activeTab !== 'workflow' && !this.desktopSessionActive();
    },
  };
}
