import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chromium } from 'playwright';

const frameURL = process.env.KONTORA_FRAME_URL;

async function openFrame(browser, origin, src = frameURL) {
  const page = await browser.newPage({ ignoreHTTPSErrors: true });
  await page.goto(origin);
  await page.evaluate((src) => new Promise((resolve) => {
    const frame = document.createElement('iframe');
    frame.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-forms');
    frame.referrerPolicy = 'no-referrer';
    frame.src = src;
    frame.addEventListener('load', resolve, { once: true });
    document.body.append(frame);
  }), src);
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

test('a cross-site frame signs in with the token and keeps the session', { timeout: 30_000 }, async () => {
  const tokenFrameURL = process.env.KONTORA_TOKEN_FRAME_URL;
  const browser = await chromium.launch();
  try {
    const page = await openFrame(browser, process.env.KONTORA_TOKEN_PARENT, tokenFrameURL);
    const frame = () => page.frames().find((f) => f.url().startsWith(new URL(tokenFrameURL).origin));
    await frame().waitForFunction(() => !!window.Alpine);
    assert.equal(await frame().evaluate(async () => (await fetch('/api/tickets')).status), 401);

    const input = frame().locator('input[x-model="tokenInput"]');
    await input.fill('secret');
    // The sign-in redirect ends on the URL the frame started with.
    const signedIn = page.waitForEvent('framenavigated', (f) => f === frame());
    await input.press('Enter');
    const url = new URL((await signedIn).url());
    assert.equal(url.pathname, '/embed/bb');
    assert.equal(url.searchParams.has('token'), false);
    await frame().waitForLoadState();
    await frame().waitForFunction(() => !!window.Alpine);
    assert.equal(await frame().evaluate(async () => (await fetch('/api/tickets')).status), 200);
  } finally {
    await browser.close();
  }
});
