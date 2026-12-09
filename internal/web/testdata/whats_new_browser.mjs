import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect } from 'playwright/test';
import { deferred, ready, routeTo } from './browser_fixture.mjs';

const bundledReleases = JSON.parse(readFileSync(new URL('../whats_new.json', import.meta.url), 'utf8'));
const releases = ['0.42.0', '0.41.0', '0.40.0'].map(version => bundledReleases.find(release => release.version === version));
const seenKey = 'kontora.whatsNew.seenVersion';
const optOutKey = 'kontora.whatsNew.optOut';
const getStored = (page, key) => page.evaluate(key => localStorage.getItem(key), key);
const popup = page => page.getByRole('dialog', { name: "What's new" });
const capture = async (page, file) => {
  const dir = process.env.KONTORA_WHATS_NEW_CAPTURE_DIR;
  if (dir && process.env.KONTORA_BROWSER_ENGINE === 'chromium') await page.screenshot({ path: join(dir, file) });
};

export function registerWhatsNewTests(test, withPage) {
  test("What's new is deferred behind another dialog and restores focus on desktop", async t => {
    const pending = deferred();
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await expect.poll(() => getStored(page, seenKey)).toBe('0.39.0');
      await expect(popup(page)).toBeHidden();
      fixture.behavior.whatsNew = { version: '0.42.0', releases };
      fixture.behavior.whatsNewWait = pending.promise;
      try {
        await page.reload();
        await ready(page);
        await expect.poll(() => fixture.requests.filter(r => r === 'GET /api/whats-new').length).toBe(2);
        const opener = page.getByRole('button', { name: 'Open command palette' }).filter({ visible: true });
        await opener.focus();
        await opener.click();
        pending.resolve();
        await expect.poll(() => page.evaluate(() => Alpine.$data(document.body).whatsNewUpdate?.version)).toBe('0.42.0');
        await expect(page.locator('[data-dialog-layer="palette"]')).toBeVisible();
        await expect(popup(page)).toBeHidden();
        await page.keyboard.press('Escape');
        const dialog = popup(page);
        await expect(dialog).toBeVisible();
        await expect(dialog.getByText('0.39.0 → 0.42.0 · 3 releases')).toBeVisible();
        await expect(dialog.locator('.companion-cat')).toBeVisible();
        await expect(dialog.getByRole('heading', { level: 3 })).toHaveText(['0.42.0', '0.41.0', '0.40.0']);
        await expect(dialog.getByRole('button', { name: 'got it' })).toBeFocused();
        await capture(page, 'desktop-dark.png');
        await page.keyboard.press('Tab');
        await expect(dialog.getByRole('button', { name: 'Close' })).toBeFocused();
        await page.keyboard.press('Escape');
        await expect(dialog).toBeHidden();
        await expect(opener).toBeFocused();
        assert.equal(await getStored(page, seenKey), '0.42.0');
        await page.reload();
        await ready(page);
        await expect(popup(page)).toBeHidden();
      } finally {
        pending.resolve();
      }
    }, { whatsNew: { version: '0.39.0' }, height: 820 });
  });

  test("What's new opens after a daemon upgrade without reloading the board", async t => {
    const since = '0.42.0';
    const version = '0.43.0';
    const release = bundledReleases.find(release => release.version === version);
    await withPage(t, 1280, 'dark', async (page, fixture) => {
      await expect.poll(() => getStored(page, seenKey)).toBe(since);
      await expect(popup(page)).toBeHidden();
      fixture.behavior.whatsNew = { version, releases: [release] };
      await page.evaluate(() => window.__fixtureSSE.at(-1).onerror(new Event('error')));
      const dialog = popup(page);
      await expect(dialog.getByRole('heading', { name: version, exact: true })).toBeVisible({ timeout: 8000 });
      await expect(dialog.getByRole('heading', { level: 4 })).toHaveText(release.items.map(item => item.title));
      await dialog.getByRole('button', { name: 'got it' }).click();
      await expect(dialog).toBeHidden();
      assert.equal(await getStored(page, seenKey), version);
    }, { whatsNew: { version: since } });
  });

  for (const [theme, count] of [['dark', 3], ['light', 1]]) {
    test(`What's new phone sheet scrolls and saves opt-out on close / ${theme}`, async t => {
      await withPage(t, 390, theme, async (page, fixture) => {
        const dialog = popup(page);
        await expect(dialog.getByRole('button', { name: 'Close' })).toBeFocused();
        await expect(dialog.getByRole('heading', { level: 3 })).toHaveCount(count);
        if (count === 1) {
          await expect(dialog.getByText('Kontora was updated to 0.42.0.', { exact: false })).toBeVisible();
          await expect(dialog.locator('.companion-cat')).toBeHidden();
        } else {
          await expect(dialog.getByText('You missed three releases.', { exact: false })).toBeVisible();
        }
        await capture(page, `phone-${theme}.png`);
        const close = dialog.getByRole('button', { name: 'Close' });
        const done = dialog.getByRole('button', { name: 'Got it' });
        const body = dialog.getByRole('region', { name: 'Release highlights' });
        const before = await Promise.all([close.boundingBox(), done.boundingBox()]);
        if (count > 1) {
          await body.evaluate(el => { el.scrollTop = el.scrollHeight; });
          assert.ok(await body.evaluate(el => el.scrollTop > 0));
        }
        assert.deepEqual(await Promise.all([close.boundingBox(), done.boundingBox()]), before);
        const changelog = dialog.getByRole('link', { name: 'Full changelog' });
        await expect(changelog).toHaveAttribute('target', '_blank');
        await expect(changelog).toHaveAttribute('href', 'https://github.com/worksonmyai/kontora/blob/main/CHANGELOG.md');
        const optOut = dialog.getByRole('checkbox', { name: "Don't show after updates" });
        await optOut.click();
        await expect(optOut).toBeChecked();
        assert.equal(await getStored(page, optOutKey), null);
        await optOut.click();
        await expect(optOut).not.toBeChecked();
        await optOut.click();
        await page.setViewportSize({ width: 1280, height: 820 });
        await expect(dialog).not.toHaveClass(/mobile-sheet-panel/);
        await expect(optOut).toBeChecked();
        assert.notEqual(await getStored(page, seenKey), '0.42.0');
        await page.setViewportSize({ width: 390, height: 844 });
        await expect(dialog).toHaveClass(/mobile-sheet-panel/);
        await page.locator('[data-dialog-layer="whats-new"] .mobile-sheet-scrim').click({ position: { x: 10, y: 10 } });
        await expect(dialog).toBeHidden();
        assert.equal(await getStored(page, seenKey), '0.42.0');
        assert.equal(await getStored(page, optOutKey), 'true');
        const checks = fixture.requests.filter(r => r === 'GET /api/whats-new').length;
        fixture.behavior.whatsNew = { version: '0.43.0', releases };
        await page.reload();
        await ready(page);
        await expect(dialog).toBeHidden();
        assert.equal(fixture.requests.filter(r => r === 'GET /api/whats-new').length, checks);
      }, {
        height: 844, whatsNew: { version: '0.42.0', releases: releases.slice(0, count) },
        ...(count === 1 ? { companionSnapshot: { enabled: false } } : {}),
        beforeNavigation: page => page.addInitScript(({ seenKey, version }) => {
          if (location.protocol === 'http:' && !localStorage.getItem(seenKey)) localStorage.setItem(seenKey, version);
        }, { seenKey, version: count === 1 ? '0.41.0' : '0.39.0' }),
      });
    });
  }

  for (const authRequired of [false, true]) {
    test(`What's new respects ${authRequired ? 'sign-in' : 'a non-board route'}`, async t => {
      await withPage(t, 1280, 'light', async (page, fixture) => {
        await expect(popup(page)).toBeHidden();
        if (authRequired) {
          await expect(page.locator('[data-dialog-layer="auth"]')).toBeVisible();
          assert.ok(!fixture.requests.includes('GET /api/whats-new'));
        } else {
          await routeTo(page, '#/');
          await expect(popup(page)).toBeVisible();
          await capture(page, 'desktop-light.png');
          await popup(page).getByRole('button', { name: 'got it' }).click();
          await expect(popup(page)).toBeHidden();
        }
      }, {
        height: 820, authRequired, hash: '#/archive', whatsNew: { version: '0.42.0', releases },
        beforeNavigation: page => page.addInitScript(seenKey => {
          if (location.protocol === 'http:') localStorage.setItem(seenKey, '0.39.0');
        }, seenKey),
      });
    });
  }
}
