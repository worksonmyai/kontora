import { resourceOwner, mountSortableResource, ownCardMenuPlacement } from './board.js';

// Epic roll-ups for the rail, board cards and epic page.
//
// Every key here is prefixed `epic` or `_epic`. merge() in index.js throws on a
// repeat, and activity.js already owns the unprefixed row helpers.

// Cap the meter so it fits next to the note in the 220px rail. The count shows
// the full total, as with CHAIN_METER_CAP in relations.js.
var EPIC_METER_CAP = 14;

// Status hues for the epic page.
var EPIC_STATUS_HUE = {
  open: '--st-open',
  todo: '--st-progress',
  in_progress: '--st-progress',
  paused: '--st-paused',
  human_review: '--st-review',
  done: '--st-done',
  // ticket.DeriveEpicStatus treats the legacy "closed" status as finished.
  closed: '--st-done',
  cancelled: '--st-cancel',
};

const EPIC_METER_FILL = new Map([
  ['open', 'rgba(var(--surface-600), .5)'],
  ['todo', 'hsl(var(--st-progress))'],
  ['in_progress', 'hsl(var(--st-progress))'],
  ['paused', 'hsl(var(--st-paused))'],
  ['human_review', 'hsl(var(--st-review))'],
  ['done', 'hsl(var(--st-done))'],
  ['closed', 'hsl(var(--st-done))'],
  ['cancelled', 'hsl(var(--st-cancel) / .55)'],
]);

function epicMeterSegment(id, status) {
  return { id, fill: EPIC_METER_FILL.get(status) ?? 'rgb(var(--surface-700))' };
}

// The statuses the roll-up counts as finished work, the same set
// ticket.DeriveEpicStatus treats as done.
var EPIC_DONE_STATUSES = { done: true, closed: true };

// Group order on the epic page: what is moving, then what is waiting, then
// what is finished.
// dropStatus is what a drop into the group asks for, the same value the board's
// own columns carry: moveTask posts it to /move without a separate run/retry
// request or resetting the stage's attempt counter.
var EPIC_GROUPS = [
  { key: 'in_progress', label: 'In flight', statuses: ['in_progress', 'todo', 'paused'], dropStatus: 'todo' },
  { key: 'human_review', label: 'In review', statuses: ['human_review'], dropStatus: 'human_review' },
  { key: 'open', label: 'Open', statuses: ['open'], dropStatus: 'open' },
  { key: 'done', label: 'Finished', statuses: ['done', 'closed', 'cancelled'], dropStatus: 'done' },
];

export function kontoraEpics() {
  const sortableLists = new Map();
  let railDeferred = false;
  return {
    // The rail has its own rollups. Only the open epic loads children.
    epics: [],
    epicRailError: false,
    _epicScope: null,
    _epicMembershipSeq: 0,
    _epicCandidateResults: null,
    _epicCandidateError: false,
    // The open epic page, or null. Like selectedTicket this is an overlay
    // driver, not a currentView.
    selectedEpic: null,
    epicTab: 'children',
    epicGroupCollapsed: {},
    epicAddDraft: '',
    epicAddBusy: false,
    epicDragging: false,
    epicCandidateQuery: '',
    epicCandidateOpen: false,
    epicRemoveTarget: null,
    epicManagementErrors: Object.create(null),
    epicMutationPending: Object.create(null),
    _epicMutationTails: Object.create(null),
    _epicNeedsRefresh: Object.create(null),
    epicProgressMarkup: `
      <div class="epic-progress-readout">
        <strong x-text="epicRollup(selectedEpic?.id).done + ' of ' + epicRollup(selectedEpic?.id).total + ' done'"></strong>
        <span class="text-tx-3" x-text="epicBreakdown(selectedEpic?.id)"></span>
      </div>
      <div class="epic-progress-bar" aria-hidden="true">
        <template x-for="segment in epicProgressSegments(selectedEpic?.id)" :key="segment.status">
          <span :style="{ flexGrow: segment.count, background: segment.fill }"></span>
        </template>
      </div>`,
    epicHolderMarkup: `
      <template x-if="epicRollup(selectedEpic?.id).holder">
        <div class="epic-holder" x-data="{ get holder() { return epicRollup(selectedEpic?.id).holder } }" :data-status="holder?.status">
          <div class="min-w-0">
            <p class="epic-holder-label" x-text="holder?.status === 'paused' ? 'Paused sub-ticket' : 'Waiting for you'"></p>
            <p class="text-tx-2 break-words"><strong class="text-tx-hi" x-text="holder?.title || holder?.id"></strong>
              <span x-text="holder?.status === 'paused' ? 'is paused.' : 'is in human review.'"></span>
              The epic cannot finish until this sub-ticket is resolved.
            </p>
          </div>
          <div class="epic-holder-actions">
            <button type="button" class="btn-outline" @click="if (holder) openTicketRef(holder)">Open ticket</button>
            <button type="button" class="btn-outline" @click="epicApproveHolder()"
                    x-show="holder?.status === 'human_review'"
                    :disabled="lifecycleBusy(holder) || !ticketCanControl(holder)">Mark done</button>
          </div>
        </div>
      </template>`,
    epicChildStageMarkup: `
      <span class="epic-stage-segments" aria-hidden="true" x-show="r.stage_count > 1">
        <template x-for="(segment, i) in epicChildStageSegments(r)" :key="i">
          <span :data-stage-state="segment"></span>
        </template>
      </span>
      <span class="epic-child-meta" :title="childStageLine(r)" x-text="childStageLine(r)"></span>`,
    epicNotesMarkup: `
      <p x-show="!(selectedEpic?.notes || []).length" class="text-sm text-tx-3">No notes yet.</p>
      <template x-for="n in (selectedEpic?.notes || [])" :key="n.id">
        <article class="mb-3 pb-3 border-b border-surface-700/40">
          <div class="flex flex-wrap items-baseline gap-x-2 mb-1 text-[13px] text-tx-3">
            <span class="font-medium text-tx-2" x-text="n.author"></span>
            <time :datetime="n.at" :title="formatAbsDate(n.at)" x-text="noteAgo(n.at)"></time>
          </div>
          <div class="ticket-prose ticket-read text-[13px]" x-effect="setProse($el, n.text)"></div>
        </article>
      </template>`,
    epicBriefTailMarkup: `
      <p class="mb-2 text-[12px] text-tx-3">Sections after the brief are read-only here.</p>
      <div class="ticket-prose ticket-read" x-effect="setProse($el, descriptionTail(selectedEpic))"></div>`,
    epicPickerMarkup: `
      <div class="epic-management">
        <div class="epic-add-tools">
          <form class="epic-add-form" @submit.prevent="epicAddChild()">
            <span aria-hidden="true">+</span>
            <input type="text" data-epic-add-input x-model="epicAddDraft"
                   @keydown.escape.stop="epicAddDraft = ''; $el.blur()"
                   :disabled="epicAddBusy || !ticketCanControl(selectedEpic)" aria-label="New sub-ticket title"
                   :placeholder="isMobile ? 'New sub-ticket title' : 'Add a sub-ticket: type a title, then press Enter'">
            <button type="submit" x-show="isMobile && epicAddDraft.trim()" :disabled="epicAddBusy || !ticketCanControl(selectedEpic)" class="btn-outline">Add</button>
          </form>
          <button type="button" class="btn-outline" @click="epicToggleCandidates()" :aria-expanded="epicCandidateOpen" :disabled="!ticketCanControl(selectedEpic)">Add existing ticket</button>
        </div>
        <template x-if="epicCandidateOpen">
        <div class="epic-candidate-picker">
          <label>Search tickets
            <input type="search" x-model="epicCandidateQuery" @input="epicSearchCandidates($event.target.value)" @keydown.escape.stop="epicToggleCandidates(false)" placeholder="Title, ID, stage or agent">
          </label>
          <p x-show="boardScoped && _epicCandidateResults === null && !_epicCandidateError">Searching…</p>
          <p x-show="!_epicCandidateError && (_epicCandidateResults !== null || !boardScoped) && !epicCandidates(selectedEpic, epicCandidateQuery).length">No matching tickets.</p>
          <div x-show="_epicCandidateError">
            <p role="alert">Could not search tickets.</p>
            <button type="button" @click="epicSearchCandidates(epicCandidateQuery)">Retry</button>
          </div>
          <ul>
            <template x-for="candidate in epicCandidates(selectedEpic, epicCandidateQuery)" :key="candidate.id">
              <li><button type="button" @click="epicPullIn(candidate.id)" :disabled="epicMutationBusy(selectedEpic)">
                <span x-text="candidate.id + ': ' + (candidate.title || candidate.id)"></span>
                <span class="text-tx-3" x-text="statusLabel(candidate.status) + (candidate.parent?.id ? ' (currently in ' + candidate.parent.id + ')' : '')"></span>
              </button></li>
            </template>
          </ul>
        </div>
        </template>
        <p role="alert" x-show="epicManagementErrors[selectedEpic?.id]" x-text="epicManagementErrors[selectedEpic?.id]"></p>
        <p class="epic-order-note" x-show="epicRetainedOrderRefs().length">
          The stored order also lists <span class="font-mono text-tx-2" x-text="epicRetainedOrderRefs().join(', ')"></span>,
          <span x-text="epicRetainedOrderRefs().length === 1 ? 'which is not a sub-ticket of this epic.' : 'which are not sub-tickets of this epic.'"></span>
        </p>
      </div>`,
    epicChildMenuMarkup: `
      <div class="epic-child-actions" x-data="epicMenuOwner()" @click.outside="closeMenu()" @keydown.escape="dismissMenu($event)">
        <button type="button" class="epic-more-button" x-ref="menuTrigger" @click="toggleMenu()" :aria-expanded="menuOpen"
                :aria-label="'More actions for ' + r.id">⋯</button>
        <div x-show="menuOpen" x-ref="menuPanel" class="card-menu epic-action-menu" x-html="epicChildActionsMarkup"></div>
      </div>`,
    epicChildActionsMarkup: `
      <div class="epic-child-controls" @click.stop x-show="ticketCanControl(r) && ticketCanControl(selectedEpic)">
        <label>Set status
          <select aria-label="Set child status" :disabled="lifecycleBusy(r)" @change="epicChildCommand(r, $event.target.value); $event.target.value = ''">
            <option value="">Set status…</option>
            <template x-for="command in boardScoped ? epicChildLifecycleDestinations(r) : lifecycleDestinations(r)" :key="command.id">
              <option :value="command.id" x-text="command.statusLabel"></option>
            </template>
          </select>
        </label>
        <template x-for="command in boardScoped ? epicChildLifecycleActions(r) : lifecycleActions(r)" :key="command.id">
          <button type="button" @click="epicChildCommand(r, command)" :disabled="lifecycleBusy(r)" x-text="command.label"></button>
        </template>
        <button type="button" @click="epicMoveChild(r.id, -1)" :disabled="epicMutationBusy(selectedEpic) || r.ord === 1" :aria-label="'Move ' + r.id + ' up'">Move up</button>
        <button type="button" @click="epicMoveChild(r.id, 1)" :disabled="epicMutationBusy(selectedEpic) || r.ord === g.count" :aria-label="'Move ' + r.id + ' down'">Move down</button>
        <button type="button" @click="epicConfirmRemove(r.id)" :disabled="epicMutationBusy(selectedEpic)">Remove from epic</button>
        <div x-show="epicRemoveTarget?.id === r.id && epicRemoveTarget?.owner === selectedEpic?.id" role="group" aria-label="Confirm removal from epic">
          <p>Remove from this epic? The ticket itself is kept.</p>
          <button type="button" @click="epicRemoveConfirmed()" :disabled="epicMutationBusy(selectedEpic)">Remove membership</button>
          <button type="button" @click="epicRemoveTarget = null">Keep in epic</button>
        </div>
      </div>`,

    // The brief editor borrows editForm.body so _blockAnchor, _anchorEditor
    // and autoGrowBody work here unchanged rather than being written twice.
    // The two overlays never stand at once, and startEditing rebuilds editForm
    // from scratch whenever a ticket page opens, so neither can read the
    // other's draft.
    epicEditingBrief: false,
    epicBriefSaving: false,
    epicBriefSaved: false,
    _epicBriefLead: '',
    _epicBriefDebounce: null,
    _epicBriefSave: null,
    // The last detail fetch, which is where the body and the notes come from.
    // A board recompute rebuilds selectedEpic out of the list, which carries
    // neither, so the two are merged rather than one replacing the other.
    _epicDetail: null,
    _epicDetailSeq: 0,
    _epicUpdateSeq: 0,
    // Roll-up per epic id, rebuilt in the same pass. It is an imperative cache
    // for the reason _board is one: a template read has to be O(1).
    _epicRollup: {},

    // ---- derivation -------------------------------------------------------

    // Fill _epicRollup from the epics collected in this pass. Called from
    // recomputeBoard so the rail, the cards and the page all move on one
    // repaint.
    _epicRecompute(epics) {
      if (this.boardScoped) return;
      var byParent = Object.create(null);
      for (var i = 0; i < this.tickets.length; i++) {
        var t = this.tickets[i];
        var parent = t.parent && t.parent.id;
        if (!parent || t.kind === 'epic') continue;
        (byParent[parent] || (byParent[parent] = [])).push(t);
      }
      var rollup = {};
      for (var j = 0; j < epics.length; j++) {
        var epic = epics[j];
        rollup[epic.id] = this._epicRollupFor(epic, byParent[epic.id] || []);
      }
      this.epics = epics;
      this._epicRollup = rollup;
    },

    // One epic's roll-up. Archived children never reach this.tickets, so the
    // "ignore archived" half of the daemon's rule needs nothing here.
    _epicRollupFor(epic, children) {
      // childRowFromEvent derives what the sub-ticket table's stage and elapsed
      // columns read — stage position and the wall bounds of the whole run —
      // from a board ticket, which carries neither.
      var self = this;
      var ordered = this._epicOrderChildren(epic, children).map(function (c) {
        return Object.assign({}, c, self.childRowFromEvent(c));
      });
      var counts = Object.create(null);
      var done = 0;
      for (var i = 0; i < ordered.length; i++) {
        var s = ordered[i].status;
        counts[s] = (counts[s] || 0) + 1;
        if (EPIC_DONE_STATUSES[s]) done++;
      }
      var total = ordered.length;
      return {
        id: epic.id,
        title: epic.title || epic.id,
        supervisorStatus: this.epicIsAgent(epic) ? epic.status : '',
        supervisorWaiting: this.epicIsAgent(epic) && epic.waiting_for_input,
        done: done,
        total: total,
        pct: total ? Math.round((done / total) * 100) : 0,
        counts: counts,
        activeCount: ordered.filter(c => this.executionActive(c)).length,
        children: ordered,
        segs: ordered.slice(0, EPIC_METER_CAP).map(c => epicMeterSegment(c.id, c.status)),
        next: this._epicNext(ordered),
        holder: this._epicHolderIn(ordered),
      };
    },

    // The epic's children in the order the epic asks for: its child_order list
    // first, then whatever it does not name, by created. The same rule
    // ticket.EpicChildren applies on the server, so a drag and a reload agree.
    _epicOrderChildren(epic, children) {
      var rank = Object.create(null);
      var order = (epic && epic.child_order) || [];
      for (var i = 0; i < order.length; i++) {
        if (rank[order[i]] === undefined) rank[order[i]] = i;
      }
      return children.slice().sort(function (a, b) {
        var ra = rank[a.id], rb = rank[b.id];
        if (ra !== undefined && rb !== undefined && ra !== rb) return ra - rb;
        if ((ra !== undefined) !== (rb !== undefined)) return ra !== undefined ? -1 : 1;
        var ca = a.created_at || '', cb = b.created_at || '';
        if (ca !== cb) return ca < cb ? -1 : 1;
        return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
      });
    },

    // What is moving now: the running child, or the queued one behind it.
    _epicNext(children) {
      return children.find(c => this.executionActive(c))
        || children.find(function (c) { return c.status === 'todo'; })
        || null;
    },

    // The child that stops the epic closing: one waiting on a person first,
    // then one a person paused. A running child holds nothing — it is working.
    _epicHolderIn(children) {
      return children.find(function (c) { return c.status === 'human_review'; })
        || children.find(function (c) { return c.status === 'paused'; })
        || null;
    },

    // ---- scoped reads -----------------------------------------------------

    epicRefreshLookup({ rail = true } = {}) {
      if (!this.boardScoped || this.currentView !== 'board') return;
      if (rail) this._epicRefreshRail();
      if (this.selectedEpic) void this._epicLoadScope(this.selectedEpic.id);
      if (this.epicCandidateOpen) this.epicSearchCandidates(this.epicCandidateQuery);
    },

    _epicResumeRail() {
      if (railDeferred) this._epicRefreshRail();
    },

    _epicRefreshRail() {
      if (!this.boardScoped || this.currentView !== 'board' || this._appDestroyed || this.needsAuth) return;
      this.epicRailError = false;
      if (globalThis.document?.hidden) {
        this.ticketLookupCancel('epic-rail');
        if (!railDeferred) {
          railDeferred = true;
          this.epics = [];
          this._epicRollup = {};
        }
        return;
      }
      if (railDeferred && !this.boardAwaitingRefresh) this.renderBoard();
      railDeferred = false;
      void this.ticketLookupRun('epic-rail', { mode: 'epics' }, {
        current: () => this.currentView === 'board',
        fail: () => { this.epicRailError = true; },
        apply: data => {
          if (!Array.isArray(data.epics)) {
            this.epicRailError = true;
            return;
          }
          const before = this._epicRollup;
          this.epics = data.epics.map(row => row.ticket);
          this._epicRollup = Object.fromEntries(data.epics.map(row => [row.ticket.id, this._epicLookupRollup(row)]));
          if (this.paletteOpen && !this.paletteScope) this.recomputePalette();
          // Cards draw only the breadcrumb from the lookup.
          if (!this._sameEpicBreadcrumbs(before, this._epicRollup)) this.renderBoard();
        },
      });
    },

    // What a card's epic breadcrumb draws.
    epicBreadcrumbKey(epic) {
      return epic ? [epic.id, epic.title, epic.done, epic.total].join(':') : '';
    },

    _sameEpicBreadcrumbs(before, after) {
      const ids = Object.keys(after);
      return Object.keys(before).length === ids.length &&
        ids.every(id => Object.hasOwn(before, id) && this.epicBreadcrumbKey(before[id]) === this.epicBreadcrumbKey(after[id]));
    },

    _epicLookupRollup(row) {
      const epic = row.ticket;
      const counts = row.counts || {};
      const children = row.children || [];
      const total = Object.values(counts).reduce((sum, n) => sum + n, 0);
      const done = (counts.done || 0) + (counts.closed || 0);
      const resolve = ref => (ref && (children.find(child => child.id === ref.id) || ref)) || null;
      return { id: epic.id, title: epic.title || epic.id, counts, children, total, done,
        supervisorStatus: this.epicIsAgent(epic) ? epic.status : '',
        supervisorWaiting: this.epicIsAgent(epic) && epic.waiting_for_input,
        pct: total ? Math.round((done / total) * 100) : 0, activeCount: row.active_count,
        segs: (row.meter || []).map((status, index) => epicMeterSegment(index, status)),
        next: resolve(row.next), holder: resolve(row.holder) };
    },

    _epicAdoptScope(row, id) {
      if (row?.ticket?.id !== id || !Array.isArray(row.children) || this.selectedEpic?.id !== id) return false;
      this._epicScope = this._epicLookupRollup(row);
      // Copy the scoped read's child order and permission flags while preserving the loaded detail.
      const fresh = row.ticket;
      if (!this.epicBriefWritable(fresh)) this._epicRetainBrief();
      this.selectedEpic = { ...this.selectedEpic, child_order: fresh.child_order,
        can_edit: fresh.can_edit, can_control: fresh.can_control };
      return true;
    },

    _epicLoadScope(id) {
      const membership = this._epicMembershipSeq;
      return this.ticketLookupRun('epic-page', { mode: 'epic', epic_id: id }, {
        current: () => this.selectedEpic?.id === id && this.currentView === 'board' && membership === this._epicMembershipSeq,
        apply: data => { this._epicAdoptScope(data.epic, id); },
        fail: e => { if (e.status === 404) void this.closeEpic(); },
      });
    },

    // ---- reads ------------------------------------------------------------

    // O(1) roll-up read. Every template goes through here, so an epic that is
    // not loaded yet reads as an empty one rather than throwing.
    epicRollup(id) {
      const scope = this._epicScope;
      if (scope && scope.id === id) return scope;
      return (Object.hasOwn(this._epicRollup, id) && this._epicRollup[id]) ||
        { id: id, done: 0, total: 0, pct: 0, counts: {}, children: [], segs: [], next: null, holder: null };
    },

    // What a board card needs of the epic above it, or null when the ticket is
    // in none. It reads the roll-up cache rather than scanning tickets, because
    // _cardHTML calls it once per card. _cardSig reads the same cache, so a
    // sibling finishing repaints this card too.
    epicCardInfo(ticket) {
      var id = (ticket && ticket.parent && ticket.parent.id) || '';
      return Object.hasOwn(this._epicRollup, id) ? this._epicRollup[id] : null;
    },

    // The rail's note line, one sentence about why the epic is not finished.
    epicNote(id) {
      var r = this.epicRollup(id);
      if (r.supervisorWaiting) return 'supervisor needs input';
      if (r.supervisorStatus) return 'supervisor ' + this.statusLabel(r.supervisorStatus);
      if (r.holder) return r.holder.id + ' holds it';
      if (r.next) return r.next.id + ' is running';
      if (r.total && r.done + (r.counts.cancelled || 0) === r.total) return 'ready to close';
      if (!r.total) return 'no sub-tickets';
      return 'nothing running';
    },

    epicNoteClass(id) {
      var r = this.epicRollup(id);
      if (r.supervisorWaiting) return 'text-st-review';
      if (r.supervisorStatus) {
        return { in_progress: 'text-st-progress', todo: 'text-st-progress', paused: 'text-st-paused',
          human_review: 'text-st-review', done: 'text-st-done', cancelled: 'text-st-cancel' }[r.supervisorStatus] || 'text-surface-600';
      }
      if (r.holder) return 'text-st-review';
      if (r.next) return 'text-st-progress';
      if (r.total && r.done + (r.counts.cancelled || 0) === r.total) return 'text-st-done';
      return 'text-surface-600';
    },

    epicProgressSegments(id) {
      const { counts, done } = this.epicRollup(id);
      const labels = new Map([
        ['in_progress', 'in progress'], ['todo', 'queued'], ['paused', 'paused'], ['human_review', 'in review'],
        ['open', 'open'], ['done', 'done'], ['cancelled', 'cancelled'],
      ]);
      const statuses = [...new Set([...labels.keys(), ...Object.keys(counts)])].filter(status => status !== 'closed');
      return statuses.flatMap(status => {
        const count = status === 'done' ? done : counts[status];
        if (!count) return [];
        const fill = status === 'open' ? 'hsl(var(--st-open) / .4)' : epicMeterSegment('', status).fill;
        return [{ status, count, fill, label: labels.get(status) ?? this.statusLabel(status) }];
      });
    },

    epicBreakdown(id) {
      return this.epicProgressSegments(id).filter(segment => segment.status !== 'done')
        .map(({ count, label }) => count + ' ' + label).join(' · ');
    },

    epicChildStageSegments(row) {
      if (!(row.stage_count > 1)) return [];
      const current = row.stage_index - 1;
      return Array.from({ length: row.stage_count }, (_, i) =>
        EPIC_DONE_STATUSES[row.status] || i < current ? 'complete'
          : i === current && (this.executionActive(row) || row.status === 'human_review' || row.status === 'paused') ? 'current' : 'next');
    },

    epicStatusHue(status) {
      return EPIC_STATUS_HUE[status] || null;
    },

    // Keep an empty Open group so a drag can move sub-tickets back to Open.
    epicGroups() {
      var children = this.epicRollup(this.selectedEpic ? this.selectedEpic.id : '').children;
      var self = this;
      var known = new Set(EPIC_GROUPS.flatMap(g => g.statuses));
      var extra = [...new Set(children.map(c => c.status).filter(s => !known.has(s)))].sort();
      var groups = EPIC_GROUPS.concat(extra.map(s => ({ key: s, label: this.statusLabel(s), statuses: [s] })));
      let position = 0;
      const retained = new Set(this.selectedEpic?.child_order);
      return groups.map(function (g) {
        var rows = children.filter(function (c) { return g.statuses.indexOf(c.status) >= 0; });
        return {
          key: g.key,
          label: g.label,
          hue: EPIC_STATUS_HUE[g.key] || '--st-open',
          count: rows.length,
          addRow: g.key === 'open',
          rows: rows.map(function (c, i) {
            return { ...c, ord: i + 1, position: ++position, unlisted: retained.size > 0 && !retained.has(c.id),
              showStatus: g.statuses.length > 1, titleColor: self._epicRowTitleClass(c) };
          }),
        };
      }).filter(function (g) { return g.count > 0 || g.addRow; });
    },

    _epicRowTitleClass(c) {
      if (c.status === 'cancelled') return 'text-tx-3 line-through';
      if (c.status === 'done') return 'text-tx-3';
      return 'text-tx';
    },

    // ---- the page ---------------------------------------------------------

    epicPageOpen() {
      return !!this.selectedEpic;
    },

    epicIsAgent(ticket) {
      return ticket?.kind === 'epic' && ticket.epic_execution === 'agent';
    },

    epicCanStart(ticket) {
      return this.ticketCanControl(ticket) && ticket.kind === 'epic' && ticket.status !== 'archived' && (!ticket.epic_execution ||
        (this.epicIsAgent(ticket) && ticket.status === 'open'));
    },

    epicBriefWritable(ticket = this.selectedEpic) {
      return this.ticketCanEdit(ticket) && (!this.epicIsAgent(ticket) ||
        ['open', 'todo', 'paused'].includes(ticket.status));
    },

    epicCanEditBrief() {
      return this.epicBriefWritable() && !this.lifecycleBusy(this.selectedEpic) && this._epicDetail?.id === this.selectedEpic.id;
    },

    _epicRetainBrief() {
      if (this._epicBriefDebounce) clearTimeout(this._epicBriefDebounce);
      this._epicBriefDebounce = null;
      var state = this._editorSaves[this.selectedEpic?.id];
      if (state && this._epicDetail?.id === this.selectedEpic?.id) {
        state.draft = { ...state.draft, description: this._epicBriefLead + this.editForm.body };
      }
      this.epicEditingBrief = false;
    },

    epicFocusAdd() {
      if (!this.ticketCanControl(this.selectedEpic)) return;
      const focus = () => {
        const pane = this.isMobile ? '.mobile-epic' : '.epic-view';
        document.querySelector(pane + ' [data-epic-add-input]')?.focus();
      };
      if (this.epicTab === 'children') focus();
      else {
        this.epicSwitchTab('children');
        this.$nextTick(focus);
      }
    },

    async epicCopyOverviewLink() {
      const epic = this.selectedEpic;
      if (!epic) return;
      const url = new URL('#/e/' + encodeURIComponent(epic.id), this.standaloneURL());
      try { await navigator.clipboard.writeText(url.href); }
      catch { this.error = 'Could not copy the epic link.'; }
    },

    epicMenuOwner() {
      let placement;
      return {
        menuOpen: false,
        toggleMenu() {
          if (this.menuOpen) return this.closeMenu(true);
          this.menuOpen = true;
          this.$nextTick(() => {
            if (!this.menuOpen || !this.$el.isConnected) return;
            const { menuTrigger, menuPanel } = this.$refs;
            placement = ownCardMenuPlacement(this.$el, menuTrigger, menuPanel, menuPanel.querySelector('.epic-child-controls'));
          });
        },
        dismissMenu(event) {
          if (!this.menuOpen) return;
          event.stopPropagation();
          this.closeMenu(true);
        },
        closeMenu(restore = false) {
          if (!this.menuOpen) return;
          this.menuOpen = false;
          placement?.dispose();
          placement = null;
          if (restore) this.$refs.menuTrigger.focus();
        },
        destroy() { placement?.dispose(); },
      };
    },

    epicSupervisorActions() {
      var epic = this.selectedEpic;
      if (!epic) return [];
      var self = this, actions = [];
      if (this.epicCanStart(epic)) actions.push({ label: 'Start epic', primary: true, run: () => self.epicStart() });
      if (!this.epicIsAgent(epic)) return actions;
      actions.push({ label: 'Watch agent', run: () => self.epicWatchAgent() });
      actions.push({ label: 'Run details', run: () => self.epicRunDetails() });
      if (this.executionActive(epic)) {
        actions.push({ label: 'Pause supervisor', title: 'Stops only the supervisor. Child agents keep running.', run: () => self.epicAction('pause') });
      }
      if (['paused', 'done', 'cancelled'].includes(epic.status)) {
        actions.push({ label: epic.status === 'paused' ? 'Retry supervisor' : 'Restart supervisor', primary: true, run: () => self.epicAction('retry') });
      }
      if (epic.status === 'human_review') {
        actions.push({ label: 'Review supervisor', run: () => self.startPlannotatorReview(epic) });
        actions.push({ label: 'Approve', primary: true, run: () => self.epicAction('move', 'done') });
        actions.push({ label: 'Send back', run: () => self.epicAction('retry') });
      }
      return actions;
    },

    epicStart() {
      return this.dispatchLifecycle(this.ticketKey(this.selectedEpic), 'start');
    },

    epicWatchAgent() {
      if (!this.epicIsAgent(this.selectedEpic)) return;
      this.epicSwitchTab(this.executionActive(this.selectedEpic) ? 'session' : 'activity');
    },

    epicSwitchTab(tab, load = true) {
      if (['session', 'activity', 'supervisor'].includes(tab) && !this.epicIsAgent(this.selectedEpic)) return;
      if (tab === 'supervisor') this.supervisorOpen();
      var leftSession = tab !== this.epicTab && this.epicTab === 'session';
      if (tab !== this.epicTab) this._invalidateRawLog();
      this.epicTab = tab;
      if (tab !== 'activity') {
        this._activityLoadSeq++;
        this.activityLoading = false;
        this._stopActivityPoll();
      }
      if (this.isMobile && tab !== 'session') this.closeTerminal();
      else if (leftSession) this.scheduleTerminalSuspend?.();
      if (tab === 'session') this.cancelTerminalSuspend?.();
      if (tab === 'session' && this.terminalWanted()) {
        this.$nextTick(() => {
          if (!this.terminalWanted()) return;
          if (this.terminalOpen) this.refitTerminal();
          else this.openTerminal();
        });
      }
      if (tab === 'activity' && load) {
        var target = this.activityStage !== null
          ? { stage: this.activityStage, run: this.activityRun } : this.activityTarget();
        if (target) this.fetchActivity(target.stage, target.run);
      }
    },

    async epicRunDetails() {
      var epic = this.selectedEpic;
      if (!this.epicIsAgent(epic)) return;
      var navigation = ++this._navigationSeq;
      if (await this.epicFlushBrief() === false) return;
      if (navigation !== this._navigationSeq || this.selectedEpic?.id !== epic.id) return;
      if (this.isMobile) await this.openMobileTicket(epic);
      else await this.selectTicket(epic);
    },

    async epicAction(endpoint, status) {
      var epic = this.selectedEpic;
      if (!this.epicIsAgent(epic)) return { outcome: 'refused' };
      return this.moveTicketVia(this.ticketKey(epic), endpoint, status ? { status: status } : null);
    },

    // The board list carries no body, and the brief is the body. The row is
    // shown first and the fetch fills the brief in, which is what selectTicket
    // does for a ticket page.
    async openEpic(id, navigation = ++this._navigationSeq) {
      var identity = this.ticketIdentity(id);
      if (this.isSecondary(identity)) {
        var secondary = this.boardScoped ? identity : this.secondaryTickets.find(t => this.sameTicket(t, identity));
        if (secondary) await this._paletteOpenTicket(secondary);
        return;
      }
      if (this.currentView !== 'board') await this.gotoView('board', navigation, { view: 'board', epicId: id });
      if (navigation !== this._navigationSeq || this.currentView !== 'board') return;
      var epic = this._epicOwner(id);
      var scope = null;
      if (this.boardScoped) {
        const current = () => navigation === this._navigationSeq && this.currentView === 'board';
        try {
          const data = await this.ticketLookupRequest({ mode: 'epic', epic_id: id }, { current });
          if (!current() || data?.epic?.ticket?.id !== id) return;
          scope = data.epic;
          epic = scope.ticket;
        } catch (e) {
          if (current() && !this.needsAuth) this.error = e.status === 404 ? 'Epic not found' : 'Failed to load epic';
          return;
        }
      }
      if (!epic) return;
      // The ticket page and the epic page are two overlays over one board, so
      // opening either closes the other.
      if (this.selectedTicket) this.closeDetail(false);
      if (this.selectedEpic) {
        if (await this.closeEpic(false) === false) return false;
        if (navigation !== this._navigationSeq) return false;
      }
      this.closeTerminal();
      this.terminalRW = false;
      this._resetActivity();
      this.logViewContent = null;
      this.logViewStage = null;
      this._epicDetail = null;
      this.epicBriefSaved = false;
      this.editForm.body = '';
      this.selectedEpic = epic;
      this._epicScope = null;
      if (scope) this._epicAdoptScope(scope, id);
      this.epicTab = 'children';
      if (epic.supervisor?.waiting === 'reply' && !epic.supervisor.disarmed) this.epicSwitchTab('supervisor', false);
      this.epicAddDraft = '';
      this.epicCandidateQuery = '';
      this.epicCandidateOpen = false;
      this.epicRemoveTarget = null;
      this.epicEditingBrief = false;
      ++this._editorGeneration;
      this.ticketDetailRefreshError = null;
      if (this.isMobile) this.mobileAcceptDetail(epic, 'epic');
      else this.writeHash();
      await this._waitEditorSaves(id);
      if (navigation !== this._navigationSeq || this.selectedEpic?.id !== id) return;
      await this.epicFetchDetail(id);
    },

    // Fetch the epic's own detail: the body the brief renders and the notes
    // the daemon parsed out of it. Kept in _epicDetail rather than written
    // onto selectedEpic, because every board recompute replaces that object
    // with the list entry, which has neither.
    async epicFetchDetail(id, { refreshing = false } = {}) {
      var seq = ++this._epicDetailSeq;
      var mine = () => !this._appDestroyed && seq === this._epicDetailSeq && this.selectedEpic?.id === id;
      try {
        await this.ticketRead(async signal => {
          while (mine() && !signal.aborted) {
            const update = this._epicUpdateSeq;
            const ackVersion = this._editorAckVersion(id);
            const superseded = () => update !== this._epicUpdateSeq || ackVersion !== this._editorAckVersion(id);
            const full = await this.readTicketJSON(this.ticketURL({ id }), signal, 'Failed to load epic details',
              () => mine() && !superseded());
            if (!mine()) return;
            if (superseded()) continue;
            if (full.id !== id) throw new Error('Invalid epic detail');
            if (this._isPreMoveSnapshot(full)) return;
            var previous = this.selectedEpic;
            var keepDraft = this._epicDetail?.id === id && (this.epicEditingBrief || this._epicBriefSave ||
              this._epicBriefLead + this.editForm.body !== this._editorSaves[id]?.ack.description);
            this._epicDetail = full;
            this.selectedEpic = full;
            if (!keepDraft) this._epicLoadBrief(full);
            if (!this.epicBriefWritable(full)) this._epicRetainBrief();
            var index = this.tickets.findIndex(t => t.id === id);
            if (index >= 0) {
              var before = this.tickets[index];
              this.tickets[index] = this.boardEntry(full);
              if (this.boardEntryChanged(before, this.tickets[index])) this.recomputeBoard();
            }
            this.reconcileOutput(previous, { openTerminal: !refreshing });
            return;
          }
        });
        if (refreshing && this.boardScoped && mine()) await this._epicLoadScope(id);
      } catch (e) {
        if (refreshing) throw e;
        if (mine() && !this.needsAuth) this.error = 'Failed to load epic details';
      }
    },

    closeEpic(writeRoute = true) {
      if (writeRoute) ++this._navigationSeq;
      if (!this.selectedEpic) return true;
      var id = this.selectedEpic.id;
      var navigation = this._navigationSeq;
      var close = (ok) => {
        if (navigation !== this._navigationSeq || this.selectedEpic?.id !== id) return false;
        if (!ok) {
          if (this.epicBriefWritable()) return false;
          this._epicRetainBrief();
        }
        this.closeTerminal();
        this.terminalRW = false;
        this._resetActivity();
        this.selectedEpic = null;
        this._epicScope = null;
        this.epicToggleCandidates(false);
        this.ticketLookupCancel?.('epic-page');
        if (this.isMobile) this.syncDetailCoverage();
        this._releaseEditorBody();
        this._retireEditorState(id);
        ++this._editorGeneration;
        this._epicDetailSeq++;
        this._epicDetail = null;
        this.epicAddDraft = '';
        this.epicEditingBrief = false;
        if (writeRoute) this.writeHash();
        return true;
      };
      var saving = this.epicFlushBrief();
      return saving && typeof saving.then === 'function' ? saving.then(close) : close(saving);
    },

    epicAcceptListSnapshot(touched) {
      // An accepted list row supersedes an in-flight detail read. If the
      // merge preserved a locally updated row, the list has nothing to apply.
      if (this.selectedEpic && !touched.has(this.ticketKey(this.selectedEpic))) ++this._epicUpdateSeq;
    },

    // Re-read the open epic out of this.tickets after a board update, so the
    // page moves with the rail rather than holding the object it opened with.
    epicRefreshSelected() {
      if (!this.selectedEpic || this.boardScoped) return;
      var id = this.selectedEpic.id;
      var fresh = (this.tickets || []).find(function (t) { return t.id === id; });
      if (!fresh) {
        this.closeEpic();
        return;
      }
      if (fresh.kind !== 'epic') {
        // The kind was edited away underneath the page. There is no epic left
        // to render, so the overlay closes rather than showing an empty one.
        this.closeEpic();
        return;
      }
      if (!this.epicBriefWritable(fresh)) this._epicRetainBrief();
      var detail = this._epicDetail && this._epicDetail.id === id ? this._epicDetail : null;
      this.selectedEpic = detail
        ? Object.assign({}, detail, fresh, this.liveWaitFields(fresh), { body: detail.body, notes: detail.notes,
          history: detail.history, last_error: detail.last_error, last_log: detail.last_log })
        : fresh;
    },

    // ---- writes -----------------------------------------------------------

    // Re-derived at click time rather than read off the rendered pill, the way
    // resumeChainHolder is: the stream can have moved the holder on since the
    // row was drawn.
    async epicApproveHolder() {
      var r = this.epicRollup(this.selectedEpic ? this.selectedEpic.id : '');
      if (!r.holder || r.holder.status !== 'human_review') return;
      return this.epicChildCommand(r.holder, 'move:done');
    },

    epicToggleCandidates(open = !this.epicCandidateOpen) {
      this.epicCandidateOpen = open;
      if (open) this.epicSearchCandidates(this.epicCandidateQuery);
      else this.ticketLookupCancel?.('epic-candidates');
    },

    epicSearchCandidates(query) {
      if (!this.boardScoped) return;
      this.epicCandidateQuery = query;
      this._epicCandidateResults = null;
      this._epicCandidateError = false;
      const epic = this.selectedEpic;
      if (!this.epicCandidateOpen || !this.ticketCanControl(epic)) return;
      return this.ticketLookupSearch('epic-candidates', query, { scope: 'epic_candidates', epicID: epic.id, limit: 24, debounce: true,
        current: () => this.epicCandidateOpen && this.selectedEpic?.id === epic.id && this.epicCandidateQuery === query,
        apply: data => { this._epicCandidateResults = data.tickets || []; },
        fail: () => { this._epicCandidateError = true; },
      });
    },

    epicCandidates(epic, query = '') {
      if (!epic || this.isSecondary(epic) || !this.ticketCanControl(epic)) return [];
      if (this.boardScoped) return this._epicCandidateResults || [];
      var q = query.trim().toLowerCase();
      return this.tickets.filter(t => !this.isSecondary(t) && this.ticketCanControl(t) &&
        t.kind !== 'epic' && t.id !== epic.id && t.status !== 'archived' && t.parent?.id !== epic.id &&
        (!q || this.ticketMatchesQuery(t, q, ['stage', 'agent'])))
        .sort((a, b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
    },

    epicChildLifecycleActions(child) {
      const action = this._lifecycleActionID(child);
      return action ? [this.lifecycleCommand(child, action, child)] : [];
    },

    epicChildLifecycleDestinations(child) {
      return this._lifecycleMoveStatuses(child).map(status => this.lifecycleCommand(child, 'move:' + status, child));
    },

    async epicChildCommand(child, command) {
      const key = this.ticketKey(child);
      if (!this.boardScoped) return this.dispatchLifecycle(key, command);
      const owner = this.selectedEpic?.id;
      const navigation = this._navigationSeq;
      const current = () => !!owner && this.selectedEpic?.id === owner && this.currentView === 'board' && navigation === this._navigationSeq;
      if (!current()) return;
      const reviewed = this.lifecycleCommand(key, command, child);
      const result = await this.dispatchLifecycle(key, reviewed, { reviewedTicket: child, revalidateExact: true,
        validateSubject: ticket => current() && ticket.parent?.id === owner && this._epicMembers(owner).some(c => c.id === ticket.id) });
      if (current() && result.outcome === 'obsolete') this._epicManagementError(owner, result.error);
      return result;
    },

    epicMutationBusy(epic) {
      return !!this.epicMutationPending[typeof epic === 'string' ? epic : epic?.id];
    },

    _epicSelectedOwner() {
      return this.ticketCanControl(this.selectedEpic) ? this.selectedEpic.id : null;
    },

    _epicOwner(id) {
      if (this.boardScoped) {
        if (this.selectedEpic?.id === id) return this.selectedEpic;
        return this.epics.find(t => t.id === id) || null;
      }
      return this.tickets.find(t => t.id === id && t.kind === 'epic' && !this.isSecondary(t)) || null;
    },

    _epicMembers(id) {
      if (this.boardScoped) return this._epicScope?.id === id ? this._epicScope.children : [];
      return this.tickets.filter(t => t.parent?.id === id && t.kind !== 'epic');
    },

    // A move or deletion already reported by the stream must not leave the old child actionable.
    epicObserveTicket(ticket) {
      const scope = this._epicScope;
      if (!this.boardScoped || !scope || this.isSecondary(ticket) ||
          (ticket.parent?.id === scope.id && ticket.status !== 'archived' && ticket.kind !== 'epic')) return;
      const children = scope.children.filter(child => child.id !== ticket.id);
      if (children.length === scope.children.length) return;
      ++this._epicMembershipSeq;
      this._epicScope = { ...scope, children, holder: this._epicHolderIn(children), next: this._epicNext(children) };
      if (this.epicRemoveTarget?.owner === scope.id && this.epicRemoveTarget.id === ticket.id) this.epicRemoveTarget = null;
    },

    async _epicRefreshMembership(owner) {
      if (!this.boardScoped) return this.fetchTasks();
      this.ticketLookupCancel('epic-page');
      const update = this._epicUpdateSeq;
      const membership = this._epicMembershipSeq;
      const current = () => this.selectedEpic?.id === owner && this._epicUpdateSeq === update && this._epicMembershipSeq === membership;
      const data = await this.ticketLookupRequest({ mode: 'epic', epic_id: owner }, { current });
      if (!this._epicAdoptScope(data?.epic, owner)) throw new Error('Could not verify epic membership.');
    },

    _epicManagementError(owner, message) {
      this.epicManagementErrors = { __proto__: null, ...this.epicManagementErrors, [owner]: message };
      if (this.selectedEpic?.id === owner) this.error = message;
    },

    _epicEnqueue(owner, work) {
      if (!owner) return Promise.resolve(false);
      this.epicMutationPending = { __proto__: null, ...this.epicMutationPending, [owner]: (this.epicMutationPending[owner] || 0) + 1 };
      var previous = this._epicMutationTails[owner] || Promise.resolve();
      var next = previous.catch(() => false).then(async () => {
        if (this.boardScoped && this.selectedEpic?.id !== owner) return false;
        if (this._epicNeedsRefresh[owner]) {
          try { await this._epicRefreshMembership(owner); delete this._epicNeedsRefresh[owner]; }
          catch (_) { return false; }
        }
        var epic = this._epicOwner(owner);
        if (!epic || !this.ticketCanControl(epic)) return false;
        return work(epic);
      }).finally(() => {
        this.epicMutationPending = { __proto__: null, ...this.epicMutationPending, [owner]: this.epicMutationPending[owner] - 1 };
        if (this._epicMutationTails[owner] === next) delete this._epicMutationTails[owner];
      });
      this._epicMutationTails[owner] = next;
      return next;
    },

    epicConfirmRemove(id) {
      var owner = this._epicSelectedOwner();
      if (owner && this._epicMembers(owner).some(child => child.id === id)) this.epicRemoveTarget = { owner, id };
    },

    async epicRemoveConfirmed() {
      var target = this.epicRemoveTarget;
      if (!target) return false;
      var ok = await this.epicMoveOut(target.id, target.owner);
      if (ok && this.epicRemoveTarget === target) this.epicRemoveTarget = null;
      return ok;
    },

    epicRetainedOrderRefs() {
      var epic = this.selectedEpic;
      if (!epic || (this.boardScoped && this._epicScope?.id !== epic.id)) return [];
      var members = new Set(this._epicMembers(epic.id).map(t => t.id));
      return (epic.child_order || []).filter(id => !members.has(id));
    },

    // Replace only slots owned by this displayed group. Raw nonmembers and
    // other groups keep their positions; missing members are appended by created/id.
    _epicSafeOrder(epic, groupIDs) {
      var children = this._epicOrderChildren(epic, this._epicMembers(epic.id));
      var raw = (epic.child_order || []).slice();
      if (new Set(raw).size !== raw.length) {
        this._epicManagementError(epic.id, 'Stored child order has duplicate references. Refresh or correct the stored order before reordering.');
        return null;
      }
      var present = new Set(raw);
      children.forEach(c => { if (!present.has(c.id)) { raw.push(c.id); present.add(c.id); } });
      var ids = new Set(groupIDs);
      if (ids.size !== groupIDs.length || groupIDs.some(id => !children.some(c => c.id === id))) return null;
      var at = 0;
      return raw.map(id => ids.has(id) ? groupIDs[at++] : id);
    },

    epicMoveChild(id, delta) {
      var owner = this._epicSelectedOwner();
      return this.epicSaveOrder(epic => {
        var children = this._epicOrderChildren(epic, this._epicMembers(owner));
        var child = children.find(c => c.id === id);
        if (!child) return null;
        var statuses = EPIC_GROUPS.find(g => g.statuses.includes(child.status))?.statuses || [child.status];
        var ids = children.filter(c => statuses.includes(c.status)).map(c => c.id);
        var at = ids.indexOf(id), to = at + delta;
        if (to < 0 || to >= ids.length) return null;
        [ids[at], ids[to]] = [ids[to], ids[at]];
        return this._epicSafeOrder(epic, ids);
      }, owner);
    },

    // One JSON request, with the failure reported the way moveTicketVia
    // reports one: the daemon's own message on this.error, and no throw, so a
    // refused drag leaves the page usable. Returns whether it landed.
    async _epicRequest(method, url, body, owner = this._epicSelectedOwner()) {
      if (!owner || !this.ticketCanControl(this._epicOwner(owner))) return false;
      this._epicManagementError(owner, null);
      try {
        var opts = { method: method };
        if (body !== undefined) {
          opts.headers = { 'Content-Type': 'application/json' };
          opts.body = JSON.stringify(body);
        }
        const res = await fetch(url, opts);
        this.checkTicketWriteAuth?.(res);
        if (!res.ok) {
          const data = await res.json().catch(() => ({}));
          this._epicManagementError(owner, data.error || (method + ' ' + url + ' failed'));
          return false;
        }
        if (this.boardScoped && this.selectedEpic?.id === owner) {
          try { await this._epicRefreshMembership(owner); }
          catch (_) { this._epicNeedsRefresh[owner] = true; }
          // Reads can fail without making the acknowledged mutation uncertain.
          this.ticketLookupRefresh({ id: owner });
        }
        return true;
      } catch (e) {
        this._epicNeedsRefresh[owner] = true;
        this._epicManagementError(owner, 'Result uncertain; refresh tickets before another change: ' + e.message);
        // Never replay a mutation after a lost response.
        try { await this._epicRefreshMembership(owner); delete this._epicNeedsRefresh[owner]; } catch (_) {
          this._epicManagementError(owner, 'Result uncertain; refresh tickets before trying again.');
        }
        return false;
      }
    },

    // Write the epic's child order. One file, the epic's: membership is what
    // each child's parent says, so no child is touched.
    epicSaveOrder(ids, owner = this._epicSelectedOwner(), group) {
      return this._epicEnqueue(owner, async epic => {
        var order = typeof ids === 'function' ? ids(epic)
          : group !== undefined ? this._epicDropOrder(epic, group, ids) : this._epicSafeOrder(epic, ids);
        if (!order) return false;
        var touched = this._beginSnapshot();
        try {
          var ok = await this._epicRequest('PUT', '/api/tickets/' + encodeURIComponent(owner) + '/children', { children: order }, owner);
          var current = this._epicOwner(owner);
          // A newer stream update wins over this acknowledgement.
          if (ok && !this.boardScoped && current && !touched.has(owner)) {
            // Keep older ticket snapshots from replacing the acknowledged order before the stream update arrives.
            this._touchTicket(current);
            current.child_order = order;
            if (this.selectedEpic?.id === owner) {
              this.selectedEpic.child_order = order;
              ++this._epicUpdateSeq;
            }
            if (this._epicDetail?.id === owner) this._epicDetail.child_order = order;
            this.recomputeBoard();
          }
          return ok;
        } finally { this._endSnapshot(touched); }
      });
    },

    // File an existing ticket under the open epic.
    epicPullIn(ticketID, owner = this._epicSelectedOwner()) {
      return this._epicEnqueue(owner, async epic => {
        if (this.boardScoped) {
          const candidate = await this._lifecycleReadSubject(ticketID);
          if (!this.ticketCanControl(candidate) || candidate.kind === 'epic' || candidate.status === 'archived' ||
              candidate.parent?.id === owner || this.selectedEpic?.id !== owner) return false;
        } else if (!this.epicCandidates(epic).some(t => t.id === ticketID)) return false;
        return this._epicRequest('POST', '/api/tickets/' + encodeURIComponent(ticketID) + '/parent', { parent: owner }, owner);
      });
    },

    // Take one child out of the epic. The ticket survives; it stops being part
    // of this brief.
    epicMoveOut(ticketID, owner = this._epicSelectedOwner()) {
      return this._epicEnqueue(owner, () => {
        var child = this._epicMembers(owner).find(t => t.id === ticketID);
        if (!child || child.parent?.id !== owner || !this.ticketCanControl(child)) return false;
        return this._epicRequest('POST', '/api/tickets/' + encodeURIComponent(ticketID) + '/unparent', { expected_parent: owner }, owner);
      });
    },

    // Like submitCreateTicket, send the parent and repository path in one request.
    async epicAddChild() {
      var title = this.epicAddDraft.trim();
      if (!title || !this._epicSelectedOwner() || this.epicAddBusy) return;
      var owner = this._epicSelectedOwner(), path = this.selectedEpic.path;
      var navigation = this._navigationSeq;
      this.epicAddBusy = true;
      try {
        var ok = await this._epicEnqueue(owner, () => this._epicRequest('POST', '/api/tickets', {
          title: title,
          path: path,
          parent: owner,
          status: 'open',
        }, owner));
        if (ok && this.selectedEpic?.id === owner && navigation === this._navigationSeq && this.epicAddDraft.trim() === title) this.epicAddDraft = '';
      } finally {
        this.epicAddBusy = false;
      }
    },

    // ---- the brief ---------------------------------------------------------

    // Seed from the retained draft or fetched description. The leading newline is
    // held aside and put back on save, so a round-trip through the editor does
    // not move the first line.
    _epicLoadBrief(ticket) {
      var state = this._loadEditorDraft(ticket, { description: this.descriptionText(ticket) });
      var text = state.draft.description;
      this._epicBriefLead = text.startsWith('\n') ? '\n' : '';
      this.editForm.body = text.slice(this._epicBriefLead.length);
    },

    // A click on a rendered section opens the editor with that section left
    // where it is on screen. There are no per-section editors: the anchor is
    // the whole of what per-block means here.
    epicBeginBriefEdit(event) {
      if (!this.epicCanEditBrief()) return;
      var anchor = this._blockAnchor(event.target);
      this.epicEditingBrief = true;
      this.$nextTick(() => this._anchorEditor(anchor));
    },

    epicExitBriefEdit() {
      var anchor = this._caretAnchor(this.$refs.bodyEditor);
      this.epicFlushBrief();
      this.epicEditingBrief = false;
      this.$nextTick(() => this._anchorPreview(anchor));
    },

    // A blur while the window still has focus is a click elsewhere on the page.
    // Losing the window is an application switch, so the draft is saved but the
    // editor stays open, which is what blurBodyEdit does for a ticket.
    epicBlurBriefEdit() {
      if (!this.epicEditingBrief) return;
      if (!document.hasFocus()) {
        this.epicFlushBrief();
        return;
      }
      this.epicExitBriefEdit();
    },

    epicDebounceBrief() {
      this.epicBriefSaved = false;
      if (this._epicBriefDebounce) clearTimeout(this._epicBriefDebounce);
      this._epicBriefDebounce = setTimeout(() => this.epicSaveBrief(), 800);
    },

    epicFlushBrief() {
      if (this._epicBriefDebounce) {
        clearTimeout(this._epicBriefDebounce);
        this._epicBriefDebounce = null;
      }
      return this.epicSaveBrief();
    },

    epicSaveBrief() {
      if (this._epicBriefSave) return this._epicBriefSave;
      if (!this.selectedEpic || this._epicDetail?.id !== this.selectedEpic.id) return true;
      var id = this.selectedEpic.id;
      var generation = this._editorGeneration;
      var state = this._editorSaves[id];
      if (!state) return true;
      if (!state.failed && this._epicBriefLead + this.editForm.body === state.ack.description) return true;
      if (!this.epicBriefWritable()) {
        this._epicRetainBrief();
        this.error = 'The unsaved epic brief is retained. Editing is no longer permitted.';
        return false;
      }
      this.epicBriefSaving = true;
      this.epicBriefSaved = false;
      // A second PUT must not overtake the first or let navigation drop a newer draft.
      this._epicBriefSave = (async () => {
        while (this.selectedEpic?.id === id) {
          var body = this._epicBriefLead + this.editForm.body;
          if (!state.failed && body === state.ack.description) return true;
          if (!this.epicBriefWritable()) { this._epicRetainBrief(); return false; }
          if (!await this._queueEditorSave(id, { description: body }, generation)) return false;
        }
        return true;
      })().finally(() => {
        this._epicBriefSave = null;
        this.epicBriefSaving = false;
        this.epicBriefSaved = !state.failed && this.selectedEpic?.id === id &&
          this._epicBriefLead + this.editForm.body === state.ack.description;
      });
      return this._epicBriefSave;
    },

    epicToggleGroup(key) {
      this.epicGroupCollapsed[key] = !this.epicGroupCollapsed[key];
    },

    // Sortable over one status group. A drop inside the group writes the epic's
    // children list; a drop across a group boundary is a status move, the same
    // thing the board's own drop posts. The two are exclusive, so a cross-group
    // drop writes no order: the move re-derives the list on the next pass.
    //
    // The animation is left on: a group is at most the epic's children, which
    // is far below the board's ANIM_THRESHOLD of 25 in any epic worth grouping.
    epicSortableOwner() {
      return resourceOwner(function () {
        return this.epicInitSortable(this.$el);
      });
    },

    _epicRestoreRows() {
      if (!sortableLists.size) return;
      Alpine.mutateDom(() => {
        const groups = new Map();
        for (const [list, { template, addRow }] of sortableLists) {
          groups.set(Alpine.$data(list).g, { list, template, addRow, rows: [] });
        }
        // A moved row still has its own x-for scope. Use its group and latest
        // ordinal, since a stream update can change the order during the drag.
        for (const list of sortableLists.keys()) {
          for (const row of list.children) {
            if (!row.matches('.epic-row:not(.epic-row-add)')) continue;
            const { g, r } = Alpine.$data(row);
            if (r) groups.get(g)?.rows.push({ row, ord: r.ord });
          }
        }
        for (const { list, template, addRow, rows } of groups.values()) {
          let at = template;
          for (const { row } of rows.sort((a, b) => a.ord - b.ord)) {
            if (at.nextElementSibling !== row) list.insertBefore(row, at.nextElementSibling);
            at = row;
          }
          // An x-for update can swap the dragged row with the footer.
          if (addRow && at.nextElementSibling !== addRow) list.insertBefore(addRow, at.nextElementSibling);
        }
      });
    },

    epicInitSortable(el) {
      if (this.isMobile) return;
      var self = this;
      const dispose = mountSortableResource(el, {
        group: { name: 'epic-children', put: to => !!self._epicDropStatus(to.el.dataset.epicGroup) },
        animation: 150,
        handle: '.epic-row-handle',
        draggable: '.epic-row:not(.epic-row-add)',
        ghostClass: 'sortable-ghost',
        dragClass: 'sortable-drag',
        onStart: function (evt) {
          // The fallback drag image is a clone without the row's x-for scope.
          Sortable.ghost?.setAttribute('x-ignore', '');
          self.epicDragging = true;
          if (evt?.item) evt.item._epicDragOwner = self.selectedEpic?.id;
          if (evt?.item) {
            const id = evt.item.dataset.childId;
            evt.item._lifecycleDragState = self.lifecycleCommand?.(id, 'move:open')?.expected;
            evt.item._epicDragChild = self.boardScoped ? self._epicMembers(self.selectedEpic?.id).find(child => child.id === id) : null;
          }
        },
        onEnd: async function (evt) {
          self.epicDragging = false;
          var childID = evt.item.dataset.childId;
          if (!childID) return;
          var from = evt.from.dataset.epicGroup;
          var to = evt.to.dataset.epicGroup;
          var owner = evt.item._epicDragOwner;
          var order = from === to ? self._epicOrderAfterDrop(evt.to) : null;
          self._epicRestoreRows();
          if (from !== to) {
            if (self.selectedEpic?.id !== owner) return;
            var status = self._epicDropStatus(to);
            if (status) {
              if (self.boardScoped) {
                if (evt.item._epicDragChild) await self.epicChildCommand(evt.item._epicDragChild, 'move:' + status);
              } else if (evt.item._lifecycleDragState !== undefined) await self.moveTask(childID, status, evt.item._lifecycleDragState);
              else await self.moveTask(childID, status);
            }
            return;
          }
          await self.epicSaveOrder(order, owner, from);
        },
      }, function () {
        self.epicDragging = false;
        self._epicRestoreRows();
      });
      const template = el.querySelector('template');
      if (template) sortableLists.set(el, { template, addRow: el.querySelector('.epic-row-add') });
      return () => {
        // Keep the list available during cancellation. Its x-for teardown
        // runs after the Sortable owner and can then remove its own rows.
        try { dispose(); }
        finally { sortableLists.delete(el); }
      };
    },

    _epicDropStatus(group) {
      var g = EPIC_GROUPS.find(function (x) { return x.key === group; });
      return g ? g.dropStatus : (this.configCache?.custom_statuses || []).includes(group) ? group : undefined;
    },

    _epicDropOrder(epic, group, ids) {
      var statuses = EPIC_GROUPS.find(g => g.key === group)?.statuses || [group];
      var members = this._epicMembers(epic.id).filter(t => statuses.includes(t.status));
      if (members.length !== ids.length || members.some(t => !ids.includes(t.id))) return null;
      return this._epicSafeOrder(epic, ids);
    },

    // Read only the moved group, then merge its permutation into the raw order.
    _epicOrderAfterDrop(list) {
      var ids = [];
      list.querySelectorAll('[data-child-id]').forEach(function (el) {
        var id = el.dataset.childId;
        if (id && ids.indexOf(id) < 0) ids.push(id);
      });
      return ids;
    },
  };
}
