import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { openTicket, ready, routeTo, source as folder, sourcePath, stamp, ticket } from './browser_fixture.mjs';
import { releaseControls } from './plugin_controls.mjs';

const button = (parent, name) => parent.getByRole('button', { name, exact: true });

const pageFeatures = ['view_queries', 'rich_views'];
const studio = 'server-studio';
const shared = 'kon-shared';
const remote = `${studio}/${shared}`;
const packageStatus = 'Studio · ci 2.0 (active)';

function emitStudio(page, type, payload = {}) {
  return page.evaluate(([type, data]) => window.__fixtureSSE
    .findLast(s => s.url === '/api/events' && !s.closed).emit(type, data), [type, { source: studio, ...payload }]);
}

function remotePluginOptions() {
  const views = name => [
    { id: 'ci/badge', kind: 'card_badge', label: 'Build' },
    { id: 'ci/checks', kind: 'ticket_panel', label: 'Checks' },
    { id: 'ci/report', kind: 'ticket_tab', label: `${name} report` },
  ];
  const local = { board: 'local-board', revision: 'local-v1', views: views('Local') };
  const peer = { board: 'studio-board', revision: 'studio-v2', views: views('Studio'),
    packages: [{ name: 'ci', version: '2.0', status: 'active' }] };
  const render = (catalog, name) => ({ view, tickets, ...identity }) => {
    // The URL chooses the machine; the ticket is primary on that machine.
    assert.deepEqual(identity, { board: catalog.board, revision: catalog.revision, source: 'primary' });
    if (view === 'ci/badge') {
      assert.deepEqual(tickets.toSorted(), catalog === peer ? [shared, 'kon-studio'] : [shared]);
      return { components: tickets.map(ticket => ({ type: 'badge', ticket, text: `${name} build` })) };
    }
    assert.deepEqual(tickets, [shared]);
    if (view === 'ci/checks') return { components: [{ type: 'text', text: `${name} checks passed` }] };
    assert.equal(view, 'ci/report');
    return { components: [{ type: 'text', text: `${name} results` }, { type: 'ticket_list', tickets }] };
  };
  return {
    onlyRecords: true,
    ticketSources: [{ id: studio, kind: 'server', name: 'Studio', available: true },
      { id: folder, path: sourcePath, name: 'Folder', available: true }],
    records: [ticket(shared, 'Local task'), ticket(shared, 'Studio task', { source: studio }),
      ticket('kon-studio', 'Only on Studio', { source: studio }),
      ticket(shared, 'Folder task', { source: folder, kontora: false, can_control: false, can_claim: false })],
    pluginCatalog: local, pluginView: render(local, 'Local'),
    serverPlugins: { [studio]: { catalog: peer, view: render(peer, 'Studio') } },
  };
}

const diagnosticsPath = '/api/plugins/diagnostics';
const historyPath = '/api/plugins/history';
const traceID = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ';
const tracePath = '/api/plugins/traces/' + traceID;
const installID = 'ZYXWVUTSRQPONMLKJIHGFEDCBA';
const attempt = {
  trace_id: traceID, plugin: 'ci', kind: 'probe', callback: 'ci/checks', ticket_id: 'kon-alpha', workflow: 'standard',
  node_id: 'checks', execution_id: 'E'.repeat(26), wait_id: 'W'.repeat(26), attempt: 2, next_poll: '2026-10-01T10:01:00Z',
  install_id: 'I'.repeat(26), version: '1.8.0', started_at: stamp, elapsed_ms: 115, handler_entered: true, outcome: 'ok', decision: 'pending', failed: false,
  // Deliberately include fields outside the wire contract to catch raw object rendering.
  args: ['SECRET_ARG'], payload: 'SECRET_PAYLOAD', error: 'SECRET_LUA_ERROR',
};
const inspection = {
  hash: '#/stats', onlyRecords: true, records: [ticket('kon-alpha', 'Alpha', { can_edit: false, can_control: false })],
  pluginDiagnostics: { plugins: [{
    name: 'ci', status: 'error', reload_error_scope: 'plugin', api_version: 2, version: '1.9.3', install_id: installID,
    permissions: ['tickets.read', 'state.read'], grants: ['tickets.read'], events: ['status_changed'],
    subscriptions: [{ id: 'ci/observe', event: 'ticket_created', durable: true }],
    events_dropped: 2, queue_drops: [{ queue: 'plugin:ci', dropped: 1, historical: false },
      { queue: 'subscription:ci/observe', dropped: 1, historical: true }],
    calls: 37, errors: 3, timeouts: 1, worker_resets: 1, view_failures: 0, uncertain_commands: 0,
    pending: 7, queue_age_seconds: 45, retries: 4, failed: 3, quarantined: 1, logs: [],
    settings: { token: 'SECRET_CREDENTIAL' }, reload_error: 'SECRET_RELOAD',
  }] },
  pluginHistory: { started_at: stamp, evicted: 9, omitted: 3, attempts: [attempt] },
  pluginTrace: { ...attempt, phases_ms: { registry_queue: 13, execution: 100, worker_queue: 5, startup: 11, handler_entry: 2,
    handler: 82, host: 74 }, host_omitted: 0, host: [
    { operation: 'http', status: 'ok', http_status: 202, duration_ms: 71, url: 'https://example.invalid/SECRET_URL',
      headers: { Authorization: 'SECRET_HEADER' }, body: 'SECRET_BODY' },
    { operation: 'state', status: 'denied', duration_ms: 3, key: 'SECRET_KEY', value: 'SECRET_VALUE' },
  ] },
};

function checkReads(fixture, { loads = 0, traces = 0 } = {}) {
  // Catalog discovery belongs to the board. Allow no view calls, mutations or extra inspection reads.
  const requests = fixture.requests.filter(r => r.includes(' /api/plugins/') && r !== 'GET /api/plugins/catalog');
  const paths = [...Array(loads).fill(diagnosticsPath), ...Array(loads).fill(historyPath), ...Array(traces).fill(tracePath)];
  assert.deepEqual(requests.sort(), paths.map(path => 'GET ' + path).sort());
}

// Hold both responses until both requests arrive. A serial implementation must not pass.
async function startInspection(fixture, control) {
  const diagnostics = fixture.holdRead(diagnosticsPath), history = fixture.holdRead(historyPath);
  await control.click();
  await expect.poll(() => diagnostics.claimed && history.claimed).toBe(true);
  return { diagnostics, history };
}

async function delayReads(page, fixture, control, ...paths) {
  const reads = paths.map(path => fixture.holdRead(path, { delayBody: true }));
  for (const read of reads) read.release();
  await control.click();
  await page.waitForFunction(count => window.__fixturePendingDecodes?.size === count, reads.length);
  return async () => {
    for (const read of reads) read.releaseBody();
    await page.evaluate(async () => { await Promise.allSettled(window.__fixturePendingDecodes); });
  };
}

export function registerPluginTests(test, withPage) {
  for (const [platform, width] of [['desktop', 1280], ['phone', 390]]) {
    const card = (page, key) => page.locator(platform === 'phone' ? `[data-mobile-ticket-key="${key}"]` : `[data-ticket-id="${key}"]`);

    test(`remote plugin badges, details and ticket links on ${platform} keep same-ID tickets on their machine`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        const local = card(page, shared), server = card(page, remote), secondary = card(page, `${folder}/${shared}`);
        await expect(local).toContainText('Local build');
        await expect(server).toContainText('Studio build');
        await expect(local).not.toContainText('Studio build');
        await expect(server).not.toContainText('Local build');
        await expect(secondary).toContainText('Folder task');
        await expect(secondary).not.toContainText(/(Local|Studio) build/);

        await server.click();
        await expect(page.getByText(packageStatus, { exact: true })).toBeVisible();
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        await expect(panel.getByText('Studio checks passed')).toBeVisible();
        await expect(button(page, 'Local report')).toHaveCount(0);
        await button(page, 'Studio report').click();
        const report = page.locator('[data-plugin-view="ci/report"]');
        await expect(report).toContainText('Studio results');
        const link = report.locator(`[data-plugin-ticket="${shared}"]`);
        await expect(link).toContainText('Studio task');
        assert.ok(fixture.ticketLookups.some(query => query.mode === 'refs' && query.refs.some(ref => ref.source === studio && ref.id === shared)));

        // A detail view can only refer to its own ticket. Wait for navigation even though the hash should not change.
        const before = await page.evaluate(() => Alpine.$data(document.body)._navigationSeq);
        await link.click();
        await page.waitForFunction(seq => Alpine.$data(document.body)._navigationSeq > seq, before);
        await ready(page);
        await expect(page).toHaveURL(url => url.hash === `#/s/${studio}/t/${shared}`);
        assert.ok(!fixture.detailReads.some(read => read.folder === 'primary'));

        await openTicket(page, shared, folder);
        await expect(panel).toHaveCount(0);
        await expect(page.getByRole('button', { name: /^(Local|Studio) report$/ })).toHaveCount(0);
        await expect(page.getByText(packageStatus, { exact: true })).toBeHidden();
      }, remotePluginOptions());
    });

    test(`remote plugin panel arriving late on ${platform} cannot replace its local namesake`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        await expect(card(page, remote)).toContainText('Studio build');
        const held = fixture.holdRead(`/api/servers/${studio}/plugins/view`, { method: 'POST', delayBody: true });
        await openTicket(page, shared, studio);
        await expect.poll(() => held.claimed).toBe(true);
        held.release();
        await held.decoding;
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        await expect(panel).toContainText('Loading…');
        await openTicket(page, shared);
        await expect(panel).toContainText('Local checks passed');
        held.releaseBody();
        // Observe the local panel before a tab switch can rebuild it from cache.
        await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
        await expect(panel).toContainText('Local checks passed');
        await expect(panel).not.toContainText('Studio');
        await expect(page.getByText(packageStatus, { exact: true })).toBeHidden();
        await button(page, 'Local report').click();
        const report = page.locator('[data-plugin-view="ci/report"]');
        await expect(report).toContainText('Local results');
        await expect(report.locator(`[data-plugin-ticket="${shared}"]`)).toContainText('Local task');
      }, remotePluginOptions());
    });

    test(`remote plugin disconnect on ${platform} clears only Studio badges and keeps ticket updates live`, async t => {
      const options = remotePluginOptions();
      await withPage(t, width, 'light', async (page, fixture) => {
        const local = card(page, shared), server = card(page, remote);
        await expect(local).toContainText('Local build');
        await expect(server).toContainText('Studio build');
        await emitStudio(page, 'server_plugins_disconnected');
        await expect(server).not.toContainText('Studio build');
        const record = fixture.records.get(remote);
        record.title = 'Edited while disconnected';
        await emitStudio(page, 'secondary_ticket_updated', record);
        await expect(server).toContainText('Edited while disconnected');
        await expect(server).not.toContainText('Studio build');
        await expect(local).toContainText('Local build');
        await expect(local).toContainText('Local task');
        await emitStudio(page, 'server_plugins_connected');
        await expect(server).toContainText('Studio build');
        await expect(server).toContainText('Edited while disconnected');
      }, options);
    });

    test(`remote plugin state, ticket edits and stream gaps on ${platform} refresh only Studio`, async t => {
      const options = remotePluginOptions();
      const peer = options.serverPlugins[studio];
      const render = peer.view;
      let checks = 'Waiting';
      peer.view = request => request.view === 'ci/checks' ? { components: [{ type: 'text', text: checks }] } : render(request);
      await withPage(t, width, 'light', async (page, fixture) => {
        const emit = (type, payload) => emitStudio(page, type, payload);
        const calls = path => fixture.requests.filter(req => req.endsWith(path)).length;
        await expect(card(page, shared)).toContainText('Local build');
        await card(page, remote).click();
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        await expect(panel).toContainText(checks);
        const localReads = calls('POST /api/plugins/view');
        const catalog = `/servers/${studio}/plugins/catalog`;
        const before = calls(catalog);
        checks = 'Passed';
        await emit('server_plugins_updated', { change: { kind: 'state', plugin: 'ci', source: 'primary' } });
        await expect(panel).toContainText(checks);
        checks = 'Edited';
        await emit('secondary_ticket_updated', options.records[1]);
        await expect(panel).toContainText(checks);
        assert.equal(calls(catalog), before);
        checks = 'Legacy';
        await emit('server_plugins_updated', { change: {} });
        await expect(panel).toContainText(checks);
        assert.equal(calls(catalog), before + 1);
        await button(page, 'Studio report').click();
        await expect(page.locator('[data-plugin-view="ci/report"]')).toContainText('Studio results');
        await emit('server_plugins_disconnected');
        await expect(button(page, 'Studio report')).toHaveCount(0);
        await expect(page.getByText('Studio · Plugin updates disconnected.', { exact: false })).toBeVisible();
        await expect(panel).toHaveCount(0);
        checks = 'Reconnected';
        const held = fixture.holdRead('/api' + catalog);
        await emit('server_plugins_connected');
        await expect.poll(() => held.claimed).toBe(true);
        held.release({ failure: 'http', error: 'Catalog unavailable' });
        await expect(page.getByText('Studio · Catalog unavailable', { exact: true })).toBeVisible();
        await button(page, 'Reload plugins on Studio').click();
        await expect(panel).toContainText(checks);
        assert.equal(calls(catalog), before + 3);
        assert.equal(calls('POST /api/plugins/view'), localReads);
      }, options);
    });

    test(`remote plugin commands on ${platform} require a live inspection and recover after removal`, async t => {
      const options = remotePluginOptions();
      const peer = options.serverPlugins[studio];
      const render = peer.view;
      const command = { id: 'ci/refresh', label: 'Refresh checks', scope: 'ticket', confirmation: 'Ask the provider?',
        fields: ['commit', 'suite', 'branch'].map(name => ({ name, type: 'string', required: true })) };
      const control = { type: 'form', command: command.id, preset: { commit: 'old' }, choices: { suite: ['unit', 'integration'] } };
      Object.assign(peer.catalog, { commands: [command], target_revision: 'reviewed', features: ['view_controls'],
        operations: ['catalog', 'view', 'events', 'run', 'requests'] });
      Object.assign(peer.catalog.views.find(v => v.id === 'ci/checks'), { commands: [command.id], features: ['view_controls'] });
      let inspections = 0;
      peer.view = request => {
        if (request.view !== 'ci/checks') return render(request);
        assert.deepEqual(request, { board: 'studio-board', revision: 'studio-v2', source: 'primary', view: 'ci/checks', tickets: [shared] });
        inspections++;
        return { components: [{ type: 'text', text: 'Current build', ticket: shared, children: [control] }],
          target_revisions: { [shared]: peer.catalog.target_revision } };
      };
      const writes = [], reads = [];
      peer.run = request => { writes.push(request); return {}; };
      peer.receipt = (id, board) => { reads.push({ id, board }); return { request_id: id, status: 'complete', result: { outcome: 'passed' } }; };
      await withPage(t, width, 'light', async (page, fixture) => {
        await card(page, remote).click();
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        const open = button(panel, 'Refresh checks on Studio');
        const dialog = page.getByRole('dialog', { name: 'Refresh checks on Studio' });
        const commit = dialog.getByRole('textbox', { name: /commit/ });
        const suite = dialog.getByRole('combobox', { name: /suite/ });
        const branch = dialog.getByRole('textbox', { name: /branch/ });
        await open.click();
        await expect(dialog).toContainText(shared);
        await expect(commit).toHaveValue('old');
        await suite.selectOption('unit');
        await branch.fill('old-branch');
        await dialog.getByRole('checkbox').check();
        await expect(button(dialog, 'Run command')).toBeEnabled();
        await emitStudio(page, 'server_plugins_disconnected');
        await expect(dialog).toContainText('out of date');
        await expect(button(dialog, 'Run command')).toBeHidden();
        await button(dialog, 'Close').click();
        await expect(open).toHaveCount(0);
        const held = fixture.holdRead(`/api/servers/${studio}/plugins/view`, { method: 'POST' });
        peer.catalog.target_revision = 'reviewed-again';
        control.preset.commit = 'new';
        await emitStudio(page, 'server_plugins_connected');
        await expect.poll(() => held.claimed).toBe(true);
        await expect(open).toHaveCount(0);
        held.release();
        await open.click();
        await expect(commit).toHaveValue('new');
        await expect(commit).toBeDisabled();
        await expect(suite.locator('option')).toHaveText(['Choose…', 'unit', 'integration']);
        await expect(suite).toHaveValue('');
        await expect(branch).toHaveValue('');
        await expect(dialog.getByRole('checkbox')).not.toBeChecked();
        await suite.selectOption('integration');
        await branch.fill('feature-private');
        const beforeRun = inspections;
        await dialog.getByRole('checkbox').check();
        await button(dialog, 'Run command').click();
        await expect(button(dialog, 'Check status')).toBeVisible();
        assert.equal(inspections, beforeRun + 1);
        assert.equal(writes.length, 1);
        const { request_id, ...input } = writes[0];
        assert.deepEqual(input, { board: 'studio-board', revision: 'studio-v2', source: 'primary', command: command.id,
          inspection: { view: 'ci/checks', tickets: [shared], control: { ...control, ticket: shared } },
          args: { commit: 'new', suite: 'integration', branch: 'feature-private' }, ticket: shared, target_revision: 'reviewed-again', confirmed: true });
        assert.ok(!await page.evaluate(() => JSON.stringify(sessionStorage).includes('feature-private')));
        await button(dialog, 'Close').click();
        const recover = button(page, 'Check status: ci/refresh on Studio');
        await expect(recover).toBeVisible();
        await openTicket(page, shared);
        await expect(recover).toHaveCount(0);
        peer.catalog.views = peer.catalog.commands = peer.catalog.packages = [];
        peer.catalog.revision = 'removed';
        await page.reload();
        await ready(page);
        await openTicket(page, shared, studio);
        await recover.click();
        await expect(page.getByRole('dialog', { name: 'ci/refresh on Studio' })).toContainText('passed');
        assert.deepEqual(reads, [{ id: request_id, board: 'studio-board' }]);
        assert.equal(writes.length, 1);
        await expect(recover).toHaveCount(0);
      }, options);
    });

    test(`remote plugin disconnect on ${platform} preserves a same-ID local command draft`, async t => {
      const options = remotePluginOptions();
      const { view, command, model } = releaseControls(shared);
      options.pluginCatalog.commands = [command];
      options.pluginCatalog.views.push(view);
      const render = options.pluginView;
      options.pluginView = request => request.view === view.id ? model : render(request);
      await withPage(t, width, 'light', async (page, fixture) => {
        await expect(card(page, remote)).toContainText('Studio build');
        await card(page, shared).click();
        await button(page.locator('[data-plugin-view="release/builds"]'), 'Deploy build').click();
        const dialog = page.getByRole('dialog', { name: 'Deploy' });
        const note = dialog.getByRole('textbox', { name: /note/ });
        const region = dialog.getByRole('combobox', { name: /region/ });
        await note.fill('local draft');
        await region.selectOption('west');
        await dialog.getByRole('checkbox').check();
        await emitStudio(page, 'server_plugins_disconnected');
        const held = fixture.holdRead(`/api/servers/${studio}/plugins/catalog`);
        await emitStudio(page, 'server_plugins_connected');
        await expect.poll(() => held.claimed).toBe(true);
        held.release();
        await page.waitForFunction(source => Alpine.$data(document.body).pluginPeers[source].pluginReady, studio);
        await expect(note).toHaveValue('local draft');
        await expect(region).toHaveValue('west');
        await expect(dialog.getByRole('checkbox')).toBeChecked();
        await expect(button(dialog, 'Run command')).toBeEnabled();
      }, options);
    });

    test(`plugin diagnostics on ${platform} show the applied runtime and read-only attempts without catalog views`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        const panel = page.locator('#plugin-diagnostics');
        const row = panel.locator(`button[data-plugin-trace="${traceID}"]`);
        const detail = panel.locator('[data-plugin-detail]');
        const refresh = button(panel, 'Refresh');
        await expect(button(page, 'Plugins')).toBeVisible();
        checkReads(fixture);
        const opened = await startInspection(fixture, button(page, 'Plugins'));
        await expect(panel.getByRole('status')).toBeVisible();
        opened.diagnostics.release();
        opened.history.release();
        await expect(panel.getByText('Reload failed', { exact: true })).toBeVisible();
        await expect(panel.getByText('Applied 1.9.3')).toContainText(installID);
        await expect(panel.getByText('tickets.read', { exact: true })).toBeVisible();
        await expect(panel.getByText(/ci\/observe.*ticket_created.*durable/i)).toBeVisible();
        await expect(panel.getByText(/Durable: 7 pending.*45s oldest.*3 failed/)).toBeVisible();
        await expect(panel.getByText('Dropped: 2 events')).toBeVisible();
        await expect(panel.getByText('plugin:ci: 1', { exact: true })).toBeVisible();
        await expect(panel.getByText('subscription:ci/observe: 1 (historical)')).toBeVisible();
        await expect(panel.getByText(/9 evicted.*3 omitted/)).toBeVisible();
        await expect(row).toContainText('ci/checks');
        await expect(row).toContainText('kon-alpha');
        await expect(row).toContainText('Callback: ok');
        await expect(row).toContainText('Decision: pending');
        await expect(detail).toBeHidden();
        checkReads(fixture, { loads: 1 });

        await row.click();
        await expect(detail).toBeVisible();
        await expect(detail).toContainText(attempt.install_id);
        await expect(detail).toContainText(attempt.version);
        await expect(detail).toContainText(attempt.wait_id);
        await expect(detail).toContainText(attempt.next_poll);
        await expect(detail.getByText(/Registry queue\s*13 ms/)).toBeVisible();
        await expect(detail.getByText(/Startup\s*11 ms/)).toBeVisible();
        await expect(detail.getByText(/http.*ok.*HTTP 202.*71 ms/)).toBeVisible();
        await expect(detail.getByText(/state.*denied.*3 ms/)).toBeVisible();
        await expect(page.locator('body')).not.toContainText('SECRET_');
        checkReads(fixture, { loads: 1, traces: 1 });

        const config = await startInspection(fixture, refresh);
        config.diagnostics.release({ value: { plugins: [{ ...inspection.pluginDiagnostics.plugins[0], reload_error_scope: 'config' }] } });
        config.history.release({ value: { ...inspection.pluginHistory, attempts: [{ ...attempt, handler_entered: false, outcome: 'error' }] } });
        await expect(row).toContainText('Dispatch: error');
        await expect(panel.getByText('Config reload failed')).toBeVisible();
        await expect(panel.getByText('Reload failed', { exact: true })).toBeHidden();

        const unavailable = await startInspection(fixture, refresh);
        unavailable.diagnostics.release({ status: 503, value: { error: 'SECRET_RUNTIME' } });
        unavailable.history.release();
        await expect(panel.getByText('Runtime diagnostics unavailable')).toBeVisible();
        await expect(panel).not.toContainText(installID);
        await expect(detail).toBeHidden();
        fixture.holdRead(tracePath).release({ status: 410, value: { error: 'SECRET_EXPIRED' } });
        await row.click();
        await expect(detail.getByText('Trace expired')).toBeVisible();
        await expect(detail).not.toContainText('HTTP 202');
        await expect(page.locator('body')).not.toContainText('SECRET_');

        const empty = await startInspection(fixture, refresh);
        empty.diagnostics.release({ value: { plugins: [] } });
        empty.history.release({ value: { ...inspection.pluginHistory, attempts: [] } });
        await expect(panel.getByText('No plugins loaded')).toBeVisible();
        await expect(panel.getByText('No recent attempts')).toBeVisible();
        await expect(row).toHaveCount(0);
        await expect(detail).toBeHidden();
        checkReads(fixture, { loads: 4, traces: 2 });
      }, inspection);
    });

    test(`plugin access errors on ${platform} stay inline and leave the open board usable`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        const panel = page.locator('#plugin-diagnostics');
        const denied = { status: 401, value: { error: 'SECRET_AUTH' } };
        const opened = await startInspection(fixture, button(page, 'Plugins'));
        opened.diagnostics.release(denied);
        opened.history.release(denied);
        await expect(panel.getByText('Operator authentication required')).toBeVisible();
        await expect(page.locator('[data-dialog-layer="auth"]')).toBeHidden();
        await expect(page.locator('body')).not.toContainText('SECRET_');

        // Access can also disappear between listing an attempt and selecting it.
        await button(panel, 'Refresh').click();
        const row = panel.locator(`[data-plugin-trace="${traceID}"]`);
        await expect(row).toBeVisible();
        fixture.holdRead(tracePath).release(denied);
        await row.click();
        await expect(panel.getByText('Operator authentication required')).toBeVisible();
        await expect(row).toBeHidden();
        await expect(panel).not.toContainText(installID);
        await expect(page.locator('body')).not.toContainText('SECRET_');
        await expect(page.locator('[data-dialog-layer="auth"]')).toBeHidden();
        await button(panel, 'Back to Stats').click();
        await expect(button(page, 'Plugins')).toBeVisible();
        await routeTo(page, '#/');
        const card = page.locator(platform === 'phone' ? '[data-mobile-ticket-key="kon-alpha"]' : '[data-ticket-id="kon-alpha"]');
        await expect(card).toBeVisible();
        await expect(card).toContainText('Alpha');
        checkReads(fixture, { loads: 2, traces: 1 });
      }, inspection);
    });

    test(`plugin reads on ${platform} cannot repopulate Stats or the board after leaving`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        const stats = page.locator('#stats-view');
        const project = stats.getByRole('combobox', { name: 'Project', exact: true });
        const week = button(stats, '1w');
        const panel = page.locator('#plugin-diagnostics');
        const row = panel.locator(`[data-plugin-trace="${traceID}"]`);
        await week.click();
        await project.selectOption('Fixture repository');
        await button(stats, 'Plugins').click();
        await expect(row).toBeVisible();
        const finishRefresh = await delayReads(page, fixture, button(panel, 'Refresh'), diagnosticsPath, historyPath);
        await button(panel, 'Back to Stats').click();
        await expect(project).toBeVisible();
        await finishRefresh();
        await expect(week).toHaveAttribute('aria-pressed', 'true');
        await expect(project).toHaveValue('Fixture repository');
        await expect(panel).toBeHidden();
        const selection = () => page.evaluate(() => {
          const app = Alpine.$data(document.body);
          return [app.statsPluginsOpen, app.statsPluginHistory, app.statsPluginTrace];
        });
        assert.deepEqual(await selection(), [false, null, null]);

        await button(stats, 'Plugins').click();
        const finishTrace = await delayReads(page, fixture, row, tracePath);
        await routeTo(page, '#/');
        await finishTrace();
        assert.deepEqual(await selection(), [false, null, null]);
        await expect(panel).toBeHidden();
        await routeTo(page, '#/stats');
        await button(stats, 'Plugins').click();
        const finishHiddenTrace = await delayReads(page, fixture, row, tracePath);
        await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })));
        await finishHiddenTrace();
        assert.deepEqual(await selection(), [false, null, null]);
        await expect(panel).toBeHidden();
        checkReads(fixture, { loads: 4, traces: 2 });
      }, inspection);
    });

    test(`plugin jobs on ${platform} recover the original request, reconnect and cancel only the selected job`, async t => {
      const command = { id: 'release/start', label: 'Scan release', job: 'scan', scope: 'board', confirmation: 'Start a scan?' };
      const runs = [], checks = [], cancellations = [];
      const job = { id: 'scan-1', plugin: 'release', job: 'scan', status: 'running', progress: 'Checking 2 of 8', attempt: 1 };
      const other = { ...job, id: 'scan-2', request_id: 'other', status: 'paused', progress: 'Grant changed' };
      const result = () => ({ request_id: job.request_id, status: 'complete', result: { job_id: job.id } });
      await withPage(t, width, 'light', async (page, fixture) => {
        const menu = async label => {
          if (platform === 'phone') await button(page.getByRole('navigation', { name: 'Main navigation' }), 'More').click();
          await button(page, label).click();
        };
        const dialog = page.getByRole('dialog', { name: command.label });
        await menu(command.label);
        const lost = fixture.holdRead('/api/plugins/run', { method: 'POST' });
        await dialog.getByRole('checkbox').check();
        await button(dialog, 'Run command').click();
        lost.release({ failure: 'network' });
        await expect(button(dialog, 'Check status')).toBeVisible();
        await page.reload();
        await ready(page);
        await menu(command.label);
        await expect(button(dialog, 'Run command')).toBeHidden();
        await button(dialog, 'Check status').click();
        await expect(dialog).toContainText('Started job scan-1');
        assert.equal(runs.length, 1);
        assert.deepEqual(checks, [runs[0].request_id]);
        assert.ok(!fixture.requests.includes('GET /api/plugins/jobs'));
        await button(dialog, 'View jobs').click();
        const panel = page.getByRole('region', { name: 'Plugin jobs' });
        const first = panel.getByRole('article').filter({ hasText: 'scan-1' });
        const second = panel.getByRole('article').filter({ hasText: 'scan-2' });
        await expect(first).toContainText(job.progress);
        await expect(first).toContainText(job.request_id);
        await expect(second).toContainText('paused');
        await button(second, 'Cancel job').click();
        await button(second, 'Keep job').click();
        await button(second, 'Cancel job').click();
        assert.deepEqual(cancellations, []);
        await button(second, 'Confirm cancellation').click();
        await expect(second).toContainText('cancelled');
        assert.deepEqual(cancellations, [other.id]);
        await button(first, 'Cancel job').click();
        job.status = 'complete';
        job.result = 'Ready <img src=x onerror=alert(1)>\n' + 'a'.repeat(150);
        await page.evaluate(() => Alpine.$data(document.body).connectSSE());
        await expect(first).toContainText(job.result);
        await expect(first.locator('img')).toHaveCount(0);
        await expect(panel.getByRole('button')).toHaveCount(0);
        assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
        await button(page, '‹ Board').click();
        await menu('Plugin jobs');
        await expect(first).toContainText(job.result);
        assert.equal(runs.length, 1);
      }, {
        sidebar: true, pluginCatalog: { commands: [command] },
        pluginRun(request) { runs.push(request); job.request_id = request.request_id; return result(); },
        pluginRequest(id) { checks.push(id); return result(); },
        pluginJobs: () => [job, other],
        pluginCancelJob(id) { cancellations.push(id); other.status = 'cancelled'; return other; },
      });
    });

    test(`plugin Release Center on ${platform} filters and pages on the owner and reinspects after reconnect`, async t => {
      const command = { id: 'release/check', scope: 'ticket', label: 'Check release', confirmation: 'Check this ticket?' };
      const view = { id: 'release/list', label: 'Release Center', toolbar: true, kind: 'page', commands: [command.id],
        features: ['view_queries', 'view_controls', 'rich_views'], query: { filters: ['text', 'project', 'status'], sort: ['title', 'created_at'], page_size: 1 } };
      const records = [ticket('kon-alpha', 'Alpha'), ticket('kon-beta', 'Beta')];
      const reads = [], runs = [];
      const query = { text: 'ship', project: 'demo', status: 'open', sort: 'created_at' };
      const second = { query: { ...query, cursor: 'next' }, snapshot: 'release-v1', total: 2 };
      const pluginView = request => {
        reads.push(request);
        assert.deepEqual(request.features, pageFeatures);
        assert.equal(request.view, view.id);
        assert.ok(request.query);
        if (request.query.text === 'missing') return { page: { query: request.query, total: 0, snapshot: 'none' }, components: [] };
        const row = records[request.query.cursor ? 1 : 0];
        return {
          page: { query: request.query, total: 2, snapshot: second.snapshot, ...(!request.query.cursor && { next: 'next' }) },
          target_revisions: { [row.id]: 'ticket-' + row.id }, components: [
            { type: 'section', label: row.title, children: [{ type: 'code', label: 'Build', text: 'status = ready\ncount < 3' }] },
            { type: 'timeline', children: [{ type: 'event', label: 'Reviewed', children: [{ type: 'text', text: 'Checks passed' }] }] },
            { type: 'tabs', children: [
              { type: 'tab', label: 'History', children: [{ type: 'text', text: 'Initial build' }] },
              { type: 'tab', label: 'Compare', children: [
                { type: 'diff', lines: [{ kind: 'context', text: 'release' }, { kind: 'remove', text: 'draft' }, { kind: 'add', text: 'ready' }] },
                { type: 'table', columns: ['Ticket'], rows: [[row.id]], actions: [{ type: 'button', command: command.id, ticket: row.id, row: 1 }] },
              ] },
            ] },
          ],
        };
      };
      await withPage(t, width, 'light', async (page, fixture) => {
        const shortcut = button(page.getByRole('navigation', { name: 'Board shortcuts' }), view.label);
        const panel = page.locator('[data-plugin-view="release/list"]');
        const search = page.getByRole('searchbox', { name: 'Search tickets' });
        const next = button(panel, 'Next page');
        const check = button(panel, command.label);
        const dialog = page.getByRole('dialog', { name: command.label });
        const confirm = dialog.getByRole('checkbox');
        const run = button(dialog, 'Run command');
        await shortcut.click();
        await expect(panel).toContainText('Checks passed');
        await expect(panel.locator('code')).toHaveText('status = ready\ncount < 3');
        assert.deepEqual(reads[0].query, {});
        await search.fill('missing');
        await button(page, 'Apply').click();
        await expect(panel).toContainText('No matching tickets.');
        await search.fill(query.text);
        await page.getByRole('textbox', { name: 'Project', exact: true }).fill(query.project);
        await page.getByRole('textbox', { name: 'Status', exact: true }).fill(query.status);
        await page.getByRole('combobox', { name: 'Sort by' }).selectOption(query.sort);
        await button(page, 'Apply').click();
        await expect(panel).toContainText('Alpha');
        assert.deepEqual(reads.at(-1).query, query);
        await button(panel, 'Compare').click();
        await expect(panel).toContainText('- draft');
        await expect(panel).toContainText('+ ready');
        await expect(panel).not.toContainText('Initial build');
        const stale = fixture.holdRead('/api/plugins/view', { method: 'POST' });
        await next.click();
        await expect(panel).toContainText('Loading');
        stale.release({ status: 409, value: { error: 'stale page' } });
        await button(panel, 'Reload first page').click();
        await expect(check).toHaveAttribute('data-target', records[0].id);
        assert.deepEqual(reads.at(-1).query, query);
        await next.click();
        await expect(check).toHaveAttribute('data-target', records[1].id);
        await button(panel, 'Previous page').click();
        await expect(check).toHaveAttribute('data-target', records[0].id);
        await next.click();
        await expect(panel).toContainText('Page 2');
        const refresh = fixture.holdRead('/api/plugins/view', { method: 'POST' });
        await button(page, 'Refresh').click();
        await expect(panel).toContainText('Loading');
        refresh.release({ failure: 'http', error: 'Temporarily unavailable' });
        await expect(panel).toContainText('Temporarily unavailable');
        await button(panel, 'Try again').click();
        await expect(panel).toContainText('Page 2');
        await button(page, '‹ Board').click();
        await shortcut.click();
        await expect(check).toHaveAttribute('data-target', records[1].id);
        await expect(search).toHaveValue(query.text);
        assert.deepEqual(reads.at(-1).query, second.query);
        await check.click();
        await confirm.check();
        const before = reads.length;
        await page.evaluate(() => Alpine.$data(document.body).connectSSE());
        await expect(dialog.getByRole('alert')).toContainText('out of date');
        await expect(run).toBeHidden();
        await button(dialog, 'Close').click();
        await expect.poll(() => reads.length).toBeGreaterThan(before);
        await expect(check).toHaveAttribute('data-target', records[0].id);
        assert.deepEqual(reads.at(-1).query, query);
        await check.click();
        await expect(confirm).not.toBeChecked();
        await expect(run).toBeDisabled();
        assert.equal(runs.length, 0);
        await confirm.check();
        await run.click();
        await expect(dialog.getByText('Command complete.')).toBeVisible();
        assert.equal(runs.length, 1);
        assert.deepEqual(runs[0].features, pageFeatures);
        assert.deepEqual(runs[0].inspection.page, { ...second, query, next: 'next' });
        assert.equal(runs[0].ticket, records[0].id);
        assert.equal(runs[0].target_revision, 'ticket-' + records[0].id);
      }, { onlyRecords: true, records, pluginCatalog: { views: [view], commands: [command] }, pluginView,
        pluginRun(request) { runs.push(request); return { request_id: request.request_id, status: 'complete' }; } });
    });

    test(`plugin table controls on ${platform} require a fresh confirmation for a changed preset`, async t => {
      const record = ticket('kon-alpha', 'Alpha');
      const { view, command, table, model } = releaseControls(record.id);
      command.fields.push({ name: 'tests', type: 'list', items: { type: 'object', fields: [{ name: 'name', type: 'string', required: true }] } });
      const pluginCatalog = { commands: [command], views: [view, { id: 'ci/checks', kind: 'ticket_panel', label: 'Checks' }] };
      const runs = [];
      let passed = false;
      await withPage(t, width, 'light', async page => {
        const panel = page.locator('[data-plugin-view="release/builds"]');
        const other = page.locator('[data-plugin-view="ci/checks"]');
        const deploy = button(panel, 'Deploy build');
        const search = panel.getByRole('searchbox', { name: 'Search rows' });
        const dialog = page.getByRole('dialog', { name: 'Deploy' });
        const commit = dialog.getByRole('textbox', { name: /commit/ });
        const region = dialog.getByRole('combobox', { name: /region/ });
        const note = dialog.getByRole('textbox', { name: /note/ });
        const confirm = dialog.getByRole('checkbox');
        const run = button(dialog, 'Run command');
        await expect(panel.getByRole('table', { name: 'Build counts' })).toContainText('Ready');
        await expect(panel).toContainText('Zulu');
        await button(panel, 'Build').click();
        await expect(panel).toContainText('Alpha');
        await button(panel, 'Next').click();
        await expect(deploy).toBeDisabled();
        await expect(panel).toContainText('Waiting for approval');
        await search.fill('aLP');
        await expect(search).toBeFocused();
        await expect(panel).toContainText('Alpha');
        await deploy.click();
        await expect(commit).toHaveValue('aaa');
        await expect(commit).toBeDisabled();
        await expect(region.locator('option')).toHaveText(['Choose…', 'east', 'west']);
        await region.selectOption('east');
        await confirm.check();
        table.actions[1].preset.commit = 'updated';
        await run.click();
        await expect(dialog.getByRole('alert')).toContainText('changed');
        await expect(run).toBeHidden();
        assert.equal(runs.length, 0);
        await button(dialog, 'Close').click();
        await expect(panel).toContainText('Zulu');
        await search.fill('alpha');
        await deploy.click();
        await expect(commit).toHaveValue('updated');
        await expect(confirm).not.toBeChecked();
        await expect(run).toBeDisabled();
        await region.selectOption('west');
        await note.fill('approved');
        await button(dialog, 'Add item to tests').click();
        await dialog.getByRole('textbox', { name: /tests\[1\]\.name/ }).fill('unit');
        await confirm.check();
        passed = true;
        await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed)
          .emit('plugins_updated', { kind: 'state', plugin: 'ci' }));
        await expect(other).toContainText('Passed');
        await expect(note).toHaveValue('approved');
        await expect(region).toHaveValue('west');
        await expect(confirm).toBeChecked();
        await run.click();
        await expect(dialog.getByText('Command complete.')).toBeVisible();
        assert.equal(runs.length, 1);
        assert.deepEqual(runs[0].inspection, { view: view.id, tickets: [record.id], control: table.actions[1] });
        assert.equal(runs[0].target_revision, 'ticket-' + record.id);
        assert.deepEqual(runs[0].args, { commit: 'updated', attempt: 0, publish: false, note: 'approved', region: 'west', tests: [{ name: 'unit' }] });
      }, { hash: '#/t/' + record.id, onlyRecords: true, records: [record], pluginCatalog,
        pluginView({ view: id }) { return id === view.id ? model : { components: [{ type: 'text', text: passed ? 'Passed' : 'Pending' }] }; },
        pluginRun(request) { runs.push(request); return { request_id: request.request_id, status: 'complete' }; } });
    });

    test(`plugin state updates on ${platform} keep another instance's draft and inspected revision`, async t => {
      const record = ticket('kon-alpha', 'Alpha');
      const command = { id: 'ci-extra/refresh', label: 'Refresh checks', scope: 'ticket', confirmation: 'Ask the provider?',
        fields: [{ name: 'branch', type: 'string', required: true }] };
      const pluginCatalog = { commands: [command], views: [
        { id: 'ci/checks', kind: 'ticket_panel', label: 'Checks' },
        { id: 'ci-extra/checks', kind: 'ticket_panel', label: 'Extra checks', commands: [command.id] },
      ] };
      const views = [], runs = [];
      let changed = false;
      await withPage(t, width, 'light', async page => {
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        const extra = page.locator('[data-plugin-view="ci-extra/checks"]');
        await expect(panel).toContainText('Pending');
        await button(extra, command.label).click();
        const dialog = page.getByRole('dialog', { name: command.label });
        await dialog.getByRole('textbox').fill('feature');
        await dialog.getByRole('checkbox').check();
        changed = true;
        await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed)
          .emit('plugins_updated', { kind: 'state', plugin: 'ci' }));
        await expect(panel).toContainText('Passed');
        await expect(dialog.getByRole('textbox')).toHaveValue('feature');
        await expect(dialog.getByRole('checkbox')).toBeChecked();
        assert.equal(views.filter(id => id === 'ci-extra/checks').length, 1);
        await button(dialog, 'Run command').click();
        await expect(dialog.getByText('Command complete.')).toBeVisible();
        await expect(extra).toContainText('Updated');
        assert.equal(views.filter(id => id === 'ci/checks').length, 2);
        assert.equal(runs.length, 1);
        assert.equal(runs[0].target_revision, 'ticket-' + record.id);
        assert.deepEqual(runs[0].args, { branch: 'feature' });
      }, { hash: '#/t/' + record.id, onlyRecords: true, records: [record], pluginCatalog,
        pluginView({ view }) {
          views.push(view);
          if (view === 'ci/checks') return { components: [{ type: 'text', text: changed ? 'Passed' : 'Pending' }] };
          return { target_revisions: { [record.id]: changed ? 'different' : 'ticket-' + record.id },
            components: [{ type: 'text', text: runs.length ? 'Updated' : 'Original' }, { type: 'form', command: command.id }] };
        },
        pluginRun(request) { runs.push(request); return { request_id: request.request_id, status: 'complete' }; } });
    });

    test(`plugin views and commands on ${platform} keep the primary ticket and revision`, async t => {
      const phone = platform === 'phone';
      const first = ticket('kon-alpha', 'Alpha');
      const second = ticket('kon-beta', 'Beta');
      const command = { id: 'example/refresh', label: 'Refresh checks', scope: 'ticket', confirmation: phone ? undefined : 'Ask the provider?',
        fields: [{ name: 'branch', type: 'string', required: true }] };
      const pluginCatalog = { commands: [command], views: [
        { id: 'example/summary', kind: 'card_badge', label: 'Summary' },
        { id: 'example/failures', kind: 'queue', label: 'Failed checks', commands: [command.id] },
        { id: 'example/checks', kind: 'ticket_panel', label: 'Checks', commands: [command.id] },
        { id: 'example/report', kind: 'ticket_tab', label: 'Report', features: ['rich_views', 'view_controls'], commands: [command.id] },
      ] };
      const views = [], runs = [];
      let panelRevision = 'old';
      const check = () => runs.length ? 'lint passed at abc123' : 'lint failed at abc123';
      const pluginView = request => {
        views.push(request);
        assert.equal(request.source, 'primary');
        switch (request.view) {
          case 'example/summary': return { components: [{ type: 'badge', ticket: first.id, tone: 'error', text: check() }] };
          case 'example/failures': return { target_revisions: { [first.id]: 'ticket-' + first.id, [second.id]: 'ticket-' + second.id },
            components: [{ type: 'text', text: check() }, { type: 'ticket_list', tickets: [second.id, first.id] }] };
          case 'example/checks': return { target_revisions: { [first.id]: panelRevision }, components: [
            { type: 'text', text: panelRevision === 'old' ? 'lint failed at def456' : check(), children: [{ type: 'form', command: command.id }] },
          ] };
          case 'example/report': return { target_revisions: { [first.id]: 'ticket-' + first.id }, components: [
            { type: 'tabs', children: [
              { type: 'tab', label: 'Summary', children: [{ type: 'stat', label: 'Jobs', value: '12' }] },
              { type: 'tab', label: 'Actions', children: [{ type: 'form', command: command.id }] },
            ] },
          ] };
          default: assert.fail(request.view);
        }
      };
      await withPage(t, width, 'light', async page => {
        const card = page.locator(phone ? `[data-mobile-ticket-key="${first.id}"]` : `[data-ticket-id="${first.id}"]`);
        await expect(card).toContainText(check());
        assert.deepEqual(views.map(view => view.tickets.toSorted()), [[first.id, second.id]]);
        if (phone) await button(page.getByRole('navigation', { name: 'Main navigation' }), 'More').click();
        await button(page, 'Failed checks').click();
        const queue = page.locator('[data-plugin-view="example/failures"]');
        await expect(queue).toContainText(check());
        await expect(queue.locator('[data-plugin-pick]').first()).toHaveAttribute('data-plugin-pick', second.id);
        await queue.locator(`[data-plugin-pick="${first.id}"]`).click();
        await expect(button(queue, command.label)).toHaveAttribute('data-target', first.id);
        await button(queue, 'Open ' + first.id).click();
        const panel = page.locator('[data-plugin-view="example/checks"]');
        await expect(panel).toContainText('lint failed at def456');
        panelRevision = 'ticket-' + first.id;
        await button(panel, command.label).click();
        const dialog = page.getByRole('dialog', { name: command.label });
        const run = button(dialog, 'Run command');
        await expect(dialog.getByRole('alert')).toContainText('The ticket or command changed');
        await expect(run).toBeHidden();
        await button(dialog, 'Close').click();
        await expect(panel).toContainText(check());
        assert.deepEqual(runs, []);
        await button(panel, command.label).click();
        await dialog.getByRole('textbox').fill('main');
        if (!phone) {
          await expect(run).toBeDisabled();
          await dialog.getByRole('checkbox').check();
        }
        await expect(run).toBeEnabled();
        await run.click();
        await expect(dialog.getByText('Command complete.')).toBeVisible();
        assert.equal(runs.length, 1);
        assert.ok(runs[0].request_id);
        assert.deepEqual(runs[0], { board: 'fixture', revision: 'generation-1', source: 'primary', command: command.id,
          request_id: runs[0].request_id, ticket: first.id, target_revision: 'ticket-' + first.id, confirmed: !phone, args: { branch: 'main' } });
        await button(dialog, 'Close').click();
        await expect(panel).toContainText(check());
        await button(page, 'Report').click();
        const report = page.locator('[data-plugin-view="example/report"]');
        await expect(report).toContainText('Jobs');
        await button(report, 'Actions').click();
        await expect(button(report, command.label)).toHaveAttribute('data-target', first.id);
        await button(report, command.label).click();
        await expect(dialog.getByRole('textbox')).toBeVisible();
        await button(dialog, 'Close').click();
        pluginCatalog.views = [];
        pluginCatalog.commands = [];
        await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('config_reloaded'));
        await expect(button(page, 'Report')).toHaveCount(0);
        await expect(panel).toHaveCount(0);
        assert.equal(runs.length, 1);
      }, { sidebar: true, onlyRecords: true, records: [first, second], pluginCatalog, pluginView,
        pluginRun(request) { runs.push(request); return { request_id: request.request_id, status: 'complete', result: { status: 'passed' } }; } });
    });
  }
}
