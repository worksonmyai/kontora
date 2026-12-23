import { isoToLocalInput, parseScheduleInput, runSeconds, scheduleChipLabel, scheduleMinLocal } from './format.js';
import { highlightMarkdown, renderReviewMarkdown } from './markdown.js';
import { parsePRLink } from './pr_field.js';
import { termState } from './terminal.js';
import { parseBotsRoute } from './bots.js';
import { ownCardMenuPlacement } from './board.js';
import { editorRecovery } from './editor_recovery.js';
import { savedTicketAgent } from './run_confirm.js';

const SETTINGS_ROUTE_KEYS = ['general', 'environment', 'agents', 'stages', 'pipelines', 'templates', 'projects',
  'web', 'assistant', 'plannotator', 'notifications', 'statuses', 'display'];
const HISTORY_KEY = '__kontoraHistory';
const HISTORY_DESTINATION = Symbol('settings history destination');
const SESSION_HEADER_PREF = 'kontora-session-header-expanded';
const SESSION_FOCUS_PREF = 'kontora-session-focus';
const DETAIL_STATUS_ORDER = ['open', 'todo', 'in_progress', 'paused', 'human_review', 'done', 'cancelled'];
function sessionPreference(key) {
  try { return localStorage.getItem(key) === '1'; } catch { return false; }
}
function saveSessionPreference(key, enabled) {
  try { localStorage.setItem(key, enabled ? '1' : '0'); } catch {}
}
const historyIdentity = () => Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
function historyMetadata(state) {
  const m = state?.[HISTORY_KEY];
  return m && typeof m.id === 'string' && typeof m.entry === 'string' && Number.isSafeInteger(m.index) ? m : null;
}
function historyState(metadata) {
  const { id, entry, index, mobileParent, mobileList } = metadata;
  return { ...history.state, [HISTORY_KEY]: {
    id, entry, index, mobileParent, mobileList: mobileList && JSON.parse(JSON.stringify(mobileList)),
  } };
}
function historySignature(entry) { return JSON.stringify([entry.id, entry.entry, entry.hash]); }
function historyPosition() {
  const index = window.navigation?.currentEntry?.index;
  return Number.isSafeInteger(index) && index >= 0 ? index : null;
}

// Only selectTicket may use these responses, including a 401. The exact
// read can still redirect to Archive or reject a different source.
function startRelatedReads(id) {
  const controller = new AbortController();
  const url = '/api/tickets/' + encodeURIComponent(id);
  const read = async suffix => {
    try { return await fetch(url + suffix, { signal: controller.signal }); }
    catch { return null; }
  };
  return { controller, cost: read('/cost'), chain: read('/chain'), changes: read('/changes?view=opening') };
}

// The ticket detail panel: summary, stage rail, inline editing, stage logs
// and the actions the panel offers.
export function kontoraDetail() {
  const moves = new Map();
  const retirements = new Map();
  // A native popstate arrives after the browser has left the outgoing entry.
  // Retain its list position by entry identity until we can write it back.
  const mobileLists = new Map();
  let hydration = null;
  let openingReads = null;
  let restoringDetail = null;
  let documentRead = null;
  let fieldRead = null;
  let reviewRead = null;
  let routeLookup = null;
  let unverifiedRoute = null;
  let rawLogPopup = null;
  const closeRawLogPopup = () => {
    rawLogPopup?.close();
    rawLogPopup = null;
  };
  return {
    ...editorRecovery(),
    fieldPanel: null,
    fieldDrafts: Object.create(null),
    mobileColumnKey: '',
    mobileColumnRouteError: '',
    _chainActionSubject: null,
    sessionDrawerOpen: false,
    sessionHeaderExpanded: sessionPreference(SESSION_HEADER_PREF),
    sessionFocus: sessionPreference(SESSION_FOCUS_PREF),

    desktopSessionActive() {
      return !this.isMobile && this.boardDetailOpen() && this.activeTab === 'session' &&
        !this.isFolder(this.selectedTicket) && !this.serverOffline(this.selectedTicket);
    },
    sessionFocused() {
      return this.sessionFocus && this.desktopSessionActive();
    },
    get sessionDrawerScope() {
      return this.desktopSessionActive() ? this.ticketKey(this.selectedTicket) : null;
    },
    sessionFocusStatus() {
      const running = this.stageRibbon().find(seg => seg.state === 'running');
      return running ? `${running.name} · ${running.meta}` : this.workflowStatusLabel(this.selectedTicket);
    },
    _focusSessionControl(control) {
      // Alpine shows an x-show element on the next animation frame.
      this.$nextTick(() => requestAnimationFrame(() => {
        document.querySelector(`[data-ticket-detail] [data-session-control="${control}"]`)?.focus();
      }));
    },
    toggleSessionHeader() {
      this.sessionHeaderExpanded = !this.sessionHeaderExpanded;
      saveSessionPreference(SESSION_HEADER_PREF, this.sessionHeaderExpanded);
      this._focusSessionControl(this.sessionHeaderExpanded ? 'sessionCollapse' : 'sessionExpand');
    },
    toggleSessionFocus() {
      this.sessionFocus = !this.sessionFocus;
      this.sessionDrawerOpen = false;
      saveSessionPreference(SESSION_FOCUS_PREF, this.sessionFocus);
      this._focusSessionControl(this.sessionFocus ? 'sessionFocusExit' : 'sessionFocusEnter');
    },
    toggleSessionDrawer() {
      this.sessionDrawerOpen = !this.sessionDrawerOpen;
      this._focusSessionControl(this.sessionDrawerOpen ? 'sessionDrawerClose' : 'sessionDrawerToggle');
    },
    sessionEscape(event) {
      if (!this.desktopSessionActive()) return false;
      if (this.terminalRW) return true;
      if (event.repeat) return true;
      if (this.sessionDrawerOpen) this.toggleSessionDrawer();
      else if (this.sessionFocus) this.toggleSessionFocus();
      else return false;
      event.preventDefault();
      return true;
    },

    // Only the visible board selection or the Assistant route's explicit
    // context describes a ticket; other views may retain a hidden selection.
    detailPageContext() {
      const t = this.currentView === 'assistant' ? this.mobileAssistantTicketContext() :
        this.currentView === 'board' ? this.selectedTicket : null;
      if (!t) return null;
      return [
        'Open ticket: ' + t.id + (t.status ? ' (' + t.status + (t.stage ? ', stage ' + t.stage : '') + ')' : ''),
        t.title ? 'Title: ' + t.title : null,
        t.branch ? 'Branch: ' + t.branch : null,
      ];
    },

    async readExactTicket(subject, signal, message, current, { view, ...options } = {}) {
      const identity = this.ticketIdentity(subject);
      const url = this.ticketURL(identity) + (view ? '?view=' + view : '');
      if (view) options.priority = 'high';
      const full = await this.readTicketJSON(url, signal, message, current, options);
      if (!this.ticketResponseMatches(identity, full)) {
        throw new Error('The ticket lookup returned a different ticket.');
      }
      if (view && !full.document_deferred && typeof full.body !== 'string' &&
          typeof full.description === 'string' && typeof full.description_tail === 'string') {
        full.body = full.description + full.description_tail;
      }
      return full;
    },

    ticketDocumentLoading: false,
    ticketDocumentError: null,

    ticketDocumentReady() {
      return !this.detailLoading && this.ticketDescriptionLoaded();
    },

    cancelTicketDocument() {
      documentRead?.controller.abort();
      documentRead = null;
      this.ticketDocumentLoading = false;
      this.ticketDocumentError = null;
    },

    ensureTicketDocument() {
      if (this.ticketDocumentReady()) return true;
      const ticket = this.selectedTicket;
      if (!ticket || this.detailLoading || this.currentView !== 'board' || this._appDestroyed || this.needsAuth) return false;
      const key = this.ticketKey(ticket);
      const detail = this._ticketDetailSeq;
      const navigation = this._navigationSeq;
      const current = () => detail === this._ticketDetailSeq && navigation === this._navigationSeq &&
        this.currentView === 'board' && this.ticketKey(this.selectedTicket) === key && !this._appDestroyed && !this.needsAuth;
      if (documentRead?.current()) return documentRead.promise;
      this.cancelTicketDocument();
      const failure = 'Could not load the description and notes.';
      // A failed initial read leaves a board row, not an accepted overview.
      if (!ticket.document_deferred) {
        this.ticketDocumentError = failure;
        return false;
      }
      const read = documentRead = { current, controller: new AbortController() };
      this.ticketDocumentLoading = true;
      read.promise = this.ticketRead(async signal => {
        const mine = () => documentRead === read && !signal.aborted && current();
        while (mine() && !this.ticketDocumentReady()) {
          if (this._editorSaves[key]?.pending) await this._waitEditorSaves(key);
          if (this._noteHasTail?.(key)) await this._noteWaitForTail(key);
          if (!mine() || this.ticketDocumentReady()) break;
          const update = this._selectedTicketUpdateSeq;
          const ack = this._editorAckVersion(key);
          const stale = () => update !== this._selectedTicketUpdateSeq || ack !== this._editorAckVersion(key) ||
            this._editorSaves[key]?.pending || this._noteHasTail?.(key);
          let full;
          try {
            full = await this.readExactTicket(ticket, signal, failure, () => mine() && !stale(), { view: 'compact' });
          } catch (error) {
            if (mine() && stale()) continue;
            throw error;
          }
          if (!mine() || this.ticketDocumentReady()) break;
          if (stale()) continue;
          if (full.document_deferred || typeof full.body !== 'string') throw new Error(failure);
          // Preserve local changes outside the document, but honor revoked permissions
          // even if the corresponding ticket event has not arrived yet.
          const { document_deferred, note_count, ...selected } = this.selectedTicket;
          const { body, body_hash, description, description_tail, notes } = full;
          if (full.can_edit === false) selected.can_edit = false;
          if (full.can_control === false) selected.can_control = false;
          this._noteReconcileTicket?.(full);
          const { edit_revision, path, agent, agent_override, saved_agent, pipeline, branch, base_branch } = full;
          this.selectedTicket = { ...selected, body, body_hash, description, description_tail, notes,
            edit_revision, path, agent, agent_override, saved_agent, pipeline, branch, base_branch };
          ++this._selectedTicketUpdateSeq;
        }
        return mine() && this.ticketDocumentReady();
      }, read.controller).catch(() => {
        if (documentRead === read && current() && !this.ticketDocumentReady()) this.ticketDocumentError = failure;
        return false;
      }).finally(() => {
        if (documentRead !== read) return;
        documentRead = null;
        this.ticketDocumentLoading = false;
      });
      return read.promise;
    },

    async retryTicketDocument() {
      if (!this.selectedTicket || this.ticketDocumentLoading) return;
      const detail = this._ticketDetailSeq;
      const navigation = this._navigationSeq;
      if (this.selectedTicket.document_deferred) await this.ensureTicketDocument();
      else {
        this.ticketDocumentLoading = true;
        this.ticketDocumentError = null;
        await this.reloadTicketDetail({ fresh: true });
        if (detail !== this._ticketDetailSeq || navigation !== this._navigationSeq) return;
        this.ticketDocumentLoading = false;
        if (!this.ticketDocumentReady()) this.ticketDocumentError = 'Could not load the description and notes.';
      }
      if (detail !== this._ticketDetailSeq || navigation !== this._navigationSeq || !this.ticketDocumentReady()) return;
      this.ticketDocumentError = null;
      if (this.runSettingsShown() || this.sheet?.type === 'run-settings' || this.detailMode() === 'ticket') {
        if (!this.editing) await this.startEditing();
      }
    },

    cancelTicketRouteLookup() {
      routeLookup?.controller.abort();
      routeLookup?.related?.controller.abort();
      routeLookup = null;
    },

    async selectTicket(ticket, navigation = ++this._navigationSeq, acceptLookup) {
      if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return;
      this.cancelTicketRouteLookup();
      if (this.currentView !== 'board') {
        if (await this.gotoView('board', navigation, { view: 'board', ticketId: ticket.id, source: ticket.source }) === false) return;
        if (navigation !== this._navigationSeq) return;
      }
      if (this.sameTicket(this.selectedTicket, ticket)) {
        this.closeDetail();
        return;
      }
      this.rememberDetailView();
      // The epic page is the other overlay over this board. Opening a ticket
      // from it, a sub-ticket row for instance, replaces it rather than
      // stacking on it: both pages carry a body editor, and only one of them
      // can own the refs behind it.
      if (this.selectedEpic) {
        if (await this.closeEpic(false) === false) return;
        if (navigation !== this._navigationSeq) return;
      }
      // The editor holds the previous ticket's body. Saving it before the swap,
      // then dropping it, keeps a pending debounce or a later flush from writing
      // that body onto the ticket being opened. startEditing re-arms it below.
      var releasedEditor = this.ticketKey(this.selectedTicket);
      this.closeAgentPickerHost?.('edit');
      this.flushEditSave();
      this.editSubmitting = false;
      this.editing = false;
      this.editingBody = false;
      this._releaseEditorBody();
      this.closeTerminal();
      this.terminalRW = false;
      this.logViewContent = null;
      this.logViewStage = null;
      this.logViewLoading = false;
      this._resetActivity();
      this._resetTicketCost();
      this.setStageOpen = false;
      this.scheduleEditing = false;
      this.scheduleSubmitting = this.lifecyclePending?.[this.ticketKey(ticket)] === 'schedule';
      this.scheduleError = null;
      // The draft holds the previous ticket's statuses, and the editor saves on
      // every click, so leaving it open would write them onto the new one.
      this.notifyEditing = false;
      this.notifyDraft = null;
      this.notifyError = null;
      this.resetTicketInputDraft?.();
      this.closeRunSettings?.();
      this.resetChanges();
      this.detailMenuOpen = false;
      this.deleteModal = false;
      if (this.runConfirmOpen) this.closeRunConfirm(false);
      if (this.moveRunTicket) this.closeMoveRun(false);
      this.collapsedStages = {};
      this.chain = null;
      this.chainError = null;
      this._chainActionSubject = null;
      this.childrenCollapsed = false;
      this.childrenExpanded = false;
      this.noteResetDrafts();
      this.cancelTicketDocument();
      this.supersedeTicketHydration();
      var detailSeq = ++this._ticketDetailSeq;
      var key = this.ticketKey(ticket);
      var mine = () => !this._appDestroyed && this.sameTicket(this.selectedTicket, ticket) && detailSeq === this._ticketDetailSeq;
      // Do not inherit a previous ticket's Terminal or artifact while the new
      // one is hydrating. restoreDetailView can reopen the list, not a page.
      const phoneTicketDefault = this.isMobile && ticket.kind !== 'epic';
      if (this.artifactSelection) this.closeArtifact();
      if (phoneTicketDefault || this.activeTab === 'artifacts' || this.isServer(ticket) || this.isServer(this.selectedTicket)) {
        this.activeTab = 'ticket';
        this.detailTab = 'ticket';
      }
      this.selectedTicket = ticket;
      this.fieldPanel = null;
      void this.refreshDetailFields();
      this.ticketDetailRefreshError = null;
      if (this.isMobile) this.mobileAcceptDetail(ticket);
      this.syncDetailCoverage();
      this._retireEditorState(releasedEditor);
      this._pushRecentTicket(key);
      const waitForEditor = this._editorSaves[key]?.pending;
      const pendingWrite = waitForEditor || this._noteHasTail?.(key);
      const lookup = !pendingWrite && acceptLookup?.();
      const opening = { controller: lookup?.controller ?? new AbortController(), detailSeq,
        replaced: false, update: this._selectedTicketUpdateSeq };
      openingReads?.abort();
      openingReads = opening.controller;
      this.detailLoading = true;
      hydration = opening;
      try {
        const loading = this.ticketRead(async signal => {
          if (this.serverOffline(ticket)) {
            this.ticketDetailRefreshError = `${this.sourceName(ticket)} is offline. This ticket is read-only.`;
            return;
          }
          if (waitForEditor) await this._waitEditorSaves(key);
          const waitForNotes = this._noteHasTail?.(key);
          if (waitForNotes) await this._noteWaitForTail(key);
          // Capture after the accepted tail: it may have adopted a newer snapshot
          // during close/reopen. Leaving never waits for conversation writes.
          let settings;
          while (mine() && !signal.aborted) {
            const updateSeq = this._selectedTicketUpdateSeq;
            let full;
            try {
              const read = lookup && opening.update === updateSeq ? ticket :
                this.readExactTicket(ticket, signal, 'Failed to load ticket details',
                  () => mine() && updateSeq === this._selectedTicketUpdateSeq, { view: this.ticketOpeningView?.(ticket) });
              // A card can invalidate the document while owner settings are still loading.
              if (this.isServer(ticket)) settings ||= this._loadDetailSettings(ticket);
              full = await read;
              if (settings) await settings;
            } catch (e) {
              if (!signal.aborted && mine()) {
                if (updateSeq !== this._selectedTicketUpdateSeq) continue;
                if (e.status === 404 && this._claimKey !== key) {
                  this.closeDetail(this._applyingRoute !== navigation);
                  this.error = 'Historical ticket ' + ticket.id + ' is missing. It may have been deleted.';
                  return;
                }
              }
              throw e;
            }
            if (!mine()) return;
            // Ticket SSE omits the body. Repeat a read that an SSE update
            // overtook instead of replacing newer ticket fields with the old response.
            if (updateSeq !== this._selectedTicketUpdateSeq) continue;
            const updated = { ...full, source: ticket.source || full.source };
            this._reconcileWorkflowReleaseReceipts?.(updated);
            this._noteReconcileTicket?.(updated);
            const previousOwner = this.changesOwner(this.selectedTicket);
            this.selectedTicket = updated;
            this.reconcileChanges(previousOwner);
            if (!this.hasLiveTerminal(ticket)) void this.preloadTerminal?.(updated);
            this._touchTicket(updated);
            const entries = this.isSecondary(ticket) ? this.secondaryTickets : this.tickets;
            const idx = this.isSecondary(updated) ? this.secondarySlot(updated) : entries.findIndex(t => this.sameTicket(t, updated));
            if (idx >= 0) {
              const before = entries[idx];
              const entry = this.boardEntry(updated);
              entries[idx] = entry;
              // The replacement can change agent, status, or any rendered field,
              // so refresh the cached board and the agent tally from it. Usually
              // it changes none of them, and a recompute re-filters and re-sorts
              // every column, so opening a ticket pays for that only when the
              // board would draw something different.
              if (this.boardEntryChanged(before, entry)) this.recomputeBoard();
            }
            return;
          }
        }, opening.controller);
        // Queue the detail request before xterm can occupy the remaining HTTP/1.1 connections.
        void this.preloadTerminal?.(ticket);
        // A pending save can change the branch or dependencies before the detail read starts.
        if (ticket.id && !this.isFolder(ticket) && !this.serverOffline(ticket) && !pendingWrite) {
          this.fetchTicketCost(key, opening.controller.signal, lookup?.cost);
          opening.costSeq = this._ticketCostSeq;
        }
        if (ticket.id && !this.isSecondary(ticket) && !pendingWrite) {
          this.fetchChain(ticket.id, opening.controller.signal, lookup?.chain);
          opening.chainSeq = this._chainSeq;
          if (this.canCompareChanges()) {
            this.fetchChanges(key, opening.controller.signal, lookup?.changes);
            opening.changesSeq = this._ticketChangesSeq;
          }
        }
        await loading;
      } catch (e) {
        if (mine() && !this.needsAuth && !opening.replaced) {
          this.ticketDetailRefreshError = 'Could not load this ticket.';
          this.error = 'Failed to load ticket details';
        }
      } finally {
        if (hydration === opening) hydration = null;
      }
      if (!mine()) return;
      this.detailLoading = false;
      if (this.needsAuth) {
        this.resetChanges();
        return;
      }
      const edit = !this.isServer(ticket) || (!!this.ownerConfig(ticket) && !this.ticketDetailRefreshError);
      if (this.runSettingsShown?.()) this._activateTicketPane('run-settings', { edit });
      if (this.isFolder(this.selectedTicket) || (this.isServer(ticket) && this.ticketDetailRefreshError)) {
        this.activeTab = 'ticket';
        this.detailTab = 'ticket';
        if (!this.pauseMessage) await this._activateTicketPane('ticket', { edit });
        if (!mine()) return;
        await this.restoreDetailView();
        if (!mine()) return;
        this.writeHash();
        return;
      }
      // An event or a full refresh can overtake the opening reads. Keep any newer
      // request that the event or an explicit tab switch already started.
      const stale = opening.controller.signal.aborted || opening.update !== this._selectedTicketUpdateSeq;
      if (pendingWrite || (stale && opening.costSeq === this._ticketCostSeq)) this.fetchTicketCost(key);
      if (!this.isSecondary(ticket)) {
        if (ticket.id && (opening.chainSeq === undefined || (stale && opening.chainSeq === this._chainSeq))) {
          this.fetchChain(ticket.id);
        }
      }
      if (stale && opening.changesSeq === this._ticketChangesSeq) this.resetChanges();
      if (key && this.canCompareChanges() && !this.ticketChangesOwner) this.fetchChanges(key);
      const explicitPane = this._notesDetailSeq === detailSeq || this._descriptionDetailSeq === detailSeq ||
        (phoneTicketDefault && this.isMobile && this.detailTab !== 'ticket' && this.executionActive(this.selectedTicket));
      if (explicitPane) this._activateTicketPane(this.detailMode(), { edit });
      // Both tab handlers normally refresh Changes. Restoration uses the sidebar's
      // opening read, even if it already finished or failed.
      const restore = () => {
        restoringDetail = detailSeq;
        try { return this.restoreDetailView(); }
        finally { restoringDetail = null; }
      };
      const restored = explicitPane || await restore();
      if (!mine() || this.needsAuth) return;
      if (restored) {
        this.writeHash();
        return;
      }
      if (!this.executionActive(this.selectedTicket) && this.selectedTicket?.status !== 'todo' && this.selectedTicket?.status !== 'open'
          && this.selectedTicket?.history?.length > 0) {
        const summary = this.summaryFirst(this.selectedTicket);
        this.activeTab = summary ? 'summary' : 'activity';
        this.detailTab = summary ? 'ticket' : 'activity';
        const latest = !summary && this.latestCompletedRun();
        if (latest) this.fetchActivity(latest.stage, latest.run);
      } else if (this.executionActive(this.selectedTicket) &&
          (this.selectedTicket.kind !== 'epic' || this.epicIsAgent(this.selectedTicket))) {
        if (!this.isMobile || this.selectedTicket.kind === 'epic') {
          const live = this.hasLiveTerminal(this.selectedTicket);
          this.activeTab = live ? 'session' : 'activity';
          this.detailTab = live ? 'terminal' : 'activity';
          this.switchTab(this.activeTab);
        }
      } else {
        this.activeTab = 'ticket';
        this.detailTab = 'ticket';
      }
      this._activateTicketPane(this.detailMode(), { edit });
      this.writeHash();
    },

    supersedeTicketHydration() {
      if (!hydration || hydration.detailSeq !== this._ticketDetailSeq) return;
      hydration.replaced = true;
      hydration.controller.abort();
    },

    summaryFirst(t) {
      if (t?.status === 'paused') return this.showSummaryTab();
      return !!t && ['human_review', 'done'].includes(t.status) && !!t.summary;
    },

    get pauseMessage() {
      const t = this.selectedTicket;
      if (t?.status !== 'paused' || this.executionActive(t)) return '';
      const blocker = this.summaryBlocker;
      return blocker?.nextStep || blocker?.why || t.last_error?.trim() || '';
    },

    // The ticket-level outcome the daemon synthesized from every run summary.
    // It is rendered above the stage cards, but no stage produced it: it is
    // not counted as one and it cannot be collapsed.
    finalSummary() {
      return this.selectedTicket?.final_summary || '';
    },

    // The stage of the last history entry. It usually wrote the top-level
    // summary, but a manual SetSummary and the non-pipeline exit path do not
    // append history.
    summaryStage() {
      var h = this.selectedTicket?.history;
      return h && h.length ? h[h.length - 1].stage : '';
    },

    // Missing outcomes are legacy/unverified, regardless of runner exit code.
    runOutcomeLabel(h) {
      return ['complete', 'blocked', 'protocol_error', 'failed', 'waiting'].includes(h?.run_outcome)
        ? h.run_outcome : 'unknown/unverified';
    },

    runOutcomeClass(h) {
      var outcome = this.runOutcomeLabel(h);
      if (outcome === 'complete') return 'text-ok';
      if (outcome === 'failed' || outcome === 'protocol_error') return 'text-st-cancel';
      return 'text-tx-faint';
    },

    whyStopped(h) {
      const reason = h?.outcome_reason?.trim() || '';
      const next = h?.next_step?.trim();
      if (!next || !reason.endsWith(next)) return reason;
      // The daemon appends the next step to the reason for older clients.
      const prefix = reason.slice(0, -next.length);
      const suffix = /(?:^|\s)next step:\s*$/i.exec(prefix);
      return suffix ? prefix.slice(0, suffix.index).trimEnd() : reason;
    },

    get summaryBlocker() {
      const t = this.selectedTicket;
      if (!t || !['paused', 'in_progress'].includes(t.status) || this.executionActive(t)) return null;
      const history = t.history || [];
      const historyIndex = history.findLastIndex(h => !h.kind);
      const latest = history[historyIndex];
      const graph = t.graph_execution;
      if (!['blocked', 'waiting'].includes(latest?.run_outcome) || latest.imported ||
          (t.stage && t.stage !== latest.stage) || (graph?.visit_id && graph.visit_id !== latest.node_visit_id) ||
          (graph?.execution_id && graph.execution_id !== latest.workflow_execution_id) ||
          Math.max(Date.parse(latest.started_at) || 0, Date.parse(latest.completed_at) || 0) < Date.parse(t.started_at)) return null;
      const nextStep = latest.next_step?.trim() || '';
      const why = this.whyStopped(latest);
      if (!nextStep && !why) return null;
      let attempts = 0;
      for (let i = historyIndex; i >= 0; i--) {
        const h = history[i];
        if (h.imported || h.stage !== latest.stage || h.node_visit_id !== latest.node_visit_id ||
            !['blocked', 'waiting'].includes(h.run_outcome)) break;
        attempts++;
      }
      const reason = latest.outcome_reason?.trim();
      const error = t.last_error?.trim() || '';
      const split = error.indexOf(': ');
      const errorKind = split > 0 && error !== reason && error !== why ? error.slice(0, split) : '';
      return { historyIndex, outcome: latest.run_outcome, nextStep, why, attempts, reason, errorKind };
    },

    shortId(id) {
      return id.length > 8 ? id.slice(0, 8) + '…' : id;
    },

    // One run as the Overview renders it. summaryCards keeps only the runs that
    // recorded something to read; the Overview's selected run is built here
    // whether or not it did, so picking any row in the runs rail shows it.
    _summaryCard({ key, stage, run, historyIndex, history: h, imported }) {
      const outcome = this.runOutcomeLabel(h);
      const stopped = outcome === 'blocked' || outcome === 'waiting';
      const summary = h.summary || (stopped ? '' : h.outcome_reason || '');
      const why = this.whyStopped(h);
      return {
        key, stage, run, historyIndex, imported, outcome,
        attempt: h.node_visit_id ? (h.visit_attempt || 1) : run + 1,
        continuation: !!h.continuation,
        summary,
        why: why !== summary ? why : '',
        nextStep: h.next_step?.trim() || '',
        verdict: (h.verdict || '').replace(/_/g, ' '),
        failed: outcome === 'failed' || outcome === 'protocol_error',
        ids: [['visit', h.node_visit_id], ['invocation', h.invocation_id]].filter(([, id]) => id),
        settings: [h.agent, this.historySettings(h), h.template && 'template ' + h.template,
          Number.isInteger(h.exit_code) ? 'exit ' + h.exit_code : ''].filter(Boolean),
        when: [h.started_at, h.completed_at].filter(Boolean).map(at => this.formatAbsDate(at)).join(' → '),
        seconds: runSeconds(h),
      };
    },

    summaryCards() {
      const t = this.selectedTicket;
      if (!t) return [];
      const cards = [];
      for (const row of this.historyArtifactRuns(t).slice().reverse()) {
        const h = row.history;
        const stopped = ['blocked', 'waiting'].includes(this.runOutcomeLabel(h));
        if (!h.summary && !h.outcome_reason && !(stopped && h.next_step)) continue;
        cards.push(this._summaryCard(row));
      }
      // A manually set summary may not belong to any run.
      const top = t.summary || '';
      const newest = cards[0];
      if (top && ![newest?.summary, newest?.why, t.history?.[newest?.historyIndex]?.outcome_reason].includes(top)) {
        cards.unshift({ key: 'summary#top', stage: this.summaryStage(), run: -1,
          summary: top, outcome: 'unknown/unverified', ids: [], settings: [], seconds: 0 });
      }
      return cards;
    },

    summaryRunCost(card) {
      return card.imported || this.isFolder(this.selectedTicket) ? null : this.ticketRunCost(card.historyIndex);
    },

    // Only a verified complete run gets the newest card's done hue.
    // Earlier cards use the stage's pipeline position unless failed or blocked.
    stageHue(card, i) {
      if (card.failed) return '--st-error';
      if (i === 0 && card.outcome === 'complete') return '--st-done';
      if (card.outcome === 'blocked' || card.outcome === 'waiting') return '--st-paused';
      var stages = this.selectedTicket?.stages || [];
      var idx = stages.indexOf(card.stage);
      var cycle = ['--st-open', '--st-review', '--st-paused'];
      return cycle[(idx >= 0 ? idx : i) % cycle.length];
    },

    toggleStageCard(card) {
      this.collapsedStages[card.key] = !this.collapsedStages[card.key];
    },

    // Collapse-all skips the newest card: it is the answer the reader came for.
    earlierAllCollapsed() {
      var self = this;
      var rest = this.summaryCards().slice(1);
      return rest.length > 0 && rest.every(function (c) { return !!self.collapsedStages[c.key]; });
    },

    toggleAllStages() {
      var collapse = !this.earlierAllCollapsed();
      var self = this;
      this.summaryCards().slice(1).forEach(function (c) { self.collapsedStages[c.key] = collapse; });
    },

    // "4 stages · 42 files · +14015 −0 · 1 commit" — the right side of the
    // outcome rule. Distinct stages rather than cards: a stage that ran twice
    // is one segment on the ribbon above and must not read as two here.
    summaryHeadline() {
      var stages = Object.create(null);
      this.summaryCards().forEach(function (c) { stages[c.stage] = true; });
      var n = Object.keys(stages).length;
      var parts = [n + ((this.selectedTicket?.graph_definition || this.selectedTicket?.graph_execution) ? ' node' : ' stage') + (n === 1 ? '' : 's')];
      var c = this.churn();
      if (c.count) parts.push(c.count + ' file' + (c.count === 1 ? '' : 's'), '+' + c.added + ' −' + c.deleted);
      var commits = this.ticketChanges?.commits?.length || 0;
      if (commits) parts.push(commits + ' commit' + (commits === 1 ? '' : 's'));
      return parts.join(' · ');
    },

    selectedReviewID: '',
    selectedReviewScope: '',
    reviewChoice: null,
    reviewHTML: '',
    reviewLoading: false,
    reviewUnavailable: false,

    reviewOwner() {
      const t = this.selectedTicket;
      if (this.currentView !== 'board' || !t?.id || this.isFolder(t) || this.detailLoading ||
          this.needsAuth || this._appDestroyed || (this.isMobile ? this.detailTab : this.activeTab) !== 'diff') return '';
      return JSON.stringify([this.ticketKey(t), t.created_at, t.path, this._ticketDetailSeq]);
    },

    reviewRows() {
      const owner = this.reviewOwner();
      if (!owner) return [];
      const t = this.selectedTicket;
      const stages = new Set([this.runningRun()?.stage]);
      const runs = this.historyArtifactRuns(t);
      const rows = [];
      let execution = t.graph_execution?.execution_id;
      for (let i = runs.length - 1; i >= 0; i--) {
        const row = runs[i];
        if (row.imported) continue;
        const h = row.history;
        execution ||= h.workflow_execution_id;
        const report = h.review;
        if (report?.id) {
          const historical = stages.has(row.stage) || !!(execution && h.workflow_execution_id !== execution);
          const ref = report.external;
          const pr = ref && parsePRLink('https://github.com/' + ref.repository + '/pull/' + ref.review_id);
          const base = this.ticketURL(t, '/runs/' + encodeURIComponent(h.invocation_id || report.id) + '/files/');
          // Event projections omit capture metadata, but retain the report and its file IDs.
          const scope = JSON.stringify([owner, row.stage, row.run, h.workflow_execution_id, h.node_visit_id,
            h.invocation_id, report.id, report.recorded_at, report.project, report.head, ref?.repository,
            ref?.review_id, report.markdown, report.images]);
          // A new <img> can otherwise share an in-flight load for the old generation.
          // These query keys separate browser requests; the daemon still verifies ownership.
          const identity = new URLSearchParams({ generation: t.created_at || '', report_id: report.id });
          rows.push({ ...row, report, scope, historical, pr, markdown: base + encodeURIComponent(report.markdown) + '?' + identity,
            images: (report.images || []).map(id => base + encodeURIComponent(id) + '?view=1&' + identity) });
        }
        if (h.kind !== 'annotation') stages.add(row.stage);
      }
      return rows;
    },

    // Pin the chosen report to this detail opening. If it disappears during a
    // history refresh, never silently substitute another run's files or checks.
    reviewSelection() {
      const rows = this.reviewRows();
      return this.reviewChoice?.owner === this.reviewOwner()
        ? rows.find(row => row.report.id === this.reviewChoice.id) : rows[0];
    },

    reviewScope() {
      return this.reviewSelection()?.scope || '';
    },

    cancelReviewRead() {
      reviewRead?.abort();
      reviewRead = null;
    },

    async syncReviewEvidence() {
      this.cancelReviewRead();
      const row = this.reviewSelection();
      if (row && this.reviewChoice?.owner !== this.reviewOwner()) {
        this.reviewChoice = { owner: this.reviewOwner(), id: row.report.id };
      }
      this.selectedReviewID = row?.report.id || '';
      this.selectedReviewScope = row?.scope || '';
      this.reviewHTML = '';
      this.reviewLoading = !!row;
      this.reviewUnavailable = false;
      this.syncReviewPlugins();
      if (!row) return;
      const scope = row.scope;
      const controller = reviewRead = new AbortController();
      const mine = () => controller === reviewRead && scope === this.reviewScope();
      try {
        const res = await fetch(row.markdown, { signal: controller.signal });
        if (!mine()) return;
        if (res.status === 401) return this.requireBoardSignIn(res);
        if (!res.ok) throw new Error('Review unavailable');
        const md = await res.text();
        if (mine()) this.reviewHTML = renderReviewMarkdown(md);
      } catch {
        if (mine()) this.reviewUnavailable = true;
      } finally {
        if (controller === reviewRead) {
          reviewRead = null;
          this.reviewLoading = false;
        }
      }
    },

    ticketChangesLoading: false,
    ticketChangesError: null,
    ticketChangesOwner: null,
    _ticketChangesSeq: 0,

    resetChanges() {
      this._ticketChangesSeq++;
      this.ticketChanges = null;
      this.ticketChangesOwner = null;
      this.ticketChangesLoading = false;
      this.ticketChangesError = null;
    },

    changesRefs(ticket) {
      const { path, branch, base_branch } = ticket;
      return { path, branch, base_branch };
    },

    canCompareChanges(ticket = this.selectedTicket) {
      return !!ticket?.path && !!ticket.branch && !this.isFolder(ticket) && !this.serverOffline(ticket);
    },

    changesOwner(ticket) {
      if (!ticket || this.isFolder(ticket) || this.serverOffline(ticket)) return null;
      return JSON.stringify([this.ticketKey(ticket), ticket.path || '', ticket.branch || '', ticket.base_branch || '']);
    },

    reconcileChanges(previousOwner, refresh) {
      const owner = this.changesOwner(this.selectedTicket);
      const changed = owner !== previousOwner || (this.ticketChangesOwner !== null && this.ticketChangesOwner !== owner);
      if (changed) this.resetChanges();
      const missing = this.isServer(this.selectedTicket) && !this.ticketChangesOwner;
      if ((changed || refresh || missing) && !this.detailLoading && !this.archiveDetailLoading && this.canCompareChanges()) {
        this.fetchChanges(this.ticketKey(this.selectedTicket));
      }
    },

    // A slow read may not complete a newer read's loading state,
    // even for the same ticket or after close/reopen.
    async fetchChanges(key, signal, openingResponse) {
      var t = this.selectedTicket;
      if (!this.sameTicket(t, key) || this.isFolder(t) || this.serverOffline(t) || this.needsAuth || this._appDestroyed) return false;
      if (restoringDetail === this._ticketDetailSeq) return false;
      if ((this.isServer(t) || t.status === 'human_review') && !this.canCompareChanges(t)) {
        this.resetChanges();
        return false;
      }
      var seq = ++this._ticketChangesSeq;
      var detail = this._ticketDetailSeq;
      var owner = this.changesOwner(t);
      var current = () => !this._appDestroyed && seq === this._ticketChangesSeq && detail === this._ticketDetailSeq &&
        this.changesOwner(this.selectedTicket) === owner;
      var mine = () => current() && !this.needsAuth && !signal?.aborted;
      if (this.ticketChangesOwner !== owner) this.ticketChanges = null;
      this.ticketChangesOwner = owner;
      this.ticketChangesLoading = true;
      this.ticketChangesError = null;
      try {
        const res = await (openingResponse ?? fetch(this.ticketURL(t, '/changes'), { signal }));
        if (!mine()) return false;
        if (res?.status === 401) {
          this.requireBoardSignIn(res);
          return false;
        }
        if (!res?.ok || res.status === 204) {
          const err = await res?.json().catch(() => null);
          if (mine()) this.ticketChangesError = err?.error || 'Failed to load changes';
          return false;
        }
        var changes = await res.json();
        if (!mine()) return false;
        if ((openingResponse && this.changesOwner(changes) !== owner) ||
            (this.isServer(t) && changes.branch && changes.branch !== t.branch)) {
          this.ticketChanges = null;
          this.ticketChangesError = 'The ticket changed. Refresh the ticket to compare its branches.';
          return false;
        }
        this.ticketChanges = changes;
        return true;
      } catch (e) {
        if (mine()) this.ticketChangesError = 'Failed to load changes';
        return false;
      } finally {
        if (current()) this.ticketChangesLoading = false;
      }
    },

    _resetTicketCost() {
      this._ticketCostSeq++;
      this.ticketCost = null;
    },

    async fetchTicketCost(key, signal, response) {
      if (this.isFolder(this.selectedTicket)) return;
      const { source, id } = this.ticketIdentity(key);
      var seq = ++this._ticketCostSeq;
      var mine = () => !this._appDestroyed && !this.needsAuth && !signal?.aborted &&
        this.ticketKey(this.selectedTicket) === key && seq === this._ticketCostSeq;
      if (mine()) this.ticketCost = null;
      try {
        var res = await (response ?? fetch(this.ticketURL(key, '/cost'), { signal }));
        if (!mine() || !res) return;
        if (res.status === 401) return this.requireBoardSignIn(res);
        if (!res.ok) return;
        var cost = await res.json();
        if (mine() && cost.id === id) this.ticketCost = source ? { ...cost, source } : cost;
      } catch (e) { /* an unavailable estimate stays absent */ }
    },

    formatCostUSD(value) {
      if (value === null || value === undefined || value === '') return '';
      var match = /^(\d+)(?:\.(\d+))?$/.exec(String(value));
      if (!match) return '';
      var whole = match[1].replace(/^0+(?=\d)/, '');
      var fraction = match[2] || '';
      if (whole === '0' && !/[1-9]/.test(fraction)) return '$0.00';
      if (whole === '0' && (fraction + '0000').slice(0, 4) === '0000') return '<$0.0001';

      var places = whole === '0' && (fraction + '00').slice(0, 2) === '00' ? 4 : 2;
      var scale = 10n ** BigInt(places);
      var kept = (fraction + '0'.repeat(places)).slice(0, places);
      var units = BigInt(whole) * scale + BigInt(kept || '0');
      if (fraction.length > places && fraction[places] >= '5') units++;
      var roundedWhole = units / scale;
      var roundedFraction = String(units % scale).padStart(places, '0');
      return '$' + roundedWhole + '.' + roundedFraction;
    },

    currentTicketCost() {
      var cost = this.ticketCost;
      return cost && this.sameTicket(cost, this.selectedTicket) ? cost : null;
    },

    costLabel(cost) {
      if (!cost) return '';
      var label = this.formatCostUSD(cost.cost_usd);
      if (!label) {
        // A dash, not "unknown": the tooltip says why, and a word here reads
        // like a value next to the dollar amounts on either side.
        return cost.cost_usd == null && cost.tracked_runs > 0 && cost.priced_runs === 0 ? '—' : '';
      }
      return label + (cost.priced_runs < cost.tracked_runs ? '+' : '');
    },

    costTooltip(cost) {
      if (!cost) return '';
      if (cost.cost_usd != null && cost.tracked_runs === undefined) {
        return 'Estimated using the bundled snapshot of standard model rates';
      }
      if (!cost.tracked_runs) return '';
      var coverage = cost.priced_runs + ' of ' + cost.tracked_runs + ' runs priced';
      if (cost.priced_runs === 0) return 'No estimate using the bundled snapshot of standard model rates · ' + coverage;
      return (cost.priced_runs < cost.tracked_runs
        ? 'Known subtotal using the bundled snapshot of standard model rates · '
        : 'Estimated using the bundled snapshot of standard model rates · ') + coverage;
    },

    ticketStageCost(stage) {
      return (this.currentTicketCost()?.stages || []).find(function (cost) { return cost.name === stage; }) || null;
    },

    ticketRunCost(historyIndex) {
      if (!Number.isInteger(historyIndex)) return null;
      return (this.currentTicketCost()?.runs || []).find(function (cost) { return cost.history_index === historyIndex; }) || null;
    },

    // An event can start another chain read for the same ticket before the first one finishes.
    async fetchChain(id, signal, response) {
      if (!id || this.selectedTicket?.id !== id || this.isSecondary(this.selectedTicket) || this.needsAuth || this._appDestroyed) return;
      var seq = ++this._chainSeq;
      var detail = this._ticketDetailSeq;
      var mine = () => !this._appDestroyed && !this.needsAuth && !signal?.aborted && detail === this._ticketDetailSeq &&
        !this.isSecondary(this.selectedTicket) && this.selectedTicket?.id === id && seq === this._chainSeq;
      this.chainError = null;
      this._chainActionSubject = null;
      try {
        var res = await (response ?? fetch('/api/tickets/' + encodeURIComponent(id) + '/chain', { signal }));
        if (!mine()) return;
        if (res?.status === 401) return this.requireBoardSignIn(res);
        if (!res?.ok) {
          this.chainError = 'Failed to load the chain';
          return;
        }
        var chain = await res.json();
        if (!mine()) return;
        this.chain = chain;
        if (!this.boardScoped) return;
        const holder = this.upstreamHolder();
        if (!holder || holder.missing || this.isSecondary(holder) || !['open', 'paused'].includes(holder.status)) return;
        // Chain nodes name blockers but do not carry their lifecycle state.
        const full = await this._lifecycleReadSubject(this.ticketKey(holder));
        if (mine() && full?.status === holder.status) this._chainActionSubject = full;
      } catch (e) {
        if (mine()) this.chainError = 'Failed to load the chain';
      }
    },

    switchTab(tab) {
      if (tab === 'artifacts' && !this.artifactGroups().length) return;
      if ((this.isFolder(this.selectedTicket) || this.serverOffline(this.selectedTicket)) &&
          !['ticket', 'summary', 'notes', 'workflow'].includes(tab)) return;
      // The tab content uses x-show, so leaving it would otherwise keep a
      // focused textarea mounted and bring it back with stale geometry.
      if (tab !== 'ticket' && this.editingBody) {
        this.flushEditSave();
        this.editingBody = false;
      }
      if (tab === 'session' && !this.hasLiveTerminal(this.selectedTicket)) {
        if (this.executionActive(this.selectedTicket)) {
          this.closeTerminal();
          this.terminalRW = false;
          this._resetActivity();
        }
        tab = 'activity';
      }
      var changed = tab !== this.activeTab;
      var leftSession = changed && this.activeTab === 'session';
      if (changed) {
        this.rememberDetailView();
        if (this.activeTab === 'artifacts') this.closeArtifact();
        this._invalidateStageLogs();
        this._invalidateRawLog();
      }
      this.activeTab = tab;
      // Leaving the session tab keeps the stream and the terminal: the tab
      // content is x-show, so the container survives, and output that arrives
      // while it is hidden is already in the buffer on return. Only the fit is
      // owed, because a hidden container measures zero. An eligible read-only
      // stream closes after scheduleTerminalSuspend's grace period.
      if (tab === 'session') {
        this.cancelTerminalSuspend?.();
        if (this.terminalOpen) {
          var self = this;
          requestAnimationFrame(function() { self.refitTerminal(); });
        } else {
          this.openTerminal();
        }
      } else if (leftSession && !this.isMobile) {
        this.scheduleTerminalSuspend?.();
      }
      if (tab !== 'activity') {
        this._activityLoadSeq++;
        this.activityLoading = false;
        this._stopActivityPoll();
      } else if (!this.activity && !this.activityLoading) {
        var target = this._activityExplicit && this.activityStage !== null
          ? { stage: this.activityStage, run: this.activityRun } : this.activityTarget();
        if (target) this.fetchActivity(target.stage, target.run);
      } else if (this.activity?.live) {
        this._armActivityPoll(this.activityStage, this.activityRun, true);
      }
      this._activateTicketPane(tab);
      // A running ticket keeps committing, so the commit list is re-read every
      // time a tab that shows it is opened rather than only once on select.
      if ((tab === 'summary' || tab === 'diff') && this.selectedTicket) {
        this.fetchChanges(this.ticketKey(this.selectedTicket));
      }
      if (changed) this.restoreDetailScroll();
    },

    closeDetail(writeRoute = true) {
      this.cancelTicketRouteLookup();
      this.cancelTicketDocument();
      this.supersedeTicketHydration();
      openingReads?.abort();
      openingReads = null;
      // A phone column owns the return route even after widening to desktop.
      const returnToList = writeRoute && this.boardDetailOpen() && (this.isMobile || this.mobileColumnKey);
      this.rememberDetailView();
      if (this.artifactSelection) this.closeArtifact();
      if (writeRoute) ++this._navigationSeq;
      this.closeAgentPicker(false);
      this.resetTicketInputDraft?.();
      this.closeRunSettings?.();
      this.flushEditSave();
      this.closeTerminal();
      this.terminalRW = false;
      this.detailMenuOpen = false;
      if (this.runConfirmOpen) this.closeRunConfirm(false);
      if (this.moveRunTicket) this.closeMoveRun(false);
      this.deleteModal = false;
      this.editing = false;
      this.editingBody = false;
      ++this._editorGeneration;
      this.editSubmitting = false;
      this.deleteSubmitting = false;
      var releasedEditor = this.ticketKey(this.selectedTicket);
      this.noteResetDrafts();
      this.selectedTicket = null;
      this.fieldPanel = null;
      this.syncDetailCoverage();
      this._releaseEditorBody();
      this._retireEditorState(releasedEditor);
      this.detailLoading = false;
      this.activeTab = 'ticket';
      this.logViewContent = null;
      this.logViewStage = null;
      this.logViewLoading = false;
      this._resetActivity();
      this._resetTicketCost();
      this.resetChanges();
      this.collapsedStages = {};
      this.chain = null;
      this.chainError = null;
      this._chainActionSubject = null;
      this.childrenCollapsed = false;
      this.childrenExpanded = false;
      this._ticketDetailSeq++;
      if (returnToList && this._traverseMobileParent('detail')) return;
      if (writeRoute) this.writeHash({ replace: !!(returnToList && this._settingsHistory) });
      if (returnToList && this.isMobile) {
        this._resetMobileListInteraction();
        this.mobileRestoreList?.(null);
      }
    },

    // Whether the board's own ticket page is what is open. The Archive view
    // drives the same selectedTicket state but brings its own header, so the
    // app header's breadcrumb and action bar must not follow it there.
    boardDetailOpen() {
      return !!this.selectedTicket && this.currentView === 'board';
    },

    // ---- hash routing ------------------------------------------------------

    // Parse a URL hash into {view, ticketId}. Anything unrecognised is the
    // board, so a stale or hand-typed link never leaves the app blank.
    parseHash(hash) {
      var h = String(hash == null ? '' : hash).replace(/^#/, '');
      if (h.startsWith('/column/')) {
        const match = h.match(/^\/column\/([^/?#]+)$/);
        if (match) {
          try { return { view: 'board', ticketId: null, columnKey: decodeURIComponent(match[1]) }; }
          catch {}
        }
        return { view: 'board', ticketId: null };
      }
      // An epic page is an overlay over the board, like a ticket page, so it
      // reports the board view and names the epic separately.
      var secondary = h.match(/^\/s\/([^/]+)\/t\/(.+)$/);
      if (secondary) {
        try { return { view: 'board', source: decodeURIComponent(secondary[1]), ticketId: decodeURIComponent(secondary[2]) }; }
        catch (e) { return { view: 'board', ticketId: null }; }
      }
      if (h.indexOf('/e/') === 0 && h.length > 3) {
        var rawEpic = h.slice(3);
        var epicID;
        try { epicID = decodeURIComponent(rawEpic); } catch (e) { epicID = rawEpic; }
        return { view: 'board', ticketId: null, epicId: epicID };
      }
      if (h.indexOf('/t/') === 0 && h.length > 3) {
        var raw = h.slice(3);
        // A malformed escape ("#/t/%") makes decodeURIComponent throw. Left
        // uncaught it would reject applyRoute, and the await in init() would
        // skip the board render that follows it.
        var id;
        try { id = decodeURIComponent(raw); } catch (e) { id = raw; }
        return { view: 'board', ticketId: id };
      }
      const pluginRoute = h.match(/^\/plugins\/([^/?#]+)$/);
      if (pluginRoute) {
        try { return { view: 'plugin', pluginPage: decodeURIComponent(pluginRoute[1]) }; } catch {}
      }
      const botsRoute = parseBotsRoute(h);
      if (botsRoute) return botsRoute;
      const automationsRoute = h.match(/^\/automations(?:\/([^/?]+)(\/edit)?)?(?:\?(.*))?$/);
      if (automationsRoute) {
        const params = new URLSearchParams(automationsRoute[3] || '');
        const filter = params.get('state');
        let id;
        try { id = automationsRoute[1] ? decodeURIComponent(automationsRoute[1]) : null; }
        catch { return { view: 'automations', ticketId: null }; }
        return { view: 'automations', ticketId: null, automationsId: id === 'new' ? null : id,
          automationsMode: id === 'new' ? 'new' : automationsRoute[2] ? 'edit' : id ? 'detail' : 'list',
          automationsFilter: ['enabled', 'paused'].includes(filter) ? filter : 'all', automationsQuery: params.get('q') || '' };
      }
      if (h === '/assistant' || h.startsWith('/assistant?')) {
        const params = new URLSearchParams(h.slice('/assistant'.length));
        const id = params.get('ticket');
        const source = params.get('source') || 'primary';
        return { view: 'assistant', assistantTicket: id ? { id, source, kind: source === 'primary' && params.has('epic') ? 'epic' : '' } : null };
      }
      if (h === '/new') return { view: 'new', ticketId: null };
      if (h === '/stats') return { view: 'stats', ticketId: null };
      if (h === '/today') return { view: 'today', ticketId: null };
      if (h === '/more') return { view: 'more', ticketId: null };
      if (h.startsWith('/archive/t/') && h.length > 11) {
        const raw = h.slice(11);
        let id;
        try { id = decodeURIComponent(raw); } catch { id = raw; }
        return { view: 'archive', ticketId: id, source: 'primary' };
      }
      if (h === '/archive') return { view: 'archive', ticketId: null };
      if (h === '/settings' || h.startsWith('/settings/') || h.startsWith('/settings?')) {
        const [path, query = ''] = h.split(/\?(.*)/s);
        let section;
        try { section = decodeURIComponent(path.slice('/settings/'.length)); } catch { section = ''; }
        const params = new URLSearchParams(query);
        return { view: 'settings', ticketId: null,
          settingsSection: SETTINGS_ROUTE_KEYS.includes(section) ? section : 'general',
          settingsQuery: params.get('q') || '', settingsField: params.get('field') || '' };
      }
      return { view: 'board', ticketId: null };
    },

    // Serialize the current view back to a hash. Inverse of parseHash.
    routeHash() {
      if (this.currentView === 'plugin') return '#/plugins/' + encodeURIComponent(this.pluginPage);
      if (this.currentView === 'bots') return this.botsHash();
      if (this.currentView === 'assistant') {
        const t = this.mobileAssistantContext;
        if (!t) return '#/assistant';
        const params = new URLSearchParams({ ticket: t.id });
        if (this.isSecondary(t)) params.set('source', t.source);
        else if (t.kind === 'epic') params.set('epic', '1');
        return '#/assistant?' + params.toString();
      }
      if (this.currentView === 'automations') {
        const params = new URLSearchParams();
        if (this.automationsFilter !== 'all') params.set('state', this.automationsFilter);
        if (this.automationsQuery) params.set('q', this.automationsQuery);
        const path = this.automationsEditing && !this.automationsSelected ? '/new'
          : this.automationsSelected && (this.automationsDetail || this.automationsEditing)
            ? '/' + encodeURIComponent(this.automationsSelected) + (this.automationsEditing ? '/edit' : '') : '';
        return '#/automations' + path + (params.size ? '?' + params.toString() : '');
      }
      if (this.currentView === 'archive') return this.archiveDetailOpen() ? '#/archive/t/' + encodeURIComponent(this.selectedTicket.id) : '#/archive';
      if (this.currentView === 'new') return '#/new';
      if (this.currentView === 'stats') return '#/stats';
      if (this.currentView === 'today') return '#/today';
      if (this.currentView === 'more') return '#/more';
      if (this.currentView === 'settings') {
        const params = new URLSearchParams();
        if (this.settingsQuery) params.set('q', this.settingsQuery);
        if (this.settingsField) params.set('field', this.settingsField);
        const section = SETTINGS_ROUTE_KEYS.includes(this.settingsSection) ? this.settingsSection : 'general';
        return '#/settings/' + section + (params.size ? '?' + params.toString() : '');
      }
      // A transient exact-read failure doesn't turn a stable link into a
      // board-list link. The next navigation (or retry) owns a new sequence.
      const ticket = unverifiedRoute?.navigation === this._navigationSeq ? unverifiedRoute.identity : this.selectedTicket;
      if (this.isSecondary(ticket)) return '#/s/' + encodeURIComponent(ticket.source) + '/t/' + encodeURIComponent(ticket.id);
      if (ticket) return '#/t/' + encodeURIComponent(ticket.id);
      if (this.selectedEpic) return '#/e/' + encodeURIComponent(this.selectedEpic.id);
      if (this.mobileColumnKey) {
        const hash = globalThis.location?.hash;
        if (this.mobileColumnRouteError && this.parseHash(hash).columnKey === this.mobileColumnKey) return hash;
        return '#/column/' + encodeURIComponent(this.mobileColumnKey);
      }
      return '#/';
    },

    writeHash({ replace = false } = {}) {
      if (routeLookup && routeLookup.navigation !== this._navigationSeq) this.cancelTicketRouteLookup();
      const adapter = this._settingsHistory;
      if (this._applyingRoute === this._navigationSeq || adapter?.routing === this._navigationSeq) return;
      if (adapter?.motion) {
        adapter.deferredWrite = { navigation: this._navigationSeq, replace };
        return;
      }
      const next = this.routeHash();
      if (location.hash === next) return;
      if (!adapter) {
        if (replace && typeof history !== 'undefined' && history.replaceState) history.replaceState(history.state, '', next);
        else location.hash = next;
        return;
      }
      this.cancelSettingsHistory();
      // Another navigation may supersede an asynchronous route before it is
      // accepted. Index the physical entry, not that older accepted route.
      const physical = historyMetadata(history.state) || adapter.current;
      const entry = { id: physical.id, index: physical.index + (replace ? 0 : 1),
        entry: replace ? physical.entry : historyIdentity(), hash: next };
      if (replace) {
        // Canonical encoding is still the same list. A replacement with a
        // different screen (e.g. unknown column → Tickets) has no parent.
        const previous = this.parseHash(location.hash);
        if (previous.columnKey && previous.columnKey === this.parseHash(next).columnKey) {
          entry.mobileParent = physical.mobileParent;
          entry.mobileList = mobileLists.get(physical.entry) ?? physical.mobileList;
        } else mobileLists.delete(physical.entry);
      } else if (physical.entry === adapter.current.entry && location.hash === adapter.current.hash) {
        if (this.currentView === 'board' && (this.selectedTicket || this.selectedEpic)) entry.mobileParent = 'detail';
        else if (this.currentView === 'assistant') entry.mobileParent = 'assistant';
        else if (this.parseHash(next).columnKey && this._mobileHistoryIsList(adapter.current)) entry.mobileParent = 'column';
      }
      history[replace ? 'replaceState' : 'pushState'](historyState(entry), '', next);
      adapter.length = history.length;
      if (!replace) adapter.tip = entry.index;
      adapter.current = entry;
      adapter.observed = entry;
      adapter.seen = historySignature(entry);
      this._settingsHistoryRemember();
    },

    _mobileHistoryIsList(entry) {
      return entry?.hash === '#/' || !!this.parseHash(entry?.hash).columnKey;
    },

    _rememberMobileList(entry, position) {
      if (!entry || !position) return;
      mobileLists.set(entry.entry, position);
      if (historyMetadata(history.state)?.entry === entry.entry && location.hash === entry.hash) {
        history.replaceState(historyState({ ...entry, mobileList: position }), '', entry.hash);
      }
    },

    _resetMobileListInteraction() {
      if (this.mobileResetListInteraction) this.mobileResetListInteraction();
      else if (this.sheet) this.closeSheet(false);
    },

    acceptMobileDetailRoute(ticket, kind = 'ticket') {
      const adapter = this._settingsHistory;
      const from = adapter?.current;
      const traversing = adapter?.routing === this._navigationSeq;
      if (!traversing && this._mobileHistoryIsList(from)) {
        const focusKey = ticket ? (kind === 'epic' ? ':epic:' + ticket.id : this.ticketKey(ticket)) : '';
        this._rememberMobileList(from, this.mobileCaptureList?.(focusKey));
      }
      this._resetMobileListInteraction();
      if (traversing && adapter.observed.hash === this.routeHash()) {
        adapter.current = adapter.observed;
      } else if (this._applyingRoute !== this._navigationSeq) this.writeHash();
    },

    openMobileColumn(key, select = false, focusKey = '') {
      return this.navigateDestination({ view: 'board', columnKey: key, selectColumn: select, focusKey });
    },

    mobileColumnBack() { return this._mobileRouteBack('column'); },
    mobileDetailBack() {
      if (this.currentView !== 'board') return this.closeDetail(false);
      return this._mobileRouteBack('detail');
    },

    _traverseMobileParent(kind) {
      const adapter = this._settingsHistory;
      if (!adapter) return false;
      if (adapter.mobileBackPending || adapter.motion) return true;
      const physical = historyMetadata(history.state);
      if (physical?.entry !== adapter.current.entry || physical.mobileParent !== kind ||
          location.hash !== adapter.current.hash || typeof history.go !== 'function') return false;
      adapter.mobileBackPending = true;
      history.go(-1);
      return true;
    },

    _mobileRouteBack(kind) {
      if (!this._traverseMobileParent(kind)) return this.navigateDestination({ view: 'board', replace: true });
    },

    reconcileMobileColumnRoute() {
      const adapter = this._settingsHistory;
      if (this._appDestroyed || this.needsAuth || this._applyingRoute === this._navigationSeq ||
          adapter?.routing === this._navigationSeq || adapter?.mobileBackPending || adapter?.motion ||
          !this.mobileColumnKey || this.parseHash(globalThis.location?.hash).columnKey !== this.mobileColumnKey) return;
      const status = this.activeTicketColumnRouteStatus();
      if (status === 'missing' || (status === 'unverified' && !this.mobileColumnRouteError) ||
          (status === 'valid' && this.mobileColumnRouteError)) return this.applyRoute();
    },

    async retryMobileColumnRoute() {
      if (!this.mobileColumnKey || !this.mobileColumnRouteError) return;
      const navigation = this._navigationSeq;
      await Promise.all([this.readTicketColumnConfig(), this.refreshTickets({ retrySources: true })]);
      if (!this._appDestroyed && !this.needsAuth && navigation === this._navigationSeq) return this.applyRoute();
    },

    // Own BOTH route listeners. App-created entries use the History API (which
    // emits neither event); a native traversal emits both events, handled once.
    setupSettingsHistory() {
      if (this._settingsHistory) return;
      const initial = historyMetadata(history.state) || { id: historyIdentity(), entry: historyIdentity(), index: 0 };
      history.replaceState(historyState(initial), '', location.hash || '#/');
      const current = { ...initial, hash: location.hash };
      const position = historyPosition();
      const adapter = { current, observed: current, seen: null, routing: null,
        length: history.length, tip: initial.index, offset: position === null ? null : position - initial.index,
        pending: null, motion: null, resuming: null, deferredWrite: null,
        listener: event => { void this._settingsHistoryChanged(false, event.type); } };
      try {
        const saved = JSON.parse(sessionStorage.getItem(HISTORY_KEY));
        if (saved?.id === initial.id && Number.isSafeInteger(saved.tip) && saved.tip >= initial.index) adapter.tip = saved.tip;
      } catch { /* Storage can be unavailable in private browsing. */ }
      this._settingsHistory = adapter;
      this._settingsHistoryRemember();
      window.addEventListener('popstate', adapter.listener);
      window.addEventListener('hashchange', adapter.listener);
    },

    _settingsHistoryRemember() {
      const adapter = this._settingsHistory;
      if (!adapter) return;
      try { sessionStorage.setItem(HISTORY_KEY, JSON.stringify({ id: adapter.current.id, tip: adapter.tip })); }
      catch { /* Storage can be unavailable in private browsing. */ }
    },

    destroySettingsHistory() {
      const adapter = this._settingsHistory;
      if (!adapter) return;
      window.removeEventListener('popstate', adapter.listener);
      window.removeEventListener('hashchange', adapter.listener);
      this.cancelSettingsHistory();
      adapter.resuming?.resolve(false);
      if (adapter.routing === this._navigationSeq) ++this._navigationSeq;
      this._settingsHistory = null;
    },

    // Keep editing must drop the continuation, not rewrite the hash. A queued
    // compensating go() still finishes, but does not create a navigation owner.
    cancelSettingsHistory() {
      const adapter = this._settingsHistory;
      if (!adapter) return;
      adapter.pending?.resolve?.(false);
      adapter.pending = null;
    },

    // Save/Discard passes the guard destination back through Alpine's proxy.
    // A primitive token survives that wrapping; object identity does not.
    // Resume by traversal, never a push that would destroy Forward history.
    resumeSettingsHistory(target) {
      const adapter = this._settingsHistory;
      const pending = adapter?.pending;
      if (!pending || pending.route[HISTORY_DESTINATION] !== target?.[HISTORY_DESTINATION] || this.settingsGuard) return null;
      if (!pending.promise) pending.promise = new Promise(resolve => { pending.resolve = resolve; });
      pending.resume = true;
      const promise = pending.promise;
      if (!adapter.motion) this._settingsHistoryContinue();
      return promise;
    },

    _settingsHistoryContinue() {
      const adapter = this._settingsHistory;
      const pending = adapter?.pending;
      if (!pending?.resume) return;
      adapter.pending = null;
      const delta = pending.to.index - adapter.current.index;
      if (!pending.traversable || !delta) {
        // A missing traversal delta must not become go(0), which reloads.
        void this.navigateDestination({ ...pending.route, replace: true }).then(pending.resolve);
        return;
      }
      adapter.resuming = pending;
      history.go(delta);
    },

    async _settingsHistoryChanged(force = false, eventType) {
      const adapter = this._settingsHistory;
      if (!adapter) return;
      adapter.mobileBackPending = false;
      let metadata = historyMetadata(history.state);
      const known = metadata?.id === adapter.current.id;
      // Hash assignments can emit popstate before hashchange, so waiting for
      // stack growth alone misses new entries that replace managed Forward.
      const position = historyPosition();
      const index = position !== null && adapter.offset !== null ? position - adapter.offset : null;
      const newBranch = !known && index === null && adapter.observed.index < adapter.tip;
      // An unknown popstate can also predate setup, so the Forward span alone
      // is not sufficient evidence to compensate a refused route by traversal.
      const forward = adapter.tip - adapter.observed.index;
      const truncated = newBranch && history.length < adapter.length && history.length === adapter.length - forward + 1;
      const traversable = known || index !== null || history.length > adapter.length || truncated || eventType !== 'popstate';
      if (!known) {
        metadata = { id: adapter.current.id, index: index ?? adapter.observed.index + (traversable || newBranch ? 1 : 0), entry: historyIdentity() };
        history.replaceState(historyState(metadata), '', location.hash);
        if ((traversable || newBranch) && (index === null || index > adapter.observed.index)) adapter.tip = metadata.index;
      }
      adapter.length = history.length;
      this._settingsHistoryRemember();
      const to = { ...metadata, hash: location.hash };
      const signature = historySignature(to);
      if (!force && signature === adapter.seen) return;
      const firstRoute = adapter.seen === null;
      adapter.seen = signature;
      const previous = adapter.observed;
      adapter.observed = to;
      if (adapter.motion) {
        const motion = adapter.motion;
        if (to.entry === motion.target.entry && to.id === motion.target.id) {
          adapter.current = to;
          adapter.motion = null;
          const deferred = adapter.deferredWrite;
          adapter.deferredWrite = null;
          if (deferred?.navigation === this._navigationSeq) this.writeHash({ replace: deferred.replace });
          else this._settingsHistoryContinue();
          return;
        }
        if (to.index - previous.index === motion.delta) {
          // A rapid second Back can run before our compensating go(). Its
          // relative delta then lands short of the origin. Correct only after
          // that go finishes; never queue competing compensating traversals.
          motion.delta = motion.target.index - to.index;
          if (motion.delta) history.go(motion.delta);
          return;
        }
      }
      const from = adapter.current;
      this.cancelSettingsHistory();
      const route = { ...this.parseHash(to.hash), [HISTORY_DESTINATION]: Symbol() };
      const navigation = ++this._navigationSeq;
      adapter.routing = navigation;
      const result = await this.navigateDestination(route, navigation, to, firstRoute);
      if (adapter.routing === navigation) adapter.routing = null;
      if (!this._settingsHistory || navigation !== this._navigationSeq) return false;
      if (result === false) {
        // A rejected route may already have changed its section or detail view.
        // Restore the accepted presentation without revealing a field behind
        // the leave dialog, and keep that restoration off the browser stack.
        adapter.routing = navigation;
        await this.navigateDestination({ ...this.parseHash(from.hash), restore: true }, navigation);
        if (adapter.routing === navigation) adapter.routing = null;
        if (!this._settingsHistory || navigation !== this._navigationSeq) return false;
        const delta = traversable ? from.index - to.index : 0;
        if (this.settingsGuard && this.settingsGuardTarget?.[HISTORY_DESTINATION] === route[HISTORY_DESTINATION]) {
          adapter.pending = { from, to, route, traversable: !!delta };
        }
        if (adapter.motion) {
          // The latest user traversal replaces the guard destination, but the
          // already queued compensation remains the sole owner of restoration.
        } else if (delta) {
          // A newer refusal can finish after the queued compensation has
          // already restored the origin. Restore from the observed physical
          // entry, not the destination captured before awaiting the guard.
          // Otherwise a second go(delta) can overshoot (or emit no event at
          // the stack boundary), leaving motion and its continuation stuck.
          const remaining = from.index - adapter.observed.index;
          if (remaining) {
            adapter.motion = { target: from, delta: remaining };
            history.go(remaining);
          } else {
            this._settingsHistoryContinue();
          }
        } else {
          // Unmanaged replaceState cannot be traversed. Restore in place, still
          // without pushing or cutting off the browser's Forward stack.
          history.replaceState(historyState(from), '', from.hash);
          adapter.observed = from;
          adapter.seen = historySignature(from);
        }
      } else {
        adapter.current = to;
        if (adapter.motion) adapter.motion.target = to;
        this.boardFilterRestoreURL();
        this._rememberMobileList(to, mobileLists.get(to.entry));
        this.writeHash({ replace: true });
      }
      if (adapter.resuming) {
        adapter.resuming.resolve(result !== false);
        adapter.resuming = null;
      }
      return result;
    },

    // Apply the current hash. Managed history events call
    // _settingsHistoryChanged(); the fallback hashchange listener calls applyRoute().
    async applyRoute() {
      if (this._settingsHistory) return this._settingsHistoryChanged(true);
      return this.navigateDestination({ ...this.parseHash(location.hash), replace: true });
    },

    async navigateDestination(r, navigation, historyEntry, firstRoute = false) {
      const resumed = this.resumeSettingsHistory(r);
      if (resumed) return resumed;
      // The desktop keeps its dock, even when opening a link copied on a phone.
      const desktopAssistant = r.view === 'assistant' && !this.isMobile;
      if (desktopAssistant) r = { ...r, ...this.mobileAssistantReturnRoute(r.assistantTicket) };
      if (navigation == null) navigation = ++this._navigationSeq;
      var mine = () => navigation === this._navigationSeq && !this._appDestroyed;
      if (!mine()) return false;
      this.cancelTicketRouteLookup();
      unverifiedRoute = null;
      const adapter = this._settingsHistory;
      const from = adapter?.current;
      const returningFromAssistant = this.currentView === 'assistant' && r.view === 'board';
      const fromList = this.currentView === 'board' && !this.selectedTicket && !this.selectedEpic;
      const toList = r.view === 'board' && !r.ticketId && !r.epicId;
      const listChanged = !fromList || this.mobileColumnKey !== (r.columnKey || '') ||
        (historyEntry && (firstRoute || from?.entry !== historyEntry.entry));
      // For an explicit overlay open, acceptMobileDetailRoute captures the
      // exact opener once it knows the ticket or Epic was accepted. For a
      // traversal, capture before changing views without inventing an opener.
      const capture = !toList ? historyEntry || r.view !== 'board' : listChanged && !firstRoute;
      const outgoing = !r.restore && this.isMobile && fromList && capture && this._mobileHistoryIsList(from)
        ? this.mobileCaptureList?.(r.focusKey || '') : null;
      const leaveList = () => {
        if (r.restore || !mine()) return;
        this._rememberMobileList(from, outgoing);
        if (fromList) this._resetMobileListInteraction();
        this.mobileColumnKey = '';
        this.mobileColumnRouteError = '';
      };
      if (this.currentView === 'settings') ++this._settingsRevealSeq;
      // A ticket link can resolve to Archive without showing the board list.
      if (r.view === 'board' && r.ticketId && this.currentView !== 'board') this._boardTicketNavigation = navigation;
      this._applyingRoute = navigation;
      let lookup;
      try {
        if (this.currentView !== r.view) {
          if (await this.gotoView(r.view, navigation, r) === false || !mine()) return false;
        }
        if (r.view === 'assistant') {
          // Keep a ticket's selected panel alive for native Back. A visit to
          // another tab still clears it through the usual destination logic.
          this.mobileAssistantEnter(r.assistantTicket, !!historyEntry || r.restore, !r.restore);
          leaveList();
          return mine();
        }
        if (r.view === 'settings') {
          this.settingsSection = SETTINGS_ROUTE_KEYS.includes(r.settingsSection) ? r.settingsSection : 'general';
          this.settingsQuery = r.settingsQuery || '';
          this.settingsField = r.settingsField || '';
          // Restoring a guarded route must not move focus behind its dialog.
          if (!r.restore && this.settingsApplyRoute) await this.settingsApplyRoute(r, navigation);
          leaveList();
          return mine();
        }
        if (r.view === 'plugin') this.pluginPage = r.pluginPage;
        if (r.view === 'bots') {
          if (this.selectedTicket) this.closeDetail(false);
          leaveList();
          return await this.botsApplyRoute(r, navigation) && mine();
        }
        if (r.view === 'automations') {
          if (this.selectedTicket) this.closeDetail(false);
          if (this.selectedEpic && await this.closeEpic(false) === false) return false;
          if (!mine()) return false;
          if (await this.automationsApplyRoute(r, navigation) === false || !mine()) return false;
          this.automationsFilter = r.automationsFilter || 'all';
          this.automationsQuery = r.automationsQuery || '';
          leaveList();
          return true;
        }
        // The two overlays are exclusive, so the epic branch closes whichever
        // one the hash does not name.
        if (r.epicId) {
          if (this.selectedTicket) this.closeDetail(false);
          if ((!this.selectedEpic || this.selectedEpic.id !== r.epicId) && await this.openEpic(r.epicId, navigation) === false) return false;
          if (!mine()) return false;
        } else if (this.selectedEpic) {
          if (await this.closeEpic(false) === false) return false;
          if (!mine()) return false;
        }
        if (r.view === 'archive') {
          if (r.ticketId) await this.archiveOpenRow({ id: r.ticketId }, navigation);
          else if (this.archiveDetailOpen()) this.archiveCloseDetail(false);
          if (!mine()) return false;
        } else if (r.ticketId) {
          const identity = { source: r.source || 'primary', id: r.ticketId };
          const alreadySelected = this.sameTicket(this.selectedTicket, identity);
          const key = this.ticketKey(identity);
          let t = alreadySelected ? this.selectedTicket : this.sourceTicketById(identity.id, identity);
          if (!t) {
            lookup = { controller: new AbortController(), navigation, touched: this._beginSnapshot() };
            routeLookup = lookup;
            const current = () => mine() && routeLookup === lookup;
            const pendingWrite = () => this._editorSaves[key]?.pending || this._noteHasTail?.(key);
            try {
              t = await this.ticketRead(async signal => {
                const view = this.ticketOpeningView?.(identity);
                while (current() && !signal.aborted && !this.needsAuth) {
                  if (pendingWrite()) {
                    if (this._editorSaves[key]?.pending) await this._waitEditorSaves(key);
                    if (this._noteHasTail?.(key)) await this._noteWaitForTail(key);
                    continue;
                  }
                  lookup.touched.delete(key);
                  const ack = this._editorAckVersion(key);
                  lookup.current = () => mine() && !signal.aborted && !this.needsAuth && !lookup.touched.has(key) &&
                    ack === this._editorAckVersion(key) && !pendingWrite();
                  try {
                    const exact = this.readExactTicket(identity, signal, 'Failed to look up ticket', lookup.current, { view });
                    // A hash change can precede the startup access check.
                    if (this.boardScoped && !this.loading && !this.isSecondary(identity)) {
                      lookup.related = startRelatedReads(identity.id);
                    }
                    const full = await exact;
                    if (lookup.current()) return { ...full, source: identity.source };
                  } catch (e) {
                    if (signal.aborted || lookup.current()) throw e;
                  }
                  lookup.related?.controller.abort();
                  lookup.related = null;
                }
              }, lookup.controller);
              if (!current()) return false;
            } catch (e) {
              if (!current()) return false;
              if (this.selectedTicket && !this.sameTicket(this.selectedTicket, identity)) this.closeDetail(false);
              if (e.status === 404) {
                this.error = 'Historical ticket ' + identity.id + ' is missing. It may have been deleted.';
              } else {
                unverifiedRoute = { navigation, identity };
                if (!this.needsAuth) this.error = e.message;
              }
              return true;
            } finally {
              if (routeLookup === lookup) routeLookup = null;
            }
          }
          if (t?.status === 'archived' && !this.isSecondary(t)) {
            lookup?.related?.controller.abort();
            if (await this.gotoView('archive', navigation, { view: 'archive', ticketId: t.id }) === false || !mine()) return false;
            await this.archiveOpenRow(t, navigation, lookup?.current);
            if (!mine()) return false;
          } else if (t && !alreadySelected) {
            const acceptLookup = lookup?.related ? () => {
              if (!lookup.current()) return false;
              const reads = lookup.related;
              lookup.related = null;
              return reads;
            } : lookup?.current;
            if (this.isMobile) await this.openMobileTicket(t, navigation, acceptLookup);
            else await this.selectTicket(t, navigation, acceptLookup);
            if (!mine()) return false;
          } else if (alreadySelected) {
            // The retained panel missed field invalidations while hidden.
            if (returningFromAssistant) void this.refreshDetailFields();
            if (t.document_deferred && !this.detailLoading) this._activateTicketPane(this.detailMode());
          }
        } else if (this.selectedTicket) {
          this.closeDetail(false);
        }
        if (!mine()) return false;
        if (toList) {
          const key = r.columnKey || '';
          const status = key ? this.ticketColumnRouteStatus(key) : 'missing';
          const nextColumn = status === 'missing' ? '' : key;
          const switchedList = listChanged || this.mobileColumnKey !== nextColumn;
          this.mobileColumnKey = nextColumn;
          this.mobileColumnRouteError = status === 'unverified' ? 'Couldn’t verify this list' : '';
          if (!r.restore && (switchedList || r.selectColumn)) {
            this._rememberMobileList(from, outgoing);
            this._resetMobileListInteraction();
            if (this.isMobile) {
              const incoming = nextColumn === key && historyEntry;
              const position = incoming ? mobileLists.get(incoming.entry) ?? incoming.mobileList ?? null : null;
              if (switchedList && (!firstRoute || nextColumn || position)) this.mobileRestoreList?.(position);
              if (r.selectColumn && this.mobileColumnKey === 'open' && status === 'valid') this.mobileStartSelection?.();
            }
          }
        } else if (r.view !== 'board' || this.currentView !== 'board') leaveList();
        else if (!r.restore) this._rememberMobileList(from, outgoing);
        if (r.view === 'board' && this.terminalWanted()) this.openTerminal();
        if (r.view === 'board' && this.isMobile && (r.ticketId || r.epicId) && this.parseHash(from?.hash).view === 'assistant') {
          this.$nextTick(() => { if (mine() && this.currentView === 'board') this.focusMobileDetail?.(); });
        }
        if (desktopAssistant && !r.restore) {
          this.assistantPickChat('', false);
          this.assistantOpenWindow();
        }
        return true;
      } finally {
        lookup?.related?.controller.abort();
        if (lookup) this._endSnapshot(lookup.touched);
        if (this._boardTicketNavigation === navigation) this._boardTicketNavigation = null;
        if (this._applyingRoute === navigation) this._applyingRoute = null;
        if (mine()) this.writeHash({ replace: !!r.replace });
      }
    },

    // where names the control that shows the tick, so copying from the header
    // crumb does not also tick the ID row on the same page.
    copyTicketId(id, where = 'field') {
      if (!id) return;
      navigator.clipboard.writeText(id);
      this.copiedId = where;
      setTimeout(() => { if (this.copiedId === where) this.copiedId = null; }, 1200);
    },

    copyBranch(branch) {
      if (!branch) return;
      navigator.clipboard.writeText(branch);
      this.copiedBranch = branch;
      setTimeout(() => { this.copiedBranch = null; }, 1200);
    },

    copyCmd(cmd) {
      if (!cmd) return;
      navigator.clipboard.writeText(cmd);
      this.copiedCmd = cmd;
      setTimeout(() => { this.copiedCmd = null; }, 1200);
    },

    async action(type) {
      // Preserve immediate wait guidance, including callers that only render
      // workflow diagnostics. The dispatcher rechecks this after draining saves.
      if (type === 'retry' && this.workflowWaiting?.(this.selectedTicket) && !this.selectedTicket.graph_execution.wait.disarmed) {
        this.error = this.workflowReleaseInstructions(this.selectedTicket);
        return { outcome: 'refused', error: this.error };
      }
      const key = this.ticketKey(this.selectedTicket);
      if (!key) return { outcome: 'refused' };
      return this.dispatchLifecycle(key, this.lifecycleFromEndpoint(key, type));
    },

    openDeleteModal() {
      if (this.isFolder(this.selectedTicket) || !this.ticketCanControl(this.selectedTicket) || this.deleteSubmitting) return;
      this._lifecycleDeleteCommand = this.lifecycleCommand(this.selectedTicket, { id: 'delete', confirmed: true });
      this.deleteModal = true;
    },

    closeDeleteModal() {
      if (this.deleteSubmitting) return;
      this.deleteModal = false;
    },

    async deleteSelectedTicket() {
      const key = this.ticketKey(this.selectedTicket);
      if (!key || this.isFolder(this.selectedTicket) || this.deleteSubmitting) return { outcome: 'refused' };
      this.deleteSubmitting = true;
      try {
        const result = await this.dispatchLifecycle(key, this._lifecycleDeleteCommand || { id: 'delete', confirmed: true });
        if (result.outcome === 'success') this.deleteModal = false;
        return result;
      } finally {
        this.deleteSubmitting = false;
      }
    },

    // Whether the panel offers schedule controls. An uninitialized ticket has
    // no pickup to postpone, and a later status has already been picked up. The
    // daemon holds the rest of the rules, an open annotation pass among them,
    // and its refusal is what the editor shows.
    canSchedule(ticket) {
      return this.ticketCanControl(ticket) && ticket.kind !== 'epic' && !!ticket.kontora && ['open', 'todo'].includes(ticket.status);
    },

    // A ticket's scheduled pickup as local wall time, or "" when it has none.
    // A value the daemon could not parse is shown as it stands, so a bad hand
    // edit is visible rather than silently dropped.
    //
    // The pattern is the daemon's RFC 3339, not what Date accepts: Date reads
    // "2026-09-01" as a valid instant, and rendering a time for a value the
    // daemon will never fire is worse than showing the text.
    scheduleLabel(ticket) {
      var raw = ticket && ticket.scheduled_at;
      if (!raw) return '';
      var rfc3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;
      if (!rfc3339.test(raw) || isNaN(new Date(raw).getTime())) return raw;
      return this.formatAbsDate(raw);
    },

    // The card chip's two halves, or null when there is nothing to show. A
    // value scheduleLabel could not read has no time to shorten either, so the
    // chip is left off and the rail is where the raw text shows up.
    scheduleChip(ticket) {
      return scheduleChipLabel(ticket && ticket.scheduled_at, this.now ? new Date(this.now) : new Date());
    },

    // The min the schedule inputs carry, recomputed whenever the editor opens so
    // it never sits behind the clock.
    scheduleMin() {
      return scheduleMinLocal();
    },

    // ticket defaults to the open one; the phone's sheet passes the card it was
    // opened from, which is not always what the detail overlay holds.
    openScheduleEditor(ticket) {
      var t = ticket || this.selectedTicket;
      if (!this.canSchedule(t)) return;
      this.scheduleDraft = isoToLocalInput(t.scheduled_at);
      this.scheduleSubmitting = this.lifecyclePending?.[this.ticketKey(t)] === 'schedule';
      this.scheduleError = null;
      this.scheduleEditing = true;
    },

    closeScheduleEditor() {
      if (this.scheduleSubmitting) return;
      this.scheduleEditing = false;
      this.scheduleError = null;
    },

    async submitSchedule(ticket) {
      var t = ticket || this.selectedTicket;
      // The same parser every schedule surface uses, so the native picker's
      // value and a time typed by hand are read the one way.
      var parsed = parseScheduleInput(this.scheduleDraft, new Date());
      var iso = parsed.iso;
      if (!iso) {
        this.scheduleError = parsed.error || 'Enter a date and a time.';
        return;
      }
      // A zoneless input cannot spell the repeated hour of a DST fall-back, so
      // saving an untouched draft would move such a pickup an hour. An
      // unchanged draft asks for nothing, so it sends nothing.
      if (t && this.scheduleDraft === isoToLocalInput(t.scheduled_at)) {
        this.scheduleEditing = false;
        this.scheduleError = null;
        return;
      }
      return this._postSchedule(ticket, { scheduled_at: iso });
    },

    async clearTicketSchedule(ticket) {
      return this._postSchedule(ticket, { clear: true });
    },

    async _postSchedule(ticket, body) {
      var t = ticket || this.selectedTicket;
      if (!this.ticketCanControl(t)) return { outcome: 'refused' };
      const key = this.ticketKey(t);
      if (this.lifecycleBusy(key)) return { outcome: 'busy' };
      const current = () => this.ticketKey(this.sheet?.type === 'schedule' ? this.sheet.ticket : this.selectedTicket);
      this.scheduleSubmitting = true;
      this.scheduleError = null;
      try {
        const result = await this.dispatchLifecycle(key, { id: 'schedule', body });
        if (current() !== key) return result;
        if (result.outcome === 'success') this.scheduleEditing = false;
        else this.scheduleError = result.error || 'Schedule not completed (' + result.outcome + ').';
        return result;
      } finally {
        this.scheduleSubmitting = this.lifecyclePending?.[current()] === 'schedule';
      }
    },

    // Fold the daemon's answer back into the board and the open ticket. The
    // response is the whole ticket, so it also carries the status change a
    // schedule makes to a todo ticket.
    _applyScheduled(updated) {
      if (!updated || !updated.id) return;
      this._noteReconcileTicket?.(updated);
      const entries = this.isSecondary(updated) ? this.secondaryTickets : this.tickets;
      const idx = entries.findIndex(t => this.sameTicket(t, updated));
      if (idx >= 0) entries[idx] = this.boardEntry(updated);
      // The schedule route answers with the detail projection, body included,
      // so the open ticket can be replaced whole.
      if (this.sameTicket(this.selectedTicket, updated)) {
        if (this.editing && this.editorCanEdit(updated)) this.reconcileCleanEditor(updated);
        this.selectedTicket = updated;
      }
      this.recomputeBoard();
    },

    ticketActionWouldStart(endpoint, body) {
      if (endpoint === 'run' || endpoint === 'retry') return true;
      if (endpoint === 'move' && body && body.status === 'todo') return true;
      return false;
    },

    moveTicketVia(ticketId, endpoint, body) {
      return this.dispatchLifecycle(ticketId, this.lifecycleFromEndpoint(ticketId, endpoint, body));
    },

    async moveTask(ticketId, newStatus, expected) {
      const command = this.lifecycleCommand(ticketId, 'move:' + newStatus);
      if (command && expected !== undefined) command.expected = expected;
      const result = await this.dispatchLifecycle(ticketId, command);
      // A rejected drop has already changed Sortable's DOM, not canonical data.
      if (this.boardScoped && this.lifecycleBusy(ticketId)) this._renderScopedColumns();
      else this.recomputeBoard();
      return result;
    },

    _isPreMoveSnapshot(ticket) {
      if (this.isSecondary(ticket)) return false;
      const chain = moves.get(ticket.id);
      // A newer write may return the ticket to its pre-Move status.
      return chain && !chain.touched.has(ticket.id) && chain.previous.status === ticket.status &&
        (ticket.updated_at || this.boardScoped) && chain.previous.updated_at === ticket.updated_at && chain.current.status !== ticket.status;
    },

    _pendingScopedBoardMove(ticket) {
      if (this.isSecondary(ticket)) return null;
      const chain = moves.get(ticket.id);
      if (chain && !chain.touched.has(ticket.id)) return chain.current;
      return null;
    },

    _protectPendingMoves(incoming, touched) {
      if (!moves.size) return;
      for (const row of incoming) {
        if (this._isPreMoveSnapshot(row)) touched.add(row.id);
      }
    },

    async _moveTaskTransport(ticketId, newStatus, { managed = false } = {}) {
      this.error = null;
      const ticket = this.tickets.find(t => t.id === ticketId);
      if ((ticket && !this.ticketCanControl(ticket)) || this.isSecondary(this.ticketIdentity(ticketId))) return;
      if (!ticket) return { outcome: 'refused' };
      let chain = moves.get(ticketId);
      const mine = () => {
        const row = this.tickets.find(t => t.id === ticketId);
        return !this._appDestroyed && moves.get(ticketId) === chain &&
          !chain.touched.has(ticketId) && (!row || row === chain.current);
      };
      if (!chain || !mine()) {
        chain = { previous: { ...ticket }, requests: [], pending: 0, touched: this._beginSnapshot(), current: ticket };
        moves.set(ticketId, chain);
      }
      // Rollback skips failed optimistic states and keeps the last successful response or the original ticket.
      // Ordinary moves park custom statuses; only a daemon claim activates them.
      const move = { result: { ...ticket, status: newStatus, execution_active: newStatus === 'in_progress' }, failed: false };
      chain.requests.push(move);
      chain.pending++;
      const reconcile = () => {
        if (mine()) {
          const latest = chain.requests.filter(request => !request.failed).pop();
          const value = latest ? latest.result : chain.previous;
          if (value !== chain.value) {
            this.applyTicketUpdate(value, { optimisticMove: !latest?.acknowledged, preserveBoardMembership: true });
            chain.current = this.tickets.find(t => t.id === ticketId);
            chain.value = value;
            // Ignore our own writes, but retain invalidation from any intervening authoritative update.
            chain.touched.delete(ticketId);
          }
        }
        if (this.boardScoped) this._renderScopedColumns();
        else this.recomputeBoard();
      };
      reconcile();
      let outcome = 'success';
      let failure = null;
      try {
        const res = await fetch(this.ticketURL(ticketId, '/move'), {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ status: newStatus }),
        });
        this.checkTicketWriteAuth?.(res);
        if (!res.ok) {
          const data = await res.json().catch(() => ({}));
          if (res.status >= 500) throw new Error(data.error || 'Move failed');
          failure = this.error = data.error || 'Move failed';
          outcome = 'failed';
          move.failed = true;
        } else {
          const updated = await res.json();
          if (!this._lifecycleAcknowledges(ticketId, updated, true)) throw new Error('Invalid move acknowledgement');
          move.result = updated;
          move.acknowledged = true;
        }
        reconcile();
      } catch (e) {
        failure = e.message;
        outcome = 'uncertain';
        move.failed = true;
        reconcile();
        if (!managed) {
          this.error = 'Move result uncertain; refresh before trying again: ' + failure;
          await this._lifecycleRefresh(ticketId);
        }
      } finally {
        if (--chain.pending === 0) {
          this._endSnapshot(chain.touched);
          if (moves.get(ticketId) === chain) moves.delete(ticketId);
        }
        if (this.boardScoped) this.invalidateBoardQuery();
      }
      return { outcome, ...(failure ? { error: failure } : {}) };
    },

    // A field patch has its own revision pair and must never be acknowledged by
    // a description autosave. Keep only unsaved changes across detail visits.
    detailFieldPanel() {
      const ticket = this.selectedTicket;
      return this.boardDetailOpen() && !this.isSecondary(ticket) && this.fieldPanel?.id === ticket.id ? this.fieldPanel : null;
    },

    async refreshDetailFields() {
      const ticket = this.selectedTicket;
      if (!this.boardDetailOpen() || this.isSecondary(ticket)) return;
      const id = ticket.id;
      const schema = this.configCache?.ticket_field_revision;
      const draft = this.fieldDrafts[id];
      if (!schema && !draft) {
        this.fieldPanel = null;
        return;
      }
      if (!this.detailFieldPanel()) this.fieldPanel = { id, editing: !!draft };
      const panel = this.fieldPanel;
      if (draft?.pending) {
        draft.refresh = true;
        return;
      }
      if (!schema) {
        panel.current = null;
        return;
      }
      // SSE carries no values (even when the last value disappeared). Coalesce
      // bursts, but don't publish a read overtaken by an event or a write.
      if (fieldRead?.panel === panel) {
        fieldRead.again = true;
        return;
      }
      const read = fieldRead = { panel };
      const current = () => fieldRead === read && this.detailFieldPanel() === panel && !this._appDestroyed;
      try {
        const snapshot = await this.ticketRead(signal => this.readTicketJSON(this.ticketURL(ticket, '/fields'), signal,
          'Could not load ticket fields.', current, { cache: 'no-store' }));
        if (!current() || read.again) return;
        // Conflicting stored data may not have a computable revision.
        if (!snapshot?.schema_revision || (!snapshot.field_revision && snapshot.conflict !== true) || !Object.hasOwn(snapshot, 'fields')) throw new Error();
        snapshot.fields ??= {}; // A nil map is the normal all-absent response.
        panel.current = snapshot;
        panel.error = '';
        if (snapshot.schema_revision !== schema) await this.refreshConfigCache();
      } catch {
        if (current()) panel.error = 'Could not load ticket fields. Check for changes before saving.';
      } finally {
        if (fieldRead === read) {
          fieldRead = null;
          if (read.again && this.detailFieldPanel() === panel) void this.refreshDetailFields();
        }
      }
    },

    detailFieldsEditable(panel) {
      return !!panel.current && !panel.error && !panel.current.conflict &&
        panel.current.schema_revision === this.configCache?.ticket_field_revision &&
        this.editorCanEdit() && this.ticketCanControl(this.selectedTicket) && !this.detailLoading && !this.lifecycleBusy(this.selectedTicket);
    },

    detailFieldRows(panel) {
      const current = panel.current;
      if (!current || current.conflict || current.schema_revision !== this.configCache?.ticket_field_revision) return [];
      const changes = this.fieldDrafts[panel.id]?.changes || {};
      return this.ticketFieldEntries().map(([key, field]) => {
        const value = Object.hasOwn(changes, key) ? changes[key] : current.fields[key];
        const choices = field.type === 'bool' ? ['false', 'true'] : field.enum || [];
        const raw = String(value ?? '');
        // A reloaded enum might no longer include a draft choice. Keep it
        // visible until the user corrects it, rather than showing the first option.
        const options = value != null && choices.length && !choices.includes(raw) ? [raw, ...choices] : choices;
        return { key, label: this.ticketFieldLabel(key), type: field.type, options, enabled: value != null,
          raw, initial: String(current.fields[key] ?? choices[0] ?? ''), invalid: current.invalid?.includes(key) };
      });
    },

    changeDetailField(panel, key, raw) {
      if (!this.detailFieldsEditable(panel) || this.fieldDrafts[panel.id]?.pending || this.fieldDraftStale(panel)) return;
      this.fieldDrafts[panel.id] ||= { base: panel.current, changes: {} };
      const draft = this.fieldDrafts[panel.id];
      draft.error = '';
      const original = draft.base.fields[key];
      if (raw === (original == null ? null : String(original))) delete draft.changes[key];
      else draft.changes[key] = raw;
      if (!Object.keys(draft.changes).length) delete this.fieldDrafts[panel.id];
    },

    async saveDetailFields(panel) {
      const draft = this.fieldDrafts[panel.id];
      if (!draft || draft.pending || !this.detailFieldsEditable(panel) || this.fieldDraftStale(panel)) return;
      const { field_revision, schema_revision } = draft.base;
      const set = {}, unset = [];
      for (const [key, raw] of Object.entries(draft.changes)) {
        if (raw === null) unset.push(key);
        else {
          try { set[key] = this.ticketFieldValue(key, raw); }
          catch (error) {
            draft.error = error.message;
            return;
          }
        }
      }
      draft.pending = true;
      draft.error = '';
      draft.refresh = fieldRead?.panel === panel;
      fieldRead = null;
      try {
        const response = await fetch(this.ticketURL(panel.id, '/fields', 'PUT'), {
          method: 'PUT', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ field_revision, schema_revision, set, unset }),
        });
        this.checkTicketWriteAuth(response);
        const saved = await response.json();
        if (!response.ok || !saved?.field_revision || !saved.schema_revision || !Object.hasOwn(saved, 'fields')) {
          draft.error = saved?.error || 'Could not confirm the save. Check the current values.';
          return;
        }
        delete this.fieldDrafts[panel.id];
        const active = this.detailFieldPanel();
        if (active?.id === panel.id) {
          saved.fields ??= {};
          active.current = saved;
          active.editing = false;
        }
        this.scheduleBoardFlush();
      } catch {
        draft.error = 'Could not confirm the save. Check the current values.';
      } finally {
        draft.pending = false;
        if ((draft.refresh || draft.error) && this.detailFieldPanel()?.id === panel.id) void this.refreshDetailFields();
      }
    },

    editSettingsScope() {
      const app = this;
      return {
        get configCache() { return app.ownerConfig(app.selectedTicket); },
        agentRunningCount(name) { return app.isServer(app.selectedTicket) ? 0 : app.agentRunningCount(name); },
      };
    },

    async _loadDetailSettings(ticket) {
      const detail = this._ticketDetailSeq;
      const current = () => !this._appDestroyed && !this.needsAuth && detail === this._ticketDetailSeq && this.sameTicket(ticket, this.selectedTicket);
      try {
        await this.loadOwnerConfig(ticket);
        return current() && !!this.ownerConfig(ticket);
      } catch (error) {
        if (current()) this.error = error.message;
        return false;
      }
    },

    async startEditing() {
      if (this.detailLoading) return;
      if (!this.ticketDescriptionLoaded()) {
        const detail = this._ticketDetailSeq;
        const navigation = this._navigationSeq;
        if (!await this.ensureTicketDocument() || detail !== this._ticketDetailSeq || navigation !== this._navigationSeq ||
            this.editing || !this.ticketDocumentReady()) return;
      }
      const ticket = this.selectedTicket;
      if (this.isServer(ticket) && !this.ownerConfig(ticket) && !await this._loadDetailSettings(ticket)) return;
      if (!this.editorCanEdit()) return;
      const id = this.ticketKey(ticket);
      if (this.editing && this._editorTicketKey === id) {
        this.reconcileCleanEditor(this.selectedTicket);
        return;
      }
      this.editingBody = false;
      const generation = ++this._editorGeneration;
      this._editorTicketKey = id;
      const state = this._loadEditorDraft(this.selectedTicket, this._editorSnapshot(this.selectedTicket));
      this._showEditorDraft(state.draft);
      this.editing = true;
      this.editSubmitting = false;
      this.editSaved = false;
      if (!this.isServer(ticket) && !this.configCache) {
        try {
          const res = await fetch('/api/config');
          if (res.ok) {
            this.configCache = await res.json();
          } else {
            this.error = 'Failed to load configuration';
          }
        } catch (e) {
          this.error = 'Failed to load configuration: ' + (e.message || e);
        }
      }
      if (generation !== this._editorGeneration || this.ticketKey(this.selectedTicket) !== id) return;
      this._editInherited = this.projectDefaultsFor(this.editForm.path, false, this.ownerConfig(ticket));
    },

    _editorSnapshot(ticket) {
      const snapshot = { description: this.descriptionText(ticket) };
      for (const key of ['path', 'branch', 'base_branch']) snapshot[key] = ticket[key] || '';
      snapshot.agent = savedTicketAgent(ticket);
      if (ticket.kind !== 'epic' && !this.sameTicket(this.selectedEpic, ticket)) snapshot.pipeline = ticket.pipeline || '';
      return snapshot;
    },

    _showEditorDraft({ description, ...fields }) {
      const lead = description.startsWith('\n') ? '\n' : '';
      if (this.selectedEpic) {
        this._epicBriefLead = lead;
        this.editForm.body = description.slice(lead.length);
        this.epicBriefSaved = false;
        return;
      }
      this._bodyLead = lead;
      this.editForm = { ...fields, body: description.slice(lead.length) };
      this._editAgentFollowsProject = !fields.agent;
      this._editInherited = this.projectDefaultsFor(fields.path, false, this.ownerConfig(this.selectedTicket));
      this.editSaved = false;
    },

    _liveEditorDraft(key) {
      if (this.selectedEpic?.id === key && this._epicDetail?.id === key) {
        return { ...this._editorSaves[key]?.draft, description: this._epicBriefLead + this.editForm.body };
      }
      if (this.editing && this._editorTicketKey === key && this.ticketKey(this.selectedTicket) === key) {
        return this._ordinaryEditorDraft();
      }
      return this._editorSaves[key]?.draft;
    },

    reconcileCleanEditor(full) {
      const key = this.ticketKey(full);
      if (!this.sameTicket(this.selectedTicket || this.selectedEpic, full) || !this._validEditorTicket(key, full) ||
          this.editorComposing || this._epicBriefSave) return false;
      const state = this._editorSaves[key];
      if (state && (state.pending || state.failed || !this._sameEditorDraft(state.draft, state.ack) ||
          !this._sameEditorDraft(this._liveEditorDraft(key), state.ack))) return false;
      if (this.editing && (!state || this._editorTicketKey !== key)) return false;
      if (this.editing || this.selectedEpic || state) {
        const next = this._loadEditorDraft(full, this._editorSnapshot(full));
        if (this.editing || this.selectedEpic) this._showEditorDraft(next.draft);
      }
      const selected = this.selectedTicket || this.selectedEpic;
      if (selected === full) return true;
      for (const field of ['edit_revision', 'description', 'description_tail', 'body', 'body_hash', 'path', 'agent',
        'agent_override', 'saved_agent', 'pipeline', 'branch', 'base_branch', 'document_deferred']) selected[field] = full[field];
      return true;
    },

    // Membership is a preview snapshot. The backend resolves defaults again on submit.
    projectDefaultsFor(path, epicChild = false, config = this.configCache) {
      var project = this.projectForPath(path, config) || {};
      var source = epicChild && project.epic_child_pipeline ? 'epic_child_pipeline'
        : project.pipeline ? 'pipeline' : config?.default_pipeline ? 'default_pipeline' : '';
      return {
        pipeline: source === 'default_pipeline' ? config.default_pipeline : (project[source] || ''),
        pipelineSource: source,
        agent: project.agent || '',
      };
    },

    // Path edits preserve the stored workflow. Only the inherited agent follows the project.
    onEditPathChange() {
      var next = this.projectDefaultsFor(this.editForm.path, false, this.ownerConfig(this.selectedTicket));
      if (this._editAgentFollowsProject) this.editForm.agent = next.agent;
      this._editInherited = next;

      return this.saveEdit();
    },

    _ordinaryEditorDraft() {
      var draft = { description: this._bodyLead + this.editForm.body };
      ['path', 'agent', 'branch', 'base_branch'].forEach(key => { draft[key] = this.editForm[key] || ''; });
      if (this.selectedTicket?.kind !== 'epic') draft.pipeline = this.editForm.pipeline || '';
      return draft;
    },

    async saveEdit() {
      if (!this.selectedTicket || !this.editing) return true;
      var id = this.ticketKey(this.selectedTicket);
      if (id !== this._editorTicketKey) return false;
      var submitted = this._ordinaryEditorDraft();
      if (this.editorComposing || (!this.isServer(this.selectedTicket) && !this.ticketCanEdit(this.selectedTicket))) {
        if (this._editorSaves[id]) this._editorSaves[id].draft = { ...submitted };
        return false;
      }
      const current = this._editorSaves[id];
      if (this._claimKey !== id && current && !current.pending && !current.failed && !current.blockReason &&
          this._sameEditorDraft(submitted, current.ack)) {
        current.draft = { ...submitted };
        return true;
      }
      var generation = this._editorGeneration;
      this.editSubmitting = true;
      this.editSaved = false;
      var pending = this._queueEditorSave(id, submitted, generation);
      var ok = await pending;
      if (this.ticketKey(this.selectedTicket) === id && generation === this._editorGeneration) {
        const state = this._editorSaves[id];
        this.editSubmitting = !!state?.pending;
        this.editSaved = ok && state?.tail === pending && this._sameEditorDraft(this._ordinaryEditorDraft(), submitted);
        // The server adds a newline before Notes. Claim compares the stored
        // description with the locked form, including that separator.
        const ticket = this.selectedTicket;
        if (this.editSaved && this._claimKey === id && ticket.revision === state.sourceRevision &&
            ticket.edit_revision === state.revision && this.descriptionText(ticket) === submitted.description + '\n') {
          this.reconcileCleanEditor(ticket);
        }
      }
      return ok;
    },

    ticketDescriptionLoaded(ticket = this.selectedTicket) {
      // Board and SSE projections omit both fields, including for empty descriptions.
      return !ticket?.document_deferred && (typeof ticket?.description === 'string' || typeof ticket?.body === 'string');
    },

    descriptionText(ticket) {
      if (typeof ticket?.description === 'string') return ticket.description;
      return (ticket?.body || '').split(/^[^\S\n]*## Notes[^\S\n]*$/m)[0];
    },

    descriptionTail(ticket) {
      if (typeof ticket?.description_tail === 'string') return ticket.description_tail;
      var body = ticket?.body || '';
      return body.slice(this.descriptionText(ticket).length);
    },

    // The tail without its "## Notes" section: the Notes tab owns notes, so the
    // Description tab shows only the sections that follow them.
    descriptionAfterNotes(ticket) {
      const tail = this.descriptionTail(ticket);
      const notes = /^[^\S\n]*## Notes[^\S\n]*$/m.exec(tail);
      if (!notes) return tail.trim();
      const before = tail.slice(0, notes.index);
      const rest = tail.slice(notes.index + notes[0].length);
      let fence = '', offset = 0;
      for (const line of rest.split('\n')) {
        const marker = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line.trimEnd());
        if (fence) {
          if (marker && marker[1][0] === fence[0] && marker[1].length >= fence.length && !marker[2]) fence = '';
        } else if (marker) {
          fence = marker[1];
        } else if (/^#{1,2} /.test(line)) {
          return (before + rest.slice(offset)).trim();
        }
        offset += line.length + 1;
      }
      return before.trim();
    },

    descriptionHasNotes(ticket) {
      return /^[^\S\n]*## Notes[^\S\n]*$/m.test(this.descriptionTail(ticket));
    },

    _sameEditorDraft(a, b) {
      var keys = new Set([...Object.keys(a), ...Object.keys(b)]);
      return [...keys].every(key => a[key] === b[key]);
    },

    _loadEditorDraft(ticket, snapshot) {
      var key = this.ticketKey(ticket);
      var state = this._editorSaves[key];
      if (!state || (!state.pending && !state.failed && this._sameEditorDraft(state.draft, state.ack))) {
        state = this._editorSaves[key] = {
          revision: ticket.edit_revision, sourceRevision: ticket.revision,
          ack: { ...snapshot }, draft: { ...snapshot }, target: { ...snapshot }, sequence: 0,
          pending: 0, failed: false, ackSequence: this._editorAckVersion(key), tail: Promise.resolve(true),
        };
      }
      return state;
    },

    _editorAckVersion(id) {
      return Math.max(this._editorAckVersions[id] || 0, this._editorSaves[id]?.ackSequence || 0);
    },

    _releaseEditorBody() {
      this.editorComposing = false;
      this.editorReview = null;
      this.editForm = { body: '', pipeline: '', path: '', agent: '' };
      this._bodyLead = '';
      this._blockOffsetsSrc = null;
      this._blockOffsetsFor = null;
      this._editorTicketKey = null;
    },

    _retireEditorState(id) {
      var state = this._editorSaves[id];
      if (!state || retirements.has(state)) return;
      retirements.set(state, null);
      var tail = state.tail;
      // Save callers can append work in their promise continuations.
      Promise.resolve(tail).then(() => {
        if (this._appDestroyed) { retirements.delete(state); return; }
        retirements.set(state, setTimeout(() => {
          retirements.delete(state);
          if (this._editorSaves[id] !== state) return;
          if (tail !== state.tail) { this._retireEditorState(id); return; }
          if (this.ticketKey(this.selectedTicket) === id || this.ticketKey(this.selectedEpic) === id ||
              this._claimKey === id || state.pending || state.failed || !this._sameEditorDraft(state.draft, state.ack)) return;
          this._editorAckVersions[id] = this._editorAckVersion(id);
          delete this._editorSaves[id];
        }, 0));
      });
    },

    _destroyEditorRetirements() {
      retirements.forEach(timer => { if (timer !== null) clearTimeout(timer); });
      retirements.clear();
    },

    async _waitEditorSaves(id) {
      // A completion may enqueue another submission before its caller closes.
      var tail;
      do {
        tail = this._editorSaves[id]?.tail;
        if (tail) await tail;
      } while (tail !== this._editorSaves[id]?.tail);
    },

    _validEditorTicket(id, full) {
      return this.ticketResponseMatches(id, full) && this.ticketDescriptionLoaded(full) &&
        typeof full.edit_revision === 'string' && !!full.edit_revision.trim();
    },

    _applyEditorTicket(id, full, update = this._selectedTicketUpdateSeq, epicUpdate = this._epicUpdateSeq) {
      if (this.ticketKey(this.selectedTicket) === id && update === this._selectedTicketUpdateSeq) {
        this._noteReconcileTicket?.(full);
        const previousOwner = this.changesOwner(this.selectedTicket);
        this.selectedTicket = full;
        this.reconcileChanges(previousOwner);
      }
      if (this.selectedEpic?.id === id && epicUpdate === this._epicUpdateSeq) {
        this.selectedEpic = this._epicDetail = full;
      }
      const entries = this.isSecondary(full) ? this.secondaryTickets : this.tickets;
      const idx = entries.findIndex(t => this.ticketKey(t) === id);
      if (idx >= 0 && update === this._selectedTicketUpdateSeq && epicUpdate === this._epicUpdateSeq) {
        this._touchTicket(full);
        entries[idx] = this.boardEntry(full);
        this.recomputeBoard();
      }
    },

    _queueEditorSave(id, draft, generation) {
      var state = this._editorSaves[id];
      if (!state) return Promise.resolve(false);
      state.draft = { ...draft };
      if (state.blockReason) return Promise.resolve(false);
      if (!state.failed && this._sameEditorDraft(state.draft, state.target)) return state.tail;
      var submitted = { ...state.draft };
      const owner = this.ticketIdentity(id);
      // A reconnect while an earlier save finishes must not submit an offline draft.
      const blocked = this.isServer(owner) && !this.editorCanEdit(this.selectedTicket);
      var sequence = ++state.sequence;
      state.pending++;
      state.target = submitted;
      var save = async () => {
        var body = {};
        Object.keys(submitted).forEach(key => {
          if (submitted[key] !== state.ack[key]) body[key] = submitted[key];
        });
        let failure = 'Could not confirm the save. Check the current version before saving again.';
        let invalid = false;
        try {
          if (state.blockReason) return false;
          if (Object.keys(body).length) {
            if (typeof state.revision !== 'string' || !state.revision.trim()) {
              failure = 'The editor has no version to check. Review the current version before saving.';
              throw new Error(failure);
            }
            if (this.isServer(owner)) {
              const current = this.sameTicket(owner, this.selectedTicket) ? this.selectedTicket : this.sourceTicketById(owner.id, owner);
              if (blocked || this.serverOffline(owner) || (current && !this.editorCanEdit(current))) {
                failure = `Cannot save on ${this.sourceName(owner)}. Check the current version before saving again.`;
                throw new Error(failure);
              }
            }
            var update = this._selectedTicketUpdateSeq;
            var epicUpdate = this._epicUpdateSeq;
            var res = await fetch(this.ticketURL(id, '/edit', 'PUT'), {
              method: 'PUT', headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ ...body, expected_edit_revision: state.revision }),
            });
            this.checkTicketWriteAuth?.(res);
            if (!res.ok) {
              if (res.status === 409) failure = 'The ticket changed elsewhere. Your draft was not saved.';
              else {
                invalid = res.status === 400;
                const problem = await res.json().catch(() => null);
                if (res.status >= 400 && res.status < 500) failure = problem?.error || 'The server refused the edit.';
                else if (problem?.error) failure += ' ' + problem.error;
              }
              throw new Error(failure);
            }
            var full = await res.json();
            if (!this._validEditorTicket(id, full)) throw new Error(failure);
            // A later GET can include another writer's changes. Only the PUT
            // tells the next queued edit which version this draft produced.
            const saved = full;
            while (generation === this._editorGeneration &&
                ((this.ticketKey(this.selectedTicket) === id && update !== this._selectedTicketUpdateSeq) ||
                 (this.selectedEpic?.id === id && epicUpdate !== this._epicUpdateSeq))) {
              update = this._selectedTicketUpdateSeq;
              epicUpdate = this._epicUpdateSeq;
              full = await this.ticketRead(signal => this.readExactTicket(id, signal, 'Failed to refresh saved ticket'));
            }
            if (generation === this._editorGeneration) {
              this._applyEditorTicket(id, full, update, epicUpdate);
            }
            state.revision = saved.edit_revision;
            state.sourceRevision = saved.revision;
          }
          state.ack = submitted;
          state.failed = false;
          state.ackSequence = this._editorAckVersions[id] = this._editorAckVersion(id) + 1;
          return true;
        } catch {
          state.failed = true;
          // A validation error allows a correction against the same version.
          // All other failures require a new read and explicit review.
          if (!invalid) state.blockReason = failure;
          state.attempted = Object.keys(body);
          state.draft = { ...state.draft, ...this._liveEditorDraft(id) };
          if (this.ticketKey(this.selectedTicket || this.selectedEpic) === id) this.error = failure;
          return false;
        } finally {
          state.pending--;
          if (state.sequence === sequence) state.target = { ...state.ack };
        }
      };
      state.tail = state.tail.then(save);
      this._retireEditorState(id);
      return state.tail;
    },

    debounceSaveEdit() {
      this.editSaved = false;
      if (this._editDebounce) clearTimeout(this._editDebounce);
      if (this.editorComposing) return;
      this._editDebounce = setTimeout(() => this.flushEditSave(), 800);
    },

    // Cancel the pending debounce and save now. saveEdit reads selectedTicket
    // and editForm before its first await, so a caller may clear editor state
    // as soon as this returns without dropping the in-flight request.
    flushEditSave() {
      if (this._editDebounce) {
        clearTimeout(this._editDebounce);
        this._editDebounce = null;
      }
      return this.saveEdit();
    },

    // Enter body edit mode with the clicked block left where it is on screen.
    beginBodyEdit(event) {
      if (this.editorClaimLocked()) return;
      var anchor = this._blockAnchor(event.target);
      this.editingBody = true;
      // Alpine runs x-init before x-model, so the textarea carries no value
      // until the flush that $nextTick waits for.
      this.$nextTick(() => this._anchorEditor(anchor));
    },

    // Leave body edit mode with the block holding the caret left where it is.
    exitBodyEdit() {
      var anchor = this._caretAnchor(this.$refs.bodyEditor);
      this.flushEditSave();
      this.editingBody = false;
      this.$nextTick(() => this._anchorPreview(anchor));
    },

    // A blur while the window still has focus is a click elsewhere in the page:
    // save and collapse to the preview. Losing the window is an application
    // switch, so save but stay in edit mode and resume in place on return.
    blurBodyEdit() {
      if (!document.hasFocus()) {
        this.flushEditSave();
        return;
      }
      this.exitBodyEdit();
    },

    // Where the clicked rendered block sits, and which source offset produced
    // it. A click on the wrapper rather than on a block, or a body whose token
    // stream does not line up with the rendered elements, leaves offset null
    // and takes the ratio-preserving fallback.
    _blockAnchor(target) {
      var prose = this.$refs.bodyPreview;
      var scroller = this.closestScroller(prose || target);
      if (!scroller) return null;
      var anchor = { scroller: scroller, top: scroller.scrollTop, height: scroller.scrollHeight, offset: null, y: 0 };
      var offsets = this.bodyBlockOffsets(this.editForm.body);
      if (!prose || !offsets || offsets.length !== prose.children.length) return anchor;
      var block = target;
      while (block && block.parentElement !== prose) block = block.parentElement;
      var idx = block ? Array.prototype.indexOf.call(prose.children, block) : -1;
      if (idx < 0) return anchor;
      anchor.offset = offsets[idx];
      anchor.y = this.topWithin(block, scroller) - scroller.scrollTop;
      return anchor;
    },

    // Where the block holding the caret sits inside the textarea. count is the
    // number of source blocks, which the preview checks against its own child
    // count before trusting index.
    _caretAnchor(el) {
      var scroller = el && this.closestScroller(el);
      if (!scroller) return null;
      var anchor = { scroller: scroller, top: scroller.scrollTop, height: scroller.scrollHeight, index: -1, count: 0, y: 0 };
      var offsets = this.bodyBlockOffsets(this.editForm.body);
      if (!offsets || !offsets.length) return anchor;
      var caret = el.selectionStart || 0;
      var idx = 0;
      for (var i = 0; i < offsets.length && offsets[i] <= caret; i++) idx = i;
      anchor.index = idx;
      anchor.count = offsets.length;
      // topWithin adds the panel's scroll position and this subtracts it again,
      // so the two must be the same number: anchor.top, not a fresh read taken
      // after the measurement.
      anchor.y = this.topWithin(el, scroller) + this.caretLineTop(el, offsets[idx], scroller) - anchor.top;
      return anchor;
    },

    _anchorEditor(anchor) {
      var el = this.$refs.bodyEditor;
      if (!el) return;
      this.autoGrowBody(el);
      var offset = 0;
      if (anchor && anchor.offset === null) {
        this._restoreScrollRatio(anchor);
      } else if (anchor) {
        offset = anchor.offset;
        this._scrollTo(anchor.scroller, this.topWithin(el, anchor.scroller) + this.caretLineTop(el, offset, anchor.scroller) - anchor.y);
      }
      // caretLineTop assigns .value, which resets the selection and clears the
      // native undo stack, so the caret goes in last.
      el.focus({ preventScroll: true });
      el.setSelectionRange(offset, offset);
    },

    _anchorPreview(anchor) {
      if (!anchor) return;
      var prose = this.$refs.bodyPreview;
      // One offset per rendered child, or the indexes name the wrong elements:
      // sanitizing drops an HTML comment that the lexer counted as a block, and
      // every block after it shifts by one.
      var trusted = !!prose && anchor.count === prose.children.length;
      var block = trusted && anchor.index >= 0 ? prose.children[anchor.index] : null;
      if (!block) {
        this._restoreScrollRatio(anchor);
        return;
      }
      this._scrollTo(anchor.scroller, this.topWithin(block, anchor.scroller) - anchor.y);
    },

    // Fallback for every case with no exact anchor: hold the same fraction of
    // the document rather than letting the swap clamp the reader to the top.
    _restoreScrollRatio(anchor) {
      var height = anchor.scroller.scrollHeight;
      this._scrollTo(anchor.scroller, anchor.height ? anchor.top * height / anchor.height : anchor.top);
    },

    // Clamp here rather than leaving it to the browser. The textarea is shorter
    // than the rendered preview, so an entry target for a block near the end
    // lands past the maximum.
    _scrollTo(scroller, top) {
      scroller.scrollTop = Math.max(0, Math.min(top, scroller.scrollHeight - scroller.clientHeight));
    },

    isStageClickable(stage, ticket) {
      if (!ticket) return false;
      if ((ticket.history || []).some(function (run) { return run.stage === stage; })) return true;
      if (!ticket.stages || ticket.stages.length === 0) return false;
      if (ticket.status === 'todo' || ticket.status === 'open') return false;
      if (ticket.status === 'done') return true;
      var stageIdx = ticket.stages.indexOf(stage);
      var currentIdx = ticket.stages.indexOf(ticket.stage);
      if (currentIdx < 0) return false;
      return stageIdx >= 0 && stageIdx < currentIdx;
    },

    clickStage(stage) {
      if (!this.selectedTicket || !this.activityTicketKey()) return;
      if (stage === this.selectedTicket.stage && this.executionActive(this.selectedTicket)) {
        if (!this.hasLiveTerminal(this.selectedTicket)) return this.mobileSwitchTab('terminal');
        this._invalidateStageLogs();
        this._invalidateRawLog();
        this.logViewContent = null;
        this.logViewStage = null;
        this.detailTab = 'terminal';
        this.openTerminal();
        return;
      }
      if (!this.isStageClickable(stage, this.selectedTicket)) return;
      this.detailTab = 'logs';
      this.closeTerminal();
      this.fetchStageLogs(this.ticketKey(this.selectedTicket), stage);
    },

    // Active agents and reviews own the stage until they stop. A queued ticket
    // stays queued after a stage edit; selecting a stage does not retry it.
    canSetStage(ticket = this.selectedTicket) {
      const status = ticket?.status;
      if (ticket?.graph_definition || ticket?.graph_execution) return false;
      if (!this.ticketCanControl(ticket) || this.executionActive(ticket) || !status || ticket.kind === 'epic') return false;
      if (!this.isSecondary(ticket) && this.plannotatorInFlight?.[ticket.id]) return false;
      return ['open', 'todo', 'paused', 'human_review', 'done', 'cancelled']
        .concat(this.ownerConfig(ticket)?.custom_statuses || [])
        .includes(status);
    },

    canSkipStage(ticket = this.selectedTicket) {
      if (this.isServer(ticket) && ticket.status === 'human_review' && ticket.stage === ticket.stages?.at(-1)) return false;
      return !!(ticket?.kontora && !ticket.graph_definition && !ticket.graph_execution && ticket.stage && ticket.stages?.length && this.canSetStage(ticket));
    },

    // A ticket that gained a pipeline through the detail form has no stage yet.
    // The first stage is where a run would start, so show that, but leave the
    // file alone until the user picks a value.
    displayStage() {
      return this.selectedTicket?.stage || this.selectedTicket?.stages?.[0] || '';
    },

    setStage(stage) {
      const key = this.ticketKey(this.selectedTicket);
      if (!key || !stage) return Promise.resolve({ outcome: 'refused' });
      return this.dispatchLifecycle(key, 'set-stage:' + stage);
    },

    _stageLogSeq: 0,

    _invalidateStageLogs() {
      ++this._stageLogSeq;
      this.logViewLoading = false;
    },

    async fetchStageLogs(key, stage) {
      const ticket = this.selectedTicket;
      if (!this.sameTicket(ticket, key) || this.isFolder(ticket) || this.serverOffline(ticket) ||
          this.currentView !== 'board' || this._appDestroyed || this.needsAuth) return;
      const sequence = ++this._stageLogSeq;
      this._invalidateRawLog();
      const epoch = this._rawLogEpoch;
      const detail = this._ticketDetailSeq;
      const mine = () => sequence === this._stageLogSeq && epoch === this._rawLogEpoch &&
        detail === this._ticketDetailSeq && this.logViewStage === stage && !this._appDestroyed &&
        this.currentView === 'board' && !this.needsAuth && !this.serverOffline(this.selectedTicket) && this.sameTicket(this.selectedTicket, key);
      this.logViewStage = stage;
      this.logViewLoading = true;
      this.logViewContent = null;
      try {
        var url = this.ticketURL(ticket, '/logs');
        if (stage) url += '?stage=' + encodeURIComponent(stage);
        var res = await fetch(url);
        if (!res.ok) {
          var errData = await res.json().catch(function() { return {}; });
          if (!mine()) return;
          this.error = errData.error || 'Failed to load stage logs';
          this.logViewContent = null;
          this.logViewLoading = false;
          return;
        }
        var data = await res.json();
        if (!mine()) return;
        this.logViewContent = data.content || '';
      } catch (e) {
        if (!mine()) return;
        this.error = 'Failed to load stage logs';
        this.logViewContent = null;
      }
      if (mine()) this.logViewLoading = false;
    },

    // Classes for one stepper pill in the stages row. Completed stages get the
    // green tint treatment, the active stage a solid status-colored pill with
    // dark text, queued stages stay dimmed.
    stageStyle(stage, ticket) {
      if (!ticket || ticket.graph_definition || ticket.graph_execution || !ticket.stages) return 'text-surface-600 border-surface-700/60';
      var stageIdx = ticket.stages.indexOf(stage);
      var currentIdx = ticket.stages.indexOf(ticket.stage);
      var doneCls = 'text-st-done bg-st-done/[0.08] border-st-done/[0.24]';
      if (ticket.status === 'done') return doneCls;
      if (stage === ticket.stage) {
        if (ticket.status === 'paused') return 'text-st-paused bg-st-paused/[0.12] border-st-paused/[0.3]';
        if (this.executionActive(ticket)) return 'stage-active-progress';
        if (ticket.status === 'human_review') return 'stage-active-review';
        return 'text-tx-2 bg-surface-800 border-edge-input';
      }
      if (currentIdx >= 0 && stageIdx >= 0 && stageIdx < currentIdx) return doneCls;
      return 'text-surface-600 border-surface-700/60 opacity-70';
    },

    // Whether a stage is behind the current one (renders with a ✓ prefix).
    isStageDone(stage, ticket) {
      if (!ticket || ticket.graph_definition || ticket.graph_execution || !ticket.stages) return false;
      if (ticket.status === 'done') return true;
      var si = ticket.stages.indexOf(stage);
      var ci = ticket.stages.indexOf(ticket.stage);
      return ci >= 0 && si >= 0 && si < ci;
    },

    statusLabel(status) {
      return status === 'todo' ? 'queued' : (status || '').replace(/_/g, ' ');
    },

    detailStatusLabel(status) {
      const label = this.statusLabel(status);
      return label.charAt(0).toUpperCase() + label.slice(1);
    },

    detailStatusBlocked(ticket) {
      return !ticket || this.serverOffline(ticket) || this.lifecycleBusy(ticket) || this.editorClaimLocked() || this.lifecycleNeedsReconciliation(ticket);
    },

    detailStatusMenu() {
      let placement;
      let owner;
      let status;
      const itemsIn = el => [...el.querySelectorAll('[role="menuitemradio"]')];
      return {
        statusMenuOpen: false,
        statusMenuItems: [],
        openStatusMenu(last = false) {
          const ticket = this.selectedTicket;
          if (this.detailStatusBlocked(ticket)) return;
          const commands = this.lifecycleDestinations(ticket);
          if (!commands.length) return;
          owner = this.ticketKey(ticket);
          status = ticket.status;
          const items = new Map(commands.map(command => [command.status, command]));
          items.set(status, { status, statusLabel: this.detailStatusLabel(status) });
          const custom = [...items.keys()].filter(key => !DETAIL_STATUS_ORDER.includes(key));
          this.statusMenuItems = DETAIL_STATUS_ORDER.concat(custom).filter(key => items.has(key)).map(key => ({
            ...items.get(key), current: key === status, firstCustom: key === custom[0],
          }));
          this.detailMenuOpen = false;
          this.closeRunConfirm(false);
          this.statusMenuOpen = true;
          this.$nextTick(() => {
            if (!this.statusMenuOpen || !this.$refs.statusPanel) return;
            const { statusTrigger, statusPanel } = this.$refs;
            placement = ownCardMenuPlacement(statusTrigger.parentElement, statusTrigger, statusPanel);
            const items = itemsIn(statusPanel);
            (last ? items.at(-1) : items[0])?.focus();
          });
        },
        closeStatusMenu(restore = false) {
          if (!this.statusMenuOpen) return;
          this.statusMenuOpen = false;
          placement?.dispose();
          placement = null;
          if (restore) this.$refs.statusTrigger?.focus();
        },
        syncStatusMenu(key, current, blocked) {
          if (key !== owner || current !== status || blocked) this.closeStatusMenu();
        },
        chooseStatus(item) {
          this.closeStatusMenu(true);
          const ticket = this.selectedTicket;
          if (owner === this.ticketKey(ticket) && !item.current && !this.detailStatusBlocked(ticket)) this.dispatchLifecycle(owner, item);
        },
        statusMenuKey(event) {
          if (!this.statusMenuOpen) return;
          if (event.key === 'Escape') {
            event.stopPropagation();
            this.closeStatusMenu(true);
          } else if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
            event.preventDefault();
            event.stopPropagation();
            const items = itemsIn(this.$refs.statusPanel);
            const index = items.indexOf(document.activeElement);
            const next = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1
              : (index + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
            items[next]?.focus();
          }
        },
        destroy() { placement?.dispose(); },
      };
    },

    // Duration between two timestamps, for history rows ("38m", "1h 4m", "45s").
    formatElapsed(start, end) {
      if (!start || !end) return '';
      var secs = Math.floor((new Date(end) - new Date(start)) / 1000);
      if (isNaN(secs) || secs < 0) return '';
      if (secs < 60) return secs + 's';
      var mins = Math.floor(secs / 60);
      if (mins < 60) return mins + 'm';
      return Math.floor(mins / 60) + 'h ' + (mins % 60) + 'm';
    },

    // Follow (autoscroll) toggle for the log pane. The live terminal already
    // sticks to the bottom while it is at the bottom; enabling re-pins it.
    logFollow: true,
    toggleLogFollow() {
      this.logFollow = !this.logFollow;
      if (this.logFollow) this.scrollLogToEnd();
    },
    scrollLogToEnd() {
      if (this.outputTab() === 'session' && this.terminalOpen && termState.term) {
        try { termState.term.scrollToBottom(); } catch (e) {}
        return;
      }
      var el = document.getElementById(this.outputContainerID('activity')) || document.getElementById('stage-log-pre');
      if (el) el.scrollTop = el.scrollHeight;
    },

    _rawLogEpoch: 0,
    _rawLogRequest: 0,
    rawLogError: '',
    rawLogCanExportLatest: false,

    // Polling must not cancel a pending raw-log request.
    _invalidateRawLog() {
      closeRawLogPopup();
      this._rawLogEpoch++;
      this.rawLogError = '';
      this.rawLogCanExportLatest = false;
    },

    async openRawLog(latest = false) {
      const key = this.activityTicketKey();
      if (!key) return;
      const generation = this._rawLogEpoch;
      const stage = this.activityStage;
      const run = this.activityRun;
      if (!stage || (latest && !this.rawLogCanExportLatest)) return;
      const request = ++this._rawLogRequest;
      closeRawLogPopup();
      if (!latest) this.rawLogCanExportLatest = false;
      let unavailable = !latest && this.importedRun(stage, run);
      let popup = null;
      if (!unavailable) {
        try {
          // Reserve the tab while the click still permits popups.
          popup = window.open('about:blank', '_blank');
          if (popup) popup.opener = null;
        } catch (e) {}
        if (!popup) {
          this.rawLogError = "Couldn't open the raw log. Allow popups and try again.";
          return;
        }
      }
      rawLogPopup = popup;
      let exported = false;
      try {
        let content;
        if (!unavailable) {
          try {
            const url = this.ticketURL(key, '/logs') + '?stage=' + encodeURIComponent(stage) +
              (latest ? '&stage_only=true' : '&run=' + run);
            const res = await fetch(url);
            unavailable = res.status === 404;
            if (res.ok) content = (await res.json())?.content;
          } catch (e) {}
        }
        if (this._appDestroyed || generation !== this._rawLogEpoch || request !== this._rawLogRequest ||
            key !== this.activityTicketKey() || stage !== this.activityStage || run !== this.activityRun) return;
        if (!latest && this.importedRun(stage, run)) unavailable = true;
        if (unavailable) {
          this.rawLogError = latest ? 'Latest stage output is unavailable.' : 'Exact output is unavailable for the selected run.';
          this.rawLogCanExportLatest = true;
        } else if (typeof content !== 'string') {
          this.rawLogError = latest ? "Couldn't load the latest stage log. Try exporting it again." :
            "Couldn't load the selected run's raw log. Try Raw again.";
        } else if (popup.closed) {
          this.rawLogError = 'The raw log tab was closed. Try exporting it again.';
        } else {
          const blob = new Blob([content], { type: 'text/plain' });
          popup.location.replace(URL.createObjectURL(blob));
          exported = true;
          this.rawLogError = latest ? 'Exact output is unavailable for the selected run.' : '';
        }
      } finally {
        if (rawLogPopup === popup) rawLogPopup = null;
        if (!exported && popup && !popup.closed) popup.close();
      }
    },

    // ─── Imperative board card rendering ───
    // The desktop card list is built as HTML strings and injected with innerHTML
    // instead of an Alpine x-for, so a board with hundreds of tickets carries no
    // per-card reactive effects. One delegated handler (_bindBoardEvents) drives
    // all card interactions; selection and the open menu are class toggles.

    // Repaint the layer under the editor's transparent text. The typed
    // character only becomes visible when this runs, so it cannot be deferred
    // past the frame that draws it; one frame's worth of coalescing collapses
    // repeated effect runs into a single pass over the body, which costs 1.6ms
    // at 50KB. On a highlighter failure the text still has to be readable, so
    // fall back to the plain source rather than leaving the layer empty.
    setEditorHighlight(el, src) {
      var text = src || '';
      if (el._hlSrc === text) return;
      el._hlSrc = text;
      if (el._hlFrame) return;
      el._hlFrame = requestAnimationFrame(function () {
        el._hlFrame = 0;
        try {
          el.innerHTML = highlightMarkdown(el._hlSrc);
        } catch (e) {
          el.textContent = el._hlSrc;
        }
      });
    },

    // Height from content, so the panel stays the only scroller while editing.
    // Collapsing the box to its 'auto' floor shrinks the panel's content and
    // the browser clamps the panel's scrollTop to fit; growing the box back
    // does not undo the clamp. This runs on every keystroke, so without the
    // restore a single character sends the reader to the top of the ticket.
    autoGrowBody(el) {
      if (!el) return;
      var scroller = this.closestScroller(el);
      var savedScroll = scroller ? scroller.scrollTop : 0;
      el.style.height = 'auto';
      el.style.height = el.scrollHeight + 'px';
      if (scroller) scroller.scrollTop = savedScroll;
    },

    // The element that actually scrolls the ticket body. A stacked panel turns
    // an extra ancestor into a scroller, so resolve it from the node rather
    // than hardcoding one container. Do not also require that the ancestor
    // overflows: during the preview/editor swap it transiently does not, and
    // the walk would run past it to <body>.
    closestScroller(el) {
      for (var n = el && el.parentElement; n; n = n.parentElement) {
        var oy = window.getComputedStyle(n).overflowY;
        if (oy === 'auto' || oy === 'scroll') return n;
      }
      return null;
    },

    // Distance from the scroller's scrollable origin to el's top. Anchor and
    // target go through this one helper so border and padding cancel out.
    topWithin(el, scroller) {
      return el.getBoundingClientRect().top
        - scroller.getBoundingClientRect().top
        - scroller.clientTop
        + scroller.scrollTop;
    },

    // Source offset of each top-level rendered block, or null when the source
    // and the token stream cannot be lined up.
    //
    // Marked emits spaces and link-reference definitions as tokens but renders
    // neither. Count their source length without adding a block offset. Match
    // at the cursor so repeated text cannot hide a gap in the token stream.
    //
    // The caller must still check the number of rendered children. For example,
    // DOMPurify drops HTML comments after Marked has counted them as blocks.
    bodyBlockOffsets(md) {
      var src = (md || '').replace(/\r\n|\r/g, '\n');
      if (this._blockOffsetsSrc === src) return this._blockOffsetsFor;
      var offsets = [];
      try {
        var cursor = 0;
        for (const { type, raw } of marked.lexer(src)) {
          if (!raw || !src.startsWith(raw, cursor)) { offsets = null; break; }
          if (type !== 'space' && type !== 'def') offsets.push(cursor);
          cursor += raw.length;
        }
        if (cursor !== src.length) offsets = null;
      } catch (e) {
        offsets = null;
      }
      this._blockOffsetsSrc = src;
      this._blockOffsetsFor = offsets;
      return offsets;
    },

    // Y of the line holding source offset off, measured from the textarea's
    // border-box top. Callers that already resolved the panel pass it in, so
    // the measurement and the anchor arithmetic use the same node.
    caretLineTop(el, off, scroller) {
      var cs = window.getComputedStyle(el);
      var padTop = parseFloat(cs.paddingTop) || 0;
      var padBottom = parseFloat(cs.paddingBottom) || 0;
      var full = el.value;
      var savedHeight = el.style.height;
      var savedMinHeight = el.style.minHeight;
      // The textarea is what makes the panel scrollable, so zeroing its height
      // for the measurement shrinks the panel's content and the browser clamps
      // the panel's scrollTop to fit. Restoring the height grows the content
      // back but leaves the scroll position clamped.
      if (scroller === undefined) scroller = this.closestScroller(el);
      var savedScroll = scroller ? scroller.scrollTop : 0;
      // scrollHeight is max(contentHeight, clientHeight) and auto-grow has
      // already set the box to the full content height, so without zeroing it
      // every prefix measures the same number. The min-height floor has to go
      // with the height: it holds the box at 100px, which is taller than the
      // first few lines, so every short prefix measures the floor and the line
      // height comes out as the floor instead of one line. The sentinel
      // character matters because block offsets are line starts: the prefix
      // ends in "\n" and engines disagree on whether that trailing empty line
      // counts.
      el.style.height = '0px';
      el.style.minHeight = '0px';
      var measure = function (text) { el.value = text; return el.scrollHeight; };
      // getComputedStyle returns "normal" for an unset line-height, so derive
      // it from a single rendered line instead.
      var lineHeight = measure('x') - padTop - padBottom;
      var height = measure(full.slice(0, off) + 'x');
      el.value = full;
      el.style.height = savedHeight;
      el.style.minHeight = savedMinHeight;
      if (scroller) scroller.scrollTop = savedScroll;
      // scrollHeight includes both paddings and excludes the border.
      return (parseFloat(cs.borderTopWidth) || 0) + height - padBottom - lineHeight;
    },

    setLogHTML(el, content) {
      if (el._logContent === content) return;
      el._logContent = content;
      el.innerHTML = this.renderLogHTML(content);
    },

    // Lexical colorizer for the stage-log pane: "> tool …" lines get an accent
    // marker and a highlighted tool name, "└ …" result lines and "[banner]"
    // lines dim. Every character passes through _escapeHtml; no parsing of
    // agent-specific formats beyond these three line shapes.
    renderLogHTML(content) {
      var esc = (s) => this._escapeHtml(s);
      return (content || '').split('\n').map(function (line) {
        if (/^>\s/.test(line)) {
          var rest = line.slice(2);
          var sp = rest.indexOf(' ');
          var tool = sp < 0 ? rest : rest.slice(0, sp);
          var tail = sp < 0 ? '' : rest.slice(sp);
          return '<span class="log-marker">&gt;</span> <span class="log-tool">' + esc(tool) + '</span>' + esc(tail);
        }
        if (/^\s*└/.test(line)) return '<span class="log-dim">' + esc(line) + '</span>';
        if (/^\[.*\]\s*$/.test(line)) return '<span class="log-banner">' + esc(line) + '</span>';
        return esc(line);
      }).join('\n');
    },
  };
}
