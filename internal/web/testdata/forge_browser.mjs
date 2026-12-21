import assert from 'node:assert/strict';
import { chromium, webkit } from 'playwright';
import { expect } from 'playwright/test';

// The Go harness starts private daemons and counts actual provider calls.
const [, , base, platform, sha, mode] = process.argv;
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
const phone = platform === 'phone';
const remote = mode === 'remote';
const engine = process.env.KONTORA_BROWSER_ENGINE || 'chromium';
const browser = await ({ chromium, webkit })[engine].launch();
const button = (parent, name) => parent.getByRole('button', { name, exact: true });
const card = (page, key) => page.locator(phone ? `[data-mobile-ticket-key="${key}"]` : `[data-ticket-id="${key}"]`);
const passed = 'compile passed ' + sha;

async function newPage() {
  // browser.newPage creates an isolated context, including request recovery storage.
  const page = await browser.newPage({ viewport: { width: phone ? 390 : 1280, height: 900 } });
  page.setDefaultTimeout(10000);
  page.on('pageerror', err => console.error(err.message));
  await page.addInitScript(() => localStorage.setItem('kontora-sidebar-hidden', '0'));
  return page;
}

async function openRemoteBoard(observe = false) {
  const page = await newPage();
  const commands = [];
  page.on('request', request => {
    const path = new URL(request.url()).pathname;
    if (/\/plugins\/(run|requests)(\/|$)/.test(path)) commands.push(request.method() + ' ' + path);
  });
  if (observe) await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args);
        if (new URL(this.url).pathname !== '/api/events') return;
        window.boardEvents = this;
        this.addEventListener('server_plugins_updated', event => {
          if (JSON.parse(event.data).source === 'server-studio') window.studioUpdated = true;
        });
      }
    };
  });
  // An empty card alone cannot distinguish an empty cache from pending discovery.
  const emptyBadge = async path => {
    const response = await page.waitForResponse(r => new URL(r.url()).pathname === path &&
      r.request().postDataJSON().view === 'forge/badge' && r.ok());
    assert.deepEqual((await response.json()).components, []);
  };
  await Promise.all([
    emptyBadge('/api/plugins/view'),
    emptyBadge('/api/servers/server-studio/plugins/view'),
    page.goto(base + '/?token=operator-laptop', { waitUntil: 'domcontentloaded' }),
  ]);
  if (observe) await page.waitForFunction(() => window.boardEvents?.readyState === EventSource.OPEN);
  const local = card(page, 'same'), studio = card(page, 'server-studio/same');
  for (const ticket of [local, studio]) {
    await expect(ticket).toBeVisible();
    await expect(ticket).not.toContainText(/compile (failed|pending|passed)/);
  }
  return { page, local, studio, commands };
}

async function refresh(page, initial, name) {
  const panel = page.locator('[data-plugin-view="forge/panel"]');
  await expect(panel).toContainText(initial);
  await button(panel, name).click();
  const dialog = page.getByRole('dialog', { name });
  await button(dialog, 'Run command').click();
  await expect(dialog).toContainText('Command complete.');
  if (remote) await expect(dialog).toContainText(passed);
  await button(dialog, 'Close').click();
  await expect(panel).toContainText(passed);
}

async function remoteRefresh() {
  const actor = await openRemoteBoard();
  const observer = await openRemoteBoard(true);
  await actor.studio.click();
  await observer.page.evaluate(() => { window.studioUpdated = false; });
  await refresh(actor.page, 'No checks cached for this ticket.', 'Refresh checks on studio');
  await observer.page.waitForFunction(() => window.studioUpdated);
  await expect(observer.studio).toContainText(passed, { timeout: 10000 });
  await expect(observer.local).toBeVisible();
  await expect(observer.local).not.toContainText(/compile (failed|pending|passed)/);
  assert.deepEqual(observer.commands, []);
  assert.deepEqual(actor.commands, ['POST /api/servers/server-studio/plugins/run']);
}

async function localRefresh() {
  const page = await newPage();
  await page.goto(base + '/?token=fixture', { waitUntil: 'domcontentloaded' });
  const failed = 'compile failed ' + sha;
  await expect(card(page, 'tst-forge')).toContainText(failed, { timeout: 10000 });
  if (phone) await button(page.getByRole('navigation', { name: 'Main navigation' }), 'More').click();
  await button(page, 'Failed checks').click();
  const queue = page.locator('[data-plugin-view="forge/failures"]');
  await expect(queue).toContainText(failed);
  await button(queue, 'Open tst-forge').click();
  await refresh(page, failed, 'Refresh checks');
}

try {
  if (remote) await remoteRefresh();
  else await localRefresh();
} finally {
  await browser.close();
}
