import { clockHM } from './format.js';
import { statsChartsFactory } from './screens.js';

// Stats view. Merged into the kontora() component by index.js, so `this` here is
// the same Alpine object the board and Settings run on.

const STATS_RANGES = ['1d', '1w', '30d', '90d', 'all'];

// Chip labels. The long windows are cut to a whole number of weeks by the
// server — 35, 98 and 182 days — so a chip reading "30d" beside a caption
// reading "last 35 days" would contradict itself, and "all" would claim a
// lifetime total the 182-day cap does not deliver. The two short windows are
// cut to the day, so they are labelled as asked for.
const STATS_RANGE_LABELS = { '1d': '1d', '1w': '1w', '30d': '5w', '90d': '14w', all: '26w' };
const STATS_STAGE_MODES = ['time', 'tokens'];
const STATS_POLL_MS = 30000;

const STATS_UNITS = ['', 'k', 'M', 'B'];

function statsCompactPart(v) {
  return v.toFixed(1).replace(/\.0$/, '');
}

// statsCompact shortens a count for a 26px KPI value: 2.3k, 24M.
export function statsCompact(n) {
  let v = Number(n) || 0;
  let unit = 0;
  while (Math.abs(v) >= 1000 && unit < STATS_UNITS.length - 1) { v /= 1000; unit++; }
  // Rounding to one decimal can carry the value into the next unit: 999999 is
  // 1M, not the '1000k' that overflows the value slot.
  if (Math.abs(Number(v.toFixed(1))) >= 1000 && unit < STATS_UNITS.length - 1) { v /= 1000; unit++; }
  return (unit === 0 ? String(Math.round(v)) : statsCompactPart(v)) + STATS_UNITS[unit];
}

// statsDuration renders a span the way the design writes it: 22m, 1h 05m,
// 4h 12m, 3d 04h. Zero means "not measured" and renders as an em dash; a span
// too short to round to a minute is written as such, so a fast stage is not
// mistaken for one that recorded nothing.
export function statsDuration(ms) {
  const raw = Number(ms) || 0;
  if (raw <= 0) return '—';
  const total = Math.round(raw / 60000);
  if (total <= 0) return '<1m';
  const days = Math.floor(total / 1440);
  const hours = Math.floor((total % 1440) / 60);
  const mins = total % 60;
  if (days > 0) return days + 'd ' + String(hours).padStart(2, '0') + 'h';
  if (hours > 0) return hours + 'h ' + String(mins).padStart(2, '0') + 'm';
  return total + 'm';
}

let charts;
function statsCharts() {
  return charts ??= statsChartsFactory({ statsCompact, statsDuration });
}

export function statsDerive(payload) {
  return statsCharts().statsDerive(payload);
}

const traceFields = {
  trace_id: 'Trace', install_id: 'Install', version: 'Version', ticket_id: 'Ticket', workflow: 'Workflow',
  execution_id: 'Execution', node_id: 'Node', invocation_id: 'Invocation', wait_id: 'Wait', request_id: 'Request',
  event_id: 'Event', attempt: 'Attempt', port: 'Port', policy: 'Policy', next_poll: 'Next poll', retry_at: 'Retry at',
};
const tracePhases = {
  registry_queue: 'Registry queue', projection_queue: 'Projection queue', execution: 'Execution',
  worker_queue: 'Worker queue', startup: 'Startup', handler_entry: 'Handler entry', handler: 'Handler', host: 'Host calls',
};

async function diagnosticRead(path, signal) {
  try {
    const response = await fetch('/api/plugins/' + path, { signal, redirect: 'error', cache: 'no-store' });
    if (!response.ok) return response;
    return { data: await response.json() };
  } catch {
    return {};
  }
}

export function kontoraStats() {
  let diagnosticRequest;
  let pending = false;
  let missedPoll = false;
  return {
    // What the assistant is told about the Stats view. Null anywhere else, so a
    // question asked from the board is not answered about a window it cannot
    // see.
    statsPageContext() {
      if (this.currentView !== 'stats' || this.statsPluginsOpen) return null;
      const lines = ['Stats window: ' + this.statsRangeLabel(this.statsRange)];
      if (this.statsProject) lines.push('Stats project: ' + this.statsProject);
      if (this.statsPipeline !== 'all') lines.push('Stats pipeline: ' + this.statsPipeline);
      return lines;
    },

    statsPluginsOpen: false,
    statsPluginRuntimes: null,
    statsPluginHistory: null,
    statsPluginTrace: null,
    statsPluginSelected: '',
    statsPluginBusy: false,
    statsPluginError: '',
    statsPluginDetailError: '',

    clearStatsPlugins() {
      diagnosticRequest?.abort();
      diagnosticRequest = null;
      this.statsPluginsOpen = false;
      this.statsPluginRuntimes = this.statsPluginHistory = this.statsPluginTrace = null;
      this.statsPluginSelected = this.statsPluginError = this.statsPluginDetailError = '';
      this.statsPluginBusy = false;
    },

    async openStatsPlugins() {
      if (this.currentView !== 'stats' || this.needsAuth || this._appDestroyed) return;
      ++this._statsSeq;
      pending = this.statsLoading = false;
      this.statsPluginsOpen = true;
      await this.readStatsPlugins();
    },

    async readStatsPlugins({ cursor, trace } = {}) {
      if (!this.statsPluginsOpen || this.needsAuth || this._appDestroyed) return;
      diagnosticRequest?.abort();
      const request = diagnosticRequest = new AbortController();
      const read = async path => {
        const result = await diagnosticRead(path, request.signal);
        if (result.status === 401 && !request.signal.aborted && !this._appDestroyed && !this.needsAuth) {
          this.rememberBoardAuthMode(result);
          if (this.pocketIDAuth) {
            this.closeStats();
            this.requireBoardSignIn();
          }
        }
        return result;
      };
      this.statsPluginBusy = true;
      this.statsPluginSelected = trace || '';
      this.statsPluginTrace = null;
      this.statsPluginDetailError = '';
      if (!trace) this.statsPluginError = '';
      if (!cursor && !trace) this.statsPluginRuntimes = this.statsPluginHistory = null;
      const [result, runtime] = await Promise.all([
        read(trace ? 'traces/' + encodeURIComponent(trace) : 'history' + (cursor ? '?cursor=' + encodeURIComponent(cursor) : '')),
        trace || cursor ? null : read('diagnostics'),
      ]);
      if (request.signal.aborted || this.currentView !== 'stats' || this.needsAuth || this._appDestroyed) return;
      this.statsPluginBusy = false;
      if ([result, runtime].some(r => r?.status === 401 || r?.status === 403)) {
        this.statsPluginRuntimes = this.statsPluginHistory = this.statsPluginTrace = null;
        this.statsPluginError = 'Operator authentication required. Connect to an authenticated board to inspect plugins.';
      } else if (trace) {
        if (result.data?.trace_id === trace) this.statsPluginTrace = result.data;
        else this.statsPluginDetailError = result.status === 410 ? 'Trace expired. Refresh to see recent attempts.' : 'Trace unavailable.';
      } else {
        if (runtime) this.statsPluginRuntimes = runtime.data?.plugins ?? null;
        if (result.data) this.statsPluginHistory = result.data;
        else this.statsPluginError = result.status === 410 ? 'History expired. Refresh to start again.' : 'Attempt history unavailable.';
      }
    },

    statsPluginMS(value) {
      return Number.isFinite(value) ? Number(value.toFixed(2)) + ' ms' : 'Unavailable';
    },

    statsPluginDetails(trace) {
      return Object.entries(traceFields).filter(([key]) => trace[key]).map(([key, label]) => [label, trace[key]]);
    },

    statsPluginTimings(trace) {
      return Object.entries(tracePhases).map(([key, label]) => [label, this.statsPluginMS(trace.phases_ms?.[key])]);
    },

    statsRange: (function() {
      try {
        const saved = localStorage.getItem('kontora-stats-range');
        return STATS_RANGES.indexOf(saved) >= 0 ? saved : '90d';
      } catch (e) { return '90d'; }
    })(),
    statsStageMode: (function() {
      try {
        const saved = localStorage.getItem('kontora-stats-mode');
        return STATS_STAGE_MODES.indexOf(saved) >= 0 ? saved : 'time';
      } catch (e) { return 'time'; }
    })(),
    statsProject: '',
    statsPipeline: 'all',
    statsField: '',
    statsRanges: STATS_RANGES,
    statsStageModes: STATS_STAGE_MODES,
    stats: null,
    statsDerived: null,
    statsLoading: false,
    statsError: null,
    statsUpdated: '',
    _statsTimer: null,
    _statsSeq: 0,

    statsCompact: statsCompact,
    statsDuration: statsDuration,
    statsHeatWeeks(days) { return statsCharts().statsHeatWeeks(days); },
    statsFirstPassColor(pct) { return statsCharts().statsFirstPassColor(pct); },
    statsHeatColor(level, mobile) { return statsCharts().statsHeatColor(level, mobile); },

    // statsCards keeps the KPI strip six cards wide before the first payload
    // arrives, so the first paint is the real layout, not a blank frame.
    statsCards() {
      return this.statsDerived ? this.statsDerived.kpis : statsCharts().statsKpis({});
    },

    // openStats is called by gotoView, the one place currentView changes.
    openStats(read) {
      this.closeStats();
      this.fetchStats(read);
      this._statsTimer = setInterval(() => {
        // gotoView clears the timer on the way out. This is the backstop for
        // a timer that somehow outlives the view.
        if (this.currentView !== 'stats') { this.closeStats(); return; }
        missedPoll = true;
        this.statsResume();
      }, STATS_POLL_MS);
    },

    statsResume() {
      if (!missedPoll || document.hidden || this.needsAuth || this._appDestroyed) return;
      missedPoll = false;
      if (pending) return;
      return this.fetchStats();
    },

    closeStats() {
      this.clearStatsPlugins();
      if (this._statsTimer === null) return;
      missedPoll = false;
      clearInterval(this._statsTimer);
      this._statsTimer = null;
    },

    statsFieldOptions() {
      return this.ticketFieldEntries().filter(([, field]) =>
        field.type === 'bool' || (field.type === 'string' && field.enum?.length));
    },

    setStatsField(key) {
      this.statsField = key;
      this.fetchStats();
    },

    statsQuery() {
      let q = 'range=' + encodeURIComponent(this.statsRange);
      if (this.statsProject) q += '&project=' + encodeURIComponent(this.statsProject);
      if (this.statsPipeline !== 'all') q += '&pipeline=' + encodeURIComponent(this.statsPipeline);
      if (this.statsField) q += '&field=' + encodeURIComponent(this.statsField);
      return q;
    },

    async fetchStats(read) {
      if (this.currentView !== 'stats' || this.statsPluginsOpen || this._appDestroyed || this.needsAuth) return;
      if (!this.stats) this.statsLoading = true;
      if (this.statsField && !this.statsFieldOptions().some(([key]) => key === this.statsField)) {
        this.statsField = '';
      }
      // Two filter changes in a row leave two requests in flight, and the
      // first can answer last. Only the newest one is allowed to land.
      pending = true;
      const seq = ++this._statsSeq;
      const current = () => seq === this._statsSeq && !this._appDestroyed && !this.needsAuth;
      const project = this.statsProject;
      try {
        const url = '/api/stats?' + this.statsQuery();
        if (read && (read.url !== url || read.config !== this.configCache)) {
          read.controller.abort();
          read = null;
        }
        const res = await (read?.response || fetch(url));
        if (!current()) return;
        // A session that expires while Stats is open shows the login prompt,
        // the way every other fetch in the app treats a 401. Polling a dead
        // session behind a red error string would never recover.
        if (res.status === 401) {
          this.closeStats();
          this.needsAuth = true;
          this.statsError = null;
          return;
        }
        if (!res.ok) throw new Error('stats request failed (' + res.status + ')');
        const payload = await res.json();
        if (!current()) return;
        // Stats can match tickets hidden from both Board and Archive. An empty
        // result for the current window or pipeline does not prove a project is gone.
        if (this.currentView === 'stats' && project && payload.project_matched === false && this.configCache &&
            !(this.configCache.projects || []).some(entry => entry.name === project)) {
          this.statsProject = '';
          return this.fetchStats();
        }
        this.stats = payload;
        this.statsDerived = statsDerive(payload);
        this.statsUpdated = clockHM(new Date());
        this.statsError = null;
      } catch (e) {
        if (!current()) return;
        this.statsError = String((e && e.message) || e);
      } finally {
        if (seq === this._statsSeq) {
          pending = false;
          this.statsLoading = false;
        }
      }
    },

    setStatsRange(range) {
      if (this.statsRange === range) return;
      this.statsRange = range;
      try { localStorage.setItem('kontora-stats-range', range); } catch (e) { /* private mode */ }
      this.fetchStats();
    },

    // Both orders are already in the payload the page holds, so switching mode
    // redraws the card and asks the daemon for nothing.
    setStatsStageMode(mode) {
      if (this.statsStageMode === mode) return;
      this.statsStageMode = mode;
      try { localStorage.setItem('kontora-stats-mode', mode); } catch (e) { /* private mode */ }
    },

    statsStageRows() {
      if (!this.statsDerived) return [];
      return this.statsStageMode === 'tokens' ? this.statsDerived.stagesByTokens : this.statsDerived.stages;
    },

    // Tokens mode has rows to show only where something recorded counts, so an
    // empty card there means the window went unmeasured, not that it was idle.
    statsStageEmpty() {
      if (this.statsStageMode === 'tokens' && this.statsDerived && this.statsDerived.stages.length) {
        return 'no token counts in this window';
      }
      return 'no data in this window';
    },

    // The median cycle is a ticket figure rather than a stage one, so it stands
    // even when no stage ran; a stage-token total with no stages does not.
    statsStageCaption() {
      if (!this.statsDerived) return '';
      if (this.statsStageMode !== 'tokens') return 'median cycle ' + this.statsDerived.medianCycle;
      return this.statsDerived.stagesByTokens.length ? this.statsDerived.stageTokens : '';
    },

    setStatsProject(name) {
      if (this.statsProject === name) return;
      this.statsProject = name;
      this.fetchStats();
    },

    setStatsPipeline(name) {
      if (this.statsPipeline === name) return;
      this.statsPipeline = name;
      this.fetchStats();
    },

    statsRangeLabel(range) {
      return STATS_RANGE_LABELS[range] || range;
    },

    // The two throughput charts are titled by the bucket the server cut, so a
    // one-day window reads "per hour" rather than claiming a week it does not
    // cover. Before the first payload the default matches the default range.
    statsBucketUnit() {
      return (this.statsDerived && this.statsDerived.unit) || 'week';
    },

    statsWindowLabel() {
      const win = (this.stats && this.stats.window) || null;
      if (!win) return '';
      // Days, not weeks: the window spans one more Sunday bucket than its length
      // whenever it opens mid-week, and the chip beside this would disagree.
      const days = win.days || 0;
      const span = 'last ' + days + (days === 1 ? ' day' : ' days');
      return this.statsUpdated ? span + ' · updated ' + this.statsUpdated : span;
    },

    statsMobileWindowLabel() {
      const days = this.stats?.window?.days;
      if (!days) return this.statsLoading ? 'Loading…' : '';
      const weeks = days / 7;
      const span = Number.isInteger(weeks)
        ? 'Last ' + weeks + (weeks === 1 ? ' week' : ' weeks')
        : 'Last ' + days + (days === 1 ? ' day' : ' days');
      return this.statsUpdated ? span + ' · updated ' + this.statsUpdated : span;
    },

    statsProjectOptions() {
      const options = (this.configCache?.projects || []).map(project => project.name);
      // A selected configured name can still match a repository basename
      // after the project is removed. Keep that exact value selectable.
      if (this.statsProject && !options.includes(this.statsProject)) options.push(this.statsProject);
      return ['', ...options];
    },

    statsPipelineOptions() {
      return ['all'].concat((this.configCache && this.configCache.pipelines) || []);
    },
  };
}
