import assert from 'node:assert/strict';
import test from 'node:test';
import '../ui/index.js';

globalThis.window = { innerWidth: 850, matchMedia: () => ({ matches: false }) };
globalThis.localStorage = { getItem: () => null, setItem() {} };
globalThis.document = { documentElement: { dataset: {} }, getElementById: () => null };

function setup(t, key, { hidden = false, reduceMotion = false } = {}) {
  const app = globalThis.kontora();
  const actions = [];
  const heading = { focus: options => actions.push(['focus', options.preventScroll]) };
  const column = {
    getClientRects: () => hidden ? [] : [{}],
    scrollIntoView: options => actions.push(['scroll', options.behavior]),
    querySelector: selector => selector === '.col-head' ? heading : null,
  };
  t.mock.method(window, 'matchMedia', () => ({ matches: reduceMotion }));
  t.mock.method(document, 'getElementById', id => id === 'col-' + key && !app.isCollapsed(key)
    ? { closest: selector => selector === '.kanban-col' ? column : null } : null);
  const frames = [];
  t.mock.method(globalThis, 'requestAnimationFrame', callback => frames.push(callback));
  Object.assign(app, {
    $nextTick: async callback => callback?.(),
    writeHash() {}, mobileBeforeNavigate() {},
    renderColumn() {},
  });
  app.toggleColumnCollapsed(key);
  return { app, actions, frames, show: () => { hidden = false; } };
}

globalThis.requestAnimationFrame = () => { throw new Error('unexpected animation frame'); };

for (const resume of ['save', 'discard', 'keep editing', 'failed save']) {
  test(`running pill retains its destination across dirty Settings / ${resume}`, async t => {
    const { app, actions, frames, show } = setup(t, 'in_progress', { hidden: true });
    let dirty = true;
    Object.assign(app, {
      currentView: 'settings',
      settingsDirty: () => dirty,
      discardSettings() { dirty = false; },
      async saveSettings() {
        if (resume === 'failed save') return false;
        dirty = false;
        return true;
      },
    });
    assert.equal(await app.showInProgress(), false);
    assert.equal(app.settingsGuard, true);
    assert.equal(app.isCollapsed('in_progress'), true);
    assert.deepEqual(actions, []);

    const continuation = resume === 'keep editing' ? app.settingsGuardKeepEditing()
      : resume === 'discard' ? app.settingsGuardDiscard() : app.settingsGuardSave();
    if (resume === 'save' || resume === 'discard') {
      await new Promise(resolve => setImmediate(resolve));
      assert.equal(app.currentView, 'board');
      assert.equal(app.isCollapsed('in_progress'), false);
      assert.deepEqual(actions, [], 'wait for the x-show to become visible');
      show();
      frames.shift()();
      frames.shift()();
      await continuation;
      assert.deepEqual(actions, [['scroll', 'smooth']]);
    } else {
      await continuation;
      assert.equal(app.currentView, 'settings');
      assert.equal(app.isCollapsed('in_progress'), true);
      assert.deepEqual(actions, []);
    }
  });
}

test('rail expansion scrolls before focusing the expanded header', async t => {
  const { app, actions } = setup(t, 'open');
  await app.expandBoardColumn('open', { focus: true });
  assert.equal(app.isCollapsed('open'), false);
  assert.deepEqual(actions, [['scroll', 'auto'], ['focus', true]]);
});

test('column reveal respects reduced motion and abandons a stale navigation', async t => {
  const { app, actions, frames, show } = setup(t, 'in_progress', { hidden: true, reduceMotion: true });
  const pending = app.showInProgress();
  await new Promise(resolve => setImmediate(resolve));
  ++app._navigationSeq;
  show();
  frames.shift()();
  frames.shift()();
  await pending;
  assert.deepEqual(actions, []);
  await app.showInProgress();
  assert.deepEqual(actions, [['scroll', 'auto']]);
});

test('secondary cards escape the machine name and keep the folder in the tooltip', () => {
  const app = globalThis.kontora();
  app.ticketSources = [{ id: 'team', path: '/mnt/teams/<infra>', name: 'Studio "A" <remote>' }];
  const primary = { id: 'same-id', status: 'open', kontora: true, title: 'Same title' };
  const col = { key: 'open' };
  const html = app._cardHTML({ ...primary, source: 'team', can_edit: true }, col);
  assert.match(html, /class="kt-foot-machine machine-tag"[^>]*data-machine="Studio &quot;A&quot; &lt;remote&gt;" title="From \/mnt\/teams\/&lt;infra&gt;\.[^"]*"[^>]*>.*<span class="truncate">Studio &quot;A&quot; &lt;remote&gt;<\/span>/);
  assert.doesNotMatch(html, /card-source/);
  assert.match(html, /aria-description="From \/mnt\/teams\/&lt;infra&gt;\. This daemon can’t run it or change its status\."/);
  assert.doesNotMatch(html, /Read-only/i);
  assert.doesNotMatch(app._cardHTML(primary, col), /machine-tag|aria-description/);
});

test('only active runs with a known foreign owner get a remote card marker', () => {
  const app = globalThis.kontora();
  app.ticketSources = [{ id: 'team', path: '/mnt/team', name: 'studio' }];
  const cases = [
    { name: 'foreign owner', owner: 'studio', remote: 'studio' },
    { name: 'same machine', owner: 'laptop' },
    { name: 'exact case comparison', owner: 'Laptop', remote: 'Laptop' },
    { name: 'no owner' },
    { name: 'blank owner', owner: ' \t' },
    { name: 'no serving name', local: '', owner: 'this machine' },
    { name: 'blank serving name', local: ' \t', owner: 'studio' },
    { name: 'source is not the owner', source: 'team', owner: 'laptop' },
    { name: 'different source and owner', source: 'team', owner: 'builder', remote: 'builder' },
    { name: 'active custom status', status: 'deploying', active: true, owner: 'studio', remote: 'studio' },
    { name: 'inactive progress status', status: 'in_progress', active: false, owner: 'studio' },
    ...['todo', 'paused', 'open', 'human_review', 'parked', 'archived'].map(status => ({
      name: status, status, active: false, owner: 'studio', source: 'team',
    })),
  ];
  for (const { name, local = 'laptop', owner, source, status = 'in_progress', active, remote = '' } of cases) {
    app.configCache = { instance_name: local };
    const ticket = { id: 'test-run', title: 'Run', status, source, claimed_by: owner, execution_active: active };
    assert.equal(app.remoteRunOwner(ticket), remote, name);
    const html = app._cardHTML(ticket, { key: status });
    assert.equal(/\sdata-remote\b/.test(html), !!remote, name);
    if (remote) assert.ok(html.includes(`<span class="truncate">${remote}</span>`), name);
  }
  app.configCache = null;
  assert.equal(app.localMachineName(), 'this machine');
  assert.equal(app.localMachineName(''), '');
});

test('the footer escapes the owner and only source buttons filter', () => {
  const app = globalThis.kontora();
  app.configCache = { instance_name: 'laptop' };
  const owner = 'Studio "A" <remote>';
  const escaped = 'Studio &quot;A&quot; &lt;remote&gt;';
  const ticket = { id: 'test-run', title: 'Run', status: 'in_progress', claimed_by: owner, kontora: true };
  const col = { key: 'in_progress' };
  for (const source of [undefined, 'shared', 'owner']) {
    app.ticketSources = [
      { id: 'shared', path: '/mnt/shared', name: 'Shared folder' },
      { id: 'owner', path: '/mnt/owner', name: owner },
    ];
    const html = app._cardHTML({ ...ticket, source }, col);
    assert.doesNotMatch(html, /Studio "A" <remote>/);
    assert.ok(html.includes(`<span class="truncate">${escaped}</span>`));
    assert.equal((html.match(/kt-foot-machine/g) || []).length, 1);
    if (source === 'owner') {
      assert.ok(html.includes(`class="kt-foot-machine machine-tag"`));
      assert.ok(html.includes(`data-machine="${escaped}" title="From /mnt/owner.`));
    } else {
      const title = source === 'shared' ? `Last reported run owner: ${escaped} · Source folder: /mnt/shared` : escaped;
      assert.ok(html.includes(`<span class="kt-foot-machine" title="${title}">`));
      assert.doesNotMatch(html, /data-machine=/);
    }
  }
});

test('machine colors match by full name and honor folder overrides without stale cards', () => {
  const app = globalThis.kontora();
  const name = 'mac-studio.local';
  const source = { id: 'studio', name, path: '/studio', available: true };
  const ticket = { id: 'kon-test', title: 'Review', status: 'open', source: source.id };
  const col = { key: 'open' };
  app.configCache = { instance_name: name };
  app.ticketSources = [source];
  const original = app._cardSig(ticket, col);
  assert.equal(app.localMachineLabel(), 'mac-studio');
  assert.equal(app.localMachineHue(), 'mauve');
  assert.equal(app.machineHue(ticket), app.localMachineHue());

  app.configCache = { instance_name: 'laptop' };
  source.instance_color = 'amber';
  assert.notEqual(app._cardSig(ticket, col), original);
  assert.match(app._cardHTML(ticket, col), /class="kt-foot-machine machine-tag"[^>]+data-pipe-color="amber"/);
  assert.equal(app.machineRows().find(row => !row.local)?.hue, 'amber');
});

test('the review-age tooltip and render signature distinguish equal timestamps from different fields', () => {
  const app = globalThis.kontora();
  const date = '2026-05-19T09:00:00Z';
  const col = { key: 'human_review' };
  const tickets = ['finished_at', 'updated_at', 'created_at'].map(field => ({ id: 'same-id', status: col.key, [field]: date }));
  for (const [i, label] of ['Finished', 'Updated', 'Created'].entries()) {
    assert.ok(app._cardHTML(tickets[i], col).includes(`data-finished="${date}" data-tip-t="${label}: `));
  }
  assert.equal(new Set(tickets.map(ticket => app._cardSig(ticket, col))).size, tickets.length);
});
