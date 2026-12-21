import { pluginRequest } from './plugin_commands.js';
import { badgeMarkup, changeTable, currentReview, pluginProjection, projectionMarkup, reviewReportID, reviewView, supportedView, ticketKinds, viewCommand } from './plugin_views.js';

const pages = ['page', 'queue', 'board_filter', 'command_menu'];
const ownerOf = ticket => ticket?.source || 'primary';
const viewKey = job => JSON.stringify([job.owner, job.board, job.revision, job.view.id, job.tickets, job.reportID, job.reviewScope]);
const state = () => ({
  pluginCatalog: null, pluginCatalogPending: false, pluginCatalogError: '',
  pluginModels: Object.create(null), pluginBadges: Object.create(null), pluginBadgeError: '',
});

export function kontoraPlugins() {
  const readers = new Map();
  const selections = new Map();
  let snapshot = 0;
  let catalogFrame;

  function reader(owner) {
    if (!readers.has(owner)) readers.set(owner, { owner, cache: new Map(), active: new Map() });
    return readers.get(owner);
  }

  function retire(job) {
    job.controller?.abort();
    clearTimeout(job.expiry);
  }

  // Expire the displayed snapshot locally. Never poll a view or run a command.
  function expireSnapshot(app, read, id, job) {
    clearTimeout(job.expiry);
    const model = job.model;
    if (!model.expiresAt || model.expired) return;
    const expire = () => {
      if (read.active.get(id) !== job || job.dirty || job.model !== model || app._appDestroyed) return;
      const remaining = model.expiresAt - Date.now();
      if (remaining > 0) {
        job.expiry = setTimeout(expire, Math.min(remaining, 2147483647));
        return;
      }
      job.model = { ...model, expired: true };
      app.pluginState(job.owner).pluginModels[job.view.id] = job.model;
    };
    expire();
  }

  function cancelViews(read) {
    clearTimeout(read.timer);
    read.timer = null;
    for (const job of read.active.values()) retire(job);
    read.active = new Map();
    read.lastKey = null;
    read.cache.clear();
  }

  function stop(read) {
    clearTimeout(read.catalogTimer);
    read.discovery?.abort();
    read.discovery = null;
    cancelViews(read);
  }

  function updateCatalogUI(app, owner) {
    if (app._openMenuId && ownerOf(app.ticketIdentity(app._openMenuId)) === owner) app._closeCardMenu();
    if (app.paletteOpen) app.recomputePalette();
    const tab = app.isMobile ? app.detailTab : app.activeTab;
    if (ownerOf(app.selectedTicket) === owner && tab?.startsWith('plugin:') && !app.pluginTabAvailable(tab)) {
      if (app.isMobile) app.mobileSwitchTab('ticket'); else app.switchTab('ticket');
    }
  }

  function invalidateViews(app, read, affected) {
    for (const [id, job] of read.cache) if (affected(job)) read.cache.delete(id);
    for (const job of read.active.values()) {
      if (!affected(job)) continue;
      clearTimeout(job.expiry);
      job.dirty = true;
      delete app.pluginState(read.owner).pluginModels[job.view.id];
      // A pending read schedules one refresh when it finishes.
      if (!job.pending) scheduleSync(app, read);
    }
  }

  function scheduleSync(app, read, delay = 80) {
    read.timer ??= setTimeout(() => {
      read.timer = null;
      void app.pluginSync(read.owner);
    }, delay);
  }

  async function readView(app, read, id, job) {
    const { owner, board, revision, view, tickets, reportID } = job;
    const controller = job.controller = new AbortController();
    const current = () => read.active.get(id) === job && !job.dirty && !app._appDestroyed && !app.needsAuth;
    try {
      const data = await pluginRequest('view', { owner, signal: controller.signal, body: {
        board, revision, source: 'primary', view: view.id, ...(tickets.length && { tickets }), ...(reportID && { report_id: reportID }),
      } });
      if (!current()) return;
      const model = pluginProjection(view, data, tickets, reportID, job.reviewScope);
      model.owner = owner;
      for (let i = 0; i < model.tickets.length; i += 64) {
        const refs = await app.ticketLookupRefs(model.tickets.slice(i, i + 64).map(id => ({ id, source: owner })), { current, controller });
        if (!current()) return;
        for (const row of refs) if (ownerOf(row) === owner) model.refs[row.id] = row;
      }
      model.snapshot = ++snapshot;
      job.model = model;
      // Re-entering Changes must read the package's current snapshot, not an old browser copy.
      if (!reportID) read.cache.set(id, job);
      if (read.cache.size > 64) read.cache.delete(read.cache.keys().next().value);
    } catch (error) {
      if (current()) job.model = { error: error.message, reportID, reviewScope: job.reviewScope, requestTickets: tickets };
    } finally {
      job.pending = job.controller = null;
      if (job.dirty && read.active.get(id) === job) scheduleSync(app, read);
    }
  }

  return {
    ...state(),
    pluginPeers: Object.create(null),
    pluginPage: '',
    pluginQueueID: '',

    pluginState(owner = 'primary') {
      return owner === 'primary' ? this : this.pluginPeers[owner];
    },

    pluginInit() {
      this.$watch('pluginViewKey()', () => this.pluginSync());
      this.$watch('_navigationSeq', () => this.pluginCloseCommand());
      this.$watch('needsAuth', () => { if (this.needsAuth) this.pluginDispose(); });
      this.$watch('pluginSourceKey()', () => this.pluginSourcesChanged());
      this.pluginSourcesChanged();
      if (['board', 'plugin', 'settings'].includes(this.currentView)) {
        void this.pluginLoadCatalog();
        return;
      }
      catalogFrame = requestAnimationFrame(() => {
        catalogFrame = null;
        reader('primary').catalogTimer = setTimeout(() => this.pluginLoadCatalog(), 0);
      });
    },

    pluginSourceKey() {
      return JSON.stringify(this.ticketSources.filter(s => s.kind === 'server' && s.available && !this.sourcesError).map(s => s.id));
    },

    pluginSourcesChanged() {
      if (this.needsAuth || this._appDestroyed) return;
      const online = new Set(JSON.parse(this.pluginSourceKey()));
      for (const owner of Object.keys(this.pluginPeers)) {
        if (online.has(owner)) continue;
        this.pluginStaleCommand?.({ source: owner });
        stop(reader(owner));
        readers.delete(owner);
        delete this.pluginPeers[owner];
        updateCatalogUI(this, owner);
        this.renderBoard?.();
      }
      for (const owner of online) {
        if (this.pluginPeers[owner] || !this.isServer({ source: owner })) continue;
        this.pluginPeers[owner] = state();
        void this.pluginLoadCatalog(false, owner);
      }
    },

    pluginDispose() {
      if (catalogFrame != null) cancelAnimationFrame(catalogFrame);
      catalogFrame = null;
      for (const read of readers.values()) stop(read);
      readers.clear();
      selections.clear();
      this.pluginQueueID = '';
      this.pluginCloseCommand();
      this.pluginPeers = Object.create(null);
      Object.assign(this, state());
      if (!this._appDestroyed) {
        this._closeCardMenu?.();
        if (this.paletteOpen) this.recomputePalette();
        this.renderBoard?.();
      }
    },

    pluginPeerDisconnected(owner) {
      const target = this.pluginPeers[owner];
      if (!target) return;
      this.pluginCatalogStale(owner);
      target.pluginOffline = true;
      target.pluginCatalog = null;
      target.pluginCatalogError = target.pluginBadgeError = '';
      target.pluginBadges = Object.create(null);
      updateCatalogUI(this, owner);
      this.renderBoard?.();
    },

    pluginRefresh(owner, change) {
      const target = this.pluginState(owner);
      if (!target || this._appDestroyed || this.needsAuth) return;
      const name = change?.plugin;
      if (!target.pluginCatalogError && change?.kind === 'state' && typeof name === 'string' && name && name.trim() === name &&
          name !== '.' && name !== '..' && !/[/\\\0]/.test(name)) {
        this.pluginStaleCommand?.({ source: owner, instance: name });
        invalidateViews(this, reader(owner), job => job.view.id.split('/')[0] === name);
        return;
      }
      this.pluginCatalogStale(owner);
      reader(owner).catalogTimer = setTimeout(() => this.pluginLoadCatalog(true, owner), 80);
    },

    pluginCatalogStale(owner = 'primary') {
      if (owner === 'primary' && catalogFrame != null) {
        cancelAnimationFrame(catalogFrame);
        catalogFrame = null;
      }
      stop(reader(owner));
      const target = this.pluginState(owner);
      target.pluginCatalogPending = true;
      target.pluginModels = Object.create(null);
      if (owner !== 'primary') target.pluginReady = false;
      this.pluginStaleCommand?.({ source: owner, viewsOnly: owner === 'primary' });
    },

    async pluginLoadCatalog(checkRevision = false, owner = 'primary') {
      const target = this.pluginState(owner);
      if (!target || this.needsAuth || this._appDestroyed) return;
      const read = reader(owner);
      if (checkRevision) read.discovery?.abort();
      else this.pluginCatalogStale(owner);
      target.pluginCatalogError = target.pluginBadgeError = '';
      const request = read.discovery = new AbortController();
      const current = () => read.discovery === request && !this.needsAuth && !this._appDestroyed;
      try {
        const catalog = await pluginRequest('catalog', { owner, signal: request.signal });
        if (!current()) return;
        if (!catalog.board || !catalog.revision || (owner !== 'primary' && (catalog.protocol !== 1 ||
            !['catalog', 'view', 'events'].every(op => catalog.operations?.includes(op))))) throw new Error('Invalid plugin catalog.');
        if (owner !== 'primary') {
          if (catalog.connected !== true) return this.pluginPeerDisconnected(owner);
          target.pluginOffline = false;
        }
        const changed = target.pluginCatalog?.board !== catalog.board || target.pluginCatalog.revision !== catalog.revision;
        if (changed) {
          const dialog = this.pluginDialog;
          if (dialog && ownerOf(dialog) === owner && (owner === 'primary' || !dialog.request)) this.pluginCloseCommand();
          if (owner === 'primary') { selections.clear(); this.pluginQueueID = ''; }
        }
        cancelViews(read);
        target.pluginCatalog = catalog;
        if (owner === 'primary' && changed && checkRevision && this.currentView === 'settings' && !this.settingsNeedsProtection()) void this.pluginFormsLoad?.();
      } catch (error) {
        if (!current()) return;
        cancelViews(read);
        this.pluginStaleCommand?.({ source: owner });
        target.pluginCatalog = null;
        // A peer without plugin access or plugin routes still provides cards.
        if (owner === 'primary' || ![403, 404].includes(error.status)) target.pluginCatalogError = error.message;
      }
      target.pluginCatalogPending = false;
      target.pluginModels = Object.create(null);
      if (!target.pluginCatalog) { target.pluginBadges = Object.create(null); this.renderBoard?.(); }
      updateCatalogUI(this, owner);
      await this.pluginSync(owner);
    },

    pluginViews(...kinds) {
      const owner = kinds.some(kind => ticketKinds.includes(kind)) ? ownerOf(this.selectedTicket) : 'primary';
      return (this.pluginState(owner)?.pluginCatalog?.views || []).filter(view => kinds.includes(view.kind) && supportedView(view));
    },

    pluginBoardErrors() {
      if (this.loading || this.currentView !== 'board' || this.selectedTicket || this.selectedEpic) return [];
      const errors = [];
      for (const owner of ['primary', ...Object.keys(this.pluginPeers)]) {
        const target = this.pluginState(owner);
        const error = target.pluginCatalogError || target.pluginBadgeError;
        if (error) errors.push({ owner, error, name: owner === 'primary' ? '' : this.sourceName({ source: owner }) });
      }
      return errors;
    },

    pluginPackageStatus() {
      const owner = ownerOf(this.selectedTicket);
      if (owner === 'primary') return '';
      const target = this.pluginState(owner);
      if (target?.pluginCatalogError) return this.sourceName(this.selectedTicket) + ' · ' + target.pluginCatalogError;
      if (target?.pluginOffline) return this.sourceName(this.selectedTicket) + ' · Plugin updates disconnected. Results may be stale.';
      const packages = target?.pluginCatalog?.packages;
      return packages?.length ? this.sourceName(this.selectedTicket) + ' · ' + packages.map(p => `${p.name} ${p.version} (${p.status})`).join(', ') : '';
    },

    pluginTabs() {
      return this.selectedTicket ? this.pluginViews('ticket_tab') : [];
    },

    pluginTabAvailable(tab) {
      return this.pluginTabs().some(view => 'plugin:' + view.id === tab);
    },

    pluginPageView() {
      return this.pluginViews(...pages).find(view => view.id === this.pluginPage);
    },

    pluginMenu(ticket, query = '') {
      const rows = [];
      const add = (item, kind) => {
        if (query && !`${item.label} ${item.id}`.toLowerCase().includes(query)) return;
        rows.push({ kind, id: kind + ':' + (this.ticketKey(ticket) || '') + ':' + item.id, pluginID: item.id, title: item.label, sub: item.id,
          meta: ticket?.id || '', ticket, glyph: kind === 'plugin-view' ? '›' : '▸' });
      };
      if (!ticket) for (const view of this.pluginViews(...pages)) add(view, 'plugin-view');
      for (const command of this.pluginCommands(ticket)) add(command, 'plugin-command');
      return rows;
    },

    pluginChoose(row, trigger) {
      if (this.sheet) this.closeSheet();
      if (row.kind === 'plugin-view') return this.navigateDestination({ view: 'plugin', pluginPage: row.pluginID });
      return this.pluginOpenCommand(row.pluginID, row.ticket, trigger);
    },

    pluginCardMarkup(ticket) {
      return this.pluginState(ownerOf(ticket))?.pluginBadges[this.ticketKey(ticket)] || '';
    },

    pluginVisibleCards() {
      if (this.isMobile) {
        if (!this.mobileBoardListVisible()) return [];
        return this.mobileListGroups().filter(group => !this.mobileColumnKey || group.expanded).flatMap(group => group.rows);
      }
      if (this.selectedTicket || this.selectedEpic) return [];
      return this.expandedColumns().flatMap(col => this._board[col.key] || []);
    },

    pluginJobs(owner) {
      const jobs = [];
      const catalog = this.pluginState(owner)?.pluginCatalog;
      if (this.needsAuth || this._appDestroyed || !catalog?.views?.length) return jobs;
      const add = (view, tickets = [], reportID) => jobs.push({ owner, board: catalog.board, revision: catalog.revision, view, tickets, reportID,
        reviewScope: reportID && this.selectedReviewScope });
      if (this.currentView === 'board') {
        const ticket = this.selectedTicket;
        if (ticket && ownerOf(ticket) === owner) for (const view of this.pluginViews(...ticketKinds)) {
          if (view.kind === 'ticket_tab' && (this.isMobile ? this.detailTab : this.activeTab) !== 'plugin:' + view.id) continue;
          if (reviewView(view)) {
            const reportID = reviewReportID(this);
            if (reportID) add(view, [ticket.id], reportID);
          } else add(view, [ticket.id]);
        }
        const badges = catalog.views.filter(view => view.kind === 'card_badge' && supportedView(view));
        if (badges.length) {
          const ids = [...new Set(this.pluginVisibleCards().filter(t => ownerOf(t) === owner).map(t => t.id))];
          for (const view of badges) for (let i = 0; i < ids.length; i += 100) add(view, ids.slice(i, i + 100));
        }
      } else if (owner !== 'primary') return jobs;
      else if (this.currentView === 'plugin') {
        const view = this.pluginPageView();
        if (view) add(view);
      } else if (this.currentView === 'today') {
        for (const view of this.pluginViews('today_widget')) add(view);
      } else if (this.currentView === 'settings' && this.settingsSection === 'general' && !(this.isMobile && this.settingsMobileListOpen)) {
        for (const view of this.pluginViews('settings')) add(view);
      }
      return jobs;
    },

    pluginViewKey(owner) {
      if (!owner) return JSON.stringify(['primary', ...Object.keys(this.pluginPeers)].map(id => this.pluginViewKey(id)));
      return JSON.stringify([this._navigationSeq, this.currentView, this.pluginJobs(owner).map(viewKey)]);
    },

    pluginInvalidate(delay = 0, owner) {
      if (!owner) return Promise.all(['primary', ...Object.keys(this.pluginPeers)].map(id => this.pluginInvalidate(delay, id)));
      const target = this.pluginState(owner);
      if (!target || this._appDestroyed || target.pluginCatalogPending) return;
      if (target.pluginCatalogError) return this.pluginLoadCatalog(false, owner);
      if (!target.pluginCatalog?.views?.length) return;
      const read = reader(owner);
      for (const job of read.active.values()) if (job.reportID) delete target.pluginModels[job.view.id];
      cancelViews(read);
      if (!delay) return this.pluginSync(owner);
      scheduleSync(this, read, delay);
    },

    pluginTicketChanged(ticketID, owner = 'primary') {
      if (!this.pluginState(owner)) return;
      this.pluginStaleCommand?.({ source: owner, ticketID });
      invalidateViews(this, reader(owner), job => !job.tickets.length || job.tickets.includes(ticketID));
    },

    syncReviewPlugins() {
      return this.pluginSync('primary');
    },

    async pluginSync(owner) {
      if (!owner) return Promise.all(['primary', ...Object.keys(this.pluginPeers)].map(id => this.pluginSync(id)));
      const dialog = this.pluginDialog;
      if (owner === 'primary' && dialog?.reportID && (dialog.reportID !== reviewReportID(this) ||
          dialog.reviewScope !== this.selectedReviewScope || dialog.ticket !== this.selectedTicket?.id)) {
        this.pluginCloseCommand();
      }
      const target = this.pluginState(owner);
      if (!target?.pluginCatalog || target.pluginCatalogPending || this._appDestroyed || this.needsAuth) return;
      const read = reader(owner);
      const key = this.pluginViewKey(owner);
      if (key === read.lastKey && ![...read.active.values()].some(job => job.dirty && !job.pending)) return;
      if (key !== read.lastKey) target.pluginModels = Object.create(null);
      read.lastKey = key;
      const jobs = new Map();
      for (const job of this.pluginJobs(owner)) {
        const id = viewKey(job);
        jobs.set(id, read.active.get(id) || read.cache.get(id) || job);
      }
      for (const [id, job] of read.active) if (!jobs.has(id)) retire(job);
      read.active = jobs;
      const current = () => read.active === jobs && !this._appDestroyed && !this.needsAuth && this.pluginViewKey(owner) === key;
      target.pluginBadgeError = '';
      const load = async ([id, job]) => {
        if (!job.pending && (!job.model || job.dirty)) {
          job.dirty = false;
          job.pending = readView(this, read, id, job);
        }
        if (job.pending) await job.pending;
        const { view, model } = job;
        if (view.kind === 'card_badge' || job.dirty || !model || !current()) return;
        if (view.kind === 'queue' && !model.error) {
          const selected = selections.get(view.id);
          this.pluginQueueID = model.tickets.includes(selected) ? selected : model.tickets[0] || '';
          selections.set(view.id, this.pluginQueueID);
        }
        target.pluginModels[view.id] = model;
        if (job.reportID) expireSnapshot(this, read, id, job);
      };
      // Patch each owner's cards in catalog order without waiting for other owners.
      await Promise.all([...jobs].map(load));
      if (!current()) return;
      if (owner !== 'primary' && !target.pluginReady && [...jobs.values()].every(job => !job.dirty && job.model && !job.model.error)) {
        target.pluginReady = true;
        if (this.paletteOpen) this.recomputePalette();
      }
      const badges = Object.create(null);
      for (const { view, model, dirty } of jobs.values()) {
        if (view.kind !== 'card_badge' || dirty || !model) continue;
        if (model.error) target.pluginBadgeError = `${view.label}: ${model.error}`;
        for (const c of model.rows || []) {
          const key = this.ticketKey({ source: owner, id: c.ticket });
          badges[key] = (badges[key] || '') + badgeMarkup(this, c);
        }
      }
      if (Object.keys(badges).length || Object.keys(target.pluginBadges).length) {
        target.pluginBadges = badges;
        this.renderBoard?.();
      }
    },

    reviewPluginHTML() {
      return this.pluginMarkup('review');
    },

    pluginMarkup(slot) {
      const esc = text => this._escapeHtml(text);
      const detail = ['ticket', 'ticket_tab', 'workflow_evidence', 'review'].includes(slot);
      if (detail && !this.selectedTicket) return '';
      if (slot === 'review' && !reviewReportID(this)) return '';
      const owner = detail ? ownerOf(this.selectedTicket) : 'primary';
      if (this.pluginState(owner)?.pluginOffline) return '';
      const views = slot === 'page' ? [this.pluginPageView()].filter(Boolean)
        : slot === 'review' ? this.pluginViews('workflow_evidence')
        : slot === 'ticket' ? this.pluginViews('ticket_panel', 'workflow_evidence')
        : slot === 'ticket_tab' ? this.pluginTabs().filter(view => 'plugin:' + view.id === (this.isMobile ? this.detailTab : this.activeTab))
        : this.pluginViews(slot);
      return views.filter(view => reviewView(view) === (slot === 'review')).map(view => {
        const loaded = this.pluginState(owner).pluginModels[view.id];
        const model = slot === 'review' && !currentReview(this, loaded) ? null : loaded;
        const content = !model ? '<p role="status" class="text-tx-3">Loading…</p>'
          : model.error ? `<p role="alert" class="text-err">${esc(model.error)}</p><button type="button" class="min-h-11 text-accent" data-plugin-retry>Try again</button>`
          : projectionMarkup(this, view, model);
        const heading = slot === 'page' ? '' : `<h2 class="font-semibold text-tx-hi">${esc(view.label)}</h2>`;
        return `<section data-plugin-view="${esc(view.id)}" data-plugin-owner="${esc(owner)}" data-plugin-snapshot="${model?.snapshot || ''}" aria-label="${esc(view.label)}" class="min-w-0 space-y-2 text-sm [overflow-wrap:anywhere]">${heading}${content}</section>`;
      }).join('');
    },

    pluginViewClick(event) {
      const button = event.type === 'input' ? event.target : event.target.closest('button');
      const section = button?.closest('[data-plugin-view]');
      const id = section?.dataset.pluginView;
      const owner = section?.dataset.pluginOwner || 'primary';
      const target = this.pluginState(owner);
      const view = target?.pluginCatalog?.views?.find(view => view.id === id);
      const model = target?.pluginModels[id];
      if (!view || !model || !button || (ticketKinds.includes(view.kind) && ownerOf(this.selectedTicket) !== owner)) return;
      if (reviewView(view) && (owner !== 'primary' || !currentReview(this, model))) return;
      const data = button.dataset;
      if ('pluginRetry' in data) return this.pluginLoadCatalog(false, owner);
      // Alpine can still show the old controls while it applies a refreshed view.
      if (model.error || section.dataset.pluginSnapshot !== String(model.snapshot)) return;
      if (data.tableAction) {
        if (event.isComposing || button.disabled) return;
        const container = section.parentElement;
        const { selectionStart, selectionEnd } = button;
        changeTable(model.rows[data.pluginTable], data.tableAction, button.value);
        this.$nextTick?.(() => {
          const table = [...container.querySelectorAll('[data-plugin-table]')].filter(el =>
            el.dataset.pluginTable === data.pluginTable && el.closest('[data-plugin-view]').dataset.pluginSnapshot === String(model.snapshot));
          const next = table.find(el => el.dataset.tableAction === data.tableAction && !el.disabled) ||
            table.find(el => !el.disabled && ['previous', 'next'].includes(el.dataset.tableAction));
          next?.focus({ preventScroll: true });
          if (selectionStart != null) next?.setSelectionRange(selectionStart, selectionEnd);
        });
        return;
      }
      if (data.pluginTicket && model.tickets.includes(data.pluginTicket)) {
        return this.navigateDestination({ view: 'board', ticketId: data.pluginTicket, source: owner });
      }
      if (data.pluginPick && view.kind === 'queue' && model.tickets.includes(data.pluginPick)) {
        this.pluginQueueID = data.pluginPick;
        selections.set(view.id, this.pluginQueueID);
        const container = event.currentTarget;
        this.$nextTick(() => [...container.querySelectorAll('[data-plugin-pick]')].find(el => el.dataset.pluginPick === data.pluginPick)?.focus());
      }
      if (data.pluginCommand) {
        const binding = viewCommand(this, view, model, data.pluginCommand, data.target, data.pluginControl);
        if (!binding || data.target !== (binding.target?.id || '')) return;
        if (this.pluginDialog) return;
        return this.pluginOpenCommand(binding.command.id, binding.target, button, binding);
      }
    },
  };
}
