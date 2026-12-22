# Offline page primitives

Both runtimes get the selected theme, `ka-*` CSS classes and `KontoraMotion`.
The React runtime also resolves named imports from `@kontora/artifacts`.
`kontora artifact list library` prints this guide and a working TSX example with every component.
Use only the parts that help the reader. For example, give a `Timeline` and `Scrubber` the same
`value` and `onChange` to inspect one instant. Set a common `max` on `BarChart` for comparisons.
Controls accept `value` and `onChange(next)` or manage their own `defaultValue`.
Use IDs for findings, graph nodes, filters and states; use zero-based indices for
slides, steps, sequence messages, timeline events and chart samples.

## HTML

Use semantic elements. Both runtimes expose `--paper`, `--panel`, `--ink`, `--muted`, `--rule` and `--accent` for custom drawings.
Use `--display` for headings and `--body` for text. Add `class="ka-masthead"` to an `h1` for the optional style illustration.
For example, the following binds a keyboard-operable range to two views without
keeping an animation loop running. The play button starts from the current
position or replays from the beginning. Moving the slider interrupts playback.

```html
<div class="ka-split">
  <section class="ka-panel" id="tracks">
    <h2>J-417</h2>
    <div data-ka-fill style="background:var(--accent);height:1rem"></div>
    <div data-ka-track style="width:25%;--ka-distance:300%">Writer</div>
  </section>
  <aside class="ka-inspector">
    <label class="ka-scrubber">Recovery
      <input id="time" type="range" min="0" max="10" value="3">
      <output id="outcome"></output>
    </label>
    <button id="play" type="button">Play</button>
  </aside>
</div>
<script>
  const time = document.querySelector('#time');
  const outcome = document.querySelector('#outcome');
  const button = document.querySelector('#play');
  KontoraMotion.play(time, 'synchronized-scrub', {
    targets: [document.querySelector('#tracks')],
    onFrame: (_, n) => outcome.textContent = n < 5 ? 'Pending' : 'Saved'
  });
  let pause;
  button.onclick = () => {
    if (pause) return pause();
    button.textContent = 'Pause';
    const cancel = KontoraMotion.play(time, 'timeline-playback', {
      onFinish() { pause = null; button.textContent = 'Play'; }
    });
    // Reduced motion can complete synchronously.
    if (button.textContent === 'Pause') pause = cancel;
  };
</script>
```

## Motion

`KontoraMotion.play(element, name, options)` returns a cancellation function.
Starting a new effect on that element interrupts the last one. `stop(element)`
also removes any scrub binding. Duration is in milliseconds. Use `change()` to
commit the final layout synchronously, not `onFinish(completed)`; animations are
optional, and `completed` is false on interruption. With reduced motion or a
hidden document, playback goes directly to the end and layout changes still run.

| Name | Target and options |
| --- | --- |
| `path-draw` | SVG geometry with a visible stroke |
| `message-travel` | Marker with a CSS `offset-path`; rests at 100% |
| `branch-change` | Selected SVG edge; set `aria-current="true"` on the active `data-ka-branch` |
| `synchronized-scrub` | Range; `targets` are ranges or containers receiving `--ka-progress` from 0 to 1 |
| `timeline-playback` | Range; optional `duration`, `targets`, `onFrame(fraction, value)` |
| `diagram-zoom` | Diagram; optional numeric `from` scale |
| `shared-element` | Element moved by `change()`, or pass a prior `getBoundingClientRect()` as `from` |
| `before-after-wipe` | After layer, above the before layer |
| `chart-transition` | Parent of horizontal bars |
| `reorder` | List; reorder children in `change()`, use stable `data-ka-key` if replacing children |
| `staged-reveal` | Container; optionally set `stagger` in milliseconds between children |
| `slide-transition` | Incoming slide; `reverse: true` for backward navigation |
