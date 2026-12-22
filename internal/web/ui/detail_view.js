import { blockingInteraction, canReturnInteractionFocus, focusAvailable, mobileDetailCovered, syncInteractionCoverage } from './dialogs.js';

const mobileDetailSelector = '.mobile-detail, .mobile-epic';

export function kontoraDetailView() {
  const views = new Map();
  const noteScrolls = new WeakMap();
  let returnFocus = null;
  let scrollSequence = 0;
  let cancelScrollRestore = null;

  return {
    _notesDetailSeq: null,
    _descriptionDetailSeq: null,

    ticketOpeningView(ticket) {
      if (this.isSecondary(ticket) || ticket.kind === 'epic') return;
      const key = this.ticketKey(ticket);
      const mode = views.get(key)?.mode;
      return this.isMobile || mode === 'ticket' || mode === 'notes' || this._editorSaves[key] || this._noteHasTail?.(key)
        ? 'compact' : 'overview';
    },

    recheckOnShortReturn() {
      if (this.currentView !== 'board') return false;
      const ticket = this.selectedTicket || this.selectedEpic;
      if (!ticket) return this.reviewQueueOpen || (this.isMobile && this.mobileColumnKey === 'human_review');
      return this.editing || this.epicEditingBrief || this.editorCanEdit(ticket) || ticket.status === 'human_review';
    },

    notesMounted() {
      return this._notesDetailSeq === this._ticketDetailSeq && this.ticketDocumentReady();
    },

    descriptionMounted() {
      return this._descriptionDetailSeq === this._ticketDetailSeq && this.ticketDocumentReady();
    },

    _activateTicketPane(tab, { edit = true } = {}) {
      if (!this.selectedTicket) return;
      if (tab === 'notes') this._notesDetailSeq = this._ticketDetailSeq;
      else if (tab === 'ticket') this._descriptionDetailSeq = this._ticketDetailSeq;
      else if (tab !== 'run-settings') return;
      if (this.detailLoading) return;
      if (edit && !this.editing && (tab === 'run-settings' || (tab === 'ticket' && this.editorCanEdit()))) return this.startEditing();
      if (!this.ticketDocumentReady()) return this.ensureTicketDocument();
    },

    detailMode(mobile = this.isMobile) {
      return mobile ? this.detailTab : this.activeTab === 'session' ? 'terminal' : this.activeTab;
    },

    supportedDetailMode(mode, ticket = this.selectedTicket, mobile = this.isMobile) {
      if (mode === 'summary') return !mobile && this.showSummaryTab() ? mode : 'ticket';
      if (mode?.startsWith('plugin:')) return this.pluginTabAvailable?.(mode) ? mode : 'ticket';
      if (mode === 'workflow') return !mobile && this.showWorkflowGraph(ticket) ? mode : 'ticket';
      if (mode === 'artifacts') return this.artifactGroups(ticket).length ? mode : 'ticket';
      if (this.isFolder(ticket) || this.serverOffline(ticket)) {
        if (!mobile && !['ticket', 'notes'].includes(mode)) return 'ticket';
        if (['terminal', 'logs'].includes(mode)) return 'activity';
      }
      if (mode === 'terminal' && !this.hasLiveTerminal(ticket)) mode = this.mobileHasRun(ticket) ? 'activity' : 'ticket';
      if (['activity', 'logs'].includes(mode) && !this.isFolder(ticket) && !this.mobileHasRun(ticket)) mode = 'ticket';
      return !mobile && mode === 'logs' ? 'activity' : mode;
    },

    detailViewRoot(mobile = this.isMobile) {
      return document.querySelector(mobile ? '.mobile-detail' : '[data-ticket-detail]');
    },

    detailViewScrollers(mobile = this.isMobile) {
      const root = this.detailViewRoot(mobile);
      if (!root) return [];
      return [...root.querySelectorAll('[data-detail-scroll], .overflow-y-auto')]
        .filter(el => el.getClientRects().length && getComputedStyle(el).visibility !== 'hidden');
    },

    rememberDetailView(mobile = this.isMobile) {
      const ticket = this.selectedTicket;
      if (!ticket || this.detailLoading) return;
      const key = this.ticketKey(ticket);
      const previous = views.get(key) || { scroll: {} };
      const mode = this.detailMode(mobile);
      if (!['ticket', 'notes'].includes(mode) || this.ticketDocumentReady()) {
        previous.scroll[mode] = new Map(this.detailViewScrollers(mobile).map((el, i) =>
          [el.dataset?.detailScroll || i, el.scrollTop]));
      }
      views.set(key, { ...previous, mode, stage: this.activityStage, run: this.activityRun,
        explicit: this._activityExplicit, hadLiveTerminal: this.hasLiveTerminal(ticket),
        logStage: this.logViewStage, follow: this.logFollow });
      if (views.size > 100) views.delete(views.keys().next().value);
    },

    detailNotesShouldFollow(el) {
      if (this.detailMode() !== 'notes' || !this.selectedTicket || this.detailLoading) return false;
      const key = this.ticketKey(this.selectedTicket);
      const revision = JSON.stringify(this.selectedTicket.notes || []);
      const previous = noteScrolls.get(el);
      noteScrolls.set(el, { key, revision });
      return previous?.key === key ? previous.revision !== revision : !views.get(key)?.scroll.notes;
    },

    hasSavedDescriptionScroll() {
      return !!views.get(this.ticketKey(this.selectedTicket))?.scroll.ticket?.get('overview');
    },

    restoreDetailScroll() {
      cancelScrollRestore?.();
      const sequence = ++scrollSequence;
      const key = this.ticketKey(this.selectedTicket);
      const mode = this.detailMode();
      const mobile = this.isMobile;
      const detailSequence = this._ticketDetailSeq;
      // A breakpoint change and Back from Assistant restore the pane directly,
      // without going through either layout's tab handler.
      if (this.currentView === 'board' && !this.detailLoading &&
          ((mode === 'ticket' && this._descriptionDetailSeq !== detailSequence) ||
           (mode === 'notes' && this._notesDetailSeq !== detailSequence) ||
           (!this.ticketDocumentReady() && !this.ticketDocumentLoading && !this.ticketDocumentError))) {
        this._activateTicketPane(mode);
      }
      const positions = views.get(key)?.scroll[mode];
      if (!positions) return;
      let stop = null;
      let finished = false;
      const finish = () => {
        finished = true;
        stop?.();
        if (cancelScrollRestore === finish) cancelScrollRestore = null;
      };
      cancelScrollRestore = finish;
      const pending = () => ['ticket', 'notes'].includes(mode) ? !this.ticketDocumentReady()
        : mode === 'activity' ? this.activityLoading
        : mode === 'diff' ? this.ticketChangesLoading : mode === 'logs' ? this.logViewLoading : false;
      const restore = () => this.$nextTick(() => requestAnimationFrame(() => {
        if (finished) return;
        if (sequence !== scrollSequence || this._appDestroyed || this.currentView !== 'board' ||
            this.ticketKey(this.selectedTicket) !== key || this.detailMode() !== mode ||
            this.isMobile !== mobile || this._ticketDetailSeq !== detailSequence) {
          finish();
          return;
        }
        // Loading placeholders cannot hold the saved offset. Wait for the read
        // and its Alpine render before writing scrollTop.
        if (pending()) return;
        finish();
        this.detailViewScrollers().forEach((el, i) => { el.scrollTop = positions.get(el.dataset?.detailScroll || i) ?? 0; });
      }));
      // Alpine.watch returns a disposer; $watch only cleans up when the component is destroyed.
      stop = Alpine.watch(() => JSON.stringify([
        this.ticketKey(this.selectedTicket), this.detailMode(), this.isMobile,
        this._ticketDetailSeq, this.currentView, this._appDestroyed, pending(),
      ]), restore);
      restore();
    },

    showPauseDetails() {
      if (this.isMobile) this.mobileSwitchPanel('ticket');
      else this.switchTab('summary');
      cancelScrollRestore?.();
      const pane = this.detailViewRoot()?.querySelector(this.isMobile ? '.mobile-ticket-overview' : '.summary-scroll');
      if (pane) pane.scrollTop = 0;
    },

    async restoreDetailView() {
      if (this.pauseMessage && !this.detailLoading) {
        this.showPauseDetails();
        return true;
      }
      const ticket = this.selectedTicket;
      const key = this.ticketKey(ticket);
      const saved = views.get(key);
      if (!saved || !ticket || this.detailLoading) return false;
      // Activity can be the fallback when the previous run had no terminal.
      const resumeLive = saved.mode === 'activity' && !saved.explicit && !saved.hadLiveTerminal && this.hasLiveTerminal(ticket);
      const mode = resumeLive ? 'terminal' : this.supportedDetailMode(saved.mode, ticket);
      const history = ticket.history || [];
      const sameStage = history.filter(h => h.stage === saved.stage);
      const live = this.runningRun();
      const available = !resumeLive && saved.stage !== null && (sameStage[saved.run] || (live?.stage === saved.stage && live.run === saved.run));
      if (available) {
        this.activityStage = saved.stage;
        this.activityRun = saved.run;
        this._activityExplicit = saved.explicit;
      }
      this.logFollow = saved.follow;
      const detail = this._ticketDetailSeq;
      if (this.isMobile) this.mobileSwitchTab(mode, { logStage: saved.logStage });
      else {
        this.activeTab = mode === 'terminal' ? 'session' : mode;
        if (mode === 'activity' && available && saved.explicit) this.openActivity(saved.stage, saved.run);
        else this.switchTab(this.activeTab);
      }
      if (detail !== this._ticketDetailSeq || !this.sameTicket(this.selectedTicket, ticket)) return true;
      this.restoreDetailScroll();
      this.syncDetailCoverage();
      return true;
    },

    focusMobileDetail() {
      if (this._appDestroyed || !mobileDetailCovered(this) || blockingInteraction(this)) return;
      const root = this.selectedEpic ? document.querySelector('.mobile-epic') : this.detailViewRoot();
      if (!root || root.contains(document.activeElement)) return;
      const target = [...root.querySelectorAll('button')].find(focusAvailable) || root;
      if (focusAvailable(target)) target.focus({ preventScroll: true });
    },

    syncDetailCoverage() {
      if (typeof document === 'undefined' || this._appDestroyed) return;
      const covered = mobileDetailCovered(this);
      if (covered && !returnFocus && !blockingInteraction(this)) {
        const active = document.activeElement;
        if (!active?.closest(mobileDetailSelector)) {
          returnFocus = active;
          const key = this.ticketKey(this.selectedTicket || this.selectedEpic);
          this.$nextTick(() => {
            if (this.ticketKey(this.selectedTicket || this.selectedEpic) === key) this.focusMobileDetail();
          });
        }
      } else if (!covered) {
        const target = returnFocus;
        returnFocus = null;
        if (this.restoreMobileList?.() || !target) {
          syncInteractionCoverage(this);
          return;
        }
        this.$nextTick(() => {
          if (!mobileDetailCovered(this) && canReturnInteractionFocus(this, target)) target.focus({ preventScroll: true });
        });
      }
      syncInteractionCoverage(this);
    },
  };
}
