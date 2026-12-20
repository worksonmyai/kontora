import assert from 'node:assert/strict';
import { test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraDetail } from '../ui/detail.js';
import { kontoraTickets } from '../ui/tickets.js';
import { kontoraReviewQueue } from '../ui/review_queue.js';
import { kontoraSources } from '../ui/sources.js';
import { scopedQueries } from './browser_queries.mjs';

const view = { plugin: 'reviews', id: 'outcomes', kind: 'human_review_queue', label: 'Review outcomes' };
const row = (id, fields = {}) => ({ id, status: 'human_review', ...fields });
const page = (tickets, cursor, ticketGroups = tickets.map(() => 'today'), groups = [{ key: 'today', order: 1 }]) => ({
  windows: [{ column: 'human_review', tickets, ticket_groups: ticketGroups, continue: cursor }], groups,
});

function state(overrides = {}) {
  return Object.assign({}, kontoraSources(), kontoraReviewQueue(), {
    currentView: 'board', _navigationSeq: 0, isMobile: true, mobileColumnKey: 'human_review',
    configCache: { web_views: [view] },
    scopedBoardPlan: () => ({
      query: { view: 'phone-column', column: 'human_review', group_by: 'day', day: '2026-10-03', time_zone: 'UTC',
        project_pick: 'Infra', agent_pick: 'pi', text: 'ready' },
      windows: [{ column: 'human_review', group: ':first', limit: 100 }],
    }),
    rememberDialogTrigger() {}, lifecycleBusy: () => false, lifecycleNeedsReconciliation: () => false,
    ticketRead: (run, controller) => run(controller.signal),
    ...overrides,
  });
}

const stale = () => Object.assign(new Error('Stale page'), { status: 409 });
const outcome = (id, fields) => row(id, { final_summary: `Outcome ${id}`, review_revision: `revision-${id}`, ...fields });

function connected(ids, overrides = {}) {
  return state({
    ...kontoraTickets(), ...kontoraDetail(), daemonConnected: true, _eventSource: { close() {} },
    isMobile: false, scopedBoardPlan: () => ({ query: { view: 'desktop' } }),
    readBoardQuery: async () => ({ review_ids: ids }),
    dispatchLifecycle() { assert.fail('Unexpected write'); },
    ...overrides,
  });
}

test('review queue reads all IDs once and completes only the outcome inspected on the fresh primary read', async () => {
  const query = { view: 'desktop', text: 'ready', flags: ['waiting'], agent: [{ value: 'PI', exact: true }],
    activity: [{ from_ms: 0 }] };
  const matching = Array.from({ length: 103 }, (_, i) => row(`review-${i}`, {
    title: `Ready ${String(i).padStart(3, '0')}`, agent: 'pi', updated_at: '2026-10-03T00:00:00Z',
    final_summary: 'Card summary', review_revision: 'stale',
  }));
  const records = new Map([...matching, { ...matching[0], id: 'foreign', source: 'team' },
    { ...matching[0], id: 'filtered', agent: 'other' }].reverse().map(t => [t.id, t]));
  const queries = scopedQueries({ records, sources: () => [{ id: 'team', available: true }], config: {},
    projectName: () => '', projectTicket() { assert.fail('ID snapshots must not build board cards'); } });
  const requests = [], reads = [], writes = [];
  const app = state({
    isMobile: false, scopedBoardPlan: () => ({ query }),
    async readBoardQuery(request) { requests.push(request); return queries.board(request); },
    async readExactTicket(id, signal, message, active, options) {
      reads.push({ id, options });
      return row(id, { final_summary: `Current outcome ${id}`, review_revision: `fresh-${id}` });
    },
    ticketCanControl: () => true,
    async dispatchLifecycle(ticket, action) { writes.push({ id: ticket.id, action }); return { outcome: 'success' }; },
  });
  await app.openReviewQueue();
  assert.deepEqual(requests, [{ ...query, projection: 'review_ids', windows: [] }]);
  assert.equal(app.reviewQueueCount, 103);
  assert.equal(app.reviewQueueOutcome(), 'Current outcome review-0');
  records.clear();
  await app.reviewQueueComplete();
  assert.deepEqual(writes, [{ id: 'review-0', action: { id: 'review-complete', body: { review_revision: 'fresh-review-0' } } }]);
  assert.equal(app.reviewQueueOutcome(), 'Current outcome review-1');
  assert.deepEqual(reads, ['review-0', 'review-1'].map(id => ({ id, options: { cache: 'no-store' } })));
  assert.equal(requests.length, 1);
});

test('only the next exact primary detail loads after the current read and a warm Skip displays it synchronously', async t => {
  const first = Promise.withResolvers();
  const reads = [], writes = [];
  t.mock.method(globalThis, 'fetch', async (url, { cache, priority }) => {
    reads.push({ url, cache, priority });
    const id = url.split('/').at(-1);
    if (id === 'one') await first.promise;
    return Response.json(outcome(id, { title: priority ? 'Preview' : 'Verified' }));
  });
  const app = connected(['one', 'archived', 'three', 'four'], {
    async dispatchLifecycle(ticket, action, { reviewedTicket }) {
      writes.push({ ticket, action });
      assert.equal(ticket, reviewedTicket);
      return { outcome: 'success' };
    },
  });
  const open = app.openReviewQueue();
  await setImmediate();
  assert.deepEqual(reads, [{ url: '/api/tickets/one', cache: 'no-store', priority: undefined }]);
  first.resolve();
  await open;
  await setImmediate();
  assert.equal(app.reviewQueueOutcome(), 'Outcome one');
  assert.deepEqual(reads.slice(1), [{ url: '/api/ticket/archived', cache: 'no-store', priority: 'low' }]);
  app._touchTicket({ id: 'archived', source: 'other' });
  app._touchTicket({ id: 'unrelated' });
  const skip = app.reviewQueueSkip();
  assert.equal(app.reviewQueuePhase, 'ready');
  assert.equal(app.reviewQueueOutcome(), 'Outcome archived');
  await skip;
  await setImmediate();
  assert.deepEqual(writes, []);
  assert.deepEqual(reads.slice(2), [{ url: '/api/tickets/three', cache: 'no-store', priority: 'low' }]);
  await app.reviewQueueComplete();
  assert.deepEqual(reads.slice(3), [
    { url: '/api/ticket/archived', cache: 'no-store', priority: undefined },
    { url: '/api/tickets/four', cache: 'no-store', priority: 'low' },
  ]);
  assert.deepEqual(writes, [{ ticket: outcome('archived', { title: 'Verified' }),
    action: { id: 'review-complete', body: { review_revision: 'revision-archived' } } }]);
  assert.equal(app.reviewQueueOutcome(), 'Outcome three');
  app.closeReviewQueue();
});

for (const [reason, change] of Object.entries({
  'a primary update or deletion'(app) { app._touchTicket({ id: 'two' }); },
  'a stream replacement'(app) { app._eventSource = { close() {} }; },
  'a disconnect'(app) { app.daemonConnected = false; },
  'a configuration reload'(app) { app.configCache.revision = 2; },
  'an unconfirmed mutation'(app) { app.lifecycleNeedsReconciliation = () => true; },
  'a pending mutation'(app) { app.lifecycleBusy = () => true; },
})) {
  test(`Skip reads the ticket again after ${reason}`, async () => {
    const app = connected(['one', 'two'], {
      async readExactTicket(id, signal, message, active, { priority }) {
        return outcome(id, { title: priority ? 'Stale' : 'Current' });
      },
    });
    await app.openReviewQueue();
    await setImmediate();
    change(app);
    await app.reviewQueueSkip();
    assert.equal(app.reviewQueueTicket.id, 'two');
    assert.equal(app.reviewQueueTicket.title, 'Current');
  });
}

test('Skip cancels a slow prefetch without waiting and ignores its late response', async () => {
  const pending = Promise.withResolvers();
  let signal;
  const app = connected(['one', 'two'], {
    async readExactTicket(id, request, message, active, { priority }) {
      if (!priority) return outcome(id);
      signal = request;
      return pending.promise;
    },
  });
  await app.openReviewQueue();
  assert.equal(signal.aborted, false);
  await app.reviewQueueSkip();
  assert.equal(signal.aborted, true);
  assert.equal(app.reviewQueueOutcome(), 'Outcome two');
  pending.resolve(outcome('two', { final_summary: 'Late prefetch' }));
  await setImmediate();
  assert.equal(app.reviewQueueOutcome(), 'Outcome two');
});

test('opening a ticket cancels the next read and a late response cannot enter a reopened queue', async () => {
  const held = Promise.withResolvers();
  let signal, opened;
  const app = connected(['one', 'two'], {
    selectTicket(ticket) { opened = ticket; },
    async readExactTicket(id, request) {
      if (id === 'one' || signal) return outcome(id);
      signal = request;
      return held.promise;
    },
  });
  await app.openReviewQueue();
  app.reviewQueueOpenTicket();
  assert.equal(opened.id, 'one');
  assert.equal(signal.aborted, true);
  await app.openReviewQueue();
  held.resolve(outcome('two', { final_summary: 'Old session' }));
  await setImmediate();
  await app.reviewQueueSkip();
  assert.equal(app.reviewQueueOutcome(), 'Outcome two');
});

for (const [reason, failure] of [
  ['a 401', () => new Response(null, { status: 401 })],
  ['a 404', () => new Response(null, { status: 404 })],
  ['a server error', () => new Response(null, { status: 503 })],
  ['a network error', () => { throw new Error('offline'); }],
  ['a secondary namesake', () => Response.json(outcome('two', { source: 'other' }))],
  ['another primary ticket', () => Response.json(outcome('one'))],
]) {
  test(`a prefetch that returns ${reason} has no foreground effects and Skip retries`, async t => {
    const app = connected(['one', 'two']);
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, { priority }) => {
      calls.push(url);
      if (priority) return failure();
      return Response.json(outcome(url.split('/').at(-1)));
    });
    await app.openReviewQueue();
    await setImmediate();
    assert.equal(app.reviewQueueOutcome(), 'Outcome one');
    assert.equal(app.reviewQueueError, '');
    assert.equal(app.reviewQueueCanComplete(), true);
    assert.ok(!app.needsAuth);
    await app.reviewQueueSkip();
    assert.deepEqual(calls, ['/api/tickets/one', '/api/tickets/two', '/api/tickets/two']);
    assert.equal(app.reviewQueueOutcome(), 'Outcome two');
  });
}

for (const status of [401, 404, 503]) {
  test(`a foreground ${status} after a failed prefetch keeps the usual recovery`, async t => {
    const app = connected(['one', 'two']);
    let failed = true;
    t.mock.method(globalThis, 'fetch', async url => {
      const id = url.split('/').at(-1);
      return id === 'two' && failed ? new Response(null, { status }) : Response.json(outcome(id));
    });
    await app.openReviewQueue();
    await setImmediate();
    assert.ok(!app.needsAuth);
    await app.reviewQueueSkip();
    assert.equal(app.reviewQueueTicket, null);
    if (status === 401) {
      assert.equal(app.needsAuth, true);
      app.reviewQueueSync();
      assert.equal(app.reviewQueueOpen, false);
    } else if (status === 404) {
      assert.equal(app.reviewQueueError, 'This ticket is no longer available.');
      await app.reviewQueueSkip();
      assert.equal(app.reviewQueuePhase, 'finished');
    } else {
      assert.equal(app.reviewQueueCanRefresh(), true);
      failed = false;
      await app.reviewQueueRefresh();
      assert.equal(app.reviewQueueOutcome(), 'Outcome two');
    }
  });
}

for (const [reason, fields] of [
  ['revision', { review_revision: 'new' }], ['outcome', { final_summary: 'Changed' }],
  ['permissions', { can_control: false }], ['status', { status: 'done' }],
]) {
  test(`Mark done requires a fresh inspection when the prefetched ticket changes ${reason}`, async () => {
    const writes = [];
    let changed = true;
    const app = connected(['one', 'two'], {
      async readExactTicket(id, signal, message, active, { priority }) {
        return outcome(id, id === 'two' && !priority ? (changed ? fields : { review_revision: 'refreshed' }) : {});
      },
      async dispatchLifecycle(ticket) { writes.push(ticket.review_revision); return { outcome: 'success' }; },
    });
    await app.openReviewQueue();
    await setImmediate();
    await app.reviewQueueSkip();
    await app.reviewQueueComplete();
    assert.deepEqual(writes, []);
    assert.equal(app.reviewQueueCanComplete(), false);
    assert.equal(app.reviewQueueCanRefresh(), true);
    assert.equal(app.reviewQueueOutcome(), 'Outcome two');
    changed = false;
    await app.reviewQueueRefresh();
    assert.deepEqual(writes, []);
    await app.reviewQueueComplete();
    assert.deepEqual(writes, ['refreshed']);
    assert.equal(app.reviewQueuePhase, 'finished');
  });
}

test('a ticket update during the foreground check prevents Mark done even if the response still matches', async () => {
  const app = connected(['one', 'two'], {
    async readExactTicket(id, signal, message, active, { priority }) {
      if (id === 'two' && !priority) this._touchTicket({ id });
      return outcome(id);
    },
  });
  await app.openReviewQueue();
  await setImmediate();
  await app.reviewQueueSkip();
  await app.reviewQueueComplete();
  assert.equal(app.reviewQueueCanRefresh(), true);
  assert.equal(app.reviewQueueCanComplete(), false);
});

test('navigating away cancels the foreground check before Mark done and never writes', async () => {
  const pending = Promise.withResolvers();
  let signal;
  const app = connected(['one', 'two'], {
    async readExactTicket(id, request, message, active, { priority }) {
      if (id === 'one' || priority) return outcome(id);
      signal = request;
      return pending.promise;
    },
  });
  await app.openReviewQueue();
  await setImmediate();
  await app.reviewQueueSkip();
  const complete = app.reviewQueueComplete();
  assert.equal(app.reviewQueuePhase, 'writing');
  app._navigationSeq++;
  app.reviewQueueSync();
  assert.equal(signal.aborted, true);
  pending.resolve(outcome('two'));
  await complete;
  assert.equal(app.reviewQueueOpen, false);
  assert.equal(app.reviewQueueTicket, null);
});

test('phone review queue applies the board locale to contiguous ID groups and keeps their row order', async () => {
  const query = { view: 'phone-column', column: 'human_review', group_by: 'project', agent_pick: 'pi' };
  const requests = [], reads = [];
  const app = state({
    scopedBoardPlan: () => ({ query }),
    async readBoardQuery(request) {
      requests.push(request);
      return { review_ids: ['infra-2', 'infra-1', 'no-project'], groups: [
        { key: 'project:Infra', order: 0, count: 2 }, { key: 'project:', order: 0, count: 1 },
      ] };
    },
    async readExactTicket(id) { reads.push(id); return row(id); },
  });
  await app.openReviewQueue();
  for (let i = 0; i < 3; i++) await app.reviewQueueSkip();
  assert.deepEqual(requests, [{ ...query, projection: 'review_ids', windows: [] }]);
  assert.deepEqual(reads, ['no-project', 'infra-2', 'infra-1']);
  assert.equal(app.reviewQueuePhase, 'finished');
});

for (const [reason, snapshot] of [
  ['secondary identity', { review_ids: ['team/foreign'], groups: [{ key: 'today', order: 1, count: 1 }] }],
  ['incomplete groups', { review_ids: ['one', 'two'], groups: [{ key: 'today', order: 1, count: 1 }] }],
  ['missing phone groups', { review_ids: ['one'] }],
  ['unexpected card page', page([row('unrequested')])],
]) {
  test(`review queue refuses an invalid snapshot: ${reason}`, async () => {
    const app = state({ readBoardQuery: async () => snapshot });
    await app.openReviewQueue();
    assert.equal(app.reviewQueuePhase, 'list-error');
    assert.equal(app.reviewQueueCount, 0);
  });
}

test('closing the review queue ignores a late fallback response', async () => {
  const { promise, resolve } = Promise.withResolvers();
  const requests = [];
  const app = state({ readBoardQuery(request) { requests.push(request); return promise; } });
  const open = app.openReviewQueue();
  app.closeReviewQueue();
  resolve({ paged: true });
  await open;
  assert.equal(requests.length, 1);
  assert.equal(app.reviewQueueOpen, false);
  assert.equal(app.reviewQueuePhase, '');
});

test('the paged fallback cannot turn a source-qualified ID into a secondary prefetch', async () => {
  const app = connected([], {
    readBoardQuery: async ({ projection }) => projection ? { paged: true } : page([row('one'), row('other/two')]),
    readExactTicket() { assert.fail('Invalid queue must not read any detail'); },
  });
  await app.openReviewQueue();
  assert.equal(app.reviewQueuePhase, 'list-error');
  assert.equal(app.reviewQueueCount, 0);
});

test('oversized review queue restarts stale paging, then reads exact detail in a fixed primary-only order', async () => {
  const requests = [], reads = [];
  const snapshots = [{ paged: true }, page([row('discard')], 'stale'), stale(),
    page([row('first', { final_summary: 'Card summary' }), row('secondary', { source: 'team' })], 'next'),
    page([row('second'), row('third')])];
  const app = state({
    async readBoardQuery(request) {
      requests.push(request);
      const snapshot = snapshots.shift();
      if (snapshot instanceof Error) throw snapshot;
      return snapshot;
    },
    async readExactTicket(id) {
      reads.push(id);
      if (id === 'first') return row(id, { final_summary: 'Exact outcome', review_revision: 'r1' });
      return id === 'second' ? row(id, { status: 'done' }) : row(id, { summary: 'Stage summary only' });
    },
    dispatchLifecycle() { assert.fail('Skip must not write'); },
  });
  await app.openReviewQueue();
  assert.deepEqual(requests[0], { ...app.scopedBoardPlan().query, projection: 'review_ids', windows: [] });
  assert.deepEqual(requests.slice(1).map(({ windows, ...query }) => [query, windows]),
    [undefined, 'stale', undefined, 'next'].map(cursor => [app.scopedBoardPlan().query,
      [{ column: 'human_review', limit: 50, continue: cursor }]]));
  assert.equal(app.reviewQueueCount, 3);
  assert.deepEqual(reads, ['first']);
  assert.equal(app.reviewQueueOutcome(), 'Exact outcome');
  assert.equal(app.reviewQueueCanComplete(), true);

  snapshots.push(page([row('new arrival')]));
  await app.reviewQueueSkip();
  assert.equal(app.reviewQueueTicket.status, 'done');
  assert.equal(app.reviewQueueCanComplete(), false);
  await app.reviewQueueSkip();
  assert.equal(app.reviewQueueOutcome(), '');
  assert.equal(app.reviewQueueCanComplete(), false);
  await app.reviewQueueSkip();
  assert.equal(app.reviewQueuePhase, 'finished');
  assert.deepEqual(reads, ['first', 'second', 'third']);
  assert.equal(requests.length, 5);
});

for (const [mode, first, second] of [
  ['project', { key: 'project:Infra', order: 0 }, { key: 'project:tools', order: 0 }],
  ['day', { key: 'today', order: 2 }, { key: 'yesterday', order: 1 }],
]) {
  test(`phone review queue keeps ${mode} group and row order across pages`, async () => {
    const groups = [first, second];
    const pages = [
      page([row('discard')], 'stale-groups', [first.key], groups), stale(),
      page([row('second-1'), row('second-2'), row('first-1')], 'next', [second.key, second.key, first.key], groups),
      page([row('first-2')], undefined, [first.key], groups),
    ];
    const cursors = [], reads = [];
    const app = state({
      scopedBoardPlan: () => ({ query: { view: 'phone-column', column: 'human_review', group_by: mode } }),
      async readBoardQuery({ projection, windows: [window] }) {
        if (projection === 'review_ids') return { paged: true };
        cursors.push(window.continue);
        const snapshot = pages.shift();
        if (snapshot instanceof Error) throw snapshot;
        return snapshot;
      },
      async readExactTicket(id) { reads.push(id); return row(id); },
    });
    await app.openReviewQueue();
    assert.equal(app.reviewQueueCount, 4);
    for (let i = 0; i < 4; i++) await app.reviewQueueSkip();
    assert.deepEqual(reads, ['first-1', 'first-2', 'second-1', 'second-2']);
    assert.deepEqual(cursors, [undefined, 'stale-groups', undefined, 'next']);
    assert.equal(app.reviewQueuePhase, 'finished');
  });
}

test('secondary source remains selected and its tickets are excluded', async () => {
  const app = state({
    scopedBoardPlan: () => ({ query: { view: 'desktop', source: 'team' } }),
    isMobile: false,
    async readBoardQuery(request) {
      assert.equal(request.source, 'team');
      assert.equal(request.projection, 'review_ids');
      return { review_ids: [] };
    },
    readExactTicket() { assert.fail('Review queue must not open a secondary ticket'); },
  });
  await app.openReviewQueue();
  assert.equal(app.reviewQueuePhase, 'finished');
  assert.equal(app.reviewQueueCount, 0);
});

test('review queue stops retrying after three paging conflicts', async () => {
  let starts = 0;
  const app = state({ async readBoardQuery({ projection, windows: [window] }) {
    if (projection === 'review_ids') return { paged: true };
    if (window.continue) throw stale();
    starts++;
    return page([row('stale')], 'cursor');
  } });
  await app.openReviewQueue();
  assert.equal(starts, 3);
  assert.equal(app.reviewQueuePhase, 'list-error');
  assert.equal(app.reviewQueueCount, 0);
});

for (const [reason, change] of Object.entries({
  navigation(app) { app._navigationSeq++; },
  'auth loss'(app) { app.needsAuth = true; },
  'view removal'(app) { app.configCache = { web_views: [{ ...view, id: 'different' }] }; },
})) {
  test(`review queue ignores late exact detail after ${reason}`, async () => {
    const { promise: reading, resolve: started } = Promise.withResolvers();
    const { promise: detail, resolve: receive } = Promise.withResolvers();
    const app = state({
      readBoardQuery: async () => ({ review_ids: ['late'], groups: [{ key: 'today', order: 1, count: 1 }] }),
      readExactTicket(id, signal) { started(signal); return detail; },
    });
    const open = app.openReviewQueue();
    const signal = await reading;
    change(app);
    app.reviewQueueSync();
    assert.equal(signal.aborted, true);
    receive(row('late', { final_summary: 'Old detail', review_revision: 'old' }));
    await open;
    assert.equal(app.reviewQueueOpen, false);
    assert.equal(app.reviewQueueTicket, null);
  });
}
