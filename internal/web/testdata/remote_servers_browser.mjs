import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { detailPath, openTicket, stamp, ticket } from './browser_fixture.mjs';
import { detailPanel, phoneOutputView, terminalGrid } from './browser_scenes.mjs';

const id = 'kon-shared';
const source = 'server-studio';
const remote = `${source}/${id}`;
const studioPath = detailPath(source, id);
const localPath = detailPath('primary', id);
const namesakes = (fields, studio = {}) => ({
  onlyRecords: true,
  ticketSources: [{ id: source, kind: 'server', name: 'Studio', available: true }],
  records: [ticket(id, 'Local task', fields), ticket(id, 'Studio task', { ...fields, source, ...studio })],
});

async function sourcesChanged(page) {
  await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_sources_changed'));
}

async function rawLog(page) {
  const popup = page.waitForEvent('popup');
  await page.getByRole('button', { name: /raw/i }).filter({ visible: true }).click();
  return popup;
}

export function registerRemoteServerTests(test, withPage, pickRun) {
  test('Studio: drag into a custom column declared only on the owner', async t => {
    const options = namesakes({ status: 'open' });
    options.records.push(ticket('kon-check', 'Another check', { source, status: 'checking' }));
    const writes = [];
    await withPage(t, 1920, 'dark', async (page, fixture) => {
      const card = page.locator(`[data-ticket-id="${remote}"]`);
      const target = page.locator('#col-checking');
      await expect(target).toHaveAttribute('data-drop-status', 'checking');
      await card.dragTo(target);
      await expect(target.locator(`[data-ticket-id="${remote}"]`)).toBeVisible();
      assert.deepEqual(writes, [{ status: 'checking' }]);
      assert.equal(fixture.records.get(`primary/${id}`).status, 'open');
    }, {
      ...options,
      beforeNavigation: async (page, fixture) => {
        await page.route(`**/api/servers/${source}/config`, route => route.fulfill({ json: { custom_statuses: ['checking'] } }));
        await page.route(`**${studioPath}/move`, route => {
          const body = route.request().postDataJSON();
          writes.push(body);
          const record = fixture.records.get(remote);
          record.status = body.status;
          return route.fulfill({ json: record });
        });
      },
    });
  });

  for (const width of [390, 1440]) {
    const phone = width === 390;
    test(`Studio: recover a stale card and run only its saved settings at ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const card = key => page.locator(phone ? `[data-mobile-ticket-key="${key}"]` : `[data-ticket-id="${key}"]`);
        const server = fixture.behavior.ticketSources[0];
        await expect(card(remote)).toContainText('Studio task');
        await expect(card(id)).toContainText('Local task');
        Object.assign(server, { available: false, error: 'Authentication failed' });
        await sourcesChanged(page);
        const offline = page.getByText(/Studio is offline.*Authentication failed/);
        await expect(offline).toBeVisible();
        await expect(card(remote).getByText('Stale', { exact: true })).toBeVisible();
        await expect(card(id)).toBeVisible();

        Object.assign(server, { available: true, error: '' });
        Object.assign(fixture.records.get(remote), { title: 'Reconnected task', branch: 'studio/updated' });
        await page.locator('.ticket-refresh-banner').getByRole('button', { name: 'Retry', exact: true }).click();
        await expect(offline).toBeHidden();
        await expect(card(remote)).toContainText('Reconnected task');
        assert.ok(fixture.boardQueries.some(query => query.retry));
        if (phone) {
          await card(remote).click();
          await page.getByRole('button', { name: /^Run on Studio/ }).click();
        } else {
          await card(remote).dragTo(page.locator('#col-in_progress'));
        }
        const confirm = page.getByRole('dialog', { name: `Run ${id} on Studio`, exact: true });
        await expect(confirm.getByText('studio/updated', { exact: true })).toBeVisible();
        assert.deepEqual(fixture.mutations, []);
        await confirm.getByRole('button', { name: 'Run on Studio', exact: true }).click();
        await expect(confirm).toBeHidden();
        assert.deepEqual(fixture.mutations.map(m => m.path), [studioPath + '/run']);
        assert.equal(fixture.records.get(remote).status, 'todo');
        assert.equal(fixture.records.get(`primary/${id}`).status, 'open');
      }, namesakes({ branch: 'local/main' }, { branch: 'studio/original' }));
    });

    test(`Studio: review becomes read-only offline and completes with the refreshed outcome at ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const server = fixture.behavior.ticketSources[0];
        const review = page.getByRole('button', { name: 'Review outcome', exact: true });
        const dialog = page.getByRole('dialog', { name: 'Review on Studio', exact: true });
        const done = dialog.getByRole('button', { name: 'Mark done', exact: true });
        await openTicket(page, id, source);
        await review.click();
        await expect(dialog).toContainText('Initial Studio result');
        await expect(done).toBeEnabled();
        server.available = false;
        await sourcesChanged(page);
        await expect(dialog.getByRole('alert')).toContainText('Studio is offline');
        await expect(done).toBeHidden();
        await dialog.getByRole('button', { name: 'Close', exact: true }).click();
        await expect(review).toBeHidden();

        Object.assign(fixture.records.get(remote), { final_summary: 'Updated Studio result', review_revision: 'studio-v2' });
        server.available = true;
        await sourcesChanged(page);
        await review.click();
        await expect(dialog).toContainText('Updated Studio result');
        assert.deepEqual(fixture.reviewCompletions, []);
        await done.click();
        await expect(dialog).toBeHidden();
        await expect(review).toBeHidden();
        assert.deepEqual(fixture.reviewCompletions, [{ path: studioPath + '/review-complete', body: { review_revision: 'studio-v2' } }]);
        assert.equal(fixture.records.get(remote).status, 'done');
        assert.equal(fixture.records.get(`primary/${id}`).status, 'human_review');
      }, namesakes({ status: 'human_review', final_summary: 'Local result', review_revision: 'local' },
        { final_summary: 'Initial Studio result', review_revision: 'studio-v1' }));
    });

    test(`Studio: a late terminal reconnect cannot take over a same-ID local session at ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const pane = async line => {
          await page.waitForFunction(terminalGrid);
          await page.waitForFunction(text => Alpine.$data(document.body).terminalConnected &&
            termState.term?.buffer.active.getLine(0)?.translateToString(true) === text, line);
        };
        const takeOver = page.getByRole('button', { name: phone ? 'Type in terminal' : 'Watching · take over', exact: true });
        const inputs = () => fixture.terminalInputs.map(({ url, data }) => [url.pathname, data]);
        const send = async key => {
          await takeOver.click();
          if (phone) await page.locator('.mobile-terminal-keys').getByRole('button', { name: key, exact: true }).click();
          else await page.locator('.xterm:visible .xterm-helper-textarea').press(key);
        };
        await openTicket(page, id, source);
        const watch = page.getByRole('button', { name: 'Watch live', exact: true });
        if (phone) await watch.click();
        await pane('Studio terminal');
        await send('Enter');
        const first = [studioPath + '/terminal', '\r'];
        await expect.poll(inputs).toEqual([first]);
        await fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Connection lost' });
        await page.evaluate(() => { window.__fixtureHoldOpen = true; });
        await page.getByRole('button', { name: 'retry connection', exact: true }).click();
        await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
        assert.equal(fixture.sockets.at(-1).pathname, studioPath + '/terminal');
        assert.equal(fixture.sockets.at(-1).searchParams.has('rw'), false);
        await page.evaluate(() => { window.__fixtureHoldOpen = false; });
        await openTicket(page, id);
        if (phone) await watch.click();
        await pane('Local terminal');
        await page.evaluate(() => window.__fixturePendingOpens.splice(0).forEach(open => open()));
        await send('Tab');
        await expect.poll(inputs).toEqual([first, [`/ws/terminal/${id}`, '\t']]);
        await pane('Local terminal');
        assert.deepEqual(fixture.mutations, []);
      }, {
        ...namesakes({ status: 'in_progress', started_at: stamp, stage: 'code', can_edit: false }),
        terminalSnapshots: { [remote]: 'Studio terminal', [id]: 'Local terminal' },
      });
    });

    test(`Studio: isolate activity, raw logs and changes across same-ID tickets at ${width}px`, async t => {
      const history = [0, 1].map(run => ({ stage: 'code', run, started_at: stamp, completed_at: stamp, exit_code: 0 }));
      const changes = path => ({ branch: 'shared', base: 'main', files: [{ path, added: 1, deleted: 0 }], commits: [] });
      await withPage(t, width, 'dark', async (page, fixture) => {
        const activity = page.locator('#activity-scroll:visible');
        const files = page.getByRole('region', { name: 'Changes', exact: true });
        await openTicket(page, id, source);
        await detailPanel(page, 'Changes');
        await expect(files).toContainText('studio.go');
        if (phone) {
          await phoneOutputView(page, 'Stage logs');
          await expect(page.locator('pre:visible')).toHaveText('Studio raw second run');
          await phoneOutputView(page, 'Activity');
        } else await detailPanel(page, 'Output');
        await expect(activity).toContainText('Studio second run');
        await pickRun(page, 'code#0');
        await expect(activity).toContainText('Studio first run');
        const popup = await rawLog(page);
        await popup.waitForURL('blob:**');
        await expect(popup.locator('body')).toHaveText('Studio raw first run');
        await popup.close();
        assert.ok(!fixture.requests.some(r => r.startsWith(`GET ${localPath}`)));

        // The second raw request belongs to Studio even if the run and branch match locally.
        const held = fixture.holdRead(studioPath + '/logs');
        const pending = await rawLog(page);
        await expect.poll(() => held.claimed).toBe(true);
        await openTicket(page, id);
        if (phone) await phoneOutputView(page, 'Activity');
        else await detailPanel(page, 'Output');
        await expect(activity).toContainText('Local second run');
        held.release();
        await held.done;
        await expect.poll(() => pending.isClosed()).toBe(true);
        await expect(activity).not.toContainText('Studio');
        await detailPanel(page, 'Changes');
        await expect(files).toContainText('local.go');
        await expect(files).not.toContainText('studio.go');
        assert.deepEqual(fixture.mutations, []);
      }, {
        ...namesakes({ status: 'done', stage: 'code', branch: 'shared', summary: 'Finished', history }),
        changes: { [remote]: changes('studio.go'), [id]: changes('local.go') },
        artifacts: {
          [`${remote}/code/0`]: [{ kind: 'text', text: 'Studio first run' }],
          [`${remote}/code/1`]: [{ kind: 'text', text: 'Studio second run' }],
          [`${id}/code/1`]: [{ kind: 'text', text: 'Local second run' }],
        },
        distinctRaw: true, rawOutputs: {
          [`${remote}/code/0`]: 'Studio raw first run', [`${remote}/code/1`]: 'Studio raw second run',
          [`${id}/code/1`]: 'Local raw second run',
        },
      });
    });
  }
}
