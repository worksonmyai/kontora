import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';

const examples = {
  async 'feature-overview'(page, capture) {
    const opening = await page.textContent('#outcome');
    await page.press('#run', 'Enter');
    assert.match(await page.textContent('#outcome'), /Running on Studio/);
    await page.press('#disconnect', 'Space');
    assert.match(await page.textContent('#outcome'), /Last known/);
    assert.equal(await page.textContent('#board'), 'Read-only card');
    assert.equal(await page.textContent('#worker'), 'Status unknown');
    await capture();
    await page.press('#disconnect', 'Enter');
    assert.match(await page.textContent('#outcome'), /Finished on Studio/);
    await page.press('#view', 'Enter');
    assert.equal(await page.isVisible('#preview'), true);
    await page.keyboard.press('Escape');
    await page.locator('#preview').waitFor({ state: 'hidden', timeout: 5000 });
    await page.press('#reset', 'Enter');
    assert.equal(await page.textContent('#outcome'), opening);
  },
  async 'change-review'(page, capture) {
    await page.press('#sailboat', 'Enter');
    const pictures = () => page.locator('#source, #preview').evaluateAll(nodes => nodes.map(n => n.getBoundingClientRect().toJSON()));
    const start = await pictures();
    assert.equal(await page.getAttribute('#preview', 'viewBox'), '800 0 400 500');
    await page.press('#before', 'Enter');
    assert.equal(await page.textContent('#status'), 'Fail');
    assert.equal(await page.textContent('#test'), 'scalesCardFocus');
    assert.equal(await page.getAttribute('#preview', 'viewBox'), '0 0 400 500');
    assert.equal(await page.getAttribute('#sailboat', 'aria-pressed'), 'true');
    assert.deepEqual(await pictures(), start);
    await capture();
    await page.press('#after', 'Enter');
    assert.equal(await page.getAttribute('#preview', 'viewBox'), '800 0 400 500');
    assert.equal(await page.textContent('#status'), 'Pass');
    assert.match(await page.textContent('#newLine'), /card.focus \* image.width/);
  },
  async 'architecture-explorer'(page, capture) {
    await page.press('#drop', 'Space');
    assert.equal(await page.textContent('#edition'), 'Edition 7');
    assert.equal(await page.isVisible('#oldTrail'), true);
    await page.press('#reader', 'Enter');
    await page.press('#saved', 'Space');
    assert.equal(await page.textContent('#route'), 'No offline route');
    assert.equal(await page.isVisible('#mapScreen'), false);
    await capture();
    await page.press('#drop', 'Space');
    assert.equal(await page.textContent('#edition'), 'Edition 8');
    assert.equal(await page.isVisible('#newTrail'), true);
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
    assert.match(await page.textContent('#sizeStep'), /TestPhonePairSheet/);
    assert.match(await page.textContent('#errorStep'), /TestReplaceSoldWindow/);
    assert.equal(await page.textContent('#title'), '6A just sold');
    await capture();
    await page.press('#repair', 'Enter');
    assert.equal(await page.textContent('#title'), '7D + 7C');
    await page.press('#error', 'Enter');
    assert.equal(await page.textContent('#title'), '6A + 6B');
  },
  async 'design-comparison'(page, capture) {
    assert.equal(await page.textContent('#finding'), '1 of 2 turns marked');
    assert.equal(await page.isVisible('#firstTurn'), false);
    assert.equal(await page.isVisible('#secondTurn'), true);
    const labels = () => page.locator('#map .labels text').evaluateAll(nodes => nodes.map(n => n.getBoundingClientRect().toJSON()));
    const start = await labels();
    assert.ok(start.length > 0);
    await page.press('#gray', 'Space');
    await page.press('#divider', 'Home');
    assert.equal(await page.isVisible('#firstTurn'), true);
    assert.equal(await page.textContent('#finding'), '2 of 2 turns marked');
    assert.deepEqual(await labels(), start);
    await capture();
    await page.press('#divider', 'End');
    assert.equal(await page.isVisible('#secondTurn'), false);
    assert.equal(await page.textContent('#finding'), '0 of 2 turns marked');
  },
  async investigation(page, capture) {
    const west = page.locator('#westVent .sheet');
    assert.equal(await west.isVisible(), false);
    await page.press('#camera', 'Space');
    assert.equal(await west.isVisible(), true);
    await page.evaluate(() => Promise.all(document.getAnimations().map(anim => anim.finished)));
    const sheet = id => page.locator(`#${id}Vent .sheet`).evaluate(el => el.getBoundingClientRect().top);
    assert.ok(await sheet('west') < await sheet('east'));
    await capture();
    await page.getByRole('radio', { name: '12:10' }).press('Space');
    assert.equal(await west.isVisible(), false);
    assert.equal(await page.textContent('#finding'), 'Did the east vent open?');
  },
  async 'benchmark-report'(page, capture) {
    await page.press('#burst', 'Enter');
    assert.equal(await page.textContent('#serialTime'), '4.0');
    assert.equal(await page.textContent('#verdict'), '0.6 ms over budget');
    const distribution = await page.getAttribute('#poolBars', 'd');
    await capture();
    await page.press('#p50', 'Space');
    assert.equal(await page.textContent('#poolTime'), '2.2');
    assert.equal(await page.getAttribute('#poolBars', 'd'), distribution);
  },
  async 'api-migration'(page, capture) {
    await page.press('#v2', 'Enter');
    assert.equal(await page.textContent('#received'), '16 kB');
    await page.press('#start', 'End');
    await page.press('#pastEnd', 'Space');
    assert.equal(await page.textContent('#range'), 'Content-Range: bytes */64000');
    assert.equal(await page.textContent('#received'), '0 kB');
    await capture();
    await page.press('#restore', 'Enter');
    assert.equal(await page.textContent('#range'), 'Content-Range: bytes 48000-63999/64000');
  },
  async 'test-explorer'(page, capture) {
    await page.press('#failures', 'Enter');
    assert.equal(await page.textContent('#count'), '2 of 5 shown');
    await page.press('#plus', 'Enter');
    assert.equal(await page.textContent('#count'), '1 of 5 shown');
    await page.press('#plus', 'Enter');
    assert.equal(await page.isVisible('#empty'), true);
    assert.equal(await page.textContent('#actualSize'), await page.textContent('#expectedSize'));
    await capture();
    await page.press('#reset', 'Enter');
    assert.equal(await page.textContent('#padding'), '3 px');
    await page.press('#patched', 'Enter');
    assert.equal(await page.textContent('#summary'), '5 passed · 0 failed');
  },
  async 'release-walkthrough'(page, capture) {
    await page.press('#expand', 'Enter');
    assert.match(await page.textContent('#share'), /12 of 24/);
    await page.press('#incident', 'Space');
    assert.ok(await page.isDisabled('#fleet'));
    assert.match(await page.textContent('#health'), /8\.6%/);
    await capture();
    await page.press('#rollback', 'Space');
    assert.match(await page.textContent('#share'), /^0 of 24/);
    assert.equal(await page.textContent('#stage'), 'Rolled back to 4.1');
  },
  async 'scenario-simulator'(page, capture) {
    const cursor = () => page.locator('#plot').evaluate(plot => {
      const {x, y, width, height} = plot.getBoundingClientRect();
      const point = plot.querySelector('#renderPoint').getBoundingClientRect();
      return {x:point.x - x, y:point.y - y, width, height};
    });
    const start = await cursor();
    assert.equal(await page.textContent('#threshold'), '10%');
    await page.press('#frequent', 'Enter');
    assert.equal(await page.textContent('#renderCost'), '38.4 min');
    assert.equal(await page.textContent('#cacheCost'), '26.4 min');
    const end = await cursor();
    assert.equal(end.width, start.width);
    assert.equal(end.height, start.height);
    assert.ok(end.y < start.y && end.x > start.x, 'more retries must show more work on the same axes');
    await page.press('#slow', 'Enter');
    assert.equal(await page.textContent('#threshold'), '25%');
    assert.equal(await page.isVisible('#cross'), false);
    await capture();
    await page.press('#rare', 'Enter');
    assert.equal(await page.isVisible('#cross'), true);
    assert.deepEqual(await cursor(), start);
  },
  async 'codebase-tour'(page, capture) {
    await page.press('#hit', 'Enter');
    assert.equal(await page.textContent('#outcome'), '+100 from the bumper');
    assert.match(await page.textContent('#route'), /rules\/bumper\.c/);
    await page.press('#editRule', 'Enter');
    await page.press('#hit', 'Enter');
    assert.equal(await page.textContent('#outcome'), '+500 from the bumper');
    assert.match(await page.textContent('#check'), /^PASS/);
    await page.press('#editTotal', 'Space');
    await page.press('#ramp', 'Enter');
    assert.equal(await page.textContent('#outcome'), '+5,000 from the ramp');
    assert.match(await page.textContent('#check'), /^FAIL test_ramp_points/);
    assert.match(await page.textContent('#route'), /rules\/ramp\.c/);
    await capture();
    await page.press('#original', 'Enter');
    assert.equal(await page.textContent('#score'), '0');
  },
  async 'concept-explainer'(page, capture) {
    const moved = async count => assert.equal(await page.textContent('#moved'), `${count} of 12 plates change chef`);
    await page.press('#leave', 'Enter');
    await moved(6);
    await page.press('#remainder', 'Enter');
    assert.equal(await page.isDisabled('#spots'), true);
    await moved(10);
    await page.press('#ring', 'Enter');
    await page.press('#spots', 'Space');
    await moved(3);
    await capture();
    await page.locator('.plate').first().press('Enter');
    assert.match(await page.textContent('#proof'), /^Salmon/);
    await page.press('#leave', 'Enter');
    assert.equal(await page.textContent('#moved'), '12 plates, 4 chefs');
  },
  async runbook(page, capture) {
    for (const finding of ['Both probes agree', 'No brine is moving', 'Brine is moving again', 'Cooling since 5 min']) {
      await page.press('#next', 'Enter');
      assert.equal(await page.textContent('#finding'), finding);
    }
    await page.press('#shortcut', 'Space');
    for (let i = 0; i < 5; i++) await page.press('#next', 'Enter');
    assert.equal(await page.textContent('#finding'), 'Too late for this session');
    assert.match(await page.textContent('#clock'), /Rink closed at 15 min/);
    await capture();
    await page.press('#probe', 'Enter');
    await page.press('#shortcut', 'Space');
    for (let i = 0; i < 3; i++) await page.press('#next', 'Enter');
    assert.equal(await page.textContent('#finding'), 'False alarm');
    await page.press('#back', 'Enter');
    assert.equal(await page.textContent('#finding'), 'The ice is fine');
  },
  async 'threat-model'(page, capture) {
    assert.match(await page.textContent('#outcome'), /lifts under/);
    await page.press('#sign', 'Space');
    assert.equal(await page.textContent('#outcome'), 'Blocked at the gateway');
    await page.press('#tablet', 'Enter');
    assert.match(await page.textContent('#outcome'), /lifts under/);
    await page.press('#interlock', 'Space');
    assert.equal(await page.textContent('#outcome'), 'The loaded bridge stays down');
    assert.match(await page.textContent('#tally'), /^1 of 2/);
    await capture();
    await page.press('#interlock', 'Space');
    await page.press('#expiry', 'Space');
    assert.match(await page.textContent('#tally'), /^Both attackers stopped with two controls/);
  },
  async 'release-notes'(page, capture) {
    const pad = page.getByRole('button', { name: /^Snare step 8/ });
    const offset = () => pad.locator('i').evaluate(el => new DOMMatrix(getComputedStyle(el).transform).m41);
    assert.equal(await page.textContent('#shift'), '+30 ms');
    assert.equal(await pad.getAttribute('aria-label'), 'Snare step 8: half the time');
    await page.press('#v29', 'Enter');
    assert.equal(await page.textContent('#shift'), '0 ms');
    assert.equal(await page.isDisabled('#swing'), true);
    assert.equal(await pad.getAttribute('aria-label'), 'Snare step 8: on');
    await capture();
    await page.press('#v30', 'Enter');
    await page.press('#swing', 'End');
    assert.equal(await page.textContent('#shift'), '+60 ms');
    assert.ok(await offset() > 0);
    await pad.press('Enter');
    assert.equal(await pad.getAttribute('aria-label'), 'Snare step 8: off');
  },
  async 'data-migration'(page, capture) {
    await page.press('#pin', 'Enter');
    assert.equal(await page.textContent('#finding'), 'Only in the old drawer');
    await page.press('#batch', 'End');
    await page.press('#switch', 'Enter');
    assert.equal(await page.textContent('#finding'), 'Specimen 25 is gone');
    assert.equal(await page.textContent('#newCount'), 'specimens_v2 24');
    await capture();
    await page.press('#pin', 'Enter');
    await page.press('#dual', 'Space');
    await page.press('#pin', 'Enter');
    assert.equal(await page.textContent('#finding'), 'All 25 are on the website');
    assert.equal(await page.textContent('#newCount'), 'specimens_v2 25');
  },
  async 'trace-explorer'(page, capture) {
    await page.press('#fetchB', 'Enter');
    assert.equal(await page.textContent('#verdict'), '0 ms saved');
    await page.press('#fetchB', 'Enter');
    await page.press('#fetchA', 'Enter');
    assert.equal(await page.textContent('#verdict'), '170 ms saved');
    await page.press('#reset', 'Enter');
    await page.press('#parallel', 'Space');
    await page.press('#early', 'Space');
    assert.equal(await page.textContent('#total'), '850 ms');
    assert.equal(await page.textContent('#budget'), '50 ms under budget');
    await page.press('#cursor', 'Home');
    assert.equal(await page.textContent('#phase'), 'Checking access');
    await capture();
    await page.press('#cursor', 'End');
    assert.equal(await page.textContent('#phase'), 'Tile delivered');
  },
  async 'presentation-deck'(page, capture) {
    const original = await page.getAttribute('#picture', 'href');
    await page.press('#notes', 'Enter');
    const opening = await page.textContent('#detail');
    await page.keyboard.press('End');
    assert.notEqual(await page.textContent('#detail'), opening);
    assert.equal(await page.textContent('#headline'), 'One gull.');
    assert.notEqual(await page.getAttribute('#picture', 'href'), original);
    await capture();
    await page.press('#compare', 'Enter');
    assert.equal(await page.getAttribute('#picture', 'href'), original);
    await page.keyboard.press('Home');
    assert.equal(await page.textContent('#detail'), opening);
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
        const templates = await page.locator('#template option').evaluateAll(nodes => nodes.map(n => n.value));
        assert.deepEqual(templates, ['feature-overview', 'change-review', 'architecture-explorer', 'scenario-simulator', 'investigation', 'plan-studio', 'benchmark-report', 'codebase-tour', 'concept-explainer', 'runbook', 'threat-model', 'release-notes']);
        assert.deepEqual(recipes.map(r => r.Name).sort(), Object.keys(examples).sort());
        for (const [i, recipe] of recipes.entries()) {
          const { Name, Style, Selector, Result, Contains, Template } = recipe;
          const isDeck = Name === 'presentation-deck';
          const primary = isDeck ? 'change-review' : Template || Name;
          const cases = [['', 'light'], [styles[i % styles.length], 'light'], [styles[(i + 5) % styles.length], 'dark']];
          for (const [choice, theme] of cases) {
            const style = choice || Style;
            await page.emulateMedia({ colorScheme: theme, reducedMotion: theme === 'light' ? 'reduce' : 'no-preference' });
            await page.selectOption('#style', choice);
            await page.selectOption('#template', primary);
            if (Template) await page.selectOption('#recipe', Name);
            if (isDeck) {
              await page.selectOption('#recipe', 'api-migration');
              await page.selectOption('#format', 'presentation-deck');
              const selected = await page.inputValue('textarea');
              await page.click('#slides');
              assert.equal(await page.inputValue('textarea'), selected);
            }
            const frame = page.frameLocator('iframe');
            await frame.locator(`#gallery-${Name}-${style}`).waitFor({ state: 'attached' });
            assert.equal(await page.inputValue('#style'), choice);
            const node = await page.inputValue('textarea');
            assert.ok(node.includes(`template: ${primary}\n`));
            if (!isDeck) assert.ok(node.includes(`style: ${style}`));
            if (Template) assert.ok(node.includes(`prompt: ${JSON.stringify(recipe.Use)}`));
            if (isDeck) assert.ok(node.includes('format: presentation-deck'));
            assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
            assert.equal(await page.textContent('#direction'), await page.evaluate(id => catalog.Styles[id].Direction, style));
            const fits = () => frame.locator('html').evaluate(async el => {
              await document.fonts.ready;
              return el.scrollWidth <= el.clientWidth + 1;
            });
            assert.ok(await fits(), `${Name} / ${style} initial overflow`);
            if (Name === 'feature-overview' && width === 390 && !choice) {
              assert.ok(await frame.locator('#run').evaluate(el => el.getBoundingClientRect().bottom <= innerHeight), 'Run fits in the phone preview');
            }
            const ticks = {
              'recovery-replay': '.ticks time',
              'scenario-simulator': '.y span',
              'benchmark-report': '.count',
            }[Name];
            if (ticks) {
              assert.ok(await frame.locator(ticks).count(), `${Name} missing tick labels`);
              const wrapped = await frame.locator(ticks).evaluateAll(labels => labels.filter(label => {
                const range = document.createRange();
                range.selectNodeContents(label);
                return range.getClientRects().length > 1;
              }).map(el => el.textContent));
              assert.deepEqual(wrapped, [], `${Name} / ${style} split axis labels: ${wrapped}`);
            }
            const result = frame.locator(Result);
            const initial = await result.textContent();
            await frame.locator(Selector).click();
            const changed = await result.textContent();
            assert.notEqual(changed, initial, `${Name} / ${style} unchanged`);
            assert.ok(changed.includes(Contains), `${Name} / ${style} interaction: ${changed}`);
            assert.ok(await fits(), `${Name} / ${style} overflow`);
            assert.deepEqual(errors, [], `${Name} / ${style}: ${errors.join(', ')}`);
          }
        }
        for (const name of templates) {
          await page.selectOption('#template', name);
          await page.selectOption('#format', 'presentation-deck');
          assert.ok((await page.inputValue('textarea')).includes(`template: ${name}\n  format: presentation-deck`));
          await page.selectOption('#format', 'page');
          assert.doesNotMatch(await page.inputValue('textarea'), /format:/);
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
