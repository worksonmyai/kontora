import assert from 'node:assert/strict';
import { test } from 'node:test';
import { settingsState } from './settings_fixtures.mjs';

const raw = `# Keep this config comment
assistant: { agent: ' chat ' }
agents:
  claude:
    binary: /bin/nono
    args: [run, '--model=wrapper', --, claude, '--model=sonnet', --effort, low, --dangerously-skip-permissions, "it's two words"]
    effort: high
  ' chat ':
    binary: op
    args: [run, --, /bin/pi, --models, cycling, --model, provider/name, '--thinking=xhigh']
    failure_patterns: []
  constructor:
    binary: custom-runner
    args: [--model, custom, --effort, unused]
    failure_patterns: ['quota hit', 'quota hit']
stages: { code: {}, review: {}, inspect: {} }
pipelines:
  legacy: [{ stage: code, agent: claude }]
  inspect-pr:
    stages: [{ stage: inspect, agent: claude }]
    inputs: [{ id: pull_request, type: github_pr, label: Pull request, required: true }]
  graph:
    nodes: [{ id: review, type: agent, stage: review, agent: claude }, { id: code, type: agent, stage: code, agent: claude }]
`;
const plain = value => JSON.parse(JSON.stringify(value));
const kinds = groups => Array.from(groups, group => group.kind);

async function stateFor(text = raw, globals = {}) {
  const state = await settingsState(text, globals);
  state.assistantAutonomies = () => [{ key: 'ask', label: 'ask first' }];
  state.agentRunningCount = name => name === 'claude' ? 2 : name === 'constructor' ? 1 : 0;
  state.settingsSection = 'agents';
  return state;
}

test('agent groups, live ticket sessions, pipeline stages and chat selection are independent', async () => {
  const state = await stateFor();
  assert.deepEqual(plain(state.settingsAgentsCounts()), { all: 3, claude: 1, pi: 1, other: 1 });
  assert.deepEqual(kinds(state.settingsAgentsGroups()), ['claude', 'pi', 'other']);
  assert.equal(state.settingsAgentsSessionTotal(), 3);
  assert.equal(state.settingsDefaultAgentName(), 'claude');
  assert.equal(state.settingsConfig.assistant.agent, ' chat ');
  assert.equal(state.settingsAgentsChatCaption(), 'New chats · ask first');
  assert.deepEqual(Array.from(state.settingsAgentStages('claude')), ['code', 'inspect', 'review']);
  assert.equal(state.settingsPipelineShowsGraph('inspect-pr'), false);
  assert.equal(state.settingsPipelineSteps('inspect-pr').length, 1);
  assert.match(state.settingsAgentsStageCount('claude'), /^3 of \d+ stages$/);
  state.settingsConfig.assistant.agent = '';
  assert.equal(state.settingsAgentsChatCaption(), 'No agent for new chats');
  assert.equal(state.settingsDefaultAgentName(), 'claude');
  assert.equal((await stateFor('agents: { sole: { binary: custom } }\n')).settingsDefaultAgentName(), 'sole');
});

test('agent models and efforts use draft CLI semantics and command copy preserves argument boundaries', async () => {
  const state = await stateFor();
  assert.deepEqual(plain(state.settingsAgentsRow('claude')), { name: 'claude', kind: 'claude', model: 'sonnet', effort: 'high' });
  assert.deepEqual(plain(state.settingsAgentsRow(' chat ')), { name: ' chat ', kind: 'pi', model: 'provider/name', effort: 'xhigh' });
  assert.deepEqual(plain(state.settingsAgentsRow('constructor')), { name: 'constructor', kind: 'other', model: 'custom', effort: '' });
  const parts = state.settingsAgentsCommandParts('claude');
  assert.equal(parts[2].role, 'wrapper');
  assert.equal(parts[4].role, 'binary');
  assert.equal(parts.find(part => part.text === '--dangerously-skip-permissions').role, 'warn');
  assert.equal(state.settingsAgentsCommandText('claude'), `/bin/nono run --model=wrapper -- claude --model=sonnet --dangerously-skip-permissions 'it'"'"'s two words' --effort high`);
  state.settingsConfig.agents.claude.effort = '';
  assert.equal(state.settingsAgentsRow('claude').effort, 'low');
  state.settingsConfig.agents[' chat '].args = 'run\n--model=ignored\n--\npi\n--models\nnot-a-model\n--model=from-draft\n--thinking\nlow';
  assert.equal(state.settingsAgentsRow(' chat ').model, 'from-draft');
  assert.equal(state.settingsAgentsRow(' chat ').effort, 'low');
});

test('agent filter and reveal keep exact identities and leave the draft unchanged', async () => {
  for (const key of ['binary', 'args', 'effort', 'failure_patterns']) {
    const focus = [];
    const state = await stateFor(raw, { document: { getElementById: id => ({ focus() { focus.push(id); } }) } });
    state.settingsAgentsSetFilter('pi', 'provider/NAME');
    assert.deepEqual(kinds(state.settingsAgentsGroups()), ['pi']);
    assert.deepEqual(Array.from(state.settingsAgentsGroups()[0].rows, row => row.name), [' chat ']);
    assert.deepEqual(plain(state.settingsAgentsCounts()), { all: 3, claude: 1, pi: 1, other: 1 });
    const field = ['agents', 'constructor', key];
    const id = state.settingsFieldIdentity(field);
    state.settingsGuard = true;
    await state.settingsRevealField(id, false);
    assert.deepEqual(focus, []);
    assert.equal(state.settingsAgentsKindFilter, 'pi');
    state.settingsGuard = false;
    await state.settingsRevealField(id, false);
    assert.deepEqual(focus, [state.settingsFieldID(field)]);
    assert.deepEqual(Array.from(state.settingsAgentsSelected()), ['constructor']);
    assert.equal(state.settingsAgentsKindFilter, 'all');
    assert.equal(state.settingsAgentsQuery, '');
    assert.equal(state.settingsDirty(), false);
  }
});

test('agent draft reclassification does not lose selection or change existing validation', async () => {
  const state = await stateFor(raw, { document: { getElementById: () => null } });
  state.settingsAgentsReveal('claude');
  assert.deepEqual(kinds(state.settingsAgentsGroups()), ['claude']);
  assert.deepEqual(kinds(state.settingsAgentsGroups(true)), ['pi', 'other']);
  state.settingsConfig.agents.claude.binary = 'custom-runner';
  assert.deepEqual(kinds(state.settingsAgentsGroups()), ['pi', 'other']);
  assert.deepEqual(kinds(state.settingsAgentsGroups(true)), []);
  assert.deepEqual(Array.from(state.settingsAgentsSelected()), ['claude']);
  assert.match(state.settingsFieldIssue(state.settingsFieldID(['agents', 'claude', 'effort'])), /takes no flag/);
  assert.equal(state.settingsAgentsChanges('claude'), 1);
  state.settingsSaving = true;
  state.settingsAgentsReset('claude', 'binary');
  assert.equal(state.settingsConfig.agents.claude.binary, 'custom-runner');
  state.settingsSaving = false;
  state.settingsAgentsReset('claude', 'binary');
  assert.equal(state.settingsConfig.agents.claude.binary, '/bin/nono');
  assert.equal(state.settingsDirty(), false);
  assert.equal(await state._settingsWrite(), raw);
});
