import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { detailPath, routeTo, source, ticket } from './browser_fixture.mjs';
import { artifactEntry, artifactFixture, artifactTab, capturePath, expectRevision, pageRun, viewer } from './artifact_ticket_fixture.mjs';

const id = 'kon-results';
// A 1x1 PNG.
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');
const record = () => ticket(id, 'Screens for review', { status: 'human_review', stage: 'code', can_edit: false,
  notes: [{ id: 'n1', text: 'Looks **good**.\n\n- keep `docs`', author: 'Reviewer', author_kind: 'human', at: '2026-12-01T10:06:00Z' }],
  history: [{ stage: 'code', run: 0, agent: 'fixture-agent', started_at: '2026-12-01T10:00:00Z', completed_at: '2026-12-01T10:05:00Z',
    exit_code: 0, run_outcome: 'complete', invocation_id: 'inv-1', summary: 'Took screenshots.',
    outputs: { artifacts: [{ name: 'Home screen', path: 'shots/home.png' }, { name: 'Bundle', path: 'out/bundle.zip' }],
      documents: [{ title: 'Runbook', url: 'https://docs.example.test/runbook' }] },
    captures: [{ id: 'artifacts-0', output: 'artifacts', index: 0, path: 'shots/home.png', size: png.length, sha256: 'a'.repeat(64), media_type: 'image/png' }] }] });

async function showOverview(page, width) {
  if (width < 768) await page.getByRole('navigation', { name: 'Ticket panels' }).getByRole('button', { name: 'Ticket', exact: true }).click();
  else if (await page.getByRole('button', { name: 'Overview', exact: true }).count()) await page.getByRole('button', { name: 'Overview', exact: true }).click();
}

const action = (page, name) => page.getByRole('button', { name, exact: true });

async function publishRevision(page, server) {
  const execution = 'a0030000-0010-4000-8000-000000000003';
  const prior = server.graph_execution;
  server.history.push({ ...pageRun('recovery', 1, 1, 'new-replay', execution),
    started_at: '2026-12-01T10:08:00Z', completed_at: '2026-12-01T10:09:00Z' });
  server.outputs_revision = 'b'.repeat(64);
  server.graph_execution = { version: 2, execution_id: execution, definition_fingerprint: prior.definition_fingerprint,
    revision: 2, visit: 1, visit_id: `${execution}.1`, start_node: 'recovery', current_node: 'finished', at_end: true,
    transitions: [{ from: 'recovery', port: 'complete', to: 'finished', revision: 2 }],
    previous_executions: [...prior.previous_executions, { execution_id: prior.execution_id,
      definition_fingerprint: prior.definition_fingerprint, transitions: prior.transitions }] };
  // Ticket events carry identity but no reports or files. The new page must come from detail.
  const event = structuredClone(server);
  for (const run of event.history) { delete run.outputs; delete run.captures; }
  for (const key of ['body', 'description', 'description_tail', 'graph_definition']) delete event[key];
  delete event.graph_execution.transitions;
  delete event.graph_execution.previous_executions;
  await page.evaluate(data => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_updated', data), event);
}

export function registerResultFileTests(test, withPage) {
  for (const [width, archived] of [[390, false], [1440, false], [390, true], [1440, true]]) {
    const kind = archived ? 'archived' : 'active';
    test(`Artifacts: ${kind} list, exact revisions and pinned detail refresh at ${width}px`, async t => {
      const { record, options, reads, shells } = artifactFixture(archived);
      await withPage(t, width, 'dark', async (page, fixture) => {
        const tab = artifactTab(page), report = artifactEntry(page, 'walkthrough'), replay = artifactEntry(page, 'recovery');
        await expect(tab).toHaveCount(1);
        await expect(tab).toContainText('2');
        await tab.click();
        await expect(page.locator('[data-artifact-entry]:visible')).toHaveCount(2);
        for (const entry of [report, replay]) await expect(entry).toContainText('Release report');
        await expect(report).toContainText(/walkthrough/i);
        await expect(report).toContainText(/Run 3 · 3 revisions/i);
        await expect(replay).toContainText(/recovery/i);
        await expect(viewer(page)).toHaveCount(0);
        assert.deepEqual([reads, shells], [[], []]);

        await report.click();
        await expectRevision(page, 'latest-report');
        const picker = page.getByRole('combobox', { name: 'Revision' });
        await expect(picker.locator('option')).toHaveCount(3);
        await expect(picker.locator('option').last()).toContainText(record.history[0].workflow_execution_id);
        await picker.selectOption({ index: 2 });
        await expectRevision(page, 'prior-report');
        if (width === 390) {
          await expect(report).toBeHidden();
          await action(page, 'Back to artifacts').click();
          await expect(viewer(page)).toHaveCount(0);
        } else {
          const box = await report.boundingBox(), frame = await viewer(page).boundingBox();
          assert.ok(box.x + box.width <= frame.x, 'Desktop keeps the list beside the open page');
        }
        await replay.click();
        const pre = await expectRevision(page, 'replay');
        const original = await pre.elementHandle();
        const detailReads = fixture.detailReads.length;
        await publishRevision(page, fixture.records.get(`primary/${record.id}`));
        const newer = action(page, 'Newer revision available');
        await expect(newer).toBeVisible();
        assert.ok(fixture.detailReads.length > detailReads);
        await expectRevision(page, 'replay');
        assert.ok(await original.evaluate(el => el.isConnected), 'Refresh must preserve the open document');
        assert.deepEqual(reads, ['latest-report', 'prior-report', 'replay'].map(capturePath));
        await newer.click();
        await expectRevision(page, 'new-replay');
        await expect(newer).toBeHidden();
        await expect(picker.locator('option')).toHaveCount(2);
        if (width === 390) await action(page, 'Back to artifacts').click();
        await expect(tab).toContainText('2');
        await expect(page.locator('[data-artifact-entry]:visible')).toHaveCount(2);
        await expect(replay).toContainText(/2 revisions/i);
        assert.deepEqual(fixture.mutations, []);
      }, options);
    });

    test(`Artifacts: ${kind} stale capture after navigation and missing file at ${width}px`, async t => {
      const { options, reads } = artifactFixture(archived);
      await withPage(t, width, 'light', async (page, fixture) => {
        // Delay a completed fetch, even if navigation aborts its signal. Only the new selection owns the viewer.
        await page.evaluate(() => {
          const fetch = window.fetch;
          window.fetch = async (...args) => {
            const response = await fetch(...args);
            if (!response.url.endsWith('/runs/latest-report/files/documents-0')) return response;
            window.fetch = fetch;
            const copy = new Response(await response.arrayBuffer(), { headers: response.headers });
            await new Promise(resolve => { window.releaseCapture = resolve; });
            return copy;
          };
        });
        await artifactTab(page).click();
        await artifactEntry(page, 'walkthrough').click();
        await page.waitForFunction(() => !!window.releaseCapture);
        await routeTo(page, archived ? '#/archive/t/kon-archived' : '#/t/kon-draft');
        await expect(artifactTab(page)).toHaveCount(0);
        await routeTo(page, options.hash);
        await page.route(`**${capturePath('replay')}`, route => {
          fixture.expectedHTTPFailures.push(route.request().url());
          return route.fulfill({ status: 404, json: { error: 'Capture not found' } });
        });
        await artifactTab(page).click();
        await artifactEntry(page, 'recovery').click();
        const status = page.locator('[data-artifacts] [role="status"]');
        await expect(status).toContainText('Unavailable');
        await page.evaluate(async () => {
          window.releaseCapture();
          await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        });
        await expect(status).toContainText('Unavailable');
        await expect(viewer(page)).toHaveCount(0);
        assert.deepEqual(reads, [capturePath('latest-report')]);
        if (width === 390) await action(page, 'Back to artifacts').click();
        await artifactEntry(page, 'walkthrough').click();
        await expectRevision(page, 'latest-report');
        assert.deepEqual(fixture.mutations, []);
      }, options);
    });
  }

  test('Artifacts: imported, secondary and peer captures do not enable the tab', async t => {
    const { record, options, reads, shells } = artifactFixture();
    const peer = 'server-studio';
    options.records.push({ ...record, source, kontora: false, can_control: false }, { ...record, source: peer });
    options.ticketSources = [{ id: source, name: 'Secondary', available: true }, { id: peer, kind: 'server', name: 'Studio', available: true }];
    record.history = record.history.map(run => ({ ...run, imported: true }));
    await withPage(t, 1440, 'dark', async page => {
      await expect(artifactTab(page)).toHaveCount(0);
      for (const folder of [source, peer]) {
        await routeTo(page, `#/s/${folder}/t/${record.id}`);
        await expect(artifactTab(page)).toHaveCount(0);
      }
      assert.deepEqual([reads, shells], [[], []]);
    }, options);
  });

  for (const [width, source] of [[390], [1440], [1440, 'server-studio']]) test(`Results: captured ${source ? 'server ' : ''}files preview and download, paths and URLs are never read at ${width}px`, async t => {
    const fileRequests = [], remote = [], files = detailPath(source || 'primary', id) + '/runs/inv-1/files/artifacts-0';
    await withPage(t, width, 'dark', async page => {
      await showOverview(page, width);
      const deliverables = page.locator('[data-deliverables]').filter({ visible: true }).first();
      const shot = deliverables.locator('li[data-deliverable-kind="artifacts"]').filter({ hasText: 'Home screen' });
      await expect(shot.getByRole('img', { name: 'Home screen' })).toBeVisible();
      await expect(shot.getByRole('link', { name: 'Download Home screen' })).toHaveAttribute('href', files);
      const bundle = deliverables.locator('li').filter({ hasText: 'Bundle' });
      await expect(bundle).toContainText('out/bundle.zip');
      await expect(bundle).toContainText('Not captured. The path is a reference only.');
      await expect(bundle.getByRole('link')).toHaveCount(0);
      const runbook = deliverables.getByRole('link', { name: 'Runbook' });
      await expect(runbook).toHaveAttribute('href', 'https://docs.example.test/runbook');
      await expect(runbook).toHaveAttribute('rel', 'noopener noreferrer');
      await expect.poll(() => fileRequests.length).toBe(1);
      assert.deepEqual(fileRequests, [files + '?view=1']);
      assert.deepEqual(remote, [], 'no reported URL is fetched');
    }, {
      hash: (source ? '#/s/' + source : '#') + '/t/' + id, records: [{ ...record(), ...(source && { source }) }],
      ...(source && { ticketSources: [{ id: source, kind: 'server', name: 'Studio', available: true }] }),
      beforeNavigation: async page => {
        page.on('request', request => { if (new URL(request.url()).hostname.endsWith('example.test')) remote.push(request.url()); });
        await page.route('**/tickets/*/runs/**', route => {
          const url = new URL(route.request().url());
          fileRequests.push(url.pathname + url.search);
          return route.fulfill({ status: 200, contentType: 'image/png', body: png });
        });
      },
    });
  });

  for (const width of [390, 1440]) test(`Results: wait and run deliverables refresh from detail at ${width}px`, async t => {
    const sha = 'a1234567'.repeat(5), url = 'https://checks.example.test/1';
    const check = { name: '<em>Verify</em> ' + 'name'.repeat(30), url, status: 'failed', sha };
    const result = record();
    result.outputs_revision = 'one';
    result.history[0].outputs = {
      issues: [{ title: 'Bug report', url }, { title: 'Unsafe', url: 'https://checks.example.test/?token=secret' }],
      pushes: [{ repository: url, branch: 'feat/work', sha }], previews: [{ url, sha, environment: 'Preview 1' }],
      deployments: [{ environment: 'staging', sha, url }], releases: [{ tag: 'release-1', version: '1.2.3', sha, url }],
    };
    delete result.history[0].captures;
    result.graph_definition = { version: 2, entry: 'verify',
      nodes: [{ id: 'verify', type: 'wait', mode: 'example/checks' }, { id: 'end', type: 'end', status: 'human_review' }],
      edges: [{ from: { node: 'verify', port: 'complete' }, to: 'end' }] };
    result.graph_execution = { execution_id: 'exec', revision: 3, current_node: 'end', at_end: true,
      wait_history: [{ id: 'wait-1', node_id: 'verify', kind: 'example/checks' }],
      transitions: [{ from: 'verify', port: 'complete', to: 'end', revision: 3, outputs: { ci: [check] } }] };
    await withPage(t, width, 'dark', async (page, fixture) => {
      await showOverview(page, width);
      const list = page.locator('[data-deliverables]:visible').first();
      const ci = list.locator('[data-deliverable-kind="ci"]');
      await expect(ci).toContainText('failed');
      await expect(ci).toContainText('verify · wait');
      await expect(ci.getByRole('button', { name: 'Copy commit SHA a123456' })).toBeVisible();
      await expect(list.locator('em')).toHaveCount(0);
      await expect(list.getByRole('link')).toHaveCount(6);
      for (const name of [check.name, 'Bug report', 'feat/work', 'Preview 1', 'staging', 'release-1']) {
        const link = list.getByRole('link', { name, exact: true });
        await expect(link).toHaveAttribute('href', url);
        await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
        if (width === 390) assert.ok((await link.boundingBox()).height >= 44);
      }
      assert.ok(await list.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
      const reads = () => fixture.requests.filter(request => request === 'GET /api/tickets/' + id).length;
      const before = reads();
      const server = fixture.records.get(`primary/${id}`);
      server.outputs_revision = 'two';
      server.graph_execution.transitions[0].outputs.ci[0].status = 'passed';
      const event = structuredClone(server);
      delete event.graph_execution.transitions[0].outputs;
      delete event.history[0].outputs;
      await page.evaluate(data => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_updated', data), event);
      await expect(ci).toContainText('passed');
      await expect(list.getByRole('link')).toHaveCount(6);
      assert.equal(reads(), before + 1);
      if (width === 390) {
        await page.getByText('Workflow graph · execution end', { exact: true }).filter({ visible: true }).click();
        const trace = page.locator('[data-workflow-trace]:visible');
        await trace.getByText('Full trace and runs', { exact: true }).click();
        await expect(trace.locator('[data-deliverable-kind="ci"]')).toContainText('passed');
      } else {
        await page.locator('[data-ticket-tabs]').getByRole('button', { name: /workflow$/i }).click();
        const pane = page.locator('[data-workflow-graph]:visible');
        await pane.getByRole('button', { name: /^verify, / }).click();
        const inspector = pane.getByRole('complementary', { name: 'Node inspector' });
        await expect(inspector.locator('[data-deliverable-kind="ci"]')).toContainText('passed');
        await expect(inspector.locator('[data-deliverable-kind="issues"]')).toHaveCount(0);
      }
      assert.equal(fixture.mutations.length, 0);
    }, { hash: '#/t/' + id, records: [result], config: { pipeline_infos: [{ name: result.pipeline, graph_definition: result.graph_definition }] } });
  });

  test('Results: Copy Markdown on a read-only note shows its source when the clipboard is refused', async t => {
    await withPage(t, 1440, 'light', async (page, fixture) => {
      await page.getByRole('button', { name: /^Notes/ }).first().click();
      const note = page.locator('article').filter({ hasText: 'Looks' }).first();
      await expect(note.getByRole('button', { name: 'Edit' })).toBeHidden();
      await note.getByRole('button', { name: 'Copy note as Markdown' }).click();
      const source = note.locator('textarea[data-note-copy-source]');
      await expect(source).toBeVisible();
      await expect(source).toHaveValue('Looks **good**.\n\n- keep `docs`');
      assert.equal(fixture.mutations.length, 0, 'copying changes nothing');
    }, {
      hash: '#/t/' + id, records: [record()], clipboardUnavailable: true,
      beforeNavigation: async page => {
        await page.addInitScript(() => { document.execCommand = () => false; });
      },
    });
  });
}
