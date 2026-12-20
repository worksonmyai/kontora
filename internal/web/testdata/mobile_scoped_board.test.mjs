import assert from 'node:assert/strict';
import { test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { boardDateInput } from '../ui/board_filter_time.js';
import { kontoraBoardQuery } from '../ui/board_query.js';
import { kontoraFilter } from '../ui/filter.js';
import { kontoraMobile } from '../ui/mobile.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraTickets } from '../ui/tickets.js';

const now = new Date(2026, 6, 10, 12).getTime();
const columns = [
  { key: 'open', label: 'Open', statuses: ['open'] },
  { key: 'in_progress', label: 'In progress', statuses: ['in_progress', 'paused', 'todo'] },
  { key: 'human_review', label: 'Human review', statuses: ['human_review'] },
  { key: 'done', label: 'Done', statuses: ['done'] },
];
const pageKey = (column, group = '') => JSON.stringify([column, group]);
const row = (id, status = 'open', extra = {}) => ({ id, title: id, status, kontora: true, ...extra });

function state(overrides = {}) {
  return Object.assign(Object.defineProperties({}, Object.getOwnPropertyDescriptors(kontoraMobile())), {
    ...kontoraSources(), ...kontoraFilter(),
    isMobile: true, currentView: 'board', sheet: null, boardScoped: true, scopedBoard: null, _scopedBoardPages: {},
    now, columns, searchQuery: '', mobileColumnKey: '',
    needsLiveInput: ticket => !!ticket.waiting_for_input,
    epicIsAgent: ticket => ticket.epic_execution === 'agent',
    noteAgo: () => '3 days ago', ticketSourcesFailed: () => false, $refs: {},
    closeAgentPicker() {},
    allBoardTickets() { assert.fail('Scoped phone views must not project the full board.'); },
    ...overrides,
  });
}

test('scoped phone Home uses bounded preview and results windows and separate picker terms', () => {
  const app = state();
  const previews = [':input', ':progress', 'open'].map(column => ({ column, limit: 4 }));
  assert.deepEqual(app.mobileScopedBoardRequest().windows, previews);
  assert.equal(app.mobileScopedBoardRequest().view, 'phone-home');
  assert.ok(!('column' in app.mobileScopedBoardRequest()));
  app.mobileStatusFilter = ':all';
  assert.ok(!('column' in app.mobileScopedBoardRequest()));
  app.mobileStatusFilter = 'open';
  app.searchQuery = 'Cursor project:="Catalog SDK"';
  app.mobileProjectFilter = 'Catalog';
  app.mobileAgentFilter = 'pi';
  app.sourceFilter = 'team';
  app.needsInputOnly = true;
  const { textQuery, ...request } = app.mobileScopedBoardRequest();
  assert.deepEqual(request, { view: 'phone-home', column: 'open', project_pick: 'Catalog', agent_pick: 'pi', source: 'team', needs_input: true,
    windows: [{ column: ':results', limit: 100 }] });
  assert.equal(textQuery.text, 'cursor');
  assert.deepEqual(textQuery.project, [{ value: 'Catalog SDK', exact: true }]);
});

test('scoped Home renders windows but counts against server totals and advances a results cursor', async () => {
  const calls = [];
  const app = state({
    scopedBoard: { total: 503, columns: { open: { total: 314 }, human_review: { total: 109 }, done: { total: 57 } },
      status_counts: { done: 901 }, facets: { project: { Catalog: 0 }, agent: { pi: 0 } } },
    _scopedBoardPages: {
      [pageKey(':input')]: { tickets: [row('waiting', 'in_progress', { waiting_for_input: true })], total: 8, continue: 'input' },
      [pageKey(':progress')]: { tickets: [row('running', 'in_progress')], total: 15 },
      [pageKey('open')]: { tickets: [row('draft')], total: 314, continue: 'open' },
    },
    showMoreBoardWindow(column, group = '') { calls.push([column, group]); },
  });
  assert.deepEqual(app.mobileListGroups().map(group => [group.key, group.rows.map(t => t.id), group.hasMore]),
    [['input', ['waiting'], true], ['in_progress', ['running'], false], ['open', ['draft'], false]]);
  assert.deepEqual(app.mobileHomeTiles().map(tile => tile.count), [23, 8, 314, 109]);
  assert.equal(app.mobileHomeLinks()[0].count, 57);
  assert.equal(app.mobileHomeTotal(), 503);
  assert.equal(app.mobileMoreLinks()[0].count, '901 done');
  assert.deepEqual(app.mobileFacetOptions('project'), ['Catalog']);
  assert.deepEqual(app.mobileFacetOptions('agent'), ['pi']);
  app.searchQuery = 'draft';
  app._scopedBoardPages = { [pageKey(':results')]: { tickets: [row('draft')], total: 207, continue: 'results' } };
  assert.equal(app.mobileHomeTotal(), 207);
  app.scopedBoard.columns[':progress'] = { total: 1 };
  assert.equal(app.mobileHomeTiles()[0].count, 1, 'matching runner can have a custom status');
  assert.deepEqual(app.mobileListGroups().map(group => group.key), ['open']);
  assert.equal(app.mobileHasMore(), true);
  await app.mobileLoadMore();
  assert.deepEqual(calls, [[':results', '']]);
});

test('scoped columns use local-day metadata and page both implicit and explicit groups', async () => {
  const calls = [];
  const app = state({ mobileColumnKey: 'human_review', searchQuery: 'not the column query',
    scopedBoard: { columns: { human_review: { total: 155, oldest: '2026-07-07T12:00:00Z' } },
      groups: [{ key: 'today', order: now, count: 132 }, { key: 'week', order: now - 1, count: 23 }],
      project_pick_total: 300, facets: { project_pick: { Catalog: 155, SDK: 145 } } },
    _scopedBoardPages: { [pageKey('human_review', 'today')]: { tickets: [row('current', 'human_review')], continue: 'today' } },
    showMoreBoardWindow(column, group) { calls.push([column, group]); },
  });
  const start = app.mobileScopedBoardRequest();
  assert.equal(start.day, boardDateInput(new Date(now)));
  assert.equal(start.time_zone, Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
  app.now += 30_000;
  assert.deepEqual(app.mobileScopedBoardRequest(), start);
  assert.deepEqual(start.windows, [{ column: 'human_review', group: ':first', limit: 100 }]);
  assert.equal(start.textQuery.text, '');
  assert.equal(app.mobileColumnCount(), '155 tickets · Oldest 3 days ago');
  assert.deepEqual(app.mobileSelectionProjects().map(project => [project.label, project.count]), [['All', 300], ['Catalog', 155], ['SDK', 145]]);
  const [first, week] = app.mobileColumnGroups();
  assert.deepEqual([first.label, first.count, first.rows[0].id, first.hasMore], ['Today', 132, 'current', true]);
  assert.deepEqual([week.label, week.count, week.expanded], ['2–6 days ago', 23, false]);
  const event = { detail: 1, currentTarget: { closest() {} } };
  await app.mobileShowMoreInGroup(first, event);
  app.mobileSetColumnGroup(week, { expanded: true });
  assert.deepEqual(app.mobileScopedBoardRequest().windows, [':first', 'week'].map(group => ({ column: 'human_review', group, limit: 100 })));
  app.scopedBoard.groups.unshift({ key: 'different', order: now + 1, count: 1 });
  assert.deepEqual(app.mobileColumnGroups().map(g => [g.groupKey, g.expanded]), [['different', true], ['today', false], ['week', true]]);
  app.scopedBoard.groups.shift();
  app._scopedBoardPages[pageKey('human_review', 'week')] = { tickets: [row('older', 'human_review')], continue: 'week' };
  await app.mobileShowMoreInGroup(app.mobileColumnGroups()[1], event);
  assert.deepEqual(calls, [['human_review', 'today'], ['human_review', 'week']]);
  app.mobileColumnModeChange('project');
  const project = app.mobileScopedBoardRequest();
  assert.equal(project.group_by, 'project');
  assert.ok(!('day' in project));
  assert.equal(project.windows[0].group, ':first');
});

function columnList(t) {
  const observers = new Map();
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    constructor(callback, options) {
      assert.equal(options.root, root);
      assert.match(options.rootMargin, /^[1-9]\d*px/);
      this.callback = callback;
    }
    observe(target) { observers.set(target, this.callback); }
    disconnect() {
      for (const [target, callback] of observers) if (callback === this.callback) observers.delete(target);
    }
  };
  t.after(() => {
    if (original) globalThis.IntersectionObserver = original; else delete globalThis.IntersectionObserver;
  });
  const sections = [0, 1].map(() => {
    const rows = Array.from({ length: 100 }, (_, index) => ({ index }));
    return { querySelectorAll: () => rows };
  });
  const root = { querySelectorAll: () => sections };
  const tickets = Array.from({ length: 100 }, (_, i) => row(`draft-${i}`));
  const page = { tickets, continue: 'next' };
  const app = state({ mobileColumnKey: 'open', mobileLayout: 'phone',
    scopedBoard: { groups: [{ key: 'today', count: 103 }, { key: 'week', count: 1 }] },
    _scopedBoardPages: { [pageKey('open', 'today')]: page },
    _lifecycleCanQueueSaved: () => true,
    $refs: { mobileCardList: root }, $nextTick: callback => callback(),
  });
  const list = Object.assign(Object.create(app), app.mobileGroupList());
  const advance = (isIntersecting = true) => {
    assert.equal(observers.size, 1);
    const [target, callback] = observers.entries().next().value;
    assert.equal(target.index, list.renderedGroups[0].rows.length - 1);
    callback([{ target, isIntersecting }]);
  };
  list.syncMobileGroups();
  return { app, page, list, observers, advance };
}

test('phone columns mount in batches without limiting selection, continuations or refreshed rows', t => {
  const { app, page, list, observers, advance } = columnList(t);
  const first = list.renderedGroups[0];
  assert.ok(first.rows.length > 0 && first.rows.length < page.tickets.length);
  assert.equal(first.pending, true);
  advance(false);
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0], first, 'a refresh does not mount rows outside the viewport');
  app.mobileStartSelection();
  assert.equal(app.mobileEligibleSelection().length, 100);
  advance();
  const second = list.renderedGroups[0];
  assert.equal(second.rows.length, first.rows.length * 2);
  assert.equal(second.rows[0], first.rows[0]);
  advance(false);
  assert.equal(list.renderedGroups[0], second, 'scrolling back keeps rows mounted');
  for (let i = 0; i < 10 && observers.size; i++) advance();
  const groups = list.renderedGroups;
  assert.equal(groups[0].pending, false);
  assert.equal(groups[0].rows, page.tickets);
  assert.equal(groups[0].hasMore, true);
  assert.deepEqual(groups[1].rows, []);
  list.syncMobileGroups();
  assert.equal(list.renderedGroups, groups, 'equal group metadata keeps the same scopes');
  page.tickets = [...page.tickets, row('next'), row('last'), row('stale', 'open', { _boardStale: true })];
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows, page.tickets, 'Show more can focus any added row on the next tick');
  page.tickets = page.tickets.map((ticket, i) => i === 95 ? { ...ticket, can_control: false } : ticket);
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows[95].can_control, false);
  assert.equal(list.renderedGroups[0].rows[94], groups[0].rows[94]);
  assert.equal(list.renderedGroups[1], groups[1]);
  assert.equal(observers.size, 0);
});

test('a live update refreshes mounted rows and the next batch without expanding a different group', t => {
  const { app, page, list, observers } = columnList(t);
  const first = list.renderedGroups[0];
  const week = list.renderedGroups[1];
  app._scopedBoardPages[pageKey('open', 'week')] = { tickets: page.tickets.map(ticket => row('old-' + ticket.id)) };
  app.mobileSetColumnGroup(week, { expanded: true });
  page.tickets = page.tickets.map((ticket, i) => i === 3 || i === 25 ? { ...ticket, can_control: false } : ticket);
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows[3].can_control, false);
  assert.equal(list.renderedGroups[0].rows[4], first.rows[4]);
  assert.equal(list.renderedGroups[0].rows.length, first.rows.length);
  const other = list.renderedGroups[1];
  assert.equal(observers.size, 2);
  const [target, notify] = observers.entries().next().value;
  notify([{ target, isIntersecting: true }]);
  assert.equal(list.renderedGroups[0].rows[25].can_control, false);
  assert.equal(list.renderedGroups[1], other);
});

test('screen reader continuation reveals loaded rows and focuses the first enabled ticket', t => {
  const { list, page, observers } = columnList(t);
  const group = list.renderedGroups[0];
  const [target, notify] = observers.entries().next().value;
  target.parentElement = { querySelector: () => button };
  let focused;
  const controls = page.tickets.map((ticket, i) => ({
    isConnected: true, closest: () => null, matches: () => i === group.rows.length,
    getClientRects: () => [{}], focus: () => { focused = ticket.id; },
  }));
  const button = { closest: () => ({ isConnected: true, querySelectorAll: () => controls }) };
  const original = globalThis.getComputedStyle;
  globalThis.getComputedStyle = () => ({ visibility: 'visible' });
  t.after(() => {
    if (original) globalThis.getComputedStyle = original; else delete globalThis.getComputedStyle;
  });
  notify([{ target, isIntersecting: true }]);
  assert.equal(list.renderedGroups[0], group, 'scrolling to the focused button keeps it in place');
  list.revealMobileGroup(group, { currentTarget: button });
  assert.equal(focused, page.tickets[group.rows.length + 1].id);
  assert.equal(list.renderedGroups[0].rows, page.tickets);
  assert.equal(list.renderedGroups[0].hasMore, true);
  assert.equal(observers.size, 0);
});

test('switching to Home cancels a column batch without truncating filtered results', t => {
  const { app, page, list, observers } = columnList(t);
  app.mobileColumnKey = '';
  app.mobileStatusFilter = 'open';
  app.scopedBoard = { total: page.tickets.length };
  app._scopedBoardPages = { [pageKey(':results')]: page };
  list.syncMobileGroups();
  assert.equal(observers.size, 0);
  assert.equal(list.renderedGroups[0].key, 'open');
  assert.deepEqual(list.renderedGroups[0].rows, page.tickets);
});

test('phone columns stop mounting behind detail and restore deep rows before focus moves', t => {
  const { app, page, list, observers, advance } = columnList(t);
  advance();
  const [target, stale] = observers.entries().next().value;
  const before = list.renderedGroups;
  app.selectedTicket = page.tickets[1];
  list.syncMobileGroups();
  assert.equal(observers.size, 0);
  stale([{ target, isIntersecting: true }]);
  assert.equal(list.renderedGroups, before);
  app.selectedTicket = null;
  let restore;
  app.$nextTick = callback => { restore = callback; };
  app.mobileRestoreList({ anchor: 'draft-0', opener: 'draft-1', filter: app.mobileListSignature() });
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows.length, 40, 'Back keeps the mounted window');
  app.mobileRestoreList({ anchor: 'draft-90', opener: 'draft-95', filter: app.mobileListSignature() });
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows[95].id, 'draft-95');
  assert.equal(observers.size, 0);
  delete app.$refs.mobileCardList;
  restore();
  assert.equal(app.restoreMobileList(), false);
});

test('phone columns expose every loaded row without IntersectionObserver', t => {
  const { list, page, observers } = columnList(t);
  delete globalThis.IntersectionObserver;
  list.syncMobileGroups();
  assert.equal(list.renderedGroups[0].rows, page.tickets);
  assert.equal(observers.size, 0);
});

test('Tab finishes a partial column and folding or leaving stops observation', t => {
  const { app, list, observers } = columnList(t);
  list.finishMobileGroups();
  assert.equal(observers.size, 0);
  assert.equal(list.renderedGroups[0].rows.length, 100);
  for (const expanded of [false, true, false, true]) {
    app.mobileSetColumnGroup(list.renderedGroups[0], { expanded });
    list.syncMobileGroups();
    assert.equal(observers.size, expanded ? 1 : 0);
    if (!expanded) assert.deepEqual(list.renderedGroups[0].rows, []);
  }
  list.destroy();
  assert.equal(observers.size, 0);
});

test('bulk review materializes eligible pages lazily and keeps the reviewed identities after refresh', async () => {
  const a = row('skip');
  const b = row('off-page', 'open', { title: 'Reviewed title' });
  const other = row('outside');
  const calls = [];
  const app = state({
    mobileColumnKey: 'open', scopedBoard: { eligible: 2 },
    _lifecycleCanQueueSaved: ticket => !ticket.source && ticket.status === 'open' && !ticket.scheduled_at,
    _lifecycleState: ticket => ticket.status,
    lifecycleCommand: (key, command) => ({ ...command, ticketKey: key }),
    loadBoardSubjects: async () => { calls.push('collect'); return [a, b, b, row('blocked', 'open', { scheduled_at: 'later' })]; },
    dispatchLifecycle: async (key, command, { reviewedTicket }) => {
      calls.push([key, command.expected, reviewedTicket.title]);
      return { outcome: 'success' };
    },
  });
  app.mobileStartSelection();
  app.mobileToggleSelectAll();
  assert.deepEqual(calls, []);
  assert.equal(app.mobileSelectedCount(), 2);
  app.mobileToggleSelected(a);
  assert.equal(app.mobileIsSelected(a), false);
  assert.equal(app.mobileIsSelected(b), true);
  assert.equal(app.mobileSelectedCount(), 1);
  await app.mobileOpenBatch();
  assert.deepEqual(app.sheet.items.map(item => [item.key, item.title]), [[b.id, b.title]]);
  assert.deepEqual(app.mobileScopedBoardRequest().excluded, [a.id]);
  app.scopedBoard = { eligible: 1, checkedExclusions: [a.id], eligible_excluded: [] };
  assert.equal(app.mobileSelectedCount(), 1, 'an exclusion outside the current query does not reduce the count');
  app._scopedBoardPages = { [pageKey('open', 'today')]: { tickets: [other], total: 1 } };
  await app.mobileSubmitBatch();
  assert.deepEqual(calls, ['collect', [b.id, 'open', 'Reviewed title']]);
  assert.equal(app.sheet, null);
  assert.deepEqual(Object.keys(app.mobileBatchSubjects), []);
});

test('changing phone filters while bulk subjects load discards the old review', async () => {
  let finish;
  const app = state({ mobileColumnKey: 'open', scopedBoard: { eligible: 1 },
    loadBoardSubjects: () => new Promise(resolve => { finish = resolve; }) });
  app.mobileStartSelection();
  app.mobileToggleSelectAll();
  const pending = app.mobileOpenBatch();
  assert.ok(app.mobileSelectionBusy);
  app.mobileColumnQuery('another ticket');
  assert.equal(app.mobileSelectionBusy, false);
  finish([row('previous')]);
  await pending;
  assert.equal(app.sheet, null);
  assert.equal(app.mobileSelectedCount(), 0);
});

function coordinator(readBoardQuery) {
  const app = state({ ...kontoraBoardQuery(), boardScoped: true, _boardScopeStarting: false,
    mobileColumnKey: 'open', readBoardQuery, mobileBoardListVisible: () => true,
    _renderScopedBoard() {}, ticketSources: [], });
  return app;
}

const page = (group, tickets, cursor) => ({ column: 'open', group, tickets, total: tickets.length, continue: cursor });

test('phone Home and column navigation skip the event timer without duplicating the reactive read', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const reads = [];
  const app = coordinator(async body => { reads.push(body.view); return { windows: [] }; });
  t.after(() => app.destroyScopedBoard());
  app.$nextTick = () => {};
  await app.refreshScopedBoard();
  app.invalidateBoardQuery();
  app.mobileColumnKey = '';
  app.mobileRestoreList(null);
  assert.deepEqual(reads, ['phone-column', 'phone-home']);
  app.scopedBoardQueryChanged();
  await setImmediate();
  app.mobileColumnKey = 'open';
  app.mobileRestoreList(null);
  assert.deepEqual(reads, ['phone-column', 'phone-home', 'phone-column']);
  await setImmediate();
  t.mock.timers.tick(100);
  assert.equal(reads.length, 3);
  app.invalidateBoardQuery();
  assert.equal(reads.length, 3);
  t.mock.timers.tick(40);
  assert.equal(reads.length, 4);
});

for (const view of ['desktop', 'phone-home', 'phone-column']) {
  test(`${view} starts a pasted search immediately and coalesces edits without delaying board events`, async t => {
    t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
    const reads = [];
    const app = coordinator(async body => { reads.push(body); return { windows: [] }; });
    t.after(() => app.destroyScopedBoard());
    app.isMobile = view !== 'desktop';
    app.mobileColumnKey = view === 'phone-column' ? 'open' : '';
    app.boardQuery = () => app.parseFilterQuery(app.searchQuery);
    app.expandedColumns = () => columns;
    const edit = text => {
      if (app.mobileColumnKey) app.mobileColumnQuery(text);
      else app.searchQuery = text;
      app.scopedBoardQueryChanged();
    };
    await app.refreshScopedBoard();
    edit('Fix project:api');
    assert.equal(reads[1].view, view);
    assert.equal(reads[1].text, 'fix');
    await setImmediate();
    t.mock.timers.tick(50);
    edit('Fix project:apid');
    t.mock.timers.tick(50);
    edit('Fix project:apidoc');
    t.mock.timers.tick(50);
    assert.equal(reads.length, 2);
    assert.equal(app.boardQueryDirty, true);
    app.invalidateBoardQuery();
    t.mock.timers.tick(20);
    assert.deepEqual(reads[2].project, [{ value: 'apidoc', exact: false }]);
    await setImmediate();
    edit('');
    assert.equal(reads[3].text, '');
    await setImmediate();
    app.invalidateBoardQuery();
    t.mock.timers.tick(35);
    app.invalidateBoardQuery();
    assert.equal(reads.length, 4);
    t.mock.timers.tick(5);
    assert.equal(reads.length, 5);
    await setImmediate();
    assert.equal(app.boardQueryDirty, false);
  });
}

test('board search drops a late response and lets an explicit retry replace a queued search', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const reads = [];
  const app = coordinator((body, controller) => new Promise(resolve => reads.push({ body, controller, resolve })));
  t.after(() => app.destroyScopedBoard());
  const first = app.refreshScopedBoard();
  app.mobileColumnQuery('latest');
  app.scopedBoardQueryChanged();
  assert.equal(reads[0].controller.signal.aborted, true);
  reads[0].resolve({ windows: [], total: 99 });
  await first;
  assert.equal(app.scopedBoard, null);
  t.mock.timers.tick(80);
  assert.equal(reads.length, 1);
  const retry = app.refreshScopedBoard({ retry: true });
  assert.equal(reads[1].body.retry, true);
  assert.equal(reads[1].body.text, 'latest');
  reads[1].resolve({ windows: [], total: 1 });
  await retry;
  assert.equal(app.scopedBoard.total, 1);
  t.mock.timers.tick(200);
  assert.equal(reads.length, 2);
});

for (const longGap of [false, true]) {
  test(`hidden board defers a queued timer and resumes once after a ${longGap ? 'long' : 'short'} gap`, async t => {
    t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
    globalThis.document = { hidden: false };
    const reads = [];
    const app = coordinator((body, controller) => new Promise(resolve => reads.push({ body, controller, resolve })));
    t.after(() => { delete globalThis.document; app.destroyScopedBoard(); });
    const initial = app.refreshScopedBoard();
    reads[0].resolve({ total: 1, windows: [page('today', [row('old')], 'next')] });
    await initial;
    app.invalidateBoardQuery();
    document.hidden = true;
    t.mock.timers.tick(100);
    assert.equal(app.boardAwaitingRefresh, true);
    assert.equal(app.boardHasMore('open', 'today'), false);
    app.invalidateBoardQuery();
    await app.refreshScopedBoard();
    t.mock.timers.tick(200);
    assert.equal(reads.length, 1);
    document.hidden = false;
    if (longGap) void app.refreshScopedBoard();
    app.resumeHiddenBoard();
    assert.equal(reads.length, 2);
    assert.equal(app.boardAwaitingRefresh, true);
    reads[1].resolve({ total: 2, windows: [] });
    await setImmediate();
    t.mock.timers.tick(200);
    assert.equal(reads.length, 2);
    assert.equal(app.scopedBoard.total, 2);
    assert.equal(app.boardAwaitingRefresh, false);
    assert.equal(app.boardQueryDirty, false);
  });
}

test('hidden invalidation rejects a late board even after return and keeps failed results hidden until retry', async t => {
  globalThis.document = { hidden: false };
  const reads = [];
  const app = coordinator((body, controller) => new Promise((resolve, reject) => reads.push({ body, controller, resolve, reject })));
  t.after(() => { delete globalThis.document; app.destroyScopedBoard(); });
  const old = app.refreshScopedBoard();
  document.hidden = true;
  app.invalidateBoardQuery();
  assert.ok(reads[0].controller.signal.aborted);
  document.hidden = false;
  app.resumeHiddenBoard();
  reads[0].resolve({ total: 99, windows: [] });
  await old;
  assert.equal(app.scopedBoard, null);
  reads[1].reject(new Error('Offline'));
  await setImmediate();
  assert.equal(app.ticketsLoadError, 'Offline');
  assert.equal(app.boardAwaitingRefresh, true);
  document.hidden = true;
  const retry = app.refreshScopedBoard({ retry: true });
  assert.equal(reads[2].body.retry, true);
  reads[2].resolve({ total: 1, windows: [] });
  await retry;
  assert.equal(app.ticketsLoadError, null);
  assert.equal(app.boardAwaitingRefresh, false);
});

test('only regular board reads can reuse a ticket event snapshot', async t => {
  const reads = [];
  const app = coordinator(async body => { reads.push(body.retry ? 'retry' : 'query'); return { windows: [] }; });
  t.after(() => app.destroyScopedBoard());
  app._eventBoardRead = (plan, controller, current) => {
    assert.equal(plan.query.view, 'phone-column');
    assert.equal(controller.signal.aborted, false);
    assert.equal(current(), true);
    reads.push('event');
    return reads.length === 1 ? Promise.resolve({ total: 2, windows: [] }) : null;
  };
  await app.refreshScopedBoard();
  assert.equal(app.scopedBoard.total, 2);
  await app.refreshScopedBoard();
  await app.refreshScopedBoard({ retry: true });
  await app.refreshScopedBoard({ bootstrap: { current: () => false } });
  await app.refreshScopedBoard({ bootstrap: { current: () => true, board: { total: 3, windows: [] } } });
  assert.equal(app.scopedBoard.total, 3);
  assert.deepEqual(reads, ['event', 'event', 'query', 'retry', 'query']);
});

test('bulk review restarts after a board event or a stale server continuation', async t => {
  for (const reason of ['event', 'conflict']) await t.test(reason, async () => {
    const cursors = [];
    const app = coordinator(async ({ windows: [window] }) => {
      cursors.push(window.continue);
      if (cursors.length === 2) {
        if (reason === 'conflict') throw Object.assign(new Error('Window changed'), { status: 409 });
        app.invalidateBoardQuery();
      }
      return { windows: [cursors.length === 1 ? page('', [row('obsolete')], 'old')
        : cursors.length === 3 ? page('', [row('first')], 'next') : page('', [row('second')])] };
    });
    try {
      assert.deepEqual((await app.loadBoardSubjects()).map(t => t.id), ['first', 'second']);
      assert.deepEqual(cursors, [undefined, 'old', undefined, 'next']);
    } finally { app.destroyScopedBoard(); }
  });
});

test('loss of the source for Today keeps its rows separate from a new first group', async () => {
  const today = { key: 'today', order: now, count: 1 };
  const yesterday = { key: 'yesterday', order: now - 1, count: 1 };
  let response = { groups: [today, yesterday], sources: [{ id: 'remote', available: true }],
    windows: [page(':first', [row('remote-today', 'open', { source: 'remote' })], 'old')] };
  const app = coordinator(async () => response);
  await app.refreshScopedBoard();
  assert.equal(app.boardHasMore('open', 'today'), true);
  app.invalidateBoardQuery();
  assert.equal(app.boardHasMore('open', 'today'), false);
  response = { groups: [yesterday], sources: [{ id: 'remote', available: false }],
    windows: [page(':first', [row('local-yesterday')], 'new')] };
  await app.refreshScopedBoard();
  assert.deepEqual(app.mobileColumnGroups().map(g => [g.groupKey, g.count, g.rows.map(r => [r.id, !!r._boardStale]), g.hasMore]),
    [['today', 0, [['remote-today', true]], false], ['yesterday', 1, [['local-yesterday', false]], true]]);
  assert.deepEqual(app.scopedBoard.groups, [yesterday]);
  app.mobileColumnQuery('another scope');
  app.invalidateBoardQuery();
  assert.equal(app.mobileScopedPage('open', 'today')?.tickets.length, 0);
  app.destroyScopedBoard();
});

test('hiding an active board read keeps the same query dirty until a fresh response', async () => {
  let reads = 0;
  let finish;
  const refreshed = { windows: [page(':first', [row('refreshed')])], groups: [{ key: 'today', order: now, count: 1 }] };
  const app = coordinator(() => ++reads === 2 ? new Promise(resolve => { finish = resolve; }) : Promise.resolve(refreshed));
  await app.refreshScopedBoard();
  const old = app.refreshScopedBoard();
  app.currentView = 'stats';
  app.scopedBoardQueryChanged();
  finish({ windows: [] });
  await old;
  assert.equal(app.boardQueryDirty, true);
  app.currentView = 'board';
  app.scopedBoardQueryChanged();
  await new Promise(resolve => setTimeout(resolve, 80));
  assert.equal(app.boardQueryDirty, false);
  assert.equal(reads, 3);
  app.destroyScopedBoard();
});

test('in-flight board reads keep event progress only for the matching visit', async () => {
  const graphRow = (id, progress, { execution = 'run', visit = 'run.2', ...extra } = {}) =>
    row(id, 'in_progress', { graph_execution: { execution_id: execution, visit_id: visit },
      ...(progress && { workflow_card_progress: progress }), ...extra });
  const old = { index: 1, total: 3 };
  const updated = { index: 1, total: 4 };
  const rows = ['withdrawn', 'updated', 'new-visit', 'new-execution'].map(id => graphRow(id, old));
  const board = tickets => ({ groups: [{ key: 'today', order: now, count: tickets.length }], windows: [page(':first', tickets)] });
  let reads = 0;
  let finish;
  const deferred = new Promise(resolve => { finish = resolve; });
  const app = coordinator(async () => {
    if (++reads === 1) return board(rows);
    if (reads === 2) return deferred;
    throw new Error('Follow-up failed');
  });
  app.boardEntry = ticket => ticket;
  try {
    await app.refreshScopedBoard();
    const pending = app.refreshScopedBoard();
    for (const ticket of [graphRow('withdrawn'), graphRow('updated', updated), graphRow('new-visit'), graphRow('new-execution')]) {
      app.patchScopedBoardRow(ticket);
      app.invalidateBoardQuery();
    }
    finish(board([
      graphRow('withdrawn', old, { title: 'Snapshot title' }), graphRow('updated', old),
      graphRow('new-visit', old, { visit: 'run.3' }), graphRow('new-execution', old, { execution: 'new-run' }),
      graphRow('unrelated', old),
    ]));
    await pending;
    await assert.rejects(app.refreshScopedBoard(), /Follow-up failed/);
    const visible = app.mobileScopedPage('open', 'today').tickets;
    assert.deepEqual(visible.map(t => [t.id, t.workflow_card_progress]),
      [['withdrawn', undefined], ['updated', updated], ['new-visit', old], ['new-execution', old], ['unrelated', old]]);
    assert.equal(visible[0].title, 'Snapshot title');
    assert.equal(Object.hasOwn(visible[0], 'workflow_card_progress'), false);
  } finally { app.destroyScopedBoard(); }
});

function projectingCoordinator(readBoardQuery) {
  const { boardEntry, isGraphTicket } = kontoraTickets();
  const app = coordinator(readBoardQuery);
  const { _renderScopedBoard } = kontoraBoardQuery();
  return Object.assign(app, { _renderScopedBoard, boardEntry, isGraphTicket, tickets: [], secondaryTickets: [], _deriveColumns() {}, _renderScopedColumns() {} });
}

const twoPages = (first, second) => ({ groups: [{ key: 'today', order: now, count: first.length + second.length }],
  sources: [{ id: 'remote', available: true }], first, second });

test('a hidden phone defers automatic continuations but keeps explicit pagination', async t => {
  globalThis.document = { hidden: false };
  const reads = [];
  const { groups } = twoPages([row('first')], [row('second')]);
  const app = coordinator(async ({ windows: [window] }) => {
    reads.push(window.continue);
    return { groups, windows: [window.continue ? page(':first', [row('second')]) : page(':first', [row('first')], 'next')] };
  });
  t.after(() => { delete globalThis.document; app.destroyScopedBoard(); });
  await app.refreshScopedBoard();
  document.hidden = true;
  await app.showMoreBoardWindow('open', 'today');
  document.hidden = false;
  const refresh = app.refreshScopedBoard();
  document.hidden = true;
  await refresh;
  assert.deepEqual(reads, [undefined, 'next', undefined]);
  assert.equal(app.boardAwaitingRefresh, true);
  document.hidden = false;
  app.resumeHiddenBoard();
  await setImmediate();
  assert.deepEqual(reads, [undefined, 'next', undefined, undefined, 'next']);
  assert.equal(app.boardAwaitingRefresh, false);
});

test('a phone refresh keeps equal rows and arrays and replaces only rows whose data changed', async t => {
  const stamp = '2026-07-10T09:00:00Z';
  const local = (id, extra) => row(id, 'open', { updated_at: stamp, can_control: true, ...extra });
  const scenarios = {
    unrelated: { change: rows => rows, changed: [] },
    permission: { change: rows => rows.map(r => r.id === 'p1' && !r.source ? { ...r, can_control: false } : r), changed: ['p1'] },
    'second page': { change: rows => rows.map(r => r.id === 'p3' ? { ...r, title: 'Renamed' } : r), changed: ['p3'] },
    removal: { change: rows => rows.filter(r => r.id !== 'p2'), changed: [], removed: ['p2'] },
  };
  for (const [name, { change, changed, removed = [] }] of Object.entries(scenarios)) await t.test(name, async () => {
    const fixture = twoPages([local('p1'), local('p1', { source: 'remote' }), local('p2')], [local('p3'), local('p4')]);
    const reads = [];
    let current = fixture;
    const app = projectingCoordinator(async body => {
      reads.push(body.windows);
      const [window] = body.windows;
      const rows = window.continue ? current.second : current.first;
      return { groups: current.groups, sources: current.sources, windows: [page(':first', rows, window.continue ? undefined : 'next')] };
    });
    try {
      await app.refreshScopedBoard();
      await app.showMoreBoardWindow('open', 'today');
      const before = app.mobileScopedPage('open', 'today').tickets;
      const projections = { tickets: app.tickets, secondary: app.secondaryTickets };
      assert.deepEqual(before.map(r => app.ticketKey(r)), ['p1', 'remote/p1', 'p2', 'p3', 'p4']);
      current = { ...fixture, first: change(fixture.first), second: change(fixture.second) };
      app.invalidateBoardQuery();
      await app.refreshScopedBoard();
      assert.deepEqual(reads.slice(-2).map(windows => windows[0].continue), [undefined, 'next'], 'refresh restores the loaded depth');
      const after = app.mobileScopedPage('open', 'today').tickets;
      assert.deepEqual(after.map(r => app.ticketKey(r)), before.map(r => app.ticketKey(r)).filter(key => !removed.includes(key)));
      for (const ticket of after) {
        const old = before.find(r => app.ticketKey(r) === app.ticketKey(ticket));
        assert.equal(ticket === old, !changed.includes(app.ticketKey(ticket)), app.ticketKey(ticket));
        const entry = [...app.tickets, ...app.secondaryTickets].find(r => app.ticketKey(r) === app.ticketKey(ticket));
        assert.equal(entry === [...projections.tickets, ...projections.secondary].find(r => app.ticketKey(r) === app.ticketKey(ticket)),
          !changed.includes(app.ticketKey(ticket)), 'projection ' + app.ticketKey(ticket));
      }
      const same = !changed.length && !removed.length;
      assert.equal(after === before, same, 'page rows');
      assert.equal(app.tickets === projections.tickets, same, 'primary projections');
      assert.equal(app.secondaryTickets, projections.secondary, 'the remote namesake keeps its projection');
      if (name === 'permission') {
        assert.equal(app.tickets.find(r => r.id === 'p1').can_control, false);
        assert.equal(app.secondaryTickets.find(r => r.id === 'p1').can_control, true);
      }
    } finally { app.destroyScopedBoard(); }
  });
});

test('a recovered source replaces stale rows and drops tickets it no longer returns', async () => {
  const remote = (id, extra) => row(id, 'open', { source: 'remote', ...extra });
  const groups = [{ key: 'today', order: now, count: 3 }];
  let response = { groups, sources: [{ id: 'remote', available: true }], windows: [page(':first', [row('local'), remote('kept'), remote('omitted')])] };
  const app = projectingCoordinator(async () => response);
  try {
    await app.refreshScopedBoard();
    const local = app.mobileScopedPage('open', 'today').tickets[0];
    response = { groups, sources: [{ id: 'remote', available: false }], windows: [page(':first', [row('local')])] };
    app.invalidateBoardQuery();
    await app.refreshScopedBoard();
    const stale = app.mobileScopedPage('open', 'today').tickets;
    assert.deepEqual(stale.map(r => [r.id, !!r._boardStale]), [['local', false], ['kept', true], ['omitted', true]]);
    assert.equal(stale[0], local);
    app.invalidateBoardQuery();
    await app.refreshScopedBoard();
    assert.deepEqual(app.mobileScopedPage('open', 'today').tickets, stale, 'a repeated outage keeps its stale rows');
    assert.equal(app.mobileScopedPage('open', 'today').tickets[1], stale[1]);
    response = { groups, sources: [{ id: 'remote', available: true }], windows: [page(':first', [row('local'), remote('kept'), remote('new')])] };
    app.invalidateBoardQuery();
    await app.refreshScopedBoard();
    const recovered = app.mobileScopedPage('open', 'today').tickets;
    assert.deepEqual(recovered.map(r => [app.ticketKey(r), !!r._boardStale]), [['local', false], ['remote/kept', false], ['remote/new', false]]);
    assert.equal(recovered[0], local);
    assert.notEqual(recovered[1], stale[1]);
    assert.deepEqual(app.secondaryTickets.map(r => [r.id, !!r._boardStale]), [['kept', false], ['new', false]]);
  } finally { app.destroyScopedBoard(); }
});

test('workflow progress from an event replaces only the affected row in the accepted page', async () => {
  const graph = (id, progress) => row(id, 'in_progress', { graph_execution: { execution_id: 'run', visit_id: 'run.1' },
    ...(progress && { workflow_card_progress: progress }) });
  const board = () => ({ groups: [{ key: 'today', order: now, count: 2 }], windows: [page(':first', [graph('moving', { index: 1, total: 3 }), graph('idle')])] });
  let finish;
  let reads = 0;
  const app = projectingCoordinator(() => ++reads === 1 ? Promise.resolve(board()) : new Promise(resolve => { finish = resolve; }));
  try {
    await app.refreshScopedBoard();
    const [moving, idle] = app.mobileScopedPage('open', 'today').tickets;
    const pending = app.refreshScopedBoard();
    app.patchScopedBoardRow(graph('moving', { index: 2, total: 3 }));
    finish(board());
    await pending;
    const [nextMoving, nextIdle] = app.mobileScopedPage('open', 'today').tickets;
    assert.deepEqual(nextMoving.workflow_card_progress, { index: 2, total: 3 });
    assert.notEqual(nextMoving, moving);
    assert.equal(nextIdle, idle);
    assert.equal(app.tickets.find(r => r.id === 'idle')._graphDetailPending, true);
  } finally { app.destroyScopedBoard(); }
});

test('More uses the count endpoint and ignores a retired response', async () => {
  const reads = [];
  const app = state({
    ticketRead: (run, controller) => run(controller.signal),
    readTicketJSON: (url, signal) => new Promise(resolve => reads.push({ url, signal, resolve })),
  });
  const old = app.mobileLoadMorePage();
  const current = app.mobileLoadMorePage();
  assert.deepEqual(reads.map(read => read.url), ['/api/archive/count', '/api/archive/count']);
  assert.ok(reads[0].signal.aborted);
  reads[1].resolve({ count: 175 });
  await current;
  reads[0].resolve({ count: 3 });
  await old;
  assert.equal(app.mobileMoreLinks()[1].count, '175');
});
