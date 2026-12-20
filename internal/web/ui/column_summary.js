import { cardStateKey } from './card_state.js';

// Legend entries per column, in display order. `noun` takes the count.
export const COLUMN_LEGEND = Object.freeze({
  open: [
    { key: 'scheduled', noun: () => 'scheduled' },
    { key: 'open',      noun: n => (n === 1 ? 'draft' : 'drafts') },
  ],
  in_progress: [
    { key: 'waiting', noun: n => (n === 1 ? 'needs input' : 'need input') },
    { key: 'running', noun: () => 'running' },
    { key: 'failed',  noun: () => 'failed' },
    { key: 'queued',  noun: () => 'queued' },
    { key: 'paused',  noun: () => 'paused' },
    { key: 'idle',    noun: () => 'not running' },
  ],
  human_review: [
    { key: 'stale',  noun: () => 'stale' },
    { key: 'review', noun: () => 'in review' },
  ],
  done: [
    { key: 'unmerged', noun: () => 'unmerged' },
    { key: 'done',     noun: () => 'done' },
    { key: 'merged',   noun: () => 'merged' },
  ],
});

// Only states with a matching board filter can act as buttons.
const LEGEND_FILTER = Object.freeze({
  waiting: 'needs-input',
  unmerged: 'unmerged',
  scheduled: 'scheduled',
  running: 'running',
});

export function countStates(list, h) {
  const counts = Object.create(null);
  for (const t of list) {
    const k = cardStateKey(t, h);
    counts[k] = (counts[k] || 0) + 1;
  }
  return counts;
}

// { items: [{ key, count, text, filter }], segments: [{ key, grow }] } or null
// for a column with no legend (custom statuses, Cancelled, Archived).
export function columnSummary(colKey, counts) {
  const legend = COLUMN_LEGEND[colKey];
  if (!legend || !counts) return null;
  const items = [];
  for (const { key, noun } of legend) {
    const count = counts[key];
    if (count > 0) items.push({ key, count, text: count + ' ' + noun(count), filter: LEGEND_FILTER[key] || null });
  }
  return { items, segments: items.map(i => ({ key: i.key, grow: i.count })) };
}
