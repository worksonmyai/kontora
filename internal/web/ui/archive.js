import { ARCHIVE_ACTIONS, ARCHIVE_DETAIL } from './archive_markup.js';
import { archiveAnchor, archiveChunk, archiveChunks, archiveWindowRead, archiveWindowRows } from './archive_pages.js';
import { filterSplitTerms, filterUnquote } from './filter.js';
import { managementRowClickConsumed, managementRowGesture } from './mobile-management.js';
import { searchTiming } from './search_timing.js';

// Archive view: the list of archived tickets, its filters, and the read-only
// detail overlay one row opens. Merged into the kontora() component by
// index.js, so `this` here is the same Alpine object the board runs on. The
// overlay drives the board's own `selectedTicket`, which is what lets
// stageRibbon(), churn(), ticketWall() and tapeTokens() work on it untouched.
//
// Every key this mixin defines is prefixed `archive*` / `_archive*`: merge()
// throws on a repeat, and activity.js already owns the unprefixed helpers.

// The `key:value` terms the archive box understands. Wider than the board's
// two, because the archive's columns are what a reader narrows on.
const ARCHIVE_TOKEN_KEYS = ['project', 'agent', 'pipeline', 'status', 'branch'];

const ARCHIVE_RANGES = ['all', '7d', '30d', '90d'];
const ARCHIVE_RANGE_DAYS = { '7d': 7, '30d': 30, '90d': 90 };
const ARCHIVE_RANGE_LABELS = { all: 'All time', '7d': 'Last 7 days', '30d': 'Last 30 days', '90d': 'Last 90 days' };

// The sortable columns, in header order.
const ARCHIVE_SORT_LABELS = { id: 'ID', title: 'Title', project: 'Project', status: 'Status', wall: 'Wall time', archived: 'Archive date' };
const ARCHIVE_SORT_KEYS = Object.keys(ARCHIVE_SORT_LABELS);

// Sorting these newest/largest first reads as the useful default; the string
// columns read the other way.
const ARCHIVE_SORT_DESC_FIRST = { archived: true, wall: true };

const ARCHIVE_WINDOW = 100;
const ARCHIVE_SEARCH_MAX_DELAY = 150;
const ARCHIVE_MOBILE_FILTERS = { status: 'Status', project: 'Project', pipeline: 'Workflow', agent: 'Agent', range: 'Any time' };
const archiveMonth = new Intl.DateTimeFormat(undefined, { month: 'long', year: 'numeric' });
const archiveDate = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' });
const archiveAge = new Intl.RelativeTimeFormat('en');
const ARCHIVE_AGE_UNITS = { m: 'minute', h: 'hour', d: 'day', w: 'week' };

// A row whose ticket carries no archived_from — archived before that field
// existed — still needs a value to chip, group and filter by.
export function archiveRowStatus(row) {
  return (row && row.status) || 'unknown';
}

function archiveText(v) {
  return String(v == null ? '' : v).toLowerCase();
}

// Split the archive box into its `key:value` tokens and the free text left
// over. The tokens keep the term as typed, so removing a chip can cut that
// exact substring back out of the query. A key with nothing after the colon
// constrains nothing, so the list does not empty out between the colon and the
// first typed character.
export function archiveParseQuery(raw) {
  const tokens = [];
  const free = [];
  const seen = new Set();
  for (const term of filterSplitTerms(raw)) {
    const m = /^([a-z]+):(=?)(.*)$/is.exec(term);
    const key = m ? m[1].toLowerCase() : '';
    if (!m || ARCHIVE_TOKEN_KEYS.indexOf(key) < 0) {
      free.push(archiveText(filterUnquote(term)));
      continue;
    }
    const exact = m[2] === '=';
    const raw = filterUnquote(m[3]);
    const value = key === 'project' && exact ? raw : archiveText(raw);
    if (!value || seen.has(term)) continue;
    seen.add(term);
    tokens.push({ key, value, exact, term });
  }
  return { tokens: tokens, text: free.join(' ') };
}

// Tokens of different keys narrow together; repeats of one key widen it. A
// typed value matches as a substring; the `=` form matches the whole field.
// Same rule as the board box, so the syntax carries over.
// `text` is already lowercased; exact project tokens use the original name.
function archiveTokenMatch(tokens, key, text, exactText = text) {
  const want = tokens.filter(t => t.key === key);
  if (!want.length) return true;
  return want.some(t => (t.exact ? exactText === t.value : text.includes(t.value)));
}

function archiveCutoff(range, nowMs) {
  const days = ARCHIVE_RANGE_DAYS[range];
  if (!days) return 0;
  return (Number(nowMs) || Date.now()) - days * 86400000;
}

// The lowercased text and the parsed numbers a filter and a sort read off one
// row. Computed once per row instead of once per comparison: sorting a few
// thousand rows runs tens of thousands of comparisons, and a `Date.parse` or a
// `toLowerCase` inside the comparator is paid by every one of them.
//
// Keyed on the row object. archiveLoad replaces the whole array rather than
// writing into it, so a stale row goes out of the map with the array that held
// it, and a row that is still on the page keeps its entry across renders.
const archiveKeyCache = new WeakMap();

function archiveKeys(row) {
  let k = archiveKeyCache.get(row);
  if (k) return k;
  const status = archiveRowStatus(row);
  const at = Date.parse(row.archived_at || '');
  k = {
    status: status,
    statusText: archiveText(status),
    project: row.project || '',
    pipeline: row.pipeline || '',
    agent: row.agent || '',
    projectText: archiveText(row.project),
    pipelineText: archiveText(row.pipeline),
    agentText: archiveText(row.agent),
    branchText: archiveText(row.branch),
    idText: archiveText(row.id),
    titleText: archiveText(row.title),
    wall: Number(row.wall_seconds) || 0,
    // Kept apart because a row with no readable archived_at is filtered out by
    // a date range but still sorts, as the oldest.
    archivedAt: at,
    archivedSort: at || 0,
    // NUL separates the fields so free text cannot match across two of them,
    // which is what the per-field search it replaces could not do either.
    text: [row.id, row.title, row.branch, row.project, row.agent]
      .filter(Boolean).map(archiveText).join('\u0000'),
  };
  archiveKeyCache.set(row, k);
  return k;
}

function archiveRowMatches(keys, parsed, state, cutoff) {
  if (state.status !== 'all' && keys.status !== state.status) return false;
  if (state.project && keys.project !== state.project) return false;
  if (state.pipeline !== 'all' && keys.pipeline !== state.pipeline) return false;
  if (state.agent !== 'all' && keys.agent !== state.agent) return false;
  if (cutoff && (isNaN(keys.archivedAt) || keys.archivedAt < cutoff)) return false;
  if (!archiveTokenMatch(parsed.tokens, 'project', keys.projectText, keys.project)) return false;
  if (!archiveTokenMatch(parsed.tokens, 'agent', keys.agentText)) return false;
  if (!archiveTokenMatch(parsed.tokens, 'pipeline', keys.pipelineText)) return false;
  if (!archiveTokenMatch(parsed.tokens, 'branch', keys.branchText)) return false;
  if (!archiveTokenMatch(parsed.tokens, 'status', keys.statusText)) return false;
  if (!parsed.text) return true;
  return keys.text.indexOf(parsed.text) >= 0;
}

function archiveSortValue(keys, key) {
  switch (key) {
    case 'wall': return keys.wall;
    case 'archived': return keys.archivedSort;
    case 'status': return keys.statusText;
    case 'title': return keys.titleText;
    case 'project': return keys.projectText;
    default: return keys.idText;
  }
}

// One-entry memo for archiveView(). Module scope, not component state, for the
// reason markdown.js keeps mdCache out there: the template reads the derived
// list several times per render, and a cache written from inside a render
// effect would make every one of those reads a reactive write.
const archiveMemo = { key: null, rows: null, value: null };

// Filter and sort in one pass. Exported and driven directly by the node suite,
// the way statsDerive is.
export function archiveDerive(rows, state, nowMs) {
  const all = Array.isArray(rows) ? rows : [];
  const parsed = archiveParseQuery(state.query);
  const cutoff = archiveCutoff(state.range, nowMs);
  const out = all.filter(r => archiveRowMatches(archiveKeys(r), parsed, state, cutoff));
  archiveOrderRows(out, state);
  return { rows: out, tokens: parsed.tokens, total: all.length, shown: out.length };
}

function archiveOrderRows(rows, state) {
  const key = ARCHIVE_SORT_KEYS.indexOf(state.sortKey) >= 0 ? state.sortKey : 'archived';
  const dir = state.sortDir === 'asc' ? 1 : -1;
  rows.sort((a, b) => {
    const ka = archiveKeys(a);
    const kb = archiveKeys(b);
    const va = archiveSortValue(ka, key);
    const vb = archiveSortValue(kb, key);
    if (va < vb) return -dir;
    if (va > vb) return dir;
    // Ties break on id so repeated renders agree on the same order.
    if (ka.idText !== kb.idText) return ka.idText < kb.idText ? -1 : 1;
    return a.id < b.id ? -1 : (a.id > b.id ? 1 : 0);
  });
}

export function kontoraArchive() {
  let flight = null;
  let generation = 0;
  const search = searchTiming(ARCHIVE_SEARCH_MAX_DELAY);
  let searchTimer;
  let watchesClock = false;
  let workflowScroll = 0;

  function cancelRead() {
    clearTimeout(searchTimer);
    searchTimer = undefined;
    generation++;
    flight?.controller.abort();
    flight = null;
  }

  return {
    archiveRows: [],
    archiveChunk,
    archiveChunks,
    archiveAnchorID: '',
    archiveVirtual(chunk) {
      if (this.archiveRows.length <= 200) return false;
      const anchor = this.archiveAnchorID, detail = this._archiveDetailId, picker = this.archiveMobilePicker?.id;
      return !(anchor || detail || picker) || !chunk.some(row => row.id === anchor || row.id === detail || row.id === picker);
    },
    archiveLoading: false,
    archiveError: null,
    _archiveQuery: '',
    get archiveQuery() { return this._archiveQuery; },
    set archiveQuery(value) {
      if (value === this._archiveQuery) return;
      this._archiveQuery = value;
      // Covers typing, the browser's search clear button, and Escape, even
      // when the template changes x-model without firing an input event.
      this.archiveResetWindow(search.delay(value));
    },
    archiveStatus: 'all',
    archiveProject: '',
    archivePipeline: 'all',
    archiveAgent: 'all',
    archiveRange: 'all',
    archiveSortKey: 'archived',
    archiveSortDir: 'desc',
    // How many rows to fetch. A refresh retains the visible window, while a
    // new search, pill or sort starts from the first page.
    archiveWindow: ARCHIVE_WINDOW,
    archiveTab: 'ticket',
    archiveDetailMarkup: ARCHIVE_DETAIL,
    archiveActionsMarkup: ARCHIVE_ACTIONS,
    archiveDetailLoading: false,
    archiveMobileFilters: ARCHIVE_MOBILE_FILTERS,
    archiveMobilePicker: null,
    // The note prompt both entry points open. archivePromptId names the ticket
    // being archived, and is what makes the modal visible.
    archivePromptId: null,
    archiveNoteDraft: '',
    archiveSubmitting: false,
    archivePromptError: null,
    // The ticket the archive overlay put in selectedTicket. Tracked so leaving
    // the view only clears an overlay this view opened, never a board ticket a
    // route change opened on the way out.
    _archiveDetailId: null,
    _archiveEpoch: 0,
    _archivePage: null,
    _archiveCriteria: null,
    // Pending restores survive navigation. Lists must not resurrect these IDs
    // while the POST is unresolved, even in a newly opened archive.
    _archiveRestores: new Map(),

    archiveRanges: ARCHIVE_RANGES,
    archiveSortKeys: ARCHIVE_SORT_KEYS,
    archiveSortLabels: ARCHIVE_SORT_LABELS,
    archiveRowStatus: archiveRowStatus,

    // ---- the list ----------------------------------------------------------

    // openArchive is called by gotoView, the one place currentView changes.
    openArchive() {
      if (!watchesClock && this.$watch) {
        watchesClock = true;
        this.$watch('now', () => {
          if (this.currentView === 'archive' && this.archiveRange !== 'all') this.archiveLoad();
        });
      }
      return this.archiveLoad();
    },

    // Leaving the view drops its overlay, but must not clear a board ticket
    // selected by another navigation.
    closeArchive() {
      this._archiveEpoch++;
      cancelRead();
      this.archiveLoading = false;
      this.archiveError = null;
      this.archiveMobileClosePicker();
      if (this._archiveDetailId && this.sameTicket(this.selectedTicket, { id: this._archiveDetailId })) {
        this._archiveClearDetail();
      }
      this._archiveDetailId = null;
      this.archiveAnchorID = '';
      this.archiveRows = [];
      this.archiveWindow = ARCHIVE_WINDOW;
      this._archivePage = null;
      this._archiveCriteria = null;
      archiveMemo.key = null;
      archiveMemo.rows = null;
      archiveMemo.value = null;
    },

    _archiveState() {
      return {
        query: this.archiveQuery,
        status: this.archiveStatus,
        project: this.archiveProject,
        pipeline: this.archivePipeline,
        agent: this.archiveAgent,
        range: this.archiveRange,
        sortKey: this.archiveSortKey,
        sortDir: this.archiveSortDir,
      };
    },

    async archiveLoad(append = false, retry = false) {
      if (this.currentView !== 'archive' || this._appDestroyed || this.needsAuth || searchTimer !== undefined) return;
      if (flight) {
        // A reconnect, configuration read or clock tick may need a newer
        // snapshot, but need not prevent this read from making progress.
        flight.refresh = true;
        return;
      }
      const state = this._archiveState();
      const criteria = JSON.stringify(state);
      const previous = !retry && this._archivePage?.criteria === criteria ? this._archivePage : null;
      const canAppend = append && previous && !previous.dirty && previous.offset % ARCHIVE_WINDOW === 0;
      const cutoff = canAppend ? previous.cutoff : archiveCutoff(state.range, this.now);
      const { tokens, text } = archiveParseQuery(state.query);
      const query = {
        text, tokens: tokens.map(({ key, value, exact }) => ({ key, value, exact })),
        status: state.status, project: state.project, pipeline: state.pipeline, agent: state.agent,
        ...(cutoff ? { cutoff_ms: cutoff } : {}), sort_key: state.sortKey, sort_dir: state.sortDir,
        limit: ARCHIVE_WINDOW,
      };
      const read = {
        generation: ++generation, controller: new AbortController(),
        refresh: false, restart: false, more: append,
        hidden: new Set(this._archiveRestores.keys()),
      };
      flight = read;
      this._archiveCriteria = criteria;
      this.archiveLoading = true;
      this.archiveError = null;
      const current = () => generation === read.generation && this.currentView === 'archive' && !this._appDestroyed;
      let reconcile = false, conflict = false;
      const recordTime = search.begin();
      try {
        const result = await this.ticketRead(signal => archiveWindowRead(this, query, previous, canAppend,
          signal, () => current() && !read.restart), read.controller);
        if (!current() || read.restart) return;
        const { rows, hidden } = archiveWindowRows(this.archiveRows, result, read.hidden);
        recordTime();
        if (rows) {
          const restore = canAppend ? null : archiveAnchor(this);
          this.archiveRows = rows;
          restore?.();
        }
        this._archivePage = { ...result, criteria, cutoff, hidden };
        reconcile = true;
      } catch (e) {
        if (!current() || this.needsAuth) return;
        if (e.status === 409 && !retry) {
          conflict = true;
          this._archiveInvalidatePage();
        } else this.archiveError = String((e && e.message) || e);
      } finally {
        if (flight === read) flight = null;
        if (current()) {
          this.archiveLoading = false;
          if (reconcile) this.archiveReconcileProjectFilter();
          if (current() && !this.archiveError && (read.restart || read.refresh)) this.archiveLoad(false, conflict);
        }
      }
    },

    _archiveInvalidatePage() {
      // A confirmed change can shift offsets and undo a local patch or drop.
      // Do not append to this prefix even if its replacement fails to load.
      if (this._archivePage) this._archivePage.dirty = true;
      if (flight) flight.restart = true;
      else return this.archiveLoad();
    },

    archiveEmpty() {
      const page = this._archivePage;
      return !this.archiveLoading && !this.archiveError && !this.needsAuth &&
        !!page && !page.dirty && page.criteria === this._archiveCriteria && this.archiveView().shown === 0;
    },

    archiveView() {
      const page = this._archivePage;
      if (page) {
        const { tokens } = archiveParseQuery(this.archiveQuery);
        const shown = page.criteria === this._archiveCriteria ? Math.max(this.archiveRows.length, page.shown - page.hidden.size) : 0;
        return { rows: this.archiveRows, tokens, total: Math.max(shown, page.total - page.hidden.size), shown };
      }
      const state = this._archiveState();
      const key = JSON.stringify([state, state.range === 'all' ? '' : this.now]);
      if (archiveMemo.key === key && archiveMemo.rows === this.archiveRows) return archiveMemo.value;
      archiveMemo.key = key;
      archiveMemo.rows = this.archiveRows;
      archiveMemo.value = archiveDerive(this.archiveRows, state, this.now);
      return archiveMemo.value;
    },

    archiveVisibleRows() {
      return this._archivePage ? this.archiveRows : this.archiveView().rows.slice(0, this.archiveWindow);
    },

    archiveHiddenCount() {
      return Math.max(0, this.archiveView().shown - this.archiveVisibleRows().length);
    },

    archiveShowMore() {
      const page = this._archivePage;
      if (this.archiveLoading && (!flight || flight.more || !page || page.criteria !== this._archiveCriteria)) return;
      this.archiveWindow = (page?.offset ?? this.archiveWindow) + ARCHIVE_WINDOW;
      if (flight) flight.more = true;
      else return this.archiveLoad(true);
    },

    archiveResetWindow(delay = 0) {
      const criteria = JSON.stringify(this._archiveState());
      if (criteria === this._archiveCriteria) return;
      this.archiveWindow = ARCHIVE_WINDOW;
      if (this.currentView !== 'archive') return;
      cancelRead();
      this._archiveCriteria = criteria;
      this.archiveAnchorID = '';
      this.archiveRows = [];
      this.archiveError = null;
      if (delay) {
        this.archiveLoading = true;
        searchTimer = setTimeout(() => {
          searchTimer = undefined;
          this.archiveLoad();
        }, delay);
      } else {
        return this.archiveLoad();
      }
    },

    archiveListCount() {
      if (this.archiveLoading) return 'Loading archive…';
      const { total, shown } = this.archiveView();
      return (shown === total ? '' : shown.toLocaleString() + ' of ') + total.toLocaleString() + (total === 1 ? ' ticket' : ' tickets');
    },

    // The pills include projects and custom statuses beyond the loaded page.
    // Keep a selected project that is configured or hidden by a pending restore.
    archiveOptions(field) {
      const facets = this._archivePage?.facets?.[field] ?? this.archiveRows.map(r => field === 'status' ? archiveRowStatus(r) : r[field]);
      const options = new Set(facets.filter(Boolean));
      if (field === 'project' && this.archiveProject && this.archiveKeepProject(this.archiveProject)) options.add(this.archiveProject);
      const any = this.archiveAnyFilterValue(field);
      options.delete(any);
      return [any, ...[...options].sort()];
    },

    archiveKeepProject(name) {
      if ((this.configCache?.projects || []).some(project => project.name === name)) return true;
      for (const pending of this._archiveRestores.values()) {
        if (!pending.superseded && pending.row && this.archiveRestoringProject(pending.row) === name) return true;
      }
      return false;
    },

    archiveReconcileProjectFilter() {
      const name = this.archiveProject;
      if (name && !this.archiveOptions('project').includes(name)) {
        this.archiveSetFilter('project', '');
      }
    },

    archiveAnyFilterValue(field) {
      return field === 'project' ? '' : 'all';
    },

    archiveFilterIsAny(field, value = this.archiveFilterValue(field)) {
      return value === this.archiveAnyFilterValue(field);
    },

    archiveRangeLabel(range) {
      return ARCHIVE_RANGE_LABELS[range] || range;
    },

    archiveSetFilter(field, value) {
      const key = 'archive' + field.charAt(0).toUpperCase() + field.slice(1);
      this[key] = value;
      this.archiveResetWindow();
    },

    archiveSetRange(value) {
      this.archiveRange = value;
      this.archiveResetWindow();
    },

    archiveFilterValue(field) {
      return this['archive' + field.charAt(0).toUpperCase() + field.slice(1)];
    },

    archiveFiltersActive() {
      return !!this.archiveQuery || this.archiveStatus !== 'all' || !!this.archiveProject
        || this.archivePipeline !== 'all' || this.archiveAgent !== 'all' || this.archiveRange !== 'all';
    },

    archiveClearFilters() {
      this._archiveQuery = '';
      this.archiveStatus = 'all';
      this.archiveProject = '';
      this.archivePipeline = 'all';
      this.archiveAgent = 'all';
      this.archiveRange = 'all';
      this.archiveResetWindow();
    },

    // Cut one parsed token back out of the query, by the substring it was
    // written as.
    archiveRemoveToken(term) {
      this._archiveQuery = filterSplitTerms(this.archiveQuery).filter(t => t !== term).join(' ');
      this.archiveResetWindow();
    },

    archiveSort(key) {
      if (this.archiveSortKey === key) this.archiveToggleSortDir();
      else this.archiveSetSortKey(key);
    },

    archiveSetSortKey(key) {
      if (!ARCHIVE_SORT_KEYS.includes(key) || this.archiveSortKey === key) return;
      this.archiveSortKey = key;
      this.archiveSortDir = ARCHIVE_SORT_DESC_FIRST[key] ? 'desc' : 'asc';
      this.archiveResetWindow();
    },

    archiveSortMark(key) {
      if (this.archiveSortKey !== key) return '';
      return this.archiveSortDir === 'asc' ? '▲' : '▼';
    },

    archiveToggleSortDir() {
      this.archiveSortDir = this.archiveSortDir === 'asc' ? 'desc' : 'asc';
      this.archiveResetWindow();
    },

    // ---- mobile list and picker --------------------------------------------

    archiveMobileSummary() {
      if (!this.archiveRows.length) {
        if (this.archiveLoading) return 'Loading archive…';
        if (this.archiveError) return 'Archive unavailable';
        if (!this.archiveEmpty()) return '';
      }
      const { total, shown } = this.archiveView();
      const count = total.toLocaleString() + (total === 1 ? ' ticket' : ' tickets');
      const order = this.archiveSortKey === 'archived' ? (this.archiveSortDir === 'asc' ? 'Oldest first' : 'Newest first')
        : this.archiveSortLabels[this.archiveSortKey] + (this.archiveSortDir === 'asc' ? ' ↑' : ' ↓');
      return [count, shown !== total ? shown.toLocaleString() + ' shown' : '', order].filter(Boolean).join(' · ');
    },

    archiveMobileGroups() {
      const rows = this.archiveVisibleRows();
      // An explicit non-date sort orders the whole result, not each month.
      if (this.archiveSortKey !== 'archived') return [{ key: 'all', label: '', rows }];
      const groups = new Map();
      for (const row of rows) {
        const at = archiveKeys(row).archivedAt;
        const date = at > 0 ? new Date(at) : null;
        const key = date ? date.getFullYear() + '-' + date.getMonth() : 'unknown';
        if (!groups.has(key)) groups.set(key, { key, label: date ? archiveMonth.format(date) : 'Unknown archive date', rows: [] });
        groups.get(key).rows.push(row);
      }
      return [...groups.values()];
    },

    archiveMobileStatus(status) {
      if (status === 'unknown') return 'Unknown status';
      const label = this.mobileTicketStatus({ status });
      return label.charAt(0).toUpperCase() + label.slice(1);
    },

    archiveMobileAge(row) {
      return archiveKeys(row).archivedAt > 0 ? this.archiveWhen(row) : '—';
    },

    archiveMobileOption(field, value) {
      if (field === 'range') return value === 'all' ? 'Any time' : this.archiveRangeLabel(value);
      if (this.archiveFilterIsAny(field, value)) return 'Any ' + field;
      return field === 'status' ? this.archiveMobileStatus(value) : value;
    },

    archiveMobileChip(field) {
      const value = this.archiveFilterValue(field);
      return this.archiveFilterIsAny(field, value) ? ARCHIVE_MOBILE_FILTERS[field] : this.archiveMobileOption(field, value);
    },

    archiveMobileOpenPicker(field, trigger, id = null) {
      if (!this.isMobile || this.currentView !== 'archive' || this.archiveDetailOpen() || this.interactionOwner()) return false;
      if (id && !this.archiveRows.some(row => row.id === id)) return false;
      this.rememberDialogTrigger('archive-mobile', trigger);
      this.archiveMobilePicker = { field, id };
      return true;
    },

    archiveMobileClosePicker() {
      this.archiveMobilePicker = null;
    },

    archiveMobileChoose(field, value) {
      if (field === 'range') this.archiveSetRange(value);
      else this.archiveSetFilter(field, value);
      this.archiveMobileClosePicker();
    },

    archiveMobileRowGesture(event, row) {
      const opener = event.currentTarget;
      managementRowGesture(event, () => this.archiveMobileOpenPicker('actions', opener, row.id), true);
    },

    archiveMobileOpenRow(row, event) {
      if (managementRowClickConsumed(event) || this.interactionOwner()) return;
      this.archiveOpenRow(row);
      this.$nextTick(() => {
        if (this.isMobile && this._archiveDetailId === row.id) this.restoreUiFocus(this.$refs.archiveDetailBack);
      });
    },

    archiveListFocus(id) {
      // Capture the list before closing an x-if that owns the calling button.
      const refs = this.$refs;
      return () => {
        if (this.currentView !== 'archive' || this.archiveDetailOpen()) return;
        if (this.isMobile) this.archiveMobileFocusList(id, refs);
        else this.restoreUiFocus(this.archiveEmpty() ? refs.archiveHeading : refs.archiveList);
      };
    },

    archiveMobileFocusList(id, refs = this.$refs) {
      if (!this.isMobile || this.currentView !== 'archive' || this.archiveDetailOpen()) return;
      const opener = id && [...(refs.archiveMobileList?.querySelectorAll('[data-archive-mobile-open]') || [])]
        .find(button => button.dataset.archiveMobileOpen === id);
      if (!opener && id && this.archiveAnchorID !== id && this.archiveRows.some(row => row.id === id)) {
        this.archiveAnchorID = id;
        this.$nextTick(() => {
          if (this.archiveAnchorID !== id) return;
          this.archiveMobileFocusList(id, refs);
          this.archiveAnchorID = '';
        });
        return;
      }
      this.restoreUiFocus(opener || refs.archiveMobileHeading);
    },

    archiveBackToList() {
      const focus = this.archiveListFocus(this._archiveDetailId);
      this.archiveCloseDetail();
      this.$nextTick(focus);
    },

    async archiveCopyText(text) {
      if (!text) return;
      // Invoke clipboard in the button's user activation, then dismiss.
      try {
        const copied = navigator.clipboard.writeText(text);
        this.archiveMobileClosePicker();
        await copied;
        this.showToast('Copied ' + text);
      } catch {
        this.archiveMobileClosePicker();
        this.error = 'Could not copy ' + text;
      }
    },

    archiveMobileRestore(id) {
      // The global dialog owner handles focus when a restore came from the picker.
      const focus = this.archiveDetailOpen() ? this.archiveListFocus() : null;
      this.archiveMobileClosePicker();
      this.archiveRestore(id);
      if (focus) this.$nextTick(focus);
    },

    // ---- row rendering -----------------------------------------------------

    // Delegate the icon buttons to avoid another listener on every row.
    archiveRowClick(row, event) {
      const act = event.target.closest('[data-act]');
      if (act?.getAttribute('data-act') === 'restore') return this.archiveRestore(row.id);
      return this.archiveOpenRow(row);
    },

    // The pipeline dot's colour and its presence in one binding. A row without
    // a pipeline has no dot, and neither value ever changes once the row is
    // drawn, so this replaces an x-show and a :data-pipe-color.
    archivePipeDot(row) {
      if (!row.pipeline) return { style: 'display: none' };
      return {
        'data-pipe-color': this.pipelineColorByName(row.pipeline),
        style: 'background: hsl(var(--pipe-h, 240 10% 55%))',
      };
    },

    // The colored [tag] prefix and the title after it, the split the board card
    // paints. A row carries no ticket body, so a title with no tag of its own
    // falls back to the row's project rather than to the path basename
    // parseTitleTag reaches for.
    archiveTitleTag(row) {
      const pt = this.splitTitleTag(row.title);
      const tag = pt.tag || row.project || this.pathBasename(row.path);
      return { tag: tag || '', rest: pt.rest };
    },

    // The project column in the project's own hue, so a project reads the same
    // here as it does on its board cards. Hashed off the project rather than
    // off the row's title tag: two rows of one project can carry different
    // tags, and a column that groups them must not paint them apart.
    archiveProjectColor(row) {
      return this.pipelineColorByName(row.project || this.pathBasename(row.path));
    },

    archiveWall(row) {
      const secs = Number(row && row.wall_seconds) || 0;
      return secs > 0 ? this.formatSeconds(secs) : '—';
    },

    archiveWhen(row) {
      return this.timeAgo(row && row.archived_at) || '—';
    },

    // ---- the read-only detail overlay --------------------------------------

    // The overlay is open only for a ticket this view itself opened. Clicking
    // the sidebar's Archive item while a board ticket is on screen leaves that
    // ticket in selectedTicket, and rendering it here would stamp a running
    // ticket as archived.
    archiveDetailOpen() {
      return this.currentView === 'archive'
        && !!this.selectedTicket
        && this.selectedTicket.id === this._archiveDetailId && !this.isSecondary(this.selectedTicket);
    },

    async archiveOpenRow(row, navigation = ++this._navigationSeq, lookupCurrent) {
      if (!row || !row.id || this.currentView !== 'archive' || navigation !== this._navigationSeq) return;
      if (this.archiveDetailOpen() && this.selectedTicket.id === row.id) return;
      this.archiveMobileClosePicker();
      this.flushEditSave();
      this.noteResetDrafts();
      this.editing = false;
      this.editingBody = false;
      ++this._editorGeneration;
      ++this._ticketDetailSeq;
      // The board can retain its selection while the Archive list is open.
      // Replacing that owner must also retire its viewer and pending capture.
      if (this.artifactSelection) this.closeArtifact();
      this.archiveTab = 'ticket';
      this._resetActivity();
      this._resetTicketCost();
      this.resetChanges();
      this._archiveDetailId = row.id;
      // Use the row's metadata until the full record arrives.
      this.selectedTicket = { id: row.id, source: 'primary', title: row.title, status: 'archived', branch: row.branch, path: row.path,
        project: row.project, pipeline: row.pipeline, agent: row.agent, archived_at: row.archived_at,
        archived_from: row.status === 'archived' ? row.archived_from : row.status };
      this.writeHash();
      this.fetchTicketCost(row.id);
      this.archiveDetailLoading = true;
      return this._archiveReadDetail(row, lookupCurrent);
    },

    archiveReconnectDetail() {
      if (!this.archiveDetailOpen()) return;
      const row = this.selectedTicket;
      if (!this.archiveDetailLoading && this.archiveTab === 'artifacts') {
        // Refresh history in place. A loading placeholder would unmount the
        // focused viewer, lose its scroll position and drop the pinned run.
        ++this._ticketDetailSeq;
        return this._archiveReadDetail(row);
      }
      this._archiveDetailId = null;
      return this.archiveOpenRow(row);
    },

    async _archiveReadDetail(row, lookupCurrent) {
      const detailSeq = this._ticketDetailSeq;
      let updateSeq = this._selectedTicketUpdateSeq;
      let missing = false;
      const mine = () => this.archiveDetailOpen() && this.selectedTicket.id === row.id && detailSeq === this._ticketDetailSeq;
      try {
        // An off-board deep link may already have read the exact ticket to find its status.
        const reuse = lookupCurrent?.() && this.ticketDescriptionLoaded(row);
        if (reuse) this.selectedTicket = row;
        while (!reuse && mine()) {
          const res = await fetch(this.ticketURL({ id: row.id }));
          if (!mine()) return;
          if (res.status === 401) this.needsAuth = true;
          missing = res.status === 404;
          if (!res.ok) throw new Error(missing ? 'Historical ticket ' + row.id + ' is missing. It may have been deleted.' : 'Failed to load ticket details (' + res.status + ')');
          const full = await res.json();
          if (!mine()) return;
          if (updateSeq !== this._selectedTicketUpdateSeq) {
            updateSeq = this._selectedTicketUpdateSeq;
            continue;
          }
          if (full.id !== row.id || this.isSecondary(full)) throw new Error('The primary ticket lookup returned a different ticket.');
          if (full.status !== 'archived') {
            this.archiveCloseDetail(false);
            await this.navigateDestination({ view: 'board', source: 'primary', ticketId: full.id });
            return;
          }
          this.selectedTicket = { ...full, source: 'primary' };
          break;
        }
      } catch (e) {
        if (mine()) {
          this.error = e.message;
          if (!this.archiveDetailLoading && !missing) return;
          this.archiveCloseDetail(false);
          this.writeHash();
        }
        return;
      }
      if (!mine()) return;
      this.archiveDetailLoading = false;
      const t = this.selectedTicket;
      if (!t || t.id !== row.id) return;
      if (t.branch) this.fetchChanges(t.id);
      const latest = this.latestCompletedRun() || this.historyArtifactRuns(t).at(-1);
      if (latest) this.archiveReadRun(latest.stage, latest.run);
    },

    archiveCloseDetail(writeRoute = true) {
      if (writeRoute) ++this._navigationSeq;
      this._archiveClearDetail();
      this._archiveDetailId = null;
      if (writeRoute) this.writeHash();
    },

    _archiveClearDetail() {
      if (this.archiveTab === 'artifacts') this.closeArtifact();
      this.editing = false;
      this.editingBody = false;
      ++this._editorGeneration;
      this._ticketDetailSeq++;
      this.selectedTicket = null;
      this.archiveTab = 'ticket';
      this.archiveDetailLoading = false;
      this._resetActivity();
      this._resetTicketCost();
      this.resetChanges();
    },

    archiveSelectTab(tab) {
      if (tab === 'artifacts' && !this.artifactGroups().length) return;
      const content = this.$refs.archiveContent;
      const previous = this.archiveTab;
      if (previous === 'artifacts' && tab !== previous) this.closeArtifact();
      if (tab === 'artifacts' && tab !== previous) {
        workflowScroll = previous === 'workflow' ? content?.scrollTop || 0 : 0;
      }
      this.archiveTab = tab;
      content?.scrollTo(0, 0);
      // Archive replaces the contents of a single scroller on each tab change.
      if (previous === 'artifacts' && tab === 'workflow' && workflowScroll) {
        const detail = this._ticketDetailSeq;
        this.$nextTick(() => {
          if (this._ticketDetailSeq === detail && this.archiveTab === tab) content.scrollTop = workflowScroll;
        });
      }
      if (tab === 'details') this.$refs.archiveRail?.scrollTo(0, 0);
    },

    archiveSelectRun(stage, run) {
      if (this.archiveTab !== 'activity') this.archiveSelectTab('activity');
      return this.archiveReadRun(stage, run, true);
    },

    archiveReadRun(stage, run, explicit = false) {
      if (!this.importedRun(stage, run)) {
        this._activityExplicit = explicit;
        return this.fetchActivity(stage, run);
      }
      // Imported history is readable, but has no local transcript.
      this._resetActivity();
      this._activityExplicit = explicit;
      this.activityStage = stage;
      this.activityRun = run;
    },

    archiveDescription() {
      const t = this.selectedTicket;
      const text = this.descriptionText(t);
      // Only remove an opening H1 that restates the title. Later headings and
      // headings inside quotes or code are part of the description.
      const atx = /^(?:[\t ]*\r?\n)* {0,3}#[\t ]+([^\r\n]+)(?:\r?\n|$)/.exec(text);
      const setext = !atx && /^(?:[\t ]*\r?\n)* {0,3}([^\s\r\n][^\r\n]*)\r?\n {0,3}=+[\t ]*(?:\r?\n|$)/.exec(text);
      const heading = atx || setext;
      if (!heading) return text;
      const label = (atx ? heading[1].replace(/[\t ]+#+[\t ]*$/, '') : heading[1]).trim();
      if (label !== t?.title?.trim() && label !== this.splitTitleTag(t?.title).rest.trim()) return text;
      return text.slice(heading[0].length).replace(/^(?:[\t ]*\r?\n)+/, '');
    },

    archiveDescriptionTail() {
      const t = this.selectedTicket;
      return t?.notes?.length ? this.descriptionAfterNotes(t) : this.descriptionTail(t);
    },

    archiveMeters() {
      const t = this.selectedTicket;
      if (!t) return [];
      const cost = this.currentTicketCost();
      return [
        { k: 'wall', v: this.ticketWall() || '—' },
        { k: 'runs', v: (t.history || []).length.toLocaleString() },
        { k: 'cost', v: this.costLabel(cost) || '—', title: this.costTooltip(cost) },
      ];
    },

    archiveStageCaption(stages) {
      const wall = this.ticketWall();
      const done = stages.filter(s => s.state === 'done').length;
      return done + ' of ' + stages.length + (wall ? ' · ' + wall + ' total' : '');
    },

    // The status the overlay's chip shows. Not archiveRowStatus(): a list row
    // carries archived_from in its own `status`, while GET /api/tickets/{id}
    // answers status: archived with archived_from beside it.
    archiveDetailStatus() {
      return (this.selectedTicket && this.selectedTicket.archived_from) || 'unknown';
    },

    archiveDetailProject() {
      const t = this.selectedTicket;
      return t ? this.ticketProjectName(t) || t.project || '' : '';
    },

    archiveStamp() {
      const at = this.selectedTicket?.archived_at;
      if (!Number.isFinite(Date.parse(at))) return 'Archived.';
      const ago = this.timeAgo(at);
      const match = /^(\d+)([mhdw])$/.exec(ago);
      return 'Archived ' + (match ? archiveAge.format(-Number(match[1]), ARCHIVE_AGE_UNITS[match[2]]) : ago) + '.';
    },

    archiveDetailDate() {
      const at = Date.parse(this.selectedTicket?.archived_at);
      return Number.isFinite(at) ? archiveDate.format(at) : '—';
    },

    // ---- archive and restore -----------------------------------------------

    openArchivePrompt(id, trigger) {
      if (!id || this.archiveSubmitting || this.isFolder(this.ticketIdentity(id)) || (this.isSecondary(this.selectedTicket) && this.selectedTicket.id === id)) return;
      this.rememberDialogTrigger?.('archive', trigger || this.dialogTrigger?.('archive', id));
      this._lifecycleArchiveCommand = this.lifecycleCommand(id, { id: 'archive', confirmed: true });
      this.archivePromptId = id;
      this.archiveNoteDraft = '';
      this.archivePromptError = null;
    },

    archivePromptSubject(id = this.archivePromptId) {
      const ticket = this.ticketIdentity(id);
      if (!this.isServer(ticket)) return { label: id, note: 'The ticket leaves the board. Its file stays on disk, and you can restore it from Archive.' };
      const machine = this.sourceName(ticket);
      return { label: machine + ' · ' + ticket.id,
        note: `The ticket leaves the board. Its file stays on ${machine}. To restore it, open the ticket link here or Archive on ${machine}.` };
    },

    closeArchivePrompt() {
      if (this.archiveSubmitting) return;
      this.archivePromptId = null;
      this.archiveNoteDraft = '';
      this.archivePromptError = null;
      this.archiveSubmitting = false;
    },

    async submitArchive() {
      const id = this.archivePromptId;
      if (!id || this.archiveSubmitting || this.isFolder(this.ticketIdentity(id))) return;
      this.archiveSubmitting = true;
      this.archivePromptError = null;
      try {
        const result = await this.dispatchLifecycle(id, { ...this._lifecycleArchiveCommand, note: (this.archiveNoteDraft || '').trim() });
        if (this.archivePromptId !== id) return result;
        if (result.outcome !== 'success') {
          this.archivePromptError = result.error || 'Archive not completed (' + result.outcome + ').';
          return result;
        }
        this.archiveSubmitting = false;
        this.closeArchivePrompt();
        this.showToast(this.archivePromptSubject(id).label + ' archived');
        if (this.currentView === 'archive') this.archiveLoad();
        return result;
      } finally {
        if (this.archivePromptId === id) this.archiveSubmitting = false;
      }
    },

    archiveRestoringProject(row) {
      // The configuration may change while the restore hides this row.
      return this.configCache && row.path ? this.ticketProjectName(row) : row.project;
    },

    // Old restore callbacks must refresh the current epoch, not reinsert captured rows.
    async archiveRestore(id) {
      const idx = this.archiveRows.findIndex(r => r.id === id);
      // A deep link can open an archived ticket outside the loaded pages.
      const detail = this.archiveDetailOpen() && this.selectedTicket.id === id && this.selectedTicket.status === 'archived'
        && !this.isSecondary(this.selectedTicket) && !this.archiveDetailLoading;
      if ((idx < 0 && !detail) || this._archiveRestores.has(id)) return;
      const pending = { row: this.archiveRows[idx], epoch: this._archiveEpoch, criteria: this._archiveCriteria, superseded: false };
      this._archiveRestores.set(id, pending);
      const mine = () => pending.epoch === this._archiveEpoch && this.currentView === 'archive' && !this._appDestroyed;
      flight?.hidden.add(id);
      this._archiveRemoveVisibleRow(id);
      if (this.selectedTicket && this.selectedTicket.id === id) this.archiveCloseDetail();
      try {
        const res = await fetch('/api/tickets/' + encodeURIComponent(id) + '/restore', { method: 'POST' });
        this.checkTicketWriteAuth?.(res);
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          throw new Error(err.error || 'restore failed (' + res.status + ')');
        }
        const ticket = await res.json();
        if (!mine() || pending.superseded) return;
        this.applyTicketUpdate(ticket);
        this.recomputeBoard();
        this.showToast(id + ' restored to the board · ' + (ticket.status || ''));
      } catch (e) {
        if (mine() && !pending.superseded) {
          this.error = String((e && e.message) || e);
          if (pending.row && pending.criteria === this._archiveCriteria) {
            const project = this.archiveRestoringProject(pending.row);
            const row = project === pending.row.project ? pending.row : { ...pending.row, project };
            const state = this._archiveState();
            if (archiveRowMatches(archiveKeys(row), archiveParseQuery(state.query), state, this._archivePage?.cutoff ?? archiveCutoff(state.range, this.now))) {
              const back = this.archiveRows.filter(r => r.id !== id);
              // A refresh while Restore was pending may have moved the ticket.
              const latest = this._archivePage?.parts?.flatMap(part => part.tickets) || [];
              const position = latest.findIndex(item => item.id === id);
              if (position < 0) back.splice(Math.min(idx, back.length), 0, row);
              else {
                const prior = new Set(latest.slice(0, position).map(item => item.id));
                back.splice(back.filter(item => prior.has(item.id)).length, 0, latest[position]);
              }
              this.archiveRows = back;
              this._archivePage?.hidden.delete(id);
              // A read begun during the restore can still be hiding this row.
              if (flight?.hidden.has(id)) flight.restart = true;
            }
          }
        }
      } finally {
        this._archiveRestores.delete(id);
        // Refresh page boundaries and totals if the view is still open, even
        // when this restore started in a previous view or under other filters.
        this.archiveLoad();
      }
    },

    _archiveRemoveVisibleRow(id) {
      if (!this.archiveRows.some(row => row.id === id)) return false;
      this.archiveRows = this.archiveRows.filter(row => row.id !== id);
      this._archivePage?.hidden.add(id);
      return true;
    },

    // A restore or deletion removes the row and closes its read-only overlay.
    // For off-page tickets, only a confirmed Archive removal changes the list.
    archiveDropRow(id, confirmedArchiveRemoval = false) {
      const pending = this._archiveRestores.get(id);
      const supersedesRestore = pending && !pending.superseded;
      if (pending) pending.superseded = true;
      const detail = this._archiveDetailId === id;
      if (detail) this.archiveCloseDetail();
      if (this._archiveRemoveVisibleRow(id) || supersedesRestore || detail || confirmedArchiveRemoval) this._archiveInvalidatePage();
    },

    archivePatchRow(ticket) {
      const pending = this._archiveRestores.get(ticket.id);
      if (pending) pending.superseded = true;
      const idx = this.archiveRows.findIndex(r => r.id === ticket.id);
      if (idx >= 0) {
        const next = this.archiveRows.slice();
        const row = {
          ...next[idx], title: ticket.title,
          ...('path' in ticket ? { path: ticket.path, project: this.ticketProjectName(ticket) } : {}),
          ...('pipeline' in ticket ? { pipeline: ticket.pipeline } : {}),
          ...('agent' in ticket ? { agent: ticket.agent } : {}),
          ...('branch' in ticket ? { branch: ticket.branch } : {}),
          status: ticket.archived_from || '',
          archived_at: ticket.archived_at ?? next[idx].archived_at,
          archived_by: ticket.archived_by,
        };
        const page = this._archivePage;
        if (page) {
          const state = this._archiveState();
          if (archiveRowMatches(archiveKeys(row), archiveParseQuery(state.query), state, page.cutoff)) next[idx] = row;
          else { next.splice(idx, 1); page.shown--; }
          archiveOrderRows(next, state);
        } else {
          next[idx] = row;
        }
        this.archiveRows = next;
      }
      // The event cannot give us the new page boundary, counts or facets;
      // and the row projection (e.g. wall time and legacy mtime) can differ.
      this._archiveInvalidatePage();
    },
  };
}
