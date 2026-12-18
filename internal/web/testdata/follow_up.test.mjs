import assert from 'node:assert/strict';
import test from 'node:test';
import { kontoraCreate, newCreateForm } from '../ui/create.js';
import { kontoraFollowUp, followUpDeliveryLabel, followUpDeliveryRef } from '../ui/follow_up.js';
import { collectDeliverables } from '../ui/detail_markup/deliverables.js';
import { DETAIL_FOLLOW_UP } from '../ui/detail_markup/follow_up.js';

const sha = 'a'.repeat(40);
const templates = [
  { id: 'fixup', name: 'Fix up', pipeline: 'build', inputs: [{ id: 'what', label: 'What', type: 'text', required: true }], sources: ['ticket', 'commit'], modes: ['linked', 'in_place'] },
  { id: 'draft', name: 'Draft', pipeline: 'build', inputs: [], sources: ['ticket', 'pull_request'] },
  { id: 'plain', name: 'Plain', pipeline: 'build', inputs: [] },
];

function harness() {
  const state = {};
  for (const mixin of [kontoraCreate(), kontoraFollowUp()]) Object.defineProperties(state, Object.getOwnPropertyDescriptors(mixin));
  const destinations = [], toasts = [];
  Object.assign(state, {
    currentView: 'board', _navigationSeq: 0, selectedTicket: null, selectedEpic: null, loading: false,
    createForm: newCreateForm(), createTouched: { pipeline: false, agent: false }, createSubmitting: false,
    configCache: { projects: [{ name: 'Repo', path: '/repo' }], agents: ['coder'], pipelines: [{ name: 'build', stages: ['code'], inputs: [] }], templates },
    closeAgentPicker() {}, writeHash() {}, closeDetail() { this.selectedTicket = null; }, async closeEpic() {},
    isSecondary: ticket => ticket?.source === 'secondary',
    ticketURL: (ticket, suffix = '') => '/api/tickets/' + (ticket.id || ticket) + suffix,
    showToast: message => toasts.push(message),
    navigateDestination: async destination => {
      destinations.push(destination);
      if (destination.view === 'new') return state.openCreateModal(++state._navigationSeq, destination);
    },
    projectDefaultsFor: () => ({ pipeline: '', pipelineSource: 'pipeline' }),
    $nextTick: callback => callback(),
  });
  state._createPreviewDelay = 0;
  return { state, destinations, toasts };
}

const source = { id: 'kon-src', title: 'Source', kontora: true, status: 'human_review', path: '/repo' };

test('deliveries name the run that reported them', () => {
  const rows = [{ label: 'code', historyIndex: 0, history: { run_outcome: 'complete', invocation_id: 'inv-1', outputs: { commit: { sha, subject: 'Fix' } } } },
    { label: 'code', historyIndex: 1, history: { run_outcome: 'complete', outputs: { commit: { sha: 'b'.repeat(40), subject: 'Old' } } } }];
  const [legacy, withRun] = collectDeliverables(rows);
  assert.deepEqual(followUpDeliveryRef(withRun), { kind: 'commit', invocation: 'inv-1', sha });
  assert.equal(followUpDeliveryRef(legacy), null, 'a delivery without its run cannot be verified');
  assert.equal(followUpDeliveryLabel({ kind: 'pull_request', url: 'https://github.com/acme/app/pull/7' }), 'pull request acme/app#7');
  assert.equal(followUpDeliveryLabel({ kind: 'commit', sha }), 'commit aaaaaaa');
  assert.equal(followUpDeliveryLabel(null), 'the ticket');
});

test('compatible templates are offered per source kind, never for secondary or archived tickets', () => {
  const { state } = harness();
  assert.deepEqual(state.followUpTemplates(source).map(t => t.id), ['fixup', 'draft']);
  assert.deepEqual(state.followUpTemplates(source, 'commit').map(t => t.id), ['fixup']);
  assert.deepEqual(state.followUpTemplates(source, 'pull_request').map(t => t.id), ['draft']);
  assert.deepEqual(state.followUpTemplates({ ...source, source: 'secondary' }), []);
  assert.deepEqual(state.followUpTemplates({ ...source, status: 'archived' }), []);
  assert.equal(state.followUpCanStart(source, { sha, row: { history: {} } }), false);
  assert.match(DETAIL_FOLLOW_UP, /min-h-11/, 'phone targets stay 44 px');
});

test('a follow-up previews and starts through the follow-up API without a path, status or title', async t => {
  const { state, destinations, toasts } = harness();
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    const body = JSON.parse(opts.body);
    requests.push([url, body]);
    if (url === '/api/follow-ups/preview') {
      const inPlace = body.mode === 'in_place';
      return { ok: true, status: 200, json: async () => ({ template: body.template, title: 'Fix up lint', body: 'Fix lint', pipeline: 'build', status: inPlace ? '' : 'open',
        path: '/repo', agent: 'coder', worktree: inPlace ? '/wt/kon-src' : undefined, branch: inPlace ? 'kontora/kon-src' : undefined, head: inPlace ? sha : undefined,
        warnings: [], blockers: [], preview_token: 'tok-' + body.mode }) };
    }
    if (body.mode === 'linked') return { ok: true, status: 201, json: async () => ({ mode: 'linked', id: 'kon-new', status: 'open', link_error: 'saving kon-src: disk full' }) };
    return { ok: true, status: 200, json: async () => ({ mode: 'in_place', id: 'kon-src', status: 'human_review', action: 'act-1' }) };
  });
  const rows = [{ label: 'code', historyIndex: 0, history: { run_outcome: 'complete', invocation_id: 'inv-1', outputs: { commit: { sha, subject: 'Fix' } } } }];
  await state.openFollowUp(source, collectDeliverables(rows)[0]);
  assert.equal(state.currentView, 'new');
  assert.equal(state.createForm.templateID, 'fixup', 'the only compatible template is chosen');
  assert.deepEqual(state.createFollowUpModes(), ['linked', 'in_place']);
  assert.equal(state.createTemplateNeedsPath(), false);
  const input = state.createInputs().find(item => item.id === 'what');
  state.createForm.textInputs[input.key] = 'lint';
  await state.syncCreateTemplatePreview();
  assert.equal(state.createBlockReason(), '');
  assert.equal(state.createSubmitLabel(), 'Create linked draft');
  assert.match(state.createPreviewYaml, /follow_up:\n {2}ticket: kon-src\n {2}delivery:\n {4}kind: commit\n {4}invocation: inv-1/);
  assert.equal(await state.submitCreateTicket(), true);
  const [, start] = requests.at(-1);
  assert.equal(requests.at(-1)[0], '/api/follow-ups/start');
  assert.deepEqual(start, { source: 'kon-src', mode: 'linked', template: 'fixup', delivery: { kind: 'commit', invocation: 'inv-1', sha }, inputs: { what: 'lint' }, preview_token: 'tok-linked' });
  assert.ok(['title', 'body', 'path', 'status', 'branch', 'pipeline'].every(field => !Object.hasOwn(start, field)));
  assert.match(toasts.at(-1), /Created kon-new as Draft \(Open\)\. The link is incomplete: saving kon-src: disk full/);
  assert.deepEqual(destinations.at(-1), { view: 'board', ticketId: 'kon-new', source: 'primary' });

  await state.openFollowUp(source);
  assert.equal(state.createForm.templateID, '', 'two templates fit a ticket source, so the user picks one');
  state.chooseCreateTemplate('fixup');
  state.createSetFollowUpMode('in_place');
  state.createForm.textInputs[state.createInputs().find(item => item.id === 'what').key] = 'lint';
  await state.syncCreateTemplatePreview();
  assert.equal(state.createSubmitLabel(), 'Run here');
  assert.match(state.createPreviewYaml, /^# No ticket file is created\./);
  assert.equal(state.createPreviewLines.length, 1);
  assert.equal(await state.submitCreateTicket(), true);
  assert.deepEqual(requests.at(-1), ['/api/follow-ups/start', { source: 'kon-src', mode: 'in_place', template: 'fixup', inputs: { what: 'lint' }, preview_token: 'tok-in_place' }]);
  assert.equal(toasts.at(-1), 'Started action act-1 on kon-src');

  await state.openFollowUp(source);
  state.chooseCreateTemplate('draft');
  assert.equal(state.createForm.followUp.mode, 'linked', 'a template without in_place falls back to linked');
  state.createSetFollowUpMode('in_place');
  assert.equal(state.createForm.followUp.mode, 'linked');
});

test('action controls post to the reserved action and release only after confirmation', async t => {
  const { state, toasts } = harness();
  state.reloadTicketDetail = async () => {};
  const posts = [];
  t.mock.method(globalThis, 'fetch', async (url, opts) => { posts.push([url, JSON.parse(opts.body)]); return { ok: true, json: async () => ({}) }; });
  const held = { ...source, action_run: { id: 'act-1', state: 'running', worktree: '/wt', branch: 'b', head: sha } };
  await state.followUpStopAction(held);
  assert.deepEqual(posts.at(-1), ['/api/tickets/kon-src/actions/act-1/stop', {}]);
  assert.equal(await state.followUpReleaseAction(held), false, 'a running action is stopped, not released');
  const stuck = { ...held, action_run: { ...held.action_run, state: 'recovery_required' } };
  let answer = false;
  globalThis.confirm = () => answer;
  t.after(() => { delete globalThis.confirm; });
  assert.equal(await state.followUpReleaseAction(stuck), false);
  answer = true;
  await state.followUpReleaseAction(stuck);
  assert.deepEqual(posts.at(-1), ['/api/tickets/kon-src/actions/act-1/release', { confirm_stopped: true }]);
  await state.followUpRepairLink({ id: 'kon-new', follow_up: { ticket: 'kon-src' } });
  assert.deepEqual(posts.at(-1), ['/api/tickets/kon-new/link', { related: ['kon-src'] }]);
  assert.equal(toasts.at(-1), 'Linked kon-new and kon-src');
});

test('a template default fills only fields the user has not touched', () => {
  const { state } = harness();
  state.configCache.templates = [{ id: 'scoped', name: 'Scoped', pipeline: 'build', defaults: { what: 'docs', fast: true },
    inputs: [{ id: 'what', label: 'What', type: 'text' }, { id: 'fast', label: 'Fast', type: 'boolean' }, { id: 'note', label: 'Note', type: 'text' }] }];
  state.createForm.path = '/repo';
  state.createForm.textInputs['template:scoped:note'] = 'mine';
  assert.equal(state.chooseCreateTemplate('scoped'), true);
  assert.deepEqual({ ...state.createForm.textInputs }, { 'template:scoped:note': 'mine', 'template:scoped:what': 'docs', 'template:scoped:fast': 'true' });
  state.createForm.textInputs['template:scoped:what'] = 'tests';
  state.chooseCreateTemplate('');
  state.chooseCreateTemplate('scoped');
  assert.equal(state.createForm.textInputs['template:scoped:what'], 'tests', 'a typed value is never replaced');
});

test('switching templates replaces an untouched default of the previous template', () => {
  const { state } = harness();
  const inputs = [{ id: 'scope', label: 'Scope', type: 'text' }, { id: 'level', label: 'Level', type: 'text' }];
  state.configCache.pipeline_infos = [{ name: 'shared', inputs }];
  state.configCache.templates = [
    { id: 'a', name: 'A', pipeline: 'shared', defaults: { scope: 'docs', level: 'low' } },
    { id: 'b', name: 'B', pipeline: 'shared', defaults: { scope: 'tests' } },
  ];
  state.createForm.path = '/repo';
  assert.equal(state.chooseCreateTemplate('a'), true);
  const keys = state.createInputs().map(input => input.key);
  assert.deepEqual(keys.map(key => state.createForm.textInputs[key]), ['docs', 'low']);
  state.createForm.textInputs[keys[1]] = 'high';
  assert.equal(state.chooseCreateTemplate('b'), true);
  assert.deepEqual(state.createInputs().map(input => input.key), keys, 'both templates share the workflow keys');
  assert.deepEqual(keys.map(key => state.createForm.textInputs[key]), ['tests', 'high'], "B's default replaces A's; a typed value stays");
  assert.equal(state.chooseCreateTemplate('a'), true);
  assert.equal(state.createForm.textInputs[keys[0]], 'docs');
  state.chooseCreateTemplate('');
  assert.equal(state.createForm.textInputs[keys[0]], undefined, 'a blank ticket keeps no template default');
});
