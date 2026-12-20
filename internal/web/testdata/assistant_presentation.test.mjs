import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';
import { kontoraAssistant } from '../ui/assistant.js';
import { kontoraAssistantFloating } from '../ui/assistant_floating.js';
import { kontoraAssistantMarkup } from '../ui/assistant_markup.js';

const html = fs.readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
const fragments = kontoraAssistantMarkup();
const assistant = () => Object.assign(kontoraAssistant(), {
  companionEnabled: () => false,
  companionThread: () => false,
  parseFilterQuery: value => value,
  ticketMatchesQuery: (ticket, query) => ticket.title.includes(query),
});
const alpine = vm.createContext({
  window: { Element: class {} },
  document: { createElement: () => ({ style: {} }), addEventListener() {} },
  MutationObserver: class { observe() {} }, queueMicrotask() {},
});
vm.runInContext(fs.readFileSync(new URL('../static/vendor/alpinejs@3.17.6/cdn.min.js', import.meta.url), 'utf8'), alpine);
alpine.queueMicrotask = queueMicrotask;

function floatingFixture(t, initial) {
  const key = 'kontora-chat-position';
  const writes = [], captured = [];
  const globals = { innerWidth: 1280, innerHeight: 900, localStorage: {
    getItem: name => name === key ? initial : null,
    setItem(name, json) { if (name === key) writes.push(JSON.parse(json)); },
  } };
  for (const [name, value] of Object.entries(globals)) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, name);
    Object.defineProperty(globalThis, name, { configurable: true, writable: true, value });
    t.after(() => previous ? Object.defineProperty(globalThis, name, previous) : delete globalThis[name]);
  }
  const state = Object.defineProperties(assistant(), Object.getOwnPropertyDescriptors(kontoraAssistantFloating()));
  const pointer = (extra = {}) => ({ button: 0, isPrimary: true, pointerId: 1, clientX: 700, clientY: 400,
    target: { closest: () => null }, currentTarget: { setPointerCapture: id => captured.push(id) }, ...extra });
  return { state, pointer, writes, captured };
}

test('Floating Assistant clamps stored and dragged positions without rewriting the preference during viewport resize', t => {
  const { state, pointer, writes } = floatingFixture(t, '{"right":9000,"bottom":-10}');
  assert.deepEqual(state.assistantFloatingStyle(), { right: '824px', bottom: '8px' });
  globalThis.innerWidth = 800;
  state.assistantFloatingResize();
  assert.deepEqual(state.assistantFloatingStyle(), { right: '344px', bottom: '8px' });
  assert.deepEqual(writes, []);
  state.assistantFloatingPosition(pointer());
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  assert.deepEqual(writes, [], 'a click must not overwrite a saved preference');
  state.assistantFloatingPosition(pointer());
  state.assistantFloatingMove(pointer({ clientX: 730, clientY: 376 }));
  assert.deepEqual(state.assistantFloatingStyle(), { right: '314px', bottom: '32px' }, 'drag starts at the displayed position');
  assert.deepEqual(writes, []);
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  assert.deepEqual(writes, [{ right: 314, bottom: 32 }]);
});

for (const reason of ['pointercancel', 'lostpointercapture', 'collapse', 'destroy']) {
  test(`Floating Assistant discards interrupted drags on ${reason}`, t => {
    const { state, pointer, writes, captured } = floatingFixture(t, 'bad storage');
    state.assistantOpen = true;
    assert.deepEqual(state.assistantFloatingStyle(), { right: '20px', bottom: '20px' });
    for (const extra of [{ button: 2 }, { isPrimary: false }, { target: { closest: () => ({}) } }]) {
      state.assistantFloatingPosition(pointer(extra));
    }
    assert.deepEqual(captured, [], 'secondary pointers and header controls never start a drag');
    state.assistantFloatingPosition(pointer());
    state.assistantFloatingMove(pointer({ pointerId: 2, clientX: 500 }));
    assert.deepEqual(state.assistantFloatingStyle(), { right: '20px', bottom: '20px' });
    state.assistantFloatingMove(pointer({ clientX: 630, clientY: 380 }));
    assert.deepEqual(state.assistantFloatingStyle(), { right: '90px', bottom: '40px' });
    if (reason === 'collapse') state.closeAssistant();
    else if (reason === 'destroy') state.assistantDestroy();
    else state.assistantFloatingEnd(pointer({ type: reason }));
    state.assistantFloatingMove(pointer({ clientX: 600 }));
    state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
    assert.deepEqual(state.assistantFloatingStyle(), { right: '20px', bottom: '20px' });
    assert.deepEqual(writes, [], 'late events must not persist a retired drag');
    if (reason !== 'destroy') {
      state.assistantFloatingPosition(pointer({ pointerId: 2 }));
      state.assistantFloatingEnd(pointer({ type: 'lostpointercapture' }));
      state.assistantFloatingMove(pointer({ pointerId: 2, clientX: 680 }));
      state.assistantFloatingEnd(pointer({ pointerId: 2, type: 'pointerup' }));
      assert.deepEqual(writes, [{ right: 40, bottom: 20 }], 'stale cleanup must not retire a replacement drag');
    }
  });
}

const desktopTerminal = { isMobile: false, terminalOpen: true, terminalWanted: () => true, terminalStatusClearance: 100 };
for (const [name, stored, extra, launcherPos, windowPos] of [
  ['default spot', null, {}, [20, 20], [20, 20]],
  ['far corner', '{"right":9000,"bottom":9000}', {}, [1220, 840], [824, 252]],
  ['negative offsets', '{"right":-5,"bottom":-5}', {}, [8, 8], [8, 8]],
  ['high button keeps its own limit', '{"right":130,"bottom":600}', {}, [130, 600], [130, 252]],
  ['terminal minimum', null, desktopTerminal, [20, 108], [20, 20]],
  ['saved spot above the terminal minimum', '{"right":130,"bottom":600}', desktopTerminal, [130, 600], [130, 252]],
  ['terminal not wanted', null, { ...desktopTerminal, terminalWanted: () => false }, [20, 20], [20, 20]],
  ['terminal closed', null, { ...desktopTerminal, terminalOpen: false }, [20, 20], [20, 20]],
  ['unmeasured grid', null, { ...desktopTerminal, terminalStatusClearance: 0 }, [20, 20], [20, 20]],
  ['phone layout', null, { ...desktopTerminal, isMobile: true }, [20, 20], [20, 20]],
  ['viewport top wins over the terminal minimum', null, { ...desktopTerminal, terminalStatusClearance: 2000 }, [20, 840], [20, 20]],
]) {
  test(`Floating launcher clamps the shared position: ${name}`, t => {
    const { state, writes } = floatingFixture(t, stored);
    Object.assign(state, extra);
    const px = ([right, bottom]) => ({ right: right + 'px', bottom: bottom + 'px' });
    assert.deepEqual(state.assistantLauncherStyle(), px(launcherPos));
    assert.deepEqual(state.assistantFloatingStyle(), px(windowPos));
    assert.deepEqual(writes, [], 'rendering never rewrites the saved position');
  });
}

test('Floating launcher separates clicks from drags and shares the saved position with the window', t => {
  const { state, pointer, writes, captured } = floatingFixture(t, null);
  let toggles = 0;
  state.toggleAssistant = () => { toggles++; };
  const launcherDown = (extra = {}) => state.assistantFloatingPosition(pointer({ target: { closest: () => ({}) }, ...extra }), 'launcher');

  launcherDown();
  assert.deepEqual(captured, [1], 'the launcher is itself a button, so a press on it starts a drag');
  state.assistantFloatingMove(pointer({ clientX: 703 }));
  state.assistantFloatingMove(pointer({ clientX: 698, clientY: 402 }));
  assert.deepEqual(state.assistantLauncherStyle(), { right: '20px', bottom: '20px' }, 'movement under 4px is not a drag');
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  state.assistantLauncherClick({ detail: 1 });
  assert.equal(toggles, 1, 'a small movement is a click');
  assert.deepEqual(writes, []);

  launcherDown();
  state.assistantFloatingMove(pointer({ clientX: 697, clientY: 397 }));
  assert.deepEqual(state.assistantLauncherStyle(), { right: '23px', bottom: '23px' });
  state.assistantFloatingMove(pointer({ clientX: 590, clientY: 330 }));
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  state.assistantLauncherClick({ detail: 1 });
  assert.equal(toggles, 1, 'the click after a drag does not open the chat');
  assert.deepEqual(writes, [{ right: 130, bottom: 90 }]);
  assert.deepEqual(state.assistantFloatingStyle(), { right: '130px', bottom: '90px' }, 'the window opens at the button corner');
  state.assistantLauncherClick({ detail: 1 });
  assert.equal(toggles, 2, 'only the click that ends a drag is dropped');

  for (const [label, next] of [
    ['keyboard activation', () => state.assistantLauncherClick({ detail: 0 })],
    ['the next press', () => { launcherDown(); state.assistantFloatingEnd(pointer({ type: 'pointerup' })); state.assistantLauncherClick({ detail: 1 }); }],
  ]) {
    const before = toggles;
    launcherDown();
    state.assistantFloatingMove(pointer({ clientX: 680 }));
    state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
    next();
    assert.equal(toggles, before + 1, `${label} opens the chat after a drag that sent no click`);
  }

  Object.assign(state, desktopTerminal);
  writes.length = 0;
  const start = parseFloat(state.assistantLauncherStyle().bottom);
  launcherDown();
  state.assistantFloatingMove(pointer({ clientY: 400 + start }));
  assert.deepEqual(state.assistantLauncherStyle().bottom, '108px', 'a drag toward the bottom stops at the terminal limit');
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  assert.equal(writes.at(-1).bottom, 108, 'the saved bottom equals the displayed bottom');

  state.assistantFloatingPosition(pointer());
  state.assistantFloatingMove(pointer({ clientX: 600, clientY: 300 }));
  state.assistantFloatingEnd(pointer({ type: 'pointerup' }));
  const saved = writes.at(-1);
  assert.deepEqual(state.assistantLauncherStyle(), { right: saved.right + 'px', bottom: saved.bottom + 'px' }, 'a collapsed window leaves the button at its corner');
});

const press = (state, init = {}) => {
  const result = { prevented: false, stopped: false };
  state.assistantComposerKey({ key: 'Enter', preventDefault() { result.prevented = true; }, stopPropagation() { result.stopped = true; }, ...init });
  return result;
};

test('Assistant shells mount constant fragments and keep exclusive scroll hosts', () => {
  const hosts = [...html.matchAll(/x-html="(assistant\w+Markup)"/g)].map(match => match[1]);
  assert.deepEqual(hosts.sort(), [
    'assistantBotWorkspaceMarkup', 'assistantFloatingBotMarkup',
    'assistantContextMarkup', 'assistantHistoryMarkup', 'assistantTranscriptMarkup', 'assistantConfigureMarkup', 'assistantComposerMarkup',
    'assistantContextMarkup', 'assistantPageTranscriptMarkup', 'assistantPageConfigureMarkup', 'assistantHistoryMarkup', 'assistantPageComposerMarkup',
  ].sort());
  const bot = kontoraAssistant('test-bot');
  const { assistantBotWorkspaceMarkup: workspace } = bot;
  assert.equal(typeof workspace, 'string');
  assert.equal(Object.getOwnPropertyDescriptor(bot, 'assistantBotWorkspaceMarkup').get, undefined);
  for (const name of hosts.filter(name => name !== 'assistantBotWorkspaceMarkup')) {
    assert.equal(typeof fragments[name], 'string', name);
  }
  for (const descriptor of Object.values(Object.getOwnPropertyDescriptors(fragments))) assert.equal(descriptor.get, undefined);
  assert.match(html, /x-if="assistantFloatingAvailable\(\) && assistantOpen"/);
  assert.match(html, /x-if="isMobile && currentView === 'assistant'"/);
  assert.match(html, /<div\b[^>]*x-data="botAssistant\(\)"[^>]*x-html="assistantBotWorkspaceMarkup"/);
  assert.match(html, /<div\b[^>]*x-data="floatingBotAssistant\(botID\)"[^>]*x-html="assistantFloatingBotMarkup"/);
  assert.match(fragments.assistantFloatingBotMarkup, /id="floating-bot-assistant-thread"[^>]*@scroll\.passive="assistantThreadScrolled\(\)"/);
  assert.match(fragments.assistantFloatingBotMarkup, /id="floating-bot-assistant-input"[^>]*x-model="assistantDraft"/);
  assert.doesNotMatch(fragments.assistantFloatingBotMarkup, /class="bot-chat-(header|rail)\b/);
  for (const [id, name] of [['assistant-thread', 'assistantTranscriptMarkup'], ['assistant-page-thread', 'assistantPageTranscriptMarkup']]) {
    const host = html.match(new RegExp(`<div id="${id}"[^>]*>[\\s\\S]*?x-html="${name}"`))?.[0];
    assert.ok(host, id);
    assert.match(host, /@scroll\.passive="(?:if \(assistantThreadVisible\(\)\) )?assistantThreadScrolled\(\)"/);
  }
  assert.match(workspace, /<div id="bot-assistant-thread"[^>]*@scroll\.passive="assistantThreadScrolled\(\)"[^>]*>\s*<div[^>]*data-assistant-transcript>/);
  assert.match(workspace, /x-for="row in assistantThreadRows\(\)"/);
  assert.match(workspace, /<textarea\b[^>]*id="bot-assistant-input"[^>]*x-model="assistantDraft"/);
  assert.doesNotMatch(html, /x-for="row in assistantThreadRows\(\)"/);
});

for (const prefix of ['', 'Page']) {
  test(`shared ${prefix || 'desktop'} transcript restores recorded details and stable stream blocks`, () => {
    const transcript = fragments[`assistant${prefix}TranscriptMarkup`];
    for (const binding of ['row.msg.error', 'row.event.model', 'assistantEventTime(row.event)', 'assistantGate.tool', 'assistantGate.arg', 'row.event.result || row.event.summary']) {
      assert.ok(transcript.includes(binding), binding);
    }
    assert.match(transcript, /@click="toggleAssistantTool\(row.event, row.index\)"/);
    assert.match(transcript, /:aria-expanded="assistantToolExpanded\(row.event, row.index\)/);
    assert.match(transcript, /<template x-if="assistantToolExpanded\(row.event, row.index\)">/);
    assert.doesNotMatch(transcript, /x-show="assistantToolExpanded/);
    assert.match(transcript, /x-html="companionEvidenceMarkup"/);
    assert.match(transcript, /x-effect="setProse\(\$el, row.event.text\)"/);
    const empty = transcript.slice(transcript.indexOf('<template x-if="!assistantMessages.length && !assistantEvents.length">'), transcript.indexOf('<template x-for="page in assistantThreadPages()"'));
    assert.match(empty, /<template x-if="assistantEnabled\(\) && !companionThread\(\) && !assistantSecondaryContext\(\)">\s*<p class="[^"]+">What does Worker limit do, and what is mine set to\?<\/p>\s*<\/template>/);
    assert.doesNotMatch(empty, /@click|x-init|x-effect|sendAssistantMessage/);
    const partial = transcript.indexOf('x-if="assistantPartial"');
    const working = transcript.indexOf('x-if="assistantStreaming && !assistantGate"');
    assert.ok(transcript.indexOf('x-for="row in assistantThreadRows()"') < partial);
    assert.ok(partial < working);
    assert.doesNotMatch(transcript.slice(partial, working), /setProse|x-html|x-for/);
    assert.match(transcript, new RegExp(`id="assistant-${prefix ? 'page-' : ''}partial"`));
    assert.match(transcript, new RegExp(`id="assistant-${prefix ? 'page-' : ''}partial-tool"`));
    if (prefix) {
      assert.match(transcript, /<section id="assistant-page-proposal"/);
      assert.match(transcript, /aria-labelledby="assistant-page-proposal-title"/);
      assert.doesNotMatch(transcript, /approval-dock/);
    }
    assert.match(transcript, /@click="resolveAssistantGate\(true\)"/);
    assert.match(transcript, /@click="resolveAssistantGate\(false\)"/);
  });

  test(`shared ${prefix || 'desktop'} composer exposes suggestions, current autonomy and send controls`, () => {
    const composer = fragments[`assistant${prefix}ComposerMarkup`];
    for (const binding of ['assistantDraftChanged()', 'assistantComposerKey($event)', 'assistantCompositionStart()', 'assistantCompositionEnd()', 'assistantCompositionReset()', 'acceptAssistantMenu(row)', 'sendAssistantMessage()', 'stopAssistantTurn()']) {
      assert.ok(composer.includes(binding), binding);
    }
    assert.match(composer, /role="listbox"/);
    assert.match(composer, /role="option"/);
    assert.match(composer, /:aria-activedescendant=/);
    assert.match(composer, new RegExp(`id="assistant-${prefix ? 'page-' : ''}input"`));
    if (prefix) {
      assert.match(composer, /aria-describedby="assistant-page-hint"/);
      assert.match(composer, /mobileAssistantComposerHint\(\)/);
      assert.doesNotMatch(composer, /assistantAutonomyOpen/);
    } else {
      assert.match(composer, /mode.hint/);
      assert.match(composer, /assistantAgent.agent/);
    }
    const configure = fragments[`assistant${prefix}ConfigureMarkup`];
    assert.match(configure, /assistantAgent.hint/);
    assert.match(configure, /gotoView\('settings'\)/);
  });
}

test('shared history has counts and a visible delete control; context keeps all chips', () => {
  assert.match(fragments.assistantHistoryMarkup, /t.turns/);
  assert.match(fragments.assistantHistoryMarkup, /t.writes/);
  assert.match(fragments.assistantHistoryMarkup, /@click="assistantDeleteThread\(t.id\)"/);
  assert.doesNotMatch(fragments.assistantHistoryMarkup, /opacity-0|hover:opacity/);
  assert.match(fragments.assistantHistoryMarkup, /:aria-label="'Delete ' \+ t.title"/);
  assert.match(fragments.assistantContextMarkup, /x-for="chip in assistantContext"/);
  assert.match(fragments.assistantContextMarkup, /!companionThread\(\)/);
});

test('activity updates in History preserve the Chat follow state and loaded window', () => {
  const state = assistant();
  const thread = { scrollHeight: 1000, clientHeight: 100, scrollTop: 60 };
  state._assistantScrollEl = () => thread;
  state.$nextTick = run => run();
  state.assistantThreadScrolled();
  assert.equal(state._assistantStick, false);
  state._assistantActivityLoaded = true;
  state.assistantView = 'history';
  // display:none yields zero metrics. A delayed scroll event and activity read
  // must not mistake those dimensions for the user going back to the end.
  Object.assign(thread, { scrollHeight: 0, clientHeight: 0, scrollTop: 0 });
  state.assistantThreadScrolled();
  state._mergeAssistantActivity({ tape: { events: [{ kind: 'text', text: 'Arrived in History' }] } });
  assert.equal(state._assistantStick, false);
  assert.equal(state.assistantWindow, 201);
  state.assistantView = 'thread';
  Object.assign(thread, { scrollHeight: 1040, clientHeight: 100, scrollTop: 60 });
  state._assistantScrollToEnd();
  assert.equal(thread.scrollTop, 60);
});

test('recorded tool expansion survives late results and streamed text updates', () => {
  const state = assistant();
  const event = { kind: 'tool', id: 'call-1', tool: 'bash', arg: 'false', time: '2026-11-16T10:00:00Z' };
  state.assistantEvents = [event];
  state.toggleAssistantTool(event, 0);
  const keys = state.assistantThreadRows().map(row => row.key);
  state.assistantEvents = [{ ...event, result: 'command failed', is_error: true }];
  state.assistantPartial = 'Still explaining';
  assert.deepEqual(state.assistantThreadRows().map(row => row.key), keys);
  assert.equal(state.assistantToolExpanded(state.assistantEvents[0], 0), true);
  assert.equal(state.assistantToolOutcome(state.assistantEvents[0]), 'Failed');
  assert.equal(state.assistantToolOutcome({ ...event, result_state: 'ok' }), 'Succeeded');
  assert.equal(state.assistantToolOutcome({ ...event, result_state: 'unknown' }), 'Outcome unknown');
  assert.equal(state.assistantToolOutcome({ ...event, result: 'legacy output' }), 'Outcome unknown');
  assert.equal(state.assistantToolOutcome(event), 'No result recorded');
  assert.equal(state.assistantToolExpanded(event, 1), false, 'a reused ID has its own disclosure');
  assert.match(state.assistantEventTime(event), /^\d{2}:\d{2}:\d{2}$/);
  state.toggleAssistantTool(event, 0);
  assert.equal(state.assistantToolExpanded(event, 0), false);
  assert.deepEqual(kontoraAssistantMarkup(), fragments);
});

for (const init of [{ isComposing: true }, { keyCode: 229 }, { key: 'Tab', isComposing: true }, { key: 'ArrowDown', keyCode: 229 }]) {
  test(`composition does not send or select suggestions: ${JSON.stringify(init)}`, () => {
    const state = assistant();
    let sent = 0;
    state.sendAssistantMessage = () => sent++;
    for (const draft of ['a message', '/st']) {
      state.assistantDraft = draft;
      state.assistantDraftChanged();
      const before = state.assistantMenu;
      const result = press(state, init);
      assert.equal(sent, 0);
      assert.equal(result.prevented, false, 'the input method keeps its confirmation key');
      assert.equal(state.assistantMenu, before);
      assert.equal(state.assistantDraft, draft);
    }
  });
}

test('composition state covers browsers that end composition before Enter', async () => {
  const state = assistant();
  let sent = 0;
  state.sendAssistantMessage = () => sent++;
  state.assistantDraft = '/st';
  state.assistantDraftChanged();
  state.assistantCompositionStart();
  assert.equal(state.assistantMenu, null);
  state.assistantDraftChanged();
  assert.equal(state.assistantMenu, null);
  assert.equal(press(state).prevented, false);
  state.assistantCompositionEnd();
  assert.equal(press(state).prevented, false);
  assert.equal(sent, 0);
  await new Promise(resolve => setTimeout(resolve, 5));
  assert.equal(state.assistantMenu.kind, 'slash');
  press(state);
  assert.equal(sent, 0, 'the first ordinary Enter chooses a suggestion');
  assert.equal(state.assistantMenu, null);
  press(state);
  assert.equal(sent, 1, 'the next ordinary Enter sends');
  state.assistantCompositionStart();
  state.assistantCompositionEnd();
  state.assistantCompositionReset();
  assert.equal(state._assistantCompositionTimer, null);
  assert.equal(state._assistantComposing, false);
  assert.equal(state._assistantCompositionEnding, false);
});

test('suggestion navigation, selection, dismissal and sending stay distinct', () => {
  const state = assistant();
  let sent = 0;
  state.sendAssistantMessage = () => sent++;
  state.assistantDraft = '/st';
  state.assistantDraftChanged();
  assert.equal(press(state, { shiftKey: true }).prevented, false);
  assert.equal(state.assistantDraft, '/st', 'Shift+Enter is not suggestion selection');
  press(state, { key: 'ArrowDown' });
  assert.equal(state.assistantMenu.index, 1);
  press(state, { key: 'ArrowUp' });
  assert.equal(state.assistantMenu.index, 0);
  press(state, { key: 'Tab' });
  assert.match(state.assistantDraft, /running right now/);
  assert.equal(sent, 0);
  state.tickets = [{ id: 'kon-test', title: 'find me' }];
  state.assistantDraft = 'Inspect @find';
  state.assistantDraftChanged();
  state.acceptAssistantMenu(state.assistantMenu.rows[0]);
  assert.equal(state.assistantDraft, 'Inspect @kon-test ');
  assert.equal(sent, 0);
  state.assistantDraft = '/st';
  state.assistantDraftChanged();
  assert.deepEqual(press(state, { key: 'Escape' }), { prevented: true, stopped: true });
  assert.equal(state.assistantMenu, null);
  press(state);
  assert.equal(sent, 1);
});

test('launch labels summarize approval, work and unread Inbox without mutations', () => {
  const state = assistant();
  assert.equal(state.assistantLaunchLabel(), '');
  assert.equal(state.assistantLaunchHint(), 'Open Assistant');
  state.companionEnabled = () => true;
  state.companionSnapshot = { items: [{ read: true }, { read: false }, { read: false, active: false }] };
  assert.equal(state.assistantLaunchLabel(), 'Inbox 2');
  assert.equal(state.assistantLaunchHint(), 'Assistant: Inbox 2 unread');
  state.assistantStreaming = true;
  assert.equal(state.assistantLaunchLabel(), 'Working');
  state.assistantGate = { id: 'gate-1', tool: 'bash' };
  assert.equal(state.assistantLaunchLabel(), 'Approval');
  assert.equal(state.assistantLaunchHint(), 'Assistant: waiting for your approval');
  assert.equal(state.assistantOpen, false);
  assert.equal(state.assistantThread, null);
  state.assistantGate = null;
  state.assistantStreaming = false;
  state.companionEnabled = () => false;
  assert.equal(state.assistantLaunchLabel(), '', 'disabled Inbox does not leak stale counts');
});

test('closing the Assistant leaves the draft, approval and server turn intact', () => {
  const state = assistant();
  state.assistantOpen = true;
  state.assistantStreaming = true;
  state.assistantThread = { id: 'thread-1', running: true };
  state.assistantGate = { id: 'gate-1', tool: 'bash' };
  state.assistantDraft = 'Keep this draft';
  state._assistantFetch = () => assert.fail('closing must not send a stop or approval request');
  state.closeAssistant();
  state._stopAssistantPoll();
  assert.equal(state.assistantOpen, false);
  assert.equal(state.assistantStreaming, true);
  assert.equal(state.assistantThread.running, true);
  assert.equal(state.assistantGate.id, 'gate-1');
  assert.equal(state.assistantDraft, 'Keep this draft');
});

test('touch suggestion selection returns focus to the existing composer', () => {
  const state = assistant();
  state.isMobile = true;
  state.assistantDraft = '/st';
  state.assistantDraftChanged();
  state.$nextTick = fn => fn();
  const original = globalThis.document;
  let focused = '';
  globalThis.document = { getElementById: id => ({ focus() { focused = id; } }) };
  try {
    state.acceptAssistantMenu(state.assistantMenu.rows[0]);
    assert.equal(focused, 'assistant-page-input');
  } finally {
    if (original === undefined) delete globalThis.document;
    else globalThis.document = original;
  }
});

for (const isMobile of [true, false]) {
  for (const ending of [false, true]) {
    test(`breakpoint resets ${ending ? 'ending' : 'active'} composition without blur from ${isMobile ? 'phone' : 'desktop'}`, async t => {
      const state = alpine.window.Alpine.reactive(assistant());
      const watches = [];
      state.$watch = (key, callback) => {
        const stop = alpine.window.Alpine.watch(() => state[key], callback);
        watches.push(stop);
        return stop;
      };
      t.after(() => {
        watches.forEach(stop => stop());
        state.assistantCompositionReset();
      });
      state.isMobile = isMobile;
      let finishConfig;
      state._assistantRefreshConfig = () => new Promise(resolve => { finishConfig = resolve; });
      const init = state.initAssistant();
      let sent = 0;
      state.sendAssistantMessage = () => sent++;
      state.assistantDraft = '/st';
      state.assistantCompositionStart();
      if (ending) state.assistantCompositionEnd();
      assert.equal(press(state).prevented, false);
      // Alpine can remove the outgoing blur handler before the textarea loses focus.
      state.isMobile = !isMobile;
      await new Promise(resolve => queueMicrotask(resolve));
      assert.equal(state._assistantComposing, false);
      assert.equal(state._assistantCompositionEnding, false);
      assert.equal(state._assistantCompositionTimer, null);
      assert.equal(state.assistantDraft, '/st');
      assert.equal(sent, 0, 'replacing a composer never sends');
      state.assistantDraftChanged();
      assert.equal(state.assistantMenu?.kind, 'slash');
      assert.equal(press(state).prevented, true);
      assert.equal(sent, 0, 'ordinary Enter selects the suggestion');
      assert.equal(press(state).prevented, true);
      assert.equal(sent, 1, 'ordinary Enter works in the replacement composer');
      finishConfig();
      await init;
    });
  }
}

function activityHarness(t) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const state = assistant();
  Object.assign(state, {
    assistantOpen: true,
    assistantStreaming: true,
    assistantThread: { id: 'thread-1', running: true },
    _assistantNoteScroll() {},
    _assistantScrollToEnd() {},
  });
  t.after(() => {
    state._appDestroyed = true;
    state._stopAssistantPoll();
    state._stopAssistantTick();
    state._assistantCloseStream();
  });
  const requests = [];
  state._assistantFetch = (path, options) => new Promise((resolve, reject) => {
    requests.push({ path, options, resolve, reject });
  });
  const flush = async () => {
    for (let i = 0; i < 8; i++) await Promise.resolve();
  };
  const reply = (request, data, etag = 'activity-1') => request.resolve({
    status: 200, headers: { get: () => etag }, json: async () => data,
  });
  return { state, requests, flush, reply };
}

for (const gateFirst of [false, true]) {
  test(`closed launch badge observes ${gateFirst ? 'approval then completion' : 'completion'} through read-only polling`, async t => {
    const { state, requests, flush, reply } = activityHarness(t);
    state.assistantDraft = 'Keep this draft';
    state.closeAssistant();
    assert.equal(state.assistantLaunchLabel(), 'Working');
    assert.notEqual(state._assistantPoll, null, 'a closed running thread still has a status poll');
    t.mock.timers.tick(1500);
    assert.equal(requests.length, 1);
    assert.match(requests[0].path, /\/thread-1\/activity\?limit=0&after=0$/);
    assert.equal(requests[0].options.method, undefined, 'status updates cannot stop or approve a turn');
    if (gateFirst) {
      reply(requests[0], { running: true, gate: { id: 'gate-1', tool: 'bash' } });
      await flush();
      assert.equal(state.assistantLaunchLabel(), 'Approval');
      assert.equal(state.assistantLaunchHint(), 'Assistant: waiting for your approval');
      assert.equal(state.assistantThread.running, true);
      t.mock.timers.tick(1500);
      assert.equal(requests.length, 2);
      assert.equal(requests[1].options.headers['If-None-Match'], 'activity-1');
    }
    reply(requests.at(-1), { running: false, gate: null, messages: [{ n: 1, text: 'Finished' }] });
    await flush();
    assert.equal(state.assistantLaunchLabel(), '');
    assert.equal(state.assistantStreaming, false);
    assert.equal(state.assistantThread.running, false);
    assert.equal(state.assistantGate, null);
    assert.equal(state.assistantMessages.length, 0, 'a status-only poll must not update the transcript');
    assert.equal(state._assistantActivityLoaded, false);
    assert.equal(state._assistantETag, '');
    assert.equal(state.assistantOpen, false);
    assert.equal(state.assistantDraft, 'Keep this draft');
    assert.equal(state._assistantPoll, null, 'settled threads do not poll forever');
    t.mock.timers.tick(15000);
    assert.equal(requests.length, gateFirst ? 2 : 1);
  });
}

for (const failure of ['304', 'network', 'json']) {
  test(`closed status poll survives ${failure}`, async t => {
    const { state, requests, flush, reply } = activityHarness(t);
    state.closeAssistant();
    t.mock.timers.tick(1500);
    assert.equal(requests.length, 1);
    if (failure === '304') requests[0].resolve({ status: 304 });
    if (failure === 'network') requests[0].reject(new Error('offline'));
    if (failure === 'json') requests[0].resolve({ status: 200, json: async () => { throw new Error('invalid JSON'); } });
    await flush();
    assert.equal(state.assistantLaunchLabel(), 'Working');
    t.mock.timers.tick(1500);
    assert.equal(requests.length, 2);
    reply(requests[1], { running: false });
    await flush();
    assert.equal(state.assistantLaunchLabel(), '');
    assert.equal(state._assistantPoll, null);
  });
}

test('closing during a slow status request does not stack polls or reopen the stream', async t => {
  const { state, requests, flush, reply } = activityHarness(t);
  const original = globalThis.EventSource;
  let streams = 0;
  globalThis.EventSource = class { constructor() { streams++; } };
  t.after(() => {
    if (original === undefined) delete globalThis.EventSource;
    else globalThis.EventSource = original;
  });
  const load = state._loadAssistantActivity();
  state.closeAssistant();
  assert.equal(requests[0].options.signal.aborted, true, 'dismissal retires the pane request');
  t.mock.timers.tick(15000);
  assert.equal(requests.length, 2, 'one fresh badge request replaces the retired pane request');
  t.mock.timers.tick(15000);
  assert.equal(requests.length, 2, 'the pending badge request prevents stacked polls');
  reply(requests[0], { running: false, gate: { id: 'stale' } });
  await load;
  assert.equal(state.assistantLaunchLabel(), 'Working', 'the retired pane response is ignored');
  reply(requests[1], { running: true, gate: { id: 'gate-1' } });
  await flush();
  assert.equal(state.assistantLaunchLabel(), 'Approval');
  t.mock.timers.tick(1500);
  assert.equal(requests.length, 3);
  reply(requests[2], { running: false });
  await flush();
  assert.equal(state.assistantLaunchLabel(), '');
  assert.equal(streams, 0, 'background status only uses activity reads');
});

test('a forced refresh after a write supersedes an older pending status read', async t => {
  const { state, requests, flush, reply } = activityHarness(t);
  state.assistantOpen = false;
  const oldLoad = state._loadAssistantActivity();
  state._armAssistantPoll(0);
  reply(requests[0], { running: false, gate: null });
  await oldLoad;
  assert.equal(state.assistantStreaming, true, 'a snapshot from before the write cannot settle the turn');
  t.mock.timers.tick(0);
  assert.equal(requests.length, 2, 'the explicit refresh cannot disappear behind an older read');
  reply(requests[1], { running: true, gate: { id: 'new-gate' } });
  await flush();
  assert.equal(state.assistantLaunchLabel(), 'Approval');
  assert.notEqual(state._assistantPoll, null);
});

for (const stage of ['response', 'body', 'error']) {
  for (const change of ['destroy', 'replace', 'reselect']) {
    test(`background ${stage} cannot update or rearm after ${change}`, async t => {
      const { state, requests, flush, reply } = activityHarness(t);
      state.assistantOpen = false;
      const load = state._loadAssistantActivity();
      let finishBody;
      if (stage === 'body') {
        requests[0].resolve({ status: 200, json: () => new Promise(resolve => { finishBody = resolve; }) });
        await flush();
      }
      let selection;
      if (change === 'destroy') state._appDestroyed = true;
      else selection = state.assistantSelectThread(change === 'reselect' ? 'thread-1' : 'thread-2', { quiet: true });
      if (stage === 'body') finishBody({ running: false, gate: { id: 'stale' } });
      else if (stage === 'error') requests[0].reject(new Error('stale failure'));
      else reply(requests[0], { running: false, gate: { id: 'stale' } });
      await load;
      assert.equal(state.assistantStreaming, true);
      assert.equal(state.assistantGate, null);
      assert.equal(state._assistantETag, '');
      assert.equal(state._assistantPoll, null);
      t.mock.timers.tick(1500);
      assert.equal(requests.length, change === 'destroy' ? 1 : 2, 'a stale request cannot schedule another owner’s poll');
      if (selection) {
        requests[1].reject(new Error('selection canceled'));
        assert.equal(await selection, false);
      }
    });
  }
}

for (const change of ['destroy', 'replace', 'reselect']) {
  test(`queued background poll cannot run after ${change}`, async t => {
    const { state, requests } = activityHarness(t);
    state.closeAssistant();
    assert.notEqual(state._assistantPoll, null);
    let selection;
    if (change === 'destroy') state._appDestroyed = true;
    else selection = state.assistantSelectThread(change === 'reselect' ? 'thread-1' : 'thread-2', { quiet: true });
    t.mock.timers.tick(1500);
    assert.equal(requests.length, change === 'destroy' ? 0 : 1, 'only the explicit selection may fetch');
    assert.equal(state._assistantPoll, null);
    if (selection) {
      requests[0].reject(new Error('selection canceled'));
      assert.equal(await selection, false);
    }
  });
}

for (const completion of ['success', 'failure']) {
  test(`selecting another thread invalidates pending background activity before selection ${completion}`, async t => {
    const { state, requests, reply } = activityHarness(t);
    state.assistantOpen = false;
    const oldLoad = state._loadAssistantActivity();
    const selection = state.assistantSelectThread('thread-2', { quiet: true });
    reply(requests[0], { running: false, gate: { id: 'stale' } });
    await oldLoad;
    assert.equal(state.assistantStreaming, true);
    assert.equal(state.assistantGate, null);
    assert.equal(state._assistantPoll, null);
    if (completion === 'failure') {
      requests[1].reject(new Error('missing thread'));
      assert.equal(await selection, false);
      assert.equal(state.assistantThread, null);
      assert.equal(state.assistantLaunchLabel(), '');
      return;
    }
    reply(requests[1], { id: 'thread-2', running: true });
    await new Promise(resolve => queueMicrotask(resolve));
    reply(requests[2], { running: false });
    assert.equal(await selection, true);
    assert.equal(state.assistantThread.id, 'thread-2');
    assert.equal(state.assistantLaunchLabel(), '');
  });
}

for (const view of ['Chat', 'History']) {
  for (const stage of ['response', 'body', 'error']) {
    test(`${view} restores running thread updates after canceling selection at ${stage}`, async t => {
      const { state, requests, flush, reply } = activityHarness(t);
      const original = globalThis.EventSource;
      const streams = [];
      globalThis.EventSource = class {
        constructor(url) { this.url = url; this.closed = false; streams.push(this); }
        addEventListener() {}
        close() { this.closed = true; }
      };
      t.after(() => {
        if (original === undefined) delete globalThis.EventSource;
        else globalThis.EventSource = original;
      });
      state.assistantView = 'history';
      let historyLoads = 0;
      state.assistantLoadThreads = () => { historyLoads++; };
      state._armAssistantPoll();
      state._assistantOpenStream();
      const selection = state.assistantSelectThread('thread-2');
      assert.equal(state._assistantPoll, null);
      assert.equal(streams[0].closed, true);
      let finishBody;
      if (stage === 'body') {
        requests[0].resolve({ json: () => new Promise(resolve => { finishBody = resolve; }) });
        await flush();
      }
      if (view === 'Chat') state.assistantShowChat();
      else state.assistantShowHistory();
      assert.equal(requests.length, 2, 'presentation immediately refreshes without waiting for the canceled selection');
      assert.match(requests[1].path, /\/thread-1\/activity\?limit=200&after=0$/);
      reply(requests[1], { running: true, partial: 'Current reply', partial_gen: 1, gate: { id: 'approval-1' } });
      await flush();
      const poll = state._assistantPoll;
      assert.notEqual(poll, null, 'the accepted refresh rearms polling');
      assert.equal(state.assistantLaunchLabel(), 'Approval');
      assert.equal(streams.length, 2);
      assert.equal(streams[1].url, '/api/assistant/threads/thread-1/stream');
      assert.equal(streams[1].closed, false);
      assert.equal(historyLoads, view === 'History' ? 1 : 0);
      if (stage === 'body') finishBody({ id: 'thread-2', running: false });
      else if (stage === 'error') requests[0].reject(new Error('stale selection'));
      else reply(requests[0], { id: 'thread-2', running: false });
      assert.equal(await selection, false);
      assert.equal(state.assistantThread.id, 'thread-1');
      assert.equal(state.assistantView, view === 'Chat' ? 'thread' : 'history');
      assert.equal(state.assistantError, null);
      assert.equal(state._assistantPoll, poll, 'stale callbacks cannot replace the recovered poll');
      assert.equal(streams.length, 2);
      t.mock.timers.tick(1500);
      assert.equal(requests.length, 3);
      reply(requests[2], { running: false, messages: [{ n: 1, text: 'Finished' }] });
      await flush();
      assert.equal(state.assistantStreaming, false);
      assert.equal(state.assistantGate, null);
      assert.equal(state.assistantMessages[0].text, 'Finished');
      assert.equal(state._assistantPoll, null);
      assert.equal(streams[1].closed, true);
    });
  }
}

test('deleting the selected thread clears approval and background polling', async t => {
  const { state, requests } = activityHarness(t);
  state.assistantGate = { id: 'gate-1' };
  state.assistantLoadThreads = () => {};
  state.closeAssistant();
  const deletion = state.assistantDeleteThread('thread-1');
  requests[0].resolve({});
  await deletion;
  t.mock.timers.tick(15000);
  assert.equal(requests.length, 1);
  assert.equal(state.assistantThread, null);
  assert.equal(state.assistantLaunchLabel(), '');
  assert.equal(state._assistantPoll, null);
});

test('a closed approval keeps polling even when running is false', async t => {
  const { state, requests, flush, reply } = activityHarness(t);
  state.assistantStreaming = false;
  state.assistantThread.running = false;
  state.assistantGate = { id: 'gate-1' };
  state.closeAssistant();
  t.mock.timers.tick(1500);
  assert.equal(requests.length, 1);
  reply(requests[0], { running: false });
  await flush();
  assert.equal(state.assistantLaunchLabel(), '');
  assert.equal(state._assistantPoll, null);
});

test('closing an idle Assistant does not start background traffic', t => {
  const { state, requests } = activityHarness(t);
  state.assistantStreaming = false;
  state.assistantThread.running = false;
  state.closeAssistant();
  t.mock.timers.tick(15000);
  assert.equal(requests.length, 0);
  assert.equal(state._assistantPoll, null);
});

test('composer accessibility references use the active exclusive shell', () => {
  const state = assistant();
  assert.equal(state.assistantComposerID('menu'), 'assistant-menu');
  state.isMobile = true;
  assert.equal(state.assistantComposerID('menu'), 'assistant-page-menu');
});
