import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';

const examples = {
  async 'feature-review'(page, capture) {
    await page.press('#receipt', 'Enter');
    const nodes = () => page.locator('svg .box').evaluateAll(nodes => nodes.map(n => n.getBoundingClientRect().toJSON()));
    const start = await nodes();
    const route = await page.getAttribute('#line', 'd');
    await page.press('#before', 'Enter');
    assert.equal(await page.textContent('#test'), 'TestRestartOrphansFirstRow');
    assert.match(await page.textContent('#excerpt'), /newRequestID/);
    assert.notEqual(await page.getAttribute('#line', 'd'), route);
    assert.equal(await page.getAttribute('#receipt', 'aria-pressed'), 'true');
    assert.deepEqual(await nodes(), start);
    await capture();
    await page.press('#after', 'Enter');
    assert.equal(await page.getAttribute('#line', 'd'), route);
    assert.equal(await page.textContent('#test'), 'TestRestartRepairsReceipt');
  },
  async 'recovery-replay'(page, capture) {
    await page.press('#late', 'Enter');
    assert.equal(await page.textContent('#beforeCount'), '1 queue row');
    await page.press('#restart', 'Home');
    await page.press('#play', 'Enter');
    await page.waitForFunction(() => document.querySelector('#beforeCount').textContent === '2 queue rows');
    assert.equal(await page.textContent('#afterCount'), '1 queue row');
    assert.match(await page.textContent('#afterEvent'), /J-417/);
    await capture();
    await page.press('#restart', 'End');
    assert.equal(await page.textContent('#outcome'), 'Receipt saved');
  },
  async 'plan-studio'(page, capture) {
    for (const id of ['drawer', 'phone', 'error']) await page.press('#' + id, 'Enter');
    assert.match(await page.textContent('#sizeStep'), /TestPhoneReceiptSheet/);
    assert.match(await page.textContent('#errorStep'), /TestRestartRepairsReceipt/);
    await capture();
    await page.press('#repair', 'Enter');
    assert.match(await page.textContent('#title'), /repaired/);
  },
};

export function registerArtifactExamples(test, browser) {
  test('Artifacts: offline TSX with local components', async () => {
    const page = await browser().newPage();
    const errors = [];
    try {
      page.on('pageerror', error => errors.push(error.message));
      await page.route('**/*', route => { errors.push(route.request().url()); return route.abort(); });
      await page.setContent(await readFile(join(dirname(process.env.KONTORA_TEST_GALLERY), 'counter.html'), 'utf8'));
      assert.deepEqual(errors, []);
      await page.getByRole('button', { name: 'Count 0' }).press('Enter', { timeout: 5000 });
      await page.getByRole('button', { name: 'Count 1' }).waitFor({ timeout: 5000 });
      assert.deepEqual(errors, []);
    } finally { await page.close(); }
  });
  for (const width of [390, 1024, 1440]) {
    test(`Artifacts: offline gallery at ${width}px`, { timeout: 120000 }, async () => {
      const page = await browser().newPage({ viewport: { width, height: 980 } });
      page.setDefaultTimeout(5000);
      const errors = [];
      page.on('pageerror', error => errors.push(error.message));
      await page.route('**/*', route => { errors.push(route.request().url()); return route.abort(); });
      try {
        await page.setContent(await readFile(process.env.KONTORA_TEST_GALLERY, 'utf8'));
        const { recipes, styles } = await page.evaluate(() => ({
          recipes: catalog.Examples.map(({ Name, Recipe }) => ({ Name, ...Recipe })), styles: Object.keys(catalog.Styles),
        }));
        assert.equal(styles.length, 12);
        assert.equal(recipes.length, 12);
        for (const [i, recipe] of recipes.entries()) {
          const { Name, Selector, Result, Contains } = recipe;
          for (const theme of ['light', 'dark']) {
            const style = styles[(i + (theme === 'dark' ? 5 : 0)) % styles.length];
            await page.emulateMedia({ colorScheme: theme, reducedMotion: theme === 'light' ? 'reduce' : 'no-preference' });
            await page.selectOption('#recipe', Name);
            await page.selectOption('#style', style);
            const frame = page.frameLocator('iframe');
            await frame.locator(`#gallery-${Name}-${style}`).waitFor({ state: 'attached' });
            assert.ok((await page.inputValue('textarea')).includes(`template: ${Name}\n  style: ${style}`));
            const control = frame.locator(Selector);
            await control.click();
            assert.ok((await frame.locator(Result).textContent()).includes(Contains), `${Name} / ${style} interaction`);
            assert.ok(await frame.locator('html').evaluate(el => el.scrollWidth <= el.clientWidth + 1), `${Name} / ${style} overflow`);
            assert.deepEqual(errors, [], `${Name} / ${style}: ${errors.join(', ')}`);
          }
        }
        await page.check('#phone');
        assert.ok((await page.locator('iframe').boundingBox()).width <= 390);
      } finally { await page.close(); }
    });
  }
  for (const [name, interact] of Object.entries(examples)) {
    test(`Artifacts: ${name} fixture`, async () => {
      const html = await readFile(new URL(`../../artifact/examples/${name}.html`, import.meta.url), 'utf8');
      for (const width of [390, 1024, 1440]) {
        const page = await browser().newPage({ viewport: { width, height: 980 }, reducedMotion: width === 1440 ? 'no-preference' : 'reduce' });
        const errors = [];
        page.on('pageerror', err => errors.push(err.message));
        await page.route('**/*', route => { errors.push(route.request().url()); return route.abort(); });
        const capture = async state => {
          assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
          const dir = process.env.KONTORA_ARTIFACT_SCREENSHOTS;
          if (dir) await page.screenshot({ fullPage: true, path: join(dir, `${name}-${width}-${state}.png`) });
        };
        try {
          await page.setContent(html);
          await capture('initial');
          await page.press('#theme', 'Enter');
          await interact(page, () => capture('changed'));
          assert.deepEqual(errors, []);
        } finally { await page.close(); }
      }
    });
  }
}
