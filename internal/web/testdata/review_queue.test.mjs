import assert from 'node:assert/strict';
import { test } from 'node:test';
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
