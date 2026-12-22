import assert from 'node:assert/strict';

const shell = 'http://127.0.0.1:18421/shell';
const other = 'http://127.0.0.1:18422';
const policy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; frame-src 'self'; base-uri 'none'; form-action 'none'; worker-src 'none';";

// Run in the document, not Playwright's isolated world. Only the test driver
// reads the result; the shell has no message handler or privileged bridge.
function probe(other) {
  const button = document.querySelector('button');
  const leaks = [];
  function attempt(name, action) {
    try { action(); leaks.push(name); } catch { /* denied */ }
  }
  addEventListener('message', () => leaks.push('reply from shell'));
  button.onclick = async () => {
    if (window.open('/popup')) leaks.push('popup');
    attempt('parent DOM', () => parent.document.title);
    attempt('parent storage', () => parent.localStorage.getItem('board'));
    // A sandbox can deny cookie access by returning an empty string or throwing.
    try {
      if (document.cookie !== '') leaks.push('cookies');
      document.cookie = 'board=changed; path=/';
      if (document.cookie !== '') leaks.push('cookie write');
    } catch (error) {
      if (error.name !== 'SecurityError') throw error;
    }
    attempt('local storage', () => localStorage.setItem('board', 'changed'));
    attempt('session storage', () => sessionStorage.setItem('board', 'changed'));
    attempt('IndexedDB', () => indexedDB.open('board'));
    try { top.location.href = '/top'; } catch { /* sandbox */ }
    parent.postMessage({ command: 'approve' }, '*');
    document.querySelector('form').submit();
    new Image().src = '/image';
    navigator.sendBeacon('/beacon', 'probe');
    const script = document.createElement('script');
    script.src = '/script';
    document.body.append(script);
    const url = URL.createObjectURL(new Blob(['postMessage(1)'], { type: 'text/javascript' }));
    try {
      const worker = new Worker(url);
      worker.onmessage = () => leaks.push('worker');
    } catch { /* worker-src */ }
    await Promise.all(['/api/approve', other + '/data'].map(async target => {
      try {
        await fetch(target, { credentials: 'include', method: 'POST' });
        leaks.push(target);
      } catch { /* connect-src */ }
    }));
    button.textContent = 'Done';
  };
  window.probeLeaks = leaks;
}

const child = `<button>Run</button><form method="post" action="/form"></form><script>(${probe})('${other}');</script>`;
const documentHTML = `<!doctype html><title>Board</title><iframe sandbox="allow-scripts"></iframe>
<script>
  localStorage.board = sessionStorage.board = 'private';
  document.querySelector('iframe').srcdoc = ${JSON.stringify(child).replaceAll('<', '\\u003c')};
</script>`;

export function registerArtifactIsolation(test, browserProvider, baseURL) {
  test('Artifacts: opaque scripted srcdoc isolation and self-navigation limits', async t => {
    const context = await browserProvider().newContext();
    try {
      const requests = [];
      const popups = [];
      await context.addCookies([{ name: 'board', value: 'private', url: shell }]);
      await context.route('**/*', async route => {
        const request = route.request();
        if (request.url() === shell && request.isNavigationRequest() && !request.frame().parentFrame()) {
          return route.fulfill({ contentType: 'text/html', headers: { 'Content-Security-Policy': policy }, body: documentHTML });
        }
        requests.push({ url: request.url(), navigation: request.isNavigationRequest() });
        // Record even requests that would not commit a new document.
        await route.fulfill({ status: 204 });
      });
      const page = await context.newPage();
      context.on('page', popup => popups.push(popup.url()));
      async function loadChild() {
        await page.goto(shell);
        await page.frameLocator('iframe').getByText('Run').waitFor();
        const frame = page.mainFrame().childFrames()[0];
        assert.equal(frame.url(), 'about:srcdoc');
        assert.equal(await frame.evaluate(() => self.origin), 'null');
        return frame;
      }
      const frame = await loadChild();
      assert.equal(await page.evaluate(() => document.cookie), 'board=private');
      await frame.getByRole('button', { name: 'Run' }).click();
      await frame.getByText('Done').waitFor();
      await page.waitForTimeout(250); // Allow asynchronous worker, message and popup events to arrive.
      assert.deepEqual(await frame.evaluate(() => window.probeLeaks), []);
      assert.deepEqual(requests, []);

      // Neither form-action nor the top-navigation sandbox flag guarantees
      // that the child cannot send data by navigating its own browsing context.
      const targets = [other + '/outside?probe=1', new URL('/inside?probe=1', shell).href];
      for (const url of targets) {
        // A CSP rejection can replace the frame with a browser error document.
        const fresh = await loadChild();
        const observed = page.waitForRequest(url, { timeout: 750 }).catch(error => {
          if (error.name !== 'TimeoutError') throw error;
        });
        await fresh.evaluate(target => location.assign(target), url);
        await observed;
      }
      assert.deepEqual(popups, []);
      assert.equal(page.url(), shell);
      assert.deepEqual(await page.evaluate(() => [document.title, document.cookie, localStorage.board, sessionStorage.board]),
        ['Board', 'board=private', 'private', 'private']);
      for (const request of requests) {
        assert.ok(request.navigation && targets.includes(request.url), `Unexpected egress: ${request.url}`);
      }
      t.diagnostic(`Self-navigation requests reaching interception: ${requests.map(r => r.url).join(', ') || 'none observed'}`);
    } finally {
      await context.close();
    }
  });

  // Fail closed across engines, even if this particular engine blocked both URLs.
  test('Artifacts: production viewer remains non-executable text', async () => {
    const page = await browserProvider().newPage();
    try {
      const host = new URL('/probe', baseURL()).href;
      const requests = [];
      await page.route('**/*', route => {
        const url = route.request().url();
        if (url === host) return route.fulfill({ contentType: 'text/html', body: '<iframe src="/api/artifact-viewer"></iframe>' });
        if (url === baseURL() + '/api/artifact-viewer') return route.continue();
        requests.push(url);
        return route.abort();
      });
      await page.goto(host);
      const source = '</pre><img src="/private"><script>location="/escaped"</script>';
      await page.evaluate(source => frames[0].postMessage({ source }, location.origin), source);
      const shell = page.frameLocator('iframe');
      assert.equal(await shell.locator('iframe').getAttribute('sandbox'), '');
      const child = shell.frameLocator('iframe');
      assert.equal(await child.locator('pre').textContent(), source);
      assert.equal(await child.locator('img,script').count(), 0);
      assert.deepEqual(requests, []);
    } finally {
      await page.close();
    }
  });
}
