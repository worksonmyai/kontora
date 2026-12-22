// The phone ticket list, detail panels, and navigation and action sheets.
import { activeDialog, blockingInteraction, canReturnInteractionFocus, dialogFocusable, focusAvailable, stepDialogTab, syncInteractionCoverage } from './dialogs.js';
import { boardDateInput } from './board_filter_time.js';
import { filterSplitTerms, filterToken } from './filter.js';
import { mobileGroupList } from './mobile_groups.js';
import { CARD_STATES, cardStateKey } from './card_state.js';
import { countStates } from './column_summary.js';
import { isoWithOffset, localScheduleText, parseScheduleInput, pickerToScheduleText, schedulePresets } from './format.js';

const phoneStates = ['running', 'paused', 'queued', 'idle', 'stale', 'unmerged', 'scheduled'];

function intersectsList(el, bounds) {
  const rect = el.getBoundingClientRect();
  return rect.width > 0 && rect.height > 0 && rect.bottom > bounds.top && rect.top < bounds.bottom &&
    rect.right > bounds.left && rect.left < bounds.right;
}

export function kontoraMobile() {
  // Keep DOM nodes and listener handles out of Alpine's reactive state.
  let lifecycle = null;
  let sheetFocus = null;
  let descriptionSequence = 0;
  let listProjection;
  let columnProjection;
  let listRestoreSequence = 0;
  let listFocusObserver;
  const stopListFocusRecovery = () => {
    listFocusObserver?.disconnect();
    listFocusObserver = null;
  };
  let rowGesture = null;
  let consumedClick = null;
  const listPageSize = 100;
  const previewSize = 4;
  let terminalFocusSequence = 0;
  let duoListPosition = null;
  let moreRequest = null;
  let batchRead = null;
  let selectionScope = '';
  let selectionRows = new Map();

  return {
    mobileLayout: 'desktop',
    mobileRailSide: '',
    mobileArchiveCount: null,
    _mobileWindowKey: '',
    mobileStatusFilter: ':attention',
    mobileProjectFilter: '',
    mobileAgentFilter: '',
    _mobileWindowSize: listPageSize,
    mobileColumnPreferences: {},
    _mobileListRestore: '',
    mobileSelecting: false,
    mobileSelection: [],
    mobileSelectAllMatching: false,
    mobileSelectionExcluded: [],
    mobileSelectionBusy: false,
    mobileBatchSubjects: Object.create(null),
    mobileRevealedRow: null,

    mobileScopedBoardRequest() {
      const facets = {
        ...(this.mobileProjectFilter && { project_pick: this.mobileProjectFilter }),
        ...(this.mobileAgentFilter && { agent_pick: this.mobileAgentFilter }),
        ...(this.sourceFilter && { source: this.sourceFilter }),
        ...(this.needsInputOnly && { needs_input: true }),
      };
      const column = this.mobileColumnKey;
      if (column) {
        const mode = this.mobileColumnMode();
        const groups = this.mobileColumnGroupPreferences();
        const expanded = [':first', ...Object.keys(groups || {}).sort().filter(key => groups[key].expanded)];
        return {
          view: 'phone-column', column, group_by: mode,
          ...(mode === 'day' && { day: boardDateInput(new Date(this.now)), time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' }),
          ...facets,
          ...(this.mobileSelectAllMatching && this.mobileSelectionExcluded.length && { excluded: this.mobileSelectionExcluded }),
          windows: expanded.map(group => ({ column, group, limit: listPageSize })),
          textQuery: this.parseFilterQuery(this.mobileColumnPreference()?.query || ''),
        };
      }
      const state = this.mobileStatePick();
      const picked = !state && ![':attention', ':all'].includes(this.mobileStatusFilter);
      return {
        view: 'phone-home', ...(picked && { column: this.mobileStatusFilter }), ...(state && { state_pick: state }), ...facets,
        windows: this.mobileHomeFiltered() ? [{ column: ':results', limit: listPageSize }]
          : [':input', ':progress', 'open'].map(column => ({ column, limit: previewSize })),
        textQuery: this.parseFilterQuery(this.searchQuery),
      };
    },

    mobileScopedPage(column, group = '') {
      return this._scopedBoardPages?.[JSON.stringify([column, group])];
    },

    mobileScopedTotal(column) {
      return this.mobileScopedPage(column)?.total ?? this.scopedBoard?.columns?.[column]?.total ?? 0;
    },

    mobileStatePick() {
      return phoneStates.find(key => this.mobileStatusFilter === ':state:' + key);
    },

    mobileFilterByState(key, header) {
      this.mobileStatusFilter = ':state:' + key;
      this.$nextTick(() => header.querySelector('[data-clear-filters]')?.focus({ preventScroll: true }));
    },

    mobileStateCounts() {
      if (this.mobileHomeFiltered()) return [];
      const columns = this.boardScoped ? Object.values(this.scopedBoard?.columns || {}).map(col => col.states)
        : [countStates(this.mobileTicketList().rows, this)];
      return phoneStates.flatMap(key => {
        const count = columns.reduce((sum, states) => sum + (states?.[key] || 0), 0);
        return count ? [{ key, count, label: CARD_STATES[key].label }] : [];
      });
    },

    mobileCardState(ticket) {
      return cardStateKey(ticket, this);
    },

    mobileCardLabel(ticket) {
      const key = this.mobileCardState(ticket);
      const label = CARD_STATES[key].label;
      if (!label) return this.mobileTicketStatus(ticket);
      if (key === 'running' && !['in_progress', 'todo', 'paused'].includes(ticket.status)) {
        return label + ' · ' + this.mobileTicketStatus(ticket);
      }
      return label;
    },

    mobileFilterLabel() {
      if (this.mobileStatusFilter === ':attention') return 'Default';
      const state = this.mobileStatePick();
      if (state) return CARD_STATES[state].label;
      return this.columns.find(col => col.key === this.mobileStatusFilter)?.label || 'All statuses';
    },

    mobileFilterSummary() {
      return [this.mobileFilterLabel(), this.mobileProjectFilter && 'Project: ' + this.mobileProjectFilter,
        this.mobileAgentFilter && 'Agent: ' + this.mobileAgentFilter, this.needsInputOnly && 'Needs input',
        ...(this.boardFieldSummary?.() || [])]
        .filter(Boolean).join(' · ');
    },

    mobileMachineOptions() {
      const query = this.mobileColumnKey ? this.mobileColumnPreference()?.query : this.searchQuery;
      const { machine } = this.parseFilterQuery(query);
      const selected = machine.length === 1 && machine[0].exact ? machine[0].value : null;
      const options = this.machineRows().map(row => ({
        value: row.name, label: row.name + (row.available ? '' : ' (offline)'),
        selected: row.name.toLowerCase() === selected, disabled: !row.available,
      }));
      if (machine.length && !options.some(option => option.selected)) {
        options.push({ value: null, label: 'Custom search', selected: true, disabled: true });
      }
      return [{ value: '', label: 'All machines', selected: !machine.length }, ...options];
    },

    mobilePickMachine(name) {
      const query = this.mobileColumnKey ? this.mobileColumnPreference()?.query : this.searchQuery;
      const terms = filterSplitTerms(query).filter(term => filterToken(term)?.key !== 'machine');
      if (name) terms.push('machine:=' + this._quoteFilterValue(name));
      if (this.mobileColumnKey) this.mobileColumnQuery(terms.join(' '));
      else this.searchQuery = terms.join(' ');
    },

    mobileFacetOptions(key) {
      const configured = key === 'project' ? (this.configCache?.projects || []).map(project => project.name) : this.configCache?.agents || [];
      const names = this.boardScoped ? Object.keys(this.scopedBoard?.facets?.[key] || {})
        : this.allBoardTickets().map(ticket => key === 'project' ? this.ticketProjectName(ticket) : ticket.agent);
      const selected = key === 'project' ? this.mobileProjectFilter : this.mobileAgentFilter;
      return [...new Set([...configured, ...names, selected].filter(Boolean))].sort((a, b) => a.localeCompare(b));
    },

    reconcileMobileProjectFilter() {
      const name = this.mobileProjectFilter;
      if (!name || (this.configCache?.projects || []).some(project => project.name === name)) return;
      if (this.boardScoped) {
        const known = this.scopedBoard?.facets?.project;
        if (known && !Object.hasOwn(known, name)) this.mobileProjectFilter = '';
      } else if (!this.allBoardTickets().some(ticket => this.ticketProjectName(ticket) === name)) {
        this.mobileProjectFilter = '';
      }
    },

    mobileTicketCountKnown() {
      if (this.boardScoped) return !!this.scopedBoard;
      return !this.loading && (this.ticketsLastLoaded !== null || (this.ticketSourcesLoaded &&
        (this.secondaryTickets.length > 0 || this.ticketSources.some(source => source.id !== 'primary' && source.available))));
    },

    mobileAvailableSources() {
      return this.hasServerSources() ? 'available sources' : 'available folders';
    },

    mobileIncompleteCount() {
      if (!this.ticketsLoadError && !this.ticketSourcesFailed()) return '';
      if (this.boardScoped && !this.scopedBoard) return '';
      const count = this.mobileHomeTotal();
      return count + (count === 1 ? ' match' : ' matches') + (this.ticketsLoadError ? ' at last refresh' : ' from ' + this.mobileAvailableSources());
    },

    mobileWindowKey() {
      return JSON.stringify([this.mobileStatusFilter, this.mobileProjectFilter, this.mobileAgentFilter,
        this.searchQuery, this.sourceFilter, this.needsInputOnly, this.boardFieldSelection]);
    },

    mobileMatchedRows(text, { column = '', ignoreProject = false } = {}) {
      const query = this.parseFilterQuery(text);
      const exact = value => value ? [{ value: value.toLowerCase(), exact: true }] : [];
      const project = ignoreProject ? '' : this.mobileProjectFilter;
      const facets = Object.fromEntries(this._filterTokenKeys.map(key => [key, []]));
      facets.agent = exact(this.mobileAgentFilter);
      facets.text = '';
      const statuses = this.columns.find(col => col.key === column)?.statuses;
      const state = column === this.mobileStatusFilter && this.mobileStatePick();
      const matched = new Map();
      for (const ticket of this.allBoardTickets()) {
        if (statuses && !statuses.includes(ticket.status)) continue;
        if (state && (this.mobileCardState(ticket) !== state || (ticket.kind === 'epic' && !this.isSecondary(ticket) && !this.epicIsAgent(ticket)))) continue;
        if (this.sourceFilter && (ticket.source || 'primary') !== this.sourceFilter) continue;
        if (this.needsInputOnly && !this.needsLiveInput(ticket)) continue;
        if (project && this.ticketProjectName(ticket) !== project) continue;
        if (!this.ticketMatchesQuery(ticket, query) || !this.ticketMatchesQuery(ticket, facets)) continue;
        matched.set(this.ticketKey(ticket), ticket);
      }
      return [...matched.values()];
    },

    mobileInProgressRows(rows) {
      const statuses = new Set(this.columns.find(col => col.key === 'in_progress')?.statuses || []);
      const ranked = [];
      for (const ticket of rows) {
        const active = this.executionActive(ticket);
        if (!statuses.has(ticket.status) && (!active || this.isFolder(ticket))) continue;
        const rank = this.needsLiveInput(ticket) ? 0 : active ? 1
          : ticket.status === 'paused' ? 2 : ticket.status === 'todo' ? 3 : 4;
        ranked.push({ ticket, rank, started: rank < 2 ? (Date.parse(ticket.started_at) || 0) : 0 });
      }
      return ranked.sort((a, b) => a.rank - b.rank || b.started - a.started ||
        this.ticketKey(a.ticket).localeCompare(this.ticketKey(b.ticket))).map(row => row.ticket);
    },

    mobileHomeFiltered() {
      return !!this.searchQuery.trim() || this.mobileStatusFilter !== ':attention' || this.needsInputOnly ||
        !!this.mobileProjectFilter || !!this.mobileAgentFilter || !!this.sourceFilter || !!this.boardFieldCount?.();
    },

    mobileClearFilters() {
      if (this.boardFieldCount?.()) this.boardFieldSet([], '');
      this.searchQuery = '';
      this.mobileStatusFilter = ':attention';
      this.mobileProjectFilter = '';
      this.mobileAgentFilter = '';
      this.sourceFilter = '';
      if (this.needsInputOnly) this.toggleNeedsInput();
      else this.recomputeBoard();
    },

    mobileTicketList() {
      if (this.boardScoped) return this.mobileScopedHomeProjection();
      const board = this._board;
      const columns = this.columns;
      const facets = this.mobileWindowKey();
      if (listProjection?.board === board && listProjection.columns === columns && listProjection.facets === facets) return listProjection;
      const matched = this.mobileMatchedRows(this.searchQuery, { column: this.mobileStatusFilter });
      const epics = matched.filter(ticket => !this.isSecondary(ticket) && ticket.kind === 'epic');
      const ordinary = matched.filter(ticket => this.isSecondary(ticket) || ticket.kind !== 'epic' || this.epicIsAgent(ticket));
      const progress = this.mobileInProgressRows(ordinary);
      const byColumn = new Map(columns.map(col => [col.key, []]));
      const columnByStatus = new Map(columns.flatMap(col => col.statuses.map(status => [status, col.key])));
      for (const ticket of ordinary) byColumn.get(columnByStatus.get(ticket.status))?.push(ticket);
      for (const col of columns) this._sortColumn(byColumn.get(col.key), col.statuses);
      const open = byColumn.get('open') || [];
      const waiting = progress.filter(ticket => this.needsLiveInput(ticket));
      const results = columns.map(col => ({ ...col, rows: byColumn.get(col.key) })).filter(col => col.rows.length);
      listProjection = { board, columns, facets, progress, open, waiting, byColumn, results, rows: results.flatMap(col => col.rows), epics };
      return listProjection;
    },

    mobileScopedHomeEpics() {
      // Epic summaries are a separate scoped resource, not part of the status windows.
      if (this.mobileStatePick() || this.boardFieldCount?.()) return [];
      const query = this.parseFilterQuery(this.searchQuery);
      const statuses = this.columns.find(col => col.key === this.mobileStatusFilter)?.statuses;
      return (this.epics || []).filter(epic => (!this.sourceFilter || this.sourceFilter === 'primary') &&
        (!statuses || statuses.includes(epic.status)) && (!this.needsInputOnly || this.needsLiveInput(epic)) &&
        (!this.mobileProjectFilter || this.ticketProjectName(epic) === this.mobileProjectFilter) &&
        (!this.mobileAgentFilter || epic.agent?.toLowerCase() === this.mobileAgentFilter.toLowerCase()) &&
        this.ticketMatchesQuery(epic, query));
    },

    mobileScopedHomeProjection() {
      const columnByStatus = new Map(this.columns.flatMap(col => col.statuses.map(status => [status, col.key])));
      const byColumn = new Map(this.columns.map(col => [col.key, []]));
      const input = this.mobileScopedPage(':input')?.tickets || [];
      const waiting = input.filter(ticket => !this.serverOffline(ticket));
      const progress = (this.mobileScopedPage(':progress')?.tickets || []).concat(input.filter(ticket => this.serverOffline(ticket)));
      const open = this.mobileScopedPage('open')?.tickets || [];
      const tickets = this.mobileHomeFiltered() ? this.mobileScopedPage(':results')?.tickets || []
        : [...waiting, ...progress, ...open];
      const epics = new Map(this.mobileScopedHomeEpics().map(epic => [this.ticketKey(epic), epic]));
      // Passive epics stay out of status groups. An epic supervisor still has a status row.
      const seen = new Set();
      for (const ticket of tickets) {
        const key = this.ticketKey(ticket);
        if (seen.has(key)) continue;
        seen.add(key);
        if (ticket.kind === 'epic' && !this.isSecondary(ticket)) {
          epics.set(key, ticket);
          if (!this.epicIsAgent(ticket)) continue;
        }
        byColumn.get(columnByStatus.get(ticket.status))?.push(ticket);
      }
      const results = this.columns.map(col => ({ ...col, rows: byColumn.get(col.key) })).filter(col => col.rows.length);
      return { waiting, progress, open, byColumn, results, rows: results.flatMap(col => col.rows), epics: [...epics.values()] };
    },

    mobileHomeTotal() {
      if (!this.boardScoped) return this.liveTicketCount(this.mobileTicketList().rows);
      return this.mobileHomeFiltered() ? this.mobileScopedTotal(':results') : this.scopedBoard?.total ?? 0;
    },

    mobileBoardEmpty() {
      if (!this.boardScoped) return this.ticketBoardEmpty();
      return !!this.scopedBoard && !this.ticketsLoadError && !this.ticketSourcesFailed() && !(this.epics || []).length &&
        !(this.scopedBoard.total > 0) && !Object.values(this.scopedBoard.source_counts || {}).some(count => count > 0) &&
        !Object.values(this.scopedBoard.columns || {}).some(column => column.unfiltered > 0);
    },

    mobileBoardChanged() {
      if (this.boardScoped) return;
      if (listProjection) this.mobileTicketList();
      this.mobilePruneSelection();
    },

    mobileHomeGroups() {
      const projection = this.mobileTicketList();
      if (this.boardScoped) {
        if (!this.scopedBoard) return [];
        if (this.mobileHomeFiltered()) return projection.results;
        const preview = (key, label, column, rows) => ({ key, label, rows, windowColumn: column,
          size: rows.length, count: this.mobileScopedTotal(column), hasMore: column !== 'open' && !this.boardQueryDirty && !!this.mobileScopedPage(column)?.continue });
        return [
          ...(projection.waiting.length ? [preview('input', 'Needs input', ':input', projection.waiting)] : []),
          preview('in_progress', 'In progress', ':progress', projection.progress),
          preview('open', 'Open', 'open', projection.open),
        ];
      }
      if (!this.mobileHomeFiltered()) return [
        ...(projection.waiting.length ? [{ key: 'input', label: 'Needs input', windowColumn: ':input', rows: projection.waiting }] : []),
        { key: 'in_progress', label: 'In progress', windowColumn: ':progress', rows: projection.progress.filter(t => !this.needsLiveInput(t)) },
        { key: 'open', label: 'Open', rows: projection.open.slice(0, 4) },
      ];
      let remaining = this._mobileWindowKey === this.mobileWindowKey() ? this._mobileWindowSize : listPageSize;
      return projection.results.flatMap(group => {
        const rows = group.rows.slice(0, remaining);
        remaining -= rows.length;
        return rows.length ? [{ ...group, rows }] : [];
      });
    },

    mobileGroupList,

    mobileListGroups() {
      if (this.mobileColumnKey) return this.mobileColumnGroups();
      return this.mobileBoardEmpty() ? [] : this.mobileHomeGroups();
    },

    mobileColumnDefinition() {
      return this.columns.find(col => col.key === this.mobileColumnKey);
    },

    mobileColumnPreference() {
      return Object.hasOwn(this.mobileColumnPreferences, this.mobileColumnKey) ? this.mobileColumnPreferences[this.mobileColumnKey] : null;
    },

    mobileSetColumnPreference(patch) {
      this.mobileColumnPreferences = { ...this.mobileColumnPreferences,
        [this.mobileColumnKey]: { ...this.mobileColumnPreference(), ...patch } };
    },

    mobileColumnQuery(value) {
      this.mobileSetColumnPreference({ query: value });
      this.mobileListFilterChanged();
    },

    mobileColumnMode() {
      return this.mobileColumnPreference()?.mode || 'day';
    },

    mobileColumnGroupPreferences() {
      const groups = this.mobileColumnPreference()?.groups?.[this.mobileColumnMode()];
      return groups && Object.keys(groups).length ? groups : null;
    },

    mobileColumnModeChange(mode) {
      if (mode === this.mobileColumnMode()) return;
      const position = this.mobileCaptureList();
      this.mobileSetColumnPreference({ mode });
      if (position) this.mobileRestoreList({ ...position, filter: this.mobileListSignature() }, false);
    },

    mobileClearColumnFilters() {
      if (this.boardFieldCount?.()) this.boardFieldSet([], '');
      this.mobileColumnQuery('');
      this.mobileProjectFilter = '';
      this.mobileAgentFilter = '';
      this.sourceFilter = '';
      if (this.needsInputOnly) this.toggleNeedsInput();
      else this.recomputeBoard();
    },

    mobileColumnRows() {
      if (this.boardScoped) return this.mobileColumnGroups().flatMap(group => group.rows);
      const key = this.mobileColumnKey;
      const col = this.mobileColumnDefinition();
      const query = this.mobileColumnPreference()?.query || '';
      const signature = this.mobileListSignature();
      const board = this._board;
      if (columnProjection?.board === board && columnProjection.col === col && columnProjection.signature === signature) return columnProjection.rows;
      const rows = col ? this.mobileMatchedRows(query, { column: key })
        .filter(ticket => this.isSecondary(ticket) || ticket.kind !== 'epic' || this.epicIsAgent(ticket)) : [];
      if (col) this._sortColumn(rows, col.statuses);
      columnProjection = { board, col, signature, rows };
      return rows;
    },

    mobileColumnTime(ticket) {
      return this.mobileColumnKey === 'human_review' ? (Date.parse(this.reviewFinishedAt(ticket)) || 0) :
        (Date.parse(ticket.finished_at) || Date.parse(ticket.updated_at) || Date.parse(ticket.created_at) || 0);
    },

    mobileColumnIncomplete() {
      return !!this.ticketsLoadError || this.ticketSourcesFailed() ||
        (!this.boardScoped && this.mobileColumnKey === 'archived' && this.secondaryArchivedCount(this.sourceFilter) > 0);
    },

    mobileColumnTotal() {
      return this.boardScoped ? this.mobileScopedTotal(this.mobileColumnKey) : this.liveTicketCount(this.mobileColumnRows());
    },

    mobileColumnCount() {
      if (this.boardScoped) {
        if (!this.scopedBoard) return '';
        const count = this.mobileColumnTotal();
        const oldest = this.mobileColumnKey === 'human_review' && this.scopedBoard.columns?.human_review?.oldest;
        const scope = this.ticketsLoadError ? ' at last refresh' : this.ticketSourcesFailed() ? ' from ' + this.mobileAvailableSources() : '';
        const label = scope ? (count === 1 ? 'match' : 'matches') : (count === 1 ? 'ticket' : 'tickets');
        return `${count} ${label}${scope}` +
          (oldest ? ' · Oldest ' + this.noteAgo(oldest) : '');
      }
      const rows = this.mobileColumnRows().filter(t => !this.serverOffline(t));
      const oldest = this.mobileColumnKey === 'human_review' && rows.reduce((min, ticket) => {
        const time = this.mobileColumnTime(ticket);
        return time > 0 ? Math.min(time, min) : min;
      }, Infinity);
      return `${rows.length} ${rows.length === 1 ? 'ticket' : 'tickets'}${this.mobileColumnIncomplete() ? ' in loaded tickets' : ''}` +
        (oldest && Number.isFinite(oldest) ? ' · Oldest ' + this.noteAgo(new Date(oldest).toISOString()) : '');
    },

    mobileScopedColumnGroups() {
      const column = this.mobileColumnKey;
      const mode = this.mobileColumnMode();
      const prefs = this.mobileColumnGroupPreferences();
      const labels = { today: 'Today', yesterday: 'Yesterday', week: '2–6 days ago', older: 'Older', undated: 'Undated' };
      const first = this.scopedBoard?.groups?.[0]?.key;
      return (this._scopedBoardGroups || this.scopedBoard?.groups || []).map(({ key, order, count, staleOnly }) => {
        const expanded = prefs?.[key]?.expanded ?? (key === first || !!staleOnly);
        const page = expanded && this.mobileScopedPage(column, key);
        const label = key.startsWith('project:') ? key.slice('project:'.length) || 'No project'
          : key.startsWith('month:') ? new Date(order).toLocaleDateString(undefined, { month: 'long', year: 'numeric' })
            : (Object.hasOwn(labels, key) ? labels[key] : key);
        const rows = page?.tickets || [];
        return { key: mode + '/' + key, groupKey: key, label, order, count, expanded, rows, size: rows.length,
          windowColumn: column, windowGroup: key, hasMore: !this.boardQueryDirty && !!page?.continue };
      });
    },

    mobileColumnGroups() {
      if (!this.mobileColumnDefinition() || this.mobileColumnRouteError) return [];
      if (this.boardScoped) return this.mobileScopedColumnGroups();
      const mode = this.mobileColumnMode();
      const now = new Date();
      const today = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
      const offset = days => new Date(now.getFullYear(), now.getMonth(), now.getDate() - days).getTime();
      const groups = new Map();
      for (const ticket of this.mobileColumnRows()) {
        const time = this.mobileColumnTime(ticket);
        const project = this.ticketProjectName(ticket);
        let key, label, order;
        if (mode === 'project') {
          key = 'project:' + (project || ''); label = project || 'No project'; order = 0;
        } else if (!time) {
          key = 'undated'; label = 'Undated'; order = -1;
        } else if (time >= today) {
          key = 'today'; label = 'Today'; order = today;
        } else if (time >= offset(1)) {
          key = 'yesterday'; label = 'Yesterday'; order = offset(1);
        } else if (time >= offset(6)) {
          key = 'week'; label = '2–6 days ago'; order = offset(6);
        } else if (this.mobileColumnKey === 'done') {
          const date = new Date(time);
          order = new Date(date.getFullYear(), date.getMonth(), 1).getTime();
          key = 'month:' + order;
          label = date.toLocaleDateString(undefined, { month: 'long', year: 'numeric' });
        } else {
          key = 'older'; label = 'Older'; order = 0;
        }
        if (!groups.has(key)) groups.set(key, { key, label, order, rows: [] });
        groups.get(key).rows.push(ticket);
      }
      return [...groups.values()].sort((a, b) => b.order - a.order || a.label.localeCompare(b.label)).map((group, index) => {
        const state = this.mobileColumnPreference()?.groups?.[mode]?.[group.key];
        const expanded = state?.expanded ?? index === 0;
        const size = state?.size || listPageSize;
        return { ...group, key: mode + '/' + group.key, groupKey: group.key, expanded,
          count: group.rows.length, size, rows: expanded ? group.rows.slice(0, size) : [], hasMore: expanded && group.rows.length > size };
      });
    },

    mobileSetColumnGroup(group, patch) {
      const mode = this.mobileColumnMode();
      const groups = this.mobileColumnPreference()?.groups || {};
      const previous = this.mobileColumnGroupPreferences();
      this.mobileSetColumnPreference({ groups: { ...groups,
        [mode]: { ...previous,
          [group.groupKey]: { expanded: group.expanded, size: group.size, ...patch } } } });
    },

    async mobileShowMoreInGroup(group, event) {
      const list = event.currentTarget.closest('ul');
      const next = group.rows.length;
      const keyboard = event.detail === 0;
      if (this.boardScoped) {
        if (!group.hasMore) return;
        await this.showMoreBoardWindow(group.windowColumn, group.windowGroup || '');
        const page = this.mobileScopedPage(group.windowColumn, group.windowGroup || '');
        if (!(page?.tickets?.length > next)) return;
      } else this.mobileSetColumnGroup(group, { size: group.size + listPageSize });
      if (keyboard) this.$nextTick(() => {
        if (!list.isConnected) return;
        const added = [...list.querySelectorAll('[data-mobile-ticket-key]')].slice(next);
        (added.find(focusAvailable) || list.previousElementSibling?.querySelector('button'))?.focus();
      });
    },

    mobileHomeLinks() {
      const projection = this.mobileTicketList();
      return this.columns.filter(col => ['done', 'cancelled'].includes(col.key))
        .map(col => ({ key: col.key, label: col.label, count: this.boardScoped ? this.mobileScopedTotal(col.key)
          : this.liveTicketCount(projection.byColumn.get(col.key)) }))
        .concat({ key: ':epics', label: 'Epics', count: projection.epics.length });
    },

    mobileHomeLink(item) {
      if (item.key === ':epics') return this.mobileJumpTo('epics');
      return this.openMobileColumn(item.key, false, item.key + '-list');
    },

    mobileListIcon(key) {
      const paths = {
        in_progress: '<path d="m9 5 10 7-10 7z"/>',
        input: '<path d="M20 11a8 8 0 0 1-8 8H5l1.3-3.5A8 8 0 1 1 20 11Z"/>',
        open: '<circle cx="12" cy="12" r="6"/>',
        human_review: '<path d="M2 12s4-6 10-6 10 6 10 6-4 6-10 6-10-6-10-6Z"/><circle cx="12" cy="12" r="2"/>',
        done: '<path d="m5 12 4 4 10-10"/>',
        cancelled: '<path d="m6 6 12 12M18 6 6 18"/>',
        ':epics': '<rect x="4" y="8" width="16" height="12" rx="3"/><path d="M8 4h8"/>',
        ':archive': '<rect x="3" y="4" width="18" height="5" rx="1"/><path d="M5 9v11h14V9M10 13h4"/>',
        stats: '<path d="M4 4v16h16M8 16v-3m4 3V8m4 8v-5"/>',
        filters: '<path d="M4 6h16M7 12h10m-7 6h4"/>',
        add: '<path d="M5 12h14m-7-7v14"/>',
        back: '<path d="m15 18-6-6 6-6"/>',
        pause: '<path d="M9 5v14m6-14v14"/>',
        live: '<rect x="3" y="5" width="18" height="14" rx="2"/><path d="m7 9 3 3-3 3m6 0h4"/>',
        monitor: '<rect width="20" height="14" x="2" y="3" rx="2"/><path d="M8 21h8m-4-4v4"/>',
        search: '<circle cx="11" cy="11" r="6"/><path d="m16 16 4 4"/>',
        board: '<rect x="3" y="4" width="7" height="16" rx="2"/><rect x="14" y="4" width="7" height="10" rx="2"/>',
        settings: '<path d="M3 7h5m4 0h9M3 17h10m4 0h4"/><circle cx="10" cy="7" r="2"/><circle cx="15" cy="17" r="2"/>',
        automations: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3.5 2"/>',
        bots: '<rect x="4" y="7" width="16" height="12" rx="3"/><path d="M12 7V4M8 13h.01M16 13h.01"/>',
        more: '<circle cx="5" cy="12" r="1.4"/><circle cx="12" cy="12" r="1.4"/><circle cx="19" cy="12" r="1.4"/>',
      };
      const icon = Object.hasOwn(paths, key) ? paths[key] : paths.open;
      return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${icon}</svg>`;
    },

    mobileHomeTiles() {
      if (this.boardScoped) {
        const input = this.mobileScopedPage(':input')?.total ?? this.scopedBoard?.needs_input ?? 0;
        const progress = this.mobileScopedTotal(':progress');
        return [
          { key: 'in_progress', label: 'In progress', count: progress + input },
          { key: 'input', label: 'Needs input', count: input },
          { key: 'open', label: 'Open', count: this.mobileOpenTotal() },
          { key: 'human_review', label: 'Human review', count: this.mobileScopedTotal('human_review') },
        ];
      }
      const { progress, waiting, open, byColumn } = this.mobileTicketList();
      return [
        { key: 'in_progress', label: 'In progress', count: this.liveTicketCount(progress) },
        { key: 'input', label: 'Needs input', count: waiting.length },
        { key: 'open', label: 'Open', count: this.liveTicketCount(open) },
        { key: 'human_review', label: 'Human review', count: this.liveTicketCount(byColumn.get('human_review')) },
      ];
    },

    mobileHomeTile(tile) {
      if (tile.key === 'human_review') return this.openMobileColumn(tile.key, false, tile.key);
      if (tile.key === 'input') {
        const rows = this.boardScoped ? (this.mobileScopedPage(':input')?.tickets || this.mobileScopedPage(':results')?.tickets || [])
          .filter(ticket => this.needsLiveInput(ticket)) : this.mobileTicketList().waiting;
        if (tile.count === 1 && rows.length === 1) return this.openMobileTicket(rows[0]);
        return this.toggleNeedsInput();
      }
      this.mobileJumpTo(tile.key);
    },

    mobileJumpTo(key) {
      const heading = this.$refs.mobileCardList?.querySelector('#mobile-section-' + key);
      heading?.scrollIntoView({ block: 'start' });
      heading?.focus({ preventScroll: true });
    },

    mobileMoreLinks() {
      const done = this.boardScoped ? this.scopedBoard?.status_counts?.done : this._statusCounts.done;
      return [
        { key: 'stats', icon: 'stats', label: 'Stats', count: this.mobileTicketCountKnown() ? (done ?? 0).toLocaleString() + ' done' : '' },
        { key: 'archive', icon: ':archive', label: 'Archive', count: this.mobileArchiveCount?.toLocaleString() ?? '' },
        { key: 'settings', icon: 'settings', label: 'Settings' },
        { key: 'bots', icon: 'bots', label: 'Bots', badge: this.botsOpenQuestions?.() || 0 },
      ];
    },

    async mobileLoadMorePage() {
      moreRequest?.abort();
      this.mobileArchiveCount = null;
      const request = moreRequest = new AbortController();
      try {
        const { count } = await this.ticketRead(signal => this.readTicketJSON('/api/archive/count', signal, 'Could not load Archive count.'), request);
        if (request === moreRequest && !request.signal.aborted && Number.isSafeInteger(count) && count >= 0) this.mobileArchiveCount = count;
      } catch { /* The Archive page reports errors and offers a retry. */ }
      finally { if (moreRequest === request) moreRequest = null; }
    },

    mobileOpenTotal() {
      return this.boardScoped ? this.mobileScopedTotal('open') : this.liveTicketCount(this.mobileTicketList().open);
    },

    mobileHasMore() {
      return this.boardScoped ? !this.boardQueryDirty && !!this.mobileScopedPage(':results')?.continue
        : this.mobileTickets().length < this.mobileTicketList().rows.length;
    },

    mobileTickets() {
      if (this.boardScoped) return this.mobileTicketList().rows;
      const size = this._mobileWindowKey === this.mobileWindowKey() ? this._mobileWindowSize : listPageSize;
      return this.mobileTicketList().rows.slice(0, size);
    },

    mobileLoadMore() {
      if (this.boardScoped) return this.showMoreBoardWindow(':results');
      const key = this.mobileWindowKey();
      this._mobileWindowSize = (this._mobileWindowKey === key ? this._mobileWindowSize : listPageSize) + listPageSize;
      this._mobileWindowKey = key;
    },

    mobileListFilterChanged() {
      this._mobileWindowKey = '';
      if (this.$refs?.mobileCardList) this.$refs.mobileCardList.scrollTop = 0;
      this.mobileClearGesture();
      if (this.boardScoped) {
        if (this.mobileSelecting && selectionScope !== this.mobileSelectionScope()) this.mobileResetSelection();
      } else this.mobilePruneSelection();
    },

    mobileListSignature() {
      return this.mobileColumnKey ? JSON.stringify([this.mobileColumnKey, this.mobileColumnPreference()?.query || '',
        this.mobileColumnMode(), this.mobileProjectFilter, this.mobileAgentFilter, this.sourceFilter, this.needsInputOnly,
        this.boardFieldSelection]) : this.mobileWindowKey();
    },

    mobileAcceptDetail(ticket, kind = 'ticket') {
      if (this.isMobile) this.acceptMobileDetailRoute(ticket, kind);
    },

    mobileVisibleListControl(el, bounds) {
      return focusAvailable(el) && intersectsList(el, bounds);
    },

    mobileCaptureList(focusKey) {
      const list = this.$refs?.mobileCardList;
      if (!list) return null;
      const bounds = list.getBoundingClientRect();
      const rows = [...list.querySelectorAll('[data-mobile-ticket-key]')];
      // The list is inert under a sheet, but its rows still have a scroll position.
      const anchor = rows.find(el => intersectsList(el, bounds));
      const active = document.activeElement;
      return { filter: this.mobileListSignature(), top: list.scrollTop,
        anchor: anchor?.dataset.mobileListKey || anchor?.dataset.mobileTicketKey, offset: anchor ? anchor.getBoundingClientRect().top - bounds.top : 0,
        opener: (list.contains(active) && active.dataset.mobileListKey) || focusKey || (list.contains(active) && active.dataset.mobileTicketKey) || '' };
    },

    restoreMobileList() {
      return !!this._mobileListRestore;
    },

    _mobileListFocusFallback(list) {
      const bounds = list.getBoundingClientRect();
      return [list.querySelector('[data-mobile-list-heading]'), list.querySelector('[data-mobile-column-back]')]
        .find(el => this.mobileVisibleListControl(el, bounds)) ||
        [...list.querySelectorAll('button, input, select')].find(el => this.mobileVisibleListControl(el, bounds)) || list;
    },

    mobileRestoreList(position, focus = true) {
      if (!this.isMobile) return;
      stopListFocusRecovery();
      const sequence = ++listRestoreSequence;
      const column = this.mobileColumnKey;
      // A history entry can point past the first batch even on a fresh page load.
      this._mobileListRestore = position || 'start';
      // An SSE update can invalidate the opener before the pending board render.
      if (this._boardDirty) this.flushTicketUpdates();
      if (focus && this.boardScoped && !this.loading) this.scopedBoardQueryChanged?.({ navigation: true });
      this.$nextTick(() => {
        if (sequence !== listRestoreSequence) return;
        this._mobileListRestore = '';
        if (this._appDestroyed || !this.isMobile || this.currentView !== 'board' || this.mobileColumnKey !== column ||
            !this.mobileBoardListVisible() || (focus && blockingInteraction(this))) return;
        const list = this.$refs?.mobileCardList;
        if (!list) return;
        syncInteractionCoverage(this);
        const bounds = list.getBoundingClientRect();
        const rows = [...list.querySelectorAll('[data-mobile-ticket-key]')];
        if (!position || position.filter !== this.mobileListSignature()) list.scrollTop = 0;
        else {
          const anchor = rows.find(el => (el.dataset.mobileListKey || el.dataset.mobileTicketKey) === position.anchor && el.getClientRects().length);
          list.scrollTop = anchor ? list.scrollTop + anchor.getBoundingClientRect().top - bounds.top - position.offset : position.top;
        }
        if (!focus) return;
        const controls = rows.concat([...list.querySelectorAll('[data-mobile-list-key]')]);
        const opener = position?.opener && controls.find(el => (el.dataset.mobileListKey || el.dataset.mobileTicketKey) === position.opener &&
          this.mobileVisibleListControl(el, bounds));
        const target = opener || this._mobileListFocusFallback(list);
        target.focus({ preventScroll: true });
        if (!this.boardScoped || target === list || document.activeElement !== target) return;
        // Back can restore from cached rows before the scoped refresh arrives.
        // If that refresh removes the focused row, keep focus in the scrolled
        // list, but leave it alone if the user has focused anything else.
        listFocusObserver = new MutationObserver(() => {
          if (target.isConnected) return;
          stopListFocusRecovery();
          if (document.activeElement !== document.body || !list.isConnected || this._appDestroyed ||
              this.currentView !== 'board' || !this.mobileBoardListVisible() || blockingInteraction(this)) return;
          this._mobileListFocusFallback(list).focus({ preventScroll: true });
        });
        listFocusObserver.observe(list, { childList: true, subtree: true });
      });
    },

    mobileClearGesture() {
      rowGesture = null;
      this.mobileRevealedRow = null;
    },

    mobileRowPointerDown(event, ticket) {
      rowGesture = null;
      consumedClick = null;
      if (this.mobileSelecting || this.sheet || event.isPrimary === false || event.button !== 0 ||
          event.clientX < 24 || event.clientX > window.innerWidth - 24 || !event.target.closest('.mobile-ios-row-open') ||
          this.lifecycleBusy(ticket)) return;
      const key = this.ticketKey(ticket);
      const queue = this.lifecycleCanQueueSaved(key) && this.lifecycleCommand(key, 'queue-saved');
      const review = this.mobileReviewCommands(key);
      if (!queue && !review.length) return;
      if (this.mobileRevealedRow?.key !== key) this.mobileRevealedRow = null;
      rowGesture = { key, queue, review, pointer: event.pointerId, row: event.currentTarget, x: event.clientX, y: event.clientY, locked: false };
    },

    mobileRowPointerMove(event) {
      const gesture = rowGesture;
      if (!gesture || gesture.pointer !== event.pointerId || gesture.row !== event.currentTarget || gesture.locked) return;
      const dx = Math.abs(event.clientX - gesture.x);
      const dy = Math.abs(event.clientY - gesture.y);
      if (dy >= 12 && dy >= dx) rowGesture = null;
      else if (dx >= 12 && dx > dy * 1.35) {
        gesture.locked = true;
        gesture.row.setPointerCapture?.(gesture.pointer);
      }
    },

    mobileGestureCommandCurrent(key, command) {
      if (!command) return false;
      const ticket = this.lifecycleResolve(key);
      return !!ticket && !this.lifecycleBusy(key) && command.expected === this._lifecycleState(ticket) && this._lifecycleAllowed(ticket, command);
    },

    mobileRowPointerUp(event) {
      const gesture = rowGesture;
      if (!gesture || gesture.pointer !== event.pointerId || gesture.row !== event.currentTarget) return;
      rowGesture = null;
      if (!gesture.locked || !gesture.row.isConnected || this.sheet || this.mobileSelecting) return;
      consumedClick = { key: gesture.key, expires: Date.now() + 500 };
      const dx = event.clientX - gesture.x;
      if (dx >= 76 && this.mobileGestureCommandCurrent(gesture.key, gesture.queue)) {
        this.mobileQueueSaved(gesture.key);
      } else if (dx <= -36) {
        const commands = gesture.review.filter(command => this.mobileGestureCommandCurrent(gesture.key, command));
        const done = commands.find(command => command.id === 'move:done');
        if (dx <= -150 && done) this.dispatchLifecycle(gesture.key, done);
        else if (commands.length) this.mobileRevealedRow = { key: gesture.key, commands };
      }
    },

    mobileSuppressRowClick(event, ticket) {
      if (!event.detail || consumedClick?.key !== this.ticketKey(ticket) || consumedClick.expires < Date.now()) return;
      consumedClick = null;
      event.preventDefault();
      event.stopImmediatePropagation();
    },

    mobileSwipeActions(ticket) {
      const key = this.ticketKey(ticket);
      if (this.mobileRevealedRow?.key !== key) return [];
      return this.mobileRevealedRow.commands.filter(command => this.mobileGestureCommandCurrent(key, command));
    },

    mobileCommitSwipe(ticket, command) {
      const key = this.ticketKey(ticket);
      this.mobileClearGesture();
      if (!this.mobileGestureCommandCurrent(key, command)) return;
      if (command.id === 'queue-saved' && this.transferChoices(ticket).length) return this.openMobileRun(ticket, true);
      return this.dispatchLifecycle(key, command);
    },

    mobileResetListInteraction() {
      stopListFocusRecovery();
      this.mobileEndSelection();
      this.mobileClearGesture();
      this.closeSheet(false);
    },

    async mobileQueueSaved(ticket) {
      if (!this.lifecycleCanQueueSaved(ticket)) return;
      const key = this.ticketKey(ticket);
      const current = this.lifecycleResolve(key);
      if (this.isServer(this.ticketIdentity(key)) || this.transferChoices(current).length) return this.openMobileRun(current, true);
      return this.dispatchLifecycle(key, this.lifecycleCommand(key, 'queue-saved'));
    },

    mobileReviewCommands(subject) {
      const ticket = this.lifecycleResolve(subject);
      if (this.isSecondary(ticket) || ticket?.status !== 'human_review' || ticket.kontora !== true || this.executionActive(ticket) ||
          !this.ticketCanControl(ticket) || (ticket.kind === 'epic' && !this.epicIsAgent(ticket))) return [];
      const commands = this.lifecycleActions(ticket).filter(command => command.id === 'retry');
      const done = this.lifecycleDestinations(ticket).find(command => command.id === 'move:done');
      if (done) commands.push({ ...done, label: 'Mark done' });
      return commands.filter(command => this._lifecycleAllowed(ticket, command));
    },

    mobileSelectionAllowed(ticket) {
      if (this.isSecondary(ticket)) return false;
      if (this.mobileColumnKey === 'open') return this._lifecycleCanQueueSaved(ticket);
      return this.mobileColumnKey === 'human_review' && ticket.status === 'human_review' && ticket.kontora === true &&
        !this.executionActive(ticket) && this._lifecycleAllowed(ticket, { kind: 'move', status: 'done' });
    },

    mobileSelectionReason(ticket) {
      if (this.mobileSelectionAllowed(ticket)) return '';
      if (this.isServer(ticket)) return 'From ' + this.sourceName(ticket);
      if (this.isFolder(ticket)) return 'From another ticket folder';
      if (!this.ticketCanControl(ticket)) return 'Ticket actions unavailable';
      if (this.lifecycleNeedsReconciliation(ticket)) return 'Refresh ticket first';
      if (ticket.scheduled_at) return 'Already scheduled';
      if (!ticket.kontora) return 'Not initialized';
      if (this.executionActive(ticket)) return 'Agent running';
      return 'Unavailable for selection';
    },

    mobileEligibleSelection() {
      if (!this.mobileSelecting) return [];
      return this.mobileColumnRows().filter(ticket => this.mobileSelectionAllowed(ticket)).map(ticket => this.ticketKey(ticket));
    },

    mobileSelectionScope() {
      return JSON.stringify([this.mobileColumnKey, this.mobileColumnPreference()?.query || '',
        this.mobileProjectFilter, this.mobileAgentFilter, this.sourceFilter, this.needsInputOnly, this.boardFieldSelection]);
    },

    mobileResetSelection() {
      batchRead = null;
      selectionRows = new Map();
      selectionScope = this.mobileSelectionScope();
      this.mobileSelectionBusy = false;
      this.mobileSelection = [];
      this.mobileSelectAllMatching = false;
      this.mobileSelectionExcluded = [];
    },

    mobileStartSelection() {
      if (!['open', 'human_review'].includes(this.mobileColumnKey)) return;
      this.mobileClearGesture();
      this.mobileResetSelection();
      this.mobileSelecting = true;
    },

    mobileEndSelection() {
      this.mobileSelecting = false;
      this.mobileResetSelection();
    },

    mobilePruneSelection() {
      if (this.boardScoped || !this.mobileSelecting || !this.mobileSelection.length) return;
      const eligible = new Set(this.mobileEligibleSelection());
      this.mobileSelection = this.mobileSelection.filter(key => eligible.has(key));
    },

    mobileSelectedCount() {
      if (!this.boardScoped || !this.mobileSelectAllMatching) return this.mobileSelection.length;
      const checked = new Set(this.scopedBoard?.checkedExclusions);
      const eligible = new Set(this.scopedBoard?.eligible_excluded);
      const excluded = this.mobileSelectionExcluded.filter(key => !checked.has(key) || eligible.has(key));
      return Math.max(0, (this.scopedBoard?.eligible ?? 0) - excluded.length);
    },

    mobileIsSelected(ticket) {
      const key = this.ticketKey(ticket);
      return this.boardScoped && this.mobileSelectAllMatching
        ? this.mobileSelectionAllowed(ticket) && !this.mobileSelectionExcluded.includes(key) : this.mobileSelection.includes(key);
    },

    mobileCanSelectAll() {
      return !this.mobileSelectionBusy && (this.boardScoped ? (this.scopedBoard?.eligible ?? 0) > 0 : this.mobileEligibleSelection().length > 0);
    },

    mobileAllSelected(eligible) {
      if (this.boardScoped) {
        return this.mobileSelectedCount() > 0 && this.mobileSelectedCount() === this.scopedBoard?.eligible;
      }
      eligible ??= this.mobileEligibleSelection();
      return eligible.length > 0 && eligible.length === this.mobileSelection.length;
    },

    mobileToggleSelectAll() {
      if (this.boardScoped) {
        if (!this.mobileSelecting || this.mobileSelectionBusy || selectionScope !== this.mobileSelectionScope()) return;
        const select = !this.mobileAllSelected() && this.mobileCanSelectAll();
        this.mobileResetSelection();
        this.mobileSelectAllMatching = select;
        return;
      }
      const eligible = this.mobileEligibleSelection();
      this.mobileSelection = this.mobileAllSelected(eligible) ? [] : eligible;
    },

    mobileToggleSelected(ticket) {
      if (this.mobileSelectionBusy || !this.mobileSelectionAllowed(ticket)) return;
      const key = this.ticketKey(ticket);
      if (this.boardScoped) {
        if (selectionScope !== this.mobileSelectionScope()) return;
        if (this.mobileSelectAllMatching) {
          this.mobileSelectionExcluded = this.mobileSelectionExcluded.includes(key)
            ? this.mobileSelectionExcluded.filter(excluded => excluded !== key) : [...this.mobileSelectionExcluded, key];
          return;
        }
        if (this.mobileSelection.includes(key)) selectionRows.delete(key);
        else selectionRows.set(key, { ...ticket });
      }
      this.mobileSelection = this.mobileSelection.includes(key) ? this.mobileSelection.filter(selected => selected !== key) : [...this.mobileSelection, key];
    },

    mobileSelectionProjects() {
      if (this.boardScoped) {
        const response = this.scopedBoard;
        const projects = Object.entries(response?.facets?.project_pick || {})
          .filter(([name, count]) => name && (count > 0 || name === this.mobileProjectFilter));
        return [{ name: '', label: 'All', count: response?.project_pick_total ?? 0 }, ...projects.sort(([a], [b]) => a.localeCompare(b))
          .map(([name, count]) => ({ name, label: name, count }))];
      }
      const rows = this.mobileMatchedRows(this.mobileColumnPreference()?.query || '', { column: this.mobileColumnKey, ignoreProject: true })
        .filter(ticket => this.isSecondary(ticket) || ticket.kind !== 'epic' || this.epicIsAgent(ticket));
      const counts = new Map();
      for (const ticket of rows) {
        const name = this.ticketProjectName(ticket);
        if (name) counts.set(name, (counts.get(name) || 0) + 1);
      }
      return [{ name: '', label: 'All', count: rows.length }, ...[...counts].sort(([a], [b]) => a.localeCompare(b))
        .map(([name, count]) => ({ name, label: name, count }))];
    },

    mobileBulkDestinations() {
      const [first, ...rest] = this.boardScoped ? this.sheet?.subjectKeys || [] : this.mobileSelection;
      if (!first) return [];
      const destinations = key => this.lifecycleDestinations(key, this.mobileBatchSubjects[key]);
      let common = destinations(first).filter(command => !['todo', 'cancelled', 'paused'].includes(command.status));
      for (const key of rest) {
        if (!common.length) break;
        const allowed = new Set(destinations(key).map(destination => destination.id));
        common = common.filter(command => allowed.has(command.id));
      }
      return common;
    },

    mobileOpenBulkMore() {
      if (!this.boardScoped) {
        this.sheet = { type: 'bulk-more' };
        return;
      }
      return this.mobileReviewSubjects(subjects => this.sheet = { type: 'bulk-more', subjectKeys: this.mobileRememberBatchSubjects(subjects) });
    },

    mobileRememberBatchSubjects(rows) {
      // Retain these exact reviewed rows for off-page lifecycle subjects. The
      // batch's item identities, titles and descriptors never follow a refetch.
      this.mobileBatchSubjects = { __proto__: null, ...Object.fromEntries(rows.map(row => [this.ticketKey(row), { ...row }])) };
      return rows.map(row => this.ticketKey(row));
    },

    mobileReviewSubjects(review) {
      if (!this.mobileSelecting || this.mobileSelectionBusy || this._appDestroyed || this.needsAuth ||
          selectionScope !== this.mobileSelectionScope()) return;
      if (!this.mobileSelectAllMatching) {
        const rows = this.mobileSelection.map(key => this.lifecycleResolve(key) || selectionRows.get(key))
          .filter(row => row && this.mobileSelectionAllowed(row));
        if (rows.length) return review(rows);
        this.error = 'No selected tickets are still eligible.';
        return;
      }
      return this.mobileReadAllSelected(review);
    },

    async mobileReadAllSelected(review) {
      const request = batchRead = {};
      const scope = selectionScope;
      const excluded = new Set(this.mobileSelectionExcluded);
      const sheet = this.sheet;
      const current = () => batchRead === request && !this._appDestroyed && !this.needsAuth && this.mobileSelecting &&
        this.sheet === sheet && this.mobileSelectionScope() === scope;
      this.mobileSelectionBusy = true;
      try {
        const rows = await this.loadBoardSubjects(current);
        if (!current()) return;
        if (!Array.isArray(rows)) throw new Error('Eligible ticket list unavailable');
        const subjects = new Map();
        for (const ticket of rows) {
          const key = this.ticketKey(ticket);
          if (key && !excluded.has(key) && this.mobileSelectionAllowed(ticket)) subjects.set(key, ticket);
        }
        if (subjects.size) review([...subjects.values()]);
        else this.error = 'No selected tickets are still eligible.';
      } catch {
        if (current()) this.error = 'Could not load eligible tickets. Try again.';
      } finally {
        if (batchRead === request) {
          batchRead = null;
          this.mobileSelectionBusy = false;
        }
      }
    },

    mobileOpenBatch(id = 'queue-saved', atTime = false) {
      if (this.boardScoped) {
        if (this.sheet?.type === 'bulk-more') {
          const rows = (this.sheet.subjectKeys || []).map(key => this.mobileBatchSubjects[key]).filter(Boolean);
          return this.mobileReviewBatch(rows, id, atTime);
        }
        return this.mobileReviewSubjects(rows => this.mobileReviewBatch(rows, id, atTime));
      }
      this.mobilePruneSelection();
      return this.mobileReviewBatch(this.mobileSelection.map(key => this.lifecycleResolve(key)).filter(Boolean), id, atTime);
    },

    mobileReviewBatch(rows, id, atTime) {
      if (!rows.length) return;
      this.mobileClearGesture();
      this.scheduleDraft = '';
      this.scheduleError = null;
      if (this.boardScoped) this.mobileRememberBatchSubjects(rows);
      const items = rows.map(ticket => {
        const key = this.ticketKey(ticket);
        return { key, id: ticket.id, title: ticket.title || ticket.id, pipeline: ticket.pipeline,
          command: this.lifecycleCommand(key, { id, expected: this._lifecycleState(ticket) }), result: null };
      });
      const count = this.mobileBatchTicketCount(items);
      const title = id === 'queue-saved' ? 'Queue ' + count :
        id === 'cancel' ? 'Cancel ' + count :
          id === 'move:done' ? 'Mark ' + items.length + ' done' : (items[0].command?.label || 'Move tickets');
      this.sheet = { type: 'queue', id, atTime, title, items, phase: 'review' };
    },

    mobileBatchTicketCount(items) {
      return items.length + (items.length === 1 ? ' ticket' : ' tickets');
    },

    mobileBatchLabel(batch) {
      return batch.id === 'queue-saved' && batch.atTime ? 'Schedule ' + this.mobileBatchTicketCount(batch.items) : batch.title;
    },

    mobileBatchScheduleExpired(item) {
      return item.command.id === 'schedule' && Date.parse(item.command.body.scheduled_at) <= Date.now();
    },

    mobileBatchCanRetryCommand(item) {
      if (!item.result || ['success', 'cancelled', 'expired'].includes(item.result.outcome) ||
          (item.result.resolution && item.result.resolution !== 'retryable')) return false;
      const ticket = this.lifecycleResolve(item.key) || this.mobileBatchSubjects[item.key];
      return ticket && item.command.expected === this._lifecycleState(ticket) && this._lifecycleAllowed(ticket, item.command);
    },

    mobileBatchRetryAllowed(item) {
      return this.mobileBatchCanRetryCommand(item) && !this.mobileBatchScheduleExpired(item);
    },

    mobileBatchMessage(item) {
      const result = item.result;
      if (!result) return '';
      if (result.outcome === 'success') return 'Request accepted';
      if (result.resolution === 'refresh-required') return result.error;
      if (result.resolution === 'review-required') return result.error + ' Check the current ticket before making another request.';
      if (result.outcome === 'expired' || this.mobileBatchScheduleExpired(item)) return 'The pickup time passed. Choose a new time.';
      return result.error;
    },

    async mobileSubmitBatch(retryKey = '') {
      const batch = this.sheet;
      if (batch?.type !== 'queue' || batch.phase !== (retryKey ? 'results' : 'review')) return;
      let items = batch.items;
      if (retryKey) {
        items = items.filter(item => item.key === retryKey && this.mobileBatchCanRetryCommand(item));
        if (!items.length) return;
      } else if (batch.id === 'queue-saved' && batch.atTime) {
        const parsed = this.mobileScheduleParsed();
        if (!parsed.iso || Date.parse(parsed.iso) <= Date.now()) {
          this.scheduleError = parsed.error || 'The pickup time passed. Choose a new time.';
          return;
        }
        for (const item of items) {
          item.command = this.lifecycleCommand(item.key, { id: 'schedule', expected: item.command.expected,
            body: { scheduled_at: parsed.iso } });
        }
      }
      batch.phase = 'sending';
      const isOwner = () => this.isMobile && this.sheet === batch;
      try {
        for (const item of items) {
          if (!isOwner()) return;
          const result = await this.dispatchLifecycle(item.key, item.command, { isOwner, suppressToast: true,
            ...(this.boardScoped && { reviewedTicket: this.mobileBatchSubjects[item.key] }) });
          if (!isOwner()) return;
          item.result = result;
        }
        if (batch.items.every(item => item.result?.outcome === 'success')) {
          this.closeSheet();
          this.mobileEndSelection();
        }
      } finally { batch.phase = 'results'; }
    },

    async mobileReadBatchResult(item) {
      const batch = this.sheet;
      if (batch?.type !== 'queue' || batch.phase !== 'results' || item.result?.resolution !== 'refresh-required') return;
      batch.phase = 'refreshing';
      try {
        const resolution = await this.lifecycleReconcile(item.key, item.result.reconciliationId);
        if (this.sheet === batch) item.result = { ...item.result, resolution };
      } finally { batch.phase = 'results'; }
    },

    mobileTicketStatus(ticket) {
      if (this.isServer(ticket)) {
        if ((this.mobileColumnKey || this.mobileHomeFiltered()) && this.needsLiveInput(ticket)) return 'Needs input';
        return this.detailStatusLabel(ticket.status);
      }
      if (ticket.status === 'todo') return 'Queued';
      if (ticket.status === 'human_review') return 'Human review';
      if (ticket.status === 'paused') return 'Paused';
      return this.columns.find(col => col.key === ticket.status)?.label || this.statusLabel(ticket.status);
    },

    async mobileNavigate(view) {
      this.closeSheet();
      if (this.currentView === view && view !== 'board' &&
          !(view === 'automations' && (this.automationsDetail || this.automationsEditing))) return true;
      return this.navigateDestination({ view });
    },

    mobileOpenAssistant(ticket) {
      if (!this.isMobile || this._appDestroyed) return false;
      if (this.currentView === 'assistant' && !ticket) return true;
      return this.navigateDestination({ view: 'assistant', assistantTicket: ticket?.id ? {
        id: ticket.id, source: ticket.source || 'primary', kind: ticket.kind === 'epic' ? 'epic' : '',
      } : null });
    },

    mobileAssistantReturnRoute(ticket = this.mobileAssistantContext) {
      const epic = ticket?.kind === 'epic' && !this.isSecondary(ticket);
      return { view: 'board', ticketId: epic ? null : ticket?.id, epicId: epic ? ticket.id : null, source: ticket?.source };
    },

    mobileAssistantBack() {
      if (!this._traverseMobileParent('assistant')) {
        return this.navigateDestination({ ...this.mobileAssistantReturnRoute(), replace: true });
      }
    },

    // Shared by the list template and scoped board reads: split ticket detail
    // leaves Tickets interactive, but single-pane or epic detail replaces it.
    mobileBoardListVisible() {
      return !this.selectedEpic && (!this.selectedTicket || this.mobileLayout === 'duo-split');
    },

    _updateMobileLayout(coarse) {
      const width = window.innerWidth;
      const wideMobile = width >= 768 && width < 1100 && !!coarse;
      const mobile = width < 768 || wideMobile;
      const style = mobile && window.getComputedStyle?.(document.documentElement);
      const left = parseFloat(style?.getPropertyValue?.('--mobile-safe-left')) || 0;
      const right = parseFloat(style?.getPropertyValue?.('--mobile-safe-right')) || 0;
      const bottom = parseFloat(style?.getPropertyValue?.('--mobile-safe-bottom')) || 0;
      // Leave room for the rail's top spacing, four ticket actions and navigation dock.
      const railFits = window.innerHeight - bottom >= 550;
      const split = wideMobile && railFits;
      const insetSide = railFits && Math.max(left, right) >= 44 ? (left > right ? 'left' : 'right') : '';
      const portrait = railFits && !insetSide && width >= 600 && window.innerHeight > width;
      const layout = split ? 'duo-split' : !mobile ? 'desktop' : portrait ? 'duo-portrait' : 'phone';
      const side = mobile ? insetSide || (split ? 'right' : '') : '';
      const changed = this.mobileLayout !== layout || this.mobileRailSide !== side;
      const focused = changed && this.isMobile && mobile ? document.activeElement : null;
      const list = this.$refs?.mobileCardList;
      if (changed && list && this.mobileBoardListVisible()) duoListPosition = this.mobileCaptureList();
      if (this.isMobile !== mobile && this.selectedEpic && this.epicEditingBrief) {
        this.epicEditingBrief = false;
        void this.epicFlushBrief();
      }
      if (!mobile && this.selectedEpic && this.epicTab === 'brief') this.epicTab = 'children';
      this.isMobile = mobile;
      this.mobileLayout = layout;
      this.mobileRailSide = side;
      if (!changed) return;
      if (!mobile || !this.mobileBoardListVisible()) stopListFocusRecovery();
      this.$nextTick(() => {
        if (this._appDestroyed || this.mobileLayout !== layout || this.mobileRailSide !== side) return;
        const restoreList = this.currentView === 'board' && this.mobileBoardListVisible() && duoListPosition;
        if (restoreList) {
          this.mobileRestoreList(restoreList, false);
          duoListPosition = null;
        }
        this.syncDetailCoverage();
        if (!focused || focused === document.body) return;
        if (!restoreList) this._restoreMobileLayoutFocus(focused);
        else {
          // Reveal the focus target after list restoration, which can scroll it away.
          this.$nextTick(() => {
            if (this._appDestroyed || this.mobileLayout !== layout || this.mobileRailSide !== side) return;
            this._restoreMobileLayoutFocus(focused);
          });
        }
      });
    },

    _focusMobileActionCounterpart(opener) {
      const action = opener?.dataset?.mobileAction;
      if (!action) return false;
      const target = [...document.querySelectorAll('[data-mobile-action]')].find(el =>
        el !== opener && el.dataset.mobileAction === action && canReturnInteractionFocus(this, el));
      if (!target) return false;
      target.scrollIntoView({ block: 'nearest', inline: 'nearest' });
      target.focus({ preventScroll: true });
      return true;
    },

    _restoreMobileLayoutFocus(opener) {
      if (blockingInteraction(this)) return;
      const active = document.activeElement;
      if (active !== document.body && focusAvailable(active)) return;
      if (this._focusMobileActionCounterpart(opener)) return;
      const target = [...document.querySelectorAll('.mobile-detail-tabs button[aria-pressed="true"], .mobile-bottom-nav button[aria-current="page"]')].find(focusAvailable);
      target?.focus({ preventScroll: true });
    },

    initMobile() {
      if (lifecycle || this._appDestroyed) return;
      const owner = lifecycle = { listeners: [], watches: [], frame: null, styles: [] };
      const listen = (target, name, handler, options) => {
        if (!target?.addEventListener) return;
        target.addEventListener(name, handler, options);
        owner.listeners.push(() => target.removeEventListener(name, handler, options));
      };
      const pointer = window.matchMedia?.('(pointer: coarse)');
      const update = () => {
        if (lifecycle !== owner || this._appDestroyed) return;
        if (owner.frame !== null) return;
        owner.frame = requestAnimationFrame(() => {
          owner.frame = null;
          if (lifecycle === owner && !this._appDestroyed) this._updateMobileViewport();
        });
      };
      const resize = () => {
        this.mobileClearGesture();
        this._updateMobileLayout(pointer?.matches);
        update();
      };
      listen(window, 'resize', resize);
      listen(pointer, 'change', resize);
      const viewport = window.visualViewport;
      listen(viewport, 'resize', update);
      listen(viewport, 'scroll', update);
      listen(document, 'keydown', e => this._mobileSheetKeydown(e), true);
      listen(document, 'focusin', e => {
        stopListFocusRecovery();
        this._mobileSheetFocusin(e);
        this._mobileTerminalFocusin(e);
        update();
      }, true);
      listen(document, 'focusout', e => this._mobileTerminalFocusout(e), true);
      if (this.$watch) {
        const unwatch = this.$watch('sheet', () => {
          if (lifecycle === owner && !this._appDestroyed) {
            if (this.sheet) this.mobileClearGesture();
            this._syncMobileSheet();
          }
        });
        if (typeof unwatch === 'function') owner.watches.push(unwatch);
        for (const key of ['searchQuery', 'mobileStatusFilter', 'mobileProjectFilter', 'mobileAgentFilter', 'needsInputOnly', 'sourceFilter']) {
          const stop = this.$watch(key, () => this.mobileListFilterChanged());
          if (typeof stop === 'function') owner.watches.push(stop);
        }
        for (const key of ['currentView', 'selectedTicket', 'selectedEpic']) {
          const stop = this.$watch(key, () => {
            if (lifecycle !== owner || this._appDestroyed) return;
            if (key === 'selectedTicket' && (this.sheet?.ticketMenu || ['run-settings', 'related'].includes(this.sheet?.type)) &&
                !this.sameTicket(this.sheet.ticket, this.selectedTicket)) this.closeSheet(false);
            this.$nextTick(() => {
              if (lifecycle !== owner || this._appDestroyed) return;
              this.syncDetailCoverage();
              if (key === 'currentView' && this.currentView === 'board') {
                if (this._applyingRoute == null) this.resumeSuspendedOutput?.();
                this.restoreDetailScroll();
              }
            });
          });
          if (typeof stop === 'function') owner.watches.push(stop);
        }
      }
      this._updateMobileLayout(pointer?.matches);
      this._updateMobileViewport();
      this._syncMobileSheet();
    },

    destroyMobile() {
      const owner = lifecycle;
      lifecycle = null;
      stopListFocusRecovery();
      ++descriptionSequence;
      moreRequest?.abort();
      this.mobileResetTerminalInput();
      this.closeAgentPicker(false);
      this.flushEditSave();
      this.editingBody = false;
      this.closeSheet(false);
      if (!owner) return;
      owner.listeners.forEach(remove => remove());
      owner.watches.forEach(remove => remove());
      if (owner.frame !== null) cancelAnimationFrame(owner.frame);
      owner.styles.forEach(({ name, value, priority }) => {
        const style = document.documentElement.style;
        if (value) style.setProperty(name, value, priority);
        else style.removeProperty(name);
      });
    },

    mobileViewportHeight: 0,

    mobileTerminalReading() {
      return this.isMobile && this.currentView === 'board' && this.terminalWanted() && !this.mobileTerminalTyping();
    },

    mobileTerminalPause() {
      const subject = this.selectedTicket || this.selectedEpic;
      const command = this.lifecycleCommand(subject, 'pause');
      return command && this._lifecycleAllowed(this.lifecycleResolve(subject), command) ? command : null;
    },

    mobilePauseTerminal() {
      const command = this.mobileTerminalPause();
      if (command) return this.dispatchLifecycle(command.ticketKey, command);
    },

    mobileTerminalCompact() {
      var session = this.selectedEpic ? this.epicTab === 'session' : this.detailTab === 'terminal';
      return this.isMobile && session &&
        (this.mobileTerminalTyping() || (this.mobileViewportHeight > 0 && this.mobileViewportHeight < 500));
    },

    mobileViewportGeometry() {
      const viewport = window.visualViewport;
      const positive = (value, fallback) => Number.isFinite(value) && value > 0 ? value : fallback;
      const offset = value => Number.isFinite(value) && value >= 0 ? value : 0;
      const top = offset(viewport?.offsetTop);
      const height = positive(viewport?.height, window.innerHeight);
      return {
        top, left: offset(viewport?.offsetLeft),
        width: positive(viewport?.width, window.innerWidth), height,
        bottom: Math.max(0, window.innerHeight - top - height),
      };
    },

    _updateMobileViewport() {
      if (!lifecycle) return;
      const owner = lifecycle;
      const geometry = this.mobileViewportGeometry();
      this.mobileViewportHeight = geometry.height;
      this.$nextTick(() => {
        if (lifecycle !== owner || this._appDestroyed) return;
        this._mobileResizeComposers();
        if (this.isMobile || window.matchMedia?.('(pointer: coarse)').matches) this._revealCompactField(geometry);
      });
      const style = document.documentElement.style;
      Object.entries(geometry).forEach(([key, value]) => {
        const name = '--mobile-vv-' + key;
        if (!lifecycle.styles.some(saved => saved.name === name)) {
          lifecycle.styles.push({ name, value: style.getPropertyValue(name), priority: style.getPropertyPriority(name) });
        }
        style.setProperty(name, value + 'px');
      });
    },

    _revealCompactField({ top, height, bottom }) {
      if (bottom < 1 && top < 1) return;
      const field = document.activeElement;
      if (!field?.matches('input:not(.sr-only), textarea:not(.xterm-helper-textarea), select, [contenteditable="true"]')) return;
      const scroller = field.closest('[data-compact-scroll], [data-dialog-panel]');
      if (!scroller) return;
      const bounds = scroller.getBoundingClientRect();
      const start = Math.max(top, bounds.top) + 8;
      const end = Math.min(top + height, bounds.bottom) - 8;
      if (end <= start) return;
      const rect = field.getBoundingClientRect();
      if (rect.top < start || rect.height > end - start) scroller.scrollTop += rect.top - start;
      else if (rect.bottom > end) scroller.scrollTop += rect.bottom - end;
    },

    mobileBreakpointChanged() {
      if (this.runConfirmOpen) this.closeRunConfirm(false);
      if (this.moveRunTicket) this.closeMoveRun(false);
      listProjection = null;
      columnProjection = null;
      this.mobileResetListInteraction();
      this.mobileResetTerminalInput();
      ++descriptionSequence;
      this.flushEditSave();
      this.editingBody = false;
      this.closeSheet(false);
      this.mobileAssistantBreakpointChanged?.();
    },

    // Navigation guards must run before this cleanup.
    mobileBeforeNavigate(view) {
      if (view === this.currentView) return;
      this.resetTicketInputDraft?.();
      this.cancelTicketDocument?.();
      this.closeRunSettings?.();
      if (this.moveRunTicket) this.closeMoveRun(false);
      if (this.runConfirmOpen) this.closeRunConfirm(false);
      if (this.currentView === 'assistant') this.mobileAssistantLeave();
      if (this.currentView === 'more') moreRequest?.abort();
      this.rememberDetailView();
      this.mobileResetTerminalInput();
      ++descriptionSequence;
      if (this.isMobile) {
        this.flushEditSave();
        this.editingBody = false;
      }
      this.closeSheet(false);
    },

    mobileCanEditDescription() {
      return this.isMobile && this.currentView === 'board' && this.detailTab === 'ticket' && !this.detailLoading &&
        this.ticketDescriptionLoaded() && !!this.selectedTicket &&
        !this.isSecondary(this.selectedTicket) && this.editorCanEdit(this.selectedTicket) && !this.editorClaimLocked();
    },

    mobileDescriptionFocused() {
      return this.editing && this.editingBody && this.mobileCanEditDescription();
    },

    async mobileBeginDescriptionEdit() {
      if (!this.mobileCanEditDescription()) return false;
      const sequence = ++descriptionSequence;
      const key = this.ticketKey(this.selectedTicket);
      const detailSequence = this._ticketDetailSeq;
      // Reinitializing an active editor would replace an unsaved draft.
      const starting = this.editing ? null : this.startEditing();
      const generation = this._editorGeneration;
      if (starting) await starting;
      if (sequence !== descriptionSequence || this._appDestroyed || detailSequence !== this._ticketDetailSeq ||
          generation !== this._editorGeneration || this.ticketKey(this.selectedTicket) !== key ||
          !this.editing || !this.mobileCanEditDescription()) return false;
      this.editingBody = true;
      await this.$nextTick();
      if (sequence !== descriptionSequence || this._appDestroyed || !this.mobileCanEditDescription() || !this.editingBody ||
          detailSequence !== this._ticketDetailSeq || this.ticketKey(this.selectedTicket) !== key || generation !== this._editorGeneration) return false;
      if (!blockingInteraction(this)) this.$refs.mobileDescriptionEditor?.focus({ preventScroll: true });
      return true;
    },

    mobileDescriptionInput(value) {
      if (!this.editing || !this.mobileCanEditDescription()) return;
      // Explicit assignment works with or without x-model listener ordering.
      this.editForm.body = value;
      this.debounceSaveEdit();
    },

    mobileFinishDescriptionEdit() {
      ++descriptionSequence;
      const saved = this.flushEditSave();
      this.editingBody = false;
      return saved;
    },

    // Native picker popovers stay in the sheet's DOM subtree.
    _syncMobileSheet() {
      if (!lifecycle || this._appDestroyed) return;
      const sheet = this.isMobile ? this.sheet : null;
      if (sheetFocus?.sheet === sheet) return;
      const returnFocus = sheetFocus?.returnFocus || document.activeElement;
      const keepCoverage = !!(sheet && sheetFocus?.dialog);
      this._releaseMobileSheetFocus(!sheet, keepCoverage);
      if (!sheet) return;
      const owner = lifecycle;
      const focus = sheetFocus = { sheet, returnFocus, dialog: null };
      this.$nextTick(() => {
        if (lifecycle !== owner || sheetFocus !== focus || this.sheet !== sheet || !this.isMobile || this._appDestroyed) return;
        const dialog = document.querySelector('[data-mobile-sheet-dialog]') || document.querySelector('.sheet-panel');
        if (!dialog) return;
        focus.dialog = dialog;
        syncInteractionCoverage(this);
        this._focusMobileSheet();
      });
    },

    _releaseMobileSheetFocus(restore, keepCoverage = false) {
      const focus = sheetFocus;
      sheetFocus = null;
      syncInteractionCoverage(this, keepCoverage);
      if (!focus || !restore || activeDialog(this)) return;
      if (canReturnInteractionFocus(this, focus.returnFocus)) {
        focus.returnFocus.focus({ preventScroll: true });
        return;
      }
      if (this._focusMobileActionCounterpart(focus.returnFocus)) return;
      const target = document.querySelector('[data-mobile-focus-fallback]');
      if (canReturnInteractionFocus(this, target)) target.focus({ preventScroll: true });
      else this.focusMobileDetail?.();
    },

    _focusMobileSheet() {
      const dialog = sheetFocus?.dialog;
      if (!dialog || activeDialog(this) || !focusAvailable(dialog)) return;
      const items = this._mobileSheetFocusable();
      const initial = items.find(el => el.hasAttribute('data-mobile-sheet-initial-focus'));
      (initial || items[0] || dialog).focus({ preventScroll: true });
    },

    _mobileFocusAvailable(el) {
      return focusAvailable(el);
    },

    _mobileSheetFocusable() {
      const dialog = sheetFocus?.dialog;
      return dialog ? dialogFocusable(dialog) : [];
    },

    // The picker calls this with its trigger on Tab, so closing the top-layer
    // panel advances within the sheet rather than escaping to the page behind.
    mobileSheetTab(event, from) {
      const dialog = sheetFocus?.dialog;
      if (!dialog || !this.sheet || !this.isMobile || activeDialog(this)) return false;
      return stepDialogTab(event, dialog, from);
    },

    _mobileSheetKeydown(event) {
      if (!sheetFocus?.dialog || !this.sheet || !this.isMobile || activeDialog(this) || event.defaultPrevented) return;
      if (this._agentPickerOpenHost) {
        if (event.key !== 'Escape') return;
        event.preventDefault();
        event.stopImmediatePropagation();
        this.closeAgentPicker(true);
        return;
      }
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopImmediatePropagation();
        this.closeSheet();
      } else if (event.key === 'Tab') this.mobileSheetTab(event);
    },

    _mobileSheetFocusin(event) {
      const dialog = sheetFocus?.dialog;
      if (!dialog || !this.sheet || !this.isMobile || activeDialog(this) || dialog.contains(event.target)) return;
      if (this.agentPickerOwnsTarget(event.target)) return;
      (this._mobileSheetFocusable()[0] || dialog).focus({ preventScroll: true });
    },

    // A ticket "has a run" once it leaves the draft/queued states; that's when
    // the terminal/logs tabs and the detail tab bar appear.
    mobileHasRun(t) {
      if (!t || this.isFolder(t) || (t.kind === 'epic' && !this.epicIsAgent(t))) return false;
      if (!['open', 'todo'].includes(t.status) || (t.history || []).length > 0) return true;
      return this.sameTicket(this.selectedTicket, t) && (this.currentTicketCost()?.tracked_runs || 0) > 0;
    },
    mobileFirstTab() {
      if (!this.executionActive(this.selectedTicket)) return 'logs';
      return this.hasLiveTerminal(this.selectedTicket) ? 'terminal' : 'activity';
    },
    mobileFirstTabLabel() {
      return { terminal: 'Terminal', activity: 'Activity', logs: 'Logs' }[this.mobileFirstTab()];
    },

    mobileTicketTabsStyle() {
      if (!this.isMobile || !this.selectedTicket) return {};
      const plugins = this.boardDetailOpen() && this.pluginTabs().length;
      if (!plugins && !this.artifactGroups().length) return {};
      return { gridTemplateColumns: 'none', gridAutoFlow: 'column', gridAutoColumns: 'minmax(84px, max-content)', overflowX: 'auto' };
    },

    // Workflow links and saved panes can select a tab outside the visible strip.
    revealMobileTab(nav, tab) {
      if (!tab) return;
      this.$nextTick(() => {
        if (nav.scrollWidth > nav.clientWidth) {
          nav.querySelector('[aria-pressed="true"]')?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        }
      });
    },

    mobilePanel() {
      if (['terminal', 'activity', 'logs'].includes(this.detailTab)) return 'output';
      return this.detailTab === 'diff' ? 'changes' : this.detailTab;
    },

    mobileSwitchPanel(panel) {
      if (panel === 'output' && this.mobilePanel() === 'output') return;
      if (panel === 'output') {
        const t = this.selectedTicket;
        const mode = !this.mobileHasRun(t) || (this.activityStage !== null && this._activityExplicit) ? 'activity' : this.mobileFirstTab();
        return this.mobileSwitchTab(mode);
      }
      this.mobileSwitchTab(panel === 'changes' ? 'diff' : panel);
    },
    mobileTagLabel(t) {
      return t?.pipeline || this.pathBasename(t?.path) || '—';
    },

    async openMobileTicket(t, navigation = ++this._navigationSeq, lookupCurrent) {
      if (this.currentView === 'board' && this.mobileBoardListVisible()) duoListPosition = this.mobileCaptureList();
      if (this.currentView !== 'board') {
        if (await this.gotoView('board', navigation, { view: 'board', ticketId: t.id, source: t.source }) === false) return;
        if (navigation !== this._navigationSeq) return;
      }
      await this.selectTicket(t, navigation, lookupCurrent);
      if (navigation !== this._navigationSeq || !this.sameTicket(this.selectedTicket, t)) return;
      // The board card lacks detail fields, so the summary check runs on the
      // full ticket selectTicket fetched.
      if (this.detailTab === 'logs' && this.summaryFirst(this.selectedTicket)) {
        this.detailTab = 'ticket';
        this._activateTicketPane('ticket');
      }
      // selectTicket() applies the desktop tab heuristics, which only fetch logs
      // when the ticket carries history. The mobile logs tab needs them either
      // way, so load them here if nothing started (logViewLoading is set
      // synchronously when selectTicket did kick off a fetch).
      if (this.detailTab === 'logs' && this.logViewContent === null && !this.logViewLoading) {
        this.mobileSwitchTab('logs');
      }
    },

    mobileSwitchTab(tab, { logStage = null } = {}) {
      if (!this.selectedTicket || (!['ticket', 'notes', 'diff', 'terminal', 'activity', 'logs', 'artifacts'].includes(tab) && !this.pluginTabAvailable?.(tab)) ||
          (tab === 'artifacts' && !this.artifactGroups().length) ||
          (this.isFolder(this.selectedTicket) && ['terminal', 'logs'].includes(tab)) ||
          (this.serverOffline(this.selectedTicket) && ['terminal', 'logs', 'activity', 'diff'].includes(tab))) return;
      if (tab === 'artifacts' && this.detailTab === tab) return;
      if (tab === 'terminal' && !this.hasLiveTerminal(this.selectedTicket)) {
        if (this.executionActive(this.selectedTicket)) {
          this._resetActivity();
          this.terminalRW = false;
        }
        tab = 'activity';
      }
      if (tab !== this.detailTab) this.rememberDetailView();
      if (tab !== 'ticket' && this.editing) this.mobileFinishDescriptionEdit();
      if (tab !== this.detailTab) {
        if (this.detailTab === 'artifacts') this.closeArtifact();
        this._invalidateStageLogs();
        this._invalidateRawLog();
      }
      if (tab !== 'activity') {
        this._activityLoadSeq++;
        this.activityLoading = false;
      }
      this._stopActivityPoll();
      this.detailTab = tab;
      this.activeTab = tab === 'terminal' ? 'session' : tab;
      this._activateTicketPane(tab);
      if (tab === 'diff') this.fetchChanges(this.ticketKey(this.selectedTicket));
      this.restoreDetailScroll();
      if (tab === 'terminal') {
        this.logViewContent = null;
        this.logViewStage = null;
        this.openTerminal();
      } else {
        if (this.terminalOpen) this.closeTerminal();
        if (tab === 'logs') {
          var t = this.selectedTicket;
          var stage = logStage ?? (this._activityExplicit ? this.activityStage : t.stage);
          if (!stage && t.history && t.history.length) stage = t.history[t.history.length - 1].stage;
          this.fetchStageLogs(this.ticketKey(t), stage);
        } else if (tab === 'activity' && !this.isFolder(this.selectedTicket)) {
          var target = this._activityExplicit && this.activityStage !== null
            ? { stage: this.activityStage, run: this.activityRun } : this.activityTarget();
          if (target && !this.activityLoading && (!this.activity || target.stage !== this.activityStage || target.run !== this.activityRun)) {
            this.fetchActivity(target.stage, target.run);
          } else if (this.activity?.live) {
            this._armActivityPoll(this.activityStage, this.activityRun, true);
          }
        }
      }
    },

    get mobileTicketProgress() {
      const ticket = this.selectedTicket;
      const stages = this.stageRibbon();
      const start = this.displayStage();
      const runs = Math.max(ticket?.history?.length || 0, this.currentTicketCost()?.tracked_runs || 0);
      const fresh = ['open', 'todo'].includes(ticket?.status) && !runs && !this.executionActive(ticket);
      const current = stages.findIndex(stage => stage.name === ticket?.stage);
      return {
        stages: fresh ? stages.map(stage => ({ ...stage, state: stage.name === start ? 'start' : 'queued' })) : stages,
        start,
        runs,
        position: current >= 0 ? (current + 1) + ' of ' + stages.length : '',
        total: stages.some(stage => stage.runs || stage.seconds) ? this.formatSeconds(stages.reduce((sum, stage) => sum + stage.seconds, 0)) + ' total' : '',
      };
    },

    get mobileTicketDependencies() {
      const { total, done, holder } = this.dependsOn();
      const blocker = holder || this.ticketBlocker(this.selectedTicket)?.ref;
      const remaining = Math.max(total - done, blocker ? 1 : 0);
      return { total, done, remaining, blocker };
    },

    mobileTicketStatusWord(ticket) {
      const label = this.workflowStatusLabel(ticket);
      return label.charAt(0).toUpperCase() + label.slice(1);
    },

    mobileRelationStatus(ref) {
      return !this.relationKnown(ref) || ref.missing ? 'not found' : this.workflowStatusLabel(ref);
    },

    mobileBlockerProgress(ref) {
      if (!ref || ref.missing || !this.relationKnown(ref)) return '';
      const blocker = this.lifecycleResolve(ref) || ref;
      if (ref.waits_on?.open) return ref.waits_on.open + ' of ' + ref.waits_on.total + ' still open';
      if (!blocker.started_at && ['open', 'todo'].includes(blocker.status)) return 'Not started';
      return this.childStageLine(blocker) === '—' ? '' : this.childStageLine(blocker);
    },

    mobileTicketLiveAge() {
      const started = Date.parse(this.selectedTicket?.started_at);
      return Number.isFinite(started) ? this.formatSeconds(Math.max(0, Math.floor((this.now - started) / 1000))) : '';
    },

    mobileRelationGroups() {
      const ticket = this.selectedTicket;
      return [
        { name: 'Dependencies', refs: ticket?.deps || [] },
        { name: 'Related', refs: this.relatedRefs() },
        { name: 'Parent', refs: ticket?.parent ? [ticket.parent] : [] },
        { name: 'Unblocks', refs: ticket?.blocks || [] },
        { name: 'Children', refs: this.childRows() },
      ].filter(group => group.refs.length);
    },

    mobileRelatedSummary() {
      const groups = this.mobileRelationGroups();
      const refs = groups.find(group => group.name === 'Related')?.refs || groups[0]?.refs || [];
      return [...refs.slice(0, 2).map(ref => ref.id + ' ' + this.mobileRelationStatus(ref).toLowerCase()),
        refs.length > 2 ? '+' + (refs.length - 2) + ' more' : ''].filter(Boolean).join(' · ');
    },

    mobileOpenTicketSubSheet(type) {
      if (!this.selectedTicket || this.detailLoading) return;
      this.sheet = { type, ticket: this.selectedTicket };
      if (type === 'run-settings') this._activateTicketPane(type);
      this._syncMobileSheet();
    },

    mobileDescriptionPreview() {
      let observer, frame = null;
      return {
        expanded: false,
        clipped: false,
        init() {
          const update = () => {
            frame = null;
            const { prose, preview } = this.$refs;
            if (prose && preview) this.clipped = prose.scrollHeight > preview.clientHeight + 1;
          };
          // Changing the Show more button can reflow the observed preview.
          // Measure and publish once outside the current resize delivery.
          observer = new ResizeObserver(() => {
            if (frame === null) frame = requestAnimationFrame(update);
          });
          observer.observe(this.$refs.prose);
          observer.observe(this.$refs.preview);
        },
        destroy() {
          observer?.disconnect();
          if (frame !== null) cancelAnimationFrame(frame);
        },
      };
    },

    mobileTicketCostLabel() {
      var cost = this.currentTicketCost();
      var label = this.costLabel(cost);
      if (!label) return '';
      if (cost.priced_runs < cost.tracked_runs) {
        label += ' (' + cost.priced_runs + '/' + cost.tracked_runs + ' runs priced)';
      }
      return 'est. ' + label;
    },

    mobileStageLabel(seg) {
      if (!seg.cost || !seg.cost.tracked_runs) return seg.name;
      var label = seg.name + ': ' + this.costLabel(seg.cost);
      if (seg.cost.priced_runs < seg.cost.tracked_runs) {
        label += ' (' + seg.cost.priced_runs + '/' + seg.cost.tracked_runs + ' runs priced)';
      }
      return label;
    },

    mobileStageMeta(seg) {
      if (!seg.runs && seg.cost?.tracked_runs > 0) {
        var runs = seg.cost.tracked_runs;
        var duration = seg.state === 'running' ? seg.meta : 'duration unavailable';
        return runs + ' tracked ' + (runs === 1 ? 'run' : 'runs') + ' · ' + duration;
      }
      return seg.meta + ' · ' + seg.runs + ' runs';
    },

    mobileStageState(seg) {
      var t = this.selectedTicket;
      if (seg.stopped) return seg.state === 'blocked' ? 'Blocked' : 'Waiting';
      if (seg.name === t?.stage && ['paused', 'human_review'].includes(t.status)) return this.statusLabel(t.status);
      if (t?.graph_definition || t?.graph_execution) return { running: 'Running node', done: 'Recorded visit', queued: 'No recorded visit' }[seg.state];
      if (t?.status === 'done' && !seg.runs && !(seg.cost?.tracked_runs > 0)) {
        var stages = t.stages || [];
        var index = stages.indexOf(seg.name);
        if (index < 0 || index >= stages.indexOf(t.stage)) return 'Ticket marked done; no recorded run';
      }
      return { running: 'Running', done: 'Recorded or earlier stage', queued: 'Not started' }[seg.state];
    },

    mobileStageStyle(seg) {
      var t = this.selectedTicket;
      var token = { running: '--st-progress', done: '--st-done', queued: '--surface-600' }[seg.state];
      var current = seg.name === t?.stage && ['paused', 'human_review'].includes(t.status);
      if (seg.stopped) token = '--st-paused';
      else if (current) token = t.status === 'paused' ? '--st-paused' : '--st-review';
      var color = token === '--surface-600' ? 'rgb(var(' + token + '))' : 'hsl(var(' + token + '))';
      var fill = seg.stopped || current || seg.state === 'running' ? '50%' : (seg.state === 'done' ? '100%' : '0%');
      var foreground = seg.state === 'queued' && !current ? 'rgb(var(--tx-2))' : color;
      return 'color:' + foreground + ';--mobile-stage-color:' + color + ';--mobile-stage-fill:' + fill + ';';
    },

    mobilePrimaryAction(t) {
      const key = this.ticketKey(t);
      const command = !this.isSecondary(t) && t?.status === 'human_review' && !this.executionActive(t)
        ? this.lifecycleCommand(key, 'move:done') : this.lifecycleActions(key)[0];
      if (!command || command.id === 'pause') return { hidden: true };
      const reviewRun = command.id === 'start' && (this.lifecycleCanQueueSaved(key) || this.transferChoices(t).length);
      return { label: command.id === 'move:done' ? 'Approve' : reviewRun && !this.isServer(t) ? 'Run…' : command.label, play: command.id === 'start',
        disabled: this.lifecycleBusy(key) || this.lifecycleNeedsReconciliation(key) ||
          (['start', 'retry'].includes(command.id) && !!this.ticketRunInputBlock?.(t)),
        run: () => reviewRun ? this.openMobileRun(t) : this.dispatchLifecycle(key, command) };
    },

    openMobileRun(t, fromList = false) {
      if ((!this.lifecycleCanQueueSaved(t) && !this.transferChoices(t).length) || this.lifecycleBusy(t) || this.ticketRunInputBlock?.(t) ||
          (!fromList && (!this.sameTicket(t, this.selectedTicket) || this.detailLoading))) return;
      this.closeAgentPicker(false);
      this.sheet = { type: 'run', ticket: t };
      this._syncMobileSheet();
      return this.openRunConfirm(t);
    },

    mobileRunBlockerText() {
      const blocker = this.runConfirmView().blocker;
      if (!blocker) return '';
      if (this.runConfirmPreview?.blocker?.missing) return blocker.body;
      return 'Queue this ticket now. It can be picked up when its dependencies are done and an agent is free.';
    },

    openMoveSheet(t) {
      if (!this.lifecycleDestinations(t).length || this.lifecycleBusy(t) || this.editorClaimLocked(t) || this.lifecycleNeedsReconciliation(t)) return;
      this.closeAgentPicker(false);
      this.sheet = { type: 'move', ticket: t, destinations: this.lifecycleDestinations(t) };
      this._syncMobileSheet();
    },

    mobileMoveDestinations(t = this.sheet?.ticket || this.selectedTicket) {
      return this.sheet?.type === 'move' && this.sameTicket(t, this.sheet.ticket)
        ? this.sheet.destinations : this.lifecycleDestinations(t);
    },

    mobileMoveTo(status, t = this.sheet?.ticket || this.selectedTicket) {
      const key = this.ticketKey(t);
      const command = this.mobileMoveDestinations(t).find(destination => destination.status === status);
      this.closeSheet();
      return this.dispatchLifecycle(key, command);
    },

    mobileTerminalInputTarget: null,
    mobileComposeDrafts: {},
    mobileReplyIntents: Object.create(null),
    mobileReplyMessages: Object.create(null),

    get mobileReplyMessage() {
      return this.mobileReplyMessages[this.outputSubjectKey()] || '';
    },

    mobileRunningOverview() {
      return !this.detailLoading && !!this.selectedTicket && !this.isFolder(this.selectedTicket) && !this.serverOffline(this.selectedTicket) &&
        this.selectedTicket.kind !== 'epic' && this.executionActive(this.selectedTicket);
    },

    async mobileReply(ticket) {
      const question = this.questionIdentity(ticket);
      if (!question) return false;
      const ticketKey = this.ticketKey(ticket);
      const epic = !this.isSecondary(ticket) && this.epicIsAgent(ticket);
      let navigation = this._navigationSeq;
      if (ticketKey !== this.ticketKey(this.outputSubject())) {
        navigation = ++this._navigationSeq;
        if (epic) await this.openEpic(ticket.id, navigation);
        else await this.openMobileTicket(ticket, navigation);
      }
      if (navigation !== this._navigationSeq || this._appDestroyed || !this.isMobile || this.currentView !== 'board' ||
          this.ticketKey(this.outputSubject()) !== ticketKey || this.detailLoading) return false;
      const key = this.outputSubjectKey();
      if (!this.hasLiveTerminal(this.outputSubject()) || this.questionIdentity(this.outputSubject()) !== question) {
        this.showToast('The question changed. Check the ticket before replying.');
        return false;
      }
      const detail = this._ticketDetailSeq;
      if (this.mobileReplyIntents[key]?.sending) return false;
      this.mobileReplyIntents[key] = { key, question, navigation, detail, partial: false, sending: false };
      this.mobileReplyMessages[key] = '';
      if (epic) this.epicSwitchTab('session');
      else this.mobileSwitchTab('terminal');
      await this.$nextTick();
      let frames = 0;
      const focus = () => {
        if (navigation !== this._navigationSeq || detail !== this._ticketDetailSeq || key !== this.outputSubjectKey() ||
            this.questionIdentity(this.outputSubject()) !== question || !this.mobileCanCompose() || blockingInteraction(this)) return;
        // Switching panels removes the Reply button and its Alpine scope.
        const composer = document.getElementById(epic ? 'mobile-epic-terminal-compose' : 'mobile-terminal-compose');
        if (focusAvailable(composer)) composer.focus({ preventScroll: true });
        if (document.activeElement !== composer && ++frames < 8) requestAnimationFrame(focus);
      };
      focus();
      return true;
    },

    async mobileSendReply(intent) {
      if (intent.sending || intent.partial) return false;
      const { key } = intent;
      const draft = this.mobileComposeDraft;
      const isCurrent = () => this.mobileReplyIntents[key] === intent && this.mobileCanCompose() &&
        this.mobileTerminalInputTarget === 'composer' && this.outputSubjectKey() === key &&
        this._navigationSeq === intent.navigation && this._ticketDetailSeq === intent.detail &&
        this.questionIdentity(this.outputSubject()) === intent.question;
      intent.sending = true;
      try {
        const result = await this.sendGuardedTerminalCompose(draft, { subjectKey: key, isCurrent });
        if (this._appDestroyed || this.mobileReplyIntents[key] !== intent) return result === 'sent';
        if (result === 'partial') {
          intent.partial = true;
          this.mobileReplyMessages[key] = 'Enter wasn’t sent. Your draft was kept. Check Terminal before opening Reply again.';
        } else if (result === 'blocked') {
          this.mobileReplyMessages[key] = 'Reply not sent. Check the current question before opening Reply again.';
        } else if (result === 'multiline-unavailable') {
          this.mobileReplyMessages[key] = 'No reply was sent. Use a single line or enter your reply directly in Terminal.';
        } else if (result === 'sent') {
          if (this.mobileComposeDrafts[key] === draft) {
            this.mobileComposeDrafts[key] = '';
            delete this.mobileReplyIntents[key];
          }
          this.mobileReplyMessages[key] = 'Sent to terminal';
          this.$nextTick(() => this._mobileResizeComposers());
        }
        return result === 'sent';
      } finally { intent.sending = false; }
    },

    mobileCanCompose() {
      return !this._appDestroyed && this.isMobile && this.currentView === 'board' && this.terminalWanted();
    },

    mobileTerminalTyping() {
      return this.mobileCanCompose() && this.mobileTerminalInputTarget !== null;
    },

    get mobileComposeDraft() {
      const key = this.outputSubjectKey();
      return key ? (this.mobileComposeDrafts[key] || '') : '';
    },

    set mobileComposeDraft(value) {
      const key = this.outputSubjectKey();
      if (!key) return;
      this.mobileComposeDrafts[key] = value;
      const intent = this.mobileReplyIntents[key];
      if (!value && intent && !intent.partial && !intent.sending) {
        delete this.mobileReplyIntents[key];
        this.mobileReplyMessages[key] = '';
      }
    },

    mobileBeginTerminalCompose(el) {
      if (!this.mobileCanCompose()) return;
      ++terminalFocusSequence;
      this.mobileTerminalInputTarget = 'composer';
      this.setTerminalRW(true);
      this.mobileResizeCompose(el);
    },

    mobileBeginTerminalDirect() {
      if (!this.mobileCanCompose()) return;
      if (document.activeElement?.matches('[data-mobile-terminal-input], .mobile-terminal-direct')) document.activeElement.blur();
      ++terminalFocusSequence;
      this.mobileTerminalInputTarget = 'terminal';
      this.setTerminalRW(true);
    },

    mobileResetTerminalInput() {
      ++terminalFocusSequence;
      this.mobileTerminalInputTarget = null;
      const active = document.activeElement;
      if (active?.matches('[data-mobile-terminal-input], .mobile-terminal-host .xterm-helper-textarea')) active.blur();
    },

    mobileFinishTerminalInput() {
      this.setTerminalRW(false);
    },

    mobileTerminalInputReady() {
      // Enabling xterm blurs a connecting tap, but the requested input session stays open.
      ++terminalFocusSequence;
    },

    _mobileTerminalFocusin(event) {
      if (!this.mobileCanCompose() || !this.terminalRW) return;
      if (event.target?.closest('.mobile-terminal-host')) {
        ++terminalFocusSequence;
        this.mobileTerminalInputTarget = 'terminal';
      }
    },

    _mobileTerminalFocusout(event) {
      // Entering input hides the resting header and can blur its focused Back button.
      if (event.target?.closest('.mobile-reading-bar, .mobile-ticket-route')) return;
      if (!this.mobileTerminalTyping() || !event.target?.closest('.mobile-terminal-dock, .mobile-terminal-host, .mobile-terminal-bar')) return;
      const owner = lifecycle;
      const sequence = ++terminalFocusSequence;
      const key = this.outputSubjectKey();
      this.$nextTick(() => {
        if (lifecycle !== owner || sequence !== terminalFocusSequence || this._appDestroyed ||
            key !== this.outputSubjectKey() || !this.mobileTerminalTyping()) return;
        if (!document.activeElement?.closest('.mobile-terminal-dock, .mobile-terminal-host, .mobile-terminal-bar')) {
          this.mobileFinishTerminalInput();
        }
      });
    },

    mobileResizeCompose(el) {
      if (!el || !this.mobileCanCompose()) return;
      const style = getComputedStyle(el);
      const cap = 4 * parseFloat(style.lineHeight) + parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) +
        parseFloat(style.borderTopWidth) + parseFloat(style.borderBottomWidth);
      el.style.height = 'auto';
      el.style.height = Math.max(44, Math.min(el.scrollHeight + parseFloat(style.borderTopWidth) + parseFloat(style.borderBottomWidth), cap)) + 'px';
    },

    _mobileResizeComposers() {
      this.mobileResizeCompose(this.$refs?.mobileTerminalCompose);
      this.mobileResizeCompose(this.$refs?.mobileEpicTerminalCompose);
    },

    submitComposeMobile() {
      const key = this.outputSubjectKey();
      const intent = this.mobileReplyIntents[key];
      if (intent) return this.mobileSendReply(intent);
      if (!this.mobileCanCompose() || this.terminalSubjectKey !== key ||
          !this.sendTerminalCompose(this.mobileComposeDraft)) return false;
      this.mobileReplyMessages[key] = '';
      this.mobileComposeDraft = '';
      this.$nextTick(() => this._mobileResizeComposers());
      return true;
    },

    openTicketMenu() {
      return this.openActionsSheet(this.selectedTicket, true);
    },

    openActionsSheet(t, ticketMenu = false) {
      if (!t || this._appDestroyed) return;
      this.closeSheet(false);
      this.sheet = { type: 'actions', ticket: t, ticketMenu };
      this._syncMobileSheet();
    },
    async openNewSheet() {
      if (this._appDestroyed) return false;
      return this.gotoView('new');
    },

    mobileNavigationCount(view) {
      if (view === 'board') return this.boardScoped ? this.scopedBoard?.source_counts?.primary ?? '' : (this.tickets || []).length;
      if (view === 'automations') return (this.automations || []).length;
      if (view === 'archive') return this._archivePage ? this.archiveView().total : this.mobileArchiveCount ?? (this.archiveRows || []).length;
      if (view === 'settings' && (this.settingsDirty() || this._settingsHasDrafts())) return 'Unsaved changes';
      if (view === 'new' && this.createSubmitting) return 'Creating…';
      return '';
    },
    closeSheet(restoreFocus = true) {
      const type = this.sheet?.type;
      this.closeAgentPicker(false);
      this.sheet = null;
      if (type === 'queue' || type === 'bulk-more') this.mobileBatchSubjects = Object.create(null);
      if (type === 'run') this.closeRunConfirm(false);
      this._releaseMobileSheetFocus(restoreFocus);
    },

    // Action rows for the actions sheet, status by status. Each row closes the
    // sheet, then runs against a real endpoint (or opens the relevant modal).
    // The phone's schedule editor. It is a sheet rather than an inline row: the
    // detail overlay has no spare width for a date field and its buttons.
    openScheduleSheet(t) {
      if (this._appDestroyed || !this.canSchedule(t)) return;
      this.closeSheet(false);
      this.openScheduleEditor(t);
      // The draft is the text the one field holds, in the grammar the CLI and
      // the desktop form take, not the datetime-local value openScheduleEditor
      // wrote for the rail.
      this.scheduleDraft = t && t.scheduled_at ? localScheduleText(new Date(t.scheduled_at)) : '';
      this.sheet = { type: 'schedule', ticket: t };
      this._syncMobileSheet();
    },

    // The three presets the sheet offers, the first three of the shared table.
    mobileSchedulePresets() {
      return schedulePresets(new Date()).slice(0, 3);
    },

    mobileSchedulePick(preset) {
      this.scheduleDraft = localScheduleText(preset.at);
      this.scheduleError = null;
    },

    // What the draft currently means, or why it means nothing. One read backs
    // the selected row, the consequence line and the save button.
    mobileScheduleParsed() {
      return parseScheduleInput(this.scheduleDraft, new Date());
    },

    mobileSchedulePresetSelected(preset) {
      return this.mobileScheduleParsed().iso === preset.iso;
    },

    // The sheet's one line of consequence: the exact instant being sent, then
    // what still stands between the ticket and an agent.
    mobileScheduleConsequence() {
      var parsed = this.mobileScheduleParsed();
      if (!parsed.iso) return '';
      return 'Sent as ' + isoWithOffset(parsed.at) + '. Moves to Queued when due. Automatic pickup must be on for the schedule to request a run.';
    },

    // The current schedule as the sheet header states it: "starts Fri 09:00,
    // in 18h". Empty for a ticket with none, where the header has nothing to
    // report yet.
    mobileScheduleCurrent(t) {
      var chip = this.scheduleChip(t);
      if (!chip) return '';
      return 'starts ' + chip.abs + (chip.rel ? ', in ' + chip.rel : '');
    },

    onMobileSchedulePicked(value) {
      var text = pickerToScheduleText(value);
      if (!text) return;
      this.scheduleDraft = text;
      this.scheduleError = null;
    },

    async submitScheduleMobile(t) {
      var parsed = this.mobileScheduleParsed();
      if (!parsed.iso) {
        this.scheduleError = parsed.error || 'Enter a time or a duration.';
        return;
      }
      if (this.scheduleSubmitting) return;
      const sheet = this.sheet;
      const result = await this._postSchedule(t, { scheduled_at: parsed.iso });
      if (!this._appDestroyed && this.sheet === sheet && result?.outcome === 'success') this.closeSheet();
      return result;
    },

    // Clearing from inside the sheet, where the error line is on screen and the
    // toast fallback the actions sheet needs is not wanted.
    async clearScheduleSheet(t) {
      if (this.scheduleSubmitting) return;
      const sheet = this.sheet;
      const result = await this.clearTicketSchedule(t);
      if (!this._appDestroyed && this.sheet === sheet && result?.outcome === 'success') this.closeSheet();
      return result;
    },

    // "run now instead": the daemon drops the timestamp in the same save that
    // queues the ticket, so this is the ordinary start action.
    async runNowFromSheet(t) {
      const command = this.lifecycleCommand(t, 'start');
      this.closeSheet();
      return this.dispatchLifecycle(this.ticketKey(t), command);
    },

    // The actions sheet closes before the clear is posted, and scheduleError
    // only renders in the detail rail and the schedule sheet, neither of which
    // is on screen. The toast is the surface a phone has left.
    async clearScheduleMobile(t) {
      const result = await this.clearTicketSchedule(t);
      if (result?.error) this.error = result.error;
      return result;
    },

    mobileSheetActions(t) {
      if (!t) return [];
      const key = this.ticketKey(t);
      const rows = [];
      const add = (label, kind, run) => rows.push({ label, kind, run: () => { this.closeSheet(); return run(); } });
      const addCommand = command => {
        if (!command) return;
        add(command.label, ['cancel', 'delete'].includes(command.kind) ? 'danger' : 'default', () => this.dispatchLifecycle(key, command));
      };
      const refreshRequired = this.lifecycleNeedsReconciliation(key);
      if (refreshRequired) add('Refresh ticket', 'default', () => this.lifecycleRefreshTicket(key));
      else if (this.sameTicket(t, this.selectedTicket || this.selectedEpic)) add('Refresh ticket', 'default', () => this.reloadTicketDetail());
      if (!this.sheet?.ticketMenu && this.sameTicket(t, this.selectedTicket || this.selectedEpic)) add('Assistant', 'default', () => this.mobileOpenAssistant(t));
      if (t.kind === 'epic' && !this.sameTicket(t, this.selectedEpic) && !this.isSecondary(t)) add('Epic overview', 'default', () => this.openEpic(t.id));
      const current = this.lifecycleResolve(key) || t;
      if (this.isFolder(current) && !refreshRequired && this.lifecycleDestinations(key).length) {
        add('Set status', 'default', () => this.openMoveSheet(t));
      }
      if (this.ticketCanControl(current) && !refreshRequired) {
        const transfers = this.transferChoices(current);
        const reviewRun = transfers.length || ((this.sheet?.ticketMenu || this.isServer(t)) && this.lifecycleCanQueueSaved(key));
        this.lifecycleActions(key).forEach(command => {
          if (command.id === 'start' && reviewRun) {
            add(this.isServer(t) ? command.label : 'Run…', 'default', () => this.openMobileRun(t, !this.sameTicket(t, this.selectedTicket)));
            add('Set up and run…', 'default', () => this.dispatchLifecycle(key, command));
          } else addCommand(command);
        });
        for (const { destination, label } of this.transferMenuChoices(current)) rows.push({ label, kind: 'default', run: () => {
          const origin = sheetFocus?.returnFocus;
          this.closeSheet(false);
          return this.openMoveRun(current, { destination, origin, fromBoard: !this.sameTicket(current, this.selectedTicket) });
        } });
        if (this.lifecycleDestinations(key).length) add('Set status', 'default', () => this.openMoveSheet(t));
        for (const id of ['cancel', 'skip', 'review', 'annotate', 'archive', 'delete']) {
          const command = this.lifecycleCommand(key, id);
          if (this._lifecycleAllowed(this.lifecycleResolve(key), command)) addCommand(command);
        }
        if (this.canSchedule(t)) {
          add(t.scheduled_at ? 'Reschedule…' : 'Schedule…', 'default', () => this.openScheduleSheet(t));
          if (t.scheduled_at) add('Clear schedule', 'default', () => this.clearScheduleMobile(t));
        }
      } else if (this.ticketCanClaim(t)) rows.push({
        label: t.kind === 'epic' ? 'Move here…' : 'Run here…', kind: 'primary', run: () => {
          const origin = sheetFocus?.returnFocus;
          this.closeSheet(false);
          return this.openMoveRun(t, { origin });
        },
      });
      for (const command of this.pluginCommands?.(current) || []) {
        add(command.label, 'default', () => this.pluginOpenCommand(command.id, current));
      }
      if (t.branch) add('Copy branch', 'default', () => this.copyBranch(t.branch));
      addCommand(this.lifecycleCommand(key, 'copy-id'));
      addCommand(this.lifecycleCommand(key, 'copy-link'));
      return rows;
    },
    mobileActionColor(kind) {
      if (kind === 'danger') return 'rgba(var(--err),1)';
      if (kind === 'warn') return 'hsl(var(--st-paused))';
      if (kind === 'primary') return 'rgba(var(--accent),1)';
      return 'rgba(var(--tx-2),1)';
    },
  };
}
