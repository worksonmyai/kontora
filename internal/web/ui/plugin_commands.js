import { pluginProjection, reviewReportID, reviewView, validTargetRevision, viewCommand } from './plugin_views.js';

const features = ['view_queries', 'rich_views', 'jobs'];
const structured = field => ['object', 'list', 'string_list'].includes(field.type);
const sensitive = field => field.sensitive || field.fields?.some(sensitive) || (field.items && sensitive(field.items));
const requestID = () => crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');

// Older daemons reject unknown JSON fields. A view also needs jobs when any
// launcher it declares would otherwise hide the whole view from the catalog.
export function pluginFeatures(catalog, view, command) {
  const needed = [];
  if (view?.query) needed.push('view_queries');
  if (view?.features?.includes('rich_views')) needed.push('rich_views');
  if (command?.job || (view?.commands && catalog.commands?.some(c => c.job && view.commands.includes(c.id)))) needed.push('jobs');
  return needed;
}

export async function pluginRequest(path, { body, signal, owner = 'primary', needed } = {}) {
  const base = owner === 'primary' ? '/api' : '/api/servers/' + encodeURIComponent(owner);
  const controller = new AbortController();
  const stop = () => controller.abort(signal.reason);
  signal?.throwIfAborted();
  signal?.addEventListener('abort', stop, { once: true });
  const timer = setTimeout(() => controller.abort(new Error('Plugin request timed out.')), path === 'run' ? (owner === 'primary' ? 60000 : 85000) : 10000);
  try {
    const headers = {};
    if (owner === 'primary') {
      if (path.split('?')[0] === 'catalog') headers['X-Kontora-Plugin-Features'] = features.join(',');
      if (needed?.length) body = { ...body, features: needed };
    }
    if (body) headers['Content-Type'] = 'application/json';
    const response = await fetch(base + '/plugins/' + path, { signal: controller.signal, cache: 'no-store', headers, ...(body && {
      method: 'POST', body: JSON.stringify(body),
    }) });
    const data = await response.json().catch(() => null);
    controller.signal.throwIfAborted();
    if (!response.ok) {
      const { status } = response;
      const hasError = typeof data?.error === 'string';
      const message = hasError ? data.error : `Plugin request failed (HTTP ${status}).`;
      // A proxy can return a JSON timeout after the daemon accepts the command.
      const rejected = hasError && status >= 400 && status < 500 && status !== 408;
      throw Object.assign(new Error(message), { status, rejected });
    }
    if (!data) throw new Error('Invalid plugin response.');
    return data;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', stop);
  }
}

let fieldKey = 0;

function commandField(field, control, label = field.name, value = field.default, inheritedSecret = false) {
  const key = ++fieldKey;
  const secret = inheritedSecret || sensitive(field) || field.type === 'credential';
  const locked = Object.hasOwn(control?.preset || {}, field.name);
  const choices = Object.hasOwn(control?.choices || {}, field.name) ? control.choices[field.name] : null;
  const initial = locked ? control.preset[field.name] : secret ? null : value;
  if (control && structured(field)) {
    const group = { ...field, key, label, children: [], secret: inheritedSecret || field.sensitive, enabled: !!(field.required || initial) };
    if (field.type === 'object') {
      group.children = field.fields.map(child => commandField(child, {}, `${label}.${child.name}`,
        Object.hasOwn(initial || {}, child.name) ? initial[child.name] : undefined, group.secret));
    } else {
      group.item = field.items || { type: 'string' };
      for (const item of initial || []) appendItem(group, item);
    }
    return group;
  }
  let input = initial == null ? '' : structured(field) ? JSON.stringify(initial) : String(initial);
  if (choices && !choices.includes(input)) input = '';
  const options = locked ? [] : choices ? [...choices] : field.type === 'bool' ? ['true', 'false'] : secret ? [] : field.enum || [];
  return { ...field, key, label, required: !!(field.required || choices), input, secret, locked, options, structured: structured(field) };
}

function appendItem(group, value) {
  if (group.children.length >= group.max_items) return;
  const label = `${group.label}[${group.children.length + 1}]`;
  group.children.push(commandField({ ...group.item, required: true }, {}, label, value, group.secret));
  group.enabled = true;
}

function commandValue(field) {
  if (field.children) {
    if (!field.enabled) return;
    if (!field.item) return commandArgs(field.children);
    if (field.children.length < field.min_items) throw new Error(`Add at least ${field.min_items} items to ${field.label}.`);
    return field.children.map(commandValue);
  }
  const input = field.input;
  if (input === '') {
    if (field.required) throw new Error(`Enter ${field.label}.`);
    return;
  }
  if (structured(field)) {
    let value;
    try { value = JSON.parse(input); } catch { throw new Error(`Enter valid JSON for ${field.name}.`); }
    if (field.type === 'object' ? !value || typeof value !== 'object' || Array.isArray(value) : !Array.isArray(value)) {
      throw new Error(`Enter a JSON ${field.type === 'object' ? 'object' : 'list'} for ${field.name}.`);
    }
    return value;
  }
  if (field.type === 'int') {
    const value = Number(input);
    if (!Number.isSafeInteger(value)) throw new Error(`Enter an integer for ${field.label}.`);
    return value;
  }
  return field.type === 'bool' ? input === 'true' : input;
}

export function commandArgs(fields, control) {
  const args = Object.assign(Object.create(null), control?.preset);
  for (const field of fields) {
    if (Object.hasOwn(args, field.name)) continue;
    const value = commandValue(field);
    if (value !== undefined) args[field.name] = value;
  }
  for (const [name, options] of Object.entries(control?.choices || {})) {
    if (!options.includes(args[name])) throw new Error(`Choose a value for ${name}.`);
  }
  return args;
}

const dialogMarkup = `
<template x-if="pluginDialog">
  <section role="dialog" aria-modal="true" data-dialog-panel tabindex="-1" aria-labelledby="plugin-command-title"
           class="flex flex-col w-full max-w-lg max-h-full min-h-0 rounded-xl bg-surface-900 border border-edge-card shadow-xl text-sm [overflow-wrap:anywhere]">
    <header class="flex items-center justify-between gap-3 px-4 py-3 border-b border-edge-card">
      <div class="min-w-0">
        <p class="font-mono text-xs text-tx-3" x-text="pluginDialog.command.id + ' · ' + (pluginDialog.ticket || 'Board')"></p>
        <h2 id="plugin-command-title" tabindex="-1" data-dialog-initial class="text-base font-semibold text-tx-hi" x-text="pluginDialog.command.label"></h2>
      </div>
      <button type="button" class="min-h-11 px-2 text-tx-2 hover:text-tx-hi" @click="pluginCloseCommand()">Close</button>
    </header>
    <div class="min-h-0 overflow-y-auto overscroll-contain p-4 space-y-3">
      <p role="status" x-show="pluginDialog.status === 'loading'" class="text-tx-3">Checking the command…</p>
      <form x-show="pluginDialog.status === 'ready'" @submit.prevent="pluginRunCommand()" class="space-y-3" autocomplete="off">
        <p x-show="pluginDialog.command.effects?.length" class="text-tx-2" x-text="'Effects: ' + (pluginDialog.command.effects || []).join(', ')"></p>
        <template x-for="field in pluginCommandRows()" :key="field.key">
          <div>
            <template x-if="field.children">
              <div class="space-y-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="font-medium text-tx-hi" x-text="field.label"></span>
                  <template x-if="field.item">
                    <div class="flex flex-wrap gap-2">
                      <button type="button" class="btn-outline min-h-11 disabled:opacity-50" :aria-label="'Add item to ' + field.label" :disabled="field.children.length >= field.max_items" @click="pluginAddCommandItem(field)">Add item</button>
                      <button type="button" class="min-h-11 px-2 text-tx-3 disabled:opacity-50" :aria-label="'Remove last item from ' + field.label" :disabled="!field.children.length" @click="field.children.pop()">Remove last</button>
                    </div>
                  </template>
                  <template x-if="!field.item && !field.required">
                    <label class="flex items-center gap-2 min-h-11"><input type="checkbox" x-model="field.enabled" :aria-label="'Include ' + field.label">Include</label>
                  </template>
                </div>
                <p class="text-xs text-tx-3" x-text="field.doc"></p>
              </div>
            </template>
            <template x-if="!field.children">
              <label class="block space-y-1">
                <span class="font-medium text-tx-hi" x-text="field.label + (field.locked ? ' (preset)' : field.required ? ' (required)' : '')"></span>
                <span class="block text-xs text-tx-3" x-text="[field.doc, field.structured ? field.type + ' · JSON' : field.type === 'credential' ? 'Credential name' : field.type].filter(Boolean).join(' · ')"></span>
                <template x-if="field.options.length">
                  <select x-model="field.input" :required="field.required" class="w-full min-h-11 rounded-md px-2 bg-surface-950 text-base border border-edge-input">
                    <option value="">Choose…</option>
                    <template x-for="choice in field.options" :key="choice"><option :value="choice" :selected="choice === field.input" x-text="choice"></option></template>
                  </select>
                </template>
                <template x-if="!field.options.length && field.structured && !field.secret">
                  <textarea x-model="field.input" :required="field.required" spellcheck="false" rows="3" class="w-full p-2 rounded-md bg-surface-950 font-mono text-base border border-edge-input"></textarea>
                </template>
                <template x-if="!field.options.length && (!field.structured || field.secret)">
                  <input :type="field.secret ? 'password' : field.type === 'int' ? 'number' : 'text'" :min="field.min" :max="field.max"
                         :disabled="field.locked" :required="field.required" x-model="field.input" spellcheck="false" autocomplete="off"
                         class="w-full min-h-11 px-2 rounded-md bg-surface-950 text-base border border-edge-input">
                </template>
              </label>
            </template>
          </div>
        </template>
        <label x-show="pluginDialog.command.confirmation" class="flex items-start gap-2 min-h-11 py-2 text-warn">
          <input type="checkbox" class="mt-1 shrink-0" x-model="pluginDialog.confirmed" :required="!!pluginDialog.command.confirmation">
          <span x-text="pluginDialog.command.confirmation"></span>
        </label>
        <button type="submit" :disabled="!daemonConnected || !pluginCommandReady(pluginDialog.source) || (!!pluginDialog.command.confirmation && !pluginDialog.confirmed)"
                class="min-h-11 rounded-md px-4 bg-accent text-accent-fg disabled:opacity-50">Run command</button>
      </form>
      <p role="status" x-show="pluginDialog.status === 'running'" class="text-tx-2">Waiting for the command result…</p>
      <p x-show="pluginDialog.request" class="text-xs font-mono text-tx-3 select-all" x-text="'Request ' + pluginDialog.request"></p>
      <p role="status" x-show="pluginDialog.status === 'complete'" class="text-ok" x-text="pluginDialog.jobID ? 'Started job ' + pluginDialog.jobID : 'Command complete.'"></p>
      <button type="button" class="btn-outline min-h-11" x-show="pluginDialog.jobID || (pluginDialog.command.job && pluginDialog.status === 'uncertain')"
              @click="pluginCloseCommand(); navigateDestination({ view: 'plugin', pluginPage: 'jobs' })">View jobs</button>
      <p role="alert" x-show="pluginDialog.error" class="text-err" x-text="pluginDialog.error"></p>
      <pre x-show="pluginDialog.result" class="whitespace-pre-wrap text-tx-2 font-mono text-xs" x-text="pluginDialog.result"></pre>
      <div x-show="pluginDialog.status === 'uncertain'" class="space-y-2">
        <p class="text-warn">The command may have run. Check its status before starting another request.</p>
        <button type="button" class="btn-outline min-h-11" @click="pluginCheckCommand()">Check status</button>
        <button type="button" class="min-h-11 px-2 text-tx-3" @click="pluginForgetRequest()">Dismiss this request</button>
      </div>
    </div>
  </section>
</template>`;

function sameValue(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object' || Array.isArray(a) !== Array.isArray(b)) return false;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every(k => Object.hasOwn(b, k) && sameValue(a[k], b[k]));
}

function viewTargetCurrent(app, session, model) {
  const { view, id, target, targetRevision, inspection } = session;
  if (!view) return true;
  model ??= app.pluginState(session.source)?.pluginModels[view.id];
  // Ticket events temporarily remove the displayed page. The mandatory fresh
  // projection at submit still has to match the original inspection exactly.
  if (!model && inspection?.page && app.currentView === 'plugin' && app.pluginPage === view.id) return true;
  const matches = index => {
    const binding = viewCommand(app, view, model, id, target, index);
    return binding && (binding.target?.id || '') === target && (!target || binding.targetRevision === targetRevision) &&
      sameValue(binding.inspection, inspection);
  };
  return inspection ? model?.actions?.some((_, index) => matches(index)) : matches();
}

function refreshCommand(app, { source, id }) {
  app.pluginRefresh(source, { kind: 'state', plugin: id.split('/')[0] });
}

const pendingKey = 'kontora-peer-plugin-requests';
const validRequest = id => typeof id === 'string' && /^[a-zA-Z0-9_-]{1,128}$/.test(id);

function pendingRequests() {
  try {
    const stored = JSON.parse(sessionStorage.getItem(pendingKey));
    if (Array.isArray(stored)) return stored.filter(r => validRequest(r?.request) &&
      [r.source, r.board, r.id, r.target].every(v => typeof v === 'string' && v) && r.source.startsWith('server-'));
  } catch {}
  return [];
}

function staleView(app) {
  app.pluginDialog.status = 'failed';
  app.pluginDialog.confirmed = false;
  app.pluginDialog.fields = [];
  app.pluginDialog.error = 'The ticket or command changed. Check the updated view and confirm the command again.';
  const { source, command } = app.pluginDialog;
  refreshCommand(app, { source, id: command.id });
  return app.pluginSync(source);
}

export function kontoraPluginCommands() {
  const receipts = new Map();
  let owner;
  const current = (app, session) => session === owner && !session.lookup.signal.aborted && !app._appDestroyed && !app.needsAuth &&
    (!session.reviewScope || (session.reviewScope === app.selectedReviewScope && session.inspection.report_id === reviewReportID(app))) &&
    app._navigationSeq === session.navigation && (session.recovery || (app.pluginState(session.source)?.pluginCatalog?.revision === session.revision &&
      app.pluginState(session.source)?.pluginCatalog?.board === session.board));
  // Keep the ID, never the arguments. A reload can interrupt a write after the
  // daemon accepts it. Opening the same command must not submit another write.
  const remember = (app, session, id) => {
    const { source, board, target, key } = session;
    if (source !== 'primary') {
      const remaining = app.pluginPending.filter(r => r.source !== source || r.board !== board || r.id !== session.id || r.target !== target);
      if (id) remaining.push({ source, board, id: session.id, target, request: id });
      try {
        const saved = JSON.stringify(remaining);
        sessionStorage.setItem(pendingKey, saved);
        if (sessionStorage.getItem(pendingKey) !== saved) return false;
      } catch { return false; }
      app.pluginPending = remaining;
      return true;
    }
    const requireStorage = id && app.pluginDialog?.command.job;
    try {
      if (id) sessionStorage.setItem(key, id); else sessionStorage.removeItem(key);
      if (requireStorage && sessionStorage.getItem(key) !== id) return false;
    } catch { if (requireStorage) return false; }
    if (id) receipts.set(key, id); else receipts.delete(key);
    return true;
  };
  const recall = key => {
    try { return receipts.get(key) || sessionStorage.getItem(key); } catch { return receipts.get(key); }
  };

  return {
    pluginCommandMarkup: dialogMarkup,
    pluginDialog: null,
    pluginCommandOpen: false,

    pluginPending: pendingRequests(),

    pluginPendingFor(ticket) {
      if (!this.isServer(ticket)) return [];
      return this.pluginPending.filter(r => r.source === ticket.source && r.target === ticket.id);
    },

    pluginRecover(pending, trigger) {
      if (this.pluginDialog || this.needsAuth || this._appDestroyed || !this.pluginPendingFor(this.selectedTicket).includes(pending)) return;
      const { source, id, target, request } = pending;
      owner = { ...pending, recovery: true, navigation: this._navigationSeq, lookup: new AbortController() };
      this.rememberDialogTrigger?.('plugin-command', trigger);
      this.pluginDialog = { command: { id, label: id + ' on ' + this.sourceName(this.selectedTicket) }, source,
        ticket: target, fields: [], status: 'uncertain', request, error: '', result: '' };
      this.pluginCommandOpen = true;
      return this.pluginCheckCommand();
    },

    pluginCommandReady(source) {
      if (source === 'primary') return !!this.pluginCatalog && !this.pluginCatalogPending;
      const state = this.pluginState(source);
      return !!state?.pluginReady && !state.pluginCatalogPending && state.pluginCatalog?.connected === true &&
        ['run', 'requests'].every(op => state.pluginCatalog.operations?.includes(op));
    },

    pluginCommandRows() {
      const rows = [];
      function visit(field) {
        rows.push(field);
        if (field.enabled) field.children?.forEach(visit);
      }
      this.pluginDialog?.fields.forEach(visit);
      return rows;
    },

    pluginAddCommandItem(field) {
      appendItem(field);
    },

    pluginCommands(ticket, binding) {
      if (ticket && (this.isFolder(ticket) || !this.ticketCanControl(ticket) || ticket.status === 'archived')) return [];
      const source = ticket?.source || 'primary';
      if (source !== 'primary' && !this.pluginCommandReady(source)) return [];
      const catalog = this.pluginState(source)?.pluginCatalog;
      const commands = (catalog?.commands || []).filter(c => {
        if (c.scope !== (ticket ? 'ticket' : 'board')) return false;
        // A report command has no target in the palette or ticket menu.
        if (!catalog.views?.some(v => v.features?.includes('review_report') && v.commands?.includes(c.id))) return true;
        return source === 'primary' && binding?.view && reviewView(binding.view) &&
          binding.inspection?.control?.report_binding && binding.inspection.report_id === reviewReportID(this);
      });
      return source === 'primary' ? commands : commands.map(c => ({ ...c, label: c.label + ' on ' + this.sourceName(ticket) }));
    },

    pluginCloseCommand() {
      owner?.lookup.abort();
      owner = null;
      this.pluginCommandOpen = false;
      this.pluginDialog = null;
    },

    pluginStaleCommand({ source, instance, view, ticketID, viewsOnly } = {}) {
      if (source && source !== (owner?.source || 'primary')) return;
      const dialog = this.pluginDialog;
      if (!owner || !['loading', 'ready'].includes(dialog?.status)) return;
      if (instance && owner.id.split('/')[0] !== instance) return;
      if (view && owner.view?.id !== view) return;
      if (ticketID && owner.target !== ticketID) return;
      if (viewsOnly && !owner.view) return;
      owner.lookup.abort();
      dialog.status = 'failed';
      dialog.confirmed = false;
      dialog.fields = [];
      dialog.error = 'Plugin data may be out of date. Wait for a refresh, then open the command again.';
    },

    async pluginOpenCommand(id, ticket, trigger, binding) {
      if (this.pluginDialog || this.needsAuth || this._appDestroyed) return;
      const command = this.pluginCommands(ticket, binding).find(c => c.id === id);
      if (!command || (ticket && !ticket.id)) return;
      const source = ticket?.source || 'primary';
      const { pluginCatalog } = this.pluginState(source);
      const { board, revision } = pluginCatalog;
      const target = ticket?.id || '';
      const reportID = binding?.inspection?.report_id;
      const reviewScope = reportID && this.selectedReviewScope;
      const session = owner = { source, board, revision, id, target, reviewScope, view: binding?.view, targetRevision: binding?.targetRevision,
        inspection: binding?.inspection && JSON.parse(JSON.stringify(binding.inspection)),
        needed: pluginFeatures(pluginCatalog, binding?.inspection && binding.view, command),
        navigation: this._navigationSeq, lookup: new AbortController(),
        key: 'kontora-plugin:' + JSON.stringify([board, id, target, ...(reportID ? [ticket.created_at, reportID] : [])]) };
      const saved = source === 'primary' ? recall(session.key) : this.pluginPendingFor(ticket).find(r => r.id === id && r.board === board)?.request;
      const pending = validRequest(saved) ? saved : '';
      session.recovery = source !== 'primary' && !!pending;
      this.rememberDialogTrigger?.('plugin-command', trigger);
      this.pluginDialog = { command, source, ticket: target, reportID, reviewScope, fields: (command.fields || []).map(field => commandField(field, session.inspection?.control)), confirmed: false,
        status: pending ? 'uncertain' : 'loading', request: pending || '', error: '', result: '' };
      this.pluginCommandOpen = true;
      if (pending) return;
      if (this.daemonConnected === false || !this.pluginCommandReady(source)) return this.pluginStaleCommand();
      try {
        if (target) {
          const catalog = await pluginRequest('catalog?ticket=' + encodeURIComponent(target), { owner: source, signal: session.lookup.signal });
          if (!current(this, session)) return;
          // Direct commands inspect the ticket here. A view already showed the user a specific revision.
          if (!session.view) session.targetRevision = catalog.target_revision;
          if ((source !== 'primary' && catalog.connected !== true) || catalog.board !== board || catalog.revision !== revision || !validTargetRevision(session.targetRevision) ||
              !catalog.commands?.some(c => c.id === id && c.scope === 'ticket')) {
            throw new Error('The ticket or command changed. Refresh the page before trying again.');
          }
          if (session.targetRevision !== catalog.target_revision) return staleView(this);
        }
        if (!viewTargetCurrent(this, session)) return staleView(this);
        this.pluginDialog.status = 'ready';
      } catch (error) {
        if (!current(this, session)) return;
        if (session.view && [404, 409].includes(error.status)) return staleView(this);
        this.pluginDialog.status = 'failed';
        this.pluginDialog.error = error.message;
      }
    },

    async pluginRunCommand() {
      const dialog = this.pluginDialog;
      if (this.daemonConnected === false || dialog?.status !== 'ready' || !this.pluginCommandReady(owner.source) || !current(this, owner) || (dialog.command.confirmation && !dialog.confirmed)) return;
      if (!viewTargetCurrent(this, owner)) return staleView(this);
      let args;
      try { args = commandArgs(dialog.fields, owner.inspection?.control); } catch (error) { dialog.error = error.message; return; }
      const session = owner;
      const { board, revision, id, target, targetRevision, inspection } = session;
      if (inspection) {
        dialog.status = 'loading';
        dialog.error = '';
        try {
          const { view, tickets, report_id, page } = inspection;
          const data = await pluginRequest('view', { owner: session.source, signal: session.lookup.signal, needed: session.needed,
            body: { board, revision, source: 'primary', view, tickets, report_id, query: page?.query } });
          if (!current(this, session)) return;
          if (this.daemonConnected === false || !this.pluginCommandReady(session.source)) return staleView(this);
          const fresh = pluginProjection(session.view, data, tickets, report_id, session.reviewScope);
          fresh.owner = session.source;
          if (!viewTargetCurrent(this, session, fresh) || !viewTargetCurrent(this, session)) return staleView(this);
        } catch {
          if (current(this, session)) return staleView(this);
          return;
        }
      }
      const request = requestID();
      if (!remember(this, session, request)) {
        dialog.status = 'ready';
        dialog.error = 'Command not sent. The browser could not save the request ID for recovery. Check session storage and try again.';
        return;
      }
      dialog.request = request;
      // Once sent, the owner can still answer for this request after removing the plugin.
      session.recovery = session.source !== 'primary';
      dialog.fields = [];
      return this._pluginSubmit('run', { board, revision, source: 'primary', command: id, args,
        request_id: dialog.request, confirmed: dialog.confirmed, inspection,
        ...(target && { ticket: target, target_revision: targetRevision }) });
    },

    pluginCheckCommand() {
      if (this.pluginDialog?.status !== 'uncertain' || !current(this, owner)) return;
      const query = owner.source === 'primary' ? '' : '?board=' + encodeURIComponent(owner.board);
      return this._pluginSubmit('requests/' + encodeURIComponent(this.pluginDialog.request) + query);
    },

    pluginForgetRequest() {
      if (this.pluginDialog?.status !== 'uncertain') return;
      remember(this, owner, null);
      this.pluginCloseCommand();
    },

    async _pluginSubmit(path, body) {
      const session = owner;
      const dialog = this.pluginDialog;
      dialog.status = 'running';
      dialog.error = '';
      try {
        const response = await pluginRequest(path, { body, owner: session.source, needed: body && session.needed });
        if (dialog.command.job && response.request_id === dialog.request && response.status === 'complete' &&
            this.pluginJobScope() === session.board) void this.pluginReadJobs();
        if (!current(this, session)) {
          if (this.pluginState(session.source)?.pluginCatalog?.board === session.board && response.request_id === dialog.request) refreshCommand(this, session);
          return;
        }
        if (response.request_id !== dialog.request || !['complete', 'failed', 'uncertain'].includes(response.status)) {
          throw new Error('The daemon did not confirm this request.');
        }
        if (dialog.command.job && response.status === 'complete') {
          if (!validRequest(response.result?.job_id)) throw new Error('The daemon did not confirm the job ID.');
          dialog.jobID = response.result.job_id;
        }
        dialog.status = response.status;
        if (dialog.status !== 'uncertain') remember(this, session, null);
        if (session.view && dialog.status === 'failed' && response.error?.code === 'conflict') return staleView(this);
        dialog.error = response.error?.message || (dialog.status === 'failed' ? 'Command failed.' : '');
        if (!dialog.jobID && response.result != null) dialog.result = JSON.stringify(response.result, null, 2);
      } catch (error) {
        if (!current(this, session)) return;
        const rejected = body && error.rejected;
        if (rejected) remember(this, session, null);
        if (rejected && session.view && error.status === 409) return staleView(this);
        dialog.status = rejected ? 'failed' : 'uncertain';
        dialog.error = error.message;
        if (rejected) return;
      }
      if (dialog.status !== 'uncertain') refreshCommand(this, session);
    },
  };
}
