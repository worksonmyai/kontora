import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { expect } from 'playwright/test';
import { openTicket, source, stamp, ticket } from './browser_fixture.mjs';
import { detailPanel } from './browser_scenes.mjs';

const id = 'kon-screens';
const repository = 'fixture/screens';
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');
const stable = { run: 0, name: 'Sidebar', pr: '41', report: 'review-sidebar', head: 'a'.repeat(40) };
const moving = { run: 1, name: 'Toolbar', pr: '42', report: 'review-toolbar', invocation: 'inv-toolbar', head: 'b'.repeat(40) };
const checked = 'c'.repeat(40), advanced = 'd'.repeat(40);
const pull = review => `https://github.com/${repository}/pull/${review.pr}`;
const file = (review, capture) => `/api/tickets/${id}/runs/${review.invocation || review.report}/files/${capture}`;
const activity = review => `${review.name} screenshot recorded`;
const command = { id: 'github-review/refresh', label: 'Refresh checks', scope: 'ticket', effects: ['state.write'] };
const view = { id: 'github-review/checks', kind: 'workflow_evidence', label: 'GitHub checks', commands: [command.id], features: ['view_controls', 'review_report'] };
const evidence = page => page.locator('[data-review-evidence]:visible');
const picker = page => evidence(page).getByLabel('Review report');
const checks = page => evidence(page).locator(`[data-plugin-view="${view.id}"]`);
const button = (parent, name) => parent.getByRole('button', { name, exact: true });

function reviews({ baseline = false } = {}) {
  const capturedFiles = {}, artifacts = {}, notes = [];
  const history = [stable, moving].map(review => {
    const { run, name, pr, report, invocation, head } = review;
    const completed_at = `2026-12-01T1${run}:05:00Z`;
    const path = `${name}.png`;
    const md = `**${name} saved report**\n\n![remote](https://images.invalid/remote.png)\n\n<img src="/forbidden.png">\n\n<button>Approve from prose</button>\n\n[execute](javascript:alert(1))`;
    const captures = [];
    function capture(output, path, contentType, body) {
      const key = output + '-0';
      capturedFiles[file(review, key)] = { contentType, body };
      captures.push({ id: key, output, index: 0, path, media_type: contentType, size: Buffer.byteLength(body),
        sha256: createHash('sha256').update(body).digest('hex') });
    }
    capture('documents', 'report.md', 'text/markdown', md);
    capture('artifacts', path, 'image/png', png);
    artifacts[`${id}/code/${run}`] = [{ kind: 'text', text: activity(review) }];
    notes.push({ id: 'note-' + pr, text: `Code attempt ${run + 1}: ${path} · [PR ${pr}](${pull(review)})`, author: 'Fixture', at: completed_at });
    const row = { stage: 'code', run: 0, agent: 'fixture-agent', started_at: `2026-12-01T1${run}:00:00Z`, completed_at,
      exit_code: 0, run_outcome: 'complete', summary: activity(review) };
    if (invocation) Object.assign(row, { invocation_id: invocation, captures,
      outputs: { artifacts: [{ name, path }], documents: [{ title: 'Report', path: 'report.md' }] } });
    if (!baseline) row.review = { id: report, project: 'Fixture repository', recorded_at: completed_at, head,
      external: { repository, review_id: pr }, markdown: 'documents-0', images: ['artifacts-0'], ...(!invocation && { captures }) };
    return row;
  });
  return { hash: '#/t/' + id, onlyRecords: true, capturedFiles, artifacts,
    records: [ticket(id, 'Review screens', { status: 'human_review', stage: 'code', history, notes, can_edit: false })] };
}

// Model only the browser boundary. The package's loopback tests exercise GitHub.
function github() {
  const snapshots = new Map(), runs = [], reads = [];
  return {
    runs, reads, snapshots,
    pluginCatalog: { views: [view], commands: [command] },
    pluginView(request) {
      reads.push(request);
      assert.equal(request.view, view.id);
      assert.deepEqual(request.tickets, [id]);
      assert.equal(request.source, 'primary');
      const lines = snapshots.get(request.report_id) || ['Not fetched'];
      return { target_revisions: { [id]: 'ticket-' + id }, components: [
        ...lines.map(text => ({ type: 'text', text })), { type: 'button', command: command.id, label: command.label,
          report_binding: 'binding-' + request.report_id }] };
    },
    pluginRun(request) {
      runs.push(request);
      const report = request.inspection.report_id;
      snapshots.set(report, report === moving.report ? [
        'Checks: stale', 'Fetched 2026-12-01 11:10:00 UTC', `PR head: ${advanced}`, `Checked earlier head: ${checked}`,
        `Report HEAD: ${moving.head}`, 'Mismatch: PR head differs from report HEAD',
      ] : ['Checks: passed', 'Fetched 2026-12-01 11:12:00 UTC', `PR head: ${stable.head}`, `Report HEAD: ${stable.head}`]);
      return { status: 'complete', request_id: request.request_id };
    },
  };
}

function unchanged(fixture) {
  assert.deepEqual(fixture.mutations, []);
  assert.deepEqual(fixture.enqueued, []);
  assert.equal(fixture.records.get('primary/' + id).status, 'human_review');
}

async function saved(page, review) {
  const root = evidence(page);
  await expect(picker(page)).toHaveValue(review.report);
  await expect(root.locator('strong')).toHaveText([review === stable ? 'Historical evidence' : 'Saved evidence', `${review.name} saved report`]);
  await expect(root).toContainText(`code · run ${review.run + 1}`);
  await expect(root).toContainText(`Checkout HEAD: ${review.head}`);
  await expect(root.locator(`a[href="${pull(review)}"]`)).toBeVisible();
  await expect(root.locator('img')).toHaveCount(1);
  const image = root.getByRole('img', { name: 'Review screenshot 1' });
  await expect(image).toHaveAttribute('src', file(review, 'artifacts-0') + '?view=1&generation=' + encodeURIComponent(stamp) + '&report_id=' + review.report);
  await image.scrollIntoViewIfNeeded();
  await expect.poll(() => image.evaluate(img => img.naturalWidth)).toBe(1);
  await expect(root.locator('a[href^="javascript:"], button:has-text("Approve from prose")')).toHaveCount(0);
  await expect(button(root, 'Open run')).toBeVisible();
}

async function refresh(page, plugin, review) {
  const count = plugin.runs.length;
  await button(checks(page), 'Refresh checks').click();
  const dialog = page.getByRole('dialog', { name: 'Refresh checks' });
  await button(dialog, 'Run command').click();
  await expect.poll(() => plugin.runs.length).toBe(count + 1);
  const run = plugin.runs[count];
  assert.equal(run.command, command.id);
  assert.equal(run.ticket, id);
  assert.equal(run.target_revision, 'ticket-' + id);
  assert.deepEqual(run.inspection, { view: view.id, tickets: [id], report_id: review.report,
    control: { type: 'button', command: command.id, label: command.label, ticket: id, report_binding: 'binding-' + review.report } });
  await button(dialog, 'Close').click();
}

export function registerReviewEvidenceTests(test, withPage, pickRun) {
  for (const [scope, width] of [['pane', 1280], ['source', 390], ['ticket', 390]]) {
    test(`review evidence late report and checks cannot cross a ${scope} switch at ${width}px`, async t => {
      const options = reviews(), plugin = github();
      options.records.push(ticket('kon-other', 'No review'), ticket(id, 'Other folder', { source, kontora: false, can_control: false }));
      await withPage(t, width, 'dark', async (page, fixture) => {
        const report = fixture.holdRead(file(moving, 'documents-0'), { delayBody: true });
        const snapshot = fixture.holdRead('/api/plugins/view', { method: 'POST', delayBody: true });
        report.release({ value: '**Obsolete report**' });
        snapshot.release({ value: { components: [{ type: 'text', text: 'Obsolete checks' }] } });
        await detailPanel(page, 'Changes');
        await page.waitForFunction(() => window.__fixturePendingDecodes?.size === 2);
        if (scope === 'pane') {
          await detailPanel(page, 'Notes');
          await expect(evidence(page)).toHaveCount(0);
          await detailPanel(page, 'Changes');
          await saved(page, moving);
          await expect(checks(page)).toContainText('Not fetched');
        } else {
          if (scope === 'source') await openTicket(page, id, source);
          else await openTicket(page, 'kon-other');
          await detailPanel(page, 'Changes');
          if (scope === 'source') await expect(page.getByText('Changes are unavailable for tickets from other folders.', { exact: true }).filter({ visible: true })).toBeVisible();
          await expect(evidence(page)).toHaveCount(0);
        }
        report.releaseBody();
        snapshot.releaseBody();
        await page.waitForFunction(() => window.__fixturePendingDecodes.size === 0);
        await expect(page.locator('body')).not.toContainText(/Obsolete report|Obsolete checks/);
        if (scope === 'pane') {
          await saved(page, moving);
          await expect(checks(page)).toContainText('Not fetched');
        } else {
          await expect(evidence(page)).toHaveCount(0);
          assert.equal(plugin.reads.length, 1);
        }
        assert.deepEqual(plugin.runs, []);
        unchanged(fixture);
      }, { ...options, ...plugin });
    });
  }

  test('review evidence changing reports while refresh is pending rebinds the next command', async t => {
    const plugin = github();
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const pending = fixture.holdRead('/api/plugins/run', { method: 'POST', delayBody: true });
      pending.release();
      await detailPanel(page, 'Changes');
      await refresh(page, plugin, moving);
      await page.waitForFunction(() => window.__fixturePendingDecodes?.size === 1);
      await picker(page).selectOption(stable.report);
      await saved(page, stable);
      await expect(checks(page)).toContainText('Not fetched');
      const before = plugin.reads.length;
      pending.releaseBody();
      await expect.poll(() => plugin.reads.length).toBeGreaterThan(before);
      assert.equal(plugin.reads.at(-1).report_id, stable.report);
      await expect(checks(page)).toContainText('Not fetched');
      await refresh(page, plugin, stable);
      await expect(checks(page)).toContainText(`PR head: ${stable.head}`);
      await expect(evidence(page)).not.toContainText(/stale|Toolbar saved report|Checked earlier head/);
      unchanged(fixture);
    }, { ...reviews(), ...plugin });
  });

  test('review evidence expires an open snapshot without contacting the provider', async t => {
    const plugin = github();
    const now = new Date('2026-12-01T12:00:00Z');
    plugin.snapshots.set(moving.report, ['Checks: passed']);
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await detailPanel(page, 'Changes');
      await expect(checks(page)).toContainText('Checks: passed');
      await page.clock.fastForward(121_000);
      await expect(checks(page)).toContainText('stale');
      await expect(checks(page)).not.toContainText('Checks: passed');
      await expect(button(checks(page), 'Refresh checks')).toBeVisible();
      assert.deepEqual(plugin.runs, []);
      unchanged(fixture);
    }, { ...reviews(), ...plugin, beforeNavigation: page => page.clock.install({ time: now }),
      pluginView: request => ({ ...plugin.pluginView(request), expires_at: now.getTime() / 1000 + 120 }) });
  });

  test('review evidence remains accessible after a branchless retry pauses without a report', async t => {
    const options = reviews();
    const record = options.records[0];
    record.status = 'paused';
    record.history.push({ stage: 'code', run: 2, agent: 'fixture-agent', exit_code: 1,
      started_at: '2026-12-01T12:00:00Z', completed_at: '2026-12-01T12:05:00Z' });
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await detailPanel(page, 'Changes');
      await expect(picker(page)).toHaveValue(moving.report);
      await expect(evidence(page).locator('strong')).toHaveText(['Historical evidence', 'Toolbar saved report']);
      assert.deepEqual(fixture.mutations, []);
      assert.deepEqual(fixture.enqueued, []);
    }, options);
  });

  test('review evidence missing current file never falls back to historical evidence', async t => {
    const plugin = github();
    plugin.snapshots.set(moving.report, ['Checks: unavailable']);
    await withPage(t, 390, 'dark', async (page, fixture) => {
      fixture.holdRead(file(moving, 'documents-0')).release({ failure: 'http' });
      await detailPanel(page, 'Changes');
      await expect(evidence(page)).toContainText('Saved report unavailable');
      await expect(picker(page)).toHaveValue(moving.report);
      assert.ok(!fixture.requests.includes('GET ' + file(stable, 'documents-0')));
      await button(evidence(page), 'Retry report').click();
      await saved(page, moving);
      await expect(checks(page)).toContainText('Checks: unavailable');
      assert.deepEqual(plugin.runs, []);
      unchanged(fixture);
    }, { ...reviews(), ...plugin });
  });

  for (const width of [390, 1280]) {
    test(`review evidence baseline: notes, links and separate run artifacts at ${width}px`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        if (width === 390) await detailPanel(page, 'Ticket');
        else if (await button(page, 'Overview').count()) await detailPanel(page, 'Summary');
        const results = page.locator('[data-deliverables]:visible').first();
        await expect(results.getByRole('img', { name: moving.name })).toHaveAttribute('src', file(moving, 'artifacts-0') + '?view=1');
        await expect(results.getByRole('img', { name: moving.name })).toBeVisible();
        await expect(results.getByRole('img', { name: stable.name })).toHaveCount(0);
        await detailPanel(page, 'Notes');
        for (const review of [stable, moving]) {
          const note = page.locator('article:visible').filter({ hasText: review.name + '.png' }).first();
          await expect(note.locator(`a[href="${pull(review)}"]`)).toBeVisible();
          await expect(note.locator('img')).toHaveCount(0);
        }
        await detailPanel(page, 'Output');
        for (const review of [stable, moving]) {
          await pickRun(page, `code#${review.run}`);
          await expect(page.getByText(activity(review), { exact: true }).filter({ visible: true }).first()).toBeVisible();
          assert.deepEqual(fixture.artifactReads.at(-1), { id, stage: 'code', run: review.run });
        }
        await detailPanel(page, 'Changes');
        await expect(evidence(page)).toHaveCount(0);
        await expect(page.locator('body')).not.toContainText(/Checked earlier head|PR head:|Refresh checks/);
        unchanged(fixture);
      }, reviews({ baseline: true }));
    });

    test(`review evidence without package or diff: sanitized reports, historical and exact runs at ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await detailPanel(page, 'Changes');
        for (const review of [moving, stable]) {
          if (review === stable) await picker(page).selectOption(review.report);
          await saved(page, review);
          await expect(checks(page)).toHaveCount(0);
          await button(evidence(page), 'Open run').click();
          await expect(page.getByText(activity(review), { exact: true }).filter({ visible: true }).first()).toBeVisible();
          assert.deepEqual(fixture.artifactReads.at(-1), { id, stage: 'code', run: review.run });
          await detailPanel(page, 'Changes');
        }
        assert.deepEqual(fixture.requests.filter(r => r.startsWith('POST /api/plugins/')), []);
        unchanged(fixture);
      }, reviews());
    });

    test(`review evidence explicit refresh: stable and advancing PR heads stay with their reports at ${width}px`, async t => {
      const plugin = github();
      await withPage(t, width, 'light', async (page, fixture) => {
        await detailPanel(page, 'Changes');
        await saved(page, moving);
        await expect(checks(page)).toContainText('Not fetched');
        assert.deepEqual(plugin.runs, []);
        await refresh(page, plugin, moving);
        for (const line of plugin.snapshots.get(moving.report)) await expect(checks(page)).toContainText(line);
        await expect(checks(page)).not.toContainText('passed');
        await saved(page, moving);
        await picker(page).selectOption(stable.report);
        await saved(page, stable);
        await expect(checks(page)).toContainText('Not fetched');
        assert.equal(plugin.runs.length, 1);
        await refresh(page, plugin, stable);
        for (const line of plugin.snapshots.get(stable.report)) await expect(checks(page)).toContainText(line);
        await expect(checks(page)).not.toContainText(/Mismatch|stale/);
        await saved(page, stable);
        unchanged(fixture);
      }, { ...reviews(), ...plugin });
    });
  }
}
