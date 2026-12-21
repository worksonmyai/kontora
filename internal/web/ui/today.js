import { statsCompact, statsDuration } from './stats.js';

const TODAY_POLL_MS = 30_000;
const DATE = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric', timeZone: 'UTC' });
const USD = new Intl.NumberFormat(undefined, { style: 'currency', currency: 'USD' });
const money = micro => USD.format(micro / 1e6);
const clock = timestamp => timestamp?.slice(11, 16) || '';
const count = (n, singular, plural = singular + 's') => `${n} ${n === 1 ? singular : plural}`;

function todayRows(data) {
  const d = data || {};
  const waiting = (d.questions || 0) + (d.review || 0) + (d.blocked || 0);
  const failures = (d.failed_runs || 0) + (d.failed_automations || 0);
  const scheduled = (d.scheduled_tickets || 0) + (d.scheduled_automations || 0);
  const reasons = [[d.questions, 'question'], [d.review, 'human review'], [d.blocked, 'blocked ticket']]
    .filter(([n]) => n).map(([n, label]) => count(n, label));
  const rows = [
    { key: 'shipped', label: 'Shipped', figure: d.shipped, sub: d.unmerged ? `${d.unmerged} unmerged` : '',
      text: d.shipped ? `${count(d.shipped, 'ticket')} finished since midnight.` : 'No tickets finished today.',
      flag: 'shipped-today', column: 'done' },
    { key: 'waiting', label: 'Waiting on you', figure: waiting,
      sub: d.oldest_waiting ? 'oldest recorded ' + statsDuration(Date.parse(d.updated_at) - Date.parse(d.oldest_waiting)) : '',
      text: waiting ? `${reasons.join(', ')} ${waiting === 1 ? 'needs' : 'need'} attention.` : 'Nothing needs your attention.',
      flag: 'waiting' },
    { key: 'running', label: 'In flight', figure: d.running, sub: d.slots ? `${d.slots} slots total` : '',
      text: `${count(d.running || 0, 'ticket')} running. ${count(d.queued || 0, 'ticket')} in the queue.`,
      flag: 'running', column: 'in_progress' },
    { key: 'failed', label: 'Needs a look', figure: failures,
      sub: d.automations_available === false ? 'Automation history unavailable' : '',
      text: failures ? `${count(d.failed_runs || 0, 'stage run')} and ${count(d.failed_automations || 0, 'automation run')} failed today.`
        : (d.automations_available === false ? 'No failed stage runs today.' : 'No failed runs today.'),
      flag: d.failed_runs ? 'failed-today' : '', automation: !!d.failed_automations,
      automationID: d.failed_automation_id },
    { key: 'scheduled', label: 'Rest of today', figure: scheduled,
      sub: d.automations_available === false ? 'Automation schedule unavailable' : '',
      text: scheduled ? `${count(d.scheduled_tickets || 0, 'ticket')} and ${count(d.scheduled_automations || 0, 'automation run')} scheduled before midnight.`
        : (d.automations_available === false ? 'No tickets scheduled later today.' : 'Nothing else is scheduled today.'),
      flag: d.scheduled_tickets ? 'scheduled-today' : '', column: 'open', automation: !!d.scheduled_automations },
  ];
  return rows.map((row, i) => ({ ...row, figure: data ? row.figure ?? 0 : '–', text: data ? d.briefing?.sections?.[i] || row.text : '' }));
}

function todayDerive(data) {
  const rows = todayRows(data);
  if (!data) return { rows, hours: [], projects: [], spend: [] };
  const totalWait = rows[1].figure;
  const spend = [['Shipped', data.spend?.shipped], ['Other ticket work', data.spend?.other], ['Automations', data.spend?.automations]]
    .map(([label, part], i) => ({ label, key: i, usd: part?.micro_usd || 0, tokens: part?.tokens || 0, priced: part?.priced || 0, unpriced: part?.unpriced || 0 }));
  const totalUSD = spend.reduce((sum, p) => sum + p.usd, 0);
  const tokens = spend.reduce((sum, p) => sum + p.tokens, 0);
  const priced = spend.some(p => p.priced);
  const now = Date.parse(data.updated_at);
  const allHours = (data.hours || []).map((hour, i, hours) => ({ ...hour, endsAt: Date.parse(hours[i + 1]?.start || data.end) }));
  const firstActive = allHours.findIndex(hour => hour.working || hour.waiting || hour.scheduled || hour.endsAt > now);
  const hours = allHours.slice(Math.min(firstActive < 0 ? 9 : firstActive, 9));
  const capacity = Math.max(1, data.slots || 0, ...hours.map(h => h.working + h.waiting));
  const headline = totalWait ? `${count(totalWait, 'ticket')} ${totalWait === 1 ? 'needs' : 'need'} your attention.`
    : data.shipped ? `${count(data.shipped, 'ticket')} shipped today.`
    : data.running ? `${count(data.running, 'ticket')} running.` : 'A quiet day so far.';
  return {
    rows,
    date: DATE.format(new Date(data.start.slice(0, 10) + 'T12:00:00Z')),
    since: clock(data.start), updated: clock(data.updated_at), written: clock(data.briefing?.written_at), totalWait,
    headline: data.briefing?.headline || headline,
    lede: data.briefing?.lede || `${count(data.shipped || 0, 'ticket')} shipped. ${count(data.running || 0, 'ticket')} running and ${count(data.queued || 0, 'ticket')} queued.`,
    sources: `${count(data.stage_runs || 0, 'stage run')}${data.automations_available ? ' and ' + count(data.automation_runs || 0, 'automation run') : ''} since midnight`,
    projects: (data.projects || []).map(p => ({ ...p, detail: [p.shipped && p.shipped + ' done', p.running && p.running + ' active', p.waiting && p.waiting + ' on you'].filter(Boolean).join(' · ') || 'No activity' })),
    hours: hours.map((h, i) => {
      const start = Date.parse(h.start);
      return { ...h, current: start <= now && now < h.endsAt, future: start > now,
        tick: hours.length <= 16 || i % 2 === 0, workingPct: h.working / capacity * 100, waitingPct: h.waiting / capacity * 100,
        description: `${h.label}: ${h.working.toFixed(2)} working slot-hours, ${h.waiting.toFixed(2)} waiting slot-hours${h.scheduled ? ', scheduled work' : ''}` };
    }),
    spend: spend.map(p => ({ ...p, amount: p.priced ? money(p.usd) : '–', percent: totalUSD ? p.usd / totalUSD * 100 : 0 })),
    spendTotal: priced ? money(totalUSD) : '–', spendMeta: tokens ? `Est. · ${statsCompact(tokens)} tokens` : (priced ? 'Estimate' : ''),
    spendNote: spend.some(p => p.unpriced) ? 'Some runs have no price estimate.' : (!priced ? 'No cost estimates available.' : ''),
  };
}

export function kontoraToday() {
  let read;
  let timer;
  let missedPoll = false;
  let rewrite;
  return {
    today: null,
    todayDerived: todayDerive(null),
    todayProject: '',
    todayLoading: false,
    todayError: '',
    todayRewriting: false,
    todayRewriteError: '',
    todayFollowupContext: null,

    openToday() {
      this.closeToday();
      void this.fetchToday();
      timer = setInterval(() => {
        missedPoll = true;
        this.todayResume();
      }, TODAY_POLL_MS);
    },

    todayResume() {
      if (!missedPoll || document.hidden || this.needsAuth || this._appDestroyed) return;
      missedPoll = false;
      if (read) return;
      return this.fetchToday();
    },

    closeToday() {
      clearInterval(timer);
      missedPoll = false;
      read?.abort();
      rewrite?.abort();
      read = rewrite = null;
      this.todayLoading = this.todayRewriting = false;
      this.todayRewriteError = '';
    },

    todayProjectOptions() {
      return ['', ...(this.configCache?.projects || []).map(project => project.name)];
    },

    setTodayProject(project) {
      if (project === this.todayProject) return;
      rewrite?.abort();
      rewrite = null;
      this.todayRewriting = false;
      this.todayRewriteError = '';
      this.today = null;
      this.todayDerived = todayDerive(null);
      this.todayProject = project;
      void this.fetchToday();
    },

    todayQuery() {
      return this.todayProject ? '?project=' + encodeURIComponent(this.todayProject) : '';
    },

    async fetchToday() {
      if (this.currentView !== 'today' || this._appDestroyed) return;
      read?.abort();
      const request = read = new AbortController();
      this.todayLoading = !this.today;
      this.todayError = '';
      try {
        const res = await fetch('/api/today' + this.todayQuery(), { signal: request.signal });
        if (read !== request) return;
        if (res.status === 401) { this.closeToday(); this.needsAuth = true; return; }
        if (res.status === 400 && this.todayProject && !this.todayProjectOptions().includes(this.todayProject)) {
          this.setTodayProject('');
          return;
        }
        if (!res.ok) throw new Error('Could not load Today (' + res.status + ').');
        const data = await res.json();
        if (read !== request) return;
        this.todayDerived = todayDerive(data);
        this.today = data;
      } catch (e) {
        if (read === request) this.todayError = e.message || 'Could not load Today.';
      } finally {
        if (read === request) { read = null; this.todayLoading = false; }
      }
    },

    async rewriteToday() {
      if (rewrite || !this.today?.briefing_enabled) return;
      const request = rewrite = new AbortController();
      this.todayRewriting = true;
      this.todayRewriteError = '';
      try {
        const res = await fetch('/api/today/briefing' + this.todayQuery(), { method: 'POST', signal: request.signal });
        if (rewrite !== request) return;
        if (res.status === 401) { this.closeToday(); this.needsAuth = true; return; }
        const body = await res.json();
        if (rewrite !== request) return;
        if (!res.ok) throw new Error(body.error || 'Could not write the briefing.');
        await this.fetchToday();
      } catch (e) {
        if (rewrite === request) this.todayRewriteError = e.message || 'Could not write the briefing.';
      } finally {
        if (rewrite === request) { rewrite = null; this.todayRewriting = false; }
      }
    },

    async todayOpenBoard(row) {
      const columnKey = this.isMobile && row.key !== 'running' ? row.column : undefined;
      const result = this.navigateDestination({ view: 'board', ...(columnKey && { columnKey }) });
      const seq = this._navigationSeq;
      if (await result === false || seq !== this._navigationSeq) return;
      const tokens = ['is:' + row.flag];
      if (this.todayProject) tokens.push('project:=' + this._quoteFilterValue(this.todayProject));
      this.searchQuery = this.isMobile ? tokens.join(' ') : '';
      this.mobileStatusFilter = ':all';
      this.mobileProjectFilter = this.mobileAgentFilter = this.sourceFilter = '';
      this.needsInputOnly = false;
      this.boardFieldSelection = { filters: [], sort: '' };
      if (this.isMobile) {
        this.boardFilterWriteURL();
        this.recomputeBoard();
      } else {
        this.boardFilterBarOpen = true;
        this.boardFilterSet(tokens.join(' '));
        if (row.column) await this.expandBoardColumn(row.column, { focus: true });
      }
    },

    todayOpenAutomations(row) {
      const automationsId = row.automationID || null;
      return this.navigateDestination({ view: 'automations', automationsId, automationsMode: automationsId ? 'detail' : 'list' });
    },

    todayPageContext() {
      if (this.currentView === 'assistant') return this.todayFollowupContext;
      if (this.currentView !== 'today' || !this.today) return null;
      const d = this.todayDerived;
      return [`Today briefing for ${d.date}${this.todayProject ? ' (' + this.todayProject + ')' : ''}:`,
        d.headline, d.lede, ...d.rows.map(row => `${row.label}: ${row.figure}. ${row.text}`)];
    },

    async todayAskFollowup() {
      const context = this.todayPageContext();
      if (this.isMobile) {
        if (await this.mobileOpenAssistant() === false || this.currentView !== 'assistant') return;
        this.todayFollowupContext = context;
      } else {
        this.assistantPickChat('', false);
        this.assistantOpenWindow();
      }
      if (this.companionThread()) this._assistantEmptyThread();
      this.assistantShowChat();
      this.$nextTick(() => document.getElementById(this.assistantComposerID('input'))?.focus());
    },
  };
}
