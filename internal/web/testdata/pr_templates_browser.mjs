import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { deferred } from './browser_fixture.mjs';

const template = {
  id: 'inspect-pr', name: 'Inspect a pull request', pipeline: 'inspect-pr',
  description: 'Review a pull request.', title: 'Inspect PR #{{ inputs.pull_request.number }}',
  body: 'Review {{ inputs.pull_request.url }}. Do not push.',
};
const pr = {
  url: 'https://github.com/example-org/widget-api/pull/42', repo: 'example-org/widget-api',
  number: 42, title: 'PR author text that must stay out of the ticket body', head: 'feature/widget',
  base: 'main', sha: '1234567890abcdef1234567890abcdef12345678', state: 'open',
  path: '/fixtures/widget-api', project: 'widget-api',
};
const changedPR = { ...pr, sha: 'abcdef1234567890abcdef1234567890abcdef12', base: 'release' };
const config = {
  templates: [template], pipelines: ['standard', 'inspect-pr'],
  projects: [{ name: pr.project, path: pr.path, github_repo: pr.repo }],
  pipeline_infos: [
    { name: 'standard', stages: ['plan', 'code'] },
    { name: 'inspect-pr', stages: ['inspect'], pushes: true, inputs: [
      { id: 'pull_request', label: 'Pull request', type: 'github_pr', required: true },
    ] },
  ],
};

export function registerPRTemplateTests(test, withPage) {
  for (const width of [390, 1440]) {
    test(`PR templates: deep link reviews changes before creating at ${width}px`, async t => {
      const lookup = deferred();
      let lookedUp = false;
      const creates = [];
      await withPage(t, width, width < 768 ? 'light' : 'dark', async page => {
        const submit = page.getByRole('button', { name: /save draft|create ticket/i }).filter({ visible: true });
        try {
          await expect(page.getByText('Opened from a link', { exact: false }).filter({ visible: true }).first()).toBeVisible();
          await expect.poll(() => lookedUp).toBe(true);
          await expect(submit).toBeDisabled();
          assert.equal(creates.length, 0);
        } finally {
          lookup.resolve();
        }
        await expect(page.getByText(pr.title, { exact: true }).filter({ visible: true })).toBeVisible();
        await expect(page.getByText('Inspect PR #42', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        assert.equal(creates.length, 0);
        await submit.click();
        const confirm = page.getByRole('button', { name: 'Use new values and create', exact: true }).filter({ visible: true });
        await expect(confirm).toBeEnabled();
        await expect(page.getByText('The pull request changed after the lookup.', { exact: false })).toBeVisible();
        await expect(page.getByRole('region', { name: 'Kontora will create' })).toContainText('release');
        assert.equal(creates.length, 1);
        assert.equal(creates[0].inputs.pull_request.head, pr.sha);
        if (width < 768) {
          await expect(page.getByRole('button', { name: 'Keep previous PR values', exact: true })).toBeVisible();
          await page.getByRole('button', { name: 'Cancel', exact: true }).click();
          await expect(page.locator('#new-view')).toBeHidden();
          await page.evaluate(() => { location.hash = '#/new'; });
          await expect(confirm).toBeEnabled();
        }
        await confirm.click();
        await expect.poll(() => creates.length).toBe(2);
        assert.equal(creates[1].inputs.pull_request.head, changedPR.sha);
        assert.equal(creates[1].inputs.pull_request.base, changedPR.base);
        assert.equal(creates[1].status, 'open');
        assert.doesNotMatch(creates[1].body || '', new RegExp(pr.title));
        await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
        await expect(page.getByText('Created kon-created-0 as Draft (Open)')).toBeVisible();
      }, {
        config, search: '?' + new URLSearchParams({ template: template.id, pr: pr.url }),
        beforeNavigation: async (page, fixture) => {
          await page.route('**/api/pr-lookup?*', async route => {
            assert.equal(new URL(route.request().url()).searchParams.get('url'), pr.url);
            lookedUp = true;
            await lookup.promise;
            await route.fulfill({ json: { status: 'found', pr } });
          });
          await page.route('**/api/tickets', async route => {
            if (route.request().method() !== 'POST') return route.fallback();
            creates.push(route.request().postDataJSON());
            if (creates.length !== 1) return route.fallback();
            fixture.expectedHTTPFailures.push(route.request().url());
            await route.fulfill({ status: 409, json: { status: 'changed', pr: changedPR, error: 'The pull request changed after lookup.' } });
          });
        },
      });
    });
  }

  test('PR templates: clearing the workflow PR restores the manually entered repository and branches', async t => {
    let lookups = 0;
    await withPage(t, 1440, 'dark', async page => {
      const form = page.locator('#new-view');
      await expect(form.getByRole('button', { name: 'Blank ticket' })).toHaveAttribute('aria-pressed', 'true');
      await form.locator('#new-title').fill('Review from the full form');
      await form.getByRole('button', { name: /^Project / }).click();
      await form.locator('.new-base-branch summary').click();
      const fields = [
        ['#new-path', '/typed/repo', pr.path],
        ['#new-branch', 'typed-branch', pr.head],
        ['#new-base-branch', 'typed-base', pr.base],
      ];
      for (const [selector, value] of fields) await form.locator(selector).fill(value);
      await form.getByRole('button', { name: /^Workflow / }).click();
      await form.getByRole('button', { name: 'inspect-pr · needs PR', exact: true }).click();
      const submit = form.getByRole('button', { name: 'Save draft' });
      await expect(submit).toBeDisabled();
      await expect(form.getByText('Needs a pull request link')).toBeVisible();
      const prURL = form.locator('#new-pr');
      await prURL.fill('https://github.com/example-org/widget-api/issues/42');
      await expect(form.getByText('Not a pull request link.', { exact: false })).toBeVisible();
      assert.equal(lookups, 0);
      await prURL.fill(pr.url);
      await expect(form.getByRole('link', { name: 'GitHub ↗', exact: true })).toHaveAttribute('href', pr.url);
      await expect(submit).toBeEnabled();
      for (const [selector, , value] of fields) {
        await expect(form.locator(selector)).toHaveValue(value);
        await expect(form.locator(selector)).not.toBeEditable();
      }
      await form.getByRole('button', { name: 'Clear pull request link' }).click();
      await expect(prURL).toBeFocused();
      await expect(submit).toBeDisabled();
      for (const [selector, value] of fields) {
        await expect(form.locator(selector)).toHaveValue(value);
        await expect(form.locator(selector)).toBeEditable();
      }
    }, {
      config, hash: '#/new', beforeNavigation: page => page.route('**/api/pr-lookup?*', route => {
        lookups++;
        return route.fulfill({ json: { status: 'found', pr } });
      }),
    });
  });

  test('PR templates: text input and queue warning follow the selected template on a phone', async t => {
    const scopedTemplate = { ...template, id: 'inspect-scope', name: 'Inspect a specific area',
      body: '{{ inputs.scope }} on {{ inputs.pull_request.head }}',
      inputs: [{ id: 'scope', type: 'text', label: 'Area to inspect', required: true }] };
    await withPage(t, 390, 'light', async (page, fixture) => {
      const form = page.locator('#new-view');
      await form.getByRole('button', { name: template.name }).click();
      await form.locator('#new-pr').fill(pr.url);
      await expect(form.getByRole('button', { name: 'Save draft' })).toBeEnabled();
      await form.getByRole('button', { name: scopedTemplate.name }).click();
      await expect(form.locator('#new-pr')).toHaveValue(pr.url);
      await expect(form.getByRole('button', { name: 'Save draft' })).toBeDisabled();
      await form.getByRole('textbox', { name: /Area to inspect/ }).fill('Only the fixture');
      const preview = form.getByRole('region', { name: 'Kontora will create' });
      await expect(preview.locator('pre')).not.toBeVisible();
      await preview.locator('summary').click();
      await expect(preview.locator('pre')).toHaveText('Only the fixture on ' + pr.head);
      await form.getByText('Queue it', { exact: true }).click();
      await expect(form.getByText(`inspect-pr pushes to ${pr.head} on ${pr.repo}#${pr.number}`, { exact: false })).toBeVisible();
      assert.equal(fixture.mutations.filter(m => m.path === '/api/tickets').length, 0);
      await form.getByRole('button', { name: 'Queue ticket' }).click();
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
      const [created] = fixture.mutations.filter(m => m.path === '/api/tickets');
      assert.equal(created.body.template, scopedTemplate.id);
      assert.equal(created.body.inputs.scope, 'Only the fixture');
      assert.equal(created.body.status, 'todo');
    }, {
      config: { ...config, templates: [template, scopedTemplate] }, hash: '#/new', hasTouch: true,
      beforeNavigation: page => page.route('**/api/pr-lookup?*', route => route.fulfill({ json: { status: 'found', pr } })),
    });
  });
}
