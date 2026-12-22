import assert from 'node:assert/strict';
import test from 'node:test';

// Model the two signals which are difficult to trigger reliably with a
// headless browser (especially background tabs), not the animation engine.
const media = new EventTarget();
globalThis.matchMedia = () => media;
globalThis.document = new EventTarget();
const frames = new Set();
globalThis.requestAnimationFrame = fn => { frames.add(fn); return fn; };
globalThis.cancelAnimationFrame = fn => frames.delete(fn);
await import('./motion.js');
const {play, stop} = globalThis.KontoraMotion;
const slider = () => Object.assign(new EventTarget(), {
  isConnected: true, min: '10', max: '20', value: 15, type: 'range', style: {setProperty() {}},
});

test('interrupt, replay and settle without waiting for a background frame', () => {
  const range = slider(), completions = [];
  const start = () => play(range, 'timeline-playback', {onFinish: done => completions.push(done)});
  const old = start();
  start();
  old(); // a stale cleanup must not stop the new animation
  assert.equal(frames.size, 1);
  document.hidden = true;
  document.dispatchEvent(new Event('visibilitychange'));
  assert.equal(range.value, 20);
  assert.equal(frames.size, 0);
  document.hidden = false;
  start();
  assert.equal(range.value, 10);
  media.matches = true;
  media.dispatchEvent(new Event('change'));
  assert.equal(range.value, 20);
  start();
  assert.equal(frames.size, 0);
  assert.deepEqual(completions, [false, true, true, true]);
  media.matches = false;
});

test('scrub maps different units and remains interactive under reduced motion', () => {
  const source = slider(), follower = Object.assign(slider(), {min:'0', max:'100'});
  const bind = () => play(source, 'synchronized-scrub', {targets:[follower]});
  const old = bind();
  assert.equal(follower.value, 50);
  bind();
  old();
  media.matches = true;
  media.dispatchEvent(new Event('change'));
  source.value = 19;
  source.dispatchEvent(new Event('input'));
  assert.equal(follower.value, 90);
  stop(source);
  source.value = 10;
  source.dispatchEvent(new Event('input'));
  assert.equal(follower.value, 90);
});
