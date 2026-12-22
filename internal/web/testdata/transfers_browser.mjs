import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { detailPath, openTicket, ticket } from './browser_fixture.mjs';

const id = 'kon-transfer';
const peer = 'server-macbook';
const remote = `${peer}/${id}`;
const local = `primary/${id}`;
const route = { source: 'primary', destination: peer, id };
const title = 'Move the deployment ticket';
const button = (parent, name) => parent.getByRole('button', { name, exact: true });

function transferFixture({ reverse, pending, changed } = {}) {
  const requests = [];
  const starting = ticket(id, title, { source: reverse ? peer : 'primary', branch: 'deploy' });
  const options = {
    onlyRecords: true, records: [starting], config: { instance_name: 'Studio' },
    ticketSources: [{ id: peer, kind: 'server', name: 'MacBook', available: true }],
    async beforeNavigation(page, fixture) {
      await page.route(`**/api/servers/${peer}/config`, r => r.fulfill({ json: {
        ...fixture.config, instance_name: 'MacBook', supports_init_base_branch: true, agents: ['mac-agent'], channels: ['laptop'],
        pipelines: ['deploy', 'standard'], pipeline_infos: [{ name: 'deploy', stages: ['ship'] }],
      } }));
      let preview;
      await page.route('**/api/transfers/*', r => {
        const action = r.request().url().split('/').pop();
        const body = r.request().postDataJSON();
        if (action === 'capabilities') return r.fulfill({ json: { enabled: true } });
        requests.push({ action, body });
        if (action === 'prepare') {
          delete fixture.records.get(reverse ? remote : local).invocation_id;
          delete starting.invocation_id;
          return r.fulfill({ json: {} });
        }
        if (action === 'preview') {
          const moved = { ...starting, ...body.settings, source: body.destination, stage: '',
            claim_warnings: ['A related ticket is missing.'], agent: reverse ? 'fixture-agent' : 'mac-agent' };
          moved.run_preview = { repo: moved.path, agent: moved.agent, branch: moved.branch,
            stages: moved.pipeline === 'deploy' ? ['ship'] : ['plan', 'code'] };
          preview = { revision: 'source-revision', review: 'review-' + requests.length, ticket: moved };
          return r.fulfill({ json: preview });
        }
        if (pending && action === 'confirm') return r.fulfill({ json: { state: 'pending', error: 'Connection lost' } });
        fixture.records.delete(reverse ? remote : local);
        const record = structuredClone(preview.ticket);
        if (changed) record.run_preview.agent = 'replacement';
        fixture.records.set(reverse ? local : remote, record);
        return r.fulfill({ json: { state: 'completed', ticket: preview.ticket } });
      });
    },
  };
  return { requests, options };
}

export function registerTransferTests(test, withPage) {
  test('Studio: edit destination settings from Run and request one fresh run on MacBook', async t => {
    const { requests, options } = transferFixture();
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await openTicket(page, id);
      await button(page, 'Run…').click();
      await button(page, 'Move to MacBook…').click();
      const dialog = page.getByRole('dialog', { name: `Move ${id} to MacBook` });
      await expect(dialog.getByText('A related ticket is missing.')).toBeVisible();
      await button(dialog, 'Edit').click();
      await dialog.getByLabel('workflow', { exact: true }).selectOption('deploy');
      await dialog.getByLabel('path', { exact: true }).fill('/mac/project');
      await dialog.getByText('Notifications', { exact: true }).click();
      await button(dialog, 'laptop').click();
      await dialog.getByRole('button', { name: /^agent / }).click();
      await expect(dialog.getByRole('option', { name: /fixture-agent/ })).toHaveCount(0);
      await dialog.getByRole('option', { name: /mac-agent/ }).last().click();
      await expect(button(dialog, 'Move & run')).toBeDisabled();
      await button(dialog, 'Review changes').click();
      await expect(dialog.getByText('ship', { exact: true })).toBeVisible();
      await expect(dialog.getByText('/mac/project', { exact: true })).toBeVisible();
      await button(dialog, 'Move & run').click();
      await expect(dialog).toBeHidden();
      await expect.poll(() => new URL(page.url()).hash).toBe(`#/s/${peer}/t/${id}`);
      await expect.poll(() => fixture.mutations.map(m => m.path)).toEqual([detailPath(peer, id) + '/run']);
      const operation = requests[2].body.operation;
      assert.match(operation, /^[0-9a-f-]{36}$/);
      const settings = { pipeline: 'deploy', path: '/mac/project', agent: 'mac-agent', notify_channels: ['laptop'] };
      assert.deepEqual(requests, [
        { action: 'preview', body: route }, { action: 'preview', body: { ...route, settings } },
        { action: 'confirm', body: { ...route, settings, operation, revision: 'source-revision', review: 'review-2' } },
      ]);
    }, options);
  });

  test('Studio: a refused move from the phone keeps the original ticket and requires a new review', async t => {
    const { options } = transferFixture();
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await page.route('**/api/transfers/confirm', r => {
        fixture.expectedHTTPFailures.push(r.request().url());
        return r.fulfill({ status: 409, json: { error: 'The source ticket changed.' } });
      });
      await page.locator(`[data-mobile-ticket-key="${id}"]`).click();
      await button(page, 'Run…').click();
      await button(page, 'Move to MacBook…').click();
      const dialog = page.locator('#move-run');
      await button(dialog, 'Move & run').click();
      await expect(dialog.getByRole('alert')).toHaveText('The source ticket changed.');
      await expect(button(dialog, 'Move & run')).toBeDisabled();
      await expect(button(dialog, 'Move only')).toBeDisabled();
      await button(dialog, 'Cancel').click();
      await expect(button(page, 'Check status')).toBeHidden();
      assert.equal(new URL(page.url()).hash, `#/t/${id}`);
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });

  for (const width of [390, 1440]) test(`Studio: move back from MacBook without running at ${width}px`, async t => {
    const { requests, options } = transferFixture({ reverse: true });
    await withPage(t, width, 'light', async (page, fixture) => {
      if (width === 390) {
        await page.locator(`[data-mobile-ticket-key="${remote}"]`).click();
        await page.getByRole('button', { name: /^Run on MacBook/ }).click();
      } else {
        const card = page.locator(`[data-ticket-id="${remote}"]`);
        await card.hover();
        await button(card, 'More actions').click();
      }
      await button(page, 'Move to Studio…').click();
      await button(page.locator('#move-run'), 'Move only').click();
      await expect.poll(() => fixture.records.has(local)).toBe(true);
      if (width === 390) await expect.poll(() => new URL(page.url()).hash).toBe(`#/t/${id}`);
      else await expect(page.locator(`[data-ticket-id="${id}"]`)).toBeVisible();
      assert.deepEqual(requests[0], { action: 'preview', body: { source: peer, destination: 'primary', id } });
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });

  for (const entry of ['card', 'ticket', 'phone', 'drop']) test(`Studio: prepare an interrupted move from the ${entry}`, async t => {
    const reverse = entry !== 'phone';
    const { requests, options } = transferFixture({ reverse });
    options.records[0].invocation_id = 'stopped';
    const move = reverse ? 'Move to Studio…' : 'Move to MacBook…';
    await withPage(t, entry === 'phone' ? 390 : 1440, 'dark', async (page, fixture) => {
      await page.waitForFunction(() => Alpine.$data(document.body).transferRoutes.length === 2);
      const card = page.locator(`[data-ticket-id="${remote}"]`);
      if (entry === 'card') {
        await card.hover();
        await button(card, 'More actions').click();
      } else if (entry === 'drop') {
        await card.dragTo(page.locator('#col-in_progress'));
      } else {
        await openTicket(page, id, reverse ? peer : 'primary');
        if (entry === 'ticket') await button(page.getByRole('banner'), 'More actions').click();
        else await button(page, 'Ticket menu').click();
      }
      await page.getByRole(entry === 'ticket' ? 'menuitem' : 'button', { name: move, exact: true }).click();
      const dialog = page.locator('#move-run');
      await expect(button(dialog, 'Prepare move')).toBeVisible();
      assert.deepEqual(requests, []);
      await button(dialog, 'Prepare move').click();
      await expect(button(dialog, 'Move only')).toBeEnabled();
      const direction = reverse ? { source: peer, destination: 'primary', id } : route;
      assert.deepEqual(requests, [
        { action: 'prepare', body: { ...direction, invocation_id: 'stopped' } },
        { action: 'preview', body: direction },
      ]);
      await button(dialog, 'Move only').click();
      await expect(dialog).toBeHidden();
      assert.equal(requests[2].action, 'confirm');
      assert.equal(fixture.records.get(reverse ? local : remote).status, 'open');
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });

  test('Studio: an unconfirmed stop blocks the move before preview', async t => {
    const { requests, options } = transferFixture();
    options.records[0].invocation_id = 'uncertain';
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await page.route('**/api/transfers/prepare', r => {
        fixture.expectedHTTPFailures.push(r.request().url());
        return r.fulfill({ status: 409, json: { error: 'The previous run is not confirmed stopped.' } });
      });
      await openTicket(page, id);
      await button(page.getByRole('banner'), 'More actions').click();
      await page.getByRole('menuitem', { name: 'Move to MacBook…' }).click();
      const dialog = page.locator('#move-run');
      await button(dialog, 'Prepare move').click();
      await expect(dialog.getByRole('alert')).toHaveText('The previous run is not confirmed stopped.');
      await expect(button(dialog, 'Move only')).toBeHidden();
      assert.deepEqual(requests, []);
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });

  test('Studio: explain a blocked move from the card without sending a transfer request', async t => {
    const { requests, options } = transferFixture();
    options.records[0].status = 'todo';
    await withPage(t, 1440, 'dark', async page => {
      await page.waitForFunction(() => Alpine.$data(document.body).transferRoutes.length === 2);
      const card = page.locator(`[data-ticket-id="${id}"]`);
      await card.hover();
      await button(card, 'More actions').click();
      await button(page, 'Move to MacBook…').click();
      await expect(page.locator('#move-run').getByRole('alert')).toHaveText('Unqueue the ticket before moving it.');
      await expect(button(page, 'Move only')).toBeDisabled();
      assert.deepEqual(requests, []);
    }, options);
  });

  for (const reverse of [false, true]) test(`Studio: edit a dropped ticket on ${reverse ? 'MacBook' : 'Studio'} before running`, async t => {
    const { requests, options } = transferFixture({ reverse });
    options.records[0].base_branch = 'release';
    Object.assign(options.config, { agents: ['fixture-agent', 'studio-agent'], pipelines: ['standard', 'build'] });
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await page.waitForFunction(() => Alpine.$data(document.body).transferRoutes.length === 2);
      await page.locator(`[data-ticket-id="${reverse ? remote : id}"]`).dragTo(page.locator('#col-in_progress'));
      const dialog = page.locator('[data-dialog-layer="init"]');
      await expect(button(dialog, reverse ? 'Move to Studio…' : 'Move to MacBook…')).toBeVisible();
      await expect(dialog.locator('#init-branch')).toHaveValue('deploy');
      await expect(dialog.locator('#init-base-branch')).toHaveValue('release');
      const pipeline = reverse ? 'deploy' : 'build';
      const agent = reverse ? 'mac-agent' : 'studio-agent';
      await dialog.locator('#init-pipeline').selectOption('pipeline:' + pipeline);
      await dialog.locator('#init-agent').click();
      await dialog.getByRole('option', { name: new RegExp(agent) }).last().click();
      await dialog.locator('#init-branch').fill('feature/new');
      await dialog.locator('#init-base-branch').fill(reverse ? '' : 'main');
      assert.deepEqual(fixture.mutations, []);
      await button(dialog, 'Set up and run').click();
      await expect(dialog).toBeHidden();
      assert.deepEqual(requests, []);
      assert.deepEqual(fixture.mutations.map(m => m.path), [detailPath(reverse ? peer : 'primary', id) + '/init']);
      const { body } = fixture.mutations[0];
      assert.equal(body.pipeline, pipeline);
      assert.equal(body.agent, agent);
      assert.equal(body.branch, 'feature/new');
      assert.equal(body.base_branch, reverse ? '' : 'main');
    }, options);
  });

  for (const pending of [true, false]) test('Studio: drag to run, then ' + (pending ? 'check status after reload' : 'stop when the destination settings change'), async t => {
    const { requests, options } = transferFixture({ pending, changed: !pending });
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await page.waitForFunction(() => Alpine.$data(document.body).transferRoutes.length === 2);
      await page.locator(`[data-ticket-id="${id}"]`).dragTo(page.locator('#col-in_progress'));
      await button(page, 'Move to MacBook…').click();
      await button(page.locator('#move-run'), 'Move & run').click();
      if (pending) {
        await expect(page.getByText('Connection lost', { exact: true })).toBeVisible();
        await page.reload();
        await button(page, 'Check status').click();
        await expect(button(page, 'Check status')).toBeHidden();
        assert.deepEqual(requests[2], { action: 'status', body: { ...route, operation: requests[1].body.operation } });
      } else {
        await expect(page.getByRole('alert').filter({ hasText: 'Moved to MacBook' })).toBeVisible();
      }
      await expect(page.locator(`[data-ticket-id="${remote}"]`)).toBeVisible();
      assert.equal(requests.filter(r => r.action === 'confirm').length, 1);
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });
}
