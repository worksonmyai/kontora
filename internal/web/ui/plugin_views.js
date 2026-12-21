export const ticketKinds = ['ticket_tab', 'ticket_panel', 'workflow_evidence'];

const tones = new Map([['ok', 'text-ok'], ['warn', 'text-warn'], ['error', 'text-err']]);
const tone = c => tones.get(c.tone) || 'text-tx-2';
const caption = c => [c.label, c.text, c.value].filter(Boolean).join(' ');
const controlClass = 'min-h-11 px-3 py-1 rounded-md border border-edge-input text-accent hover:bg-surface-800';
const types = new Set(['text', 'badge', 'stat', 'table', 'chart', 'ticket_list', 'key_value', 'progress', 'link', 'button', 'form']);
const richTypes = new Set(['section', 'tabs', 'tab', 'timeline', 'event', 'code', 'diff']);
const controlKinds = ['page', 'queue', ...ticketKinds];
const isControl = c => c.type === 'button' || c.type === 'form';
const allowed = (view, id) => view.commands?.includes(id) && id.split('/')[0] === view.id.split('/')[0];
const inspectedControls = view => view.query || view.features?.some(feature => feature === 'view_controls' || feature === 'rich_views');
const implicitActions = view => !view.features?.length && ['queue', 'command_menu'].includes(view.kind);

export function reviewView(view) {
  return view.kind === 'workflow_evidence' && Array.isArray(view.features) && view.features.length === 2 &&
    view.features.includes('view_controls') && view.features.includes('review_report');
}

export function reviewReportID(app) {
  const ticket = app.selectedTicket;
  if (app.currentView !== 'board' || !ticket?.id || (ticket.source || 'primary') !== 'primary' ||
      (app.isMobile ? app.detailTab : app.activeTab) !== 'diff' || app.needsAuth || app._appDestroyed) return '';
  if (!app.selectedReviewScope || app.selectedReviewScope !== app.reviewScope()) return '';
  return typeof app.selectedReviewID === 'string' ? app.selectedReviewID : '';
}

export function currentReview(app, model) {
  return !!model?.reportID && model.reportID === reviewReportID(app) && model.reviewScope === app.selectedReviewScope &&
    model.requestTickets[0] === app.selectedTicket.id;
}

export function supportedView(view, owner = 'primary') {
  const features = view.features || [];
  if (!Array.isArray(features) || new Set(features).size !== features.length) return false;
  if (view.query || view.toolbar) {
    if (owner !== 'primary' || view.kind !== 'page') return false;
    if (view.query) {
      const { filters = [], sort = [], page_size } = view.query;
      if (!Number.isInteger(page_size) || page_size < 1 || page_size > 100 ||
          !Array.isArray(filters) || !filters.every(key => ['text', 'project', 'status'].includes(key)) ||
          !Array.isArray(sort) || !sort.every(key => ['title', 'created_at'].includes(key))) return false;
    }
  }
  return (owner === 'primary' && reviewView(view)) || features.every(feature => {
    if (feature === 'view_controls') return controlKinds.includes(view.kind);
    if (owner !== 'primary') return false;
    if (feature === 'view_queries') return !!view.query;
    return feature === 'rich_views' && ['page', 'ticket_tab'].includes(view.kind);
  });
}

function check(ok) {
  if (!ok) throw new Error('The plugin returned an invalid view.');
}

function checkText(text) {
  check(typeof text === 'string' && text.length <= 4096 && !/[\p{C}\p{Zl}\p{Zp}]|<[a-z!?/]|\b(?:javascript|vbscript)\s*:/iu.test(text));
}

// Mirror the rich component grammar at the DOM boundary. Only code permits tabs and line breaks.
function richText(text, code = false) {
  check(typeof text === 'string');
  checkText(code ? text.replace(/[\n\t]/g, ' ') : text);
  check(!/\bfile:|[/\\]\.\.[/\\]|(?:^|[\s"'`=(])(?:\/[^\s/]|\/\/[^\s/]+\/|\\\\|[a-z]:[/\\]|~[/\\]|\.{1,2}[/\\])/iu.test(text));
}

function checkRich(c) {
  richText(c.label ?? '');
  check(Object.keys(c).every(key => ['type', 'label', 'ticket', 'tone', 'text', 'lines', 'children'].includes(key)));
  if (c.type === 'code') {
    richText(c.text, true);
    check(c.text.trim() && !c.children);
    return;
  }
  check(!c.text);
  if (c.type === 'diff') {
    check(!c.children && Array.isArray(c.lines) && c.lines.length && c.lines.length <= 200);
    for (const line of c.lines) {
      check(Object.keys(line).length === 2 && ['context', 'add', 'remove'].includes(line.kind));
      richText(line.text);
    }
    return;
  }
  check(c.children?.length && (c.label?.trim() || (['tabs', 'timeline'].includes(c.type) && !c.label)));
}

function checkPage(view, page) {
  if (!view.query) return check(page === undefined);
  check(page?.query && typeof page.query === 'object' && !Array.isArray(page.query));
  check(Object.keys(page).every(key => ['query', 'total', 'next', 'snapshot'].includes(key)));
  check(Number.isSafeInteger(page.total) && page.total >= 0 && validTargetRevision(page.snapshot));
  if (page.next !== undefined) check(validTargetRevision(page.next));
  for (const [key, value] of Object.entries(page.query)) {
    check(typeof value === 'string' && (key === 'cursor' || view.query.filters?.includes(key) ||
      (key === 'sort' && view.query.sort?.includes(value))));
  }
}

function checkLink(raw) {
  checkText(raw);
  check(/^https:\/\//.test(raw) && !/[\\<>"\s?]/.test(raw));
  const url = new URL(raw);
  check(url.protocol === 'https:' && url.hostname && !url.username && !url.password);
  checkText(decodeURIComponent(url.pathname));
  checkText(decodeURIComponent(url.hash));
}

function checkControl(c) {
  for (const map of [c.preset, c.choices]) {
    if (map !== undefined) check(map && typeof map === 'object' && !Array.isArray(map));
  }
  for (const value of Object.values(c.preset || {})) {
    if (typeof value === 'string') checkText(value);
    else check(typeof value === 'boolean' || Number.isSafeInteger(value));
  }
  for (const [name, options] of Object.entries(c.choices || {})) {
    check(!Object.hasOwn(c.preset || {}, name));
    check(Array.isArray(options) && options.length && new Set(options).size === options.length);
    for (const option of options) {
      checkText(option);
      check(option.trim());
    }
  }
  if (c.disabled_reason !== undefined) {
    checkText(c.disabled_reason);
    check(c.disabled_reason.trim());
  }
}

// Keep provider data out of Alpine expressions. The DOM holds an index into
// the view snapshot, not the command arguments.
export function pluginProjection(view, data, tickets = [], reportID = '', reviewScope) {
  const rows = [];
  const ids = new Set();
  const controls = new Map();
  const actions = [];
  check(supportedView(view));
  checkPage(view, data.page);
  if (reviewView(view)) check(typeof reportID === 'string' && reportID && tickets.length === 1);
  else check(!reportID);
  if (data.expires_at !== undefined) check(reportID && Number.isSafeInteger(data.expires_at) && data.expires_at > 0);
  const expiresAt = (data.expires_at || 0) * 1000;
  const extended = view.features?.includes('view_controls');
  function register(c, ticket) {
    check(isControl(c) && allowed(view, c.command));
    if (reportID) check(typeof c.report_binding === 'string' && c.report_binding.trim());
    if (!controls.has(c.command)) controls.set(c.command, new Set());
    controls.get(c.command).add(ticket);
    if (!inspectedControls(view)) return;
    checkControl(c);
    return actions.push({ control: c, ticket }) - 1;
  }
  let count = 0;
  function visit(components, depth, parent, container, path = '') {
    check(Array.isArray(components) && (!components.length || depth <= 4));
    const indices = [];
    for (const c of components) {
      check(++count <= 256 && c && c.row === undefined);
      check((container === 'tabs') === (c.type === 'tab') && (container === 'timeline') === (c.type === 'event'));
      if (c.lines !== undefined) check(c.type === 'diff');
      if (richTypes.has(c.type)) {
        check(view.features?.includes('rich_views'));
        checkRich(c);
      } else check(types.has(c.type));
      if (c.preset !== undefined || c.choices !== undefined || c.disabled_reason !== undefined) check(extended && isControl(c));
      if (c.actions !== undefined || c.searchable !== undefined || c.sortable !== undefined || c.page_size !== undefined) check(extended && c.type === 'table');
      for (const text of [c.label, c.value, c.ticket]) if (text != null) checkText(text);
      if (c.type !== 'code' && c.text != null) checkText(c.text);
      const ticket = c.ticket || parent;
      if (ticket && tickets.length) check(tickets.includes(ticket));
      if (view.kind === 'card_badge') check(ticket);
      const item = { ...c, ticket, depth };
      if (isControl(c)) item.controlIndex = register(c, ticket);
      if (c.type === 'link') checkLink(c.url);
      if (c.type === 'progress') check(/^(?:[1-9]?\d|100)$/.test(c.value));
      if (c.type === 'table' || c.type === 'chart') {
        check(c.type === 'table' || extended);
        check(c.columns?.length > 0 && c.columns.length <= 16 && (c.rows || []).length <= 200);
        for (const flag of [c.searchable, c.sortable]) check(flag === undefined || typeof flag === 'boolean');
        if (c.page_size !== undefined) check(Number.isInteger(c.page_size) && c.page_size > 0 && c.page_size <= 200);
        item.table = { query: '', sort: -1, descending: false, cursor: 0, byRow: new Map() };
        check(Array.isArray(c.actions || []));
        for (const action of c.actions || []) {
          check(++count <= 256 && action.ticket && (!tickets.length || tickets.includes(action.ticket)));
          check(Number.isInteger(action.row) && action.row > 0 && action.row <= (c.rows || []).length);
          check(!action.children && !action.actions);
          for (const text of [action.ticket, action.label, action.text, action.value]) if (text != null) checkText(text);
          const { byRow } = item.table;
          if (!byRow.has(action.row)) byRow.set(action.row, []);
          byRow.get(action.row).push(register(action, action.ticket));
        }
        c.columns.forEach(checkText);
        for (const row of c.rows || []) {
          check(row.length === c.columns.length);
          row.forEach(checkText);
        }
      }
      if (c.type === 'ticket_list') {
        check(Array.isArray(c.tickets || []) && (c.tickets || []).length <= 200);
        for (const id of c.tickets || []) {
          checkText(id);
          check(id && (!tickets.length || tickets.includes(id)));
          ids.add(id);
        }
      }
      item.path = path + '/' + indices.length;
      indices.push(rows.push(item) - 1);
      item.childRows = c.children ? visit(c.children, depth + 1, ticket, c.type, item.path) : [];
    }
    return indices;
  }
  const roots = visit(data.components, 1, tickets.length === 1 && ticketKinds.includes(view.kind) ? tickets[0] : '');
  const revisions = data.target_revisions;
  const targetRevisions = new Map(revisions && typeof revisions === 'object' && !Array.isArray(revisions) ? Object.entries(revisions) : []);
  return { rows, roots, page: data.page, controls, actions, reportID, reviewScope, expiresAt, requestTickets: [...tickets], targetRevisions, tickets: [...ids], refs: Object.create(null) };
}

export function badgeMarkup(app, c) {
  if (!['text', 'badge', 'stat', 'key_value', 'progress'].includes(c.type)) return '';
  return `<span class="inline-block max-w-full rounded-md bg-surface-800 px-2 py-1 text-xs [overflow-wrap:anywhere] ${tone(c)}">${app._escapeHtml(caption(c))}${c.type === 'progress' ? '%' : ''}</span>`;
}

function ticketList(app, view, model, ids, esc) {
  if (!ids?.length) return '<p class="text-tx-3">No matching tickets.</p>';
  const queue = view.kind === 'queue';
  const filter = view.kind === 'board_filter';
  const groups = new Map();
  for (const id of ids) {
    const ref = model.refs[id];
    const group = filter ? (app._columnForStatus(ref?.status)?.label || ref?.status || 'Unavailable') : '';
    if (!groups.has(group)) groups.set(group, []);
    const text = `<span class="font-mono text-xs">${esc(id)}</span> ${esc(ref?.title)}`;
    const pick = queue ? `data-plugin-pick="${esc(id)}" aria-pressed="${app.pluginQueueID === id}"` : `data-plugin-ticket="${esc(id)}"`;
    groups.get(group).push(`<li class="flex items-center gap-2 border-b border-edge-card">
      <button type="button" ${pick} class="min-h-11 min-w-0 flex-1 text-left py-2 px-2 rounded-md hover:bg-surface-800 ${queue && app.pluginQueueID === id ? 'bg-accent/10 text-accent' : 'text-tx-hi'}">${text}</button>
      ${queue ? `<button type="button" class="min-h-11 text-accent" data-plugin-ticket="${esc(id)}" aria-label="Open ${esc(id)}">Open</button>` : ''}</li>`);
  }
  return `<div class="${filter ? 'grid gap-4 md:grid-cols-2' : ''}">` + [...groups].map(([label, items]) =>
    `<div class="min-w-0">${label ? `<h3 class="font-semibold text-tx-3">${esc(label)} · ${items.length}</h3>` : ''}<ul>${items.join('')}</ul></div>`).join('') + '</div>';
}

export function validTargetRevision(revision) {
  return typeof revision === 'string' && revision !== '' && revision.trim() === revision && !/\p{Cc}/u.test(revision);
}

export function viewCommand(app, view, model, id, ticket, index) {
  if (!model || model.error || !allowed(view, id)) return null;
  const targets = model.controls.get(id);
  if (!targets && !implicitActions(view)) return null;
  const remote = model.owner && model.owner !== 'primary';
  if (remote && (!ticketKinds.includes(view.kind) || app.currentView !== 'board' ||
      app.selectedTicket?.source !== model.owner || app.selectedTicket.id !== ticket)) return null;
  const commands = remote ? app.pluginCommands(app.selectedTicket) : app.pluginCatalog?.commands;
  const command = commands?.find(c => c.id === id);
  if (reviewView(view) && (remote || !currentReview(app, model) || command?.scope !== 'ticket')) return null;
  if (remote && command?.scope !== 'ticket') return null;
  const binding = { command, view };
  if (index !== undefined || (targets && inspectedControls(view))) {
    const action = model.actions[index];
    if (action?.control?.command !== id || action.control.disabled_reason) return null;
    if (remote && action.ticket !== ticket) return null;
    ticket = action.ticket;
    const control = { ...action.control };
    if (command?.scope === 'board') {
      if (control.row) return null;
      delete control.ticket;
    } else if (ticket) control.ticket = ticket;
    binding.inspection = { view: view.id, ...(model.requestTickets.length && { tickets: model.requestTickets }), control };
    if (model.page) binding.inspection.page = model.page;
    if (model.reportID) binding.inspection.report_id = model.reportID;
  }
  if (command?.scope === 'board') return binding;
  if (command?.scope !== 'ticket') return null;
  if (view.kind === 'queue' && !binding.inspection?.control.row) {
    if (ticket && ticket !== app.pluginQueueID) return null;
    ticket = app.pluginQueueID;
    if (!model.tickets.includes(ticket)) return null;
    if (targets && !targets.has('') && !targets.has(ticket)) return null;
  } else if (!targets?.has(ticket)) return null;
  const targetRevision = model.targetRevisions.get(ticket);
  if (!ticket || !validTargetRevision(targetRevision)) return null;
  const target = ticket === app.selectedTicket?.id && app.currentView === 'board' ? app.selectedTicket : { id: ticket };
  return (remote || !app.isSecondary(target)) && app.ticketCanControl(target) ? { ...binding, target, targetRevision } : null;
}

function tableRows(c) {
  const { query, sort, descending } = c.table;
  const needle = query.trim().toLowerCase();
  // Row numbers belong to the plugin's snapshot, before filtering or sorting.
  const rows = (c.rows || []).map((cells, i) => ({ cells, row: i + 1 }));
  const matches = needle ? rows.filter(r => r.cells.some(s => s.toLowerCase().includes(needle))) : rows;
  if (sort >= 0) matches.sort((a, b) => {
    const left = a.cells[sort].toLowerCase(), right = b.cells[sort].toLowerCase();
    return (left < right ? -1 : left > right ? 1 : 0) * (descending ? -1 : 1);
  });
  return matches;
}

export function changeTable(c, action, value) {
  if (!c?.table) return;
  const state = c.table;
  if (action === 'search' && c.searchable) {
    state.query = value;
    state.cursor = 0;
  } else if (action.startsWith('sort-') && c.sortable) {
    const column = Number(action.slice(5));
    if (!Number.isInteger(column) || column < 0 || column >= c.columns.length) return;
    state.descending = state.sort === column && !state.descending;
    state.sort = column;
    state.cursor = 0;
  } else if (action === 'next' && c.page_size && state.cursor + c.page_size < tableRows(c).length) {
    state.cursor += c.page_size;
  } else if (action === 'previous' && c.page_size) state.cursor = Math.max(0, state.cursor - c.page_size);
}

function tableMarkup(c, index, title, rowAction, esc) {
  const { query, sort, descending, cursor, byRow } = c.table;
  const rows = tableRows(c);
  const page = c.page_size ? rows.slice(cursor, cursor + c.page_size) : rows;
  const attrs = action => `data-plugin-table="${index}" data-table-action="${action}"`;
  const search = c.searchable ? `<input type="search" ${attrs('search')} @input="pluginViewClick($event)" aria-label="Search rows" placeholder="Search rows" value="${esc(query)}" class="w-full min-h-11 rounded-md px-2 bg-surface-950 text-base border border-edge-input">` : '';
  const headers = c.columns.map((name, i) => {
    const order = sort !== i ? '' : descending ? 'descending' : 'ascending';
    const label = c.sortable ? `<button type="button" class="min-h-11 text-accent text-left" ${attrs('sort-' + i)}>${esc(name)}<span aria-hidden="true">${!order ? ' ↕' : descending ? ' ↓' : ' ↑'}</span></button>` : esc(name);
    return `<th scope="col" class="pr-4 py-1 text-tx-3"${order ? ` aria-sort="${order}"` : ''}>${label}</th>`;
  }).join('') + (byRow.size ? '<th scope="col" class="py-1 text-tx-3">Actions</th>' : '');
  const body = page.map(({ cells, row }) => {
    const actions = byRow.size ? `<td class="py-1"><div class="flex flex-wrap gap-2">${(byRow.get(row) || []).map(rowAction).join('')}</div></td>` : '';
    return `<tr class="border-t border-edge-card">${cells.map(s => `<td class="pr-4 py-1">${esc(s)}</td>`).join('')}${actions}</tr>`;
  }).join('');
  const nav = (action, label, disabled) => `<button type="button" ${attrs(action)} class="${controlClass} disabled:opacity-50"${disabled ? ' disabled' : ''}>${label}</button>`;
  const end = cursor + page.length;
  const footer = !page.length ? '<p role="status" class="text-tx-3">No matching rows.</p>' : c.page_size && rows.length > c.page_size
    ? `<div class="flex flex-wrap items-center justify-between gap-2">${nav('previous', 'Previous', !cursor)}<span role="status" class="text-xs text-tx-3">${cursor + 1}–${end} of ${rows.length}</span>${nav('next', 'Next', end >= rows.length)}</div>` : '';
  return `<div class="space-y-2">${search}<div class="overflow-x-auto"><table class="text-left w-full"><caption>${title}</caption><thead><tr>${headers}</tr></thead><tbody>${body}</tbody></table></div>${footer}</div>`;
}

function pageNavigation(app, view, model) {
  const { total, next } = model.page;
  if (!total) return '<p role="status" class="text-tx-3">No matching tickets.</p>';
  const previous = app.pluginState(model.owner).pluginPaging[view.id]?.previous.length || 0;
  const step = (key, label, enabled) => `<button type="button" class="btn-outline min-h-11 disabled:opacity-50" data-plugin-step="${key}"${enabled ? '' : ' disabled'}>${label}</button>`;
  return `<nav aria-label="Ticket pages" class="flex flex-wrap gap-2 items-center justify-between">${step('previous', 'Previous page', previous)}
    <span role="status" class="text-tx-3">Page ${previous + 1} · ${total} ${total === 1 ? 'ticket' : 'tickets'}</span>${step('next', 'Next page', next)}</nav>`;
}

export function projectionMarkup(app, view, model) {
  const esc = text => app._escapeHtml(text);
  const button = (id, ticket, label, index) => {
    const reason = model.actions[index]?.control.disabled_reason;
    if (reason) return `<div><button type="button" disabled class="${controlClass} disabled:opacity-50">${esc(label || id)}</button><p class="text-xs text-tx-3">${esc(reason)}</p></div>`;
    const binding = viewCommand(app, view, model, id, ticket, index);
    if (!binding) return '';
    const target = binding.target?.id || '';
    if (label && binding.target && app.isServer(binding.target)) label += ' on ' + app.sourceName(binding.target);
    const token = index === undefined ? '' : ` data-plugin-control="${index}"`;
    return `<button type="button" class="${controlClass}" data-plugin-command="${esc(id)}" data-target="${esc(target)}"${token}>${esc(label || binding.command.label)}</button>`;
  };
  const rowAction = index => {
    const { control } = model.actions[index];
    return button(control.command, control.ticket, caption(control), index);
  };
  const render = (c, index) => {
    const title = esc(caption(c));
    switch (c.type) {
      case 'badge': return badgeMarkup(app, c);
      case 'text': return `<p>${title}</p>`;
      case 'stat': case 'key_value': return `<dl class="flex flex-wrap justify-between gap-2"><dt class="text-tx-3">${esc(c.label)}</dt><dd class="${c.type === 'stat' ? 'text-xl font-semibold' : 'font-mono'}">${esc([c.text, c.value].filter(Boolean).join(' '))}</dd></dl>`;
      case 'progress': return `<label class="flex flex-wrap gap-2 items-center">${title}%<progress class="max-w-full" max="100" value="${esc(c.value)}"></progress></label>`;
      case 'link': return `<a class="text-accent underline" href="${esc(c.url)}" rel="noopener noreferrer" target="_blank">${title || esc(c.url)}</a>`;
      case 'table': case 'chart': return tableMarkup(c, index, title, rowAction, esc);
      case 'ticket_list': return title + ticketList(app, view, model, c.tickets, esc);
      case 'button': case 'form': return button(c.command, c.ticket, caption(c), c.controlIndex);
    }
  };
  if (model.expired || (model.expiresAt && Date.now() >= model.expiresAt)) {
    const controls = model.rows.filter(isControl).map(render).join('');
    return '<p role="status" class="text-warn">This snapshot is stale.</p>' + controls;
  }
  function node(index) {
    const c = model.rows[index];
    const heading = c.label ? `<h3 class="font-semibold text-tx-hi">${esc(c.label)}</h3>` : '';
    if (c.type === 'tabs') {
      const chosen = app.pluginState(model.owner).pluginTabChoices[view.id]?.[c.path];
      const active = c.childRows[chosen] ?? c.childRows[0];
      const buttons = c.childRows.map((row, i) => `<button type="button" class="${controlClass} ${active === row ? 'bg-accent/10' : ''}" data-plugin-tabs="${index}" data-plugin-tab="${i}" aria-pressed="${active === row}">${esc(model.rows[row].label)}</button>`).join('');
      return `${heading}<div role="group" aria-label="${esc(c.label || view.label)}" class="flex flex-wrap gap-2">${buttons}</div>${node(active)}`;
    }
    const children = c.childRows.map(node).join('');
    switch (c.type) {
      case 'tab': return `<section aria-label="${esc(c.label)}" class="space-y-2">${children}</section>`;
      case 'section': return `<section class="space-y-2">${heading}${children}</section>`;
      case 'timeline': return `${heading}<ol class="space-y-2">${children}</ol>`;
      case 'event': return `<li class="border-l border-edge-card pl-3 space-y-2 ${tone(c)}">${heading}${children}</li>`;
      case 'code': return `${heading}<pre class="overflow-x-auto bg-surface-950 rounded-md p-3 font-mono text-xs"><code>${esc(c.text)}</code></pre>`;
      case 'diff': {
        const lines = c.lines.map(line => {
          const [mark, style] = line.kind === 'add' ? ['+', 'text-ok'] : line.kind === 'remove' ? ['-', 'text-err'] : [' ', 'text-tx-2'];
          return `<span class="${style}">${mark} ${esc(line.text)}</span>`;
        });
        return `${heading}<pre class="overflow-x-auto bg-surface-950 rounded-md p-3 font-mono text-xs">${lines.join('\n')}</pre>`;
      }
    }
    const html = render(c, index);
    return (html ? `<div class="min-w-0 ${tone(c)} ${c.depth > 1 ? 'pl-3' : ''}">${html}</div>` : '') + children;
  }
  const content = model.roots.map(node).join('');
  if (model.page) return content + pageNavigation(app, view, model);
  const actions = implicitActions(view) ? (view.commands || []).filter(id => !model.controls.has(id))
    .map(id => button(id)).join('') : '';
  const selected = view.kind === 'queue' && app.pluginQueueID ? `<p class="font-mono text-xs text-tx-3">Selected: ${esc(app.pluginQueueID)}</p>` : '';
  return content || actions ? content + selected + (actions ? `<div class="flex flex-wrap gap-2">${actions}</div>` : '')
    : '<p class="text-tx-3">No results.</p>';
}
