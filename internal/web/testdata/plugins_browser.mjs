import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { routeTo, stamp, ticket } from './browser_fixture.mjs';

const button = (parent, name) => parent.getByRole('button', { name, exact: true });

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
        { id: 'example/report', kind: 'ticket_tab', label: 'Report' },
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
          case 'example/report': return { components: [{ type: 'stat', label: 'Jobs', value: '12' }] };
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
        await expect(page.locator('[data-plugin-view="example/report"]')).toContainText('Jobs');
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
