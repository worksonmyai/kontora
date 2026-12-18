import assert from 'node:assert/strict';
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
  t.mock.method(globalThis, 'fetch', async () => ok(model({ type: 'ticket_list', tickets: ['z', 'a', 'b'] })));
  await app.pluginSync();
  assert.equal(app.pluginQueueID, 'z');
  assert.match(app.pluginMarkup('page'), /pick="z"[\s\S]*pick="a"[\s\S]*pick="b"[\s\S]*data-target="z"/);
  const click = dataset => app.pluginViewClick({ target: { closest: () => ({ dataset, closest: () => ({ dataset: { pluginView: queue.id } }) }) } });
  click({ pluginPick: 'a' });
  assert.match(app.pluginMarkup('page'), /data-target="a"/);
  app.pluginOpenCommand = () => assert.fail('Unexpected command');
  click({ pluginCommand: boardCommand.id });
  click({ pluginCommand: command.id, target: 'z' });
  app.pluginOpenCommand = (id, target) => assert.deepEqual([id, target.id], [command.id, 'a']);
  click({ pluginCommand: command.id, target: 'a' });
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
  const projection = pluginProjection(page, model(
    { type: 'stat', label: 'Check total', value: '12' },
    { type: 'table', columns: ['Name'], rows: [['" x-init="run()']] },
    { type: 'key_value', label: 'Revision', value: 'a&b' },
    { type: 'progress', value: '42' },
    { type: 'link', url: 'https://example.test/report', children: [text('details')] },
    { type: 'form', command: command.id, ticket: ticket.id },
  ));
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

test('ticket confirmation freezes the discovered revision and sends a single typed request', async t => {
  const app = state();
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
