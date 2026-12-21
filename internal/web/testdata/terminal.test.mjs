import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext } from 'node:vm';
import { FitAddon } from '../static/vendor/addon-fit@0.11.0/addon-fit.mjs';
import { Unicode11Addon } from '../static/vendor/addon-unicode11@0.9.0/addon-unicode11.mjs';
import { WebglAddon } from '../static/vendor/addon-webgl@0.19.0/addon-webgl.mjs';
import { Terminal } from '../static/vendor/xterm@6.0.0/xterm.mjs';
import { kontoraActivity } from '../ui/activity.js';
import { kontoraMobile } from '../ui/mobile.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraTerminal, termState } from '../ui/terminal.js';
import { kontoraTickets } from '../ui/tickets.js';

test('vendored xterm modules import and initialize without a browser', t => {
  const term = new Terminal({ allowProposedApi: true });
  t.after(() => term.dispose());
  const fit = new FitAddon();
  term.loadAddon(fit);
  assert.equal(fit.proposeDimensions(), undefined, 'Fit needs an attached terminal');
  term.loadAddon(new Unicode11Addon());
  term.unicode.activeVersion = '11';
  assert.equal(term.unicode.activeVersion, '11');
  const webgl = new WebglAddon();
  t.after(() => webgl.dispose());
  assert.equal(typeof webgl.onContextLoss, 'function');
});

// Give each page a fresh module cache and resolve browser URLs against the vendored files.
const terminalSource = readFileSync(new URL('../ui/terminal.js', import.meta.url), 'utf8')
  .replace(/^export /gm, '').replaceAll('import(', 'importAsset(');

function terminalPage(failModule) {
  const imports = [], links = [], connections = [];
  const handles = runInNewContext(terminalSource + '\n({ state: kontoraTerminal(), termState })', {
    async importAsset(path) {
      imports.push(path);
      if (failModule && path.endsWith(failModule)) throw new Error('module unavailable');
      return import(new URL('../static' + path, import.meta.url));
    },
    document: {
      createElement: () => ({ remove() { this.removed = true; } }),
      head: { appendChild: link => links.push(link) },
    },
    clearTimeout,
  });
  const { executionActive, hasLiveTerminal, terminalWanted } = kontoraTickets();
  const state = Object.assign(handles.state, kontoraSources(), {
    executionActive, hasLiveTerminal, terminalWanted,
    selectedTicket: { id: 'live', status: 'in_progress' }, currentView: 'board',
    isMobile: false, activeTab: 'session', detailTab: 'terminal', _terminalSeq: 0,
    terminalOpen: false, terminalRW: false, $nextTick: async () => {},
    _connectTerminal(seq) { connections.push(seq); this._applyTerminalRenderer(); },
    mobileResetTerminalInput() {},
  });
  return { state, handles: handles.termState, imports, links, connections };
}

const studio = { source: 'server-studio', can_control: true };

test('folders and stale server tickets cannot open or preload a terminal', async () => {
  const { state, imports, connections } = terminalPage();
  for (const [owner, available] of [[{ source: 'folder' }, true], [{ ...studio, _boardStale: true }, true], [studio, false]]) {
    state.ticketSources = [{ id: studio.source, kind: 'server', available }];
    state.selectedTicket = { id: 'live', status: 'in_progress', ...owner };
    assert.equal(state.outputSubjectKey(), owner.source === 'folder' ? null : 'server-studio:live');
    assert.equal(state.terminalWanted(), false);
    assert.equal(state.preloadTerminal(state.selectedTicket), undefined);
    await state.openTerminal();
    state.reconnectTerminal();
    assert.equal(state.terminalOpen, false);
  }
  assert.deepEqual([imports, connections], [[], []]);
});

test('only a live ticket preloads assets, without opening a terminal or enabling input', async () => {
  const { state, handles, imports, links, connections } = terminalPage();
  for (const ticket of [null, { id: 'unknown' }, { ...state.selectedTicket, execution_active: false },
    { ...state.selectedTicket, source: 'remote' },
    { ...state.selectedTicket, stage: 'check', graph_definition: { nodes: [{ id: 'check', type: 'action' }] } },
  ]) state.preloadTerminal(ticket);
  assert.deepEqual([imports, links], [[], []]);

  state.activeTab = 'ticket';
  const preload = state.preloadTerminal(state.selectedTicket);
  assert.equal(links[0].rel, 'stylesheet');
  assert.match(links[0].href, /\/xterm\.css$/);
  links[0].onload();
  await preload;
  assert.deepEqual([handles.Terminal, handles.FitAddon, handles.Unicode11Addon, handles.WebglAddon],
    [Terminal, FitAddon, Unicode11Addon, WebglAddon]);
  assert.deepEqual([handles.term, handles.ws, handles.inputDisposable], [null, null, null]);
  assert.deepEqual([state._terminalSeq, state.terminalOpen, state.terminalRW, state.terminalSubjectKey], [0, false, false, null]);
  assert.deepEqual(connections, []);
});

test('an open shares all pending imports and waits for the preload stylesheet', async () => {
  const { state, links, imports, connections } = terminalPage();
  const first = state.preloadTerminal(state.selectedTicket);
  const second = state.preloadTerminal(state.selectedTicket);
  const opening = state.openTerminal();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(imports.length, 4);
  assert.equal(links.length, 1);
  assert.deepEqual(connections, []);
  links[0].onload();
  await Promise.all([first, second, opening]);
  assert.deepEqual(connections, [1]);
});

test('a failed stylesheet preload is silent and an open replaces only the failed link', async () => {
  const { state, links, imports, connections } = terminalPage();
  const preload = state.preloadTerminal(state.selectedTicket);
  links[0].onerror();
  await preload;
  assert.equal(links[0].removed, true);
  assert.equal(state.terminalError, null);
  const opening = state.openTerminal();
  links[1].onload();
  await opening;
  assert.equal(imports.length, 4);
  assert.deepEqual(connections, [1]);
});

test('a failed module preload retries with a fresh URL and reuses the other assets', async () => {
  const { state, links, imports, connections } = terminalPage('addon-fit.mjs');
  const preload = state.preloadTerminal(state.selectedTicket);
  links[0].onload();
  await preload;
  assert.equal(state.terminalError, null);
  await state.openTerminal();
  assert.equal(links.length, 1);
  assert.equal(imports.length, 5);
  assert.equal(imports.at(-1), imports.find(path => path.endsWith('addon-fit.mjs')) + '?retry=1');
  assert.deepEqual(connections, [1]);
});

test('forced DOM skips WebGL until Auto, which can recover from a failed import on the next open', async () => {
  const { state, handles, links, imports, connections } = terminalPage('addon-webgl.mjs');
  state.setTerminalRenderer('dom');
  const preload = state.preloadTerminal(state.selectedTicket);
  links[0].onload();
  await preload;
  handles.term = { options: {}, loadAddon() {} };
  await state.openTerminal();
  assert.equal(imports.length, 3);
  assert.equal(handles.WebglAddon, null);
  state.setTerminalRenderer('auto');
  state.closeTerminal();
  await state.openTerminal();
  assert.equal(imports.length, 4);
  assert.equal(handles.webgl, null);
  assert.equal(state.terminalError, null);
  state.closeTerminal();
  await state.openTerminal();
  assert.equal(imports.length, 5);
  assert.ok(handles.webgl);
  assert.equal(connections.length, 3);
  handles.webgl.dispose();
});

for (const [cause, invalidate] of [
  ['another subject', state => { state.selectedTicket = { ...state.selectedTicket, id: 'other' }; }],
  ['the same ID on a server', state => { state.selectedTicket = { ...state.selectedTicket, ...studio }; }],
  ['another layout', state => { state.isMobile = true; }],
  ['teardown', state => { state.closeTerminal(); }],
]) {
  test(`finishing a preload cannot attach a stale opening after ${cause}`, async () => {
    const { state, links, connections } = terminalPage();
    const preload = state.preloadTerminal(state.selectedTicket);
    const opening = state.openTerminal();
    invalidate(state);
    links[0].onload();
    await Promise.all([preload, opening]);
    assert.deepEqual(connections, []);
    assert.equal(state.terminalOpen, false);
  });
}

const input = data => ({ type: 'input', data });
const paste = text => input('\x1b[200~' + text + '\x1b[201~');
const enter = input('\r');

function terminal(t, ticket = {}, { mobile = true, pending = false, protocol = 'http:' } = {}) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  class Socket {
    static OPEN = 1;
    readyState = 0;
    sent = [];
    constructor(url) { this.url = url; }
    open() { this.readyState = Socket.OPEN; this.onopen(); }
    send(frame) {
      if (this.failWrite) throw new Error('socket write failed');
      this.sent.push(JSON.parse(frame));
    }
    close() { this.readyState = 3; }
  }
  const oldSocket = globalThis.WebSocket;
  const oldLocation = globalThis.location;
  globalThis.WebSocket = Socket;
  globalThis.location = { protocol, host: '127.0.0.1' };
  t.after(() => {
    globalThis.WebSocket = oldSocket;
    globalThis.location = oldLocation;
    Object.assign(termState, { term: null, ws: null, fit: null, inputDisposable: null });
  });

  const listeners = new Set();
  const term = {
    cols: 80, rows: 24, options: {}, modes: { bracketedPasteMode: true },
    writes: [],
    write(data, done) { this.writes.push(data); done(); },
    onData(cb) { listeners.add(cb); return { dispose: () => listeners.delete(cb) }; },
    input(data) { if (!this.options.disableStdin) listeners.forEach(cb => cb(data)); },
    paste(text) {
      const data = text.replace(/\r?\n/g, '\r');
      this.input(this.modes.bracketedPasteMode && !this.options.ignoreBracketedPasteMode ? paste(data).data : data);
    },
  };
  Object.assign(termState, { term, fit: { proposeDimensions: () => null } });
  const { executionActive, hasLiveTerminal, terminalWanted } = kontoraTickets();
  const state = Object.assign(kontoraTerminal(), kontoraSources(), {
    isMobile: mobile, currentView: 'board', detailTab: 'terminal', activeTab: 'session',
    selectedTicket: { id: 'live', status: 'in_progress', waiting_question: 'Which branch?', ...ticket },
    _terminalSeq: 1, _ticketDetailSeq: 1, _navigationSeq: 1,
    terminalOpen: true, terminalRW: true, mobileTerminalInputTarget: 'composer',
    executionActive, hasLiveTerminal, terminalWanted,
    async _loadTerminalAssets() {}, async $nextTick() {},
    _connectTerminal(seq) { this._connectWs(seq); },
    mobileResetTerminalInput() { this.mobileTerminalInputTarget = null; },
  });
  const subjectKey = state.terminalSubjectKey = state.outputSubjectKey();
  const question = state.selectedTicket.waiting_question;
  const guard = { subjectKey, isCurrent: () => state.selectedTicket?.waiting_question === question
    && state.mobileTerminalInputTarget === 'composer' };
  state._connectWs(state._terminalSeq);
  const ws = termState.ws;
  if (!pending) ws.open();
  return { state, ws, term, guard, send: (text = 'answer') => state.sendGuardedTerminalCompose(text, guard),
    finish: () => t.mock.timers.tick(150) };
}

function serverViewer(t, mobile = false) {
  const { state, ws } = terminal(t, studio, { mobile });
  const server = { id: studio.source, kind: 'server', available: true };
  Object.assign(state, kontoraActivity(), {
    ticketSources: [server], _activityLoadSeq: 0,
    _invalidateStageLogs() {}, _invalidateRawLog() {}, resetChanges() {},
  });
  const oldDocument = globalThis.document;
  globalThis.document = { hidden: false };
  t.after(() => { globalThis.document = oldDocument; });
  return { state, ws, server, ticket: state.selectedTicket };
}

test('an offline server ticket cannot close the active automation terminal', t => {
  const { state, server, ticket } = serverViewer(t);
  state.currentView = 'automations';
  state.automationsTab = 'session';
  state.automationsOutputSubject = () => ({ id: ticket.id, kind: 'automation', n: 1, status: 'in_progress' });
  state.terminalSubjectKey = state.outputSubjectKey();
  termState.fit.fit = () => {};
  state._connectWs(state._terminalSeq);
  const automation = termState.ws;
  automation.open();
  server.available = false;
  state.reconcileOutput(ticket);
  assert.equal(termState.ws, automation);
  assert.equal(automation.readyState, WebSocket.OPEN);
  assert.equal(state.terminalRW, true);
});

for (const mobile of [false, true]) test(`a hidden server session resumes once and read-only when visible: mobile=${mobile}`, async t => {
  const { state, server, ticket, ws } = serverViewer(t, mobile);
  globalThis.document.hidden = true;
  server.available = false;
  state.reconcileOutput(ticket);
  assert.equal(ws.readyState, 3);
  server.available = true;
  state.reconcileOutput(ticket, { openTerminal: false });
  assert.equal(state.terminalOpen, false);
  globalThis.document.hidden = false;
  state.terminalVisibilityChanged();
  await new Promise(resolve => setImmediate(resolve));
  const resumed = termState.ws;
  assert.equal(resumed?.url, 'ws://127.0.0.1/api/servers/server-studio/tickets/live/terminal?cols=80&rows=24&stream=pane');
  resumed.open();
  resumed.onclose();
  state.terminalVisibilityChanged();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(termState.ws, null, 'a socket failure still needs Retry');
});

test('visibility cannot resume a server session on a local namesake', t => {
  const { state, server, ticket } = serverViewer(t);
  server.available = false;
  state.reconcileOutput(ticket);
  globalThis.document.hidden = true;
  server.available = true;
  state.reconcileOutput(ticket, { openTerminal: false });
  state.selectedTicket = { id: ticket.id, status: 'in_progress' };
  globalThis.document.hidden = false;
  state.terminalVisibilityChanged();
  assert.equal(state.terminalOpen, false);
});

test('a server run that finishes while hidden returns to its completed Activity', t => {
  const { state, server, ticket } = serverViewer(t);
  state.switchTab = tab => { state.activeTab = tab; };
  server.available = false;
  state.reconcileOutput(ticket);
  globalThis.document.hidden = true;
  server.available = true;
  state.selectedTicket = { ...ticket, status: 'done', history: [{ stage: 'code' }, { stage: 'code' }] };
  state.reconcileOutput(ticket, { openTerminal: false });
  state.reconcileOutput(state.selectedTicket, { openTerminal: false });
  assert.equal(state.outputTab(), 'session');
  globalThis.document.hidden = false;
  state.terminalVisibilityChanged();
  assert.equal(state.outputTab(), 'activity');
  assert.equal(state.outputRunKey(), 'code#1');
});

test('returning from Assistant resumes a suspended server viewer without a browser visibility change', async t => {
  const { state, server, ticket } = serverViewer(t, true);
  const oldWindow = globalThis.window;
  globalThis.window = {};
  t.after(() => { globalThis.window = oldWindow; });
  let viewChanged;
  Object.assign(state, {
    $watch(key, callback) { if (key === 'currentView') viewChanged = callback; },
    async $nextTick(fn) { fn?.(); }, _updateMobileLayout() {}, _updateMobileViewport() {}, _syncMobileSheet() {},
    syncDetailCoverage() {}, restoreDetailScroll() {},
  });
  kontoraMobile().initMobile.call(state);
  server.available = false;
  state.reconcileOutput(ticket);
  state.currentView = 'assistant';
  viewChanged();
  server.available = true;
  state.reconcileOutput(ticket, { openTerminal: false });
  assert.equal(state.terminalOpen, false);
  state.currentView = 'board';
  viewChanged();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(state.terminalOpen, true);
  assert.equal(state.terminalRW, false);
});

for (const tab of ['activity', 'logs']) test(`server ${tab} waits for the board to become visible`, t => {
  const { state, server, ticket } = serverViewer(t, true);
  const reads = [];
  Object.assign(state, { detailTab: tab, _activityExplicit: true, activityStage: 'code', activityRun: 1, logViewStage: 'code',
    fetchActivity(stage, run) { reads.push([stage, run]); }, fetchStageLogs(key, stage) { reads.push([key, stage]); } });
  server.available = false;
  state.reconcileOutput(ticket);
  state.currentView = 'assistant';
  server.available = true;
  state.reconcileOutput(ticket, { openTerminal: false });
  assert.deepEqual(reads, []);
  state.currentView = 'board';
  globalThis.document.hidden = true;
  state.reconcileOutput(ticket, { openTerminal: false });
  assert.deepEqual(reads, []);
  globalThis.document.hidden = false;
  state.terminalVisibilityChanged();
  state.terminalVisibilityChanged();
  assert.deepEqual(reads, tab === 'activity' ? [['code', 1]] : [['server-studio/live', 'code']]);
});

for (const [owner, protocol, path, key] of [
  [{}, 'http:', 'ws://127.0.0.1/ws/terminal/live%201', 'primary:live 1'],
  [studio, 'https:', 'wss://127.0.0.1/api/servers/server-studio/tickets/live%201/terminal', 'server-studio:live 1'],
]) {
  test(`terminal connects to ${key} on the board origin`, async t => {
    const { state, ws, term } = terminal(t, { id: 'live 1', ...owner }, { protocol });
    assert.equal(state.terminalWanted(), true);
    assert.equal(state.terminalSubjectKey, key);
    assert.equal(ws.url, path + '?cols=80&rows=24&stream=pane&rw=1');
    assert.equal(ws.binaryType, 'arraybuffer');
    ws.onmessage({ data: Uint8Array.of(0, 255).buffer });
    await Promise.resolve();
    assert.deepEqual(term.writes, [Uint8Array.of(0, 255)]);
    term.input('a');
    state.setTerminalRW(false);
    term.input('b');
    assert.deepEqual(ws.sent, [input('a'), { type: 'mode', rw: false }]);
  });
}

test('a pending server socket cannot take over a same-ID local terminal', async t => {
  const { state, ws, term } = terminal(t, studio, { mobile: false, pending: true });
  state.selectedTicket = { id: 'live', status: 'in_progress' };
  ws.open();
  assert.equal(state.terminalConnected, false);
  assert.equal(ws.readyState, 3);
  ws.onclose();
  assert.equal(state.terminalError, null);
  await state.openTerminal();
  const local = termState.ws;
  assert.equal(local.url, 'ws://127.0.0.1/ws/terminal/live?cols=80&rows=24&stream=pane');
  local.open();
  ws.onmessage({ data: Uint8Array.of(1).buffer });
  ws.onclose();
  state.setTerminalRW(true);
  term.input('local');
  local.onmessage({ data: Uint8Array.of(2).buffer });
  await Promise.resolve();
  assert.deepEqual(term.writes, [Uint8Array.of(2)]);
  assert.deepEqual(ws.sent, []);
  assert.deepEqual(local.sent, [{ type: 'mode', rw: true }, input('local')]);
});

for (const [cause, invalidate] of [
  ['same ID on another server', state => { state.selectedTicket = { ...state.selectedTicket, source: 'server-linux' }; }],
  ['stale card', state => { state.selectedTicket._boardStale = true; }],
  ['offline source', state => { state.ticketSources = [{ id: studio.source, kind: 'server', available: false }]; }],
]) {
  test(`a server terminal drops queued output and blocks input after ${cause}`, async t => {
    const { state, ws, term, finish } = terminal(t, studio, { mobile: false });
    ws.onmessage({ data: Uint8Array.of(1).buffer });
    assert.equal(state.sendTerminalCompose('before'), true);
    invalidate(state);
    await Promise.resolve();
    assert.deepEqual(term.writes, []);
    term.input('stale');
    term.element = { clientWidth: 800, clientHeight: 480, style: {} };
    termState.fit.proposeDimensions = () => ({ cols: 90, rows: 30 });
    state.refitTerminal();
    assert.equal(state.sendTerminalCompose('after'), false);
    finish();
    state.setTerminalRW(false);
    assert.deepEqual(ws.sent, [paste('before')]);
  });
}

for (const mobile of [false, true]) for (const first of ['socket', 'board']) {
  test(`server retry starts read-only without replay when ${first} disconnects first: mobile=${mobile}`, async t => {
    const { state, ws, send, finish } = terminal(t, studio, { mobile });
    const reply = send();
    if (first === 'socket') {
      ws.onclose();
      assert.equal(state.terminalRW, false);
    }
    state.ticketSources = [{ id: studio.source, kind: 'server', available: false }];
    state.closeTerminal();
    assert.equal(state.terminalConnected, false);
    assert.equal(state.terminalRW, false);
    assert.match(state.terminalError, /Retry/);
    state.reconnectTerminal();
    assert.equal(termState.ws, null);
    state.ticketSources[0].available = true;
    state.reconnectTerminal();
    await new Promise(resolve => setImmediate(resolve));
    const retry = termState.ws;
    assert.equal(retry.url, 'ws://127.0.0.1/api/servers/server-studio/tickets/live/terminal?cols=80&rows=24&stream=pane');
    retry.open();
    if (first === 'board') ws.onclose();
    assert.equal(state.terminalConnected, true);
    assert.equal(state.terminalError, null);
    finish();
    assert.equal(await reply, 'partial');
    assert.deepEqual(ws.sent, [paste('answer')]);
    assert.deepEqual(retry.sent, []);
  });
}

test('guarded compose counts paste and deferred Enter, excluding duplicate submits', async t => {
  const h = terminal(t);
  const reply = h.send('hello\x1b\x00\r\nworld');
  assert.deepEqual(h.ws.sent, [paste('hello\rworld')]);
  assert.equal(h.state.terminalGuardedComposePending, true);
  assert.equal(await h.send(), 'busy');
  assert.equal(h.state.sendTerminalCompose('duplicate'), false);
  t.mock.timers.tick(149);
  assert.deepEqual(h.ws.sent, [paste('hello\rworld')]);
  t.mock.timers.tick(1);
  assert.equal(await reply, 'sent');
  assert.deepEqual(h.ws.sent, [paste('hello\rworld'), enter]);
  assert.equal(h.state.terminalGuardedComposePending, false);
});

for (const [cause, separator, bracketedPasteMode, ignoreBracketedPasteMode] of [
  ['mode off with LF', '\n', false, false],
  ['mode off with CR', '\r', false, false],
  ['mode overridden with CRLF', '\r\n', true, true],
  ['mode off with Unicode line separator', '\u2028', false, false],
]) {
  test(`guarded compose rejects unbracketed multiline drafts without sending input: ${cause}`, async t => {
    const h = terminal(t);
    h.term.modes.bracketedPasteMode = bracketedPasteMode;
    h.term.options.ignoreBracketedPasteMode = ignoreBracketedPasteMode;
    const reply = h.send(`hello${separator}world`);
    assert.deepEqual(h.ws.sent, []);
    h.finish();
    assert.equal(await reply, 'multiline-unavailable');
    assert.deepEqual(h.ws.sent, []);
    assert.equal(h.state.terminalGuardedComposePending, false);
  });
}

test('guarded compose can send a single line with bracketed paste off', async t => {
  const h = terminal(t);
  h.term.modes.bracketedPasteMode = false;
  const reply = h.send('an\x0b\x0c\x0f\x85swer');
  assert.deepEqual(h.ws.sent, [input('answer')]);
  h.finish();
  assert.equal(await reply, 'sent');
  assert.deepEqual(h.ws.sent, [input('answer'), enter]);
});

test('guarded compose returns busy while ordinary Enter is pending', async t => {
  const h = terminal(t);
  assert.equal(h.state.sendTerminalCompose('ordinary'), true);
  assert.equal(await h.send(), 'busy');
  h.finish();
  assert.deepEqual(h.ws.sent, [paste('ordinary'), enter]);
  const reply = h.send();
  h.finish();
  assert.equal(await reply, 'sent');
  assert.deepEqual(h.ws.sent, [paste('ordinary'), enter, paste('answer'), enter]);
});

for (const [cause, invalidate] of [
  ['stale question', h => { h.state.selectedTicket.waiting_question = 'Which project?'; }],
  ['stale subject', h => { h.state.selectedTicket = { ...h.state.selectedTicket, id: 'other' }; }],
  ['input owner changed', h => { h.state.mobileTerminalInputTarget = 'terminal'; }],
  ['socket not open', h => { h.ws.readyState = 0; }],
  ['read-only', h => { h.state.terminalRW = false; }],
  ['paste callback missing', h => { h.term.paste = () => {}; }],
  ['paste write failed', h => { h.ws.failWrite = true; }],
]) {
  test(`guarded compose never schedules Enter without a confirmed paste: ${cause}`, async t => {
    const h = terminal(t);
    invalidate(h);
    assert.equal(await h.send(), 'blocked');
    h.finish();
    assert.deepEqual(h.ws.sent, []);
    assert.equal(h.state.terminalGuardedComposePending, false);
  });
}

for (const [cause, invalidate] of [
  ['question changed', h => { h.state.selectedTicket.waiting_question = 'Which project?'; }],
  ['navigation superseded', h => { h.state._navigationSeq++; }],
  ['detail reopened', h => { h.state._ticketDetailSeq++; }],
  ['subject changed', h => { h.state.selectedTicket = { ...h.state.selectedTicket, id: 'other' }; }],
  ['same ID on a different machine', h => { h.state.selectedTicket = { ...h.state.selectedTicket, ...studio }; }],
  ['input owner changed', h => { h.state.mobileTerminalInputTarget = 'terminal'; }],
  ['socket replaced', h => { h.state._connectWs(h.state._terminalSeq); termState.ws.open(); }],
  ['socket disconnected', h => h.ws.onclose()],
  ['Enter callback missing', h => { h.term.input = () => {}; }],
  ['Enter write failed', h => { h.ws.failWrite = true; }],
]) {
  test(`guarded compose reports a partial send without replay: ${cause}`, async t => {
    const h = terminal(t);
    const reply = h.send();
    assert.deepEqual(h.ws.sent, [paste('answer')]);
    invalidate(h);
    h.finish();
    assert.equal(await reply, 'partial');
    assert.deepEqual(h.ws.sent, [paste('answer')]);
    if (termState.ws && termState.ws !== h.ws) assert.deepEqual(termState.ws.sent, []);
    assert.equal(h.state.terminalGuardedComposePending, false);
  });
}

test('guarded compose checks the question again at the actual write', async t => {
  const h = terminal(t);
  const emitPaste = h.term.paste.bind(h.term);
  h.term.paste = text => {
    h.state.selectedTicket.waiting_question = 'Which project?';
    emitPaste(text);
  };
  assert.equal(await h.send(), 'blocked');
  assert.deepEqual(h.ws.sent, []);
});
