import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ticket } from './browser_fixture.mjs';

const id = 'kon-reviewed';
const sha = '1234567890abcdef1234567890abcdef12345678';
const head = 'abcdef1234567890abcdef1234567890abcdef12';
const fixup = { id: 'fixup', name: 'Fix up', pipeline: 'standard', title: 'Fix up {{ inputs.what }}', body: 'Fix {{ inputs.what }}.',
  inputs: [{ id: 'what', label: 'What', type: 'text', required: true }], sources: ['ticket', 'commit'], modes: ['linked', 'in_place'] };
const config = { templates: [fixup], pipelines: ['standard'], pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'] }] };
const reviewed = () => ticket(id, 'Reviewed change', { status: 'human_review', stage: 'code', branch: 'fixture/kon-reviewed',
  history: [{ stage: 'code', run: 0, agent: 'fixture-agent', started_at: '2026-12-01T10:00:00Z', completed_at: '2026-12-01T10:05:00Z',
    exit_code: 0, run_outcome: 'complete', invocation_id: 'inv-code-1', summary: 'Implemented the change.',
    outputs: { commit: { sha, subject: 'Implement the change' } } }] });

// Deliverables sit on the Overview and Continue work in the rail; a phone
// shows both on its Ticket panel.
async function showOverview(page, width) {
  if (width < 768) await page.getByRole('navigation', { name: 'Ticket panels' }).getByRole('button', { name: 'Ticket', exact: true }).click();
  else if (await page.getByRole('button', { name: 'Overview', exact: true }).count()) await page.getByRole('button', { name: 'Overview', exact: true }).click();
}

export function registerFollowUpTests(test, withPage) {
  for (const width of [390, 1440]) test(`Follow-ups: a delivery starts an action in the reviewed checkout at ${width}px`, async t => {
    const previews = [], starts = [];
    await withPage(t, width, 'dark', async (page, fixture) => {
      await showOverview(page, width);
      const deliverables = page.locator('[data-deliverables]').filter({ visible: true }).first();
      await expect(deliverables).toContainText('Implement the change');
      const follow = deliverables.getByRole('button', { name: 'Follow up on commit 1234567' });
      if (width < 768) {
        const box = await follow.boundingBox();
        assert.ok(box.height >= 44, 'the phone target is at least 44 px tall');
      }
      await follow.click();
      const form = page.locator('#new-view');
      const notice = form.getByRole('complementary', { name: 'Follow-up' });
      await expect(notice).toContainText(`Follow-up of ${id} · commit 1234567`);
      await expect(form.locator('#new-template')).toHaveAccessibleName('Template: ' + fixup.name);
      await expect(form.getByRole('button', { name: 'Back to a blank ticket' })).toBeHidden();
      await form.locator('#new-template').click();
      await expect(form.getByRole('option', { name: 'Blank ticket' })).toHaveCount(0);
      await expect(form.getByRole('option', { name: fixup.name })).toHaveAttribute('aria-selected', 'true');
      await page.keyboard.press('Escape');
      await form.getByRole('textbox', { name: 'What' }).fill('lint');
      await expect(form.getByRole('region', { name: 'Kontora will create' }).getByText('Fix up lint', { exact: true })).toBeVisible();
      await expect(form.getByRole('button', { name: 'Create linked draft' })).toBeEnabled();
      await notice.getByRole('button', { name: 'Run here' }).click();
      const run = form.getByRole('region', { name: 'Kontora will run' });
      await expect(run).toContainText(`/fixtures/worktrees/${id} · fixture/kon-reviewed @ ${head.slice(0, 7)}`);
      await expect(run).toContainText('The checkout is at abcdef123456');
      await expect(form.getByRole('radiogroup', { name: 'When it starts' })).toBeHidden();
      const submit = form.getByRole('button', { name: 'Run here' }).last();
      await expect(submit).toBeEnabled();
      assert.equal(starts.length, 0, 'previews start nothing');
      await submit.click();
      await expect.poll(() => starts.length).toBe(1);
      assert.deepEqual(starts[0], { source: id, mode: 'in_place', template: 'fixup',
        delivery: { kind: 'commit', invocation: 'inv-code-1', sha }, inputs: { what: 'lint' }, preview_token: 'tok-in_place' });
      assert.ok(previews.every(body => !['title', 'body', 'path', 'status'].some(field => Object.hasOwn(body, field))));
      await expect(page.getByText(`Started action act-0000000000000001 on ${id}`)).toBeVisible();
      await expect(page).toHaveURL(new RegExp(`#/t/${id}$`));
      await showOverview(page, width);
      const held = page.locator('[data-action-run]').filter({ visible: true }).first();
      await expect(held).toContainText('Action fixup running');
      await expect(held.getByRole('button', { name: 'Stop action' })).toBeVisible();
      await expect(page.locator('[data-follow-up-ticket]').filter({ visible: true })).toHaveCount(0);
      assert.equal(fixture.mutations.filter(m => m.path.startsWith('/api/templates')).length, 0);
    }, {
      hash: '#/t/' + id, config, records: [reviewed()],
      beforeNavigation: async (page, fixture) => {
        await page.route('**/api/follow-ups/preview', route => {
          const body = route.request().postDataJSON();
          previews.push(body);
          const inPlace = body.mode === 'in_place';
          return route.fulfill({ json: { template: 'fixup', title: 'Fix up ' + (body.inputs?.what || ''), body: 'Fix.', pipeline: 'standard',
            status: inPlace ? '' : 'open', path: '/fixtures/repository-with-a-long-name', agent: 'fixture-agent', host: 'fixture-host',
            mode: body.mode, source: id, delivery: body.delivery, inputs: body.inputs || {},
            ...(inPlace ? { worktree: `/fixtures/worktrees/${id}`, branch: 'fixture/kon-reviewed', head } : {}),
            warnings: inPlace ? [`The checkout is at ${head.slice(0, 12)}, not at the selected delivery ${sha.slice(0, 12)}.`] : [],
            blockers: [], preview_token: 'tok-' + body.mode } });
        });
        await page.route('**/api/follow-ups/start', route => {
          const body = route.request().postDataJSON();
          starts.push(body);
          const record = fixture.records.get('primary/' + id);
          record.action_run = { id: 'act-0000000000000001', template: 'fixup', agent: 'fixture-agent', state: 'running',
            worktree: `/fixtures/worktrees/${id}`, branch: 'fixture/kon-reviewed', head };
          return route.fulfill({ json: { mode: 'in_place', id, status: 'human_review', action: 'act-0000000000000001' } });
        });
      },
    });
  });

  for (const width of [390, 1440]) test(`Follow-ups: a missing checkout offers a linked draft at ${width}px`, async t => {
    const starts = [];
    await withPage(t, width, 'light', async page => {
      await showOverview(page, width);
      const section = page.locator('[data-follow-up]').filter({ visible: true }).first();
      await section.getByRole('button', { name: 'Follow up…' }).click();
      const form = page.locator('#new-view');
      await expect(form.locator('#new-template')).toHaveAccessibleName('Template: ' + fixup.name);
      await form.getByRole('textbox', { name: 'What' }).fill('docs');
      await form.getByRole('complementary', { name: 'Follow-up' }).getByRole('button', { name: 'Run here' }).click();
      await expect(form.getByRole('alert').filter({ hasText: 'The ticket has no checkout to run in.' })).toBeVisible();
      await expect(form.getByRole('button', { name: 'Run here' }).last()).toBeDisabled();
      await form.getByRole('button', { name: 'Create a linked ticket instead' }).click();
      const submit = form.getByRole('button', { name: 'Create linked draft' });
      await expect(submit).toBeEnabled();
      await submit.click();
      await expect.poll(() => starts.length).toBe(1);
      assert.deepEqual(starts[0], { source: id, mode: 'linked', template: 'fixup', inputs: { what: 'docs' }, preview_token: 'tok-linked' });
      await expect(page.getByText(`Created kon-follow as Draft (Open). The link is incomplete`, { exact: false })).toBeVisible();
      await expect(page).toHaveURL(/#\/t\/kon-follow$/);
      await showOverview(page, width);
      const origin = page.locator('[data-follow-up-source]').filter({ visible: true }).first();
      await expect(origin).toContainText(`Follow-up of ${id}`);
      await page.locator('[data-follow-up]').filter({ visible: true }).first().getByRole('button', { name: 'Repair link' }).click();
      await expect(page.getByText(`Linked kon-follow and ${id}`)).toBeVisible();
    }, {
      hash: '#/t/' + id, config, records: [reviewed()],
      beforeNavigation: async (page, fixture) => {
        await page.route('**/api/follow-ups/preview', route => {
          const body = route.request().postDataJSON();
          const inPlace = body.mode === 'in_place';
          return route.fulfill({ json: { template: 'fixup', title: 'Fix up ' + (body.inputs?.what || ''), body: 'Fix.', pipeline: 'standard',
            status: inPlace ? '' : 'open', path: '/fixtures/repository-with-a-long-name', host: 'fixture-host', mode: body.mode, source: id,
            warnings: [], blockers: inPlace ? ['The ticket has no checkout to run in. Create a linked ticket instead.'] : [],
            alternatives: inPlace ? ['linked'] : undefined, preview_token: inPlace ? undefined : 'tok-linked' } });
        });
        await page.route('**/api/follow-ups/start', route => {
          starts.push(route.request().postDataJSON());
          fixture.records.set('primary/kon-follow', ticket('kon-follow', 'Fix up docs', { template: 'fixup',
            follow_up: { ticket: id, key: 'tok-linked' }, follow_up_link_missing: true }));
          return route.fulfill({ status: 201, json: { mode: 'linked', id: 'kon-follow', status: 'open', link_error: 'saving kon-reviewed: disk full' } });
        });
        await page.route('**/api/tickets/kon-follow/link', route => {
          assert.deepEqual(route.request().postDataJSON(), { related: [id] });
          const record = fixture.records.get('primary/kon-follow');
          record.follow_up_link_missing = false;
          record.links = [{ id }];
          return route.fulfill({ json: { status: 'ok' } });
        });
      },
    });
  });
}
