import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraAssistant } from '../ui/assistant.js';
import { kontoraBoardFilters } from '../ui/board_filters.js';
import { kontoraBoardQuery } from '../ui/board_query.js';
import { kontoraEpics } from '../ui/epics.js';
import { kontoraFilter } from '../ui/filter.js';
import { kontoraMarkdown } from '../ui/markdown.js';
import { kontoraPalette } from '../ui/palette.js';
import { kontoraPaletteFilters } from '../ui/palette_filters.js';
import { kontoraRelations } from '../ui/relations.js';
import { kontoraSettings } from '../ui/settings.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraTicketLookup } from '../ui/ticket_lookup.js';

function lookupApp(t, ...mixins) {
  const requests = [];
  const state = Object.assign({}, ...mixins, kontoraFilter(), kontoraSources(), kontoraTicketLookup(), {
    boardScoped: true,
    currentView: 'board',
    executionActive: t => !!t.execution_active,
    pathBasename: () => '',
  });
  Object.defineProperty(state, 'tickets', { get() { throw new Error('board directory read'); } });
  t.mock.method(globalThis, 'fetch', (url, opts) => {
    assert.equal(url, '/api/tickets/lookup');
    assert.equal(opts.method, 'POST');
    assert.equal(opts.headers['Content-Type'], 'application/json');
    const request = { body: JSON.parse(opts.body), signal: opts.signal };
    requests.push(request);
    return new Promise(resolve => {
      request.reply = data => resolve({ ok: true, json: async () => data });
    });
  });
  t.after(() => state.ticketLookupDispose());
  return { state, requests };
}

const row = (id, fields = {}) => ({ id, source: 'primary', title: id, status: 'open', ...fields });

test('a hidden epic rail drops late results and retries without reloading the open epic on return', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  globalThis.document = { hidden: false };
  t.after(() => { delete globalThis.document; });
  const { state, requests } = lookupApp(t, kontoraBoardQuery(), kontoraEpics(), { renderBoard() {} });
  const ticket = row('parent', { kind: 'epic', can_control: true });
  state.epicRefreshLookup();
  requests[0].reply({ epics: [{ ticket }] });
  await setImmediate();
  assert.equal(state.epics[0].id, ticket.id);
  state.epicRefreshLookup();
  state.ticketLookupRefresh(ticket);
  state.selectedEpic = ticket;
  document.hidden = true;
  t.mock.timers.tick(100);
  assert.equal(requests[1].signal.aborted, true);
  assert.deepEqual(state.epics, []);
  assert.deepEqual(requests[2].body, { mode: 'epic', epic_id: ticket.id });
  requests[2].reply({ epic: { ticket: { ...ticket, can_control: false }, children: [] } });
  await setImmediate();
  assert.equal(state.selectedEpic.can_control, false);
  document.hidden = false;
  state.resumeHiddenBoard();
  state.resumeHiddenBoard();
  state.selectedEpic = null;
  assert.equal(requests.length, 4);
  assert.equal(requests[3].body.mode, 'epics');
  requests[1].reply({ epics: [{ ticket }] });
  requests[3].reply({});
  await setImmediate();
  assert.deepEqual(state.epics, []);
  assert.equal(state.epicRailError, true);
  state._epicRefreshRail();
  requests[4].reply({ epics: [{ ticket: row('new') }] });
  await setImmediate();
  assert.equal(state.epicRailError, false);
  assert.equal(state.epics[0].id, 'new');
  document.hidden = true;
  state.ticketLookupRefresh(ticket);
  assert.deepEqual(state.epics, []);
  document.hidden = false;
  state.resumeHiddenBoard();
  t.mock.timers.tick(100);
  assert.equal(requests.length, 6);
  assert.equal(requests[5].body.mode, 'epics');
});

test('a replaced search owns both the HTTP body and the applied result', async t => {
  const { state, requests } = lookupApp(t);
  const applied = [];
  const read = query => state.ticketLookupSearch('test', query, { scope: 'all', limit: 6, apply: out => applied.push(out.tickets) });
  const first = read('old');
  const latest = read('font project:="UI team" agent:Builder active:1h');
  assert.equal(requests[0].signal.aborted, true);
  assert.deepEqual(requests[1].body, { mode: 'search', scope: 'all', limit: 6, query: 'font', filters: {
    project: [{ value: 'UI team', exact: true }], agent: [{ value: 'builder', exact: false }],
    active: requests[1].body.filters.active,
  } });
  assert.equal(typeof requests[1].body.filters.active[0].start, 'number');
  assert.equal(requests[1].body.filters.active[0].end, undefined);
  requests[1].reply({ tickets: [row('newest')], total: 1 });
  requests[0].reply({ tickets: [row('old')], total: 1 });
  await Promise.all([first, latest]);
  assert.deepEqual(applied, [[row('newest')]]);
});

test('Today flags survive Board URL normalization and reach both scoped APIs', async t => {
  const { state, requests } = lookupApp(t, kontoraBoardFilters(), kontoraBoardQuery(), {
    _boardScopeStarting: false,
    expandedColumns: () => [{ key: 'done' }],
  });
  const flags = ['shipped-today', 'waiting', 'scheduled-today', 'failed-today', 'running'];
  const tokens = flags.map(flag => `is:${flag}`).join(' ');
  state.boardFilterTokens = state.boardFilterNormalize(`project:="UI team" ${tokens} is:shipped`);
  assert.equal(state.boardFilterTokens, `project:="UI team" ${tokens}`);
  const { query } = state.scopedBoardPlan();
  assert.deepEqual(query.flags, flags);
  assert.deepEqual(query.project, [{ value: 'UI team', exact: true }]);
  assert.deepEqual(query.activity, []);
  assert.equal(query.day, undefined);
  assert.equal(query.time_zone, undefined);
  const lookup = state.ticketLookupSearch('test', tokens, { scope: 'all', limit: 6 });
  assert.deepEqual(requests[0].body.filters, { is: flags });
  requests[0].reply({ tickets: [], total: 0 });
  await lookup;
});

test('exact refs batch, preserve folder identity and fence off invalidated results', async t => {
  const { state, requests } = lookupApp(t, kontoraMarkdown(), kontoraRelations(), {
    ticketTip: ref => ref.title,
    relationChipClass: ref => ref.status,
  });
  const a = { id: 'kon-same', source: 'primary' };
  const b = { id: 'kon-same', source: 'team' };
  const missing = { id: 'kon-miss', source: 'team' };
  assert.equal(state.ticketLookupRef(a), null);
  assert.equal(state.ticketLookupRef(b), null);
  assert.equal(state.ticketLookupRef(b), null);
  assert.equal(state.ticketLookupRef(missing), null);
  await setImmediate();
  assert.deepEqual(requests[0].body, { mode: 'refs', refs: [a, b, missing] });
  state.ticketLookupRefresh(a);
  assert.equal(state.ticketLookupRef(a), null);
  requests[0].reply({ tickets: [row(a.id, { title: 'stale' }), row(b.id, { source: 'team', title: 'remote' })] });
  await setImmediate();
  assert.equal(state.ticketLookupRef(b).title, 'remote');
  assert.equal(state.ticketLookupRef(a), null);
  assert.equal(state.ticketLookupRef(missing), null);
  assert.deepEqual(requests[1].body, { mode: 'refs', refs: [a] });
  requests[1].reply({ tickets: [row(a.id, { status: 'archived', title: 'primary' })] });
  await setImmediate();
  assert.match(state._proseFingerprint('See kon-same.', false, { id: 'other', source: 'team' }), /remote/);
  assert.match(state._proseFingerprint('See kon-same.', false, { id: 'other' }), /archived/);
  assert.equal(requests.length, 2);
});

test('mounted prose shares a lookup budget and does not requeue evicted refs', async t => {
  const { state, requests } = lookupApp(t, kontoraMarkdown(), kontoraRelations(), {
    renderMarkdown: text => text, _markTicketIds() {},
    ticketTip: ref => ref.title, relationChipClass: ref => ref.status,
  });
  const notes = Array.from({ length: 1100 }, (_, i) => ({ el: {}, text: 'kon-' + i.toString(36).padStart(4, '0') }));
  const render = () => notes.forEach(({ el, text }) => state.setProse(el, text));
  render();
  await setImmediate();
  for (let i = 0; i < 16; i++) {
    const { body, reply } = requests[i];
    assert.deepEqual(body.refs.map(ref => ref.id), notes.slice(i * 64, (i + 1) * 64).map(note => note.text));
    reply({ tickets: body.refs.map(({ id }) => row(id)) });
    await setImmediate();
    if (i === 0) notes.push({ el: {}, text: 'kon-late' });
    render();
  }
  await setImmediate();
  assert.equal(requests.length, 16);
  assert.match(notes[0].el._proseSrc, /"open"/);
  assert.doesNotMatch(notes.at(-1).el._proseSrc, /"open"/);

  notes.at(-1).text = 'Changed prose names kon-new0.';
  render();
  await setImmediate();
  assert.deepEqual(requests[16].body.refs, [{ id: 'kon-new0', source: 'primary' }]);
  requests[16].reply({ tickets: [row('kon-new0')] });
  await setImmediate();
  render();
  await setImmediate();
  assert.match(notes.at(-1).el._proseSrc, /"open"/);
  assert.doesNotMatch(notes[0].el._proseSrc, /"open"/);
  assert.equal(requests.length, 17);
});

test('unchanged prose retries invalidated identities and cached misses after a global refresh', async t => {
  const { state, requests } = lookupApp(t, kontoraMarkdown(), kontoraRelations(), {
    renderMarkdown: text => text, _markTicketIds() {},
    ticketTip: ref => ref.title, relationChipClass: ref => ref.status,
  });
  const el = {};
  const render = () => state.setProse(el, 'See kon-same and kon-miss.', { id: 'other', source: 'team' });
  render();
  await setImmediate();
  const same = { id: 'kon-same', source: 'team' };
  const missing = { id: 'kon-miss', source: 'team' };
  assert.deepEqual(requests[0].body.refs, [same, missing]);
  requests[0].reply({ tickets: [row(same.id, { source: 'team' })] });
  await setImmediate();
  render();
  state.ticketLookupRefresh(same);
  render();
  await setImmediate();
  assert.deepEqual(requests[1].body.refs, [same]);
  requests[1].reply({ tickets: [row(same.id, { source: 'team', title: 'Updated title' })] });
  await setImmediate();
  render();
  assert.match(el._proseSrc, /Updated title/);

  state.ticketLookupRefresh();
  render();
  await setImmediate();
  assert.deepEqual(requests[2].body.refs, [same, missing]);
  requests[2].reply({ tickets: [row(missing.id, { source: 'team', title: 'Now available' })] });
  await setImmediate();
  render();
  assert.match(el._proseSrc, /Now available/);
  assert.equal(requests.length, 3);
});

test('palette search and recent refs stay separate from the current page', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const { state, requests } = lookupApp(t, kontoraPalette(), kontoraPaletteFilters(), kontoraBoardFilters(), {
    epics: [],
    scopedBoard: { facets: { project: { kontora: 1 } } },
    _scrollPaletteListTop() {},
    paletteOpen: true, paletteScope: null, paletteScopeKind: 'actions', paletteQuery: '',
    recentTickets: ['team/old', 'primary-id'], paletteSel: 0,
    parseTitleTag: ({ title }) => ({ rest: title }),
    pipelineColorByName: () => 'none', statusLabel: status => status,
  });
  const recents = state.paletteRefreshLookup();
  assert.deepEqual(requests[0].body.refs, [{ id: 'old', source: 'team' }, { id: 'primary-id', source: 'primary' }]);
  requests[0].reply({ tickets: [row('old', { source: 'team' })] });
  await recents;
  assert.equal(state._paletteRows[0].ticketId, 'team/old');
  state.paletteQuery = 'tor';
  state.onPaletteQueryChanged();
  assert.equal(state._paletteRows[state.paletteSel].value, 'kontora');
  assert.equal(requests[1].body.limit, 6);
  assert.equal(requests[1].body.scope, 'all');
  requests[1].reply({ tickets: [row('tor-routing')], total: 20 });
  await setImmediate();
  assert.equal(state._paletteRows[state.paletteSel].ticketId, 'tor-routing');
  assert.equal(state.paletteGroups[0].hint, '1 of 20 shown');
  state.paletteHover(state._paletteRows[state.paletteSel].id);
  state.ticketLookupRefresh();
  state.ticketLookupRefresh();
  t.mock.timers.tick(100);
  t.mock.timers.tick(100);
  assert.equal(requests.length, 3);
  requests[2].reply({ tickets: [row('tor-new'), row('tor-routing')], total: 21 });
  await setImmediate();
  assert.equal(state._paletteRows[state.paletteSel].ticketId, 'tor-routing');
});

test('mention edits coalesce independently of palette searches and ignore superseded replies', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'] });
  const { state, requests } = lookupApp(t, kontoraAssistant(), { companionThread: () => null });
  const mention = text => {
    state.assistantDraft = '@' + text;
    state.assistantDraftChanged();
  };
  mention('');
  t.mock.timers.tick(40);
  mention('f');
  t.mock.timers.tick(15);
  mention('fi');
  const palette = state.ticketLookupSearch('palette', 'project:api', { scope: 'all', limit: 6, debounce: true });
  assert.deepEqual(requests[0].body.filters.project, [{ value: 'api', exact: false }]);
  requests[0].reply({ tickets: [] });
  await palette;
  t.mock.timers.tick(40);
  mention('fix');
  t.mock.timers.tick(79);
  assert.equal(requests.length, 1);
  t.mock.timers.tick(1);
  assert.equal(requests[1].body.query, 'fix');
  mention('fixed');
  assert.equal(requests[1].signal.aborted, true);
  requests[1].reply({ tickets: [row('stale')] });
  await setImmediate();
  assert.deepEqual(state.assistantMenu.rows, []);
  t.mock.timers.tick(99);
  assert.equal(requests.length, 2);
  t.mock.timers.tick(1);
  assert.equal(requests[2].body.query, 'fixed');
  requests[2].reply({ tickets: [row('fixed')] });
  await setImmediate();
  assert.equal(state.assistantMenu.rows[0].label, 'fixed');
  mention('fixed2');
  state.assistantEscape();
  t.mock.timers.tick(200);
  assert.equal(requests.length, 3);
});

test('assistant mentions only primary and ignores an answer after dismissal', async t => {
  const { state, requests } = lookupApp(t, kontoraAssistant(), { companionThread: () => null });
  state.assistantDraft = '@off-page';
  state.assistantDraftChanged();
  assert.equal(requests[0].body.scope, 'primary');
  assert.equal(requests[0].body.limit, 8);
  state.assistantEscape();
  requests[0].reply({ tickets: [row('off-page')], total: 1 });
  await setImmediate();
  assert.equal(state.assistantMenu, null);
});

test('Assistant keeps normal Enter and Tab behavior until a mention can be selected', async t => {
  const { state, requests } = lookupApp(t, kontoraAssistant(), { companionThread: () => null });
  let sends = 0;
  state.sendAssistantMessage = () => { sends++; };
  const press = (key, shiftKey = false) => {
    let prevented = false;
    state.assistantComposerKey({ key, shiftKey, preventDefault() { prevented = true; } });
    return prevented;
  };
  state.assistantDraft = '@off';
  state.assistantDraftChanged();
  assert.deepEqual(state.assistantMenu.rows, []);
  assert.equal(press('Tab'), false);
  assert.equal(press('Enter', true), false);
  assert.equal(press('Enter'), true);
  assert.equal(sends, 1);
  requests[0].reply({ tickets: [row('off-page')], total: 1 });
  await setImmediate();
  assert.equal(press('Tab'), true);
  assert.equal(state.assistantDraft, '@off-page ');
  assert.equal(sends, 1);
});

test('Settings counts and epic rail read independent scopes', async t => {
  const { state, requests } = lookupApp(t, kontoraSettings(), kontoraEpics(), { renderBoard() {} });
  state.currentView = 'settings';
  const settings = state.settingsRefreshTicketCounts();
  assert.deepEqual(requests[0].body, { mode: 'aggregates' });
  requests[0].reply({ aggregates: { statuses: { paused: 9 }, projects: { api: { total: 21, running: 2 } }, agents: {} } });
  await settings;
  assert.equal(state.settingsStatusCount('paused'), 9);
  assert.deepEqual(state.settingsProjectTickets('api'), { total: 21, running: 2 });
  assert.equal(state.settingsStatusCount('constructor'), 0);

  state.currentView = 'board';
  state.selectedEpic = row('epic-a', { kind: 'epic' });
  state.epicRefreshLookup();
  assert.deepEqual(requests.slice(1).map(request => request.body), [{ mode: 'epics' }, { mode: 'epic', epic_id: 'epic-a' }]);
  const child = row('child', { status: 'done' });
  const summary = { ticket: state.selectedEpic, counts: { done: 1 }, active_count: 0, meter: ['done'] };
  requests[1].reply({ epics: [summary] });
  requests[2].reply({ epic: { ...summary, children: [child] } });
  await setImmediate();
  assert.equal(state.epics[0].id, 'epic-a');
  assert.equal(state.epicCardInfo({ parent: { id: 'epic-a' } }).total, 1);
  assert.deepEqual(state.epicRollup('epic-a').children, [child]);

  // Alpine may read the outgoing overlay before it unmounts.
  state.selectedEpic = null;
  state._epicScope = null;
  const closed = state.epicRollup(state.selectedEpic?.id);
  assert.equal(closed.total, 0);
  assert.equal(closed.next, null);
  assert.equal(closed.holder, null);
  assert.equal(state.epicBreakdown(state.selectedEpic?.id), '');
  assert.equal(state.epicRollup('epic-a').total, 1);
});
