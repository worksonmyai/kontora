const MINUTE = 60000;
const DAY = 24 * 60 * MINUTE;
const UNITS = { m: MINUTE, h: 60 * MINUTE, d: DAY, w: 7 * DAY };
const HOUR = UNITS.h;

export const boardTimePresets = [
  { key: '', label: 'Any time', short: 'Any time' },
  { key: '1h', label: 'Last 1 hour', short: 'Last 1h' },
  { key: '3h', label: 'Last 3 hours', short: 'Last 3h' },
  { key: '24h', label: 'Last 24 hours', short: 'Last 24h' },
  { key: 'today', label: 'Today', short: 'Today' },
  { key: 'yesterday', label: 'Yesterday', short: 'Yesterday' },
  { key: '7d', label: 'Last 7 days', short: 'Last 7d' },
];

export function boardDateInput(date) {
  const pad = n => String(n).padStart(2, '0');
  return `${String(date.getFullYear()).padStart(4, '0')}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

export function parseBoardDate(value) {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) return null;
  const date = new Date(0);
  date.setFullYear(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
  date.setHours(0, 0, 0, 0);
  return boardDateInput(date) === value ? date : null;
}

function timeEdge(value, now, end = false) {
  if (value === 'now') return now;
  const relative = /^now-(\d+)([mhdw])$/.exec(value);
  if (relative) {
    const offset = Number(relative[1]) * UNITS[relative[2]];
    return Number.isSafeInteger(offset) ? now - offset : NaN;
  }
  const date = parseBoardDate(value);
  if (!date) return NaN;
  if (!end) return date.getTime();
  date.setDate(date.getDate() + 1);
  return date.setHours(0, 0, 0, 0) - 1;
}

export function boardCustomRange(value, now) {
  const parts = value.split('..');
  if (parts.length !== 2) return null;
  let [from, to] = parts;
  const start = timeEdge(from, now);
  const end = timeEdge(to, now, true);
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null;
  if (start > end) [from, to] = [to, from];
  return { from, to, start: timeEdge(from, now), end: timeEdge(to, now, true) };
}

export function boardTimeBounds(value, now) {
  switch (value) {
    case '1h': return { start: now - HOUR, end: Infinity };
    case '3h': return { start: now - 3 * HOUR, end: Infinity };
    case '24h': return { start: now - DAY, end: Infinity };
    case '7d': return { start: now - 7 * DAY, end: Infinity };
    case 'today':
    case 'yesterday': {
      const date = new Date(now);
      const midnight = date.setHours(0, 0, 0, 0);
      if (value === 'today') return { start: midnight, end: now };
      date.setDate(date.getDate() - 1);
      return { start: date.setHours(0, 0, 0, 0), end: midnight - 1 };
    }
    default: return boardCustomRange(value, now);
  }
}

export function boardLastActivity(ticket) {
  let latest = -Infinity;
  for (const key of ['updated_at', 'finished_at', 'started_at', 'created_at']) {
    const ts = Date.parse(ticket[key]);
    if (ts > latest) latest = ts;
  }
  return latest;
}

export function boardTimeLabel(value) {
  const preset = boardTimePresets.find(p => p.key === value);
  if (preset) return preset.short;
  const relative = /^now-(\d+[mhdw])\.\.now$/.exec(value);
  if (relative) return 'Last ' + relative[1];
  const dateLabel = edge => parseBoardDate(edge)?.toLocaleDateString(undefined, { month: 'short', day: 'numeric' }) || edge;
  return value.split('..').map(dateLabel).join(' – ');
}
