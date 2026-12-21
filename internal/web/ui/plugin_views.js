export const ticketKinds = ['ticket_tab', 'ticket_panel', 'workflow_evidence'];

const tones = new Map([['ok', 'text-ok'], ['warn', 'text-warn'], ['error', 'text-err']]);
const tone = c => tones.get(c.tone) || 'text-tx-2';
const caption = c => [c.label, c.text, c.value].filter(Boolean).join(' ');
const controlClass = 'min-h-11 px-3 py-1 rounded-md border border-edge-input text-accent hover:bg-surface-800';
const types = new Set(['text', 'badge', 'stat', 'table', 'ticket_list', 'key_value', 'progress', 'link', 'button', 'form']);
const allowed = (view, id) => view.commands?.includes(id) && id.split('/')[0] === view.id.split('/')[0];
const implicitActions = view => ['queue', 'command_menu'].includes(view.kind);

function check(ok) {
  if (!ok) throw new Error('The plugin returned an invalid view.');
}

function checkText(text) {
  check(typeof text === 'string' && text.length <= 4096 && !/[\p{C}\p{Zl}\p{Zp}]|<[a-z!?/]|\b(?:javascript|vbscript)\s*:/iu.test(text));
}

function checkLink(raw) {
  checkText(raw);
  check(/^https:\/\//.test(raw) && !/[\\<>"\s?]/.test(raw));
  const url = new URL(raw);
  check(url.protocol === 'https:' && url.hostname && !url.username && !url.password);
  checkText(decodeURIComponent(url.pathname));
  checkText(decodeURIComponent(url.hash));
}

// Keep provider data out of Alpine expressions. Controls carry only IDs. The
// click handler looks up the command in the current applied catalog again.
export function pluginProjection(view, data, tickets = []) {
  const rows = [];
  const ids = new Set();
  const controls = new Map();
  function visit(components, depth, parent) {
    check(Array.isArray(components) && (!components.length || depth <= 4));
    for (const c of components) {
      check(rows.length < 256 && types.has(c?.type));
      for (const text of [c.label, c.text, c.value, c.ticket]) if (text != null) checkText(text);
      const ticket = c.ticket || parent;
      if (ticket && tickets.length) check(tickets.includes(ticket));
      if (view.kind === 'card_badge') check(ticket);
      if (c.type === 'button' || c.type === 'form') {
        check(allowed(view, c.command));
        if (!controls.has(c.command)) controls.set(c.command, new Set());
        controls.get(c.command).add(ticket);
      }
      if (c.type === 'link') checkLink(c.url);
      if (c.type === 'progress') check(/^(?:[1-9]?\d|100)$/.test(c.value));
      if (c.type === 'table') {
        check(c.columns?.length > 0 && c.columns.length <= 16 && (c.rows || []).length <= 200);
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
      rows.push({ ...c, ticket, depth });
      if (c.children) visit(c.children, depth + 1, ticket);
    }
  }
  visit(data.components, 1, tickets.length === 1 && ticketKinds.includes(view.kind) ? tickets[0] : '');
  const revisions = data.target_revisions;
  const targetRevisions = new Map(revisions && typeof revisions === 'object' && !Array.isArray(revisions) ? Object.entries(revisions) : []);
  return { rows, controls, targetRevisions, tickets: [...ids], refs: Object.create(null) };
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

export function viewCommand(app, view, model, id, ticket) {
  if (!model || model.error || !allowed(view, id)) return null;
  const targets = model.controls.get(id);
  if (!targets && !implicitActions(view)) return null;
  const remote = model.owner && model.owner !== 'primary';
  if (remote && (!ticketKinds.includes(view.kind) || app.currentView !== 'board' ||
      app.selectedTicket?.source !== model.owner || app.selectedTicket.id !== ticket)) return null;
  const commands = remote ? app.pluginCommands(app.selectedTicket) : app.pluginCatalog?.commands;
  const command = commands?.find(c => c.id === id);
  if (!remote && command?.scope === 'board') return { command, view };
  if (command?.scope !== 'ticket') return null;
  if (view.kind === 'queue') {
    if (ticket && ticket !== app.pluginQueueID) return null;
    ticket = app.pluginQueueID;
    if (!model.tickets.includes(ticket)) return null;
    if (targets && !targets.has('') && !targets.has(ticket)) return null;
  } else if (!targets?.has(ticket)) return null;
  const targetRevision = model.targetRevisions.get(ticket);
  if (!ticket || !validTargetRevision(targetRevision)) return null;
  const target = ticket === app.selectedTicket?.id && app.currentView === 'board' ? app.selectedTicket : { id: ticket };
  return (remote || !app.isSecondary(target)) && app.ticketCanControl(target) ? { command, view, target, targetRevision } : null;
}

export function projectionMarkup(app, view, model) {
  const esc = text => app._escapeHtml(text);
  const button = (id, ticket, label) => {
    const binding = viewCommand(app, view, model, id, ticket);
    if (!binding) return '';
    const target = binding.target?.id || '';
    if (label && binding.target && app.isServer(binding.target)) label += ' on ' + app.sourceName(binding.target);
    return `<button type="button" class="${controlClass}" data-plugin-command="${esc(id)}" data-target="${esc(target)}">${esc(label || binding.command.label)}</button>`;
  };
  const render = c => {
    const title = esc(caption(c));
    switch (c.type) {
      case 'badge': return badgeMarkup(app, c);
      case 'text': return `<p>${title}</p>`;
      case 'stat': case 'key_value': return `<dl class="flex flex-wrap justify-between gap-2"><dt class="text-tx-3">${esc(c.label)}</dt><dd class="${c.type === 'stat' ? 'text-xl font-semibold' : 'font-mono'}">${esc([c.text, c.value].filter(Boolean).join(' '))}</dd></dl>`;
      case 'progress': return `<label class="flex flex-wrap gap-2 items-center">${title}%<progress class="max-w-full" max="100" value="${esc(c.value)}"></progress></label>`;
      case 'link': return `<a class="text-accent underline" href="${esc(c.url)}" rel="noopener noreferrer" target="_blank">${title || esc(c.url)}</a>`;
      case 'table': return `<div class="overflow-x-auto"><table class="text-left w-full"><caption>${title}</caption><thead><tr>${c.columns.map(s => `<th scope="col" class="pr-4 py-1 text-tx-3">${esc(s)}</th>`).join('')}</tr></thead><tbody>${(c.rows || []).map(row => `<tr class="border-t border-edge-card">${row.map(s => `<td class="pr-4 py-1">${esc(s)}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`;
      case 'ticket_list': return title + ticketList(app, view, model, c.tickets, esc);
      case 'button': case 'form': return button(c.command, c.ticket, caption(c));
    }
  };
  const content = model.rows.map(c => {
    const html = render(c);
    return html ? `<div class="min-w-0 ${tone(c)} ${c.depth > 1 ? 'pl-3' : ''}">${html}</div>` : '';
  }).join('');
  const actions = implicitActions(view) ? (view.commands || []).filter(id => !model.controls.has(id))
    .map(id => button(id)).join('') : '';
  const selected = view.kind === 'queue' && app.pluginQueueID ? `<p class="font-mono text-xs text-tx-3">Selected: ${esc(app.pluginQueueID)}</p>` : '';
  return content || actions ? content + selected + (actions ? `<div class="flex flex-wrap gap-2">${actions}</div>` : '')
    : '<p class="text-tx-3">No results.</p>';
}
