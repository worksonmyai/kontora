import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ready, routeTo, stamp, ticket } from './browser_fixture.mjs';

const scout = { id: 'scout', name: 'Scout', brief: 'Review releases and ask before filing tickets.', project: 'Fixture repository', agent: 'fixture-agent' };
const review = { ...scout, id: 'review', name: 'Reviewer' };
const run = { automation_id: 'auto-retained', n: 9, key: 'release-report', phase: 'terminal', outcome: 'complete', spec: { name: 'Release report' }, result: 'One release needs a follow-up.', followup_available: true };
const question = { automation_id: run.automation_id, run: run.n, text: 'Which release should I check next?' };
const chat = { bot_id: scout.id, id: 'bot-saved', purpose: 'bot', title: 'Saved Scout chat', agent: scout.agent, autonomy: 'ask', turns: 1, writes: 1, running: false,
  messages: [{ n: 1, text: 'Only Scout can see this transcript.', at: stamp }], events: [] };
const fixtureOptions = {
  assistantConfig: { enabled: false, hint: 'Not configured' },
  botDetails: [{ profile: scout, runs: [run], questions: [question], memory: [
    { revision: 1, text: 'Check the release notes.', source: { thread_id: chat.id, turn: 1 }, at: stamp },
    { revision: 2, text: 'Check the release notes and changelog.', source: { thread_id: chat.id, turn: 1 }, at: stamp },
  ], receipts: [{ id: 'receipt', action: 'ticket.create', outcome: 'committed', ticket_id: 'kon-linked', source: { thread_id: chat.id, turn: 1 } }] },
  { profile: review }],
  botThreads: [chat],
  records: [ticket('kon-linked', 'Ticket filed by Scout', { status: 'done', archived_at: stamp,
    bot_actions: [{ bot_id: scout.id, name: scout.name, id: 'receipt', action: 'ticket.create', outcome: 'committed', source: { thread_id: chat.id, turn: 1 } }] })],
};

export function registerBotsTests(test, withPage) {
  for (const width of [390, 1280]) {
    test(`Bots ${width}: question follow-up, retained run and linked ticket after reload`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        if (width === 390) await page.locator('.mobile-bottom-nav').getByRole('button', { name: 'More', exact: true }).click();
        else if (await page.getByRole('button', { name: 'Show sidebar', exact: true }).isVisible()) {
          await page.getByRole('button', { name: 'Show sidebar', exact: true }).click();
        }
        await page.getByRole('button', { name: 'Bots', exact: true }).click();
        const bots = page.locator('#bots-view');
        await bots.getByRole('link', { name: /Scout/ }).click();
        await expect(bots.getByRole('heading', { name: 'Scout', exact: true })).toBeVisible();
        const headings = await bots.getByRole('heading', { level: 2 }).allTextContents();
        assert.match(headings[0], /^Open questions/);
        assert.equal(headings[1], 'Chats');
        assert.deepEqual(fixture.mutations, [], 'Opening the Bots page must not start work');
        await bots.getByRole('button', { name: 'Answer', exact: true }).click();
        await bots.getByLabel('Your answer').fill('Check release 2.');
        await bots.getByRole('button', { name: 'Save answer and open chat', exact: true }).click();
        const composer = bots.getByRole('combobox', { name: 'Message the bot' });
        await expect(composer).toHaveValue('Check release 2.');
        const chatURL = page.url();
        assert.match(chatURL, /#\/bots\/scout\/chats\//);
        assert.deepEqual(fixture.mutations.map(({ path }) => path), ['/api/bots/scout/runs/auto-retained/9/followup']);
        await page.reload();
        await ready(page);
        await expect(composer).toHaveValue('Check release 2.');
        fixture.behavior.assistantMessageFailure = 'Try sending this answer again.';
        await bots.getByRole('button', { name: 'Send', exact: true }).click();
        await expect(bots.getByRole('alert').filter({ hasText: 'Try sending this answer again.' })).toBeVisible();
        await expect(composer).toHaveValue('Check release 2.');
        const originalID = fixture.mutations.at(-1)?.body.submission_id;
        fixture.behavior.assistantMessageFailure = null;
        fixture.behavior.botLostMessageAck = true;
        await bots.getByRole('button', { name: 'Send', exact: true }).click();
        await expect(bots.getByText('Recorded bot reply.', { exact: true })).toBeVisible();
        await expect(composer).toHaveValue('');
        assert.equal(fixture.mutations.at(-1)?.body.submission_id, originalID);
        assert.equal(fixture.mutations.at(-1)?.body.text, 'Check release 2.');
        await composer.fill('Check release 2.');
        await bots.getByRole('button', { name: 'Send', exact: true }).click();
        await expect(composer).toHaveValue('');
        await expect.poll(() => fixture.mutations.at(-1)?.body.submission_id).not.toBe(originalID);
        assert.ok(fixture.mutations.every(({ path }) => path.startsWith('/api/bots/scout/')));
        assert.equal(page.url(), chatURL);
        await bots.getByRole('link', { name: 'Source run', exact: true }).click();
        await expect(bots.getByRole('heading', { name: 'Release report · run #9' })).toBeVisible();
        await page.reload();
        await ready(page);
        await expect(bots.getByText('One release needs a follow-up.')).toBeVisible();
        await expect(bots.getByRole('link', { name: 'View run log' })).toHaveAttribute('href', '/api/automations/auto-retained/runs/9/log?raw=1');
        await bots.getByRole('link', { name: 'Bot overview' }).click();
        await bots.getByText('Saved answers (1)', { exact: true }).click();
        await expect(bots.getByText('Answer: Check release 2.')).toBeVisible();
        const queries = fixture.boardQueries.length;
        const lookup = fixture.holdDetail('primary', 'kon-linked');
        await bots.getByRole('link', { name: 'kon-linked', exact: true }).click();
        await lookup.started;
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).scopedBoardSignature()), '',
          'Do not query the board while resolving the ticket destination');
        lookup.release();
        await expect(page).toHaveURL(/#\/archive\/t\/kon-linked$/);
        assert.equal(fixture.boardQueries.length, queries);
        await page.reload();
        await ready(page);
        await expect(page.getByText('Ticket filed by Scout', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        await page.getByRole('link', { name: 'Scout · Chat · turn 1' }).click();
        await expect(bots.getByRole('region', { name: 'Bot chat transcript' })).toContainText('Only Scout can see this transcript.');
      }, fixtureOptions);
    });
  }

  test('Bots: refresh an open run after updates during reads and after reconnect', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const bots = page.locator('#bots-view');
      const detail = fixtureOptions.botDetails[0];
      const active = { ...run, phase: 'running', outcome: '', result: '', followup_available: false };
      const skipped = { ...run, outcome: 'skipped', result: 'Overlap skipped this run.', followup_available: false };
      const emit = type => page.evaluate(type => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit(type), type);
      const path = '/api/bots/scout';
      const initial = fixture.holdRead(path);
      await page.evaluate(() => { location.hash = '#/bots/scout/runs/auto-retained/9'; });
      await initial.started;
      const pending = fixture.holdRead(path);
      await emit('automations_updated');
      initial.release({ value: { ...detail, runs: [active] } });
      await pending.started;
      await expect(bots.getByRole('heading', { name: 'Release report · run #9' })).toBeVisible();
      await expect(bots.getByRole('button', { name: 'Ask about this run' })).toBeHidden();
      await emit('automations_updated');
      pending.release({ value: { ...detail, runs: [active] } });
      await expect(bots.getByText(run.result)).toBeVisible();
      await expect(bots.getByRole('button', { name: 'Ask about this run' })).toBeVisible();
      const reconnect = fixture.holdRead(path);
      await emit('open');
      await reconnect.started;
      reconnect.release({ value: { ...detail, runs: [skipped] } });
      await expect(bots.getByText(skipped.result)).toBeVisible();
      await expect(bots.getByRole('button', { name: 'Ask about this run' })).toBeHidden();
      assert.deepEqual(fixture.mutations, []);
    }, fixtureOptions);
  });

  test('Bots: ticket updates preserve backlinks and saved actions refresh them', async t => {
    const linked = { ...fixtureOptions.records[0], status: 'open', archived_at: undefined };
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const original = page.getByRole('link', { name: 'Scout · Chat · turn 1' });
      await expect(original).toBeVisible();
      const emit = (type, data) => page.evaluate(({ type, data }) => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit(type, data), { type, data });
      const record = [...fixture.records.values()].find(record => record.id === linked.id);
      const { bot_actions, ...projection } = record;
      await emit('ticket_updated', projection);
      await expect(original).toBeVisible();
      record.bot_actions = [...bot_actions, { ...bot_actions[0], id: 'later', source: { thread_id: chat.id, turn: 2 } }];
      await emit('ticket_bot_actions_updated', { id: linked.id });
      await expect(page.getByRole('link', { name: 'Scout · Chat · turn 2' })).toBeVisible();
    }, { ...fixtureOptions, hash: '#/t/kon-linked', records: [linked] });
  });

  test('Bots: authorize the exact chat before mounting its composer or transcript', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const bots = page.locator('#bots-view');
      const composer = bots.getByRole('combobox', { name: 'Message the bot' });
      const transcript = bots.getByRole('region', { name: 'Bot chat transcript' });
      await routeTo(page, '#/bots/review/chats/bot-saved');
      await expect(bots.getByRole('alert')).toContainText('Assistant thread not found');
      await expect(composer).toHaveCount(0);
      await expect(transcript).toHaveCount(0);
      assert.ok(!fixture.requests.some(request => request.includes('/bot-saved/activity')));
      const held = fixture.holdRead('/api/bots/scout/threads/bot-saved');
      await page.evaluate(() => { location.hash = '#/bots/scout/chats/bot-saved'; });
      await held.started;
      try {
        await expect(composer).toHaveCount(0);
        await expect(transcript).toHaveCount(0);
      } finally { held.release(); }
      await expect(composer).toBeVisible();
      await expect(transcript).toContainText('Only Scout can see this transcript.');
      await page.reload();
      await ready(page);
      await expect(transcript).toContainText('Only Scout can see this transcript.');
      assert.ok(fixture.requests.every(request => !request.includes('/api/assistant/threads/bot-saved')));
      assert.deepEqual(fixture.mutations, []);
    }, fixtureOptions);
  });

  test('Bots: an automation attachment does not inherit an unattended grant', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const botID = page.getByLabel('Bot ID (optional)', { exact: true });
      const grant = page.getByRole('checkbox', { name: 'Allow unattended board changes' });
      await expect(grant).toBeDisabled();
      await botID.fill('scout');
      await expect(grant).toBeDisabled();
      await page.getByRole('button', { name: 'save changes', exact: true }).click();
      await expect(page).toHaveURL(/#\/automations\/auto-review$/);
      assert.equal(fixture.mutations.at(-1)?.body.definition.bot_id, 'scout');
      assert.equal(fixture.mutations.at(-1)?.body.definition.unattended, undefined);
      await routeTo(page, '#/automations/auto-review/edit');
      await expect(grant).not.toBeChecked();
      await grant.check();
      await page.getByRole('button', { name: 'save changes', exact: true }).click();
      await expect(page).toHaveURL(/#\/automations\/auto-review$/);
      assert.equal(fixture.mutations.at(-1)?.body.definition.unattended, true);
      await routeTo(page, '#/automations/auto-review/edit');
      await expect(grant).toBeChecked();
      await botID.fill('review');
      await expect(grant).toBeDisabled();
      await expect(grant).not.toBeChecked();
      await botID.clear();
      await expect(grant).toBeDisabled();
      await page.getByRole('button', { name: 'save changes', exact: true }).click();
      await expect(page).toHaveURL(/#\/automations\/auto-review$/);
      assert.equal(fixture.mutations.at(-1)?.body.definition.bot_id, undefined);
      assert.equal(fixture.mutations.at(-1)?.body.definition.unattended, undefined);
    }, { ...fixtureOptions, hash: '#/automations/auto-review/edit' });
  });

  test('Bots: edit and delete profiles, undo memory as a new revision', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      page.on('dialog', dialog => dialog.accept());
      const bots = page.locator('#bots-view');
      await bots.getByText('Revision 1', { exact: true }).click();
      await bots.getByRole('button', { name: 'Restore this revision' }).click();
      await expect(bots.getByText('Revision 3 · Current', { exact: true })).toBeVisible();
      assert.deepEqual(fixture.mutations.at(-1).body, { expected: 2, revision: 1 });
      await bots.getByRole('link', { name: 'All bots' }).click();
      await bots.getByRole('button', { name: 'New bot', exact: true }).click();
      await bots.getByLabel('Bot ID', { exact: true }).fill('scout');
      await bots.getByLabel('Name', { exact: true }).fill('Triage');
      await bots.getByLabel('Brief', { exact: true }).fill('Group new tickets by subject.');
      await bots.getByLabel('Agent', { exact: true }).selectOption('fixture-agent');
      await bots.getByRole('button', { name: 'Create bot', exact: true }).click();
      await expect(bots.getByRole('alert')).toContainText('That bot ID is already in use');
      await bots.getByLabel('Bot ID', { exact: true }).fill('triage');
      await bots.getByRole('button', { name: 'Create bot', exact: true }).click();
      assert.equal(fixture.mutations.at(-1).body.create_only, true);
      await expect(bots.getByRole('heading', { name: 'Triage', exact: true })).toBeVisible();
      await bots.getByRole('button', { name: 'Edit profile', exact: true }).click();
      await expect(bots.getByLabel('Bot ID', { exact: true })).not.toBeEditable();
      await bots.getByLabel('Name', { exact: true }).fill('Ticket triage');
      await bots.getByRole('button', { name: 'Save changes', exact: true }).click();
      await expect(bots.getByRole('heading', { name: 'Ticket triage', exact: true })).toBeVisible();
      await bots.getByRole('button', { name: 'Edit profile', exact: true }).click();
      await bots.getByRole('button', { name: 'Delete bot', exact: true }).click();
      await expect(page).toHaveURL(/#\/bots$/);
      await expect(bots.getByRole('link', { name: /Ticket triage/ })).toHaveCount(0);
    }, { ...fixtureOptions, hash: '#/bots/scout' });
  });
}
