import assert from 'node:assert/strict';
import { chromium, webkit } from 'playwright';
import { expect } from 'playwright/test';

// TestForgeClients starts a private daemon and counts actual provider calls.
const [, , base, platform, sha] = process.argv;
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
const phone = platform === 'phone';
const engine = process.env.KONTORA_BROWSER_ENGINE || 'chromium';
const browser = await ({ chromium, webkit })[engine].launch();
const button = (parent, name) => parent.getByRole('button', { name, exact: true });
try {
  const page = await browser.newPage({ viewport: { width: phone ? 390 : 1280, height: 900 } });
  page.setDefaultTimeout(10000);
  page.on('pageerror', err => console.error(err.message));
  await page.addInitScript(() => localStorage.setItem('kontora-sidebar-hidden', '0'));
  await page.goto(base + '/?token=fixture', { waitUntil: 'domcontentloaded' });
  const card = page.locator(phone ? '[data-mobile-ticket-key="tst-forge"]' : '[data-ticket-id="tst-forge"]');
  const failed = 'compile failed ' + sha;
  await expect(card).toContainText(failed, { timeout: 10000 });
  if (phone) await button(page.getByRole('navigation', { name: 'Main navigation' }), 'More').click();
  await button(page, 'Failed checks').click();
  const queue = page.locator('[data-plugin-view="forge/failures"]');
  await expect(queue).toContainText(failed);
  await button(queue, 'Open tst-forge').click();
  const panel = page.locator('[data-plugin-view="forge/panel"]');
  await expect(panel).toContainText(failed);
  await button(panel, 'Refresh checks').click();
  const dialog = page.getByRole('dialog', { name: 'Refresh checks' });
  await button(dialog, 'Run command').click();
  await expect(dialog).toContainText('Command complete.');
  await button(dialog, 'Close').click();
  await expect(panel).toContainText('compile passed ' + sha);
} finally {
  await browser.close();
}
