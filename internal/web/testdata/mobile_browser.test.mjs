// Run through make test-browser against embedded assets, never a daemon.
// Management: KONTORA_BROWSER_TEST_FILTER='management parity' make test-browser
// Projects: KONTORA_BROWSER_TEST_FILTER='^Settings Projects' make test-browser
import assert from 'node:assert/strict';
import { after, before, describe, test as nodeTest } from 'node:test';
import { createRequire } from 'node:module';
import { createServer, request as httpRequest } from 'node:http';
import { mkdir, mkdtemp, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { chromium, webkit } from 'playwright';
import { expect } from 'playwright/test';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';
import { registerIOSPwaTests } from './ios_pwa_browser.mjs';
import { registerDuoTests } from './mobile_duo_browser.mjs';
import { registerWhatsNewTests } from './whats_new_browser.mjs';
import { registerBotsTests } from './bots_browser.mjs';
import { registerFloatingChatTests } from './floating_chat_browser.mjs';
import { registerPRTemplateTests } from './pr_templates_browser.mjs';
import { registerTicketInputTests } from './ticket_inputs_browser.mjs';
import { registerSupervisorTests } from './supervisor_browser.mjs';
import { registerWorkflowPolishTests } from './workflow_polish_browser.mjs';
import { registerReviewQueueTests } from './review_queue_browser.mjs';
import {
  fixtureSession, fixtures as createFixtures, servePocketIDFixture, unloadFixtureDocuments, boardQueryPath, archiveQueryPath, archiveCountPath, ticketLookupPath,
  source, sourcePath, sourceName, secondSource, unavailablePath, longID, tail, stamp, liveTitle, liveBranch, liveAgent,
  supervisorID, ticket, settingsRaw, deferred, detailPath, ready, routeTo, openTicket, populatedStats, activityRead, mixedActivityEvents,
} from './browser_fixture.mjs';
import {
  assistantSurface, automationDetailReady, detailPanel, inViewport, iosPwa, iosPwaOptions, openAssistantControl, ordinaryThreadID,
  mergeStateRecords, parityAssistantOptions, parityChild, parityEpicRecords, phoneOutputView, polishRecords, terminalGrid, visible,
} from './browser_scenes.mjs';

const require = createRequire(import.meta.url);
assert.equal(require('playwright/package.json').version, '1.65.0');
const base = process.env.KONTORA_BROWSER_URL;
assert.ok(base, 'Run make test-browser (the Go test provides embedded loopback assets)');
assert.equal(new URL(base).hostname, '127.0.0.1');
const assets = new Set(JSON.parse(process.env.KONTORA_BROWSER_ASSETS));
// The embedded Go runner cannot pass Node CLI filters.
const browserFilter = process.env.KONTORA_BROWSER_TEST_FILTER;
function test(name, options, run) {
  if (typeof options === 'function') { run = options; options = {}; }
  return nodeTest(name, { ...options, skip: options?.skip || (browserFilter && !new RegExp(browserFilter).test(name)) }, run);
}
const widths = [320, 390, 767, 768, 769, 1023, 1024, 1280];
// Targeted phase matrix, deliberately not a width × theme × scenario product.
const parityMatrix = {
  epic: [[390, 'dark'], [1280, 'light']],
  delayedEpic: [[767, 'light'], [769, 'dark']],
  creation: [[320, 'light'], [768, 'dark'], [1280, 'dark']],
  assistant: [[390, 'dark'], [1024, 'light'], [1280, 'light']],
  automation: [[390, 'light'], [1100, 'dark'], [1101, 'light'], [1280, 'dark']],
};
const themes = ['dark', 'light'];
const companionThreadID = 'k0123456789abcdef';
const companionTitle = 'Saved observation';
const ordinaryTitle = 'Saved ordinary chat';
const companionQuestion = 'Explain the saved attention.';
let browser;
const engine = process.env.KONTORA_BROWSER_ENGINE;
assert.ok(['chromium', 'webkit'].includes(engine), 'The Go runner must select a browser engine');
const fixtureEnvironment = { base, assets, engine };
const fixtures = options => createFixtures(fixtureEnvironment, options);
before(async () => { browser = await ({ chromium, webkit })[engine].launch({ headless: true }); });
after(async () => { await browser?.close(); });

async function withPage(t, width, theme, run, options = {}) {
  const viewport = { width, height: options.height ?? 900 };
  const videoPath = options.video ? join(options.video, engine, 'mobile-terminal-demo.webm') : null;
  if (videoPath) await mkdir(join(options.video, engine), { recursive: true });
  const context = await browser.newContext({ viewport, colorScheme: theme,
    ...(videoPath ? { recordVideo: { dir: join(options.video, engine), size: viewport } } : {}),
    reducedMotion: options.reducedMotion || 'reduce', hasTouch: options.hasTouch || false, serviceWorkers: 'block', locale: 'en-US', timezoneId: 'UTC' });
  const session = fixtureSession(context, options.environment ?? fixtureEnvironment, { themePreference: theme, testName: t.fullName, ...options });
  let video;
  try {
    const page = await session.preparePage();
    video = videoPath ? page.video() : null;
    try {
      await session.navigate(page);
      await run(page, session.fixture);
    } catch (error) {
      t.diagnostic(error.stack || error.message);
      if (t.name.startsWith('management parity')) {
        await parityCapture(t, page, `failed-${t.name.split(' / ')[0].replace(/[^a-z0-9]+/gi, '-')}`).catch(() => {});
      }
      throw error;
    }
  } finally {
    try {
      await session.unload();
    } finally {
      await context.close();
      if (video) await video.saveAs(videoPath);
    }
  }
}

async function closeFixtureContext(context) {
  try {
    await unloadFixtureDocuments(context);
  } finally {
    await context.close();
  }
}

registerIOSPwaTests(test, withPage);
registerDuoTests(test, withPage);
registerWhatsNewTests(test, withPage);
registerBotsTests(test, withPage);
registerFloatingChatTests(test, withPage);
registerPRTemplateTests(test, withPage);
registerSupervisorTests(test, withPage);
registerTicketInputTests(test, withPage);
registerWorkflowPolishTests(test, withPage);
registerReviewQueueTests(test, withPage);

// Bindings are used only to locate existing controls; tests never call mutating
// component methods or replace application state. :visible excludes x-show's inactive UI.
const model = (page, name) => page.locator(`[x-model="${name}"]:visible`);
const newView = page => page.locator('#new-view');
const newProject = page => newView(page).getByRole('button', { name: /^Project / });
async function openNewPath(page) {
  const trigger = newProject(page);
  if (await trigger.getAttribute('aria-expanded') !== 'true') await trigger.click();
  return newView(page).getByRole('textbox', { name: 'Repository path', exact: true });
}
async function openNewBranch(page, baseBranch = false) {
  const trigger = newView(page).getByRole('button', { name: /^Branch / });
  if (await trigger.isVisible() && await trigger.getAttribute('aria-expanded') !== 'true') await trigger.click();
  if (baseBranch) {
    const details = newView(page).locator('.new-base-branch');
    if (await details.getAttribute('open') === null) await details.locator('summary').click();
  }
  return newView(page).locator(baseBranch ? '#new-base-branch' : '#new-branch');
}
// Desktop Run settings live in a popover under the header's Run settings button.
async function openRunSettings(page) {
  const trigger = page.locator('[data-ticket-meta]').getByRole('button', { name: 'Run settings', exact: true });
  if (await trigger.getAttribute('aria-expanded') !== 'true') await trigger.click();
  const popover = page.getByRole('dialog', { name: 'Run settings', exact: true });
  await expect(popover).toBeVisible();
  // The disclosure opens on the next tick; its summary is hidden in the popover.
  await expect(popover.locator('details.detail-disclosure')).toHaveAttribute('open', '');
  return popover.getByRole('region', { name: 'Run settings', exact: true });
}
// The desktop picks runs in the runs rail; the phone keeps the Run select.
const isPhone = page => page.evaluate(() => !!Alpine.$data(document.body).isMobile);
const runSelect = page => page.getByRole('combobox', { name: 'Run', exact: true }).filter({ visible: true });
const runRow = (page, key) => page.locator(`.runs-rail .run-row[data-run-key="${key}"]`).filter({ visible: true });
async function pickRun(page, key) {
  if (await isPhone(page)) await runSelect(page).selectOption(key);
  else await runRow(page, key).click();
}
async function expectRun(page, key) {
  if (await isPhone(page)) await expect(runSelect(page)).toHaveValue(key);
  else await expect(runRow(page, key)).toHaveAttribute('aria-current', 'true');
}
// Newest first, as the phone's Run select lists them.
async function runKeys(page) {
  if (await isPhone(page)) return runSelect(page).locator('option').evaluateAll(els => els.map(el => el.value).filter(Boolean));
  return (await page.locator('.runs-rail .run-row:visible').evaluateAll(els => els.map(el => el.dataset.runKey))).reverse();
}
const phoneNav = page => page.locator('.mobile-bottom-nav');
const phoneDestination = (page, name) => phoneNav(page).getByRole('button', { name, exact: true });
const assistantPage = page => page.getByRole('region', { name: 'Assistant', exact: true });
const phoneFilters = page => page.getByRole('dialog', { name: 'Ticket filters', exact: true });
const phoneFilterButton = page => page.getByRole('button', { name: 'Filters', exact: true });
const phoneStatus = page => phoneFilters(page).getByRole('combobox', { name: 'Status', exact: true });
const phoneFilterSummary = page => page.locator('.mobile-filter-summary');
async function selectPhoneStatus(page, value) {
  await phoneFilterButton(page).click();
  await phoneStatus(page).selectOption(value);
  await phoneFilters(page).getByRole('button', { name: 'Close', exact: true }).click();
}
const phoneRefreshButton = page => phoneFilters(page).getByRole('button', { name: 'Refresh tickets', exact: true });
async function refreshPhoneTickets(page) {
  await phoneFilterButton(page).click();
  await phoneRefreshButton(page).click();
  await expect(phoneFilters(page)).toBeHidden();
}
const phoneSearch = page => page.getByRole('searchbox', { name: 'Search tickets', exact: true });
const phoneColumnSearch = page => page.getByRole('searchbox', { name: 'Search this list', exact: true });
const phoneCount = page => page.locator('.mobile-filter-tools').getByRole('status', { includeHidden: true });
const phoneList = page => page.locator('.mobile-ticket-list');
const phoneRows = page => phoneList(page).locator('.mobile-card:visible');
const phoneCardKey = key => `.mobile-card[data-mobile-ticket-key=${JSON.stringify(key)}]`;
const phoneRow = (page, key) => phoneList(page).locator(`${phoneCardKey(key)}:visible`);
const phoneRowTitles = page => phoneRows(page).locator('.mobile-card-title');
const phoneTile = (page, key) => phoneList(page).locator(`.mobile-ios-tiles button[data-ios-status=${JSON.stringify(key)}]`);
const phoneGroup = (page, label) => phoneList(page).getByRole('heading', { level: 2 }).getByRole('button', { name: label });
async function phoneFoldPoint(control, x = 0.5) {
  // Check the actual hit target without Playwright scrolling it into view.
  await expect(control).toBeInViewport({ ratio: 1 });
  const point = await control.evaluate((el, fraction) => {
    const box = el.getBoundingClientRect(), list = el.closest('.mobile-ticket-list').getBoundingClientRect();
    const x = box.left + box.width * fraction, y = box.top + box.height / 2;
    return box.top >= list.top && box.bottom <= list.bottom && el.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
  }, x);
  assert.ok(point, 'Control must be fully above the dock and accept a tap');
  return point;
}
async function tapPhoneFold(page, control, x) {
  const point = await phoneFoldPoint(control, x);
  await page.touchscreen.tap(point.x, point.y);
}
async function noPageOverflow(page) {
  const duplicateIDs = await page.evaluate(() => {
    const seen = new Set();
    return [...document.querySelectorAll('[id]')].map(el => el.id).filter(id => {
      if (!id) return false;
      if (seen.has(id)) return true;
      seen.add(id);
      return false;
    });
  });
  assert.deepEqual(duplicateIDs, [], 'Shared layouts must not duplicate DOM IDs');
  const dimensions = await page.evaluate(() => ({ viewport: innerWidth,
    html: document.documentElement.scrollWidth, body: document.body.scrollWidth }));
  assert.ok(dimensions.html <= dimensions.viewport + 1 && dimensions.body <= dimensions.viewport + 1,
    `Page-level horizontal overflow: ${JSON.stringify(dimensions)}`);
}
async function backToBoard(page) {
  await routeTo(page, '#/');
  await page.waitForFunction(() => !Alpine.$data(document.body).selectedTicket && !Alpine.$data(document.body).selectedEpic);
  if (page.viewportSize().width < 768) {
    // State settles before Alpine's x-show frame. Do not act on controls from
    // the outgoing detail shell while the board is becoming visible.
    await expect(page.locator('.mobile-detail')).toBeHidden();
    await expect(page.locator('.mobile-epic')).toBeHidden();
  }
}

async function desktopCardAction(page, id, name) {
  const card = page.locator(`[data-ticket-id=${JSON.stringify(id)}]`);
  await card.getByRole('button', { name: 'More actions', exact: true }).click();
  return card.locator('.card-menu').getByText(name, { exact: true });
}

async function openTicketStartForm(page, id) {
  if (page.viewportSize().width < 768) {
    await openTicket(page, id);
    await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).click();
    await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Set up and run…', exact: true }).click();
  } else {
    // The card still opens the start form for a managed draft; the header previews saved settings.
    await backToBoard(page);
    await (await desktopCardAction(page, id, 'Run…')).click();
  }
}

// Settings assertions use real DOM controls; component reads below only observe
// state or resolve the catalogue's identity, never perform application actions.
const settingsView = page => page.locator('#settings-view');
const settingsButton = (page, name) => settingsView(page).getByRole('button', { name, exact: true }).filter({ visible: true });
const settingsWrites = fixture => fixture.mutations.filter(m => m.method === 'PUT' && m.path === '/api/config/raw');
const appearanceTheme = page => settingsView(page).getByRole('group', { name: 'Color mode', exact: true });
const themeOption = (page, mode) => appearanceTheme(page).getByRole('button', { name: mode[0].toUpperCase() + mode.slice(1), exact: true });
const cycleTheme = page => page.getByRole('button', { name: 'Cycle theme', exact: true }).filter({ visible: true });
const themeWrite = theme => ({ method: 'PUT', path: '/api/config/theme', body: { theme } });
async function expectTheme(page, preference, palette = preference) {
  const root = page.locator('html');
  await expect(root).toHaveAttribute('data-theme-preference', preference);
  await expect(root).toHaveAttribute('data-theme', palette);
  await expect(root).toHaveCSS('color-scheme', palette);
}
const settingsSearch = page => page.locator('#settings-search:visible, #settings-search-compact:visible');
async function settingsSection(page, key) {
  const compact = page.locator('#settings-mobile-section');
  const mobile = settingsView(page).locator('.mobile-settings-index');
  if (await page.locator('#settings-view.mobile-settings').isVisible()) {
    if (!(await settingsView(page).getByRole('heading', { name: 'Settings', exact: true }).isVisible())) {
      await settingsView(page).locator('[data-settings-list-back]').click();
    }
    await mobile.locator(`[data-settings-open-section="${key}"]`).click();
  } else if (await compact.isVisible()) await compact.selectOption(key);
  else await page.getByRole('navigation', { name: 'Settings sections' }).getByRole('button').filter({ has: page.locator(`[x-text="sectionTitle(key)"]`, { hasText: ({ web: 'Server & access', plannotator: 'Review', display: 'Appearance' })[key] || key.charAt(0).toUpperCase() + key.slice(1) }) }).click();
  await page.waitForURL('**/#/settings/' + key);
  await ready(page);
}
async function settingsField(page, key) {
  const id = await page.evaluate(key => {
    const app = Alpine.$data(document.body);
    const field = app.settingsFieldCatalogue().find(f => JSON.stringify(f.key) === JSON.stringify(key));
    const dynamicID = app.settingsFieldID(key);
    return document.getElementById(dynamicID) ? dynamicID : field?.target || dynamicID;
  }, key);
  return page.locator(`[id=${JSON.stringify(id)}]`);
}
async function settingsReveal(page, query, context) {
  await settingsSearch(page).fill(query);
  const results = page.getByRole('region', { name: 'Settings search results' });
  await visible(results);
  const result = results.getByRole('button').filter({ hasText: context });
  await expect(result, `Expected one result for ${query} / ${context}`).toHaveCount(1);
  await result.click();
  await ready(page);
  assert.equal(await settingsSearch(page).inputValue(), '');
  await inViewport(page.locator(':focus'));
}
async function openSettingsDetails(locator) {
  const ancestors = await locator.evaluate(el => {
    const paths = [];
    for (let p = el.parentElement; p; p = p.parentElement) if (p.tagName === 'DETAILS' && !p.open) {
      const all = [...document.querySelectorAll('details')]; paths.unshift(all.indexOf(p));
    }
    return paths;
  });
  for (const index of ancestors) await locator.page().locator('details').nth(index).locator(':scope > summary').click();
  await visible(locator);
}
async function settingsReadable(page) {
  const failures = await settingsView(page).evaluate(root => {
    const rgb = text => {
      const match = text.match(/[\d.]+/g).map(Number);
      return [match[0], match[1], match[2], match[3] ?? 1];
    };
    const blend = (front, back) => front.slice(0, 3).map((c, i) => c * front[3] + back[i] * (1 - front[3])).concat(1);
    const background = el => {
      const chain = [];
      for (let p = el; p; p = p.parentElement) chain.unshift(p);
      return chain.reduce((color, node) => blend(rgb(getComputedStyle(node).backgroundColor), color), [255, 255, 255, 1]);
    };
    const lum = color => color.slice(0, 3).map(c => c / 255).map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4).reduce((n, v, i) => n + v * [.2126, .7152, .0722][i], 0);
    const ratio = (a, b) => (Math.max(lum(a), lum(b)) + .05) / (Math.min(lum(a), lum(b)) + .05);
    return [...root.querySelectorAll('.settings-content label, .settings-help, .settings-content .text-tx-4, .settings-content .text-tx-faint')]
      .filter(el => el.checkVisibility() && el.textContent.trim() && !el.closest('button, summary'))
      .map(el => ({ text: el.textContent.trim().slice(0, 100), ratio: ratio(blend(rgb(getComputedStyle(el).color), background(el)), background(el)) }))
      .filter(item => item.ratio < 4.5);
  });
  assert.deepEqual(failures, [], 'Settings labels and help must have at least 4.5:1 computed contrast');
}
async function settingsKeyboardFocus(locator) {
  await locator.scrollIntoViewIfNeeded();
  await locator.page().keyboard.press('Tab');
  await locator.focus();
  await expect(locator).toBeFocused();
  await inViewport(locator);
  const focus = await locator.evaluate(el => {
    const style = getComputedStyle(el);
    const rgb = value => value.match(/[\d.]+/g).map(Number);
    const lum = channels => channels.slice(0, 3).map(c => c / 255).map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4).reduce((n, v, i) => n + v * [.2126, .7152, .0722][i], 0);
    let background = [255, 255, 255];
    const ancestors = [];
    for (let p = el.parentElement; p; p = p.parentElement) ancestors.unshift(p);
    for (const p of ancestors) {
      const color = rgb(getComputedStyle(p).backgroundColor), alpha = color[3] ?? 1;
      background = background.map((v, i) => color[i] * alpha + v * (1 - alpha));
    }
    const outline = style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0;
    const indicator = outline ? rgb(style.outlineColor) : rgb(style.boxShadow.match(/rgba?\([^)]*\)/)?.[0] || 'rgb(0, 0, 0)');
    const alpha = indicator[3] ?? 1;
    const foreground = indicator.slice(0, 3).map((v, i) => v * alpha + background[i] * (1 - alpha));
    const ratio = (Math.max(lum(foreground), lum(background)) + .05) / (Math.min(lum(foreground), lum(background)) + .05);
    return { visible: el.matches(':focus-visible'), outline, shadow: style.boxShadow !== 'none', ratio };
  });
  assert.ok(focus.visible && (focus.outline || focus.shadow), `Immediate keyboard focus indicator required: ${JSON.stringify(focus)}`);
  assert.ok(focus.ratio >= 3, `Settings focus indicator contrast must reach 3:1: ${JSON.stringify(focus)}`);
}

const projectCards = page => settingsView(page).locator('.settings-project');
const projectCard = (page, name) => projectCards(page).and(page.locator(`[data-settings-project=${JSON.stringify(name)}]`));
const projectChoice = (page, name) => settingsView(page).getByRole('table').getByRole('button', { name, exact: true });
const projectInput = (card, name) => card.getByRole('textbox', { name, exact: true });
const originalProject = 'Fixture repository';
const renamedProject = 'Platform Lab';
const projectPath = '~/src/fixture-service';
const resolvedProjectPath = '/fixtures/home/src/fixture-service';
const projectSettingsRaw = settingsRaw
  .replace('projects:\n  Fixture repository:', `  expedited:\n    - stage: code\n      on_success: done\n      on_failure: paused\nprojects:\n  ${originalProject}: # kept project comment`)
  .replace('/fixtures/repository-with-a-long-name', projectPath)
  .replace('    notify_channels: [hook]', `    notify: []\n    notify_channels: [hook]\n    hooks:\n      stage_start:\n        - run: echo never-search-project-hook # kept hook comment`);
const projectSettingsOptions = {
  rawConfig: projectSettingsRaw,
  config: { projects: [{ name: originalProject, path: projectPath, resolved_path: resolvedProjectPath,
    pipeline: 'standard', agent: 'fixture-agent', branch_prefix: 'fixture', notify: [], notify_channels: ['hook'] }],
    pipelines: ['expedited', 'standard'], pipeline_infos: [{ name: 'expedited', stages: ['code'] }, { name: 'standard', stages: ['plan', 'code'] }] },
  records: [ticket('kon-draft', 'Primary draft', { path: resolvedProjectPath }),
    ticket('kon-archived', 'Archived fixture', { path: resolvedProjectPath, status: 'done', archived_at: stamp })],
};
async function openProjectCard(card) {
  if (!(await projectInput(card, 'Repository path').isVisible())) {
    const id = await card.getAttribute('id');
    await settingsView(card.page()).locator(`button[aria-controls=${JSON.stringify(id)}]`).click();
    await expect(card.getByRole('heading', { level: 2 })).toBeFocused();
  }
  await expect(projectInput(card, 'Repository path')).toBeVisible();
}
async function saveProjects(page) {
  await settingsButton(page, 'Save & reload').click();
  await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
}
async function confirmProjectDeletion(card, accept) {
  const page = card.page();
  const handled = page.waitForEvent('dialog').then(async dialog => {
    await (accept ? dialog.accept() : dialog.dismiss());
    assert.equal(dialog.type(), 'confirm');
  });
  await Promise.all([handled, card.getByRole('button', { name: 'Delete project', exact: true }).click()]);
}

for (const [width, theme] of [[390, 'dark'], [1440, 'light']]) {
  const options = { ...projectSettingsOptions, hasTouch: width < 768, sidebar: true };
  test(`Settings Projects CRUD, nested search focus, review and discard / ${width}px`, { timeout: 45000 }, async t => {
    const addedName = width < 768 ? '__v_isReactive' : 'Release Engineering';
    await withPage(t, width, theme, async (page, fixture) => {
      await routeTo(page, '#/settings/projects');
      const original = projectCard(page, originalProject);
      await openProjectCard(original);
      const repository = await projectInput(original, 'Repository path').elementHandle();
      const nameField = await projectInput(original, 'Project name').elementHandle();
      await nameField.fill(renamedProject);
      await nameField.press('Tab');
      const renamed = projectCard(page, renamedProject);
      await expect(projectInput(renamed, 'Repository path')).toHaveValue(projectPath);
      assert.equal(await repository.evaluate(el => el.isConnected), true, 'Rename retains the existing card DOM');
      await renamed.getByRole('button', { name: 'Close details', exact: true }).click();
      await expect(projectChoice(page, renamedProject)).toBeFocused();
      await expect(projectInput(renamed, 'Repository path')).toBeHidden();
      const modePath = `projects.${renamedProject}.branch_naming.mode`;
      await settingsReveal(page, modePath, /Platform Lab/);
      const mode = renamed.getByRole('combobox', { name: 'Branch naming', exact: true });
      await expect(mode).toBeFocused();
      await mode.selectOption('off');
      await projectInput(renamed, 'Repository path').fill('~/src/moved-fixture-service');
      await settingsSearch(page).fill('never-search-project-hook');
      const results = page.getByRole('region', { name: 'Settings search results' });
      await expect(results.getByText('No settings match this search.', { exact: true })).toBeVisible();
      await results.getByRole('button', { name: 'Clear search', exact: true }).click();

      await settingsButton(page, 'Add project').click();
      await expect(projectCards(page)).toHaveCount(2);
      const addedID = await projectCard(page, '').getAttribute('id');
      const added = page.locator(`[id=${JSON.stringify(addedID)}]`);
      await expect(projectInput(added, 'Project name')).toBeFocused();
      await openProjectCard(added);
      await projectInput(added, 'Project name').fill(addedName);
      await projectInput(added, 'Repository path').fill('/fixtures/release-tooling');
      await added.getByRole('combobox', { name: 'Workflow', exact: true }).selectOption('expedited');
      await added.getByRole('combobox', { name: 'Epic child workflow', exact: true }).selectOption('standard');
      await added.getByRole('combobox', { name: 'Agent', exact: true }).selectOption('draft-only');
      await projectInput(added, 'Ticket ID prefix').fill('rel');
      await projectInput(added, 'Branch prefix').fill('release');
      await added.getByRole('group', { name: 'Notification statuses', exact: true }).getByRole('button', { name: 'done', exact: true }).click();
      await added.getByRole('group', { name: 'Notification destinations', exact: true }).getByRole('button', { name: 'Silence', exact: true }).click();
      const diff = page.locator('#settings-review-diff');
      if (!(await diff.isVisible())) await settingsButton(page, 'Review changes').click();
      await expect(diff).toContainText(`projects[${JSON.stringify(addedName)}]`);
      await expect(diff).toContainText('release');
      assert.deepEqual(fixture.mutations, [], 'Review does not save the draft');
      await saveProjects(page);
      const [write] = settingsWrites(fixture);
      assert.equal(settingsWrites(fixture).length, 1);
      assert.equal(write.body.expected_content, projectSettingsRaw);
      assert.equal(fixture.rawConfig, write.body.content);
      const saved = yaml.parse(fixture.rawConfig);
      assert.equal(saved.projects[originalProject], undefined);
      assert.deepEqual(saved.projects[addedName], { path: '/fixtures/release-tooling', pipeline: 'expedited',
        epic_child_pipeline: 'standard', agent: 'draft-only', prefix: 'rel', branch_prefix: 'release', notify: ['done'], notify_channels: ['none'] });
      assert.equal(saved.projects[renamedProject].path, '~/src/moved-fixture-service');
      assert.deepEqual(saved.projects[renamedProject].branch_naming, { mode: 'off' });
      assert.deepEqual(saved.projects[renamedProject].notify, [], 'A rename preserves explicit Off');
      assert.deepEqual(saved.projects[renamedProject].notify_channels, ['hook']);
      assert.deepEqual(saved.projects[renamedProject].hooks, yaml.parse(projectSettingsRaw).projects[originalProject].hooks);
      assert.match(fixture.rawConfig, /# kept project comment/);
      assert.match(fixture.rawConfig, /# kept hook comment/);
      assert.match(fixture.rawConfig, /environment: \*shared_environment/);

      const release = projectCard(page, addedName);
      await openProjectCard(release);
      await confirmProjectDeletion(release, false);
      await expect(release).toBeVisible();
      await confirmProjectDeletion(release, true);
      await expect(release).toHaveCount(0);
      assert.equal(fixture.mutations.length, 1, 'Confirmed deletion is still only a draft');
      await settingsButton(page, 'Discard').click();
      await openProjectCard(release);
      await expect(projectInput(release, 'Repository path')).toHaveValue('/fixtures/release-tooling');
      await confirmProjectDeletion(release, true);
      await saveProjects(page);
      assert.equal(settingsWrites(fixture).length, 2);
      assert.equal(settingsWrites(fixture)[1].body.expected_content, write.body.content);
      assert.deepEqual(Object.keys(yaml.parse(fixture.rawConfig).projects), [renamedProject]);
      assert.deepEqual(fixture.config.projects.map(p => p.name), [renamedProject]);
      await expect(projectCards(page)).toHaveCount(1);
      await expect(projectChoice(page, renamedProject)).toBeVisible();
      await noPageOverflow(page);
      assert.deepEqual(fixture.mutations, settingsWrites(fixture), 'Settings Projects must never write a ticket');
    }, options);
  });

  test(`Settings Projects stale, rejected and partial saves / ${width}px`, { timeout: 30000 }, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await routeTo(page, '#/settings/projects');
      const original = projectCard(page, originalProject);
      await openProjectCard(original);
      const branch = projectInput(original, 'Branch prefix');
      await branch.fill('local-draft');
      const appliedBefore = structuredClone(fixture.config);
      const external = projectSettingsRaw + '# external edit\n';
      fixture.rawConfig = external;
      await saveProjects(page);
      const error = text => settingsView(page).getByRole('alert').filter({ hasText: text });
      await expect(error(/changed on disk/)).toBeVisible();
      await expect(branch).toHaveValue('local-draft');
      assert.equal(fixture.rawConfig, external);
      assert.deepEqual(fixture.mutations, [], 'Stale preflight must not send a PUT');
      assert.deepEqual(fixture.config, appliedBefore);

      await page.reload({ waitUntil: 'domcontentloaded' });
      await ready(page);
      await openProjectCard(original);
      await branch.fill('local-draft');
      fixture.behavior.saveResponse = { status: 400, body: { error: 'Fixture rejected project settings' } };
      await saveProjects(page);
      await expect(error('Fixture rejected project settings')).toBeVisible();
      await expect(branch).toHaveValue('local-draft');
      assert.equal(settingsWrites(fixture).length, 1);
      assert.equal(fixture.rawConfig, external);
      assert.deepEqual(fixture.config, appliedBefore);

      fixture.behavior.saveResponse = { status: 500, body: { code: 'config_saved_reload_failed', error: 'Fixture saved project but reload failed' } };
      await saveProjects(page);
      const warning = error('Fixture saved project but reload failed');
      await expect(warning).toBeVisible();
      await openProjectCard(original);
      await expect(branch).toHaveValue('local-draft');
      assert.equal(settingsWrites(fixture).length, 2, 'A partial save is not retried automatically');
      const persisted = fixture.rawConfig;
      assert.equal(yaml.parse(persisted).projects[originalProject].branch_prefix, 'local-draft');
      assert.match(persisted, /# external edit/);
      assert.deepEqual(fixture.config, appliedBefore, 'A persisted file is not an applied snapshot');
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).configCache.projects[0].branch_prefix), 'fixture');

      fixture.behavior.saveResponse = null;
      await settingsButton(page, 'Retry apply').click();
      await expect(warning).toBeHidden();
      await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
      assert.deepEqual(settingsWrites(fixture).map(m => m.body.expected_content), [external, external, persisted]);
      assert.deepEqual(fixture.configWrites, [persisted, persisted]);
      assert.equal(fixture.config.projects[0].branch_prefix, 'local-draft');
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).configCache.projects[0].branch_prefix), 'local-draft');
      assert.equal(fixture.config.projects[0].resolved_path, resolvedProjectPath);
      assert.deepEqual(fixture.config.projects[0].notify, []);
      assert.equal(fixture.config.revision, appliedBefore.revision + 1);
      assert.deepEqual(fixture.mutations, settingsWrites(fixture));
    }, options);
  });

  for (const view of ['Board', 'Archive', 'Stats', 'New']) {
    // Each observer lives for less than the 30s background polling period.
    test(`Settings Projects cross-session reload with ${view} open / ${width}px`, { timeout: 25000 }, async t => {
      await withPage(t, width, theme, async (writer, fixture) => {
        await routeTo(writer, '#/settings/projects');
        const card = projectCards(writer);
        await openProjectCard(card);
        await projectInput(card, 'Project name').fill(renamedProject);
        await expect(projectInput(projectCard(writer, renamedProject), 'Project name')).toHaveValue(renamedProject);
        await card.getByRole('combobox', { name: 'Workflow', exact: true }).selectOption('expedited');
        assert.deepEqual(fixture.mutations, [], 'Unsaved edits are local to the writer');

        const mobile = width < 768;
        const context = await browser.newContext({ viewport: { width, height: 900 }, colorScheme: theme, hasTouch: mobile,
          serviceWorkers: 'block', reducedMotion: 'reduce', locale: 'en-US', timezoneId: 'UTC' });
        const hash = view === 'Board' ? '#/' : `#/${view.toLowerCase()}`;
        const observer = fixtureSession(context, fixtureEnvironment, { hash, sidebar: true, testName: `${t.fullName} (observer)` }, fixture);
        try {
          const page = await observer.preparePage();
          await observer.navigate(page);
          const boardProject = phoneFilters(page).getByRole('combobox', { name: 'Project', exact: true });
          const boardSearch = page.getByRole('textbox', { name: 'Search tickets', exact: true });
          const boardProjectRow = name => page.getByRole('checkbox').and(page.getByTitle(name, { exact: true }));
          const typedProject = `project:=${JSON.stringify(originalProject)}`;
          const boardRow = id => mobile ? phoneRow(page, id) : page.locator(`#board-cols [data-ticket-id=${JSON.stringify(id)}]`);
          const archiveRow = page.getByRole('region', { name: 'Archived tickets', exact: true }).getByTitle('Archived fixture', { exact: true });
          const archiveFilters = page.getByRole('group', { name: 'Archive filters', exact: true });
          const archiveChip = name => archiveFilters.getByRole('button', { name, exact: true });
          const archiveSelect = page.getByRole('combobox', { name: 'Filter by project', exact: true });
          const archiveProject = name => mobile
            ? page.getByRole('dialog', { name: 'Project', exact: true }).getByRole('button', { name, exact: true })
            : projectOption(archiveSelect, name);
          const stats = page.locator('#stats-view');
          const statsProject = stats.getByRole('combobox', { name: 'Project', exact: true });
          const projectOption = (control, name) => control.locator(`option[value=${JSON.stringify(name)}]`);
          const newPath = page.locator('#new-path');
          const suggestion = newView(page).getByRole('group', { name: 'Configured projects' }).getByRole('button');
          const pipelineLabel = page.locator('#new-pipeline');
          if (view === 'Board') {
            await expect(boardRow('kon-draft')).toBeVisible();
            await expect(boardRow(longID)).toBeVisible();
            if (mobile) {
              await phoneFilterButton(page).click();
              await boardProject.selectOption(originalProject);
            } else {
              await boardSearch.fill(typedProject);
              await expect(boardRow(longID)).toBeHidden();
            }
          } else if (view === 'Archive') {
            await expect(archiveRow).toBeVisible();
            if (mobile) {
              await archiveChip('Project').click();
              await archiveProject(originalProject).click();
            } else await archiveSelect.selectOption(originalProject);
            if (mobile) await expect(archiveChip('Project: ' + originalProject)).toBeVisible();
            else await expect(archiveSelect).toHaveValue(originalProject);
          } else if (view === 'Stats') {
            await expect(stats).toHaveAttribute('data-stats-ready', 'true');
            await Promise.all([
              page.waitForResponse(r => new URL(r.url()).searchParams.get('project') === originalProject),
              statsProject.selectOption(originalProject),
            ]);
          } else {
            await model(page, 'createForm.title').fill('Unsubmitted cross-session draft');
            await (await openNewPath(page)).fill(resolvedProjectPath);
            await expect(suggestion).toContainText(originalProject);
            await expect(newProject(page)).toHaveAccessibleName('Project ' + originalProject);
            await expect(pipelineLabel).toHaveAccessibleDescription('Use project default (standard)');
          }

          const documentNavigations = [];
          page.on('request', request => { if (request.isNavigationRequest()) documentNavigations.push(request.url()); });
          await saveProjects(writer);
          assert.equal(settingsWrites(fixture).length, 1);
          assert.equal(fixture.config.projects[0].name, renamedProject);
          const [response] = await Promise.all([
            page.waitForResponse(r => r.url() === base + '/api/config' && r.request().method() === 'GET'),
            view === 'Stats' ? page.waitForRequest(r => new URL(r.url()).pathname === '/api/stats') : null,
            emitAutomationEvent(page, 'config_reloaded'),
          ]);
          assert.equal(response.status(), 200);

          // Prove that the already-open UI consumed the reload before moving
          // to another route, reopening a picker, or waiting for a poll.
          if (view === 'Board') {
            if (mobile) {
              await expect(projectOption(boardProject, originalProject)).toHaveCount(0);
              await expect(boardProject).toHaveValue('');
              await expect(projectOption(boardProject, renamedProject)).toHaveText(renamedProject);
              await boardProject.selectOption(renamedProject);
              await phoneFilters(page).getByRole('button', { name: 'Close', exact: true }).click();
            } else {
              await expect(boardSearch).toHaveValue(typedProject);
              await expect(boardRow('kon-draft')).toBeHidden();
              await boardSearch.fill('');
              await boardFilterToggle(page).click();
              await openBoardFacet(page, 'Project');
              await expect(boardProjectRow(originalProject)).toHaveCount(0);
              await boardProjectRow(renamedProject).click();
            }
            await expect(boardRow('kon-draft')).toBeVisible();
            await expect(boardRow(longID)).toBeHidden();
          } else if (view === 'Archive') {
            await expect(archiveRow).toBeVisible();
            if (mobile) {
              await expect(archiveChip('Project')).toBeVisible();
              await archiveChip('Project').click();
            } else await expect(archiveSelect).toHaveValue('');
            await expect(archiveProject(originalProject)).toHaveCount(0);
            if (mobile) await archiveProject(renamedProject).click();
            else await archiveSelect.selectOption(renamedProject);
            await expect(archiveRow).toBeVisible();
            await expect(page.getByRole('region', { name: 'Archived tickets', exact: true }).getByText(renamedProject, { exact: true })).toBeVisible();
            if (!mobile) {
              await expect(archiveSelect).toHaveValue(renamedProject);
              await archiveSelect.selectOption({ value: '' });
              await expect(archiveSelect).toHaveValue('');
              await expect(archiveRow).toBeVisible();
            }
          } else if (view === 'Stats') {
            await expect(projectOption(statsProject, originalProject)).toHaveCount(0);
            await expect(statsProject).toHaveValue('');
            await expect(projectOption(statsProject, renamedProject)).toHaveText(renamedProject);
            await Promise.all([
              page.waitForRequest(r => {
                const url = new URL(r.url());
                return url.pathname === '/api/stats' && url.searchParams.get('project') === renamedProject;
              }),
              statsProject.selectOption(renamedProject),
            ]);
          } else {
            await expect(suggestion).toContainText(renamedProject);
            await expect(suggestion.locator('small')).toHaveText(projectPath);
            await expect(newProject(page)).toHaveAccessibleName('Project ' + renamedProject);
            await expect(pipelineLabel).toHaveAccessibleDescription('Use project default (expedited)');
            await expect(newPath).toHaveValue(resolvedProjectPath);
            await expect(model(page, 'createForm.title')).toHaveValue('Unsubmitted cross-session draft');
          }
          assert.equal(new URL(page.url()).hash, hash);
          assert.deepEqual(documentNavigations, [], 'The observer did not reload the page');
          assert.deepEqual(fixture.mutations, settingsWrites(fixture), 'The observer did not write any tickets');
        } finally {
          try { await observer.unload(); }
          finally { await context.close(); }
        }
      }, options);
    });
  }
}

test('Settings Projects mobile Board keeps a basename found in the refreshed snapshot', async t => {
  const name = 'fixture-service';
  const matching = ticket('kon-basename', 'Newly listed ticket', { path: '/fixtures/other/' + name });
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await expect(phoneRow(page, 'kon-draft')).toBeVisible();
    await phoneFilterButton(page).click();
    const project = phoneFilters(page).getByRole('combobox', { name: 'Project', exact: true });
    await project.selectOption(name);
    await expect(phoneRow(page, 'kon-draft')).toBeHidden();

    const held = fixture.holdSnapshot();
    try {
      fixture.config.projects = [];
      fixture.config.revision++;
      fixture.records.set(`primary/${matching.id}`, matching);
      await emitAutomationEvent(page, 'config_reloaded');
      await held.started;
      await expect(project).toHaveValue(name);
      held.release();
      await page.waitForFunction(() => !Alpine.$data(document.body).ticketsRefreshing);
      await expect(project).toHaveValue(name);
      await phoneFilters(page).getByRole('button', { name: 'Close', exact: true }).click();
      await expect(phoneRow(page, matching.id)).toBeVisible();
      await expect(phoneRow(page, 'kon-draft')).toBeHidden();
    } finally { held.release(); }
  }, { config: { projects: [{ name, path: '/fixtures/previous-checkout' }] } });
});

for (const draft of ['graph', 'legacy', 'omitted']) test(`Settings plugin workflow shows the applied graph when the disk draft is ${draft}`, async t => {
  const graph = id => ({ version: 2, entry: id, nodes: [{ id, type: 'end', status: 'done' }], edges: [] });
  const diskPipeline = draft === 'graph' ? JSON.stringify(graph('disk-end')) : '[{stage: implement}]';
  const rawConfig = draft === 'omitted' ? settingsRaw : settingsRaw.replace('pipelines:\n', `pipelines:\n  plugin-graph: ${diskPipeline}\n`);
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/pipelines');
    const active = settingsView(page).getByText(/^Active graph/);
    await expect(active).toBeVisible();
    await expect(active).toContainText('Entry: applied-end');
    await expect(active).not.toContainText('disk-end');
    assert.deepEqual(fixture.mutations, []);
  }, { rawConfig, config: { pipelines: ['standard', 'plugin-graph'],
    pipeline_infos: [{ name: 'plugin-graph', graph_definition: graph('applied-end') }] } });
});

for (const width of [390, 1280]) test(`Settings shows the inherited web token file at ${width}px`, async t => {
  const path = '/run/kontora-token';
  const rawConfig = `web: { ! <<: { token: { file: ${path} } } }\n`;
  await withPage(t, width, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/web');
    const view = settingsView(page);
    const token = view.getByRole('textbox', { name: 'Access token file', exact: true });
    await expect(token).toHaveValue(path);
    await expect(token).not.toBeEditable();
    await expect(token).toHaveAccessibleDescription(/On the daemon host, run kontora config edit --config PATH/);
    await expect(view.getByText(/Startup fails if the file cannot supply a valid token/)).toBeVisible();
    await expect(view.getByRole('button', { name: 'Show access token' })).toHaveCount(0);
    await view.getByRole('radio', { name: 'All interfaces', exact: true }).check();
    await expect(view.getByRole('heading', { name: 'Non-loopback address with a token file' })).toBeVisible();
    await view.getByLabel('Port', { exact: true }).fill('9090');
    await settingsButton(page, 'Save & reload').click();
    await expect(view.getByRole('alert')).toContainText('Saving would change a YAML merge key');
    assert.deepEqual(settingsWrites(fixture), []);
  }, { rawConfig });
});

test('Settings plugin notification preview shows descriptor fields and preserves with on save', async t => {
  const rawConfig = settingsRaw.replace('    telegram:\n', `    plugin:\n      type: example/post\n      secret_env: FIXTURE_PLUGIN_TOKEN\n      with:\n        destination: 'fixture-private-destination' # keep destination\n        token: fixture-private-token\n    telegram:\n`);
  const channel_types = [{ type: 'example/post', plugin: 'example', secret: true, fields: [
    { name: 'destination', type: 'string', required: true, enum: ['ops, mail', 'dev'] }, { name: 'token', type: 'string', sensitive: true },
  ] }];
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/notifications');
    const card = page.getByRole('region', { name: 'plugin notification channel' });
    await card.getByLabel('Credential source').selectOption('file');
    await card.getByRole('textbox', { name: 'plugin credential file' }).fill('/fixtures/plugin-token');
    await expect(settingsView(page)).not.toContainText('fixture-private');
    await expect(card.getByText(/destination: string.*required.*allowed: "ops, mail", "dev"/)).toBeVisible();
    await expect(card.getByText(/token: string.*sensitive/)).toBeVisible();
    await settingsButton(page, 'Save & reload').click();
    await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
    assert.equal(settingsWrites(fixture).length, 1);
    assert.equal(settingsWrites(fixture)[0].body.expected_content, rawConfig);
    const before = yaml.parse(rawConfig).notifications.channels.plugin;
    assert.deepEqual(yaml.parse(fixture.rawConfig).notifications.channels.plugin,
      { type: before.type, secret_file: '/fixtures/plugin-token', with: before.with });
    assert.match(fixture.rawConfig, /destination: 'fixture-private-destination' # keep destination/);
  }, { rawConfig, config: { channel_types } });
});

test('Settings notification removal clears unsaved channel drafts before re-adding the same name', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/notifications');
    const card = page.getByRole('region', { name: 'scratch notification channel' });
    const type = card.getByRole('combobox', { name: 'scratch channel type' });
    const source = card.getByLabel('Credential source');
    const header = card.getByRole('textbox', { name: 'scratch new header name' });
    const add = async () => {
      await settingsButton(page, 'Add channel').click();
      const name = page.getByRole('textbox', { name: 'New channel name' });
      await name.fill('scratch');
      await name.press('Enter');
    };
    await add();
    await source.selectOption('file');
    await type.selectOption('webhook');
    await card.getByRole('button', { name: 'add header' }).click();
    await header.fill('X-Saved-In-Draft');
    await header.press('Enter');
    const value = card.getByRole('textbox', { name: 'scratch X-Saved-In-Draft', exact: true });
    await value.fill('draft value');
    await expect(value).toBeVisible();
    await card.getByRole('button', { name: 'add header' }).click();
    await header.fill('X-Unsaved');
    await card.getByRole('button', { name: 'Remove scratch' }).click();
    await expect(card).toHaveCount(0);
    assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
    await add();
    await expect(type).toHaveValue('telegram');
    await expect(source).toHaveValue('env');
    await type.selectOption('webhook');
    await expect(value).toHaveCount(0);
    await expect(header).toBeHidden();
    await card.getByRole('button', { name: 'add header' }).click();
    await expect(header).toHaveValue('');
    assert.deepEqual(fixture.mutations, []);
    assert.equal(fixture.rawConfig, settingsRaw);
  }, { rawConfig: settingsRaw });
});

// Runs only against the embedded asset server and the deny-by-default fixture.
describe('Settings configuration workflows', { concurrency: 2 }, () => {
  for (const width of [1440, 390]) for (const theme of themes) {
    const options = { rawConfig: settingsRaw };
    test(`Settings all sections, read-only workflows, contrast and IDs / ${width}px / ${theme}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings');
        await expect(settingsView(page).getByRole('heading', { name: 'General', exact: true })).toBeVisible();
        assert.equal(new URL(page.url()).hash, '#/settings/general');
        const worker = page.locator('#gen-max_concurrent_agents');
        await worker.scrollIntoViewIfNeeded();
        await inViewport(worker);
        assert.equal(await worker.inputValue(), '3');
        assert.ok((await worker.boundingBox()).height >= (width < 768 ? 44 : 40), 'Settings control target height');
        if (width < 768) assert.ok(parseFloat(await worker.evaluate(el => getComputedStyle(el).fontSize)) >= 16, 'Phone fields do not trigger text zoom');
        const supervisor = page.locator('#gen-max_concurrent_epic_supervisors');
        assert.equal(await supervisor.inputValue(), '9007199254740993');
        await settingsKeyboardFocus(worker);
        await settingsReadable(page);
        const sections = [
          ['environment', 'Environment', () => page.getByRole('textbox', { name: 'FIXTURE_MODE value', exact: true })],
          ['agents', 'Agents', () => settingsView(page).getByRole('button', { name: 'fixture-agent', exact: true })],
          ['stages', 'Stages', () => settingsButton(page, 'Add stage')],
          ['pipelines', 'Pipelines', () => settingsView(page).locator('.settings-pipeline-flow')],
          ['projects', 'Projects', () => settingsButton(page, 'Add project')],
          ['web', 'Server & access', () => page.locator('#web-host')],
          ['assistant', 'Assistant', () => page.locator('#settings-assistant-agent:visible, #settings-assistant-agent-fallback:visible')],
          ['plannotator', 'Review', () => page.locator('#pl-binary')],
          ['notifications', 'Notifications', () => settingsView(page).getByRole('switch').first()],
          ['statuses', 'Statuses', () => settingsButton(page, 'Add status')],
          ['display', 'Appearance', () => settingsView(page).getByRole('switch', { name: 'Workflow badges', exact: true })],
        ];
        for (const [key, title, control] of sections) {
          await settingsSection(page, key);
          await expect(settingsView(page).getByRole('heading', { name: title, exact: true, level: 1 })).toBeVisible();
          await control().scrollIntoViewIfNeeded();
          await inViewport(control());
          await settingsReadable(page);
          await noPageOverflow(page);
          if (key === 'projects') {
            const card = projectCards(page);
            await openProjectCard(card);
            await expect(projectInput(card, 'Repository path')).toHaveValue('/fixtures/repository-with-a-long-name');
            await settingsReadable(page);
            await noPageOverflow(page);
          }
          if (key === 'pipelines') {
            const pane = settingsView(page).locator(`[x-show="settingsSection === 'pipelines'"]`);
            await visible(pane.getByText(/Read-only\. Edit/));
            assert.equal(await pane.locator('input, textarea, select').count(), 0, 'Pipelines remain read-only');
            const ending = pane.locator('.settings-pipeline-ending');
            await ending.scrollIntoViewIfNeeded();
            await inViewport(ending);
            assert.match(await ending.innerText(), /done/);
            if (width === 390) {
              const flow = pane.locator('.settings-pipeline-flow');
              assert.ok(await flow.evaluate(el => el.scrollWidth <= el.clientWidth + 1), 'Phone pipeline ending must not require horizontal scrolling');
              const cards = await pane.locator('.settings-pipeline-card').all();
              assert.ok((await cards[1].boundingBox()).y > (await cards[0].boundingBox()).y, 'Phone pipeline steps are vertical');
            }
          }
        }
        await page.reload({ waitUntil: 'domcontentloaded' });
        await ready(page);
        await expect(settingsView(page).getByRole('heading', { name: 'Appearance', exact: true })).toBeVisible();
        assert.equal(settingsWrites(fixture).length, 0, 'Browsing settings never writes YAML');
      }, options);
    });

    test(`Settings loaded controls reflect autonomy, channel type and method without edits / ${width}px / ${theme}`, async t => {
      const rawConfig = settingsRaw.replace('autonomy: ask', 'autonomy: auto')
        .replace('method: POST', 'method: PATCH')
        .replace("    telegram:\n      type: telegram\n      chat_id: '-1001234567890'\n      secret_env: FIXTURE_BOT_TOKEN", "    mattermost:\n      type: mattermost\n      secret_env: FIXTURE_MATTERMOST_TOKEN");
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/assistant');
        const permissions = page.getByRole('radiogroup', { name: 'Default permission mode', exact: true });
        const auto = permissions.getByRole('radio', { name: /^Auto\b/ });
        const defaults = permissions.getByRole('radio', { name: /^Default: ask first/ });
        await expect(auto).toBeChecked();
        await settingsSection(page, 'notifications');
        await expect(page.getByRole('combobox', { name: 'mattermost channel type', exact: true })).toHaveValue('mattermost');
        const method = await settingsField(page, ['notifications', 'channels', 'hook', 'method']);
        await expect(method).toHaveValue('PATCH');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        assert.equal(settingsWrites(fixture).length, 0);
        await settingsSection(page, 'general');
        await page.locator('#gen-max_concurrent_agents').fill('4');
        await settingsButton(page, 'Save & reload').click();
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        assert.equal(settingsWrites(fixture).length, 1);
        assert.match(fixture.rawConfig, /autonomy: auto/);
        assert.match(fixture.rawConfig, /type: mattermost/);
        assert.match(fixture.rawConfig, /method: PATCH/);
        await settingsSection(page, 'assistant');
        await expect(auto).toBeChecked();
        await permissions.getByRole('radio', { name: /^Read only/ }).check();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.autonomy), 'read');
        await defaults.check();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.autonomy), '');
        await settingsSection(page, 'notifications');
        const channelType = page.getByRole('combobox', { name: 'mattermost channel type', exact: true });
        await expect(channelType).toHaveValue('mattermost');
        await channelType.selectOption('webhook');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.notifications.channels.mattermost.type), 'webhook');
        await expect(method).toHaveValue('PATCH');
        await method.selectOption('PUT');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.notifications.channels.hook.method), 'PUT');
        await noPageOverflow(page);
      }, { rawConfig });
    });

    test(`Settings lowercase webhook methods display canonically without dirtying YAML / ${width}px / ${theme}`, async t => {
      for (const value of ['post', 'put', 'patch']) {
        await withPage(t, width, theme, async (page, fixture) => {
          await routeTo(page, '#/settings/notifications');
          const method = await settingsField(page, ['notifications', 'channels', 'hook', 'method']);
          await expect(method).toHaveValue(value.toUpperCase());
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.notifications.channels.hook.method), value);
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
          assert.equal(settingsWrites(fixture).length, 0);
          await settingsSection(page, 'general');
          await page.locator('#gen-max_concurrent_agents').fill('4');
          await settingsButton(page, 'Save & reload').click();
          await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
          assert.equal(settingsWrites(fixture).length, 1);
          assert.match(fixture.rawConfig, new RegExp(`method: ${value}\\b`));
          await settingsSection(page, 'notifications');
          await expect(method).toHaveValue(value.toUpperCase());
          await method.selectOption('');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.notifications.channels.hook.method), '');
          await expect(method).toHaveValue('');
        }, { rawConfig: settingsRaw.replace('method: POST', `method: ${value}`) });
      }
    });

    test(`Settings unfinished stage drafts hide clean-state reassurance / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/stages');
        const configStatus = settingsView(page).locator('.settings-config-file [role="status"]');
        const compactStatus = settingsView(page).getByRole('region', { name: 'Configuration location and unsaved changes', includeHidden: true }).getByRole('status', { includeHidden: true });
        await expect(configStatus).toHaveText('In sync · nothing waits for a restart');
        await expect(compactStatus).toHaveText('No unsaved changes');
        await settingsButton(page, 'Add stage').click();
        await page.getByRole('textbox', { name: 'New stage name', exact: true }).fill('qa');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        await expect(configStatus).toHaveText('Unfinished edits · not written yet');
        await expect(compactStatus).toHaveText('Unsaved changes');
        if (width < 768) {
          const mobileStatus = settingsView(page).locator('.mobile-settings-file');
          await expect(mobileStatus.getByText('Unsaved changes', { exact: true })).toBeVisible();
          await expect(mobileStatus.getByText('Saved to', { exact: false })).toBeHidden();
        }
        await settingsButton(page, 'Save & reload').click();
        await visible(settingsView(page).getByRole('alert').filter({ hasText: 'Add or cancel unfinished rows before saving.' }));
        assert.equal(settingsWrites(fixture).length, 0);
        await page.evaluate(() => { location.hash = '#/archive'; });
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await expect(guard).toBeVisible();
        await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
        await settingsButton(page, 'Discard').click();
        await expect(configStatus).toHaveText('In sync · nothing waits for a restart');
        await expect(compactStatus).toHaveText('No unsaved changes');
        await expect(page.getByRole('textbox', { name: 'New stage name', exact: true })).toBeHidden();
        assert.equal(settingsWrites(fixture).length, 0);
      }, options);
    });

    test(`Settings pending native lock, duplicate save, discard and conditional snapshot / ${width}px / ${theme}`, { timeout: 45000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/general');
        const worker = page.locator('#gen-max_concurrent_agents');
        await worker.fill('5');
        const save = settingsButton(page, 'Save & reload'), discard = settingsButton(page, 'Discard');
        // Pause each network boundary independently; fieldset descendants,
        // including shared x-html controls, must stay natively disabled.
        for (const boundary of ['rawReadWait', 'saveWait', 'configRefreshWait']) {
          if (boundary !== 'rawReadWait') await worker.fill(boundary === 'saveWait' ? '6' : '7');
          let release;
          fixture.behavior[boundary] = new Promise(resolve => { release = resolve; });
          try {
            const pending = page.waitForRequest(r => r.url() === base + (boundary === 'configRefreshWait' ? '/api/config' : '/api/config/raw') && r.method() === (boundary === 'saveWait' ? 'PUT' : 'GET'));
            await save.click();
            await pending;
            await expect(worker).toBeDisabled();
            await expect(save).toBeDisabled();
            await expect(discard).toBeDisabled();
            const enabled = await settingsView(page).locator('fieldset input, fieldset textarea, fieldset select, fieldset button').evaluateAll(nodes => nodes.filter(el => !el.matches(':disabled')).map(el => el.id || el.textContent));
            assert.deepEqual(enabled, [], 'The complete daemon form is natively locked');
            const writes = settingsWrites(fixture).length;
            // Synthetic DOM clicks still exercise the disabled controls rather
            // than bypassing them through component method calls.
            await save.evaluate(el => el.click());
            await discard.evaluate(el => el.click());
            assert.equal(settingsWrites(fixture).length, writes);
            await page.evaluate(() => { location.hash = '#/archive'; });
            const guard = page.getByRole('dialog', { name: 'Leave settings?' });
            await visible(guard);
            for (const button of await guard.getByRole('button').all()) await expect(button).toBeDisabled();
            await page.keyboard.press('Escape');
            await expect(guard).toBeVisible();
          } finally {
            fixture.behavior[boundary] = null;
            release();
          }
          await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
          const guard = page.getByRole('dialog', { name: 'Leave settings?' });
          await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
          await expect(worker).toBeEnabled();
          assert.equal(settingsWrites(fixture).length, ['rawReadWait', 'saveWait', 'configRefreshWait'].indexOf(boundary) + 1);
          const writes = settingsWrites(fixture), last = writes.at(-1);
          assert.equal(last.body.expected_content, writes.length === 1 ? settingsRaw : writes.at(-2).body.content);
          assert.equal(last.body.content, fixture.rawConfig);
          assert.match(fixture.rawConfig, /# Browser settings fixture/);
          assert.match(fixture.rawConfig, /&shared_environment/);
          assert.match(fixture.rawConfig, /\*shared_environment/);
          assert.match(fixture.rawConfig, /9007199254740993/);
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        }
        await noPageOverflow(page);
      }, options);
    });

    test(`Settings partial save warning persists, Save and Leave stops, explicit retry / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/general');
        const path = page.locator('#gen-tickets_dir');
        await openSettingsDetails(path);
        await path.fill('/fixtures/restarted-tickets');
        await page.evaluate(() => { location.hash = '#/archive'; });
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await visible(guard);
        fixture.behavior.saveResponse = { status: 500, body: { code: 'config_saved_reload_failed', error: 'Configuration saved but reload failed: fixture reload refused' } };
        await guard.getByRole('button', { name: 'save & leave', exact: true }).click();
        const warning = settingsView(page).getByRole('alert').filter({ hasText: 'fixture reload refused' });
        await visible(guard.getByRole('alert').filter({ hasText: 'fixture reload refused' }));
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        assert.ok(await page.evaluate(() => Alpine.$data(document.body).settingsReloadWarning));
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).currentView), 'settings');
        assert.match(fixture.rawConfig, /\/fixtures\/restarted-tickets/);
        assert.equal(settingsWrites(fixture).length, 1, 'Partial application is not automatically retried');
        await expect(guard).toBeVisible();
        await expect(guard.getByRole('alert')).toContainText('fixture reload refused');
        await expect(guard).toContainText('Configuration was saved to disk');
        await expect(guard.getByText(/Settings has unsaved changes/)).toBeHidden();
        await expect(guard.getByRole('button', { name: 'save & leave', exact: true })).toBeHidden();
        await expect(guard.getByRole('button', { name: 'discard changes', exact: true })).toBeHidden();
        await expect(guard.getByRole('button', { name: 'leave settings', exact: true })).toBeVisible();
        await guard.getByRole('button', { name: 'save & leave', exact: true, includeHidden: true }).evaluate(el => el.click());
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        assert.equal(settingsWrites(fixture).length, 1, 'A stale Save & Leave action must not repeat a persisted write');
        await guard.getByRole('button', { name: 'Retry apply', exact: true }).click();
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        assert.equal(settingsWrites(fixture).length, 2, 'Only explicit Retry apply repeats the conditional write');
        await expect(guard.getByRole('alert')).toContainText('fixture reload refused');
        await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
        await settingsSection(page, 'display');
        await visible(warning);
        await settingsSection(page, 'general');
        await visible(warning);
        fixture.behavior.saveResponse = null;
        await warning.getByRole('button', { name: 'Retry apply', exact: true }).click();
        await warning.waitFor({ state: 'hidden' });
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        assert.equal(settingsWrites(fixture).length, 3);
        for (let i = 1; i < 3; i++) assert.equal(settingsWrites(fixture)[i].body.expected_content, settingsWrites(fixture)[i - 1].body.content);
        await visible(settingsView(page).getByText(/daemon reloaded.*Restart to apply/));
      }, options);
    });

    test(`Settings partial Save and Leave retry reports reload then leaves without another save / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/general');
        await page.locator('#gen-max_concurrent_agents').fill('5');
        await page.evaluate(() => { location.hash = '#/archive'; });
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await expect(guard).toBeVisible();
        fixture.behavior.saveResponse = { status: 500, body: { code: 'config_saved_reload_failed', error: 'Fixture reload failed after persistence' } };
        await guard.getByRole('button', { name: 'save & leave', exact: true }).click();
        await expect(guard.getByRole('alert')).toContainText('Fixture reload failed after persistence');
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        fixture.behavior.saveResponse = null;
        let release;
        fixture.behavior.saveWait = new Promise(resolve => { release = resolve; });
        try {
          const pending = page.waitForRequest(r => r.url() === base + '/api/config/raw' && r.method() === 'PUT');
          await guard.getByRole('button', { name: 'Retry apply', exact: true }).click();
          await pending;
          for (const button of await guard.getByRole('button').all()) await expect(button).toBeDisabled();
          await page.keyboard.press('Escape');
          await expect(guard).toBeVisible();
        } finally {
          fixture.behavior.saveWait = null;
          release();
        }
        await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
        await expect(guard.getByRole('status')).toContainText('The daemon reloaded');
        await expect(guard.getByRole('button', { name: 'Retry apply', exact: true })).toBeHidden();
        await expect(guard.getByRole('button', { name: 'save & leave', exact: true })).toBeHidden();
        await expect(guard.getByText(/Settings has unsaved changes/)).toBeHidden();
        assert.equal(settingsWrites(fixture).length, 2);
        assert.equal(settingsWrites(fixture)[1].body.expected_content, settingsWrites(fixture)[0].body.content);
        await guard.getByRole('button', { name: 'leave settings', exact: true }).click();
        await page.waitForURL('**/#/archive');
        await ready(page);
        await expect(guard).toBeHidden();
        assert.equal(settingsWrites(fixture).length, 2, 'Leaving a saved configuration does not write again');
      }, options);
    });

    test(`Settings Appearance saves only theme with raw configuration unavailable / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/display');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsState), 'unavailable');
        const localSwitches = ['Workflow badges', 'Agent details'].map(name => settingsView(page).getByRole('switch', { name, exact: true }));
        const localChoices = [];
        for (const toggle of localSwitches) {
          const before = await toggle.getAttribute('aria-checked');
          await toggle.click();
          const after = before === 'true' ? 'false' : 'true';
          await expect(toggle).toHaveAttribute('aria-checked', after);
          localChoices.push(after);
        }
        assert.deepEqual(fixture.mutations, [], 'Badge and agent preferences are browser-local');
        const nextTheme = theme === 'dark' ? 'light' : 'dark';
        await expect(themeOption(page, theme)).toHaveAttribute('aria-pressed', 'true');
        await themeOption(page, nextTheme).click();
        await expectTheme(page, nextTheme);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        await page.reload({ waitUntil: 'domcontentloaded' });
        await ready(page);
        await expect(themeOption(page, nextTheme)).toHaveAttribute('aria-pressed', 'true');
        await expectTheme(page, nextTheme);
        for (const [i, toggle] of localSwitches.entries()) await expect(toggle).toHaveAttribute('aria-checked', localChoices[i]);
        assert.deepEqual(fixture.mutations, [themeWrite(nextTheme)]);
        await noPageOverflow(page);
      }, { rawConfigUnavailable: true });
    });

    test(`Settings search result disclosure, read-only focus, private values and no results / ${width}px / ${theme}`, { timeout: 45000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/general');
        const entriesBeforeSearch = await page.evaluate(() => history.length);
        await settingsSearch(page).fill('timeout');
        const results = page.getByRole('region', { name: 'Settings search results' });
        await expect.poll(() => results.getByRole('button').count(), { message: 'Search lists each timeout instance, not just matching sections' }).toBeGreaterThanOrEqual(5);
        assert.equal(await page.evaluate(() => history.length), entriesBeforeSearch, 'Typing a query replaces history rather than pushing entries');
        assert.equal(new URLSearchParams(new URL(page.url()).hash.split('?')[1]).get('q'), 'timeout');
        await results.getByRole('button').filter({ hasText: /Stages.*plan/s }).click();
        const timeout = await settingsField(page, ['stages', 'plan', 'timeout']);
        await expect(timeout).toBeFocused();
        await settingsKeyboardFocus(timeout);
        assert.ok(new URLSearchParams(new URL(page.url()).hash.split('?')[1]).get('field'), 'The revealed field has a shareable URL identity');
        await timeout.fill('not-a-duration');
        await expect(timeout).toHaveAttribute('aria-invalid', 'true');
        const issueID = await timeout.getAttribute('aria-describedby');
        await visible(page.locator(`[id=${JSON.stringify(issueID)}]`));
        await settingsView(page).getByRole('status', { name: 'Settings problems' }).getByRole('button').click();
        await expect(timeout).toBeFocused();
        await timeout.fill('30m');
        await expect(timeout).not.toHaveAttribute('aria-invalid', 'true');
        await settingsReveal(page, 'binary', /Agents.*draft-only/s);
        await expect(await settingsField(page, ['agents', 'draft-only', 'binary'])).toBeFocused();
        await settingsReveal(page, 'assistant.autonomy', /Assistant/);
        await expect(page.getByRole('radiogroup', { name: 'Default permission mode' })).toBeFocused();
        await settingsReveal(page, 'web.theme', /Appearance/);
        await expect(appearanceTheme(page)).toBeFocused();
        await settingsReveal(page, 'projects.Fixture repository.path', /Fixture repository/);
        await expect(projectInput(projectCards(page), 'Repository path')).toBeFocused();
        await settingsReveal(page, 'pipelines.standard.0.agent', /standard/);
        await expect(page.locator(':focus')).toHaveAttribute('aria-label', /read-only/);
        await settingsReveal(page, 'notifications.channels.hook.chat_id', /hook/);
        await expect(page.locator(':focus')).toHaveAttribute('id', await page.evaluate(() => Alpine.$data(document.body).settingsFieldID(['notifications', 'channels', 'hook', 'type'])));
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.notifications.channels.hook.type), 'webhook', 'Inactive result reveals its chooser without changing transport');
        await visible(settingsView(page).getByText(/Choose the matching channel type/));
        for (const query of ['never-search-environment-value', 'never-search-header-value', 'never-search-web-token', 'never-search-stage-prompt', 'never-search-assistant-prompt', 'nothing-matches-fixture-xyz']) {
          await settingsSearch(page).fill(query);
          await visible(results.getByText('No settings match this search.', { exact: true }));
          await results.getByRole('button', { name: 'Clear search', exact: true }).click();
          assert.equal(await settingsSearch(page).inputValue(), '');
        }
        await settingsSearch(page).fill('timeout');
        await page.keyboard.press('Escape');
        assert.equal(await settingsSearch(page).inputValue(), '');
        await settingsView(page).getByRole('heading', { level: 1 }).click();
        await page.keyboard.press('/');
        await expect(settingsSearch(page)).toBeFocused();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
        assert.equal(settingsWrites(fixture).length, 0);
        await noPageOverflow(page);
      }, options);
    });

    test(`Settings picker uses draft definitions, unsupported choices, exact names and Escape focus / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/agents');
        await settingsButton(page, 'draft-only').click();
        const draft = settingsView(page).locator('.settings-agent-editor');
        const binary = draft.getByRole('textbox', { name: 'Binary', exact: true });
        await binary.fill('custom-runner');
        await settingsSection(page, 'assistant');
        const trigger = page.locator('#settings-assistant-agent');
        await trigger.scrollIntoViewIfNeeded();
        await inViewport(trigger);
        await trigger.click();
        const panel = page.locator('#agent-picker-settings-assistant');
        await inViewport(panel);
        const unavailable = panel.getByRole('option').filter({ hasText: 'draft-only' });
        await expect(unavailable).toHaveAttribute('aria-disabled', 'true');
        await expect(panel.getByRole('option').filter({ hasText: 'unsupported' })).toHaveAttribute('aria-disabled', 'true');
        await unavailable.click({ force: true });
        await expect(panel).toBeVisible();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.agent), 'fixture-agent');
        await noPageOverflow(page);
        const filter = panel.getByRole('combobox', { name: 'Filter agents' });
        await filter.fill('draft-only');
        await filter.press('ArrowDown');
        await filter.press('Enter');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.agent), 'fixture-agent');
        await page.keyboard.press('Escape');
        await expect(trigger).toBeFocused();
        await trigger.click();
        await filter.fill('spaced agent');
        await panel.getByRole('option').filter({ hasText: 'spaced agent' }).click();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.agent), ' spaced agent ');
        await settingsSection(page, 'general');
        await page.locator('#settings-default-agent').click();
        const defaults = page.locator('#agent-picker-settings-default');
        await visible(defaults.getByRole('option').filter({ hasText: 'draft-only' }));
        await expect(defaults.getByRole('option').filter({ hasText: 'draft-only' })).toBeEnabled();
        await page.keyboard.press('Escape');
        await expect(page.locator('#settings-default-agent')).toBeFocused();
        assert.equal(settingsWrites(fixture).length, 0);
        assert.equal(fixture.mutations.length, 0, 'Settings pickers must not save operational forms');
        assert.equal(await page.evaluate(() => localStorage.getItem('kontora-recent-agents')), null);
      }, options);
    });

    test(`Settings native picker preserves unsupported selection and exact draft names / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/assistant');
        const select = page.locator('#settings-assistant-agent-fallback');
        await inViewport(select);
        assert.equal(await select.inputValue(), 'unsupported', 'An invalid existing selection remains visible');
        await expect(select.locator('option[value="unsupported"]')).toBeDisabled();
        await expect(select.locator('option[value="draft-only"]')).toBeEnabled();
        assert.match(await settingsView(page).innerText(), /only supports|not supported|unsupported/i);
        await select.selectOption(' spaced agent ');
        assert.equal(await select.inputValue(), ' spaced agent ');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsConfig.assistant.agent), ' spaced agent ');
        await settingsSection(page, 'general');
        const defaults = page.locator('#settings-default-agent-fallback');
        assert.equal(await defaults.inputValue(), '', 'Displaying the inferred default must not materialize it');
        await defaults.selectOption('a/b');
        assert.equal(await defaults.inputValue(), 'a/b');
        await defaults.selectOption('a_2Fb');
        assert.equal(await defaults.inputValue(), 'a_2Fb');
        await noPageOverflow(page);
        assert.equal(settingsWrites(fixture).length, 0);
        assert.equal(await page.evaluate(() => localStorage.getItem('kontora-recent-agents')), null);
      }, { nativeAgentPicker: true, rawConfig: settingsRaw.replace('default_agent: fixture-agent', "default_agent: ''").replace('assistant:\n  agent: fixture-agent', 'assistant:\n  agent: unsupported') });
    });

    test(`Settings conditional conflict and uncertain response retain the draft without retry / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/general');
        const worker = page.locator('#gen-max_concurrent_agents');
        await worker.fill('8');
        fixture.behavior.conflictOnSave = true;
        await settingsButton(page, 'Save & reload').click();
        await visible(settingsView(page).getByRole('alert').filter({ hasText: 'Configuration changed before conditional write' }));
        await expect(worker).toBeEnabled();
        assert.equal(await worker.inputValue(), '8');
        assert.equal(fixture.rawConfig, settingsRaw);
        assert.equal(settingsWrites(fixture).length, 1);
        fixture.behavior.conflictOnSave = false;
        fixture.behavior.saveResponse = { status: 503, body: { error: 'Fixture response cannot confirm persistence' } };
        await settingsButton(page, 'Save & reload').click();
        await visible(settingsView(page).getByRole('alert').filter({ hasText: 'Could not confirm whether configuration was saved' }));
        await expect(worker).toBeEnabled();
        assert.equal(await worker.inputValue(), '8');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), true);
        assert.equal(settingsWrites(fixture).length, 2, 'Uncertain response must not automatically retry');
        await settingsButton(page, 'Discard').click();
        assert.equal(await worker.inputValue(), '3');
        assert.equal(settingsWrites(fixture).length, 2, 'Discard does not send another write');
      }, options);
    });

    test(`Settings empty collections retain guidance and local appearance / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/settings/agents');
        await visible(settingsView(page).getByText('No agents configured. Add an agent definition in config.yaml.', { exact: true }));
        for (const [key, message] of [
          ['pipelines', 'No workflows configured.'],
          ['projects', 'No project entries in the configuration file.'],
        ]) {
          await settingsSection(page, key);
          await visible(settingsView(page).getByText(message, { exact: true }));
          await noPageOverflow(page);
        }
        await expect(settingsButton(page, 'Add project')).toBeEnabled();
        await settingsSection(page, 'display');
        await expect(settingsView(page).getByRole('switch', { name: 'Workflow badges', exact: true })).toBeEnabled();
        assert.equal(settingsWrites(fixture).length, 0);
      }, { rawConfig: 'agents: {}\nstages: {}\npipelines: {}\nprojects: {}\n' });
    });

    test(`Settings browser history Discard resumes the original archive entry / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/archive');
        await routeTo(page, '#/settings/general');
        await settingsSection(page, 'environment');
        const variable = page.getByRole('textbox', { name: 'FIXTURE_MODE value', exact: true });
        await variable.fill('discard-history-draft');
        await page.goBack();
        await page.waitForURL('**/#/settings/general');
        await ready(page);
        await page.goBack();
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await visible(guard);
        await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
        await expect.poll(() => new URL(page.url()).hash, { message: 'Discard must resume the original guarded Back traversal' }).toBe('#/archive');
        await ready(page);
        await page.goForward();
        await page.waitForURL('**/#/settings/general');
        await ready(page);
        await page.goForward();
        await page.waitForURL('**/#/settings/environment');
        assert.equal(await variable.inputValue(), 'never-search-environment-value');
        assert.equal(settingsWrites(fixture).length, 0);
      }, options);
    });

    test(`Settings browser history Keep editing and Discard preserve Forward entries / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/archive');
        await routeTo(page, '#/settings/general');
        await settingsSection(page, 'environment');
        const variable = page.getByRole('textbox', { name: 'FIXTURE_MODE value', exact: true });
        await variable.fill('unsaved-history-value');
        await settingsButton(page, 'Add variable').click();
        const unfinished = page.getByRole('textbox', { name: 'New variable name', exact: true });
        await unfinished.fill('UNFINISHED_HISTORY_DRAFT');
        await page.goBack();
        await page.waitForURL('**/#/settings/general');
        await page.goBack();
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await visible(guard);
        await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
        await page.waitForURL('**/#/settings/general');
        await page.waitForFunction(() => {
          const app = Alpine.$data(document.body);
          return !app._settingsHistory?.motion && !app._settingsHistory?.routing && app._applyingRoute === null;
        });
        await page.goForward();
        await expect.poll(() => new URL(page.url()).hash, { message: 'Forward must resume the existing Environment entry after Keep editing' }).toBe('#/settings/environment');
        assert.equal(await variable.inputValue(), 'unsaved-history-value');
        assert.equal(await unfinished.inputValue(), 'UNFINISHED_HISTORY_DRAFT');
        await page.goBack();
        await page.waitForURL('**/#/settings/general');
        await page.goBack();
        await visible(guard);
        await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
        await page.waitForURL('**/#/archive');
        await page.goForward();
        await page.waitForURL('**/#/settings/general');
        await page.goForward();
        await page.waitForURL('**/#/settings/environment');
        assert.equal(await variable.inputValue(), 'never-search-environment-value');
        await expect(unfinished, 'Discard closes unfinished add-row drafts').toHaveCount(0);
        await settingsButton(page, 'Add variable').click();
        assert.equal(await unfinished.inputValue(), '', 'Reopening the row starts with an empty draft');
        assert.equal(settingsWrites(fixture).length, 0);
        await noPageOverflow(page);
      }, { ...options, sidebar: true });
    });
  }

  for (const theme of themes) test(`Settings compact boundary search and keyboard focus / ${theme}`, { timeout: 45000 }, async t => {
    await withPage(t, 1440, theme, async (page, fixture) => {
      await routeTo(page, '#/settings/general');
      await settingsSearch(page).fill('branch_prefix');
      for (const width of [320, 767, 768, 1100, 1101, 1440]) {
        await page.setViewportSize({ width, height: 900 });
        await expect(settingsSearch(page)).toHaveCount(1);
        await inViewport(settingsSearch(page));
        assert.equal(await settingsSearch(page).inputValue(), 'branch_prefix');
        await settingsKeyboardFocus(settingsSearch(page));
        await noPageOverflow(page);
      }
      await page.keyboard.press('Escape');
      assert.equal(await settingsSearch(page).inputValue(), '');
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw });
  });
});

test('Settings Review resets a modified directory to the saved default', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/plannotator');
    const directory = page.locator('#pl-reviews_dir');
    await expect(directory).toHaveValue('');
    await expect(directory).toHaveAttribute('placeholder', 'Default: ~/.kontora/plannotator-reviews');
    await directory.fill('~/new-reviews');
    await expect(directory).toHaveAttribute('data-modified', 'true');
    await settingsButton(page, 'Reset').click();
    await expect(directory).toHaveValue('');
    await expect(directory).not.toHaveAttribute('data-modified', 'true');
    assert.deepEqual(settingsWrites(fixture), []);
  }, { rawConfig: settingsRaw.replace('  reviews_dir: /fixtures/reviews\n', '') });
});

test('Machine identity distinguishes the board, remote ticket and tab at the compact breakpoint', async t => {
  const name = 'mac-studio-with-a-long-hostname.LOCAL';
  const label = name.slice(0, -6);
  const remote = ticket('sec-identity', 'Remote ticket', { source, status: 'open' });
  await withPage(t, 1280, 'dark', async page => {
    const chip = page.locator('.desktop-header .machine-identity');
    const chipLabel = chip.locator('.machine-identity-label');
    const favicon = async () => decodeURIComponent(await page.locator('link[rel="icon"]').getAttribute('href'));
    await expect(chip).toBeVisible();
    await expect(chip).toHaveAttribute('title', `${name} · ${new URL(page.url()).host}`);
    await expect(chip).toHaveAttribute('data-pipe-color', 'cyan');
    await expect(chipLabel).toHaveText(label);
    assert.ok(await chipLabel.evaluate(el => el.scrollWidth > el.clientWidth), 'Long names truncate in the chip');
    await expect(page.locator('.sidebar-machine-name')).toHaveText(name);
    await expect(page).toHaveTitle(`${label} · kontora`);
    assert.match(await favicon(), /<rect .*fill='hsl\(202 100% 75%\)'/);
    await cycleTheme(page).click();
    await expectTheme(page, 'system', 'dark');
    await cycleTheme(page).click();
    await expectTheme(page, 'light');
    assert.match(await favicon(), /<rect .*fill='hsl\(202 80% 35%\)'/);

    await routeTo(page, `#/s/${source}/t/${remote.id}`);
    const crumb = page.locator('.desktop-header nav[aria-label="Breadcrumb"]');
    await expect(crumb.getByText('from', { exact: true })).toBeVisible();
    await expect(crumb.locator('.machine-tag')).toHaveText(sourceName);
    await expect(crumb.locator('.machine-tag')).toHaveAttribute('data-pipe-color', 'amber');
    for (const width of [1101, 1100]) {
      await page.setViewportSize({ width, height: 900 });
      await expect(chip).toBeVisible();
      if (width === 1101) await expect(chipLabel).toBeVisible();
      else {
        await expect(chipLabel).toBeHidden();
        await expect(chip).toHaveCSS('width', '24px');
        await expect(chip).toHaveCSS('height', '24px');
      }
      await noPageOverflow(page);
    }
  }, {
    config: { instance_name: name, instance_color: 'cyan' },
    ticketSources: [{ id: source, name: sourceName, path: sourcePath, instance_color: 'amber', available: true }],
    records: [remote], onlyRecords: true, sidebar: true,
  });
});

test('Machine identity color settings apply without a restart', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    const color = page.getByRole('combobox', { name: 'Instance color', exact: true });
    await openSettingsDetails(color);
    await expect(color).toHaveValue('');
    await color.selectOption('rose');
    await settingsButton(page, 'Review changes').click();
    await settingsButton(page, 'Save & reload').click();
    await expect(page.locator('.desktop-header .machine-identity')).toHaveAttribute('data-pipe-color', 'rose');
    assert.equal(yaml.parse(fixture.rawConfig).instance_color, 'rose');
  });
});

test('Device theme cycles System → Light → Dark → System from the header', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await expectTheme(page, 'system', 'dark');
    const cycle = cycleTheme(page);
    for (const [mode, palette] of [['light', 'light'], ['dark', 'dark'], ['system', 'dark']]) {
      await cycle.click();
      await expectTheme(page, mode, palette);
      await expect(cycle).toBeEnabled();
    }
    assert.deepEqual(fixture.mutations, ['light', 'dark', 'system'].map(themeWrite));
    assert.ok(!fixture.requests.includes('GET /api/config/raw'), 'Quick controls do not read raw YAML');
  }, {
    themePreference: 'system',
    // A conflicting old browser-local preference must not override System or be imported.
    beforeNavigation: page => page.addInitScript(origin => {
      if (location.origin === origin) localStorage.setItem('kontora-theme', 'light');
    }, base),
  });
});

test('Device theme saved in Appearance applies to a fresh light-device context', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/display');
    await expectTheme(page, 'system', 'light');
    const dark = themeOption(page, 'dark');
    const system = themeOption(page, 'system');
    await expect(system).toHaveAttribute('aria-pressed', 'true');
    await dark.click();
    await expectTheme(page, 'dark');
    await expect(dark).toBeEnabled();
    assert.deepEqual(fixture.mutations, [themeWrite('dark')]);

    const fresh = await browser.newContext({ colorScheme: 'light', serviceWorkers: 'block' });
    // Hold the resolved-config response to make sure the first palette comes from the
    // document, not from a later GET /api/config or the first browser's storage.
    const config = fixture.holdRead('/api/config');
    try {
      await fixture.install(fresh, `${t.fullName} (fresh context)`);
      const second = await fresh.newPage();
      await second.goto(base, { waitUntil: 'domcontentloaded' });
      await expectTheme(second, 'dark');
      assert.deepEqual(await second.evaluate(() => [matchMedia('(prefers-color-scheme: light)').matches,
        localStorage.getItem('kontora-theme')]), [true, null]);
      config.release();
      await ready(second);
      await expectTheme(second, 'dark');
      assert.deepEqual(fixture.mutations, [themeWrite('dark')]);
    } finally {
      config.release();
      await closeFixtureContext(fresh);
    }
  }, { themePreference: 'system', rawConfig: settingsRaw });
});

test('Device theme save refusal reports the error and retains the applied mode', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/display');
    const dark = themeOption(page, 'dark');
    const system = themeOption(page, 'system');
    const error = 'Fixture refused the theme change before saving';
    fixture.behavior.themeFailure = { status: 409, error };
    await dark.click();
    await expect(page.getByRole('alert').filter({ hasText: error })).toBeVisible();
    await expect(system).toHaveAttribute('aria-pressed', 'true');
    await expect(dark).toBeEnabled();
    await expectTheme(page, 'system', 'light');
    assert.equal(fixture.config.theme, 'system');
    assert.equal(fixture.rawConfig, settingsRaw);
    assert.deepEqual(fixture.mutations, [themeWrite('dark')], 'A rejected write is not retried');
  }, { themePreference: 'system', rawConfig: settingsRaw });
});

test('Settings Appearance blocks theme saves with a dirty draft and preserves it on config reload', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    const worker = page.locator('#gen-max_concurrent_agents');
    await expect(worker).toHaveValue('3');
    const launcher = page.locator('#assistant-launcher');
    await expect(launcher).toBeVisible();
    await worker.fill('8');
    await expect(launcher).toBeHidden();
    await expect(settingsButton(page, 'Save & reload')).toBeVisible();
    await settingsSection(page, 'display');
    const dark = themeOption(page, 'dark');
    const system = themeOption(page, 'system');
    await dark.click();
    const notice = page.getByRole('alert').filter({ hasText: 'Save or discard your Settings changes before changing the theme.' });
    await expect(notice).toBeVisible();
    await notice.click();
    await expect(system).toHaveAttribute('aria-pressed', 'true');
    await expectTheme(page, 'system', 'light');
    await settingsSection(page, 'general');
    await expect(worker).toHaveValue('8');
    assert.equal(fixture.rawConfig, settingsRaw);
    assert.deepEqual(fixture.mutations, []);

    fixture.config.theme = 'dark';
    await emitAutomationEvent(page, 'config_reloaded');
    await expectTheme(page, 'dark');
    await expect(worker).toHaveValue('8');
    await expect(settingsButton(page, 'Save & reload')).toBeEnabled();
    assert.deepEqual(fixture.mutations, [], 'An external config refresh must not write or submit the draft');
    await settingsButton(page, 'Discard').click();
    await expect(launcher).toBeVisible();
  }, { themePreference: 'system', rawConfig: settingsRaw });
});

for (const [result, failure] of [
  ['success', null],
  ['saved but not reloaded', { status: 500, error: 'Config saved, but reload failed', code: 'config_saved_reload_failed', written: true }],
  ['unknown outcome', { status: 500, error: 'Directory sync failed', written: true }],
]) {
  test(`Settings Appearance refreshes the raw baseline after a theme save: ${result}`, async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      await routeTo(page, '#/settings/display');
      await page.waitForFunction(() => Alpine.$data(document.body).settingsState === 'ok');
      const dark = themeOption(page, 'dark');
      const worker = page.locator('#gen-max_concurrent_agents');
      let releaseTheme, releaseRaw;
      fixture.behavior.themeWait = new Promise(resolve => { releaseTheme = resolve; });
      fixture.behavior.rawReadWait = new Promise(resolve => { releaseRaw = resolve; });
      fixture.behavior.themeFailure = failure;
      try {
        await dark.click();
        await expect(dark).toBeDisabled();
        await settingsSection(page, 'general');
        await expect(worker).toBeDisabled();
        releaseTheme();
        // The fixture sends no config_reloaded event; the write must refresh the baseline itself.
        await expect(page.getByText('Reading config.yaml after the theme save.', { exact: false })).toBeVisible();
        await expect(worker).toBeDisabled();
        releaseRaw();
        await expect(worker).toBeEnabled();
        if (failure) {
          const text = failure.code ? failure.error : 'Check config.yaml before retrying.';
          await page.getByRole('alert').filter({ hasText: text }).click();
        }
        await worker.fill('8');
        await settingsButton(page, 'Save & reload').click();
        await expect.poll(() => fixture.configWrites.length).toBe(1);
        assert.match(fixture.rawConfig, /max_concurrent_agents: 8/);
        assert.match(fixture.rawConfig, /theme: dark/);
        assert.match(settingsWrites(fixture)[0].body.expected_content, /theme: dark/);
      } finally {
        releaseTheme();
        releaseRaw();
      }
    }, { themePreference: 'system', rawConfig: settingsRaw });
  });
}

test('Device theme recolors an open terminal in place without reconnecting or saving', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await expectTheme(page, 'system', 'dark');
    await openTicket(page, 'kon-live');
    await phoneOutputView(page, 'Terminal');
    await expect(page.locator('.mobile-terminal-status')).toHaveText('Connected');
    await page.waitForFunction(() => window.termState.historyReady && window.termState.ws?.readyState === WebSocket.OPEN);
    const terminal = await page.evaluateHandle(() => ({ term: window.termState.term, ws: window.termState.ws }));
    const socketCount = fixture.sockets.length;
    const palette = () => page.evaluate(({ term, ws }) => {
      const style = getComputedStyle(document.documentElement);
      const rgb = name => `rgb(${style.getPropertyValue(name).trim()})`;
      return {
        sameConnection: window.termState.term === term && window.termState.ws === ws && ws.readyState === WebSocket.OPEN,
        colors: [term.options.theme.background, term.options.theme.foreground],
        tokens: [rgb('--surface-deep'), rgb('--tx')],
      };
    }, terminal);
    const dark = await palette();
    assert.deepEqual(dark.colors, dark.tokens);
    await page.emulateMedia({ colorScheme: 'light' });
    await expectTheme(page, 'system', 'light');
    const light = await palette();
    assert.notDeepEqual(light.tokens, dark.tokens);
    assert.deepEqual(light.colors, light.tokens);
    assert.equal(light.sameConnection, true);
    await page.emulateMedia({ colorScheme: 'dark' });
    await expectTheme(page, 'system', 'dark');
    assert.deepEqual(await palette(), { ...dark, sameConnection: true });
    assert.equal(fixture.sockets.length, socketCount);
    assert.deepEqual(fixture.mutations, []);
  }, { themePreference: 'system' });
});

describe('Settings final review regressions', { concurrency: 2 }, () => {
  for (const width of [390, 1280]) test(`Settings review legacy human_review search has unique DOM identities / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await routeTo(page, '#/settings/statuses');
      const status = await settingsField(page, ['statuses', 'human_review']);
      await expect(status).toHaveCount(1);
      await noPageOverflow(page);
      await settingsReveal(page, 'human_review', /human review/i);
      await expect(status).toBeFocused();
      await expect(status).toHaveAttribute('aria-label', 'human_review, built-in status');
      await settingsSearch(page).fill('needs_review');
      const results = page.getByRole('region', { name: 'Settings search results' });
      await expect(results.getByRole('button')).toHaveCount(1);
      await results.getByRole('button').click();
      await expect(await settingsField(page, ['statuses', 'needs_review'])).toBeFocused();
      await noPageOverflow(page);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw.replace('statuses: [needs_review]', 'statuses: [human_review, needs_review]') });
  });

  for (const nativeAgentPicker of [false, true]) test(`Settings review compound diagnostics reach controls / ${nativeAgentPicker ? 'native' : 'custom'} picker`, async t => {
    await withPage(t, nativeAgentPicker ? 390 : 1280, nativeAgentPicker ? 'light' : 'dark', async (page, fixture) => {
      const diagnostic = async (control, message) => {
        await expect(control).toHaveAttribute('aria-invalid', 'true');
        await expect(control).toHaveAccessibleDescription(message);
        const descriptions = (await control.getAttribute('aria-describedby')).split(/\s+/);
        for (const id of descriptions) await expect(page.locator(`[id=${JSON.stringify(id)}]`)).toBeVisible();
        const border = await control.evaluate(el => {
          const style = getComputedStyle(el);
          const probe = document.createElement('span');
          probe.style.color = 'rgb(var(--settings-error))';
          el.parentElement.append(probe);
          const error = getComputedStyle(probe).color;
          probe.remove();
          return { width: style.borderTopWidth, color: style.borderTopColor, error };
        });
        assert.equal(border.width, '2px');
        assert.equal(border.color, border.error);
      };
      await routeTo(page, '#/settings/agents');
      await settingsButton(page, 'fixture-agent').click();
      const binary = await settingsField(page, ['agents', 'fixture-agent', 'binary']);
      await binary.fill('custom-runner');
      await settingsSection(page, 'assistant');
      const picker = page.locator(nativeAgentPicker ? '#settings-assistant-agent-fallback' : '#settings-assistant-agent');
      await diagnostic(picker, /only supports claude and pi/);
      const describedBy = (await picker.getAttribute('aria-describedby')).split(/\s+/);
      assert.ok(describedBy.includes('settings-assistant-agent-hint'));
      assert.equal(describedBy.length, 2, 'Both the chooser hint and field issue describe the invalid selection');
      const companion = page.locator('#companion-name');
      await companion.fill('x'.repeat(65));
      await diagnostic(companion, /assistant\.companion\.name.*1-64/);
      await settingsButton(page, 'Save & reload').click();
      assert.equal(settingsWrites(fixture).length, 0, 'Compound blocking errors never reach the write endpoint');
      await companion.fill('Repaired companion');
      await expect(companion).not.toHaveAttribute('aria-invalid', 'true');
      await settingsSection(page, 'agents');
      await binary.fill('pi');
      await settingsSection(page, 'assistant');
      await expect(picker).not.toHaveAttribute('aria-invalid', 'true');
      await expect(picker).toHaveAttribute('aria-describedby', 'settings-assistant-agent-hint');
      assert.notEqual(await picker.evaluate(el => getComputedStyle(el).borderTopWidth), '2px');
      for (const [section, id] of [
        ['general', 'gen-max_concurrent_agents'], ['general', 'gen-max_concurrent_epic_supervisors'],
        ['web', 'web-port'], ['notifications', 'notif-attempts'],
      ]) {
        await settingsSection(page, section);
        const input = page.locator('#' + id);
        await openSettingsDetails(input);
        await input.fill('not-an-integer');
        await diagnostic(input, /Use an integer.*daemon checks/);
      }
      fixture.behavior.saveResponse = { status: 400, body: { error: 'Fixture daemon rejected integer values' } };
      await settingsButton(page, 'Save & reload').click();
      await visible(settingsView(page).getByRole('alert').filter({ hasText: 'Fixture daemon rejected integer values' }));
      assert.equal(settingsWrites(fixture).length, 1, 'Integer advisories leave validation to the daemon');
      assert.equal(fixture.rawConfig, settingsRaw);
      await settingsButton(page, 'Discard').click();
      await expect(page.locator('#notif-attempts')).toHaveValue('3');
      await expect(page.locator('#notif-attempts')).not.toHaveAttribute('aria-invalid', 'true');
      await noPageOverflow(page);
    }, { rawConfig: settingsRaw, nativeAgentPicker });
  });

  for (const reload of [false, true]) for (const forwardEntries of [1, 3]) test(`Settings review history fallback retains replacement Forward entries without Navigation API / reload=${reload} / Forward=${forwardEntries}`, async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      assert.equal(await page.evaluate(() => window.navigation), undefined);
      const dialogs = [];
      page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
      await routeTo(page, '#/settings/general');
      for (const section of ['environment', 'agents', 'stages'].slice(0, forwardEntries)) await settingsSection(page, section);
      await page.evaluate(delta => history.go(delta), -forwardEntries);
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      if (reload) {
        await page.reload({ waitUntil: 'domcontentloaded' });
        await ready(page);
        assert.equal(await page.evaluate(() => window.navigation), undefined);
      }
      const length = await page.evaluate(() => history.length) - forwardEntries + 1;
      await routeTo(page, '#/settings/web');
      assert.equal(await page.evaluate(() => history.length), length, 'A new hash truncates exactly the existing Forward span, including after reload');
      await page.getByRole('radio', { name: 'Custom', exact: true }).check();
      await page.getByRole('textbox', { name: 'Custom listener address' }).fill('127.0.0.2');
      await page.evaluate(() => history.go(-2));
      const guard = page.getByRole('dialog', { name: 'Leave settings?' });
      await visible(guard);
      await expect.poll(() => new URL(page.url()).hash).toBe('#/settings/web');
      await ready(page);
      await expect(settingsView(page).getByRole('heading', { name: 'Server & access', exact: true, level: 1, includeHidden: true })).toBeVisible();
      await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
      await page.goBack();
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      await page.goForward();
      await page.waitForURL('**/#/settings/web');
      await ready(page);
      await expect(page.locator('#web-host')).toHaveValue('127.0.0.2');
      await page.evaluate(() => history.go(-2));
      await visible(guard);
      await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
      await page.waitForURL('**/#/');
      await ready(page);
      await page.goForward();
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      await page.goForward();
      await page.waitForURL('**/#/settings/web');
      await ready(page);
      await expect(page.getByRole('radio', { name: 'Loopback', exact: true })).toBeChecked();
      assert.deepEqual(dialogs, [], 'A compensated Back must not reload and trigger beforeunload');
      assert.equal(await page.evaluate(() => history.length), length);
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw, noNavigation: true });
  });

  for (const reload of [false, true]) for (const forwardEntries of [1, 3]) test(`Settings review rejected native hash uses proven truncation or safe ambiguous fallback / reload=${reload} / Forward=${forwardEntries}`, async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const dialogs = [];
      page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
      await routeTo(page, '#/settings/general');
      for (const section of ['environment', 'agents', 'stages'].slice(0, forwardEntries)) await settingsSection(page, section);
      await page.evaluate(delta => history.go(delta), -forwardEntries);
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      if (reload) { await page.reload({ waitUntil: 'domcontentloaded' }); await ready(page); }
      assert.equal(await page.evaluate(() => window.navigation), undefined);
      const length = await page.evaluate(() => history.length) - forwardEntries + 1;
      await page.locator('#gen-max_concurrent_agents').fill('4');
      await page.evaluate(() => {
        const go = history.go.bind(history);
        window.__reviewTraversals = [];
        history.go = delta => { window.__reviewTraversals.push(delta); return go(delta); };
        location.hash = '#/archive';
      });
      const guard = page.getByRole('dialog', { name: 'Leave settings?' });
      await visible(guard);
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      await page.waitForFunction(() => !Alpine.$data(document.body)._settingsHistory.motion);
      assert.deepEqual(await page.evaluate(() => window.__reviewTraversals), forwardEntries === 3 ? [-1] : [],
        'Three truncated entries prove a new branch; one non-growing entry must not invent a traversal or reload');
      assert.equal(await page.evaluate(() => history.length), length);
      await expect(page.locator('#gen-max_concurrent_agents')).toHaveValue('4');
      if (forwardEntries === 3) {
        await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
        await page.goForward();
        await visible(guard);
        await page.waitForURL('**/#/settings/general');
        await ready(page);
      }
      const beforeDiscard = await page.evaluate(() => history.length);
      await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
      await page.waitForURL('**/#/archive');
      await ready(page);
      assert.equal(await page.evaluate(() => history.length), beforeDiscard, 'Discard resumes or replaces, never pushes another entry');
      await page.goBack();
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      await expect(page.locator('#gen-max_concurrent_agents')).toHaveValue('3');
      await page.goForward();
      await page.waitForURL('**/#/archive');
      await ready(page);
      assert.deepEqual(dialogs, [], 'No compensation may become go(0) or a document reload');
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw, noNavigation: true });
  });

  test('Settings review new section navigation survives Keep editing during compensating history.go', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await routeTo(page, '#/settings/general');
      await page.locator('#gen-max_concurrent_agents').fill('4');
      await settingsSection(page, 'stages');
      const length = await page.evaluate(() => history.length);
      // Hold compensation so the section click runs before the browser restores history.
      await page.evaluate(() => {
        const go = history.go.bind(history);
        history.go = delta => {
          if (delta > 0) {
            window.__reviewReleaseCompensation = () => { history.go = go; go(delta); };
          } else go(delta);
        };
        history.go(-2);
      });
      try {
        const guard = page.getByRole('dialog', { name: 'Leave settings?' });
        await visible(guard);
        await page.waitForFunction(() => !!window.__reviewReleaseCompensation && !!Alpine.$data(document.body)._settingsHistory.motion);
        await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
        await page.getByRole('navigation', { name: 'Settings sections' }).getByRole('button').filter({ hasText: 'Server & access' }).click();
        await expect(settingsView(page).getByRole('heading', { name: 'Server & access', exact: true, level: 1 })).toBeVisible();
        assert.equal(new URL(page.url()).hash, '#/', 'The physical traversal is still held while the new section renders');
      } finally {
        await page.evaluate(() => { window.__reviewReleaseCompensation?.(); delete window.__reviewReleaseCompensation; });
      }
      await page.waitForURL('**/#/settings/web');
      await ready(page);
      await page.waitForFunction(() => !Alpine.$data(document.body)._settingsHistory.motion);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).routeHash()), '#/settings/web');
      assert.equal(await page.evaluate(() => history.length), length + 1, 'The new section is written after compensation, not lost or inserted at the stale position');
      await page.goBack();
      await page.waitForURL('**/#/settings/stages');
      await ready(page);
      await page.goBack();
      await page.waitForURL('**/#/settings/general');
      await ready(page);
      await expect(page.locator('#gen-max_concurrent_agents')).toHaveValue('4');
      await expect(page.getByRole('dialog', { name: 'Leave settings?' })).toBeHidden();
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw });
  });

  test('Settings review failed automation history read restores the list presentation', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await routeTo(page, '#/automations');
      const open = page.getByRole('button', { name: 'Open Repository review', exact: true });
      await open.click();
      await ready(page);
      await page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('button', { name: 'Automations', exact: true }).click();
      await ready(page);
      const length = await page.evaluate(() => history.length);
      fixture.behavior.automationReadFailure = 'Fixture detail read failed';
      await page.goBack();
      await visible(page.getByRole('alert').filter({ hasText: 'Fixture detail read failed' }).filter({ visible: true }));
      await expect.poll(() => new URL(page.url()).hash).toBe('#/automations');
      await ready(page);
      await expect(open).toBeVisible();
      await expect(page.locator('.automations-detail')).toHaveCount(0);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).routeHash()), '#/automations');
      fixture.behavior.automationReadFailure = null;
      await page.goBack();
      await page.waitForURL('**/#/automations/auto-review');
      await ready(page);
      await expect(page.locator('.automations-detail')).toBeVisible();
      await page.goBack();
      await page.waitForURL('**/#/automations');
      await ready(page);
      await expect(open).toBeVisible();
      await page.goForward();
      await page.waitForURL('**/#/automations/auto-review');
      await ready(page);
      await page.goForward();
      await page.waitForURL('**/#/automations');
      await ready(page);
      await expect(open).toBeVisible();
      assert.equal(await page.evaluate(() => history.length), length);
      assert.equal(fixture.mutations.length, 0);
    });
  });

  for (const traversal of ['two-entry jump', 'next popstate']) test(`Settings review rapid Back cancels routed field reveal / ${traversal}`, async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const fieldRoute = '#/settings/general?field=' + encodeURIComponent(JSON.stringify([['max_concurrent_agents'], 'value']));
      await routeTo(page, fieldRoute);
      const worker = page.locator('#gen-max_concurrent_agents');
      await expect(worker).toBeFocused();
      await worker.fill('4');
      await settingsSection(page, 'stages');
      const length = await page.evaluate(() => history.length);
      await page.clock.install();
      await page.clock.setFixedTime(new Date(stamp));
      // Hold Alpine's reveal ticks until the leave guard opens.
      await page.clock.pauseAt(new Date(stamp));
      await page.evaluate(traversal => {
        window.__reviewFieldFocus = [];
        document.addEventListener('focusin', event => {
          if (event.target.id === 'gen-max_concurrent_agents') window.__reviewFieldFocus.push(event.target.id);
        });
        if (traversal === 'two-entry jump') {
          // Consecutive back() calls need not traverse two entries.
          history.go(-2);
        } else {
          window.addEventListener('popstate', () => history.back(), { once: true });
          history.back();
        }
      }, traversal);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).settingsGuard)).toBe(true);
      await page.clock.resume();
      const guard = page.getByRole('dialog', { name: 'Leave settings?' });
      await visible(guard);
      await expect.poll(() => new URL(page.url()).hash).toBe('#/settings/stages');
      await ready(page);
      await expect(settingsView(page).getByRole('heading', { name: 'Stages', exact: true, level: 1, includeHidden: true })).toBeVisible();
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).routeHash()), '#/settings/stages');
      assert.deepEqual(await page.evaluate(() => window.__reviewFieldFocus), [], 'Obsolete reveals must not focus a field behind the guard');
      await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
      await expect(settingsView(page).getByRole('heading', { name: 'Stages', exact: true, level: 1 })).toBeVisible();
      await page.goBack();
      await page.waitForURL('**/' + fieldRoute);
      await ready(page);
      await expect(worker).toBeFocused();
      await expect(worker).toHaveValue('4');
      assert.equal(await page.evaluate(() => history.length), length);
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw });
  });
});

const automationName = name => typeof name === 'string' ? new RegExp('^' + RegExp.escape(name) + '$', 'i') : name;
const automationButton = (page, name) => page.getByRole('button', { name: automationName(name) }).filter({ visible: true });
async function automationMenuAction(page, name) {
  await automationButton(page, 'More automation actions').click();
  await page.getByRole('menuitem', { name: automationName(name) }).click();
}
async function emitAutomationEvent(page, type = 'automations_updated') {
  await page.evaluate(type => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit(type)), type);
  await ready(page);
}
async function automationPreviewReady(page) {
  await page.waitForFunction(() => { const app = Alpine.$data(document.body); return app.automationsPreview.length === 4 && !app.automationsPreviewLoading; });
}
async function automationSaveReady(page) {
  await page.waitForFunction(() => !!Alpine.$data(document.body).automationsCanSave());
}

async function expectFieldAboveCompactKeyboard(page, field) {
  await expect(field).toBeFocused();
  await field.evaluate(el => el.scrollIntoView({ block: 'end' }));
  const height = 300;
  assert.ok(await field.evaluate(el => el.getBoundingClientRect().bottom) > height,
    'The keyboard must cover part of the focused field before the resize handler runs');
  try {
    await visualViewport(page, height, null);
    await expect.poll(() => field.evaluate(el => {
      const field = el.getBoundingClientRect();
      const scroll = el.closest('[data-compact-scroll]')?.getBoundingClientRect();
      return !!scroll && field.top >= Math.max(scroll.top, visualViewport.offsetTop) - 1
        && field.bottom <= Math.min(scroll.bottom, visualViewport.offsetTop + visualViewport.height) + 1;
    })).toBe(true);
    await expect(field).toBeFocused();
    assert.equal(page.viewportSize().width, 390, 'Only the visual viewport shrank');
    assert.equal(await page.evaluate(() => document.scrollingElement.scrollTop), 0);
  } finally {
    await visualViewport(page, null, null);
  }
}

async function resizeWithCompactFormDraft(page, draft) {
  for (const viewport of [{ width: 844, height: 390 }, { width: 320, height: 568 }]) {
    await page.setViewportSize(viewport);
    for (const [field, value] of draft) {
      await expect(field).toHaveCount(1);
      await expect(field).toHaveValue(value);
    }
    await noPageOverflow(page);
  }
}

test('New ticket: keyboard pickers, Markdown preview and queue choice work without a native select', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    const form = newView(page);
    await expect(form.locator('select')).toHaveCount(0);
    await form.getByRole('textbox', { name: 'Title' }).fill('Inspect the health check');
    const project = newProject(page);
    await project.press('Enter');
    await expect(form.getByRole('textbox', { name: 'Repository path' })).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(form.getByRole('button', { name: /^Fixture repository / })).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(project).toBeFocused();
    const description = form.getByRole('textbox', { name: 'Description' });
    await description.fill('Keep the **response** small.\n\n- Cover with a test.');
    await form.getByRole('tab', { name: 'Write', exact: true }).press('ArrowRight');
    const preview = form.getByRole('tabpanel', { name: 'Preview', exact: true });
    await expect(preview.locator('strong')).toHaveText('response');
    const file = form.getByRole('complementary', { name: 'File preview' });
    await expect(file).toContainText('Filename assigned on save');
    await expect(file.locator('pre')).toContainText('# Inspect the health check');
    await expect(file.locator('pre')).toContainText('- Cover with a test.');
    await expect(file.locator('pre')).not.toContainText('title:');
    const inheritedAgent = form.getByRole('button', { name: "Agent Each stage's default" });
    await expect(inheritedAgent).toHaveAccessibleDescription('plan: fixture-agent · code: another-agent');
    assert.ok(await inheritedAgent.locator('.new-picker-copy').evaluate(el => el.scrollWidth <= el.clientWidth && getComputedStyle(el).textOverflow !== 'ellipsis'));
    const workflow = form.getByRole('button', { name: 'Workflow standard' });
    await workflow.press('Enter');
    await expect(form.getByRole('button', { name: 'Use project default (standard)' })).toBeFocused();
    await page.keyboard.press('ArrowDown');
    await expect(form.getByRole('button', { name: 'No workflow (single run)' })).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(workflow).toHaveCount(0);
    await expect(form.getByRole('button', { name: 'Workflow No workflow' })).toBeFocused();
    const agent = form.getByRole('button', { name: 'Agent Default agent' });
    await agent.press('Enter');
    const agents = form.getByRole('listbox', { name: 'Agents for new ticket' });
    await expect(agents).toBeFocused();
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect(form.getByRole('button', { name: 'Agent fixture-agent' })).toBeFocused();
    await expect(form.getByRole('radio', { name: 'Save as draft' })).toBeChecked();
    await form.getByRole('radio', { name: 'Save as draft' }).press('ArrowRight');
    await expect(form.getByRole('radio', { name: 'Queue it' })).toBeChecked();
    await expect(file.locator('pre')).toContainText('status: todo');
    await form.getByRole('button', { name: 'Queue ticket' }).click();
    await page.waitForURL('**/#/');
    const created = fixture.mutations.find(m => m.path === '/api/tickets');
    assert.equal(created.body.agent, 'fixture-agent');
    assert.equal(created.body.pipeline, 'none');
    assert.equal(created.body.status, 'todo');
  }, {
    hash: '#/new', sidebar: true, config: {
      projects: [{ name: 'Fixture repository', path: '/fixtures/repository-with-a-long-name', pipeline: 'standard' }],
      pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'], stage_agents: ['fixture-agent', 'another-agent'] }],
    },
    beforeNavigation: page => page.addInitScript(() => { delete HTMLElement.prototype.showPopover; }),
  });
});

test('Compact routed forms: New keeps its schedule and pending draft across rotation', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await routeTo(page, '#/new');
    const title = page.locator('#new-title');
    const path = page.locator('#new-path');
    await inViewport(title);
    await title.fill('Scheduled from a short viewport');
    await page.keyboard.press('Tab');
    await expect(newProject(page)).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(path).toBeFocused();
    await inViewport(path);
    await path.fill('/fixtures/repository-with-a-long-name');
    await page.getByRole('button', { name: 'Pick a time', exact: true }).click();
    const date = page.locator('#new-scheduled-at');
    const save = page.getByRole('button', { name: 'Schedule ticket', exact: true });
    await expect(save).toBeDisabled();
    await date.fill('2099-09-01 09:00');
    const branch = await openNewBranch(page, true);
    await branch.fill('release');
    await expectFieldAboveCompactKeyboard(page, branch);
    const draft = [[title, 'Scheduled from a short viewport'], [path, '/fixtures/repository-with-a-long-name'],
      [date, '2099-09-01 09:00'], [branch, 'release']];
    const held = deferred();
    fixture.behavior.createWait = held.promise;
    try {
      await Promise.all([
        page.waitForRequest(r => r.url() === base + '/api/tickets' && r.method() === 'POST'),
        save.click(),
      ]);
      await resizeWithCompactFormDraft(page, draft);
      await expect(date).toBeDisabled();
      await expect(page.getByRole('button', { name: 'Creating…', exact: true })).toBeDisabled();
      held.resolve();
      await expect.poll(() => fixture.mutations.filter(m => m.path === '/api/tickets').length).toBe(1);
      const created = fixture.mutations.find(m => m.path === '/api/tickets');
      assert.equal(created.body.status, 'open');
      assert.match(created.body.scheduled_at, /^2099-09-01T09:00/);
    } finally { held.resolve(); }
  }, { height: 568, hasTouch: true });
});

test('Compact routed forms: New confirms Markdown import without replacing the draft', async t => {
  await withPage(t, 320, 'dark', async (page, fixture) => {
    await routeTo(page, '#/new');
    const form = page.locator('#new-view');
    const title = form.locator('#new-title');
    await title.fill('Keep this draft');
    const button = form.getByRole('button', { name: 'Import .md files', exact: true });
    await expect(button).toHaveAccessibleDescription('Valid files are imported immediately as Open tickets. This form stays unchanged.');
    const [picker] = await Promise.all([page.waitForEvent('filechooser'), button.tap()]);
    await picker.setFiles({ name: 'fixture.md', mimeType: 'text/markdown', buffer: Buffer.from('# Imported ticket') });
    const receipt = form.getByRole('status').filter({ hasText: 'Imported ticket: kon-imported.' });
    await inViewport(receipt);
    assert.equal(fixture.uploads.length, 1);
    await expect(title).toHaveValue('Keep this draft');
    assert.equal(new URL(page.url()).hash, '#/new');
  }, { height: 568, hasTouch: true, uploadResponse: {
    status: 201, contentType: 'application/json', body: JSON.stringify({ tickets: [{ id: 'kon-imported' }], errors: null }),
  } });
});

test('Compact Schedule reports a rejected save above the footer at 320×340', async t => {
  await withPage(t, 320, 'dark', async (page, fixture) => {
    const endpoint = '/api/tickets/kon-draft/schedule';
    const rejection = 'Could not save the schedule.';
    await page.route('**' + endpoint, route => {
      assert.equal(route.request().method(), 'POST');
      fixture.expectedHTTPFailures.push(base + endpoint);
      return route.fulfill({ status: 503, json: { error: rejection } });
    });
    await openTicket(page, 'kon-draft');
    await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).tap();
    await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Schedule…', exact: true }).tap();
    const schedule = page.getByRole('dialog', { name: 'Start later', exact: true });
    const draft = schedule.getByRole('textbox', { name: 'Start date or duration', exact: true });
    await draft.fill('2h');
    await draft.blur();
    await page.setViewportSize({ width: 320, height: 340 });
    const save = schedule.getByRole('button', { name: 'schedule', exact: true });
    await save.tap();
    const alert = schedule.getByRole('alert');
    await expect(alert).toHaveText(`Result uncertain; refresh before trying again: ${rejection}`);
    await inViewport(alert);
    assert.ok(await alert.evaluate(el => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    }), 'The Schedule error is not clipped or covered');
    await inViewport(save);
    await expect(save).toBeEnabled();
    await expect(draft).toHaveValue('2h');
  }, { height: 568, hasTouch: true });
});

test('Mobile Settings index keeps the General stepper and storage edits in one draft', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    const view = settingsView(page);
    await expect(view.locator('.mobile-settings-file')).toContainText('Saved to config.yaml');
    await expect(view.getByRole('combobox', { name: 'Settings section' })).toHaveCount(0);
    await view.getByRole('button', { name: 'Increase worker limit' }).tap();
    await expect(view.locator('#gen-max_concurrent_agents')).toHaveValue('4');
    const storage = view.locator('.mobile-settings-storage');
    await storage.locator('summary').tap();
    await storage.getByRole('textbox', { name: 'Tickets directory' }).fill('/fixtures/tickets-new');
    await view.locator('[data-settings-list-back]').tap();
    await expect(view.getByRole('heading', { name: 'Settings', exact: true })).toBeFocused();
    const sections = view.getByRole('navigation', { name: 'Settings sections' });
    await expect(sections.getByRole('button')).toHaveCount(12);
    await sections.getByRole('button', { name: 'Environment', exact: true }).tap();
    await expect(view.getByRole('heading', { name: 'Environment', exact: true })).toBeVisible();
    await settingsSection(page, 'general');
    await expect(view.locator('#gen-max_concurrent_agents')).toHaveValue('4');
    await expect(storage.getByRole('textbox', { name: 'Tickets directory' })).toHaveValue('/fixtures/tickets-new');
    assert.deepEqual(settingsWrites(fixture), []);
    await settingsButton(page, 'Save & reload').tap();
    await expect(view.getByText('Saved at', { exact: false })).toBeVisible();
    const [write] = settingsWrites(fixture);
    assert.match(write.body.content, /^max_concurrent_agents: 4$/m);
    assert.match(write.body.content, /^tickets_dir: .*\/fixtures\/tickets-new/m);
    await noPageOverflow(page);
  }, { height: 844, rawConfig: settingsRaw, hasTouch: true });
});

test('Settings listener presets, URL preview and masked token share a draft', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await routeTo(page, '#/settings/web');
    const view = settingsView(page);
    const loopback = view.getByRole('radio', { name: 'Loopback', exact: true });
    await expect(loopback).toBeChecked();
    await view.getByRole('radio', { name: 'All interfaces', exact: true }).check();
    await expect(view.getByRole('heading', { name: /Non-loopback address without/ })).toBeVisible();
    await settingsReveal(page, 'web.host', /Listener address/);
    await expect(view.getByRole('radio', { name: 'All interfaces', exact: true })).toBeFocused();
    await view.getByRole('radio', { name: 'Custom', exact: true }).check();
    await view.getByRole('textbox', { name: 'Custom listener address' }).fill('::1');
    await expect(view.locator('.settings-web-url code')).toHaveText('http://[::1]:8080');
    const token = view.locator('#web-token');
    await token.fill('fixture-token');
    await expect(token).toHaveAttribute('type', 'password');
    await view.getByRole('button', { name: 'Show access token' }).click();
    await expect(token).toHaveAttribute('type', 'text');
    await view.getByRole('button', { name: 'Hide access token' }).click();
    const review = view.getByRole('button', { name: 'Review changes' });
    await expect(review).not.toContainText('fixture-token');
    await review.click();
    await expect(view.locator('#settings-review-diff')).toContainText('Access token change hidden');
    await expect(view.locator('#settings-review-diff')).not.toContainText('fixture-token');
    await settingsButton(page, 'Discard').click();
    await expect(loopback).toBeChecked();
    assert.deepEqual(settingsWrites(fixture), []);
    await noPageOverflow(page);
  }, { rawConfig: settingsRaw.replace('  token: never-search-web-token\n', '') });
});

test('Settings agent filter keeps an active editor and search reveals a filtered agent', async t => {
  const rawConfig = settingsRaw.replace('agents:\n', 'agents:\n  claude-fixture:\n    binary: claude\n    args: [--model, sonnet]\n');
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/agents');
    const view = settingsView(page);
    const filter = view.getByRole('searchbox', { name: 'Filter by agent name or model' });
    await filter.fill('sonnet');
    await expect(view.getByRole('row', { name: /claude-fixture/ })).toBeVisible();
    await expect(view.getByRole('row', { name: /fixture-agent/ })).toHaveCount(0);
    await settingsButton(page, 'claude-fixture').click();
    await expect(view.getByRole('heading', { name: 'claude-fixture', exact: true })).toBeFocused();
    const binary = view.getByRole('textbox', { name: 'Binary', exact: true });
    await binary.fill('custom-cli');
    await expect(binary).toBeFocused();
    await expect(binary).toHaveValue('custom-cli');
    await filter.fill('other model');
    await settingsReveal(page, 'agents.fixture-agent.binary', /fixture-agent/);
    await expect(binary).toBeFocused();
    await expect(binary).toHaveValue('pi');
    await expect(filter).toHaveValue('');
    assert.deepEqual(settingsWrites(fixture), []);
  }, { rawConfig });
});

test('Compact routed forms: Settings stage overrides use the per-agent grid', async t => {
  await withPage(t, 320, 'light', async page => {
    await routeTo(page, '#/settings/stages');
    const view = settingsView(page);
    await view.getByRole('button', { name: 'Edit code stage', exact: true }).tap();
    const overrides = view.locator('details[data-settings-overrides]');
    await overrides.locator('summary').tap();
    const model = overrides.getByRole('textbox', { name: 'pi Model', exact: true });
    await expect(model).toHaveValue('fixture-model');
    await expect(model.locator('..')).toHaveCSS('display', 'grid');
  }, { height: 568, rawConfig: settingsRaw, hasTouch: true });
});

test('Compact routed forms: Settings reveals a closed field and still guards the draft after rotation', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    const paths = settingsView(page).locator('details').filter({ hasText: 'Paths and naming' });
    await expect(paths).not.toHaveAttribute('open');
    await inViewport(settingsView(page).locator('[data-settings-list-back]'));
    await inViewport(settingsSearch(page));
    await settingsSearch(page).fill('branch_prefix');
    await page.getByRole('region', { name: 'Settings search results' }).getByRole('button', { name: /General Branch prefix/ }).click();
    const field = page.locator('#gen-branch_prefix');
    await expect(paths).toHaveAttribute('open');
    await expect(field).toBeFocused();
    await field.fill('compact-draft');
    await expectFieldAboveCompactKeyboard(page, field);
    await resizeWithCompactFormDraft(page, [[field, 'compact-draft']]);
    const review = settingsButton(page, 'Review changes');
    await inViewport(review);
    await expect(review).toHaveAccessibleDescription('1 unsaved change');
    await review.tap();
    await expect(review).toHaveAttribute('aria-expanded', 'true');
    await review.tap();
    await inViewport(settingsButton(page, 'Save & reload'));
    await page.evaluate(() => { location.hash = '#/'; });
    const guard = page.locator('#settings-guard-layer');
    await guard.getByRole('button', { name: 'Keep editing', exact: false }).click();
    await expect(guard).toBeHidden();
    await expect(field).toHaveValue('compact-draft');
    assert.equal(settingsWrites(fixture).length, 0);
  }, { height: 568, rawConfig: settingsRaw, hasTouch: true });
});

test('Compact routed forms: Automation keeps prompt, preview and unsaved-edit guard across rotation', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await routeTo(page, '#/automations/new');
    const editor = page.locator('.automations-editor');
    const name = editor.locator('#automation-name');
    const prompt = editor.locator('#automation-prompt');
    const schedule = editor.locator('#automation-schedule');
    await name.fill('Compact fixture');
    await prompt.fill('Keep these draft instructions.');
    await expectFieldAboveCompactKeyboard(page, prompt);
    await schedule.fill('30m');
    await resizeWithCompactFormDraft(page, [[name, 'Compact fixture'], [prompt, 'Keep these draft instructions.'], [schedule, '30m']]);
    await automationSaveReady(page);
    await expect(page.locator('.automations-editor-preview')).toContainText('Keep these draft instructions.');
    await expect(page.locator('.automations-editor-preview')).toBeVisible();
    const cancel = editor.getByRole('button', { name: 'Cancel', exact: true });
    const dismissed = page.waitForEvent('dialog').then(dialog => dialog.dismiss());
    await cancel.tap();
    await dismissed;
    assert.equal(new URL(page.url()).hash, '#/automations/new');
    await expect(prompt).toHaveValue('Keep these draft instructions.');
    assert.ok(!fixture.mutations.some(m => m.path === '/api/automations'));
  }, { height: 568, hasTouch: true });
});

describe('API-backed Automations', { concurrency: 2 }, () => {
  test('Automation compact Stop is available while Run now awaits reconciliation', async t => {
    await withPage(t, 320, 'dark', async (page, fixture) => {
      await routeTo(page, '#/automations/auto-review');
      await automationDetailReady(page, 'auto-review');
      fixture.behavior.loseRun = true;
      await automationButton(page, 'run now').tap();
      await expect(page.locator('.automations-detail').getByRole('alert')).toContainText('Run response lost after allocation');
      await emitAutomationEvent(page);
      const stop = automationButton(page, 'Stop run'), retry = automationButton(page, 'Retry run now');
      await inViewport(stop);
      await inViewport(retry);
      await expect(stop).toBeEnabled();
      await expect(retry).toBeEnabled();
      await automationButton(page, 'More automation actions').tap();
      await inViewport(page.getByRole('menuitem', { name: 'delete automation' }));
      await page.keyboard.press('Escape');
      await stop.tap();
      await expect(stop).toBeHidden();
      assert.equal(fixture.mutations.findLast(m => m.path.endsWith('/stop')).body.n, 30);
      await retry.tap();
      await expect(retry).toBeHidden();
      const requests = fixture.mutations.filter(m => m.path.endsWith('/run'));
      assert.equal(requests.length, 2);
      assert.deepEqual(requests[0].body, requests[1].body);
      assert.equal(fixture.runReceipts.size, 1);
      assert.equal(fixture.definitions.get('auto-review').last_run.result, 'stopped by user');
    }, { hasTouch: true, height: 568 });
  });

  for (const width of [320, 1280]) test(`Automation row keyboard entry and Back restore focus / ${width}px`, async t => {
    await withPage(t, width, 'dark', async page => {
      await routeTo(page, '#/automations');
      const opener = automationButton(page, 'Open Repository review');
      await opener.press('Enter');
      await automationDetailReady(page, 'auto-review');
      await expect(page.locator('.automations-list')).toHaveJSProperty('inert', true);
      if (width === 320) {
        const back = automationButton(page, 'Back to automations');
        await expect(back).toBeFocused();
        await page.keyboard.press('Enter');
      } else {
        await expect(page.locator('.automations-detail').getByRole('tab', { name: /^Runs/ })).toBeFocused();
        await page.keyboard.press('Escape');
      }
      await page.waitForURL('**/#/automations');
      await expect(page.locator('.automations-list')).toHaveJSProperty('inert', false);
      await expect(opener).toBeFocused();
    }, { height: 568 });
  });

  test('Automation compact menu supports keyboard navigation and focus return', async t => {
    await withPage(t, 390, 'dark', async page => {
      await routeTo(page, '#/automations/auto-review');
      await automationDetailReady(page, 'auto-review');
      const trigger = automationButton(page, 'More automation actions');
      const menu = page.getByRole('menu', { name: 'Automation actions' });
      const edit = menu.getByRole('menuitem', { name: 'Edit', exact: true });
      const duplicate = menu.getByRole('menuitem', { name: 'Duplicate', exact: true });
      const remove = menu.getByRole('menuitem', { name: 'Delete automation', exact: true });
      await trigger.press('Enter');
      await expect(edit).toBeFocused();
      await page.keyboard.press('ArrowDown');
      await expect(duplicate).toBeFocused();
      await page.keyboard.press('ArrowUp');
      await expect(edit).toBeFocused();
      await page.keyboard.press('ArrowUp');
      await expect(remove).toBeFocused();
      await page.keyboard.press('Home');
      await expect(edit).toBeFocused();
      await page.keyboard.press('End');
      await expect(remove).toBeFocused();
      await page.keyboard.press('Escape');
      await expect(menu).toBeHidden();
      await expect(trigger).toHaveAttribute('aria-expanded', 'false');
      await expect(trigger).toBeFocused();
      assert.equal(new URL(page.url()).hash, '#/automations/auto-review', 'Escape only dismisses the menu');
      await page.keyboard.press('ArrowUp');
      await expect(remove).toBeFocused();
      await page.keyboard.press('Tab');
      await expect(menu).toBeHidden();
      await expect(automationButton(page, 'Run now')).toBeFocused();
      await trigger.click();
      await expect(edit).toBeFocused();
      await page.keyboard.press('Enter');
      await page.waitForURL('**/#/automations/auto-review/edit');
      await expect(page.locator('#automation-name')).toBeFocused();
      await automationButton(page, 'Back').press('Enter');
      await expect(automationButton(page, 'Back to automations')).toBeFocused();
    }, { height: 700 });
  });

  for (const width of [320, 390, 767, 768, 1280]) for (const theme of themes) {
    test(`routes, editor controls, retry, conflict and dirty guards / ${width}px / ${theme}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await openTicket(page, 'kon-draft', source);
        await routeTo(page, '#/automations');
        await automationButton(page, /^new automation$/i).first().click();
        await page.waitForURL('**/#/automations/new');
        const view = page.locator('.automations-view'), editor = page.locator('.automations-editor');
        assert.equal(await view.getByRole('switch', { name: 'Runs on schedule' }).getAttribute('aria-checked'), 'true');
        await model(page, 'automationsDraft.name').fill('Daily fixture review');
        await model(page, 'automationsDraft.prompt').fill('Review with ordinary agent permissions.');
        await model(page, 'automationsDraft.path').fill('/fixtures/repository-with-a-long-name');
        await model(page, 'automationsDraft.model').fill('opus');
        await model(page, 'automationsDraft.timeout').fill('45m');
        const agent = editor.locator('#automation-agent:visible');
        const fallback = editor.locator('select');
        if (await agent.count()) { await agent.click(); await page.getByRole('option', { name: /fixture-agent/ }).click(); }
        else if (await fallback.count()) await fallback.selectOption('fixture-agent');
        for (const name of ['every hour', 'every 6h', 'daily 09:00', 'weekdays 09:00', 'nightly 03:00', 'mondays 10:00']) {
          await automationButton(page, name).click(); assert.equal(await automationButton(page, name).getAttribute('aria-pressed'), 'true');
        }
        const malformedPreview = page.waitForResponse(r => r.url() === base + '/api/automations/preview'
          && r.request().postDataJSON().schedule === '0 9 * *');
        await model(page, 'automationsDraft.schedule').fill('0 9 * *');
        assert.equal((await malformedPreview).status(), 400, 'Nonempty malformed input reaches authoritative preview');
        await visible(view.getByText(/cron takes 5 fields/));
        await model(page, 'automationsDraft.schedule').fill('30m');
        await model(page, 'automationsDraft.timezone').fill('Invalid/Zone');
        await visible(view.getByText('Invalid timezone', { exact: true }));
        await model(page, 'automationsDraft.schedule').fill('0 9 * * 1-5');
        await model(page, 'automationsDraft.timezone').fill('Europe/Berlin');
        await automationPreviewReady(page);
        assert.match(await editor.locator('ol').innerText(), /09:00/);
        await expect(editor.locator('ol time')).toHaveCount(3);
        for (const label of ['Repository checkout', 'Fresh worktree']) await automationButton(view.getByRole('group', { name: 'Workspace' }), label).click();
        for (const label of ['Queue', 'Replace', 'Skip']) {
          const button = automationButton(view.getByRole('group', { name: 'If still running' }), label); await button.click(); await expect(button).toHaveAttribute('aria-pressed', 'true');
        }
        await automationButton(editor, 'Manual only').click();
        const enabled = view.getByRole('switch', { name: 'Runs on schedule' });
        await expect(enabled).toHaveAttribute('aria-checked', 'false');
        await expect(model(page, 'automationsDraft.schedule')).toHaveValue('0 9 * * 1-5');
        await enabled.click();
        await expect(automationButton(editor, 'On a schedule')).toHaveAttribute('aria-pressed', 'true');
        await enabled.click();
        await noPageOverflow(page); await automationSaveReady(page);
        fixture.behavior.loseCreate = true;
        await automationButton(page, 'create automation').click();
        await visible(view.getByText(/Create response lost after commit/));
        assert.equal(await model(page, 'automationsDraft.name').isDisabled(), true);
        await automationButton(page, 'retry save').click();
        await automationDetailReady(page, 'auto-created-0'); assert.equal(fixture.definitions.size, 2);
        assert.equal(new URL(page.url()).hash, '#/automations/auto-created-0');
        const saved = fixture.definitions.get('auto-created-0'); assert.equal(saved.model, 'opus'); assert.equal(saved.timeout, '45m'); assert.equal(saved.enabled, false); assert.equal(saved.overlap, 'skip');
        await page.reload({ waitUntil: 'domcontentloaded' }); await automationDetailReady(page, saved.id);
        if (width < 768) await automationMenuAction(page, 'edit');
        else await automationButton(page, 'edit').click();
        await page.waitForURL('**/#/automations/auto-created-0/edit');
        assert.equal(await model(page, 'automationsDraft.prompt').inputValue(), 'Review with ordinary agent permissions.');
        await model(page, 'automationsDraft.prompt').fill('My unsaved instructions');
        page.once('dialog', dialog => dialog.dismiss()); await automationButton(page, 'cancel').click();
        assert.equal(await model(page, 'automationsDraft.prompt').inputValue(), 'My unsaved instructions');
        page.once('dialog', dialog => dialog.dismiss()); await page.evaluate(() => { location.hash = '#/automations'; });
        await page.waitForURL('**/#/automations/auto-created-0/edit');
        fixture.definitions.set(saved.id, { ...saved, revision: 2, prompt: 'Saved by another browser.' });
        await automationSaveReady(page); await automationButton(page, 'save changes').click();
        await visible(automationButton(page, 'reload saved version'));
        assert.equal(await model(page, 'automationsDraft.prompt').inputValue(), 'My unsaved instructions');
        page.once('dialog', dialog => dialog.accept()); await automationButton(page, 'reload saved version').click();
        await page.waitForFunction(() => Alpine.$data(document.body).automationsDraft.prompt === 'Saved by another browser.');
        await model(page, 'automationsDraft.prompt').fill('SSE draft stays local');
        fixture.definitions.set(saved.id, { ...fixture.definitions.get(saved.id), revision: 3, prompt: 'SSE saved prompt' });
        await emitAutomationEvent(page); await visible(automationButton(page, 'reload saved version'));
        await emitAutomationEvent(page, 'open'); assert.equal(await model(page, 'automationsDraft.prompt').inputValue(), 'SSE draft stays local');
        page.once('dialog', dialog => dialog.accept()); await automationButton(page, 'cancel').click(); await automationDetailReady(page, saved.id);
        await noPageOverflow(page);
      });
    });
    test(`run history, logs, meters, session, stop and delete / ${width}px / ${theme}`, { timeout: 45000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/automations/auto-review'); await automationDetailReady(page, 'auto-review');
        const detail = page.locator('.automations-detail');
        assert.match(await detail.locator('.automations-meters').innerText(), /214[\s\S]*95%[\s\S]*4m 12s/);
        if (width < 768) {
          const row = detail.locator('.automations-recent-run').first();
          await expect(row).toContainText('Run #29');
          await expect(row).toContainText('Complete');
          await expect(row).toContainText('4m 12s');
          await expect(row).toContainText('Schedule · $0.31');
          await expect(row).toContainText('Fixture result for run 29');
        } else {
          assert.equal(await detail.locator('.automations-run-mark').count(), 24);
          assert.equal(await detail.locator('.automations-run-strip button').count(), 0, 'Runs open through the labelled list controls, not tiny chart targets');
          await expect(detail.locator('.automations-run-strip')).toContainText(/8 complete.*8 failed.*8 skipped/s);
          const row = detail.locator('tbody tr').first();
          await expect(row).toContainText('Complete');
          await expect(row).toContainText('Nov 10, 09:00');
          await expect(row).toContainText('Fixture result for run 29');
        }
        await automationButton(page, 'show more').click(); await page.waitForFunction(() => Alpine.$data(document.body).automationsHistory.length === 29);
        await noPageOverflow(page);
        await automationButton(page, 'Run #29').click(); await visible(detail.getByText('Inspect repository', { exact: true }));
        await noPageOverflow(page);
        await visible(detail.getByText('No regressions <script>not markup</script>', { exact: true }));
        assert.equal(await detail.locator('script').count(), 0);
        await expect(automationButton(page, 'Newer')).toBeDisabled();
        const raw = detail.getByRole('link', { name: 'Raw log', exact: true });
        assert.equal(await raw.getAttribute('href'), '/api/automations/auto-review/runs/29/log?raw=1');
        const popupPromise = page.waitForEvent('popup'); await raw.click(); const popup = await popupPromise; await popup.waitForLoadState();
        assert.match(await popup.locator('body').innerText(), /automation auto-review · run #29/); await popup.close();
        await automationButton(page, 'Older · #28').click(); await visible(detail.getByRole('heading', { name: 'Run #28', exact: true }));
        await automationButton(page, 'Newer · #29').click(); await visible(detail.getByRole('heading', { name: 'Run #29', exact: true }));
        await automationButton(page, 'Back to runs').click();
        await expect(automationButton(page, 'Run #29')).toBeFocused();
        await detail.getByRole('tab', { name: 'Prompt', exact: true }).click(); await visible(detail.getByText('Review recent changes. {{ .Run.Number }}', { exact: true }));
        await automationButton(page, width < 768 ? 'Resume' : 'Resume schedule').click();
        await page.waitForFunction(() => Alpine.$data(document.body).automationsRow()?.enabled);
        await automationButton(page, width < 768 ? 'Pause' : 'Pause schedule').click();
        await page.waitForFunction(() => !Alpine.$data(document.body).automationsRow()?.enabled);
        fixture.behavior.loseRun = true; await automationButton(page, 'run now').click();
        await visible(page.getByText(/Run response lost after allocation/).filter({ visible: true }).first());
        await automationButton(page, 'retry run now').click();
        await page.waitForFunction(() => Alpine.$data(document.body).automationsTab === 'session' && Alpine.$data(document.body).terminalOpen);
        await visible(page.locator('#automation-terminal-session .xterm'));
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        await noPageOverflow(page);
        assert.equal(fixture.runReceipts.size, 1); const posts = fixture.mutations.filter(m => m.path.endsWith('/run'));
        assert.equal(posts.length, 2); assert.deepEqual(posts[0].body, posts[1].body);
        assert.ok(fixture.sockets.some(url => url.pathname === '/ws/automations/auto-review/30'));
        await automationButton(page, 'Watching · take over').click(); await visible(automationButton(page, 'In control · hand back'));
        await expect(page.locator('.mobile-terminal-typing:visible, .mobile-editor-focus:visible, .mobile-terminal-dock:visible')).toHaveCount(0);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).mobileTerminalInputTarget), null);
        await automationButton(page, 'In control · hand back').click(); await visible(automationButton(page, 'Watching · take over'));
        await automationButton(page, 'Follow output').click();
        await automationButton(page, 'Watching · take over').click();
        const running = fixture.definitions.get('auto-review');
        const replacement = { ...running.current_run, n: 31, invocation_id: 'fixture-sse-replacement' };
        fixture.runs.unshift(replacement); fixture.definitions.set(running.id, { ...running, current_run: replacement });
        await emitAutomationEvent(page);
        await page.waitForFunction(() => { const app = Alpine.$data(document.body); return app.terminalSubjectKey === 'automation:auto-review:31' && app.terminalConnected; });
        assert.ok(fixture.sockets.some(url => url.pathname === '/ws/automations/auto-review/31'));
        await visible(automationButton(page, 'Watching · take over'));
        await automationButton(page, 'Stop run').click();
        await page.waitForFunction(() => !Alpine.$data(document.body).automationsRow()?.running);
        assert.equal(fixture.definitions.get('auto-review').last_run.result, 'stopped by user');
        assert.equal(fixture.mutations.findLast(m => m.path.endsWith('/stop')).body.n, 31);
        await automationMenuAction(page, 'delete automation');
        const dialog = page.getByRole('dialog', { name: 'Delete automation', exact: true }); await visible(dialog);
        await automationButton(dialog, 'Cancel').click(); assert.equal(fixture.definitions.size, 1);
        await automationMenuAction(page, 'Delete automation');
        await automationButton(dialog, 'Delete automation').click();
        await page.waitForURL('**/#/automations'); assert.equal(fixture.definitions.size, 0);
        await visible(page.getByText(/deleted auto-review · logs kept/)); await noPageOverflow(page);
      });
    });
  }
});

async function automationScreenshot(page, label) {
  const directory = process.env.KONTORA_BROWSER_SCREENSHOTS || join(tmpdir(), 'kontora-automation-browser');
  await mkdir(directory, { recursive: true });
  const png = await page.screenshot({ path: join(directory, `${engine}-${label}.png`), animations: 'disabled' });
  assert.equal(png.subarray(1, 4).toString(), 'PNG'); assert.ok(png.length > 10000);
}
// Fixture-only before/after evidence; the output directory must be outside the checkout.
const captureDirectory = process.env.KONTORA_MOBILE_CAPTURE_DIR;
async function mobileCapture(page, width, theme, state) {
  await page.evaluate(() => document.fonts.ready);
  const directory = join(captureDirectory, engine, `${width}-${theme}`);
  await mkdir(directory, { recursive: true });
  const png = await page.screenshot({ path: join(directory, `${state}.png`), animations: 'disabled' });
  assert.equal(png.subarray(1, 4).toString(), 'PNG');
  assert.ok(png.length > 1000, `Empty capture: ${state}`);
}
for (const [width, theme] of [[390, 'dark'], [768, 'light'], [1440, 'dark']]) {
  test(`blocked run Summary leads with the next step / ${width}px / ${theme}`, async t => {
    const next = 'Add approved staging credentials and retry the run.';
    const why = 'The staging account is missing credentials.';
    const invocation = 'd83a4401-1375-49a4-88ad-a0173dac66c3';
    const summary = 'Added the offline checks for the deployment.';
    const run = { stage: 'code', run_outcome: 'blocked', agent: 'fixture-agent', model: 'fixture/model', effort: 'high', exit_code: 0,
      next_step: next, started_at: '2026-10-01T10:00:00Z' };
    const history = [
      { ...run, run: 0, summary: 'Added the deployment checks.', outcome_reason: 'The test environment was unavailable. Next step: ' + next,
        completed_at: '2026-10-01T10:07:32Z' },
      { ...run, run: 1, summary, outcome_reason: why + ' Next step: ' + next, invocation_id: invocation,
        completed_at: '2026-10-01T10:06:35Z' },
    ];
    const phone = width < 768;
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      if (!phone) await detailPanel(page, 'Summary');
      else await detailPanel(page, 'Ticket');
      const detail = page.locator(phone ? '.mobile-detail' : '[data-ticket-detail]').filter({ visible: true });
      const blocker = detail.getByRole('region', { name: 'Run blocker' });
      await expect(blocker.getByRole('heading', { name: 'Blocked after 2 attempts' })).toBeVisible();
      await expect(blocker.getByText('executable blocked', { exact: true })).toBeVisible();
      await expect(blocker.getByText(next, { exact: true })).toBeVisible();
      await expect(blocker.getByText(why, { exact: true })).toBeVisible();
      await expect(detail.getByText(next, { exact: false }).filter({ visible: true })).toHaveCount(1);
      await expect(detail.getByText(why, { exact: false }).filter({ visible: true })).toHaveCount(1);
      await expect(blocker.getByRole('button')).toHaveCount(0);
      if (phone) {
        await expect(detail.getByRole('listitem', { name: 'code: Blocked' })).toBeVisible();
        if (captureDirectory) await mobileCapture(page, width, theme, 'blocked-run-summary');
        return;
      }
      // The commit sits in the header now, so nothing stands beside the Summary.
      const header = page.locator('[data-ticket-meta]');
      await expect(header.getByRole('button', { name: 'Copy commit abc1234' })).toBeVisible();
      const headerBox = await header.boundingBox(), blockerBox = await blocker.boundingBox();
      assert.ok(headerBox.y + headerBox.height <= blockerBox.y, 'The header commit sits above the Summary');
      await expect(detail.locator('.summary-rail')).toHaveCount(0);
      const ribbon = detail.getByRole('button', { name: /^code, blocked, 2 runs,/ });
      await expect(ribbon).toBeEnabled();
      await expect(ribbon.getByText('✓', { exact: true })).toBeHidden();
      // The runs rail lists every attempt; the Overview shows one in full.
      const rows = detail.getByRole('region', { name: 'Runs', exact: true }).getByRole('button');
      await expect(rows).toHaveCount(2);
      await expect(rows.first()).toHaveAccessibleName('code, attempt 1 · model · high, blocked, 7m 32s, $0.41');
      await expect(rows.last()).toHaveAccessibleName('code, attempt 2 · model · high, blocked, 6m 35s, $0.24');
      await expect(rows.last()).toHaveAttribute('aria-current', 'true');
      const shown = detail.locator('[data-overview-run]');
      const head = shown.locator('.overview-run-head');
      await expect(shown.getByRole('heading', { name: 'Latest run', exact: true })).toBeVisible();
      await expect(head).toContainText('attempt 2');
      await expect(head).toContainText('6m 35s');
      await expect(head).toContainText('$0.24');
      if (captureDirectory) await mobileCapture(page, width, theme, 'blocked-run-summary');
      await expect(detail.getByRole('region', { name: 'Run history' })).toBeHidden();
      const copy = shown.getByRole('button', { name: 'Copy invocation ID' });
      await expect(copy).toHaveText('invocation d83a4401…');
      await expect(copy).toHaveAttribute('title', invocation);
      await page.evaluate(() => {
        Object.defineProperty(navigator.clipboard, 'writeText', { value: async text => { window.copiedInvocation = text; } });
      });
      await copy.focus();
      await copy.press('Enter');
      await expect(copy).toHaveText('✓ copied');
      assert.equal(await page.evaluate(() => window.copiedInvocation), invocation);
      await rows.first().click();
      await expect(rows.first()).toHaveAttribute('aria-current', 'true');
      await expect(shown.getByRole('heading', { name: 'Selected run', exact: true })).toBeVisible();
      await expect(head).toContainText('attempt 1');
      await expect(head).toContainText('7m 32s');
      await expect(shown.getByText('The test environment was unavailable.', { exact: true })).toBeVisible();
      // The blocker already gives the next step; the picked run does not repeat it.
      await expect(detail.getByText(next, { exact: false }).filter({ visible: true })).toHaveCount(1);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).activeTab), 'summary');
      await noPageOverflow(page);
      await ribbon.click();
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).activeTab)).toBe('activity');
      await expect(rows.last()).toHaveAttribute('aria-current', 'true');
      assert.ok(fixture.requests.some(r => activityRead(r, 'kon-draft', 'code', 1)));
    }, { ticket: { status: 'paused', execution_active: false, stage: 'code', stages: ['code'], summary, history,
      branch: 'fixture/blocked', last_error: 'executable blocked: ' + history[1].outcome_reason },
    costs: { 'kon-draft': { id: 'kon-draft', cost_usd: '0.65', tracked_runs: 2, priced_runs: 2, stages: [], runs: [
      { history_index: 0, cost_usd: '0.41' }, { history_index: 1, cost_usd: '0.24' },
    ] } },
    changes: { 'kon-draft': { base: 'main', branch: 'fixture/blocked', files: [], commits: [{ sha: 'abc1234', subject: 'Add deployment checks' }] } },
    });
  });
}

const boardFilterToggle = page => page.getByRole('button', { name: 'Filter', exact: true });
const boardFilterBar = page => page.getByRole('group', { name: 'Board filters', exact: true });
const boardFilterAdd = page => boardFilterBar(page).getByRole('button', { name: 'Add filter', exact: true });

async function openBoardFacet(page, name) {
  await boardFilterAdd(page).click();
  await page.getByRole('button', { name, exact: true }).click();
}

test('board filters persist in the URL, including search and a hidden bar', async t => {
  const local = ticket('kon-local-filter', 'Local fixture');
  const remote = ticket('kon-remote-filter', 'Remote fixture', { source });
  await withPage(t, 1280, 'dark', async page => {
    const search = page.getByRole('textbox', { name: 'Search tickets', exact: true });
    const bar = boardFilterBar(page);
    const toggle = boardFilterToggle(page);
    const titles = page.locator('#board-cols .card-title');
    const params = () => new URL(page.url()).searchParams;
    await search.focus();
    await page.keyboard.press('f');
    await expect(search).toHaveValue('f');
    await expect(bar).toBeHidden();
    await search.fill('');
    await toggle.focus();
    await page.keyboard.press('f');
    await expect(bar).toBeVisible();
    await openBoardFacet(page, 'Machine');
    const localRow = page.getByRole('checkbox', { name: /^Test Mac\b/ });
    const remoteRow = page.getByRole('checkbox', { name: /^studio\b/ });
    await localRow.click();
    await expect(localRow).toHaveAttribute('aria-checked', 'true');
    await expect(titles).toHaveCount(2);
    await remoteRow.click();
    await expect(titles).toHaveCount(2);
    await expect(remoteRow).toHaveAttribute('aria-checked', 'true');
    await page.keyboard.press('Escape');
    await expect(boardFilterAdd(page)).toBeFocused();
    await search.fill('Remote');
    await expect(titles).toHaveText([remote.title]);
    await toggle.click();
    await expect(bar).toBeHidden();
    assert.equal(params().get('filters'), 'machine:="test mac" machine:=studio');
    assert.equal(params().get('q'), 'Remote');
    assert.equal(params().has('filterBar'), false);
    await page.reload({ waitUntil: 'domcontentloaded' });
    await ready(page);
    await expect(titles).toHaveText([remote.title]);
    await expect(search).toHaveValue('Remote');
    await expect(bar).toBeHidden();
    await expect(toggle).toHaveText('Filter 1', { useInnerText: true });
    await toggle.click();
    const pill = bar.getByRole('button', { name: 'machine Test Mac +1' });
    await pill.click();
    await expect(localRow).toHaveAttribute('aria-checked', 'true');
    await expect(remoteRow).toHaveAttribute('aria-checked', 'true');
    const popup = page.getByRole('group', { name: 'Filter options', exact: true });
    assert.ok((await popup.boundingBox()).y > (await pill.boundingBox()).y + (await pill.boundingBox()).height);
    if (captureDirectory) await mobileCapture(page, 1280, 'dark', 'board-filters-machine');
    await bar.getByRole('button', { name: 'Clear board filters' }).click();
    assert.equal(params().has('filters'), false);
    assert.equal(params().get('filterBar'), '1');
    await expect(search).toHaveValue('Remote');
    await page.getByRole('button', { name: 'Clear search' }).click();
    await expect(titles).toHaveCount(2);
    assert.equal(params().has('q'), false);

    await search.fill('Remote machine:=studio');
    const typedPill = bar.getByRole('button', { name: 'machine studio', exact: true });
    await typedPill.click();
    await expect(remoteRow).toHaveAttribute('aria-checked', 'true');
    await remoteRow.focus();
    await page.keyboard.press('f');
    await expect(bar).toBeHidden();
    await expect(toggle).toBeFocused();
    await toggle.click();
    await bar.getByRole('button', { name: 'Clear board filters' }).click();
    await expect(search).toHaveValue('Remote');
    assert.equal(params().get('q'), 'Remote');
  }, { sidebar: true, onlyRecords: true, config: { instance_name: 'Test Mac' }, records: [local, remote] });
});

test('desktop project filter shares the sidebar, board pills, and project palette', async t => {
  const projects = ['astra', 'kontora', 'website'].map(name => ({ name, path: `/fixtures/${name}` }));
  const records = [
    ticket('ast-draft', 'Astra draft', { path: projects[0].path }),
    ticket('kon-draft', 'Kontora project draft', { path: projects[1].path }),
    ticket('ast-epic', 'Astra epic', { path: projects[0].path, kind: 'epic', epic_mode: 'passive' }),
    ticket('kon-epic', 'Kontora epic', { path: projects[1].path, kind: 'epic', epic_mode: 'passive' }),
  ];
  await withPage(t, 1280, 'light', async page => {
    const sidebar = page.getByRole('group', { name: 'Show tickets from' });
    const rail = page.getByRole('complementary').filter({ has: sidebar });
    const astra = sidebar.getByRole('button', { name: 'astra 1', exact: true });
    const kontora = sidebar.getByRole('button', { name: 'kontora 1', exact: true });
    const website = sidebar.getByRole('button', { name: 'website 0', exact: true });
    const clear = rail.getByRole('button', { name: 'Clear the project filter' });
    const titles = page.locator('#board-cols .card-title');
    const bar = boardFilterBar(page);
    const filter = () => new URL(page.url()).searchParams.get('filters');
    const modifier = (await page.evaluate(() => navigator.platform)).startsWith('Mac') ? 'Meta' : 'Control';

    await rail.getByRole('button', { name: 'Stats', exact: true }).click();
    await astra.click();
    assert.equal(filter(), 'project:=astra');
    await expect(titles).toHaveText(['Astra draft']);
    await expect(bar.getByRole('button', { name: 'project astra' })).toBeVisible();
    await expect(boardFilterToggle(page)).toHaveText('Filter 1', { useInnerText: true });
    await expect(astra).toHaveAttribute('aria-pressed', 'true');
    await expect(rail.getByText('1 of 2', { exact: true })).toBeVisible();
    await expect(rail.getByRole('button', { name: /^Kontora epic/ })).toBeHidden();
    await astra.click();
    assert.equal(filter(), null);
    await astra.click();
    await kontora.click({ modifiers: [modifier] });
    assert.equal(filter(), 'project:=astra project:=kontora');
    await expect(bar.getByRole('button', { name: 'project astra +1', exact: true })).toBeVisible();
    await expect(boardFilterToggle(page)).toHaveText('Filter 1', { useInnerText: true });
    await kontora.press(`${modifier}+Enter`);
    assert.equal(filter(), 'project:=astra');

    await expect(website).toBeHidden();
    await sidebar.getByRole('button', { name: '1 idle', exact: true }).click();
    await expect(website).toBeVisible();
    await page.reload({ waitUntil: 'domcontentloaded' });
    await ready(page);
    await expect(website).toBeVisible();
    await website.click();
    assert.equal(filter(), 'project:=website');
    await expect(website).toHaveAttribute('aria-pressed', 'true');
    await expect(sidebar.getByRole('button', { name: 'hide idle', exact: true })).toBeHidden();
    await expect(rail.getByText('No epics in these projects')).toBeVisible();
    await clear.click();
    assert.equal(filter(), null);

    const input = page.getByRole('combobox', { name: 'Command palette input' });
    const dialog = page.getByRole('dialog', { name: 'Command palette' });
    await page.keyboard.press(`${modifier}+k`);
    await input.fill('proj');
    await expect(dialog.getByRole('option').first()).toContainText('Filter by project…');
    await input.press('End');
    await input.press('ArrowRight');
    await expect(input).toHaveAttribute('placeholder', 'Show only a project…');
    await expect(dialog.getByRole('option', { name: /Clear the project filter/ })).toBeHidden();
    await input.press('Backspace');
    await expect(input).toHaveAttribute('placeholder', 'Search tickets, or type a command…');
    await input.fill('as');
    await expect(dialog.getByRole('option').first()).toContainText('astra');
    await input.press('Tab');
    await expect(input).toHaveAttribute('placeholder', 'Show only a project…');
    await expect(dialog.getByRole('option', { name: /astra/ })).toContainText('1 on board · 1 open');
    await input.press(`${modifier}+Enter`);
    await expect(input).toHaveValue('');
    assert.equal(filter(), 'project:=astra');
    await expect(dialog.getByRole('option', { name: /Clear the project filter/ })).toBeVisible();
    await input.fill('kon');
    await input.press('Enter');
    await expect(dialog).toBeHidden();
    await expect(titles).toHaveText(['Kontora project draft']);
    assert.equal(filter(), 'project:=kontora');
    await page.keyboard.press(`${modifier}+k`);
    await input.fill('project ');
    await expect(input).toHaveAttribute('placeholder', 'Search tickets, or type a command…');
    await input.press('Escape');
    await expect(dialog).toBeHidden();
  }, { sidebar: true, onlyRecords: true, config: { projects }, records });
});

test('desktop command palette applies status, agent and activity board filters by keyboard', async t => {
  const records = [
    ticket('kon-done', 'Unmerged change', { status: 'done', merge_state: 'unmerged', agent: 'codex', updated_at: '2026-12-06T11:00:00Z' }),
    ticket('kon-input', 'Awaiting input', { status: 'in_progress', waiting_for_input: true, agent: 'claude', updated_at: '2026-12-05T11:00:00Z' }),
    ticket('kon-open', 'Unfiltered draft', { status: 'open', agent: 'codex' }),
  ];
  await withPage(t, 1280, 'dark', async page => {
    const dialog = page.getByRole('dialog', { name: 'Command palette' });
    const input = dialog.getByRole('combobox');
    const selected = dialog.getByRole('option', { selected: true });
    const bar = boardFilterBar(page);
    const filter = () => new URL(page.url()).searchParams.get('filters');
    const modifier = (await page.evaluate(() => navigator.platform)).startsWith('Mac') ? 'Meta' : 'Control';
    const open = () => page.keyboard.press(`${modifier}+k`);

    await open();
    await input.fill('filter');
    await expect(selected).toContainText('Filter by project…');
    for (const type of ['agent', 'machine', 'last activity', 'status']) {
      await input.press('ArrowDown');
      await expect(selected).toContainText(`Filter by ${type}…`);
    }
    await input.press('Enter');
    await expect(input).toHaveAttribute('placeholder', 'Needs input, unmerged, retried…');
    await expect(dialog.getByRole('option', { name: /Shipped today/ })).toHaveCount(0);
    await input.press('ArrowDown');
    await expect(selected).toContainText('Unmerged');
    await input.press(`${modifier}+Enter`);
    await expect(selected).toContainText('✓ 1');
    await input.press('ArrowUp');
    await expect(selected).toContainText('Needs input');
    await input.press(`${modifier}+Enter`);
    await input.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(bar.getByRole('button', { name: 'is unmerged' })).toBeVisible();
    await expect(bar.getByRole('button', { name: 'is needs input' })).toBeVisible();
    assert.equal(filter(), 'is:unmerged is:needs-input');

    await open();
    await expect(selected).toContainText('unmerged +1');
    if (captureDirectory) await mobileCapture(page, 1280, 'dark', 'palette-active-filters');
    await input.press('Backspace');
    assert.equal(filter(), null);
    await input.press('Escape');
    await page.getByRole('navigation').getByRole('button', { name: 'Stats', exact: true }).click();
    await open();
    await input.fill('codex');
    await expect(selected).toContainText('2 on board');
    await input.press('Enter');
    await expect(bar.getByRole('button', { name: 'agent codex' })).toBeVisible();
    assert.equal(filter(), 'agent:=codex');
    await page.reload({ waitUntil: 'domcontentloaded' });
    await ready(page);
    await expect(bar.getByRole('button', { name: 'agent codex' })).toBeVisible();

    await open();
    await input.fill('activity');
    await expect(selected).toContainText('Filter by last activity…');
    await input.press('Enter');
    await input.fill('2026-12-06..2026-12-06');
    await input.press('ArrowLeft');
    await expect(input).toHaveValue('2026-12-06..2026-12-06');
    await expect(selected).toContainText('from what you typed · 1 ticket');
    await input.press('Enter');
    await expect(dialog).toBeHidden();
    assert.equal(filter(), 'active:2026-12-06..2026-12-06 agent:=codex');
    await expect(page.locator('#board-cols .card-title')).toHaveText(['Unmerged change']);
  }, { sidebar: true, onlyRecords: true, config: { agents: ['claude', 'codex'] }, records });
});

test('board filters apply custom activity ranges and restore saved views', async t => {
  const recent = ticket('kon-recent', 'Recent fixture', { updated_at: '2026-12-03T00:00:00Z' });
  const old = ticket('kon-old', 'Old fixture', { updated_at: '2026-12-02T23:59:59.999Z' });
  await withPage(t, 900, 'light', async (page, fixture) => {
    await boardFilterToggle(page).click();
    const bar = boardFilterBar(page);
    const titles = page.locator('#board-cols .card-title');
    await bar.getByRole('button', { name: 'Any time' }).click();
    const timeMenu = page.getByRole('group', { name: 'Last activity' });
    await timeMenu.getByRole('button', { name: 'Custom range' }).click();
    await expect(timeMenu.getByRole('button', { name: 'Next month' })).toBeDisabled();
    await expect(timeMenu.getByRole('button', { name: '2026-12-07' })).toBeDisabled();
    const from = timeMenu.getByRole('textbox', { name: 'from' });
    const to = timeMenu.getByRole('textbox', { name: 'to' });
    const apply = timeMenu.getByRole('button', { name: 'Apply range' });
    await from.fill('2026-02-31');
    await apply.click();
    await expect(timeMenu.getByRole('alert')).toHaveText('Try now-6h, now or 2026-12-01');
    await expect(titles).toHaveCount(2);
    await timeMenu.getByRole('button', { name: '2026-12-06' }).click();
    await timeMenu.getByRole('button', { name: '2026-12-03' }).click();
    await expect(from).toHaveValue('2026-12-03');
    await expect(to).toHaveValue('2026-12-06');
    await expect(titles).toHaveCount(2);
    if (captureDirectory) await mobileCapture(page, 900, 'light', 'board-filters-custom');
    await apply.click();
    await expect(timeMenu).toBeHidden();
    await expect(titles).toHaveText([recent.title]);
    assert.ok(fixture.boardQueries.some(q => q.activity?.some(range => range.from_ms === Date.parse(recent.updated_at))));
    await expect(page.getByText('∅ nothing matches these filters').first()).toBeVisible();
    const view = bar.getByRole('button', { name: 'Views', exact: true });
    await view.click();
    await page.getByRole('button', { name: 'Save current filters' }).click();
    await bar.getByRole('button', { name: 'Clear board filters' }).click();
    await expect(titles).toHaveCount(2);
    await page.reload({ waitUntil: 'domcontentloaded' });
    await ready(page);
    await view.click();
    await page.getByRole('group', { name: 'Saved views' }).getByTitle('active:2026-12-03..2026-12-06').click();
    await expect(titles).toHaveText([recent.title]);
    await openTicket(page, recent.id);
    await page.goBack();
    await expect(page.locator('[data-ticket-detail]')).toHaveCount(0);
    await expect(titles).toHaveText([recent.title]);
    assert.equal(new URL(page.url()).searchParams.get('filters'), 'active:2026-12-03..2026-12-06');
  }, { onlyRecords: true, records: [recent, old], beforeNavigation: page => page.clock.setFixedTime(new Date('2026-12-06T12:00:00Z')) });
});

const remoteBoardRunning = { status: 'in_progress', execution_active: true, stage: 'code', started_at: '2026-10-01T09:30:00Z' };
const remoteBoardLocal = ticket('kon-local', 'Index recent activity', { ...remoteBoardRunning, claimed_by: 'mac-studio' });
const remoteBoardSecondary = ticket('kon-remote', 'Check the release build', {
  ...remoteBoardRunning, source, claimed_by: 'macbook-pro', can_control: false,
});
const remoteBoardOptions = {
  sidebar: false, onlyRecords: true, config: { instance_name: remoteBoardLocal.claimed_by },
  beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)),
  records: [remoteBoardLocal, remoteBoardSecondary,
    ticket('kon-shared', 'Rebuild the activity index', { ...remoteBoardRunning, source, claimed_by: sourceName, can_control: false }),
    ticket('kon-parked', 'Write the release notes', { source, claimed_by: 'macbook-pro', execution_active: false, can_control: false })],
};
const remoteBoardCard = (page, key, phone = page.viewportSize().width < 768) => phone ? phoneRow(page, key)
  : page.locator(`#board-cols .kt-card[data-ticket-id=${JSON.stringify(key)}]`);
const remoteBoardKey = `${source}/${remoteBoardSecondary.id}`;
const longRemoteStatus = 'awaiting_final_release_authorization';
const longRemotePipeline = 'verify-deployment-artifacts';
const customRemote = ticket('kon-custom', 'Authorize the final release', {
  ...remoteBoardRunning, status: longRemoteStatus, claimed_by: 'macbook-pro', can_control: false,
});
for (const [width, layout] of [[320, 'phone'], [951, 'duo-split'], [1280, 'desktop']]) for (const theme of themes) {
  const phone = layout !== 'desktop';
  const options = {
    ...remoteBoardOptions,
    hasTouch: layout === 'duo-split',
    config: { ...remoteBoardOptions.config, custom_statuses: [longRemoteStatus] },
    records: [...remoteBoardOptions.records.map(row => row === remoteBoardSecondary ? { ...row, pipeline: longRemotePipeline } : row),
      ...(phone ? [customRemote] : [])],
  };
  test(`remote board cards / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await expectTheme(page, theme);
      await expect(page.locator('body')).toHaveAttribute('data-mobile-layout', layout);
      const card = key => remoteBoardCard(page, key, phone);
      const title = phone ? '.mobile-card-title' : '.card-title';
      const stage = phone ? '.mobile-ios-stage-name' : '.card-stage';
      const currentSegment = phone ? '.mobile-ios-segments .is-current' : '.card-seg[data-state="current"]';
      const local = card(remoteBoardLocal.id);
      const remote = card(remoteBoardKey);
      const sameSource = card(`${source}/kon-shared`);
      const parked = card(`${source}/kon-parked`);
      const chipSelector = phone ? '.mobile-ios-machine' : '.remote-owner-tag';
      const chip = remote.locator(chipSelector);
      const expectUnmarked = async card => {
        await expect(card).toBeVisible();
        await expect(card).not.toHaveAttribute('data-remote', /.*/);
        await expect(card).toHaveCSS('background-image', 'none');
      };
      await expectUnmarked(local);
      await expectUnmarked(parked);
      await expect(local.locator(chipSelector)).toBeHidden();
      await expect(remote).toHaveAttribute('data-remote', '');
      await expect(sameSource).toHaveAttribute('data-remote', '');
      await expect(sameSource.locator(chipSelector)).toHaveText(sourceName);
      await expect(chip).toHaveText(remoteBoardSecondary.claimed_by);
      const fits = label => label.evaluate(el => el.clientWidth > 0 && el.scrollWidth <= el.clientWidth);
      assert.ok(await fits(chip.locator('.truncate')), 'A short run owner must fit in the card');
      if (phone) {
        const custom = card(customRemote.id);
        const customChip = custom.locator(chipSelector);
        await expect(custom).toHaveAttribute('data-remote', '');
        await expect(custom.locator('.mobile-card-state')).toBeVisible();
        await expect(customChip).toHaveText(customRemote.claimed_by);
        await expect(customChip).toHaveAttribute('title', customRemote.claimed_by);
        assert.ok(await fits(customChip.locator('.truncate')), 'A short run owner must fit beside a long custom status');
      } else {
        await expect(remote.locator('.card-pipe')).toHaveText(longRemotePipeline);
        assert.ok(await fits(remote.locator('.machine-tag .truncate')), 'A short source name must fit beside a long pipeline');
      }
      const hatch = await remote.evaluate(el => getComputedStyle(el).backgroundImage);
      assert.match(hatch, /^repeating-linear-gradient\(135deg,.*0\.04.*6px\)$/);
      const tokenColor = token => page.evaluate(token => {
        const channels = getComputedStyle(document.documentElement).getPropertyValue(token).trim().split(/,\s*/);
        return `rgb(${channels.join(', ')})`;
      }, token);
      await expect(chip).toHaveCSS('color', await tokenColor('--tx-3'));
      await expect(chip).toHaveCSS('background-color', await tokenColor('--surface-850'));
      await expect(chip).toHaveCSS('border-top-color', await tokenColor('--edge-card'));
      const colors = await Promise.all([[title, 'color'], [stage, 'color'], [currentSegment, 'background-color']]
        .map(async ([selector, prop]) => [remote.locator(selector), prop,
          await local.locator(selector).evaluate((el, prop) => getComputedStyle(el).getPropertyValue(prop), prop)]));
      const expectRemoteStyles = async () => {
        await expect(remote).toHaveCSS('opacity', '1');
        await expect(remote).toHaveCSS('background-image', hatch);
        for (const [locator, prop, value] of colors) await expect(locator).toHaveCSS(prop, value);
      };
      await expectRemoteStyles();
      await remote.locator(title).hover();
      await expectRemoteStyles();
      const updateOwner = async claimed_by => {
        const record = fixture.records.get(remoteBoardKey);
        if (claimed_by === undefined) delete record.claimed_by;
        else record.claimed_by = claimed_by;
        await page.evaluate(ticket => {
          const stream = window.__fixtureSSE.findLast(s => !s.closed && s.url === '/api/events');
          stream.emit('secondary_ticket_updated', { ticket });
        }, record);
      };
      const longOwner = 'macbook-pro-' + 'release-builder-'.repeat(12);
      await updateOwner(longOwner);
      await expect(chip).toHaveText(longOwner);
      if (phone) await expect(chip).toHaveAttribute('title', `Last reported run owner: ${longOwner} · Source folder: ${sourcePath}`);
      await expect(remote).toHaveAttribute('data-remote', '');
      assert.ok(await chip.locator('.truncate').evaluate(label => {
        const chip = label.parentElement.getBoundingClientRect();
        const card = label.closest('[data-remote]').getBoundingClientRect();
        return label.clientWidth > 0 && label.scrollWidth > label.clientWidth && chip.right <= card.right;
      }), 'Long owner labels must truncate inside the card');
      if (!phone) assert.ok(await fits(remote.locator('.machine-tag .truncate')), 'A long owner must leave room for a short source name');
      await noPageOverflow(page);
      for (const owner of [remoteBoardLocal.claimed_by, undefined]) {
        await updateOwner(owner);
        await expectUnmarked(remote);
        if (phone) {
          await expect(chip).toHaveText(sourceName);
          await expect(chip).toHaveAttribute('title', sourcePath);
        } else await expect(chip).toHaveCount(0);
        await updateOwner(remoteBoardSecondary.claimed_by);
        await expect(chip).toHaveText(remoteBoardSecondary.claimed_by);
        await expect(remote).toHaveAttribute('data-remote', '');
      }

      if (phone) {
        await expect(chip).toHaveAttribute('title', `Last reported run owner: ${remoteBoardSecondary.claimed_by} · Source folder: ${sourcePath}`);
        await remote.click();
        await page.waitForURL(`**/#/s/${source}/t/${remoteBoardSecondary.id}`);
        await detailPanel(page, 'Ticket');
        await expect(page.locator('.mobile-ticket-hero').getByText(sourcePath, { exact: true })).toBeVisible();
        if (layout === 'duo-split') {
          await expect(remote).toHaveAttribute('aria-current', 'true');
          await expectRemoteStyles();
        }
      } else {
        const recoloredButton = sameSource.getByRole('button', { name: `Filter by machine ${sourceName}`, exact: true });
        await recoloredButton.hover();
        await expect(recoloredButton).toHaveCSS('background-color', await tokenColor('--surface-800'));
        const sourceChip = remote.getByRole('button', { name: `Filter by machine ${sourceName}`, exact: true });
        await expect(sourceChip).toHaveAttribute('title', new RegExp(sourcePath));
        await sourceChip.click();
        assert.equal(new URL(page.url()).searchParams.get('filters'), `machine:=${sourceName}`);
        await expect(local).toHaveCount(0);
        await remote.locator(title).click();
        await page.waitForURL(url => url.hash === `#/s/${source}/t/${remoteBoardSecondary.id}`);
        await expect(remote).toHaveClass(/\bis-selected\b/);
        await expectRemoteStyles();
      }
    }, options);
  });
}

for (const width of [390, 1280]) for (const theme of themes) {
  test(`remote board capture / ${width}px / ${theme}`, { skip: !captureDirectory }, async t => {
    await withPage(t, width, theme, async page => {
      await expectTheme(page, theme);
      await expect(remoteBoardCard(page, remoteBoardLocal.id)).toBeVisible();
      await expect(remoteBoardCard(page, remoteBoardKey)).toBeVisible();
      await expect(remoteBoardCard(page, `${source}/kon-shared`)).toBeVisible();
      await mobileCapture(page, width, theme, 'remote-board-cards');
    }, remoteBoardOptions);
  });
}

async function closeCaptureSheet(page) {
  const dialog = page.getByRole('dialog').filter({ visible: true });
  await dialog.getByRole('button', { name: 'Close', exact: true }).click();
  await dialog.waitFor({ state: 'hidden' });
}

describe('mobile polish fixture evidence', () => {
  for (const width of [320, 390, 402, 767, 768, 1280]) for (const theme of themes) {
    test(`polish captures / ${width}px / ${theme}`, { skip: !captureDirectory, timeout: 90000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await mobileCapture(page, width, theme, 'board-open-scheduled-secondary');
        if (width < 768) {
          await selectPhoneStatus(page, ':all');
          await visible(page.locator('.mobile-board-layer .mobile-card-title').filter({ hasText: 'Queued ordinary ticket' }));
          await mobileCapture(page, width, theme, 'board-running-queued-paused-attention');
          await phoneRow(page, 'kon-queued').scrollIntoViewIfNeeded();
          await mobileCapture(page, width, theme, 'board-queued-paused');
          await phoneRows(page).filter({ hasText: 'Long identifiers must stay inside their card' }).scrollIntoViewIfNeeded();
          await mobileCapture(page, width, theme, 'board-long-secondary-id');
        }
        await openTicket(page, 'kon-live');
        const detail = page.locator('.mobile-detail');
        if (width < 768) {
          await detailPanel(page, 'Ticket');
          await mobileCapture(page, width, theme, 'detail-ticket');
          await phoneOutputView(page, 'Activity');
          await visible(detail.locator('#activity-scroll').getByText('Fixture activity revision 0', { exact: true }));
          await mobileCapture(page, width, theme, 'detail-activity');
          await phoneOutputView(page, 'Stage logs');
          await mobileCapture(page, width, theme, 'detail-logs');
          await phoneOutputView(page, 'Terminal');
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await page.setViewportSize({ width, height: 360 });
          await mobileCapture(page, width, theme, 'detail-terminal-short');
          await detail.getByRole('textbox', { name: 'Message the agent', exact: true }).fill('Fixture-only multiline message\nNo live daemon or agent.');
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await mobileCapture(page, width, theme, 'compose-short');
          await detail.locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true }).click();
          await page.setViewportSize({ width, height: 900 });
        } else await mobileCapture(page, width, theme, 'desktop-detail');
        await routeTo(page, '#/e/' + supervisorID);
        if (width < 768) await page.locator('.mobile-epic').getByRole('button', { name: 'Terminal', exact: true }).click();
        await mobileCapture(page, width, theme, 'supervisor');
        await backToBoard(page);
        if (width < 768) {
          await phoneDestination(page, 'Automations').click();
          await mobileCapture(page, width, theme, 'navigation');
          await phoneDestination(page, 'Tickets').click();
          await openTicket(page, 'kon-draft');
          await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).click();
          await mobileCapture(page, width, theme, 'actions');
          await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Schedule…', exact: true }).click();
          await page.getByRole('textbox', { name: 'Start date or duration', exact: true }).fill('2h');
          await mobileCapture(page, width, theme, 'schedule');
          await closeCaptureSheet(page);
          await backToBoard(page);
        }
        await page.getByRole('button', { name: 'New ticket', exact: true }).filter({ visible: true }).first().click();
        await model(page, 'createForm.title').fill('Fixture creation error remains readable');
        await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
        fixture.behavior.createFailure = 'Fixture error: repository permission denied; draft retained. Please retry.';
        await page.getByRole('button', { name: 'Save draft', exact: true }).filter({ visible: true }).click();
        await visible(page.locator('[x-text="createError"]').filter({ visible: true }));
        await mobileCapture(page, width, theme, 'create-error');
        if (width < 768) {
          await page.getByRole('button', { name: 'Cancel', exact: true }).click();
          await page.getByRole('button', { name: 'Assistant', exact: true }).filter({ visible: true }).click();
          const assistant = assistantPage(page);
          await mobileCapture(page, width, theme, 'assistant-inbox-empty');
          await assistant.getByRole('button', { name: 'History', exact: true }).click();
          await visible(assistant.getByText('No chats yet.', { exact: true }));
          await mobileCapture(page, width, theme, 'assistant-history-empty');
          await assistant.getByRole('button', { name: 'Chat', exact: true }).click();
          await page.getByLabel('Message the assistant', { exact: true }).fill('Unsent fixture draft');
          await mobileCapture(page, width, theme, 'assistant-chat');
          await phoneDestination(page, 'Tickets').click();
        }
        assert.equal(fixture.mutations.length, 0, 'Captures never submit successful mutations');
      }, { records: polishRecords(), sidebar: width >= 768 });
      await withPage(t, width, theme, async page => {
        await visible(page.locator(width < 768 ? '#board-empty-mobile' : '#board-empty-desktop'));
        await mobileCapture(page, width, theme, 'board-empty');
      }, { empty: true, sidebar: width >= 768 });
      await withPage(t, width, theme, async (page, fixture) => {
        fixture.behavior.unavailableFolder = true;
        await page.reload({ waitUntil: 'domcontentloaded' }); await ready(page);
        await visible(page.getByText(unavailablePath + ': Fixture folder unavailable', { exact: true }));
        await mobileCapture(page, width, theme, 'source-error');
      }, { records: polishRecords(), sidebar: width >= 768 });
    });
  }
});

async function polishTypography(surface) {
  const roles = await surface.locator('.mobile-label, .mobile-prose, .mobile-card-title, .mobile-control, .mobile-primary, .mobile-tab, .mobile-technical, .mobile-card-id, .side-label, .mobile-terminal-compose, .mobile-terminal-send, .mobile-terminal-direct').evaluateAll(elements =>
    elements.filter(el => el.getClientRects().length && getComputedStyle(el).visibility !== 'hidden').map(el => {
      const css = getComputedStyle(el);
      return { text: el.textContent.trim().slice(0, 80), technical: el.matches('.mobile-technical, .mobile-card-id'),
        family: css.fontFamily, transform: css.textTransform, tracking: css.letterSpacing,
        size: parseFloat(css.fontSize), prose: el.matches('.mobile-prose, .mobile-card-title') };
    }));
  assert.ok(roles.length, 'Presentation roles must be rendered, not an empty shell');
  for (const role of roles) {
    assert.match(role.family, role.technical ? /JetBrains Mono/ : /DM Sans/, JSON.stringify(role));
    if (!role.technical) {
      assert.equal(role.transform, 'none', JSON.stringify(role));
      assert.ok(role.tracking === 'normal' || parseFloat(role.tracking) === 0, JSON.stringify(role));
      assert.ok(role.size >= (role.prose ? 16 : 13), JSON.stringify(role));
    }
  }
}
async function polishControls(surface) {
  const controls = await surface.locator('button, a[href], input:not([type="checkbox"]):not([type="radio"]):not(.sr-only):not(.xterm-helper-textarea), select, textarea:not(.xterm-helper-textarea)').evaluateAll(elements =>
    elements.filter(el => el.getClientRects().length && getComputedStyle(el).visibility !== 'hidden').map(el => {
      const box = el.getBoundingClientRect();
      const pseudo = getComputedStyle(el, '::before');
      const extra = side => pseudo.content !== 'none' && pseudo.position === 'absolute' && pseudo.pointerEvents !== 'none'
        ? Math.max(0, -parseFloat(pseudo[side]) || 0) : 0;
      return { text: el.getAttribute('aria-label') || el.textContent.trim().slice(0, 60),
        width: box.width + extra('left') + extra('right'), height: box.height + extra('top') + extra('bottom'),
        native: el.matches('input, select, textarea'), size: parseFloat(getComputedStyle(el).fontSize) };
    }));
  assert.ok(controls.length, 'Controls must be present');
  for (const control of controls) {
    assert.ok(control.width >= 43.9 && control.height >= 43.9, `Touch target below 44px: ${JSON.stringify(control)}`);
    if (control.native) assert.ok(control.size >= 16, `Native input focus zoom risk: ${JSON.stringify(control)}`);
  }
}
async function immediateFocus(locator) {
  await locator.scrollIntoViewIfNeeded();
  await locator.page().keyboard.press('Tab');
  const focus = await locator.evaluate(el => {
    el.focus({ preventScroll: true });
    const css = getComputedStyle(el.closest('.mobile-assistant-pill') || el);
    return { visible: el.matches(':focus-visible'), active: document.activeElement === el,
      style: css.outlineStyle, width: parseFloat(css.outlineWidth), color: css.outlineColor };
  });
  assert.ok(focus.active && focus.visible && focus.style !== 'none' && focus.width >= 2 &&
    !/transparent|rgba\([^)]*, 0\)$/.test(focus.color), `Focus must appear synchronously: ${JSON.stringify(focus)}`);
}
async function polishMotion(page, reducedMotion) {
  const animations = await page.evaluate(() => document.getAnimations().filter(animation => {
    const el = animation.effect?.target;
    return el?.closest('.mobile-chrome, .mobile-board-layer, .mobile-sheet-panel, .mobile-sheet-scrim') && !el.closest('.xterm');
  }).map(animation => ({ name: animation.animationName || animation.transitionProperty,
    duration: animation.effect.getTiming().duration, iterations: animation.effect.getTiming().iterations,
    liveStatus: !!animation.effect?.target?.matches('.mobile-ios-run-dot, .mobile-ticket-pulse') })));
  for (const animation of animations) {
    if (animation.liveStatus && reducedMotion !== 'reduce') continue;
    assert.notEqual(animation.iterations, Infinity, `Continuous chrome animation: ${JSON.stringify(animation)}`);
    assert.ok(animation.duration <= (reducedMotion === 'reduce' ? 1 : 200), JSON.stringify(animation));
    assert.ok(!['width', 'height', 'top', 'left', 'all'].includes(animation.name), JSON.stringify(animation));
  }
}
async function polishCardGeometry(page) {
  const geometry = await page.locator('.mobile-board-layer .mobile-card').evaluateAll(cards => {
    const outside = [], overlaps = [];
    const boxes = cards.map(card => {
      const box = card.getBoundingClientRect();
      if (card.scrollWidth > card.clientWidth + 1 || card.scrollHeight > card.clientHeight + 1) outside.push({ card: card.textContent.slice(0, 80), scroll: true });
      for (const row of card.querySelectorAll('.mobile-card-row, .mobile-card-context')) {
        const children = [...row.children].filter(el => el.getClientRects().length).map(el => el.getBoundingClientRect());
        for (let i = 0; i < children.length; i++) for (let j = i + 1; j < children.length; j++) {
          const a = children[i], b = children[j];
          if (Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1) {
            overlaps.push({ row: row.className, children: [i, j] });
          }
        }
      }
      for (const el of card.querySelectorAll('*')) {
        if (!el.getClientRects().length || getComputedStyle(el).visibility === 'hidden') continue;
        const child = el.getBoundingClientRect();
        const title = el.parentElement.closest('.mobile-card-title');
        // Ellipsized titles can clip descendants whose layout rectangles extend past the title.
        const clip = title && getComputedStyle(title).overflowX === 'hidden' ? title.getBoundingClientRect() : null;
        const left = clip ? Math.max(child.left, clip.left) : child.left;
        const right = clip ? Math.min(child.right, clip.right) : child.right;
        if (left < box.left - 1 || right > box.right + 1 || child.top < box.top - 1 || child.bottom > box.bottom + 1) {
          outside.push({ card: card.querySelector('.mobile-card-id')?.textContent, tag: el.tagName, text: el.textContent.slice(0, 80) });
        }
      }
      return box;
    });
    for (let i = 1; i < boxes.length; i++) if (boxes[i - 1].bottom > boxes[i].top + 1) overlaps.push(i);
    return { count: cards.length, outside, overlaps };
  });
  assert.ok(geometry.count > 0, 'Fixture cards must render');
  assert.deepEqual(geometry.outside, [], 'Every card descendant stays inside the boundary');
  assert.deepEqual(geometry.overlaps, [], 'Card rows and adjacent cards do not overlap');
  await noPageOverflow(page);
}

const pipePalettes = {
  dark: ['221 89% 72%', '202 100% 75%', '35 66% 64%', '89 51% 61%', '349 89% 72%', '261 85% 79%', '240 10% 55%'],
  light: ['221 70% 45%', '202 80% 35%', '35 75% 38%', '89 60% 30%', '349 65% 45%', '261 60% 48%', '240 10% 35%'],
};
async function fixedColor(locator, property, value) {
  const colors = await locator.evaluate((el, { property, value }) => {
    const probe = document.createElement('span');
    probe.style.color = value; el.append(probe);
    const expected = getComputedStyle(probe).color;
    probe.remove();
    return { actual: getComputedStyle(el)[property], expected };
  }, { property, value });
  assert.equal(colors.actual, colors.expected, `${property}: ${value}`);
}

async function readableStageLabel(locator) {
  const ratio = await locator.evaluate(el => {
    const rgb = value => value.match(/[\d.]+/g).slice(0, 3).map(Number);
    const luminance = channels => channels.map(c => {
      const v = c / 255;
      return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
    }).reduce((sum, v, i) => sum + v * [0.2126, 0.7152, 0.0722][i], 0);
    let surface = el;
    while (getComputedStyle(surface).backgroundColor === 'rgba(0, 0, 0, 0)') surface = surface.parentElement;
    const foreground = luminance(rgb(getComputedStyle(el).color));
    const background = luminance(rgb(getComputedStyle(surface).backgroundColor));
    return (Math.max(foreground, background) + 0.05) / (Math.min(foreground, background) + 0.05);
  });
  assert.ok(ratio >= 4.5, `Stage label contrast ${ratio.toFixed(2)}:1 must reach 4.5:1`);
}

const workflowPane = page => page.locator('[data-workflow-graph]:visible');
const workflowTab = page => page.locator('[data-ticket-tabs]').getByRole('button', { name: /workflow$/i });
const workflowNode = (pane, id) => pane.getByRole('button', { name: new RegExp(`^${id}, `) });
const workflowInspector = pane => pane.getByRole('complementary', { name: 'Node inspector' });
const workflowEdge = (node, port, to) => ({ from: { node, port }, to });

for (const width of [390, 1280]) test(`running workflow action opens its log / ${width}px`, async t => {
  const id = 'kon-action-log', stage = 'publish';
  const record = ticket(id, 'Publish release notes', {
    status: 'in_progress', execution_active: true, stage, started_at: stamp, stages: [],
    graph_definition: { version: 2, entry: stage, nodes: [{ id: stage, type: 'action', mode: 'release/publish' }], edges: [] },
    graph_execution: { execution_id: 'workflow', revision: 1, visit_id: 'workflow.1', current_node: stage },
    history: [{ stage, invocation_id: 'previous', node_visit_id: 'workflow.0', completed_at: stamp }],
  });
  await withPage(t, width, 'dark', async (page, fixture) => {
    const reads = [];
    await page.route(`**/api/tickets/${id}/activity?*`, route => {
      const query = new URL(route.request().url()).searchParams;
      reads.push([query.get('stage'), query.get('run')]);
      return route.fulfill({ json: { stage, run: 1, source: 'log', live: true, content: 'Publishing release notes' } });
    });
    await openTicket(page, id);
    if (width < 768) {
      const detail = page.locator('.mobile-detail');
      await detail.getByRole('button', { name: 'Output', exact: true }).click();
      const segments = detail.getByRole('group', { name: 'Output view' });
      await expect(segments.getByRole('button', { name: 'Live', exact: true })).toBeDisabled();
      await expect(segments.getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
    } else {
      const tabs = page.locator('[data-ticket-tabs]');
      await expect(tabs.getByRole('button', { name: 'Session', exact: true })).toBeHidden();
      await expect(tabs.getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
    }
    await expect(page.getByText('Publishing release notes', { exact: true }).filter({ visible: true })).toBeVisible();
    assert.deepEqual(reads[0], [stage, '1']);
    assert.equal(fixture.sockets.filter(url => url.pathname === `/ws/terminal/${id}`).length, 0);
  }, { records: [record] });
});

for (const width of [390, 1280]) test(`workflow trace and human release / ${width}px`, { timeout: 45000 }, async t => {
  const id = 'kon-graph-release', mobile = width < 768;
  const parked = (node, revision) => ({
    execution_id: 'execution', revision, visit_id: 'visit-' + revision, visit: revision, current_node: node,
    wait: { id: 'wait-' + revision, kind: 'human', phase: 'pending', execution_id: 'execution', visit_id: 'visit-' + revision, node_id: node },
    transitions: [{ revision: 2, from: 'tests', port: 'pass', to: 'first' },
      ...(node === 'second' ? [{ revision, from: 'first', port: 'released', to: 'second' }] : [])],
  });
  const record = ticket(id, 'Ship the dashboard after local review', { status: 'paused', stage: 'first', stages: [],
    graph_execution: parked('first', 2),
    graph_definition: { version: 2, entry: 'tests', nodes: [
      { id: 'tests', type: 'check', command: 'npm test' }, { id: 'first', type: 'wait', mode: 'human' },
      { id: 'second', type: 'wait', mode: 'human' }, { id: 'rework', type: 'loop', max: 2 },
      { id: 'fix', type: 'agent', template: 'implement', agent: 'fixture-agent' },
      { id: 'inspect', type: 'end', status: 'paused' }, { id: 'shipped', type: 'end', status: 'done' },
    ], edges: [workflowEdge('tests', 'pass', 'first'), workflowEdge('tests', 'fail', 'rework'),
      workflowEdge('rework', 'repeat', 'fix'), workflowEdge('rework', 'exhausted', 'inspect'),
      workflowEdge('fix', 'complete', 'tests'), workflowEdge('fix', 'failed', 'inspect'),
      workflowEdge('first', 'released', 'second'), workflowEdge('second', 'released', 'shipped')] },
    history: [true, false, false].map((imported, i) => ({
      stage: 'tests', workflow_execution_id: 'execution', node_visit_id: 'tests-visit', visit_attempt: i + 1,
      started_at: new Date(Date.parse(stamp) - (i + 1) * 18000).toISOString(), completed_at: stamp, imported,
      run_outcome: i ? 'failed' : 'complete', exit_code: i, verdict: i === 0 ? 'approved' : undefined,
    })),
  });
  await withPage(t, width, 'dark', async (page, fixture) => {
    const posts = [];
    let unconfirmedReceipt;
    const path = `/api/tickets/${id}/workflow-release`;
    const server = fixture.records.get('primary/' + id);
    await page.route('**' + path, async route => {
      const body = route.request().postDataJSON();
      posts.push(body);
      assert.deepEqual(Object.keys(body).sort(), ['execution_id', 'reason', 'request_id', 'revision', 'wait_id']);
      const receipt = { id: 'receipt-' + posts.length, request_id: body.request_id, reason: body.reason };
      if (posts.length === 1) return route.fulfill({ status: 409, json: { error: 'Wait inspection is stale' } });
      if (posts.length === 2) return route.fulfill({ json: receipt });
      unconfirmedReceipt = receipt;
      return route.abort('failed');
    });
    fixture.expectedHTTPFailures.push(base + path);
    await page.route(`**/api/tickets/${id}/activity?*`, route => route.fulfill({ json: {
      stale: true, live: false, source: 'plaintext', content: 'Fallback activity preview',
    } }));
    await openTicket(page, id);
    const trace = page.locator('[data-workflow-trace]:visible');
    const band = page.getByRole('region', { name: 'Workflow release' });
    const pane = workflowPane(page);
    const human = trace.getByText('Waiting: human', { exact: true });
    let runs;
    if (mobile) {
      await phoneOutputView(page, 'Activity');
      await expect(human).toBeVisible();
      await expect(band).toBeHidden();
      const configuration = trace.getByText('Current configuration', { exact: true });
      await configuration.click();
      await expect(trace.getByText(/^Entry: tests.*tests\.pass -> first/s)).toBeVisible();
      await expect(trace.getByText(/Latest transition: r2: tests\.pass -> first/)).toBeVisible();
      await configuration.click();
      await trace.getByText('Full trace and runs').click();
      runs = trace;
      const rows = runs.getByRole('listitem');
      await expect(rows.nth(0)).toContainText(/complete.*exit 0.*verdict approved/s);
      await expect(rows.nth(1)).toContainText(/failed.*exit 1/s);
      await expect(rows.nth(2)).toContainText(/failed.*exit 2/s);
    } else {
      await expect(trace).toBeHidden();
      await expect(band).toHaveAttribute('data-state', 'ready');
      await expect(band.getByText(/Continues to second.*Doesn't approve the diff/)).toBeVisible();
      await expect(workflowTab(page)).toHaveAttribute('aria-pressed', 'false');
      await workflowTab(page).click();
      await expect(workflowTab(page)).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('.ticket-detail-rail')).toBeHidden();
      const current = workflowNode(pane, 'first'), tests = workflowNode(pane, 'tests');
      await expect(current).toHaveAttribute('aria-current', 'step');
      await expect(current).toHaveAttribute('aria-pressed', 'true');
      runs = workflowInspector(pane);
      await expect(runs.getByRole('heading', { name: 'first', exact: true })).toBeVisible();
      await tests.click();
      await expect(tests).toHaveAttribute('aria-pressed', 'true');
      await expect(current).toHaveAttribute('aria-pressed', 'false');
      await expect(runs.getByRole('heading', { name: 'tests', exact: true })).toBeVisible();
      const attempts = runs.locator('.workflow-attempt');
      await expect(attempts.nth(0)).toContainText(/attempt 1.*complete.*verdict approved/s);
      await expect(attempts.nth(1)).toContainText(/attempt 2.*failed.*exit 1/s);
      await expect(attempts.nth(2)).toContainText(/attempt 3.*failed.*exit 2/s);
      const screenshot = process.env.KONTORA_WORKFLOW_SCREENSHOT;
      if (screenshot) await page.screenshot({ path: screenshot, animations: 'disabled' });
    }
    await expect(runs.getByRole('button', { name: /^Open Activity:/ })).toHaveCount(2);
    const [activity] = await Promise.all([
      page.waitForRequest(req => req.url().includes(`/api/tickets/${id}/activity?`)),
      runs.getByRole('button', { name: /Open Activity: tests .* attempt 3/ }).click(),
    ]);
    const query = new URL(activity.url()).searchParams;
    assert.equal(query.get('stage'), 'tests');
    assert.equal(query.get('run'), '2');
    if (!mobile) await expect(workflowTab(page)).toHaveAttribute('aria-pressed', 'false');
    await expect(page.getByText('Fallback activity preview', { exact: true }).filter({ visible: true })).toBeVisible();
    const raw = page.getByRole('button', { name: /raw/i }).filter({ visible: true });
    await raw.click();
    await expect(page.getByText('Exact output is unavailable for the selected run.').filter({ visible: true })).toBeVisible();
    assert.deepEqual(fixture.artifactReads.find(r => r.raw), { id, stage: 'tests', run: 2, raw: true, stageOnly: false });
    await page.evaluate(() => {
      window.rawExports = [];
      URL.createObjectURL = blob => { window.rawExports.push(blob.text()); return 'blob:workflow-raw'; };
      window.open = () => ({ opener: null, closed: false, location: { replace() {} }, close() { this.closed = true; } });
    });
    fixture.rawOutputs.set(`${id}/tests/2`, 'Exact second local run\n');
    await raw.click();
    await expect.poll(() => page.evaluate(() => Promise.all(window.rawExports))).toEqual(['Exact second local run\n']);
    if (mobile) await trace.getByText('Full trace and runs').click();
    const surface = mobile ? trace : band;
    const reason = surface.getByRole('textbox', { name: 'Release reason' });
    const release = surface.getByRole('button', { name: 'Release wait', exact: true });
    const refresh = surface.getByRole('button', { name: /refresh wait/i });
    const submit = async text => { await reason.fill(text); await release.click(); };
    const accepted = (revision, receipt) => surface.getByText(mobile ? new RegExp(`Release accepted for wait-${revision}`) : `Receipt ${receipt} accepted. Check the execution for progress.`);
    await expect(release).toBeDisabled();
    await submit('First inspection');
    await expect(surface.getByText(/Release refused\. Refresh and inspect the current wait\. Wait inspection is stale/)).toBeVisible();
    if (!mobile) await expect(band).toHaveAttribute('data-state', 'conflict');
    await expect(release).toBeHidden();
    await refresh.click();
    await expect(reason).toHaveValue('');
    await submit('Continue first');
    await expect(accepted(2, 'receipt-2')).toBeVisible();
    await expect(release).toBeHidden();
    if (mobile) {
      await expect(human).toBeVisible();
      await expect(trace.getByText(/^Current node: first/)).toBeVisible();
    } else {
      await expect(band).toHaveAttribute('data-state', 'accepted');
      await expect(band.getByText('first', { exact: true })).toBeVisible();
      await workflowTab(page).click();
      await expect(workflowNode(pane, 'first')).toHaveAttribute('aria-current', 'step');
      await expect(workflowNode(pane, 'tests')).toHaveAttribute('aria-pressed', 'true');
    }

    server.stage = 'second';
    server.graph_execution = parked('second', 3);
    await page.evaluate(ticket => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events').forEach(s => s.emit('ticket_updated', ticket)), server);
    await expect(reason).toHaveValue('');
    if (!mobile) await expect(workflowNode(pane, 'second')).toHaveAttribute('aria-current', 'step');
    const lostRead = fixture.holdDetail('primary', id);
    await submit('Continue second');
    await lostRead.started;
    await expect.poll(() => posts.length).toBe(3);
    const uncertain = surface.getByText(mobile ? /Release acceptance is unknown/ : /The daemon did not confirm request/);
    await expect(uncertain).toContainText(posts[2].request_id);
    if (!mobile) await expect(band).toHaveAttribute('data-state', 'uncertain');
    await expect(release).toBeHidden();
    assert.deepEqual(posts.map(({ execution_id, wait_id, revision, reason }) => [execution_id, wait_id, revision, reason]), [
      ['execution', 'wait-2', 2, 'First inspection'], ['execution', 'wait-2', 2, 'Continue first'], ['execution', 'wait-3', 3, 'Continue second'],
    ]);
    assert.equal(new Set(posts.map(p => p.request_id)).size, 3);

    const refreshWait = async () => {
      const response = page.waitForResponse(res => res.url() === base + detailPath('primary', id) && res.request().method() === 'GET');
      await refresh.click();
      await (await response).finished();
    };
    await settleRead(page, lostRead);
    await refreshWait();
    await expect(uncertain).toBeVisible(); // A missing receipt does not authorize a second POST.
    await expect(release).toBeHidden();
    server.graph_execution.wait.receipt = unconfirmedReceipt;
    await refreshWait();
    await expect(accepted(3, 'receipt-3')).toBeVisible();
    await expect(refresh).toBeHidden();
    await backToBoard(page);
    await openTicket(page, id);
    await expect(accepted(3, 'receipt-3')).toBeVisible();
    if (mobile) await expect(human).toBeVisible();
    else await expect(band.getByText('second', { exact: true })).toBeVisible();
    await expect(release).toBeHidden();
    assert.equal(posts.length, 3);
    await noPageOverflow(page);
  }, { records: [record], distinctRaw: true, config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] } });
});

test('workflow release band toggles disarmed evidence and copies the inspected CLI command in light mode', async t => {
  const id = 'kon-disarmed-graph';
  const graph_definition = { version: 2, entry: 'wait', nodes: [
    { id: 'wait', type: 'wait', mode: 'human' }, { id: 'handoff', type: 'end', status: 'human_review' },
  ], edges: [workflowEdge('wait', 'released', 'handoff')] };
  const wait = { id: 'wait-one', node_id: 'wait', visit_id: 'exec.1', execution_id: 'exec', kind: 'human', phase: 'pending', disarmed: true };
  const record = ticket(id, 'Disarmed release wait', { status: 'paused', stage: 'wait', graph_definition,
    graph_execution: { execution_id: 'exec', revision: 4, visit_id: 'exec.1', current_node: 'wait', wait } });
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await openTicket(page, id);
    const pane = page.locator('[data-ticket-detail]');
    const band = pane.getByRole('region', { name: 'Workflow release' });
    await expect(band).toHaveAttribute('data-state', 'disarmed');
    await expect(band.getByRole('button', { name: 'Release wait', exact: true })).toHaveCount(0);
    await band.getByRole('button', { name: 'show evidence' }).click();
    await expect(workflowTab(page)).toHaveAttribute('aria-pressed', 'true');
    const evidence = workflowInspector(pane).locator('.workflow-wait-evidence');
    await expect(evidence).toHaveJSProperty('open', true);
    await expect(evidence.getByText('human · wait-one', { exact: true })).toBeVisible();
    await band.getByRole('button', { name: 'hide evidence' }).click();
    await expect(evidence).toHaveJSProperty('open', false);
    const updated = fixture.records.get(`primary/${id}`);
    updated.graph_execution = { ...updated.graph_execution, revision: 5, wait: { ...wait, disarmed: false } };
    await page.evaluate(ticket => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
      .forEach(s => s.emit('ticket_updated', ticket)), updated);
    await expect(band).toHaveAttribute('data-state', 'ready');
    await band.getByRole('button', { name: /copy CLI command/ }).click();
    await expect(band.getByRole('button', { name: /copied/ })).toBeVisible();
    assert.equal(await page.evaluate(() => window.__fixtureCopied),
      `kontora release ${id} --execution-id exec --wait-id wait-one --revision 5 --request-id <unique-id> --reason <reason>`);
    assert.deepEqual(fixture.mutations, []);
  }, { records: [record], config: { pipeline_infos: [{ name: record.pipeline, graph_definition }] } });
});

function pluginWaitRecord() {
  const graph_definition = { version: 2, entry: 'probe', nodes: [
    { id: 'probe', type: 'wait', mode: 'example/check', timeout: '1m' }, { id: 'end', type: 'end', status: 'done' },
  ], edges: [workflowEdge('probe', "pass, operator's review", 'end'), workflowEdge('probe', 'timeout', 'end')] };
  const wait = { id: 'wait-one', node_id: 'probe', visit_id: 'exec.1', execution_id: 'exec', kind: 'example/check',
    phase: 'pending', deadline: new Date(Date.parse(stamp) + 60_000).toISOString(), poll_count: 1, probe_summary: 'First probe' };
  return ticket('kon-plugin-wait', 'Waiting for plugin', { status: 'paused', stage: 'probe', claimed_by: 'mbp', graph_definition,
    plugin_release: { config_revision: 1, remaining_ms: 60_000 },
    graph_execution: { execution_id: 'exec', revision: 1, visit_id: 'exec.1', current_node: 'probe', wait } });
}

for (const width of [390, 1280]) test(`workflow plugin wait keeps evidence through polls and drops stale CLI guidance / ${width}px`, async t => {
  const mobile = width === 390;
  const record = pluginWaitRecord();
  const { graph_definition, graph_execution: { wait } } = record;
  await withPage(t, width, 'dark', async (page, fixture) => {
    await openTicket(page, record.id);
    if (!mobile) await workflowTab(page).click();
    const pane = mobile ? page.getByRole('region', { name: 'Workflow graph' }) : workflowInspector(workflowPane(page));
    const summary = pane.getByText(mobile ? 'Wait details and probe evidence' : 'Wait evidence', { exact: true });
    const recipe = pane.getByText(/^kontora release .*--port PORT/);
    const server = fixture.records.get(`primary/${record.id}`);
    const update = async (patch, ticketPatch = {}) => {
      Object.assign(server, ticketPatch);
      server.graph_execution = { ...server.graph_execution, revision: server.graph_execution.revision + 1, wait: { ...wait, ...patch } };
      await page.evaluate(ticket => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
        .forEach(s => s.emit('ticket_updated', ticket)), server);
    };

    await summary.click();
    await expect(pane.getByText(/First probe/)).toBeVisible();
    await update({ poll_count: 2, probe_summary: 'Second probe' });
    await expect(pane.getByText(/Second probe/)).toBeVisible();
    await summary.click();
    await update({ poll_count: 3, probe_summary: 'Third probe' });
    await expect(pane.getByText(/Third probe/)).toBeHidden();
    await summary.click();
    await expect(pane.getByText(/Third probe/)).toBeVisible();
    await expect(recipe).toContainText("--execution-id 'exec' --wait-id 'wait-one' --revision 3");
    await expect(pane.getByText("'pass, operator'\\''s review'", { exact: true })).toBeVisible();
    await expect(pane.getByText("'timeout'", { exact: true })).toBeVisible();
    await expect(pane.getByText(/retry the same command unchanged/)).toBeVisible();
    await expect(pane.getByText(/--url.*KONTORA_URL.*KONTORA_TOKEN.*--token/)).toBeVisible();
    await expect(pane.getByRole('button', { name: 'Release wait', exact: true })).toHaveCount(0);
    if (!mobile) {
      await workflowNode(workflowPane(page), 'end').click();
      await expect(recipe).toHaveCount(0);
      await workflowNode(workflowPane(page), 'probe').click();
      await expect(recipe).toBeVisible();
      await expect(pane.getByText(/Third probe/)).toBeVisible();
    }

    await update({ id: 'wait-two', probe_summary: 'Replacement probe' });
    await expect(recipe).toContainText("--wait-id 'wait-two' --revision 4");
    await expect(pane.getByText(/Replacement probe/)).toBeHidden();
    await update({ id: 'wait-two', disarmed: true });
    await expect(recipe).toHaveCount(0);
    await update({ id: 'wait-two' });
    await expect(recipe).toBeVisible();
    await update({ id: 'wait-two' }, { can_control: false });
    await expect(recipe).toHaveCount(0);
    if (!mobile) {
      const deadline = new Date(Date.parse(stamp) + 1_000);
      await update({ id: 'wait-two', deadline: deadline.toISOString() }, { can_control: true,
        plugin_release: { config_revision: 1, remaining_ms: 1_000 } });
      await expect(recipe).toBeVisible();
      await page.clock.setFixedTime(new Date(Date.parse(stamp) + 300_000));
      await expect(recipe).toBeVisible();
      await page.clock.runFor(1_000);
      await expect(recipe).toHaveCount(0);
    }
    assert.deepEqual(fixture.mutations, []);
  }, { records: [record], beforeNavigation: async page => {
    await page.clock.install();
    await page.clock.setFixedTime(new Date(stamp));
  }, config: { pipeline_infos: [{ name: record.pipeline, graph_definition }] } });
});

test('workflow plugin release waits for current config and detail after reload and reconnect', async t => {
  const record = pluginWaitRecord();
  const pipeline = { name: record.pipeline, graph_definition: record.graph_definition };
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, record.id);
    await workflowTab(page).click();
    const recipe = workflowInspector(workflowPane(page)).getByText(/^kontora release .*--port PORT/);
    const server = fixture.records.get(`primary/${record.id}`);
    const emit = type => page.evaluate(type => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed)?.emit(type), type);
    await expect(recipe).toContainText('--revision 1');

    const config = fixture.holdRead('/api/config');
    const detail = fixture.holdDetail('primary', record.id);
    fixture.config.revision++;
    fixture.config.pipeline_infos = [{ ...pipeline, graph_definition: { ...record.graph_definition, nodes: [
      { ...record.graph_definition.nodes[0], timeout: '2m' }, record.graph_definition.nodes[1],
    ] } }];
    delete server.plugin_release;
    await emit('config_reloaded');
    await expect(recipe).toHaveCount(0);
    await config.started;
    await settleRead(page, config);
    await detail.started;
    await expect(recipe).toHaveCount(0);
    await settleRead(page, detail);
    await page.waitForFunction(() => !Alpine.$data(document.body).ticketsRefreshing);
    await expect(recipe).toHaveCount(0);

    server.plugin_release = { config_revision: fixture.config.revision, remaining_ms: 60_000 };
    server.graph_execution.revision++;
    await page.evaluate(ticket => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).emit('ticket_updated', ticket), server);
    await expect(recipe).toContainText('--revision 2');
    await page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).onerror());
    await expect(recipe).toHaveCount(0);

    const reconnectConfig = fixture.holdRead('/api/config');
    const reconnectDetail = fixture.holdDetail('primary', record.id);
    server.graph_execution.revision++;
    await page.clock.runFor(3_000);
    await reconnectConfig.started;
    await expect(recipe).toHaveCount(0);
    await settleRead(page, reconnectConfig, { status: 503 });
    await reconnectDetail.started;
    await expect(recipe).toHaveCount(0);
    await settleRead(page, reconnectDetail, { status: 503 });
    await page.waitForFunction(() => !Alpine.$data(document.body).ticketsRefreshing);
    await expect(recipe).toHaveCount(0);
    await emit('open');
    await expect(recipe).toContainText('--revision 3');
    assert.deepEqual(fixture.mutations, []);
  }, { records: [record], beforeNavigation: async page => {
    await page.clock.install();
    await page.clock.setFixedTime(new Date(stamp));
  }, config: { pipeline_infos: [pipeline] } });
});

test('workflow graph reconnect refreshes exact detail and preserves selected Activity', { timeout: 30000 }, async t => {
  const record = ticket('kon-thin-graph', 'Parked graph with repeated checks', { status: 'paused', stage: 'wait', stages: [],
    graph_definition: { version: 2, entry: 'tests', nodes: [
      { id: 'tests', type: 'check', command: 'npm test' }, { id: 'wait', type: 'wait', mode: 'human' },
      { id: 'finished', type: 'end', status: 'done' },
    ], edges: [workflowEdge('tests', 'pass', 'wait'), workflowEdge('wait', 'released', 'finished')] },
    graph_execution: { execution_id: 'exec', revision: 3, current_node: 'wait', visit_id: 'exec.3', visit: 3,
      wait: { id: 'hold', node_id: 'wait', execution_id: 'exec', visit_id: 'exec.3', kind: 'human', phase: 'pending' },
      transitions: [{ revision: 3, from: 'tests', port: 'pass', to: 'wait' }] },
    history: [0, 1].map(i => ({ stage: 'tests', workflow_execution_id: 'exec', node_visit_id: `exec.${i + 1}`, completed_at: stamp, run_outcome: 'complete', exit_code: 0 })),
  });
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await page.route(`**/api/tickets/${record.id}/activity?*`, route => route.fulfill({ json: {
      live: false, stale: false, source: 'plaintext', content: 'Output for occurrence ' + new URL(route.request().url()).searchParams.get('run'),
    } }));
    await openTicket(page, record.id);
    const pane = workflowPane(page), inspector = workflowInspector(pane);
    const activity = page.locator('[data-ticket-tabs]').getByRole('button', { name: 'Activity', exact: true });
    const pending = inspector.getByText('Recorded execution details have not loaded yet');
    const pass = pane.locator('.workflow-edge').filter({ has: page.getByText('pass', { exact: true }) });
    const released = pane.locator('.workflow-edge').filter({ has: page.getByText('released', { exact: true }) });
    await workflowTab(page).click();
    await expect(pass).toHaveAttribute('data-state', 'taken');
    await expect(released).toHaveAttribute('data-state', 'next');
    const tests = workflowNode(pane, 'tests');
    const wait = workflowNode(pane, 'wait');
    await tests.click();
    const selectedRun = inspector.getByRole('button', { name: /Open Activity: tests · visit exec\.1/ });
    await selectedRun.click();
    const output = page.getByText('Output for occurrence 0', { exact: true }).filter({ visible: true });
    await expect(output).toBeVisible();

    const updated = fixture.records.get(`primary/${record.id}`);
    updated.graph_execution.revision++;
    const refresh = fixture.holdDetail('primary', record.id);
    const reads = fixture.boardQueries.length;
    await page.evaluate(() => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events').forEach(s => s.emit('open')));
    await expect.poll(() => refresh.claimed).toBe(true);
    await expect(output).toBeVisible();
    await workflowTab(page).click();
    await expect(pending).toBeHidden();
    await expect(tests).toHaveAttribute('aria-pressed', 'true');
    await expect(pass).toHaveAttribute('data-state', 'taken');
    await activity.click();
    await expect(output).toBeVisible();
    await settleRead(page, refresh);
    await expect(output).toBeVisible();
    assert.equal(fixture.boardQueries.length, reads, 'Refreshing an open detail does not read a board snapshot');
    await workflowTab(page).click();
    await expect(pending).toBeHidden();
    await expect(wait).toHaveAttribute('aria-current', 'step');
    await expect(pass).toHaveAttribute('data-state', 'taken');
    await expect(released).toHaveAttribute('data-state', 'next');
    await expect(selectedRun).toBeVisible();
  }, { records: [record], config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] } });
});

test('workflow graph updates configured nodes without rewriting the recorded path after a config-only reload', async t => {
  const graph = to => ({ version: 2, entry: 'tests', nodes: [
    { id: 'tests', type: 'check', command: 'npm test' }, { id: to, type: 'end', status: 'done' },
  ], edges: [workflowEdge('tests', 'pass', to)] });
  const record = ticket('kon-finished-graph', 'Finished graph', { status: 'done', stage: 'original', stages: [],
    graph_definition: graph('original'), graph_execution: { execution_id: 'exec', revision: 2, current_node: 'original',
      transitions: [{ revision: 2, from: 'tests', port: 'pass', to: 'original' }] },
  });
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, record.id);
    await workflowTab(page).click();
    const pane = workflowPane(page), inspector = workflowInspector(pane);
    const pass = pane.locator('.workflow-edge').filter({ has: page.getByText('pass', { exact: true }) });
    const historical = pane.getByText(/Latest transition: r2: tests\.pass -> original/);
    const mismatch = pane.getByText('Some recorded transitions are missing from the current configuration.', { exact: false });
    await expect(workflowNode(pane, 'original')).toHaveAttribute('aria-current', 'step');
    await expect(pass).toHaveAttribute('data-state', 'taken');
    await expect(mismatch).toBeHidden();
    await expect(historical).toBeHidden();
    await pane.getByText('Debug info', { exact: true }).click();
    await expect(historical).toBeVisible();
    await pane.getByText('Current configuration', { exact: true }).click();
    await expect(pane.getByText(/^Entry: tests.*tests\.pass -> original/s)).toBeVisible();
    fixture.config.pipeline_infos = [{ name: record.pipeline, graph_definition: graph('reconfigured') }];
    await emitAutomationEvent(page, 'config_reloaded');
    await expect(workflowTab(page)).toHaveAttribute('aria-pressed', 'true');
    await expect(workflowNode(pane, 'original')).toHaveCount(0);
    await expect(workflowNode(pane, 'reconfigured')).toHaveAttribute('data-state', 'idle');
    await expect(pass).toHaveAttribute('data-state', 'idle');
    await expect(mismatch).toBeVisible();
    await expect(pane.getByText(/^Entry: tests.*tests\.pass -> reconfigured/s)).toBeVisible();
    await expect(historical).toBeVisible();
    fixture.config.pipeline_infos = [];
    await emitAutomationEvent(page, 'config_reloaded');
    await expect(inspector.getByText('No graph is configured for this pipeline.')).toBeVisible();
    await expect(pane.getByRole('region', { name: 'Workflow nodes' })).toBeHidden();
    await expect(historical).toBeVisible();
  }, { records: [record], config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] } });
});

function restartFromRecord() {
  const graph_definition = { version: 2, entry: 'implement', nodes: [
    { id: 'implement', type: 'agent' }, { id: 'review', type: 'agent' }, { id: 'approved', type: 'condition' },
    { id: 'fix-review', type: 'agent' }, { id: 'stop', type: 'end', status: 'human_review' }, { id: 'accept', type: 'end', status: 'done' },
  ], edges: [workflowEdge('implement', 'complete', 'review'), workflowEdge('review', 'complete', 'approved'),
    workflowEdge('approved', 'true', 'accept'), workflowEdge('approved', 'false', 'stop'), workflowEdge('fix-review', 'complete', 'review')] };
  return ticket('kon-restart-from', 'Stopped after review', { status: 'human_review', stage: 'stop', stages: [], graph_definition,
    graph_execution: { execution_id: 'first', revision: 4, current_node: 'stop', at_end: true,
      transitions: [{ revision: 4, from: 'approved', port: 'false', to: 'stop' }] } });
}

for (const [width, mode] of [[1280, 'confirm'], [320, 'confirm'], [320, 'lost acknowledgement']]) {
  test(`workflow restart from here / ${width}px / ${mode}`, async t => {
    const record = restartFromRecord();
    await withPage(t, width, 'dark', async (page, fixture) => {
      const previews = [], posts = [];
      await page.route(`**/api/tickets/${record.id}/workflow-restart-preview?*`, route => {
        previews.push(new URL(route.request().url()).searchParams.get('node'));
        return route.fulfill({ json: { node: 'fix-review', node_type: 'agent', exits: [{ port: 'complete', to: 'review' }],
          first: 'fix-review', status: 'todo', execution_id: 'first', preview_token: 'token-' + previews.length } });
      });
      await page.route(`**/api/tickets/${record.id}/workflow-restart-from`, route => {
        posts.push(route.request().postDataJSON());
        const saved = fixture.records.get(`primary/${record.id}`);
        Object.assign(saved, { status: 'todo', stage: 'fix-review', graph_execution: { execution_id: 'second', revision: 1,
          current_node: 'fix-review', start_node: 'fix-review', visit: 1, previous_executions: [{ execution_id: 'first' }] } });
        return mode === 'lost acknowledgement' ? route.abort('failed') : route.fulfill({ json: saved });
      });
      if (mode === 'lost acknowledgement') fixture.expectedHTTPFailures.push(base + `/api/tickets/${record.id}/workflow-restart-from`);
      await openTicket(page, record.id);
      let scope;
      if (width >= 1024) {
        await workflowTab(page).click();
        const pane = workflowPane(page);
        await workflowNode(pane, 'fix-review').click();
        scope = workflowInspector(pane);
        await page.evaluate(id => { Alpine.$data(document.body).workflowRestartPreview = { key: id, node: 'fix-review', error: 'Preview again.' }; }, record.id);
        await expect(scope.getByRole('alert')).toHaveText('Preview again.');
        await scope.getByRole('button', { name: 'Restart from fix-review', exact: true }).click();
      } else {
        const disclosure = page.locator('details').filter({ has: page.locator('summary', { hasText: 'Workflow graph ·' }) }).filter({ visible: true });
        await disclosure.locator('summary', { hasText: 'Workflow graph ·' }).click();
        scope = disclosure.locator('[data-workflow-restart-picker]');
        await scope.getByRole('combobox', { name: 'Restart from node' }).selectOption('fix-review');
        await scope.getByRole('button', { name: 'Preview restart' }).click();
        scope = disclosure;
        const overflow = await disclosure.evaluate(el => [...el.querySelectorAll('[data-workflow-restart-picker], [data-workflow-restart-confirm]')]
          .filter(child => child.getBoundingClientRect().right > document.documentElement.clientWidth + 0.5).length);
        assert.equal(overflow, 0, 'the picker and confirmation fit the phone width');
      }
      const confirmation = scope.locator('[data-workflow-restart-confirm]');
      await expect(confirmation.getByText('Configured exits: complete → review')).toBeVisible();
      await expect(confirmation.getByText(/Earlier nodes are skipped/)).toBeVisible();
      await expect(confirmation.getByText(/worktree, branch, history and previous trace are kept/)).toBeVisible();
      await confirmation.getByRole('button', { name: 'Cancel' }).click();
      await expect(confirmation).toHaveCount(0);
      assert.deepEqual(posts, [], 'cancel sends no restart');
      if (width >= 1024) await scope.getByRole('button', { name: 'Restart from fix-review', exact: true }).click();
      else await scope.getByRole('button', { name: 'Preview restart' }).click();
      await confirmation.getByRole('button', { name: 'Restart from fix-review' }).click();
      await expect.poll(() => posts.length).toBe(1);
      assert.deepEqual(posts, [{ node: 'fix-review', preview_token: 'token-2' }]);
      await page.waitForFunction(id => Alpine.$data(document.body).selectedTicket?.id === id &&
        Alpine.$data(document.body).selectedTicket.graph_execution?.execution_id === 'second', record.id);
      await expect(confirmation).toHaveCount(0);
      assert.deepEqual(previews, ['fix-review', 'fix-review']);
      assert.equal(posts.length, 1, 'a lost response is not resent');
      if (width < 1024) assert.equal(await scope.evaluate(el => el.open), true, 'saving the restart keeps the disclosure open');
      else await workflowPane(page).getByText('Debug info', { exact: true }).click();
      await expect(page.getByText(/Execution second · started at fix-review · revision 1/).filter({ visible: true })).toBeVisible();
    }, { records: [record], height: width >= 1024 ? 900 : 640, hasTouch: width < 1024,
      config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] } });
  });
}

for (const width of [390, 1280]) test(`workflow graph archive is read-only / ${width}px`, async t => {
  const record = ticket('kon-archived', 'Archived graph', { status: 'done', archived_at: stamp,
    graph_definition: { version: 2, entry: 'tests', nodes: [
      { id: 'tests', type: 'check', command: 'npm test' }, { id: 'new', type: 'end', status: 'done' },
    ], edges: [workflowEdge('tests', 'pass', 'new')] },
    graph_execution: { execution_id: 'saved', revision: 3, visit: 1, current_node: 'finished',
      transitions: [{ revision: 3, from: 'tests', port: 'pass', to: 'finished' }],
      previous_executions: [{ execution_id: 'older', transitions: [{ revision: 2, from: 'tests', port: 'fail', to: 'inspect' }] }],
    },
    history: [{ stage: 'tests', workflow_execution_id: 'saved', node_visit_id: 'tests-visit', completed_at: stamp, run_outcome: 'complete', exit_code: 0 }],
  });
  await withPage(t, width, 'dark', async (page, fixture) => {
    await routeTo(page, '#/archive/t/kon-archived');
    const archive = page.locator('.archive-detail:visible');
    const tab = archive.getByRole('button', { name: 'Workflow', exact: true });
    const pane = workflowPane(page), inspector = workflowInspector(pane);
    await expect(tab).toHaveAttribute('aria-pressed', 'false');
    await tab.click();
    await expect(tab).toHaveAttribute('aria-pressed', 'true');
    const cursor = pane.getByText(/Latest transition: r3: tests\.pass -> finished/);
    await expect(cursor).toBeHidden();
    await pane.getByText('Debug info', { exact: true }).click();
    await expect(cursor).toBeVisible();
    await workflowNode(pane, 'new').click();
    await expect(inspector.getByText('Not reached in this execution.')).toBeVisible();
    await workflowNode(pane, 'tests').click();
    await expect(inspector.getByText('tests-visit', { exact: true })).toBeVisible();
    await pane.getByText('Current configuration', { exact: true }).click();
    await expect(pane.getByText(/tests\.pass -> new/)).toBeVisible();
    await pane.getByText('Previous executions', { exact: true }).click();
    await pane.getByText('Previous execution: older', { exact: true }).click();
    await expect(pane.getByText('r2: tests.fail -> inspect', { exact: true })).toBeVisible();
    await expect(archive.getByRole('region', { name: 'Workflow release' })).toHaveCount(0);
    await expect(pane.getByRole('button', { name: /release wait|restart at entry|open activity/i })).toHaveCount(0);
    await noPageOverflow(page);
    assert.deepEqual(fixture.mutations, []);
  }, { records: [record], config: { pipeline_infos: [{ name: record.pipeline, graph_definition: record.graph_definition }] } });
});

describe('graph execution evidence', () => {
  for (const width of [390, 1280]) for (const graph of [false, true]) {
    test(`stale output identifies ${graph ? 'graph visit' : 'legacy stage'} / ${width}px`, async t => {
      const record = ticket('kon-evidence', 'Recorded execution', { status: 'paused', stage: graph ? 'stop' : 'code', history: [
        { stage: 'code', run: 0, node_visit_id: graph ? 'exec.1' : undefined, visit_attempt: 1, completed_at: stamp },
      ] });
      if (graph) {
        record.graph_definition = { version: 2, entry: 'code', nodes: [{ id: 'code', type: 'agent', template: 'implement' }, { id: 'stop', type: 'end', status: 'paused' }], edges: [] };
        record.graph_execution = { execution_id: 'exec', revision: 2, current_node: 'stop', visit_id: 'exec.1', visit: 1 };
      }
      await withPage(t, width, 'dark', async page => {
        await page.route('**/api/tickets/kon-evidence/activity?*', route => route.fulfill({
          contentType: 'application/json', body: JSON.stringify({ stale: true, live: false, source: 'plaintext', content: 'Saved attempt output' }),
        }));
        await openTicket(page, record.id);
        if (width < 768) await phoneOutputView(page, 'Activity');
        else await page.getByRole('button', { name: /^activity$/i }).filter({ visible: true }).click();
        const warning = page.locator('[x-show="activity?.stale && !activity?.live"]:visible');
        await expect(warning).toContainText(graph ? 'Showing the latest attempt of this visit.' : /[Ss]howing the latest run of this stage/, { useInnerText: true });
        if (graph) {
          await expect(warning).toContainText('visit exec.1', { useInnerText: true });
          await expect(warning).not.toContainText('latest run of this stage', { useInnerText: true });
          await expect(page.locator('[x-text="seg.name"]:visible')).not.toContainText(['stop']);
        }
      }, { records: [record] });
    });
  }
});

test('Done merge updates keep focus on the same ticket', async t => {
  await withPage(t, 1920, 'dark', async (page, fixture) => {
    const done = page.locator('#col-done');
    const id = 'kon-unmerged-old';
    const card = done.locator(`[data-ticket-id="${id}"]`);
    const menu = card.getByRole('button', { name: 'More actions' });
    const update = async (id, patch) => {
      const record = fixture.records.get(`primary/${id}`);
      Object.assign(record, patch);
      await page.evaluate(record => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
        .forEach(s => s.emit('ticket_updated', record)), record);
      await expect(done.locator(`[data-ticket-id="${id}"] .merged-mark`)).toHaveText(`merged → ${record.merge_target}`);
    };

    await card.focus();
    await expect(card).toBeFocused();
    await card.evaluate(el => el.addEventListener('blur', () => { el.dataset.focusLost = 'true'; }, { once: true }));
    await update('kon-unmerged-new', { merge_state: 'merged' });
    await expect(done.locator(':scope > :first-child')).toHaveAttribute('data-ticket-id', id);
    await expect(card).toBeFocused();
    await expect(card).not.toHaveAttribute('data-focus-lost');

    await update(id, { merge_state: 'merged' });
    await expect(done.locator('.col-divider')).toHaveText('merged · 4');
    await expect(card).toBeFocused();

    await menu.focus();
    await update(id, { merge_target: 'main' });
    await expect(menu).toBeFocused();
  }, { records: mergeStateRecords(), onlyRecords: true });
});

for (const theme of themes) test(`Done merged text meets 4.5:1 contrast in ${theme}`, async t => {
  await withPage(t, 1920, theme, async page => {
    const card = page.locator('#col-done [data-ticket-id="kon-merged-new"]');
    await expect(card.locator('.merged-mark')).toBeVisible();
    await expect(card).toHaveCSS('opacity', '1');
    const ratios = await card.evaluate(card => {
      const rgba = text => [...text.matchAll(/[\d.]+/g)].map(m => Number(m[0]));
      const over = (top, bottom) => bottom.map((value, i) => top[i] * (top[3] ?? 1) + value * (1 - (top[3] ?? 1)));
      const lum = color => color.map(c => c / 255).map(c => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
        .reduce((n, c, i) => n + c * [0.2126, 0.7152, 0.0722][i], 0);
      const labels = card.querySelectorAll('.merged-mark, .card-title, .card-pipe, .card-row1 .truncate, .break-all, [data-finished], [data-ago]');
      return [...labels].map(label => {
        const stack = [];
        for (let node = label; node; node = node.parentElement) stack.unshift(rgba(getComputedStyle(node).backgroundColor));
        const bg = stack.reduce((under, top) => over(top, under), [255, 255, 255]);
        const fg = over(rgba(getComputedStyle(label).color), bg);
        const a = lum(bg), b = lum(fg);
        return { label: label.textContent, ratio: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) };
      });
    });
    assert.deepEqual(ratios.filter(({ ratio }) => !(ratio >= 4.5)), []);
  }, { records: mergeStateRecords(), onlyRecords: true });
});

test('Done merge state groups cards and restores their order after drag', async t => {
  await withPage(t, 1920, 'dark', async (page, fixture) => {
    const done = page.locator('#col-done');
    const divider = done.locator('.col-divider');
    const open = page.locator('#col-open');
    const openCard = open.locator('[data-ticket-id="kon-existing-open"]');
    const merged = done.locator('[data-ticket-id="kon-merged-new"]');
    const first = done.locator('[data-ticket-id="kon-unmerged-new"]');
    const order = ['kon-unmerged-new', 'kon-unmerged-old', 'kon-merge-plain', 'merged · 2', 'kon-merged-new', 'kon-merged-old'];
    const rows = () => done.locator(':scope > *').evaluateAll(nodes => nodes.map(n => n.dataset.ticketId || n.textContent));
    await expect(divider).toHaveText('merged · 2');
    await expect(page.locator('.col-head-note[data-kind="unmerged"]')).toHaveText('2 unmerged');
    assert.deepEqual(await rows(), order);

    const bounds = async locator => {
      await locator.scrollIntoViewIfNeeded();
      const box = await locator.boundingBox();
      assert.ok(box);
      return { x: box.x + box.width / 2, y: box.y + Math.min(box.height / 2, 45) };
    };
    const begin = async locator => {
      const at = await bounds(locator);
      await page.mouse.move(at.x, at.y);
      await page.mouse.down();
      await page.mouse.move(at.x + 12, at.y - 10, { steps: 5 });
    };
    const moveTo = async (target, dy = 0) => {
      const at = await bounds(target);
      await page.mouse.move(at.x, at.y + dy, { steps: 30 });
      await page.mouse.move(at.x + 1, at.y + dy);
    };
    const dragging = want => page.waitForFunction(value => Alpine.$data(document.body)._dragging === value, want);

    await begin(divider);
    await moveTo(openCard);
    assert.equal(await page.evaluate(() => Alpine.$data(document.body)._dragging), false);
    await page.mouse.up();
    assert.deepEqual(await rows(), order);

    await begin(merged);
    await dragging(true);
    await expect(done.locator('[data-ticket-id="kon-merged-new"].sortable-ghost')).toHaveCSS('opacity', '0.3');
    await moveTo(first, -30);
    await expect.poll(async () => {
      const current = await rows();
      return current.indexOf('merged · 2') - current.indexOf('kon-merged-new');
    }).toBeGreaterThan(0);
    await page.mouse.up();
    await dragging(false);
    assert.deepEqual(await rows(), order);
    assert.deepEqual(fixture.mutations, []);

    await begin(merged);
    await dragging(true);
    await moveTo(openCard);
    const moved = open.locator('[data-ticket-id="kon-merged-new"]');
    const at = await bounds(open);
    await expect.poll(async () => {
      await page.mouse.move(at.x, at.y + 180);
      await page.mouse.move(at.x + 2, at.y + 181);
      return moved.count();
    }).toBe(1);
    await page.mouse.up();
    await dragging(false);
    await expect(moved).toBeVisible();
    await expect(divider).toHaveText('merged · 1');
    await expect(open.locator('.merged-mark, .merge-chip')).toHaveCount(0);
    await expect.poll(() => fixture.mutations.map(({ path, body }) => [path, body])).toEqual([
      ['/api/tickets/kon-merged-new/move', { status: 'open' }],
    ]);
  }, { records: [...mergeStateRecords(), ticket('kon-existing-open', 'Existing Open card')], onlyRecords: true });
});

describe('custom execution activity', () => {
  for (const destination of ['done', 'open']) test(`conflicting physical drag is refused and repaired / destination=${destination}`, async t => {
    const active = ticket('kon-live', 'Overlapping drag execution', { status: 'awaiting_data', execution_active: true,
      stage: 'code', started_at: stamp, can_edit: true });
    await withPage(t, 2560, 'dark', async (page, fixture) => {
      const pending = [];
      fixture.expectedHTTPFailures.push(base + '/api/tickets/kon-live/move');
      await page.route('**/api/tickets/kon-live/move', route => { pending.push(route); });
      const drag = async (from, to, { allowed = true } = {}) => {
        const card = page.locator(`#col-${from} [data-ticket-id="kon-live"]`);
        if (!allowed) await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-live'))).toBe(true);
        await card.scrollIntoViewIfNeeded();
        const start = await card.boundingBox(), end = await page.locator(`#col-${to}`).boundingBox();
        assert.ok(start && end, 'Both drag endpoints must be rendered');
        await page.mouse.move(start.x + start.width / 2, start.y + Math.min(start.height / 2, 45));
        await page.mouse.down();
        await page.mouse.move(start.x + start.width / 2 + 12, start.y + 15, { steps: 5 });
        if (allowed) await page.waitForFunction(() => Alpine.$data(document.body)._dragging);
        await page.mouse.move(end.x + end.width / 2, end.y + 45, { steps: 30 });
        if (!allowed) assert.equal(await page.evaluate(() => Alpine.$data(document.body)._dragging), false);
        await page.mouse.up();
      };
      await drag('awaiting_data', 'parked');
      await expect.poll(() => pending.length).toBe(1);
      await drag('parked', destination, { allowed: false });
      await expect(page.locator('#col-parked [data-ticket-id="kon-live"]')).toBeVisible();
      assert.equal(pending.length, 1, 'A conflicting drag must not submit another mutation');
      assert.deepEqual(pending[0].request().postDataJSON(), { status: 'parked' });
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket), null, 'The board stays interactive without a detail overlay');
      await pending[0].fulfill({ status: 503, contentType: 'application/json', body: '{"error":"Move rejected"}' });
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).tickets.find(t => t.id === 'kon-live').status)).toBe('awaiting_data');
      await expect(page.locator('#col-awaiting_data [data-ticket-id="kon-live"]')).toHaveClass(/card-state-running/);
      await expect(page.locator('.running-pill:visible').first()).toContainText('2');
      assert.equal(fixture.records.get('primary/kon-live').execution_active, true);
      await openTicket(page, active.id);
      await visible(page.getByRole('button', { name: 'Pause', exact: true }));
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).editorCanEdit()), false);
      assert.deepEqual(fixture.mutations, [], 'Rejected moves do not change server state');
    }, { config: { custom_statuses: ['awaiting_data', 'parked'] }, records: [active] });
  });

  for (const surface of ['ticket', 'sidebar']) for (const [name, folder, fields, editable] of [
    ['custom active primary', 'primary', { status: 'awaiting_data', execution_active: true }, false],
    ['legacy active primary', 'primary', { status: 'in_progress' }, false],
    ['custom parked primary', 'primary', { status: 'awaiting_data', execution_active: false }, true],
    ['custom active secondary', source, { status: 'awaiting_data', execution_active: true }, true],
    ['legacy active secondary', source, { status: 'in_progress' }, true],
    ['terminal secondary', source, { status: 'done' }, true],
  ]) {
    // A running primary opens the desktop Session, where the rail is a Details
    // drawer. The ticket surface edits through the header's Run settings.
    const session = folder === 'primary' && (fields.execution_active || fields.status === 'in_progress');
    if (surface === 'sidebar' && !session) continue;
    test(`notification editor respects activity and source / ${surface} / ${name}`, async t => {
    const record = ticket(folder === 'primary' ? 'kon-live' : 'kon-draft', name,
      { source: folder, can_edit: true, notify: [], notify_channels: [], ...fields });
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTicket(page, record.id, folder);
      let metadata = page.locator('[data-ticket-details]');
      if (surface === 'ticket') {
        await detailPanel(page, 'Ticket');
        metadata = await openRunSettings(page);
      }
      const notify = metadata.locator('[x-text="notifyRailLabel()"]:visible');
      const modes = metadata.getByRole('radiogroup', { name: 'notify me', exact: true }).filter({ visible: true });
      if (surface === 'sidebar') {
        await page.locator('[data-ticket-tabs]').getByRole('button', { name: 'Details', exact: true }).click();
        await visible(page.getByRole('region', { name: 'Session details', exact: true }));
        const changeStage = metadata.getByRole('button', { name: 'Change stage', exact: true });
        if (folder === 'primary' && editable) await expect(changeStage).toBeEnabled();
        else await expect(changeStage).toBeDisabled();
      }
      if (editable) {
        await notify.click();
        await visible(modes);
        await modes.getByRole('radio', { name: 'when it is finished', exact: true }).click();
        await expect.poll(() => fixture.mutations.length).toBe(1);
        assert.equal(fixture.mutations[0].path, folder === 'primary' ? '/api/tickets/kon-live' : '/api/sources/secondary/tickets/kon-draft');
        assert.deepEqual(fixture.mutations[0].body.notify, ['human_review', 'done']);
      } else {
        await expect(notify).toBeDisabled();
        await expect(modes).toHaveCount(0);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).notifyEditing), false);
        assert.deepEqual(fixture.mutations, []);
      }
    }, { config: { custom_statuses: ['awaiting_data'], channels: ['tg'], default_channels: ['tg'] }, records: [record] });
    });
  }

  for (const width of [390, 1280]) test(`custom running_status Settings display and unrelated save / ${width}px`, async t => {
    const yaml = `auto_pick_up: false\nagents:\n  fixture-agent:\n    binary: pi\nstatuses: [ awaiting_data ]\nstages:\n  code:\n    prompt: Wait for data.\npipelines:\n  research:\n    - stage: code\n      agent: fixture-agent\n      running_status: awaiting_data # keep this comment\n      on_success: awaiting_data\n      on_failure: pause\n`;
    await withPage(t, width, 'dark', async (page, fixture) => {
      await routeTo(page, '#/settings');
      await settingsSection(page, 'pipelines');
      await visible(page.getByText('running_status: awaiting_data', { exact: true }));
      await settingsSection(page, 'general');
      await page.getByRole('switch', { name: 'Automatic pickup', exact: true }).click();
      await settingsButton(page, 'Save & reload').click();
      await expect.poll(() => fixture.configWrites.length).toBe(1);
      assert.equal(fixture.configWrites[0], yaml.replace('auto_pick_up: false', 'auto_pick_up: true'));
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).settingsDirty())).toBe(false);
    }, { rawConfig: yaml });
  });
  for (const width of [390, 1280]) test(`custom-active and parked share a column with distinct controls / ${width}px`, async t => {
    const active = ticket('kon-live', 'Custom waiting execution', { status: 'awaiting_data', execution_active: true,
      stage: 'code', stages: ['plan', 'code'], started_at: stamp, branch: liveBranch,
      history: [{ stage: 'plan', run: 0, started_at: stamp, completed_at: stamp }], can_edit: true });
    const parked = ticket('kon-parked', 'Parked waiting ticket', { status: 'awaiting_data', execution_active: false });
    await withPage(t, width, 'dark', async (page, fixture) => {
      const phone = width < 768;
      const running = phone ? phoneList(page).locator('.mobile-ios-home-status > span:nth-child(2)') : page.locator('.running-pill:visible').first();
      if (phone) await selectPhoneStatus(page, 'awaiting_data');
      const card = id => phone ? phoneRow(page, id) : page.locator(`#col-awaiting_data [data-ticket-id="${id}"]`);
      await visible(card(active.id)); await visible(card(parked.id));
      if (phone) {
        await expect(running).toHaveText('2 running');
        await expect(card(active.id).locator('.mobile-card-state:visible')).toHaveText('Awaiting data');
        await expect(card(active.id).locator('.mobile-ios-stage-name')).toHaveText('code');
        await expect(card(parked.id).locator('.mobile-card-state:visible')).toHaveText('Awaiting data');
      } else {
        await expect(running).toContainText('2');
        const elapsed = await page.evaluate(record => Alpine.$data(document.body).formatDuration(record), active);
        await visible(card(active.id).getByText(elapsed, { exact: true }));
      }
      const progress = width < 768 ? '.mobile-ios-segments' : '.card-stage-track';
      await visible(card(active.id).locator(progress));
      await expect(card(parked.id).locator(progress)).toHaveCount(0);
      if (width >= 768) {
        await expect(card(active.id)).toHaveClass(/card-state-running/);
        await expect(card(parked.id)).not.toHaveClass(/card-state-running/);
        assert.equal(await page.locator('#col-in_progress [data-ticket-id="kon-live"]').count(), 0);
      }
      await openTicket(page, active.id);
      await visible(page.getByRole('button', { name: /^pause$/i }).filter({ visible: true }));
      if (width < 768) {
        const overview = mobileDetail(page).getByRole('region', { name: 'Running ticket overview', exact: true });
        await expect(overview.getByText(/^awaiting data$/i)).toBeVisible();
        await phoneOutputView(page, 'Terminal');
      } else await visible(page.locator('.status-chip[data-status="awaiting_data"]').filter({ visible: true }).first());
      await expect.poll(() => fixture.sockets.filter(url => url.pathname === '/ws/terminal/kon-live').length).toBeGreaterThan(0);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).editorCanEdit()), false);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).canSetStage()), false);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalWanted()), true);
      // Removing policy must not erase an existing execution or authorize a drop.
      fixture.config.custom_statuses = [];
      await emitAutomationEvent(page, 'config_reloaded');
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).columns.find(c => c.key === 'awaiting_data')?.dropStatus ?? null)).toBe(null);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalWanted()), true);
      fixture.config.custom_statuses = ['awaiting_data'];
      await emitAutomationEvent(page, 'config_reloaded');
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).columns.find(c => c.key === 'awaiting_data')?.dropStatus)).toBe('awaiting_data');
      const record = fixture.records.get('primary/kon-live');
      record.execution_active = false;
      record.history.push({ stage: 'code', run: 0, started_at: stamp, completed_at: stamp, exit_code: 0 });
      await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record)), record);
      await expect(page.getByRole('button', { name: /^pause$/i }).filter({ visible: true })).toHaveCount(0);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).outputTab())).toBe('activity');
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).terminalOpen)).toBe(false);
      if (!phone) await expect(running).toContainText('1');
      await expect.poll(() => page.evaluate(() => window.__fixtureSockets.filter(socket => new URL(socket.url).pathname === '/ws/terminal/kon-live').every(socket => socket.readyState === WebSocket.CLOSED))).toBe(true);
      await visible(page.locator('#activity-scroll').filter({ visible: true }).getByText('Fixture activity revision 0', { exact: true }));
      await backToBoard(page);
      if (phone) {
        await expect(running).toBeVisible();
        await expect(running).toHaveText('1 running');
        await selectPhoneStatus(page, 'awaiting_data');
      }
      await visible(card(active.id)); await visible(card(parked.id));
      await expect(card(active.id).locator(progress)).toHaveCount(0);
      const sockets = fixture.sockets.length;
      await openTicket(page, parked.id);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).editorCanEdit()), true);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).canSetStage()), true);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalWanted()), false);
      assert.equal(fixture.sockets.length, sockets, 'opening a parked ticket must not attach');
      assert.deepEqual(fixture.mutations, [], 'custom-column visibility never launches work');
      await noPageOverflow(page);
    }, { config: { custom_statuses: ['awaiting_data'] }, records: [active, parked] });
  });
});

for (const width of [390, 1280]) test(`graph board-card progress / ${width}px`, async t => {
  const finish = 'final-review-and-prepare-the-release-for-the-next-environment';
  const nodes = [
    { id: finish, type: 'agent', template: 'code' }, { id: 'done', type: 'end', status: 'done' },
    { id: 'verify', type: 'check' }, { id: 'stop', type: 'end', status: 'paused' },
    { id: 'write', type: 'agent', template: 'code' },
  ];
  const edges = [
    ['verify', 'pass', finish], ['write', 'failed', 'stop'], [finish, 'complete', 'done'],
    ['write', 'complete', 'verify'], ['verify', 'fail', 'stop'], [finish, 'failed', 'stop'],
  ].map(([node, port, to]) => ({ from: { node, port }, to }));
  const graph = { version: 2, entry: 'write', nodes, edges };
  const running = { status: 'in_progress', execution_active: true, started_at: stamp };
  const flat = ticket('kon-flat', 'Flat graph', {
    ...running, pipeline: 'flat', stage: 'verify', stages: undefined, graph_definition: graph,
    graph_execution: { execution_id: 'flat-run', revision: 2, current_node: 'verify', visit: 2, visit_id: 'flat-run.2' },
    workflow_card_progress: { index: 1, total: 3, done: [true, false, false] },
  });
  const branching = ticket('kon-branching', 'Branching graph', {
    ...running, pipeline: 'branching', stage: finish, stages: undefined,
    graph_definition: { ...graph, edges: edges.map((edge, i) => i === 1 ? { ...edge, to: finish } : edge) },
    graph_execution: { execution_id: 'branching-run', revision: 2, current_node: finish, visit: 2 },
    workflow_card_progress: { index: 2, total: 3, done: [true, false, false] },
  });
  const unprojected = ticket('kon-unprojected', 'Graph without progress', {
    ...running, pipeline: 'flat', stage: 'verify', stages: undefined, graph_definition: graph,
    graph_execution: { execution_id: 'unprojected-run', revision: 2, current_node: 'verify', visit: 2 },
  });
  const legacy = ticket('kon-legacy', 'Legacy pipeline', { ...running, stage: 'code' });
  await withPage(t, width, 'dark', async (page, fixture) => {
    const phone = width < 768;
    if (phone) await selectPhoneStatus(page, 'in_progress');
    const card = id => phone ? phoneRow(page, id) : page.locator(`#col-in_progress [data-ticket-id="${id}"]`);
    const stage = row => row.locator(phone ? '.mobile-ios-stage-name' : '.card-stage .truncate');
    const track = row => row.locator(phone ? '.mobile-ios-segments' : '.card-stage-track');
    const segmentStates = row => track(row).locator(':scope > span').evaluateAll(nodes => nodes.map(node =>
      node.dataset.state || (node.classList.contains('is-complete') ? 'done' : node.classList.contains('is-current') ? 'current' : 'next')));
    const assertProgress = async (row, label, expected) => {
      await expect(row.getByRole('img', { name: label, exact: true })).toBeVisible();
      await expect.poll(() => segmentStates(row)).toEqual(expected);
      if (phone) {
        await expect.poll(() => track(row).locator(':scope > span').evaluateAll(nodes =>
          nodes.map(node => node.getBoundingClientRect().width > 0))).toEqual(expected.map(() => true));
      }
    };
    const flatCard = card(flat.id);
    await assertProgress(flatCard, 'Stage 2 of 3: verify', ['done', 'current', 'next']);
    if (!phone) await expect(flatCard.getByText('2/3', { exact: true })).toBeVisible();
    await assertProgress(card(branching.id), `Stage 3 of 3: ${finish}`, ['done', 'next', 'current']);
    await expect(stage(card(unprojected.id))).toHaveText('verify');
    await expect(track(card(unprojected.id))).toBeHidden();
    await assertProgress(card(legacy.id), 'Stage 2 of 2: code', ['done', 'current']);

    const record = fixture.records.get(`primary/${flat.id}`);
    const publish = () => page.evaluate(update => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
      .forEach(s => s.emit('ticket_updated', update)), record);
    if (!phone) await flatCard.focus();
    record.stage = finish;
    record.graph_execution = { ...record.graph_execution, revision: 3, current_node: finish, visit: 3, visit_id: 'flat-run.3' };
    record.workflow_card_progress = { index: 2, total: 3, done: [true, true, false] };
    await publish();
    await assertProgress(flatCard, `Stage 3 of 3: ${finish}`, ['done', 'done', 'current']);
    const menuButton = flatCard.getByRole('button', { name: 'More actions' });
    if (!phone) {
      await expect(flatCard.getByText('3/3', { exact: true })).toBeVisible();
      await expect(flatCard).toBeFocused();
      await menuButton.focus();
    }

    const held = fixture.holdSnapshot();
    await page.evaluate(() => { void Alpine.$data(document.body).refreshScopedBoard(); });
    await held.started;
    fixture.behavior.boardFailure = 'Fixture board refresh failed';
    delete record.workflow_card_progress;
    await publish();
    await expect(track(flatCard)).toBeHidden();
    await settleRead(page, held);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).ticketsLoadError)).toBe('Failed to load board');
    await expect(track(flatCard)).toBeHidden();
    await expect(stage(flatCard)).toHaveText(finish);
    if (!phone) {
      await expect(flatCard.getByText('3/3', { exact: true })).toHaveCount(0);
      await expect(menuButton).toBeFocused();
    }
  }, { records: [flat, branching, unprojected, legacy] });
});

describe('mobile desktop parity', () => {
  for (const width of [320, 390]) for (const theme of themes) {
    test(`parity review title geometry and run evidence / ${width}px / ${theme}`, async t => {
      const done = ticket('kon-evidence', 'Fix login', { status: 'done', stage: 'code', stages: ['plan', 'code', 'test'], history: [] });
      const standalone = ticket('kon-synthetic', 'Standalone', { status: 'done', pipeline: '', stage: '', stages: [], history: [] });
      const cost = { id: standalone.id, cost_usd: '0.10', tracked_runs: 1, priced_runs: 1,
        stages: [{ name: 'default', cost_usd: '0.10', tracked_runs: 1, priced_runs: 1 }], runs: [] };
      await withPage(t, width, theme, async (page, fixture) => {
        await openTicket(page, done.id);
        const detail = page.locator('.mobile-detail');
        await detail.getByRole('button', { name: 'Ticket', exact: true }).click();
        for (const path of ['/fixtures/repository-with-a-long-name', '/fixtures/customer-relationship-management-service']) {
          const record = fixture.records.get('primary/' + done.id);
          record.path = path;
          await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record)), record);
          const title = detail.locator('.mobile-ticket-title');
          await expect(title).toHaveText('Fix login');
          await page.evaluate(() => document.fonts.ready);
          const geometry = await title.evaluate(el => {
            const range = document.createRange();
            range.selectNodeContents(el);
            const glyphs = range.getBoundingClientRect(), box = el.getBoundingClientRect();
            return { left: glyphs.left, right: glyphs.right, boxLeft: box.left, boxRight: box.right };
          });
          assert.ok(geometry.left >= geometry.boxLeft && geometry.right <= geometry.boxRight,
            `The real title must remain fully visible with inferred prefix ${path}: ${JSON.stringify(geometry)}`);
        }
        const strip = detail.getByRole('list', { name: 'Workflow stage progress' });
        for (const stage of ['code', 'test']) {
          await expect(strip.getByRole('listitem', { name: stage + ': Ticket marked done; no recorded run', exact: true })).toBeVisible();
        }
        if (captureDirectory) await mobileCapture(page, width, theme, 'parity-review-title');
        await phoneOutputView(page, 'Stage logs');
        const stages = detail.getByLabel('Stages and cost estimates');
        for (const stage of ['code', 'test']) {
          assert.match(await stages.getByRole('button', { name: new RegExp('^' + stage + ':') }).getAttribute('aria-label'), /Ticket marked done; no recorded run/);
        }
        await backToBoard(page);
        await openTicket(page, standalone.id);
        await phoneOutputView(page, 'Stage logs');
        const synthetic = detail.getByLabel('Stages and cost estimates').getByRole('button', { name: /^default:/ });
        await expect(synthetic.locator('.mobile-stage-meta')).toHaveText('1 tracked run · duration unavailable');
        assert.match(await synthetic.getAttribute('aria-label'), /1 tracked run · duration unavailable/);
        assert.match(await synthetic.getAttribute('aria-label'), /1 of 1 runs priced/);
        assert.doesNotMatch(await synthetic.getAttribute('aria-label'), /0s|0 runs/);
        if (captureDirectory) await mobileCapture(page, width, theme, 'parity-review-synthetic');
        assert.deepEqual(fixture.mutations, []);
      }, { records: [done, standalone], costs: { [standalone.id]: cost } });
    });
  }
  for (const width of [320, 390]) for (const theme of themes) {
    test(`parity progress identity preferences and history / ${width}px / ${theme}`, async t => {
      const live = ticket('kon-live', '[a] Independently colored title', { status: 'in_progress', stage: 'code',
        stages: ['plan', 'code', 'test'], pipeline: 'b', parent: { id: 'c' }, attempt: 2,
        started_at: stamp, branch: liveBranch, agent: liveAgent, can_edit: false,
        history: [{ stage: 'plan', run: 0, started_at: stamp, completed_at: stamp, exit_code: 0 },
          { stage: 'retired', run: 1, started_at: stamp, completed_at: stamp, exit_code: 1 }] });
      const cost = { id: live.id, cost_usd: '0.42', tracked_runs: 3, priced_runs: 2,
        stages: [{ name: 'cost-only', cost_usd: '0.42', tracked_runs: 1, priced_runs: 1 }], runs: [] };
      await withPage(t, width, theme, async (page, fixture) => {
        const card = () => phoneRow(page, 'kon-live');
        const progress = card().getByRole('img', { name: /^Stage / });
        await expect(progress).toHaveAttribute('aria-label', 'Stage 2 of 3: code');
        await expect(progress.locator('span.is-complete')).toHaveCount(1);
        await expect(progress.locator('span.is-current')).toHaveCount(1);
        await expect(progress.locator('span')).toHaveCount(3);
        await expect(card().locator('.title-tag')).toHaveCount(0);
        const projectHue = await card().evaluate(el => {
          const app = Alpine.$data(document.body);
          return app.pipelineColorByName(app.ticketProjectName(app.tickets.find(ticket => ticket.id === el.dataset.mobileTicketKey)));
        });
        await expect(card().locator('xpath=ancestor::li[1]')).toHaveAttribute('data-pipe-color', projectHue);
        await expect(card().locator('.mobile-ios-meta')).not.toContainText(liveAgent);
        const supervisor = phoneRow(page, supervisorID);
        await expect(supervisor.locator('.mobile-ios-segments:visible')).toHaveCount(0);
        await polishCardGeometry(page);
        if (captureDirectory) await mobileCapture(page, width, theme, 'parity-independent-colors-progress');
        await routeTo(page, '#/settings');
        await settingsSection(page, 'display');
        for (const name of ['Workflow badges', 'Agent details']) await page.getByRole('switch', { name, exact: true }).click();
        await backToBoard(page);
        await page.reload({ waitUntil: 'domcontentloaded' }); await ready(page);
        for (const resizedWidth of [width, 768, 767, width]) {
          await page.setViewportSize({ width: resizedWidth, height: 900 });
          if (resizedWidth < 768) {
            await visible(card());
            assert.equal(await card().locator('.pipe-tag:visible').count(), 0);
            const metadata = card().locator('.mobile-ios-meta');
            await expect(metadata).toContainText('Fixture repository');
            await expect(metadata).not.toContainText(liveAgent);
            await expect(card().locator('.mobile-ios-dot')).toBeVisible();
            await visible(progress);
            await visible(supervisor.getByText('Supervisor', { exact: true }));
          } else {
            const desktop = page.locator('[data-ticket-id="kon-live"]');
            await visible(desktop);
            await expect(desktop.locator('.card-pipe')).toHaveCount(0);
            await expect(desktop.getByText(liveAgent, { exact: true })).toHaveCount(0);
            const track = desktop.getByRole('img', { name: 'Stage 2 of 3: code', exact: true });
            await visible(track);
            assert.deepEqual(await track.locator('.card-seg').evaluateAll(segments => segments.map(seg => seg.dataset.state)),
              ['done', 'current', 'next']);
            await visible(desktop.getByText('retry 2', { exact: true }));
            await expect(desktop.getByRole('button', { name: 'Open epic: Parent epic, 0 of 1 done' })).toBeVisible();
          }
        }
        await openTicket(page, 'kon-live');
        await detailPanel(page, 'Ticket');
        const detail = page.locator('.mobile-detail');
        const statusWord = detail.locator('.mobile-ticket-status');
        const overview = detail.getByRole('region', { name: 'Running ticket overview', exact: true });
        const title = overview.getByRole('heading', { level: 1 });
        await expect(title).toBeVisible();
        await expect(title).toHaveText('Independently colored title');
        await expect(overview.locator('.mobile-ticket-status-line')).toContainText(liveAgent);
        await expect(detail.locator('.mobile-ticket-facts')).toContainText(liveBranch);
        const strip = overview.locator('.mobile-ios-running-stages');
        await visible(strip);
        await phoneOutputView(page, 'Terminal');
        await expect(detail).toHaveClass(/mobile-terminal-reading/);
        for (const height of [360, 900]) {
          await page.setViewportSize({ width, height });
          await expect(overview).toBeHidden();
          await expect(strip).toBeHidden();
          await expect(statusWord).toBeVisible();
        }
        await detail.getByRole('button', { name: 'Ticket', exact: true }).click();
        await visible(strip);
        await expect(strip.getByRole('button')).toHaveCount(0);
        await expect(strip.getByRole('listitem'), 'Configured, historical and cost-only stages remain').toHaveCount(5);
        await expect(strip.locator('[data-stage-state="queued"] small')).toHaveText('');
        await phoneOutputView(page, 'Stage logs');
        assert.equal(await strip.count(), 0);
        const stages = detail.getByLabel('Stages and cost estimates');
        const code = stages.getByRole('button', { name: /^code:/ });
        const retired = stages.getByRole('button', { name: /^retired:/ });
        await readableStageLabel(stages.getByRole('button', { name: /^test:/ }));
        const color = theme === 'dark' ? '35 66% 64%' : '35 75% 38%';
        await fixedColor(code, 'color', `hsl(${color})`);
        await fixedColor(retired, 'color', `hsl(${pipePalettes[theme][3]})`);
        assert.match(await retired.getAttribute('aria-label'), /Recorded or earlier stage/);
        assert.doesNotMatch(await retired.getAttribute('aria-label'), /success|succeeded/i);
        await fixedColor(stages.getByRole('button', { name: /^cost-only:/ }), 'color', `hsl(${pipePalettes[theme][3]})`);
        await retired.click();
        await expect(retired).toHaveAttribute('aria-current', 'step');
        assert.equal(await code.getAttribute('aria-current'), null);
        await fixedColor(code, 'color', `hsl(${color})`);
        assert.equal(await retired.evaluate(el => getComputedStyle(el).outlineStyle), 'solid');
        await visible(detail.getByText('kon-live retired fixture log revision 0', { exact: true }));
        if (captureDirectory) await mobileCapture(page, width, theme, 'parity-history-current-log');
        const record = fixture.records.get('primary/kon-live');
        for (const [status, hue] of [['paused', theme === 'dark' ? '23 92% 70%' : '23 80% 40%'],
          ['human_review', theme === 'dark' ? '261 85% 79%' : '261 60% 48%']]) {
          record.status = status;
          await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record)), record);
          await expect(statusWord).toHaveAttribute('data-status', status);
          await fixedColor(code, 'color', `hsl(${hue})`);
          await fixedColor(statusWord, 'color', `hsl(${hue})`);
        }
        record.status = 'in_progress'; record.stage = 'test';
        await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record)), record);
        await backToBoard(page);
        await expect(progress).toHaveAttribute('aria-label', 'Stage 3 of 3: test');
        await expect(progress.locator('span.is-complete')).toHaveCount(2);
        await expect(progress.locator('span.is-current')).toHaveCount(1);
        await page.setViewportSize({ width: 1280, height: 900 });
        const track = page.locator('[data-ticket-id="kon-live"]').getByRole('img', { name: 'Stage 3 of 3: test', exact: true });
        await visible(track);
        assert.deepEqual(await track.locator('.card-seg').evaluateAll(segments => segments.map(seg => seg.dataset.state)),
          ['done', 'done', 'current']);
        assert.deepEqual(fixture.mutations, []);
      }, { records: [live, ticket('c', 'Parent epic', { kind: 'epic', epic_mode: 'passive' })], costs: { 'kon-live': cost } });
    });
  }
  for (const width of [320, 390, 767, 768, 1280]) {
    test(`parity badge palettes and live theme / ${width}px`, async t => {
      const names = ['f', 'a', 'b', 'c', 'd', 'e', ''];
      const records = names.map((pipeline, i) => ticket('palette-' + i, '[a] Independent title', { pipeline, path: '', parent: { id: 'e' } }));
      records.push(ticket('e', 'Palette epic', { kind: 'epic', epic_mode: 'passive' }));
      await withPage(t, width, 'dark', async page => {
        if (width < 768) await selectPhoneStatus(page, ':all');
        for (const theme of themes) {
          for (let i = 0; i < names.length; i++) {
            const id = 'palette-' + i;
            const card = width < 768 ? phoneRow(page, id) : page.locator(`[data-ticket-id="${id}"]`);
            if (width < 768) {
              await expect(card.locator('.mobile-ios-dot')).toBeHidden();
              await expect(card.locator('.mobile-card-title')).toHaveText('Independent title');
            } else {
              const pipeline = card.locator('.card-pipe');
              if (names[i]) {
                await expect(pipeline).toHaveText(names[i]);
                await fixedColor(pipeline, 'color', `hsl(${pipePalettes[theme][i]})`);
              } else await expect(pipeline).toHaveCount(0);
              const project = card.locator('.card-row1 > span:first-child');
              await expect(project).toHaveText('a');
              await fixedColor(project.locator('[data-pipe-color]'), 'backgroundColor', `hsl(${pipePalettes[theme][1]})`);
              await expect(card.locator('.card-title')).toHaveText('Independent title');
              const epic = card.getByRole('button', { name: 'Open epic: Palette epic, 0 of 7 done' });
              await fixedColor(epic.getByText('Palette epic', { exact: true }), 'color', 'rgb(var(--tx-3))');
              await fixedColor(epic.getByText('0/7', { exact: true }), 'color', 'rgb(var(--tx-4))');
            }
          }
          if (theme === 'dark' && width >= 768) {
            await cycleTheme(page).click();
            await expectTheme(page, 'light');
          }
        }
        if (width < 768) {
          const running = phoneRow(page, 'kon-live');
          await fixedColor(running.locator('.mobile-ios-segments .is-complete').first(), 'backgroundColor', 'hsl(35 66% 64% / .5)');
          await expect(phoneRow(page, 'kon-paused').locator('.mobile-card-state:visible')).toHaveText('Paused');
        }
      }, { records: [...records, ...polishRecords()], themePreference: 'system' });
    });
  }
});

test('desktop epic breadcrumb opens the parent and links its cards to the rail on hover', async t => {
  const parent = { id: 'release-epic' };
  const records = [
    ticket(parent.id, 'Release readiness', { kind: 'epic', child_order: ['release-open', 'release-queued'] }),
    ticket('release-open', 'Write rollout steps', { parent }),
    ticket('release-queued', 'Check supported versions', { parent, status: 'todo' }),
    ticket('standalone', 'Unrelated ticket'),
  ];
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await page.emulateMedia({ reducedMotion: 'reduce' });
    const rail = page.locator('.sidebar-epic').filter({ hasText: 'Release readiness' });
    const card = page.locator('[data-ticket-id="release-open"]');
    const sibling = page.locator('[data-ticket-id="release-queued"]');
    const standalone = page.locator('[data-ticket-id="standalone"]');
    const breadcrumb = card.getByRole('button', { name: 'Open epic: Release readiness, 0 of 2 done' });
    await expect(breadcrumb.getByText('0/2', { exact: true })).toBeVisible();
    await expect(rail.getByText('0/2', { exact: true })).toBeVisible();
    await expect(rail.getByText('release-queued is running', { exact: true })).toBeVisible();
    const segments = rail.locator('[aria-hidden="true"] > span');
    await expect(segments).toHaveCount(2);
    await expect(segments.first()).toHaveCSS('width', '6px');
    await expect(segments.first()).toHaveCSS('height', '6px');
    await fixedColor(segments.first(), 'backgroundColor', 'rgba(var(--surface-600), .5)');
    await fixedColor(segments.last(), 'backgroundColor', 'hsl(var(--st-progress))');

    await rail.hover();
    await expect(standalone).toHaveCSS('opacity', '0.35');
    await expect(sibling).toHaveCSS('opacity', '1');
    await fixedColor(sibling, 'borderTopColor', 'rgb(var(--edge-hover))');
    await card.locator('.card-title').hover();
    await expect(standalone).toHaveCSS('opacity', '1');
    await expect(rail).not.toHaveClass(/is-epic-match/);
    await fixedColor(sibling, 'borderTopColor', 'rgb(var(--edge-card))');
    await breadcrumb.hover();
    await expect(rail).toHaveClass(/is-epic-match/);
    await expect(standalone).toHaveCSS('opacity', '1');
    await fixedColor(sibling, 'borderTopColor', 'rgb(var(--edge-hover))');
    await page.mouse.move(1, 1);
    await expect(rail).not.toHaveClass(/is-epic-match/);
    await fixedColor(sibling, 'borderTopColor', 'rgb(var(--edge-card))');

    await breadcrumb.press('Enter');
    await expect(page).toHaveURL(/#\/e\/release-epic$/);
    await backToBoard(page);
    await breadcrumb.click();
    await expect(page).toHaveURL(/#\/e\/release-epic$/);
    await backToBoard(page);
    await card.locator('.card-title').click();
    await expect(page).toHaveURL(/#\/t\/release-open$/);
    assert.deepEqual(fixture.mutations, []);
  }, { onlyRecords: true, records, sidebar: true });
});

test('phone machine metadata keeps Cancelled visible and reveals the source folder on touch', async t => {
  const name = 'studio-' + 'long-machine-name-'.repeat(6);
  const path = '/fixtures/' + 'long-source-directory-'.repeat(8);
  await withPage(t, 320, 'dark', async page => {
    await selectPhoneStatus(page, ':all');
    const row = phoneRow(page, `${source}/${longID}`);
    await expect(row).toHaveAccessibleName(new RegExp(`From ${path}`));
    await expect(row.locator('.mobile-ios-machine')).toHaveText(name);
    const status = row.getByText('Cancelled', { exact: true });
    await expect(status).toBeVisible();
    const fits = await status.evaluate(el => el.scrollWidth <= el.clientWidth + 1 &&
      el.getBoundingClientRect().right <= el.parentElement.getBoundingClientRect().right + 1);
    assert.ok(fits, 'The entire status fits inside the metadata row');

    await row.tap();
    const hero = page.locator('.mobile-ticket-hero');
    await expect(hero.locator('.machine-tag')).toHaveText(name);
    await expect(hero.getByText(`Source folder: ${path}`, { exact: true })).toBeVisible();
    await noPageOverflow(page);
  }, { hasTouch: true, onlyRecords: true, ticketSources: [{ id: source, path, name, available: true }],
    records: [ticket(longID, 'Cancelled remote fixture', { source, status: 'cancelled', can_control: false })] });
});

test('palette machine namesakes show complete source paths before selection', async t => {
  const id = 'kon-palette-shared';
  const paths = ['one', 'two'].map(suffix => '/fixtures/' + 'long-source-directory-'.repeat(8) + suffix);
  await withPage(t, 768, 'dark', async page => {
    await page.getByRole('button', { name: 'Open command palette', exact: true }).click();
    await page.getByRole('combobox', { name: 'Command palette input' }).fill(id);
    const rows = page.getByRole('listbox', { name: 'Palette results' }).getByRole('option');
    await expect(rows).toHaveCount(2);
    for (const path of paths) {
      const row = rows.filter({ hasText: path });
      await expect(row).toContainText(sourceName);
      await expect(row).toHaveAccessibleName(new RegExp(path));
      const location = row.getByText(path, { exact: true });
      await expect(location).toBeVisible();
      assert.ok(await location.evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.scrollHeight <= el.clientHeight + 1),
        'The full source path wraps instead of clipping its distinguishing suffix');
    }
    await rows.filter({ hasText: paths[1] }).click();
    await expect(page).toHaveURL(new RegExp(`#/s/${secondSource}/t/${id}$`));
  }, { onlyRecords: true, secondSecondary: true,
    ticketSources: [source, secondSource].map((id, i) => ({ id, path: paths[i], name: sourceName, available: true })),
    records: [source, secondSource].map(source => ticket(id, 'Indistinguishable ticket', { source, can_control: false })) });
});

describe('mobile polish presentation', { concurrency: 2 }, () => {
  for (const width of [320, 390]) for (const theme of themes) for (const reducedMotion of ['no-preference', 'reduce']) {
    test(`polish board semantics and geometry / ${width}px / ${theme} / ${reducedMotion}`, { timeout: 45000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        const board = page.locator('.mobile-board-layer');
        const card = id => phoneRow(page, id);
        const listItem = key => board.getByRole('listitem').filter({ has: page.locator(phoneCardKey(key)) });
        const schedule = listItem('kon-scheduled').getByRole('button').and(page.locator('[aria-haspopup="dialog"]'));
        await expect(schedule).toHaveText(/Sep/i);
        await schedule.click();
        await expect(page.getByRole('dialog', { name: 'Ticket actions', exact: true })).toBeVisible();
        await closeCaptureSheet(page);
        await polishCardGeometry(page);
        await selectPhoneStatus(page, ':all');
        for (const [id, label] of [['kon-queued', 'Queued'], ['kon-paused', 'Paused']]) {
          await expect(card(id).locator('.mobile-card-state:visible')).toHaveText(label);
        }
        const attention = listItem('kon-attention');
        const question = attention.locator('.mobile-ios-row-question');
        await expect(question).toHaveText('Agent needs input');
        await fixedColor(question, 'borderInlineStartColor', 'rgba(var(--err), .65)');
        await expect(attention.getByRole('button', { name: 'Reply', exact: true })).toBeEnabled();
        await expect(attention.locator('.waiting-dot, .pulse-dot')).toHaveCount(0);
        const supervisor = card(supervisorID);
        await visible(supervisor.getByText('Supervisor', { exact: true }));
        await expect(supervisor.getByText(/^(Queued|Paused)$/)).toBeHidden();
        await expect(supervisor.locator('.mobile-ios-segments:visible')).toHaveCount(0);
        const key = `${source}/${longID}`;
        const secondary = card(key);
        await secondary.scrollIntoViewIfNeeded();
        const machine = secondary.locator('.mobile-ios-machine');
        await expect(machine).toBeVisible();
        await expect(machine).toHaveText(sourceName);
        await expect(machine).toHaveAttribute('title', sourcePath);
        await expect(secondary.locator('.mobile-card-id')).toHaveText(longID);
        await expect(secondary.locator('.mobile-card-id')).toHaveAttribute('title', longID);
        await expect(listItem(key)).toHaveAttribute('data-pipe-color', /.+/);
        await polishCardGeometry(page);
        await polishTypography(board);
        await polishControls(board);
        await immediateFocus(secondary);
        await polishMotion(page, reducedMotion);
        for (const enabled of [false, true]) {
          await routeTo(page, '#/settings');
          await settingsSection(page, 'display');
          for (const name of ['Workflow badges', 'Agent details']) {
            const toggle = page.getByRole('switch', { name, exact: true });
            assert.equal(await toggle.getAttribute('aria-checked'), String(!enabled));
            await toggle.click();
            assert.equal(await toggle.getAttribute('aria-checked'), String(enabled));
          }
          await backToBoard(page);
          await page.setViewportSize({ width: 1280, height: 900 });
          const desktop = page.locator('[data-ticket-id="kon-live"]');
          await expect(desktop).toBeVisible();
          await expect(desktop.locator('.card-pipe:visible')).toHaveCount(enabled ? 1 : 0);
          await expect(desktop.getByText(liveAgent, { exact: true })).toHaveCount(enabled ? 1 : 0);
          await page.setViewportSize({ width, height: 900 });
          await selectPhoneStatus(page, ':all');
          const running = card('kon-live');
          const metadata = running.locator('.mobile-ios-meta');
          await expect(metadata).toContainText('Fixture repository');
          await expect(metadata).not.toContainText(liveAgent);
          await expect(running.locator('.mobile-ios-dot')).toBeVisible();
          await expect(card('kon-queued').locator('.mobile-card-state:visible')).toHaveText('Queued');
          await expect(card('kon-paused').locator('.mobile-card-state:visible')).toHaveText('Paused');
          await polishCardGeometry(page);
        }
        assert.deepEqual(fixture.mutations, [], 'Display preferences remain browser-local');
      }, { records: polishRecords(), reducedMotion });
    });
    test(`polish detail tabs and sheets / ${width}px / ${theme} / ${reducedMotion}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await openTicket(page, 'kon-live');
        const detail = page.locator('.mobile-detail');
        const tabs = detail.locator('.mobile-detail-tabs');
        await detailPanel(page, 'Ticket');
        const status = detail.getByRole('region', { name: 'Running ticket overview', exact: true })
          .locator('.mobile-ticket-status-line').getByRole('button', { name: 'In progress. Set status', exact: true });
        await visible(status);
        assert.deepEqual(await status.evaluate(el => {
          const css = getComputedStyle(el, '::before');
          return { content: css.content, animation: css.animationName };
        }), { content: 'none', animation: 'none' }, 'Running metadata has no decorative status pulse');
        await polishMotion(page, reducedMotion);
        await expect(tabs.getByRole('button')).toHaveText(['Ticket', 'Output', 'Notes', /^Changes(?:\s*\d+)?$/]);
        for (const label of ['Ticket', 'Output', 'Notes', 'Changes']) {
          const tab = tabs.getByRole('button', { name: label, exact: true });
          await tab.scrollIntoViewIfNeeded(); await tab.click();
          await inViewport(tab);
          assert.equal(await tab.getAttribute('aria-pressed'), 'true');
          assert.equal(await tabs.locator('[aria-pressed="true"]').count(), 1);
          await immediateFocus(tab);
          if (label === 'Notes') await visible(detail.getByRole('textbox', { name: 'Add a note', exact: true }));
          await polishTypography(detail);
          await polishControls(detail);
        }
        await phoneOutputView(page, 'Terminal');
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        // With WebGL, xterm paints glyphs on canvas; the wrapper's inherited CSS font is
        // not the terminal renderer's font.
        assert.match(await page.evaluate(() => termState.term.options.fontFamily), /JetBrains Mono/);
        const resizeGeometry = await page.evaluate(() => {
          const term = termState.term;
          const { cols, rows } = term;
          const screen = document.querySelector('.mobile-detail .xterm-screen');
          screen.getBoundingClientRect();
          try {
            term.resize(cols + 3, rows + 2);
            return [screen, ...screen.querySelectorAll('canvas')].map(el => {
              const css = getComputedStyle(el);
              return { tag: el.tagName, expected: [parseFloat(el.style.width), parseFloat(el.style.height)],
                actual: [parseFloat(css.width), parseFloat(css.height)] };
            });
          } finally {
            term.resize(cols, rows);
          }
        });
        assert.ok(resizeGeometry.length, 'A terminal renderer must be present');
        for (const geometry of resizeGeometry) {
          assert.deepEqual(geometry.actual, geometry.expected, `Terminal resize must be immediate: ${JSON.stringify(geometry)}`);
        }
        await page.setViewportSize({ width, height: 360 });
        await terminalGridFits(page, fixture, 8);
        const compose = detail.locator('.mobile-terminal-dock');
        await immediateFocus(compose.getByRole('textbox', { name: 'Message the agent', exact: true }));
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        await polishTypography(compose); await polishControls(compose);
        await polishMotion(page, reducedMotion);
        await detail.locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true }).click();
        await page.setViewportSize({ width, height: 900 });
        await backToBoard(page);
        await page.getByRole('button', { name: 'Assistant', exact: true }).filter({ visible: true }).click();
        const assistant = assistantPage(page);
        await polishControls(assistant.locator('.mobile-assistant-header'));
        await assistant.getByRole('button', { name: 'Chat', exact: true }).click();
        await immediateFocus(assistant.getByLabel('Message the assistant', { exact: true }));
        await polishMotion(page, reducedMotion);
        await phoneDestination(page, 'Tickets').click();
        await page.getByRole('button', { name: 'New ticket', exact: true }).click();
        const newTicket = newView(page);
        const newHeader = newTicket.locator('.new-page-head');
        const returnToBoard = newTicket.getByRole('button', { name: 'Cancel', exact: true });
        await visible(newTicket);
        await expect(newHeader.getByRole('heading', { name: 'New ticket', exact: true })).toBeVisible();
        await expect(newTicket.getByRole('heading', { name: 'New ticket', exact: true })).toHaveCount(1);
        await expect(returnToBoard).toHaveCount(1);
        await expect(newTicket.locator('button[type="submit"]')).toHaveCount(1);
        await polishControls(newHeader);
        await polishControls(newTicket);
        await immediateFocus(returnToBoard);
        await polishMotion(page, reducedMotion);
        const submit = newTicket.getByRole('button', { name: 'Save draft', exact: true });
        assert.equal(await submit.isDisabled(), true);
        assert.ok(await submit.evaluate(el => parseFloat(getComputedStyle(el).opacity) < 1 || getComputedStyle(el).cursor === 'not-allowed'), 'Disabled state differs beyond color');
        await immediateFocus(model(page, 'createForm.title'));
        await model(page, 'createForm.title').fill('Recoverable creation error');
        await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
        fixture.behavior.createFailure = 'Fixture error: draft retained. Please retry.';
        await submit.click();
        const error = newTicket.getByRole('alert');
        await visible(error);
        assert.equal(await error.textContent(), fixture.behavior.createFailure);
        assert.ok(await error.evaluate(el => parseFloat(getComputedStyle(el).fontSize) >= 14), 'Full-page validation remains readable');
        await polishControls(newTicket);
        await returnToBoard.click();
        await openTicket(page, 'kon-draft');
        await detail.getByRole('button', { name: 'Ticket menu', exact: true }).click();
        const actions = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
        await polishTypography(actions); await polishControls(actions);
        await actions.getByRole('button', { name: 'Schedule…', exact: true }).click();
        const schedule = page.getByRole('dialog', { name: 'Start later', exact: true });
        assert.equal(await schedule.getByRole('heading', { name: 'Start later', exact: true }).count(), 1);
        assert.equal(await schedule.getByText('Start later', { exact: true }).count(), 1);
        await polishTypography(schedule); await polishControls(schedule);
        await immediateFocus(schedule.getByRole('textbox', { name: 'Start date or duration', exact: true }));
        await closeCaptureSheet(page);
        await routeTo(page, '#/e/' + supervisorID);
        const epic = page.locator('.mobile-epic');
        for (const label of ['Terminal', 'Activity']) {
          const tab = epic.getByRole('button', { name: label, exact: true });
          await tab.scrollIntoViewIfNeeded(); await tab.click();
          await inViewport(tab);
          assert.equal(await tab.getAttribute('aria-pressed'), 'true');
        }
        await polishTypography(epic); await polishControls(epic);
        await noPageOverflow(page);
        assert.deepEqual(fixture.mutations, [], 'Presentation checks never invoke operational actions');
      }, { records: polishRecords(), reducedMotion });
    });
  }
});

async function automationToken(locator, property, token) {
  const colors = await locator.evaluate((el, { property, token }) => {
    const probe = document.createElement('span'); probe.style.color = token.startsWith('--') ? `rgb(var(${token}))` : token; el.parentElement.append(probe);
    const expected = getComputedStyle(probe).color, actual = getComputedStyle(el)[property]; probe.remove(); return { actual, expected };
  }, { property, token });
  assert.equal(colors.actual, colors.expected, `${property} must use ${token}`);
}
function near(actual, expected, label) { assert.ok(Math.abs(actual - expected) <= 1, `${label}: ${actual}, expected ${expected}`); }

describe('desktop automation handoff', { concurrency: 2 }, () => {
  // With the 220px sidebar, 1320/1321 straddle the rail's 1100px container boundary.
  for (const width of [1280, 1320, 1321, 1600]) for (const theme of themes) {
    test(`visible sidebar, list/detail/editor geometry and tokens / ${width}px / ${theme}`, { timeout: 45000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/automations');
        // Reserve a classic scrollbar gutter at the boundary, including on overlay-scrollbar hosts.
        if (width === 1320) await page.addStyleTag({ content: '.automations-detail { scrollbar-gutter: stable; }' });
        const sidebar = page.locator('#main-content > aside:visible'), view = page.locator('.automations-view');
        await inViewport(sidebar); near((await sidebar.boundingBox()).width, 220, 'sidebar');
        await expect(sidebar.getByRole('button', { name: /^Automations\b/ })).toHaveAttribute('aria-current', 'page');
        // Cell padding and collapsed borders add 3px to the 36px action targets.
        await expect(view.locator('.automations-table thead')).toBeVisible();
        const row = view.locator('.automations-table tbody tr').first(); near((await row.boundingBox()).height, 39, 'list row');
        for (const name of ['Run Repository review', 'Edit Repository review', 'Open Repository review']) {
          const action = row.getByRole('button', { name, exact: true });
          const box = await action.boundingBox();
          assert.ok(box.width >= 36 && box.height >= 36, `${name} keeps a reachable action target`);
          await inViewport(action);
          await action.click({ trial: true });
        }
        near((await view.locator('.automations-table thead tr').boundingBox()).height, 28, 'table header');
        const toggle = row.getByRole('switch'); near((await toggle.boundingBox()).width, 1.75 * 17, 'row switch'); near((await toggle.boundingBox()).height, 17, 'row switch');
        await automationToken(view, 'backgroundColor', '--surface-frame');
        assert.match(await row.locator('td').nth(1).evaluate(el => getComputedStyle(el).fontFamily), /JetBrains Mono/);
        await noPageOverflow(page); await automationScreenshot(page, `${width}-${theme}-list`);
        await toggle.click(); await page.waitForFunction(() => Alpine.$data(document.body).automations[0].enabled);
        assert.equal(new URL(page.url()).hash, '#/automations');
        await row.getByRole('button', { name: /Fixture repository.*Repository review/ }).click(); await automationDetailReady(page, 'auto-review');
        const detail = view.locator('.automations-detail'), rail = detail.locator('.automations-rail');
        near((await detail.boundingBox()).x, 220, 'detail retains sidebar');
        near((await detail.boundingBox()).width, width - 220, 'detail fills available width');
        const stacked = width - 220 <= 1100, body = detail.locator('.automations-detail-body');
        await expect(body).toHaveCSS('flex-direction', stacked ? 'column' : 'row');
        // The stacked rail fills the scrollport, which excludes classic scrollbar gutters.
        const scrollport = await body.evaluate(el => ({ x: el.getBoundingClientRect().left + el.clientLeft, width: el.clientWidth }));
        const railBox = await rail.boundingBox();
        near(railBox.width, stacked ? scrollport.width : 308, 'responsive detail rail');
        if (stacked) {
          near(railBox.x, scrollport.x, 'stacked rail starts at the scrollport edge');
          // The stacked rail is taller than the remaining viewport.
          // Its contents must remain scroll-reachable rather than constrained to a side-rail height.
          for (const control of await rail.locator('summary, button:visible').all()) {
            await control.scrollIntoViewIfNeeded(); await inViewport(control);
            await control.click({ trial: true });
          }
          const spend = rail.getByText('19 of 20 runs priced', { exact: true });
          await spend.scrollIntoViewIfNeeded(); await inViewport(spend);
        } else await inViewport(rail);
        near((await detail.locator('h1').evaluate(el => parseFloat(getComputedStyle(el).fontSize))), 20, 'identity title');
        near((await detail.locator('tbody tr').first().boundingBox()).height, 44, 'run row');
        near((await detail.locator('.automations-run-mark').first().boundingBox()).height, 17, 'run strip');
        await automationToken(detail.locator('tbody tr').nth(0).locator('td').nth(1), 'color', '--ok');
        await automationToken(detail.locator('tbody tr').nth(1).locator('td').nth(1), 'color', 'hsl(var(--st-cancel))');
        await automationToken(detail.locator('tbody tr').nth(2).locator('td').nth(1), 'color', '--tx-3');
        await automationToken(detail, 'backgroundColor', '--surface-950');
        await expect(rail).toContainText('19 of 20 runs priced');
        await expect(detail.locator('.automations-meters')).toContainText('$12.34');
        await noPageOverflow(page); await automationScreenshot(page, `${width}-${theme}-detail`);
        await automationButton(page, 'Run #29').click(); await visible(detail.getByText('Inspect repository', { exact: true }));
        const log = detail.locator('.automations-log-line').first();
        const grid = await log.evaluate(el => getComputedStyle(el).gridTemplateColumns.split(' ').map(parseFloat));
        near(grid[0], 62, 'log time column'); near(grid[1], 58, 'log source column');
        await automationToken(detail.locator('.automations-log-line').nth(1).locator('span').last(), 'color', '--accent-bright');
        await automationToken(detail.locator('.automations-log-line').nth(2).locator('span').last(), 'color', '--ok');
        await automationButton(page, 'Back to runs').click();
        await automationMenuAction(page, 'Duplicate');
        await page.waitForURL('**/#/automations/new');
        assert.equal(await model(page, 'automationsDraft.name').inputValue(), 'Repository review (copy)');
        assert.equal(await view.getByRole('switch', { name: 'Runs on schedule' }).getAttribute('aria-checked'), 'false');
        const editor = view.locator('.automations-editor'), preview = view.locator('.automations-editor-preview');
        near((await view.boundingBox()).x, 220, 'editor retains sidebar');
        await expect(preview.getByRole('heading', { name: 'Config preview', exact: true })).toBeVisible();
        await expect(preview).toHaveCSS('position', 'sticky');
        assert.ok((await preview.boundingBox()).width < (await editor.boundingBox()).width);
        await expect(preview).toContainText(/automations:[\s\S]*repository-review-copy:[\s\S]*prompt:[\s\S]*overlap: skip[\s\S]*enabled: false/);
        await automationToken(preview, 'backgroundColor', '--surface-900');
        await automationToken(model(page, 'automationsDraft.name'), 'backgroundColor', '--surface-950');
        assert.match(await editor.locator('label').first().evaluate(el => getComputedStyle(el).fontFamily), /DM Sans/);
        for (const field of [model(page, 'automationsDraft.name'), model(page, 'automationsDraft.prompt')]) {
          await field.focus();
          const outline = await field.evaluate(el => {
            const style = getComputedStyle(el), probe = document.createElement('span');
            probe.style.color = 'rgb(var(--accent))'; el.parentElement.append(probe);
            const expected = getComputedStyle(probe).color; probe.remove();
            return { style: style.outlineStyle, width: style.outlineWidth, color: style.outlineColor, expected };
          });
          assert.equal(outline.style, 'solid'); assert.equal(outline.width, '2px'); assert.equal(outline.color, outline.expected);
        }
        await page.waitForFunction(() => !Alpine.$data(document.body).automationsToast);
        await noPageOverflow(page); await automationScreenshot(page, `${width}-${theme}-editor`);
        await automationSaveReady(page); await automationButton(page, 'Save & run now').click();
        await page.waitForFunction(() => Alpine.$data(document.body).automationsTab === 'session' && !Alpine.$data(document.body).automationsEditing);
        assert.equal(fixture.definitions.size, 2); assert.equal(fixture.runReceipts.size, 1);
        for (const phase of ['queued', 'preparing', 'recovery_required']) {
          await page.evaluate(phase => { const row = Alpine.$data(document.body).automationsRow(); row.running = false; row.current_run.phase = phase; }, phase);
          await visible(automationButton(page, 'Stop run'));
        }
        await automationButton(page, 'Stop run').click(); await page.waitForFunction(() => !Alpine.$data(document.body).automationsRow()?.running);
        await automationButton(page, 'edit').click(); await page.waitForURL('**/#/automations/auto-created-0/edit');
        await page.reload({ waitUntil: 'domcontentloaded' }); await ready(page); await visible(model(page, 'automationsDraft.name'));
        assert.equal(await model(page, 'automationsDraft.name').inputValue(), 'Repository review (copy)');
        // Preview rows move Cancel, so wait before starting its pointer sequence.
        await automationPreviewReady(page);
        await automationButton(page, 'cancel').click(); await automationDetailReady(page, 'auto-created-0');
        await sidebar.getByRole('button', { name: /Automations/ }).click(); await page.waitForURL('**/#/automations');
      }, { sidebar: true });
    });
  }
});

describe('historical primary ticket navigation from other views', () => {
  for (const width of [320, 1280]) test(`archive route reload and Back/Forward / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-draft', source); await routeTo(page, '#/automations');
      await page.evaluate(() => { location.hash = '#/t/kon-deleted'; });
      await visible(page.getByText('Historical ticket kon-deleted is missing. It may have been deleted.', { exact: true }));
      await routeTo(page, '#/automations');
      await page.evaluate(() => { location.hash = '#/archive/t/kon-archived'; });
      await page.waitForURL('**/#/archive/t/kon-archived'); await ready(page); await visible(page.locator('.archive-detail:visible'));
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket.source), 'primary');
      await page.reload({ waitUntil: 'domcontentloaded' }); await ready(page); await visible(page.locator('.archive-detail:visible'));
      await page.goBack(); await page.waitForURL('**/#/automations'); await ready(page);
      await page.goForward(); await page.waitForURL('**/#/archive/t/kon-archived'); await ready(page); await visible(page.locator('.archive-detail:visible'));
      assert.ok(!fixture.requests.some(request => request.includes('/sources/secondary/tickets/kon-archived'))); await noPageOverflow(page);
    });
  });
});
async function visualViewport(page, height, top = 0) {
  await page.evaluate(({ height, top }) => {
    const viewport = window.visualViewport;
    if (height === null) delete viewport.height;
    else Object.defineProperty(viewport, 'height', { configurable: true, value: height });
    if (top !== null) Object.defineProperty(viewport, 'offsetTop', { configurable: true, value: top });
    viewport.dispatchEvent(new Event('resize'));
    if (top !== null) viewport.dispatchEvent(new Event('scroll'));
  }, { height, top });
}

const terminalSelector = '#terminal-session:visible, #terminal-container-mobile:visible, #epic-terminal-session:visible, #epic-terminal-mobile:visible';
const terminalSubjects = ['kon-live', supervisorID];
const mobileTerminalSurface = page => page.locator('.mobile-detail:visible, .mobile-epic:visible');
const mobileComposer = page => mobileTerminalSurface(page).getByRole('textbox', { name: 'Message the agent', exact: true });
const mobileTerminalDone = page => mobileTerminalSurface(page).locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true });
let markerSequence = 0;

async function releaseTerminalOpens(page) {
  await page.evaluate(() => {
    window.__fixtureHoldOpen = false;
    window.__fixturePendingOpens.splice(0).forEach(open => open());
  });
  await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
}

async function essentialTerminalKeys(page) {
  const keys = mobileTerminalSurface(page).locator('.mobile-terminal-keys');
  const secondary = keys.locator('.mobile-terminal-secondary');
  await expect(secondary).toBeVisible();
  const scrollLeft = await secondary.evaluate(el => el.scrollLeft);
  const boxes = [];
  for (const name of ['Escape', 'Enter', 'Ctrl+C']) {
    const button = keys.getByRole('button', { name, exact: true });
    await inViewport(button);
    const geometry = await button.evaluate(el => {
      const box = el.getBoundingClientRect(), surface = el.closest('.mobile-detail, .mobile-epic').getBoundingClientRect();
      return { box: box.toJSON(), outsideScroller: !el.closest('.mobile-terminal-secondary'),
        withinSurface: box.top >= surface.top && box.bottom <= surface.bottom + 1,
        hit: el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)) };
    });
    assert.ok(geometry.outsideScroller && geometry.withinSurface && geometry.hit &&
      geometry.box.width >= 44 && geometry.box.height >= 44, `${name}: ${JSON.stringify(geometry)}`);
    boxes.push(geometry.box);
  }
  assert.ok(boxes.every(box => Math.abs(box.top - boxes[0].top) <= 1), 'Essential keys share one row');
  assert.equal(await secondary.evaluate(el => el.scrollLeft), scrollLeft, 'Essential keys need no horizontal scrolling');
}

async function mobileTerminalLayout(page, typing, height, top = 0) {
  const surface = mobileTerminalSurface(page);
  await expect(surface).toHaveClass(typing ? /mobile-terminal-typing/ : /^(?!.*mobile-terminal-typing)/);
  await expect(surface).toHaveClass(typing || height < 500 ? /mobile-terminal-compact/ : /^(?!.*mobile-terminal-compact)/);
  await expect(surface.locator('.mobile-terminal-bar:not(.mobile-reading-bar)')).toBeVisible({ visible: typing });
  await expect(surface.locator('.mobile-detail-tabs, nav[aria-label="Epic tabs"]').filter({ visible: true })).toHaveCount(typing ? 0 : 1);
  await expect(surface.locator('.mobile-terminal-toolbar')).toHaveCount(0);
  await expect(surface.locator('.mobile-terminal-status')).toHaveAttribute('role', 'status');
  const direct = await page.evaluate(() => Alpine.$data(document.body).mobileTerminalInputTarget === 'terminal');
  await expect(surface.locator('.mobile-terminal-keys')).toBeVisible({ visible: direct });
  const geometry = await surface.evaluate(el => {
    const frame = el.querySelector('.mobile-terminal-frame'), dock = el.querySelector('.mobile-terminal-dock');
    const keys = dock.querySelector('.mobile-terminal-keys'), row = dock.querySelector('.mobile-terminal-compose-row');
    const bar = el.querySelector('.mobile-terminal-bar:not(.mobile-reading-bar)');
    return { overlay: el.getBoundingClientRect().toJSON(), frame: frame.getBoundingClientRect().toJSON(),
      dock: dock.getBoundingClientRect().toJSON(), keys: keys.getBoundingClientRect().toJSON(),
      row: row.getBoundingClientRect().toJSON(), bar: bar.getBoundingClientRect().toJSON(),
      keysBelowFrame: !!(frame.compareDocumentPosition(keys) & Node.DOCUMENT_POSITION_FOLLOWING),
      statusOutsideRow: !row.contains(el.querySelector('.mobile-terminal-status')) };
  });
  near(geometry.overlay.height, height, 'visual overlay height');
  near(geometry.overlay.y, top, 'visual overlay offset');
  assert.ok(geometry.keysBelowFrame && geometry.statusOutsideRow, JSON.stringify(geometry));
  assert.ok(geometry.frame.bottom <= geometry.dock.top + 1 && geometry.row.bottom <= height + top + 1, JSON.stringify(geometry));
  if (typing) {
    near(geometry.bar.height, 48, 'compact bar height');
    await expect(surface.locator('.mobile-terminal-dot:visible')).toHaveCount(1);
    await expect(surface.locator('.mobile-terminal-id')).toHaveText(await page.evaluate(() => Alpine.$data(document.body).outputSubject().id));
    await expect(surface.locator('.mobile-terminal-bar:not(.mobile-reading-bar) .mobile-terminal-title')).toHaveText(await page.evaluate(() => Alpine.$data(document.body).outputSubject().title));
    await expect(surface.locator('.mobile-epic-output-toolbar:visible, .mobile-epic-resting-header:visible')).toHaveCount(0);
    if (direct) {
      assert.ok(geometry.keys.top >= geometry.frame.bottom - 1 && geometry.keys.bottom <= geometry.row.top + 1, JSON.stringify(geometry));
      await essentialTerminalKeys(page);
    }
    await inViewport(mobileTerminalDone(page));
    await expect(surface.locator('.mobile-detail-context, .mobile-detail-secondary, .mobile-detail-actions').filter({ visible: true })).toHaveCount(0);
  }
  for (const control of await surface.locator('.mobile-terminal-dock button:visible, .mobile-terminal-bar button:visible').all()) {
    const box = await control.boundingBox();
    assert.ok(box.width >= 44 && box.height >= 44 && box.y >= top - 1 && box.y + box.height <= top + height + 1,
      `Dock control geometry: ${JSON.stringify(box)}`);
  }
  await noPageOverflow(page);
}

// The desktop Session opens with a compact header that shows a live question
// only as the needs-input chip's title. The full header shows its text.
function expandedSessionHeader(page) {
  return page.addInitScript(() => {
    if (location.protocol === 'http:') localStorage.setItem('kontora-session-header-expanded', '1');
  });
}

async function openTerminalSubject(page, id) {
  if (id === supervisorID) {
    await routeTo(page, '#/e/' + id);
    const tabs = page.getByRole('navigation', { name: 'Epic tabs', exact: true });
    await tabs.getByRole('button', { name: page.viewportSize().width < 768 ? 'Terminal' : 'Session', exact: true }).click();
  } else {
    await openTicket(page, id);
    if (page.viewportSize().width < 768) await phoneOutputView(page, 'Terminal');
  }
}

async function terminalGridFits(page, fixture, minRows = 1, marker) {
  const wait = async marker => {
    await page.waitForFunction(terminalGrid, { marker, minRows }).catch(async error => {
      const geometry = await page.evaluate(terminalGrid, { marker, minRows, diagnostic: true });
      throw new Error(`${error.message}: ${JSON.stringify(geometry)}`, { cause: error });
    });
  };
  await visible(page.locator(terminalSelector).locator('.xterm'));
  if (fixture) await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && window.termState.ws?.readyState === WebSocket.OPEN);
  await wait();
  if (fixture) {
    const url = await page.evaluate(() => window.termState.ws.url);
    marker ??= `last-row-${++markerSequence}`;
    fixture.writeTerminalMarker(url, marker);
    await wait(marker);
  }
  assert.equal(await page.locator(terminalSelector).locator('.xterm').count(), 1);
  assert.equal(await page.locator('.xterm:visible').count(), 1);
}

async function terminalRows(page, height, top = 0, grid = true) {
  await page.waitForFunction(({ height, top }) => {
    const host = document.getElementById('terminal-container-mobile');
    const term = window.termState.term;
    if (!host || !term?.element) return false;
    const overlay = host.closest('.mobile-detail').getBoundingClientRect();
    if (Math.abs(overlay.height - height) > 1 || Math.abs(overlay.top - top) > 1) return false;
    const box = host.getBoundingClientRect();
    const controls = [...document.querySelectorAll('.mobile-detail-header button, .mobile-terminal-pane button, .mobile-detail-actions button')]
      .map(el => el.getBoundingClientRect()).filter(rect => rect.width && rect.height);
    return box.bottom <= height + top + 1 &&
      controls.every(rect => rect.width >= 44 && rect.height >= 44 && rect.top >= top && rect.bottom <= height + top + 1);
  }, { height, top }).catch(async error => {
    const geometry = await page.evaluate(() => {
      const host = document.getElementById('terminal-container-mobile');
      const term = window.termState.term;
      return { host: host?.getBoundingClientRect().toJSON(), rows: term?.rows,
        cell: term?._core._renderService.dimensions.css.cell.height,
        terminal: term?.element?.getBoundingClientRect().toJSON(),
        overlay: host?.closest('.mobile-detail').getBoundingClientRect().toJSON(),
        controls: [...document.querySelectorAll('.mobile-detail-header button, .mobile-terminal-pane button, .mobile-detail-actions button')]
          .map(el => ({ text: el.textContent, box: el.getBoundingClientRect().toJSON() })).filter(el => el.box.width && el.box.height) };
    });
    throw new Error(`${error.message}: ${JSON.stringify(geometry)}`, { cause: error });
  });
  if (grid) {
    const typing = await page.evaluate(() => Alpine.$data(document.body).mobileTerminalTyping());
    await terminalGridFits(page, undefined, typing ? 8 : 5);
  }
}

const loadingOptions = {};
const mobileDetail = page => page.locator('.mobile-detail');
const loadingStatus = page => mobileDetail(page).locator('.mobile-detail-loading');
const draftTitle = folder => folder === 'primary' ? 'Primary draft' : 'Secondary namesake';

async function assertLoadingStatus(status, text, reduced = true) {
  await expect(status).toBeVisible();
  await expect(status).toHaveAttribute('role', 'status');
  await expect(status).toHaveText(text);
  const spinner = status.locator('.loading-spinner');
  await expect(spinner).toBeVisible();
  await expect(spinner).toHaveAttribute('aria-hidden', 'true');
  if (reduced) await expect(spinner).toHaveCSS('animation-name', 'none');
  else assert.notEqual(await spinner.evaluate(el => getComputedStyle(el).animationName), 'none');
}

async function pendingDetail(page, folder, id = 'kon-draft', title = draftTitle(folder)) {
  const detail = mobileDetail(page);
  await assertLoadingStatus(loadingStatus(page), 'Loading ticket…');
  await expect(detail.locator('.mobile-ticket-title')).toHaveText(title);
  await expect(detail.locator('.mobile-ticket-identity').getByText(id, { exact: true })).toBeVisible();
  await inViewport(detail.getByRole('button', { name: 'Back', exact: true }));
  await expect(detail.locator('.mobile-detail-content')).toBeHidden();
  await expect(loadingStatus(page)).toHaveCSS('position', 'absolute');
  assert.equal(await detail.evaluate(el => {
    const body = el.querySelector('.mobile-detail-body').getBoundingClientRect();
    const overlay = el.querySelector('.mobile-detail-loading').getBoundingClientRect();
    return body.width > 0 && body.height > 0 &&
      ['x', 'y', 'width', 'height'].every(key => Math.abs(body[key] - overlay[key]) <= 1);
  }), true, 'Loading overlay must cover the detail body');
  assert.equal(await detail.locator('.ticket-prose:visible, pre:visible, textarea:visible').count(), 0);
  assert.equal(await detail.getByText('No ticket description.', { exact: true }).isVisible(), false);
  assert.equal(await detail.getByRole('button', { name: 'Edit description', exact: true }).count(), 0);
  assert.deepEqual(await page.evaluate(() => {
    const app = Alpine.$data(document.body);
    return [app.detailLoading, app.editing, app.selectedTicket?.source || 'primary', app.selectedTicket?.id];
  }), [true, false, folder, id]);
  assert.deepEqual(await page.evaluate(() => {
    const ticket = Alpine.$data(document.body).selectedTicket;
    return ['body', 'description', 'description_tail', 'notes']
      .filter(field => Object.hasOwn(ticket, field));
  }), [], 'Pending selection must not contain description fields');
}

async function clickDraft(page, folder) {
  await phoneRow(page, folder === 'primary' ? 'kon-draft' : `${folder}/kon-draft`).click();
}

function matchesHeldRead(request, held) {
  const url = new URL(request.url());
  return request.method() === held.method && url.origin === base && url.pathname === held.path;
}

async function startHeldDraftRead(page, fixture, folder) {
  const held = fixture.holdDetail(folder);
  const [request] = await Promise.all([
    page.waitForRequest(request => matchesHeldRead(request, held)), held.started, clickDraft(page, folder),
  ]);
  return { held, request };
}

async function settleRead(page, held, result = {}, obsoleteRequest = null) {
  // The obsolete request may already have aborted. Match the exact original
  // request, not the next GET to the same URL on a same-ticket reopen.
  const delivered = obsoleteRequest ? obsoleteRequest.response() : result.failure === 'network'
    ? page.waitForEvent('requestfailed', request => matchesHeldRead(request, held)).then(() => null)
    : page.waitForResponse(response => matchesHeldRead(response.request(), held));
  held.release(result);
  const response = await delivered;
  await response?.finished();
  await held.done;
  // Render after the fetch continuation, including obsolete reads that change no observable state.
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
}

async function closePendingDetail(page) {
  await mobileDetail(page).getByRole('button', { name: 'Back', exact: true }).click();
  await expect(mobileDetail(page)).toBeHidden();
  await page.waitForFunction(() => {
    const app = Alpine.$data(document.body);
    return app.selectedTicket === null && app.detailLoading === false;
  });
  await expect(page.locator('.mobile-board-layer')).toBeVisible();
}

test('Archived rail shows the count before secondary rows load', async t => {
  const old = ticket('kon-old', 'Archived secondary fixture', { source, status: 'archived' });
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    const rail = page.getByRole('button', { name: 'Expand Archived column' });
    await expect(rail.locator('.num')).toHaveText('1');
    assert.equal(fixture.boardQueries.some(q => q.windows.some(window => window.column === 'archived')), false);
    const held = fixture.holdSnapshot();
    await rail.click();
    await held.started;
    assert.ok(fixture.boardQueries.at(-1).windows.some(window => window.column === 'archived'));
    await expect(page.locator('#col-archived [data-ticket-id]')).toHaveCount(0);
    await settleRead(page, held);
    await expect(page.locator('#col-archived [data-ticket-id]')).toHaveCount(1);
    await expect(page.locator('#col-archived')).toContainText(old.title);
  }, { records: [old], beforeNavigation: page => page.addInitScript(origin => {
    if (location.origin === origin) localStorage.setItem('kontora-collapsed-cols', '["archived", "cancelled"]');
  }, base) });
});

describe('initial board and mobile detail loading', { timeout: 120000 }, () => {
  for (const width of [390, 1280]) {
    test(`pending board startup query / ${width}px`, async t => {
      await withPage(t, width, 'dark', async page => {
        await expect(page.locator('.startup-loading')).toBeHidden();
        await expect(page.locator(width === 390 ? '.mobile-board-layer' : '#board-cols')).toBeVisible();
        await noPageOverflow(page);
      }, { ...loadingOptions, pendingSnapshot: true,
        beforeReady: async (page, fixture) => {
          await fixture.pendingSnapshot.started;
          const status = page.locator('#main-content .startup-loading');
          await assertLoadingStatus(status, 'Loading tickets…');
          await inViewport(status);
          const main = await page.locator('#main-content').boundingBox(), box = await status.boundingBox();
          assert.ok(box.y >= main.y && box.y + box.height <= main.y + main.height + 1);
          if (width === 390) {
            await expect(page.locator('.mobile-board-layer')).toBeHidden();
            await expect(phoneCount(page)).toBeHidden();
          }
          assert.equal(await page.locator('#board-empty-mobile:visible, #board-empty-desktop:visible, #board-cols:visible').count(), 0);
          assert.equal(await page.locator('.mobile-board-layer button:visible').count(), 0);
          await page.emulateMedia({ reducedMotion: 'no-preference' });
          await assertLoadingStatus(status, 'Loading tickets…', false);
          await page.emulateMedia({ reducedMotion: 'reduce' });
          await assertLoadingStatus(status, 'Loading tickets…');
          await settleRead(page, fixture.pendingSnapshot);
        } });
    });
  }

  for (const width of [390, 1280]) test(`initial board failure offers Retry before empty setup / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      const setup = page.locator(width < 768 ? '#board-empty-mobile' : '#board-empty-desktop');
      await expect(page.getByText('Could not refresh the board.', { exact: true })).toBeVisible();
      await expect(page.getByText(/^Showing results from /)).toBeHidden();
      await expect(setup).toBeHidden();
      if (width === 390) await expect(phoneCount(page)).toBeHidden();
      fixture.behavior.boardFailure = null;
      await page.getByRole('button', { name: 'Retry', exact: true }).click();
      await expect(setup).toBeVisible();
      if (width === 390) await expect(phoneCount(page)).toHaveText('0 tickets');
      await expect(page.getByRole('button', { name: 'Retry', exact: true })).toBeHidden();
      assert.deepEqual(fixture.mutations, []);
    }, { ...loadingOptions, empty: true, pendingSnapshot: true,
      beforeReady: async (page, fixture) => {
        await fixture.pendingSnapshot.started;
        fixture.behavior.boardFailure = 'Fixture initial read failed';
        await settleRead(page, fixture.pendingSnapshot, { failure: 'http', error: fixture.behavior.boardFailure });
      } });
  });

  test('phone count stays hidden before a successful board query', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const retry = page.getByRole('button', { name: 'Retry', exact: true });
      await expect(retry).toBeVisible();
      await expect(phoneCount(page)).toBeHidden();
      fixture.behavior.boardFailure = null;
      await retry.click();
      await expect(page.locator('#board-empty-mobile')).toBeVisible();
      await expect(retry).toBeHidden();
      await phoneSearch(page).fill('no matches');
      await expect(phoneCount(page)).toHaveText('0 tickets');
      await expect(phoneCount(page)).toBeVisible();
    }, { ...loadingOptions, empty: true, pendingSnapshot: true, ticketSources: [],
      beforeReady: async (page, fixture) => {
        await fixture.pendingSnapshot.started;
        fixture.behavior.boardFailure = 'Fixture initial read failed';
        await settleRead(page, fixture.pendingSnapshot, { failure: 'http', error: fixture.behavior.boardFailure });
      } });
  });

  test('phone ticket deep link waits for its exact detail, not a full board snapshot', async t => {
    let detailRead;
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await expect(page.locator('.startup-loading')).toBeHidden();
      await expect(loadingStatus(page)).toBeHidden();
      await expect(mobileDetail(page).getByRole('button', { name: 'Edit description', exact: true })).toBeVisible();
      assert.equal(fixture.requests.filter(request => request === 'GET ' + detailRead.path).length, 1);
    }, { hash: '#/t/kon-draft',
      beforeNavigation: (page, fixture) => { detailRead = fixture.holdDetail('primary'); },
      beforeReady: async page => {
        await detailRead.started;
        await expect(page.locator('.startup-loading')).toBeHidden();
        await settleRead(page, detailRead);
      } });
  });

  for (const folder of ['primary', source]) test(`phone Actions refresh replaces stalled ${folder} hydration`, async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const held = fixture.holdDetail(folder);
      await clickDraft(page, folder);
      await held.started;
      await pendingDetail(page, folder);
      const detail = mobileDetail(page);
      await detail.getByRole('button', { name: 'Ticket menu', exact: true }).click();
      const actions = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
      await actions.getByRole('button', { name: 'Refresh ticket', exact: true }).click();
      await expect(loadingStatus(page)).toBeHidden();
      if (folder === source) await expect(detail.locator('#mobile-secondary-description')).toHaveValue('Secondary-only description.\n');
      else await expect(detail.getByRole('button', { name: 'Edit description', exact: true })).toBeVisible();
      assert.equal(fixture.requests.filter(request => request === 'GET ' + held.path).length, 2);
      held.release();
    }, loadingOptions);
  });

  for (const folder of ['primary', source]) for (const empty of [false, true]) {
    test(`${folder} pending detail reveals ${empty ? 'genuinely empty' : 'populated'} content`, async t => {
      await withPage(t, 390, 'dark', async (page, fixture) => {
        const record = fixture.records.get(`${folder}/kon-draft`);
        Object.assign(record, { description: empty ? '' : `${folder} fetched description.`, description_tail: '',
          body: empty ? '' : `${folder} fetched description.` });
        const held = fixture.holdDetail(folder);
        await clickDraft(page, folder);
        await held.started;
        await pendingDetail(page, folder);
        await page.emulateMedia({ reducedMotion: 'no-preference' });
        await assertLoadingStatus(loadingStatus(page), 'Loading ticket…', false);
        await page.emulateMedia({ reducedMotion: 'reduce' });
        await assertLoadingStatus(loadingStatus(page), 'Loading ticket…');
        await settleRead(page, held);
        await ready(page);
        await expect(loadingStatus(page)).toBeHidden();
        await expect(mobileDetail(page).locator('.mobile-detail-content')).toBeVisible();
        if (folder === source) {
          await expect(page.locator('#mobile-secondary-description')).toBeVisible();
          await expect(page.locator('#mobile-secondary-description')).toHaveValue(record.description);
        } else if (empty) {
          await expect(mobileDetail(page).getByText('No description yet. Tap Edit to write one.', { exact: true })).toBeVisible();
        } else {
          await expect(mobileDetail(page).getByText(record.description, { exact: true })).toBeVisible();
          await expect(mobileDetail(page).getByRole('button', { name: 'Edit description', exact: true })).toBeVisible();
        }
        assert.equal(fixture.requests.filter(request => request === 'GET ' + held.path).length, 1);
        assert.deepEqual(fixture.mutations, []);
      }, loadingOptions);
    });
  }

  for (const folder of ['primary', source]) for (const failure of ['http', 'network', 'json']) {
    test(`${folder} current ${failure} failure clears loading without enabling the description editor`, async t => {
      await withPage(t, 390, 'dark', async (page, fixture) => {
        const held = fixture.holdDetail(folder);
        await clickDraft(page, folder);
        await held.started;
        await pendingDetail(page, folder);
        await settleRead(page, held, { failure });
        await ready(page);
        await expect(loadingStatus(page)).toBeHidden();
        await expect(page.locator('[x-text="error"]')).toHaveText('Failed to load ticket details');
        await expect(page.locator('[x-text="error"]')).toBeVisible();
        assert.equal(await mobileDetail(page).getByRole('button', { name: 'Edit description', exact: true }).count(), 0);
        assert.equal(await mobileDetail(page).locator('textarea:visible').count(), 0);
        assert.deepEqual(await page.evaluate(() => {
          const app = Alpine.$data(document.body);
          return [app.editing, app.editingBody, Object.hasOwn(app.selectedTicket, 'description')];
        }), [false, false, false]);
        assert.deepEqual(fixture.mutations, []);
      }, loadingOptions);
    });
  }

  for (const folder of ['primary', source]) {
    test(`${folder} Back cancels a pending detail read and resets loading`, async t => {
      await withPage(t, 390, 'dark', async (page, fixture) => {
        const { held, request } = await startHeldDraftRead(page, fixture, folder);
        await pendingDetail(page, folder);
        await closePendingDetail(page);
        await settleRead(page, held, {}, request);
        await expect(mobileDetail(page)).toBeHidden();
        assert.deepEqual(await page.evaluate(() => {
          const app = Alpine.$data(document.body);
          return [app.selectedTicket, app.detailLoading, app.error];
        }), [null, false, null]);
      }, loadingOptions);
    });

    for (const navigation of ['source switch', 'same-ticket reopen']) {
      test(`${folder} ${navigation} ignores obsolete success and failures while the newer read is pending`, async t => {
        await withPage(t, 390, 'dark', async (page, fixture) => {
          for (const outcome of ['success', 'http', 'network', 'json']) {
            const nextFolder = navigation === 'source switch' ? (folder === 'primary' ? source : 'primary') : folder;
            const { held: old, request } = await startHeldDraftRead(page, fixture, folder);
            await pendingDetail(page, folder);
            const current = fixture.holdDetail(nextFolder);
            if (navigation === 'same-ticket reopen') {
              await closePendingDetail(page);
              await clickDraft(page, nextFolder);
            } else {
              // Start routing without the ready() helper, which waits for detail completion.
              await page.evaluate(folder => { location.hash = folder === 'primary' ? '#/t/kon-draft' : `#/s/${folder}/t/kon-draft`; }, nextFolder);
            }
            await current.started;
            await pendingDetail(page, nextFolder);
            const stale = { ...fixture.records.get(`${folder}/kon-draft`), title: 'Obsolete ticket title',
              description: 'Obsolete detail content.', body: 'Obsolete detail content.' };
            await settleRead(page, old, outcome === 'success' ? { value: stale } : { failure: outcome }, request);
            await pendingDetail(page, nextFolder);
            assert.equal(await page.evaluate(() => Alpine.$data(document.body).error), null);
            assert.equal(await page.getByText('Obsolete detail content.', { exact: true }).filter({ visible: true }).count(), 0);
            const fresh = { ...fixture.records.get(`${nextFolder}/kon-draft`), description_tail: '',
              description: `Current ${navigation} after ${outcome}.`, body: `Current ${navigation} after ${outcome}.` };
            await settleRead(page, current, { value: fresh });
            await ready(page);
            await expect(loadingStatus(page)).toBeHidden();
            if (nextFolder === source) await expect(page.locator('#mobile-secondary-description')).toHaveValue(fresh.description);
            else await expect(mobileDetail(page).getByText(fresh.description, { exact: true })).toBeVisible();
            assert.equal(await page.evaluate(() => Alpine.$data(document.body).error), null);
            await mobileDetail(page).getByRole('button', { name: 'Back', exact: true }).click();
            await ready(page);
          }
          assert.deepEqual(fixture.mutations, []);
        }, loadingOptions);
      });
    }
  }

  test('pending detail hides body and logs while preserving a fitted terminal host', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const held = fixture.holdDetail('primary', 'kon-live');
      await phoneRow(page, 'kon-live').click();
      await held.started;
      const detail = mobileDetail(page);
      await pendingDetail(page, 'primary', 'kon-live', liveTitle);
      await detail.getByRole('button', { name: 'Output', exact: true }).click();
      await page.evaluate(() => Alpine.$data(document.body).mobileSwitchTab('logs')); // body controls are hidden while loading
      await page.waitForFunction(() => Alpine.$data(document.body).logViewContent?.includes('fixture log revision 0'));
      await expect(detail.getByText('kon-live code fixture log revision 0', { exact: true })).toBeHidden();
      await detail.getByRole('button', { name: 'Ticket', exact: true }).click();
      await expect(detail.locator('h1:visible')).toHaveCount(0);
      await expect(detail.getByText('No ticket description.', { exact: true })).toBeHidden();
      await detail.getByRole('button', { name: 'Output', exact: true }).click();
      await page.evaluate(() => Alpine.$data(document.body).mobileSwitchTab('terminal')); // exercise attachment during hydration
      await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
      const host = page.locator('#terminal-container-mobile');
      const identity = await host.elementHandle();
      try {
        const box = await host.boundingBox();
        assert.ok(box && box.width > 0 && box.height > 0, `Pending terminal host must remain measurable: ${JSON.stringify(box)}`);
        await page.waitForFunction(terminalGrid);
        await expect(host).toBeHidden();
        await assertLoadingStatus(loadingStatus(page), 'Loading ticket…');
        await settleRead(page, held);
        await ready(page);
        assert.equal(await host.evaluate((el, previous) => el === previous, identity), true);
        await expect(host).toBeVisible();
        await terminalGridFits(page, fixture);
        await expect(loadingStatus(page)).toBeHidden();
      } finally { await identity.dispose(); }
    }, loadingOptions);
  });

  test('completed ticket summary and description remain hidden until hydration', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const held = fixture.holdDetail('primary', 'kon-done');
      await phoneRow(page, 'kon-done').click();
      await held.started;
      await mobileDetail(page).getByRole('button', { name: 'Ticket', exact: true }).click();
      await pendingDetail(page, 'primary', 'kon-done', 'Completed fixture');
      assert.equal(await mobileDetail(page).getByText('Second code run complete.', { exact: true }).count(), 0);
      await settleRead(page, held);
      await ready(page);
      await expect(mobileDetail(page).locator('.mobile-ticket-pane:visible').getByText('Second code run complete.', { exact: true }).filter({ visible: true })).toBeVisible();
      await expect(mobileDetail(page).getByText('Fixture description.', { exact: true })).toBeVisible();
    }, { ...loadingOptions, hash: '#/column/done' });
  });

  for (const folder of ['primary', source]) {
    test(`${folder} background updates and reconnect retain loaded content without initial-loading indicators`, async t => {
      await withPage(t, 390, 'dark', async (page, fixture) => {
        await clickDraft(page, folder);
        await ready(page);
        const content = folder === source ? page.locator('#mobile-secondary-description')
          : mobileDetail(page).getByText('Fixture description.', { exact: true });
        await expect(content).toBeVisible();
        await page.evaluate(() => {
          window.__fixtureLoadingFlashes = [];
          const check = () => {
            for (const selector of ['.startup-loading', '.mobile-detail-loading']) {
              const el = document.querySelector(selector), css = el && getComputedStyle(el);
              if (el?.getClientRects().length && css.display !== 'none' && css.visibility !== 'hidden') window.__fixtureLoadingFlashes.push(selector);
            }
          };
          window.__fixtureLoadingObserver = new MutationObserver(check);
          window.__fixtureLoadingObserver.observe(document.body, { subtree: true, attributes: true, childList: true });
          check();
        });
        const record = fixture.records.get(`${folder}/kon-draft`);
        Object.assign(record, { status: 'open', scheduled_at: '2099-10-01T10:00:00Z' });
        const updated = { ...record };
        delete updated.body;
        delete updated.description;
        delete updated.description_tail;
        await page.evaluate(({ folder, updated }) => {
          window.__fixtureSSE.at(-1).dispatchEvent(new MessageEvent(folder === 'primary' ? 'ticket_updated' : 'secondary_ticket_updated',
            { data: JSON.stringify(folder === 'primary' ? updated : { ticket: updated }) }));
        }, { folder, updated });
        await page.waitForFunction(at => Alpine.$data(document.body).selectedTicket?.scheduled_at === at, updated.scheduled_at);
        await expect(content).toBeVisible();
        const refresh = fixture.holdDetail(folder);
        await page.evaluate(() => window.__fixtureSSE.at(-1).dispatchEvent(new Event('open')));
        await refresh.started;
        await expect(content).toBeVisible();
        await expect(page.locator('.startup-loading')).toBeHidden();
        await expect(loadingStatus(page)).toBeHidden();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).detailLoading), false);
        await settleRead(page, refresh);
        await expect(content).toBeVisible();
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).error), null);
        assert.deepEqual(await page.evaluate(() => {
          window.__fixtureLoadingObserver.disconnect();
          return window.__fixtureLoadingFlashes;
        }), []);
        assert.deepEqual(fixture.mutations, []);
      }, loadingOptions);
    });
  }
});

function observationOptions(options = {}) {
  return {
    companionSnapshot: { enabled: false, name: 'Kotik', health: 'ok', ai_available: true, revision: 1,
      items: [{ id: 'attention-1', ticket_id: 'kon-draft', title: 'Saved attention', condition: 'needs_review',
        active: true, read: false, revision: 1, first_seen: stamp }] },
    assistantThreads: [
      { id: companionThreadID, title: companionTitle, purpose: 'companion', autonomy: 'read', running: false,
        created_at: stamp, updated_at: stamp, turns: 1, writes: 0,
        messages: [{ n: 1, text: companionQuestion, at: stamp }],
        evidence: [{ id: 'capture-1', captured_at: stamp, revision: 1, sources: { tickets: 'saved-revision' } }] },
      { id: ordinaryThreadID, title: ordinaryTitle, autonomy: 'ask', running: false,
        created_at: stamp, updated_at: stamp, turns: 1, writes: 0,
        messages: [{ n: 1, text: 'What is on the board?', at: stamp }] },
    ],
    ...options,
  };
}

async function observationHidden(page) {
  for (const selector of ['.companion-header', '.companion-cat', '.companion-status', '.companion-count',
    '.companion-inbox', '.companion-evidence', '.companion-chat-hint']) {
    await expect(page.locator(`${selector}:visible`), `${selector} must be hidden without observation`).toHaveCount(0);
  }
  // The phone keeps the Inbox destination but it must not reveal disabled
  // observation items or show a stale unread badge.
  if (page.viewportSize().width < 768) await expect(assistantPage(page).locator('.mobile-assistant-unread')).toBeHidden();
  else await expect(page.getByRole('button', { name: 'Inbox', exact: true }).filter({ visible: true })).toHaveCount(0);
  await expect(page.getByText(companionQuestion, { exact: true }).filter({ visible: true })).toHaveCount(0);
  await expect(page.getByText(`Recorded reply for ${companionTitle}.`, { exact: true }).filter({ visible: true })).toHaveCount(0);
  await expect(page.getByText('An explanation is still running.', { exact: true }).filter({ visible: true })).toHaveCount(0);
}
async function refreshObservation(page, fixture, enabled) {
  fixture.behavior.companionSnapshot = { ...fixture.behavior.companionSnapshot, enabled,
    revision: fixture.behavior.companionSnapshot.revision + 1 };
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await page.waitForFunction(revision => Alpine.$data(document.body).companionSnapshot?.revision === revision,
    fixture.behavior.companionSnapshot.revision);
}
async function ordinaryChatNavigation(page) {
  const surface = assistantSurface(page);
  const tabs = surface.getByRole('navigation', { name: 'Assistant views', exact: true });
  await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
  await visible(surface.getByLabel('Message the assistant', { exact: true }));
  assert.equal(await tabs.getByRole('button', { name: 'Chat', exact: true }).getAttribute('aria-pressed'), 'true');
  await tabs.getByRole('button', { name: 'History', exact: true }).click();
  assert.equal(await tabs.getByRole('button', { name: 'History', exact: true }).getAttribute('aria-pressed'), 'true');
  await visible(surface.getByRole('button', { name: new RegExp('^' + ordinaryTitle) }));
  assert.equal(await surface.getByRole('button', { name: new RegExp('^' + companionTitle) }).count(), 0);
  await surface.getByRole('button', { name: new RegExp('^' + ordinaryTitle) }).click();
  await visible(surface.getByText('What is on the board?', { exact: true }));
  await visible(surface.getByText(`Recorded reply for ${ordinaryTitle}.`, { exact: true }));
  await tabs.getByRole('button', { name: 'History', exact: true }).click();
  await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
  await visible(surface.getByText('What is on the board?', { exact: true }));
}
async function observationSettings(page, width) {
  if (width < 768) {
    await routeTo(page, '#/settings/general');
  } else {
    await page.locator('#assistant-collapse').click();
    await page.getByRole('button', { name: 'Open command palette', exact: true }).filter({ visible: true }).click();
    await page.locator('#palette-row-nav-settings').click();
  }
  await ready(page);
  assert.equal(new URL(page.url()).hash, '#/settings/general');
  await settingsSection(page, 'assistant');
  const toggle = page.getByRole('checkbox', { name: 'Enable observation', exact: true });
  await toggle.scrollIntoViewIfNeeded();
  await inViewport(toggle);
  await visible(page.getByRole('region', { name: 'Companion settings', exact: true }));
}

for (const width of [390, 1280]) {
  test(`assistant Worker limit example is passive / ${width}px`, async t => {
    const options = observationOptions({ assistantConfig: { enabled: true, autonomy: 'read' } });
    options.companionSnapshot.enabled = true;
    options.assistantThreads = [{ ...options.assistantThreads[0], messages: [], evidence: [], events: [], turns: 0 }];
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openAssistantControl(page);
      const surface = assistantSurface(page);
      const tabs = surface.getByRole('navigation', { name: 'Assistant views', exact: true });
      const example = surface.getByText('What does Worker limit do, and what is mine set to?', { exact: true });
      await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
      await visible(example);
      await expect(surface.getByLabel('Message the assistant', { exact: true })).toHaveValue('');
      await tabs.getByRole('button', { name: 'History', exact: true }).click();
      await surface.getByRole('button', { name: new RegExp('^' + companionTitle) }).click();
      await visible(surface.getByText('Ask about the captured records.', { exact: true }));
      await expect(example).toHaveCount(0);
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });

  test(`assistant Worker limit example is absent when disabled / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openAssistantControl(page);
      const surface = assistantSurface(page);
      await surface.getByRole('button', { name: 'Chat', exact: true }).click();
      await visible(surface.getByText('Configure an assistant agent.', { exact: true }));
      await expect(surface.getByText('What does Worker limit do, and what is mine set to?', { exact: true })).toHaveCount(0);
      assert.deepEqual(fixture.mutations, []);
    }, { assistantConfig: { enabled: false, hint: 'Configure an assistant agent.' } });
  });

  test(`assistant Worker limit example is absent for a secondary ticket / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      if (width < 768) {
        await routeTo(page, '#/assistant?ticket=kon-draft&source=secondary');
        await expect(assistantSurface(page).getByLabel('Message the assistant', { exact: true }))
          .toHaveAttribute('placeholder', 'Ask about kon-draft');
      } else {
        await routeTo(page, '#/s/secondary/t/kon-draft');
        await openAssistantControl(page);
      }
      const surface = assistantSurface(page);
      await surface.getByRole('button', { name: 'Chat', exact: true }).click();
      const composer = surface.getByLabel('Message the assistant', { exact: true });
      await expect(surface.getByText('What does Worker limit do, and what is mine set to?', { exact: true })).toHaveCount(0);
      await composer.fill('What is my Worker limit?');
      await expect(surface.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
      assert.deepEqual(fixture.mutations, []);
    }, { assistantConfig: { enabled: true, autonomy: 'read' } });
  });
}

test('assistant phone Inbox reports unread and routes to the observed ticket', async t => {
  const options = observationOptions();
  options.companionSnapshot.enabled = true;
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await openAssistantControl(page);
    const surface = assistantPage(page);
    const inbox = surface.getByRole('button', { name: 'Inbox', exact: true });
    await expect(inbox).toHaveAccessibleDescription('1 unread');
    await inbox.click();
    await surface.getByRole('button', { name: 'kon-draft: Saved attention', exact: true }).click();
    await page.waitForURL('**/#/t/kon-draft');
    await expect(surface).toHaveCount(0);
    await page.goBack();
    await expect(inbox).toHaveAttribute('aria-pressed', 'true');
    assert.deepEqual(fixture.mutations, []);
  }, options);
});

for (const width of [390, 1280]) {
  for (const delayed of [false, true]) {
    test(`Kotik observation disabled at startup${delayed ? ' after an unknown snapshot' : ''} / ${width}px`, async t => {
      let release;
      const options = observationOptions({ savedThread: companionThreadID, assistantOpen: true,
        companionWait: delayed ? new Promise(resolve => { release = resolve; }) : null });
      await withPage(t, width, 'dark', async (page, fixture) => {
        try {
          await openAssistantControl(page);
          await page.waitForFunction(() => !!Alpine.$data(document.body).assistantAgent);
          const surface = assistantSurface(page);
          const tabs = surface.getByRole('navigation', { name: 'Assistant views', exact: true });
          await tabs.getByRole('button', { name: 'History', exact: true }).click();
          await visible(surface.getByRole('button', { name: new RegExp('^' + ordinaryTitle) }));
          assert.equal(await surface.getByRole('button', { name: new RegExp('^' + companionTitle) }).count(), 0);
          await observationHidden(page);
          if (delayed) {
            assert.equal(await page.evaluate(() => Alpine.$data(document.body).companionSnapshot), null);
            assert.ok(fixture.requests.includes(`GET /api/assistant/threads/${companionThreadID}`));
            await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
            await visible(surface.getByLabel('Message the assistant', { exact: true }));
            await tabs.getByRole('button', { name: 'History', exact: true }).click();
            await observationHidden(page);
            release();
          }
          await page.waitForFunction(() => Alpine.$data(document.body).companionSnapshot?.enabled === false &&
            !Alpine.$data(document.body).companionFetchPending);
          await observationHidden(page);
          assert.ok(!fixture.requests.includes(`GET /api/assistant/threads/${companionThreadID}/activity`),
            'Disabled or unknown observation must not restore the saved companion transcript');
          await ordinaryChatNavigation(page);
          await observationHidden(page);
          await observationSettings(page, width);
          await refreshObservation(page, fixture, true);
          await openAssistantControl(page);
          await assistantSurface(page).getByRole('navigation', { name: 'Assistant views', exact: true })
            .getByRole('button', { name: 'History', exact: true }).click();
          await assistantSurface(page).getByRole('button', { name: new RegExp('^' + companionTitle) }).click();
          await visible(assistantSurface(page).getByText(companionQuestion, { exact: true }));
          await assistantSurface(page).locator('.companion-evidence > summary').click();
          await visible(assistantSurface(page).getByText('Source revisions: {"tickets":"saved-revision"}', { exact: true }));
          assert.deepEqual([...fixture.assistantThreads.values()], options.assistantThreads, 'Re-enabling must preserve saved chats and evidence');
          assert.deepEqual(fixture.mutations, []);
        } finally { release?.(); }
      }, options);
    });
  }

  test(`Kotik observation live disable hides a running chat but retains header Stop / ${width}px`, async t => {
    const options = observationOptions();
    options.companionSnapshot.enabled = true;
    options.assistantThreads[0].running = true;
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openAssistantControl(page);
      const surface = assistantSurface(page);
      await surface.getByRole('navigation', { name: 'Assistant views', exact: true }).getByRole('button', { name: 'History', exact: true }).click();
      await surface.getByRole('button', { name: new RegExp('^' + companionTitle) }).click();
      await visible(surface.getByText(companionQuestion, { exact: true }));
      await visible(surface.getByText('An explanation is still running.', { exact: true }));
      await surface.locator('.companion-evidence > summary').click();
      await visible(surface.getByText('Source revisions: {"tickets":"saved-revision"}', { exact: true }));
      await visible(surface.locator('.companion-header .companion-cat:visible'));
      assert.equal(await surface.locator('.companion-status:visible').innerText(), 'Kotik\nthinking');
      assert.equal(await surface.locator('.companion-count:visible').textContent(), '1 active / 1 unread');
      const launcher = page.locator('#assistant-launcher');
      if (width === 1280) {
        await page.locator('#assistant-collapse').click();
        await visible(launcher);
        await expect(surface).toHaveCount(0);
      }
      await refreshObservation(page, fixture, false);
      await observationHidden(page);
      if (width === 1280) {
        await visible(launcher);
        await launcher.click();
      }
      await observationHidden(page);
      assert.equal(await surface.getByLabel('Message the assistant', { exact: true }).count(), 0);
      const stop = surface.getByRole('button', { name: 'Stop', exact: true }).filter({ visible: true });
      await inViewport(stop);
      fixture.behavior.assistantStopFailure = 'The running explanation could not be stopped.';
      await stop.click();
      await visible(surface.getByText(fixture.behavior.assistantStopFailure, { exact: true }));
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).assistantStreaming), true);
      assert.equal(fixture.assistantThreads.get(companionThreadID).running, true);
      await observationHidden(page);
      fixture.behavior.assistantStopFailure = null;
      await stop.click();
      await page.waitForFunction(() => !Alpine.$data(document.body).assistantStreaming);
      await stop.waitFor({ state: 'hidden' });
      assert.equal(await surface.getByText('The running explanation could not be stopped.', { exact: true }).count(), 0);
      await ordinaryChatNavigation(page);
      await observationHidden(page);
      assert.deepEqual(fixture.mutations, [{ method: 'POST', path: `/api/assistant/threads/${companionThreadID}/stop` }]);
      assert.deepEqual(fixture.requests.filter(request => request.startsWith('POST /api/assistant/')), [
        `POST /api/assistant/threads/${companionThreadID}/stop`,
        `POST /api/assistant/threads/${companionThreadID}/stop`,
      ], 'Disabling observation must not start another companion turn');
      await refreshObservation(page, fixture, true);
      await surface.getByRole('navigation', { name: 'Assistant views', exact: true }).getByRole('button', { name: 'History', exact: true }).click();
      await visible(surface.getByRole('button', { name: new RegExp('^' + companionTitle) }));
      await surface.getByRole('button', { name: new RegExp('^' + companionTitle) }).click();
      await visible(surface.getByText(companionQuestion, { exact: true }));
      assert.equal(fixture.assistantThreads.get(companionThreadID).running, false);
    }, options);
  });

  for (const state of ['missing agent', 'degraded', 'disconnected']) {
    test(`Kotik observation enabled with ${state} retains controls / ${width}px`, async t => {
      const options = observationOptions();
      Object.assign(options.companionSnapshot, { enabled: true, ai_available: state !== 'missing agent',
        health: state === 'degraded' ? 'degraded' : 'ok', hint: 'Configure an assistant agent for explanations.' });
      if (state === 'missing agent') options.assistantConfig = { enabled: false, hint: 'Configure an assistant agent.', autonomy: 'ask' };
      await withPage(t, width, 'dark', async (page, fixture) => {
        await page.waitForFunction(() => Alpine.$data(document.body).companionSnapshot?.enabled === true);
        await openAssistantControl(page);
        const surface = assistantSurface(page);
        const tabs = surface.getByRole('navigation', { name: 'Assistant views', exact: true });
        await tabs.getByRole('button', { name: 'Inbox', exact: true }).click();
        if (state === 'disconnected') {
          fixture.behavior.companionFailure = 'Fixture companion offline';
          await page.evaluate(() => window.dispatchEvent(new Event('focus')));
          await page.waitForFunction(() => Alpine.$data(document.body).companionDisconnected);
        }
        await visible(surface.locator('.companion-header .companion-cat'));
        assert.equal(await surface.locator('.companion-status').innerText(), `Kotik\n${state === 'missing agent' ? 'needs you' : state}`);
        assert.equal(await surface.locator('.companion-count').textContent(), '1 active / 1 unread');
        for (const name of ['Inbox', 'Chat', 'History']) await inViewport(tabs.getByRole('button', { name, exact: true }));
        await visible(surface.getByRole('region', { name: 'Shared companion inbox', exact: true }));
        for (const name of ['Refresh', 'Set changes checkpoint', 'Brief me', 'Mark read', 'Investigate']) {
          await visible(surface.getByRole('button', { name, exact: true }));
        }
        assert.equal(await surface.getByRole('button', { name: 'Set changes checkpoint', exact: true }).isDisabled(), state !== 'missing agent');
        assert.equal(await surface.getByRole('button', { name: 'Brief me', exact: true }).isDisabled(), state !== 'degraded');
        await tabs.getByRole('button', { name: 'History', exact: true }).click();
        await visible(surface.getByRole('button', { name: new RegExp('^' + companionTitle) }));
        await visible(surface.getByRole('button', { name: new RegExp('^' + ordinaryTitle) }));
        await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
        if (state === 'missing agent') await visible(surface.getByText('Configure an assistant agent.', { exact: true }));
        else await visible(surface.getByLabel('Message the assistant', { exact: true }));
        await tabs.getByRole('button', { name: 'Inbox', exact: true }).click();
        if (width === 1280) {
          await page.locator('#assistant-collapse').click();
          const launcher = page.locator('#assistant-launcher');
          await inViewport(launcher);
          await expect(launcher).toHaveAccessibleName('Open chat');
          await launcher.click();
          await visible(surface.getByRole('region', { name: 'Shared companion inbox', exact: true }));
          assert.equal(await surface.locator('.companion-status').innerText(), `Kotik\n${state === 'missing agent' ? 'needs you' : state}`);
          assert.equal(await surface.locator('.companion-count').textContent(), '1 active / 1 unread');
        }
        fixture.behavior.companionFailure = null;
        await refreshObservation(page, fixture, false);
        await observationHidden(page);
        await tabs.getByRole('button', { name: 'Chat', exact: true }).click();
        if (state === 'missing agent') await visible(surface.getByText('Configure an assistant agent.', { exact: true }));
        else await visible(surface.getByLabel('Message the assistant', { exact: true }));
        assert.deepEqual(fixture.mutations, []);
      }, options);
    });
  }
}

const ribbonStages = Array.from({ length: 12 }, (_, i) => i === 2 ? 'UnbrokenStageName'.repeat(10) :
  `stage-${String(i + 1).padStart(2, '0')}-${'long-descriptive-stage-name-'.repeat(i === 0 ? 5 : 2)}`);
const ribbonRetired = 'retired-historical-stage-with-a-long-name';
const ribbonCostOnly = 'cost-only-stage-with-no-local-transcript';
function desktopRibbonFixtures(extra = {}) {
  const history = ribbonStages.slice(0, 10).map((stage, i) => ({ stage, run: 0, agent: 'fixture-agent',
    started_at: stamp, completed_at: new Date(Date.parse(stamp) + (i === 1 ? 7200 : i * 3) * 1000).toISOString(), exit_code: 0 }));
  history.push({ ...history[1], run: 1, completed_at: stamp, exit_code: 1 });
  history.push({ stage: ribbonRetired, run: 0, started_at: stamp, completed_at: stamp, exit_code: 0 });
  const record = ticket('kon-ribbon', 'Desktop stage ribbon regression fixture', { status: 'in_progress',
    stage: ribbonStages[10], stages: ribbonStages, started_at: stamp, attempt: 1, branch: 'fixture/ribbon',
    can_edit: false, history, ...extra });
  return { records: [record],
    beforeNavigation: page => page.addInitScript(() => {
      if (location.protocol === 'http:') localStorage.setItem('kontora-session-header-expanded', '1');
    }),
    config: { pipeline_infos: [{ name: 'standard', stages: ribbonStages, max_retries: ribbonStages.map(() => 3),
      graph_definition: extra.graph_definition }] },
    costs: { [record.id]: { id: record.id, cost_usd: '12.34', tracked_runs: 14, priced_runs: 13,
      stages: [{ name: ribbonStages[1], cost_usd: '12.00', tracked_runs: 2, priced_runs: 2 },
        { name: ribbonCostOnly, cost_usd: '0.34', tracked_runs: 1, priced_runs: 1 }], runs: [] } } };
}
const desktopRibbon = page => page.locator('.stage-ribbon:visible');
const ribbonTooltip = page => page.locator('.stage-ribbon-tooltip');
const ribbonViewport = page => desktopRibbon(page).getByRole('region', { name: 'Ticket stages', exact: true });
const ribbonCard = (page, stage) => ribbonViewport(page).locator(`.stage-ribbon-card[data-stage=${JSON.stringify(stage)}]`);
async function ribbonFrames(page) {
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
}
async function ribbonTabBackTo(page, card) {
  await card.focus();
  await page.keyboard.press('Tab');
  await expect(card).not.toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(card).toBeFocused();
}
async function ribbonRevealed(page, stage) {
  await expect.poll(() => ribbonCard(page, stage).evaluate(el => {
    const card = el.getBoundingClientRect(), clip = el.closest('.stage-ribbon-viewport').getBoundingClientRect();
    return card.left >= clip.left - 1 && card.right <= clip.right + 1;
  }), { message: `Reveal the full stage control: ${stage}` }).toBe(true);
}
async function ribbonBoundary(page, direction) {
  const button = desktopRibbon(page).getByRole('button', { name: direction === 'start' ? 'Earlier stages' : 'Later stages', exact: true });
  for (let i = 0; i < 40 && await button.isEnabled(); i++) {
    const before = await ribbonViewport(page).evaluate(el => el.scrollLeft);
    await button.click();
    await expect.poll(() => ribbonViewport(page).evaluate(el => el.scrollLeft)).not.toBe(before);
    await ribbonFrames(page);
  }
  await expect(button).toBeDisabled();
  const position = await ribbonViewport(page).evaluate(el => ({ left: el.scrollLeft, end: el.scrollWidth - el.clientWidth }));
  assert.ok(Math.abs(position.left - (direction === 'start' ? 0 : position.end)) <= 2, JSON.stringify(position));
}
async function ribbonScreenshot(page, label) {
  const directory = join(tmpdir(), 'kontora-stage-ribbon-browser');
  await mkdir(directory, { recursive: true });
  const path = join(directory, `${engine}-${label}.png`);
  const png = await page.screenshot({ path, animations: 'disabled' });
  assert.equal(png.subarray(1, 4).toString(), 'PNG');
  assert.ok(png.length > 10000, `Empty ribbon screenshot: ${path}`);
}
async function ribbonGeometry(page) {
  await inViewport(ribbonViewport(page));
  await inViewport(desktopRibbon(page).locator('.stage-ribbon-totals'));
  const geometry = await desktopRibbon(page).evaluate(root => {
    const viewport = root.querySelector('.stage-ribbon-viewport'), totals = root.querySelector('.stage-ribbon-totals');
    const clip = viewport.getBoundingClientRect(), meters = totals.getBoundingClientRect();
    const cards = [...viewport.querySelectorAll('.stage-ribbon-card')].map(el => el.getBoundingClientRect());
    return { wraps: getComputedStyle(root).flexWrap,
      clippedTotals: viewport.contains(totals), clippedTooltip: viewport.contains(root.querySelector('.stage-ribbon-tooltip')),
      overlap: clip.left < meters.right - 1 && clip.right > meters.left + 1 && clip.top < meters.bottom - 1 && clip.bottom > meters.top + 1,
      widths: cards.map(card => card.width), overlappingCards: cards.some((card, i) => i && card.left < cards[i - 1].right - 1) };
  });
  assert.equal(geometry.wraps, 'wrap', 'Totals must be able to wrap instead of squeezing the scroll region');
  assert.equal(geometry.clippedTotals, false); assert.equal(geometry.clippedTooltip, false);
  assert.equal(geometry.overlap, false); assert.equal(geometry.overlappingCards, false);
  assert.ok(geometry.widths.every(width => width >= 135), `Zero/short runs retain usable widths: ${JSON.stringify(geometry.widths)}`);
  await noPageOverflow(page);
}

async function ribbonLayout(page) {
  return desktopRibbon(page).evaluate(root => {
    const rect = el => el.getBoundingClientRect().toJSON();
    return [root, root.querySelector('.stage-ribbon-totals'), root.parentElement.querySelector('[data-ticket-tabs]')].map(rect);
  });
}

function compactRibbonFixtures() {
  const stages = ['plan', 'rework', 'ship', 'finish'];
  const options = desktopRibbonFixtures({ stages, stage: 'ship', history: stages.slice(0, 2).map(stage => ({
    stage, run: 0, started_at: stamp, completed_at: stamp, exit_code: 0,
  })) });
  options.costs['kon-ribbon'].stages = [{ name: 'plan', cost_usd: '12.34', tracked_runs: 1, priced_runs: 1 }];
  return options;
}

describe('desktop stage ribbon browser regressions', () => {
  test('desktop stage ribbon aligns bars before and after pricing', async t => {
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      const held = fixture.holdRead('/api/tickets/kon-ribbon/cost');
      await openTicket(page, 'kon-ribbon'); await held.started;
      await expect(ribbonViewport(page).locator('.stage-ribbon-card')).toHaveCount(4);
      const bars = ribbonViewport(page).locator('[data-stage-bar]');
      await expect(bars).toHaveCount(4);
      const baselines = () => bars.evaluateAll(els => els.map(el => el.getBoundingClientRect().bottom));
      const aligned = async () => {
        const ys = await baselines();
        assert.ok(Math.max(...ys) - Math.min(...ys) <= 1, `Stage bar baselines: ${ys}`);
      };
      await aligned();
      held.release();
      await expect(ribbonCard(page, 'plan')).toContainText('$12.34');
      await expect(ribbonCard(page, 'rework')).not.toContainText('$');
      await ribbonScreenshot(page, 'mixed-prices-after');
      await aligned();
    }, compactRibbonFixtures());
  });

  test('desktop stage ribbon fitting labels do not move the layout on hover', async t => {
    await withPage(t, 1440, 'dark', async page => {
      await openTicket(page, 'kon-ribbon');
      await expect(ribbonCard(page, 'plan')).toContainText('$12.34');
      await expect(desktopRibbon(page).getByRole('button', { name: 'Later stages' })).toBeHidden();
      const before = await ribbonLayout(page);
      await page.clock.install();
      for (const stage of ['plan', 'rework', 'ship', 'finish']) {
        await ribbonCard(page, stage).hover();
        await page.clock.runFor(850);
        assert.deepEqual(await ribbonLayout(page), before);
        await expect(ribbonTooltip(page)).toBeHidden();
        if (stage === 'plan') await ribbonScreenshot(page, 'fitting-hover-after');
      }
    }, compactRibbonFixtures());
  });
  for (const width of [768, 1024, 1280]) for (const theme of themes) for (const sidebar of [false, true]) {
    test(`desktop stage ribbon geometry and browsing / ${width}px / ${theme} / sidebar ${sidebar}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        // Keep elapsed-label width stable for the narrow wrapping assertion.
        await page.clock.install({ time: new Date('2026-11-16T23:59:00Z') });
        await page.evaluate(() => { Alpine.$data(document.body).now = Date.now(); });
        await openTicket(page, 'kon-ribbon');
        await ribbonRevealed(page, ribbonStages[10]);
        await expect(ribbonViewport(page).locator('.stage-ribbon-card')).toHaveCount(14);
        await ribbonGeometry(page);
        const cards = await ribbonViewport(page).locator('.stage-ribbon-card').evaluateAll(els => els.map(el => ({
          tag: el.tagName, name: el.dataset.stage, label: el.getAttribute('aria-label'), type: el.type,
        })));
        for (const card of cards) {
          assert.equal(card.tag, 'BUTTON'); assert.equal(card.type, 'button');
          assert.ok(card.label.includes(card.name), `Full accessible name: ${card.name}`);
        }
        await expect(ribbonCard(page, ribbonStages[1])).toContainText('×2');
        await expect(ribbonCard(page, ribbonStages[0])).toContainText('0s');
        await expect(ribbonCard(page, ribbonStages[1])).toContainText('2h');
        for (const name of [ribbonStages[11], ribbonCostOnly]) await expect(ribbonCard(page, name)).toHaveAttribute('aria-disabled', 'true');
        const totals = desktopRibbon(page).locator('.stage-ribbon-totals');
        await expect(totals).toContainText('$12.34'); await expect(totals).toContainText('2 / 4');
        await page.mouse.move(0, 0); await ribbonFrames(page);
        const before = await totals.boundingBox();
        await ribbonBoundary(page, 'start');
        await expect(desktopRibbon(page).getByRole('button', { name: 'Later stages', exact: true })).toBeEnabled();
        const layout = await ribbonLayout(page);
        await ribbonCard(page, ribbonStages[0]).hover();
        await page.clock.runFor(850);
        const tooltip = ribbonTooltip(page);
        await expect(tooltip).toBeVisible();
        await expect(tooltip).toHaveText(ribbonStages[0]); await inViewport(tooltip);
        const placement = await tooltip.evaluate(el => {
          const box = el.getBoundingClientRect();
          const pane = el.closest('[data-ticket-detail]').getBoundingClientRect();
          const stages = el.parentElement.getBoundingClientRect();
          const tabs = el.closest('[data-ticket-detail]').querySelector('[data-ticket-tabs]').getBoundingClientRect();
          return { insidePane: box.left >= pane.left && box.right <= pane.right && box.top >= pane.top && box.bottom <= pane.bottom,
            clearOfStages: box.bottom <= stages.top || box.top >= stages.bottom,
            clearOfTabs: box.bottom <= tabs.top || box.top >= tabs.bottom };
        });
        assert.deepEqual(placement, { insidePane: true, clearOfStages: true, clearOfTabs: true });
        assert.deepEqual(await ribbonLayout(page), layout);
        if ((width === 768 && sidebar) || (width === 1280 && !sidebar)) {
          await ribbonScreenshot(page, `${theme}-${width}-sidebar-${sidebar}-tooltip`);
        }
        if (width === 768 && sidebar) {
          const clip = await ribbonViewport(page).boundingBox(), meters = await totals.boundingBox();
          assert.ok(meters.y >= clip.y + clip.height, 'At narrow desktop width totals wrap below the ribbon');
        }
        const ellipsis = await ribbonCard(page, ribbonStages[0]).locator('.stage-ribbon-name').evaluate(el => ({
          overflow: el.scrollWidth > el.clientWidth, ellipsis: getComputedStyle(el).textOverflow,
        }));
        assert.deepEqual(ellipsis, { overflow: true, ellipsis: 'ellipsis' });
        await page.mouse.move(0, 0);
        await expect(tooltip).toBeHidden();
        await ribbonBoundary(page, 'end');
        await expect(desktopRibbon(page).getByRole('button', { name: 'Earlier stages', exact: true })).toBeEnabled();
        const after = await totals.boundingBox();
        for (const axis of ['x', 'y', 'width', 'height']) assert.ok(Math.abs(before[axis] - after[axis]) <= 1, `Totals moved on ${axis}: ${JSON.stringify({ before, after })}`);
        await ribbonGeometry(page);
        await ribbonScreenshot(page, `${theme}-${width}-sidebar-${sidebar}`);
        if (width === 1280) {
          await page.setViewportSize({ width: 1920, height: 900 }); await ribbonFrames(page);
          await ribbonGeometry(page);
          await ribbonScreenshot(page, `${theme}-1920-sidebar-${sidebar}`);
        }
        assert.deepEqual(fixture.mutations, []);
      }, { ...desktopRibbonFixtures(), sidebar });
    });
  }

  for (const placement of ['above', 'below']) test(`desktop stage ribbon pointer crosses to the tooltip ${placement}`, async t => {
    const below = placement === 'below';
    // With no graph disclosure above the ribbon, use a shorter clipped name for
    // the above placement and a multi-line tooltip that cannot fit there for below.
    // The header's metadata strip leaves room above for a shorter tooltip.
    const long = below ? 'unbroken-name-'.repeat(45) : 'stage-01-descriptive-name-for-local-review';
    const options = desktopRibbonFixtures();
    options.records[0].stages = [long, ...ribbonStages.slice(1)];
    options.records[0].history[0].stage = long;
    await withPage(t, below ? 960 : 1280, 'dark', async page => {
      await openTicket(page, 'kon-ribbon');
      await ribbonRevealed(page, ribbonStages[10]);
      await ribbonBoundary(page, 'start');
      await page.clock.install();
      const first = ribbonCard(page, long);
      const second = ribbonCard(page, ribbonStages[1]);
      const clip = await ribbonViewport(page).boundingBox();
      if (!below) await first.evaluate(el => { el.parentElement.scrollLeft = el.offsetWidth - 8; });
      const card = await first.boundingBox();
      const start = { x: (Math.max(clip.x, card.x) + card.x + card.width) / 2, y: card.y + card.height / 2 };
      await page.mouse.move(start.x, start.y);
      await page.clock.runFor(850);
      const tooltip = ribbonTooltip(page);
      await expect(tooltip).toHaveText(long);
      const box = await tooltip.boundingBox();
      assert.ok(box && (below ? box.y > card.y + card.height : box.y + box.height < card.y),
        `Expected tooltip ${placement} the stage: ${JSON.stringify({ box, card })}`);
      const end = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
      if (!below) {
        const neighbor = await second.boundingBox();
        const y = start.y + (end.y - start.y) / 5;
        const x = start.x + (end.x - start.x) / 5;
        assert.ok(x > neighbor.x && y > neighbor.y, 'The diagonal path crosses the neighboring stage');
      }
      const layout = await ribbonLayout(page);
      for (let i = 1; i <= 10; i++) {
        await page.mouse.move(start.x + (end.x - start.x) * i / 10, start.y + (end.y - start.y) * i / 10);
        await page.clock.runFor(100);
        await expect(tooltip).toBeVisible();
        await expect(tooltip).toHaveText(long);
      }
      assert.deepEqual(await ribbonLayout(page), layout);
      await page.mouse.move(0, 0);
      await expect(tooltip).toBeHidden();
    }, { ...options, sidebar: below });
  });

  test('desktop stage ribbon tooltip leaves tabs and newly visible arrows clickable', async t => {
    // Too tall to fit between the header's metadata strip and the ribbon.
    const long = 'unbroken-name-'.repeat(45);
    const options = compactRibbonFixtures();
    const record = options.records[0];
    record.stages = [long];
    record.stage = long;
    record.history = [{ ...record.history[0], stage: long }];
    options.costs['kon-ribbon'].stages[0].name = long;
    await withPage(t, 960, 'dark', async page => {
      await openTicket(page, 'kon-ribbon');
      const card = ribbonCard(page, long);
      await expect(card).toContainText('$12.34');
      const later = desktopRibbon(page).getByRole('button', { name: 'Later stages' });
      const activity = page.locator('[data-ticket-tabs]').getByRole('button', { name: 'Activity', exact: true });
      const clip = await ribbonViewport(page).boundingBox();
      await expect(later).toBeHidden();
      await ribbonTabBackTo(page, card);
      const tooltip = ribbonTooltip(page);
      await expect(tooltip).toHaveText(long);
      await activity.scrollIntoViewIfNeeded();
      const tab = await activity.boundingBox();
      const tip = await tooltip.boundingBox();
      assert.ok(tip.y >= tab.y + tab.height, 'Below-ribbon tooltip must clear the tabs');
      await page.mouse.click(tab.x + tab.width / 2, tab.y + tab.height / 2);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).activeTab)).toBe('activity');
      await ribbonTabBackTo(page, card);
      await expect(tooltip).toHaveText(long);
      await page.evaluate(stages => { Alpine.$data(document.body).selectedTicket.stages.push(...stages); }, ribbonStages.slice(1));
      await expect(later).toBeEnabled();
      await expect.poll(async () => {
        const arrow = await later.boundingBox(), moved = await tooltip.boundingBox();
        const tabs = await page.locator('[data-ticket-tabs]').boundingBox();
        return !!moved && moved.y >= arrow.y + arrow.height &&
          (moved.y + moved.height <= tabs.y || moved.y >= tabs.y + tabs.height);
      }, { message: 'Tooltip clears both the new arrow row and the shifted tab row' }).toBe(true);
      assert.deepEqual(await ribbonViewport(page).boundingBox(), clip);
      const arrow = await later.boundingBox();
      const position = await ribbonViewport(page).evaluate(el => el.scrollLeft);
      await page.mouse.click(arrow.x + arrow.width / 2, arrow.y + arrow.height / 2);
      await expect.poll(() => ribbonViewport(page).evaluate(el => el.scrollLeft)).toBeGreaterThan(position);
    }, { ...options, sidebar: true });
  });

  test('desktop stage ribbon layout with and without the workflow release band; offscreen tooltip yields Escape', async t => {
    const long = 'unbroken-name-'.repeat(25), id = 'kon-ribbon';
    const options = desktopRibbonFixtures({ status: 'paused', stage: 'handoff', graph_definition: {
      version: 2, entry: long, nodes: [{ id: long, type: 'check' }, { id: 'handoff', type: 'wait', mode: 'human' }],
      edges: [workflowEdge(long, 'pass', 'handoff')],
    } });
    options.records[0].history[0].stage = long;
    await withPage(t, 960, 'dark', async (page, fixture) => {
      await openTicket(page, id);
      await ribbonBoundary(page, 'start');
      const first = ribbonCard(page, long), tooltip = ribbonTooltip(page);
      const band = page.getByRole('region', { name: 'Workflow release' });
      const tabs = page.locator('[data-ticket-tabs]');
      const clip = () => ribbonViewport(page).boundingBox();
      const emit = () => page.evaluate(ticket => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
        .forEach(s => s.emit('ticket_updated', ticket)), fixture.records.get(`primary/${id}`));
      const record = fixture.records.get(`primary/${id}`);
      await expect(band).toBeHidden();
      await ribbonTabBackTo(page, first);
      await expect(tooltip).toHaveText(long);
      const initial = await clip(), initialTabs = await tabs.boundingBox(), initialTip = await tooltip.boundingBox();

      record.graph_execution = { execution_id: 'exec', revision: 2, current_node: 'handoff', visit_id: 'visit-2', visit: 2,
        wait: { id: 'wait-2', node_id: 'handoff', execution_id: 'exec', visit_id: 'visit-2', kind: 'human', phase: 'pending' } };
      await emit();
      await expect(band).toBeVisible();
      await expect.poll(async () => (await tabs.boundingBox()).y).toBeGreaterThan(initialTabs.y);
      assert.deepEqual(await clip(), initial, 'The band appears below the ribbon; it must not move or resize the stages');
      await expect(first).toBeFocused();
      await expect(tooltip).toHaveText(long);
      await expect.poll(async () => {
        const tip = await tooltip.boundingBox();
        if (!tip) return null;
        const overlaps = box => tip.y < box.y + box.height && tip.y + tip.height > box.y;
        return { band: overlaps(await band.boundingBox()), tabs: overlaps(await tabs.boundingBox()) };
      }, { message: 'Tooltip must not cover the release band or tabs' }).toEqual({ band: false, tabs: false });

      delete record.graph_execution.wait;
      record.graph_execution.revision++;
      await emit();
      await expect(band).toBeHidden();
      await expect.poll(() => tabs.boundingBox()).toEqual(initialTabs);
      assert.deepEqual(await clip(), initial);
      await expect(first).toBeFocused();
      await expect(tooltip).toHaveText(long);
      await expect.poll(() => tooltip.boundingBox()).toEqual(initialTip);
      await page.setViewportSize({ width: 960, height: Math.floor(initial.y) - 12 });
      await expect(ribbonViewport(page)).not.toBeInViewport();
      await expect(tooltip).toBeHidden();
      await page.keyboard.press('Escape');
      await expect(first).toHaveCount(0);
    }, { ...options, sidebar: true, assistantOpen: true });
  });

  test('desktop stage ribbon restores focused disclosure after hover and clears it on a touch click', async t => {
    await withPage(t, 1100, 'dark', async page => {
      await openTicket(page, 'kon-ribbon');
      await ribbonRevealed(page, ribbonStages[10]);
      await ribbonViewport(page).evaluate(el => el.scrollTo({ left: 0, behavior: 'instant' }));
      await ribbonRevealed(page, ribbonStages[0]);
      await page.mouse.move(0, 0);
      const first = ribbonCard(page, ribbonStages[0]);
      const neighbor = ribbonCard(page, ribbonStages[1]);
      const tooltip = ribbonTooltip(page);
      await ribbonTabBackTo(page, first);
      await expect(tooltip).toHaveText(ribbonStages[0]);
      await page.clock.install();
      await neighbor.hover();
      await page.clock.runFor(850);
      await expect(tooltip).toHaveText(ribbonStages[1]);
      await page.mouse.move(0, 0);
      await expect(first).toBeFocused();
      await expect(tooltip).toHaveText(ribbonStages[0]);
      await first.tap();
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).activeTab)).toBe('activity');
      await expect(tooltip).toBeHidden();
    }, { ...desktopRibbonFixtures(), hasTouch: true });
  });

  for (const theme of themes) test(`desktop stage ribbon keyboard actions / ${theme}`, async t => {
    await withPage(t, 1024, theme, async (page, fixture) => {
      await openTicket(page, 'kon-ribbon'); await ribbonRevealed(page, ribbonStages[10]);
      await terminalGridFits(page);
      await ribbonCard(page, ribbonStages[1]).focus(); await ribbonFrames(page);
      await page.keyboard.press('Enter');
      await page.waitForFunction(stage => {
        const app = Alpine.$data(document.body);
        return app.activeTab === 'activity' && app.activityStage === stage && app.activityRun === 1 && !app.activityLoading;
      }, ribbonStages[1]);
      assert.ok(fixture.artifactReads.some(read => read.stage === ribbonStages[1] && read.run === 1), 'Retry opens the latest transcript, not run zero');
      await ribbonCard(page, ribbonStages[10]).focus(); await ribbonFrames(page);
      await page.keyboard.press('Space');
      await page.waitForFunction(() => Alpine.$data(document.body).activeTab === 'session' && Alpine.$data(document.body).terminalConnected);
      await terminalGridFits(page);
      for (const [name, previous] of [[ribbonStages[11], ribbonStages[10]], [ribbonCostOnly, ribbonRetired]]) {
        const card = ribbonCard(page, name);
        await expect(card).toHaveAttribute('aria-disabled', 'true');
        await ribbonCard(page, previous).focus();
        const layout = await ribbonLayout(page);
        if (name === ribbonCostOnly) {
          await card.evaluate(el => {
            const viewport = el.closest('.stage-ribbon-viewport');
            viewport.scrollLeft += el.getBoundingClientRect().left - viewport.getBoundingClientRect().right - 5;
          });
          await expect(card).not.toBeInViewport();
        }
        const beforeTab = await ribbonViewport(page).evaluate(el => el.scrollLeft);
        await page.keyboard.press('Tab');
        await expect(card).toBeFocused();
        await ribbonRevealed(page, name);
        if (name === ribbonCostOnly) {
          await expect.poll(() => ribbonViewport(page).evaluate(el => el.scrollLeft)).toBeGreaterThan(beforeTab);
        }
        await expect(ribbonTooltip(page)).toBeVisible();
        await expect(ribbonTooltip(page)).toHaveText(name);
        await expect(card).toHaveAccessibleName(new RegExp(`^${name},`));
        assert.deepEqual(await ribbonLayout(page), layout);
        const outline = await card.evaluate(el => ({ width: getComputedStyle(el).outlineWidth, style: getComputedStyle(el).outlineStyle }));
        assert.deepEqual(outline, { width: '2px', style: 'solid' });
        if (name === ribbonCostOnly) await ribbonScreenshot(page, `${theme}-keyboard-focus`);
        const before = { reads: fixture.artifactReads.length, sockets: fixture.sockets.length, inputs: fixture.messages.filter(message => message.type === 'input').length };
        await page.keyboard.press('Enter'); await page.keyboard.press('Space'); await ribbonFrames(page);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).activeTab), 'session');
        assert.deepEqual({ reads: fixture.artifactReads.length, sockets: fixture.sockets.length, inputs: fixture.messages.filter(message => message.type === 'input').length }, before,
          'Unavailable keyboard actions must not fetch output, reconnect or send terminal commands');
      }
      assert.deepEqual(fixture.mutations, []); assert.deepEqual(fixture.enqueued, []);
    }, { ...desktopRibbonFixtures(), sidebar: true });
  });

  test('desktop stage ribbon discloses a short label clipped by the viewport', async t => {
    await withPage(t, 768, 'light', async page => {
      await openTicket(page, 'kon-ribbon');
      await expect(ribbonCard(page, 'plan')).toContainText('$12.34');
      await ribbonBoundary(page, 'start');
      const card = ribbonCard(page, 'plan');
      const name = card.locator('.stage-ribbon-name');
      await name.evaluate(el => {
        const viewport = el.closest('.stage-ribbon-viewport');
        viewport.scrollLeft += el.getBoundingClientRect().left - viewport.getBoundingClientRect().left + 8;
      });
      assert.ok(await name.evaluate(el => el.scrollWidth <= el.clientWidth &&
        el.getBoundingClientRect().left < el.closest('.stage-ribbon-viewport').getBoundingClientRect().left));
      const box = await card.boundingBox();
      await page.mouse.move(box.x + box.width / 2, box.y + box.height - 3);
      await expect(ribbonTooltip(page)).toBeVisible();
      await expect(ribbonTooltip(page)).toHaveText('plan');
    }, { ...compactRibbonFixtures(), sidebar: true });
  });

  test('desktop stage ribbon tooltip dismisses on Escape, when its stage scrolls out of view, or when the ticket changes', async t => {
    const options = desktopRibbonFixtures();
    options.records.push(ticket('kon-other', 'Other ticket', { stages: ['plan'], stage: 'plan' }));
    await withPage(t, 1024, 'dark', async page => {
      const tooltip = ribbonTooltip(page);
      const first = ribbonCard(page, ribbonStages[0]);
      const openAtStart = async () => {
        await openTicket(page, 'kon-ribbon');
        await ribbonRevealed(page, ribbonStages[10]);
        await ribbonBoundary(page, 'start');
      };
      await openAtStart();
      await first.hover();
      await expect(tooltip).toBeHidden();
      await expect(tooltip).toBeVisible();
      await page.keyboard.down('Escape');
      await expect(tooltip).toBeHidden();
      await page.keyboard.down('Escape');
      await expect(first).toBeVisible();
      for (const width of [767, 1024]) {
        await page.setViewportSize({ width, height: 900 });
        await page.waitForFunction(mobile => Alpine.$data(document.body).isMobile === mobile, width === 767);
        await page.keyboard.down('Escape');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket?.id), 'kon-ribbon');
      }
      await page.keyboard.up('Escape');
      await ribbonFrames(page);
      await expect(tooltip).toBeHidden();
      await page.keyboard.press('Escape');
      await expect(first).toHaveCount(0);

      await openAtStart();
      await first.hover();
      await expect(tooltip).toBeVisible();
      await tooltip.hover();
      await ribbonViewport(page).evaluate(el => { el.scrollLeft = el.scrollWidth; });
      await expect(tooltip).toBeHidden();
      await ribbonBoundary(page, 'start');

      for (const visible of [false, true]) {
        await first.hover();
        if (visible) await expect(tooltip).toBeVisible();
        else await expect(tooltip).toBeHidden();
        await openTicket(page, 'kon-other');
        await page.waitForTimeout(900);
        await expect(tooltip).toBeHidden();
        await expect(tooltip).toBeEmpty();
        if (!visible) await openAtStart();
      }
    }, { ...options, sidebar: true });
  });

  for (const manualBrowse of [false, true]) test(`desktop stage ribbon initial reveal waits for hydrated detail / manual browsing ${manualBrowse}`, async t => {
    await withPage(t, 1024, 'dark', async (page, fixture) => {
      const held = fixture.holdDetail('primary', 'kon-ribbon');
      await page.evaluate(() => { location.hash = '#/t/kon-ribbon'; });
      await held.started;
      await visible(ribbonViewport(page)); await ribbonFrames(page);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).detailLoading), true);
      assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 0, 'A thin list must not consume the initial reveal');
      const before = await page.evaluate(() => {
        window.__ribbonFocus = document.activeElement;
        return { y: window.scrollY, ancestors: [...document.querySelectorAll('.stage-ribbon, .stage-ribbon-stages')].map(el => el.scrollTop) };
      });
      if (manualBrowse) {
        await ribbonViewport(page).evaluate(el => {
          el.dispatchEvent(new WheelEvent('wheel', { deltaX: 80, bubbles: true }));
          el.scrollLeft = 80;
        });
        await ribbonFrames(page);
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 80);
      }
      const full = structuredClone(fixture.records.get('primary/kon-ribbon'));
      full.stage = ribbonRetired;
      held.release({ value: full }); await held.done; await ready(page); await ribbonFrames(page);
      if (manualBrowse) {
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 80, 'A corrected list stage must not restart a cancelled opening reveal');
      } else {
        await ribbonRevealed(page, ribbonRetired);
        assert.ok(await ribbonViewport(page).evaluate(el => el.scrollLeft) > 0);
      }
      assert.deepEqual(await page.evaluate(() => ({ y: window.scrollY,
        ancestors: [...document.querySelectorAll('.stage-ribbon, .stage-ribbon-stages')].map(el => el.scrollTop) })), before);
      assert.equal(await page.evaluate(() => document.activeElement === window.__ribbonFocus), true, 'Automatic reveal does not move focus');
      if (manualBrowse) {
        await page.evaluate(stage => { Alpine.$data(document.body).selectedTicket.stage = stage; }, ribbonCostOnly);
        await ribbonRevealed(page, ribbonCostOnly);
      }
      assert.deepEqual(fixture.mutations, []);
    }, desktopRibbonFixtures());
  });

  test('desktop stage ribbon same-stage snapshots ticks and resizes preserve manual browsing', { timeout: 60000 }, async t => {
    await withPage(t, 1024, 'light', async (page, fixture) => {
      await openTicket(page, 'kon-ribbon'); await ribbonRevealed(page, ribbonStages[10]);
      const viewport = ribbonViewport(page);
      assert.ok(await viewport.evaluate(el => el.scrollWidth > el.clientWidth), 'The ribbon must overflow');
      await expect(viewport).toHaveCSS('scrollbar-width', 'none');
      await expect(viewport).toHaveCSS('overflow-x', 'auto');
      await ribbonBoundary(page, 'start');
      await ribbonViewport(page).evaluate(el => {
        el.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }));
        el.scrollLeft = 80;
      });
      await ribbonFrames(page);
      const manual = await ribbonViewport(page).evaluate(el => el.scrollLeft);
      assert.equal(manual, 80);
      const record = fixture.records.get('primary/kon-ribbon');
      for (let i = 0; i < 3; i++) {
        record.attempt = i;
        await page.evaluate(record => {
          const app = Alpine.$data(document.body);
          app.now += 1000;
          window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record));
        }, record);
        await ribbonFrames(page);
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), manual, 'Same-stage updates and elapsed ticks must not recenter');
      }
      await page.evaluate(() => {
        const app = Alpine.$data(document.body);
        app.ticketCost = { ...app.ticketCost, cost_usd: '24.68' };
      });
      await ribbonFrames(page);
      assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), manual, 'Cost updates must not reveal again');
      const detailRead = fixture.holdDetail('primary', 'kon-ribbon');
      await page.evaluate(() => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('open')));
      await detailRead.started;
      await settleRead(page, detailRead);
      await ribbonFrames(page);
      assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), manual, 'Same-stage detail hydration must not reveal again');
      for (const width of [768, 1280, 1920, 1024]) {
        await page.setViewportSize({ width, height: 900 }); await ribbonFrames(page);
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), manual, 'Resize preserves manual browsing');
        await ribbonGeometry(page);
      }
      for (let i = 0; i < 2; i++) {
        await page.getByRole('button', { name: /^(Show|Hide) sidebar$/ }).filter({ visible: true }).click();
        await ribbonFrames(page);
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), manual, 'Sidebar layout preserves manual browsing');
      }
      record.stage = ribbonStages[11];
      await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('ticket_updated', record)), record);
      await ribbonRevealed(page, ribbonStages[11]);
      assert.ok(await ribbonViewport(page).evaluate(el => el.scrollLeft) > 0, 'Actual stage transitions reveal the new stage');
      assert.deepEqual(fixture.mutations, []);
    }, desktopRibbonFixtures());
  });

  test('desktop stage ribbon user input cancels queued transition reveals', async t => {
    await withPage(t, 1024, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-ribbon'); await ribbonRevealed(page, ribbonStages[10]);
      await ribbonBoundary(page, 'start');
      for (const [i, type] of ['pointerdown', 'wheel', 'touchstart', 'keydown'].entries()) {
        // Dispatch input before Alpine's watcher runs to test cancellation without a touch device.
        await page.evaluate(({ type, stage }) => {
          Alpine.$data(document.body).selectedTicket.stage = stage;
          const viewport = document.querySelector('.stage-ribbon-viewport');
          const event = type === 'keydown' ? new KeyboardEvent(type, { key: 'ArrowLeft', bubbles: true })
            : type === 'pointerdown' ? new PointerEvent(type, { bubbles: true })
            : type === 'wheel' ? new WheelEvent(type, { deltaX: -100, bubbles: true })
            : new Event(type, { bubbles: true });
          viewport.dispatchEvent(event);
        }, { type, stage: ribbonStages[i % 2 ? 10 : 11] });
        await ribbonFrames(page);
        assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 0, `${type} cancels queued reveal`);
      }
      await page.evaluate(stage => { Alpine.$data(document.body).selectedTicket.stage = stage; }, ribbonRetired);
      await ribbonRevealed(page, ribbonRetired);
      assert.deepEqual(fixture.mutations, []);
    }, desktopRibbonFixtures());
  });

  test('desktop stage ribbon rapid switches close reopen breakpoint and missing graph target', { timeout: 60000 }, async t => {
    const options = desktopRibbonFixtures();
    const graph = ticket('kon-ribbon-graph', 'Graph ends outside the ribbon', { status: 'paused', stage: 'stop',
      graph_definition: { version: 2, entry: 'code', nodes: [{ id: 'code', type: 'agent', template: 'implement' }, { id: 'stop', type: 'end', status: 'paused' }], edges: [] },
      graph_execution: { execution_id: 'exec', revision: 2, current_node: 'stop', visit_id: 'exec.1', visit: 1 },
      history: [{ stage: 'code', run: 0, node_visit_id: 'exec.1', started_at: stamp, completed_at: stamp, exit_code: 0 }] });
    options.records.push(graph);
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const held = fixture.holdDetail('primary', 'kon-ribbon');
      await page.evaluate(() => { location.hash = '#/t/kon-ribbon'; }); await held.started;
      await page.evaluate(() => { location.hash = '#/t/kon-ribbon-graph'; });
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket?.id)).toBe(graph.id);
      held.release(); await held.done; await ready(page); await ribbonFrames(page);
      await expect(ribbonViewport(page).locator('.stage-ribbon-card')).toHaveCount(1);
      await expect(ribbonCard(page, 'code')).toBeVisible();
      assert.equal(await ribbonCard(page, 'stop').count(), 0, 'Graph end nodes are not executable ribbon targets');
      assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 0);
      await expect(desktopRibbon(page).getByRole('button', { name: 'Earlier stages', exact: true })).toBeHidden();
      await expect(desktopRibbon(page).getByRole('button', { name: 'Later stages', exact: true })).toBeHidden();
      await openTicket(page, 'kon-ribbon'); await ribbonRevealed(page, ribbonStages[10]);
      await ribbonBoundary(page, 'start');
      await page.evaluate(stage => {
        Alpine.$data(document.body).selectedTicket.stage = stage;
        location.hash = '#/';
      }, ribbonStages[11]);
      await page.waitForFunction(() => !Alpine.$data(document.body).selectedTicket); await ready(page);
      await openTicket(page, 'kon-ribbon'); await ribbonRevealed(page, ribbonStages[10]);
      await page.setViewportSize({ width: 767, height: 900 });
      await expect(page.locator('.stage-ribbon')).toBeHidden();
      await page.setViewportSize({ width: 768, height: 900 }); await ribbonFrames(page);
      await ribbonGeometry(page);
      await openTicket(page, graph.id); await ribbonFrames(page);
      assert.equal(await ribbonViewport(page).evaluate(el => el.scrollLeft), 0, 'Old reveal work must not leak into another ticket');
      assert.deepEqual(fixture.mutations, []);
    }, options);
  });
});

test('small phone review tile, group fold and first row accept taps without scrolling', async t => {
  await withPage(t, 320, 'dark', async (page, fixture) => {
    await expect(phoneRow(page, 'kon-attention')).toHaveCount(0);
    await tapPhoneFold(page, phoneTile(page, 'human_review'));
    await expect(page).toHaveURL(/#\/column\/human_review$/);
    await expect(phoneColumnSearch(page)).toBeVisible();
    const group = phoneGroup(page, /^Today\b/);
    const row = phoneRow(page, 'kon-attention');
    await expect(group).toHaveAttribute('aria-expanded', 'true');
    await tapPhoneFold(page, group, 0.97);
    await expect(group).toHaveAttribute('aria-expanded', 'false');
    await expect(row).toBeHidden();
    await tapPhoneFold(page, group, 0.03);
    await expect(group).toHaveAttribute('aria-expanded', 'true');
    // Expanding the group adds its window to the board query. Tap the row after
    // that read, which can otherwise re-render the list during the tap.
    await page.waitForFunction(() => !Alpine.$data(document.body).boardQueryDirty);
    assert.equal(await phoneList(page).evaluate(el => el.scrollTop), 0);
    await tapPhoneFold(page, row);
    await expect(page).toHaveURL(/#\/t\/kon-attention$/);
    await expect(mobileDetail(page).locator('.mobile-ticket-title')).toHaveText('First attention ticket');
    await expect(loadingStatus(page)).toBeHidden();
    assert.deepEqual(fixture.mutations, []);
  }, { height: 568, hasTouch: true, onlyRecords: true, beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)),
    records: [ticket('kon-attention', 'First attention ticket', { status: 'human_review', finished_at: stamp })] });
});

test('phone home keeps the waiting row and Reply above the fold', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    const list = phoneList(page);
    const reply = list.locator('[data-mobile-section=input]').getByRole('button', { name: 'Reply', exact: true });
    await expect(reply).toBeInViewport({ ratio: 1 });
    await expect(reply).toBeEnabled();
    await phoneFoldPoint(reply);
    assert.equal(await list.evaluate(el => el.scrollTop), 0);
    const path = `/api/tickets/${iosPwa.running}`;
    const hydrated = ['chain', 'changes'].map(resource => page.waitForResponse(base + `${path}/${resource}`));
    await tapPhoneFold(page, phoneRow(page, iosPwa.running));
    await expect(page).toHaveURL(new RegExp(`#/t/${iosPwa.running}$`));
    await Promise.all(hydrated.map(async pending => (await pending).finished()));
    await expect(mobileDetail(page).getByRole('button', { name: 'Ticket', exact: true })).toHaveAttribute('aria-pressed', 'true');
    assert.deepEqual(fixture.sockets, [], 'Opening a live row does not attach a terminal');
    assert.deepEqual(fixture.mutations, []);
  }, { ...iosPwaOptions(new Date(stamp)), height: 844, hasTouch: true,
    beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)) });
});

function activityCommand(pane, name) {
  const button = { name };
  const row = pane.locator('.activity-call').filter({ has: pane.page().getByRole('button', button) });
  return { row, chain: row.getByRole('button', button), capture: row.getByRole('button', { name: 'Captured input and result', exact: true }) };
}

for (const width of [320, 1280]) for (const epic of [false, true]) {
  test(`structured Activity shows steps and separate captures in the ${epic ? 'supervisor' : 'ticket'} pane at ${width}px`, async t => {
    await withPage(t, width, 'dark', async page => {
      if (epic) {
        await routeTo(page, '#/e/' + supervisorID);
        await page.getByRole('button', { name: /^activity$/i }).click();
      } else {
        await openTicket(page, 'kon-done');
        if (width < 768) await phoneOutputView(page, 'Activity');
        else await page.getByRole('button', { name: 'Activity', exact: true }).click();
      }
      const pane = page.locator(epic ? (width < 768 ? '#epic-activity-scroll-mobile' : '#epic-activity-scroll') : '#activity-scroll');
      const steps = pane.locator('.activity-step[data-activity-row]');
      const opening = steps.filter({ has: page.getByText('Opening commands', { exact: true }).filter({ visible: true }) });
      const checks = steps.filter({ hasText: 'Checking files before running' });
      const tests = steps.filter({ hasText: 'The missing file is optional.' });
      const openingToggle = opening.locator('.activity-step-toggle');
      const checksToggle = checks.locator('.activity-step-toggle');
      const testsToggle = tests.locator('.activity-step-toggle');
      const group = checks.getByRole('button', { name: '3 reads', exact: true });
      const failed = activityCommand(checks, /\bread\b.*\bmissing\.go\b/i);
      const bash = activityCommand(tests, /\bgo test \.\/\.\.\./);
      await expect(steps).toHaveCount(3);
      await expect(openingToggle).toContainText('1 command');
      await expect(openingToggle).toContainText('git diff');
      await expect(openingToggle).toHaveAttribute('aria-expanded', 'false');
      await expect(checks.locator('code')).toHaveText('go test < ./seed');
      await expect(checksToggle).toContainText('4 commands');
      await expect(checksToggle).toContainText(/\bread\b/i);
      await expect(checksToggle).toContainText('45s');
      await expect(checksToggle).toContainText('1 failed');
      await expect(checksToggle).toHaveAttribute('aria-expanded', 'true');
      await expect(testsToggle).toHaveAttribute('aria-expanded', String(epic));
      const running = testsToggle.getByText('running', { exact: true });
      if (epic) await expect(running).toBeVisible();
      else await expect(running).toBeHidden();
      await expect(group).toHaveAttribute('aria-expanded', 'false');
      await expect(failed.chain).toHaveAccessibleName(/10:00:00.*read.*missing\.go.*failed/i);
      await expect(failed.chain).toHaveAttribute('aria-expanded', 'true');
      await expect(failed.capture).toBeVisible();
      await expect(pane.locator('.activity-capture')).toHaveCount(0);

      const expandAll = pane.getByRole('button', { name: 'Expand all', exact: true });
      const collapseAll = pane.getByRole('button', { name: 'Collapse all', exact: true });
      await expandAll.click();
      await expect(pane.locator('.activity-step-toggle[aria-expanded="true"]')).toHaveCount(3);
      await collapseAll.click();
      await expect(pane.locator('.activity-step-toggle[aria-expanded="false"]')).toHaveCount(3);
      await expect(pane.locator('.activity-call:visible')).toHaveCount(0);
      await expect(checks.locator('code')).toBeVisible();
      await expect(tests.getByText('The missing file is optional.', { exact: true })).toBeVisible();
      await expandAll.click();

      const git = activityCommand(opening, /\bgit diff --stat\b/);
      await expect(git.chain).toHaveAttribute('aria-expanded', 'false');
      await expect(git.capture).toBeHidden();
      await git.chain.click();
      await expect(git.chain).toHaveAttribute('aria-expanded', 'true');
      for (const marker of ['$', '&&', '||', ';']) {
        await expect(git.row.getByText(marker, { exact: true })).toHaveCount(1);
      }
      await expect(git.row).toContainText('left && middle || end; still quoted');
      await expect(git.row).toContainText('$(printf nested; printf shell)');
      await expect(git.capture).toBeVisible();
      await expect(git.row.locator('.activity-capture')).toHaveCount(0);
      await git.chain.click();

      await failed.capture.click();
      await expect(failed.row.getByText('File does not exist.', { exact: true })).toBeVisible();
      await failed.capture.click();
      await expect(failed.row.locator('.activity-capture')).toBeHidden();
      await expect(failed.chain).toHaveAttribute('aria-expanded', 'true');

      await group.focus();
      await page.keyboard.press('Enter');
      await expect(group).toHaveAttribute('aria-expanded', 'true');
      const read = activityCommand(checks, /\bread\b.*\bmain\.go\b/i);
      await page.keyboard.press('Tab');
      await expect(read.chain).toBeFocused();
      assert.equal(await read.chain.evaluate(el => getComputedStyle(el).outlineStyle), 'solid');
      await page.keyboard.press('Enter');
      await expect(read.chain).toHaveAttribute('aria-expanded', 'true');
      await expect(read.row.locator('.activity-capture')).toHaveCount(0);
      await page.keyboard.press('Tab');
      await expect(read.capture).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(read.row.getByText('/fixtures/src/main.go', { exact: true })).toBeVisible();

      const legacy = activityCommand(tests, /\bwrite\b.*\bold\.txt\b/i);
      const image = activityCommand(tests, /\bread\b.*\bimage\.go\b/i);
      const optional = activityCommand(tests, /\bedit\b.*\boptional\.go\b/i);
      await expect(legacy.chain).toBeVisible();
      await expect(image.chain).toBeVisible();
      await expect(optional.chain).toBeVisible();
      if (epic) await expect(optional.chain).toHaveAccessibleName(/\brunning\b/i);
      else await expect(optional.chain).not.toHaveAccessibleName(/\brunning\b/i);
      const terminalLabels = /Succeeded|Outcome unknown|No result recorded/i;
      await expect(pane.getByRole('button', { name: terminalLabels })).toHaveCount(0);
      await expect(pane.getByText(/^(Succeeded|Outcome unknown|No result recorded)$/i)).toHaveCount(0);
      await expect(bash.chain).toHaveAccessibleName(/10:00:45.*go test \.\/\.\.\./);
      await expect(bash.chain).not.toHaveAccessibleName(/\bbash\b/i);
      await bash.chain.click();
      await expect(bash.row.locator('.activity-capture')).toHaveCount(0);
      await bash.capture.click();
      await expect(bash.row.getByText('Input (clipped)', { exact: true })).toBeVisible();
      await expect(bash.row.getByText('Result (clipped)', { exact: true })).toBeVisible();
      await expect(bash.row.getByText('PASS', { exact: true })).toBeVisible();
      await expect(bash.row.getByText('300 lines of output', { exact: true })).toBeVisible();
      assert.equal(await bash.row.locator('pre').first().textContent(), mixedActivityEvents().find(event => event.id === 'shell').input);
      await legacy.chain.click();
      await legacy.capture.click();
      await expect(legacy.row.getByText('Argument preview', { exact: true })).toBeVisible();
      await image.chain.click();
      await image.capture.click();
      await expect(image.row.getByText('No text in the recorded result.', { exact: true })).toBeVisible();
      assert.ok(await pane.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
      await noPageOverflow(page);
    }, { artifacts: { [`${epic ? supervisorID + '/code/0' : 'kon-done/code/1'}`]: mixedActivityEvents() } });
  });
}

test('loading earlier Activity extends an open read group without moving the visible row', async t => {
  const events = [...Array.from({ length: 8 }, (_, i) => activityRead(`file-${i}`)),
    ...Array.from({ length: 197 }, (_, i) => ({ kind: 'text', text: `After the reads ${i}` }))];
  await withPage(t, 320, 'dark', async page => {
    await openTicket(page, 'kon-done');
    await phoneOutputView(page, 'Activity');
    const pane = page.locator('#activity-scroll');
    const follow = page.getByRole('button', { name: /follow/i });
    await follow.click();
    await expect(follow).toHaveAttribute('aria-pressed', 'false');
    const opening = pane.locator('.activity-step').filter({ has: page.getByText('Opening commands', { exact: true }).filter({ visible: true }) });
    await opening.locator('.activity-step-toggle').click();
    const group = opening.getByRole('button', { name: '8 reads 5 not yet shown', exact: true });
    await group.click();
    await expect(group).toHaveAttribute('aria-expanded', 'true');
    await expect(pane.locator('.activity-call-grouped')).toHaveCount(3);
    const anchor = pane.getByRole('button', { name: /\bread\b.*\bfile-5\.go\b/i });
    await anchor.focus();
    await anchor.evaluate(el => { const scroller = el.closest('#activity-scroll'); scroller.scrollTop += el.getBoundingClientRect().top - scroller.getBoundingClientRect().top; });
    const offset = locator => locator.evaluate(el => el.getBoundingClientRect().top - el.closest('#activity-scroll').getBoundingClientRect().top);
    const before = await offset(anchor);
    await pane.getByRole('button', { name: /load earlier events \(5 hidden\)/ }).evaluate(el => el.click());
    await expect(pane.locator('.activity-call-grouped')).toHaveCount(8);
    await expect(pane.getByRole('button', { name: '8 reads', exact: true })).toHaveAttribute('aria-expanded', 'true');
    await expect(anchor).toBeFocused();
    await expect.poll(async () => Math.abs(await offset(anchor) - before)).toBeLessThan(2);
  }, { artifacts: { 'kon-done/code/1': events } });
});

test('removing the Activity pager restores focus to visible prose instead of an offscreen tool', async t => {
  const events = Array.from({ length: 205 }, (_, i) => i === 5 ? activityRead('offscreen', 'error') : { kind: 'text', text: `Prose ${i}` });
  await withPage(t, 320, 'dark', async page => {
    await openTicket(page, 'kon-done');
    await phoneOutputView(page, 'Activity');
    const pane = page.locator('#activity-scroll');
    await page.getByRole('button', { name: /follow/i }).click();
    const anchor = pane.locator('.activity-step[data-activity-row]').filter({ has: page.getByText('Prose 100', { exact: true }) });
    await expect(anchor.locator('.activity-step-toggle')).toHaveCount(0);
    const pager = pane.getByRole('button', { name: 'load earlier events (5 hidden)' });
    await anchor.evaluate(el => {
      const scroll = el.closest('#activity-scroll');
      scroll.scrollTop += el.getBoundingClientRect().top - scroll.getBoundingClientRect().top + 1;
    });
    await pager.evaluate(el => { el.focus({ preventScroll: true }); el.click(); });
    await expect(pager).toHaveCount(0);
    await expect(anchor).toBeFocused();
    await expect(anchor).toBeInViewport();
    const offscreen = pane.getByRole('button', { name: /\bread\b.*\boffscreen\.go\b/i });
    await expect(offscreen).toBeVisible();
    await expect(offscreen).not.toBeInViewport();
  }, { artifacts: { 'kon-done/code/1': events } });
});

for (const openMember of [false, true]) test(`live Activity groups reads after a result-only poll (open member: ${openMember})`, async t => {
  const events = [activityRead('first'), activityRead('second'), activityRead('third', ''), { kind: 'text', text: 'Read batch complete.' }];
  const settledThird = { ...activityRead('third'), result: 'Captured third file.' };
  const endpoint = '/api/tickets/kon-live/activity';
  await withPage(t, 320, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-live');
    const initial = fixture.holdRead(endpoint);
    const changed = fixture.holdRead(endpoint);
    const unchanged = fixture.holdRead(endpoint);
    await phoneOutputView(page, 'Activity');
    await initial.started;
    initial.release({ headers: { ETag: '"pending"' } });
    const nextPoll = page.waitForRequest(request => new URL(request.url()).pathname === endpoint);
    const pane = page.locator('#activity-scroll');
    const opening = pane.locator('.activity-step').filter({ has: page.getByText('Opening commands', { exact: true }).filter({ visible: true }) });
    const toggle = opening.locator('.activity-step-toggle');
    const follow = page.getByRole('button', { name: /follow/i });
    await follow.click();
    await expect(follow).toHaveAttribute('aria-pressed', 'false');
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await toggle.click();
    const third = activityCommand(opening, /\bread\b.*\bthird\.go\b/i);
    await expect(pane.getByText('Read batch complete.', { exact: true })).toBeVisible();
    await expect(third.chain).toHaveAccessibleName(/\brunning\b/i);
    await third.chain.focus();
    if (openMember) {
      await page.keyboard.press('Enter');
      await expect(third.row.locator('.activity-capture')).toHaveCount(0);
      await third.capture.click();
      await expect(third.row.locator('.activity-capture')).toBeVisible();
      await third.chain.focus();
    }
    assert.equal(new URL((await nextPoll).url()).searchParams.get('after'), '2');
    const revalidation = page.waitForRequest(request => new URL(request.url()).pathname === endpoint);
    changed.release({ headers: { ETag: '"settled"' }, value: { live: true, source: 'events', offset: 2,
      tape: { events: [settledThird, events[3]] } } });
    const group = opening.getByRole('button', { name: '3 reads', exact: true });
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    if (openMember) {
      await expect(third.chain).toBeFocused();
      await expect(third.chain).toHaveAttribute('aria-expanded', 'true');
      await expect(third.row.getByText('Captured third file.')).toBeVisible();
    } else {
      await expect(group).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(third.chain).toBeVisible();
      await expect(third.chain).toHaveAttribute('aria-expanded', 'false');
    }
    await expect(third.chain).not.toHaveAccessibleName(/\brunning\b|\bSucceeded\b/i);
    const request = await revalidation;
    assert.equal(new URL(request.url()).searchParams.get('after'), '4');
    assert.equal(await request.headerValue('If-None-Match'), '"settled"');
    unchanged.release({ status: 304 });
    await unchanged.done;
    await expect(group).toHaveAttribute('aria-expanded', 'true');
    await expect(openMember ? third.chain : group).toBeFocused();
    await expect(pane.getByText('Read batch complete.', { exact: true })).toHaveCount(1);
    if (openMember) {
      await page.keyboard.press('Enter');
      await expect(third.chain).toHaveAttribute('aria-expanded', 'false');
      await expect(third.row.locator('.activity-capture')).toBeHidden();
      await expect(group).toHaveAttribute('aria-expanded', 'true');
    }
  }, { artifacts: { 'kon-live/code/0': events } });
});

test('phone Activity gets half the viewport with long ticket metadata', async t => {
  const repeated = 'a-long-reference-'.repeat(14);
  await withPage(t, 390, 'dark', async page => {
    const detail = mobileDetail(page);
    await detailPanel(page, 'Output');
    await phoneOutputView(page, 'Activity');
    const transcript = detail.locator('[data-detail-scroll="activity"]');
    await expect(transcript).toBeVisible();
    const frame = await detail.boundingBox();
    assert.ok((await transcript.boundingBox()).height >= frame.height / 2);
    const panel = detail.getByRole('button', { name: 'Notes', exact: true });
    await panel.tap();
    await expect(panel).toHaveAttribute('aria-pressed', 'true');
    await noPageOverflow(page);
  }, { height: 844, hasTouch: true, hash: '#/t/kon-live', records: [
    ticket('kon-live', 'Run ' + repeated, { status: 'in_progress', stage: 'code', execution_active: true,
      path: '/fixtures/' + repeated, branch: repeated, agent: repeated }),
  ] });
});

test('Today desktop filters the snapshot and rewrites only on request', async t => {
  const write = deferred();
  await withPage(t, 1440, 'dark', async (page, fixture) => {
    const today = page.getByRole('region', { name: 'Today', exact: true });
    const nav = page.locator('[data-assistant-sidebar]').getByRole('button', { name: 'Today', exact: true });
    const sidebar = page.getByRole('button', { name: 'Show sidebar' });
    if (await sidebar.isVisible()) await sidebar.click();
    await expect(nav).not.toHaveAttribute('aria-current', 'page');
    await nav.click();
    await page.waitForURL('**/#/today');
    await expect(today.getByRole('heading', { name: '4 tickets need your attention.' })).toBeVisible();
    await expect(today.getByRole('heading', { name: 'Shape of the day' })).toBeVisible();
    await expect(today.getByText('$6.15', { exact: true })).toBeVisible();
    await expect(today.locator('.today-row')).toHaveCount(5);
    assert.equal(fixture.requests.filter(s => s === 'POST /api/today/briefing').length, 0);
    fixture.behavior.todayRewriteWait = write.promise;
    try {
      await today.getByRole('button', { name: 'Write briefing' }).click();
      await expect(today.getByRole('button', { name: 'Writing…' })).toBeDisabled();
      write.resolve();
      await expect(today.getByRole('heading', { name: 'Four tickets shipped today.' })).toBeVisible();
      await expect(today.getByText('Written 16:07')).toBeVisible();
    } finally { write.resolve(); }
    await today.getByRole('combobox', { name: 'Project' }).selectOption('Fixture repository');
    await expect(today.locator('[data-kind="shipped"] .today-figure')).toHaveText('2');
    await expect(today.getByRole('button', { name: 'Write briefing' })).toBeVisible();
    await today.locator('[data-kind="shipped"]').getByRole('button', { name: 'Show on Board' }).click();
    await page.waitForURL(url => url.hash === '#/' && url.searchParams.has('filters'));
    const filters = new URL(page.url()).searchParams.get('filters');
    assert.match(filters, /project:="Fixture repository"/);
    assert.match(filters, /is:shipped-today/);
    await noPageOverflow(page);
  });
});

test('Today mobile keeps the Tickets badge and passes briefing context to Assistant', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    const today = page.getByRole('region', { name: 'Today', exact: true });
    const badge = phoneDestination(page, 'Tickets').locator('.mobile-nav-badge');
    await expect(badge).toHaveText('1');
    await phoneDestination(page, 'Today').tap();
    await expect(phoneDestination(page, 'Today')).toHaveAttribute('aria-current', 'page');
    await expect(today.getByRole('heading', { name: 'Four tickets shipped today.' })).toBeVisible();
    await expect(today.getByRole('heading', { name: 'Waiting on you' })).toBeVisible();
    await expect(today.getByRole('heading', { name: 'Shape of the day' })).toBeHidden();
    await expect(badge).toHaveText('1');
    await noPageOverflow(page);
    await today.getByRole('button', { name: 'Ask a follow-up' }).tap();
    await page.waitForURL('**/#/assistant');
    assert.equal(fixture.mutations.filter(m => m.path.endsWith('/messages')).length, 0);
    const composer = page.getByLabel('Message the assistant', { exact: true });
    await composer.fill('What needs my attention?');
    await assistantPage(page).getByRole('button', { name: 'Send', exact: true }).click();
    await expect.poll(() => fixture.mutations.find(m => m.path.endsWith('/messages'))?.body.context).toContain('Four tickets shipped today.');
    await page.goBack();
    await expect(today).toBeVisible();
    await today.locator('[data-kind="waiting"]').getByRole('button', { name: 'Show in Tickets' }).tap();
    await expect(phoneSearch(page)).toHaveValue('is:waiting');
  }, { todayBriefing: true, height: 844, hasTouch: true, records: [ticket('kon-awaiting', 'Waiting fixture', {
    status: 'in_progress', waiting_for_input: true, execution_active: true,
  })] });
});

describe('phone ticket navigation and recovery', () => {
  test('phone tabs share global Needs input and use page history', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await expect(phoneNav(page).getByRole('button')).toHaveCount(5);
      for (const [i, name] of ['Today', 'Tickets', 'Assistant', 'Automations', 'More'].entries()) {
        await expect(phoneNav(page).getByRole('button').nth(i)).toHaveAccessibleName(name);
      }
      const badge = phoneDestination(page, 'Tickets').locator('.mobile-nav-badge');
      await expect(badge).toHaveText('1');
      await phoneSearch(page).fill('does-not-match-a-ticket');
      await expect(badge).toHaveText('1');
      await phoneDestination(page, 'Assistant').click();
      await page.waitForURL('**/#/assistant');
      await expect(assistantPage(page)).toBeVisible();
      await expect(badge).toHaveText('1');
      await phoneDestination(page, 'Automations').click();
      await page.waitForURL('**/#/automations');
      await expect(phoneDestination(page, 'Automations')).toHaveAttribute('aria-current', 'page');
      await page.goBack();
      await expect(assistantPage(page)).toBeVisible();
      await expect(phoneDestination(page, 'Assistant')).toHaveAttribute('aria-current', 'page');
      await page.goForward();
      await expect(phoneDestination(page, 'Automations')).toHaveAttribute('aria-current', 'page');
      const more = phoneDestination(page, 'More');
      await more.click();
      for (const [label, hash] of [['Stats', '#/stats'], ['Archive', '#/archive'], ['Settings', '#/settings/general']]) {
        await page.locator('.mobile-more-page').getByRole('button', { name: new RegExp('^' + label) }).click();
        await page.waitForURL(url => url.hash === hash);
        await expect(more).toHaveAttribute('aria-current', 'page');
        await more.click();
      }
      await phoneDestination(page, 'Tickets').click();
      await page.waitForURL('**/#/');
      await expect(phoneDestination(page, 'Tickets')).toHaveAttribute('aria-current', 'page');
      await expect(phoneSearch(page)).toBeVisible();
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-waiting', 'Waiting for agent input', { status: 'in_progress', execution_active: true, waiting_for_input: true })] });
  });

  test('assistant phone tab respects dirty Settings and resumes the guarded route', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await routeTo(page, '#/settings/environment');
      const variable = page.getByRole('textbox', { name: 'FIXTURE_MODE value', exact: true });
      await variable.fill('retain-unsaved-value');
      const guard = page.getByRole('dialog', { name: 'Leave settings?' });
      await phoneDestination(page, 'Assistant').click();
      await expect(guard).toBeVisible();
      await expect(assistantPage(page)).toHaveCount(0);
      await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
      await expect(variable).toHaveValue('retain-unsaved-value');
      await phoneDestination(page, 'Assistant').click();
      await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
      await expect(assistantPage(page)).toBeVisible();
      await page.waitForURL('**/#/assistant');
      assert.equal(settingsWrites(fixture).length, 0);
    }, { rawConfig: settingsRaw });
  });

  test('phone board retains its filtered snapshot after refresh fails and Retry replaces it', async t => {
    await withPage(t, 390, 'light', async (page, fixture) => {
      await selectPhoneStatus(page, 'open');
      const titles = phoneRowTitles(page);
      await expect(titles.filter({ hasText: 'Primary draft' })).toBeVisible();
      fixture.records.get('primary/kon-draft').title = 'Updated primary draft';
      const primaryFailure = page.getByText('Could not refresh the board.', { exact: true });
      const loadedAt = await page.evaluate(value => new Date(value).toLocaleString(), stamp);
      const stale = page.getByText('Showing results from ' + loadedAt, { exact: true });
      const retry = page.getByRole('button', { name: 'Retry', exact: true });
      const requests = () => fixture.boardQueries.length;
      const before = requests();
      const failed = fixture.holdSnapshot();
      await refreshPhoneTickets(page);
      await expect.poll(() => failed.claimed).toBe(true);
      await expect(page.getByText('Refreshing tickets…', { exact: true })).toBeVisible();
      await phoneFilterButton(page).click();
      await expect(phoneRefreshButton(page)).toBeDisabled();
      await closeCaptureSheet(page);
      await settleRead(page, failed, { failure: 'http', error: 'Fixture board snapshot unavailable' });
      await expect(primaryFailure).toBeVisible();
      await expect(stale).toBeVisible();
      await expect(phoneCount(page)).toHaveText('3 matches at last refresh');
      await expect(titles.filter({ hasText: /^Primary draft$/ })).toBeVisible();
      await expect(titles.filter({ hasText: 'Updated primary draft' })).toHaveCount(0);
      assert.equal(requests(), before + 1, 'No automatic retry after failure');
      const recovered = fixture.holdSnapshot();
      await retry.click();
      await expect.poll(() => recovered.claimed).toBe(true);
      await expect(retry).toBeDisabled();
      assert.equal(fixture.boardQueries.at(-1).retry, true);
      await settleRead(page, recovered);
      await expect(stale).toBeHidden();
      await expect(retry).toBeHidden();
      await expect(titles.filter({ hasText: 'Updated primary draft' })).toBeVisible();
      await expect(phoneFilterSummary(page)).toContainText('Open');
      assert.equal(requests(), before + 2);
      assert.deepEqual(fixture.mutations, []);
    }, { beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)) });
  });

  test('phone scrolls many folder errors without losing Retry, ticket rows or navigation', async t => {
    const unavailable = Array.from({ length: 16 }, (_, i) => ({
      id: `unavailable-${i}`, path: `/fixtures/${'long-folder-name-'.repeat(9)}${i}`, available: false, error: 'Fixture folder unavailable',
    }));
    await withPage(t, 320, 'light', async (page, fixture) => {
      const retry = page.getByRole('button', { name: 'Retry', exact: true });
      const status = page.getByRole('status', { name: 'Ticket refresh status' });
      const row = phoneRows(page).filter({ hasText: 'Primary draft' });
      await inViewport(retry);
      await inViewport(phoneDestination(page, 'Tickets'));
      await row.scrollIntoViewIfNeeded();
      await expect(row).toBeInViewport();
      await row.click({ trial: true });
      await status.press('End');
      await expect(status.getByText(unavailable.at(-1).path + ': Fixture folder unavailable', { exact: true })).toBeInViewport();
      await noPageOverflow(page);
      fixture.behavior.ticketSources = [];
      await retry.click();
      await expect(status).toBeHidden();
      await expect(retry).toBeHidden();
      await expect(row).toBeInViewport();
    }, { height: 400, ticketSources: unavailable });
  });

  test('phone Actions refresh retries the source-qualified ticket without losing loaded content', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-draft', source);
      const detail = mobileDetail(page);
      const description = detail.locator('#mobile-secondary-description');
      const error = detail.getByRole('alert').filter({ hasText: 'Could not refresh this ticket.' });
      const dialog = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
      const refresh = async () => {
        const held = fixture.holdDetail(source);
        await detail.getByRole('button', { name: 'Ticket menu', exact: true }).click();
        await dialog.getByRole('button', { name: 'Refresh ticket', exact: true }).click();
        await expect(dialog).toBeHidden();
        await expect.poll(() => held.claimed).toBe(true);
        await expect(loadingStatus(page)).toBeHidden();
        await expect(description).toHaveValue('Secondary-only description.\n');
        return held;
      };
      await settleRead(page, await refresh(), { failure: 'http' });
      await expect(error).toBeVisible();
      await expect(description).toHaveValue('Secondary-only description.\n');
      const recovered = await refresh();
      const value = { ...fixture.records.get(`${source}/kon-draft`), title: 'Refreshed secondary namesake' };
      await settleRead(page, recovered, { value });
      await expect(error).toBeHidden();
      await expect(detail.locator('.mobile-ticket-title')).toHaveText(value.title);
      assert.equal(new URL(page.url()).hash, `#/s/${source}/t/kon-draft`);
      assert.equal(fixture.requests.filter(r => r === 'GET ' + recovered.path).length, 3);
      assert.ok(!fixture.requests.includes('GET ' + detailPath('primary', 'kon-draft')));
      assert.deepEqual(fixture.mutations, []);
    }, loadingOptions);
  });

  test('phone Actions directs the user to Tickets when a cached ticket folder is unavailable', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      fixture.behavior.sourcesFailure = true;
      await refreshPhoneTickets(page);
      const retry = page.getByRole('button', { name: 'Retry', exact: true });
      await expect(retry).toBeEnabled();
      await clickDraft(page, source);
      const detail = mobileDetail(page);
      await detail.getByRole('button', { name: 'Ticket menu', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
      await dialog.getByRole('button', { name: 'Refresh ticket', exact: true }).click();
      const error = detail.getByRole('alert').filter({ hasText: 'The ticket folder is unavailable. Return to Tickets and tap Refresh.' });
      await expect(error).toBeVisible();
      await detail.getByRole('button', { name: 'Back', exact: true }).click();
      await expect(retry).toBeVisible();
      fixture.behavior.sourcesFailure = false;
      await refreshPhoneTickets(page);
      await expect(retry).toBeHidden();
    }, loadingOptions);
  });

  test('Direct-link Back returns to Tickets; row Back restores list scroll and focus; Forward reopens detail', async t => {
    const route = `#/s/${source}/t/kon-draft`;
    const records = Array.from({ length: 20 }, (_, i) => ticket(`kon-history-${i}`, `History list ticket ${i}`,
      { source, kontora: false, created_at: '2026-10-02T10:00:00Z' }));
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const back = mobileDetail(page).getByRole('button', { name: 'Back', exact: true });
      const description = mobileDetail(page).locator('#mobile-secondary-description');
      const row = phoneRow(page, `${source}/kon-draft`);
      const list = phoneList(page);
      const showOpen = list.getByRole('button', { name: /^Show all \d+ open$/i });
      const column = /#\/column\/open$/;
      const scroll = () => list.evaluate(el => el.scrollTop);
      const entries = () => page.evaluate(() => history.length);
      await expect(description).toHaveValue('Secondary-only description.\n');
      const directLength = await entries();
      await back.click();
      await page.waitForURL('**/#/');
      await expect(mobileDetail(page)).toBeHidden();
      assert.equal(await entries(), directLength, 'Direct-entry Back replaces the detail URL');
      await showOpen.click();
      await expect(page).toHaveURL(column);
      await expect(phoneColumnSearch(page)).toBeVisible();
      assert.equal(await entries(), directLength + 1, 'Opening the column pushes one list entry');
      await row.scrollIntoViewIfNeeded();
      await row.focus();
      const offset = await scroll();
      assert.ok(offset > 0, 'Fixture row must require list scrolling');
      await row.press('Enter');
      await page.waitForURL(url => url.hash === route);
      await expect(description).toBeVisible();
      await expect(back).toBeFocused();
      assert.equal(await entries(), directLength + 2, 'Opening a row pushes one detail entry');
      await back.click();
      await expect(page).toHaveURL(column);
      await expect(row).toBeFocused();
      await expect(phoneColumnSearch(page)).toBeVisible();
      assert.equal(await scroll(), offset, 'Back must not reset the list or scroll it during focus restoration');
      assert.equal(await entries(), directLength + 2, 'In-app Back traverses instead of adding a board entry');
      await page.goForward();
      await page.waitForURL(url => url.hash === route);
      await expect(description).toHaveValue('Secondary-only description.\n');
      await expect(back).toBeFocused();
      await page.goBack();
      await expect(row).toBeFocused();
      await list.getByRole('button', { name: 'Back to Tickets', exact: true }).click();
      await expect(page).toHaveURL(/#\/$/);
      await expect(showOpen).toBeFocused();
      assert.equal(await entries(), directLength + 2);
      assert.deepEqual(fixture.mutations, []);
    }, { hash: route, records, ...loadingOptions });
  });

  test('320px imported ticket keeps identity visible in Notes and Output', async t => {
    await withPage(t, 320, 'dark', async page => {
      const route = mobileDetail(page).locator('.mobile-ticket-route');
      for (const panel of ['Notes', 'Output']) {
        await mobileDetail(page).getByRole('button', { name: panel, exact: true }).tap();
        const identity = route.locator('.mobile-ticket-identity');
        await expect(identity.getByText('kon-draft', { exact: true })).toBeVisible();
        await expect(identity.locator('.mobile-ticket-status')).toBeVisible();
        assert.ok((await identity.boundingBox()).width >= 120);
        await expect(route.getByRole('button', { name: 'Ticket menu', exact: true })).toBeVisible();
        await noPageOverflow(page);
      }
    }, { hash: `#/s/${source}/t/kon-draft`, height: 568, hasTouch: true, ...loadingOptions });
  });

  test('phone epic Back restores focus to the Epics list opener', async t => {
    await withPage(t, 390, 'dark', async page => {
      const rail = phoneList(page).getByRole('region', { name: 'Epics', exact: true });
      const opener = rail.locator(`[data-mobile-ticket-key="${supervisorID}"]`);
      await expect(phoneList(page).locator(`.mobile-card[data-mobile-ticket-key="${supervisorID}"]`)).toBeVisible();
      await opener.scrollIntoViewIfNeeded();
      await opener.press('Enter');
      await page.waitForURL(`**/#/e/${supervisorID}`);
      const back = page.getByRole('region', { name: 'Epic overview' }).getByRole('button', { name: 'Back', exact: true });
      await expect(back).toBeFocused();
      await back.click();
      await page.waitForURL('**/#/');
      await expect(opener).toBeFocused();
    });
  });

  test('resizing an Epic brief keeps the edited text and returns to the preview', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await routeTo(page, '#/e/kon-epic');
      const epic = page.getByRole('region', { name: 'Epic overview' });
      await epic.getByRole('button', { name: 'Brief', exact: true }).click();
      await epic.getByRole('button', { name: 'Edit', exact: true }).click();
      const draft = 'Keep this brief after changing layouts.';
      await epic.getByRole('textbox', { name: 'Epic brief', exact: true }).fill(draft);
      await page.setViewportSize({ width: 1440, height: 900 });
      const desktop = page.locator('.epic-view');
      await expect(desktop.getByRole('button', { name: 'Sub-tickets 0', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await expect(desktop.getByRole('textbox', { name: 'Epic brief', exact: true })).toBeHidden();
      await expect(desktop.getByText(draft, { exact: true })).toBeVisible();
      await expect.poll(() => fixture.records.get('primary/kon-epic').description).toBe(draft);
    });
  });

  test('phone epic Back keeps the route and brief when its save fails', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await page.getByRole('button', { name: /Passive fixture epic/ }).click();
      await page.waitForURL('**/#/e/kon-epic');
      const epic = page.getByRole('region', { name: 'Epic overview' });
      const briefTab = epic.getByRole('button', { name: 'Brief', exact: true });
      await expect(briefTab).toHaveAttribute('aria-pressed', 'false');
      await briefTab.click();
      await expect(briefTab).toHaveAttribute('aria-pressed', 'true');
      await epic.getByRole('button', { name: 'Edit', exact: true }).click();
      const brief = epic.getByRole('textbox', { name: 'Epic brief', exact: true });
      const draft = 'Keep this brief after the failed save.';
      fixture.behavior.descriptionFailure = 'Brief save unavailable';
      await brief.fill(draft);
      await epic.getByRole('button', { name: 'Back', exact: true }).click();
      await expect.poll(() => fixture.descriptionWrites.at(-1)?.body.description).toBe(draft);
      await page.waitForFunction(() => {
        const app = Alpine.$data(document.body);
        return location.hash === '#/e/kon-epic' && !app._settingsHistory.motion && !app._settingsHistory.routing && !app._epicBriefSave;
      });
      await expect(epic.getByText(draft, { exact: true })).toBeVisible();
      fixture.behavior.descriptionFailure = null;
      await epic.getByRole('button', { name: 'Back', exact: true }).click();
      await page.waitForURL('**/#/');
      await expect(epic).toBeHidden();
      assert.equal(fixture.records.get('primary/kon-epic').description, draft);
    });
  });

  test('phone home previews progress and four Open tickets; long review windows survive history traversal', async t => {
    const records = [
      ticket('kon-old-review', 'Older review', { status: 'human_review', finished_at: '2020-01-01T12:00:00Z' }),
      ticket('kon-waiting', 'Waiting for agent input', { status: 'in_progress', waiting_for_input: true }),
      ticket('kon-running', 'Running without input', { status: 'in_progress' }),
      ...Array.from({ length: 6 }, (_, i) => ticket(`kon-open-${i}`, `Open fixture ${i}`)),
      ...Array.from({ length: 103 }, (_, i) => ticket(`kon-window-${i}`, `Review fixture ${String(i).padStart(3, '0')}`,
        { status: 'human_review', finished_at: stamp })),
    ];
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const list = phoneList(page), rows = phoneRows(page);
      const scroll = () => list.evaluate(el => el.scrollTop);
      const homeTitles = ['Waiting for agent input', 'Running without input', ...Array.from({ length: 4 }, (_, i) => `Open fixture ${i}`)];
      await expect(phoneRowTitles(page)).toHaveText(homeTitles);
      await expect(list.getByRole('button', { name: 'Show all 6 open', exact: true })).toBeVisible();
      const review = phoneTile(page, 'human_review');
      await expect(review).toContainText('104');
      await phoneSearch(page).fill('Running without input');
      await expect(phoneRowTitles(page)).toHaveText(['Running without input']);
      await phoneSearch(page).clear();
      await expect(phoneRowTitles(page)).toHaveText(homeTitles);

      await review.click();
      await expect(page).toHaveURL(/#\/column\/human_review$/);
      await expect(list.getByRole('status').filter({ hasText: /^104 tickets · Oldest/ })).toBeVisible();
      const search = phoneColumnSearch(page);
      const today = phoneGroup(page, /^Today\b/), older = phoneGroup(page, /^Older\b/);
      const more = list.getByRole('button', { name: 'Show 3 more', exact: true });
      await expect(today).toHaveAttribute('aria-expanded', 'true');
      await expect(older).toHaveAttribute('aria-expanded', 'false');
      await expect(rows).toHaveCount(100);
      assert.ok(fixture.boardQueries.some(q => q.view === 'phone-column' && q.column === 'human_review' &&
        q.windows.some(w => w.column === q.column && w.group && w.limit <= 100)));
      await more.focus();
      await more.press('Enter');
      await expect(rows).toHaveCount(103);
      assert.ok(fixture.boardQueries.some(q => q.windows.some(w => w.column === 'human_review' && w.continue)));
      await expect(more).toBeHidden();
      await expect(rows.nth(100)).toBeFocused();
      await expect.poll(scroll).toBeGreaterThan(0);
      await older.click();
      await expect(older).toHaveAttribute('aria-expanded', 'true');
      await expect(rows).toHaveCount(104);
      await expect(phoneRow(page, 'kon-old-review')).toBeVisible();
      await search.fill('Review fixture');
      await expect(older).toBeHidden();
      await expect.poll(scroll).toBe(0);
      const row = phoneRow(page, 'kon-window-102');
      await row.scrollIntoViewIfNeeded();
      const offset = await scroll();
      assert.ok(offset > 0);
      await row.click();
      await expect(page).toHaveURL(/#\/t\/kon-window-102$/);
      await page.goBack();
      await expect(page).toHaveURL(/#\/column\/human_review$/);
      await expect(search).toHaveValue('Review fixture');
      await expect(rows).toHaveCount(103);
      await expect(row).toBeFocused();
      assert.equal(await scroll(), offset);
      await page.goForward();
      await expect(page).toHaveURL(/#\/t\/kon-window-102$/);
      await expect(mobileDetail(page).locator('.mobile-ticket-title')).toContainText('Review fixture 102');
      await page.goBack();
      await expect(row).toBeFocused();
      await list.getByRole('button', { name: 'Back to Tickets', exact: true }).click();
      await expect(page).toHaveURL(/#\/$/);
      await expect(review).toBeFocused();
      await expect(phoneRowTitles(page)).toHaveText(homeTitles);

      await selectPhoneStatus(page, ':all');
      await expect(rows).toHaveCount(100);
      await expect.poll(scroll).toBe(0);
      const moreResults = list.getByRole('button', { name: 'Load more', exact: true });
      await moreResults.click();
      await expect(rows).toHaveCount(records.length);
      await expect(moreResults).toBeHidden();
      assert.ok(fixture.boardQueries.some(q => q.view === 'phone-home' && q.windows.some(w => w.column === ':results' && w.continue)));
      assert.deepEqual(fixture.mutations, []);
    }, { onlyRecords: true, records, beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)) });
  });
});

describe('embedded responsive browser UI', { concurrency: 4 }, () => {
  for (const width of [320, 390]) for (const theme of themes) {
    test(`board chrome and status navigation ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await t.test('home shows the running count below the title and fits both actions', async () => {
          const bar = phoneList(page).locator('.mobile-ios-top');
          const bounds = await bar.boundingBox();
          const status = phoneList(page).locator('.mobile-ios-home-status');
          const running = [...fixture.records.values()].filter(ticket => ticket.source === 'primary' && ticket.status === 'in_progress').length;
          await expect(status).toContainText(`${running} running`);
          assert.ok((await status.boundingBox()).y >= bounds.y + bounds.height);
          let end = bounds.x;
          for (const name of ['Filters', 'New ticket']) {
            const control = bar.getByRole('button', { name, exact: true });
            await inViewport(control);
            const box = await control.boundingBox();
            assert.ok(box.width >= 44 && box.height >= 44);
            assert.ok(end <= box.x && box.y >= bounds.y && box.y + box.height <= bounds.y + bounds.height + 1,
              'Header actions fit without overlap');
            end = box.x + box.width;
          }
          await phoneFilterButton(page).click();
          await inViewport(phoneRefreshButton(page));
          await closeCaptureSheet(page);
          const destinations = ['Today', 'Tickets', 'Assistant', 'Automations', 'More'];
          await expect(phoneNav(page).getByRole('button')).toHaveCount(destinations.length);
          await expect(phoneDestination(page, 'Tickets')).toHaveAttribute('aria-current', 'page');
          for (const name of destinations) {
            const control = phoneDestination(page, name);
            await inViewport(control);
            const box = await control.boundingBox();
            assert.ok(box.width >= 44 && box.height >= 44);
          }
          await inViewport(phoneSearch(page));
          await noPageOverflow(page);
        });
        await t.test('native Status picker filters rows, including a long discovered status', async () => {
          const status = 'awaiting_external_dependency_approval_review_before_production_deployment';
          const geometry = ticket('kon-geometry', 'Status geometry fixture', { source, status, kontora: false });
          fixture.records.set(`${source}/${geometry.id}`, geometry);
          await page.reload({ waitUntil: 'domcontentloaded' });
          await ready(page);
          const picker = phoneStatus(page), titles = phoneRowTitles(page);
          await phoneFilterButton(page).click();
          await expect(phoneFilters(page).getByRole('button', { name: 'Close', exact: true })).toBeFocused();
          await expect(picker).toHaveValue(':attention');
          await picker.focus();
          await picker.selectOption(status);
          await expect(picker).toBeFocused();
          await expect(titles).toHaveText([geometry.title]);
          await inViewport(picker);
          await noPageOverflow(page);
          await picker.selectOption('open');
          await expect(titles).toHaveCount(3);
          await expect(titles.filter({ hasText: 'Primary draft' })).toBeVisible();
          await picker.selectOption(':all');
          await expect(titles.filter({ hasText: geometry.title })).toBeVisible();
          await expect(titles.filter({ hasText: 'Completed fixture' })).toBeVisible();
          await expect(titles.filter({ hasText: 'Archived fixture' })).toHaveCount(0);
          await picker.selectOption(':attention');
          await phoneFilters(page).getByRole('button', { name: 'Close', exact: true }).click();
          fixture.records.delete(`${source}/${geometry.id}`);
        });
        await t.test('overflowing ticket lists keep each entry at its content height', async () => {
          const keys = Array.from({ length: 24 }, (_, i) => {
            const id = `kon-list-${i}`;
            fixture.records.set(`primary/${id}`, ticket(id, `List fixture ${i} ` + 'with a long title that wraps '.repeat(4).trim(),
              { parent: { id: 'kon-epic' } }));
            return `primary/${id}`;
          });
          const clipped = (list, entries) => page.evaluate(({ list, entries }) => {
            const host = document.querySelector(list);
            const items = [...host.querySelectorAll(entries)].filter(el => el.getClientRects().length);
            return { overflows: host.scrollHeight > host.clientHeight, count: items.length,
              shortest: Math.min(...items.map(el => el.scrollHeight)),
              clipped: items.filter(el => el.scrollHeight > el.clientHeight + 1).map(el => [el.clientHeight, el.scrollHeight]) };
          }, { list, entries });
          try {
            await page.reload({ waitUntil: 'domcontentloaded' });
            await ready(page);
            // The Open list requests a window large enough to overflow; Home
            // only previews four entries. Wait for the scoped rows before measuring.
            await routeTo(page, '#/column/open');
            await expect(phoneRowTitles(page).filter({ hasText: /^List fixture / })).toHaveCount(keys.length);
            const board = await clipped('.mobile-ticket-list', '.mobile-card');
            assert.ok(board.overflows && board.count > keys.length && board.shortest > 44, JSON.stringify(board));
            assert.deepEqual(board.clipped, []);
            await routeTo(page, '#/e/kon-epic');
            await expect(page.locator('.mobile-epic-child:visible')).toHaveCount(keys.length);
            const children = await clipped('.epic-mobile-children', '.mobile-epic-child');
            assert.ok(children.overflows && children.count === keys.length && children.shortest > 44, JSON.stringify(children));
            assert.deepEqual(children.clipped, []);
          } finally {
            for (const key of keys) fixture.records.delete(key);
            await routeTo(page, '#/');
          }
        });
        await t.test('combined folders retain counts, search and source errors', async () => {
          fixture.behavior.unavailableFolder = true;
          await page.reload({ waitUntil: 'domcontentloaded' });
          await ready(page);
          assert.equal(await page.getByRole('combobox', { name: 'Filter by ticket folder', exact: true }).count(), 0);
          const error = page.getByText(unavailablePath + ': Fixture folder unavailable', { exact: true });
          await expect(error).toBeVisible();
          const search = phoneSearch(page);
          const titles = phoneRowTitles(page);
          await selectPhoneStatus(page, 'open');
          await expect(titles).toHaveCount(3);
          await expect(titles).toContainText(['Primary draft', 'Secondary namesake']);
          for (const title of ['Primary draft', 'Secondary namesake']) {
            await search.fill(title);
            await expect(phoneFilterSummary(page)).toContainText('Open');
            await expect(titles).toHaveText([title]);
            await expect(phoneCount(page)).toHaveText('1 match from available folders');
            await expect(error).toBeVisible();
            await noPageOverflow(page);
          }
          await search.fill('no-fixture-ticket-can-match-this');
          await expect(titles).toHaveCount(0);
          await expect(phoneCount(page)).toHaveText('0 matches from available folders');
          await search.fill('');
          await expect(phoneFilterSummary(page)).toContainText('Open');
          await expect(titles).toHaveCount(3);
          await expect(titles.filter({ hasText: 'Completed fixture' })).toHaveCount(0);
          await search.fill('machine:' + sourceName);
          await expect(titles).toHaveCount(3);
          await expect(titles).toContainText(['Primary draft', 'Secondary namesake']);
          await search.fill('');
          await page.setViewportSize({ width: 1280, height: 900 });
          await page.getByRole('button', { name: 'Show sidebar', exact: true }).click();
          await boardFilterToggle(page).click();
          await openBoardFacet(page, 'Machine');
          const machines = page.getByRole('group', { name: 'Filter options' }).getByRole('checkbox');
          await expect(machines).toHaveText([/^frost\s+offline$/, /^mbp\s+\d+$/, /^studio\s+1$/], { useInnerText: true });
          await expect(machines.first()).toBeDisabled();
          await page.keyboard.press('Escape');
          const card = page.locator(`[data-ticket-id="${source}/kon-draft"]`);
          const chip = card.getByRole('button', { name: `Filter by machine ${sourceName}`, exact: true });
          await expect(chip).toHaveText(sourceName);
          await expect(chip).toHaveAttribute('title', new RegExp(sourcePath));
          await expect(page.locator('[data-ticket-id="kon-draft"] .machine-tag')).toHaveCount(0);
          await chip.click();
          await expect(boardFilterBar(page).getByRole('button', { name: 'machine ' + sourceName })).toBeVisible();
          await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0);
          await expect(page.locator('#board-cols .kt-card')).toHaveCount(3);
          await card.locator('.card-title').click();
          const breadcrumb = page.getByRole('navigation', { name: 'Breadcrumb' }).locator('.machine-tag');
          await expect(breadcrumb).toHaveText(sourceName);
          await expect(breadcrumb).toHaveAttribute('title', sourcePath);
          await page.setViewportSize({ width, height: 900 });
          const detailMachine = page.locator('.mobile-ticket-hero .machine-tag');
          await expect(detailMachine).toHaveText(sourceName);
          await expect(detailMachine).toHaveAttribute('title', sourcePath);
          await routeTo(page, '#/');
          fixture.behavior.sourcesFailure = true;
          await page.reload({ waitUntil: 'domcontentloaded' });
          await ready(page);
          await expect(page.getByText(`${sourcePath}: Sources offline`, { exact: true })).toBeVisible();
          await noPageOverflow(page);
        });
      });
    });
  }
  for (const theme of themes) {
    test(`phone compose paste and cancellation / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        const surface = mobileTerminalSurface(page), compose = mobileComposer(page);
        fixture.behavior.bracketedPaste = true;
        await page.clock.install();
        await page.clock.setFixedTime(new Date(stamp));
        for (const cancel of [null, 'Done', 'Escape']) {
          await compose.fill('первая\nвторая\x00\x03\x1b\x7f');
          await page.waitForFunction(() => Alpine.$data(document.body).terminalRW && Alpine.$data(document.body).terminalConnected);
          await terminalGridFits(page, fixture);
          // A paused clock must not strand replacement snapshot parsing during the input assertion.
          fixture.behavior.holdResizes = true;
          fixture.socketRoutes.at(-1).send(Buffer.from('\x1b[?2004h'));
          await page.waitForFunction(() => termState.term.modes.bracketedPasteMode && !termState.resetRenderDisposable);
          const send = surface.getByRole('button', { name: 'Send', exact: true });
          await expect(send).toBeVisible();
          await expect(send).toBeEnabled();
          // install() leaves timers running between Playwright actions.
          await page.clock.pauseAt(new Date(stamp));
          const before = fixture.messages.filter(message => message.type === 'input').length;
          await send.click();
          await expect(compose).toHaveValue('');
          await expect(compose).toBeFocused();
          await expect.poll(() => fixture.messages.filter(message => message.type === 'input')[before]?.data)
            .toBe('\x1b[200~первая\rвторая\x1b[201~');
          await page.clock.runFor(149);
          assert.deepEqual(fixture.messages.filter(message => message.type === 'input').slice(before).map(message => message.data),
            ['\x1b[200~первая\rвторая\x1b[201~']);
          if (cancel === 'Done') await surface.locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true }).click();
          if (cancel === 'Escape') await compose.press('Escape');
          await page.clock.runFor(1);
          if (!cancel) await expect.poll(() => fixture.messages.filter(message => message.type === 'input').length).toBe(before + 2);
          assert.deepEqual(fixture.messages.filter(message => message.type === 'input').slice(before).map(message => message.data),
            cancel ? ['\x1b[200~первая\rвторая\x1b[201~'] : ['\x1b[200~первая\rвторая\x1b[201~', '\r']);
          assert.equal(new URL(page.url()).hash, '#/t/kon-live');
          if (cancel) await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await page.clock.resume();
          fixture.behavior.holdResizes = false;
          fixture.pendingResizes.splice(0).forEach(resize => resize.reset());
        }
      });
    });
    test(`phone delayed pane resize after composer reflow / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        const compose = mobileComposer(page);
        await compose.fill('first local line\nsecond local line');
        await terminalGridFits(page, fixture, 8);
        const initial = await page.evaluate(() => ({ rows: termState.term.rows, cols: termState.term.cols }));
        fixture.behavior.holdResizes = true;
        await compose.fill('');
        await expect.poll(() => fixture.pendingResizes.at(-1)?.rows || 0).toBeGreaterThan(initial.rows);
        const pending = fixture.pendingResizes.length;
        await compose.fill('first local line\nsecond local line');
        await page.waitForFunction(rows => termState.fit.proposeDimensions()?.rows === rows, initial.rows);
        await expect.poll(() => fixture.pendingResizes.length).toBeGreaterThan(pending);
        assert.equal(fixture.pendingResizes.at(-1).rows, initial.rows, 'Restoring the old host size supersedes the pending request');
        assert.equal(await page.evaluate(() => termState.term.rows), initial.rows);
        fixture.behavior.holdResizes = false;
        fixture.pendingResizes.splice(0).forEach(resize => resize.reset());
        await terminalGridFits(page, fixture, 8);
        assert.equal(await page.evaluate(() => termState.term.rows), initial.rows, 'A stale pane snapshot must converge on the current fitting host');
        await expect(compose).toHaveValue('first local line\nsecond local line');
        assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
      });
    });
    test(`phone activity polling, completion and tab reachability / ${theme}`, async t => {
      await withPage(t, 320, theme, async (page, fixture) => {
        await openTicket(page, 'kon-live');
        const detail = page.locator('.mobile-detail');
        const tabs = detail.locator('.mobile-detail-tabs');
        const geometry = await tabs.evaluate(el => ({ scroll: el.scrollWidth, client: el.clientWidth, wrap: getComputedStyle(el).flexWrap }));
        assert.equal(geometry.wrap, 'nowrap');
        if (geometry.scroll > geometry.client + 1) {
          assert.match(await tabs.evaluate(el => getComputedStyle(el).overflowX), /auto|scroll/);
        }
        const ticketTab = detail.getByRole('button', { name: 'Ticket', exact: true });
        await ticketTab.scrollIntoViewIfNeeded();
        await ticketTab.click();
        await inViewport(ticketTab);
        assert.equal(await ticketTab.getAttribute('aria-pressed'), 'true');
        if (geometry.scroll > geometry.client + 1) assert.ok(await tabs.evaluate(el => el.scrollLeft > 0));
        await page.setViewportSize({ width: 390, height: 900 });
        await phoneOutputView(page, 'Activity');
        await visible(detail.locator('#activity-scroll').getByText('Fixture activity revision 0', { exact: true }));
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).activeTab), 'activity');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalOpen), false);
        assert.equal(await page.locator('#activity-scroll').count(), 1);
        await page.waitForRequest(request => new URL(request.url()).pathname === '/api/tickets/kon-live/activity', { timeout: 6000 });
        const follow = detail.getByRole('button', { name: /follow/i });
        await visible(follow);
        const before = await follow.getAttribute('aria-pressed');
        await follow.click();
        assert.notEqual(await follow.getAttribute('aria-pressed'), before);
        await follow.click();
        const record = fixture.records.get('primary/kon-live');
        record.status = 'human_review';
        fixture.behavior.outputRevision = 1;
        await page.evaluate(record => Alpine.$data(document.body).applyTicketUpdate(record), record);
        await visible(detail.locator('#activity-scroll').getByText('Fixture activity revision 1', { exact: true }));
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).detailTab), 'activity');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).activity.live), false);
        await noPageOverflow(page);
      });
    });
    test(`phone activity resumes a new stage and exports its Raw log / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        await openTicket(page, 'kon-live');
        const detail = page.locator('.mobile-detail');
        await phoneOutputView(page, 'Activity');
        await visible(detail.locator('#activity-scroll').getByText('Fixture activity revision 0', { exact: true }));
        await phoneOutputView(page, 'Stage logs');
        await detail.getByRole('button', { name: /^plan:/ }).click();
        await visible(detail.getByText('kon-live plan fixture log revision 0', { exact: true }));
        const record = fixture.records.get('primary/kon-live');
        record.history.push({ stage: 'code', run: 0, started_at: stamp, completed_at: stamp, exit_code: 0 });
        record.stage = 'test';
        record.started_at = '2026-10-01T10:01:00Z';
        fixture.behavior.outputRevision = 1;
        await page.evaluate(record => Alpine.$data(document.body).applyTicketUpdate(record), record);
        await phoneOutputView(page, 'Activity');
        await visible(detail.locator('#activity-scroll').getByText('Fixture activity revision 1', { exact: true }));
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).activityStage), 'test');
        const popupPromise = page.waitForEvent('popup');
        await detail.getByRole('button', { name: '⧉ raw', exact: true }).click();
        const popup = await popupPromise;
        await popup.waitForURL('blob:**');
        await popup.waitForLoadState('domcontentloaded');
        const url = new URL(popup.url());
        assert.equal(url.protocol, 'blob:');
        assert.equal(url.origin, base);
        assert.equal(await popup.locator('body').innerText(), 'kon-live test fixture log revision 1\n');
        await popup.close();
      });
    });
    for (const width of [320, 390]) {
      test(`phone activity loads on demand and reuses cache on reveal ${width}px / ${theme}`, async t => {
        await withPage(t, width, theme, async (page, fixture) => {
          fixture.behavior.activityEvents = Array.from({ length: 80 }, (_, i) => ({ kind: 'text', text: `Cached activity event ${i}` }));
          await openTicket(page, 'kon-done');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).detailTab), 'ticket');
          assert.equal(fixture.requests.filter(request => request === 'GET /api/tickets/kon-done/activity').length, 0);
          const detail = page.locator('.mobile-detail');
          await phoneOutputView(page, 'Activity');
          await page.waitForFunction(() => Alpine.$data(document.body).activity?.tape?.events.length === 80);
          const reads = fixture.requests.filter(request => request === 'GET /api/tickets/kon-done/activity').length;
          assert.equal(reads, 1);
          const scroller = detail.locator('#activity-scroll');
          await visible(scroller.getByText('Cached activity event 79', { exact: true }));
          await page.evaluate(() => Alpine.nextTick());
          await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
          const geometry = await scroller.evaluate(el => ({ height: el.scrollHeight, client: el.clientHeight, top: el.scrollTop }));
          assert.ok(geometry.height > geometry.client, 'Cached transcript overflows');
          assert.ok(geometry.height - geometry.client - geometry.top <= 1, `Follow opens at the newest event: ${JSON.stringify(geometry)}`);
          await detail.getByRole('button', { name: /follow/i }).click();
          await scroller.evaluate(el => { el.scrollTop = 200; });
          const top = await scroller.evaluate(el => el.scrollTop);
          await detail.getByRole('button', { name: 'Ticket', exact: true }).click();
          await phoneOutputView(page, 'Activity');
          await visible(scroller);
          // restoreDetailScroll writes the offset on an animation frame. WebKit
          // resets a hidden scroller to 0 until then; Chromium keeps it.
          await expect.poll(() => scroller.evaluate(el => el.scrollTop), { message: 'Follow off preserves the reading position' }).toBe(top);
          assert.equal(fixture.requests.filter(request => request === 'GET /api/tickets/kon-done/activity').length, reads, 'Reveal reuses the completed transcript');
          await detail.getByRole('button', { name: /follow/i }).click();
          await expect.poll(() => scroller.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(1);
        });
      });
    }
    test(`activity breakpoint roundtrip / ${theme}`, async t => {
      await withPage(t, 1280, theme, async page => {
        await openTicket(page, 'kon-live');
        await page.getByRole('button', { name: 'Activity', exact: true }).click();
        await visible(page.locator('#activity-scroll').getByText('Fixture activity revision 0', { exact: true }));
        await page.setViewportSize({ width: 390, height: 900 });
        await page.waitForFunction(() => Alpine.$data(document.body).isMobile && Alpine.$data(document.body).detailTab === 'activity');
        await visible(page.locator('.mobile-detail #activity-scroll'));
        assert.equal(await page.locator('#activity-scroll').count(), 1);
        await page.setViewportSize({ width: 1280, height: 900 });
        await page.waitForFunction(() => !Alpine.$data(document.body).isMobile && Alpine.$data(document.body).activeTab === 'activity');
        await visible(page.locator('#activity-scroll').getByText('Fixture activity revision 0', { exact: true }));
        assert.equal(await page.locator('#activity-scroll').count(), 1);
      });
    });
  }
  test('pane snapshots batch writes and preserve received output across socket close', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      await terminalGridFits(page, fixture);
      await page.evaluate(() => {
        const term = window.termState.term;
        const stats = window.__paneStats = { received: 0, submitted: 0, parsed: 0, pending: 0, peakPending: 0 };
        const write = term.write.bind(term);
        term.write = (data, callback) => {
          // Count transport payloads, not the CAN byte xterm parses at a reset.
          if (data.length === 1 && data[0] === 0x18) return write(data, callback);
          stats.submitted++;
          stats.peakPending = Math.max(stats.peakPending, ++stats.pending);
          write(data, () => { stats.parsed++; stats.pending--; callback?.(); });
        };
        window.termState.ws.addEventListener('message', event => {
          if (typeof event.data !== 'string') stats.received++;
        });
      });
      const ws = fixture.socketRoutes.at(-1);
      const { cols, rows } = await page.evaluate(() => ({ cols: window.termState.term.cols, rows: window.termState.term.rows }));
      ws.send(JSON.stringify({ type: 'reset', cols: 201, rows: 50 }));
      const snapshot = Buffer.from(Array.from({ length: 5000 }, (_, i) =>
        `\x1b[0m${String(i).padStart(4, '0')} ${'x'.repeat(160)}\x1b[0m`).join('\r\n'));
      let sent = 0;
      for (let offset = 0; offset < snapshot.length; offset += 32768) {
        ws.send(snapshot.subarray(offset, offset + 32768));
        sent++;
      }
      ws.send(JSON.stringify({ type: 'reset', cols, rows }));
      ws.send(Buffer.from('final snapshot\r\nfinal output'));
      sent++;
      ws.close({ code: 1000, reason: 'Fixture complete' });
      await page.waitForFunction(() => {
        const term = window.termState.term;
        return window.termState.ws === null && term.buffer.active.baseY === 0
          && term.buffer.active.getLine(0)?.translateToString(true) === 'final snapshot'
          && term.buffer.active.getLine(1)?.translateToString(true) === 'final output';
      }).catch(async error => {
        t.diagnostic(JSON.stringify(await page.evaluate(() => window.__paneStats)));
        throw error;
      });
      const stats = await page.evaluate(() => window.__paneStats);
      t.diagnostic(JSON.stringify({ snapshotBytes: snapshot.length, sent, ...stats }));
      assert.equal(stats.received, sent);
      assert.equal(stats.submitted, sent);
      assert.equal(stats.parsed, sent);
      assert.ok(stats.peakPending > 1, 'consecutive frames reach xterm before earlier write callbacks finish');
    });
  });

  test('pane snapshots ignore inherited overrides on connect and resize', async t => {
    const terminalSnapshots = Object.create({ 'kon-live': 'Inherited transcript' });
    await withPage(t, 1280, 'dark', async page => {
      const frames = await page.evaluate(() => new Promise((resolve, reject) => {
        const url = new URL('/ws/terminal/kon-live?stream=pane&cols=80&rows=24', location.href);
        url.protocol = 'ws:';
        const ws = new WebSocket(url);
        ws.binaryType = 'arraybuffer';
        ws.onerror = () => reject(new Error('Fixture terminal did not connect'));
        const frames = [];
        ws.onmessage = ({ data }) => {
          frames.push(typeof data === 'string' ? JSON.parse(data) : new TextDecoder().decode(data));
          if (frames.length === 2) ws.send(JSON.stringify({ type: 'resize', cols: 100, rows: 30 }));
          if (frames.length === 4) {
            ws.close();
            resolve(frames);
          }
        };
      }));
      assert.deepEqual(frames, [
        { type: 'reset', cols: 80, rows: 24 }, 'Offline fixture terminal\r\n$ ',
        { type: 'reset', cols: 100, rows: 30 }, 'Offline fixture terminal\r\n$ ',
      ]);
    }, { terminalSnapshots });
  });

  test('read-only pane history scrolls locally without socket input', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      await terminalGridFits(page, fixture);
      const ws = fixture.socketRoutes.at(-1);
      ws.send(Buffer.from(Array.from({ length: 400 }, (_, i) => `history-${i}\r\n`).join('') + 'history-end'));
      await page.waitForFunction(() => {
        const { term, historyReady, resetRenderDisposable } = window.termState;
        const buffer = term.buffer.active;
        return historyReady && !resetRenderDisposable && buffer.baseY > 300 && buffer.viewportY === buffer.baseY
          && buffer.getLine(buffer.baseY + term.rows - 1)?.translateToString(true) === 'history-end';
      });
      const terminal = page.locator(terminalSelector);
      await terminal.locator('.xterm-screen').hover();
      await expect.poll(async () => (await terminalSliderGeometry(page)).remaining).toBeLessThanOrEqual(1);
      const before = fixture.messages.length;
      await page.mouse.wheel(0, -1200);
      await page.waitForFunction(() => {
        const buffer = window.termState.term.buffer.active;
        return buffer.viewportY < buffer.baseY;
      });
      assert.equal(fixture.messages.length, before, 'scrolling is local, with no input or resize message');
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), false);
    });
  });
  test('writable pane sends wheel input only with mouse tracking', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      await page.getByRole('button', { name: 'Watching · take over', exact: true }).click();
      await page.waitForFunction(() => Alpine.$data(document.body).terminalRW && Alpine.$data(document.body).terminalConnected);
      await terminalGridFits(page, fixture);
      const ws = await seedTerminalHistory(page, fixture, { mouse: true });
      const screen = page.locator(terminalSelector).locator('.xterm-screen');
      const inputs = () => fixture.messages.filter(message => message.type === 'input');
      await screen.hover();
      await page.mouse.wheel(0, -180);
      await expect.poll(() => inputs().at(-1)?.data).toMatch(/^\x1b\[<64;\d+;\d+M$/);
      const live = await terminalBuffer(page);
      assert.equal(live.viewportY, live.baseY, 'The writable pane receives mouse reports instead of scrolling local history');

      ws.send(Buffer.from('\x1b[?1002l\x1b[?1000l'));
      await page.waitForFunction(() => termState.term.modes.mouseTrackingMode === 'none');
      const before = inputs().length;
      await page.mouse.wheel(0, -180);
      await page.waitForFunction(() => termState.term.buffer.active.viewportY < termState.term.buffer.active.baseY);
      assert.equal(inputs().length, before, 'Without mouse tracking, the wheel reviews local history');
    });
  });

  test('terminal fits and renders with WebGL unavailable', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      const marker = 'WebGL fallback output';
      await terminalGridFits(page, fixture, 8, marker);
      await expect(page.locator(terminalSelector).locator('.xterm-rows')).toContainText(marker);
      assert.deepEqual(await page.evaluate(() => ({
        loaded: typeof termState.WebglAddon === 'function',
        attempted: window.__fixtureWebglAttempts > 0,
        usingWebgl: !!termState.webgl,
        unicode: termState.term.unicode.activeVersion,
      })), { loaded: true, attempted: true, usingWebgl: false, unicode: '11' });
    }, { beforeNavigation: page => page.addInitScript(() => {
      const getContext = HTMLCanvasElement.prototype.getContext;
      window.__fixtureWebglAttempts = 0;
      HTMLCanvasElement.prototype.getContext = function(type, ...options) {
        if (type !== 'webgl2') return getContext.call(this, type, ...options);
        window.__fixtureWebglAttempts++;
        return null;
      };
    }) });
  });

  test('desktop Session gives the terminal more space without resizing for Details', async t => {
    await withPage(t, 1440, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      await terminalGridFits(page);
      await page.waitForFunction(() => termState.term.buffer.active.getLine(0)?.translateToString(true) === 'Offline fixture terminal');
      const detail = page.locator('[data-ticket-detail]');
      const host = detail.locator('#terminal-session');
      const tabs = detail.locator('[data-ticket-tabs]');
      const details = tabs.getByRole('button', { name: 'Details', exact: true });
      const drawer = detail.getByRole('region', { name: 'Session details' });
      const expand = detail.getByRole('button', { name: 'Expand header' });
      const collapse = detail.getByRole('button', { name: 'Collapse header' });
      const focus = detail.getByRole('button', { name: 'Focus terminal' });
      const exit = detail.getByRole('button', { name: 'Exit focus' });
      const grid = () => page.evaluate(() => [termState.term.cols, termState.term.rows]);
      const resizeCount = () => fixture.messages.filter(m => m.type === 'resize').length;
      const capture = async view => {
        if (!captureDirectory) return;
        await page.mouse.move(600, 450);
        await mobileCapture(page, 1440, 'dark', `desktop-session-${view}`);
      };

      await expect(expand).toBeVisible();
      await expect(detail.locator('.stage-ribbon')).toBeHidden();
      const compactBox = await host.boundingBox();
      const compactGrid = await grid();
      const beforeDrawer = resizeCount();
      await capture('compact');
      await details.click();
      await expect(drawer.getByRole('button', { name: 'Close session details' })).toBeFocused();
      await expect(drawer.getByText('tmux · kon-live', { exact: true })).toBeVisible();
      await expect(drawer.getByText('workflow', { exact: true })).toBeVisible();
      await expect(drawer.getByText('agent', { exact: true })).toBeVisible();
      await capture('details');
      assert.deepEqual(await host.boundingBox(), compactBox);
      await page.keyboard.press('Escape');
      await expect(drawer).toBeHidden();
      await expect(details).toBeFocused();
      assert.deepEqual(await host.boundingBox(), compactBox);
      assert.deepEqual(await grid(), compactGrid);
      assert.equal(resizeCount(), beforeDrawer);

      const copy = tabs.getByRole('button', { name: 'Copy attach', exact: true });
      await copy.click();
      await expect(tabs.getByRole('button', { name: 'Copied', exact: true })).toBeVisible();
      assert.equal(await page.evaluate(() => window.__fixtureCopied), 'kontora attach kon-live');
      const follow = tabs.getByRole('button', { name: 'Follow output', exact: true });
      const following = await follow.getAttribute('aria-pressed');
      await follow.click();
      await expect(follow).toHaveAttribute('aria-pressed', following === 'true' ? 'false' : 'true');

      await expand.click();
      await expect(collapse).toBeFocused();
      await expect(detail.locator('.stage-ribbon')).toBeVisible();
      await expect.poll(async () => (await grid())[1]).toBeLessThan(compactGrid[1]);
      await capture('expanded');
      await collapse.click();
      await expect(expand).toBeFocused();
      await expect.poll(grid).toEqual(compactGrid);

      await details.click();
      await focus.click();
      await expect(exit).toBeFocused();
      await expect(page.locator('.desktop-header')).toBeHidden();
      await expect(detail.locator('header .machine-identity')).toHaveText('mbp');
      await expect(detail.locator('header .machine-identity')).toBeVisible();
      await expect(tabs).toBeHidden();
      await expect(drawer).toBeHidden();
      await expect(detail.locator('.session-progress-strip')).toBeVisible();
      await expect.poll(async () => (await grid())[1]).toBeGreaterThan(compactGrid[1]);
      assert.equal(fixture.socketRoutes.length, 1, 'Layout changes reuse the connected stream');
      await expect(page.getByRole('button', { name: 'Pause', exact: true })).toBeVisible();
      await capture('focus');

      await detail.getByRole('button', { name: 'Take over', exact: true }).click();
      await terminalGridFits(page, fixture);
      await host.locator('.xterm-helper-textarea').press('Escape');
      await expect.poll(() => fixture.messages.some(m => m.type === 'input' && m.data === '\x1b')).toBe(true);
      await expect(exit).toBeVisible();
      const handBack = detail.getByRole('button', { name: 'In control · hand back', exact: true });
      await expect(handBack).toHaveAttribute('aria-pressed', 'true');
      // The control shrinks under a parked pointer, so its data-tip-t card can
      // reopen there, and an open card takes the first Escape.
      await page.mouse.move(600, 450);
      await handBack.focus();
      await page.keyboard.press('Enter');
      await expect(detail.getByRole('button', { name: 'Take over', exact: true })).toBeFocused();
      await expect(page.locator('#global-tip-t')).toHaveAttribute('aria-hidden', 'true');
      await page.keyboard.press('Escape');
      await expect(focus).toBeFocused();
      await expect.poll(grid).toEqual(compactGrid);

      await details.click();
      await tabs.getByRole('button', { name: 'Activity', exact: true }).click();
      await expect(detail.locator('.stage-ribbon')).toBeVisible();
      await expect(detail.locator('.ticket-detail-rail')).toBeVisible();
      await expect(focus).toBeHidden();
      await tabs.getByRole('button', { name: 'Session', exact: true }).click();
      await expect(drawer).toBeHidden();
      await expect(expand).toBeVisible();

      await details.click();
      await page.locator('.desktop-header').getByRole('button', { name: 'Board', exact: true }).click();
      await expect(detail).toHaveCount(0);
      await openTerminalSubject(page, 'kon-live');
      await expect(drawer).toBeHidden();

      await expand.click();
      await focus.click();
      await page.reload();
      await ready(page);
      await expect(exit).toBeVisible();
      await page.setViewportSize({ width: 768, height: 900 });
      await inViewport(exit);
      await exit.click();
      await expect(collapse).toBeVisible();
      await noPageOverflow(page);
    }, { beforeNavigation: page => page.clock.setFixedTime(new Date(Date.parse(stamp) + 12 * 60 * 1000)) });
  });

  test("Desktop reuses the terminal after dismissing one running ticket's detail and opening another", async t => {
    const next = 'kon-live-next', oldLine = 'first pane only', newLine = 'next pane only';
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, 'kon-live');
      await terminalGridFits(page, fixture);
      const xterm = page.locator('#terminal-session .xterm');
      const palette = () => {
        const term = window.termState.term;
        return [term._core._themeService.colors.ansi[1].css,
          getComputedStyle(term.element.querySelector('.xterm-scrollable-element')).backgroundColor];
      };
      const originalPalette = await page.evaluate(palette);
      await xterm.evaluate((el, oldLine) => {
        el.__keptByTest = true;
        el.parentElement.__firstHost = true;
        const term = termState.term;
        const write = term.write.bind(term);
        term.write = (data, done) => {
          if (typeof data === 'string' || !new TextDecoder().decode(data).includes(oldLine)) return write(data, done);
          // Hold the write callback after parsing to keep the reset behind an in-flight write.
          write(data, () => { window.__releaseOldTerminalWrite = done; });
        };
      }, oldLine);
      const oldSocket = fixture.socketRoutes.at(-1);
      oldSocket.send(Buffer.from(`\x1b[H\x1b[2J${oldLine}\x1b]4;1;#123456\x07\x1b]11;#abcdef\x07\x1b]0;unfinished`));
      await page.waitForFunction(() => window.__releaseOldTerminalWrite);
      assert.deepEqual(await page.evaluate(palette), ['#123456', 'rgb(171, 205, 239)']);

      await page.keyboard.press('Escape');
      await expect(page.locator('#terminal-session')).toHaveCount(0);
      await expect(page.locator('.xterm')).toHaveCount(0);
      await openTerminalSubject(page, next);
      await expect(page.locator('.xterm')).toHaveCount(1);
      assert.equal(await xterm.evaluate(el => el.__keptByTest && !el.parentElement.__firstHost), true);
      const pending = await xterm.evaluate(el => new Promise(resolve => requestAnimationFrame(() => {
        const buffer = termState.term.buffer.active;
        resolve({ visible: getComputedStyle(el).visibility, first: buffer.getLine(buffer.baseY)?.translateToString(true) });
      })));
      assert.deepEqual(pending, { visible: 'hidden', first: oldLine }, 'The next detail must not paint the retained output');
      await page.evaluate(() => window.__releaseOldTerminalWrite());
      await expect(xterm).toBeVisible();
      await page.waitForFunction(line => termState.term.buffer.active.getLine(0)?.translateToString(true) === line, newLine);
      assert.deepEqual(await page.evaluate(palette), originalPalette, 'The next stream starts with the app palette');
      await terminalGridFits(page, fixture);

      await page.getByRole('button', { name: 'Watching · take over', exact: true }).click();
      await page.waitForFunction(() => Alpine.$data(document.body).terminalRW && Alpine.$data(document.body).terminalConnected);
      await xterm.locator('.xterm-helper-textarea').press('q');
      await expect.poll(() => fixture.messages.some(m => m.type === 'input' && m.data === 'q' &&
        m.url.pathname === `/ws/terminal/${next}` && m.url.searchParams.get('rw') === '1')).toBe(true);
    }, { records: [ticket(next, 'Next running fixture', { status: 'in_progress', started_at: stamp, stage: 'code' })],
      terminalSnapshots: { [next]: newLine } });
  });
  for (const width of [390, 1280]) {
    test(`reopening a resumed ticket returns to its live terminal / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const id = 'kon-live';
        const record = fixture.records.get('primary/' + id);
        const connected = () => page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        const publish = () => page.evaluate(ticket => window.__fixtureSSE
          .filter(stream => !stream.closed && stream.url === '/api/events')
          .forEach(stream => stream.emit('ticket_updated', ticket)), record);
        const activity = page.getByRole('button', { name: 'Activity', exact: true }).filter({ visible: true });

        await openTerminalSubject(page, id);
        await connected();
        Object.assign(record, { status: 'paused', execution_active: false });
        record.history.push({ stage: record.stage, started_at: stamp, completed_at: stamp });
        await publish();
        await expect(activity).toHaveAttribute('aria-pressed', 'true');
        await backToBoard(page);
        await openTicket(page, id);
        await expect(activity).toHaveAttribute('aria-pressed', 'true');
        await backToBoard(page);

        Object.assign(record, { status: 'in_progress', execution_active: true });
        await publish();
        await openTicket(page, id);
        const live = page.getByRole('button', { name: width < 768 ? 'Live' : 'Session', exact: true }).filter({ visible: true });
        await expect(live).toHaveAttribute('aria-pressed', 'true');
        await connected();
      });
    });

    test(`pane resets, reply suppression and focus reports / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        await terminalGridFits(page, fixture);
        await page.getByRole('button', { name: width < 768 ? 'Type in terminal' : 'Watching · take over', exact: true })
          .filter({ visible: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalRW && Alpine.$data(document.body).terminalConnected);
        await terminalGridFits(page, fixture);
        const ws = fixture.socketRoutes.at(-1);
        const { cols, rows } = await page.evaluate(() => ({ cols: window.termState.term.cols, rows: window.termState.term.rows }));
        await page.evaluate(({ cols, rows }) => {
          for (let i = 0; i < 2; i++) window.termState.ws.send(JSON.stringify({ type: 'resize', cols, rows }));
        }, { cols, rows });
        await page.waitForFunction(() => window.termState.term.buffer.active.getLine(0)?.translateToString(true) === 'Offline fixture terminal');
        await page.waitForFunction(terminalGrid, { marker: fixture.terminalMarkers.get(ws) });
        const inputCount = () => fixture.messages.filter(message => message.type === 'input').length;
        const before = inputCount();
        const marker = 'queries-processed';
        ws.send(Buffer.from('\x1b[c\x1b[>c\x1b[5n\x1b[6n\x1b[?6n\x1b[4$p\x1b[?25$p'
          + '\x1bP$qm\x1b\\\x1b]4;0;?;1;?\x07\x1b]10;?\x07\x1b]11;?\x07\x1b]12;?\x07'
          + `\x1b[${rows};1H${marker}`));
        await page.waitForFunction(marker => {
          const term = window.termState.term;
          return term.buffer.active.getLine(term.buffer.active.baseY + term.rows - 1)?.translateToString(true) === marker;
        }, marker);
        assert.equal(inputCount(), before, 'terminal queries must not produce input replies');

        ws.send(Buffer.from('old output\r\n'.repeat(5000)));
        ws.send(JSON.stringify({ type: 'reset', cols, rows }));
        ws.send(Buffer.from('fresh snapshot'));
        await page.waitForFunction(() => {
          const term = window.termState.term;
          return term.buffer.active.baseY === 0 && term.buffer.active.getLine(0)?.translateToString(true) === 'fresh snapshot';
        });
        ws.send(Buffer.from('\x1b[?1004h'));
        if (width < 768) await page.locator(terminalSelector).locator('.xterm-screen').click();
        await expect.poll(() => fixture.messages.filter(message => message.type === 'input' && /^\x1b\[[IO]$/.test(message.data)).length).toBeGreaterThan(0);
        assert.equal(fixture.messages.filter(message => message.type === 'input').every(message => message.url.searchParams.get('rw') === '1'), true);
      });
    });
  }
  for (const width of [320, 390, 402]) for (const theme of themes) {
    test(`terminal visible geometry ${width}px / ${theme}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        await visible(page.locator('#terminal-container-mobile .xterm'));
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        assert.ok(await page.locator('#terminal-container-mobile').evaluate(el => el.clientWidth > 0 && el.clientWidth < innerWidth));
        assert.equal(await page.evaluate(() => termState.term.options.scrollback), 5000);
        for (const height of [360, 420, 555, 900]) {
          await visualViewport(page, height, height === 900 ? 0 : 12);
          assert.equal(await page.evaluate(() => innerHeight), 900, 'Only the visual viewport shrinks');
          await terminalRows(page, height, height === 900 ? 0 : 12);
          const status = page.locator('.mobile-detail .mobile-terminal-status');
          await expect(page.locator('.mobile-detail-actions:visible')).toHaveCount(0);
          await page.evaluate(() => { window.__fixtureHoldOpen = true; });
          await mobileTerminalSurface(page).locator('.mobile-reading-bar, .mobile-ticket-route').getByRole('button', { name: 'Back', exact: true }).focus();
          await page.getByRole('button', { name: 'Type in terminal', exact: true }).filter({ visible: true }).click();
          await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
          await mobileTerminalLayout(page, true, height, height === 900 ? 0 : 12);
          assert.equal(await status.textContent(), 'Connecting…');
          await expect(page.locator('.mobile-detail-actions:visible')).toHaveCount(0);
          assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el.readOnly), true);
          const inputs = fixture.messages.filter(message => message.type === 'input').length;
          const keys = page.locator('.mobile-detail .mobile-terminal-keys');
          await essentialTerminalKeys(page);
          for (const button of await keys.getByRole('button').all()) assert.equal(await button.isDisabled(), true);
          await keys.getByRole('button', { name: 'Escape', exact: true }).dispatchEvent('click');
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, inputs);
          await page.locator('#terminal-container-mobile .xterm-screen').click();
          await page.keyboard.type('must-not-send');
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, inputs);
          await terminalRows(page, height, height === 900 ? 0 : 12, false);
          await page.evaluate(() => {
            window.__fixtureHoldOpen = false;
            window.__fixturePendingOpens.splice(0).forEach(open => open());
          });
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el.readOnly), false);
          assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el === document.activeElement), false,
            'A tap during connection must not open the keyboard when readiness changes');
          await terminalRows(page, height, height === 900 ? 0 : 12);
          for (const [name, data] of [['Escape', '\x1b'], ['Tab', '\t'], ['Shift+Tab', '\x1b[Z'],
            ['Up', '\x1b[A'], ['Down', '\x1b[B'], ['Right', '\x1b[C'], ['Left', '\x1b[D'], ['Ctrl+C', '\x03'], ['Enter', '\r']]) {
            await keys.getByRole('button', { name, exact: true }).click();
            await expect.poll(() => fixture.messages.filter(message => message.type === 'input').at(-1)?.data).toBe(data);
            assert.equal(fixture.messages.filter(message => message.type === 'input').at(-1).url.searchParams.get('rw'), '1');
            assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), true);
            assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el === document.activeElement), false);
          }
          await page.locator('#terminal-container-mobile .xterm-screen').click();
          await page.keyboard.type('fixture-input');
          await page.waitForFunction(() => document.activeElement?.classList.contains('xterm-helper-textarea'));
          const done = mobileTerminalDone(page);
          if (height === 420) await page.keyboard.press('Escape');
          else await done.click();
          await page.getByRole('button', { name: 'Type in terminal', exact: true }).filter({ visible: true }).waitFor();
          await mobileTerminalLayout(page, false, height, height === 900 ? 0 : 12);
          assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el === document.activeElement), false);
          assert.equal(new URL(page.url()).hash, '#/t/kon-live');
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Fixture disconnect' });
          await visible(page.locator('.mobile-terminal-pane [role="alert"]'));
          assert.equal(await status.textContent(), 'Disconnected');
          // The error banner changes the container, but only a server reset can resize the grid.
          await terminalRows(page, height, height === 900 ? 0 : 12, false);
          await page.getByRole('button', { name: 'retry connection', exact: true }).filter({ visible: true }).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        }
        assert.ok(fixture.messages.some(message => message.type === 'input' && message.url.searchParams.get('rw') === '1'));
        assert.ok(fixture.messages.some(message => message.type === 'resize' && message.rows >= 8));
        assert.equal(await page.evaluate(() => window.__fixtureSockets.filter(ws => ws.readyState < 2).length), 1);
        for (const height of [360, 420, 555, 900]) {
          await page.setViewportSize({ width, height });
          await visualViewport(page, height);
          await terminalRows(page, height);
        }
        const detail = page.locator('.mobile-detail');
        await expect(detail.locator('.mobile-ticket-id')).toHaveText('kon-live');
        await phoneOutputView(page, 'Stage logs');
        await expect(detail.locator('.mobile-output-segments').getByRole('button', { name: 'Logs', exact: true })).toHaveAttribute('aria-pressed', 'true');
        const stages = detail.getByLabel('Stages and cost estimates');
        await visible(stages);
        assert.equal(await stages.getByRole('button').count(), 3, 'Each stage has one control, including unpriced stages');
        assert.match(await stages.textContent(), /1\/2/);
        await stages.getByRole('button', { name: /^test:/ }).click();
        await expect(detail.locator('.mobile-output-segments').getByRole('button', { name: 'Logs', exact: true })).toHaveAttribute('aria-pressed', 'true');
        await stages.getByRole('button', { name: /^plan:/ }).click();
        await visible(detail.getByText('kon-live plan fixture log revision 0', { exact: true }));
        await stages.getByRole('button', { name: /^code:/ }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).detailTab === 'terminal' && Alpine.$data(document.body).terminalConnected);
        await phoneOutputView(page, 'Stage logs');
        await expect(detail.locator('.mobile-ticket-id')).toHaveText('kon-live');
        await detail.getByRole('button', { name: 'Ticket', exact: true }).click();
        const title = detail.getByRole('region', { name: 'Running ticket overview', exact: true }).getByRole('heading', { level: 1 });
        await expect(title).toBeVisible();
        await expect(title).toHaveText(liveTitle);
        await visible(detail.locator('.mobile-ticket-status-line').getByText(liveAgent, { exact: true }));
        await visible(detail.locator('.mobile-ticket-facts').getByText(liveBranch, { exact: true }));
        const copy = detail.getByRole('button', { name: 'Copy attach command', exact: true });
        await copy.focus();
        await page.keyboard.press('Enter');
        assert.equal(await page.evaluate(() => window.__fixtureCopied), 'kontora attach kon-live');
        await phoneOutputView(page, 'Terminal');
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el.readOnly), true);
        await page.getByRole('button', { name: 'Type in terminal', exact: true }).filter({ visible: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        await mobileTerminalDone(page).click();
        await phoneOutputView(page, 'Stage logs');
        await phoneOutputView(page, 'Terminal');
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        assert.equal(await page.locator('#terminal-container-mobile textarea').evaluate(el => el.readOnly), true);
      });
    });
  }
  for (const width of widths) for (const theme of themes) {
    test(`${width}px / ${theme}`, { timeout: 110000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        // The fixture store deliberately survives to verify persistence.
        t.beforeEach(async () => {
          await page.setViewportSize({ width, height: 900 });
          await page.goto(base, { waitUntil: 'domcontentloaded' });
          await ready(page);
        });
        await t.test('header actions, theme and local assets', async () => {
          for (const name of [width < 768 ? 'More' : 'Cycle theme', 'Assistant', 'New ticket']) {
            await inViewport(page.getByRole('button', { name, exact: true }).filter({ visible: true }));
          }
          await inViewport(width < 768 ? phoneSearch(page) : page.getByRole('textbox', { name: 'Search tickets', exact: true }));
          await expectTheme(page, theme);
          await noPageOverflow(page);
          for (const request of ['GET /api/config', `POST ${boardQueryPath}`, 'GET /api/events']) {
            assert.ok(fixture.requests.includes(request), `Expected intercepted ${request}`);
          }
          assert.ok(!fixture.requests.some(request => /^GET \/api\/(?:tickets(?:\/archived)?|ticket-sources|sources\/[^/]+\/tickets)$/.test(request)));
        });
        await t.test('long identifiers keep ticket actions reachable', async () => {
          await openTicket(page, longID);
          await noPageOverflow(page);
          const run = page.getByRole('button', { name: 'Run…', exact: true }).filter({ visible: true });
          await inViewport(run);
          if (width < 768) {
            await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).click();
            await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Set status', exact: true }).click();
            const moves = page.getByRole('dialog', { name: 'Set status', exact: true });
            const cancel = moves.getByRole('button', { name: 'Cancelled', exact: true });
            await cancel.scrollIntoViewIfNeeded(); await inViewport(cancel);
            await moves.getByRole('button', { name: 'Close', exact: true }).click();
          } else {
            const move = page.getByRole('banner').getByRole('button', { name: /\. Set status$/ });
            await inViewport(move);
            await move.press('Enter');
            await expect(page.getByRole('menu', { name: 'Move to' }).getByRole('menuitemradio', { name: 'Cancelled' })).toBeVisible();
            await page.keyboard.press('Escape');
          }
          const more = width < 768 ? mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true })
            : page.getByRole('banner').getByRole('button', { name: 'More actions', exact: true });
          await inViewport(more);
          await more.click();
          if (width < 768) {
            await visible(page.getByRole('dialog', { name: 'Ticket actions' }));
            await page.keyboard.press('Escape');
          } else {
            await visible(page.getByRole('menu').getByRole('menuitem', { name: 'Delete ticket…', exact: true }));
            await more.click();
          }
          await page.setViewportSize({ width, height: 420 });
          await page.waitForFunction(() => document.documentElement.style.getPropertyValue('--mobile-vv-height') === '420px');
          await inViewport(run);
          if (width >= 768) await inViewport(page.getByRole('banner').getByRole('button', { name: /\. Set status$/ }));
          await inViewport(more);
          await noPageOverflow(page);
        });
        for (const [route, selector] of [
          ['#/new', '[x-model="createForm.title"]'],
          ['#/stats', width < 768 ? '.mobile-stats-header h1' : '.stats-title'],
          ['#/automations', '.automations-list-header .stats-title, .automations-list .mobile-management-heading h1'],
          ['#/archive', '[aria-label="Filter archive"], [aria-label="Search archive"]'],
          ['#/settings', '[aria-label="Search settings"]'],
        ]) {
          await t.test(`${route} renders and reloads`, async () => {
            const canonicalRoute = route === '#/settings' ? '#/settings/general' : route;
            await routeTo(page, route);
            await visible(page.locator(`${selector}:visible`).first());
            await noPageOverflow(page);
            await page.reload({ waitUntil: 'domcontentloaded' });
            await ready(page);
            await visible(page.locator(`${selector}:visible`).first());
            assert.equal(new URL(page.url()).hash, canonicalRoute);
            await noPageOverflow(page);
            await page.goBack();
            await page.waitForFunction(() => Alpine.$data(document.body).currentView === 'board');
            await ready(page);
            assert.equal(new URL(page.url()).hash, '#/');
            assert.equal(await page.evaluate(() => Alpine.$data(document.body)._statsTimer), null);
            await page.goForward();
            await visible(page.locator(`${selector}:visible`).first());
            await ready(page);
            assert.equal(new URL(page.url()).hash, canonicalRoute);
            await noPageOverflow(page);
          });
        }
        await t.test('Archive detail keeps its route before opening a running Board ticket', async () => {
          await routeTo(page, '#/archive');
          await page.getByRole('region', { name: 'Archived tickets', exact: true }).getByTitle('Archived fixture', { exact: true }).click();
          await visible(page.locator('.archive-detail:visible'));
          await page.waitForFunction(() => !Alpine.$data(document.body).archiveDetailLoading);
          assert.equal(new URL(page.url()).hash, '#/archive/t/kon-archived');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).archiveDetailOpen()), true);
          const detail = page.locator('.archive-detail');
          await inViewport(page.getByRole('button', { name: /^Restore(?: to board)?$/ }));
          await inViewport(page.getByRole('button', { name: 'Back to archive', exact: true }));
          await inViewport(page.getByRole('button', { name: 'Copy ID', exact: true }));
          await expectFitsInline(detail);
          await noPageOverflow(page);
          await openTerminalSubject(page, 'kon-live');
          await visible(page.locator('#terminal-session:visible .xterm, #terminal-container-mobile:visible .xterm'));
          assert.equal(await page.evaluate(() => Alpine.$data(document.body)._archiveDetailId), null);
          assert.equal(new URL(page.url()).hash, '#/t/kon-live');
          assert.equal(await page.locator('.xterm:visible').count(), 1);
        });
        await t.test('default creation saves a draft without pickup', async () => {
          const priorWrites = fixture.mutations.length;
          const priorEnqueued = fixture.enqueued.length;
          await backToBoard(page);
          await page.getByRole('button', { name: 'New ticket', exact: true }).filter({ visible: true }).click();
          await model(page, 'createForm.title').fill('Created in browser');
          const path = await openNewPath(page);
          await expect(path).toHaveValue('');
          await newView(page).getByRole('button', { name: /^Fixture repository / }).click();
          await expect(newProject(page)).toHaveAccessibleName('Project Fixture repository');
          await (await openNewPath(page)).fill('/fixtures/unlisted-repository');
          await model(page, 'createForm.body').fill('Browser acceptance criteria.');
          const submit = page.getByRole('button', { name: 'Save draft', exact: true });
          await submit.scrollIntoViewIfNeeded();
          await inViewport(submit);
          await Promise.all([
            page.waitForResponse(r => r.url() === base + '/api/tickets' && r.request().method() === 'POST'),
            submit.click(),
          ]);
          assert.equal(fixture.mutations.length, priorWrites + 1);
          assert.equal(fixture.enqueued.length, priorEnqueued);
          const mutation = fixture.mutations.at(-1);
          assert.equal(mutation.method, 'POST');
          assert.equal(mutation.path, '/api/tickets');
          assert.equal(mutation.body.status, 'open');
          assert.equal(mutation.body.scheduled_at, undefined);
          assert.ok(mutation);
          assert.equal(mutation.body.title, 'Created in browser');
          assert.equal(mutation.body.body, 'Browser acceptance criteria.');
          assert.equal(mutation.body.path, '/fixtures/unlisted-repository');
          await page.waitForURL('**/#/');
          await ready(page);
          await page.reload({ waitUntil: 'domcontentloaded' });
          await openTicket(page, mutation.ticket.id);
          await visible(page.getByRole('heading', { name: /Created in browser$/ }));
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket.status), 'open');
        });
        await t.test('scheduled creation validates the input and persists an open ticket', async () => {
          const priorWrites = fixture.mutations.length;
          await routeTo(page, '#/new');
          await model(page, 'createForm.title').fill('Scheduled browser fixture');
          await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
          await page.getByRole('button', { name: 'Pick a time', exact: true }).click();
          await expect(page.getByText('Enter a future date and local time (YYYY-MM-DD HH:MM), or a delay such as 24h.', { exact: true })).toBeVisible();
          await model(page, 'createForm.scheduled_at').fill('not a time');
          assert.equal(new URL(page.url()).hash, '#/new', 'Scheduling uses the full New route');
          const submit = page.locator('#new-view').getByRole('button', { name: 'Schedule ticket', exact: true });
          await expect(submit).toBeDisabled();
          assert.equal(fixture.mutations.length, priorWrites, 'Invalid schedules cannot be submitted');
          await model(page, 'createForm.scheduled_at').fill('2099-09-01 09:00');
          await expect(submit).toBeEnabled();
          await submit.scrollIntoViewIfNeeded();
          await inViewport(submit);
          await Promise.all([
            page.waitForResponse(r => r.url() === base + '/api/tickets' && r.request().method() === 'POST'),
            submit.click(),
          ]);
          const mutation = fixture.mutations.find(m => m.body.title === 'Scheduled browser fixture');
          assert.equal(mutation?.body.status, 'open');
          assert.equal(mutation.body.scheduled_at, '2099-09-01T09:00:00Z');
          await page.waitForURL('**/#/');
          await page.reload({ waitUntil: 'domcontentloaded' });
          await openTicket(page, mutation.ticket.id);
          await visible(page.getByRole('heading', { name: /Scheduled browser fixture$/ }));
          const saved = await page.evaluate(() => ({ status: Alpine.$data(document.body).selectedTicket.status, scheduled_at: Alpine.$data(document.body).selectedTicket.scheduled_at }));
          assert.deepEqual(saved, { status: 'open', scheduled_at: mutation.body.scheduled_at });
          assert.equal(fixture.mutations.length, priorWrites + 1, 'Scheduled creation persists without an init, run or queue mutation');
        });
        await t.test('combined board card selection keeps namesakes distinct', async () => {
          await backToBoard(page);
          assert.equal(await page.getByRole('combobox', { name: 'Filter by ticket folder', exact: true }).count(), 0);
          if (width < 768) await phoneSearch(page).fill('kon-draft'); // Both namesakes, even past the four-card Open preview.
          const namesake = width < 768 ? phoneRow(page, `${source}/kon-draft`)
            : page.locator('[data-ticket-id="secondary/kon-draft"]:visible');
          await visible(namesake);
          const primary = width < 768 ? phoneRow(page, 'kon-draft')
            : page.locator('[data-ticket-id="kon-draft"]:visible');
          await visible(primary);
          await namesake.click();
          await page.waitForURL('**/#/s/secondary/t/kon-draft');
          await ready(page);
          assert.equal(new URL(page.url()).hash, '#/s/secondary/t/kon-draft');
          await backToBoard(page);
          await primary.click();
          await page.waitForURL('**/#/t/kon-draft');
          await ready(page);
          assert.equal(new URL(page.url()).hash, '#/t/kon-draft');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket?.title), 'Primary draft');
          await backToBoard(page);
        });
        await t.test('primary description editing saves without replacing notes', async () => {
          await backToBoard(page);
          await openTicket(page, 'kon-draft');
          const preview = width < 768 ? mobileDetail(page).getByRole('button', { name: 'Edit description', exact: true })
            : page.locator('[x-ref="bodyPreview"]:visible');
          await preview.click();
          const editor = model(page, 'editForm.body');
          await editor.fill('Edited primary description.\n\n' + 'long-token-'.repeat(20));
          await editor.blur();
          await page.waitForFunction(() => Alpine.$data(document.body).selectedTicket?.description?.startsWith('Edited primary description.'));
          assert.equal(fixture.records.get('primary/kon-draft').description_tail, tail);
          assert.ok(fixture.records.get('primary/kon-draft').body.endsWith(tail));
          await backToBoard(page);
          await openTicket(page, 'kon-draft');
          await preview.click();
          assert.ok((await editor.inputValue()).startsWith('Edited primary description.'));
          await noPageOverflow(page);
        });
        await t.test('source-qualified description saves preserve the tail across reopen', async () => {
          await backToBoard(page);
          const primaryBefore = structuredClone(fixture.records.get('primary/kon-draft'));
          await openTicket(page, 'kon-draft', source);
          const preview = page.locator('[x-ref="bodyPreview"]:visible');
          const editor = model(page, 'editForm.body');
          await visible(editor.or(preview));
          if (await preview.isVisible()) await preview.click();
          await editor.fill('Edited secondary description.\n\n' + 'long-token-'.repeat(20));
          await editor.blur();
          await page.waitForFunction(() => {
            const app = Alpine.$data(document.body);
            return app.selectedTicket?.description?.startsWith('Edited secondary description.') && !app.editSubmitting;
          });
          assert.deepEqual(fixture.records.get('primary/kon-draft'), primaryBefore);
          const saved = fixture.records.get(`${source}/kon-draft`);
          assert.equal(saved.description_tail, tail);
          assert.ok(saved.body.endsWith(tail));
          assert.ok(fixture.mutations.some(m => m.method === 'PUT' && m.path === `/api/sources/${source}/tickets/kon-draft`));
          await backToBoard(page);
          await openTicket(page, 'kon-draft', source);
          await visible(editor.or(preview));
          if (await preview.isVisible()) await preview.click();
          assert.ok((await editor.inputValue()).startsWith('Edited secondary description.'));
          await noPageOverflow(page);
        });
        await t.test('init dialog owns focus and Escape closes it', async () => {
          await openTicketStartForm(page, 'kon-draft');
          const dialog = page.getByRole('dialog', { name: /Primary draft$/ });
          await visible(dialog);
          await inViewport(dialog);
          await page.waitForFunction(() => document.activeElement?.closest('[aria-labelledby="init-modal-title"]'));
          await page.keyboard.press('Escape');
          await dialog.waitFor({ state: 'hidden' });
        });
        await t.test('navigation dialog traps focus and restores its trigger', async () => {
          await backToBoard(page);
          const trigger = width < 768 ? page.getByRole('button', { name: 'Filters', exact: true })
            : page.getByRole('button', { name: 'Open command palette', exact: true }).filter({ visible: true });
          await trigger.focus();
          await trigger.press('Enter');
          const dialog = page.getByRole('dialog', { name: width < 768 ? 'Ticket filters' : 'Command palette', exact: true });
          await inViewport(dialog);
          await page.waitForFunction(() => document.activeElement?.closest('[role="dialog"]'));
          for (const key of ['Tab', 'Shift+Tab']) for (let i = 0; i < 12; i++) {
            await page.keyboard.press(key);
            assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), 'Tab must stay in modal');
          }
          // Tab drills into actions/schedule in the desktop palette. Escape
          // pops those scopes before closing; the phone sheet closes in one.
          for (let i = 0; i < (width < 768 ? 1 : 3) && await dialog.isVisible(); i++) {
            await page.keyboard.press('Escape');
          }
          await dialog.waitFor({ state: 'hidden' });
          await expect(trigger, 'Closing restores trigger focus').toBeFocused();
        });
        await t.test('repeated ticket and epic panels keep offline terminal grids contained', async () => {
          const socketsBefore = fixture.sockets.length;
          for (const id of terminalSubjects) for (let repeat = 0; repeat < 3; repeat++) {
            await backToBoard(page);
            await openTerminalSubject(page, id);
            const terminal = page.locator(terminalSelector);
            await terminalGridFits(page, fixture);
            await inViewport(terminal);
            if (width >= 768 && repeat === 0) {
              await page.getByRole('button', { name: 'Watching · take over', exact: true }).click();
              await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected &&
                new URL(window.termState.ws.url).searchParams.get('rw') === '1');
              await terminalGridFits(page, fixture);
              const decoration = await terminal.evaluate(host => {
                const frame = host.parentElement, css = getComputedStyle(host), outer = getComputedStyle(frame);
                return { hostPadding: [css.paddingTop, css.paddingRight, css.paddingBottom, css.paddingLeft],
                  hostBorder: [css.borderTopWidth, css.borderRightWidth, css.borderBottomWidth, css.borderLeftWidth],
                  frameRing: frame.classList.contains('ring-1'), frameShadow: outer.boxShadow,
                  framePadding: [outer.paddingTop, outer.paddingRight], frameBorder: outer.borderTopWidth };
              });
              assert.deepEqual(decoration.hostPadding, ['0px', '0px', '0px', '0px']);
              assert.deepEqual(decoration.hostBorder, ['0px', '0px', '0px', '0px']);
              // The desktop ticket Session frame is borderless and marks control with an inset shadow.
              const ticketSession = id !== supervisorID;
              assert.equal(decoration.frameRing, !ticketSession);
              assert.notEqual(decoration.frameShadow, 'none');
              assert.deepEqual(decoration.framePadding, ticketSession ? ['10px', '18px'] : ['14px', '18px']);
              assert.equal(decoration.frameBorder, ticketSession ? '0px' : '1px');
              await page.getByRole('button', { name: 'Activity', exact: true }).click();
              await page.getByRole('button', { name: 'Session', exact: true }).click();
              await terminalGridFits(page, fixture);
            }
            await backToBoard(page);
            await page.locator('.xterm:visible').waitFor({ state: 'hidden' });
            await openTicket(page, 'kon-draft', source);
            await visible(model(page, 'editForm.body').or(page.locator('[x-ref="bodyPreview"]:visible')));
          }
          assert.ok(fixture.sockets.length >= socketsBefore + 6, 'Each panel reopened an intercepted terminal');
          await backToBoard(page);
          await noPageOverflow(page);
        });
        await t.test('completed runs and passive epic routes', async () => {
          await backToBoard(page);
          await openTicket(page, 'kon-done');
          if (width < 768) {
            await page.getByRole('button', { name: 'Ticket', exact: true }).click();
            await visible(page.getByText('Second code run complete.', { exact: true }).filter({ visible: true }));
          } else {
            const rows = page.locator('.runs-rail .run-row:visible');
            await visible(rows.first());
            assert.equal(await rows.count(), 2, 'Repeated code runs have their own rows');
            const shown = page.locator('[data-overview-run]');
            await expect(shown.locator('.overview-run-head')).toContainText('attempt 2');
            await visible(shown.getByText('Second code run complete.', { exact: true }));
            await rows.first().click();
            await expect(shown.locator('.overview-run-head')).toContainText('attempt 1');
            await visible(shown.getByText('First code run needs changes.', { exact: true }));
            await expect(shown.getByText('Second code run complete.', { exact: true })).toHaveCount(0);
          }
          const socketsBefore = fixture.sockets.length;
          await backToBoard(page);
          await routeTo(page, '#/e/kon-epic');
          await visible(page.getByRole('heading', { name: /Passive fixture epic$/ }).first());
          assert.equal(fixture.sockets.length, socketsBefore, 'Passive epic must never attach a terminal');
          await noPageOverflow(page);
        });
      });
    });
  }
  for (const width of [390, 1024, 1280]) for (const theme of themes) {
    test(`Archive Back resumes retained outputs / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        const phone = width < 768;
        const id = phone ? 'kon-done' : 'kon-live';
        await openTicket(page, id);
        await ready(page);
        if (phone) await phoneOutputView(page, 'Stage logs');
        else await page.getByRole('button', { name: 'Activity', exact: true }).click();
        if (phone) await page.getByLabel('Stages and cost estimates').getByRole('button', { name: /^plan:/ }).click();
        const output = revision => page.getByText(phone
          ? `${id} plan fixture log revision ${revision}` : `Fixture activity revision ${revision}`, { exact: true }).filter({ visible: true });
        await visible(output(0));
        const endpoint = `GET /api/tickets/${id}/${phone ? 'logs' : 'activity'}`;
        for (const revision of [1, 2]) {
          await routeTo(page, '#/archive');
          await visible(page.getByRole(phone ? 'searchbox' : 'textbox', { name: phone ? 'Search archive' : 'Filter archive', exact: true }));
          const before = fixture.requests.filter(request => request === endpoint).length;
          fixture.behavior.outputRevision = revision;
          await page.goBack();
          await visible(output(revision));
          assert.equal(new URL(page.url()).hash, `#/t/${id}`);
          assert.ok(fixture.requests.filter(request => request === endpoint).length > before, 'Return reloads the retained output');
          if (!phone) {
            await page.waitForFunction(() => Alpine.$data(document.body)._activityPoll !== null);
            await page.waitForRequest(request => new URL(request.url()).pathname === `/api/tickets/${id}/activity`, { timeout: 6000 });
          }
        }
        await backToBoard(page);
        await openTicket(page, 'kon-live');
        // A previously visited ticket now restores its local panel. Select the
        // live session explicitly before testing terminal reconnection on Back.
        if (phone) await phoneOutputView(page, 'Terminal');
        else await page.getByRole('button', { name: 'Session', exact: true }).click();
        const terminal = page.locator('#terminal-session:visible, #terminal-container-mobile:visible');
        await visible(terminal.locator('.xterm'));
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        for (let repeat = 0; repeat < 2; repeat++) {
          await routeTo(page, '#/archive');
          await visible(page.getByRole(phone ? 'searchbox' : 'textbox', { name: phone ? 'Search archive' : 'Filter archive', exact: true }));
          const sockets = fixture.sockets.length;
          await page.goBack();
          await visible(terminal.locator('.xterm'));
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          assert.ok(fixture.sockets.length > sockets, 'Return reconnects the retained terminal');
          assert.equal(await page.locator('.xterm:visible').count(), 1);
          await inViewport(terminal);
        }
        await noPageOverflow(page);
      });
    });

    test(`filtered compact Settings exposes its query and clear / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async page => {
        await page.setViewportSize({ width: 1280, height: 900 });
        await routeTo(page, '#/settings');
        await page.getByRole('navigation', { name: 'Settings sections', exact: true }).getByText(/^general$/i).click();
        const desktopSearch = page.getByRole('searchbox', { name: 'Search settings', exact: true });
        await desktopSearch.fill('branch_prefix');
        await visible(page.getByRole('region', { name: 'Settings search results' }));
        await page.locator('#gen-max_concurrent_agents').waitFor({ state: 'hidden' });
        for (const compactWidth of [...new Set([width <= 1100 ? width : 1100, 390])]) {
          await page.setViewportSize({ width: compactWidth, height: 900 });
          const search = page.getByRole('searchbox', { name: 'Search settings', exact: true });
          await inViewport(search);
          assert.equal(await search.inputValue(), 'branch_prefix');
          const clear = page.getByRole('button', { name: 'Clear settings search', exact: true });
          await inViewport(clear);
          await clear.click();
          assert.equal(await search.inputValue(), '');
          await visible(page.locator('#gen-max_concurrent_agents:visible'));
          await search.fill('branch_prefix');
          await page.locator('#gen-max_concurrent_agents').waitFor({ state: 'hidden' });
          await noPageOverflow(page);
        }
        await page.setViewportSize({ width: 1280, height: 900 });
        assert.equal(await desktopSearch.inputValue(), 'branch_prefix');
      });
    });
  }
  test('fixture teardown unloads polling pages before disabling interception', async t => {
    const context = await browser.newContext({ serviceWorkers: 'block' });
    const session = fixtureSession(context, fixtureEnvironment, {
      themePreference: 'dark', testName: t.fullName,
      beforeNavigation: async page => {
        assert.equal(page.url(), 'about:blank');
        await page.addInitScript(() => { window.__beforeNavigation = true; });
      },
      beforeReady: async page => {
        assert.equal(new URL(page.url()).origin, base);
        assert.equal(await page.evaluate(() => window.__beforeNavigation), true);
      },
    });
    const { fixture } = session;
    const pages = [];
    try {
      const app = await session.preparePage();
      await session.navigate(app);
      pages.push(app);
      for (let i = 0; i < 2; i++) {
        const page = await context.newPage();
        pages.push(page);
        // A minimal document isolates fixture disposal from application cleanup.
        await page.route(base + '/fixture-teardown', route => route.fulfill({ contentType: 'text/html', body: '<body>Polling fixture</body>' }));
        await page.goto(base + '/fixture-teardown');
        await page.evaluate(async () => {
          const poll = () => fetch('/api/tickets/kon-live/activity?stage=code&run=0&log_tail_bytes=262144').catch(() => {});
          await poll();
          setInterval(poll, 1);
        });
      }
      assert.ok(fixture.requests.filter(request => request === 'GET /api/tickets/kon-live/activity').length >= 2);
      const held = fixture.holdRead('/api/assistant');
      const first = pages[1].evaluate(async path => (await fetch(path)).status, held.path);
      try {
        await Promise.race([held.started, first]);
        const state = await pages[1].evaluate(async path => {
          let done = false;
          window.__fixtureDrain = window.__fixtureDrainStartupReads().then(() => { done = true; });
          const next = await fetch(path).then(() => 'sent', error => error.name);
          return { done, next };
        }, held.path);
        assert.deepEqual(state, { done: false, next: 'AbortError' });
      } finally { held.release(); }
      assert.equal(await first, 200);
      await pages[1].evaluate(() => window.__fixtureDrain);
      await session.unload();
      assert.ok(pages.every(page => !page.isClosed() && page.url() === 'about:blank'));
    } finally {
      await closeFixtureContext(context);
    }
  });
  test('the harness permits only same-origin GET navigations for Blob requests', async () => {
    const fixture = fixtures();
    let handler;
    // Chromium can resolve Blob URLs without routing them, so exercise the handler directly.
    await fixture.install({
      route: async (pattern, callback) => { assert.equal(pattern, '**/*'); handler = callback; },
      routeWebSocket: async () => {},
      addInitScript: async () => {},
      exposeBinding: async (name, callback) => {
        assert.equal(name, '__fixtureDecode');
        assert.equal(typeof callback, 'function');
      },
    });
    const local = `blob:${base}/01234567-89ab-4cde-8f01-23456789abcd`;
    for (const { url, method, navigation, allowed } of [
      { url: local, method: 'GET', navigation: true, allowed: true },
      { url: local, method: 'GET', navigation: false, allowed: false },
      { url: local, method: 'POST', navigation: true, allowed: false },
      { url: 'blob:https://external.invalid/fixture', method: 'GET', navigation: true, allowed: false },
      { url: 'blob:null/fixture', method: 'GET', navigation: true, allowed: false },
    ]) {
      const actions = [], violations = fixture.violations.length;
      await handler({
        request: () => ({ url: () => url, method: () => method, isNavigationRequest: () => navigation }),
        continue: async () => { actions.push('continue'); },
        abort: async reason => { actions.push(reason); },
      });
      const label = `${method} ${url} navigation=${navigation}`;
      assert.deepEqual(actions, [allowed ? 'continue' : 'blockedbyclient'], label);
      assert.equal(fixture.violations.length, violations + (allowed ? 0 : 1), label);
    }
  });
  test('the harness rejects unmodelled API, asset, external HTTP and WebSocket requests', async () => {
    const context = await browser.newContext({ serviceWorkers: 'block' });
    const fixture = fixtures();
    await fixture.install(context);
    const page = await context.newPage();
    try {
      // about:blank has no document CSP, so these exercise the interceptor,
      // not just the application's self-only CSP. Nothing reaches a server.
      for (const url of [base + '/api/not-a-fixture', base + '/not-an-asset', 'https://external.invalid/not-allowed']) {
        await page.evaluate(url => fetch(url).catch(() => {}), url);
      }
      await page.evaluate(() => new Promise(resolve => {
        const ws = new WebSocket('ws://external.invalid/not-allowed');
        ws.onclose = ws.onerror = () => resolve();
      }));
      assert.equal(fixture.violations.length, 4);
      assert.ok(fixture.violations.some(message => message.includes('Unmodelled API')));
      assert.ok(fixture.violations.some(message => message.includes('Unknown asset')));
      assert.ok(fixture.violations.some(message => message.includes('External request')));
      assert.equal(fixture.sockets.length, 0);
    } finally {
      await closeFixtureContext(context);
    }
  });
  for (const theme of themes) {
    test(`native phone forms, picker focus and short viewport / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        const opener = page.getByRole('button', { name: 'New ticket', exact: true }).filter({ visible: true });
        await opener.click();
        await page.waitForURL('**/#/new');
        const dialog = newView(page);
        const submit = dialog.locator('button[type="submit"]');
        await expect(submit).toHaveCount(1);
        await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(1);
        await expect(dialog.locator('select')).toHaveCount(0);
        assert.ok(await submit.isDisabled());
        await page.setViewportSize({ width: 390, height: 340 });
        await page.waitForFunction(() => document.documentElement.style.getPropertyValue('--mobile-vv-height') === '340px');
        await page.getByRole('button', { name: 'Cancel', exact: true }).filter({ visible: true }).focus();
        await inViewport(page.locator(':focus'));
        await page.setViewportSize({ width: 390, height: 900 });
        assert.ok(await model(page, 'createForm.title').getAttribute('required') !== null);
        await model(page, 'createForm.title').fill('Native scheduled fixture');
        await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
        await dialog.getByRole('button', { name: 'Pick a time', exact: true }).click();
        const date = page.getByRole('textbox', { name: 'Scheduled date and time or delay', exact: true });
        await date.fill('2099-09-01 09:00');
        await date.blur();
        await model(page, 'createForm.body').fill('Keep this draft while the viewport shrinks.');
        await page.setViewportSize({ width: 390, height: 340 });
        await page.waitForFunction(() => document.documentElement.style.getPropertyValue('--mobile-vv-height') === '340px');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).isMobile), true);
        await submit.focus();
        await submit.scrollIntoViewIfNeeded();
        await inViewport(submit);
        assert.equal(await model(page, 'createForm.body').inputValue(), 'Keep this draft while the viewport shrinks.');
        const picker = page.locator('#new-agent');
        await picker.scrollIntoViewIfNeeded();
        await picker.click();
        const panel = page.locator('#agent-picker-create');
        await visible(panel);
        await inViewport(panel);
        await page.waitForFunction(() => !!document.activeElement?.closest('[data-agent-picker-panel]'));
        await page.keyboard.press('Escape');
        await page.waitForFunction(() => !document.querySelector('#agent-picker-create')?.matches(':popover-open'));
        assert.ok(await dialog.isVisible(), 'Escape closes the picker, not the New page');
        assert.ok(await picker.evaluate(el => el === document.activeElement));
        fixture.behavior.createFailure = '<img src=x onerror=alert(1)> Request failed';
        await submit.scrollIntoViewIfNeeded();
        await submit.click();
        const error = dialog.locator('[x-text="createError"]');
        await visible(error);
        await error.scrollIntoViewIfNeeded();
        await inViewport(error);
        assert.equal(await error.textContent(), fixture.behavior.createFailure);
        assert.equal(await error.locator('img').count(), 0, 'Server text must not become markup');
        assert.equal(fixture.mutations.length, 0);
        fixture.behavior.createFailure = null;
        await submit.click();
        await page.waitForURL('**/#/');
        const scheduled = fixture.mutations.find(m => m.body.title === 'Native scheduled fixture');
        assert.equal(scheduled.body.scheduled_at, '2099-09-01T09:00:00Z');
        assert.equal(scheduled.body.status, 'open');
        await page.setViewportSize({ width: 390, height: 900 });
        await opener.click();
        await model(page, 'createForm.title').fill('Cleared phone schedule');
        await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
        await dialog.getByRole('button', { name: 'Pick a time', exact: true }).click();
        await date.fill('2099-09-01 09:00');
        await date.blur();
        await dialog.getByRole('button', { name: 'Not scheduled', exact: true }).click();
        await dialog.getByText('Queue it', { exact: true }).click();
        await submit.click();
        await page.waitForURL('**/#/');
        const cleared = fixture.mutations.find(m => m.body.title === 'Cleared phone schedule');
        assert.equal(cleared.body.status, 'todo');
        assert.equal('scheduled_at' in cleared.body, false);
        await opener.click();
        await model(page, 'createForm.title').fill('Epic ignores old schedule');
        await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
        await dialog.getByRole('button', { name: 'Pick a time', exact: true }).click();
        await date.fill('2099-09-01 09:00');
        await date.blur();
        await dialog.getByRole('button', { name: 'Kind Ticket', exact: true }).click();
        await dialog.getByRole('button', { name: 'Epic', exact: true }).click();
        await submit.click();
        await page.waitForURL('**/#/');
        const epic = fixture.mutations.find(m => m.body.title === 'Epic ignores old schedule');
        assert.equal(epic.body.status, 'open');
        assert.equal('scheduled_at' in epic.body, false);
        assert.equal('pipeline' in epic.body, false);
        // Pending submissions and repeated New entry are covered by the full-New matrix.
        await page.setViewportSize({ width: 390, height: 900 });
        await openTicket(page, 'kon-draft');
        await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).click();
        await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Schedule…', exact: true }).click();
        const schedule = page.getByRole('dialog', { name: 'Start later', exact: true });
        const field = schedule.getByRole('textbox', { name: 'Start date or duration', exact: true });
        await field.fill('2h');
        await page.setViewportSize({ width: 390, height: 340 });
        await page.waitForFunction(() => document.documentElement.style.getPropertyValue('--mobile-vv-height') === '340px');
        await field.scrollIntoViewIfNeeded();
        await inViewport(field);
        const saveSchedule = schedule.getByRole('button', { name: 'schedule', exact: true });
        await saveSchedule.scrollIntoViewIfNeeded();
        await inViewport(saveSchedule);
        assert.equal(await saveSchedule.isDisabled(), false);
        await schedule.getByRole('button', { name: 'Close', exact: true }).focus();
        await page.keyboard.press('Shift+Tab');
        await inViewport(page.locator(':focus'));
        await expect(saveSchedule).toBeFocused();
        await page.keyboard.press('Escape');
        await schedule.waitFor({ state: 'hidden' });
        await noPageOverflow(page);
      });
    });

    test(`dirty phone Settings resumes exact routes and handles failed Save / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        let attempt = 0;
        for (const destination of ['#/t/kon-live', '#/s/secondary/t/kon-draft', '#/e/kon-epic']) {
          const prefix = 'unsaved-prefix-' + attempt++;
          await routeTo(page, '#/settings');
          await settingsSection(page, 'general');
          await openSettingsDetails(page.locator('#gen-branch_prefix'));
          await page.locator('#gen-branch_prefix').fill(prefix);
          await page.evaluate(route => { location.hash = route; }, destination);
          const guard = page.getByRole('dialog', { name: 'Leave settings?' });
          await visible(guard);
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).currentView), 'settings');
          await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
          await guard.waitFor({ state: 'hidden' });
          assert.equal(new URL(page.url()).hash, '#/settings/general');
          assert.equal(await page.locator('#gen-branch_prefix').inputValue(), prefix);
          await page.evaluate(route => { location.hash = route; }, destination);
          await visible(guard);
          fixture.behavior.saveFailure = 'Fixture save refused';
          await guard.getByRole('button', { name: 'save & leave', exact: true }).click();
          await visible(guard.getByText(/Fixture save refused/));
          assert.equal(new URL(page.url()).hash, '#/settings/general');
          fixture.behavior.saveFailure = null;
          await guard.getByRole('button', { name: 'save & leave', exact: true }).click();
          await guard.waitFor({ state: 'hidden' });
          await page.waitForURL('**/' + destination);
          assert.equal(new URL(page.url()).hash, destination);
          if (destination.includes('kon-live')) {
            await phoneOutputView(page, 'Terminal');
            await visible(page.locator('#terminal-container-mobile .xterm'));
            assert.equal(await page.locator('.xterm:visible').count(), 1);
          }
          await backToBoard(page);
        }
      });
    });

    test(`assistant phone page has one header and one scroll region per view / ${theme}`, async t => {
      await withPage(t, 390, theme, async page => {
        const opener = phoneDestination(page, 'Assistant');
        await opener.tap();
        const dialog = assistantPage(page);
        const tabs = dialog.getByRole('navigation', { name: 'Assistant views', exact: true });
        const composer = dialog.getByRole('combobox', { name: 'Message the assistant', exact: true });
        await expect(dialog.getByRole('heading', { name: 'Assistant', exact: true })).toBeFocused();
        await expect(opener).toHaveAttribute('aria-current', 'page');
        await expect(page.getByRole('dialog', { name: 'Assistant', exact: true })).toHaveCount(0);
        await expect(dialog.locator('header:visible')).toHaveCount(1);
        await expect(dialog.getByRole('heading')).toHaveCount(1);
        for (const [index, name] of ['Chat', 'History', 'Inbox', 'Chat'].entries()) {
          await tabs.getByRole('button', { name, exact: true }).tap();
          const scroll = dialog.locator('[data-assistant-scroll]:visible');
          await expect(scroll).toHaveAttribute('data-assistant-scroll', name.toLowerCase());
          assert.ok((await scroll.boundingBox()).height > 80);
          await expect(dialog.locator('[data-assistant-scroll]:visible')).toHaveCount(1);
          if (name === 'Chat') {
            if (index === 0) {
              await expect(dialog.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
              await composer.fill('An unsent draft');
            }
            await expect(composer).toHaveValue('An unsent draft');
            await inViewport(composer);
            await inViewport(dialog.getByRole('button', { name: 'Send', exact: true }));
          } else {
            await expect(composer).toHaveCount(0);
            if (name === 'History') await visible(dialog.getByText('No chats yet.', { exact: true }));
            else await visible(dialog.getByRole('region', { name: 'Shared companion inbox', exact: true }));
          }
        }
        await phoneDestination(page, 'Tickets').tap();
        await expect(dialog).toBeHidden();
        await noPageOverflow(page);
      }, { height: 420, hasTouch: true });
    });
  }
  test('assistant phone ticket menu routes to contextual approval and Back preserves the ticket tab', async t => {
    const options = parityAssistantOptions();
    options.assistantThreads[0].events.unshift(...Array.from({ length: 12 }, (_, i) => ({
      kind: 'text', text: `Earlier recorded reply ${i + 1}.`, time: stamp,
    })));
    await withPage(t, 320, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      const hash = new URL(page.url()).hash;
      const detail = page.locator('.mobile-detail');
      await detailPanel(page, 'Notes');
      const openFromMenu = async () => {
        await detail.getByRole('button', { name: /^(Ticket menu|Actions)$/ }).tap();
        await page.getByRole('dialog', { name: 'Ticket actions', exact: true }).getByRole('button', { name: 'Assistant', exact: true }).tap();
      };
      await openFromMenu();
      await page.waitForURL('**/#/assistant?ticket=kon-draft');
      const dialog = assistantPage(page);
      await expect(dialog.locator('.assistant-context')).toContainText('kon-draft');
      await expect(detail).toBeHidden();
      const transcript = dialog.getByRole('region', { name: 'Chat transcript', exact: true });
      const composer = dialog.getByRole('combobox', { name: 'Message the assistant', exact: true });
      const approve = dialog.getByRole('button', { name: 'Approve', exact: true });
      const skip = dialog.getByRole('button', { name: 'Skip', exact: true });
      await expect(approve).toBeInViewport({ ratio: 1 });
      assert.ok(await transcript.evaluate(el => el.scrollHeight > el.clientHeight));
      const proposal = dialog.locator('#assistant-page-proposal');
      await proposal.locator('summary').tap();
      await expect(proposal.getByText('move_ticket', { exact: true })).toBeVisible();
      await proposal.locator('summary').tap();
      await composer.tap();
      await composer.fill('Keep the current draft');
      await visualViewport(page, 320, 8);
      await expect.poll(() => dialog.evaluate(el => {
        const box = el.getBoundingClientRect();
        return [box.y, box.height];
      })).toEqual([8, 320]);
      await expect(composer).toBeFocused();
      for (const control of [dialog.locator('.mobile-assistant-pill'), approve, skip, dialog.getByRole('button', { name: 'Send', exact: true })]) {
        await control.scrollIntoViewIfNeeded();
        await expect.poll(() => control.evaluate(el => {
          const box = el.getBoundingClientRect();
          return box.width >= 44 && box.height >= 44 && box.top >= 8 && box.bottom <= 328 &&
            el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
        })).toBe(true);
      }
      await visualViewport(page, 568);
      await dialog.getByRole('button', { name: 'Back to ticket', exact: true }).tap();
      await expect(dialog).toBeHidden();
      await expect(detail.getByRole('button', { name: 'Notes', exact: true })).toHaveAttribute('aria-pressed', 'true');
      assert.equal(new URL(page.url()).hash, hash);
      await page.goForward();
      await expect(dialog).toBeVisible();
      await expect(composer).toHaveValue('Keep the current draft');
      await skip.tap();
      await expect(skip).toHaveCount(0);
      await expect(composer).toHaveValue('Keep the current draft');
      await expect.poll(() => fixture.mutations).toEqual([
        { method: 'POST', path: '/api/assistant/gate/fixture-gate', body: { decision: 'skip' } },
      ]);
    }, { ...options, height: 568, hasTouch: true });
  });

  for (const width of [320, 390, 402]) for (const theme of themes) {
    test(`supervisor terminal input lifecycle ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await routeTo(page, '#/e/' + supervisorID);
        const epic = page.locator('.mobile-epic');
        await epic.getByRole('button', { name: 'Terminal', exact: true }).click();
        await visible(page.locator('#epic-terminal-mobile .xterm'));
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        await epic.locator('.mobile-reading-bar').getByRole('button', { name: 'Back', exact: true }).focus();
        await epic.getByRole('button', { name: 'Type in terminal', exact: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        assert.equal(await page.locator('#epic-terminal-mobile textarea').evaluate(el => el.readOnly), false);
        await epic.getByRole('button', { name: 'Escape', exact: true }).click();
        await expect.poll(() => fixture.messages.filter(message => message.type === 'input').at(-1)?.data).toBe('\x1b');
        assert.equal(fixture.messages.filter(message => message.type === 'input').at(-1).url.searchParams.get('rw'), '1');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), true);
        assert.equal(await page.locator('#epic-terminal-mobile textarea').evaluate(el => el === document.activeElement), false);
        await page.locator('#epic-terminal-mobile .xterm-screen').click();
        await page.keyboard.type('supervisor-input');
        for (const height of [420, 360, 555, 900]) {
          const top = height === 900 ? 0 : 12;
          await visualViewport(page, height, top);
          await page.waitForFunction(({ height, top }) => {
            const box = document.querySelector('.mobile-epic').getBoundingClientRect();
            return Math.abs(box.height - height) < 1 && Math.abs(box.top - top) < 1;
          }, { height, top });
          assert.equal(await page.evaluate(() => innerHeight), 900, 'Only the visual viewport shrinks');
          await terminalGridFits(page, fixture, 8);
          await mobileTerminalLayout(page, true, height, top);
          const done = mobileTerminalDone(page);
          const box = await done.boundingBox();
          assert.ok(box && box.width >= 44 && box.height >= 44 && box.x >= 0 && box.x + box.width <= width &&
            box.y >= top && box.y + box.height <= top + height,
          `Input exit outside visible overlay: ${JSON.stringify(box)} at ${width}x${height}`);
          assert.equal(await page.locator('#epic-terminal-mobile textarea').evaluate(el => el === document.activeElement), true);
          assert.equal(await done.evaluate(el => {
            const box = el.getBoundingClientRect();
            return el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
          }), true, 'Input exit must receive touch input');
          await done.click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && !Alpine.$data(document.body).terminalRW);
          assert.equal(await page.locator('#epic-terminal-mobile textarea').evaluate(el => el === document.activeElement), false);
          await visualViewport(page, 900);
          await epic.getByRole('button', { name: 'Type in terminal', exact: true }).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await page.locator('#epic-terminal-mobile .xterm-screen').click();
        }
        await page.keyboard.press('Escape');
        assert.equal(new URL(page.url()).hash, '#/e/' + supervisorID);
        await visible(epic.getByRole('button', { name: 'Type in terminal', exact: true }));
        await epic.getByRole('button', { name: 'Type in terminal', exact: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        await epic.getByRole('button', { name: 'Activity', exact: true, includeHidden: true }).dispatchEvent('click');
        await epic.getByRole('button', { name: 'Terminal', exact: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
        assert.equal(await page.locator('#epic-terminal-mobile textarea').evaluate(el => el.readOnly), true);
        assert.ok(fixture.sockets.every(url => url.pathname === '/ws/terminal/' + supervisorID));
        assert.ok(fixture.messages.some(message => message.type === 'input'));
        assert.equal(await page.evaluate(() => window.__fixtureSockets.filter(ws => ws.readyState < 2).length), 1);
      });
    });
  }
  for (const theme of themes) {
    test(`live terminal survives breakpoint roundtrip / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await page.setViewportSize({ width: 390, height: 900 });
          await backToBoard(page);
          await openTerminalSubject(page, id);
          const socketsBefore = fixture.sockets.length;
          for (const width of [...widths, 390]) for (const height of width === 1280 ? [900, 600, 900] : [900]) {
            await page.setViewportSize({ width, height });
            await page.waitForFunction(({ width }) => {
              const app = Alpine.$data(document.body);
              return app.isMobile === (width < 768) && (width >= 768 ||
                Math.abs(parseFloat(document.documentElement.style.getPropertyValue('--mobile-vv-width')) - width) < 1);
            }, { width });
            await terminalGridFits(page, fixture);
            assert.equal(await page.evaluate(() => termState.term.options.scrollback), 5000);
            assert.equal(new URL(page.url()).hash, `#/${id === supervisorID ? 'e' : 't'}/${id}`);
            await inViewport(page.locator(terminalSelector));
            await noPageOverflow(page);
          }
          assert.ok(fixture.sockets.length >= socketsBefore + 2, 'Breakpoint crossings reconnect each subject');
        }
      });
    });
  }
});

const terminalSlider = page => page.locator(terminalSelector).locator('.xterm-scrollable-element > .scrollbar.vertical > .slider');

function terminalSliderGeometry(page) {
  return terminalSlider(page).evaluate(slider => {
    const track = slider.parentElement.clientHeight;
    return { track, height: slider.offsetHeight, remaining: track - slider.offsetTop - slider.offsetHeight };
  });
}

async function terminalBuffer(page, phase = '') {
  const state = await page.evaluate(() => {
    const term = termState.term, buffer = term.buffer.active;
    return { type: buffer.type, baseY: buffer.baseY, viewportY: buffer.viewportY, rows: term.rows,
      first: buffer.getLine(buffer.viewportY)?.translateToString(true),
      last: buffer.getLine(buffer.baseY + term.rows - 1)?.translateToString(true) };
  });
  assert.ok(Number.isFinite(state.baseY) && Number.isFinite(state.viewportY), `Terminal buffer positions must remain finite ${phase}: ${JSON.stringify(state)}`);
  return state;
}

async function seedTerminalHistory(page, fixture, { alternate = false, mouse = false, count = 180, reset = true } = {}) {
  const ws = fixture.socketRoutes.at(-1);
  const { cols, rows } = await page.evaluate(() => ({ cols: termState.term.cols, rows: termState.term.rows }));
  if (reset) ws.send(JSON.stringify({ type: 'reset', cols, rows }));
  ws.send(Buffer.from((alternate ? '\x1b[?1049h' : '') + (mouse ? '\x1b[?1000h\x1b[?1002h\x1b[?1006h' : '') +
    Array.from({ length: count }, (_, i) => `Synthetic output row ${i}`).join('\r\n') + '\r\nsynthetic-live'));
  await page.waitForFunction(({ alternate }) => {
    const term = termState.term, buffer = term.buffer.active;
    return buffer.type === (alternate ? 'alternate' : 'normal') &&
      buffer.getLine(buffer.baseY + term.rows - 1)?.translateToString(true) === 'synthetic-live';
  }, { alternate });
  return ws;
}

async function terminalTouch(page, { synthetic = false } = {}) {
  const screen = page.locator(terminalSelector).locator('.xterm-screen');
  const box = await screen.boundingBox();
  assert.ok(box && box.height > 120);
  const origin = { x: Math.round(box.x + box.width / 2), y: Math.round(box.y + 25) };
  const session = engine === 'chromium' && !synthetic ? await page.context().newCDPSession(page) : null;
  const element = await screen.elementHandle();
  async function send(type, dx = 0, dy = 0, multiple = false) {
    const points = type === 'touchEnd' || type === 'touchCancel' ? [] :
      [{ x: origin.x + dx, y: origin.y + dy, id: 1 }, ...(multiple ? [{ x: origin.x + dx + 20, y: origin.y + dy, id: 2 }] : [])];
    if (session) {
      await session.send('Input.dispatchTouchEvent', { type, touchPoints: points });
    } else {
      return await element.evaluate((el, { type, points }) => {
        const touches = points.map(point => ({ identifier: point.id, clientX: point.x, clientY: point.y,
          pageX: point.x + scrollX, pageY: point.y + scrollY, screenX: point.x, screenY: point.y, target: el }));
        const event = new Event(type.toLowerCase(), { bubbles: true, cancelable: true });
        for (const name of ['touches', 'targetTouches', 'changedTouches']) Object.defineProperty(event, name, { value: touches });
        return !el.dispatchEvent(event);
      }, { type, points });
    }
  }
  return { start: (multiple = false) => send('touchStart', 0, 0, multiple),
    move: (dx = 0, dy = 120, multiple = false) => send('touchMove', dx, dy, multiple),
    end: () => send('touchEnd'), dispose: async () => { await session?.detach(); await element.dispose(); } };
}

describe('mobile terminal reading and history', { concurrency: 2 }, () => {
  const history = Array.from({ length: 4000 }, (_, i) => `\x1b[3${i % 7 + 1}mhistory line ${i}\x1b[0m`).join('\r\n');
  const waitForLiveLine = async (page, line) => {
    await page.waitForFunction(line => {
      const { term, ws, historyReady, resetRenderDisposable } = termState;
      if (!historyReady || resetRenderDisposable || ws?.readyState !== WebSocket.OPEN) return false;
      const buffer = term.buffer.active;
      return buffer.getLine(buffer.baseY + term.rows - 1)?.translateToString(true) === line;
    }, line);
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  };
  const clampScrollback = async (page, fixture) => {
    const { height } = await terminalSliderGeometry(page);
    const { baseY } = await terminalBuffer(page);
    const rows = Array.from({ length: 140 }, (_, i) => `replacement history ${i}`).join('\r\n');
    fixture.socketRoutes.at(-1).send(Buffer.from(`\x1b[2J\x1b[H\x1b[3J${rows}\r\nredraw end`));
    await waitForLiveLine(page, 'redraw end');
    const redrawn = await terminalBuffer(page);
    assert.ok(redrawn.baseY > 0 && redrawn.baseY < baseY, 'The redraw replaces the long scrollback');
    assert.ok((await terminalSliderGeometry(page)).height > height, 'The shorter scrollback grows the scrollbar thumb');
  };
  for (const [width, name, reviewing, scroll] of [
    [390, 'clamped scrollback', false, clampScrollback],
    [1280, 'clamped scrollback', false, clampScrollback],
    [390, 'simulated pi full redraws', false, async (page, fixture) => {
      const ws = fixture.socketRoutes.at(-1);
      const chunkSize = 32 * 1024;
      for (let i = 0; i < 6; i++) {
        const extra = Array.from({ length: i * 5 }, (_, j) => `tool ${i}.${j}\r\n`).join('');
        const redraw = Buffer.from(`\x1b[?2026h\x1b[2J\x1b[H\x1b[3J${history}\r\n${extra}redraw ${i}\x1b[?2026l`);
        for (let offset = 0; offset < redraw.length; offset += chunkSize) ws.send(redraw.subarray(offset, offset + chunkSize));
        if (i < 5) await page.waitForTimeout(80);
      }
      await waitForLiveLine(page, 'redraw 5');
    }],
    [390, 'user drags the scrollbar', true, async page => {
      await page.locator(terminalSelector).locator('.xterm-screen').hover();
      const slider = await terminalSlider(page).boundingBox();
      const { track } = await terminalSliderGeometry(page);
      const x = slider.x + slider.width / 2, y = slider.y + slider.height / 2;
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x, y - track / 3, { steps: 4 });
      await page.mouse.up();
    }],
    [390, 'wheel scroll after a clamp', true, async (page, fixture) => {
      await page.locator(terminalSelector).locator('.xterm-screen').hover();
      await clampScrollback(page, fixture);
      await page.mouse.wheel(0, -180);
      fixture.socketRoutes.at(-1).send(Buffer.from('\r\noutput after clamp'));
      await waitForLiveLine(page, 'output after clamp');
    }],
  ]) {
    const mobile = width < 768;
    test(`${mobile ? 'mobile' : 'desktop'} terminal scrollbar / ${name}`, { timeout: 15000 }, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        await waitForLiveLine(page, 'snapshot end');
        fixture.socketRoutes.at(-1).send(Buffer.from('\r\nlive output'));
        await waitForLiveLine(page, 'live output');
        await expect.poll(async () => (await terminalSliderGeometry(page)).remaining).toBeLessThanOrEqual(1);
        const initial = await terminalBuffer(page);
        assert.ok(initial.baseY > 0);
        assert.equal(initial.viewportY, initial.baseY);

        const inputCount = fixture.messages.filter(message => message.type === 'input').length;
        await scroll(page, fixture);

        if (reviewing) {
          await expect.poll(async () => {
            const { baseY, viewportY } = await terminalBuffer(page);
            return baseY - viewportY;
          }).toBeGreaterThan(0);
          assert.ok((await terminalSliderGeometry(page)).remaining > 1, 'The scrollbar thumb is no longer at the bottom');
        } else {
          const state = await terminalBuffer(page);
          assert.equal(state.viewportY, state.baseY);
          assert.ok((await terminalSliderGeometry(page)).remaining <= 1, 'The scrollbar thumb follows live output');
        }
        assert.equal(fixture.messages.filter(message => message.type === 'input').length, inputCount);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalHistoryReviewing), reviewing);
        if (mobile) {
          const jump = mobileTerminalSurface(page).getByRole('button', { name: 'Jump to live', exact: true });
          if (reviewing) await expect(jump).toBeVisible();
          else await expect(jump).toBeHidden();
        }
      }, { hasTouch: mobile, terminalSnapshots: { 'kon-live': `${history}\r\nsnapshot end` } });
    });
  }

  test('phone live epic terminal shows a failed Refresh ticket after Actions closes', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTerminalSubject(page, supervisorID);
      const epic = page.getByRole('region', { name: 'Epic overview' });
      await expect(epic).toHaveClass(/mobile-terminal-reading/);
      const navigation = page.getByRole('dialog', { name: 'Navigation', exact: true });
      const actions = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
      await epic.getByRole('button', { name: 'More', exact: true }).click();
      await navigation.getByRole('button', { name: 'Ticket actions', exact: true }).click();
      const failed = fixture.holdDetail('primary', supervisorID);
      await actions.getByRole('button', { name: 'Refresh ticket', exact: true }).click();
      await failed.started;
      await settleRead(page, failed, { failure: 'http' });
      await expect(actions).toBeHidden();
      await expect(epic.getByRole('alert').filter({ hasText: 'Could not refresh this ticket.' })).toBeInViewport();
      await expect(epic).toHaveClass(/mobile-terminal-reading/);
      assert.deepEqual(fixture.mutations, []);
    }, { height: 478 });
  });

  for (const theme of themes) {
    test(`mobile terminal read-only management / ${theme}`, async t => {
      const records = terminalSubjects.map((id, index) => ticket(id, liveTitle, { status: 'in_progress', stage: 'code',
        started_at: stamp, can_edit: false, can_control: false,
        ...(index ? { kind: 'epic', epic_mode: 'agent', epic_execution: 'agent' } : {}) }));
      await withPage(t, 390, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await terminalGridFits(page, fixture, 8);
          const surface = mobileTerminalSurface(page);
          await expect(surface).toHaveClass(/mobile-terminal-reading/);
          await expect(surface.getByRole('button', { name: 'Pause', exact: true })).toBeHidden();
          if (id === supervisorID) {
            await surface.getByRole('button', { name: 'More', exact: true }).click();
            const navigation = page.getByRole('dialog', { name: 'Navigation', exact: true });
            await inViewport(navigation.getByRole('button', { name: 'Assistant', exact: true }));
            await navigation.getByRole('button', { name: 'Ticket actions', exact: true }).click();
          } else await surface.getByRole('button', { name: 'Ticket menu', exact: true }).click();
          const actions = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
          await expect(actions.getByRole('button', { name: 'Refresh ticket', exact: true })).toBeVisible();
          for (const name of ['Pause', 'Set status', 'Delete ticket…']) await expect(actions.getByRole('button', { name, exact: true })).toBeHidden();
          await page.keyboard.press('Escape');
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
          assert.equal(fixture.mutations.length, 0);
          await backToBoard(page);
        }
      }, { records });
    });

    test(`mobile terminal wheel after pane reset / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        await terminalGridFits(page, fixture, 8);
        const ws = await seedTerminalHistory(page, fixture);
        const screen = page.locator(terminalSelector).locator('.xterm-screen');
        const jump = mobileTerminalSurface(page).getByRole('button', { name: 'Jump to live', exact: true });
        await screen.hover();
        await page.mouse.wheel(0, -180);
        await expect(jump).toBeVisible();

        const dimensions = await page.evaluate(() => ({ cols: termState.term.cols, rows: termState.term.rows }));
        ws.send(JSON.stringify({ type: 'reset', ...dimensions }));
        await expect.poll(async () => (await terminalBuffer(page, 'after pane reset')).baseY).toBe(0);
        await expect(jump).toBeHidden();
        await expect(mobileTerminalSurface(page).getByText('Terminal view refreshed. Local history was replaced.')).toBeVisible();
        await seedTerminalHistory(page, fixture, { reset: false });
        const live = await terminalBuffer(page);
        assert.equal(live.viewportY, live.baseY);
        await screen.hover();
        await page.mouse.wheel(0, -180);
        await expect(jump).toBeVisible();
        assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
      });
    });

    for (const addressable of [true, false]) test(`mobile terminal current Activity ${addressable ? 'live run' : 'unavailable'} / ${theme}`, async t => {
      const records = terminalSubjects.map((id, index) => ticket(id, liveTitle, { status: 'in_progress', stage: addressable ? 'code' : '',
        history: [0, 1].map(run => ({ stage: 'code', run, started_at: stamp, completed_at: stamp, exit_code: 0 })),
        ...(index ? { kind: 'epic', epic_mode: 'agent', epic_execution: 'agent' } : {}) }));
      await withPage(t, 390, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          const surface = mobileTerminalSurface(page);
          if (addressable) {
            if (id === supervisorID) await surface.getByRole('button', { name: 'Activity', exact: true }).click();
            else await phoneOutputView(page, 'Activity');
            await surface.getByRole('combobox', { name: id === supervisorID ? 'Supervisor output run' : 'Run', exact: true }).selectOption('code#0');
            await page.waitForFunction(() => Alpine.$data(document.body).activityRun === 0 && !Alpine.$data(document.body).activityLoading);
            if (id === supervisorID) await surface.getByRole('button', { name: 'Terminal', exact: true }).click();
            else await phoneOutputView(page, 'Terminal');
          }
          await terminalGridFits(page, fixture, 8);
          await seedTerminalHistory(page, fixture, { alternate: true });
          const before = fixture.artifactReads.length;
          await surface.getByRole('button', { name: 'View Activity', exact: true }).click();
          if (addressable) {
            await expect.poll(() => fixture.artifactReads.length).toBeGreaterThan(before);
            assert.deepEqual(fixture.artifactReads.at(-1), { id, stage: 'code', run: 2 });
            if (id === supervisorID) await expect(surface.getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
            else await expect(surface.locator('.mobile-output-segments').getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
          } else {
            await expect(surface.getByText('Current Activity is not available yet.', { exact: true })).toBeVisible();
            assert.equal(fixture.artifactReads.length, before, 'An unaddressable live run must not silently open completed history');
            assert.equal((await terminalBuffer(page)).type, 'alternate');
          }
          await backToBoard(page);
        }
      }, { records });
    });

    test(`mobile terminal compact Pause lifecycle / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await terminalGridFits(page, fixture, 8);
          const pause = mobileTerminalSurface(page).locator('.mobile-reading-bar, .mobile-output-row').getByRole('button', { name: 'Pause', exact: true });
          await inViewport(pause);
          if (id === supervisorID) await expect(pause).toHaveAttribute('title', /Child agents keep running/i);
          const before = fixture.mutations.length;
          await pause.click();
          await expect.poll(() => fixture.mutations.length).toBe(before + 1);
          assert.equal(fixture.mutations.at(-1).path, `/api/tickets/${id}/pause`);
          assert.equal(fixture.records.get('primary/' + id).status, 'paused');
          assert.equal(fixture.records.get('primary/kon-child').status, 'in_progress', 'Pause never pauses supervisor children');
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
          await backToBoard(page);
        }
      }, { records: [ticket('kon-child', 'Synthetic running child', { parent: supervisorID, status: 'in_progress', stage: 'code' })] });
    });

    for (const mouse of [false, true]) test(`mobile terminal writable touch / mouse=${mouse} / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        await openTerminalSubject(page, 'kon-live');
        await mobileTerminalSurface(page).getByRole('button', { name: 'Type in terminal', exact: true }).click();
        await page.waitForFunction(() => Alpine.$data(document.body).terminalRW && Alpine.$data(document.body).terminalConnected);
        await terminalGridFits(page, fixture, 8);
        await seedTerminalHistory(page, fixture, { mouse });
        const gesture = await terminalTouch(page);
        try {
          await gesture.start();
          await gesture.move();
          await gesture.end();
        } finally { await gesture.dispose(); }
        const { baseY, viewportY } = await terminalBuffer(page);
        if (mouse) assert.equal(viewportY, baseY, 'Mouse tracking owns the gesture in a writable terminal');
        else assert.ok(viewportY < baseY, 'A writable terminal without mouse tracking can still scroll by touch');
        assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
      }, { hasTouch: true });
    });

    for (const mouse of [false, true]) for (const boundary of [...(mouse ? ['ignored'] : []), 'reset', 'disconnect', 'connecting', 'permission', 'subject']) {
      test(`mobile terminal touch lifecycle ${boundary} / mouse=${mouse} / ${theme}`, { timeout: 45000 }, async t => {
        await withPage(t, 390, theme, async (page, fixture) => {
          await page.evaluate(() => {
            const add = EventTarget.prototype.addEventListener, remove = EventTarget.prototype.removeEventListener;
            window.__fixtureTerminalListeners = [];
            EventTarget.prototype.addEventListener = function(type, listener, options) {
              const capture = options === true || !!options?.capture;
              if (capture && /^touch/.test(type) && this.matches?.('.mobile-terminal-host') &&
                !window.__fixtureTerminalListeners.some(entry => entry.target === this && entry.type === type && entry.listener === listener)) {
                window.__fixtureTerminalListeners.push({ target: this, type, listener });
              }
              return add.call(this, type, listener, options);
            };
            EventTarget.prototype.removeEventListener = function(type, listener, options) {
              if (options === true || options?.capture) window.__fixtureTerminalListeners = window.__fixtureTerminalListeners.filter(entry =>
                entry.target !== this || entry.type !== type || entry.listener !== listener);
              return remove.call(this, type, listener, options);
            };
          });
          for (const id of terminalSubjects) {
            await openTerminalSubject(page, id);
            await terminalGridFits(page, fixture, 8);
            await seedTerminalHistory(page, fixture, { mouse });
            await page.evaluate(() => { window.__fixtureHistoryTerm = termState.term; });
            assert.equal(await page.evaluate(() => window.__fixtureTerminalListeners.length), 4, 'Exactly one set of host touch listeners');
            const inputCount = fixture.messages.filter(message => message.type === 'input').length;
            if (boundary === 'ignored') {
              const messages = fixture.messages.length;
              for (const [dx, dy, multiple] of [[30, 2, false], [0, 3, false], [0, 120, true]]) {
                const gesture = await terminalTouch(page);
                try { await gesture.start(multiple); await gesture.move(dx, dy, multiple); await gesture.end(); }
                finally { await gesture.dispose(); }
                const state = await terminalBuffer(page);
                assert.equal(state.viewportY, state.baseY, 'Horizontal, below-threshold and multi-touch gestures are not history scrolling');
              }
              assert.equal(fixture.messages.length, messages);
            } else if (boundary === 'connecting') {
              await fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Synthetic history disconnect' });
              await visible(mobileTerminalSurface(page).locator('.mobile-terminal-error'));
              await page.evaluate(() => { window.__fixtureHoldOpen = true; });
              await mobileTerminalSurface(page).getByRole('button', { name: 'retry connection', exact: true }).click();
              await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
              const gesture = await terminalTouch(page);
              try { await gesture.start(); await gesture.move(); await gesture.end(); }
              finally { await gesture.dispose(); }
              const state = await terminalBuffer(page);
              assert.equal(state.viewportY, state.baseY, 'Connecting gestures cannot move history');
              await releaseTerminalOpens(page);
              assert.equal(fixture.sockets.at(-1).searchParams.get('rw'), null, 'Retry is read-only');
              assert.equal(await page.evaluate(() => termState.term === window.__fixtureHistoryTerm), true, 'Stream retry reuses the terminal');
            } else {
              const oldHost = boundary === 'subject' ? await page.locator(terminalSelector).elementHandle() : null;
              // Dispatch to the retained screen even if the browser cancels a real touch on removal.
              const gesture = await terminalTouch(page, { synthetic: !!oldHost });
              try {
                await gesture.start(); await gesture.move();
                await page.waitForFunction(() => termState.term.buffer.active.viewportY < termState.term.buffer.active.baseY);
                if (boundary === 'reset') {
                  fixture.behavior.holdResizes = true;
                  await seedTerminalHistory(page, fixture, { mouse });
                  await expect(mobileTerminalSurface(page).getByText('Terminal view refreshed. Local history was replaced.', { exact: true })).toBeVisible();
                } else if (boundary === 'disconnect') {
                  await fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Synthetic history disconnect' });
                  await visible(mobileTerminalSurface(page).locator('.mobile-terminal-error'));
                } else if (boundary === 'permission') {
                  // Compare gesture positions within one snapshot, not across a queued resize replacement.
                  fixture.behavior.holdResizes = true;
                  await mobileTerminalSurface(page).getByRole('button', { name: 'Type in terminal', exact: true }).click();
                  await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && Alpine.$data(document.body).terminalRW);
                  await page.evaluate(() => new Promise(resolve => {
                    const host = termState.term.element.parentElement;
                    let timer;
                    const observer = new ResizeObserver(() => {
                      clearTimeout(timer);
                      timer = setTimeout(() => { observer.disconnect(); resolve(); }, 150);
                    });
                    observer.observe(host);
                  }));
                  fixture.behavior.holdResizes = false;
                  fixture.pendingResizes.at(-1)?.reset();
                  await terminalGridFits(page);
                  await terminalBuffer(page, 'after permission resize, before synthetic replacement');
                  await seedTerminalHistory(page, fixture, { mouse });
                  assert.equal(await page.evaluate(() => termState.term === window.__fixtureHistoryTerm), true, 'Permission changes reuse the terminal');
                } else {
                  await backToBoard(page);
                  await openTerminalSubject(page, id === supervisorID ? 'kon-live' : supervisorID);
                  await terminalGridFits(page, fixture, 8);
                  await seedTerminalHistory(page, fixture, { mouse });
                  assert.equal(await page.evaluate(() => termState.term === window.__fixtureHistoryTerm), true, 'Same-layout hosts reuse the terminal');
                  assert.equal(await oldHost.evaluate(el => window.__fixtureTerminalListeners.filter(entry => entry.target === el).length), 0,
                    'Retired terminal host listeners are removed');
                }
                const state = await terminalBuffer(page);
                const suppressed = await gesture.move(0, 180);
                await gesture.end();
                if (oldHost) assert.equal(suppressed, true, 'The reparented screen suppresses the continued touch');
                assert.equal((await terminalBuffer(page)).viewportY, state.viewportY, `${boundary} cancels the original read-only drag`);
                if (oldHost) {
                  await oldHost.evaluate(el => {
                    for (const [type, y] of [['touchstart', 10], ['touchmove', 150], ['touchend', 150]]) {
                      const event = new Event(type, { bubbles: true, cancelable: true });
                      Object.defineProperty(event, 'touches', { value: type === 'touchend' ? [] :
                        [{ identifier: 1, clientX: 20, clientY: y, pageX: 20, pageY: y }] });
                      el.dispatchEvent(event);
                    }
                  });
                  assert.deepEqual(await terminalBuffer(page), state, 'The old host cannot scroll the new subject');
                }
              } finally { await gesture.dispose(); await oldHost?.dispose(); }
            }
            assert.equal(await page.evaluate(() => window.__fixtureTerminalListeners.length), 4, 'Exactly four capture-phase touch listeners remain.');
            if (boundary !== 'permission') assert.equal(fixture.messages.filter(message => message.type === 'input').length, inputCount);
            assert.equal(fixture.messages.filter(message => message.type === 'input').every(message => message.url.searchParams.get('rw') === '1'), true);
            await backToBoard(page);
            await page.waitForFunction(() => !Alpine.$data(document.body).boardQueryDirty);
          }
        }, { hasTouch: true });
      });
    }
  }
  for (const width of [320, 390, 402]) for (const theme of themes) {
    test(`mobile terminal reading budget / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await terminalGridFits(page, fixture, 8);
          const surface = mobileTerminalSurface(page);
          await expect(surface).toHaveClass(/mobile-terminal-reading/);
          const geometry = await surface.evaluate(el => {
            const rect = selector => el.querySelector(selector).getBoundingClientRect().toJSON();
            return { header: rect('.mobile-reading-bar, .mobile-ticket-route'), tabs: rect('.mobile-detail-tabs, nav[aria-label="Epic tabs"]'),
              output: rect('.mobile-output-row'), host: rect('.mobile-terminal-host') };
          });
          const epic = id === supervisorID;
          near(geometry.header.height, epic ? 48 : 52, 'reading header');
          near(geometry.tabs.height, 44, 'reading tabs');
          assert.ok(geometry.output.bottom - geometry.header.top <= (epic ? 136 : 156), JSON.stringify(geometry));
          if (width === 390) assert.ok(geometry.host.height >= 667 * (epic ? 2 / 3 : .59), JSON.stringify(geometry));
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), false);
          assert.ok(fixture.sockets.every(url => url.searchParams.get('rw') !== '1'));
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
          await expect(mobileComposer(page)).not.toBeFocused();
          await expect(surface.locator('.mobile-terminal-keys')).toBeHidden();
          const sockets = fixture.sockets.length;
          if (epic) {
            await surface.getByRole('button', { name: 'More', exact: true }).click();
            const navigation = page.getByRole('dialog', { name: 'Navigation', exact: true });
            await navigation.getByRole('button', { name: 'Assistant', exact: true }).click();
            await visible(assistantPage(page));
          } else {
            await surface.getByRole('button', { name: 'Ticket menu', exact: true }).click();
            const menu = page.getByRole('dialog', { name: 'Ticket actions', exact: true });
            await expect(menu.getByRole('button', { name: 'Refresh ticket', exact: true })).toBeVisible();
            await expect(menu.getByRole('button', { name: 'Assistant', exact: true })).toBeVisible();
          }
          await page.keyboard.press('Escape');
          assert.equal(fixture.sockets.length, sockets, 'Reading navigation must not reconnect');
          await backToBoard(page);
        }
      }, { beforeReady: page => page.setViewportSize({ width, height: 667 }), records: [
        ticket(supervisorID, liveTitle, { kind: 'epic', epic_mode: 'agent', epic_execution: 'agent', status: 'in_progress',
          stage: 'code', started_at: stamp, branch: liveBranch, agent: liveAgent, can_edit: false }),
      ] });
    });

    test(`mobile terminal touch history / ${width}px / ${theme}`, { timeout: 90000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await terminalGridFits(page, fixture, 8);
          for (const mouse of [false, true]) for (const alternate of [false, true]) {
            const ws = await seedTerminalHistory(page, fixture, { mouse, alternate, count: alternate ? 180 : 5200, reset: !alternate });
            if (alternate) assert.ok(await page.evaluate(() => termState.term.buffer.normal.baseY > 0), 'Hidden normal history must not become alternate-screen replay');
            const initial = await terminalBuffer(page);
            assert.equal(initial.type, alternate ? 'alternate' : 'normal');
            assert.equal(initial.baseY, alternate ? 0 : 5000);
            const before = fixture.messages.length, sockets = fixture.sockets.length;
            const gesture = await terminalTouch(page);
            try {
              await gesture.start();
              await gesture.move();
              await gesture.end();
            } finally { await gesture.dispose(); }
            const surface = mobileTerminalSurface(page);
            if (alternate) {
              assert.equal((await terminalBuffer(page)).viewportY, 0);
              await expect(surface.getByText(/screen history.*unavailable/i)).toBeVisible();
              await inViewport(surface.getByRole('button', { name: 'View Activity', exact: true }));
            } else {
              await page.waitForFunction(() => termState.term.buffer.active.viewportY < termState.term.buffer.active.baseY);
              const reviewed = await terminalBuffer(page);
              const jump = surface.getByRole('button', { name: 'Jump to live', exact: true });
              await inViewport(jump);
              ws.send(Buffer.from('\r\nincoming-during-review'));
              await page.waitForFunction(() => {
                const term = termState.term, b = term.buffer.active;
                return b.getLine(b.baseY + term.rows - 1)?.translateToString(true) === 'incoming-during-review';
              });
              const incoming = await terminalBuffer(page);
              assert.ok(incoming.viewportY < incoming.baseY && incoming.viewportY <= reviewed.viewportY, JSON.stringify({ reviewed, incoming }));
              await jump.click();
              await page.waitForFunction(() => termState.term.buffer.active.viewportY === termState.term.buffer.active.baseY);
              await expect(jump).toBeHidden();
            }
            assert.equal(fixture.messages.length, before, 'Read-only touch and history controls send neither input nor resize');
            assert.equal(fixture.sockets.length, sockets);
            assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), false);
            await expect(mobileComposer(page)).not.toBeFocused();
          }
          await backToBoard(page);
        }
      }, { hasTouch: true });
    });
  }
});

test('mobile terminal video demo', { skip: !process.env.KONTORA_MOBILE_VIDEO_DIR, timeout: 90000 }, async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    async function caption(text, keyboard = false) {
      await page.evaluate(({ text, engine, keyboard }) => {
        let label = document.getElementById('fixture-video-caption');
        if (!label) {
          label = document.createElement('div'); label.id = 'fixture-video-caption';
          label.style.cssText = 'position:fixed;z-index:1000;top:145px;left:12px;right:12px;padding:8px;border-radius:6px;background:#122033ee;color:white;font:12px/1.5 sans-serif;pointer-events:none';
          document.body.append(label);
        }
        label.textContent = `${engine === 'chromium' ? 'Chromium' : 'WebKit'} emulation · synthetic fixtures${keyboard ? ' · simulated 420px keyboard viewport' : ''}\n${text}`;
        label.style.whiteSpace = 'pre-line';
      }, { text, engine, keyboard });
      await page.waitForTimeout(1100);
    }
    await openTerminalSubject(page, supervisorID);
    await terminalGridFits(page, fixture, 8);
    await seedTerminalHistory(page, fixture);
    await caption('Supervisor: compact reading, read-only by default.');
    await backToBoard(page);
    await openTerminalSubject(page, 'kon-live');
    await terminalGridFits(page, fixture, 8);
    const ws = await seedTerminalHistory(page, fixture, { mouse: true });
    await caption('Ticket: terminal-first reading with direct output selection.');
    const gesture = await terminalTouch(page);
    try { await gesture.start(); await gesture.move(); await gesture.end(); }
    finally { await gesture.dispose(); }
    await page.waitForFunction(() => termState.term.buffer.active.viewportY < termState.term.buffer.active.baseY);
    ws.send(Buffer.from('\r\nNew synthetic output while reviewing history'));
    await caption('Review retained normal-buffer rows while new output arrives.');
    await mobileTerminalSurface(page).getByRole('button', { name: 'Jump to live', exact: true }).click();
    await caption('Jump to live returns to the current stream.');
    await seedTerminalHistory(page, fixture, { alternate: true, mouse: true });
    await caption('Alternate screens have no screen replay; use current Activity.');
    await mobileTerminalSurface(page).getByRole('button', { name: 'View Activity', exact: true }).click();
    await expect(mobileTerminalSurface(page).locator('.mobile-output-segments').getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
    await caption('Activity is a separate representation of the current run.');
    await phoneOutputView(page, 'Terminal');
    await terminalGridFits(page, fixture, 8);
    const composer = mobileComposer(page), surface = mobileTerminalSurface(page);
    await composer.click();
    await composer.fill('Synthetic unsent message');
    await composer.press('End'); await composer.press('Enter');
    await page.keyboard.insertText('Second local line, not sent');
    await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
    await visualViewport(page, 420);
    await expect(surface.locator('.mobile-terminal-keys')).toBeHidden();
    assert.equal(fixture.messages.filter(message => message.type === 'input').length, 0);
    await caption('Native Return adds a local newline. Raw keys stay hidden.', true);
    await surface.getByRole('button', { name: 'Type in terminal', exact: true }).click();
    await page.waitForFunction(() => Alpine.$data(document.body).mobileTerminalInputTarget === 'terminal');
    await essentialTerminalKeys(page);
    for (const [name, bytes] of [['Escape', '\x1b'], ['Enter', '\r'], ['Ctrl+C', '\x03']]) {
      await surface.getByRole('button', { name, exact: true }).click();
      await expect.poll(() => fixture.messages.filter(message => message.type === 'input').at(-1)?.data).toBe(bytes);
      await caption(`Direct input: ${name} sends its terminal bytes, not the draft.`, true);
    }
    await fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Synthetic demo disconnect' });
    await visible(surface.locator('.mobile-terminal-error'));
    await expect(composer).toHaveValue('Synthetic unsent message\nSecond local line, not sent');
    await caption('Disconnected: unsent draft retained. Retry starts read-only.', true);
    await surface.getByRole('button', { name: 'retry connection', exact: true }).click();
    await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && !Alpine.$data(document.body).terminalRW);
    await expect(surface.locator('.mobile-terminal-keys')).toBeHidden();
    await caption('Connected read-only. Input still requires a deliberate action.', true);
    await surface.getByRole('button', { name: 'Type in terminal', exact: true }).click();
    await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && Alpine.$data(document.body).terminalRW);
    await essentialTerminalKeys(page);
    await caption('Deliberately resume direct input; the multiline draft remains local.', true);
    await mobileTerminalDone(page).click();
    await visualViewport(page, 668);
    await caption('Done returns to read-only reading. No daemon or real ticket store was used.');
  }, { hasTouch: true, height: 668, video: process.env.KONTORA_MOBILE_VIDEO_DIR });
});

async function focusedEditorGeometry(page, height, top = 0, error = false) {
  const surface = page.locator('.mobile-detail:visible'), editor = surface.locator('#mobile-description-editor');
  await expect(surface).toHaveClass(/mobile-editor-focus/);
  await expect(surface).not.toHaveClass(/mobile-terminal-typing/);
  await expect(editor).toBeFocused();
  await expect(surface.locator('.mobile-description-editor textarea')).toHaveCount(1);
  await expect(surface.locator('.mobile-description-editor button, .mobile-description-editor .md-editor')).toHaveCount(0);
  const bar = surface.locator('.mobile-editor-bar');
  await inViewport(bar.getByRole('button', { name: 'Done', exact: true }));
  await expect(surface.locator('.mobile-detail-context, .mobile-detail-secondary, .mobile-detail-tabs, .mobile-detail-actions').filter({ visible: true })).toHaveCount(0);
  await expect(surface.locator('.mobile-ticket-pane > :not(template):not(.mobile-description), .mobile-description > .ticket-prose').filter({ visible: true })).toHaveCount(0);
  // x-show applies on a frame after the error text arrives. Measure the editor
  // only after the alert is visible, and both edges in the same layout sample.
  if (error) await inViewport(surface.locator('.mobile-editor-error'));
  const geometry = await editor.evaluate(el => {
    const overlay = el.closest('.mobile-detail'), css = getComputedStyle(el);
    const bar = overlay.querySelector('.mobile-editor-bar'), header = overlay.querySelector('.mobile-detail-header');
    return { editor: el.getBoundingClientRect().toJSON(), overlay: overlay.getBoundingClientRect().toJSON(),
      bar: bar.getBoundingClientRect().toJSON(), header: header.getBoundingClientRect().toJSON(),
      errorTop: overlay.querySelector('.mobile-editor-error')?.getBoundingClientRect().top,
      scroll: el.scrollHeight, client: el.clientHeight, font: css.fontSize, line: css.lineHeight, family: css.fontFamily,
      resize: css.resize, overflow: css.overflowY, border: css.borderTopWidth, radius: css.borderRadius,
      ancestors: ['.mobile-detail-content', '.mobile-ticket-pane', '.mobile-description', '.mobile-description-editor'].map(selector => {
        const ancestor = el.closest(selector), style = getComputedStyle(ancestor);
        return { selector, box: ancestor.getBoundingClientRect().toJSON(), display: style.display, minHeight: style.minHeight };
      }), page: { height: document.documentElement.scrollHeight, viewport: innerHeight } };
  });
  near(geometry.overlay.height, height, 'focused visual viewport height');
  near(geometry.overlay.top, top, 'focused visual viewport offset');
  near(geometry.bar.height, 48, 'description bar');
  near(geometry.editor.top, geometry.header.bottom, 'textarea starts beneath header');
  near(geometry.editor.width, page.viewportSize().width, 'full-width textarea');
  assert.equal(geometry.font, '16px');
  assert.equal(geometry.line, '25.6px');
  assert.match(geometry.family, /JetBrains Mono/);
  assert.equal(geometry.resize, 'none');
  assert.equal(geometry.overflow, 'auto');
  assert.equal(geometry.border, '0px');
  assert.equal(geometry.radius, '0px');
  for (const ancestor of geometry.ancestors) {
    assert.equal(ancestor.display, 'flex', `${ancestor.selector} must stretch the editor`);
    assert.equal(ancestor.minHeight, '0px', `${ancestor.selector} must shrink with the keyboard`);
    assert.ok(ancestor.box.top >= top - 1 && ancestor.box.bottom <= top + height + 1, JSON.stringify(geometry));
  }
  if (error) near(geometry.editor.bottom, geometry.errorTop, 'error directly below editor');
  else near(geometry.editor.bottom, height + top, 'textarea fills remaining height');
  assert.ok(geometry.scroll > geometry.client, 'Long descriptions scroll inside the native textarea');
  assert.ok(geometry.page.height <= geometry.page.viewport + 1, 'Focused editor must not overflow the page');
  await editor.evaluate(el => { el.scrollTop = el.scrollHeight; });
  assert.ok(await editor.evaluate(el => el.scrollTop > 0));
  await noPageOverflow(page);
  if (captureDirectory && page.viewportSize().width === 402 && height === 555) {
    await mobileCapture(page, 402, await page.locator('html').getAttribute('data-theme'), error ? 'editor-error-handoff' : 'editor-focused-handoff');
  }
}

describe('phone inline terminal and focused description', { concurrency: 2 }, () => {
  for (const width of [320, 390, 402]) for (const theme of themes) {
    test(`long subject IDs keep terminal Done visible / ${width}px / ${theme}`, async t => {
      const records = ['ticket', 'epic'].map((kind, i) => ticket('grafanaassistantobservabilityfrontend-123' + i, liveTitle,
        { kind, status: 'in_progress', can_edit: false, ...(kind === 'epic' ? { epic_execution: 'agent', epic_mode: 'agent' } : {}) }));
      await withPage(t, width, theme, async page => {
        for (const record of records) {
          if (record.kind === 'epic') {
            await routeTo(page, '#/e/' + record.id);
            await mobileTerminalSurface(page).getByRole('button', { name: 'Terminal', exact: true }).click();
          } else {
            await openTicket(page, record.id);
            await phoneOutputView(page, 'Terminal');
          }
          await mobileComposer(page).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await mobileTerminalLayout(page, true, 900);
          await mobileTerminalDone(page).click();
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await backToBoard(page);
        }
      }, { records });
    });

    test(`socket readiness preserves real composer exits / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async page => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await page.evaluate(() => { window.__fixtureHoldOpen = true; });
          await mobileComposer(page).click();
          await mobileComposer(page).fill('Retain draft after leaving input');
          await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
          const title = mobileTerminalSurface(page).locator('.mobile-terminal-bar:not(.mobile-reading-bar) .mobile-terminal-title');
          await visible(title);
          await title.evaluate(el => el.addEventListener('pointerdown', () => {
            setTimeout(() => {
              window.__fixtureHoldOpen = false;
              window.__fixturePendingOpens.splice(0).forEach(open => open());
            }, 0);
          }, { once: true }));
          await title.click();
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await expect(mobileComposer(page)).not.toBeFocused();
          await expect(mobileComposer(page)).toHaveValue('Retain draft after leaving input');
          await backToBoard(page);
        }
      });
    });

    test(`slow supervisor details hide composing initially and preserve drafting across refresh / ${width}px / ${theme}`, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        await openTerminalSubject(page, supervisorID);
        await terminalGridFits(page, fixture);
        const initial = fixture.holdDetail('primary', supervisorID);
        await mobileTerminalSurface(page).getByRole('button', { name: /^run details$/i }).filter({ visible: true }).click();
        await initial.started;
        // Initial hydration hides the body. Background reads must keep the composer usable.
        await assertLoadingStatus(loadingStatus(page), 'Loading ticket…');
        await expect(mobileDetail(page).locator('.mobile-detail-content')).toBeHidden();
        await expect(mobileDetail(page).locator('#mobile-terminal-compose')).toBeHidden();
        const back = mobileDetail(page).getByRole('button', { name: 'Back', exact: true });
        await expect(back).toHaveCount(1);
        await inViewport(back);
        await settleRead(page, initial);
        await ready(page);
        await terminalGridFits(page, fixture);
        const refresh = fixture.holdDetail('primary', supervisorID);
        await page.evaluate(() => window.__fixtureSSE.filter(stream => !stream.closed && stream.url === '/api/events').forEach(stream => stream.emit('open')));
        await refresh.started;
        try {
          await expect(loadingStatus(page)).toBeHidden();
          await mobileComposer(page).click();
          await page.keyboard.type('Draft before details arrive');
          await expect(mobileComposer(page)).toBeFocused();
          const description = 'Supervisor description refreshed while composing.';
          await settleRead(page, refresh, { value: { ...fixture.records.get('primary/' + supervisorID), description } });
          await page.waitForFunction(description => Alpine.$data(document.body).selectedTicket?.description === description, description);
          await page.waitForFunction(() => !Alpine.$data(document.body).detailLoading && Alpine.$data(document.body).terminalConnected);
          assert.deepEqual(await page.evaluate(() => {
            const app = Alpine.$data(document.body);
            return { rw: app.terminalRW, target: app.mobileTerminalInputTarget, subject: app.outputSubjectKey(), terminalSubject: app.terminalSubjectKey,
              container: termState.term.element.parentElement.id };
          }), { rw: true, target: 'composer', subject: 'primary:' + supervisorID, terminalSubject: 'primary:' + supervisorID, container: 'terminal-container-mobile' });
          await expect(mobileComposer(page)).toBeFocused();
          await expect(mobileComposer(page)).toHaveValue('Draft before details arrive');
          await expect(mobileTerminalSurface(page).getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
          await mobileTerminalDone(page).click();
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
        } finally { refresh.release(); }
      });
    });

    test(`native terminal draft ownership / ${width}px / ${theme}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await openTerminalSubject(page, id);
          await terminalGridFits(page, fixture);
          const surface = mobileTerminalSurface(page), compose = mobileComposer(page);
          await expect(compose).toHaveAttribute('id', id === supervisorID ? 'mobile-epic-terminal-compose' : 'mobile-terminal-compose');
          await expect(compose).toHaveValue('');
          const sockets = fixture.sockets.length;
          const inputs = fixture.messages.filter(message => message.type === 'input').length;
          await page.evaluate(() => { window.__fixtureHoldOpen = true; });
          await compose.evaluate(el => el.addEventListener('focus', () => {
            const app = Alpine.$data(document.body);
            window.__fixtureFocusState = { rw: app.terminalRW, target: app.mobileTerminalInputTarget };
          }, { once: true }));
          await compose.click();
          assert.deepEqual(await page.evaluate(() => window.__fixtureFocusState), { rw: true, target: 'composer' });
          await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
          await compose.fill(`Local draft for ${id}`);
          await compose.press('End');
          await compose.press('Enter');
          await page.keyboard.insertText('second line');
          await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          await expect(compose).toBeFocused();
          await expect(surface.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
          await expect(surface.locator('.mobile-terminal-keys')).toBeHidden();
          assert.equal(fixture.messages.filter(message => message.type === 'input').length, inputs);
          await expect.poll(() => fixture.sockets.length).toBe(sockets + 1);
          await releaseTerminalOpens(page);
          await expect(compose).toBeFocused();
          await expect(surface.getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
          const writableSockets = fixture.sockets.length;
          await expect(surface.locator('.mobile-terminal-keys')).toBeHidden();
          await surface.getByRole('button', { name: 'Type in terminal', exact: true }).click();
          await page.waitForFunction(() => Alpine.$data(document.body).mobileTerminalInputTarget === 'terminal');
          await expect(surface.locator('.mobile-terminal-keys')).toBeVisible();
          await expect(compose).not.toBeFocused();
          await essentialTerminalKeys(page);
          const directInputs = fixture.messages.filter(message => message.type === 'input').length;
          for (const [name, bytes] of [['Escape', '\x1b'], ['Enter', '\r'], ['Ctrl+C', '\x03']]) {
            await surface.getByRole('button', { name, exact: true }).click();
            await expect.poll(() => fixture.messages.filter(message => message.type === 'input').at(-1)?.data).toBe(bytes);
            await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          }
          assert.deepEqual(fixture.messages.filter(message => message.type === 'input').slice(directInputs).map(message => message.data), ['\x1b', '\r', '\x03']);
          await surface.getByRole('button', { name: 'Tab', exact: true }).click();
          await expect.poll(() => fixture.messages.filter(message => message.type === 'input').at(-1)?.data).toBe('\t');
          await compose.click();
          await expect(compose).toBeFocused();
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).mobileTerminalInputTarget), 'composer');
          assert.equal(fixture.sockets.length, writableSockets, 'Focus transfer must reuse the writable socket');
          await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          if (captureDirectory && width === 402) {
            await visualViewport(page, 555);
            await terminalGridFits(page, fixture, 8);
            await mobileCapture(page, width, theme, id === supervisorID ? 'supervisor-inline-handoff' : 'terminal-inline-handoff');
            await visualViewport(page, 900);
          }
          await mobileTerminalDone(page).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && !Alpine.$data(document.body).terminalRW);
          const readonlySockets = fixture.sockets.length;
          // Queued clicks can reach Done after the toolbar hides.
          const hiddenDone = surface.locator('.mobile-terminal-bar').getByRole('button', { name: 'Done', exact: true, includeHidden: true });
          await expect(hiddenDone).toBeHidden();
          await hiddenDone.dispatchEvent('click');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).terminalRW), false);
          assert.equal(fixture.sockets.length, readonlySockets, 'Repeated Done is idempotent');
          await page.evaluate(() => { window.__fixtureHoldOpen = true; });
          await compose.click();
          await page.waitForFunction(() => window.__fixturePendingOpens.length > 0);
          await mobileTerminalDone(page).click();
          await releaseTerminalOpens(page);
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          assert.equal(await compose.evaluate(el => el === document.activeElement), false, 'Stale socket opens must not restore composer focus');
          await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          await surface.getByRole('button', { name: 'Type in terminal', exact: true }).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected && Alpine.$data(document.body).terminalRW);
          assert.equal(await page.locator(terminalSelector).locator('textarea').evaluate(el => el === document.activeElement), false);
          await page.locator(terminalSelector).locator('.xterm-screen').click();
          await page.keyboard.press('Escape');
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await compose.click();
          await compose.blur();
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await compose.click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          fixture.socketRoutes.at(-1).close({ code: 1000, reason: 'Offline draft fixture' });
          await visible(surface.locator('.mobile-terminal-error'));
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW && !Alpine.$data(document.body).mobileTerminalInputTarget);
          await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          await surface.getByRole('button', { name: 'retry connection', exact: true }).click();
          await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
          await compose.click();
          await compose.press('Escape');
          await page.waitForFunction(() => !Alpine.$data(document.body).terminalRW);
          if (id === supervisorID) {
            await surface.getByRole('button', { name: 'Activity', exact: true }).click();
            await surface.getByRole('button', { name: 'Terminal', exact: true }).click();
          } else {
            await phoneOutputView(page, 'Stage logs');
            await phoneOutputView(page, 'Terminal');
          }
          await expect(compose).toHaveValue(`Local draft for ${id}\nsecond line`);
          if (id === supervisorID) {
            await openTicket(page, supervisorID);
            await expect(mobileComposer(page)).toHaveValue(`Local draft for ${id}\nsecond line`);
            await mobileComposer(page).fill('Shared supervisor draft from ticket detail');
            await mobileComposer(page).press('Escape');
            await openTerminalSubject(page, supervisorID);
            await expect(mobileComposer(page)).toHaveValue('Shared supervisor draft from ticket detail');
          }
          await mobileComposer(page).click();
          await backToBoard(page);
          await page.waitForFunction(() => !Alpine.$data(document.body).mobileTerminalInputTarget);
          await expect(page.locator('.mobile-terminal-typing:visible')).toHaveCount(0);
        }
        await openTerminalSubject(page, 'kon-live');
        await expect(mobileComposer(page)).toHaveValue('Local draft for kon-live\nsecond line');
        await mobileComposer(page).click();
        await page.setViewportSize({ width: 768, height: 900 });
        await page.waitForFunction(() => !Alpine.$data(document.body).isMobile && !Alpine.$data(document.body).mobileTerminalInputTarget);
        await page.setViewportSize({ width, height: 900 });
        await page.waitForFunction(() => Alpine.$data(document.body).isMobile);
        await expect(mobileComposer(page)).toHaveValue('Local draft for kon-live\nsecond line');
        await openTicket(page, 'kon-draft', source);
        await expect(page.locator('.mobile-terminal-dock:visible')).toHaveCount(0);
        await expect(page.locator('.mobile-terminal-typing:visible')).toHaveCount(0);
        await openTerminalSubject(page, 'kon-live');
        await mobileComposer(page).click();
        const record = fixture.records.get('primary/kon-live');
        record.status = 'human_review';
        await page.evaluate(record => window.__fixtureSSE.filter(stream => !stream.closed).forEach(stream => stream.emit('ticket_updated', record)), record);
        await page.waitForFunction(() => !Alpine.$data(document.body).terminalOpen && !Alpine.$data(document.body).mobileTerminalInputTarget);
        await expect(page.locator('.mobile-terminal-dock:visible')).toHaveCount(0);
      }, { reducedMotion: width === 402 ? 'no-preference' : 'reduce' });
    });

    test(`delayed pane resize preserves the bottom row / ${width}px / ${theme}`, { timeout: 60000 }, async t => {
      await withPage(t, width, theme, async (page, fixture) => {
        for (const id of terminalSubjects) {
          await visualViewport(page, 900);
          await openTerminalSubject(page, id);
          await mobileComposer(page).click();
          const marker = `delayed-last-${++markerSequence}`;
          await terminalGridFits(page, fixture, 8, marker);
          const { rows, cols } = await page.evaluate(() => ({ rows: termState.term.rows, cols: termState.term.cols }));
          fixture.behavior.holdResizes = true;
          const before = fixture.pendingResizes.length;
          await visualViewport(page, 555, 12);
          await mobileComposer(page).fill('one\ntwo\nthree\nfour\nfive\nsix');
          await expect.poll(() => fixture.pendingResizes.length).toBeGreaterThan(before);
          await page.waitForFunction(({ rows, cols, marker }) => {
            const term = termState.term, host = term.element.parentElement;
            const box = host.getBoundingClientRect(), screen = host.querySelector('.xterm-screen').getBoundingClientRect();
            const cell = term._core._renderService.dimensions.css.cell;
            const proposed = termState.fit.proposeDimensions();
            return term.rows === rows && term.cols === cols && proposed.rows < rows && screen.top < box.top &&
              screen.top + rows * cell.height <= box.bottom + 1 && screen.top + (rows - 1) * cell.height >= box.top - 1 &&
              term.buffer.active.getLine(term.buffer.active.baseY + rows - 1)?.translateToString(true) === marker;
          }, { rows, cols, marker });
          const geometry = await page.evaluate(terminalGrid, { marker, diagnostic: true });
          assert.equal(geometry.fits, false, 'The server still owns the oversized old grid');
          for (const clip of geometry.clips.filter(clip => clip.y)) {
            assert.ok(geometry.grid.bottom <= clip.bottom + 1 && geometry.grid.bottom - geometry.cell.height >= clip.top - 1,
              `Last row must remain inside every clipping ancestor: ${JSON.stringify(geometry)}`);
          }
          await expect.poll(() => fixture.pendingResizes.at(-1)?.rows).toBe(geometry.proposed.rows);
          assert.equal(fixture.pendingResizes.at(-1).cols, geometry.proposed.cols, 'Resize uses the fitting host, not the old grid');
          const composerGeometry = await mobileComposer(page).evaluate(el => {
            const css = getComputedStyle(el);
            return { height: el.getBoundingClientRect().height, cap: 4 * parseFloat(css.lineHeight) + parseFloat(css.paddingTop) +
              parseFloat(css.paddingBottom) + parseFloat(css.borderTopWidth) + parseFloat(css.borderBottomWidth),
              scroll: el.scrollHeight, client: el.clientHeight, font: parseFloat(css.fontSize) };
          });
          assert.equal(composerGeometry.font, 16);
          assert.ok(composerGeometry.height <= composerGeometry.cap + 1 && composerGeometry.scroll > composerGeometry.client,
            `Composer caps at four lines and scrolls: ${JSON.stringify(composerGeometry)}`);
          fixture.behavior.holdResizes = false;
          fixture.pendingResizes.at(-1).reset();
          await terminalGridFits(page, fixture, 8);
          await mobileTerminalLayout(page, true, 555, 12);
          if (captureDirectory && width === 402) await mobileCapture(page, width, theme, `inline-${id}-555`);
          await mobileTerminalDone(page).click();
          await backToBoard(page);
        }
      }, { reducedMotion: width === 402 ? 'no-preference' : 'reduce' });
    });
  }
});

describe('focused phone description save lifecycle', { concurrency: 2 }, () => {
  for (const width of [320, 390, 402]) for (const theme of themes) {
    test(`focused editor geometry and acknowledged saves / ${width}px / ${theme}`, { timeout: 45000 }, async t => {
      const original = 'Original native description.\n\n' + 'Long description paragraph with selectable text.\n'.repeat(100);
      await withPage(t, width, theme, async (page, fixture) => {
        await openTicket(page, 'kon-draft');
        const surface = page.locator('.mobile-detail'), pane = surface.locator('.mobile-ticket-pane:visible');
        await detailPanel(page, 'Changes');
        await visible(pane.getByText('Fixture commit subject', { exact: true }));
        await surface.getByRole('button', { name: 'Ticket', exact: true }).click();
        await visible(pane.getByText('Fixture stage summary', { exact: true }));
        await visible(pane.getByText('Fixture final outcome', { exact: true }));
        await visible(pane.getByRole('region', { name: 'Run history', exact: true }));
        await visible(pane.getByText('Imported run summary', { exact: true }));
        await visible(pane.getByText('Protected note identity: browser-note-1', { exact: true }));
        const sections = await pane.locator(':scope > :not(template):not(.mobile-description)').filter({ visible: true }).count();
        assert.ok(sections >= 7, 'Fixture includes errors, title, attach, outcome, summary, metadata and imported history');
        await surface.getByRole('button', { name: 'Edit description', exact: true }).click();
        const editor = surface.locator('#mobile-description-editor'), status = surface.locator('.mobile-editor-bar [role="status"]');
        await expect(editor).toHaveValue(original);
        await editor.click();
        await expect(status).toHaveText('');
        for (const height of [900, 555, 420, 360]) {
          const top = height === 900 ? 0 : 12;
          await visualViewport(page, height, top);
          await page.waitForFunction(height => Math.abs(document.querySelector('.mobile-detail').getBoundingClientRect().height - height) < 1, height);
          await focusedEditorGeometry(page, height, top);
          if (captureDirectory && width === 402 && height === 555) await mobileCapture(page, width, theme, 'focused-description-555');
        }
        let releaseFirst, releaseNewer, releaseFailure, releaseExit;
        try {
          fixture.behavior.descriptionWait = new Promise(resolve => { releaseFirst = resolve; });
          const first = 'First submitted description.\n' + original;
          const newer = 'Newer unsent description.\n' + original;
          await editor.fill(first);
          await expect(status).toHaveText('');
          await expect.poll(() => fixture.descriptionWrites.length).toBe(1);
          await expect(status).toHaveText('Saving…');
          fixture.behavior.descriptionWait = new Promise(resolve => { releaseNewer = resolve; });
          await editor.fill(newer);
          releaseFirst();
          await page.waitForFunction(() => Alpine.$data(document.body).selectedTicket.description.startsWith('First submitted description.'));
          await expect(editor).toHaveValue(newer);
          await expect(status).not.toHaveText('Saved');
          await expect.poll(() => fixture.descriptionWrites.length).toBe(2);
          await expect(status).toHaveText('Saving…');
          releaseNewer();
          await expect(status).toHaveText('Saved');
          await expect(editor).toHaveValue(newer);
          fixture.behavior.descriptionFailure = 'Fixture description save failed. Your draft is retained.';
          fixture.behavior.descriptionWait = new Promise(resolve => { releaseFailure = resolve; });
          const failed = 'Recoverable failed description.\n' + original;
          await editor.fill(failed);
          await expect(status).toHaveText('');
          await expect.poll(() => fixture.descriptionWrites.length).toBe(3);
          await expect(status).toHaveText('Saving…');
          releaseFailure();
          await expect(surface.locator('.mobile-editor-error')).toHaveText(fixture.behavior.descriptionFailure);
          await expect(status).toHaveText('');
          await focusedEditorGeometry(page, 360, 12, true);
          if (captureDirectory && width === 402) await mobileCapture(page, width, theme, 'focused-description-save-error');
          await surface.locator('.mobile-editor-bar').getByRole('button', { name: 'Done', exact: true }).click();
          await expect(surface).not.toHaveClass(/mobile-editor-focus/);
          await expect(editor).toHaveCount(0);
          await expect(pane.locator(':scope > :not(template):not(.mobile-description)').filter({ visible: true })).toHaveCount(sections);
          await visible(pane.getByText('Protected note identity: browser-note-1', { exact: true }));
          await visible(surface.locator('.mobile-ticket-route'));
          await visible(surface.locator('.mobile-ticket-status-line'));
          await visible(surface.locator('.mobile-detail-tabs'));
          await expect(surface.locator('.mobile-detail-actions:visible')).toHaveCount(1);
          await expect.poll(() => fixture.descriptionWrites.length).toBeGreaterThanOrEqual(4);
          await page.waitForFunction(() => !Alpine.$data(document.body).editSubmitting);
          await surface.getByRole('button', { name: 'Edit description', exact: true }).click();
          await expect(editor).toHaveValue(failed);
          await expect(status).not.toHaveText('Saved');
          fixture.behavior.descriptionFailure = null;
          fixture.behavior.descriptionWait = null;
          await editor.press('Escape');
          await expect(surface).not.toHaveClass(/mobile-editor-focus/);
          await page.waitForFunction(() => !Alpine.$data(document.body).editSubmitting && Alpine.$data(document.body).selectedTicket.description.startsWith('Recoverable failed description.'));
          assert.equal(new URL(page.url()).hash, '#/t/kon-draft');
          assert.equal(fixture.records.get('primary/kon-draft').description_tail, tail);
          assert.ok(fixture.records.get('primary/kon-draft').body.endsWith(tail));
          assert.ok(fixture.descriptionWrites.every(write => !('body' in write.body)));
          await backToBoard(page);
          await openTicket(page, 'kon-draft');
          await surface.getByRole('button', { name: 'Ticket', exact: true }).click();
          await surface.getByRole('button', { name: 'Edit description', exact: true }).click();
          await expect(editor).toHaveValue(failed);
          const exitDraft = 'Exit flush stays pending without holding the focused layout.\n' + original;
          fixture.behavior.descriptionWait = new Promise(resolve => { releaseExit = resolve; });
          await editor.fill(exitDraft);
          await editor.press('Escape');
          await expect(surface).not.toHaveClass(/mobile-editor-focus/);
          await expect(editor).toHaveCount(0);
          await expect.poll(() => fixture.descriptionWrites.at(-1)?.body.description).toBe(exitDraft);
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).editSubmitting), true);
          releaseExit();
          await page.waitForFunction(() => !Alpine.$data(document.body).editSubmitting);
          assert.equal(fixture.records.get('primary/kon-draft').description, exitDraft);
          assert.equal(fixture.records.get('primary/kon-draft').description_tail, tail);
          assert.ok(fixture.records.get('primary/kon-draft').body.endsWith(tail));
        } finally {
          releaseFirst?.(); releaseNewer?.(); releaseFailure?.(); releaseExit?.();
        }
      }, { ticket: { description: original, body: original + tail, status: 'paused', branch: 'fixture/editor', summary: 'Fixture stage summary',
        final_summary: 'Fixture final outcome', last_error: 'Fixture previous run error', stage: 'code',
        history: [{ stage: 'code', run: 0, imported: true, started_at: stamp, completed_at: stamp, exit_code: 0, summary: 'Imported run summary' }] },
        changes: { 'kon-draft': { base: 'main', files: [{ path: 'fixture.txt' }], commits: [{ sha: 'abc1234', subject: 'Fixture commit subject' }] } },
        reducedMotion: width === 402 ? 'no-preference' : 'reduce' });
    });
  }
  for (const width of [390, 1280]) test(`excluded description editors keep their layout / ${width}px`, async t => {
    await withPage(t, width, 'dark', async page => {
      await openTicket(page, 'kon-draft', source);
      const secondary = model(page, 'editForm.body');
      if (!await secondary.isVisible()) await page.locator('[x-ref="bodyPreview"]:visible').click();
      await visible(secondary);
      await expect(page.locator('.mobile-editor-focus:visible, .mobile-editor-bar:visible')).toHaveCount(0);
      await secondary.fill('Secondary native editor is unchanged.');
      await secondary.blur();
      await page.waitForFunction(() => !Alpine.$data(document.body).editSubmitting);
      await routeTo(page, '#/e/kon-epic');
      if (width < 768) await page.getByRole('navigation', { name: 'Epic tabs', exact: true }).getByRole('button', { name: 'Brief', exact: true }).click();
      await page.locator('[x-ref="bodyPreview"]:visible').click();
      const brief = page.getByRole('textbox', { name: 'Epic brief', exact: true });
      await visible(brief);
      await brief.fill('Passive epic brief uses its existing editor.');
      await expect(page.locator('.mobile-editor-focus:visible, .mobile-editor-bar:visible')).toHaveCount(0);
      await brief.press('Escape');
      await page.waitForFunction(() => !Alpine.$data(document.body).epicEditingBrief);
      if (width >= 768) {
        await openTicket(page, 'kon-draft');
        await page.locator('[x-ref="bodyPreview"]:visible').click();
        await visible(model(page, 'editForm.body'));
        await expect(page.locator('.mobile-editor-focus:visible, .mobile-editor-bar:visible, #mobile-description-editor:visible')).toHaveCount(0);
        await visible(page.locator('[x-ref="bodyEditor"]:visible'));
      }
      await noPageOverflow(page);
    });
  });
});

for (const width of [390, 1280]) test(`standalone draft pickup after reload / ${width}px`, async t => {
  // Creation sends `none`; the daemon persists and returns a blank pipeline.
  const draft = ticket('kon-standalone', 'Standalone draft', {
    pipeline: '', stage: '', stages: [], notify: [], ready: false, blockers: ['kon-blocker'],
  });
  await withPage(t, width, 'dark', async (page, fixture) => {
    await page.reload({ waitUntil: 'domcontentloaded' });
    await ready(page);
    fixture.behavior.pickupBlocked = new Set([draft.id]);
    await openTicketStartForm(page, draft.id);
    const dialog = page.getByRole('dialog', { name: draft.title });
    await expect(dialog.locator('#init-pipeline')).toHaveValue('none');
    await expect(dialog.locator('.status-chip[data-status="todo"]')).toHaveText('Queued');
    await expect(dialog.getByText('Saves these settings and requests a run. Unresolved dependencies can block pickup.', { exact: true })).toBeVisible();
    await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText(`${draft.id}: Queued`, { exact: true })).toBeVisible();
    assert.equal(fixture.mutations.at(-1).body.pipeline, 'none');
    assert.equal(fixture.mutations.at(-1).ticket.status, 'todo');
    assert.deepEqual(fixture.enqueued, []);
  }, { records: [draft], hasTouch: width < 768 });
});

describe('start-dialog notification availability', { concurrency: 2 }, () => {
  async function openStartDialog(page) {
    await openTicketStartForm(page, 'kon-draft');
    const dialog = page.getByRole('dialog', { name: /Primary draft$/ });
    await visible(dialog);
    return dialog;
  }

  async function choices(page) {
    return page.evaluate(() => {
      const form = Alpine.$data(document.body).initForm;
      return { notify: [...form.notify], notify_channels: [...form.notifyChannels] };
    });
  }

  async function unavailableControls(dialog, loading = false) {
    const group = dialog.getByRole('group', { name: 'notify me', exact: true });
    assert.equal(await group.getAttribute('aria-describedby'), loading ? 'init-notify-loading' : 'init-notify-unavailable');
    await expect(group).toHaveAccessibleDescription(loading
      ? 'Waiting for notification configuration. If loading does not finish, close and reopen this dialog to retry.'
      : /No notification channels are configured\..*To start without notifications, select off first, even if it is already selected\. Configure notifications/);
    assert.equal(await group.getByRole('radiogroup', { name: 'notify me', exact: true }).count(), 1);
    assert.equal(await group.getByRole('radio').count(), 3);
    for (const radio of await group.getByRole('radio').all()) {
      const off = (await radio.textContent()).trim().toLowerCase() === 'off';
      assert.equal(await radio.isDisabled(), loading || !off);
    }
    assert.equal(await dialog.getByRole('button', { name: 'custom', exact: true }).isDisabled(), true);
    const chips = dialog.locator('button.notify-chip');
    assert.ok(await chips.count(), 'Custom status controls exist even when collapsed');
    for (const chip of await chips.all()) assert.equal(await chip.isDisabled(), true);
  }

  async function noChannelGuidance(dialog) {
    const help = dialog.locator('#init-notify-help');
    await visible(help);
    assert.match((await help.innerText()).replace(/\s+/g, ' '), /No notification channels are configured\..*notifications\.channels.*restart the daemon\. To start without notifications, select off first, even if it is already selected\./);
    const link = help.getByRole('link');
    assert.equal(await link.getAttribute('href'), 'https://worksonmyai.github.io/kontora/configuration/#notifications');
    assert.equal(await link.getAttribute('target'), '_blank');
    assert.deepEqual((await link.getAttribute('rel')).split(/\s+/).sort(), ['noopener', 'noreferrer']);
    await link.scrollIntoViewIfNeeded();
    await inViewport(link);
  }

  async function start(page, fixture, dialog, priorSettingsWrites = 0) {
    assert.equal(fixture.mutations.length, priorSettingsWrites, 'Notification choices must not autosave before init');
    assert.equal(settingsWrites(fixture).length, priorSettingsWrites);
    const [response] = await Promise.all([
      page.waitForResponse(r => r.url() === base + '/api/tickets/kon-draft/init' && r.request().method() === 'POST'),
      dialog.getByRole('button', { name: 'Set up and run', exact: true }).click(),
    ]);
    assert.equal(response.status(), 200);
    await dialog.waitFor({ state: 'hidden' });
    assert.equal(fixture.mutations.length, priorSettingsWrites + 1, 'Only the init request may write after Settings');
    const mutation = fixture.mutations.at(-1);
    assert.equal(mutation.method, 'POST');
    assert.equal(mutation.path, '/api/tickets/kon-draft/init');
    return { notify: mutation.body.notify, notify_channels: mutation.body.notify_channels };
  }

  test('same Start dialog keeps a newer reload after an older config response', async t => {
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      let release;
      const pending = new Promise(resolve => { release = resolve; });
      let reads = 0;
      await page.route('**/api/config', async route => {
        const old = ++reads === 1;
        if (old) await pending;
        await route.fulfill({ json: old ? { ...fixture.config, default_notify: [], default_channels: ['ops'] } : fixture.config });
      });
      try {
        await page.evaluate(() => {
          const state = Alpine.$data(document.body);
          state.configCache = null;
          window.__openingStart = state.openInitModal(state.selectedTicket);
        });
        const dialog = page.getByRole('dialog', { name: /Primary draft$/ });
        await visible(dialog);
        await expect.poll(() => reads).toBe(1);
        await reloadConfig(page, fixture, { default_notify: ['done'], default_channels: [] });
        await expect.poll(() => choices(page)).toEqual({ notify: ['done'], notify_channels: [] });
        release();
        await page.evaluate(() => window.__openingStart);
        await expect.poll(() => choices(page)).toEqual({ notify: ['done'], notify_channels: [] });
        await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
        await visible(dialog.getByText('Choose a notification channel, configure an inherited route, or turn notifications off.', { exact: true }));
        assert.equal(fixture.mutations.length, 0);
        await dialog.getByRole('radio', { name: 'off', exact: true }).click();
        assert.deepEqual(await start(page, fixture, dialog), { notify: [], notify_channels: [] });
      } finally { release(); }
    }, { config: { channels: ['ops'], default_channels: ['ops'] } });
  });

  for (const width of [390, 1280]) test(`Start and rail notification choosers exclude reserved none / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await dialog.getByRole('button', { name: 'custom', exact: true }).click();
      await expect(dialog.locator('.notify-chip[data-status="none"]')).toHaveCount(0);
      await visible(dialog.locator('.notify-chip[data-status="awaiting_data"]'));
      await page.keyboard.press('Escape');
      await expect(dialog).toBeHidden();
      await openTicket(page, 'kon-draft');
      const metadata = await openDetailNotifications(page);
      await metadata.getByRole('button', { name: 'Custom', exact: true }).click();
      await expect(metadata.locator('.notify-chip[data-status="none"]')).toHaveCount(0);
      await visible(metadata.locator('.notify-chip[data-status="awaiting_data"]'));
      assert.deepEqual(fixture.mutations, [], 'Opening either chooser does not save a preference');
    }, { config: { channels: ['ops'], default_channels: ['ops'], custom_statuses: ['none', 'awaiting_data'] } });
  });

  const needsMe = ['paused', 'human_review', 'waiting'];
  const finished = ['human_review', 'done'];
  const repository = '/fixtures/repository-with-a-long-name';

  async function followsDefaults(page) {
    return page.evaluate(() => Alpine.$data(document.body).initForm.notifyFollowsDefaults);
  }

  async function reloadConfig(page, fixture, patch) {
    Object.assign(fixture.config, patch);
    const response = page.waitForResponse(r => r.url() === base + '/api/config' && r.request().method() === 'GET');
    await page.evaluate(() => window.__fixtureSSE.forEach(es => es.emit('config_reloaded')));
    assert.equal((await response).status(), 200);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).configCache)).toEqual(fixture.config);
  }

  for (const [name, stored, global, project, expected, follows] of [
    ['missing ticket preference', {}, needsMe, {}, needsMe, true],
    ['null ticket preference', { notify: null }, needsMe, {}, needsMe, true],
    ['no global preference', {}, undefined, {}, [], true],
    ['global Off', {}, [], {}, [], true],
    ['project preference', {}, needsMe, { notify: ['done'] }, ['done'], true],
    ['project null inherits global', {}, needsMe, { notify: null }, needsMe, true],
    ['project Off', {}, needsMe, { notify: [] }, [], true],
    ['stored Off', { notify: [] }, needsMe, { notify: ['done'] }, [], false],
    ['stored custom preference', { notify: ['waiting'] }, needsMe, { notify: [] }, ['waiting'], false],
  ]) test(`notification defaults preselect and submit / ${name}`, async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await expect.poll(() => choices(page)).toEqual({ notify: expected, notify_channels: [] });
      assert.equal(await followsDefaults(page), follows);
      if (!expected.length) await expect(dialog.getByRole('radio', { name: 'off', exact: true })).toHaveAttribute('aria-checked', 'true');
      if (expected === needsMe) await expect(dialog.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      for (const status of expected) await expect(dialog.locator(`.notify-chip[data-status="${status}"]`)).toHaveAttribute('aria-pressed', 'true');
      assert.deepEqual(fixture.mutations, []);
      assert.deepEqual(await start(page, fixture, dialog), { notify: follows ? undefined : expected, notify_channels: [] });
      assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), !follows, 'Inherited statuses must be omitted, not serialized as Off');
    }, { ticket: stored, config: { channels: ['ops'], default_channels: ['ops'], default_notify: global,
      projects: [{ name: 'Fixture repository', path: repository, ...project }] } });
  });

  for (const width of [390, 1280]) test(`Settings notification preset reloads into an unset start dialog / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await routeTo(page, '#/settings/notifications');
      const modes = settingsView(page).getByRole('radiogroup', { name: 'Default notification statuses', exact: true });
      await modes.getByRole('radio', { name: 'when it needs me', exact: true }).click();
      await expect(modes.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      await settingsButton(page, 'Save & reload').click();
      await page.waitForFunction(() => !Alpine.$data(document.body).settingsSaving);
      assert.equal(settingsWrites(fixture).length, 1);
      const saved = yaml.parseDocument(fixture.rawConfig, { intAsBigInt: true });
      assert.deepEqual(saved.getIn(['notifications', 'default_statuses']).toJSON(), needsMe);
      saved.deleteIn(['notifications', 'default_statuses']);
      assert.equal(String(saved), String(yaml.parseDocument(settingsRaw, { intAsBigInt: true })),
        'Saving notification statuses must preserve unrelated YAML nodes, comments and aliases');
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).configCache.default_notify)).toEqual(needsMe);
      await routeTo(page, '#/');
      await routeTo(page, '#/settings/notifications');
      await expect(modes.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).settingsDirty()), false);
      const dialog = await openStartDialog(page);
      await expect.poll(() => choices(page)).toEqual({ notify: needsMe, notify_channels: [] });
      await expect(dialog.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      assert.equal(await followsDefaults(page), true);
      assert.deepEqual(await start(page, fixture, dialog, 1), { notify: undefined, notify_channels: [] });
      assert.equal(Object.hasOwn(fixture.mutations.at(-1).body, 'notify'), false);
      assert.equal(fixture.mutations.length, 2);
    }, { rawConfig: settingsRaw, settingsNotificationReload: true,
      config: { channels: ['hook', 'telegram'], default_channels: ['hook'] } });
  });

  test('untouched notification defaults follow path and configuration changes', async t => {
    const projects = [
      { name: 'Fixture repository', path: repository },
      { name: 'Finished project', path: '/fixtures/finished', notify: finished },
      { name: 'Silent project', path: '/fixtures/silent', notify: [] },
    ];
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await expect.poll(() => choices(page)).toEqual({ notify: needsMe, notify_channels: [] });
      for (const [path, expected] of [
        ['/fixtures/finished', finished], ['/fixtures/silent', []], ['/fixtures/unmatched', needsMe],
      ]) {
        await dialog.locator('#init-path').fill(path);
        await expect.poll(() => choices(page)).toEqual({ notify: expected, notify_channels: [] });
        assert.equal(await followsDefaults(page), true);
      }
      await reloadConfig(page, fixture, { default_notify: ['waiting'] });
      await expect.poll(() => choices(page)).toEqual({ notify: ['waiting'], notify_channels: [] });
      await dialog.locator('#init-path').fill(repository);
      await reloadConfig(page, fixture, { projects: [{ ...projects[0], notify: ['done'] }, ...projects.slice(1)] });
      await expect.poll(() => choices(page)).toEqual({ notify: ['done'], notify_channels: [] });
      assert.equal(await followsDefaults(page), true);
      assert.deepEqual(await start(page, fixture, dialog), { notify: undefined, notify_channels: [] });
      assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), false);
      assert.equal(fixture.mutations[0].body.path, repository);
    }, { config: { projects, channels: ['ops'], default_channels: ['ops'], default_notify: needsMe } });
  });

  for (const choice of ['stored Off', 'stored statuses', 'preset', 'custom', 'explicit Off']) {
    test(`path and configuration changes preserve explicit notification choices / ${choice}`, async t => {
      const stored = choice === 'stored Off' ? { notify: [] } : choice === 'stored statuses' ? { notify: ['waiting'] } : {};
      const expected = choice === 'preset' ? finished : choice === 'custom' ? [...needsMe, 'done']
        : choice === 'stored statuses' ? ['waiting'] : [];
      await withPage(t, 1280, 'dark', async (page, fixture) => {
        const dialog = await openStartDialog(page);
        await expect.poll(() => choices(page)).toEqual({ notify: stored.notify ?? needsMe, notify_channels: [] });
        if (choice === 'preset') await dialog.getByRole('radio', { name: 'when it is finished', exact: true }).click();
        if (choice === 'explicit Off') await dialog.getByRole('radio', { name: 'off', exact: true }).click();
        if (choice === 'custom') {
          await dialog.getByRole('button', { name: 'custom', exact: true }).click();
          await dialog.locator('.notify-chip[data-status="done"]').click();
        }
        assert.equal(await followsDefaults(page), false);
        await dialog.locator('#init-path').fill('/fixtures/other');
        await expect.poll(() => choices(page)).toEqual({ notify: expected, notify_channels: [] });
        await reloadConfig(page, fixture, { default_notify: ['cancelled'],
          projects: [...fixture.config.projects, { name: 'Other', path: '/fixtures/other', notify: ['open'] }] });
        await expect.poll(() => choices(page)).toEqual({ notify: expected, notify_channels: [] });
        assert.equal(await followsDefaults(page), false);
        assert.deepEqual(await start(page, fixture, dialog), { notify: expected, notify_channels: [] });
        assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), true);
      }, { ticket: stored, config: { channels: ['ops'], default_channels: ['ops'], default_notify: needsMe } });
    });
  }

  test('channel-only start edits keep following status defaults and omit notify', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await expect.poll(() => choices(page)).toEqual({ notify: needsMe, notify_channels: [] });
      await dialog.getByRole('button', { name: 'ops', exact: true }).click();
      assert.equal(await followsDefaults(page), true);
      await dialog.locator('#init-path').fill('/fixtures/other');
      await expect.poll(() => choices(page)).toEqual({ notify: finished, notify_channels: ['ops'] });
      await reloadConfig(page, fixture, { projects: [fixture.config.projects[0]], default_notify: ['waiting'] });
      await expect.poll(() => choices(page)).toEqual({ notify: ['waiting'], notify_channels: ['ops'] });
      assert.equal(await followsDefaults(page), true);
      assert.deepEqual(await start(page, fixture, dialog), { notify: undefined, notify_channels: ['ops'] });
      assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), false);
    }, { config: { channels: ['ops', 'team'], default_channels: ['team'], default_notify: needsMe,
      projects: [{ name: 'Fixture repository', path: repository }, { name: 'Other', path: '/fixtures/other', notify: finished }] } });
  });

  test('enabled global default without channels stays selected until explicit Off recovery', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await expect.poll(() => choices(page)).toEqual({ notify: needsMe, notify_channels: [] });
      await unavailableControls(dialog);
      await noChannelGuidance(dialog);
      await expect(dialog.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      await expect(dialog.getByRole('radio', { name: 'off', exact: true })).toHaveAttribute('aria-checked', 'false');
      await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
      await visible(dialog.getByText('Choose a notification channel, configure an inherited route, or turn notifications off.', { exact: true }));
      assert.deepEqual(fixture.mutations, []);
      assert.equal(fixture.requests.includes('POST /api/tickets/kon-draft/init'), false);
      assert.equal(await followsDefaults(page), true);
      await dialog.getByRole('radio', { name: 'off', exact: true }).click();
      assert.equal(await followsDefaults(page), false);
      assert.deepEqual(await start(page, fixture, dialog), { notify: [], notify_channels: [] });
      assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), true);
    }, { config: { channels: [], default_channels: [], default_notify: needsMe } });
  });

  for (const width of [390, 1280]) for (const folder of ['primary', source]) for (const stored of ['unset', 'null', 'Off']) {
    test(`channel-only rail edits preserve status intent / ${folder} / ${stored} / ${width}px`, async t => {
      const record = ticket('kon-draft', 'Channel-only fixture', { source: folder,
        ...(stored === 'Off' ? { notify: [] } : stored === 'null' ? { notify: null } : {}) });
      await withPage(t, width, 'dark', async (page, fixture) => {
        await openTicket(page, record.id, folder);
        const metadata = await openDetailNotifications(page);
        const editor = metadata.getByRole('radiogroup', { name: 'notify me', exact: true });
        await visible(editor);
        const path = detailPath(folder, record.id);
        for (const [channel, expected] of [['ops', ['ops']], ['inherit · team', []]]) {
          const response = page.waitForResponse(r => r.url() === base + path && r.request().method() === 'PUT');
          await metadata.getByRole('button', { name: channel, exact: true }).click();
          assert.equal((await response).status(), 200);
          await page.waitForFunction(() => !Alpine.$data(document.body).notifySaving);
          const mutation = fixture.mutations.at(-1);
          assert.equal(mutation.path, path);
          assert.equal(Object.hasOwn(mutation.body, 'notify'), stored === 'Off');
          assert.deepEqual(mutation.body, stored === 'Off' ? { notify: [], notify_channels: expected } : { notify_channels: expected });
          const saved = fixture.records.get(`${folder}/${record.id}`);
          assert.equal(Object.hasOwn(saved, 'notify'), stored !== 'unset');
          assert.deepEqual(saved.notify, record.notify);
        }
        assert.equal(fixture.mutations.length, 2);
      }, { records: [record], config: { channels: ['ops', 'team'], default_channels: ['team'], default_notify: needsMe } });
    });
  }

  for (const width of [1280, 390]) {
    test(`no configured channels, already off / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        const dialog = await openStartDialog(page);
        await unavailableControls(dialog);
        await noChannelGuidance(dialog);
        const off = dialog.getByRole('radio', { name: 'off', exact: true });
        assert.equal(await off.getAttribute('aria-checked'), 'true');
        const submit = dialog.getByRole('button', { name: 'Set up and run', exact: true });
        assert.equal(await submit.isDisabled(), false);
        await inViewport(submit);
        await noPageOverflow(page);
        assert.deepEqual(await start(page, fixture, dialog), { notify: [], notify_channels: [] });
      }, { config: { channels: [], default_channels: [] }, ticket: { notify: [], notify_channels: [] } });
    });
  }

  for (const notify of [['paused', 'done'], []]) {
    test(`removed channel keeps initial choices until explicit Off recovery / ${notify.length ? 'enabled' : 'already off'}`, async t => {
      const initial = { notify, notify_channels: ['removed-channel'] };
      await withPage(t, 1280, 'dark', async (page, fixture) => {
        const dialog = await openStartDialog(page);
        await unavailableControls(dialog);
        await noChannelGuidance(dialog);
        assert.deepEqual(await choices(page), initial);
        assert.equal(await dialog.getByRole('radio', { name: 'off', exact: true }).getAttribute('aria-checked'), String(!notify.length));
        for (const status of ['paused', 'done']) {
          assert.equal(await dialog.locator(`.notify-chip[data-status="${status}"]`).getAttribute('aria-pressed'), String(notify.includes(status)));
        }
        assert.deepEqual(fixture.mutations, []);
        await dialog.getByRole('radio', { name: 'off', exact: true }).click();
        assert.deepEqual(await choices(page), { notify: [], notify_channels: [] });
        assert.equal(await dialog.getByRole('radio', { name: 'off', exact: true }).getAttribute('aria-checked'), 'true');
        assert.deepEqual(await start(page, fixture, dialog), { notify: [], notify_channels: [] });
      }, { config: { channels: [], default_channels: [] }, ticket: initial });
    });
  }

  test('one configured channel without an inherited route enables choices and requires a channel', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      const group = dialog.getByRole('radiogroup', { name: 'notify me', exact: true });
      for (const radio of await group.getByRole('radio').all()) assert.equal(await radio.isDisabled(), false);
      assert.equal(await dialog.getByRole('button', { name: 'custom', exact: true }).isDisabled(), false);
      assert.equal(await dialog.locator('#init-notify-help').isVisible(), false);
      const notificationGroup = dialog.getByRole('group', { name: 'notify me', exact: true });
      assert.equal(await notificationGroup.getAttribute('aria-describedby'), null);
      await expect(notificationGroup).toHaveAccessibleDescription('');
      const needs = group.getByRole('radio', { name: 'when it needs me', exact: true });
      await needs.click();
      assert.deepEqual(await choices(page), { notify: ['paused', 'human_review', 'waiting'], notify_channels: [] });
      const submit = dialog.getByRole('button', { name: 'Set up and run', exact: true });
      assert.equal(await submit.isDisabled(), false);
      await submit.click();
      const error = dialog.getByText('Choose a notification channel, configure an inherited route, or turn notifications off.', { exact: true });
      await visible(error);
      assert.deepEqual(fixture.mutations, []);
      assert.equal(fixture.requests.includes('POST /api/tickets/kon-draft/init'), false);
      const channel = dialog.getByRole('button', { name: 'ops', exact: true });
      assert.equal(await channel.isDisabled(), false);
      await channel.click();
      await error.waitFor({ state: 'hidden' });
      await group.getByRole('radio', { name: 'off', exact: true }).click();
      assert.deepEqual(await choices(page), { notify: [], notify_channels: ['ops'] });
      await needs.click();
      assert.equal(await channel.getAttribute('aria-pressed'), 'true');
      assert.deepEqual(await start(page, fixture, dialog), {
        notify: ['paused', 'human_review', 'waiting'], notify_channels: ['ops'],
      });
    }, { config: { channels: ['ops'], default_channels: [] }, ticket: { notify: [], notify_channels: [] } });
  });

  test('pending configuration blocks an unset start until global defaults are visible', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const dialog = await openStartDialog(page);
      await unavailableControls(dialog, true);
      assert.equal(await followsDefaults(page), true);
      assert.deepEqual(await choices(page), { notify: [], notify_channels: [] });
      await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
      await visible(dialog.getByText('Waiting for notification configuration. Close and reopen this dialog if loading does not finish.', { exact: true }));
      assert.deepEqual(fixture.mutations, []);
      assert.equal(fixture.requests.includes('POST /api/tickets/kon-draft/init'), false);
      fixture.releaseConfig();
      await expect.poll(() => choices(page)).toEqual({ notify: needsMe, notify_channels: [] });
      await expect(dialog.getByRole('radio', { name: 'when it needs me', exact: true })).toHaveAttribute('aria-checked', 'true');
      assert.equal(await followsDefaults(page), true);
      assert.deepEqual(await start(page, fixture, dialog), { notify: undefined, notify_channels: [] });
      assert.equal(Object.hasOwn(fixture.mutations[0].body, 'notify'), false);
    }, { configRetryPending: true, config: { channels: ['ops'], default_channels: ['ops'], default_notify: needsMe } });
  });

  for (const pending of [true, false]) {
    test(`${pending ? 'pending' : 'failed'} config disables even Off without changing initial choices`, async t => {
      const initial = { notify: ['paused'], notify_channels: ['ops'] };
      await withPage(t, 1280, 'dark', async (page, fixture) => {
        const failure = pending ? null : page.waitForResponse(r => r.url() === base + '/api/config' && r.status() === 503);
        let dialog = await openStartDialog(page);
        if (failure) await failure;
        await unavailableControls(dialog, true);
        const help = dialog.locator('#init-notify-help');
        await visible(help);
        assert.match(await help.innerText(), /loading/i);
        assert.equal(await help.getByRole('link').isVisible(), false);
        assert.deepEqual(await choices(page), initial);
        await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
        await visible(dialog.getByText('Waiting for notification configuration. Close and reopen this dialog if loading does not finish.', { exact: true }));
        assert.deepEqual(fixture.mutations, []);
        assert.equal(fixture.requests.includes('POST /api/tickets/kon-draft/init'), false);
        if (pending) {
          fixture.releaseConfig();
        } else {
          fixture.behavior.configFailure = false;
          await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
          dialog = await openStartDialog(page);
        }
        await page.waitForFunction(() => {
          const radios = document.querySelectorAll('[aria-labelledby="init-modal-title"] [role="radio"]');
          return radios.length === 3 && [...radios].every(radio => !radio.disabled);
        });
        await help.waitFor({ state: 'hidden' });
        const group = dialog.getByRole('group', { name: 'notify me', exact: true });
        assert.equal(await group.getAttribute('aria-describedby'), null);
        await expect(group).toHaveAccessibleDescription('');
        assert.equal(await dialog.getByRole('button', { name: 'custom', exact: true }).isDisabled(), false);
        assert.equal(await dialog.getByRole('button', { name: 'ops', exact: true }).isDisabled(), false);
        assert.deepEqual(await choices(page), initial);
        assert.deepEqual(await start(page, fixture, dialog), initial);
      }, { configRetryPending: pending, configFailure: !pending,
        config: { channels: ['ops'], default_channels: ['ops'] }, ticket: initial });
    });
  }
});

for (const width of [390, 1280]) {
  test(`Archive settles and reloads after navigation through shipped Alpine / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      for (let visit = 1; visit <= 3; visit++) {
        await routeTo(page, '#/archive');
        await visible(page.getByText('Archived fixture', { exact: true }));
        await page.waitForFunction(() => !Alpine.$data(document.body).archiveLoading);
        assert.equal(fixture.archiveQueries.length, visit);
        await routeTo(page, '#/');
        await page.locator('#archive-view').waitFor({ state: 'detached' });
      }
      assert.deepEqual(fixture.mutations, []);
    });
  });

  test(`large-board search finds a secondary row beyond the initial window / ${width}px`, async t => {
    const records = Array.from({ length: 110 }, (_, i) => ticket(`kon-offpage-${i}`, `Secondary ${String(i).padStart(3, '0')}`,
      { source, kontora: false, can_control: false }));
    const last = records.at(-1), key = `${source}/${last.id}`;
    await withPage(t, width, 'dark', async (page, fixture) => {
      const phone = width === 390;
      const card = phone ? phoneRow(page, key) : page.locator(`[data-ticket-id=${JSON.stringify(key)}]`);
      if (phone) await expect(phoneTile(page, 'open')).toContainText('110');
      else await expect(page.locator('#col-open .kt-card').first()).toBeVisible();
      await expect(card).toHaveCount(0);
      const search = phone ? phoneSearch(page) : page.getByRole('textbox', { name: 'Search tickets', exact: true });
      await search.fill(last.id);
      await expect(card).toBeVisible();
      assert.ok(fixture.boardQueries.some(q => q.text === last.id));
      if (phone) {
        await search.clear();
        await selectPhoneStatus(page, ':all');
        await expect(phoneRows(page)).toHaveCount(100);
        await expect(card).toHaveCount(0);
        await phoneList(page).getByRole('button', { name: 'Load more', exact: true }).click();
        await expect(phoneRows(page)).toHaveCount(110);
        await expect(card).toBeVisible();
        assert.ok(fixture.boardQueries.some(q => q.windows.some(w => w.column === ':results' && w.continue)));
      }
      assert.deepEqual(fixture.mutations, []);
    }, { onlyRecords: true, records });
  });
}

test('off-page secondary deep link starts with the exact source-qualified detail', async t => {
  const id = 'kon-namesake';
  const records = [ticket(id, 'Local namesake'), ticket(id, 'Remote namesake', { source, kontora: false, can_control: false })];
  for (const width of [390, 1280]) await t.test(String(width), async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      const hash = `#/s/${source}/t/${id}`;
      await expect(page).toHaveURL(url => url.hash === hash);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket?.title)).toBe('Remote namesake');
      assert.deepEqual(fixture.boardQueries, []);
      assert.ok(fixture.requests.includes(`GET /api/sources/${source}/tickets/${id}`));
      assert.ok(!fixture.requests.includes(`GET /api/tickets/${id}`));
    }, { onlyRecords: true, records, hash: `#/s/${source}/t/${id}` });
  });
});

test('phone bulk review includes eligible tickets beyond its first page and keeps the reviewed set', async t => {
  const drafts = Array.from({ length: 102 }, (_, i) => ticket(`kon-bulk-${i}`, `Draft ${String(i).padStart(3, '0')}`));
  const late = ticket('kon-late', 'Eligible after review', { status: 'todo' });
  await withPage(t, 390, 'dark', async (page, fixture) => {
    const list = phoneList(page);
    await expect(phoneRows(page)).toHaveCount(100);
    await list.getByRole('button', { name: 'Select', exact: true }).click();
    await list.getByRole('button', { name: 'Select All', exact: true }).click();
    await expect(list.getByRole('status').filter({ hasText: '102 selected' })).toBeVisible();
    assert.ok(!fixture.boardQueries.some(q => q.windows.some(w => w.column === ':eligible')));
    await page.getByRole('button', { name: 'Queue 102', exact: true }).click();
    const review = page.getByRole('list', { name: 'Reviewed tickets' });
    await expect(review.getByRole('listitem')).toHaveCount(102);
    await expect(review.getByText('Draft 101', { exact: true })).toBeVisible();
    assert.ok(fixture.boardQueries.some(q => q.windows.some(w => w.column === ':eligible' && w.continue)));
    const before = fixture.boardQueries.length;
    const eligible = fixture.records.get(`primary/${late.id}`);
    eligible.status = 'open';
    await page.evaluate(row => window.__fixtureSSE.find(stream => stream.url === '/api/events').emit('ticket_updated', row), eligible);
    await expect.poll(() => fixture.boardQueries.length).toBeGreaterThan(before);
    await expect(review.getByRole('listitem')).toHaveCount(102);
    await expect(review.getByText(late.title, { exact: true })).toHaveCount(0);
    assert.deepEqual(fixture.mutations, []);
  }, { onlyRecords: true, records: [...drafts, late], hash: '#/column/open' });
});

test('phone More counts Archive, then Archive filters and pages by archive date', async t => {
  const now = new Date('2026-10-02T10:00:00Z');
  const record = ticket('archived', 'Literal archived ID', { status: 'done', archived_at: stamp });
  const older = ticket('kon-older', 'Archived last month', { status: 'done', archived_at: '2026-09-01T10:00:00Z' });
  const recent = Array.from({ length: 101 }, (_, i) => ticket(`kon-recent-${i}`, `Recent ${i}`, { status: 'done', archived_at: stamp }));
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await phoneDestination(page, 'More').click();
    const archive = page.getByRole('button', { name: /^Archive/ }).filter({ visible: true });
    await expect(archive).toContainText('103');
    assert.ok(fixture.requests.includes(`GET ${archiveCountPath}`));
    assert.deepEqual(fixture.archiveQueries, []);
    await archive.click();
    const rows = page.locator('[data-archive-mobile-open]');
    await expect(rows).toHaveCount(100);
    const filters = page.getByRole('group', { name: 'Archive filters', exact: true });
    await filters.getByRole('button', { name: 'Any time', exact: true }).click();
    await page.getByRole('dialog', { name: 'Archive date' }).getByRole('button', { name: 'Last 7 days', exact: true }).click();
    const more = page.getByRole('button', { name: 'Show more (2 remaining)', exact: true });
    await expect(more).toBeVisible();
    assert.deepEqual(fixture.archiveQueries.at(-1), {
      text: '', tokens: [], status: 'all', project: '', pipeline: 'all', agent: 'all',
      cutoff_ms: now.getTime() - 7 * 86400000, sort_key: 'archived', sort_dir: 'desc', limit: 100, offset: 0,
    });
    await more.click();
    await expect(rows).toHaveCount(102);
    assert.equal(fixture.archiveQueries.at(-1).offset, 100);
    assert.equal(fixture.archiveQueries.at(-1).cutoff_ms, fixture.archiveQueries.at(-2).cutoff_ms);
    await expect(page.getByTitle(older.title, { exact: true })).toHaveCount(0);
    await page.getByText(record.title, { exact: true }).click();
    await expect(page).toHaveURL(/#\/archive\/t\/archived$/);
    await expect(page.locator('.archive-detail')).toContainText(record.title);
    await expect.poll(() => fixture.requests.includes('GET /api/ticket/archived')).toBe(true);
    assert.ok(!fixture.requests.includes('GET /api/tickets/archived'));
  }, { onlyRecords: true, records: [record, older, ...recent], beforeNavigation: page => page.clock.setFixedTime(now) });
});

// Core steps 1–4 use the shipped embedded bundle and real controls, not component mutation.
async function openDetailNotifications(page) {
  await detailPanel(page, 'Ticket');
  if (await mobileDetail(page).isVisible()) {
    await mobileDetail(page).getByRole('button', { name: /^Run settings\b/ }).click();
  } else await openRunSettings(page);
  const metadata = page.locator('[data-detail-metadata]:visible');
  const disclosure = metadata.locator('details').filter({ has: page.locator('summary', { hasText: /^Details$/ }) });
  if (await disclosure.getAttribute('open') === null) await disclosure.locator('summary').click();
  await metadata.locator('[x-text="notifyRailLabel()"]:visible').click();
  await expect(metadata.getByRole('radiogroup', { name: 'notify me', exact: true })).toBeVisible();
  return metadata;
}
const coreHistory = () => [
  { stage: 'code', run: 0, summary: 'Legacy first implementation.', exit_code: 1 },
  { stage: 'plan', run: 0, summary: 'Interleaved plan.', exit_code: 0 },
  { stage: 'code', run: 0, kind: 'annotation', summary: 'Annotation evidence.', exit_code: 0 },
  { stage: 'code', run: 0, imported: true, summary: 'Imported evidence without local artifacts.', exit_code: 0 },
  { stage: 'code', run: 0, summary: 'Legacy last implementation.', exit_code: 0 },
].map(h => ({ started_at: stamp, completed_at: stamp, agent: 'fixture-agent', ...h }));
const coreChanges = { base: 'main', branch: 'fixture/core', commits: [{ sha: 'b0123456789', subject: 'Independent Changes fixture commit' }],
  files: [{ path: 'internal/core-fixture.go', added: 17, deleted: 4 }] };

for (const [width, entry] of [[390, 'Changes tab'], [1280, 'header commits']]) {
  test(`ticket Changes shows committed branch details via ${entry}`, async t => {
    const title = 'Export report update';
    const branch = 'fixture/export-report', baseRef = 'release/2.x';
    const commits = [
      { sha: '7cd8abc', subject: 'Retain export markers' },
      { sha: 'c5b10ef', subject: 'Record rejected exports' },
    ];
    const files = [
      { path: 'docs/export.md', added: 1, deleted: 0 },
      { path: 'internal/export/report.go', added: 15, deleted: 4 },
      { path: 'internal/export/report_test.go', added: 12, deleted: 0 },
      { path: 'internal/export/legacy.go', added: 0, deleted: 5 },
    ];
    await withPage(t, width, 'light', async (page, fixture) => {
      if (entry === 'header commits') {
        await page.getByRole('listitem', { name: `Ticket kon-export: ${title}`, exact: true }).click();
        // The header names the newest commit and links the rest to Changes.
        const header = page.locator('[data-ticket-meta]');
        await expect(header.getByRole('button', { name: `Copy commit ${commits[0].sha}`, exact: true })).toBeVisible();
        await expect(header.getByText(commits[0].subject, { exact: true })).toBeVisible();
        await expect(page.getByText('docs/export.md', { exact: true }).filter({ visible: true })).toHaveCount(0);
        await header.getByRole('button', { name: '1 more commit in Changes', exact: true }).click();
      } else {
        await openTicket(page, 'kon-export');
        await detailPanel(page, 'Changes');
      }
      const changes = page.getByRole('region', { name: 'Changes', exact: true });
      await expect(changes.getByText(`vs ${baseRef}`, { exact: true })).toBeVisible();
      await expect(changes.getByRole('heading', { name: 'Commits', exact: true })).toBeVisible();
      for (const { sha, subject } of commits) {
        const commit = changes.locator('.detail-commit').filter({ has: page.getByText(subject, { exact: true }) });
        await expect(commit.getByText(subject, { exact: true })).toBeVisible();
        await expect(commit.getByText(sha, { exact: true })).toBeVisible();
      }
      await expect(changes.getByRole('heading', { name: '4 changed files', exact: true })).toBeVisible();
      await expect(changes.getByText('+28', { exact: true })).toBeVisible();
      await expect(changes.getByText('−9', { exact: true })).toBeVisible();
      for (const { path, added, deleted } of files) {
        const file = changes.locator('.detail-file').filter({ has: page.getByText(path, { exact: true }) });
        await expect(file.getByText(path, { exact: true })).toBeVisible();
        await expect(file.getByText(`+${added}`, { exact: true })).toBeVisible();
        await expect(file.getByText(`−${deleted}`, { exact: true })).toBeVisible();
      }
      await expect(changes.getByRole('heading', { name: 'Review the worktree' })).toBeVisible();
      await expect(changes.getByText('git status --short', { exact: true })).toBeVisible();
      assert.deepEqual(fixture.mutations, []);
    }, { onlyRecords: true, records: [ticket('kon-export', title, { branch, status: 'human_review' })],
      changes: { 'kon-export': { base: baseRef, branch, commits, files } } });
  });
}

describe('kon91cx core detail workflows', { concurrency: 2 }, () => {
  for (const [width, theme, tab, status] of [
    [768, 'dark', 'summary', 'done'],
    [1280, 'light', 'summary', 'done'],
    [1280, 'dark', 'activity', 'paused'],
    [1280, 'light', 'ticket', 'open'],
  ]) test(`desktop header details stay available / ${tab} / ${width}px`, async t => {
    const branch = 'fixture/sidebar-details', log = '/fixtures/logs/sidebar-details.jsonl';
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      await detailPanel(page, tab[0].toUpperCase() + tab.slice(1));
      const detail = page.locator('[data-ticket-detail]');
      const header = detail.locator('[data-ticket-meta]');
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).activeTab), tab);
      await header.getByRole('button', { name: 'Copy branch', exact: true }).click();
      assert.equal(await page.evaluate(() => window.__fixtureCopied), branch);
      // The breadcrumb copies the ID on every tab.
      const crumb = page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('button', { name: 'kon-draft', exact: true });
      await crumb.click();
      assert.equal(await page.evaluate(() => window.__fixtureCopied), 'kon-draft');
      await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('button', { name: '✓ copied', exact: true })).toBeVisible();
      await expect(header).toContainText('/fixtures/repository-with-a-long-name');
      await expect(header).toContainText('main');
      await expect(header).toContainText('fixture-agent');
      await expect(detail.getByText(`fixture-agent · ${branch}`, { exact: true })).toHaveCount(0);
      // The rail keeps its Details block to copy from on every tab.
      const details = detail.locator('[data-ticket-details]');
      for (const [label, value] of [['Copy ticket ID', 'kon-draft'], ['Copy branch', branch], ['Copy log path', log]]) {
        await details.getByRole('button', { name: label, exact: true }).click();
        assert.equal(await page.evaluate(() => window.__fixtureCopied), value);
      }
      if (captureDirectory) await mobileCapture(page, width, theme, `desktop-header-${tab}`);
      const settings = await openRunSettings(page);
      await settings.getByRole('button', { name: log, exact: true }).click();
      assert.equal(await page.evaluate(() => window.__fixtureCopied), log);
      await expect(settings.getByText('ID', { exact: true })).toBeHidden();
      await page.keyboard.press('Escape');
      await expect(page.getByRole('dialog', { name: 'Run settings', exact: true })).toBeHidden();
      await expect(header.getByRole('button', { name: 'Run settings', exact: true })).toBeFocused();
      await header.getByRole('button', { name: 'kon-blocker · paused', exact: true }).click();
      await expect.poll(() => new URL(page.url()).hash).toBe('#/t/kon-blocker');
      assert.deepEqual(fixture.mutations, []);
      await noPageOverflow(page);
    }, { ticket: { status, history: coreHistory(), branch, base_branch: 'main', last_log: log,
      deps: [{ id: 'kon-blocker', title: 'Sidebar blocker', status: 'paused', source: 'primary' }] },
      records: [ticket('kon-blocker', 'Sidebar blocker', { status: 'paused' })],
      chains: { 'kon-draft': { verdict: 'blocked', nodes: [
        { id: 'kon-blocker', status: 'paused', source: 'primary', direction: 'upstream', holds_chain: true },
      ] } } });
  });

  for (const [status, stage] of [['open', ''], ['todo', 'plan']]) {
    test(`desktop ticket stage and sidebar schedule actions / ${status}`, async t => {
      await withPage(t, 1280, 'dark', async (page, fixture) => {
        const record = fixture.records.get('primary/kon-draft');
        const targetStage = 'code';
        await page.route('**/api/tickets/kon-draft/set-stage', async route => {
          const body = route.request().postDataJSON();
          assert.equal(route.request().method(), 'POST');
          assert.deepEqual(body, { stage: targetStage });
          record.stage = body.stage;
          fixture.mutations.push({ method: 'POST', path: '/api/tickets/kon-draft/set-stage', body });
          await route.fulfill({ contentType: 'application/json', body: JSON.stringify(record) });
        });
        await page.route('**/api/tickets/kon-draft/schedule', async route => {
          const body = route.request().postDataJSON();
          assert.equal(route.request().method(), 'POST');
          if (body.clear) {
            assert.deepEqual(body, { clear: true });
            delete record.scheduled_at;
          } else {
            assert.deepEqual(body, { scheduled_at: '2099-10-01T10:00:00Z' });
            record.scheduled_at = body.scheduled_at;
            record.status = 'open';
          }
          fixture.mutations.push({ method: 'POST', path: '/api/tickets/kon-draft/schedule', body });
          await route.fulfill({ contentType: 'application/json', body: JSON.stringify(record) });
        });
        await openTicket(page, 'kon-draft');
        await detailPanel(page, 'Ticket');
        let settings = await openRunSettings(page);
        const select = settings.getByRole('combobox', { name: 'Start at stage', exact: true });
        await expect(select).toHaveValue(stage);
        await expect(select.getByRole('option', { name: 'plan (first)', exact: true })).toHaveAttribute('value', stage ? 'plan' : '');
        await select.selectOption(targetStage);
        await expect.poll(() => fixture.mutations.length).toBe(1);
        // The popover follows the ticket, not the tab.
        await detailPanel(page, 'Summary');
        settings = await openRunSettings(page);
        const rail = settings.locator('.detail-field').filter({ hasText: /^Schedule/ });
        await rail.getByRole('button', { name: 'Not scheduled', exact: true }).click();
        await rail.getByLabel('Scheduled start', { exact: true }).fill('2099-10-01T10:00');
        await rail.getByRole('button', { name: 'Save', exact: true }).click();
        await expect.poll(() => record.scheduled_at).toBe('2099-10-01T10:00:00Z');
        await rail.getByRole('button', { name: 'Clear schedule', exact: true }).click();
        await expect.poll(() => record.scheduled_at).toBeUndefined();
        assert.deepEqual(fixture.mutations.map(m => m.path), [
          '/api/tickets/kon-draft/set-stage', '/api/tickets/kon-draft/schedule', '/api/tickets/kon-draft/schedule',
        ]);
        assert.equal(record.attempt, 3);
        assert.deepEqual(fixture.enqueued, []);
        await rail.getByRole('button', { name: 'Not scheduled', exact: true }).click();
        await rail.getByLabel('Scheduled start', { exact: true }).fill('2099-10-01T10:00');
        await rail.getByRole('button', { name: 'Save', exact: true }).click();
        await expect.poll(() => record.scheduled_at).toBe('2099-10-01T10:00:00Z');
        await page.getByRole('banner').getByRole('button', { name: 'Run…', exact: true }).click();
        const dialog = page.getByRole('dialog', { name: /Primary draft$/ });
        await expect(dialog).toBeVisible();
        assert.deepEqual(fixture.enqueued, []);
        await dialog.getByRole('button', { name: 'Set up and run', exact: true }).click();
        await expect(page.getByText('kon-draft: Run requested', { exact: true })).toBeVisible();
        assert.deepEqual(fixture.enqueued, [{ id: 'kon-draft', action: 'init' }]);
        assert.equal(fixture.mutations.at(-1).path, '/api/tickets/kon-draft/init');
        assert.equal(record.scheduled_at, undefined);
        assert.equal(record.status, 'todo');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).activeTab), 'summary');
        await noPageOverflow(page);
      }, { ticket: { status, stage, attempt: 3, history: coreHistory() }, config: { channels: ['fixture-chat'], default_channels: ['fixture-chat'] } });
    });
  }

  test('README screenshots', { skip: !captureDirectory }, async t => {
    const width = 1280;
    const now = new Date('2026-11-17T10:30:00Z');
    const ago = minutes => new Date(now.getTime() - minutes * 60_000).toISOString();
    const id = 'DEMO-1042', live = 'DEMO-1044';
    const agent = 'demo-agent';
    const catalog = '/demo/projects/catalog-api', sdk = '/demo/projects/web-sdk';
    const stages = ['plan', 'code', 'review'];
    const summaries = [
      'Keep the default page size. Return `next_cursor` when more results exist.',
      'Added cursor pagination to `GET /catalog/items` and tests for invalid cursors.',
      'Focused tests passed. Requests without a cursor keep the same response format.',
    ];
    const history = stages.map((stage, i) => ({ stage, run: 0, agent, run_outcome: 'complete', exit_code: 0,
      started_at: ago(30 - i * 3), completed_at: ago(28 - i * 3), summary: summaries[i] }));
    const outcome = 'Cursor pagination is complete.';
    const record = ticket(id, 'Add cursor pagination', { status: 'done', stage: 'review', stages, history,
      agent, path: catalog, branch: 'feature/catalog-pagination', base_branch: 'main',
      last_log: '/demo/logs/DEMO-1042.jsonl', created_at: ago(90), updated_at: ago(22), completed_at: ago(22),
      summary: summaries[2], final_summary: outcome + '\n\n- Added optional `cursor` and `limit` parameters.\n- Tested invalid cursors and the final page.\n- Kept the first-page response compatible with existing clients.',
      notify: ['human_review', 'done'] });
    const rows = [
      ['DEMO-1038', 'Define the response format', { path: catalog, status: 'done', stage: 'review', completed_at: ago(180) }],
      [live, 'Add structured request logging', { path: catalog, status: 'in_progress', stage: 'code', started_at: ago(6), can_edit: false }],
      ['DEMO-1046', 'Test token refresh', { path: sdk, status: 'todo', stage: 'plan' }],
      ['DEMO-1047', 'Add a request timeout', { path: sdk, status: 'open', stage: 'plan' }],
      ['DEMO-1048', 'Document pagination examples', { path: catalog, status: 'open', stage: 'plan' }],
      ['DEMO-1049', 'Add a health-check endpoint', { path: catalog, status: 'human_review', stage: 'review', finished_at: ago(14) }],
      ['DEMO-1050', 'Handle rate-limit responses', { path: sdk, status: 'human_review', stage: 'review', finished_at: ago(38) }],
      ['DEMO-1039', 'Publish typed errors', { path: sdk, status: 'done', stage: 'review', completed_at: ago(100) }],
      ['DEMO-1051', 'Retry metadata lookups', { path: catalog, status: 'todo', stage: 'plan' }],
      ['DEMO-1052', 'Show timeout examples', { path: sdk, status: 'open', stage: 'plan' }],
      ['DEMO-1053', 'Validate item filters', { path: catalog, status: 'human_review', stage: 'review', finished_at: ago(20) }],
    ];
    const records = [record, ...rows.map(([demoID, title, overrides], i) => {
      const created_at = ago(240 - i * 17);
      const { completed_at, finished_at, started_at } = overrides;
      return ticket(demoID, title, { stages, agent, created_at,
        updated_at: completed_at ?? finished_at ?? started_at ?? created_at, ...overrides });
    })];
    const transcript = [
      '$ go test ./internal/catalog -run TestRequestLogging',
      'ok  example.com/catalog/internal/catalog  0.018s',
      '',
      'Checking the request log fields before review.',
    ];
    const prices = ['0.28', '1.12', '0.44'];
    const options = {
      onlyRecords: true, records, sidebar: false,
      beforeNavigation: page => page.clock.setFixedTime(now),
      config: { agents: [agent], agent_infos: [{ name: agent, binary: 'pi' }], pipeline_infos: [{ name: 'standard', stages }],
        projects: [{ name: 'Catalog API', path: catalog, agent, pipeline: 'standard' },
          { name: 'Web SDK', path: sdk, agent, pipeline: 'standard' }],
        channels: ['demo-chat'], default_channels: ['demo-chat'] },
      costs: { [id]: { id, cost_usd: '1.84', tracked_runs: 3, priced_runs: 3,
        stages: stages.map((name, i) => ({ name, cost_usd: prices[i], tracked_runs: 1, priced_runs: 1 })),
        runs: history.map((h, i) => ({ history_index: i, stage: h.stage, cost_usd: prices[i], tracked_runs: 1, priced_runs: 1 })) } },
      terminalSnapshots: { [live]: transcript.join('\r\n') + '\r\n' },
    };
    const capture = async (page, theme, scene) => {
      await page.mouse.move(0, page.viewportSize().height - 1);
      await page.waitForFunction(() => [...document.querySelectorAll('[role="tooltip"]')]
        .every(tip => tip.getAttribute('aria-hidden') === 'true' && getComputedStyle(tip).opacity === '0'));
      await noPageOverflow(page);
      await mobileCapture(page, width, theme, scene);
    };
    for (const theme of themes) await withPage(t, width, theme, async page => {
      const board = page.locator('#board-cols');
      await expect(board.locator('.kt-card')).toHaveCount(records.length);
      for (const [column, label] of [['open', 'Open'], ['in_progress', 'In progress'], ['human_review', 'Human review'], ['done', 'Done']]) {
        const header = board.locator(`.col-head[data-status="${column}"]`);
        await expect(header.locator('.col-head-label')).toHaveText(label);
        await inViewport(header);
      }
      for (const { id: ticketID, status, path } of records) {
        const column = status === 'todo' ? 'in_progress' : status;
        const card = board.locator(`#col-${column} [data-ticket-id="${ticketID}"]`);
        await expect(card.locator('.card-row1')).toContainText(path.split('/').at(-1));
        await inViewport(card);
        await expect(card).toBeInViewport({ ratio: 0.99 });
      }
      await expect(board.locator(`[data-ticket-id="${live}"]`)).toHaveClass(/card-state-running/);
      await inViewport(board.getByRole('group', { name: 'Hidden statuses', exact: true })
        .getByRole('button', { name: 'Expand Cancelled column', exact: true }));
      await capture(page, theme, 'readme-board');
    }, { ...options, height: 520 });

    await withPage(t, width, 'dark', async page => {
      await openTicket(page, id);
      const detail = page.locator('[data-ticket-detail]');
      await detail.getByRole('button', { name: 'Overview', exact: true }).click();
      const final = detail.locator('.final-card');
      await expect(final).toContainText(outcome);
      await inViewport(final);
      await expect(detail.locator('.runs-rail .run-row-name')).toHaveText(['plan', 'code', 'review']);
      await inViewport(detail.locator('[data-overview-run] .overview-run-head'));
      await inViewport(detail.locator('.runs-rail').getByText('$1.84', { exact: true }));
      await capture(page, 'dark', 'readme-summary');
    }, { ...options, height: 820 });

    await withPage(t, width, 'dark', async (page, fixture) => {
      await openTicket(page, live);
      const detail = page.locator('[data-ticket-detail]');
      await detail.getByRole('button', { name: 'Session', exact: true }).click();
      const readOnly = detail.getByRole('button', { name: 'Watching · take over', exact: true });
      const waitForTranscript = async () => {
        await page.waitForFunction(lines => {
          const term = window.termState.term;
          if (!term || !Alpine.$data(document.body).terminalConnected || window.termState.ws?.readyState !== WebSocket.OPEN) return false;
          const buffer = term.buffer.active;
          for (let i = 0; i < buffer.length; i++) {
            if ((buffer.getLine(i)?.translateToString(true) ?? '') !== (lines[i] ?? '')) return false;
          }
          return buffer.length >= lines.length;
        }, transcript);
        await terminalGridFits(page);
        await inViewport(readOnly);
      };
      await waitForTranscript();
      const { resizeBefore, resetBefore } = await page.evaluate(() => ({
        resizeBefore: window.termState.term.rows, resetBefore: window.termState.historyResetSeq,
      }));
      await page.setViewportSize({ width, height: 660 });
      await expect.poll(() => fixture.messages.findLast(m => m.type === 'resize' && m.rows !== resizeBefore)?.rows).toBeGreaterThan(0);
      await page.waitForFunction(before => window.termState.historyResetSeq > before, resetBefore);
      await waitForTranscript();
      await capture(page, 'dark', 'readme-session');
      assert.deepEqual(fixture.sockets.map(url => [url.pathname, url.searchParams.get('rw')]), [[`/ws/terminal/${live}`, null]]);
      assert.deepEqual(fixture.messages.filter(message => message.type === 'input'), []);
    }, { ...options, height: 600 });
  });

  test('kon91cx lifecycle fixture contract table', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      for (const [action, body, status, enqueue] of [
        ['move', { status: 'open' }, 'open', false],
        ['move', { status: 'needs_review' }, 'needs_review', false],
        ['retry', {}, 'todo', true],
      ]) {
        const record = fixture.records.get('primary/kon-draft');
        Object.assign(record, { status: 'paused', stage: 'code', attempt: 3 });
        const queued = fixture.enqueued.length;
        const response = await page.evaluate(async ({ action, body }) => {
          const res = await fetch('/api/tickets/kon-draft/' + action, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
          return { status: res.status, ticket: await res.json() };
        }, { action, body });
        assert.equal(response.status, 200); assert.equal(response.ticket.status, status);
        assert.equal(response.ticket.stage, 'code'); assert.equal(response.ticket.attempt, enqueue ? 0 : 3);
        assert.equal(fixture.enqueued.length - queued, enqueue ? 1 : 0);
      }
      for (const status of ['in_progress', 'archived', 'observed_only']) {
        fixture.expectedHTTPFailures.push(base + '/api/tickets/kon-draft/move');
        const result = await page.evaluate(async status => (await fetch('/api/tickets/kon-draft/move', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ status }) })).status, status);
        assert.equal(result, 400);
      }
    }, { config: { custom_statuses: ['needs_review'] } });
  });

  for (const width of [390, 1280]) test(`kon91cx dependencies missing cycle and guarded source navigation / ${width}px`, async t => {
    const refs = [
      { id: 'kon-blocker', title: 'Readable blocker title', status: 'open', source: 'primary' },
      { id: 'kon-missing', source: 'primary' }, // TicketRef omits title/status when unresolved.
    ];
    const archived = { id: 'kon-archived', title: 'Archived fixture', status: 'archived', source: 'primary' };
    const secondary = { id: 'kon-draft', title: 'Secondary namesake', status: 'open', source };
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-cycle'); await detailPanel(page, 'Ticket');
      await visible(page.getByText('Dependency cycle', { exact: true }).filter({ visible: true }));
      const phone = width < 768;
      const relations = page.getByRole('region', { name: phone ? 'Dependencies' : 'Depends on', exact: true });
      const references = phone ? page.getByRole('dialog', { name: 'Related', exact: true }) : relations;
      const openRelated = () => phone ? mobileDetail(page).getByRole('button', { name: /^Related\b/ }).click() : Promise.resolve();
      await expect(relations).toContainText('kon-cycle → kon-blocker → kon-cycle');
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Ticket');
      await expect(relations.getByRole('heading', { name: phone ? 'Waits for 2 tickets' : 'Depends on', exact: true })).toBeVisible();
      await expect(relations.getByText('0 of 2 done', { exact: true })).toBeVisible();
      const dependency = relations.getByRole('button', { name: /^Readable blocker title\b/ });
      await expect(dependency).toBeEnabled();
      await expect(dependency).toContainText('kon-blocker');
      await expect(dependency).toContainText(/open/i);
      await expect(relations.getByRole('button', { name: phone ? 'Run kon-blocker' : 'Run kon-blocker…', exact: true })).toBeEnabled();
      await openRelated();
      const missing = references.getByRole('button', { name: phone ? /kon-missing.*not found/ : 'kon-missing · unresolved' });
      await expect(missing).toBeVisible();
      await expect(missing).toBeDisabled();
      // References use guarded routing: archived goes to Archive, never primary Board.
      const archivedControl = references.getByRole('button', { name: phone ? /Archived fixture kon-archived/ : archived.id });
      await t.test('archived primary uses guarded Archive route', async () => {
        await archivedControl.click();
        await expect.poll(() => new URL(page.url()).hash).toBe('#/archive/t/kon-archived');
        await page.goBack(); await ready(page);
        await expect.poll(() => new URL(page.url()).hash).toBe('#/t/kon-draft');
        await visible(relations);
      });
      await t.test('secondary reference never substitutes primary namesake', async () => {
        await openTicket(page, 'kon-draft'); await detailPanel(page, 'Ticket');
        const primaryReads = fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft').length;
        await openRelated();
        await references.getByRole('button', { name: phone ? /Secondary namesake kon-draft/ : secondary.id }).click();
        await expect.poll(() => new URL(page.url()).hash).toBe('#/s/secondary/t/kon-draft');
        await ready(page);
        assert.equal(fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft').length, primaryReads);
        assert.ok(fixture.requests.includes('GET /api/sources/secondary/tickets/kon-draft'));
        assert.ok(!fixture.requests.some(r => /GET \/api\/tickets\/kon-draft\/(activity|logs)/.test(r)));
      });
      await noPageOverflow(page);
    }, { ticket: { deps: refs, links: [archived, secondary] },
      records: [ticket('kon-blocker', 'Readable blocker title'), ticket('kon-cycle', 'Cycle fixture', { deps: [refs[0]] })],
      chains: { 'kon-draft': { id: 'kon-draft', verdict: 'blocked', total: 3, done: 0, position: 2, path_length: 2, goal: 'kon-draft', cycle: [],
        nodes: [{ ...refs[0], direction: 'upstream', depth: 0, holds_chain: true, waits_on: { open: 0, total: 0 } },
          { ...refs[1], missing: true, direction: 'upstream', depth: 0, waits_on: { open: 0, total: 0 } },
          { id: 'kon-draft', title: 'Primary draft', status: 'open', direction: 'self', depth: 1, waits_on: { open: 2, total: 2 } }] },
        'kon-cycle': { id: 'kon-cycle', verdict: 'cycle', total: 2, done: 0, position: 0, path_length: 0, goal: '', nodes: [], cycle: ['kon-cycle', 'kon-blocker', 'kon-cycle'] } } });
  });

  for (const fail of [false, true]) test(`kon91cx execution drains latest description and blocks failed save / fail=${fail}`, async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      const first = deferred(), latest = deferred();
      try {
        await openTicket(page, 'kon-draft'); await detailPanel(page, 'Ticket');
        fixture.behavior.descriptionWait = first.promise;
        await page.getByRole('button', { name: 'Edit description', exact: true }).click();
        const editor = page.locator('#mobile-description-editor');
        await editor.fill('First outstanding draft.');
        await expect.poll(() => fixture.descriptionWrites.length).toBe(1);
        fixture.behavior.descriptionWait = latest.promise;
        fixture.behavior.descriptionFailure = fail ? 'Latest draft save refused' : null;
        await editor.fill('Latest targeted draft.');
        await page.locator('.mobile-editor-bar').getByRole('button', { name: 'Done', exact: true }).click();
        await page.getByRole('button', { name: 'Run again from code', exact: true }).filter({ visible: true }).click();
        assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/retry'));
        first.resolve();
        await expect.poll(() => fixture.descriptionWrites.length).toBe(2);
        assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/retry'));
        latest.resolve();
        if (fail) {
          await visible(page.getByText('Latest draft save refused', { exact: false }).filter({ visible: true }).first());
          await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy(Alpine.$data(document.body).selectedTicket))).toBe(false);
          assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/retry'));
          await page.getByRole('button', { name: 'Edit description', exact: true }).click();
          await expect(editor).toHaveValue('Latest targeted draft.');
        } else {
          await expect.poll(() => fixture.requests.filter(r => r === 'POST /api/tickets/kon-draft/retry').length).toBe(1);
          assert.equal(fixture.records.get('primary/kon-draft').description, 'Latest targeted draft.');
          assert.deepEqual(fixture.enqueued, [{ id: 'kon-draft', action: 'retry' }]);
        }
      } finally { first.resolve(); latest.resolve(); fixture.behavior.descriptionWait = null; }
    }, { ticket: { status: 'paused', stage: 'code', attempt: 3 } });
  });

  test('kon91cx stale Notes cannot roll back newer notes permissions or another draft', async t => {
    await withPage(t, 390, 'light', async (page, fixture) => {
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
      const gate = deferred(); fixture.behavior.noteWait = gate.promise;
      await model(page, 'noteDraft').fill('Submitted older note');
      await page.getByRole('button', { name: 'Add note', exact: true }).click();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/note')).length).toBe(1);
      const record = fixture.records.get('primary/kon-draft');
      record.notes.push({ id: 'newr', author: 'External author', author_kind: 'human', at: stamp, text: 'Newer external note' });
      record.description = 'Newer protected description.\n'; record.body = record.description + record.description_tail;
      record.can_edit = false; record.revision = 'newer-revision';
      await page.evaluate(record => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events').forEach(s => s.emit('ticket_updated', record)), record);
      await visible(page.getByText('Newer external note', { exact: true }).filter({ visible: true }));
      gate.resolve(); fixture.behavior.noteWait = null;
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).noteSubmitting)).toBe(false);
      await visible(page.getByText('Newer external note', { exact: true }).filter({ visible: true }));
      await expect(model(page, 'noteDraft')).toBeDisabled();
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket.description), 'Newer protected description.\n');
      // A second outstanding submission cannot clear the next ticket's draft.
      await openTicket(page, 'kon-fresh'); await detailPanel(page, 'Notes');
      const second = deferred(); fixture.behavior.noteWait = second.promise;
      await model(page, 'noteDraft').fill('Owned by fresh ticket');
      await page.getByRole('button', { name: 'Add note', exact: true }).click();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/note')).length).toBe(2);
      await openTicket(page, 'kon-other'); await detailPanel(page, 'Notes');
      await model(page, 'noteDraft').fill('Other ticket unsent draft');
      second.resolve(); fixture.behavior.noteWait = null;
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).noteSubmitting)).toBe(false);
      await expect(model(page, 'noteDraft')).toHaveValue('Other ticket unsent draft');
    }, { records: [ticket('kon-fresh', 'Fresh note owner'), ticket('kon-other', 'Other note owner')], config: { author: 'Browser author' } });
  });

  test('kon91cx Changes stale read cannot replace another ticket and empty stays distinct', async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      const held = fixture.holdRead('/api/tickets/kon-draft/changes');
      await detailPanel(page, 'Changes'); await held.started;
      await openTicket(page, 'kon-empty'); await detailPanel(page, 'Changes');
      await visible(page.locator('.detail-changes:visible').getByText(/no (commits|changes|committed)|nothing.*(commit|change)|no branch/i).first());
      held.release({ value: coreChanges }); await held.done;
      await expect(page.getByText('Independent Changes fixture commit', { exact: true }).filter({ visible: true })).toHaveCount(0);
      assert.equal(new URL(page.url()).hash, '#/t/kon-empty');
    }, { records: [ticket('kon-empty', 'Empty Changes fixture')] });
  });

  for (const [width, theme] of [[320, 'dark'], [1440, 'light']]) test(`worktree handoff with empty or missing evidence / ${width}px`, async t => {
    const branch = 'fixture/no-commits';
    await withPage(t, width, theme, async (page, fixture) => {
      for (const [id, expected] of [
        ['kon-empty-review', `No commits on ${branch} compared to main.`],
        ['kon-no-branch', 'No branch stored for this ticket.'],
        ['kon-no-path', 'No repository path stored for this ticket.'],
      ]) {
        await openTicket(page, id);
        await detailPanel(page, 'Changes');
        const panel = page.getByRole('region', { name: 'Changes', exact: true });
        await expect(panel.getByRole('heading', { name: 'Review the worktree' })).toBeVisible();
        await expect(panel.getByText(expected, { exact: true })).toBeVisible();
        await expect(panel.getByText('git diff HEAD', { exact: true })).toHaveCount(id === 'kon-empty-review' ? 1 : 0);
        await noPageOverflow(page);
      }
      assert.ok(fixture.requests.includes('GET /api/tickets/kon-empty-review/changes'));
      assert.ok(!fixture.requests.includes('GET /api/tickets/kon-no-branch/changes'));
      assert.deepEqual(fixture.mutations, []);
    }, { records: [
      ticket('kon-empty-review', 'Review without commits', { status: 'human_review', branch }),
      ticket('kon-no-branch', 'Review without a branch', { status: 'human_review' }),
      ticket('kon-no-path', 'Review without a repository', { status: 'human_review', branch, path: '' }),
    ], changes: { 'kon-empty-review': { base: 'main', branch, commits: [], files: [] } } });
  });

  for (const [width, theme] of [[320, 'light'], [390, 'dark'], [1440, 'dark']]) test(`Live questions clear on a ticket event and on list refresh / ${width}px`, async t => {
    const wait = { execution_active: true, waiting_for_input: true, waiting_question: 'Which fixture should I use?' };
    await withPage(t, width, theme, async (page, fixture) => {
      const phone = width < 768;
      const toggle = phone ? phoneTile(page, 'input') : boardFilterToggle(page);
      const query = phone ? phoneSearch(page) : page.getByRole('textbox', { name: 'Search tickets' });
      const needsInput = page.getByRole('checkbox', { name: /^Needs input\b/ });
      if (phone) {
        await expect(toggle).toHaveAccessibleName('2 Needs input');
        await toggle.tap();
        await expect(phoneFilterSummary(page)).toContainText('Default · Needs input');
        await expect(phoneRowTitles(page)).toHaveCount(2);
        await query.fill('Question worker');
        await expect(phoneRowTitles(page)).toHaveText(['Question worker']);
      } else {
        await toggle.click();
        await boardFilterAdd(page).click();
        await expect(needsInput.locator('.board-filter-count')).toHaveText('2');
        await query.click();
        await query.fill('Question worker');
        await boardFilterAdd(page).click();
        await expect(needsInput.locator('.board-filter-count')).toHaveText('1');
        await needsInput.press('Space');
        await expect(needsInput).toHaveAttribute('aria-checked', 'true');
        await page.keyboard.press('Escape');
      }
      const card = phone ? phoneRow(page, 'kon-question') : page.locator('[data-ticket-id="kon-question"]');
      await card.click();
      await page.waitForURL(url => url.hash === '#/t/kon-question');
      if (phone) await detailPanel(page, 'Output');
      const detail = phone ? mobileDetail(page) : page.locator('#session-full-header');
      const question = detail.getByText(wait.waiting_question, { exact: true }).filter({ visible: true });
      await expect(question).toBeVisible();
      const record = fixture.records.get('primary/kon-question');
      delete record.waiting_for_input;
      delete record.waiting_question;
      await parityTicketEvent(page, fixture, 'kon-question');
      await expect(question).toHaveCount(0);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket?.id), 'kon-question');
      Object.assign(record, wait);
      await parityTicketEvent(page, fixture, 'kon-question');
      await expect(question).toBeVisible();
      if (phone) {
        await backToBoard(page);
        await expect(card).toBeVisible();
      }
      delete record.waiting_for_input;
      delete record.waiting_question;
      if (phone) {
        await refreshPhoneTickets(page);
      } else {
        // Refresh follows the current route: it reloads the exact open ticket,
        // and the filtered board window updates on return.
        await page.evaluate(() => Alpine.$data(document.body).refreshTickets());
        await expect(question).toHaveCount(0);
        await backToBoard(page);
        await expect(page.locator('.desktop-header-actions')).toContainText('0 matched');
      }
      await expect(page.getByText('No agents need input among tickets matching your filters.', { exact: true })).toBeVisible();
      if (phone) {
        await expect(card).toBeHidden();
        await expect(query).toHaveValue('Question worker');
        await expect(phoneFilterSummary(page)).toContainText('Default · Needs input');
        await phoneList(page).getByRole('button', { name: 'Clear filters', exact: true }).click();
        await expect(query).toHaveValue('');
        await expect(toggle).toHaveAccessibleName('1 Needs input');
      } else {
        const exit = page.getByRole('button', { name: 'Turn off Needs input filter', exact: true });
        await exit.focus();
        await page.keyboard.press('Enter');
        await expect(exit).toBeHidden();
        await expect(toggle).toBeFocused();
        await expect(toggle).toHaveText('Filter', { useInnerText: true });
        await expect(query).toHaveValue('Question worker');
        await query.fill('');
        await boardFilterAdd(page).click();
        await expect(needsInput.locator('.board-filter-count')).toHaveText('1');
      }
      await noPageOverflow(page);
      assert.deepEqual(fixture.mutations, []);
    }, { onlyRecords: true, hasTouch: width < 768, beforeNavigation: expandedSessionHeader,
      config: { custom_statuses: ['waiting_external'] }, records: [
      ticket('kon-question', 'Question worker', { status: 'waiting_external', ...wait }),
      ticket('kon-question', 'Secondary question namesake', { source, status: 'waiting_external', ...wait }),
      ticket('kon-supervisor', 'Question supervisor', { kind: 'epic', epic_mode: 'agent', epic_execution: 'agent', status: 'in_progress', ...wait, waiting_question: '' }),
      ticket('kon-passive', 'Passive epic', { kind: 'epic', epic_mode: 'passive', status: 'in_progress', ...wait }),
    ] });
  });

  test('desktop board filters stay applied on return from the phone layout', async t => {
    await withPage(t, 900, 'dark', async page => {
      const toggle = boardFilterToggle(page);
      await toggle.click();
      await boardFilterAdd(page).click();
      await page.getByRole('checkbox', { name: /^Needs input\b/ }).click();
      await expect(page.locator('#board-cols .card-title')).toHaveText(['Resize question worker']);
      await page.setViewportSize({ width: 390, height: 900 });
      await expect(phoneFilterSummary(page)).toBeHidden();
      await expect(phoneTile(page, 'input')).toHaveAccessibleName('1 Needs input');
      await expect(phoneRowTitles(page)).toHaveCount(2);
      await page.setViewportSize({ width: 900, height: 900 });
      await expect(toggle).toHaveText('Filter 1', { useInnerText: true });
      await expect(page.locator('#board-cols .card-title')).toHaveText(['Resize question worker']);
    }, { onlyRecords: true, records: [
      ticket('kon-draft', 'Resize draft'),
      ticket('kon-question', 'Resize question worker', { status: 'in_progress', waiting_for_input: true }),
    ] });
  });

  test('Live questions wrap in ticket and supervisor headers at the desktop breakpoint', async t => {
    const wait = { status: 'in_progress', waiting_for_input: true, waiting_question: 'X'.repeat(128) };
    await withPage(t, 768, 'dark', async page => {
      for (const id of terminalSubjects) {
        if (id === supervisorID) await routeTo(page, '#/e/' + id);
        else await openTicket(page, id);
        const header = page.locator(id === supervisorID ? '.epic-view .epic-identity' : '#session-full-header');
        const question = header.getByText(wait.waiting_question, { exact: true });
        await inViewport(question);
        const geometry = await question.evaluate(el => {
          const text = document.createRange();
          text.selectNodeContents(el);
          return { textRects: text.getClientRects().length, width: el.clientWidth, scrollWidth: el.scrollWidth };
        });
        assert.ok(geometry.textRects > 1 && geometry.scrollWidth <= geometry.width + 1, JSON.stringify(geometry));
      }
    }, { beforeNavigation: expandedSessionHeader, records: [
      ticket('kon-live', 'Question worker', wait),
      ticket(supervisorID, 'Question supervisor', { ...wait, kind: 'epic', epic_mode: 'agent', epic_execution: 'agent' }),
    ] });
  });

  test('Live questions stay visible and update while composing terminal replies on a phone', async t => {
    const wait = { status: 'in_progress', stage: 'code', started_at: stamp, waiting_for_input: true, waiting_question: 'Which fixture should I use?' };
    await withPage(t, 390, 'dark', async (page, fixture) => {
      for (const id of terminalSubjects) {
        await openTerminalSubject(page, id);
        const composer = mobileComposer(page);
        const surface = mobileTerminalSurface(page);
        const question = surface.locator('.mobile-live-question');
        await visualViewport(page, 350);
        await expect(question).toHaveText(wait.waiting_question);
        await expect(question).toBeVisible();
        await composer.click();
        await composer.fill('Reply in progress');
        await expect(surface).toHaveClass(/mobile-terminal-typing/);
        await expect(question).toBeVisible();

        const updated = 'Should I use this fixture?\n' + 'fixture-token-'.repeat(50);
        fixture.records.get('primary/' + id).waiting_question = updated;
        await parityTicketEvent(page, fixture, id);
        await expect(question).toHaveText(updated);
        await expect(question).toBeVisible();
        assert.ok(await question.evaluate(el => el.scrollHeight > el.clientHeight), 'long questions stay scrollable in typing mode');
        await mobileTerminalLayout(page, true, 350);
        await expect(composer).toBeFocused();
        await expect(composer).toHaveValue('Reply in progress');
        await terminalGridFits(page);
        await backToBoard(page);
        await visualViewport(page, 900);
      }
    }, { hasTouch: true, records: [
      ticket('kon-live', 'Question worker', wait),
      ticket(supervisorID, 'Question supervisor', { ...wait, kind: 'epic', epic_mode: 'agent', epic_execution: 'agent' }),
    ] });
  });

  for (const width of [390, 1280]) test(`kon91cx idle Queued Run releases controls for prototype-named IDs / ${width}px`, async t => {
    const ids = ['kon-draft', 'constructor', 'toString', '__proto__'];
    await withPage(t, width, 'dark', async (page, fixture) => {
      const phone = width < 768;
      for (const id of ids) {
        fixture.behavior.pickupBlocked = new Set([id]);
        if (phone) await openTicket(page, id);
        for (let attempt = 0; attempt < 2; attempt++) {
          const run = phone ? mobileDetail(page).getByRole('button', { name: 'Run', exact: true })
            : await desktopCardAction(page, id, 'Run');
          await expect(run).toBeEnabled();
          const requests = fixture.pickupRequests.length;
          await run.click();
          await expect.poll(() => fixture.pickupRequests.length).toBe(requests + 1);
          await expect(page.getByText(`${id}: Run requested`, { exact: true })).toBeVisible();
          await expect.poll(() => page.evaluate(id => Alpine.$data(document.body).lifecycleBusy(id), id)).toBe(false);
          if (phone) await expect(run).toBeEnabled();
          assert.deepEqual(fixture.pickupRequests.at(-1), { id, action: 'run' });
          assert.deepEqual(fixture.enqueued, []);
          assert.equal(fixture.records.get(`primary/${id}`).status, 'todo');
        }
      }
      assert.ok(fixture.mutations.every(m => m.method === 'POST' && m.path.endsWith('/run')));
    }, { ticket: { status: 'todo' }, records: ids.slice(1).map(id => ticket(id, 'Prototype-named ticket ' + id, { status: 'todo' })) });
  });

  for (const width of [390, 1280]) {
    test(`kon91cx save-only metadata and secondary namesake / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await openTicket(page, 'kon-draft'); await detailPanel(page, 'Ticket');
        const settingsRow = mobileDetail(page).getByRole('button', { name: /^Run settings\b/ });
        if (width < 768) await settingsRow.click(); else await openRunSettings(page);
        const metadata = page.locator('[data-detail-metadata]:visible');
        const edit = metadata.getByRole('button', { name: 'Edit details', exact: true });
        if (await edit.isVisible()) await edit.click();
        await expect(metadata.getByRole('combobox', { name: 'Workflow', exact: true })).toHaveValue('standard');
        await metadata.getByRole('combobox', { name: 'Workflow', exact: true }).selectOption('alternate');
        await expect.poll(() => fixture.records.get('primary/kon-draft').pipeline).toBe('alternate');
        await metadata.getByRole('combobox', { name: 'Agent', exact: true }).selectOption('alternate-agent');
        await expect.poll(() => fixture.records.get('primary/kon-draft').agent).toBe('alternate-agent');
        if (!await metadata.locator('details').evaluate(el => el.open)) await metadata.getByText('Details', { exact: true }).click();
        await metadata.getByRole('textbox', { name: 'Branch', exact: true }).fill('fixture/save-only');
        await metadata.getByRole('textbox', { name: 'Branch', exact: true }).press('Tab');
        await expect.poll(() => fixture.records.get('primary/kon-draft').branch).toBe('fixture/save-only');
        const primary = fixture.records.get('primary/kon-draft');
        assert.equal(primary.stage, 'code'); assert.equal(primary.attempt, 3);
        assert.equal(primary.description_tail, tail); assert.equal(primary.body, primary.description + tail);
        assert.deepEqual(fixture.enqueued, []);
        assert.ok(fixture.mutations.every(m => m.method === 'PUT' && m.path === '/api/tickets/kon-draft'));
        assert.deepEqual(fixture.mutations.map(m => Object.keys(m.body).sort()), [['pipeline'], ['agent'], ['branch']]);
        if (width < 768) await page.keyboard.press('Escape');
        await openTicket(page, 'kon-draft', source); await detailPanel(page, 'Ticket');
        if (width < 768) await settingsRow.click(); else await openRunSettings(page);
        const secondaryEdit = metadata.getByRole('button', { name: 'Edit details', exact: true });
        if (await secondaryEdit.isVisible()) await secondaryEdit.click();
        if (!await metadata.locator('details').evaluate(el => el.open)) await metadata.getByText('Details', { exact: true }).click();
        await metadata.getByRole('textbox', { name: 'Branch', exact: true }).fill('fixture/secondary-only');
        await metadata.getByRole('textbox', { name: 'Branch', exact: true }).press('Tab');
        await expect.poll(() => fixture.records.get('secondary/kon-draft').branch).toBe('fixture/secondary-only');
        assert.equal(primary.branch, 'fixture/save-only');
        assert.equal(fixture.mutations.at(-1).path, '/api/sources/secondary/tickets/kon-draft');
        assert.ok(!fixture.requests.some(r => /GET \/api\/tickets\/kon-draft\/(activity|logs)/.test(r)));
        await noPageOverflow(page);
      }, { ticket: { status: 'paused', stage: 'code', attempt: 3 }, nativeAgentPicker: true,
        config: { agents: ['fixture-agent', 'alternate-agent'], agent_infos: [{ name: 'fixture-agent', binary: 'pi' }, { name: 'alternate-agent', binary: 'claude' }], pipelines: ['standard', 'alternate'], pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'] }, { name: 'alternate', stages: ['plan', 'code'] }] } });
    });

    test(`kon91cx paused to Open transport preserves attempt without enqueue / ${width}px`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        await openTicket(page, 'kon-draft');
        if (width < 768) {
          await mobileDetail(page).getByRole('button', { name: 'Ticket menu', exact: true }).click();
          await page.getByRole('dialog', { name: 'Ticket actions' }).getByRole('button', { name: 'Set status', exact: true }).click();
          await page.getByRole('dialog', { name: 'Set status', exact: true }).getByRole('button', { name: 'Open', exact: true }).click();
        } else {
          await page.getByRole('button', { name: 'Paused. Set status', exact: true }).click();
          await page.getByRole('menu', { name: 'Move to' }).getByRole('menuitemradio', { name: 'Open', exact: true }).click();
        }
        await expect.poll(() => fixture.records.get('primary/kon-draft').status).toBe('open');
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-draft'))).toBe(false);
        assert.deepEqual(fixture.mutations.map(({ method, path, body }) => ({ method, path, body })),
          [{ method: 'POST', path: '/api/tickets/kon-draft/move', body: { status: 'open' } }]);
        const parked = fixture.records.get('primary/kon-draft');
        assert.equal(parked.stage, 'code'); assert.equal(parked.attempt, 3);
        assert.equal(parked.last_error, ''); assert.ok(!parked.annotation_return_status);
        assert.deepEqual(fixture.enqueued, []);
        assert.ok(!fixture.requests.some(r => /^POST .*\/(run|retry|init)$/.test(r)));
      }, { ticket: { status: 'paused', stage: 'code', attempt: 3, last_error: 'Previous failure', annotation_return_status: 'human_review' } });
    });

    test(`kon91cx Notes before runs and visible conversation controls / ${width}px`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
        const original = fixture.records.get('primary/kon-draft').description;
        await model(page, 'noteDraft').fill('A note before the first run.');
        await page.getByRole('button', { name: 'Add note', exact: true }).filter({ visible: true }).click();
        const notes = page.locator('.detail-notes:visible');
        const parent = notes.locator('article').filter({ hasText: 'A note before the first run.' });
        await visible(parent.getByText('A note before the first run.', { exact: true }));
        assert.equal(fixture.records.get('primary/kon-draft').history.length, 0);
        assert.equal(fixture.records.get('primary/kon-draft').description, original);
        assert.match(fixture.records.get('primary/kon-draft').body, /Do not edit this tail/);
        // Move away from the note: controls must be discoverable without hover.
        await page.mouse.move(0, 0);
        for (const label of ['Reply', 'Edit', 'Delete']) {
          const control = parent.locator('.detail-note-prose ~ .detail-note-actions').getByRole('button', { name: label, exact: true });
          await expect(control).toBeVisible();
          assert.equal(await control.evaluate(el => {
            for (let p = el; p; p = p.parentElement) if (Number(getComputedStyle(p).opacity) === 0) return false;
            return true;
          }), true, `${label} cannot be hover-only`);
        }
        await page.getByRole('button', { name: /^reply$/i }).filter({ visible: true }).first().click();
        await model(page, 'noteReplyDraft').fill('A threaded reply.');
        await model(page, 'noteReplyDraft').press('Control+Enter');
        const reply = parent.locator('.detail-note-reply');
        await visible(reply.getByText('A threaded reply.', { exact: true }));
        await expect(reply.getByRole('button', { name: 'Reply', exact: true })).toHaveCount(0);
        await reply.getByRole('button', { name: 'React to this note', exact: true }).click();
        await expect(reply.getByRole('button', { name: /^👍:/ })).toHaveAttribute('aria-pressed', 'true');
        assert.equal(fixture.records.get('primary/kon-draft').notes[1].reactions.length, 1);
        assert.equal(fixture.records.get('primary/kon-draft').notes[0].reactions.length, 0);
        await page.getByRole('button', { name: /^edit$/i }).filter({ visible: true }).first().click();
        await model(page, 'noteEditDraft').fill('Edited before any run.');
        await model(page, 'noteEditDraft').press('Control+Enter');
        await visible(page.locator('.detail-notes:visible').getByText('Edited before any run.', { exact: true }));
        await page.getByRole('button', { name: 'React to this note', exact: true }).filter({ visible: true }).first().click();
        await expect.poll(() => fixture.records.get('primary/kon-draft').notes[0].reactions.length).toBe(1);
        await page.getByRole('button', { name: /^delete$/i }).filter({ visible: true }).first().click();
        const dialog = page.getByRole('dialog', { name: 'Delete note', exact: true });
        await expect(dialog).toBeVisible();
        await dialog.getByRole('button', { name: /^delete note$/i }).click();
        await expect.poll(() => fixture.records.get('primary/kon-draft').notes.length).toBe(0);
        assert.deepEqual(fixture.enqueued, []);
      }, { config: { author: 'Browser author' }, hasTouch: width < 768 });
    });

    test(`kon91cx legacy annotation imported artifact addressing / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await openTicket(page, 'kon-evidence'); await detailPanel(page, 'Output');
        assert.deepEqual(await runKeys(page), ['code#3', 'code#2', 'code#1', 'plan#0', 'code#0']);
        for (const run of [0, 1, 3]) {
          const before = fixture.artifactReads.length;
          await pickRun(page, `code#${run}`);
          await visible(page.getByText(`Artifact occurrence ${run}`, { exact: true }).filter({ visible: true }));
          assert.deepEqual(fixture.artifactReads.slice(before), [{ id: 'kon-evidence', stage: 'code', run }], 'Explicit selection fetches exactly one distinct artifact');
        }
        const beforeImported = fixture.artifactReads.length;
        await pickRun(page, 'code#2');
        await visible(page.getByText('Imported evidence without local artifacts.', { exact: true }).filter({ visible: true }).first());
        assert.equal(fixture.artifactReads.length, beforeImported);
        assert.equal(new URL(page.url()).hash, '#/t/kon-evidence', 'No panel/run URL extension');
        await noPageOverflow(page);
      }, { records: [ticket('kon-evidence', 'Historical evidence', { status: 'done', stage: 'code', history: coreHistory() })],
        artifacts: Object.fromEntries([0, 1, 3].map(run => [`kon-evidence/code/${run}`, [{ kind: 'text', text: `Artifact occurrence ${run}` }]])) });
    });

    test(`kon91cx Changes without summary loading failure retry and refresh / ${width}px`, async t => {
      await withPage(t, width, 'light', async (page, fixture) => {
        await openTicket(page, 'kon-draft');
        const gate = deferred(); fixture.behavior.changesWait = gate.promise;
        fixture.behavior.changesFailure = 'Changes fixture unavailable';
        await detailPanel(page, 'Changes');
        await visible(page.getByText(/Loading changes/i).filter({ visible: true }));
        const handoff = page.getByRole('heading', { name: 'Review the worktree', exact: true }).filter({ visible: true });
        await expect(handoff).toBeVisible();
        gate.resolve(); fixture.behavior.changesWait = null;
        await visible(page.getByText('Changes fixture unavailable', { exact: true }).filter({ visible: true }));
        await expect(handoff).toBeVisible();
        const retry = page.getByRole('button', { name: 'Retry changes', exact: true }).filter({ visible: true });
        await expect(retry).toBeVisible();
        fixture.behavior.changesFailure = null;
        await retry.click();
        await visible(page.getByText('Independent Changes fixture commit', { exact: true }).filter({ visible: true }).first());
        await visible(page.getByText('internal/core-fixture.go', { exact: true }).filter({ visible: true }).first());
        assert.ok(!fixture.records.get('primary/kon-draft').summary);
        const reads = fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft/changes').length;
        await detailPanel(page, 'Notes'); await detailPanel(page, 'Changes');
        await expect.poll(() => fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft/changes').length).toBe(reads + 1);
        assert.deepEqual(fixture.mutations, []);
      }, { ticket: { status: 'human_review', branch: coreChanges.branch }, changes: { 'kon-draft': coreChanges } });
    });
  }

  for (const width of [390, 1280]) test(`kon91cx local panel run and scroll restore without URL extension / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-evidence'); await detailPanel(page, 'Output');
      await pickRun(page, 'code#1');
      const scroller = page.locator('#activity-scroll:visible');
      await visible(scroller.getByText('Restorable activity row 79', { exact: true }));
      const follow = page.getByRole('button', { name: /follow/i }).filter({ visible: true }).first();
      if (await follow.getAttribute('aria-pressed') === 'true') await follow.click();
      await scroller.evaluate(el => { el.scrollTop = 200; });
      const top = await scroller.evaluate(el => el.scrollTop);
      assert.ok(top > 0);
      await detailPanel(page, 'Notes');
      await detailPanel(page, 'Output');
      await expect.poll(() => scroller.evaluate(el => el.scrollTop)).toBe(top);
      await detailPanel(page, 'Notes');
      await routeTo(page, '#/archive/t/kon-archived');
      await page.goBack(); await ready(page);
      await visible(page.getByRole('textbox', { name: 'Add a note', exact: true }).filter({ visible: true }));
      await detailPanel(page, 'Output');
      await visible(scroller.getByText('Restorable activity row 79', { exact: true }));
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).outputRunKey()), 'code#1');
      await expectRun(page, 'code#1');
      await expect.poll(() => scroller.evaluate(el => el.scrollTop)).toBe(top);
      assert.equal(new URL(page.url()).hash, '#/t/kon-evidence');
      await detailPanel(page, 'Notes');
      await openTicket(page, 'kon-draft'); await page.goBack(); await ready(page);
      await visible(page.getByRole('textbox', { name: 'Add a note', exact: true }).filter({ visible: true }));
      assert.equal(new URL(page.url()).hash, '#/t/kon-evidence');
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-evidence', 'Locally restorable evidence', { status: 'done', stage: 'code', history: coreHistory() })],
      artifacts: { 'kon-evidence/code/1': Array.from({ length: 80 }, (_, i) => ({ kind: 'text', text: `Restorable activity row ${i}` })) } });
  });

  for (const width of [390, 1280]) test(`kon91cx saved Stage logs restore supported output / ${width}px`, async t => {
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTicket(page, 'kon-evidence'); await phoneOutputView(page, 'Stage logs');
      await page.getByLabel('Stages and cost estimates', { exact: true }).getByRole('button', { name: /^plan:/ }).click();
      await expect(page.locator('pre:visible')).toHaveText('kon-evidence plan fixture log revision 0');
      await openTicket(page, 'kon-draft');
      await page.setViewportSize({ width, height: 900 });
      await openTicket(page, 'kon-evidence');
      if (width < 768) {
        await expect(mobileDetail(page).locator('.mobile-output-segments').getByRole('button', { name: 'Logs', exact: true })).toHaveAttribute('aria-pressed', 'true');
        await expect(page.locator('pre:visible')).toHaveText('kon-evidence plan fixture log revision 0');
      } else {
        await visible(page.locator('#activity-scroll:visible').getByText('Restored desktop transcript', { exact: true }));
        assert.ok(fixture.artifactReads.some(read => read.id === 'kon-evidence' && read.stage === 'code' && read.run === 3));
      }
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-evidence', 'Restorable stage logs', { status: 'done', stage: 'code', history: coreHistory() })],
      artifacts: { 'kon-evidence/code/3': [{ kind: 'text', text: 'Restored desktop transcript' }] } });
  });

  for (const width of [390, 1280]) for (const panel of ['Output', 'Changes']) test(`kon91cx delayed ${panel} scroll restoration / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await page.evaluate(() => {
        const watch = Alpine.watch;
        window.__fixtureRestorationWatches = { started: 0, active: 0 };
        Alpine.watch = (...args) => {
          window.__fixtureRestorationWatches.started++;
          window.__fixtureRestorationWatches.active++;
          const stop = watch(...args);
          return () => { window.__fixtureRestorationWatches.active--; stop(); };
        };
      });
      await openTicket(page, 'kon-evidence');
      const mountedWatches = await page.evaluate(() => window.__fixtureRestorationWatches.active);
      await detailPanel(page, panel);
      if (panel === 'Output') {
        await pickRun(page, 'code#1');
        const follow = page.getByRole('button', { name: /follow/i }).filter({ visible: true }).first();
        if (await follow.getAttribute('aria-pressed') === 'true') await follow.click();
      }
      const last = panel === 'Output' ? 'Delayed activity row 79' : 'delayed-file-79.go';
      await visible(page.getByText(last, { exact: true }).filter({ visible: true }));
      const positions = await page.evaluate(() => Alpine.$data(document.body).detailViewScrollers().map(el => {
        el.scrollTop = 200; return el.scrollTop;
      }));
      assert.ok(positions.some(top => top === 200));
      await routeTo(page, '#/archive/t/kon-archived');
      const held = fixture.holdRead('/api/tickets/kon-evidence/' + (panel === 'Output' ? 'activity' : 'changes'));
      try {
        await page.goBack(); await held.started;
        await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
        held.release(); await held.done;
        await visible(page.getByText(last, { exact: true }).filter({ visible: true }));
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).detailViewScrollers().map(el => el.scrollTop))).toEqual(positions);
        const watches = await page.evaluate(() => window.__fixtureRestorationWatches);
        assert.ok(watches.started > mountedWatches);
        assert.equal(watches.active, mountedWatches, 'Restoration releases its watcher while mounted owners keep theirs');
      } finally { held.release(); }
      await backToBoard(page);
      assert.equal(await page.evaluate(() => window.__fixtureRestorationWatches.active), 0, 'Closing releases all owned watchers');
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-evidence', 'Delayed restorable evidence', { status: 'done', stage: 'code', branch: coreChanges.branch, history: coreHistory() })],
      artifacts: { 'kon-evidence/code/1': Array.from({ length: 80 }, (_, i) => ({ kind: 'text', text: `Delayed activity row ${i}` })) },
      changes: { 'kon-evidence': { ...coreChanges, files: Array.from({ length: 80 }, (_, i) => ({ path: `delayed-file-${i}.go`, added: 1, deleted: 0 })) } } });
  });

  for (const theme of themes) test(`kon91cx responsive panel and run equivalence / ${theme}`,  { timeout: 60000 }, async t => {
    await withPage(t, 390, theme, async (page, fixture) => {
      await openTicket(page, 'kon-evidence');
      await expect(page.locator('.mobile-detail-tabs').getByRole('button')).toHaveText(['Ticket', 'Output', 'Notes', /^Changes(?:\s*\d+)?$/]);
      for (const panel of ['Notes', 'Changes', 'Output']) {
        await detailPanel(page, panel);
        if (panel === 'Output') await page.getByRole('combobox', { name: 'Run', exact: true }).filter({ visible: true }).selectOption('code#1');
        for (const width of [767, 768, 769, 1100, 1101, 1280, 1024, 320, 390]) {
          await page.setViewportSize({ width, height: width === 320 ? 555 : 900 });
          await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).isMobile)).toBe(width < 768);
          const state = await page.evaluate(() => {
            const a = Alpine.$data(document.body);
            return { mode: a.isMobile ? a.detailTab : a.activeTab, run: a.outputRunKey() };
          });
          await expect.poll(() => page.evaluate(() => {
            const a = Alpine.$data(document.body); return a.isMobile ? a.detailTab : a.activeTab;
          }), { message: `${panel} at ${width}px` }).toBe(({ Notes: 'notes', Changes: 'diff', Output: 'activity' })[panel]);
          if (panel === 'Output') {
            assert.equal(state.run, 'code#1');
            await expectRun(page, 'code#1');
          }
          await visible(page.getByText(({ Notes: 'No notes yet', Changes: 'Independent Changes fixture commit', Output: 'Artifact occurrence 1' })[panel], { exact: true }).filter({ visible: true }).first());
          assert.ok(await page.locator('#activity-scroll').count() <= 1);
          assert.ok(await page.locator('[x-model="editForm.body"]:visible').count() <= 1);
          await noPageOverflow(page);
          if (captureDirectory && [320, 768, 1101].includes(width)) await mobileCapture(page, width, theme, `core-${panel.toLowerCase()}`);
        }
      }
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-evidence', 'Responsive evidence', { status: 'done', stage: 'code', branch: coreChanges.branch, history: coreHistory() })],
      changes: { 'kon-evidence': coreChanges }, artifacts: { 'kon-evidence/code/1': [{ kind: 'text', text: 'Artifact occurrence 1' }] } });
  });

  for (const width of [390]) test(`kon91cx empty Output and secondary read-only panels / ${width}px`, async t => {
    await withPage(t, width, 'light', async (page, fixture) => {
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Output');
      await visible(page.getByText('No recorded runs yet.', { exact: true }).filter({ visible: true }));
      await expect(page.getByRole('combobox', { name: 'Run', exact: true }).filter({ visible: true })).toBeDisabled();
      assert.deepEqual(fixture.artifactReads, [], 'An unrun ticket has no local artifact to fetch');
      if (width < 768) await expect(mobileDetail(page).locator('.mobile-output-segments').getByRole('button', { name: 'Activity', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await openTicket(page, 'kon-readonly', source);
      for (const panel of ['Notes', 'Output', 'Changes']) {
        await detailPanel(page, panel);
        if (panel === 'Notes') {
          await visible(page.getByText('Secondary conversation evidence.', { exact: true }).filter({ visible: true }));
          await expect(page.getByRole('textbox', { name: 'Add a note', exact: true }).filter({ visible: true })).toBeDisabled();
        } else if (panel === 'Output') {
          const output = page.locator('.mobile-output-toolbar:visible');
          await visible(output.getByText('Secondary historical summary.', { exact: true }));
          await visible(output.getByText(/Imported history is readable here.*Local transcripts, logs and terminal are unavailable/));
          await expect(output.getByRole('combobox', { name: 'Run', exact: true })).toHaveCount(0);
          await expect(output.getByRole('region', { name: 'Run history', exact: true }).getByRole('button')).toBeDisabled();
        } else await visible(page.getByText('Changes are available for primary tickets only.', { exact: true }).filter({ visible: true }));
        await noPageOverflow(page);
        if (captureDirectory) await mobileCapture(page, width, 'light', `secondary-${panel.toLowerCase()}`);
        await page.setViewportSize({ width: 1280, height: 900 });
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).isMobile)).toBe(false);
        if (panel === 'Notes') {
          await visible(page.getByText('Secondary conversation evidence.', { exact: true }).filter({ visible: true }));
        } else {
          // Desktop Description: the details sit in the header strip.
          await visible(page.locator('[data-ticket-meta]:visible'));
          await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).activeTab)).toBe('ticket');
        }
        await page.setViewportSize({ width, height: 900 });
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).isMobile)).toBe(true);
        await detailPanel(page, panel);
        await openTicket(page, 'kon-draft');
        await page.setViewportSize({ width: 1280, height: 900 });
        await page.goBack(); await ready(page);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).activeTab)).toBe(panel === 'Notes' ? 'notes' : 'ticket');
        await visible(page.locator(panel === 'Notes' ? '.detail-notes:visible' : '[data-ticket-meta]:visible'));
        await page.setViewportSize({ width, height: 900 });
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).isMobile)).toBe(true);
      }
      assert.deepEqual(fixture.artifactReads, []);
      assert.ok(!fixture.requests.some(r => /GET \/api\/(?:sources\/secondary\/)?tickets\/kon-readonly\/(activity|logs|changes)/.test(r)), 'Secondary panels never fetch primary-only artifacts');
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-readonly', 'Secondary read-only evidence', { source, kontora: false, can_edit: false, can_control: false,
      status: 'done', stage: 'code', history: [{ ...coreHistory()[0], summary: 'Secondary historical summary.' }],
      notes: [{ id: 'readonly-note', author: 'Other author', author_kind: 'human', at: stamp, text: 'Secondary conversation evidence.' }] })] });
  });

  for (const width of [390, 1280]) for (const theme of themes) test(`kon91cx final panel captures / ${width}px / ${theme}`, { skip: !captureDirectory, timeout: 60000 }, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, 'kon-evidence');
      for (const panel of ['Ticket', 'Notes', 'Output', 'Changes']) {
        await detailPanel(page, panel);
        if (panel === 'Output') {
          await pickRun(page, 'code#1');
          await visible(page.getByText('Artifact occurrence 1', { exact: true }).filter({ visible: true }));
        } else if (panel === 'Changes') await visible(page.getByText('Independent Changes fixture commit', { exact: true }).filter({ visible: true }).first());
        else if (panel === 'Notes') await visible(page.getByText('No notes yet', { exact: true }).filter({ visible: true }));
        await noPageOverflow(page);
        await mobileCapture(page, width, theme, `final-${panel.toLowerCase()}`);
        await page.setViewportSize({ width, height: 360 });
        if (panel === 'Notes') {
          const composer = page.getByRole('textbox', { name: 'Add a note', exact: true }).filter({ visible: true });
          await composer.scrollIntoViewIfNeeded();
          const send = page.getByRole('button', { name: 'Add note', exact: true }).filter({ visible: true });
          await send.scrollIntoViewIfNeeded();
          await inViewport(send);
          await inViewport(composer);
        } else if (panel === 'Output' && width < 768) {
          await inViewport(page.getByRole('combobox', { name: 'Run', exact: true }).filter({ visible: true }));
          await inViewport(mobileDetail(page).getByRole('group', { name: 'Output view', exact: true }));
        }
        await noPageOverflow(page);
        await mobileCapture(page, width, theme, `final-${panel.toLowerCase()}-short`);
        await page.setViewportSize({ width, height: 900 });
      }
      assert.deepEqual(fixture.mutations, []);
    }, { records: [ticket('kon-evidence', 'Historical evidence', { status: 'done', stage: 'code', branch: coreChanges.branch, history: coreHistory() })],
      changes: { 'kon-evidence': coreChanges }, artifacts: { 'kon-evidence/code/1': [{ kind: 'text', text: 'Artifact occurrence 1' }] } });
  });

  for (const width of [390, 1280]) test(`kon91cx baseline primary states / ${width}px`, { skip: !captureDirectory, timeout: 60000 }, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      for (const id of ['kon-draft', 'kon-paused', 'kon-live', 'kon-done', 'kon-archived']) {
        await routeTo(page, id === 'kon-archived' ? '#/archive/t/kon-archived' : `#/t/${id}`);
        await visible(page.getByText(id, { exact: true }).filter({ visible: true }).first());
        const ticketTab = page.locator('.mobile-detail-tabs').getByRole('button', { name: /^(▤ ticket|Ticket)$/ });
        if (width < 768 && await ticketTab.isVisible()) await ticketTab.click();
        await mobileCapture(page, width, 'dark', `primary-${id}`);
      }
      assert.equal(fixture.mutations.length, 0);
    }, { records: polishRecords(), sidebar: width >= 768 });
  });
});

// Phases 1–3 exercise the compiled application through real controls. evaluate
// below only observes state or delivers fixture events; it never invokes app actions.
const audit32Notes = page => page.locator('.detail-notes:visible');
for (const width of [320, 390, 1280]) test(`audit32-notes live questions use the terminal, not a note reply / ${width}px`, async t => {
  await withPage(t, width, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-live'); await detailPanel(page, 'Notes');
    const notes = audit32Notes(page);
    const question = notes.getByRole('article', { name: 'Live agent question' });
    const saved = notes.locator('article').filter({ hasText: 'An earlier question?' });
    await expect(question.getByRole('status')).toHaveText('Waiting for your reply');
    await expect(question.getByText('Which fixture should I use?', { exact: true })).toBeVisible();
    await expect(saved.getByRole('status')).toHaveCount(0);
    await noPageOverflow(page);
    await saved.getByRole('button', { name: 'Reply', exact: true }).click();
    await expect(model(page, 'noteReplyDraft')).toBeFocused();
    await model(page, 'noteReplyDraft').press('Escape');
    await model(page, 'noteDraft').fill('For a later stage');
    await question.getByRole('button', { name: 'Reply in terminal', exact: true }).click();
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).detailMode())).toBe('terminal');
    if (width < 768) {
      await expect(mobileComposer(page)).toBeFocused();
      await mobileTerminalDone(page).click();
    }
    await detailPanel(page, 'Notes');
    await expect(model(page, 'noteDraft')).toHaveValue('For a later stage');
    fixture.records.get('primary/kon-live').waiting_for_input = false;
    await parityTicketEvent(page, fixture, 'kon-live');
    await expect(question).toHaveCount(0);
    await expect(saved).toBeVisible();
    assert.deepEqual(fixture.mutations, []);
  }, { records: [ticket('kon-live', liveTitle, { status: 'in_progress', stage: 'code', started_at: stamp,
    waiting_for_input: true, waiting_since: stamp, waiting_question: 'Which fixture should I use?',
    notes: [{ id: 'previous', author: 'fixture-agent', author_kind: 'agent', at: stamp, text: 'An earlier question?' }] })] });
});

async function audit32ConfigEvent(page) {
  await page.evaluate(() => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
    .forEach(s => s.emit('config_reloaded')));
}
async function audit32Assistant(page) {
  await page.getByRole('button', { name: 'Assistant', exact: true }).filter({ visible: true }).click();
  const pane = assistantSurface(page);
  await visible(pane);
  await pane.getByRole('button', { name: 'Chat', exact: true }).click();
  return pane;
}

for (const outcome of ['accepted', 'refused', 'uncertain']) test(`audit32-notes queued source-owned command navigation reopen / ${outcome}`, async t => {
  const folder = source, path = `/api/sources/${folder}/tickets/kon-draft`;
  const gate = deferred();
  await withPage(t, 390, 'light', async (page, fixture) => {
    try {
      await openTicket(page, 'kon-draft', folder); await detailPanel(page, 'Notes');
      fixture.behavior.noteDispatchWait = gate.promise;
      await audit32Notes(page).getByRole('button', { name: 'React to this note', exact: true }).click();
      await expect.poll(() => fixture.requests.includes(`POST ${path}/notes/stable-note/reactions`)).toBe(true);
      const text = `Accepted ${outcome} note belongs to secondary`;
      await model(page, 'noteDraft').fill(text);
      await audit32Notes(page).getByRole('button', { name: 'Add note', exact: true }).click();
      await openTicket(page, 'kon-draft', secondSource); await detailPanel(page, 'Notes');
      await model(page, 'noteDraft').fill('Newer namesake draft');
      assert.ok(!fixture.requests.includes(`POST ${path}/note`), 'Add waits behind reaction');
      if (outcome === 'refused') fixture.behavior.noteFailure = { path: path + '/note', status: 403, error: 'Fixture permission revoked' };
      if (outcome === 'uncertain') fixture.behavior.noteLoseResponse = { path: path + '/note' };
      gate.resolve();
      await expect.poll(() => fixture.requests.filter(r => r === `POST ${path}/note`).length).toBe(1);
      await expect(model(page, 'noteDraft')).toHaveValue('Newer namesake draft');
      assert.equal(fixture.records.get(`${secondSource}/kon-draft`).notes?.length || 0, 0);
      assert.equal(fixture.records.get('primary/kon-draft').notes?.length || 0, 0);
      await openTicket(page, 'kon-draft', folder); await detailPanel(page, 'Notes');
      assert.equal(fixture.records.get(`${folder}/kon-draft`).notes[0].reactions.length, 1, 'Only the queued add is refused or loses its acknowledgement');
      assert.equal(fixture.requests.filter(r => r === `POST ${path}/note`).length, 1, 'Reopening never replays a POST');
      if (outcome === 'accepted') {
        await expect(audit32Notes(page).getByText(text, { exact: true })).toBeVisible();
        await expect(audit32Notes(page).getByRole('region', { name: 'Recoverable note draft' })).toHaveCount(0);
      } else {
        const retained = audit32Notes(page).getByRole('region', { name: 'Recoverable note draft' });
        await expect(retained.getByLabel('Retained note text')).toHaveText(text);
        await expect(retained).toContainText(outcome === 'refused' ? /permission revoked/ : /uncertain|check|acknowledg/i);
        if (outcome === 'uncertain') await expect(audit32Notes(page).locator('.ticket-prose').getByText(text, { exact: true })).toBeVisible();
        await retained.getByRole('button', { name: 'Restore to editor', exact: true }).click();
        await expect(model(page, 'noteDraft')).toHaveValue(text);
        await expect(model(page, 'noteDraft')).toBeFocused();
        assert.equal(fixture.requests.filter(r => r === `POST ${path}/note`).length, 1);
      }
    } finally { gate.resolve(); fixture.behavior.noteDispatchWait = null; }
  }, { secondSecondary: true, config: { author: 'Browser author' }, records: [ticket('kon-draft', 'Secondary conversation', {
    source: folder, kontora: false, can_control: false,
    notes: [{ id: 'stable-note', at: stamp, author: 'Browser author', text: 'Original source-owned note', reactions: [] }],
  })] });
});

for (const width of [390, 1280]) test(`audit32-notes identical unsent reply keeps its own parent after navigation / ${width}px`, async t => {
  const gate = deferred();
  await withPage(t, width, 'light', async (page, fixture) => {
    try {
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
      const notes = audit32Notes(page);
      await notes.locator('article').filter({ hasText: 'First parent' }).getByRole('button', { name: 'Reply', exact: true }).click();
      await model(page, 'noteReplyDraft').fill('Identical reply text');
      fixture.behavior.noteDispatchWait = gate.promise;
      await model(page, 'noteReplyDraft').press('Control+Enter');
      await expect.poll(() => fixture.requests.includes('POST /api/tickets/kon-draft/note')).toBe(true);
      await notes.locator('article').filter({ hasText: 'Second parent' }).getByRole('button', { name: 'Reply', exact: true }).click();
      await model(page, 'noteReplyDraft').fill('Identical reply text');
      await openTicket(page, 'kon-done');
      gate.resolve();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/note')).length).toBe(1);
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
      const retained = audit32Notes(page).getByRole('region', { name: 'Recoverable note draft' });
      await expect(retained.getByLabel('Retained note text')).toHaveText('Identical reply text');
      await expect(retained).toBeInViewport({ ratio: 1 });
      await expect(model(page, 'noteDraft')).toBeInViewport({ ratio: 1 });
      await retained.getByRole('button', { name: 'Restore to editor', exact: true }).click();
      await expect(model(page, 'noteReplyDraft')).toHaveValue('Identical reply text');
      await expect(model(page, 'noteReplyDraft')).toBeFocused();
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).noteReplyOn), 'second');
      assert.equal(fixture.mutations.filter(m => m.path.endsWith('/note')).length, 1);
      const record = fixture.records.get('primary/kon-draft');
      assert.equal(record.notes.at(-1).parent_id, 'first');
      await openTicket(page, 'kon-done');
      record.notes = record.notes.filter(note => note.id !== 'second');
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
      await expect(retained.getByText('Kontora could not match this draft to its original note.', { exact: true })).toBeVisible();
      await expect(retained.getByRole('button', { name: 'Restore to editor', exact: true })).toBeDisabled();
    } finally { gate.resolve(); fixture.behavior.noteDispatchWait = null; }
  }, { config: { author: 'Browser author' }, ticket: { notes: [
    { id: 'first', at: stamp, author: 'Browser author', text: 'First parent', reactions: [] },
    { id: 'second', at: stamp, author: 'Browser author', text: 'Second parent', reactions: [] },
  ] } });
});

test('audit32-notes reopen waits for accepted tail before detail hydration', async t => {
  const gate = deferred();
  await withPage(t, 1280, 'light', async (page, fixture) => {
    try {
      await openTicket(page, 'kon-draft', source); await detailPanel(page, 'Notes');
      fixture.behavior.noteDispatchWait = gate.promise;
      await audit32Notes(page).getByRole('button', { name: 'React to this note', exact: true }).click();
      const path = `/api/sources/${source}/tickets/kon-draft`;
      await expect.poll(() => fixture.requests.includes(`POST ${path}/notes/stable-note/reactions`)).toBe(true);
      await model(page, 'noteDraft').fill('Accepted before reopening');
      await audit32Notes(page).getByRole('button', { name: 'Add note', exact: true }).click();
      await openTicket(page, 'kon-draft', secondSource);
      const reads = fixture.requests.filter(r => r === 'GET ' + path).length;
      await page.evaluate(folder => { location.hash = `#/s/${folder}/t/kon-draft`; }, source);
      await expect.poll(() => page.evaluate(() => {
        const app = Alpine.$data(document.body);
        return app.selectedTicket?.source === 'secondary' && app.detailLoading;
      })).toBe(true);
      assert.equal(fixture.requests.filter(r => r === 'GET ' + path).length, reads, 'No stale pre-command hydration');
      gate.resolve();
      await ready(page); await detailPanel(page, 'Notes');
      await expect(audit32Notes(page).getByText('Accepted before reopening', { exact: true })).toBeVisible();
      assert.equal(fixture.requests.filter(r => r === `POST ${path}/note`).length, 1);
      assert.equal(fixture.records.get(`${source}/kon-draft`).notes.length, 2);
      assert.equal(fixture.records.get(`${secondSource}/kon-draft`).notes?.length || 0, 0);
    } finally { gate.resolve(); fixture.behavior.noteDispatchWait = null; }
  }, { secondSecondary: true, config: { author: 'Browser author' }, records: [ticket('kon-draft', 'Secondary queued conversation', {
    source, kontora: false, can_control: false,
    notes: [{ id: 'stable-note', at: stamp, author: 'Browser author', text: 'Existing note', reactions: [] }],
  })] });
});

for (const width of [390, 1280]) test(`audit32-notes queued legacy reply follows minted identity / ${width}px`, async t => {
  const gate = deferred();
  await withPage(t, width, 'dark', async (page, fixture) => {
    try {
      await openTicket(page, 'kon-draft'); await detailPanel(page, 'Notes');
      await audit32Notes(page).getByRole('button', { name: 'Reply', exact: true }).click();
      await model(page, 'noteReplyDraft').fill('Reply keeps its original parent');
      fixture.behavior.noteDispatchWait = gate.promise;
      await audit32Notes(page).getByRole('button', { name: 'React to this note', exact: true }).click();
      await expect.poll(() => fixture.requests.includes('POST /api/tickets/kon-draft/notes/%230/reactions')).toBe(true);
      await model(page, 'noteReplyDraft').press('Control+Enter');
      gate.resolve();
      await expect.poll(() => fixture.records.get('primary/kon-draft').notes.length).toBe(2);
      const notes = fixture.records.get('primary/kon-draft').notes;
      assert.match(notes[0].id, /^[^#]/); assert.equal(notes[1].parent_id, notes[0].id);
      assert.equal(fixture.mutations.find(m => m.path.endsWith('/note')).body.parent, notes[0].id);
      await expect(audit32Notes(page).getByText('Reply keeps its original parent', { exact: true })).toBeVisible();
      await expect(model(page, 'noteReplyDraft')).toHaveCount(0);
      assert.equal(fixture.mutations.length, 2);
    } finally { gate.resolve(); fixture.behavior.noteDispatchWait = null; }
  }, { config: { author: 'Browser author' }, ticket: { notes: [{ id: '#0', at: stamp, author: 'Browser author', text: 'Legacy parent', reactions: [] }] } });
});

for (const [name, preference] of [['unset', {}], ['Off', { notify: [] }]]) test(`audit32-notify repeated channel edits preserve ${name}`, async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const rail = await openRunSettings(page);
    for (const [index, channel] of ['ops', 'team', 'ops'].entries()) {
      await rail.locator('[x-text="notifyRailLabel()"]:visible').click();
      await rail.getByRole('button', { name: channel, exact: true }).click();
      await expect.poll(() => fixture.mutations.length).toBe(index + 1);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).notifySaving)).toBe(false);
      await rail.getByRole('button', { name: 'Done', exact: true }).click();
    }
    assert.equal(fixture.mutations.length, 3);
    for (const m of fixture.mutations) {
      assert.equal(m.path, '/api/tickets/kon-draft');
      assert.equal(Object.hasOwn(m.body, 'notify'), name === 'Off');
      if (name === 'Off') assert.deepEqual(m.body.notify, []);
    }
    const saved = fixture.records.get('primary/kon-draft');
    assert.equal(Object.hasOwn(saved, 'notify'), name === 'Off');
    if (name === 'Off') assert.deepEqual(saved.notify, []);
    await backToBoard(page); await openTicket(page, 'kon-draft');
    assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket.notify === undefined), name === 'unset');
  }, { ticket: preference, config: { channels: ['ops', 'team'], default_channels: ['ops'], default_notify: ['waiting'] } });
});

for (const width of [390, 1280]) test(`audit32-schedule impossible calendar submission refused / ${width}px`, async t => {
  await withPage(t, width, 'light', async (page, fixture) => {
    await routeTo(page, '#/new');
    await model(page, 'createForm.title').fill('Impossible local date');
    await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
    await page.getByRole('button', { name: 'Pick a time', exact: true }).filter({ visible: true }).click();
    const input = model(page, 'createForm.scheduled_at');
    await input.fill('2099-02-31 09:00'); await input.blur();
    const submit = page.getByRole('button', { name: 'Schedule ticket', exact: true }).filter({ visible: true });
    if (await submit.isEnabled()) await submit.click();
    await expect(submit).toBeDisabled();
    await expect(input).toHaveValue('2099-02-31 09:00');
    await expect(page.getByText('not a valid local time', { exact: true }).filter({ visible: true })).toBeVisible();
    assert.equal(fixture.mutations.length, 0, 'Never normalize an impossible date into a schedule write');
    assert.equal(new URL(page.url()).hash, '#/new');
  });
});

test('audit32-automation authoritative refusal then valid decimal preview and save', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await routeTo(page, '#/automations/new');
    await model(page, 'automationsDraft.name').fill('Decimal interval');
    await model(page, 'automationsDraft.prompt').fill('Review safely.');
    await model(page, 'automationsDraft.path').fill('/fixtures/repository-with-a-long-name');
    for (const schedule of ['0 9 * *', '61 9 * * *', '0 9 31 2 *', 'not a schedule']) {
      const response = page.waitForResponse(r => r.url() === base + '/api/automations/preview' && r.request().postDataJSON().schedule === schedule);
      await model(page, 'automationsDraft.schedule').fill(schedule);
      assert.equal((await response).status(), 400);
      await expect(automationButton(page, 'create automation')).toBeDisabled();
      assert.equal(fixture.mutations.length, 0);
    }
    const response = page.waitForResponse(r => r.url() === base + '/api/automations/preview' && r.request().postDataJSON().schedule === '1.5h');
    await model(page, 'automationsDraft.schedule').fill('1.5h');
    assert.equal((await response).status(), 200);
    await automationPreviewReady(page); await automationSaveReady(page);
    await automationButton(page, 'create automation').click();
    await automationDetailReady(page, 'auto-created-0');
    assert.equal(fixture.definitions.get('auto-created-0').schedule, '1.5h');
    assert.equal(fixture.mutations.length, 1);
  });
});

test('audit32-settings delete saved empty environment with unrelated edit and reopen', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/environment');
    await expect(page.getByRole('textbox', { name: 'EMPTY_OVERRIDE value', exact: true })).toHaveValue('');
    await settingsView(page).getByRole('button', { name: 'Remove EMPTY_OVERRIDE', exact: true }).click();
    await settingsSection(page, 'general');
    await page.getByRole('switch', { name: 'Automatic pickup', exact: true }).click();
    await settingsButton(page, 'Save & reload').click();
    await expect.poll(() => settingsWrites(fixture).length).toBe(1);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).settingsDirty())).toBe(false);
    const saved = yaml.parse(fixture.rawConfig);
    assert.equal(Object.hasOwn(saved.environment, 'EMPTY_OVERRIDE'), false);
    assert.equal(saved.environment.KEEP, 'retained'); assert.equal(saved.auto_pick_up, true);
    await routeTo(page, '#/'); await routeTo(page, '#/settings/environment');
    await expect(page.getByRole('textbox', { name: 'EMPTY_OVERRIDE value', exact: true })).toHaveCount(0);
    await expect(page.getByRole('textbox', { name: 'KEEP value', exact: true })).toHaveValue('retained');
    assert.equal(settingsWrites(fixture).length, 1);
  }, { rawConfig: 'auto_pick_up: false\nenvironment:\n  EMPTY_OVERRIDE: ""\n  KEEP: retained\nagents:\n  fixture-agent:\n    binary: pi\n' });
});

for (const delayBody of [false, true]) test(`audit32-settings older save refresh cannot replace newer reload / ${delayBody ? 'body' : 'headers'}`, async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    fixture.config.custom_statuses = ['old-status'];
    const held = fixture.holdRead('/api/config', { delayBody });
    try {
      await page.getByRole('switch', { name: 'Automatic pickup', exact: true }).click();
      await settingsButton(page, 'Save & reload').click();
      await held.started;
      if (delayBody) { held.release(); await held.decoding; }
      fixture.config.custom_statuses = ['new-status'];
      fixture.records.get('primary/kon-draft').status = 'new-status';
      await parityTicketEvent(page, fixture, 'kon-draft');
      await audit32ConfigEvent(page);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).configCache.custom_statuses)).toEqual(['new-status']);
      held.release(); held.releaseBody(); await held.done;
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).settingsSaving)).toBe(false);
      await routeTo(page, '#/');
      await expect(page.locator('#col-new-status')).toBeVisible();
      await expect(page.locator('#col-new-status [data-ticket-id="kon-draft"]')).toBeVisible();
      await expect(page.locator('#col-old-status')).toHaveCount(0);
      assert.deepEqual(await page.evaluate(() => Alpine.$data(document.body).configCache.custom_statuses), ['new-status']);
    } finally { held.release(); held.releaseBody(); }
  }, { rawConfig: settingsRaw });
});

for (const width of [390, 1280]) test(`audit32-assistant typing during creation preserves submitted text and newer draft / ${width}px`, async t => {
  const gate = deferred();
  await withPage(t, width, 'dark', async (page, fixture) => {
    try {
      const pane = await audit32Assistant(page);
      fixture.behavior.assistantCreateWait = gate.promise;
      const composer = page.getByLabel('Message the assistant', { exact: true });
      await composer.fill('Captured outgoing question');
      await pane.getByRole('button', { name: 'Send', exact: true }).click();
      await expect.poll(() => fixture.requests.includes('POST /api/assistant/threads')).toBe(true);
      await composer.fill('Newer question typed while creating');
      gate.resolve();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(false);
      const sent = fixture.mutations.find(m => m.path.endsWith('/messages'));
      assert.equal(sent.body.text, 'Captured outgoing question'); assert.equal(sent.body.autonomy, 'ask');
      await expect(composer).toHaveValue('Newer question typed while creating');
      assert.equal(fixture.assistantThreads.size, 1);
    } finally { gate.resolve(); fixture.behavior.assistantCreateWait = null; }
  });
});

test('audit32-assistant changed default belongs to future chat not selected chat', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    const pane = await audit32Assistant(page);
    await expect(pane.locator('#assistant-page-hint')).toHaveText(/^Asks before changes/);
    fixture.behavior.assistantConfig.autonomy = 'read';
    await audit32ConfigEvent(page);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantFutureAutonomy)).toBe('read');
    await expect(pane.locator('#assistant-page-hint')).toHaveText(/^Asks before changes/);
    await pane.getByRole('button', { name: 'New chat', exact: true }).click();
    await expect.poll(() => fixture.mutations.filter(m => m.path === '/api/assistant/threads').length).toBe(1);
    await expect(pane.locator('#assistant-page-hint')).toHaveText(/^Read only/);
    await page.getByLabel('Message the assistant', { exact: true }).fill('Use future preference');
    await pane.getByRole('button', { name: 'Send', exact: true }).click();
    await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(false);
    assert.equal(fixture.mutations.find(m => m.path === '/api/assistant/threads').body.autonomy, 'read');
    assert.equal(fixture.mutations.find(m => m.path.endsWith('/messages')).body.autonomy, 'read');
    assert.equal(fixture.assistantThreads.get(ordinaryThreadID).autonomy, 'ask');
  }, parityAssistantOptions());
});

for (const reset of ['delete', 'failed selection']) test(`audit32-assistant empty composer displays the submitted future permission / ${reset}`, async t => {
  const options = parityAssistantOptions();
  const readThread = 'b0123456789abcdef';
  options.savedThread = readThread; options.assistantConfig.autonomy = 'auto';
  await withPage(t, 390, 'light', async (page, fixture) => {
    const pane = await audit32Assistant(page);
    const autonomy = pane.locator('#assistant-page-hint');
    await expect(autonomy).toHaveText(/^Read only/);
    await pane.getByRole('button', { name: 'History', exact: true }).click();
    if (reset === 'delete') await pane.getByRole('button', { name: 'Delete Disposable history chat', exact: true }).click();
    else {
      fixture.behavior.assistantMissingThreads.add(ordinaryThreadID);
      await pane.getByRole('button', { name: /^Recorded parity chat/ }).click();
    }
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantThread?.id || '')).toBe('');
    await pane.getByRole('button', { name: 'Chat', exact: true }).click();
    await expect(autonomy).toHaveText(/^Can make changes/);
    await page.getByLabel('Message the assistant', { exact: true }).fill('Use the displayed permission');
    await pane.getByRole('button', { name: 'Send', exact: true }).click();
    await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(false);
    const posts = fixture.mutations.filter(m => m.method === 'POST');
    assert.equal(posts.length, 2);
    for (const post of posts) assert.equal(post.body.autonomy, 'auto');
  }, options);
});

test('audit32-assistant pending message allows Send and Enter in another idle chat', async t => {
  const first = deferred(), second = deferred(), firstStarted = deferred(), secondStarted = deferred();
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await page.route('**/api/assistant/threads/*/messages', async route => {
      if (route.request().url().includes(ordinaryThreadID)) { firstStarted.resolve(); await first.promise; }
      else { secondStarted.resolve(); await second.promise; }
      return route.fallback();
    });
    try {
      const pane = await audit32Assistant(page);
      const composer = page.getByLabel('Message the assistant', { exact: true });
      await composer.fill('Pending first chat');
      await pane.getByRole('button', { name: 'Send', exact: true }).click(); await firstStarted.promise;
      await pane.getByRole('button', { name: 'History', exact: true }).click();
      await pane.getByRole('button', { name: /^Disposable history chat/ }).click();
      await composer.fill('Independent second chat');
      await expect(pane.getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
      await composer.press('Enter'); await secondStarted.promise;
      first.resolve();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(true);
      second.resolve();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(2);
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(false);
    } finally { first.resolve(); second.resolve(); }
  }, parityAssistantOptions());
});

test('audit32-assistant missing history selection clears old transcript but keeps draft', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    const pane = await audit32Assistant(page);
    await expect(pane.getByText('Inspect the release safely.', { exact: true })).toBeVisible();
    await page.getByLabel('Message the assistant', { exact: true }).fill('Unsent selection draft');
    await pane.getByRole('button', { name: 'History', exact: true }).click();
    const missing = 'b0123456789abcdef'; fixture.behavior.assistantMissingThreads.add(missing);
    await pane.getByRole('button', { name: /^Disposable history chat/ }).click();
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantThread?.id || '')).toBe('');
    await pane.getByRole('button', { name: 'Chat', exact: true }).click();
    await expect(pane.getByText('Inspect the release safely.', { exact: true })).toHaveCount(0);
    await expect(pane.getByText('Recorded explanation, not a live daemon response.', { exact: true })).toHaveCount(0);
    await expect(page.getByLabel('Message the assistant', { exact: true })).toHaveValue('Unsent selection draft');
    assert.equal(fixture.mutations.length, 0);
  }, parityAssistantOptions());
});

for (const recoveryStatus of [200, 304]) test(`audit32-assistant retains transcript through read failure and clears recovery / ${recoveryStatus}`, async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    const pane = await audit32Assistant(page);
    await expect(pane.getByText('Recorded explanation, not a live daemon response.', { exact: true })).toBeVisible();
    await page.getByLabel('Message the assistant', { exact: true }).fill('Draft survives read recovery');
    const path = `/api/assistant/threads/${ordinaryThreadID}/activity`;
    const validated = fixture.holdRead(path);
    await pane.getByRole('button', { name: 'Chat', exact: true }).click();
    await validated.started;
    validated.release({ headers: { ETag: 'audit32-good-transcript' } });
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body)._assistantETag)).toBe('audit32-good-transcript');
    const held = fixture.holdRead(path);
    const recovery = fixture.holdRead(path);
    try {
      // Chat explicitly resumes the retained thread. Going via History also
      // resumes it, which would consume the held failure under a retired owner.
      await pane.getByRole('button', { name: 'Chat', exact: true }).click();
      await held.started; held.release({ status: 503, value: { error: 'Fixture transcript unavailable' } });
      await expect(pane.getByRole('status').filter({ hasText: 'Transcript updates unavailable' })).toBeVisible();
      await expect(pane.getByText('Recorded explanation, not a live daemon response.', { exact: true })).toBeVisible();
      await recovery.started;
      recovery.release({ status: recoveryStatus, headers: { ETag: 'audit32-good-transcript' } });
      await expect(pane.getByRole('status').filter({ hasText: 'Transcript updates unavailable' })).toBeHidden();
      await expect(pane.getByText('Recorded explanation, not a live daemon response.', { exact: true })).toBeVisible();
      await expect(page.getByLabel('Message the assistant', { exact: true })).toHaveValue('Draft survives read recovery');
      assert.equal(fixture.mutations.length, 0);
    } finally { held.release(); recovery.release(); }
  }, parityAssistantOptions());
});

// Phase 0 checks validate fixture transports, not the product defects they enable.
// Keep these leaves independently selectable with KONTORA_BROWSER_TEST_FILTER.
test('audit32-fixture captured config headers body and reordered reloads', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    fixture.config.custom_statuses = ['old-status'];
    const old = fixture.holdRead('/api/config', { delayBody: true });
    try {
      await page.evaluate(() => { window.__auditOld = null; fetch('/api/config').then(r => r.json()).then(v => { window.__auditOld = v; }); });
      await old.started;
      fixture.config.custom_statuses = ['new-status'];
      old.release();
      await old.decoding;
      const current = await page.evaluate(() => fetch('/api/config').then(r => r.json()));
      assert.deepEqual(current.custom_statuses, ['new-status']);
      assert.equal(await page.evaluate(() => window.__auditOld), null);
      old.releaseBody();
      await expect.poll(() => page.evaluate(() => window.__auditOld?.custom_statuses)).toEqual(['old-status']);
      assert.deepEqual(fixture.config.custom_statuses, ['new-status']);
    } finally { old.release(); old.releaseBody(); }
    // Also reverse the header order, not only response.json() completion.
    const first = fixture.holdRead('/api/config');
    await page.evaluate(() => { window.__auditFirst = null; fetch('/api/config').then(r => r.json()).then(v => { window.__auditFirst = v; }); });
    await first.started;
    fixture.config.custom_statuses = ['newest-status'];
    const second = fixture.holdRead('/api/config');
    const newer = page.evaluate(() => fetch('/api/config').then(r => r.json()));
    await second.started; second.release();
    assert.deepEqual((await newer).custom_statuses, ['newest-status']);
    assert.equal(await page.evaluate(() => window.__auditFirst), null);
    first.release();
    await expect.poll(() => page.evaluate(() => window.__auditFirst?.custom_statuses)).toEqual(['new-status']);
  });
});

test('audit32-fixture legacy note minting queued writes refusals and source namesakes', async t => {
  const legacy = { id: '#0', at: stamp, author: 'Browser author', text: 'Legacy note', reactions: [] };
  await withPage(t, 1280, 'light', async (page, fixture) => {
    const request = (path, body, method = 'POST') => page.evaluate(async ({ path, body, method }) => {
      const r = await fetch(path, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      return { status: r.status, value: await r.json() };
    }, { path, body, method });
    const path = '/api/tickets/kon-draft/notes/%230/reactions';
    const wait = deferred(); fixture.behavior.noteDispatchWait = wait.promise;
    const pending = request(path, { emoji: '👍' });
    try {
      await expect.poll(() => fixture.requests.includes('POST ' + path)).toBe(true);
      assert.equal(fixture.records.get('primary/kon-draft').notes[0].id, '#0');
      wait.resolve();
      const minted = await pending;
      assert.equal(minted.status, 200);
      assert.match(minted.value.notes[0].id, /^[^#]/);
      assert.equal(minted.value.notes[0].text, legacy.text);
      assert.deepEqual(minted.value.notes[0].reactions, [{ emoji: '👍', actors: ['Browser author'] }]);
      fixture.behavior.noteFailure = { status: 403, error: 'Fixture note permission revoked' };
      const refused = await request('/api/tickets/kon-draft/note', { text: 'Retain refused text' });
      assert.equal(refused.status, 403);
      assert.equal(fixture.records.get('primary/kon-draft').notes.length, 1);
      fixture.behavior.noteFailure = null;
      const references = [];
      for (const folder of [source, secondSource]) {
        const detail = await page.evaluate(path => fetch(path).then(r => r.json()), `/api/sources/${folder}/tickets/kon-reference`);
        assert.equal(detail.source, folder); references.push(detail.title);
        const response = await request(`/api/sources/${folder}/tickets/kon-draft/note`, { text: folder + ' owns this note' });
        assert.equal(response.value.source, folder);
        assert.equal(response.value.notes.at(-1).text, folder + ' owns this note');
      }
      assert.notEqual(references[0], references[1]);
      assert.equal(fixture.records.get(`${source}/kon-draft`).summary, fixture.records.get(`${secondSource}/kon-draft`).summary);
      assert.equal(fixture.records.get('primary/kon-draft').notes.length, 1);
      fixture.records.get('primary/kon-epic').can_edit = false;
      assert.equal((await request('/api/tickets/kon-epic', { description: 'Forbidden brief' }, 'PUT')).status, 403);
      assert.notEqual(fixture.records.get('primary/kon-epic').description, 'Forbidden brief');
      fixture.behavior.noteLoseResponse = true;
      assert.equal(await page.evaluate(async () => {
        try { await fetch('/api/tickets/kon-draft/note', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"text":"Committed but acknowledgement lost"}' }); return 'unexpected success'; }
        catch { return 'lost acknowledgement'; }
      }), 'lost acknowledgement');
      assert.equal(fixture.records.get('primary/kon-draft').notes.at(-1).text, 'Committed but acknowledgement lost');
      assert.equal(fixture.mutations.filter(m => m.path === '/api/tickets/kon-draft/note').length, 1, 'No fixture retry of an uncertain POST');
    } finally { wait.resolve(); fixture.behavior.noteDispatchWait = null; }
  }, { ticket: { notes: [legacy] }, secondSecondary: true });
});

test('audit32-fixture legacy replies edits and positional references mirror accepted snapshots', async t => {
  const notes = [
    { id: '#0', author: 'Browser author', at: stamp, text: 'Duplicate legacy content', reactions: [] },
    { id: '#1', author: 'Browser author', at: stamp, text: 'Duplicate legacy content', reactions: [] },
    { id: 'stable-anchor', author: 'Browser author', at: stamp, text: 'Stable anchor', reactions: [] },
  ];
  await withPage(t, 1280, 'light', async (page, fixture) => {
    const mutate = (path, method, body) => page.evaluate(async ({ path, method, body }) => {
      const r = await fetch(path, { method, headers: { 'Content-Type': 'application/json' }, body: body && JSON.stringify(body) });
      return { status: r.status, value: await r.json() };
    }, { path: '/api/tickets/kon-draft/' + path, method, body });
    const replied = await mutate('note', 'POST', { text: 'Reply to first duplicate', parent: '#0' });
    const firstID = replied.value.notes[0].id;
    assert.notEqual(firstID, '#0'); assert.equal(replied.value.notes.at(-1).parent_id, firstID);
    assert.equal(replied.value.notes[1].id, '#1', 'Mint only the addressed legacy note');
    const deleted = await mutate('notes/' + firstID, 'DELETE');
    assert.deepEqual(deleted.value.notes.map(n => n.id), ['#0', 'stable-anchor']);
    assert.equal(deleted.value.notes[0].text, 'Duplicate legacy content');
    const edited = await mutate('notes/%230', 'PATCH', { text: 'Edited remaining duplicate' });
    assert.notEqual(edited.value.notes[0].id, firstID);
    assert.match(edited.value.notes[0].id, /^[^#]/);
    assert.equal(edited.value.notes[1].id, 'stable-anchor');
    assert.equal(fixture.records.get('primary/kon-draft').notes[0].edited, true);
  }, { ticket: { notes } });
});

test('audit32-fixture Assistant creation missing threads and independent activity SSE', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    const gate = deferred(); fixture.behavior.assistantCreateWait = gate.promise;
    const creating = page.evaluate(async () => {
      const r = await fetch('/api/assistant/threads', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ autonomy: 'read' }) });
      return { status: r.status, value: await r.json() };
    });
    try {
      await expect.poll(() => fixture.requests.includes('POST /api/assistant/threads')).toBe(true);
      assert.equal(fixture.assistantThreads.size, 0);
      gate.resolve();
      const created = await creating;
      assert.equal(created.status, 201); assert.equal(created.value.autonomy, 'read');
      const id = created.value.id, path = `/api/assistant/threads/${id}/activity`;
      fixture.assistantThreads.get(id).running = true;
      const activity = fixture.holdRead(path);
      const streamPath = `/api/assistant/threads/${id}/stream`;
      const [streamResponse] = await Promise.all([
        page.waitForResponse(base + streamPath),
        page.evaluate(({ path, streamPath }) => {
          window.__auditActivity = null; window.__auditDeltas = [];
          const stream = new EventSource(streamPath);
          stream.addEventListener('delta', e => window.__auditDeltas.push(JSON.parse(e.data)));
          fetch(path + '?after=0').then(r => r.json()).then(v => { window.__auditActivity = v; });
        }, { path, streamPath }),
        activity.started,
      ]);
      assert.equal(streamResponse.status(), 200);
      await page.evaluate(() => {
        const stream = window.__fixtureSSE.at(-1);
        stream.emit('delta', { gen: 1, text: 'independent delta' });
        stream.close();
      });
      assert.equal(await page.evaluate(() => window.__auditActivity), null);
      assert.equal(await page.evaluate(() => window.__auditDeltas[0].text), 'independent delta');
      fixture.assistantThreads.get(id).running = false;
      activity.release();
      await expect.poll(() => page.evaluate(() => window.__auditActivity?.running)).toBe(true);
      for (const status of [503, 304]) {
        const held = fixture.holdRead(path);
        const read = page.evaluate(async path => {
          const r = await fetch(path + '?after=0', { headers: { 'If-None-Match': 'fixture-good' } });
          return { status: r.status, etag: r.headers.get('ETag'), text: await r.text() };
        }, path);
        await held.started;
        held.release({ status, headers: { ETag: 'fixture-good' }, value: { error: 'Fixture transcript unavailable' } });
        const result = await read;
        assert.equal(result.status, status); assert.equal(result.etag, 'fixture-good');
        if (status === 304) assert.equal(result.text, '');
        else assert.match(result.text, /unavailable/);
      }
      fixture.behavior.assistantMissingThreads.add(id);
      const missing = await page.evaluate(async id => {
        const r = await fetch(`/api/assistant/threads/${id}`); return { status: r.status, value: await r.json() };
      }, id);
      assert.equal(missing.status, 404); assert.match(missing.value.error, /not found/i);
      fixture.behavior.assistantCreateFailure = { status: 503, error: 'Creation refused' };
      assert.equal(await page.evaluate(async () => (await fetch('/api/assistant/threads', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"autonomy":"ask"}',
      })).status), 503);
      assert.equal(fixture.assistantThreads.size, 1);
    } finally { gate.resolve(); fixture.behavior.assistantCreateWait = null; }
  });
});

test('audit32-fixture multipart uploads and one-time stylesheet failures', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    for (const failure of [
      { status: 503, contentType: 'text/plain', body: 'Upload unavailable' },
      { status: 502, contentType: 'text/plain', body: '' },
      { status: 500, contentType: 'application/json', body: '{invalid' },
      { status: 400, contentType: 'application/json', body: JSON.stringify({ tickets: [], errors: [{ file: 'fixture.md', error: 'Permission refused' }] }) },
    ]) {
      fixture.behavior.uploadResponse = failure;
      const received = await page.evaluate(async () => {
        const form = new FormData(); form.append('files', new File(['# Upload fixture\n'], 'fixture.md', { type: 'text/markdown' }));
        const r = await fetch('/api/tickets/upload', { method: 'POST', headers: { 'X-Kontora-Confirm': 'upload-tickets' }, body: form });
        return { status: r.status, body: await r.text() };
      });
      assert.deepEqual(received, { status: failure.status, body: failure.body });
      assert.deepEqual(fixture.uploads.at(-1).files, [{ name: 'fixture.md', content: '# Upload fixture\n', type: 'text/markdown' }]);
    }
    fixture.behavior.uploadResponse = { failure: 'network' };
    assert.equal(await page.evaluate(async () => {
      const form = new FormData(); form.append('files', new File(['# Retry explicitly'], 'lost.md'));
      try { await fetch('/api/tickets/upload', { method: 'POST', headers: { 'X-Kontora-Confirm': 'upload-tickets' }, body: form }); return 'unexpected success'; }
      catch { return 'network failure'; }
    }), 'network failure');
    assert.equal(fixture.uploads.length, 5); assert.equal(fixture.mutations.length, 0);
    fixture.behavior.stylesheetFailures = 1;
    for (const expected of ['error', 'load']) {
      assert.equal(await page.evaluate(() => new Promise(resolve => {
        const link = document.createElement('link'); link.rel = 'stylesheet'; link.href = '/vendor/xterm@6.0.0/xterm.css';
        link.onload = () => { link.remove(); resolve('load'); }; link.onerror = () => { link.remove(); resolve('error'); };
        document.head.append(link);
      })), expected);
    }
    assert.equal(fixture.stylesheetRequests.length, 2);
  });
});

test('audit32-fixture populated Stats and exact raw run datasets', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    for (const [range, days, unit] of [['1d', 1, 'hour'], ['1w', 7, 'day'], ['30d', 35, 'week'], ['90d', 98, 'week'], ['all', 182, 'week']]) {
      const payload = await page.evaluate(range => fetch('/api/stats?range=' + range).then(r => r.json()), range);
      assert.equal(payload.days.length, days); assert.equal(payload.window.unit, unit);
      assert.equal(payload.buckets.length, payload.window.buckets);
      assert.ok(payload.buckets.some(b => b.done > 0 && b.tokens_in > 0));
      assert.ok(payload.stages.length && payload.agents.length && payload.projects.length);
      assert.equal(payload.totals.tokens_in, payload.buckets.reduce((n, b) => n + b.tokens_in, 0));
      assert.equal(payload.totals.runs, payload.days.reduce((n, d) => n + d.runs, 0));
    }
    const raw = async path => page.evaluate(path => fetch(path).then(async r => ({ status: r.status, value: await r.json() })), path);
    const first = await raw('/api/tickets/kon-done/logs?stage=code&run=0');
    const second = await raw('/api/tickets/kon-done/logs?stage=code&run=1');
    const latest = await raw('/api/tickets/kon-done/logs?stage=code');
    const live = await raw('/api/tickets/kon-live/logs?stage=code&run=0');
    assert.notEqual(first.value.content, second.value.content);
    assert.equal(latest.value.content, second.value.content);
    assert.notEqual(live.value.content, second.value.content);
    assert.equal((await raw('/api/tickets/kon-done/logs?stage=code&run=8')).status, 404);
    fixture.behavior.rawFailures.set('kon-done/code/0', { status: 409, error: 'Recorded bytes are stale' });
    assert.equal((await raw('/api/tickets/kon-done/logs?stage=code&run=0')).status, 409);
  }, { populatedStats: true, distinctRaw: true });
});

test('Raw reserves a popup while the selected log request is pending', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-done');
    await detailPanel(page, 'Activity');
    await runRow(page, 'code#0').click(); // the failed first run
    const held = fixture.holdRead('/api/tickets/kon-done/logs');
    try {
      const pendingPopup = page.waitForEvent('popup');
      await page.getByRole('button', { name: /raw/i }).filter({ visible: true }).click();
      await held.started;
      const popup = await pendingPopup;
      assert.equal(popup.url(), 'about:blank');
      assert.equal(await popup.evaluate(() => window.opener), null);
      held.release();
      await popup.waitForURL('blob:**');
      await expect(popup.locator('body')).toHaveText(fixture.rawOutputs.get('kon-done/code/0'));
      await popup.close();
    } finally { held.release(); }
  }, { distinctRaw: true });
});

test('audit32-export selected Raw bytes and separately requested latest stage', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await page.evaluate(() => {
      window.rawExports = [];
      URL.createObjectURL = blob => { window.rawExports.push(blob.text()); return 'blob:raw-export'; };
      window.open = () => ({ opener: null, closed: false, location: { replace() {} }, close() { this.closed = true; } });
    });
    await openTicket(page, 'kon-done');
    await detailPanel(page, 'Activity');
    await runRow(page, 'code#0').click(); // the failed first run
    const raw = page.getByRole('button', { name: /raw/i }).filter({ visible: true });
    await raw.click();
    await expect.poll(() => page.evaluate(() => Promise.all(window.rawExports))).toEqual([fixture.rawOutputs.get('kon-done/code/0')]);
    const latest = page.getByRole('button', { name: 'Export latest stage log' });
    fixture.behavior.rawFailures.set('kon-done/code/0', { status: 503, error: 'Temporary failure' });
    await raw.click();
    await expect(page.getByText("Couldn't load the selected run's raw log. Try Raw again.").filter({ visible: true })).toBeVisible();
    await expect(latest).toBeHidden();
    fixture.behavior.rawFailures.set('kon-done/code/0', { status: 404, error: 'Exact output unavailable' });
    await raw.click();
    await expect(page.getByText('Exact output is unavailable for the selected run.').filter({ visible: true })).toBeVisible();
    await latest.click();
    await expect.poll(() => page.evaluate(() => Promise.all(window.rawExports))).toEqual([
      fixture.rawOutputs.get('kon-done/code/0'), fixture.rawOutputs.get('kon-done/code/1'),
    ]);
    assert.deepEqual(fixture.artifactReads.filter(read => read.raw).at(-1),
      { id: 'kon-done', stage: 'code', run: 1, raw: true, stageOnly: true });
  }, { distinctRaw: true });
});

test('audit32-recovery terminal stylesheet retries', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-live');
    await page.getByRole('button', { name: 'retry connection', exact: true }).click();
    await expect.poll(() => fixture.stylesheetRequests.length).toBe(2);
    await expect.poll(() => fixture.sockets.length).toBeGreaterThan(0);
  }, { stylesheetFailures: 1 });
});

for (const { name, response, message, files } of [
  {
    name: 'failure keeps HTTP status',
    response: { status: 502, contentType: 'text/plain', body: 'Bad gateway' },
    message: 'Upload failed (HTTP 502)',
    files: ['broken.md'],
  },
  {
    name: 'partial success identifies created tickets and failed files',
    response: { status: 201, contentType: 'application/json', body: JSON.stringify({
      tickets: [{ id: 'kon-imported' }], errors: [{ file: 'broken.md', error: 'Invalid title' }],
    }) },
    message: 'Created tickets: kon-imported. Upload errors: broken.md: Invalid title',
    files: ['good.md', 'broken.md'],
  },
]) test(`audit32-recovery upload ${name}`, async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await page.locator('input[type=file]').setInputFiles(files.map(name => ({
      name, mimeType: 'text/markdown', buffer: Buffer.from('# Ticket'),
    })));
    await expect(page.getByText(message, { exact: true })).toBeVisible();
    assert.deepEqual(fixture.uploads.map(upload => upload.files.map(file => file.name)), [files]);
  }, { uploadResponse: response });
});

test('review-dialog trusted Tab during palette composition stays on the query', { skip: engine !== 'chromium' }, async t => {
  await withPage(t, 1280, 'light', async page => {
    await page.keyboard.press('ControlOrMeta+k');
    const input = page.getByRole('combobox', { name: 'Command palette input' });
    await expect(input).toBeFocused();
    const cdp = await page.context().newCDPSession(page);
    try {
      await cdp.send('Input.imeSetComposition', { text: 'kon-done', selectionStart: 8, selectionEnd: 8 });
      const selected = page.getByRole('option', { selected: true });
      await expect(selected).toHaveAttribute('id', 'palette-row-ticket:kon-done');
      await input.evaluate(el => el.addEventListener('keydown', event => {
        el.dataset.tabDuringComposition = String(event.key === 'Tab' && event.isTrusted && event.isComposing);
      }, { once: true }));
      await page.keyboard.press('Tab');
      await expect(input).toHaveAttribute('data-tab-during-composition', 'true');
      await expect(input).toBeFocused();
      await expect(selected).toHaveAttribute('id', 'palette-row-ticket:kon-done');
      await cdp.send('Input.imeSetComposition', { text: '', selectionStart: 0, selectionEnd: 0 });
      await input.fill('kon-done');
      await expect(selected).toHaveAttribute('id', 'palette-row-ticket:kon-done');
      await page.keyboard.press('Tab');
      await expect(input).toHaveAttribute('placeholder', 'Action for kon-done…');
      await expect(input).toBeFocused();
    } finally { await cdp.detach(); }
  });
});

test('command palette resolves a ticket outside the loaded board window', async t => {
  const records = Array.from({ length: 105 }, (_, i) => ticket(`kon-palette-${i}`, `Draft ${String(i).padStart(3, '0')}`));
  const target = records.at(-1);
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await expect(page.locator('#col-open .kt-card').first()).toBeVisible();
    await expect(page.locator(`[data-ticket-id="${target.id}"]`)).toHaveCount(0);
    await page.keyboard.press('ControlOrMeta+k');
    const input = page.getByRole('combobox', { name: 'Command palette input' });
    await input.fill(target.id);
    await expect(page.getByRole('option', { selected: true })).toHaveAttribute('id', `palette-row-ticket:${target.id}`);
    assert.ok(fixture.ticketLookups.some(q => q.mode === 'search' && q.scope === 'all' && q.query === target.id));
    await input.press('Enter');
    await expect(page).toHaveURL(new RegExp(`#/t/${target.id}$`));
    assert.deepEqual(fixture.mutations, []);
  }, { onlyRecords: true, records });
});

test('review-dialog keyboard palette ticket retires the card menu before Escape', async t => {
  await withPage(t, 1280, 'light', async page => {
    const kebab = page.locator('[data-ticket-id="kon-draft"] .card-menu-btn');
    await kebab.press('Enter');
    await expect(kebab).toHaveAttribute('aria-expanded', 'true');
    await page.keyboard.press('ControlOrMeta+k');
    const input = page.getByRole('combobox', { name: 'Command palette input' });
    await expect(input).toBeFocused();
    await input.fill('kon-done');
    await expect(page.getByRole('option', { selected: true })).toHaveAttribute('id', 'palette-row-ticket:kon-done');
    await page.keyboard.press('Enter');
    await page.waitForURL('**/#/t/kon-done');
    await ready(page);
    await page.keyboard.press('Escape');
    await page.waitForURL('**/#/');
    await expect(kebab).toHaveAttribute('aria-expanded', 'false');
  });
});

test('review-dialog canceling palette navigation from dirty Settings restores the edited field', async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/settings/general');
    const worker = page.locator('#gen-max_concurrent_agents');
    await worker.fill('5');
    await expect(worker).toBeFocused();
    await page.keyboard.press('ControlOrMeta+k');
    const input = page.getByRole('combobox', { name: 'Command palette input' });
    await expect(input).toBeFocused();
    await input.fill('archive');
    await expect(page.getByRole('option', { selected: true })).toHaveAttribute('id', 'palette-row-nav-archive');
    await page.keyboard.press('Enter');
    const guard = page.getByRole('dialog', { name: 'Leave settings?' });
    const keepEditing = guard.getByRole('button', { name: 'keep editing', exact: true });
    await expect(keepEditing).toBeFocused();
    await keepEditing.press('Enter');
    await expect(guard).toBeHidden();
    await expect(worker).toBeFocused();
    await expect(worker).toHaveValue('5');
    assert.equal(new URL(page.url()).hash, '#/settings/general');
    assert.deepEqual(settingsWrites(fixture), []);
  });
});

for (const [action, title] of [['Archive…', 'Archive kon-done?'], ['Delete ticket…', 'Delete ticket']]) {
  test(`review-dialog canceling desktop ${title} returns focus to More Actions`, async t => {
    await withPage(t, 1280, 'light', async (page, fixture) => {
      await openTicket(page, 'kon-done');
      const trigger = page.getByRole('banner').getByRole('button', { name: 'More actions', exact: true });
      await trigger.press('Enter');
      const item = page.getByRole('menu').getByRole('menuitem', { name: action, exact: true });
      await item.press('Enter');
      const cancel = page.getByRole('dialog', { name: title, exact: true }).getByRole('button', { name: /^cancel$/i });
      await expect(cancel).toBeFocused();
      await cancel.press('Enter');
      await expect(trigger).toHaveAttribute('aria-expanded', 'false');
      await expect(trigger).toBeFocused();
      assert.deepEqual(fixture.mutations, []);
    });
  });
}

async function dispatchTicketFileDrag(page, events, name) {
  return page.evaluate(({ events, name }) => {
    const dataTransfer = new DataTransfer();
    dataTransfer.items.add(new File(['# Ticket'], name, { type: 'text/markdown' }));
    return events.map(type => {
      const target = document.elementFromPoint(innerWidth / 2, innerHeight / 2);
      return !target.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer }));
    });
  }, { events, name });
}

for (const layer of ['init', 'delete']) test(`review-dialog body file drop is blocked over ${layer} and works after closing`, async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    const overlay = page.getByText('Drop .md files here', { exact: true });
    const kebab = page.locator('[data-ticket-id="kon-draft"] .card-menu-btn');
    if (layer === 'init') {
      await kebab.click();
      const setUp = page.locator('[data-ticket-id="kon-draft"] .card-menu').getByRole('button', { name: 'Set up and run…', exact: true });
      await expect(setUp).toBeVisible();
      // A drag that was already showing the overlay cannot survive the dialog opening.
      await dispatchTicketFileDrag(page, ['dragenter'], 'blocked.md');
      await expect(overlay).toBeVisible();
      await setUp.press('Enter');
    } else {
      await openTicket(page, 'kon-draft');
      await page.getByRole('banner').getByRole('button', { name: 'More actions', exact: true }).click();
      await page.getByRole('menu').getByRole('menuitem', { name: 'Delete ticket…', exact: true }).click();
    }
    const dialog = page.locator(`[data-dialog-layer="${layer}"] [role="dialog"]`);
    await expect(dialog).toBeVisible();
    await expect(overlay).toBeHidden();
    assert.deepEqual(await dispatchTicketFileDrag(page, ['dragenter', 'dragover', 'drop'], 'blocked.md'), [true, true, true]);
    await expect(overlay).toBeHidden();
    await expect(dialog).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(overlay).toBeHidden();
    await dispatchTicketFileDrag(page, ['dragenter'], 'allowed.md');
    await expect(overlay).toBeVisible();
    await dispatchTicketFileDrag(page, ['dragover', 'drop'], 'allowed.md');
    await expect(overlay).toBeHidden();
    await expect.poll(() => fixture.uploads.flatMap(u => u.files.map(f => f.name))).toEqual(['allowed.md']);
    assert.deepEqual(fixture.mutations, []);
  }, { ticket: { kontora: false }, uploadResponse: { status: 200, contentType: 'application/json', body: '{"tickets":[],"errors":[]}' } });
});

test('review-dialog mobile note deletion returns focus to the visible detail Back control', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await detailPanel(page, 'Notes');
    const notes = audit32Notes(page);
    await model(page, 'noteDraft').fill('This note will be removed.');
    await notes.getByRole('button', { name: 'Add note', exact: true }).click();
    await expect(notes.getByText('This note will be removed.', { exact: true })).toBeVisible();
    const remove = notes.getByRole('button', { name: 'Delete', exact: true });
    await remove.press('Enter');
    const dialog = page.getByRole('dialog', { name: 'Delete note', exact: true });
    await expect(dialog).toBeVisible();
    await dialog.getByRole('button', { name: 'Delete note', exact: true }).click();
    await expect(dialog).toBeHidden();
    await expect(remove).toHaveCount(0);
    const detail = page.locator('.mobile-detail');
    await expect(detail.getByRole('button', { name: 'Back', exact: true })).toBeFocused();
    assert.deepEqual(fixture.records.get('primary/kon-draft').notes, []);
  }, { config: { author: 'Browser author' }, hasTouch: true });
});

test('short landscape touch navigation keeps the desktop mount at 1100px', async t => {
  await withPage(t, 1100, 'dark', async page => {
    await page.setViewportSize({ width: 1100, height: 390 });
    const header = page.locator('.desktop-header');
    await expect(header).toBeVisible();
    await expect(page.locator('.mobile-bottom-nav')).toHaveCount(0);
    assert.ok((await header.boundingBox()).height < 100);
    const toggle = header.getByRole('button', { name: 'Show sidebar' });
    if (await toggle.isVisible()) await toggle.tap();
    const settings = page.locator('main').getByRole('button', { name: /^settings$/i }).first();
    await settings.tap();
    await expect(page.locator('#settings-view')).toBeVisible();
    await expect(header.getByRole('button', { name: 'New ticket' })).toBeHidden();
  }, { hasTouch: true });
});

test('phone sign-in remains hittable in the visual viewport', async t => {
  await withPage(t, 390, 'dark', async page => {
    const dialog = page.getByRole('dialog', { name: 'Enter access token' });
    const token = dialog.locator('input');
    await token.fill('fixture-token');
    await visualViewport(page, 230, 8);
    const submit = dialog.getByRole('button', { name: 'sign in' });
    await expect.poll(async () => submit.evaluate(el => {
      const r = el.getBoundingClientRect();
      return r.bottom <= 238 && el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    })).toBe(true);
    await page.keyboard.press('Tab');
    await expect(submit).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(token).toBeFocused();
    await submit.tap();
    await expect(dialog).toBeHidden();
  }, { hasTouch: true, authRequired: true });
});

const pocketIDDialog = page => page.getByRole('dialog', { name: 'Sign in to Kontora', exact: true });
const pocketIDSignIn = page => pocketIDDialog(page).getByRole('link', { name: 'Sign in with Pocket ID', exact: true });
const pocketIDSignOut = page => page.getByRole('button', { name: 'Sign out', exact: true });

async function withPocketIDBoard(t, width, run, { signedIn = false, ...options } = {}) {
  const server = await servePocketIDFixture(fixtureEnvironment, { signedIn });
  try {
    await withPage(t, width, 'dark', (page, fixture) => run(page, fixture, server),
      { hasTouch: width < 768, ...options, environment: server.environment, pocketID: server.pocketID });
  } finally { await server.close(); }
}

test('Pocket ID gates the phone board and navigates to the native sign-in route', async t => {
  await withPocketIDBoard(t, 390, async (page, fixture, server) => {
    const signIn = pocketIDSignIn(page);
    await expect(signIn).toBeFocused();
    await expect(pocketIDDialog(page).locator('input[type="password"]')).toHaveCount(0);
    await expect(page.getByText('That token was rejected.', { exact: false })).toHaveCount(0);
    await page.keyboard.press('Escape');
    await expect(pocketIDDialog(page)).toBeVisible();
    await expect(signIn).toHaveAttribute('href', '/auth/pocket-id/start');
    await signIn.tap();
    await expect(page).toHaveURL(server.environment.base + '/');
    await ready(page);
    await expect(pocketIDDialog(page)).toBeHidden();
    await expect(phoneRow(page, 'kon-draft')).toBeVisible();
    assert.deepEqual(server.pocketID.requests.map(({ method, path }) => [method, path]), [['GET', '/auth/pocket-id/start']]);
    assert.deepEqual(fixture.authNavigations, []);
  }, { search: '?token=fixture-token' });
});

test('Pocket ID checks config after a dropped stream and only gates on confirmed expiry', async t => {
  await withPocketIDBoard(t, 1280, async (page, fixture) => {
    await expect(pocketIDSignOut(page)).toBeVisible();
    await page.clock.install();
    const streamCount = () => fixture.requests.filter(request => request === 'GET /api/events').length;
    const disconnect = () => page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events' && !s.closed).onerror());
    const initialStreams = streamCount();
    const transient = fixture.holdRead('/api/config');
    const dropped = disconnect();
    await transient.started;
    await expect(pocketIDDialog(page)).toBeHidden();
    transient.release({ failure: 'http' });
    await dropped;
    await page.clock.runFor(3100);
    await expect.poll(streamCount).toBe(initialStreams + 1);
    await page.waitForFunction(() => {
      const app = Alpine.$data(document.body);
      return app.daemonConnected && !app.ticketsRefreshing && !app.boardQueryDirty;
    });
    await expect(pocketIDDialog(page)).toBeHidden();

    // Return 401 only for the probe so background reads cannot trigger sign-in first.
    fixture.holdRead('/api/config').release({ status: 401 });
    await Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === '/api/config' && response.status() === 401),
      disconnect(),
    ]);
    await expect(pocketIDSignIn(page)).toBeFocused();
    await expect(pocketIDSignOut(page)).toBeHidden();
    await page.clock.runFor(3100);
    assert.equal(streamCount(), initialStreams + 1, 'No reconnect after a confirmed 401');
  }, { signedIn: true });
});

test('Pocket ID gates ticket creation on a write 401 while the board stream is open', async t => {
  await withPocketIDBoard(t, 390, async (page, fixture, server) => {
    await routeTo(page, '#/new');
    const title = model(page, 'createForm.title');
    await title.fill('Draft after session expiry');
    await (await openNewPath(page)).fill('/fixtures/repository');
    const streamClosed = () => page.evaluate(() => window.__fixtureSSE.findLast(s => s.url === '/api/events').closed);
    assert.equal(await streamClosed(), false);
    server.pocketID.signedIn = false;
    await page.getByRole('button', { name: 'Save draft', exact: true }).click();
    await expect(pocketIDSignIn(page)).toBeFocused();
    assert.equal(server.pocketID.rejectedAPI[0], 'POST /api/tickets');
    assert.equal(await streamClosed(), true);
    assert.deepEqual(fixture.mutations, []);
    await expect(title).toHaveValue('Draft after session expiry');
  }, { signedIn: true });
});

for (const width of [390, 1280]) {
  test(`Pocket ID signs out with a same-origin POST and stays on the page at ${width}px`, async t => {
    await withPocketIDBoard(t, width, async (page, _fixture, server) => {
      if (width < 768) await phoneDestination(page, 'More').tap();
      const signOut = pocketIDSignOut(page);
      await expect(signOut).toBeVisible();
      const { pocketID, environment: { base: origin } } = server;
      if (width >= 768) {
        pocketID.logoutStatus = 503;
        await signOut.click();
        await expect(page.getByText('Could not sign out. Try again.', { exact: true })).toBeVisible();
        await expect(signOut).toBeEnabled();
        await expect(pocketIDDialog(page)).toBeHidden();
        pocketID.logoutStatus = 204;
      }
      const loadedAt = await page.evaluate(() => performance.timeOrigin);
      await signOut.click();
      await expect(pocketIDSignIn(page)).toBeFocused();
      assert.equal(await page.evaluate(() => performance.timeOrigin), loadedAt);
      assert.equal(pocketID.signedIn, false);
      assert.deepEqual(pocketID.requests, Array.from({ length: width < 768 ? 1 : 2 }, () => ({ method: 'POST', path: '/auth/pocket-id/logout', origin })));
    }, { signedIn: true });
  });
}

for (const save of [false, true]) {
  test(`Pocket ID waits for Settings to ${save ? 'save' : 'discard'} edits before sign-out`, async t => {
    await withPocketIDBoard(t, 1280, async (page, fixture, { pocketID }) => {
      await routeTo(page, '#/settings/general');
      const limit = page.locator('#gen-max_concurrent_agents');
      await limit.fill('5');
      const signOut = pocketIDSignOut(page);
      const guard = page.getByRole('dialog', { name: 'Leave settings?' });
      await signOut.click();
      await expect(guard).toBeVisible();
      assert.deepEqual(pocketID.requests, []);
      await guard.getByRole('button', { name: 'keep editing', exact: true }).click();
      await expect(signOut).toBeEnabled();
      await expect(limit).toHaveValue('5');
      await expect(pocketIDDialog(page)).toBeHidden();
      assert.equal(pocketID.signedIn, true);

      await signOut.click();
      if (save) {
        const saveButton = guard.getByRole('button', { name: 'save & leave', exact: true });
        let release;
        fixture.behavior.saveWait = new Promise(resolve => { release = resolve; });
        try {
          const writing = page.waitForRequest(request => request.method() === 'PUT' && new URL(request.url()).pathname === '/api/config/raw');
          await saveButton.click();
          await writing;
          assert.deepEqual(pocketID.requests, [], 'Wait for the Settings save to finish');
        } finally { release(); }
      } else {
        await guard.getByRole('button', { name: 'discard changes', exact: true }).click();
      }
      await expect(pocketIDSignIn(page)).toBeFocused();
      await expect(page).toHaveURL(/#\/settings\/general$/);
      assert.equal(pocketID.signedIn, false);
      assert.equal(pocketID.requests.length, 1);
      assert.equal(settingsWrites(fixture).length, save ? 1 : 0);
    }, { signedIn: true, rawConfig: settingsRaw });
  });
}

test('Pocket ID asks before discarding automation edits to sign out', async t => {
  await withPocketIDBoard(t, 1280, async (page, _fixture, { pocketID }) => {
    await routeTo(page, '#/automations/new');
    const prompt = model(page, 'automationsDraft.prompt');
    await prompt.fill('Unsaved automation prompt');
    const signOut = pocketIDSignOut(page);
    for (const accept of [false, true]) {
      const confirmation = page.waitForEvent('dialog');
      const signingOut = signOut.click();
      const dialog = await confirmation;
      try {
        assert.equal(dialog.type(), 'confirm');
        assert.equal(dialog.message(), 'Discard unsaved automation changes?');
        assert.deepEqual(pocketID.requests, []);
      } finally {
        if (accept) await dialog.accept();
        else await dialog.dismiss();
        await signingOut;
      }
      if (!accept) {
        await expect(prompt).toHaveValue('Unsaved automation prompt');
        await expect(signOut).toBeEnabled();
        assert.equal(pocketID.signedIn, true);
      }
    }
    await expect(pocketIDSignIn(page)).toBeFocused();
    assert.equal(pocketID.signedIn, false);
    assert.equal(pocketID.requests.length, 1);
  }, { signedIn: true });
});

test('Pocket ID Settings separates browser sessions from the optional loopback token', async t => {
  const rawConfig = settingsRaw.replace('  token: never-search-web-token\n', '');
  await withPocketIDBoard(t, 390, async page => {
    await routeTo(page, '#/settings/web');
    const view = settingsView(page);
    await view.getByRole('radio', { name: 'All interfaces', exact: true }).check();
    const policy = view.getByRole('heading', { name: 'Pocket ID session required', exact: true });
    const auth = view.getByRole('region', { name: 'Authentication', exact: true });
    const token = auth.getByLabel('Loopback bearer token', { exact: true });
    await expect(policy).toBeVisible();
    await expect(view.getByText('Verify a daemon token first', { exact: true })).toBeHidden();
    await expect(view.getByRole('button', { name: 'Copy direct listener URL' })).toBeHidden();
    await expect(token).toHaveValue('');
    await expect(auth).toContainText('The daemon bearer token is optional and only works over loopback.');
    await token.fill('fixture-loopback-token');
    await expect(policy).toBeVisible();
    await expect(auth.getByText('YAML token set', { exact: true })).toBeVisible();
    await settingsButton(page, 'Discard').click();
  }, { signedIn: true, rawConfig });
});

test('audit32-dialog short Archive traps focus and returns to the card kebab', async t => {
  await withPage(t, 1280, 'light', async page => {
    await page.setViewportSize({ width: 1280, height: 293 });
    const kebab = page.locator('[data-ticket-id="kon-done"] .card-menu-btn');
    await kebab.focus();
    await kebab.press('Enter');
    const archive = page.locator('[data-ticket-id="kon-done"] .card-menu [data-act="archive"]');
    await archive.click();
    const dialog = page.getByRole('dialog', { name: 'Archive kon-done?', exact: true });
    await expect(dialog).toBeVisible();
    const cancel = dialog.getByRole('button', { name: 'Cancel', exact: true });
    const confirm = dialog.getByRole('button', { name: 'Archive', exact: true });
    await expect(cancel).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(confirm).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(dialog.locator('textarea')).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(confirm).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(kebab).toBeFocused();
  });
});

test('Archive compact rows sort and open without panning', async t => {
  await withPage(t, 320, 'dark', async (page, fixture) => {
    for (const record of [
      ticket('kon-zulu', 'Zulu ticket', { status: 'cancelled', archived_at: '2026-11-01T00:00:00Z' }),
      ticket('kon-archived', 'Archived fixture', { status: 'done', path: '/fixtures/unconfigured-repo', archived_at: '2026-10-01T00:00:00Z' }),
      ticket('kon-bravo', 'Bravo ticket', { status: 'done', archived_at: '2026-09-01T00:00:00Z' }),
    ]) fixture.records.set(`primary/${record.id}`, record);
    await routeTo(page, '#/archive');
    const track = page.getByRole('region', { name: 'Archived tickets', exact: true });
    const titles = page.locator('#archive-view [data-archive-mobile-open]');
    const order = () => titles.evaluateAll(nodes => nodes.map(node => node.title));
    await expect.poll(order).toEqual(['Zulu ticket', 'Archived fixture', 'Bravo ticket']);
    await expect(track.getByRole('heading')).toHaveText(['November 2026', 'October 2026', 'September 2026']);
    await expect(track.getByTitle('Archived fixture', { exact: true }).getByText('unconfigured-repo', { exact: true })).toBeVisible();
    await expect(page.getByText('3 tickets · Newest first', { exact: true })).toBeVisible();
    const filters = page.getByRole('group', { name: 'Archive filters', exact: true });
    assert.ok(await filters.evaluate(el => el.scrollWidth > el.clientWidth), 'Only the filter chips scroll sideways');
    await expectFitsInline(track);
    const sort = page.getByRole('button', { name: 'Sort archive', exact: true });
    const picker = page.getByRole('dialog', { name: 'Sort archive', exact: true });
    const close = picker.getByRole('button', { name: 'Close', exact: true });
    await sort.tap();
    await expect(close).toBeFocused();
    await expect(page.locator('#main-content')).toHaveJSProperty('inert', true);
    await page.keyboard.press('Shift+Tab');
    await expect(picker.getByRole('button', { name: 'Descending. Switch to ascending', exact: true })).toBeFocused();
    assert.deepEqual(await picker.getByRole('group').locator('button').allTextContents(), ['ID', 'Title', 'Project', 'Status', 'Wall time', 'Archive date', 'Descending ↓']);
    await picker.getByRole('button', { name: 'Title', exact: true }).tap();
    await expect.poll(order).toEqual(['Archived fixture', 'Bravo ticket', 'Zulu ticket']);
    await picker.getByRole('button', { name: 'Ascending. Switch to descending', exact: true }).tap();
    await expect.poll(order).toEqual(['Zulu ticket', 'Bravo ticket', 'Archived fixture']);
    await picker.getByRole('button', { name: 'Descending. Switch to ascending', exact: true }).tap();
    await page.keyboard.press('Escape');
    await expect(sort).toBeFocused();
    await expect(picker).toBeHidden();
    const status = page.getByRole('button', { name: 'Status', exact: true });
    await status.tap();
    await page.getByRole('dialog', { name: 'Status', exact: true }).getByRole('button', { name: 'Done', exact: true }).tap();
    await expect(page.getByRole('button', { name: 'Status: Done', exact: true })).toHaveClass('is-active');
    await expect.poll(order).toEqual(['Archived fixture', 'Bravo ticket']);
    const opener = track.getByTitle('Archived fixture', { exact: true });
    await inViewport(opener);
    await opener.tap();
    await page.waitForURL('**/#/archive/t/kon-archived');
    const detail = page.locator('.archive-detail');
    const back = detail.getByRole('button', { name: 'Back to archive' });
    const restore = detail.getByRole('button', { name: 'Restore', exact: true });
    await inViewport(back);
    await inViewport(restore);
    await restore.click({ trial: true });
    const output = detail.getByRole('button', { name: 'Output', exact: true });
    await output.tap();
    await expect(output).toHaveAttribute('aria-pressed', 'true');
    await expectFitsInline(detail);
    await back.tap();
    await page.waitForURL('**/#/archive');
    await expect(opener).toBeFocused();
    await page.getByRole('searchbox', { name: 'Search archive' }).fill('agent:missing agent:missing');
    await expect(page.getByRole('button', { name: /agent:missing/ })).toHaveCount(1);
    await expect(page.getByText('Nothing archived matches')).toBeVisible();
    await page.getByRole('button', { name: 'Reset filters', exact: true }).tap();
    await expect(titles).toHaveCount(3);
    await expect(page.getByText('3 tickets · Title ↑', { exact: true })).toBeVisible();
    await noPageOverflow(page);
  }, { hasTouch: true, height: 568 });
});

// Chromium can send native touch input. WebKit lacks a CDP touch session; it
// exercises the same pointer handlers with synthetic touch pointers instead.
async function managementTouch(page, opener, kind) {
  await opener.scrollIntoViewIfNeeded();
  const box = await opener.boundingBox();
  const y = Math.round(box.y + box.height / 2), start = Math.round(box.x + box.width * 0.75);
  if (engine === 'chromium') {
    const session = await page.context().newCDPSession(page);
    const input = (type, x) => session.send('Input.dispatchTouchEvent', { type, touchPoints: x == null ? [] : [{ x, y }] });
    try {
      await input('touchStart', start);
      if (kind === 'hold') await page.waitForTimeout(600);
      else for (const offset of [16, 32, 64, 90]) await input('touchMove', start - offset);
      await input('touchEnd');
    } finally { await session.detach(); }
  } else {
    // Opening the sheet makes the row inert before the gesture ends.
    const target = await opener.elementHandle();
    const input = (type, x) => target.dispatchEvent(type, { pointerType: 'touch', pointerId: 1, isPrimary: true, button: 0, clientX: x, clientY: y });
    try {
      await input('pointerdown', start);
      if (kind === 'hold') await page.waitForTimeout(600);
      else await input('pointermove', start - 90);
      await input('pointerup', kind === 'hold' ? start : start - 90);
      await target.dispatchEvent('click', { detail: 1 });
    } finally { await target.dispose(); }
  }
}

test('Mobile Archive gestures offer Copy ID and Restore without opening the ticket', async t => {
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await page.evaluate(() => {
      Object.defineProperty(navigator.clipboard, 'writeText', { value: async text => { window.copiedArchiveID = text; } });
    });
    const ticket = fixture.records.get('primary/kon-archived');
    let restores = 0;
    await page.route('**/api/tickets/kon-archived/restore', route => {
      assert.equal(route.request().method(), 'POST');
      restores++;
      const restored = { ...ticket, status: 'done', archived_at: null };
      fixture.records.set('primary/kon-archived', restored);
      return route.fulfill({ json: restored });
    });
    await routeTo(page, '#/archive');
    const opener = page.getByRole('region', { name: 'Archived tickets' }).getByTitle('Archived fixture', { exact: true });
    const picker = page.getByRole('dialog', { name: 'Actions for kon-archived', exact: true });
    await managementTouch(page, opener, 'hold');
    await expect(picker).toBeVisible();
    assert.equal(new URL(page.url()).hash, '#/archive');
    await picker.getByRole('button', { name: 'Copy ID', exact: true }).tap();
    await expect(picker).toBeHidden();
    assert.equal(await page.evaluate(() => window.copiedArchiveID), 'kon-archived');
    await expect(opener).toBeFocused();
    await managementTouch(page, opener, 'swipe');
    await expect(picker).toBeVisible();
    assert.equal(restores, 0, 'A gesture only reveals the action; it cannot restore on its own');
    // A Playwright tap immediately after the CDP swipe can miss the button in Chromium CI.
    await picker.getByRole('button', { name: 'Restore to board', exact: true }).click();
    await expect.poll(() => restores).toBe(1);
    await expect(opener).toHaveCount(0);
    await expect(page.getByRole('heading', { name: 'Archive', exact: true })).toBeFocused();
    assert.equal(new URL(page.url()).hash, '#/archive');
  }, { hasTouch: true, height: 844 });
});

test('Mobile Automations derives counts and next run and reveals Run now', async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    const now = Date.now();
    const original = fixture.definitions.get('auto-review');
    const next = new Date(now + 9 * 3600_000).toISOString();
    Object.assign(original, { next, last_run: { ...original.last_run, completed_at: new Date(now - 2 * 3600_000).toISOString() } });
    const rawCron = '0,30 5 * * 1,3,5';
    fixture.definitions.set('auto-other', { ...original, id: 'auto-other', name: 'Nightly dependency check', enabled: true,
      next: new Date(now + 18 * 3600_000).toISOString(), last_run: null, schedule: rawCron, schedule_human: rawCron });
    const view = page.getByRole('region', { name: 'Automations', exact: true });
    await routeTo(page, '#/automations/auto-review');
    const rail = view.locator('.automations-rail');
    await rail.locator('summary').click();
    await expect(rail.getByText('Last 30 days · estimated spend: $12.34', { exact: true })).toBeVisible();
    await routeTo(page, '#/automations');
    const list = view.getByRole('region', { name: 'Automation list', exact: true });
    const filters = view.getByRole('group', { name: 'Automation filter' });
    await expect(view.getByText(/^1 enabled · Next run in 18h/)).toBeVisible();
    await expect(filters.getByRole('button', { name: 'All 2' })).toHaveAttribute('aria-pressed', 'true');
    await filters.getByRole('button', { name: 'Enabled 1' }).tap();
    const openReview = list.getByRole('button', { name: 'Open Repository review', exact: true });
    const openOther = list.getByRole('button', { name: 'Open Nightly dependency check', exact: true });
    await expect(openReview).toHaveCount(0);
    await expect(openOther).toContainText('View schedule in details');
    await expect(openOther).not.toContainText(rawCron);
    await expect(openOther).toContainText('No runs yet');
    await filters.getByRole('button', { name: 'Paused 1' }).tap();
    await expect(openReview).toContainText('Every weekday at 09:00');
    await expect(openReview).toContainText(/Complete 2h.*ago/);
    await expect(openReview).not.toContainText(original.schedule);
    const search = view.getByRole('searchbox', { name: 'Search automations', exact: true });
    await search.fill('does not exist');
    await expect(list.getByText('No automation matches')).toBeVisible();
    await list.getByRole('button', { name: 'Clear filters', exact: true }).tap();
    const toggle = list.getByRole('switch', { name: 'Schedule for Repository review', exact: true });
    await expect(toggle).toHaveAttribute('aria-checked', 'false');
    await toggle.tap();
    await expect(toggle).toHaveAttribute('aria-checked', 'true');
    await expect(view.getByText(/^2 enabled · Next run in 9h/)).toBeVisible();
    await managementTouch(page, openReview, 'swipe');
    const run = list.getByRole('button', { name: 'Run now', exact: true });
    await expect(run).toBeVisible();
    assert.ok(!fixture.requests.includes('POST /api/automations/auto-review/run'), 'Swiping does not start the run');
    await run.click();
    await expect.poll(() => fixture.requests.filter(r => r === 'POST /api/automations/auto-review/run').length).toBe(1);
    await expect(openReview).toBeVisible();
    await noPageOverflow(page);
  }, { hasTouch: true, height: 844 });
});

test('short landscape Archive and Automations lists fit their panes', async t => {
  await withPage(t, 844, 'dark', async page => {
    await routeTo(page, '#/archive');
    const archive = page.getByRole('region', { name: 'Archived tickets', exact: true });
    await expect(archive.getByTitle('Archived fixture', { exact: true })).toBeVisible();
    if (await page.locator('.mobile-management-page').count()) {
      await page.getByRole('button', { name: 'Sort archive', exact: true }).tap();
      const picker = page.getByRole('dialog', { name: 'Sort archive', exact: true });
      await picker.getByRole('button', { name: 'Wall time', exact: true }).tap();
      await expect(picker.getByRole('button', { name: 'Wall time', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await picker.getByRole('button', { name: 'Close', exact: true }).tap();
    } else {
      const sort = page.getByRole('combobox', { name: 'Sort archive by' });
      await sort.selectOption('wall');
      await expect(sort).toHaveValue('wall');
      await sort.selectOption('archived');
    }
    await expectFitsInline(archive);
    await routeTo(page, '#/automations');
    const list = page.getByRole('region', { name: 'Automation list', exact: true });
    await expect(list.getByRole('button', { name: /Repository review/ }).first()).toBeVisible();
    await expectFitsInline(list);
    await noPageOverflow(page);
  }, { hasTouch: true, height: 390 });
});

test('Archive desktop headers share one case and show the full agent name', async t => {
  const record = ticket('kon-archived', 'Archived fixture', { status: 'done', archived_at: stamp, agent: 'fourteen-agent' });
  await withPage(t, 1440, 'light', async page => {
    await routeTo(page, '#/archive');
    const view = page.locator('#archive-view');
    await expect(view.getByRole('heading', { name: 'Archive', exact: true })).toBeVisible();
    const labels = view.locator('.archive-columns > *');
    await expect(labels).toHaveCount(9);
    assert.deepEqual(await labels.evaluateAll(cells => cells.map(cell => getComputedStyle(cell).textTransform)), Array(9).fill('uppercase'));
    const agent = view.locator('.archive-row-agent', { hasText: record.agent });
    await expect(agent).toHaveText(record.agent);
    await expectFitsInline(agent);
    await expectFitsInline(view.getByRole('region', { name: 'Archived tickets' }));
  }, { sidebar: true, height: 900, onlyRecords: true, records: [record] });
});

for (const width of [390, 900, 1440]) test(`Archive ticket panels stay read-only / ${width}px`, async t => {
  const record = ticket('kon-archived', 'Archived fixture', { status: 'done', archived_at: stamp,
    summary: 'Archived outcome', notes: [{ id: 'note-1', text: 'Recorded note', author: 'Reader', author_kind: 'human', at: stamp }],
    history: [
      { stage: 'plan', imported: true, invocation_id: 'imported-plan', run_outcome: 'complete' },
      { stage: 'plan', started_at: '2026-10-01T10:00:00Z', completed_at: '2026-10-01T10:04:02Z', run_outcome: 'complete', exit_code: 0 },
    ],
  });
  await withPage(t, width, 'light', async (page, fixture) => {
    const phone = width === 390;
    await page.evaluate(() => {
      Object.defineProperty(navigator.clipboard, 'writeText', { value: async text => { window.copiedArchiveID = text; } });
    });
    await routeTo(page, '#/archive/t/kon-archived');
    const detail = page.getByRole('region', { name: 'Archived ticket', exact: true });
    const heading = detail.getByRole('heading', { name: record.title, exact: true });
    await expect(heading).toHaveCount(1);
    await expect(heading).toBeVisible();
    await expect(detail.getByText('Fixture description.', { exact: true })).toBeVisible();
    await expect(detail.getByRole('heading', { name: 'Audit', exact: true })).toBeVisible();
    await expect(detail.getByText(/It's read-only here/)).toBeVisible();
    await expect(detail.getByRole('region', { name: 'Ticket stages', exact: true })).toContainText('4m 02s');
    if (!phone) {
      await detail.getByRole('button', { name: 'Summary', exact: true }).click();
      await expect(detail.getByText('Archived outcome', { exact: true })).toBeVisible();
    }
    await detail.getByRole('button', { name: 'Notes 1', exact: true }).click();
    await expect(detail.getByText('Recorded note', { exact: true })).toBeVisible();
    await expect(detail.getByRole('textbox', { name: 'Add a note' })).toBeHidden();
    await expect(detail.getByRole('button', { name: /^(Edit|Delete|Reply|React to this note)$/ })).toHaveCount(0);
    await detail.getByRole('button', { name: phone ? 'Output' : 'Activity 2', exact: true }).click();
    await expect(detail.getByText('Fixture activity revision 0', { exact: true })).toBeVisible();
    const runs = detail.getByRole('combobox', { name: 'Run', exact: true });
    await runs.selectOption('plan#0');
    await expect(detail.getByText('Invocation imported-plan', { exact: true })).toBeVisible();
    await page.evaluate(record => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
      .forEach(s => s.emit('ticket_updated', { ...record, status: 'archived', last_error: 'Fixture read update' })), record);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket?.last_error)).toBe('Fixture read update');
    await expect(runs).toHaveValue('plan#0');
    if (phone || width === 900) await detail.getByRole('button', { name: phone ? 'Changes' : 'Details', exact: true }).click();
    await expect(detail.getByText(/This ticket never had a branch/)).toBeVisible();
    await page.getByRole('button', { name: 'Copy ID', exact: true }).click();
    assert.equal(await page.evaluate(() => window.copiedArchiveID), record.id);
    const restore = page.getByRole('button', { name: phone ? 'Restore' : 'Restore to board', exact: true });
    await expect(restore).toBeInViewport();
    await expectFitsInline(detail);
    assert.deepEqual(fixture.mutations, []);
    if (phone) {
      let restores = 0;
      await page.route('**/api/tickets/kon-archived/restore', route => {
        assert.equal(route.request().method(), 'POST');
        restores++;
        const restored = { ...record, archived_at: null };
        fixture.records.set('primary/kon-archived', restored);
        return route.fulfill({ json: restored });
      });
      await restore.click();
      await expect.poll(() => restores).toBe(1);
      await expect(page).toHaveURL(/#\/archive$/);
      await expect(page.getByRole('heading', { name: 'Archive', exact: true })).toBeFocused();
    }
  }, { sidebar: true, height: 844, records: [record] });
});

test('Archive wider panes retain sortable table columns and local panning', async t => {
  await withPage(t, 1280, 'dark', async page => {
    await routeTo(page, '#/archive');
    const track = page.getByRole('region', { name: 'Archived tickets', exact: true });
    await expect(track.getByTitle('Archived fixture', { exact: true })).toBeVisible();
    const title = track.getByRole('button', { name: 'Title', exact: true });
    await title.click();
    await expect(title).toHaveText('Title▲');
    const direction = page.getByRole('button', { name: 'Title Ascending. Switch to descending', exact: true });
    await direction.click();
    await expect(page.getByRole('button', { name: 'Title Descending. Switch to ascending', exact: true })).toBeVisible();
    await track.hover();
    await page.mouse.wheel(900, 0);
    await expect.poll(() => track.evaluate(el => el.scrollLeft)).toBeGreaterThan(0);
    await inViewport(track.getByRole('button', { name: 'Restore to the board' }));
    await noPageOverflow(page);
  }, { sidebar: true });
});

async function expectFitsInline(locator) {
  await expect.poll(() => locator.evaluate(el => el.scrollWidth - el.clientWidth),
    { message: 'Primary content must fit without horizontal panning' }).toBeLessThanOrEqual(1);
}

test('Mobile Stats lays out its actual KPIs and first fourteen heatmap weeks', async t => {
  await withPage(t, 390, 'light', async page => {
    await routeTo(page, '#/stats');
    const stats = page.locator('#stats-view');
    await expect(stats.getByRole('heading', { name: 'Stats' })).toHaveCSS('font-size', '34px');
    await expect(stats.locator('.mobile-stats-header p')).toHaveText(/^Last 14 weeks · updated \d\d:\d\d$/);
    const cards = stats.locator('.stats-kpi');
    await expect(cards).toHaveCount(6);
    await expect(cards.nth(0).locator('.stats-kpi-value')).toContainText(String(populatedStats().totals.shipped));
    await expect(cards.nth(2).locator('.stats-kpi-delta')).toHaveText('−1m vs prev');
    await expect(cards.nth(4).locator('.stats-kpi-delta')).toHaveText('+12% vs prev');
    const heat = stats.getByRole('region', { name: 'Stage runs heatmap' });
    await expect(heat.getByRole('button')).toHaveCount(populatedStats().days.length);
    const geometry = await heat.evaluate(el => {
      const grid = el.getBoundingClientRect();
      const last = el.querySelectorAll('.stats-heat-week')[13].getBoundingClientRect();
      return { width: last.width, height: last.height, space: grid.right - last.right };
    });
    assert.ok(Math.abs(geometry.space) < 2 && Math.abs(geometry.height - 18 - 7 * geometry.width) < 1, JSON.stringify(geometry));
    await expectFitsInline(stats);
  }, { populatedStats: true, hasTouch: true, height: 844 });
});

test('Stats compact filters and agent metrics fit outside chart scrollers', async t => {
  await withPage(t, 320, 'light', async page => {
    await routeTo(page, '#/stats');
    const stats = page.locator('#stats-view');
    const ranges = stats.getByRole('group', { name: 'Stats range' });
    await ranges.getByRole('button', { name: '1d', exact: true }).tap();
    await expect(ranges.getByRole('button', { name: '1d', exact: true })).toHaveAttribute('aria-pressed', 'true');
    for (const name of ['Project', 'Workflow']) {
      const option = stats.getByRole('combobox', { name, exact: true });
      await inViewport(option);
      assert.ok((await option.boundingBox()).height >= 44);
    }
    const agent = stats.locator('.stats-agent-row').filter({ hasText: 'fixture-agent' });
    await expect(agent).toBeVisible();
    await expect(agent.getByText('First pass', { exact: true })).toBeVisible();
    await expect(agent.getByText('Tokens/run', { exact: true })).toBeVisible();
    await expectFitsInline(agent);
    await expectFitsInline(stats);
    await noPageOverflow(page);
  }, { populatedStats: true, hasTouch: true, height: 568 });
});

test('Automation compact list is inert under detail and exposes history and live output', async t => {
  await withPage(t, 320, 'light', async (page, fixture) => {
    fixture.definitions.set('auto-other', { ...fixture.definitions.get('auto-review'), id: 'auto-other', name: 'ZZ other automation' });
    await routeTo(page, '#/automations');
    const list = page.locator('.automations-list');
    const listRows = list.locator('.mobile-management-row');
    await expect(listRows).toHaveCount(2);
    await expectFitsInline(list.getByRole('region', { name: 'Automation list' }));
    const main = listRows.filter({ hasText: 'Repository review' });
    const opener = main.getByRole('button', { name: 'Open Repository review', exact: true });
    await opener.scrollIntoViewIfNeeded();
    await inViewport(opener);
    await opener.tap();
    await automationDetailReady(page, 'auto-review');
    await expect(list).toHaveJSProperty('inert', true);
    const detail = page.locator('.automations-detail');
    const history = detail.locator('.automations-history');
    const back = detail.getByRole('button', { name: 'Back to automations' });
    await back.focus();
    assert.equal(await list.locator('input').evaluate(el => { el.focus(); return document.activeElement === el; }), false);
    await page.keyboard.press('Shift+Tab');
    assert.equal(await list.evaluate(el => el.contains(document.activeElement)), false);
    const newest = history.getByRole('button', { name: 'Run #29', exact: true });
    await inViewport(newest);
    await expectFitsInline(history);
    await newest.tap();
    await expect(detail.getByText('Inspect repository', { exact: true })).toBeVisible();
    await inViewport(detail.getByRole('link', { name: 'Raw log', exact: true }));
    const allRuns = detail.getByRole('button', { name: 'Back to runs', exact: true });
    await inViewport(allRuns);
    await allRuns.tap();
    await detail.getByRole('tab', { name: 'Prompt', exact: true }).tap();
    await expect(detail.getByText('Review recent changes. {{ .Run.Number }}', { exact: true })).toBeVisible();
    await automationButton(detail, 'Run now').tap();
    await page.waitForFunction(() => Alpine.$data(document.body).terminalConnected);
    const terminal = page.locator('#automation-terminal-session');
    await terminal.scrollIntoViewIfNeeded();
    await inViewport(terminal);
    assert.ok((await terminal.boundingBox()).height >= 120);
    assert.ok(fixture.sockets.some(url => url.pathname === '/ws/automations/auto-review/30'));
    for (const label of ['Watching · take over', 'Follow output']) {
      const button = automationButton(detail, label);
      await button.scrollIntoViewIfNeeded();
      await inViewport(button);
    }
    await noPageOverflow(page);
    await back.tap();
    await page.waitForURL('**/#/automations');
    await expect(list).toHaveJSProperty('inert', false);
    await expect(opener).toBeEnabled();
  }, { hasTouch: true, height: 568 });
});

for (const [width, touch] of [[390, false], [1280, true]]) test(`audit32-stats chart targets align and scroll locally / ${width}px`, async t => {
  await withPage(t, width, 'light', async page => {
    await routeTo(page, '#/stats');
    await page.getByRole('button', { name: '26w', exact: true }).click();
    const heat = page.getByRole('region', { name: 'Stage runs heatmap' });
    const targets = heat.locator('.stats-heat-target[data-tip-info]');
    await expect(targets).toHaveCount(182);
    const geometry = await heat.evaluate(el => {
      const rect = node => node.getBoundingClientRect();
      const month = el.querySelector('.stats-heat-months span');
      const cells = el.querySelectorAll('.stats-heat-week');
      const week = cells[Number(month.style.getPropertyValue('--heat-week'))];
      const mark = el.querySelector('[data-tip-info] .stats-heat-mark');
      const mon = el.querySelector('.stats-heat-weekdays span');
      const box = rect(week.querySelectorAll('.stats-heat-target')[1]);
      const mobile = el.closest('.mobile-stats');
      return { width: box.width, height: box.height, mark: rect(mark).width, labelY: rect(mon).y + rect(mon).height / 2 - (box.y + box.height / 2),
        labelX: mobile ? rect(month).x - box.x : rect(month).x + rect(month).width / 2 - (box.x + box.width / 2), left: el.scrollLeft };
    });
    if (width < 768) {
      assert.ok(geometry.width < 44 && Math.abs(geometry.width - geometry.height) < 1 && Math.abs(geometry.mark - geometry.width) < 1, JSON.stringify(geometry));
    } else {
      assert.equal(geometry.width, 44); assert.equal(geometry.height, 44); assert.equal(geometry.mark, 13);
    }
    assert.ok(Math.abs(geometry.labelX) < 1 && Math.abs(geometry.labelY) < 1, JSON.stringify(geometry));
    assert.equal(geometry.left, 0);
    await expectLocalChartScroll(page, heat);
    await page.getByRole('button', { name: '1d', exact: true }).click();
    for (const name of ['Ticket throughput buckets', 'Token usage buckets']) {
      const track = page.getByRole('region', { name });
      await expect(track.locator('.stats-bucket-target')).toHaveCount(24);
      const target = track.locator('.stats-bucket-target').first();
      assert.ok(await target.evaluate(el => el.offsetWidth >= 44 && el.offsetHeight >= 44 &&
        [...el.children].every(bar => Math.abs(bar.getBoundingClientRect().height - parseFloat(bar.style.height)) < 1)));
      await expectLocalChartScroll(page, track);
    }
    await noPageOverflow(page);
  }, { populatedStats: true, hasTouch: touch });
});

async function expectLocalChartScroll(page, region) {
  const dimensions = el => ({ left: el.scrollLeft, width: el.clientWidth, content: el.scrollWidth });
  await region.hover();
  const before = await region.evaluate(dimensions);
  assert.equal(before.left, 0);
  assert.ok(before.content > before.width, `Chart must overflow locally: ${JSON.stringify(before)}`);
  await page.mouse.wheel(before.content, 0);
  await expect.poll(async () => {
    const after = await region.evaluate(dimensions);
    return after.left > 0 && after.left + after.width >= after.content - 1;
  }).toBe(true);
  const stats = await page.locator('#stats-view').evaluate(dimensions);
  assert.equal(stats.left, 0);
  assert.ok(stats.content <= stats.width + 1, `Stats must not overflow horizontally: ${JSON.stringify(stats)}`);
}

test('audit32-stats fine-pointer phone-wide heatmap hit targets match their marks', async t => {
  await withPage(t, 750, 'light', async page => {
    assert.ok(await page.evaluate(() => matchMedia('(pointer:fine)').matches));
    await routeTo(page, '#/stats');
    await page.getByRole('button', { name: '26w', exact: true }).click();
    const heat = page.getByRole('region', { name: 'Stage runs heatmap' });
    await expect(heat.locator('.stats-heat-target[data-tip-info]')).toHaveCount(182);
    const weeks = heat.locator('.stats-heat-week');
    const dates = [weeks.nth(1).locator('.stats-heat-mark').nth(1),
      weeks.nth(1).locator('.stats-heat-mark').nth(2), weeks.nth(2).locator('.stats-heat-mark').nth(1)];
    const tip = page.locator('#global-tip-t');
    for (const mark of dates) {
      const target = mark.locator('..');
      await expect(target).toHaveAttribute('aria-label', /runs? · /);
      const label = await target.getAttribute('aria-label');
      await mark.scrollIntoViewIfNeeded();
      const box = await mark.boundingBox();
      assert.ok(Math.abs(box.width - box.height) < 1, 'Mobile heatmap marks are square');
      assert.ok(Math.abs(box.width - (await target.boundingBox()).width) < 1, 'Mark fills its hit target');
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await expect(tip).toHaveAttribute('aria-hidden', 'false');
      await expect(tip).toHaveText(label);
    }
    const first = await weeks.nth(1).locator('.stats-heat-target').nth(1).boundingBox();
    const below = await weeks.nth(1).locator('.stats-heat-target').nth(2).boundingBox();
    const right = await weeks.nth(2).locator('.stats-heat-target').nth(1).boundingBox();
    assert.ok(Math.abs(first.width - first.height) < 1);
    assert.ok(first.y + first.height <= below.y && first.x + first.width <= right.x);
  }, { populatedStats: true });
});

test('Stats combines project and pipeline filters and clears only the selected filter', async t => {
  const project = 'Research & Design', pipeline = 'review+ship';
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/stats');
    const stats = page.locator('#stats-view');
    const shipped = stats.locator('.stats-kpi').filter({ has: page.getByText('shipped', { exact: true }) });
    const initial = populatedStats();
    await expect(shipped.getByText(String(initial.totals.shipped), { exact: true })).toBeVisible();
    const projectFilter = stats.getByRole('combobox', { name: /^project/i });
    const pipelineFilter = stats.getByRole('combobox', { name: 'Workflow', exact: true });
    for (const { control, value, filters, count } of [
      { control: projectFilter, value: project, filters: { project }, count: 6 },
      { control: pipelineFilter, value: pipeline, filters: { project, pipeline }, count: 2 },
      { control: projectFilter, value: '', filters: { pipeline }, count: 11 },
    ]) {
      const held = fixture.holdRead('/api/stats');
      try {
        const [request] = await Promise.all([
          page.waitForRequest(request => new URL(request.url()).pathname === '/api/stats'),
          control.selectOption({ value }),
        ]);
        await held.started;
        assert.deepEqual(Object.fromEntries(new URL(request.url()).searchParams), { range: '90d', ...filters });
        held.release({ value: { ...initial, totals: { ...initial.totals, shipped: count } } });
        await expect(shipped.getByText(String(count), { exact: true })).toBeVisible();
      } finally { held.release(); }
    }
    await expect(projectFilter).toHaveValue('');
    await expect(pipelineFilter).toHaveValue(pipeline);
  }, { populatedStats: true, config: { projects: [{ name: project, path: '/fixtures/research' }], pipelines: [pipeline] } });
});

test('Stats keeps a removed project basename when only a closed ticket matches', async t => {
  const name = 'fixture-service';
  const closed = ticket('kon-closed', 'Closed ticket', { status: 'closed', path: '/fixtures/' + name });
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await routeTo(page, '#/stats');
    const stats = page.locator('#stats-view');
    const project = stats.getByRole('combobox', { name: 'Project', exact: true });
    const statsResponse = r => new URL(r.url()).pathname === '/api/stats';
    await expect(stats).toHaveAttribute('data-stats-ready', 'true');
    await Promise.all([page.waitForResponse(r => statsResponse(r) && new URL(r.url()).searchParams.get('project') === name),
      project.selectOption(name)]);

    fixture.config.projects = [];
    fixture.config.revision++;
    const [res] = await Promise.all([page.waitForResponse(statsResponse), emitAutomationEvent(page, 'config_reloaded')]);
    assert.equal(new URL(res.url()).searchParams.get('project'), name);
    assert.equal((await res.json()).project_matched, true);
    await expect(project).toHaveValue(name);
  }, { onlyRecords: true, records: [closed], config: { projects: [{ name, path: closed.path }] } });
});

test('audit32-stats range changes leave no tooltip or tab stop on blank heatmap cells', async t => {
  await withPage(t, 1280, 'light', async page => {
    await routeTo(page, '#/stats');
    const stats = page.locator('#stats-view');
    const heat = stats.getByRole('region', { name: 'Stage runs heatmap' });
    const days = heat.getByRole('button');
    await stats.getByRole('button', { name: '26w', exact: true }).click();
    await expect(days).toHaveCount(182);
    await stats.getByRole('button', { name: '1d', exact: true }).click();
    await expect(days).toHaveCount(1);
    await expect(days).toHaveAccessibleName('120 runs · Nov 18');
    await expect(heat.locator('.stats-heat-target:is([data-tip-t], [aria-label], [tabindex])')).toHaveCount(1);
    await heat.focus();
    await page.keyboard.press('Tab');
    await expect(days).toBeFocused();
    const tip = page.locator('#global-tip-t');
    await expect(tip).toHaveText('120 runs · Nov 18');
    await page.keyboard.press('Tab');
    await expect(stats.getByRole('region', { name: 'Ticket throughput buckets' })).toBeFocused();
    await expect(tip).toHaveAttribute('aria-hidden', 'true');
    await heat.locator('.stats-heat-target').nth(2).hover();
    await expect(tip).toHaveAttribute('aria-hidden', 'true');
  }, { populatedStats: true });
});

test('audit32-stats stage toggle remains clickable in the narrow desktop layout', async t => {
  await withPage(t, 800, 'light', async page => {
    await routeTo(page, '#/stats');
    await expect(page.locator('[data-assistant-sidebar]')).toBeVisible();
    const stats = page.locator('#stats-view');
    assert.ok(await stats.evaluate(el => el.clientWidth <= 640));
    const stage = stats.locator('.stats-card').filter({ hasText: 'where the time goes' });
    const agents = stats.locator('.stats-card').filter({ hasText: 'agents & models' });
    await stage.getByRole('button', { name: 'tokens', exact: true }).click();
    await expect(stats.getByText('where the tokens go', { exact: true })).toBeVisible();
    const [stageBox, agentsBox] = await Promise.all([
      stats.locator('.stats-card').filter({ hasText: 'where the tokens go' }).boundingBox(), agents.boundingBox(),
    ]);
    assert.ok(stageBox.y + stageBox.height <= agentsBox.y);
    assert.ok(await stats.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  }, { populatedStats: true, sidebar: true });
});

test('desktop Stats and Agent settings can scroll clear of the chat launcher', async t => {
  await withPage(t, 1280, 'dark', async page => {
    const launcher = page.getByRole('button', { name: 'Open chat', exact: true });
    for (const [hash, scroller, content] of [
      ['#/stats', page.locator('#stats-view'), page.locator('.stats-card').filter({ hasText: 'right now' })],
      ['#/settings/agents', page.locator('#settings-view .routed-form-scroll'), page.locator('#settings-section-agents')],
    ]) {
      await routeTo(page, hash);
      await expect(content).toBeVisible();
      await expect(launcher).toBeVisible();
      await scroller.evaluate(el => { el.scrollTop = el.scrollHeight; });
      const end = await content.boundingBox();
      const chat = await launcher.boundingBox();
      assert.ok(end.y + end.height <= chat.y, `${hash} must scroll above the chat launcher`);
    }
  }, { height: 540, populatedStats: true });
});

test('audit32-stats heatmap responds to a horizontal touch gesture', { skip: engine !== 'chromium' }, async t => {
  await withPage(t, 390, 'light', async page => {
    await routeTo(page, '#/stats');
    await page.getByRole('button', { name: '26w', exact: true }).tap();
    const heat = page.getByRole('region', { name: 'Stage runs heatmap' });
    await expect(heat.locator('.stats-heat-target[data-tip-info]')).toHaveCount(182);
    const box = await heat.boundingBox();
    const session = await page.context().newCDPSession(page);
    const y = Math.round(box.y + box.height / 2);
    const point = fraction => [{ x: Math.round(box.x + box.width * fraction), y }];
    try {
      await session.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: point(0.9) });
      for (const fraction of [0.75, 0.6, 0.45, 0.3, 0.15]) {
        await session.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: point(fraction) });
      }
      await session.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
      await expect.poll(() => heat.evaluate(el => el.scrollLeft)).toBeGreaterThan(50);
    } finally { await session.detach(); }
  }, { populatedStats: true, hasTouch: true });
});

test('desktop Epic fits four compact sub-ticket rows with the sidebar open and hides columns as it narrows', async t => {
  await withPage(t, 1440, 'dark', async page => {
    await routeTo(page, '#/e/kon-order');
    const table = page.getByRole('table', { name: 'Open sub-tickets', exact: true });
    const rows = page.locator('.epic-managed-row:visible');
    const alpha = parityChild(page, 'kon-open-a');
    for (const [width, agent, elapsed] of [[1440, true, true], [1100, false, true], [1040, false, false]]) {
      await page.setViewportSize({ width, height: 900 });
      await expect(page.locator('[data-assistant-sidebar]')).toBeVisible();
      await expect(rows).toHaveCount(4);
      for (const [name, value, shown] of [['Agent', 'draft-only', agent], ['Elapsed', '1m', elapsed]]) {
        const heading = table.getByRole('columnheader', { name, exact: true, includeHidden: true });
        const cell = alpha.getByText(value, { exact: true });
        if (shown) {
          await expect(heading).toBeVisible();
          await expect(cell).toBeVisible();
        } else {
          await expect(heading).toBeHidden();
          await expect(cell).toBeHidden();
        }
      }
      await expect(table.getByRole('columnheader', { name: 'Stage', exact: true })).toBeVisible();
      await expect(epicChildMore(alpha, 'kon-open-a')).toBeVisible();
      for (const row of await rows.all()) {
        if (width === 1440) await expect(row).toBeInViewport({ ratio: 1 });
        const { height } = await row.boundingBox();
        assert.ok(height <= 60, `Sub-ticket row grew to ${height}px at ${width}px`);
      }
      await noPageOverflow(page);
    }
  }, { records: parityEpicRecords(), sidebar: true });
});

test('audit32-layout floating Assistant does not change epic layout at desktop widths', async t => {
  await withPage(t, 1360, 'light', async page => {
    await routeTo(page, '#/e/kon-order');
    const pane = page.locator('#assistant-pane');
    const epic = page.locator('.epic-panes');
    const actions = epicChildMore(parityChild(page, 'kon-open-a'), 'kon-open-a');
    const layout = () => epic.evaluate(el => ({ width: el.offsetWidth, direction: getComputedStyle(el).flexDirection }));
    for (const width of [1360, 800]) {
      await page.setViewportSize({ width, height: 900 });
      await expect(actions).toBeVisible();
      if (width === 800) assert.equal((await layout()).direction, 'column');
      await actions.click();
      await expect(actions).toHaveAttribute('aria-expanded', 'true');
      const closed = await layout();
      await openAssistantControl(page);
      await expect.poll(() => pane.evaluate(el => el.offsetWidth)).toBe(448);
      assert.deepEqual(await layout(), closed);
      await noPageOverflow(page);
      await page.locator('#assistant-collapse').click();
      await expect(pane).toBeHidden();
      await expect(actions).toHaveAttribute('aria-expanded', 'false');
    }
  }, { records: parityEpicRecords(), sidebar: true });
});

test('audit32-layout short stacked epic scrolls from its identity to Sub-tickets', async t => {
  const records = parityEpicRecords();
  records[0].title = 'Release epic with a detailed title; '.repeat(18).trim();
  await withPage(t, 800, 'light', async page => {
    await expect(page.locator('[data-assistant-sidebar]')).toBeVisible();
    await routeTo(page, '#/e/kon-order');
    const title = page.getByRole('heading', { name: /Release epic with a detailed title/, level: 1 });
    const subTickets = page.getByRole('button', { name: 'Sub-tickets 4', exact: true });
    await expect(title).toBeVisible();
    assert.ok(await subTickets.evaluate(el => el.getBoundingClientRect().top >= window.innerHeight),
      'fixture must start with the tab below the viewport');
    const titleBox = await title.boundingBox();
    await page.mouse.move(titleBox.x + titleBox.width / 2, titleBox.y + 10);
    await page.mouse.wheel(0, titleBox.height);
    await expect.poll(() => subTickets.evaluate(el => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    })).toBe(true);
    await subTickets.click();
    await page.getByRole('button', { name: 'Approval holder', exact: true }).click();
    await expect(page).toHaveURL(/#\/t\/kon-review$/);
  }, { records, sidebar: true, height: 390 });
});

for (const theme of ['light', 'dark']) test(`audit32-notes meaningful metadata meets 4.5:1 contrast in ${theme}`, async t => {
  await withPage(t, 1280, theme, async page => {
    await openTicket(page, 'kon-live');
    await detailPanel(page, 'Notes');
    const notes = audit32Notes(page);
    await expect(notes.locator('.detail-note-byline')).toBeVisible();
    await expect(notes.locator('.note-dot').first()).toBeVisible();
    const failing = await notes.evaluate(root => {
      const rgba = text => [...text.matchAll(/[\d.]+/g)].map(m => Number(m[0]));
      const over = (top, bottom) => bottom.map((value, i) => top[i] * (top[3] ?? 1) + value * (1 - (top[3] ?? 1)));
      const lum = color => color.map(c => c / 255).map(c => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
        .reduce((n, c, i) => n + c * [0.2126, 0.7152, 0.0722][i], 0);
      const labels = root.querySelectorAll('.detail-note-byline > span, .note-dot ~ span');
      return [...labels].filter(el => el.getClientRects().length && el.textContent.trim()).flatMap(el => {
        const stack = [];
        for (let node = el; node; node = node.parentElement) stack.unshift(rgba(getComputedStyle(node).backgroundColor));
        const bg = stack.reduce((under, top) => over(top, under), [255, 255, 255]);
        const fg = over(rgba(getComputedStyle(el).color), bg);
        const a = lum(bg), b = lum(fg);
        const ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
        return ratio < 4.5 ? [{ text: el.textContent, ratio }] : [];
      });
    });
    assert.deepEqual(failing, []);
    const completion = notes.locator('.detail-note-event').filter({ hasText: 'plan finished' });
    const evidence = completion.getByText('runner exit 0', { exact: true });
    await expect(evidence).toBeHidden();
    await completion.locator('summary').click();
    await expect(evidence).toBeVisible();
  }, { records: [ticket('kon-live', liveTitle, { status: 'in_progress', stage: 'code', started_at: stamp,
    history: [{ stage: 'plan', run: 0, started_at: stamp, completed_at: stamp, exit_code: 0, run_outcome: 'complete' }],
    notes: [{ id: 'contrast-note', author: 'Fixture reviewer', author_kind: 'human', at: stamp, edited: true, text: 'Check the metadata.' }] })] });
});

test('audit32-fixture strict interception rejects unknown APIs assets queries and sockets', async t => {
  const context = await browser.newContext({ serviceWorkers: 'block' });
  const fixture = fixtures(); await fixture.install(context, t.fullName);
  try {
    const page = await context.newPage(); await page.goto(base); await ready(page);
    for (const path of ['/api/not-modelled', '/api/config?not_allowed=1', '/missing-fixture.css', 'http://127.0.0.1:65530/external-fixture']) {
      assert.equal(await page.evaluate(async path => {
        try { await fetch(path); return 'escaped'; } catch { return 'blocked'; }
      }, path), 'blocked');
    }
    await page.evaluate(() => new Promise(resolve => {
      const ws = new WebSocket(location.origin.replace('http:', 'ws:') + '/ws/not-modelled');
      ws.onclose = resolve;
    }));
    // CSP rejects the foreign origin before routing; the other four failures
    // must reach (and be rejected by) the fixture's deny-by-default handlers.
    assert.equal(fixture.violations.length, 4, fixture.violations.join('\n'));
    for (const [i, pattern] of [/Unmodelled API/, /Unexpected query/, /Unknown asset/, /Unknown socket/].entries()) {
      assert.match(fixture.violations[i], pattern);
    }
    assert.equal(fixture.mutations.length, 0);
  } finally { await fixture.releaseReads(); await closeFixtureContext(context); }
});

test('audit32-fixture fake authentication redirect inherits browser fragment', async t => {
  const context = await browser.newContext({ serviceWorkers: 'block' });
  const fixture = fixtures({ authRequired: true });
  await fixture.install(context, t.fullName);
  try {
    const page = await context.newPage();
    await page.goto(base + '/?token=fixture-rejected#/t/kon-draft', { waitUntil: 'domcontentloaded' });
    await ready(page);
    assert.equal(new URL(page.url()).search, '?token=fixture-rejected');
    assert.equal(await page.evaluate(async path => (await fetch(path, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ view: 'desktop', windows: [] }),
    })).status, boardQueryPath), 401);
    await page.goto(base + '/?token=fixture-token#/t/kon-draft', { waitUntil: 'domcontentloaded' });
    await ready(page);
    assert.equal(new URL(page.url()).hash, '#/t/kon-draft');
    assert.equal(new URL(page.url()).search, '');
    assert.deepEqual(fixture.authNavigations, [{ token: 'fixture-rejected', accepted: false }, { token: 'fixture-token', accepted: true }]);
    fixture.behavior.authRequired = true;
    assert.equal(await page.evaluate(async () => (await fetch('/api/config')).status), 401);
    assert.deepEqual(fixture.violations, []);
  } finally { await fixture.releaseReads(); await closeFixtureContext(context); }
});

// Optional Hallmark bridge: KONTORA_PHASES_BRIDGE_MS=300000 with filter
// 'management parity rendered fixture bridge'. The generated bridge.json gives the URL.
// This exposes only the in-memory fixture and embedded loopback assets, never
// a daemon/store; mutation endpoints are deliberately read-only here.
async function parityFixtureBridge() {
  // Snapshot trusted embedded assets before listening. Requests can select bodies, never outbound URLs.
  const embedded = new Map(await Promise.all([...assets].map(async path => {
    const response = await fetch(base + path, { redirect: 'error' });
    assert.equal(response.status, 200, `Embedded asset failed: ${path}`);
    let body = Buffer.from(await response.arrayBuffer());
    if (path === '/') {
      const setup = `<script>localStorage.setItem('kontora-assistant-thread', '${ordinaryThreadID}');localStorage.setItem('kontora-assistant-open','0');localStorage.setItem('kontora-sidebar-hidden','1');</script>`;
      body = Buffer.from(body.toString().replace('<head>', '<head>' + setup));
    }
    return [path, { body, contentType: response.headers.get('content-type') || 'application/octet-stream' }];
  })));
  const fixture = fixtures({ ...parityAssistantOptions(), records: parityEpicRecords() });
  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url, base);
      assert.equal(url.origin, base);
      assert.ok(!req.headers.host || /^127\.0\.0\.1:\d+$/.test(req.headers.host));
      if (url.pathname.startsWith('/api/')) {
        const readPost = req.method === 'POST' && [boardQueryPath, archiveQueryPath, ticketLookupPath, '/api/automations/preview'].includes(url.pathname);
        if (req.method !== 'GET' && !readPost) {
          res.writeHead(405, { 'Content-Type': 'application/json' });
          return res.end('{"error":"Rendered fixture bridge is read only"}');
        }
        const chunks = []; for await (const chunk of req) chunks.push(chunk);
        const body = Buffer.concat(chunks).toString() || null;
        return await fixture.api({
          request: () => ({ method: () => req.method, postData: () => body, postDataJSON: () => JSON.parse(body), headers: () => req.headers }),
          fulfill: ({ status = 200, contentType = 'application/json', body = '', headers = {} }) => {
            res.writeHead(status, { 'Content-Type': contentType, ...headers }); res.end(body);
          },
          abort: () => { res.writeHead(503); res.end('Fixture read failed'); },
        }, url);
      }
      assert.equal(req.method, 'GET');
      const asset = embedded.get(url.pathname);
      assert.ok(asset && (!url.search || /^\?v=[0-9a-f]+$/.test(url.search)), `Unknown embedded asset: ${url.pathname}${url.search}`);
      res.writeHead(200, { 'Content-Type': asset.contentType });
      res.end(asset.body);
    } catch (error) {
      if (!res.headersSent) res.writeHead(500, { 'Content-Type': 'text/plain' });
      res.end('Fixture bridge rejected request: ' + error.message);
    }
  });
  server.on('upgrade', (_req, socket) => socket.destroy()); // No live terminal transport.
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  return { url: `http://127.0.0.1:${server.address().port}`, close: () => new Promise(resolve => {
    server.close(resolve); server.closeAllConnections();
  }) };
}

test('rendered fixture bridge serves allowlisted bodies without request-time fetches', async t => {
  const expected = await fetch(base + '/app.js').then(response => response.text());
  const bridge = await parityFixtureBridge();
  const outbound = [];
  const fetchMock = t.mock.method(globalThis, 'fetch', async url => {
    outbound.push(String(url));
    throw new Error('A bridge request must not fetch an asset');
  });
  const request = (path, method = 'GET') => new Promise((resolve, reject) => {
    const req = httpRequest(bridge.url, { path, method }, res => {
      const chunks = [];
      res.on('data', chunk => chunks.push(chunk));
      res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString() }));
      res.on('error', reject);
    });
    req.on('error', reject); req.end();
  });
  try {
    for (const path of ['/app.js', '/app.js?v=abcdef']) {
      const response = await request(path);
      assert.equal(response.status, 200, path);
      assert.equal(response.body, expected, path);
    }
    const index = await request('/');
    assert.equal(index.status, 200);
    assert.match(index.body, /localStorage.setItem\('kontora-assistant-thread'/);
    for (const path of ['/missing.js', '/app.js?url=http://127.0.0.1:9/',
      'http://127.0.0.1:9/app.js', '//127.0.0.1:9/app.js']) {
      assert.ok((await request(path)).status >= 400, path);
    }
    assert.equal((await request('/api/tickets', 'POST')).status, 405);
    assert.deepEqual(outbound, [], 'Request paths and queries cannot select an outbound URL');
  } finally {
    fetchMock.mock.restore();
    await bridge.close();
  }
});

let parityCaptureDirectory;
async function parityCapture(t, page, surface) {
  parityCaptureDirectory ||= mkdtemp(join(tmpdir(), `kontora-management-${engine}-`));
  const directory = await parityCaptureDirectory;
  const { width, height } = page.viewportSize();
  const path = join(directory, `${surface}-${width}x${height}.png`);
  await page.screenshot({ path, animations: 'disabled' });
  t.diagnostic(`Phase 5–7 capture: ${path}`);
  return path;
}

function epicChildMore(row, id) {
  return row.getByRole('button', { name: `More actions for ${id}`, exact: true });
}

async function parityChildActions(page, id) {
  const row = parityChild(page, id);
  const more = epicChildMore(row, id);
  if (await more.getAttribute('aria-expanded') === 'false') await more.click();
  await expect(more).toHaveAttribute('aria-expanded', 'true');
  return row;
}
async function parityTicketEvent(page, fixture, id) {
  const record = structuredClone(fixture.records.get(`primary/${id}`));
  await page.evaluate(record => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
    .forEach(s => s.emit('ticket_updated', record)), record);
}

const parityBridgeMS = Number(process.env.KONTORA_PHASES_BRIDGE_MS || 0);
test('management parity rendered fixture bridge', { skip: !parityBridgeMS, timeout: Math.min(parityBridgeMS, 600000) + 30000 }, async t => {
  assert.ok(Number.isFinite(parityBridgeMS) && parityBridgeMS > 0);
  const bridge = await parityFixtureBridge();
  parityCaptureDirectory ||= mkdtemp(join(tmpdir(), `kontora-management-${engine}-`));
  const manifest = join(await parityCaptureDirectory, 'bridge.json');
  await writeFile(manifest, JSON.stringify({ url: bridge.url, expires: new Date(Date.now() + Math.min(parityBridgeMS, 600000)),
    routes: ['#/e/kon-order', '#/automations/auto-review', '#/new', '#/t/kon-draft'], readOnly: true }, null, 2));
  t.diagnostic(`Rendered fixture bridge: ${manifest}`);
  try {
    const context = await browser.newContext({ viewport: { width: 390, height: 900 }, serviceWorkers: 'block' });
    try {
      await context.route('**/*', route => {
        assert.equal(new URL(route.request().url()).origin, bridge.url, 'Bridge cannot contact external resources');
        return route.continue();
      });
      const page = await context.newPage();
      await page.goto(bridge.url + '/#/e/kon-order'); await ready(page);
      await visible(parityChild(page, 'kon-open-a'));
      await parityCapture(t, page, 'bridge-rendered-epic');
      const blocked = await fetch(bridge.url + '/api/tickets', { method: 'POST', body: '{}' });
      assert.equal(blocked.status, 405);
      await new Promise(resolve => setTimeout(resolve, Math.min(parityBridgeMS, 600000)));
    } finally { await closeFixtureContext(context); }
  } finally { await bridge.close(); }
});

describe('mobile management and Assistant real-control parity', { concurrency: 2 }, () => {
  for (const width of [390, 1440]) test(`Epic Add sub-ticket focuses the composer and submits to the current epic / ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await routeTo(page, '#/e/kon-order');
      await page.getByRole('button', { name: 'Add sub-ticket', exact: true }).click();
      const title = page.getByRole('textbox', { name: 'New sub-ticket title', exact: true });
      await expect(title).toBeFocused();
      await title.fill('Ship the release');
      if (width < 768) await page.getByRole('button', { name: 'Add', exact: true }).click();
      else await title.press('Enter');
      const path = fixture.records.get('primary/kon-order').path;
      await expect.poll(() => fixture.mutations.find(m => m.path === '/api/tickets')?.body)
        .toEqual({ title: 'Ship the release', path, parent: 'kon-order', status: 'open' });
      await expect(title).toHaveValue('');
      if (width < 768) {
        await page.setViewportSize({ width: 1440, height: 900 });
        await expect(page.locator('.epic-view')).toBeVisible();
        await page.getByRole('button', { name: 'Add sub-ticket', exact: true }).click();
        await expect(title).toBeFocused();
      }
    }, { records: parityEpicRecords() });
  });

  test('desktop Epic actions open over the page and copy the overview link', async t => {
    await withPage(t, 1440, 'dark', async page => {
      await routeTo(page, '#/e/kon-order');
      await page.evaluate(() => {
        Object.defineProperty(navigator.clipboard, 'writeText', { value: async text => { window.copiedEpicLink = text; } });
      });
      const more = page.getByRole('button', { name: 'More epic actions', exact: true });
      await more.click();
      await page.getByRole('button', { name: 'Copy link', exact: true }).click();
      await expect.poll(() => page.evaluate(() => window.copiedEpicLink)).toBe(`${base}/#/e/kon-order`);
      await expect(more).toHaveAttribute('aria-expanded', 'false');
      await expect(more).toBeFocused();
    }, { records: parityEpicRecords(), sidebar: true });
  });

  for (const [width, theme] of parityMatrix.epic) test(`Epic Notes show a relative timestamp / ${width}px / ${theme}`, async t => {
    const records = parityEpicRecords();
    records.find(record => record.id === 'kon-order').notes = [
      { id: 'release-note', author: 'Fixture reviewer', at: stamp, text: 'Check the **release checklist**.' },
    ];
    await withPage(t, width, theme, async page => {
      await routeTo(page, '#/e/kon-order');
      const tabs = page.getByRole('navigation', { name: 'Epic tabs', exact: true });
      const notes = tabs.getByRole('button', { name: width < 768 ? 'Notes' : 'Notes 1', exact: true });
      await notes.click();
      await expect(notes).toHaveAttribute('aria-pressed', 'true');
      const note = page.getByRole('article').filter({ hasText: 'Fixture reviewer' });
      await expect(note).toContainText('Check the release checklist.');
      const time = note.locator('time');
      await expect(time).toHaveText('2h ago');
      await expect(time).toHaveAttribute('datetime', stamp);
      await expect(time).toHaveAttribute('title', '2026-10-01 10:00');
    }, { records, beforeNavigation: page => page.clock.setFixedTime(new Date('2026-10-01T12:00:00Z')) });
  });

  for (const [width, theme] of parityMatrix.epic) test(`management parity epic membership raw order and holder / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await routeTo(page, '#/e/kon-order');
      await visible(parityChild(page, 'kon-open-a'));
      await parityCapture(t, page, `epic-overview-${theme}`);
      const row = parityChild(page, 'kon-open-a');
      const more = epicChildMore(row, 'kon-open-a');
      const moveUp = row.getByRole('button', { name: 'Move kon-open-a up', exact: true });
      assert.match(await row.innerText(), /code[\s\S]*draft-only[\s\S]*1m/);
      await expect(more).toHaveAttribute('aria-expanded', 'false');
      await parityChildActions(page, 'kon-open-a');
      await expect(moveUp).toBeVisible();
      await moveUp.press('Escape');
      await expect(more).toHaveAttribute('aria-expanded', 'false');
      await expect(moveUp).toBeHidden();
      await expect(more).toBeFocused();
      await expect(page).toHaveURL(/#\/e\/kon-order$/);
      await parityChildActions(page, 'kon-open-a');
      await moveUp.click();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/children')).length).toBe(1);
      assert.deepEqual(fixture.records.get('primary/kon-order').child_order,
        ['kon-outside', 'kon-open-a', 'kon-review', 'kon-open-b', 'kon-unordered']);
      for (const id of ['kon-open-a', 'kon-open-b', 'kon-unordered', 'kon-review']) assert.equal(fixture.records.get(`primary/${id}`).parent.id, 'kon-order');
      assert.equal(fixture.records.get('primary/kon-outside').parent, undefined);
      await more.press('Escape');
      await expect(more).toHaveAttribute('aria-expanded', 'false');
      await expect(moveUp).toBeHidden();
      await expect(page.getByText('The stored order also lists kon-outside, which is not a sub-ticket of this epic.', { exact: true })).toBeVisible();
      const add = page.getByRole('button', { name: 'Add existing ticket', exact: true }).filter({ visible: true });
      await add.click();
      await page.getByRole('searchbox').filter({ visible: true }).fill('Searchable existing');
      const candidate = page.locator('.epic-candidate-picker').getByRole('button', { name: /kon-candidate.*Searchable existing ticket/ }).filter({ visible: true });
      await candidate.click();
      await expect.poll(() => fixture.records.get('primary/kon-candidate').parent?.id).toBe('kon-order');
      await parityTicketEvent(page, fixture, 'kon-candidate');
      await page.getByRole('searchbox').filter({ visible: true }).fill('');
      await expect(candidate).toHaveCount(0);
      await add.click();
      const child = await parityChildActions(page, 'kon-candidate');
      await child.getByRole('button', { name: 'Remove from epic', exact: true }).click();
      const confirm = child.getByRole('group', { name: 'Confirm removal from epic', exact: true });
      await visible(confirm.getByText('Remove from this epic? The ticket itself is kept.', { exact: true }));
      await confirm.getByRole('button', { name: 'Keep in epic', exact: true }).click();
      assert.equal(fixture.requests.filter(r => r.endsWith('/unparent')).length, 0);
      await child.getByRole('button', { name: 'Remove from epic', exact: true }).click();
      await confirm.getByRole('button', { name: 'Remove membership', exact: true }).click();
      await expect.poll(() => fixture.records.get('primary/kon-candidate').parent).toBe(undefined);
      assert.ok(fixture.records.has('primary/kon-candidate'), 'Unparent must not delete the ticket');
      await parityTicketEvent(page, fixture, 'kon-candidate');
      await expect(parityChild(page, 'kon-candidate')).toHaveCount(0);
      const move = (await parityChildActions(page, 'kon-open-a')).getByRole('combobox', { name: 'Set child status', exact: true });
      await move.selectOption('move:cancelled');
      await expect.poll(() => fixture.records.get('primary/kon-open-a').status).toBe('cancelled');
      assert.equal(fixture.records.get('primary/kon-open-a').stage, 'code');
      await parityTicketEvent(page, fixture, 'kon-open-a');
      const holder = page.locator('.epic-holder:visible');
      if (width < 768) await expect(holder.getByText('Waiting for you', { exact: true })).toBeVisible();
      await expect(holder).toContainText('Approval holder is in human review. The epic cannot finish until this sub-ticket is resolved.', { useInnerText: true });
      await expect(holder.getByRole('button', { name: 'Open ticket', exact: true })).toBeVisible();
      await holder.getByRole('button', { name: 'Mark done', exact: true }).click();
      await expect.poll(() => fixture.records.get('primary/kon-review').status).toBe('done');
      assert.deepEqual(fixture.mutations.filter(m => m.path.endsWith('/move')).map(m => [m.path, m.body]), [
        ['/api/tickets/kon-open-a/move', { status: 'cancelled' }], ['/api/tickets/kon-review/move', { status: 'done' }],
      ]);
      assert.deepEqual(fixture.enqueued, []);
      await noPageOverflow(page);
      await parityCapture(t, page, `epic-${theme}`);
    }, { records: parityEpicRecords(), hasTouch: width < 768 });
  });

  for (const [width, theme] of parityMatrix.delayedEpic) test(`management parity delayed epic owner failure and breakpoint / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      const held = deferred();
      try {
        await routeTo(page, '#/e/kon-order');
        fixture.behavior.epicWait = held.promise;
        const row = await parityChildActions(page, 'kon-open-a');
        await Promise.all([
          page.waitForRequest(r => r.url() === base + '/api/tickets/kon-order/children'),
          row.getByRole('button', { name: 'Move kon-open-a up', exact: true }).click(),
        ]);
        await expect(page.getByRole('button', { name: 'Move kon-open-a down', exact: true }).filter({ visible: true })).toBeDisabled();
        await routeTo(page, '#/e/kon-other');
        await page.setViewportSize({ width: width < 768 ? 769 : 767, height: 560 });
        await visible(parityChild(page, 'kon-other-child'));
        held.resolve();
        await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/children')).length).toBe(1);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).epicMutationPending['kon-order'] || 0)).toBe(0);
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedEpic.id), 'kon-other');
        assert.deepEqual(await page.evaluate(() => [...Alpine.$data(document.body).selectedEpic.child_order]), ['kon-other-child']);
        assert.deepEqual(fixture.records.get('primary/kon-other').child_order, ['kon-other-child']);
        assert.deepEqual(fixture.records.get('primary/kon-order').child_order,
          ['kon-outside', 'kon-open-a', 'kon-review', 'kon-open-b', 'kon-unordered']);
        fixture.behavior.epicWait = null;
        await routeTo(page, '#/e/kon-order');
        // A removed reference can remain in raw storage. The fixture must
        // reject it like Resolve(), not quietly turn ordering into membership.
        fixture.records.get('primary/kon-order').child_order.push('kon-missing-order');
        await parityTicketEvent(page, fixture, 'kon-order');
        await expect(page.getByText('The stored order also lists kon-outside, kon-missing-order, which are not sub-tickets of this epic.', { exact: true })).toBeVisible();
        await (await parityChildActions(page, 'kon-open-a')).getByRole('button', { name: 'Move kon-open-a down', exact: true }).click();
        await visible(page.getByText('Unknown or invalid retained order reference', { exact: true }).filter({ visible: true }).first());
        assert.equal(fixture.requests.filter(r => r.endsWith('/children')).length, 2, 'Failure is not automatically replayed');
        assert.deepEqual(fixture.records.get('primary/kon-order').child_order,
          ['kon-outside', 'kon-open-a', 'kon-review', 'kon-open-b', 'kon-unordered', 'kon-missing-order']);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).epicMutationPending['kon-order'] || 0)).toBe(0);
        await epicChildMore(parityChild(page, 'kon-open-a'), 'kon-open-a').press('Escape');
        const membershipHeld = deferred();
        fixture.behavior.epicWait = membershipHeld.promise;
        try {
          await page.getByRole('button', { name: 'Add existing ticket', exact: true }).filter({ visible: true }).click();
          await page.getByRole('searchbox').filter({ visible: true }).fill('Searchable existing');
          await Promise.all([
            page.waitForRequest(r => r.url() === base + '/api/tickets/kon-candidate/parent'),
            page.getByRole('button', { name: /kon-candidate.*Searchable existing ticket/ }).filter({ visible: true }).click(),
          ]);
          await routeTo(page, '#/e/kon-other');
          membershipHeld.resolve();
          await expect.poll(() => fixture.records.get('primary/kon-candidate').parent?.id).toBe('kon-order');
          assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedEpic.id), 'kon-other');
          await parityTicketEvent(page, fixture, 'kon-candidate');
          await expect(parityChild(page, 'kon-candidate')).toHaveCount(0);
          assert.equal(fixture.requests.filter(r => r.endsWith('/parent')).length, 1);
          assert.deepEqual(fixture.records.get('primary/kon-other').child_order, ['kon-other-child']);
        } finally { membershipHeld.resolve(); }
        await noPageOverflow(page);
      } finally { held.resolve(); }
    }, { records: parityEpicRecords(), hasTouch: true });
  });

  test('management parity invalid retained order and delayed membership keep original owner / 390px / light', async t => {
    const records = parityEpicRecords();
    records.find(r => r.id === 'kon-order').child_order.push('kon-missing-order');
    await withPage(t, 390, 'light', async (page, fixture) => {
      await routeTo(page, '#/e/kon-order');
      const original = structuredClone(fixture.records.get('primary/kon-order').child_order);
      await (await parityChildActions(page, 'kon-open-a')).getByRole('button', { name: 'Move kon-open-a up', exact: true }).click();
      await visible(page.getByText('Unknown or invalid retained order reference', { exact: true }).filter({ visible: true }).first());
      assert.deepEqual(fixture.records.get('primary/kon-order').child_order, original);
      assert.equal(fixture.mutations.length, 0);
      await epicChildMore(parityChild(page, 'kon-open-a'), 'kon-open-a').press('Escape');
      const held = deferred(); fixture.behavior.epicWait = held.promise;
      try {
        await page.getByRole('button', { name: 'Add existing ticket', exact: true }).filter({ visible: true }).click();
        await page.getByRole('searchbox').filter({ visible: true }).fill('Searchable existing');
        await Promise.all([
          page.waitForRequest(r => r.url() === base + '/api/tickets/kon-candidate/parent'),
          page.getByRole('button', { name: /kon-candidate.*Searchable existing ticket/ }).filter({ visible: true }).click(),
        ]);
        await routeTo(page, '#/e/kon-other');
        held.resolve();
        await expect.poll(() => fixture.records.get('primary/kon-candidate').parent?.id).toBe('kon-order');
        await parityTicketEvent(page, fixture, 'kon-candidate');
        assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedEpic.id), 'kon-other');
        await expect(parityChild(page, 'kon-candidate')).toHaveCount(0);
        assert.equal(fixture.requests.filter(r => r.endsWith('/parent')).length, 1);
        assert.deepEqual(fixture.records.get('primary/kon-order').child_order, original);
        assert.deepEqual(fixture.records.get('primary/kon-other').child_order, ['kon-other-child']);
      } finally { held.resolve(); }
      assert.deepEqual(fixture.enqueued, []);
      await noPageOverflow(page);
    }, { records, hasTouch: true });
  });

  for (const [width, theme] of parityMatrix.creation) test(`management parity full New pending reentry and nonexecuting Open / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      const newButton = () => page.getByRole('button', { name: /^(New ticket|New)$/i }).filter({ visible: true }).first();
      await newButton().click();
      await page.waitForURL('**/#/new');
      await visible(page.locator('#new-title'));
      await expect(page.getByRole('button', { name: 'Save draft', exact: true })).toBeDisabled();
      await page.locator('#new-title').fill('Pending full New owns this draft');
      await page.locator('#new-body').fill('No replacement or cancellation while POST is pending.');
      await (await openNewPath(page)).fill('/fixtures/repository-with-a-long-name');
      await expect(page.locator('#new-pipeline')).toHaveAccessibleDescription('Use project default (standard)');
      await expect(newView(page).getByRole('radio', { name: 'Save as draft' })).toBeChecked();
      await (await openNewBranch(page)).fill('fixture/manual-branch');
      await (await openNewBranch(page, true)).fill('release');
      await expect(page.getByRole('button', { name: 'Save draft', exact: true }).filter({ visible: true })).toBeEnabled();
      for (const choice of ['Queue it', 'Save as draft']) {
        await newView(page).getByText(choice, { exact: true }).first().click();
        await page.getByRole('button', { name: 'Pick a time', exact: true }).click();
        const date = page.getByRole('textbox', { name: 'Scheduled date and time or delay', exact: true });
        await expect(date).toHaveValue('');
        await date.fill('2099-09-01 09:00');
        await expect(page.locator('#new-status')).toBeHidden();
        await expect(page.getByText('Open until scheduled time', { exact: true })).toBeVisible();
        await page.getByRole('button', { name: 'Not scheduled', exact: true }).click();
        await expect(newView(page).getByRole('radio', { name: choice })).toBeChecked();
      }
      await page.setViewportSize({ width, height: 540 });
      await page.locator('#new-title').scrollIntoViewIfNeeded();
      await noPageOverflow(page);
      await parityCapture(t, page, `full-new-${theme}`);
      await page.locator('#new-status').scrollIntoViewIfNeeded();
      await parityCapture(t, page, `full-new-options-${theme}`);
      await page.locator('#new-base-branch').scrollIntoViewIfNeeded();
      await parityCapture(t, page, `full-new-branches-${theme}`);
      const held = deferred();
      fixture.behavior.createWait = held.promise;
      try {
        await Promise.all([
          page.waitForRequest(r => r.url() === base + '/api/tickets' && r.method() === 'POST'),
          page.getByRole('button', { name: 'Save draft', exact: true }).filter({ visible: true }).click(),
        ]);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).createSubmitting)).toBe(true);
        // Returning to the board cannot cancel a server POST.
        await page.getByRole('button', { name: 'Cancel', exact: true }).click();
        await newButton().click();
        await page.waitForURL('**/#/new');
        await expect(page.getByRole('button', { name: 'Creating…', exact: true })).toBeDisabled();
        await expect(page.locator('#new-title')).toHaveValue('Pending full New owns this draft');
        await expect(page.locator('#new-body')).toHaveValue('No replacement or cancellation while POST is pending.');
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).createSubmitting)).toBe(true);
        assert.equal(fixture.requests.filter(r => r === 'POST /api/tickets').length, 1);
        await expect(newView(page).getByText(/cancelled|canceled/i).filter({ visible: true })).toHaveCount(0);
        held.resolve();
        await expect.poll(() => fixture.mutations.filter(m => m.path === '/api/tickets').length).toBe(1);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).createSubmitting)).toBe(false);
        const created = fixture.mutations.find(m => m.path === '/api/tickets');
        assert.equal(created.body.status, 'open');
        assert.equal(created.body.branch, 'fixture/manual-branch');
        assert.equal(created.body.base_branch, 'release');
        assert.equal('scheduled_at' in created.body, false);
        assert.equal(created.ticket.execution_active || false, false);
        assert.deepEqual(fixture.enqueued, []);
        assert.ok(!fixture.requests.some(r => /POST .*\/(run|retry|init)$/.test(r)));
      } finally { held.resolve(); }
    }, { hasTouch: width < 768 });
  });

  test('phone filters combine status, project, agent and query, with independent resets', async t => {
    const record = (id, title, extra) => ticket(id, title, { path: '/fixtures/one', agent: 'one', status: 'open', ...extra });
    const records = [record('kon-one', 'Alpha open'), record('kon-done', 'Alpha done', { status: 'done' }),
      record('kon-other', 'Alpha other project', { path: '/fixtures/two' }),
      record('kon-agent', 'Alpha other agent', { agent: 'two' }), record('kon-text', 'Beta open'),
      record('kon-supervisor', 'Alpha supervisor', { kind: 'epic', epic_execution: 'agent', status: 'in_progress' })];
    const projects = [{ name: 'Project One', path: '/fixtures/one' }, { name: 'Project Two', path: '/fixtures/two' }];
    await withPage(t, 320, 'light', async page => {
      const search = phoneSearch(page), filters = phoneFilters(page), summary = phoneFilterSummary(page);
      await phoneFilterButton(page).tap();
      const close = filters.getByRole('button', { name: 'Close', exact: true });
      await expect(close).toBeFocused();
      await phoneStatus(page).selectOption('open');
      await filters.getByRole('combobox', { name: 'Project', exact: true }).selectOption('Project One');
      const agent = filters.getByRole('combobox', { name: 'Agent', exact: true });
      await agent.selectOption('one');
      await agent.press('Tab');
      await expect(close).toBeFocused();
      await close.tap();
      await expect(phoneFilterButton(page)).toBeFocused();
      await search.fill('Alpha');
      await expect(phoneRowTitles(page)).toHaveText(['Alpha open']);
      await expect(summary).toContainText('Open · Project: Project One · Agent: one');
      await phoneFilterButton(page).tap();
      await expect(phoneStatus(page)).toHaveValue('open');
      await expect(filters.getByRole('combobox', { name: 'Project', exact: true })).toHaveValue('Project One');
      await expect(agent).toHaveValue('one');
      await phoneStatus(page).selectOption(':all');
      await close.tap();
      await expect(search).toHaveValue('Alpha');
      await expect(phoneRowTitles(page)).toHaveCount(3);
      await expect(phoneRowTitles(page)).toContainText(['Alpha open', 'Alpha supervisor', 'Alpha done']);
      await expect(summary).toContainText('All statuses · Project: Project One · Agent: one');
      const epics = phoneList(page).getByRole('region', { name: 'Epics', exact: true });
      await expect(epics.getByRole('button', { name: /Alpha supervisor/ })).toBeHidden();
      await expect(phoneRow(page, 'kon-supervisor')).toBeVisible();
      await search.fill('Unmatched query');
      await expect(epics).toBeHidden();
      await expect(phoneList(page).getByText('No tickets match the current filters and search.')).toBeVisible();
      await noPageOverflow(page);
    }, { height: 568, hasTouch: true, onlyRecords: true, records, config: { projects, agents: ['one', 'two'] } });
  });

  test('phone column intersects route, list query, project and agent filters', async t => {
    const projects = [{ name: 'Catalog API', path: '/fixtures/catalog' }, { name: 'Catalog API SDK', path: '/fixtures/sdk' }];
    const review = (id, title, extra) => ticket(id, title, { status: 'human_review', finished_at: stamp,
      path: projects[0].path, agent: 'pi', ...extra });
    const records = [review('kon-match', 'Check cursor'),
      review('kon-match', 'Check cursor in SDK', { source, path: projects[1].path }),
      review('kon-agent-prefix', 'Check cursor with pi-dev', { agent: 'pi-dev' }),
      review('kon-text', 'Check offsets'), review('kon-done', 'Check cursor done', { status: 'done' })];
    await withPage(t, 390, 'light', async (page, fixture) => {
      const search = phoneColumnSearch(page), filters = phoneFilters(page);
      const project = filters.getByRole('combobox', { name: 'Project', exact: true });
      const agent = filters.getByRole('combobox', { name: 'Agent', exact: true });
      const close = filters.getByRole('button', { name: 'Close', exact: true });
      const goReview = phoneTile(page, 'human_review');
      await goReview.tap();
      await expect(page).toHaveURL(/#\/column\/human_review$/);
      await expect(phoneRows(page)).toHaveCount(4);
      await search.fill('cursor');
      await expect(phoneRows(page)).toHaveCount(3);
      await expect(phoneRow(page, `${source}/kon-match`)).toBeVisible();
      await phoneFilterButton(page).tap();
      await expect(phoneStatus(page)).toBeHidden();
      await project.selectOption('Catalog API');
      await agent.selectOption('pi');
      await close.tap();
      await expect(search).toHaveValue('cursor');
      await expect(phoneRowTitles(page)).toHaveText(['Check cursor']);
      await expect(phoneRow(page, 'kon-match')).toBeVisible();
      await expect(phoneRow(page, 'kon-done')).toBeHidden();

      await search.fill('cursor project:="Catalog API SDK"');
      await expect(phoneList(page).getByText('No tickets match this list.', { exact: true })).toBeVisible();
      await expect(phoneRows(page)).toHaveCount(0);
      await phoneFilterButton(page).tap();
      await project.selectOption('');
      await expect(agent).toHaveValue('pi');
      await close.tap();
      await expect(search).toHaveValue('cursor project:="Catalog API SDK"');
      await expect(phoneRowTitles(page)).toHaveText(['Check cursor in SDK']);
      await expect(phoneRow(page, `${source}/kon-match`)).toBeVisible();

      const back = phoneList(page).getByRole('button', { name: 'Back to Tickets', exact: true });
      await back.tap();
      await expect(page).toHaveURL(/#\/$/);
      const lists = phoneList(page).getByRole('region', { name: 'Lists', exact: true });
      await lists.getByRole('button', { name: /^Done\b/ }).tap();
      await expect(page).toHaveURL(/#\/column\/done$/);
      await expect(search).toHaveValue('');
      await expect(phoneRowTitles(page)).toHaveText(['Check cursor done']);
      await back.tap();
      // The active agent filter shows Home results instead of the review tile.
      await routeTo(page, '#/column/human_review');
      await expect(search).toHaveValue('cursor project:="Catalog API SDK"');
      await expect(phoneRowTitles(page)).toHaveText(['Check cursor in SDK']);

      await phoneFilterButton(page).tap();
      await filters.getByRole('button', { name: 'Clear filters', exact: true }).tap();
      await expect(project).toHaveValue('');
      await expect(agent).toHaveValue('');
      await close.tap();
      await expect(search).toHaveValue('');
      await expect(phoneRows(page)).toHaveCount(4);
      await expect(page).toHaveURL(/#\/column\/human_review$/);
      await expect(phoneRow(page, 'kon-done')).toBeHidden();
      await noPageOverflow(page);
      assert.deepEqual(fixture.mutations, []);
    }, { height: 568, hasTouch: true, onlyRecords: true, records, config: { projects, agents: ['pi', 'pi-dev'] },
      beforeNavigation: page => page.clock.setFixedTime(new Date(stamp)) });
  });

  test('phone New reuses the upload chooser', async t => {
    await withPage(t, 320, 'light', async (page, fixture) => {
      await phoneList(page).locator('.mobile-ios-home-header').getByRole('button', { name: 'New ticket', exact: true }).tap();
      const [chooser] = await Promise.all([
        page.waitForEvent('filechooser'),
        page.locator('#new-view').getByRole('button', { name: 'Import .md files', exact: true }).tap(),
      ]);
      assert.equal(chooser.isMultiple(), true);
      await chooser.setFiles([]);
      assert.deepEqual(fixture.uploads, []);
      assert.deepEqual(fixture.mutations, []);
    }, { hasTouch: true });
  });

  for (const [from, to] of [[390, 1280], [1280, 390]]) test(`management parity Assistant native composition resets across breakpoint replacement / ${from}-${to}`, { skip: engine !== 'chromium' }, async t => {
    const options = parityAssistantOptions();
    delete options.assistantThreads[0].gate;
    await withPage(t, from, 'dark', async (page, fixture) => {
      await openAssistantControl(page);
      const composer = assistantSurface(page).getByRole('combobox', { name: 'Message the assistant', exact: true });
      await composer.focus();
      const cdp = await page.context().newCDPSession(page);
      try {
        await cdp.send('Input.imeSetComposition', { text: '日本', selectionStart: 2, selectionEnd: 2 });
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body)._assistantComposing)).toBe(true);
        await page.setViewportSize({ width: to, height: 900 });
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).isMobile)).toBe(to < 768);
        await openAssistantControl(page);
        const replacement = assistantSurface(page).getByRole('combobox', { name: 'Message the assistant', exact: true });
        await visible(replacement);
        await expect(replacement).toHaveValue('日本');
        await replacement.fill('/sta');
        await visible(assistantSurface(page).getByRole('listbox', { name: 'Composer suggestions', exact: true }));
        await replacement.press('Enter');
        await expect(replacement).toHaveValue('What is running right now? Summarise the board.');
        assert.equal(fixture.requests.filter(r => r.includes('/messages') && r.startsWith('POST')).length, 0);
        await replacement.press('Enter');
        await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).assistantSending)).toBe(false);
      } finally { await cdp.detach(); }
    }, options);
  });

  test('management parity Assistant launch badge follows a hidden desktop turn', async t => {
    const options = parityAssistantOptions();
    options.assistantThreads[0].running = true;
    delete options.assistantThreads[0].gate;
    await withPage(t, 1280, 'light', async (page, fixture) => {
      await openAssistantControl(page);
      const trigger = page.locator('#assistant-trigger');
      await expect(trigger).toHaveAttribute('data-assistant-state', 'Working');
      await page.locator('#assistant-collapse').click();
      const thread = fixture.assistantThreads.get(ordinaryThreadID);
      thread.gate = { id: 'hidden-gate', kind: 'write', tool: 'move_ticket', arg: 'kon-draft' };
      await expect(trigger).toHaveAttribute('data-assistant-state', 'Approval', { timeout: 6000 });
      thread.running = false;
      delete thread.gate;
      await expect(trigger).not.toHaveAttribute('data-assistant-state', /^(Approval|Working)$/, { timeout: 6000 });
      await expect(assistantSurface(page)).toHaveCount(0);
      assert.ok(!fixture.requests.some(r => r.startsWith('POST') && /\/(stop|messages)$/.test(r)));
    }, options);
  });

  for (const [width, theme] of parityMatrix.assistant) test(`management parity Assistant recorded tools history approval and composition / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, 'kon-draft');
      await openAssistantControl(page);
      const surface = assistantSurface(page), composer = surface.getByRole('combobox', { name: 'Message the assistant', exact: true });
      await visible(surface.getByText('fixture-reasoning-model', { exact: true }));
      await visible(surface.getByText('Recorded turn failed: fixture quota.', { exact: true }));
      await visible(surface.locator('.assistant-context').getByText('kon-draft', { exact: true }));
      if (width >= 768) await visible(surface.getByText('fixture-agent', { exact: true }));
      else await expect(composer).toHaveAccessibleDescription('Asks before changes · type / or @');
      await composer.fill('Unsent composition draft');
      const input = await composer.elementHandle();
      const host = await surface.locator('[id$="-thread"]').elementHandle();
      for (const [tool, result] of [['read_ticket', 'Recorded tool result: primary draft remains open.'], ['inspect_missing', 'Recorded tool error: ticket does not exist.']]) {
        const row = surface.locator('.assistant-tool-row').filter({ hasText: tool });
        const toggle = row.getByRole('button');
        await expect(toggle).toHaveAttribute('aria-expanded', 'false');
        await toggle.click();
        await expect(toggle).toHaveAttribute('aria-expanded', 'true');
        await visible(row.getByText(result, { exact: true }));
        await visible(toggle.getByText('10:00:00', { exact: true }));
      }
      const proposal = surface.locator('[id$="-proposal"]');
      if (width < 768) {
        await expect(proposal.getByText('kon-draft → Open', { exact: true })).toBeVisible();
        await proposal.locator('summary').click();
      }
      await visible(proposal.getByText('move_ticket', { exact: true }));
      await visible(proposal.getByText('kon-draft → open', { exact: true }));
      await parityCapture(t, page, `assistant-recorded-${theme}`);
      const gateHeld = deferred(); fixture.behavior.assistantGateWait = gateHeld.promise;
      try {
        await surface.getByRole('button', { name: width === 1024 ? 'Skip' : 'Approve', exact: true }).click();
        await expect(proposal).toHaveCount(0);
        gateHeld.resolve();
        await expect.poll(() => fixture.mutations.filter(m => m.path === '/api/assistant/gate/fixture-gate').length).toBe(1);
        assert.deepEqual(fixture.mutations[0].body, { decision: width === 1024 ? 'skip' : 'approve' });
        await expect.poll(() => page.evaluate(() => !Alpine.$data(document.body).assistantGate)).toBe(true);
        assert.ok(await composer.evaluate((el, prior) => el === prior, input), 'Recorded updates must not recreate the composer');
        assert.ok(await surface.locator('[id$="-thread"]').evaluate((el, prior) => el === prior, host), 'Recorded updates must not recreate the transcript host');
        await expect(composer).toHaveValue('Unsent composition draft');
      } finally { gateHeld.resolve(); }
      await composer.dispatchEvent('compositionstart', { data: '日' });
      await composer.dispatchEvent('keydown', { key: 'Enter', code: 'Enter', isComposing: true, keyCode: 229, bubbles: true });
      await composer.evaluate(el => {
        el.dispatchEvent(new CompositionEvent('compositionend', { data: '日本', bubbles: true }));
        el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', bubbles: true }));
      });
      assert.equal(fixture.requests.filter(r => r.includes('/messages') && r.startsWith('POST')).length, 0);
      await expect(composer).toHaveValue('Unsent composition draft');
      await composer.fill('/sta');
      const suggestions = surface.getByRole('listbox', { name: 'Composer suggestions', exact: true });
      await visible(suggestions);
      await composer.press('Escape');
      await expect(suggestions).toBeHidden();
      await visible(surface);
      await composer.fill('/sta');
      await visible(suggestions);
      await composer.press(width < 768 ? 'Tab' : 'Enter');
      await expect(composer).toHaveValue('What is running right now? Summarise the board.');
      assert.equal(fixture.requests.filter(r => r.includes('/messages') && r.startsWith('POST')).length, 0, 'Selecting a suggestion is not sending');
      await composer.fill('Inspect @kon-dra');
      await surface.getByRole('option', { name: /kon-draft.*Primary draft/ }).click();
      await expect(composer).toHaveValue('Inspect @kon-draft ');
      if (width >= 768) {
        await surface.getByRole('button', { name: 'ask first', exact: true }).click();
        await visible(surface.getByText('holds every change for your approval', { exact: true }));
        await surface.getByRole('button', { name: /read only.*answers questions, changes nothing/ }).click();
      }
      await page.setViewportSize({ width, height: 540 });
      if (width < 768) await page.waitForFunction(() => document.documentElement.style.getPropertyValue('--mobile-vv-height') === '540px');
      await composer.scrollIntoViewIfNeeded();
      await inViewport(composer);
      await parityCapture(t, page, `assistant-composition-short-${theme}`);
      await surface.getByRole('button', { name: 'Send', exact: true }).click();
      await expect.poll(() => fixture.mutations.filter(m => m.path.endsWith('/messages')).length).toBe(1);
      const sent = fixture.mutations.find(m => m.path.endsWith('/messages'));
      assert.equal(sent.body.text, 'Inspect @kon-draft');
      assert.equal(sent.body.autonomy, width < 768 ? 'ask' : 'read');
      assert.match(sent.body.context, /Open ticket: kon-draft/);
      await surface.getByRole('button', { name: 'History', exact: true }).click();
      await visible(surface.getByText('3 turns, 2 changes', { exact: true }));
      const remove = surface.getByRole('button', { name: 'Delete Disposable history chat', exact: true });
      await remove.scrollIntoViewIfNeeded();
      assert.equal(await remove.evaluate(el => getComputedStyle(el).opacity), '1', 'Delete is visible without hover');
      await remove.click();
      await expect.poll(() => fixture.assistantThreads.has('b0123456789abcdef')).toBe(false);
      await expect(surface.getByRole('button', { name: /Disposable history chat/ })).toHaveCount(0);
      await noPageOverflow(page);
    }, { ...parityAssistantOptions(), hasTouch: width < 768 });
  });

  for (const [width, theme] of parityMatrix.automation) test(`management parity automation narrow rail log sources and paused duplicate / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      // Start with an enabled source: inheriting its enabled flag must fail.
      fixture.definitions.get('auto-review').enabled = true;
      const original = structuredClone(fixture.definitions.get('auto-review'));
      await routeTo(page, '#/automations');
      await page.getByRole('button', { name: 'Open Repository review', exact: true }).click();
      await automationDetailReady(page, 'auto-review');
      const detail = page.locator('.automations-detail'), rail = detail.locator('.automations-rail');
      await rail.scrollIntoViewIfNeeded();
      await visible(rail);
      if (await rail.getAttribute('open') === null) await rail.locator('summary').click();
      const railText = await rail.innerText();
      assert.match(railText, /Europe\/Berlin/);
      assert.equal(await rail.locator('time').count(), 4);
      assert.match(railText, /fixture-agent[\s\S]*sonnet/);
      assert.match(railText, /19 of 20 runs priced/);
      for (const label of ['auto-review', '/fixtures/config.yaml']) await visible(rail.getByRole('button', { name: label, exact: true }));
      const copy = rail.getByRole('button', { name: '/fixtures/config.yaml', exact: true });
      await copy.click();
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).copiedCmd)).toBe('/fixtures/config.yaml');
      await rail.locator('summary').click();
      await expect(rail.locator('time').first()).toBeHidden();
      await rail.locator('summary').click();
      await rail.locator('summary').scrollIntoViewIfNeeded();
      await parityCapture(t, page, `automation-detail-${theme}`);
      await rail.getByText('19 of 20 runs priced', { exact: true }).scrollIntoViewIfNeeded();
      await parityCapture(t, page, `automation-spend-${theme}`);
      await automationButton(page, 'Run #29').click();
      await visible(detail.getByText('Inspect repository', { exact: true }));
      const lines = detail.locator('.automations-log-line');
      await expect(lines.first().locator('span').first()).toHaveText('kontora');
      await expect(lines.nth(1).locator('span').first()).toHaveText('agent');
      assert.notEqual(await lines.first().locator('span').first().evaluate(el => getComputedStyle(el).display), 'none');
      await lines.first().scrollIntoViewIfNeeded();
      await inViewport(lines.first().locator('span').first());
      await parityCapture(t, page, `automation-log-${theme}`);
      await automationButton(page, 'Back to runs').click();
      const before = fixture.mutations.length;
      const duplicate = page.getByRole('button', { name: /^duplicate$/i }).filter({ visible: true });
      if (!await duplicate.isVisible()) {
        await automationButton(page, 'More automation actions').click();
        await page.getByRole('menuitem', { name: /^duplicate$/i }).click();
      } else await duplicate.click();
      await page.waitForURL('**/#/automations/new');
      await expect(model(page, 'automationsDraft.name')).toHaveValue('Repository review (copy)');
      await expect(model(page, 'automationsDraft.prompt')).toHaveValue('Review recent changes. {{ .Run.Number }}');
      await expect(page.getByRole('switch', { name: 'Runs on schedule', exact: true })).toHaveAttribute('aria-checked', 'false');
      await automationPreviewReady(page);
      assert.equal(fixture.mutations.length, before, 'Duplicate opens only an unsaved draft');
      assert.equal(fixture.definitions.size, 1);
      assert.deepEqual(fixture.definitions.get('auto-review'), original, 'Duplicate must not pause or change the source automation');
      assert.ok(!fixture.requests.some(r => r === 'POST /api/automations' || /POST .*\/run$/.test(r)));
      await noPageOverflow(page);
    }, { hasTouch: width < 768 || width === 1100 });
  });

  for (const [width, theme] of [[390, 'dark'], [1280, 'light']]) test(`information focus touch and dismissal / ${width}px / ${theme}`, async t => {
    await withPage(t, width, theme, async (page, fixture) => {
      await routeTo(page, '#/stats');
      const control = page.locator('.stats-kpi[data-tip-info][data-tip-t]').filter({ hasText: 'tokens' }).first();
      await expect(control).toHaveAttribute('tabindex', '0');
      await expect.poll(async () => control.getAttribute('aria-label')).toBe(await control.getAttribute('data-tip-t'));
      await control.scrollIntoViewIfNeeded();
      await control.focus();
      const tip = page.locator('#global-tip-t');
      await expect(tip).toHaveAttribute('role', 'tooltip');
      await expect(tip).toHaveAttribute('aria-hidden', 'false');
      await expect(control).toHaveAttribute('aria-describedby', 'global-tip-t');
      await page.keyboard.press('Escape');
      await expect(tip).toHaveAttribute('aria-hidden', 'true');
      await expect(control).toBeFocused();
      if (width < 768) await control.tap();
      else await page.keyboard.press('Enter');
      await expect(tip).toHaveAttribute('aria-hidden', 'false');
      await inViewport(tip);
      await page.keyboard.press('Escape');
      await expect(tip).toHaveAttribute('aria-hidden', 'true');
      assert.equal(new URL(page.url()).hash, '#/stats');
      assert.deepEqual(fixture.mutations, []);
    }, { hasTouch: width < 768 });
  });
});

// Review regressions use the same loopback controls and viewport mock as the modal tests.
function reviewAssistantOptions() {
  const options = parityAssistantOptions();
  options.assistantThreads[0].events.unshift(...Array.from({ length: 24 }, (_, i) => ({
    kind: 'text', text: `Earlier Assistant reply ${i + 1}.`, time: stamp,
  })));
  return { ...options, height: 568, hasTouch: true };
}

for (const height of [230, 240]) test(`review Assistant Send is reachable with pending approval at ${height}px`, async t => {
  await withPage(t, 320, 'dark', async page => {
    await openAssistantControl(page);
    const modal = assistantSurface(page);
    const transcript = modal.getByRole('region', { name: 'Chat transcript', exact: true });
    await visible(modal.getByRole('button', { name: 'Approve', exact: true }));
    const input = modal.getByRole('combobox', { name: 'Message the assistant', exact: true });
    await input.fill('Keep the draft');
    await visualViewport(page, height, 8);
    await expect.poll(async () => (await modal.boundingBox()).height).toBe(height);
    assert.ok((await transcript.boundingBox()).height >= 44, 'The transcript has a usable scrollport');
    const send = modal.getByRole('button', { name: 'Send', exact: true });
    await send.scrollIntoViewIfNeeded();
    await expect(send).toBeInViewport({ ratio: .99 });
    const box = await send.boundingBox();
    assert.ok(box.y >= 8 && box.y + box.height <= 8 + height + 1);
    await send.click({ trial: true });
    await expect(input).toHaveValue('Keep the draft');
  }, reviewAssistantOptions());
});

test('review Assistant slash suggestions are tappable with a short keyboard viewport', async t => {
  await withPage(t, 320, 'dark', async page => {
    await openAssistantControl(page);
    const modal = assistantSurface(page);
    await visible(modal.getByRole('button', { name: 'Approve', exact: true }));
    const input = modal.getByRole('combobox', { name: 'Message the assistant', exact: true });
    await input.tap();
    await visualViewport(page, 320, 8);
    await expect.poll(async () => (await modal.boundingBox()).height).toBe(320);
    for (const [command, draft] of [['status', /running right now/], ['stuck', /paused, failed/]]) {
      await input.fill('/st');
      await modal.getByRole('option', { name: new RegExp(`^/${command}\\b`) }).tap();
      await expect(input).toHaveValue(draft);
      await expect(input).toBeFocused();
    }
  }, reviewAssistantOptions());
});

for (const decision of ['Approve', 'Skip']) test(`review Assistant keeps ${decision} failure visible while reading older messages`, async t => {
  await withPage(t, 320, 'dark', async (page, fixture) => {
    const path = '/api/assistant/gate/fixture-gate';
    fixture.expectedHTTPFailures.push(base + path);
    await page.route('**' + path, route => {
      assert.deepEqual(route.request().postDataJSON(), { decision: decision.toLowerCase() });
      return route.fulfill({ status: 503, json: { error: 'The decision could not be saved.' } });
    }, { times: 1 });
    await openAssistantControl(page);
    const modal = assistantSurface(page);
    const transcript = modal.getByRole('region', { name: 'Chat transcript', exact: true });
    const action = modal.getByRole('button', { name: decision, exact: true });
    await visible(action);
    await expect.poll(() => transcript.evaluate(el => el.scrollHeight - el.clientHeight)).toBeGreaterThan(200);
    await transcript.evaluate(el => { el.scrollTop = 80; });
    await expect.poll(() => transcript.evaluate(el => el.scrollTop)).toBe(80);
    await visualViewport(page, 320, 8);
    await expect.poll(async () => (await modal.boundingBox()).height).toBe(320);
    await action.tap();
    const feedback = modal.getByRole('status').filter({ hasText: 'The decision could not be saved.' });
    await expect(feedback).toBeInViewport({ ratio: .99 });
    // The proposal is part of the transcript, not a fixed action bar.
    await action.scrollIntoViewIfNeeded();
    await expect(action).toBeInViewport({ ratio: .99 });
    await action.tap();
    await expect(action).toHaveCount(0);
    await expect(feedback).toHaveCount(0);
  }, reviewAssistantOptions());
});

test('idle Assistant shows a missing result on hover and keyboard focus', async t => {
  const options = parityAssistantOptions();
  Object.assign(options.assistantThreads[0], { running: false, gate: null,
    events: [{ kind: 'tool', id: 'tool-1', tool: 'read', arg: 'main.go' }] });
  await withPage(t, 1280, 'dark', async page => {
    await openAssistantControl(page);
    const tool = assistantSurface(page).getByRole('button', { name: /No result recorded.*read.*main.go/ });
    const label = tool.locator('.assistant-tool-status');
    await expect(tool.locator('span').first()).toHaveText('-');
    await tool.hover();
    await expect(label).toBeVisible();
    await page.mouse.move(0, 0);
    await page.keyboard.press('Tab');
    await tool.focus();
    await expect(label).toBeVisible();
  }, options);
});

test('Assistant Activity polls a pending tool row and keeps its disclosure on a 304', async t => {
  const options = parityAssistantOptions();
  const tool = { kind: 'tool', id: 'tool-1', tool: 'read', arg: 'main.go', time: stamp };
  Object.assign(options.assistantThreads[0], { running: true, gate: null, events: [{ kind: 'model', model: 'sonnet', time: stamp }, tool] });
  const endpoint = `/api/assistant/threads/${ordinaryThreadID}/activity`;
  await withPage(t, 390, 'dark', async (page, fixture) => {
    const initial = fixture.holdRead(endpoint);
    const changed = fixture.holdRead(endpoint);
    const unchanged = fixture.holdRead(endpoint);
    const reads = [];
    page.on('request', request => {
      if (new URL(request.url()).pathname === endpoint) reads.push(request);
    });
    await openAssistantControl(page);
    await initial.started;
    initial.release({ headers: { ETag: '"pending"' } });
    const pane = assistantSurface(page);
    const pending = pane.getByRole('button', { name: /No result recorded.*read.*main.go/ });
    await expect(pending).toBeVisible();
    await pending.click();
    await expect(pending).toHaveAttribute('aria-expanded', 'true');
    await expect.poll(() => reads.length).toBe(2);
    assert.equal(new URL(reads[1].url()).searchParams.get('after'), '1');
    changed.release({ headers: { ETag: '"settled"' }, value: { offset: 1, running: true,
      tape: { events: [{ ...tool, result: 'Unconfirmed output.', result_state: 'unknown' }] } } });
    const settled = pane.getByRole('button', { name: /Outcome unknown.*read.*main.go/ });
    await expect(settled).toHaveAttribute('aria-expanded', 'true');
    await expect(pane.getByText('Unconfirmed output.', { exact: true })).toBeVisible();
    await expect.poll(() => reads.length).toBe(3);
    const revalidation = reads[2];
    assert.equal(new URL(revalidation.url()).searchParams.get('after'), '2');
    assert.equal(await revalidation.headerValue('If-None-Match'), '"settled"');
    unchanged.release({ status: 304 });
    await unchanged.done;
    await expect(settled).toHaveAttribute('aria-expanded', 'true');
    await expect(pane.getByText('Unconfirmed output.', { exact: true })).toBeVisible();
  }, options);
});

test('review Assistant activity arriving in History keeps the previous Chat scroll position', async t => {
  const options = reviewAssistantOptions();
  delete options.assistantThreads[0].gate;
  await withPage(t, 320, 'dark', async (page, fixture) => {
    await openAssistantControl(page);
    const modal = assistantSurface(page);
    const transcript = modal.getByRole('region', { name: 'Chat transcript', exact: true });
    const tabs = modal.getByRole('navigation', { name: 'Assistant views', exact: true });
    await expect.poll(() => transcript.evaluate(el => el.scrollHeight - el.clientHeight)).toBeGreaterThan(200);
    await transcript.evaluate(el => { el.scrollTop = 80; });
    await expect.poll(() => transcript.evaluate(el => el.scrollTop)).toBe(80);
    const thread = fixture.assistantThreads.get(ordinaryThreadID);
    const path = `/api/assistant/threads/${ordinaryThreadID}/activity`;
    const held = fixture.holdRead(path);
    try {
      thread.events.push({ kind: 'text', text: 'A new reply arrived while History was open.', time: stamp });
      await tabs.getByRole('button', { name: 'History', exact: true }).tap();
      await expect.poll(() => held.claimed).toBe(true);
      await expect(transcript).toBeHidden();
      held.release();
      const newReply = modal.getByText('A new reply arrived while History was open.', { exact: true });
      await expect(newReply).toHaveCount(1);
      await tabs.getByRole('button', { name: 'Chat', exact: true }).tap();
      await expect(transcript).toBeVisible();
      // Observe the first post-layout frame, including the resize observer.
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      assert.equal(await transcript.evaluate(el => el.scrollTop), 80);
    } finally { held.release(); }
  }, options);
});

test('review Assistant Tab follows inline Details, Skip, and Approve order', async t => {
  await withPage(t, 320, 'dark', async page => {
    await openAssistantControl(page);
    const proposal = assistantSurface(page).locator('#assistant-page-proposal');
    const details = proposal.locator('summary');
    await details.focus();
    await page.keyboard.press('Enter');
    await expect(proposal.getByText('move_ticket', { exact: true })).toBeVisible();
    await page.keyboard.press('Tab');
    await expect(proposal.getByRole('button', { name: 'Skip', exact: true })).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(proposal.getByRole('button', { name: 'Approve', exact: true })).toBeFocused();
  }, reviewAssistantOptions());
});

describe('secondary handoff', () => {
  const id = 'kon-handoff';
  const claimPath = `/api/sources/${source}/tickets/${id}/claim`;
  const runPath = `/api/tickets/${id}/run`;
  const chainRead = `GET /api/tickets/${id}/chain`;
  const record = (extra = {}) => ticket(id, 'Ticket to hand off', { source, can_claim: true, can_control: false,
    revision: 'reviewed', status: 'human_review', stage: 'code', branch: 'reviewed-branch', ...extra });

  for (const [width, localName, wraps] of [
    [1280, 'build-studio.local', false],
    [320, `${'workstation'.repeat(5)}.local`, true],
  ]) test(`secondary handoff: machine names fit at ${width}px`, async t => {
    const remoteName = 'build-laptop.local';
    await withPage(t, width, 'dark', async page => {
      await openTicket(page, id, source);
      await page.getByRole('button', { name: 'Run here…', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: `Run ${id} here`, exact: true });
      for (const [name, shouldWrap] of [[remoteName, false], [localName, wraps]]) {
        const label = dialog.locator('.machine-tag').getByText(name, { exact: true });
        await expect(label).toBeVisible();
        const { badge, lines } = await label.evaluate(async el => {
          await document.fonts.ready;
          const range = document.createRange();
          range.selectNodeContents(el);
          return { badge: el.closest('.machine-tag').getBoundingClientRect().toJSON(),
            lines: Array.from(range.getClientRects(), line => line.toJSON()) };
        });
        for (const line of lines) {
          assert.ok(line.left >= badge.left && line.right <= badge.right && line.top >= badge.top && line.bottom <= badge.bottom,
            `Text for ${name} overflows its badge`);
        }
        assert.equal(lines.length > 1, shouldWrap, `Unexpected wrapping for ${name}`);
      }
    }, { records: [record()], config: { instance_name: localName },
      ticketSources: [{ id: source, path: sourcePath, name: remoteName, available: true }] });
  });

  for (const [mode, width, theme] of [
    ['run', 1280, 'dark'], ['queue', 1280, 'light'], ['move', 390, 'light'], ['setup', 320, 'dark'],
    ['changed settings', 1280, 'light'], ['run refused', 1280, 'dark'], ['changed source', 1280, 'dark'],
  ]) test(`secondary handoff: ${mode}`, async t => {
    const queues = ['run', 'queue'].includes(mode);
    const starting = record({ kontora: mode !== 'setup', claim_warnings: ['kon-related is missing in primary.'],
      blockers: mode === 'queue' ? ['kon-related'] : [] });
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, id, source);
      const trigger = page.getByRole('button', { name: 'Run here…', exact: true });
      const dialog = page.getByRole('dialog', { name: `Run ${id} here`, exact: true });
      const run = dialog.getByRole('button', { name: mode === 'setup' ? 'Move & set up' : 'Move & run', exact: true });
      await trigger.click();
      await expect(run).toBeEnabled();
      await expect(dialog.getByText('studio', { exact: true })).toBeVisible();
      await expect(dialog.getByText('mbp', { exact: true })).toBeVisible();
      await expect(dialog.getByText(starting.claim_warnings[0], { exact: true })).toBeVisible();
      if (mode !== 'setup') {
        await expect(dialog.getByText('plan', { exact: true })).toBeVisible();
        await expect(dialog.getByText(starting.branch, { exact: true })).toBeVisible();
      }
      await expect(run).toBeFocused();
      if (captureDirectory) await mobileCapture(page, width, theme, `handoff-${mode.replaceAll(' ', '-')}`);
      await page.keyboard.press('Escape');
      await expect(dialog).toBeHidden();
      await expect(trigger).toBeFocused();
      assert.deepEqual(fixture.mutations, []);
      await trigger.click();
      await expect(run).toBeEnabled();
      if (mode === 'run refused') fixture.behavior.lifecycleRefusals.set(runPath, 'The daemon refused the run.');
      if (mode === 'changed source') fixture.records.get(`${source}/${id}`).revision = 'changed';
      await (mode === 'move' ? dialog.getByRole('button', { name: 'Move only' }) : run).click();
      if (mode === 'changed source') {
        await expect(dialog.getByRole('alert')).toContainText('The source ticket changed');
        assert.deepEqual(fixture.mutations, []);
        return;
      }
      await expect.poll(() => new URL(page.url()).hash).toBe(`#/t/${id}`);
      await expect.poll(() => fixture.requests.includes(chainRead)).toBe(true);
      await expect(dialog).toBeHidden();
      if (mode === 'setup') await expect(page.getByRole('button', { name: 'Set up and run', exact: true })).toBeVisible();
      if (queues) await expect(page.getByRole('button', { name: 'Unqueue', exact: true })).toBeVisible();
      if (mode === 'queue') await expect(page.getByText(`${id}: Moved here. Queued.`, { exact: true })).toBeVisible();
      if (mode === 'changed settings') await expect(page.getByText('Ticket moved here. Run settings changed.', { exact: false })).toBeVisible();
      if (mode === 'run refused') await expect(page.getByText('Ticket moved here. The daemon refused the run.', { exact: true })).toBeVisible();
      assert.deepEqual(fixture.mutations.map(m => m.path), queues ? [claimPath, runPath] : [claimPath]);
      assert.equal(fixture.records.get(`primary/${id}`).status, queues ? 'todo' : 'open');
      assert.equal(fixture.requests.filter(r => r === 'POST ' + runPath).length, queues || mode === 'run refused' ? 1 : 0);
    }, { records: [starting], claimOverrides: mode === 'changed settings' ? { branch: 'different-branch' } : {} });
  });

  for (const [action, width, theme] of [
    ['Move & run', 1280, 'dark'], ['Move only', 320, 'light'],
  ]) test(`secondary handoff: edit settings and ${action.toLowerCase()}`, async t => {
    const starting = record({ agent_override: true, base_branch: 'main', ...(action === 'Move & run' ? {
      agent: '', run_preview: { kind: 'check', stages: ['plan'], saved_agent: 'fixture-agent' },
    } : {}) });
    await withPage(t, width, theme, async (page, fixture) => {
      await openTicket(page, id, source);
      await page.getByRole('button', { name: 'Run here…', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: `Run ${id} here`, exact: true });
      const workflow = dialog.getByLabel('workflow', { exact: true });
      const edit = dialog.getByRole('button', { name: 'Edit', exact: true });
      const reset = dialog.getByRole('button', { name: 'Reset', exact: true });
      const run = dialog.getByRole('button', { name: 'Move & run', exact: true });
      await edit.click();
      await expect(workflow).toBeFocused();
      await expect(workflow).toHaveValue('standard');
      await workflow.selectOption('expedited');
      await expect(dialog.getByText('starts at ship', { exact: true })).toBeVisible();
      await expect(dialog.getByRole('status')).toContainText('1 change');
      await reset.click();
      await expect(workflow).toHaveValue('standard');
      await expect(reset).toBeHidden();
      await expect(dialog.getByText('starts at plan', { exact: true })).toBeVisible();
      await workflow.selectOption('expedited');
      await dialog.getByLabel('path', { exact: true }).fill('');
      await expect(run).toBeDisabled();
      const queues = action === 'Move & run';
      if (queues) {
        await dialog.getByLabel('path', { exact: true }).fill('/fixtures/local-repository');
        await dialog.getByRole('button', { name: /^agent fixture-agent$/ }).click();
        await dialog.getByRole('option', { name: /default \(per stage\)/ }).click();
        await dialog.getByLabel('branch', { exact: true }).fill('');
        await dialog.getByLabel('base', { exact: true }).fill('release');
        await dialog.getByText('Notifications', { exact: true }).click();
        await dialog.getByRole('button', { name: 'Off', exact: true }).click();
        await dialog.getByRole('button', { name: 'done', exact: true }).click();
        await dialog.getByRole('button', { name: 'desktop', exact: true }).click();
        await expect(run).toBeEnabled();
      }
      if (captureDirectory) await mobileCapture(page, width, theme, `handoff-edit-${width}`);
      await dialog.getByRole('button', { name: 'Done', exact: true }).click();
      await expect(dialog.getByText('expedited', { exact: true })).toBeVisible();
      assert.deepEqual(fixture.mutations, []);
      await dialog.getByRole('button', { name: action, exact: true }).click();
      await expect(dialog).toBeHidden();
      await expect.poll(() => fixture.records.get(`primary/${id}`)?.status).toBe(queues ? 'todo' : 'open');
      await expect.poll(() => fixture.requests.includes(chainRead)).toBe(true);
      assert.deepEqual(fixture.mutations.map(m => m.path), queues ? [claimPath, runPath] : [claimPath]);
      assert.deepEqual(fixture.mutations[0].body, { revision: 'reviewed', settings: queues
        ? { pipeline: 'expedited', agent: '', path: '/fixtures/local-repository', branch: '', base_branch: 'release', notify: ['done'], notify_channels: ['desktop'] }
        : { pipeline: 'expedited', path: '' } });
    }, { records: [starting], config: { pipelines: ['expedited', 'standard'],
      pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'] }, { name: 'expedited', stages: ['ship'] }],
      channels: ['desktop'], default_channels: ['desktop'] } });
  });

  test('secondary handoff: move and set up when the saved workflow is missing', async t => {
    const starting = record({ pipeline: 'other-machine', run_preview: { error: 'unknown pipeline' } });
    await withPage(t, 390, 'dark', async (page, fixture) => {
      await openTicket(page, id, source);
      await page.getByRole('button', { name: 'Run here…', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: `Run ${id} here`, exact: true });
      const setup = dialog.getByRole('button', { name: 'Move & set up', exact: true });
      await expect(setup).toBeFocused();
      await expect(dialog.getByRole('alert')).toContainText('Workflow other-machine isn’t configured');
      await dialog.getByRole('button', { name: 'Edit', exact: true }).click();
      const workflow = dialog.getByLabel('workflow', { exact: true });
      await expect(workflow.locator('option:checked')).toHaveText('other-machine (stored)');
      await workflow.selectOption({ value: '' });
      await expect(dialog.getByRole('button', { name: 'Move & run', exact: true })).toBeEnabled();
      await dialog.getByRole('button', { name: 'Reset', exact: true }).click();
      await setup.click();
      await expect(page.getByRole('button', { name: 'Set up and run', exact: true })).toBeVisible();
      const setupWorkflow = page.locator('#init-pipeline');
      await expect(setupWorkflow.locator('option:checked')).toHaveText('Choose a workflow');
      await setupWorkflow.selectOption('pipeline:standard');
      await expect(setupWorkflow).toHaveValue('pipeline:standard');
      await expect.poll(() => fixture.requests.includes(chainRead)).toBe(true);
      assert.deepEqual(fixture.mutations.map(m => [m.path, m.body]), [[claimPath, { revision: 'reviewed' }]]);
      assert.equal(fixture.records.get(`primary/${id}`).status, 'open');
    }, { records: [starting] });
  });

  for (const [column, action] of [
    ['open'], ['done'], ['cancelled'],
    ['in_progress', 'Move & run'], ['in_progress', 'Move only'], ['in_progress', 'Move & set up'],
  ]) test(`secondary handoff: drop on ${column}${action ? ' / ' + action : ''}`, async t => {
    await withPage(t, 1920, 'dark', async (page, fixture) => {
      const card = page.locator(`#col-human_review [data-ticket-id="${source}/${id}"]`);
      const target = page.locator(`#col-${column}`);
      const dialog = page.locator('#move-run');
      const drag = async () => {
        await expect(card).toBeVisible();
        const start = await card.boundingBox(), end = await target.boundingBox();
        assert.ok(start && end);
        await page.mouse.move(start.x + start.width / 2, start.y + 35);
        await page.mouse.down();
        await page.mouse.move(start.x + start.width / 2 + 12, start.y + 20, { steps: 5 });
        await page.waitForFunction(() => Alpine.$data(document.body)._dragging);
        const x = end.x + end.width / 2, y = end.y + end.height - 64;
        await page.mouse.move(x, y, { steps: 30 });
        await page.mouse.move(x + 1, y);
        await page.mouse.up();
        await page.waitForFunction(() => !Alpine.$data(document.body)._dragging);
        if (column === 'in_progress') await expect(dialog.getByRole('heading', { name: `Run ${id} here` })).toBeVisible();
      };
      await drag();
      if (column !== 'in_progress') {
        await expect(dialog).toBeHidden();
        if (column === 'cancelled') await page.getByRole('button', { name: 'Expand Cancelled column' }).click();
        await expect(target.locator(`[data-ticket-id="${source}/${id}"]`)).toBeVisible();
        assert.deepEqual(fixture.mutations.map(({ path, body }) => [path, body]), [
          [`/api/sources/${source}/tickets/${id}/move`, { status: column }],
        ]);
        assert.ok(!fixture.records.has(`primary/${id}`));
        return;
      }
      await expect(dialog).toHaveAttribute('aria-modal', 'true');
      if (captureDirectory) await mobileCapture(page, 1920, 'dark', `handoff-drop-${column}`);
      assert.deepEqual(fixture.mutations, []);
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await expect(dialog).toBeHidden();
      await expect(card).toBeFocused();
      assert.deepEqual(fixture.mutations, []);
      await drag();
      const boardURL = page.url();
      await dialog.getByRole('button', { name: action, exact: true }).click();
      const queued = action === 'Move & run';
      await expect.poll(() => fixture.records.get(`primary/${id}`)?.status).toBe(queued ? 'todo' : 'open');
      const moved = page.locator(`#col-${queued ? 'in_progress' : 'open'} [data-ticket-id="${id}"]`);
      await expect(dialog).toBeHidden();
      if (action === 'Move & set up') {
        const setup = page.getByRole('dialog').getByRole('button', { name: 'Set up and run', exact: true });
        await expect(setup).toBeVisible();
        await page.keyboard.press('Escape');
        await expect(setup).toBeHidden();
      }
      await expect(moved).toBeVisible();
      assert.equal(page.url(), boardURL);
      assert.equal(await page.evaluate(() => Alpine.$data(document.body).selectedTicket), null);
      await moved.click();
      await expect.poll(() => new URL(page.url()).hash).toBe(`#/t/${id}`);
      await expect.poll(() => fixture.requests.includes(chainRead)).toBe(true);
    }, { records: [record({ kontora: action !== 'Move & set up', move_statuses: ['open', 'done', 'cancelled'] })] });
  });

  for (const width of [390, 1280]) test(`secondary status picker at ${width}px`, async t => {
    await withPage(t, width, 'dark', async (page, fixture) => {
      await openTicket(page, id, source);
      if (width < 700) {
        await page.locator('.mobile-ticket-status-line').getByRole('button', { name: /Set status$/ }).click();
        const picker = page.getByRole('dialog', { name: 'Set status', exact: true });
        await expect(picker.getByRole('button', { name: 'Queued', exact: true })).toHaveCount(0);
        await picker.getByRole('button', { name: 'Done', exact: true }).click();
      } else {
        await page.getByRole('banner').getByRole('button', { name: /\. Set status$/ }).click();
        const picker = page.getByRole('menu', { name: 'Move to', exact: true });
        await expect(picker.getByRole('menuitemradio', { name: 'Queued', exact: true })).toHaveCount(0);
        await picker.getByRole('menuitemradio', { name: 'Done', exact: true }).click();
      }
      await expect.poll(() => fixture.records.get(`${source}/${id}`).status).toBe('done');
      await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).selectedTicket?.status)).toBe('done');
      assert.equal(new URL(page.url()).hash, `#/s/${source}/t/${id}`);
      assert.equal(fixture.records.get(`primary/${id}`).status, 'open');
      assert.deepEqual(fixture.mutations.map(m => m.path), [`/api/sources/${source}/tickets/${id}/move`]);
    }, { records: [ticket(id, 'Local namesake'), record({ can_claim: false, move_statuses: ['open', 'done'] })] });
  });
});

test('desktop status menu supports keyboard selection and separates custom statuses', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const trigger = page.getByRole('button', { name: 'In progress. Set status', exact: true });
    const menu = page.getByRole('menu', { name: 'Move to', exact: true });
    const option = name => menu.getByRole('menuitemradio', { name, exact: true });
    await trigger.focus();
    await page.keyboard.down('Enter');
    await expect(option('Open')).toBeFocused();
    await page.keyboard.down('Enter');
    await page.keyboard.up('Enter');
    await expect(option('Open')).toBeFocused();
    assert.deepEqual(fixture.mutations, []);
    await page.keyboard.press('Escape');
    await trigger.press('ArrowDown');
    await expect(option('Open')).toBeFocused();
    await expect(option('In progress')).toHaveAttribute('aria-checked', 'true');
    await expect(menu.getByRole('separator')).toBeVisible();
    await page.keyboard.press('ArrowDown');
    await expect(option('Queued')).toBeFocused();
    await page.keyboard.press('End');
    await expect(option('Needs review')).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(menu).toBeHidden();
    await expect(trigger).toBeFocused();
    assert.deepEqual(fixture.mutations, []);
    await trigger.press('ArrowUp');
    await expect(option('Needs review')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(menu).toBeHidden();
    await expect.poll(() => fixture.records.get('primary/kon-draft').status).toBe('needs_review');
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-draft'))).toBe(false);
    await expect(page.getByRole('button', { name: /Needs review\. Set status/i })).toBeVisible();
    assert.deepEqual(fixture.mutations.map(({ path, body }) => [path, body]), [
      ['/api/tickets/kon-draft/move', { status: 'needs_review' }],
    ]);
  }, { ticket: { status: 'in_progress' }, config: { custom_statuses: ['needs_review'] } });
});

for (const outcome of ['run', 'queue', 'blocker']) test(`desktop Run confirmation: ${outcome}`, async t => {
  const id = 'kon-draft';
  const blocker = ticket('kon-blocker', 'Open dependency');
  const finished = ticket('kon-reviewed', 'Reviewed dependency', { status: 'human_review' });
  const blocked = outcome !== 'run';
  const deps = blocked ? [blocker, finished].map(({ id, title, source, status }) => ({ id, title, source, status })) : [];
  const branch = 'fixture/add-exa';
  const repo = '/fixtures/astra-l';
  const buttonLabel = blocked ? 'Queue' : 'Run';
  const runPath = `/api/tickets/${outcome === 'blocker' ? blocker.id : id}/run`;
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, id);
    const trigger = page.getByRole('button', { name: 'Run…', exact: true });
    const dialog = page.getByRole('dialog', { name: `Run ${id}`, exact: true });
    const primary = dialog.getByRole('button', { name: buttonLabel, exact: true });
    const header = page.getByRole('banner');
    const status = header.getByRole('button', { name: 'Open. Set status', exact: true });
    await expect(status).toHaveAttribute('aria-expanded', 'false');
    await header.getByRole('button', { name: 'More actions', exact: true }).click();
    const menu = header.getByRole('menu');
    await expect(menu.getByRole('menuitem', { name: 'Copy ID', exact: true })).toBeVisible();
    await expect(menu.getByRole('menuitem', { name: /^(Move to|Set status to)/ })).toHaveCount(0);
    await page.keyboard.press('Escape');
    if (blocked) {
      const depends = page.getByRole('region', { name: 'Depends on', exact: true });
      await expect(depends.getByText('1 of 2 done', { exact: true })).toBeVisible();
      await expect(depends.getByText('Waits for', { exact: true })).toBeVisible();
      await expect(depends.getByRole('button', { name: finished.id, exact: true })).toBeVisible();
    }
    await trigger.click();
    await expect(dialog).toBeVisible();
    await expect(primary).toBeFocused();
    for (const text of ['plan', 'code', 'push-pr', 'fixture-agent', branch, repo]) {
      await expect(dialog.getByText(text, { exact: true })).toBeVisible();
    }
    const waits = dialog.getByText('Waits for ' + blocker.id, { exact: true });
    if (blocked) await expect(waits).toBeVisible();
    else await expect(waits).toBeHidden();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
    await trigger.click();
    await page.getByRole('heading', { name: 'Add Exa', exact: true }).click();
    await expect(dialog).toBeHidden();
    assert.ok(!fixture.requests.includes('POST ' + runPath));
    await trigger.click();
    await (outcome === 'blocker' ? dialog.getByRole('button', { name: 'Run kon-blocker first', exact: true }) : primary).click();
    const toast = outcome === 'blocker' ? 'kon-blocker: Run requested' : outcome === 'queue' ? 'kon-draft: Queued' : 'kon-draft: Run requested';
    await expect(page.getByText(toast, { exact: true })).toBeVisible();
    assert.equal(fixture.requests.filter(r => r === 'POST ' + runPath).length, 1);
    await expect(dialog).toBeHidden();
    await expect(page.locator('[x-show="initModal"]:visible')).toHaveCount(0);
    assert.ok(!fixture.requests.some(r => r.startsWith('POST ') && r.endsWith('/init')));
    if (outcome === 'queue') await expect(page.getByText('Queued. Waiting for kon-blocker')).toBeVisible();
  }, { ticket: { title: '[astra-l] Add Exa', path: repo, branch, stages: ['plan', 'code', 'push-pr'], deps,
    blockers: blocked ? [blocker.id] : [], ready: !blocked }, records: [blocker, finished],
    chains: blocked ? { [id]: { id, verdict: 'blocked', nodes: [{ ...deps[0], direction: 'upstream', holds_chain: true }] } } : {} });
});

for (const [label, ticketFields] of [
  ['an imported ticket', { kontora: false }],
  ['a scheduled ticket', { scheduled_at: '2099-01-01T10:00:00Z' }],
]) test(`desktop Run opens the start form for ${label}`, async t => {
  await withPage(t, 1280, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await page.getByRole('button', { name: 'Run…', exact: true }).click();
    await expect(page.getByRole('dialog', { name: 'Run kon-draft', exact: true })).toBeHidden();
    await expect(page.getByRole('dialog').getByRole('button', { name: 'Set up and run', exact: true })).toBeVisible();
    assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/run'));
  }, { ticket: ticketFields });
});

test('desktop Unqueue moves a queued ticket to Open', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await expect(page.locator('.status-chip[data-status="todo"]:visible')).toHaveText('queued');
    await expect(page.getByText('Queued. Waiting for kon-blocker')).toBeVisible();
    await page.getByRole('button', { name: 'Unqueue', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Run…', exact: true })).toBeEnabled();
    assert.deepEqual(fixture.mutations.find(m => m.path === '/api/tickets/kon-draft/move')?.body, { status: 'open' });
    assert.equal(fixture.records.get('primary/kon-draft').status, 'open');
  }, { ticket: { status: 'todo', blockers: ['kon-blocker'], ready: false } });
});

test('desktop Run confirmation ignores repeated Enter until the next deliberate press', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const trigger = page.getByRole('button', { name: 'Run…', exact: true });
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    await trigger.focus();
    await page.keyboard.down('Enter');
    await expect(dialog.getByRole('button', { name: 'Run', exact: true })).toBeFocused();
    let reviewed = false;
    try {
      const initialReads = fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft').length;
      await page.keyboard.down('Enter');
      await page.keyboard.up('Enter');
      await expect(dialog.getByRole('button', { name: 'Run', exact: true })).toBeEnabled();
      assert.equal(fixture.requests.filter(r => r === 'GET /api/tickets/kon-draft').length, initialReads);
      assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/run'));
      reviewed = true;
    } finally { if (!reviewed) await page.keyboard.up('Enter'); }
    await page.keyboard.press('Enter');
    await expect.poll(() => fixture.requests.filter(r => r === 'POST /api/tickets/kon-draft/run').length).toBe(1);
  });
});

test('desktop Run confirmation waits for a Branch save before showing the preview', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const settings = await openRunSettings(page);
    const branch = settings.getByRole('textbox', { name: 'Branch', exact: true });
    await expect(branch).toBeVisible();
    const held = deferred();
    fixture.behavior.editWait = held.promise;
    try {
      await branch.fill('after-save');
      await page.getByRole('button', { name: 'Run…', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
      await expect(dialog.getByRole('status')).toHaveText('Reading saved run settings…');
      await expect(dialog.getByRole('button', { name: 'Run', exact: true })).toBeDisabled();
      held.resolve();
      await expect(dialog.getByText('after-save', { exact: true })).toBeVisible();
      await expect(dialog.getByText('before-save', { exact: true })).toBeHidden();
      await dialog.getByRole('button', { name: 'Run', exact: true }).click();
      await expect.poll(() => fixture.requests.includes('POST /api/tickets/kon-draft/run')).toBe(true);
    } finally { held.resolve(); }
  }, { ticket: { branch: 'before-save' } });
});

test('desktop Run confirmation reports when the saved Branch no longer matches the preview', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await page.getByRole('button', { name: 'Run…', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    await expect(dialog.getByText('reviewed-branch', { exact: true })).toBeVisible();
    fixture.records.get('primary/kon-draft').branch = 'new-branch';
    await dialog.getByRole('button', { name: 'Run', exact: true }).click();
    await expect(dialog.getByRole('alert')).toContainText('This ticket changed.');
    await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused();
    assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/run'));
  }, { ticket: { branch: 'reviewed-branch' } });
});

test('desktop Run confirmation names a removed pipeline and allows a saved stage to be corrected', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    await page.getByRole('button', { name: 'Run…', exact: true }).click();
    await expect(dialog.getByRole('alert')).toContainText('Unknown pipeline');
    await expect(dialog.getByText('Single run, no stages', { exact: true })).toBeHidden();
    await expect(dialog.getByRole('button', { name: 'Run', exact: true })).toBeDisabled();
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    const stage = (await openRunSettings(page)).getByRole('combobox', { name: 'Start at stage', exact: true });
    await expect(stage).toHaveValue('removed-stage');
    await stage.selectOption('code');
    await expect.poll(() => fixture.mutations.find(m => m.path.endsWith('/set-stage'))?.body).toEqual({ stage: 'code' });
    assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/run'));
  }, { ticket: { stage: 'removed-stage', stages: ['code'], run_preview: { error: 'Unknown pipeline "removed".' } } });
});

test('desktop Run confirmation wraps a long blocker and setup Cancel returns focus', async t => {
  const blocker = ticket(longID, 'Imported prerequisite', { kontora: false });
  const deps = [{ id: longID, title: blocker.title, status: blocker.status }];
  await withPage(t, 768, 'dark', async page => {
    await openTicket(page, 'kon-draft');
    const trigger = page.getByRole('button', { name: 'Run…', exact: true });
    const depends = page.getByRole('region', { name: 'Depends on', exact: true });
    await inViewport(depends.getByRole('button', { name: `Run ${longID}…`, exact: true }));
    await trigger.click();
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    await expect(dialog.getByRole('button', { name: 'Queue', exact: true })).toBeFocused();
    await inViewport(dialog.getByRole('button', { name: 'Cancel', exact: true }));
    await inViewport(dialog.getByRole('button', { name: `Run ${longID} first`, exact: true }));
    await dialog.getByRole('button', { name: `Run ${longID} first`, exact: true }).press('Enter');
    const setup = page.locator('[data-dialog-layer="init"]');
    await expect(setup).toBeVisible();
    await setup.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(trigger).toBeFocused();
  }, { ticket: { deps, blockers: [longID] }, records: [blocker],
    chains: { 'kon-draft': { id: 'kon-draft', verdict: 'blocked', nodes: [{ ...deps[0], direction: 'upstream', holds_chain: true }] } } });
});

test('desktop board never accepts a waiting card over Done', async t => {
  await withPage(t, 1920, 'dark', async (page, fixture) => {
    const card = page.locator('#col-in_progress [data-ticket-id="kon-draft"]');
    const done = page.locator('#col-done');
    await expect(card).toBeVisible();
    const start = await card.boundingBox(), end = await done.boundingBox();
    assert.ok(start && end);
    await page.mouse.move(start.x + start.width / 2, start.y + 35);
    await page.mouse.down();
    try {
      await page.mouse.move(start.x + start.width / 2 + 12, start.y + 20, { steps: 5 });
      await page.waitForFunction(() => Alpine.$data(document.body)._dragging);
      await page.mouse.move(end.x + end.width / 2, end.y + end.height - 64, { steps: 30 });
      await page.mouse.move(end.x + end.width / 2 + 1, end.y + end.height - 64);
      await expect(card).toBeAttached();
      await expect(done.locator('[data-ticket-id="kon-draft"]')).toHaveCount(0);
    } finally { await page.mouse.up(); }
    await page.waitForFunction(() => !Alpine.$data(document.body)._dragging);
    assert.deepEqual(fixture.mutations, []);
  }, { ticket: { status: 'paused', graph_execution: { wait_authority: true, wait: { id: 'wait', kind: 'timer', phase: 'pending' } } } });
});

test('desktop needs-input cards lead the column, filter, and open a read-only Session', async t => {
  const active = { status: 'in_progress', execution_active: true };
  const oldest = ticket('kon-wait-old', 'Oldest question', { ...active, started_at: stamp,
    waiting_for_input: true, waiting_since: '2026-10-01T10:01:00Z', waiting_question: 'Which fixture should I use?' });
  const newer = ticket('kon-wait-new', 'Newer question', { ...active, started_at: '2026-10-01T10:02:00Z',
    waiting_for_input: true, waiting_since: '2026-10-01T10:03:00Z', waiting_question: 'Can I continue?' });
  const running = ticket('kon-running', 'Running without a question', { ...active, started_at: '2026-10-01T10:04:00Z' });
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    const column = page.locator('#col-in_progress');
    const titles = column.locator('.kt-card .card-title');
    const unfiltered = [oldest.title, newer.title, running.title];
    const card = column.locator(`.kt-card.is-waiting[data-ticket-id="${oldest.id}"]`);
    const question = card.locator('.card-ask-q');
    const reply = card.locator('.card-ask-reply');
    await expect(titles).toHaveText(unfiltered);
    await expect(column.locator('.kt-card.is-waiting')).toHaveCount(2);
    await expect(question).toHaveText(oldest.waiting_question);
    await expect(card.locator(`[data-since="${oldest.waiting_since}"]`)).toBeVisible();
    await expect(reply).toHaveAccessibleName(`Reply to ${oldest.id}`);

    // The top card's 2px outer halo must fit inside the column's overflow clip, even with no motion.
    await expect(card).toHaveCSS('box-shadow', /^(?!.*\binset\b).*\b0px 0px 0px 2px\b/);
    const { clearance, animations } = await card.evaluate(el => {
      const scroller = el.closest('.board-column-cards');
      const clip = scroller.getBoundingClientRect();
      const box = el.getBoundingClientRect();
      const left = clip.left + scroller.clientLeft;
      return {
        clearance: { top: box.top - clip.top - scroller.clientTop, left: box.left - left,
          right: left + scroller.clientWidth - box.right },
        animations: el.getAnimations({ subtree: true }).map(animation => animation.animationName).filter(Boolean),
      };
    });
    assert.ok(Object.values(clearance).every(gap => gap >= 2), `Halo clearance: ${JSON.stringify(clearance)}`);
    assert.deepEqual(animations, [], 'The waiting card is still with reduced motion');

    const pill = page.locator('.col-head[data-status="in_progress"] .col-head-attn');
    const filters = () => new URL(page.url()).searchParams.get('filters');
    await expect(pill).toHaveAttribute('aria-pressed', 'false');
    await pill.click();
    await expect(pill).toHaveAttribute('aria-pressed', 'true');
    await expect.poll(filters).toBe('is:needs-input');
    await expect(titles).toHaveText([oldest.title, newer.title]);
    await pill.click();
    await expect(pill).toHaveAttribute('aria-pressed', 'false');
    await expect.poll(filters).toBe(null);
    await expect(titles).toHaveText(unfiltered);

    // An ordinary visit remembers Notes; Reply must explicitly select Session instead.
    await openTicket(page, oldest.id);
    const detail = page.locator('[data-ticket-detail]');
    const tabs = detail.locator('[data-ticket-tabs]');
    const notes = tabs.getByRole('button', { name: 'Notes', exact: true });
    await notes.click();
    await expect(notes).toHaveAttribute('aria-pressed', 'true');
    await backToBoard(page);

    await reply.focus();
    const revised = 'Should I use the updated fixture?';
    fixture.records.get(`primary/${oldest.id}`).waiting_question = revised;
    await parityTicketEvent(page, fixture, oldest.id);
    await expect(question).toHaveText(revised);
    await expect(reply).toBeFocused();

    const earlierSockets = fixture.sockets.length;
    await reply.click();
    await page.waitForURL(url => url.hash === `#/t/${oldest.id}`);
    await expect(tabs.getByRole('button', { name: 'Session', exact: true })).toHaveAttribute('aria-pressed', 'true');
    await expect(tabs.getByRole('button', { name: 'Watching · take over', exact: true })).toHaveAttribute('aria-pressed', 'false');
    await expect.poll(() => fixture.sockets.slice(earlierSockets).map(url => url.pathname)).toContain(`/ws/terminal/${oldest.id}`);
    assert.ok(fixture.sockets.every(url => !url.searchParams.has('rw')), 'Reply must not take over terminal input');
    assert.deepEqual(fixture.mutations, []);
  }, { onlyRecords: true, reducedMotion: 'reduce', records: [running, newer, oldest] });
});

test('desktop legacy review keeps the disabled Reviewing action while Plannotator runs', async t => {
  await withPage(t, 1280, 'dark', async page => {
    await openTicket(page, 'kon-draft');
    const header = page.getByRole('banner');
    const review = header.getByRole('button', { name: 'Review diff in Plannotator', exact: true });
    const reviewing = header.getByRole('button', { name: 'Reviewing…', exact: true });
    const emit = event => page.evaluate(name => window.__fixtureSSE.filter(s => !s.closed && s.url === '/api/events')
      .forEach(s => s.emit(name, { ticket_id: 'kon-draft' })), event);
    await expect(review).toBeEnabled();
    await emit('plannotator_started');
    await expect(reviewing).toBeVisible();
    await expect(reviewing).toBeDisabled();
    await expect(header.getByRole('button', { name: /^Run again/ })).toHaveCount(0);
    await emit('plannotator_finished');
    await expect(review).toBeEnabled();
  }, { ticket: { status: 'human_review' } });
});

test('desktop queued detail can request Run now without unqueueing', async t => {
  await withPage(t, 1280, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await expect(page.getByText('Queued.', { exact: true })).toBeVisible();
    await page.getByRole('banner').getByRole('button', { name: 'More actions', exact: true }).click();
    await page.getByRole('menuitem', { name: 'Run now', exact: true }).click();
    await expect.poll(() => fixture.requests.includes('POST /api/tickets/kon-draft/run')).toBe(true);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-draft'))).toBe(false);
    assert.ok(!fixture.requests.includes('POST /api/tickets/kon-draft/move'));
  }, { ticket: { status: 'todo', ready: true } });
});

test('phone polished running Ticket shows stage state and opens Live with a disabled Send', async t => {
  const body = '# Review the build\n\n' + 'A long running ticket description. '.repeat(20);
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-live');
    const detail = mobileDetail(page);
    await expect(detail.getByRole('heading', { level: 1 })).toHaveText('Review the build');
    await expect(detail.locator('.mobile-description-copy h1')).toBeHidden();
    await expect(detail.locator('.mobile-ticket-identity')).toHaveText(/kon-live\s*In progress/);
    await expect(detail.locator('.mobile-detail-tabs button')).toHaveText(['Ticket', 'Output', 'Notes', /^Changes(?:\s*\d+)?$/]);
    await expect(detail.locator('.mobile-detail-tabs .mobile-ticket-pulse')).toBeVisible();
    const stages = detail.locator('.mobile-ios-running-stages');
    await expect(stages.locator('[data-stage-state="done"] small')).toHaveText('45s');
    await expect(stages.locator('[data-stage-state="running"] small')).toHaveText('Needs input');
    await expect(stages.locator('[data-stage-state="queued"] small')).toHaveText('');
    const more = detail.getByRole('button', { name: 'Show more', exact: true });
    await more.click();
    await expect(detail.getByRole('button', { name: 'Show less', exact: true })).toHaveAttribute('aria-expanded', 'true');
    await expect(detail.locator('.mobile-ticket-question').getByText('Which fixture?', { exact: true })).toBeVisible();
    await expect(detail.getByRole('button', { name: 'Reply', exact: true })).toBeVisible();
    assert.equal(fixture.sockets.length, 0);
    await detail.getByRole('button', { name: 'Watch live', exact: true }).click();
    await expect(detail.getByRole('button', { name: 'Live', exact: true })).toHaveAttribute('aria-pressed', 'true');
    await expect(detail.getByRole('button', { name: 'Pause', exact: true })).toHaveCount(1);
    await expect(detail.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
    await expect(detail.getByRole('button', { name: 'Type in terminal', exact: true })).toBeVisible();
    await expect(detail.getByRole('button', { name: 'Ticket menu', exact: true })).toBeVisible();
    await terminalGridFits(page, fixture, 8);
    assert.deepEqual(fixture.mutations, []);
  }, { height: 844, records: [ticket('kon-live', '[f] Review the build', { status: 'in_progress', stage: 'code', stages: ['plan', 'code', 'test'],
    started_at: stamp, body, description: body, waiting_for_input: true, waiting_question: 'Which fixture?',
    history: [{ stage: 'plan', run: 0, started_at: '2026-10-01T09:59:15Z', completed_at: stamp, exit_code: 0 }] })] });
});

for (const blocked of [false, true]) test(`phone polished Run sheet reviews ${blocked ? 'blocked' : 'unblocked'} saved settings before requesting pickup`, async t => {
  const blocker = ticket('kon-blocker', 'Prepare fixture');
  const ref = { id: blocker.id, title: blocker.title, status: blocker.status, source: 'primary' };
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const detail = mobileDetail(page);
    await expect(detail.locator('[data-detail-metadata]')).toHaveCount(0);
    const settings = detail.getByRole('button', { name: /^Run settings\b/ });
    await settings.click();
    const settingsDialog = page.getByRole('dialog', { name: 'Run settings', exact: true });
    await expect(settingsDialog.getByLabel('Workflow', { exact: true })).toHaveValue('standard');
    await page.keyboard.press('Escape');
    await expect(settings).toBeFocused();
    const menu = detail.getByRole('button', { name: 'Ticket menu', exact: true });
    await menu.click();
    const actions = page.getByRole('dialog', { name: 'Ticket actions' });
    for (const name of ['Refresh ticket', 'Set status', 'Assistant', 'Board', 'More']) await expect(actions.getByRole('button', { name, exact: true })).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(menu).toBeFocused();
    if (blocked) {
      const card = detail.getByRole('region', { name: 'Dependencies' });
      await expect(card.getByRole('heading')).toHaveText('Waits for 1 ticket');
      await expect(card.getByText('0 of 1 done')).toBeVisible();
      await expect(card.getByRole('button', { name: 'Run kon-blocker', exact: true })).toBeEnabled();
    }
    const trigger = detail.getByRole('button', { name: 'Run…', exact: true });
    await trigger.click();
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    const commit = dialog.getByRole('button', { name: blocked ? 'Queue' : 'Run', exact: true });
    await expect(commit).toBeEnabled();
    await expect(dialog.getByText('reviewed-branch', { exact: true })).toBeVisible();
    await expect(dialog.getByText('Waits for kon-blocker', { exact: true })).toBeVisible({ visible: blocked });
    await expect(dialog.getByRole('button', { name: 'Run kon-blocker first', exact: true })).toBeVisible({ visible: blocked });
    assert.deepEqual(fixture.pickupRequests, []);
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(trigger).toBeFocused();
    await trigger.click();
    await expect(commit).toBeEnabled();
    if (!blocked) fixture.records.get('primary/kon-draft').branch = 'changed-after-review';
    await commit.click();
    if (blocked) {
      await expect.poll(() => fixture.pickupRequests).toEqual([{ id: 'kon-draft', action: 'run' }]);
      await expect(dialog).toBeHidden();
    } else {
      await expect(dialog.getByRole('alert')).toContainText('This ticket changed.');
      assert.deepEqual(fixture.pickupRequests, []);
    }
  }, { height: 844, ticket: { branch: 'reviewed-branch', ...(blocked ? { blockers: [blocker.id], deps: [ref] } : {}) }, records: [blocker],
    chains: blocked ? { 'kon-draft': { id: 'kon-draft', verdict: 'blocked', nodes: [{ ...ref, direction: 'upstream', holds_chain: true }] } } : {} });
});

test('phone polished Run blocker first requests pickup only for the prerequisite', async t => {
  const blocker = ticket('kon-blocker', 'Prepare fixture');
  const ref = { id: blocker.id, title: blocker.title, status: blocker.status, source: 'primary' };
  await withPage(t, 390, 'dark', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    await mobileDetail(page).getByRole('button', { name: 'Run…', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Run kon-draft', exact: true });
    await dialog.getByRole('button', { name: 'Run kon-blocker first', exact: true }).click();
    await expect.poll(() => fixture.pickupRequests).toEqual([{ id: 'kon-blocker', action: 'run' }]);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-blocker'))).toBe(false);
    await expect(dialog).toBeHidden();
    await expect(mobileDetail(page).locator('.mobile-ticket-id')).toHaveText('kon-draft');
  }, { ticket: { blockers: [blocker.id], deps: [ref] }, records: [blocker],
    chains: { 'kon-draft': { id: 'kon-draft', verdict: 'blocked', nodes: [{ ...ref, direction: 'upstream', holds_chain: true }] } } });
});

for (const [label, endpoint] of [['Approve', 'move'], ['Send back', 'retry']]) test(`phone polished review ${label} keeps its lifecycle command`, async t => {
  await withPage(t, 390, 'light', async (page, fixture) => {
    await openTicket(page, 'kon-draft');
    const bar = mobileDetail(page).locator('.mobile-detail-actions:visible');
    await expect(bar.getByRole('button')).toHaveText(['Approve', 'Send back']);
    await bar.getByRole('button', { name: label, exact: true }).click();
    await expect.poll(() => fixture.mutations.map(m => m.path)).toEqual(['/api/tickets/kon-draft/' + endpoint]);
    await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).lifecycleBusy('kon-draft'))).toBe(false);
    if (endpoint === 'move') assert.deepEqual(fixture.mutations[0].body, { status: 'done' });
  }, { ticket: { status: 'human_review', stage: 'code' } });
});

test('phone Ticket tab links to its parent from a deep link', async t => {
  const parent = ticket('kon-parent', 'Parent fixture');
  await withPage(t, 390, 'light', async page => {
    await routeTo(page, '#/t/kon-draft');
    await mobileDetail(page).getByRole('button', { name: /^Related\b/ }).tap();
    await page.getByRole('dialog', { name: 'Related', exact: true }).getByRole('button', { name: /Parent fixture kon-parent/ }).tap();
    await expect(mobileDetail(page).locator('.mobile-ticket-title')).toHaveText(parent.title);
    await ready(page);
  }, { hasTouch: true, ticket: { parent: { id: parent.id, title: parent.title, status: parent.status } }, records: [parent] });
});

test('desktop board header controls are 30px and slash focuses the filter', async t => {
  await withPage(t, 1800, 'dark', async page => {
    const header = page.locator('.desktop-header:visible');
    const filter = header.getByRole('textbox', { name: 'Search tickets', exact: true });
    await expect(filter).toBeVisible();
    assert.equal((await header.boundingBox()).height, 52);
    for (const name of ['Open command palette', 'Filter', /^\d+ running$/, 'Assistant', 'Cycle theme', 'Upload', 'New ticket']) {
      const button = header.getByRole('button', { name, exact: typeof name === 'string' });
      await expect(button).toBeVisible();
      assert.equal((await button.boundingBox()).height, 30, String(name));
    }
    assert.equal((await filter.boundingBox()).height, 30);
    await page.keyboard.press('/');
    await expect(filter).toBeFocused();
    await page.keyboard.press('/');
    await expect(filter).toHaveValue('/');
    for (const width of [1280, 1100, 1024, 768]) {
      await page.setViewportSize({ width, height: 1018 });
      await inViewport(header.getByRole('button', { name: 'New ticket', exact: true }));
      await inViewport(filter);
      await noPageOverflow(page);
    }
  }, { height: 1018 });
});

for (const action of ['save & leave', 'discard changes']) test(`desktop running pill reveals In progress after dirty Settings: ${action}`, async t => {
  await withPage(t, 1280, 'light', async page => {
    const expanded = page.locator('.col-head[data-status="in_progress"]');
    await expanded.getByRole('button', { name: 'Column options', exact: true }).click();
    await expanded.getByRole('button', { name: 'Collapse column', exact: true }).click();
    await routeTo(page, '#/settings/general');
    await settingsSection(page, 'environment');
    await page.getByRole('textbox', { name: 'FIXTURE_MODE value', exact: true }).fill('changed');
    await page.locator('.desktop-header').getByRole('button', { name: /^\d+ running$/ }).click();
    await page.getByRole('dialog', { name: 'Leave settings?' }).getByRole('button', { name: action, exact: true }).click();
    await expect(expanded).toBeVisible();
    await inViewport(expanded);
  }, { rawConfig: settingsRaw });
});

test('phone Lists and filters distinguish unknown statuses', async t => {
  await withPage(t, 390, 'dark', async page => {
    await page.getByRole('button', { name: 'Filters', exact: true }).click();
    const filter = page.getByRole('combobox', { name: 'Status', exact: true });
    await expect(filter.getByRole('option', { name: 'Unknown status (firmware)', exact: true })).toHaveCount(1);
    await expect(filter.getByRole('option', { name: 'Unknown status (investigating)', exact: true })).toHaveCount(1);
    await filter.selectOption('firmware');
    await expect(filter).toHaveValue('firmware');
  }, { records: [ticket('kon-firmware', 'Firmware fixture', { source, status: 'firmware' }),
    ticket('kon-investigating', 'Investigating fixture', { source, status: 'investigating' })] });
});

test('desktop running pill shows In progress and hidden statuses expand', async t => {
  await withPage(t, 1800, 'light', async page => {
    const rail = page.getByRole('group', { name: 'Hidden statuses', exact: true });
    const cancelled = rail.getByRole('button', { name: 'Expand Cancelled column', exact: true });
    const unknown = rail.getByRole('button', { name: 'Expand Unknown status (tombstone) column', exact: true });
    const expanded = key => page.locator(`.col-head[data-status="${key}"]`);
    for (const key of ['in_progress', 'tombstone', 'open']) {
      await expanded(key).getByRole('button', { name: 'Column options', exact: true }).click();
      await expanded(key).getByRole('button', { name: 'Collapse column', exact: true }).click();
    }
    await expect(cancelled).toBeVisible();
    await expect(unknown).toBeVisible();
    await page.setViewportSize({ width: 850, height: 900 });
    await unknown.scrollIntoViewIfNeeded();
    await cancelled.press('Enter');
    await expect(expanded('cancelled')).toBeFocused();
    await inViewport(expanded('cancelled'));
    await expect(cancelled).toBeHidden();
    const open = rail.getByRole('button', { name: 'Expand Open column', exact: true });
    await open.scrollIntoViewIfNeeded();
    await open.press('Space');
    await expect(expanded('open')).toBeFocused();
    await inViewport(expanded('open'));
    await page.setViewportSize({ width: 1800, height: 900 });
    await openTicket(page, 'kon-draft');
    await page.locator('.desktop-header').getByRole('button', { name: /^\d+ running$/ }).click();
    await expect(expanded('in_progress')).toBeVisible();
    await expect(rail.getByRole('button', { name: 'Expand In progress column' })).toBeHidden();
    await expect(page.locator('#col-in_progress [data-ticket-id="kon-live"]')).toHaveCount(1);
    await unknown.click();
    await expect(expanded('tombstone')).toBeVisible();
    await expect(page.locator('#col-tombstone .kt-card')).toHaveCount(1);
  }, { records: [ticket('kon-extra', 'Unknown status fixture', { status: 'tombstone', source, can_control: false })] });
});

describe('bb dashboard layout', () => {
  const app = page => page.evaluate(() => {
    const state = Alpine.$data(document.body);
    return { assistantOpen: state.assistantOpen, sidebarHidden: state.sidebarHidden,
      storage: [localStorage.getItem('kontora-sidebar-hidden'), localStorage.getItem('kontora-assistant-open')] };
  });
  const token = (page, name) => page.evaluate(name => getComputedStyle(document.documentElement).getPropertyValue(name).replace(/\s/g, ''), name);
  const record = ticket('kon-bb', 'bb layout fixture');

  for (const theme of themes) {
    test(`desktop sidebar and header follow the ${theme} device and keep standalone preferences`, async t => {
      await withPage(t, 1280, theme, async (page, fixture) => {
        await expect(page.locator('html')).toHaveAttribute('data-ui', 'bb');
        await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
        await expect(page.locator('body')).toHaveAttribute('data-bb-desktop', '');
        assert.equal(await token(page, '--surface-950'), theme === 'dark' ? '36,39,58' : '232,234,241');

        const sidebar = page.locator('[data-assistant-sidebar]');
        const header = page.locator('.desktop-header');
        await expect(sidebar).toBeVisible();
        const side = await sidebar.boundingBox();
        const head = await header.boundingBox();
        assert.deepEqual([side.x, side.y, side.width, side.height], [0, 0, 233, 900]);
        assert.deepEqual([head.x, head.y, head.width], [233, 0, 1280 - 233]);
        for (const name of ['New ticket', 'Upload', 'Board', 'Automations', 'Stats', 'Archive', 'Settings']) {
          await expect(sidebar.getByRole('button', { name, exact: false }).first()).toBeVisible();
        }
        await expect(header.getByRole('textbox', { name: 'Search tickets', exact: true })).toBeVisible();
        await expect(header.getByRole('button', { name: 'Filter', exact: true })).toBeVisible();
        await expect(header.getByRole('button', { name: /^\d+ running$/ })).toBeVisible();
        await expect(header.getByRole('link', { name: 'Browser', exact: true })).toBeVisible();
        for (const name of ['Show sidebar', 'Hide sidebar', 'Open command palette', 'Assistant', 'Cycle theme', 'New ticket', 'Upload']) {
          await expect(header.getByRole('button', { name, exact: true })).toHaveCount(0);
        }
        await expect(header.getByText('kontora', { exact: true })).toBeHidden();
        if (captureDirectory) await mobileCapture(page, 1280, theme, 'bb-board');

        assert.deepEqual(await app(page), { assistantOpen: false, sidebarHidden: false, storage: ['1', '1'] });
        await page.keyboard.press('c');
        await page.keyboard.press('t');
        await page.keyboard.press('ControlOrMeta+k');
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).paletteOpen)).toBe(true);
        await page.keyboard.press('Escape');

        await sidebar.getByRole('button', { name: 'New ticket', exact: true }).click();
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).currentView)).toBe('new');
        await sidebar.getByRole('button', { name: 'Board', exact: false }).click();
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).currentView)).toBe('board');
        await Promise.all([page.waitForEvent('filechooser'), sidebar.getByRole('button', { name: 'Upload', exact: true }).click()]);
        assert.deepEqual(await app(page), { assistantOpen: false, sidebarHidden: false, storage: ['1', '1'] });
        assert.deepEqual(fixture.mutations, []);
      }, { search: '?ui=bb', themePreference: theme === 'dark' ? 'light' : 'dark', sidebar: false, assistantOpen: true,
        onlyRecords: true, records: [record] });
    });
  }

  test('filters, ticket navigation and reload keep the hint; Browser opens the standalone page', async t => {
    await withPage(t, 1280, 'dark', async page => {
      const params = () => new URL(page.url()).searchParams;
      await page.locator('.desktop-header').getByRole('textbox', { name: 'Search tickets', exact: true }).fill('layout');
      await expect.poll(() => params().get('q')).toBe('layout');
      assert.equal(params().get('ui'), 'bb');
      await openTicket(page, record.id);
      await page.reload({ waitUntil: 'domcontentloaded' });
      await ready(page);
      await expect(page.locator('html')).toHaveAttribute('data-ui', 'bb');
      await expect(page.locator('body')).toHaveAttribute('data-bb-desktop', '');
      assert.equal(new URL(page.url()).hash, `#/t/${record.id}`);
      assert.deepEqual([params().get('ui'), params().get('q')], ['bb', 'layout']);

      await page.getByRole('banner').getByRole('button', { name: 'More actions', exact: true }).click();
      await page.getByRole('menu').getByRole('menuitem', { name: 'Copy link', exact: true }).click();
      await expect.poll(() => page.evaluate(() => window.__fixtureCopied)).toBe(`${base}/?q=layout#/t/${record.id}`);

      const link = page.locator('.desktop-header').getByRole('link', { name: 'Browser', exact: true });
      await expect(link).toHaveAttribute('target', '_blank');
      await expect(link).toHaveAttribute('rel', 'noopener');
      const [popup] = await Promise.all([page.waitForEvent('popup'), link.click()]);
      assert.equal(popup.url(), `${base}/?q=layout#/t/${record.id}`);
      await popup.waitForLoadState('domcontentloaded');
      await ready(popup);
      await expect(popup.locator('html')).not.toHaveAttribute('data-ui', /.*/);
      await expect(popup.locator('.desktop-header').getByRole('button', { name: 'Show sidebar', exact: true })).toBeVisible();
      await expect(popup.locator('.desktop-header').getByRole('link', { name: 'Browser', exact: true })).toHaveCount(0);
    }, { search: '?ui=bb', sidebar: false, onlyRecords: true, records: [record] });
  });

  test('an unknown hint value keeps the standalone layout and saved theme', async t => {
    await withPage(t, 1280, 'dark', async page => {
      await expect(page.locator('html')).not.toHaveAttribute('data-ui', /.*/);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
      await expect(page.locator('body')).not.toHaveAttribute('data-bb-desktop', /.*/);
      const header = page.locator('.desktop-header');
      for (const name of ['Show sidebar', 'Open command palette', 'Assistant', 'Cycle theme', 'New ticket', 'Upload']) {
        await expect(header.getByRole('button', { name, exact: true })).toBeVisible();
      }
      await expect(header.getByRole('link', { name: 'Browser', exact: true })).toHaveCount(0);
      await expect(page.locator('[data-assistant-sidebar]')).toBeHidden();
    }, { search: '?ui=other', themePreference: 'light', sidebar: false, onlyRecords: true, records: [record] });
  });

  for (const width of [1280, 390]) {
    test(`theme controls are replaced by a device note / ${width}px`, async t => {
      await withPage(t, width, 'dark', async (page, fixture) => {
        await routeTo(page, '#/settings/display');
        await expect(appearanceTheme(page)).toBeHidden();
        await expect(settingsView(page).getByText(/^The bb layout follows the device\./)).toBeVisible();
        if (width < 768) {
          await routeTo(page, '#/more');
          await expect(page.getByRole('heading', { name: 'More', exact: true })).toBeVisible();
          await expect(page.getByRole('group', { name: 'Appearance', exact: true })).toBeHidden();
        }
        assert.deepEqual(fixture.mutations, []);
      }, { search: '?ui=bb', onlyRecords: true, records: [record] });
    });
  }

  test('a short touch window keeps the header beside the sidebar', async t => {
    await withPage(t, 1280, 'dark', async page => {
      assert.equal(await page.evaluate(() => matchMedia('(min-width:768px) and (max-height:500px) and (pointer:coarse)').matches), true);
      await expect(page.locator('body')).toHaveAttribute('data-bb-desktop', '');
      const side = await page.locator('[data-assistant-sidebar]').boundingBox();
      const head = await page.locator('.desktop-header').boundingBox();
      assert.deepEqual([side.x, side.width, head.x], [0, 233, 233]);
    }, { search: '?ui=bb', height: 480, hasTouch: true, onlyRecords: true, records: [record] });
  });

  test('a phone-width pane keeps the phone layout and its controls', async t => {
    await withPage(t, 390, 'dark', async page => {
      await expect(page.locator('html')).toHaveAttribute('data-ui', 'bb');
      await expect(page.locator('body')).toHaveAttribute('data-mobile-layout', 'phone');
      await expect(page.locator('body')).not.toHaveAttribute('data-bb-desktop', /.*/);
      await expect(page.locator('.desktop-header')).toBeHidden();
      const nav = page.getByRole('navigation', { name: 'Main navigation' }).filter({ visible: true });
      for (const name of ['Tickets', 'Assistant', 'Automations', 'More']) {
        await expect(nav.getByRole('button', { name, exact: false })).toBeVisible();
      }
    }, { search: '?ui=bb', onlyRecords: true, records: [record] });
  });

  test('the BB Assistant requires explicit open and keeps the saved open and position preferences', async t => {
    await withPage(t, 1280, 'dark', async page => {
      const saved = () => page.evaluate(() => ['kontora-assistant-open', 'kontora-chat-position'].map(key => localStorage.getItem(key)));
      assert.deepEqual(await saved(), ['1', null]);
      const pane = page.locator('#assistant-pane'), launcher = page.locator('#assistant-launcher');
      await expect(pane).toBeHidden();
      await expect(launcher).toBeHidden();

      await page.keyboard.press('ControlOrMeta+j');
      await expect(pane).toBeVisible();
      await expect(launcher).toBeHidden();
      const head = await pane.locator('header').boundingBox();
      const x = head.x + 24, y = head.y + head.height / 2;
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x - 120, y - 70, { steps: 4 });
      await page.mouse.up();
      await expect.poll(async () => (await pane.locator('header').boundingBox()).x).toBe(head.x - 120);
      await page.locator('#assistant-collapse').click();
      await expect(pane).toBeHidden();
      await page.getByRole('button', { name: 'Assistant', exact: true }).press('Enter');
      await expect(pane).toBeVisible();
      await expect.poll(async () => (await pane.locator('header').boundingBox()).x).toBe(head.x - 120);
      await page.keyboard.press('ControlOrMeta+j');
      await expect(pane).toBeHidden();
      assert.deepEqual(await saved(), ['1', null]);
    }, { search: '?ui=bb', assistantOpen: true, onlyRecords: true, records: [record] });
  });
});
