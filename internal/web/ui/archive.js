import { filterSplitTerms, filterUnquote } from './filter.js';
import { managementRowClickConsumed, managementRowGesture } from './mobile-management.js';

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

// How many rows the list renders before "show more". Alpine binds every row it
// renders and holds those bindings for as long as the row is on the page, so an
// archive of a few thousand tickets rendered whole costs hundreds of megabytes
// in effects alone. activity.js windows its tape for the same reason.
const ARCHIVE_WINDOW = 100;
const ARCHIVE_MOBILE_FILTERS = { status: 'Status', project: 'Project', pipeline: 'Pipeline', agent: 'Agent', range: 'Any time' };
const archiveMonth = new Intl.DateTimeFormat(undefined, { month: 'long', year: 'numeric' });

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

function archiveRowMatches(row, keys, parsed, state, cutoff) {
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
  const out = all.filter(r => archiveRowMatches(r, archiveKeys(r), parsed, state, cutoff));
  const key = ARCHIVE_SORT_KEYS.indexOf(state.sortKey) >= 0 ? state.sortKey : 'archived';
  const dir = state.sortDir === 'asc' ? 1 : -1;
  out.sort((a, b) => {
    const ka = archiveKeys(a);
    const kb = archiveKeys(b);
    const va = archiveSortValue(ka, key);
    const vb = archiveSortValue(kb, key);
    if (va < vb) return -dir;
    if (va > vb) return dir;
    // Ties break on id so repeated renders agree on the same order.
    return ka.idText < kb.idText ? -1 : (ka.idText > kb.idText ? 1 : 0);
  });
  return { rows: out, tokens: parsed.tokens, total: all.length, shown: out.length };
}

export function kontoraArchive() {
  return {
    archiveRows: [],
    archiveLoading: false,
    archiveError: null,
    archiveQuery: '',
    archiveStatus: 'all',
    archiveProject: '',
    archivePipeline: 'all',
    archiveAgent: 'all',
    archiveRange: 'all',
    archiveSortKey: 'archived',
    archiveSortDir: 'desc',
    // How many of the filtered rows are rendered. Every change that re-derives
    // the list puts it back, so a new filter starts at the top of a short list
    // rather than rendering a thousand rows of a list nobody scrolled yet.
    archiveWindow: ARCHIVE_WINDOW,
    archiveTab: 'ticket',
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
    _archiveFlight: null,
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
      this.archiveLoad();
    },

    // Leaving the view drops its overlay, but must not clear a board ticket
    // selected by another navigation.
    closeArchive() {
      this._archiveEpoch++;
      if (this._archiveFlight) this._archiveFlight.again = false;
      this.archiveLoading = false;
      this.archiveError = null;
      this.archiveMobileClosePicker();
      if (this._archiveDetailId && this.selectedTicket && this.selectedTicket.id === this._archiveDetailId) {
        this._archiveClearDetail();
      }
      this._archiveDetailId = null;
      // The rows go with the view, along with the derived list the memo holds.
      // openArchive re-reads them, and the SSE handlers that patch the list
      // already run only while this view is open.
      this.archiveRows = [];
      this.archiveWindow = ARCHIVE_WINDOW;
      archiveMemo.key = null;
      archiveMemo.rows = null;
      archiveMemo.value = null;
    },

    async archiveLoad() {
      if (this.currentView !== 'archive') return;
      if (this._archiveFlight) {
        this._archiveFlight.again = true;
        if (!this.archiveRows.length) this.archiveLoading = true;
        return;
      }
      this._archiveFlight = {
        epoch: this._archiveEpoch,
        // Keep pending IDs fenced for this whole snapshot, even if their POST
        // settles (and removes the optimistic ID) before json() finishes.
        touched: new Set(this._archiveRestores.keys()),
        again: false,
      };
      // Alpine wraps the stored object; the finalizer must compare that proxy.
      const flight = this._archiveFlight;
      const mine = () => this._archiveEpoch === flight.epoch && this.currentView === 'archive';
      if (!this.archiveRows.length) this.archiveLoading = true;
      try {
        const res = await fetch('/api/tickets/archived');
        if (!mine()) return;
        if (res.status === 401) {
          this.needsAuth = true;
          this.archiveError = null;
          return;
        }
        if (!res.ok) throw new Error('archive request failed (' + res.status + ')');
        const payload = await res.json();
        if (!mine()) return;
        // SSE patches/deletes and optimistic restores win over the snapshot
        // this request started reading. Preserve touched rows by identity.
        const rows = (payload.tickets || []).filter(r =>
          !flight.touched.has(r.id) && !this._archiveRestores.has(r.id)).map(row => {
          const project = row.project || this.pathBasename(row.path);
          return project === (row.project || '') ? row : { ...row, project };
        });
        this.archiveRows = rows.concat(this.archiveRows.filter(r =>
          flight.touched.has(r.id) && !this._archiveRestores.has(r.id)));
        // A queued reload (including a config change) can make this snapshot
        // obsolete. Only the trailing read can decide a selection vanished.
        if (!flight.again) this.archiveReconcileProjectFilter();
        this.archiveError = null;
      } catch (e) {
        if (mine()) this.archiveError = String((e && e.message) || e);
      } finally {
        // A reopened view waits for the old decode without sharing its result.
        if (this._archiveFlight === flight) {
          this._archiveFlight = null;
          if (mine()) this.archiveLoading = false;
          if (flight.again && this.currentView === 'archive') this.archiveLoad();
        }
      }
    },

    _archiveTouchRow(id) {
      if (this._archiveFlight) this._archiveFlight.touched.add(id);
    },

    // The filtered and sorted list, memoized on the filter state and the row
    // array's identity. Every mutation replaces archiveRows rather than writing
    // into it, so identity alone catches a changed row.
    archiveView() {
      const state = {
        query: this.archiveQuery,
        status: this.archiveStatus,
        project: this.archiveProject,
        pipeline: this.archivePipeline,
        agent: this.archiveAgent,
        range: this.archiveRange,
        sortKey: this.archiveSortKey,
        sortDir: this.archiveSortDir,
      };
      // The clock only enters the key while a date range is set, so the 30s
      // tick does not re-derive a list no window applies to.
      const key = Object.values(state).concat(state.range === 'all' ? '' : this.now).join('\u0000');
      if (archiveMemo.key === key && archiveMemo.rows === this.archiveRows) return archiveMemo.value;
      archiveMemo.key = key;
      archiveMemo.rows = this.archiveRows;
      archiveMemo.value = archiveDerive(this.archiveRows, state, this.now);
      return archiveMemo.value;
    },

    // The rendered slice of the filtered list. The count line, the facet counts
    // and the empty state all still read the full list, so windowing changes
    // what is drawn and nothing else.
    archiveVisibleRows() {
      return this.archiveView().rows.slice(0, this.archiveWindow);
    },

    archiveHiddenCount() {
      return Math.max(0, this.archiveView().shown - this.archiveWindow);
    },

    archiveShowMore() {
      this.archiveWindow += ARCHIVE_WINDOW;
    },

    archiveResetWindow() {
      this.archiveWindow = ARCHIVE_WINDOW;
    },

    archiveCountLine() {
      const v = this.archiveView();
      const line = v.total + ' archived · ' + v.shown + ' shown';
      const hidden = this.archiveHiddenCount();
      return hidden ? line + ' · ' + (v.shown - hidden) + ' drawn' : line;
    },

    // Options come from archived rows. Keep the selected project if it is
    // still configured or a matching row is hidden during a restore.
    // A configured custom status appears without being named here.
    archiveOptions(field) {
      const seen = new Set();
      this.archiveRows.forEach(r => {
        const v = field === 'status' ? archiveRowStatus(r) : r[field];
        if (v) seen.add(v);
      });
      if (field === 'project' && this.archiveProject && this.archiveKeepProject(this.archiveProject)) seen.add(this.archiveProject);
      return [this.archiveAnyFilterValue(field), ...[...seen].sort()];
    },

    archiveKeepProject(name) {
      if ((this.configCache?.projects || []).some(project => project.name === name)) return true;
      for (const pending of this._archiveRestores.values()) {
        if (!pending.superseded && this.archiveRestoringProject(pending.row) === name) return true;
      }
      return false;
    },

    archiveReconcileProjectFilter() {
      const name = this.archiveProject;
      if (name && !this.archiveKeepProject(name) && !this.archiveRows.some(row => row.project === name)) {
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
      this.archiveQuery = '';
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
      this.archiveQuery = filterSplitTerms(this.archiveQuery).filter(t => t !== term).join(' ');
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
      if (this.archiveLoading) return 'Loading archive…';
      if (this.archiveError && !this.archiveRows.length) return 'Archive unavailable';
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

    archiveMobileFocusList(id) {
      if (!this.isMobile || this.currentView !== 'archive' || this.archiveDetailOpen()) return;
      const opener = id && [...(this.$refs.archiveMobileList?.querySelectorAll('[data-archive-mobile-open]') || [])]
        .find(button => button.dataset.archiveMobileOpen === id);
      this.restoreUiFocus(opener || this.$refs.archiveMobileHeading);
    },

    archiveMobileBackToList() {
      const id = this._archiveDetailId;
      this.archiveCloseDetail();
      this.$nextTick(() => this.archiveMobileFocusList(id));
    },

    async archiveMobileCopyID(id) {
      if (!id) return;
      // Invoke clipboard in the button's user activation, then dismiss.
      try {
        const copied = navigator.clipboard.writeText(id);
        this.archiveMobileClosePicker();
        await copied;
        this.showToast('Copied ' + id);
      } catch {
        this.archiveMobileClosePicker();
        this.error = 'Could not copy ' + id;
      }
    },

    archiveMobileRestore(id) {
      const fromDetail = this.archiveDetailOpen();
      this.archiveMobileClosePicker();
      this.archiveRestore(id);
      // The global dialog owner handles focus when a restore came from the picker.
      if (fromDetail) this.$nextTick(() => this.archiveMobileFocusList());
    },

    // ---- sidebar facets ----------------------------------------------------

    // While the archive is open the sidebar's project and agent rows drive the
    // archive's own filters rather than writing a board filter token.
    archiveToggleFacet(field, value) {
      this.archiveSetFilter(field, this.archiveFilterValue(field) === value ? this.archiveAnyFilterValue(field) : value);
    },

    archiveFacetActive(field, value) {
      return this.archiveFilterValue(field) === value;
    },

    archiveFacetCount(field, value) {
      return this.archiveRows.filter(r => (r[field] || '') === value).length;
    },

    // ---- row rendering -----------------------------------------------------

    // One click handler for the whole row. The three action buttons carry a
    // data-act rather than a binding of their own, which is three Alpine
    // bindings saved on every row the list draws.
    archiveRowClick(row, event) {
      const act = event.target.closest('[data-act]');
      switch (act && act.getAttribute('data-act')) {
        case 'restore': return this.archiveRestore(row.id);
        case 'copy': return this.archiveCopyRow(row);
        default: return this.archiveOpenRow(row);
      }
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

    archiveCopyRow(row) {
      const text = [row.id, row.branch].filter(Boolean).join(' · ');
      navigator.clipboard.writeText(text);
      this.showToast('copied · ' + text);
    },

    // ---- the read-only detail overlay --------------------------------------

    // The overlay is open only for a ticket this view itself opened. Clicking
    // the sidebar's Archive item while a board ticket is on screen leaves that
    // ticket in selectedTicket, and rendering it here would stamp a running
    // ticket as archived.
    archiveDetailOpen() {
      return this.currentView === 'archive'
        && !!this.selectedTicket
        && this.selectedTicket.id === this._archiveDetailId;
    },

    async archiveOpenRow(row, navigation = ++this._navigationSeq) {
      if (!row || !row.id || this.currentView !== 'archive' || navigation !== this._navigationSeq) return;
      if (this.archiveDetailOpen() && this.selectedTicket.id === row.id && !this.isSecondary(this.selectedTicket)) return;
      this.archiveMobileClosePicker();
      this.flushEditSave();
      this.editing = false;
      this.editingBody = false;
      ++this._editorGeneration;
      var detailSeq = ++this._ticketDetailSeq;
      var updateSeq = this._selectedTicketUpdateSeq;
      var mine = () => this.currentView === 'archive' && this._archiveDetailId === row.id && detailSeq === this._ticketDetailSeq;
      this.archiveTab = 'ticket';
      this._resetActivity();
      this._resetTicketCost();
      this.ticketChanges = null;
      this._archiveDetailId = row.id;
      // The row's fields are enough to draw the header while the body loads.
      // path rides along so the header's [tag] prefix has its fallback before
      // the body lands.
      this.selectedTicket = { id: row.id, source: 'primary', title: row.title, status: 'archived', branch: row.branch, path: row.path };
      this.writeHash();
      this.fetchTicketCost(row.id);
      this.archiveDetailLoading = true;
      try {
        while (mine()) {
          const res = await fetch('/api/tickets/' + encodeURIComponent(row.id));
          if (!mine()) return;
          if (res.status === 401) this.needsAuth = true;
          if (!res.ok) throw new Error(res.status === 404 ? 'Historical ticket ' + row.id + ' is missing. It may have been deleted.' : 'Failed to load ticket details (' + res.status + ')');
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
      const latest = this.latestCompletedRun();
      if (latest) this.fetchActivity(latest.stage, latest.run);
    },

    archiveCloseDetail(writeRoute = true) {
      if (writeRoute) ++this._navigationSeq;
      this._archiveClearDetail();
      this._archiveDetailId = null;
      if (writeRoute) this.writeHash();
    },

    _archiveClearDetail() {
      this.editing = false;
      this.editingBody = false;
      ++this._editorGeneration;
      this._ticketDetailSeq++;
      this.selectedTicket = null;
      this.archiveTab = 'ticket';
      this.archiveDetailLoading = false;
      this._resetActivity();
      this._resetTicketCost();
      this.ticketChanges = null;
    },

    // Meters in the archived Ticket panel, below the ribbon when present.
    // ribbonMeters() only produces meters for the two live statuses, so the
    // Archive renders its own without changing the board's behavior.
    archiveMeters() {
      const t = this.selectedTicket;
      if (!t) return [];
      const out = [];
      const cost = this.currentTicketCost();
      const estimate = this.costLabel(cost);
      if (estimate) out.push({ k: 'estimate', v: estimate, title: this.costTooltip(cost) });
      const wall = this.ticketWall();
      if (wall) out.push({ k: 'wall', v: wall });
      const segs = this.stageRibbon();
      if (segs.length && !this.isGraphTicket(this.selectedTicket)) {
        out.push({ k: 'stages', v: segs.filter(s => s.state === 'done').length + ' / ' + segs.length });
      }
      const tokens = this.tapeTokens(this.activity && this.activity.tape);
      if (tokens) out.push({ k: 'tokens', v: tokens });
      return out;
    },

    // The status the overlay's chip shows. Not archiveRowStatus(): a list row
    // carries archived_from in its own `status`, while GET /api/tickets/{id}
    // answers status: archived with archived_from beside it.
    archiveDetailStatus() {
      return (this.selectedTicket && this.selectedTicket.archived_from) || 'unknown';
    },

    // The archived stamp as the header pill writes it.
    archiveStamp() {
      const t = this.selectedTicket;
      if (!t || !t.archived_at) return 'archived';
      const parts = ['archived', this.timeAgo(t.archived_at)];
      if (t.archived_by) parts.push('by ' + t.archived_by);
      return parts.filter(Boolean).join(' · ');
    },

    // Churn is empty whenever the branch was deleted after the archive, which
    // is the common case. The rail names that rather than rendering blank.
    archiveChurnEmptyText() {
      const t = this.selectedTicket;
      if (!t || !t.branch) return 'This ticket never had a branch.';
      if (!this.ticketChanges) return 'Reading ' + t.branch + '…';
      return t.branch + ' is gone or carries no commits, so there is nothing left to diff.';
    },

    // ---- archive and restore -----------------------------------------------

    openArchivePrompt(id, trigger) {
      if (!id || this.archiveSubmitting || this.isSecondary(this.ticketIdentity(id)) || (this.isSecondary(this.selectedTicket) && this.selectedTicket.id === id)) return;
      this.rememberDialogTrigger?.('archive', trigger || this.dialogTrigger?.('archive', id));
      this._lifecycleArchiveCommand = this.lifecycleCommand(id, { id: 'archive', confirmed: true });
      this.archivePromptId = id;
      this.archiveNoteDraft = '';
      this.archivePromptError = null;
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
      if (!id || this.archiveSubmitting || this.isSecondary(this.ticketIdentity(id))) return;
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
        this.showToast(id + ' archived');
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
      if (idx < 0 || this._archiveRestores.has(id)) return;
      const pending = { row: this.archiveRows[idx], epoch: this._archiveEpoch, superseded: false };
      this._archiveRestores.set(id, pending);
      const mine = () => pending.epoch === this._archiveEpoch && this.currentView === 'archive';
      this._archiveTouchRow(id);
      this.archiveRows = this.archiveRows.filter(r => r.id !== id);
      if (this.selectedTicket && this.selectedTicket.id === id) this.archiveCloseDetail();
      let refresh = false;
      try {
        const res = await fetch('/api/tickets/' + encodeURIComponent(id) + '/restore', { method: 'POST' });
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          throw new Error(err.error || 'restore failed (' + res.status + ')');
        }
        const ticket = await res.json();
        if (!mine() || pending.superseded) {
          refresh = true;
          return;
        }
        this.archiveDropRow(id);
        this.applyTicketUpdate(ticket);
        this.recomputeBoard();
        this.showToast(id + ' restored to the board · ' + (ticket.status || ''));
      } catch (e) {
        if (mine() && !pending.superseded) {
          this._archiveTouchRow(id);
          const back = this.archiveRows.filter(r => r.id !== id);
          const row = pending.row;
          const project = this.archiveRestoringProject(row);
          back.splice(Math.min(idx, back.length), 0, project === row.project ? row : { ...row, project });
          this.archiveRows = back;
          this.error = String((e && e.message) || e);
        } else {
          refresh = true;
        }
      } finally {
        this._archiveRestores.delete(id);
        if (refresh && this.currentView === 'archive') this.archiveLoad();
        else if (mine() && !this._archiveFlight) this.archiveReconcileProjectFilter();
      }
    },

    // A ticket that is no longer archived leaves the list, and takes the
    // overlay with it: a restore from another browser or a file edit would
    // otherwise leave a read-only page open on a ticket that is back on the
    // board.
    archiveDropRow(id) {
      this._archiveTouchRow(id);
      const pending = this._archiveRestores.get(id);
      if (pending) pending.superseded = true;
      if (this._archiveDetailId === id) this.archiveCloseDetail();
      if (!this.archiveRows.some(r => r.id === id)) return;
      this.archiveRows = this.archiveRows.filter(r => r.id !== id);
    },

    // Patch one row in place of a reload, for the SSE update that arrives when
    // a ticket is archived while this view is open.
    archivePatchRow(ticket) {
      this._archiveTouchRow(ticket.id);
      const pending = this._archiveRestores.get(ticket.id);
      if (pending) pending.superseded = true;
      const idx = this.archiveRows.findIndex(r => r.id === ticket.id);
      if (idx < 0) {
        // A ticket archived from somewhere else: the list has to be re-read,
        // because the row carries a wall time the event does not.
        this.archiveLoad();
        return;
      }
      const next = this.archiveRows.slice();
      next[idx] = Object.assign({}, next[idx], {
        title: ticket.title,
        ...('path' in ticket ? { path: ticket.path, project: this.ticketProjectName(ticket) } : {}),
        status: ticket.archived_from || '',
        archived_at: ticket.archived_at,
        archived_by: ticket.archived_by,
      });
      this.archiveRows = next;
    },
  };
}
