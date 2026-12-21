import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ticket } from './browser_fixture.mjs';
import { installTicketFields } from './ticket_fields_fixture.mjs';

const priority = 'triage/priority';
const count = 'triage/count';
const revision = 'schema:1';
const fields = [priority, count, 'triage/flag', 'triage/text'];
const makeRow = (id, title, n) => ticket(id, title, {
  status: 'in_progress', execution_active: true, started_at: `2026-12-09T12:0${n}:00Z`,
  fields: { [priority]: 'urgent', [count]: n, 'triage/flag': false, 'triage/text': '' },
  field_revision: 'fields:1', schema_revision: revision,
});

const search = '?' + new URLSearchParams({ ticketFields: JSON.stringify({ filters: [{ key: priority, values: ['urgent'] }], sort: '+' + count }) });

async function installEmptyBoard(page, fixture) {
  await installTicketFields(page);
  await page.route(/\/api\/(bootstrap|board\/query)$/, route => {
    const body = route.request().postDataJSON();
    const query = body.board || body;
    fixture.boardQueries.push(query);
    if (query.field_filters && !fixture.config.ticket_fields[priority]) {
      fixture.expectedHTTPFailures.push(route.request().url());
      return route.fulfill({ status: 400, json: { error: 'Unavailable filter' } });
    }
    const windows = query.windows.map(({ column }) => ({ column, tickets: [], total: 0 }));
    const board = { windows, total: 0, statuses: [], sources: [], source_counts: {}, columns: {}, status_counts: {}, facets: {}, agent_running: {} };
    return route.fulfill({ json: body.board ? { config_revision: body.config_revision, board } : board });
  });
}

export function registerTicketFieldsBoardTests(test, withPage) {
  test('ticket fields: phone can clear obsolete filters while the resumed list is hidden', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const filters = page.getByRole('button', { name: 'Filters', exact: true });
      await expect(filters).toBeVisible();
      assert.equal(fixture.boardQueries.at(-1).field_filters[0].key, priority);
      delete fixture.config.ticket_fields[priority];
      fixture.config.ticket_field_revision = 'schema:2';
      await page.evaluate(() => {
        Object.defineProperty(document, 'hidden', { value: true, configurable: true });
        document.dispatchEvent(new Event('visibilitychange'));
        window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('config_reloaded', {});
      });
      await expect(filters).toBeHidden();
      await page.evaluate(() => {
        delete document.hidden;
        document.dispatchEvent(new Event('visibilitychange'));
      });
      await expect(page.getByText(/Remove the unavailable filter/)).toBeVisible();
      await expect(filters).toBeHidden();
      await page.getByRole('button', { name: 'Clear ticket field filters and sort' }).click();
      await expect(filters).toBeVisible();
      assert.equal(new URL(page.url()).searchParams.has('ticketFields'), false);
      assert.equal(fixture.boardQueries.at(-1).field_filters, undefined);
      assert.equal(fixture.boardQueries.at(-1).field_sort, undefined);
    }, { search, beforeNavigation: installEmptyBoard });
  });

  for (const width of [1440, 390]) test(`ticket fields: Today replaces typed filters and sort at ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      const today = page.getByRole('region', { name: 'Today', exact: true });
      assert.ok(new URL(page.url()).searchParams.has('ticketFields'));
      await today.locator('[data-kind="waiting"]').getByRole('button', { name: /Show (on Board|in Tickets)/ }).click();
      await expect.poll(() => fixture.boardQueries.at(-1)?.flags).toContain('waiting');
      assert.equal(fixture.boardQueries.at(-1).field_filters, undefined);
      assert.equal(fixture.boardQueries.at(-1).field_sort, undefined);
      assert.equal(new URL(page.url()).searchParams.has('ticketFields'), false);
    }, { search, hash: '#/today', beforeNavigation: installEmptyBoard });
  });

  for (const width of [1440, 390]) test(`ticket fields filter and sort server pages at ${width}px`, async t => {
    const phone = width === 390;
    // The usual progress order puts the newer row first. The server's field
    // sort deliberately reverses that order across a continuation boundary.
    const rows = [makeRow('kon-early', 'Zero first', 0), makeRow('kon-late', 'Two second', 2)];
    const calls = [];
    let cleared = false;
    await withPage(t, width, phone ? 'light' : 'dark', async page => {
      const button = name => page.getByRole('button', { name, exact: true });
      const cards = page.locator(phone ? '[data-mobile-ticket-key]' : '#board-cols .kt-card');
      const titles = page.locator(phone ? '[data-mobile-ticket-key] .mobile-card-title' : '#board-cols .card-title');
      const controls = page.getByRole('group', { name: 'Ticket fields', exact: true });
      const open = async () => button(phone ? 'Filters' : 'Ticket fields').click();
      const close = async () => phone ? page.getByRole('dialog', { name: 'Ticket filters' }).getByRole('button', { name: 'Close', exact: true }).click() : button('Ticket fields').click();
      if (!phone) await button('Filter').click();
      await open();
      const filter = controls.getByLabel('Filter by field');
      await filter.selectOption(count);
      await controls.getByLabel('Count', { exact: true }).fill('2.5');
      await controls.getByRole('button', { name: 'Apply filter' }).click();
      await expect(controls.getByRole('alert')).toContainText('whole number');
      await filter.selectOption(priority);
      await controls.getByLabel('Priority', { exact: true }).selectOption('urgent');
      await controls.getByRole('button', { name: 'Apply filter' }).click();
      await controls.getByLabel('Sort by field').selectOption('+' + count);
      await close();
      await expect(titles).toHaveText(['Zero first']);
      await expect(cards.first()).toContainText('Priority: urgent');
      await expect(cards.first()).toContainText('Count: 0');
      await expect(cards.first()).toContainText('Flag: false');
      await expect(cards.first()).toContainText('Text: ""');
      if (!phone) {
        await button('Views').click();
        await button('Save current filters').click();
        await button('Clear board filters').click();
        await expect(titles).toHaveText(['Two second', 'Zero first']);
        await button('Views').click();
        await page.getByRole('button', { name: /Priority: urgent, Count ↑/ }).click();
        await expect(titles).toHaveText(['Zero first']);
      }
      await page.getByRole('button', { name: phone ? 'Load more' : /Show more In progress tickets/i }).click();
      await expect(titles).toHaveText(['Zero first', 'Two second']);
      const next = calls.find(call => call.windows.some(w => w.continue));
      assert.equal(next.view, phone ? 'phone-home' : 'desktop');
      assert.equal(next.schema_revision, revision);
      assert.deepEqual(next.field_filters, [{ key: priority, equals: 'urgent' }]);
      assert.deepEqual(next.field_sort, { key: count, desc: false });
      assert.deepEqual(next.fields.toSorted(), fields.toSorted());
      assert.equal(next.windows[0].continue, 'sorted-page-2');
      cleared = true;
      if (phone) await button('Clear filters').click();
      else await button('Clear board filters').click();
      await expect(titles).toHaveText(['Two second', 'Zero first']);
      await expect(cards.last()).not.toContainText('Priority: urgent');
      await open();
      for (const [key, label, value] of [['triage/flag', 'Flag', 'false'], [count, 'Count', '0'], ['triage/text', 'Text', '']]) {
        await filter.selectOption(key);
        const input = controls.getByLabel(label, { exact: true });
        if (key === 'triage/flag') await input.selectOption(value);
        else await input.fill(value);
        await controls.getByRole('button', { name: 'Apply filter' }).click();
      }
      const multiline = 'first\nsecond\n';
      await controls.getByLabel('Text', { exact: true }).fill(multiline);
      await controls.getByRole('button', { name: 'Add another matching value' }).click();
      await filter.selectOption(priority);
      await controls.getByLabel('Match', { exact: true }).selectOption('missing');
      await controls.getByRole('button', { name: 'Apply filter' }).click();
      await expect.poll(() => calls.at(-1)?.field_filters).toEqual([
        { key: 'triage/flag', equals: false }, { key: count, equals: 0 }, { key: 'triage/text', in: ['', multiline] }, { key: priority, present: false },
      ]);
    }, {
      onlyRecords: true, records: rows,
      beforeNavigation: async page => {
        await installTicketFields(page);
        await page.route(/\/api\/(bootstrap|board\/query)$/, route => {
          const body = route.request().postDataJSON();
          const query = body.board || body;
          calls.push(query);
          const sorted = query.field_sort?.key === count && query.field_filters?.[0]?.equals === 'urgent';
          const windows = query.windows.map(({ column, continue: cursor }) => {
            if (!['in_progress', ':results', ':progress'].includes(column)) return { column, tickets: [], total: 0 };
            const pageRows = sorted ? [rows[cursor ? 1 : 0]] : [rows[1], rows[0]];
            return { column, total: 2, ...(sorted && !cursor && { continue: 'sorted-page-2' }),
              tickets: pageRows.map(row => cleared ? { ...row, fields: undefined, field_revision: 'fields:2' } : row) };
          });
          const board = { windows, total: 2, schema_revision: revision, statuses: [], sources: [], source_counts: { primary: 2 },
            columns: { in_progress: { total: 2, unfiltered: 2, states: { running: 2 } } },
            status_counts: { in_progress: 2 }, facets: {}, agent_running: {}, running_agents: 2 };
          return route.fulfill({ json: body.board ? { config_revision: body.config_revision, board } : board });
        });
      },
    });
  });
}
