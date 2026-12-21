import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { kontoraBoard } from '../ui/board.js';
import { kontoraPluginCommands } from '../ui/plugin_commands.js';
import { pluginProjection, projectionMarkup, supportedView, viewCommand } from '../ui/plugin_views.js';
import { kontoraPlugins } from '../ui/plugins.js';
import { kontoraSources } from '../ui/sources.js';
import { releaseControls } from './plugin_controls.mjs';

const ticket = { id: 'check-1', source: 'primary' };
const command = { id: 'sample/refresh', label: 'Refresh checks', scope: 'ticket', confirmation: 'Update the check?',
  fields: [{ name: 'tries', type: 'int', default: 2 }, { name: 'publish', type: 'bool', default: false },
    { name: 'tags', type: 'string_list' }, { name: 'options', type: 'object' }, { name: 'token', type: 'string', sensitive: true, default: 'never' }] };
const boardCommand = { id: 'sample/all', label: 'Refresh board', scope: 'board', fields: [] };
const view = kind => ({ id: 'sample/' + kind, kind, label: kind, commands: [command.id] });
const catalog = { board: 'primary-identity', revision: 'r1', commands: [command, boardCommand], target_revision: 'ticket-1' };
const model = (...components) => ({ components });
const ok = value => Response.json(value);
const text = text => ({ type: 'text', text });

function state(kinds = [], props = {}) {
  return Object.assign({}, kontoraSources(), kontoraPlugins(), kontoraPluginCommands(), {
    currentView: 'board', _navigationSeq: 1, _escapeHtml: kontoraBoard()._escapeHtml,
    selectedReviewScope: 'generation-1', reviewScope() { return this.selectedReviewScope; },
    pluginCatalog: { ...catalog, views: kinds.map(view) }, _board: { open: [ticket] }, expandedColumns: () => [{ key: 'open' }],
    mobileBoardListVisible: () => true, mobileListGroups() { return [{ rows: this._board.open }]; },
    ...props,
  });
}

for (const isMobile of [false, true]) {
  test(`batch only visible primary tickets on ${isMobile ? 'phone' : 'desktop'} and reuse the projection`, async t => {
    const app = state(['card_badge'], { isMobile });
    const cards = Array.from({ length: 205 }, (_, i) => ({ id: 'card-' + i }));
    app._board = { open: cards.concat(cards[0], { id: 'other', source: 'remote' }), closed: [ticket] };
    const batches = [];
    t.mock.method(globalThis, 'fetch', async (url, init) => {
      assert.equal(url, '/api/plugins/view');
      const { tickets, ...request } = JSON.parse(init.body);
      assert.deepEqual(request, { board: catalog.board, revision: 'r1', source: 'primary', view: 'sample/card_badge' });
      batches.push(tickets);
      return ok(model(...tickets.map(ticket => ({ type: 'badge', ticket, text: 'failed & reviewed', tone: 'error' }))));
    });
    await app.pluginSync();
    assert.deepEqual(batches.map(batch => batch.length), [100, 100, 5]);
    assert.deepEqual(batches.flat(), cards.map(c => c.id));
    assert.match(app.pluginCardMarkup(cards[100]), /text-err.*failed &amp; reviewed/);
    assert.equal(app.pluginCardMarkup({ ...cards[100], source: 'remote' }), '');
    app._navigationSeq++;
    await app.pluginSync();
    assert.equal(batches.length, 3);
    await app.pluginInvalidate();
    assert.equal(batches.length, 6);
  });
}

test('a slow server cannot hold up another owner’s badges or populate a folder duplicate', async t => {
  const app = state(['card_badge']);
  const owners = ['server-a', 'server-b'];
  const cards = Array.from({ length: 101 }, (_, i) => ({ id: 'same-' + i }));
  app._board.open = ['primary', ...owners, 'folder'].flatMap(source => cards.map(row => ({ ...row, source })));
  for (const owner of owners) app.pluginPeers[owner] = { pluginCatalog: app.pluginCatalog, pluginBadges: {} };
  const held = Promise.withResolvers();
  const sizes = {};
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    const source = url.split('/')[3]?.startsWith('server-') ? url.split('/')[3] : 'primary';
    const { tickets } = JSON.parse(init.body);
    (sizes[source] ??= []).push(tickets.length);
    if (source === 'server-b') await held.promise;
    return ok(model(...tickets.map(ticket => ({ type: 'badge', ticket, text: source }))));
  });
  const pending = app.pluginSync();
  await new Promise(resolve => setImmediate(resolve));
  const badge = source => app.pluginCardMarkup({ id: 'same-0', source });
  assert.match(badge('primary'), /primary/);
  assert.match(badge('server-a'), /server-a/);
  assert.equal(badge('server-b'), '');
  assert.equal(badge('folder'), '');
  held.resolve();
  await pending;
  assert.match(badge('server-b'), /server-b/);
  assert.deepEqual(sizes, { primary: [100, 1], 'server-a': [100, 1], 'server-b': [100, 1] });
});

function mockSessionStorage(t, setItem) {
  const storage = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage');
  t.after(() => {
    if (storage) Object.defineProperty(globalThis, 'sessionStorage', storage);
    else delete globalThis.sessionStorage;
  });
  const values = new Map();
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true,
    value: { getItem: key => values.get(key) ?? null, setItem: setItem || values.set.bind(values) } });
}

test('a remote command stays unsent if the browser cannot save the recovery ID', async t => {
  mockSessionStorage(t, () => { throw new Error('Storage full'); });
  const source = 'server-studio';
  const remote = { ...ticket, source, can_control: true };
  const app = state([], { ticketSources: [{ id: source, name: 'Studio', kind: 'server', available: true }] });
  const peer = { ...catalog, connected: true, operations: ['run', 'requests'] };
  app.pluginPeers[source] = { pluginCatalog: peer, pluginReady: true };
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => { calls.push(url); return ok(peer); });
  await app.pluginOpenCommand(command.id, remote);
  app.pluginDialog.confirmed = true;
  await app.pluginRunCommand();
  assert.deepEqual(calls, ['/api/servers/server-studio/plugins/catalog?ticket=check-1']);
  assert.match(app.pluginDialog.error, /not sent/i);
  assert.equal(app.pluginDialog.request, '');
  assert.deepEqual(app.pluginPending, []);
});

test('a remote menu action uses its own inspected ticket and refreshes only that instance', async t => {
  mockSessionStorage(t);
  const source = 'server-studio';
  const remote = { ...ticket, source, can_control: true };
  const app = state(['ticket_panel'], { selectedTicket: remote, ticketSources: [{ id: source, name: 'Studio', kind: 'server', available: true }] });
  const peer = { ...catalog, protocol: 1, connected: true, operations: ['catalog', 'view', 'events', 'run', 'requests'],
    board: 'studio', target_revision: 'reviewed', views: [view('ticket_panel'), { id: 'other/checks', kind: 'ticket_panel' }] };
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.ok(url.startsWith('/api/servers/server-studio/plugins/'));
    const body = init.body && JSON.parse(init.body);
    calls.push(body || url);
    if (!body) return ok(peer);
    if (body.view) return ok(model(text(body.view)));
    return ok({ request_id: body.request_id, status: 'complete' });
  });
  app.pluginSourcesChanged();
  await new Promise(resolve => setImmediate(resolve));
  const [action] = app.pluginMenu(remote);
  assert.equal(action.title, 'Refresh checks on Studio');
  assert.equal(action.ticket.source, source);
  app.pluginCatalog.commands = [{ ...command, scope: 'board' }];
  const rows = [...app.pluginMenu(), action];
  await app.pluginChoose(rows.find(row => row.id === action.id));
  assert.equal(app.pluginDialog.status, 'ready');
  app.pluginDialog.confirmed = true;
  await app.pluginRunCommand();
  assert.equal(app.pluginDialog.status, 'complete');
  assert.equal(app.pluginPending.length, 0);
  await app.pluginSync();
  assert.deepEqual(calls.map(c => c.view || c.command || c), ['/api/servers/server-studio/plugins/catalog',
    'sample/ticket_panel', 'other/checks', '/api/servers/server-studio/plugins/catalog?ticket=check-1', 'sample/refresh', 'sample/ticket_panel']);
  assert.deepEqual([calls[4].board, calls[4].source, calls[4].ticket, calls[4].target_revision], ['studio', 'primary', ticket.id, 'reviewed']);
  app.pluginDispose();
});

test('only the active ticket tab, panel and workflow evidence receive the primary ticket', async t => {
  const app = state(['ticket_tab', 'ticket_panel', 'workflow_evidence', 'today_widget', 'page', 'settings'], { selectedTicket: ticket });
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    requests.push(JSON.parse(init.body));
    return ok(model(text('Build failed')));
  });
  await app.pluginSync();
  assert.match(app.pluginMarkup('ticket'), /Build failed/);
  assert.equal(app.pluginMarkup('ticket_tab'), '');
  app.activeTab = 'plugin:sample/ticket_tab';
  await app.pluginSync();
  assert.match(app.pluginMarkup('ticket_tab'), /Build failed/);
  assert.deepEqual(requests.map(r => [r.view, r.tickets]), ['ticket_panel', 'workflow_evidence', 'ticket_tab'].map(k => ['sample/' + k, [ticket.id]]));
  app.selectedTicket = { ...ticket, source: 'elsewhere' };
  await app.pluginSync();
  assert.equal(app.pluginMarkup('ticket'), '');
  assert.deepEqual(app.pluginCommands(app.selectedTicket), []);
  assert.equal(requests.length, 3);
  app.currentView = 'today';
  await app.pluginSync();
  app.currentView = 'settings';
  app.settingsSection = 'general';
  await app.pluginSync();
  assert.deepEqual(requests.slice(3).map(r => [r.view, r.tickets]), [['sample/today_widget', undefined], ['sample/settings', undefined]]);
});

const review = { ...view('workflow_evidence'), id: 'sample/review', label: 'Checks & status', features: ['view_controls', 'review_report'] };
const reviewModel = value => ({ ...model(text(value), { type: 'button', command: command.id, report_binding: 'host-token' }), target_revisions: { [ticket.id]: catalog.target_revision } });
const reviewClick = { pluginControl: '0', pluginCommand: command.id, target: ticket.id };

for (const isMobile of [false, true]) {
  test(`review evidence is exclusive to primary Changes on ${isMobile ? 'phone' : 'desktop'}`, async t => {
    const tab = isMobile ? 'detailTab' : 'activeTab';
    const app = state(['workflow_evidence'], { selectedTicket: ticket, isMobile, selectedReviewID: '001' });
    app.pluginCatalog.views.push(review);
    const requests = [];
    t.mock.method(globalThis, 'fetch', async (_, init) => {
      const body = JSON.parse(init.body);
      requests.push(body);
      return ok(body.report_id ? reviewModel('Not fetched & waiting') : model(text('Ordinary evidence')));
    });
    await app.pluginSync();
    assert.equal(app.reviewPluginHTML(), '');
    assert.match(app.pluginMarkup('ticket'), /Ordinary evidence/);
    assert.doesNotMatch(app.pluginMarkup('ticket'), /sample\/review/);
    app[tab] = 'diff';
    app.selectedReviewID = 1;
    await app.syncReviewPlugins();
    assert.equal(app.reviewPluginHTML(), '');
    app.selectedReviewID = '001';
    await app.syncReviewPlugins();
    await app.syncReviewPlugins();
    assert.equal(requests.length, 2);
    assert.equal(requests[0].report_id, undefined);
    assert.deepEqual(requests[1], { board: catalog.board, revision: catalog.revision, source: 'primary', view: review.id, tickets: [ticket.id], report_id: '001' });
    assert.match(app.reviewPluginHTML(), /Checks &amp; status[\s\S]*Not fetched &amp; waiting[\s\S]*Refresh checks/);
    assert.doesNotMatch(app.pluginMarkup('workflow_evidence'), /sample\/review/);
    app[tab] = 'ticket';
    await app.syncReviewPlugins();
    assert.equal(app.reviewPluginHTML(), '');
    assert.equal(app.pluginModels[review.id], undefined);
    app[tab] = 'diff';
    await app.syncReviewPlugins();
    assert.equal(requests.length, 3);
    app.selectedTicket = { ...ticket, source: 'server-other' };
    app.pluginPeers['server-other'] = { pluginCatalog: { ...catalog, views: [review] }, pluginBadges: {} };
    await app.pluginSync();
    assert.equal(app.reviewPluginHTML(), '');
    assert.equal(app.pluginMarkup('ticket'), '');
    assert.equal(requests.length, 3);
  });
}

test('review controls bind only the inspected primary report and ticket revision', async t => {
  const app = state([], { selectedTicket: ticket, activeTab: 'diff', selectedReviewID: 'A',
    pluginCatalog: { ...catalog, views: [review], commands: [{ ...command, fields: [] }] } });
  t.mock.method(globalThis, 'fetch', async url => url.includes('/catalog?') ? ok(catalog) : ok(reviewModel('Snapshot')));
  await app.syncReviewPlugins();
  const first = app.pluginModels[review.id];
  assert.deepEqual(app.pluginCommands(ticket), []);
  await app.pluginOpenCommand(command.id, ticket);
  assert.equal(app.pluginDialog, null);
  await clickView(app, review.id, reviewClick);
  assert.equal(app.pluginDialog.status, 'ready');
  app.selectedReviewID = 'B';
  assert.doesNotMatch(app.reviewPluginHTML(), /Snapshot/);
  assert.equal(viewCommand(app, review, first, command.id, ticket.id, 0), null);
  await app.syncReviewPlugins();
  assert.equal(app.pluginDialog, null);
  const opened = [];
  app.pluginOpenCommand = (_, target, button, binding) => opened.push(binding);
  clickView(app, review.id, reviewClick, first.snapshot);
  clickView(app, review.id, reviewClick);
  assert.equal(opened.length, 1);
  assert.equal(opened[0].targetRevision, catalog.target_revision);
  assert.deepEqual(opened[0].inspection, { view: review.id, tickets: [ticket.id], report_id: 'B', control: { type: 'button', command: command.id, ticket: ticket.id, report_binding: 'host-token' } });
  app.selectedTicket = { id: 'check-2' };
  clickView(app, review.id, reviewClick);
  assert.equal(opened.length, 1);
  assert.doesNotMatch(app.reviewPluginHTML(), /Snapshot/);
});

test('same-ID replacements retire the inspected control, dialog and snapshot', async t => {
  const app = state([], { selectedTicket: ticket, activeTab: 'diff', selectedReviewID: 'A',
    pluginCatalog: { ...catalog, views: [review], commands: [{ ...command, fields: [] }] } });
  let reads = 0;
  t.mock.method(globalThis, 'fetch', async url => url.includes('/catalog?') ? ok(catalog) : ok(reviewModel('Snapshot ' + ++reads)));
  await app.syncReviewPlugins();
  const old = app.pluginModels[review.id];
  await clickView(app, review.id, reviewClick);
  assert.equal(app.pluginDialog.status, 'ready');
  app.selectedReviewScope = 'generation-2';
  assert.doesNotMatch(app.reviewPluginHTML(), /Snapshot 1/);
  assert.equal(viewCommand(app, review, old, command.id, ticket.id, 0), null);
  await app.syncReviewPlugins();
  assert.equal(app.pluginDialog, null);
  assert.match(app.reviewPluginHTML(), /Snapshot 2/);
});

test('review snapshots expire at the absolute deadline without polling or losing refresh', async t => {
  const app = state([], { selectedTicket: ticket, activeTab: 'diff', selectedReviewID: 'A', pluginCatalog: { ...catalog, views: [review] } });
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 199500 });
  const fetch = t.mock.method(globalThis, 'fetch', async () => ok({ ...reviewModel('Checks: passed'), expires_at: 200 }));
  await app.syncReviewPlugins();
  t.mock.timers.tick(499);
  assert.match(app.reviewPluginHTML(), /Checks: passed/);
  t.mock.timers.tick(1);
  assert.equal(app.pluginModels[review.id].expired, true);
  assert.doesNotMatch(app.reviewPluginHTML(), /passed/);
  assert.match(app.reviewPluginHTML(), /stale.*Refresh checks/);
  app.selectedReviewID = 'B';
  await app.syncReviewPlugins();
  assert.doesNotMatch(app.reviewPluginHTML(), /passed/);
  assert.equal(fetch.mock.callCount(), 2);
});

test('late review reads cannot populate another report or a reopened Changes pane', async t => {
  const app = state([], { selectedTicket: ticket, activeTab: 'diff', selectedReviewID: 'A', pluginCatalog: { ...catalog, views: [review] } });
  const held = [Promise.withResolvers(), Promise.withResolvers()];
  const reads = [];
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    reads.push(init);
    return held[reads.length - 1]?.promise || ok(reviewModel('Current'));
  });
  const first = app.syncReviewPlugins();
  app.selectedReviewID = 'B';
  const second = app.syncReviewPlugins();
  app.activeTab = 'ticket';
  await app.syncReviewPlugins();
  assert.ok(reads[0].signal.aborted && reads[1].signal.aborted);
  app.activeTab = 'diff';
  await app.syncReviewPlugins();
  held.forEach(h => h.resolve(ok(reviewModel('Obsolete'))));
  await Promise.all([first, second]);
  assert.deepEqual(reads.map(r => JSON.parse(r.body).report_id), ['A', 'B', 'B']);
  assert.match(app.reviewPluginHTML(), /Current/);
  assert.doesNotMatch(app.reviewPluginHTML(), /Obsolete/);
});

test('review projections require the negotiated features and exactly one inspected report target', () => {
  assert.equal(supportedView({ ...review, kind: 'ticket_panel' }), false);
  assert.equal(supportedView({ ...review, features: ['review_report'] }), false);
  assert.equal(supportedView({ ...review, features: [...review.features, 'unknown'] }), false);
  assert.throws(() => pluginProjection(review, reviewModel('Checks'), [ticket.id]));
  assert.throws(() => pluginProjection(review, reviewModel('Checks'), [ticket.id, 'other'], 'A'));
  assert.throws(() => pluginProjection(review, model(text('<script>')), [ticket.id], 'A'));
  assert.throws(() => pluginProjection(review, model({ type: 'button', command: command.id }), [ticket.id], 'A'));
  assert.throws(() => pluginProjection(review, { ...reviewModel('Checks'), expires_at: 'later' }, [ticket.id], 'A'));
});

for (const reason of ['navigation', 'removal', 'destroy']) {
  test(`drop late plugin projections after ${reason}`, async t => {
    const app = state(['ticket_panel'], { selectedTicket: ticket });
    const held = Promise.withResolvers();
    t.mock.method(globalThis, 'fetch', async url => url.endsWith('/catalog') ? ok({ ...catalog, revision: 'r2', views: [] }) : held.promise);
    const first = app.pluginSync();
    assert.match(app.pluginMarkup('ticket'), /Loading/);
    if (reason === 'navigation') { app._navigationSeq++; app.selectedTicket = { id: 'check-2' }; }
    if (reason === 'removal') await app.pluginLoadCatalog();
    if (reason === 'destroy') app.pluginDispose();
    held.resolve(ok(model(text('Old result'))));
    await first;
    assert.doesNotMatch(app.pluginMarkup('ticket'), /Old result/);
    assert.deepEqual(Object.keys(app.pluginModels), []);
  });
}

test('queue selection follows provider order and only offers the declared command for the selected ticket', async t => {
  const queue = view('queue');
  const app = state(['queue'], { currentView: 'plugin', pluginPage: queue.id, ticketLookupRefs: refs => refs.reverse(), $nextTick() {} });
  t.mock.method(globalThis, 'fetch', async () => ok({ components: [{ type: 'ticket_list', tickets: ['z', 'a', 'b'] }],
    target_revisions: { z: 'hash-z', a: 'hash-a' } }));
  await app.pluginSync();
  assert.equal(app.pluginQueueID, 'z');
  assert.match(app.pluginMarkup('page'), /pick="z"[\s\S]*pick="a"[\s\S]*pick="b"[\s\S]*data-target="z"/);
  const click = dataset => clickView(app, queue.id, dataset);
  click({ pluginPick: 'a' });
  assert.match(app.pluginMarkup('page'), /data-target="a"/);
  app.pluginOpenCommand = () => assert.fail('Unexpected command');
  click({ pluginCommand: boardCommand.id });
  click({ pluginCommand: command.id, target: 'z' });
  const opened = [];
  app.pluginOpenCommand = (id, target, trigger, binding) => opened.push([id, target.id, binding.targetRevision]);
  click({ pluginCommand: command.id, target: 'a' });
  click({ pluginPick: 'b' });
  assert.doesNotMatch(app.pluginMarkup('page'), /data-plugin-command/);
  click({ pluginCommand: command.id, target: 'b' });
  assert.deepEqual(opened, [[command.id, 'a', 'hash-a']]);
});

function clickView(app, pluginView, dataset, snapshot = app.pluginModels[pluginView].snapshot) {
  const section = { dataset: { pluginView, pluginSnapshot: String(snapshot) } };
  const button = { dataset, closest: () => section };
  return app.pluginViewClick({ target: { closest: () => button } });
}

async function releaseApp(t, kind, isMobile = false) {
  const { command, view, model, table } = releaseControls(ticket.id, kind);
  const board = ['page', 'queue'].includes(kind);
  const app = state([], { isMobile, selectedTicket: ticket, currentView: board ? 'plugin' : 'board', pluginPage: view.id,
    activeTab: 'plugin:' + view.id, detailTab: 'plugin:' + view.id,
    pluginCatalog: { ...catalog, commands: [command], views: [view], target_revision: 'ticket-' + ticket.id } });
  const reads = [], runs = [];
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (url.startsWith('/api/plugins/catalog?ticket=')) return ok(app.pluginCatalog);
    const request = JSON.parse(init.body);
    if (url === '/api/plugins/view') {
      reads.push(request);
      return ok(model);
    }
    runs.push(request);
    return ok({ request_id: request.request_id, status: 'complete' });
  });
  await app.pluginSync();
  const open = index => clickView(app, view.id, { pluginCommand: command.id, target: ticket.id, pluginControl: String(index) });
  const html = () => app.pluginMarkup(board ? 'page' : kind === 'ticket_tab' ? kind : 'ticket');
  const change = (tableAction, value) => {
    const section = { dataset: { pluginView: view.id, pluginSnapshot: String(app.pluginModels[view.id].snapshot) } };
    const button = { dataset: { pluginTable: '0', tableAction }, value, closest: () => section };
    app.pluginViewClick(value == null ? { target: { closest: () => button } } : { type: 'input', target: button });
  };
  return { app, view, table, model, change, open, html, reads, runs };
}

for (const isMobile of [false, true]) {
  for (const kind of ['page', 'queue', 'ticket_panel', 'ticket_tab', 'workflow_evidence']) {
    test(`plugin controls on ${isMobile ? 'phone' : 'desktop'} preserve the original ${kind} row and typed preset`, async t => {
      const { app, view, table, change, open, html, reads, runs } = await releaseApp(t, kind, isMobile);
      assert.match(html(), /Zulu[\s\S]*data-plugin-control="0"[\s\S]*Build counts[\s\S]*Ready/);
      change('sort-0');
      assert.match(html(), /aria-sort="ascending"[\s\S]*Alpha[\s\S]*data-plugin-control="1"/);
      change('next');
      assert.match(html(), /Bravo[\s\S]*disabled[\s\S]*Waiting for approval/);
      assert.doesNotMatch(html(), /data-plugin-command/);
      await open(2);
      assert.equal(app.pluginDialog, null);
      change('previous');
      change('sort-0');
      assert.match(html(), /aria-sort="descending"[\s\S]*Zulu/);
      change('search', 'none');
      assert.match(html(), /No matching rows/);
      change('search', 'ALP');
      assert.match(html(), /Alpha[\s\S]*data-plugin-control="1"/);
      assert.equal(reads.length, 1);
      await open(1);
      const dialog = app.pluginDialog;
      assert.equal(dialog.status, 'ready');
      const [commit, region, note] = dialog.fields;
      assert.equal(commit.input, 'aaa');
      assert.equal(commit.locked, true);
      assert.deepEqual(region.options, ['east', 'west']);
      assert.equal(region.input, '');
      commit.input = 'zzz';
      region.input = 'outside';
      dialog.confirmed = true;
      await app.pluginRunCommand();
      assert.match(dialog.error, /region/);
      assert.equal(runs.length, 0);
      region.input = 'west';
      note.input = 'approved';
      app.pluginRefresh('primary', { kind: 'state', plugin: 'other' });
      await Promise.all([app.pluginRunCommand(), app.pluginRunCommand()]);
      assert.equal(dialog.status, 'complete');
      assert.equal(runs.length, 1);
      assert.deepEqual(reads[1], reads[0]);
      assert.deepEqual(runs[0].inspection, { view: view.id, ...(reads[0].tickets && { tickets: [ticket.id] }), control: table.actions[1] });
      assert.deepEqual(runs[0].args, { commit: 'aaa', region: 'west', note: 'approved', publish: false, attempt: 0 });
      assert.equal(runs[0].target_revision, 'ticket-' + ticket.id);
    });
  }
}

for (const [name, patch] of Object.entries({
  preset: { preset: { commit: 'zzz', publish: false, attempt: 0 } }, choices: { choices: { region: ['east'] } },
  disabled: { disabled_reason: 'Approval expired' }, label: { label: 'New operation' }, row: { row: 1 }, ticket: { ticket: 'other' },
})) {
  test(`a control change blocks dispatch at the same ticket revision: ${name}`, async t => {
    const { app, table, open, runs } = await releaseApp(t, 'page');
    await open(1);
    app.pluginDialog.fields[1].input = 'east';
    app.pluginDialog.confirmed = true;
    Object.assign(table.actions[1], patch);
    await app.pluginRunCommand();
    assert.equal(app.pluginDialog.status, 'failed');
    assert.equal(app.pluginDialog.confirmed, false);
    assert.equal(runs.length, 0);
  });
}

for (const fixed of [false, true]) {
  for (const removed of [false, true]) {
    test(`standalone queue control checks the selected ticket: fixed=${fixed}, removed=${removed}`, async t => {
      const { app, view, model, open, html, runs } = await releaseApp(t, 'queue');
      const control = { type: 'button', command: view.commands[0], preset: { commit: 'abc' }, ...(fixed && { ticket: ticket.id }) };
      const list = { type: 'ticket_list', tickets: ['other', ticket.id] };
      model.components.unshift(list, control);
      model.target_revisions.other = 'other-revision';
      app.ticketLookupRefs = refs => refs;
      app.$nextTick = () => {};
      await app.pluginInvalidate();
      assert.equal(app.pluginQueueID, 'other');
      if (fixed) assert.doesNotMatch(html(), /data-plugin-control="0"/);
      clickView(app, view.id, { pluginPick: ticket.id });
      assert.match(html(), /data-target="check-1" data-plugin-control="0"/);
      await open(0);
      assert.equal(app.pluginDialog.status, 'ready');
      app.pluginDialog.confirmed = true;
      // A separate row action still supplies a revision for this ticket.
      if (removed) list.tickets.pop();
      await app.pluginRunCommand();
      if (removed) {
        assert.equal(app.pluginDialog.status, 'failed');
        assert.equal(runs.length, 0);
      } else {
        assert.equal(runs[0].ticket, ticket.id);
        assert.deepEqual(runs[0].inspection, { view: view.id, control });
      }
    });
  }
}

test('a queued row action keeps its inspected ticket and preset when the actions array changes order', async t => {
  const { app, view, model, runs } = await releaseApp(t, 'queue');
  const command = app.pluginCatalog.commands[0];
  command.id = 'ci/retry';
  command.fields = [{ name: 'job', type: 'string', required: true }, { name: 'region', type: 'string', required: true }];
  view.id = app.pluginPage = 'ci/jobs';
  view.commands = [command.id];
  const action = { type: 'form', command: command.id, label: 'Retry', ticket: 'two', row: 2, preset: { job: 'a' }, choices: { region: ['east', 'west'] } };
  const actions = [{ ...action, row: 1, preset: { job: 'z' } }, action,
    { type: 'button', command: command.id, label: 'Retry', ticket: 'one', row: 3, disabled_reason: 'Already passed' }];
  model.components = [{ type: 'ticket_list', tickets: ['one', 'two'] },
    { type: 'chart', label: 'Results', columns: ['Result', 'Count'], rows: [['Passed', '1']] },
    { type: 'table', columns: ['Job', 'Status'], rows: [['Zulu', 'failed'], ['alpha', 'failed'], ['Beta', 'green']],
      searchable: true, sortable: true, page_size: 1, actions }];
  model.target_revisions = { one: 'view-one', two: 'view-two' };
  app.pluginCatalog.target_revision = 'view-two';
  app.ticketLookupRefs = refs => refs;
  await app.pluginInvalidate();
  assert.equal(app.pluginQueueID, 'one');
  const viewID = app.pluginPage;
  await clickView(app, viewID, { pluginTable: '2', tableAction: 'sort-0' });
  assert.match(app.pluginMarkup('page'), /alpha[\s\S]*data-target="two" data-plugin-control="1"/);
  await clickView(app, viewID, { pluginCommand: command.id, target: 'two', pluginControl: '1' });
  app.pluginDialog.fields[1].input = 'west';
  app.pluginDialog.confirmed = true;
  [actions[0], actions[1]] = [actions[1], actions[0]];
  await app.pluginRunCommand();
  assert.deepEqual(runs[0].inspection, { view: viewID, control: action });
  assert.equal(runs[0].ticket, 'two');
  assert.equal(runs[0].target_revision, 'view-two');
  assert.deepEqual(runs[0].args, { job: 'a', region: 'west' });
});

test('structured commands edit nested objects and repeated fields without entering JSON', async t => {
  const { app, open, runs } = await releaseApp(t, 'ticket_tab');
  app.pluginCatalog.commands[0].fields.push(
    { name: 'options', type: 'object', fields: [{ name: 'ref', type: 'string', required: true }] },
    { name: 'tests', type: 'list', max_items: 2, items: { type: 'object', fields: [{ name: 'name', type: 'string', required: true }] } },
    { name: 'tags', type: 'string_list', default: ['quick'] }, { name: 'token', type: 'credential' },
  );
  await open(0);
  const field = label => app.pluginCommandRows().find(f => f.label === label);
  assert.equal(field('options.ref'), undefined);
  field('options').enabled = true;
  field('options.ref').input = 'main';
  field('region').input = 'west';
  for (let i = 0; i < 3; i++) app.pluginAddCommandItem(field('tests'));
  assert.equal(field('tests').children.length, 2);
  field('tests').children.pop();
  assert.equal(field('tests[2].name'), undefined);
  assert.equal(field('token').secret, true);
  app.pluginDialog.confirmed = true;
  await app.pluginRunCommand();
  assert.match(app.pluginDialog.error, /tests\[1\]\.name/);
  field('tests[1].name').input = 'unit';
  await app.pluginRunCommand();
  assert.deepEqual(runs[0].args, { commit: 'zzz', region: 'west', publish: false, attempt: 0,
    options: { ref: 'main' }, tests: [{ name: 'unit' }], tags: ['quick'] });
});

test('closing a form during the final inspection cannot dispatch the old or the next command', async t => {
  const { app, model, open, runs } = await releaseApp(t, 'ticket_panel');
  await open(0);
  app.pluginDialog.fields[1].input = 'west';
  app.pluginDialog.confirmed = true;
  const held = Promise.withResolvers();
  globalThis.fetch.mock.mockImplementationOnce(() => held.promise);
  const pending = app.pluginRunCommand();
  assert.equal(app.pluginDialog.status, 'loading');
  app.pluginCloseCommand();
  await open(1);
  held.resolve(ok(model));
  await pending;
  assert.equal(app.pluginDialog.status, 'ready');
  assert.equal(app.pluginDialog.fields[0].input, 'aaa');
  assert.equal(app.pluginDialog.confirmed, false);
  assert.equal(runs.length, 0);
});

test('a standalone control must still match after the local projection refreshes', async t => {
  const { app, table, model, open, runs } = await releaseApp(t, 'ticket_panel');
  const { row, ...control } = table.actions[0];
  model.components = [control];
  await app.pluginInvalidate();
  await open(0);
  app.pluginDialog.fields[1].input = 'east';
  app.pluginDialog.confirmed = true;
  control.choices.region.reverse();
  await app.pluginInvalidate();
  await app.pluginRunCommand();
  assert.equal(app.pluginDialog.status, 'failed');
  assert.equal(runs.length, 0);
});

test('refuse invalid control options and controls outside the declared view feature', () => {
  const { view, model, table } = releaseControls(ticket.id);
  const app = state([], { pluginCatalog: { ...catalog, views: [{ ...view, features: ['view_controls', 'future'] }] } });
  assert.deepEqual(app.pluginViews(view.kind), []);
  assert.throws(() => pluginProjection({ ...view, features: [] }, model));
  assert.throws(() => pluginProjection({ ...view, kind: 'card_badge' }, model));
  for (const patch of [{ row: 0 }, { row: 4 }, { ticket: '' }, { command: 'other/deploy' }, { children: [text('child')] },
    { preset: { commit: [] } }, { choices: { region: [] } }, { disabled_reason: '<img>' }]) {
    const actions = [{ ...table.actions[0], ...patch }];
    assert.throws(() => pluginProjection(view, { components: [{ ...table, actions }] }), JSON.stringify(patch));
  }
});

const targets = JSON.parse(readFileSync(new URL('../../pluginwire/testdata/view_targets.json', import.meta.url), 'utf8'));
for (const row of targets) {
  test('view command target: ' + row.name, async t => {
    const commands = [{ id: 'ci/refresh', scope: 'ticket', label: 'Refresh' }, { id: 'ci/board', scope: 'board', label: 'Board' }];
    const control = components => components.flatMap(c => c.command ? [c.command] : control(c.children || []));
    const view = { id: 'ci/checks', kind: row.kind, label: 'Checks', commands: control(row.components) };
    const app = state([], { currentView: row.detail ? 'board' : 'plugin', pluginPage: view.id,
      selectedTicket: { id: row.detail || 'one' }, ticketLookupRefs: refs => refs,
      pluginCatalog: { ...catalog, commands, views: [view] } });
    const revisions = { one: 'hash-one', two: 'hash-two' };
    const lookups = [], runs = [];
    t.mock.method(globalThis, 'fetch', async (url, init) => {
      if (url === '/api/plugins/view') return ok({ components: row.components, target_revisions: row.missing ? undefined : revisions });
      if (url.startsWith('/api/plugins/catalog?ticket=')) {
        lookups.push(url);
        return ok({ ...app.pluginCatalog, target_revision: revisions[row.target] });
      }
      const body = JSON.parse(init.body);
      runs.push(body);
      return ok({ request_id: body.request_id, status: 'complete' });
    });
    await app.pluginSync();
    if (row.selection) app.pluginQueueID = row.selection;
    const html = app.pluginMarkup(row.detail ? 'ticket' : 'page');
    const [id] = view.commands;
    const action = html.match(/data-plugin-command="([^"]+)" data-target="([^"]*)"/);
    if (!row.target && id === 'ci/refresh') {
      assert.equal(action, null, html);
      await clickView(app, view.id, { pluginCommand: id, target: row.selection || 'two' });
      assert.equal(app.pluginDialog, null);
      assert.deepEqual(lookups, []);
      assert.deepEqual(runs, []);
      return;
    }
    assert.deepEqual(action?.slice(1), [id, row.target], html);
    await clickView(app, view.id, { pluginCommand: id, target: action[2] });
    await app.pluginRunCommand();
    assert.deepEqual(lookups, row.target ? ['/api/plugins/catalog?ticket=' + row.target] : []);
    assert.equal(runs.length, 1);
    assert.equal(runs[0].command, id);
    assert.equal(runs[0].ticket, row.target || undefined);
    assert.equal(runs[0].target_revision, revisions[row.target]);
  });
}

test('a single ticket in a board snapshot does not make it the command target', () => {
  const menu = view('command_menu');
  const projection = pluginProjection(menu, { target_revisions: { [ticket.id]: 'rev' },
    components: [{ type: 'ticket_list', tickets: [ticket.id] }, { type: 'button', command: command.id }] }, [ticket.id]);
  assert.doesNotMatch(projectionMarkup(state(), menu, projection), /data-plugin-command/);
});

test('a fixed queue action only applies to its listed, selected ticket', async t => {
  const queue = view('queue');
  const app = state(['queue'], { currentView: 'plugin', pluginPage: queue.id, ticketLookupRefs: refs => refs, $nextTick() {} });
  t.mock.method(globalThis, 'fetch', async () => ok({ target_revisions: { a: 'rev-a', b: 'rev-b' }, components: [
    { type: 'ticket_list', tickets: ['a', 'b'] },
    { type: 'text', text: 'Checks', ticket: 'b', children: [{ type: 'form', command: command.id }] },
  ] }));
  await app.pluginSync();
  assert.doesNotMatch(app.pluginMarkup('page'), /data-plugin-command/);
  await clickView(app, queue.id, { pluginCommand: command.id, target: 'a' });
  assert.equal(app.pluginDialog, null);
  clickView(app, queue.id, { pluginPick: 'b' });
  assert.match(app.pluginMarkup('page'), /data-target="b"/);
});

test('a board filter groups the full selection, including tickets outside the visible windows', async t => {
  const filter = view('board_filter');
  const ids = Array.from({ length: 130 }, (_, i) => `check-${i}`);
  const sizes = [];
  const app = state(['board_filter'], { currentView: 'plugin', pluginPage: filter.id,
    _columnForStatus: status => ({ label: status }),
    ticketLookupRefs(refs) {
      sizes.push(refs.length);
      return refs.map(({ id }) => ({ id, title: '<title>', status: id === 'check-1' ? 'Open' : 'Done' }));
    },
  });
  t.mock.method(globalThis, 'fetch', async () => ok(model({ type: 'ticket_list', tickets: ids })));
  await app.pluginSync();
  assert.deepEqual(sizes, [64, 64, 2]);
  const html = app.pluginMarkup('page');
  assert.match(html, /Done · 129/);
  assert.match(html, /Open · 1/);
  assert.match(html, /data-plugin-ticket="check-129"/);
  assert.ok(html.includes('&lt;title&gt;'));
});

test('menus separate board navigation and ticket actions, even for a secondary namesake', () => {
  const app = state(['page', 'command_menu', 'ticket_tab', 'ticket_panel']);
  assert.deepEqual(app.pluginMenu().map(row => row.pluginID), ['sample/page', 'sample/command_menu', boardCommand.id]);
  assert.deepEqual(app.pluginMenu(ticket).map(row => row.pluginID), [command.id]);
  assert.deepEqual(app.pluginMenu({ ...ticket, source: 'remote' }), []);
  assert.deepEqual(app.pluginMenu({ ...ticket, can_control: false }), []);
  assert.deepEqual(app.pluginMenu(null, 'refresh checks'), []);
  assert.deepEqual(app.pluginMenu(ticket, 'sample/ref').map(row => row.meta), [ticket.id]);
});

test('host rendering escapes provider text and offers a form through the declared command', () => {
  const page = view('page');
  const projection = pluginProjection(page, { target_revisions: { [ticket.id]: 'rev' }, components: [
    { type: 'stat', label: 'Check total', value: '12' },
    { type: 'table', columns: ['Name'], rows: [['" x-init="run()']] },
    { type: 'key_value', label: 'Revision', value: 'a&b' },
    { type: 'progress', value: '42' },
    { type: 'link', url: 'https://example.test/report', children: [text('details')] },
    { type: 'form', command: command.id, ticket: ticket.id },
  ] });
  const html = projectionMarkup(state(), page, projection);
  for (const str of ['Check total', 'a&amp;b', 'value="42"', 'rel="noopener noreferrer"', 'details', 'data-plugin-command="sample/refresh"']) {
    assert.ok(html.includes(str), html);
  }
  assert.ok(!html.includes('x-init="'));
});

for (const component of [text('<img onerror=run()>'), text('\x1b[31mred'), text('bad\u202eorder'),
  { type: 'link', url: 'javascript:alert(0)' }, { type: 'link', url: 'https://a:b@host' }, { type: 'link', url: 'https://example.test/?secret=1' },
  { type: 'button', command: 'evil/refresh' }, { type: 'form', command: boardCommand.id }, { type: 'progress', value: '101' },
  { type: 'table', columns: ['a'], rows: [['too', 'long']] }, { type: 'unknown' }]) {
  test('refuse unsafe or invalid projection ' + JSON.stringify(component), () => {
    assert.throws(() => pluginProjection(view('page'), model(component)));
  });
}

for (const revision of ['', ' ', '\n', 1, {}, null]) {
  test('a malformed revision cannot authorize a view command: ' + JSON.stringify(revision), () => {
    const panel = view('ticket_panel');
    const projection = pluginProjection(panel, { target_revisions: { [ticket.id]: revision },
      components: [{ type: 'button', command: command.id }] }, [ticket.id]);
    assert.doesNotMatch(projectionMarkup(state(), panel, projection), /data-plugin-command/);
  });
}

for (const conflict of ['catalog', 'missing catalog revision', 'refresh during confirmation', 'admission', 'execution']) {
  test(`a stale view requires a new inspection and confirmation: ${conflict}`, async t => {
    const panel = view('ticket_panel');
    const app = state(['ticket_panel'], { selectedTicket: ticket });
    let revision = 'old';
    const beforeOpen = conflict === 'catalog' || conflict === 'missing catalog revision';
    let missing = conflict === 'missing catalog revision';
    const runs = [];
    t.mock.method(globalThis, 'fetch', async (url, init) => {
      if (url === '/api/plugins/view') return ok({ components: [text(revision), { type: 'button', command: command.id }],
        target_revisions: { [ticket.id]: revision } });
      if (url === '/api/plugins/catalog?ticket=' + ticket.id) return ok({ ...catalog, target_revision: missing ? undefined : revision });
      const body = JSON.parse(init.body);
      runs.push(body);
      if (body.target_revision !== revision) {
        if (conflict === 'execution') return ok({ request_id: body.request_id, status: 'failed', error: { code: 'conflict' } });
        return Response.json({ error: 'Ticket changed' }, { status: 409 });
      }
      return ok({ request_id: body.request_id, status: 'complete' });
    });
    await app.pluginSync();
    const open = snapshot => clickView(app, panel.id, { pluginCommand: command.id, target: ticket.id }, snapshot);
    const old = app.pluginModels[panel.id].snapshot;
    if (beforeOpen) revision = 'new';
    await open();
    missing = false;
    if (!beforeOpen) {
      assert.equal(app.pluginDialog.status, 'ready');
      app.pluginDialog.confirmed = true;
      revision = 'new';
      if (conflict === 'refresh during confirmation') await app.pluginInvalidate();
      await app.pluginRunCommand();
    }
    assert.equal(app.pluginDialog.status, 'failed');
    assert.match(app.pluginDialog.error, /changed/);
    await app.pluginRunCommand();
    const rejected = ['admission', 'execution'].includes(conflict) ? ['old'] : [];
    assert.deepEqual(runs.map(r => r.target_revision), rejected);
    app.pluginCloseCommand();
    assert.match(app.pluginMarkup('ticket'), /new/);
    await open(old);
    assert.equal(app.pluginDialog, null);
    await open();
    assert.equal(app.pluginDialog.status, 'ready');
    await app.pluginRunCommand();
    assert.equal(runs.length, rejected.length);
    app.pluginDialog.confirmed = true;
    await app.pluginRunCommand();
    assert.equal(app.pluginDialog.status, 'complete');
    assert.deepEqual(runs.map(r => r.target_revision), [...rejected, 'new']);
    assert.equal(new Set(runs.map(r => r.request_id)).size, runs.length);
  });
}

test('a failed catalog refresh invalidates a direct local draft', async t => {
  const app = state();
  t.mock.method(globalThis, 'fetch', async () => Response.json({ error: 'Unavailable' }, { status: 503 }));
  await app.pluginOpenCommand(boardCommand.id);
  assert.equal(app.pluginDialog.status, 'ready');
  await app.pluginLoadCatalog();
  assert.equal(app.pluginDialog.status, 'failed');
  assert.equal(app.pluginCommandReady('primary'), false);
});

test('a direct ticket command freezes the discovered revision and sends a single typed request', async t => {
  const app = state();
  delete app.pluginCatalog.target_revision;
  const posts = [];
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (url === '/api/plugins/catalog?ticket=check-1') return ok(catalog);
    assert.equal(url, '/api/plugins/run');
    const request = JSON.parse(init.body);
    posts.push(request);
    return ok({ request_id: request.request_id, status: 'complete', result: { checks: 'green' } });
  });
  await app.pluginOpenCommand(command.id, { ...ticket, source: 'remote' });
  assert.equal(app.pluginDialog, null);
  await app.pluginOpenCommand(command.id, ticket);
  assert.equal(app.pluginDialog.status, 'ready');
  assert.equal(app.pluginDialog.fields.at(-1).input, '');
  await app.pluginRunCommand();
  assert.equal(posts.length, 0);
  app.pluginDialog.confirmed = true;
  app.pluginDialog.fields[2].input = '["first"]';
  app.pluginDialog.fields[3].input = '{"force":true}';
  await Promise.all([app.pluginRunCommand(), app.pluginRunCommand()]);
  assert.deepEqual(posts, [{ board: catalog.board, revision: catalog.revision, target_revision: catalog.target_revision,
    source: 'primary', command: command.id, ticket: ticket.id, confirmed: true, request_id: app.pluginDialog.request,
    args: { tries: 2, publish: false, tags: ['first'], options: { force: true } } }]);
  assert.equal(app.pluginDialog.status, 'complete');
  assert.match(app.pluginDialog.result, /green/);
});

test('a stale ticket catalog cannot authorize a command or change the target after confirmation', async t => {
  const app = state();
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => {
    calls.push(url);
    return ok({ ...catalog, revision: 'r2' });
  });
  await app.pluginOpenCommand(command.id, ticket);
  assert.equal(app.pluginDialog.status, 'failed');
  assert.match(app.pluginDialog.error, /changed/);
  app.pluginDialog.confirmed = true;
  await app.pluginRunCommand();
  assert.deepEqual(calls, ['/api/plugins/catalog?ticket=check-1']);
});

test('inspect an uncertain outcome with the original ID instead of submitting another command', async t => {
  const app = state();
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => {
    calls.push(url);
    return ok({ request_id: app.pluginDialog.request, status: calls.length === 1 ? 'uncertain' : 'complete' });
  });
  await app.pluginOpenCommand(boardCommand.id);
  await app.pluginRunCommand();
  assert.equal(app.pluginDialog.status, 'uncertain');
  await app.pluginCheckCommand();
  assert.equal(app.pluginDialog.status, 'complete');
  assert.deepEqual(calls, ['/api/plugins/run', '/api/plugins/requests/' + app.pluginDialog.request]);
});

for (const status of [null, 408, 500, 503, 504]) {
  const error = status ? `Upstream error (HTTP ${status})` : 'Connection lost';
  test(`${error} leaves only status inspection, even after the command dialog closes`, async t => {
    const app = state();
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, init) => {
      calls.push(url);
      if (init.method === 'POST') {
        if (!status) throw new Error(error);
        return Response.json({ error }, { status });
      }
      return ok({ request_id: app.pluginDialog.request, status: 'failed', error: { message: 'Not permitted' } });
    });
    await app.pluginOpenCommand(boardCommand.id);
    await app.pluginRunCommand();
    const id = app.pluginDialog.request;
    assert.equal(app.pluginDialog.status, 'uncertain');
    assert.equal(app.pluginDialog.error, error);
    app.pluginCloseCommand();
    await app.pluginOpenCommand(boardCommand.id);
    assert.equal(app.pluginDialog.request, id);
    await app.pluginRunCommand();
    await app.pluginCheckCommand();
    assert.deepEqual(calls, ['/api/plugins/run', '/api/plugins/requests/' + id]);
    assert.equal(app.pluginDialog.status, 'failed');
    assert.equal(app.pluginDialog.error, 'Not permitted');
  });
}

for (const status of [401, 403, 409]) {
  test(`HTTP ${status} rejects command admission without leaving a pending request`, async t => {
    const app = state();
    t.mock.method(globalThis, 'fetch', async () => Response.json({ error: 'Request denied' }, { status }));
    await app.pluginOpenCommand(boardCommand.id);
    await app.pluginRunCommand();
    assert.equal(app.pluginDialog.status, 'failed');
    assert.equal(app.pluginDialog.error, 'Request denied');
    app.pluginCloseCommand();
    await app.pluginOpenCommand(boardCommand.id);
    assert.equal(app.pluginDialog.status, 'ready');
  });
}
