import { validTargetRevision, viewCommand } from './plugin_views.js';

const structured = field => ['object', 'list', 'string_list'].includes(field.type);
const sensitive = field => field.sensitive || field.fields?.some(sensitive) || (field.items && sensitive(field.items));
const requestID = () => crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');

export async function pluginRequest(path, { body, signal } = {}) {
  const controller = new AbortController();
  const stop = () => controller.abort(signal.reason);
  signal?.throwIfAborted();
  signal?.addEventListener('abort', stop, { once: true });
  const timer = setTimeout(() => controller.abort(new Error('Plugin request timed out.')), path === 'run' ? 60000 : 10000);
  try {
    const response = await fetch('/api/plugins/' + path, { signal: controller.signal, cache: 'no-store', ...(body && {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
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

function commandField(field) {
  const secret = sensitive(field);
  const initial = secret || field.default == null ? '' : structured(field) ? JSON.stringify(field.default) : String(field.default);
  const options = field.type === 'bool' ? ['true', 'false'] : secret ? [] : field.enum || [];
  return { ...field, input: initial, secret, options, structured: structured(field) };
}

export function commandArgs(fields) {
  const args = Object.create(null);
  for (const field of fields) {
    const input = field.input;
    if (input === '') {
      if (field.required) throw new Error(`Enter ${field.name}.`);
      continue;
    }
    let value = input;
    if (structured(field)) {
      try { value = JSON.parse(input); } catch { throw new Error(`Enter valid JSON for ${field.name}.`); }
      if (field.type === 'object' ? !value || typeof value !== 'object' || Array.isArray(value) : !Array.isArray(value)) {
        throw new Error(`Enter a JSON ${field.type === 'object' ? 'object' : 'list'} for ${field.name}.`);
      }
    } else if (field.type === 'int') {
      value = Number(input);
      if (!Number.isSafeInteger(value)) throw new Error(`Enter an integer for ${field.name}.`);
    } else if (field.type === 'bool') value = input === 'true';
    args[field.name] = value;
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
        <template x-for="field in pluginDialog.fields" :key="field.name">
          <label class="block space-y-1">
            <span class="font-medium text-tx-hi" x-text="field.name + (field.required ? ' (required)' : '')"></span>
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
                     :required="field.required" x-model="field.input" spellcheck="false" autocomplete="off"
                     class="w-full min-h-11 px-2 rounded-md bg-surface-950 text-base border border-edge-input">
            </template>
          </label>
        </template>
        <label x-show="pluginDialog.command.confirmation" class="flex items-start gap-2 min-h-11 py-2 text-warn">
          <input type="checkbox" class="mt-1 shrink-0" x-model="pluginDialog.confirmed" :required="!!pluginDialog.command.confirmation">
          <span x-text="pluginDialog.command.confirmation"></span>
        </label>
        <button type="submit" :disabled="!daemonConnected || pluginCatalogPending || (!!pluginDialog.command.confirmation && !pluginDialog.confirmed)"
                class="min-h-11 rounded-md px-4 bg-accent text-accent-fg disabled:opacity-50">Run command</button>
      </form>
      <p role="status" x-show="pluginDialog.status === 'running'" class="text-tx-2">Waiting for the command result…</p>
      <p x-show="pluginDialog.request" class="text-xs font-mono text-tx-3 select-all" x-text="'Request ' + pluginDialog.request"></p>
      <p role="status" x-show="pluginDialog.status === 'complete'" class="text-ok">Command complete.</p>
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

function viewTargetCurrent(app, session) {
  const { view, id, target, targetRevision } = session;
  if (!view) return true;
  const binding = viewCommand(app, view, app.pluginModels[view.id], id, target);
  return binding && (!target || binding.targetRevision === targetRevision);
}

function refreshCommand(app, id) {
  app.pluginRefresh('primary', { kind: 'state', plugin: id.split('/')[0] });
}

function staleView(app) {
  app.pluginDialog.status = 'failed';
  app.pluginDialog.confirmed = false;
  app.pluginDialog.fields = [];
  app.pluginDialog.error = 'The ticket or command changed. Check the updated view and confirm the command again.';
  refreshCommand(app, app.pluginDialog.command.id);
  return app.pluginSync();
}

export function kontoraPluginCommands() {
  const receipts = new Map();
  let owner;
  const current = (app, session) => session === owner && !session.lookup.signal.aborted && !app._appDestroyed && !app.needsAuth &&
    app._navigationSeq === session.navigation && app.pluginCatalog?.revision === session.revision && app.pluginCatalog?.board === session.board;
  // Keep the ID, never the arguments. A reload can interrupt a write after the
  // daemon accepts it. Opening the same command must not submit another write.
  const remember = (key, id) => {
    if (id) receipts.set(key, id); else receipts.delete(key);
    try {
      if (id) sessionStorage.setItem(key, id); else sessionStorage.removeItem(key);
    } catch {}
  };
  const recall = key => {
    try { return receipts.get(key) || sessionStorage.getItem(key); } catch { return receipts.get(key); }
  };

  return {
    pluginCommandMarkup: dialogMarkup,
    pluginDialog: null,
    pluginCommandOpen: false,

    pluginCommands(ticket) {
      if (ticket && (this.isSecondary(ticket) || !this.ticketCanControl(ticket) || ticket.status === 'archived')) return [];
      return (this.pluginCatalog?.commands || []).filter(c => c.scope === (ticket ? 'ticket' : 'board'));
    },

    pluginCloseCommand() {
      owner?.lookup.abort();
      owner = null;
      this.pluginCommandOpen = false;
      this.pluginDialog = null;
    },

    pluginStaleCommand({ instance, ticketID, viewsOnly } = {}) {
      const dialog = this.pluginDialog;
      if (!owner || !['loading', 'ready'].includes(dialog?.status)) return;
      if (instance && owner.id.split('/')[0] !== instance) return;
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
      const command = this.pluginCommands(ticket).find(c => c.id === id);
      if (!command || (ticket && !ticket.id)) return;
      const { board, revision } = this.pluginCatalog;
      const target = ticket?.id || '';
      const session = owner = { board, revision, id, target, view: binding?.view, targetRevision: binding?.targetRevision,
        navigation: this._navigationSeq, lookup: new AbortController(),
        key: 'kontora-plugin:' + JSON.stringify([board, id, target]) };
      const saved = recall(session.key);
      const pending = saved && /^[a-zA-Z0-9_-]{1,128}$/.test(saved) ? saved : '';
      this.rememberDialogTrigger?.('plugin-command', trigger);
      this.pluginDialog = { command, ticket: target, fields: (command.fields || []).map(commandField), confirmed: false,
        status: pending ? 'uncertain' : 'loading', request: pending || '', error: '', result: '' };
      this.pluginCommandOpen = true;
      if (pending) return;
      if (this.daemonConnected === false || this.pluginCatalogPending) return this.pluginStaleCommand();
      try {
        if (target) {
          const catalog = await pluginRequest('catalog?ticket=' + encodeURIComponent(target), { signal: session.lookup.signal });
          if (!current(this, session)) return;
          // Direct commands inspect the ticket here. A view already showed the user a specific revision.
          if (!session.view) session.targetRevision = catalog.target_revision;
          if (catalog.board !== board || catalog.revision !== revision || !validTargetRevision(session.targetRevision) ||
              !catalog.commands?.some(c => c.id === id && c.scope === 'ticket')) {
            throw new Error('The ticket or command changed. Refresh the page before trying again.');
          }
          if (session.targetRevision !== catalog.target_revision || !viewTargetCurrent(this, session)) return staleView(this);
        }
        this.pluginDialog.status = 'ready';
      } catch (error) {
        if (!current(this, session)) return;
        if (session.view && [404, 409].includes(error.status)) return staleView(this);
        this.pluginDialog.status = 'failed';
        this.pluginDialog.error = error.message;
      }
    },

    pluginRunCommand() {
      const dialog = this.pluginDialog;
      if (this.daemonConnected === false || this.pluginCatalogPending || dialog?.status !== 'ready' || !current(this, owner) || (dialog.command.confirmation && !dialog.confirmed)) return;
      if (!viewTargetCurrent(this, owner)) return staleView(this);
      let args;
      try { args = commandArgs(dialog.fields); } catch (error) { dialog.error = error.message; return; }
      const { board, revision, id, target, targetRevision } = owner;
      dialog.request = requestID();
      remember(owner.key, dialog.request);
      dialog.fields = [];
      return this._pluginSubmit('run', { board, revision, source: 'primary', command: id, args,
        request_id: dialog.request, confirmed: dialog.confirmed,
        ...(target && { ticket: target, target_revision: targetRevision }) });
    },

    pluginCheckCommand() {
      if (this.pluginDialog?.status !== 'uncertain' || !current(this, owner)) return;
      return this._pluginSubmit('requests/' + encodeURIComponent(this.pluginDialog.request));
    },

    pluginForgetRequest() {
      if (this.pluginDialog?.status !== 'uncertain') return;
      remember(owner.key, null);
      this.pluginCloseCommand();
    },

    async _pluginSubmit(path, body) {
      const session = owner;
      const dialog = this.pluginDialog;
      dialog.status = 'running';
      dialog.error = '';
      try {
        const response = await pluginRequest(path, { body });
        if (!current(this, session)) {
          if (this.pluginCatalog?.board === session.board && response.request_id === dialog.request) refreshCommand(this, session.id);
          return;
        }
        if (response.request_id !== dialog.request || !['complete', 'failed', 'uncertain'].includes(response.status)) {
          throw new Error('The daemon did not confirm this request.');
        }
        dialog.status = response.status;
        if (dialog.status !== 'uncertain') remember(session.key, null);
        if (session.view && dialog.status === 'failed' && response.error?.code === 'conflict') return staleView(this);
        dialog.error = response.error?.message || (dialog.status === 'failed' ? 'Command failed.' : '');
        if (response.result != null) dialog.result = JSON.stringify(response.result, null, 2);
      } catch (error) {
        if (!current(this, session)) return;
        const rejected = body && error.rejected;
        if (rejected) remember(session.key, null);
        if (rejected && session.view && error.status === 409) return staleView(this);
        dialog.status = rejected ? 'failed' : 'uncertain';
        dialog.error = error.message;
        if (rejected) return;
      }
      if (dialog.status !== 'uncertain') refreshCommand(this, session.id);
    },
  };
}
