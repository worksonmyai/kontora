import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import '../ui/index.js';
import { collectDeliverables } from '../ui/detail_markup/deliverables.js';
import { followUpDeliveryRef } from '../ui/follow_up.js';

globalThis.window = { innerWidth: 1280 };
globalThis.document = { documentElement: { dataset: {} }, getElementById: () => null };
globalThis.localStorage = { getItem: () => null };

const sha = 'a'.repeat(40), url = 'https://checks.example.test/build/1';
const check = { name: 'lint', url, status: 'failed', sha };
const report = {
  ci: [check, { ...check, name: 'tests', status: 'passed' }],
  issues: [{ title: 'Bug <b>report</b>', url }],
  pushes: [{ repository: url, branch: 'feat/work', sha }],
  previews: [{ url, sha, environment: 'Preview 1', expires_at: '2026-03-01T10:00:00Z' }],
  deployments: [{ environment: 'staging', sha, url, deployed_at: '2026-02-01T10:00:00Z' }],
  releases: [{ tag: 'release-1', version: '1.2.3', sha, url }],
};
const run = outputs => ({ stage: 'publish', workflow_execution_id: 'exec', node_visit_id: 'exec.1',
  invocation_id: 'inv-1', run_outcome: 'complete', outputs });
const row = outputs => ({ history: run(outputs), historyIndex: 0, label: 'publish' });
const edge = outputs => ({ from: 'verify', to: 'done', port: 'failed', revision: 3, outputs });
const ticket = (revision, outputs, waitOutputs) => ({ id: 'report', status: 'done', kontora: true,
  outputs_revision: revision, history: [run(outputs)], graph_execution: { execution_id: 'exec', transitions: [edge(waitOutputs)] } });

test('link reports retain the check, revision and producer without offering commit follow-ups', () => {
  const items = collectDeliverables([row(report)], 'exec');
  assert.deepEqual(items.map(item => [item.kind, item.report.title, item.report.status || item.report.detail]), [
    ['ci', 'lint', 'failed'], ['ci', 'tests', 'passed'], ['issues', 'Bug <b>report</b>', ''],
    ['pushes', 'feat/work', url], ['previews', 'Preview 1', 'Expires 2026-03-01T10:00:00Z'],
    ['deployments', 'staging', 'Deployed 2026-02-01T10:00:00Z'], ['releases', 'release-1', 'Version 1.2.3'],
  ]);
  for (const item of items) {
    assert.equal(item.source, 'publish');
    assert.equal(item.sha, item.kind === 'issues' ? undefined : sha);
    assert.equal(item.report.url, url);
    assert.equal(followUpDeliveryRef(item), null);
  }
  const newer = { ...row({ ci: [{ ...check, status: 'passed' }] }), label: 'again', historyIndex: 4 };
  const repeated = collectDeliverables([row({ ci: [check] }), newer], 'exec');
  assert.deepEqual(repeated.map(item => [item.source, item.report.status]), [['again', 'passed']]);
});

test('bad links, missing fields and unaccepted outputs do not become deliverables', () => {
  for (const invalid of ['javascript:alert(1)', 'http://example.test', 'https://x:y@example.test', 'https://@example.test',
    'https://example.test?token', 'https://example.test?', 'https://example.test\\@other.test', 'https://x.test/\nlink', 'https:///bad']) {
    const unsafe = Object.fromEntries(Object.entries(report).map(([kind, list]) => [kind,
      list.map(item => ({ ...item, url: invalid, repository: invalid }))]));
    assert.deepEqual(collectDeliverables([row(unsafe)], ''), [], invalid);
  }
  const bad = { ci: [null, { ...check, sha: '123' }, { ...check, status: 'unknown' }], issues: [{ title: ' ', url }],
    pushes: [{ repository: url, branch: '..', sha }], previews: {}, deployments: [{ url, sha }], releases: [null, { url, sha }] };
  assert.deepEqual(collectDeliverables([row(bad), { history: { ...run(report), run_outcome: 'failed' } }], ''), []);
});

test('ticket, workflow node and phone trace show the wait transition, never frozen inputs or selected edge copies', () => {
  const app = globalThis.kontora();
  const record = ticket('one', undefined, { ci: [check] });
  const x = record.graph_execution;
  x.wait = { inputs: { outputs: report } };
  x.selected_edges = [edge(report)];
  x.previous_executions = [{ execution_id: 'old', transitions: [edge({ ci: [{ ...check, name: 'old' }] })] }];
  app.selectedTicket = record;
  assert.deepEqual(app.ticketDeliverables().map(item => [item.report.title, item.source]), [
    ['lint', 'verify · wait · failed · r3'], ['old', 'verify · wait · failed · r3 · previous execution'],
  ]);
  assert.equal(app.showSummaryTab(), true);
  assert.deepEqual(app.nodeDeliverables({ id: 'verify', visits: [] }), app.waitDeliverables(x));
  assert.deepEqual(app.nodeDeliverables({ id: 'publish', visits: [] }), []);
  x.transitions = [];
  x.previous_executions = [];
  assert.deepEqual(app.ticketDeliverables(), []);
});

test('captured files are read from the server that owns the ticket, and never for a folder ticket', () => {
  const app = globalThis.kontora();
  const outputs = { artifacts: [{ name: 'Home', path: 'home.png' }] };
  const captures = [{ id: 'artifacts-0', output: 'artifacts', index: 0, media_type: 'image/png' }];
  const file = '/runs/inv-1/files/artifacts-0';
  for (const [source, path] of [[undefined, '/api/tickets/report' + file],
    ['server-studio', '/api/servers/server-studio/tickets/report' + file], ['team', undefined]]) {
    const history = [{ ...run(outputs), captures }];
    app.selectedTicket = { ...ticket('one'), source, history };
    const lists = [app.ticketDeliverables(), app.runDeliverables({ history: history[0], label: 'publish' }),
      app.nodeDeliverables({ id: 'publish', visits: [{ attempts: [{ row: { history: history[0], label: 'publish' } }] }] })];
    for (const [item] of lists) {
      assert.equal(item.file.capture?.download, path, source);
      assert.equal(item.file.capture?.view, path && path + '?view=1', source);
    }
  }
});

function setup(initial) {
  const handlers = new Map();
  globalThis.EventSource = class {
    addEventListener(name, fn) { handlers.set(name, fn); }
    close() {}
  };
  globalThis.requestAnimationFrame = () => 1;
  const app = globalThis.kontora();
  Object.assign(app, { selectedTicket: initial, activeTab: 'summary', tickets: [app.boardEntry(initial)],
    ticketSources: [{ id: 'secondary', available: true }], ticketSourcesLoaded: true, pluginInvalidate() {} });
  app.connectSSE();
  return { app, emit: data => handlers.get(data.source ? 'secondary_ticket_updated' : 'ticket_updated')({ data: JSON.stringify(data) }) };
}
const reply = data => ({ ok: true, json: async () => data });

for (const source of [undefined, 'secondary']) test(`only a changed outputs revision refetches open ${source || 'primary'} detail`, async t => {
  const initial = { ...ticket('one', report, { ci: [check] }), source };
  initial.history[0].captures = [{ id: 'artifacts-0' }];
  initial.graph_execution.previous_executions = [{ execution_id: 'old', transitions: [edge(report)] }];
  const { app, emit } = setup(initial);
  const compact = { ...ticket('one'), source };
  compact.graph_execution.previous_executions = [{ execution_id: 'old', transitions: [edge()] }];
  const requests = [];
  let full = { ...ticket('two', report, { ci: [{ ...check, status: 'passed' }] }), source };
  t.mock.method(globalThis, 'fetch', async url => { requests.push(url); return reply(full); });
  emit({ ...compact, id: 'other', outputs_revision: 'unrelated' });
  emit(compact);
  await setImmediate();
  assert.deepEqual(requests, []);
  assert.deepEqual(app.selectedTicket.history[0].outputs, report);
  assert.equal(app.selectedTicket.history[0].captures[0].id, 'artifacts-0');
  assert.equal(app.selectedTicket.graph_execution.transitions[0].outputs.ci[0].status, 'failed');
  assert.deepEqual(app.selectedTicket.graph_execution.previous_executions[0].transitions[0].outputs, report);
  emit({ ...compact, outputs_revision: 'two' });
  await setImmediate();
  assert.deepEqual(requests, [app.ticketURL(initial)]);
  assert.equal(app.selectedTicket.graph_execution.transitions[0].outputs.ci[0].status, 'passed');
  assert.equal(app.activeTab, 'summary');
  full = { ...ticket(undefined), source };
  emit(full);
  await setImmediate();
  assert.equal(requests.length, 2);
  assert.deepEqual(app.ticketDeliverables(), [], 'a removed report stays removed');
});

test('an archived ticket reloads a replacement report without leaving the overlay', async t => {
  const archived = record => ({ ...record, status: 'archived' });
  const { app, emit } = setup(archived(ticket('old', report)));
  Object.assign(app, { currentView: 'archive', _archiveDetailId: 'report', archiveTab: 'summary' });
  const updated = archived(ticket('new', { issues: [{ title: 'Follow up', url }] }));
  t.mock.method(globalThis, 'fetch', async () => reply(updated));
  emit(archived(ticket('new')));
  await setImmediate();
  assert.equal(app.archiveDetailOpen(), true);
  assert.equal(app.archiveTab, 'summary');
  assert.deepEqual(app.ticketDeliverables().map(item => item.report.title), ['Follow up']);
});

test('a failed refresh retries on the next event and does not restore deleted captures while editing', async t => {
  const draft = record => ({ ...record, status: 'open', can_edit: true });
  const initial = draft(ticket('one', report));
  initial.history[0].captures = [{ id: 'artifacts-0' }];
  const { app, emit } = setup(initial);
  Object.assign(app, { editing: true, editForm: { body: 'unsaved' } });
  let fail = true;
  t.mock.method(globalThis, 'fetch', async () => fail ? { ok: false, status: 500 } : reply(draft(ticket('two', report))));
  emit(draft(ticket('two')));
  await setImmediate();
  assert.ok(app.ticketDetailRefreshError);
  assert.equal(app.selectedTicket.history[0].captures, undefined);
  fail = false;
  emit(draft(ticket('two')));
  await setImmediate();
  assert.equal(app.ticketDetailRefreshError, null);
  assert.deepEqual(app.selectedTicket.history[0].outputs, report);
  assert.equal(app.selectedTicket.history[0].captures, undefined);
  assert.equal(app.editForm.body, 'unsaved');
  assert.equal(app.editing, true);
});

test('an event overtaking a refresh repeats the read, and navigation discards the reply', async t => {
  const { app, emit } = setup(ticket('one', report));
  const pending = [];
  t.mock.method(globalThis, 'fetch', () => new Promise(resolve => pending.push(resolve)));
  emit(ticket('two'));
  emit(ticket('three'));
  assert.equal(pending.length, 1);
  pending.shift()(reply(ticket('two', report)));
  await setImmediate();
  assert.equal(pending.length, 1);
  assert.equal(app.selectedTicket.outputs_revision, 'three');
  app.selectedTicket = { id: 'different' };
  pending.shift()(reply(ticket('three', report)));
  await setImmediate();
  assert.deepEqual(app.selectedTicket, { id: 'different' });
});
