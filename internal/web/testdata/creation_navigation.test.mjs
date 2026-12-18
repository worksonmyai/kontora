import assert from 'node:assert/strict';
import test from 'node:test';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { kontoraCreate, newCreateForm } from '../ui/create.js';
import { applyPRResult, lookupPR, newPRField, prFieldView, prLookupQuery } from '../ui/pr_field.js';
import { kontoraMobile } from '../ui/mobile.js';
import { kontoraSettings } from '../ui/settings.js';
import { kontoraFilter } from '../ui/filter.js';
import { kontoraArchive } from '../ui/archive.js';
import { localScheduleText } from '../ui/format.js';
import { deferred } from './settings_fixtures.mjs';

const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
const alpine = vm.createContext({
  window: { Element: class {} },
  document: { createElement: () => ({ style: {} }), addEventListener() {} },
  MutationObserver: class { observe() {} }, queueMicrotask() {},
});
vm.runInContext(readFileSync(new URL('../static/vendor/alpinejs@3.17.6/cdn.min.js', import.meta.url), 'utf8'), alpine);

function harness({ reactive = false } = {}) {
  const state = {};
  for (const mixin of [kontoraSettings(), kontoraFilter(), kontoraMobile(), kontoraCreate()]) {
    Object.defineProperties(state, Object.getOwnPropertyDescriptors(mixin));
  }
  const hashes = [];
  Object.assign(state, {
    currentView: 'board', _navigationSeq: 0, selectedTicket: null, selectedEpic: null,
    createForm: newCreateForm(), createTouched: { pipeline: false, agent: false }, createSubmitting: false,
    configCache: { projects: [{ name: 'My project', path: '/repo', pipeline: 'build', agent: 'coder' }], agents: ['coder'] },
    tickets: [], automations: [], archiveRows: [], sheet: null, sourceFilter: 'secondary',
    closeAgentPicker() {}, _invalidateStageLogs() {}, _stopActivityPoll() {}, closeTerminal() {},
    flushEditSave() {}, closeStats() {}, closeArchive() {}, rememberDetailView() {},
    mobileResetTerminalInput() {}, closeSheet() { this.sheet = null; },
    writeHash() { hashes.push(this.currentView); },
    closeDetail() { this.selectedTicket = null; }, async closeEpic() { this.selectedEpic = null; },
    openStats() {}, openArchive() {}, async openSettings() { this.currentView = 'settings'; },
    automationsConfirmReplace: () => true, automationsLeave() {},
    settingsDirty: () => false, _settingsHasDrafts: () => false,
    projectDefaultsFor(path, epicChild) { return { pipeline: epicChild ? 'child' : this.projectForPath(path)?.pipeline || '', pipelineSource: 'pipeline' }; },
    pathBasename: path => path.split('/').at(-1),
    $nextTick: callback => callback(),
  });
  return { state: reactive ? alpine.window.Alpine.reactive(state) : state, hashes };
}

function fill(state) {
  Object.assign(state.createForm, { title: 'Keep this draft', path: '/repo', body: 'Description', branch: 'work', base_branch: 'main' });
}

for (const entry of ['route', 'mobile adapter']) {
  test(`${entry}: New is a full, guarded route and keeps the existing draft`, async () => {
    const { state } = harness();
    const enter = () => entry === 'route' ? state.gotoView('new') : state.openNewSheet();
    assert.equal(await enter(), true);
    fill(state);
    state.createForm.pipelineChoice = 'none';
    state.createTouched.agent = true;
    const form = state.createForm;
    await enter();
    assert.equal(state.createForm, form);
    state.closeCreateModal();
    await enter();
    assert.equal(state.createForm, form);
    assert.equal(state.createForm.title, 'Keep this draft');
    assert.equal(state.createForm.pipelineChoice, 'none');
    assert.equal(state.createTouched.agent, true);
    assert.equal(state.currentView, 'new');
    assert.equal(state.sheet, null);
    assert.equal(state.sourceFilter, 'secondary');
  });
}

for (const reactive of [false, true]) {
  for (const visible of [false, true]) {
    for (const result of ['success', 'http', 'network']) {
      test(`pending creation owns the draft: reactive=${reactive}, visible=${visible}, ${result}`, async () => {
        const { state } = harness({ reactive });
        await state.gotoView('new');
        fill(state);
        const form = state.createForm;
        const gate = deferred();
        let posts = 0;
        const previousFetch = globalThis.fetch;
        globalThis.fetch = async (url, options) => {
          assert.equal(url, '/api/tickets');
          assert.equal(options.method, 'POST');
          ++posts;
          await gate.promise;
          if (result === 'network') throw new Error('offline');
          return { ok: result === 'success', json: async () => ({ error: 'Rejected draft' }) };
        };
        try {
          const pending = state.submitCreateTicket();
          assert.equal(state.createSubmitting, true);
          assert.equal(state.resetCreateForm(), false);
          assert.equal(state.invalidateCreateForm(), false);
          state.closeCreateModal();
          assert.equal(state.createSubmitting, true, 'leaving must not claim cancellation');
          await state.gotoView('new');
          assert.equal(state.createForm, form);
          assert.equal(state.createForm.title, 'Keep this draft');
          assert.equal(state.createSubmitting, true);
          assert.equal(await state.submitCreateTicket(), false);
          if (!visible) await state.gotoView('stats');
          gate.resolve();
          assert.equal(await pending, result === 'success');
          assert.equal(posts, 1);
          assert.equal(state.createSubmitting, false);
          assert.equal(state._createRequest, null);
          assert.equal(state.currentView, visible ? result === 'success' ? 'board' : 'new' : 'stats');
          if (result === 'success') {
            await state.gotoView('new');
            assert.equal(state.createForm.title, '');
            assert.notEqual(state.createForm, form);
          } else {
            await state.gotoView('new');
            assert.equal(state.createForm, form);
            assert.match(state.createError, result === 'http' ? /Rejected draft/ : /result unknown.*Check the board/);
          }
          assert.equal(posts, 1, 'entry and completion never replay creation');
        } finally { globalThis.fetch = previousFetch; }
      });
    }
  }
}

test('creation stays pending through a delayed HTTP error body, even while hidden', async () => {
  const { state } = harness();
  await state.gotoView('new');
  fill(state);
  const body = deferred();
  const previousFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: false, json: () => body.promise });
  try {
    const pending = state.submitCreateTicket();
    await Promise.resolve();
    state.closeCreateModal();
    await state.gotoView('new');
    assert.equal(await state.submitCreateTicket(), false);
    assert.equal(state.createSubmitting, true);
    body.resolve({ error: 'Invalid repository' });
    assert.equal(await pending, false);
    assert.equal(state.createError, 'Invalid repository');
    assert.equal(state.createSubmitting, false);
  } finally { globalThis.fetch = previousFetch; }
});

test('a late config read cannot modify a submitted draft or rewrite a newer route', async () => {
  const { state, hashes } = harness();
  state.configCache = null;
  const config = deferred(), post = deferred();
  state.loadConfigCache = async () => {
    await config.promise;
    state.configCache = { projects: [{ name: 'Other', path: '/repo', agent: 'other', pipeline: 'other' }] };
  };
  const entry = state.gotoView('new');
  fill(state);
  state.createForm.agent = 'chosen';
  const previousFetch = globalThis.fetch;
  globalThis.fetch = async () => { await post.promise; return { ok: true }; };
  try {
    const pending = state.submitCreateTicket();
    await state.gotoView('stats');
    config.resolve();
    await entry;
    assert.equal(state.createForm.agent, 'chosen');
    assert.equal(hashes.at(-1), 'stats');
    post.resolve();
    assert.equal(await pending, true);
    assert.equal(state.currentView, 'stats');
  } finally { globalThis.fetch = previousFetch; }
});

for (const mode of ['todo', 'open', 'scheduled', 'epic', 'inherit', 'none', 'explicit', 'epic child']) {
  test(`full creation preserves ${mode} request semantics`, async () => {
    const { state } = harness();
    await state.gotoView('new');
    fill(state);
    if (mode === 'todo' || mode === 'scheduled') state.createForm.status = 'todo';
    if (mode === 'scheduled' || mode === 'epic') {
      state.setCreateScheduleMode('later');
      state.createForm.scheduled_at = '2099-09-01 09:00';
    }
    if (mode === 'epic') state.createForm.kind = 'epic';
    if (mode === 'none') state.createForm.pipelineChoice = 'none';
    if (mode === 'explicit') state.createForm.pipelineChoice = 'pipeline:custom';
    if (mode === 'epic child') {
      state.createForm.parent = 'epic-a';
      state.tickets = [{ id: 'epic-a', kind: 'epic' }];
      state.syncCreatePipeline();
      assert.equal(state.createForm.pipeline, 'child');
    }
    const writes = [];
    const preview = state.createPreviewYaml;
    const previousFetch = globalThis.fetch;
    globalThis.fetch = async (url, options) => { writes.push([url, options.method, JSON.parse(options.body)]); return { ok: true }; };
    try {
      assert.equal(await state.submitCreateTicket(), true);
      assert.equal(state.createForm.title, '', 'successful ticket and epic creation must clear the draft');
      assert.equal(writes.length, 1);
      const [url, method, body] = writes[0];
      assert.equal(url, '/api/tickets');
      assert.equal(method, 'POST');
      assert.equal(body.status, mode === 'todo' ? 'todo' : 'open');
      assert.match(preview, new RegExp('^status: ' + body.status + '$', 'm'));
      if (mode !== 'scheduled') assert.equal(body.scheduled_at, undefined);
      assert.equal(body.branch, 'work');
      assert.equal(body.base_branch, 'main');
      if (mode === 'epic') {
        assert.equal(body.kind, 'epic');
        assert.equal(body.scheduled_at, undefined);
        assert.equal(body.pipeline, undefined);
      } else if (mode === 'scheduled') assert.match(body.scheduled_at, /^2099-/);
      if (mode === 'none') assert.equal(body.pipeline, 'none');
      else if (mode === 'explicit') assert.equal(body.pipeline, 'custom');
      else assert.equal(body.pipeline, undefined, 'inheritance must not become a stored override');
      if (mode === 'epic child') assert.equal(body.parent, 'epic-a');
    } finally { globalThis.fetch = previousFetch; }
  });
}

test('New refuses an absolute schedule if it becomes due between preview and submit', async t => {
  const { state } = harness();
  await state.gotoView('new');
  fill(state);
  const deadline = new Date(2099, 0, 1, 12).getTime();
  t.mock.timers.enable({ apis: ['Date'], now: deadline - 1 });
  const fetch = t.mock.method(globalThis, 'fetch', async () => ({ ok: true }));
  state.setCreateScheduleMode('later');
  state.createForm.scheduled_at = localScheduleText(new Date(deadline));
  assert.equal(state.createBlocked(), false);
  t.mock.timers.tick(1);
  assert.equal(await state.submitCreateTicket(), false, 'a time equal to now is not future');
  assert.match(state.createError, /already passed/);
  t.mock.timers.tick(30_000);
  assert.equal(await state.submitCreateTicket(), false, 'no browser grace period for creation');
  assert.equal(fetch.mock.callCount(), 0);
  assert.equal(state.currentView, 'new');
});

test('New passes the one resolved schedule to the POST even if the clock advances', async t => {
  const { state } = harness();
  await state.gotoView('new');
  fill(state);
  const deadline = new Date(2099, 0, 1, 12);
  t.mock.timers.enable({ apis: ['Date'], now: deadline.getTime() - 1 });
  state.setCreateScheduleMode('later');
  state.createForm.scheduled_at = localScheduleText(deadline);
  state.closeAgentPicker = () => t.mock.timers.tick(60_001);
  const fetch = t.mock.method(globalThis, 'fetch', async () => ({ ok: true }));
  assert.equal(await state.submitCreateTicket(), true);
  assert.equal(fetch.mock.callCount(), 1);
  const body = JSON.parse(fetch.mock.calls[0].arguments[1].body);
  assert.equal(body.status, 'open');
  assert.equal(body.scheduled_at, deadline.toISOString().replace('.000Z', 'Z'));
});

test('New previews a delay and resolves it from submission, not from typing', async t => {
  const { state } = harness();
  await state.gotoView('new');
  fill(state);
  t.mock.timers.enable({ apis: ['Date'], now: new Date('2099-01-01T12:00:00Z') });
  state.setCreateScheduleMode('later');
  state.createForm.scheduled_at = '24h';
  assert.equal(state.createScheduleEcho().long, '24h after submission');
  assert.match(state.createPreviewYaml, /^# scheduled_at: 24h after submission$/m);
  assert.doesNotMatch(state.createPreviewYaml, /^scheduled_at:/m);
  t.mock.timers.tick(10 * 60 * 1000);
  const fetch = t.mock.method(globalThis, 'fetch', async () => ({ ok: true }));
  assert.equal(await state.submitCreateTicket(), true);
  const body = JSON.parse(fetch.mock.calls[0].arguments[1].body);
  assert.equal(body.status, 'open');
  assert.equal(body.scheduled_at, '2099-01-02T12:10:00Z');
});

test('dirty Settings blocks mobile New before draft cleanup and keeps its exact destination', async () => {
  const { state } = harness();
  state.currentView = 'settings';
  state.settingsDirty = () => true;
  state.sheet = { type: 'navigation' };
  fill(state);
  const form = state.createForm;
  assert.equal(await state.openNewSheet(), false);
  assert.equal(state.currentView, 'settings');
  assert.equal(state.settingsGuard, true);
  assert.equal(state.settingsGuardTarget, 'new');
  assert.equal(state.createForm, form);
  state.discardSettings = () => { state.settingsDirty = () => false; };
  await state.settingsGuardDiscard();
  assert.equal(state.currentView, 'new');
});

const pr = {
  url: 'https://github.com/example-org/fixture/pull/42', repo: 'example-org/fixture', number: 42, state: 'open',
  title: '<em>Untrusted GitHub text</em>', sha: '123abc4', head: 'feature/fixture', base: 'main',
  project: 'PR project', path: '/repo-from-pr',
};

function createWithTemplates() {
  const { state } = harness({ reactive: true });
  state.configCache.pipelines = ['build', 'review-pr'];
  state.configCache.pipeline_infos = [
    { name: 'review-pr', pushes: true, inputs: [
      { id: 'existing', label: 'Pull request', type: 'github_pr', required: true },
    ] },
    { name: 'build', inputs: [{ id: 'area', label: 'Area', type: 'text', required: true }] },
  ];
  state.configCache.templates = [
    { id: 'review', name: 'Review PR', pipeline: 'review-pr', title: 'Review #{{ inputs.existing.number }}',
      body: '{{inputs.existing.branch}} → {{inputs.existing.base}}\n{{inputs.scope}}\n{{inputs.existing.title}}',
      inputs: [{ id: 'scope', label: 'Scope', type: 'text', required: true }] },
    { id: 'sync', name: 'Sync PR', pipeline: 'review-pr', title: 'Sync #{{ inputs.existing.number }}',
      body: 'Pull request: {{ inputs.existing.url }}' },
  ];
  return state;
}

test('PR lookup rejects non-PR links and ignores obsolete responses even when the URL is reused', async t => {
  const field = newPRField();
  const first = deferred();
  let requests = 0;
  const fetch = t.mock.method(globalThis, 'fetch', async url => {
    assert.equal(new URL(url, 'http://127.0.0.1').searchParams.get('url'), pr.url);
    const request = ++requests;
    if (request === 1) await first.promise;
    return { json: async () => ({ status: 'found', pr: { ...pr, sha: request === 1 ? 'obsolete' : pr.sha } }) };
  });
  await lookupPR(field, 'https://github.com.example/owner/name/pull/1');
  assert.equal(field.status, 'invalid');
  assert.equal(fetch.mock.callCount(), 0);
  const link = 'www.github.com/Example-org/Fixture/pull/42/files';
  const stale = lookupPR(field, link);
  assert.equal(field.status, 'looking');
  await lookupPR(field, '');
  assert.equal(field.status, 'empty');
  await lookupPR(field, link);
  assert.equal(field.status, 'found');
  first.resolve();
  await stale;
  assert.equal(field.pr.sha, pr.sha);
});

test('PR lookup finds a pull request by branch or source ticket and requires a choice when several match', async t => {
  assert.equal(prLookupQuery('web:feature/x'), 'project=web&branch=feature%2Fx');
  assert.equal(prLookupQuery('kon-abcd', 'reference', 'kon-efgh'), 'source=kon-abcd&mode=reference&ticket=kon-efgh');
  assert.equal(prLookupQuery('https://github.com/a/b/issues/3'), '', 'a GitHub link that is not a pull request is not a branch');
  assert.equal(prLookupQuery('two words'), '');
  const queries = [];
  t.mock.method(globalThis, 'fetch', async url => {
    queries.push(new URL(url, 'http://127.0.0.1').search);
    return { json: async () => ({ status: 'ambiguous', error: '2 pull requests match. Choose one.',
      matches: [{ url: 'https://github.com/example/repo/pull/9', number: 9, state: 'open', title: 'Retry' },
        { url: 'javascript:alert(1)', number: 1 }, { url: 'https://github.com/example/repo/pull/8', number: 8, state: 'merged' }] }) };
  });
  const field = newPRField();
  await lookupPR(field, 'web:feature/x', 'kon-self');
  assert.deepEqual(queries, ['?project=web&branch=feature%2Fx&ticket=kon-self']);
  assert.equal(field.status, 'ambiguous');
  assert.deepEqual(field.matches.map(m => m.number), [9, 8], 'only GitHub pull request links can be chosen');
  assert.equal(prFieldView(field).tone, 'warn');
});

test('a reference accepts a merged fork while a checkout refuses it and reports an occupied checkout', () => {
  const merged = { url: 'https://github.com/example/repo/pull/7', repo: 'example/repo', number: 7, sha: 'a'.repeat(40),
    head: 'main', base: 'main', state: 'merged', fork: 'someone/repo', head_repo: 'someone/repo' };
  const ref = newPRField('reference');
  applyPRResult(ref, { status: 'found', pr: merged, blocker: 'ignored' });
  assert.equal(ref.status, 'found');
  assert.equal(ref.blocker, '');
  assert.equal(prFieldView(ref).state, 'merged');
  const checkout = newPRField();
  applyPRResult(checkout, { status: 'found', pr: merged });
  assert.equal(checkout.status, 'merged');
  applyPRResult(checkout, { status: 'found', pr: { ...merged, state: 'open', fork: '' }, blocker: 'Branch main is checked out at /x.' });
  assert.equal(checkout.status, 'found');
  assert.match(prFieldView(checkout).message, /checked out at \/x\. Save the ticket as a draft/);
  assert.equal(prFieldView(checkout).tone, 'warn');
});

test('full New form only sends inputs from the selected workflow and keeps manually typed fields', async t => {
  const state = createWithTemplates();
  await state.gotoView('new');
  fill(state);
  state.onCreatePathChange();
  assert.equal(state.createForm.pipeline, 'build');
  assert.equal(state.createBlockReason(), 'Enter a value for Area');
  state.createForm.textInputs[state.createInputs()[0].key] = 'frontend';
  state.createForm.pipelineChoice = 'pipeline:review-pr';
  state.onPipelineChange();
  assert.equal(state.createBlockReason(), 'Needs a pull request link');
  t.mock.method(globalThis, 'fetch', async () => ({ json: async () => ({ status: 'found', pr }) }));
  await state.changeCreatePR(state.createForm.pr, pr.url);
  assert.deepEqual(state.createRepoFields(), { path: pr.path, branch: pr.head, base_branch: pr.base });
  assert.deepEqual({ ...state.createInputsPayload() }, { existing: { url: pr.url, head: pr.sha, base: pr.base,
    expected_branch: pr.head, expected_path: pr.path } });
  await state.changeCreatePR(state.createForm.pr, '');
  assert.deepEqual(state.createRepoFields(), { path: '/repo', branch: 'work', base_branch: 'main' });
  assert.equal(state.createBlockReason(), 'Needs a pull request link');
  state.createForm.pipelineChoice = 'inherit';
  state.onPipelineChange();
  assert.deepEqual({ ...state.createInputsPayload() }, { area: 'frontend' });
});

test('template previews come from the daemon, ignore late answers and need the latest SHA, base and token', async t => {
  const state = createWithTemplates();
  state._createPreviewDelay = 0;
  const destinations = [];
  state.navigateDestination = async destination => { destinations.push(destination); };
  await state.gotoView('new');
  fill(state);
  state.createForm.status = 'todo';
  state.chooseCreateTemplate('review');
  assert.equal(state.createEffectiveStatus(), 'open', 'switching the starting point does not carry over Queued');
  const previews = [], creates = [];
  const changed = { ...pr, sha: '789def0', base: 'release' };
  const held = deferred();
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    if (url.startsWith('/api/pr-lookup?')) return { json: async () => ({ status: 'found', pr }) };
    const body = JSON.parse(opts.body);
    if (url === '/api/templates/preview') {
      previews.push(body);
      if (body.inputs.scope === 'superseded') await held.promise;
      const current = body.inputs.existing.head === changed.sha ? changed : pr;
      const warnings = body.status === 'todo' ? [`Queued tickets can start within seconds. review-pr pushes to ${current.head} on ${current.repo}#42 without asking again.`] : [];
      return { ok: true, status: 200, json: async () => ({ template: body.template, title: `Server #${current.number}`,
        body: `${body.inputs.scope ?? ''} on ${current.base}`, pipeline: 'review-pr', status: body.status, path: current.path,
        host: 'daemon-host', warnings, blockers: [], preview_token: 'token-' + previews.length }) };
    }
    assert.equal(url, '/api/templates/create');
    creates.push(body);
    if (creates.length === 1) return { ok: false, status: 409, json: async () => ({ status: 'changed', pr: changed }) };
    if (creates.length === 2) return { ok: false, status: 409, json: async () => ({ error: 'The board, configuration, inputs or target changed after the preview.' }) };
    return { ok: true, status: 201, json: async () => ({ id: 'kon-new1', status: 'todo' }) };
  });
  const lookup = state.changeCreatePR(state.createForm.pr, pr.url);
  assert.equal(state.createBlockReason(), 'Waiting for the PR lookup');
  assert.equal(await state.submitCreateTicket(), false);
  await lookup;
  assert.equal(state.createBlockReason(), 'Enter a value for Scope');
  await state.syncCreateTemplatePreview();
  assert.equal(previews.length, 0, 'no preview request before the inputs are complete');

  const scope = state.createInputs()[1].key;
  state.createForm.textInputs[scope] = 'superseded';
  const late = state.syncCreateTemplatePreview();
  assert.equal(state.createBlockReason(), 'Waiting for the preview');
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(previews.length, 1, 'the first preview request is in flight');
  state.createForm.textInputs[scope] = '{{ inputs.existing.title }}';
  await state.syncCreateTemplatePreview();
  held.resolve();
  await late;
  assert.equal(state.createTemplatePreview().body, '{{ inputs.existing.title }} on main', 'an answer to an earlier request is ignored');
  assert.deepEqual(JSON.parse(JSON.stringify(previews.at(-1))), { template: 'review', status: 'open', inputs: {
    existing: { url: pr.url, head: pr.sha, base: pr.base, expected_branch: pr.head, expected_path: pr.path },
    scope: '{{ inputs.existing.title }}' } });
  assert.equal(state.createBlockReason(), '');

  state.chooseCreateTemplate('sync');
  assert.equal(state.createForm.pr.url, pr.url);
  await state.syncCreateTemplatePreview();
  assert.equal(state.createTemplatePreview().title, 'Server #42');
  assert.match(state.createPreviewYaml, /template: sync\ninputs:\n  existing:/);
  assert.match(state.createPreviewYaml, new RegExp(`^    branch: ${pr.head}$`, 'm'));
  assert.ok(state.createPreviewYaml.endsWith(`---\n# Server #42\n\n${state.createTemplatePreview().body}\n`));
  state.createForm.status = 'todo';
  await state.syncCreateTemplatePreview();
  assert.ok(state.createQueueWarning().includes(`${pr.head} on ${pr.repo}#42`));
  assert.equal(state.createSubmitLabel(), 'Queue ticket');

  assert.equal(await state.submitCreateTicket(), false);
  assert.equal(state.createSubmitLabel(), 'Use new values and create');
  assert.equal(state.createRepoFields().base_branch, changed.base);
  assert.equal(state.createBlockReason(), 'Waiting for the preview', 'new PR values need a new preview');
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), false);
  assert.match(state.createError, /Review the new preview/);
  assert.equal(state.createBlockReason(), 'Waiting for the preview', 'a refused token asks for a new preview');
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), true);
  assert.deepEqual(destinations, [{ view: 'board', ticketId: 'kon-new1', source: 'primary' }]);
  assert.deepEqual(creates.map(body => body.inputs.existing.head), [pr.sha, changed.sha, changed.sha]);
  assert.deepEqual(creates.map(body => body.preview_token), ['token-4', 'token-5', 'token-6']);
  assert.ok(creates.every(body => body.status === 'todo' && body.template === 'sync' &&
    !['title', 'body', 'path', 'branch', 'pipeline'].some(field => Object.hasOwn(body, field))));
});

test('typed template inputs send the same request as the CLI', async () => {
  const fixture = JSON.parse(readFileSync(new URL('./template_request_parity.json', import.meta.url), 'utf8'));
  const { state } = harness({ reactive: true });
  Object.assign(state.configCache, fixture.config);
  await state.gotoView('new');
  state.chooseCreateTemplate('implement-handoff');
  state.createSetRepoField('path', '/srv/astra-l');
  const input = id => state.createInputs().find(item => item.id === id);
  assert.equal(state.createBlockReason(), 'Choose a value for Dry run');
  for (const [id, value] of Object.entries(fixture.values)) {
    if (['boolean', 'choice'].includes(input(id).type)) state.createChooseInput(input(id), String(value));
    else state.createForm.textInputs[input(id).key] = value;
  }
  assert.deepEqual(JSON.parse(JSON.stringify(state.createTemplateRequest())), fixture.request);

  state.createChooseInput(input('dry_run'), 'false');
  assert.equal(state.createInputsPayload().dry_run, false, 'a required boolean cannot be cleared');
  state.createChooseInput(input('priority'), 'high');
  assert.equal(Object.hasOwn(state.createInputsPayload(), 'priority'), false, 'choosing an optional value again clears it');
  state.createForm.textInputs[input('example').key] = '   ';
  assert.equal(Object.hasOwn(state.createInputsPayload(), 'example'), false);
  state.createForm.textInputs[input('example').key] = fixture.values.example;
  assert.match(state.createPreviewYaml, /^ {2}dry_run: false$/m);
  assert.ok(state.createPreviewYaml.includes(`  example: ${JSON.stringify(fixture.values.example)}\n`));
  assert.match(state.createInputControls, /type === 'url' \? 'url'/);
  assert.doesNotMatch(state.createInputControls, /<select\b/);
});

test('New file preview quotes frontmatter values and preserves Markdown without inventing a filename', async () => {
  const { state } = harness();
  await state.gotoView('new');
  Object.assign(state.createForm, { title: 'Update the # health check', path: '/repo: fixture # one',
    body: '## Checks\n\n- A **200** response\n', branch: ' manual ', base_branch: ' main ' });
  assert.equal(state.createPreviewYaml, `---
# id: assigned on save
kontora: true
status: open
branch: manual
base_branch: main
path: "/repo: fixture # one"
# created: assigned on save
---
# Update the # health check

## Checks

- A **200** response

`);
});

test('phone shortcuts retain the existing exact-match grammar and source identity', () => {
  const { state } = harness();
  const ticket = { id: 'same-id', source: 'secondary', path: '/repo', agent: 'coder' };
  assert.equal(state.ticketMatchesQuery(ticket, 'agent:=coder'), true);
  assert.equal(state.ticketMatchesQuery(ticket, 'agent:=code'), false);
  assert.equal(ticket.source, 'secondary');
  assert.equal(state.sourceFilter, 'secondary');
  state.tickets = [ticket];
  state.automations = [{ id: 'auto-a' }, { id: 'auto-b' }];
  state.archiveRows = [{ id: 'archived' }];
  assert.equal(state.mobileNavigationCount('board'), 1);
  assert.equal(state.mobileNavigationCount('automations'), 2);
  assert.equal(state.mobileNavigationCount('archive'), 1);
  state._settingsHasDrafts = () => true;
  assert.equal(state.mobileNavigationCount('settings'), 'Unsaved changes');
});

test('New confirms the imported tickets without changing the draft or source scope', async () => {
  const { state } = harness({ reactive: true });
  await state.openCreateModal();
  fill(state);
  const draft = state.createForm;
  const original = { ...draft };
  let sent;
  const previousFetch = globalThis.fetch;
  globalThis.fetch = async (url, options) => {
    sent = { url, options };
    return { ok: true, json: async () => ({ tickets: [{ id: 'kon-imported' }], errors: null }) };
  };
  try {
    await state.handleUpload([new File(['# Ticket'], 'ticket.MD'), new File(['skip'], 'readme.txt')]);
    assert.equal(sent.url, '/api/tickets/upload');
    assert.equal(sent.options.method, 'POST');
    assert.equal(sent.options.headers['X-Kontora-Confirm'], 'upload-tickets');
    assert.deepEqual(sent.options.body.getAll('files').map(file => file.name), ['ticket.MD']);
    assert.equal(state.createUploadReceipt, 'Imported ticket: kon-imported.');
    assert.equal(state.currentView, 'new');
    assert.equal(state.createForm, draft);
    assert.deepEqual({ ...state.createForm }, original);
    assert.equal(state.sourceFilter, 'secondary');
  } finally { globalThis.fetch = previousFetch; }
});

for (const [status, body, message] of [
  [502, undefined, 'Upload failed (HTTP 502)'],
  [502, null, 'Upload failed (HTTP 502)'],
  [502, { error: 'Upload is disabled' }, 'Upload failed (HTTP 502): Upload is disabled'],
  [502, { errors: [{ file: 'ticket.md', error: 'Invalid title' }] }, 'Upload failed (HTTP 502): ticket.md: Invalid title'],
  [201, { tickets: [{ id: 'kon-a' }, { id: 'kon-b' }], errors: [{ file: 'ticket.md', error: 'Invalid title' }] }, 'Created tickets: kon-a, kon-b. Upload errors: ticket.md: Invalid title'],
]) test(`upload reports results without resubmitting (HTTP ${status}): ${JSON.stringify(body)}`, async () => {
  const { state } = harness();
  const previousFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async () => {
    requests++;
    return { ok: status < 400, status, json: async () => {
      if (body === undefined) throw new SyntaxError('Response is not JSON');
      return body;
    } };
  };
  try {
    await state.handleUpload([new File(['# Ticket'], 'ticket.md')]);
    assert.equal(state.error, message);
    assert.equal(requests, 1);
  } finally { globalThis.fetch = previousFetch; }
});

test('an upload that finishes after leaving New confirms the import outside the draft', async () => {
  const { state } = harness();
  await state.openCreateModal();
  fill(state);
  const response = deferred();
  const previousFetch = globalThis.fetch;
  globalThis.fetch = () => response.promise;
  const receipts = [];
  state.showToast = message => receipts.push(message);
  try {
    const pending = state.handleUpload([new File(['# Ticket'], 'ticket.md')]);
    state.closeCreateModal();
    response.resolve({ ok: true, json: async () => ({ tickets: [{ id: 'kon-a' }, { id: 'kon-b' }] }) });
    await pending;
    assert.deepEqual(receipts, ['Imported tickets: kon-a, kon-b.']);
    assert.equal(state.currentView, 'board');
    assert.equal(state.createForm.title, 'Keep this draft');
    assert.equal(state.createUploadReceipt, '');
  } finally { globalThis.fetch = previousFetch; }
});

test('archive row actions keep the clicked owner, not the current selection', () => {
  const state = kontoraArchive();
  const calls = [];
  state.selectedTicket = { id: 'different-ticket' };
  state.archiveOpenRow = row => calls.push(['open', row.id]);
  state.archiveRestore = id => calls.push(['restore', id]);
  for (const action of ['restore', 'open']) {
    state.archiveRowClick({ id: 'clicked-ticket' }, { target: { closest: () => ({ getAttribute: () => action }) } });
  }
  assert.deepEqual(calls, [['restore', 'clicked-ticket'], ['open', 'clicked-ticket']]);
});

test('phone navigation markup uses the shared route, upload input, filters and settings context', () => {
  assert.doesNotMatch(html, /@click="openNewSheet\(\)"/);
  assert.doesNotMatch(html, /sheet.type\s*===\s*'new'/);
  assert.doesNotMatch(html, /submitCreateTicketMobile|onMobileCreateSchedulePicked/);
  const home = html.slice(html.indexOf('<header class="mobile-ios-home-header"'), html.indexOf('<header class="mobile-ios-column-header"'));
  assert.match(home, /<button\b[^>]*@click="mobileNavigate\('new'\)"[^>]*aria-label="New ticket"/);
  assert.match(home, /@click="sheet = \{ type: 'filters' \}"[^>]*aria-label="Filters" aria-haspopup="dialog"/);
  assert.match(html, /@click="[^"]*\$refs.uploadInput.click\(\)"[^>]*aria-label="Import \.md files"/);
  assert.match(html, /Valid files are imported immediately as Open tickets\. This form stays unchanged\./);
  assert.match(home, /x-model="searchQuery"[^>]*aria-label="Search tickets"/);
  assert.match(home, /x-text="mobileFilterSummary\(\)"/);
  const filters = html.split(`<template x-if="sheet.type === 'filters'">`)[1]?.split(`<template x-if="sheet.type === 'navigation'">`)[0];
  assert.ok(filters);
  for (const facet of ['Status', 'Project', 'Agent']) {
    assert.ok(filters.includes(`x-model="mobile${facet}Filter"`));
  }
  const nav = html.match(/<nav\b[^>]*class="mobile-bottom-nav"[^>]*>[\s\S]*?<\/nav>/)?.[0];
  assert.ok(nav);
  assert.match(nav, /@click="mobileNavigate\('board'\)"[^>]*>/);
  assert.match(nav, /@click="mobileOpenAssistant\(\)"/);
  assert.match(nav, /@click="mobileNavigate\('automations'\)"/);
  assert.match(nav, /@click="mobileNavigate\('more'\)"/);
  assert.match(nav, /x-text="globalNeedsInputCount"/);
  assert.doesNotMatch(html, /sheet.type === 'browse'/);
  assert.match(html, /mobileNavigationCount\(view.key\)/);
  assert.match(html, /settings-mobile-context[\s\S]{0,600}configCache\?\.config_path/);
  const creation = html.slice(html.indexOf('id="new-view"'), html.indexOf('id="automations-view"'));
  assert.match(creation, /fieldset :disabled="createSubmitting"/);
  assert.match(creation, /Leaving this page does not cancel the request/);
  assert.match(creation, /x-for="mode in createStartModes\(\)"/);
  assert.match(creation, /x-text="createFooterHint\(\)\.text"/);
  assert.doesNotMatch(creation, /\bCancel and return\b|<select\b/);
  assert.match(html, /@click.stop="archiveOpenRow\(row\)" class="archive-row-title/);
});

test('an optional branch input left blank keeps the path row and does not block create', async t => {
  const { state } = harness({ reactive: true });
  state.configCache.pipelines = ['branch-opt'];
  state.configCache.pipeline_infos = [
    { name: 'branch-opt', inputs: [{ id: 'target', label: 'Branch', type: 'git_branch', required: false }] },
  ];
  state.configCache.templates = [{ id: 'local', name: 'Local work', pipeline: 'branch-opt', title: 'Local work', body: 'Work.' }];
  await state.gotoView('new');
  state.chooseCreateTemplate('local');
  assert.equal(state.createTemplateNeedsPath(), true);
  assert.equal(state.createInputIssue(), '');
  assert.equal(state.createBlockReason(), 'Choose a project');
  state.createSetRepoField('path', '/repo');
  assert.equal(state.createBlockReason(), 'Waiting for the preview');
  state._createPreviewDelay = 0;
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    assert.equal(url, '/api/templates/preview');
    assert.deepEqual(JSON.parse(opts.body), { template: 'local', path: '/repo', status: 'open' });
    return { ok: true, status: 200, json: async () => ({ title: 'Local work', body: 'Work.', blockers: [], warnings: [], preview_token: 'token' }) };
  });
  await state.syncCreateTemplatePreview();
  assert.equal(state.createBlockReason(), '');
  assert.deepEqual({ ...state.createInputsPayload() }, {});

  state.editCreateBranch(state.createForm.gitBranch, 'branch', 'feature/x');
  assert.equal(state.createTemplateNeedsPath(), false, 'a typed branch owns the checkout');
  assert.equal(state.createBlockReason(), 'Choose a project for the branch');
});

test('a file input previews its digest and uploads the bytes only on creation', async t => {
  const { state } = harness({ reactive: true });
  state._createPreviewDelay = 0;
  state.navigateDestination = async () => {};
  state.configCache.pipelines = ['handoff'];
  state.configCache.pipeline_infos = [{ name: 'handoff', inputs: [{ id: 'design', label: 'Design', type: 'file', required: true }] }];
  state.configCache.templates = [{ id: 'implement-handoff', name: 'Handoff', pipeline: 'handoff', title: 'Build', body: '' }];
  await state.gotoView('new');
  state.chooseCreateTemplate('implement-handoff');
  state.createSetRepoField('path', '/repo');
  const input = state.createInputs()[0];
  assert.equal(state.createBlockReason(), 'Choose a file for Design');
  assert.match(state.createInputControls, /type="file"/);

  const bytes = new Uint8Array([0x50, 0x4b, 3, 4, 0, 0xff, 0x0d, 0x0a]);
  const file = new File([bytes], 'chat-settings.zip', { type: 'application/zip' });
  const digest = Buffer.from(await crypto.subtle.digest('SHA-256', bytes)).toString('hex');
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    requests.push(url.split('?')[0]);
    if (url.startsWith('/api/attachments?')) {
      const q = new URL(url, 'http://127.0.0.1').searchParams;
      assert.deepEqual([q.get('name'), q.get('size'), q.get('sha256')], ['chat-settings.zip', '8', digest]);
      assert.equal(opts.headers['Content-Type'], 'application/octet-stream');
      assert.deepEqual(new Uint8Array(await opts.body.arrayBuffer()), bytes);
      return { ok: true, status: 201, json: async () => ({ upload_id: 'u'.repeat(32) }) };
    }
    const body = JSON.parse(opts.body);
    if (url === '/api/templates/preview') {
      assert.deepEqual(body.inputs, { design: { name: 'chat-settings.zip', size: 8, sha256: digest } });
      return { ok: true, status: 200, json: async () => ({ title: 'Build', body: '', warnings: [], blockers: [], preview_token: 'tok' }) };
    }
    assert.equal(url, '/api/templates/create');
    assert.deepEqual(body.inputs, { design: { name: 'chat-settings.zip', size: 8, sha256: digest, upload: 'u'.repeat(32) } });
    assert.equal(body.preview_token, 'tok');
    return { ok: true, status: 201, json: async () => ({ id: 'kon-file' }) };
  });
  await state.createPickFile(input, { name: 'big.zip', size: 100 * 1024 * 1024 + 1 });
  assert.equal(state.createBlockReason(), 'big.zip is larger than the 100 MiB limit');
  const reading = state.createPickFile(input, file);
  assert.equal(state.createBlockReason(), 'Reading chat-settings.zip');
  await reading;
  assert.match(state.createFileStatus(input), /chat-settings\.zip · 8 bytes · sha256 [0-9a-f]{12}… · uploaded when you create/);
  await state.syncCreateTemplatePreview();
  assert.deepEqual(requests, ['/api/templates/preview'], 'a preview sends no bytes');
  assert.match(state.createPreviewYaml, /^ {4}type: file$/m);
  assert.equal(await state.submitCreateTicket(), true);
  assert.deepEqual(requests, ['/api/templates/preview', '/api/attachments', '/api/templates/create']);

});

test('a refused upload creates no ticket', async t => {
  const { state } = harness({ reactive: true });
  state._createPreviewDelay = 0;
  state.configCache.pipelines = ['handoff'];
  state.configCache.pipeline_infos = [{ name: 'handoff', inputs: [{ id: 'design', label: 'Design', type: 'file', required: true }] }];
  state.configCache.templates = [{ id: 'implement-handoff', name: 'Handoff', pipeline: 'handoff', title: 'Build', body: '' }];
  await state.gotoView('new');
  state.chooseCreateTemplate('implement-handoff');
  state.createSetRepoField('path', '/repo');
  await state.createPickFile(state.createInputs()[0], new File([new Uint8Array([1, 2, 3])], 'a.zip'));
  const requests = [];
  t.mock.method(globalThis, 'fetch', async url => {
    requests.push(url.split('?')[0]);
    if (url === '/api/templates/preview') return { ok: true, status: 200, json: async () => ({ title: 'Build', warnings: [], blockers: [], preview_token: 'tok' }) };
    return { ok: false, status: 400, json: async () => ({ error: 'upload has 2 bytes, expected 3' }) };
  });
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), false);
  assert.deepEqual(requests, ['/api/templates/preview', '/api/attachments']);
  assert.equal(state.createError, 'Could not upload a.zip: upload has 2 bytes, expected 3. No ticket was created.');
});

test('a failed reference recheck is shown in its own input, not the checkout field', async t => {
  const { state } = harness({ reactive: true });
  state._createPreviewDelay = 0;
  state.navigateDestination = async () => {};
  state.configCache.pipelines = ['review-pr'];
  state.configCache.pipeline_infos = [{ name: 'review-pr', inputs: [
    { id: 'existing', label: 'Pull request', type: 'github_pr', required: true },
    { id: 'upstream', label: 'Upstream', type: 'github_pr_ref', required: true },
  ] }];
  state.configCache.templates = [{ id: 'port', name: 'Port', pipeline: 'review-pr', title: 'Port', body: '' }];
  await state.gotoView('new');
  state.chooseCreateTemplate('port');
  const upstream = { ...pr, url: 'https://github.com/example-org/upstream/pull/7', number: 7, sha: 'abc1234' };
  let previews = 0;
  t.mock.method(globalThis, 'fetch', async url => {
    if (url.startsWith('/api/pr-lookup?')) {
      const found = new URL(url, 'http://127.0.0.1').searchParams.get('url') === upstream.url ? upstream : pr;
      return { json: async () => ({ status: 'found', pr: found }) };
    }
    assert.equal(url, '/api/templates/preview');
    previews++;
    return { ok: false, status: 409, json: async () => ({ status: 'changed', input: 'upstream', pr: { ...upstream, sha: 'def5678' },
      error: 'The pull request changed after lookup.' }) };
  });
  await state.changeCreatePR(state.createForm.pr, pr.url);
  const ref = state.createPRRefField(state.createInputs()[1].key);
  await state.changeCreatePRRef(ref, upstream.url);
  await state.syncCreateTemplatePreview();
  assert.equal(previews, 1);
  assert.equal(state.createForm.pr.status, 'found', 'the checkout lookup is untouched');
  assert.equal(state.createForm.pr.pr.sha, pr.sha);
  assert.equal(ref.status, 'changed');
  assert.notEqual(state.createServerPreview?.status, 'loading', 'the preview does not stay loading');
});
