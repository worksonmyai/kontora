import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraPluginCommands } from '../ui/plugin_commands.js';
import { kontoraPlugins } from '../ui/plugins.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraTickets } from '../ui/tickets.js';

const changes = JSON.parse(readFileSync(new URL('../../pluginwire/testdata/plugin_changes.json', import.meta.url), 'utf8'));
const text = value => Response.json({ components: [{ type: 'text', text: value }] });

function setup(t, kind, respond) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const handlers = new Map();
  globalThis.EventSource = class {
    addEventListener(name, fn) { handlers.set(name, fn); }
    close() {}
  };
  const emit = (type, id) => handlers.get(type)({ data: JSON.stringify(type === 'plugins_updated' ? id : { id }) });
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    const body = init.body && JSON.parse(init.body);
    calls.push({ tickets: body?.tickets, view: body?.view, url, signal: init.signal });
    return respond(calls.length, body?.tickets, url, body);
  });
  const view = { id: 'ci/' + kind, kind, label: 'Checks' };
  const app = Object.assign({}, kontoraTickets(), kontoraSources(), kontoraPlugins(), kontoraPluginCommands(), {
    loading: false,
    pluginCatalog: { board: 'primary', revision: 'r1', views: [view] },
    currentView: 'board', _escapeHtml: String, tickets: [], createForm: {},
    queueTicketUpdate() {}, scheduleBoardFlush() {}, refreshInitContext() {}, archiveDropRow() {},
  });
  app.connectSSE();
  app.daemonConnected = true;
  return { app, emit, calls };
}

test('replay coalesces by instance and discards a late render without refreshing a third instance', async t => {
  const held = Promise.withResolvers();
  const { app, calls, emit } = setup(t, 'ticket_panel', (n, _, url, body) => {
    assert.equal(url, '/api/plugins/view');
    return n === 1 ? held.promise : text(body.view + ' ' + n);
  });
  app.selectedTicket = { id: 'a' };
  app.pluginCatalog.views = ['ci', 'ci-extra', 'docs'].map(name => ({ id: name + '/panel', kind: 'ticket_panel', label: name }));
  const pending = app.pluginSync();
  await setImmediate();
  const extra = app.pluginModels['ci-extra/panel'];
  app.pluginRefresh('peer', changes.other);
  for (const change of [changes.state, changes.second, changes.spoofed, changes.second]) emit('plugins_updated', change);
  t.mock.timers.tick(80);
  await setImmediate();
  assert.equal(app.pluginModels['ci-extra/panel'], extra);
  held.resolve(text('obsolete'));
  await pending;
  assert.doesNotMatch(app.pluginMarkup('ticket'), /obsolete/);
  t.mock.timers.tick(80);
  await setImmediate();
  assert.deepEqual(calls.map(c => c.view), ['ci/panel', 'ci-extra/panel', 'docs/panel', 'docs/panel', 'ci/panel']);
  assert.match(app.pluginMarkup('ticket'), /ci\/panel 5/);
  assert.match(app.pluginMarkup('ticket'), /docs\/panel 4/);
});

for (const kind of ['catalog', 'unknown', 'missing', 'invalid', 'state', 'disconnect', 'ticket']) {
  test(`${kind} invalidates a confirmation before any replacement view arrives`, async t => {
    const command = { id: 'ci/retry', scope: 'ticket', label: 'Retry', confirmation: 'Retry?' };
    let revision = 'old';
    const { app, calls, emit } = setup(t, 'ticket_panel', (_, ids, url, body) => {
      if (url.startsWith('/api/plugins/catalog')) return Response.json({ ...app.pluginCatalog, target_revision: revision });
      if (body.view === 'docs/panel') return text('other');
      return Response.json({ components: [{ type: 'button', command: command.id }], target_revisions: { a: revision } });
    });
    app.selectedTicket = { id: 'a' };
    const view = app.pluginCatalog.views[0];
    view.commands = [command.id];
    app.pluginCatalog.commands = [command];
    app.pluginCatalog.views.push({ id: 'docs/panel', kind: 'ticket_panel', label: 'Docs' });
    await app.pluginSync();
    await app.pluginOpenCommand(command.id, app.selectedTicket, null, { view, targetRevision: revision });
    assert.equal(app.pluginDialog.status, 'ready');
    app.pluginDialog.confirmed = true;
    revision = 'new';
    if (kind === 'disconnect') await app._eventSource.onerror();
    else if (kind === 'ticket') emit('ticket_updated', 'a');
    else emit('plugins_updated', changes[kind]);
    await app.pluginRunCommand();
    assert.equal(app.pluginDialog.status, 'failed');
    assert.equal(app.pluginDialog.confirmed, false);
    if (kind === 'disconnect') {
      app.daemonConnected = true;
      await app.pluginLoadCatalog(true);
    }
    t.mock.timers.tick(80);
    await setImmediate();
    await app.pluginRunCommand();
    assert.equal(calls.some(c => c.url.endsWith('/run')), false);
    assert.equal(calls.filter(c => c.url.endsWith('/catalog')).length, ['ticket', 'state'].includes(kind) ? 0 : 1);
    assert.equal(calls.filter(c => c.view === 'docs/panel').length, kind === 'state' ? 1 : 2);
    assert.equal(app.pluginModels[view.id].targetRevisions.get('a'), 'new');
  });
}

for (const recovery of [false, true]) {
  test(`refresh only the original command instance on ${recovery ? 'receipt recovery' : 'completion'} without effects`, async t => {
    const { app, calls } = setup(t, 'ticket_panel', (n, _, url, body) => {
      if (body?.view) return text('result ' + n);
      if (url.endsWith('/run') && recovery) throw new Error('lost acknowledgement');
      return Response.json({ request_id: app.pluginDialog.request, status: 'complete' });
    });
    app.selectedTicket = { id: 'a' };
    app.pluginCatalog.views.push({ id: 'ci-extra/panel', kind: 'ticket_panel', label: 'Extra' });
    app.pluginCatalog.commands = [{ id: 'ci/retry', scope: 'board', label: 'Retry' }];
    await app.pluginSync();
    await app.pluginOpenCommand('ci/retry');
    await app.pluginRunCommand();
    if (recovery) {
      const id = app.pluginDialog.request;
      app.pluginCloseCommand();
      await app.pluginOpenCommand('ci/retry');
      await app.pluginRunCommand();
      await app.pluginCheckCommand();
      assert.equal(calls.at(-1).url, '/api/plugins/requests/' + id);
    }
    t.mock.timers.tick(80);
    await setImmediate();
    assert.equal(app.pluginDialog.status, 'complete');
    assert.equal(calls.filter(c => c.url.endsWith('/run')).length, 1);
    assert.deepEqual(calls.map(c => c.view).filter(Boolean), ['ci/ticket_panel', 'ci-extra/panel', 'ci/ticket_panel']);
  });
}

test('a stream gap disables new commands but not receipt lookup', async t => {
  const { app, calls } = setup(t, 'ticket_panel', (_, ids, url) => {
    if (url.endsWith('/run')) throw new Error('lost acknowledgement');
    return Response.json({ request_id: app.pluginDialog.request, status: 'complete' });
  });
  app.pluginCatalog.commands = ['ci/retry', 'docs/build'].map(id => ({ id, scope: 'board', label: id }));
  await app.pluginOpenCommand('ci/retry');
  await app.pluginRunCommand();
  const id = app.pluginDialog.request;
  await app._eventSource.onerror();
  app.pluginCloseCommand();
  await app.pluginOpenCommand('docs/build');
  await app.pluginRunCommand();
  assert.equal(app.pluginDialog.status, 'failed');
  app.pluginCloseCommand();
  await app.pluginOpenCommand('ci/retry');
  await app.pluginCheckCommand();
  assert.equal(app.pluginDialog.status, 'complete');
  assert.deepEqual(calls.map(c => c.url), ['/api/plugins/run', '/api/plugins/requests/' + id]);
});

test('ticket events evict a hidden panel without cancelling the selected ticket', async t => {
  const held = Promise.withResolvers();
  const { app, calls, emit } = setup(t, 'ticket_panel', n => n === 2 ? held.promise : text('result ' + n));
  app.selectedTicket = { id: 'a' };
  await app.pluginSync();
  app.selectedTicket = { id: 'ab' };
  const pending = app.pluginSync();
  for (const type of ['ticket_updated', 'ticket_deleted', 'ticket_restored']) {
    emit(type, 'a');
    t.mock.timers.tick(100);
  }
  emit('secondary_ticket_updated', 'ab');
  assert.equal(calls[1].signal.aborted, false);
  held.resolve(text('still current'));
  await pending;
  assert.match(app.pluginMarkup('ticket'), /still current/);
  app.selectedTicket = { id: 'a' };
  await app.pluginSync();
  assert.deepEqual(calls.map(c => c.tickets), [['a'], ['ab'], ['a']]);
  assert.match(app.pluginMarkup('ticket'), /result 3/);
});

test('edits during a panel read discard the old result and share one refresh', async t => {
  const held = Promise.withResolvers();
  const { app, calls, emit } = setup(t, 'ticket_panel', n => n === 1 ? held.promise : text('fresh'));
  app.selectedTicket = { id: 'a' };
  const pending = app.pluginSync();
  for (let i = 0; i < 5; i++) {
    emit('ticket_updated', 'a');
    t.mock.timers.tick(100);
  }
  assert.equal(calls.length, 1);
  assert.equal(calls[0].signal.aborted, false);
  held.resolve(text('outdated'));
  await pending;
  assert.doesNotMatch(app.pluginMarkup('ticket'), /outdated/);
  t.mock.timers.tick(80);
  await setImmediate();
  assert.equal(calls.length, 2);
  assert.match(app.pluginMarkup('ticket'), /fresh/);
});

test('only the affected badge batch refreshes while another batch is loading', async t => {
  const held = Promise.withResolvers();
  const badge = (ticket, text) => Response.json({ components: [{ type: 'badge', ticket, text }] });
  const { app, calls, emit } = setup(t, 'card_badge', (n, ids) => n === 1 ? held.promise : badge(ids[0], 'check ' + n));
  const cards = Array.from({ length: 101 }, (_, i) => ({ id: 'card-' + i }));
  app.pluginVisibleCards = () => cards;
  const pending = app.pluginSync();
  await setImmediate();
  emit('ticket_updated', 'card-100');
  t.mock.timers.tick(40);
  emit('ticket_updated', 'card-100');
  t.mock.timers.tick(40);
  assert.deepEqual(calls.map(c => c.tickets.length), [100, 1, 1]);
  assert.equal(calls[0].signal.aborted, false);
  held.resolve(badge('card-0', 'ready'));
  await pending;
  await setImmediate();
  assert.match(app.pluginCardMarkup(cards[0]), /ready/);
  assert.match(app.pluginCardMarkup(cards[100]), /check 3/);
});

test('board views refresh once for a burst of edits, deletions and restores', async t => {
  const { app, calls, emit } = setup(t, 'page', n => text('result ' + n));
  app.currentView = 'plugin';
  app.pluginPage = 'ci/page';
  await app.pluginSync();
  emit('ticket_updated', 'a');
  emit('ticket_deleted', 'b');
  emit('ticket_restored', 'c');
  t.mock.timers.tick(80);
  await setImmediate();
  assert.equal(calls.length, 2);
  assert.match(app.pluginMarkup('page'), /result 2/);
});
