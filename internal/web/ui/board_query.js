import { searchTiming } from './search_timing.js';

const BOARD_PAGE_SIZE = 50;
const BOARD_REFRESH_DELAY = 40;
const BOARD_SEARCH_MAX_DELAY = 100;
const searchText = app => app.isMobile && app.mobileColumnKey ? app.mobileColumnPreference()?.query || '' : app.searchQuery || '';
const windowKey = (column, group = '') => JSON.stringify([column, group]);

export function sameBoardData(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object' || Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a)) return a.length === b.length && a.every((value, i) => sameBoardData(value, b[i]));
  const keys = Object.keys(a);
  if (keys.length !== Object.keys(b).length) return false;
  return keys.every(key => Object.hasOwn(b, key) && sameBoardData(a[key], b[key]));
}

const sameItems = (a, b) => a.length === b.length && a.every((item, i) => item === b[i]);

export const compareScopedBoardGroups = (a, b) => b.order - a.order ||
  a.key.replace(/^project:/, '').toLowerCase().localeCompare(b.key.replace(/^project:/, '').toLowerCase());

export function kontoraBoardQuery() {
  let firstRead;
  let pageRead;
  let pending = false;
  let retryPending = false;
  const search = searchTiming(BOARD_SEARCH_MAX_DELAY, BOARD_REFRESH_DELAY);
  let lastSearch = '';
  let refreshDelay = BOARD_REFRESH_DELAY;
  let refreshTimer;
  let accepted;
  let revision = 0;
  const resolvedGroup = (group, groups) => group === ':first' ? groups?.[0]?.key : group;
  const phoneGroupDepth = new Map();
  const groupDepthKey = (query, group, groups) => query.view === 'phone-column' && group &&
    JSON.stringify([query.column, query.group_by, resolvedGroup(group, groups)]);

  return {
    boardScoped: false,
    _boardScopeStarting: true,
    _boardTicketNavigation: null,
    scopedBoard: null,
    _scopedBoardPages: Object.create(null),
    _scopedBoardGroups: null,
    boardPageLoading: false,
    boardQueryDirty: true,
    boardAwaitingRefresh: false,

    scopedBoardPlan({ startup = false } = {}) {
      if (!this.boardScoped || (this._boardScopeStarting && !startup) || this.currentView !== 'board') return null;
      if (this._boardTicketNavigation === this._navigationSeq) return null;
      if (this.isMobile ? !this.mobileBoardListVisible() : this.selectedTicket || this.selectedEpic) return null;
      const { textQuery, ...view } = this.isMobile ? this.mobileScopedBoardRequest() : {
        view: 'desktop', textQuery: this.boardQuery(),
        ...(this.sourceFilter && { source: this.sourceFilter }),
        windows: this.expandedColumns().map(col => ({ column: col.key, limit: BOARD_PAGE_SIZE })),
      };
      const { windows, excluded, ...viewQuery } = view;
      const query = { ...viewQuery, ...this.boardQueryFilters(textQuery, { cards: true }) };
      return { query, windows, excluded, scope: JSON.stringify(query), key: JSON.stringify([query, windows, excluded]) };
    },

    boardFieldQuery(cards = true) {
      const schema_revision = this.configCache?.ticket_field_revision;
      const { filters = [], sort } = this.boardFieldSelection || {};
      // Even a projection-only typed query excludes secondary rows. Don't
      // silently drop those machines on a combined, unfiltered board.
      if (!filters.length && !sort && (!cards || !schema_revision || (!this.sourceFilter && this.ticketSources?.some(s => s.id !== 'primary')))) return {};
      if (this.sourceFilter && this.sourceFilter !== 'primary') return {};
      const field_filters = filters.map(({ key, values, present }) => {
        if (present != null) return { key, present };
        return values.length === 1 ? { key, equals: values[0] } : { key, in: values };
      });
      // The wire limit applies across instances. Keep the chosen fields on
      // the cards even when the catalog is larger than one projection.
      const keys = filters.map(f => f.key);
      if (sort) keys.push(sort.slice(1));
      const fields = [...new Set([...keys, ...Object.keys(this.configCache?.ticket_fields || {})])].slice(0, 64);
      return { ...(cards && { fields }), schema_revision, ...(field_filters.length && { field_filters }),
        ...(sort && { field_sort: { key: sort.slice(1), desc: sort[0] === '-' } }) };
    },

    boardQueryFilters(parsed, { cards = false } = {}) {
      const filter = this.prepareFilterQuery(parsed);
      return { ...this.boardFieldQuery(cards), text: filter.text, project: filter.project, agent: filter.agent, epic: filter.epic, machine: filter.machine,
        flags: filter.is.map(({ value }) => value),
        activity: filter.timeBounds.filter(Boolean).map(({ start, end }) => ({
          ...(Number.isFinite(start) && { from_ms: start }), ...(Number.isFinite(end) && { to_ms: end }),
        })),
      };
    },

    scopedBoardSignature() {
      return this.scopedBoardPlan()?.key || '';
    },

    _cancelBoardPage() {
      pageRead?.abort(new Error('Board changed'));
      pageRead = null;
      this.boardPageLoading = false;
    },

    scopedBoardQueryChanged({ navigation = false } = {}) {
      const key = this.scopedBoardSignature();
      if (!key) {
        if (pending || firstRead) this.boardQueryDirty = true;
        pending = false;
        clearTimeout(refreshTimer);
        refreshTimer = null;
        refreshDelay = BOARD_REFRESH_DELAY;
        firstRead?.controller.abort(new Error('Board changed'));
        this._cancelBoardPage();
        return;
      }
      if (firstRead?.key === key && !firstRead.controller.signal.aborted) return;
      if (this.boardQueryDirty || key !== accepted?.key) this.invalidateBoardQuery({ navigation });
    },

    invalidateBoardQuery({ navigation = false, sourcesChanged = false } = {}) {
      revision++;
      this.boardQueryDirty = true;
      const plan = this.scopedBoardPlan();
      // Only edits restart the timer. Repeated board events must not postpone a refresh.
      const text = plan && searchText(this);
      if (plan && text !== lastSearch) {
        lastSearch = text;
        refreshDelay = search.delay(text);
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }
      if (navigation) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
        refreshDelay = 0;
      }
      if (plan && accepted?.scope !== plan.scope) {
        let changed = false;
        const pages = Object.fromEntries(Object.entries(this._scopedBoardPages).map(([key, page]) => {
          if (!page.tickets.some(t => t._boardStale)) return [key, page];
          changed = true;
          return [key, { ...page, tickets: page.tickets.filter(t => !t._boardStale) }];
        }));
        if (changed) {
          this._scopedBoardPages = pages;
          this._scopedBoardGroups = this.scopedBoard.groups;
          this._renderScopedBoard();
        }
      }
      this._cancelBoardPage();
      pending = !!plan;
      if (globalThis.document?.hidden) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
        this.boardAwaitingRefresh = true;
        firstRead?.controller.abort(new Error('Board changed'));
        firstRead = null;
        return;
      }
      // A first page from before a disconnect would discard the cards on later pages before we can mark them stale.
      if (firstRead && (sourcesChanged || firstRead.key !== plan?.key)) firstRead.controller.abort(new Error('Board changed'));
      this._queueScopedBoardRefresh();
    },

    resumeHiddenBoard() {
      if (globalThis.document?.hidden || this._appDestroyed || this.needsAuth || !this.boardScoped) return;
      this._epicResumeRail?.();
      if (pending && !firstRead) {
        this.boardAwaitingRefresh = true;
        void this.refreshScopedBoard()?.catch(() => {});
      }
    },

    _queueScopedBoardRefresh() {
      if (!pending || this._appDestroyed || this.needsAuth || firstRead || refreshTimer != null) return;
      const run = () => {
        refreshTimer = null;
        if (pending) void this.refreshScopedBoard()?.catch(() => {});
      };
      if (refreshDelay) refreshTimer = setTimeout(run, refreshDelay);
      else run();
    },

    refreshScopedBoard({ retry = false, bootstrap } = {}) {
      clearTimeout(refreshTimer);
      refreshTimer = null;
      refreshDelay = BOARD_REFRESH_DELAY;
      const plan = this.scopedBoardPlan();
      if (!plan || this._appDestroyed || this.needsAuth) return;
      retryPending ||= retry;
      const opening = !retryPending && bootstrap?.current();
      if (!retryPending && !opening && globalThis.document?.hidden) return this.invalidateBoardQuery();
      lastSearch = searchText(this);
      this.boardQueryDirty = true;
      this._cancelBoardPage();
      if (firstRead) {
        pending = true;
        if (firstRead.key !== plan.key) firstRead.controller.abort(new Error('Board changed'));
        return firstRead.promise;
      }
      pending = false;
      const controller = new AbortController();
      const request = firstRead = { controller, key: plan.key, revision, progressEvents: new Map() };
      const refreshSources = retryPending;
      retryPending = false;
      const current = () => firstRead === request && !controller.signal.aborted && !this._appDestroyed && !this.needsAuth &&
        (!this.boardAwaitingRefresh || request.revision === revision) && plan.key === this.scopedBoardSignature();
      const recordTime = search.begin();
      const eventRead = !bootstrap && !refreshSources ? this._eventBoardRead?.(plan, controller, current) : null;
      const page = opening ? Promise.resolve(bootstrap.board)
        : eventRead ?? this.readBoardQuery(this.boardSnapshotQuery(plan, refreshSources), controller, current);
      request.promise = page
        .then(async data => {
          if (!current()) return;
          const assembled = await this._restorePhoneBoardDepth(plan, data, controller, current, refreshSources);
          if (!current()) return;
          recordTime();
          if (opening) {
            if (!bootstrap.current() || request.revision !== revision) {
              pending = true;
              return;
            }
            bootstrap.accepted = true;
          }
          const snapshot = this._applyBoardProgressEvents(assembled, request.progressEvents);
          this._acceptScopedBoard(plan, snapshot);
          if (request.revision === revision && !pending) {
            this.boardQueryDirty = false;
            this.boardAwaitingRefresh = false;
          }
          return snapshot;
        }).catch(async error => {
          if (error.status === 409 && plan.query.schema_revision && current()) await this.readTicketColumnConfig();
          if (firstRead !== request || this._appDestroyed || this.needsAuth || plan.key !== this.scopedBoardSignature() ||
              (this.boardAwaitingRefresh && request.revision !== revision) || controller.signal.reason?.message === 'Board changed') return;
          this.ticketsLoadError = error.message;
          throw error;
        }).finally(() => {
          if (firstRead === request) firstRead = null;
          this._queueScopedBoardRefresh();
        });
      return request.promise;
    },

    boardSnapshotQuery(plan, retry = false) {
      return { ...plan.query, excluded: plan.excluded, windows: plan.windows, ...(retry && { retry: true }) };
    },

    boardRequestOptions(body) {
      return { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) };
    },

    readBoardQuery(body, controller, current) {
      return this.ticketRead(signal => this.readTicketJSON('/api/board/query', signal, 'Failed to load board', current,
        this.boardRequestOptions(body)), controller);
    },

    async _restorePhoneBoardDepth(plan, data, controller, current, retry) {
      if (plan.query.view !== 'phone-column' || !phoneGroupDepth.size || !data.windows?.length) return data;
      const windows = new Map(data.windows.map(page => [windowKey(page.column, page.group), page]));
      for (let depth = 1; current(); depth++) {
        const more = plan.windows.flatMap(w => {
          const page = windows.get(windowKey(w.column, w.group));
          const key = groupDepthKey(plan.query, w.group, data.groups);
          return key && phoneGroupDepth.get(key) > depth && page?.continue ? [{ ...w, continue: page.continue }] : [];
        });
        if (!more.length) break;
        if (!retry && globalThis.document?.hidden) {
          this.invalidateBoardQuery();
          return data;
        }
        let next;
        try {
          next = await this.readBoardQuery({ ...plan.query, windows: more }, controller, current);
        } catch (error) {
          if (error.status !== 409) throw error;
          pending = true;
          return data;
        }
        if (!current()) return data;
        const health = sources => JSON.stringify((sources || []).map(s => [s.id, s.available]));
        if (health(data.sources) !== health(next.sources)) {
          pending = true;
          return data;
        }
        for (const page of next.windows || []) {
          const key = windowKey(page.column, page.group);
          const previous = windows.get(key);
          const rows = new Map(previous.tickets.map(t => [this.ticketKey(t), t]));
          for (const t of page.tickets) rows.set(this.ticketKey(t), t);
          windows.set(key, { ...page, tickets: [...rows.values()] });
        }
      }
      return { ...data, windows: [...windows.values()] };
    },

    _acceptScopedBoard(plan, data) {
      const sources = data.sources || [];
      const unavailable = new Set(sources.filter(source => source.available === false).map(source => source.id));
      const sameScope = accepted?.scope === plan.scope;
      const old = sameScope ? this._scopedBoardPages : {};
      const groups = new Map((data.groups || []).map(group => [group.key, group]));
      const pages = Object.create(null);
      for (const window of data.windows || []) {
        const group = resolvedGroup(window.group || '', data.groups);
        if (group == null) continue;
        const key = windowKey(window.column, group);
        pages[key] = { ...window, group, requestGroup: window.group || '' };
      }
      for (const [key, page] of Object.entries(old)) {
        const { column, group, requestGroup } = page;
        if (!pages[key] && !(requestGroup === ':first' && plan.windows.some(w => w.column === column && w.group === ':first'))) continue;
        const stale = page.tickets.filter(t => unavailable.has(t.source)).map(t => ({ ...t, _boardStale: true }));
        if (!stale.length) continue;
        const fresh = pages[key];
        pages[key] = { column, group, requestGroup, total: 0, ...fresh, tickets: [...(fresh?.tickets || []), ...stale] };
        const previous = this._scopedBoardGroups?.find(item => item.key === group);
        if (!groups.has(group) && previous) groups.set(group, { ...previous, count: 0, staleOnly: true });
      }
      if (sameScope) {
        for (const [key, page] of Object.entries(pages)) {
          const previous = old[key]?.tickets;
          if (!previous?.length) continue;
          const known = new Map(previous.map(t => [this.ticketKey(t), t]));
          // Neither updated_at nor the card signature covers every action permission.
          const tickets = page.tickets.map(t => {
            const row = known.get(this.ticketKey(t));
            return row && sameBoardData(row, t) ? row : t;
          });
          pages[key] = { ...page, tickets: sameItems(tickets, previous) ? previous : tickets };
        }
      }
      if (unavailable.size && sameScope) {
        data = { ...data, statuses: [...new Set([...(data.statuses || []), ...(this.scopedBoard?.statuses || [])])].sort() };
      }
      accepted = plan;
      this.scopedBoard = { ...data, checkedExclusions: plan.excluded || [] };
      this._scopedBoardGroups = [...groups.values()].sort(compareScopedBoardGroups);
      this._scopedBoardPages = pages;
      // Alpine before 3.16.2 drops a binding's second run in one flush. A new but equal list
      // runs the source chips before their x-for row refresh, so they keep the previous row.
      if (JSON.stringify(sources) !== JSON.stringify(this.ticketSources)) this.ticketSources = sources;
      this.ticketSourcesLoaded = true;
      this.sourcesError = null;
      this.ticketsLoadError = null;
      this.ticketsLastLoaded = Date.now();
      if (this.sourceFilter && this.sourceFilter !== 'primary' && !sources.some(source => source.id === this.sourceFilter)) this.sourceFilter = '';
      this._renderScopedBoard();
      if (this.paletteOpen && !this.paletteScope) {
        this._paletteRefreshBoardCounts({ refresh: true });
        this.recomputePalette();
      }
    },

    _applyBoardProgressEvents(data, events) {
      if (!events.size || !data.windows?.length) return data;
      return { ...data, windows: data.windows.map(page => ({ ...page, tickets: page.tickets.map(ticket => {
        const event = events.get(this.ticketKey(ticket));
        const graph = ticket.graph_execution;
        if (!event || event.executionID !== graph?.execution_id || event.visitID !== graph.visit_id) return ticket;
        const row = { ...ticket };
        if (event.progress) row.workflow_card_progress = event.progress;
        else delete row.workflow_card_progress;
        return row;
      }) })) };
    },

    // Returns the columns whose loaded rows changed.
    patchScopedBoardRow(ticket) {
      const key = this.ticketKey(ticket);
      const columns = new Set();
      // A board read can still return a snapshot taken before this event.
      if (firstRead) {
        const { execution_id: executionID, visit_id: visitID } = ticket.graph_execution || {};
        if (executionID && visitID) firstRead.progressEvents.set(key, { executionID, visitID, progress: ticket.workflow_card_progress });
        else firstRead.progressEvents.delete(key);
      }
      for (const [window, page] of Object.entries(this._scopedBoardPages)) {
        const index = page.tickets.findIndex(row => this.ticketKey(row) === key);
        if (index < 0 || ticket.status !== page.tickets[index].status) continue;
        const rows = page.tickets.slice();
        // Progress and lifecycle patches have no field projection. Only a
        // versioned snapshot can distinguish a cleared last value from that.
        const previous = rows[index];
        const projection = previous.schema_revision && !ticket.schema_revision ? {
          schema_revision: previous.schema_revision, field_revision: previous.field_revision, fields: previous.fields,
        } : {};
        rows[index] = { ...this.boardEntry(ticket), ...projection, ...(previous._boardStale && { _boardStale: true }) };
        this._scopedBoardPages[window] = { ...page, tickets: rows };
        columns.add(page.column);
      }
      return columns;
    },

    _renderScopedBoard() {
      const rows = new Map();
      const previousPrimary = new Map(this.tickets.map(t => [t.id, t]));
      const previous = new Map(this.secondaryTickets.map(t => [this.ticketKey(t), t]));
      for (const t of this.tickets) previous.set(t.id, t);
      for (const page of Object.values(this._scopedBoardPages)) {
        for (const t of page.tickets) {
          this._reconcileWorkflowReleaseReceipts?.(t);
          const key = this.ticketKey(t);
          const pending = this._isPreMoveSnapshot?.(t) && previousPrimary.get(t.id);
          if (pending) { rows.set(key, pending); continue; }
          const entry = this.boardEntry(this.isGraphTicket(t) ? { ...t, _graphDetailPending: true } : t);
          const kept = previous.get(key);
          // Run buttons resolve tickets through these arrays, so an equal entry keeps its identity.
          rows.set(key, kept && sameBoardData(kept, entry) ? kept : entry);
        }
      }
      const rowsBySource = [...rows.values()];
      const primary = rowsBySource.filter(t => !this.isSecondary(t));
      const secondary = rowsBySource.filter(t => this.isSecondary(t));
      if (!sameItems(primary, this.tickets)) this.tickets = primary;
      if (!sameItems(secondary, this.secondaryTickets)) this.secondaryTickets = secondary;
      this._indexSecondary();
      this._deriveColumns();
      this._boardTotal = this.scopedBoard.total;
      this._machineCounts = this.scopedBoard.source_counts || {};
      this.needsInputCount = this.scopedBoard.needs_input || 0;
      this._renderScopedColumns();
    },

    // only limits the card pass to those columns, plus any a pending move
    // changes. The pass after each accepted query covers every column.
    _renderScopedColumns(only) {
      if (this.isMobile) return;
      const board = Object.create(null);
      for (const page of Object.values(this._scopedBoardPages)) {
        if (!page.group && !page.column.startsWith(':')) board[page.column] = [...page.tickets];
      }
      const affected = new Set();
      let filter;
      if (accepted?.key === this.scopedBoardSignature()) {
        for (const [column, rows] of Object.entries(board)) {
          for (const ticket of rows.slice()) {
            const pending = this._pendingScopedBoardMove?.(ticket);
            if (!pending || pending.status === ticket.status) continue;
            const target = this._columnForStatus(pending.status)?.key;
            board[column] = board[column].filter(row => row !== ticket);
            if (only) only = new Set(only).add(column);
            filter ??= this.prepareFilterQuery(this.boardQuery());
            if (board[target] && this.ticketMatchesQuery(pending, filter)) {
              board[target].push(pending);
              affected.add(target);
              only?.add(target);
            }
          }
        }
      }
      for (const col of this.columns) {
        // SSE can move a loaded card between sections before the next page refresh.
        // Typed pages already have their final server order, including ties.
        if (!accepted?.query.fields && board[col.key] && (col.key === 'in_progress' || col.key === 'done' || affected.has(col.key))) {
          this._sortColumn(board[col.key], col.statuses, true);
        }
      }
      this._board = board;
      this.renderBoard(only);
    },

    boardPageCursor(column, group = '') {
      return this._scopedBoardPages[windowKey(column, group)]?.continue;
    },

    boardHasMore(column, group = '') {
      return !this.boardQueryDirty && !!this.boardPageCursor(column, group);
    },

    async showMoreBoardWindow(column, group = '') {
      const plan = accepted;
      const key = windowKey(column, group);
      const existing = this._scopedBoardPages[key];
      if (!this.boardHasMore(column, group) || !plan || plan.key !== this.scopedBoardSignature() || firstRead || pageRead) return;
      const requestGroup = existing.requestGroup;
      const controller = pageRead = new AbortController();
      this.boardPageLoading = true;
      const current = () => pageRead === controller && plan === accepted && plan.key === this.scopedBoardSignature() && !this._appDestroyed && !this.needsAuth;
      try {
        const limit = plan.windows.find(w => w.column === column && (w.group || '') === requestGroup)?.limit || BOARD_PAGE_SIZE;
        const data = await this.readBoardQuery({ ...plan.query, windows: [{ column, group: requestGroup, limit, continue: existing.continue }] }, controller, current);
        if (!current()) return;
        const next = data.windows?.[0];
        if (!next) return;
        const oldFailures = this.ticketSources.filter(s => s.available === false).map(s => s.id);
        const newFailures = (data.sources || []).filter(s => s.available === false).map(s => s.id);
        if (JSON.stringify(oldFailures) !== JSON.stringify(newFailures)) return this.invalidateBoardQuery();
        const tickets = new Map(existing.tickets.map(t => [this.ticketKey(t), t]));
        for (const t of next.tickets) tickets.set(this.ticketKey(t), t);
        const groupKey = groupDepthKey(plan.query, group, this.scopedBoard.groups);
        if (groupKey) phoneGroupDepth.set(groupKey, (phoneGroupDepth.get(groupKey) || 1) + 1);
        this._scopedBoardPages = { ...this._scopedBoardPages, [key]: { ...next, group, requestGroup, tickets: [...tickets.values()] } };
        this._renderScopedBoard();
      } catch (error) {
        if (current()) {
          if (error.status === 409) this.invalidateBoardQuery();
          else this.error = error.message;
        }
      } finally {
        if (pageRead === controller) {
          pageRead = null;
          this.boardPageLoading = false;
        }
      }
    },

    async loadBoardSubjects(stillReviewing = () => true) {
      const plan = this.scopedBoardPlan();
      if (plan?.query.view !== 'phone-column') return [];
      const controller = new AbortController();
      const current = () => stillReviewing() && this.scopedBoardPlan()?.scope === plan.scope && !this._appDestroyed && !this.needsAuth;
      for (let attempt = 0; attempt < 3 && current(); attempt++) {
        const startedAt = revision;
        const rows = new Map();
        let cursor;
        try {
          do {
            const data = await this.readBoardQuery({ ...plan.query, windows: [{ column: ':eligible', limit: 100, continue: cursor }] }, controller, current);
            if (!current()) return [];
            if (startedAt !== revision) break;
            const page = data.windows?.[0];
            for (const row of page?.tickets || []) rows.set(this.ticketKey(row), row);
            cursor = page?.continue;
          } while (cursor);
        } catch (error) {
          if (error.status === 409) continue;
          throw error;
        }
        if (startedAt === revision) return [...rows.values()];
      }
      if (current()) throw new Error('Eligible tickets changed');
      return [];
    },

    destroyScopedBoard() {
      clearTimeout(refreshTimer);
      refreshTimer = null;
      pending = false;
      firstRead?.controller.abort(new Error('App closed'));
      this._cancelBoardPage();
    },
  };
}
