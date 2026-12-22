import { boardLastActivity } from './board_filter_time.js';
import { CARD_STATES, COLUMN_SECTIONS, deriveCardState, isStaleReview, sectionize } from './card_state.js';
import { COLUMN_LEGEND, columnSummary, countStates } from './column_summary.js';
import { cardStateAttrs, footerHTML, sectionLabelHTML, stateGlyphHTML, stateLineHTML, statePillHTML, trackHTML } from './card_markup.js';
import { bindNavigationIntent } from './navigation_intent.js';
import { safeTicketPRURL, storedTicketPR } from './ticket_inputs.js';

// How long the first key of a two-key shortcut stays armed.
const KEY_SEQ_MS = 800;

const BRANCH_SVG = '<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="6" x2="6" y1="3" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/></svg>';
const REPLY_SVG = '<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12h14m-6-6 6 6-6 6"/></svg>';

function cardLabel(ticket, state, supervisor) {
  return (supervisor ? 'Supervisor ' : 'Ticket ') + ticket.id + ', ' + state.spoken + ': ' + (ticket.title || '') +
    (ticket.status === 'paused' && ticket.pause_hint ? '. ' + ticket.pause_hint : '');
}

// The hover trigger is an epic link or a sidebar project row.
function hoverMatch(trigger, epicID, project) {
  const want = trigger?.dataset;
  if (!want) return false;
  return want.epicId ? want.epicId === epicID : !!project && want.project === project;
}

function mobileMergeRank(ticket) {
  return ticket.merge_state === 'unmerged' ? 0 : ticket.merge_state === 'merged' ? 2 : 1;
}

// Resource handles deliberately stay in closures, outside Alpine's reactive
// graph. Alpine registers x-data init/destroy, not an x-init return value.
export function resourceOwner(setup) {
  var mounted = false, disposed = false, dispose;
  return {
    init() {
      if (mounted || disposed) return;
      mounted = true;
      dispose = setup.call(this, () => !disposed);
    },
    destroy() {
      if (disposed) return;
      disposed = true;
      if (dispose) dispose();
      dispose = null;
    },
  };
}

// Sortable 1.15.7 destroy() calls _onDrop() and clears GLOBAL drag state,
// even when destroying a destination/unrelated list. Finish the source drag
// first, suppress its application callbacks, then reconcile from the model.
// Supplying an event to _onDrop is necessary to remove ghost/clone/classes.
var activeSortableResource = null;
export function mountSortableResource(el, options, reconcile) {
  var disposed = false, cancelled = false, started = false;
  var start = options.onStart, end = options.onEnd, change = options.onChange;
  var choose = options.onChoose, unchoose = options.onUnchoose;
  var resource = {
    cancel() {
      cancelled = true;
      sortable._onDrop({ cancelable: false, preventDefault() {}, stopPropagation() {} });
    },
    reconcile,
  };
  var sortable = new Sortable(el, Object.assign({}, options, {
    onChoose(evt) {
      if (disposed) return;
      cancelled = false;
      started = false;
      activeSortableResource = resource;
      if (choose) choose(evt);
    },
    onUnchoose(evt) {
      // A click can choose a card without ever starting a drag/onEnd.
      if (!started && activeSortableResource === resource) activeSortableResource = null;
      if (!disposed && !cancelled && unchoose) unchoose(evt);
    },
    onStart(evt) {
      if (disposed) return;
      cancelled = false;
      started = true;
      activeSortableResource = resource;
      if (start) start(evt);
    },
    onChange(evt) {
      if (!disposed && !cancelled && change) change(evt);
    },
    onEnd(evt) {
      if (disposed || cancelled) return;
      started = false;
      if (activeSortableResource === resource) activeSortableResource = null;
      if (end) return end(evt);
    },
  }));
  return function () {
    if (disposed) return;
    disposed = true;
    var drag = activeSortableResource;
    activeSortableResource = null;
    if (drag) drag.cancel();
    sortable.destroy();
    sortable = null;
    if (drag) drag.reconcile();
  };
}

// Returns viewport coordinates within the supplied clipping bounds. The caller
// converts them to wrapper offsets.
export function cardMenuPlacement(anchor, natural, bounds) {
  const gap = 4;
  const below = Math.max(0, bounds.bottom - anchor.bottom - gap);
  const above = Math.max(0, anchor.top - bounds.top - gap);
  const flip = natural.height > below && above > below;
  const maxHeight = Math.floor(flip ? above : below);
  const maxWidth = Math.max(0, Math.floor(bounds.right - bounds.left));
  const width = Math.min(natural.width, maxWidth);
  return {
    maxWidth, maxHeight, flip,
    left: Math.min(Math.max(anchor.right - width, bounds.left), bounds.right - width),
    top: flip ? Math.min(bounds.bottom, anchor.top - gap) - Math.min(natural.height, maxHeight) : Math.max(bounds.top, anchor.bottom + gap),
  };
}

export function ownCardMenuPlacement(card, btn, menu, content = null) {
  const parent = menu.parentElement;
  const viewport = window.visualViewport;
  const clips = [];
  const clipsAxis = value => /^(auto|scroll|hidden|clip|overlay)$/.test(value);
  for (let el = card.parentElement; el && el !== document.body; el = el.parentElement) {
    const style = getComputedStyle(el);
    const x = clipsAxis(style.overflowX), y = clipsAxis(style.overflowY);
    if (x || y) clips.push({ el, x, y });
  }
  let frame = null;
  let retired = false;
  const place = () => {
    frame = null;
    if (retired || !menu.isConnected) return;
    const left = viewport?.offsetLeft || 0, top = viewport?.offsetTop || 0;
    const bounds = { left, top, right: left + (viewport?.width || window.innerWidth), bottom: top + (viewport?.height || window.innerHeight) };
    for (const { el, x, y } of clips) {
      const rect = el.getBoundingClientRect();
      const left = rect.left + el.clientLeft, top = rect.top + el.clientTop;
      if (x) { bounds.left = Math.max(bounds.left, left); bounds.right = Math.min(bounds.right, left + el.clientWidth); }
      if (y) { bounds.top = Math.max(bounds.top, top); bounds.bottom = Math.min(bounds.bottom, top + el.clientHeight); }
    }
    const anchor = btn.getBoundingClientRect();
    if (anchor.right <= bounds.left || anchor.left >= bounds.right || anchor.bottom <= bounds.top || anchor.top >= bounds.bottom) {
      menu.style.visibility = 'hidden';
      return;
    }
    menu.style.visibility = '';
    const widthLimit = Math.max(0, Math.floor(bounds.right - bounds.left)) + 'px';
    menu.style.minWidth = `min(10rem, ${widthLimit})`;
    menu.style.width = 'max-content';
    menu.style.maxWidth = widthLimit;
    menu.style.right = 'auto';
    const rect = menu.getBoundingClientRect();
    // Read the full content height without clearing the cap (which would
    // also clamp a scrolled menu's scrollTop back to zero).
    const height = Math.max(rect.height, menu.scrollHeight + menu.offsetHeight - menu.clientHeight);
    const origin = parent.getBoundingClientRect();
    const placement = cardMenuPlacement(anchor, { width: rect.width, height }, bounds);
    menu.style.left = placement.left - origin.left + 'px';
    menu.style.top = placement.top - origin.top + 'px';
    menu.style.maxHeight = placement.maxHeight + 'px';
  };
  const schedule = () => { if (!retired && frame === null) frame = requestAnimationFrame(place); };
  for (const { el } of clips) el.addEventListener('scroll', schedule, { passive: true });
  window.addEventListener('resize', schedule);
  viewport?.addEventListener('resize', schedule);
  viewport?.addEventListener('scroll', schedule);
  const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(schedule) : null;
  for (const { el } of clips) observer?.observe(el);
  if (content) observer?.observe(content);
  place();
  return { schedule, dispose() {
    retired = true;
    if (frame !== null) cancelAnimationFrame(frame);
    observer?.disconnect();
    for (const { el } of clips) el.removeEventListener('scroll', schedule);
    window.removeEventListener('resize', schedule);
    viewport?.removeEventListener('resize', schedule);
    viewport?.removeEventListener('scroll', schedule);
  } };
}

// The board: card markup, the keyed column reconcile that patches only what
// changed, drag and drop, and the global key bindings.
export function kontoraBoard() {
  let openMenu = null;
  let removeGlobalEvents = null;
  let removeBoardEvents = null;
  let hoverTrigger = null;
  return {
    boardHoveredEpic: '',

    // What the assistant is told about the board: the view the user is on and
    // the filter narrowing it, which is what "these tickets" refers to.
    boardPageContext() {
      const lines = ['View: ' + this.currentView];
      const parsed = this.boardQuery();
      if (!this.filterQueryEmpty(parsed)) {
        const parts = [];
        if (parsed.text) parts.push('text "' + parsed.text + '"');
        this._filterTokenKeys.forEach((key) => {
          parsed[key].forEach((v) => parts.push(key + ' ' + v.value));
        });
        lines.push('Board filter: ' + parts.join(', '));
      }
      return lines;
    },

    _escapeHtml(s) {
      if (s === null || s === undefined) return '';
      return String(s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
    },

    // The relations behind a board card, as one line of ids. Board list payloads
    // carry the ids without titles, and an id is what fits on a card anyway.
    _cardRelationSummary(ticket) {
      var parts = [];
      var add = function (label, refs) {
        if (refs && refs.length) parts.push(label + ' ' + refs.map(function (r) { return r.id; }).join(', '));
      };
      add('under', ticket.parent ? [ticket.parent] : []);
      add('waits on', ticket.deps);
      add('related to', ticket.links);
      return parts.join(' \u00b7 ');
    },

    // Keep .empty-state so Sortable ignores both placeholders.
    _emptyStateHTML(col, loading = false, filtering = false) {
      const message = filtering ? 'nothing matches these filters' : col.emptyText.toLowerCase();
      return '<div class="empty-state font-mono text-center text-[12px] text-surface-600 border border-dashed border-surface-700/60 rounded-lg py-7 px-4 mt-1">'
        + this._escapeHtml(loading ? 'Loading archived tickets…' : '∅ ' + message) + '</div>';
    },

    boardRunningCount() {
      // Direct links load activity before the board requests its source list.
      const combined = !this.ticketSourcesLoaded || this.hasServerSources();
      const tickets = combined ? this._statusCounts.in_progress ?? this.runningAgents : this.runningAgents;
      return tickets + this.automationsRunningCount();
    },

    showInProgress() {
      if (this.currentView === 'board' && !this.selectedTicket && !this.selectedEpic) {
        return this.expandBoardColumn('in_progress');
      }
      // Keep the reveal on the destination so the Settings guard can resume it.
      return this._navigateBoardReveal({ view: 'board', revealColumn: 'in_progress' });
    },

    async _navigateBoardReveal(destination) {
      const result = this.navigateDestination(destination);
      const navigation = this._navigationSeq;
      if (await result === false || navigation !== this._navigationSeq) return false;
      await this.expandBoardColumn(destination.revealColumn);
      return true;
    },

    async expandBoardColumn(key, { focus = false } = {}) {
      const navigation = this._navigationSeq;
      const current = () => navigation === this._navigationSeq && !this._appDestroyed && !this.isMobile &&
        this.currentView === 'board' && !this.selectedTicket && !this.selectedEpic;
      if (!current()) return;
      if (this.isCollapsed(key)) this.toggleColumnCollapsed(key);
      await this.$nextTick();
      if (!current() || this.isCollapsed(key)) return;
      const column = document.getElementById('col-' + key)?.closest('.kanban-col');
      if (!column) return;
      // Returning from Settings can leave the board's x-show pending after nextTick.
      if (column.getClientRects?.().length === 0) {
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      }
      if (!current() || this.isCollapsed(key) || column.isConnected === false || column.getClientRects?.().length === 0) return;
      const reduceMotion = window.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches;
      column.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: focus || reduceMotion ? 'auto' : 'smooth' });
      if (focus) column.querySelector('.col-head')?.focus({ preventScroll: true });
    },

    cardStageProgress(ticket) {
      if (!ticket) return null;
      const graph = ticket.graph_definition || ticket.graph_execution;
      const index = graph ? ticket.workflow_card_progress?.index : ticket.stages?.indexOf(ticket.stage);
      const total = graph ? ticket.workflow_card_progress?.total : ticket.stages?.length;
      if (!Number.isSafeInteger(index) || !Number.isSafeInteger(total) || total < 2 || index < 0 || index >= total ||
          !this.executionActive(ticket) || this.epicIsAgent(ticket)) return null;
      // A graph run can skip a node before the current one, so the daemon marks each node it left.
      const done = graph ? ticket.workflow_card_progress.done : Array.from({ length: total }, (_, i) => i < index);
      if (!Array.isArray(done) || done.length !== total || !done.every(d => typeof d === 'boolean')) return null;
      const segments = done.map((d, i) => i === index ? 'current' : d ? 'done' : 'next');
      return { index, total, segments, label: 'Stage ' + (index + 1) + ' of ' + total + ': ' + ticket.stage };
    },

    _cardReviewTimeKind(ticket) {
      return ticket.finished_at ? 'Finished' : ticket.updated_at ? 'Updated' : 'Created';
    },

    cardState(ticket, col) {
      // Custom status names can match properties on Object.prototype.
      const sectionKey = Object.hasOwn(COLUMN_SECTIONS, col.key) ? col.key : null;
      return deriveCardState(ticket, sectionKey, this, col.label);
    },

    colSummary(key) {
      if (!Object.hasOwn(COLUMN_LEGEND, key)) return null;
      // A loaded page can end in the middle of a section.
      const counts = this.boardScoped ? this.scopedBoard?.columns?.[key]?.states : countStates(this.boardTickets(key), this);
      return columnSummary(key, counts);
    },

    boardFlagOn(flag) {
      return this.boardQuery().is.some(({ value }) => value === flag);
    },

    legendGlyph(key) {
      return stateGlyphHTML(CARD_STATES[key]?.icon || 'open', 11);
    },

    boardCardFields(ticket) {
      if (!ticket.fields || this.isSecondary(ticket) ||
          (ticket.schema_revision && ticket.schema_revision !== this.configCache?.ticket_field_revision)) return '';
      return this.ticketFieldEntries().filter(([key]) => Object.hasOwn(ticket.fields, key)).map(([key]) => {
        const value = ticket.fields[key];
        return `${this.ticketFieldLabel(key)}: ${value === '' ? '""' : value}`;
      }).join(' · ');
    },

    // Build one card's HTML. Every interpolated string is escaped.
    _cardHTML(ticket, col) {
      var esc = (s) => this._escapeHtml(s);
      var st = this.cardState(ticket, col);
      var fields = this.boardCardFields(ticket);
      var supervisor = this.epicIsAgent(ticket);
      var selected = this.sameTicket(this.selectedTicket || this.selectedEpic, ticket);
      var canControl = this.ticketCanControl(ticket);
      var waitingLive = st.key === 'waiting';
      var running = waitingLive || st.key === 'running';
      var terminalIntent = running && this.hasLiveTerminal(ticket) ? ' data-warm="terminal"' : '';
      var remoteOwner = this.remoteRunOwner(ticket);
      var secondary = this.isSecondary(ticket);
      var moveStatuses = secondary ? this.secondaryMoveStatuses(ticket) : [];
      var hasMenu = canControl || moveStatuses.length > 0;
      var canHandoff = this.isFolder(ticket) && this.sourceAvailable(ticket) && ticket.can_claim;
      var sourceDrops = canHandoff ? moveStatuses.concat('todo') : moveStatuses;

      // Without shrink-0, overflow-hidden lets a full column squash its cards.
      var cls = ['kt-card group relative rounded-[9px] px-3 py-[11px] cursor-pointer border overflow-hidden shrink-0',
                 'bg-surface-900 border-edge-card hover:border-edge-hover hover:bg-surface-850',
                 'flex flex-col gap-[7px]'];
      var epic = secondary ? null : this.epicCardInfo(ticket);
      var project = this.ticketProjectName(ticket);
      if (hoverMatch(hoverTrigger, epic?.id, project)) cls.push('is-hover-match');
      if (selected) cls.push('is-selected');
      if (!ticket.kontora) cls.push('border-dashed');
      if (st.key === 'merged') cls.push('is-merged');
      if (running) cls.push('card-state-running');
      if (waitingLive) cls.push('is-waiting');
      if (ticket.status === 'paused') cls.push('card-state-paused');
      if (hasMenu) cls.push('has-menu');

      var pt = this.parseTitleTag(ticket);
      var machine = secondary ? this.sourceName(ticket) : '';
      var showOwner = remoteOwner && remoteOwner !== machine;
      var sourceRestriction = this.isServer(ticket) ? 'From ' + machine + (st.key === 'offline' ? '. Offline. This card is read-only.' : '')
        : secondary ? 'From ' + this.sourceLabel(ticket)
        + (moveStatuses.length ? '. Set status to keep the ticket in this folder.' : '')
        + (canHandoff ? '. Drag to In progress to review running it here.' : '')
        + (!moveStatuses.length && !canHandoff ? '. This daemon can’t run it or change its status.' : '') : '';

      var ask = '';
      if (waitingLive) {
        var question = (ticket.waiting_question || '').trim();
        var fallback = ticket.waiting_tool
          ? 'No question text from <span class="card-ask-tool">' + esc(ticket.waiting_tool) + '</span>.'
          : 'No question text captured.';
        ask = '<div class="card-ask">'
          + (question
            ? '<p class="card-ask-q" data-tip="' + esc(this.waitingLabel(ticket)) + '">' + esc(question) + '</p>'
            : '<p class="card-ask-q is-fallback">' + fallback + (this.hasLiveTerminal(ticket) ? ' Open the session to read it.' : '') + '</p>')
          + (!this.hasLiveTerminal(ticket) ? '' : '<button type="button"' + terminalIntent + ' class="card-ask-reply" aria-label="' + esc('Reply to ' + ticket.id) + '">Reply' + REPLY_SVG + '</button>')
          + '</div>';
      }

      var notKontoraBadge = (!ticket.kontora && ticket.status !== 'open')
        ? '<span class="px-1.5 py-px rounded-full border border-warn/20 bg-warn/10 text-warn text-[10px] font-mono shrink-0">not a kontora ticket</span>'
        : '';

      var timeSpan = '';
      var timeStart = '<span class="kt-state-time' + (st.timeTinted ? ' is-tinted' : '') + '"';
      var reviewAt = this.reviewFinishedAt(ticket);
      if (waitingLive) {
        var since = ticket.waiting_since;
        if (since) timeSpan = timeStart + ' data-since="' + esc(since) + '" data-tip-t="' + esc('Asked ' + this.formatAbsDate(since)) + '">'
          + esc(this.waitingFor(ticket)) + '</span>';
      } else if (running && ticket.started_at) {
        timeSpan = timeStart + ' data-since="' + esc(ticket.started_at) + '" data-tip-t="' + esc('Started: ' + this.formatAbsDate(ticket.started_at)) + '">'
          + esc(this.formatDuration(ticket)) + '</span>';
      } else if (reviewAt) {
        timeSpan = timeStart + ' data-finished="' + esc(reviewAt) + '" data-tip-t="' + esc(this._cardReviewTimeKind(ticket) + ': ' + this.formatAbsDate(reviewAt)) + '">'
          + esc(this.timeAgo(reviewAt)) + '</span>';
      } else if (ticket.created_at) {
        timeSpan = timeStart + ' data-ago="' + esc(ticket.created_at) + '" data-tip-t="' + esc(this.formatAbsDate(ticket.created_at)) + '">'
          + esc(this.timeAgo(ticket.created_at)) + '</span>';
      }

      // Only the kebab button ships with the card. The menu itself is built on
      // demand by _toggleCardMenu, which keeps ~9 nodes per card out of a board
      // that only ever shows one open menu.
      var menu = hasMenu ? '<div class="absolute top-1.5 right-1.5 z-[2] flex items-center">'
        + '<button type="button" class="card-menu-btn w-6 h-6 rounded-md border border-surface-700/40 bg-surface-900/70 text-tx-4 hover:bg-surface-850 hover:text-tx-2 hover:border-edge-hover transition-colors flex items-center justify-center text-[13px] leading-none opacity-0" aria-haspopup="menu" aria-expanded="false" aria-label="More actions">⋯</button>'
        + '</div>' : '';
      var titleCls = 'card-title text-[13.5px] text-tx-hi leading-[1.42]' + (ticket.status === 'cancelled' ? ' line-through decoration-surface-600/60' : '');

      // The card's id carries a hover card only when the frontmatter names a
      // relation: the title and the status are already on the card and in the
      // column, so a card repeating them would be noise.
      var rel = this._cardRelationSummary(ticket);
      var idTip = rel
        ? ' data-tip-e="' + esc(ticket.id) + '" data-tip-e-body="' + esc(rel) + '"'
        : '';

      var pr = storedTicketPR(ticket);
      var prURL = safeTicketPRURL(pr?.url);
      var footerRef = prURL && pr.number
        ? '<a class="card-pr-link flex items-center gap-1 min-w-0 text-tx-3 hover:text-accent-bright hover:underline" href="' + esc(prURL) + '"'
          + ' target="_blank" rel="noopener noreferrer" title="' + esc(pr.repo + '#' + pr.number + ' · ' + pr.branch + ' → ' + pr.base) + '">'
          + BRANCH_SVG + '<span class="shrink-0">PR #' + esc(pr.number) + '</span>'
          + (pr.base ? '<span class="truncate text-tx-log">→ ' + esc(pr.base) + '</span>' : '') + '</a>'
        : '<span class="shrink-0 max-w-full break-all text-tx-3"' + idTip + '>' + esc(ticket.id) + '</span>';

      var epicBreadcrumb = '';
      if (epic) {
        const progress = epic.done + ' of ' + epic.total + ' done';
        epicBreadcrumb = '<button type="button" class="card-epic flex items-center gap-1.5 min-w-0 w-full cursor-pointer text-left text-tx-4"'
          + ' data-epic-id="' + esc(epic.id) + '" title="' + esc('Epic: ' + progress) + '"'
          + ' aria-label="' + esc('Open epic: ' + epic.title + ', ' + progress) + '">'
          + '<svg width="11" height="11" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.3"'
          + ' stroke-linecap="round" stroke-linejoin="round" class="shrink-0 block" aria-hidden="true">'
          + '<path d="M3 1.5v4A1.5 1.5 0 0 0 4.5 7H10"/><path d="M8 5l2 2-2 2"/></svg>'
          + '<span class="truncate min-w-0 text-[12px] leading-4 text-tx-3 hover:text-tx-hi">' + esc(epic.title) + '</span>'
          + '<span class="ml-auto shrink-0 font-mono num text-[10.5px] text-tx-4">' + esc(epic.done + '/' + epic.total) + '</span></button>';
      }

      return '<div class="' + cls.join(' ') + '"' + cardStateAttrs(st)
        + ' data-ticket-id="' + esc(this.ticketKey(ticket)) + '"' + terminalIntent
        + (epic ? ' data-epic="' + esc(epic.id) + '"' : '')
        + (project ? ' data-project="' + esc(project) + '"' : '')
        + (remoteOwner ? ' data-remote' : '')
        + (this.isServer(ticket) ? ' data-server' : '')
        + (this.isFolder(ticket) ? ' data-source-drops="' + esc(sourceDrops.join(' ')) + '"' : '')
        + (canControl || sourceDrops.length ? '' : ' data-no-drag="true"')
        + ' data-pipe-color="' + esc(this.ticketPipeColor(ticket)) + '"'
        + ' role="listitem" tabindex="0"'
        + ' aria-label="' + esc(cardLabel(ticket, st, supervisor)) + '"'
        + (secondary ? ' aria-description="' + esc(sourceRestriction) + '"' : '') + '>'
        + menu
        + stateLineHTML(st, timeSpan, esc)
        + '<div class="flex flex-col gap-[3px]">'
        +   epicBreadcrumb + '<p class="' + titleCls + '">' + esc(pt.rest) + '</p>'
        + '</div>'
        + trackHTML(st, st.progress, esc)
        + (ticket.status === 'paused' && ticket.pause_hint ? '<p class="card-pause-hint">' + esc(ticket.pause_hint) + '</p>' : '')
        + ask
        + (notKontoraBadge ? '<div class="flex items-center gap-2 flex-wrap min-w-0">' + notKontoraBadge + '</div>' : '')
        + (fields ? '<p class="truncate text-xs text-tx-3" title="' + esc(fields) + '">' + esc(fields) + '</p>' : '')
        + (this.pluginCardMarkup?.(ticket) || '')
        + footerHTML({
          project: pt.tag, projectHue: pt.tag && this.pipelineColorByName(pt.tag),
          refHTML: footerRef, agent: this.showAgentMeta && ticket.agent,
          machine: showOwner ? remoteOwner : machine, machineIsButton: secondary && !showOwner,
          machineTitle: showOwner ? this.mobileMachineTooltip(ticket) : sourceRestriction,
          machineIconHTML: this.machineIcon(), machineHue: secondary && !showOwner && this.machineHue(ticket),
          stale: st.key === 'offline' ? 'Server offline' : secondary && ticket._boardStale && 'Folder unavailable',
          workflow: this.showPipelineBadges ? (supervisor ? 'supervisor' : ticket.pipeline) : '',
        }, esc)
        + '</div>';
    },

    // Signature of everything _cardHTML renders except the relative time text,
    // which _updateCardTimers patches in place on the 30s tick. Leaving the clock
    // out is the point: it means a tick alone rebuilds no cards. Selection is a
    // class toggle (_markSelectedCard), so it stays out too. Keep this in sync
    // with _cardHTML — the "card signature covers every rendered field" test
    // guards each field.
    _cardSig(ticket, col) {
      // The field scan does not follow cardState(ticket, col). Keep its inputs
      // here, except for the clock. The timer patches stale reviews in place.
      // Review age uses ticket.finished_at before ticket.updated_at; track only
      // the timestamp the card shows and which field supplied it.
      // ticket.parent, ticket.deps and ticket.links reach the card through the
      // relation line. kind and epic_execution govern supervisor identity and
      // whether an epic draws a card at all.
      //
      // A sibling finishing changes the epic breadcrumb without changing this ticket.
      var secondary = this.isSecondary(ticket);
      var epic = secondary ? null : this._epicRollup[(ticket.parent && ticket.parent.id) || ''];
      var epicSig = this.epicBreadcrumbKey(epic);
      var source = secondary ? this.ticketSources.find(s => s.id === ticket.source) ?? null : null;
      var sourcePath = secondary ? this.sourceLabel(ticket, source) : '';
      var machine = secondary ? this.sourceName(ticket, source) : '';
      var reviewAt = this.reviewFinishedAt(ticket);
      var progress = this.cardStageProgress(ticket);
      var pr = storedTicketPR(ticket);
      var prSig = pr ? JSON.stringify([pr.url, pr.repo, pr.number, pr.branch, pr.base]) : '';
      return [col.key, col.label, ticket.id, ticket.source, sourcePath, machine, source?.instance_color, this.remoteRunOwner(ticket), ticket.can_control, ticket.can_claim,
              secondary && this.sourceAvailable(ticket), ticket._boardStale, ticket.move_statuses?.join(','), ticket.title, ticket.status, ticket.execution_active, ticket.stage,
              ticket.pipeline, ticket.path, this.ticketProjectName(ticket), ticket.agent, ticket.attempt,
              ticket.kontora ? 1 : 0, ticket.started_at, ticket.created_at,
              ticket.waiting_for_input ? 1 : 0, ticket.waiting_since,
              ticket.waiting_tool, ticket.waiting_question, ticket.pause_hint,
              ticket.scheduled_at,
              ...(col.key === 'done' ? [ticket.merge_state, ticket.merge_target, ticket.merge_via_epic, ticket.branch, ticket.base_branch] : []),
              reviewAt, reviewAt && this._cardReviewTimeKind(ticket),
              (ticket.stages || []).join('>'), JSON.stringify(ticket.graph_execution || null), !!ticket.graph_definition,
              ticket.graph_definition && this.hasLiveTerminal(ticket), progress?.index, progress?.total, progress?.segments.join(','),
              this._cardRelationSummary(ticket), prSig, this.pluginCardMarkup?.(ticket), this.boardCardFields(ticket),
              ticket.kind, ticket.epic_execution, epicSig,
              this.showPipelineBadges ? 1 : 0, this.showAgentMeta ? 1 : 0].join('\u0001');
    },

    // The only place an HTML string becomes DOM. Tests replace it with a fake
    // node factory because their document stub cannot parse HTML.
    _nodeFromHTML(html) {
      var tpl = document.createElement('template');
      tpl.innerHTML = html;
      return tpl.content.firstElementChild;
    },

    _cardNode(ticket, col) {
      return this._nodeFromHTML(this._cardHTML(ticket, col));
    },

    // Markup for one card's action menu, built only while that menu is open:
    // Setup (non-kontora) + actions + destinations. data-act carries the
    // endpoint ("init" for the init modal); data-status carries the target
    // status for move actions. The delegated handler matches .card-menu-item at
    // click time, so it needs no rebinding.
    _cardMenuItem(endpoint, label, status, warn = false) {
      const esc = s => this._escapeHtml(s);
      return '<button type="button" class="card-menu-item w-full px-3 py-2 text-left text-[13px] font-sans hover:bg-surface-850 transition-colors '
        + (warn ? 'text-warn' : 'text-tx-3 hover:text-tx-2') + '" data-act="'
        + esc(endpoint) + '"' + (status ? ' data-status="' + esc(status) + '"' : '') + '>' + esc(label) + '</button>';
    },

    _cardMenuHTML(ticket) {
      const canControl = this.ticketCanControl(ticket);
      const item = this._cardMenuItem.bind(this);
      var items = '';
      var supervisor = this.epicIsAgent(ticket);
      if (canControl && supervisor && !this.isSecondary(ticket)) items += item('epic-overview', 'Epic overview');
      if (canControl && !ticket.kontora) items += item('init', 'Set up and run…', '', true);
      var moves = this.ticketMoves(ticket);
      moves.filter(mv => mv.kind !== 'move').forEach((mv) => {
        var label = mv.label;
        if (supervisor) {
          if (mv.endpoint === 'pause') label = 'Pause supervisor';
          else if (mv.endpoint === 'retry') label = ticket.stage ? 'Run supervisor again from ' + ticket.stage : 'Run supervisor again';
          else if (mv.endpoint === 'run') label = this.needsInitModal(ticket) ? 'Run supervisor…' : 'Run supervisor';
        }
        items += item(mv.endpoint, label, mv.status);
      });
      for (const choice of this.transferMenuChoices(ticket)) items += item('transfer', choice.label, choice.destination);
      // Archive uses its own endpoint and isn't a status override.
      if (canControl && ['done', 'cancelled'].includes(ticket.status)) items += item('archive', 'Archive…');
      var dests = moves.filter(mv => mv.kind === 'move');
      if (dests.length) {
        items += '<div role="presentation" class="px-3 pt-2 pb-1 font-mono text-[10px] font-semibold uppercase tracking-[.1em] text-tx-log">Set status</div>';
        dests.forEach(mv => { items += item(mv.endpoint, mv.statusLabel, mv.status); });
      }
      for (const command of this.pluginCommands?.(ticket) || []) items += item('plugin', command.label, command.id);
      if (!items) items = '<span class="block px-3 py-2 text-[13px] font-sans text-tx-log">No actions available</span>';
      return '<div class="card-menu absolute right-0 top-7 min-w-[10rem] overflow-y-auto overscroll-contain rounded-lg border border-surface-700/60 bg-surface-900/95 shadow-lg shadow-black/30 z-20" role="menu">' + items + '</div>';
    },

    // The column a status is rendered in, or undefined for a status no column
    // claims (archived, tombstone).
    _columnForStatus(status) {
      return this.columns.find((c) => c.statuses.includes(status));
    },

    // Whether replacing a ticket in this.tickets changes anything the board
    // derives from it: which column it falls in, how it sorts, what the card
    // draws, and the tallies recomputeBoard keeps. A status with no column of
    // its own counts as changed, because the caller cannot show it either way.
    boardEntryChanged(before, after) {
      if (!before || !after || before.status !== after.status || this.executionActive(before) !== this.executionActive(after) || before.epic_execution !== after.epic_execution) return true;
      var col = this._columnForStatus(after.status);
      if (!col) return true;
      return this._cardSig(before, col) !== this._cardSig(after, col) ||
        (this.boardQuery().active.length > 0 && boardLastActivity(before) !== boardLastActivity(after));
    },

    // Mark the column that holds a status as needing a patch on the next render.
    // Needed whenever a card node moved without going through the reconcile: the
    // cached ids and signatures then describe a DOM that no longer exists, and
    // renderColumn would skip the column as unchanged. The cache itself stays,
    // so _patchColumn still touches only the cards that moved or changed;
    // dropping it would rebuild every card in the column instead.
    invalidateColumnFor(status) {
      var col = this._columnForStatus(status);
      if (col) this._dirtyCols[col.key] = true;
    },

    // Reconcile a single column's cards against the cached ids and signatures,
    // so an update touches only the cards that changed. Untouched columns keep
    // their scroll position, their open menu, and their DOM nodes.
    renderColumn(key) {
      var el = document.getElementById('col-' + key);
      if (!el) return;
      // A dirty column is one a drag left out of sync with the board data, so
      // it is patched even when the data says nothing changed.
      var dirty = this._dirtyCols[key];
      delete this._dirtyCols[key];
      if (this.isCollapsed(key)) {
        // Collapsed rail: the container exists only as a drop target. Remove
        // any node Sortable dropped into it; moveTask re-buckets from data.
        if (el.firstChild) el.innerHTML = '';
        this._rendered[key] = { empty: true, ids: [], sigs: {} };
        return;
      }
      var col = this.columns.find((c) => c.key === key);
      if (!col) return;
      var list = this._board[key] || [];
      var prev = this._rendered[key];
      if (!list.length) {
        const loading = key === 'archived' && this.ticketsRefreshing && this.secondaryArchivedCount(this.sourceFilter) > 0;
        const filtering = !this.filterQueryEmpty(this.boardQuery());
        if (dirty || !prev || !prev.empty || prev.loading !== loading || prev.filtering !== filtering) {
          el.innerHTML = this._emptyStateHTML(col, loading, filtering);
        }
        this._rendered[key] = { empty: true, ids: [], sigs: {}, loading, filtering };
        return;
      }
      // Null-prototype so a ticket id like "constructor" cannot read a stale
      // signature off Object.prototype.
      var sigs = Object.create(null);
      var ids = [];
      for (var i = 0; i < list.length; i++) {
        ids.push(this.ticketKey(list[i]));
        sigs[this.ticketKey(list[i])] = this._cardSig(list[i], col);
      }
      const splits = this._sectionSplits(list, col);
      const labels = splits.map(s => s.html).join('');
      if (!dirty && prev && !prev.empty && prev.labels === labels && this._sameCards(prev, ids, sigs)) return;
      this._patchColumn(el, list, col, prev, sigs, splits);
      this._rendered[key] = { empty: false, ids, sigs, labels };
    },

    // True when the column renders the same cards, in the same order, with the
    // same content as the last render.
    _sameCards(prev, ids, sigs) {
      if (prev.ids.length !== ids.length) return false;
      for (var i = 0; i < ids.length; i++) {
        if (prev.ids[i] !== ids[i]) return false;
        if (prev.sigs[ids[i]] !== sigs[ids[i]]) return false;
      }
      return true;
    },

    _sectionSplits(list, col) {
      if (this.isMobile || !Object.hasOwn(COLUMN_SECTIONS, col.key)) return [];
      const counts = this.boardScoped ? this.scopedBoard?.columns?.[col.key]?.states : null;
      const splits = [];
      let index = 0;
      for (const section of sectionize(list, col.key, this)) {
        const count = counts?.[section.key] ?? section.tickets.length;
        splits.push({ index, html: sectionLabelHTML(section.label, count, x => this._escapeHtml(x)) });
        index += section.tickets.length;
      }
      return splits;
    },

    // Keyed reconcile by ticket id: drop the cards that left, rebuild the ones
    // whose signature changed, and move the rest into the new order. A column
    // with no previous card state (first render, expand, empty state) is built
    // in one innerHTML write, which is cheaper than inserting node by node.
    _patchColumn(el, list, col, prev, sigs, splits) {
      if (!prev || prev.empty) {
        var cards = list.map((t) => this._cardHTML(t, col));
        for (let k = splits.length - 1; k >= 0; k--) cards.splice(splits[k].index, 0, splits[k].html);
        el.innerHTML = cards.join('');
        return;
      }
      // Moving or replacing a card can blur it without moving it to another column.
      const active = document.activeElement;
      const focusedCard = active?.closest('.kt-card');
      const focusedKey = focusedCard?.parentElement === el ? focusedCard.dataset.ticketId : null;
      let focusTarget;
      var target = Object.create(null);
      list.forEach((t) => { target[this.ticketKey(t)] = true; });
      var existing = Object.create(null);
      // Remove section labels and any misplaced nodes before ordering the cards.
      Array.from(el.children).forEach(function (n) {
        var id = n.dataset && n.dataset.ticketId;
        if (!id || !target[id] || existing[id]) { n.remove(); return; }
        existing[id] = n;
      });
      for (var i = 0; i < list.length; i++) {
        var t = list[i];
        var key = this.ticketKey(t);
        var node = existing[key];
        if (!node) {
          node = this._cardNode(t, col);
        } else if (prev.sigs[key] !== sigs[key]) {
          var fresh = this._cardNode(t, col);
          el.replaceChild(fresh, node);
          node = fresh;
        }
        const keepFocus = key === focusedKey;
        const at = el.children[i];
        if (at !== node) {
          if (keepFocus && node === focusedCard) {
            // Moving a focused node with insertBefore blurs it. Move its siblings instead.
            const after = node.nextSibling;
            while (el.children[i] !== node) el.insertBefore(el.children[i], after);
          } else {
            el.insertBefore(node, at || null);
          }
        }
        if (keepFocus) {
          if (node === focusedCard) focusTarget = active;
          else {
            // A rebuilt card has no open menu. Return focus to its menu button.
            const control = ['.machine-tag', '.card-pr-link', '.card-epic', '.card-ask-reply'].find(selector => active.matches(selector))
              || (active.closest('.card-menu-btn, .card-menu') ? '.card-menu-btn' : null);
            focusTarget = (control && node.querySelector(control)) || node;
          }
        }
      }
      splits.forEach(({ index, html }, k) => el.insertBefore(this._nodeFromHTML(html), el.children[index + k]));
      if (focusTarget && document.activeElement === document.body) focusTarget.focus({ preventScroll: true });
    },

    // Render every current column. No-op until the column DOM exists (gated by
    // _boardInit, set in init's $nextTick).
    // only limits the pass to those column keys; a column a drag left dirty is
    // still patched.
    renderBoard(only) {
      if (!this._boardInit) return;
      if (this._dragging) { this._renderHeld = true; return; }
      // A render the drag held may have covered every column.
      if (this._renderHeld) only = null;
      this._renderHeld = false;
      this.columns.forEach((col) => {
        if (!only || only.has(col.key) || this._dirtyCols[col.key]) this.renderColumn(col.key);
      });
      this._dropStaleCardMenu();
      if (hoverTrigger && !hoverTrigger.isConnected) this.boardHover(null);
    },

    boardHover(trigger, fromRail = false) {
      if (trigger === hoverTrigger || (trigger && this._dragging)) return;
      hoverTrigger = trigger;
      this.boardHoveredEpic = fromRail ? '' : trigger?.dataset.epicId || '';
      const root = document.getElementById('board-cols');
      root?.toggleAttribute('data-hover-dim', !!trigger && fromRail);
      root?.querySelectorAll('.kt-card').forEach(card => {
        card.classList.toggle('is-hover-match', hoverMatch(trigger, card.dataset.epic, card.dataset.project));
      });
    },

    // The menu node lives inside its card, so a card the reconcile removed or
    // rebuilt took the menu with it. Forget the open menu in that case, or the
    // next kebab click would toggle a menu that is no longer in the document.
    // A card the reconcile left alone keeps its menu open.
    _dropStaleCardMenu() {
      if (openMenu ? !openMenu.menu.isConnected : this._openMenuId && !document.querySelector('#board-cols .card-menu')) this._closeCardMenu();
      else openMenu?.placement.schedule();
    },

    // Reset the render cache, render the cards, and bind the delegated handler
    // to the #board-cols that Alpine just mounted. Called once after the first
    // paint and again whenever the layout layer is rebuilt at the breakpoint,
    // because the previous board (and its listeners) went with the old layer.
    _mountBoard() {
      if (this._appDestroyed) return;
      this._closeCardMenu();
      this.boardHover(null);
      this._rendered = Object.create(null);
      this._dirtyCols = Object.create(null);
      this._dragging = false;
      this._boardInit = true;
      this.renderBoard();
      this._bindBoardEvents(document.getElementById('board-cols'));
    },

    // Switching layouts changes terminal input handling even if the host survives.
    _onBreakpointChange() {
      this.rememberDetailView(!this.isMobile);
      const hadDetailFocus = !!this.detailViewRoot(!this.isMobile)?.contains(document.activeElement);
      this.mobileBreakpointChanged();
      this._invalidateStageLogs();
      this._invalidateRawLog();
      this.closeAgentPicker(false);
      // The palette has no phone layout, so a window narrowed while it is open
      // would leave it floating over the phone board.
      if (this.isMobile && this.paletteOpen) this.closePalette();
      this.closeTerminal();
      this._destroyTerminal();
      this._activityLoadSeq++;
      this.activityLoading = false;
      this._stopActivityPoll();
      if (this.selectedTicket) {
        const mode = this.supportedDetailMode(this.detailMode(!this.isMobile));
        if (this.isMobile) this.detailTab = mode;
        else this.activeTab = mode === 'terminal' ? 'session' : mode;
      }
      this.$nextTick(() => {
        if (this._appDestroyed) return;
        this._mountBoard();
        this.syncDetailCoverage();
        this.restoreDetailScroll();
        if (hadDetailFocus && !this.interactionOwner?.()) {
          const root = this.detailViewRoot();
          const selected = root?.querySelector('button[aria-pressed="true"], button[aria-selected="true"]');
          const target = selected || root?.querySelector('button');
          target?.focus({ preventScroll: true });
        }
        if (this.terminalWanted()) this.openTerminal();
        else if (this.currentView === 'board' && this.isMobile && this.selectedTicket && this.detailTab === 'logs') this.mobileSwitchTab('logs');
        else if (this.currentView === 'board' && this.outputTab() === 'activity') {
          var run = this.activityStage === null ? this.activityTarget() : { stage: this.activityStage, run: this.activityRun };
          if (run) this.fetchActivity(run.stage, run.run);
        }
      });
    },

    async boardReply(ticket) {
      const question = this.questionIdentity(ticket);
      if (!question) return false;
      const epic = !this.isSecondary(ticket) && this.epicIsAgent(ticket);
      let navigation = this._navigationSeq;
      if (!this.sameTicket(epic ? this.selectedEpic : this.selectedTicket, ticket)) {
        navigation = ++this._navigationSeq;
        if (epic) await this.openEpic(ticket.id, navigation);
        else await this.selectTicket(ticket, navigation);
      }
      const subject = this.outputSubject();
      if (navigation !== this._navigationSeq || this._appDestroyed || this.isMobile || this.currentView !== 'board' ||
          !this.sameTicket(subject, ticket) || this.detailLoading) return false;
      if (this.questionIdentity(subject) !== question) {
        this.showToast('The question changed. Check the ticket before replying.');
        return false;
      }
      if (epic) this.epicSwitchTab('session');
      else this.switchTab('session');
      return true;
    },

    // One delegated click/keydown handler for the whole board: menu toggle, menu
    // action, card select. Bound on #board-cols, a descendant of .board-scroll,
    // so stopPropagation here pre-empts the board background's closeDetail
    // handler. Re-bound per mounted board; the document-level listeners live in
    // _bindGlobalEvents so they are registered once.
    _bindBoardEvents(root) {
      var self = this;
      removeBoardEvents?.();
      removeBoardEvents = null;
      if (!root) return;
      const click = function (e) {
        if (self.interactionOwner?.()) return;
        var item = e.target.closest('.card-menu-item');
        if (item) {
          e.stopPropagation();
          var mcard = item.closest('.kt-card');
          var mid = mcard && mcard.dataset.ticketId;
          const trigger = mcard?.querySelector('.card-menu-btn');
          self._closeCardMenu(true);
          if (!mid) return;
          var act = item.dataset.act;
          if (act === 'plugin') {
            const ticket = self.lifecycleResolve(mid);
            if (ticket) self.pluginOpenCommand(item.dataset.status, ticket, trigger);
          } else if (act === 'transfer') {
            return self.openMoveRun(self.lifecycleResolve(mid), { origin: trigger, fromBoard: true, destination: item.dataset.status });
          } else if (act === 'epic-overview') {
            self.openEpic(mid);
          } else {
            const actionKey = act + ':' + (item.dataset.status || '');
            const command = mcard?._lifecycleCommands?.[actionKey];
            // Menu ownership was captured when it opened, not reconstructed
            // from a stale endpoint after SSE changed the ticket.
            if (command) {
              if (act === 'run' && ((self.isServer(self.ticketIdentity(mid)) && self.lifecycleCanQueueSaved(mid)) ||
                  self.transferChoices(self.lifecycleResolve(mid)).length)) {
                return self.openBoardRun(mid, command.expected, trigger);
              }
              const layer = act === 'archive' ? 'archive' : (act === 'init' || command.kind === 'start' || command.kind === 'retry' || command.status === 'todo') ? 'init' : null;
              if (layer && trigger && self.dispatchWithDialogOrigin) {
                self.dispatchWithDialogOrigin(layer, mid, trigger, () => self.dispatchLifecycle(mid, command));
              } else self.dispatchLifecycle(mid, command);
            }
          }
          return;
        }
        if (e.target.closest('.card-menu')) { e.stopPropagation(); return; }
        var btn = e.target.closest('.card-menu-btn');
        if (btn) {
          e.stopPropagation();
          const menuCard = btn.closest('.kt-card');
          const menuKey = menuCard?.dataset.ticketId;
          const menuTicket = self.lifecycleResolve(menuKey);
          if (menuTicket) {
            menuCard._lifecycleCommands = Object.fromEntries(self.ticketMoves(menuTicket).map(command =>
              [command.endpoint + ':' + (command.status || ''), command]));
            menuCard._lifecycleCommands['init:'] = self.lifecycleCommand(menuKey, 'start');
            menuCard._lifecycleCommands['archive:'] = self.lifecycleCommand(menuKey, 'archive');
          }
          self._toggleCardMenu(menuCard);
          return;
        }
        var machine = e.target.closest('.machine-tag');
        if (machine) {
          e.stopPropagation();
          self._closeCardMenu();
          self.boardFilterEdit('machine', machine.dataset.machine);
          return;
        }
        const breadcrumb = e.target.closest('.card-epic');
        if (breadcrumb || e.target.closest('.card-pr-link')) {
          e.stopPropagation();
          self._closeCardMenu();
          if (breadcrumb) self.openEpic(breadcrumb.dataset.epicId);
          return;
        }
        var card = e.target.closest('.kt-card');
        if (card) {
          e.stopPropagation();
          self._closeCardMenu();
          var t = self.allBoardTickets().find(x => self.ticketKey(x) === card.dataset.ticketId);
          if (t && e.target.closest('.card-ask-reply')) self.boardReply(t);
          else if (t) self.selectTicket(t);
          return;
        }
        // Click in the board gutter (not a card): close any menu and let the
        // event bubble to .board-scroll, which closes the detail panel.
        self._closeCardMenu();
      };
      const keydown = function (e) {
        if (self.interactionOwner?.()) return;
        var card = e.target.closest('.kt-card');
        if (card && !e.target.closest('button, a, .card-menu') && (e.key === 'Enter' || e.key === ' ' || e.key === 'Spacebar')) {
          e.preventDefault();
          e.stopPropagation();
          var t = self.allBoardTickets().find(x => self.ticketKey(x) === card.dataset.ticketId);
          if (t) self.selectTicket(t);
        } else if (e.key === 'Escape' && self._openMenuId) {
          e.preventDefault();
          e.stopPropagation();
          self._closeCardMenu(true);
        }
      };
      const epicPointer = function (e) {
        if (e.pointerType === 'touch') return;
        const breadcrumb = e.target.closest('.card-epic');
        if (!breadcrumb || breadcrumb.contains(e.relatedTarget)) return;
        if (e.type === 'pointerover') self.boardHover(breadcrumb);
        else if (hoverTrigger === breadcrumb) self.boardHover(null);
      };
      root.addEventListener('click', click);
      root.addEventListener('keydown', keydown);
      root.addEventListener('pointerover', epicPointer);
      root.addEventListener('pointerout', epicPointer);
      removeBoardEvents = () => {
        root.removeEventListener?.('click', click);
        root.removeEventListener?.('keydown', keydown);
        root.removeEventListener?.('pointerover', epicPointer);
        root.removeEventListener?.('pointerout', epicPointer);
      };
    },

    // Close the menu on clicks outside the board, and on a window-level Escape.
    // Bound to document, so this runs once from init and survives a board remount.
    _bindGlobalEvents() {
      var self = this;
      removeGlobalEvents?.();
      // Capture phase on window: xterm reads keys from a hidden textarea and
      // forwards them to the agent, so a bubble listener never sees this one.
      // stopPropagation keeps the "k" out of the agent's stdin.
      //
      // One chord per platform, never both: on macOS Ctrl+K is readline's
      // kill-to-end-of-line, and swallowing it would break editing the agent's
      // command line in the terminal tab.
      const chord = function (e) {
        if (!(self.isMac ? e.metaKey : e.ctrlKey) || e.isComposing || e.keyCode === 229) return;
        var key = (e.key || '').toLowerCase();
        // ⌘J toggles chat on the same terms as ⌘K opens the
        // palette, and from this one listener rather than a second: both have
        // to be swallowed before xterm forwards them.
        if (key !== 'k' && key !== 'j') return;
        if (self.isMobile) return;
        e.preventDefault();
        e.stopPropagation();
        // The New ticket dialog covers the assistant, so it would open out of sight.
        if (key === 'j' && self.currentView === 'new') return;
        const blocking = self.interactionOwner?.();
        if (blocking && !(key === 'k' && (blocking === 'palette' || blocking === 'workflow-inputs' && !self.ticketInputCurrentDraft()?.pending))) return;
        self.closeAgentPicker(false);
        if (key === 'k') self.togglePalette();
        else self.toggleAssistant();
      };
      const click = function (e) {
        if (!self._openMenuId) return;
        if (e.target.closest && e.target.closest('#board-cols')) return;
        self._closeCardMenu();
      };
      const keydown = function (e) {
        if (e.defaultPrevented || self.interactionOwner?.()) { self._keySeq = ''; return; }
        if (e.key === 'Escape' && self.boardFilterMenu) {
          e.preventDefault();
          e.stopPropagation();
          self.boardFilterCloseMenu(true);
          return;
        }
        if (e.key === 'Escape' && self._openMenuId) {
          e.preventDefault();
          e.stopPropagation();
          self._closeCardMenu(true);
          return;
        }
        self._handleKeySequence(e);
      };
      const intent = bindNavigationIntent(this);
      const visibility = () => {
        self.terminalVisibilityChanged?.();
        if (document.hidden) {
          intent.cancel();
          self._assistantLeaveReadView?.();
        } else self.assistantChatUpdated?.();
      };
      window.addEventListener('keydown', chord, true);
      document.addEventListener('visibilitychange', visibility);
      document.addEventListener('click', click);
      document.addEventListener('keydown', keydown);
      removeGlobalEvents = () => {
        intent.dispose();
        window.removeEventListener?.('keydown', chord, true);
        document.removeEventListener?.('visibilitychange', visibility);
        document.removeEventListener?.('click', click);
        document.removeEventListener?.('keydown', keydown);
      };
    },

    _disposeBoardEvents() {
      this._closeCardMenu();
      removeBoardEvents?.();
      removeGlobalEvents?.();
      removeBoardEvents = removeGlobalEvents = null;
    },

    // Pressing "c" then "t" within KEY_SEQ_MS cycles the saved theme preference.
    // A key that starts no sequence, or arrives too late, resets the
    // buffer, so a stray "c" never leaves the next keystroke armed.
    _handleKeySequence(e) {
      if (e.ctrlKey || e.metaKey || e.altKey || this._isTypingTarget(e.target)) {
        this._keySeq = '';
        return;
      }
      var key = (e.key || '').toLowerCase();
      var now = Date.now();
      if (key === 'f' && !e.isComposing && !this.isMobile && !this.loading &&
          this.currentView === 'board' && !this.selectedTicket && !this.selectedEpic) {
        this._keySeq = '';
        e.preventDefault();
        if (!e.repeat) this.boardFilterToggleBar();
        return;
      }
      if (key === '/' && !['settings', 'new'].includes(this.currentView) && !this.isMobile) {
        var filter = document.getElementById('board-filter');
        if (filter?.getClientRects().length) { this._keySeq = ''; e.preventDefault(); filter.focus(); filter.select(); return; }
      }
      // "/" focuses the settings search. It lives here rather than in
      // settings.js because this is the one document-level keydown that
      // already respects _isTypingTarget, and merge() rejects a second owner
      // for a key two mixins define.
      if (key === '/' && this.currentView === 'settings') {
        this._keySeq = '';
        var search = ['settings-search', 'settings-search-compact']
          .map(id => document.getElementById(id))
          .find(input => input && (!input.getClientRects || input.getClientRects().length > 0));
        if (search) { e.preventDefault(); search.focus(); return; }
      }
      if (this._keySeq && now - this._keySeqAt > KEY_SEQ_MS) this._keySeq = '';
      if (this._keySeq === 'c' && key === 't') {
        this._keySeq = '';
        e.preventDefault();
        this.toggleTheme();
        return;
      }
      this._keySeq = key === 'c' ? 'c' : '';
      this._keySeqAt = now;
    },

    // True when the event target takes text input, so a bare shortcut key must
    // not swallow it. Includes the terminal: xterm reads keys from a hidden
    // textarea, and every keystroke there belongs to the agent.
    _isTypingTarget(el) {
      if (!el || !el.tagName) return false;
      var tag = el.tagName.toLowerCase();
      return tag === 'input' || tag === 'textarea' || tag === 'select' || el.isContentEditable === true;
    },

    // Build the clicked card's menu next to its kebab button. Closing the
    // previous menu removes its nodes, so at most one .card-menu exists.
    _toggleCardMenu(cardEl) {
      if (!cardEl) return;
      var id = cardEl.dataset.ticketId;
      if (this._openMenuId === id) { this._closeCardMenu(); return; }
      this._closeCardMenu();
      var ticket = this.lifecycleResolve(id);
      if (!ticket) return;
      var btn = cardEl.querySelector('.card-menu-btn');
      if (!btn) return;
      var menu = this._nodeFromHTML(this._cardMenuHTML(ticket));
      if (!menu) return;
      (btn.parentElement || cardEl).appendChild(menu);
      cardEl.classList.add('menu-open');
      btn.setAttribute('aria-expanded', 'true');
      this._openMenuId = id;
      openMenu = { card: cardEl, menu, btn, placement: ownCardMenuPlacement(cardEl, btn, menu) };
      if (cardEl.dataset.server !== undefined && !this.ownerConfig(ticket)) void this._loadCardStatuses(ticket, menu);
    },

    async _loadCardStatuses(ticket, menu) {
      const expected = this._lifecycleState(ticket);
      try { await this.loadOwnerConfig(ticket); }
      catch (_) { return; }
      // Keep the original buttons and their captured commands while the server returns its custom statuses.
      if (openMenu?.menu !== menu || expected !== this._lifecycleState(this.lifecycleResolve(ticket))) return;
      const commands = openMenu.card._lifecycleCommands;
      if (!commands) return;
      for (const command of this.lifecycleDestinations(ticket)) {
        const key = 'move:' + command.status;
        if (commands[key]) continue;
        commands[key] = command;
        menu.appendChild(this._nodeFromHTML(this._cardMenuItem('move', command.statusLabel, command.status)));
      }
      openMenu.placement.schedule();
    },

    _closeCardMenu(restore = false) {
      this._openMenuId = null;
      if (!openMenu) return;
      const { card, btn, menu, placement } = openMenu;
      openMenu = null;
      placement.dispose();
      menu.remove();
      card.classList.remove('menu-open');
      btn.setAttribute('aria-expanded', 'false');
      if (restore) this.restoreUiFocus?.(btn);
    },

    // Move the .is-selected highlight without re-rendering a column.
    _markSelectedCard() {
      if (this._dragging) { this._renderHeld = true; return; }
      var sel = this.ticketKey(this.selectedTicket || this.selectedEpic) || null;
      document.querySelectorAll('#board-cols .kt-card').forEach(function (el) {
        el.classList.toggle('is-selected', el.dataset.ticketId === sel);
      });
    },

    // Patch the running-duration / age text on the 30s tick, in place, so the
    // clock doesn't trigger a full board re-render.
    _updateCardTimers() {
      if (this._dragging) return;
      var self = this;
      document.querySelectorAll('#board-cols [data-since]').forEach(function (el) {
        el.textContent = self.formatDuration({ started_at: el.dataset.since });
      });
      document.querySelectorAll('#board-cols [data-ago]').forEach(function (el) {
        el.textContent = self.timeAgo(el.dataset.ago);
      });
      document.querySelectorAll('#board-cols [data-finished]').forEach(function (el) {
        el.textContent = self.timeAgo(el.dataset.finished);
      });
      if (this.isMobile) return;
      const reviews = new Map(this.boardTickets('human_review').map(t => [this.ticketKey(t), t]));
      if (!reviews.size) return;
      let staleDelta = 0;
      document.querySelectorAll('#board-cols .kt-card[data-state="review"], #board-cols .kt-card[data-state="stale"]').forEach(card => {
        const ticket = reviews.get(card.dataset.ticketId);
        if (!ticket) return;
        const stale = isStaleReview(ticket, this);
        if (stale === (card.dataset.state === 'stale')) return;
        const state = this.cardState(ticket, { key: 'human_review' });
        card.dataset.state = state.key;
        card.querySelector('.kt-state').innerHTML = statePillHTML(state, x => this._escapeHtml(x));
        card.querySelector('.kt-state-time')?.classList.toggle('is-tinted', state.timeTinted);
        card.setAttribute('aria-label', cardLabel(ticket, state, this.epicIsAgent(ticket)));
        // A query between ticks may already include the newly stale review.
        if (ticket._boardStale || (stale && this.ticketsLastLoaded &&
            isStaleReview(ticket, { now: this.ticketsLastLoaded, reviewFinishedAt: this.reviewFinishedAt }))) return;
        staleDelta += stale ? 1 : -1;
      });
      // Keep the server totals for unloaded pages. Only move reviews that crossed
      // the threshold since the last tick, until the next query replaces the counts.
      const counts = this.boardScoped && this.scopedBoard?.columns?.human_review?.states;
      if (counts && staleDelta) {
        const delta = Math.min(counts.review || 0, Math.max(-(counts.stale || 0), staleDelta));
        counts.stale = (counts.stale || 0) + delta;
        counts.review = (counts.review || 0) - delta;
      }
    },

    boardSortableOwner(key) {
      return resourceOwner(function (alive) {
        var self = this, el = this.$el;
        var dispose = this.initSortable(el);
        // The expanded list and rail are separate Alpine loops. Let both
        // settle before reconciling the new owner of this id.
        this.$nextTick(() => {
          if (!alive() || document.getElementById('col-' + key) !== el) return;
          delete self._rendered[key];
          if (self._dragging) { self._renderHeld = true; return; }
          self.renderColumn(key);
          self._dropStaleCardMenu();
        });
        return dispose;
      });
    },

    boardOverflowOwner(axis) {
      var owner = resourceOwner(function (alive) {
        var self = this;
        // Query the DOM: the nested Sortable is itself x-data, so its x-ref
        // belongs to that child scope (and has not initialized yet anyway).
        var list = axis === 'x' ? this.$el : this.$el.querySelector('[x-ref="colList"]');
        var frame = null;
        function check() {
          if (!alive()) return;
          if (axis === 'x') self.hasOverflowRight = list.scrollWidth - list.scrollLeft - list.clientWidth > 4;
          else self.overflowBottom = list.scrollHeight - list.scrollTop - list.clientHeight > 4;
        }
        function schedule() {
          if (!alive() || frame !== null) return;
          frame = requestAnimationFrame(() => { frame = null; check(); });
        }
        list.addEventListener('scroll', schedule, { passive: true });
        window.addEventListener('resize', schedule);
        var mo = new MutationObserver(schedule);
        mo.observe(list, { childList: true, subtree: axis === 'x' });
        var ro = new ResizeObserver(schedule);
        ro.observe(list);
        schedule();
        return function () {
          list.removeEventListener('scroll', schedule);
          window.removeEventListener('resize', schedule);
          mo.disconnect();
          ro.disconnect();
          if (frame !== null) cancelAnimationFrame(frame);
          frame = null;
        };
      });
      owner.hasOverflowRight = false;
      owner.overflowBottom = false;
      return owner;
    },

    initSortable(el) {
      if (this.isMobile) return;
      var self = this;
      // Mark the column wrapper that currently holds the dragged card so it
      // lights up with the column's own tint. Cleared on drag end.
      function setDropTarget(listEl) {
        document.querySelectorAll('.kanban-col.is-drop-target').forEach(function(c) {
          c.classList.remove('is-drop-target');
        });
        if (!listEl) return;
        var wrapper = listEl.closest('.kanban-col');
        if (wrapper) wrapper.classList.add('is-drop-target');
      }
      function clearDropTarget() {
        document.querySelectorAll('.kanban-col.is-drop-target').forEach(function(c) {
          c.classList.remove('is-drop-target');
        });
      }
      // Turn the FLIP animation off for anything but a short column: Sortable
      // measures and then transitions every card in a list it animates, on each
      // drag move, which is the drag stutter on a big board. A list animates its
      // own cards from its own instance option, so the column being dragged
      // *into* decides this as much as the one dragged from — set it on every
      // column at drag start rather than on the source alone.
      //
      // The cutoff is where the measurement put it. Dragging into a column on a
      // CPU throttled 4x, p90 of one drag move: 29ms at 30 cards, 59ms at 60,
      // 106ms at 90, 175ms at 150 — against a flat 14-16ms with the animation
      // off, at every size. A shorter duration does not help; the cost is the
      // per-card measuring, not the transition.
      var ANIM_THRESHOLD = 25;
      function tuneAnimations() {
        document.querySelectorAll('#board-cols [data-drop-status]').forEach(function (list) {
          var s = Sortable.get(list);
          if (s) s.option('animation', list.children.length > ANIM_THRESHOLD ? 0 : 150);
        });
      }
      let ownerRead;
      function dragStatuses(ticket) {
        return self._lifecycleMoveStatuses(ticket, { allowReviewDialog: true });
      }
      function serverOnlyDrop(status) {
        return self._columnForStatus(status)?.serverOnly;
      }
      return mountSortableResource(el, {
        group: { name: 'kanban', put: (to, _from, card) => {
          const status = to.el.dataset.dropStatus;
          if (!status) return false;
          const workflowDrops = card?._workflowDragStatuses;
          if (card?.dataset.server !== undefined) return !!workflowDrops?.includes(status);
          const sourceDrops = card?.dataset.sourceDrops;
          return !serverOnlyDrop(status) && (sourceDrops === undefined || sourceDrops.split(' ').includes(status)) &&
            (workflowDrops === undefined || workflowDrops.includes(status));
        } },
        animation: 150,
        ghostClass: 'sortable-ghost',
        dragClass: 'sortable-drag',
        filter(event, card) {
          const target = event.composedPath?.()[0] || event.target;
          return !!target?.closest?.('.empty-state, .col-divider, [data-no-drag], .card-menu-btn, .card-menu, .card-pr-link, .card-epic, .card-ask-reply') ||
            !!self.lifecycleBusy?.(card?.dataset.ticketId);
        },
        preventOnFilter: false,
        onStart: function(evt) {
          const ticket = self.lifecycleResolve?.(evt.item.dataset.ticketId);
          evt.item._lifecycleDragState = self._lifecycleState?.(ticket);
          const limited = ticket && (self.isServer(ticket) || (!self.isFolder(ticket) &&
            (ticket.graph_execution?.wait_authority || ticket.graph_execution?.at_end)));
          evt.item._workflowDragStatuses = limited ? dragStatuses(ticket) : undefined;
          ownerRead = null;
          if (self.isServer(ticket) && !self.ownerConfig(ticket) &&
              (self.configCache?.custom_statuses?.length || self.columns.some(col => col.serverOnly))) {
            const read = self.loadOwnerConfig(ticket).then(() => {
              if (self._dragging && ownerRead === read) evt.item._workflowDragStatuses = dragStatuses(ticket);
            }).catch(() => {});
            ownerRead = read;
          }
          tuneAnimations();
          // Sortable owns the card nodes until the drop: a reconcile that runs
          // in between can move or replace the node under the cursor. Updates
          // that arrive during the drag update the model; card reconciliation
          // is held until the drag ends or is cancelled.
          self._dragging = true;
          self.boardHover(null);
          setDropTarget(evt.from);
        },
        onChange: function(evt) { setDropTarget(evt.to); },
        onEnd: async function(evt) {
          self._dragging = false;
          clearDropTarget();
          // Everything the daemon reported while the drag held the board. Ahead
          // of the move below, so the optimistic status lands on fresh data.
          if (self._boardDirty) self.flushTicketUpdates();
          var ticketId = evt.item.dataset.ticketId;
          var fromDrop = evt.from.dataset.dropStatus;
          var toDrop = evt.to.dataset.dropStatus;
          const sourceCol = self.columns.find(c => 'col-' + c.key === evt.from.id);
          const sourceStatus = sourceCol?.statuses[0] || fromDrop;
          if (evt.item.dataset.sourceDrops !== undefined || evt.item.dataset.server !== undefined) {
            // Native drop can arrive before Sortable moves the ghost to the last column.
            const event = evt.originalEvent;
            const point = event?.changedTouches?.[0] || event;
            const target = event?.type === 'drop' ? event.target : event?.type?.endsWith('up') || event?.type === 'touchend'
              ? document.elementFromPoint(point.clientX, point.clientY) : null;
            const column = target?.closest('.kanban-col');
            const drop = column ? column.querySelector('[data-drop-status]')?.dataset.dropStatus : toDrop;
            self.invalidateColumnFor(sourceStatus);
            self.invalidateColumnFor(toDrop);
            self.renderBoard();
            if (!drop || fromDrop === drop) return;
            const expected = evt.item._lifecycleDragState;
            const server = evt.item.dataset.server !== undefined;
            if (!server && serverOnlyDrop(drop)) return;
            // A native drop can bypass Sortable's target check while the owner settings load.
            if (server && ownerRead && !evt.item._workflowDragStatuses?.includes(drop)) await ownerRead;
            const ticket = self.lifecycleResolve(ticketId);
            if (server && (self._appDestroyed || !self.isServer(ticket) || !dragStatuses(ticket).includes(drop))) return;
            if (server && drop === 'done' && ticket.status === 'human_review') {
              if (expected !== self._lifecycleState(ticket)) return;
              const navigation = ++self._navigationSeq;
              await self.selectTicket(ticket, navigation);
              if (navigation !== self._navigationSeq || !self.sameTicket(ticket, self.selectedTicket) || self.ticketDetailRefreshError) return;
              return self.openServerReview();
            }
            if (drop === 'todo') {
              const origin = [...evt.from.children].find(card => card.dataset.ticketId === ticketId);
              if (self.isServer(ticket)) return self.openBoardRun(ticketId, expected, origin, { fromDrop: true });
              if (self.isFolder(ticket)) return self.openMoveRun(ticket, { origin, fromBoard: true });
              return;
            }
            return self.moveTask(ticketId, drop, expected);
          }
          if (!toDrop || fromDrop === toDrop || !ticketId) {
            // A same-column drop can leave the card on the wrong side of the divider.
            if (fromDrop === toDrop || self._renderHeld) {
              self.invalidateColumnFor(sourceStatus);
              self.renderBoard();
            }
            return;
          }
          // Sortable moved the card node behind the reconcile's back, so what
          // the render cache says about both columns no longer matches the DOM.
          // Without marking them, a render that finds the same cards with the
          // same signatures returns early, and a moveTask that ends without a
          // status change (an uninitialized ticket opens the init modal
          // instead) would leave the card sitting in the column it was dropped
          // on.
          self.invalidateColumnFor(sourceStatus);
          self.invalidateColumnFor(toDrop);
          if (serverOnlyDrop(toDrop)) return self.renderBoard();
          if (toDrop === 'todo' && self.transferChoices?.(self.lifecycleResolve?.(ticketId)).length) {
            self.renderBoard();
            const origin = [...evt.from.children].find(card => card.dataset.ticketId === ticketId);
            return self.openBoardRun(ticketId, evt.item._lifecycleDragState, origin, { fromDrop: true });
          }
          // No manual DOM restore: moveTask sets the status optimistically and
          // recomputeBoard → renderBoard patches both columns from canonical
          // data, moving the node Sortable moved (and reverting on failure).
          if (evt.item._lifecycleDragState !== undefined) {
            self.moveTask(ticketId, toDrop, evt.item._lifecycleDragState);
          } else self.moveTask(ticketId, toDrop);
        }
      }, function () {
        self._dragging = false;
        self._renderHeld = false;
        clearDropTarget();
        // Both source and destination DOM may have moved; dirty every surviving
        // column, including replacements whose id matches the disposed list.
        self.columns.forEach((col) => { self._dirtyCols[col.key] = true; });
        if (self._boardDirty) self.flushTicketUpdates();
        self.renderBoard();
      });
    },

    // Recompute every column's filtered+sorted list in one pass and cache it by
    // column key. Called imperatively at the few mutation points (load, batched
    // SSE flush, delete, debounced search) so the filter+sort runs once per
    // logical change rather than on every reactive template read.
    recomputeBoard() {
      if (this.boardScoped) {
        this._deriveColumns();
        this._renderScopedColumns();
        this.invalidateBoardQuery();
        return;
      }
      var cols = this._deriveColumns();
      // Parsed once for the whole pass rather than per ticket.
      const query = this.prepareFilterQuery(this.boardQuery());
      const filtering = !this.filterQueryEmpty(query);
      const columnTotals = Object.create(null);
      // status -> column key. Each status maps to exactly one column.
      var colOf = Object.create(null);
      var board = Object.create(null);
      cols.forEach(col => {
        board[col.key] = [];
        col.statuses.forEach(s => { colOf[s] = col.key; });
      });
      // Global kontora tallies for the favicon/running pill, computed ignoring
      // the search filter so they reflect all tickets.
      // needsInput is camelCase on purpose: the loop below writes any key a
      // ticket's status names, and "waiting" is a legal status.
      var counts = { in_progress: 0, paused: 0, todo: 0, done: 0, needsInput: 0 };
      // Remote runs do not use local agent slots.
      var localRunning = 0;
      var running = Object.create(null);
      var machineCounts = Object.assign(Object.create(null), this.secondaryArchivedCounts);
      // Passive status rollups are not processes and stay sidebar-only.
      // Agent-backed epics join the board and process tallies once, just like
      // workers; collecting them for the rail must not count them again.
      var epics = [];
      var needsInputCount = 0;
      var globalNeedsInputCount = 0;
      var total = 0;
      var entries = this.allBoardTickets();
      for (var i = 0; i < entries.length; i++) {
        var t = entries[i];
        if (!this.isSecondary(t) && t.kind === 'epic') {
          epics.push(t);
          if (!this.epicIsAgent(t)) continue;
        }
        const offline = this.serverOffline(t);
        if (!this.isFolder(t) && !offline && t.kontora) {
          if (this.executionActive(t)) {
            counts.in_progress++;
            if (!this.isSecondary(t)) {
              localRunning++;
              if (t.agent) running[t.agent] = (running[t.agent] || 0) + 1;
            }
          } else if (t.status !== 'in_progress' && counts[t.status] !== undefined) counts[t.status]++;
          if (t.waiting_for_input) counts.needsInput++;
        }
        var needsInput = this.needsLiveInput(t);
        if (needsInput) globalNeedsInputCount++;
        var key = colOf[t.status];
        if (key === undefined) continue;            // no column -> not rendered
        var source = this.isSecondary(t) ? t.source : 'primary';
        if (!offline) machineCounts[source] = (machineCounts[source] || 0) + 1;
        if (this.sourceFilter && source !== this.sourceFilter) continue;
        if (!offline) columnTotals[key] = (columnTotals[key] || 0) + 1;
        if (filtering && !this.ticketMatchesQuery(t, query)) continue;
        if (needsInput) needsInputCount++;
        if (this.isMobile && this.needsInputOnly && !needsInput) continue;
        if (!offline) total++;
        board[key].push(t);
      }
      cols.forEach(col => {
        const list = board[col.key];
        this._sortColumn(list, col.statuses, !this.isMobile);
        if (this.isMobile && col.key === 'done') list.sort((a, b) => mobileMergeRank(a) - mobileMergeRank(b));
      });
      this._board = board;
      this._boardColumnTotals = columnTotals;
      this.mobileBoardChanged();
      this._boardTotal = total;
      this.needsInputCount = needsInputCount;
      this.globalNeedsInputCount = globalNeedsInputCount;
      this._statusCounts = counts;
      this._agentRunning = running;
      this._machineCounts = machineCounts;
      this.runningAgents = localRunning;
      // Before renderBoard: _cardHTML reads the roll-up for a child's spine.
      this._epicRecompute(epics);
      this.epicRefreshSelected();
      if (this.paletteOpen && !this.paletteScope) this.recomputePalette();
      // Repaint the imperatively rendered cards from the fresh board data. Guarded
      // until the first post-load render (init's $nextTick) so calls during the
      // initial fetch, before the column DOM exists, are no-ops.
      this.renderBoard();
    },

    expandedColumns() { return this.columns.filter(c => !this.isCollapsed(c.key)); },

    collapsedColumns() { return this.columns.filter(c => this.isCollapsed(c.key)); },

    railSwatch(col) { return col.tint ? 'hsl(' + col.tint + ')' : (col.swatch || 'rgb(var(--surface-700))'); },

    colNote(key) {
      if (key === 'done') {
        const count = this.boardScoped ? this.scopedBoard?.columns?.[key]?.unmerged :
          this.boardTickets(key).filter(t => t.merge_state === 'unmerged').length;
        return count ? count + ' unmerged' : '';
      }
      if (key !== 'human_review') return '';
      if (this.boardScoped) {
        const oldest = this.scopedBoard?.columns?.[key]?.oldest;
        const ago = oldest ? this.timeAgo(Date.parse(oldest)) : '';
        return ago && ago !== 'just now' ? 'oldest ' + ago : '';
      }
      var oldest = Infinity;
      for (const ticket of this.boardTickets(key)) {
        const at = Date.parse(this.reviewFinishedAt(ticket));
        if (at < oldest) oldest = at;
      }
      var ago = oldest === Infinity ? '' : this.timeAgo(oldest);
      return ago && ago !== 'just now' ? 'oldest ' + ago : '';
    },

    colNeedsInput(key) {
      if (key !== 'in_progress') return 0;
      if (this.boardScoped) return this.scopedBoard?.needs_input || 0;
      return this.boardTickets(key).filter(t => this.needsLiveInput(t)).length;
    },

    colCount(key) {
      if (this.boardScoped) return this.scopedBoard?.columns?.[key]?.total || 0;
      const loaded = this.liveTicketCount(this.boardTickets(key));
      if (key !== 'archived' || (this.isMobile && this.needsInputOnly) || !this.filterQueryEmpty(this.boardQuery())) return loaded;
      return loaded + this.secondaryArchivedCount(this.sourceFilter);
    },
    railCount(key) {
      if (this.boardScoped) return this.scopedBoard?.columns?.[key]?.unfiltered || 0;
      return (this._boardColumnTotals[key] || 0) + (key === 'archived' ? this.secondaryArchivedCount(this.sourceFilter) : 0);
    },
    boardTickets(key) {
      return this._board[key] || [];
    },

    // Re-filter on the next frame rather than after a fixed delay. Filtering
    // and reconciling the board costs a few milliseconds, so it fits in the
    // frame the keystroke already paints; the 150ms timer this replaces put
    // that much lag between a typed character and the board reacting to it.
    // Coalescing on the frame still collapses a fast burst of keystrokes into
    // one pass.
    debounceRecomputeBoard() {
      if (this.boardScoped) return this.scopedBoardQueryChanged();
      if (this._searchRaf !== null) return;
      this._searchRaf = requestAnimationFrame(() => {
        this._searchRaf = null;
        this.recomputeBoard();
      });
    },

    filteredTicketCount() {
      return this._boardTotal;
    },

    toggleNeedsInput() {
      this.needsInputOnly = !this.needsInputOnly;
      this.recomputeBoard();
    },

    clearSearch() {
      this.searchQuery = '';
      this.boardFilterWriteURL();
    },
  };
}
