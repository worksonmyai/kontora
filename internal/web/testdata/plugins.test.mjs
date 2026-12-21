import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { kontoraBoard } from '../ui/board.js';
import { kontoraPluginCommands } from '../ui/plugin_commands.js';
import { pluginProjection, projectionMarkup } from '../ui/plugin_views.js';
import { kontoraPlugins } from '../ui/plugins.js';
import { kontoraSources } from '../ui/sources.js';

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
