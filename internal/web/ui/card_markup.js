// Lucide glyphs, 24×24, stroked with currentColor.
export const STATE_ICONS = Object.freeze({
  ask: '<path d="M7.9 20A9 9 0 1 0 4 16.1L2 22Z"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><path d="M12 17h.01"/>',
  alert: '<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z"/><path d="M12 9v4"/><path d="M12 17h.01"/>',
  branch: '<line x1="6" x2="6" y1="3" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>',
  queued: '<circle cx="12" cy="12" r="8" stroke-dasharray="2.6 3"/>',
  clock: '<circle cx="12" cy="12" r="9"/><polyline points="12 7 12 12 15.5 14"/>',
  pause: '<rect x="7" y="5" width="3" height="14" rx=".5"/><rect x="14" y="5" width="3" height="14" rx=".5"/>',
  idle: '<circle cx="12" cy="12" r="9"/><path d="m9 15 6-6"/>',
  open: '<circle cx="12" cy="12" r="8"/>',
  eye: '<path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/>',
  hourglass: '<path d="M5 22h14"/><path d="M5 2h14"/><path d="M17 22v-4.17a2 2 0 0 0-.59-1.42L12 12l-4.41 4.41A2 2 0 0 0 7 17.83V22"/><path d="M7 2v4.17a2 2 0 0 0 .59 1.42L12 12l4.41-4.41A2 2 0 0 0 17 6.17V2"/>',
  merge: '<circle cx="18" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><path d="M6 21V9a9 9 0 0 0 9 9"/>',
  check: '<path d="M20 6 9 17l-5-5"/>',
  cancel: '<circle cx="12" cy="12" r="9"/><path d="m15 9-6 6"/><path d="m9 9 6 6"/>',
});

// Workflow glyphs for the footer. Workflows are user-configured, so a name not
// listed here gets the generic glyph; the name itself is always in the title
// and the accessible label.
export const WORKFLOW_ICONS = Object.freeze({
  'push-pr': '<circle cx="18" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><path d="M13 6h3a2 2 0 0 1 2 2v7"/><line x1="6" x2="6" y1="9" y2="21"/>',
  'commit-no-push': '<circle cx="12" cy="12" r="3"/><line x1="3" x2="9" y1="12" y2="12"/><line x1="15" x2="21" y1="12" y2="12"/>',
  supervisor: '<path d="M12 8V4H8"/><rect x="4" y="8" width="16" height="12" rx="2"/><path d="M9 13v2M15 13v2"/>',
  default: '<rect width="8" height="8" x="3" y="3" rx="2"/><path d="M7 11v4a2 2 0 0 0 2 2h4"/><rect width="8" height="8" x="13" y="13" rx="2"/>',
});

const svg = (paths, size, strokeWidth = 2.3) =>
  '<svg width="' + size + '" height="' + size + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="' + strokeWidth
  + '" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + paths + '</svg>';

export function stateGlyphHTML(iconKey, size = 12) {
  if (iconKey === 'live') return '<span class="kt-state-dot pulse-dot" aria-hidden="true"></span>';
  return svg(STATE_ICONS[iconKey] || STATE_ICONS.open, size);
}

// Attributes for the card root. Keep the existing classes too (is-waiting,
// card-state-running, card-state-paused, is-merged): other rules and tests
// read them.
export function cardStateAttrs(state) {
  return ' data-state="' + state.key + '" data-tier="' + state.tier + '"' + (state.dim ? ' data-dim' : '');
}

export function statePillHTML(state, esc) {
  return stateGlyphHTML(state.icon) + '<span>' + esc(state.label) + '</span>';
}

export function stateLineHTML(state, timeSpanHTML, esc) {
  return '<div class="kt-state-line">'
    + '<span class="kt-state">' + statePillHTML(state, esc) + '</span>'
    + (state.detail ? '<span class="kt-state-detail" title="' + esc(state.detail) + '">' + esc(state.detail) + '</span>'
                    : '<span class="kt-state-detail"></span>')
    + (state.retry ? '<span class="kt-state-retry">' + esc('retry ' + state.retry) + '</span>' : '')
    + (timeSpanHTML || '')
    + '</div>';
}

// Stage track, full width under the title. Only running and waiting cards draw
// it: a paused card never shows a live track. `progress` is cardStageProgress().
export function trackHTML(state, progress, esc) {
  if (!progress || !(state.key === 'running' || state.key === 'waiting')) return '';
  const segs = progress.segments.map(s => '<span class="card-seg" data-state="' + esc(s) + '"></span>').join('');
  return '<div class="card-stage-track kt-track" role="img" aria-label="' + esc(progress.label) + '" title="' + esc(progress.label) + '">' + segs + '</div>';
}

// The click handler and focus restore both find the filter button by .machine-tag.
export function footerHTML(parts, esc) {
  const p = parts;
  const left = '<span class="kt-foot-left">'
    + (p.project
      ? '<span class="kt-foot-dot" data-pipe-color="' + esc(p.projectHue || 'none') + '" aria-hidden="true"></span>'
        + '<span class="kt-foot-project">' + esc(p.project) + '</span>'
      : '')
    + '<span class="kt-foot-id">' + p.refHTML + '</span>'
    + (p.agent ? '<span class="kt-foot-agent">· ' + esc(p.agent) + '</span>' : '')
    + '</span>';
  let machine = '';
  if (p.machine) {
    const inner = p.machineIconHTML + '<span class="truncate">' + esc(p.machine) + '</span>';
    machine = p.machineIsButton
      ? '<button type="button" class="kt-foot-machine machine-tag" data-pipe-color="' + esc(p.machineHue || 'none') + '"'
        + ' data-machine="' + esc(p.machine) + '" title="' + esc(p.machineTitle || p.machine)
        + '" aria-label="' + esc('Filter by machine ' + p.machine) + '">' + inner + '</button>'
      : '<span class="kt-foot-machine" title="' + esc(p.machineTitle || p.machine) + '">' + inner + '</span>';
  }
  if (p.stale) machine += '<span class="text-warn" title="' + esc(p.stale) + '">Stale</span>';
  const flow = p.workflow
    ? '<span class="kt-foot-flow" role="img" title="' + esc(p.workflow + ' workflow') + '" aria-label="' + esc(p.workflow + ' workflow') + '">'
      + svg(WORKFLOW_ICONS[p.workflow] || WORKFLOW_ICONS.default, 12, 2) + '</span>'
    : '';
  return '<div class="card-footer kt-foot">' + left + machine + flow + '</div>';
}

// The drag filter skips .col-divider.
export function sectionLabelHTML(label, count, esc) {
  return '<div class="col-divider kt-section" aria-hidden="true"><span>' + esc(label) + '</span>'
    + '<span class="kt-section-count">' + esc(String(count)) + '</span></div>';
}
