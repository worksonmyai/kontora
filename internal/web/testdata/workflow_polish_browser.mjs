import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { expect } from 'playwright/test';
import { detailPath, openTicket, ticket } from './browser_fixture.mjs';
import { artifactEntry, artifactFixture, artifactTab, capturePath, expectRevision, viewer } from './artifact_ticket_fixture.mjs';

// Standalone synthetic snapshots shared with the graph model tests.
const snapshot = kind => JSON.parse(readFileSync(new URL(`./workflow-polish-${kind}.ticket.json`, import.meta.url), 'utf8'));
const finished = snapshot('finished');
const running = snapshot('running');
const optionsFor = ({ id, title, ...data }) => ({
  records: [ticket(id, title, structuredClone(data))],
  config: { pipeline_infos: [{ name: data.pipeline, graph_definition: data.graph_definition }] },
  costs: { [id]: { id, cost_usd: null, tracked_runs: data.history.length, priced_runs: 0, stages: [],
    runs: data.history.map(({ stage }, history_index) => ({ stage, history_index, cost_usd: null, tracked_runs: 1, priced_runs: 0 })) } },
});
const ticketTab = (page, name) => page.locator('[data-ticket-tabs]').getByRole('button', { name, exact: true });
const button = (scope, name) => scope.getByRole('button', { name, exact: true });
const nodeButton = (nodes, id) => nodes.getByRole('button', { name: new RegExp(`(?:^|\\W)${id}(?:$|\\W)`) });
const watchSession = inspector => inspector.getByRole('button', { name: /^Watch session\b/i });

async function showWorkflow(page) {
  const tab = ticketTab(page, 'Workflow');
  await tab.press('Enter');
  await expect(tab).toHaveAttribute('aria-pressed', 'true');
  const pane = page.locator('[data-workflow-graph]:visible');
  const inspector = pane.getByLabel('Node inspector', { exact: true });
  const nodes = pane.getByRole('region', { name: 'Workflow nodes', exact: true });
  await expect(inspector).toBeVisible();
  return { pane, header: pane.locator(':scope > header'), nodes, inspector };
}

async function expectLayout(nodes, inspector, stacked) {
  const graph = await nodes.boundingBox();
  const panel = await inspector.boundingBox();
  assert.ok(graph && panel, 'Both the graph and the inspector must be rendered');
  if (stacked) {
    assert.ok(panel.y >= graph.y + graph.height - 1,
      `Inspector must stack below the graph: ${JSON.stringify({ graph, panel })}`);
  } else {
    assert.ok(panel.x >= graph.x + graph.width - 1 && panel.y < graph.y + graph.height,
      `Inspector must sit next to the graph: ${JSON.stringify({ graph, panel })}`);
    assert.ok(panel.width > 320, 'The inspector must use the available wide layout rather than stay capped at 320px');
  }
  assert.ok(await nodes.page().evaluate(() => Math.max(document.documentElement.scrollWidth, document.body.scrollWidth) <= innerWidth + 1),
    'The graph and trace may scroll locally, but must not widen the page');
}

const continuousMotion = locator => locator.evaluate(el => el.getAnimations({ subtree: true })
  .some(animation => animation.playState === 'running' && animation.effect?.getTiming().iterations === Infinity));

async function artifactWorkflow(page, phoneTrace) {
  if (phoneTrace) {
    await button(page.getByRole('navigation', { name: 'Ticket panels' }), 'Ticket').click();
    await page.getByText('Workflow graph · execution finished', { exact: true }).filter({ visible: true }).click();
    const trace = page.locator('[data-workflow-trace]:visible');
    await trace.getByText('Full trace and runs', { exact: true }).click();
    return { select: async () => {}, panel: trace.locator('[data-workflow-run]:visible') };
  }
  await button(page.locator('[data-ticket-tabs]:visible, .archive-detail-tabs:visible'), 'Workflow').click();
  const pane = page.locator('[data-workflow-graph]:visible');
  const nodes = pane.getByRole('region', { name: 'Workflow nodes' });
  const panel = pane.getByRole('complementary', { name: 'Node inspector' });
  return { panel, select: async node => {
    await nodeButton(nodes, node).click();
    await expect(panel.getByRole('heading', { name: node, exact: true })).toBeVisible();
  } };
}

export function registerWorkflowPolishTests(test, withPage) {
  for (const [width, archived] of [[390, false], [1440, false], [390, true], [1440, true]]) {
    const kind = archived ? 'archived' : 'active';
    test(`Artifacts: ${kind} Workflow opens exact runs and restores focus at ${width}px`, async t => {
      const { options, reads, shells } = artifactFixture(archived);
      await withPage(t, width, 'dark', async (page, fixture) => {
        const trace = width === 390 && !archived;
        const { panel, select } = await artifactWorkflow(page, trace);
        await select('walkthrough');
        const links = node => panel.locator(`[data-artifact-open="${node}"]`);
        await expect(links('walkthrough')).toHaveCount(2);
        await expect(panel.locator('[data-artifact-invocation="prior-report"]')).toHaveCount(0);
        if (!trace) {
          await expect(links('walkthrough').first()).toHaveAttribute('data-artifact-invocation', 'latest-report');
          await expect(panel).toContainText('Run 3');
        }
        await expect(viewer(page)).toHaveCount(0);
        assert.deepEqual([reads, shells], [[], []], 'Inspecting a node must not fetch or mount any page');
        for (const [node, invocation] of [['walkthrough', 'first-report'], ['recovery', 'replay']]) {
          if (node === 'recovery') await select(node);
          const link = links(node).and(page.locator(`[data-artifact-invocation="${invocation}"]`));
          await expect(link).toHaveText('Release report');
          await link.press('Enter');
          await expect(artifactTab(page)).toHaveAttribute('aria-pressed', 'true');
          await expect(artifactEntry(page, node)).toHaveAttribute('aria-pressed', 'true');
          const pre = await expectRevision(page, invocation);
          // In source-only mode scroll is reader state. Neither frame may be rebuilt.
          const original = await pre.elementHandle();
          const frame = viewer(page).contentFrame().locator('iframe');
          await expect(frame).toHaveAttribute('sandbox', '');
          // Measure the same element relative to its frame without running a script in srcdoc.
          const offset = async () => (await original.boundingBox()).y - (await frame.boundingBox()).y;
          const start = await offset();
          await frame.hover();
          await page.mouse.wheel(0, 120);
          await expect.poll(offset).toBe(start - 120);
          const expand = button(page, 'Expand');
          await expand.press('Enter');
          const exit = button(page, 'Exit focus');
          await expect(exit).toBeFocused();
          await expect(artifactEntry(page, node)).toBeHidden();
          await expect(button(page, 'Back to Workflow')).toBeHidden();
          await exit.press(node === 'walkthrough' ? 'Escape' : 'Enter');
          await expect(expand).toBeFocused();
          await expectRevision(page, invocation);
          await expect.poll(offset).toBe(start - 120);
          await button(page, 'Back to Workflow').click();
          await expect(viewer(page)).toHaveCount(0);
          if (!trace) await expect(panel.getByRole('heading', { name: node, exact: true })).toBeVisible();
          await expect(links(node).and(page.locator(':focus'))).toHaveCount(1);
        }
        assert.deepEqual(reads, ['first-report', 'replay'].map(capturePath));
        assert.equal(shells.length, 2);
        assert.deepEqual(fixture.mutations, []);
      }, options);
    });
  }

  test('Artifacts: failed retry keeps prior success but Workflow never borrows a previous execution', async t => {
    const { record, options, reads } = artifactFixture();
    const execution = record.graph_execution;
    record.status = 'paused';
    record.stage = 'walkthrough';
    Object.assign(execution, { current_node: 'walkthrough', at_end: false, visit: 1, visit_id: `${execution.execution_id}.1`,
      revision: 1, attempt: 2, transitions: [], loops: [] });
    const failure = { ...record.history[1], run_outcome: 'failed', exit_code: 1, outcome_reason: 'Page generation failed' };
    delete failure.captures;
    delete failure.outputs;
    delete failure.summary;
    record.history = [record.history[0], failure, { ...failure, run: 2, invocation_id: 'failed-retry', visit_attempt: 2 }];
    await withPage(t, 1440, 'light', async page => {
      const { panel } = await artifactWorkflow(page, false);
      await expect(panel.getByRole('heading', { name: 'walkthrough', exact: true })).toBeVisible();
      await expect(panel).toContainText('Page generation failed');
      await expect(panel.locator('[data-artifact-open]')).toHaveCount(0);
      await artifactTab(page).click();
      const entry = artifactEntry(page, 'walkthrough');
      await expect(entry).toContainText(/previous execution/i);
      await expect(entry).toContainText(/retry failed/i);
      await expect(entry).toContainText('1 revision');
      assert.deepEqual(reads, []);
      await entry.click();
      await expectRevision(page, 'prior-report');
    }, options);
  });

  test('Workflow polish: keyboard inspection, trace and clipboard', async t => {
    await withPage(t, 1800, 'dark', async (page, fixture) => {
      await openTicket(page, finished.id);
      const { pane, header, nodes, inspector } = await showWorkflow(page);
      await expectLayout(nodes, inspector, false);
      await expect(header.getByText(/^finished\s*·\s*done$/i)).toBeVisible();
      const end = nodeButton(nodes, 'finished');
      await expect(end).toHaveAttribute('aria-current', 'step');
      await expect(end).toHaveAttribute('aria-pressed', 'true');

      const proofread = nodeButton(nodes, 'proofread');
      await expect(proofread).toContainText('4m', { useInnerText: true });
      await expect(proofread).toContainText(/changes requested/i, { useInnerText: true });
      await expect(proofread).not.toContainText(/unknown/i, { useInnerText: true });
      await expect(nodes.getByText('complete', { exact: true }).filter({ visible: true })).toHaveCount(0);
      await proofread.press('Space');
      await expect(proofread).toBeFocused();
      await expect(proofread).toHaveAttribute('aria-pressed', 'true');
      await expect(end).toHaveAttribute('aria-pressed', 'false');
      await expect(inspector.getByRole('heading', { name: 'proofread', exact: true })).toBeVisible();
      await expect(inspector.getByText(finished.history[1].outcome_reason, { exact: true })).toBeVisible();
      await expect(watchSession(inspector)).toBeHidden();

      const trace = pane.getByRole('region', { name: 'Trace', exact: true });
      await expect(trace.getByRole('heading', { name: 'Trace', exact: true })).toBeVisible();
      const table = trace.getByRole('table');
      await expect(table.getByRole('columnheader')).toHaveText([/^Rev(?:ision)?$/i, 'Transition', 'Result', 'Time']);
      const review = table.getByRole('row').filter({ hasText: /proofread.*complete.*is-ready/s });
      await expect(review).toBeVisible();
      await expect(review).toContainText(/changes[ _]requested/i);
      const loop = table.getByRole('row').filter({ hasText: /revision-limit.*repeat.*revise/s });
      await expect(loop).toBeVisible();
      const packed = table.getByRole('row').filter({ hasText: /package.*complete.*deliver/s });
      await expect(packed).toContainText('57s');

      // The selected row gains emphasis without pinning a specific color token.
      const rowFill = () => packed.evaluate(row => [row, ...row.cells].map(el => getComputedStyle(el).backgroundColor));
      const before = await rowFill();
      const packageNode = nodeButton(nodes, 'package');
      await packageNode.press('Enter');
      await expect(packageNode).toHaveAttribute('aria-pressed', 'true');
      await expect(proofread).toHaveAttribute('aria-pressed', 'false');
      await expect.poll(rowFill).not.toEqual(before);

      const copied = () => page.evaluate(() => window.__fixtureCopied);
      await button(header, 'Copy execution ID').click();
      await expect.poll(copied).toBe(finished.graph_execution.execution_id);
      await button(trace, 'Copy as text').click();
      const text = finished.graph_execution.transitions.map(({ from, port, to, revision }) => `r${revision}: ${from}.${port} -> ${to}`).join('\n');
      await expect.poll(copied).toBe(text);
      assert.deepEqual(fixture.mutations, []);
    }, optionsFor(finished));
  });

  test('Workflow polish: stacked inspector opens activity and confirms a selected restart', async t => {
    const record = finished, stage = 'package';
    const activityText = 'Saved activity for the sample digest package.';
    await withPage(t, 1024, 'light', async (page, fixture) => {
      const path = detailPath('primary', record.id);
      const previewPath = path + '/workflow-restart-preview';
      const restartPath = path + '/workflow-restart-from';
      const previews = [], posts = [];
      const execution = record.graph_execution;
      const restartedID = 'f17e0003-0010-4000-8000-000000000003';
      await page.route(`**${previewPath}?*`, route => {
        const request = route.request();
        previews.push({ method: request.method(), query: [...new URL(request.url()).searchParams] });
        const exits = record.graph_definition.edges.filter(edge => edge.from.node === stage)
          .map(({ from, to }) => ({ port: from.port, to }));
        return route.fulfill({ json: { node: stage, node_type: 'agent', exits, first: stage, status: 'todo',
          execution_id: execution.execution_id, preview_token: `fixture-preview-${previews.length}` } });
      });
      await page.route(`**${restartPath}`, route => {
        const request = route.request();
        posts.push({ method: request.method(), body: request.postDataJSON() });
        const saved = fixture.records.get(`primary/${record.id}`);
        Object.assign(saved, { status: 'todo', stage, graph_execution: { execution_id: restartedID, revision: 1,
          current_node: stage, start_node: stage, visit: 1, visit_id: `${restartedID}.1`, previous_executions: [execution] } });
        return route.fulfill({ json: saved });
      });

      await openTicket(page, record.id);
      const { pane, nodes, inspector } = await showWorkflow(page);
      await expectLayout(nodes, inspector, true);
      const selected = nodeButton(nodes, stage);
      await selected.click();
      await expect(inspector.getByRole('heading', { name: stage, exact: true })).toBeVisible();
      await expect(inspector.getByText(record.history[3].outcome_reason, { exact: true })).toBeVisible();
      await inspector.getByRole('button', { name: /^Open activity\b/i }).click();
      await expect(ticketTab(page, 'Activity')).toHaveAttribute('aria-pressed', 'true');
      await expect(page.getByText(activityText, { exact: true }).filter({ visible: true })).toBeVisible();
      assert.ok(fixture.artifactReads.some(read => read.id === record.id && read.stage === stage && read.run === 0),
        'Open activity must fetch this node’s occurrence, not history index 3');

      await ticketTab(page, 'Workflow').click();
      await expect(selected).toHaveAttribute('aria-pressed', 'true');
      const name = `Restart from ${stage}`;
      const confirmation = inspector.getByRole('group', { name, exact: true });
      const preview = button(inspector, name);
      await preview.click();
      await expect(confirmation.getByText(`Start a new execution at ${stage}`, { exact: true })).toBeVisible();
      await expect(confirmation.getByText(/Configured exits:.*complete → deliver.*failed → needs-check/)).toBeVisible();
      await expect(confirmation.getByText(/Earlier nodes are skipped/)).toBeVisible();
      assert.deepEqual(posts, [], 'Preview must not restart the ticket');
      await button(confirmation, 'Cancel').press('Enter');
      await expect(confirmation).toBeHidden();
      assert.deepEqual(posts, [], 'Cancel must not restart the ticket');

      await preview.click();
      await button(confirmation, name).click();
      await expect.poll(() => posts).toEqual([{ method: 'POST', body: { node: stage, preview_token: 'fixture-preview-2' } }]);
      assert.deepEqual(previews, Array.from({ length: 2 }, () => ({ method: 'GET', query: [['node', stage]] })));
      await expect(confirmation).toBeHidden();
      const debug = pane.locator('summary').filter({ hasText: /^Debug info\b/i });
      await debug.click();
      await expect(pane.getByText(`Execution ${restartedID} · started at ${stage} · revision 1`, { exact: false })).toBeVisible();
      assert.equal(posts.length, 1, 'Confirm sends exactly one restart');
    }, { ...optionsFor(record), artifacts: { [`${record.id}/${stage}/0`]: [{ kind: 'text', text: activityText }] } });
  });

  test('Workflow polish: live exits, restart guard, reduced motion and Watch session', async t => {
    await withPage(t, 1800, 'dark', async (page, fixture) => {
      await openTicket(page, running.id);
      const terminal = page.locator('#terminal-session .xterm-screen');
      // Live tickets initially open the session. Wait until attach has finished
      // before hiding its grid; Watch session may reuse that same connection.
      const connected = () => page.evaluate(() => window.__fixtureSockets.some(socket => socket.readyState === WebSocket.OPEN));
      await expect.poll(connected).toBe(true);
      const { pane, header, nodes, inspector } = await showWorkflow(page);
      await expect(terminal).toBeHidden();
      await expect(header.getByText(/^running\s*·\s*revise$/i)).toBeVisible();
      const current = nodeButton(nodes, 'revise');
      await expect(current).toHaveAttribute('aria-current', 'step');
      await expect(current).toHaveAttribute('aria-pressed', 'true');
      await expect(current).toContainText(/running\s*·\s*attempt 1/i);
      await expect(inspector.getByRole('heading', { name: 'revise', exact: true })).toBeVisible();
      await expect(inspector.getByText(running.history[1].outcome_reason, { exact: true })).toBeVisible();
      await expect(inspector.getByText(/next on success/i)).toBeVisible();
      const currentPosition = nodes.locator('.workflow-node-position').filter({ has: nodeButton(page, 'revise') });
      const failure = currentPosition.getByRole('img', { name: 'failed → needs-check, pauses the ticket', exact: true });
      await expect(failure).toBeVisible();
      await expect(failure).toHaveAttribute('data-state', 'next');
      await expect(nodes.locator('.workflow-edge[data-state="next"]')).toHaveCount(1);
      const liveRow = pane.getByRole('table').getByRole('row', { name: /^now revise running\b/i });
      await expect(liveRow).toBeVisible();
      await expect(liveRow.getByRole('cell', { name: '1m 12s', exact: true })).toBeVisible();

      const restart = button(inspector, 'Restart from revise');
      await expect(restart).toBeVisible();
      await expect(restart).toBeDisabled();
      await expect(inspector.getByText('Restart is available once the run stops.', { exact: true })).toBeVisible();
      assert.ok(!fixture.requests.some(request => /\/workflow-restart(?:-preview|-from)?$/.test(request)));

      await expect.poll(() => continuousMotion(current)).toBe(true);
      await page.emulateMedia({ reducedMotion: 'reduce' });
      await expect.poll(() => continuousMotion(pane)).toBe(false);
      await expect(current).toContainText(/running\s*·\s*attempt 1/i);

      await watchSession(inspector).click();
      await expect(ticketTab(page, 'Session')).toHaveAttribute('aria-pressed', 'true');
      await expect(terminal).toBeVisible();
      await expect.poll(connected).toBe(true);
      assert.ok(fixture.sockets.some(url => url.pathname === `/ws/terminal/${running.id}`));
      assert.deepEqual(fixture.mutations, []);
    }, { ...optionsFor(running), reducedMotion: 'no-preference', beforeNavigation: page =>
      page.clock.setFixedTime(new Date(Date.parse(running.started_at) + 72_000)) });
  });
}
