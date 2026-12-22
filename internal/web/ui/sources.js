import { runCheckoutStart, runPreviewKind, runReviewKey } from './run_confirm.js';

const MONITOR_SVG = '<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="20" height="14" x="2" y="3" rx="2"/><path d="M8 21h8m-4-4v4"/></svg>';

function savedMoveSettings(ticket) {
  return {
    pipeline: ticket.pipeline === 'none' ? '' : ticket.pipeline || '',
    agent: ticket.run_preview?.saved_agent ?? (ticket.agent_override ? ticket.agent || '' : ''),
    path: ticket.path || '', branch: ticket.branch || '', base_branch: ticket.base_branch || '',
    notify: ticket.notify ?? null, notify_channels: ticket.notify_channels || [],
  };
}

function moveRunReviewKey(ticket, savedAgent = savedMoveSettings(ticket).agent) {
  const { notify, notify_channels } = savedMoveSettings(ticket);
  return JSON.stringify([runReviewKey({ ...ticket, stage: '', agent_override: false }), savedAgent, notify, notify_channels]);
}

export function kontoraSources() {
  let indexed = null;
  let indexedLength = -1;
  const slots = new Map();
  const sourceSlots = new Map();
  const snapshots = new Set();
  const configReads = new Map();
  let sourceSnapshot = null;
  let includedSources = new Set();
  let moveRunSequence = 0;
  let moveRunOrigin = null;
  let moveRunFromBoard = false;

  return {
    ticketSources: [],
    _ownerConfigs: {},
    ticketSourcesLoaded: false,
    _machineCounts: Object.create(null),
    secondaryTickets: [],
    // A source key means its cached list excludes archived tickets, even when the count is zero.
    secondaryArchivedCounts: Object.create(null),
    sourceFilter: '',
    sourcesError: null,
    claimSubmitting: false,
    claimRun: false,
    _claimKey: null,
    moveRunTicket: null,
    moveRunInvocation: '',
    moveRunModal: false,
    moveRunLoading: false,
    moveRunError: '',
    moveRunValidationError: '',
    moveRunReviewed: null,
    moveRunDraft: null,
    moveRunEditing: false,
    _sourceRelationDrafts: {},
    sourceRelationSubmitting: false,
    sourceRelationOptions: [
      { value: 'dep', label: 'Add dependency' }, { value: 'undep', label: 'Remove dependency' },
      { value: 'link', label: 'Link tickets' }, { value: 'unlink', label: 'Unlink tickets' },
      { value: 'parent', label: 'Set parent' }, { value: 'unparent', label: 'Clear parent' },
      { value: 'children', label: 'Set child order' },
    ],

    isSecondary(ticket) {
      return !!ticket?.source && ticket.source !== 'primary';
    },

    isServer(ticket) {
      return ticket?.source?.startsWith('server-') === true;
    },

    isFolder(ticket) {
      return this.isSecondary(ticket) && !this.isServer(ticket);
    },

    ticketKey(ticket) {
      if (typeof ticket === 'string') return ticket;
      return this.isSecondary(ticket) ? encodeURIComponent(ticket.source) + '/' + encodeURIComponent(ticket.id) : ticket?.id;
    },

    ticketIdentity(key) {
      if (typeof key !== 'string') return key;
      var split = key.indexOf('/');
      return split < 0 ? { id: key } : { source: decodeURIComponent(key.slice(0, split)), id: decodeURIComponent(key.slice(split + 1)) };
    },

    sameTicket(a, b) {
      return !!a && !!b && this.ticketKey(a) === this.ticketKey(b);
    },

    serverAPI(source) {
      if (!source || source === 'primary') return '/api';
      if (!this.isServer({ source })) throw new Error('Invalid ticket server');
      return '/api/servers/' + encodeURIComponent(source);
    },

    ticketResponseMatches(ticket, data) {
      const target = this.ticketIdentity(ticket);
      return !!target?.id && data?.id === target.id && this.sameTicket(target, data);
    },

    ownerConfig(ticket) {
      return this.isServer(ticket) ? this._ownerConfigs[ticket.source] || null : this.configCache;
    },

    // A reconnect can miss a settings change on any server. Reload open
    // forms and tickets now. Other servers can wait until the next read.
    async invalidateOwnerConfig(source) {
      if (source === undefined) {
        const sources = new Set([...Object.keys(this._ownerConfigs), ...configReads.keys(), this.createSource,
          this.selectedTicket?.source, this.initForm?.source, this.runConfirmBoardTicket?.source]);
        return Promise.all([...sources].filter(id => this.isServer({ source: id })).map(id => this.invalidateOwnerConfig(id)));
      }
      const ticket = { source };
      if (!this.isServer(ticket)) return;
      configReads.delete(source);
      delete this._ownerConfigs[source];
      this.syncOwnerForms?.(source);
      if (this._appDestroyed || this.needsAuth || this.serverOffline(ticket)) return;
      const active = () => this.createSource === source || this.selectedTicket?.source === source ||
        (this.initModal && this.initForm.source === source) || this.runConfirmBoardTicket?.source === source ||
        this.transferTarget === source;
      if (!active()) return;
      try {
        await this.loadOwnerConfig(ticket);
      } catch (e) {
        if (!active() || this._appDestroyed || this.needsAuth) return;
        if (this.createSource === source) this.createError = this.createUnconfirmed || e.message;
        else if (this.initModal && this.initForm.source === source) this.initError = e.message;
        else this.error = e.message;
      }
    },

    async loadOwnerConfig(ticket, { fresh = false } = {}) {
      if (!this.isServer(ticket)) return this.configCache;
      if (this.serverOffline(ticket)) throw new Error(this.sourceName(ticket) + ' is offline.');
      const { source } = ticket;
      if (!fresh && configReads.has(source)) return configReads.get(source);
      if (!fresh && this._ownerConfigs[source]) return this._ownerConfigs[source];
      // A null entry means the form is waiting for its first settings read.
      this._ownerConfigs[source] ??= null;
      const current = () => configReads.get(source) === read && !this._appDestroyed && !this.needsAuth;
      const replacement = () => this._appDestroyed || this.needsAuth ? null : configReads.get(source) || this.ownerConfig(ticket);
      const read = this.ticketRead(signal => this.readTicketJSON(this.serverAPI(source) + '/config', signal,
        'Could not load settings from ' + this.sourceName(ticket), current, { cache: 'no-store' }))
        .then(config => {
          if (!current()) return replacement();
          const previous = this.ownerConfig(ticket);
          this._ownerConfigs[source] = config;
          if (!previous || previous.revision !== config.revision) this.syncOwnerForms?.(source);
          return config;
        }, error => {
          if (!current()) return replacement();
          delete this._ownerConfigs[source];
          throw error;
        }).finally(() => {
          if (configReads.get(source) === read) configReads.delete(source);
        });
      configReads.set(source, read);
      return read;
    },

    ticketURL(ticket, suffix = '', method = 'GET') {
      var t = this.ticketIdentity(ticket);
      if (!this.isSecondary(t) && t.id === 'archived' && !suffix && method === 'GET') return '/api/ticket/archived';
      return (this.isFolder(t) ? '/api/sources/' + encodeURIComponent(t.source) : this.serverAPI(t.source))
        + '/tickets/' + encodeURIComponent(t.id) + suffix;
    },

    sourceLabel(ticket, source) {
      if (!this.isSecondary(ticket)) return 'primary';
      if (source === undefined) source = this.ticketSources.find(s => s.id === ticket.source);
      return this.isServer(ticket) ? source?.name || ticket.source : source?.path || ticket.source;
    },

    hasServerSources() {
      return this.ticketSources.some(source => source.kind === 'server');
    },

    sourceFailureMessage(source) {
      if (source.kind !== 'server') return (source.path || source.id) + ': ' + (source.error || 'Folder unavailable');
      const name = source.name || source.id;
      if (source.error === 'Connecting') return `Connecting to ${name}…`;
      return `${name} is offline. Cached cards are read-only.` + (source.error ? ' ' + source.error : '');
    },

    serverOffline(ticket) {
      return this.isServer(ticket) && (!!ticket._boardStale || !this.sourceAvailable(ticket));
    },

    liveTicketCount(tickets = []) {
      let count = 0;
      for (const ticket of tickets) if (!this.serverOffline(ticket)) count++;
      return count;
    },

    localMachineName(fallback = 'this machine') {
      return this.configCache?.instance_name || fallback;
    },

    localMachineDisplayName() {
      const config = this.configCache;
      return (!config?.instance_name_synthetic && config?.instance_name?.trim()) || config?.hostname || '';
    },

    localMachineLabel() {
      return this.localMachineDisplayName().replace(/\.local$/i, '');
    },

    localMachineHue() {
      return this.configCache?.instance_color || this.pipelineColorByName(this.localMachineDisplayName());
    },

    localMachineTooltip() {
      return `${this.localMachineDisplayName()} · ${location.host}`;
    },

    remoteRunOwner(ticket) {
      if (this.isServer(ticket) || this._runOwnerIdentityStale || !this.executionActive(ticket)) return '';
      const local = this.localMachineName('');
      const owner = ticket.claimed_by;
      return local.trim() && owner?.trim() && owner !== local ? owner : '';
    },

    mobileMachineTooltip(ticket) {
      const owner = this.remoteRunOwner(ticket);
      if (!this.isSecondary(ticket)) return owner;
      const source = this.sourceLabel(ticket);
      return owner ? `Last reported run owner: ${owner} · Source folder: ${source}` : source;
    },

    sourceName(ticket, source) {
      if (!this.isSecondary(ticket)) return this.localMachineName();
      if (source === undefined) source = this.ticketSources.find(s => s.id === ticket.source);
      return source?.name || this.pathBasename(source?.path) || ticket.source;
    },

    machineHue(ticket, source) {
      if (!this.isSecondary(ticket)) return 'none';
      if (source === undefined) source = this.ticketSources.find(s => s.id === ticket.source) ?? null;
      return source?.instance_color || this.pipelineColorByName(this.sourceName(ticket, source));
    },

    machineIcon() { return MONITOR_SVG; },

    machineRows() {
      const sources = this.ticketSources.filter(source => source.id !== 'primary');
      if (!sources.length) return [];
      const local = this.localMachineName();
      const primaryPath = this.configCache?.tickets_dir;
      const rows = new Map([[local.toLowerCase(), {
        name: local, local: true, hue: 'none', paths: primaryPath ? [primaryPath] : [],
        available: true, count: this._machineCounts.primary || 0,
      }]]);
      for (const source of sources) {
        const ticket = { source: source.id };
        const name = this.sourceName(ticket, source);
        const key = name.toLowerCase();
        if (!rows.has(key)) rows.set(key, {
          name, local: false, hue: this.machineHue(ticket, source), paths: [], available: false, count: 0,
        });
        const row = rows.get(key);
        if (source.path) row.paths.push(source.path);
        if (source.available) row.available = true;
        row.count += this._machineCounts[source.id] || 0;
      }
      return [...rows.values()];
    },

    sourceInCatalog(ticket) {
      return !this.ticketSourcesLoaded || this.ticketSources.some(source => source.id === ticket.source);
    },

    acceptSecondaryEvent(ticket) {
      return sourceSnapshot !== null || this.sourceInCatalog(ticket);
    },

    sourceAvailable(ticket) {
      return !this.isSecondary(ticket) || (!this.sourcesError && this.sourceInCatalog(ticket) &&
        this.ticketSources.find(s => s.id === ticket.source)?.available !== false);
    },

    ticketCanEdit(ticket) {
      if (this.currentView === 'archive' && ticket?.status === 'archived') return false;
      return !!ticket && !ticket._boardStale && this.sourceAvailable(ticket) && (this.isSecondary(ticket) ? ticket.can_edit === true : ticket.can_edit !== false);
    },

    ticketCanControl(ticket) {
      if (this.isServer(ticket)) return !this.serverOffline(ticket) && ticket.can_control === true;
      return !!ticket && !this.isSecondary(ticket) && ticket.can_control !== false;
    },

    secondaryMoveStatuses(ticket) {
      return this.isFolder(ticket) && this.sourceAvailable(ticket) ? (ticket.move_statuses || []) : [];
    },

    ticketCanClaim(ticket) {
      return this.isFolder(ticket) && this.sourceAvailable(ticket) && !this.sourceRelationSubmitting &&
        !this.lifecycleBusy(ticket) && !this.lifecycleNeedsReconciliation(ticket) && ticket.can_claim === true;
    },

    editorClaimLocked(ticket = this.selectedTicket) {
      return this.claimSubmitting && this._claimKey === this.ticketKey(ticket);
    },

    editorCanEdit(ticket = this.selectedTicket) {
      return this.ticketCanEdit(ticket) && (this.isFolder(ticket) || (!this.executionActive(ticket) && ['open', 'todo', 'paused'].concat(this.ownerConfig(ticket)?.custom_statuses || []).includes(ticket.status)));
    },

    allBoardTickets() {
      return this.tickets.concat(this.secondaryTickets);
    },

    _indexSecondary() {
      if (indexed === this.secondaryTickets && indexedLength === indexed.length) return;
      indexed = this.secondaryTickets;
      indexedLength = indexed.length;
      slots.clear();
      sourceSlots.clear();
      indexed.forEach((t, i) => {
        slots.set(this.ticketKey(t), i);
        if (!sourceSlots.has(t.source)) sourceSlots.set(t.source, new Map());
        sourceSlots.get(t.source).set(t.id, i);
      });
    },

    secondarySlot(ticket) {
      this._indexSecondary();
      return slots.get(this.ticketKey(ticket)) ?? -1;
    },

    sourceTicketById(id, ticket = this.selectedTicket) {
      if (!this.isSecondary(ticket)) return this.tickets.find(t => t.id === id);
      this._indexSecondary();
      var slot = sourceSlots.get(ticket.source)?.get(id);
      return slot === undefined ? undefined : this.secondaryTickets[slot];
    },

    sourceTickets(ticket = this.selectedTicket) {
      if (!this.isSecondary(ticket)) return this.tickets;
      this._indexSecondary();
      return [...(sourceSlots.get(ticket.source)?.values() || [])].map(i => this.secondaryTickets[i]);
    },

    _beginSnapshot() {
      var touched = new Set();
      snapshots.add(touched);
      return touched;
    },

    _endSnapshot(touched) {
      snapshots.delete(touched);
    },

    _touchTicket(ticket) {
      var key = this.ticketKey(ticket);
      snapshots.forEach(touched => touched.add(key));
    },

    _mergeSnapshot(incoming, current, touched) {
      return incoming.filter(t => !touched.has(this.ticketKey(t)))
        .concat(current.filter(t => touched.has(this.ticketKey(t))));
    },

    get secondaryArchivedLoaded() {
      return Object.keys(this.secondaryArchivedCounts).length === 0;
    },

    secondaryArchivedNeedsLoad() {
      if (this.boardScoped) return false;
      return sourceSnapshot ? sourceSnapshot.exclude : !this.secondaryArchivedLoaded;
    },

    secondaryArchivedCount(source = '') {
      if (source) return this.secondaryArchivedCounts[source] || 0;
      return Object.values(this.secondaryArchivedCounts).reduce((sum, count) => sum + count, 0);
    },

    secondaryArchivedOmitted(source) {
      return Object.hasOwn(this.secondaryArchivedCounts, source);
    },

    async fetchTicketSources() {
      const touched = this._beginSnapshot();
      const exclude = this.isCollapsed('archived');
      const snapshot = { exclude, archivedUpdates: new Map(), archivedMoves: new Map(), replies: new Set(), nonArchivedAfterReply: new Set() };
      const archived = exclude ? 'exclude' : 'include';
      sourceSnapshot = snapshot;
      const current = () => sourceSnapshot === snapshot && !this._appDestroyed && !this.needsAuth;
      try {
        const catalog = await this.ticketRead(signal => this.readTicketJSON('/api/ticket-sources', signal, 'Failed to load ticket sources', current));
        if (!current()) return;
        const secondary = catalog.filter(source => source.id !== 'primary');
        this.ticketSources = catalog;
        this.sourcesError = null;
        // Machine names can change before the new ticket lists arrive.
        this.scheduleBoardFlush();
        const lists = await Promise.all(secondary.map(async source => {
          if (!source.available) return { source, rows: null };
          try {
            const id = encodeURIComponent(source.id);
            const url = source.kind === 'server' ? `/api/servers/${id}/tickets` : `/api/sources/${id}/tickets?archived=${archived}`;
            const list = await this.ticketRead(signal => this.readTicketJSON(url, signal, 'Failed to load tickets', current));
            snapshot.replies.add(source.id);
            return { source, count: list.archived_count, rows: list.tickets.map(t => this.boardEntry({ ...t, source: source.id })) };
          } catch (e) {
            if (current()) {
              this.ticketSources = this.ticketSources.map(item => item.id === source.id ? { ...item, available: false, error: e.message } : item);
              this.scheduleBoardFlush();
            }
            return { source, rows: null };
          }
        }));
        if (!current()) return;
        this.ticketSourcesLoaded = true;
        const selected = this.selectedTicket;
        const failed = new Set(lists.filter(list => list.rows === null).map(list => list.source.id));
        const retained = this.secondaryTickets.filter(t => this.sourceInCatalog(t) &&
          (!exclude || t.status !== 'archived' || failed.has(t.source)));
        const counts = Object.create(null);
        const included = new Set();
        for (const { source, rows, count } of lists) {
          if (rows && exclude && source.kind !== 'server') {
            // The count misses archive moves from rows the response still lists.
            // It also misses moves from rows reported as non-archived after the response.
            counts[source.id] = count;
            if (snapshot.archivedMoves.size) {
              const listed = new Set(rows.map(row => this.ticketKey(row)));
              for (const [key, movedSource] of snapshot.archivedMoves) {
                if (movedSource === source.id && (listed.has(key) || snapshot.nonArchivedAfterReply.has(key))) counts[source.id]++;
              }
            }
          } else if (rows || includedSources.has(source.id)) {
            included.add(source.id);
          } else if (this.secondaryArchivedOmitted(source.id)) {
            counts[source.id] = this.secondaryArchivedCount(source.id);
          }
        }
        includedSources = included;
        this.secondaryArchivedCounts = counts;
        for (const ticket of snapshot.archivedUpdates.values()) {
          if (this.sourceInCatalog(ticket) && !failed.has(ticket.source)) retained.push(ticket);
        }
        const stale = retained.filter(t => failed.has(t.source)).map(t => this.isServer(t) ? { ...t, _boardStale: true } : t);
        this.secondaryTickets = this._mergeSnapshot(lists.flatMap(list => list.rows || []).concat(stale), retained, touched);
        if (this.sourceFilter && this.sourceFilter !== 'primary' && !this.ticketSources.some(source => source.id === this.sourceFilter)) this.sourceFilter = '';
        this._indexSecondary();
        if (this.isSecondary(selected) && !this.sourceInCatalog(selected)) this.closeDetail();
        else this._reconcileSnapshotSelection(this.secondaryTickets, true, touched);
        return { ok: failed.size === 0, unavailable: [...failed] };
      } catch (e) {
        if (current()) this.sourcesError = e.message;
        return { ok: false, error: e.message };
      } finally {
        this._endSnapshot(touched);
        if (sourceSnapshot === snapshot) {
          if (current()) this.scheduleBoardFlush();
          sourceSnapshot = null;
        }
      }
    },

    applySecondaryUpdate(ticket, { cardOnly = false } = {}) {
      if (!this.isSecondary(ticket)) return;
      if (!cardOnly) this._noteReconcileTicket?.(ticket);
      this._touchTicket(ticket);
      const key = this.ticketKey(ticket);
      const idx = this.secondarySlot(ticket);
      const archived = ticket.status === 'archived';
      const wasNonArchived = idx >= 0 && this.secondaryTickets[idx].status !== 'archived';
      if (sourceSnapshot?.exclude) {
        if (!archived) {
          sourceSnapshot.archivedMoves.delete(key);
          if (sourceSnapshot.replies.has(ticket.source)) sourceSnapshot.nonArchivedAfterReply.add(key);
        } else if (wasNonArchived) sourceSnapshot.archivedMoves.set(key, ticket.source);
      }
      if (this.boardScoped) {
        if (idx >= 0) this.secondaryTickets[idx] = this.boardEntry(ticket);
      } else if (archived && (this.secondaryArchivedOmitted(ticket.source) ||
          (!includedSources.has(ticket.source) && (this.isCollapsed('archived') || sourceSnapshot?.exclude)))) {
        // Save updates for the include merge: touched response rows are dropped, and the cache has no replacements.
        if (sourceSnapshot && !sourceSnapshot.exclude) sourceSnapshot.archivedUpdates.set(key, this.boardEntry(ticket));
        if (idx >= 0) this._removeSecondaryRow(ticket, key, idx);
        if (wasNonArchived) this.secondaryArchivedCounts[ticket.source] = this.secondaryArchivedCount(ticket.source) + 1;
      } else {
        sourceSnapshot?.archivedUpdates.delete(key);
        if (idx < 0) {
          const slot = this.secondaryTickets.length;
          this.secondaryTickets.push(this.boardEntry(ticket));
          slots.set(key, slot);
          if (!sourceSlots.has(ticket.source)) sourceSlots.set(ticket.source, new Map());
          sourceSlots.get(ticket.source).set(ticket.id, slot);
          indexedLength++;
        } else this.secondaryTickets[idx] = this.boardEntry(ticket);
      }
      if (this.sameTicket(this.selectedTicket, ticket)) {
        this._selectedTicketUpdateSeq++;
        if (cardOnly) return;
        if (this.editing && this.sourceAvailable(ticket) && !this.editorCanEdit(ticket)) {
          this.closeAgentPickerHost('edit');
          this.flushEditSave();
          this.editing = false;
          this.editingBody = false;
        }
        this.selectedTicket = this._mergeDetailProjection(this.selectedTicket, ticket);
      }
    },

    _removeSecondaryRow(ticket, key, idx) {
      const last = this.secondaryTickets.pop();
      slots.delete(key);
      sourceSlots.get(ticket.source)?.delete(ticket.id);
      if (idx < this.secondaryTickets.length) {
        this.secondaryTickets[idx] = last;
        slots.set(this.ticketKey(last), idx);
        sourceSlots.get(last.source).set(last.id, idx);
      }
      indexedLength--;
    },

    deleteSecondaryTicket(ticket, close = true) {
      this._touchTicket(ticket);
      const key = this.ticketKey(ticket);
      sourceSnapshot?.archivedUpdates.delete(key);
      sourceSnapshot?.archivedMoves.delete(key);
      sourceSnapshot?.nonArchivedAfterReply.delete(key);
      const idx = this.secondarySlot(ticket);
      if (idx >= 0) this._removeSecondaryRow(ticket, key, idx);
      if (close && this._claimKey !== key && this.sameTicket(this.selectedTicket, ticket)) this.closeDetail();
      this.scheduleBoardFlush();
    },

    sourceRelationDraft(ticket = this.selectedTicket) {
      var key = this.ticketKey(ticket);
      return this._sourceRelationDrafts[key] ||= { action: 'dep', targets: '' };
    },

    async saveSourceRelation() {
      var ticket = this.selectedTicket;
      if (!this.isFolder(ticket) || !this.ticketCanEdit(ticket) || this.sourceRelationSubmitting) return false;
      var draft = this.sourceRelationDraft(ticket);
      var ids = draft.targets.split(/[\s,]+/).filter(Boolean);
      var action = draft.action;
      var body = { related: ids };
      if (action === 'parent') body = { parent: ids[0] };
      if (action === 'unparent') body = {};
      if (action === 'children') body = { children: ids };
      if (['dep', 'undep', 'parent'].includes(action) && ids.length !== 1) {
        this.error = 'Enter one ticket ID for this relationship.';
        return false;
      }
      if (['link', 'unlink'].includes(action) && !ids.length) {
        this.error = 'Enter at least one ticket ID.';
        return false;
      }
      this.sourceRelationSubmitting = true;
      try {
        var res = await fetch(this.ticketURL(ticket, '/' + action), {
          method: action === 'children' ? 'PUT' : 'POST',
          headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
        });
        this.checkTicketWriteAuth?.(res);
        var full = await res.json();
        if (!res.ok) throw new Error(full.error || 'Relationship update failed');
        if (!this.sameTicket(full, ticket)) throw new Error('Invalid source ticket response');
        this.applySecondaryUpdate(full);
        this.recomputeBoard();
        draft.targets = '';
        return true;
      } catch (e) { this.error = e.message; return false; }
      finally { this.sourceRelationSubmitting = false; }
    },

    moveRunDestination() {
      return { source: this.transferTarget || 'primary' };
    },

    moveRunConfig() {
      return this.ownerConfig(this.moveRunDestination());
    },

    async openMoveRun(ticket, { origin = globalThis.document?.activeElement, fromBoard = false, destination } = {}) {
      if (destination ? !this.transferMenuChoices(ticket).some(c => c.destination === destination) : !this.ticketCanClaim(ticket)) return;
      if (this.claimSubmitting || this.detailLoading || this.interactionOwner()) return;
      this.closeMoveRun(false);
      const seq = ++moveRunSequence;
      const navigation = this._navigationSeq;
      const focusBefore = globalThis.document?.activeElement;
      const current = () => seq === moveRunSequence && navigation === this._navigationSeq && !this._appDestroyed;
      this.detailMenuOpen = false;
      this.closeRunConfirm(false);
      this.closeAgentPicker(false);
      moveRunOrigin = origin;
      moveRunFromBoard = fromBoard;
      this.moveRunLoading = true;
      this.transferTarget = destination;
      this.moveRunTicket = ticket;
      if (this.isMobile || fromBoard || destination) {
        this.rememberDialogTrigger('move-run', origin);
        this.moveRunModal = true;
      }
      try {
        const key = this.ticketKey(ticket);
        const blocked = destination && this.transferBlockReason(ticket);
        if (blocked) throw new Error(blocked);
        if (!await this.lifecycleDraftBarrier(key)) throw new Error('Save the latest ticket changes before moving it.');
        if (!current()) return;
        if (destination) {
          if (this._noteHasTail(key)) await this._noteWaitForTail(key);
          if (!current()) return;
          if (destination !== 'primary') await this.loadOwnerConfig(this.moveRunDestination(), { fresh: true });
          else if (!this.configCache) await this.loadConfigCache({ current });
          if (!current()) return;
          if (ticket.invocation_id) this.moveRunInvocation = ticket.invocation_id;
          else await this.previewTransfer(current);
          return;
        }
        const fresh = await this._readRunPreview(ticket);
        if (!current()) return;
        if (!this.sameTicket(fresh, ticket) || !fresh.revision) throw new Error('Could not verify the source ticket.');
        if (!this.ticketCanClaim(fresh)) throw new Error(fresh.refusal_reason || 'This ticket can’t be moved here.');
        if (this.sameTicket(this.selectedTicket, ticket) && fresh.revision !== this.selectedTicket.revision) {
          throw new Error('The source ticket changed. Refresh it before moving it here.');
        }
        if (!this.configCache && fresh.kontora && fresh.kind !== 'epic') {
          await this.loadConfigCache({ current });
          if (!current()) return;
        }
        this.moveRunReviewed = fresh;
        this.resetMoveRunSettings();
      } catch (e) {
        if (current()) this.moveRunError = e.message;
      } finally {
        if (current()) {
          this.moveRunLoading = false;
          await this.$nextTick();
          const active = globalThis.document?.activeElement;
          if (current() && (active === focusBefore || active === this.$refs.moveRunCancel)) {
            const view = this.moveRunView();
            const target = !view.canMove ? this.$refs.moveRunCancel
              : view.canRun ? this.$refs.moveRunPrimary : this.$refs.moveRunOnly;
            target?.focus({ preventScroll: true });
          }
        }
      }
    },

    async prepareMoveRun() {
      const ticket = this.moveRunTicket;
      const destination = this.transferTarget;
      const invocation = this.moveRunInvocation;
      if (!invocation || this.moveRunLoading || this.claimSubmitting || this.moveRunError || !this.canTransferTo(ticket, destination)) return;
      const seq = moveRunSequence;
      const navigation = this._navigationSeq;
      const current = () => seq === moveRunSequence && navigation === this._navigationSeq && !this._appDestroyed;
      this.moveRunLoading = true;
      try {
        await this.transferRequest('prepare', { source: ticket.source || 'primary', destination, id: ticket.id, invocation_id: invocation });
        if (!current()) return;
        // The owner's ticket update can arrive during the refresh and supersede it.
        const fresh = await this._lifecycleRefresh(ticket) || this.lifecycleResolve(ticket);
        if (!current()) return;
        if (!fresh || fresh.invocation_id || fresh.status !== 'open' || !this.canTransferTo(fresh, destination)) {
          throw new Error('Could not verify the stopped run. Reopen the ticket and review the move again.');
        }
        this.moveRunTicket = fresh;
        this.moveRunInvocation = '';
        await this.previewTransfer(current);
      } catch (e) {
        if (current()) this.moveRunError = e.message;
      } finally {
        if (current()) this.moveRunLoading = false;
      }
    },

    closeMoveRun(restoreFocus = false) {
      if (!this.moveRunTicket) return;
      ++moveRunSequence;
      const origin = moveRunOrigin;
      const modal = this.moveRunModal;
      this.closeAgentPickerHost('move');
      this.moveRunModal = false;
      this.moveRunTicket = null;
      this.moveRunInvocation = '';
      this.moveRunReviewed = null;
      this.transferTarget = null;
      this.transferReview = null;
      this.moveRunDraft = null;
      this.moveRunEditing = false;
      this.moveRunLoading = false;
      this.moveRunError = '';
      this.moveRunValidationError = '';
      moveRunOrigin = null;
      moveRunFromBoard = false;
      if (restoreFocus && !modal) this.restoreUiFocus(origin);
    },

    resetMoveRunSettings() {
      const { notify, notify_channels, ...settings } = savedMoveSettings(this.moveRunReviewed);
      const config = this.moveRunConfig();
      this.moveRunDraft = { ...settings, notifyFollowsDefaults: notify === null,
        notify: (notify ?? this.projectForPath(settings.path, config)?.notify ?? config?.default_notify ?? []).slice(),
        notifyChannels: notify_channels.slice() };
      this.moveRunValidationError = '';
    },

    moveRunChanges() {
      const draft = this.moveRunDraft;
      if (!draft) return {};
      const saved = savedMoveSettings(this.moveRunReviewed);
      return Object.fromEntries(Object.entries({
        pipeline: draft.pipeline, agent: draft.agent, path: draft.path,
        branch: draft.branch === saved.branch ? saved.branch : draft.branch.trim(),
        base_branch: draft.base_branch === saved.base_branch ? saved.base_branch : draft.base_branch.trim(),
        notify: draft.notifyFollowsDefaults ? null : draft.notify, notify_channels: draft.notifyChannels,
      }).filter(([key, value]) => JSON.stringify(value) !== JSON.stringify(saved[key])));
    },

    async toggleMoveRunEdit() {
      this.closeAgentPickerHost('move');
      if (this.transferTarget) this.moveRunValidationError = '';
      if (this.transferTarget && this.moveRunEditing && !this.transferReviewed()) {
        const seq = moveRunSequence;
        const current = () => seq === moveRunSequence && !this._appDestroyed;
        this.moveRunLoading = true;
        try {
          await this.previewTransfer(current);
          if (!current()) return;
        } catch (e) {
          if (current()) this.moveRunValidationError = e.message;
          return;
        } finally {
          if (current()) this.moveRunLoading = false;
        }
      }
      this.moveRunEditing = !this.moveRunEditing;
      if (this.moveRunEditing) {
        await this.$nextTick();
        this.$refs.moveRunWorkflow?.focus({ preventScroll: true });
      }
    },

    moveRunPathChanged() {
      const draft = this.moveRunDraft;
      const config = this.moveRunConfig();
      if (draft.notifyFollowsDefaults) draft.notify = (this.projectForPath(draft.path, config)?.notify ?? config?.default_notify ?? []).slice();
    },

    moveRunView() {
      const transfer = !!this.transferTarget;
      const changes = this.moveRunChanges();
      const verified = transfer && this.transferReviewed(changes);
      const reviewed = verified ? this.transferReview.ticket : this.moveRunReviewed;
      const config = this.moveRunConfig();
      const preview = reviewed?.run_preview;
      const epic = reviewed?.kind === 'epic';
      const draft = this.moveRunDraft;
      const settings = !!reviewed?.kontora && !epic;
      const pipelines = config?.pipelines || [];
      const stored = this.moveRunReviewed ? savedMoveSettings(this.moveRunReviewed).pipeline : '';
      const storedOption = config && stored && !pipelines.includes(stored) ? stored : '';
      const missing = !!storedOption && draft?.pipeline === storedOption;
      const setup = !!reviewed && !epic && (!settings || missing);
      const name = draft?.pipeline || '';
      const info = config?.pipeline_infos?.find(row => row.name === name);
      const changed = key => !verified && Object.hasOwn(changes, key);
      const stages = !missing && !changed('pipeline') && !preview?.error ? preview?.stages || []
        : info?.graph_definition?.entry ? [info.graph_definition.entry] : info?.stages || [];
      const previewChanged = ['pipeline', 'agent', 'path', 'branch', 'base_branch'].some(changed);
      const error = settings && !setup && (this.ticketRunInputBlock({ ...reviewed, ...this.moveRunDestination(), pipeline: name }) ||
        (draft.agent && config?.agents && !config.agents.includes(draft.agent) ? `Agent ${draft.agent} is not configured on ${this.sourceName(this.moveRunDestination())}.` : '') ||
        (!draft?.path.trim() ? 'Set a repository path to run here.' : '') ||
        (!previewChanged && (preview?.error || (!preview ? 'Could not read the saved run settings.' : ''))));
      const rows = settings ? [
        ['workflow', name || 'none', 'pipeline'],
        ['agent', !changed('agent') && !changed('pipeline') ? preview?.agent || this.agentPickerLabel('move') : this.agentPickerLabel('move'), 'agent'],
        ['branch', draft.branch || (!changed('path') && !changed('branch') ? preview?.branch : '') || 'automatic', 'branch'],
        ['repo', changed('path') ? draft.path : preview?.repo || draft.path, 'path'],
        ['base', draft.base_branch, 'base_branch'],
        ['starts', verified && runCheckoutStart(reviewed), 'starts'],
        ['notify', draft.notifyFollowsDefaults ? 'inherit' : this.formSettings(config).notifyLabel(draft), 'notify'],
      ].filter(([, value]) => value) : [];
      return { settings, changes, storedOption, missing, stages, rows, error, setup, epic,
        kind: setup ? '' : previewChanged ? runPreviewKind({ stages, kind: info?.graph_definition ? 'graph' : '' }) : runPreviewKind(preview),
        canMove: !!reviewed && !this.moveRunError && !this.moveRunLoading && (transfer
          ? verified && !this.moveRunEditing && this.canTransferTo(this.moveRunTicket, this.transferTarget)
          : this.ticketCanClaim(reviewed)),
        canRun: !!reviewed && !error && !epic && (setup || settings),
        warnings: reviewed?.claim_warnings || [], blockers: reviewed?.blockers || [] };
    },

    async confirmMoveRun(run) {
      const view = this.moveRunView();
      if (!view.canMove || (run && !view.canRun) || this.moveRunLoading || this.claimSubmitting) return;
      const seq = moveRunSequence;
      this.moveRunValidationError = '';
      if (this.transferTarget) return this.confirmTransfer({ run, setup: view.setup, fromBoard: moveRunFromBoard,
        current: () => seq === moveRunSequence && !this._appDestroyed });
      const ok = await this.claimTicket(this.moveRunReviewed, { run, setup: view.setup, fromBoard: moveRunFromBoard,
        settings: Object.keys(view.changes).length ? view.changes : undefined,
        confirmCurrent: () => seq === moveRunSequence });
      if (!ok && seq === moveRunSequence) {
        if (!this.moveRunValidationError) this.moveRunError = this.error || 'The ticket was not moved. Close this dialog and try again.';
        this.error = null;
        await this.$nextTick();
        if (seq === moveRunSequence) this.$refs.moveRunCancel?.focus({ preventScroll: true });
      }
      return ok;
    },

    async claimTicket(ticket = this.selectedTicket, { run = false, setup = false, settings, fromBoard = false, confirmCurrent } = {}) {
      if (!this.ticketCanClaim(ticket) || this.claimSubmitting) return false;
      var key = this.ticketKey(ticket);
      const navigation = this._navigationSeq;
      this.error = null;
      this.claimSubmitting = true;
      this.claimRun = run;
      this._claimKey = key;
      try {
        this.closeAgentPickerHost('edit');
        this.closeAgentPickerHost('move');
        if (!confirmCurrent && !this.sameTicket(this.selectedTicket, ticket)) {
          if (this.isMobile) await this.openMobileTicket(ticket);
          else await this.selectTicket(ticket);
        }
        const selected = this.sameTicket(this.selectedTicket, ticket);
        if (!confirmCurrent && !selected) return false;
        if (selected && !await this.flushEditSave()) return false;
        await this._waitEditorSaves(key);
        var state = this._editorSaves[key];
        if (state && (state.pending || state.failed || !this._sameEditorDraft(state.draft, state.ack))) return false;
        if ((selected && !this.sameTicket(this.selectedTicket, ticket)) ||
            (confirmCurrent && (!confirmCurrent() || navigation !== this._navigationSeq))) return false;
        var current = selected ? this.selectedTicket : ticket;
        if (!this.ticketCanClaim(current)) return false;
        if (selected && this.editing && state) {
          if (!this._sameEditorDraft(this._ordinaryEditorDraft(), state.ack)) return false;
          if (this.descriptionText(current) !== state.ack.description || current.revision !== state.sourceRevision) {
            this.error = 'The source description changed. Reopen the ticket before moving it here.';
            return false;
          }
        }
        if (confirmCurrent && current.revision !== ticket.revision) {
          this.error = 'The source ticket changed. Review it again before moving it here.';
          return false;
        }
        var res = await fetch(this.ticketURL(current, '/claim'), {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ revision: current.revision, settings }),
        });
        this.checkTicketWriteAuth?.(res);
        var full = await res.json();
        if (!res.ok) {
          const error = full.error || 'Could not move the ticket here';
          if (settings && res.status === 400 && confirmCurrent?.()) {
            this.moveRunValidationError = error;
            return false;
          }
          throw new Error(error);
        }
        if (this.isSecondary(full) || full.id !== ticket.id) throw new Error('Unexpected response when moving the ticket here');
        this.deleteSecondaryTicket(ticket, false);
        delete this._editorSaves[key];
        this.applyTicketUpdate(full);
        this.recomputeBoard();
        const viewingSource = this.sameTicket(this.selectedTicket, ticket);
        const sameNavigation = navigation === this._navigationSeq;
        const openPrimary = !fromBoard && (viewingSource ||
          (confirmCurrent && sameNavigation && !this.selectedTicket && !this.selectedEpic));
        if (this.sameTicket(this.moveRunTicket, ticket)) this.closeMoveRun(false);
        if (viewingSource) {
          this.editing = false;
          this.closeDetail(!openPrimary);
        }
        if (openPrimary) {
          if (this.isMobile) await this.openMobileTicket(full);
          else await this.selectTicket(full);
        }
        if (run && full.kontora && !setup) {
          // The claim previews edited settings on the destination. Keep the
          // reviewed inputs and blockers until the fresh pre-queue check.
          const expected = settings ? { ...ticket, ...settings, run_preview: full.run_preview } : ticket;
          const reviewKey = moveRunReviewKey(expected, settings?.agent ?? savedMoveSettings(ticket).agent);
          const result = await this.dispatchLifecycle(full, 'queue-saved', { suppressToast: true, reviewedTicket: full,
            validateBeforeWrite: async current => {
              if (!expected.run_preview || expected.run_preview.error) return false;
              const fresh = await this._readRunPreview(current);
              return this.sameTicket(fresh, full) && this._lifecycleCanQueueSaved(fresh) &&
                !!fresh.run_preview && moveRunReviewKey(fresh) === reviewKey;
            },
          });
          if (result.outcome === 'success') this.showToast(ticket.id + ': Moved here. ' + (full.blockers?.length ? 'Queued.' : 'Run requested.'));
          else this.error = 'Ticket moved here. ' + (result.outcome === 'obsolete'
            ? 'Run settings changed. Review them before starting the ticket.' : result.error || 'Could not request the run.');
        } else {
          this.showToast(ticket.id + ': Moved here');
          if (run && ((fromBoard && sameNavigation) || this.sameTicket(this.selectedTicket, full)) && this.needsInitModal(full)) {
            // A scoped board lists the claimed ticket only after its next read.
            await this.openInitModal(full, this.lifecycleCommand(full, 'initialize', full), { chooseWorkflow: setup && full.kontora });
          }
        }
        return true;
      } catch (e) {
        this.error = e.message;
        return false;
      } finally {
        this.claimSubmitting = false;
        this.claimRun = false;
        this._claimKey = null;
      }
    },
  };
}
