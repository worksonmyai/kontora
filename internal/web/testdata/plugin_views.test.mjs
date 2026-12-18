import assert from 'node:assert/strict';
import { test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraPlugins } from '../ui/plugins.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraTickets } from '../ui/tickets.js';

const text = value => Response.json({ components: [{ type: 'text', text: value }] });

function setup(t, kind, respond) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const handlers = new Map();
  globalThis.EventSource = class {
    addEventListener(name, fn) { handlers.set(name, fn); }
  };
  const emit = (type, id) => handlers.get(type)({ data: JSON.stringify({ id }) });
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    const { tickets } = JSON.parse(init.body);
    calls.push({ tickets, signal: init.signal });
    return respond(calls.length, tickets);
  });
  const view = { id: 'ci/' + kind, kind, label: 'Checks' };
  const app = Object.assign({}, kontoraTickets(), kontoraSources(), kontoraPlugins(), {
    pluginCatalog: { board: 'primary', revision: 'r1', views: [view] },
    currentView: 'board', _escapeHtml: String, tickets: [], createForm: {},
    queueTicketUpdate() {}, scheduleBoardFlush() {}, refreshInitContext() {}, archiveDropRow() {},
  });
  app.connectSSE();
  return { app, emit, calls };
}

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
