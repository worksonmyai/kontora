import assert from 'node:assert/strict';
import test from 'node:test';
import '../ui/index.js';

function events() {
  const listeners = new Map();
  return {
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { listeners.get(type)?.delete(fn); },
    emit(type, target, props) {
      for (const fn of listeners.get(type) || []) fn({ type, target, ...props });
    },
    count() { return [...listeners.values()].reduce((n, set) => n + set.size, 0); },
  };
}

function button(warm) {
  return { dataset: { warm }, closest() { return this; }, isConnected: true, matches: s => s === ':focus-visible' };
}

function fixture(t) {
  const timers = new Map(), warmed = [], requests = [];
  globalThis.window = { ...events(), innerWidth: 1200, matchMedia: () => ({ matches: false }) };
  globalThis.document = {
    ...events(), documentElement: { dataset: {} },
    querySelector(selector) {
      const view = selector.match(/^template\[data-screen="(\w+)"\]$/)?.[1];
      if (view) warmed.push(view);
      return null;
    },
  };
  globalThis.localStorage = { getItem: () => null };
  Object.defineProperty(globalThis, 'navigator', { value: { platform: '' }, configurable: true });
  t.mock.method(globalThis, 'setTimeout', (fn, delay) => { timers.set(fn, delay); return fn; });
  t.mock.method(globalThis, 'clearTimeout', fn => timers.delete(fn));
  t.mock.method(globalThis, 'fetch', url => requests.push(url));
  const app = globalThis.kontora();
  app.loading = false;
  app._loadTerminalAssets = async () => { warmed.push('terminal'); throw new Error('unavailable'); };
  app._bindGlobalEvents();
  t.after(() => {
    app._disposeBoardEvents();
    assert.equal(timers.size + window.count() + document.count(), 0);
    assert.deepEqual(requests, []);
    assert.equal(app.currentView, 'board');
    assert.equal(app.selectedTicket, null);
    assert.equal(app.terminalError, null);
    assert.equal(globalThis.termState.ws, null);
  });
  function flush() {
    for (const fn of timers.keys()) { timers.delete(fn); fn(); }
  }
  return { app, timers, warmed, flush, emit: window.emit };
}

test('dwell follows a single control across its icon and label, not a nested action', t => {
  const { emit, timers, warmed, flush } = fixture(t);
  const card = button('terminal'), icon = { closest: () => card };
  emit('pointerover', card);
  const [timer] = timers.keys();
  assert.equal(timers.get(timer), 100);
  emit('pointerout', card, { relatedTarget: icon });
  emit('pointerover', icon, { relatedTarget: card });
  assert.ok(timers.has(timer));
  const menu = button();
  emit('pointerout', icon, { relatedTarget: menu });
  emit('pointerover', menu);
  assert.equal(timers.size, 0);
  emit('pointerover', button('stats'));
  emit('pointerover', card);
  assert.equal(timers.size, 1);
  assert.deepEqual(warmed, []);
  flush();
  assert.deepEqual(warmed, ['terminal']);
});

test('keyboard focus warms only the requested static screen', t => {
  const { emit, warmed, timers } = fixture(t);
  emit('pointerover', button('terminal'));
  emit('focusin', { ...button('stats'), matches: () => false });
  for (const asset of ['archive', 'plugin', 'settings', 'stats', 'automations', 'bots']) emit('focusin', button(asset));
  assert.equal(timers.size, 0);
  assert.deepEqual(warmed, ['settings', 'stats', 'automations', 'bots']);
});

test('touch requires a primary press, not hover, a scroll or a completed tap', t => {
  const { emit, app, timers, warmed, flush } = fixture(t);
  app.isMobile = true;
  const touch = { pointerType: 'touch', button: 0, isPrimary: true };
  const target = button('automations');
  emit('pointerover', target, touch);
  emit('pointerdown', target, { ...touch, isPrimary: false });
  assert.equal(timers.size, 0);
  for (const end of ['pointercancel', 'pointerup']) {
    emit('pointerdown', target, touch);
    emit(end, target, touch);
    assert.equal(timers.size, 0);
  }
  emit('pointerdown', target, touch);
  assert.deepEqual([...timers.values()], [60]);
  flush();
  assert.deepEqual(warmed, ['automations']);
});

test('network policy applies at intent and again before loading', t => {
  const { emit, timers, warmed, flush } = fixture(t);
  for (const connection of [{ saveData: true }, ...['slow-2g', '2g', '3g'].map(effectiveType => ({ effectiveType }))]) {
    navigator.connection = connection;
    emit('pointerover', button('terminal'));
    emit('focusin', button('settings'));
    assert.equal(timers.size, 0);
  }
  navigator.connection = { effectiveType: '4g' };
  emit('pointerover', button('bots'));
  navigator.connection.saveData = true;
  flush();
  assert.deepEqual(warmed, []);
});

test('only a current, visible control can finish a dwell, even across a rebind', t => {
  const { app, emit, timers, warmed, flush } = fixture(t);
  const target = button('stats');
  emit('pointerover', target);
  target.isConnected = false;
  flush();
  target.isConnected = true;
  emit('pointerover', target);
  app._navigationSeq++;
  flush();
  emit('pointerover', target);
  document.hidden = true;
  document.emit('visibilitychange');
  assert.equal(timers.size, 0);
  document.hidden = false;
  emit('pointerover', target);
  app._bindGlobalEvents();
  assert.equal(timers.size, 0);
  emit('pointerover', target);
  const [stale] = timers.keys();
  app._disposeBoardEvents();
  stale();
  assert.deepEqual(warmed, []);
});

test('only a local ticket with a live agent marks the card and Reply for xterm', t => {
  const { app } = fixture(t);
  const col = { key: 'in_progress' };
  const ticket = { id: 'a', title: 'Run', kontora: true, execution_active: true, stage: 'check', waiting_for_input: true };
  const graph = type => ({ graph_definition: { nodes: [{ id: 'check', type }] } });
  const html = app._cardHTML(ticket, col);
  assert.equal(html.match(/data-warm="terminal"/g)?.length, 2);
  for (const patch of [{ execution_active: false }, { source: 'remote' }, graph('action')]) {
    assert.doesNotMatch(app._cardHTML({ ...ticket, ...patch }, col), /data-warm/);
  }
  assert.notEqual(app._cardSig({ ...ticket, ...graph('action') }, col), app._cardSig({ ...ticket, ...graph('agent') }, col));
});
