import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chromium } from 'playwright';

const frameURL = process.env.KONTORA_FRAME_URL;

async function openFrame(browser, origin) {
  const page = await browser.newPage();
  await page.goto(origin);
  await page.evaluate((src) => new Promise((resolve) => {
    const frame = document.createElement('iframe');
    frame.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-forms');
    frame.referrerPolicy = 'no-referrer';
    frame.src = src;
    frame.addEventListener('load', resolve, { once: true });
    document.body.append(frame);
  }), frameURL);
  return page;
}

test('only the configured parent origin can use the Kontora dashboard', { timeout: 20_000 }, async () => {
  const browser = await chromium.launch();
  try {
    const allowed = await openFrame(browser, process.env.KONTORA_ALLOWED_PARENT);
    const frame = allowed.frames().find((frame) => frame.url().startsWith(frameURL));
    assert.ok(frame, 'configured origin can load the frame');
    await frame.waitForFunction(() => !!window.Alpine);
    assert.equal(await frame.evaluate(async () => (await fetch('/api/tickets')).status), 200);
    assert.equal(await frame.evaluate(() => {
      const form = document.createElement('form');
      let submitted = false;
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        submitted = true;
      });
      document.body.append(form);
      form.requestSubmit();
      return submitted;
    }), true, 'dashboard forms can handle submissions in JavaScript');
    await allowed.close();

    const other = await openFrame(browser, process.env.KONTORA_OTHER_PARENT);
    assert.equal(other.frames().some((frame) => frame.url().startsWith(frameURL)), false);
    await other.close();
  } finally {
    await browser.close();
  }
});
