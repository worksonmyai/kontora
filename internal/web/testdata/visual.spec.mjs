import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { inspect } from 'node:util';
import { expect, test } from 'playwright/test';
import { fixtureSession, mixedActivityEvents, openTicket, populatedStats, ready, routeTo, settingsRaw, stamp, ticket } from './browser_fixture.mjs';
import {
  assistantSurface, automationDetailReady, detailPanel, inViewport, openAssistantControl,
  iosPwa, iosPwaOptions, mergeStateRecords, parityAssistantOptions, parityChild, parityEpicRecords, phoneOutputView, polishRecords, terminalGrid,
} from './browser_scenes.mjs';

// Keep relative labels stable without pausing any timers or animation frames.
const fixedTime = new Date('2026-11-09T12:00:00Z');
async function prepareCapture(page, base) {
  await page.clock.setFixedTime(fixedTime);
  await page.addInitScript(origin => {
    if (location.origin !== origin) return;
    // The fixture supplies the document theme and seeds sidebar and Assistant state separately.
    localStorage.setItem('kontora-collapsed-cols', '["cancelled"]');
    localStorage.setItem('kontora-show-badges', '1');
    localStorage.setItem('kontora-show-agent-meta', '1');
    localStorage.setItem('kontora-stats-range', '90d');
    localStorage.setItem('kontora-stats-mode', 'time');
  }, base);
}

async function settleCapture(page) {
  const tips = page.locator('[role="tooltip"]');
  const openTips = page.locator('[role="tooltip"][aria-hidden="false"]');
  // Escape without an active tip could dismiss the scene itself. Dismiss before
  // moving away so Escape does not race the delayed mouseleave dismissal.
  for (let remaining = await tips.count(); remaining > 0 && await openTips.count(); remaining--) {
    await page.keyboard.press('Escape');
  }
  await page.mouse.move(0, page.viewportSize().height - 1);
  await page.waitForFunction(() => [...document.querySelectorAll('[role="tooltip"]')]
    .every(tip => tip.getAttribute('aria-hidden') === 'true' && getComputedStyle(tip).opacity === '0'));
  await ready(page);
}

async function attachError(testInfo, name, error) {
  // Reporting problems must not obscure the original error either.
  await testInfo.attach(name, { body: inspect(error), contentType: 'text/plain' }).catch(() => {});
}

async function withCapturePage(context, testInfo, name, theme, options, run) {
  const { KONTORA_BROWSER_URL: base, KONTORA_BROWSER_ASSETS: manifest, KONTORA_BROWSER_ENGINE: engine } = process.env;
  assert.ok(base && manifest, 'Missing the embedded asset server URL or asset manifest. Run `make test-visual`.');
  assert.equal(new URL(base).hostname, '127.0.0.1');
  assert.equal(engine, 'chromium', 'The visual Go harness must select Chromium');
  const stopSetup = new AbortController();
  const session = fixtureSession(context, { base, assets: new Set(JSON.parse(manifest)), engine }, {
    ...options,
    themePreference: theme,
    boardNow: +fixedTime,
    beforeNavigation: async page => {
      await prepareCapture(page, base);
      stopSetup.signal.throwIfAborted();
    },
  });
  let page, setup, pending = false, failed = false;
  try {
    // Leave time in the test budget to capture failure evidence and unload.
    await test.step('Set up scene', () => {
      pending = true;
      setup = (async () => {
        page = await session.preparePage();
        stopSetup.signal.throwIfAborted();
        await session.navigate(page);
        stopSetup.signal.throwIfAborted();
        await run(page, session.fixture);
        stopSetup.signal.throwIfAborted();
        await settleCapture(page);
        await expect(page.locator('html')).toHaveAttribute('data-theme-preference', theme);
        await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      })().catch(error => {
        if (!stopSetup.signal.aborted) throw error;
      }).finally(() => { pending = false; });
      return setup;
    }, { timeout: 20_000 });
    session.check();
    expect(session.fixture.mutations).toEqual([]);
    await expect(page).toHaveScreenshot(`${name}.png`);
    session.check();
  } catch (error) {
    failed = true;
    stopSetup.abort();
    const evidencePage = page ?? context.pages()[0];
    if (evidencePage && !evidencePage.isClosed()) {
      try {
        const path = testInfo.outputPath('pre-cleanup.png');
        await evidencePage.screenshot({ path, animations: 'disabled', caret: 'hide', scale: 'css', timeout: 3000 });
        await testInfo.attach('pre-cleanup', { path, contentType: 'image/png' });
      } catch (evidenceError) {
        await attachError(testInfo, 'Pre-cleanup screenshot error', evidenceError);
      }
    }
    throw error;
  } finally {
    let cleanupError;
    async function cleanup(name, run) {
      try {
        await run();
      } catch (error) {
        cleanupError ??= error;
        await attachError(testInfo, name, error);
      }
    }
    for (const page of context.pages()) page.setDefaultNavigationTimeout(5000);
    await cleanup('Fixture cleanup error', session.unload);
    if (pending) {
      // A step timeout does not cancel its body. After unloading with routing
      // intact, close pages to unblock remaining waits and join the setup task.
      await cleanup('Scene setup cleanup error', async () => {
        const closed = await Promise.allSettled(context.pages().map(page => page.close()));
        await setup;
        const errors = closed.filter(result => result.status === 'rejected').map(result => result.reason);
        if (errors.length) throw new AggregateError(errors, 'Could not close visual scene pages');
      });
    }
    await cleanup('Escaped browser requests', async () => {
      // Use Playwright's request client, not a request from the page or its routes.
      const response = await context.request.get(new URL('/__visual/escaped-requests', base).href, {
        headers: { 'X-Kontora-Visual-Diagnostics': '1' },
        timeout: 3000,
        maxRedirects: 0,
      });
      assert.equal(response.status(), 200, 'Could not read the embedded asset server’s escaped-request log');
      assert.deepEqual(await response.json(), [], 'Requests escaped browser interception');
    });
    if (cleanupError && !failed) throw cleanupError;
  }
}

async function populatedBoard(page) {
  await expect(page.getByRole('listitem', { name: /^Ticket kon-scheduled, Scheduled,/ })).toBeInViewport();
  await expect(page.getByRole('listitem', { name: /^Ticket kon-done, Done:/ })).toBeInViewport();
  await expect(page.getByRole('button', { name: 'Filter by machine studio', exact: true }).first()).toBeInViewport();
}

async function bbBoard(page) {
  await expect(page.locator('body')).toHaveAttribute('data-bb-desktop', '');
  await populatedBoard(page);
}
function desktopBoardRecords(waiting) {
  const records = [...polishRecords(), ...mergeStateRecords()];
  Object.assign(records.find(record => record.id === 'kon-attention'), {
    waiting_since: new Date(+fixedTime - 34 * 60_000).toISOString(),
    waiting_tool: 'ask_user',
    ...waiting,
  });
  return records;
}

const bbOptions = () => ({ search: '?ui=bb', records: desktopBoardRecords() });

const iosTicket = (fixture, id) => fixture.records.get(`primary/${id}`);
const iosOptions = () => iosPwaOptions(fixedTime);
const iosQueueButton = page => page.getByRole('button', { name: `Queue ${iosPwa.queue.length}`, exact: true });

async function iosHome(page, fixture) {
  const board = page.locator('.mobile-board-layer');
  await expect(board.getByRole('heading', { name: 'Tickets', exact: true })).toBeInViewport();
  await expect(board.getByRole('heading', { name: 'In progress', exact: true })).toBeInViewport();
  const waiting = board.locator('[data-mobile-section=input]');
  await expect(waiting.getByText(iosTicket(fixture, iosPwa.running).title, { exact: true })).toBeInViewport({ ratio: 1 });
  const reply = waiting.getByRole('button', { name: 'Reply', exact: true });
  await expect(reply).toBeInViewport({ ratio: 1 });
  assert.ok(await reply.evaluate(button => {
    const { left, top, width, height } = button.getBoundingClientRect();
    return button.contains(document.elementFromPoint(left + width / 2, top + height / 2));
  }), 'Reply must be hit-testable at the initial fold');
  await expect(board.locator('[data-mobile-section=in_progress] .mobile-ios-row')).toHaveCount(iosPwa.progress.length - 1);
  await expect(board.locator('[data-mobile-section=open] .mobile-ios-row')).toHaveCount(4);
}

async function duoLayout(page, fixture, pose) {
  const body = page.locator('body');
  if (pose.startsWith('closed')) {
    await page.evaluate(() => {
      document.documentElement.style.setProperty('--mobile-safe-right', '60px');
      window.dispatchEvent(new Event('resize'));
    });
    await expect(body).toHaveAttribute('data-mobile-rail', 'right');
  }
  if (pose === 'closed-ticket' || pose === 'open-landscape') await iosRunningTicket(page, fixture);
  else await iosHome(page, fixture);
  if (pose === 'open-landscape') await expect(body).toHaveAttribute('data-mobile-layout', 'duo-split');
  if (pose === 'open-portrait') await expect(body).toHaveAttribute('data-mobile-layout', 'duo-portrait');
}

async function mobileMore(page) {
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'More' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'More' })).toBeInViewport();
  await expect(page.getByText('Connected', { exact: true })).toBeInViewport();
  await expect(page.getByRole('button', { name: 'Archive, 1', exact: true })).toBeVisible();
}

async function iosOpenSelection(page) {
  await page.locator('.mobile-board-layer').getByRole('button', { name: 'Select', exact: true }).click();
  await expect(page).toHaveURL(/#\/column\/open$/);
  await expect(page.getByRole('heading', { name: 'Open', exact: true })).toBeInViewport();
  await page.getByRole('button', { name: /^Select all$/i }).click();
  await expect(iosQueueButton(page)).toBeInViewport({ ratio: 1 });
  await expect(iosQueueButton(page)).toBeEnabled();
}

async function iosQueueSheet(page, fixture) {
  await iosOpenSelection(page);
  await iosQueueButton(page).click();
  const dialog = page.getByRole('dialog', { name: /^Queue 3 tickets$/i });
  await expect(dialog).toBeInViewport({ ratio: 1 });
  for (const id of iosPwa.queue) {
    await expect(dialog.getByText(iosTicket(fixture, id).title, { exact: true })).toBeInViewport();
  }
  for (const label of ['Now', 'At a time']) {
    await expect(dialog.getByText(label, { exact: true })).toBeInViewport();
  }
  await expect(dialog.getByRole('button', { name: /^Queue 3 tickets$/i })).toBeInViewport({ ratio: 1 });
}

function iosBlockedRunOptions() {
  const options = iosOptions();
  const draft = options.records.find(record => record.id === 'ios-111');
  const blocker = options.records.find(record => record.id === 'ios-113');
  const ref = { id: blocker.id, title: blocker.title, status: blocker.status, source: 'primary' };
  draft.blockers = [ref.id];
  draft.deps = [ref];
  options.chains = { [draft.id]: { id: draft.id, verdict: 'blocked', nodes: [{ ...ref, direction: 'upstream', holds_chain: true }] } };
  return options;
}

async function iosBlockedRun(page) {
  await openTicket(page, 'ios-111');
  const detail = page.locator('.mobile-detail');
  await detail.getByRole('button', { name: 'Run…', exact: true }).click();
  const sheet = page.getByRole('dialog', { name: 'Run ios-111', exact: true });
  await expect(sheet.getByRole('button', { name: 'Queue', exact: true })).toBeInViewport();
  await expect(sheet.getByRole('button', { name: 'Run ios-113 first', exact: true })).toBeInViewport();
}

async function iosRunningTicket(page, fixture) {
  await openTicket(page, iosPwa.running);
  const ticket = iosTicket(fixture, iosPwa.running);
  const detail = page.getByRole('region', { name: 'Running ticket overview', exact: true });
  const heading = detail.getByRole('heading', { level: 1 });
  await expect(heading).toContainText(ticket.title);
  await expect(heading).toBeInViewport();
  await expect(detail.getByText(ticket.waiting_question, { exact: true })).toBeInViewport({ ratio: 1 });
  await expect(detail.getByRole('button', { name: 'Reply', exact: true })).toBeInViewport({ ratio: 1 });
  expect(fixture.sockets).toEqual([]);
}

async function iosHumanReview(page, fixture) {
  const board = page.locator('.mobile-board-layer');
  await board.getByRole('button', { name: /\bHuman review\b/i }).first().click();
  await expect(page).toHaveURL(/#\/column\/human_review$/);
  await expect(board.getByRole('heading', { name: /^Human review$/i })).toBeInViewport();
  for (const label of ['By day', 'By project']) {
    await expect(board.getByText(label, { exact: true })).toBeInViewport();
  }
  await expect(board.getByText(iosTicket(fixture, iosPwa.firstReview).title, { exact: true })).toBeInViewport();
}

async function emptyBoard(page) {
  await expect(page.locator('#board-empty-mobile')).toBeVisible();
}

async function ticketPanel(page) {
  await openTicket(page, 'kon-draft');
  await detailPanel(page, 'Ticket');
  const detail = page.locator('[data-ticket-detail]');
  await expect(detail.getByRole('heading', { name: 'Primary draft', exact: true }).first()).toBeVisible();
  await expect(detail.getByText('Fixture description.', { exact: true }).filter({ visible: true })).toBeVisible();
}

async function archiveConfirmation(page) {
  const card = page.locator('[data-ticket-id="kon-done"]');
  const menu = card.locator('.card-menu-btn');
  await menu.focus();
  await menu.press('Enter');
  await card.locator('.card-menu [data-act="archive"]').click();

  const dialog = page.getByRole('dialog', { name: 'Archive kon-done?', exact: true });
  const heading = dialog.getByRole('heading', { name: 'Archive kon-done?', exact: true });
  const note = dialog.getByRole('textbox', { name: 'Reason (optional)', exact: true });
  const cancel = dialog.getByRole('button', { name: 'Cancel', exact: true });
  const archive = dialog.getByRole('button', { name: 'Archive', exact: true });
  await expect(cancel).toBeFocused();
  // Pointer activation hides Chromium's keyboard focus outline.
  await page.keyboard.press('Tab');
  await page.keyboard.press('Shift+Tab');
  await expect(cancel.and(page.locator(':focus-visible'))).toBeFocused();
  await expect(note).toHaveValue('');
  for (const control of [heading, note, cancel, archive]) {
    await expect(control).toBeInViewport({ ratio: 1 });
  }
}

async function ticketStatusMenu(page) {
  await openTicket(page, 'kon-draft');
  await page.getByRole('button', { name: 'Description', exact: true }).click();
  await page.getByRole('button', { name: 'In progress. Set status', exact: true }).press('Enter');
  const menu = page.getByRole('menu', { name: 'Move to', exact: true });
  await expect(menu.getByRole('menuitemradio', { name: 'In progress', exact: true })).toHaveAttribute('aria-checked', 'true');
  await expect(menu.getByRole('menuitemradio', { name: 'Needs review', exact: true })).toBeVisible();
}

function notesRecoveryOptions() {
  const author = 'Fixture author';
  return { config: { author }, ticket: { notes: [
    { id: 'parent-note', at: stamp, author, text: 'Review the release checklist before publishing.', reactions: [] },
  ] } };
}

async function notesRecovery(page) {
  const detail = page.locator('.mobile-detail');
  const notes = detail.locator('.detail-notes');
  const draft = 'I checked the release notes. The rollout checklist still needs a second look.';
  await openTicket(page, 'kon-draft');
  await detailPanel(page, 'Notes');
  await notes.getByRole('button', { name: 'Reply', exact: true }).click();
  await notes.getByRole('textbox', { name: 'Reply', exact: true }).fill(draft);
  await detail.getByRole('button', { name: 'Back', exact: true }).filter({ visible: true }).click();
  await openTicket(page, 'kon-draft');

  const dock = notes.locator('.detail-notes-dock');
  const recovery = dock.getByRole('region', { name: 'Recoverable note draft', exact: true });
  const reason = recovery.getByRole('status');
  const retained = recovery.getByLabel('Retained note text', { exact: true });
  const restore = recovery.getByRole('button', { name: 'Restore to editor', exact: true });
  const discard = recovery.getByRole('button', { name: 'Discard', exact: true });
  const composer = dock.getByRole('textbox', { name: 'Add a note', exact: true });
  await expect(reason).toHaveText('Unsent draft recovered.');
  await expect(retained).toHaveText(draft);
  await expect(restore).toBeEnabled();
  // The detail view restores its saved scroll offset on the next animation frame after Alpine updates.
  await page.evaluate(() => new Promise(resolve => {
    Alpine.nextTick(() => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  }));
  await recovery.scrollIntoViewIfNeeded();
  for (const control of [recovery, reason, retained, restore, discard, composer]) {
    await expect(control).toBeInViewport({ ratio: 1 });
  }
}

async function epicOverview(page) {
  await routeTo(page, '#/e/kon-order');
  const desktop = page.viewportSize().width >= 768;
  if (desktop) await expect(page.locator('[data-assistant-sidebar]')).toBeVisible();
  const epic = page.locator(desktop ? '.epic-view' : '.mobile-epic');
  await expect(epic.getByRole('heading', { name: 'Release epic with retained order', level: 1, exact: true })).toBeVisible();
  await expect(parityChild(page, 'kon-open-a')).toBeVisible();
  await expect(parityChild(page, 'kon-review')).toBeVisible();
}

async function recordedAssistant(page) {
  await openTicket(page, 'kon-draft');
  await openAssistantControl(page);
  const surface = assistantSurface(page);
  await expect(surface.getByText('fixture-reasoning-model', { exact: true })).toBeVisible();
  const results = [];
  for (const [tool, result] of [
    ['read_ticket', 'Recorded tool result: primary draft remains open.'],
    ['inspect_missing', 'Recorded tool error: ticket does not exist.'],
  ]) {
    const row = surface.locator('.assistant-tool-row').filter({ hasText: tool });
    await row.getByRole('button').click();
    const output = row.getByText(result, { exact: true });
    await expect(output).toBeVisible();
    results.push(output);
  }
  const proposal = surface.locator('[id$="-proposal"]');
  const approve = surface.getByRole('button', { name: 'Approve', exact: true });
  await (page.viewportSize().width < 768 ? proposal : approve).scrollIntoViewIfNeeded();
  await expect(approve).toBeInViewport();
  await expect(proposal.getByText(page.viewportSize().width < 768 ? 'kon-draft → Open' : 'move_ticket', { exact: true })).toBeInViewport();
  for (const output of results) await expect(output).toBeInViewport();
}

function floatingChatOptions(collapsed = false) {
  const profile = (id, name) => ({ id, name, agent: 'claude', brief: 'Check the release notes.', project: 'Web' });
  const scout = profile('scout', 'Scout');
  const captain = profile('release', 'Release Captain');
  return {
    records: polishRecords(),
    botDetails: [{ profile: scout }, { profile: captain }],
    botChats: {
      scout: {
        id: 'botscout', purpose: 'bot', title: scout.name, agent: scout.agent, autonomy: 'ask', turns: 1,
        created_at: stamp, updated_at: stamp, unread: collapsed ? 2 : 0,
        messages: [{ n: 1, text: 'Group the failures by package.', at: fixedTime.toISOString() }],
        events: [
          { kind: 'tool', id: 'tests', tool: 'read_ticket', arg: 'kon-draft', time: fixedTime.toISOString(), result: 'Three failures in internal/web.' },
          { kind: 'text', text: 'All three failures are in `internal/web`. The remaining packages passed.', time: fixedTime.toISOString() },
        ],
        runs: [{ automation_id: 'a-sweep', n: 14, name: 'Nightly test sweep', result: 'Found three failures in internal/web.', at: '2026-11-08T19:00:00Z' }],
      },
      release: { id: 'botrelease', purpose: 'bot', title: captain.name, unread: 1 },
    },
  };
}

async function botReplyPreview(page) {
  await routeTo(page, '#/bots/scout');
  const preview = page.getByRole('link', { name: 'Open bot conversation' });
  await expect(preview.locator('code')).toHaveText('internal/web');
}

async function floatingBotChat(page) {
  await page.getByRole('button', { name: 'Open chat, 1 unread', exact: true }).click();
  const surface = assistantSurface(page);
  await surface.getByRole('button', { name: 'Scout', exact: true }).click();
  await expect(surface.getByRole('link', { name: /Nightly test sweep/ })).toBeVisible();
  await expect(surface.getByRole('combobox', { name: 'Message the bot' })).toBeVisible();
  await expect(surface.getByRole('button', { name: 'Release Captain, 1 unread' })).toBeVisible();
}

async function assistantApprovalWithDraft(page) {
  await openTicket(page, 'kon-draft');
  await openAssistantControl(page);
  const surface = assistantSurface(page);
  const composer = surface.getByRole('combobox', { name: 'Message the assistant', exact: true });
  await composer.fill('Check the ticket before moving it.');
  await expect(composer).toBeFocused();
  const approval = surface.getByRole('group', { name: 'Pending approval' });
  await approval.scrollIntoViewIfNeeded();
  for (const control of [composer, approval.getByRole('button', { name: 'Approve' }), approval.getByRole('button', { name: 'Skip' })]) {
    await expect(control).toBeInViewport({ ratio: 1 });
  }
}

async function todayView(page) {
  await routeTo(page, '#/today');
  const today = page.getByRole('region', { name: 'Today', exact: true });
  await expect(today.getByRole('heading', { name: 'Four tickets shipped today.' })).toBeVisible();
  await expect(today.getByRole('heading', { name: 'Waiting on you' })).toBeVisible();
}

async function statsView(page) {
  await routeTo(page, '#/stats');
  await page.waitForFunction(() => {
    const app = Alpine.$data(document.body);
    return !app.statsLoading && !app.statsError && app.stats?.totals?.runs > 0;
  });
  // The Stats data can be ready before Alpine renders the weekly bars as HTML elements.
  const stats = page.locator('#stats-view');
  const bars = stats.locator('.stats-activity [data-tip-t]').filter({ has: page.locator('[style*="height"]') });
  await expect(bars).toHaveCount(populatedStats().buckets.length);
  await expect(bars.last()).toBeVisible();
  await expect(stats.getByRole('button', { name: /^Fixture repository · \d+/ })).toBeVisible();
}

async function settingsGeneral(page) {
  await routeTo(page, '#/settings/general');
  const general = page.locator('#settings-section-general');
  await expect(general.getByRole('heading', { name: 'Execution', exact: true })).toBeVisible();
  const worker = general.locator('#gen-max_concurrent_agents');
  await expect(worker).toHaveValue('3');
  if (page.viewportSize().width >= 768) {
    await worker.fill('2');
    await worker.blur();
    await expect(page.getByRole('button', { name: 'Review changes' })).toHaveAccessibleDescription('1 unsaved change');
  }
}

async function settingsAgents(page) {
  await routeTo(page, '#/settings/agents');
  await page.getByRole('button', { name: 'draft-only', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'draft-only', exact: true })).toBeVisible();
  await page.locator('#settings-view [data-compact-scroll]').evaluate(el => { el.scrollTop = 0; });
}

async function settingsAccess(page) {
  await routeTo(page, '#/settings/web');
  await expect(page.getByRole('radio', { name: 'Loopback', exact: true })).toBeChecked();
  await expect(page.getByRole('heading', { name: 'Authentication', exact: true })).toBeVisible();
}

const settingsVisualRaw = settingsRaw.replace('max_concurrent_epic_supervisors: 9007199254740993', 'max_concurrent_epic_supervisors: 4')
  .replace('auto_pick_up: false', 'auto_pick_up: true').replace('  token: never-search-web-token\n', '');
const desktopSettingsOptions = () => ({ rawConfig: settingsVisualRaw, sidebar: true });

const activityOptions = () => ({ artifacts: { 'kon-live/code/0': mixedActivityEvents() } });

async function activityScene(page) {
  await openTicket(page, 'kon-live');
  const phone = page.viewportSize().width < 768;
  if (phone) await phoneOutputView(page, 'Activity');
  else await page.getByRole('button', { name: 'Activity', exact: true }).click();
  const transcript = page.locator('#activity-scroll:visible');
  const steps = transcript.locator('.activity-step[data-activity-row]');
  const opening = steps.filter({ has: page.getByText('Opening commands', { exact: true }).filter({ visible: true }) });
  const checks = steps.filter({ hasText: 'Checking files before running' });
  const current = steps.filter({ hasText: 'The missing file is optional.' });
  const openingToggle = opening.locator('.activity-step-toggle');
  const failureName = /\bread\b.*\bmissing\.go\b.*\bfailed\b/i;
  const failed = page.getByRole('button', { name: failureName });
  await expect(openingToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(checks.locator('code')).toHaveText('go test < ./seed');
  await expect(checks.getByRole('button', { name: '3 reads', exact: true })).toHaveAttribute('aria-expanded', 'false');
  await expect(checks.getByRole('button', { name: failureName })).toHaveAttribute('aria-expanded', 'true');
  await expect(current.locator('.activity-step-toggle')).toContainText(/\brunning\b/i);
  await expect(current.locator('.activity-step-toggle')).toHaveAttribute('aria-expanded', 'true');
  await expect(transcript.locator('.activity-capture')).toHaveCount(0);

  // Pin the screenshot to the start of the timeline rather than the live tail.
  const follow = page.getByRole('button', { name: 'Follow output', exact: true });
  await follow.click();
  await expect(follow).toHaveAttribute('aria-pressed', 'false');
  if (phone) {
    assert.ok((await transcript.boundingBox()).height >= page.viewportSize().height / 2);
  } else {
    await openingToggle.click();
    const git = opening.getByRole('button', { name: /\bgit diff --stat\b/ });
    await git.click();
    await expect(git).toHaveAttribute('aria-expanded', 'true');
    const failedRow = checks.locator('.activity-call').filter({ has: failed });
    await failedRow.getByRole('button', { name: 'Captured input and result', exact: true }).click();
    await expect(failedRow.getByText('File does not exist.', { exact: true })).toBeVisible();
  }
  await transcript.evaluate(el => { el.scrollTop = 0; });
}

async function phoneArchive(page) {
  await routeTo(page, '#/archive');
  const list = page.getByRole('region', { name: 'Archived tickets' });
  await expect(list.getByTitle('Archived fixture', { exact: true })).toBeInViewport();
}

function archiveTicketOptions() {
  const archived = ticket('kon-archived', 'Archived fixture', { status: 'done', archived_at: '2026-10-05T12:00:00Z',
    notes: [{ id: 'browser-note-1', text: 'Protected note identity: browser-note-1', author: 'Reader', author_kind: 'human', at: stamp }],
    history: [
      { stage: 'plan', started_at: stamp, completed_at: '2026-10-01T10:04:02Z', run_outcome: 'complete', exit_code: 0 },
      { stage: 'code', started_at: '2026-10-01T10:04:02Z', completed_at: '2026-10-01T10:12:12Z', run_outcome: 'complete', exit_code: 0 },
    ],
  });
  return { sidebar: true, records: [archived], costs: {
    [archived.id]: { id: archived.id, cost_usd: '0.42', tracked_runs: 2, priced_runs: 2, stages: [], runs: [] },
  } };
}

async function archivedTicket(page) {
  await routeTo(page, '#/archive/t/kon-archived');
  const detail = page.getByRole('region', { name: 'Archived ticket', exact: true });
  await expect(detail.getByRole('heading', { name: 'Archived fixture', exact: true })).toHaveCount(1);
  await expect(detail.getByRole('button', { name: 'Description', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(detail.getByText('Archived 5 weeks ago.', { exact: true })).toBeVisible();
  await expect(detail.getByText('Do not edit this tail.', { exact: true })).toBeVisible();
  await expect(detail.getByText('$0.42', { exact: true })).toBeVisible();
  await expect(detail.getByText(/This ticket never had a branch/)).toBeVisible();
}

async function phoneAutomations(page) {
  await routeTo(page, '#/automations');
  const list = page.getByRole('region', { name: 'Automation list' });
  await expect(list.getByRole('button', { name: 'Open Repository review', exact: true })).toBeInViewport();
}

async function automationDetail(page) {
  await routeTo(page, '#/automations/auto-review');
  await automationDetailReady(page, 'auto-review');
  await expect(page.getByRole('button', { name: 'Hide sidebar', exact: true })).toBeVisible();
  const detail = page.locator('.automations-detail');
  await expect(detail.getByRole('heading', { name: 'Repository review', exact: true })).toBeVisible();
  await expect(detail.locator('.automations-project')).toHaveText('Fixture repository');
  const rail = detail.locator('.automations-rail');
  await expect(rail.locator('time')).toHaveCount(4);
  await expect(rail.getByText('19 of 20 runs priced', { exact: true })).toBeVisible();
}

async function automationEditor(page) {
  await routeTo(page, '#/automations/new');
  const view = page.getByRole('region', { name: 'Automations' });
  await expect(view.getByRole('heading', { name: 'New automation', exact: true })).toBeVisible();
  await expect(view.locator('.automations-editor-path code').last()).toHaveText('/fixtures/Config.yaml');
  await expect(view.locator('.automations-editor-path code').last()).toHaveCSS('text-transform', 'none');
  const name = view.getByRole('textbox', { name: 'Name', exact: true });
  await name.fill('Nightly dependency review');
  await view.getByRole('textbox', { name: 'Prompt', exact: true }).fill('Review the changes merged since the last run.\nReport regressions and anything that needs a human.');
  await view.getByLabel('Timezone', { exact: true }).fill('Europe/Berlin');
  await expect(view.locator('.automations-preview-dates time')).toHaveCount(3);
  await expect(view.locator('.automations-editor-preview pre')).toContainText('nightly-dependency-review:');
  await expect(view.getByRole('button', { name: 'Create automation', exact: true })).toBeEnabled();
  await page.locator('.automations-editor-layout').evaluate(el => el.scrollTo(0, 0));
}

async function automationCompletedLog(page) {
  await routeTo(page, '#/automations/auto-review');
  await automationDetailReady(page, 'auto-review');
  const detail = page.locator('.automations-detail');
  await detail.getByRole('button', { name: 'Run #29', exact: true }).click();
  await expect(detail.getByRole('heading', { name: 'Run #29', exact: true })).toBeInViewport({ ratio: 1 });

  const lines = detail.locator('.automations-log-line');
  const expected = [
    ['kontora', 'automation auto-review · run #29 · trigger schedule'],
    ['agent', 'Inspect repository'],
    ['agent', 'No regressions <script>not markup</script>'],
  ];
  await expect(lines).toHaveCount(expected.length);
  for (const [index, [source, message]] of expected.entries()) {
    const row = lines.nth(index);
    await expect(row.getByText(source, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(row.getByText(message, { exact: true })).toBeInViewport({ ratio: 1 });
  }
}

async function readOnlyTerminal(page, fixture) {
  await openTicket(page, 'kon-live');
  await phoneOutputView(page, 'Terminal');
  await expect(page.locator('.mobile-terminal-status')).toHaveText('Connected');
  await expect.poll(() => page.evaluate(() => {
    const { term, ws, requestedDimensions, historyReady } = window.termState;
    if (!term) return null;
    const buffer = term.buffer.active;
    return {
      connected: ws?.readyState === WebSocket.OPEN,
      readOnly: term.options.disableStdin,
      fitted: term.cols === requestedDimensions?.cols && term.rows === requestedDimensions?.rows,
      historyReady,
      lines: [0, 1].map(i => buffer.getLine(buffer.viewportY + i)?.translateToString(true).trimEnd()),
    };
  })).toEqual({ connected: true, readOnly: true, fitted: true, historyReady: true, lines: ['Offline fixture terminal', '$'] });
  await page.waitForFunction(terminalGrid, { minRows: 2 });
  expect(fixture.sockets.length).toBeGreaterThan(0);
  expect(fixture.sockets.every(url => !url.searchParams.has('rw'))).toBe(true);
  expect(fixture.messages.filter(message => message.type === 'input')).toEqual([]);
}

async function terminalCompose(page, fixture) {
  await readOnlyTerminal(page, fixture);
  const detail = page.locator('.mobile-detail');
  const composer = detail.getByRole('textbox', { name: 'Message the agent', exact: true });
  const draft = 'Check the notes.\nKeep the patch small.';
  await composer.click();
  await composer.fill(draft);
  await expect.poll(() => fixture.messages.findLast(message => message.type === 'mode')?.rw).toBe(true);
  await page.waitForFunction(() => window.termState.ws?.readyState === WebSocket.OPEN);
  await page.waitForFunction(terminalGrid, { minRows: 2 });
  const { url, rows } = await page.evaluate(() => ({ url: window.termState.ws.url, rows: window.termState.term.rows }));
  const index = fixture.sockets.findLastIndex(socket => socket.href === url);
  assert.ok(index >= 0, 'The writable socket must be intercepted');
  const route = fixture.socketRoutes[index];
  const marker = 'last-row';
  fixture.terminalMarkers.set(route, marker);
  route.send(Buffer.from(`\x1b[2J\x1b[${rows};1H${marker}`));
  await page.waitForFunction(terminalGrid, { marker, minRows: 2 });

  await expect(composer).toHaveValue(draft);
  await expect(composer).toBeFocused();
  const done = detail.locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true });
  const send = detail.getByRole('button', { name: 'Send', exact: true });
  await expect(send).toBeEnabled();
  for (const control of [composer, done, send]) await inViewport(control);
  await expect(detail.getByRole('group', { name: 'Terminal keys', exact: true, includeHidden: true })).toBeHidden();
  expect(fixture.messages.filter(message => message.type === 'input')).toEqual([]);
}

function newTicketOptions(sidebar) {
  return { sidebar, hash: '#/new', config: {
    projects: [{ name: 'Fixture repository', path: '/fixtures/repository-with-a-long-name', pipeline: 'standard' }],
    agents: ['fixture-agent', 'draft-only'],
    pipelines: ['standard', 'fix-pr'],
    pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'], stage_agents: ['fixture-agent', 'draft-only'] },
      { name: 'fix-pr', stages: ['fix'], pushes: true, inputs: [{ id: 'pull_request', label: 'Pull request', type: 'github_pr', required: true }] }],
    templates: [
      { id: 'investigate-link', name: 'Investigate a link', pipeline: 'standard', group: 'Evidence', title: 'Investigate {{ inputs.link }}', body: '',
        description: 'Read a link and save the findings in a ticket note. Never changes code or replies.',
        inputs: [{ id: 'link', label: 'Link', type: 'url', required: true }] },
      { id: 'fix-pr', name: 'Fix a pull request', pipeline: 'fix-pr', group: 'Pull requests', title: 'Fix PR', body: '',
        description: 'Fix verified review or CI findings on an open pull request.' },
    ],
  } };
}

async function newTicketScene(page) {
  const form = page.getByRole('dialog', { name: 'New ticket', exact: true });
  await form.getByRole('textbox', { name: 'Title', exact: true }).fill('Add a health check endpoint');
  await form.getByRole('button', { name: 'Project: choose…', exact: true }).click();
  await form.getByRole('option', { name: /^Fixture repository / }).click();
  const description = form.getByRole('textbox', { name: 'Description', exact: true });
  await description.fill('Expose GET /healthz that returns 200 with the build version.\n\n- Answer in under 50 ms without touching the database\n- Cover it with a handler test');
  await description.blur();
  await description.evaluate(el => { el.scrollTop = 0; });
  const save = form.getByRole('button', { name: 'Save draft', exact: true });
  await expect(save).toBeEnabled();
  await expect(save).toBeInViewport({ ratio: 1 });
  await expect(form.getByRole('button', { name: 'Agent stage defaults', exact: true })).toBeVisible();
  if (page.viewportSize().width >= 768) {
    await form.getByRole('button', { name: 'File', exact: true }).click();
    await expect(form.getByRole('region', { name: 'File preview', exact: true })).toContainText('Cover it with a handler test');
  }
}

async function newTicketPickerScene(page) {
  const form = page.getByRole('dialog', { name: 'New ticket', exact: true });
  await form.getByRole('textbox', { name: 'Title', exact: true }).blur();
  await form.getByRole('button', { name: 'Template: Blank ticket', exact: true }).click();
  const picker = form.getByRole('dialog', { name: 'Choose a template', exact: true });
  await expect(picker.getByRole('combobox', { name: 'Search templates', exact: true })).toBeFocused();
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await expect(picker.getByRole('heading', { name: 'Fix a pull request', exact: true })).toBeVisible();
  await expect(picker.getByText('May push', { exact: true })).toBeVisible();
}

// The browser suite rotates styles in the gallery. Open the bundled examples
// directly here so the gallery sidebar doesn't reduce the tested viewport.
const artifactScenes = {
  async 'feature-overview'(page) {
    await page.locator('#run').press('Enter');
    await page.locator('#disconnect').press('Space');
    await expect(page.locator('#outcome')).toContainText('Last known');
  },
  async 'change-review'(page) {
    await page.locator('#sailboat').press('Enter');
    const crop = page.locator('#preview');
    await expect(crop).toHaveAccessibleName(/Sailboat in frame/);
    await expect(crop).toHaveAttribute('viewBox', '800 0 400 500');
    await page.locator('#before').press('Space');
    await expect(crop).toHaveAccessibleName(/Sailboat missing/);
    await expect(crop).toHaveAttribute('viewBox', '0 0 400 500');
    await expect(page.locator('#sailboat')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#test')).toHaveText('scalesCardFocus');
    await expect(page.locator('#status')).toHaveText('Fail');
  },
  async 'recovery-replay'(page) {
    await expect(page.locator('#afterEvent')).toContainText('J-417 → reuse Q-81');
    await page.locator('#play').press('Enter');
    await expect(page.locator('#outcome')).toHaveText('Receipt saved');
    await expect(page.locator('#beforeCount')).toHaveText('1 queue row');
    await page.locator('#restart').press('ArrowLeft');
    await expect(page.locator('#when')).toHaveText('99 ms');
    await expect(page.locator('#afterEvent')).toHaveText('Receipt Q-81 → skip retry');
    const lanes = await page.locator('.lane .signal').evaluateAll(nodes => nodes.map(node => {
      const { left, right } = node.getBoundingClientRect();
      return [left, right];
    }));
    expect(lanes).toHaveLength(2);
    expect(lanes[0]).toEqual(lanes[1]);
  },
  async 'plan-studio'(page) {
    for (const id of ['drawer', 'phone', 'error']) await page.locator(`#${id}`).press('Space');
    await expect(page.locator('#sizeStep')).toContainText('TestPhonePairSheet');
    await expect(page.locator('#errorStep')).toContainText('TestReplaceSoldWindow');
    await page.locator('#repair').press('Enter');
    await expect(page.locator('#trace')).toBeFocused();
    await page.keyboard.press('Space');
    await expect(page.locator('#log')).toBeVisible();
    await expect(page.locator('#log')).toContainText('Hold 7D + 7C');
  },
  async investigation(page) {
    for (const id of ['probes', 'controller']) await page.locator(`#${id}`).press('Space');
    await expect(page.locator('#empty')).toBeVisible();
    await expect(page.locator('#certainty')).toHaveText('No evidence');
    await expect(page.locator('#finding')).toHaveText('Cannot conclude.');
  },
  async 'api-migration'(page) {
    await page.locator('#v2').press('Enter');
    const header = page.locator('#headers');
    await expect(header).toHaveText('Range: bytes=16000-31999');
    await expect(page.locator('#status')).toHaveText('206 Partial Content');
    await page.locator('#pastEnd').press('Space');
    await expect(page.locator('#status')).toContainText('416');
    await page.locator('#restore').press('Enter');
    await expect(page.locator('#received')).toHaveText('16 kB');
    await header.evaluate(el => { el.textContent += 'a'.repeat(256); });
    expect(await header.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
  },
};

for (const width of [390, 1024, 1440]) {
  test(`Artifacts: standalone catalog layouts at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/*', route => { errors.push(route.request().url()); return route.abort(); });
    await page.emulateMedia({ colorScheme: 'light', reducedMotion: 'reduce' });
    for (const [name, interact] of Object.entries(artifactScenes)) {
      await test.step(name, async () => {
        const source = new URL(`../../artifact/examples/${name}.html`, import.meta.url);
        // Navigate to give each standalone script its own global scope.
        await page.goto(`data:text/html;charset=utf-8;base64,${(await readFile(source)).toString('base64')}`);
        await checkLayout('initial', 'light');
        await page.locator('#theme').press('Enter');
        await interact(page);
        await checkLayout('changed', 'dark');

        async function checkLayout(state, theme) {
          const root = page.locator('html');
          await expect(root).toHaveAttribute('data-theme', theme);
          expect(await root.evaluate(el => el.scrollWidth)).toBeLessThanOrEqual(width);
          expect(errors).toEqual([]);
          // Promote to comparisons only after human review (docs/visual-tests.md).
          if (process.env.KONTORA_VISUAL_MODE === 'update') {
            await expect(page).toHaveScreenshot(`artifact-${name}-${width}-${state}-${theme}.png`, { fullPage: true });
          }
        }
      });
    }
  });
}

const scenes = [
  { name: 'board-desktop-dark', width: 1280, theme: 'dark', options: () => ({ records: desktopBoardRecords({
    waiting_question: 'Tests use SQLite, but production runs Postgres. Which database should the test suite use?',
  }) }), run: populatedBoard },
  { name: 'board-bb-desktop-dark', width: 1280, theme: 'dark', options: bbOptions, run: bbBoard },
  { name: 'board-bb-desktop-light', width: 1280, theme: 'light', options: bbOptions, run: bbBoard },
  { name: 'board-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosOptions, run: iosHome },
  { name: 'board-mobile-light', width: 390, height: 844, theme: 'light', options: iosOptions, run: iosHome },
  { name: 'open-selection-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosOptions, run: iosOpenSelection },
  { name: 'queue-sheet-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosOptions, run: iosQueueSheet },
  { name: 'blocked-run-sheet-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosBlockedRunOptions, run: iosBlockedRun },
  { name: 'running-ticket-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosOptions, run: iosRunningTicket },
  { name: 'human-review-mobile-dark', width: 390, height: 844, theme: 'dark', options: iosOptions, run: iosHumanReview },
  { name: 'duo-closed-home-dark', width: 466, height: 678, theme: 'dark', options: iosOptions, run: (page, fixture) => duoLayout(page, fixture, 'closed-home') },
  { name: 'duo-closed-ticket-dark', width: 466, height: 678, theme: 'dark', options: iosOptions, run: (page, fixture) => duoLayout(page, fixture, 'closed-ticket') },
  { name: 'duo-open-landscape-dark', width: 951, height: 669, hasTouch: true, theme: 'dark', options: iosOptions, run: (page, fixture) => duoLayout(page, fixture, 'open-landscape') },
  { name: 'duo-open-portrait-dark', width: 669, height: 951, theme: 'dark', options: iosOptions, run: (page, fixture) => duoLayout(page, fixture, 'open-portrait') },
  { name: 'more-mobile-dark', width: 390, height: 844, theme: 'dark', run: mobileMore },
  { name: 'board-empty-mobile-light', width: 390, theme: 'light', options: () => ({ empty: true }), run: emptyBoard },
  { name: 'ticket-panel-desktop-light', width: 1280, theme: 'light', run: ticketPanel },
  { name: 'new-ticket-desktop-dark', width: 1280, height: 900, theme: 'dark', options: () => newTicketOptions(true), run: newTicketScene },
  { name: 'new-ticket-picker-desktop-light', width: 1280, height: 900, theme: 'light', options: () => newTicketOptions(true), run: newTicketPickerScene },
  { name: 'new-ticket-mobile-dark', width: 390, height: 844, theme: 'dark', options: () => newTicketOptions(false), run: newTicketScene },
  { name: 'archive-confirm-short-desktop-light', width: 1280, height: 293, theme: 'light', run: archiveConfirmation },
  { name: 'ticket-status-menu-desktop-dark', width: 1280, height: 640, theme: 'dark', run: ticketStatusMenu,
    options: () => ({ ticket: { status: 'in_progress' }, config: { custom_statuses: ['needs_review'] } }) },
  { name: 'notes-recovery-mobile-light', width: 390, theme: 'light', options: notesRecoveryOptions, run: notesRecovery },
  { name: 'epic-overview-mobile-dark', width: 390, theme: 'dark', options: () => ({ records: parityEpicRecords() }), run: epicOverview },
  { name: 'epic-overview-desktop-dark', width: 1440, height: 900, theme: 'dark', options: () => ({ records: parityEpicRecords(), sidebar: true }), run: epicOverview },
  { name: 'assistant-recorded-desktop-light', width: 1280, theme: 'light', options: parityAssistantOptions, run: recordedAssistant },
  { name: 'assistant-recorded-mobile-dark', width: 390, theme: 'dark', options: parityAssistantOptions, run: recordedAssistant },
  { name: 'chat-bot-desktop-dark', width: 924, height: 540, theme: 'dark', options: floatingChatOptions, run: floatingBotChat },
  { name: 'bot-reply-preview-desktop-dark', width: 1024, height: 640, theme: 'dark', options: () => floatingChatOptions(), run: botReplyPreview },
  { name: 'chat-launcher-unread-desktop-dark', width: 924, height: 540, theme: 'dark', options: () => floatingChatOptions(true),
    run: page => expect(page.getByRole('button', { name: 'Open chat, 3 unread', exact: true })).toBeVisible() },
  { name: 'assistant-approval-mobile-short-dark', width: 390, height: 360, theme: 'dark', options: parityAssistantOptions, run: assistantApprovalWithDraft },
  { name: 'activity-mobile-dark', width: 390, height: 844, theme: 'dark', options: activityOptions, run: activityScene },
  { name: 'activity-desktop-light', width: 1280, theme: 'light', options: activityOptions, run: activityScene },
  { name: 'archive-list-mobile-light', width: 390, height: 844, theme: 'light', run: phoneArchive,
    options: () => ({ records: [ticket('kon-archived', 'Archived fixture', { status: 'done', archived_at: stamp, path: '' })] }) },
  { name: 'archive-ticket-desktop-dark', width: 1440, height: 900, theme: 'dark', options: archiveTicketOptions, run: archivedTicket },
  { name: 'today-mobile-light', width: 390, height: 844, theme: 'light', options: () => ({ todayBriefing: true }), run: todayView },
  { name: 'today-desktop-dark', width: 1440, height: 900, theme: 'dark', options: () => ({ todayBriefing: true, sidebar: true }), run: todayView },
  { name: 'stats-mobile-light', width: 390, height: 844, theme: 'light', options: () => ({ populatedStats: true }), run: statsView },
  { name: 'stats-desktop-light', width: 1280, theme: 'light', options: () => ({ populatedStats: true }), run: statsView },
  { name: 'settings-general-mobile-light', width: 390, theme: 'light', options: () => ({ rawConfig: settingsVisualRaw }), run: settingsGeneral },
  { name: 'settings-general-desktop-dark', width: 1440, height: 1240, theme: 'dark', options: desktopSettingsOptions, run: settingsGeneral },
  { name: 'settings-agents-desktop-dark', width: 1440, height: 1240, theme: 'dark', options: desktopSettingsOptions, run: settingsAgents },
  { name: 'settings-access-desktop-light', width: 1440, height: 920, theme: 'light', options: desktopSettingsOptions, run: settingsAccess },
  { name: 'automation-list-mobile-dark', width: 390, height: 844, theme: 'dark', run: phoneAutomations },
  { name: 'automation-desktop-sidebar-dark', width: 1321, theme: 'dark', options: () => ({ sidebar: true }), run: automationDetail },
  { name: 'automation-editor-desktop-dark', width: 1440, height: 2020, theme: 'dark',
    options: () => ({ sidebar: true, config: { config_path: '/fixtures/Config.yaml' } }), run: automationEditor },
  { name: 'automation-completed-log-mobile-light', width: 390, theme: 'light', run: automationCompletedLog },
  { name: 'terminal-read-only-mobile-dark', width: 390, theme: 'dark', run: readOnlyTerminal },
  { name: 'terminal-read-only-mobile-short-dark', width: 390, height: 360, theme: 'dark', run: readOnlyTerminal },
  { name: 'terminal-compose-mobile-dark', width: 390, height: 555, theme: 'dark', run: terminalCompose },
];

for (const { name, width, height = 900, hasTouch = width < 768, theme, options, run } of scenes) {
  test.describe(() => {
    test.use({ viewport: { width, height }, colorScheme: theme, hasTouch });
    test(name, async ({ context }, testInfo) => {
      await withCapturePage(context, testInfo, name, theme, options?.(), run);
    });
  });
}
