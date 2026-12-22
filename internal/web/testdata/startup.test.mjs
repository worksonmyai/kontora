import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';
import { boardActivityFixture, boardActivityPath as ACTIVITY } from './browser_fixture.mjs';
import { scopedQueries } from './browser_queries.mjs';

// Startup ordering in the compiled IIFE, with fake network, timers and stream.
const bundle = fs.readFileSync(process.env.KONTORA_BUNDLE, 'utf8');
const themeScript = fs.readFileSync(new URL('../static/theme.js', import.meta.url), 'utf8');

for (const [preference, prefersDark, palette, search = '', ui] of [
  [undefined, false, 'light'],
  ['system', false, 'light'],
  ['system', true, 'dark'],
  ['system', undefined, 'dark'],
  ['light', true, 'light'],
  ['dark', false, 'dark'],
  // bb follows the device and ignores the saved theme.
  ['light', true, 'dark', '?ui=bb', 'bb'],
  ['dark', false, 'light', '?q=x&ui=bb', 'bb'],
  ['light', true, 'light', '?ui=other'],
  ['dark', false, 'dark', '?ui=BB'],
]) {
  test(`before Alpine: ${preference} with device dark=${prefersDark} and search "${search}" applies ${palette}`, () => {
    const root = { dataset: { themePreference: preference }, style: {} };
    const globals = { document: { documentElement: root }, location: { search }, URLSearchParams,
      localStorage: { getItem: () => palette === 'light' ? 'dark' : 'light' } };
    if (prefersDark !== undefined) globals.matchMedia = query => {
      assert.equal(query, '(prefers-color-scheme: dark)');
      return { matches: prefersDark };
    };
    vm.runInNewContext(themeScript, globals);
    assert.equal(root.dataset.theme, palette);
    assert.equal(root.style.colorScheme, palette);
    assert.equal(root.dataset.ui, ui);
  });
}
const settle = async () => { for (let i = 0; i < 20; i++) await new Promise(resolve => setImmediate(resolve)); };

function themeSaved(config) {
  return { status: 204, headers: new Headers({
    'X-Kontora-Theme': config.theme, 'X-Kontora-Config-Revision': String(config.revision),
  }) };
}

const BOOTSTRAP = '/api/bootstrap';
const BOARD = '/api/board/query';
const COMPANION = '/api/assistant/companion';
const AUTOMATIONS = '/api/automations';
const THREADS = '/api/assistant/threads';
const BOTS = '/api/bots';
const companionThreadID = 'k0123456789abcdef';
const BACKGROUND = [COMPANION, AUTOMATIONS, BOTS, THREADS, '/api/assistant'];
const LOOKUP = '/api/tickets/lookup';
const CATALOG = '/api/plugins/catalog';
const DETAIL = '/api/tickets/kon-detail';
const OVERVIEW = `${DETAIL}?view=overview`;
const COMPACT = `${DETAIL}?view=compact`;
const json = data => ({ ok: true, status: 200, json: async () => structuredClone(data) });

function harness({ status = 200, preference = 'system', dark = true, width = 1200, search = '', hash = '#/', saveTheme, readConfig, read, background = false, stored = {}, wait } = {}) {
  const root = { dataset: { themePreference: preference }, style: {} };
  const favicon = { href: '' };
  const faviconColor = { dataset: {} };
  const mediaListeners = new Set();
  const media = {
    matches: dark,
    addEventListener(type, fn) { if (type === 'change') mediaListeners.add(fn); },
    removeEventListener(type, fn) { if (type === 'change') mediaListeners.delete(fn); },
    change(matches) {
      this.matches = matches;
      for (const fn of mediaListeners) fn({ matches });
    },
  };
  const writes = [];
  const requests = [];
  const boardRequests = [];
  const streams = [];
  const timers = [];
  const listeners = new Map();
  const storage = new Map(Object.entries(stored));
  let boardWatch;
  let now = Date.now();
  const location = { protocol: 'http:', host: 'localhost', search, hash,
    get href() { return `${this.protocol}//${this.host}/${this.search}${this.hash}`; },
  };
  const history = {
    state: { unrelated: 'preserved' },
    replaceState(state, _title, url) {
      this.state = state;
      const { search, hash } = new URL(url, location.href);
      Object.assign(location, { search, hash });
    },
    pushState(state, title, url) { this.replaceState(state, title, url); },
  };
  const config = { theme: preference, revision: 1 };
  const tickets = new Map([
    ['kon-1', { id: 'kon-1', title: 'Primary', status: 'open' }],
    ['sec-1', { id: 'sec-1', source: 'team', title: 'Secondary', status: 'open' }],
    ['archived', { id: 'archived', title: 'History', status: 'archived', archived_from: 'done', archived_at: '2026-07-10T12:00:00Z' }],
  ]);
  const detail = { id: 'kon-detail', title: 'Exact detail', status: 'done', body: 'Only the detail read supplies the body' };
  const sources = ['primary', 'team'].map(id => ({ id, name: id, path: `/tickets/${id}`, available: true, error: '' }));
  const queries = scopedQueries({ records: tickets, sources: () => sources, config,
    projectName: t => t.project || '', projectForPath: () => null, projectTicket: t => t });
  const ctx = {
    console, structuredClone, TextEncoder, AbortController,
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn, ms) { timers.push({ fn, ms }); return timers.length; },
    clearTimeout(id) { if (timers[id - 1]) timers[id - 1].cleared = true; },
    setInterval() {}, clearInterval() {},
    requestAnimationFrame(fn) { return ctx.setTimeout(fn, 16); },
    cancelAnimationFrame(id) { ctx.clearTimeout(id); },
    localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value) },
    matchMedia() { return media; },
    window: {
      innerWidth: width,
      addEventListener(type, listener) {
        if (!listeners.has(type)) listeners.set(type, new Set());
        listeners.get(type).add(listener);
      },
      removeEventListener(type, listener) { listeners.get(type)?.delete(listener); },
    },
    getComputedStyle(el) {
      return { getPropertyValue: name => ({ '--st-review': '20 80% 50%', '--st-progress': '110 80% 50%',
        '--pipe-h': { mauve: '261 85% 79%', cyan: root.dataset.theme === 'light' ? '202 80% 35%' : '202 100% 75%' }[el.dataset.pipeColor] }[name] || '0 0 0') };
    },
    document: { documentElement: root, getElementById(id) { return id === 'machine-favicon-color' ? faviconColor : null; },
      querySelector: selector => selector === 'link[rel="icon"]' ? favicon : null, querySelectorAll() { return []; },
      addEventListener(type, listener) { ctx.window.addEventListener(type, listener); },
      removeEventListener(type, listener) { ctx.window.removeEventListener(type, listener); },
    },
    navigator: {}, location, history,
    URL, URLSearchParams,
    async fetch(url, options) {
      requests.push(url);
      let query;
      if (url === BOARD || url === BOOTSTRAP) {
        assert.equal(options?.method, 'POST');
        assert.equal(new Headers(options?.headers).get('Content-Type'), 'application/json');
        query = JSON.parse(options.body);
        if (url === BOOTSTRAP) {
          assert.equal(query.config_revision, config.revision);
          query = query.board;
        }
        boardRequests.push(query);
      }
      if (wait) await wait(url);
      if (status !== 200) return { ok: false, status, json: async () => ({}) };
      if (url === '/api/config/theme') {
        writes.push(options);
        const mode = JSON.parse(options.body).theme;
        if (saveTheme) return saveTheme(mode, config);
        config.theme = mode;
        config.revision++;
        return themeSaved(config);
      }
      if (url === '/api/config' && readConfig) return readConfig(config);
      const override = read?.(url, options, query);
      if (override) return override;
      switch (url) {
      case BOOTSTRAP: return json({ config_revision: config.revision,
        board: { ...queries.board(query), ...boardActivityFixture(tickets, config, sources) } });
      case BOARD: return json(queries.board(query));
      case ACTIVITY:
        assert.equal(options?.method ?? 'GET', 'GET');
        return json(boardActivityFixture(tickets, config, sources));
      case '/api/config': return json(config);
      case CATALOG: return json({ board: 'primary', revision: 'r1', views: [], commands: [] });
      case '/api/bots': return json({ available: true, bots: [] });
      case '/api/assistant/threads': return json({ threads: [] });
      case '/api/assistant': return json({ enabled: false });
      case COMPANION: return json({ enabled: true, name: 'Kotik', items: [] });
      case AUTOMATIONS: return json({ available: true, definitions: [] });
      case '/api/whats-new?since=': return json({});
      case '/api/archive/query':
        assert.equal(options?.method, 'POST');
        return json(queries.archive(JSON.parse(options.body)));
      case LOOKUP:
        assert.equal(options?.method, 'POST');
        return json(queries.lookup(JSON.parse(options.body)));
      case DETAIL:
      case OVERVIEW:
      case COMPACT:
        assert.equal(options?.method ?? 'GET', 'GET');
        return json(detail);
      case `${DETAIL}/cost`: return json({ id: detail.id });
      case `${DETAIL}/chain`: return json({});
      case `${DETAIL}/changes?view=opening`: return json({ id: detail.id, path: detail.path, branch: detail.branch, base_branch: detail.base_branch, files: [] });
      case `${DETAIL}/changes`: return json({ files: [] });
      default: throw new Error(`Unexpected startup fetch: ${options?.method ?? 'GET'} ${url}`);
      }
    },
    EventSource: class {
      constructor(url) { this.url = url; this.closed = false; this.listeners = {}; this.onerror = null; streams.push(this); }
      addEventListener(type, handler) { (this.listeners[type] ||= []).push(handler); }
      close() { this.closed = true; }
      emit(type, data = {}) { for (const h of this.listeners[type] || []) h({ data: JSON.stringify(data) }); }
      fail() { this.onerror?.({}); }
    },
  };
  vm.createContext(ctx);
  vm.runInContext(themeScript, ctx);
  vm.runInContext(bundle, ctx);
  const state = ctx.kontora();
  Object.assign(state, {
    $watch(expression, callback) {
      if (expression === 'scopedBoardSignature()') boardWatch = callback;
    },
    $nextTick(cb) { cb?.(); return Promise.resolve(); },
    $refs: {},
    initMobile() {}, _bindGlobalEvents() {}, setupAgentPicker() {}, _mountBoard() {},
    ...!background && { initAssistant() {}, companionInit() {}, companionRefresh() {}, automationsRefresh() {} },
  });
  const active = timer => !timer.fired && !timer.cleared;
  const fire = timer => { timer.fired = true; timer.fn(); };
  const count = url => requests.filter(r => r === url).length;
  return { state, requests, boardRequests, streams, listeners, location, history, count,
    root, media, mediaListeners, writes, config, tickets, detail, sources, queries, favicon, document: ctx.document,
    fireTimer(ms) {
      const timer = timers.find(t => t.ms === ms && active(t));
      assert.ok(timer, `expected a pending ${ms} ms timer`);
      fire(timer);
    },
    timerPending: ms => timers.some(t => t.ms === ms && active(t)),
    async flushWork() {
      await settle();
      for (let pass = 0; pass < 20; pass++) {
        const work = timers.filter(t => t.ms <= 100 && active(t)).sort((a, b) => a.ms - b.ms);
        if (!work.length) return;
        for (const timer of work) if (active(timer)) fire(timer);
        await settle();
      }
      assert.fail('short timers did not settle');
    },
    flushBoardWatch() {
      assert.equal(typeof boardWatch, 'function', 'startup must observe the scoped query');
      boardWatch(state.scopedBoardSignature());
    },
    dispatch(type, event = {}) {
      for (const listener of listeners.get(type) || []) listener(event);
    },
    setVisibility(hidden, advance = 0) {
      now += advance;
      ctx.document.hidden = hidden;
      for (const listener of listeners.get('visibilitychange') || []) listener();
    },
  };
}

const openStartup = h => {
  const init = h.state.init();
  h.streams[0].emit('open');
  return init;
};
const ids = rows => Array.from(rows, t => t.id);

test('a stalled first board decode times out, then Retry reads fresh rows', async () => {
  let decode, signal, retired;
  const h = harness({ read(url, options, query) {
    if (url !== BOARD || signal) return;
    signal = options.signal;
    retired = h.queries.board(query);
    return { ok: true, json: () => new Promise(resolve => { decode = resolve; }) };
  } });
  const init = openStartup(h);
  await settle();
  assert.equal(typeof decode, 'function');
  h.fireTimer(10000);
  await init;
  assert.equal(signal.aborted, true);
  assert.equal(h.state.ticketsLastLoaded, null);
  assert.equal(h.state.ticketBoardEmpty(), false);
  assert.match(h.state.ticketsLoadError, /timed out/);
  h.tickets.get('kon-1').title = 'Fresh after retry';
  await h.state.refreshTickets();
  decode(retired);
  await h.flushWork();
  assert.equal(h.count(BOARD), 2);
  assert.equal(h.state.ticketsLoadError, null);
  assert.equal(h.state.tickets[0]?.title, 'Fresh after retry');
});

test('narrowing the filter during the first decode cannot publish the old board', async () => {
  let decode, signal, broad;
  const h = harness({ read(url, options, query) {
    if (url !== BOARD || signal) return;
    signal = options.signal;
    broad = h.queries.board(query);
    return { ok: true, json: () => new Promise(resolve => { decode = resolve; }) };
  } });
  const init = openStartup(h);
  await settle();
  assert.equal(typeof decode, 'function');
  h.state.searchQuery = 'Secondary machine:=team';
  h.state.boardFilterWriteURL();
  h.flushBoardWatch();
  await h.flushWork();
  assert.deepEqual(h.boardRequests.map(q => q.text ?? ''), ['', 'secondary']);
  assert.deepEqual(h.boardRequests[1].machine, [{ value: 'team', exact: true }]);
  assert.equal(signal.aborted, true);
  assert.deepEqual(ids(h.state.tickets), []);
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  decode(broad);
  await init;
  await h.flushWork();
  assert.equal(h.state.scopedBoard.total, 1);
  assert.deepEqual(ids(h.state.tickets), []);
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  assert.equal(h.state.ticketsLoadError, null);
});

test('a cached page releases the connection and resyncs once after each restore', async () => {
  const h = harness();
  await openStartup(h);
  h.dispatch('pageshow', { persisted: false });
  for (let n = 1; n <= 7; n++) {
    const old = h.streams.at(-1);
    h.dispatch('pagehide', { persisted: true });
    h.setVisibility(true);
    assert.equal(old.closed, true);
    assert.equal(h.state.daemonConnected, false);
    h.tickets.get('kon-1').title = `Changed while away ${n}`;
    if (n % 2) h.setVisibility(false, 16000);
    h.dispatch('pageshow', { persisted: true });
    h.dispatch('online');
    h.dispatch('pageshow', { persisted: true });
    old.emit('open');
    old.fail();
    await h.flushWork();
    assert.equal(h.streams.length, n + 1);
    assert.equal(h.count(BOARD), n, 'wait for the new subscription');
    assert.equal(h.timerPending(3000), false);
    assert.equal(h.state.daemonConnected, false);
    h.streams.at(-1).emit('open');
    if (!(n % 2)) h.setVisibility(false, 16000);
    await h.flushWork();
    assert.equal(h.state.daemonConnected, true);
    assert.equal(h.timerPending(1500), false);
    for (const url of [BOARD, ACTIVITY, '/api/config']) assert.equal(h.count(url), n + 1, url);
    assert.equal(h.state.tickets[0].title, `Changed while away ${n}`);
  }
  h.dispatch('pagehide', { persisted: false });
  assert.ok(h.streams.every(stream => stream.closed));
});

test('pagehide before the first open transfers startup to the restored stream', async () => {
  const h = harness();
  const init = h.state.init();
  h.dispatch('pagehide', { persisted: true });
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.timerPending(1500), false);
  h.streams[0].emit('open');
  h.streams[0].fail();
  h.dispatch('online');
  h.dispatch('pageshow', { persisted: true });
  await settle();
  assert.deepEqual(h.requests, ['/api/config']);
  h.streams[1].emit('open');
  await init;
  await h.flushWork();
  assert.equal(h.count(BOARD), 1);
  assert.equal(h.count(ACTIVITY), 1);
});

test('pagehide cancels a pending retry and a stalled restore still refreshes detail', async () => {
  const h = harness({ hash: '#/t/kon-detail' });
  await openStartup(h);
  h.streams[0].fail();
  assert.equal(h.timerPending(3000), true);
  h.dispatch('pagehide', { persisted: true });
  assert.equal(h.timerPending(3000), false);
  h.dispatch('pageshow', { persisted: true });
  h.detail.title = 'While away';
  h.fireTimer(1500);
  await h.flushWork();
  assert.equal(h.state.selectedTicket.title, 'While away');
  h.detail.title = 'Before subscription';
  h.streams[1].emit('open');
  await h.flushWork();
  assert.equal(h.state.selectedTicket.title, 'Before subscription');
  assert.equal(h.count(OVERVIEW), 1);
  assert.equal(h.count(DETAIL), 2);
  assert.equal(h.count(BOARD), 0);
});

test('a restore during the first ticket lookup discards the snapshot from before pagehide', async () => {
  let release;
  const h = harness({ hash: '#/t/kon-detail', read(url) {
    if (url !== OVERVIEW || h.count(OVERVIEW) !== 1) return;
    const before = { ...h.detail };
    return new Promise(resolve => { release = () => resolve(json(before)); });
  } });
  const init = openStartup(h);
  await settle();
  h.dispatch('pagehide', { persisted: true });
  h.detail.body = 'Changed while away';
  h.dispatch('pageshow', { persisted: true });
  h.streams[1].emit('open');
  await h.flushWork();
  release();
  await init;
  await h.flushWork();
  assert.equal(h.state.selectedTicket?.body, h.detail.body);
  assert.equal(h.count(OVERVIEW), 2);
  assert.equal(h.count(BOARD), 0);
});

test('a stale Pocket ID probe cannot sign out a restored page or schedule a retry', async () => {
  let reject;
  const h = harness({ read(url, options) {
    if (url === '/api/config' && options.cache === 'no-store') return new Promise(resolve => { reject = resolve; });
  } });
  await openStartup(h);
  h.state.pocketIDAuth = true;
  h.streams[0].fail();
  h.dispatch('pagehide', { persisted: true });
  h.dispatch('pageshow', { persisted: true });
  h.streams[1].emit('open');
  reject({ ok: false, status: 401 });
  await h.flushWork();
  assert.equal(h.state.needsAuth, false);
  assert.equal(h.state.daemonConnected, true);
  assert.equal(h.timerPending(3000), false);
});

test('online, a restored page and reconnect coalesce one trailing board read', async () => {
  let release;
  const h = harness({ read(url, _options, query) {
    if (url !== BOARD || h.count(BOARD) !== 2) return;
    const before = h.queries.board(query);
    return new Promise(resolve => { release = () => resolve(json(before)); });
  } });
  await openStartup(h);
  h.dispatch('online');
  const refresh = h.state.refreshTickets();
  assert.equal(h.count(BOARD), 2);
  h.dispatch('pagehide', { persisted: true });
  h.tickets.get('kon-1').title = 'Changed while the board read was pending';
  h.dispatch('pageshow', { persisted: true });
  h.streams[1].emit('open');
  h.streams[1].emit('open');
  release();
  await refresh;
  await h.flushWork();
  assert.equal(h.count(BOARD), 3);
  assert.equal(h.state.tickets[0]?.title, 'Changed while the board read was pending');
  assert.equal(h.state.ticketsLoadError, null);
});

test('reconnects recheck release highlights without publishing an older in-flight response', async () => {
  const path = '/api/whats-new?since=0.39.0';
  const pending = [];
  const h = harness({ read(url) {
    if (url === '/api/whats-new?since=') return json({ version: '0.39.0' });
    if (url === path) return new Promise(resolve => pending.push(resolve));
  } });
  const reconnect = () => {
    h.streams.at(-1).fail();
    h.fireTimer(3000);
    h.streams.at(-1).emit('open');
  };
  await openStartup(h);
  await h.flushWork();
  assert.equal(h.count('/api/whats-new?since='), 1);
  assert.equal(h.state.whatsNewOpen, false);

  reconnect();
  assert.equal(pending.length, 1);
  reconnect();
  assert.equal(pending.length, 1, 'a reconnect must not overlap a release check');
  pending[0](json({ version: '0.41.0', releases: [{ version: '0.41.0' }] }));
  await h.flushWork();
  assert.equal(pending.length, 2, 'the latest connection needs a fresh check');
  assert.equal(h.state.whatsNewOpen, false, 'a reply from an older check must not open the popup');
  pending[1](json({ version: '0.42.0', releases: [{ version: '0.42.0' }] }));
  await h.flushWork();
  assert.equal(h.state.whatsNewOpen, true);
  assert.equal(h.state.whatsNewRange(), '0.39.0 → 0.42.0');
});

test('a reconnect under a detail keeps the same board query dirty until the list returns', async () => {
  const h = harness();
  await openStartup(h);
  h.location.hash = '#/t/kon-detail';
  await h.state.applyRoute();
  h.flushBoardWatch();
  await h.flushWork();
  assert.equal(h.count(BOARD), 1);
  assert.equal(h.state.selectedTicket?.id, h.detail.id);

  const ticket = h.tickets.get('kon-1');
  Object.assign(ticket, { title: 'Changed during disconnect', kontora: true, status: 'in_progress' });
  h.streams[0].fail();
  h.fireTimer(3000);
  h.streams[1].emit('open');
  await h.flushWork();
  assert.equal(h.count(BOARD), 1);
  assert.equal(h.count(OVERVIEW), 1);
  assert.equal(h.count(DETAIL), 1);
  assert.equal(h.count(ACTIVITY), 2);
  assert.equal(h.state.runningAgents, 1);

  h.location.hash = '#/';
  await h.state.applyRoute();
  h.flushBoardWatch();
  await h.flushWork();
  assert.equal(h.count(BOARD), 2);
  assert.deepEqual(h.boardRequests[1], h.boardRequests[0]);
  assert.equal(h.state.tickets.find(t => t.id === ticket.id)?.title, ticket.title);
});

async function editablePhone(read) {
  const h = harness({ hash: '#/t/kon-detail', width: 390, read });
  Object.assign(h.detail, { title: 'Before', status: 'open', description: '# Before', description_tail: '',
    body: '# Before', pipeline: 'plan', edit_revision: 'v1' });
  await openStartup(h);
  await h.flushWork();
  assert.equal(h.state.editing, true);
  return h;
}

for (const gap of [250, 16000]) test(`phone refreshes a clean editor after ${gap} ms away`, async () => {
  const h = await editablePhone();
  h.setVisibility(true);
  Object.assign(h.detail, { title: 'After', body: '\n# After', description: '\n# After', pipeline: 'verify', edit_revision: 'v2' });
  h.setVisibility(false, gap);
  h.dispatch('online');
  assert.match(h.state.mobileFreshnessMessage, /Checking/);
  assert.equal(h.state.mobileFreshnessRetry, false);
  await h.flushWork();
  assert.equal(h.count(DETAIL), 1);
  assert.equal(h.count(BOARD), 0);
  assert.equal(h.state.mobileFreshnessMessage, '');
  assert.equal(h.state.selectedTicket.title, 'After');
  assert.equal(h.state.selectedTicket.edit_revision, 'v2');
  assert.equal(h.state.editForm.body, '# After');
  assert.equal(h.state.editForm.pipeline, 'verify');
  assert.equal(await h.state.saveEdit(), true);
  assert.equal(h.count(`${DETAIL}/edit`), 0, 'adopting a clean document must not enqueue a write');
});

for (const action of ['note', 'inputs']) for (const dirty of [false, true]) {
  test(`${action} response updates the editor only if still clean: dirty=${dirty}`, async () => {
    const h = await editablePhone((url, options) => {
      if (url !== (action === 'note' ? `${DETAIL}/note` : DETAIL)) return;
      assert.equal(options.method, action === 'note' ? 'POST' : 'PUT');
      if (dirty) h.state.editForm.body = 'New typing';
      return json({ ...h.detail, title: 'After', description: '# After', body: '# After', pipeline: 'verify',
        edit_revision: 'v2', notes: [{ id: 'n1', text: 'Hello' }], inputs: { subject: 'test' } });
    });
    if (action === 'note') {
      h.state.noteDraft = 'Hello';
      await h.state.submitNote();
      assert.equal(h.state.selectedTicket.notes[0].text, 'Hello');
    } else {
      h.state._ticketMakeInputDraft([{ type: 'text', id: 'subject' }], 'verify');
      h.state.ticketInputDraft.rows[0].value = 'test';
      assert.equal(await h.state.submitTicketInputDraft(), true);
      assert.equal(h.state.selectedTicket.inputs.subject, 'test');
    }
    assert.equal(h.state.editForm.body, dirty ? 'New typing' : '# After');
    assert.equal(h.state.editForm.pipeline, dirty ? 'plan' : 'verify');
    assert.equal(h.state.selectedTicket.edit_revision, dirty ? 'v1' : 'v2');
    assert.equal(h.state._editorSaves[h.detail.id].revision, dirty ? 'v1' : 'v2');
    assert.equal(h.count(`${DETAIL}/edit`), 0);
  });
}

test('phone keeps a failed draft and its edit revision through an online refresh', async () => {
  const h = await editablePhone((url, options) => {
    if (url === `${DETAIL}/edit`) {
      assert.equal(options.method, 'PUT');
      assert.equal(JSON.parse(options.body).expected_edit_revision, 'v1');
      throw new Error('Lost acknowledgement');
    }
  });
  h.state.editForm.body = 'Keep me';
  assert.equal(await h.state.saveEdit(), false);
  h.dispatch('offline');
  assert.match(h.state.mobileFreshnessMessage, /Disconnected/);
  Object.assign(h.detail, { body: '# Remote', description: '# Remote', edit_revision: 'v2' });
  h.dispatch('online');
  await h.flushWork();
  assert.equal(h.state.mobileFreshnessMessage, '');
  assert.equal(h.state.editForm.body, 'Keep me');
  assert.equal(h.state.selectedTicket.edit_revision, 'v1');
  assert.equal(h.state._editorSaves[h.detail.id].revision, 'v1');
  assert.equal(h.state._editorSaves[h.detail.id].failed, true);
  assert.equal(h.count(`${DETAIL}/edit`), 1);
});

test('reconnect and online share the visible read and keep Retry until the document is verified', async () => {
  let release;
  const h = await editablePhone((url, options) => {
    if (url !== DETAIL) return;
    assert.equal(options.cache, 'no-store');
    if (h.count(DETAIL) === 1) return new Promise(resolve => { release = resolve; });
  });
  h.streams[0].fail();
  assert.match(h.state.mobileFreshnessMessage, /Disconnected/);
  h.fireTimer(3000);
  h.streams[1].emit('open');
  await settle();
  h.dispatch('online');
  assert.match(h.state.mobileFreshnessMessage, /Checking/);
  release(json({ ...h.detail, source: 'other' }));
  await h.flushWork();
  assert.equal(h.count(DETAIL), 1);
  assert.match(h.state.mobileFreshnessMessage, /failed/);
  assert.equal(h.state.mobileFreshnessRetry, true);
  await h.state.retryMobileFreshness();
  assert.equal(h.count(DETAIL), 2);
  assert.equal(h.state.mobileFreshnessMessage, '');
  assert.equal(h.state.mobileFreshnessRetry, false);
});

test('a burst of thin events shares one exact read and one retry when the first response is overtaken', async () => {
  let release;
  const h = await editablePhone(url => {
    if (url === DETAIL && h.count(DETAIL) === 1) return new Promise(resolve => { release = resolve; });
  });
  const burst = () => {
    for (let i = 0; i < 10; i++) h.streams[0].emit('ticket_updated', {
      id: h.detail.id, title: 'Event ' + i, status: 'open', pipeline: 'other',
    });
  };
  burst();
  assert.equal(h.state.editForm.pipeline, 'plan', 'a projection cannot change the editor baseline');
  await h.flushWork();
  assert.equal(h.count(DETAIL), 1);
  burst();
  await h.flushWork();
  assert.equal(h.count(DETAIL), 1);
  Object.assign(h.detail, { title: 'Current', description: '# Current', body: '# Current', edit_revision: 'v3' });
  release(json({ ...h.detail, title: 'Stale', edit_revision: 'v2' }));
  await h.flushWork();
  assert.equal(h.count(DETAIL), 2);
  assert.equal(h.state.selectedTicket.title, 'Current');
  assert.equal(h.state.editForm.body, '# Current');
  assert.equal(h.state._editorSaves[h.detail.id].revision, 'v3');
});

test('a secondary detail reload keeps the reviewed Claim revision and ignores primary namesakes', async () => {
  const exact = '/api/sources/team/tickets/kon-detail';
  const source = { id: 'kon-detail', source: 'team', title: 'Source', can_edit: true, can_claim: true,
    status: 'open', body: 'Reviewed', revision: 'reviewed', edit_revision: 'e1' };
  const h = await editablePhone(url => {
    if (url === exact) return json(source);
    if (url === '/api/ticket-sources') return json(h.sources);
  });
  await h.state.selectTicket({ ...source });
  await h.flushWork();
  assert.equal(h.count(exact), 1);
  h.streams[0].emit('ticket_updated', { id: source.id, status: 'open' });
  await h.flushWork();
  assert.equal(h.count(exact), 1);
  Object.assign(source, { body: 'Remote', revision: 'unseen', edit_revision: 'e2' });
  const event = { id: source.id, source: 'team', can_edit: true, status: 'open', revision: 'unseen' };
  h.streams[0].emit('secondary_ticket_updated', event);
  await h.flushWork();
  assert.equal(h.count(exact), 2);
  assert.equal(h.state.editForm.body, 'Remote');
  assert.equal(h.state.selectedTicket.revision, 'reviewed');
  assert.equal(h.state.selectedTicket.edit_revision, 'e2');
  h.state.editForm.body = 'Local draft';
  Object.assign(source, { body: 'Newer', edit_revision: 'e3' });
  h.streams[0].emit('secondary_ticket_updated', event);
  await h.flushWork();
  assert.equal(h.count(exact), 3);
  assert.equal(h.state.editForm.body, 'Local draft');
  assert.equal(h.state.selectedTicket.edit_revision, 'e2');
  assert.equal(h.state.selectedTicket.revision, 'reviewed');
  assert.equal(h.count(DETAIL), 0);
});

test('a short phone resume rechecks only the current review outcome without rebuilding the queue', async () => {
  const path = `${DETAIL}/review-outcome`;
  const ticket = { id: 'kon-detail', status: 'human_review', final_summary: 'First', review_revision: 'reviewed', can_control: true };
  const h = harness({ hash: '#/column/human_review', width: 390, read(url, _options, query) {
    if (query?.projection === 'review_ids') return json({ review_ids: [ticket.id], first_outcome: ticket,
      groups: [{ key: 'today', order: 0, count: 1 }] });
    if (url === path) return json(ticket);
  } });
  h.config.web_views = [{ plugin: 'reviews', id: 'queue', kind: 'human_review_queue' }];
  await openStartup(h);
  await h.state.openReviewQueue();
  assert.equal(h.state.reviewQueueOutcome(), 'First');
  h.setVisibility(true);
  Object.assign(ticket, { final_summary: 'Updated', review_revision: 'new' });
  h.setVisibility(false, 500);
  h.dispatch('online');
  await h.flushWork();
  assert.equal(h.state.reviewQueueOutcome(), 'Updated');
  assert.equal(h.state.reviewQueueTicket.review_revision, 'new');
  assert.equal(h.count(path), 1);
  h.streams[0].emit('secondary_ticket_updated', { ...ticket, source: 'team' });
  await h.flushWork();
  assert.equal(h.count(path), 1, 'a secondary namesake cannot invalidate the primary review');
  Object.assign(ticket, { final_summary: 'After events', review_revision: 'newer' });
  for (let i = 0; i < 10; i++) h.streams[0].emit('ticket_updated', { id: ticket.id, status: ticket.status });
  await h.flushWork();
  assert.equal(h.count(path), 2);
  assert.equal(h.state.reviewQueueOutcome(), 'After events');
  assert.equal(h.boardRequests.filter(q => q.projection === 'review_ids').length, 1);
  assert.equal(h.count(`${DETAIL}/review-complete`), 0);
});

test('a foreground resume during a detail read queues another exact read, not a board query', async () => {
  let release;
  const h = harness({ hash: '#/t/kon-detail', read(url) {
    if (url !== DETAIL || h.count(DETAIL) !== 1) return;
    const before = { ...h.detail };
    return { ok: true, json: () => new Promise(resolve => { release = () => resolve(before); }) };
  } });
  await openStartup(h);
  const startupBoardReads = h.count(BOARD);
  const refresh = h.state.refreshTickets();
  await settle();
  assert.equal(typeof release, 'function');
  h.detail.title = 'Changed while the detail read was pending';
  h.setVisibility(true);
  h.setVisibility(false, 15000);
  release();
  await refresh;
  await h.flushWork();
  assert.equal(h.count(OVERVIEW), 1);
  assert.equal(h.count(DETAIL), 2);
  assert.equal(h.count(BOARD), startupBoardReads);
  assert.equal(h.state.selectedTicket?.title, h.detail.title);
});

for (const failure of ['HTTP 503', 'network error']) {
  test(`reconnect hides remote markers after a config ${failure} and ticket refresh recovers them`, async () => {
    let configUnavailable = false;
    const h = harness({ async readConfig(config) {
      if (!configUnavailable) return { ok: true, json: async () => structuredClone(config) };
      if (failure === 'network error') throw new Error('Offline');
      return { ok: false, status: 503 };
    } });
    h.config.instance_name = 'studio';
    h.tickets.delete('kon-1');
    h.tickets.set('old-local', { id: 'old-local', title: 'A', status: 'in_progress', claimed_by: 'studio' });
    h.tickets.set('new-local', { id: 'new-local', title: 'B', status: 'in_progress', claimed_by: 'laptop' });
    const owners = () => Array.from(h.state.tickets, t => h.state.remoteRunOwner(t));
    await openStartup(h);
    assert.deepEqual(owners(), ['', 'laptop']);

    h.config.instance_name = 'laptop';
    configUnavailable = true;
    h.streams[0].fail();
    h.fireTimer(3000);
    h.streams[1].emit('open');
    await h.flushWork();
    assert.equal(h.count(BOARD), 2);
    assert.equal(h.count('/api/config'), 2);
    assert.equal(h.state.ticketsLoadError, null);
    assert.equal(h.state.configCache.instance_name, 'studio', 'keep the prior config for other controls');
    assert.deepEqual(owners(), ['', '']);

    configUnavailable = false;
    await h.state.refreshTickets();
    assert.equal(h.count('/api/config'), 3);
    assert.deepEqual(owners(), ['studio', '']);
  });
}

test('a foreground gap refreshes the board even when no stream error arrives', async () => {
  const h = harness();
  await openStartup(h);
  h.setVisibility(true);
  h.setVisibility(false, 1000);
  assert.equal(h.count(BOARD), 1);
  h.setVisibility(true);
  h.tickets.get('kon-1').title = 'Changed in the background';
  h.setVisibility(false, 16000);
  await h.flushWork();
  assert.equal(h.count(BOARD), 2);
  assert.equal(h.state.tickets[0]?.title, 'Changed in the background');
  assert.equal(h.streams[0].closed, false);
});

test('a current board 401 stops the stream and asks the user to sign in', async () => {
  let expired = false;
  const h = harness({ read(url) {
    if (expired && url === BOARD) return { ok: false, status: 401 };
  } });
  await openStartup(h);
  expired = true;
  await h.state.refreshTickets();
  assert.equal(h.state.needsAuth, true);
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.state.ticketsRefreshing, false);
  h.dispatch('pagehide', { persisted: true });
  h.dispatch('pageshow', { persisted: true });
  assert.equal(h.streams.length, 1);
});

for (const [hash, width, view] of [['#/', 1200, 'desktop'], ['#/', 390, 'phone-home'], ['#/column/open', 390, 'phone-column']]) {
  test(`${view} shares the first page and counters for ticket updates and deletes`, async () => {
    const h = harness({ hash, width });
    await openStartup(h);
    const ticket = h.tickets.get('kon-1');
    Object.assign(ticket, { kontora: true, execution_active: true, waiting_for_input: true });
    h.streams[0].emit('ticket_updated', ticket);
    h.streams[0].emit('ticket_updated', ticket);
    assert.equal(h.count(BOOTSTRAP), 0);
    await h.flushWork();
    assert.equal(h.count(BOOTSTRAP), 1);
    assert.equal(h.boardRequests.at(-1).view, view);
    assert.equal(h.state.runningAgents, 1);
    assert.equal(h.state.globalNeedsInputCount, 1);
    assert.equal(h.document.title, '(1 needs input) kontora');

    ticket.notes = [{ text: 'New note' }];
    h.streams[0].emit('ticket_updated', ticket);
    await h.flushWork();
    assert.equal(h.count(BOOTSTRAP), 2);

    h.tickets.delete(ticket.id);
    h.streams[0].emit('ticket_deleted', ticket);
    await h.flushWork();
    assert.equal(h.count(BOOTSTRAP), 3);
    assert.equal(h.count(BOARD), 1);
    assert.equal(h.count(ACTIVITY), 1);
    assert.equal(h.state.runningAgents, 0);
    assert.equal(h.state.globalNeedsInputCount, 0);
    assert.deepEqual(ids(h.state.tickets), []);
  });
}

test('a hidden tab still reads global activity after a ticket event', async () => {
  const h = harness();
  await openStartup(h);
  h.setVisibility(true);
  const ticket = h.tickets.get('kon-1');
  Object.assign(ticket, { kontora: true, status: 'in_progress' });
  h.streams[0].emit('ticket_updated', ticket);
  await h.flushWork();
  assert.equal(h.count(BOOTSTRAP), 0);
  assert.equal(h.count(ACTIVITY), 2);
  assert.equal(h.state.runningAgents, 1);
});

for (const first of [BOOTSTRAP, ACTIVITY]) {
  test(`slow event bootstrap keeps its board read when ${first} finishes first`, async () => {
    let release, signal, finish;
    const h = harness({ read(url, options, query) {
      if (url === BOOTSTRAP) {
        signal = options.signal;
        return { ok: true, json: () => new Promise(resolve => { release = () => resolve({
          board: { ...h.queries.board(query), running_agents: 3 }, config_revision: 1,
        }); }) };
      }
      if (url === ACTIVITY && signal) return new Promise(resolve => { finish = () => resolve(json(boardActivityFixture(h.tickets, h.config))); });
    } });
    await openStartup(h);
    const ticket = h.tickets.get('kon-1');
    h.streams[0].emit('ticket_updated', ticket);
    await h.flushWork();
    assert.equal(h.count(BOOTSTRAP), 1);
    Object.assign(ticket, { title: 'After timeout', kontora: true, status: 'in_progress' });
    h.fireTimer(250);
    await settle();
    assert.equal(signal.aborted, false);
    assert.equal(h.count(ACTIVITY), 2);
    assert.equal(h.count(BOARD), 1);
    if (first === ACTIVITY) finish(); else release();
    await settle();
    if (first === ACTIVITY) assert.equal(h.state.runningAgents, 1);
    else assert.equal(h.state.tickets[0].title, ticket.title);
    if (first === ACTIVITY) release(); else finish();
    await h.flushWork();
    assert.equal(h.state.runningAgents, 1);
    assert.equal(h.state.tickets[0].title, ticket.title);
    assert.equal(h.state.ticketsLoadError, null);
  });
}

for (const change of ['event', 'activity', 'route', 'config', 'stream', '409', '401', 'network']) {
  test(`event bootstrap handles ${change} before the response arrives`, async () => {
    let release;
    const h = harness({ read(url, options, query) {
      if (url === ACTIVITY && h.count(ACTIVITY) > 1) return json({ running_agents: 9 });
      if (url !== BOOTSTRAP || h.count(BOOTSTRAP) > 1) return;
      const board = { ...h.queries.board(query), running_agents: 3 };
      return new Promise((resolve, reject) => {
        release = () => {
          if (change === 'network') reject(new Error('Offline'));
          else if (['409', '401', 'stream'].includes(change)) resolve({ ok: false, status: change === '409' ? 409 : 401 });
          else resolve(json({ board, config_revision: 1 }));
        };
      });
    } });
    await openStartup(h);
    const ticket = h.tickets.get('kon-1');
    h.streams[0].emit('ticket_updated', ticket);
    await h.flushWork();
    assert.equal(typeof release, 'function');
    ticket.title = 'Newer';
    if (change === 'event') h.streams[0].emit('ticket_updated', ticket);
    if (change === 'activity') await h.state.refreshBoardActivity();
    if (change === 'route') {
      h.state.currentView = 'archive';
      h.flushBoardWatch();
    }
    if (change === 'config') h.state.invalidateConfigReads();
    if (change === 'stream') h.streams[0].fail();
    if (change === '409') h.config.revision++;
    release();
    await h.flushWork();
    assert.equal(h.state.needsAuth, change === '401');
    assert.notEqual(h.state.runningAgents, 3);
    if (change === '409') assert.equal(h.state.configCache.revision, 2);
    if (['401', 'stream'].includes(change)) {
      assert.equal(h.count(ACTIVITY), 1);
      assert.equal(h.count(BOARD), 1);
    } else {
      assert.equal(h.state.runningAgents, 9);
      if (['route', 'activity'].includes(change)) assert.equal(h.count(BOARD), 1);
      else {
        assert.equal(h.count(BOARD), 2);
        assert.equal(h.state.tickets[0].title, ticket.title);
      }
    }
  });
}

test('a burst of ticket events during a board decode coalesces one trailing query', async () => {
  let release;
  const h = harness({ read(url, _options, query) {
    if (url !== BOARD || h.count(BOARD) !== 2) return;
    const before = h.queries.board(query);
    return { ok: true, json: () => new Promise(resolve => { release = () => resolve(before); }) };
  } });
  await openStartup(h);
  const refresh = h.state.refreshTickets();
  await settle();
  assert.equal(typeof release, 'function');

  const primary = h.tickets.get('kon-1');
  const secondary = h.tickets.get('sec-1');
  primary.title = 'Updated primary';
  secondary.title = 'Updated secondary';
  for (let i = 0; i < 5; i++) {
    h.streams[0].emit('ticket_updated', primary);
    h.streams[0].emit('secondary_ticket_updated', { ticket: secondary });
  }
  await h.flushWork();
  assert.equal(h.count(BOARD), 2, 'same-query invalidation must not overlap the in-flight read');
  release();
  await refresh;
  await h.flushWork();
  assert.equal(h.count(BOARD), 3);
  assert.equal(h.state.tickets[0]?.title, primary.title);
  assert.equal(h.state.secondaryTickets[0]?.title, secondary.title);
});

for (const [view, width] of [['desktop', 1200], ['phone-home', 390]]) {
  test(`${view} keeps the last server card offline and refreshes Needs input without using local slots`, async () => {
    const h = harness({ width });
    const server = { id: 'server-studio', kind: 'server', name: 'Studio Mac', path: '', instance_color: 'mauve', available: true };
    h.sources.push(server);
    const card = { source: server.id, id: 'kon-1', title: 'Remote', status: 'checking', agent: 'pi', kontora: true,
      execution_active: true, claimed_by: 'workstation', waiting_for_input: true, waiting_question: 'Continue?' };
    const key = `${server.id}/${card.id}`;
    h.tickets.set(key, card);
    await openStartup(h);
    h.flushBoardWatch();
    await h.flushWork();
    const app = h.state;
    const remote = () => app.sourceTicketById(card.id, card);
    const machine = () => app.boardFilterRows('machine').find(row => row.value === 'studio mac');
    const inputCounts = () => [app.needsInputCount, app.globalNeedsInputCount, app._statusCounts.needsInput];
    assert.deepEqual(inputCounts(), [1, 1, 1]);
    assert.equal(app.runningAgents, 0);
    assert.equal(app._agentRunning.pi, undefined);
    assert.equal(app.boardRunningCount(), 1);
    assert.equal(app.needsLiveInput(remote()), true);
    assert.equal(machine().count, 1);
    assert.equal(app.sourceName(remote()), server.name);
    assert.equal(app.machineHue(remote()), 'mauve');
    assert.equal(app.remoteRunOwner(remote()), '');
    if (view === 'phone-home') {
      assert.equal(app.ticketKey(app.mobileHomeGroups()[0].rows[0]), key);
      assert.equal(app.mobileHomeGroups()[0].label, 'Needs input');
    } else {
      const html = app._cardHTML(app.boardTickets('checking')[0], { key: 'checking' });
      assert.match(html, /data-machine="Studio Mac"/);
      assert.match(html, /data-state="waiting"/);
      assert.match(html, /Continue\?/);
      assert.doesNotMatch(html, /Source folder|workstation/);
    }

    Object.assign(server, { available: false, error: 'Authentication failed' });
    h.streams[0].emit('ticket_sources_changed');
    await h.flushWork();
    assert.equal(app.needsAuth, false);
    assert.equal(h.streams[0].closed, false);
    assert.match(app.sourceFailureMessage(server), /Studio Mac is offline.*Authentication failed/);
    assert.equal(app.sourceTicketById(card.id, {}).title, 'Primary');
    assert.equal(remote()._boardStale, true);
    assert.equal(app.ticketCanEdit(remote()), false);
    assert.equal(app.needsLiveInput(remote()), false);
    assert.deepEqual(inputCounts(), [0, 0, 0]);
    assert.equal(app.boardRunningCount(), 0);
    assert.equal(app.scopedBoard.total, 2);
    assert.equal(machine().available, false);
    assert.equal(machine().count, 0);
    if (view === 'phone-home') {
      assert.equal(app.mobileHomeGroups().some(group => group.key === 'input'), false);
      assert.equal(app.mobileHomeGroups().flatMap(group => group.rows).filter(row => app.ticketKey(row) === key).length, 1);
      assert.deepEqual(Array.from(app.mobileHomeTiles(), tile => tile.count), [0, 0, 2, 0]);
      assert.equal(app.mobileIncompleteCount(), '2 matches from available sources');
    } else {
      const html = app._cardHTML(remote(), { key: 'checking' });
      assert.match(html, /Server offline/);
      assert.doesNotMatch(html, /Folder unavailable|pulse-dot|Continue\?|data-since/);
    }

    const before = h.count(BOARD);
    await app.refreshTickets({ retrySources: true });
    assert.equal(h.count(BOARD), before + 1);
    assert.equal(h.boardRequests.at(-1).view, view);
    assert.equal(h.boardRequests.at(-1).retry, true);
    assert.equal(remote()._boardStale, true);
    Object.assign(server, { available: true, error: '' });
    card.title = 'Current';
    h.streams[0].emit('ticket_sources_changed');
    h.streams[0].emit('secondary_ticket_updated', { ticket: card });
    await h.flushWork();
    assert.equal(remote().title, 'Current');
    assert.ok(!remote()._boardStale);
    assert.deepEqual(inputCounts(), [1, 1, 1]);
    delete card.waiting_for_input;
    h.streams[0].emit('secondary_ticket_updated', card);
    await h.flushWork();
    assert.deepEqual(inputCounts(), [0, 0, 0]);
    card.waiting_for_input = true;
    h.streams[0].emit('secondary_ticket_updated', card);
    await h.flushWork();
    assert.deepEqual(inputCounts(), [1, 1, 1]);
    h.tickets.delete(key);
    h.streams[0].emit('secondary_ticket_deleted', { ticket: card });
    await h.flushWork();
    assert.deepEqual(inputCounts(), [0, 0, 0]);
    assert.equal(remote(), undefined);
    assert.equal(app.sourceTicketById(card.id, {}).title, 'Primary');
    const direct = h.requests.filter(url => /^\/api\/(sources|servers)\//.test(url));
    assert.deepEqual([...new Set(direct)], ['/api/servers/server-studio/plugins/catalog']);
  });
}

test('a late first page cannot remove the second page of server cards during a disconnect', async () => {
  let release;
  const h = harness({ read(url, _options, query) {
    if (url !== BOARD || h.count(BOARD) !== 3) return;
    const page = structuredClone(h.queries.board(query));
    return { ok: true, json: () => new Promise(resolve => { release = () => resolve(page); }) };
  } });
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
  h.sources.push(server);
  for (let i = 0; i < 51; i++) {
    const id = 'remote-' + i;
    h.tickets.set(id, { id, source: server.id, title: id, status: 'in_progress', kontora: true });
  }
  await openStartup(h);
  await h.state.showMoreBoardWindow('in_progress');
  const before = ids(h.state.boardTickets('in_progress'));
  assert.equal(before.length, 51);
  const refresh = h.state.refreshTickets();
  await settle();
  server.available = false;
  h.streams[0].emit('ticket_sources_changed');
  release();
  await refresh;
  await h.flushWork();
  assert.deepEqual(ids(h.state.boardTickets('in_progress')), before);
  assert.ok(h.state.boardTickets('in_progress').every(row => row._boardStale));
  assert.equal(h.state.colCount('in_progress'), 0);
});

test('the Running filter finds active server tickets in custom columns but not folder copies', async () => {
  const h = harness();
  const source = 'server-studio';
  h.sources.push({ id: source, kind: 'server', name: 'Studio', available: true });
  const running = { id: 'same', title: 'Active', status: 'checking', kontora: true, execution_active: true };
  for (const id of [source, 'team']) h.tickets.set(`${id}/same`, { ...running, source: id });
  await openStartup(h);
  h.state.searchQuery = 'is:running';
  h.flushBoardWatch();
  await h.flushWork();
  assert.deepEqual(Array.from(h.boardRequests.at(-1).flags), ['running']);
  assert.equal(h.state.boardRunningCount(), 1);
  assert.deepEqual(Array.from(h.state.boardTickets('checking'), row => row.source), [source]);
});

test('New refreshes recovered servers and terminal readiness uses the source-qualified key', async () => {
  const h = harness({ read(url) { if (url === '/api/ticket-sources') return json(h.sources); } });
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: false };
  h.sources.push(server);
  await openStartup(h);
  h.state.currentView = 'new';
  assert.equal(h.state.createMachines().at(-1).offline, true);
  server.available = true;
  h.streams[0].emit('ticket_sources_changed');
  await h.flushWork();
  assert.equal(h.state.createMachines().at(-1).offline, false);
  const keys = [];
  h.state.outputReady = key => keys.push(key);
  h.streams[0].emit('terminal_ready', { id: 'same', source: server.id });
  h.streams[0].emit('terminal_ready', { id: 'same' });
  assert.deepEqual(keys, ['server-studio/same', 'same']);
});

test('a remote epic change refreshes its open or cached panel without adding a card', async () => {
  const source = 'server-studio';
  const base = `/api/servers/${source}`;
  const epic = { source, id: 'kon-1', kind: 'epic', status: 'open', title: 'First brief' };
  const view = { id: 'example/brief', kind: 'ticket_panel', label: 'Brief' };
  const h = harness({ read(url) {
    if (url === CATALOG) return json({ board: 'primary', revision: 'r1', views: [view] });
    if (url === '/api/plugins/view') return json({ components: [{ type: 'text', text: 'Local brief' }] });
    if (url === `${base}/plugins/catalog`) return json({ board: 'studio', revision: 'r1', views: [view],
      protocol: 1, connected: true, operations: ['catalog', 'view', 'events'] });
    if (url === `${base}/plugins/view`) return json({ components: [{ type: 'text', text: epic.title }] });
    if (url === `${base}/tickets/${epic.id}`) return json(epic);
  } });
  h.sources.push({ id: source, kind: 'server', name: 'Studio', available: true });
  await openStartup(h);
  await h.flushWork();
  const select = async ticket => {
    h.state.selectedTicket = { ...ticket };
    await h.state.pluginSync();
    return h.state.pluginMarkup('ticket');
  };
  const invalidate = () => h.streams[0].emit('server_ticket_invalidated', { source, id: epic.id });
  assert.match(await select(epic), /First brief/);
  assert.match(await select(h.tickets.get(epic.id)), /Local brief/);
  const before = h.requests.length;
  epic.title = 'Second brief';
  invalidate();
  await h.flushWork();
  assert.deepEqual(h.requests.slice(before), []);
  assert.match(h.state.pluginMarkup('ticket'), /Local brief/);
  assert.match(await select(epic), /Second brief/);
  epic.title = 'Third brief';
  invalidate();
  await h.flushWork();
  assert.match(h.state.pluginMarkup('ticket'), /Third brief/);
  assert.equal(h.state.selectedTicket.title, 'Third brief');
  assert.equal(h.count(`${base}/plugins/catalog`), 1);
  assert.equal(h.count(`${base}/plugins/view`), 3);
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  assert.equal(h.state.tickets[0].title, 'Primary');
});

test('retry from an offline server detail requests only its source without loading board windows', async () => {
  const h = harness({ read(url) { if (url === '/api/ticket-sources') return json(h.sources); } });
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
  h.sources.push(server);
  await openStartup(h);
  h.state.selectedTicket = { id: 'kon-1', source: server.id, title: 'Cached details', can_edit: true };
  server.available = false;
  h.streams[0].emit('ticket_sources_changed');
  await h.flushWork();
  assert.match(h.state.ticketDetailRefreshError, /Studio is offline/);
  assert.equal(h.state.ticketCanEdit(h.state.selectedTicket), false);
  await h.state.refreshTickets({ retrySources: true });
  assert.deepEqual(h.boardRequests.at(-1), { view: 'desktop', source: server.id, windows: [], retry: true });
  assert.equal(h.state.selectedTicket.title, 'Cached details');
  assert.equal(h.state.tickets[0].title, 'Primary');
});

for (const covered of [true, false]) test(`a source change rereads an open server ticket: board covered=${covered}`, async () => {
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
  const detail = { id: 'same', source: server.id, title: 'Before', status: 'paused' };
  const h = harness({ width: covered ? 1200 : 390, read(url) {
    if (url === '/api/ticket-sources') return json(h.sources);
    if (url === '/api/servers/server-studio/tickets/same') return json(detail);
  } });
  h.sources.push(server);
  h.tickets.set('server-studio/same', { ...detail, status: 'open' });
  await openStartup(h);
  h.state.selectedTicket = { ...detail };
  if (!covered) h.state.mobileLayout = 'duo-split';
  assert.equal(!!h.state.scopedBoardPlan(), !covered);
  await h.flushWork();
  detail.title = 'After';
  const boards = h.boardRequests.length;
  h.streams[0].emit('ticket_sources_changed');
  await h.flushWork();
  assert.equal(h.state.selectedTicket.title, 'After');
  assert.equal(h.boardRequests.length - boards, covered ? 0 : 1);
});

test('an unavailable source keeps stale rows only for the same query', async () => {
  const h = harness();
  await openStartup(h);
  const folder = h.sources[1];
  Object.assign(folder, { available: false, error: 'Folder offline' });
  h.tickets.get('kon-1').title = 'Still current';
  await h.state.refreshTickets({ retrySources: true });
  assert.equal(h.boardRequests.at(-1)?.retry, true);
  assert.equal(h.state.tickets[0]?.title, 'Still current');
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  assert.equal(h.state.secondaryTickets[0]._boardStale, true);
  assert.equal(h.state.scopedBoard.total, 1, 'server totals must exclude stale rows');
  assert.equal(h.state.ticketSourcesFailed(), true);
  assert.equal(h.state.ticketsLoadError, null);

  h.state.searchQuery = 'Secondary';
  h.flushBoardWatch();
  assert.deepEqual(ids(h.state.secondaryTickets), [], 'stale rows must not carry into the new query while it loads');
  await h.flushWork();
  assert.deepEqual(h.boardRequests.map(q => q.text ?? ''), ['', '', 'secondary']);
  assert.equal(h.state.scopedBoard.total, 0);
  assert.deepEqual(ids(h.state.secondaryTickets), []);
  assert.equal(h.state.ticketBoardEmpty(), false, 'an unavailable folder is not an empty board');

  Object.assign(folder, { available: true, error: '' });
  await h.state.refreshTickets();
  assert.equal(h.state.ticketSourcesFailed(), false);
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  assert.ok(!h.state.secondaryTickets[0]._boardStale);
});

test('removing a source drops its rows despite concurrent and late SSE updates', async () => {
  let release;
  const h = harness({ read(url, _options, query) {
    if (url !== BOARD || h.count(BOARD) !== 2) return;
    const response = h.queries.board(query);
    return { ok: true, json: () => new Promise(resolve => { release = () => resolve(response); }) };
  } });
  await openStartup(h);
  assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  h.sources.pop();
  h.streams[0].emit('ticket_sources_changed');
  await h.flushWork();
  assert.equal(typeof release, 'function');
  const update = { ticket: { ...h.tickets.get('sec-1'), status: 'done' } };
  h.streams[0].emit('secondary_ticket_updated', update);
  release();
  await h.flushWork();
  h.streams[0].emit('secondary_ticket_updated', update);
  await h.flushWork();
  assert.deepEqual(ids(h.state.secondaryTickets), []);
  assert.deepEqual(Array.from(h.state.ticketSources, source => source.id), ['primary']);
  assert.equal(h.state.ticketSourcesFailed(), false);
});

test('a folder recovering under a detail clears cached reference misses', async () => {
  const h = harness({ hash: '#/t/kon-detail' });
  const ref = { id: 'sec-1', source: 'team' };
  h.tickets.set('team/sec-1', h.tickets.get('sec-1'));
  h.tickets.delete('sec-1');
  h.sources[1].available = false;
  await openStartup(h);
  h.state.ticketLookupRef(ref);
  await h.flushWork();
  const before = h.count(LOOKUP);
  assert.ok(before > 0);
  assert.equal(h.state.ticketLookupRef(ref), null);
  await h.flushWork();
  assert.equal(h.count(LOOKUP), before, 'the negative result was cached');

  h.sources[1].available = true;
  h.streams[0].emit('ticket_sources_changed');
  h.state.ticketLookupRef(ref);
  await h.flushWork();
  assert.equal(h.state.ticketLookupRef(ref, false)?.title, 'Secondary');
  assert.equal(h.count(BOARD), 0);
});

for (const [view, width, windows] of [
  ['desktop', 1200, ['open', 'in_progress', 'human_review', 'done'].map(column => ({ column, limit: 50 }))],
  ['phone-home', 390, [':input', ':progress', 'open'].map(column => ({ column, limit: 4 }))],
]) {
  test(`${view} startup waits for the stream and sends exactly one bounded board query`, async () => {
    const h = harness({ width });
    h.tickets.set('cancelled', { id: 'cancelled', title: 'Outside the requested windows', status: 'cancelled' });
    const init = h.state.init();
    await settle();
    assert.deepEqual(h.requests, ['/api/config'], 'board read started before the stream subscribed');
    assert.equal(h.streams.length, 1);
    h.streams[0].emit('open');
    await init;
    await h.flushWork();
    assert.deepEqual(h.requests.filter(url => url !== LOOKUP), ['/api/config', ACTIVITY, BOARD, '/api/bots', '/api/assistant/threads', CATALOG, '/api/whats-new?since=']);
    assert.equal(h.boardRequests[0].view, view);
    assert.deepEqual(h.boardRequests[0].windows, windows);
    assert.equal(h.state.loading, false);
    assert.equal(h.state.scopedBoard.total, 3, 'metadata includes rows outside the requested windows');
    assert.deepEqual(ids(h.state.tickets), ['kon-1']);
    assert.deepEqual(ids(h.state.secondaryTickets), ['sec-1']);
  });
}

test('a phone column deep link starts with a grouped query instead of Home', async () => {
  const h = harness({ hash: '#/column/open', width: 390 });
  await openStartup(h);
  await h.flushWork();
  assert.deepEqual(h.requests.filter(url => url !== LOOKUP), ['/api/config', ACTIVITY, BOARD, '/api/bots', '/api/assistant/threads', CATALOG]);
  const [{ view, column, group_by, day, time_zone, windows }] = h.boardRequests;
  assert.deepEqual([view, column, group_by], ['phone-column', 'open', 'day']);
  assert.match(day, /^\d{4}-\d{2}-\d{2}$/);
  assert.equal(time_zone, Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
  assert.deepEqual(windows, [{ column: 'open', group: ':first', limit: 100 }]);
  assert.equal(h.state.mobileColumnKey, 'open');
  assert.deepEqual(ids(h.state.tickets), ['kon-1']);
});

for (const [name, hash, endpoints, verify] of [
  ['Archive', '#/archive', ['/api/archive/query'], h => assert.deepEqual(ids(h.state.archiveRows), ['archived'])],
  ['ticket detail', '#/t/kon-detail', [OVERVIEW, `${DETAIL}/cost`, `${DETAIL}/chain`, `${DETAIL}/changes?view=opening`], h => assert.equal(h.state.selectedTicket?.body, h.detail.body)],
]) {
  test(`${name} startup reads its own data and global activity, not board windows`, async () => {
    const h = harness({ hash });
    await openStartup(h);
    await h.flushWork();
    assert.deepEqual(h.requests, ['/api/config', ACTIVITY, ...endpoints, '/api/bots', '/api/assistant/threads', CATALOG]);
    assert.equal(h.state.scopedBoard, null);
    verify(h);
  });
}

for (const [width, view] of [[1200, OVERVIEW], [390, COMPACT]]) {
  test(`direct ticket at ${width}px uses one exact read and reconstructs the compact body`, async () => {
    const h = harness({ hash: '#/t/kon-detail', width });
    const description = '\n# Title\r\n\r\nBody without a final newline';
    const description_tail = '\r\n## Notes\r\n\r\nA note\r\n\r\n## Later\n';
    delete h.detail.body;
    Object.assign(h.detail, { description, description_tail });
    await openStartup(h);
    await h.flushWork();
    assert.deepEqual(h.requests.filter(url => url.split('?')[0] === DETAIL), [view]);
    assert.equal(h.state.selectedTicket.body, description + description_tail);
    assert.equal(h.state.ticketDocumentReady(), true);
  });
}

test('cold detail initializes activity and coalesces off-page events and deletes without querying any board windows', async () => {
  let release;
  const h = harness({ hash: '#/t/kon-detail', read(url) {
    if (url !== ACTIVITY || h.count(ACTIVITY) !== 2) return;
    const before = boardActivityFixture(h.tickets, h.config);
    return { ok: true, json: () => new Promise(resolve => { release = () => resolve(before); }) };
  } });
  const runner = { id: 'off-page', title: 'Runner', kontora: true, status: 'in_progress', agent: '__proto__', waiting_for_input: true };
  h.config.hostname = 'mac-studio.LOCAL';
  h.tickets.set(runner.id, runner);
  await openStartup(h);
  assert.equal(h.state.runningAgents, 1);
  assert.equal(h.state.globalNeedsInputCount, 1);
  assert.equal(Object.getPrototypeOf(h.state._agentRunning), null);
  assert.equal(h.state.agentRunningCount('__proto__'), 1);
  assert.equal(h.state.agentRunningCount('constructor'), 0);
  assert.equal(h.document.title, 'mac-studio · 1 needs input');
  const waitingIcon = h.favicon.href;
  assert.match(decodeURIComponent(waitingIcon), /<rect .*fill='hsl\(261 85% 79%\)'/);
  assert.match(decodeURIComponent(waitingIcon), /r='4\.25' fill='hsl\(20 80% 50%\)' stroke='rgb\(0 0 0\)' stroke-width='1\.75'/);

  runner.waiting_for_input = false;
  for (const id of ['one', 'two']) {
    const other = { ...runner, id, agent: 'constructor' };
    h.tickets.set(id, other);
    h.streams[0].emit('ticket_updated', other);
  }
  h.streams[0].emit('ticket_updated', runner);
  await h.flushWork();
  assert.equal(h.count(ACTIVITY), 2);
  assert.equal(typeof release, 'function');
  h.tickets.delete(runner.id);
  h.streams[0].emit('ticket_deleted', runner);
  await h.flushWork();
  assert.equal(h.count(ACTIVITY), 2, 'at most one activity read may be in flight');
  release();
  await h.flushWork();
  assert.equal(h.count(ACTIVITY), 3);
  assert.equal(h.state.runningAgents, 2);
  assert.equal(h.state.globalNeedsInputCount, 0);
  assert.equal(h.state.agentRunningCount('constructor'), 2);
  assert.equal(h.state.agentRunningCount('__proto__'), 0);
  assert.equal(h.document.title, 'mac-studio · 2 running');
  assert.match(decodeURIComponent(h.favicon.href), /r='4\.25' fill='hsl\(110 80% 50%\)'/);
  assert.equal(h.count(BOARD), 0);
  assert.equal(h.count(OVERVIEW), 1);
});

test('plugin pages load from a deep link, refresh on state changes and leave no controls after removal', async () => {
  const page = { id: 'example/checks', label: 'Checks', kind: 'page' };
  const command = { id: 'example/refresh', label: 'Refresh checks', scope: 'board' };
  let catalog = { board: 'primary', revision: 'r1', views: [page], commands: [command] };
  let status = 'Pending';
  const h = harness({ hash: '#/plugins/example%2Fchecks', read(url, options) {
    if (url === CATALOG) return json(catalog);
    if (url === '/api/plugins/view') {
      assert.deepEqual(JSON.parse(options.body), { board: 'primary', source: 'primary', view: page.id, revision: catalog.revision });
      return json({ components: [{ type: 'text', text: status }] });
    }
  } });
  await openStartup(h);
  await h.flushWork();
  assert.equal(h.count(BOARD), 0);
  assert.equal(h.state.currentView, 'plugin');
  assert.equal(h.state.routeHash(), '#/plugins/example%2Fchecks');
  assert.match(h.state.pluginMarkup('page'), /Pending/);
  h.state.paletteOpen = true;
  h.state.paletteQuery = 'refresh checks';
  h.state.recomputePalette();
  const row = h.state._paletteRows.find(row => row.pluginID === command.id);
  assert.equal(row.title, command.label);
  await h.state.paletteRun(row);
  assert.equal(h.state.paletteOpen, false);
  status = 'Passed';
  h.streams[0].emit('plugins_updated');
  await h.flushWork();
  assert.match(h.state.pluginMarkup('page'), /Passed/);
  assert.equal(h.state.pluginDialog.status, 'ready');
  catalog = { board: 'primary', revision: 'r2', views: [], commands: [] };
  h.streams[0].emit('plugins_updated');
  await h.flushWork();
  assert.equal(h.state.pluginMarkup('page'), '');
  assert.equal(h.state.pluginMenu().length, 0);
  assert.equal(h.state.pluginCommandOpen, false);
  assert.equal(h.count('/api/plugins/run'), 0);
});

test('config refresh updates the idle tab, and theme changes recolor the favicon', async () => {
  const h = harness();
  Object.assign(h.config, { instance_name: 'default', instance_name_synthetic: true });
  await openStartup(h);
  assert.equal(h.document.title, 'kontora');
  assert.match(decodeURIComponent(h.favicon.href), /<circle cx='8' cy='8' r='7'/);
  assert.doesNotMatch(decodeURIComponent(h.favicon.href), /<rect/);

  Object.assign(h.config, { revision: 2, instance_name: 'build-station.local', instance_name_synthetic: false, instance_color: 'cyan' });
  h.streams[0].emit('config_reloaded', {});
  await h.flushWork();
  assert.equal(h.document.title, 'build-station · kontora');
  assert.match(decodeURIComponent(h.favicon.href), /<rect .*fill='hsl\(202 100% 75%\)'/);

  h.media.change(false);
  assert.equal(h.document.title, 'build-station · kontora');
  assert.match(decodeURIComponent(h.favicon.href), /<rect .*fill='hsl\(202 80% 35%\)'/);
});

function preloaded(options) {
  const h = harness({ ...options, readConfig: config => ({
    ...json(config), headers: new Headers({ 'X-Kontora-Event-Cursor': 'fixture.42' }),
  }) });
  const get = h.document.getElementById;
  h.document.getElementById = id => id === 'startup-config' ? {} : get(id);
  return h;
}

for (const [hash, width, view] of [['#/', 1200, 'desktop'], ['#/', 390, 'phone-home'], ['#/column/open', 390, 'phone-column'], ['#/archive', 1200, null]]) {
  test(`preloaded ${view || 'archive'} starts counters and visible board windows alongside replay`, async () => {
    const h = preloaded({ hash, width });
    const init = h.state.init();
    await settle();
    const early = ['/api/config', view ? BOOTSTRAP : ACTIVITY];
    assert.deepEqual(h.requests, early);
    if (view) assert.equal(h.boardRequests[0].view, view);
    assert.equal(h.state.scopedBoard, null);
    assert.equal(h.state.loading, true);
    h.streams[0].emit('caught_up');
    await init;
    await h.flushWork();
    for (const url of early) assert.equal(h.count(url), 1, url);
    if (view) {
      assert.deepEqual(ids(h.state.tickets), ['kon-1']);
      assert.equal(h.count(BOARD) + h.count(ACTIVITY), 0);
      assert.deepEqual({ ...h.state._statusCounts }, boardActivityFixture(h.tickets, h.config).status_counts);
    } else assert.deepEqual(ids(h.state.archiveRows), ['archived']);
  });
}

for (const change of ['event', 'filter', 'pagehide', '401']) {
  test(`preloaded board handles ${change} before replay finishes`, async () => {
    let early;
    const h = preloaded({ background: true, read(url, options) {
      if (url !== BOOTSTRAP || early) return;
      early = options.signal;
      if (change === '401') return { ok: false, status: 401 };
    } });
    const init = h.state.init();
    await settle();
    h.tickets.get('kon-1').title = 'After subscription';
    if (change === 'event') h.streams[0].emit('ticket_updated', h.tickets.get('kon-1'));
    if (change === 'filter') {
      h.state.searchQuery = 'after';
      h.state.boardFilterWriteURL();
    }
    if (change === 'pagehide') {
      h.dispatch('pagehide', { persisted: true });
      h.dispatch('pageshow', { persisted: true });
      h.streams[1].emit('open');
    } else h.streams[0].emit('caught_up');
    await init;
    await h.flushWork();
    if (change === '401') {
      assert.equal(h.state.needsAuth, true);
      assert.deepEqual(background(h), none);
      assert.equal(h.count(BOARD), 0);
    } else {
      assert.equal(early.aborted, true);
      assert.equal(h.count(BOOTSTRAP), 1);
      assert.equal(h.count(BOARD), 1);
      assert.equal(h.state.tickets[0]?.title, 'After subscription');
    }
  });
}

for (const change of ['ticket', 'counters', '409', 'network']) {
  test(`bootstrap handles ${change} while loading the board`, async () => {
    let release;
    const h = preloaded({ read(url, options, query) {
      if (url === ACTIVITY) return json({ running_agents: 9 });
      if (url !== BOOTSTRAP) return;
      if (change === '409') {
        h.config.revision++;
        h.config.custom_statuses = ['qa'];
        return { status: 409, ok: false };
      }
      if (change === 'network') throw new Error('Offline');
      const board = { ...h.queries.board(query), running_agents: 3 };
      return { ok: true, json: () => new Promise(resolve => { release = () => resolve({ board, config_revision: 1 }); }) };
    } });
    const init = h.state.init();
    await settle();
    h.streams[0].emit('caught_up');
    await settle();
    if (change === 'ticket') {
      h.tickets.get('kon-1').title = 'Newer';
      h.streams[0].emit('ticket_updated', h.tickets.get('kon-1'));
    }
    if (change === 'counters') await h.state.refreshBoardActivity();
    release?.();
    await init;
    await h.flushWork();
    assert.equal(h.state.runningAgents, 9);
    assert.equal(h.count(BOARD), change === 'counters' ? 0 : 1);
    if (change === 'ticket') assert.equal(h.state.tickets[0].title, 'Newer');
    if (change === '409') {
      assert.equal(h.count('/api/config'), 2);
      assert.ok(h.boardRequests.at(-1).windows.some(w => w.column === 'qa'));
    }
  });
}

for (const replacement of ['pagehide', 'reset', 'config_reloaded']) {
  test(`startup waits for the replacement config after ${replacement}`, async () => {
    let release, stale;
    const h = harness({ readConfig(config) {
      if (h.count('/api/config') === 1) {
        if (replacement === 'pagehide') return new Promise(resolve => { stale = resolve; });
        return { ...json(config), headers: new Headers({ 'X-Kontora-Event-Cursor': 'fixture.42' }) };
      }
      return new Promise(resolve => { release = () => resolve(json({ ...config, revision: 2, custom_statuses: ['qa'] })); });
    } });
    const get = h.document.getElementById;
    h.document.getElementById = id => id === 'startup-config' ? {} : get(id);
    const init = h.state.init();
    await settle();
    if (replacement === 'pagehide') {
      h.dispatch('pagehide', { persisted: true });
      h.dispatch('pageshow', { persisted: true });
    } else h.streams[0].emit(replacement);
    h.streams.at(-1).emit(replacement === 'config_reloaded' ? 'caught_up' : 'open');
    await settle();
    assert.equal(h.state.loading, true);
    assert.equal(h.state.scopedBoard, null);
    assert.equal(h.count('/api/config'), 2);
    stale?.({ ok: false, status: 401 });
    release();
    await init;
    await h.flushWork();
    assert.equal(h.state.needsAuth, false);
    assert.equal(h.state.configCache.revision, 2);
    assert.ok(h.boardRequests.at(-1).windows.some(w => w.column === 'qa'));
  });
}

for (const phase of ['headers', 'decode']) {
  test(`direct ticket rejects an obsolete ${phase} after replay`, async () => {
    let release;
    const h = preloaded({ hash: '#/t/kon-detail', read(url) {
      if (url !== OVERVIEW || h.count(url) !== 1) return;
      if (phase === 'headers') return new Promise(resolve => { release = () => resolve({ status: 401 }); });
      const old = { ...h.detail };
      return { ok: true, json: () => new Promise(resolve => { release = () => resolve(old); }) };
    } });
    const init = h.state.init();
    await settle();
    h.streams[0].emit('caught_up');
    await settle();
    h.detail.title = 'New details';
    h.streams[0].emit('ticket_updated', h.detail);
    release();
    await init;
    await h.flushWork();
    assert.equal(h.state.needsAuth, false);
    assert.equal(h.state.selectedTicket.title, 'New details');
    assert.equal(h.count(OVERVIEW), 2);
  });
}

for (const replay of ['clean', 'event', 'reset', 'timeout']) {
  test(`preloaded config starts a direct ticket alongside replay: ${replay}`, async () => {
    const h = preloaded({ hash: '#/t/kon-detail' });
    const init = h.state.init();
    await settle();
    assert.equal(h.streams[0].url, '/api/events?startup=1&after=fixture.42');
    assert.equal(h.count(OVERVIEW), 1);
    h.streams[0].emit('open');
    await settle();
    assert.equal(h.state.selectedTicket, null);
    if (replay !== 'clean') h.detail.title = 'Newer title';
    if (replay === 'event') h.streams[0].emit('ticket_updated', { ...h.detail });
    if (replay === 'reset') {
      h.streams[0].emit('reset');
      assert.equal(h.streams[1].url, '/api/events');
      h.streams[1].emit('open');
    } else if (replay === 'timeout') h.fireTimer(1500);
    else h.streams[0].emit('caught_up');
    await init;
    assert.equal(h.count(OVERVIEW), replay === 'clean' ? 1 : 2);
    assert.equal(h.state.selectedTicket.title, h.detail.title);
  });
}

for (const status of [200, 401]) {
  test(`Archive doesn't wait for board counters and respects a late ${status}`, async () => {
    const gate = gates(ACTIVITY);
    const h = harness({ hash: '#/archive', background: true, wait: gate.wait, read(url) {
      if (url === ACTIVITY && status === 401) return { ok: false, status };
    } });
    const init = openStartup(h);
    await settle();
    assert.equal(gate.pending(ACTIVITY), 1);
    assert.deepEqual(ids(h.state.archiveRows), ['archived']);
    assert.equal(h.state.loading, false);
    assert.deepEqual(background(h), none);
    gate.release(ACTIVITY);
    await init;
    await h.flushWork();
    assert.equal(h.state.needsAuth, status === 401);
    assert.deepEqual(background(h), status === 401 ? none : once);
  });
}

test('a direct ticket waits for subscription and config, then renders while activity is pending', async () => {
  const gate = gates('/api/config', ACTIVITY);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait });
  h.tickets.get('kon-1').status = 'in_progress';
  h.tickets.get('kon-1').kontora = true;
  const init = h.state.init();
  await settle();
  assert.deepEqual(h.requests, ['/api/config']);
  h.streams[0].emit('open');
  await settle();
  assert.deepEqual(h.requests, ['/api/config', ACTIVITY]);
  gate.release('/api/config');
  await settle();
  assert.equal(h.count(OVERVIEW), 1);
  assert.equal(h.state.loading, false);
  assert.equal(h.state.selectedTicket?.body, h.detail.body);
  assert.equal(h.state.runningAgents, 0);
  assert.deepEqual(background(h), none);
  gate.release(ACTIVITY);
  await init;
  await h.flushWork();
  assert.equal(h.state.runningAgents, 1);
  assert.deepEqual(background(h), once);
  assert.equal(h.count(BOARD), 0);
  assert.equal(h.count(OVERVIEW), 1);
});

test('a direct ticket starts its default Activity before background reads without waiting for the transcript', async () => {
  const transcript = `${DETAIL}/activity`;
  const critical = [`${DETAIL}/cost`, `${DETAIL}/chain`, `${DETAIL}/changes`, transcript];
  const gate = gates(DETAIL, ...critical, ...BACKGROUND);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: url => gate.wait(url.split('?')[0]), read(url) {
    if (url.startsWith(`${transcript}?`)) return { ...json({ content: 'Finished' }), headers: new Headers() };
  } });
  Object.assign(h.detail, { history: [{ stage: 'test' }], path: '/repo', branch: 'work' });
  const init = openStartup(h);
  await settle();
  assert.equal(gate.pending(DETAIL), 1);
  const joined = h.state.automationsRefresh({ join: true });
  h.streams[0].emit('automations_updated');
  await settle();
  assert.deepEqual(background(h), none);
  gate.release(DETAIL);
  await init;
  await settle();
  assert.equal(h.state.activeTab, 'activity');
  assert.equal(h.state.activityLoading, true);
  assert.deepEqual(background(h), once);
  const firstBackground = h.requests.findIndex(url => BACKGROUND.includes(url));
  const dispatched = h.requests.slice(0, firstBackground).map(url => url.split('?')[0]);
  for (const path of critical) {
    assert.equal(gate.pending(path), 1, path);
    assert.ok(dispatched.includes(path), path);
  }
  for (const url of [...critical, ...BACKGROUND]) gate.release(url);
  await joined;
  await h.flushWork();
  assert.equal(h.state.activity.content, 'Finished');
  assert.deepEqual(background(h), once);
});

test('changing a direct ticket link to Bots during config lets the route join its first read', async () => {
  const gate = gates('/api/config', BOTS);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait });
  const init = openStartup(h);
  await settle();
  h.location.hash = '#/bots';
  h.dispatch('hashchange', { type: 'hashchange' });
  gate.release('/api/config');
  await settle();
  assert.equal(gate.pending(BOTS), 1);
  assert.equal(h.count(OVERVIEW), 0);
  gate.release(BOTS);
  await init;
  assert.equal(h.state.currentView, 'bots');
  assert.deepEqual(background(h), once);
});

test('a late activity 401 cannot strand a replacement route waiting for held background reads', async () => {
  const gate = gates('/api/config', ACTIVITY);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait, read(url) {
    if (url === ACTIVITY) return { ok: false, status: 401 };
  } });
  const init = openStartup(h);
  await settle();
  h.location.hash = '#/automations';
  gate.release('/api/config');
  await settle();
  gate.release(ACTIVITY);
  await init;
  assert.equal(h.state.needsAuth, true);
  assert.deepEqual(background(h), none);
});

test('opening Automations during a ticket lookup releases the shared read without waiting for the ticket', async () => {
  const gate = gates(OVERVIEW, AUTOMATIONS);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait });
  const init = openStartup(h);
  await settle();
  assert.equal(gate.pending(OVERVIEW), 1);
  const navigation = h.state.gotoView('automations');
  await settle();
  assert.equal(gate.pending(AUTOMATIONS), 1);
  gate.release(AUTOMATIONS);
  await navigation;
  gate.release(OVERVIEW);
  await init;
  assert.equal(h.state.currentView, 'automations');
  assert.equal(h.state.selectedTicket, null);
  assert.deepEqual(background(h), once);
});

test('a stalled archive redirect cannot hold background reads indefinitely', async () => {
  const gate = gates(DETAIL);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait });
  h.detail.status = 'archived';
  // An update during the redirect invalidates the first lookup and forces a fresh read.
  const open = h.state.archiveOpenRow;
  h.state.archiveOpenRow = function (row, ...args) {
    this._touchTicket(row);
    return open.call(this, row, ...args);
  };
  const init = openStartup(h);
  await settle();
  assert.equal(gate.pending(DETAIL), 1);
  assert.deepEqual(background(h), none);
  h.fireTimer(10000);
  await settle();
  assert.deepEqual(background(h), once);
  gate.release(DETAIL);
  await init;
  assert.equal(h.state.currentView, 'archive');
  assert.deepEqual(background(h), once);
});

test('a direct ticket 401 stops the stream before any background reads', async () => {
  const gate = gates(OVERVIEW);
  const h = harness({ hash: '#/t/kon-detail', background: true, wait: gate.wait, read(url) {
    if (url === OVERVIEW) return { ok: false, status: 401 };
  } });
  const init = openStartup(h);
  await settle();
  gate.release(OVERVIEW);
  await init;
  await h.flushWork();
  assert.equal(h.state.needsAuth, true);
  assert.equal(h.streams[0].closed, true);
  assert.deepEqual(background(h), none);
});

test('an activity 401 cancels an in-flight direct ticket and keeps the sign-in dialog open', async () => {
  let reject, complete, signal;
  const h = harness({ hash: '#/t/kon-detail', background: true, read(url, options) {
    if (url === ACTIVITY) return new Promise(resolve => { reject = resolve; });
    if (url === OVERVIEW) {
      signal = options.signal;
      return new Promise(resolve => { complete = resolve; });
    }
  } });
  const init = openStartup(h);
  await settle();
  assert.equal(h.count(OVERVIEW), 1);
  reject({ ok: false, status: 401 });
  await init;
  assert.equal(signal.aborted, true);
  complete(json(h.detail));
  await h.flushWork();
  assert.equal(h.state.needsAuth, true);
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.state.selectedTicket, null);
  assert.equal(h.count(BOARD), 0);
  assert.deepEqual(background(h), none);
});

test('board windows cannot replace the global activity metadata', async () => {
  const h = harness({ read(url, _options, query) {
    if (url === BOARD) return json({ ...h.queries.board(query), running_agents: 99, global_needs_input: 99,
      status_counts: { in_progress: 99, needsInput: 99 }, agent_running: { constructor: 99 } });
  } });
  await openStartup(h);
  await h.flushWork();
  assert.equal(h.state.runningAgents, 0);
  assert.equal(h.state.globalNeedsInputCount, 0);
  assert.equal(h.state.agentRunningCount('constructor'), 0);
  assert.equal(h.document.title, 'kontora');
});

for (const [name, release] of [
  ['a stream that does not open in time', h => h.fireTimer(1500)],
  ['a stream that fails', h => h.streams[0].fail()],
]) {
  test(`${name} does not hold the board, and its next open resynchronizes`, async () => {
    const h = harness();
    const init = h.state.init();
    await settle();
    release(h);
    await init;
    await h.flushWork();
    assert.equal(h.state.loading, false);
    assert.equal(h.count(BOARD), 1);
    if (h.streams[0].closed) h.fireTimer(3000);
    h.streams.at(-1).emit('open');
    await h.flushWork();
    assert.equal(h.count(BOARD), 2, 'the board read before subscription was not refreshed');
  });
}

test('root startup owns settings history and unload listeners and root destruction releases them', async () => {
  const h = harness();
  const init = h.state.init();
  await settle();
  h.streams[0].emit('open');
  await init;

  assert.equal(h.mediaListeners.size, 1);
  h.media.change(false);
  assert.equal(h.root.style.colorScheme, 'light');
  assert.equal(h.state.lightTheme, true);
  assert.equal(h.writes.length, 0);
  assert.equal(h.history.state.unrelated, 'preserved');
  assert.equal(h.location.hash, '#/');
  for (const type of ['beforeunload', 'popstate', 'hashchange']) {
    assert.equal(h.listeners.get(type)?.size, 1, `${type} must have one owner`);
  }
  h.state.setupSettingsLifecycle();
  h.state.setupSettingsHistory();
  for (const type of ['beforeunload', 'popstate', 'hashchange']) {
    assert.equal(h.listeners.get(type)?.size, 1, `${type} setup must be idempotent`);
  }

  const unload = () => {
    const event = { prevented: false, preventDefault() { this.prevented = true; } };
    for (const listener of h.listeners.get('beforeunload')) listener(event);
    return event;
  };
  assert.equal(unload().prevented, false, 'a clean board must not warn');
  h.state.settingsNewStage = 'unfinished-stage';
  assert.equal(unload().prevented, true, 'an unfinished add-row draft must warn');
  h.state.settingsNewStage = '';
  h.state.settingsSaving = true;
  assert.equal(unload().returnValue, '', 'a pending save must request a native warning');
  h.state.settingsSaving = false;
  h.state.settingsDirty = () => true;
  assert.equal(unload().prevented, true, 'dirty settings must warn');

  // Only unrelated subsystem teardowns are doubled; run the real root and
  // settings lifecycle/history disposal, including cancellation of stale work.
  for (const name of ['destroyMobile', 'destroyAgentPicker', 'closeStats', 'automationsDispose',
    'closeTerminal', '_destroyTerminal', '_resetActivity', 'companionDestroy',
    '_stopAssistantPoll', '_stopAssistantTick', '_assistantCloseStream']) h.state[name] = () => {};
  let aborted = false;
  h.state._settingsReadController = { abort() { aborted = true; } };
  const readSeq = h.state._settingsRefreshSeq;
  const revealSeq = h.state._settingsRevealSeq;
  h.state.destroy();
  assert.equal(aborted, true);
  assert.ok(h.state._settingsRefreshSeq > readSeq);
  assert.ok(h.state._settingsRevealSeq > revealSeq);
  assert.equal(h.state._settingsHistory, null);
  for (const type of ['beforeunload', 'popstate', 'hashchange', 'online', 'offline', 'pagehide', 'pageshow', 'visibilitychange']) {
    assert.equal(h.listeners.get(type)?.size, 0, `${type} leaked after destroy`);
  }
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.mediaListeners.size, 0);
  h.media.change(true);
  assert.equal(h.root.style.colorScheme, 'light');
});

test('the bb layout follows the device without saving a theme and opens Browser without the hint', async () => {
  const h = harness({ preference: 'light', dark: true, search: '?ui=bb&q=fix&token=secret', hash: '#/t/kon-1' });
  assert.equal(h.state.uiBB, true);
  h.state.initTheme();
  assert.equal(h.root.dataset.theme, 'dark');
  h.media.change(false);
  assert.equal(h.root.dataset.theme, 'light');
  h.state.applyConfigTheme({ theme: 'dark', revision: 2 });
  assert.equal(h.state.themePreference, 'dark', 'Settings still shows the saved theme');
  assert.equal(h.root.dataset.theme, 'light');
  await h.state.toggleTheme();
  assert.equal(h.writes.length, 0);
  assert.equal(h.state.standaloneURL(), 'http://localhost/?q=fix#/t/kon-1');
  h.state.destroy();
});

test('quick theme cycles the saved mode even when the device already shows that palette', async () => {
  const h = harness({ dark: false });
  assert.equal(h.state.lightTheme, true);
  const saving = h.state.toggleTheme();
  await h.state.toggleTheme();
  await saving;
  assert.equal(h.writes.length, 1, 'only one theme save may be in flight');
  assert.equal(h.state.themePreference, 'light');
  h.media.change(true);
  assert.equal(h.root.dataset.theme, 'light');
  await h.state.toggleTheme();
  assert.equal(h.root.dataset.theme, 'dark');
  await h.state.toggleTheme();
  assert.equal(h.state.themePreference, 'system');
  assert.equal(h.root.dataset.theme, 'dark');
  assert.deepEqual(h.writes.map(request => [request.method, JSON.parse(request.body)]), [
    ['PUT', { theme: 'light' }], ['PUT', { theme: 'dark' }], ['PUT', { theme: 'system' }],
  ]);
  assert.equal(h.count('/api/config/raw'), 0);
});

for (const [name, saveTheme, applied, error] of [
  ['refused', () => ({ status: 409, json: async () => ({ error: 'Config changed' }) }), 'system', /Config changed/],
  ['saved but not applied', () => ({ status: 500, json: async () => ({ error: 'Theme saved, but reload failed', code: 'config_saved_reload_failed' }) }), 'system', /reload failed/],
  ['unclassified server error', () => ({ status: 500, json: async () => ({ error: 'Directory sync failed' }) }), 'system', /Check config.yaml before retrying/],
  ['lost response', (mode, config) => { config.theme = mode; throw new Error('network error'); }, 'light', /Check config.yaml before retrying/],
]) {
  test(`a ${name} theme save reports the error and reads the running mode without retrying`, async () => {
    const h = harness({ saveTheme });
    const select = { value: 'light' };
    await h.state.changeThemePreference(select);
    await settle();
    assert.equal(select.value, 'system', 'selection is controlled by the saved preference');
    assert.equal(h.state.themePreference, applied);
    assert.equal(h.root.style.colorScheme, applied === 'light' ? 'light' : 'dark');
    assert.match(h.state.error, error);
    assert.equal(h.count('/api/config/theme'), 1);
    assert.equal(h.count('/api/config'), 1);
    assert.equal(h.state.themeSaving, false);
  });
}

test('a stalled resolved-config read does not hold the theme controls', async () => {
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  const h = harness({ readConfig: () => pending });
  try {
    const save = h.state.toggleTheme();
    await settle();
    assert.equal(h.state.themeSaving, false);
    assert.equal(h.state.themePreference, 'light');
    await h.state.toggleTheme();
    assert.equal(h.writes.length, 2);
    assert.equal(h.state.themePreference, 'dark');
    await save;
  } finally {
    release({ ok: false, status: 503 });
  }
});

for (const [name, duringSave, expected, nextMode] of [
  ['a pre-commit config read cannot hide a successful theme save', { theme: 'system', revision: 1 }, 'light', 'dark'],
  ['a late theme save response does not replace a newer running theme', { theme: 'dark', revision: 3 }, 'dark', 'system'],
  ['a newer reload can restore the original preference', { theme: 'system', revision: 3 }, 'system', 'light'],
]) {
  test(name, async () => {
    let acknowledge;
    const response = new Promise(resolve => { acknowledge = resolve; });
    let configReadFails = false;
    const h = harness({
      saveTheme: () => response,
      readConfig: config => configReadFails ? { ok: false, status: 503 }
        : { ok: true, json: async () => structuredClone(config) },
    });
    await h.state.refreshConfigCache();
    const save = h.state.toggleTheme();
    Object.assign(h.config, duringSave);
    await h.state.refreshConfigCache();
    assert.equal(h.state.themePreference, duringSave.theme);
    configReadFails = true;
    acknowledge(themeSaved({ theme: 'light', revision: 2 }));
    await save;
    await settle();
    assert.equal(h.state.themePreference, expected);
    assert.equal(h.root.style.colorScheme, expected === 'system' ? 'dark' : expected);
    await h.state.toggleTheme();
    assert.deepEqual(h.writes.map(request => JSON.parse(request.body).theme), ['light', nextMode]);
  });
}

test('a pending Settings save asks the user to wait before changing the theme', async () => {
  const h = harness();
  h.state.settingsSaving = true;
  await h.state.toggleTheme();
  assert.equal(h.state.error, 'Wait for the Settings save to finish.');
  assert.equal(h.writes.length, 0);
});

test('a dirty Settings draft blocks a theme save but does not block an external theme update', async () => {
  const h = harness();
  const init = h.state.init();
  h.streams[0].emit('open');
  await init;
  h.state.settingsNewStage = 'unfinished-stage';
  await h.state.toggleTheme();
  assert.match(h.state.error, /Save or discard your Settings changes/);
  assert.equal(h.writes.length, 0);
  assert.equal(h.state.themePreference, 'system');
  h.config.theme = 'light';
  h.streams[0].emit('config_reloaded');
  await settle();
  assert.equal(h.state.themePreference, 'light');
  assert.equal(h.root.style.colorScheme, 'light');
  assert.equal(h.state.settingsNewStage, 'unfinished-stage');
  assert.equal(h.count('/api/config/raw'), 0);
});

test('an unauthorized daemon stops the stream instead of retrying it', async () => {
  const h = harness({ status: 401 });
  const init = h.state.init();
  await settle();
  h.streams[0].fail();
  await init;
  assert.equal(h.state.needsAuth, true);
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.timerPending(3000), false, 'a reconnect is still scheduled');
  h.state.connectSSE();
  assert.equal(h.streams.length, 1, 'connectSSE opened a stream that can only answer 401');
});

// Holds the named responses until released, counting every request that is held.
function gates(...urls) {
  const held = new Map(urls.map(url => [url, []]));
  return {
    wait: url => held.has(url) ? new Promise(resolve => held.get(url).push(resolve)) : undefined,
    pending: url => held.get(url).length,
    release(url) {
      const waiting = held.get(url).splice(0);
      waiting.forEach(resolve => resolve());
      held.delete(url);
    },
  };
}
const background = h => Object.fromEntries(BACKGROUND.map(url => [url, h.count(url)]));
const once = Object.fromEntries(BACKGROUND.map(url => [url, 1]));
const none = Object.fromEntries(BACKGROUND.map(url => [url, 0]));

test('startup reads the board before background resources, reads each once and does not wait for them', async () => {
  const gate = gates('/api/config', ACTIVITY, BOARD, ...BACKGROUND);
  const h = harness({ background: true, wait: gate.wait });
  const init = openStartup(h);
  await settle();
  assert.deepEqual(h.requests, ['/api/config', ACTIVITY, BOARD]);
  // Early notifications before the first background read are part of that read.
  for (const event of ['companion_updated', 'automations_updated', 'automations_updated', 'assistant_chat_updated', 'config_reloaded']) {
    h.streams[0].emit(event);
  }
  h.setVisibility(false);
  await settle();
  assert.deepEqual(background(h), none);
  for (const url of ['/api/config', ACTIVITY, BOARD]) gate.release(url);
  await init;
  assert.equal(h.state.loading, false);
  assert.deepEqual(ids(h.state.tickets), ['kon-1'], 'the board shows cards while background reads are pending');
  assert.deepEqual(background(h), once);
  for (const url of BACKGROUND) gate.release(url);
  await h.flushWork();
  assert.deepEqual(background(h), once);
  assert.equal(h.state.companionSnapshot?.enabled, true);
  assert.equal(h.state.automationsAvailable, true);
});

for (const [resource, event, url] of [
  ['companion', 'companion_updated', COMPANION],
  ['automations', 'automations_updated', AUTOMATIONS],
  ['bot profiles', 'automations_updated', BOTS],
  ['assistant threads', 'assistant_chat_updated', THREADS],
]) {
  test(`events during the first ${resource} read keep exactly one follow-up read`, async () => {
    const gate = gates(url);
    const h = harness({ background: true, wait: gate.wait });
    await openStartup(h);
    await settle();
    assert.equal(gate.pending(url), 1);
    for (let i = 0; i < 3; i++) h.streams[0].emit(event);
    await settle();
    assert.equal(h.count(url), 1, 'a read in flight must not start another');
    gate.release(url);
    await h.flushWork();
    assert.equal(h.count(url), 2);
    h.streams[0].emit(event);
    await h.flushWork();
    assert.equal(h.count(url), 3, 'after the first read, events refresh as before');
  });
}

for (const [route, hash, width] of [
  ['automations', '#/automations', 1200],
  ['bots', '#/bots', 1200],
  ['phone assistant', '#/assistant', 390],
  ['board', '#/', 1200],
]) {
  test(`a saved chat and the ${route} route share the first background reads`, async () => {
    const gate = gates(...BACKGROUND);
    const h = harness({ background: true, hash, width, wait: gate.wait, stored: {
      'kontora-assistant-thread': companionThreadID, 'kontora-assistant-open': '1',
    }, read(url) {
      if (url === `${THREADS}/${companionThreadID}`) return json({ id: companionThreadID, purpose: 'companion', messages: [] });
      if (url.startsWith(`${THREADS}/${companionThreadID}/`)) return json({ events: [], messages: [] });
    } });
    const init = openStartup(h);
    await settle();
    for (const url of ['/api/assistant', COMPANION, AUTOMATIONS, BOTS, THREADS]) {
      gate.release(url);
      await settle();
    }
    await init;
    await h.flushWork();
    assert.deepEqual(background(h), once);
    assert.equal(h.count(`${THREADS}/${companionThreadID}`), 1, 'the saved chat was not restored');
  });
}

test('returning to Bots during startup rereads a shared bots read that leaving discarded', async () => {
  const gate = gates(BOTS, '/api/assistant');
  const h = harness({ background: true, hash: '#/bots', wait: gate.wait, read(url) {
    if (url === BOTS) return json({ available: true, bots: [{ id: 'helper', name: 'Helper' }] });
  } });
  const init = openStartup(h);
  await settle();
  assert.equal(gate.pending(BOTS), 1);
  h.location.hash = '#/';
  await h.state.applyRoute();
  gate.release(BOTS);
  await init;
  await h.flushWork();
  assert.deepEqual(ids(h.state.botsRows), [], 'the read that leaving discarded must not apply');
  // The held assistant read keeps startup sharing background reads.
  h.location.hash = '#/bots';
  await h.state.applyRoute();
  await settle();
  assert.equal(h.count(BOTS), 2);
  assert.deepEqual(ids(h.state.botsRows), ['helper']);
  assert.equal(h.state.botsAvailable, true);
  gate.release('/api/assistant');
  await h.flushWork();
});

for (const [name, opened] of [
  ['before the first background reads start', 'held'],
  ['while the first background reads run', 'running'],
]) {
  test(`a stream that opens late ${name} resynchronizes the board without extra background reads`, async () => {
    const gate = gates(ACTIVITY, ...BACKGROUND);
    const h = harness({ background: true, wait: gate.wait });
    const init = h.state.init();
    await settle();
    h.fireTimer(1500);
    await settle();
    if (opened === 'held') h.streams[0].emit('open');
    gate.release(ACTIVITY);
    await init;
    await settle();
    if (opened === 'running') h.streams[0].emit('open');
    for (const url of BACKGROUND) gate.release(url);
    await h.flushWork();
    assert.equal(h.count(BOARD), 2, 'the board read before subscription was not refreshed');
    // A read that started before the stream opened may have missed an event.
    const expected = opened === 'held' ? once : { ...once, [COMPANION]: 2, [AUTOMATIONS]: 2, [BOTS]: 2, [THREADS]: 2 };
    assert.deepEqual(background(h), expected);
  });
}

test('a config 401 on a direct ticket link stops startup before the ticket or background reads', async () => {
  const h = harness({ background: true, hash: '#/t/kon-detail', search: '?token=expired', status: 401 });
  await openStartup(h);
  await h.flushWork();
  assert.equal(h.state.needsAuth, true);
  assert.match(h.state.authError, /token was rejected/);
  assert.equal(h.streams[0].closed, true);
  assert.equal(h.count(OVERVIEW), 0);
  assert.equal(h.count(BOARD), 0);
  assert.deepEqual(background(h), none);
});

test('when config fails, a direct ticket link still waits for the activity auth check', async () => {
  let reject;
  const h = harness({ background: true, hash: '#/t/kon-detail', readConfig: () => ({ ok: false, status: 503 }), read(url) {
    if (url === ACTIVITY) return new Promise(resolve => { reject = () => resolve({ ok: false, status: 401 }); });
  } });
  const init = openStartup(h);
  await settle();
  h.streams[0].emit('companion_updated');
  h.streams[0].emit('automations_updated');
  h.streams[0].emit('assistant_chat_updated');
  reject();
  await init;
  await h.flushWork();
  assert.equal(h.state.needsAuth, true);
  assert.equal(h.streams[0].closed, true);
  assert.deepEqual(background(h), none);
  assert.equal(h.count(OVERVIEW), 0);
  assert.equal(h.count(BOARD), 0);
});

for (const [name, when] of [['before the board loads', 'critical'], ['during the first background reads', 'background']]) {
  test(`teardown ${name} stops background reads and their follow-ups`, async () => {
    const gate = gates(BOARD, ...BACKGROUND);
    const h = harness({ background: true, wait: gate.wait });
    const init = openStartup(h);
    await settle();
    if (when === 'critical') h.state.destroy();
    gate.release(BOARD);
    await init;
    await settle();
    if (when === 'background') {
      h.streams[0].emit('companion_updated');
      h.streams[0].emit('automations_updated');
      h.state.destroy();
    }
    for (const url of BACKGROUND) gate.release(url);
    await h.flushWork();
    assert.deepEqual(background(h), when === 'critical' ? none : once);
  });
}
