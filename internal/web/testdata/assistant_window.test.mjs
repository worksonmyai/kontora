import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';
import { stableTapeCount, toolResultRecorded } from '../ui/tape.js';

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const script = fs.readFileSync(path.join(web, 'ui/assistant.js'), 'utf8').replace(/^import .*$/gm, '').replaceAll('export ', '');
function fixture(botID = '') {
  const ticks = [];
  const scroll = { scrollHeight: 1000, clientHeight: 100, scrollTop: 100 };
  const context = vm.createContext({ stableTapeCount, toolResultRecorded, botID, assistantBotWorkspaceMarkup: '', AbortController,
    localStorage: { getItem: () => null, setItem() {} }, document: { getElementById: () => scroll },
    setTimeout() { return 1; }, clearTimeout() {}, clearInterval() {} });
  vm.runInContext(script + '\nthis.state = kontoraAssistant(botID);', context);
  const state = context.state;
  Object.assign(state, { companionThread: () => false, assistantOpen: true, assistantThread: { id: 'old' },
    currentView: botID ? 'bots' : 'board', botsId: botID, botsChat: !!botID,
    $nextTick: cb => ticks.push(cb) });
  return { state, scroll, ticks };
}
const events = count => Array.from({ length: count }, (_, i) => ({ kind: 'text', text: String(i) }));
const plain = value => JSON.parse(JSON.stringify(value));
const response = (data, tag = 'same') => ({ status: 200, json: async () => data, headers: { get: () => tag } });

test('expanded snapshots preserve absolute tools, mounted pages and scroll across live rewinds', async () => {
  const { state, scroll, ticks } = fixture();
  const tape = events(503);
  tape[502] = { kind: 'tool', id: 'last' };
  const replies = [
    response({ offset: 303, tape: { events: tape.slice(303) } }),
    response({ offset: 103, tape: { events: plain(tape.slice(103)) } }),
    response({ offset: 502, tape: { events: [{ ...tape[502], result: 'ok' }, { kind: 'text', text: 'live' }] } }, 'next'),
    { status: 304 },
    response({ offset: 100, tape: { events: tape.slice(100) } }, 'rewound'),
    response({ tape: { events: events(12) } }, 'reset'),
  ];
  const requests = [];
  state._assistantFetch = async (url, options) => { requests.push({ url, options }); return replies.shift(); };
  await state._loadAssistantActivity();
  assert.match(requests[0].url, /activity\?limit=200&after=0$/);
  assert.equal(state.assistantHiddenRows(), 303);
  assert.equal(state._assistantCursor, 502);
  const last = state.assistantThreadRows().at(-1);
  const key = state.assistantThreadPages().at(-1).key;
  state.toggleAssistantTool(last.event, last.index);
  const page = state.assistantLoadEarlier();
  assert.equal(state.assistantLoadEarlier(), page, 'a repeated click joins the pending page');
  await page;
  assert.match(requests[1].url, /activity\?limit=400&after=0$/);
  assert.equal(requests[1].options.headers['If-None-Match'], undefined);
  scroll.scrollHeight += 600;
  for (const tick of ticks.splice(0)) tick();
  assert.equal(scroll.scrollTop, 700);
  assert.equal(state.assistantHiddenRows(), 103);
  assert.equal(state.assistantThreadRows().at(-1), last);
  assert.equal(state.assistantThreadPages().at(-1).key, key);
  await state._loadAssistantActivity();
  assert.match(requests[2].url, /activity\?after=502$/);
  assert.equal(requests[2].options.headers['If-None-Match'], 'same');
  assert.equal(state.assistantThreadRows().at(0).key, 'e103');
  assert.equal(state.assistantThreadRows().at(-2).event.result, 'ok');
  assert.equal(state.assistantToolExpanded(last.event, 502), true);
  await state._loadAssistantActivity();
  assert.match(requests[3].url, /activity\?after=504$/);
  assert.equal(requests[3].options.headers['If-None-Match'], 'next');
  await state._loadAssistantActivity();
  assert.equal(state.assistantEvents.length, 403);
  assert.equal(state.assistantThreadRows().at(-1).key, 'e502');
  await state._loadAssistantActivity();
  assert.equal(state.assistantHiddenRows(), 0);
  assert.equal(state.assistantThreadRows().at(-1).key, 'e11');
  assert.equal(state._assistantCursor, 12);
});

test('a failed expansion keeps the old window and validator; a retired retry cannot replace the next chat', async () => {
  const { state } = fixture();
  state._mergeAssistantActivity({ offset: 300, tape: { events: events(200) } });
  state._assistantETag = 'good';
  const held = state.assistantEvents;
  state._assistantFetch = async () => { throw Error('offline'); };
  await state.assistantLoadEarlier();
  assert.equal(state.assistantEvents, held);
  assert.equal(state.assistantWindow, 200);
  assert.equal(state._assistantETag, 'good');
  assert.equal(state.assistantReadError, 'offline');
  let release, retry;
  state._assistantFetch = (url, options) => new Promise(resolve => { release = resolve; retry = { url, options }; });
  const loading = state.assistantRetryActivity();
  assert.match(retry.url, /limit=400/);
  state._assistantAdopt({ id: 'replacement' }, []);
  state.assistantEvents = [];
  release(response({ offset: 100, tape: { events: events(400) } }, 'stale'));
  await loading;
  assert.equal(retry.options.signal.aborted, true);
  assert.equal(state.assistantEvents.length, 0);
  assert.equal(state.assistantWindow, 200);
  assert.equal(state._assistantETag, '');
});

test('a distant first unread event loads before the divider and read acknowledgement', async () => {
  const { state, ticks, scroll } = fixture();
  const tape = events(500);
  const requests = [];
  scroll.querySelector = () => ({ getBoundingClientRect: () => ({ top: 150 }) });
  scroll.getBoundingClientRect = () => ({ top: 10 });
  state.assistantLoadThreads = () => {};
  state._assistantFetch = async (url, options) => {
    requests.push({ url, options });
    if (options.method === 'PATCH') return response({});
    const offset = requests.length === 1 ? 300 : 80;
    return response({ offset, tape: { events: tape.slice(offset) }, first_unread: 'e80', unread: 2, read_through: 'at-' + offset });
  };
  await state._loadAssistantActivity();
  assert.deepEqual(requests.map(r => r.url.split('/').at(-1)), ['activity?limit=200&after=0', 'activity?limit=420&after=0', 'read']);
  assert.equal(JSON.parse(requests[2].options.body).read_through, 'at-80');
  assert.equal(state.assistantNewDivider.key, 'e80');
  assert.equal(state.assistantThreadRows()[0].key, 'e80');
  assert.equal(state._assistantJumpPage, 1);
  for (const tick of ticks) tick();
  assert.equal(scroll.scrollTop, 228);
});

for (const target of ['run', 'turn']) {
  test(`bot chat restores an older ${target} and keeps turns interleaved across a timestamp-free tail`, async () => {
    const { state } = fixture('scout');
    const at = n => new Date(n * 1000).toISOString();
    const tape = events(500);
    tape[0].time = at(2);
    tape[1].time = at(5);
    const messages = [{ n: 1, at: at(1) }, { n: 2, at: at(4) }, { n: 3, at: at(9) }];
    const runs = [{ automation_id: 'daily', n: 1, at: at(3) }];
    const requests = [];
    state._assistantFetch = async (url, options) => {
      requests.push(url);
      if (options.method === 'PATCH') return response({});
      const first = requests.length === 1;
      return response({ messages, runs, offset: first ? 300 : 0, prior_time: first ? at(5) : undefined,
        tape: { events: first ? tape.slice(300) : tape },
        ...(target === 'run' && { unread: 1, first_unread: 'rdaily:1', read_through: 'receipt' }) });
    };
    await state._loadAssistantActivity();
    if (target === 'turn') {
      assert.equal(state.assistantThreadRows().at(-2).turn, 2);
      assert.equal(state.assistantThreadRows().at(-1).msg.n, 3);
      state.assistantBotFocusTurn(1);
      await state._loadAssistantActivity();
    }
    assert.equal(requests[0], '/api/bots/scout/chat/activity?limit=200&after=0');
    assert.match(requests[1], /limit=500&after=0$/);
    const keys = plain(state.assistantThreadRows()).map(row => row.key);
    if (target === 'run') {
      assert.equal(state.assistantNewDivider.key, 'rdaily:1');
      assert.equal(requests[2], '/api/bots/scout/chat/read');
      assert.deepEqual(keys.slice(0, 3), ['rdaily:1', 'm2-1', 'e1']);
    } else assert.deepEqual(keys.slice(0, 5), ['m1-0', 'e0', 'rdaily:1', 'm2-1', 'e1']);
    assert.equal(keys.at(-1), 'm3-2');
  });
}

for (const messageCount of [0, 1200]) {
  test(`initial snapshot stays at 200 rows after a scrolled-up previous thread (${messageCount} messages)`, () => {
    const { state } = fixture();
    state.assistantEvents = events(700);
    state.assistantWindow = 600;
    state._assistantActivityLoaded = true;
    state._assistantAdopt({ id: 'new', running: false }, Array.from({ length: messageCount }, (_, i) => ({ n: i + 1, text: 'message' })));
    state.assistantEvents = [];
    state._mergeAssistantActivity({ tape: { events: events(3000) } });
    assert.equal(state.assistantThreadRows().length, 200);
    assert.equal(state.assistantHiddenRows(), 2800 + messageCount);
    assert.equal(state._assistantCursor, 3000);
    assert.equal(state.assistantEvents.length, 3000);
    assert.equal(state.assistantMessages.length, messageCount);
    assert.equal(state.assistantThreadRows().at(-1).key, 'e2999');
  });
}

test('timed interleaving groups untimed events and leaves an optimistic turn after the recorded tape', () => {
  const { state } = fixture();
  state.assistantMessages = [
    { n: 1, text: 'one', at: '2026-01-01T10:00:00Z' },
    { n: 2, text: 'two', at: '2026-01-01T11:00:00Z' },
    { n: 3, text: 'pending', at: '2026-01-01T12:00:00Z' },
  ];
  state.assistantEvents = [
    { kind: 'text', time: '2026-01-01T10:01:00Z' },
    { kind: 'tool' },
    { kind: 'text', time: '2026-01-01T11:01:00Z' },
  ];
  assert.deepEqual(plain(state.assistantThreadRows()).map(r => r.key), ['m1-0', 'e0', 'e1', 'm2-1', 'e2', 'm3-2']);
  const messages = state.assistantMessages;
  state._mergeAssistantActivity({ offset: 3, messages: messages.slice(0, 2), partial: 'stream text' });
  assert.equal(state.assistantMessages, messages);
  const rows = state.assistantThreadRows();
  state._assistantAdoptPartial({ partial: 'longer stream text' });
  assert.equal(state.assistantThreadRows(), rows);
});

test('partial-only polls retain history identity even when the daemon rewinds an unchanged tool suffix', () => {
  const { state } = fixture();
  const tape = events(1000);
  tape.push({ kind: 'tool', id: 'pending', usage: { input: 12, output: 2 }, result: '' });
  state._mergeAssistantActivity({ tape: { events: tape } });
  const array = state.assistantEvents;
  const rows = state.assistantThreadRows();
  for (const partial of ['a', 'ab', 'abc']) {
    state._mergeAssistantActivity({ offset: 1000, tape: { events: plain(tape.slice(1000)) }, partial });
    assert.equal(state.assistantEvents, array);
    assert.equal(state.assistantThreadRows(), rows);
  }
  state.toggleAssistantTool(tape[1000], 1000);
  state._mergeAssistantActivity({ offset: 1000, tape: { events: [{ ...tape[1000], result: 'done' }] } });
  assert.notEqual(state.assistantEvents, array);
  assert.equal(state.assistantToolExpanded(state.assistantEvents[1000], 1000), true);
  assert.equal(state.assistantThreadRows().at(-1).key, 'e1000');
  const settled = state.assistantEvents;
  state._mergeAssistantActivity({ offset: 1000, tape: { events: [{ ...tape[1000], result: 'done', usage: { input: 12, output: 3 } }] } });
  assert.notEqual(state.assistantEvents, settled);
});

test('long chats reuse unchanged pages and rows on append, rewind and Load earlier', () => {
  const { state } = fixture();
  state.assistantWindow = 1200;
  const tape = events(1433);
  state._mergeAssistantActivity({ tape: { events: tape } });
  const first = state.assistantThreadPages();
  assert.ok(first.every(page => page.virtual));
  assert.deepEqual(first.flatMap(page => page.items), state.assistantThreadRows());
  state._mergeAssistantActivity({ offset: tape.length, tape: { events: [{ kind: 'text', text: 'new' }] } });
  const appended = state.assistantThreadPages();
  for (const [i, page] of first.entries()) {
    if (i < first.length - 1) assert.equal(appended[i], page);
    for (const [j, row] of page.items.entries()) assert.equal(appended[i].items[j], row);
  }
  state._mergeAssistantActivity({ offset: 1432, tape: { events: [{ kind: 'text', text: 'edited' }, { kind: 'text', text: 'new' }] } });
  const updated = state.assistantThreadPages().at(-1);
  assert.equal(updated.items.at(-2).event.text, 'edited');
  assert.equal(updated.items.at(-1), appended.at(-1).items.at(-1));
  state.assistantLoadEarlier();
  assert.equal(state.assistantThreadPages().at(-1), updated);
  assert.equal(state.assistantThreadPages()[0].items[0].key, 'e33');
});

test('close fences an already queued load-earlier scroll compensation', () => {
  const { state, scroll, ticks } = fixture();
  state.assistantEvents = events(500);
  state.assistantLoadEarlier();
  state.closeAssistant();
  scroll.scrollHeight += 700;
  for (const tick of ticks) tick();
  assert.equal(scroll.scrollTop, 100);
  assert.equal(state.assistantWindow, 400);
});
