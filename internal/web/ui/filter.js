// The search-box filter grammar and the matcher the board runs it through.

import { boardCustomRange, boardLastActivity, boardTimeBounds, boardTimePresets } from './board_filter_time.js';

export const boardFlags = [
  { key: 'needs-input', label: 'Needs input' },
  { key: 'unmerged', label: 'Unmerged' },
  { key: 'retry', label: 'Retried' },
  { key: 'scheduled', label: 'Scheduled' },
  { key: 'shipped-today', label: 'Shipped today', shortcut: true },
  { key: 'waiting', label: 'Waiting', shortcut: true },
  { key: 'scheduled-today', label: 'Scheduled today', shortcut: true },
  { key: 'failed-today', label: 'Failed today', shortcut: true },
  { key: 'running', label: 'Running', shortcut: true },
];

export function filterToken(term) {
  const match = /^([a-z]+):(=?)(.*)$/is.exec(term);
  if (!match) return null;
  const key = match[1].toLowerCase();
  const exact = match[2] === '=';
  const value = filterUnquote(match[3]);
  return { key, exact, value: key === 'project' && exact ? value : value.toLowerCase() };
}

export function ticketEpicID(ticket) {
  return ticket.kind === 'epic' ? ticket.id : ticket.parent?.id;
}

// Split a filter box into terms. A double-quoted run counts as one term, which
// is how a project or agent name that has a space in it survives the split.
// Quoted runs support escaped quotes and backslashes. An unclosed quote runs
// to the end of the box, so the term is whole while the
// closing quote is still being typed. Case is left alone: the archive box maps
// a chip back onto the substring the user typed, so it needs the terms as
// written.
export function filterSplitTerms(q) {
  return String(q == null ? '' : q).match(/(?:[^\s"]+|"(?:\\["\\]|[^"\\]|\\(?!["\\]))*"?)+/g) || [];
}

export function filterUnquote(s) {
  return String(s || '').replace(/"(?:\\["\\]|[^"\\]|\\(?!["\\]))*"?/g, part =>
    part.slice(1).replace(/\\(["\\])|"$/g, (_, escaped) => escaped || ''));
}

export function kontoraFilter() {
  let parsedSrc;
  let cachedQuery;
  return {
    // Filter-box terms that address one field instead of the free-text fields.
    _filterTokenKeys: ['project', 'agent', 'epic', 'machine', 'active', 'is'],

    _filterTerms(q) {
      return filterSplitTerms(q);
    },

    // Split the filter box into its `<key>:<value>` tokens and the free text
    // left over. Only exact project values retain their case. An unknown key
    // stays free text. A known key with nothing after the colon constrains
    // nothing while it is being typed. Callers do not mutate the cached result.
    parseFilterQuery(q) {
      var raw = q || '';
      if (parsedSrc === raw) return cachedQuery;
      var parsed = { text: '' };
      this._filterTokenKeys.forEach(k => { parsed[k] = []; });
      var free = [];
      this._filterTerms(raw).forEach(term => {
        const token = filterToken(term);
        if (!this._filterTokenKeys.includes(token?.key)) {
          free.push(this._unquote(term).toLowerCase());
          return;
        }
        const { key, exact, value } = token;
        if (!value) return;
        if (key === 'is' && !boardFlags.some(flag => flag.key === value)) return;
        if (key === 'active' && !boardTimePresets.some(preset => preset.key === value) && !boardCustomRange(value, 0)) return;
        parsed[key].push({ value, exact });
      });
      // Free text on both sides of a token is rejoined, so `fonts project:x bar`
      // looks for the one substring "fonts bar" — the same single-substring
      // match a query with no token in it has always been.
      parsed.text = free.join(' ');
      parsedSrc = raw;
      cachedQuery = parsed;
      return parsed;
    },

    _unquote: filterUnquote,

    _quoteFilterValue(value) {
      return /^=|[\s"]/.test(value) ? '"' + value.replace(/["\\]/g, '\\$&') + '"' : value;
    },

    filterQueryEmpty(parsed) {
      return !parsed.text && this._filterTokenKeys.every(k => parsed[k].length === 0);
    },

    // Tokens of different keys narrow together; repeats of one key widen it. A
    // typed value matches as a substring, so a half-typed name still narrows;
    // the `=` form matches the whole field, so `project:=api` excludes `api-sdk`.
    _tokenMatches(values, field, exactCase = false) {
      const raw = field || '';
      const folded = raw.toLowerCase();
      return values.some(v => v.exact ? (exactCase ? raw : folded) === v.value : folded.includes(v.value));
    },

    ticketMatchesBoardFlag(ticket, flag) {
      switch (flag) {
        case 'needs-input': return this.needsLiveInput(ticket);
        case 'unmerged': return ticket.status === 'done' && ticket.merge_state === 'unmerged';
        case 'retry': return ticket.attempt > 0;
        case 'scheduled': return ticket.status === 'open' && !!ticket.scheduled_at;
        // Today links use scoped reads. The browser's local day and the
        // board card's display timestamps are not authoritative for them.
        default: return false;
      }
    },

    // Resolve time once per pass, not once per ticket. Facet counts skip their own key.
    prepareFilterQuery(parsed) {
      const now = this.now ?? Date.now();
      return { ...parsed, timeBounds: parsed.active.map(({ value }) => boardTimeBounds(value, now)) };
    },

    ticketMatchesQuery(ticket, q, extraTextFields, skipKey) {
      var parsed = typeof q === 'object' && q !== null ? q : this.parseFilterQuery(q);
      if (skipKey !== 'project' && parsed.project.length && !this._tokenMatches(parsed.project, this.ticketProjectName(ticket), true)) return false;
      if (skipKey !== 'agent' && parsed.agent.length && !this._tokenMatches(parsed.agent, ticket.agent)) return false;
      if (ticket.status !== 'open' && skipKey !== 'machine' && parsed.machine.length &&
          !this._tokenMatches(parsed.machine, this.sourceName(ticket))) return false;
      if (skipKey !== 'epic' && parsed.epic.length && !this._tokenMatches(parsed.epic, ticketEpicID(ticket))) return false;
      if (skipKey !== 'is' && parsed.is.length && !parsed.is.some(({ value }) => this.ticketMatchesBoardFlag(ticket, value))) return false;
      if (skipKey !== 'active' && parsed.active.length) {
        const ts = boardLastActivity(ticket);
        const bounds = parsed.timeBounds ?? this.prepareFilterQuery(parsed).timeBounds;
        if (!bounds.some(({ start, end }) => ts >= start && ts <= end)) return false;
      }
      if (!parsed.text) return true;
      var fields = [ticket.title, ticket.id, this.pathBasename(ticket.path), ticket.pipeline];
      (extraTextFields || []).forEach(k => fields.push(ticket[k]));
      return fields.some(f => f && f.toLowerCase().includes(parsed.text));
    },
  };
}
