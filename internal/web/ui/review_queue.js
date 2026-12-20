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

function outcome(ticket) {
  return ticket?.status === reviewColumn && ticket.final_summary?.trim() ? ticket.final_summary : '';
}

function canComplete(app, ticket) {
  return !!outcome(ticket) && !!ticket.review_revision &&
    app.ticketCanControl(ticket) && !app.lifecycleBusy(ticket) && !app.lifecycleNeedsReconciliation(ticket);
}

// A reconnect can miss changes even when no event touched this ticket.
function watchTicket(app, id) {
  const touched = app._beginSnapshot();
  const stream = app._eventSource;
  const connected = app.daemonConnected;
  const revision = app.configCache?.revision;
  return {
    fresh: () => !touched.has(id) && stream === app._eventSource && connected === app.daemonConnected &&
      revision === app.configCache?.revision,
    end: () => app._endSnapshot(touched),
  };
}

export function kontoraReviewQueue() {
  let session;
  let read;
  let next;
  const current = (app, owner) => session === owner && app.reviewQueueOpen && !app._appDestroyed && !app.needsAuth &&
    owner.navigation === app._navigationSeq && app.currentView === 'board' && owner.mobile === app.isMobile &&
    (!owner.mobile || app.mobileColumnKey === reviewColumn) &&
    (owner.key ? app.reviewQueueViews().some(view => viewKey(view) === owner.key) : app.reviewQueueViews().length > 0);

  function discardNext() {
    if (!next) return;
    next.watch.end();
    next.controller.abort();
    next = null;
  }

  async function prefetchNext(app, owner) {
    const id = owner.ids[app.reviewQueueIndex + 1];
    if (next || !id || !app.daemonConnected || !app._eventSource ||
        app.lifecycleBusy(id) || app.lifecycleNeedsReconciliation(id)) return;
    const slot = next = { id, controller: new AbortController(), watch: watchTicket(app, id) };
    try {
      // Only a foreground read may prompt for sign-in or report a missing ticket.
      slot.ticket = await app.ticketRead(signal => app.readExactTicket(id, signal, loadError, () => false,
        { cache: 'no-store', priority: 'low' }), slot.controller);
    } catch {
      if (next === slot) discardNext();
    }
  }

  async function readCurrent(app, owner, id) {
    const controller = read = new AbortController();
    const active = () => current(app, owner) && read === controller;
    const watch = watchTicket(app, id);
    try {
      const ticket = await app.ticketRead(signal => app.readExactTicket(id, signal, loadError,
        () => active() && watch.fresh(), { cache: 'no-store' }), controller);
      if (!active()) return;
      if (!watch.fresh()) throw new Error(changedError);
      return ticket;
    } catch (error) {
      if (!active()) return;
      const missing = error.status === 404 && watch.fresh();
      if (missing) app.reviewQueueTicket = null;
      app.reviewQueuePhase = missing ? 'ready' : 'refresh';
      app.reviewQueueError = missing ? 'This ticket is no longer available.' : error.message;
    } finally {
      watch.end();
      if (read === controller) read = null;
    }
  }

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
      else if (!this.daemonConnected) discardNext();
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
      discardNext();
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
      try {
        const data = await this.readBoardQuery({ ...owner.query, projection: 'review_ids', windows: [] }, controller, active);
        if (!active()) return;
        const ids = data?.paged === true ? await pagedReviewIDs(this, owner.query, controller, active)
          : snapshotIDs(data, owner.query.view === 'phone-column');
        if (!active()) return;
        owner.ids = [...new Set(ids)];
        this.reviewQueueCount = owner.ids.length;
        await this._reviewQueueInspect(owner);
      } catch (error) {
        if (active()) {
          this.reviewQueuePhase = 'list-error';
          this.reviewQueueError = error.message;
        }
      } finally {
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
      return this.reviewQueuePhase === 'ready' && canComplete(this, this.reviewQueueTicket);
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

    async _reviewQueueInspect(owner, preview = null) {
      const id = owner.ids[this.reviewQueueIndex];
      owner.preview = !!preview;
      this.reviewQueueTicket = preview;
      this.reviewQueueError = '';
      if (!id) {
        this.reviewQueuePhase = 'finished';
        return;
      }
      if (!preview) {
        this.reviewQueuePhase = 'loading-ticket';
        const ticket = await readCurrent(this, owner, id);
        if (!ticket || !current(this, owner)) return;
        this.reviewQueueTicket = ticket;
      }
      this.reviewQueuePhase = 'ready';
      void prefetchNext(this, owner);
    },

    _reviewQueueAdvance(owner) {
      if (!current(this, owner)) return;
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      if (this.$refs?.reviewQueueScroll) this.$refs.reviewQueueScroll.scrollTop = 0;
      const id = owner.ids[++this.reviewQueueIndex];
      const preview = next?.ticket && next.id === id && next.watch.fresh() &&
        !this.lifecycleBusy(id) && !this.lifecycleNeedsReconciliation(id) ? next.ticket : null;
      discardNext();
      return this._reviewQueueInspect(owner, preview);
    },

    reviewQueueSkip() {
      if (session && ['ready', 'refresh'].includes(this.reviewQueuePhase)) return this._reviewQueueAdvance(session);
    },

    reviewQueueOpenTicket() {
      if (!session || !current(this, session) || !this.reviewQueueTicket || this.reviewQueuePhase === 'writing') return;
      const ticket = this.reviewQueueTicket;
      this.closeReviewQueue();
      if (ticket.status === 'archived') return this.navigateDestination({ view: 'archive', ticketId: ticket.id });
      return this.isMobile ? this.openMobileTicket(ticket) : this.selectTicket(ticket);
    },

    async reviewQueueRefresh() {
      const owner = session;
      if (!owner || !current(this, owner) || !this.reviewQueueCanRefresh()) return;
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      const id = owner.ids[this.reviewQueueIndex];
      if (!next?.ticket) discardNext();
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
      let ticket = this.reviewQueueTicket;
      const owned = () => current(this, owner);
      this.$refs?.reviewQueueHeading?.focus({ preventScroll: true });
      this.reviewQueuePhase = 'writing';
      if (!next?.ticket) discardNext();
      if (owner.preview) {
        // Skip needs only the preview. Mark done needs a fresh read of the outcome the reviewer saw.
        const inspected = ticket;
        ticket = await readCurrent(this, owner, inspected.id);
        if (!ticket || !owned()) return;
        if (!canComplete(this, ticket) || ticket.review_revision !== inspected.review_revision ||
            ticket.final_summary !== inspected.final_summary) {
          this.reviewQueuePhase = 'refresh';
          this.reviewQueueError = changedError;
          return;
        }
      }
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
