import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { kontoraTickets } from '../ui/tickets.js';
import { kontoraSources } from '../ui/sources.js';
import { kontoraActivity } from '../ui/activity.js';
import { kontoraArtifacts } from '../ui/artifacts.js';
import { kontoraBoard } from '../ui/board.js';
import { kontoraDetail } from '../ui/detail.js';
import { kontoraDetailMarkup } from '../ui/detail_markup.js';
import { kontoraMobile } from '../ui/mobile.js';
import { workflowWaitFacts } from '../ui/workflow_graph.js';
import { settingsFixture, settingsState } from './settings_fixtures.mjs';
import { parse } from '../static/vendor/yaml@2.9.1/yaml.mjs';

const definition = {
  version: 2, entry: 'work',
  nodes: [{ id: 'unused', type: 'agent', template: 'code' }, { id: 'work', type: 'agent', template: 'code' }, { id: 'again', type: 'loop', max: 2 }],
  edges: [{ from: { node: 'again', port: 'repeat' }, to: 'work' }],
};
const history = [
  { stage: 'work', run: 0, node_visit_id: 'exec.1', workflow_execution_id: 'exec', template: 'code', visit_attempt: 1 },
  { stage: 'work', run: 1, node_visit_id: 'exec.1', workflow_execution_id: 'exec', template: 'code', visit_attempt: 2 },
  { stage: 'work', run: 2, node_visit_id: 'exec.2', workflow_execution_id: 'exec', template: 'code', visit_attempt: 1 },
];
function graphTicket() {
  return { id: 'graph', kontora: true, status: 'paused', stage: 'work', attempt: 0,
    graph_definition: definition, graph_execution: { execution_id: 'exec', revision: 4, current_node: 'work', current_template: 'code', visit: 2, visit_id: 'exec.2', attempt: 0,
      selected_edges: [{ from: 'again', port: 'repeat', to: 'work' }], loops: [{ node_id: 'again', used: 1, max: 2, exhausted: false }],
      transitions: [{ from: 'again', port: 'repeat', to: 'work', revision: 3 }] }, history };
}
function state(ticket = graphTicket()) {
  const merged = {};
  for (const mixin of [kontoraSources(), kontoraTickets(), kontoraActivity(), kontoraDetail(), kontoraMobile(), kontoraDetailMarkup()]) Object.defineProperties(merged, Object.getOwnPropertyDescriptors(mixin));
  return Object.assign(merged, {
    selectedTicket: ticket, now: Date.now(), outputSubject() { return this.selectedTicket; }, currentTicketCost: () => null,
    ticketStageCost: () => null, ticketCanControl: () => true, plannotatorInFlight: {}, configCache: {},
  });
}

test('node deliverables use recorded attempts in the displayed execution, including a hidden single visit', () => {
  const t = graphTicket();
  const recorded = (stage, execution, visit, attempt, hex, run_outcome = 'complete') => ({
    stage, workflow_execution_id: execution, node_visit_id: `${execution}.${visit}`, visit_attempt: attempt,
    run_outcome, outputs: { commit: { sha: hex.repeat(40), subject: hex } },
  });
  t.history = [
    recorded('work', 'old', 1, 1, 'a'),
    recorded('work', 'exec', 1, 1, 'b', 'failed'),
    recorded('work', 'exec', 1, 2, 'c'),
    recorded('work', 'exec', 2, 1, 'd'),
    recorded('unused', 'exec', 3, 1, 'e'),
  ];
  t.graph_execution.previous_executions = [{ execution_id: 'old' }];
  const s = state(t);
  const { nodes } = s.workflowGraph(t);
  const find = id => nodes.find(node => node.id === id);
  assert.equal(find('unused').showVisits, false);
  assert.deepEqual(s.nodeDeliverables(find('unused')).map(item => item.subject), ['e']);
  assert.equal(find('work').showVisits, true);
  assert.deepEqual(s.nodeDeliverables(find('work')).map(item => [item.subject, item.source]), [
    ['d', 'work · visit exec.2 · attempt 1'], ['c', 'work · visit exec.1 · attempt 2'],
  ]);
  assert.deepEqual(s.nodeDeliverables(find('again')), []);
  const rows = s.workflowRunRows(t, t.graph_execution);
  assert.deepEqual(rows.map(row => s.runDeliverables(row).map(item => item.subject)), [[], ['c'], ['d'], ['e']]);
  t._graphDetailPending = true;
  assert.deepEqual(s.nodeDeliverables(find('work')), []);
});

test('artifact links use only the displayed execution and the exact successful attempt', () => {
  const t = graphTicket();
  t.graph_definition = { entry: 'work', nodes: ['work', 'other', 'unused'].map(id => ({ id, type: 'artifact' })) };
  const page = (stage, execution, visit, invocation, run_outcome = 'complete') => ({
    stage, workflow_execution_id: execution, node_visit_id: `${execution}.${visit}`, invocation_id: invocation,
    visit_attempt: 1, run_outcome, exit_code: 0,
    outputs: { documents: [{ kind: 'kontora-page-v1', title: 'Review', path: 'page.html', sha256: 'A'.repeat(64) }] },
    captures: [{ id: 'documents-0', output: 'documents', index: 0, path: 'page.html', sha256: 'a'.repeat(64) }],
  });
  t.history = [page('unused', 'old', 1, 'previous'), page('work', 'exec', 1, 'first'),
    page('other', 'exec', 2, 'other'), page('work', 'exec', 3, 'second'),
    { ...page('work', 'exec', 3, 'retry', 'failed'), visit_attempt: 2 }];
  const s = Object.assign(state(t), kontoraArtifacts());
  const [work, other, unused] = s.workflowGraph(t).nodes;
  assert.equal(s.nodeArtifact(work).invocation, 'second');
  assert.equal(s.nodeArtifact(work).run, 2);
  assert.equal(s.nodeArtifact(other).invocation, 'other');
  assert.equal(s.nodeArtifact(unused), null);
  const rows = s.workflowRunRows(t, t.graph_execution);
  assert.deepEqual(rows.map(row => s.workflowRunArtifact(row)?.invocation), ['first', 'other', 'second', undefined]);
  assert.equal(s.workflowRunArtifact(s.historyArtifactRuns(t)[0]), null);
  assert.deepEqual(s.nodeDeliverables(work), []);
  assert.deepEqual(s.runDeliverables(rows[0]), []);
  assert.deepEqual(s.ticketDeliverables(), []);
  t._graphDetailPending = true;
  assert.equal(s.nodeArtifact(work), null);
  t._graphDetailPending = false;
  t.history = t.history.map(row => ({ ...row }));
  assert.equal(s.workflowRunArtifact(rows[0]), null);
});

test('artifact nodes show execution state and recipe details without replacing the work result', () => {
  const t = graphTicket();
  const nodes = [{ id: 'review', type: 'agent' },
    { id: 'report', type: 'artifact', template: 'change-review', runtime: 'react', style: 'native', format: 'presentation-deck' },
    { id: 'repair', type: 'agent' }];
  const edges = ['review', 'report'].map((node, i) => ({ from: { node, port: 'complete' }, to: nodes[i + 1].id }));
  t.graph_definition = { entry: 'review', nodes, edges };
  t.status = 'in_progress';
  t.started_at = new Date().toISOString();
  t.graph_execution = { execution_id: 'exec', current_node: 'report', visit_id: 'exec.2',
    transitions: [{ from: 'review', port: 'complete', to: 'report', revision: 1 }] };
  t.history = [{ ...history[0], stage: 'review', run_outcome: 'complete', outcome_reason: 'Fix tests' }];
  const s = state(t);
  const report = s.workflowGraph(t).nodes.find(n => n.id === 'report');
  assert.equal(report.typeLabel, 'artifact');
  assert.equal(report.live, true);
  assert.equal(report.detail, 'running · attempt 1');
  assert.deepEqual(report.facts.slice(0, 4), [['template', 'change-review'], ['style', 'native'], ['runtime', 'react'], ['format', 'presentation-deck']]);
  t.graph_execution = { ...t.graph_execution, current_node: 'repair', visit_id: 'exec.3',
    transitions: [...t.graph_execution.transitions, { from: 'report', port: 'complete', to: 'repair', revision: 2 }] };
  t.history = [...t.history, { ...history[2], stage: 'report', run_outcome: 'complete', outcome_reason: 'Built page' }];
  assert.equal(s.workflowGraph(t).trace.workingOn.reason, 'Fix tests');
  edges.push({ from: { node: 'report', port: 'failed' }, to: 'repair' });
  t.graph_execution.transitions[1].port = 'failed';
  t.history = [t.history[0], { ...t.history[1], run_outcome: 'failed', outcome_reason: 'Missing file' }];
  assert.equal(s.workflowGraph(t).trace.workingOn.reason, 'Fix tests');
});

test('graph topology and selected transitions never imply YAML-order progress', () => {
  const s = state();
  assert.equal(kontoraBoard().cardStageProgress({ ...s.selectedTicket, stages: ['unused', 'work'], execution_active: true }), null);
  assert.equal(s.canSetStage(), false);
  assert.equal(s.canSkipStage(), false);
  assert.equal(s.stageMaxAttempts(), 0);
  assert.deepEqual(s.stageRibbon().map(r => r.name), ['work']);
  const execution = s.selectedTicket.graph_execution;
  assert.doesNotMatch(s.workflowCursorText(s.selectedTicket), /Stage \d|\d of \d/);
  assert.match(s.workflowCursorText(s.selectedTicket), /Current node: work · template code/);
  assert.match(s.workflowCursorText(s.selectedTicket), /Loop again: 1 \/ 2/);
  assert.match(s.workflowTraceText(execution), /r3: again.repeat -> work/);
  assert.match(s.workflowConfigText(definition), /again.repeat -> work/);
  assert.doesNotMatch(s.workflowConfigText(definition), /\[selected\]|r3:/);
  const reconfigured = { ...definition, edges: [{ from: { node: 'again', port: 'repeat' }, to: 'unused' }] };
  assert.match(s.workflowConfigText(reconfigured), /again.repeat -> unused/);
  assert.match(s.workflowTraceText(execution), /r3: again.repeat -> work/);
  assert.equal(s.mobileStageState({ name: 'unused', state: 'queued', runs: 0 }), 'No recorded visit');
  delete execution.loops[0].max;
  assert.match(s.workflowCursorText(s.selectedTicket), /Loop again: 1 \/ unknown/);
  assert.doesNotMatch(s.workflowCursorText(s.selectedTicket), /undefined|1 \/ 0/);
});

for (const scenario of [
  { status: 'paused', history, names: ['work'] },
  { status: 'done', history, names: ['work'] },
  { status: 'paused', history: [], names: [] },
  { status: 'done', history: [], names: [] },
]) {
  test(`graph ribbon excludes reached end nodes: ${scenario.status}, ${scenario.history.length} runs`, () => {
    const ticket = graphTicket();
    ticket.stage = 'stop';
    ticket.status = scenario.status;
    ticket.history = scenario.history;
    ticket.graph_definition = { ...definition, nodes: [...definition.nodes, { id: 'stop', type: 'end', status: scenario.status }] };
    ticket.graph_execution = { ...ticket.graph_execution, current_node: 'stop' };
    const ribbon = state(ticket).stageRibbon();
    assert.deepEqual(ribbon.map(segment => segment.name), scenario.names);
    assert.ok(ribbon.every(segment => segment.state === 'done'));
  });
}

for (const [when, label] of [
  [{ field: 'exit_code', equals: 0 }, 'exit_code = 0'],
  [{ field: 'exit_code', not_equals: 0 }, 'exit_code != 0'],
  [{ field: 'exit_code', in: [1, 2] }, 'exit_code in [1, 2]'],
  [{ field: 'verdict', equals: 'needs changes' }, 'verdict = "needs changes"'],
  [{ field: 'verdict', not_equals: 'say "yes"' }, 'verdict != "say \\"yes\\""'],
  [{ field: 'verdict', in: ['red, blue'] }, 'verdict in ["red, blue"]'],
  [{ field: 'verdict', in: ['red', 'blue'] }, 'verdict in ["red", "blue"]'],
]) {
  test(`workflow graph and definition show ${label}`, () => {
    const t = graphTicket();
    t.graph_definition = { entry: 'choose', nodes: [{ id: 'choose', type: 'condition', when }], edges: [] };
    t.graph_execution = { current_node: 'choose' };
    const s = state(t);
    const [node] = s.workflowGraph(t).nodes;
    assert.equal(node.sub, label);
    assert.deepEqual(node.config, [['when', label]]);
    assert.equal(s.workflowConfigText(t.graph_definition), `Entry: choose\nchoose [condition] · ${label}`);
  });
}

test('a command condition shows its command and evaluation without a live attempt', () => {
  const t = graphTicket();
  const command = 'test -f ready';
  t.graph_definition = { ...definition, nodes: [...definition.nodes,
    { id: 'choose', type: 'condition', command, timeout: '3s' },
    { id: 'stop', type: 'end', status: 'done' },
  ], edges: [...definition.edges,
    { from: { node: 'work', port: 'complete' }, to: 'choose' },
    { from: { node: 'choose', port: 'true' }, to: 'again' },
    { from: { node: 'choose', port: 'false' }, to: 'stop' },
    { from: { node: 'again', port: 'exhausted' }, to: 'stop' },
  ] };
  t.stage = 'choose';
  t.status = 'in_progress';
  t.execution_active = true;
  t.graph_execution = { ...t.graph_execution, current_node: 'choose', current_template: '', transitions: [
    { from: 'work', port: 'complete', to: 'choose', revision: 1 },
    { from: 'choose', port: 'true', to: 'again', revision: 2, evaluation_id: '00000000000000000001-previous' },
    { from: 'again', port: 'repeat', to: 'work', revision: 2 },
    { from: 'work', port: 'complete', to: 'choose', revision: 3 },
  ] };
  delete t.graph_execution.attempt;
  const s = state(t);
  const choose = t => s.workflowGraph(t).nodes.find(n => n.id === 'choose');
  const node = choose(t);
  assert.equal(node.sub, command);
  assert.deepEqual(node.config.slice(0, 2), [['command', command], ['timeout', '3s']]);
  assert.match(node.description, /Exit code 0 selects true/);
  assert.match(node.description, /Other exits, timeouts, and runner errors pause without taking an edge\./);
  assert.equal(node.state, 'current');
  assert.equal(node.statusLabel, 'evaluating');
  assert.deepEqual(node.visits, []);
  assert.match(s.workflowCursorText(t), /Current node: choose · evaluating/);
  assert.doesNotMatch(s.workflowCursorText(t), /attempt/);
  assert.match(s.workflowTraceText(t.graph_execution), /evaluation 00000000000000000001-previous/);
  assert.equal(s.runningRun(), null);
  assert.equal(node.decisions[0].result, 'evaluation 00000000000000000001-previous');
  const queued = { ...t, status: 'todo', execution_active: false };
  assert.equal(choose(queued).statusLabel, 'at cursor');
  const paused = choose({ ...queued, status: 'paused' });
  assert.equal(paused.statusLabel, 'paused · no edge taken');
  assert.equal(paused.state, 'reached');
  assert.deepEqual(paused.decisions, node.decisions);
  const later = { ...queued, stage: 'work', graph_execution: { ...t.graph_execution, current_node: 'work' } };
  assert.equal(choose(later).statusLabel, 'took true');
});

for (const type of ['agent', 'artifact', 'check', 'action']) {
  test(`a re-entered ${type} shows the current visit before it has an attempt`, () => {
    const t = graphTicket();
    t.graph_definition = { ...definition, nodes: definition.nodes.map(n => n.id === 'work' ? { ...n, type } : n) };
    t.history = history.map(row => ({ ...row, run_outcome: 'complete' }));
    t.graph_execution = { ...t.graph_execution, visit_id: 'exec.3', visit: 3 };
    for (const [status, execution_active, stateLabel, statusLabel] of [
      ['todo', false, 'reached', 'at cursor'],
      ['paused', false, 'reached', 'paused'],
      ['in_progress', true, 'current', '3 visits'],
    ]) {
      Object.assign(t, { status, execution_active });
      const node = state(t).workflowGraph(t).nodes.find(n => n.id === 'work');
      assert.equal(node.state, stateLabel);
      assert.equal(node.statusLabel, statusLabel);
      assert.equal(node.visits.length, execution_active ? 3 : 2);
    }
  });
}

for (const type of ['agent', 'artifact', 'check', 'action', 'condition', 'loop', 'wait', 'end']) {
  test(`a running graph adds a live attempt only for executable nodes: ${type}`, () => {
    const t = graphTicket();
    t.history = [];
    t.execution_active = true;
    t.graph_definition = { entry: 'work', nodes: [{ id: 'work', type, max: 2, status: 'done' }], edges: [] };
    const s = state(t);
    const [node] = s.workflowGraph(t).nodes;
    const live = ['agent', 'artifact', 'check', 'action'].includes(type);
    assert.deepEqual(node.visits.flatMap(v => v.attempts.map(a => a.key)), live ? ['live'] : []);
    assert.deepEqual(s.runningRun(), live ? { stage: 'work', run: 0 } : null);
    assert.notEqual(node.statusLabel, 'evaluating');
  });
}

test('an action displays its mode, timeout, and configured ports', () => {
  const t = graphTicket();
  t.history = [];
  t.stage = 'finish';
  t.graph_definition = {
    entry: 'work',
    nodes: [{ id: 'work', type: 'action', mode: 'ci/publish', timeout: '1m0s' }, { id: 'finish', type: 'end', status: 'done' }],
    edges: [{ from: { node: 'work', port: 'failed' }, to: 'finish' }],
  };
  t.graph_execution = { ...t.graph_execution, current_node: 'finish', transitions: [{ from: 'work', port: 'failed', to: 'finish' }] };
  const graph = state(t).workflowGraph(t);
  const node = graph.nodes.find(n => n.id === 'work');
  assert.equal(node.typeLabel, 'action');
  assert.match(node.description, /follows the port it returns/);
  assert.deepEqual(node.config, [['timeout', '1m0s'], ['mode', 'ci/publish'], ['ports', 'failed → finish']]);
  assert.equal(graph.edges[0].state, 'taken');
});

test('the workflow graph shows a taken agent blocked edge', () => {
  const t = graphTicket();
  const blocked = { from: 'work', port: 'blocked', to: 'unused', revision: 4 };
  t.graph_definition = { ...definition, edges: [...definition.edges, { from: { node: 'work', port: 'blocked' }, to: 'unused' }] };
  t.graph_execution = { ...t.graph_execution, current_node: 'unused', transitions: [...t.graph_execution.transitions, blocked] };
  const s = state(t);
  const edge = s.workflowGraph(t).edges.find(e => e.port === 'blocked');
  assert.equal(edge.label, 'blocked');
  assert.equal(edge.state, 'taken');
  assert.match(s.workflowTraceText(t.graph_execution), /work\.blocked -> unused/);
});

test('graph output navigation separates visits from retries and preserves artifact run indexes', () => {
  const s = state();
  const rows = s.outputRuns();
  assert.deepEqual(rows.map(r => r.run), [2, 1, 0]);
  assert.match(rows[0].label, /visit exec.2 · attempt 1/);
  assert.match(rows[1].label, /visit exec.1 · attempt 2/);
  assert.equal(s.historyLabel({ stage: 'code' }), 'code');
  s.selectedTicket = { ...s.selectedTicket, status: 'in_progress', execution_active: true, attempt: 0, graph_execution: { ...s.selectedTicket.graph_execution, attempt: 1 } };
  assert.match(s.outputRuns()[0].label, /visit 2 · attempt 2 · live/);
  assert.equal(s.outputRuns()[0].run, 3);
  s.activityStage = 'work';
  s.activityRun = 2;
  assert.match(s.activityRunLabel(), /visit exec.2 · attempt 1/);
  s.activityRun = 3;
  assert.match(s.activityRunLabel(), /visit exec.2 · attempt 2/);
});

test('graph runs link completed local rows by occurrence, including imported rows in the count', () => {
  const t = graphTicket();
  t.history = history.map((h, i) => ({ ...h, imported: i === 0, completed_at: i === 2 ? '' : '2026-01-01T00:00:00Z' }));
  const s = state(t), opens = [];
  s.openActivity = (...args) => opens.push(args);
  const rows = s.workflowRunRows(t, t.graph_execution);
  assert.deepEqual(rows.map(r => r.run), [0, 1, 2]);
  for (const row of rows) s.openWorkflowRun(row);
  assert.deepEqual(opens, [['work', 1]]);
  assert.deepEqual(s.workflowRunRows(t, { execution_id: 'earlier' }), []);
  s.selectedTicket = { ...t, history: [] };
  s.openWorkflowRun(rows[1]);
  assert.equal(opens.length, 1);
});

test('workflow graph separates recorded attempts, control decisions, and configured paths', () => {
  const t = graphTicket();
  const port = (node, port, to) => ({ from: { node, port }, to });
  t.graph_definition = { entry: 'work', nodes: [
    { id: 'work', type: 'agent', template: 'code', handoff: 'previous' },
    { id: 'again', type: 'loop', max: 2 }, { id: 'release', type: 'wait', mode: 'human' },
    { id: 'handoff', type: 'end', status: 'human_review' }, { id: 'inspection', type: 'end', status: 'paused' },
  ], edges: [port('work', 'complete', 'again'), port('work', 'failed', 'inspection'),
    port('again', 'repeat', 'work'), port('again', 'exhausted', 'release'),
    port('release', 'released', 'handoff'), port('release', 'timeout', 'inspection')] };
  t.history = [2, 1, 0].map(i => ({ ...history[i], run_outcome: i === 0 ? 'failed' : 'complete',
    started_at: '2026-10-01T00:00:00Z', completed_at: '2026-10-01T00:01:00Z' }));
  t.history.push({ ...t.history[0], workflow_execution_id: 'old' });
  const x = t.graph_execution;
  Object.assign(x, { current_node: 'release', wait: { id: 'wait-1', node_id: 'release', visit_id: 'exec.2',
    kind: 'human', phase: 'pending', deadline: '2026-10-01T21:14:00Z' } });
  x.transitions = [
    { from: 'work', port: 'complete', to: 'again', revision: 2 },
    { from: 'again', port: 'repeat', to: 'work', revision: 2, loop_count: 1 },
    { from: 'work', port: 'complete', to: 'again', revision: 6 },
    { from: 'again', port: 'exhausted', to: 'release', revision: 6, loop_count: 1 },
  ];
  const s = state(t);
  s.now = Date.parse('2026-10-01T00:00:00Z');
  s.ticketKey = ticket => ticket.id;
  s.ticketRunCost = () => ({ cost_usd: '0.120000' });
  const graph = s.workflowGraph(t), node = id => graph.nodes.find(n => n.id === id);
  assert.deepEqual(node('work').visits.map(v => [v.id, v.attempts.map(a => a.number).join(',')]).sort(), [['exec.1', '1,2'], ['exec.2', '1']]);
  assert.match(node('work').sub, /2 visits · 3m · \$0\.36/);
  assert.ok(node('work').config.some(([k, v]) => k === 'evidence' && v === 'previous'));
  assert.deepEqual(node('again').decisions.map(d => [d.revision, d.port]), [[2, 'repeat'], [6, 'exhausted']]);
  assert.equal(graph.edges.find(e => e.from === 'work').label, 'complete ×2');
  assert.equal(graph.edges.find(e => e.from === 'work').quiet, false);
  assert.equal(graph.edges.find(e => e.port === 'released').state, 'next');
  assert.equal(graph.edges.find(e => e.port === 'exhausted').state, 'fail');
  assert.equal(node('inspection'), undefined);
  assert.deepEqual(node('release').exits, [{ port: 'timeout', to: 'inspection', state: 'next' }]);
  assert.equal(node('release').sub, 'human · 21h left');
  assert.equal(s.workflowInspectedNode(graph).id, 'release');
  s.workflowSelectNode('work');
  assert.equal(s.workflowInspectedNode(graph).id, 'work');
  s.selectedTicket = { ...t, id: 'another' };
  assert.equal(s.workflowInspectedNode(graph).id, 'release');

  const timeout = { from: 'release', port: 'timeout', to: 'inspection', revision: 8 };
  const timedOut = { ...t, graph_execution: { ...x, wait: null, wait_history: [x.wait], current_node: 'inspection', transitions: [...x.transitions, timeout] } };
  const result = s.workflowGraph(timedOut);
  assert.equal(result.nodes.find(n => n.id === 'inspection').state, 'failed');
  assert.equal(result.edges.find(e => e.port === 'timeout').state, 'fail');
  assert.equal(result.nodes.find(n => n.id === 'release').visits[0].attempts[0].outcome, 'timeout');
  assert.equal(result.unmatched, false);
  const removedEdge = { ...timedOut, graph_definition: { ...t.graph_definition, edges: t.graph_definition.edges.filter(e => e.from.port !== 'timeout') } };
  assert.equal(s.workflowGraph(removedEdge).unmatched, true);
});

for (const [label, amounts, expectedNode, expectedVisit, expectedAttempts] of [
  ['partial sub-cent', ['0.004000', null, '0.0034999'], '$0.0075+', '$0.0040+', ['$0.0040', 'unknown']],
  ['all unpriced', [null, null], 'unknown', 'unknown', ['unknown', 'unknown']],
  ['no cost evidence', [], '', '', ['', '']],
  ['measured zero and very small spend', ['0.000000', '0.00000001'], '<$0.0001', '<$0.0001', ['$0.00', '<$0.0001']],
  ['exact half-cent rounding', ['0.01499999', '0.00000001'], '$0.02', '$0.02', ['$0.01', '<$0.0001']],
]) {
  test(`U2: workflow graph cost labels report ${label}`, () => {
    const t = graphTicket();
    t.history = history.map(row => ({ ...row, run_outcome: 'complete',
      started_at: '2026-10-01T00:00:00Z', completed_at: '2026-10-01T00:01:00Z' }));
    const s = state(t);
    s.ticketRunCost = i => i < amounts.length ? { cost_usd: amounts[i] } : null;
    const work = s.workflowGraph(t).nodes.find(n => n.id === 'work');
    const [visit] = work.visits;
    const withCost = (duration, cost) => [duration, cost].filter(Boolean).join(' · ');
    assert.equal(work.sub, withCost('2 visits · 3m', expectedNode));
    assert.equal(work.duration, '3m 00s');
    assert.equal(work.detail, 'agent');
    assert.deepEqual(work.order, [1, 2]);
    assert.equal(visit.meta, withCost('2m', expectedVisit));
    assert.deepEqual(visit.attempts.map(a => a.meta), expectedAttempts.map(cost => withCost('1m', cost)));
  });
}

for (const mode of ['finished', 'running']) {
  test(`workflow polish projects the ${mode} execution`, () => {
    const t = JSON.parse(readFileSync(new URL(`./workflow-polish-${mode}.ticket.json`, import.meta.url), 'utf8'));
    const s = state(t);
    s.now = Date.parse(t.started_at) + 72_000;
    s.ticketRunCost = () => ({ cost_usd: null });
    const graph = s.workflowGraph(t), node = id => graph.nodes.find(n => n.id === id);
    assert.deepEqual(graph.nodes.flatMap(n => n.order.map(i => [i, n.id])).sort(([a], [b]) => a - b),
      (mode === 'finished' ? ['draft', 'proofread', 'revise', 'package', 'deliver'] : ['draft', 'proofread', 'revise']).map((id, i) => [i + 1, id]));
    assert.equal(node('proofread').detail, 'changes requested');
    assert.equal(node('proofread').duration, '4m 00s');
    assert.equal(Object.fromEntries(node('proofread').facts).cost, 'unknown');
    assert.equal(node('revision-limit').exhausted, false);
    assert.ok(graph.edges.filter(e => e.port === 'complete').every(e => e.quiet));
    assert.ok(graph.edges.filter(e => e.state === 'taken').every(e => e.count === 1));
    assert.deepEqual(graph.trace.rows.find(r => r.type === 'loop').result, '1 of 1 used');
    assert.deepEqual(graph.trace.rows.find(r => r.from === 'proofread').order, 2);
    assert.equal(graph.trace.unmatchedRuns.length, 0);
    if (mode === 'finished') {
      assert.equal(graph.trace.duration, '37m 04s');
      assert.equal(graph.trace.runLabel, '5 runs');
      assert.equal(graph.trace.decisions, '2 decisions');
      assert.equal(node('package').step, 'Step 4 of 5 · ran for 57s · exit 0');
      assert.equal(node('package').ports.find(p => p.port === 'complete').revision, 8);
      assert.equal(s.workflowPaneStatus(t, graph).label, 'finished · done');
      assert.equal(s.workflowPaneSummary(t, graph), '5 runs · 37m 04s · revision-limit 1/1');
      assert.deepEqual(s.workflowPanePR({ inputs: { source: { url: 'https://github.com/example/sample/pull/42' } } }),
        { number: 42, repo: 'example/sample', url: 'https://github.com/example/sample/pull/42' });
    } else {
      assert.equal(node('revise').detail, 'running · attempt 1');
      assert.equal(node('revise').duration, '1m 12s');
      assert.equal(node('revise').exits[0].state, 'next');
      assert.equal(graph.edges.find(e => e.from === 'revise').state, 'next');
      assert.equal(graph.trace.rows.at(-1).state, 'current');
      assert.equal(graph.trace.workingOn.node, 'proofread');
      assert.equal(graph.trace.workingOn.reason, t.history[1].outcome_reason);
      assert.equal(graph.trace.workingOn.revision, 4);
      assert.equal(s.workflowPaneStatus(t, graph).label, 'running · revise');
      const overridden = { ...t, graph_execution: { ...t.graph_execution, overrides: [{ revision: 5 }] } };
      assert.equal(s.workflowGraph(overridden).trace.workingOn, undefined);
      const stopped = { ...t, execution_active: false, status: 'paused', history: [...t.history, {
        stage: 'revise', workflow_execution_id: t.graph_execution.execution_id, node_visit_id: t.graph_execution.visit_id,
        run_outcome: 'blocked', outcome_reason: 'Stopped before taking an exit.',
      }] };
      const stoppedGraph = s.workflowGraph(stopped);
      assert.equal(stoppedGraph.trace.rows.length, 4);
      assert.equal(stoppedGraph.trace.unmatchedRuns[0].history.stage, 'revise');
      assert.equal(s.workflowPaneStatus(stopped, stoppedGraph).label, 'paused · revise');
    }
  });
}

test('workflow graph shows plugin wait details and the port it took', () => {
  const t = graphTicket();
  t.status = 'paused';
  t.graph_definition = { entry: 'checks', nodes: [
    { id: 'checks', type: 'wait', mode: 'ci/checks', poll: '2m0s' },
    { id: 'work', type: 'agent', template: 'fix' },
  ], edges: [{ from: { node: 'checks', port: 'needs_fix' }, to: 'work' }] };
  t.history = [];
  const wait = { id: 'wait-1', node_id: 'checks', kind: 'ci/checks', phase: 'pending',
    deadline: '2026-10-01T01:00:00Z', next_poll: '2026-10-01T00:02:00Z',
    probe_summary: '3 checks running', output: '3 checks running\nLast good detail', probe_error: 'registry unavailable' };
  Object.assign(t.graph_execution, { current_node: 'checks', wait, transitions: [] });
  const s = state(t);
  s.now = Date.parse('2026-10-01T00:00:00Z');
  const inspect = graph => graph.nodes.find(n => n.id === 'checks');
  const active = s.workflowGraph(t);
  assert.match(inspect(active).description, /^Polls the plugin and follows any port it returns\./);
  assert.match(inspect(active).description, /Temporary errors keep polling\. A permanent error pauses the ticket\./);
  assert.match(inspect(active).description, /At the deadline, the workflow takes `timeout` if the last completed probe succeeded\. If it failed or none completed, the ticket pauses\./);
  assert.match(inspect(active).sub, /ci\/checks · 1h left/);
  assert.ok(inspect(active).config.some(([key, value]) => key === 'poll' && value === '2m0s'));
  const evidence = Object.fromEntries(inspect(active).visits[0].attempts[0].evidence);
  assert.equal(evidence.summary, '3 checks running');
  assert.equal(evidence.output, 'Last good detail');
  assert.equal(evidence['probe error'], wait.probe_error);
  assert.equal(evidence['next poll'], wait.next_poll);
  assert.equal(evidence.deadline, wait.deadline);
  assert.match(s.workflowWaitText(wait), /probe error: registry unavailable/);
  assert.ok(s.workflowWaitText(wait).includes('next poll: ' + wait.next_poll));
  assert.equal(s.workflowReleaseInstructions(t), inspect(active).description);

  const transition = { from: 'checks', port: 'needs_fix', to: 'work', revision: 8 };
  const finished = { ...wait, next_poll: undefined };
  Object.assign(t.graph_execution, { current_node: 'work', wait: null, wait_history: [finished], transitions: [transition] });
  const continued = s.workflowGraph(t);
  const attempt = inspect(continued).visits[0].attempts[0];
  assert.equal(continued.edges[0].state, 'taken');
  assert.equal(attempt.outcome, 'needs_fix');
  assert.equal(attempt.state, 'done');
  assert.equal(Object.fromEntries(attempt.evidence)['next poll'], undefined);
  assert.doesNotMatch(s.workflowTraceText(t.graph_execution), /next poll:/);
});

test('plugin release guidance requires a current, eligible wait on both snapshots', () => {
  const wait = { id: 'one', execution_id: 'exec', node_id: 'poll', visit_id: 'exec.1', kind: 'test/probe',
    phase: 'pending', deadline: '2028-01-01T00:00:00Z' };
  const record = { id: 'graph', status: 'paused', claimed_by: 'local', stage: 'poll', pipeline: 'check',
    plugin_release: { config_revision: 10, remaining_ms: 60_000 }, _pluginReleaseExpiresAt: performance.now() + 60_000,
    graph_execution: { execution_id: 'exec', revision: 3, visit_id: 'exec.1', current_node: 'poll', wait } };
  const graph = { nodes: [{ id: 'poll', type: 'wait', mode: wait.kind }], edges: [{ from: { node: 'poll', port: 'timeout' }, to: 'end' }] };
  const initial = () => Object.assign(state(structuredClone(record)), {
    daemonConnected: true, tickets: [structuredClone(record)], now: Date.parse('2099-01-01T00:00:00Z'),
    configCache: { instance_name: 'local', revision: 10, pipeline_infos: [{ name: 'check', graph_definition: graph }] },
  });
  assert.match(initial().workflowPluginReleaseRecipe().command, /--revision 3/);
  const server = initial();
  const studio = { ...structuredClone(record), source: 'server-studio' };
  Object.assign(server, { ticketSources: [{ id: 'server-studio', kind: 'server', name: 'Studio', available: true }],
    selectedTicket: studio, secondaryTickets: [structuredClone(studio)], _ownerConfigs: { 'server-studio': server.configCache },
    configCache: { instance_name: 'laptop', revision: 1, pipeline_infos: [{ name: 'check', graph_definition: null }] } });
  assert.equal(server.workflowPluginReleaseRecipe().machine, 'Studio');
  assert.equal(server.workflowCurrentDefinition(studio), graph);
  assert.equal(server.workflowCurrentDefinition({ ...studio, source: 'folder', graph_definition: definition }), definition);
  delete server._ownerConfigs['server-studio'];
  assert.equal(server.workflowPluginReleaseRecipe(), null);
  assert.equal(server.workflowCurrentDefinition({ ...studio, graph_definition: definition }), definition);
  for (const [label, change] of [
    ['board revision changed', s => { s.tickets[0].graph_execution.revision++; }],
    ['board eligibility absent', s => { delete s.tickets[0].plugin_release; }],
    ['config revision changed', s => { s.configCache.revision++; }],
    ['read-only', s => { s.ticketCanControl = () => false; }],
    ['disarmed', s => { s.selectedTicket.graph_execution.wait.disarmed = true; }],
    ['missing deadline', s => { delete s.selectedTicket.graph_execution.wait.deadline; }],
    ['expired', s => { s.selectedTicket._pluginReleaseExpiresAt = performance.now() - 1; }],
    ['disconnected', s => { s.daemonConnected = false; }],
    ['stale daemon identity', s => { s._runOwnerIdentityStale = true; }],
    ['detail read failed', s => { s.ticketDetailRefreshError = 'Could not refresh this ticket.'; }],
  ]) {
    const s = initial();
    change(s);
    assert.equal(s.workflowPluginReleaseRecipe(), null, label);
  }
});

test('plugin wait views distinguish raw output from an explicit summary', () => {
  const s = state();
  for (const [summary, combined, output] of [
    [undefined, 'one line', 'one line'],
    [undefined, 'first line\nsecond line', 'first line\nsecond line'],
    ['short', 'short\nfirst line\nsecond line', 'first line\nsecond line'],
    ['short', 'short', undefined],
  ]) {
    const wait = { kind: 'ci/checks', phase: 'pending', probe_summary: summary, output: combined };
    const facts = Object.fromEntries(workflowWaitFacts(wait));
    assert.equal(facts.summary, summary);
    assert.equal(facts.output, output);
    const text = s.workflowWaitText(wait);
    if (summary) assert.ok(text.includes('\nsummary: ' + summary));
    else assert.doesNotMatch(text, /\nsummary:/);
    if (output) assert.ok(text.endsWith('\noutput: ' + output));
    else assert.doesNotMatch(text, /\noutput:/);
  }
});

test('thin list keeps a trace only for the same ticket, execution and revision', () => {
  for (const patch of [{}, { execution_id: 'new' }, { revision: 5 }, { definition_fingerprint: 'changed' }]) {
    const s = state(), t = s.selectedTicket;
    s.sameTicket = (a, b) => a.id === b.id;
    s.ticketKey = t => t.id;
    s.queueTicketUpdate = projection => { s.selectedTicket = projection; };
    const { transitions, ...thin } = t.graph_execution;
    s._reconcileSnapshotSelection([{ id: t.id, status: 'paused', graph_definition: definition,
      graph_execution: { ...thin, ...patch }, _graphDetailPending: true }], false, new Set());
    if (Object.keys(patch).length === 0) {
      assert.deepEqual(s.selectedTicket.graph_execution.transitions, transitions);
      assert.equal(s.selectedTicket.history, t.history);
      assert.equal(s.selectedTicket._graphDetailPending, undefined);
    } else {
      assert.equal(s.selectedTicket.graph_execution.transitions, undefined);
      assert.equal(s.selectedTicket.history, t.history);
      assert.equal(s.selectedTicket._graphDetailPending, true);
      assert.deepEqual(s.workflowRunRows(s.selectedTicket, s.selectedTicket.graph_execution), []);
      const graph = s.workflowGraph(s.selectedTicket);
      assert.ok(graph.nodes.every(n => n.state === 'idle' && !n.current && !n.visits.length));
      assert.ok(graph.edges.length > 0);
      assert.ok(graph.edges.every(e => e.state === 'idle'));
      s.selectedTicket.execution_active = true;
      assert.equal(s.runningRun(), null, 'a thin snapshot cannot supply the live occurrence');
      assert.deepEqual(s.outputRuns().map(r => r.run), [2, 1, 0]);
    }
  }
});

test('graph SSE updates runtime without replacing unsaved text or editor state', () => {
  const s = state();
  Object.assign(s, { editing: true, selectedEpic: null, tickets: [s.selectedTicket], currentView: 'board', activeTab: 'ticket',
    createForm: {}, editForm: { body: 'unsaved form text' }, _selectedTicketUpdateSeq: 0,
    isSecondary: () => false, _touchTicket() {}, refreshInitContext() {}, sameTicket: (a, b) => a?.id === b?.id,
    ticketKey: ticket => ticket?.id || '',
    editorCanEdit: () => true, logTabActive: () => false, reconcileOutput() {},
  });
  s.selectedTicket.body = 'original body';
  s.selectedTicket.description = 'original description';
  const next = { ...graphTicket(), stage: 'again', body: 'server body', description: 'server description',
    graph_execution: { ...graphTicket().graph_execution, current_node: 'again', revision: 8, loops: [{ node_id: 'again', used: 2, max: 2, exhausted: true }] } };
  s.applyTicketUpdate(next);
  assert.equal(s.selectedTicket.graph_execution.revision, 8);
  assert.equal(s.selectedTicket.graph_execution.loops[0].exhausted, true);
  assert.equal(s.selectedTicket.stage, 'again');
  assert.equal(s.selectedTicket.body, 'original body');
  assert.equal(s.selectedTicket.description, 'original description');
  assert.equal(s.editForm.body, 'unsaved form text');
  assert.equal(s.editing, true);
});

const graphYAML = `pipelines:
  repair:
    version: 2 # keep graph comment
    summary_prompt: List changed files.
    entry: work
    nodes:
      - {id: stop, type: end, status: paused}
      - {id: work, type: agent, stage: implement, agent: claude, final_outcome: true}
      - {id: again, type: loop, max: 2}
      - {id: passed, type: condition, when: {field: exit_code, equals: 0}}
      - {id: failed, type: condition, when: {field: exit_code, not_equals: 0}}
      - {id: repairable, type: condition, when: {field: exit_code, in: [010, 10]}}
    edges:
      - {from: {node: again, port: repeat}, to: work}
`;

const settingsGraphDefinition = {
  entry: 'work',
  nodes: [
    { id: 'work', type: 'agent', template: 'implement', agent: 'claude', final_outcome: true },
    { id: 'passed', type: 'condition', when: { field: 'exit_code', equals: 0 } },
    { id: 'failed', type: 'condition', when: { field: 'exit_code', not_equals: 0 } },
    { id: 'repairable', type: 'condition', when: { field: 'exit_code', in: [8, 10] } },
  ],
  edges: [{ from: { node: 'again', port: 'repeat' }, to: 'work' }],
};
const settingsGraphConfig = { pipelines: ['repair'], pipeline_infos: [{ name: 'repair', graph_definition: settingsGraphDefinition }] };

for (const operand of ['in: [010, 10]', 'equals: 0, in: [1]', 'in: [{toString: 0}]']) {
  test(`settings shows the active graph when disk has ${operand}`, async () => {
    const raw = settingsFixture + graphYAML.replace('in: [010, 10]', operand);
    const s = await settingsState(raw, { state: { configCache: settingsGraphConfig } });
    assert.match(s.settingsPipelineGraphText('repair'), /^Active graph\n/);
    assert.match(s.settingsPipelineGraphText('repair'), /exit_code in \[8, 10\]/);
    s.configCache = { ...settingsGraphConfig, pipeline_infos: [] };
    assert.match(s.settingsPipelineGraphText('repair'), /No active graph/);
  });
}

test('settings graph is read-only topology and unrelated saves preserve its YAML', async () => {
  const raw = settingsFixture + 'summary_prompt: Explain what changed.\n' + graphYAML.replace('010', '8');
  let saved;
  const s = await settingsState(raw, {
    state: { configCache: settingsGraphConfig },
    fetch: async (_url, options) => {
      if (!options) return { ok: true, json: async () => ({ content: raw }) };
      saved = JSON.parse(options.body).content;
      return { status: 204 };
    },
  });
  assert.equal(s.settingsPipelineSteps('repair').length, 0);
  assert.equal(s.settingsPipelineGraph('repair').entry, 'work');
  assert.match(s.settingsPipelineGraphText('repair'), /again.repeat -> work/);
  assert.match(s.settingsPipelineGraphText('repair'), /work \[agent\] · template implement · claude · final outcome/);
  assert.match(s.settingsPipelineGraphText('repair'), /exit_code = 0/);
  assert.match(s.settingsPipelineGraphText('repair'), /exit_code != 0/);
  assert.match(s.settingsPipelineGraphText('repair'), /exit_code in \[8, 10\]/);
  assert.deepEqual(Array.from(s.settingsStagePipelines('implement')), ['repair']);
  assert.deepEqual(Array.from(s.settingsAgentStages('claude')), ['implement']);
  assert.doesNotThrow(() => s.settingsSectionSummary('pipelines'));
  assert.doesNotThrow(() => s.settingsFieldCatalogue());
  s.settingsConfig.general.branch_prefix = 'changed';
  assert.equal(await s.saveSettings(), true);
  const savedConfig = parse(saved);
  const rawConfig = parse(raw);
  assert.deepEqual(savedConfig.pipelines, rawConfig.pipelines);
  assert.equal(savedConfig.summary_prompt, rawConfig.summary_prompt);
  assert.match(saved, /version: 2 # keep graph comment/);
  assert.match(saved, /branch_prefix: changed/);
});
