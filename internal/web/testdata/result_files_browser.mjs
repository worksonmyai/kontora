import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { detailPath, ticket } from './browser_fixture.mjs';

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

export function registerResultFileTests(test, withPage) {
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
