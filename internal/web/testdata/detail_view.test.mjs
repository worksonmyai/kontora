import assert from 'node:assert/strict';
import test from 'node:test';
import { kontoraDetailView } from '../ui/detail_view.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraBoard } from '../ui/board.js';
import { kontoraDetail } from '../ui/detail.js';
import { kontoraMobile } from '../ui/mobile.js';
import { kontoraActivity } from '../ui/activity.js';
import { kontoraTickets } from '../ui/tickets.js';
import '../ui/index.js';

function app() {
  const scroller = { scrollTop: 85, getClientRects: () => [1] };
  const backgrounds = [{ inert: false }];
  globalThis.document = { activeElement: null,
    querySelector: () => ({ querySelectorAll: () => [scroller], querySelector: () => null, contains: () => false }),
    querySelectorAll: () => backgrounds };
  globalThis.getComputedStyle = () => ({ visibility: 'visible' });
  globalThis.requestAnimationFrame = fn => fn();
  globalThis.Alpine = { watch: () => () => {} };
  const calls = [];
  const state = Object.assign(kontoraSources(), kontoraDetailView(), {
    selectedTicket: { id: 'kon-test', status: 'paused', history: [
      { stage: 'code', run: 0 }, { stage: 'code', run: 0 },
    ] },
    isMobile: true, currentView: 'board', detailLoading: false, editing: false, ticketDocumentReady: () => true,
    detailTab: 'notes', activeTab: 'notes', activityStage: 'code', activityRun: 1,
    _activityExplicit: true, logFollow: false, logViewStage: 'code',
    $nextTick: fn => { fn?.(); return Promise.resolve(); },
    mobileHasRun: t => !!t.history?.length, executionActive: t => t?.status === 'in_progress',
    hasLiveTerminal: kontoraTickets().hasLiveTerminal,
    runningRun: () => null, editorCanEdit: () => false,
    mobileSwitchTab(mode) { this.detailTab = mode; calls.push(['mobile', mode]); },
    switchTab(mode) { this.activeTab = mode; calls.push(['desktop', mode]); },
    openActivity(stage, run) { this.activeTab = 'activity'; calls.push(['run', stage, run]); },
    fetchStageLogs(id, stage) { calls.push(['logs', id, stage]); },
    _mobileFocusAvailable: () => false,
  });
  return { state, calls, scroller, backgrounds };
}

for (const [mode, mobile, expected] of [
  ['notes', true, ['mobile', 'notes']],
  ['diff', true, ['mobile', 'diff']],
  ['notes', false, ['desktop', 'notes']],
  ['diff', false, ['desktop', 'diff']],
  ['activity', false, ['run', 'code', 1]],
  ['logs', false, ['run', 'code', 1]],
  ['terminal', true, ['mobile', 'activity']],
]) test(`local detail restoration: ${mode}, ${mobile ? 'phone' : 'desktop'}`, async () => {
  const { state, calls, scroller } = app();
  state.detailTab = mode;
  state.rememberDetailView();
  state.isMobile = mobile;
  state.detailTab = 'ticket';
  state.activeTab = 'ticket';
  scroller.scrollTop = 0;
  assert.equal(await state.restoreDetailView(), true);
  assert.deepEqual(calls, [expected]);
  if (mode !== 'terminal' && mode !== 'logs') assert.equal(scroller.scrollTop, 85);
  assert.equal(state.activityRun, 1);
});

for (const [label, wasLive, explicit, expected] of [
  ['automatic Activity from a stopped run', false, false, 'terminal'],
  ['Activity chosen while live', true, false, 'activity'],
  ['a selected past run', false, true, 'activity'],
]) test(`reopening a live ticket after ${label} restores ${expected}`, async () => {
  const { state, calls } = app();
  if (wasLive) state.selectedTicket.status = 'in_progress';
  state.detailTab = 'activity';
  state._activityExplicit = explicit;
  state.rememberDetailView();
  state.selectedTicket.status = 'in_progress';
  state.detailTab = 'ticket';
  state.activityStage = null;
  state._activityExplicit = false;
  assert.equal(await state.restoreDetailView(), true);
  assert.deepEqual(calls, [['mobile', expected]]);
  if (explicit) assert.equal(state.activityStage, 'code');
});

test('named detail scrollers restore by role when another region appears', () => {
  const { state, scroller } = app();
  scroller.dataset = { detailScroll: 'activity' };
  const added = { dataset: { detailScroll: 'question' }, scrollTop: 30 };
  state.detailTab = 'activity';
  state.detailViewScrollers = () => [scroller];
  state.rememberDetailView();
  state.detailViewScrollers = () => [added, scroller];
  scroller.scrollTop = 0;
  state.restoreDetailScroll();
  assert.equal(added.scrollTop, 0);
  assert.equal(scroller.scrollTop, 85);
});

for (const source of ['secondary', 'other']) test(`local restoration does not substitute ${source} namesakes`, async () => {
  const { state } = app();
  state.rememberDetailView();
  state.selectedTicket = { ...state.selectedTicket, source };
  assert.equal(await state.restoreDetailView(), false);
});

for (const [kind, expected] of [['first', true], ['saved', false], ['unchanged', false], ['new notes', true], ['hidden', false]]) {
  test(`Notes follow preserves local restoration: ${kind}`, () => {
    const { state, scroller } = app();
    if (kind === 'saved') state.rememberDetailView();
    if (['unchanged', 'new notes'].includes(kind)) state.detailNotesShouldFollow(scroller);
    if (kind === 'new notes') state.selectedTicket.notes = [{ id: 'new', text: 'New note' }];
    if (kind === 'hidden') state.detailTab = 'ticket';
    assert.equal(state.detailNotesShouldFollow(scroller), expected);
  });
}

test('covered board siblings become inert, not the detail ancestor', () => {
  const { state, backgrounds } = app();
  state.syncDetailCoverage();
  assert.equal(backgrounds[0].inert, true);
  state.selectedTicket = null;
  state.syncDetailCoverage();
  assert.equal(backgrounds[0].inert, false);
});

// Keep the real tab handlers and loaders: restoration must wait for their reads,
// not only for the first frame after a pane opens.
function integratedApp() {
  const fixture = app();
  const { state, scroller } = fixture;
  const ticks = [], frames = [], watches = new Set(), reads = [];
  for (const mixin of [kontoraBoard(), kontoraDetail(), kontoraMobile(), kontoraActivity()]) {
    Object.defineProperties(state, Object.getOwnPropertyDescriptors(mixin));
  }
  Object.assign(state, {
    selectedTicket: { id: 'kon-test', status: 'paused', stage: 'code', body: 'Description', history: [
      { stage: 'plan' }, { stage: 'code' }, { stage: 'code' },
    ] },
    activityStage: 'code', activityRun: 1, _activityExplicit: true,
    activity: { tape: { events: [] } }, ticketChanges: { files: [] }, logViewContent: 'saved logs',
    logViewStage: 'plan', logFollow: false, _activityLoadSeq: 0, _activityPoll: null,
    _ticketDetailSeq: 1, _appDestroyed: false, terminalOpen: false,
    $nextTick(fn) { if (fn) ticks.push(fn); return Promise.resolve(); },
    _invalidateRawLog() {}, _armActivityPoll() {},
    activityTarget: () => ({ stage: 'code', run: 1 }),
    importedRun: () => false, tapeEvents: () => [],
    outputSubject() { return this.isSecondary(this.selectedTicket) ? null : this.selectedTicket; },
    outputTab() { return this.isMobile ? this.detailTab === 'terminal' ? 'session' : this.detailTab : this.activeTab; },
    terminalWanted: () => false, closeTerminal() {}, _destroyTerminal() {},
    mobileBreakpointChanged() {}, closeAgentPicker() {}, _mountBoard() {},
    mobileFinishDescriptionEdit() {},
    startEditing() {},
  });
  globalThis.Alpine.watch = (value, callback) => {
    const watch = { value, callback, previous: JSON.stringify(value()) };
    watches.add(watch);
    return () => watches.delete(watch);
  };
  globalThis.requestAnimationFrame = fn => { frames.push(fn); };
  globalThis.fetch = url => new Promise(resolve => reads.push({ url, resolve }));
  let top = 85;
  Object.defineProperty(scroller, 'scrollTop', {
    get: () => top,
    set(value) {
      const mode = state.detailMode();
      const rendered = mode === 'activity' ? state.activity && !state.activityLoading
        : mode === 'diff' ? state.ticketChanges && !state.ticketChangesLoading
        : mode === 'logs' ? state.logViewContent !== null && !state.logViewLoading
        : mode === 'notes' ? state.notesMounted() : true;
      top = rendered ? value : 0;
    },
  });
  return { ...fixture, reads, watches,
    async flush() {
      for (let i = 0; i < 4; i++) {
        await new Promise(resolve => setImmediate(resolve));
        for (const watch of [...watches]) {
          const next = JSON.stringify(watch.value());
          if (next !== watch.previous) { watch.previous = next; watch.callback(); }
        }
        ticks.splice(0).forEach(fn => fn());
        frames.splice(0).forEach(fn => fn());
      }
    },
    completeReads() {
      reads.forEach(read => read.resolve({ ok: true, status: 200,
        headers: { get: () => null },
        json: async () => read.url.includes('/activity') ? { tape: { events: [] } }
          : read.url.includes('/changes') ? { files: [] } : { content: 'restored logs' },
      }));
    },
  };
}

for (const [label, mobile, kind, saved, expected, explicit] of [
  ['fresh phone ticket', true, 'task', null, 'ticket'],
  ['phone ticket with saved Notes', true, 'task', 'notes', 'notes'],
  ['phone ticket with saved Terminal', true, 'task', 'terminal', 'terminal'],
  ['phone ticket with Notes chosen during hydration', true, 'task', 'terminal', 'notes', 'notes'],
  ['desktop ticket', false, 'task', null, 'terminal'],
  ['phone supervisor', true, 'epic', null, 'terminal'],
]) test(`running ${label} opens ${expected} without an early Terminal attachment`, async () => {
  const { state } = integratedApp();
  const ticket = { id: 'kon-running', kind, status: 'in_progress', body: 'Description' };
  let hydrate, terminals = 0;
  Object.assign(state, {
    isMobile: mobile, _navigationSeq: 0, _editorSaves: {}, tickets: [],
    closeAgentPicker() {}, flushEditSave() {}, noteResetDrafts() {}, _pushRecentTicket() {},
    fetchTicketCost() {}, fetchChain() {}, _touchTicket() {}, writeHash() {},
    mobileAcceptDetail() {}, syncDetailCoverage() {},
    canCompareChanges: () => false, epicIsAgent: () => kind === 'epic',
    openTerminal() { terminals++; },
    ticketRead: run => run(new AbortController().signal),
    readTicketJSON: () => new Promise(resolve => { hydrate = resolve; }),
  });
  if (saved) {
    state.selectedTicket = ticket;
    state.detailTab = saved;
    state.rememberDetailView();
  }
  state.selectedTicket = null;
  state.detailTab = 'terminal'; // The pane that was showing on a previous subject.
  const selection = state.selectTicket(ticket);
  if (mobile && kind !== 'epic') assert.equal(state.detailTab, 'ticket');
  if (explicit) state.mobileSwitchTab(explicit);
  assert.equal(terminals, 0);
  hydrate(ticket);
  await selection;
  assert.equal(state.detailTab, expected);
  assert.equal(terminals, expected === 'terminal' ? 1 : 0);
});

for (const isMobile of [false, true]) test(`live session hands off to action Activity (${isMobile ? 'phone' : 'desktop'})`, () => {
  const { state } = integratedApp();
  const previous = { id: 'kon-test', status: 'in_progress', stage: 'code' };
  const reads = [];
  Object.assign(state, {
    isMobile, activeTab: 'session', detailTab: 'terminal', terminalOpen: true, terminalRW: true,
    selectedTicket: { ...previous, stage: 'publish', history: [{ stage: 'publish' }],
      graph_definition: { nodes: [{ id: 'publish', type: 'action' }] } },
    activityTarget: kontoraActivity().activityTarget,
    closeTerminal() { this.terminalOpen = false; },
    openTerminal() { assert.fail('an action cannot open a terminal'); },
    fetchActivity(stage, run) { reads.push([stage, run]); },
  });
  state.reconcileOutput(previous);
  assert.equal(state.outputTab(), 'activity');
  assert.equal(state.terminalOpen, false);
  assert.equal(state.terminalRW, false);
  assert.deepEqual(reads, [['publish', 1]]);
});

for (const route of ['reopen', 'resize']) {
  for (const mode of ['activity', 'diff', 'logs', 'terminal', 'notes', 'ticket']) {
    test(`secondary phone ${mode} uses a supported desktop pane on ${route}`, async () => {
      const fixture = integratedApp();
      const { state, reads } = fixture;
      state.selectedTicket.source = 'secondary';
      state.detailTab = mode;
      if (route === 'reopen') state.rememberDetailView();
      state.isMobile = false;
      if (route === 'reopen') {
        state.activeTab = 'ticket';
        state.detailTab = 'ticket';
        await state.restoreDetailView();
      } else state._onBreakpointChange();
      await fixture.flush();
      assert.equal(state.activeTab, mode === 'notes' ? 'notes' : 'ticket');
      assert.deepEqual(reads, [], 'secondary tickets must not read primary evidence endpoints');
    });
  }
}

for (const [explicit, savedStage] of [[true, 'code'], [false, 'code'], [false, null], [true, 'removed']]) {
  test(`phone Stage logs restored on desktop loads Activity (explicit=${explicit}, saved stage=${savedStage})`, async () => {
    const fixture = integratedApp();
    const { state, reads } = fixture;
    state.detailTab = 'logs';
    state._activityExplicit = explicit;
    state.activityStage = savedStage;
    state.rememberDetailView();
    state.isMobile = false;
    state.activity = null;
    state.activityStage = null;
    state.activeTab = 'ticket';
    await state.restoreDetailView();
    await fixture.flush();
    assert.equal(state.activeTab, 'activity');
    assert.deepEqual(reads.map(read => read.url), ['/api/tickets/kon-test/activity?stage=code&run=1&log_tail_bytes=262144&results=defer&limit=200']);
    fixture.completeReads();
    await fixture.flush();
  });
}

for (const mobile of [true, false]) {
  for (const mode of ['notes', 'activity', 'diff']) {
    test(`tab switches preserve each panel's scroll on ${mobile ? 'phone' : 'desktop'}: ${mode}`, async () => {
      const fixture = integratedApp();
      const { state, scroller } = fixture;
      state.isMobile = mobile;
      state.detailTab = state.activeTab = mode;
      const switchTab = tab => mobile ? state.mobileSwitchTab(tab) : state.switchTab(tab);
      switchTab('ticket');
      await fixture.flush();
      scroller.scrollTop = 23;
      switchTab(mode);
      fixture.completeReads();
      await fixture.flush();
      assert.equal(scroller.scrollTop, 85, 'returning restores the outgoing panel');
      switchTab('ticket');
      await fixture.flush();
      assert.equal(scroller.scrollTop, 23, 'panels keep independent offsets');
      state.rememberDetailView();
      scroller.scrollTop = 0;
      await state.restoreDetailView();
      await fixture.flush();
      assert.equal(scroller.scrollTop, 23);
      switchTab(mode);
      fixture.completeReads();
      await fixture.flush();
      assert.equal(scroller.scrollTop, 85, 'reopening retains the inactive panel');
    });
  }
  for (const mode of ['activity', 'diff']) {
    test(`delayed ${mode} restores scroll after rendering on ${mobile ? 'phone' : 'desktop'}`, async () => {
      const fixture = integratedApp();
      const { state, scroller, reads, watches } = fixture;
      state.isMobile = mobile;
      state.detailTab = state.activeTab = mode;
      state.rememberDetailView();
      state.activity = state.ticketChanges = null;
      scroller.scrollTop = 0;
      state.detailTab = state.activeTab = 'ticket';
      await state.restoreDetailView();
      await fixture.flush();
      assert.equal(reads.length, 1);
      assert.equal(scroller.scrollTop, 0, 'loading placeholders clamp the saved offset');
      fixture.completeReads();
      await fixture.flush();
      assert.equal(scroller.scrollTop, 85);
      assert.equal(watches.size, 0, 'restoration must release its watches');
    });
  }
}

for (const change of ['ticket', 'source', 'mode', 'width', 'reopen', 'destroy']) {
  test(`delayed scroll restoration cancels after ${change} changes`, async () => {
    const fixture = integratedApp();
    const { state, scroller, watches } = fixture;
    state.detailTab = 'diff';
    state.rememberDetailView();
    state.ticketChanges = null;
    scroller.scrollTop = 0;
    state.detailTab = 'ticket';
    await state.restoreDetailView();
    await fixture.flush();
    if (change === 'ticket') state.selectedTicket = { ...state.selectedTicket, id: 'other' };
    if (change === 'source') state.selectedTicket = { ...state.selectedTicket, source: 'secondary' };
    if (change === 'mode') state.detailTab = 'notes';
    if (change === 'width') state.isMobile = false;
    if (change === 'reopen') ++state._ticketDetailSeq;
    if (change === 'destroy') state._appDestroyed = true;
    await fixture.flush();
    fixture.completeReads();
    await fixture.flush();
    assert.equal(scroller.scrollTop, 0);
    assert.equal(watches.size, 0);
  });
}

for (const mobile of [true, false]) {
  const layout = mobile ? 'phone' : 'desktop';
  const select = (state, tab) => mobile ? state.mobileSwitchTab(tab) : state.switchTab(tab);
  test(`Notes mounts on first access and stays for the ${layout} detail opening`, async () => {
    const fixture = integratedApp();
    const { state } = fixture;
    state.isMobile = mobile;
    state.detailTab = state.activeTab = 'ticket';
    assert.equal(state.notesMounted(), false, 'the Ticket tab does not mount the conversation');
    select(state, 'notes');
    assert.equal(state.notesMounted(), true);
    select(state, 'ticket');
    await fixture.flush();
    assert.equal(state.notesMounted(), true, 'leaving Notes keeps its drafts and scroll');
    ++state._ticketDetailSeq;
    assert.equal(state.notesMounted(), false, 'another ticket starts unmounted');
    select(state, 'diff');
    assert.equal(state.notesMounted(), false);
  });

  test(`a saved ${layout} Notes selection mounts before its scroll is restored`, async () => {
    const fixture = integratedApp();
    const { state, scroller } = fixture;
    state.isMobile = mobile;
    select(state, 'notes');
    await fixture.flush();
    state.rememberDetailView();
    ++state._ticketDetailSeq;
    state.selectedTicket = { ...state.selectedTicket, id: 'kon-other' };
    state.detailTab = state.activeTab = 'ticket';
    state.selectedTicket = { ...state.selectedTicket, id: 'kon-test' };
    ++state._ticketDetailSeq;
    scroller.scrollTop = 0;
    assert.equal(state.notesMounted(), false);
    assert.equal(await state.restoreDetailView(), true);
    assert.equal(state.notesMounted(), true);
    await fixture.flush();
    assert.equal(state.detailMode(), 'notes');
    assert.equal(scroller.scrollTop, 85);
  });

  test(`resizing from ${layout} keeps the Notes state of the opening`, async () => {
    for (const visited of [true, false]) {
      const fixture = integratedApp();
      const { state } = fixture;
      state.isMobile = mobile;
      state.detailTab = state.activeTab = 'ticket';
      if (visited) { select(state, 'notes'); select(state, 'ticket'); }
      state.isMobile = !mobile;
      state._onBreakpointChange();
      await fixture.flush();
      assert.equal(state.notesMounted(), visited);
      assert.equal(state.detailMode(), 'ticket');
      if (mobile) state.switchTab('notes');
      else state.mobileSwitchTab('notes');
      assert.equal(state.notesMounted(), true);
      assert.equal(state.detailMode(), 'notes');
    }
  });
}

const overview = { id: 'archived', title: 'Review', status: 'human_review', summary: 'Ready to review',
  history: [{ stage: 'code' }], document_deferred: true, note_count: 1 };
const compact = { id: overview.id, edit_revision: 'compact:v1', description: '\n# Description\r\n', description_tail: '## Notes\r\n\r\nText\r\n',
  notes: [{ id: 'a', text: 'Text' }, { id: 'b', parent_id: 'a', text: 'Reply' }] };
const turn = () => new Promise(resolve => setImmediate(resolve));

function documentApp({ evidence = false, cost = false } = {}) {
  app();
  globalThis.window = { innerWidth: 1200 };
  globalThis.localStorage = { getItem: () => null };
  globalThis.document.documentElement = { dataset: {} };
  const state = Object.assign(globalThis.kontora(), {
    currentView: 'board', configCache: {}, selectedTicket: { ...overview }, activeTab: 'summary',
    $nextTick(cb) { cb?.(); return Promise.resolve(); },
    writeHash() {}, syncDetailCoverage() {}, _pushRecentTicket() {}, closeTerminal() {}, _destroyTerminal() {},
    scheduleBoardFlush() {},
    mobileBreakpointChanged() {}, _mountBoard() {}, closeAgentPicker() {},
  });
  if (!cost) state.fetchTicketCost = () => {};
  if (!evidence) state.fetchChain = state.fetchChanges = () => {};
  const reads = [];
  globalThis.fetch = (url, { signal, priority, method, body } = {}) => new Promise((resolve, reject) => {
    reads.push({ url, signal, priority, method, body, reject, reply: (data, status = 200) => resolve({ ok: status === 200, status, headers: new Headers(), json: async () => structuredClone(data) }) });
  });
  return { state, reads };
}

const review = { id: 'kon-review', edit_revision: 'review:v1', status: 'human_review', summary: 'Ready', history: [{ stage: 'code' }],
  path: '/repo', branch: 'feature', base_branch: 'main', body: 'Review' };
const reviewURL = '/api/tickets/' + review.id;

function reviewApp({ mobile = false, saved, cost = false } = {}) {
  const { state, reads } = documentApp({ evidence: true, cost });
  Object.assign(state, { selectedTicket: null, isMobile: mobile, mobileAcceptDetail() {} });
  if (saved) {
    state.selectedTicket = { ...review };
    state.activeTab = state.detailTab = saved;
    state.closeDetail(false);
  }
  const requests = suffix => reads.filter(read => read.url === reviewURL + suffix);
  return { state, reads, requests };
}

function routeApp(mobile = false) {
  const fixture = reviewApp({ mobile, cost: true });
  const { state } = fixture;
  Object.assign(state, { boardScoped: true, loading: false, mobileCaptureList() {}, mobileRestoreList() {} });
  return { ...fixture, open: (source = 'primary') => state.navigateDestination({ view: 'board', ticketId: review.id, source }) };
}

const openingChanges = '/changes?view=opening';
const relatedURLs = ['/cost', '/chain', openingChanges].map(suffix => reviewURL + suffix);

for (const mobile of [false, true]) test(`off-page ${mobile ? 'phone' : 'desktop'} detail starts all related reads together`, async () => {
  const { state, reads, requests, open } = routeApp(mobile);
  const opening = open();
  assert.deepEqual(reads.map(read => read.url), [reviewURL + (mobile ? '?view=compact' : '?view=overview'), ...relatedURLs]);
  const finish = () => {
    requests('/cost')[0].reply({ id: review.id, cost_usd: '1' });
    requests('/chain')[0].reply({ id: review.id, verdict: 'ready' });
  };
  if (!mobile) finish();
  await turn();
  assert.equal(state.selectedTicket, null);
  assert.equal(state.ticketCost, null);
  assert.equal(state.chain, null);
  reads[0].reply(review);
  assert.equal(await opening, true);
  assert.equal(state.selectedTicket.body, review.body);
  assert.equal(state.ticketChangesLoading, true);
  assert.equal(reads.length, 4);
  if (mobile) finish();
  await turn();
  assert.equal(state.ticketCost.cost_usd, '1');
  assert.equal(state.chain.verdict, 'ready');
  state.applyTicketUpdate({ ...review, base_branch: 'release' });
  requests(openingChanges)[0].reply({}, 401);
  requests('/changes')[0].reply({ files: [{ path: 'current' }] });
  await turn();
  assert.equal(state.needsAuth, false);
  assert.equal(state.ticketChanges.files[0].path, 'current');
});

for (const [label, refs] of [
  ['matching refs', {}], ['different ticket', { id: 'other' }], ['different source', { source: 'other' }],
  ['different repository', { path: '/other' }], ['different branch', { branch: 'old' }],
  ['different base', { base_branch: '' }],
]) test(`an early comparison waits for the exact ticket: ${label}`, async () => {
  const { state, reads, requests, open } = routeApp();
  const opening = open();
  requests(openingChanges)[0].reply({ id: review.id, branch: review.branch, path: review.path,
    base_branch: review.base_branch, ...refs, files: [{ path: 'file.txt' }] });
  await turn();
  assert.equal(state.ticketChanges, null);
  reads[0].reply(review);
  await opening;
  await turn();
  assert.equal(state.selectedTicket.body, review.body);
  assert.equal(state.ticketChangesLoading, false);
  if (label === 'matching refs') {
    assert.equal(state.ticketChanges.files[0].path, 'file.txt');
    assert.equal(state.ticketChangesError, null);
  } else {
    assert.equal(state.ticketChanges, null);
    assert.match(state.ticketChangesError, /ticket changed/);
  }
  assert.equal(reads.length, 4);
});

for (const write of ['edit', 'note']) test(`off-page reads wait for a pending ${write}`, async () => {
  const { state, reads, open } = routeApp();
  state.selectedTicket = { ...review, status: 'open' };
  let saving;
  if (write === 'edit') {
    await state.startEditing();
    state.editForm.branch = 'updated';
    saving = state.saveEdit();
  } else {
    state.noteDraft = 'Pending note';
    saving = state.submitNote();
  }
  state.closeDetail(false);
  const opening = open();
  await turn();
  assert.equal(reads.length, 1);
  if (write === 'edit') {
    assert.equal(reads[0].method, 'PUT');
    assert.equal(reads[0].url, reviewURL + '/edit');
    assert.deepEqual(JSON.parse(reads[0].body), { expected_edit_revision: review.edit_revision, branch: 'updated' });
  }
  reads[0].reply({ error: 'Write failed' }, 503);
  await saving;
  await turn();
  assert.deepEqual(reads.slice(1).map(read => read.url), [reviewURL + '?view=compact', ...relatedURLs]);
  reads[1].reply({ ...review, branch: '' });
  await opening;
  assert.equal(reads.length, 5);
  assert.equal(state.ticketChangesOwner, null, 'the current ticket has no branch to compare');
});

test('an event during the off-page lookup replaces all four reads before selection', async () => {
  const { state, reads, open } = routeApp();
  const opening = open();
  state.applyTicketUpdate({ ...review, branch: '' });
  reads[1].reply({ id: review.id, cost_usd: 'old' });
  reads[2].reply({}, 401);
  reads[0].reply(review);
  await turn();
  assert.equal(state.selectedTicket, null);
  assert.ok(reads.slice(1, 4).every(r => r.signal.aborted));
  assert.equal(reads.length, 8);
  reads[4].reply({ ...review, branch: '' });
  reads[5].reply({ id: review.id, cost_usd: 'new' });
  reads[6].reply({ id: review.id, verdict: 'blocked' });
  await opening;
  assert.equal(state.needsAuth, false);
  assert.equal(state.ticketCost.cost_usd, 'new');
  assert.equal(state.chain.verdict, 'blocked');
  assert.equal(reads.length, 8);
});

for (const outcome of ['secondary', 'archive', 'missing', 'wrong source', 'auth']) test(`discard off-page board evidence on ${outcome}`, async () => {
  const { state, reads, open } = routeApp();
  const opening = open();
  if (outcome === 'secondary') {
    const switched = open('other');
    assert.equal(reads[4].url, '/api/sources/other/tickets/kon-review');
    reads[4].reply({ ...review, source: 'other' });
    await switched;
    assert.equal(state.selectedTicket.source, 'other');
    assert.equal(reads.length, 5);
  } else if (outcome === 'archive') {
    state.gotoView = view => { state.currentView = view; };
    state.archiveOpenRow = row => { assert.equal(row.status, 'archived'); };
    reads[0].reply({ ...review, status: 'archived' });
  } else if (outcome === 'wrong source') reads[0].reply({ ...review, source: 'other' });
  else reads[0].reply({}, outcome === 'auth' ? 401 : 404);
  await opening;
  assert.ok(reads.slice(1, 4).every(r => r.signal.aborted));
  reads[3].reply({}, 401);
  reads[1].reply({ id: review.id, cost_usd: 'old' });
  reads[2].reply({}, 401);
  await turn();
  assert.equal(state.needsAuth, outcome === 'auth');
  assert.equal(state.ticketCost, null);
  assert.equal(state.chainError, null);
  assert.equal(state.chain, null);
  assert.equal(state.ticketChanges, null);
});

test('reopening an off-page ticket cancels outstanding reads from the accepted first lookup', async () => {
  const { state, reads, open } = routeApp();
  const first = open();
  reads[0].reply(review);
  await first;
  state.closeDetail(false);
  assert.ok(reads.slice(1, 4).every(r => r.signal.aborted));
  const second = open();
  reads[4].reply(review);
  await second;
  reads[3].reply({}, 401);
  reads[1].reply({ id: review.id, cost_usd: 'old' });
  reads[2].reply({}, 401);
  await turn();
  assert.equal(state.needsAuth, false);
  assert.equal(state.ticketCost, null);
  assert.equal(state.chain, null);
  assert.equal(state.ticketChangesLoading, true);
  assert.equal(reads.length, 8);
});

for (const [status, suffix] of [
  [401, '/cost'], [401, '/chain'], [503, '/chain'], ['offline', '/chain'],
  [401, openingChanges], [503, openingChanges], ['offline', openingChanges],
]) test(`off-page ${suffix} handles ${status} only after selection`, async () => {
  const { state, reads, requests, open } = routeApp();
  const opening = open();
  const read = requests(suffix)[0];
  if (status === 'offline') read.reject(new Error('Offline'));
  else read.reply({}, status);
  await turn();
  assert.equal(state.needsAuth, false);
  assert.equal(state.chainError, null);
  reads[0].reply(review);
  await opening;
  assert.equal(state.needsAuth, status === 401);
  assert.equal(state.ticketCost, null);
  if (status !== 401 && suffix === openingChanges) assert.equal(state.ticketChangesError, 'Failed to load changes');
  else assert.equal(state.chainError, status === 401 ? null : 'Failed to load the chain');
  assert.equal(reads.length, 4);
});

for (const [saved, mobile, result] of [
  [undefined, false, 'pending'], ['diff', false, 'ready'], ['summary', false, 'failed'], ['diff', true, 'pending'],
]) test(`opening ${saved || 'default'} on ${mobile ? 'phone' : 'desktop'} shares the ${result} comparison`, async () => {
  const { state, reads, requests } = reviewApp({ saved, mobile });
  const opening = state.selectTicket(state.boardEntry(review));
  assert.equal(reads[0].url, reviewURL + '?view=' + (mobile ? 'compact' : 'overview'));
  assert.equal(reads[0].priority, 'high');
  assert.equal(requests('/chain').length, 1);
  assert.equal(requests('/changes').length, 1);
  assert.equal(state.detailLoading, true);
  assert.equal(state.ticketChangesLoading, true);
  const changes = requests('/changes')[0];
  if (result === 'failed') changes.reply({ error: 'Git failed' }, 503);
  if (result === 'ready') changes.reply({ files: [{ path: 'early' }] });
  await turn();
  assert.equal(state.detailLoading, true);
  reads[0].reply(review);
  await opening;
  assert.equal(state.detailMode(), saved || 'summary');
  assert.equal(state.detailLoading, false);
  assert.equal(state.ticketChangesLoading, result === 'pending');
  assert.equal(state.ticketChangesError, result === 'failed' ? 'Git failed' : null);
  assert.equal(requests('/changes').length, 1);
  assert.equal(requests('/chain').length, 1);
  requests('/chain')[0].reply({ id: review.id, verdict: 'ready' });
  if (result === 'pending') changes.reply({ files: [{ path: 'early' }] });
  await turn();
  assert.equal(state.chain.verdict, 'ready');
  if (result !== 'failed') assert.equal(state.ticketChanges.files[0].path, 'early');
  const select = tab => mobile ? state.mobileSwitchTab(tab) : state.switchTab(tab);
  select('notes');
  select(saved || 'summary');
  assert.equal(requests('/changes').length, 2, 'a later tab visit refreshes the comparison');
  requests('/changes')[1].reply({ files: [{ path: 'fresh' }] });
  await turn();
  assert.equal(state.ticketChanges.files[0].path, 'fresh');
});

for (const [label, card, full, before, after] of [
  ['missing path', { path: '' }, { path: '' }, 0, 0],
  ['branch only in detail', { branch: '' }, {}, 0, 1],
  ['removed branch', {}, { branch: '' }, 1, 1],
  ['new branch', {}, { branch: 'other' }, 1, 2],
  ['new repository', {}, { path: '/other' }, 1, 2],
  ['new base', {}, { base_branch: 'release' }, 1, 2],
]) test(`restoring Overview compares only the current refs: ${label}`, async () => {
  const { state, reads, requests } = reviewApp({ saved: 'summary' });
  const opening = state.selectTicket({ ...review, ...card });
  assert.equal(requests('/changes').length, before);
  const early = requests('/changes')[0];
  if (label === 'removed branch' || label === 'new base') {
    early.reply({ files: [{ path: 'old' }] });
    await turn();
  }
  reads[0].reply({ ...review, ...full });
  await opening;
  assert.equal(requests('/changes').length, after);
  early?.reply({ error: 'stale' }, 503);
  await turn();
  assert.equal(state.ticketChanges, null);
  assert.equal(state.ticketChangesError, null);
  assert.equal(state.ticketChangesLoading, after > before);
  if (after > before) {
    requests('/changes').at(-1).reply({ files: [{ path: 'current' }] });
    await turn();
    assert.equal(state.ticketChanges.files[0].path, 'current');
  } else assert.equal(state.ticketChangesOwner, null);
});

test('a live ticket queues detail and terminal assets first and attaches without waiting for evidence', async () => {
  const { state, reads } = reviewApp();
  const running = { ...review, status: 'in_progress' };
  const events = [];
  state.preloadTerminal = () => events.push(['preload', reads.length]);
  state.openTerminal = () => events.push(['attach', reads.length]);
  const opening = state.selectTicket(running);
  assert.deepEqual(events, [['preload', 1]]);
  assert.equal(reads[0].url, reviewURL + '?view=overview');
  assert.equal(reads.length, 3);
  reads[0].reply(running);
  await opening;
  assert.deepEqual(events, [['preload', 1], ['attach', 3]]);
  assert.equal(state.ticketChangesLoading, true);
});

test('closing and reopening the same ticket rejects late evidence and errors from the previous opening', async () => {
  const { state, reads, requests } = reviewApp();
  const first = state.selectTicket(review);
  reads[0].reply(review);
  await first;
  state.closeDetail(false);
  const second = state.selectTicket(review);
  requests('/chain')[0].reply({}, 401);
  requests('/changes')[0].reply({ files: [{ path: 'old' }] });
  await turn();
  assert.equal(state.needsAuth, false);
  assert.equal(state.ticketChanges, null);
  assert.equal(state.ticketChangesLoading, true);
  requests('?view=overview')[1].reply(review);
  await second;
  assert.equal(requests('/chain').length, 2);
  assert.equal(requests('/changes').length, 2);
});

test('switching to a secondary namesake cancels the opening reads and never requests primary evidence', async () => {
  const { state, reads } = reviewApp();
  const opening = state.selectTicket(review);
  const other = { ...review, source: 'other', body: 'Secondary' };
  const switched = state.selectTicket(other);
  assert.equal(reads.length, 4);
  assert.equal(reads[3].url, '/api/sources/other/tickets/kon-review');
  for (const read of reads.slice(0, 3)) {
    assert.equal(read.signal.aborted, true);
    read.reply({}, 401);
  }
  reads[3].reply(other);
  await Promise.all([opening, switched]);
  assert.equal(reads.length, 4);
  assert.equal(state.needsAuth, false);
  assert.equal(state.selectedTicket.source, 'other');
  assert.equal(state.chain, null);
  assert.equal(state.ticketChanges, null);
});

test('a full refresh replaces stalled opening reads without replacing a newer chain request', async () => {
  const { state, reads, requests } = reviewApp();
  const opening = state.selectTicket(review);
  const refresh = state.reloadTicketDetail({ fresh: true });
  const chain = state.fetchChain(review.id);
  requests('')[0].reply({ ...review, body: 'Refreshed' });
  await refresh;
  await opening;
  assert.equal(reads[0].signal.aborted, true);
  assert.equal(requests('/chain').length, 2);
  assert.equal(requests('/changes').length, 2);
  requests('/chain')[1].reply({ id: review.id, verdict: 'ready' });
  requests('/changes')[1].reply({ files: [{ path: 'fresh' }] });
  await chain;
  requests('/chain')[0].reply({}, 401);
  requests('/changes')[0].reply({ files: [{ path: 'old' }] });
  await turn();
  assert.equal(state.needsAuth, false);
  assert.equal(state.chain.verdict, 'ready');
  assert.equal(state.ticketChanges.files[0].path, 'fresh');
});

for (const suffix of ['?view=overview', '/chain', '/changes']) test(`a current ${suffix} 401 stops the opening`, async () => {
  const { state, reads, requests } = reviewApp();
  const opening = state.selectTicket(review);
  requests(suffix)[0].reply({}, 401);
  await opening;
  assert.equal(state.needsAuth, true);
  assert.equal(state.detailLoading, false);
  assert.equal(state.ticketDetailRefreshError, null);
  assert.equal(state.ticketChangesLoading, false);
  assert.equal(reads.length, 3);
  for (const read of reads) {
    assert.equal(read.signal.aborted, true);
    read.reply(review);
  }
  await turn();
  assert.equal(state.chain, null);
  assert.equal(state.ticketChanges, null);
});

for (const tab of ['ticket', 'notes', 'run-settings']) test(`${tab} shares one deferred read with the other document panes`, async () => {
  const { state, reads } = documentApp();
  assert.equal(state.noteCount(), 1);
  assert.equal(state.notesMounted(), false);
  assert.equal(state.descriptionMounted(), false);
  assert.equal(state.boardEntry(overview).document_deferred, undefined);
  assert.equal(state.boardEntry(overview).note_count, undefined);
  if (tab === 'run-settings') state.toggleRunSettings();
  else state.switchTab(tab);
  assert.equal(state.ticketDocumentLoading, true);
  state.switchTab('ticket');
  state.switchTab('notes');
  assert.equal(state.notesMounted(), false);
  assert.equal(state.descriptionMounted(), false);
  assert.deepEqual(reads.map(read => read.url), ['/api/ticket/archived?view=compact']);
  reads[0].reply(compact);
  await turn();
  assert.equal(state.selectedTicket.body, compact.description + compact.description_tail);
  assert.equal(state.selectedTicket.summary, overview.summary);
  assert.equal(state.noteCount(), 1);
  assert.equal(state.ticketDocumentLoading, false);
  assert.equal(state.notesMounted(), true);
  assert.equal(state.descriptionMounted(), true);
  state.noteDraft = 'Keep this';
  state.switchTab('ticket');
  state.switchTab('notes');
  assert.equal(state.noteDraft, 'Keep this');
  assert.equal(reads.length, 1);
});

for (const mode of ['summary', 'notes', 'ticket']) test(`reopening ${mode} requests the view it needs`, async () => {
  const { state, reads } = documentApp();
  state.activeTab = mode;
  state.closeDetail(false);
  const opening = state.selectTicket({ id: overview.id });
  const summary = mode === 'summary';
  assert.equal(reads[0].url, '/api/ticket/archived?view=' + (summary ? 'overview' : 'compact'));
  const { document_deferred, note_count, ...fields } = overview;
  reads[0].reply(summary ? overview : { ...fields, ...compact });
  await opening;
  assert.equal(state.activeTab, mode);
  assert.equal(state.notesMounted(), mode === 'notes');
  assert.equal(state.descriptionMounted(), mode === 'ticket');
  assert.equal(reads.length, 1);
});

test('a phone resize of Overview waits for the document before displaying the description', async () => {
  const { state, reads } = documentApp();
  state.isMobile = true;
  state._onBreakpointChange();
  assert.equal(state.detailTab, 'ticket');
  assert.equal(state.ticketDocumentReady(), false);
  assert.equal(reads.length, 1);
  reads[0].reply(compact);
  await turn();
  assert.equal(state.ticketDocumentReady(), true);
  assert.equal(state.selectedTicket.body, compact.description + compact.description_tail);
});

for (const [label, invalid, status] of [
  ['server failure', null, 503], ['another source', { ...compact, source: 'other' }],
  ['incomplete response', { id: overview.id, description: '' }], ['deferred response', overview],
]) test(`document retry after ${label} keeps missing content distinct from an empty document`, async () => {
  const { state, reads } = documentApp();
  state.switchTab('notes');
  reads[0].reply(invalid, status);
  await turn();
  assert.match(state.ticketDocumentError, /description and notes/);
  assert.equal(state.notesMounted(), false);
  assert.equal(state.noteCount(), 1);
  const retry = state.retryTicketDocument();
  reads[1].reply({ id: overview.id, description: '', description_tail: '' });
  await retry;
  assert.equal(state.ticketDocumentError, null);
  assert.equal(state.selectedTicket.body, '');
  assert.equal(state.notesMounted(), true);
  assert.equal(state.noteCount(), 0);
});

for (const change of ['selection', 'source', 'reopen', 'navigation', 'destroy']) test(`a late document cannot cross ${change}`, async () => {
  const { state, reads } = documentApp();
  state.switchTab('ticket');
  if (change === 'selection') state.selectedTicket = { ...overview, id: 'other' };
  if (change === 'source') state.selectedTicket = { ...overview, source: 'other' };
  if (change === 'reopen') ++state._ticketDetailSeq;
  if (change === 'navigation') ++state._navigationSeq;
  if (change === 'destroy') state._appDestroyed = true;
  reads[0].reply(compact);
  await turn();
  assert.equal(state.selectedTicket.body, undefined);
  assert.equal(state.ticketDocumentError, null);
});

test('a deferred document cannot leave stale edit permissions or a stale hash', async () => {
  const { state, reads } = documentApp();
  Object.assign(state.selectedTicket, { can_edit: true, can_control: true, body_hash: 'old' });
  state.switchTab('notes');
  reads[0].reply({ ...compact, body_hash: 'current', can_edit: false, can_control: false });
  await turn();
  assert.equal(state.selectedTicket.body_hash, 'current');
  assert.equal(state.ticketCanEdit(state.selectedTicket), false);
  assert.equal(state.ticketCanControl(state.selectedTicket), false);
});

test('removing the last note updates a deferred badge without reading the document', () => {
  const { state, reads } = documentApp();
  assert.equal(state.noteCount(), 1);
  state.queueTicketUpdate({ id: overview.id, status: 'human_review', summary: 'Ready to review', history: overview.history }, { fromEvent: true });
  assert.equal(state.noteCount(), 0);
  assert.equal(state.ticketDocumentReady(), false);
  assert.equal(reads.length, 0);
});

test('a document tab chosen while Overview loads wins over the default tab', async () => {
  const { state, reads } = documentApp();
  state.selectedTicket = null;
  const opening = state.selectTicket({ id: overview.id });
  state.switchTab('notes');
  assert.equal(state.notesMounted(), false);
  assert.equal(reads.length, 1);
  reads[0].reply(overview);
  await opening;
  assert.equal(state.activeTab, 'notes');
  assert.equal(state.notesMounted(), false);
  reads[1].reply(compact);
  await turn();
  assert.equal(state.notesMounted(), true);
  assert.equal(state.descriptionMounted(), false);
});

test('a full refresh supersedes a pending document without discarding a new draft', async () => {
  const { state, reads } = documentApp();
  state.switchTab('ticket');
  const refresh = state.reloadTicketDetail({ fresh: true });
  assert.equal(reads[1].url, '/api/ticket/archived');
  reads[1].reply({ id: overview.id, status: 'open', body: 'Fresh', edit_revision: 'fresh:v2' });
  await refresh;
  await state.startEditing();
  state.editForm.body = 'New typing';
  reads[0].reply(compact);
  await turn();
  assert.equal(state.selectedTicket.body, 'Fresh');
  assert.equal(state.selectedTicket.edit_revision, 'fresh:v2');
  assert.equal(state.editForm.body, 'New typing');
  assert.equal(reads.length, 2);
});

const studio = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
const studioTicket = { id: 'same', source: studio.id, can_edit: true, can_control: true, status: 'open', kontora: true,
  edit_revision: 'studio:v1', body: 'On Studio', path: '/studio/repo', pipeline: 'studio' };
const studioURL = '/api/servers/server-studio/tickets/same';
const studioConfig = { home_dir: '/studio', projects: [{ path: '~/repo', agent: 'studio-agent' }], custom_statuses: ['parked'],
  default_pipeline: 'studio', agents: ['studio-agent'], pipelines: ['studio'], author: 'studio-author', default_channels: ['studio-channel'],
  pipeline_infos: [{ name: 'studio', inputs: [{ id: 'branch', type: 'git_branch', required: true }] }] };

function studioApp(options) {
  const fixture = documentApp(options);
  Object.assign(fixture.state, { selectedTicket: null, ticketSources: [studio], ticketSourcesLoaded: true,
    configCache: { projects: [{ path: '/studio/repo', agent: 'local' }], custom_statuses: ['local'], default_pipeline: 'local' },
    tickets: [{ id: 'same', status: 'open', body: 'Local' }], secondaryTickets: [{ ...studioTicket }],
    recomputeBoard() {}, mobileAcceptDetail() {} });
  return fixture;
}

test('a server detail read with a new run reads the cost again', async () => {
  const { state, reads } = studioApp({ cost: true });
  Object.assign(state, { scheduleBoardFlush: () => state.flushTicketUpdates(), updateFavicon() {} });
  const ticket = { ...studioTicket, status: 'in_progress', history: [{ stage: 'code' }] };
  state.selectedTicket = { ...ticket };
  const costs = () => reads.filter(read => read.url === studioURL + '/cost').length;
  for (const [history, want] of [[[{ stage: 'code' }], 0], [[{ stage: 'code' }, { stage: 'test' }], 1], [[{ stage: 'code' }, { stage: 'test' }], 1]]) {
    const reading = state.refreshSelectedTicket({ fresh: true });
    await turn();
    reads.findLast(read => read.url === studioURL).reply({ ...ticket, history });
    await reading;
    assert.equal(costs(), want);
  }
});

for (const mobile of [false, true]) test(`server output stays with the selected ticket on ${mobile ? 'phone' : 'desktop'}`, async () => {
  const { state, reads } = studioApp({ evidence: true, cost: true });
  state.isMobile = mobile;
  const ticket = { ...studioTicket, status: 'done', stage: 'test', branch: 'feat',
    history: [{ stage: 'code' }, { stage: 'code' }, { stage: 'test' }] };
  const opening = state.selectTicket(ticket);
  reads[0].reply(ticket);
  reads[1].reply(studioConfig);
  await opening;
  const changes = studioURL + '/changes';
  const activity = (stage, run) => studioURL + `/activity?stage=${stage}&run=${run}&log_tail_bytes=262144&results=defer&limit=200`;
  assert.deepEqual(reads.map(read => read.url), [studioURL, '/api/servers/server-studio/config', studioURL + '/cost', changes, activity('test', 0)]);
  reads[2].reply({ id: 'same', cost_usd: '0.25', tracked_runs: 1, priced_runs: 1, runs: [{ history_index: 1, cost_usd: '0.25' }] });
  await turn();
  assert.equal(state.costLabel(state.currentTicketCost()), '$0.25');
  assert.equal(state.railRuns()[1].cost.cost_usd, '0.25');
  if (mobile) state.selectOutputRun('code#1');
  else state.pickRailRun(state.railRuns()[1]);
  assert.equal(reads[5].url, activity('code', 1));
  assert.equal(state.outputRunKey(), 'code#1');
  if (mobile) {
    state.mobileSwitchTab('logs');
    assert.equal(reads[6].url, studioURL + '/logs?stage=code');
  }
  const count = reads.length;
  await state.fetchChanges(ticket.id);
  await state.fetchStageLogs(ticket.id, 'test');
  assert.equal(reads.length, count, 'a bare ID cannot select server output');
  const local = { ...ticket, source: 'primary', summary: 'Finished locally' };
  const selectLocal = state.selectTicket(local);
  reads[count].reply(local);
  await selectLocal;
  const localChanges = reads.find(read => read.url === '/api/tickets/same/changes');
  localChanges.reply({ files: [{ path: 'local.go' }], commits: [{ sha: 'local' }] });
  await turn();
  reads[2].reply({ files: [{ path: 'studio.go' }] });
  reads[3].reply({ content: 'Studio last run' });
  reads[4].reply({ content: 'Studio second run' });
  if (mobile) reads[5].reply({ content: 'Studio logs' });
  await turn();
  assert.equal(state.ticketChanges.files[0].path, 'local.go');
  assert.equal(state.ticketMetaCommit().sha, 'local');
  assert.equal(state.activity, null);
  assert.equal(state.logViewContent, null);
});

for (const tab of ['logs', 'terminal', 'session']) test(`reconnecting to the owner restores ${tab} without restoring input`, async () => {
  const { state, reads } = studioApp();
  const server = { ...studio };
  const ticket = { ...studioTicket, status: 'in_progress', stage: 'test', history: [{ stage: 'code' }] };
  const sessions = [];
  Object.assign(state, { selectedTicket: ticket, ticketSources: [server], isMobile: tab !== 'session',
    detailTab: tab, activeTab: tab === 'logs' ? 'logs' : 'session', logViewStage: 'code',
    terminalOpen: tab !== 'logs', terminalRW: tab !== 'logs',
    openTerminal() { sessions.push([this.ticketKey(this.outputSubject()), this.terminalRW]); },
    closeTerminal() { this.terminalOpen = false; },
  });
  if (tab === 'logs') state.fetchStageLogs(state.ticketKey(ticket), 'code');
  server.available = false;
  state.reconcileOutput(ticket);
  assert.equal(state.terminalOpen, false);
  assert.equal(state.terminalRW, false);
  assert.equal(state.logViewLoading, false);
  server.available = true;
  const refresh = state.reloadTicketDetail();
  reads.at(-1).reply(ticket);
  assert.equal((await refresh).ok, true);
  if (tab === 'logs') {
    assert.deepEqual(sessions, []);
    const logs = studioURL + '/logs?stage=code';
    assert.deepEqual(reads.map(read => read.url), [logs, studioURL, logs]);
    reads[2].reply({ content: 'recovered' });
    reads[0].reply({ content: 'old' });
    await turn();
    assert.equal(state.logViewContent, 'recovered');
  } else {
    assert.deepEqual(sessions, [['server-studio/same', false]]);
  }
});

test('server setup tracks the owner’s parent and rechecks membership before Init', async () => {
  const { state, reads } = studioApp();
  const ticket = { ...studioTicket, pipeline: '', kontora: false };
  const child = { ...ticket, epic_child: true, parent: { id: 'group' } };
  Object.assign(state, { secondaryTickets: [ticket], dialogFocusManaged: () => true });
  const opening = state.openInitModal(ticket);
  reads[0].reply(ticket);
  await turn();
  state.queueTicketUpdate(child, { fromEvent: true });
  reads[1].reply({ ...studioConfig, projects: [{ path: '~/repo', epic_child_pipeline: 'child' }] });
  await turn();
  assert.equal(state.initForm.pipeline, 'studio');
  assert.equal(reads[2]?.url, studioURL);
  reads[2].reply(child);
  await opening;
  assert.equal(state.initForm.pipeline, 'child');
  state.queueTicketUpdate({ id: 'group', source: 'server-other' }, { fromEvent: true });
  assert.equal(reads.length, 3);
  state.applyTicketUpdate({ id: 'group', source: studio.id });
  assert.equal(reads[3]?.url, studioURL);
  reads[3].reply(child);
  await turn();
  const submitting = state.submitInitTicket();
  await turn();
  assert.equal(reads[4]?.url, studioURL);
  reads[4].reply(ticket);
  assert.equal((await submitting).outcome, 'obsolete');
  assert.equal(reads.some(read => read.method === 'POST'), false);
  assert.equal(state.initForm.pipeline, 'studio');
});

test('a server card during settings loading invalidates the opening document', async () => {
  const { state, reads } = studioApp();
  const opening = state.selectTicket(studioTicket);
  reads[0].reply(studioTicket);
  await turn();
  state.queueTicketUpdate(state.boardEntry(studioTicket), { fromEvent: true });
  reads[1].reply(studioConfig);
  await turn();
  assert.equal(reads[2]?.url, studioURL);
  reads[2].reply({ ...studioTicket, body: 'New text', notes: [{ id: 'a', text: 'Updated' }] });
  await opening;
  assert.equal(state.editForm.body, 'New text');
  assert.equal(state.selectedTicket.notes[0].text, 'Updated');
});

for (const mobile of [false, true]) test(`server completion reads history before leaving the terminal: mobile=${mobile}`, async () => {
  const { state, reads } = studioApp();
  const ticket = { ...studioTicket, status: 'in_progress', stage: 'test', history: [{ stage: 'code' }] };
  Object.assign(state, { selectedTicket: ticket, activeTab: 'session', detailTab: 'terminal', isMobile: mobile });
  const card = { id: ticket.id, source: studio.id, status: 'done' };
  state.queueTicketUpdate(card, { fromEvent: true });
  assert.equal(state.outputTab(), 'session');
  assert.equal(reads[0]?.url, studioURL);
  state.queueTicketUpdate(card, { fromEvent: true });
  reads[0].reply(ticket);
  await turn();
  assert.equal(reads[1]?.url, studioURL);
  reads[1].reply({ ...ticket, status: 'done', history: [...ticket.history, { stage: 'test' }] });
  await turn();
  assert.equal(state.outputTab(), 'activity');
  assert.ok(reads[2]?.url.startsWith(studioURL + '/activity?stage=test&run=0'));
  reads[2].reply({ content: 'Finished' });
  await turn();
  assert.equal(state.activity.content, 'Finished');
});

test('server changes belong to the exact branch and stay unavailable offline', async () => {
  const { state, reads } = studioApp({ evidence: true });
  const ticket = state.selectedTicket = { ...studioTicket, branch: 'feat' };
  const key = state.ticketKey(ticket);
  state.ticketChangesOwner = state.changesOwner(ticket);
  state.ticketChanges = { branch: 'feat', commits: [{ sha: 'old' }] };
  const old = state.fetchChanges(key);
  reads[0].reply({ branch: 'replaced', files: [{ path: 'old.go' }] });
  assert.equal(await old, false);
  assert.equal(state.ticketChanges, null);
  assert.match(state.ticketChangesError, /Refresh the ticket/);
  state.ticketSources = [{ ...studio, available: false }];
  state.reconcileOutput(ticket);
  assert.equal(await state.fetchChanges(key), false);
  assert.equal(reads.length, 1);
  const owner = state.changesOwner(ticket);
  state.ticketSources = [studio];
  state.reconcileChanges(owner);
  assert.equal(reads[1].url, studioURL + '/changes');
  reads[1].reply({ branch: 'feat', base: 'main', commits: [{ sha: 'studio' }] });
  await turn();
  assert.equal(state.ticketMetaBase(), 'main');
  assert.equal(state.ticketMetaCommit().sha, 'studio');
});

for (const mobile of [false, true]) test(`server detail uses the owner's settings and edit revision on ${mobile ? 'phone' : 'desktop'}`, async () => {
  const { state, reads } = studioApp();
  state.isMobile = mobile;
  const opening = state.selectTicket(state.secondaryTickets[0]);
  reads[0].reply({ ...studioTicket, status: 'parked' });
  await turn();
  assert.deepEqual(reads.map(r => r.url), [studioURL, '/api/servers/server-studio/config']);
  reads[1].reply(studioConfig);
  await opening;
  assert.equal(state.routeHash(), '#/s/server-studio/t/same');
  assert.equal(state.editForm.body, 'On Studio');
  assert.equal(state._editInherited.agent, 'studio-agent');
  assert.equal(state._editInherited.pipeline, 'studio');
  assert.equal(state.configCache.default_pipeline, 'local');
  const settings = Object.setPrototypeOf(state.editSettingsScope(), state);
  assert.deepEqual(settings.agentPickerAgents('edit').map(agent => agent.name), ['studio-agent']);
  assert.deepEqual(settings.configCache.pipelines, ['studio']);
  assert.equal(state.ticketInputRows()[0].id, 'branch');
  assert.match(state.ticketRunInputBlock(), /Studio/);
  const file = { type: 'file', id: 'a'.repeat(32) };
  assert.equal(state.ticketInputFileURL({ saved: file }), studioURL + '/files/' + file.id);
  assert.equal(state.noteMe(), 'studio-author');
  assert.equal(state.notifyCanEdit(), false);
  state.selectedTicket.notify = ['done'];
  assert.match(state.notifyRailLabel(), /studio-channel/);
  state.plannotatorInFlight.same = true;
  assert.equal(state.canSetStage(), true);
  assert.equal(state.canSetStage({ ...studioTicket, status: 'local' }), false);
  state.openDeleteModal();
  assert.equal(state.deleteModal, true);
  state.closeDeleteModal();
  state.editForm.body = 'New description';
  const saving = state.saveEdit();
  await turn();
  assert.equal(reads[2].url, studioURL + '/edit');
  assert.equal(reads[2].method, 'PUT');
  assert.deepEqual(JSON.parse(reads[2].body), { description: 'New description', expected_edit_revision: 'studio:v1' });
  reads[2].reply({ ...studioTicket, body: 'New description', edit_revision: 'studio:v2' });
  assert.equal(await saving, true);
  assert.equal(state.selectedTicket.edit_revision, 'studio:v2');
  assert.equal(state.tickets[0].body, 'Local');
});

test('loading server settings cannot replace another editor with the same ticket ID', async () => {
  const { state, reads } = studioApp();
  state.selectedTicket = { ...studioTicket };
  const loading = state.startEditing();
  assert.equal(reads[0].url, '/api/servers/server-studio/config');
  state.closeDetail(false);
  state.selectedTicket = state.tickets[0];
  await state.startEditing();
  state.editForm.body = 'Local draft';
  reads[0].reply(studioConfig);
  await loading;
  assert.equal(state.editForm.body, 'Local draft');
  assert.equal(state._editInherited.pipeline, 'local');
  assert.equal(state.configCache.default_pipeline, 'local');
});

for (const source of [undefined, 'primary', 'server-linux']) test(`server reads and edits reject a namesake from ${source || 'an omitted source'}`, async () => {
  const { state, reads } = studioApp();
  state._ownerConfigs[studio.id] = studioConfig;
  const wrong = { ...studioTicket, source, body: 'Wrong', edit_revision: 'wrong:v2' };
  const lookup = state.ticketRead(signal => state.readExactTicket(studioTicket, signal));
  reads[0].reply(wrong);
  await assert.rejects(lookup, /different ticket/);
  state.selectedTicket = { ...studioTicket };
  await state.startEditing();
  state.editForm.body = 'My draft';
  const saving = state.saveEdit();
  await turn();
  reads[1].reply(wrong);
  assert.equal(await saving, false);
  assert.equal(await state.flushEditSave(), false);
  assert.equal(state.selectedTicket.body, 'On Studio');
  const checking = state.reviewEditorDraft();
  assert.deepEqual(reads.map(r => [r.method || 'GET', r.url]), [['GET', studioURL], ['PUT', studioURL + '/edit'], ['GET', studioURL]]);
  reads[2].reply(studioTicket);
  await checking;
  assert.equal(state.editorReview.rows[0].draft, 'My draft');
  assert.equal(state.tickets[0].body, 'Local');
});

test('a server going offline blocks the next queued edit until the operator checks the draft', async () => {
  const { state, reads } = studioApp();
  state._ownerConfigs[studio.id] = studioConfig;
  state.selectedTicket = { ...studioTicket };
  await state.startEditing();
  state.editForm.body = 'First';
  const first = state.saveEdit();
  await turn();
  state.editForm.body = 'Second';
  const next = state.saveEdit();
  state.ticketSources = [{ ...studio, available: false }];
  reads[0].reply({ ...studioTicket, body: 'First', edit_revision: 'studio:v2' });
  assert.equal(await first, true);
  await turn();
  assert.equal(reads.length, 1);
  assert.equal(await next, false);
  state.ticketSources = [studio];
  assert.equal(await state.flushEditSave(), false);
  assert.equal(state.editForm.body, 'Second');
  assert.match(state.editorFailure(), /Studio/);
});

test('a draft flushed offline stays unsent when the server reconnects', async () => {
  const { state, reads } = studioApp();
  state._ownerConfigs[studio.id] = studioConfig;
  state.selectedTicket = { ...studioTicket };
  await state.startEditing();
  state.editForm.body = 'Offline draft';
  state.ticketSources = [{ ...studio, available: false }];
  const saving = state.flushEditSave();
  state.ticketSources = [studio];
  await turn();
  assert.equal(reads.length, 0);
  assert.equal(await saving, false);
  assert.equal(await state.flushEditSave(), false);
  assert.equal(state.editForm.body, 'Offline draft');
  assert.match(state.editorFailure(), /Studio/);
});

test('a server note rejects a local acknowledgement and sends reactions to the owner', async () => {
  const { state, reads } = studioApp();
  state.selectedTicket = { ...studioTicket };
  state.noteDraft = 'Studio note';
  const adding = state.submitNote();
  assert.equal(reads[0].url, studioURL + '/note');
  reads[0].reply(state.tickets[0]);
  await adding;
  assert.equal(state.noteDraft, 'Studio note');
  assert.equal(state.selectedTicket.body, 'On Studio');
  const reacting = state.toggleReaction({ id: 'note' }, '👍');
  assert.equal(reads[1].url, studioURL + '/notes/note/reactions');
  reads[1].reply(studioTicket);
  await reacting;
  assert.equal(state.tickets[0].body, 'Local');
});

test('server relationships stay on the owner and do not open folders from that machine', async () => {
  const { state } = studioApp();
  const parent = { id: 'parent', source: 'primary', status: 'open' };
  state.selectedTicket = { ...studioTicket, parent };
  const routes = [];
  state.navigateDestination = route => routes.push(route);
  assert.equal(state._proseTicketById(parent.id, state.selectedTicket).source, studio.id);
  await state.openTicketRef(parent);
  await state.openTicketRef({ ...parent, source: 'other-folder' });
  assert.deepEqual(routes, [{ view: 'board', ticketId: 'parent', source: studio.id }]);
});

test('a late server schedule does not update the local namesake or its schedule editor', async () => {
  const { state } = studioApp();
  state.selectedTicket = { ...studioTicket };
  let finish;
  state.dispatchLifecycle = key => {
    assert.equal(key, 'server-studio/same');
    return new Promise(resolve => { finish = resolve; });
  };
  const clearing = state.clearTicketSchedule();
  state.selectedTicket = { ...state.tickets[0], kontora: true };
  state.openScheduleEditor();
  assert.equal(state.scheduleSubmitting, false);
  state._applyScheduled({ ...studioTicket, status: 'todo' });
  finish({ outcome: 'success' });
  await clearing;
  assert.equal(state.scheduleEditing, true);
  assert.equal(state.tickets[0].status, 'open');
  assert.equal(state.secondaryTickets[0].status, 'todo');
});

test('a scoped edit sends only the changed field and accepts the exact source acknowledgement', async () => {
  const { state, reads } = documentApp();
  const ticket = { ...compact, source: 'team', can_edit: true, status: 'open', branch: 'original' };
  state.selectedTicket = { ...ticket };
  await state.startEditing();
  state.editForm.body = 'Scoped change';
  const saving = state.saveEdit();
  await turn();
  assert.equal(reads.length, 1);
  assert.equal(reads[0].method, 'PUT');
  assert.equal(reads[0].url, '/api/sources/team/tickets/archived/edit');
  assert.deepEqual(JSON.parse(reads[0].body), { expected_edit_revision: ticket.edit_revision, description: '\nScoped change' });
  reads[0].reply({ ...ticket, description: '\nScoped change', edit_revision: 'team:next' });
  assert.equal(await saving, true);
  assert.equal(state.selectedTicket.edit_revision, 'team:next');
  assert.equal(state.selectedTicket.source, 'team');
});

for (const tab of ['notes', 'ticket']) test(`reopening ${tab} waits for a pending write and preserves the draft on failure`, async () => {
  const { state, reads } = documentApp();
  const original = { ...compact, status: 'open' };
  state.selectedTicket = { ...original };
  state.activeTab = tab;
  let write;
  if (tab === 'notes') {
    state.noteDraft = 'Pending note';
    write = state.submitNote();
  } else {
    await state.startEditing();
    state.editForm.body = 'Pending description';
    write = state.saveEdit();
  }
  state.closeDetail(false);
  const opening = state.selectTicket({ id: overview.id, status: 'open' });
  await turn();
  assert.equal(reads.length, 1);
  reads[0].reply({ error: 'Write failed' }, 503);
  await write;
  await turn();
  assert.equal(reads[1].url, '/api/ticket/archived?view=compact');
  reads[1].reply(original);
  await opening;
  if (tab === 'notes') assert.equal(state.noteRecoveryItems()[0].text, 'Pending note');
  else assert.equal(state.editForm.body, 'Pending description');
  assert.equal(reads.length, 2);
});

test('SSE overtaking a document read retries without reverting metadata or starting an empty editor', async () => {
  const { state, reads } = documentApp();
  state.switchTab('notes');
  state.applyTicketUpdate({ id: overview.id, title: 'Changed', status: 'open', summary: 'Changed', notes: compact.notes });
  state.toggleRunSettings();
  assert.equal(state.editing, false);
  reads[0].reply({ id: overview.id, body: 'Stale' });
  await turn();
  assert.equal(state.ticketDocumentReady(), false);
  reads[1].reply(compact);
  await turn();
  assert.equal(state.selectedTicket.title, 'Changed');
  assert.equal(state.selectedTicket.edit_revision, compact.edit_revision);
  assert.equal(state.editing, true);
  assert.equal(state.editForm.body, '# Description\r\n');
  state.editForm.body = 'Keep typing';
  state.switchTab('ticket');
  assert.equal(state.editForm.body, 'Keep typing');
});

test('Claim accepts the separator added before Notes without resending the description', async () => {
  const { state, reads } = documentApp();
  const ticket = { ...compact, source: 'team', revision: 'source:old', can_edit: true, can_claim: true, status: 'open' };
  state.selectedTicket = ticket;
  await state.startEditing();
  state.editForm.body = 'Changed';
  const saving = state.saveEdit();
  await turn();
  reads[0].reply({ ...ticket, description: '\nChanged\n', revision: 'source:new', edit_revision: 'edit:new' });
  assert.equal(await saving, true);
  const claim = state.claimTicket();
  await turn();
  assert.equal(reads[1].url, '/api/sources/team/tickets/archived/claim');
  assert.deepEqual(JSON.parse(reads[1].body), { revision: 'source:new' });
  reads[1].reply({ error: 'Changed since review' }, 409);
  assert.equal(await claim, false);
  assert.equal(reads.length, 2);
});

test('clean reconciliation updates the entire form but leaves live input and a pending save alone', async () => {
  const { state, reads } = documentApp();
  state.selectedTicket = { ...compact, status: 'open' };
  await state.startEditing();
  const fresh = { ...state.selectedTicket, description: 'No lead', edit_revision: 'fresh', agent_override: true,
    agent: 'page-agent', saved_agent: 'a', branch: 'topic', path: '/fresh', pipeline: 'p', base_branch: 'main' };
  const event = { target: { getAttribute: () => 'editForm.body' } };
  state.editorComposition(event, true);
  assert.equal(state.reconcileCleanEditor(fresh), false);
  state.editorComposition(event, false);
  state.editForm.body = 'Typing';
  assert.equal(state.reconcileCleanEditor(fresh), false);
  state.editForm.body = state.descriptionText(compact).slice(1);
  assert.equal(state.reconcileCleanEditor(fresh), true);
  assert.deepEqual(state.editForm, { body: 'No lead', path: '/fresh', agent: 'a', pipeline: 'p', branch: 'topic', base_branch: 'main' });
  state.editForm.body = 'Submitted';
  state.editForm.branch = 'work';
  const saving = state.flushEditSave();
  await turn();
  assert.equal(reads[0].url, '/api/tickets/archived/edit');
  assert.deepEqual(JSON.parse(reads[0].body), { expected_edit_revision: 'fresh', description: 'Submitted', branch: 'work' });
  state.editForm.body = 'Still typing';
  assert.equal(state.reconcileCleanEditor(fresh), false);
  reads[0].reply({ ...fresh, description: 'Submitted', branch: 'work', edit_revision: 'mine' });
  assert.equal(await saving, true);
  assert.equal(state.reconcileCleanEditor(fresh), false);
  assert.equal(state.editForm.body, 'Still typing');
});

for (const discard of [false, true]) test(`draft recovery requires confirmation and only writes reviewed fields: discard=${discard}`, async () => {
  const { state, reads } = documentApp();
  const initial = { ...compact, status: 'open' };
  state.selectedTicket = initial;
  await state.startEditing();
  state.editForm.body = 'First';
  const saving = state.saveEdit();
  await turn();
  ++state._selectedTicketUpdateSeq;
  state.editForm.body = 'Second';
  const queued = state.saveEdit();
  reads[0].reply({ ...initial, description: '\nFirst', edit_revision: 'mine' });
  await turn();
  const current = { ...initial, path: '/other', description: 'Theirs', edit_revision: 'theirs' };
  reads[1].reply(current);
  assert.equal(await saving, true);
  await turn();
  assert.deepEqual(JSON.parse(reads[2].body), { expected_edit_revision: 'mine', description: '\nSecond' });
  state.editForm.body = 'Latest';
  reads[2].reply({ error: 'Conflict' }, 409);
  assert.equal(await queued, false);
  assert.equal(await state.flushEditSave(), false);
  assert.equal(state.reconcileCleanEditor(current), false);
  assert.equal(reads.length, 3);
  assert.ok(state.editorFailure());
  const reviewing = state.reviewEditorDraft(discard);
  reads[3].reply(current);
  await reviewing;
  assert.equal(reads.length, 4);
  assert.equal(state.editorReview.rows[0].draft, '\nLatest');
  assert.equal(state.editorReview.rows[0].current, 'Theirs');
  state.editForm.body = 'Changed during review';
  assert.equal(state.confirmEditorReview(), false);
  const again = state.reviewEditorDraft(discard);
  reads[4].reply(current);
  await again;
  const confirmed = state.confirmEditorReview();
  await turn();
  assert.equal(state.editForm.path, '/other');
  if (discard) {
    assert.equal(reads.length, 5);
    assert.equal(state.editForm.body, 'Theirs');
  } else {
    assert.deepEqual(JSON.parse(reads[5].body), { expected_edit_revision: 'theirs', description: '\nChanged during review' });
    reads[5].reply({ ...current, description: '\nChanged during review', edit_revision: 'confirmed' });
  }
  assert.equal(await confirmed, true);
  assert.ok(!state.editorFailure());
});

test('Copy draft reads live text, and a late review cannot replace another ticket', async t => {
  const { state, reads } = documentApp();
  let copied;
  t.mock.getter(globalThis, 'navigator', () => ({ clipboard: { writeText: text => { copied = text; } } }));
  state.showToast = () => {};
  state.selectedTicket = { ...compact, status: 'open' };
  await state.startEditing();
  state.editForm.body = 'First';
  const saving = state.saveEdit();
  await turn();
  reads[0].reject(new Error('offline'));
  assert.equal(await saving, false);
  state.editForm.branch = 'work';
  state.editForm.body = 'Latest';
  await state.copyEditorDraft();
  assert.equal(copied, 'Branch: work\n\n\nLatest');
  const review = state.reviewEditorDraft(true);
  state.closeDetail(false);
  state.selectedTicket = { ...compact, id: 'other', status: 'open', description: 'Other' };
  await state.startEditing();
  reads[1].reply(compact);
  await review;
  assert.equal(state.confirmEditorReview(), false);
  assert.equal(state.editForm.body, 'Other');
  assert.equal(reads.length, 2);
});

test('a ticket draft reviewed from the epic brief keeps its mixed edits and the current path', async () => {
  const { state, reads } = documentApp();
  const initial = { ...compact, status: 'open', kind: 'epic', path: '/old' };
  state.selectedTicket = initial;
  await state.startEditing();
  state.editForm.body = 'New brief';
  state.editForm.branch = 'work';
  const saving = state.saveEdit();
  await turn();
  reads[0].reply({ error: 'Conflict' }, 409);
  assert.equal(await saving, false);
  state.closeDetail(false);
  const current = { ...initial, path: '/new', branch: 'theirs', edit_revision: 'current' };
  state.selectedEpic = state._epicDetail = current;
  state._epicLoadBrief(current);
  assert.equal(state.editForm.body, 'New brief');
  assert.equal(await state.epicFlushBrief(), false);
  const reviewing = state.reviewEditorDraft();
  reads[1].reply(current);
  await reviewing;
  assert.deepEqual(state.editorReview.rows.map(row => row.field), ['description', 'branch']);
  const confirmed = state.confirmEditorReview();
  await turn();
  assert.deepEqual(JSON.parse(reads[2].body), { expected_edit_revision: 'current', description: '\nNew brief', branch: 'work' });
  reads[2].reply({ ...current, description: '\nNew brief', branch: 'work', edit_revision: 'saved' });
  assert.equal(await confirmed, true);
  assert.equal(state.selectedEpic.path, '/new');
});

test('phone Stage logs restore the inspected stage rather than the current stage', async () => {
  const fixture = integratedApp();
  const { state, reads } = fixture;
  state.detailTab = 'logs';
  state.rememberDetailView();
  state.logViewStage = null;
  state.detailTab = 'ticket';
  await state.restoreDetailView();
  await fixture.flush();
  assert.equal(state.detailTab, 'logs');
  assert.deepEqual(reads.map(read => read.url), ['/api/tickets/kon-test/logs?stage=plan']);
  fixture.completeReads();
  await fixture.flush();
  assert.equal(state.logViewStage, 'plan');
});
