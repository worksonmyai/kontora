import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import vm from 'node:vm';

// Run the bundled app without a DOM or a network. The transport deliberately
// ignores abort, so a response or JSON decode can still finish after abort.
const bundle = fs.readFileSync(process.env.KONTORA_BUNDLE, 'utf8');
const deferred = () => {
  let resolve, reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
};
const tick = () => new Promise(resolve => setImmediate(resolve));
const row = (id, fields = {}) => ({ id, title: id, status: 'done', ...fields });
const rows = (start, count) => Array.from({ length: count }, (_, i) => row(`arc-${start + i}`));
const payload = (tickets, fields = {}) => ({ tickets, total: tickets.length, shown: tickets.length,
  facets: Object.fromEntries(['project', 'status', 'agent', 'pipeline'].map(key => [key, [...new Set(tickets.map(r => r[key]).filter(Boolean))]])), ...fields });
const response = (tickets, fields) => ({ ok: true, status: 200, json: async () => payload(tickets, fields) });
const ids = state => [...state.archiveVisibleRows()].map(r => r.id);
const query = request => JSON.parse(request.options.body);

function harness({ reactive = false, events = false, pathname = '/' } = {}) {
  const requests = [];
  const listeners = new Map();
  const ctx = {
    console, structuredClone, TextEncoder, AbortController, Date, setTimeout, clearTimeout,
    setInterval() {}, clearInterval() {},
    requestAnimationFrame() { return 1; }, cancelAnimationFrame() {},
    EventSource: class { addEventListener(type, receive) { listeners.set(type, receive); } },
    localStorage: { getItem() { return null; }, setItem() {} },
    window: { innerWidth: 1200, addEventListener() {} },
    document: { documentElement: { style: {} }, getElementById() { return null; } },
    navigator: {}, location: { protocol: 'http:', host: 'localhost', pathname },
    fetch(url, options) {
      const request = { url, options, ...deferred() };
      if (url === '/api/archive/query') {
        const resolve = request.resolve;
        request.resolve = reply => {
          if (!reply.ok) return resolve(reply);
          const { offset } = query(request);
          resolve({ ...reply, json: async () => {
            const result = await reply.json();
            if (result.pages) return result;
            // Return one page per batch to exercise continuations even for small fixtures.
            const { tickets, ...meta } = result;
            return { ...meta, snapshot: `${meta.total}:${meta.shown}`,
              pages: tickets.length ? [{ offset, revision: `page-${offset}`, tickets }] : [],
              next_offset: offset + tickets.length < meta.shown ? offset + tickets.length : 0 };
          } });
        };
      }
      requests.push(request);
      return request.promise;
    },
  };
  vm.createContext(ctx);
  if (reactive) {
    ctx.window.Element = class {};
    ctx.MutationObserver = class { observe() {} };
    ctx.queueMicrotask = () => {};
    ctx.document.createElement = () => ({ style: {} });
    ctx.document.addEventListener = () => {};
    const vendor = path.join(path.dirname(fileURLToPath(import.meta.url)), '../static/vendor/alpinejs@3.17.6/cdn.min.js');
    vm.runInContext(fs.readFileSync(vendor, 'utf8'), ctx);
  }
  vm.runInContext(bundle, ctx);
  const raw = ctx.kontora();
  const state = reactive ? ctx.window.Alpine.reactive(raw) : raw;
  state.currentView = 'archive';
  const applied = [];
  const update = state.applyTicketUpdate.bind(state);
  state.applyTicketUpdate = ticket => {
    applied.push(ticket);
    if (events) update(ticket);
  };
  state.recomputeBoard = () => {};
  state.scheduleBoardActivityRefresh = () => {};
  state.showToast = () => {};
  state.writeHash = () => {};
  if (events) state.connectSSE();
  return { state, requests, applied, emit(type, payload) {
    assert.ok(listeners.has(type), `listens for ${type}`);
    listeners.get(type)({ data: JSON.stringify(payload) });
  } };
}

function pageRun(invocation) {
  const path = 'page.html', sha256 = 'a'.repeat(64);
  return { stage: 'report', workflow_execution_id: 'workflow', node_visit_id: invocation, invocation_id: invocation,
    run_outcome: 'complete', exit_code: 0,
    outputs: { documents: [{ title: 'Report', kind: 'kontora-page-v1', path, sha256 }] },
    captures: [{ id: 'documents-0', output: 'documents', index: 0, path, sha256 }] };
}

function artifactHarness(options) {
  const h = harness(options), { state } = h;
  state.$refs = {};
  state.fetchTicketCost = state.fetchActivity = () => {};
  state.selectedTicket = row('saved', { status: 'archived', history: [pageRun('first')] });
  state._archiveDetailId = 'saved';
  h.first = state.artifactGroups()[0].revisions[0];
  return h;
}

test('opening an archive row retires a retained board capture even before the archive tab changes', async () => {
  const { state, requests, first } = artifactHarness();
  state._archiveDetailId = null;
  state.currentView = 'board';
  state.selectedTicket.status = 'done';
  state.activeTab = 'artifacts';
  const reading = state.openArtifact(first);
  state.currentView = 'archive';
  const opening = state.archiveOpenRow(row('other'));
  assert.equal(requests[0].options.signal.aborted, true);
  assert.equal(state.artifactSelection, null);
  requests[1].resolve({ ok: true, json: async () => row('other', { status: 'archived', history: [pageRun('second')] }) });
  await opening;
  state.archiveSelectTab('artifacts');
  requests[0].resolve({ ok: true, text: async () => 'old board source' });
  await reading;
  assert.equal(state.artifactSourceText(first.key), null);
  assert.equal(state.artifactStatus, '');
  assert.equal(state.artifactSelection, null);
});

test('archive SSE reconnect refreshes revisions without unmounting or replacing the focused capture', async () => {
  const { state, requests, first, emit } = artifactHarness({ events: true });
  state.companionRefresh = state.automationsRefresh = state.botsRefreshActivity = state.resyncTickets = () => {};
  const reading = state.openArtifact(first);
  requests[0].resolve({ ok: true, text: async () => 'original' });
  await reading;
  state.artifactFocused = true;
  emit('open');
  assert.equal(state.archiveDetailLoading, false);
  assert.equal(state.archiveTab, 'artifacts');
  requests[1].resolve(response([row('saved')]));
  assert.equal(requests[2].url, '/api/tickets/saved');
  requests[2].resolve({ ok: true, json: async () => ({ ...state.selectedTicket, history: [pageRun('first'), pageRun('second')] }) });
  await tick();
  assert.equal(state.artifactRevisions()[0].invocation, 'second');
  assert.equal(state.artifactSelection.key, first.key);
  assert.equal(state.artifactFocused, true);
  assert.equal(state.artifactSourceText(first.key), 'original');
  assert.equal(requests.filter(r => r.url.includes('/files/')).length, 1);
  const missing = state.archiveReconnectDetail();
  requests.at(-1).resolve({ ok: false, status: 404 });
  await missing;
  assert.equal(state.archiveDetailOpen(), false);
  assert.equal(state.artifactSelection, null);
});

test('bb embed shows literal source without framing the same-origin-only viewer', async () => {
  const { state, requests, first } = artifactHarness({ pathname: '/embed/bb' });
  assert.doesNotMatch(state.artifactPanelMarkup, /iframe|x-html/);
  assert.match(state.artifactPanelMarkup, /<pre [^>]*x-text="artifactSourceText\(key\)"/);
  assert.match(harness().state.artifactPanelMarkup, /iframe .*src="\/api\/artifact-viewer"/);
  const source = '</pre><img src="/private"><script>location="/escaped"</script>';
  const opening = state.openArtifact(first);
  requests[0].resolve({ ok: true, text: async () => source });
  await opening;
  assert.equal(state.artifactSourceText(first.key), source);
  assert.equal(state.artifactSourceText('stale'), null);
  state.selectedTicket = { ...state.selectedTicket, source: 'peer' };
  assert.equal(state.artifactSourceText(first.key), null);
  assert.equal(state.archiveDetailOpen(), false);
});

function reopen(state) {
  state.closeArchive();
  state.currentView = 'board';
  state.currentView = 'archive';
  return state.openArchive();
}

for (const reactive of [false, true]) {
  test(`archive parses search, sends pills and date cutoff, and resets stale pages (reactive=${reactive})`, async t => {
    t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
    const { state, requests } = harness({ reactive });
    state.now = Date.UTC(2026, 6, 1, 12);
    state.archiveStatus = 'done';
    state.archiveRange = '7d';
    const first = state.openArchive();
    state.archiveQuery = 'obsolete';
    state.archiveQuery = 'Refresh project:="Core API" branch:wip/"old fix" HTTP';
    state.archiveResetWindow(); // Input also calls this; it must not skip the debounce.
    state.archiveLoad(); // Neither may a background refresh.
    assert.equal(requests.length, 1);
    assert.equal(requests[0].options.signal.aborted, true);
    t.mock.timers.tick(150);
    const latest = requests[1];
    assert.equal(latest.url, '/api/archive/query');
    assert.equal(latest.options.method, 'POST');
    assert.equal(latest.options.headers['Content-Type'], 'application/json');
    assert.deepEqual(query(latest), {
      text: 'refresh http', tokens: [
        { key: 'project', value: 'Core API', exact: true },
        { key: 'branch', value: 'wip/old fix', exact: false },
      ],
      status: 'done', project: '', pipeline: 'all', agent: 'all', cutoff_ms: Date.UTC(2026, 5, 24, 12),
      sort_key: 'archived', sort_dir: 'desc', offset: 0, limit: 100, pages: 1,
    });
    assert.deepEqual([...state.archiveView().tokens].map(t => t.term), ['project:="Core API"', 'branch:wip/"old fix"']);
    requests[0].resolve({ ok: false, status: 401 });
    await first;
    assert.equal(state.needsAuth, false);
    assert.equal(state.archiveLoading, true);
    latest.resolve(response([row('current')]));
    await tick();
    assert.equal(state.archiveLoading, false);
    assert.deepEqual(ids(state), ['current']);
    state.archiveQuery = ''; // Desktop Escape only assigns the model.
    assert.equal(query(requests[2]).text, '');
    requests[2].resolve(response([]));
    await tick();
  });
}

test('Archive sends an isolated paste immediately and backs off after a slow reply', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const { state, requests } = harness({ reactive: true });
  const opening = state.openArchive();
  requests[0].resolve(response([row('original')]));
  await opening;
  state.archiveQuery = 'kon-123';
  state.archiveResetWindow();
  assert.equal(query(requests[1]).text, 'kon-123');
  assert.equal(query(requests[1]).revisions, undefined);
  t.mock.timers.tick(250);
  requests[1].resolve(response([]));
  await tick();
  state.archiveQuery = 'kon-1234';
  t.mock.timers.tick(120);
  assert.equal(requests.length, 2);
  state.archiveQuery = 'kon-12345';
  t.mock.timers.tick(149);
  assert.equal(requests.length, 2);
  t.mock.timers.tick(1);
  assert.equal(query(requests[2]).text, 'kon-12345');
  requests[2].resolve(response([]));
  await tick();
  t.mock.timers.tick(250);
  state.archiveQuery = 'new paste';
  assert.equal(query(requests[3]).text, 'new paste');
  requests[3].resolve(response([]));
  await tick();
});

test('Archive coalesces fast edits and cancels the timer on clear or navigation', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const { state, requests } = harness();
  for (const text of ['f', 'fi', 'fix', 'fixe', 'fixed']) {
    state.archiveQuery = text;
    t.mock.timers.tick(15);
  }
  assert.equal(requests.length, 0);
  t.mock.timers.tick(65);
  assert.equal(query(requests[0]).text, 'fixed');
  requests[0].resolve(response([]));
  await tick();
  state.archiveQuery = 'fix';
  state.archiveQuery = '';
  assert.equal(query(requests[1]).text, '');
  requests[1].resolve(response([]));
  await tick();
  state.archiveQuery = 'x';
  state.closeArchive();
  t.mock.timers.tick(500);
  assert.equal(requests.length, 2);
});

test('Show more fetches the next slice; counts and facets describe the whole query', async () => {
  const { state, requests } = harness();
  const first = state.openArchive();
  const facets = { status: ['done', 'superseded'], project: ['Far project'], pipeline: [], agent: [] };
  const meta = { total: 250, shown: 125, facets };
  requests[0].resolve(response(rows(0, 100), meta));
  await first;
  assert.equal(state.archiveListCount(), '125 of 250 tickets');
  assert.equal(state.archiveHiddenCount(), 25);
  assert.deepEqual([...state.archiveOptions('project')], ['', 'Far project']);
  assert.deepEqual([...state.archiveOptions('status')], ['all', 'done', 'superseded']);
  const more = state.archiveShowMore();
  state.archiveShowMore();
  assert.equal(requests.length, 2);
  assert.equal(query(requests[1]).offset, 100);
  requests[1].resolve(response(rows(100, 25), meta));
  await more;
  assert.equal(state.archiveVisibleRows().length, 125);
  assert.equal(state.archiveHiddenCount(), 0);
  assert.equal(state.archiveListCount(), '125 of 250 tickets');

  const refreshing = state.archiveLoad();
  requests[2].resolve(response(rows(0, 100), meta));
  await tick();
  assert.equal(query(requests[3]).offset, 100, 'refresh keeps the expanded window');
  requests[3].resolve(response(rows(100, 25), meta));
  await refreshing;
  assert.equal(state.archiveVisibleRows().length, 125);

  state.archiveSort('wall');
  assert.equal(query(requests[4]).offset, 0);
  assert.equal(query(requests[4]).sort_key, 'wall');
  assert.equal(query(requests[4]).sort_dir, 'desc');
  requests[4].resolve(response(rows(0, 100), meta));
  await tick();
  assert.equal(state.archiveVisibleRows().length, 100, 'sort starts the window over');
});

test('batch refresh reuses unchanged objects and applies same-count replacements', async () => {
  const { state, requests } = harness({ reactive: true });
  const meta = { total: 102, shown: 102, facets: { project: [] } };
  const first = state.openArchive();
  requests[0].resolve(response(rows(0, 100), meta));
  await first;
  const more = state.archiveShowMore();
  assert.equal(query(requests[1]).snapshot, '102:102');
  requests[1].resolve(response(rows(100, 2), meta));
  await more;
  const initial = state.archiveRows;
  const pages = [0, 100].map(offset => ({ offset, revision: `page-${offset}`, unchanged: true }));
  const refresh = state.archiveLoad();
  assert.deepEqual(query(requests[2]).revisions, ['page-0', 'page-100']);
  assert.equal(query(requests[2]).snapshot, undefined);
  requests[2].resolve(response([], { ...meta, pages, snapshot: 'first', next_offset: 0 }));
  await refresh;
  assert.equal(state.archiveRows, initial);
  const changed = state.archiveLoad();
  requests[3].resolve(response([], { ...meta, pages: [pages[0],
    { offset: 100, revision: 'new', tickets: [row('arc-100'), row('new')] }], snapshot: 'second', next_offset: 0 }));
  await changed;
  assert.equal(state.archiveRows[0], initial[0]);
  assert.equal(state.archiveRows[100], initial[100]);
  assert.equal(state.archiveRows.at(-1).id, 'new');
  assert.equal(requests.length, 4);
});

test('a stale continuation starts over once and rejects a missing unchanged page', async () => {
  const { state, requests } = harness();
  const first = state.openArchive();
  requests[0].resolve(response(rows(0, 100), { total: 120, shown: 120 }));
  await first;
  const more = state.archiveShowMore();
  requests[1].resolve({ ok: false, status: 409, json: async () => ({ error: 'snapshot changed' }) });
  await more;
  assert.equal(query(requests[2]).offset, 0);
  assert.equal(query(requests[2]).pages, 2);
  assert.equal(query(requests[2]).snapshot, undefined);
  assert.equal(query(requests[2]).revisions, undefined);
  requests[2].resolve(response([], { total: 120, shown: 120, pages: [{ offset: 0, revision: 'missing', unchanged: true }],
    snapshot: 'new', next_offset: 100 }));
  await tick();
  assert.match(state.archiveError, /Archive changed/);
  assert.equal(requests.length, 3);
  assert.deepEqual(ids(state), rows(0, 100).map(row => row.id));
});

test('a changed count rebuilds the prefix instead of mixing pages', async () => {
  const { state, requests } = harness();
  const first = state.openArchive();
  requests[0].resolve(response(rows(0, 100), { total: 101, shown: 101 }));
  await first;
  const more = state.archiveShowMore();
  requests[1].resolve(response(rows(101, 2), { total: 102, shown: 102 }));
  await more;
  assert.equal(query(requests[2]).offset, 0);
  requests[2].resolve(response([row('new'), ...rows(0, 99)], { total: 102, shown: 102 }));
  await tick();
  requests[3].resolve(response(rows(99, 2), { total: 102, shown: 102 }));
  await tick();
  assert.deepEqual(ids(state), ['new', ...rows(0, 101).map(r => r.id)]);
});

for (const fail of [false, true]) {
  test(`closing aborts a pending JSON decode without delaying reopen (failure=${fail})`, async () => {
    const { state, requests } = harness({ reactive: true });
    const decoding = deferred();
    const first = state.openArchive();
    requests[0].resolve({ ok: true, json: () => decoding.promise });
    await tick();
    const second = reopen(state);
    assert.equal(requests.length, 2);
    assert.equal(requests[0].options.signal.aborted, true);
    if (fail) decoding.reject(new Error('old error'));
    else decoding.resolve(payload([row('obsolete')]));
    await first;
    assert.deepEqual(ids(state), []);
    assert.equal(state.archiveError, null);
    assert.equal(state.archiveLoading, true);
    requests[1].resolve(response([row('current')]));
    await second;
    assert.deepEqual(ids(state), ['current']);
    assert.equal(state.archiveLoading, false);
  });
}

test('a pill change overtakes a pending append, even if its JSON was already decoding', async () => {
  const { state, requests } = harness();
  const first = state.openArchive();
  requests[0].resolve(response(rows(0, 100), { total: 120, shown: 120 }));
  await first;
  const more = state.archiveShowMore();
  const decoding = deferred();
  requests[1].resolve({ ok: true, json: () => decoding.promise });
  await tick();
  state.archiveSetFilter('status', 'cancelled');
  assert.equal(requests[1].options.signal.aborted, true);
  assert.equal(query(requests[2]).offset, 0);
  assert.equal(query(requests[2]).status, 'cancelled');
  requests[2].resolve(response([row('correct', { status: 'cancelled' })], { total: 120 }));
  await tick();
  decoding.resolve(payload(rows(100, 20), { total: 120, shown: 120 }));
  await more;
  assert.deepEqual(ids(state), ['correct']);
});

test('SSE patch and delete win over an in-flight page and coalesce a trailing refresh', async () => {
  const { state, requests } = harness({ reactive: true });
  const initial = state.openArchive();
  requests[0].resolve(response([row('patch'), row('deleted')]));
  await initial;
  const first = state.archiveLoad();
  const decoding = deferred();
  requests[1].resolve({ ok: true, json: () => decoding.promise });
  await tick();
  state.archivePatchRow({ id: 'patch', title: 'Updated', archived_from: 'cancelled' });
  state.archiveDropRow('deleted');
  for (let i = 0; i < 10; i++) state.archivePatchRow({ id: `unknown-${i}` });
  assert.equal(requests.length, 2);
  assert.deepEqual(ids(state), ['patch']);
  assert.equal(state.archiveRows[0].title, 'Updated');
  decoding.resolve(payload([row('patch'), row('deleted')]));
  await first;
  assert.equal(requests.length, 3);
  assert.deepEqual(ids(state), ['patch']);
  requests[2].resolve(response([row('patch', { title: 'Updated' }), row('new')]));
  await tick();
  assert.deepEqual(ids(state), ['patch', 'new']);
  assert.equal(state.archiveLoading, false);
});

test('unrelated off-page primary updates do not restart the first page or Show more', async () => {
  const { state, requests, emit } = harness({ reactive: true, events: true });
  state.boardScoped = true;
  const first = state.openArchive();
  const meta = { total: 102, shown: 102 };
  const decoding = deferred();
  requests[0].resolve({ ok: true, json: () => decoding.promise });
  await tick();
  for (let i = 0; i < 10; i++) emit('ticket_updated', { id: `live-${i}`, status: 'done' });
  assert.deepEqual([...state.tickets], [], 'updates are outside the scoped board');
  decoding.resolve(payload(rows(0, 100), meta));
  await first;
  assert.equal(requests.length, 1);
  assert.deepEqual(ids(state), rows(0, 100).map(row => row.id));

  const more = state.archiveShowMore();
  assert.equal(query(requests[1]).offset, 100);
  for (let i = 0; i < 10; i++) emit('ticket_updated', { id: `live-${i}`, status: 'open' });
  emit('ticket_deleted', { id: 'ordinary-deletion', status: 'done' });
  requests[1].resolve(response(rows(100, 2), meta));
  await more;
  assert.equal(requests.length, 2);
  assert.deepEqual(ids(state), rows(0, 102).map(row => row.id));
});

test('uncertain refreshes publish completed reads and coalesce; Show more extends a background read', async () => {
  const { state, requests } = harness({ reactive: true });
  const meta = { total: 120, shown: 120 };
  const first = state.openArchive();
  for (let i = 0; i < 10; i++) state.archiveLoad();
  requests[0].resolve(response(rows(0, 100), meta));
  await first;
  assert.equal(requests.length, 2, 'one trailing refresh');
  assert.equal(state.archiveVisibleRows().length, 100, 'the completed page is visible');
  state.archiveShowMore();
  state.archiveShowMore();
  assert.equal(state.archiveWindow, 200);
  requests[1].resolve(response(rows(0, 100), meta));
  await tick();
  assert.equal(query(requests[2]).offset, 100);
  for (let i = 0; i < 10; i++) state.archiveLoad();
  requests[2].resolve(response(rows(100, 20), meta));
  await tick();
  assert.deepEqual(ids(state), rows(0, 120).map(row => row.id), 'pagination completes before the next refresh');
  assert.equal(requests.length, 4);
  assert.equal(query(requests[3]).offset, 0);
  requests[3].resolve(response(rows(0, 100), meta));
  await tick();
  assert.equal(query(requests[4]).offset, 100, 'trailing refresh preserves the expanded window');
  requests[4].resolve(response(rows(100, 20), meta));
  await tick();
  assert.equal(requests.length, 5);
  assert.equal(state.archiveLoading, false);
});

for (const event of ['ticket_restored', 'ticket_deleted']) {
  test(`${event} for an off-page archived ticket rebuilds Show more with unchanged counts`, async () => {
    const { state, requests, emit } = harness({ events: true });
    const meta = { total: 102, shown: 102 };
    const first = state.openArchive();
    requests[0].resolve(response(rows(0, 100), meta));
    await first;
    const more = state.archiveShowMore();
    const decoding = deferred();
    requests[1].resolve({ ok: true, json: () => decoding.promise });
    await tick();
    emit(event, event === 'ticket_deleted' ? { id: 'arc-100', status: 'archived' } : { id: 'arc-100' });
    if (event === 'ticket_restored') emit('ticket_updated', { id: 'arc-100', status: 'done' });
    decoding.resolve(payload(rows(100, 2), meta));
    await more;
    assert.equal(query(requests[2]).offset, 0);
    assert.equal(ids(state).includes('arc-100'), false);
    requests[2].resolve(response([row('new'), ...rows(0, 99)], meta));
    await tick();
    assert.equal(query(requests[3]).offset, 100);
    requests[3].resolve(response([row('arc-99'), row('arc-101')], meta));
    await tick();
    assert.deepEqual(ids(state), ['new', ...rows(0, 100).map(row => row.id), 'arc-101']);
  });
}

test('failed refresh after an Archive removal leaves the old prefix non-appendable', async () => {
  const { state, requests, emit } = harness({ events: true });
  const meta = { total: 102, shown: 102 };
  const first = state.openArchive();
  requests[0].resolve(response(rows(0, 100), meta));
  await first;
  emit('ticket_deleted', { id: 'arc-80', status: 'archived' });
  requests[1].reject(new Error('offline'));
  await tick();
  assert.equal(state.archiveError, 'offline');
  const more = state.archiveShowMore();
  assert.equal(query(requests[2]).offset, 0);
  requests[2].resolve(response([row('new'), ...rows(0, 100).filter(row => row.id !== 'arc-80')], meta));
  await tick();
  assert.equal(query(requests[3]).offset, 100);
  requests[3].resolve(response(rows(100, 2), meta));
  await more;
  assert.deepEqual(ids(state), ['new', ...rows(0, 102).map(row => row.id).filter(id => id !== 'arc-80')]);
});

test('both Archive layouts guard the empty state and offer Retry on error', () => {
  const html = fs.readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
  assert.equal((html.match(/x-show="archiveEmpty\(\)"/g) || []).length, 2);
  assert.equal((html.match(/@click="archiveLoad\(\)"[^>]*>Retry<\/button>/g) || []).length, 2);
});

test('Archive empty requires a successful response for the active filter, not an error', async () => {
  const { state, requests } = harness();
  assert.equal(state.archiveEmpty(), false);
  const first = state.openArchive();
  requests[0].resolve(response([]));
  await first;
  assert.equal(state.archiveEmpty(), true);
  state.archiveSetFilter('status', 'done');
  assert.equal(state.archiveEmpty(), false);
  state.archiveLoad(); // A pending refresh does not swallow this filter's error.
  requests[1].reject(new Error('offline'));
  await tick();
  assert.equal(requests.length, 2);
  assert.equal(state.archiveError, 'offline');
  assert.equal(state.archiveLoading, false);
  assert.equal(state.archiveEmpty(), false);
  const retry = state.archiveLoad();
  assert.equal(query(requests[2]).status, 'done');
  requests[2].resolve(response([]));
  await retry;
  assert.equal(state.archiveError, null);
  assert.equal(state.archiveEmpty(), true);
  const auth = state.archiveLoad();
  requests[3].resolve({ ok: false, status: 401 });
  await auth;
  assert.equal(state.needsAuth, true);
  assert.equal(state.archiveError, null);
  assert.equal(state.archiveLoading, false);
  assert.equal(state.archiveEmpty(), false);
});

test('refresh and Show more never duplicate a pending restore; refusal rolls back once', async () => {
  const { state, requests } = harness();
  const loading = state.openArchive();
  const initialRows = [row('restore'), ...rows(1, 99)];
  const meta = { total: 101, shown: 101 };
  requests[0].resolve(response(initialRows, meta));
  await loading;
  const more = state.archiveShowMore();
  const restoring = state.archiveRestore('restore');
  await state.archiveRestore('restore');
  assert.equal(requests.length, 3);
  assert.equal(requests[2].url, '/api/tickets/restore/restore');
  requests[1].resolve(response([row('other')], meta));
  await more;
  assert.equal(ids(state).includes('restore'), false);
  assert.equal(state.archiveView().shown, 100);
  requests[2].resolve({ ok: false, status: 409, json: async () => ({ error: 'refused' }) });
  await restoring;
  assert.equal(ids(state).filter(id => id === 'restore').length, 1);
  assert.equal(state.error, 'refused');
  assert.equal(state._archiveRestores.size, 0);
  requests[3].resolve(response(initialRows, meta));
  await tick();
  requests[4].resolve(response([row('other')], meta));
  await tick();
  assert.equal(ids(state).filter(id => id === 'restore').length, 1);
});

test('a refused restore uses the updated position and label after a refresh', async () => {
  const { state, requests } = harness();
  const first = state.openArchive();
  requests[0].resolve(response([row('restore'), row('other')]));
  await first;
  const restoring = state.archiveRestore('restore');
  const refreshing = state.archiveLoad();
  requests[2].resolve(response([row('other'), row('restore', { title: 'Current title' })]));
  await refreshing;
  assert.deepEqual(ids(state), ['other']);
  requests[1].reject(new Error('refused'));
  await restoring;
  assert.deepEqual(ids(state), ['other', 'restore']);
  assert.equal(state.archiveRows[1].title, 'Current title');
  requests[3].resolve(response([row('other'), row('restore', { title: 'Current title' })]));
  await tick();
});

test('a read started during a refused restore cannot hide the rolled-back row again', async () => {
  const { state, requests } = harness();
  const loading = state.openArchive();
  requests[0].resolve(response([row('restore')]));
  await loading;
  const restoring = state.archiveRestore('restore');
  const refreshing = state.archiveLoad();
  requests[1].reject(new Error('refused'));
  await restoring;
  assert.deepEqual(ids(state), ['restore']);
  requests[2].resolve(response([row('restore')]));
  await refreshing;
  assert.deepEqual(ids(state), ['restore']);
  requests[3].resolve(response([row('restore')]));
  await tick();
  assert.deepEqual(ids(state), ['restore']);
});

test('Archive removes only the duplicate opening title from the description', () => {
  const { state } = harness();
  const title = '[Web] Fix the picker';
  const cases = [
    ['\n# [Web] Fix the picker ##\n\nDescription', 'Description'],
    ['Fix the picker\r\n===\r\n\r\nDescription', 'Description'],
    ['# Troubleshooting\n\n# Fix the picker', '# Troubleshooting\n\n# Fix the picker'],
    ['```md\n# Fix the picker\n```', '```md\n# Fix the picker\n```'],
    ['    # Fix the picker', '    # Fix the picker'],
    ['## Fix the picker', '## Fix the picker'],
  ];
  for (const [description, expected] of cases) {
    state.selectedTicket = { title, description, status: 'archived', can_edit: true };
    assert.equal(state.archiveDescription(), expected);
    assert.equal(state.ticketCanEdit(state.selectedTicket), false);
    assert.equal(state.selectedTicket.description, description);
  }
});

test('Restore works from an archived detail link outside the loaded page', async () => {
  const { state, requests, applied } = harness();
  const loading = state.openArchive();
  requests[0].resolve(response(rows(0, 100), { total: 101, shown: 101 }));
  await loading;
  state._archiveDetailId = 'older';
  state.selectedTicket = { id: 'older', source: 'primary', status: 'archived' };
  const restoring = state.archiveRestore('older');
  assert.equal(requests[1].url, '/api/tickets/older/restore');
  assert.equal(state.archiveDetailOpen(), false);
  requests[1].resolve({ ok: true, json: async () => ({ id: 'older', status: 'done' }) });
  await restoring;
  assert.equal(applied[0].id, 'older');
  requests[2].resolve(response(rows(0, 100)));
  await tick();
  assert.equal(state.archiveHiddenCount(), 0);
});

test('a deletion supersedes the rollback of an optimistic restore', async () => {
  const { state, requests } = harness();
  const loading = state.openArchive();
  requests[0].resolve(response([row('deleted')]));
  await loading;
  const restoring = state.archiveRestore('deleted');
  state.archiveDropRow('deleted');
  requests[1].reject(new Error('late refusal'));
  await restoring;
  assert.deepEqual(ids(state), []);
  requests[2].resolve(response([row('deleted')]));
  await tick();
  assert.deepEqual(ids(state), []);
  requests[3].resolve(response([]));
  await tick();
  assert.deepEqual(ids(state), []);
});

for (const fail of [false, true]) {
  test(`a stale restore refreshes the reopened Archive without applying its old reply (failure=${fail})`, async () => {
    const { state, requests, applied } = harness();
    const loading = state.openArchive();
    requests[0].resolve(response([row('restore', { title: 'Captured row' })]));
    await loading;
    const restoring = state.archiveRestore('restore');
    const reopened = reopen(state);
    const decoding = deferred();
    requests[2].resolve({ ok: true, json: () => decoding.promise });
    await tick();
    if (fail) requests[1].reject(new Error('old refusal'));
    else requests[1].resolve({ ok: true, json: async () => ({ id: 'restore', status: 'done' }) });
    await restoring;
    assert.equal(requests.length, 3, 'restore settlement coalesces behind the reopened list');
    decoding.resolve(payload([row('restore', { title: 'Stale snapshot' })]));
    await reopened;
    assert.deepEqual(ids(state), []);
    assert.equal(applied.length, 0);
    requests[3].resolve(response(fail ? [row('restore', { title: 'Current server row' })] : []));
    await tick();
    assert.deepEqual(ids(state), fail ? ['restore'] : []);
    if (fail) assert.equal(state.archiveRows[0].title, 'Current server row');
  });
}

test('a pending restore retains a selected project that falls back to the same basename', async () => {
  const { state, requests } = harness({ reactive: true });
  const path = '/repo/service';
  const original = row('restore', { path, project: 'service' });
  state.configCache = { projects: [{ name: 'service', path }] };
  state.archiveProject = 'service';
  const loading = state.openArchive();
  requests[0].resolve(response([original]));
  await loading;
  const restoring = state.archiveRestore('restore');
  state.configCache = { projects: [] };
  const reloading = state.archiveLoad();
  requests[2].resolve(response([]));
  await reloading;
  assert.deepEqual(ids(state), []);
  assert.equal(state.archiveProject, 'service');
  assert.deepEqual([...state.archiveOptions('project')], ['', 'service']);
  requests[1].reject(new Error('refused'));
  await restoring;
  assert.deepEqual(ids(state), ['restore']);
  requests[3].resolve(response([original]));
  await tick();
});

test('a project rename while restoring clears the vanished pill and does not restore a stale label', async () => {
  const { state, requests } = harness({ reactive: true });
  const path = '/repo/service';
  const original = row('restore', { path, project: 'Old' });
  state.configCache = { projects: [{ name: 'Old', path }] };
  state.archiveProject = 'Old';
  const loading = state.openArchive();
  requests[0].resolve(response([original]));
  await loading;
  const restoring = state.archiveRestore('restore');
  state.configCache = { projects: [{ name: 'New', path }] };
  const renamed = row('restore', { path, project: 'New' });
  const reloading = state.archiveLoad();
  requests[2].resolve(response([], { total: 1, facets: { project: ['New'], status: ['done'], pipeline: [], agent: [] } }));
  await reloading;
  assert.equal(state.archiveProject, '');
  requests[3].resolve(response([renamed]));
  await tick();
  assert.deepEqual(ids(state), []);
  requests[1].reject(new Error('refused'));
  await restoring;
  assert.deepEqual(ids(state), [], 'do not roll back an old query into the new query');
  requests[4].resolve(response([renamed]));
  await tick();
  assert.equal(state.archiveRows[0].project, 'New');
});
