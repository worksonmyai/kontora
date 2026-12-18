import assert from 'node:assert/strict';
import test from 'node:test';
import { loadRecentTemplates, rememberTemplate, templateChoices, templateGroups } from '../ui/template_choices.js';

const templates = [
  { id: 'audit', name: 'Audit', group: 'Review', projects: ['api'] },
  { id: 'bug', name: 'Bug', sources: ['ticket'] },
  { id: 'docs', name: 'Docs', group: 'Writing' },
  { id: 'review', name: 'Review PR', group: 'Review', sources: ['pull_request'] },
];

function memoryStorage() {
  const data = new Map();
  return { getItem: key => data.get(key) ?? null, setItem: (key, value) => data.set(key, String(value)), data };
}

test('every surface gets the same eligible templates in group order', () => {
  const ids = options => templateChoices(templates, options).map(t => t.id);
  assert.deepEqual(ids({}), ['audit', 'review', 'docs', 'bug'], 'no project yet: groups first, ungrouped last');
  assert.deepEqual(ids({ project: 'web' }), ['review', 'docs', 'bug'], 'a scoped template is hidden for another project');
  assert.deepEqual(ids({ project: '' }), ['review', 'docs', 'bug'], 'and for a path outside every project');
  assert.deepEqual(ids({ project: 'api' }), ['audit', 'review', 'docs', 'bug']);
  assert.deepEqual(ids({ source: 'pull_request' }), ['review']);
  assert.deepEqual(ids({ project: 'web', keep: 'audit' }), ['audit', 'review', 'docs', 'bug'], 'the selected template stays listed');
  const groups = templateGroups(templateChoices(templates, { recent: ['docs', 'bug'] }));
  assert.deepEqual(groups.map(g => [g.label, g.items.map(t => t.id)]), [['Recent', ['docs', 'bug']], ['Review', ['audit', 'review']]]);
});

test('recent template IDs are kept per board and never hold values', () => {
  const storage = memoryStorage();
  const boardA = { tickets_dir: '/boards/a' }, boardB = { tickets_dir: '/boards/b' };
  for (const id of ['one', 'two', 'one', 'three', 'four', 'five', 'six']) rememberTemplate(boardA, id, storage);
  assert.deepEqual(loadRecentTemplates(boardA, storage), ['six', 'five', 'four', 'three', 'one']);
  assert.deepEqual(loadRecentTemplates(boardB, storage), []);
  rememberTemplate(boardB, 'other', storage);
  assert.deepEqual(loadRecentTemplates(boardA, storage).length, 5);
  assert.deepEqual([...storage.data.values()].map(v => JSON.parse(v)), [['six', 'five', 'four', 'three', 'one'], ['other']]);
  storage.setItem('kontora-recent-templates:/boards/a', '{"not":"a list"}');
  assert.deepEqual(loadRecentTemplates(boardA, storage), []);
});
