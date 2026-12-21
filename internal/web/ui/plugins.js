import { pluginRequest } from './plugin_commands.js';
import { badgeMarkup, pluginProjection, projectionMarkup, ticketKinds, viewCommand } from './plugin_views.js';

const pages = ['page', 'queue', 'board_filter', 'command_menu'];
const viewKey = job => JSON.stringify([job.view.id, job.tickets]);

export function kontoraPlugins() {
  const cache = new Map();
  let discovery;
  let catalogTimer;
  let catalogFrame;
  let active = new Map();
  let timer;
  let lastKey;
  let snapshot = 0;
  const selections = new Map();

  function cancelViews() {
    clearTimeout(timer);
    timer = null;
    for (const job of active.values()) job.controller?.abort();
    active = new Map();
    lastKey = null;
  }

  function invalidateViews(app, affected) {
    for (const [id, job] of cache) if (affected(job)) cache.delete(id);
    for (const job of active.values()) {
      if (!affected(job)) continue;
      job.dirty = true;
      delete app.pluginModels[job.view.id];
      // A pending read schedules one refresh when it finishes.
      if (!job.pending) scheduleSync(app);
    }
  }

  function scheduleSync(app, delay = 80) {
    timer ??= setTimeout(() => {
      timer = null;
      void app.pluginSync();
    }, delay);
  }

  async function readView(app, id, job) {
    const { board, revision } = app.pluginCatalog;
    const { view, tickets } = job;
    const controller = job.controller = new AbortController();
    const current = () => active.get(id) === job && !job.dirty && !app._appDestroyed && !app.needsAuth;
    try {
      const data = await pluginRequest('view', { signal: controller.signal, body: {
        board, revision, source: 'primary', view: view.id, ...(tickets.length && { tickets }),
      } });
      if (!current()) return;
      const model = pluginProjection(view, data, tickets);
      for (let i = 0; i < model.tickets.length; i += 64) {
        const refs = await app.ticketLookupRefs(model.tickets.slice(i, i + 64).map(id => ({ id })), { current, controller });
        if (!current()) return;
        for (const row of refs) model.refs[row.id] = row;
      }
      model.snapshot = ++snapshot;
      job.model = model;
      cache.set(id, job);
      if (cache.size > 64) cache.delete(cache.keys().next().value);
    } catch (error) {
      if (current()) job.model = { error: error.message };
    } finally {
      job.pending = job.controller = null;
      if (job.dirty && active.get(id) === job) scheduleSync(app);
    }
  }

  return {
    pluginCatalog: null,
    pluginCatalogPending: false,
    pluginCatalogError: '',
    pluginPage: '',
    pluginQueueID: '',
    pluginModels: Object.create(null),
    pluginBadges: Object.create(null),
    pluginBadgeError: '',

    pluginInit() {
      this.$watch('pluginViewKey()', () => this.pluginSync());
      this.$watch('_navigationSeq', () => this.pluginCloseCommand());
      this.$watch('needsAuth', () => { if (this.needsAuth) this.pluginDispose(); });
      if (['board', 'plugin', 'settings'].includes(this.currentView)) {
        void this.pluginLoadCatalog();
        return;
      }
      // Other destinations need their own data before the plugin navigation.
      catalogFrame = requestAnimationFrame(() => {
        catalogFrame = null;
        catalogTimer = setTimeout(() => this.pluginLoadCatalog(), 0);
      });
    },

    pluginDispose() {
      if (catalogFrame != null) cancelAnimationFrame(catalogFrame);
      catalogFrame = null;
      clearTimeout(catalogTimer);
      discovery?.abort();
      discovery = null;
      cancelViews();
      cache.clear();
      selections.clear();
      this.pluginQueueID = '';
      this.pluginCloseCommand();
      this.pluginModels = Object.create(null);
      this.pluginBadges = Object.create(null);
      this.pluginCatalog = null;
      this.pluginCatalogPending = false;
      if (!this._appDestroyed) {
        this._closeCardMenu?.();
        if (this.paletteOpen) this.recomputePalette();
        this.renderBoard?.();
      }
    },

    pluginRefresh(owner, change) {
      if (owner !== 'primary' || this._appDestroyed || this.needsAuth) return;
      const name = change?.plugin;
      if (change?.kind === 'state' && typeof name === 'string' && name && name.trim() === name &&
          name !== '.' && name !== '..' && !/[/\\\0]/.test(name)) {
        this.pluginStaleCommand?.({ instance: name });
        invalidateViews(this, job => job.view.id.split('/')[0] === name);
        return;
      }
      this.pluginCatalogStale();
      catalogTimer = setTimeout(() => this.pluginLoadCatalog(true), 80);
    },

    pluginCatalogStale() {
      if (catalogFrame != null) cancelAnimationFrame(catalogFrame);
      catalogFrame = null;
      clearTimeout(catalogTimer);
      discovery?.abort();
      discovery = null;
      cancelViews();
      cache.clear();
      this.pluginCatalogPending = true;
      this.pluginModels = Object.create(null);
      this.pluginStaleCommand?.({ viewsOnly: true });
    },

    async pluginLoadCatalog(checkRevision = false) {
      if (this.needsAuth || this._appDestroyed) return;
      if (checkRevision) discovery?.abort();
      else this.pluginDispose();
      this.pluginCatalogError = this.pluginBadgeError = '';
      const read = discovery = new AbortController();
      try {
        const catalog = await pluginRequest('catalog', { signal: read.signal });
        if (discovery !== read || this.needsAuth || this._appDestroyed) return;
        if (!catalog.board || !catalog.revision) throw new Error('Invalid plugin catalog.');
        this.pluginCatalogPending = false;
        if (checkRevision && this.pluginCatalog?.board === catalog.board && this.pluginCatalog.revision === catalog.revision) {
          return this.pluginInvalidate();
        }
        if (checkRevision) this.pluginDispose();
        this.pluginCatalog = catalog;
        if (checkRevision && this.currentView === 'settings' && !this.settingsNeedsProtection()) void this.pluginFormsLoad?.();
      } catch (error) {
        if (discovery !== read || this.needsAuth || this._appDestroyed) return;
        if (checkRevision) this.pluginDispose();
        this.pluginCatalogError = error.message;
      }
      if (this.paletteOpen) this.recomputePalette();
      const tab = this.isMobile ? this.detailTab : this.activeTab;
      if (tab?.startsWith('plugin:') && !this.pluginTabAvailable(tab)) {
        if (this.isMobile) this.mobileSwitchTab('ticket'); else this.switchTab('ticket');
      }
      await this.pluginSync();
    },

    pluginViews(...kinds) {
      return (this.pluginCatalog?.views || []).filter(view => kinds.includes(view.kind));
    },

    pluginTabs() {
      return this.selectedTicket && !this.isSecondary(this.selectedTicket) ? this.pluginViews('ticket_tab') : [];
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
        rows.push({ kind, id: kind + ':' + item.id, pluginID: item.id, title: item.label, sub: item.id,
          meta: ticket?.id || '', glyph: kind === 'plugin-view' ? '›' : '▸' });
      };
      if (!ticket) for (const view of this.pluginViews(...pages)) add(view, 'plugin-view');
      for (const command of this.pluginCommands(ticket)) add(command, 'plugin-command');
      return rows;
    },

    pluginChoose(row, trigger) {
      if (this.sheet) this.closeSheet();
      if (row.kind === 'plugin-view') return this.navigateDestination({ view: 'plugin', pluginPage: row.pluginID });
      return this.pluginOpenCommand(row.pluginID, row.meta ? { id: row.meta } : null, trigger);
    },

    pluginCardMarkup(ticket) {
      if (this.isSecondary(ticket)) return '';
      return this.pluginBadges[ticket.id] || '';
    },

    pluginVisibleCards() {
      if (this.isMobile) {
        if (!this.mobileBoardListVisible()) return [];
        return this.mobileListGroups().filter(group => !this.mobileColumnKey || group.expanded).flatMap(group => group.rows);
      }
      if (this.selectedTicket || this.selectedEpic) return [];
      return this.expandedColumns().flatMap(col => this._board[col.key] || []);
    },

    pluginJobs() {
      const jobs = [];
      if (this.needsAuth || this._appDestroyed || !this.pluginCatalog?.views?.length) return jobs;
      const add = (view, tickets = []) => jobs.push({ view, tickets });
      if (this.currentView === 'plugin') {
        const view = this.pluginPageView();
        if (view) add(view);
      } else if (this.currentView === 'board') {
        for (const view of this.pluginViews(...ticketKinds)) {
          const ticket = this.selectedTicket;
          if (!ticket || this.isSecondary(ticket)) continue;
          if (view.kind === 'ticket_tab' && (this.isMobile ? this.detailTab : this.activeTab) !== 'plugin:' + view.id) continue;
          add(view, [ticket.id]);
        }
        const badges = this.pluginViews('card_badge');
        if (badges.length) {
          const ids = [...new Set(this.pluginVisibleCards().filter(t => !this.isSecondary(t)).map(t => t.id))];
          for (const view of badges) for (let i = 0; i < ids.length; i += 100) add(view, ids.slice(i, i + 100));
        }
      } else if (this.currentView === 'today') {
        for (const view of this.pluginViews('today_widget')) add(view);
      } else if (this.currentView === 'settings' && this.settingsSection === 'general' && !(this.isMobile && this.settingsMobileListOpen)) {
        for (const view of this.pluginViews('settings')) add(view);
      }
      return jobs;
    },

    pluginViewKey() {
      if (!this.pluginCatalog?.views?.length) return '';
      return JSON.stringify([this._navigationSeq, this.currentView, this.pluginCatalog.revision, this.pluginJobs().map(viewKey)]);
    },

    pluginInvalidate(delay = 0) {
      if (!this.pluginCatalog?.views?.length || this._appDestroyed) return;
      cancelViews();
      cache.clear();
      if (!delay) return this.pluginSync();
      scheduleSync(this, delay);
    },

    pluginTicketChanged(ticketID) {
      // Board views can include a ticket even if the last result omitted it.
      this.pluginStaleCommand?.({ ticketID });
      invalidateViews(this, job => !job.tickets.length || job.tickets.includes(ticketID));
    },

    async pluginSync() {
      if (!this.pluginCatalog || this.pluginCatalogPending || this._appDestroyed || this.needsAuth) return;
      const key = this.pluginViewKey();
      if (key === lastKey && ![...active.values()].some(job => job.dirty && !job.pending)) return;
      if (key !== lastKey) this.pluginModels = Object.create(null);
      lastKey = key;
      const jobs = new Map();
      for (const job of this.pluginJobs()) {
        const id = viewKey(job);
        jobs.set(id, active.get(id) || cache.get(id) || job);
      }
      for (const [id, job] of active) if (!jobs.has(id)) job.controller?.abort();
      active = jobs;
      const current = () => active === jobs && !this._appDestroyed && !this.needsAuth && this.pluginViewKey() === key;
      this.pluginBadgeError = '';
      const load = async ([id, job]) => {
        if (!job.pending && (!job.model || job.dirty)) {
          job.dirty = false;
          job.pending = readView(this, id, job);
        }
        if (job.pending) await job.pending;
        const { view, model } = job;
        if (view.kind === 'card_badge' || job.dirty || !model || !current()) return;
        if (view.kind === 'queue' && !model.error) {
          const selected = selections.get(view.id);
          this.pluginQueueID = model.tickets.includes(selected) ? selected : model.tickets[0] || '';
          selections.set(view.id, this.pluginQueueID);
        }
        this.pluginModels[view.id] = model;
      };
      // Patch cards once, in catalog order rather than response order. Clearing
      // the badges first would rebuild every marked card twice on each update.
      await Promise.all([...jobs].map(load));
      if (!current()) return;
      const badges = Object.create(null);
      for (const { view, model, dirty } of jobs.values()) {
        if (view.kind !== 'card_badge' || dirty || !model) continue;
        if (model.error) this.pluginBadgeError = `${view.label}: ${model.error}`;
        for (const c of model.rows || []) badges[c.ticket] = (badges[c.ticket] || '') + badgeMarkup(this, c);
      }
      if (Object.keys(badges).length || Object.keys(this.pluginBadges).length) {
        this.pluginBadges = badges;
        this.renderBoard?.();
      }
    },

    pluginMarkup(slot) {
      const esc = text => this._escapeHtml(text);
      const views = slot === 'page' ? [this.pluginPageView()].filter(Boolean)
        : slot === 'ticket' ? this.pluginViews('ticket_panel', 'workflow_evidence')
        : slot === 'ticket_tab' ? this.pluginTabs().filter(view => 'plugin:' + view.id === (this.isMobile ? this.detailTab : this.activeTab))
        : this.pluginViews(slot);
      if (['ticket', 'ticket_tab'].includes(slot) && (!this.selectedTicket || this.isSecondary(this.selectedTicket))) return '';
      return views.map(view => {
        const model = this.pluginModels[view.id];
        const content = !model ? '<p role="status" class="text-tx-3">Loading…</p>'
          : model.error ? `<p role="alert" class="text-err">${esc(model.error)}</p><button type="button" class="min-h-11 text-accent" data-plugin-retry>Try again</button>`
          : projectionMarkup(this, view, model);
        const heading = slot === 'page' ? '' : `<h2 class="font-semibold text-tx-hi">${esc(view.label)}</h2>`;
        return `<section data-plugin-view="${esc(view.id)}" data-plugin-snapshot="${model?.snapshot || ''}" aria-label="${esc(view.label)}" class="min-w-0 space-y-2 text-sm [overflow-wrap:anywhere]">${heading}${content}</section>`;
      }).join('');
    },

    pluginViewClick(event) {
      const button = event.target.closest('button');
      const section = button?.closest('[data-plugin-view]');
      const id = section?.dataset.pluginView;
      const view = this.pluginCatalog?.views?.find(view => view.id === id);
      const model = this.pluginModels[id];
      if (!view || !model || !button) return;
      const data = button.dataset;
      if ('pluginRetry' in data) return this.pluginLoadCatalog();
      // Alpine can still show the old controls while it applies a refreshed view.
      if (model.error || section.dataset.pluginSnapshot !== String(model.snapshot)) return;
      if (data.pluginTicket && model.tickets.includes(data.pluginTicket)) {
        return this.navigateDestination({ view: 'board', ticketId: data.pluginTicket, source: 'primary' });
      }
      if (data.pluginPick && view.kind === 'queue' && model.tickets.includes(data.pluginPick)) {
        this.pluginQueueID = data.pluginPick;
        selections.set(view.id, this.pluginQueueID);
        const container = event.currentTarget;
        this.$nextTick(() => [...container.querySelectorAll('[data-plugin-pick]')].find(el => el.dataset.pluginPick === data.pluginPick)?.focus());
      }
      if (data.pluginCommand) {
        const binding = viewCommand(this, view, model, data.pluginCommand, data.target);
        if (!binding || data.target !== (binding.target?.id || '')) return;
        return this.pluginOpenCommand(binding.command.id, binding.target, button, binding);
      }
    },
  };
}
