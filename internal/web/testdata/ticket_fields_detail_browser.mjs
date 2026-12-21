import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { installTicketFields } from './ticket_fields_fixture.mjs';

const id = 'kon-draft';
const hash = '#/t/' + id;
const priority = 'triage/priority';
const count = 'triage/count';
const section = page => page.getByRole('region', { name: 'Ticket fields', exact: true });
const button = (fields, name) => fields.getByRole('button', { name, exact: true });
const emitChange = (page, fixture) => page.evaluate(ticket => {
  window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_updated', ticket);
}, fixture.records.get(`primary/${id}`));

export function registerTicketFieldsDetailTests(test, withPage) {
  test('ticket fields: Assistant Back refreshes the retained phone detail after a clear', async t => {
    let states;
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const fields = section(page);
      await expect(fields.getByText('urgent', { exact: true })).toBeVisible();
      await page.locator('.mobile-detail').getByRole('button', { name: /^(Ticket menu|Actions)$/ }).click();
      await button(page.getByRole('dialog', { name: 'Ticket actions' }), 'Assistant').click();
      await page.waitForURL('**/#/assistant?ticket=kon-draft');
      Object.assign(states.get(id), { field_revision: 'fields:2', fields: null });
      await emitChange(page, fixture);
      await page.goBack();
      await expect(fields.getByText('Not set', { exact: true })).toHaveCount(4);
    }, { hash, beforeNavigation: async page => {
      states = await installTicketFields(page);
      states.set(id, { schema_revision: 'schema:1', field_revision: 'fields:1', fields: { [priority]: 'urgent' } });
    } });
  });

  test('ticket fields: a revisionless conflict is diagnosed read-only', async t => {
    await withPage(t, 1440, 'dark', async page => {
      const fields = section(page);
      await expect(fields.getByRole('alert').filter({ hasText: 'Stored fields conflict' })).toBeVisible();
      await expect(button(fields, 'Edit fields')).toBeHidden();
      await expect(fields.getByText('Not set', { exact: true })).toHaveCount(0);
    }, { hash, beforeNavigation: async page => {
      const states = await installTicketFields(page);
      states.set(id, { schema_revision: 'schema:1', field_revision: '', fields: null, conflict: true });
    } });
  });

  for (const width of [390, 1440]) {
    test(`ticket fields: validate, save explicit scalars and clear at ${width}px`, async t => {
      let states;
      await withPage(t, width, 'dark', async (page, fixture) => {
        const fields = section(page);
        await button(fields, 'Edit fields').click();
        for (const name of ['Priority', 'Flag', 'Count', 'Text']) await button(fields, `Set ${name}`).click();
        await fields.getByLabel('Priority', { exact: true }).selectOption('urgent');
        const input = fields.getByLabel('Count', { exact: true });
        await input.fill('1.5');
        await button(fields, 'Save fields').click();
        await expect(fields.getByText(/Count:.*whole number/)).toBeVisible();
        assert.deepEqual(states.get(id).fields, {});
        await input.fill('0');
        await button(fields, 'Save fields').click();
        await expect(button(fields, 'Edit fields')).toBeVisible();
        const state = states.get(id);
        assert.deepEqual(state.fields, { [priority]: 'urgent', 'triage/flag': false, [count]: 0, 'triage/text': '' });
        for (const text of ['urgent', 'false', '0', '(empty string)']) await expect(fields.getByText(text, { exact: true })).toBeVisible();
        await button(fields, 'Edit fields').click();
        for (const name of ['Flag', 'Count', 'Text']) await button(fields, `Clear ${name}`).click();
        await button(fields, 'Save fields').click();
        await expect(button(fields, 'Edit fields')).toBeVisible();
        assert.deepEqual(state.fields, { [priority]: 'urgent' });
        state.fields = null; // Empty Go map after another browser clears the last value.
        state.field_revision = 'fields:external';
        await emitChange(page, fixture);
        await expect(fields.getByText('Not set', { exact: true })).toHaveCount(4);
        await expect(fields.getByText('urgent', { exact: true })).toHaveCount(0);
      }, { hash, beforeNavigation: async page => { states = await installTicketFields(page); } });
    });

    test(`ticket fields: recover a stale patch and preserve unrelated edits at ${width}px`, async t => {
      let states;
      await withPage(t, width, 'dark', async (page, fixture) => {
        const fields = section(page);
        await button(fields, 'Edit fields').click();
        const select = fields.getByLabel('Priority', { exact: true });
        await select.selectOption('high');
        const state = states.get(id);
        state.fields = { [priority]: 'urgent', [count]: 0 };
        state.field_revision = 'fields:external';
        await button(fields, 'Save fields').click();
        await expect(fields.getByText('Current: "urgent"')).toBeVisible();
        await expect(fields.getByText('My draft: "high"')).toBeVisible();
        await expect(button(fields, 'Save fields')).toBeDisabled();
        await button(fields, 'Keep my changes').click();
        await expect(select).toHaveValue('high');
        state.fields = { [count]: -2 };
        state.field_revision = 'fields:external:next';
        await emitChange(page, fixture);
        await expect(fields.getByText('Current: Not set')).toBeVisible();
        await expect(select).toHaveValue('high');
        await button(fields, 'Keep my changes').click();
        await button(fields, 'Save fields').click();
        await expect(button(fields, 'Edit fields')).toBeVisible();
        assert.deepEqual(state.fields, { [priority]: 'high', [count]: -2 });
        await button(fields, 'Edit fields').click();
        await button(fields, 'Clear Priority').click();
        delete fixture.config.ticket_fields;
        delete fixture.config.ticket_field_revision;
        await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('config_reloaded', {}));
        await expect(fields.getByText('My draft: Clear')).toBeVisible();
        await expect(button(fields, 'Keep my changes')).toBeDisabled();
        await button(fields, 'Discard changes').click();
        await expect(fields).toHaveCount(0);
        assert.equal(state.fields[priority], 'high');
      }, { hash, beforeNavigation: async page => {
        states = await installTicketFields(page);
        states.set(id, { schema_revision: 'schema:1', field_revision: 'fields:1', fields: { [priority]: 'low' } });
      } });
    });
  }
}
