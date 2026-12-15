import assert from 'node:assert/strict';
import test from 'node:test';
import { layoutWorkflowGraph } from '../ui/workflow_layout.js';
import { buildWorkflowGraph } from '../ui/workflow_graph.js';

const nodesOf = rows => rows.map(([id, type, extra]) => ({ id, type, ...extra }));
const edgesOf = rows => rows.map(([from, port, to, state = 'idle', count = 0]) => ({ from, to, port, state, count, label: port }));
const byId = graph => Object.fromEntries(graph.nodes.map(node => [node.id, node]));
const collapsed = port => ({ exits: [{ port, to: 'inspection', state: 'idle' }] });
const edgeStart = edge => edge.d.slice(1).split(' ', 2).map(Number);
const arrowTip = edge => edge.arrow.split(' ', 1)[0].split(',').map(Number);
const verticalGap = (a, b) => b.y - a.y - (a.h + b.h) / 2;

const starterNodes = nodesOf([
  ['repair', 'agent'], ['implement', 'agent', collapsed('failed')], ['tests', 'check'], ['review', 'agent'],
  ['approved', 'condition'], ['release', 'wait'], ['handoff', 'end', { status: 'human_review' }],
  ['repairable', 'condition', { sub: 'exit_code = 1', ...collapsed('false') }],
  ['repair-budget', 'loop', collapsed('exhausted')],
]);
const starterEdges = edgesOf([
  ['implement', 'complete', 'tests', 'taken'], ['tests', 'pass', 'review', 'taken'],
  ['tests', 'fail', 'repairable', 'fail'], ['repairable', 'true', 'repair-budget', 'taken'],
  ['repair-budget', 'repeat', 'repair', 'taken'], ['repair', 'complete', 'tests', 'taken'],
  ['review', 'complete', 'approved', 'taken'], ['approved', 'true', 'release', 'taken'],
  ['release', 'released', 'handoff', 'next'],
]);

function assertGeometry(graph) {
  const { width, height, nodes, edges } = graph;
  assert.ok(width > 0 && height > 0);
  function inBounds(x, y) {
    assert.ok(x >= 0 && x <= width && y >= 0 && y <= height, `${x},${y} not in ${width}×${height}`);
  }
  for (const [i, a] of nodes.entries()) {
    inBounds(a.x - a.w / 2, a.y - a.h / 2);
    inBounds(a.x + a.w / 2, a.y + a.h / 2);
    if (a.exits?.length) {
      if (a.exitSide === 'bottom') inBounds(a.x, a.y + a.h / 2 + 34);
      else inBounds(a.x + a.w / 2 + 34, a.y);
    }
    for (const b of nodes.slice(i + 1)) {
      assert.ok(Math.abs(a.x - b.x) >= (a.w + b.w) / 2 || Math.abs(a.y - b.y) >= (a.h + b.h) / 2,
        `${a.id} overlaps ${b.id}`);
    }
  }
  for (const { d, arrow, labelX, labelY, labelSide } of edges) {
    assert.match(d, /^M[-\d.]+ [-\d.]+(?: C[-\d.]+ [-\d.]+ [-\d.]+ [-\d.]+ [-\d.]+ [-\d.]+)+$/);
    assert.match(arrow, /^[-\d.]+,[-\d.]+(?: [-\d.]+,[-\d.]+){2}$/);
    for (const coords of [d.replace(/[MC]/g, '').split(' '), arrow.split(/[ ,]/)]) {
      for (let i = 0; i < coords.length; i += 2) inBounds(Number(coords[i]), Number(coords[i + 1]));
    }
    inBounds(labelX, labelY);
    assert.ok(['right', 'left', 'above', 'below', 'center'].includes(labelSide));
  }
}

test('matches the G2A starter projection independent of input order and edge state', () => {
  const layout = layoutWorkflowGraph('implement', starterNodes, starterEdges);
  assert.deepEqual([layout.width, layout.height], [580, 692]);
  assert.deepEqual(Object.fromEntries(layout.nodes.map(({ id, x, y, w, h, labelSide }) => [id, [x, y, w, h, labelSide]])), {
    implement: [420, 69, 200, 58, undefined],
    tests: [420, 171, 200, 58, undefined],
    review: [420, 358, 200, 58, undefined],
    approved: [420, 453, 28, 28, 'left'],
    release: [420, 548, 200, 58, undefined],
    handoff: [420, 644, 140, 30, undefined],
    repairable: [158, 171, 28, 28, 'left'],
    'repair-budget': [158, 257, 40, 40, 'left'],
    repair: [158, 358, 200, 58, undefined],
  });
  const fail = layout.edges.find(edge => edge.port === 'fail');
  assert.equal(fail.d, 'M320 159 C252.8 159 227.2 159 167 159');
  assert.equal(fail.arrow, '160,159 167,155.2 167,162.8');
  assert.deepEqual([fail.labelX, fail.labelY, fail.labelSide], [240, 159, 'above']);
  const repeat = layout.edges.find(edge => edge.port === 'repeat');
  assert.deepEqual([repeat.labelX, repeat.labelY, repeat.labelSide], [148, 303, 'left']);
  const back = layout.edges.find(edge => edge.from === 'repair');
  assert.equal(back.d, 'M218 329 C218 254.2 245.2 183 313 183');
  assert.equal(back.arrow, '320,183 313,186.8 313,179.2');
  assert.deepEqual([back.labelX, back.labelY, back.labelSide], [240.9, 227.9, 'center']);
  const idle = layoutWorkflowGraph('implement', starterNodes.toReversed(), starterEdges.toReversed().map(edge => ({ ...edge, state: 'idle' })));
  assert.deepEqual(idle.nodes.toReversed(), layout.nodes);
  assert.deepEqual(idle.edges.toReversed().map(edge => edge.d), layout.edges.map(edge => edge.d));
  assertGeometry(layout);
});

test('requires the actual starter topology, not just its node IDs', () => {
  for (const edges of [
    starterEdges.map(edge => edge.port === 'pass' ? { ...edge, to: 'release' } : edge),
    starterEdges.map(edge => edge.port === 'pass' ? starterEdges[0] : edge),
  ]) {
    const layout = layoutWorkflowGraph('implement', starterNodes, edges);
    assert.notEqual(byId(layout).repairable.y, byId(layout).tests.y);
    assert.equal(byId(layout).handoff.w, 140);
    assertGeometry(layout);
  }
});

test('fits a compact retry beside its card and keeps labels off the bypass', () => {
  const nodes = nodesOf([
    ['draft', 'action', collapsed('failed')], ['proof', 'agent'],
    ['retry', 'loop', { sub: '0 of 1 used', ...collapsed('exhausted') }],
    ['approved', 'condition', { sub: 'verdict = "approved"', statusLabel: 'took false' }],
    ['budget', 'loop', { sub: '1 of 1 used', ...collapsed('exhausted') }],
    ['revise', 'agent', collapsed('failed')], ['pack', 'agent', collapsed('failed')], ['done', 'end'],
  ]);
  const edges = edgesOf([
    ['draft', 'complete', 'proof', 'taken'], ['proof', 'complete', 'approved', 'taken'],
    ['proof', 'failed', 'retry'], ['retry', 'repeat', 'proof'],
    ['approved', 'true', 'pack'], ['approved', 'false', 'budget', 'taken'],
    ['budget', 'repeat', 'revise', 'taken'], ['revise', 'complete', 'pack', 'taken'], ['pack', 'complete', 'done', 'taken'],
  ]);
  const layout = layoutWorkflowGraph('draft', nodes, edges);
  const { draft, proof, retry, approved, budget, revise, pack, done } = byId(layout);
  assert.deepEqual([draft.w, draft.h], [200, 58]);
  assert.ok(draft.y - draft.h / 2 >= 40, '28px for the entry label and arrow plus top padding');
  assert.equal(verticalGap(draft, proof), 44);
  assert.equal(verticalGap(budget, revise), 52);
  assert.equal(verticalGap(pack, done), 44);
  assert.equal(retry.y, proof.y);
  assert.ok(retry.x + retry.w / 2 <= proof.x - proof.w / 2 - 100);
  assert.equal(retry.exitSide, 'bottom');
  assert.equal(retry.labelSide, 'left');
  const [failed, repeat] = layout.edges.filter(edge => edge.to === 'retry' || edge.from === 'retry');
  assert.deepEqual([failed.labelSide, repeat.labelSide], ['above', 'below']);
  assert.ok(failed.labelY < edgeStart(failed)[1] && edgeStart(failed)[1] < proof.y);
  assert.ok(repeat.labelY > edgeStart(repeat)[1] && edgeStart(repeat)[1] > proof.y);
  assert.ok(arrowTip(failed)[0] < edgeStart(failed)[0] && arrowTip(repeat)[0] > edgeStart(repeat)[0]);
  assert.equal(approved.labelSide, 'left');
  assert.equal(budget.labelSide, 'left');
  assert.equal(budget.exitSide ?? 'right', 'right');
  const bypass = layout.edges.find(edge => edge.port === 'true');
  assert.ok(edgeStart(bypass)[0] > approved.x && bypass.labelX > edgeStart(bypass)[0]);
  assert.ok(arrowTip(bypass)[0] > pack.x && arrowTip(bypass)[1] < pack.y - 6, 'enters above the stub');
  assertGeometry(layout);

  const exhausted = layoutWorkflowGraph('draft', [...nodes, { id: 'inspection', type: 'end', status: 'paused' }],
    [...edges, ...edgesOf([['retry', 'exhausted', 'inspection', 'fail']])]);
  assert.ok(byId(exhausted).retry.y > byId(exhausted).proof.y, 'a visible exhaustion edge needs a regular lane and row');
  assertGeometry(exhausted);
});

test('fits the entry marker and collapsed stub even on a single-node canvas', () => {
  for (const [type, port] of [['agent', 'failed'], ['condition', 'false']]) {
    const layout = layoutWorkflowGraph('start', nodesOf([['start', type, collapsed(port)]]), []);
    const { start } = byId(layout);
    assert.ok(start.y - start.h / 2 >= 40);
    assert.ok(start.x >= 40 && layout.width - start.x >= 40, 'fit a centered entry label');
    if (type === 'condition') assert.equal(start.labelSide, 'left');
    assertGeometry(layout);
  }
});

test('follows recorded non-failure ports and ranks a merge after its longest dependency', () => {
  const nodes = nodesOf([
    ['join', 'end'], ['prepare', 'check'], ['entry', 'agent'], ['gate', 'condition'],
    ['long-branch', 'agent'], ['main', 'agent'], ['fix', 'agent'],
  ]);
  const edges = edgesOf([
    ['entry', 'failed', 'fix', 'fail', 5], ['fix', 'complete', 'entry', 'taken'],
    ['entry', 'complete', 'gate', 'taken'],
    ['gate', 'true', 'long-branch', 'taken', 1], ['gate', 'false', 'main', 'taken', 2],
    ['long-branch', 'complete', 'prepare'], ['prepare', 'pass', 'join'], ['main', 'complete', 'join', 'taken'],
  ]);
  const definition = { entry: 'entry', nodes, edges: edges.map(e => ({ from: { node: e.from, port: e.port }, to: e.to })) };
  const transitions = edges.flatMap(({ from, port, to, state, count }) =>
    Array.from({ length: state === 'idle' ? 0 : count || 1 }, () => ({ from, port, to })));
  const layout = buildWorkflowGraph(definition, { current_node: 'join', transitions }, [], {});
  assert.equal(layout.edges.find(e => e.port === 'false').state, 'taken');
  const n = byId(layout);
  for (const id of ['gate', 'main', 'join']) assert.equal(n[id].x, n.entry.x);
  assert.notEqual(n.fix.x, n.entry.x);
  assert.notEqual(n['long-branch'].x, n.entry.x);
  assert.equal(n['long-branch'].x, n.prepare.x);
  assert.ok(n.entry.y < n.fix.y && n.main.y < n.join.y && n.prepare.y < n.join.y);
  assertGeometry(layout);
  const idle = byId(layoutWorkflowGraph('entry', nodes, edges.map(edge => ({ ...edge, state: 'idle', count: 0 }))));
  assert.equal(idle.entry.x, idle['long-branch'].x, 'on an unrecorded graph, use the first declared non-failure port');
});

test('keeps a loop-only detour off the spine when a non-failure exit exists', () => {
  const graph = layoutWorkflowGraph('gate', nodesOf([['gate', 'condition'], ['retry', 'agent'], ['end', 'end']]), edgesOf([
    ['gate', 'true', 'retry', 'taken', 3], ['retry', 'complete', 'gate', 'taken', 3], ['gate', 'false', 'end'],
  ]));
  const { gate, retry, end } = byId(graph);
  assert.equal(gate.x, end.x);
  assert.notEqual(gate.x, retry.x);
  assert.ok(gate.y < retry.y);
  assertGeometry(graph);
});

test('routes parallel, reciprocal and self edges without mutating or losing input data', () => {
  const nodes = Object.freeze(nodesOf([
    ['work', 'agent', { sub: 'custom data' }], ['again', 'loop', { counter: '2/3' }], ['done', 'end', { w: 220 }],
  ]).map(Object.freeze));
  const edges = Object.freeze(edgesOf([
    ['work', 'a', 'again', 'taken', 3], ['work', 'b', 'again', 'next'], ['work', 'c', 'again'],
    ['again', 'repeat', 'work', 'taken'], ['again', 'continue', 'again', 'taken'], ['again', 'retry', 'again'],
    ['again', 'finish', 'done', 'next'],
  ]).map(Object.freeze));
  const layout = layoutWorkflowGraph('work', nodes, edges);
  assert.deepEqual(layoutWorkflowGraph('work', nodes, edges), layout);
  assert.equal(byId(layout).work.sub, 'custom data');
  assert.equal(byId(layout).again.counter, '2/3');
  assert.ok(byId(layout).again.labelSide);
  assert.equal(byId(layout).done.w, 220);
  assert.equal(layout.edges.length, edges.length);
  assert.equal(new Set(layout.edges.map(edge => edge.d)).size, edges.length);
  assert.equal(new Set(layout.edges.slice(0, 3).map(edge => edge.arrow)).size, 3);
  assert.equal(new Set(layout.edges.filter(edge => edge.from === edge.to).map(edge => edge.arrow)).size, 2);
  assert.deepEqual(layout.edges.map(({ d, arrow, labelX, labelY, labelSide, ...edge }) => edge), edges);
  assertGeometry(layout);
});

test('draws a taken paused end as a side sink, identified by status rather than name', () => {
  const layout = layoutWorkflowGraph('gate', nodesOf([
    ['gate', 'condition'], ['stop-to-investigate', 'end', { status: 'paused' }], ['inspection', 'end', { status: 'done' }],
  ]), edgesOf([['gate', 'true', 'stop-to-investigate', 'taken', 4], ['gate', 'false', 'inspection']]));
  const n = byId(layout);
  assert.equal(n.gate.x, n.inspection.x);
  assert.notEqual(n.gate.x, n['stop-to-investigate'].x);
  assert.deepEqual([n['stop-to-investigate'].status, n['stop-to-investigate'].w, n['stop-to-investigate'].h], ['paused', 140, 30]);
  assert.equal(layout.edges.find(edge => edge.to === 'stop-to-investigate').state, 'taken');
  assertGeometry(layout);
});

test('lays out disconnected components and a closed cycle, and handles empty inputs', () => {
  const layout = layoutWorkflowGraph('start', nodesOf([
    ['start', 'check'], ['retry', 'loop'], ['separate', 'wait'], ['end', 'end'],
  ]), edgesOf([['start', 'pass', 'retry'], ['retry', 'repeat', 'start'], ['separate', 'released', 'end']]));
  const n = byId(layout);
  assert.ok(n.start.y < n.retry.y && n.separate.y < n.end.y);
  assertGeometry(layout);
  assert.deepEqual(layoutWorkflowGraph(undefined, [], []), { width: 0, height: 0, nodes: [], edges: [] });
});
