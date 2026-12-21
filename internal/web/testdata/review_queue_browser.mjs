import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { deferred, detailPath, openTicket, source, stamp, ticket } from './browser_fixture.mjs';

const view = { plugin: 'example', id: 'review', kind: 'human_review_queue', label: 'Review outcomes' };
const chooserName = 'Review views';
const column = 'human_review';
const columnRoute = '#/column/human_review';
const queryText = 'queue fixture';
const searchText = `${queryText} agent:=fixture-agent`;
const project = 'Fixture repository';
const newer = '2026-10-02T10:00:00Z';
const layouts = [['desktop', 1280], ['phone', 320]];
const button = (parent, name) => parent.getByRole('button', { name, exact: true });
const dialogFor = (page, name = view.label) => page.getByRole('dialog', { name, exact: true });
const viewChoice = (chooser, label) => chooser.getByRole('button').filter({ hasText: label });
const reviewHeader = (page, phone) => phone ? page.locator('.mobile-ios-column-header')
  : page.getByRole('group', { name: 'Human review column', exact: true });
const primaryPath = id => detailPath('primary', id);
const outcomePath = id => `/api/tickets/${encodeURIComponent(id)}/review-outcome`;
const completionPath = id => primaryPath(id) + '/review-complete';
const completion = t => ({ path: completionPath(t.id), body: { review_revision: t.review_revision } });
const exactReads = (fixture, t) => fixture.requests.filter(req => req === `GET ${primaryPath(t.id)}`).length;
const outcomeReads = (fixture, t) => fixture.requests.filter(req => req === `GET ${outcomePath(t.id)}`).length;
const outcome = (dialog, t) => dialog.getByText(t.final_summary, { exact: true });
const markDone = dialog => button(dialog, 'Mark done');
const refreshOutcome = dialog => button(dialog, 'Refresh outcome');

function review(id, title, extra = {}) {
  return ticket(id, title, { status: column, finished_at: stamp, stage: 'code',
    final_summary: `Final outcome for ${id}.`, review_revision: `revision-${id}`, ...extra });
}

const options = (records, webViews = [view]) => ({ onlyRecords: true, records, config: { web_views: webViews } });

async function emit(page, type, data = {}) {
  await page.evaluate(({ type, data }) => {
    const stream = window.__fixtureSSE.findLast(s => !s.closed && s.url === '/api/events');
    if (!stream) throw new Error('No active board event stream');
    stream.emit(type, data);
  }, { type, data });
}

async function open(page) {
  await button(page, view.label).click();
  const dialog = dialogFor(page);
  await expect(dialog).toBeVisible();
  return dialog;
}

export function registerReviewQueueTests(test, withPage) {
  for (const [platform, width] of layouts) {
    test(`individual server review on ${platform} requires a new decision after an edit`, async t => {
      const server = { id: 'server-studio', kind: 'server', name: 'Studio', available: true };
      const local = review('kon-shared', 'Local ticket');
      const studio = review(local.id, 'Studio ticket', { source: server.id, final_summary: 'First result', review_revision: 'first' });
      const path = detailPath(server.id, studio.id) + '/review-complete';
      const phone = platform === 'phone';
      await withPage(t, width, 'light', async (page, fixture) => {
        await openTicket(page, studio.id, server.id);
        const header = phone ? page.locator('.mobile-ticket-status-line') : page.getByRole('banner');
        await header.getByRole('button', { name: /Set status$/ }).click();
        const picker = phone ? dialogFor(page, 'Set status') : page.getByRole('menu', { name: 'Move to' });
        await expect(picker).toBeVisible();
        await expect(picker.getByText('Done', { exact: true })).toHaveCount(0);
        await page.keyboard.press('Escape');
        await button(page, 'Review outcome').click();
        const dialog = dialogFor(page, 'Review on Studio');
        await expect(dialog).toBeInViewport({ ratio: 1 });
        await expect(button(dialog, 'Skip')).toHaveCount(0);
        await expect(outcome(dialog, studio)).toBeVisible();
        Object.assign(fixture.records.get(`${server.id}/${studio.id}`), { final_summary: 'Updated result', review_revision: 'updated' });
        await markDone(dialog).click();
        await expect(dialog.getByRole('alert')).toHaveText(/stale/);
        await expect(markDone(dialog)).toHaveCount(0);
        await button(dialog, 'Review again').click();
        await expect(dialog.getByText('Updated result')).toBeVisible();
        assert.deepEqual(fixture.reviewCompletions, [{ path, body: { review_revision: 'first' } }]);
        fixture.behavior.reviewTransportFailures.set(path, 'after-write');
        await markDone(dialog).click();
        await expect(dialog).toBeHidden();
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket.status)).toBe('done');
        assert.deepEqual(fixture.reviewCompletions, ['first', 'updated'].map(review_revision => ({ path, body: { review_revision } })));
        assert.deepEqual(fixture.mutations.map(m => m.path), [path]);
        assert.equal(fixture.records.get(`primary/${local.id}`).status, column);
      }, { ...options([local, studio], []), ticketSources: [server] });
    });

    test(`review queue keeps the filtered ${platform} scope in one ID snapshot and reviews a fixed list`, async t => {
      const phone = platform === 'phone';
      // The queue must include tickets beyond the largest board window.
      const matching = Array.from({ length: 103 }, (_, i) => {
        const n = String(i).padStart(3, '0');
        return review(`kon-review-${n}`, `Queue fixture ${n}`);
      });
      const [first, second, third] = matching;
      const records = [...matching,
        review(first.id, 'Queue fixture secondary namesake', { source, kontora: false, can_control: false,
          finished_at: newer, review_revision: undefined }),
        review('kon-review-text', 'Unrelated ticket', { finished_at: newer }),
        review('kon-review-agent', 'Queue fixture different agent', { agent: 'other-agent', finished_at: newer }),
        review('kon-review-done', 'Queue fixture already done', { status: 'done', finished_at: newer, review_revision: undefined }),
        ...(phone ? [review('kon-review-project', 'Queue fixture different project', { path: '/fixtures/other-project', finished_at: newer })] : []),
      ];
      await withPage(t, width, 'light', async (page, fixture) => {
        const launch = button(page, view.label);
        if (phone) {
          await expect(launch).toHaveCount(0);
          await page.locator(`button[data-ios-status="${column}"]`).tap();
          await expect(page).toHaveURL(url => url.hash === columnRoute);
          await button(page, 'Filters').tap();
          const filters = page.getByRole('dialog', { name: 'Ticket filters', exact: true });
          await filters.getByRole('combobox', { name: 'Project', exact: true }).selectOption(project);
          await button(filters, 'Close').tap();
          await button(page, 'By project').tap();
          await page.getByRole('searchbox', { name: 'Search this list', exact: true }).fill(searchText);
        } else {
          await page.getByRole('textbox', { name: 'Search tickets', exact: true }).fill(searchText);
        }
        await expect(launch).toHaveCount(1);
        await expect(button(reviewHeader(page, phone), view.label)).toBeVisible();
        const row = id => page.locator(phone ? `[data-mobile-ticket-key="${id}"]` : `[data-ticket-id="${id}"]`);
        await expect(row('kon-review-text')).toHaveCount(0);
        await expect(row(first.id)).toBeVisible();
        await expect(row(matching.at(-1).id)).toHaveCount(0);

        const start = fixture.boardQueries.length;
        const queue = await open(page);
        await expect(queue.getByRole('heading', { name: 'Final Outcome', exact: true })).toBeVisible();
        await expect(outcome(queue, first)).toBeVisible();
        await expect(markDone(queue)).toBeEnabled();
        await expect(queue.getByRole('status').filter({ hasText: 'Ticket 1 of 103' })).toBeVisible();
        await expect(queue).toBeInViewport({ ratio: 1 });
        assert.equal(exactReads(fixture, first), 0);
        assert.equal(outcomeReads(fixture, first), 0);
        assert.equal(outcomeReads(fixture, second), 0);

        const queueQueries = () => fixture.boardQueries.slice(start).filter(q => q.projection ||
          (q.windows.length === 1 && q.windows[0].column === column && !q.windows[0].group));
        assert.equal(queueQueries().length, 1);
        const [q] = queueQueries();
        assert.equal(q.projection, 'review_ids');
        assert.deepEqual(q.windows, []);
        assert.equal(q.view, phone ? 'phone-column' : 'desktop');
        assert.equal(q.text, queryText);
        assert.deepEqual(q.agent, [{ value: 'fixture-agent', exact: true }]);
        if (phone) {
          assert.equal(q.column, column);
          assert.equal(q.group_by, 'project');
          assert.equal(q.project_pick, project);
        }

        // This would sort ahead of the current ticket if the active queue were
        // rebuilt from refreshed board rows. Let the board see it before Skip.
        const arrival = review('kon-review-new', 'Queue fixture first by date', { finished_at: newer });
        fixture.records.set(`primary/${arrival.id}`, arrival);
        await emit(page, 'ticket_updated', arrival);
        await expect(row(arrival.id)).toBeVisible();
        // An edit on disk can precede the event. Skip must read the new outcome before showing it.
        const revised = { ...second, final_summary: 'Updated before Skip.', review_revision: 'after-edit' };
        fixture.records.set(`primary/${second.id}`, revised);
        const read = fixture.holdRead(outcomePath(second.id));
        try {
          await button(queue, 'Skip').click();
          await expect.poll(() => outcomeReads(fixture, second)).toBe(1);
          await expect(outcome(queue, first)).toBeHidden();
          await expect(outcome(queue, second)).toBeHidden();
          await expect(outcome(queue, revised)).toBeHidden();
          await expect(markDone(queue)).toBeHidden();
        } finally { read.release(); }
        await expect(outcome(queue, revised)).toBeVisible();
        assert.equal(exactReads(fixture, arrival), 0);
        assert.equal(outcomeReads(fixture, arrival), 0);
        assert.deepEqual(fixture.mutations, []);
        assert.deepEqual(fixture.reviewCompletions, []);
        assert.equal(fixture.records.get(`primary/${first.id}`).status, column);
        const ack = deferred();
        fixture.behavior.lifecycleAckWait = ack.promise;
        try {
          await markDone(queue).click();
          await expect.poll(() => fixture.mutations.length).toBe(1);
          await expect(markDone(queue)).toBeHidden();
          await expect(outcome(queue, third)).toBeHidden();
          assert.equal(outcomeReads(fixture, third), 0);
        } finally { ack.resolve(); }
        await expect(outcome(queue, third)).toBeVisible();
        await expect(queue.getByRole('status').filter({ hasText: 'Ticket 3 of 103' })).toBeVisible();
        assert.equal(outcomeReads(fixture, second), 1);
        assert.equal(outcomeReads(fixture, third), 1);
        assert.equal(exactReads(fixture, second), 0);
        assert.equal(exactReads(fixture, third), 0);
        assert.deepEqual(fixture.reviewCompletions, [completion(revised)]);
        assert.deepEqual(fixture.mutations.map(({ path, ticket }) => [path, ticket.status]), [[completionPath(second.id), 'done']]);
        assert.equal(fixture.records.get(`${source}/${first.id}`).status, column);
        assert.equal(fixture.requests.some(req => req === `GET ${detailPath(source, first.id)}`), false);
        assert.equal(queueQueries().length, 1, 'Skip and completion must not rebuild the queue membership');
        await page.keyboard.press('Escape');
        await expect(queue).toBeHidden();
        await expect(launch).toBeFocused();
      }, { ...options(records), ...(phone && { height: 568, hasTouch: true }) });
    });
  }

  test('review queue follows displayed phone project and row order, not global date order', async t => {
    const first = review('kon-review-first', 'Queue fixture first', { finished_at: newer });
    const second = review('kon-review-second', 'Queue fixture second');
    const third = review('kon-review-third', 'Queue fixture third', { path: '/fixtures/zeta-project', finished_at: '2026-10-04T10:00:00Z' });
    const fourth = review('kon-review-fourth', 'Queue fixture fourth', { path: third.path, finished_at: '2026-10-03T10:00:00Z' });
    const ordered = [first, second, third, fourth];
    await withPage(t, 320, 'light', async page => {
      await button(page, 'By project').tap();
      await page.getByRole('searchbox', { name: 'Search this list', exact: true }).fill(searchText);
      await page.getByRole('button', { name: 'zeta-project 2', exact: true }).tap();
      await expect.poll(() => page.locator('[data-mobile-ticket-key]:visible').evaluateAll(rows =>
        rows.map(row => row.dataset.mobileTicketKey))).toEqual(ordered.map(t => t.id));
      const queue = await open(page);
      for (const item of ordered) {
        await expect(outcome(queue, item)).toBeVisible();
        await button(queue, 'Skip').click();
      }
      await expect(queue.getByText('End of the review queue.')).toBeVisible();
    }, { ...options([fourth, second, third, first]), hash: columnRoute, height: 568, hasTouch: true });
  });

  test('review queue does not substitute a stage summary or offer completion without a revision', async t => {
    const missing = review('kon-review-missing', 'A missing outcome', { final_summary: undefined, review_revision: undefined,
      summary: 'Stage summary is not the final outcome.' });
    const noRevision = review('kon-review-readonly', 'B outcome without a revision', { review_revision: undefined });
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const queue = await open(page);
      await expect(queue.getByText(missing.title, { exact: true })).toBeVisible();
      await expect(button(queue, 'Skip')).toBeEnabled();
      await expect(button(queue, 'Open ticket')).toBeEnabled();
      await expect(queue.getByText('This ticket has no Final Outcome.', { exact: true })).toBeVisible();
      await expect(queue.getByText(missing.summary, { exact: true })).toBeHidden();
      await expect(markDone(queue)).toBeHidden();
      assert.equal(exactReads(fixture, missing), 0);
      assert.equal(outcomeReads(fixture, missing), 0);
      await button(queue, 'Skip').click();
      await expect(outcome(queue, noRevision)).toBeVisible();
      await expect(markDone(queue)).toBeHidden();
      assert.equal(exactReads(fixture, noRevision), 0);
      assert.equal(outcomeReads(fixture, noRevision), 1);
      await button(queue, 'Open ticket').click();
      await expect(page).toHaveURL(url => url.hash === `#/t/${noRevision.id}`);
      await expect(queue).toBeHidden();
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket?.body)).toBe(noRevision.body);
      assert.equal(exactReads(fixture, noRevision), 1);
      assert.deepEqual(fixture.reviewCompletions, []);
      assert.deepEqual(fixture.mutations, []);
    }, options([missing, noRevision]));
  });

  test('review queue requires an explicit outcome refresh after a stale completion refusal', async t => {
    const stale = review('kon-review-stale', 'A changed outcome');
    const fresh = { ...stale, final_summary: 'New outcome: follow-up checks passed.', review_revision: 'reviewed-after-edit' };
    const next = review('kon-review-next', 'B next outcome');
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const queue = await open(page);
      await expect(outcome(queue, stale)).toBeVisible();
      fixture.records.set(`primary/${stale.id}`, fresh);
      const [refusal] = await Promise.all([
        page.waitForResponse(r => new URL(r.url()).pathname === completionPath(stale.id)), markDone(queue).click(),
      ]);
      assert.equal(refusal.status(), 409);
      await expect(refreshOutcome(queue)).toBeEnabled();
      await expect(markDone(queue)).toBeHidden();
      await expect(outcome(queue, fresh)).toBeHidden();
      await expect(outcome(queue, next)).toBeHidden();
      assert.equal(exactReads(fixture, stale), 0);
      assert.equal(outcomeReads(fixture, stale), 0, '409 is not a request to silently re-read or replay');
      assert.deepEqual(fixture.reviewCompletions, [completion(stale)]);
      assert.deepEqual(fixture.mutations, []);
      await refreshOutcome(queue).click();
      await expect(outcome(queue, fresh)).toBeVisible();
      await expect(markDone(queue)).toBeEnabled();
      assert.equal(outcomeReads(fixture, stale), 1);
      assert.deepEqual(fixture.reviewCompletions, [completion(stale)], 'Refresh alone must never complete the ticket');
      await markDone(queue).click();
      await expect(outcome(queue, next)).toBeVisible();
      assert.deepEqual(fixture.reviewCompletions, [completion(stale), completion(fresh)]);
      assert.deepEqual(fixture.mutations.map(({ path, body }) => ({ path, body })), [completion(fresh)]);
    }, options([stale, next]));
  });

  test('review queue reconciles lost responses by exact read, advances only on Done, and never replays', async t => {
    const unresolved = review('kon-review-unsent', 'A write not committed');
    const changed = review('kon-review-changed', 'B moved by someone else');
    const committed = review('kon-review-committed', 'C committed without acknowledgement');
    const next = review('kon-review-next', 'D next outcome');
    await withPage(t, 1280, 'light', async (page, fixture) => {
      fixture.behavior.reviewTransportFailures.set(completionPath(unresolved.id), 'before-write');
      fixture.behavior.reviewTransportFailures.set(completionPath(changed.id), 'before-write');
      fixture.behavior.reviewTransportFailures.set(completionPath(committed.id), 'after-write');
      const queue = await open(page);
      await expect(outcome(queue, unresolved)).toBeVisible();
      await markDone(queue).click();
      await expect(refreshOutcome(queue)).toBeEnabled();
      await expect(markDone(queue)).toBeHidden();
      await expect(outcome(queue, changed)).toBeHidden();
      assert.equal(exactReads(fixture, unresolved), 1, 'The failed POST must reconcile with an exact primary GET');
      assert.deepEqual(fixture.reviewCompletions, [completion(unresolved)]);
      assert.deepEqual(fixture.mutations, []);
      await refreshOutcome(queue).click();
      await expect(outcome(queue, unresolved)).toBeVisible();
      await expect(markDone(queue)).toBeEnabled();
      assert.equal(exactReads(fixture, unresolved), 1);
      assert.equal(outcomeReads(fixture, unresolved), 1);
      assert.deepEqual(fixture.reviewCompletions, [completion(unresolved)], 'Refreshing must not retry the lost POST');
      await button(queue, 'Skip').click();
      await expect(outcome(queue, changed)).toBeVisible();

      async function loseAndReconcile(item, check) {
        const ack = deferred();
        fixture.behavior.lifecycleAckWait = ack.promise;
        let read;
        try {
          await markDone(queue).click();
          await expect.poll(() => fixture.reviewCompletions.at(-1)?.path).toBe(completionPath(item.id));
          assert.equal(exactReads(fixture, item), 0);
          read = fixture.holdDetail('primary', item.id);
          ack.resolve();
          await expect.poll(() => exactReads(fixture, item)).toBe(1);
          await check(read);
        } finally {
          ack.resolve();
          fixture.behavior.lifecycleAckWait = null;
          read?.release();
        }
      }
      await loseAndReconcile(changed, async changedRead => {
        const paused = { ...changed, status: 'paused', review_revision: undefined };
        fixture.records.set(`primary/${changed.id}`, paused);
        changedRead.release({ value: paused });
        await expect(refreshOutcome(queue)).toBeEnabled();
        await expect(markDone(queue)).toBeHidden();
        await expect(outcome(queue, committed)).toBeHidden();
      });
      await button(queue, 'Skip').click();
      await expect(outcome(queue, committed)).toBeVisible();

      await loseAndReconcile(committed, async () => {
        await expect(outcome(queue, next)).toBeHidden();
        assert.equal(fixture.records.get(`primary/${committed.id}`).status, 'done');
      });
      await expect(outcome(queue, next)).toBeVisible();
      assert.deepEqual(fixture.reviewCompletions, [completion(unresolved), completion(changed), completion(committed)]);
      assert.deepEqual(fixture.mutations.map(({ path }) => path), [completionPath(committed.id)]);
    }, options([unresolved, changed, committed, next]));
  });

  test('review queue reopened during Mark done offers Refresh outcome if verification later fails', async t => {
    const item = review('kon-review-reopen', 'An unconfirmed outcome');
    const fresh = { ...item, final_summary: 'Updated final outcome.', review_revision: 'fresh-revision' };
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const ack = deferred();
      fixture.behavior.lifecycleAckWait = ack.promise;
      fixture.behavior.reviewTransportFailures.set(completionPath(item.id), 'before-write');
      const queue = await open(page);
      let verification;
      try {
        await markDone(queue).click();
        await expect.poll(() => fixture.reviewCompletions.length).toBe(1);
        await button(queue, 'Close').click();
        await expect(queue).toBeHidden();

        await open(page);
        await expect(outcome(queue, item)).toBeVisible();
        await expect(markDone(queue)).toBeHidden();
        await expect(refreshOutcome(queue)).toBeHidden();
        assert.equal(exactReads(fixture, item), 0);

        verification = fixture.holdDetail('primary', item.id);
        ack.resolve();
        await expect.poll(() => exactReads(fixture, item)).toBe(1);
        verification.release({ failure: 'http' });
        await expect(refreshOutcome(queue)).toBeEnabled();
        await expect(markDone(queue)).toBeHidden();
        await expect(queue.getByRole('alert')).toContainText('unconfirmed');

        fixture.records.set(`primary/${item.id}`, fresh);
        await refreshOutcome(queue).click();
        await expect(outcome(queue, fresh)).toBeVisible();
        await expect(markDone(queue)).toBeEnabled();
        await expect(refreshOutcome(queue)).toBeHidden();
        assert.equal(exactReads(fixture, item), 2, 'Refresh must verify the request');
        assert.equal(outcomeReads(fixture, item), 1, 'Refresh must reload the outcome');
        assert.deepEqual(fixture.reviewCompletions, [completion(item)], 'Refresh must not replay Mark done');
        assert.deepEqual(fixture.mutations, []);
      } finally {
        ack.resolve();
        verification?.release();
      }
    }, options([item]));
  });

  for (const [platform, width] of layouts) {
    test(`review queue refreshes ${platform} plugin launchers and keeps keyboard focus in one managed dialog`, async t => {
      const phone = platform === 'phone';
      const secondView = { ...view, plugin: 'another-plugin', label: 'Inspect final reports' };
      const item = review('kon-review-plugin', 'Review fixture for plugins');
      await withPage(t, width, 'dark', async (page, fixture) => {
        const header = reviewHeader(page, phone);
        const launch = button(page, chooserName);
        const publishViews = views => {
          fixture.config.web_views = views;
          fixture.config.revision++;
          return emit(page, 'config_reloaded');
        };
        await expect(button(page, view.label)).toHaveCount(0);
        await publishViews([view, secondView]);
        await expect(launch).toHaveCount(1);
        await expect(button(header, chooserName)).toBeVisible();
        await launch.focus();
        await page.keyboard.press('Enter');
        const chooser = dialogFor(page, chooserName);
        await expect(chooser).toBeVisible();
        await expect(chooser).toHaveAttribute('aria-modal', 'true');
        const chooserNode = await chooser.elementHandle();
        const focusIn = dialog => dialog.evaluate(el => el.contains(document.activeElement));
        await expect.poll(() => focusIn(chooser)).toBe(true);
        for (const key of ['Shift+Tab', 'Tab', 'Tab', 'Tab', 'Tab', 'Tab']) {
          await page.keyboard.press(key);
          assert.equal(await focusIn(chooser), true, `${key} must keep focus in the dialog`);
        }
        await expect(viewChoice(chooser, view.label)).toBeVisible();
        await viewChoice(chooser, secondView.label).press('Enter');
        const queue = dialogFor(page, secondView.label);
        await expect(outcome(queue, item)).toBeVisible();
        assert.equal(await queue.evaluate((el, chooserEl) => el === chooserEl, chooserNode), true);
        await expect(chooser).toBeHidden();
        await expect.poll(() => focusIn(queue)).toBe(true);
        await page.keyboard.press('Escape');
        await expect(queue).toBeHidden();
        await expect(launch).toBeFocused();

        await page.keyboard.press('Enter');
        await viewChoice(chooser, secondView.label).press('Enter');
        await expect(outcome(queue, item)).toBeVisible();
        await publishViews([view]);
        await expect(queue).toBeHidden();
        await expect(launch).toHaveCount(0);
        await expect(button(header, view.label)).toBeVisible();
        await publishViews([]);
        await expect(button(page, view.label)).toHaveCount(0);
        assert.deepEqual(fixture.reviewCompletions, []);
        assert.deepEqual(fixture.mutations, []);
      }, { ...options([item], []), ...(phone && { hash: columnRoute, height: 568, hasTouch: true }) });
    });
  }
}
