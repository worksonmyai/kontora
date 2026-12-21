import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { deferred } from './browser_fixture.mjs';
import { chooseNewTemplate, setNewProject } from './browser_scenes.mjs';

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
    test(`PR templates: switch machines and keep an unconfirmed draft at ${width}px`, async t => {
      const writes = [];
      const studio = { id: 'server-studio', kind: 'server', name: 'Studio', available: false };
      let revision = 1;
      await withPage(t, width, 'dark', async (page, fixture) => {
        const form = page.locator('#new-view');
        const machines = form.getByRole('group', { name: 'Machine' });
        await expect(machines.getByRole('button')).toHaveCount(2);
        await expect(machines.getByRole('button', { name: 'mbp' })).toHaveAttribute('aria-pressed', 'true');
        await form.locator('#new-title').fill('Keep this title');
        const destination = machines.getByRole('button', { name: /Studio/ });
        await expect(destination).toBeDisabled();
        fixture.behavior.ticketSources[0].available = true;
        await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_sources_changed'));
        await destination.click();
        await expect(form.locator('#new-title')).toHaveValue('Keep this title');
        await expect(form.locator('#new-create-reason')).toHaveText('Choose a project');
        await form.locator('#new-agent').click();
        const agents = form.getByRole('listbox', { name: 'Agents for new ticket' });
        await expect(agents).not.toContainText('fixture-agent');
        await agents.getByRole('option', { name: /studio-agent/ }).click();
        await chooseNewTemplate(form, template.name);
        await expect(form.locator('.nt-tone:visible')).toContainText('Stays local');
        revision++;
        await page.evaluate(source => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed)
          .emit('server_config_reloaded', { source }), studio.id);
        await expect(form.locator('.nt-tone:visible')).toContainText('May push');
        await form.locator('#new-pr').fill(pr.url);
        const submit = form.getByRole('button', { name: 'Save draft' });
        await submit.click();
        await expect(form.getByRole('alert').filter({ hasText: /Check Studio/ })).toBeVisible();
        await expect(submit).toBeDisabled();
        await expect(form.locator('#new-pr')).toHaveValue(pr.url);
        assert.equal(writes.length, 1);
        assert.equal(writes[0].agent, 'studio-agent');
        assert.equal(writes[0].preview_token, 'studio-token');
        assert.equal(writes[0].inputs.pull_request.head, pr.sha);
        assert.equal(fixture.mutations.length, 0);
      }, {
        hash: '#/new', ticketSources: [studio, { id: 'folder', kind: 'folder', name: 'Files', available: true }],
        beforeNavigation: async (page, fixture) => {
          const api = '**/api/servers/server-studio/';
          await page.route(api + 'config', route => route.fulfill({ json: { ...config, revision, agents: ['studio-agent'],
            pipeline_infos: config.pipeline_infos.map(info => ({ ...info, pushes: info.pushes && revision > 1 })) } }));
          await page.route(api + 'pr-lookup?*', route => route.fulfill({ json: { status: 'found', pr } }));
          await page.route(api + 'templates/preview', route => route.fulfill({ json: { title: 'Inspect PR', preview_token: 'studio-token',
            config_revision: revision, template: template.id, pipeline: template.pipeline, status: 'open', pushes: revision > 1 } }));
          await page.route(api + 'templates/create', route => {
            writes.push(route.request().postDataJSON());
            fixture.expectedHTTPFailures.push(route.request().url());
            return route.fulfill({ status: 502, json: { error: 'Connection lost' } });
          });
        },
      });
    });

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
        assert.ok(creates[0].preview_token, 'creation confirms the reviewed preview');
        if (width < 768) {
          await expect(page.getByRole('button', { name: 'Keep previous PR values', exact: true })).toBeVisible();
          await page.locator('#new-view').getByRole('button', { name: 'Close', exact: true }).click();
          await expect(page.locator('#new-view')).toBeHidden();
          await page.evaluate(() => { location.hash = '#/new'; });
          await expect(confirm).toBeEnabled();
        }
        await confirm.click();
        await expect.poll(() => creates.length).toBe(2);
        assert.equal(creates[1].inputs.pull_request.head, changedPR.sha);
        assert.equal(creates[1].inputs.pull_request.base, changedPR.base);
        assert.equal(creates[1].status, 'open');
        assert.ok(creates[1].preview_token && creates[1].preview_token !== creates[0].preview_token, 'new values need a new preview');
        assert.ok(!['title', 'body', 'path', 'branch'].some(field => Object.hasOwn(creates[1], field)), 'the daemon renders the ticket');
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
          await page.route('**/api/templates/create', async route => {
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
      await expect(form.locator('#new-template')).toHaveAccessibleName('Template: Blank ticket');
      await form.locator('#new-title').fill('Review from the full form');
      await setNewProject(form, '/typed/repo');
      const branchButton = form.getByRole('button', { name: /^Branch: / });
      await branchButton.click();
      await form.locator('#new-branch').fill('typed-branch');
      await form.locator('#new-base-branch').fill('typed-base');
      await page.keyboard.press('Escape');
      await expect(branchButton).toHaveAccessibleName('Branch: typed-branch → typed-base');
      await form.getByRole('button', { name: /^Workflow: / }).click();
      const option = form.getByRole('option', { name: 'inspect-pr', exact: false });
      await expect(option).toContainText('needs PR');
      await option.click();
      const submit = form.getByRole('button', { name: 'Save draft' });
      await expect(submit).toBeDisabled();
      await expect(form.locator('#new-create-reason')).toHaveText('Needs a pull request link');
      const prURL = form.locator('#new-pr');
      await prURL.fill('https://github.com/example-org/widget-api/issues/42');
      await expect(form.getByText('Not a pull request link.', { exact: false })).toBeVisible();
      assert.equal(lookups, 0);
      await prURL.fill(pr.url);
      await expect(form.getByRole('link', { name: 'GitHub ↗', exact: true })).toHaveAttribute('href', pr.url);
      await expect(form.getByText('Found', { exact: true })).toBeVisible();
      await expect(submit).toBeEnabled();
      const fields = [['#new-branch', 'typed-branch', pr.head], ['#new-base-branch', 'typed-base', pr.base]];
      const project = form.getByRole('button', { name: /^Project: / });
      await expect(project).toHaveAccessibleName('Project: ' + pr.project);
      await expect(branchButton).toHaveAccessibleName(`Branch: ${pr.head} → ${pr.base}`);
      await project.click();
      await expect(form.locator('#new-path')).toHaveValue(pr.path);
      await expect(form.locator('#new-path')).not.toBeEditable();
      await expect(form.getByText(`Filled from ${pr.repo}#${pr.number}. Clear the pull request link to edit the path.`)).toBeVisible();
      await page.keyboard.press('Escape');
      await branchButton.click();
      for (const [selector, , value] of fields) {
        await expect(form.locator(selector)).toHaveValue(value);
        await expect(form.locator(selector)).not.toBeEditable();
      }
      await page.keyboard.press('Escape');
      await form.getByRole('button', { name: 'Clear pull request link' }).click();
      await expect(prURL).toBeFocused();
      await expect(submit).toBeDisabled();
      await expect(project).toHaveAccessibleName('Project: /typed/repo');
      await branchButton.click();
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

  for (const width of [390, 1440]) test(`Template inputs: typed values reach the daemon preview and the rail at ${width}px`, async t => {
    const handoff = { id: 'handoff', name: 'Implement a handoff', pipeline: 'handoff', title: 'Implement {{ inputs.feature }}',
      body: '{{ inputs.example }}\nDry run: {{ inputs.dry_run }}', inputs: [
        { id: 'feature', label: 'Feature', type: 'text', required: true },
        { id: 'example', label: 'Example', type: 'textarea' },
        { id: 'design', label: 'Design', type: 'url' },
        { id: 'source', label: 'Source ticket', type: 'ticket' },
      ] };
    const example = '  def handler():\n      return 1';
    await withPage(t, width, 'dark', async (page, fixture) => {
      const form = page.locator('#new-view');
      await chooseNewTemplate(form, handoff.name);
      await setNewProject(form, '/fixtures/widget-api');
      const submit = form.getByRole('button', { name: 'Save draft' });
      await expect(page.locator('#new-create-reason')).toHaveText('Choose a value for Dry run');
      await form.getByRole('group', { name: 'Dry run' }).getByRole('button', { name: 'No', exact: true }).click();
      await expect(page.locator('#new-create-reason')).toHaveText('Enter a value for Feature');
      await expect(submit).toBeDisabled();
      await form.getByRole('textbox', { name: 'Feature' }).fill('Chat settings');
      for (const name of ['Priority', 'Example', 'Design', 'Source ticket']) await expect(form.getByRole('button', { name: 'Add ' + name, exact: true })).toBeVisible();
      await expect(form.getByRole('textbox', { name: 'Example' })).toHaveCount(0);
      await form.getByRole('button', { name: 'Add Priority', exact: true }).click();
      await form.getByRole('group', { name: 'Priority' }).getByRole('button', { name: 'high', exact: true }).click();
      await form.getByRole('button', { name: 'Add Example', exact: true }).click();
      await expect(form.getByRole('textbox', { name: 'Example' })).toBeFocused();
      await form.getByRole('textbox', { name: 'Example' }).fill(example);
      await form.getByRole('button', { name: 'Add Design', exact: true }).click();
      await form.getByRole('textbox', { name: 'Design' }).fill('https://example.com/design');
      await form.getByRole('button', { name: 'Remove Design', exact: true }).click();
      await expect(form.getByRole('textbox', { name: 'Design' })).toHaveCount(0);
      await form.getByRole('button', { name: 'Add Source ticket', exact: true }).click();
      await form.getByRole('textbox', { name: 'Source ticket' }).fill('kon-abcd');
      const preview = form.getByRole('region', { name: 'Kontora will create' });
      await expect(preview.getByText('Implement Chat settings', { exact: true })).toBeVisible();
      await expect(preview).toContainText('fixture-host');
      await preview.locator('summary').click();
      await expect(preview.locator('pre')).toHaveText(example + '\nDry run: false');
      await expect(submit).toBeEnabled();
      await submit.click();
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
      const [created] = fixture.mutations.filter(m => m.path === '/api/templates/create');
      assert.deepEqual(created.body.inputs, { feature: 'Chat settings', example, dry_run: false, priority: 'high', source: 'kon-abcd' });
      assert.equal(created.body.status, 'open');
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await expect(rail).toContainText('No');
      await expect(rail).toContainText('high');
      await expect(rail).toContainText('def handler():');

      const writes = [];
      await page.route('**/api/tickets/kon-created-0', route => {
        if (route.request().method() !== 'PUT') return route.fallback();
        const patch = route.request().postDataJSON();
        writes.push(patch);
        const record = fixture.records.get('primary/kon-created-0');
        record.inputs = { ...record.inputs, ...patch.inputs };
        return route.fulfill({ json: record });
      });
      await rail.getByRole('button', { name: 'Edit inputs' }).click();
      const dryRun = rail.getByRole('combobox', { name: /Dry run/ });
      await expect(dryRun).toHaveValue('false');
      await expect(rail.getByRole('textbox', { name: 'Example' })).toHaveValue(example);
      await dryRun.selectOption('true');
      await rail.getByRole('button', { name: /^Save input/ }).click();
      await expect(rail.getByRole('button', { name: 'Edit inputs' })).toBeVisible();
      assert.deepEqual(writes, [{ inputs: { dry_run: true } }], 'only the changed input is sent, as a boolean');
      await expect(rail).toContainText('Yes');
    }, {
      config: { ...config, templates: [handoff], pipelines: [...config.pipelines, 'handoff'], pipeline_infos: [...config.pipeline_infos,
        { name: 'handoff', stages: ['build'], inputs: [
          { id: 'dry_run', label: 'Dry run', type: 'boolean', required: true },
          { id: 'priority', label: 'Priority', type: 'choice', options: ['low', 'high'] },
        ] }] },
      hash: '#/new',
    });
  });

  for (const width of [390, 1440]) test(`Template inputs: a file is hashed for the preview and uploaded only on creation at ${width}px`, async t => {
    const handoff = { id: 'handoff', name: 'Implement a handoff', pipeline: 'handoff', title: 'Implement {{ inputs.design.name }}', body: '' };
    const bytes = Buffer.concat([Buffer.from('PK\x03\x04\x00\xff\r\n', 'latin1'), Buffer.alloc(2048, 0xfe)]);
    await withPage(t, width, 'dark', async (page, fixture) => {
      const form = page.locator('#new-view');
      await chooseNewTemplate(form, handoff.name);
      await setNewProject(form, '/fixtures/widget-api');
      await expect(page.locator('#new-create-reason')).toHaveText('Choose a file for Design');
      await form.locator('#new-input-design').setInputFiles({ name: 'chat-settings.zip', mimeType: 'application/zip', buffer: bytes });
      await expect(form.getByText(/chat-settings\.zip · 2056 bytes · sha256 [0-9a-f]{12}… · uploaded when you create the ticket/)).toBeVisible();
      const preview = form.getByRole('region', { name: 'Kontora will create' });
      await expect(preview.getByText('Implement chat-settings.zip', { exact: true })).toBeVisible();
      assert.equal(fixture.fileUploads.size, 0, 'a preview sends no bytes');
      await form.getByRole('button', { name: 'Save draft' }).click();
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
      const [upload] = fixture.fileUploads.values();
      assert.deepEqual(upload.data, bytes);
      const [created] = fixture.mutations.filter(m => m.path === '/api/templates/create');
      assert.match(created.body.inputs.design.upload, /^[0-9a-f]{32}$/);
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await expect(rail).toContainText('chat-settings.zip · 2056 bytes');
      await expect(rail.getByRole('button', { name: 'Edit inputs' })).toHaveCount(0);
      const link = rail.getByRole('link', { name: 'Download chat-settings.zip' });
      await expect(link).toHaveAttribute('href', /^\/api\/tickets\/kon-created-0\/files\/[0-9a-f]{32}$/);
      const href = await link.getAttribute('href');
      const response = await page.evaluate(async url => { const res = await fetch(url); return { status: res.status, size: (await res.arrayBuffer()).byteLength }; }, href);
      assert.deepEqual(response, { status: 200, size: bytes.length });
    }, {
      config: { ...config, templates: [handoff], pipelines: [...config.pipelines, 'handoff'], pipeline_infos: [...config.pipeline_infos,
        { name: 'handoff', stages: ['build'], inputs: [{ id: 'design', label: 'Design', type: 'file', required: true }] }] },
      hash: '#/new',
    });
  });

  for (const width of [390, 1440]) test(`Template inputs: a pull request reference is chosen by branch and never checked out at ${width}px`, async t => {
    const port = { id: 'port', name: 'Port an upstream fix', pipeline: 'port', title: 'Port PR #{{ inputs.upstream.number }}', body: '' };
    const merged = { url: 'https://github.com/example-org/widget-api/pull/7', repo: 'example-org/widget-api', number: 7, title: 'Fix retries',
      head: 'main', base: 'main', sha: 'c'.repeat(40), state: 'merged', fork: 'someone/widget-api', head_repo: 'someone/widget-api' };
    const queries = [];
    await withPage(t, width, 'dark', async (page, fixture) => {
      const form = page.locator('#new-view');
      await chooseNewTemplate(form, port.name);
      await setNewProject(form, '/fixtures/widget-api');
      await expect(page.locator('#new-create-reason')).toHaveText('Needs a pull request for Upstream');
      await form.locator('#new-input-upstream').fill('widget-api:main');
      const choices = form.getByRole('list', { name: 'Matching pull requests' });
      await expect(choices.getByRole('button')).toHaveText(['#7 · merged · Fix retries', '#5 · closed']);
      await expect(page.locator('#new-create-reason')).toHaveText('The pull request reference Upstream is not valid');
      await choices.getByRole('button', { name: /^#7/ }).click();
      const summary = form.getByRole('region', { name: 'Pull request summary' });
      await expect(summary).toContainText('someone/widget-api:main');
      await expect(summary).toContainText('merged');
      await expect(form.getByText('A reference only. Kontora does not check it out', { exact: false })).toBeVisible();
      await form.getByRole('button', { name: 'Save draft' }).click();
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
      const [created] = fixture.mutations.filter(m => m.path === '/api/templates/create');
      assert.deepEqual(created.body.inputs, { upstream: { url: merged.url, sha: merged.sha, head_repo: merged.head_repo, state: 'merged' } });
      assert.equal(created.body.path, '/fixtures/widget-api', 'the trusted project checkout, not the fork');
      assert.deepEqual(queries, ['project=widget-api&branch=main&mode=reference', 'url=' + encodeURIComponent(merged.url) + '&mode=reference']);
      const rail = page.getByRole('region', { name: 'Inputs', exact: true });
      await expect(rail).toContainText('Reference only. The ticket runs in its own checkout.');
      await expect(rail.getByRole('link', { name: 'example-org/widget-api #7 ↗' })).toBeVisible();
    }, {
      config: { ...config, templates: [port], pipelines: [...config.pipelines, 'port'], pipeline_infos: [...config.pipeline_infos,
        { name: 'port', stages: ['build'], inputs: [{ id: 'upstream', label: 'Upstream', type: 'github_pr_ref', mode: 'reference', required: true }] }] },
      hash: '#/new',
      beforeNavigation: page => page.route('**/api/pr-lookup?*', route => {
        const query = new URL(route.request().url()).search.slice(1);
        queries.push(query);
        if (query.startsWith('project=')) {
          return route.fulfill({ json: { status: 'ambiguous', error: '2 pull requests have the head branch main. Choose one.', matches: [
            { url: merged.url, number: 7, title: merged.title, state: 'merged' },
            { url: 'https://github.com/example-org/widget-api/pull/5', number: 5, state: 'closed' }] } });
        }
        return route.fulfill({ json: { status: 'found', pr: merged, source: 'link' } });
      }),
    });
  });

  test('PR templates: text input and queue warning follow the selected template on a phone', async t => {
    const scopedTemplate = { ...template, id: 'inspect-scope', name: 'Inspect a specific area',
      body: '{{ inputs.scope }} on {{ inputs.pull_request.head }}',
      inputs: [{ id: 'scope', type: 'text', label: 'Area to inspect', required: true }] };
    await withPage(t, 390, 'light', async (page, fixture) => {
      const form = page.locator('#new-view');
      await chooseNewTemplate(form, template.name);
      await form.locator('#new-pr').fill(pr.url);
      await expect(form.getByRole('button', { name: 'Save draft' })).toBeEnabled();
      await chooseNewTemplate(form, scopedTemplate.name);
      await expect(form.locator('#new-pr')).toHaveValue(pr.url);
      await expect(form.getByRole('button', { name: 'Save draft' })).toBeDisabled();
      await form.getByRole('textbox', { name: /Area to inspect/ }).fill('Only the fixture');
      const preview = form.getByRole('region', { name: 'Kontora will create' });
      await expect(preview.locator('pre')).not.toBeVisible();
      await preview.locator('summary').click();
      await expect(preview.locator('pre')).toHaveText('Only the fixture on ' + pr.head);
      await form.getByRole('radiogroup', { name: 'When it starts' }).getByRole('radio', { name: 'Queue', exact: true }).click();
      await expect(form.getByText(`inspect-pr pushes to ${pr.head} on ${pr.repo}#${pr.number}`, { exact: false })).toBeVisible();
      assert.equal(fixture.mutations.filter(m => m.path === '/api/templates/create').length, 0);
      await form.getByRole('button', { name: 'Queue ticket' }).click();
      await expect(page).toHaveURL(/#\/t\/kon-created-0$/);
      assert.equal(fixture.mutations.filter(m => m.path === '/api/tickets').length, 0, 'no fallback to ordinary creation');
      const [created] = fixture.mutations.filter(m => m.path === '/api/templates/create');
      assert.equal(created.body.template, scopedTemplate.id);
      assert.equal(created.body.inputs.scope, 'Only the fixture');
      assert.equal(created.body.status, 'todo');
    }, {
      config: { ...config, templates: [template, scopedTemplate] }, hash: '#/new', hasTouch: true,
      beforeNavigation: page => page.route('**/api/pr-lookup?*', route => route.fulfill({ json: { status: 'found', pr } })),
    });
  });
}
