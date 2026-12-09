import assert from 'node:assert/strict';
import test from 'node:test';
import { botMemoryDiff, kontoraBots, parseBotsRoute } from '../ui/bots.js';

for (const [id, options, path, pick, expected] of [
  ['', { mode: 'new' }, '/bots/new', 'botsMode', 'new'],
  ['new', {}, '/bots/%6Eew', 'botsId', 'new'],
  ['scout', { mode: 'edit' }, '/bots/scout/edit', 'botsMode', 'edit'],
  ['scout', { chat: true, turn: 8 }, '/bots/scout/chat?turn=8', 'botsChatHighlight', 8],
  ['scout', { tab: 'memory', revision: 0 }, '/bots/scout?tab=memory&revision=0', 'botsMemorySelected', 0],
  ['scout', { run: { automation_id: 'a', run: 2 } }, '/bots/scout/runs/a/2', 'botsRun', { automation_id: 'a', run: '2' }],
]) {
  test(`Bots route ${path} round trips`, () => {
    assert.equal(kontoraBots().botsHash(id, options), '#' + path);
    assert.deepEqual(parseBotsRoute(path)[pick], expected);
  });
}

test('Malformed chat turn and memory revision do not become links', () => {
  assert.equal(parseBotsRoute('/bots/scout/chat?turn=2e3').botsChatHighlight, null);
  assert.equal(parseBotsRoute('/bots/scout?tab=memory&revision=-1').botsMemorySelected, null);
});

for (const [before, after, expected] of [
  ['', '', []],
  ['', 'learned', [['add', 'learned']]],
  ['learned', '', [['del', 'learned']]],
  ['first\nbefore\nkeep\nold\nlast', 'first\nafter\nkeep\nnew\nlast', [
    ['same', 'first'], ['del', 'before'], ['add', 'after'], ['same', 'keep'], ['del', 'old'], ['add', 'new'], ['same', 'last'],
  ]],
]) {
  test(`Compare memory ${JSON.stringify(before)} with ${JSON.stringify(after)}`, () => {
    assert.deepEqual(botMemoryDiff(before, after).map(({ kind, text }) => [kind, text]), expected);
  });
}
