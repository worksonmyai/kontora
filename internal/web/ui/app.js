import { TAPE_WINDOW_SIZE } from './activity.js';
import { newCreateForm } from './create.js';
import { termState } from './terminal.js';

const THEME_MODES = ['system', 'light', 'dark'];

// Component core: the state every other mixin reads, the app-wide bits
// (auth, routing, toast, theme) and the date formatting the templates call.
export function kontoraApp() {
  let configTheme;
  return {
    tickets: [],
    runningAgents: 0,
    // Cache of column key -> filtered+sorted ticket list, plus the total across
    // columns. recomputeBoard() must be called at every point that mutates
    // this.tickets or searchQuery (load, batched SSE flush, optimistic move,
    // delete, detail-panel actions, debounced search), so template reads are
    // O(1) lookups instead of re-filtering and re-sorting every column on every
    // reactive read.
    _board: Object.create(null),
    _boardTotal: 0,
    _boardColumnTotals: Object.create(null),
    _columns: null,
    _columnsSignature: '',
    // Global kontora status counts from the last recomputeBoard pass, used by
    // updateFavicon. Tallied ignoring searchQuery (the favicon reflects all
    // tickets, not the filtered view).
    // needsInput is camelCase because a status is [a-z][a-z0-9_]* and so
    // cannot collide with it.
    _statusCounts: { in_progress: 0, paused: 0, todo: 0, done: 0, needsInput: 0 },
    _boardDirty: false,
    _costDirtyKey: null,
    _chainDirtyKey: null,
    _boardRaf: null,
    _searchRaf: null,
    // Reactive clock, advanced every 30s so relative durations ("Running for
    // 12m", card age timers) re-render without waiting for an SSE event.
    now: Date.now(),
    _nowTimer: null,
    selectedTicket: null,
    terminalOpen: false,
    terminalRW: false,
    activeTab: 'session',
    loading: true,
    error: null,
    // A confirmed unauthorized response opens the sign-in dialog.
    needsAuth: false,
    tokenInput: '',
    authError: null,
    isMobile: window.innerWidth < 768 || (window.innerWidth < 1100 && !!window.matchMedia?.('(pointer: coarse)').matches),

    detailTab: 'ticket',
    sheet: null,
    createSubmitting: false,
    createForm: newCreateForm(),
    createTouched: { pipeline: false, agent: false },
    // Paste-ready request the empty-board panel shows and copies. The brief
    // itself is printed by the daemon host's binary, so the UI hands over a
    // request rather than instructions of its own, which would drift from the
    // installed version.
    agentSetupRequest: 'Run `kontora setup --agent` on the Kontora daemon host and follow its instructions.',
    initModal: false,
    initSubmitting: false,
    // The init modal's own error line. Separate from `error`, which drives the
    // global toast: the modal stays open across a failure, so it must not show
    // an unrelated earlier failure and must not lose its own to the toast's
    // 10s timer.
    initError: null,
    initForm: { ticketId: '', kind: '', status: '', tag: '', titleRest: '', pipeline: '', pipelineChoice: 'inherit', canInheritPipeline: true, epicChild: false, parentID: '', agent: '', path: '', branch: '', base_branch: '', autoBranch: '', ticketPath: '', notify: [], notifyChannels: [] },
    // Whether the init modal's status chip row is unfolded. It is a view state,
    // not a mode: the segmented control reads the status list itself, so the
    // chips can be open under any of the three answers.
    initNotifyOpen: false,
    // Project defaults for the init path. Agent provenance needs its own bit
    // because an explicit override can equal the project default.
    _initInherited: { pipeline: '', agent: '' },
    _initContextSeq: 0,
    _initOpening: false,
    _initAgentFollowsProject: false,
    get actionLoading() {
      return this.lifecyclePending?.[this.ticketKey(this.selectedTicket || this.selectedEpic)] || null;
    },
    // The detail panel's schedule editor. scheduleDraft is a local wall time,
    // the value a datetime-local input holds; the API is sent the instant it
    // means. scheduleError is the editor's own line, kept out of `error` so the
    // global toast's timer cannot take it away mid-edit.
    scheduleEditing: false,
    scheduleDraft: '',
    scheduleSubmitting: false,
    scheduleError: null,
    deleteModal: false,
    detailMenuOpen: false,
    copiedId: null,
    copiedBranch: null,
    // Summary cards folded shut, keyed "stage#run". A stage can run more than
    // once, so the run is part of the key or two attempts collapse together.
    collapsedStages: {},
    copiedCmd: null,
    configCache: null,
    logViewContent: null,
    logViewStage: null,
    logViewLoading: false,
    // Structured transcript of one completed stage run: the /activity payload,
    // which stage and run it describes, and the tool rows opened by hand.
    activity: null,
    activityStage: null,
    activityRun: 0,
    activityLoading: false,
    activityError: null,
    expandedTools: {},
    // How many of the newest tape events the transcript renders. Grows one step
    // at a time through loadEarlierTapeEvents(); every activity load starts over
    // at one step.
    tapeWindow: TAPE_WINDOW_SIZE,
    // Refresh of a running stage's transcript: the pending timer, the validator
    // of the last payload, how many polls have failed in a row, and a counter
    // that tells the newest request from one already overtaken.
    _activityPoll: null,
    _activityETag: null,
    _activityFailures: 0,
    _activityLoadSeq: 0,
    noteDraft: '',
    noteSubmitting: false,
    detailLoading: false,
    // Bumped when a detail request starts or its panel closes. Ticket ids alone
    // cannot reject an old response after the same ticket is closed and reopened.
    _ticketDetailSeq: 0,
    _selectedTicketUpdateSeq: 0,
    // Derived separately from ticket SSE payloads because reading activity
    // sidecars must not hold the daemon's scheduler lock.
    ticketCost: null,
    _ticketCostSeq: 0,
    // Commits and changed files for the open ticket's branch, from the changes
    // endpoint. Null until fetched; fetched for finished tickets only.
    ticketChanges: null,
    searchQuery: '',
    needsInputOnly: false,
    needsInputCount: 0,
    globalNeedsInputCount: 0,
    // Command palette (⌘K), desktop only. paletteGroups is the rendered model,
    // rebuilt by recomputePalette() at the mutation points — open, query, scope,
    // SSE flush — the same imperative-cache shape as _board.
    paletteOpen: false,
    paletteQuery: '',
    paletteSel: 0,
    // Ticket id the palette has drilled into, or null at the root.
    paletteScope: null,
    // The kind distinguishes the project scope from the root, since neither has a ticket id.
    paletteScopeKind: 'actions',
    paletteGroups: [],
    _paletteRows: [],
    // Row id under the highlight. The selection follows the row rather than the
    // index, so an SSE re-rank does not move it under the user's finger.
    _paletteSelId: null,
    // Element that had focus when the palette opened, refocused on close.
    _paletteReturnFocus: null,
    // Last 3 opened ticket ids, most recent first.
    recentTickets: (function() {
      try {
        var v = JSON.parse(localStorage.getItem('kontora-recent-tickets'));
        return Array.isArray(v) ? v.slice(0, 3) : [];
      } catch (e) { return []; }
    })(),
    // Neutral confirmation for a palette command, unlike `error` (red, failures).
    toast: null,
    _toastTimer: null,
    // The only platform sniff in the app: the ⌘K keycap label.
    isMac: /Mac|iPhone|iPad/.test(navigator.platform || ''),
    _terminalSeq: 0,
    _terminalOpening: false,
    _eventSource: null,
    _sseReconnect: null,
    _appDestroyed: false,
    editing: false,
    editingBody: false,
    editForm: { body: '', pipeline: '', path: '', agent: '' },
    editSubmitting: false,
    editSaved: false,
    _editDebounce: null,
    // Queues and failed drafts outlive the overlay that submitted them.
    _editorSaves: Object.create(null),
    _editorAckVersions: Object.create(null),
    _editorGeneration: 0,
    _editorTicketKey: null,
    // Project defaults for the edit path. Agent provenance is separate because
    // an explicit override can equal the project default.
    _editInherited: null,
    _editAgentFollowsProject: false,
    // The newline between the closing --- and the first line of the body, which
    // the file has and the source editor must not show as an empty first line.
    // Stripped when the form is filled and put back when it is saved, so a body
    // that came without it stays without it.
    _bodyLead: '',
    _blockOffsetsSrc: null,
    _blockOffsetsFor: null,
    setStageOpen: false,
    // The rail's notify editor: whether it is open, the draft it edits, whether
    // its chip row is unfolded, and the two lines a save leaves behind.
    // notifyError is the editor's own, kept out of `error` so the global
    // toast's timer cannot take it away mid-edit.
    notifyEditing: false,
    notifyDraft: null,
    notifyChips: false,
    notifySaving: false,
    notifySaved: false,
    notifyError: null,
    chain: null,
    chainError: null,
    // Bumped per chain fetch, so a response from an older one is dropped.
    _chainSeq: 0,
    // Sub-ticket tree folded shut, and the tree expanded past CHILDREN_CAP.
    // Both are cleared when the ticket changes.
    childrenCollapsed: false,
    childrenExpanded: false,
    deleteSubmitting: false,
    uploadDragging: false,
    themePreference: document.documentElement?.dataset?.themePreference || 'system',
    lightTheme: document.documentElement?.dataset?.theme === 'light',
    themeSaving: false,
    // theme.js sets data-ui from the page URL before paint; it is never stored.
    uiBB: document.documentElement?.dataset?.ui === 'bb',
    // bb has no sidebar toggle, so its navigation stays visible without reading the standalone choice.
    sidebarHidden: document.documentElement?.dataset?.ui === 'bb' ? false
      : (function() { try { return localStorage.getItem('kontora-sidebar-hidden') !== '0'; } catch (e) { return true; } })(),
    // Columns collapsed to a vertical rail. Cancelled starts collapsed unless
    // the user has saved their own set.
    collapsedCols: (function() {
      try {
        var v = localStorage.getItem('kontora-collapsed-cols');
        if (v === null) return ['cancelled'];
        var parsed = JSON.parse(v);
        return Array.isArray(parsed) ? parsed : ['cancelled'];
      } catch (e) { return ['cancelled']; }
    })(),
    // Card display toggles (column ⋯ menu): pipeline badge row and agent meta.
    showPipelineBadges: (function() { try { return localStorage.getItem('kontora-show-badges') !== '0'; } catch (e) { return true; } })(),
    showAgentMeta: (function() { try { return localStorage.getItem('kontora-show-agent-meta') !== '0'; } catch (e) { return true; } })(),
    colMenuOpen: null,
    currentView: 'board',
    // Only the current navigation may suppress hash writes. An older route can
    // still be awaiting a fetch or save after another selection takes over.
    _applyingRoute: null,
    _navigationSeq: 0,
    // Map of ticketId → true while a plannotator subprocess is in flight for it.
    plannotatorInFlight: {},
    // Board cards are rendered imperatively (not via Alpine), so the open card
    // menu and the per-column render state are plain (non-reactive) state.
    // _rendered stores the ordered card IDs, signatures and section labels.
    // Server counts can change a label without changing any loaded card.
    // _boardInit gates renderBoard until the column DOM exists (first paint).
    // Both maps are keyed by names that come from config (column keys) or from
    // ticket data (agent names), so they carry no prototype: a column called
    // "constructor" must not read a function where a record is expected.
    _openMenuId: null,
    // First key of a pending two-key shortcut, and when it was pressed.
    _keySeq: '',
    _keySeqAt: 0,
    _rendered: Object.create(null),
    // Column keys a drag left out of sync with the board data, so the next
    // render patches them instead of skipping them as unchanged.
    _dirtyCols: Object.create(null),
    // Set while Sortable owns the card nodes. _renderHeld records that a render
    // was asked for during the drag, so onEnd can run it.
    _dragging: false,
    _renderHeld: false,
    _boardInit: false,
    // agent name -> running kontora ticket count, filled by recomputeBoard.
    _agentRunning: Object.create(null),
    // Memo behind _projectIndex(), with the projects array it was built from.
    _projectByPath: null,
    _projectIndexSrc: null,

    _builtinColumns: [
      { key: 'open', statuses: ['open'], dropStatus: 'open', label: 'Open', color: 'bg-accent', tint: 'var(--st-open)', tip: 'Scheduled drafts can move to Queued when due. Other drafts wait for Run or Queue.', emptyText: 'Create a ticket to get started',
        emptyIcon: '<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M9 15h6"/><path d="M12 18v-6"/>' },
      { key: 'in_progress', statuses: ['todo', 'in_progress', 'paused'], dropStatus: 'todo', label: 'In progress', color: 'bg-ok', tint: 'var(--st-progress)', tip: 'Queued, running or paused tickets. Queued does not guarantee automatic pickup.', emptyText: 'No active tickets',
        emptyIcon: '<path d="M12 8V4H8"/><rect width="16" height="12" x="4" y="8" rx="2"/><path d="M2 14h2"/><path d="M20 14h2"/><path d="M15 13v2"/><path d="M9 13v2"/>' },
      { key: 'human_review', statuses: ['human_review'], dropStatus: 'human_review', label: 'Human review', color: 'bg-review', tint: 'var(--st-review)', tip: 'Waiting for review. Age uses the recorded finish time, or the last update or creation time if no finish was recorded.', emptyText: 'No tickets waiting for review',
        emptyIcon: '<path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/>' },
      { key: 'done', statuses: ['done'], dropStatus: 'done', label: 'Done', color: 'bg-ok', tint: 'var(--st-done)', tip: 'Finished tickets.', emptyText: 'No completed tickets yet',
        emptyIcon: '<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/>' },
      { key: 'cancelled', statuses: ['cancelled'], dropStatus: 'cancelled', label: 'Cancelled', color: 'bg-surface-600', tint: 'var(--st-cancel)', tip: 'Stopped manually. Drag to In progress to run it again.', emptyText: 'No cancelled tickets',
        emptyIcon: '<path d="m15 9-6 6"/><path d="m9 9 6 6"/><circle cx="12" cy="12" r="10"/>' },
    ],

    // The phone, palette and ties between waiting cards use stored status.
    _inflightRank: { in_progress: 0, paused: 1, todo: 2 },

    // The desktop header shows one contextual action; lifecycle.js owns the commands.
    detailPrimaryAction(ticket) {
      if (this._canRestoreServerTicket(ticket)) return { id: 'restore', label: this.lifecycleCommand(ticket, 'restore').label };
      if (!this.ticketCanControl(ticket) || ticket.status === 'archived') return null;
      if (this.epicCanStart(ticket)) return { id: 'start', label: 'Start epic…', accent: true };
      if (ticket.kind === 'epic' && !this.epicIsAgent(ticket)) return null;
      if (this.executionActive(ticket)) return { id: 'pause', label: this.epicIsAgent(ticket) ? 'Pause supervisor' : 'Pause' };
      if (ticket.kontora && ticket.status === 'todo') {
        return this._lifecycleMoveStatuses(ticket).includes('open') ? { id: 'move:open', label: 'Unqueue' } : null;
      }
      if (!ticket.kontora || ticket.status === 'open') {
        return { id: 'run', label: this.isServer(ticket) ? 'Run on ' + this.sourceName(ticket) + '…' : 'Run…', accent: true };
      }
      if (!this.isSecondary(ticket) && ticket.status === 'human_review' && !this.isGraphTicket(ticket) &&
          ((ticket.id in this.plannotatorInFlight && Object.hasOwn(this.plannotatorInFlight, ticket.id)) ||
            this._lifecycleAllowed(ticket, { kind: 'review' }))) {
        return { id: 'review', label: 'Review diff in Plannotator' };
      }
      if (this._lifecycleActionID(ticket) === 'retry') {
        return { id: 'retry', label: this.lifecycleCommand(ticket, 'retry').label };
      }
      return null;
    },

    detailMenuActions(ticket) {
      if (!this.ticketCanControl(ticket)) return [];
      const primary = this.detailPrimaryAction(ticket)?.id;
      const items = [];
      if (this.canSkipStage(ticket)) items.push({ id: 'skip', label: 'Skip stage' });
      if (primary !== 'retry' && ticket.kontora && this._lifecycleActionID(ticket) === 'retry') {
        items.push({ id: 'retry', label: this.lifecycleCommand(ticket, 'retry').label });
      }
      if (primary === 'move:open') items.push({ id: 'start', label: 'Run now' });
      if (!this.isSecondary(ticket) && this.canAnnotateTicket(ticket)) items.push({ id: 'annotate', label: 'Annotate in Plannotator' });
      return items;
    },

    _knownCustomStatuses: {
      review: { label: 'Review', color: 'bg-review', tint: 'var(--st-review)', emptyIcon: '<path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/>' },
    },

    destroy() {
      this._appDestroyed = true;
      this._themeUnsubscribe?.();
      if (this._boardRaf !== null) cancelAnimationFrame(this._boardRaf);
      if (this._searchRaf !== null) cancelAnimationFrame(this._searchRaf);
      this._boardRaf = null;
      this._searchRaf = null;
      this._invalidateStageLogs();
      this._invalidateRawLog();
      this.destroyMobile();
      this.closeReviewQueue?.();
      this.cancelReviewRead?.();
      this.pluginDispose?.();
      this.destroyDialogs?.();
      this._disposeBoardEvents?.();
      this._destroyEditorRetirements();
      this.destroyAgentPicker();
      this.destroySettingsLifecycle?.();
      this.destroySettingsHistory?.();
      if (this._routeListener) window.removeEventListener('hashchange', this._routeListener);
      this.closeStats();
      this.closeToday();
      this.automationsDispose();
      this.botsLeave();
      this.closeTerminal();
      this._destroyTerminal();
      this._resetActivity();
      this.companionDestroy();
      this.destroyTicketRefresh();
      clearInterval(this._nowTimer);
      this.assistantDestroy();
    },

    showToast(msg) {
      this.toast = msg;
      clearTimeout(this._toastTimer);
      this._toastTimer = setTimeout(() => { this.toast = null; }, 2600);
    },

    formatDuration(ticket) {
      if (!ticket || !ticket.started_at) return '';
      var mins = Math.floor((this.now - new Date(ticket.started_at)) / 60000);
      if (mins < 1) return '<1m';
      if (mins < 60) return mins + 'm';
      return Math.floor(mins / 60) + 'h ' + (mins % 60) + 'm';
    },

    // How long a ticket's agent has been blocked on a question. Same shape as
    // formatDuration so the 30s tick patches it in place through data-since.
    waitingFor(ticket) {
      if (!ticket || !ticket.waiting_for_input) return '';
      return this.formatDuration({ started_at: ticket.waiting_since });
    },

    needsLiveInput(ticket) {
      return !!ticket?.kontora && !!ticket.waiting_for_input && this.executionActive(ticket) &&
        !this.isFolder(ticket) && !this.serverOffline(ticket) && (ticket.kind !== 'epic' || this.epicIsAgent(ticket));
    },

    questionIdentity(ticket) {
      if (!this.needsLiveInput(ticket)) return null;
      return JSON.stringify([this.ticketKey(ticket), ticket.invocation_id || '', ticket.stage || '', ticket.attempt || 0,
        ticket.started_at || '', ticket.waiting_since || '', ticket.waiting_tool || '', ticket.waiting_question || '']);
    },

    liveQuestion(ticket) {
      return ticket?.waiting_question?.trim() || 'Agent needs input';
    },

    // The badge's hover text: the tool that blocked and the question it asked.
    // A tool whose arguments the extension could not read leaves the name alone.
    waitingLabel(ticket) {
      if (!ticket || !ticket.waiting_for_input) return '';
      var tool = ticket.waiting_tool || 'a question';
      return ticket.waiting_question ? tool + ': ' + ticket.waiting_question : tool;
    },

    formatAbsDate(dateStr) {
      if (!dateStr) return '';
      var d = new Date(dateStr);
      var pad = function(n) { return n < 10 ? '0' + n : '' + n; };
      return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
    },

    timeAgo(dateStr) {
      if (!dateStr) return '';
      var diff = Math.floor((this.now - new Date(dateStr)) / 1000);
      if (diff < 60) return 'just now';
      if (diff < 3600) return Math.floor(diff / 60) + 'm';
      if (diff < 86400) return Math.floor(diff / 3600) + 'h';
      if (diff < 604800) return Math.floor(diff / 86400) + 'd';
      return Math.floor(diff / 604800) + 'w';
    },

    initTheme() {
      const query = themeMediaQuery();
      const change = () => {
        if (this.uiBB || this.themePreference === 'system') this.applyThemePreference(this.themePreference, query);
      };
      query?.addEventListener?.('change', change);
      this._themeUnsubscribe = () => query?.removeEventListener?.('change', change);
      this.applyThemePreference(this.themePreference, query);
    },

    applyThemePreference(mode, query) {
      if (!THEME_MODES.includes(mode)) return;
      const palette = resolveTheme(this.uiBB ? 'system' : mode, query);
      this.themePreference = mode;
      const root = document.documentElement;
      root.dataset.themePreference = mode;
      this.lightTheme = palette === 'light';
      if (root.dataset.theme === palette) return;
      applyTheme(palette);
      if (termState.term) this._applyTerminalTheme();
      this.updateFavicon();
    },

    applyConfigTheme(config) {
      if (!THEME_MODES.includes(config.theme)) return;
      configTheme = config;
      this.applyThemePreference(config.theme);
    },

    toggleTheme() {
      if (this.uiBB) return;
      return this.saveThemePreference(THEME_MODES[(THEME_MODES.indexOf(this.themePreference) + 1) % THEME_MODES.length]);
    },

    // Read on activation: filters and ticket navigation rewrite the URL after render.
    standaloneURL() {
      const url = new URL(location.href);
      url.searchParams.delete('ui');
      url.searchParams.delete('token');
      return url.href;
    },

    changeThemePreference(select) {
      const mode = select.value;
      select.value = this.themePreference;
      return this.saveThemePreference(mode);
    },

    async saveThemePreference(mode) {
      if (this.uiBB || this.themeSaving || !THEME_MODES.includes(mode) || mode === this.themePreference) return;
      if (this.settingsSaving) {
        this.error = 'Wait for the Settings save to finish.';
        return;
      }
      if (this.settingsNeedsProtection()) {
        this.error = 'Save or discard your Settings changes before changing the theme.';
        return;
      }
      this.themeSaving = true;
      this.closeAgentPicker?.(false);
      this.invalidateConfigReads();
      const themeReadBeforeSave = configTheme;
      const unknown = 'Could not confirm whether the theme was saved. Check config.yaml before retrying.';
      let mayHaveWritten = true;
      try {
        const res = await fetch('/api/config/theme', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ theme: mode }),
        });
        if (this._appDestroyed) return;
        if (res.status === 204) {
          const revision = Number(res.headers.get('X-Kontora-Config-Revision'));
          // A read during the save may see either side of the reload.
          if (configTheme === themeReadBeforeSave || !(configTheme?.revision > revision)) {
            this.applyThemePreference(res.headers.get('X-Kontora-Theme') || mode);
          }
        } else {
          mayHaveWritten = ![400, 401, 403, 409, 415, 501].includes(res.status);
          const data = await res.json().catch(() => ({}));
          if (this._appDestroyed) return;
          if (res.status === 401) this.needsAuth = true;
          this.error = res.status === 500 && data?.code === 'config_saved_reload_failed'
            ? (data.error || 'Configuration saved, but reload failed.')
            : mayHaveWritten ? unknown : (data?.error || `Could not save the theme (HTTP ${res.status}).`);
        }
      } catch {
        if (!this._appDestroyed) this.error = unknown;
      } finally {
        if (!this._appDestroyed) {
          if (mayHaveWritten) this._settingsRefreshAfterThemeWrite();
          void this.refreshConfigCache();
        }
        this.themeSaving = false;
      }
    },
  };
}
