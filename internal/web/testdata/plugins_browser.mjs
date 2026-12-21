import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { openTicket, ready, source as folder, sourcePath, ticket } from './browser_fixture.mjs';

const button = (parent, name) => parent.getByRole('button', { name, exact: true });

const studio = 'server-studio';
const shared = 'kon-shared';
const remote = `${studio}/${shared}`;
const packageStatus = 'Studio · ci 2.0 (active)';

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

    test(`remote plugin state, ticket edits and stream gaps on ${platform} refresh only Studio`, async t => {
      const options = remotePluginOptions();
      const peer = options.serverPlugins[studio];
      const render = peer.view;
      let checks = 'Waiting';
      peer.view = request => request.view === 'ci/checks' ? { components: [{ type: 'text', text: checks }] } : render(request);
      await withPage(t, width, 'light', async (page, fixture) => {
        const emit = (type, payload = {}) => page.evaluate(([type, data]) => window.__fixtureSSE
          .findLast(s => s.url === '/api/events' && !s.closed).emit(type, data), [type, { source: studio, ...payload }]);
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
        fields: [{ name: 'branch', type: 'string', required: true }] };
      Object.assign(peer.catalog, { commands: [command], target_revision: 'reviewed', operations: ['catalog', 'view', 'events', 'run', 'requests'] });
      peer.catalog.views.find(v => v.id === 'ci/checks').commands = [command.id];
      peer.view = request => request.view === 'ci/checks' ? { components: [{ type: 'form', command: command.id, ticket: shared }],
        target_revisions: { [shared]: 'reviewed' } } : render(request);
      const writes = [], reads = [];
      peer.run = request => { writes.push(request); return {}; };
      peer.receipt = (id, board) => { reads.push({ id, board }); return { request_id: id, status: 'complete', result: { outcome: 'passed' } }; };
      await withPage(t, width, 'light', async (page, fixture) => {
        await card(page, remote).click();
        const panel = page.locator('[data-plugin-view="ci/checks"]');
        const open = button(panel, 'Refresh checks on Studio');
        const dialog = page.getByRole('dialog', { name: 'Refresh checks on Studio' });
        const emit = type => page.evaluate(([type, source]) => window.__fixtureSSE
          .findLast(s => s.url === '/api/events' && !s.closed).emit(type, { source }), [type, studio]);
        await open.click();
        await expect(dialog).toContainText(shared);
        await dialog.getByRole('checkbox').check();
        await emit('server_plugins_disconnected');
        await expect(dialog).toContainText('out of date');
        await button(dialog, 'Close').click();
        await expect(open).toHaveCount(0);
        const held = fixture.holdRead(`/api/servers/${studio}/plugins/view`, { method: 'POST' });
        await emit('server_plugins_connected');
        await expect.poll(() => held.claimed).toBe(true);
        await expect(open).toHaveCount(0);
        held.release();
        await open.click();
        await dialog.getByRole('textbox').fill('feature-private');
        await dialog.getByRole('checkbox').check();
        await button(dialog, 'Run command').click();
        await expect(button(dialog, 'Check status')).toBeVisible();
        assert.equal(writes.length, 1);
        const { request_id, ...input } = writes[0];
        assert.deepEqual(input, { board: 'studio-board', revision: 'studio-v2', source: 'primary', command: command.id,
          args: { branch: 'feature-private' }, ticket: shared, target_revision: 'reviewed', confirmed: true });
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
