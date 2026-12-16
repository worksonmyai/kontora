import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ready, routeTo, stamp, ticket } from './browser_fixture.mjs';

const scout = { id: 'scout', name: 'Scout', brief: 'Review releases and ask before filing tickets.', project: 'Fixture repository', agent: 'fixture-agent' };
const review = { ...scout, id: 'review', name: 'Reviewer' };
const run = { automation_id: 'auto-retained', n: 9, key: 'release-report', phase: 'terminal', outcome: 'complete',
  spec: { name: 'Release report' }, result: 'One release needs a follow-up.', followup_available: true,
  trigger: 'schedule', accepted_at: stamp, started_at: stamp, completed_at: '2026-10-01T10:01:00Z' };
const context = { automation_id: run.automation_id, run: run.n };
const question = { ...context, id: 'auto-retained:9', text: 'Which release should I check next?', answer: '', sent: false };
const answer = 'Check release 2.';
const openingMessage = 'Only Scout can see this transcript.';
const openingReply = 'I filed a ticket with the release notes.';
const botHash = '#/bots/scout';
const chatHash = `${botHash}/chat`;
const runHash = `${botHash}/runs/auto-retained/9`;
const chatAPI = '/api/bots/scout/chat';
const followupAPI = '/api/bots/scout/runs/auto-retained/9/followup';
const receipt = { id: 'receipt', action: 'ticket.create', outcome: 'committed', ticket_id: 'kon-linked', source: { turn: 1 }, at: stamp };
const linkedTitle = 'Ticket filed by Scout';
const fixtureOptions = {
  assistantConfig: { enabled: false, hint: 'Not configured' },
  botDetails: [{ profile: scout, runs: [run], questions: [question], memory: [
    { revision: 1, text: 'Check the release notes.', source: { turn: 1 }, at: stamp },
    { revision: 2, text: 'Check the release notes and changelog.', source: context, at: stamp },
  ], receipts: [receipt] }, { profile: review }],
  botChats: { scout: { id: 'bot-fixture-scout', purpose: 'bot', title: 'Scout', agent: scout.agent, autonomy: 'ask',
    turns: 1, writes: 1, running: false, created_at: '2026-09-30T10:00:00Z', updated_at: '2026-09-30T10:00:01Z',
    messages: [{ n: 1, text: openingMessage, at: '2026-09-30T10:00:00Z' }],
    events: [{ kind: 'text', time: '2026-09-30T10:00:01Z', text: openingReply }] } },
  records: [ticket('kon-linked', linkedTitle, { status: 'done', archived_at: stamp,
    bot_actions: [{ ...receipt, bot_id: scout.id, name: scout.name }] })],
};

const destination = (scope, hash) => scope.getByRole('link').and(scope.locator(`a[href="${hash}"]`));
const emit = (page, type, data = {}) => page.evaluate(({ type, data }) =>
  window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit(type, data), { type, data });

export function registerBotsTests(test, withPage) {
  test('Bot reply preview formats inline code and keeps other markup as text', async t => {
    await withPage(t, 1280, 'dark', async page => {
      await routeTo(page, botHash);
      const preview = page.getByRole('link', { name: 'Open bot conversation' });
      await expect(preview.locator('code')).toHaveText('internal/web');
      await expect(preview).toContainText('Read internal/web and <em>the log</em>.');
      await expect(preview.locator('em')).toHaveCount(0);
      await expect(preview.getByRole('link')).toHaveCount(0);
    }, {
      ...fixtureOptions,
      botChats: { scout: { ...fixtureOptions.botChats.scout,
        events: [{ kind: 'text', time: stamp, text: 'Read `internal/web` and <em>the log</em>.' }],
      } },
    });
  });

  for (const width of [390, 1280]) {
    test(`Bots ${width}: save an answer, send it in one chat, and follow retained run and ticket links`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const botsNav = page.getByRole('button', { name: /^Bots(?:, \d+)?$/ });
        const moreNav = page.locator('.mobile-bottom-nav').getByRole('button', { name: 'More', exact: true });
        const showSidebar = page.getByRole('button', { name: 'Show sidebar', exact: true });
        const revealBadge = async () => {
          if (width !== 390 && await showSidebar.isVisible()) await showSidebar.click();
        };
        await revealBadge();
        const badgeNav = width === 390 ? moreNav : botsNav;
        await expect(badgeNav).toHaveAttribute('aria-description', /^1 open (?:bot )?question$/);
        if (width === 390) await moreNav.click();
        await botsNav.click();
        const bots = page.locator('#bots-view');
        const scoutCard = destination(bots, botHash);
        await expect(scoutCard).toContainText(/1 chat turn/i);
        await expect(scoutCard).toContainText(/1 question/i);
        const filter = bots.getByPlaceholder('Filter by name, ID, agent or project');
        await filter.fill('reviewer');
        await expect(destination(bots, '#/bots/review')).toBeVisible();
        await expect(scoutCard).toBeHidden();
        await filter.clear();
        await scoutCard.click();
        await expect(bots.getByRole('heading', { name: 'Scout', exact: true })).toBeVisible();
        await expect(bots.getByRole('heading', { name: /^needs you\b/i })).toBeVisible();
        await expect(bots.getByRole('heading', { name: /^chat\b/i })).toBeVisible();
        await expect(bots.getByText(openingReply, { exact: true })).toBeVisible();
        assert.deepEqual(fixture.mutations, [], 'Opening the Bots page must not start work');

        await bots.getByRole('button', { name: 'Answer', exact: true }).click();
        await bots.getByLabel('Your answer').fill(answer);
        await bots.getByRole('button', { name: 'Save answer and open chat', exact: true }).click();
        const composer = bots.getByRole('combobox', { name: 'Message the bot' });
        const transcript = bots.getByRole('region', { name: 'Bot chat transcript' });
        const send = bots.getByRole('button', { name: 'Send', exact: true });
        await expect(page).toHaveURL(url => url.hash === chatHash);
        await expect(composer).toHaveValue(answer);
        await expect(bots.getByText(/^your saved answer\b/i)).toBeVisible();
        await expect(transcript).toContainText(openingMessage);
        await expect(transcript.getByText(answer, { exact: true })).toHaveCount(0);
        assert.deepEqual(fixture.mutations, [{ method: 'POST', path: followupAPI, body: { answer } }]);
        await page.reload();
        await ready(page);
        await expect(transcript).toContainText(openingMessage);
        assert.deepEqual(fixture.mutations.map(({ path }) => path), [followupAPI]);
        await bots.getByRole('link', { name: 'Scout', exact: true }).click();
        await bots.getByText('answered · 1', { exact: true }).click();
        const answerCard = bots.locator('article.bot-question').filter({ hasText: question.text });
        await expect(answerCard.getByText('saved, not sent', { exact: true })).toBeVisible();
        await revealBadge();
        await expect(badgeNav).toHaveAttribute('aria-description', /^1 open (?:bot )?question$/);
        await answerCard.getByRole('button', { name: 'Open saved answer', exact: true }).click();
        await expect(composer).toHaveValue(answer);
        assert.deepEqual(fixture.mutations.map(({ path }) => path), [followupAPI, followupAPI]);

        fixture.behavior.assistantMessageFailure = 'Try sending this answer again.';
        await send.click();
        await expect(bots.getByRole('alert').filter({ hasText: 'Try sending this answer again.' })).toBeVisible();
        await expect(composer).toHaveValue(answer);
        const original = fixture.mutations.at(-1);
        assert.equal(original.path, `${chatAPI}/messages`);
        assert.equal(original.body.text, answer);
        assert.deepEqual(original.body.context, context);
        assert.equal(original.body.question, question.id);
        assert.ok(original.body.submission_id);
        fixture.behavior.assistantMessageFailure = null;
        fixture.behavior.botLostMessageAck = true;
        await send.click();
        await expect(transcript.getByText('Recorded reply to turn 2.', { exact: true })).toBeVisible();
        await expect(composer).toHaveValue('');
        assert.deepEqual(fixture.mutations.at(-1), original, 'Retry must use the same submission ID and run context');
        const contextCard = destination(transcript, runHash);
        await expect(contextCard).toContainText('Release report');
        await expect(contextCard).toContainText('answering its question');
        await expect(transcript.getByText(answer, { exact: true })).toHaveCount(1);
        await emit(page, 'automations_updated');
        await expect(badgeNav).not.toHaveAttribute('aria-description', /open (?:bot )?question/);

        await composer.fill(answer);
        await send.click();
        await expect(transcript.getByText('Recorded reply to turn 3.', { exact: true })).toBeVisible();
        await expect(composer).toHaveValue('');
        const next = fixture.mutations.at(-1);
        assert.equal(next.path, `${chatAPI}/messages`);
        assert.equal(next.body.text, answer);
        assert.notEqual(next.body.submission_id, original.body.submission_id);
        assert.equal(next.body.context, undefined);
        assert.equal(next.body.question, undefined);
        assert.deepEqual(fixture.mutations.map(({ path }) => path), [followupAPI, followupAPI, ...Array(3).fill(`${chatAPI}/messages`)]);
        await expect(page).toHaveURL(url => url.hash === chatHash);
        await expect(contextCard).toHaveCount(1);
        await expect(transcript.getByText(answer, { exact: true })).toHaveCount(2);
        const rail = bots.getByRole('complementary', { name: 'In this chat' });
        if (width === 390) {
          await expect(rail).toBeHidden();
          await expect(composer).toBeInViewport();
          assert.ok(await bots.evaluate(view => view.scrollWidth <= view.clientWidth), 'Bot chat must fit the phone viewport');
        } else await expect(rail).toBeVisible();

        await contextCard.click();
        await expect(page).toHaveURL(url => url.hash === runHash);
        await expect(bots.getByRole('heading', { name: 'Release report · run #9' })).toBeVisible();
        await page.reload();
        await ready(page);
        await expect(bots.getByText(/^retained run$/i)).toBeVisible();
        await expect(bots.getByText(run.result, { exact: true })).toBeVisible();
        const log = `/api/automations/${run.automation_id}/runs/${run.n}/log?raw=1`;
        await expect(bots.getByRole('link', { name: 'View run log', exact: true })).toHaveAttribute('href', log);
        const raw = await page.evaluate(async path => (await fetch(path)).text(), log);
        assert.match(raw, /automation auto-retained · run #9/);

        const mutationCount = fixture.mutations.length;
        await bots.getByRole('button', { name: 'Ask about this run' }).click();
        await expect(page).toHaveURL(url => url.hash === chatHash);
        await expect(composer).toHaveValue('What did this run find, and what should we do next?');
        await expect(transcript).toContainText(openingMessage);
        assert.deepEqual(fixture.mutations.slice(mutationCount), [{ method: 'POST', path: followupAPI, body: { answer: '' } }]);
        await bots.getByRole('link', { name: 'Scout', exact: true }).click();
        await expect(page).toHaveURL(url => url.hash === botHash);
        await bots.getByText('answered · 1', { exact: true }).click();
        await expect(answerCard.getByText(answer, { exact: true })).toBeVisible();
        await expect(answerCard.getByText('sent', { exact: true })).toBeVisible();
        const answerTurn = destination(answerCard, `${chatHash}?turn=2`);
        await expect(answerTurn).toContainText(/chat · turn 2/i);
        await answerTurn.click();
        await expect(page).toHaveURL(url => url.hash === `${chatHash}?turn=2`);
        const turn2 = transcript.locator('[data-bot-turn="2"]');
        await expect(turn2).toContainText(answer);
        await expect(turn2).toHaveClass(/\bis-highlighted\b/);
        await expect(turn2).toBeInViewport();

        await bots.getByRole('link', { name: 'Scout', exact: true }).click();
        await bots.getByRole('link', { name: /^board actions\b/i }).click();
        await expect(page).toHaveURL(url => url.hash === `${botHash}?tab=actions`);
        await expect(destination(bots, `${chatHash}?turn=1`)).toHaveText(/chat · turn 1/i);
        const queries = fixture.boardQueries.length;
        const lookup = fixture.holdDetail('primary', 'kon-linked');
        await bots.getByRole('link', { name: 'kon-linked', exact: true }).click();
        await lookup.started;
        try {
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).scopedBoardSignature()), '',
            'Do not query the board while resolving the ticket destination');
        } finally { lookup.release(); }
        await expect(page).toHaveURL(/#\/archive\/t\/kon-linked$/);
        assert.equal(fixture.boardQueries.length, queries);
        await page.reload();
        await ready(page);
        await expect(page.getByText(linkedTitle, { exact: true }).filter({ visible: true }).first()).toBeVisible();
        const backlink = destination(page, `${chatHash}?turn=1`).first();
        await expect(backlink).toHaveText(/chat · turn 1/i);
        await backlink.click();
        await expect(page).toHaveURL(url => url.hash === `${chatHash}?turn=1`);
        const turn1 = transcript.locator('[data-bot-turn="1"]');
        await expect(turn1).toContainText(openingMessage);
        await expect(turn1).toHaveClass(/\bis-highlighted\b/);
        await expect(turn1).toBeInViewport();
        await expect(contextCard).toContainText('Release report');
      }, fixtureOptions);
    });
  }

  test('Bots: refresh an open run after updates during reads and after reconnect', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const bots = page.locator('#bots-view');
      const detail = { ...fixtureOptions.botDetails[0], automations: [], chat: { turns: 1, writes: 1, running: false } };
      const active = { ...run, phase: 'running', outcome: '', result: '', followup_available: false };
      const skipped = { ...run, outcome: 'skipped', result: 'Overlap skipped this run.', followup_available: false };
      const path = '/api/bots/scout';
      const initial = fixture.holdRead(path);
      await page.evaluate(hash => { location.hash = hash; }, runHash);
      await initial.started;
      const pending = fixture.holdRead(path);
      await emit(page, 'automations_updated');
      initial.release({ value: { ...detail, runs: [active] } });
      await pending.started;
      await expect(bots.getByRole('heading', { name: 'Release report · run #9' })).toBeVisible();
      await expect(bots.getByRole('button', { name: 'Ask about this run' })).toBeHidden();
      await emit(page, 'automations_updated');
      pending.release({ value: { ...detail, runs: [active] } });
      await expect(bots.getByText(run.result, { exact: true })).toBeVisible();
      await expect(bots.getByRole('button', { name: 'Ask about this run' })).toBeVisible();
      const reconnect = fixture.holdRead(path);
      await emit(page, 'open');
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
      const actions = page.getByRole('region', { name: 'Bot actions', exact: true });
      const original = destination(actions, `${chatHash}?turn=1`);
      await expect(original).toHaveText('chat · turn 1');
      await expect(destination(actions, `${botHash}?tab=actions`)).toHaveText('Scout');
      const record = [...fixture.records.values()].find(record => record.id === linked.id);
      const { bot_actions, ...projection } = record;
      await emit(page, 'ticket_updated', projection);
      await expect(original).toBeVisible();
      record.bot_actions = [...bot_actions, { ...bot_actions[0], id: 'later', action: 'ticket.update', source: context }];
      await emit(page, 'ticket_bot_actions_updated', { id: linked.id });
      const retained = destination(actions, runHash);
      await expect(retained).toBeVisible();
      await retained.click();
      await expect(page).toHaveURL(url => url.hash === runHash);
    }, { ...fixtureOptions, hash: '#/t/kon-linked', records: [linked] });
  });

  test('Bots: load the scoped chat before mounting its composer or transcript', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const bots = page.locator('#bots-view');
      const composer = bots.getByRole('combobox', { name: 'Message the bot' });
      const transcript = bots.getByRole('region', { name: 'Bot chat transcript' });
      await routeTo(page, '#/bots/missing/chat');
      await expect(bots.getByRole('alert')).toContainText('Bot not found');
      await expect(composer).toHaveCount(0);
      await expect(transcript).toHaveCount(0);
      assert.ok(!fixture.requests.some(request => /\/bots\/missing\/chat\/(activity|stream)$/.test(request)));
      const held = fixture.holdRead(chatAPI);
      await page.evaluate(hash => { location.hash = hash; }, chatHash);
      await held.started;
      try {
        await expect(composer).toHaveCount(0);
        await expect(transcript).toHaveCount(0);
        assert.ok(!fixture.requests.includes(`GET ${chatAPI}/activity`));
      } finally { held.release(); }
      await expect(composer).toBeVisible();
      await expect(transcript).toContainText(openingMessage);
      await routeTo(page, '#/bots/review/chat');
      await expect(composer).toBeVisible();
      await expect(transcript).not.toContainText(openingMessage);
      await routeTo(page, chatHash);
      await page.reload();
      await ready(page);
      await expect(transcript).toContainText(openingMessage);
      assert.ok(fixture.requests.every(request => !request.includes('/api/assistant/threads/bot-fixture-')));
      assert.deepEqual(fixture.mutations, []);
    }, fixtureOptions);
  });

  test('Bots: switching an automation to another bot revokes the unattended grant', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const picker = page.getByRole('radiogroup', { name: 'Bot', exact: true });
      const choose = name => picker.getByRole('radio', { name, exact: true });
      const grant = page.getByRole('switch', { name: 'Allow unattended board changes', exact: true });
      const save = async () => {
        await page.getByRole('button', { name: 'Save changes', exact: true }).click();
        await expect(page).toHaveURL(/#\/automations\/auto-review$/);
        return fixture.mutations.at(-1).body.definition;
      };
      const edit = () => routeTo(page, '#/automations/auto-review/edit');
      await expect(grant).toBeDisabled();
      await choose('Scout').click();
      await expect(grant).toBeDisabled();
      let definition = await save();
      assert.equal(definition.bot_id, 'scout');
      assert.equal(definition.unattended, undefined);
      await edit();
      await expect(grant).not.toBeChecked();
      await grant.click();
      assert.equal((await save()).unattended, true);
      await edit();
      await expect(grant).toBeChecked();
      await choose('Reviewer').click();
      await expect(grant).toBeDisabled();
      await expect(grant).not.toBeChecked();
      definition = await save();
      assert.equal(definition.bot_id, 'review');
      assert.equal(definition.unattended, undefined);
      await edit();
      await expect(grant).toBeEnabled();
      await expect(grant).not.toBeChecked();
      await choose('No bot').click();
      await expect(grant).toBeDisabled();
      definition = await save();
      assert.equal(definition.bot_id, undefined);
      assert.equal(definition.unattended, undefined);
    }, { ...fixtureOptions, hash: '#/automations/auto-review/edit' });
  });

  test('Bots: restore memory as a new revision and confirm profile deletion inline', async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      const dialogs = [];
      page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
      const bots = page.locator('#bots-view');
      await bots.getByText('r1', { exact: true }).click();
      await expect(page).toHaveURL(url => url.hash === `${botHash}?tab=memory&revision=1`);
      await expect(destination(bots, `${chatHash}?turn=1`)).toHaveText(/chat · turn 1/i);
      await bots.getByRole('button', { name: 'Restore as revision 3', exact: true }).click();
      await expect(page).toHaveURL(url => url.hash === `${botHash}?tab=memory&revision=3`);
      await expect(bots.getByText(/^revision 3\s*·\s*current$/i)).toBeVisible();
      await expect(bots.getByText('r1', { exact: true })).toBeVisible();
      await bots.getByRole('button', { name: 'full text', exact: true }).click();
      await expect(bots.getByText('Check the release notes.', { exact: true })).toBeVisible();
      assert.deepEqual(fixture.mutations.at(-1), { method: 'POST', path: '/api/bots/scout/memory/undo', body: { expected: 2, revision: 1 } });
      await routeTo(page, '#/bots');
      await bots.getByRole('link', { name: 'New bot', exact: true }).click();
      await expect(page).toHaveURL(/#\/bots\/new$/);
      const botID = bots.getByLabel(/^Bot ID\b/i);
      await botID.fill('scout');
      await bots.getByLabel(/^Name\b/i).fill('Triage');
      await bots.getByLabel(/^Brief\b/i).fill('Group new tickets by subject.');
      await bots.getByRole('group', { name: 'Agent', exact: true }).getByText('fixture-agent', { exact: true }).click();
      const create = bots.getByRole('button', { name: /^create bot$/i });
      await create.click();
      await expect(bots.getByRole('alert')).toContainText('That bot ID is already in use');
      await botID.fill('triage');
      await create.click();
      await expect(page).toHaveURL(/#\/bots\/triage$/);
      assert.equal(fixture.mutations.at(-1).body.create_only, true);
      await expect(bots.getByRole('heading', { name: 'Triage', exact: true })).toBeVisible();
      const edit = bots.getByRole('link', { name: 'Edit profile', exact: true });
      await edit.click();
      await expect(page).toHaveURL(/#\/bots\/triage\/edit$/);
      await expect(botID).not.toBeEditable();
      await bots.getByLabel(/^Name\b/i).fill('Ticket triage');
      await bots.getByRole('button', { name: /^Save changes$/i }).click();
      await expect(bots.getByRole('heading', { name: 'Ticket triage', exact: true })).toBeVisible();
      await edit.click();
      const remove = bots.getByRole('button', { name: 'Delete bot', exact: true });
      const confirm = bots.getByRole('button', { name: 'Delete triage', exact: true });
      const count = fixture.mutations.length;
      await remove.click();
      await expect(confirm).toBeVisible();
      assert.equal(fixture.mutations.length, count);
      await bots.getByRole('button', { name: 'Keep', exact: true }).click();
      await expect(confirm).toBeHidden();
      assert.equal(fixture.mutations.length, count);
      await remove.click();
      await confirm.click();
      await expect(page).toHaveURL(/#\/bots$/);
      assert.deepEqual(fixture.mutations.slice(count), [{ method: 'DELETE', path: '/api/bots/triage' }]);
      await expect(destination(bots, '#/bots/triage')).toHaveCount(0);
      assert.deepEqual(dialogs, []);
    }, { ...fixtureOptions, hash: '#/bots/scout?tab=memory' });
  });
}
