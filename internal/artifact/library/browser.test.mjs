import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {chromium, webkit} from '../../web/testdata/node_modules/playwright/index.mjs';

const [html, guide] = JSON.parse(readFileSync(0, 'utf8'));
const browser = await ({chromium, webkit})[process.argv[2]].launch();
try {
  const page = await browser.newPage({reducedMotion:'no-preference'});
  page.setDefaultTimeout(4000);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', msg => { if (msg.type() === 'error') errors.push(msg.text()); });
  await page.setContent(html);
  await page.locator('.ka-graph').waitFor();
  for (const width of [1440,1024,390]) {
    await page.setViewportSize({width, height: 850});
    const layout = await page.evaluate(() => ({
      overflow: document.documentElement.scrollWidth - innerWidth,
      stacked: document.querySelector('.ka-inspector').offsetTop > document.querySelector('.ka-panel').offsetTop,
    }));
    assert.deepEqual(layout, {overflow: 0, stacked: width === 390});
  }
  await page.locator('.ka-command input').fill('journ');
  await page.keyboard.press('Enter');
  assert.equal(await page.locator('.ka-inspector h3').textContent(), 'Journal');
  assert.equal(await page.locator('.ka-graph [aria-pressed=true]').textContent(), 'Journal');
  await page.locator('.ka-graph button').first().press('Space');
  assert.equal(await page.locator('.ka-filter select').inputValue(), 'Queue');
  await page.locator('.ka-machine button').click();
  assert.equal(await page.locator('.ka-machine output').textContent(), 'Writer');
  const headers = page.locator('.ka-table th button');
  const values = page.locator('.ka-table tbody td:last-child');
  await headers.last().click();
  assert.deepEqual(await values.allTextContents(), ['-12', '-2', '1.11', '1.2']);
  await headers.last().click();
  assert.deepEqual(await values.allTextContents(), ['1.2', '1.11', '-2', '-12']);
  await headers.first().click();
  assert.deepEqual(await values.allTextContents(), ['-2', '1.11', '-12', '1.2']);
  await page.locator('.ka-compare input').press('End');
  assert.equal(await page.locator('.ka-compare output').textContent(), '100');
  await page.locator('.ka-navigation button').last().press('End');
  assert.equal(await page.locator('.ka-slide h2').textContent(), 'Journal');
  await page.keyboard.press('ArrowLeft');
  assert.equal(await page.locator('.ka-slide h2').textContent(), 'Writer');
  await page.locator('.ka-playback button').click();
  await page.getByText('Replay', {exact:true}).waitFor();
  assert.equal(await page.locator('.ka-slide h2').textContent(), 'Journal');

  // Verify native keyframes, fresh layout measurement, cleanup and replay.
  const effects = await page.evaluate(async () => {
    const {play} = KontoraMotion;
    const element = document.createElement('div');
    element.innerHTML = '<div>First</div><div>Second</div>';
    document.body.append(element);
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.innerHTML = '<path stroke="red" d="M0 10 H200" />';
    document.body.append(svg);
    const message = document.createElement('div');
    message.style.offsetPath = 'path("M0 10 H200")';
    document.body.append(message);
    const results = {};
    for (const name of ['path-draw','message-travel','branch-change','diagram-zoom','shared-element',
        'before-after-wipe','chart-transition','reorder','staged-reveal','slide-transition']) {
      const target = name === 'path-draw' ? svg.firstChild : name === 'message-travel' ? message : element;
      const change = () => {
        if (name === 'reorder') element.prepend(element.lastChild);
        if (name === 'shared-element') element.style.marginLeft = '30px';
      };
      const cancel = play(target, name, {duration:1000, change});
      results[name] = target.getAnimations({subtree:true}).length;
      cancel();
      if (target.getAnimations({subtree:true}).length) throw Error(`still active: ${name}`);
    }
    if (getComputedStyle(message).offsetDistance !== '100%') throw Error('message lost its destination');
    await new Promise(resolve => play(element, 'slide-transition', {duration: 30, onFinish: resolve}));
    if (element.getAnimations().length) throw Error('animation did not settle');
    return results;
  });
  assert.equal(Object.keys(effects).length, 10);
  for (const [name, count] of Object.entries(effects)) assert.ok(count > 0, name);
  await page.emulateMedia({reducedMotion:'reduce', colorScheme:'dark'});
  await page.locator('.ka-playback input').press('Home');
  assert.equal(await page.locator('.ka-slide h2').textContent(), 'Queue');
  await page.locator('.ka-playback button').click();
  await page.getByText('Replay', {exact:true}).waitFor();
  assert.equal(await page.locator('.ka-slide h2').textContent(), 'Journal');
  assert.equal(await page.evaluate(() => {
    const target = document.querySelector('.ka-slide');
    KontoraMotion.play(target, 'slide-transition', {change: () => target.dataset.done = 'true'});
    return target.dataset.done === 'true' && !target.getAnimations().length;
  }), true);
  await page.goto('about:blank');
  await page.setContent(guide);
  assert.equal(await page.locator('#outcome').textContent(), 'Pending');
  await page.locator('#time').press('End');
  assert.equal(await page.locator('#outcome').textContent(), 'Saved');
  await page.locator('#time').press('Home');
  await page.locator('#play').press('Enter');
  assert.equal(await page.locator('#time').inputValue(), '10');
  assert.equal(await page.locator('#outcome').textContent(), 'Saved');
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
