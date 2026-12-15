import { boardCustomRange, boardLastActivity, boardTimeBounds, boardTimeLabel, boardTimePresets } from './board_filter_time.js';

const MAX_SUGGESTIONS = 4;
const ACTIVITY_HINT = 'one at a time · or a range: 2026-12-01..now';
const TYPES = {
  project: { name: 'project', group: 'Projects', placeholder: 'Show only a project…' },
  agent: { name: 'agent', group: 'Agents', placeholder: 'Show only an agent…' },
  machine: { name: 'machine', group: 'Machines', placeholder: 'Show tickets from a machine…' },
  epic: { name: 'epic', group: 'Epics', placeholder: 'Show an epic…' },
  active: { name: 'last activity', group: 'When', label: 'activity', placeholder: '6h, 3d, or a date range…' },
  is: { name: 'status', group: 'Status', placeholder: 'Needs input, unmerged, retried…' },
  view: { name: 'saved view', group: 'Saved views', placeholder: 'Find a saved view…' },
};
const DESCRIPTIONS = {
  'needs-input': 'an agent is waiting for your reply',
  unmerged: 'done, but its branch is not in the target yet',
  retry: 'ran more than once',
  scheduled: 'open, with a start time',
};
const CLOCK = 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM12 7v5l3.5 2';
const BOOKMARK = 'M6 4h12v17l-6-4-6 4z';
const ACTIVITY_PRESETS = boardTimePresets.filter(preset => preset.key);
const FILTER_ACTIONS = new Set(['filterdrill', 'filtervalue', 'filteractive', 'filtersave', 'filterclear', 'viewapply']);

function highlight(text, query, start = text.toLowerCase().indexOf(query)) {
  if (!query || start < 0) return null;
  return [text.slice(0, start), text.slice(start, start + query.length), text.slice(start + query.length)];
}

function typedActivity(query, now) {
  const duration = /^(\d+)\s*([mhdw])$/.exec(query);
  const range = boardCustomRange(duration ? `now-${duration[1]}${duration[2]}..now` : query, now);
  return range ? `${range.from}..${range.to}` : '';
}

function countsSub(row) {
  if (row.count == null) return '';
  if (row.count === 0) return 'no tickets on the board';
  const { running, open, human_review: review } = row.statusCounts || {};
  return [`${row.count} on board`, running && `${running} running`, open && `${open} open`, review && `${review} in review`]
    .filter(Boolean).join(' · ');
}

function valueMatch(key, row, query) {
  const label = row.label.toLowerCase();
  let start = label.indexOf(query);
  if (key === 'epic') {
    while (start > 0 && /[\p{L}\p{N}]/u.test(label[start - 1])) start = label.indexOf(query, start + 1);
  }
  const valueStart = (key === 'active' || key === 'epic') ? row.value.indexOf(query) : -1;
  if (start < 0 && valueStart < 0) return null;
  return { start, prefix: start === 0 || valueStart === 0 };
}

export function kontoraPaletteFilters() {
  let boardRead;
  let boardTimer;
  let boardSignature;
  let paletteBoard;

  return {
    paletteFilterKey: '',

    paletteFilterPlaceholder() { return TYPES[this.paletteFilterKey]?.placeholder; },
    paletteFilterScopeLabel() { return TYPES[this.paletteFilterKey]?.name; },

    _paletteFilterGlyph(key, value, machine) {
      switch (key) {
        case 'project': return { glyph: '●', glyphClass: 'text-[hsl(var(--pipe-h))]', pipeColor: this.pipelineColorByName(value) };
        case 'agent': return { glyphPath: 'M12 7V4M8 13h.01M16 13h.01M7 7h10a3 3 0 0 1 3 3v6a3 3 0 0 1-3 3H7a3 3 0 0 1-3-3v-6a3 3 0 0 1 3-3Z' };
        case 'machine': return { glyphPath: 'M8 21h8m-4-4v4M4 3h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2Z',
          glyphClass: 'text-[hsl(var(--pipe-h))]', pipeColor: machine?.local ? this.localMachineHue() : machine?.hue || this.pipelineColorByName(value) };
        case 'epic': return { glyphPath: 'M12 1v22', glyphWidth: 6, glyphClass: 'text-[hsl(var(--pipe-h))]', pipeColor: this.pipelineColorByName(value) };
        case 'active': return { glyphPath: CLOCK, glyphClass: 'text-st-open' };
        case 'is':
          switch (value) {
            case 'needs-input': return { glyphPath: 'M21 11.5a8.4 8.4 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.4 8.4 0 0 1-3.8-.9L3 21l1.9-5.7a8.4 8.4 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.4 8.4 0 0 1 3.8-.9h.5a8.5 8.5 0 0 1 8 8v.5Z', glyphClass: 'text-warn' };
            case 'unmerged': return { glyphPath: 'M6 6v12m12-9a9 9 0 0 1-9 9M9 6a3 3 0 1 1-6 0 3 3 0 0 1 6 0Zm12 0a3 3 0 1 1-6 0 3 3 0 0 1 6 0ZM9 18a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z', glyphClass: 'text-st-done' };
            case 'retry': return { glyphPath: 'M3 11a9 9 0 1 1 2.7 6.4M3 4v7h7', glyphClass: 'text-err' };
            default: return { glyphPath: CLOCK, glyphClass: 'text-st-open' };
          }
        default: return { glyphPath: BOOKMARK };
      }
    },

    _paletteFilterRow(kind, key, title, opts = {}) {
      const { id = key, glyph = '', meta = '', ...extra } = opts;
      return { ...this._paletteCmdRow({ id: `${kind}:${encodeURIComponent(id)}`, kind, title, glyph, meta }),
        filterKey: key, metaClass: 'text-tx-log', ...extra };
    },

    _paletteActivityRows(query) {
      const now = this.now ?? Date.now();
      const custom = typedActivity(query, now);
      const values = ACTIVITY_PRESETS.map(preset => ({ value: preset.key, label: preset.label }));
      if (custom) values.unshift({ value: custom, label: boardTimeLabel(custom), custom: true });
      const selected = this.parseFilterQuery(this.boardFilterEffective()).active;
      let counts = paletteBoard?.facets?.active || {};
      if (!this.boardScoped) {
        counts = Object.fromEntries(values.map(({ value }) => [value, 0]));
        const filter = this.prepareFilterQuery(this.boardQuery());
        const ranges = values.map(({ value }) => [value, boardTimeBounds(value, now)]);
        for (const ticket of this.boardFilterTickets()) {
          if (!this.ticketMatchesQuery(ticket, filter, undefined, 'active')) continue;
          const at = boardLastActivity(ticket);
          for (const [value, { start, end }] of ranges) if (at >= start && at <= end) counts[value]++;
        }
      }
      return values.map(row => ({ ...row, count: counts[row.value], checked: selected.some(token => token.value === row.value) }));
    },

    _paletteOutsideBoard() {
      return this.currentView !== 'board' || this.selectedTicket || this.selectedEpic;
    },

    _paletteFilterRows(key, query = '') {
      if (key === 'view') return this.boardFilterSavedViews.map((view, index) => ({
        view, value: String(index), label: view.name, checked: this.boardFilterViewSelected(view),
      }));
      if (key === 'active') return this._paletteActivityRows(query);
      if (key === 'machine' && this.machineRows().length < 2) return [];
      const snapshot = this._paletteOutsideBoard() ? paletteBoard ?? null : this.scopedBoard;
      return this.boardFilterRows(key, true, snapshot)
        .filter(row => key === 'is' ? Object.hasOwn(DESCRIPTIONS, row.value) : row.exact)
        .map(row => this.boardScoped && !snapshot ? { ...row, count: undefined } : row);
    },

    _paletteFilterValueRow(key, row, { query = '', start, root = false } = {}) {
      if (key === 'view') return this._paletteFilterRow('viewapply', key, row.label, {
        id: row.value, view: row.view, sub: row.view.query, titleMatch: highlight(row.label, query),
        ...this._paletteFilterGlyph(key), meta: row.checked ? '✓' : '', metaClass: 'text-accent-bright',
      });
      const { value, count, checked } = row;
      let sub = '', badge = '', subMatch;
      const machine = key === 'machine' ? this.machineRows().find(m => m.name.toLowerCase() === value) : null;
      const offline = !!machine && !machine.available;
      if (key === 'project' || key === 'agent' || key === 'machine') {
        sub = offline ? 'offline · its tickets may be out of date' : countsSub(row);
        if (machine?.local) badge = 'this machine';
      } else if (key === 'epic') {
        const epic = this.epics.find(epic => epic.id.toLowerCase() === value);
        const id = epic?.id || value;
        if (epic) {
          const { done, total } = this.epicRollup(id);
          sub = `${id} · ${done}/${total} done · ${this.epicNote(id)}`;
        } else sub = count == null || id === row.label ? '' : `${id} · ${countsSub(row)}`;
        if (start === -1 || !row.label.toLowerCase().includes(query)) subMatch = highlight(sub, query, id.toLowerCase().indexOf(query));
      } else if (key === 'is') {
        sub = DESCRIPTIONS[value] + (count === 0 ? ' · none on the board' : '');
      } else if (row.custom || root) {
        const tickets = count == null ? '' : `${count} ${count === 1 ? 'ticket' : 'tickets'}`;
        sub = row.custom ? [value, 'from what you typed', tickets].filter(Boolean).join(' · ') : tickets;
      }
      const type = TYPES[key];
      const short = root && key === 'active' ? boardTimeLabel(value) : '';
      const title = short && short.toLowerCase().includes(query) ? short : row.label;
      return this._paletteFilterRow('filtervalue', key, title, {
        id: `${key}:${value}`, value, exact: row.exact, checked, sub, badge, subMatch,
        keyLabel: root ? type.label || type.name : '', titleMatch: highlight(title, query, title === row.label ? start : undefined),
        titleClass: offline || (count === 0 && ['project', 'agent', 'is'].includes(key)) ? 'text-tx-3' : '',
        ...this._paletteFilterGlyph(key, value, machine),
        meta: offline ? 'offline' : [checked ? '✓' : '', count].filter(v => v != null && v !== '').join(' '),
        metaClass: offline ? 'text-warn' : checked ? 'text-accent-bright' : 'text-tx-log',
      });
    },

    _paletteFilterClearRow(key = '') {
      const title = key === 'active' ? 'Any time' : key ? `Clear the ${TYPES[key].name} filter` : 'Clear board filters';
      const sub = key === 'active' ? 'removes the activity filter' : key ? '' : 'shows every ticket again';
      return this._paletteFilterRow('filterclear', key, title, { glyph: '✕', glyphClass: 'text-tx-log', sub });
    },

    _paletteFilterList(key, query) {
      const rows = this._paletteFilterRows(key, query);
      const typed = key === 'active' && rows[0]?.custom;
      const shown = rows.filter(row => !query || typed || row.label.toLowerCase().includes(query) ||
        ((key === 'epic' || key === 'active') && row.value.includes(query)));
      const hints = {
        project: 'counts are tickets on the board', agent: 'counts are tickets on the board',
        machine: 'open tickets always show', epic: 'titles and IDs', active: ACTIVITY_HINT, is: 'pick several to see any of them',
      };
      const narrowed = query && !typed;
      const hint = [narrowed && `${shown.length} of ${rows.length}`,
        (!narrowed || key === 'machine' || key === 'epic' || key === 'active') && hints[key]].filter(Boolean).join(' · ');
      const items = shown.map(row => this._paletteFilterValueRow(key, row, { query }));
      const groups = [{ label: TYPES[key].group, hint, items }];
      if (key !== 'view' && this.parseFilterQuery(this.boardFilterEffective())[key].length &&
          (!query || (key === 'active' ? 'any time clear' : 'clear').includes(query))) {
        groups.push({ label: 'Also', hint: '', items: [this._paletteFilterClearRow(key)] });
      }
      return groups;
    },

    _paletteFilterDrillGroup(query, rows) {
      const all = 'filter'.startsWith(query);
      const matches = key => (TYPES[key].label || TYPES[key].name).startsWith(query) || TYPES[key].name.startsWith(query) ||
        (key === 'view' && 'view'.startsWith(query));
      const items = Object.entries(rows).flatMap(([key, values]) => {
        if (!values.length || !(all || matches(key))) return [];
        const title = key === 'view' ? 'Apply a saved view…' : `Filter by ${TYPES[key].name}…`;
        const sub = key === 'view' ? `${values.length} saved ${values.length === 1 ? 'view' : 'views'}`
          : key === 'epic' ? `${values.length} ${values.length === 1 ? 'epic' : 'epics'} on the board`
            : key === 'active' ? values.map(row => row.value).join(', ') + ', or a range'
              : values.slice(0, 4).map(row => row.label).join(', ') + (values.length > 4 ? ` +${values.length - 4}` : '');
        return [this._paletteFilterRow('filterdrill', key, title, { glyph: '▸', meta: `${values.length} →`, sub, titleMatch: highlight(title, query) })];
      });
      return items.length ? { label: 'Filter by', hint: 'writes to the filter bar', items } : null;
    },

    _paletteFilterSuggestions(query) {
      if (query.length < 2) return {};
      const rows = Object.fromEntries(Object.keys(TYPES).map(key => [key, this._paletteFilterRows(key)]));
      const drill = this._paletteFilterDrillGroup(query, rows);
      const ranked = Object.entries(rows).flatMap(([key, values]) => key === 'view' ? [] : values.flatMap(row => {
        const match = valueMatch(key, row, query);
        return match ? [{ key, row, ...match }] : [];
      })).sort((a, b) => Number(b.prefix) - Number(a.prefix)).slice(0, MAX_SUGGESTIONS);
      const valuesGroup = ranked.length ? { label: 'Filter', hint: 'values from every filter type',
        items: ranked.map(({ key, row, start }) => this._paletteFilterValueRow(key, row, { query, start, root: true })) } : null;
      const clear = this.boardFilterBadge() && (drill || 'clear board filters'.startsWith(query))
        ? { label: 'Also', hint: 'now: ' + this.boardFilterViewName(), items: [this._paletteFilterClearRow()] } : null;
      return { drill, valuesGroup, lead: ranked[0]?.prefix, clear };
    },

    _paletteActiveFilters() {
      const active = this.boardFilterBadge();
      if (!active) return null;
      const pills = this.boardFilterPills();
      const parsed = this.parseFilterQuery(this.boardFilterEffective());
      const items = Object.keys(TYPES).filter(key => parsed[key]?.length).map(key => {
        const { value } = parsed[key][0];
        const matches = pills.filter(pill => pill.key === key);
        const title = key === 'active' ? this.boardFilterTimeLabel() : matches[0].name + (matches.length > 1 ? ` +${matches.length - 1}` : '');
        const machine = key === 'machine' ? this.machineRows().find(m => m.name.toLowerCase() === value) : null;
        return this._paletteFilterRow('filteractive', key, title, {
          ...this._paletteFilterGlyph(key, value, machine), keyLabel: TYPES[key].label || TYPES[key].name, meta: 'change →',
        });
      });
      if (!this.boardFilterSavedViews.some(view => this.boardFilterViewSelected(view))) {
        items.push(this._paletteFilterRow('filtersave', '', 'Save as a view…', {
          glyphPath: BOOKMARK, sub: `named “${this.boardFilterViewName()}”`,
        }));
      }
      items.push(this._paletteFilterClearRow());
      const count = this.boardScoped && this._paletteOutsideBoard() ? paletteBoard?.total : this.filteredTicketCount();
      const hint = `${active} active` + (count == null ? '' : ` · ${count} matched`);
      return { label: 'Board filters', hint, items };
    },

    _paletteOpenFilter(key, value) {
      this.paletteScope = null;
      this.paletteFilterKey = key;
      this._paletteReset(value == null ? null : `filtervalue:${encodeURIComponent(`${key}:${value}`)}`);
    },

    _paletteIsFilterAction(row) { return FILTER_ACTIONS.has(row.kind); },

    async _paletteRunFilter(row, withMeta) {
      const key = row.filterKey;
      switch (row.kind) {
        case 'filterdrill':
        case 'filteractive':
          this._paletteOpenFilter(key);
          return;
        case 'filtervalue':
          this.boardFilterBarOpen = true;
          if (withMeta) this.boardFilterEdit(key, row.value, row.exact);
          else this.boardFilterOnly(key, row.value);
          if (withMeta) {
            if (this.paletteFilterKey) this._paletteReset(this._paletteSelId);
            else {
              this._paletteRefreshBoardCounts();
              this.recomputePalette();
            }
            return;
          }
          break;
        case 'filterclear':
          if (key) this.boardFilterEdit(key, '');
          else this.boardFilterClear(false);
          break;
        case 'filtersave':
          this.boardFilterSaveView();
          this.recomputePalette();
          return;
        case 'viewapply':
          this.boardFilterBarOpen = true;
          this.boardFilterApplyView(row.view);
          break;
      }
      this.closePalette();
      if (this._paletteOutsideBoard()) {
        await this.navigateDestination({ view: 'board' });
      }
    },

    _paletteFilterLegend(row) {
      const enter = '↵', back = '⌫';
      const meta = (this.isMac ? '⌘' : 'Ctrl+') + enter;
      const move = { key: '↑↓', label: 'move' }, close = { key: 'esc', label: 'close' };
      if (this.paletteFilterKey) {
        const actions = this.paletteFilterKey === 'active' ? [{ key: enter, label: 'set' }]
          : this.paletteFilterKey === 'view' ? [{ key: enter, label: 'apply' }]
            : [{ key: enter, label: 'only this' }, { key: meta, label: 'add or remove' }];
        return [...actions, { key: back, label: 'back' }, close];
      }
      if (row?.kind === 'filtervalue') {
        return [{ key: enter, label: `only ${row.title}` }, { key: meta, label: `${row.filterKey === 'active' ? 'set' : row.checked ? 'remove' : 'add'} ${row.title}` },
          { key: '⇥', label: row.filterKey === 'active' ? 'all activity options' : row.filterKey === 'is' ? 'all statuses' : 'all ' + TYPES[row.filterKey].group.toLowerCase() }, close];
      }
      if (row?.kind === 'filterdrill') return [move, { key: '↵ ⇥ →', label: 'open the list' }, close];
      if (row?.kind === 'filteractive') return [{ key: enter, label: 'change' }, { key: back, label: 'remove filter' }, move, close];
      if (row?.kind === 'filterclear') return [{ key: enter, label: 'clear' }, move, close];
      if (row?.kind === 'filtersave') return [{ key: enter, label: 'save' }, move, close];
      return null;
    },

    _paletteCancelBoardRead() {
      clearTimeout(boardTimer);
      boardRead?.abort();
      boardRead = null;
      boardSignature = null;
      paletteBoard = null;
    },

    _paletteRefreshBoardCounts({ refresh = false } = {}) {
      if (!this.boardScoped) return;
      const query = this.paletteQuery.trim().toLowerCase();
      const list = this.paletteFilterKey;
      const root = !this.paletteScope && !list;
      const needsActivity = list === 'active' || (root && query.length >= 2 &&
        ACTIVITY_PRESETS.some(({ key, label }) => key.includes(query) || label.toLowerCase().includes(query)));
      const needsFacets = this._paletteOutsideBoard() && (list && list !== 'view' ||
        root && (query.length >= 2 || !query && this.boardFilterBadge()));
      if (!this.paletteOpen || !(needsActivity || needsFacets)) { this._paletteCancelBoardRead(); return; }
      const parsed = this.boardQuery();
      const now = this.now ?? Date.now();
      const custom = list === 'active' && typedActivity(query, now);
      const values = needsActivity ? ACTIVITY_PRESETS.map(preset => preset.key) : [];
      if (custom) values.push(custom);
      const signature = JSON.stringify([this.sourceFilter, parsed, values]);
      if (!refresh && signature === boardSignature) return;
      const lastResult = signature === boardSignature ? paletteBoard : null;
      this._paletteCancelBoardRead();
      boardSignature = signature;
      paletteBoard = lastResult;
      const controller = boardRead = new AbortController();
      const current = () => this.paletteOpen && boardRead === controller;
      const request = { view: 'desktop', source: this.sourceFilter, ...this.boardQueryFilters(parsed), windows: [] };
      if (values.length) request.activity_facets = Object.fromEntries(values.map(value => {
        const { start, end } = boardTimeBounds(value, now);
        return [value, { from_ms: start, ...(Number.isFinite(end) && { to_ms: end }) }];
      }));
      boardTimer = setTimeout(async () => {
        try {
          const data = await this.readBoardQuery(request, controller, current);
          if (!current()) return;
          paletteBoard = data;
          this.recomputePalette();
        } catch { /* The choices remain usable without counts. */ }
      }, 120);
    },
  };
}
