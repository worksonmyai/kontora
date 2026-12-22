// The authored DOM is the final frame. Effects only decorate a state change;
// cancelling an effect never rolls back the selected route or hides content.
(() => {
  const active = new Map();
  // Scrub listeners don't schedule frames or keep detached inputs alive.
  const bindings = new WeakMap();
  const reduce = matchMedia('(prefers-reduced-motion: reduce)');
  const still = () => document.hidden || reduce.matches;
  function stop(element) {
    active.get(element)?.();
    bindings.get(element)?.();
  }
  function settle() {
    if (still()) for (const cancel of [...active.values()]) cancel(true);
  }
  document.addEventListener('visibilitychange', settle);
  reduce.addEventListener('change', settle);

  // Ranges are linked by fraction, not by units. Non-input followers can
  // themselves contain any number of data-ka-track/fill/wipe descendants.
  function sync(range, targets, onFrame) {
    const min = Number(range.min || 0), max = Number(range.max || 100);
    const progress = (Number(range.value) - min) / (max - min || 1);
    for (const target of targets) {
      target.style.setProperty('--ka-progress', progress);
      if (target.type === 'range') {
        const start = Number(target.min || 0);
        target.value = start + progress * (Number(target.max || 100) - start);
      }
    }
    onFrame?.(progress, Number(range.value));
  }

  function playback(range, {targets = [], duration = 2400, onFrame, onFinish}) {
    const min = Number(range.min || 0), max = Number(range.max || 100);
    const start = Number(range.value) >= max ? min : Number(range.value);
    const epoch = performance.now();
    let id;
    function update(value) {
      range.value = value;
      sync(range, targets, onFrame);
      range.dispatchEvent(new Event('input', {bubbles: true}));
    }
    function interrupt(event) { if (event.isTrusted) cancel(); }
    function cancel(finish = false) {
      if (active.get(range) !== cancel) return;
      active.delete(range);
      cancelAnimationFrame(id);
      range.removeEventListener('input', interrupt);
      if (finish) update(max);
      onFinish?.(finish);
    }
    function tick(now) {
      if (!range.isConnected) return cancel();
      const value = start + (max - min) * Math.max(0, now - epoch) / duration;
      if (value >= max || still()) return cancel(true);
      id = requestAnimationFrame(tick);
      update(value);
    }
    active.set(range, cancel);
    range.addEventListener('input', interrupt);
    if (still() || duration <= 0 || max <= min) cancel(true);
    else tick(epoch);
    return () => cancel();
  }

  // For shared-element/reorder, change the layout in options.change().
  // data-ka-key lets a newly mounted element inherit its predecessor's box.
  function play(el, name, options = {}) {
    if (name === 'synchronized-scrub') {
      bindings.get(el)?.();
      const frame = () => sync(el, options.targets || [], options.onFrame);
      const cancel = () => {
        if (bindings.get(el) !== cancel) return;
        el.removeEventListener('input', frame);
        bindings.delete(el);
      };
      bindings.set(el, cancel);
      el.addEventListener('input', frame);
      frame();
      return cancel;
    }
    active.get(el)?.();
    if (name === 'timeline-playback') return playback(el, options);
    if (name === 'message-travel') el.dataset.kaMessage = '';
    const group = name === 'reorder' || name === 'staged-reveal' || name === 'chart-transition';
    const items = () => group ? [...el.children] : [el];
    const key = item => item.dataset.kaKey ?? item;
    const boxes = new Map();
    if (!still() && (name === 'reorder' || name === 'shared-element')) {
      for (const item of items()) boxes.set(key(item), item.getBoundingClientRect());
    }
    options.change?.();
    const animations = [];
    const tempo = getComputedStyle(el).getPropertyValue('--tempo').trim().match(/^([\d.]+)ms\s+(.+)$/);
    const duration = options.duration ?? (tempo ? Number(tempo[1]) : 420);
    const easing = options.easing || tempo?.[2] || 'ease-out';
    function cancel(finish = false) {
      if (active.get(el) !== cancel) return;
      active.delete(el);
      for (const animation of animations) animation.cancel();
      options.onFinish?.(finish);
    }
    active.set(el, cancel);
    if (!still() && duration > 0) {
      for (const [index, item] of items().entries()) {
        let from, delay = 0;
        switch (name) {
          case 'path-draw': {
            const length = item.pathLength?.baseVal.value || item.getTotalLength();
            from = {strokeDasharray: String(length), strokeDashoffset: String(length)};
            break;
          }
          case 'message-travel':
            from = {offsetDistance: '0%'};
            break;
          case 'branch-change': from = {opacity: .3, strokeWidth: '7px'}; break;
          case 'diagram-zoom': from = {scale: String(options.from ?? .78)}; break;
          case 'shared-element': case 'reorder': {
            const old = options.from || boxes.get(key(item));
            const box = item.getBoundingClientRect();
            if (!old || !box.width || !box.height) continue;
            from = {transformOrigin: '0 0', transform: `translate(${old.left - box.left}px,${old.top - box.top}px) scale(${old.width / box.width},${old.height / box.height})`};
            break;
          }
          case 'before-after-wipe': from = {clipPath: 'inset(0 100% 0 0)'}; break;
          case 'chart-transition': from = {scale: '0 1', transformOrigin: 'left center'}; break;
          case 'staged-reveal':
            delay = Math.min(index, 10) * (options.stagger ?? 55);
            from = {opacity: 0, translate: '0 12px'};
            break;
          case 'slide-transition': from = {opacity: 0, translate: `${options.reverse ? '-' : ''}12% 0`}; break;
          default: cancel(); throw new Error(`Unknown motion: ${name}`);
        }
        const to = {};
        if (name === 'message-travel') to.offsetDistance = '100%';
        if (name === 'before-after-wipe') to.clipPath = 'inset(0 0 0 0)';
        if (name === 'path-draw') Object.assign(to, {strokeDasharray: from.strokeDasharray, strokeDashoffset: '0'});
        if (from.transformOrigin) to.transformOrigin = from.transformOrigin;
        animations.push(item.animate([from, to], {duration, delay, easing, fill: 'backwards'}));
      }
    }
    if (!animations.length) cancel(true);
    else Promise.all(animations.map(a => a.finished)).then(() => cancel(true), () => cancel());
    return () => cancel();
  }
  globalThis.KontoraMotion = {play, stop};
})();
