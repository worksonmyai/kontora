import { compareScopedBoardGroups } from './board_query.js';

const reviewColumn = 'human_review';
const queuePageSize = 50;
const loadError = 'Could not load the current ticket.';
const changedError = 'The ticket changed. Refresh and inspect the outcome before marking it done.';
const viewKey = view => JSON.stringify([view.plugin, view.id]);
const primaryID = id => typeof id === 'string' && !!id && !id.includes('/');

function snapshotIDs(data, grouped) {
  const ids = data?.review_ids;
  if (!Array.isArray(ids) || !ids.every(primaryID)) {
    throw new Error('Could not read the Human review column.');
  }
  if (!grouped || !ids.length) return ids;

  // The board uses the browser's locale for project names. Keep the order of
  // the rows within each group when that differs from the server's order.
  let offset = 0;
  const groups = [];
  for (const { key, order, count } of data.groups || []) {
    if (!key || !Number.isFinite(order) || !Number.isInteger(count) || count < 1 || offset + count > ids.length) {
      throw new Error('Could not read the Human review groups.');
    }
    groups.push({ key, order, ids: ids.slice(offset, offset + count) });
    offset += count;
  }
  if (offset !== ids.length) throw new Error('Could not read the Human review groups.');
  return groups.sort(compareScopedBoardGroups).flatMap(group => group.ids);
}

async function pagedReviewIDs(app, query, controller, active) {
  const grouped = query.view === 'phone-column';
  for (let attempt = 1; ; attempt++) {
    // Use one cursor chain for the whole column so a group change invalidates the snapshot.
    const buckets = new Map(grouped ? [] : [['', []]]);
    let cursor;
    try {
      do {
        const data = await app.readBoardQuery({ ...query,
          windows: [{ column: reviewColumn, limit: queuePageSize, continue: cursor }] }, controller, active);
        if (!active()) return;
        const page = data.windows?.[0];
        if (page?.column !== reviewColumn || page.group || !Array.isArray(page.tickets) || (cursor && cursor === page.continue)) {
          throw new Error('Could not read the Human review column.');
        }
        if (grouped && !cursor) {
          for (const { key } of [...(data.groups || [])].sort(compareScopedBoardGroups)) buckets.set(key, []);
        }
        for (const [i, ticket] of page.tickets.entries()) {
          if (ticket.status !== reviewColumn || app.isSecondary(ticket)) continue;
          if (!primaryID(ticket.id)) throw new Error('Could not read the Human review column.');
          const group = grouped ? page.ticket_groups?.[i] : '';
          const bucket = buckets.get(group);
          if (!bucket) throw new Error('Could not read the Human review groups.');
          bucket.push(ticket.id);
        }
        cursor = page.continue;
      } while (cursor);
      return [...buckets.values()].flat();
    } catch (error) {
      if (error.status !== 409) throw error;
      if (!active()) return;
      if (attempt === 3) throw new Error('The Human review column changed while loading. Try again.');
    }
  }
}

function validOutcome(app, ticket, id) {
  return ticket?.id === id && !app.isSecondary(ticket) && typeof ticket.status === 'string' && !!ticket.status &&
    typeof ticket.can_control === 'boolean' && (ticket.final_summary == null || typeof ticket.final_summary === 'string') &&
    (ticket.review_revision == null || typeof ticket.review_revision === 'string');
}

function outcome(ticket) {
  return ticket?.status === reviewColumn && ticket.final_summary?.trim() ? ticket.final_summary : '';
}

// A reconnect can miss changes even when no event touched this ticket.
function watchTicket(app) {
  const touched = app._beginSnapshot();
  const stream = app._eventSource;
  const connected = app.daemonConnected;
  const revision = app.configCache?.revision;
  return {
    fresh: id => !touched.has(id) && stream === app._eventSource && connected === app.daemonConnected &&
      revision === app.configCache?.revision,
    end: () => app._endSnapshot(touched),
  };
}

export function kontoraReviewQueue() {
  let session;
  let read;
  const current = (app, owner) => session === owner && app.reviewQueueOpen && !app._appDestroyed && !app.needsAuth &&
    owner.navigation === app._navigationSeq && app.currentView === 'board' && owner.mobile === app.isMobile &&
    (!owner.mobile || app.mobileColumnKey === reviewColumn) &&
    (owner.key ? app.reviewQueueViews().some(view => viewKey(view) === owner.key) : app.reviewQueueViews().length > 0);

  return {
    reviewQueueOpen: false,
    reviewQueuePhase: '',
    reviewQueueKey: '',
    reviewQueueIndex: 0,
    reviewQueueCount: 0,
    reviewQueueTicket: null,
    reviewQueueError: '',

    reviewQueueViews() {
      return (this.configCache?.web_views || []).filter(view => view.kind === 'human_review_queue');
    },

    reviewQueueLauncherLabel() {
      const views = this.reviewQueueViews();
      return views.length === 1 ? views[0].label : 'Review views';
    },

    reviewQueueTitle() {
      return this.reviewQueueViews().find(view => viewKey(view) === this.reviewQueueKey)?.label || 'Review views';
    },

    reviewQueueSync() {
      if (!this.reviewQueueOpen || !session) return;
      if (!current(this, session)) this.closeReviewQueue();
    },

    openReviewQueue(trigger) {
      const plan = this.scopedBoardPlan();
      const views = this.reviewQueueViews();
      if (!plan || !views.length || this.reviewQueueOpen || this.needsAuth ||
          (this.isMobile && (plan.query.view !== 'phone-column' || plan.query.column !== reviewColumn))) return;
      session = { query: plan.query, navigation: this._navigationSeq, mobile: this.isMobile, ids: [], key: '' };
      this.rememberDialogTrigger('review-queue', trigger);
      this.reviewQueuePhase = 'choose';
      this.reviewQueueOpen = true;
      if (views.length === 1) return this.reviewQueueChoose(views[0]);
    },

    closeReviewQueue() {
      session = null;
      read?.abort(new Error('Review queue closed'));
      read = null;
      this.reviewQueueOpen = false;
      this.reviewQueuePhase = '';
      this.reviewQueueKey = '';
      this.reviewQueueIndex = 0;
      this.reviewQueueCount = 0;
      this.reviewQueueTicket = null;
      this.reviewQueueError = '';
    },

    async reviewQueueChoose(view) {
      const owner = session;
      if (!owner || !current(this, owner) || this.reviewQueuePhase !== 'choose') return;
      owner.key = viewKey(view);
      this.reviewQueueKey = owner.key;
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      return this.reviewQueueLoad();
    },

    async reviewQueueLoad() {
      const owner = session;
      if (!owner?.key || !current(this, owner) || !['choose', 'list-error'].includes(this.reviewQueuePhase)) return;
      const controller = read = new AbortController();
      const active = () => current(this, owner) && read === controller;
      this.reviewQueuePhase = 'loading-list';
      this.reviewQueueError = '';
      const watch = watchTicket(this);
      try {
        const data = await this.readBoardQuery({ ...owner.query, projection: 'review_ids', windows: [] }, controller, active);
        if (!active()) return;
        const ids = data?.paged === true ? await pagedReviewIDs(this, owner.query, controller, active)
          : snapshotIDs(data, owner.query.view === 'phone-column');
        if (!active()) return;
        owner.ids = [...new Set(ids)];
        this.reviewQueueCount = owner.ids.length;
        const first = owner.ids[0];
        // Phone group order can put a different ticket first. Never save the server's outcome for a later Skip.
        const useFirst = first && !data.paged && first === data.review_ids[0] && watch.fresh(first) &&
          validOutcome(this, data.first_outcome, first);
        return this._reviewQueueInspect(owner, { first: useFirst ? data.first_outcome : null });
      } catch (error) {
        if (active()) {
          this.reviewQueuePhase = 'list-error';
          this.reviewQueueError = error.message;
        }
      } finally {
        watch.end();
        if (read === controller) read = null;
      }
    },

    reviewQueueOutcome() {
      return outcome(this.reviewQueueTicket);
    },

    reviewQueueRenderOutcome(el) {
      const outcome = this.reviewQueueOutcome();
      const html = this.renderMarkdown(outcome);
      if (html) el.innerHTML = html;
      if (!html || !el.childNodes.length) el.textContent = outcome;
    },

    reviewQueueCanComplete() {
      const ticket = this.reviewQueueTicket;
      return this.reviewQueuePhase === 'ready' && !!outcome(ticket) && !!ticket.review_revision &&
        this.ticketCanControl(ticket) && !this.lifecycleBusy(ticket) && !this.lifecycleNeedsReconciliation(ticket);
    },

    reviewQueueCanRefresh() {
      if (!['ready', 'refresh'].includes(this.reviewQueuePhase)) return false;
      const id = session?.ids[this.reviewQueueIndex];
      return !!id && !this.lifecycleBusy(id) &&
        (this.reviewQueuePhase === 'refresh' || this.lifecycleNeedsReconciliation(id));
    },

    reviewQueueErrorMessage() {
      return this.reviewQueueError || (this.reviewQueuePhase === 'ready' && this.reviewQueueCanRefresh()
        ? 'A request for this ticket is still unconfirmed. Refresh outcome before trying again.' : '');
    },

    async _reviewQueueInspect(owner, { first = null, retryStale = false } = {}) {
      const id = owner.ids[this.reviewQueueIndex];
      this.reviewQueueTicket = first;
      this.reviewQueueError = '';
      if (!id) {
        this.reviewQueuePhase = 'finished';
        return;
      }
      if (first) {
        this.reviewQueuePhase = 'ready';
        return;
      }
      this.reviewQueuePhase = 'loading-ticket';
      const controller = read = new AbortController();
      const active = () => current(this, owner) && read === controller;
      const watch = watchTicket(this);
      try {
        const url = this.ticketURL(id, '/review-outcome');
        const ticket = await this.ticketRead(signal => this.readTicketJSON(url, signal, loadError, active,
          { cache: 'no-store' }), controller);
        if (!active()) return;
        if (!watch.fresh(id)) {
          if (retryStale) return this._reviewQueueInspect(owner);
          throw new Error(changedError);
        }
        if (!validOutcome(this, ticket, id)) throw new Error(loadError);
        this.reviewQueueTicket = ticket;
        this.reviewQueuePhase = 'ready';
      } catch (error) {
        if (!active()) return;
        const missing = error.status === 404 && watch.fresh(id);
        this.reviewQueuePhase = missing ? 'ready' : 'refresh';
        this.reviewQueueError = missing ? 'This ticket is no longer available.' : error.message;
      } finally {
        watch.end();
        if (read === controller) read = null;
      }
    },

    _reviewQueueAdvance(owner) {
      if (!current(this, owner)) return;
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      if (this.$refs?.reviewQueueScroll) this.$refs.reviewQueueScroll.scrollTop = 0;
      this.reviewQueueIndex++;
      return this._reviewQueueInspect(owner);
    },

    reviewQueueSkip() {
      if (session && ['ready', 'refresh'].includes(this.reviewQueuePhase)) return this._reviewQueueAdvance(session);
    },

    reviewQueueOpenTicket() {
      if (!session || !current(this, session) || !this.reviewQueueTicket || this.reviewQueuePhase === 'writing') return;
      const ticket = this.reviewQueueTicket;
      this.closeReviewQueue();
      return this.navigateDestination({ view: ticket.status === 'archived' ? 'archive' : 'board', ticketId: ticket.id });
    },

    reviewQueueRecheck() {
      const owner = session;
      if (!owner || !current(this, owner)) return;
      const id = owner.ids[this.reviewQueueIndex];
      // A refused or unconfirmed completion requires an explicit Refresh outcome.
      const failedRead = this.reviewQueuePhase === 'refresh' && !this.reviewQueueTicket;
      if (!id || (this.reviewQueuePhase !== 'ready' && !failedRead) ||
          this.lifecycleBusy(id) || this.lifecycleNeedsReconciliation(id)) return;
      return this._reviewQueueInspect(owner, { retryStale: true });
    },

    async reviewQueueRefresh() {
      const owner = session;
      if (!owner || !current(this, owner) || !this.reviewQueueCanRefresh()) return;
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      const id = owner.ids[this.reviewQueueIndex];
      if (this.lifecycleNeedsReconciliation(id)) {
        this.reviewQueuePhase = 'loading-ticket';
        const resolution = await this.lifecycleReconcile(id);
        if (!current(this, owner)) return;
        if (resolution === 'confirmed') return this._reviewQueueAdvance(owner);
        if (resolution === 'refresh-required') {
          this.reviewQueuePhase = 'refresh';
          this.reviewQueueError = 'Could not verify the last request. Refresh outcome before trying again.';
          return;
        }
      }
      return this._reviewQueueInspect(owner);
    },

    async reviewQueueComplete() {
      const owner = session;
      if (!owner || !current(this, owner) || !this.reviewQueueCanComplete()) return;
      const ticket = this.reviewQueueTicket;
      const owned = () => current(this, owner);
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      this.reviewQueuePhase = 'writing';
      const result = await this.dispatchLifecycle(ticket, {
        id: 'review-complete', body: { review_revision: ticket.review_revision },
      }, { isOwner: owned, reviewedTicket: ticket });
      if (!owned()) return;
      if (result.outcome === 'success' || result.resolution === 'confirmed') return this._reviewQueueAdvance(owner);
      this.reviewQueuePhase = 'refresh';
      this.reviewQueueError = result.outcome === 'conflict' ? changedError
        : ['uncertain', 'blocked'].includes(result.outcome) ? 'Completion is unconfirmed. Refresh the ticket before trying again.'
        : result.error || 'Could not mark the ticket done.';
    },
  };
}
