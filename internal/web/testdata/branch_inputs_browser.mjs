import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ticket } from './browser_fixture.mjs';
import { chooseNewTemplate } from './browser_scenes.mjs';

const workflow = 'resolve-branch';
const template = {
  id: 'resolve-branch', name: 'Resolve a branch locally', pipeline: workflow,
  title: 'Resolve {{ inputs.target.branch }}',
  body: 'Merge origin/{{ inputs.target.base }} into {{ inputs.target.branch }} at {{ inputs.target.sha }}.',
};
const found = {
  project: 'widget', path: '/fixtures/widget', branch: 'feature/local', source: 'local',
  sha: '1111111111111111111111111111111111111111', origin_sha: '2222222222222222222222222222222222222222',
  base: 'main', base_sha: '3333333333333333333333333333333333333333',
};
const moved = { ...found, sha: '4444444444444444444444444444444444444444' };
const other = { ...found, branch: 'feature/other', source: 'origin', sha: '5555555555555555555555555555555555555555', origin_sha: '5555555555555555555555555555555555555555' };
const config = {
  templates: [template], pipelines: ['standard', workflow],
  projects: [{ name: 'widget', path: found.path }, { name: 'gadget', path: '/fixtures/gadget' }],
  pipeline_infos: [
    { name: 'standard', stages: ['plan', 'code'] },
    { name: workflow, stages: ['resolve'], inputs: [{ id: 'target', label: 'Branch', type: 'git_branch', required: true }] },
  ],
};

const stored = info => {
  const { project, branch, source, sha, origin_sha, base, base_sha } = info;
  return { type: 'git_branch', project, branch, source, sha, origin_sha, base, base_sha };
};
const routeLookup = (page, lookups, byBranch) => page.route('**/api/branch-lookup?*', route => {
  const query = new URL(route.request().url()).searchParams;
  lookups.push(Object.fromEntries(query));
  const info = byBranch[query.get('branch')];
  if (info && query.get('project') === info.project) return route.fulfill({ json: { status: 'found', branch: info } });
  return route.fulfill({ json: { status: 'behind', error: `Local branch "${query.get('branch')}" is behind origin. Pull or merge origin first.` } });
});

export function registerBranchInputTests(test, withPage) {
  for (const width of [390, 1440]) test(`Branch inputs: New ticket checks the branch and reviews a changed start at ${width}px`, async t => {
    const creates = [];
    const lookups = [];
    await withPage(t, width, width < 768 ? 'light' : 'dark', async page => {
      const form = page.locator('#new-view');
      await chooseNewTemplate(form, template.name);
      const submit = form.getByRole('button', { name: 'Save draft' });
      await expect(form.getByRole('button', { name: /^Project: / })).toBeHidden();
      const project = form.locator('#new-git-branch-project');
      const branch = form.locator('#new-git-branch');
      await expect(project).toBeVisible();
      await expect(form.getByText('Choose a project and name a local or origin branch.', { exact: false })).toBeVisible();
      await project.selectOption('widget');
      await branch.fill(found.branch);
      await expect(form.getByText('Check the branch before you continue.')).toBeVisible();
      await expect(submit).toBeDisabled();
      assert.equal(lookups.length, 0, 'typing does not look up refs');
      await branch.press('Enter');
      const card = form.getByRole('region', { name: 'Branch summary' });
      await expect(card).toContainText(found.sha.slice(0, 7));
      await expect(card).toContainText('local · ahead of origin');
      await expect(card).toContainText('origin/main');
      await expect(submit).toBeEnabled();
      const preview = form.getByRole('region', { name: 'Kontora will create' });
      await expect(preview).toContainText('feature/local → main');
      await expect(preview).toContainText(found.sha.slice(0, 7));
      await expect(preview.getByText('Resolve feature/local', { exact: true })).toBeVisible();

      await branch.fill('feature/behind');
      await expect(submit).toBeDisabled();
      await expect(card).toBeHidden();
      await branch.press('Enter');
      await expect(form.getByText('is behind origin', { exact: false })).toBeVisible();
      await expect(submit).toBeDisabled();
      await branch.fill(found.branch);
      await form.getByRole('button', { name: 'Check branch', exact: true }).click();
      await expect(card).toContainText(found.sha.slice(0, 7));
      assert.deepEqual(lookups.map(query => query.branch), [found.branch, 'feature/behind', found.branch]);
      assert.ok(lookups.every(query => query.project === 'widget' && !('path' in query)), 'lookup names a project key');

      await submit.click();
      const confirm = form.getByRole('button', { name: 'Use new values and create', exact: true });
      await expect(confirm).toBeEnabled();
      await expect(form.getByText('The branch or its base changed after the lookup.', { exact: false })).toBeVisible();
      await expect(card.locator('code').first()).toHaveText(moved.sha.slice(0, 7));
      await expect(form.locator('del').first()).toHaveText(found.sha.slice(0, 7));
      await expect(form.getByRole('button', { name: 'Keep previous branch values', exact: true })).toBeVisible();
      assert.equal(creates.length, 1);
      await confirm.click();
      await expect.poll(() => creates.length).toBe(2);
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
    }, {
      config, hash: '#/new',
      beforeNavigation: async (page, fixture) => {
        await routeLookup(page, lookups, { [found.branch]: found });
        await page.route('**/api/templates/create', async route => {
          creates.push(route.request().postDataJSON());
          if (creates.length !== 1) return route.fallback();
          fixture.expectedHTTPFailures.push(route.request().url());
          await route.fulfill({ status: 409, json: { status: 'changed', branch: moved, error: 'The branch changed after lookup.' } });
        });
      },
    });
    for (const [index, info] of [found, moved].entries()) {
      const body = creates[index];
      assert.deepEqual(body.inputs, { target: info });
      assert.equal(body.template, template.id);
      assert.ok(body.preview_token, 'creation confirms the reviewed preview');
      assert.ok(!['title', 'body', 'path', 'branch', 'base_branch'].some(field => Object.hasOwn(body, field)), 'the daemon renders the ticket');
    }
    assert.notEqual(creates[0].preview_token, creates[1].preview_token);
  });

  test('Branch inputs: rail edit rechecks the branch and run review shows the start', async t => {
    const id = 'kon-branch';
    const writes = [];
    const lookups = [];
    await withPage(t, 1440, 'dark', async page => {
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await expect(rail).toContainText(found.branch);
      await expect(rail).toContainText(found.sha.slice(0, 7));
      await expect(rail).toContainText('local tip');
      await rail.getByRole('button', { name: 'Edit inputs' }).click();
      const branch = rail.locator('#edit-input-target');
      await expect(branch).toHaveValue(found.branch);
      await expect(rail.locator('#edit-input-target-project')).toHaveValue('widget');
      const save = rail.getByRole('button', { name: 'Save input', exact: true });
      await expect(save).toBeDisabled();
      assert.equal(lookups.length, 0, 'opening the editor does not look up refs');
      await branch.fill(other.branch);
      await expect(save).toBeDisabled();
      await branch.press('Enter');
      await expect(rail.getByRole('region', { name: 'Branch summary' })).toContainText('origin only');
      await save.click();
      await expect(rail.getByRole('button', { name: 'Edit inputs' })).toBeVisible();
      await expect(rail).toContainText(other.branch);
      await expect(rail).toContainText('from origin');
      assert.deepEqual(writes, [{ inputs: { target: other } }]);

      await page.getByRole('banner').getByRole('button', { name: 'Run…', exact: true }).click();
      await expect(page.getByText(`${other.sha.slice(0, 7)} on origin/${other.branch} · merges from origin/main`, { exact: true })).toBeVisible();
      await expect(page.getByText('Kontora checks that the branch has not moved before it creates the checkout.')).toBeVisible();
    }, {
      hash: '#/t/' + id, config,
      records: [ticket(id, 'Resolve feature/local', { pipeline: workflow, template: template.id, stages: ['resolve'], stage: 'resolve',
        path: found.path, branch: found.branch, base_branch: found.base, inputs: { target: stored(found) } })],
      beforeNavigation: async (page, fixture) => {
        await routeLookup(page, lookups, { [other.branch]: other });
        await page.route('**/api/tickets/' + id, route => {
          if (route.request().method() !== 'PUT') return route.fallback();
          const patch = route.request().postDataJSON();
          writes.push(patch);
          const key = `primary/${id}`;
          const record = { ...fixture.records.get(key), branch: other.branch, inputs: { target: stored(other) } };
          fixture.records.set(key, record);
          return route.fulfill({ json: record });
        });
      },
    });
  });
}
