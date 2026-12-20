import { searchTiming } from './search_timing.js';

const REF_BATCH_MAX = 64;
const REF_CACHE_MAX = 1024;
const LOOKUP_DEBOUNCE_MS = 100;

function lookupIdentity(ref) {
  return { source: ref.source || 'primary', id: ref.id };
}

function lookupKey(ref) {
  return JSON.stringify([ref.source || 'primary', ref.id]);
}

function validRef(ref) {
  return [ref?.id, ref?.source || 'primary'].every(value => typeof value === 'string' &&
    value.length > 0 && value.length <= 255 && value !== '.' && !value.includes('..') && !/[\\/\0]/.test(value));
}

// Search results belong to a surface, not the board. Only short ref rows are
// shared between surfaces; a missing ref is cached too until invalidation.
export function kontoraTicketLookup() {
  const requests = new Map();
  const searches = new Map();
  const refs = new Map();
  const pending = new Map();
  let refFlush = false;
  let proseQueued = 0;
  let refreshTimer = null;
  let refreshRail = false;

  return {
    _ticketLookupRefVersion: 0,
    _ticketLookupRefEpoch: 0,

    async ticketLookupRequest(body, { current = () => true, controller = new AbortController() } = {}) {
      const alive = () => !this._appDestroyed && !controller.signal.aborted && current();
      const read = async signal => {
        if (!alive()) return null;
        const res = await fetch('/api/tickets/lookup', {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), signal,
        });
        if (!alive()) return null;
        if (!res.ok) {
          if (res.status === 401) this.requireBoardSignIn?.(res);
          throw Object.assign(new Error('Could not look up tickets.'), { status: res.status });
        }
        const data = await res.json();
        return alive() ? data : null;
      };
      return this.ticketRead ? this.ticketRead(read, controller) : read(controller.signal);
    },

    ticketLookupCancel(channel) {
      const request = requests.get(channel);
      if (!request) return;
      requests.delete(channel);
      clearTimeout(request.timer);
      request.controller.abort();
    },

    // Only the latest request for a surface can apply, even when fetch has
    // already returned or a test/runtime transport ignores the abort signal.
    ticketLookupRun(channel, body, { current = () => true, apply, fail, debounce = false, searchText } = {}) {
      this.ticketLookupCancel(channel);
      let delay = debounce ? LOOKUP_DEBOUNCE_MS : 0;
      let search;
      // Keep the full delay for a bare @ so the first letter can replace the unfiltered search.
      if (debounce && searchText) {
        if (!searches.has(channel)) searches.set(channel, searchTiming(LOOKUP_DEBOUNCE_MS));
        search = searches.get(channel);
        delay = search.delay(searchText);
      }
      const request = { controller: new AbortController(), timer: null };
      requests.set(channel, request);
      const owns = () => requests.get(channel) === request && current();
      const run = async () => {
        try {
          if (!owns() || this.needsAuth) return;
          const recordTime = search?.begin();
          const data = await this.ticketLookupRequest(body, { current: owns, controller: request.controller });
          if (data && owns()) {
            recordTime?.();
            apply?.(data);
          }
        } catch (e) {
          if (owns() && !this._appDestroyed && !request.controller.signal.aborted) fail?.(e);
        } finally {
          if (requests.get(channel) === request) requests.delete(channel);
        }
      };
      if (delay) request.timer = setTimeout(run, delay);
      else return run();
    },

    ticketLookupSearch(channel, text, { scope, epicID, limit, ...callbacks }) {
      const parsed = this.prepareFilterQuery(this.parseFilterQuery(text));
      const filters = {};
      for (const key of ['project', 'agent', 'epic', 'machine']) {
        if (parsed[key].length) filters[key] = parsed[key];
      }
      if (parsed.is.length) filters.is = parsed.is.map(term => term.value);
      if (parsed.timeBounds.length) {
        filters.active = parsed.timeBounds.map(({ start, end }) => ({
          ...(Number.isFinite(start) ? { start } : {}), ...(Number.isFinite(end) ? { end } : {}),
        }));
      }
      return this.ticketLookupRun(channel, {
        mode: 'search', scope, limit, query: parsed.text, filters, ...(epicID ? { epic_id: epicID } : {}),
      }, { ...callbacks, searchText: text });
    },

    async ticketLookupRefs(identities, options) {
      const wanted = new Map();
      for (const ref of identities) if (validRef(ref)) wanted.set(lookupKey(ref), lookupIdentity(ref));
      if (!wanted.size) return [];
      const data = await this.ticketLookupRequest({ mode: 'refs', refs: [...wanted.values()] }, options);
      if (!data) return null;
      if (!Array.isArray(data.tickets)) throw new Error('Invalid ticket reference response.');
      return data.tickets.filter(row => row?.source && row.status && wanted.has(lookupKey(row)));
    },

    // Synchronous for reactive renderers. A drain fetches queued refs in
    // batches of up to 64 and notifies renderers as results arrive.
    ticketLookupRef(ref, request = true, attempts) {
      void this._ticketLookupRefVersion;
      if (!validRef(ref) || this._appDestroyed || this.needsAuth) return null;
      const key = lookupKey(ref);
      const cached = refs.get(key);
      const existing = cached || pending.get(key);
      if (existing) attempts?.set(ref.id, existing.token);
      if (cached) {
        // Recently rendered refs outlive historical panes in the bounded cache.
        refs.delete(key);
        refs.set(key, cached);
        return cached.row;
      }
      if (!request || existing) return null;
      const seen = attempts?.get(ref.id);
      if (seen?.key === key && !seen.invalidated) return null;
      // Remember even refs denied by the shared drain budget. Rerenders of
      // unchanged content must not refill the queue after a batch or eviction.
      const token = { key };
      attempts?.set(ref.id, token);
      if (pending.size >= REF_CACHE_MAX || (attempts && proseQueued >= REF_CACHE_MAX)) return null;
      if (attempts) ++proseQueued;
      pending.set(key, { identity: lookupIdentity(ref), token });
      if (!refFlush) {
        refFlush = true;
        void Promise.resolve().then(() => this._ticketLookupFlushRefs());
      }
      return null;
    },

    async _ticketLookupFlushRefs() {
      try {
        while (pending.size && !this._appDestroyed && !this.needsAuth) {
          const batch = [...pending.entries()].slice(0, REF_BATCH_MAX);
          const current = () => batch.some(([key, entry]) => pending.get(key) === entry);
          const rows = await this.ticketLookupRefs(batch.map(([, entry]) => entry.identity), { current });
          if (rows === null) continue;
          const byKey = new Map(rows.map(row => [lookupKey(row), row]));
          let applied = false;
          for (const [key, entry] of batch) {
            if (pending.get(key) !== entry) continue;
            pending.delete(key);
            refs.set(key, { row: byKey.get(key) || null, token: entry.token });
            applied = true;
          }
          while (refs.size > REF_CACHE_MAX) refs.delete(refs.keys().next().value);
          if (applied) ++this._ticketLookupRefVersion;
        }
      } catch (_) {
        // Don't cache transport failures as missing records. Unchanged prose
        // waits for a global refresh (such as reconnect) before retrying.
        pending.clear();
      } finally {
        refFlush = false;
        proseQueued = 0;
        if (this.needsAuth || this._appDestroyed) pending.clear();
      }
    },

    // Invalidate one identity or, with no identity, all cached and queued refs.
    ticketLookupRefresh(ref) {
      if (this._appDestroyed) return;
      if (ref?.id) {
        const key = lookupKey(ref);
        const entry = refs.get(key) || pending.get(key);
        if (entry) {
          entry.token.invalidated = true;
          refs.delete(key);
          pending.delete(key);
          ++this._ticketLookupRefVersion;
        }
      } else {
        refs.clear();
        pending.clear();
        proseQueued = 0;
        ++this._ticketLookupRefEpoch;
        ++this._ticketLookupRefVersion;
      }
      refreshRail = !globalThis.document?.hidden;
      if (!refreshRail) this._epicRefreshRail?.();
      if (refreshTimer !== null) return;
      refreshTimer = setTimeout(() => {
        refreshTimer = null;
        if (this._appDestroyed || this.needsAuth) return;
        this.paletteRefreshLookup?.();
        this.assistantRefreshMentions?.();
        this.epicRefreshLookup?.({ rail: refreshRail });
        this.settingsRefreshTicketCounts?.();
        this.createRefreshParentLookup?.();
      }, LOOKUP_DEBOUNCE_MS);
    },

    ticketLookupDispose() {
      clearTimeout(refreshTimer);
      refreshTimer = null;
      for (const channel of requests.keys()) this.ticketLookupCancel(channel);
      searches.clear();
      pending.clear();
      refs.clear();
    },
  };
}
