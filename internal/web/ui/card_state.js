export const STALE_REVIEW_MS = 7 * 24 * 60 * 60 * 1000;

export const CARD_STATES = Object.freeze({
  waiting:   { label: 'Needs input',  tier: 'attention', hue: 'hsl(var(--st-review))',   icon: 'ask' },
  failed:    { label: 'Failed',       tier: 'attention', hue: 'rgb(var(--err))',         icon: 'alert' },
  running:   { label: 'Running',      tier: 'active',    hue: 'hsl(var(--st-progress))', icon: 'live', live: true },
  unmerged:  { label: 'Unmerged',     tier: 'active',    hue: 'hsl(var(--st-review))',   icon: 'branch' },
  queued:    { label: 'Queued',       tier: 'rest',      hue: 'rgb(var(--accent-bright))', icon: 'queued' },
  scheduled: { label: 'Scheduled',    tier: 'rest',      hue: 'hsl(var(--st-open))',     icon: 'clock' },
  paused:    { label: 'Paused',       tier: 'rest',      hue: 'hsl(var(--st-paused))',   icon: 'pause', dim: true },
  idle:      { label: 'Not running',  tier: 'rest',      hue: 'rgb(var(--tx-3))',        icon: 'idle' },
  open:      { label: 'Open',         tier: 'rest',      hue: 'hsl(var(--st-open))',     icon: 'open' },
  review:    { label: 'In review',    tier: 'rest',      hue: 'hsl(var(--st-review))',   icon: 'eye' },
  stale:     { label: 'Stale review', tier: 'rest',      hue: 'rgb(var(--warn))',        icon: 'hourglass' },
  merged:    { label: 'Merged',       tier: 'rest',      hue: 'hsl(var(--st-done))',     icon: 'merge', dim: true },
  done:      { label: 'Done',         tier: 'rest',      hue: 'hsl(var(--st-done))',     icon: 'check' },
  cancelled: { label: 'Cancelled',    tier: 'rest',      hue: 'hsl(var(--st-cancel))',   icon: 'cancel', dim: true },
  offline:   { label: 'Offline',      tier: 'rest',      hue: 'rgb(var(--warn))',        icon: 'alert' },
  other:     { label: '',             tier: 'rest',      hue: 'rgb(var(--tx-3))',        icon: 'open' },
});

// Section order inside a column. Only In progress and Done are split; every
// other column is one run of cards. The server's sort (boardColumnOrder in
// internal/daemon/board_query.go) must produce the same order, or a page
// boundary can split a section.
export const COLUMN_SECTIONS = Object.freeze({
  in_progress: [
    { key: 'waiting', label: 'Needs input' },
    { key: 'running', label: 'Running' },
    { key: 'failed',  label: 'Failed' },
    { key: 'queued',  label: 'Queued' },
    { key: 'paused',  label: 'Paused' },
    { key: 'idle',    label: 'Not running' },
    { key: 'offline', label: 'Offline' },
  ],
  done: [
    { key: 'unmerged', label: 'Unmerged' },
    { key: 'done',     label: 'Done' },
    { key: 'merged',   label: 'Merged' },
    { key: 'offline',  label: 'Offline' },
  ],
});

// Keep precedence in sync with boardCardState in internal/daemon/board_query.go.
export function cardStateKey(ticket, h) {
  const t = ticket || {};
  if (h.serverOffline?.(t)) return 'offline';
  if (h.needsLiveInput(t)) return 'waiting';
  if (h.executionActive(t) && t.status !== 'done' && t.status !== 'cancelled') return 'running';
  if (h.ticketFailed?.(t)) return 'failed';
  switch (t.status) {
    case 'open': return t.scheduled_at ? 'scheduled' : 'open';
    case 'todo': return 'queued';
    case 'paused': return 'paused';
    case 'in_progress': return 'idle';
    case 'human_review': return isStaleReview(t, h) ? 'stale' : 'review';
    case 'done':
      if (t.branch && t.merge_target && t.merge_state === 'unmerged') return 'unmerged';
      if (t.branch && t.merge_target && t.merge_state === 'merged') return 'merged';
      return 'done';
    case 'cancelled': return 'cancelled';
    default: return 'other';
  }
}

export function isStaleReview(ticket, h) {
  const at = Date.parse(h.reviewFinishedAt(ticket) || '');
  const now = h.now ?? Date.now();
  return Number.isFinite(at) && now - at > STALE_REVIEW_MS;
}

// Everything the card's state line needs, in one object. `colLabel` names a
// custom status column for the 'other' state.
export function deriveCardState(ticket, colKey, h, colLabel = '') {
  const t = ticket || {};
  const key = cardStateKey(t, h);
  const meta = CARD_STATES[key];
  const supervisor = !!h.epicIsAgent?.(t);
  const progress = (key === 'running' || key === 'waiting') && !supervisor ? h.cardStageProgress(t) : null;
  let detail = '';
  switch (key) {
    case 'running':
    case 'waiting':
      detail = supervisor ? 'supervising'
        : [t.stage, progress ? (progress.index + 1) + '/' + progress.total : ''].filter(Boolean).join(' · ');
      break;
    case 'paused':
    case 'failed': detail = !supervisor && t.stage ? 'at ' + t.stage : ''; break;
    case 'queued': detail = !supervisor && t.stage ? 'next: ' + t.stage : ''; break;
    case 'idle': detail = 'no agent attached'; break;
    case 'scheduled': {
      const chip = h.scheduleChip?.(t);
      detail = chip ? chip.abs + (chip.rel ? ' · ' + chip.rel : '') : '';
      break;
    }
    case 'unmerged': detail = '→ ' + t.merge_target; break;
    case 'merged': detail = (t.merge_via_epic ? 'via epic ' : '') + '→ ' + t.merge_target; break;
    default: detail = '';
  }
  const label = key === 'other' ? (colLabel || t.status || '') : meta.label;
  // Retries stay visible on any card that can still run again.
  const retry = t.attempt > 0 && t.status !== 'done' && t.status !== 'cancelled' ? t.attempt : 0;
  const inSections = COLUMN_SECTIONS[colKey];
  return {
    key,
    label,
    tier: meta.tier,
    icon: meta.icon,
    live: !!meta.live,
    dim: !!meta.dim,
    detail,
    retry,
    progress,
    // The time on the right takes the state's hue when it is news: elapsed
    // time of a live run, how long a question or a stale review has waited.
    timeTinted: key === 'running' || key === 'waiting' || key === 'failed' || key === 'stale',
    section: inSections && inSections.some(s => s.key === key) ? key : null,
    // Accessible summary for aria-label, e.g. "Running, implement · 1/5".
    spoken: label + (detail ? ', ' + detail : '') + (retry ? ', retry ' + retry : ''),
  };
}

// Group an already sorted column into its sections. Cards keep their order;
// a section with no cards is left out.
export function sectionize(list, colKey, h) {
  const order = COLUMN_SECTIONS[colKey];
  if (!order) return [{ key: null, label: '', tickets: list }];
  const buckets = new Map(order.map(s => [s.key, []]));
  const rest = [];
  for (const t of list) {
    const k = cardStateKey(t, h);
    (buckets.get(k) || rest).push(t);
  }
  const out = order.filter(s => buckets.get(s.key).length).map(s => ({ ...s, tickets: buckets.get(s.key) }));
  if (rest.length) out.push({ key: 'other', label: 'Other', tickets: rest });
  return out;
}
