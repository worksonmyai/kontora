import { activityPage } from './activity_pages.js';

const pageSize = 100;
const maxPages = 20;
const raw = value => globalThis.Alpine?.raw ? Alpine.raw(value) : value;

// Keep the server pages separate from the visible list. Pending restores and
// SSE patches can change local positions without changing the last revision.
export async function archiveWindowRead(app, query, previous, append, signal, current) {
  const known = raw(previous)?.parts || [];
  const parts = append ? known.slice() : [];
  let snapshot = append ? previous.snapshot : '';
  let offset = append ? previous.offset : 0;
  let result;
  do {
    const pages = Math.min(maxPages, Math.max(1, Math.ceil((app.archiveWindow - offset) / pageSize)));
    const start = offset / pageSize;
    const revisions = Array.from({ length: pages }, (_, i) => known[start + i]?.revision || '');
    const body = { ...query, offset, pages };
    if (revisions.some(Boolean)) body.revisions = revisions;
    if (snapshot) body.snapshot = snapshot;
    result = await app.readTicketJSON('/api/archive/query', signal, 'Could not load Archive.', current, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
    });
    if (!current()) return;
    if (!result.snapshot || (snapshot && result.snapshot !== snapshot) || !Array.isArray(result.pages) ||
        (!result.pages.length && offset < result.shown) || result.pages.length > pages) return;
    snapshot = result.snapshot;
    for (const page of result.pages) {
      const cached = known[parts.length];
      const part = page.unchanged ? cached : page;
      if (!page.revision || part?.revision !== page.revision || page.offset !== offset || part.offset !== offset ||
          part.tickets?.length !== Math.min(pageSize, result.shown - offset)) return;
      parts.push(part);
      offset += part.tickets.length;
    }
    if (result.next_offset !== (offset < result.shown ? offset : 0)) return;
  } while (offset < app.archiveWindow && offset < result.shown);
  const { total, shown, facets } = result;
  return { parts, total, shown, facets, offset, snapshot };
}

export function archiveWindowRows(current, result, restoring) {
  const old = raw(current);
  const byID = new Map(old.map(row => [row.id, row]));
  const rows = [], seen = new Set(), hidden = new Set();
  for (const page of result?.parts || []) {
    for (const row of page.tickets) {
      seen.add(row.id);
      if (restoring.has(row.id)) {
        hidden.add(row.id);
        continue;
      }
      const prior = byID.get(row.id);
      // A replacement page can include 99 unchanged rows. Retain their Alpine bindings.
      rows.push(prior === row || (prior && JSON.stringify(prior) === JSON.stringify(row)) ? prior : row);
    }
  }
  if (!result || seen.size !== result.offset) throw Object.assign(new Error('Archive changed. Retry the search.'), { status: 409 });
  const changed = rows.length !== old.length || rows.some((row, i) => row !== old[i]);
  return { rows: changed ? rows : null, hidden };
}

export function archiveChunks(rows) {
  const chunks = [];
  for (let i = 0; i < rows.length; i += 40) chunks.push(rows.slice(i, i + 40));
  return chunks;
}

export function archiveChunk(el) {
  const root = el.closest('.archive-table-scroll, .mobile-management-page');
  // WebKit can move a bottom-aligned list up by one chunk during a spacer
  // swap even though the final scroll height is unchanged.
  const keepBottom = () => {
    if (!root) return;
    const bottom = root.scrollHeight - root.clientHeight;
    if (bottom <= 0 || Math.abs(root.scrollTop - bottom) > 1) return;
    Alpine.nextTick(() => {
      if (root.isConnected && root.scrollHeight - root.clientHeight === bottom) root.scrollTop = bottom;
    });
  };
  return activityPage(root, keepBottom, keepBottom);
}

export function archiveAnchor(app) {
  if (!app.archiveRows.length || !app.$nextTick) return;
  const root = app.isMobile ? app.$refs?.archiveMobileList?.closest('.mobile-management-page') : app.$refs?.archiveList;
  if (!root) return;
  const focus = document.activeElement?.closest('[data-archive-id]');
  if (!root.scrollTop && !focus) return;
  const top = root.getBoundingClientRect().top;
  const row = focus && root.contains(focus) ? focus : [...root.querySelectorAll('[data-archive-id]')]
    .find(el => el.getBoundingClientRect().bottom > top);
  if (!row) return;
  const id = row.dataset.archiveId;
  const y = row.getBoundingClientRect().top;
  const focused = row.contains(document.activeElement) ? document.activeElement.dataset.act || 'title' : '';
  app.archiveAnchorID = id;
  return () => app.$nextTick(() => {
    if (app.archiveAnchorID !== id) return;
    app.archiveAnchorID = '';
    if (!root.isConnected) return;
    const target = [...root.querySelectorAll('[data-archive-id]')].find(el => el.dataset.archiveId === id);
    if (target) {
      root.scrollTop += target.getBoundingClientRect().top - y;
      if (focused && document.activeElement === document.body) {
        const selector = focused === 'title' ? 'button' : `[data-act="${focused}"]`;
        target.querySelector(selector)?.focus({ preventScroll: true });
      }
    }
  });
}
