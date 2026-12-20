import assert from 'node:assert/strict';
import { expect } from 'playwright/test';
import { ready, routeTo, stamp } from './browser_fixture.mjs';

const assistantID = 'k0123456789abcdef';
const assistantAPI = `/api/assistant/threads/${assistantID}`;
const scoutAPI = '/api/bots/scout/chat';
const reply = (text, minute) => ({ kind: 'text', text, time: new Date(Date.parse(stamp) + minute * 60_000).toISOString() });
const bot = (id, name) => ({ id, name, agent: 'fixture-agent', brief: 'Check the release notes.', project: 'Fixture repository' });
const scout = bot('scout', 'Scout');
const captain = bot('release', 'Release Captain');
const scoutRead = 'Previously read by Scout.';
const scoutUnread = 'First unread from Scout.';
const captainReply = 'Release Captain has a separate chat.';
const releaseQuestion = 'Should we publish the release?';
const scoutCursor = 'scout-snapshot-23';
const releaseCursor = 'release-snapshot-4';
const assistantCursor = 'assistant-snapshot-1';

function chatOptions() {
  const events = [reply(scoutRead, 1), reply(scoutUnread, 2),
    ...Array.from({ length: 22 }, (_, i) => reply(`Scout update ${i + 1}.`, i + 3))];
  const chat = (profile, events, readState) => ({ id: `thread-${profile.id}`, purpose: 'bot', title: profile.name,
    agent: profile.agent, autonomy: 'ask', running: false, writes: 0, turns: 1, created_at: stamp, updated_at: events.at(-1).time,
    messages: [{ n: 1, text: `Hello ${profile.name}.`, at: stamp }], events, ...readState });
  return {
    savedThread: assistantID, preserveChatStorage: true,
    assistantThreads: [{ id: assistantID, title: 'Board notes', agent: 'fixture-agent', autonomy: 'ask', running: false, turns: 1,
      messages: [{ n: 1, text: 'What is on the board?', at: stamp }], events: [reply('The board is ready.', 1)] }],
    // Deliberately non-alphabetical order and different unread counts.
    botDetails: [{ profile: scout }, { profile: captain }],
    botChats: {
      scout: chat(scout, events, { unread: events.length - 1, first_unread: 'e1', read_through: scoutCursor }),
      release: chat(captain, [reply(captainReply, 1)], {
        unread: 1, first_unread: 'rrelease-check:4', read_through: releaseCursor,
        runs: [{ automation_id: 'release-check', n: 4, name: 'Release checklist', question: releaseQuestion, at: reply('', 2).time }],
      }),
    },
  };
}

const pane = page => page.locator('#assistant-pane');
const launcher = page => page.locator('#assistant-launcher');
const collapse = page => page.locator('#assistant-collapse');
const botThread = page => page.locator('#floating-bot-assistant-thread');
const chatButton = (page, name) => pane(page).getByRole('button', { name, exact: true });
const botInput = page => pane(page).getByRole('combobox', { name: 'Message the bot' });
const readWrites = fixture => fixture.mutations.filter(({ method, path }) => method === 'PATCH' && path.endsWith('/read'));
const read = (path, read_through) => ({ method: 'PATCH', path: `${path}/read`, body: { read_through } });
const emit = (page, type) => page.evaluate(type => {
  window.__fixtureSSE.findLast(stream => stream.url === '/api/events' && !stream.closed).emit(type);
}, type);

async function checkDivider(thread, count, previous, firstUnread) {
  const label = `${count} new`;
  await expect(thread.getByText(label, { exact: true })).toBeInViewport();
  await expect(thread.getByText(firstUnread, { exact: true })).toBeVisible();
  const text = await thread.textContent();
  const index = text.indexOf(label);
  assert.ok(index >= 0 && text.indexOf(firstUnread) > index, 'The first unread row follows the divider');
  if (previous) assert.ok(text.indexOf(previous) >= 0 && text.indexOf(previous) < index, 'Previously read text stays above the divider');
}

export function registerFloatingChatTests(test, withPage) {
  test('Floating chat rail loads bots lazily and marks the displayed unread cursor', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await expect(launcher(page)).toHaveAccessibleName('Open chat, 24 unread');
      await expect(launcher(page)).toHaveText('24');
      await launcher(page).click();
      const assistant = chatButton(page, 'Assistant');
      const scoutButton = chatButton(page, 'Scout, 23 unread');
      const captainButton = chatButton(page, 'Release Captain, 1 unread');
      const railItems = pane(page).getByRole('button', { name: /^(Assistant|Scout|Release Captain)(, \d+ unread)?$/ });
      await expect(railItems).toHaveCount(3);
      assert.deepEqual(await railItems.evaluateAll(buttons => buttons.map(button => button.title)), ['Assistant', 'Scout', 'Release Captain']);
      await expect(assistant).toHaveAttribute('aria-pressed', 'true');
      await expect(scoutButton).toHaveAttribute('aria-pressed', 'false');
      await expect(captainButton).toBeVisible();
      assert.ok(!fixture.requests.some(request => /^GET \/api\/bots\//.test(request)), 'The rail does not fetch unselected bot chats');
      assert.deepEqual(readWrites(fixture), []);

      await scoutButton.click();
      await expect(botInput(page)).toBeFocused();
      await expect(botInput(page)).toHaveAttribute('placeholder', 'Message Scout…');
      await expect(pane(page).locator('#assistant-thread')).toHaveCount(0);
      await expect(pane(page).getByRole('complementary', { name: 'In this chat' })).toHaveCount(0);
      await checkDivider(botThread(page), 23, scoutRead, scoutUnread);
      await expect.poll(() => readWrites(fixture)).toEqual([read(scoutAPI, scoutCursor)]);
      await expect(chatButton(page, 'Scout')).toHaveAttribute('aria-pressed', 'true');
      assert.ok(fixture.requests.includes('GET /api/bots/scout'));
      assert.ok(fixture.requests.includes(`GET ${scoutAPI}`));
      assert.ok(!fixture.requests.some(request => request.startsWith('GET /api/bots/release')));

      await captainButton.click();
      await expect(botInput(page)).toBeFocused();
      await checkDivider(botThread(page), 1, captainReply, releaseQuestion);
      await expect(botThread(page).getByRole('link', { name: /Release checklist/ }))
        .toHaveAttribute('href', '#/bots/release/runs/release-check/4');
      await expect.poll(() => readWrites(fixture)).toEqual([read(scoutAPI, scoutCursor), read('/api/bots/release/chat', releaseCursor)]);
      await expect(botThread(page)).not.toContainText(scoutUnread);
      await botInput(page).fill('Please check the changelog.');
      await botInput(page).press('Shift+Enter');
      await expect(botInput(page)).toHaveValue('Please check the changelog.\n');
      assert.equal(fixture.mutations.length, 2);
      await botInput(page).press('Enter');
      await expect(botThread(page).getByText('Recorded reply to turn 2.', { exact: true })).toBeVisible();
      await expect(botThread(page).getByText('1 new', { exact: true })).toHaveCount(0);
      assert.equal(fixture.mutations.at(-1).path, '/api/bots/release/chat/messages');
      await chatButton(page, 'Scout').click();
      await expect(botThread(page).getByText(scoutUnread, { exact: true })).toBeVisible();
      await expect(botThread(page).getByText(/^\d+ new$/)).toHaveCount(0);
      await collapse(page).click();
      await expect(launcher(page)).toHaveAccessibleName('Open chat');
      await expect(launcher(page)).toHaveText('');
      assert.equal(readWrites(fixture).length, 2, 'Revisiting a read chat must not mark it again');
    }, chatOptions());
  });

  test('Floating chat collapsed badge follows SSE list updates without reading hidden conversations', async t => {
    const options = chatOptions();
    Object.assign(options.assistantThreads[0], { unread: 1, first_unread: 'e0', read_through: assistantCursor });
    // Automation work is not chat work; the launcher uses chat_running from the bot list.
    options.botDetails[1].runs = [{ automation_id: 'release-check', n: 5, phase: 'running' }];
    await withPage(t, 1280, 'light', async (page, fixture) => {
      await expect(launcher(page)).toHaveAccessibleName('Open chat, 25 unread');
      await expect(launcher(page)).toHaveText('25');
      await expect(launcher(page)).not.toHaveAccessibleDescription('A chat is working');
      const scoutChat = fixture.botChats.get('scout');
      scoutChat.events.push(reply('Scout just checked another release.', 30));
      scoutChat.unread++;
      scoutChat.read_through = 'scout-snapshot-24';
      scoutChat.running = true;
      await emit(page, 'assistant_chat_updated');
      await expect(launcher(page)).toHaveAccessibleName('Open chat, 26 unread');
      await expect(launcher(page)).toHaveText('26');
      await expect(launcher(page)).toHaveAccessibleDescription('A chat is working');
      await expect(pane(page)).toBeHidden();
      assert.deepEqual(readWrites(fixture), []);

      const captainChat = fixture.botChats.get('release');
      captainChat.unread = 100;
      await emit(page, 'automations_updated');
      await expect(launcher(page)).toHaveAccessibleName('Open chat, 125 unread');
      await expect(launcher(page)).toHaveText('99+');
      captainChat.unread = 1;
      scoutChat.running = false;
      await emit(page, 'assistant_chat_updated');
      await expect(launcher(page)).toHaveText('26');
      await expect(launcher(page)).not.toHaveAccessibleDescription('A chat is working');

      await launcher(page).click();
      await checkDivider(page.locator('#assistant-thread'), 1, null, 'The board is ready.');
      await expect.poll(() => readWrites(fixture)).toEqual([read(assistantAPI, assistantCursor)]);
      await expect(chatButton(page, 'Scout, 24 unread')).toBeVisible();
      await expect(chatButton(page, 'Release Captain, 1 unread')).toBeVisible();
      await collapse(page).click();
      await expect(launcher(page)).toHaveAccessibleName('Open chat, 25 unread');
    }, options);
  });

  test('Floating chat selection survives reload and shares its conversation with the full bot route', async t => {
    const options = chatOptions();
    Object.assign(options.botChats.scout, { unread: 0, first_unread: undefined, read_through: undefined });
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await launcher(page).click();
      await chatButton(page, 'Scout').click();
      await expect(botThread(page)).toContainText(scoutUnread);
      await expect.poll(() => page.evaluate(() => localStorage.getItem('kontora-chat-bot'))).toBe('scout');
      await page.reload();
      await ready(page);
      await expect(pane(page)).toBeVisible();
      await expect(chatButton(page, 'Scout')).toHaveAttribute('aria-pressed', 'true');
      await expect(botThread(page)).toContainText(scoutUnread);
      await expect(botThread(page)).not.toContainText(captainReply);
      const full = pane(page).getByRole('link', { name: 'Open full chat', exact: true });
      await expect(full).toHaveAttribute('href', '#/bots/scout/chat');
      await full.click();
      await expect(page).toHaveURL(url => url.hash === '#/bots/scout/chat');
      const fullPage = page.locator('#bots-view');
      await expect(fullPage.getByRole('region', { name: 'Bot chat transcript' })).toContainText(scoutUnread);
      await expect(fullPage.getByRole('complementary', { name: 'In this chat' })).toBeVisible();
      await expect(botThread(page)).toHaveCount(0);
      await expect(pane(page)).toBeHidden();
      await expect(launcher(page)).toBeHidden();
      await page.keyboard.press('ControlOrMeta+j');
      await expect(pane(page)).toBeHidden();
      const composer = fullPage.getByRole('combobox', { name: 'Message the bot' });
      await composer.fill('Check the next release in the full chat.');
      await composer.press('Enter');
      await expect(fullPage.getByText('Recorded reply to turn 2.', { exact: true })).toBeVisible();
      assert.equal(fixture.mutations.at(-1).path, `${scoutAPI}/messages`);
      await routeTo(page, '#/');
      await expect(pane(page)).toBeVisible();
      await expect(chatButton(page, 'Scout')).toHaveAttribute('aria-pressed', 'true');
      await expect(botThread(page)).toContainText('Recorded reply to turn 2.');
      await chatButton(page, 'Assistant').click();
      await expect(page.locator('#assistant-thread')).toContainText('The board is ready.');
      await expect(botThread(page)).toHaveCount(0);
      assert.equal(await page.evaluate(() => localStorage.getItem('kontora-chat-bot')), '');
    }, options);
  });

  test('Floating chat launcher and collapse are keyboard operable without shifting the board', async t => {
    await withPage(t, 1280, 'light', async page => {
      const launch = launcher(page);
      await expect(launch).toHaveAccessibleName('Open chat');
      await expect(launch).toHaveText('');
      assert.equal(await launch.evaluate(el => getComputedStyle(el).position), 'fixed');
      assert.deepEqual(await launch.boundingBox(), { x: 1208, y: 828, width: 52, height: 52 });
      const board = page.locator('#board-cols');
      await expect(board).toBeVisible();
      const closed = await board.boundingBox();
      await launch.press('Space');
      await expect(pane(page)).toBeVisible();
      await expect(launch).toBeHidden();
      assert.equal(await pane(page).evaluate(el => getComputedStyle(el).position), 'fixed');
      assert.deepEqual(await pane(page).boundingBox(), { x: 812, y: 240, width: 448, height: 640 });
      assert.deepEqual(await board.boundingBox(), closed);
      await collapse(page).press('Enter');
      await expect(pane(page)).toBeHidden();
      await expect(launch).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(pane(page)).toBeVisible();
      await page.keyboard.press('ControlOrMeta+j');
      await expect(pane(page)).toBeHidden();
      const trigger = page.locator('#assistant-trigger');
      await expect(trigger).toHaveAttribute('aria-expanded', 'false');
      await trigger.press('Enter');
      await expect(trigger).toHaveAttribute('aria-expanded', 'true');
      await expect(pane(page)).toBeVisible();
      assert.deepEqual(await board.boundingBox(), closed);
    });
  });

  test('Floating chat header drag clamps, persists on release, and survives reload', async t => {
    await withPage(t, 1280, 'dark', async page => {
      const surface = pane(page);
      await launcher(page).click();
      await expect(surface).toBeVisible();
      const position = () => surface.evaluate(el => {
        const box = el.getBoundingClientRect();
        return { right: innerWidth - box.right, bottom: innerHeight - box.bottom, width: box.width };
      });
      const stored = () => page.evaluate(() => localStorage.getItem('kontora-chat-position'));
      const start = await surface.locator('header').boundingBox();
      const x = start.x + 24, y = start.y + start.height / 2;
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x - 110, y - 70, { steps: 4 });
      await expect.poll(position).toEqual({ right: 130, bottom: 90, width: 448 });
      assert.equal(await stored(), null, 'Pointer movement must not write storage');
      await page.mouse.up();
      assert.deepEqual(JSON.parse(await stored()), { right: 130, bottom: 90 });
      await page.reload();
      await ready(page);
      await expect(surface).toBeVisible();
      await expect.poll(position).toEqual({ right: 130, bottom: 90, width: 448 });

      const next = await surface.locator('header').boundingBox();
      await page.mouse.move(next.x + 24, next.y + next.height / 2);
      await page.mouse.down();
      await page.mouse.move(0, 0, { steps: 4 });
      await page.mouse.up();
      await expect.poll(async () => (await position()).right).toBe(824);
      await expect(surface.locator('header')).toBeInViewport();
      await page.setViewportSize({ width: 800, height: 480 });
      await expect.poll(async () => (await position()).right).toBe(344);
      await expect(surface.locator('header')).toBeInViewport();
      assert.equal((await surface.boundingBox()).height, 396);
      assert.equal(JSON.parse(await stored()).right, 824, 'A constrained viewport does not rewrite the saved drag');
      await page.setViewportSize({ width: 1280, height: 900 });
      await expect.poll(async () => (await position()).right).toBe(824);

      const saved = await stored();
      const handle = await surface.locator('header').boundingBox();
      await page.mouse.move(handle.x + 24, handle.y + 24);
      await page.mouse.down();
      await page.mouse.move(handle.x + 124, handle.y + 24);
      await expect.poll(async () => (await position()).right).toBe(724);
      assert.equal(await stored(), saved);
      await page.setViewportSize({ width: 390, height: 900 });
      await expect(surface).toBeHidden();
      await page.mouse.up();
      await page.setViewportSize({ width: 1280, height: 900 });
      await expect(surface).toBeVisible();
      await expect.poll(async () => (await position()).right).toBe(824);
      assert.equal(await stored(), saved, 'Responsive removal discards an interrupted drag');
    }, { preserveChatStorage: true });
  });

  test('Floating chat launcher drag persists, keeps small movements as clicks, and shares its corner with the window', async t => {
    await withPage(t, 1280, 'dark', async page => {
      const offsets = locator => locator.evaluate(el => {
        const box = el.getBoundingClientRect();
        return { right: innerWidth - box.right, bottom: innerHeight - box.bottom };
      });
      const stored = () => page.evaluate(() => localStorage.getItem('kontora-chat-position'));
      const frames = () => page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      const drag = async (x, y, dx, dy, steps = 4) => {
        await page.mouse.move(x, y);
        await page.mouse.down();
        await page.mouse.move(x + dx, y + dy, { steps });
        await page.mouse.up();
        await frames();
      };
      const dragLauncher = async (dx, dy, steps) => {
        const box = await launcher(page).boundingBox();
        await drag(box.x + box.width / 2, box.y + box.height / 2, dx, dy, steps);
      };
      await expect(launcher(page)).toHaveCSS('cursor', 'grab');
      assert.deepEqual(await launcher(page).boundingBox(), { x: 1208, y: 828, width: 52, height: 52 });

      await dragLauncher(2, 0, 1);
      await expect(pane(page)).toBeVisible();
      assert.equal(await stored(), null, 'A small movement is a click and saves nothing');
      await collapse(page).click();

      await dragLauncher(-110, -70);
      await expect(pane(page)).toBeHidden();
      assert.deepEqual(await offsets(launcher(page)), { right: 130, bottom: 90 });
      assert.deepEqual(JSON.parse(await stored()), { right: 130, bottom: 90 });
      await page.reload();
      await ready(page);
      await expect.poll(() => offsets(launcher(page))).toEqual({ right: 130, bottom: 90 });

      await launcher(page).click();
      await expect(pane(page)).toBeVisible();
      await expect.poll(() => offsets(pane(page))).toEqual({ right: 130, bottom: 90 });
      const header = await pane(page).locator('header').boundingBox();
      await drag(header.x + 24, header.y + header.height / 2, -170, -30);
      await expect.poll(() => offsets(pane(page))).toEqual({ right: 300, bottom: 120 });
      await collapse(page).click();
      await expect.poll(() => offsets(launcher(page))).toEqual({ right: 300, bottom: 120 });

      const high = JSON.stringify({ right: 130, bottom: 600 });
      await page.evaluate(high => localStorage.setItem('kontora-chat-position', high), high);
      await page.reload();
      await ready(page);
      await expect.poll(() => offsets(launcher(page))).toEqual({ right: 130, bottom: 600 });
      await launcher(page).press('Enter');
      await expect(pane(page)).toBeVisible();
      await expect.poll(() => offsets(pane(page))).toEqual({ right: 130, bottom: 252 });
      await collapse(page).click();
      await expect.poll(() => offsets(launcher(page))).toEqual({ right: 130, bottom: 600 });
      assert.equal(await stored(), high, 'The window limit does not rewrite a higher button position');
    }, { preserveChatStorage: true });
  });

  test('Floating chat unread total appears on phone navigation without a desktop launcher', async t => {
    await withPage(t, 390, 'dark', async page => {
      await expect(launcher(page)).toBeHidden();
      await expect(pane(page)).toBeHidden();
      const mobile = page.getByRole('navigation', { name: 'Main navigation' }).filter({ visible: true });
      const assistant = mobile.getByRole('button', { name: /^Assistant\b/ });
      await expect(assistant).toContainText('24');
      await assistant.click();
      await expect(page).toHaveURL(url => url.hash === '#/assistant');
      await expect(page.locator('#assistant-page')).toBeVisible();
      await expect(launcher(page)).toBeHidden();
    }, chatOptions());
  });
}
