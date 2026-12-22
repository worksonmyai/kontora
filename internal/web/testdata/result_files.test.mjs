import assert from 'node:assert/strict';
import test from 'node:test';
import { collectDeliverables, formatCaptureSize } from '../ui/detail_markup/deliverables.js';
import { kontoraNotes } from '../ui/notes.js';
import { DETAIL_NOTES } from '../ui/detail_markup/notes.js';

const row = (historyIndex, history, extra = {}) => ({ historyIndex, label: 'run ' + historyIndex, history: { run_outcome: 'complete', ...history }, ...extra });
const files = items => items.filter(item => item.file).map(item => [item.key, item.source, item.file.capture?.preview ?? null, item.file.capture?.download ?? null]);

test('saved files appear latest first with earlier executions labeled', () => {
  const rows = [
    row(0, { invocation_id: 'inv-old', workflow_execution_id: 'old', outputs: { documents: [{ title: 'Plan', path: 'docs/plan.md' }] },
      captures: [{ id: 'documents-0', output: 'documents', index: 0, path: 'docs/plan.md', size: 12, sha256: 'a'.repeat(64), media_type: 'text/markdown' }] }),
    row(1, { invocation_id: 'inv-new', workflow_execution_id: 'new', outputs: {
      artifacts: [{ name: 'Home', path: 'shots/home.png' }, { name: 'Walkthrough', path: 'out/demo.webm' }, { name: 'Gone', path: 'out/gone.zip' }],
      documents: [{ title: 'Plan', path: 'docs/plan.md' }, { title: 'Runbook', url: 'https://docs.example.test/runbook' }],
    }, captures: [
      { id: 'artifacts-0', output: 'artifacts', index: 0, path: 'shots/home.png', size: 2048, sha256: 'b'.repeat(64), media_type: 'image/png' },
      { id: 'artifacts-1', output: 'artifacts', index: 1, path: 'out/demo.webm', size: 4096, sha256: 'c'.repeat(64), media_type: 'video/webm' },
      { id: 'documents-0', output: 'documents', index: 0, path: 'docs/plan.md', size: 20, sha256: 'd'.repeat(64), media_type: 'text/markdown' },
    ] }),
  ].sort((a, b) => b.historyIndex - a.historyIndex);
  const base = '/api/tickets/kon-res/runs/inv-new/files/';
  assert.deepEqual(files(collectDeliverables(rows, 'new', '/api/tickets/kon-res/runs/')), [
    ['file:path:shots/home.png', 'run 1', 'image', base + 'artifacts-0'],
    ['file:path:out/demo.webm', 'run 1', 'video', base + 'artifacts-1'],
    ['file:path:out/gone.zip', 'run 1', null, null],
    ['file:path:docs/plan.md', 'run 1', '', base + 'documents-0'],
    ['file:url:https://docs.example.test/runbook', 'run 1', null, null],
  ]);
  const older = collectDeliverables([rows[1]], 'new', '/api/tickets/kon-res/runs/');
  assert.deepEqual(files(older), [['file:path:docs/plan.md', 'run 0 · previous execution', '', '/api/tickets/kon-res/runs/inv-old/files/documents-0']]);
  assert.equal(formatCaptureSize(2048), '2.0 KiB');
});

test('imported, folder and unsafe reports never produce a request', () => {
  const capture = { id: 'artifacts-0', output: 'artifacts', index: 0, path: 'a.png', size: 1, sha256: 'a'.repeat(64), media_type: 'image/png' };
  const outputs = { artifacts: [{ name: 'Shot', path: 'a.png' }], documents: [
    { title: 'Script', url: 'javascript:alert(1)' }, { title: 'Plain', url: 'http://docs.example.test' },
    { title: 'Secret', url: 'https://user:pass@docs.example.test/x' }, { title: 'Signed', url: 'https://docs.example.test/x?sig=1' },
  ] };
  const runsURL = '/api/tickets/kon-res/runs/';
  for (const [name, rows, url] of [
    ['imported', [row(0, { invocation_id: 'inv', imported: true, outputs, captures: [capture] }, { imported: true })], runsURL],
    ['ticket folder', [row(0, { invocation_id: 'inv', outputs, captures: [capture] })], ''],
    ['capture for another index', [row(0, { invocation_id: 'inv', outputs, captures: [{ ...capture, index: 3 }] })], runsURL],
    ['forged capture id', [row(0, { invocation_id: 'inv', outputs, captures: [{ ...capture, id: '../manifest.json' }] })], runsURL],
  ]) {
    const items = collectDeliverables(rows, '', url);
    assert.deepEqual(items.map(item => [item.key, item.file.capture]), [['file:path:a.png', null]], name);
  }
});

test('Copy Markdown copies the source text and falls back to manual selection', async () => {
  const notes = kontoraNotes();
  const state = Object.defineProperties({}, Object.getOwnPropertyDescriptors(notes));
  const copied = [];
  let clipboard = true;
  state.workflowCopy = async text => { copied.push(text); return clipboard; };
  const note = { id: 'n1', text: '**Bold** and `code`', author: 'Ana', at: '2026-01-01T00:00:00Z' };
  await state.noteCopyMarkdown(note);
  assert.deepEqual(copied, ['**Bold** and `code`']);
  assert.equal(state.noteCopyFailed, null);
  clipboard = false;
  await state.noteCopyMarkdown(note);
  assert.equal(state.noteCopyFailed, 'n1');
  // The control is outside the edit-only actions, so read-only tickets keep it.
  const copyButton = DETAIL_NOTES.match(/<button[^>]*data-note-copy[^>]*>/g);
  assert.equal(copyButton.length, 2);
  for (const b of copyButton) assert.doesNotMatch(b, /x-show|ticketCanEdit/);
  assert.match(DETAIL_NOTES, /<textarea readonly[^>]*data-note-copy-source[^>]*:value="item\.note\.text"/);
});

test('an event without older outputs keeps the reports the detail already read', async () => {
  const { keepReportedOutputs } = await import('../ui/tickets.js');
  const full = { documents: [{ title: 'Plan', path: 'docs/plan.md' }], commit: { sha: 'a'.repeat(40), subject: 'Change' } };
  const captures = [{ id: 'documents-0', output: 'documents', index: 0 }];
  const previous = [{ invocation_id: 'inv-1', outputs: full, captures }, { invocation_id: 'inv-2' }];
  const stripped = [{ invocation_id: 'inv-1', outputs: { commit: full.commit } }, { invocation_id: 'inv-2' }, { invocation_id: 'inv-3', outputs: { documents: [] } }];
  const kept = keepReportedOutputs(previous, stripped);
  assert.equal(kept[0].outputs, full);
  assert.equal(kept[0].captures, captures);
  assert.equal(kept[1], stripped[1]);
  assert.equal(kept[2], stripped[2]);
  const unchanged = [{ invocation_id: 'inv-1', outputs: full, captures }];
  assert.equal(keepReportedOutputs(previous, unchanged), unchanged, 'a complete update keeps its identity');
  const replaced = [{ invocation_id: 'inv-9', outputs: { commit: full.commit } }];
  assert.equal(keepReportedOutputs(previous, replaced), replaced, 'another run never inherits a report');
});
