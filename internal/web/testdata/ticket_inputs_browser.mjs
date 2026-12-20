import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { editRevision, ticket } from './browser_fixture.mjs';

const workflow = 'check-pr';
const pr = {
  url: 'https://github.com/example-org/widget/pull/42', repo: 'example-org/widget', number: 42,
  title: '<em>Untrusted PR title</em>', head: 'feature/widget', base: 'main', sha: '1234567890abcdef1234567890abcdef12345678',
  state: 'open', path: '/fixtures/widget', project: 'widget',
};
const changed = { ...pr, base: 'release', sha: 'abcdef1234567890abcdef1234567890abcdef12' };
const config = {
  pipelines: ['standard', workflow],
  pipeline_infos: [
    { name: 'standard', stages: ['plan', 'code'] },
    { name: workflow, stages: ['check'], inputs: [
      { id: 'pull_request', label: 'Pull request', type: 'github_pr', required: true },
      { id: 'focus', label: 'Review focus', type: 'text', required: true },
    ] },
  ],
  templates: [{ id: 'check-pr-review', name: 'Check a PR before review', pipeline: workflow,
    title: 'Review PR #{{ inputs.pull_request.number }}', body: 'Check {{ inputs.pull_request.url }}.' }],
};

function storedPR(info) {
  const { url, sha: head, repo, number, title, head: branch, base } = info;
  return { url, head, repo, number, title, branch, base };
}

function savedTicket(record, info, patch) {
  const saved = { ...record, pipeline: patch.pipeline || record.pipeline, path: info.path,
    branch: info.head, base_branch: info.base, inputs: { ...record.inputs, ...patch.inputs, pull_request: storedPR(info) } };
  return { ...saved, edit_revision: editRevision(saved) };
}

export function registerTicketInputTests(test, withPage) {
  for (const width of [390, 1440]) test(`Ticket inputs: workflow switch waits for PR and text at ${width}px`, async t => {
    const id = 'kon-draft';
    const writes = [];
    await withPage(t, width, 'dark', async (page, fixture) => {
      await page.getByRole('button', { name: /^Run settings\b/ }).filter({ visible: true }).click();
      const selector = page.getByRole('dialog', { name: 'Run settings', exact: true }).getByLabel('Workflow', { exact: true });
      const dialog = page.getByRole('dialog', { name: `Switch ${id} to ${workflow}` });
      const openSwitch = () => selector.selectOption(workflow);
      await openSwitch();
      await expect(dialog).toBeVisible();
      await page.keyboard.press('Escape');
      await expect(dialog).toBeHidden();
      await expect(selector).toBeFocused();
      await expect(selector).toHaveValue('standard');
      assert.deepEqual(writes, []);
      await openSwitch();
      if (width > 768) {
        const palette = page.getByRole('dialog', { name: 'Command palette', exact: true });
        await page.keyboard.press('ControlOrMeta+k');
        await expect(palette).toBeVisible();
        await page.keyboard.press('Escape');
        await expect(palette).toBeHidden();
        await expect(dialog).toBeVisible();
        await page.locator('[data-dialog-layer="workflow-inputs"]').click({ position: { x: 4, y: 4 } });
        await expect(dialog).toBeHidden();
        await expect(selector).toHaveValue('standard');
        assert.deepEqual(writes, []);
        await openSwitch();
      }
      const save = dialog.getByRole('button', { name: `Switch to ${workflow}`, exact: true });
      await dialog.getByRole('textbox', { name: /^Pull request/ }).fill(pr.url);
      await expect(dialog.getByText(pr.title, { exact: true })).toBeVisible();
      await expect(save).toBeDisabled();
      await dialog.getByRole('textbox', { name: /^Review focus/ }).fill('Check the API contract');
      await expect(save).toBeEnabled();
      assert.equal(fixture.records.get(`primary/${id}`).pipeline, 'standard');
      assert.deepEqual(writes, []);
      await save.click();
      const confirm = dialog.getByRole('button', { name: 'Use new values and switch' });
      await expect(confirm).toBeEnabled();
      await expect(dialog.getByText(changed.base, { exact: true }).first()).toBeVisible();
      assert.equal(fixture.records.get(`primary/${id}`).pipeline, 'standard');
      await confirm.click();
      await expect(dialog).toBeHidden();
      await expect(selector).toHaveValue(workflow);
      assert.deepEqual(writes, [pr, changed].map(info => ({ pipeline: workflow, inputs: {
        pull_request: { url: pr.url, head: info.sha, base: info.base, expected_branch: info.head, expected_path: info.path }, focus: 'Check the API contract',
      } })));
      if (width < 768 && !await page.getByRole('dialog', { name: 'Run settings', exact: true }).locator('details').evaluate(el => el.open)) {
        await page.getByRole('dialog', { name: 'Run settings', exact: true }).getByText('Details', { exact: true }).click();
      }
      await expect(page.getByRole('textbox', { name: 'Branch', exact: true }).filter({ visible: true })).toHaveAttribute('readonly', '');
      await expect(page.getByRole('textbox', { name: 'Base branch', exact: true }).filter({ visible: true })).toHaveValue(changed.base);
    }, {
      hash: '#/t/' + id, config,
      beforeNavigation: async (page, fixture) => {
        await page.route('**/api/pr-lookup?*', route => route.fulfill({ json: { status: 'found', pr } }));
        await page.route('**/api/tickets/' + id, async route => {
          if (route.request().method() !== 'PUT') return route.fallback();
          const patch = route.request().postDataJSON();
          writes.push(patch);
          if (writes.length === 1) {
            fixture.expectedHTTPFailures.push(route.request().url());
            return route.fulfill({ status: 409, json: { status: 'changed', pr: changed, error: 'The pull request changed after lookup.' } });
          }
          const key = `primary/${id}`;
          const record = savedTicket(fixture.records.get(key), changed, patch);
          fixture.records.set(key, record);
          return route.fulfill({ json: record });
        });
      },
    });
  });

  test('Ticket inputs: board link, template attribution, missing input and rail edit', async t => {
    const id = 'kon-pr';
    const records = [
      ticket(id, 'Check PR #42', { pipeline: workflow, template: config.templates[0].id,
        path: pr.path, branch: pr.head, base_branch: pr.base, inputs: { pull_request: storedPR(pr) } }),
      ticket('kon-unsafe', 'Unsafe link fixture', { inputs: { pull_request: { ...storedPR(pr), url: 'https://github.com.example.net/example/pull/42' } } }),
    ];
    const writes = [];
    await withPage(t, 1440, 'light', async page => {
      const card = page.locator(`[data-ticket-id="${id}"]`);
      await expect(card.getByRole('link', { name: 'PR #42 → main' })).toHaveAttribute('href', pr.url);
      await expect(page.locator('[data-ticket-id="kon-unsafe"]').getByRole('link')).toHaveCount(0);
      await card.click();
      await expect(page.getByText('Created from template:', { exact: false })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Run…', exact: true })).toBeDisabled();
      await expect(page.getByText('check-pr needs “Review focus”.', { exact: false })).toBeVisible();
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await expect(rail.getByText(pr.title, { exact: true })).toBeVisible();
      await expect(rail.locator('em')).toHaveCount(0);
      await rail.getByRole('button', { name: 'Edit inputs' }).click();
      await expect(rail.getByRole('textbox', { name: /^Pull request/ })).toHaveValue(pr.url);
      await rail.getByRole('textbox', { name: /^Review focus/ }).fill('Check error messages');
      await rail.getByRole('button', { name: 'Save inputs', exact: true }).click();
      await expect(rail.getByText('Check error messages', { exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Run…', exact: true })).toBeEnabled();
      assert.deepEqual(writes, [{ inputs: { focus: 'Check error messages' } }]);
    }, {
      config, records,
      beforeNavigation: async (page, fixture) => {
        await page.route('**/api/pr-lookup?*', async route => {
          fixture.violations.push('Text-only edit looked up the saved pull request');
          await route.fulfill({ json: { status: 'closed', pr } });
        });
        await page.route('**/api/tickets/' + id, route => {
          if (route.request().method() !== 'PUT') return route.fallback();
          const patch = route.request().postDataJSON();
          writes.push(patch);
          const key = `primary/${id}`;
          const record = savedTicket(fixture.records.get(key), pr, patch);
          fixture.records.set(key, record);
          return route.fulfill({ json: record });
        });
      },
    });
  });

  test('Ticket inputs: Human review edits a PR without resending text', async t => {
    const id = 'kon-pr-review';
    const other = { ...pr, number: 44, url: pr.url.replace('/42', '/44'), title: 'Follow-up pull request', sha: changed.sha };
    const writes = [];
    await withPage(t, 1440, 'dark', async page => {
      await page.getByRole('button', { name: 'Run settings', exact: true }).filter({ visible: true }).click();
      await page.keyboard.press('Escape');
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await rail.getByRole('button', { name: 'Edit inputs' }).click();
      const field = rail.getByRole('textbox', { name: /^Pull request/ });
      await field.fill(pr.url.replace('/42', '/43'));
      await expect(rail.getByText('PR #43 is closed.', { exact: false })).toBeVisible();
      await expect(rail.getByRole('button', { name: 'Save inputs', exact: true })).toBeDisabled();
      await field.fill(other.url);
      await expect(rail.getByText(other.title, { exact: true })).toBeVisible();
      await rail.getByRole('button', { name: 'Save inputs', exact: true }).click();
      await expect(rail.getByRole('link', { name: /widget #44/ })).toHaveAttribute('href', other.url);
      await expect(page.getByRole('heading', { name: 'Check PR #44', exact: true }).filter({ visible: true }).first()).toBeVisible();
      assert.deepEqual(writes, [{ inputs: { pull_request: { url: other.url, head: other.sha, base: other.base,
        expected_branch: other.head, expected_path: other.path } } }]);
    }, {
      hash: '#/t/' + id, config, records: [ticket(id, 'Check PR #42', { status: 'human_review', pipeline: workflow,
        path: pr.path, branch: pr.head, base_branch: pr.base, inputs: { pull_request: storedPR(pr), focus: 'Check the API contract' } })],
      beforeNavigation: async (page, fixture) => {
        await page.route('**/api/pr-lookup?*', route => {
          const url = new URL(route.request().url()).searchParams.get('url');
          if (url === other.url) return route.fulfill({ json: { status: 'found', pr: other } });
          if (url === pr.url) return route.fulfill({ json: { status: 'found', pr } });
          return route.fulfill({ json: { status: 'closed', pr: { ...pr, number: 43, url, state: 'closed' } } });
        });
        await page.route('**/api/tickets/' + id, route => {
          if (route.request().method() !== 'PUT') return route.fallback();
          const patch = route.request().postDataJSON();
          writes.push(patch);
          const key = `primary/${id}`;
          const record = savedTicket(fixture.records.get(key), other, patch);
          record.title = 'Check PR #44';
          record.description = '# Check PR #44\n\nCheck ' + other.url + '.\n';
          record.body = record.description + record.description_tail;
          fixture.records.set(key, record);
          return route.fulfill({ json: record });
        });
      },
    });
  });

  test('Ticket inputs: palette opens a template without creating a ticket', async t => {
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await page.getByRole('button', { name: 'Open command palette' }).filter({ visible: true }).click();
      const palette = page.getByRole('dialog', { name: 'Command palette' });
      const query = palette.getByRole('combobox');
      await query.fill('check-pr template');
      await expect(palette.getByText('New from template', { exact: true })).toBeVisible();
      await expect(palette.getByRole('option', { name: /New ticket: Check a PR before review/ })).toBeVisible();
      await query.press('Enter');
      await expect(palette).toBeHidden();
      await expect(page.locator('#new-view').getByRole('textbox', { name: /^Pull request/ })).toBeVisible();
      assert.deepEqual(fixture.mutations, []);
    }, { config });
  });
}
