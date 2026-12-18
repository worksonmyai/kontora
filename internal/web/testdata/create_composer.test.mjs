import assert from 'node:assert/strict';
import test from 'node:test';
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

const labels = groups => groups.map(group => [group.label, group.rows.map(row => row.id)]);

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
