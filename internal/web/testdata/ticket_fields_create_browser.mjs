import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { templatePreview, ticket } from './browser_fixture.mjs';
import { chooseNewTemplate, setNewProject } from './browser_scenes.mjs';
import { installTicketFields } from './ticket_fields_fixture.mjs';

export function registerTicketFieldsCreateTests(test, withPage) {
  for (const width of [390, 1440]) {
    test(`ticket fields: create validates scalars and recovers a changed schema at ${width}px`, async t => {
      const writes = [];
      await withPage(t, width, 'dark', async page => {
        const form = page.locator('#new-view .nt-dialog');
        const fields = form.locator('#new-ticket-fields');
        const save = form.getByRole('button', { name: 'Save draft', exact: true });
        await form.locator('#new-title').fill('Review new definitions');
        await setNewProject(form, '/fixtures/example');
        await expect(save).toBeEnabled();
        await fields.getByRole('button', { name: 'Add Count' }).click();
        const count = fields.getByLabel('Count', { exact: true });
        await count.fill('2.5');
        await expect(save).toBeDisabled();
        await count.fill('0');
        await fields.getByRole('button', { name: 'Add Flag' }).click();
        await expect(save).toBeDisabled();
        await fields.getByRole('radio', { name: 'false' }).check();
        await fields.getByRole('button', { name: 'Add Text' }).click();
        await fields.getByRole('button', { name: 'Add Priority' }).click();
        await fields.getByRole('radio', { name: 'high' }).check();
        await fields.getByRole('button', { name: 'Remove Priority' }).click();
        await save.click();
        const review = fields.getByRole('button', { name: 'Use current definitions' });
        await expect(review).toBeVisible();
        await expect(save).toBeDisabled();
        await review.click();
        await expect(count).toHaveValue('0');
        await expect(fields.getByRole('radio', { name: 'false' })).toBeChecked();
        await expect(fields.getByLabel('Text', { exact: true })).toHaveValue('');
        await save.click();
        await expect(form).toBeHidden();
        assert.deepEqual(writes.map(({ fields, schema_revision }) => ({ fields, schema_revision })),
          ['schema:1', 'schema:2'].map(schema_revision => ({ schema_revision,
            fields: { 'triage/count': 0, 'triage/flag': false, 'triage/text': '' } })));
      }, {
        hash: '#/new', beforeNavigation: async (page, fixture) => {
          await installTicketFields(page);
          await page.route('**/api/tickets/with-fields', route => {
            writes.push(route.request().postDataJSON());
            if (writes.length === 1) {
              fixture.config.ticket_field_revision = 'schema:2';
              fixture.expectedHTTPFailures.push(route.request().url());
              return route.fulfill({ status: 409, json: { error: 'Ticket field schema changed.' } });
            }
            return route.fulfill({ status: 201, json: { id: 'kon-created' } });
          });
        },
      });
    });

    test(`ticket fields: queued template confirms only the latest field preview at ${width}px`, async t => {
      const template = { id: 'check', name: 'Check the release', pipeline: 'standard', title: 'Release check', body: 'Review.' };
      const previews = [], writes = [];
      await withPage(t, width, 'light', async page => {
        const form = page.locator('#new-view .nt-dialog');
        await form.getByRole('button', { name: 'Add Priority', exact: true }).click();
        const priority = form.getByRole('radiogroup', { name: 'Priority' });
        await priority.getByRole('radio', { name: /low/ }).check();
        await setNewProject(form, '/fixtures/example');
        await chooseNewTemplate(form, template.name);
        await form.getByRole('radio', { name: 'Queue', exact: true }).click();
        const submit = form.getByRole('button', { name: 'Queue ticket' });
        await expect(submit).toBeEnabled();
        await expect(form.locator('.nt-preview')).toContainText('"low"');
        const previous = previews.at(-1);
        await priority.getByRole('radio', { name: 'urgent' }).check();
        await expect(form.locator('.nt-preview')).toContainText('"urgent"');
        await submit.click();
        await expect(form).toBeHidden();
        const latest = previews.at(-1);
        assert.notEqual(latest.preview_token, previous.preview_token);
        assert.deepEqual(writes, [{ template: template.id, path: '/fixtures/example', status: 'todo', fields: { 'triage/priority': 'urgent' },
          schema_revision: 'schema:1', preview_token: latest.preview_token }]);
      }, {
        hash: '#/new', config: { templates: [template] }, beforeNavigation: async (page, fixture) => {
          await installTicketFields(page);
          await page.route('**/api/templates/preview/with-fields', route => {
            const body = route.request().postDataJSON();
            const preview = { ...templatePreview(fixture.config, body), fields: body.fields, schema_revision: body.schema_revision };
            previews.push(preview);
            return route.fulfill({ json: preview });
          });
          await page.route('**/api/templates/create/with-fields', route => {
            writes.push(route.request().postDataJSON());
            const created = ticket('kon-created', template.title, { status: 'todo', template: template.id });
            fixture.records.set('primary/' + created.id, created);
            return route.fulfill({ status: 201, json: created });
          });
        },
      });
    });
  }
}
