import assert from 'node:assert/strict';
import test from 'node:test';
import '../ui/index.js';
import { deferred } from './settings_fixtures.mjs';
import { kontoraCreate, newCreateForm } from '../ui/create.js';
import { kontoraCreateComposer, templateEffect } from '../ui/create_composer.js';

const prInput = { id: 'pull_request', label: 'Pull request', type: 'github_pr', required: true };
const templates = [
  { id: 'branch', name: 'Resolve branch conflicts locally', pipeline: 'resolve-branch', group: 'Branches', description: 'Merge the base. Never pushes.' },
  { id: 'link', name: 'Investigate a link', pipeline: 'investigate', group: 'Evidence', description: 'Read a Slack link and save findings.',
    inputs: [{ id: 'link', label: 'Link', type: 'url', required: true }] },
  { id: 'demo', name: 'Prepare a demo', pipeline: 'demo', group: 'Evidence', description: 'Capture a GIF of a revision.',
    inputs: [{ id: 'format', label: 'Format', type: 'choice', required: true, options: ['gif', 'mp4'] },
      { id: 'scenario', label: 'Scenario', type: 'textarea' }] },
  { id: 'fix-pr', name: 'Fix a pull request', pipeline: 'fix-pr', group: 'Pull requests', description: 'Fix review findings on an open pull request.' },
  { id: 'loose', name: 'Loose template', pipeline: 'plain', description: 'No group.' },
];

function harness() {
  const state = {};
  for (const mixin of [kontoraCreate(), kontoraCreateComposer()]) Object.defineProperties(state, Object.getOwnPropertyDescriptors(mixin));
  Object.assign(state, {
    currentView: 'new', isMobile: false, createForm: newCreateForm(), createTouched: { pipeline: false, agent: false }, createSubmitting: false,
    configCache: {
      projects: [{ name: 'kontora', path: '~/projects/kontora' }, { name: 'grafana', path: '~/projects/grafana' }],
      pipelines: ['plain', 'fix-pr'], templates,
      pipeline_infos: [
        { name: 'plain', stages: ['code'] },
        { name: 'fix-pr', stages: ['fix'], pushes: true, inputs: [prInput] },
        { name: 'resolve-branch', stages: ['merge'], inputs: [{ id: 'target', label: 'Branch', type: 'git_branch', required: true }] },
        { name: 'investigate', stages: ['read'] },
        { name: 'demo', stages: ['capture'] },
      ],
    },
    recentTemplateIDs: () => [],
    projectDefaultsFor: () => ({ pipeline: 'plain', pipelineSource: 'default_pipeline' }),
    closeAgentPicker() {}, writeHash() {}, syncCreateAgent() {},
    agentPickerPipeline() { return this.createWorkflowName(); },
    $nextTick: () => {},
  });
  return state;
}

test('workflow and agent summaries distinguish artifact nodes using the same recipe', () => {
  const state = harness();
  state.createForm.pipeline = 'plain';
  state.configCache.default_agent = 'writer';
  state.configCache.pipeline_infos[0].graph_definition = { nodes: [
    { id: 'review', type: 'agent', agent: 'reader' },
    { id: 'before', type: 'artifact', template: 'feature-review' },
    { id: 'after', type: 'artifact', template: 'feature-review', agent: 'designer' },
    { id: 'done', type: 'end' },
  ] };
  assert.equal(state.createWorkflowSummary(), 'after, before, review · 3 stages');
  assert.equal(state.createAgentSummary(), 'review: reader · before: writer · after: designer');
  const nodes = state.configCache.pipeline_infos[0].graph_definition.nodes;
  nodes[1].agent_source = 'project';
  nodes[2].agent_source = 'node';
  state.createForm.agent = 'editor';
  state.createProject = () => ({ artifact_agent: 'illustrator' });
  assert.equal(state.createAgentSummary(), 'review: editor · before: illustrator · after: designer');
  state.createProject = () => null;
  assert.match(state.createAgentSummary(), /before: requires project artifact_agent/);
});

const labels = groups => groups.map(group => [group.label, group.rows.map(row => row.id)]);

const studio = 'server-studio';
const api = '/api/servers/' + studio;
const studioConfig = {
  revision: 1, home_dir: '/home/studio', tickets_dir: '/srv/studio/tickets',
  projects: [{ name: 'Widget', path: '~/src', pipeline: 'check', agent: 'tester', notify: ['done'], notify_channels: ['chat'] }],
  agents: ['tester'], default_pipeline: 'check', pipelines: ['check'], channels: ['chat'],
  pipeline_infos: [{ name: 'check', stages: ['tests'] }],
  templates: [{ id: 'check', name: 'Check a change', pipeline: 'check' }],
};

const studioPreview = {
  title: 'Review', template: 'check', pipeline: 'check', pushes: false, status: 'open', config_revision: 1, preview_token: 'studio-preview',
};

function board() {
  globalThis.window = { innerWidth: 1280, matchMedia: () => ({ matches: false }) };
  globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
  globalThis.document = { documentElement: { dataset: {} }, getElementById: () => null };
  const state = globalThis.kontora();
  delete globalThis.document;
  Object.assign(state, {
    currentView: 'new', _createDraftActive: true, _createPreviewDelay: 0,
    configCache: { ...harness().configCache, instance_name: 'Local', default_pipeline: 'plain', agents: ['local'] },
    ticketSources: [{ id: 'folder', kind: 'folder', available: true },
      { id: 'server-linux', kind: 'server', name: 'Linux', available: true },
      { id: studio, kind: 'server', name: 'Studio', available: true }],
    $nextTick: async () => {}, writeHash() {}, showToast() {}, recomputeBoard() {},
  });
  return state;
}

test('changing machines keeps draft text but discards choices and out-of-order config replies', async t => {
  const state = board();
  const local = state.configCache;
  const linux = deferred();
  const reads = [];
  t.mock.method(globalThis, 'fetch', async url => {
    reads.push(url);
    if (url === '/api/servers/server-linux/config') return linux.promise;
    return Response.json(studioConfig);
  });
  assert.deepEqual(state.createMachines().map(m => m.id), ['primary', 'server-linux', studio]);
  Object.assign(state.createForm, { title: 'Title', body: 'Notes', path: '/repo', branch: 'local', agent: 'local', parent: 'same' });
  state.chooseCreateTemplate('demo');
  state.createTouched.agent = true;
  const pending = state.changeCreateSource('server-linux');
  assert.equal(state.createConfig(), null);
  assert.deepEqual(state.createTemplates(), []);
  assert.match(state.createBlockReason(), /Loading.*Linux/);
  await state.changeCreateSource(studio);
  linux.resolve(Response.json({ pipelines: ['linux'] }));
  await pending;
  assert.deepEqual(reads, ['/api/servers/server-linux/config', api + '/config']);
  assert.equal(state.configCache, local);
  assert.equal(state.createSource, studio);
  assert.equal(state.createForm.title, 'Title');
  assert.equal(state.createForm.body, 'Notes');
  for (const key of ['path', 'parent', 'branch', 'templateID', 'agent']) assert.equal(state.createForm[key], '', key);
  assert.deepEqual(state.createWorkflowChoices().map(c => c.value), ['inherit', 'none', 'pipeline:check']);
  assert.deepEqual(state.createProjectOptions().map(p => p.name), ['Widget']);
  assert.deepEqual(state.createTemplates().map(p => p.id), ['check']);
  state.createSetRepoField('path', '/home/studio/src');
  assert.equal(state.createForm.agent, 'tester');
  assert.equal(state.createForm.pipeline, 'check');
  assert.match(state.createPreviewYaml, /notify: \[done\]/);
  await state.changeCreateSource('primary');
  state.ticketSources = state.ticketSources.slice(0, 1);
  assert.deepEqual(state.createMachines(), []);
  assert.equal(state.createForm.pipeline, 'plain');
});

test('a server preview, file and template creation share an owner and open its ticket', async t => {
  const state = board();
  const calls = [];
  const config = { ...studioConfig, pipeline_infos: [{ name: 'check', inputs: [{ id: 'bundle', type: 'file', required: true }] }] };
  const file = new File(['payload'], 'example.txt');
  let destination;
  state.navigateDestination = value => { destination = value; };
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push(url.split('?')[0]);
    if (url.endsWith('/config')) return Response.json(config);
    if (url.endsWith('/preview')) return Response.json(studioPreview);
    if (url.includes('/attachments?')) {
      assert.equal(options.body, file);
      return Response.json({ upload_id: 'studio-file' });
    }
    const body = JSON.parse(options.body);
    assert.equal(body.preview_token, 'studio-preview');
    assert.equal(body.inputs.bundle.upload, 'studio-file');
    return Response.json({ id: 'same', source: studio });
  });
  await state.changeCreateSource(studio);
  state.createSetRepoField('path', '~/src');
  state.chooseCreateTemplate('check');
  await state.createPickFile(state.createInputs()[0], file);
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), true, state.createError);
  assert.deepEqual(calls, ['/config', '/templates/preview', '/attachments', '/templates/create'].map(path => api + path));
  assert.deepEqual(destination, { view: 'board', ticketId: 'same', source: studio });
  assert.equal(state.createSource, 'primary');
});

test('a preview from a newer revision refreshes the workflow, push label and required inputs before submission', async t => {
  const state = board();
  const next = { ...studioConfig, revision: 2, pipelines: ['publish'],
    templates: [{ ...studioConfig.templates[0], pipeline: 'publish' }],
    pipeline_infos: [{ name: 'publish', pushes: true, inputs: [{ id: 'target', type: 'text', label: 'Target', required: true }] }] };
  let reads = 0, previews = 0;
  const writes = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    if (url === api + '/config') return Response.json(++reads === 1 ? studioConfig : next);
    if (url === api + '/templates/preview') return Response.json({ ...studioPreview, config_revision: 2,
      pipeline: 'publish', pushes: true, preview_token: 'token-' + ++previews });
    writes.push(JSON.parse(options.body));
    return Response.json({ id: 'created', source: studio });
  });
  state.navigateDestination = () => {};
  await state.changeCreateSource(studio);
  state.createSetRepoField('path', '~/src');
  state.chooseCreateTemplate('check');
  assert.equal(state.createTemplateInfo(state.createTemplate()).pushes, false);
  await state.syncCreateTemplatePreview();
  assert.equal(state.createCurrentPreview(), null);
  assert.equal(state.createWorkflowName(), 'publish');
  assert.equal(state.createTemplateInfo(state.createTemplate()).pushes, true);
  assert.equal(state.createBlockReason(), 'Enter a value for Target');
  assert.equal(await state.submitCreateTicket(), false);
  state.createForm.textInputs[state.createInputs()[0].key] = 'test';
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), true, state.createError);
  assert.deepEqual(writes.map(body => body.preview_token), ['token-2']);
});

test('a token cannot confirm a different template, workflow, push policy, status or revision', async t => {
  const state = board();
  let change;
  const writes = [];
  t.mock.method(globalThis, 'fetch', async url => {
    if (url === api + '/config') return Response.json(studioConfig);
    if (url.endsWith('/preview')) return Response.json({ ...studioPreview, ...change });
    writes.push(url);
    return Response.json({ id: 'created', source: studio });
  });
  await state.changeCreateSource(studio);
  state.chooseCreateTemplate('check');
  const cases = [{ template: 'other' }, { pipeline: 'publish' }, { pushes: true }, { status: 'todo' }, { config_revision: 2 }, { config_revision: undefined }];
  for (const [i, fields] of cases.entries()) {
    change = fields;
    state.createSetRepoField('path', '/src/' + i);
    await state.syncCreateTemplatePreview();
    assert.match(state.createBlockReason(), /does not match/, JSON.stringify(change));
    assert.equal(await state.submitCreateTicket(), false);
  }
  assert.deepEqual(writes, []);
});

test('a settings change during an upload stops the create request even if the request fields did not change', async t => {
  const state = board();
  const uploading = deferred(), finish = deferred();
  let revision = 1;
  const writes = [];
  t.mock.method(globalThis, 'fetch', async url => {
    if (url.endsWith('/config')) return Response.json({ ...studioConfig, revision,
      pipeline_infos: [{ name: 'check', pushes: revision > 1, inputs: [{ id: 'bundle', type: 'file', required: true }] }] });
    if (url.endsWith('/preview')) return Response.json(studioPreview);
    if (url.includes('/attachments?')) {
      uploading.resolve();
      return finish.promise;
    }
    writes.push(url);
    return Response.json({ id: 'created', source: studio });
  });
  await state.changeCreateSource(studio);
  state.createSetRepoField('path', '~/src');
  state.chooseCreateTemplate('check');
  await state.createPickFile(state.createInputs()[0], new File(['payload'], 'example.txt'));
  await state.syncCreateTemplatePreview();
  const submitting = state.submitCreateTicket();
  await uploading.promise;
  revision++;
  await state.invalidateOwnerConfig(studio);
  finish.resolve(Response.json({ upload_id: 'studio-file' }));
  assert.equal(await submitting, false);
  assert.deepEqual(writes, []);
  assert.equal(state.createUnconfirmed, '');
  assert.match(state.createError, /Settings changed on Studio/);
  assert.equal(state.createBlockReason(), 'Waiting for the preview');
  assert.equal(state.createTemplateInfo(state.createTemplate()).pushes, true);
});

test('a preview conflict refreshes settings even when a new required input prevents another preview', async t => {
  const state = board();
  let settings = studioConfig;
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => {
    calls.push(url);
    if (url.endsWith('/config')) return Response.json(settings);
    if (url.endsWith('/preview')) return Response.json(studioPreview);
    settings = { ...studioConfig, revision: 2, pipeline_infos: [{ name: 'check', inputs: [prInput] }] };
    return Response.json({ error: 'The preview changed.' }, { status: 409 });
  });
  await state.changeCreateSource(studio);
  state.createSetRepoField('path', '~/src');
  state.chooseCreateTemplate('check');
  await state.syncCreateTemplatePreview();
  assert.equal(await state.submitCreateTicket(), false);
  assert.match(state.createError, /Review the new preview/);
  assert.equal(state.createBlockReason(), 'Needs a pull request link');
  assert.equal(state.createCurrentPreview(), null);
  assert.equal(await state.submitCreateTicket(), false);
  assert.deepEqual(calls, ['/config', '/templates/preview', '/templates/create', '/config'].map(path => api + path));
});

test('owner invalidation rejects late settings and refreshes the selected ticket and saved draft after reconnect', async t => {
  const state = board();
  const ticket = { source: studio, id: 'same', pipeline: 'check' };
  const pending = deferred();
  let reads = 0;
  t.mock.method(globalThis, 'fetch', async url => {
    assert.equal(url, api + '/config');
    if (++reads === 1) return pending.promise;
    return Response.json({ ...studioConfig, revision: reads, pipeline_infos: [{ name: 'check', inputs: reads === 2 ? [prInput] : [] }] });
  });
  const opening = state.changeCreateSource(studio);
  await state.invalidateOwnerConfig(studio);
  pending.resolve(Response.json(studioConfig));
  await opening;
  assert.equal(state.createConfig().revision, 2);
  assert.match(state.ticketRunInputBlock(ticket), /needs a pull request/);
  state.closeCreateModal();
  state.selectedTicket = ticket;
  state._ownerConfigs['server-linux'] = { revision: 8 };
  await state.invalidateOwnerConfig();
  assert.equal(state.ticketRunInputBlock(ticket), '');
  assert.equal(state.createConfig().revision, 3);
  assert.equal(state.ownerConfig({ source: 'server-linux' }), null);
  assert.equal(state.ownerConfig({ source: 'folder' }), state.configCache);
  state.ticketSources.find(row => row.id === studio).available = false;
  await state.invalidateOwnerConfig(studio);
  assert.equal(state.createConfig(), null);
  assert.equal(reads, 3);
  state.ticketSources.find(row => row.id === studio).available = true;
  await state.invalidateOwnerConfig(studio);
  assert.equal(state.createConfig().revision, 4);
});

test('the palette uses the saved draft’s templates and input hints, and filters by the ticket owner’s project', async t => {
  const state = board();
  const config = { ...studioConfig, pipeline_infos: [{ name: 'check', inputs: [prInput] }] };
  t.mock.method(globalThis, 'fetch', async () => Response.json(config));
  await state.changeCreateSource(studio);
  state.closeCreateModal();
  const rows = state._paletteTemplateRows('');
  assert.deepEqual(rows.map(row => row.templateId), ['check']);
  assert.match(rows[0].sub, /asks for a pull request/);
  const same = { id: 'same', path: '~/projects/kontora', project: 'Widget' };
  state.configCache.projects = [{ name: 'LocalRepo', path: same.path }];
  assert.equal(state._paletteMatches(same, 'project:LocalRepo'), true);
  assert.equal(state._paletteMatches({ ...same, source: 'folder' }, 'project:LocalRepo'), true);
  assert.equal(state._paletteMatches({ ...same, source: studio }, 'project:Widget'), true);
  assert.equal(state._paletteMatches({ ...same, source: studio }, 'project:LocalRepo'), false);
  assert.equal(state.ticketProjectName({ path: same.path, source: studio, project: '' }), 'kontora');
  await state.changeCreateSource('primary');
  assert.ok(state._paletteTemplateRows('').some(row => row.templateId === 'fix-pr'));
});

test('switching machines drops stale PR, reference, branch and template replies', async t => {
  const state = board();
  const stale = deferred(), previewStarted = deferred();
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => {
    if (url.endsWith('/config')) return Response.json(studioConfig);
    calls.push(url.split('?')[0]);
    if (url.endsWith('/preview')) previewStarted.resolve();
    await stale.promise;
    return Response.json({ status: 'found', pr: { head: 'old', sha: 'abc', base: 'main' }, preview_token: 'old' });
  });
  await state.changeCreateSource(studio);
  const form = state.createForm;
  state.editCreateBranch(form.gitBranch, 'project', 'Widget');
  state.editCreateBranch(form.gitBranch, 'branch', 'change');
  const lookups = [state.changeCreatePR(form.pr, 'Widget:change'), state.changeCreatePRRef(state.createPRRefField('upstream'), 'same'),
    state.changeCreateBranch(form.gitBranch)];
  state.chooseCreateTemplate('check');
  const preview = state.syncCreateTemplatePreview();
  await previewStarted.promise;
  await state.changeCreateSource('primary');
  stale.resolve();
  await Promise.all([...lookups, preview]);
  assert.deepEqual(calls, ['/pr-lookup', '/pr-lookup', '/branch-lookup', '/templates/preview'].map(path => api + path));
  assert.equal(state.createForm.pr.status, 'empty');
  assert.equal(state.createForm.gitBranch.status, 'empty');
  assert.deepEqual(Object.keys(state.createForm.refs), []);
  assert.equal(state.createServerPreview, null);
});

test('a proxy refusal before forwarding keeps the server draft immediately retryable', async t => {
  const state = board();
  let writes = 0;
  t.mock.method(globalThis, 'fetch', async url => {
    if (url.endsWith('/config')) return Response.json(studioConfig);
    if (++writes === 1) return Response.json({ error: 'Studio is offline' }, { status: 503, headers: { 'X-Kontora-Not-Sent': '1' } });
    return Response.json({ id: 'same', source: studio });
  });
  await state.changeCreateSource(studio);
  state.createForm.title = 'Retry later';
  state.createSetRepoField('path', '~/src');
  assert.equal(await state.submitCreateTicket(), false);
  assert.equal(state.createError, 'Studio is offline');
  assert.equal(state.createUnconfirmed, '');
  assert.equal(state.createForm.title, 'Retry later');
  assert.equal(await state.submitCreateTicket(), true);
  assert.equal(writes, 2);
});

for (const mode of ['network', 'gateway', 'wrong source', 'missing body']) {
  test(`unconfirmed server creation keeps the draft without replay: ${mode}`, async t => {
    const state = board();
    const writes = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      if (url.endsWith('/config')) return Response.json(studioConfig);
      writes.push([url, JSON.parse(options.body)]);
      if (mode === 'network') throw new Error('Connection lost');
      if (mode === 'gateway') return Response.json({ error: 'Peer disconnected' }, { status: 502 });
      if (mode === 'missing body') return new Response('');
      return Response.json({ source: 'primary', id: 'same' });
    });
    await state.changeCreateSource(studio);
    const form = state.createForm;
    form.title = 'Only once';
    state.createSetRepoField('path', '~/src');
    assert.equal(await state.submitCreateTicket(), false);
    state.closeCreateModal();
    await state.openCreateModal();
    await state.changeCreateSource('primary');
    assert.equal(state.createSource, studio);
    assert.equal(state.createForm, form);
    assert.match(state.createError, /unconfirmed.*Check Studio/);
    assert.equal(await state.submitCreateTicket(), false);
    assert.deepEqual(writes, [[api + '/tickets', { title: 'Only once', path: '~/src', agent: 'tester', status: 'open' }]]);
    state.confirmCreateChecked();
    assert.equal(state.createBlockReason(), '');
  });
}

test('missing or unavailable server settings never enable a local write or Markdown import', async t => {
  const state = board();
  const calls = [];
  t.mock.method(globalThis, 'fetch', async url => {
    calls.push(url);
    return Response.json({ error: 'Unavailable' }, { status: 503 });
  });
  await state.changeCreateSource(studio);
  assert.equal(state.createConfig(), null);
  assert.match(state.createBlockReason(), /Studio/);
  await state.handleUpload([new File(['test'], 'issue.md')]);
  state.ticketSources = [];
  Object.assign(state.createForm, { title: 'Blocked', path: '~/src' });
  assert.match(state.createMachineIssue(), /offline/);
  assert.equal(await state.submitCreateTicket(), false);
  assert.equal(state.createSource, studio);
  assert.deepEqual(calls, [api + '/config']);
});

test('an init response from another machine cannot open or replace a local namesake', async t => {
  const state = board();
  const local = { id: 'same', status: 'open', path: '/repo' };
  const remote = { ...local, source: studio, can_control: true };
  state.dialogFocusManaged = () => true;
  state.tickets = [local];
  state.secondaryTickets = [remote];
  const settings = deferred(), started = deferred();
  let wrong = true;
  t.mock.method(globalThis, 'fetch', async url => {
    if (url.endsWith('/config')) {
      started.resolve();
      await settings.promise;
      return Response.json(studioConfig);
    }
    return Response.json(wrong || !url.startsWith(api) ? local : remote);
  });
  await state.openInitModal(remote);
  assert.equal(state.initModal, false);
  assert.match(state.error, /selected machine/);
  wrong = false;
  const first = state.openInitModal(remote);
  await started.promise;
  await state.openInitModal(local);
  settings.resolve();
  await first;
  assert.equal(state.initModal, true);
  assert.equal(state.initForm.source, 'primary');
  assert.equal(state.initForm.pipeline, 'plain');
});

test('initialization uses the composite key and the owner’s projects, notifications and workflows', async t => {
  const state = board();
  const local = { id: 'same', status: 'open', path: '/repo' };
  const ticket = { ...local, source: studio, can_control: true, path: '/home/studio/src' };
  state.currentView = 'board';
  state.tickets = [local];
  state.secondaryTickets = [ticket];
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push([options?.method || 'GET', url]);
    if (url.endsWith('/config')) return Response.json(studioConfig);
    if (options?.method === 'POST') return Response.json({ ...ticket, status: 'todo', kontora: true });
    return Response.json(ticket);
  });
  state.dialogFocusManaged = () => true;
  await state.openInitModal(state.ticketKey(ticket));
  assert.equal(state.initModal, true, state.error);
  assert.equal(state.initForm.agent, 'tester');
  assert.equal(state.initForm.pipeline, 'check');
  assert.deepEqual(state.initStages(), ['tests']);
  assert.deepEqual(state.initForm.notify, ['done']);
  await state.refreshInitContext('same');
  assert.equal(calls.length, 2, 'a local update does not refresh its namesake');
  await state.refreshInitContext(ticket);
  assert.equal(calls.at(-1)[1], api + '/tickets/same');
  const result = await state.submitInitTicket();
  assert.equal(result?.outcome, 'success', state.initError);
  assert.deepEqual(calls.filter(([method]) => method === 'POST'), [['POST', api + '/tickets/same/init']]);
  assert.equal(local.status, 'open');
});

test('the template picker lists Blank, Recent and each group, and a search drops Recent', () => {
  const cases = [
    { name: 'no query', recent: ['fix-pr'], want: [['', ['']], ['Recent', ['fix-pr']], ['Branches', ['branch']], ['Evidence', ['link', 'demo']], ['Other', ['loose']]] },
    { name: 'search by name keeps a recent template in its group', recent: ['fix-pr'], query: 'pull', want: [['Pull requests', ['fix-pr']]] },
    { name: 'search by pipeline', query: 'investigate', want: [['Evidence', ['link']]] },
    { name: 'search by description', query: 'GIF', want: [['Evidence', ['demo']]] },
    { name: 'search by group', query: 'branches', want: [['Branches', ['branch']]] },
    { name: 'Blank matches only its name', query: 'blank', want: [['', ['']]] },
    { name: 'no match', query: 'zzz', want: [], empty: 'No template matches “zzz”.' },
    { name: 'follow-up hides Blank', followUp: true, query: 'link', want: [['Evidence', ['link']]] },
  ];
  for (const c of cases) {
    const state = harness();
    state.recentTemplateIDs = () => c.recent || [];
    if (c.followUp) state.createForm.followUp = { source: 'kon-1', mode: 'linked' };
    state.configCache.templates = c.followUp ? templates.map(t => ({ ...t, sources: ['ticket'] })) : templates;
    state.createSetPickerQuery(c.query || '');
    assert.deepEqual(labels(state.createPickerGroups()), c.want, c.name);
    assert.deepEqual(state.createPickerRows().map(row => row.index), c.want.flatMap(([, ids]) => ids).map((_, i) => i), c.name);
    assert.equal(state.createPickerEmpty(), c.empty || '', c.name);
  }
});

test('template info derives the needs badge, push flag, tile and what the user fills in', () => {
  const state = harness();
  const info = id => state.createTemplateInfo(templates.find(t => t.id === id));
  const cases = [
    { id: 'fix-pr', badge: 'PR', pushes: true, color: 'mauve', icon: 'pr', needs: ['Pull request'] },
    { id: 'branch', badge: 'branch', pushes: false, color: 'cyan', icon: 'branch', needs: ['Branch'] },
    { id: 'link', badge: 'link', pushes: false, color: 'amber', icon: 'link', needs: ['Link', 'Project'] },
    { id: 'demo', badge: 'project', pushes: false, color: 'amber', icon: 'file', needs: ['Format', 'Project'] },
    { id: 'loose', badge: 'project', pushes: false, color: 'indigo', icon: 'file', needs: ['Project'] },
  ];
  for (const c of cases) {
    const got = info(c.id);
    assert.deepEqual({ badge: got.badge, pushes: got.pushes, color: got.color, icon: got.icon, needs: got.needs.map(n => n.label) },
      { badge: c.badge, pushes: c.pushes, color: c.color, icon: c.icon, needs: c.needs }, c.id);
  }
  assert.equal(info('demo').needs[0].help, 'gif, mp4');
  assert.equal(state.createBlankInfo().pipeline, 'plain · global default');
});

test('the effect line is the sentence that says what a template does not do', () => {
  const cases = [
    { description: 'Merge the base. Never pushes.', pushes: false, want: 'Never pushes.' },
    { description: 'Read a link and save findings. Do not change code or reply.', pushes: false, want: 'Do not change code or reply.' },
    { description: 'Push only a resolved merge.', pushes: true, want: 'Its workflow can push to the remote without asking again.' },
    { description: 'Capture a GIF.', pushes: false, want: 'Its workflow does not push.' },
    { description: '', pushes: true, want: 'Its workflow can push to the remote without asking again.' },
  ];
  for (const c of cases) assert.equal(templateEffect(c.description, c.pushes), c.want, c.description);
});

test('Draft, Queue and Schedule write the status and schedule mode the form sent before', () => {
  const cases = [
    { mode: 'draft', status: 'open', scheduleMode: 'now', effective: 'open', label: 'Save draft' },
    { mode: 'queue', status: 'todo', scheduleMode: 'now', effective: 'todo', label: 'Queue ticket' },
    { mode: 'schedule', status: 'todo', scheduleMode: 'later', effective: 'open', label: 'Schedule ticket', from: 'queue' },
    { mode: 'schedule', status: 'open', scheduleMode: 'later', effective: 'open', label: 'Schedule ticket' },
    { mode: 'draft', status: 'open', scheduleMode: 'now', effective: 'open', label: 'Save draft', from: 'schedule', clearsTime: true },
  ];
  for (const c of cases) {
    const state = harness();
    let opened = '';
    state.openCreatePopover = name => { opened = name; };
    state.$nextTick = callback => callback?.();
    if (c.from) state.setCreateStartMode(c.from);
    state.createForm.scheduled_at = c.from === 'schedule' ? '24h' : '';
    state.setCreateStartMode(c.mode);
    assert.equal(state.createStartMode(), c.mode, JSON.stringify(c));
    assert.equal(state.createForm.status, c.status, JSON.stringify(c));
    assert.equal(state.createForm.scheduleMode, c.scheduleMode, JSON.stringify(c));
    assert.equal(state.createEffectiveStatus(), c.effective, JSON.stringify(c));
    assert.equal(state.createSubmitLabel(), c.label, JSON.stringify(c));
    if (c.mode === 'schedule') assert.equal(opened, 'schedule', 'a schedule without a time opens its popover');
    if (c.clearsTime) assert.equal(state.createForm.scheduled_at, '');
  }
  const state = harness();
  state.chooseCreateTemplate('demo');
  assert.deepEqual(state.createStartModes().map(mode => mode.value), ['draft', 'queue'], 'templates take no schedule');
  state.createForm.followUp = { source: 'kon-1', mode: 'linked' };
  assert.equal(state.createStartModesShown(), false);
});

test('optional inputs stay behind Add until revealed or filled, and removing one clears it', () => {
  const state = harness();
  state.chooseCreateTemplate('demo');
  const [format, scenario] = state.createInputs();
  assert.deepEqual(state.createHiddenInputs().map(input => input.id), ['scenario']);
  state.createRevealInput(scenario);
  assert.equal(state.createInputShown(scenario), true);
  state.createForm.textInputs[scenario.key] = 'Open the board';
  state.createRemoveInput(scenario);
  assert.equal(state.createInputShown(scenario), false);
  assert.equal(Object.hasOwn(state.createForm.textInputs, scenario.key), false);
  state.createForm.textInputs[scenario.key] = 'filled from a link';
  assert.equal(state.createInputShown(scenario), true, 'a value keeps an optional input on screen');
  assert.equal(state.createInputShown(format), true);
});

test('the project popover filters configured projects and offers a typed path', () => {
  const state = harness();
  const cases = [
    { query: '', want: ['kontora', 'grafana'] },
    { query: 'graf', want: ['grafana'] },
    { query: '~/projects/k', want: ['kontora', 'Use ~/projects/k'] },
    { query: '/srv/repo', want: ['Use /srv/repo'] },
    { query: '~/projects/grafana', want: ['grafana'] },
  ];
  for (const c of cases) {
    state.createSetProjectQuery(c.query);
    assert.deepEqual(state.createProjectOptions().map(option => option.name), c.want, c.query);
  }
  state.createForm.title = 'A title';
  assert.equal(state.createBlockReason(), 'Choose a project');
  assert.equal(state.createProjectPillInvalid(), true);
  state.createSetProjectQuery('/srv/repo');
  state.createUseTypedPath();
  assert.equal(state.createForm.path, '/srv/repo');
  assert.equal(state.createProjectPillValue(), '/srv/repo');
  assert.equal(state.createProjectPillInvalid(), false);
});
