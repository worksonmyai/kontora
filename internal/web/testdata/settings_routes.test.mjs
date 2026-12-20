import assert from 'node:assert/strict';
import test from 'node:test';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { kontoraDetail } from '../ui/detail.js';
import { kontoraSettings } from '../ui/settings.js';
import { createSettingsCodec } from '../ui/settings_codec.js';
import { createStatsCharts } from '../ui/stats_charts.js';
import { kontoraAutomations } from '../ui/automations.js';
import { kontoraTickets } from '../ui/tickets.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraFilter } from '../ui/filter.js';
import { kontoraBoard } from '../ui/board.js';
import { kontoraBoardFilters } from '../ui/board_filters.js';
import { kontoraBoardQuery } from '../ui/board_query.js';
import { kontoraMobile } from '../ui/mobile.js';
import { scopedQueries } from './browser_queries.mjs';
import { deferred } from './settings_fixtures.mjs';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';

// Use the shipped Alpine proxies: a guard target read back from component
// state is not the plain destination object passed into gotoView.
const alpine = vm.createContext({
  window: { Element: class {} },
  document: { createElement: () => ({ style: {} }), addEventListener() {} },
  MutationObserver: class { observe() {} }, queueMicrotask() {},
});
vm.runInContext(readFileSync(new URL('../static/vendor/alpinejs@3.17.6/cdn.min.js', import.meta.url), 'utf8'), alpine);
alpine.queueMicrotask = queueMicrotask;

// Both native go() AND assigning location.hash emit popstate + hashchange in
// Chromium. pushState/replaceState emit neither. Replace cannot masquerade as
// a successful restoration of a refused Back.
function harness(hash = '#/', { reactive = false, nativeNavigation = false } = {}) {
  const listeners = new Map(), events = [], traversals = [];
  let cursor = 0;
  const entries = [{ hash, state: { unrelated: { keep: true } } }];
  const location = { get hash() { return entries[cursor].hash; }, set hash(value) {
    entries.splice(++cursor); entries.push({ hash: value, state: null });
    events.push(() => { emit('popstate'); emit('hashchange'); });
  } };
  const emit = type => { for (const fn of listeners.get(type) || []) fn({ type, state: history.state }); };
  const history = {
    get length() { return entries.length; },
    get state() { return entries[cursor].state; },
    pushState(state, _, hash) { entries.splice(++cursor); entries.push({ hash, state: structuredClone(state) }); },
    replaceState(state, _, hash) { entries[cursor] = { hash, state: structuredClone(state) }; },
    go(delta) {
      traversals.push(delta);
      assert.notEqual(delta, 0, 'go(0) reloads instead of traversing');
      events.push(() => {
        const next = cursor + delta;
        if (next < 0 || next >= entries.length) return;
        const oldHash = location.hash;
        cursor = next; emit('popstate');
        if (oldHash !== location.hash) emit('hashchange');
      });
    },
    back() { this.go(-1); }, forward() { this.go(1); },
  };
  const storage = new Map();
  globalThis.sessionStorage = {
    getItem: key => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
  };
  globalThis.location = location;
  globalThis.history = history;
  globalThis.window = {
    // Begin at a nonzero native index, independent of the adapter's indices.
    navigation: nativeNavigation ? { get currentEntry() { return { index: cursor + 7 }; } } : undefined,
    addEventListener(type, fn) { if (!listeners.has(type)) listeners.set(type, new Set()); listeners.get(type).add(fn); },
    removeEventListener(type, fn) { listeners.get(type)?.delete(fn); },
  };
  const raw = Object.assign({}, kontoraSettings(), kontoraDetail(), kontoraAutomations(), kontoraFilter(), kontoraBoardFilters(), {
    currentView: 'board', _navigationSeq: 0, selectedTicket: null, selectedEpic: null,
    sheet: null, dirty: false, savingResult: true, applied: [],
    settingsDirty() { return this.dirty; },
    discardSettings() { this.dirty = false; },
    async saveSettings() { if (this.savingResult) this.dirty = false; return this.savingResult; },
    async gotoView(view, navigation, destination) {
      if (this.currentView === 'settings' && view !== 'settings' && this.dirty) {
        this.settingsGuard = true; this.settingsGuardTarget = destination; return false;
      }
      this.currentView = view; return true;
    },
    closeAgentPicker() {}, closeTerminal() {},
    isSecondary() { return false; }, terminalWanted() { return false; },
    archiveDetailOpen() { return false; },
    async settingsApplyRoute(route, navigation) { this.applied.push({ route, navigation }); },
  });
  const state = reactive ? alpine.window.Alpine.reactive(raw) : raw;
  async function flush() {
    for (let n = 0; n < 30; n++) {
      while (events.length) events.shift()();
      await new Promise(resolve => setImmediate(resolve));
      if (!events.length && !state._settingsHistory?.routing) return;
    }
    throw new Error('history did not settle');
  }
  const go = (section, options = {}) => state.navigateDestination({ view: 'settings', ticketId: null,
    settingsSection: section, settingsQuery: options.query || '', settingsField: options.field || '', replace: !!options.replace });
  return { state, history, location, entries, listeners, flush, go, events, traversals, cursor: () => cursor };
}

test('settings routes default to General, preserve all section keys, and encode only navigation context', () => {
  const { state } = harness();
  assert.deepEqual(state.parseHash('#/settings'), { view: 'settings', ticketId: null,
    settingsSection: 'general', settingsQuery: '', settingsField: '' });
  for (const section of state.settingsSections.map(s => s.key)) {
    state.currentView = 'settings'; state.settingsSection = section;
    state.settingsQuery = 'timeout & café / #'; state.settingsField = '["stages","a/b","timeout"]';
    const hash = state.routeHash();
    assert.ok(hash.startsWith('#/settings/' + section + '?q='));
    const parsed = state.parseHash(hash);
    assert.equal(parsed.settingsSection, section);
    assert.equal(parsed.settingsQuery, state.settingsQuery);
    assert.equal(parsed.settingsField, state.settingsField);
  }
  for (const hash of ['#/settings/no-such-section', '#/settings/%', '#/settings/general/extra']) {
    assert.equal(state.parseHash(hash).settingsSection, 'general', hash);
  }
});

test('sign-in preserves the original encoded Settings deep link before history applies it', () => {
  const hash = '#/settings/stages?q=deploy%20%2F%20release&field=%5B%22stages%22%2C%22a%2Fb%22%5D';
  const h = harness(hash);
  let navigation;
  window.location = { assign: url => { navigation = new URL(url, 'https://kontora.invalid'); } };
  kontoraTickets().submitToken.call({ currentView: 'board', tokenInput: ' fixture+token ' });
  assert.equal(navigation.searchParams.get('token'), 'fixture+token');
  assert.equal(navigation.hash, hash);
  assert.equal(h.state.currentView, 'board');
});

test('bare and invalid settings links canonicalize in place; section routes retain the draft', async () => {
  const h = harness('#/settings'); h.state.setupSettingsHistory();
  await h.state.applyRoute();
  assert.equal(h.location.hash, '#/settings/general'); assert.equal(h.entries.length, 1);
  assert.deepEqual(h.history.state.unrelated, { keep: true });
  h.state.dirty = true;
  await h.go('web', { query: 'bind address', field: 'web.host' });
  assert.equal(h.state.settingsSection, 'web'); assert.equal(h.state.settingsQuery, 'bind address');
  assert.equal(h.state.settingsField, 'web.host'); assert.equal(h.state.dirty, true);
  assert.equal(h.state.settingsGuard, false); assert.equal(h.entries.length, 2);
  await h.go('web', { query: 'host', replace: true });
  assert.equal(h.entries.length, 2); assert.equal(h.state.settingsField, '');
});

for (const direction of ['back', 'forward', 'multi-entry back']) {
  test(`refused ${direction} restores the exact entry without destroying Forward; Keep editing cancels continuation`, async () => {
    const h = harness(); h.state.setupSettingsHistory();
    if (direction === 'multi-entry back') await h.state.navigateDestination({ view: 'stats', ticketId: null });
    await h.go('general'); await h.go('stages');
    if (direction === 'forward') {
      await h.state.navigateDestination({ view: 'stats', ticketId: null });
      h.history.back(); await h.flush();
    }
    const before = h.entries.map(e => structuredClone(e));
    const origin = h.cursor(); const seq = h.state._navigationSeq;
    h.state.dirty = true;
    if (direction === 'forward') h.history.forward();
    else h.history.go(direction === 'back' ? -2 : -3);
    await h.flush();
    assert.equal(h.cursor(), origin); assert.deepEqual(h.entries, before);
    assert.equal(h.state.settingsSection, 'stages'); assert.equal(h.state.settingsGuard, true);
    assert.equal(h.state._navigationSeq, seq + 1, 'paired events and restoration do not start new navigation');
    h.state.settingsGuard = false; h.state.settingsGuardTarget = null;
    h.state.cancelSettingsHistory();
    h.state.dirty = false;
    if (direction === 'forward') h.history.forward(); else h.history.back();
    await h.flush();
    assert.equal(h.cursor(), origin + (direction === 'forward' ? 1 : -1));
    assert.equal(h.entries.length, before.length);
  });
}

for (const action of ['discard', 'save', 'failed save']) {
  test(`${action} resumes the original multi-entry traversal, not a new push`, async () => {
    const h = harness(); h.state.setupSettingsHistory();
    await h.go('general'); await h.go('plannotator'); await h.go('display', { query: 'theme' });
    h.state.dirty = true; const before = structuredClone(h.entries);
    h.history.go(-3); await h.flush();
    assert.equal(h.cursor(), 3); assert.equal(h.state.settingsGuard, true);
    if (action === 'failed save') h.state.savingResult = false;
    const resume = action === 'discard' ? h.state.settingsGuardDiscard() : h.state.settingsGuardSave();
    await h.flush(); await resume;
    assert.equal(h.cursor(), action === 'failed save' ? 3 : 0);
    assert.equal(h.state.currentView, action === 'failed save' ? 'settings' : 'board');
    assert.deepEqual(h.entries, before);
    if (action !== 'failed save') { h.history.forward(); await h.flush(); assert.equal(h.state.settingsSection, 'general'); }
  });
}

test('manual hash edits are stamped, paired traversal events are deduplicated, and teardown is repeatable', async () => {
  const h = harness(); h.state.setupSettingsHistory(); h.state.setupSettingsHistory();
  h.location.hash = '#/settings/notifications?q=retry'; await h.flush();
  assert.equal(h.state.settingsSection, 'notifications'); assert.ok(h.history.state.__kontoraHistory);
  await h.go('agents');
  const seq = h.state._navigationSeq, applied = h.state.applied.length;
  h.history.back(); await h.flush();
  assert.equal(h.state._navigationSeq, seq + 1); assert.equal(h.state.applied.length, applied + 1);
  h.state.destroySettingsHistory(); h.state.destroySettingsHistory();
  assert.equal([...h.listeners.values()].reduce((n, set) => n + set.size, 0), 0);
  const destroyedSeq = h.state._navigationSeq;
  h.history.forward(); await h.flush(); assert.equal(h.state._navigationSeq, destroyedSeq);
});

test('Discard clicked before compensating traversal completes waits, then resumes exactly once', async () => {
  const h = harness(); h.state.setupSettingsHistory();
  await h.go('general'); await h.go('stages'); h.state.dirty = true;
  h.history.go(-2); h.events.shift()();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  assert.equal(h.state.settingsGuard, true);
  const resume = h.state.settingsGuardDiscard();
  await h.flush(); await resume;
  assert.equal(h.cursor(), 0); assert.equal(h.entries.length, 3);
});

test('rapid refused Back requests restore once and retain the most recent traversal destination', async () => {
  const h = harness(); h.state.setupSettingsHistory();
  await h.state.navigateDestination({ view: 'stats', ticketId: null });
  await h.go('stages'); h.state.dirty = true;
  const before = structuredClone(h.entries);
  h.history.back();
  h.events.shift()(); // first traversal; allow its compensating go to queue
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  h.history.back();
  // Browser input already queued before compensation is processed.
  h.events.unshift(h.events.pop());
  await h.flush();
  assert.equal(h.cursor(), 2); assert.deepEqual(h.entries, before);
  assert.equal(h.state._settingsHistory.motion, null, 'restoration has no phantom traversal waiting for an event');
  assert.equal(h.state.settingsGuardTarget.view, 'board');
  const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
  assert.equal(h.cursor(), 0); assert.deepEqual(h.entries, before);
  h.history.forward(); await h.flush(); assert.equal(h.state.currentView, 'stats');
  h.history.forward(); await h.flush(); assert.equal(h.state.settingsSection, 'stages');
  assert.deepEqual(h.entries, before);
});

test('a late rapid Back refusal does not compensate again into existing Forward entries', async () => {
  const h = harness(); h.state.setupSettingsHistory();
  await h.state.navigateDestination({ view: 'stats', ticketId: null });
  await h.go('stages');
  await h.state.navigateDestination({ view: 'stats', ticketId: null });
  await h.state.navigateDestination({ view: 'archive', ticketId: null });
  h.history.go(-2); await h.flush(); h.state.dirty = true;
  const before = structuredClone(h.entries);
  const gotoView = h.state.gotoView;
  let release;
  h.state.gotoView = async function(view, navigation, destination) {
    const result = await gotoView.call(this, view, navigation, destination);
    if (view === 'board' && result === false) await new Promise(resolve => { release = resolve; });
    return result;
  };
  h.history.back(); h.events.shift()();
  // Wait for the first refusal to queue its compensation.
  for (let n = 0; n < 6; n++) await Promise.resolve();
  assert.equal(h.events.length, 1);
  h.history.back(); h.events.unshift(h.events.pop());
  h.events.shift()();
  for (let n = 0; n < 6; n++) await Promise.resolve();
  assert.equal(typeof release, 'function');
  // Finish both compensation hops while the latest refusal is still awaiting.
  assert.equal(h.events.length, 1); h.events.shift()();
  assert.equal(h.events.length, 1); h.events.shift()();
  assert.equal(h.cursor(), 2);
  release(); await h.flush();
  assert.equal(h.cursor(), 2); assert.deepEqual(h.entries, before);
  assert.equal(h.state.settingsGuardTarget.view, 'board');
  assert.equal(h.state._settingsHistory.motion, null);
  const resume = h.state.settingsGuardSave(); await h.flush(); await resume;
  assert.equal(h.cursor(), 0); assert.deepEqual(h.entries, before);
});

test('rapid refused Forward requests restore once and Keep editing drops the latest continuation', async () => {
  const h = harness('#/settings/stages'); h.state.setupSettingsHistory(); await h.state.applyRoute();
  await h.state.navigateDestination({ view: 'stats', ticketId: null });
  await h.state.navigateDestination({ view: 'board', ticketId: null });
  h.history.go(-2); await h.flush(); h.state.dirty = true;
  const before = structuredClone(h.entries);
  h.history.forward(); h.events.shift()();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  h.history.forward(); h.events.unshift(h.events.pop());
  await h.flush();
  assert.equal(h.cursor(), 0); assert.deepEqual(h.entries, before);
  assert.equal(h.state.settingsGuardTarget.view, 'board');
  assert.equal(h.state._settingsHistory.motion, null);
  h.state.settingsGuardKeepEditing();
  assert.equal(h.state._settingsHistory.pending, null);
  h.state.dirty = false;
  h.history.forward(); await h.flush();
  assert.equal(h.cursor(), 1); assert.equal(h.state.currentView, 'stats');
  assert.deepEqual(h.entries, before);
});

test('a newer section navigation owns state when an older reveal finishes late', async () => {
  const h = harness(); h.state.setupSettingsHistory();
  await h.go('general'); await h.go('stages');
  let release;
  h.state.settingsApplyRoute = async route => {
    if (route.settingsSection === 'general' && !release) await new Promise(resolve => { release = resolve; });
  };
  h.history.back(); h.events.shift()();
  await Promise.resolve(); await Promise.resolve();
  await h.go('web');
  release(); await h.flush();
  assert.equal(h.state.settingsSection, 'web'); assert.equal(h.location.hash, '#/settings/web');
  const seq = h.state._navigationSeq;
  h.history.back(); await h.flush();
  assert.equal(h.state._navigationSeq, seq + 1);
  assert.equal(h.state.settingsSection, 'general');
});

test('destroy cancels pending route canonicalization and releases traversal continuations', async () => {
  const h = harness(); h.state.setupSettingsHistory(); await h.go('stages');
  let release;
  h.state.settingsApplyRoute = () => new Promise(resolve => { release = resolve; });
  h.location.hash = '#/settings'; h.events.shift()();
  await Promise.resolve(); await Promise.resolve();
  h.state.destroySettingsHistory(); release(); await h.flush();
  assert.equal(h.location.hash, '#/settings');
  assert.equal([...h.listeners.values()].reduce((n, set) => n + set.size, 0), 0);
});

for (const reactive of [false, true]) {
  test(`native hash entries retain their indices and Forward through Keep editing and Discard (Alpine=${reactive})`, async () => {
    const h = harness('#/', { reactive }); h.state.setupSettingsHistory();
    for (const hash of ['#/archive', '#/settings/general']) {
      h.location.hash = hash; await h.flush();
    }
    await h.state.settingsNavigate('environment');
    assert.deepEqual(h.entries.map(e => e.state.__kontoraHistory.index), [0, 1, 2, 3]);
    const before = structuredClone(h.entries);
    h.state.dirty = true;
    h.history.back(); await h.flush();
    h.history.back(); await h.flush();
    assert.equal(h.cursor(), 2, 'refusal traverses back to the actual General entry');
    assert.deepEqual(h.entries, before, 'Archive must not be replaced by a duplicate General entry');
    assert.ok(h.state._settingsHistory.pending, 'the proxied guard retains its continuation');
    h.state.settingsGuardCancel();
    assert.equal(h.state._settingsHistory.pending, null);
    h.history.forward(); await h.flush();
    assert.equal(h.state.settingsSection, 'environment');
    assert.equal(h.state.dirty, true);
    h.history.back(); await h.flush();
    h.history.back(); await h.flush();
    const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
    assert.equal(h.cursor(), 1); assert.equal(h.state.currentView, 'archive');
    h.history.forward(); await h.flush();
    assert.equal(h.state.settingsSection, 'general');
    h.history.forward(); await h.flush();
    assert.equal(h.state.settingsSection, 'environment');
    assert.deepEqual(h.entries, before);
  });
}

for (const nativeNavigation of [false, true]) {
  for (const forwardEntries of [1, 3]) {
    test(`a new hash replacing ${forwardEntries} Forward entries gets its physical index (Navigation API=${nativeNavigation})`, async () => {
      const h = harness('#/', { reactive: true, nativeNavigation }); h.state.setupSettingsHistory();
      h.location.hash = '#/archive'; await h.flush();
      await h.go('general');
      for (const section of ['environment', 'agents', 'stages'].slice(0, forwardEntries)) await h.go(section);
      h.history.go(-forwardEntries); await h.flush();
      const length = h.history.length;
      h.location.hash = '#/settings/web'; await h.flush();
      assert.equal(h.history.length, length - forwardEntries + 1);
      assert.deepEqual(h.entries.map(entry => entry.state.__kontoraHistory.index), [0, 1, 2, 3]);
      const before = structuredClone(h.entries); h.state.dirty = true;
      h.history.go(-2); await h.flush();
      assert.equal(h.cursor(), 3); assert.deepEqual(h.entries, before);
      assert.equal(h.state.settingsSection, 'web'); assert.equal(h.state._settingsHistory.motion, null);
      h.state.settingsGuardKeepEditing();
      assert.equal(h.state.dirty, true);
      h.history.go(-2); await h.flush();
      const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
      assert.equal(h.cursor(), 1); assert.equal(h.state.currentView, 'archive');
      h.history.forward(); await h.flush();
      assert.equal(h.state.settingsSection, 'general');
      h.history.forward(); await h.flush();
      assert.equal(h.state.settingsSection, 'web'); assert.deepEqual(h.entries, before);
      assert.ok(h.traversals.every(delta => delta !== 0));
    });
  }
}

test('native position can restore a refused traversal to an entry from before adapter setup', async () => {
  const h = harness('#/', { nativeNavigation: true });
  h.location.hash = '#/settings/general'; await h.flush();
  h.state.setupSettingsHistory(); await h.state.applyRoute(); h.state.dirty = true;
  h.history.back(); await h.flush();
  assert.equal(h.cursor(), 1); assert.equal(h.state._settingsHistory.motion, null);
  assert.deepEqual(h.entries.map(e => e.hash), ['#/', '#/settings/general']);
  const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
  assert.equal(h.cursor(), 0); assert.equal(h.state.currentView, 'board');
  h.history.forward(); await h.flush();
  assert.equal(h.state.settingsSection, 'general');
});

for (const ownedForward of [false, true]) {
  test(`an unknown non-growing popstate does not invent compensation (owned Forward=${ownedForward})`, async () => {
    const h = harness();
    h.location.hash = '#/settings/general'; await h.flush();
    h.state.setupSettingsHistory(); await h.state.applyRoute();
    if (ownedForward) {
      await h.go('stages'); h.history.back(); await h.flush();
    }
    h.state.dirty = true;
    const traversals = h.traversals.length;
    h.history.back(); await h.flush();
    assert.equal(h.state.settingsGuard, true);
    assert.equal(h.state._settingsHistory.motion, null);
    assert.equal(h.state._settingsHistory.pending.traversable, false);
    assert.equal(h.entries.length, ownedForward ? 3 : 2);
    assert.equal(h.traversals.length, traversals + 1, 'only the requested Back traverses');
  });
}

for (const action of ['discard', 'save']) {
  test(`Alpine-proxied ${action} resumes a managed traversal without pushing`, async () => {
    const h = harness('#/', { reactive: true }); h.state.setupSettingsHistory();
    await h.go('general'); await h.state.settingsNavigate('environment');
    const before = structuredClone(h.entries); h.state.dirty = true;
    h.history.go(-2); await h.flush();
    assert.ok(h.state._settingsHistory.pending, 'plain and proxied destinations identify the same traversal');
    const resume = action === 'discard' ? h.state.settingsGuardDiscard() : h.state.settingsGuardSave();
    await h.flush(); await resume;
    assert.equal(h.cursor(), 0); assert.deepEqual(h.entries, before);
    h.history.forward(); await h.flush();
    assert.equal(h.state.settingsSection, 'general');
    h.history.forward(); await h.flush();
    assert.equal(h.state.settingsSection, 'environment');
    assert.deepEqual(h.entries, before);
  });
}

test('a failed automation read restores the list view as well as its history entry', async () => {
  const h = harness(); h.state.setupSettingsHistory();
  h.state.automations = [{ id: 'auto-a', revision: 1 }];
  h.state.automationsRequest = async () => ({ id: 'auto-a', revision: 1 });
  h.state.automationsLoadHistory = async () => {};
  const list = { view: 'automations', ticketId: null, automationsMode: 'list' };
  const detail = { ...list, automationsMode: 'detail', automationsId: 'auto-a' };
  await h.state.navigateDestination(list);
  await h.state.navigateDestination(detail);
  await h.state.navigateDestination(list);
  const before = structuredClone(h.entries);
  h.state.automationsRequest = async () => { throw new Error('Detail failed'); };
  h.history.back(); await h.flush();
  assert.equal(h.cursor(), 3);
  assert.equal(h.location.hash, '#/automations');
  assert.equal(h.state.routeHash(), h.location.hash);
  assert.equal(h.state.automationsDetail, false);
  assert.equal(h.state.automationsSelected, null);
  assert.equal(h.state.automationsError, 'Detail failed');
  assert.deepEqual(h.entries, before);
  h.state.automationsRequest = async () => ({ id: 'auto-a', revision: 1 });
  h.history.back(); await h.flush();
  assert.equal(h.state.automationsSelected, 'auto-a');
  assert.equal(h.state.automationsDetail, true);
  h.history.back(); await h.flush();
  assert.equal(h.state.automationsDetail, false);
  assert.deepEqual(h.entries, before);
});

for (const tick of [1, 2]) {
  test(`rapid Back restores the accepted section and cancels reveal at tick ${tick}`, async () => {
    const h = harness('#/', { reactive: true }); h.state.setupSettingsHistory();
    const ticks = [], focused = [];
    const field = { id: 'worker-limit', key: ['max_concurrent_agents'], section: 'general' };
    const target = { focus() { focused.push('worker-limit'); }, scrollIntoView() {} };
    globalThis.document = { getElementById: () => target };
    h.state.$nextTick = callback => { ticks.push(callback); };
    h.state.settingsFieldCatalogue = () => [field];
    h.state.settingsApplyRoute = kontoraSettings().settingsApplyRoute;
    const settle = async () => { for (let n = 0; n < 10; n++) await Promise.resolve(); };
    const initial = h.go('general', { field: field.id });
    await settle(); ticks.shift()(); await settle(); ticks.shift()(); await initial;
    await h.go('stages'); h.state.dirty = true;
    const before = structuredClone(h.entries); focused.length = 0;
    h.history.back(); h.events.shift()(); await settle();
    if (tick === 2) { ticks.shift()(); await settle(); }
    assert.equal(ticks.length, 1);
    h.history.back(); h.events.shift()(); await settle();
    await h.flush();
    assert.equal(h.location.hash, '#/settings/stages');
    assert.equal(h.state.settingsSection, 'stages');
    assert.equal(h.state.settingsQuery, ''); assert.equal(h.state.settingsField, '');
    assert.equal(h.state.settingsGuard, true);
    while (ticks.length) { ticks.shift()(); await settle(); }
    await h.flush();
    assert.deepEqual(focused, [], 'an obsolete field must not take focus behind the guard');
    assert.deepEqual(h.entries, before);
    assert.equal(h.state._settingsHistory.motion, null);
    h.state.settingsGuardKeepEditing();
    assert.equal(h.state.settingsSection, 'stages'); assert.equal(h.state.dirty, true);
    h.history.back(); h.events.shift()(); await settle();
    while (ticks.length) { ticks.shift()(); await settle(); }
    await h.flush();
    assert.equal(h.state.settingsSection, 'general');
    assert.deepEqual(focused, ['worker-limit'], 'a subsequent deliberate traversal still reveals its field');
  });
}

for (const reload of [false, true]) for (const forwardEntries of [1, 3]) {
  for (const dirtyFragment of [false, true]) {
    test(`replacement hashes finish guarded navigation (reload=${reload}, Forward=${forwardEntries}, dirty fragment=${dirtyFragment})`, async () => {
      const h = harness(); h.state.setupSettingsHistory();
      await h.go('general');
      for (const section of ['environment', 'agents', 'stages'].slice(0, forwardEntries)) await h.go(section);
      h.history.go(-forwardEntries); await h.flush();
      if (reload) { h.state.destroySettingsHistory(); h.state.setupSettingsHistory(); await h.state.applyRoute(); }
      h.state.dirty = dirtyFragment;
      h.location.hash = dirtyFragment ? '#/archive' : '#/settings/web'; await h.flush();
      if (dirtyFragment && forwardEntries === 1) {
        assert.equal(h.state._settingsHistory.pending.traversable, false);
        assert.equal(h.state._settingsHistory.motion, null);
        assert.equal(h.state.dirty, true);
        const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
        assert.equal(h.location.hash, '#/archive');
        assert.equal(h.state.currentView, 'archive');
        return;
      }
      assert.deepEqual(h.entries.map(entry => entry.state.__kontoraHistory.index), [0, 1, 2]);
      if (dirtyFragment) {
        assert.equal(h.cursor(), 1);
        assert.equal(h.state._settingsHistory.motion, null);
        assert.equal(h.state.settingsSection, 'general');
      } else {
        h.state.dirty = true;
        h.history.go(-2); await h.flush();
        assert.equal(h.cursor(), 2);
        assert.equal(h.state._settingsHistory.motion, null);
        assert.equal(h.state.settingsSection, 'web');
      }
      const before = structuredClone(h.entries);
      const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
      assert.equal(h.cursor(), dirtyFragment ? 2 : 0);
      assert.equal(h.state.currentView, dirtyFragment ? 'archive' : 'board');
      assert.deepEqual(h.entries, before);
    });
  }
}

for (const unavailable of ['read', 'write', 'invalid data']) {
  test(`history storage ${unavailable} does not prevent normal managed traversal`, async () => {
    const h = harness();
    if (unavailable === 'read') globalThis.sessionStorage.getItem = () => { throw new Error('Storage denied'); };
    if (unavailable === 'write') globalThis.sessionStorage.setItem = () => { throw new Error('Storage denied'); };
    if (unavailable === 'invalid data') globalThis.sessionStorage.getItem = () => '{invalid';
    h.state.setupSettingsHistory();
    await h.go('general'); await h.go('web');
    h.state.dirty = true;
    h.history.go(-2); await h.flush();
    assert.equal(h.cursor(), 2); assert.equal(h.state._settingsHistory.motion, null);
    const resume = h.state.settingsGuardDiscard(); await h.flush(); await resume;
    assert.equal(h.cursor(), 0); assert.equal(h.state.currentView, 'board');
  });
}

for (const action of ['section', 'view']) {
  test(`a new ${action} navigation writes its route after Keep editing compensation`, async () => {
    const h = harness(); h.state.setupSettingsHistory();
    await h.go('general'); await h.go('stages'); h.state.dirty = true;
    h.history.go(-2); h.events.shift()();
    for (let n = 0; n < 8; n++) await Promise.resolve();
    assert.ok(h.state._settingsHistory.motion);
    h.state.settingsGuardKeepEditing();
    if (action === 'section') await h.go('web');
    else {
      h.state.dirty = false;
      await h.state.navigateDestination({ view: 'stats', ticketId: null });
    }
    await h.flush();
    assert.equal(h.state._settingsHistory.motion, null);
    assert.equal(h.location.hash, action === 'section' ? '#/settings/web' : '#/stats');
    assert.equal(h.state.routeHash(), h.location.hash);
    assert.equal(h.cursor(), 3);
    h.history.back(); await h.flush();
    assert.equal(h.location.hash, '#/settings/stages');
    assert.equal(h.state.settingsSection, 'stages');
  });
}

function columnHarness(hash = '#/', { reactive = false } = {}) {
  const h = harness(hash, { reactive });
  const { state } = h;
  Object.defineProperties(state, Object.getOwnPropertyDescriptors(kontoraTickets()));
  Object.assign(state, kontoraSources(), {
    isMobile: true, outputSubject: () => null,
    tickets: [], ticketsLastLoaded: 1, ticketSourcesLoaded: true, configCache: {},
    _builtinColumns: ['open', 'human_review', 'done'].map(key => ({ key, statuses: [key] })),
    _knownCustomStatuses: {}, mobileStatusFilter: ':all', _editorSaves: {},
    rememberDetailView() {}, noteResetDrafts() {}, syncDetailCoverage() {}, _resetActivity() {}, _resetTicketCost() {},
  });
  return h;
}

function openPhoneTicket(state, ticket) {
  state.selectedTicket = ticket;
  state.acceptMobileDetailRoute(ticket);
}

function ticketEvents(state) {
  const listeners = new Map();
  const original = globalThis.EventSource;
  globalThis.EventSource = class {
    addEventListener(name, handler) { listeners.set(name, handler); }
  };
  try { state.connectSSE(); } finally { globalThis.EventSource = original; }
  return (name, ticket) => listeners.get(name)({ data: JSON.stringify(ticket) });
}

test('column keys encode as one segment; ticket and Epic routes take precedence', () => {
  const { state } = columnHarness();
  state.mobileColumnKey = 'QA / café?#';
  assert.equal(state.routeHash(), '#/column/QA%20%2F%20caf%C3%A9%3F%23');
  assert.deepEqual(state.parseHash(state.routeHash()), { view: 'board', ticketId: null, columnKey: 'QA / café?#' });
  state.selectedTicket = { id: 'kon-1' };
  assert.equal(state.routeHash(), '#/t/kon-1');
  state.selectedTicket.source = 'team/one';
  assert.equal(state.routeHash(), '#/s/team%2Fone/t/kon-1');
  state.selectedTicket = null;
  state.selectedEpic = { id: 'kon-epic' };
  assert.equal(state.routeHash(), '#/e/kon-epic');
});

for (const hash of ['#/column/%', '#/column/', '#/column/open/extra', '#/column/open?q=filter', '#/column/unknown']) {
  test(`invalid column link ${hash} replaces the current entry with Tickets`, async () => {
    const h = columnHarness(hash);
    h.state.setupSettingsHistory();
    await h.state.applyRoute();
    assert.equal(h.location.hash, '#/');
    assert.equal(h.entries.length, 1);
    assert.equal(h.state.mobileColumnKey, '');
    assert.equal(h.state.mobileColumnRouteError, '');
  });
}

test('desktop keeps a column URL, and on-screen Back from a direct column replaces it', async () => {
  const h = columnHarness('#/column/done');
  h.state.isMobile = false;
  h.state.setupSettingsHistory();
  await h.state.applyRoute();
  assert.equal(h.state.currentView, 'board');
  assert.equal(h.state.mobileColumnKey, 'done');
  assert.equal(h.location.hash, '#/column/done');
  h.state.isMobile = true;
  assert.equal(h.state.mobileColumnKey, 'done');
  await h.state.mobileColumnBack();
  assert.equal(h.location.hash, '#/');
  assert.equal(h.entries.length, 1);
  assert.deepEqual(h.traversals, []);
});

test('Open Select intent is applied only after Settings accepts the destination', async () => {
  const h = columnHarness('#/', { reactive: true });
  const { state } = h;
  const events = [];
  state.mobileResetListInteraction = () => { if (state.sheet) state.closeSheet(); events.push('reset'); };
  state.mobileStartSelection = () => events.push('select');
  state.mobileRestoreList = position => events.push(['restore', position]);
  state.closeSheet = () => { events.push('close'); state.sheet = null; };
  state.setupSettingsHistory();
  await h.go('general');
  events.length = 0;
  state.dirty = true;
  state.sheet = { type: 'filters' };
  assert.equal(await state.openMobileColumn('open', true, 'open-select'), false);
  assert.equal(state.mobileColumnKey, '');
  assert.deepEqual(events, []);
  state.settingsGuardKeepEditing();
  assert.equal(h.location.hash, '#/settings/general');
  assert.equal(await state.openMobileColumn('open', true, 'open-select'), false);
  await state.settingsGuardDiscard();
  assert.equal(h.location.hash, '#/column/open');
  assert.deepEqual(events, ['close', 'reset', ['restore', null], 'select']);
  assert.equal(h.entries.length, 3);
});

test('ticket Back follows its column entry after a status move; Forward preserves the canonical ticket URL', async () => {
  const h = columnHarness('#/', { reactive: true });
  const { state } = h;
  const ticket = { id: 'kon-1', source: 'team/one', status: 'human_review' };
  state.secondaryTickets = [ticket];
  const restored = [];
  let top = 21;
  state.mobileCaptureList = opener => ({ top, opener, filter: 'filter', anchor: 'another-row', offset: -13 });
  state.mobileRestoreList = position => { restored.push(position); if (position) top = position.top; };
  state.closeDetail = () => { state.selectedTicket = null; };
  state.openMobileTicket = row => { state.selectedTicket = row; state.acceptMobileDetailRoute(row); };
  state.setupSettingsHistory();
  await state.openMobileColumn('human_review', false, 'review-tile');
  assert.equal(h.entries[0].state.__kontoraHistory.mobileList.opener, 'review-tile');
  top = 182;
  state.openMobileTicket(ticket);
  const ticketHash = '#/s/team%2Fone/t/kon-1';
  assert.equal(h.location.hash, ticketHash);
  const saved = { top: 182, opener: 'team%2Fone/kon-1', filter: 'filter', anchor: 'another-row', offset: -13 };
  assert.deepEqual(h.entries[1].state.__kontoraHistory.mobileList, saved);

  ticket.status = 'done';
  state.mobileDetailBack(); await h.flush();
  assert.equal(h.location.hash, '#/column/human_review');
  assert.deepEqual(restored.at(-1), saved, 'the mount receives the original source-qualified opener and scroll');
  h.history.forward(); await h.flush();
  assert.equal(h.location.hash, ticketHash);
  assert.equal(state.selectedTicket.status, 'done');
  state.mobileDetailBack(); await h.flush();
  state.mobileColumnBack(); await h.flush();
  assert.equal(h.location.hash, '#/');
  assert.equal(restored.at(-1).opener, 'review-tile');
  assert.equal(top, 21);
  assert.equal(h.entries.length, 3);
});

test('dismissing a phone ticket on desktop returns to its original column entry', async () => {
  const h = columnHarness();
  const { state } = h;
  state.setupSettingsHistory();
  await state.openMobileColumn('human_review');
  openPhoneTicket(state, { id: 'kon-1' });

  state.isMobile = false;
  state.closeDetail();
  await h.flush();
  assert.equal(state.selectedTicket, null);
  assert.equal(h.location.hash, '#/column/human_review');
  assert.equal(h.cursor(), 1);
  assert.equal(h.entries.length, 3);

  state.isMobile = true;
  state.mobileColumnBack(); await h.flush();
  assert.equal(h.location.hash, '#/');
  assert.equal(state.selectedTicket, null);
});

test('column Back never uses a preceding ticket as its parent', async () => {
  const h = columnHarness();
  const { state } = h;
  state.setupSettingsHistory();
  openPhoneTicket(state, { id: 'kon-1' });
  await state.openMobileColumn('done');
  await state.mobileColumnBack(); await h.flush();
  assert.equal(h.location.hash, '#/');
  assert.equal(state.selectedTicket, null);
  assert.deepEqual(h.traversals, []);
});

test('Escape in phone Settings dismisses the retained detail without changing routes', async () => {
  const h = columnHarness();
  const { state } = h;
  state.setupSettingsHistory();
  openPhoneTicket(state, { id: 'kon-1' });
  await h.go('web');
  assert.equal(state.selectedTicket.id, 'kon-1');

  await state.mobileDetailBack(); await h.flush();
  assert.equal(state.selectedTicket, null);
  assert.equal(state.currentView, 'settings');
  assert.equal(h.location.hash, '#/settings/web');
  assert.equal(h.entries.length, 3);
  assert.deepEqual(h.traversals, []);
});

for (const event of ['ticket_updated', 'ticket_deleted']) {
  for (const columnKey of ['', 'human_review']) {
    test(`${event} restores the ${columnKey || 'filtered home'} position when the open phone ticket disappears`, async () => {
      const h = columnHarness();
      const { state } = h;
      const ticket = { id: 'kon-1', status: 'human_review' };
      const restored = [];
      Object.assign(state, {
        tickets: [ticket], createForm: {}, _selectedTicketUpdateSeq: 0,
        refreshInitContext() {}, archiveDropRow() {}, scheduleBoardFlush() {},
        mobileCaptureList: opener => ({ top: 182, opener, filter: 'project:repo', anchor: 'kon-2', offset: -13 }),
        mobileRestoreList: position => restored.push(position),
      });
      const emit = ticketEvents(state);
      state.setupSettingsHistory();
      if (columnKey) await state.openMobileColumn(columnKey);
      const list = h.location.hash;
      restored.length = 0;
      openPhoneTicket(state, ticket);

      emit(event, { ...ticket, status: 'archived' });
      await h.flush();
      assert.equal(state.selectedTicket, null);
      assert.deepEqual(state.tickets, []);
      assert.equal(h.location.hash, list);
      assert.deepEqual(restored, [{ top: 182, opener: 'kon-1', filter: 'project:repo', anchor: 'kon-2', offset: -13 }]);
      assert.deepEqual(h.traversals, [-1]);
    });
  }
}

test('positions belong to history entries, not the column key', async () => {
  const h = columnHarness();
  const { state } = h;
  let top = 10;
  state.mobileCaptureList = () => ({ top });
  state.mobileRestoreList = position => { top = position?.top || 0; };
  state.setupSettingsHistory();
  await state.openMobileColumn('human_review');
  top = 11;
  await state.openMobileColumn('done');
  top = 22;
  await state.openMobileColumn('human_review');
  top = 33;
  h.history.go(-2); await h.flush();
  assert.equal(state.mobileColumnKey, 'human_review');
  assert.equal(top, 11);
  h.history.go(2); await h.flush();
  assert.equal(state.mobileColumnKey, 'human_review');
  assert.equal(top, 33);
});

const CONFIG = '/api/config';
const BOARD = '/api/board/query';
const failedRead = () => ({ ok: false, status: 500 });

function columnStartup(t, hash) {
  const h = columnHarness(hash, { reactive: true });
  const { state } = h;
  for (const mixin of [kontoraBoard(), kontoraBoardQuery(), kontoraMobile()]) {
    Object.defineProperties(state, Object.getOwnPropertyDescriptors(mixin));
  }
  const config = { custom_statuses: ['release'] };
  const folder = { id: 'team', available: true };
  const ticket = { id: 'kon-1', source: folder.id, status: 'external_status' };
  const records = new Map([[ticket.id, ticket]]);
  const { board } = scopedQueries({ records, sources: () => [{ id: 'primary', available: true }, folder], config,
    projectName: () => '', projectForPath: () => null, projectTicket: row => row });
  const response = data => ({ ok: true, json: async () => structuredClone(data) });
  const reads = [], boardQueries = [];
  const requests = {
    [CONFIG]: () => response(config),
    [BOARD]: query => response(board(query)),
    '/api/board/activity': () => response({}),
  };
  t.mock.method(globalThis, 'fetch', (url, options) => {
    reads.push(url);
    assert.ok(Object.hasOwn(requests, url), `unexpected startup read: ${url}`);
    if (url !== BOARD) return requests[url]();
    assert.equal(options.method, 'POST');
    const query = JSON.parse(options.body);
    boardQueries.push(query);
    return requests[url](query);
  });
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const noop = () => {};
  const unwatch = [];
  Object.assign(state, {
    loading: true, ticketSourcesLoaded: false, ticketsLastLoaded: null, configCache: null,
    searchQuery: '', now: Date.now(),
    initTheme: noop, initMobile: noop, setupSettingsLifecycle: noop,
    _bindGlobalEvents: noop, setupAgentPicker: noop, setupTicketRefresh: noop, applyConfigTheme: noop,
    syncAppliedProjectDefaults: noop, _mountBoard: noop, renderBoard: noop, updateFavicon: noop,
    automationsRefresh: noop, initAssistant: noop, companionInit: noop,
    mobileRestoreList: noop, mobileResetListInteraction: noop,
    $watch(key, callback) {
      const read = () => key.endsWith('()') ? this[key.slice(0, -2)]() : this[key];
      unwatch.push(alpine.window.Alpine.watch(read, callback));
    },
    $nextTick: callback => callback?.(),
    scheduleBoardFlush() { this.recomputeBoard(); },
    connectSSE() { this._releaseInitialSnapshot(); },
  });
  t.after(() => {
    for (const stop of unwatch) stop();
    state._appDestroyed = true;
    state.destroyTicketRefresh();
    state.destroySettingsHistory();
    assert.deepEqual(reads.filter(url => !Object.hasOwn(requests, url)), [], 'no legacy snapshot reads');
  });
  return { ...h, config, folder, ticket, records, requests, reads, boardQueries, response, async start() {
    try { await state.init(); } finally { clearInterval(state._nowTimer); }
  } };
}

for (const [key, delayedRead] of [['release', CONFIG], ['external_status', BOARD]]) {
  test(`startup waits for ${delayedRead} before validating ${key}`, async t => {
    const hash = '#/column/' + key;
    const h = columnStartup(t, hash);
    const read = h.requests[delayedRead];
    let release;
    h.requests[delayedRead] = (...args) => new Promise(resolve => { release = () => resolve(read(...args)); });
    const startup = h.start();
    try {
      await h.flush();
      assert.equal(typeof release, 'function', 'startup reached the delayed read');
      assert.equal(h.state.loading, true);
      assert.equal(h.state.ticketColumnRouteStatus(key), 'pending');
      assert.equal(h.state.mobileColumnRouteError, '');
      assert.equal(h.location.hash, hash);
      assert.equal(h.entries.length, 1);
    } finally {
      release?.();
      await startup;
    }
    assert.equal(h.state.loading, false);
    assert.equal(h.state.mobileColumnKey, key);
    assert.equal(h.state.mobileColumnRouteError, '');
    assert.equal(h.location.hash, hash);
    assert.equal(h.entries.length, 1);
    assert.equal(h.boardQueries[0]?.view, 'phone-column');
    assert.equal(h.boardQueries[0]?.column, key);
  });
}

const FOLDER_OBSERVATION = 'folder observation';
for (const [failure, recoveredKey] of [[CONFIG, 'release'], [FOLDER_OBSERVATION, 'external_status'],
  [BOARD, 'external_status'], [CONFIG, '']]) {
  test(`failed ${failure} keeps the column URL until Retry ${recoveredKey ? 'confirms it' : 'rules it out'}`, async t => {
    const key = recoveredKey || 'missing';
    // Noncanonical but equivalent escapes must not be rewritten on failure.
    const hash = '#/column/%' + key.charCodeAt(0).toString(16) + key.slice(1);
    const h = columnStartup(t, hash);
    const unavailableFolder = failure === FOLDER_OBSERVATION;
    const read = h.requests[failure];
    if (unavailableFolder) {
      h.folder.available = false;
      const readBoard = h.requests[BOARD];
      h.requests[BOARD] = query => {
        // A normal query reads the cached folder health; a Retry re-observes it.
        if (query.retry) h.folder.available = true;
        return readBoard(query);
      };
    } else h.requests[failure] = failedRead;
    await h.start();
    assert.equal(h.state.mobileColumnKey, key);
    assert.equal(h.state.mobileColumnRouteError, 'Couldn’t verify this list');
    assert.equal(h.location.hash, hash);
    assert.equal(h.entries.length, 1);
    if (!unavailableFolder) h.requests[failure] = read;
    const readCount = h.reads.length;
    const boardCount = h.boardQueries.length;
    await h.state.retryMobileColumnRoute();
    await h.flush();
    assert.equal(h.reads.slice(readCount).filter(url => url === CONFIG).length, 1);
    const queries = h.boardQueries.slice(boardCount);
    assert.equal(queries.length, 1);
    assert.equal(queries[0].view, 'phone-column');
    assert.equal(queries[0].column, key);
    if (unavailableFolder) assert.equal(queries[0].retry, true, 'Retry must ask the server to re-observe the folder');
    assert.equal(h.state.mobileColumnRouteError, '');
    assert.equal(h.state.mobileColumnKey, recoveredKey);
    assert.equal(h.location.hash, recoveredKey ? '#/column/' + key : '#/');
    assert.equal(h.entries.length, 1);
  });
}

for (const failedConfig of [false, true]) {
  test(`losing the last inferred status row ${failedConfig ? 'offers list Retry after a failed read' : 'returns to Tickets'}`, async t => {
    const hash = '#/column/external_status';
    const h = columnStartup(t, hash);
    await h.start();
    assert.equal(h.state.mobileColumnKey, 'external_status');
    if (failedConfig) {
      h.requests[CONFIG] = failedRead;
      await h.state.readTicketColumnConfig();
    }
    const moved = { ...h.ticket, status: 'done' };
    h.records.set(moved.id, moved);
    h.state.queueTicketUpdate(moved);
    assert.equal(h.location.hash, hash, 'the event alone does not establish that the column is empty');
    t.mock.timers.runAll();
    await h.flush();
    assert.equal(h.boardQueries.length, 2, 'the update re-queries the scoped list');
    assert.equal(h.location.hash, failedConfig ? hash : '#/');
    assert.equal(h.state.mobileColumnKey, failedConfig ? 'external_status' : '');
    assert.equal(h.state.mobileColumnRouteError, failedConfig ? 'Couldn’t verify this list' : '');
    assert.equal(h.entries.length, 1);
  });
}

test('Retry cannot restore the failed column after a newer navigation', async t => {
  const h = columnStartup(t, '#/column/release');
  h.requests[CONFIG] = failedRead;
  await h.start();
  assert.equal(h.state.mobileColumnRouteError, 'Couldn’t verify this list');
  let finish;
  h.requests[CONFIG] = () => new Promise(resolve => { finish = resolve; });
  const retry = h.state.retryMobileColumnRoute();
  await h.state.openMobileColumn('done');
  finish(h.response(h.config));
  await retry;
  assert.equal(h.state.mobileColumnKey, 'done');
  assert.equal(h.state.mobileColumnRouteError, '');
  assert.equal(h.location.hash, '#/column/done');
  assert.equal(h.entries.length, 2);
});

// Hold the template, YAML module and HTTP responses independently. No wall clock timing.
function screenNavigation(view) {
  const screen = deferred(), parser = deferred(), imports = [], requests = [], intervals = new Set();
  const path = `/bundle/${view}-0123456789abcdef.js`;
  const template = { dataset: { module: path } };
  const module = { default: '<section></section>' };
  if (view === 'settings') module.createSettingsCodec = createSettingsCodec;
  if (view === 'stats') module.createStatsCharts = createStatsCharts;
  const ctx = vm.createContext({
    KONTORA_LAZY_SCREENS: true, AbortController, console, URL, clockHM: () => '12:00',
    document: { querySelector: selector => selector === `template[data-screen="${view}"]` ? template : null },
    window: { addEventListener() {}, removeEventListener() {}, confirm: () => false },
    loadModule(url) {
      imports.push(url);
      if (url === path + '?v=1') return Promise.resolve(module);
      return url === path ? screen.promise : parser.promise;
    },
    fetch(url, options) {
      const gate = deferred();
      requests.push({ ...gate, url, method: options?.method || 'GET', signal: options?.signal });
      return gate.promise;
    },
    setInterval(fn) { intervals.add(fn); return fn; }, clearInterval(fn) { intervals.delete(fn); },
  });
  for (const name of ['screens', 'settings', 'stats', 'automations']) {
    const source = readFileSync(new URL(`../ui/${name}.js`, import.meta.url), 'utf8')
      .replace(/^import .*;\n/gm, '').replace(/^export /gm, '').replaceAll('import(', 'loadModule(');
    vm.runInContext(source, ctx);
  }
  const state = Object.assign(ctx.kontoraSettings(), ctx.kontoraStats(), ctx.kontoraAutomations(), {
    currentView: 'board', _navigationSeq: 0, configCache: {},
    mobileBeforeNavigate() {}, flushEditSave() {}, _invalidateStageLogs() {}, _stopActivityPoll() {}, closeTerminal() {},
    writeHash() { this.written = this.currentView; },
  });
  return { state, imports, requests, intervals, parser, screen, path, preload: () => ctx.loadScreen(view),
    mount: () => screen.resolve(module),
    answer: (data, i = 0) => requests[i].resolve({ ok: true, status: 200, json: async () => data }) };
}

test('Settings overlaps one raw read with the template and YAML, then builds one clean form', async () => {
  const h = screenNavigation('settings');
  const preload = h.preload();
  assert.deepEqual(h.imports.sort(), [h.path, '/vendor/yaml@2.9.1/yaml.mjs']);
  assert.equal(h.requests.length, 0, 'loading static assets does not authorize a raw read');
  const first = h.state.gotoView('settings');
  const latest = h.state.gotoView('settings');
  assert.deepEqual(h.requests.map(r => [r.method, r.url]), [['GET', '/api/config/raw']]);
  const content = '# keep me\ninstance_name: first\n';
  h.answer({ content });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.state.currentView, 'board');
  assert.equal(h.state.settingsConfig, null);
  h.mount();
  await preload;
  assert.equal(await first, false);
  assert.equal(h.state.settingsLoading, true);
  h.parser.resolve(yaml);
  await latest;
  assert.equal(h.state.settingsConfig.general.instance_name, 'first');
  assert.equal(h.state.settingsDirty(), false);
  assert.equal(await h.state._settingsWrite(), content);
  h.state.settingsConfig.general.instance_name = 'edited';
  assert.equal(await h.state._settingsWrite(), '# keep me\ninstance_name: edited\n');
  h.state.discardSettings();
  await h.state.gotoView('board');
  await h.state.gotoView('settings');
  assert.equal(h.requests.length, 1);
  assert.equal(h.imports.length, 2);
});

test('Settings rejects a screen without its codec, cancels the raw read and retries the combined module', async () => {
  const h = screenNavigation('settings');
  const first = h.state.gotoView('settings');
  h.screen.resolve({ default: '<section></section>' });
  assert.equal(await first, false);
  assert.equal(h.state.currentView, 'board');
  assert.equal(h.requests[0].signal.aborted, true);
  assert.equal(h.state.settingsNeedsProtection(), false);
  const retry = h.state.gotoView('settings');
  h.parser.resolve(yaml);
  h.answer({ content: 'instance_name: current\n' }, 1);
  await retry;
  assert.equal(h.state.settingsConfig.general.instance_name, 'current');
  assert.deepEqual(h.imports, ['/vendor/yaml@2.9.1/yaml.mjs', h.path, h.path + '?v=1']);
});

test('Settings never starts a raw read while startup checks access or after sign-in becomes necessary', async () => {
  for (const startup of [{ configCache: null, boardScoped: true, loading: true }, { loading: true }, { needsAuth: true }]) {
    const h = screenNavigation('settings');
    Object.assign(h.state, startup);
    const route = h.state.gotoView('settings');
    assert.equal(h.requests.length, 0);
    if (!startup.boardScoped) h.state.needsAuth = true;
    h.mount();
    assert.equal(await route, false);
    assert.equal(h.requests.length, 0);
  }
});

test('Settings reports a raw response error without waiting for YAML or repeating the request', async () => {
  for (const [status, expected] of [[401, 'auth'], [501, 'unavailable'], [503, 'parse-error']]) {
    const h = screenNavigation('settings');
    const route = h.state.gotoView('settings');
    h.requests[0].resolve({ status, ok: false });
    h.mount();
    await route;
    assert.equal(h.state.settingsState, expected);
    assert.equal(Boolean(h.state.needsAuth), status === 401);
    assert.equal(h.state.settingsLoading, false);
    assert.equal(h.requests.length, 1);
  }
});

test('a reload before the Settings template arrives invalidates the first raw read', async () => {
  const h = screenNavigation('settings');
  const route = h.state.gotoView('settings');
  h.answer({ content: 'instance_name: old\n' });
  await h.state._settingsRefreshForm();
  assert.equal(h.requests[0].signal.aborted, true);
  h.parser.resolve(yaml);
  h.mount();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.requests.length, 2);
  h.answer({ content: 'instance_name: current\n' }, 1);
  await route;
  assert.equal(h.state.settingsBaseline.general.instance_name, 'current');
});

for (const view of ['settings', 'stats', 'automations']) {
  test(`${view} discards a late unauthorized response after navigation cancels the template`, async () => {
    const h = screenNavigation(view);
    const route = h.state.gotoView(view);
    assert.equal(h.requests.length, 1);
    await h.state.gotoView('board');
    assert.equal(h.requests[0].signal.aborted, true);
    h.requests[0].resolve({ status: 401 });
    h.mount();
    assert.equal(await route, false);
    assert.ok(!h.state.needsAuth);
    assert.equal(h.state.currentView, 'board');
    assert.equal(h.state.settingsConfig, null);
    assert.equal(h.intervals.size, 0);
  });
}

test('a refused move starts no private read and keeps the original guard destination', async () => {
  for (const view of ['stats', 'automations']) {
    const h = screenNavigation(view);
    Object.assign(h.state, { currentView: 'settings', settingsNewStage: 'draft' });
    const route = h.state.gotoView(view);
    h.mount();
    assert.equal(await route, false);
    assert.equal(h.state.settingsGuardTarget, view);
    assert.equal(h.requests.length, 0);
  }
  const h = screenNavigation('settings');
  Object.assign(h.state, { currentView: 'automations', automationsEditing: true });
  const route = h.state.gotoView('settings');
  h.mount();
  assert.equal(await route, false);
  assert.equal(h.requests.length, 0);
});

test('Stats retries an incomplete screen module without reading private data', async () => {
  const h = screenNavigation('stats');
  const preload = h.preload();
  h.screen.resolve({ default: '<section></section>' });
  await assert.rejects(preload, /Missing Stats charts/);
  await h.preload();
  assert.deepEqual(h.imports, [h.path, h.path + '?v=1']);
  assert.equal(h.requests.length, 0);
  assert.equal(h.state.statsCards().length, 6);
});

test('Stats reads the selected filters before the template, but polls only after activation', async () => {
  const h = screenNavigation('stats');
  Object.assign(h.state, { statsProject: 'a/b', statsPipeline: 'ci', statsRange: '30d' });
  const route = h.state.gotoView('stats');
  assert.deepEqual(h.requests.map(r => [r.method, r.url]), [['GET', '/api/stats?range=30d&project=a%2Fb&pipeline=ci']]);
  h.answer({ live: { queued: 7 } });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.state.stats, null);
  assert.equal(h.intervals.size, 0);
  h.mount();
  await route;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.state.statsDerived.live.queued, 7);
  assert.equal(h.requests.length, 1);
  assert.equal(h.intervals.size, 1);
  await h.state.gotoView('board');
  assert.equal(h.intervals.size, 0);
  assert.equal(h.state.statsDerived.live.queued, 7);
});

test('Stats discards a read for filters that changed while the template loaded', async () => {
  const h = screenNavigation('stats');
  const route = h.state.gotoView('stats');
  h.state.setStatsRange('1w');
  h.mount();
  await route;
  assert.deepEqual(h.requests.map(r => r.url), ['/api/stats?range=90d', '/api/stats?range=1w']);
  assert.equal(h.requests[0].signal.aborted, true);
  h.answer({ live: { queued: 4 } }, 1);
  h.requests[0].resolve({ status: 401 });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.state.statsDerived.live.queued, 4);
  assert.ok(!h.state.needsAuth);
});

test('an Automations visit after startup reads only the list while the template loads', async () => {
  const h = screenNavigation('automations');
  const route = h.state.gotoView('automations');
  assert.deepEqual(h.requests.map(r => [r.method, r.url]), [['GET', '/api/automations']]);
  h.answer({ available: true, definitions: [{ id: 'report', revision: 1 }] });
  h.mount();
  await route;
  assert.equal(h.state.automations[0].id, 'report');
  assert.equal(h.state.automationsEditing, false);
  assert.equal(h.requests.length, 1);
});

test('Automations joins the startup list read before the template and waits to open the view', async () => {
  const h = screenNavigation('automations');
  const list = deferred();
  let joins = 0;
  h.state._backgroundRead = (name, { join }) => {
    assert.equal(name, 'automations');
    assert.equal(join, true);
    joins++;
    return list.promise;
  };
  const route = h.state.gotoView('automations');
  assert.equal(joins, 1);
  assert.equal(h.state.automationsBeforeUnload, null);
  list.resolve(true);
  h.mount();
  await route;
  assert.equal(h.state.written, 'automations');
  assert.equal(joins, 1);
  assert.equal(h.requests.length, 0);
});

test('existing route identities remain compatible', () => {
  const { state } = harness();
  assert.deepEqual(state.parseHash('#/s/team%2Fone/t/kon-1'), { view: 'board', source: 'team/one', ticketId: 'kon-1' });
  assert.equal(state.parseHash('#/t/%').ticketId, '%');
  assert.equal(state.parseHash('#/e/kon-epic').epicId, 'kon-epic');
  assert.equal(state.parseHash('#/archive/t/kon-old').ticketId, 'kon-old');
  assert.equal(state.parseHash('#/automations/a%2Fb/edit?q=timer').automationsId, 'a/b');
});
