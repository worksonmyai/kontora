import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ticket } from './browser_fixture.mjs';

const button = (parent, name) => parent.getByRole('button', { name, exact: true });

export function registerPluginTests(test, withPage) {
  for (const [platform, width] of [['desktop', 1280], ['phone', 390]]) {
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
