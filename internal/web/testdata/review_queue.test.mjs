import assert from 'node:assert/strict';
import { test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraTickets } from '../ui/tickets.js';
import { kontoraReviewQueue } from '../ui/review_queue.js';
import { kontoraSources } from '../ui/sources.js';
import { scopedQueries } from './browser_queries.mjs';

const view = { plugin: 'reviews', id: 'outcomes', kind: 'human_review_queue', label: 'Review outcomes' };
const row = (id, fields = {}) => ({ id, status: 'human_review', can_control: true, ...fields });
const outcomeID = url => {
  const match = /^\/api\/tickets\/([^/]+)\/review-outcome$/.exec(url);
  assert.ok(match, `Expected a primary outcome request, got ${url}`);
  return decodeURIComponent(match[1]);
};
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
    ...kontoraTickets(), daemonConnected: true, _eventSource: { close() {} },
    isMobile: false, scopedBoardPlan: () => ({ query: { view: 'desktop' } }),
    readBoardQuery: async () => ({ review_ids: ids, first_outcome: ids.length ? outcome(ids[0]) : undefined }),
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
    async readBoardQuery(request) {
      requests.push(request);
      return { ...queries.board(request), first_outcome: outcome('review-0', { final_summary: 'First outcome' }) };
    },
    async readTicketJSON(url, signal, message, active, options) {
      const id = outcomeID(url);
      reads.push({ id, options });
      return row(id, { final_summary: `Current outcome ${id}`, review_revision: `fresh-${id}` });
    },
    ticketCanControl: () => true,
    async dispatchLifecycle(ticket, action) { writes.push({ id: ticket.id, action }); return { outcome: 'success' }; },
  });
  await app.openReviewQueue();
  assert.deepEqual(requests, [{ ...query, projection: 'review_ids', windows: [] }]);
  assert.equal(app.reviewQueueCount, 103);
  assert.equal(app.reviewQueueOutcome(), 'First outcome');
  assert.deepEqual(reads, []);
  records.clear();
  await app.reviewQueueComplete();
  assert.deepEqual(writes, [{ id: 'review-0', action: { id: 'review-complete', body: { review_revision: 'revision-review-0' } } }]);
  assert.equal(app.reviewQueueOutcome(), 'Current outcome review-1');
  assert.deepEqual(reads, [{ id: 'review-1', options: { cache: 'no-store' } }]);
  assert.equal(requests.length, 1);
});

test('Skip waits for one fresh outcome and Mark done posts that revision without another GET', async t => {
  const held = Promise.withResolvers();
  const reads = [], writes = [];
  t.mock.method(globalThis, 'fetch', async (url, { cache }) => {
    const id = outcomeID(url);
    reads.push({ id, cache });
    if (id === 'archived') await held.promise;
    return Response.json(outcome(id));
  });
  const app = connected(['one', 'archived', 'three', 'four'], {
    async dispatchLifecycle(ticket, action, { reviewedTicket }) {
      writes.push({ ticket, action });
      assert.equal(ticket, reviewedTicket);
      return { outcome: 'success' };
    },
  });
  await app.openReviewQueue();
  await setImmediate();
  assert.equal(app.reviewQueueOutcome(), 'Outcome one');
  assert.deepEqual(reads, []);
  const skip = app.reviewQueueSkip();
  assert.equal(app.reviewQueuePhase, 'loading-ticket');
  assert.equal(app.reviewQueueOutcome(), '');
  assert.equal(app.reviewQueueCanComplete(), false);
  assert.deepEqual(reads, [{ id: 'archived', cache: 'no-store' }]);
  app._touchTicket({ id: 'archived', source: 'other' });
  app._touchTicket({ id: 'unrelated' });
  held.resolve();
  await skip;
  assert.equal(app.reviewQueueOutcome(), 'Outcome archived');
  assert.deepEqual(writes, []);
  await app.reviewQueueComplete();
  assert.deepEqual(reads, ['archived', 'three'].map(id => ({ id, cache: 'no-store' })));
  assert.deepEqual(writes, [{ ticket: outcome('archived'),
    action: { id: 'review-complete', body: { review_revision: 'revision-archived' } } }]);
  assert.equal(app.reviewQueueOutcome(), 'Outcome three');
});

for (const [reason, first, change] of [
  ['no embedded outcome', undefined],
  ['a secondary namesake', outcome('one', { source: 'other' })],
  ['a server namesake', outcome('one', { source: 'server-studio' })],
  ['a different primary', outcome('two')],
  ['missing permissions', outcome('one', { can_control: undefined })],
  ['an intervening update', outcome('one'), app => app._touchTicket({ id: 'one' })],
  ['a replaced stream', outcome('one'), app => { app._eventSource = { close() {} }; }],
  ['a disconnect', outcome('one'), app => { app.daemonConnected = false; }],
  ['a configuration reload', outcome('one'), app => { app.configCache.revision = 2; }],
]) {
  test(`the first ticket needs a separate outcome read after ${reason}`, async () => {
    const app = connected([], {
      async readBoardQuery() {
        change?.(this);
        return { review_ids: ['one', 'two'], first_outcome: first };
      },
      async readTicketJSON(url) { return outcome(outcomeID(url), { final_summary: 'Fresh' }); },
    });
    await app.openReviewQueue();
    assert.equal(app.reviewQueueTicket.id, 'one');
    assert.equal(app.reviewQueueOutcome(), 'Fresh');
  });
}

test('Open ticket routes by ID and never supplies a partial outcome as ticket detail', async () => {
  const opened = [];
  const app = connected(['one'], { navigateDestination(route) { opened.push(route); } });
  await app.openReviewQueue();
  app.reviewQueueOpenTicket();
  assert.equal(app.reviewQueueOpen, false);
  assert.deepEqual(opened, [{ view: 'board', ticketId: 'one' }]);
});

for (const [reason, failure] of [
  ['a network error', () => { throw new Error('offline'); }],
  ['a secondary namesake', () => Response.json(outcome('two', { source: 'other' }))],
  ['another primary ticket', () => Response.json(outcome('one'))],
]) {
  test(`Skip never displays an outcome after ${reason}`, async t => {
    const app = connected(['one', 'two']);
    t.mock.method(globalThis, 'fetch', async () => failure());
    await app.openReviewQueue();
    await app.reviewQueueSkip();
    assert.equal(app.reviewQueueTicket, null);
    assert.equal(app.reviewQueueCanComplete(), false);
    assert.equal(app.reviewQueueCanRefresh(), true);
  });
}

for (const status of [401, 404, 503]) {
  test(`the outcome read after Skip handles HTTP ${status}`, async t => {
    const app = connected(['one', 'two']);
    let failed = true;
    t.mock.method(globalThis, 'fetch', async url => {
      const id = outcomeID(url);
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
  ['revision', { review_revision: undefined }], ['outcome', { final_summary: '' }],
  ['permissions', { can_control: false }], ['status', { status: 'done' }],
]) {
  test(`Mark done checks ${reason} for both embedded and separate outcomes`, async () => {
    const app = connected([], {
      async readBoardQuery() { return { review_ids: ['one', 'two'], first_outcome: outcome('one', fields) }; },
      async readTicketJSON(url) { return outcome(outcomeID(url), fields); },
    });
    await app.openReviewQueue();
    for (const id of ['one', 'two']) {
      assert.equal(app.reviewQueueTicket.id, id);
      assert.equal(app.reviewQueueCanComplete(), false);
      await app.reviewQueueComplete();
      await app.reviewQueueSkip();
    }
  });
}

test('a rejected revision requires an explicit refresh and a new Mark done', async () => {
  const writes = [];
  const app = connected(['one'], {
    async readTicketJSON(url) { return outcome(outcomeID(url), { review_revision: 'new', final_summary: 'Updated' }); },
    async dispatchLifecycle(ticket) {
      writes.push(ticket.review_revision);
      return { outcome: writes.length === 1 ? 'conflict' : 'success' };
    },
  });
  await app.openReviewQueue();
  await app.reviewQueueComplete();
  assert.equal(app.reviewQueueCanRefresh(), true);
  assert.equal(app.reviewQueueCanComplete(), false);
  assert.equal(app.reviewQueueOutcome(), 'Outcome one');
  await app.reviewQueueRefresh();
  assert.equal(app.reviewQueueOutcome(), 'Updated');
  assert.deepEqual(writes, ['revision-one']);
  await app.reviewQueueComplete();
  assert.deepEqual(writes, ['revision-one', 'new']);
  assert.equal(app.reviewQueuePhase, 'finished');
});

test('a foreground recheck cannot replay or clear an unconfirmed completion', async () => {
  const pending = Promise.withResolvers();
  let writes = 0;
  const app = connected(['one'], {
    dispatchLifecycle() { writes++; return pending.promise; },
    lifecycleReconcile() { assert.fail('Only explicit Refresh outcome can reconcile the request'); },
    readTicketJSON() { assert.fail('The unconfirmed outcome must stay visible'); },
  });
  await app.openReviewQueue();
  const writing = app.reviewQueueComplete();
  await app.reviewQueueRecheck();
  assert.equal(app.reviewQueuePhase, 'writing');
  pending.resolve({ outcome: 'uncertain' });
  await writing;
  await app.reviewQueueRecheck();
  assert.equal(app.reviewQueueCanComplete(), false);
  assert.equal(app.reviewQueueCanRefresh(), true);
  assert.equal(app.reviewQueueOutcome(), 'Outcome one');
  assert.equal(writes, 1);
});

test('a primary update during Skip prevents display and completion until the outcome is refreshed', async () => {
  const app = connected(['one', 'two'], {
    async readTicketJSON(url) {
      const id = outcomeID(url);
      this._touchTicket({ id });
      return outcome(id);
    },
  });
  await app.openReviewQueue();
  await app.reviewQueueSkip();
  assert.equal(app.reviewQueueTicket, null);
  assert.equal(app.reviewQueueCanRefresh(), true);
  assert.equal(app.reviewQueueCanComplete(), false);
});

test('phone review queue applies the board locale to contiguous ID groups and keeps their row order', async () => {
  const query = { view: 'phone-column', column: 'human_review', group_by: 'project', agent_pick: 'pi' };
  const requests = [], reads = [];
  const app = state({
    scopedBoardPlan: () => ({ query }),
    async readBoardQuery(request) {
      requests.push(request);
      return { review_ids: ['infra-2', 'infra-1', 'no-project'], first_outcome: outcome('infra-2'), groups: [
        { key: 'project:Infra', order: 0, count: 2 }, { key: 'project:', order: 0, count: 1 },
      ] };
    },
    async readTicketJSON(url) { const id = outcomeID(url); reads.push(id); return row(id); },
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

test('the paged fallback cannot turn a source-qualified ID into a secondary read', async () => {
  const app = connected([], {
    readBoardQuery: async ({ projection }) => projection ? { paged: true } : page([row('one'), row('other/two')]),
    readTicketJSON() { assert.fail('Invalid queue must not read any outcome'); },
  });
  await app.openReviewQueue();
  assert.equal(app.reviewQueuePhase, 'list-error');
  assert.equal(app.reviewQueueCount, 0);
});

test('oversized review queue restarts stale paging, then reads exact outcomes in a fixed primary-only order', async () => {
  const requests = [], reads = [];
  const snapshots = [{ paged: true }, page([row('discard')], 'stale'), stale(),
    page([row('first', { final_summary: 'Card summary' }), row('secondary', { source: 'team' }),
      outcome('remote', { source: 'server-studio' })], 'next'),
    page([row('second'), row('third')])];
  const app = state({
    async readBoardQuery(request) {
      requests.push(request);
      const snapshot = snapshots.shift();
      if (snapshot instanceof Error) throw snapshot;
      return snapshot;
    },
    async readTicketJSON(url) {
      const id = outcomeID(url);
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
      async readTicketJSON(url) { const id = outcomeID(url); reads.push(id); return row(id); },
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
    readTicketJSON() { assert.fail('Review queue must not open a secondary ticket'); },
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
  test(`review queue ignores a late outcome after ${reason}`, async () => {
    const { promise: reading, resolve: started } = Promise.withResolvers();
    const { promise: detail, resolve: receive } = Promise.withResolvers();
    const app = state({
      readBoardQuery: async () => ({ review_ids: ['late'], groups: [{ key: 'today', order: 1, count: 1 }] }),
      readTicketJSON(url, signal) { started(signal); return detail; },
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
