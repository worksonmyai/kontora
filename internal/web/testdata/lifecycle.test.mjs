import assert from 'node:assert/strict';
import test from 'node:test';
import { kontoraLifecycle } from '../ui/lifecycle.js';
import { kontoraReviewQueue } from '../ui/review_queue.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraDetail } from '../ui/detail.js';
import { kontoraTickets } from '../ui/tickets.js';
import { kontoraEpics } from '../ui/epics.js';
import { kontoraNotify } from '../ui/notify.js';
import { kontoraPalette } from '../ui/palette.js';
import { kontoraPaletteFilters } from '../ui/palette_filters.js';

const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r; }); return { promise, resolve }; };
async function until(predicate) {
  for (let n = 0; n < 100; n++) { if (predicate()) return; await Promise.resolve(); }
  assert.ok(predicate(), 'expected asynchronous work to start');
}
function app(extra = {}) {
  return Object.assign({}, kontoraSources(), kontoraTickets(), kontoraDetail(), kontoraEpics(), kontoraLifecycle(), {
    tickets: [{ id: 'a', status: 'paused', kontora: true, stage: 'code', attempt: 2 }, { id: 'b', status: 'paused', kontora: true }],
    selectedTicket: null, selectedEpic: null, configCache: { custom_statuses: ['waiting_external'] },
    _editorSaves: {}, _editorAckVersions: Object.create(null), plannotatorInFlight: {}, editing: false,
    _ticketDetailSeq: 0, _navigationSeq: 0, _selectedTicketUpdateSeq: 0, scheduleBoardFlush() {},
    recomputeBoard() {}, showToast(message) { this.toast = message; }, applyTicketUpdate(t) { this._touchTicket(t); const i = this.tickets.findIndex(x => x.id === t.id); if (i >= 0) this.tickets[i] = t; },
    needsInitModal: () => false,
    boardEntry: t => t, ...extra,
  });
}

test('destinations are configured, not inferred from observed board columns', () => {
  const a = app();
  a.tickets.push({ id: 'unknown', status: 'alien', execution_active: true });
  const destinations = a.lifecycleDestinations('a');
  assert.deepEqual(destinations.map(d => [d.status, d.statusLabel, d.label]), [
    ['open', 'Open', 'Set status to Open'],
    ['todo', 'Queued', 'Set status to Queued'],
    ['human_review', 'Human review', 'Set status to Human review'],
    ['done', 'Done', 'Set status to Done'],
    ['cancelled', 'Cancelled', 'Set status to Cancelled'],
    ['waiting_external', 'Waiting external', 'Set status to Waiting external'],
  ]);
  assert.equal(destinations.find(d => d.status === 'open').id, 'move:open');
  assert.equal(a.lifecycleDestinations({ source: 'secondary', id: 'a' }).length, 0);
});

test('wait authority limits move destinations even after release queues a continuation', () => {
  for (const [status, wait, destinations] of [
    ['paused', { id: 'wait-1' }, ['cancelled']],
    ['todo', undefined, ['paused', 'cancelled']],
  ]) {
    const a = app();
    const t = Object.assign(a.tickets[0], { status, graph_execution: { wait_authority: true, wait } });
    assert.deepEqual(a.lifecycleDestinations('a').map(d => d.status), destinations);
    assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'move:done')), false);
    assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'start')), false);
    assert.deepEqual(a.lifecycleActions('a'), []);
  }
});

test('graph ends offer restart but not retry or Plannotator review', () => {
  const a = app();
  const t = Object.assign(a.tickets[0], { graph_definition: {}, graph_execution: { at_end: true } });
  assert.deepEqual(a.lifecycleActions('a'), []);
  assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'retry')), false);
  assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'move:todo')), false);
  assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'workflow-restart')), true);
  t.status = 'human_review';
  assert.equal(a._lifecycleAllowed(t, a.lifecycleCommand('a', 'review')), false);
  assert.equal(a._lifecycleAllowed({ ...t, graph_definition: null, graph_execution: null }, a.lifecycleCommand('a', 'review')), true);
});

test('secondary status moves update only the source-qualified ticket', async () => {
  const a = app();
  const remote = { id: 'a', source: 'other', status: 'human_review', can_control: false, move_statuses: ['open', 'done', 'cancelled'] };
  a.secondaryTickets = [remote];
  a.applyTicketUpdate = t => a.applySecondaryUpdate(t);
  const calls = [];
  const oldFetch = globalThis.fetch;
  globalThis.fetch = async (url, options) => {
    calls.push([url, JSON.parse(options.body)]);
    return { ok: true, json: async () => ({ ...remote, status: 'done' }) };
  };
  try {
    assert.deepEqual(a.lifecycleDestinations(remote).map(d => d.status), remote.move_statuses);
    for (const command of ['move:todo', 'move:paused', 'run', 'retry', 'cancel', 'archive']) {
      assert.equal((await a.dispatchLifecycle(remote, command)).outcome, 'refused', command);
    }
    assert.equal((await a.moveTask('other/a', 'done')).outcome, 'success');
    assert.deepEqual(calls, [['/api/sources/other/tickets/a/move', { status: 'done' }]]);
    assert.equal(a.secondaryTickets[0].status, 'done');
    assert.equal(a.tickets[0].status, 'paused');
  } finally { globalThis.fetch = oldFetch; }
});

function serverApp(fields = {}) {
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
  const ticket = { id: 'a', source: server.id, status: 'open', kontora: true, can_control: true, ...fields };
  const a = app({ ticketSources: [server], secondaryTickets: [ticket],
    _ownerConfigs: { [server.id]: { custom_statuses: ['studio_only'] } },
    applyTicketUpdate: kontoraTickets().applyTicketUpdate, isCollapsed: () => false,
  });
  a.selectedTicket = a.tickets[0];
  return { a, ticket, server };
}

test('server actions and pending commands leave the selected local namesake alone', async t => {
  const { a, ticket } = serverApp({ status: 'in_progress' });
  const local = a.selectedTicket;
  const wait = deferred();
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    requests.push([url, options.body]);
    await wait.promise;
    const status = url.endsWith('/pause') ? 'paused' : url.endsWith('/retry') ? 'todo' : JSON.parse(options.body).status;
    return Response.json({ ...ticket, status });
  });
  const pending = a.dispatchLifecycle(ticket, 'pause');
  assert.equal(a.lifecycleBusy('server-studio/a'), true);
  assert.equal(a.lifecycleBusy('a'), false);
  wait.resolve();
  assert.equal((await pending).outcome, 'success');
  assert.equal(a.secondaryTickets[0].status, 'paused');
  a.plannotatorInFlight.a = 'local review';
  assert.equal((await a.dispatchLifecycle('server-studio/a', 'retry')).outcome, 'success');
  assert.equal((await a.moveTask('server-studio/a', 'waiting_external')).outcome, 'refused');
  assert.equal((await a.moveTask('server-studio/a', 'studio_only')).outcome, 'success');
  assert.deepEqual(requests, [
    ['/api/servers/server-studio/tickets/a/pause', undefined],
    ['/api/servers/server-studio/tickets/a/retry', undefined],
    ['/api/servers/server-studio/tickets/a/move', '{"status":"studio_only"}'],
  ]);
  assert.equal(a.secondaryTickets[0].status, 'studio_only');
  assert.equal(a.tickets[0], local);
  assert.equal(a.selectedTicket, local);
  assert.equal(local.status, 'paused');
});

test('palette drill-down and scheduling keep the server key through submission', async t => {
  const { a, ticket } = serverApp({ scheduled_at: '2098-01-02T03:04:05Z' });
  Object.assign(a, kontoraPalette(), { closePalette() {}, scheduleChip() { return null; }, scheduleLabel() { return ''; } });
  const rows = [a._paletteDrillRow(ticket), a._paletteScheduleDrillRow(ticket),
    a._paletteScheduleRow(ticket, { key: 'later' }), ...a._paletteScheduleAlsoRows(ticket)];
  for (const row of rows) assert.equal(row.ticketId, 'server-studio/a', row.id);
  const request = t.mock.method(globalThis, 'fetch', async () => Response.json({ ...ticket, scheduled_at: '' }));
  await a._paletteRunSchedule(rows.find(row => row.kind === 'scheduleclear'));
  assert.deepEqual(request.mock.calls.map(call => call.arguments[0]), ['/api/servers/server-studio/tickets/a/schedule']);
});

test('server commands exclude local tools, bulk actions and offline writes', async t => {
  const { a, ticket, server } = serverApp({ status: 'human_review', can_annotate: true, review_revision: 'review', stage: 'code', stages: ['code'] });
  assert.equal(a.canSkipStage({ ...ticket, stages: ['code', 'publish'] }), true);
  const requests = t.mock.method(globalThis, 'fetch', async () => Response.json(ticket));
  for (const id of ['review', 'annotate', 'move:done', 'skip', 'restore', 'workflow-restart']) {
    assert.equal(a._lifecycleAllowed(ticket, a.lifecycleCommand(ticket, id)), false, id);
  }
  assert.equal((await a.dispatchLifecycle(ticket, 'move:done', { isOwner: () => true })).outcome, 'refused');
  a.lifecycleDraftBarrier = async () => { server.available = false; return true; };
  assert.equal((await a.dispatchLifecycle(ticket, 'retry')).outcome, 'obsolete');
  assert.deepEqual(a.lifecycleDestinations(ticket), []);
  assert.deepEqual(a.lifecycleActions(ticket), []);
  assert.equal((await a.dispatchLifecycle(ticket, 'move:done')).outcome, 'refused');
  assert.equal(requests.mock.callCount(), 0);
});

const studioPath = '/api/servers/server-studio/tickets/a';
const node = { node: 'review', preview_token: 'token' };

test('server restart, archive, restore and delete run on the server and name it', async t => {
  const graph = { status: 'paused', graph_definition: { nodes: [] }, graph_execution: { at_end: true } };
  for (const [id, fields, request, sent, reply, toast] of [
    ['workflow-restart', graph, {}, ['POST', '/workflow-restart', undefined], { status: 'todo' }],
    ['workflow-restart-from', graph, { body: node }, ['POST', '/workflow-restart-from', JSON.stringify(node)], { status: 'todo' }, 'Studio · a: Restarted from review'],
    ['archive', { status: 'done' }, { confirmed: true, note: 'old' }, ['POST', '/archive', '{"note":"old"}'], { status: 'archived' }],
    ['restore', { status: 'archived' }, {}, ['POST', '/restore', undefined], { status: 'done' }, 'Studio · a restored'],
    ['delete', { status: 'open' }, { confirmed: true }, ['DELETE', '', undefined], null],
  ]) {
    await t.test(id, async t => {
      const { a, ticket, server } = serverApp(fields);
      const local = a.selectedTicket;
      const requests = [];
      t.mock.method(globalThis, 'fetch', async (url, options) => {
        requests.push([options.method, url, options.body]);
        if (id === 'delete') assert.equal(options.headers['X-Kontora-Confirm'], 'delete-ticket-file');
        return reply ? Response.json({ ...ticket, ...reply }) : new Response(null, { status: 204 });
      });
      const folder = { ...ticket, source: 'secondary', can_control: false };
      assert.equal(a._lifecycleAllowed(folder, a.lifecycleCommand(folder, { id, ...request })), false);
      server.available = false;
      assert.equal(a._lifecycleAllowed(ticket, a.lifecycleCommand(ticket, { id, ...request })), false);
      server.available = true;
      assert.equal((await a.dispatchLifecycle(ticket, { id, ...request })).outcome, 'success');
      assert.deepEqual(requests, [[sent[0], studioPath + sent[1], sent[2]]]);
      assert.equal(a.secondaryTickets[0]?.status, reply?.status);
      assert.equal(a.toast, toast);
      assert.equal(a.tickets[0], local);
      assert.equal(a.selectedTicket, local);
    });
  }
});

test('an older server refuses a new action without leaving its result unknown', async t => {
  const { a, ticket } = serverApp({ status: 'done' });
  const error = 'Studio does not support this yet. Upgrade Kontora on Studio.';
  t.mock.method(globalThis, 'fetch', async () => Response.json({ error }, { status: 501, headers: { 'X-Kontora-Not-Sent': '1' } }));
  assert.equal((await a.dispatchLifecycle(ticket, { id: 'archive', confirmed: true })).outcome, 'failed');
  assert.equal(a.error, error);
  assert.equal(a.lifecycleNeedsReconciliation(ticket), false);
  assert.equal(a.secondaryTickets[0].status, 'done');
});

test('a server wait is released on its server, and the command says where to run it', async t => {
  const { a, ticket } = serverApp(humanWait());
  Object.assign(a, { currentView: 'board', selectedTicket: { ...ticket }, reloadTicketDetail: async () => ({ ok: true }) });
  const band = a.workflowReleaseBand();
  assert.equal(band.machine, 'Studio');
  assert.match(band.command, /^kontora release a --execution-id exec /);
  assert.match(a.workflowReleaseInstructions(ticket), /^On Studio, run: kontora release a /);
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    const { request_id, reason } = JSON.parse(options.body);
    requests.push([url, reason]);
    return requests.length > 1 ? Response.json({ error: 'Changed' }, { status: 409 }) : Response.json({ id: 'receipt', request_id });
  });
  await a.releaseWorkflowWait(a.workflowReleaseForm(), 'Checked');
  assert.deepEqual(requests, [[studioPath + '/workflow-release', 'Checked']]);
  assert.equal(a.workflowReleaseState().outcome, 'accepted');
  assert.equal(a.workflowReleaseForm(), '');
  a.secondaryTickets[0] = a.selectedTicket = { ...ticket, ...humanWait(2) };
  await a.releaseWorkflowWait(a.workflowReleaseForm(), 'Checked');
  assert.equal(a.workflowReleaseBand().meta, '409 from Studio');
});

for (const reply of ['not sent', 'receipt', 'none']) test(`a server release waits longer than the board does: ${reply}`, async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { a, ticket } = serverApp(humanWait());
  Object.assign(a, { currentView: 'board', selectedTicket: { ...ticket }, reloadTicketDetail: async () => ({ ok: true }) });
  const response = deferred();
  let sent;
  t.mock.method(globalThis, 'fetch', async (_url, options) => { sent = JSON.parse(options.body); return response.promise; });
  const release = a.releaseWorkflowWait(a.workflowReleaseForm(), 'Checked');
  await until(() => sent);
  t.mock.timers.tick(90_000);
  await Promise.resolve();
  assert.equal(a.workflowReleaseState().outcome, 'pending');
  if (reply === 'not sent') response.resolve(Response.json({ error: 'studio did not answer in time' }, { status: 502, headers: { 'X-Kontora-Not-Sent': '1' } }));
  else if (reply === 'receipt') response.resolve(Response.json({ id: 'receipt', request_id: sent.request_id }));
  else t.mock.timers.tick(10_000);
  await release;
  assert.equal(a.workflowReleaseState().outcome, { 'not sent': 'failed', receipt: 'accepted', none: 'uncertain' }[reply]);
  assert.equal(!!a.workflowReleaseForm(), reply === 'not sent');
});

const studioOutcome = { source: 'server-studio', id: 'a', status: 'human_review', can_control: true,
  title: 'Review on Studio', final_summary: 'First outcome', review_revision: 'first' };

function studioReview() {
  const { a, ticket, server } = serverApp({ ...studioOutcome, review_revision: 'detail' });
  Object.assign(a, kontoraReviewQueue(), { currentView: 'board', selectedTicket: { ...ticket },
    rememberDialogTrigger() {}, reconcileOutput() {}, readBoardQuery() { assert.fail('Individual review must not load a queue'); } });
  return { a, ticket, server };
}

test('server review allows a Done drop only to open the review dialog', async t => {
  const { a, ticket } = studioReview();
  const request = t.mock.method(globalThis, 'fetch', async () => Response.json(ticket));
  const key = a.ticketKey(ticket);
  const command = { id: 'review-complete', body: { review_revision: ticket.review_revision } };
  assert.ok(a.lifecycleDestinations(ticket).some(c => c.status === 'open'));
  assert.ok(!a.ticketMoves(ticket).some(c => c.status === 'done'));
  assert.ok(a._lifecycleMoveStatuses(ticket, { allowReviewDialog: true }).includes('done'));
  assert.equal((await a.moveTask(key, 'done')).outcome, 'refused');
  assert.equal((await a.dispatchLifecycle(key, command)).outcome, 'refused');
  assert.equal((await a.dispatchLifecycle(key, command, { reviewedTicket: ticket, isOwner: () => true })).outcome, 'refused');
  assert.equal((await a.dispatchLifecycle(key, command, { reviewedTicket: studioOutcome })).outcome, 'refused');
  // The card can lag behind a more recent detail read.
  ticket.status = 'open';
  assert.equal((await a.moveTask(key, 'done')).outcome, 'refused');
  assert.equal(request.mock.callCount(), 0);
});

test('individual review posts only the inspected server revision and requires another review after a conflict', async t => {
  const { a, ticket } = studioReview();
  const local = a.tickets[0];
  let outcome = studioOutcome;
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    requests.push([url, options.body ? JSON.parse(options.body) : options.cache]);
    if (!options.method) return Response.json(outcome);
    if (JSON.parse(options.body).review_revision !== outcome.review_revision) return Response.json({ error: 'Changed' }, { status: 409 });
    return Response.json({ ...ticket, status: 'done' });
  });
  await a.openServerReview();
  assert.equal(a.reviewQueueTitle(), 'Review on Studio');
  assert.equal(a.reviewQueueOutcome(), 'First outcome');
  assert.equal(a.reviewQueueCount, 0);
  assert.equal(a.reviewQueueCanComplete(), true);
  await a.reviewQueueSkip();
  await a.reviewQueueOpenTicket();
  outcome = { ...studioOutcome, final_summary: 'Second outcome', review_revision: 'second' };
  a.applyTicketUpdate({ ...ticket, ...outcome });
  await a.reviewQueueRecheck();
  assert.equal(a.reviewQueueOutcome(), 'First outcome');
  await a.reviewQueueComplete();
  assert.match(a.reviewQueueErrorMessage(), /stale/i);
  assert.equal(a.reviewQueueCanComplete(), false);
  assert.equal(a.reviewQueueCanRefresh(), true);
  await a.reviewQueueComplete();
  await a.reviewQueueRefresh();
  assert.equal(a.reviewQueueOutcome(), 'Second outcome');
  assert.equal(a.reviewQueueCanComplete(), true);
  assert.equal(requests.length, 3);
  await a.reviewQueueComplete();
  assert.deepEqual(requests, [
    [studioPath + '/review-outcome', 'no-store'], [studioPath + '/review-complete', { review_revision: 'first' }],
    [studioPath + '/review-outcome', 'no-store'], [studioPath + '/review-complete', { review_revision: 'second' }],
  ]);
  assert.equal(a.reviewQueueOpen, false);
  assert.equal(a.selectedTicket.status, 'done');
  assert.equal(a.tickets[0], local);
  assert.equal(a.error, undefined);
});

test('uncertain server completion checks only the exact ticket and never replays', async t => {
  for (const mode of ['confirmed', 'unchanged', 'wrong source', 'lost acknowledgement']) await t.test(mode, async t => {
    const { a, ticket } = studioReview();
    const requests = [];
    let verified = mode !== 'wrong source';
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      requests.push([options.method || 'GET', url]);
      if (url.endsWith('/review-outcome')) return Response.json(studioOutcome);
      if (options.method === 'POST') {
        if (mode === 'lost acknowledgement') throw new Error('Connection lost');
        return Response.json({ id: ticket.id, status: 'done' }); // The local namesake cannot confirm the write.
      }
      return Response.json({ ...ticket, source: verified ? ticket.source : 'server-linux',
        status: mode === 'unchanged' ? 'human_review' : 'done' });
    });
    await a.openServerReview();
    await a.reviewQueueComplete();
    assert.deepEqual(requests, [['GET', studioPath + '/review-outcome'], ['POST', studioPath + '/review-complete'], ['GET', studioPath]]);
    assert.equal(a.lifecycleNeedsReconciliation(ticket), !verified);
    assert.equal(a.lifecycleNeedsReconciliation('a'), false);
    assert.equal(a.reviewQueueCanComplete(), false);
    if (!verified || mode === 'unchanged') {
      assert.match(a.reviewQueueErrorMessage(), /unconfirmed/i);
      await a.reviewQueueComplete();
      verified = true;
      await a.reviewQueueRefresh();
      assert.deepEqual(requests.slice(3), [['GET', mode === 'unchanged' ? studioPath + '/review-outcome' : studioPath]]);
    }
    assert.equal(a.reviewQueueOpen, mode === 'unchanged');
    assert.equal(a.selectedTicket.status, mode === 'unchanged' ? 'human_review' : 'done');
    assert.equal(a.tickets[0].status, 'paused');
    assert.equal(a.error, undefined);
  });
});

test('an individual review ignores late responses and stops unsent writes when the detail owner changes', async t => {
  for (const phase of ['reading', 'saving', 'writing']) await t.test(phase, async t => {
    const { a } = studioReview();
    const wait = deferred();
    let writes = 0;
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      if (options.method === 'POST') {
        writes++;
        await wait.promise;
        return Response.json({ error: 'Changed' }, { status: 409 });
      }
      if (phase === 'reading') await wait.promise;
      return Response.json(studioOutcome);
    });
    const opening = a.openServerReview();
    let pending = opening;
    if (phase !== 'reading') {
      await opening;
      if (phase === 'saving') a.lifecycleDraftBarrier = () => wait.promise;
      pending = a.reviewQueueComplete();
      if (phase === 'writing') await until(() => writes === 1);
    }
    a.selectedTicket = a.tickets[0];
    a.reviewQueueSync();
    a.error = 'Local error';
    wait.resolve(true);
    await pending;
    assert.equal(a.reviewQueueOpen, false);
    assert.equal(a.reviewQueueTicket, null);
    assert.equal(a.error, 'Local error');
    assert.equal(writes, phase === 'writing' ? 1 : 0);
  });
});

test('server review rejects invalid outcomes and changes in availability', async t => {
  for (const fields of [{ source: undefined }, { source: 'server-linux' }, { id: 'b' }, { can_control: false },
    { review_revision: ' ' }, { final_summary: '' }, { status: 'done' }]) {
    const { a } = studioReview();
    a.readTicketJSON = async () => ({ ...studioOutcome, ...fields });
    await a.openServerReview();
    assert.equal(a.reviewQueueCanComplete(), false, JSON.stringify(fields));
    if ('source' in fields || 'id' in fields) assert.equal(a.reviewQueueTicket, null);
  }
  const { a, server } = studioReview();
  const request = t.mock.method(globalThis, 'fetch', async () => Response.json(studioOutcome));
  await a.openServerReview();
  a.lifecycleDraftBarrier = async () => { server.available = false; return true; };
  await a.reviewQueueComplete();
  assert.equal(a.reviewQueueCanComplete(), false);
  assert.match(a.reviewQueueErrorMessage(), /offline/);
  assert.equal(request.mock.callCount(), 1);
});

test('an uncertain server run reads only the owner and never repeats the write', async t => {
  for (const mode of ['lost', 'gateway', 'local acknowledgement', 'wrong ticket', 'wrong owner on refresh']) await t.test(mode, async t => {
    const { a, ticket } = serverApp();
    const local = a.selectedTicket;
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method || 'GET', url]);
      if (options.method === 'POST') {
        if (mode === 'gateway') return Response.json({ error: 'Connection lost' }, { status: 502 });
        if (mode === 'local acknowledgement') return Response.json({ ...local, status: 'done' });
        if (mode === 'wrong ticket') return Response.json({ ...ticket, id: 'b', status: 'done' });
        throw new Error('Connection lost');
      }
      assert.equal(options.cache, 'no-store');
      return Response.json({ ...ticket, status: 'todo', source: mode === 'wrong owner on refresh' ? 'server-linux' : ticket.source });
    });
    const result = await a.dispatchLifecycle(ticket, 'queue-saved');
    assert.equal(result.outcome, 'uncertain');
    const blocked = mode === 'wrong owner on refresh';
    assert.equal(result.resolution, blocked ? 'refresh-required' : 'review-required');
    assert.equal(a.lifecycleNeedsReconciliation(ticket), blocked);
    if (blocked) assert.equal((await a.dispatchLifecycle(ticket, 'queue-saved')).outcome, 'blocked');
    assert.deepEqual(calls, [['POST', '/api/servers/server-studio/tickets/a/run'], ['GET', '/api/servers/server-studio/tickets/a']]);
    assert.equal(a.lifecycleNeedsReconciliation(local), false);
    assert.equal(a.selectedTicket, local);
    assert.equal(a.tickets[0], local);
    assert.equal(a.secondaryTickets[0].status, blocked ? 'open' : 'todo');
    assert.equal(a.secondaryTickets.length, 1);
  });
});

test('a server write that was not sent fails without a check of the owner', async t => {
  const { a, ticket } = serverApp();
  const request = t.mock.method(globalThis, 'fetch', async () =>
    Response.json({ error: 'Connection refused by studio' }, { status: 502, headers: { 'X-Kontora-Not-Sent': '1' } }));
  const result = await a.dispatchLifecycle(ticket, 'queue-saved');
  assert.equal(result.outcome, 'failed');
  assert.equal(a.error, 'Connection refused by studio');
  assert.equal(a.lifecycleNeedsReconciliation(ticket), false);
  assert.equal(request.mock.callCount(), 1);
});

test('lifecycle labels distinguish immediate runs, setup, and the retry stage', () => {
  for (const [fields, needsSetup, id, label] of [
    [{ status: 'todo' }, false, 'start', 'Run'],
    [{ status: 'open' }, true, 'start', 'Run…'],
    [{ kind: 'epic' }, true, 'start', 'Start epic…'],
    [{ stage: 'review' }, false, 'retry', 'Run again from review'],
    [{ stage: 'approval', graph_execution: { wait: { id: 'wait-1', phase: 'pending', disarmed: true } } }, false, 'retry', 'Rearm wait'],
    [{ stage: 'work', graph_execution: { wait: { id: 'wait-1', phase: 'ready', disarmed: true } } }, false, 'retry', 'Resume visit'],
    [{ stage: '' }, false, 'retry', 'Run again'],
    [{ kontora: false }, true, 'initialize', 'Set up and run…'],
  ]) {
    const a = app({ needsInitModal: () => needsSetup });
    Object.assign(a.tickets[0], fields);
    assert.equal(a.lifecycleCommand('a', id).label, label);
  }
});

test('Paused destinations require running execution or workflow wait authority', async () => {
  const cases = [
    ...['open', 'todo', 'human_review', 'paused', 'done', 'cancelled', 'waiting_external'].map(status => [{ status }, false]),
    [{ status: 'in_progress' }, true],
    [{ status: 'waiting_external', execution_active: true }, true],
    [{ status: 'paused', graph_execution: { wait: { id: 'wait-1' } } }, true],
  ];
  for (const [fields, canPause] of cases) {
    const a = app(); let moves = 0;
    a.tickets[0] = { ...a.tickets[0], ...fields };
    a._moveTaskTransport = async () => { moves++; return { outcome: 'success' }; };
    const canMove = canPause && fields.status !== 'paused';
    const label = JSON.stringify(fields);
    assert.equal(a.lifecycleDestinations('a').some(d => d.status === 'paused'), canMove, label);
    assert.equal(!!a._lifecycleAllowed(a.tickets[0], a.lifecycleCommand('a', 'pause')), canPause, label);
    assert.equal((await a.dispatchLifecycle('a', 'move:paused')).outcome, canMove ? 'success' : 'refused', label);
    assert.equal(moves, canMove ? 1 : 0, label);
  }
});

test('paused to Open is one move and preserves execution fields', async () => {
  const a = app(); const calls = [];
  const oldFetch = globalThis.fetch;
  globalThis.fetch = async (url, options) => { calls.push([url, JSON.parse(options.body)]); return { ok: true, json: async () => ({ ...a.tickets[0], status: 'open', stage: 'code', attempt: 2 }) }; };
  try {
    assert.equal((await a.moveTask('a', 'open')).outcome, 'success');
    assert.deepEqual(calls, [['/api/tickets/a/move', { status: 'open' }]]);
    assert.equal(a.tickets[0].attempt, 2);
  } finally { globalThis.fetch = oldFetch; }
});

test('same-ticket conflict is refused while another ticket remains usable', async () => {
  const a = app(); const wait = deferred();
  a.lifecycleDraftBarrier = key => key === 'a' ? wait.promise : Promise.resolve(true);
  a._lifecyclePost = async () => ({ outcome: 'success' });
  const first = a.dispatchLifecycle('a', 'retry');
  assert.equal(a.lifecycleBusy('a'), true);
  assert.equal((await a.dispatchLifecycle('a', 'pause')).outcome, 'busy');
  assert.equal((await a.dispatchLifecycle('b', 'retry')).outcome, 'success');
  wait.resolve(true); assert.equal((await first).outcome, 'success');
  assert.equal(a.lifecycleBusy('a'), false);
});

test('failed saves block execution and changed state invalidates captured commands', async () => {
  for (const kind of ['failure', 'status', 'ownership', 'claim', 'stage']) {
    const a = app(); let posted = false;
    a._lifecyclePost = async () => { posted = true; return { outcome: 'success' }; };
    a.lifecycleDraftBarrier = async () => {
      if (kind === 'status') a.tickets[0].status = 'done';
      if (kind === 'ownership') a.tickets[0].can_control = false;
      if (kind === 'claim') a.tickets[0].claimed_by = 'another-daemon';
      if (kind === 'stage') a.tickets[0].stage = 'review';
      return kind !== 'failure';
    };
    const result = await a.dispatchLifecycle('a', a.lifecycleCommand('a', 'retry'));
    assert.equal(result.outcome, kind === 'failure' ? 'save-failed' : 'obsolete', kind);
    assert.equal(posted, false, kind);
    if (kind === 'failure') {
      assert.equal(a.error, 'Latest ticket changes have not been saved successfully.');
      assert.equal(result.error, a.error);
    }
  }
});

function humanWait(revision = 1) {
  const node = 'operator', execution = 'exec', visit = 'exec.' + revision;
  return { id: 'a', status: 'paused', graph_execution: {
    execution_id: execution, revision, visit_id: visit, current_node: node,
    wait: { id: 'wait-' + revision, kind: 'human', phase: 'pending', execution_id: execution, visit_id: visit, node_id: node },
  } };
}

test('release does not send after the inspected wait, permission or detail owner changes', async () => {
  const fetchBefore = globalThis.fetch;
  let posts = 0;
  globalThis.fetch = async () => { posts++; throw new Error('unexpected POST'); };
  try {
    for (const change of ['wait', 'permission', 'reopen', 'navigation', 'failed draft']) {
      const a = app(), save = deferred();
      a.tickets[0] = a.selectedTicket = humanWait();
      a.lifecycleDraftBarrier = () => save.promise;
      const release = a.releaseWorkflowWait(a.workflowReleaseForm(), 'Continue');
      assert.equal(a.lifecycleBusy('a'), true);
      if (change === 'wait') a.tickets[0] = a.selectedTicket = humanWait(2);
      if (change === 'permission') a.tickets[0] = { ...a.tickets[0], can_control: false };
      if (change === 'reopen') a._ticketDetailSeq++;
      if (change === 'navigation') a._navigationSeq++;
      save.resolve(change !== 'failed draft');
      await release;
      assert.equal(a.lifecycleBusy('a'), false, change);
    }
    assert.equal(posts, 0);
  } finally { globalThis.fetch = fetchBefore; }
});

test('only inspected live human waits with safe revisions can be released', () => {
  for (const [mutate, allowed] of [
    [() => {}, true],
    [t => { t.graph_execution.revision = Number.MAX_SAFE_INTEGER + 1; }, false],
    [t => { t.graph_execution.wait.kind = 'deployment'; }, false],
    [t => { t.graph_execution.wait.kind = 'timer'; }, false],
    [t => { t.graph_execution.wait.disarmed = true; }, false],
    [t => { t.graph_execution.wait.phase = 'recovery'; }, false],
    [t => { t.graph_execution.wait.visit_id = 'other'; }, false],
    [t => { t.status = 'archived'; }, false],
    [t => { t.source = 'secondary'; }, false],
    [t => { t.invocation_id = 'running'; }, false],
    [t => { t._graphDetailPending = true; }, false],
  ]) {
    const ticket = humanWait();
    mutate(ticket);
    const a = app({ selectedTicket: ticket, tickets: [ticket] });
    assert.equal(!!a.workflowReleaseForm(), allowed, JSON.stringify(ticket));
  }
});

test('release receipts never replace ticket state and lost replies reconcile by request ID', async () => {
  const fetchBefore = globalThis.fetch;
  try {
    for (const outcome of ['accepted', 'conflict', 'not sent', 'lost', 'lost with receipt']) {
      const t = humanWait();
      const a = app({ tickets: [t], selectedTicket: t });
      let sent, reloads = 0;
      a.applyTicketUpdate = () => assert.fail('receipt is not a ticket projection');
      a.reloadTicketDetail = async () => {
        reloads++;
        if (outcome === 'lost with receipt') {
          const { wait, ...execution } = t.graph_execution;
          a.tickets[0] = a.selectedTicket = { ...t, graph_execution: { ...execution, revision: 2, wait_history: [
            { ...wait, receipt: { id: 'r', request_id: sent.request_id } },
          ] } };
          a._reconcileWorkflowReleaseReceipts(a.selectedTicket);
        }
        return { ok: true };
      };
      globalThis.fetch = async (url, options) => {
        assert.equal(url, '/api/tickets/a/workflow-release');
        assert.equal(sent, undefined, 'never resend automatically');
        sent = JSON.parse(options.body);
        if (outcome === 'accepted') return { ok: true, json: async () => ({ id: 'r', request_id: sent.request_id }) };
        if (outcome === 'not sent') return Response.json({ error: 'Connection refused by studio' }, { status: 502, headers: { 'X-Kontora-Not-Sent': '1' } });
        if (outcome === 'conflict') return { ok: false, status: 409, json: async () => ({ error: 'stale wait' }) };
        throw new Error('link dropped');
      };
      await a.releaseWorkflowWait(a.workflowReleaseForm(), ' Continue ');
      assert.deepEqual(sent, { execution_id: 'exec', wait_id: 'wait-1', revision: 1, request_id: a.workflowReleaseState().requestID, reason: 'Continue' });
      assert.ok(sent.request_id);
      assert.equal(reloads, 1);
      const [message] = a.workflowReleaseMessages();
      if (outcome === 'not sent') {
        assert.equal(message, 'Connection refused by studio');
        assert.ok(a.workflowReleaseForm(), 'a refused release can be sent again');
        sent = undefined;
        continue;
      }
      assert.equal(a.workflowReleaseForm(), '');
      if (outcome === 'accepted' || outcome === 'lost with receipt') assert.match(message, /^Release accepted/);
      if (outcome === 'accepted') assert.equal(a.selectedTicket.graph_execution.wait.id, 'wait-1');
      if (outcome === 'lost') {
        assert.equal(message, `Release acceptance is unknown. Request ID: ${sent.request_id}. Refresh wait details to look for a matching receipt. A missing receipt does not mean the release failed. Do not submit a new release for this wait.`);
      }
      if (outcome === 'conflict') {
        assert.match(message, /Refresh and inspect/);
        await a.workflowRefreshRelease();
        assert.ok(a.workflowReleaseForm());
      }
    }
  } finally { globalThis.fetch = fetchBefore; }
});

for (const stall of ['headers', 'receipt body', 'conflict body']) {
  test(`a release with stalled ${stall} unlocks the ticket and keeps the request ID`, async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const ticket = humanWait(), refresh = deferred(), stalled = deferred();
    const a = app({ tickets: [ticket], selectedTicket: ticket, reloadTicketDetail: () => refresh.promise });
    let sent, signal, readingBody = false;
    t.mock.method(globalThis, 'fetch', async (_url, options) => {
      assert.equal(sent, undefined, 'never resend automatically');
      sent = JSON.parse(options.body);
      signal = options.signal;
      if (stall === 'headers') return stalled.promise;
      return { ok: stall === 'receipt body', status: 409, json() { readingBody = true; return stalled.promise; } };
    });
    const release = a.releaseWorkflowWait(a.workflowReleaseForm(), 'Continue');
    await until(() => stall === 'headers' ? sent : readingBody);
    assert.equal(a.lifecycleBusy('a'), true);
    t.mock.timers.tick(10_000);
    await until(() => !a.lifecycleBusy('a'));
    assert.equal(signal.aborted, true);
    assert.equal(a.workflowReleaseState().outcome, 'uncertain');
    assert.match(a.workflowReleaseMessages()[0], new RegExp(sent.request_id));
    assert.equal(a.workflowReleaseForm(), '');
    assert.equal(a.workflowCanRefreshRelease(), true);
    refresh.resolve({ ok: true });
    await release;
  });
}

test('release receipts stay matched to their wait and request after later submissions and thin refreshes', async t => {
  const first = humanWait(), later = humanWait(2);
  const a = app({ tickets: [first], selectedTicket: first, reloadTicketDetail: async () => ({ ok: true }) });
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (_url, options) => {
    requests.push(JSON.parse(options.body));
    throw new Error('reply lost');
  });
  const select = ticket => { a.tickets[0] = a.selectedTicket = ticket; };
  const submit = () => a.releaseWorkflowWait(a.workflowReleaseForm(), 'Continue');
  await submit();
  const [request] = requests;
  select({ ...first, graph_execution: { ...first.graph_execution, revision: 2 } });
  assert.equal(a.workflowReleaseForm(), '', 'a new revision does not make resubmission safe');
  select(later);
  a.lifecycleDraftBarrier = async () => false;
  await submit();
  assert.equal(requests.length, 1);
  assert.equal(a.workflowReleaseMessages().length, 2);
  assert.ok(a.workflowReleaseMessages()[0].includes(request.request_id));
  assert.match(a.workflowReleaseMessages()[1], /Save pending ticket changes/);
  await a.workflowRefreshRelease();
  assert.ok(a.workflowReleaseMessages()[0].includes(request.request_id), 'absence is not a refusal');
  a.lifecycleDraftBarrier = async () => true;
  await submit();
  assert.equal(requests.length, 2);
  assert.equal(a.workflowReleaseMessages().length, 2);
  for (const { request_id } of requests) assert.ok(a.workflowReleaseMessages().some(message => message.includes(request_id)));

  const historicalReceipt = (execution, wait, request_id) => ({ ...later, graph_execution: {
    ...later.graph_execution, previous_executions: [{ execution_id: execution, wait_history: [{ id: wait, receipt: { id: 'r', request_id } }] }],
  } });
  for (const mismatch of [
    ['wrong execution', 'wait-1', request.request_id],
    ['exec', 'wrong wait', request.request_id],
    ['exec', 'wait-1', 'wrong request'],
  ]) {
    a._reconcileWorkflowReleaseReceipts(historicalReceipt(...mismatch));
    assert.ok(a.workflowReleaseMessages().some(message => message.includes(request.request_id)));
  }
  a._reconcileWorkflowReleaseReceipts(historicalReceipt('exec', 'wait-1', request.request_id));
  select({ ...later, _graphDetailPending: true });
  assert.equal(a.workflowReleaseMessages().length, 1);
  assert.ok(a.workflowReleaseMessages()[0].includes(requests[1].request_id));
  select(first);
  assert.ok(a.workflowReleaseMessages().some(message => message.startsWith('Release accepted for wait-1.')));
  assert.equal(a.workflowReleaseForm(), '');
});

test('release reads detail after the POST instead of joining a stale GET', async t => {
  const ticket = humanWait(), staleBody = deferred();
  const a = app({ tickets: [ticket], selectedTicket: ticket });
  let sent, reads = 0, readingStaleBody = false;
  const advanced = { ...ticket, stage: 'next', status: 'done', graph_execution: { execution_id: 'exec', revision: 2 } };
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    if (url.endsWith('/workflow-release')) {
      sent = JSON.parse(options.body);
      return { ok: true, json: async () => ({ id: 'receipt', request_id: sent.request_id }) };
    }
    reads++;
    return { ok: true, json: () => {
      if (sent) return advanced;
      readingStaleBody = true;
      return staleBody.promise;
    } };
  });
  const stale = a.reloadTicketDetail();
  await until(() => readingStaleBody);
  const release = a.releaseWorkflowWait(a.workflowReleaseForm(), 'Continue');
  try {
    await until(() => reads === 2 && a.selectedTicket.status === 'done');
  } finally {
    staleBody.resolve(ticket);
    await Promise.all([stale, release]);
  }
  assert.equal(a.selectedTicket, advanced);
  assert.equal(a.workflowReleaseForm(), '');
});

test('missing or secondary subjects never fall back to selected primary namesake', async () => {
  const a = app(); a.selectedTicket = a.tickets[0];
  a.secondaryTickets = [{ id: 'a', source: 'other', status: 'paused', can_control: true }];
  for (const key of ['missing', 'other/a']) assert.equal((await a.dispatchLifecycle(key, 'retry')).outcome, 'refused');
});

test('draft barrier drains latest ordinary draft, epic debounce and notification queue', async () => {
  for (const surface of ['ordinary', 'epic', 'notifications']) {
    const a = app(); const calls = [];
    const state = { ack: { description: 'old' }, draft: { description: 'new' }, pending: 0, tail: Promise.resolve(true) };
    a._editorSaves.a = state;
    if (surface === 'ordinary') {
      a.selectedTicket = a.tickets[0]; a.editing = true; a._editorTicketKey = 'a';
      a._ordinaryEditorDraft = () => ({ description: 'newest' });
      a.flushEditSave = async () => { calls.push('ordinary'); state.ack = state.draft = { description: 'newest' }; return true; };
    } else {
      state.ack = state.draft;
    }
    if (surface === 'epic') {
      a.selectedEpic = { id: 'a', kind: 'epic' };
      a.epicFlushBrief = async () => { calls.push('epic'); return true; };
    }
    a.flushNotifySave = async key => { calls.push('notify:' + key); return surface !== 'notifications'; };
    assert.equal(await a.lifecycleDraftBarrier('a'), surface !== 'notifications');
    assert.ok(calls.includes('notify:a'));
    if (surface !== 'notifications') assert.ok(calls.includes(surface));
  }
});

function editingApp() {
  const a = app();
  a.selectedTicket = { ...a.tickets[0], description: 'old', edit_revision: 'ticket:initial' };
  a.editing = true; a._editorGeneration = 1; a._editorTicketKey = 'a'; a._bodyLead = '';
  a.editForm = { body: 'old', path: '', agent: '', branch: '', base_branch: '', pipeline: '' };
  a._loadEditorDraft(a.selectedTicket, a._ordinaryEditorDraft());
  return a;
}

test('new keystrokes during an ordinary save are acknowledged before execution', async () => {
  const a = editingApp(); const calls = []; const first = deferred();
  a.editForm.body = 'first';
  const oldFetch = globalThis.fetch;
  globalThis.fetch = async (url, options) => {
    const body = options.body ? JSON.parse(options.body) : null;
    calls.push([options.method, url, body]);
    if (calls.length === 1) await first.promise;
    const edit_revision = calls.length === 1 ? 'ticket:intermediate' : 'ticket:latest';
    return { ok: true, json: async () => ({ ...a.tickets[0], edit_revision, description: body?.description || 'latest', status: options.method === 'POST' ? 'todo' : 'paused' }) };
  };
  try {
    const save = a.saveEdit();
    await until(() => calls.length === 1);
    const execution = a.dispatchLifecycle('a', 'retry');
    a.editForm.body = 'latest';
    first.resolve(); await save;
    assert.equal((await execution).outcome, 'success');
    assert.deepEqual(calls, [
      ['PUT', '/api/tickets/a/edit', { expected_edit_revision: 'ticket:initial', description: 'first' }],
      ['PUT', '/api/tickets/a/edit', { expected_edit_revision: 'ticket:intermediate', description: 'latest' }],
      ['POST', '/api/tickets/a/retry', null],
    ]);
    assert.equal(a._editorSaves.a.ack.description, 'latest');
  } finally { globalThis.fetch = oldFetch; }
});

for (const failure of ['conflict', 'missing revision', 'wrong source', 'lost response']) {
  test(`an edit ${failure} stops queued saves and blocks execution without losing the latest draft`, async t => {
    const a = editingApp(), first = deferred(), calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method, url, JSON.parse(options.body || 'null')]);
      await first.promise;
      if (failure === 'lost response') throw new TypeError('Connection lost');
      if (failure === 'conflict') return { ok: false, status: 409, json: async () => ({ error: 'Ticket changed' }) };
      const ack = { ...a.tickets[0], description: 'first' };
      if (failure === 'wrong source') Object.assign(ack, { source: 'other', edit_revision: 'other:next' });
      return { ok: true, status: 200, json: async () => ack };
    });
    a.editForm.body = 'first';
    const saving = a.saveEdit();
    await until(() => calls.length === 1);
    a.editForm.body = 'latest';
    const queued = a.saveEdit();
    first.resolve();
    assert.equal(await saving, false);
    assert.equal(await queued, false);
    assert.equal((await a.dispatchLifecycle('a', 'retry')).outcome, 'save-failed');
    assert.deepEqual(calls, [['PUT', '/api/tickets/a/edit', { expected_edit_revision: 'ticket:initial', description: 'first' }]]);
    assert.equal(a._editorSaves.a.ack.description, 'old');
    assert.equal(a._editorSaves.a.draft.description, 'latest');
    assert.equal(a.editForm.body, 'latest');
  });
}

test('epic execution drains the actual brief debounce and retains failed drafts', async () => {
  for (const ok of [true, false]) {
    const a = app(); const calls = [];
    a.tickets[0] = { ...a.tickets[0], kind: 'epic', epic_execution: 'agent' };
    a.selectedEpic = a._epicDetail = { ...a.tickets[0], description: 'old', edit_revision: 'brief:initial' };
    a.editForm = { body: 'new brief' }; a._editorGeneration = 1;
    a._loadEditorDraft(a.selectedEpic, { description: 'old' });
    a._epicBriefDebounce = setTimeout(() => assert.fail('debounce was not drained'), 1000);
    const oldFetch = globalThis.fetch;
    globalThis.fetch = async (url, options) => {
      calls.push([url, options.method, options.body ? JSON.parse(options.body) : null]);
      return { ok, status: ok ? 200 : 409, json: async () => ok ? { ...a.tickets[0], description: 'new brief', edit_revision: 'brief:saved', status: options.method === 'POST' ? 'todo' : 'paused' } : { error: 'save denied' } };
    };
    try {
      const result = await a.dispatchLifecycle('a', 'retry');
      assert.equal(result.outcome, ok ? 'success' : 'save-failed');
      assert.equal(a._epicBriefDebounce, null);
      assert.deepEqual(calls, [
        ['/api/tickets/a/edit', 'PUT', { expected_edit_revision: 'brief:initial', description: 'new brief' }],
        ...(ok ? [['/api/tickets/a/retry', 'POST', null]] : []),
      ]);
      assert.equal(a.editForm.body, 'new brief');
    } finally { clearTimeout(a._epicBriefDebounce); globalThis.fetch = oldFetch; }
  }
});

for (const boundary of ['initially read-only', 'permission revoked', 'detail permission revoked', 'supervisor started']) {
  test(`epic brief retains forbidden drafts without trapping navigation: ${boundary}`, async t => {
    const a = app();
    a.tickets[0] = { ...a.tickets[0], kind: 'epic', epic_execution: 'agent', can_edit: boundary !== 'initially read-only' };
    a.selectedEpic = a._epicDetail = { ...a.tickets[0], description: 'old', edit_revision: 'brief:initial' };
    a.editForm = { body: 'old' }; a._editorGeneration = 1;
    a._loadEditorDraft(a.selectedEpic, { description: 'old' });
    a._blockAnchor = () => null; a._anchorEditor = () => {}; a.$nextTick = fn => fn();
    a.epicBeginBriefEdit({ target: null });
    assert.equal(a.epicEditingBrief, boundary !== 'initially read-only');
    a.editForm.body = 'retained brief';
    a._epicBriefDebounce = setTimeout(() => assert.fail('forbidden debounce ran'), 1000);
    t.after(() => clearTimeout(a._epicBriefDebounce));
    let writes = 0;
    t.mock.method(globalThis, 'fetch', async (_url, options) => {
      if (!options?.method) return { ok: true, json: async () => ({ ...a.tickets[0], description: 'old' }) };
      writes++;
      return { ok: false, json: async () => ({ error: 'forbidden' }) };
    });
    if (boundary === 'supervisor started') a.tickets[0] = { ...a.tickets[0], status: 'in_progress', execution_active: true };
    else a.tickets[0] = { ...a.tickets[0], can_edit: false };
    if (boundary === 'detail permission revoked') {
      a.boardEntryChanged = () => false; a.reconcileOutput = () => {};
      await a.epicFetchDetail('a');
    } else a.epicRefreshSelected();
    assert.equal(a._epicBriefDebounce, null);
    assert.equal(a.epicEditingBrief, false);
    assert.equal(await a.lifecycleDraftBarrier('a'), false);
    a.closeTerminal = () => {}; a._resetActivity = () => {};
    assert.equal(await a.closeEpic(false), true);
    assert.equal(a.selectedEpic, null);
    assert.equal(a._editorSaves.a.draft.description, 'retained brief');
    assert.equal(writes, 0);
    a._loadEditorDraft({ id: 'a', edit_revision: 'brief:initial' }, { description: 'old' });
    assert.equal(a._editorSaves.a.draft.description, 'retained brief');
    a._destroyEditorRetirements();
  });
}

test('epic permission loss during a brief write retains later typing without another PUT', async t => {
  const a = app(), ack = deferred(), calls = [];
  a.tickets[0] = { ...a.tickets[0], kind: 'epic', epic_execution: 'agent', can_edit: true };
  a.selectedEpic = a._epicDetail = { ...a.tickets[0], description: 'old', edit_revision: 'brief:initial' };
  a.editForm = { body: 'submitted' }; a._editorGeneration = 1;
  a._loadEditorDraft(a.selectedEpic, { description: 'old' });
  t.mock.method(globalThis, 'fetch', async (_url, options) => {
    calls.push(options?.method || 'GET');
    if (options) await ack.promise;
    return { ok: true, json: async () => ({ ...a.tickets[0], description: 'submitted', edit_revision: 'brief:submitted' }) };
  });
  const save = a.epicFlushBrief();
  await until(() => calls.length === 1);
  a.editForm.body = 'newer retained text';
  a.tickets[0] = { ...a.tickets[0], can_edit: false };
  a._epicUpdateSeq++;
  a.epicRefreshSelected();
  ack.resolve();
  assert.equal(await save, false);
  assert.deepEqual(calls, ['PUT', 'GET']);
  assert.equal(a._editorSaves.a.draft.description, 'newer retained text');
  assert.equal(a.selectedEpic.can_edit, false);
  a._destroyEditorRetirements();
});

test('notification barrier waits a targeted pending save and blocks a failed acknowledgement', async () => {
  for (const [ok, message] of [[true, null], [false, 'Notification save denied'], [false, null]]) {
    const a = Object.assign(app(), kontoraNotify()); const pending = deferred();
    a.notifyError = message;
    a._notifySaves.a = { promise: pending.promise, ok: true };
    let posts = 0; a._lifecyclePost = async () => { posts++; return { outcome: 'success' }; };
    const execution = a.dispatchLifecycle('a', 'retry');
    await Promise.resolve(); assert.equal(posts, 0);
    a._notifySaves.a.ok = ok; a._notifySaves.a.promise = null; pending.resolve();
    const result = await execution;
    assert.equal(result.outcome, ok ? 'success' : 'save-failed');
    assert.equal(posts, ok ? 1 : 0);
    if (!ok) {
      assert.equal(a.error, message || 'Latest ticket changes have not been saved successfully.');
      assert.equal(result.error, a.error);
    }
  }
});

test('optimistic movement cannot overwrite newer SSE or a different selection', async () => {
  const a = app(); const pending = deferred(); let posted = false;
  const oldFetch = globalThis.fetch;
  globalThis.fetch = async () => { posted = true; await pending.promise; return { ok: true, json: async () => ({ id: 'a', status: 'open' }) }; };
  try {
    const move = a.moveTask('a', 'open');
    await until(() => posted);
    assert.equal(a.tickets[0].status, 'open');
    a.selectedTicket = a.tickets[1];
    a.applyTicketUpdate({ ...a.tickets[0], status: 'done' });
    pending.resolve();
    assert.equal((await move).outcome, 'success');
    assert.equal(a.tickets[0].status, 'done');
    assert.equal(a.selectedTicket.id, 'b');
  } finally { globalThis.fetch = oldFetch; }
});

test('network-ambiguous commands refresh by exact ID but never replay, and failed moves roll back', async t => {
  for (const kind of ['network', 'rejection', 'invalid-ack']) await t.test(kind, async t => {
    const a = app();
    const original = a.tickets[0];
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method || 'GET', url]);
      if (!options.method) return { ok: true, json: async () => original };
      if (kind === 'network') throw new Error('connection lost');
      return { ok: kind !== 'rejection', json: async () => kind === 'invalid-ack' ? { id: 'wrong' } : { error: 'denied' } };
    });
    const result = await a.moveTask('a', 'open');
    assert.equal(result.outcome, kind === 'rejection' ? 'failed' : 'uncertain');
    assert.equal(a.tickets[0].status, 'paused');
    assert.deepEqual(calls, [['POST', '/api/tickets/a/move'], ...(kind === 'rejection' ? [] : [['GET', '/api/tickets/a']])]);
    assert.equal(a.lifecycleBusy('a'), false);
  });
});

test('initialization opens without optimistic movement or an execution POST', async () => {
  for (const navigated of [false, true]) {
    const a = app(); let renders = 0;
    a._navigationSeq = 0;
    a.tickets[0].status = 'open'; a.needsInitModal = () => true;
    a.lifecycleDraftBarrier = async () => { if (navigated) a._navigationSeq++; return true; };
    a.openInitModal = async () => { a.initModal = true; };
    a.recomputeBoard = () => { renders++; };
    a._moveTaskTransport = () => assert.fail('must not move before initialization');
    assert.equal((await a.moveTask('a', 'todo')).outcome, navigated ? 'obsolete' : 'initialized');
    assert.equal(!!a.initModal, !navigated);
    assert.equal(a.tickets[0].status, 'open');
    assert.ok(renders > 0, 'a drop must be repaired');
  }
});

test('unsupported observed statuses and endpoint overrides cannot authorize commands', async () => {
  const a = app();
  assert.equal((await a.dispatchLifecycle('a', 'move:in_progress')).outcome, 'refused');
  assert.equal((await a.dispatchLifecycle('a', 'move:alien')).outcome, 'refused');
  const command = a.lifecycleCommand('a', { id: 'retry', kind: 'move', endpoint: 'run', status: 'done' });
  assert.equal(command.kind, 'retry'); assert.equal(command.endpoint, 'retry');
  assert.equal(command.status, undefined);
});

test('Queue requests pickup with saved settings and does not open init or overwrite newer SSE', async t => {
  for (const newerSSE of [false, true]) {
    const a = app({ openInitModal: () => assert.fail('Queue must not initialize'), needsInitModal: () => true });
    Object.assign(a.tickets[0], { status: 'open', pipeline: 'saved' });
    const command = a.lifecycleCommand('a', { id: 'queue-saved', endpoint: 'init', body: { pipeline: 'not saved' } });
    assert.equal(command.endpoint, 'run');
    assert.equal(command.label, 'Queue');
    assert.equal(command.body, undefined);
    assert.equal(a.lifecycleCanQueueSaved('a'), true);
    assert.equal(a.lifecycleActions('a').find(c => c.endpoint === 'run').id, 'start');
    const fetch = t.mock.method(globalThis, 'fetch', async (url, options) => {
      assert.equal(url, '/api/tickets/a/run');
      assert.deepEqual(options, { method: 'POST' });
      if (newerSSE) a.applyTicketUpdate({ ...a.tickets[0], status: 'in_progress' });
      return { ok: true, json: async () => ({ ...a.tickets[0], status: 'todo' }) };
    });
    assert.deepEqual(await a.dispatchLifecycle('a', command), {
      outcome: 'success', ticketKey: 'a', command: 'queue-saved', transportStarted: true,
    });
    assert.equal(fetch.mock.callCount(), 1);
    assert.equal(a.tickets[0].status, newerSSE ? 'in_progress' : 'todo');
    assert.equal(a.toast, 'a: Run requested');
    fetch.mock.restore();
  }
});

test('Queue declines ineligible rows and rechecks eligibility after saving', async () => {
  for (const change of [
    { status: 'todo' }, { kontora: false }, { kind: 'epic' }, { kind: 'epic', epic_execution: 'agent' },
    { execution_active: true }, { scheduled_at: '2099-01-01T00:00:00Z' }, { can_control: false },
  ]) {
    const a = app({ _lifecyclePost: () => assert.fail('ineligible Queue sent a POST') });
    const open = a.tickets[0] = { ...a.tickets[0], status: 'open' };
    const capture = a.lifecycleCommand('a', 'queue-saved');
    a.tickets[0] = { ...open, ...change };
    assert.equal(a.lifecycleCanQueueSaved(open), false, JSON.stringify(change));
    assert.equal((await a.dispatchLifecycle('a', 'queue-saved')).outcome, 'refused');
    a.tickets[0] = open;
    a.lifecycleDraftBarrier = async () => { a.tickets[0] = { ...open, ...change }; return true; };
    const result = await a.dispatchLifecycle('a', capture);
    assert.equal(result.outcome, 'obsolete');
    assert.equal(result.transportStarted, false);
    assert.ok(result.error);
    assert.equal(a.lifecycleBusy('a'), false);
  }
  const a = app({ _lifecyclePost: () => assert.fail('missing or secondary subject sent a POST') });
  a.tickets[0].status = 'open';
  a.secondaryTickets = [{ ...a.tickets[0], source: 'other', can_control: true }];
  for (const key of ['other/a', 'missing']) {
    assert.equal(a.lifecycleCanQueueSaved(key), false);
    assert.equal((await a.dispatchLifecycle(key, 'queue-saved')).outcome, 'refused');
  }
});

test('Queue and Schedule reject a pipeline change after review, including during draft saves', async () => {
  for (const id of ['queue-saved', 'schedule']) {
    for (const duringSave of [false, true]) {
      const a = app({ _lifecyclePost: () => assert.fail('unreviewed pipeline sent a POST') });
      Object.assign(a.tickets[0], { status: 'open', pipeline: 'reviewed' });
      const reviewed = a.lifecycleCommand('a', 'queue-saved');
      const changePipeline = () => { a.tickets[0].pipeline = 'unreviewed'; return true; };
      if (duringSave) a.lifecycleDraftBarrier = async () => changePipeline();
      else changePipeline();
      const command = id === 'schedule' ? a.lifecycleCommand('a', {
        id, expected: reviewed.expected, body: { scheduled_at: '2099-01-01T00:00:00Z' },
      }) : reviewed;
      const result = await a.dispatchLifecycle('a', command, { isOwner: () => true });
      assert.equal(result.outcome, 'obsolete');
      assert.equal(result.transportStarted, false);
    }
  }
});

test('Schedule validates an absolute timestamp or clear, with existing single-ticket grace', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: new Date('2099-01-01T00:00:00Z') });
  const a = app();
  a.tickets[0].status = 'open';
  const posts = [];
  a._lifecyclePost = async (_key, _endpoint, body) => { posts.push(body); return { outcome: 'success' }; };
  for (const body of [undefined, {}, { clear: 'true' }, { clear: true, scheduled_at: '2099-01-02T00:00:00Z' },
    ...['2h', '2099-01-02', '2099-01-02T00:00:00', '2099-02-29T00:00:00Z', '2099-01-02T24:00:00Z',
      '2099-01-02T00:00:00+01:59X', '2098-12-31T23:58:59Z'].map(scheduled_at => ({ scheduled_at }))]) {
    const result = await a.dispatchLifecycle('a', { id: 'schedule', body });
    assert.equal(result.outcome, 'refused', JSON.stringify(body));
    assert.equal(result.transportStarted, false);
    assert.ok(result.error);
  }
  assert.deepEqual(posts, []);
  for (const body of [{ clear: true }, { scheduled_at: '2098-12-31T23:59:00Z' }, { scheduled_at: '2099-01-02T01:00:00+01:00' }]) {
    assert.equal((await a.dispatchLifecycle('a', { id: 'schedule', body })).outcome, 'success');
    assert.deepEqual(posts.at(-1), body);
  }
  a.tickets[0].execution_active = true;
  assert.equal((await a.dispatchLifecycle('a', { id: 'schedule', body: { clear: true } })).outcome, 'refused');
  assert.equal(posts.length, 3);
});

test('batch scheduling snapshots the reviewed instant and rechecks for expiry after the save barrier', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: new Date('2099-01-01T00:00:00Z') });
  const a = app();
  a.tickets[0].status = 'open';
  const posts = [];
  const optedIn = { isOwner: () => true, suppressToast: true };
  a._lifecyclePost = async (_key, _endpoint, body) => { posts.push(body); return { outcome: 'success' }; };
  const body = { scheduled_at: '2099-01-01T00:00:01Z' };
  const descriptor = a.lifecycleCommand('a', { id: 'schedule', body });
  body.scheduled_at = '2099-01-02T00:00:00Z';
  const saved = deferred();
  a.lifecycleDraftBarrier = () => saved.promise;
  const submission = a.dispatchLifecycle('a', descriptor, optedIn);
  descriptor.body.scheduled_at = '2099-01-03T00:00:00Z';
  saved.resolve(true);
  assert.equal((await submission).outcome, 'success');
  assert.deepEqual(posts, [{ scheduled_at: '2099-01-01T00:00:01Z' }]);
  a.lifecycleDraftBarrier = async () => { t.mock.timers.tick(1_000); return true; };
  const expired = await a.dispatchLifecycle('a', { id: 'schedule', body: posts[0] }, optedIn);
  assert.equal(expired.outcome, 'expired');
  assert.equal(expired.transportStarted, false);
  assert.equal(expired.error, 'The pickup time passed. Choose a new time.');
  const alreadyExpired = await a.dispatchLifecycle('a', { id: 'schedule', body: posts[0] }, optedIn);
  assert.deepEqual(alreadyExpired, expired);
  assert.equal(posts.length, 1);
});

test('a committed schedule with a lost acknowledgement remains uncertain after reconciliation', async t => {
  const a = app();
  a.tickets[0].status = 'open';
  const scheduled_at = '2099-01-01T00:00:00Z';
  const opts = { isOwner: () => true, suppressToast: true };
  const command = a.lifecycleCommand('a', { id: 'schedule', body: { scheduled_at } });
  const fetch = t.mock.method(globalThis, 'fetch', async (url, options) => {
    if (options.method === 'POST') {
      assert.equal(url, '/api/tickets/a/schedule');
      assert.deepEqual(JSON.parse(options.body), { scheduled_at });
      return { ok: false, status: 502, json: async () => ({ error: 'Lost the response' }) };
    }
    assert.equal(url, '/api/tickets/a');
    assert.equal(options.cache, 'no-store');
    return { ok: true, json: async () => ({ ...a.tickets[0], scheduled_at }) };
  });
  const result = await a.dispatchLifecycle('a', command, opts);
  assert.equal(result.outcome, 'uncertain');
  assert.equal(result.resolution, 'review-required');
  assert.equal(result.error, 'Result unknown: Lost the response');
  assert.equal(a.lifecycleNeedsReconciliation('a'), false);
  assert.equal(a.lifecycleResolve('a').scheduled_at, scheduled_at);
  assert.equal(a.lifecycleCanQueueSaved('a'), false);
  assert.equal((await a.dispatchLifecycle('a', command, opts)).outcome, 'obsolete');

  // A separate operator clears the schedule. Only a newly reviewed command is eligible.
  a.applyTicketUpdate({ ...a.tickets[0], scheduled_at: undefined });
  assert.equal(a.lifecycleCanQueueSaved('a'), true);
  assert.equal(await a.lifecycleReconcile('a', result.reconciliationId), 'review-required');
  assert.equal((await a.dispatchLifecycle('a', command, opts)).outcome, 'obsolete');
  assert.equal(fetch.mock.callCount(), 2);
});

test('an uncertain write blocks the same ticket after the sheet closes, until explicitly reconciled', async t => {
  const a = app();
  const scheduled_at = '2099-01-01T00:00:00Z';
  a.tickets.forEach(ticket => { ticket.status = 'open'; });
  const open = { ...a.tickets[0] };
  const gesture = a.lifecycleCommand('a', 'queue-saved');
  const post = deferred(), read = deferred(), calls = [];
  let ownsSheet = true;
  let canRead = false;
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push([options.method || 'GET', url]);
    if (url === '/api/tickets/a/schedule') { await post.promise; throw new Error('connection lost'); }
    if (url === '/api/tickets/b/run') return { ok: true, json: async () => ({ ...a.tickets[1], status: 'todo' }) };
    assert.equal(url, '/api/tickets/a');
    if (!canRead) return { ok: false, status: 503 };
    await read.promise;
    return { ok: true, json: async () => ({ ...open, status: 'open', scheduled_at }) };
  });
  const command = a.lifecycleCommand('a', { id: 'schedule', body: { scheduled_at } });
  const dispatch = a.dispatchLifecycle('a', command, { isOwner: () => ownsSheet });
  await until(() => calls.length === 1);
  ownsSheet = false;
  post.resolve();
  const result = await dispatch;
  assert.equal(result.outcome, 'uncertain');
  assert.equal(result.resolution, 'refresh-required');
  assert.equal(a.lifecycleBusy('a'), false);
  assert.equal(a.lifecycleNeedsReconciliation('a'), true);
  assert.equal(a.lifecycleNeedsReconciliation({ source: 'other', id: 'a' }), false);
  a.applyTicketUpdate(open);
  assert.equal(a.lifecycleCanQueueSaved('a'), false);
  assert.equal(a._lifecycleAllowed(a.lifecycleResolve('a'), gesture), false);
  for (const [request, options] of [
    ['queue-saved'], ['start'], [gesture],
    [a.lifecycleCommand('a', command), { isOwner: () => true }],
  ]) {
    const blocked = await a.dispatchLifecycle('a', request, options);
    assert.equal(blocked.outcome, 'blocked');
    assert.equal(blocked.transportStarted, false);
    assert.equal(blocked.error, 'Result unknown: connection lost');
    assert.equal(blocked.resolution, 'refresh-required');
    assert.equal(blocked.reconciliationId, result.reconciliationId);
  }
  assert.equal((await a.dispatchLifecycle('b', 'queue-saved')).outcome, 'success');
  assert.equal(await a.lifecycleReconcile('a', result.reconciliationId + 1), 'review-required');
  assert.equal(a.lifecycleNeedsReconciliation('a'), true);
  canRead = true;
  const fromRow = a.lifecycleReconcile('a');
  const fromSheet = a.lifecycleReconcile('a', result.reconciliationId);
  read.resolve();
  assert.deepEqual(await Promise.all([fromRow, fromSheet]), ['review-required', 'review-required']);
  assert.equal(a.lifecycleNeedsReconciliation('a'), false);
  assert.equal(a.lifecycleResolve('a').scheduled_at, scheduled_at);
  assert.equal(a.lifecycleCanQueueSaved('a'), false);
  assert.deepEqual(calls, [
    ['POST', '/api/tickets/a/schedule'], ['GET', '/api/tickets/a'],
    ['POST', '/api/tickets/b/run'], ['GET', '/api/tickets/a'],
  ]);
});

test('conflicting SSE cannot erase evidence of a committed schedule from the reconciliation read', async t => {
  const a = app();
  a.tickets[0].status = 'open';
  const before = { ...a.tickets[0] }, scheduled_at = '2099-01-01T00:00:00Z';
  const get = deferred();
  let reads = 0;
  const fetch = t.mock.method(globalThis, 'fetch', async (_url, options) => {
    if (options.method) throw new Error('lost acknowledgement');
    if (++reads === 1) return { ok: true, json: () => get.promise };
    return { ok: true, json: async () => before };
  });
  const opts = { isOwner: () => true };
  const command = a.lifecycleCommand('a', { id: 'schedule', body: { scheduled_at } });
  const dispatch = a.dispatchLifecycle('a', command, opts);
  await until(() => reads === 1);
  a.applyTicketUpdate({ ...before }); // A delayed pre-write SSE event.
  get.resolve({ ...before, scheduled_at });
  const result = await dispatch;
  assert.equal(result.resolution, 'refresh-required');
  assert.equal(a.lifecycleNeedsReconciliation('a'), true);
  assert.equal((await a.dispatchLifecycle('a', 'queue-saved')).outcome, 'blocked');

  // By the time the next read finishes, another operator has cleared the schedule.
  assert.equal(await a.lifecycleReconcile('a', result.reconciliationId), 'review-required');
  assert.equal(a.lifecycleNeedsReconciliation('a'), false);
  assert.equal(a.lifecycleCanQueueSaved('a'), true);
  assert.equal((await a.dispatchLifecycle('a', command, opts)).outcome, 'obsolete');
  assert.equal(fetch.mock.callCount(), 3);
});

test('an unchanged read allows an explicit retry without overwriting matching SSE fields', async t => {
  const a = app();
  a.tickets[0].status = 'open';
  const before = { ...a.tickets[0], title: 'old' };
  let posts = 0;
  const fetch = t.mock.method(globalThis, 'fetch', async (_url, options) => {
    if (!options.method) {
      a.applyTicketUpdate({ ...before, title: 'new' });
      return { ok: true, json: async () => before };
    }
    if (++posts === 1) throw new Error('connection lost');
    return { ok: true, json: async () => ({ ...a.tickets[0], status: 'todo' }) };
  });
  const command = a.lifecycleCommand('a', 'queue-saved');
  const result = await a.dispatchLifecycle('a', command);
  assert.equal(result.outcome, 'uncertain');
  assert.equal(result.resolution, 'retryable');
  assert.equal(a.lifecycleNeedsReconciliation('a'), false);
  assert.equal(a.tickets[0].title, 'new');
  assert.equal(fetch.mock.callCount(), 2);
  assert.equal((await a.dispatchLifecycle('a', command)).outcome, 'success');
  assert.equal(posts, 2);
});

test('batch ownership stops writes after the save barrier but cannot undo an in-flight POST', async t => {
  const a = app();
  for (const ticket of a.tickets) ticket.status = 'open';
  const saved = deferred(), ack = deferred();
  let open = true;
  const options = { isOwner: () => open, suppressToast: true };
  a.lifecycleDraftBarrier = () => saved.promise;
  const fetch = t.mock.method(globalThis, 'fetch', async () => {
    await ack.promise;
    return { ok: true, json: async () => ({ ...a.tickets[0], status: 'todo' }) };
  });
  const waiting = a.dispatchLifecycle('a', 'queue-saved', options);
  assert.equal(a.lifecycleBusy('a'), true);
  open = false;
  saved.resolve(true);
  const unsent = await waiting;
  assert.equal(unsent.outcome, 'cancelled');
  assert.equal(unsent.transportStarted, false);
  assert.equal(fetch.mock.callCount(), 0);
  assert.equal(a.lifecycleBusy('a'), false);

  open = true;
  const sent = a.dispatchLifecycle('a', 'queue-saved', options);
  await until(() => fetch.mock.callCount() === 1);
  open = false;
  assert.equal(a.lifecycleBusy('a'), true);
  assert.equal((await a.dispatchLifecycle('b', 'queue-saved', options)).outcome, 'cancelled');
  ack.resolve();
  assert.deepEqual(await sent, { outcome: 'success', ticketKey: 'a', command: 'queue-saved', transportStarted: true });
  assert.equal(a.toast, undefined);
  assert.equal(a.lifecycleBusy('a'), false);
  assert.equal(a.tickets[0].status, 'todo');
  assert.equal(fetch.mock.callCount(), 1);
});

test('batch returns separate acknowledged, refused and uncertain outcomes in order without replay', async t => {
  const a = app(); const calls = [];
  a.tickets.push({ id: 'c', status: 'paused', kontora: true }, { id: 'd', status: 'paused', kontora: true });
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push([options.method || 'GET', url]);
    const id = url.split('/')[3];
    if (options.method) {
      assert.deepEqual(JSON.parse(options.body), { status: 'done' });
      if (id === 'b') return { ok: false, status: 409, json: async () => ({ error: 'Daemon refused b' }) };
      if (id === 'c') return { ok: false, status: 500, json: async () => ({ error: 'Could not send updated ticket' }) };
    }
    return { ok: true, json: async () => ({ id, status: 'done' }) };
  });
  const descriptors = a.tickets.map(ticket => a.lifecycleCommand(ticket, 'move:done'));
  const results = [];
  for (const c of descriptors) results.push(await a.dispatchLifecycle(c.ticketKey, c, { isOwner: () => true, suppressToast: true }));
  assert.deepEqual(results.map(r => [r.ticketKey, r.outcome, r.transportStarted, r.resolution]), [
    ['a', 'success', true, undefined], ['b', 'failed', true, undefined],
    ['c', 'uncertain', true, 'review-required'], ['d', 'success', true, undefined],
  ]);
  assert.equal(results[1].error, 'Daemon refused b');
  assert.equal(results[2].error, 'Result unknown: Could not send updated ticket');
  assert.deepEqual(a.tickets.map(row => row.status), ['done', 'paused', 'done', 'done']);
  assert.deepEqual(calls, [
    ['POST', '/api/tickets/a/move'], ['POST', '/api/tickets/b/move'], ['POST', '/api/tickets/c/move'],
    ['GET', '/api/tickets/c'], ['POST', '/api/tickets/d/move'],
  ]);
});

for (const mode of ['network', 'server error', 'wrong acknowledgement', 'missing status']) {
  test(`uncertain Queue requires a fresh ticket read before retry: ${mode}`, async t => {
    const a = app(); const calls = [];
    a.tickets[0].status = 'open';
    let refreshOK = false;
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method || 'GET', url]);
      if (!options.method) {
        if (!refreshOK) return { ok: false, status: 503 };
        return { ok: true, json: async () => ({ ...a.tickets[0], status: 'in_progress' }) };
      }
      if (mode === 'network') throw new Error('connection lost');
      if (mode === 'server error') return { ok: false, status: 500, json: async () => ({ error: 'Could not read saved ticket' }) };
      return { ok: true, json: async () => mode === 'missing status' ? { id: 'a' } : { id: 'wrong', status: 'todo' } };
    });
    const result = await a.dispatchLifecycle('a', 'queue-saved');
    assert.equal(result.outcome, 'uncertain');
    assert.equal(result.transportStarted, true);
    assert.equal(result.resolution, 'refresh-required');
    assert.match(result.error, /^Result unknown: /);
    assert.equal(a.toast, undefined);
    assert.equal(a.lifecycleBusy('a'), false);
    assert.equal(a.lifecycleNeedsReconciliation('a'), true);
    refreshOK = true;
    assert.equal(await a.lifecycleReconcile('a', result.reconciliationId), 'review-required');
    assert.equal(a.lifecycleNeedsReconciliation('a'), false);
    assert.equal(a.lifecycleCanQueueSaved('a'), false);
    assert.deepEqual(calls, [['POST', '/api/tickets/a/run'], ['GET', '/api/tickets/a'], ['GET', '/api/tickets/a']]);
  });
}

test('schedule changes share conflict ownership with execution', async () => {
  const a = app(); a.tickets[0].status = 'open';
  const pending = deferred(); let posts = 0;
  a._lifecyclePost = async () => { posts++; await pending.promise; return { outcome: 'success' }; };
  const scheduling = a.dispatchLifecycle('a', { id: 'schedule', body: { scheduled_at: '2099-01-01T00:00:00Z' } });
  await until(() => posts === 1);
  assert.equal((await a.dispatchLifecycle('a', 'start')).outcome, 'busy');
  pending.resolve(); assert.equal((await scheduling).outcome, 'success');
});

test('semantic command transport table preserves distinct endpoints', async () => {
  const cases = [
    ['start', 'open', 'run', 'POST', null],
    ['start', 'todo', 'run', 'POST', null],
    ['retry', 'paused', 'retry', 'POST', null],
    ['pause', 'in_progress', 'pause', 'POST', null],
    ['move:open', 'paused', 'move', 'POST', { status: 'open' }],
    ['set-stage:review', 'paused', 'set-stage', 'POST', { stage: 'review' }],
    ['skip', 'paused', 'skip', 'POST', null],
    [{ id: 'archive', confirmed: true, note: 'closed' }, 'done', 'archive', 'POST', { note: 'closed' }],
    [{ id: 'delete', confirmed: true }, 'paused', '', 'DELETE', null],
    ['annotate', 'open', 'plannotator-annotate', 'POST', null],
    ['review', 'human_review', 'plannotator-review', 'POST', null],
    [{ id: 'schedule', body: { clear: true } }, 'open', 'schedule', 'POST', { clear: true }],
  ];
  for (const [command, status, endpoint, method, body] of cases) {
    const a = app(); const calls = [];
    a.tickets[0] = { ...a.tickets[0], status, can_annotate: true, stages: ['code', 'review'] };
    a.updateFavicon = () => {};
    const oldFetch = globalThis.fetch;
    globalThis.fetch = async (url, options) => {
      calls.push([url, options.method, options.body ? JSON.parse(options.body) : null]);
      return { ok: true, json: async () => ({ ...a.tickets[0], status: 'done' }) };
    };
    try {
      if (command === 'start') assert.ok(a.lifecycleActions('a').some(c => c.id === 'start'), status);
      assert.equal((await a.dispatchLifecycle('a', command)).outcome, 'success', String(command.id || command));
      assert.deepEqual(calls, [['/api/tickets/a' + (endpoint ? '/' + endpoint : ''), method, body]]);
    } finally { globalThis.fetch = oldFetch; }
  }
});

const wait = disarmed => ({ status: 'paused', graph_execution: { wait: { id: 'wait-1', disarmed } } });
const idleTodo = { status: 'todo', execution_active: false, ready: false };
for (const [name, command, before, outcome, update, feedback] of [
  ['run', 'start', { status: 'todo' }, 'success', idleTodo, 'Run requested'],
  ['set up and run', 'initialize', { status: 'open' }, 'success', idleTodo, 'Run requested'],
  ['blocked run', 'queue-saved', { status: 'open', blockers: ['b'] }, 'success', idleTodo, 'Queued'],
  ['ordinary retry', 'retry', { status: 'paused' }, 'success', idleTodo, 'Retry requested'],
  ['armed wait', 'retry', wait(false), 'refused'],
  ['disarmed wait', 'retry', wait(true), 'success', wait(false), 'Wait re-arm requested'],
  ...[['start', 'todo'], ['retry', 'paused'], ['initialize', 'open']].flatMap(([command, status]) =>
    ['failed', 'uncertain'].map(outcome => [command + ' ' + outcome, command, { status }, outcome])),
]) test(`pickup acknowledgement: ${name}`, async t => {
  const a = app({ needsInitModal: () => command === 'initialize' });
  Object.assign(a.tickets[0], before);
  const fetch = t.mock.method(globalThis, 'fetch', async (url, options) => {
    if (!options.method) {
      assert.equal(url, '/api/tickets/a');
      return { ok: true, json: async () => a.tickets[0] };
    }
    if (outcome === 'uncertain') throw new Error('response lost');
    return outcome === 'failed' ? { ok: false, json: async () => ({ error: 'Request refused' }) }
      : { ok: true, json: async () => ({ ...a.tickets[0], ...update }) };
  });
  assert.equal((await a.dispatchLifecycle('a', command)).outcome, outcome);
  assert.equal(fetch.mock.callCount(), outcome === 'refused' ? 0 : outcome === 'uncertain' ? 2 : 1);
  for (const [key, value] of Object.entries(update || before)) assert.deepEqual(a.tickets[0][key], value);
  assert.equal(a.toast, feedback ? `a: ${feedback}` : undefined);
});

for (const [command, before, update, feedback] of [
  ['start', { status: 'todo' }, idleTodo, 'Run requested'],
  ['retry', { status: 'paused' }, idleTodo, 'Retry requested'],
  ['retry', wait(true), wait(false), 'Wait re-arm requested'],
]) test(`command palette preserves ${feedback} acknowledgement`, async t => {
  const messages = [];
  const a = app({ ...kontoraPalette(), ...kontoraPaletteFilters(), showToast(message) { messages.push(message); } });
  Object.assign(a.tickets[0], before);
  t.mock.method(globalThis, 'fetch', async () => ({ ok: true, json: async () => ({ ...a.tickets[0], ...update }) }));
  await a._paletteRunAction(a._paletteActionRow(a.tickets[0], a.lifecycleCommand('a', command)));
  assert.deepEqual(messages, [`a: ${feedback}`]);
});

test('the palette names setup and status actions and acknowledges a status change', async () => {
  const a = app({ ...kontoraPalette(), ...kontoraPaletteFilters(), _moveTaskTransport: async () => ({ outcome: 'success' }) });
  const t = a.tickets[0];
  t.kontora = false;
  assert.equal(a.paletteMoves(t).find(command => command.id === 'start').label, 'Set up and run…');
  t.kontora = true;
  const move = a.paletteMoves(t).find(command => command.id === 'move:human_review');
  assert.equal(move.label, 'Set status to Human review');
  await a._paletteRunAction(a._paletteActionRow(t, move));
  assert.equal(a.toast, 'a: Status set to Human review');
});

test('the scheduled palette shortcut explains that a run clears the schedule on success', () => {
  const a = app({ ...kontoraPalette(), ...kontoraPaletteFilters() });
  const ticket = a.tickets[0];
  Object.assign(ticket, { status: 'open', scheduled_at: '2099-01-01T00:00:00Z' });
  const row = a._paletteScheduleAlsoRows(ticket).find(row => row.kind === 'schedulerun');
  assert.equal(row.title, 'Run now…');
  assert.equal(row.sub, 'On success, clears the schedule even if the ticket can’t join the queue.');
  assert.equal(row.command.id, 'start');
});

test('delete from a card opens its guarded target before confirmation', async () => {
  for (const allowed of [true, false]) {
    const a = app(); a.selectedTicket = a.tickets[1];
    a._paletteOpenTicket = async ticket => { if (allowed) a.selectedTicket = ticket; return allowed; };
    const result = await a.dispatchLifecycle('a', 'delete');
    assert.equal(result.outcome, allowed ? 'confirmation' : 'refused');
    assert.equal(!!a.deleteModal, allowed);
    assert.equal(a.selectedTicket.id, allowed ? 'a' : 'b');
  }
});

test('review availability and dispatch require Human Review and a controllable execution kind', async () => {
  for (const status of ['open', 'todo', 'paused', 'in_progress', 'human_review', 'done', 'cancelled', 'archived']) {
    for (const kind of ['task', 'agent-epic', 'orchestrator-epic', 'secondary', 'read-only']) {
      const a = app(); let posts = 0;
      const ticket = a.tickets[0] = { ...a.tickets[0], status,
        ...(kind.endsWith('-epic') ? { kind: 'epic', epic_execution: kind === 'agent-epic' ? 'agent' : 'orchestrator' } : {}),
        ...(kind === 'secondary' ? { source: 'other' } : {}),
        ...(kind === 'read-only' ? { can_control: false } : {}) };
      if (kind === 'secondary') { a.tickets = []; a.secondaryTickets = [ticket]; }
      a._startPlannotatorTransport = async () => { posts++; return { outcome: 'success' }; };
      const allowed = status === 'human_review' && ['task', 'agent-epic'].includes(kind);
      const command = a.lifecycleCommand(ticket, 'review');
      assert.equal(a._lifecycleAllowed(ticket, command), allowed, status + '/' + kind);
      assert.equal((await a.dispatchLifecycle(ticket, command)).outcome, allowed ? 'success' : 'refused', status + '/' + kind);
      assert.equal(posts, allowed ? 1 : 0);
    }
  }
});

test('prototype-named ticket IDs own only their own pending and Plannotator markers', async () => {
  for (const id of ['constructor', 'toString', '__proto__']) {
    const a = app(); const pending = deferred();
    a.tickets[0] = { ...a.tickets[0], id, status: 'human_review' };
    a.lifecycleDraftBarrier = () => pending.promise;
    a._lifecyclePost = async () => ({ outcome: 'success' });
    assert.equal(a.lifecycleBusy(id), false, id);
    const execution = a.dispatchLifecycle(id, 'retry');
    assert.equal(a.lifecycleBusy(id), true, id);
    assert.equal(Object.hasOwn(a.lifecyclePending, id), true, id);
    assert.equal((await a.dispatchLifecycle(id, 'review')).outcome, 'busy', id);
    pending.resolve(true);
    assert.equal((await execution).outcome, 'success', id);
    assert.equal(a.lifecycleBusy(id), false, id);
    a.lifecycleDraftBarrier = kontoraLifecycle().lifecycleDraftBarrier;
    assert.equal((await a.dispatchLifecycle(id, 'retry')).outcome, 'success', id);
    assert.equal(a.canRestartGraph({ ...a.tickets[0], graph_definition: {} }), true, id);
    const oldFetch = globalThis.fetch;
    globalThis.fetch = async () => ({ ok: true });
    try {
      assert.equal((await a.startPlannotatorReview(a.tickets[0])).outcome, 'success', id);
      assert.equal(Object.hasOwn(a.plannotatorInFlight, id), true, id);
      assert.equal(a.canRestartGraph({ ...a.tickets[0], graph_definition: {} }), false, id);
      assert.equal((await a.dispatchLifecycle(id, 'retry')).outcome, 'refused', id);
    } finally { globalThis.fetch = oldFetch; }
  }
});

test('Plannotator events use own markers for prototype-named ticket IDs', () => {
  for (const id of ['constructor', 'toString', '__proto__']) {
    const a = app(); const handlers = new Map();
    const oldEventSource = globalThis.EventSource;
    globalThis.EventSource = class { addEventListener(name, fn) { handlers.set(name, fn); } close() {} };
    const emit = (name, extra = {}) => handlers.get(name)({ data: JSON.stringify({ ticket_id: id, ...extra }) });
    try {
      a.connectSSE();
      emit('plannotator_finished', { outcome: 'error' });
      assert.equal(a.error, 'Plannotator failed', id);
      emit('plannotator_started');
      assert.equal(Object.hasOwn(a.plannotatorInFlight, id), true, id);
      assert.equal(a.plannotatorInFlight[id], 'Plannotator', id);
      a.plannotatorInFlight[id] = 'Review';
      emit('plannotator_started');
      emit('plannotator_finished', { outcome: 'error', message: 'denied' });
      assert.equal(a.error, 'Review failed: denied', id);
      assert.equal(Object.hasOwn(a.plannotatorInFlight, id), false, id);
    } finally { globalThis.EventSource = oldEventSource; }
  }
});

test('uncertain Plannotator starts reconcile by exact ID without replay or lost SSE ownership', async () => {
  for (const mode of ['not-delivered', 'pending-refresh', 'refresh-fails', 'confirmed', 'confirmed-during-refresh', 'late-confirmation', 'finished', 'replaced']) {
    const a = app(); let posts = 0; let reads = 0; let pendingOwned; let replacement;
    const oldFetch = globalThis.fetch; const oldEventSource = globalThis.EventSource;
    const handlers = new Map();
    globalThis.EventSource = class { addEventListener(name, fn) { handlers.set(name, fn); } close() {} };
    const emit = name => handlers.get(name)({ data: JSON.stringify({ ticket_id: 'a' }) });
    a.fetchTicketSources = async () => {};
    a.updateFavicon = () => {};
    a.tickets[0] = { ...a.tickets[0], status: 'human_review' };
    globalThis.fetch = async (url, options) => {
      if (options?.method === 'POST') {
        posts++;
        if (mode === 'replaced' && posts === 2) return { ok: true };
        if (mode === 'pending-refresh') {
          await a.fetchTasks();
          pendingOwned = Object.hasOwn(a.plannotatorInFlight, 'a');
        }
        if (mode === 'confirmed') emit('plannotator_started');
        if (mode === 'finished') { emit('plannotator_started'); emit('plannotator_finished'); }
        throw new Error('connection lost');
      }
      if (url === '/api/tickets') return { ok: true, json: async () => ({ tickets: a.tickets.map(t => ({ ...t })) }) };
      assert.equal(url, '/api/tickets/a'); reads++;
      if (mode === 'refresh-fails' && reads === 1) throw new Error('read failed');
      if (mode === 'confirmed-during-refresh') emit('plannotator_started');
      if (mode === 'replaced' && reads === 1) {
        emit('plannotator_finished');
        replacement = await a._startPlannotatorTransport(a.tickets[0], 'plannotator-review', 'New review');
      }
      return { ok: true, json: async () => ({ ...a.tickets[0] }) };
    };
    try {
      a.connectSSE();
      const result = await a.startPlannotatorReview(a.tickets[0]);
      assert.equal(result.outcome, 'uncertain', mode);
      assert.match(result.error, /result uncertain/, mode);
      if (mode === 'replaced') assert.equal(a.error, null, 'the newer start owns the error banner');
      else assert.match(a.error, /result uncertain/, mode);
      if (mode === 'pending-refresh') assert.equal(pendingOwned, true, 'a pending POST retains ownership');
      if (mode === 'replaced') assert.equal(replacement?.outcome, 'success');
      if (mode === 'refresh-fails') {
        assert.equal(Object.hasOwn(a.plannotatorInFlight, 'a'), true);
        await a.resyncTickets();
      }
      if (mode === 'late-confirmation') {
        assert.equal(Object.hasOwn(a.plannotatorInFlight, 'a'), false);
        emit('plannotator_started');
        await a.resyncTickets();
      }
      const active = ['confirmed', 'confirmed-during-refresh', 'late-confirmation', 'replaced'].includes(mode);
      assert.equal(Object.hasOwn(a.plannotatorInFlight, 'a'), active, mode);
      assert.equal(reads, 1, 'the ambiguous POST reads its exact ticket');
      assert.equal(posts, mode === 'replaced' ? 2 : 1, 'refresh must not replay the POST');
      assert.equal(a.lifecycleBusy('a'), false, mode);
      a._moveTaskTransport = async () => ({ outcome: 'success' });
      assert.equal((await a.dispatchLifecycle('a', 'cancel')).outcome, active ? 'refused' : 'success', mode);
    } finally { globalThis.fetch = oldFetch; globalThis.EventSource = oldEventSource; }
  }
});

test('off-page routes hydrate the source-qualified ticket without populating the board', async t => {
  for (const [hash, source, url] of [
    ['#/t/a', 'primary', '/api/tickets/a'],
    ['#/s/team%20folder/t/a', 'team folder', '/api/sources/team%20folder/tickets/a'],
  ]) await t.test(hash, async t => {
    const other = { id: 'a', source: source === 'primary' ? 'team folder' : 'primary', title: 'Namesake' };
    const full = { id: 'a', source, title: 'Off-page ticket', status: 'done', body: 'Full content' };
    const a = app({ currentView: 'board', tickets: source === 'primary' ? [] : [other],
      secondaryTickets: source === 'primary' ? [other] : [], writeHash() {}, terminalWanted: () => false,
      async selectTicket(ticket, _navigation, lookupCurrent) {
        assert.equal(lookupCurrent(), true, 'reuse the accepted exact read');
        this.selectedTicket = ticket;
      },
    });
    const fetch = t.mock.method(globalThis, 'fetch', async (path, { signal }) => {
      assert.equal(path, url);
      assert.ok(signal instanceof AbortSignal);
      return { ok: true, json: async () => full };
    });
    assert.equal(await a.navigateDestination(a.parseHash(hash)), true);
    assert.equal(fetch.mock.callCount(), 1);
    assert.deepEqual(a.selectedTicket, full);
    assert.deepEqual(a.allBoardTickets(), [other]);
    assert.equal(a.routeHash(), hash);
  });
});

test('off-page routing cancels the previous lookup and retains the new route on a transient error', async t => {
  const a = app({ currentView: 'board', selectedTicket: { id: 'existing', status: 'done' }, writeHash() {},
    terminalWanted: () => false, closeDetail() { this.selectedTicket = null; },
  });
  const delayed = deferred();
  let signal;
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    switch (url) {
      case '/api/tickets/delayed': signal = options.signal; return delayed.promise;
      case '/api/tickets/retry': return { ok: false, status: 503 };
      case '/api/tickets/gone': return { ok: false, status: 404 };
      default: assert.fail('Unexpected GET ' + url);
    }
  });
  const old = a.navigateDestination(a.parseHash('#/t/delayed'));
  await until(() => !!signal);
  assert.equal(await a.navigateDestination(a.parseHash('#/t/retry')), true);
  assert.equal(signal.aborted, true);
  assert.equal(await old, false);
  delayed.resolve({ ok: true, json: async () => ({ id: 'delayed', status: 'done' }) });
  assert.equal(a.selectedTicket, null, 'the previous ticket must not appear under the new URL');
  assert.equal(a.routeHash(), '#/t/retry');
  assert.equal(await a.navigateDestination(a.parseHash('#/t/gone')), true);
  assert.equal(a.selectedTicket, null);
  assert.match(a.error, /gone is missing/);
});

test('reviewed moves survive board paging and reject changed or missing exact subjects', async t => {
  for (const mode of ['unchanged', 'changed', 'missing', 'namesake']) await t.test(mode, async t => {
    const target = { id: 'a', source: 'team', status: 'open', move_statuses: ['done'] };
    const a = app({ secondaryTickets: [target], applyTicketUpdate() {}, lifecycleDraftBarrier: async () => {
      a.secondaryTickets = [];
      return true;
    } });
    const command = a.lifecycleCommand(target, 'move:done');
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push(url);
      if (options.method === 'POST') return { ok: true, json: async () => ({ ...target, status: 'done' }) };
      assert.equal(url, '/api/sources/team/tickets/a');
      assert.equal(options.cache, 'no-store');
      if (mode === 'missing') return { ok: false, status: 404 };
      return { ok: true, json: async () => ({ ...target,
        status: mode === 'changed' ? 'cancelled' : 'open', source: mode === 'namesake' ? 'primary' : 'team' }) };
    });
    const outcome = await a.dispatchLifecycle(target, command);
    assert.equal(outcome.outcome, mode === 'unchanged' ? 'success' : 'obsolete');
    assert.deepEqual(calls, ['/api/sources/team/tickets/a', ...(mode === 'unchanged' ? ['/api/sources/team/tickets/a/move'] : [])]);
    assert.equal(a.secondaryTickets.length, 0);
    assert.equal(a.tickets[0].status, 'paused', 'primary namesake is untouched');
  });
});

test('a scoped workflow command ignores detail-only trace but not a changed execution revision', async t => {
  for (const revision of [1, 2]) await t.test(String(revision), async t => {
    const graph = { execution_id: 'workflow', revision: 1, wait_authority: true };
    const ticket = { id: 'flow', status: 'todo', graph_execution: graph };
    const a = app({ boardScoped: true, tickets: [] });
    const command = a.lifecycleCommand(ticket, 'move:paused', ticket);
    const fresh = { ...ticket, graph_execution: { ...graph, revision,
      transitions: [{ node: 'step' }],
      overrides: [{ kind: 'set-stage', from: 'finish', to: 'step', revision: 1 }],
    } };
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, { method }) => {
      calls.push(url);
      return { ok: true, json: async () => ({ ...fresh, ...(method === 'POST' && { status: 'paused' }) }) };
    });
    const result = await a.dispatchLifecycle(ticket, command);
    assert.equal(result.outcome, revision === 1 ? 'success' : 'obsolete');
    assert.deepEqual(calls, ['/api/tickets/flow', ...(revision === 1 ? ['/api/tickets/flow/move'] : [])]);
  });
});

test('a reviewed Claim acknowledgement can Queue by exact ID before its primary board row exists', async t => {
  const claimed = { id: 'moved', source: 'primary', status: 'open', kontora: true };
  const a = app();
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (url, { method }) => {
    calls.push(url);
    if (method === 'POST') return { ok: true, json: async () => ({ ...claimed, status: 'todo' }) };
    return { ok: true, json: async () => claimed };
  });
  assert.equal((await a.dispatchLifecycle(claimed, 'queue-saved')).outcome, 'refused', 'an arbitrary snapshot is not trusted');
  const result = await a.dispatchLifecycle(claimed, 'queue-saved', { reviewedTicket: claimed });
  assert.equal(result.outcome, 'success');
  assert.deepEqual(calls, ['/api/tickets/moved', '/api/tickets/moved/run']);
  assert.equal(a.selectedTicket, null);
});

test('an off-page primary move reconciles a lost response without selecting or inserting the ticket', async t => {
  const ticket = { id: 'off-page', status: 'paused', kontora: true };
  const a = app({ selectedTicket: ticket });
  const command = a.lifecycleCommand(ticket, 'move:done');
  const calls = [];
  a.applyTicketUpdate = (updated, options) => {
    assert.equal(options.preserveBoardMembership, true);
    if (a.sameTicket(a.selectedTicket, updated)) a.selectedTicket = updated;
  };
  t.mock.method(globalThis, 'fetch', async (url, { method }) => {
    calls.push(url);
    if (method === 'POST') {
      a.selectedTicket = a.tickets[0];
      throw new Error('dropped response');
    }
    return { ok: true, json: async () => ({ ...ticket, status: 'done' }) };
  });
  const result = await a.dispatchLifecycle(ticket, command);
  assert.equal(result.outcome, 'uncertain');
  assert.equal(result.resolution, 'review-required');
  assert.deepEqual(calls, ['/api/tickets/off-page/move', '/api/tickets/off-page']);
  assert.equal(a.selectedTicket.id, 'a');
  assert.deepEqual(a.tickets.map(t => t.id), ['a', 'b']);
});

test('captured destinations cannot be reinterpreted after lifecycle changes', async () => {
  const a = app(); const command = a.lifecycleCommand('a', 'move:open');
  a.tickets[0] = { ...a.tickets[0], status: 'human_review' };
  assert.equal((await a.dispatchLifecycle('a', command)).outcome, 'obsolete');
});

function restartFromApp() {
  const a = app();
  Object.assign(a.tickets[0], { stage: 'stop', graph_definition: { entry: 'implement', nodes: [
    { id: 'implement', type: 'agent' }, { id: 'approved', type: 'condition' }, { id: 'fix-review', type: 'agent' },
    { id: 'fix-budget', type: 'loop' }, { id: 'gate', type: 'wait' }, { id: 'stop', type: 'end' },
  ] }, graph_execution: { execution_id: 'e1', revision: 9, current_node: 'stop', at_end: true } });
  a.selectedTicket = a.tickets[0];
  return a;
}

const restartPreview = { node: 'fix-review', node_type: 'agent', exits: [{ port: 'complete', to: 'review' }, { port: 'failed', to: 'stop' }],
  first: 'fix-review', status: 'todo', execution_id: 'e1', preview_token: 'token-1' };

for (const mode of ['cancel', 'confirm', 'changed ticket', 'lost acknowledgement', 'missing status', 'conflict']) {
  test(`workflow restart from here: ${mode}`, async t => {
    const a = restartFromApp(); const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options = {}) => {
      calls.push([options.method || 'GET', url, options.body ? JSON.parse(options.body) : undefined]);
      if (!options.method && url.includes('/workflow-restart-preview')) return { ok: true, json: async () => restartPreview };
      if (!options.method) return { ok: true, json: async () => ({ ...a.tickets[0] }) };
      if (mode === 'lost acknowledgement') throw new Error('connection lost');
      if (mode === 'missing status') return { ok: true, json: async () => ({ id: 'a' }) };
      if (mode === 'conflict') return { ok: false, status: 409, json: async () => ({ error: 'preview the restart again' }) };
      return { ok: true, json: async () => ({ ...a.tickets[0], status: 'todo', stage: 'fix-review',
        graph_execution: { execution_id: 'e2', revision: 1, current_node: 'fix-review', start_node: 'fix-review', previous_executions: [{ execution_id: 'e1' }] } }) };
    });
    assert.deepEqual(a.workflowRestartNodes().map(n => n.id), ['implement', 'fix-review', 'fix-budget', 'gate']);
    await a.openWorkflowRestartPreview('fix-review');
    assert.equal(a.workflowRestartPreviewFor('fix-review').preview.preview_token, 'token-1');
    assert.equal(a.workflowRestartExitsText(restartPreview), 'complete → review, failed → stop');
    assert.deepEqual(calls, [['GET', '/api/tickets/a/workflow-restart-preview?node=fix-review', undefined]]);
    if (mode === 'cancel') {
      a.workflowSelectNode('fix-review');
      assert.ok(a.workflowRestartPreviewFor('fix-review'), 'reselecting the target keeps its preview');
      a.workflowSelectNode('implement');
      assert.equal(a.workflowRestartPreview, null, 'selecting another node drops the preview');
      await a.openWorkflowRestartPreview('fix-review');
      a.cancelWorkflowRestartPreview();
      assert.equal(a.workflowRestartPreviewFor('fix-review'), null);
      assert.equal(calls.filter(([method]) => method === 'POST').length, 0, 'cancelling sends no restart');
      return;
    }
    if (mode === 'changed ticket') a.tickets[0] = { ...a.tickets[0], graph_execution: { ...a.tickets[0].graph_execution, revision: 10 } };
    const result = await a.confirmWorkflowRestartFrom();
    await a.confirmWorkflowRestartFrom();
    const posts = calls.filter(([method]) => method === 'POST');
    switch (mode) {
      case 'confirm':
        assert.equal(result.outcome, 'success');
        assert.deepEqual(posts, [['POST', '/api/tickets/a/workflow-restart-from', { node: 'fix-review', preview_token: 'token-1' }]]);
        assert.equal(a.tickets[0].graph_execution.execution_id, 'e2', 'the saved execution replaces the view');
        assert.equal(a.tickets[0].graph_execution.previous_executions[0].execution_id, 'e1');
        assert.equal(a.workflowTraceText(a.tickets[0].graph_execution), 'Started at fix-review (selected node)');
        assert.equal(a.toast, 'a: Restarted from fix-review');
        break;
      case 'changed ticket':
        assert.equal(result.outcome, 'obsolete');
        assert.deepEqual(posts, []);
        assert.match(a.workflowRestartPreviewFor('fix-review').error, /Preview again/);
        break;
      case 'lost acknowledgement':
      case 'missing status':
        assert.equal(result.outcome, 'uncertain');
        assert.equal(posts.length, 1, 'an uncertain write is never resent');
        assert.deepEqual(calls.at(-1).slice(0, 2), ['GET', '/api/tickets/a']);
        assert.equal(calls.filter(([, url]) => url.includes('preview')).length, 1, 'no replacement preview');
        break;
      case 'conflict':
        assert.equal(result.outcome, 'failed');
        assert.equal(posts.length, 1);
        assert.deepEqual(calls.at(-1), ['GET', '/api/tickets/a', undefined]);
        assert.equal(a.error, 'preview the restart again');
        break;
    }
    assert.equal(a.lifecycleBusy('a'), false);
  });
}

test('restart from here is offered only for stopped executions that own no transition', () => {
  const a = restartFromApp();
  const node = { id: 'fix-review', type: 'agent' };
  assert.equal(a.workflowCanRestartFrom(node), true);
  for (const [field, value] of [['wait_authority', true], ['continuation', true], ['execution_id', '']]) {
    a.tickets[0].graph_execution = { execution_id: 'e1', [field]: value };
    assert.equal(a.workflowCanRestartFrom(node), false, field);
  }
  a.tickets[0].graph_execution = { execution_id: 'e1' };
  a.workflowRestartPreview = { key: 'a', node: 'fix-review', preview: restartPreview };
  assert.ok(a.workflowRestartPreviewFor('fix-review'));
  a.tickets[0].graph_execution = { execution_id: 'e1', wait_authority: true };
  assert.equal(a.workflowRestartPreviewFor('fix-review'), null, 'a preview hides once the node is no longer a target');
  a.tickets[0].graph_execution = { execution_id: 'e1' };
  assert.equal(a.workflowCanRestartFrom({ id: 'stop', type: 'end' }), false);
  assert.equal(a.workflowCanRestartFrom({ id: 'approved', type: 'condition' }), false);
  assert.equal(a._lifecycleAllowed(a.tickets[0], a.lifecycleCommand('a', { id: 'workflow-restart-from', body: { node: 'fix-review' } })), false, 'a token is required');
});
