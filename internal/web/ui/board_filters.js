import { boardFlags, filterSplitTerms, filterToken, ticketEpicID } from './filter.js';
import { boardCustomRange, boardDateInput, boardTimeLabel, boardTimePresets, parseBoardDate } from './board_filter_time.js';

const SAVED_VIEWS_KEY = 'kontora-board-views';
const SIDEBAR_IDLE_KEY = 'kontora-sidebar-idle-projects';

function sidebarIdleProjectsOpen() {
  try { return localStorage.getItem(SIDEBAR_IDLE_KEY) === '1'; } catch { return false; }
}
const FACETS = [
  { key: 'project', label: 'Project' },
  { key: 'agent', label: 'Agent' },
  { key: 'machine', label: 'Machine' },
  { key: 'epic', label: 'Epic' },
];
const FLAGS = boardFlags.map(flag => ({ ...flag, value: flag.key }));
const WEEKDAYS = ['Mo', 'Tu', 'We', 'Th', 'Fr', 'Sa', 'Su'];
const FILTER_KEYS = ['active', 'is', ...FACETS.map(facet => facet.key)];

// Keep typed values out of the free-text token grammar (which folds case and
// cannot distinguish empty strings, false and zero from missing values).
function fieldSelection(value) {
  const validKey = key => typeof key === 'string' && key.includes('/');
  const filters = value?.filters, sort = value?.sort;
  if (!Array.isArray(filters) || typeof sort !== 'string' || (sort && (!'+-'.includes(sort[0]) || !validKey(sort.slice(1))))) return null;
  for (const f of filters) {
    if (!validKey(f?.key)) return null;
    if (typeof f.present === 'boolean' && f.values === undefined) continue;
    if (f.present !== undefined || !Array.isArray(f.values) || !f.values.length ||
        !f.values.every(v => ['string', 'number', 'boolean'].includes(typeof v))) return null;
  }
  return { filters, sort };
}

function monthStart(date) {
  date.setDate(1);
  date.setHours(0, 0, 0, 0);
  return date.getTime();
}

export function kontoraBoardFilters() {
  let menuTrigger = null;
  let effectiveSource;
  let effectiveTokens;
  return {
    boardFilterTokens: '',
    boardFieldSelection: { filters: [], sort: '' },
    boardFilterBarOpen: false,
    boardFilterMenu: '',
    boardFilterValueKey: '',
    boardFilterCustomOpen: false,
    boardFilterDraftFrom: '',
    boardFilterDraftTo: '',
    boardFilterDraftError: '',
    boardFilterCalendarMonth: 0,
    boardFilterCalendarStart: '',
    boardFilterCalendarEnd: '',
    boardFilterSavedViews: [],
    boardFilterFacets: FACETS,
    boardFilterPresets: boardTimePresets,
    boardFilterWeekdays: WEEKDAYS,
    sidebarIdleProjectsOpen: sidebarIdleProjectsOpen(),

    boardQuery() {
      const search = this.parseFilterQuery(this.searchQuery);
      if (this.isMobile || !this.boardFilterTokens) return search;
      const filters = this.parseFilterQuery(this.boardFilterTokens);
      const query = { text: search.text };
      for (const key of this._filterTokenKeys) query[key] = search[key].concat(filters[key]);
      return query;
    },

    boardFilterRestoreURL() {
      if (typeof location === 'undefined') return;
      const params = new URLSearchParams(location.search);
      this.boardFilterTokens = this.boardFilterNormalize(params.get('filters') || '');
      let selection;
      try { selection = fieldSelection(JSON.parse(params.get('ticketFields'))); } catch { /* Invalid link. */ }
      this.boardFieldSelection = selection || { filters: [], sort: '' };
      this.boardFilterBarOpen = params.get('filterBar') === '1';
      if (!this.isMobile) this.searchQuery = params.get('q') || '';
    },

    boardFilterWriteURL() {
      if (!globalThis.location?.href || !globalThis.history?.replaceState) return;
      const url = new URL(location.href);
      if (this.boardFieldCount()) url.searchParams.set('ticketFields', JSON.stringify(this.boardFieldSelection));
      else url.searchParams.delete('ticketFields');
      if (!this.isMobile) for (const [key, value] of [['q', this.searchQuery], ['filters', this.boardFilterTokens], ['filterBar', this.boardFilterBarOpen ? '1' : '']]) {
        if (value) url.searchParams.set(key, value);
        else url.searchParams.delete(key);
      }
      if (url.href !== location.href) history.replaceState(history.state, '', url);
    },

    boardFieldCount() {
      return this.boardFieldSelection.filters.length + Number(!!this.boardFieldSelection.sort);
    },

    boardFieldSummary() {
      const { filters, sort } = this.boardFieldSelection;
      const labels = filters.map(({ key, present, values }) => {
        const name = this.ticketFieldLabel(key);
        if (present != null) return `${name}: ${present ? 'has value' : 'missing'}`;
        return `${name}: ${values.map(v => v === '' ? '""' : String(v)).join(' or ')}`;
      });
      if (sort) labels.push(`${this.ticketFieldLabel(sort.slice(1))} ${sort[0] === '-' ? '↓' : '↑'}`);
      return labels;
    },

    boardFieldIssue() {
      const { filters, sort } = this.boardFieldSelection;
      const fields = this.configCache?.ticket_fields;
      if (sort && !fields?.[sort.slice(1)]?.sortable) return `Remove the unavailable sort: ${sort.slice(1)}.`;
      for (const { key, values } of filters) {
        if (!fields?.[key]?.filterable) return `Remove the unavailable filter: ${key}.`;
        if (!values) continue;
        try {
          if (values.every(v => this.ticketFieldValue(key, v) === v)) continue;
        } catch { /* The schema no longer accepts a saved value. */ }
        return `Remove the outdated filter: ${key}.`;
      }
      return '';
    },

    boardFieldSet(filters, sort = this.boardFieldSelection.sort) {
      this.boardFieldSelection = { filters, sort };
      this.boardFilterWriteURL();
      if (this.isMobile) this.mobileListFilterChanged();
      this.debounceRecomputeBoard();
    },

    boardFieldAdd(key, match, raw) {
      const filters = this.boardFieldSelection.filters;
      const others = filters.filter(f => f.key !== key);
      if (match === 'equals') {
        let value;
        try { value = this.ticketFieldValue(key, raw); } catch (error) { return error.message; }
        const previous = filters.find(f => f.key === key)?.values || [];
        others.push({ key, values: [...new Set([...previous, value])] });
      } else others.push({ key, present: match === 'present' });
      this.boardFieldSet(others);
      return '';
    },

    boardFieldRemove(index) {
      const { filters, sort } = this.boardFieldSelection;
      this.boardFieldSet(filters.filter((_, i) => i !== index), index === filters.length ? '' : sort);
    },

    boardFilterEffective() {
      const source = [this.boardFilterTokens, this.searchQuery].filter(Boolean).join(' ');
      if (source !== effectiveSource) {
        effectiveSource = source;
        effectiveTokens = this.boardFilterNormalize(source);
      }
      return effectiveTokens;
    },

    boardFilterStripSearch(keys) {
      const terms = filterSplitTerms(this.searchQuery);
      const kept = terms.filter(term => !keys.includes(filterToken(term)?.key));
      if (kept.length !== terms.length) this.searchQuery = kept.join(' ');
    },

    boardFilterNormalize(tokens) {
      const parsed = this.parseFilterQuery(tokens);
      const serialize = (key, values) => [...new Set(values.map(({ value, exact }) =>
        key + ':' + (exact && key !== 'active' && key !== 'is' ? '=' : '') + this._quoteFilterValue(value)))];
      return [
        ...serialize('active', parsed.active),
        ...FACETS.flatMap(({ key }) => serialize(key, parsed[key])),
        ...serialize('is', parsed.is),
      ].join(' ');
    },

    boardFilterSet(tokens) {
      this.boardFilterTokens = this.boardFilterNormalize(tokens);
      this.boardFilterWriteURL();
      this.debounceRecomputeBoard();
    },

    boardFilterClear(restoreFocus = true) {
      this.boardFilterStripSearch(FILTER_KEYS);
      this.boardFieldSelection = { filters: [], sort: '' };
      this.boardFilterSet('');
      this.boardFilterCloseMenu();
      if (restoreFocus) this.$nextTick(() => this.$refs.boardFilterAdd?.focus());
    },

    boardFilterToggleBar() {
      const focused = document.getElementById('board-filter-bar')?.contains(document.activeElement);
      this.boardFilterBarOpen = !this.boardFilterBarOpen;
      this.boardFilterCloseMenu();
      if (!this.boardFilterBarOpen && focused) this.$refs.desktopBoardFilter?.focus();
      this.boardFilterWriteURL();
    },

    boardFilterToggleMenu(menu, trigger, facet = '') {
      if (this.boardFilterMenu === menu && (menu !== 'facet' || this.boardFilterValueKey === facet)) {
        this.boardFilterCloseMenu();
        return;
      }
      menuTrigger = trigger;
      this.boardFilterMenu = menu;
      this.boardFilterValueKey = facet;
      if (menu === 'time') this.boardFilterResetDraft();
      this.boardFilterFocusPopup();
    },

    boardFilterFocusPopup() {
      this.$nextTick(() => {
        const controls = this.$refs.boardFilterPopup?.querySelectorAll('input, select, button:not(:disabled)');
        if (controls) [...controls].find(control => control.getClientRects().length)?.focus();
      });
    },

    boardFilterCloseMenu(restore = false) {
      if (!this.boardFilterMenu) return;
      const trigger = menuTrigger;
      menuTrigger = null;
      this.boardFilterMenu = '';
      this.boardFilterValueKey = '';
      if (restore) this.$nextTick(() => (trigger?.isConnected ? trigger : this.$refs.boardFilterAdd)?.focus());
    },

    boardFilterShowValues(key) {
      this.boardFilterValueKey = key;
      this.boardFilterFocusPopup();
    },

    boardFilterPlace(popup) {
      if (!this.boardFilterMenu || !menuTrigger?.isConnected) return;
      const bar = popup.parentElement.getBoundingClientRect();
      const anchor = menuTrigger.getBoundingClientRect();
      const width = popup.offsetWidth;
      const left = this.boardFilterMenu === 'views' ? anchor.right - width : anchor.left;
      popup.style.left = `${Math.max(8, Math.min(left, window.innerWidth - width - 8)) - bar.left}px`;
      popup.style.top = `${anchor.bottom - bar.top + 6}px`;
      popup.style.setProperty('--filter-popup-height', `${Math.max(80, window.innerHeight - anchor.bottom - 14)}px`);
      popup.style.visibility = 'visible';
    },

    boardFilterBadge() {
      const parsed = this.parseFilterQuery(this.boardFilterEffective());
      return FACETS.filter(({ key }) => parsed[key].length).length + parsed.is.length + Number(!!parsed.active.length) + this.boardFieldCount();
    },

    boardFilterFacetLabel(key, value) {
      if (key === 'agent') return this.configCache?.agents?.find(name => name.toLowerCase() === value) || value;
      if (key === 'epic') return this.epics.find(epic => epic.id.toLowerCase() === value)?.title || value;
      if (key === 'machine') return this.machineRows().find(machine => machine.name.toLowerCase() === value)?.name ||
        (this.localMachineName().toLowerCase() === value ? this.localMachineName() : value);
      return value;
    },

    boardFilterPills(tokens = this.boardFilterEffective()) {
      const parsed = this.parseFilterQuery(tokens);
      const facets = FACETS.flatMap(({ key, label }) => {
        const values = parsed[key];
        if (!values.length) return [];
        const names = values.map(({ value }) => this.boardFilterFacetLabel(key, value));
        return [{ id: key, key, label, name: names[0] + (names.length > 1 ? ` +${names.length - 1}` : ''), title: names.join(', ') }];
      });
      return facets.concat(parsed.is.map(({ value }) => {
        const name = FLAGS.find(flag => flag.key === value).label.toLowerCase();
        return { id: value, key: 'is', value, label: 'Is', name, title: name };
      }));
    },

    boardFilterEdit(key, value, exact = true) {
      const keyOf = term => filterToken(term)?.key;
      const next = filterSplitTerms(this.boardFilterTokens).filter(term => keyOf(term) !== key);
      if (value) {
        const operator = exact && key !== 'active' && key !== 'is' ? ':=' : ':';
        const token = this.boardFilterNormalize(key + operator + this._quoteFilterValue(value));
        if (key === 'active') next.push(token);
        else {
          const tokens = filterSplitTerms(this.boardFilterEffective()).filter(term => keyOf(term) === key);
          next.push(...(tokens.includes(token) ? tokens.filter(term => term !== token) : [...tokens, token]));
        }
      }
      this.boardFilterStripSearch([key]);
      this.boardFilterSet(next.join(' '));
    },

    boardFilterOnly(key, value) {
      const next = filterSplitTerms(this.boardFilterTokens).filter(term => filterToken(term)?.key !== key);
      if (value) next.push(key + (key === 'is' || key === 'active' ? ':' : ':=') + this._quoteFilterValue(value));
      this.boardFilterStripSearch([key]);
      this.boardFilterSet(next.join(' '));
    },

    boardProjectSelection() {
      return this.parseFilterQuery(this.boardFilterEffective()).project;
    },

    boardProjectRows(withStatus = false) {
      return this.boardFilterRows('project', withStatus).filter(row => row.exact);
    },

    boardProjectFilter(value, toggle = false) {
      if (value) this.boardFilterBarOpen = true;
      if (toggle) this.boardFilterEdit('project', value);
      else this.boardFilterOnly('project', value);
    },

    sidebarProjects() {
      const rows = this.boardProjectRows();
      const running = new Set(this.boardScoped ? [] : this.allBoardTickets()
        .filter(ticket => this.executionActive(ticket)).map(ticket => this.ticketProjectName(ticket)));
      const active = [], idle = [];
      for (const row of rows) {
        const hasRunning = this.boardScoped ? this.scopedBoard?.project_status?.[row.value]?.has_running : running.has(row.value);
        (row.checked || row.count ? active : idle).push({ ...row, running: !!hasRunning });
      }
      return idle.length ? [...active, { idleCount: idle.length }, ...idle] : active;
    },

    sidebarToggleIdleProjects() {
      this.sidebarIdleProjectsOpen = !this.sidebarIdleProjectsOpen;
      try { localStorage.setItem(SIDEBAR_IDLE_KEY, this.sidebarIdleProjectsOpen ? '1' : '0'); } catch { /* Browser storage is optional. */ }
    },

    sidebarProjectOnlySelected(row) {
      return row.checked && this.boardProjectSelection().length === 1;
    },

    sidebarProjectTip(row) {
      if (this.sidebarProjectOnlySelected(row)) return `Showing only ${row.label} · click to show all projects`;
      const modifier = this.isMac ? '⌘' : 'Ctrl';
      return `Show only ${row.label} · ${modifier}-click to ${row.checked ? 'remove' : 'add'} it`;
    },

    sidebarPickProject(row, event) {
      const toggle = event.metaKey || event.ctrlKey;
      this.boardProjectFilter(!toggle && this.sidebarProjectOnlySelected(row) ? '' : row.value, toggle);
      if (this.currentView !== 'board') return this.gotoView('board');
    },

    sidebarProjectEnter(row, event) {
      if (!(event.metaKey || event.ctrlKey) || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      if (!event.repeat) return this.sidebarPickProject(row, event);
    },

    sidebarProjectEpics(projects) {
      return projects.length ? this.epics.filter(epic => this._tokenMatches(projects, this.ticketProjectName(epic), true)) : this.epics;
    },

    boardFilterToggleRow(row) {
      const key = this.boardFilterValueKey;
      this.boardFilterEdit(key, row.value, row.exact);
      if (this.boardFilterMenu === 'facet' && !this.parseFilterQuery(this.boardFilterTokens)[key].length) {
        this.boardFilterMenu = 'add';
        menuTrigger = this.$refs.boardFilterAdd;
      }
    },

    boardFilterRemovePill(pill) {
      this.boardFilterEdit(pill.key, pill.value || '');
      this.boardFilterCloseMenu();
      this.$nextTick(() => this.$refs.boardFilterAdd?.focus());
    },

    boardFilterOnlyNeedsInput() {
      const flags = this.boardQuery().is;
      return flags.length > 0 && flags.every(({ value }) => value === 'needs-input');
    },

    boardFilterRemoveNeedsInput() {
      this.boardFilterEdit('is', 'needs-input');
      this.$refs.desktopBoardFilter?.focus();
    },

    *boardFilterTickets() {
      const statuses = new Set(this.columns.flatMap(col => col.statuses));
      for (const ticket of this.allBoardTickets()) {
        if (!statuses.has(ticket.status) || this.serverOffline(ticket) || (!this.isSecondary(ticket) && ticket.kind === 'epic' && !this.epicIsAgent(ticket))) continue;
        if (this.sourceFilter && this.sourceFilter !== (this.isSecondary(ticket) ? ticket.source : 'primary')) continue;
        yield ticket;
      }
    },

    boardFilterRows(key, withStatusCounts = false, snapshot = this.scopedBoard) {
      const selected = this.parseFilterQuery(this.boardFilterEffective())[key];
      if (!selected) return [];
      const query = this.prepareFilterQuery(this.boardQuery());
      const values = new Map();
      const normalize = value => key === 'project' ? value : value.toLowerCase();
      const add = (name, label = name, available = true) => {
        if (!name) return;
        const value = normalize(name);
        if (!values.has(value)) values.set(value, { id: value, value, label, count: 0, available, exact: key !== 'is' });
      };
      if (key === 'project') (this.configCache?.projects || []).forEach(project => add(project.name));
      if (key === 'agent') (this.configCache?.agents || []).forEach(agent => add(agent));
      if (key === 'machine') {
        add(this.localMachineName());
        this.machineRows().forEach(machine => add(machine.name, machine.name, machine.available));
      }
      if (key === 'epic') this.epics.forEach(epic => add(epic.id, epic.title || epic.id));
      if (key === 'is') FLAGS.filter(flag => !flag.shortcut).forEach(flag => add(flag.key, flag.label));
      for (const { value, exact } of selected) {
        if (exact || key === 'is') add(value, this.boardFilterFacetLabel(key, value));
        else values.set('partial:' + value, { id: 'partial:' + value, value, label: value, count: 0, available: true, exact });
      }
      const field = {
        project: t => this.ticketProjectName(t), agent: t => t.agent, machine: t => this.sourceName(t), epic: ticketEpicID,
      }[key];
      const partials = [...values.values()].filter(row => !row.exact && key !== 'is');
      if (this.boardScoped) {
        const counts = snapshot?.facets?.[key] || {};
        for (const [name, count] of Object.entries(counts)) {
          add(name);
          const row = values.get(normalize(name));
          row.count = count;
          if (key === 'project' && withStatusCounts) row.statusCounts = snapshot?.project_status?.[name];
          for (const partial of partials) if (name.toLowerCase().includes(partial.value)) partial.count += count;
        }
      } else for (const ticket of this.boardFilterTickets()) {
        const name = field?.(ticket);
        if (name) add(name);
        if (!this.ticketMatchesQuery(ticket, query, undefined, key)) continue;
        if (key === 'is') {
          for (const row of values.values()) if (this.ticketMatchesBoardFlag(ticket, row.value)) row.count++;
        } else if (name) {
          const row = values.get(normalize(name));
          row.count++;
          if (withStatusCounts && (key === 'project' || key === 'agent' || key === 'machine')) {
            const status = this.executionActive(ticket) ? 'running' : ticket.status;
            if (['running', 'open', 'human_review'].includes(status)) {
              const counts = row.statusCounts ||= {};
              counts[status] = (counts[status] || 0) + 1;
            }
          }
          for (const row of partials) if (name.toLowerCase().includes(row.value)) row.count++;
        }
      }
      const rows = [...values.values()].map(row => ({ ...row,
        checked: selected.some(token => token.value === row.value && token.exact === row.exact),
      }));
      return key === 'is' ? rows : rows.sort((a, b) => a.label.localeCompare(b.label));
    },

    boardFilterTime() {
      return this.parseFilterQuery(this.boardFilterEffective()).active.map(({ value }) => value).join(' ');
    },

    boardFilterTimeLabel() {
      return this.boardFilterTime().split(' ').map(boardTimeLabel).join(', ');
    },

    boardFilterPickTime(value) {
      this.boardFilterEdit('active', value);
      this.boardFilterCloseMenu(true);
    },

    boardFilterResetDraft() {
      const range = boardCustomRange(this.boardFilterTime(), this.now);
      this.boardFilterCustomOpen = !!range;
      this.boardFilterDraftFrom = range?.from || 'now-6h';
      this.boardFilterDraftTo = range?.to || 'now';
      this.boardFilterDraftError = '';
      this.boardFilterCalendarStart = parseBoardDate(this.boardFilterDraftFrom) ? this.boardFilterDraftFrom : '';
      this.boardFilterCalendarEnd = parseBoardDate(this.boardFilterDraftTo) ? this.boardFilterDraftTo : '';
      const current = monthStart(new Date(this.now));
      this.boardFilterCalendarMonth = Math.min(monthStart(parseBoardDate(this.boardFilterCalendarStart) || new Date(this.now)), current);
    },

    boardFilterToggleCustom() {
      this.boardFilterCustomOpen = !this.boardFilterCustomOpen;
      if (this.boardFilterCustomOpen) this.boardFilterFocusPopup();
    },

    boardFilterCanAdvanceMonth() {
      return this.boardFilterCalendarMonth < monthStart(new Date(this.now));
    },

    boardFilterMoveMonth(step) {
      const date = new Date(this.boardFilterCalendarMonth);
      date.setMonth(date.getMonth() + step);
      this.boardFilterCalendarMonth = date.getTime();
    },

    boardFilterCalendarLabel() {
      return new Date(this.boardFilterCalendarMonth).toLocaleDateString(undefined, { month: 'long', year: 'numeric' });
    },

    boardFilterDays() {
      const date = new Date(this.boardFilterCalendarMonth);
      const month = date.getMonth();
      const lead = (date.getDay() + 6) % 7;
      const days = Array.from({ length: lead }, (_, index) => ({ id: 'blank-' + index }));
      const today = boardDateInput(new Date(this.now));
      const start = this.boardFilterCalendarStart;
      const end = this.boardFilterCalendarEnd;
      while (date.getMonth() === month) {
        const iso = boardDateInput(date);
        days.push({ id: iso, iso, label: date.getDate(), today: iso === today, disabled: iso > today,
          start: iso === start, end: iso === end, span: !!start && !!end && start !== end, between: !!start && iso > start && iso < end });
        date.setDate(date.getDate() + 1);
      }
      return days;
    },

    boardFilterPickDay(iso) {
      const start = this.boardFilterCalendarStart;
      if (!start || this.boardFilterCalendarEnd) {
        this.boardFilterCalendarStart = iso;
        this.boardFilterCalendarEnd = '';
      } else {
        [this.boardFilterCalendarStart, this.boardFilterCalendarEnd] = iso < start ? [iso, start] : [start, iso];
      }
      this.boardFilterDraftFrom = this.boardFilterCalendarStart;
      this.boardFilterDraftTo = this.boardFilterCalendarEnd;
      this.boardFilterDraftError = '';
    },

    boardFilterEditDraft() {
      this.boardFilterDraftError = '';
      this.boardFilterCalendarStart = parseBoardDate(this.boardFilterDraftFrom.trim()) ? this.boardFilterDraftFrom.trim() : '';
      this.boardFilterCalendarEnd = parseBoardDate(this.boardFilterDraftTo.trim()) ? this.boardFilterDraftTo.trim() : '';
    },

    boardFilterApplyDraft() {
      const from = this.boardFilterDraftFrom.trim().toLowerCase();
      const to = this.boardFilterDraftTo.trim().toLowerCase() || 'now';
      const range = boardCustomRange(`${from}..${to}`, this.now);
      if (!range) {
        this.boardFilterDraftError = 'Try now-6h, now or 2026-12-01';
        return;
      }
      this.boardFilterPickTime(`${range.from}..${range.to}`);
    },

    boardFilterLoadViews() {
      try {
        const saved = JSON.parse(localStorage.getItem(SAVED_VIEWS_KEY));
        if (Array.isArray(saved)) this.boardFilterSavedViews = saved.filter(view => typeof view?.name === 'string' && typeof view?.query === 'string' &&
          (!view.ticketFields || fieldSelection(view.ticketFields)));
      } catch { /* Browser storage is optional. */ }
    },

    boardFilterViewSelected(view) {
      const key = tokens => filterSplitTerms(tokens).sort().join(' ');
      return key(view.query) === key(this.boardFilterEffective()) &&
        JSON.stringify(view.ticketFields || null) === JSON.stringify(this.boardFieldCount() ? this.boardFieldSelection : null);
    },

    boardFilterViewName() {
      return [this.boardFilterTime() && this.boardFilterTimeLabel(), ...this.boardFilterPills().map(pill => pill.title),
        ...this.boardFieldSummary()].filter(Boolean).join(', ');
    },

    boardFilterSaveView() {
      const query = this.boardFilterEffective();
      const ticketFields = this.boardFieldCount() ? this.boardFieldSelection : null;
      if ((!query && !ticketFields) || this.boardFilterSavedViews.some(view => this.boardFilterViewSelected(view))) return;
      this.boardFilterSavedViews.push({ name: this.boardFilterViewName(), query, ...(ticketFields && { ticketFields }) });
      try { localStorage.setItem(SAVED_VIEWS_KEY, JSON.stringify(this.boardFilterSavedViews)); } catch { /* Browser storage is optional. */ }
      this.boardFilterCloseMenu(true);
    },

    boardFilterApplyView(view) {
      this.boardFilterStripSearch(FILTER_KEYS);
      this.boardFieldSelection = view.ticketFields || { filters: [], sort: '' };
      this.boardFilterSet(view.query);
      this.boardFilterCloseMenu(true);
    },
  };
}
