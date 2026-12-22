import { cardStateKey, COLUMN_SECTIONS } from './card_state.js';
import { normalizeProjectPath } from './create.js';
import { parsePRLink } from './pr_field.js';
import { loadScreen } from './screens.js';
import { storedTicketPR } from './ticket_inputs.js';
import { buildWorkflowGraph, conditionLabel, isPluginWaitKind, pluginWaitDescription, workflowExecutable, workflowShortID as shortWorkflowID, workflowWaitOutput } from './workflow_graph.js';

// Ticket store and app lifecycle: the columns, the initial load, the SSE
// stream that keeps them current, and the per-ticket presentation helpers.

// A proxy can hold the stream headers. Limit the wait on startup and after Back or Forward.
const SSE_OPEN_WAIT_MS = 1500;
const TICKET_READ_TIMEOUT_MS = 10000;
const FOREGROUND_GAP_MS = 15000;
const BOARD_ACTIVITY_REFRESH_DELAY = 40;
// A slow board must not hold the global counters until the normal read timeout.
const EVENT_ACTIVITY_FALLBACK_MS = 250;

function quoteShellArg(s) {
  return "'" + s.replaceAll("'", "'\\''") + "'";
}

function stampPluginRelease(ticket) {
  const ms = ticket?.plugin_release?.remaining_ms;
  if (Number.isSafeInteger(ms) && ms > 0) ticket._pluginReleaseExpiresAt = performance.now() + ms;
  return ticket;
}

function projectMembership(config) {
  const home = config?.home_dir || '';
  const entries = (config?.projects || []).map(project => [project.name,
    normalizeProjectPath(project.path, home), home ? '' : normalizeProjectPath(project.resolved_path)]);
  entries.sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0);
  return JSON.stringify([home, entries]);
}

// Only reuse reports when the event and the open ticket have the same
// outputs revision. It covers the producer, index, report and captures.
export function keepReportedOutputs(previous, next) {
  if (!Array.isArray(previous) || !Array.isArray(next)) return next;
  let changed = false;
  const rows = next.map((row, i) => {
    const old = previous[i];
    if (!row || !old || old.invocation_id !== row.invocation_id || (!old.captures && !old.outputs)) return row;
    if (row.captures === old.captures && row.outputs === old.outputs) return row;
    changed = true;
    return { ...row, outputs: old.outputs, captures: old.captures };
  });
  return changed ? rows : next;
}

function keepWaitOutputs(previous, next) {
  if (!previous || !next || previous.execution_id !== next.execution_id) return;
  next.transitions?.forEach((edge, i) => {
    const outputs = previous.transitions?.[i]?.outputs;
    if (outputs) edge.outputs = outputs;
  });
  next.previous_executions?.forEach((execution, i) => keepWaitOutputs(previous.previous_executions?.[i], execution));
}

function copyWithSelection(text) {
  const field = document.createElement('textarea');
  const previous = document.activeElement;
  field.value = text;
  field.readOnly = true;
  field.tabIndex = -1;
  field.style.cssText = 'position:fixed;top:0;left:0;opacity:0;pointer-events:none';
  document.body.append(field);
  try {
    field.focus({ preventScroll: true });
    field.select();
    return document.execCommand('copy');
  } catch (_) {
    return false;
  } finally {
    field.remove();
    previous?.focus({ preventScroll: true });
  }
}

export function kontoraTickets() {
  // Resolves the first load's wait for the event stream; null once released.
  let initialSnapshot = null;
  let startupConfig;
  let needFreshConfig = false;
  function readStartupConfig(app, onSnapshot) {
    startupConfig?.controller.abort();
    const controller = new AbortController();
    const promise = app.readTicketColumnConfig({ reportError: true, controller, onSnapshot });
    startupConfig = { promise, controller };
    return promise;
  }
  async function latestConfig() {
    let read;
    do {
      read = startupConfig;
      await read.promise;
    } while (read !== startupConfig);
  }
  const startupReads = new Map();
  let startupEpoch = 0;
  function startRead(url, current, options = {}) {
    const controller = new AbortController();
    const response = fetch(url, { ...options, signal: controller.signal, priority: 'high' }).catch(() => null);
    startupReads.set(url, { controller, response, current, body: options.body, method: options.method });
  }
  function preloadRoute(app) {
    const route = app.parseHash(location.hash);
    const href = location.href, epoch = startupEpoch, generation = configGeneration, stream = streamGeneration;
    const current = () => epoch === startupEpoch && generation === configGeneration && stream === streamGeneration &&
      !pageHidden && !app.needsAuth && !app._appDestroyed && href === location.href;
    if (route.view === 'board' && route.ticketId && !route.source) {
      const ticket = { id: route.ticketId };
      startRead(app.ticketURL(ticket) + '?view=' + app.ticketOpeningView(ticket), current);
      return;
    }
    if (route.view === 'board' && !route.ticketId && !route.epicId && !app.createLink?.()) {
      app.mobileColumnKey = route.columnKey || '';
      app._deriveColumns();
      const plan = app.scopedBoardPlan({ startup: true });
      const revision = app.configCache?.revision;
      if (plan && Number.isSafeInteger(revision)) {
        const matches = () => current() && revision === app.configCache?.revision &&
          plan.key === app.scopedBoardPlan({ startup: true })?.key;
        startRead('/api/bootstrap', matches, app.boardRequestOptions({ config_revision: revision, board: app.boardSnapshotQuery(plan) }));
        return;
      }
    }
    startRead('/api/board/activity', current);
  }
  async function takeBootstrap(app) {
    const read = startupReads.get('/api/bootstrap');
    if (!read?.current()) return;
    try {
      const result = await app.ticketRead(async signal => {
        const response = await read.response;
        if (!response || !read.current() || signal.aborted) return;
        app.rememberBoardAuthMode(response);
        if (response.status === 401) app.requireBoardSignIn(response);
        if (response.status === 409) return { reload: true };
        if (!response.ok) return;
        const data = await response.json();
        if (!read.current() || signal.aborted) return;
        if (data.config_revision !== app.configCache?.revision) return { reload: true };
        if (Array.isArray(data.board?.windows)) return { board: data.board, current: read.current };
      }, read.controller);
      if (!result?.reload) return result;
      if (read.current()) await readStartupConfig(app);
    } catch {
      // A missed event, timeout or failed early read falls back to fresh queries.
    } finally {
      startupReads.delete('/api/bootstrap');
    }
  }
  function discardStartupReads() {
    startupEpoch++;
    cancelUnusedReads();
  }
  function cancelUnusedReads() {
    for (const read of startupReads.values()) read.controller.abort();
    startupReads.clear();
  }
  let primaryFlight = null;
  let primaryAgain = false;
  let detailFlight = null;
  let detailRefreshSeq = 0;
  let documentDirty = null;
  let reviewDirtyID = null;
  let resumeFlight = null;
  let sourceHealthSeq = 0;
  let dependencyDirtyKey = null;
  let refreshFlight = null;
  let refreshAgain = false;
  let refreshRetrySources = false;
  let activityGeneration = 0;
  let activityFlight = null;
  let activityAgain = false;
  let activityTimer = null;
  let eventActivity = null;
  let boardFlushGeneration = 0;
  let streamGeneration = 0;
  let pageHidden = false;
  let openWaitTimer = null;
  const clearOpenWait = () => {
    clearTimeout(openWaitTimer);
    openWaitTimer = null;
  };
  // Columns an event patched since the last flush. Any other flush repaints
  // the whole board.
  let patchedColumns = new Set();
  let repaintEvery = false;
  // Startup owns the first read of each background resource, so an early
  // event, a restored route or a saved chat does not send a second one.
  const backgroundReads = new Map();
  let backgroundShared = false;
  let backgroundWait = null;
  let refreshListeners;
  const reads = new Set();
  const plannotatorStarts = new Map();
  let configGeneration = 0;
  let projectMembershipRefresh = 0;
  let graphMemo;
  let workflowCopyTimer;
  let workflowRestartSeq = 0;

  return {
    ticketsRefreshing: false,
    ticketsLastLoaded: null,
    ticketsLoadError: null,
    ticketDetailRefreshError: null,
    _checkingDetailKey: null,
    _ticketOffline: false,
    ticketColumnConfigFailed: false,
    _runOwnerIdentityStale: false,
    workflowSelectedNode: Object.create(null),
    workflowEvidenceKey: '',
    workflowCopiedCommand: '',
    workflowRestartPreview: null,
    daemonConnected: false,
    pocketIDAuth: false,
    pocketIDSigningOut: false,

    ticketRead(run, controller = new AbortController(), timeout = TICKET_READ_TIMEOUT_MS) {
      reads.add(controller);
      let timer;
      let abort;
      const stopped = new Promise((_, reject) => {
        timer = setTimeout(() => controller.abort(new Error('Request timed out')), timeout);
        abort = () => reject(controller.signal.reason);
        controller.signal.addEventListener('abort', abort, { once: true });
      });
      return Promise.race([stopped, run(controller.signal)]).finally(() => {
        controller.signal.removeEventListener('abort', abort);
        clearTimeout(timer);
        reads.delete(controller);
      });
    },

    async readTicketJSON(url, signal, message, current = () => !this._appDestroyed, options = {}) {
      signal.throwIfAborted();
      // A filter or column can change during replay. Only reuse the exact
      // request the current route would send.
      const candidate = !initialSnapshot && !options.cache && startupReads.get(url);
      const early = candidate && candidate.current() && candidate.body === options.body && candidate.method === options.method ? candidate : null;
      if (early) {
        startupReads.delete(url);
        signal.addEventListener('abort', () => early.controller.abort(), { once: true });
      }
      const response = (early && await early.response) || await fetch(url, { ...options, signal });
      signal.throwIfAborted();
      const retry = () => {
        if (!current() || pageHidden || this.needsAuth || this._appDestroyed) throw new Error('Superseded startup read');
        return this.readTicketJSON(url, signal, message, current, options);
      };
      if (early && !early.current()) return retry();
      if (current()) {
        this.rememberBoardAuthMode(response);
        if (response.status === 401) this.requireBoardSignIn(response);
      }
      if (!response.ok) throw Object.assign(new Error(message), { status: response.status });
      const data = await response.json();
      signal.throwIfAborted();
      if (early && !early.current()) return retry();
      return stampPluginRelease(data);
    },

    rememberBoardAuthMode(response) {
      // Startup config and ticket reads can race. Once discovered, a missing
      // header (for example on a proxy error) must not enable token sign-in.
      if (response?.headers?.get?.('X-Kontora-Auth-Mode') === 'pocket-id') this.pocketIDAuth = true;
    },

    checkTicketWriteAuth(response) {
      if (response.status !== 401 || this._appDestroyed) return;
      this.rememberBoardAuthMode(response);
      if (this.pocketIDAuth) this.requireBoardSignIn();
    },

    requireBoardSignIn(response) {
      this.rememberBoardAuthMode(response);
      if (this.pocketIDAuth && !this.needsAuth) {
        this.closeTerminal?.();
        this.closeAssistant?.({ persist: false });
        this._stopAssistantPoll?.();
        this.companionDestroy?.();
        this._stopActivityPoll?.();
      }
      clearTimeout(activityTimer);
      activityTimer = null;
      this.needsAuth = true;
      discardStartupReads();
      this._disconnectSSE();
      this._releaseInitialSnapshot();
      for (const controller of reads) controller.abort(new Error('Sign-in required'));
    },

    get _mobileFreshness() {
      if (this.currentView !== 'board' || this.loading || this.needsAuth || this._appDestroyed) return '';
      const selected = this.selectedTicket || this.selectedEpic;
      const checking = this.ticketsRefreshing || (selected && this._checkingDetailKey === this.ticketKey(selected)) ||
        (this.reviewQueueOpen && this.reviewQueuePhase === 'loading-ticket');
      if (this._ticketOffline || !this.daemonConnected) return 'disconnected';
      if (checking) return 'checking';
      if (this.reviewQueueOpen) return this.reviewQueuePhase === 'refresh' && !this.reviewQueueTicket ? 'failed' : '';
      return (selected ? this.ticketDetailRefreshError : this.ticketsLoadError) ? 'failed' : '';
    },

    get mobileFreshnessMessage() {
      switch (this._mobileFreshness) {
      case 'checking': return 'Checking for updates…';
      case 'disconnected': return 'Disconnected. Tickets may be out of date.';
      case 'failed': return 'Refresh failed. Tickets may be out of date.';
      default: return '';
      }
    },

    get mobileFreshnessRetry() {
      return !this.ticketsRefreshing && ['failed', 'disconnected'].includes(this._mobileFreshness);
    },

    retryMobileFreshness() {
      if (!this.mobileFreshnessRetry) return;
      return this.refreshTickets({ retrySources: true });
    },

    setupTicketRefresh() {
      let hiddenAt = document.hidden ? Date.now() : null;
      let refreshOnReturn = false;
      this._ticketOffline = globalThis.navigator?.onLine === false;
      const offline = () => {
        this._ticketOffline = true;
        resumeFlight = null;
      };
      const resume = () => {
        if (pageHidden || openWaitTimer !== null) return;
        if (document.hidden) refreshOnReturn = true;
        else {
          refreshOnReturn = false;
          if (resumeFlight && refreshFlight === resumeFlight) return;
          this.now = Date.now();
          if (detailFlight) ++this._selectedTicketUpdateSeq;
          resumeFlight = this.refreshTickets({ afterEvent: true });
        }
      };
      const online = () => {
        this._ticketOffline = false;
        resume();
      };
      const resumeDeferred = () => {
        if (pageHidden || document.hidden || this.needsAuth || this._appDestroyed) return;
        if (openWaitTimer === null) this.resumeHiddenBoard?.();
        this.companionResume?.();
        this.statsResume?.();
        this.todayResume?.();
      };
      const visibility = () => {
        if (document.hidden) {
          hiddenAt = Date.now();
          resumeFlight = null;
        } else {
          const dirty = documentDirty && documentDirty.detail === this._ticketDetailSeq &&
            documentDirty.key === this.ticketKey(this.selectedTicket || this.selectedEpic);
          if (refreshOnReturn || (hiddenAt !== null &&
              (dirty || this.recheckOnShortReturn() || Date.now() - hiddenAt >= FOREGROUND_GAP_MS))) resume();
          else if (this.boardScoped) this.now = Date.now();
          resumeDeferred();
          hiddenAt = null;
        }
      };
      // A page in the back/forward cache can keep an HTTP connection open until eviction.
      const hide = () => {
        pageHidden = true;
        this.clearStatsPlugins?.();
        this.invalidateConfigReads();
        if (initialSnapshot) {
          startupConfig?.controller.abort();
          needFreshConfig = true;
        }
        discardStartupReads();
        this._disconnectSSE();
      };
      const show = event => {
        if (!event.persisted || !pageHidden) return;
        pageHidden = false;
        // Visibility can change on either side of pageshow. The new stream owns the refresh.
        hiddenAt = null;
        refreshOnReturn = false;
        this.connectSSE({ restored: true });
        if (!document.hidden) {
          this.statsResume?.();
          this.todayResume?.();
        }
      };
      refreshListeners = { online, offline, visibility, hide, show };
      document.addEventListener?.('visibilitychange', visibility);
      window.addEventListener('pagehide', hide);
      window.addEventListener('pageshow', show);
      window.addEventListener('online', online);
      window.addEventListener('offline', offline);
    },

    destroyTicketRefresh() {
      discardStartupReads();
      this._disconnectSSE();
      clearTimeout(activityTimer);
      activityTimer = null;
      this.destroyScopedBoard?.();
      this.whatsNewDispose?.();
      this.ticketLookupDispose?.();
      this._releaseInitialSnapshot();
      for (const controller of reads) controller.abort(new Error('App closed'));
      if (!refreshListeners) return;
      const { online, offline, visibility, hide, show } = refreshListeners;
      document.removeEventListener?.('visibilitychange', visibility);
      window.removeEventListener('pagehide', hide);
      window.removeEventListener('pageshow', show);
      window.removeEventListener('online', online);
      window.removeEventListener('offline', offline);
      refreshListeners = null;
    },

    ticketSourcesFailed() {
      return !!this.sourcesError || this.ticketSources.some(source => source.id !== 'primary' && source.available === false);
    },

    ticketBoardEmpty() {
      if (this.boardScoped) return !!this.scopedBoard && !this.ticketsLoadError && !this.ticketSourcesFailed() &&
        !this.epics.length && !Object.values(this.scopedBoard.columns || {}).some(column => column.unfiltered > 0);
      return this.ticketsLastLoaded !== null && this.ticketSourcesLoaded && !this.ticketsLoadError && !this.ticketSourcesFailed() &&
        this.allBoardTickets().length === 0 && !this.secondaryArchivedCount();
    },

    invalidateConfigReads() {
      ++configGeneration;
    },

    // Startup, dialogs and reloads share one request order. A dialog guard alone
    // cannot stop its older response from replacing a newer reload in that dialog.
    async loadConfigCache({ current = () => true, required = true, signal, onSnapshot } = {}) {
      const generation = ++configGeneration;
      const previous = this.configCache;
      const fresh = () => !this._appDestroyed && current() && generation === configGeneration && this.configCache === previous;
      try {
        const res = await fetch('/api/config', signal ? { signal } : undefined);
        if (!fresh()) return;
        this.rememberBoardAuthMode(res);
        if (!res.ok) {
          if (!required) return res;
          throw new Error('Failed to load config');
        }
        const config = await res.json();
        if (fresh()) {
          const membershipChanged = projectMembership(previous) !== projectMembership(config);
          // Branch naming mode isn't projected in /api/config. A new daemon
          // revision can invalidate its automatic branch preview even when the
          // effective project name and path stayed the same.
          const invalidateBranch = !!previous && (membershipChanged || config.revision !== previous.revision ||
            config.branch_prefix !== previous.branch_prefix ||
            JSON.stringify(config.projects) !== JSON.stringify(previous.projects));
          this.configCache = config;
          onSnapshot?.(res.headers?.get?.('X-Kontora-Event-Cursor'));
          this._runOwnerIdentityStale = false;
          this.ticketColumnConfigFailed = false;
          if (this.activeTab === 'workflow' && !this.showWorkflowGraph(this.selectedTicket)) this.switchTab('ticket');
          this.applyConfigTheme(config);
          this.updateFavicon();
          this.syncAppliedProjectDefaults(invalidateBranch);
          if (membershipChanged && (previous || !this.loading)) void this.refreshAppliedProjectMembership();
        }
      } catch (e) {
        if (fresh()) throw e;
      }
    },

    async readTicketColumnConfig({ reportError = false, onSnapshot, controller } = {}) {
      const read = this.ticketRead(signal => this.loadConfigCache({ required: false, signal, onSnapshot, current: () => !signal.aborted }), controller);
      const generation = configGeneration;
      const current = () => !this._appDestroyed && generation === configGeneration;
      try {
        const response = await read;
        if (!current() || !response) return;
        this.ticketColumnConfigFailed = true;
        if (response.status === 401) this.requireBoardSignIn(response);
      } catch (e) {
        if (!current()) return;
        this.ticketColumnConfigFailed = true;
        if (reportError) this.error = 'Failed to load config';
      }
    },

    ticketColumnRouteStatus(key, columns) {
      if (this.loading) return 'pending';
      // Secondary snapshots schedule a board flush rather than recomputing
      // immediately. Do not infer absence from the last rendered board.
      if ((columns || this._deriveColumns()).some(column => column.key === key)) return 'valid';
      if (this.ticketColumnConfigFailed || !this.configCache || this.ticketsRefreshing || this.ticketsLoadError || this.ticketsLastLoaded === null ||
          !this.ticketSourcesLoaded || this.ticketSourcesFailed()) return 'unverified';
      return 'missing';
    },

    activeTicketColumnRouteStatus() {
      if (this.currentView !== 'board' || this.selectedTicket || this.selectedEpic || !this.mobileColumnKey) return '';
      return this.ticketColumnRouteStatus(this.mobileColumnKey, this.columns);
    },

    async refreshConfigCache() {
      try {
        await this.loadConfigCache({ required: false });
      } catch (e) {
        // A reload failure leaves the last usable configuration in the cache.
      }
    },

    async refreshAppliedProjectMembership() {
      const seq = ++projectMembershipRefresh;
      if (this.boardScoped) this.ticketLookupRefresh?.();
      else if (this.paletteOpen) this.recomputePalette();
      const tickets = Promise.resolve(this.resyncTickets()).catch(() => null);
      if (this.currentView === 'archive') void this.archiveLoad();
      if (!this.needsAuth && this.currentView === 'stats') void this.fetchStats();
      // The old lists can be missing a ticket whose basename keeps the filter valid.
      const refreshed = await tickets;
      if (seq === projectMembershipRefresh && !this._appDestroyed && !this.needsAuth &&
          refreshed?.primary?.ok && refreshed.sources?.ok) this.reconcileMobileProjectFilter();
    },

    get columns() {
      return this._columns || this._builtinColumns;
    },

    executionActive(ticket) {
      return !!ticket && (ticket.execution_active ?? (ticket.status === 'in_progress'));
    },

    ticketMoves(ticket) {
      return this.lifecycleActions(ticket).concat(this.lifecycleDestinations(ticket));
    },

    _deriveColumns() {
      var cols = [...this._builtinColumns];
      var custom = this.configCache?.custom_statuses || [];
      if (custom.length > 0) {
        var doneIdx = cols.findIndex(c => c.key === 'done');
        if (doneIdx < 0) doneIdx = cols.length;
        var customCols = custom.map(s => {
          var known = this._knownCustomStatuses[s];
          return {
            key: s,
            statuses: [s],
            dropStatus: s,
            label: known?.label || s.charAt(0).toUpperCase() + s.slice(1).replace(/_/g, ' '),
            color: known?.color || 'bg-surface-600',
            tint: known?.tint || 'var(--st-review)',
            tip: 'Custom status: ' + s,
            emptyText: 'No ' + (known?.label || s).toLowerCase() + ' tickets',
            emptyIcon: known?.emptyIcon || '<circle cx="12" cy="12" r="10"/><path d="M12 8v4"/><path d="M12 16h.01"/>',
          };
        });
        cols.splice(doneIdx, 0, ...customCols);
      }
      var known = new Set(cols.flatMap(c => c.statuses));
      var extra = new Set();
      if (this.boardScoped) {
        for (const status of this.scopedBoard?.statuses || []) if (!known.has(status)) extra.add(status);
      } else {
        if (!known.has('archived') && this.secondaryArchivedCount() > 0) extra.add('archived');
        for (const t of this.allBoardTickets()) {
          if (!known.has(t.status) && (this.isSecondary(t) || this.executionActive(t))) extra.add(t.status);
        }
      }
      for (var status of [...extra].sort()) {
        var archived = status === 'archived';
        const serverOnly = !archived && this.hasServerSources();
        cols.push({ key: status, statuses: [status],
          ...(serverOnly && { dropStatus: status, serverOnly }),
          label: archived ? 'Archived' : 'Unknown status (' + status + ')',
          swatch: archived ? 'rgb(var(--surface-600))' : 'rgb(var(--surface-700))',
          color: 'bg-surface-600', emptyText: 'No tickets',
          tip: archived ? 'Archived tickets from another tickets folder. Display only.'
            : serverOnly ? `Only tickets from servers that declare "${status}" can move here.`
            : 'Unknown status "' + status + '". This daemon\'s config doesn\'t declare it. Display only.' });
      }
      var signature = JSON.stringify(cols);
      if (signature !== this._columnsSignature) {
        this._columns = cols;
        this._columnsSignature = signature;
        if (![':all', ':attention'].includes(this.mobileStatusFilter) && !this.mobileStatePick?.() && !cols.some(col => col.key === this.mobileStatusFilter)) {
          this.mobileStatusFilter = ':all';
        }
      }
      return this.columns;
    },

    async init() {
      this.boardScoped = true;
      this.initTheme();
      this.initDialogs?.();
      this.restoreTransfers?.();
      this.initMobile();
      this.boardFilterRestoreURL();
      this.boardFilterLoadViews();
      this.setupSettingsLifecycle?.();
      this.setupSettingsHistory?.();
      if (!this._settingsHistory) {
        this._routeListener = () => { this.applyRoute(); };
        window.addEventListener('hashchange', this._routeListener);
      }
      // Advance the reactive clock (detail panel duration, mobile cards) and
      // patch the imperatively rendered card timers in place every 30s.
      this._nowTimer = setInterval(() => {
        if (document.hidden) return;
        this.now = Date.now();
        this._updateCardTimers();
      }, 30000);
      this.$watch('scopedBoardSignature()', () => this.scopedBoardQueryChanged());
      this.$watch('reviewScope()', () => this.syncReviewEvidence());
      this.$watch('paletteQuery', () => this.onPaletteQueryChanged({ onlyIfChanged: true }));
      // On desktop, detail covers the board without rebuilding the column DOM.
      const dismissCoveredMenu = () => {
        this._markSelectedCard();
        if (this.selectedTicket || this.selectedEpic) {
          this._closeCardMenu();
          this.boardFilterCloseMenu();
        }
      };
      this.$watch('selectedTicket', () => {
        dismissCoveredMenu();
        if (this.selectedTicket && !this.ticketSourcesLoaded) void this.refreshScopedSourceHealth().catch(() => {});
      });
      this.$watch('ticketSources', (sources, before) => {
        this.refreshTransferCapabilities?.(sources);
        for (const source of sources) {
          if (source.kind !== 'server') continue;
          const previous = before?.find(s => s.id === source.id);
          if (previous && previous.available !== source.available) void this.invalidateOwnerConfig(source.id);
        }
        const ticket = this.selectedTicket;
        if (!this.isServer(ticket)) return;
        const online = list => list?.find(s => s.id === ticket.source)?.available;
        if (online(sources) === online(before)) return;
        if (this.serverOffline(ticket)) this.reconcileOutput(ticket);
        else if (!this.detailLoading) void this.reloadTicketDetail();
      });
      this.$watch('selectedEpic', dismissCoveredMenu);
      this.$watch('activeTicketColumnRouteStatus()', () => this.reconcileMobileColumnRoute());
      this.$watch('configCache?.ticket_field_revision', () => this.refreshDetailFields?.());
      this.$watch('configCache', () => this.$nextTick(() => {
        this._deriveColumns();
        this.recomputePalette?.();
        this.renderBoard();
        this.scopedBoardQueryChanged();
      }));
      // Desktop and mobile are complementary x-if layers, so only one board
      // exists at a time and crossing the breakpoint rebuilds it.
      this.$watch('isMobile', () => {
        this.boardFilterCloseMenu();
        if (!this.isMobile) this.boardFilterRestoreURL();
        this.debounceRecomputeBoard();
        this._onBreakpointChange();
      });
      this.$watch('currentView', view => {
        if (view === 'board') this.epicRefreshLookup?.();
        else {
          this._closeCardMenu();
          this.boardFilterCloseMenu();
        }
      });
      const syncAutomationTerminal = () => {
        if (this.currentView !== 'automations') return;
        if (this.terminalOpen && (!this.terminalWanted() || this.terminalSubjectKey !== this.outputSubjectKey())) {
          this.closeTerminal();
          this.terminalRW = false;
        }
        if (this.terminalWanted() && !this.terminalOpen) this.$nextTick(() => this.openTerminal());
      };
      this.$watch('automations', syncAutomationTerminal);
      this.$watch('automationsTab', syncAutomationTerminal);
      this.$watch('automationsEditing', syncAutomationTerminal);
      this._bindGlobalEvents();
      this.setupAgentPicker();
      this._holdBackgroundReads();
      const subscribed = new Promise(resolve => { initialSnapshot = resolve; });
      this.setupTicketRefresh();
      const entry = this.parseHash(location.hash);
      // Templates are static. Only the router may activate one after sign-in.
      void loadScreen(entry.view)?.catch(() => {});
      const preloaded = document.getElementById?.('startup-config');
      if (!preloaded) this.connectSSE();
      let after;
      const config = readStartupConfig(this, cursor => { after = cursor; });
      if (preloaded) {
        await config;
        if (this._appDestroyed) return;
        if (initialSnapshot && !pageHidden && !this._eventSource && !this.needsAuth) {
          // The cursor precedes these reads. An intervening event or a replay
          // gap discards them before the route can see their contents.
          this.connectSSE({ after });
          if (after) preloadRoute(this);
        }
      }
      await subscribed;
      if (startupConfig.promise !== config) await latestConfig();
      if (this._appDestroyed) return;
      const counters = activityGeneration;
      const initial = await takeBootstrap(this);
      if (this._appDestroyed) return;
      const bootstrap = initial?.current() ? initial : null;
      const activity = bootstrap ? null : this.refreshBoardActivity();
      const initialRoute = this.parseHash(location.hash);
      const boardRoute = !this.createLink?.() && initialRoute.view === 'board';
      const opensBoard = boardRoute && !initialRoute.ticketId && !initialRoute.epicId;
      this.mobileColumnKey = opensBoard ? initialRoute.columnKey || '' : '';
      if (initialRoute.columnKey) await latestConfig();
      this._deriveColumns();
      if (opensBoard) this._boardScopeStarting = false;
      await Promise.all([opensBoard ? this.refreshTickets({ bootstrap }) : null, latestConfig()]);
      if (bootstrap && !this._appDestroyed && !this.needsAuth && counters === activityGeneration && !activityFlight) {
        if (bootstrap.accepted && bootstrap.current()) this.applyBoardActivity(bootstrap.board);
        else await this.refreshBoardActivity();
      }
      // These views don't use board counters or join the shared startup reads.
      // If config failed, the counters still have to confirm access first.
      let target = this.parseHash(location.hash);
      const independent = ['archive', 'stats', 'today', 'settings'].includes(target.view);
      if (!this.configCache || (!independent && !(target.view === 'board' && target.ticketId))) {
        await activity;
        target = this.parseHash(location.hash);
      }
      if (this._appDestroyed) return;
      this.loading = false;
      if (this.needsAuth) {
        // The stream answers 401 too; retrying it would only repeat that.
        this._disconnectSSE();
        // Show the login modal instead of a board with a generic error toast.
        // A leftover ?token= in the URL means the previous attempt's token was
        // rejected (a valid one would have been consumed and stripped by the
        // server redirect), so surface that.
        this.error = null;
        if (!this.pocketIDAuth && new URLSearchParams(location.search).has('token')) {
          this.authError = 'That token was rejected. Check it and try again.';
        }
        return;
      }
      // Consume a New link once. Later board navigation must not pick up its
      // PR parameters again, but any unrelated query filters still apply.
      const createLink = this.createLink?.();
      if (createLink) history.replaceState(history.state, '', createLink.url);
      const route = this.applyRoute();
      // Bots and Automations need the shared reads to finish routing.
      if (target.ticketId) {
        // SSE leaves five HTTP/1.1 connections. Let the ticket route dispatch
        // Activity before the five background reads can occupy them all.
        // Cap the wait, not the route: an Archive redirect can stall.
        const controller = new AbortController();
        backgroundWait = { navigation: this._navigationSeq, controller };
        await this.ticketRead(() => route, controller).catch(() => {});
        backgroundWait = null;
      }
      if (target.ticketId || independent) {
        // A late 401 from the counters must still stop background reads.
        void Promise.resolve(activity).then(() => {
          if (!this.needsAuth && !this._appDestroyed) this._startBackgroundReads();
        });
      } else this._startBackgroundReads();
      void Promise.allSettled([route, backgroundReads.get('assistant').promise]).then(() => { backgroundShared = false; });
      const routed = await Promise.resolve(route).finally(cancelUnusedReads);
      if (this._appDestroyed || this.needsAuth) return;
      if (createLink && routed !== false) this.applyCreateLink(createLink);
      this._boardScopeStarting = false;
      this.scopedBoardQueryChanged();
      if (opensBoard) this.epicRefreshLookup?.();
      this.whatsNewInit?.();
      this.pluginInit?.();
      this.pluginFormsInit?.();
      // The board DOM (column containers) is created by Alpine once loading
      // flips false; render cards into it on the next tick, then bind the one
      // delegated handler that drives card select / menu interactions.
      this.$nextTick(() => this._mountBoard());
    },

    fetchTasks() {
      if (this.boardScoped) return this.refreshScopedBoard();
      if (primaryFlight) { primaryAgain = true; return primaryFlight; }
      primaryFlight = (async () => {
        do {
          primaryAgain = false;
          var touched = this._beginSnapshot();
          const uncertainStarts = [...plannotatorStarts].filter(([, start]) => start.uncertain && !start.confirmed);
          try {
            const data = await this.ticketRead(signal => this.readTicketJSON('/api/tickets', signal, 'Failed to fetch tickets'));
            if (this._appDestroyed || this.needsAuth) return;
            const incoming = (data.tickets || []).map(t => {
              this._reconcileWorkflowReleaseReceipts?.(t);
              stampPluginRelease(t);
              return this.boardEntry(this.isGraphTicket(t) ? { ...t, _graphDetailPending: true } : t);
            });
            this._protectPendingMoves?.(incoming, touched);
            this.tickets = this._mergeSnapshot(incoming, this.tickets, touched);
            this._reconcileSnapshotSelection(this.tickets, false, touched);
            this.epicAcceptListSnapshot(touched);
            // A refresh releases failed, unconfirmed starts. SSE owns confirmed
            // sessions; the daemon still rejects duplicate starts.
            for (const [id, start] of uncertainStarts) {
              if (plannotatorStarts.get(id) !== start || start.confirmed) continue;
              delete this.plannotatorInFlight[id];
              plannotatorStarts.delete(id);
            }
            this.recomputeBoard();
            // Exclude automation sessions, which have their own running count.
            this.runningAgents = Math.max(0, (data.running_agents || 0) - (data.automation_running_agents || 0));
            this.updateFavicon();
            this.ticketsLastLoaded = Date.now();
          } catch (e) {
            if (!primaryAgain || this._appDestroyed) throw e;
          } finally { this._endSnapshot(touched); }
        } while (primaryAgain && !this._appDestroyed && !this.needsAuth);
      })().finally(() => { primaryFlight = null; });
      return primaryFlight;
    },

    _reconcileSnapshotSelection(tickets, secondary, touched) {
      var selected = this.selectedTicket;
      if (!selected || this.isSecondary(selected) !== secondary || touched.has(this.ticketKey(selected))) return;
      if (secondary && !this.sourceAvailable(selected)) return;
      var current = tickets.find(t => this.sameTicket(t, selected));
      if (current) {
        // refreshTickets reads the server document after the card snapshot.
        if (this.isServer(current)) return;
        // An omitted claim in the list clears the previous owner.
        const projection = { ...selected, ...current, claimed_by: current.claimed_by, pause_hint: current.pause_hint };
        if (!this.isFolder(current)) {
          Object.assign(projection, this.liveWaitFields(current));
          // The list omits empty refs; a missing field clears the stored value.
          Object.assign(projection, this.changesRefs(current));
          projection.workflow_card_progress = current.workflow_card_progress;
          if (this.isGraphTicket(selected) || this.isGraphTicket(current)) {
            const before = selected.graph_execution, after = current.graph_execution;
            const sameRun = before && after && before.execution_id === after.execution_id &&
              before.revision === after.revision && before.definition_fingerprint === after.definition_fingerprint;
            if (sameRun && !selected._graphDetailPending) {
              const { transitions, wait_history, previous_executions } = before;
              projection.graph_execution = { ...after, transitions, wait_history, previous_executions };
              projection.last_error = current.last_error ?? selected.last_error;
              delete projection._graphDetailPending;
            } else {
              // Thin lists omit history. Keep known artifact occurrences, but don't treat them as a complete trace.
              projection.graph_execution = after;
              projection.history = selected.history;
              projection.last_error = current.last_error;
              projection._graphDetailPending = true;
            }
            projection.graph_definition = current.graph_definition;
            projection.plugin_release = current.plugin_release;
            projection._pluginReleaseExpiresAt = current._pluginReleaseExpiresAt;
          }
        }
        this.queueTicketUpdate(projection, { openTerminal: false });
      } else if (!(secondary && this.secondaryArchivedOmitted(selected.source)) &&
          !this.archiveDetailOpen() && this._claimKey !== this.ticketKey(selected)) this.closeDetail();
    },

    liveWaitFields(ticket) {
      const { waiting_for_input, waiting_since, waiting_tool, waiting_question } = ticket;
      return { waiting_for_input, waiting_since, waiting_tool, waiting_question };
    },

    _holdBackgroundReads() {
      backgroundShared = true;
      for (const [name, run, refresh] of [
        ['companion', () => this.companionInit(), () => this.companionRefresh()],
        ['automations', () => this.automationsRefresh(), () => this.automationsRefresh()],
        ['bots', () => this.botsLoadProfiles?.(), () => this.botsRefreshList?.()],
        ['threads', () => this.assistantLoadThreads?.(), () => this.assistantLoadThreads?.()],
        ['assistant', () => this.initAssistant(), () => this._assistantRefreshConfig?.()],
      ]) {
        let resolve;
        const promise = new Promise(done => { resolve = done; });
        backgroundReads.set(name, { state: 'held', run, refresh, promise, resolve, again: false, starting: false });
      }
    },

    // Called before a background read. Returns null to read, or a promise that
    // replaces the read and resolves to whether the first read succeeded. An
    // event before the first read starts needs nothing: that read sees the
    // change. An event during it keeps one follow-up read. A join waits for the
    // first read, and reuses a finished one while startup restores the route
    // and the saved chat.
    _backgroundRead(name, { join = false } = {}) {
      const read = backgroundReads.get(name);
      if (!read || read.starting) return null;
      // A new view can join its first read before it writes the hash and cancels the ticket lookup.
      if (join && backgroundWait && this._navigationSeq !== backgroundWait.navigation) backgroundWait.controller.abort();
      if (read.state === 'done') return join && backgroundShared ? read.promise : null;
      if (!join && read.state === 'running') read.again = true;
      return read.promise;
    },

    _startBackgroundReads() {
      for (const read of backgroundReads.values()) {
        if (read.state !== 'held') continue;
        let flight;
        read.starting = true;
        try { flight = Promise.resolve(read.run()); } catch (error) { flight = Promise.reject(error); } finally { read.starting = false; }
        read.state = 'running';
        void flight.then(() => true, () => false).then(ok => {
          read.state = 'done';
          read.resolve(ok);
          if (read.again && !this._appDestroyed && !this.needsAuth) void read.refresh();
        });
      }
    },

    _releaseInitialSnapshot() {
      var release = initialSnapshot;
      initialSnapshot = null;
      if (release && needFreshConfig && !this._appDestroyed && !this.needsAuth) {
        // Subscribe first so another reload cannot fall between recovery and open.
        needFreshConfig = false;
        readStartupConfig(this);
      }
      if (release) release();
    },

    scheduleBoardActivityRefresh({ ticketEvent = false } = {}) {
      if (!this.boardScoped || this.needsAuth || this._appDestroyed) return;
      if (activityFlight) {
        activityAgain = true;
        return;
      }
      if (activityTimer === null) {
        activityTimer = setTimeout(() => {
          activityTimer = null;
          void this.refreshBoardActivity();
        }, BOARD_ACTIVITY_REFRESH_DELAY);
      }
      if (ticketEvent && !this.loading && !document.hidden) {
        const href = location.href, navigation = this._navigationSeq, generation = configGeneration, stream = streamGeneration;
        eventActivity = () => href === location.href && navigation === this._navigationSeq && generation === configGeneration &&
          stream === streamGeneration && !pageHidden && !document.hidden;
      } else eventActivity = null;
    },

    // Ticket events queue the board first. If another read delays the board,
    // the activity timer fires on its own and the board uses its normal query.
    _eventBoardRead(plan, controller, current) {
      const revision = this.configCache?.revision;
      if (activityTimer === null || !eventActivity?.() || !Number.isSafeInteger(revision)) return null;
      const owner = eventActivity, flush = boardFlushGeneration, stream = streamGeneration;
      const fresh = () => current() && owner() && flush === boardFlushGeneration && revision === this.configCache?.revision;
      const counters = ++activityGeneration;
      clearTimeout(activityTimer);
      activityTimer = eventActivity = null;
      const ownsActivity = () => counters === activityGeneration && activityTimer === null &&
        !pageHidden && stream === streamGeneration && !this.needsAuth && !this._appDestroyed;
      const fallback = setTimeout(() => {
        if (ownsActivity()) void this.refreshBoardActivity();
      }, EVENT_ACTIVITY_FALLBACK_MS);
      const query = this.boardSnapshotQuery(plan);
      const options = this.boardRequestOptions({ config_revision: revision, board: query });
      return this.ticketRead(signal => this.readTicketJSON('/api/bootstrap', signal, 'Failed to load board', fresh, options),
        controller).catch(error => ({ reload: error.status === 409 })).then(async data => {
        clearTimeout(fallback);
        if (pageHidden || stream !== streamGeneration || this.needsAuth || this._appDestroyed) {
          controller.abort(new Error('Board changed'));
          return;
        }
        const valid = fresh();
        if (valid && data?.config_revision === revision && Array.isArray(data.board?.windows)) {
          if (ownsActivity()) this.applyBoardActivity(data.board);
          return data.board;
        }
        if (ownsActivity()) void this.refreshBoardActivity();
        if (controller.signal.aborted && controller.signal.reason?.message === 'Request timed out') throw controller.signal.reason;
        if (!current()) return;
        // A later flush already queued the next board. Do not start a second query for it.
        if (flush !== boardFlushGeneration || document.hidden) {
          controller.abort(new Error('Board changed'));
          if (document.hidden) this.invalidateBoardQuery();
          return;
        }
        if (valid && (data?.reload || (data?.config_revision != null && data.config_revision !== revision))) {
          await this.readTicketColumnConfig();
          if (!current()) return;
          if (this.ticketColumnConfigFailed) throw new Error('Failed to load config');
          this._deriveColumns();
          controller.abort(new Error('Board changed'));
          this.invalidateBoardQuery();
          return;
        }
        return this.readBoardQuery(query, controller, current);
      });
    },

    applyBoardActivity(data) {
      this._statusCounts = data.status_counts || {};
      this._agentRunning = Object.assign(Object.create(null), data.agent_running);
      this.runningAgents = data.running_agents ?? 0;
      this.globalNeedsInputCount = data.global_needs_input ?? 0;
      this.updateFavicon();
    },

    refreshBoardActivity() {
      if (this.needsAuth || this._appDestroyed) return;
      activityGeneration++;
      clearTimeout(activityTimer);
      activityTimer = eventActivity = null;
      if (activityFlight) return activityFlight;
      activityFlight = this.ticketRead(signal => this.readTicketJSON('/api/board/activity', signal, 'Failed to load activity'))
        .then(data => {
          if (this._appDestroyed || this.needsAuth || activityAgain) return;
          this.applyBoardActivity(data);
        }).catch(() => {
          // Keep the last metadata until a ticket event or refresh retries it.
        }).finally(() => {
          activityFlight = null;
          if (activityAgain) {
            activityAgain = false;
            this.scheduleBoardActivityRefresh();
          }
        });
      return activityFlight;
    },

    resyncTickets() {
      // Until the route lookup finishes, refreshTickets has no selected ticket to reload.
      if (this._applyingRoute != null) {
        const { ticketId, source } = this.parseHash(location.hash);
        if (ticketId) this._touchTicket({ id: ticketId, source });
      }
      return this.refreshTickets({ afterEvent: true });
    },

    refreshTickets({ afterEvent = false, retrySources = false, bootstrap } = {}) {
      if (this._appDestroyed || this.needsAuth) return;
      if (this.boardScoped) {
        // A visible board is read below; a hidden board stays dirty until it opens.
        if (afterEvent && !this.scopedBoardPlan()) this.invalidateBoardQuery();
        if (afterEvent || retrySources || (!this.loading && !refreshFlight)) this.scheduleBoardActivityRefresh();
      }
      if (!this.loading && !afterEvent) this.pluginInvalidate?.(80);
      refreshRetrySources ||= retrySources;
      if (refreshFlight) {
        refreshAgain ||= afterEvent || retrySources;
        return refreshFlight;
      }
      this.ticketsRefreshing = true;
      refreshFlight = (async () => {
        let outcome;
        do {
          refreshAgain = false;
          const config = this._runOwnerIdentityStale ? this.readTicketColumnConfig() : null;
          const retry = refreshRetrySources;
          refreshRetrySources = false;
          const board = this.boardScoped ? this.refreshScopedBoard({ retry, bootstrap }) : this.fetchTasks();
          bootstrap = null;
          const sourceRead = this.boardScoped
            ? !board && (this.isSecondary(this.selectedTicket) || this.currentView === 'new' || this.sheet?.type === 'new')
              ? this.refreshScopedSourceHealth({ retry }) : null
            : this.fetchTicketSources();
          const [primary, sources] = await Promise.allSettled([board, sourceRead, config]);
          if (this._appDestroyed || this.needsAuth) return;
          if (refreshAgain) continue;
          this.ticketsLoadError = primary.status === 'rejected' ? primary.reason.message : null;
          if (this.boardScoped) {
            await Promise.all([...plannotatorStarts].filter(([, start]) => !start.confirmed)
              .map(([id, start]) => this._reconcilePlannotatorStart(id, start)));
          }
          if (this.reviewQueueOpen) {
            reviewDirtyID = null;
            await this.reviewQueueRecheck();
          }
          const detail = await this.reloadTicketDetail();
          outcome = {
            primary: { ok: !this.ticketsLoadError, error: this.ticketsLoadError },
            sources: sources.status === 'fulfilled' ? sources.value || { ok: !this.ticketSourcesFailed() }
              : { ok: false, error: sources.reason.message },
            detail,
          };
        } while (refreshAgain && !this._appDestroyed && !this.needsAuth);
        return outcome;
      })().finally(() => {
        refreshFlight = null;
        resumeFlight = null;
        this.ticketsRefreshing = false;
        if (!this.boardScoped && this.secondaryArchivedCount(this.sourceFilter) && !this.isCollapsed('archived')) this.scheduleBoardFlush();
      });
      return refreshFlight;
    },

    async refreshScopedSourceHealth({ retry = false } = {}) {
      const sequence = ++sourceHealthSeq;
      const current = () => sequence === sourceHealthSeq && !this._appDestroyed && !this.needsAuth;
      const ticket = this.selectedTicket;
      const sources = retry && this.isServer(ticket)
        ? (await this.readBoardQuery({ view: 'desktop', source: ticket.source, windows: [], retry: true }, new AbortController(), current)).sources
        : await this.ticketRead(signal => this.readTicketJSON('/api/ticket-sources', signal, 'Failed to load ticket sources', current));
      if (current() && !this.scopedBoardPlan()) {
        this.ticketSources = sources;
        this.ticketSourcesLoaded = true;
        this.sourcesError = null;
      }
      return { ok: !this.ticketSourcesFailed() };
    },

    async reloadTicketDetail({ fresh = false, includeArchive = false } = {}) {
      if (this.currentView === 'archive' && !(includeArchive && this.archiveDetailOpen())) return null;
      const ticket = this.selectedTicket || this.selectedEpic;
      if (!ticket) return null;
      const navigation = this._navigationSeq;
      const seq = ++detailRefreshSeq;
      this.ticketDetailRefreshError = null;
      const failed = (message, error = message) => {
        if (!this.needsAuth && !this._appDestroyed && seq === detailRefreshSeq && navigation === this._navigationSeq &&
            this.sameTicket(ticket, this.selectedTicket || this.selectedEpic)) this.ticketDetailRefreshError = message;
        return { ok: false, error };
      };
      this._checkingDetailKey = this.ticketKey(ticket);
      documentDirty = null;
      try {
        const unavailable = this.isServer(ticket) ? `${this.sourceName(ticket)} is offline. This ticket is read-only.`
          : 'The ticket folder is unavailable. Return to Tickets and tap Refresh.';
        if (!this.sourceAvailable(ticket)) return failed(unavailable);
        if (this.selectedEpic) await this.epicFetchDetail(ticket.id, { refreshing: true });
        else {
          void this.refreshDetailFields?.();
          await this.refreshSelectedTicket({ fresh });
        }
        if (!this.sourceAvailable(ticket)) return failed(unavailable);
        return { ok: true };
      } catch (e) {
        return failed('Could not refresh this ticket.', e.message);
      } finally {
        if (seq === detailRefreshSeq) this._checkingDetailKey = null;
      }
    },

    adoptTicketDetail(full) {
      const selected = this.selectedTicket;
      if (!this.sameTicket(selected, full)) return false;
      // A background read can update the editor, but it cannot approve a new version for Claim.
      if (this.isFolder(selected) && !this.detailLoading) full = { ...full, revision: selected.revision };
      if ((this.editing || this._editorSaves[this.ticketKey(full)]) && !this.reconcileCleanEditor(full)) return false;
      this.selectedTicket = full;
      return true;
    },

    refreshSelectedTicket({ fresh = false } = {}) {
      var selected = this.selectedTicket;
      if (!selected || !this.sourceAvailable(selected)) return;
      var detail = this._ticketDetailSeq;
      if (!fresh && detailFlight && detailFlight.detail === detail && this.sameTicket(detailFlight.selected, selected)) return detailFlight.promise;
      var flight = { selected, detail, promise: null };
      detailFlight = flight;
      flight.promise = this.ticketRead(async signal => {
        var mine = () => detailFlight === flight && !signal.aborted && !this._appDestroyed && detail === this._ticketDetailSeq &&
          this.sameTicket(this.selectedTicket, selected) && this.sourceAvailable(selected);
        const key = this.ticketKey(selected);
        if (this._editorSaves[key]?.pending) await this._waitEditorSaves(key);
        if (this._noteHasTail?.(key)) await this._noteWaitForTail(key);
        while (mine()) {
          // A queued board refresh includes its own exact read after it checks the source.
          if (!fresh && refreshAgain) return;
          const update = this._selectedTicketUpdateSeq;
          const ackVersion = this._editorAckVersion(key);
          const superseded = () => update !== this._selectedTicketUpdateSeq || ackVersion !== this._editorAckVersion(key);
          let full;
          try {
            full = await this.readTicketJSON(this.ticketURL(selected), signal, 'Failed to refresh ticket details',
              () => mine() && !superseded(), { cache: 'no-store' });
          } catch (e) {
            if (!mine()) return;
            if (superseded()) continue;
            if (this.boardScoped && e.status === 404 && this._claimKey !== key) {
              this.closeDetail();
              this.error = 'Historical ticket ' + selected.id + ' is missing. It may have been deleted.';
              return;
            }
            if (!(this.isSecondary(selected) && e.status === 404)) throw e;
            if (this.secondaryArchivedOmitted(selected.source) && this.secondarySlot(selected) < 0 && this._claimKey !== key) {
              this.closeDetail();
              return;
            }
            throw e;
          }
          if (!mine()) return;
          if (superseded()) continue;
          if (full?.id !== selected.id || !this.sameTicket(full, selected)) throw new Error('Invalid ticket detail');
          if (this._isPreMoveSnapshot(full)) return;
          if (selected.edit_revision && (!full.status || (this.editorCanEdit(full) && !this._validEditorTicket(key, full)))) {
            throw new Error('Incomplete ticket detail');
          }
          // Server cards omit history, so only this read shows that a run finished.
          if (this.isServer(full) && JSON.stringify(this.selectedTicket.history || []) !== JSON.stringify(full.history || [])) {
            this._costDirtyKey = key;
          }
          this.applyTicketUpdate(full, { openTerminal: false });
          if (!this.sameTicket(this.selectedTicket, selected)) return;
          if (!this.adoptTicketDetail(full)) this.selectedTicket.bot_actions = full.bot_actions;
          if (this.ticketDocumentError && this.ticketDescriptionLoaded()) this.ticketDocumentError = null;
          this.supersedeTicketHydration();
          this.scheduleBoardFlush();
          return;
        }
      }).finally(() => { if (detailFlight === flight) detailFlight = null; });
      return flight.promise;
    },

    // Hand the token to the server via /?token=, which validates it, sets the
    // HttpOnly kontora_token cookie, and redirects back with the query param
    // stripped. A redirect with no fragment inherits the requested fragment;
    // use the actual URL here because the initial route may not have run yet.
    // The bb frame signs in on its own path: the dashboard at / refuses frames.
    submitToken() {
      var t = (this.tokenInput || '').trim();
      if (this.pocketIDAuth || !t) return;
      const params = new URLSearchParams(location.search);
      params.set('token', t);
      const path = location.pathname === '/embed/bb' ? '/embed/bb' : '/';
      window.location.assign(path + '?' + params + (location.hash || ''));
    },

    async signOutPocketID() {
      if (!this.pocketIDAuth || this.needsAuth || this.pocketIDSigningOut) return;
      if (!this.settingsConfirmLeave({ action: 'sign-out' })) return;
      if (this.currentView === 'automations' && !this.automationsConfirmReplace()) return;
      this.pocketIDSigningOut = true;
      try {
        const response = await fetch('/auth/pocket-id/logout', {
          method: 'POST', mode: 'same-origin', redirect: 'error',
          // The document defaults to no-referrer, which can suppress Origin
          // on a POST. Logout requires the exact board origin.
          referrerPolicy: 'same-origin',
        });
        if (response.status !== 204) throw new Error('Sign-out failed');
        if (this.currentView === 'automations') this.automationsLeave();
        this.requireBoardSignIn();
      } catch {
        this.error = 'Could not sign out. Try again.';
      } finally {
        this.pocketIDSigningOut = false;
      }
    },

    _cssVar(name, styles) {
      var s = styles || getComputedStyle(document.documentElement);
      return 'rgb(' + s.getPropertyValue(name).trim() + ')';
    },

    // For the --st-* status hues, which are HSL triplets (the theme vars
    // _cssVar reads are RGB triplets).
    _cssHsl(name, styles) {
      var s = styles || getComputedStyle(document.documentElement);
      return 'hsl(' + s.getPropertyValue(name).trim() + ')';
    },

    updateFavicon() {
      const counts = this._statusCounts;

      var styles = getComputedStyle(document.documentElement);
      var v = (name) => this._cssVar(name, styles);
      var h = (name) => this._cssHsl(name, styles);
      let color, label;
      // A waiting agent outranks a running one: it is the only state that
      // needs the person at the keyboard, and an unfocused tab is where they
      // will see it.
      if (counts.needsInput > 0) {
        color = h('--st-review'); label = counts.needsInput + ' needs input';
      } else if (counts.in_progress > 0) {
        color = h('--st-progress'); label = counts.in_progress + ' running';
      } else if (counts.paused > 0) {
        color = h('--st-paused'); label = counts.paused + ' paused';
      } else if (counts.todo > 0) {
        color = v('--surface-600'); label = counts.todo + ' queued';
      } else if (counts.done > 0) {
        color = h('--st-done'); label = 'all done';
      } else {
        color = v('--surface-600'); label = null;
      }

      const machine = this.localMachineLabel();
      document.title = machine ? `${machine} · ${label || 'kontora'}` : label ? `(${label}) kontora` : 'kontora';
      const icon = document.querySelector('link[rel="icon"]');
      if (!icon) return;
      const probe = machine && document.getElementById('machine-favicon-color');
      let shape = `<circle cx='8' cy='8' r='7' fill='${color}'/>`;
      if (probe) {
        probe.dataset.pipeColor = this.localMachineHue();
        const hue = this._cssHsl('--pipe-h', getComputedStyle(probe));
        shape = `<rect width='16' height='16' rx='4' fill='${hue}'/>` +
          `<circle cx='8' cy='8' r='4.25' fill='${color}' stroke='${v('--surface-950')}' stroke-width='1.75'/>`;
      }
      icon.href = 'data:image/svg+xml,' + encodeURIComponent(`<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 16 16'>${shape}</svg>`);
    },

    // Finish time of a ticket that waits in HUMAN REVIEW: finished_at, when the
    // last stage run completed. The daemon derives it in every projection, so a
    // board card and an SSE update agree, and it stays put when the file is
    // edited later. A manual "send to review" runs no stage and has none, so
    // fall back to the file mtime and then to creation.
    // Returns '' for any other status.
    reviewFinishedAt(ticket) {
      if (!ticket || ticket.status !== 'human_review') return '';
      return ticket.finished_at || ticket.updated_at || ticket.created_at || '';
    },

    // Only the desktop board groups cards by state. The phone and palette sort by status.
    _sortColumn(list, statuses, desktop = false) {
      const sections = desktop && (statuses.includes('in_progress') ? COLUMN_SECTIONS.in_progress :
        statuses.includes('done') ? COLUMN_SECTIONS.done : null);
      const sectionRank = sections && new Map(sections.map(({ key }, i) => [key, i]));
      var ranked = statuses.length > 1;
      var isReview = statuses.length === 1 && statuses[0] === 'human_review';
      // Rank and timestamp per ticket rather than per comparison: a column of a
      // few hundred cards runs thousands of comparisons, and every one of them
      // was doing the status lookup and the reviewFinishedAt fallback again.
      var keys = new Map();
      for (var i = 0; i < list.length; i++) {
        var t = list[i];
        const state = sections ? cardStateKey(t, this) : '';
        const waiting = state === 'waiting';
        // Equal wait times still use the stored status as a tie-breaker.
        let rank = ranked ? this._inflightRank[t.status] ?? 99 : 0;
        if (state && !waiting) rank = sectionRank.get(state) ?? 99;
        const since = waiting ? Date.parse(t.waiting_since) : NaN;
        keys.set(t, {
          waiting,
          since: Number.isFinite(since) ? since : Infinity,
          rank: rank,
          time: isReview
            ? this.reviewFinishedAt(t)
            : (this.executionActive(t) && t.started_at ? t.started_at : (t.created_at || '')),
        });
      }
      return list.sort(function (a, b) {
        var ka = keys.get(a);
        var kb = keys.get(b);
        if (ka.waiting !== kb.waiting) return ka.waiting ? -1 : 1;
        if (ka.since !== kb.since) return ka.since < kb.since ? -1 : 1;
        if (ka.rank !== kb.rank) return ka.rank - kb.rank;
        if (ka.time !== kb.time) return ka.time > kb.time ? -1 : 1;
        if (a.title !== b.title) return a.title < b.title ? -1 : 1;
        if (a.id !== b.id) return a.id < b.id ? -1 : 1;
        return 0;
      });
    },

    ticketsByStatuses(statuses) {
      var list = Array.isArray(statuses) ? statuses : [statuses];
      var set = new Set(list);
      return this._sortColumn(this.tickets.filter(t => set.has(t.status)), list);
    },

    // Whether the content column is showing agent output: the live session
    // while a stage runs, or a finished stage's activity.
    logTabActive() {
      return this.outputTab() === 'session' || this.outputTab() === 'activity';
    },

    hasLiveTerminal(ticket) {
      return this.executionActive(ticket) && !this.isFolder(ticket) && !this.serverOffline(ticket) &&
        !ticket.graph_definition?.nodes?.some(node => node.id === ticket.stage && node.type === 'action');
    },

    // Whether the live terminal should be attached right now. The desktop
    // reads the session tab; mobile has its own tab state and must not depend
    // on a desktop-only value.
    terminalWanted() {
      return ['board', 'automations'].includes(this.currentView) && this.hasLiveTerminal(this.outputSubject()) && this.outputTab() === 'session';
    },

    showTerminalTab() {
      if (!this.selectedTicket || this.isFolder(this.selectedTicket) || this.serverOffline(this.selectedTicket)) return false;
      if (this.executionActive(this.selectedTicket)) return true;
      if (this.selectedTicket.history?.length > 0) return true;
      return false;
    },

    terminalTabLabel() {
      if (this.executionActive(this.selectedTicket)) return 'terminal';
      return 'logs';
    },

    // Running tickets can show summaries and outcome reasons from earlier stages.
    showSummaryTab() {
      var t = this.selectedTicket;
      if (!t) return false;
      return !!(t.final_summary || t.summary || t.last_error || this.summaryBlocker || (t._outputsPending && t.outputs_revision)) ||
        (t.history || []).some(e => e.summary || e.outcome_reason || (['blocked', 'waiting'].includes(e.run_outcome) && e.next_step)) ||
        this.ticketDeliverables(t).length > 0;
    },

    showReviewWorktree() {
      return this.selectedTicket?.status === 'human_review' && !this.isFolder(this.selectedTicket) && !this.serverOffline(this.selectedTicket);
    },

    showDiffTab() {
      const t = this.selectedTicket;
      return !this.isFolder(t) && !this.serverOffline(t) && (!!t?.branch || this.showReviewWorktree() ||
        !!t?.history?.some(h => !h.imported && h.review?.id));
    },

    // Board entries omit detail-only data: keeping the body and notes would
    // pin the full text in memory, and Run reviews saved settings from detail.
    boardEntry(ticket) {
      var { body, notes, description, description_tail, edit_revision, document_deferred, note_count, run_preview, bot_actions, _outputsPending, ...rest } = ticket;
      return rest;
    },

    _mergeDetailProjection(previous, update) {
      var merged = { ...update };
      ['body', 'description', 'description_tail', 'edit_revision'].forEach(key => {
        if (key in previous) merged[key] = previous[key];
      });
      if (previous.document_deferred && !this.ticketDescriptionLoaded(update)) {
        merged.document_deferred = true;
        merged.note_count = update.note_count ?? update.notes?.filter(note => !note.parent_id).length ?? previous.note_count;
      }
      if (!('bot_actions' in update) && 'bot_actions' in previous) merged.bot_actions = previous.bot_actions;
      // A secondary revision authorizes Claim of the displayed document, not an unseen SSE update.
      if (this.isFolder(previous)) merged.revision = previous.revision;
      return merged;
    },

    applyTicketUpdate(ticket, outputOptions) {
      if (this.boardScoped && !outputOptions?.optimisticMove) {
        for (const column of this.patchScopedBoardRow(ticket)) patchedColumns.add(column);
      }
      if (this.isSecondary(ticket)) {
        const previous = this.isServer(ticket) && this.sameTicket(this.selectedTicket, ticket) ? this.selectedTicket : null;
        const cardOnly = this.isServer(ticket) && outputOptions?.fromEvent;
        this.applySecondaryUpdate(ticket, { cardOnly });
        if (this.isServer(ticket) && this.initModal && !this.initSubmitting) void this.refreshInitContext(ticket);
        if (cardOnly) {
          // Server cards omit history, notes and text. Keep the active run until
          // the exact read can select the completed transcript.
          if (previous && !this.detailLoading) void this.reloadTicketDetail();
        } else if (previous) {
          this._reconcileWorkflowReleaseReceipts?.(ticket);
          this.reconcileChanges(this.changesOwner(previous), this.activeTab === 'summary' && ticket.summary !== previous.summary);
          this.reconcileOutput(previous, outputOptions);
        }
        return;
      }
      if (!outputOptions?.optimisticMove) this.epicObserveTicket?.(ticket);
      this._reconcileWorkflowReleaseReceipts?.(ticket);
      if (!outputOptions?.optimisticMove) this._touchTicket(ticket);
      this._noteReconcileTicket?.(ticket);
      this.refreshInitContext(ticket.id);
      var output = this.outputSubject();
      var previousOutput = output ? { ...output } : null;
      if (this.selectedEpic?.id === ticket.id) {
        this._epicUpdateSeq++;
        var detail = this._epicDetail;
        this.selectedEpic = Object.assign({}, detail, ticket, { body: detail?.body,
          description: detail?.description, description_tail: detail?.description_tail, history: ticket.history,
          last_error: ticket.last_error, last_log: ticket.last_log });
        if (this._epicDetail) this._epicDetail = this.selectedEpic;
      }
      if (this.sameTicket(this.selectedTicket, ticket)) this._selectedTicketUpdateSeq++;
      if (ticket.status === 'archived') {
        // Archived tickets are hidden from the board: drop them from client
        // state and close the detail panel if the archived ticket was selected.
        this.tickets = this.tickets.filter(t => t.id !== ticket.id);
        if (this.currentView === 'archive') this.archivePatchRow(ticket);
        if (this.sameTicket(this.selectedTicket, ticket)) {
          // The Archive view is where an archived ticket belongs, so its own
          // overlay stays open and takes the update. Any other open page is the
          // board's, which cannot hold a ticket the board no longer lists.
          if (this.archiveDetailOpen()) {
            // broadcastTicketUpdate strips the body from the event, so the copy
            // the overlay fetched has to survive the swap.
            const previousOwner = this.changesOwner(this.selectedTicket);
            this.selectedTicket = this._mergeDetailProjection(this.selectedTicket, ticket);
            this.reconcileChanges(previousOwner);
          } else {
            this.closeDetail();
          }
        }
      } else {
        // A visible Archive row can be removed before its membership event arrives.
        if (this.currentView === 'archive') this.archiveDropRow(ticket.id);
        const idx = this.tickets.findIndex(t => t.id === ticket.id);
        if (idx >= 0) {
          this.tickets[idx] = this.boardEntry(ticket);
        } else if (!this.boardScoped) {
          this.tickets.push(this.boardEntry(ticket));
        }
        // A child finishing broadcasts the child, not the epic above it, so an
        // open tree would sit on what the detail fetch left behind. Patch the
        // one row rather than re-fetch the parent on every sub-ticket update.
        // The event carries every field the daemon built the row from, so the
        // stage position and the wall bounds are recomputed rather than left
        // stale beside a stage name that has moved on.
        var kids = this.selectedTicket?.children;
        if (kids && !this.isSecondary(this.selectedTicket) && ticket.parent?.id === this.selectedTicket.id) {
          var ci = kids.findIndex(function (c) { return c.id === ticket.id; });
          if (ci >= 0) Object.assign(kids[ci], this.childRowFromEvent(ticket));
        }
        if (this.sameTicket(this.selectedTicket, ticket)) {
          var prevSummary = this.selectedTicket.summary;
          var previousOwner = this.changesOwner(this.selectedTicket);
          if (this.editing && !this.editorCanEdit(ticket)) {
            this.closeAgentPickerHost('edit');
            this.flushEditSave();
            this.editing = false;
            this.editingBody = false;
          }
          if (this.editing) {
            Object.assign(this.selectedTicket, this.liveWaitFields(ticket), this.changesRefs(ticket));
            this.selectedTicket.created_at = ticket.created_at;
            this.selectedTicket.pipeline = ticket.pipeline;
            this.selectedTicket.template = ticket.template;
            this.selectedTicket.inputs = ticket.inputs;
            this.selectedTicket.status = ticket.status;
            this.selectedTicket.execution_active = ticket.execution_active;
            this.selectedTicket.claimed_by = ticket.claimed_by;
            this.selectedTicket.blockers = ticket.blockers;
            this.selectedTicket.ready = ticket.ready;
            this.selectedTicket.deps = ticket.deps;
            this.selectedTicket.links = ticket.links;
            this.selectedTicket.blocks = ticket.blocks;
            this.selectedTicket.kind = ticket.kind;
            this.selectedTicket.epic_execution = ticket.epic_execution;
            this.selectedTicket.epic_child = ticket.epic_child;
            this.selectedTicket.parent = ticket.parent;
            this.selectedTicket.stage = ticket.stage;
            this.selectedTicket.attempt = ticket.attempt;
            this.selectedTicket.graph_definition = ticket.graph_definition;
            this.selectedTicket.graph_execution = ticket.graph_execution;
            this.selectedTicket.workflow_card_progress = ticket.workflow_card_progress;
            this.selectedTicket.plugin_release = ticket.plugin_release;
            this.selectedTicket._pluginReleaseExpiresAt = ticket._pluginReleaseExpiresAt;
            this.selectedTicket._graphDetailPending = ticket._graphDetailPending;
            this.selectedTicket.last_error = ticket.last_error;
            this.selectedTicket.pause_hint = ticket.pause_hint;
            this.selectedTicket.can_control = ticket.can_control;
            this.selectedTicket.invocation_id = ticket.invocation_id;
            this.selectedTicket.started_at = ticket.started_at;
            this.selectedTicket.finished_at = ticket.finished_at;
            // A schedule set or cleared by the CLI, by another browser, or by
            // the daemon's own promotion has to reach the panel's controls even
            // while the body is being typed into. It is not an edited field.
            this.selectedTicket.scheduled_at = ticket.scheduled_at;
            // The notes tab reads the same ticket, so a note arriving from
            // `kontora note` or a daemon pause has to land even while the body
            // is being typed into. Notes are not an edited field.
            this.selectedTicket.notes = ticket.notes;
            this.selectedTicket.history = ticket.history;
            this.selectedTicket.outputs_revision = ticket.outputs_revision;
            this.selectedTicket._outputsPending = ticket._outputsPending;
          } else {
            this.selectedTicket = this._mergeDetailProjection(this.selectedTicket, ticket);
          }
          if (this.runConfirmOpen && this.sameTicket(ticket, this.runConfirmTarget()) && !this.lifecycleCanQueueSaved(ticket)) this.closeRunConfirm(false);
          if ((this.logTabActive() && !this.showTerminalTab()) ||
              (this.activeTab === 'summary' && !this.showSummaryTab()) ||
              (this.activeTab === 'workflow' && !this.showWorkflowGraph(this.selectedTicket))) {
            this.activeTab = 'ticket';
            // A status update can reveal Description but must not reopen an editor.
            if (!this.isMobile && !this.detailLoading) this._activateTicketPane('ticket', { edit: false });
          }
          // A stage that just wrote a new summary usually also committed, so
          // the open summary tab re-reads the commit list.
          this.reconcileChanges(previousOwner, this.activeTab === 'summary' && ticket.summary !== prevSummary);
        }
      }
      if (this.createForm.parent === ticket.id && !this.createSubmitting) this.syncCreateInheritedDefaults();
      if (this.sameTicket(previousOutput, ticket)) this.reconcileOutput(previousOutput, outputOptions);
    },

    queueTicketUpdate(ticket, outputOptions) {
      if (this.boardScoped) this.ticketLookupRefresh?.(ticket);
      if (this.isSecondary(ticket) && !this.acceptSecondaryEvent(ticket)) return;
      const selected = this.selectedTicket;
      if (outputOptions?.fromEvent && !this.isServer(ticket) && this.sameTicket(selected, ticket)) {
        // A primary update omits notes when the last one was deleted.
        if (selected.document_deferred && !ticket.notes) ticket.notes = [];
        if (selected.outputs_revision !== ticket.outputs_revision || selected._outputsPending) {
          ticket._outputsPending = true;
        } else if (ticket.outputs_revision) {
          ticket.history = keepReportedOutputs(selected.history, ticket.history);
          keepWaitOutputs(selected.graph_execution, ticket.graph_execution);
        }
      }
      if (this.sameTicket(this.selectedTicket, ticket) && !this.isFolder(ticket)) {
        // Server cards omit history.
        const runs = t => JSON.stringify([t.status, this.executionActive(t), this.isServer(t) ? null : t.history || []]);
        if (runs(this.selectedTicket) !== runs(ticket)) this._costDirtyKey = this.ticketKey(ticket);
      }
      this._markTicketRelationsDirty(ticket);
      this.applyTicketUpdate(ticket, outputOptions);
      this.scheduleBoardFlush({ patched: !outputOptions?.optimisticMove });
      // Initial hydration and active detail reads already retry when an event overtakes them.
      if (!outputOptions?.fromEvent || this.isServer(ticket) || this.detailLoading || this.archiveDetailLoading) return;
      const visible = this.selectedTicket || this.selectedEpic;
      if (!this.sameTicket(visible, ticket)) return;
      if (ticket._outputsPending) {
        void this.reloadTicketDetail({ includeArchive: true });
      } else if (!refreshFlight && this.currentView === 'board' && this.ticketDescriptionLoaded(visible) && !this.ticketDescriptionLoaded(ticket)) {
        const key = this.ticketKey(visible);
        const reading = this.selectedEpic ? this._checkingDetailKey === key :
          detailFlight?.detail === this._ticketDetailSeq && this.sameTicket(detailFlight?.selected, visible);
        if (!reading) documentDirty = { key, detail: this._ticketDetailSeq };
      }
    },

    // A patched flush repaints only the columns the events patched; the board
    // query it invalidates repaints every column when it returns.
    scheduleBoardFlush({ patched = false } = {}) {
      boardFlushGeneration++;
      if (!patched) repaintEvery = true;
      this._boardDirty = true;
      if (this.boardScoped) this.invalidateBoardQuery();
      if (this._boardRaf !== null || this._appDestroyed) return;
      this._boardRaf = requestAnimationFrame(() => this.flushTicketUpdates());
    },

    flushTicketUpdates() {
      if (this._boardRaf !== null) cancelAnimationFrame(this._boardRaf);
      this._boardRaf = null;
      if (this._dragging || this._appDestroyed) return;
      const only = repaintEvery ? null : patchedColumns;
      patchedColumns = new Set();
      repaintEvery = false;
      var key = this.ticketKey(this.selectedTicket);
      if (key && this._costDirtyKey === key && !this.isFolder(this.selectedTicket)) this.fetchTicketCost(key);
      this._costDirtyKey = null;
      this._boardDirty = false;
      this._flushTicketRelations();
      if (this.boardScoped) this._renderScopedColumns(only);
      else {
        this.recomputeBoard();
        this.updateFavicon();
        if (this.paletteOpen) this.recomputePalette();
      }
    },

    _flushTicketRelations() {
      const selected = this.selectedTicket;
      const key = this.ticketKey(selected);
      const refreshChain = key && this._chainDirtyKey === key;
      const refreshDependencies = key && dependencyDirtyKey === key;
      this._chainDirtyKey = null;
      dependencyDirtyKey = null;
      if (refreshChain) this.fetchChain(selected.id);
      const refreshDocument = documentDirty && !refreshFlight && !globalThis.document?.hidden && this.currentView === 'board' &&
        documentDirty.key === this.ticketKey(selected || this.selectedEpic) && documentDirty.detail === this._ticketDetailSeq;
      if (refreshDependencies || refreshDocument) void this.reloadTicketDetail();
      if (reviewDirtyID && !refreshFlight && !globalThis.document?.hidden) {
        if (this.ticketKey(this.reviewQueueTicket) === reviewDirtyID) void this.reviewQueueRecheck();
        reviewDirtyID = null;
      }
    },

    _markTicketRelationsDirty(ticket) {
      if (!refreshFlight && this.reviewQueuePhase === 'ready' && this.sameTicket(this.reviewQueueTicket, ticket)) {
        reviewDirtyID = this.ticketKey(ticket);
      }
      const selected = this.selectedTicket;
      if (!selected || this.isSecondary(selected) || this.isServer(ticket)) return;
      const key = this.ticketKey(selected);
      const affectsDependency = !this.sameTicket(selected, ticket) &&
        (selected.deps || []).some(ref => this._dependencyTouchedBy(ref, ticket));
      if (affectsDependency) {
        // The prerequisite's event does not update this ticket's resolved deps,
        // blockers or readiness. Invalidate reads already in flight, even if
        // the chain has not loaded or its nodes were capped.
        ++this._selectedTicketUpdateSeq;
        dependencyDirtyKey = key;
      }
      if (affectsDependency || (this._chainDirtyKey !== key && this._chainTouchedBy([ticket]))) this._chainDirtyKey = key;
    },

    _dependencyTouchedBy(ref, ticket) {
      // A primary ticket can shadow any external match. A secondary namesake
      // cannot displace a resolved primary one, but can make an external match ambiguous.
      return (ref.id || ref) === ticket.id &&
        (!this.isSecondary(ticket) || !ref.status || this.isSecondary(ref));
    },

    // Refetch the dependency chain: a single change can move the holder and
    // change the verdict. A ticket that adds an edge to a known node can become
    // a downstream node even if it isn't in the current chain.
    _chainTouchedBy(pending) {
      if (!this.chain || !this.selectedTicket || this.isSecondary(this.selectedTicket)) return false;
      var nodes = this.chain.nodes || [];
      var ids = new Set(nodes.map(function (n) { return n.id; }));
      return pending.some(t => {
        if (nodes.some(n => n.direction === 'upstream' ? this._dependencyTouchedBy(n, t) : this.sameTicket(n, t))) return true;
        if (this.isSecondary(t)) return false;
        return (t.deps || []).some(function (d) { return ids.has(d.id || d); });
      });
    },

    _disconnectSSE() {
      ++streamGeneration;
      clearOpenWait();
      clearTimeout(this._sseReconnect);
      this._sseReconnect = null;
      this.daemonConnected = false;
      if (!this._eventSource) return;
      if (!this.loading && !this._appDestroyed) {
        this.pluginStaleCommand?.();
        this.pluginCatalogStale?.();
        for (const owner of Object.keys(this.pluginPeers || {})) this.pluginPeerDisconnected(owner);
      }
      this._eventSource.close();
      this._eventSource = null;
      // The stream can miss the event that enables the Plannotator button again.
      this.plannotatorInFlight = {};
      plannotatorStarts.clear();
    },

    connectSSE({ restored = false, after } = {}) {
      if (pageHidden || this._appDestroyed || this.needsAuth) return;
      this._disconnectSSE();
      const generation = streamGeneration;
      const current = () => generation === streamGeneration && !this.needsAuth && !this._appDestroyed;
      const es = new EventSource(after ? '/api/events?startup=1&after=' + encodeURIComponent(after) : '/api/events');
      this._eventSource = es;
      const fallback = () => {
        if (!current() || openWaitTimer === null) return;
        discardStartupReads();
        clearOpenWait();
        if (initialSnapshot) this._releaseInitialSnapshot();
        else void this.resyncTickets();
      };
      if (initialSnapshot || restored) openWaitTimer = setTimeout(() => {
        fallback();
        // Never apply delayed replay frames over a newer fallback snapshot.
        if (after && current()) this.connectSSE();
      }, SSE_OPEN_WAIT_MS);
      const on = (type, fn) => es.addEventListener(type, event => {
        if (!current()) return;
        if (type !== 'caught_up' && type !== 'open' && type !== 'activity_updated') discardStartupReads();
        fn(event);
      });
      if (after) on('reset', () => {
        this.invalidateConfigReads();
        this._runOwnerIdentityStale = true;
        if (initialSnapshot) needFreshConfig = true;
        this.connectSSE();
      });
      on(after ? 'caught_up' : 'open', () => {
        clearOpenWait();
        this.daemonConnected = true;
        this._ticketOffline = false;
        // Invalidate pre-reconnect reads before starting the archive refresh.
        if (!initialSnapshot) ++this._selectedTicketUpdateSeq;
        if (this.currentView === 'archive') {
          this.archiveLoad();
          this.archiveReconnectDetail();
        }
        // The first open only releases the board snapshot. Startup reads the
        // background resources after the board.
        if (initialSnapshot) this._releaseInitialSnapshot();
        else {
          this.companionRefresh();
          this.automationsRefresh();
          void this.botsRefreshActivity?.();
          this.assistantChatUpdated?.({ bots: false });
          if (!this.loading) {
            void this.pluginLoadCatalog?.(true);
            for (const owner of Object.keys(this.pluginPeers || {})) this.pluginRefresh(owner, {});
          }
          // A reconnect may reach a daemon with a different instance name.
          this.invalidateConfigReads();
          void this.invalidateOwnerConfig?.();
          void this.refreshTransferCapabilities?.(this.ticketSources);
          this._runOwnerIdentityStale = true;
          this.now = Date.now();
          if (this.boardScoped) this.ticketLookupRefresh?.();
          else this.scheduleBoardFlush();
          resumeFlight = this.resyncTickets();
          if (!this.loading) void this.whatsNewLoad?.();
          this._settingsRefreshForm();
        }
      });
      on('automations_updated', () => {
        this.automationsRefresh();
        void this.botsRefreshActivity?.();
        this._assistantChatUpdate++;
      });
      on('assistant_chat_updated', () => this.assistantChatUpdated?.());
      on('companion_updated', () => { this.companionRefresh(); });
      on('ticket_sources_changed', () => {
        boardFlushGeneration++;
        if (this.boardScoped) this.ticketLookupRefresh?.();
        // This event replaces the card events after a server reconnects or many cards change.
        const serverDetail = this.isServer(this.selectedTicket || this.selectedEpic);
        if (serverDetail) ++this._selectedTicketUpdateSeq;
        if (this.boardScoped && this.scopedBoardPlan()) {
          this.invalidateBoardQuery({ sourcesChanged: true });
          if (!this.ticketSourcesLoaded || this.hasServerSources()) {
            this.scheduleBoardActivityRefresh({ ticketEvent: true });
          }
          if (serverDetail && !this.detailLoading) void this.reloadTicketDetail();
        } else this.resyncTickets();
      });
      on('ticket_bot_actions_updated', e => {
        const selected = this.selectedTicket || this.selectedEpic;
        if (!selected || this.isSecondary(selected) || selected.id !== JSON.parse(e.data).id) return;
        ++this._selectedTicketUpdateSeq;
        if (this.currentView === 'archive') void this.refreshSelectedTicket({ fresh: true })?.catch(() => {});
        else void this.reloadTicketDetail({ fresh: true });
      });
      on('plugins_updated', e => {
        if (this.loading) return;
        let change;
        try { change = JSON.parse(e.data); } catch { /* Refresh the catalog for an unreadable scope. */ }
        this.pluginRefresh?.('primary', change);
      });
      for (const type of ['server_plugins_connected', 'server_plugins_disconnected', 'server_plugins_updated']) {
        on(type, e => {
          const { source, change } = JSON.parse(e.data);
          if (!this.pluginPeers?.[source] || !this.isServer({ source })) return;
          if (type === 'server_plugins_disconnected') this.pluginPeerDisconnected(source);
          else this.pluginRefresh(source, type === 'server_plugins_updated' ? change : {});
        });
      }
      on('ticket_updated', (e) => {
        const ticket = stampPluginRelease(JSON.parse(e.data));
        this.pluginTicketChanged?.(ticket.id);
        this.queueTicketUpdate(ticket, { fromEvent: true });
        if (this.sameTicket(this.selectedTicket, ticket)) void this.refreshDetailFields?.();
        this.scheduleBoardActivityRefresh({ ticketEvent: true });
      });
      on('server_ticket_invalidated', e => {
        const ticket = JSON.parse(e.data);
        if (!this.isServer(ticket) || !ticket.id) return;
        this.pluginTicketChanged?.(ticket.id, ticket.source);
        this._touchTicket(ticket);
        if (!this.sameTicket(this.selectedTicket, ticket)) return;
        ++this._selectedTicketUpdateSeq;
        // An unscoped detail refresh would add the epic to the card list.
        if (this.boardScoped && !this.detailLoading) void this.reloadTicketDetail();
      });
      on('secondary_ticket_updated', (e) => {
        var payload = JSON.parse(e.data);
        var ticket = stampPluginRelease(payload.ticket || payload);
        this.queueTicketUpdate(ticket, { fromEvent: true });
        if (this.isServer(ticket)) {
          this.pluginTicketChanged?.(ticket.id, ticket.source);
          this.scheduleBoardActivityRefresh({ ticketEvent: true });
        }
      });
      on('secondary_ticket_deleted', (e) => {
        var payload = JSON.parse(e.data);
        var ticket = payload.ticket || payload;
        this._markTicketRelationsDirty(ticket);
        if (this.boardScoped) this.ticketLookupRefresh?.(ticket);
        this.deleteSecondaryTicket(ticket);
        if (this.isServer(ticket)) {
          this.pluginTicketChanged?.(ticket.id, ticket.source);
          if (this.initModal && this.initForm.ticketId === this.ticketKey(ticket)) this.closeInitModal();
          else this.refreshInitContext(ticket);
          this.scheduleBoardActivityRefresh({ ticketEvent: true });
        }
        this._flushTicketRelations();
        if (this.paletteOpen) this.recomputePalette();
      });
      on('ticket_restored', e => {
        const { id } = JSON.parse(e.data);
        this._touchTicket({ id });
        this.pluginTicketChanged?.(id);
        this.archiveDropRow(id, true);
      });
      on('ticket_deleted', (e) => {
        const ticket = JSON.parse(e.data);
        this.pluginTicketChanged?.(ticket.id);
        this._touchTicket(ticket);
        if (this.boardScoped) this.ticketLookupRefresh?.(ticket);
        const wasSelected = this.sameTicket(this.selectedTicket, ticket);
        this.tickets = this.tickets.filter(t => t.id !== ticket.id);
        this.archiveDropRow(ticket.id, ticket.status === 'archived');
        this.epicObserveTicket?.({ id: ticket.id });
        if (this.initModal && this.initForm.ticketId === ticket.id) this.closeInitModal();
        else this.refreshInitContext(ticket.id);
        if (this.createForm.parent === ticket.id && !this.createSubmitting) this.syncCreateInheritedDefaults();
        if (wasSelected && this._claimKey !== ticket.id) {
          this.closeDetail();
          this.error = 'Historical ticket ' + ticket.id + ' is missing. It may have been deleted.';
        } else {
          // A deleted prerequisite or dependent can change the chain's holder and verdict.
          this._markTicketRelationsDirty(ticket);
          this._flushTicketRelations();
        }
        this.scheduleBoardFlush();
        this.scheduleBoardActivityRefresh({ ticketEvent: true });
      });
      on('activity_updated', e => this.activityUpdated(JSON.parse(e.data).id));
      on('terminal_ready', (e) => {
        const ticket = JSON.parse(e.data);
        this.outputReady(this.ticketKey(ticket));
      });
      on('server_config_reloaded', e => {
        const { source } = JSON.parse(e.data);
        if (this.isServer({ source })) {
          void this.invalidateOwnerConfig(source);
          void this.refreshTransferCapabilities?.(this.ticketSources);
          this.pluginRefresh?.(source, {});
        }
      });
      on('config_reloaded', () => {
        if (!this.loading) void this.pluginLoadCatalog?.();
        this.scheduleBoardActivityRefresh();
        this._assistantRefreshConfig();
        this.companionRefresh();
        void this.botsRefreshActivity?.();
        this.invalidateConfigReads();
        this._runOwnerIdentityStale = true;
        ++this._selectedTicketUpdateSeq;
        if (this.boardScoped) {
          this.invalidateBoardQuery();
          this.ticketLookupRefresh?.();
        }
        if (initialSnapshot) readStartupConfig(this);
        else if (isPluginWaitKind(this.selectedTicket?.graph_execution?.wait?.kind)) void this.resyncTickets();
        else this.refreshConfigCache();
        this._settingsRefreshForm();
      });
      on('plannotator_started', (e) => {
        const payload = JSON.parse(e.data);
        if (payload.ticket_id) {
          // The entry a local start already made names which pass it is; the
          // event does not say, so it must not overwrite that.
          const start = plannotatorStarts.get(payload.ticket_id);
          if (start) start.confirmed = true;
          if (!Object.hasOwn(this.plannotatorInFlight, payload.ticket_id)) {
            this.plannotatorInFlight = { ...this.plannotatorInFlight, [payload.ticket_id]: 'Plannotator' };
          }
        }
      });
      on('plannotator_finished', (e) => {
        const payload = JSON.parse(e.data);
        const label = Object.hasOwn(this.plannotatorInFlight, payload.ticket_id) ? this.plannotatorInFlight[payload.ticket_id] : 'Plannotator';
        if (payload.ticket_id) {
          delete this.plannotatorInFlight[payload.ticket_id];
          plannotatorStarts.delete(payload.ticket_id);
        }
        if (payload.outcome === 'error') {
          this.error = label + ' failed' + (payload.message ? ': ' + payload.message : '');
        }
      });
      es.onerror = async () => {
        if (!current()) return;
        fallback();
        this._disconnectSSE();
        const disconnected = streamGeneration;
        const canRetry = () => disconnected === streamGeneration && !this.needsAuth && !this._appDestroyed;
        this.companionDisconnected = true;
        this.companionError = 'Disconnected. Attention may be stale until the daemon reconnects.';
        if (this.pocketIDAuth) {
          // EventSource does not expose the HTTP status. A dropped connection
          // is not evidence that the session expired.
          try {
            await this.ticketRead(async signal => {
              const response = await fetch('/api/config', { signal, cache: 'no-store' });
              if (canRetry() && !signal.aborted && response.status === 401) this.requireBoardSignIn(response);
            });
          } catch { /* Offline or timed out: keep the usual reconnect path. */ }
        }
        if (canRetry()) this._sseReconnect = setTimeout(() => { if (canRetry()) this.connectSSE(); }, 3000);
      };
    },

    startPlannotatorReview(ticket) {
      return this.startPlannotator(ticket, 'plannotator-review', 'Plannotator review');
    },

    startPlannotatorAnnotate(ticket) {
      return this.startPlannotator(ticket, 'plannotator-annotate', 'Ticket annotation');
    },

    startPlannotator(ticket, endpoint) {
      return this.dispatchLifecycle(this.ticketKey(ticket), this.lifecycleFromEndpoint(ticket, endpoint));
    },

    async _startPlannotatorTransport(ticket, endpoint, label) {
      if (this.isSecondary(ticket) || !this.ticketCanControl(ticket)) return { outcome: 'refused' };
      const id = ticket.id;
      if (Object.hasOwn(this.plannotatorInFlight, id)) return { outcome: 'busy' };
      // Optimistically reflect in-flight state; the SSE event confirms it. The
      // label is kept so a failure names the pass that failed.
      const start = { confirmed: false, uncertain: false };
      plannotatorStarts.set(id, start);
      this.plannotatorInFlight = { ...this.plannotatorInFlight, [id]: label };
      this.error = null;
      try {
        const res = await fetch('/api/tickets/' + id + '/' + endpoint, { method: 'POST' });
        this.checkTicketWriteAuth(res);
        if (!res.ok) {
          if (plannotatorStarts.get(id) === start && !start.confirmed) {
            delete this.plannotatorInFlight[id];
            plannotatorStarts.delete(id);
          }
          const data = await res.json().catch(() => ({}));
          if (res.status === 409) {
            this.error = data.error || (label + ' cannot start in this state');
          } else if (res.status === 500) {
            this.error = data.error || ('Failed to start ' + label.toLowerCase());
          } else {
            this.error = data.error || (label + ' failed (' + res.status + ')');
          }
          return { outcome: 'failed', error: this.error };
        }
        return { outcome: 'success' };
      } catch (e) {
        // The host may have started the session. Refresh without replaying;
        // a confirmed SSE session must retain ownership.
        start.uncertain = true;
        const error = this.error = label + ' result uncertain: ' + e.message;
        await this._reconcilePlannotatorStart(id, start);
        return { outcome: 'uncertain', error };
      }
    },

    async _reconcilePlannotatorStart(id, start) {
      if (!start.uncertain || start.reading) return;
      start.reading = true;
      try {
        const checked = await this._lifecycleRefresh(id);
        if (checked && plannotatorStarts.get(id) === start && !start.confirmed) {
          delete this.plannotatorInFlight[id];
          plannotatorStarts.delete(id);
        }
      } finally {
        start.reading = false;
      }
    },

    // canAnnotateTicket reads the daemon's own answer. The rules (an open ticket,
    // no annotation run already pending) live in the daemon, so a button here can
    // never offer a pass it refuses.
    canAnnotateTicket(ticket) {
      return !!ticket?.can_annotate;
    },

    isGraphTicket(t) {
      return !!(t?.graph_definition || t?.graph_execution);
    },

    workflowWaiting(t) {
      return t?.status === 'paused' && !!t.graph_execution?.wait;
    },

    workflowStatusLabel(t) {
      return this.workflowWaiting(t) ? 'Waiting' : this.statusLabel(t?.status);
    },

    workflowWaitText(w, label = 'Waiting') {
      if (!w) return '';
      const lines = [label + ': ' + w.kind + ' · ' + w.id + ' · phase ' + w.phase + (w.disarmed ? ' · disarmed' : ''),
        'visit: ' + (w.visit_id || '') + ' · invocation: ' + (w.invocation_id || '') + ' · polls: ' + (w.poll_count || 0)];
      for (const key of ['until', 'deadline', 'next_poll']) {
        if (w[key] && !w[key].startsWith('0001-')) lines.push(key.replaceAll('_', ' ') + ': ' + w[key]);
      }
      if (w.poll) lines.push('poll interval: ' + (w.poll / 1e9) + 's');
      const [summary, output] = workflowWaitOutput(w);
      if (summary) lines.push('summary: ' + summary);
      if (w.probe_error) lines.push('probe error: ' + w.probe_error);
      if (output) lines.push('output: ' + output);
      for (const key of ['command', 'next', 'log_path', 'repository', 'branch', 'environment', 'required_commit']) {
        if (w[key]) lines.push(key + ': ' + w[key]);
      }
      if (w.output_truncated) lines.push('output truncated');
      if (w.receipt) lines.push('receipt: ' + w.receipt.id + ' · request ' + w.receipt.request_id + ' · ' + w.receipt.reason + ' · commit ' + (w.receipt.commit || '') + ' · accepted ' + w.receipt.accepted_at);
      return lines.join('\n');
    },

    workflowWaitRetry(t) {
      if (!this.workflowWaiting(t) || !t.graph_execution.wait.disarmed) return null;
      return t.graph_execution.wait.phase === 'ready'
        ? { label: 'Resume visit', message: 'Resume visit. Retry queues this visit now.' }
        : { label: 'Rearm wait', message: 'The wait is disarmed. Inspect its diagnostics before you select Rearm wait. Retry does not release the wait.' };
    },

    workflowReleaseCommand(t) {
      const x = t.graph_execution, w = x.wait;
      if (w.kind === 'deployment') return 'kontora release --repo ' + quoteShellArg(w.worktree) + ' --environment ' + quoteShellArg(w.environment) + ' --rev <full-deployed-commit> --event-id <unique-id>';
      return 'kontora release ' + t.id + ' --execution-id ' + x.execution_id + ' --wait-id ' + w.id + ' --revision ' + x.revision + ' --request-id <unique-id> --reason <reason>';
    },

    workflowReleaseInstructions(t) {
      const x = t?.graph_execution, w = x?.wait;
      if (!this.workflowWaiting(t)) return '';
      if (w.disarmed) return this.workflowWaitRetry(t).message;
      const run = this.isServer(t) ? 'On ' + this.sourceName(t) + ', run: ' : '';
      if (w.kind === 'human') {
        if (t._graphDetailPending) return 'Refresh and inspect the current wait before releasing it.';
        if (!Number.isSafeInteger(x.revision)) return 'Use the CLI to inspect the exact revision before releasing this wait.';
        if (w.phase !== 'pending' || t.invocation_id || w.invocation_id) return 'This wait is not ready for release. Inspect its diagnostics.';
        return run + this.workflowReleaseCommand(t);
      }
      if (w.kind === 'deployment') return 'Report the actual full deployed commit (required: ' + w.required_commit + '): ' + run + this.workflowReleaseCommand(t);
      if (isPluginWaitKind(w.kind)) return pluginWaitDescription;
      return 'The daemon resumes this visit automatically when the timer or check is satisfied, or its deadline expires.';
    },

    workflowPluginReleaseIdentity(t) {
      const x = t?.graph_execution, w = x?.wait;
      const config = this.ownerConfig(t);
      if (this.isFolder(t) || !this.ticketCanControl(t) || !this.workflowWaiting(t) || this.executionActive(t) ||
          !t.claimed_by || t.claimed_by !== config?.instance_name || t.invocation_id ||
          !isPluginWaitKind(w.kind) || w.phase !== 'pending' || w.disarmed || w.receipt || w.invocation_id ||
          !x.execution_id || !w.id || w.execution_id !== x.execution_id || w.visit_id !== x.visit_id ||
          w.node_id !== x.current_node || w.node_id !== t.stage || !Number.isSafeInteger(x.revision) || x.revision < 0) return '';
      const { plugin_release: release, _pluginReleaseExpiresAt: expiresAt } = t;
      if (!Number.isSafeInteger(release?.config_revision) || release.config_revision !== config.revision ||
          !Number.isFinite(expiresAt) || expiresAt <= performance.now() ||
          !Number.isFinite(Date.parse(w.deadline)) || w.deadline.startsWith('0001-')) return '';
      return JSON.stringify([x.execution_id, w.id, x.revision, w.kind, w.deadline]);
    },

    workflowPluginReleaseRecipe() {
      const t = this.selectedTicket;
      if (this._appDestroyed || this.needsAuth || !this.daemonConnected || this._runOwnerIdentityStale || this.ticketsRefreshing ||
          this.ticketsLoadError || this.ticketDetailRefreshError || this.detailLoading || t?._graphDetailPending ||
          this.currentView === 'archive') return null;
      const inspected = this.workflowPluginReleaseIdentity(t);
      if (!inspected || inspected !== this.workflowPluginReleaseIdentity(this.sourceTicketById(t.id, t))) return null;
      const { execution_id, revision, wait: { id, node_id, kind, deadline } } = t.graph_execution;
      const graph = this.workflowCurrentDefinition(t);
      if (!graph?.nodes.some(n => n.id === node_id && n.type === 'wait' && n.mode === kind)) return null;
      const ports = graph.edges?.filter(e => e.from.node === node_id).map(e => quoteShellArg(e.from.port)) || [];
      if (!ports.length) return null;
      return { ports, machine: this.isServer(t) ? this.sourceName(t) : '', key: JSON.stringify([this.ticketKey(t), execution_id, id, deadline]), expiresAt: t._pluginReleaseExpiresAt,
        command: 'kontora release --execution-id ' + quoteShellArg(execution_id) +
          ' --wait-id ' + quoteShellArg(id) + ' --revision ' + revision +
          ' --request-id REQUEST --reason REASON --port PORT -- ' + quoteShellArg(t.id) };
    },

    workflowPluginReleaseExpiry() {
      let timer;
      return {
        expired: true,
        setExpiry(expiresAt) {
          clearTimeout(timer);
          const check = () => {
            const remaining = expiresAt - performance.now();
            this.expired = remaining <= 0;
            if (remaining > 0) timer = setTimeout(check, Math.ceil(Math.min(remaining, 2_147_483_647)));
          };
          check();
        },
        destroy() { clearTimeout(timer); },
      };
    },

    workflowTransitionText(edge) {
      if (!edge) return '';
      return 'r' + edge.revision + ': ' + edge.from + '.' + edge.port + ' -> ' + edge.to +
        (edge.evaluation_id ? ' · evaluation ' + edge.evaluation_id : '');
    },

    workflowCursorText(t) {
      const x = t?.graph_execution;
      if (!x) return '';
      const node = t.graph_definition?.nodes?.find(n => n.id === x.current_node);
      const condition = node?.type === 'condition';
      const attempt = condition ? '' : ' · attempt ' + ((x.attempt || 0) + 1);
      const evaluating = condition && node.command && this.executionActive(t) ? ' · evaluating' : '';
      const lines = ['Current node: ' + x.current_node + (x.current_template ? ' · template ' + x.current_template : '') + evaluating,
        'Execution ' + x.execution_id + (x.start_node ? ' · started at ' + x.start_node : '') + ' · revision ' + x.revision + ' · visit ' + x.visit + attempt];
      const last = x.transitions?.at(-1);
      if (last) lines.push('Latest transition: ' + this.workflowTransitionText(last));
      const result = x.last_result;
      if (result) {
        lines.push('Last result: ' + result.node_id + ' · ' + result.outcome + (result.verdict ? ' · verdict ' + result.verdict : '') + (result.exit_code !== undefined ? ' · exit ' + result.exit_code : ''));
        const reason = result.invocation_id && t.history?.find(row => row.workflow_execution_id === x.execution_id &&
          row.node_visit_id === result.visit_id && row.invocation_id === result.invocation_id)?.outcome_reason;
        if (reason) lines.push('Result reason: ' + reason);
      }
      for (const loop of x.loops || []) lines.push('Loop ' + loop.node_id + ': ' + loop.used + ' / ' + (loop.max > 0 ? loop.max : 'unknown') + (loop.exhausted ? ' · exhausted' : ''));
      return lines.join('\n');
    },

    workflowTraceText(x) {
      if (!x) return '';
      return [x.start_node && 'Started at ' + x.start_node + ' (selected node)',
        ...(x.transitions || []).map(e => this.workflowTransitionText(e)), this.workflowTraceDetails(x)].filter(Boolean).join('\n');
    },

    workflowTraceDetails(x) {
      if (!x) return '';
      const lines = [];
      if (x.wake) lines.push('Wake: ' + x.wake.reason + ' · wait ' + x.wake.wait_id + ' · count ' + x.wake.count + (x.continuation ? ' · continuation (not a retry)' : '') + '\n' + (x.wake.output || '') + '\nNext: ' + (x.wake.next || ''));
      for (const w of x.wait_history || []) lines.push(this.workflowWaitText(w, 'Historical wait'));
      return lines.join('\n');
    },

    workflowShortID(id) {
      return shortWorkflowID(id);
    },

    workflowPaneStatus(t, graph) {
      const x = t?.graph_execution;
      if (t?._graphDetailPending || !x) return null;
      const end = graph.nodes.find(n => n.id === graph.current && n.type === 'end');
      if (this.executionActive(t)) return { state: 'current', label: 'running · ' + graph.current };
      if (t.status === 'paused' || end?.sink) return { state: 'paused', label: 'paused · ' + graph.current };
      if (x.at_end || end) return { state: 'done', label: 'finished · ' + this.statusLabel(end?.status || t.archived_from || t.status) };
      return { state: 'reached', label: [this.statusLabel(t.archived_from || t.status), graph.current].filter(Boolean).join(' · ') };
    },

    workflowPaneSummary(t, graph) {
      if (!t?.graph_execution || t._graphDetailPending) return '';
      const budgets = (t.graph_execution.loops || []).filter(loop => loop.used || loop.exhausted)
        .map(loop => loop.node_id + ' ' + loop.used + '/' + (loop.max || '?') + (loop.exhausted ? ' exhausted' : ''));
      return [graph.trace.runLabel, graph.trace.duration, ...budgets].filter(Boolean).join(' · ');
    },

    workflowPanePR(t) {
      const url = storedTicketPR(t)?.url;
      return url ? parsePRLink(url) : null;
    },

    async workflowCopy(text, label) {
      if (!text) return false;
      let copied = true;
      try {
        await navigator.clipboard.writeText(text);
      } catch (_) {
        copied = copyWithSelection(text);
      }
      this.showToast(copied ? label + ' copied.' : 'Could not copy ' + label.toLowerCase() + '.');
      return copied;
    },

    workflowCurrentDefinition(t) {
      const infos = this.ownerConfig(t)?.pipeline_infos;
      if (!t?.pipeline || this.isFolder(t) || !Array.isArray(infos)) return t?.graph_definition;
      return infos.find(p => p.name === t.pipeline)?.graph_definition;
    },

    showWorkflowGraph(t) {
      return !!(t?.graph_execution || this.workflowCurrentDefinition(t));
    },

    workflowPortTarget(t, port) {
      const wait = t?.graph_execution?.wait;
      return this.workflowCurrentDefinition(t)?.edges?.find(e => e.from.node === wait?.node_id && e.from.port === port)?.to || '';
    },

    workflowGraph(t) {
      const definition = this.workflowCurrentDefinition(t);
      const x = t?._graphDetailPending ? null : t?.graph_execution;
      const running = !!x && this.executionActive(t);
      const paused = t?.status === 'paused';
      const cost = this.currentTicketCost();
      const releaseAvailable = !this.isMobile && !!this.workflowReleaseForm?.();
      const now = x?.wait || running ? this.now : null;
      const startedAt = running ? t.started_at : null;
      const agent = running ? t.agent : null;
      const inputs = [definition, x, t?.history, running, paused, cost, releaseAvailable, now, startedAt, agent];
      if (graphMemo && inputs.every((value, i) => value === graphMemo.inputs[i])) return graphMemo.value;
      const value = buildWorkflowGraph(definition, x, this.workflowRunRows(t, x), {
        now: now || Date.now(), running, paused, startedAt, agent, releaseAvailable, runCost: index => this.ticketRunCost(index),
      });
      graphMemo = { inputs, value };
      return value;
    },

    workflowInspectedNode(graph) {
      const selected = this.workflowSelectedNode[this.ticketKey(this.selectedTicket)];
      return graph.nodes.find(n => n.id === selected) || graph.nodes.find(n => n.id === graph.current) ||
        graph.nodes.find(n => n.id === graph.entry) || graph.nodes[0];
    },

    workflowSelectNode(id) {
      this.workflowSelectedNode[this.ticketKey(this.selectedTicket)] = id;
      if (this.workflowRestartPreview?.node !== id) this.workflowRestartPreview = null;
    },

    workflowWaitEvidenceID(wait = this.selectedTicket?.graph_execution?.wait) {
      const t = this.selectedTicket;
      return wait?.id ? JSON.stringify([this.ticketKey(t), wait.execution_id || t.graph_execution?.execution_id, wait.id]) : '';
    },

    workflowWaitEvidenceOpen(wait) {
      const key = this.workflowWaitEvidenceID(wait);
      return !!key && key === this.workflowWaitEvidenceID() && key === this.workflowEvidenceKey;
    },

    workflowClickWaitEvidence(wait, event) {
      const key = this.workflowWaitEvidenceID(wait);
      if (!key || key !== this.workflowWaitEvidenceID()) return;
      event.preventDefault();
      this.workflowEvidenceKey = key === this.workflowEvidenceKey ? '' : key;
    },

    workflowToggleWaitEvidence() {
      const wait = this.selectedTicket?.graph_execution?.wait;
      if (!wait || this.selectedTicket._graphDetailPending) return;
      if (this.workflowWaitEvidenceOpen()) { this.workflowEvidenceKey = ''; return; }
      this.workflowEvidenceKey = this.workflowWaitEvidenceID(wait);
      this.workflowSelectNode(wait.node_id);
      this.switchTab('workflow');
    },

    async workflowCopyReleaseCommand(command) {
      if (!command || command !== this.workflowReleaseBand()?.command) return;
      try {
        await navigator.clipboard.writeText(command);
      } catch (_) {
        this.showToast('Could not copy the release command.');
        return;
      }
      clearTimeout(workflowCopyTimer);
      this.workflowCopiedCommand = command;
      workflowCopyTimer = setTimeout(() => { this.workflowCopiedCommand = ''; }, 1400);
    },

    workflowConfigText(d) {
      if (!d) return 'No graph is configured for this pipeline.';
      const lines = ['Entry: ' + d.entry];
      for (const n of d.nodes || []) lines.push(n.id + ' [' + n.type + ']' + (n.title ? ' · ' + n.title : '') +
        (n.template ? ' · template ' + n.template : '') + (n.style ? ' · style ' + n.style : '') + (n.runtime ? ' · runtime ' + n.runtime : '') +
        (n.format ? ' · format ' + n.format : '') +
        (n.agent ? ' · ' + n.agent : '') + (n.command ? ' · ' + n.command : '') + (n.when ? ' · ' + conditionLabel(n) : '') + (n.type === 'loop' ? ' · max ' + n.max : '') + (n.mode ? ' · mode ' + n.mode : '') + (n.environment ? ' · environment ' + n.environment : '') + (n.timeout ? ' · timeout ' + n.timeout : '') + (n.wake ? ' · wake max ' + n.wake.max + ' · check timeout ' + n.wake.check_timeout : '') + (n.final_outcome ? ' · final outcome' : '') + (n.status ? ' · ' + n.status : ''));
      for (const e of d.edges || []) lines.push(e.from.node + '.' + e.from.port + ' -> ' + e.to);
      return lines.join('\n');
    },

    workflowRunRows(t, execution) {
      if (!execution?.execution_id || t?._graphDetailPending) return [];
      return this.historyArtifactRuns(t).filter(({ history }) => history.workflow_execution_id === execution.execution_id && history.node_visit_id && !history.kind);
    },

    workflowRunArtifact(row) {
      const t = this.selectedTicket;
      const execution = t?.graph_execution?.execution_id;
      if (!execution || t._graphDetailPending || !row?.history?.node_visit_id || row.history.workflow_execution_id !== execution ||
          t.history?.[row.historyIndex] !== row.history) return null;
      return this.artifactForRun(row);
    },

    workflowCanOpenRun(t, row) {
      return !!t && !this.isFolder(t) && !this.serverOffline(t) && t.status !== 'archived' && !row.imported &&
        !!row.history.completed_at && !row.history.completed_at.startsWith('0001-');
    },

    openWorkflowRun(row) {
      const t = this.selectedTicket;
      if (!this.workflowCanOpenRun(t, row) || t?._graphDetailPending || t.history?.[row.historyIndex] !== row.history) return;
      const run = this.historyArtifactRun(row.historyIndex, t);
      if (run !== null) this.openActivity(row.stage, run);
    },

    canRestartGraph(ticket = this.selectedTicket) {
      const key = this.ticketKey(ticket);
      return this.isGraphTicket(ticket) && !this.isFolder(ticket) && this.ticketCanControl(ticket) && !this.executionActive(ticket) &&
        ticket.status !== 'archived' && !(key in (this.plannotatorInFlight || {}) && Object.hasOwn(this.plannotatorInFlight, key));
    },

    // The daemon refuses a selected start while a wait or continuation owns the
    // next transition, so the control is not offered then.
    workflowCanRestartFrom(node, t = this.selectedTicket) {
      const x = t?.graph_execution;
      return !!node && (workflowExecutable(node.type) || ['loop', 'wait'].includes(node.type)) && this.canRestartGraph(t) &&
        !t._graphDetailPending && !!x?.execution_id && !x.wait_authority && !x.continuation && !t.invocation_id;
    },

    workflowRestartNodes(t = this.selectedTicket) {
      return (this.workflowCurrentDefinition(t)?.nodes || []).filter(node => this.workflowCanRestartFrom(node, t));
    },

    // A stored preview hides once its node can no longer be a restart target.
    workflowRestartPreviewFor(nodeID) {
      const p = this.workflowRestartPreview, t = this.selectedTicket;
      if (!p || p.node !== nodeID || p.key !== this.ticketKey(t)) return null;
      return this.workflowCanRestartFrom(this.workflowCurrentDefinition(t)?.nodes?.find(n => n.id === nodeID), t) ? p : null;
    },

    workflowRestartExitsText(preview) {
      return (preview?.exits || []).map(exit => exit.port + ' → ' + exit.to).join(', ') || 'none';
    },

    // Drafts are saved first so the preview token covers the ticket the
    // operator sees. The preview binds to the lifecycle state read with it.
    async openWorkflowRestartPreview(nodeID) {
      const t = this.selectedTicket, key = this.ticketKey(t);
      const node = this.workflowCurrentDefinition(t)?.nodes?.find(n => n.id === nodeID);
      if (!this.workflowCanRestartFrom(node, t) || this.lifecycleBusy(key)) return;
      // Alpine wraps stored objects in proxies, so a sequence number identifies the request.
      const seq = ++workflowRestartSeq;
      this.workflowRestartPreview = { key, node: nodeID, seq, loading: true };
      const settle = value => {
        if (this.workflowRestartPreview?.seq === seq && !this._appDestroyed) this.workflowRestartPreview = { key, node: nodeID, seq, ...value };
      };
      if (!await this.lifecycleDraftBarrier(key)) return settle({ error: 'Latest ticket changes have not been saved. Save them before restarting.' });
      const expected = this._lifecycleState(this.lifecycleResolve(key));
      try {
        const response = await fetch(this.ticketURL(key, '/workflow-restart-preview') + '?node=' + encodeURIComponent(nodeID), { cache: 'no-store' });
        const body = await response.json().catch(() => null);
        if (!response.ok || body?.node !== nodeID || !body.preview_token) {
          return settle({ error: body?.error || 'Restart preview failed (HTTP ' + response.status + ').' });
        }
        if (expected !== this._lifecycleState(this.lifecycleResolve(key))) {
          return settle({ error: 'The ticket changed while the preview loaded. Preview again.' });
        }
        settle({ expected, preview: body });
      } catch (e) {
        settle({ error: 'Restart preview failed: ' + e.message });
      }
    },

    cancelWorkflowRestartPreview() {
      this.workflowRestartPreview = null;
    },

    // A preview submits once. A conflict or a lost response refreshes the
    // ticket; it never fetches a new preview or sends the request again.
    async confirmWorkflowRestartFrom() {
      const p = this.workflowRestartPreview;
      if (!p?.preview || p.key !== this.ticketKey(this.selectedTicket)) return;
      this.workflowRestartPreview = null;
      const result = await this.dispatchLifecycle(p.key, { id: 'workflow-restart-from', expected: p.expected,
        body: { node: p.node, preview_token: p.preview.preview_token } });
      if (result.outcome === 'obsolete') {
        this.workflowRestartPreview = { key: p.key, node: p.node, error: 'The ticket changed after the preview. Preview again.' };
      } else if (result.outcome === 'failed') {
        await this._lifecycleRefresh(p.key);
      }
      return result;
    },

    async restartGraphWorkflow() {
      const t = this.selectedTicket;
      if (!this.canRestartGraph(t)) return;
      if (!confirm((this.isServer(t) ? 'Restart on ' + this.sourceName(t) : 'Restart') + ' at the configured graph entry with a new execution and fresh loop counters? History and worktree are retained.')) return;
      return this.dispatchLifecycle(this.ticketKey(t), 'workflow-restart');
    },

    historyLabel(h) {
      if (!h) return '';
      if (h.node_visit_id) return h.stage + (h.template ? ' · ' + h.template : '') + ' · visit ' + h.node_visit_id + ' · attempt ' + (h.visit_attempt || 1) + (h.continuation ? ' · continuation' : '') + (h.run_outcome === 'waiting' ? ' · Waiting' : '');
      if (h.kind !== 'annotation') return h.stage;
      return h.stage + ' · annotation (' + (h.session_reused ? 'resumed' : 'fresh') + ')';
    },

    historyProvenance(h, { showNext = true } = {}) {
      const lines = [];
      if (h?.verdict) lines.push('verdict: ' + h.verdict);
      if (showNext && h?.next_step) lines.push('next: ' + h.next_step);
      if (h?.continuation) lines.push('continuation (not a retry)');
      if (h?.wake) {
        lines.push('wake: ' + h.wake.reason + ' · wait ' + h.wake.wait_id + ' · count ' + h.wake.count);
        if (h.wake.output) lines.push(h.wake.output);
        if (h.wake.receipt) lines.push('wake receipt: ' + h.wake.receipt.id + ' · ' + h.wake.receipt.reason);
      }
      if (h?.wait) lines.push(this.workflowWaitText(h.wait, 'historical wait'));
      return lines.join('\n');
    },

    // What Kontora passed the agent for a run, as one chip. Either half can be
    // absent, which means no flag was passed and the agent used its own default.
    historySettings(h) {
      if (!h) return '';
      return [h.model, h.effort].filter(Boolean).join(' · ');
    },

    // The history entry the activity tab is showing, or null when the run has
    // not finished and so has no entry yet.
    activityHistoryEntry() {
      return this.activityHistoryRecord();
    },

    // The effort chip in the activity header. Nothing on a stale payload: the
    // daemon found no sidecar for the run that was asked for and sent the
    // stage's shared log instead, so the transcript on screen is another run's
    // and this run's effort would label it wrongly.
    activityEffort() {
      if (this.activity && this.activity.stale) return '';
      var entry = this.activityHistoryEntry();
      return (entry && entry.effort) || '';
    },

    pathBasename(p) {
      if (!p) return '';
      return p.split('/').filter(Boolean).pop() || p;
    },

    pipelineLabel(name) {
      var info = (this.configCache?.pipeline_infos || []).find(i => i.name === name);
      if (info?.graph_definition) return name + ' · graph';
      var n = info?.stages?.length || 0;
      return n ? name + ' · ' + n + (n === 1 ? ' stage' : ' stages') : name;
    },

    // Label rendered in the [PIPELINE] tag at the top of a card.
    // Prefers the pipeline name; falls back to the project basename.
    ticketTagLabel(ticket) {
      if (ticket.pipeline) return ticket.pipeline.toUpperCase();
      var b = this.pathBasename(ticket.path);
      if (b) return b.toUpperCase();
      return '—';
    },

    // Returns one of: indigo|cyan|amber|green|rose|mauve|none. Used as the
    // [data-pipe-color] attribute that drives the card left-border tint and
    // the pipeline tag chip color via --pipe-h.
    //
    // The name is hashed rather than looked up, so every install gets stable
    // colors for its own projects without this file naming any of them.
    _pipeColorPalette: ['indigo', 'cyan', 'amber', 'green', 'rose', 'mauve'],
    pipelineColorByName(name) {
      var n = (name || '').toLowerCase();
      if (!n) return 'none';
      var h = 0;
      for (var i = 0; i < n.length; i++) h = (h * 31 + n.charCodeAt(i)) | 0;
      return this._pipeColorPalette[Math.abs(h) % this._pipeColorPalette.length];
    },
    ticketPipeColor(ticket) {
      return this.pipelineColorByName(ticket.pipeline || this.pathBasename(ticket.path));
    },

    // The [tag] prefix a title writes itself, bare and without the brackets.
    splitTitleTag(title) {
      var m = /^\[([^\]]+)\]\s*(.*)$/.exec(title || '');
      return m ? { tag: m[1], rest: m[2] } : { tag: null, rest: title || '' };
    },

    // Colored mono [tag] prefix for titles: a literal "[tag] ..." title prefix
    // wins; otherwise the project basename stands in (title left untouched).
    // Both ticket reads stay here: the _cardSig scan derives the card's field
    // set from this body and does not follow splitTitleTag.
    parseTitleTag(ticket) {
      var pt = this.splitTitleTag(ticket.title);
      if (pt.tag) return pt;
      var b = this.pathBasename(ticket.path);
      return { tag: b || null, rest: ticket.title || '' };
    },
  };
}
