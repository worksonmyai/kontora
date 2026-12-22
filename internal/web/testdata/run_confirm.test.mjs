import assert from 'node:assert/strict';
import test from 'node:test';
import '../ui/index.js';

const holder = { id: 'prereq', direction: 'upstream', holds_chain: true, status: 'open' };
const savedPreview = { stages: ['code', 'push'], agent: 'stage-agent', branch: 'feature', repo: '/repo' };
const actionPreview = { ...savedPreview, kind: 'action', stages: ['publish'], agent: undefined,
  action_mode: 'release/publish', config_revision: 10 };

globalThis.window = { innerWidth: 1280, matchMedia: () => ({ matches: false }) };
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
globalThis.document = { documentElement: { dataset: {} }, getElementById: () => null };

function setup(fields = {}, { nodes = [], tickets = [], secondary = [] } = {}) {
  const app = globalThis.kontora();
  const ticket = { id: 'subject', status: 'open', kontora: true, title: 'Main ticket', run_preview: savedPreview, ...fields };
  Object.assign(app, {
    selectedTicket: { description: '', edit_revision: 'subject:original', ...ticket }, tickets: [ticket, ...tickets], secondaryTickets: secondary,
    chain: { id: ticket.id, nodes },
    configCache: { default_agent: 'daemon-agent', projects: [{ name: 'Repo', path: '/repo', agent: 'project-agent' }] },
    $refs: {}, $nextTick: async () => {},
    recomputeBoard() {}, showToast() {},
  });
  return app;
}

function stubFetch(t, app, reply) {
  const requests = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    const method = options?.method || 'GET';
    requests.push({ url, method, body: options?.body });
    const id = url.split('/')[3];
    const ticket = app.lifecycleResolve(id);
    assert.ok(ticket, 'request uses a known primary identity: ' + url);
    const response = reply ? reply(ticket, method) : ticket;
    return { ok: true, json: async () => response };
  });
  return requests;
}

const writes = requests => requests.filter(({ method }) => method !== 'GET');
const branchInput = { type: 'git_branch', project: 'Repo', branch: 'feature', source: 'local',
  sha: 'a'.repeat(40), origin_sha: '', base: 'main', base_sha: 'b'.repeat(40) };

test('queue reason identifies blockers without treating readiness as scheduler admission', () => {
  const cases = [
    ['upstream wins', { blockers: ['direct'] }, [holder], 'blocked', 'prereq'],
    ['downstream holder does not block', { blockers: ['direct'] }, [{ ...holder, direction: 'downstream' }], 'blocked', 'direct'],
    ['payload before chain loads', { blockers: ['direct'], ready: true }, [], 'blocked', 'direct'],
    ['ready', { ready: true }, [], 'queued'],
    ['not ready', {}, [], 'queued'],
    ['stale holder after blockers clear', {}, [holder], 'queued'],
    ['not queued', { status: 'open', ready: true }, [holder], undefined],
    ['execution already active', { execution_active: true, ready: true }, [holder], undefined],
  ];
  for (const [name, fields, nodes, kind, id] of cases) {
    const app = setup({ status: 'todo', ...fields }, { nodes });
    const reason = app.queueReason(app.selectedTicket);
    assert.equal(reason?.kind, kind, name);
    assert.equal(reason?.id, id, name);
  }
});

test('blocker references preserve source and ignore another ticket’s chain', () => {
  const primary = { id: 'prereq', status: 'open', kontora: true };
  const external = { id: 'prereq', source: 'other', status: 'paused', title: 'External blocker' };
  const app = setup({ blockers: ['prereq'], deps: [external] }, { tickets: [primary], secondary: [external] });
  assert.equal(app.ticketKey(app.ticketBlocker(app.selectedTicket).ref), 'other/prereq');
  assert.equal(app.ticketBlocker(app.selectedTicket).status, 'paused');
  app.chain.nodes = [{ ...holder, source: 'other', status: 'paused' }];
  assert.equal(app.ticketKey(app.ticketBlocker(app.selectedTicket).ref), 'other/prereq');
  app.chain.nodes = [holder];
  assert.equal(app.ticketKey(app.ticketBlocker(app.selectedTicket).ref), 'prereq');
  const unrelated = { ...app.selectedTicket, source: 'other', blockers: ['unknown'], deps: [] };
  const blocker = app.ticketBlocker(unrelated);
  assert.equal(app.ticketKey(blocker.ref), 'other/unknown');
  assert.equal(app.relationKnown(blocker.ref), false);
});

test('Run confirmation describes what Retry does for a disarmed blocker wait', () => {
  const ref = { ...holder, status: 'paused' };
  const blocker = { ...ref, kontora: true, graph_execution: { wait_authority: true, wait: { kind: 'timer', phase: 'pending', disarmed: true } } };
  const app = setup({}, { nodes: [ref], tickets: [blocker] });
  app.runConfirmPreview = { blocker: { id: ref.id, ref } };
  assert.equal(app.runConfirmView().blocker.action, 'Rearm wait for prereq');
  blocker.graph_execution.wait.phase = 'ready';
  assert.equal(app.runConfirmView().blocker.action, 'Resume visit for prereq');
});

test('run preview shows daemon selection and never enables a broken pipeline', async t => {
  const cases = [
    ['legacy', savedPreview, ''],
    ['artifact', { ...savedPreview, kind: 'artifact', stages: ['walkthrough'] }, 'Workflow graph · artifact'],
    ['check', { ...savedPreview, kind: 'check', stages: ['resume-check'], agent: undefined }, 'Workflow graph · check (no agent)'],
    ['action', actionPreview, 'Workflow graph · plugin action release/publish (no agent)'],
    ['condition', { ...savedPreview, kind: 'condition', stages: ['choose'], agent: undefined }, 'Workflow graph · next: command condition'],
    ['rework', { ...savedPreview, kind: 'rework', stages: ['rework'], agent: 'review-agent' }, 'Plannotator rework'],
    ['missing pipeline', { error: 'unknown pipeline' }, ''],
  ];
  for (const [name, run_preview, kind] of cases) {
    await t.test(name, async st => {
      const app = setup({ run_preview });
      const requests = stubFetch(st, app);
      await app.openRunConfirm(app.selectedTicket);
      const preview = app.runConfirmView();
      assert.equal(preview.kind, kind);
      assert.deepEqual(preview.stages, run_preview.stages || []);
      assert.equal(preview.agent, run_preview.agent || '');
      assert.equal(preview.repo, run_preview.repo || '');
      assert.equal(preview.branch, run_preview.branch || '');
      assert.equal(preview.error, run_preview.error || '');
      if (run_preview.error) {
        assert.equal(await app.confirmRun(), undefined);
        assert.deepEqual(writes(requests), []);
      }
    });
  }
});

test('missing workflow inputs prevent both direct and reviewed run requests', async t => {
  const app = setup({ pipeline: 'check-pr' });
  app.configCache.pipeline_infos = [{ name: 'check-pr', inputs: [{ id: 'pull_request', type: 'github_pr', required: true }] }];
  const requests = stubFetch(t, app);
  const result = await app.dispatchLifecycle(app.selectedTicket, 'start');
  assert.equal(result.outcome, 'refused');
  assert.match(result.error, /check-pr needs a pull request/);
  await app.openRunConfirm(app.selectedTicket);
  assert.match(app.runConfirmView().error, /check-pr needs a pull request/);
  assert.equal(await app.confirmRun(), undefined);
  assert.deepEqual(writes(requests), []);
});

test('managed Open uses the popover, restores focus, and posts bodyless /run from saved settings', async t => {
  for (const blocked of [true, false]) {
    await t.test(blocked ? 'blocked' : 'ready', async st => {
      const fields = { blockers: blocked ? ['prereq'] : [] };
      const app = setup(fields);
      const requests = stubFetch(st, app, (ticket, method) => method === 'POST' ? { ...ticket, status: 'todo' } : ticket);
      const focus = [];
      app.$refs = { runConfirmTrigger: { focus: () => focus.push('trigger') }, runConfirmPrimary: { focus: () => focus.push('primary') } };
      await app.startEditing();
      assert.equal(app.editing, true);
      await app.openRunConfirm(app.selectedTicket);
      assert.equal(app.runConfirmOpen, true);
      assert.deepEqual(focus, ['primary']);
      assert.deepEqual(writes(requests), []);
      app.closeRunConfirm(true);
      assert.equal(app.runConfirmOpen, false);
      assert.deepEqual(focus, ['primary', 'trigger']);
      await app.openRunConfirm(app.selectedTicket);
      const result = await app.confirmRun();
      assert.equal(result.outcome, 'success');
      assert.equal(result.command, 'queue-saved');
      assert.deepEqual(writes(requests), [{ url: '/api/tickets/subject/run', method: 'POST', body: undefined }]);
      assert.equal(app.initModal, false);
      assert.equal(app.runConfirmOpen, false);
      assert.equal(app.queueReason(app.selectedTicket).kind, blocked ? 'blocked' : 'queued');
    });
  }
});

function studioTicket(app, fields = {}) {
  const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
  app.ticketSources = [server];
  const ticket = { ...app.tickets[0], source: server.id, can_control: true, can_annotate: true, ...fields };
  app.secondaryTickets = [ticket];
  app._ownerConfigs[server.id] = { custom_statuses: ['studio_only'] };
  return ticket;
}

test('only an online, permitted direct peer offers a transfer', async t => {
  const app = setup();
  const remote = studioTicket(app);
  const local = app.selectedTicket;
  const pending = Promise.withResolvers();
  t.mock.method(app, 'transferRequest', async (action, { source }) => {
    assert.equal(action, 'capabilities');
    if (source !== 'primary') throw new Error('not supported');
    return pending.promise;
  });
  const old = app.refreshTransferCapabilities(app.ticketSources);
  await app.refreshTransferCapabilities([]);
  pending.resolve({ enabled: true });
  await old;
  assert.deepEqual(app.transferChoices(local), []);
  await app.refreshTransferCapabilities(app.ticketSources);
  assert.deepEqual(app.transferChoices(local), [{ destination: remote.source, label: 'Move to Studio…' }]);
  assert.deepEqual(app.transferChoices(remote), []);
  assert.deepEqual(app.transferChoices({ ...local, invocation_id: 'previous' }), app.transferChoices(local));
  for (const fields of [{ source: 'folder' }, { kind: 'epic' }, { scheduled_at: 'later' }, { status: 'todo' },
    { status: 'paused', invocation_id: 'previous' }, { invocation_id: 'previous', execution_active: true },
    { execution_active: true }, { graph_execution: { wait: {} } }, { can_control: false }, { inputs: { doc: { type: 'file' } } }]) {
    assert.deepEqual(app.transferChoices({ ...local, ...fields }), []);
  }
  app.ticketSources[0].available = false;
  assert.deepEqual(app.transferChoices(local), []);
});

test('a stale transfer preview cannot authorize a move', async t => {
  for (const mode of ['dismissed', 'wrong source', 'edited again', 'revision changed', 'queued', 'new draft', 'new config', 'server rejected']) await t.test(mode, async t => {
    const app = setup({ path: '/repo' });
    const remote = studioTicket(app);
    const destination = remote.source;
    app.transferRoutes = [{ source: 'primary', destination }];
    t.mock.method(app, 'loadOwnerConfig', async () => app.ownerConfig(remote));
    const calls = [];
    t.mock.method(app, 'transferRequest', async (action, request) => {
      calls.push(action);
      if (mode === 'dismissed') app.closeMoveRun();
      if (action === 'confirm') throw Object.assign(new Error('Source changed'), { refused: true });
      return { revision: mode === 'revision changed' && request.settings ? 'new' : 'old', review: 'review',
        ticket: mode === 'wrong source' ? app.selectedTicket : remote };
    });
    await app.openMoveRun(app.selectedTicket, { destination });
    if (mode === 'edited again' || mode === 'revision changed') {
      await app.toggleMoveRunEdit();
      app.moveRunDraft.path = '/other';
      await app.toggleMoveRunEdit();
      if (mode === 'edited again') app.moveRunDraft.path = '/different';
    }
    if (mode === 'queued') app.tickets[0].status = 'todo';
    if (mode === 'new draft') app.selectedTicket.edit_revision = 'new description';
    if (mode === 'new config') app._ownerConfigs[destination].revision = 2;
    await app.confirmMoveRun(true);
    assert.equal(calls.filter(action => action === 'confirm').length, mode === 'server rejected' ? 1 : 0);
    if (mode === 'server rejected') assert.equal(app.moveRunError, 'Source changed');
    assert.equal(app.pendingTransfers.length, 0);
    assert.equal(app.claimSubmitting, false);
    if (mode === 'dismissed') assert.equal(app.transferReview, null);
  });
});

test('a lost confirmation saves just the status query and never replays the run', async t => {
  const app = setup({ path: '/repo' });
  const remote = studioTicket(app);
  const destination = remote.source;
  app.transferRoutes = [{ source: 'primary', destination }];
  t.mock.method(app, 'loadOwnerConfig', async () => app.ownerConfig(remote));
  t.mock.method(localStorage, 'setItem', (key, value) => { localStorage[key] = value; });
  t.mock.method(localStorage, 'getItem', key => localStorage[key]);
  t.mock.method(localStorage, 'removeItem', key => { delete localStorage[key]; });
  const calls = [];
  const request = async (action, body) => {
    calls.push({ action, body });
    if (action === 'preview') return { ticket: remote, revision: 'original', review: 'reviewed' };
    if (action === 'confirm') throw new Error('Connection lost');
    return { state: 'completed', ticket: remote };
  };
  t.mock.method(app, 'transferRequest', request);
  app.selectedTicket = null;
  await app.openMoveRun(app.tickets[0], { fromBoard: true, destination });
  await app.confirmMoveRun(true);
  const query = { source: 'primary', destination, id: 'subject', operation: calls[1].body.operation };
  assert.deepEqual(app.pendingTransfers, [{ ...query, error: 'Connection lost' }]);
  assert.deepEqual(app.transferChoices(app.tickets[0]), []);
  const next = setup();
  t.mock.method(next, 'transferRequest', request);
  t.mock.method(next, 'refreshTickets', async () => {});
  const dispatch = t.mock.method(next, 'dispatchLifecycle');
  next.restoreTransfers();
  assert.deepEqual(next.pendingTransfers, [query]);
  assert.equal(calls.length, 2);
  await next.checkTransferStatus(next.pendingTransfers[0]);
  assert.deepEqual(calls.slice(2), [{ action: 'status', body: query }]);
  assert.equal(dispatch.mock.callCount(), 0);
  next.restoreTransfers();
  assert.deepEqual(next.pendingTransfers, []);
});

test('dragging a server card sets up or retries the owner without touching a local namesake', async t => {
  for (const status of ['open', 'cancelled']) await t.test(status, async t => {
    const app = setup();
    const local = app.selectedTicket;
    const ticket = studioTicket(app, { status, path: '/studio', base_branch: 'release' });
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method || 'GET', url]);
      if (url.endsWith('/config')) return Response.json({ agents: ['studio-agent'] });
      return Response.json(options.method === 'POST' ? { ...ticket, status: 'todo' } : ticket);
    });
    const original = globalThis.Sortable;
    let drag;
    globalThis.Sortable = class { constructor(el, options) { drag = options; } };
    t.after(() => { globalThis.Sortable = original; });
    t.mock.method(document, 'getElementById', () => null);
    document.querySelectorAll = () => [];
    t.after(() => { delete document.querySelectorAll; });
    const item = { dataset: { ticketId: app.ticketKey(ticket), server: '' } };
    const from = { dataset: { dropStatus: status }, children: [item], closest: () => null };
    app.initSortable(from);
    drag.onStart({ from, item });
    const accepts = dropStatus => drag.group.put({ el: { dataset: { dropStatus } } }, { el: from }, item);
    assert.equal(accepts('todo'), true);
    assert.equal(accepts('studio_only'), true);
    assert.equal(accepts('other_machine_only'), false);
    await drag.onEnd({ item, from, to: { dataset: { dropStatus: 'todo' } } });
    const url = '/api/servers/server-studio/tickets/subject';
    assert.equal(app.moveRunTicket, null);
    assert.equal(app.secondaryTickets[0].status, status);
    if (status === 'open') {
      assert.deepEqual(calls, [['GET', url], ['GET', '/api/servers/server-studio/config']]);
      assert.equal(app.initModal, true, app.error);
      assert.equal(app.initForm.ticketId, app.ticketKey(ticket));
      assert.equal(app.initForm.base_branch, 'release');
      assert.equal(app.initBaseBranchUnsupported(), true);
      app.initForm.base_branch = 'main';
      await app.submitInitTicket();
      assert.match(app.initError, /Update Kontora on Studio/);
      assert.equal(calls.length, 2);
      app.initForm.base_branch = 'release';
      assert.equal((await app.submitInitTicket()).outcome, 'success');
      assert.deepEqual(calls.slice(2), [['GET', url], ['POST', url + '/init']]);
    } else {
      assert.deepEqual(calls, [['GET', url]]);
      assert.equal(app.runConfirmView().label, 'Run on Studio');
      assert.equal((await app.confirmRun()).outcome, 'success');
      assert.deepEqual(calls, [['GET', url], ['GET', url], ['POST', url + '/retry']]);
    }
    assert.equal(app.secondaryTickets[0].status, 'todo');
    assert.equal(app.selectedTicket, local);
    assert.equal(app.tickets[0].status, 'open');
    assert.equal(app.runConfirmOpen, false);
  });
});

test('a server preview never starts a local namesake or its blocker', async t => {
  for (const mode of ['wrong preview', 'wrong recheck', 'switch detail', 'offline']) await t.test(mode, async t => {
    const app = setup({}, { tickets: [{ id: 'prereq', status: 'open', kontora: true }] });
    const ticket = studioTicket(app, { blockers: ['prereq'], deps: [{ id: 'prereq', source: 'primary', status: 'open' }] });
    app.selectedTicket = ticket;
    const calls = [];
    t.mock.method(globalThis, 'fetch', async (url, options) => {
      calls.push([options.method || 'GET', url]);
      const wrong = mode === 'wrong preview' || mode === 'wrong recheck' && calls.length === 2;
      return Response.json(wrong ? app.tickets[0] : ticket);
    });
    await app.openRunConfirm(ticket);
    if (mode === 'wrong preview') assert.match(app.runConfirmView().error, /ticket/i);
    else {
      assert.equal(app.runConfirmView().blocker.action, '');
      assert.equal(app.ticketKey(app.runConfirmPreview.blocker.ref), 'server-studio/prereq');
    }
    if (mode === 'switch detail') app.selectedTicket = app.tickets[0];
    if (mode === 'offline') app.ticketSources[0].available = false;
    await app.confirmRun();
    assert.ok(calls.every(([method, url]) => method === 'GET' && url === '/api/servers/server-studio/tickets/subject'));
  });
});

test('phone server actions use a run sheet, exclude bulk selection and keep review local', async t => {
  const app = setup();
  const ticket = studioTicket(app);
  app.isMobile = true;
  app.mobileColumnKey = 'open';
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push([options.method || 'GET', url]);
    return Response.json(ticket);
  });
  assert.equal(app.mobileSelectionAllowed(ticket), false);
  assert.equal(app.mobileSheetActions(ticket).filter(row => row.label === 'Set status').length, 1);
  await app.mobileQueueSaved(app.ticketKey(ticket));
  assert.equal(app.sheet.type, 'run');
  assert.equal(app.runConfirmView().label, 'Run on Studio');
  assert.deepEqual(calls, [['GET', '/api/servers/server-studio/tickets/subject']]);
  app.closeSheet();
  ticket.status = 'human_review';
  app.mobileColumnKey = 'human_review';
  assert.equal(app.mobileSelectionAllowed(ticket), false);
  assert.deepEqual(app.mobileReviewCommands(ticket), []);
  assert.equal(app.mobilePrimaryAction(ticket).label, 'Run again');
  assert.equal(app.detailPrimaryAction(ticket).id, 'retry');
  assert.equal(app.detailMenuActions(ticket).some(item => item.id === 'annotate'), false);
  ticket.status = 'done';
  assert.doesNotMatch(app._cardMenuHTML(ticket), /Plannotator/);
  assert.match(app._cardMenuHTML(ticket), /Archive…/);
  ticket.status = 'archived';
  assert.equal(app.mobilePrimaryAction(ticket).label, 'Restore on Studio');
  assert.equal(app.detailPrimaryAction(ticket).label, 'Restore on Studio');
});

test('Confirm waits for pending changes and reports why a reviewed run was not sent', async t => {
  for (const [name, change] of [
    ['stage', { stage: 'plan' }],
    ['branch', { run_preview: { ...savedPreview, branch: 'other' } }],
    ['repo', { run_preview: { ...savedPreview, repo: '/other' } }],
    ['agent', { run_preview: { ...savedPreview, agent: 'other' } }],
    ['workflow input', { inputs: { focus: 'Check the API contract' } }],
    ['branch input start', { inputs: { target: { ...branchInput, sha: 'c'.repeat(40) } } }],
    ['branch input base', { inputs: { target: { ...branchInput, base_sha: 'c'.repeat(40) } } }],
    ['blockers', { blockers: ['prereq'] }],
  ]) {
    await t.test(name, async st => {
      const app = setup({ inputs: { target: branchInput } });
      const requests = stubFetch(st, app);
      await app.openRunConfirm(app.selectedTicket);
      app.lifecycleDraftBarrier = async () => {
        Object.assign(app.tickets[0], change);
        return true;
      };
      const result = await app.confirmRun();
      assert.equal(result.outcome, 'obsolete');
      assert.equal(app.runConfirmOpen, true);
      assert.match(app.runConfirmView().error, /ticket changed/i);
      assert.deepEqual(writes(requests), []);
    });
  }
});

test('run review names where a branch input checkout starts', async t => {
  const app = setup({ inputs: { target: { ...branchInput, source: 'origin' } } });
  stubFetch(t, app);
  await app.openRunConfirm(app.selectedTicket);
  assert.equal(app.runConfirmView().start, 'aaaaaaa on origin/feature · merges from origin/main');
  const plain = setup();
  stubFetch(t, plain);
  await plain.openRunConfirm(plain.selectedTicket);
  assert.equal(plain.runConfirmView().start, '');
});

test('Confirm refuses an action reloaded under the same node ID', async t => {
  for (const [name, change] of [
    ['mode', { action_mode: 'release/draft' }],
    ['configuration revision with the same mode', { config_revision: 11 }],
    ['unchanged action', {}],
  ]) {
    await t.test(name, async st => {
      const app = setup({ run_preview: actionPreview });
      const requests = stubFetch(st, app, (ticket, method) => method === 'POST' ? { ...ticket, status: 'todo' } : ticket);
      await app.openRunConfirm(app.selectedTicket);
      app.tickets[0].run_preview = { ...actionPreview, ...change };
      const result = await app.confirmRun();
      if (Object.keys(change).length) {
        assert.equal(result.outcome, 'obsolete');
        assert.match(app.runConfirmView().error, /ticket changed/i);
        assert.deepEqual(writes(requests), []);
      } else {
        assert.equal(result.outcome, 'success');
        assert.deepEqual(writes(requests), [{ url: '/api/tickets/subject/run', method: 'POST', body: undefined }]);
      }
    });
  }
});

test('imported, startable epic and scheduled tickets open the setup form', async t => {
  const cases = [
    ['imported', { kontora: false }],
    ['epic', { kind: 'epic' }],
    ['scheduled', { scheduled_at: '2030-01-02T03:04:05Z' }],
  ];
  for (const [name, fields] of cases) {
    await t.test(name, async st => {
      const app = setup(fields);
      const requests = stubFetch(st, app);
      const result = await app.openRunConfirm(app.selectedTicket);
      assert.equal(result.command, 'start');
      assert.equal(result.outcome, 'initialized');
      assert.equal(app.runConfirmOpen, false);
      assert.equal(app.initModal, true);
      assert.equal(app.initForm.ticketId, 'subject');
      assert.deepEqual(writes(requests), []);
    });
  }
});

test('Run blocker first uses the saved-settings, start-form and retry paths', async t => {
  const cases = [
    ['managed Open', {}, '/run', 'queue-saved', 'success'],
    ['imported Open', { kontora: false }, '', 'start', 'initialized'],
    ['scheduled Open', { scheduled_at: '2030-01-02T03:04:05Z' }, '', 'start', 'initialized'],
    ['paused', { status: 'paused' }, '/retry', 'retry', 'success'],
  ];
  for (const [name, fields, endpoint, command, outcome] of cases) {
    await t.test(name, async st => {
      const blocker = { id: holder.id, status: 'open', kontora: true, ...fields };
      const app = setup({ blockers: [holder.id] }, { nodes: [{ ...holder, status: blocker.status }], tickets: [blocker] });
      const requests = stubFetch(st, app, (ticket, method) => method === 'POST' ? { ...ticket, status: 'todo' } : ticket);
      await app.openRunConfirm(app.selectedTicket);
      const result = await app.runBlockerFirst();
      assert.equal(result.command, command);
      assert.equal(result.outcome, outcome);
      assert.equal(requests.at(-1).url, '/api/tickets/prereq' + endpoint);
      assert.equal(app.selectedTicket.status, 'open');
      assert.equal(app.runConfirmOpen, false);
      assert.equal(app.initModal, !endpoint);
      if (!endpoint) assert.equal(app.initForm.ticketId, 'prereq');
    });
  }
});

test('a cold scoped detail loads and revalidates the off-page blocker before running it', async t => {
  for (const changed of [false, true]) await t.test(changed ? 'still paused at another stage' : 'unchanged', async st => {
    const node = { ...holder, source: 'primary', status: 'paused' };
    const app = setup({ blockers: [holder.id] });
    app.tickets = [];
    app.boardScoped = true;
    app.applyTicketUpdate = () => {};
    let blocker = { id: holder.id, status: 'paused', stage: 'plan', kontora: true, can_control: true };
    const requests = [];
    st.mock.method(globalThis, 'fetch', async (url, opts) => {
      requests.push([opts?.method || 'GET', url]);
      if (url === '/api/tickets/subject/chain') return { ok: true, json: async () => ({ nodes: [node] }) };
      if (url === '/api/tickets/subject') return { ok: true, json: async () => app.selectedTicket };
      if (url === '/api/tickets/prereq') assert.equal(opts.cache, 'no-store');
      else assert.equal(url, '/api/tickets/prereq/retry');
      return { ok: true, json: async () => blocker };
    });

    await app.fetchChain('subject');
    assert.equal(app.chainResumeMove().endpoint, 'retry');
    assert.equal(app.tickets.length, 0, 'retaining the action subject must not insert a board row');
    await app.openRunConfirm(app.selectedTicket);
    assert.equal(app.runConfirmView().blocker.action, 'Run prereq first');
    if (changed) blocker = { ...blocker, stage: 'code' };
    assert.equal((await app.runBlockerFirst()).outcome, changed ? 'obsolete' : 'success');
    const expected = [['GET', '/api/tickets/subject/chain'], ['GET', '/api/tickets/prereq'],
      ['GET', '/api/tickets/subject'], ['GET', '/api/tickets/prereq']];
    if (changed) assert.match(app.error, /review it before trying again/i);
    else expected.push(['POST', '/api/tickets/prereq/retry']);
    assert.deepEqual(requests, expected);
  });
});

test('scoped palette Set up and run uses the verified off-page subject and rechecks it on submit', async t => {
  for (const changed of [false, true]) await t.test(changed ? 'changed before submit' : 'unchanged', async st => {
    const app = setup();
    const reviewed = { id: 'outside', status: 'open', title: 'Off-page ticket', path: '/repo', kontora: false, can_control: true };
    let stored = reviewed;
    app.boardScoped = true;
    app.paletteScope = reviewed.id;
    app._paletteScopeTicket = reviewed;
    app.applyTicketUpdate = () => {};
    const reads = [], posts = [];
    st.mock.method(globalThis, 'fetch', async (url, opts) => {
      if (opts?.method === 'POST') posts.push(url);
      else reads.push([url, opts?.cache]);
      return { ok: true, json: async () => stored };
    });

    const move = app.paletteMoves(reviewed).find(command => command.id === 'start');
    assert.match(move.label, /Set up and run/);
    await app._paletteRunAction({ ticketId: reviewed.id, move, fromStatus: reviewed.status });
    assert.equal(app.initModal, true, app.error);
    assert.equal(app.initForm.ticketId, reviewed.id);
    assert.equal(app.lifecycleResolve(reviewed.id), null);
    if (changed) {
      stored = { ...stored, status: 'paused' };
      app.tickets.push(reviewed); // A stale row may come into the window while the modal is open.
    }
    assert.equal((await app.submitInitTicket()).outcome, changed ? 'obsolete' : 'success');
    assert.deepEqual(posts, changed ? [] : ['/api/tickets/outside/init']);
    assert.deepEqual(reads, Array(3).fill(['/api/tickets/outside', 'no-store']));
  });
});

test('a stale, missing or non-primary chain holder cannot start a primary namesake', async t => {
  const primary = { id: holder.id, kontora: true };
  const cases = [
    [holder, 'done'],
    [{ ...holder, source: 'other' }, 'open'],
    [{ ...holder, missing: true }, 'open'],
    [{ ...holder, direction: 'downstream' }, 'open'],
  ];
  for (const [node, status] of cases) {
    const app = setup({ blockers: [holder.id] }, { nodes: [node], tickets: [{ ...primary, status }] });
    const dispatch = t.mock.method(app, 'dispatchLifecycle', () => assert.fail('unexpected lifecycle command'));
    t.mock.method(app, '_readRunPreview', async () => app.selectedTicket);
    await app.openRunConfirm(app.selectedTicket);
    if (node.missing) assert.match(app.runConfirmView().blocker.body, /Couldn’t resolve ticket prereq/);
    assert.equal(await app.runBlockerFirst(), undefined);
    assert.equal(dispatch.mock.callCount(), 0);
  }
});

test('run review key changes with every typed input value', async () => {
  const { runReviewKey } = await import('../ui/run_confirm.js');
  const base = { id: 'subject', pipeline: 'handoff', inputs: { dry_run: false, example: '  a\n  b', priority: 'low' } };
  const variants = [
    base,
    { ...base, inputs: { ...base.inputs, dry_run: true } },
    { ...base, inputs: { ...base.inputs, example: '  a\n b' } },
    { ...base, inputs: { ...base.inputs, priority: 'high' } },
    { ...base, inputs: { example: base.inputs.example, priority: 'low' } },
  ];
  assert.equal(new Set(variants.map(runReviewKey)).size, variants.length);

  const ref = { type: 'github_pr_ref', url: 'https://github.com/acme/app/pull/7', state: 'open', head_repo: 'acme/app',
    head_branch: 'fix', head_sha: 'a'.repeat(40), base_branch: 'main' };
  const file = { type: 'file', id: '0'.repeat(32), name: 'a.zip', size: 3, sha256: 'b'.repeat(64) };
  const typed = { ...base, inputs: { upstream: ref, handoff: file } };
  const typedVariants = [
    typed,
    { ...typed, inputs: { ...typed.inputs, upstream: { ...ref, head_sha: 'c'.repeat(40) } } },
    { ...typed, inputs: { ...typed.inputs, upstream: { ...ref, head_branch: 'other' } } },
    { ...typed, inputs: { ...typed.inputs, upstream: { ...ref, base_branch: 'release' } } },
    { ...typed, inputs: { ...typed.inputs, upstream: { ...ref, state: 'closed' } } },
    { ...typed, inputs: { ...typed.inputs, handoff: { ...file, sha256: 'c'.repeat(64) } } },
    { ...typed, inputs: { ...typed.inputs, handoff: { ...file, id: '1'.repeat(32) } } },
  ];
  assert.equal(new Set(typedVariants.map(runReviewKey)).size, typedVariants.length, 'a new commit or file invalidates the confirmation');
});
