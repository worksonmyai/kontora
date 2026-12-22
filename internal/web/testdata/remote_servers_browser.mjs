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
  test('Studio: dragging Human review to Done opens the owner review before completion', async t => {
    await withPage(t, 1920, 'dark', async (page, fixture) => {
      const card = page.locator(`[data-ticket-id="${remote}"]`);
      const done = page.locator('#col-done');
      const dialog = page.getByRole('dialog', { name: 'Review on Studio', exact: true });
      await card.dragTo(done);
      await expect(dialog).toContainText('Studio result');
      assert.deepEqual(fixture.reviewCompletions, []);
      assert.equal(fixture.records.get(remote).status, 'human_review');
      await dialog.getByRole('button', { name: 'Mark done', exact: true }).click();
      await expect(dialog).toBeHidden();
      assert.deepEqual(fixture.reviewCompletions, [{ path: studioPath + '/review-complete', body: { review_revision: 'studio-v1' } }]);
      assert.equal(fixture.records.get(remote).status, 'done');
      assert.equal(fixture.records.get(`primary/${id}`).status, 'human_review');
    }, namesakes({ status: 'human_review', final_summary: 'Local result', review_revision: 'local' },
      { final_summary: 'Studio result', review_revision: 'studio-v1' }));
  });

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
          await card(remote).hover();
          await card(remote).getByRole('button', { name: 'More actions' }).click();
          await page.getByRole('button', { name: /^Run on Studio/ }).click();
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

    test(`Studio: archive, restore and delete a ticket on its server at ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const writes = [];
        await page.route(`**${studioPath}{/archive,/restore,}`, route => {
          const request = route.request(), method = request.method();
          if (method === 'GET') return route.fallback();
          writes.push([method, new URL(request.url()).pathname, request.postData()]);
          const record = fixture.records.get(remote);
          if (method === 'DELETE') {
            assert.equal(request.headers()['x-kontora-confirm'], 'delete-ticket-file');
            fixture.records.delete(remote);
            return route.fulfill({ status: 204 });
          }
          record.status = request.url().endsWith('/archive') ? 'archived' : 'done';
          return route.fulfill({ json: record });
        });
        const trigger = phone ? page.getByRole('button', { name: 'Ticket menu', exact: true }) : page.locator('[x-ref="desktopDetailMenuTrigger"]');
        const choose = async name => {
          await trigger.click();
          const menu = phone ? page.getByRole('dialog', { name: 'Ticket actions' }) : page.getByRole('menu').filter({ visible: true });
          await menu.getByRole(phone ? 'button' : 'menuitem', { name, exact: true }).click();
        };
        await openTicket(page, id, source);
        await choose('Archive…');
        const archive = page.getByRole('dialog', { name: `Archive Studio · ${id}?`, exact: true });
        await expect(archive).toContainText('Its file stays on Studio.');
        await archive.getByRole('textbox').fill('Superseded');
        await archive.getByRole('button', { name: 'Archive', exact: true }).click();
        await expect(archive).toBeHidden();
        const restore = page.getByRole('button', { name: 'Restore on Studio', exact: true }).filter({ visible: true });
        await restore.click();
        await expect(restore).toHaveCount(0);
        assert.equal(fixture.records.get(remote).status, 'done');
        await choose('Delete ticket…');
        const confirm = page.getByRole('dialog', { name: /Delete ticket/ });
        await expect(confirm).toContainText('the markdown ticket file on Studio');
        await confirm.getByRole('button', { name: 'Delete ticket', exact: true }).click();
        await expect(confirm).toBeHidden();
        assert.deepEqual(writes, [['POST', studioPath + '/archive', '{"note":"Superseded"}'],
          ['POST', studioPath + '/restore', null], ['DELETE', studioPath, null]]);
        assert.equal(fixture.records.get(`primary/${id}`).status, 'done');
        await openTicket(page, id, 'other');
        await expect(page.getByText('Folder task', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        if (phone) await trigger.click();
        else await expect(trigger).toBeHidden();
        for (const name of [/Archive…/, /Delete ticket…/, /^Restore/, /^Release wait/]) {
          await expect(page.getByRole('button', { name }).or(page.getByRole('menuitem', { name })).filter({ visible: true })).toHaveCount(0);
        }
      }, (() => {
        const options = namesakes({ status: 'done' });
        options.ticketSources.push({ id: 'other', path: '/other/tickets', available: true });
        options.records.push(ticket(id, 'Folder task', { source: 'other', status: 'done', can_control: false, can_edit: false }));
        return options;
      })());
    });

    test(`Studio: release and restart a workflow on its server at ${width}px`, async t => {
      const execution = { execution_id: 'execution', revision: 2, visit_id: 'visit', visit: 1, current_node: 'approve',
        wait: { id: 'wait', kind: 'human', phase: 'pending', execution_id: 'execution', visit_id: 'visit', node_id: 'approve' } };
      const workflow = { status: 'paused', stage: 'approve', stages: [], graph_execution: execution,
        graph_definition: { version: 2, entry: 'approve', nodes: [
          { id: 'approve', type: 'wait', mode: 'human' }, { id: 'shipped', type: 'end', status: 'done' },
        ], edges: [{ from: { node: 'approve', port: 'released' }, to: 'shipped' }] } };
      await withPage(t, width, 'dark', async (page, fixture) => {
        const writes = [];
        const record = fixture.records.get(remote);
        await page.route(`**${studioPath}/{workflow-release,workflow-restart}`, route => {
          const path = new URL(route.request().url()).pathname;
          const body = route.request().postDataJSON();
          writes.push([path, body?.reason]);
          if (path.endsWith('/workflow-restart')) {
            Object.assign(record, { status: 'todo', graph_execution: { ...execution, execution_id: 'next', wait: undefined } });
            return route.fulfill({ json: record });
          }
          const receipt = { id: 'receipt', request_id: body.request_id, reason: body.reason };
          Object.assign(record, { status: 'done', stage: 'shipped', graph_execution: { ...execution, revision: 3, current_node: 'shipped',
            at_end: true, wait: undefined, wait_history: [{ ...execution.wait, phase: 'released', receipt }] } });
          return route.fulfill({ json: receipt });
        });
        const questions = [];
        page.on('dialog', dialog => { questions.push(dialog.message()); return dialog.accept(); });
        await openTicket(page, id, source);
        const trace = page.locator('[data-workflow-trace]:visible');
        const openTrace = () => trace.getByText('Full trace and runs').click();
        if (phone) {
          await phoneOutputView(page, 'Activity');
          await openTrace();
        }
        const surface = phone ? trace : page.getByRole('region', { name: 'Workflow release' });
        await surface.getByRole('textbox', { name: 'Release reason' }).fill('Checked on MacBook');
        await surface.getByRole('button', { name: /^Release wait/ }).click();
        await expect(surface.getByText(phone ? /Release accepted for wait/ : /Receipt receipt accepted/)).toBeVisible();
        if (!phone) await page.locator('[data-ticket-tabs]').getByRole('button', { name: 'Workflow', exact: true }).click();
        await page.getByRole('button', { name: /^Restart at/ }).filter({ visible: true }).click();
        await expect.poll(() => writes).toEqual([[studioPath + '/workflow-release', 'Checked on MacBook'], [studioPath + '/workflow-restart', undefined]]);
        assert.match(questions[0], /^Restart on Studio at the configured graph entry/);
        await page.waitForFunction(() => Alpine.$data(document.body).selectedTicket.status === 'todo');
        assert.equal(fixture.records.get(`primary/${id}`).graph_execution.revision, 2);
      }, namesakes(workflow));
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
