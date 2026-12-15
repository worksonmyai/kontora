import assert from 'node:assert/strict';
import { test } from 'node:test';
import { kontoraReviewQueue } from '../ui/review_queue.js';
import { kontoraSources } from '../ui/sources.js';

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

test('review queue restarts stale paging, then reads exact detail in a fixed primary-only order', async () => {
  const requests = [], reads = [];
  const snapshots = [page([row('discard')], 'stale'), stale(),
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
  assert.deepEqual(requests.map(({ windows, ...query }) => [query, windows]),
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
  assert.equal(requests.length, 4);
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
      async readBoardQuery({ windows: [window] }) {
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
      return page([row('team-member', { source: 'team' })]);
    },
    readExactTicket() { assert.fail('Review queue must not open a secondary ticket'); },
  });
  await app.openReviewQueue();
  assert.equal(app.reviewQueuePhase, 'finished');
  assert.equal(app.reviewQueueCount, 0);
});

test('review queue stops retrying after three paging conflicts', async () => {
  let starts = 0;
  const app = state({ async readBoardQuery({ windows: [window] }) {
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
      readBoardQuery: async () => page([row('late')]),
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
