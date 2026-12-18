import { kontoraAssistant } from './assistant.js';
import { BOT_QUESTION, BOT_RECEIPTS } from './bots_markup.js';

const segment = value => encodeURIComponent(value);
const profilePath = id => '/' + segment(id);
const runPath = ref => '/runs/' + segment(ref.automation_id) + '/' + segment(ref.run ?? ref.n);
const blankProfile = () => ({ id: '', name: '', brief: '', project: '', agent: '' });
const hues = ['indigo', 'cyan', 'amber', 'green', 'rose', 'mauve'];
const memoryLines = text => text ? text.split('\n') : [];

function routeNumber(value, zero = false) {
  const n = Number(value);
  return value != null && /^\d+$/.test(value) && Number.isSafeInteger(n) && (zero || n > 0) ? n : null;
}

export function parseBotsRoute(hash) {
  const match = hash.match(/^\/bots(?:\/([^/?]+)(?:(\/chat|\/edit)|\/runs\/([^/?]+)\/([1-9]\d*))?)?(?:\?(.*))?$/);
  if (!match) return null;
  try {
    const [, id, page, automation, run, query] = match;
    const params = new URLSearchParams(query);
    const tab = params.get('tab');
    const create = id === 'new' && !page && !automation;
    return {
      view: 'bots', botsId: id && !create ? decodeURIComponent(id) : '', botsChat: page === '/chat',
      botsMode: create ? 'new' : page === '/edit' ? 'edit' : '', botsChatHighlight: routeNumber(params.get('turn')),
      botsRun: automation ? { automation_id: decodeURIComponent(automation), run } : null,
      botsTab: ['actions', 'memory'].includes(tab) ? tab : 'runs', botsMemorySelected: routeNumber(params.get('revision'), true),
    };
  } catch { return { view: 'bots' }; }
}

export function botMemoryDiff(before, after) {
  const a = memoryLines(before), b = memoryLines(after), rows = [];
  let start = 0, endA = a.length, endB = b.length;
  while (start < endA && start < endB && a[start] === b[start]) rows.push({ kind: 'same', text: a[start++] });
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) { endA--; endB--; }
  const width = endB - start + 1;
  // Large replacements do not need a quadratic search for matching lines.
  const size = (endA - start + 1) * width;
  const common = size <= 250_000 ? new Uint32Array(size) : null;
  const index = (i, j) => (i - start) * width + j - start;
  if (common) {
    for (let i = endA - 1; i >= start; i--) {
      for (let j = endB - 1; j >= start; j--) {
        common[index(i, j)] = a[i] === b[j] ? 1 + common[index(i + 1, j + 1)]
          : Math.max(common[index(i + 1, j)], common[index(i, j + 1)]);
      }
    }
  }
  let i = start, j = start;
  while (i < endA || j < endB) {
    if (i < endA && j < endB && a[i] === b[j]) {
      rows.push({ kind: 'same', text: a[i++] });
      j++;
    } else if (i < endA && (j === endB || !common || common[index(i + 1, j)] >= common[index(i, j + 1)])) {
      rows.push({ kind: 'del', text: a[i++] });
    } else {
      rows.push({ kind: 'add', text: b[j++] });
    }
  }
  for (; endA < a.length; endA++) rows.push({ kind: 'same', text: a[endA] });
  return rows;
}

export function kontoraBots() {
  let draftForChat = null;
  let read = null;
  let activity = null;
  let listSequence = 0;
  let appliedSequence = -1;
  let listDirty = false;
  let listRefreshing = false;
  const floatingDrafts = new Map();
  return {
    botsRows: [],
    botsAvailable: false,
    botsLoading: false,
    botsPending: false,
    botsError: '',
    botsId: '',
    botsMode: '',
    botsChat: false,
    botsRun: null,
    botsDetail: null,
    botsThread: null,
    botsInitialDraft: '',
    botsChatContext: null,
    botsChatHighlight: null,
    botsProfileDraft: null,
    botsConfirmDelete: false,
    botsAnswerTarget: null,
    botsAnswer: '',
    botsShowAnswered: false,
    botsTab: 'runs',
    botsMemorySelected: null,
    botsMemoryMode: 'changes',
    botsQuery: '',
    botsQuestionMarkup: BOT_QUESTION,
    botsReceiptsMarkup: BOT_RECEIPTS,

    botsHash(id = this.botsId, opts) {
      opts ??= { chat: this.botsChat, mode: this.botsMode, run: this.botsRun, turn: this.botsChatHighlight,
        tab: this.botsTab, revision: this.botsMemorySelected };
      if (!id) return '#/bots' + (opts.mode === 'new' ? '/new' : '');
      // A profile may use the ID "new". Keep its URL separate from the create form.
      const path = id === 'new' ? '/%6Eew' : profilePath(id);
      const params = new URLSearchParams();
      if (opts.chat && opts.turn) params.set('turn', opts.turn);
      if (!opts.chat && !opts.run && !opts.mode && opts.tab && opts.tab !== 'runs') {
        params.set('tab', opts.tab);
        if (opts.tab === 'memory' && opts.revision != null) params.set('revision', opts.revision);
      }
      return '#/bots' + path + (opts.chat ? '/chat' : opts.run ? runPath(opts.run) : opts.mode === 'edit' ? '/edit' : '')
        + (params.size ? '?' + params : '');
    },
    botsOpen(id = '', opts = {}) {
      return this.navigateDestination(parseBotsRoute(this.botsHash(id, opts).slice(1)));
    },
    botsLeave() {
      this.botsLoading = true;
      read?.abort();
      read = null;
      activity = null;
      draftForChat = null;
      ++listSequence;
      this.botsDetail = null;
      this.botsThread = null;
      this.botsProfileDraft = null;
      this.botsAnswerTarget = null;
    },
    async botsRequest(path = '', method = 'GET', body, signal) {
      const opts = { method, signal };
      if (body !== undefined) {
        opts.headers = { 'Content-Type': 'application/json' };
        opts.body = JSON.stringify(body);
      }
      const res = await fetch('/api/bots' + path, opts);
      if (res.status === 401 && !signal?.aborted) this.needsAuth = true;
      if (res.ok && [202, 204].includes(res.status)) return null;
      const data = await res.json().catch(() => null);
      if (!res.ok || !data) throw Object.assign(new Error(data?.error || 'Bots request failed (' + res.status + ').'), { status: res.status });
      return data;
    },
    async botsLoadProfiles(signal, { join = false } = {}) {
      // A failed first read leaves the caller to read and report its own error.
      const shared = join && this._backgroundRead?.('bots', { join });
      if (shared) {
        const ok = await shared;
        // botsLeave aborts the joined route and drops the shared read's data.
        if (signal?.aborted || (ok && appliedSequence === listSequence)) return;
      }
      const sequence = ++listSequence;
      const data = await this.botsRequest('', 'GET', undefined, signal);
      if (sequence === listSequence && !signal?.aborted && !this._appDestroyed) {
        appliedSequence = sequence;
        this.botsRows = data.bots || [];
        this.botsAvailable = data.available === true;
        if (this.botsAvailable && this.assistantActiveBot && !this.botsRows.some(row => row.id === this.assistantActiveBot)) {
          this.assistantPickChat('', false);
        }
      }
      return data;
    },
    async botsRefreshList() {
      const shared = this._backgroundRead?.('bots');
      if (shared) return shared.then(() => {});
      listDirty = true;
      if (listRefreshing) return;
      listRefreshing = true;
      try {
        while (listDirty && !this._appDestroyed && !this.needsAuth) {
          listDirty = false;
          try { await this.botsLoadProfiles(); } catch { /* Keep the last usable badge count. */ }
        }
      } finally { listRefreshing = false; }
    },
    async botsApplyRoute(route, navigation) {
      const id = route.botsId || '';
      const chat = !!route.botsChat;
      const mode = route.botsMode || '';
      const run = route.botsRun || null;
      const reusable = id && id === this.botsId && this.botsDetail && !this.botsLoading && !this.botsError
        && !draftForChat && ((!chat && !this.botsChat && !mode && !this.botsMode && !run && !this.botsRun)
          || (chat && this.botsChat && this.botsThread));
      if (!reusable) this.botsLoading = true;
      this.botsTab = route.botsTab || 'runs';
      this.botsMemorySelected = route.botsMemorySelected ?? null;
      this.botsChatHighlight = route.botsChatHighlight || null;
      if (reusable) return true;

      read?.abort();
      const controller = read = new AbortController();
      const refresh = activity = { dirty: false, running: false };
      const current = () => read === controller && this._navigationSeq === navigation && !this._appDestroyed;
      const draft = chat && draftForChat?.id === id ? draftForChat.value : null;
      draftForChat = null;
      this.botsId = id;
      this.botsMode = mode;
      this.botsChat = chat;
      this.botsRun = run;
      this.botsDetail = null;
      this.botsThread = null;
      this.botsInitialDraft = draft?.text || '';
      this.botsChatContext = draft;
      this.botsProfileDraft = mode === 'new' ? blankProfile() : null;
      this.botsConfirmDelete = false;
      this.botsAnswerTarget = null;
      this.botsShowAnswered = false;
      this.botsMemoryMode = 'changes';
      this.botsError = '';
      try {
        if (!id) {
          await this.botsLoadProfiles(controller.signal, { join: true });
        } else {
          const detail = await this.botsRequest(profilePath(id), 'GET', undefined, controller.signal);
          if (!current()) return false;
          if (detail.profile?.id !== id) throw new Error('The server returned a different bot.');
          this.botsDetail = detail;
          if (mode === 'edit') this.botsProfileDraft = { ...detail.profile };
          if (chat) {
            const thread = await this.botsRequest(profilePath(id) + '/chat', 'GET', undefined, controller.signal);
            if (!current()) return false;
            if (!thread.id) throw new Error('The server did not return a bot chat.');
            this.botsThread = thread;
          }
        }
      } catch (error) {
        if (current()) {
          if (!id && !mode && error.status === 503) this.botsAvailable = false;
          else this.botsError = error.message;
        }
      } finally {
        if (current()) {
          this.botsLoading = false;
          if (refresh.dirty) void this.botsRefreshDetail();
          this.$nextTick(() => {
            if (current() && !this.interactionOwner?.()) {
              this.$refs.botsScroll?.scrollTo(0, 0);
              (this.$refs.botsHeading || document.querySelector('#bots-view h1'))?.focus({ preventScroll: true });
            }
          });
        }
      }
      return current();
    },
    botsRefresh() {
      if (this.botsChatContext) draftForChat = { id: this.botsId, value: this.botsChatContext };
      return this.botsOpen(this.botsId, { chat: this.botsChat, run: this.botsRun, mode: this.botsMode,
        turn: this.botsChatHighlight, tab: this.botsTab, revision: this.botsMemorySelected });
    },
    botsRefreshActivity() {
      void this.botsRefreshList();
      return this.botsRefreshDetail();
    },
    async botsRefreshDetail() {
      if (this.currentView !== 'bots' || !this.botsId || !activity) return;
      const refresh = activity;
      const signal = read.signal;
      const id = this.botsId;
      refresh.dirty = true;
      if (this.botsLoading || refresh.running) return;
      refresh.running = true;
      try {
        while (refresh.dirty && activity === refresh && !this._appDestroyed) {
          refresh.dirty = false;
          try {
            const detail = await this.botsRequest(profilePath(id), 'GET', undefined, signal);
            if (activity === refresh && detail.profile?.id === id && !this._appDestroyed) this.botsDetail = detail;
          } catch { /* Keep the last usable snapshot. */ }
        }
      } finally {
        refresh.running = false;
      }
    },
    botAssistant() {
      const assistant = kontoraAssistant(this.botsId);
      assistant.destroy = function () { this.assistantDestroy(); };
      return assistant;
    },
    floatingBotAssistant(botID) {
      const app = this;
      const path = profilePath(botID);
      let load = null, mounted = false, disposed = false;
      let detailSeq = 0;
      return {
        ...kontoraAssistant(botID, true),
        botsId: botID,
        botsDetail: null,
        botsChatContext: null,
        botsChatHighlight: null,
        assistantFloatingBotLoading: true,
        assistantFloatingBotError: '',
        assistantFloatingBotVisible: () => !disposed && app.assistantOpen && app.assistantActiveBot === botID && app.assistantFloatingAvailable(),
        botsOpen: (...args) => app.botsOpen(...args),
        botsRefreshList: () => app.botsRefreshList(),
        async botsRefreshActivity() {
          void app.botsRefreshList();
          const seq = ++detailSeq;
          try {
            const detail = await app.botsRequest(path, 'GET', undefined, load?.signal);
            if (!disposed && seq === detailSeq && detail.profile?.id === botID) this.botsDetail = detail;
          } catch { /* Keep the last usable snapshot. */ }
        },
        async assistantMountFloatingBot() {
          if (mounted || disposed) return;
          load?.abort();
          const controller = load = new AbortController();
          const current = () => controller === load && !disposed && this.assistantFloatingBotVisible();
          this.assistantFloatingBotLoading = true;
          this.assistantFloatingBotError = '';
          try {
            const [thread, detail] = await Promise.all([
              app.botsRequest(path + '/chat', 'GET', undefined, controller.signal),
              app.botsRequest(path, 'GET', undefined, controller.signal),
            ]);
            if (!current()) return;
            if (!thread.id || detail.profile?.id !== botID) throw new Error('The server did not return this bot chat.');
            this.botsDetail = detail;
            mounted = true;
            this.assistantMountBot(thread, detail.profile);
            const updateHeader = () => {
              if (current()) app._assistantActiveBotState = {
                id: botID, name: this.assistantBotName(), agent: this.assistantAgent.agent,
                autonomy: this.assistantEffectiveAutonomy(), chat_running: this.assistantStreaming,
              };
            };
            updateHeader();
            this.$watch?.('[assistantEffectiveAutonomy(), assistantStreaming, assistantBotName()]', updateHeader);
            this.assistantDraft = floatingDrafts.get(botID) || '';
            this.$nextTick(() => {
              if (current() && document.activeElement?.matches('#assistant-pane .assistant-window-chat[aria-pressed="true"]')) {
                this.$el.querySelector('textarea[role="combobox"]')?.focus({ preventScroll: true });
              }
            });
          } catch (error) {
            if (current()) this.assistantFloatingBotError = error.message;
          } finally {
            if (current()) this.assistantFloatingBotLoading = false;
          }
        },
        destroy() {
          disposed = true;
          load?.abort();
          if (mounted) {
            if (app._assistantActiveBotState?.id === botID) app._assistantActiveBotState = null;
            if (this.assistantDraft) floatingDrafts.set(botID, this.assistantDraft);
            else floatingDrafts.delete(botID);
          }
          this.assistantDestroy();
        },
      };
    },
    botsIdentityHue(id = '') {
      let hash = 0;
      for (const c of id) hash = (hash * 31 + c.charCodeAt(0)) >>> 0;
      return hues[hash % hues.length];
    },
    botsMonogram(name = '') {
      const words = name.trim().split(/\s+/u);
      return (words.length > 1 ? Array.from(words[0])[0] + Array.from(words[1])[0] : Array.from(words[0]).slice(0, 2).join('')).toUpperCase() || '•';
    },
    botsFilteredRows() {
      const query = this.botsQuery.trim().toLowerCase();
      return query ? this.botsRows.filter(row => [row.name, row.id, row.agent, row.project].some(s => s?.toLowerCase().includes(query))) : this.botsRows;
    },
    botsOpenQuestions() {
      return this.botsRows.reduce((count, row) => count + (row.open_questions || 0), 0);
    },
    // A reply preview is inside a link, so it must not render Markdown links.
    botsRenderReplyPreview(node, reply) {
      const parts = (reply || '').split(/((?<!`)`[^`\r\n]+`(?!`))/g);
      node.replaceChildren(...parts.map((part, index) => {
        if (index % 2 === 0) return document.createTextNode(part);
        const code = document.createElement('code');
        code.textContent = part.slice(1, -1);
        return code;
      }));
    },
    botsCount(n, singular, plural = singular + 's') { return (n ?? 0) + ' ' + (n === 1 ? singular : plural); },
    botsAge(time) {
      if (!(Date.parse(time) > 0)) return '';
      const age = this.timeAgo(time);
      return age === 'just now' ? age : age + ' ago';
    },
    botsStrip(row) {
      const outcomes = (row.run_outcomes || []).slice(-14);
      return Array(14 - outcomes.length).fill('').concat(outcomes);
    },
    botsStatus(run) {
      if (this.automationsRunActive(run)) return 'running';
      if (run?.phase === 'recovery_required') return 'failed';
      return this.automationsOutcome(run);
    },
    botsTabLabels() {
      const detail = this.botsDetail;
      return [
        { key: 'runs', label: 'runs', count: detail?.runs?.length || 0 },
        { key: 'actions', label: 'board actions', count: detail?.receipts?.length || 0 },
        { key: 'memory', label: 'memory', count: 'r' + (this.botsMemory()[0]?.revision || 0) },
      ];
    },
    async botsMutate(action) {
      if (this.botsPending) return;
      const navigation = this._navigationSeq;
      const current = () => this.currentView === 'bots' && this._navigationSeq === navigation && !this._appDestroyed;
      this.botsPending = true;
      this.botsError = '';
      try {
        await action(current);
      } catch (error) {
        if (current()) this.botsError = error.message;
      } finally {
        this.botsPending = false;
      }
    },
    botsProfileIDValid() { return /^[a-z][a-z0-9-]{0,62}$/.test(this.botsProfileDraft?.id || ''); },
    botsProfileBriefBytes() { return new TextEncoder().encode(this.botsProfileDraft?.brief || '').length; },
    botsProfileAgents() { return this.configCache?.bot_agents || this.configCache?.agents || []; },
    botsSaveProfile() {
      return this.botsMutate(async current => {
        const profile = { ...this.botsProfileDraft, name: this.botsProfileDraft.name.trim(), create_only: this.botsMode === 'new' };
        try {
          await this.botsRequest(profilePath(profile.id), 'PUT', profile);
        } catch (error) {
          if (profile.create_only && error.status === 409) throw new Error('That bot ID is already in use or was used before. Pick another.');
          throw error;
        }
        void this.botsRefreshList();
        if (current()) {
          await this.botsOpen(profile.id);
          this.showToast('saved bots.' + profile.id);
        }
      });
    },
    botsDeleteProfile() {
      if (!this.botsConfirmDelete) return;
      return this.botsMutate(async current => {
        const id = this.botsId;
        await this.botsRequest(profilePath(id), 'DELETE');
        if (current()) {
          await this.botsOpen();
          this.showToast('deleted bots.' + id);
        } else void this.botsRefreshList();
      });
    },
    botsOpenAutomation(row) {
      return this.navigateDestination({ view: 'automations', automationsId: row?.id,
        automationsMode: row ? 'detail' : 'list' });
    },
    botsSelectedRun() { return this.botsFindRun(this.botsRun); },
    botsFindRun(ref) {
      if (!ref) return null;
      return (this.botsDetail?.runs || []).find(run => this.botsRunKey(run) === this.botsRunKey(ref)) || null;
    },
    botsRunTitle(run) {
      return (run?.spec?.name || run?.key || run?.automation_id || 'Automation') + ' · run #' + (run?.n ?? run?.run);
    },
    botsRunKey(run) { return run.automation_id + ':' + (run.run ?? run.n); },
    botsRunLog(run) { return '/api/automations/' + segment(run.automation_id) + '/runs/' + segment(run.run ?? run.n) + '/log?raw=1'; },
    botsRunNeighbor(run, delta) {
      const runs = this.botsDetail?.runs || [];
      return runs[runs.findIndex(row => this.botsRunKey(row) === this.botsRunKey(run)) + delta];
    },
    botsRunRetained(run) { return !(this.botsDetail?.automations || []).some(row => row.id === run.automation_id); },
    botsRunReceipts(run) {
      return (this.botsDetail?.receipts || []).filter(r => r.source?.automation_id && this.botsRunKey(r.source) === this.botsRunKey(run));
    },
    botsRunQuestion(run) { return (this.botsDetail?.questions || []).find(q => this.botsRunKey(q) === this.botsRunKey(run)); },
    botsPendingQuestions() { return (this.botsDetail?.questions || []).filter(q => !q.sent).length; },
    botsQuestions(answered = false) { return (this.botsDetail?.questions || []).filter(q => !!q.answer === answered); },
    botsAnswerOpen(question) {
      this.botsAnswerTarget = this.botsRunKey(question);
      this.botsAnswer = '';
      this.$nextTick(() => document.getElementById('bots-answer')?.focus());
    },
    botsFollowup(run, answer = '') {
      return this.botsMutate(async current => {
        const id = this.botsId;
        const draft = await this.botsRequest(profilePath(id) + runPath(run) + '/followup', 'POST', { answer });
        void this.botsRefreshList();
        if (!current()) return;
        draftForChat = { id, value: draft };
        await this.botsOpen(id, { chat: true });
      });
    },
    botsSourceOpts(source) {
      return source?.automation_id && source.run ? { run: source } : source?.turn ? { chat: true, turn: source.turn } : {};
    },
    botsSourceHash(id, source) { return this.botsHash(id, this.botsSourceOpts(source)); },
    botsOpenSource(id, source) { return this.botsOpen(id, this.botsSourceOpts(source)); },
    botsSourceLabel(source) {
      if (source?.automation_id && source.run) return this.botsRunTitle(this.botsFindRun(source) || source);
      return source?.turn ? 'chat · turn ' + source.turn : '';
    },
    botsMemory() { return [...(this.botsDetail?.memory || [])].sort((a, b) => b.revision - a.revision); },
    botsMemoryRevision() {
      const revisions = this.botsMemory();
      return revisions.find(r => r.revision === this.botsMemorySelected) || revisions[0];
    },
    botsMemoryLines(revision) {
      const previous = this.botsMemory().find(r => r.revision === revision.revision - 1);
      return this.botsMemoryMode === 'full' ? memoryLines(revision.text).map(text => ({ kind: 'same', text }))
        : botMemoryDiff(previous?.text, revision.text);
    },
    botsUndo(revision) {
      return this.botsMutate(async current => {
        const id = this.botsId;
        const expected = this.botsMemory()[0]?.revision;
        await this.botsRequest(profilePath(id) + '/memory/undo', 'POST', { expected, revision });
        if (current()) {
          await this.botsRefreshDetail();
          if (!current()) return;
          await this.botsOpen(id, { tab: 'memory', revision: expected + 1 });
          this.showToast('restored r' + revision + ' as revision ' + (expected + 1));
        }
      });
    },
    botsBriefLines(text) { return memoryLines(text).length; },
  };
}
