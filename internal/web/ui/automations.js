import { canReturnInteractionFocus } from './dialogs.js';
import { managementRowClickConsumed, managementRowGesture } from './mobile-management.js';
import { termState } from './terminal.js';

const automationsFields = ['name', 'prompt', 'path', 'agent', 'model', 'schedule', 'timezone', 'workspace', 'overlap', 'timeout', 'enabled'];
const automationsBlank = () => ({ name: '', prompt: '', path: '', agent: '', model: '', schedule: '0 9 * * 1-5', timezone: 'UTC', workspace: 'worktree', overlap: 'skip', timeout: '30m', enabled: true, bot_id: '', unattended: false });
const automationsSpec = draft => {
  const spec = Object.fromEntries(automationsFields.map(key => [key, draft[key]]));
  if (draft.bot_id?.trim()) {
    spec.bot_id = draft.bot_id.trim();
    if (draft.unattended) spec.unattended = true;
  }
  if (draft.on?.length) {
    spec.on = draft.on.map(trigger => {
      const copy = { ...trigger };
      if (copy.to) copy.to = copy.to.slice();
      if (copy.from) copy.from = copy.from.slice();
      return copy;
    });
    if (!spec.schedule?.trim()) spec.schedule = '';
  }
  return spec;
};
const automationsID = () => crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), value => value.toString(16).padStart(2, '0')).join('');
const automationLabel = value => value ? value[0].toUpperCase() + value.slice(1).replaceAll('_', ' ') : '—';
const automationDate = { month: 'short', day: 'numeric' };
const automationTime = { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };

export function kontoraAutomations() {
  return {
    automations: [],
    automationsInitialized: false,
    automationsLoading: false,
    automationsAvailable: false,
    automationsError: '',
    automationsConflict: '',
    automationsPending: false,
    automationsToggling: {},
    automationsSelected: null,
    automationsDetail: false,
    automationsListOpener: null,
    automationsEditing: false,
    automationsDraft: automationsBlank(),
    automationsBaseline: '',
    automationsErrors: {},
    automationsFilter: 'all',
    automationsQuery: '',
    automationsMobileRevealed: null,
    automationsTab: 'runs',
    automationsMenu: false,
    automationsDeleteOpen: false,
    automationsDeleteTarget: null,
    automationsToast: '',
    automationsToastTimer: null,
    automationsNotice: '',
    automationsPreview: [],
    automationsPreviewHuman: '',
    automationsPreviewLoading: false,
    automationsPreviewError: '',
    automationsPreviewKey: '',
    automationsPreviewValidKey: '',
    automationsPreviewTimer: null,
    automationsYAML: '',
    automationsYAMLSeq: 0,
    automationsHistory: [],
    automationsHistoryTotal: 0,
    automationsHistoryLoading: false,
    automationsHistoryError: '',
    automationsLogRun: null,
    automationsLog: [],
    automationsLogLoading: false,
    automationsLogError: '',
    automationsLoadSeq: 0,
    automationsEditorSeq: 0,
    automationsPreviewSeq: 0,
    automationsHistorySeq: 0,
    automationsLogSeq: 0,
    automationsCreate: null,
    automationsRunReceipts: {},
    automationsBeforeUnload: null,
    automationsPresets: [
      { label: 'Every hour', value: '0 * * * *' }, { label: 'Every 6h', value: '0 */6 * * *' },
      { label: 'Daily 09:00', value: '0 9 * * *' }, { label: 'Weekdays 09:00', value: '0 9 * * 1-5' },
      { label: 'Nightly 03:00', value: '0 3 * * *' }, { label: 'Mondays 10:00', value: '0 10 * * 1' },
    ],
    automationsTimezones: typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [],

    async automationsRequest(path = '', options = {}) {
      const res = await fetch('/api/automations' + path, options);
      options.signal?.throwIfAborted();
      if (res.status === 401) this.needsAuth = true;
      const data = res.status === 204 ? null : await res.json().catch(error => {
        if (res.ok) throw error;
        return {};
      });
      if (!res.ok) {
        const error = new Error(data?.error || 'Automation request failed (' + res.status + ')');
        error.status = res.status;
        throw error;
      }
      return data;
    },

    automationsJSON(method, body) {
      return { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) };
    },

    async automationsOpen(list) {
      this.automationsInitialized = true;
      if (!this.automationsBeforeUnload) {
        this.automationsBeforeUnload = event => {
          if (!this.automationsDirty() && !this.automationsPending && !this.automationsCreate) return;
          event.preventDefault();
          event.returnValue = '';
        };
        window.addEventListener('beforeunload', this.automationsBeforeUnload);
      }
      if (!this.configCache) {
        try {
          const res = await fetch('/api/config');
          if (res.ok) this.configCache = await res.json();
        } catch { /* The editor can still accept an explicit agent and path. */ }
      }
      await (list || this.automationsRefresh({ join: true }));
    },

    async automationsRefresh({ join = false, signal } = {}) {
      if (this._appDestroyed) return;
      this.automationsInitialized = true;
      const shared = this._backgroundRead?.('automations', { join });
      if (shared) return shared.then(() => {});
      const seq = ++this.automationsLoadSeq;
      const knownIDs = new Set(this.automations.map(row => row.id));
      this.automationsLoading = true;
      try {
        const data = await this.automationsRequest(undefined, signal ? { signal } : undefined);
        if (seq !== this.automationsLoadSeq || signal?.aborted) return;
        const previous = this.automationsRow();
        this.automationsAvailable = data.available === true;
        this.automationsError = data.error || (data.available ? '' : 'Automations are unavailable.');
        const local = new Map(this.automations.map(row => [row.id, row]));
        const definitions = (data.definitions || []).map(row => {
          const old = local.get(row.id);
          local.delete(row.id);
          return this.automationsDefinitionNewer(old, row) ? old : row;
        });
        // A list snapshot taken before a create may not include the new row yet.
        if (this.automationsAvailable) {
          for (const [id, row] of local) if (!knownIDs.has(id)) definitions.push(row);
        }
        this.automations = definitions;
        const row = this.automationsRow();
        if (this.automationsEditing && this.automationsSelected && !this.automationsPending) {
          if (!row || row.revision !== this.automationsDraft.revision) {
            this.automationsConflict = 'The saved automation changed. Your draft is preserved. Reload the saved version before saving.';
          }
        }
        if (this.automationsDetail && !this.automationsEditing) {
          if (!row) this.automationsError = 'This automation is no longer available.';
          if (previous?.current_run?.n !== row?.current_run?.n || previous?.running !== row?.running) {
            this.closeTerminal();
            this.terminalRW = false;
          }
          if (!row?.running && this.automationsTab === 'session') this.automationsTab = 'runs';
          if (row?.running && this.automationsTab === 'session') this.$nextTick(() => this.openTerminal());
          await this.automationsLoadHistory(false);
        }
      } catch (error) {
        if (seq === this.automationsLoadSeq && !signal?.aborted) {
          this.automationsError = error.message;
          if (error.status === 503) this.automationsAvailable = false;
        }
      } finally {
        if (seq === this.automationsLoadSeq) this.automationsLoading = false;
      }
    },

    automationsMobileCounts() {
      const enabled = this.automations.filter(row => row.enabled).length;
      return { all: this.automations.length, enabled, paused: this.automations.length - enabled };
    },
    automationsMobileSummary() {
      if (this.automationsLoading && !this.automations.length) return 'Loading automations…';
      if (!this.automationsAvailable) return 'Automations unavailable';
      const count = this.automationsMobileCounts().enabled;
      const next = this.automations.reduce((earliest, row) => {
        const at = Date.parse(row.next);
        return row.enabled && at > 0 && (earliest === null || at < Date.parse(earliest)) ? row.next : earliest;
      }, null);
      return count + ' enabled' + (next ? ' · ' + this.automationsMobileNext(next) : '');
    },
    automationsMobileNext(next) {
      if (!(Date.parse(next) > 0)) return 'No next run';
      return 'Next run ' + this.automationsRelative(next);
    },
    automationsMobileSchedule(row) {
      if (row.on?.length && !row.schedule) return 'Runs on events';
      const label = row.schedule_human?.trim();
      // For complex schedules the API's human label is the raw expression.
      return label && label !== row.schedule?.trim().replace(/\s+/g, ' ') ? label : 'View schedule in details';
    },
    automationsTimingLabel(row) {
      return row.schedule_human || row.schedule || (row.on?.length ? 'Runs on events' : '');
    },
    automationsTriggerLabel(trigger) {
      return [trigger.event, trigger.from?.length && 'from: ' + trigger.from.join(', '),
        trigger.to?.length && 'to: ' + trigger.to.join(', '), trigger.project && 'project: ' + trigger.project].filter(Boolean).join(' · ');
    },
    automationsMobileLast(row) {
      const run = row.last_run;
      if (!run) return 'No runs yet';
      const outcome = this.automationsOutcome(run).replaceAll('_', ' ');
      const at = this.automationsRunTimestamp(run, true);
      return outcome.charAt(0).toUpperCase() + outcome.slice(1) + (at ? ' ' + this.automationsRelative(at) : '');
    },
    automationsMobileCanRun(row) {
      return this.automationsAvailable && !this.automationsPending && (!row.running || !!this.automationsRunReceipts[row.id]);
    },
    automationsMobileRowGesture(event, row) {
      managementRowGesture(event, () => {
        if (!this.isMobile || this.interactionOwner() || this.automationsDetail || this.automationsEditing) return false;
        this.automationsMobileRevealed = row.id;
        return true;
      });
    },
    automationsMobileOpenRow(row, event) {
      if (managementRowClickConsumed(event) || this.interactionOwner()) return;
      this.automationsMobileRevealed = null;
      this.automationsSelect(row, true, event.currentTarget);
    },
    automationsRow() { return this.automations.find(row => row.id === this.automationsSelected) || null; },
    automationsRunningCount() { return this.automations.filter(row => row.running).length; },
    automationsRows() {
      const tokens = this.automationsQuery.toLowerCase().match(/(?:[^\s"]+|"[^"]*")+/g) || [];
      return this.automations.filter(row => (this.automationsFilter === 'all' || (this.automationsFilter === 'enabled' ? row.enabled : !row.enabled))
        && tokens.every(token => {
          const [field, ...value] = token.split(':');
          const needle = value.join(':').replaceAll('"', '');
          if (field === 'project' && value.length) return this.automationsProject(row).toLowerCase().includes(needle);
          if (field === 'agent' && value.length) return (row.agent || '').toLowerCase().includes(needle);
          return [row.id, row.key, row.name, row.schedule, row.schedule_human, row.path, row.agent, this.automationsProject(row)].join(' ').toLowerCase().includes(token.replaceAll('"', ''));
        }));
    },
    automationsProject(row) {
      return (typeof row?.project === 'string' ? row.project : row?.project?.name) || (this.configCache?.projects || []).find(project => project.path === row?.path)?.name || '';
    },
    automationsProjectColor(row) {
      const project = (this.configCache?.projects || []).find(project => project.path === row?.path || project.name === this.automationsProject(row));
      return this.pipelineColorByName(project?.pipeline || this.pathBasename(row?.path || ''));
    },
    automationsKey() {
      if (this.automationsDraft.key) return this.automationsDraft.key;
      const slug = this.automationsDraft.name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || 'untitled';
      return (/^[a-z]/.test(slug) ? slug : 'automation-' + slug).slice(0, 100).replace(/-$/, '');
    },
    automationsDirty() { return this.automationsEditing && JSON.stringify(this.automationsDraft) !== this.automationsBaseline; },
    automationsSetDraftEnabled(enabled) {
      // Manual only pauses automatic runs without removing the schedule or triggers.
      this.automationsDraft.enabled = enabled;
      this.automationsDraftChanged();
    },
    automationsBotOptions() {
      const bots = this.botsRows || [];
      const id = this.automationsDraft.bot_id;
      const options = [{ id: '', name: 'No bot' }, ...bots];
      // Keep the attachment visible when the bot list has not loaded.
      if (id && !bots.some(bot => bot.id === id)) options.push({ id, name: id });
      return options;
    },
    automationsPickBot(id) {
      this.automationsDraft.bot_id = id;
      this.automationsDraft.unattended = false;
      this.automationsDraftChanged();
    },
    automationsCanGrant() {
      const { id, bot_id: botID } = this.automationsDraft;
      const saved = this.automationsRow();
      return !!(id && botID && saved?.id === id && saved.bot_id === botID);
    },
    automationsGrantOn() {
      return this.automationsCanGrant() && this.automationsDraft.unattended;
    },
    automationsToggleGrant() {
      if (!this.automationsCanGrant() || this.automationsPending || this.automationsCreate) return;
      this.automationsDraft.unattended = !this.automationsDraft.unattended;
      this.automationsDraftChanged();
    },
    automationsGrantHelp() {
      const id = this.automationsDraft.bot_id;
      if (!id) return 'Attach a bot first. A grant belongs to one attachment.';
      if (!this.automationsCanGrant()) return 'Save the attachment before granting unattended changes. A new or changed attachment starts without a grant.';
      if (this.automationsGrantOn()) return 'On. Bot tools in this automation’s runs can change or delete board records without asking.';
      const name = this.botsRows?.find(bot => bot.id === id)?.name || id;
      return 'Off. Runs get ' + name + '’s brief and memory and can ask questions, but cannot change the board.';
    },
    automationsDraftSpec() {
      return automationsSpec({ ...this.automationsDraft, unattended: this.automationsGrantOn() });
    },
    automationsConfirmReplace() {
      if (this.automationsPending) return false;
      return (!this.automationsDirty() && !this.automationsCreate) || window.confirm(this.automationsCreate
        ? 'The create request is unconfirmed. Leave without retrying? The automation may already exist.' : 'Discard unsaved automation changes?');
    },
    automationsAdopt(row) {
      this.automationsDraft = { ...automationsBlank(), ...automationsSpec(row), id: row.id, key: row.key, revision: row.revision };
      this.automationsBaseline = JSON.stringify(this.automationsDraft);
      this.automationsConflict = '';
      this.automationsErrors = {};
      this.automationsDraftChanged();
    },
    automationsDefinitionNewer(a, b) {
      if (!a) return false;
      if (a.revision !== b.revision) return a.revision > b.revision;
      const latest = row => [row.current_run, row.last_run].filter(Boolean).sort((x, y) => y.n - x.n || y.revision - x.revision)[0];
      const x = latest(a), y = latest(b);
      return !!x && (!y || x.n > y.n || (x.n === y.n && x.revision > y.revision));
    },
    automationsUpsert(row) {
      if (typeof row?.id !== 'string' || !row.id || !Number.isSafeInteger(row.revision) || row.revision < 1) throw new Error('Invalid automation response.');
      const old = this.automations.find(item => item.id === row.id);
      if (this.automationsDefinitionNewer(old, row)) return old;
      this.automations = old ? this.automations.map(item => item.id === row.id ? row : item) : [...this.automations, row];
      return row;
    },

    automationsFocusDetail() {
      const seq = this.automationsEditorSeq;
      this.$nextTick(() => {
        if (seq !== this.automationsEditorSeq || !this.automationsDetail || this.automationsEditing) return;
        const detail = globalThis.document?.querySelector('#automations-view .automations-detail');
        const back = detail?.querySelector('[data-automation-back]');
        const tab = detail?.querySelector('[role="tab"][aria-selected="true"]');
        const target = canReturnInteractionFocus(this, back) ? back : tab;
        if (canReturnInteractionFocus(this, target)) target.focus({ preventScroll: true });
      });
    },
    automationsFocusEditor() {
      const seq = this.automationsEditorSeq;
      this.$nextTick(() => {
        // The opener may have unmounted, so look up the new input in the view.
        const name = globalThis.document?.querySelector('#automations-view #automation-name');
        if (seq === this.automationsEditorSeq && canReturnInteractionFocus(this, name)) name.focus();
      });
    },
    async automationsSelect(row, writeRoute = true, opener = null) {
      if (this.automationsSelected === row.id && this.automationsDetail && !this.automationsEditing) return true;
      if (!this.automationsConfirmReplace()) return false;
      if (opener || this.automationsSelected !== row.id) this.automationsListOpener = opener;
      if (writeRoute) ++this._navigationSeq;
      const seq = ++this.automationsEditorSeq;
      this.closeAgentPicker(false);
      this.closeTerminal();
      this.terminalRW = false;
      this.automationsCancelPreview();
      this.automationsSelected = row.id;
      this.automationsDetail = true;
      this.automationsEditing = false;
      this.automationsMenu = false;
      this.automationsCreate = null;
      this.automationsConflict = '';
      this.automationsNotice = '';
      this.automationsHistory = [];
      this.automationsHistoryTotal = 0;
      this.automationsHistoryLoading = true;
      this.automationsLogRun = null;
      ++this.automationsLogSeq;
      this.automationsTab = row.running ? 'session' : 'runs';
      if (writeRoute) {
        this.writeHash();
        this.automationsFocusDetail();
      }
      try {
        const full = await this.automationsRequest('/' + encodeURIComponent(row.id));
        if (seq !== this.automationsEditorSeq || this.automationsSelected !== row.id) return false;
        if (full.id !== row.id) throw new Error('The server returned a different automation.');
        const current = this.automationsUpsert(full);
        this.automationsTab = current.running ? 'session' : 'runs';
        await this.automationsLoadHistory(false);
        if (seq !== this.automationsEditorSeq) return false;
        if (this.automationsTab === 'session') this.$nextTick(() => this.openTerminal());
        return true;
      } catch (error) {
        if (seq === this.automationsEditorSeq) {
          this.automationsError = error.message;
          this.automationsHistoryLoading = false;
        }
        return false;
      }
    },

    automationsNew(copy = null, writeRoute = true) {
      if (!this.automationsConfirmReplace()) return false;
      if (writeRoute) ++this._navigationSeq;
      ++this.automationsEditorSeq;
      this.closeTerminal();
      this.terminalRW = false;
      this.closeAgentPicker(false);
      this.automationsCancelPreview();
      this.automationsSelected = null;
      this.automationsListOpener = null;
      this.automationsDetail = false;
      this.automationsEditing = true;
      this.automationsCreate = null;
      this.automationsMenu = false;
      const project = this.configCache?.projects?.[0];
      this.automationsDraft = copy ? { ...automationsBlank(), ...automationsSpec(copy), name: copy.name + ' (copy)', enabled: false, unattended: false }
        : { ...automationsBlank(), path: project?.path || '', agent: project?.agent || this.configCache?.default_agent || this.configCache?.agents?.[0] || '' };
      this.automationsBaseline = JSON.stringify(this.automationsDraft);
      this.automationsErrors = {};
      this.automationsConflict = '';
      this.automationsNotice = '';
      this.automationsDraftChanged();
      if (writeRoute) this.writeHash();
      this.automationsFocusEditor();
      void this.botsLoadProfiles?.().catch(() => {});
      return true;
    },
    automationsEdit(row = this.automationsRow(), writeRoute = true) {
      if (!row || !this.automationsConfirmReplace()) return false;
      if (writeRoute) ++this._navigationSeq;
      ++this.automationsEditorSeq;
      this.closeTerminal();
      this.terminalRW = false;
      this.automationsSelected = row.id;
      this.automationsDetail = true;
      this.automationsEditing = true;
      this.automationsMenu = false;
      this.automationsCreate = null;
      this.automationsNotice = '';
      this.automationsAdopt(row);
      void this.botsLoadProfiles?.().catch(() => {});
      if (writeRoute) {
        this.writeHash();
        this.automationsFocusEditor();
      }
      return true;
    },
    automationsLeave() {
      ++this.automationsEditorSeq;
      ++this.automationsHistorySeq;
      ++this.automationsLogSeq;
      this.closeAgentPicker(false);
      this.closeTerminal();
      this.terminalRW = false;
      this.automationsEditing = false;
      this.automationsDetail = false;
      this.automationsSelected = null;
      this.automationsListOpener = null;
      this.automationsCreate = null;
      this.automationsDeleteOpen = false;
      this.automationsMenu = false;
      this.automationsMobileRevealed = null;
      this.automationsCancelPreview();
    },
    async automationsBack(writeRoute = true, list = false) {
      if (!this.automationsConfirmReplace()) return false;
      if (writeRoute) ++this._navigationSeq;
      const row = this.automationsRow();
      if (this.automationsEditing && row && !list) {
        this.automationsEditing = false;
        this.automationsDetail = false;
        const selected = this.automationsSelect(row, false);
        if (writeRoute) this.automationsFocusDetail();
        await selected;
      } else {
        const opener = this.automationsListOpener;
        this.automationsLeave();
        if (writeRoute) {
          const seq = this.automationsEditorSeq;
          this.$nextTick(() => {
            if (seq !== this.automationsEditorSeq) return;
            const list = globalThis.document?.querySelector('#automations-view .automations-list');
            const filter = list?.querySelector('input[type="search"]');
            const name = [...(list?.querySelectorAll('[data-automation-open]') || [])]
              .find(button => button.dataset.automationOpen === row?.id);
            [opener, name, filter].find(el => canReturnInteractionFocus(this, el))?.focus();
          });
        }
      }
      if (writeRoute) this.writeHash();
      return true;
    },
    async automationsApplyRoute(route, navigation) {
      const mode = route.automationsMode || 'list';
      if (mode === 'new') return this.automationsEditing && !this.automationsSelected ? true : this.automationsNew(null, false);
      if (mode === 'list') return !this.automationsDetail && !this.automationsEditing ? true : this.automationsBack(false, true);
      if (this.automationsSelected === route.automationsId && (mode === 'edit') === this.automationsEditing) return true;
      if (this.automationsSelected === route.automationsId && this.automationsEditing) return this.automationsBack(false);
      const row = this.automations.find(item => item.id === route.automationsId) || { id: route.automationsId };
      if (await this.automationsSelect(row, false) === false || navigation !== this._navigationSeq) return false;
      return mode === 'edit' ? this.automationsEdit(this.automationsRow(), false) : true;
    },
    async automationsReload() {
      if (!this.automationsConfirmReplace()) return false;
      const id = this.automationsSelected;
      const seq = ++this.automationsEditorSeq;
      try {
        const row = await this.automationsRequest('/' + encodeURIComponent(id));
        if (seq !== this.automationsEditorSeq || id !== this.automationsSelected) return false;
        this.automationsAdopt(this.automationsUpsert(row));
        return true;
      } catch (error) { if (seq === this.automationsEditorSeq) this.automationsNotice = error.message; return false; }
    },

    automationsCancelPreview() {
      clearTimeout(this.automationsPreviewTimer);
      ++this.automationsPreviewSeq;
      this.automationsPreviewKey = '';
      this.automationsPreviewValidKey = '';
      this.automationsPreviewLoading = false;
      this.automationsPreview = [];
    },
    automationsSchedulePreview(force = false) {
      if (!this.automationsEditing) return;
      const { schedule, timezone, on } = this.automationsDraft;
      const key = schedule?.trim() ? JSON.stringify({ schedule, timezone }) : '';
      if (key && !force && key === this.automationsPreviewKey) return;
      this.automationsCancelPreview();
      this.automationsPreviewKey = key;
      this.automationsPreviewHuman = '';
      this.automationsPreviewError = !key && !on?.length ? 'A schedule is required.' : '';
      if (!key) return;
      const seq = this.automationsPreviewSeq;
      this.automationsPreviewLoading = true;
      this.automationsPreviewTimer = setTimeout(async () => {
        try {
          const data = await this.automationsRequest('/preview', this.automationsJSON('POST', JSON.parse(key)));
          if (seq !== this.automationsPreviewSeq) return;
          this.automationsPreview = data.occurrences || [];
          this.automationsPreviewHuman = data.human || '';
          this.automationsPreviewValidKey = key;
        } catch (error) {
          if (seq === this.automationsPreviewSeq) this.automationsPreviewError = error.message;
        } finally { if (seq === this.automationsPreviewSeq) this.automationsPreviewLoading = false; }
      }, 250);
    },
    async automationsDraftChanged() {
      this.automationsSchedulePreview();
      const seq = ++this.automationsYAMLSeq;
      const key = this.automationsKey();
      const spec = this.automationsDraftSpec();
      try {
        const yaml = await import('/vendor/yaml@2.9.1/yaml.mjs');
        const text = yaml.stringify({ automations: { [key]: spec } }, { lineWidth: 0 });
        if (seq === this.automationsYAMLSeq) this.automationsYAML = text;
      } catch (error) { if (seq === this.automationsYAMLSeq) this.automationsYAML = 'Preview unavailable: ' + error.message; }
    },
    automationsYAMLLines() {
      return this.automationsYAML.trimEnd().split('\n').map(text => ({ text: text || ' ',
        class: text === 'automations:' ? 'text-tx-4' : /^ {2}\S/.test(text) ? 'text-st-open'
          : /^ {4}enabled: false$/.test(text) ? 'text-st-paused' : /^ {6}/.test(text) ? 'text-tx-2' : 'text-tx-3' }));
    },
    automationsCanSave() {
      // An uncertain create reconciles the captured receipt even if the draft changed.
      const draft = this.automationsDraft;
      return this.automationsAvailable && !this.automationsPending && !this.automationsConflict && !this.automationsToggling[this.automationsSelected]
        && (this.automationsCreate || (draft.name.trim() && draft.path.trim() && draft.agent.trim() && draft.prompt.trim()
          && (draft.schedule?.trim() ? this.automationsPreviewValidKey === JSON.stringify({ schedule: draft.schedule, timezone: draft.timezone }) : !!draft.on?.length)));
    },
    async automationsSaveDraft(runNow = false) {
      if (!this.automationsCanSave()) return;
      const draft = this.automationsDraft;
      const seq = this.automationsEditorSeq;
      if (!draft.id && !this.automationsCreate) this.automationsCreate = { request_id: automationsID(), key: this.automationsKey(), definition: this.automationsDraftSpec(), runNow };
      const create = this.automationsCreate;
      this.automationsPending = true;
      this.automationsNotice = '';
      let saved;
      try {
        const payload = create ? { request_id: create.request_id, key: create.key, definition: create.definition }
          : { revision: draft.revision, definition: this.automationsDraftSpec() };
        saved = this.automationsUpsert(await this.automationsRequest(draft.id ? '/' + encodeURIComponent(draft.id) : '', this.automationsJSON(draft.id ? 'PUT' : 'POST', payload)));
        if (seq !== this.automationsEditorSeq) return;
        this.automationsCreate = null;
        this.automationsSelected = saved.id;
        this.automationsAdopt(saved);
        this.automationsNotify((create ? 'created' : 'saved') + ' automations.' + saved.key);
      } catch (error) {
        if (seq !== this.automationsEditorSeq) return;
        if (error.status >= 400 && error.status < 500) this.automationsCreate = null;
        this.automationsNotice = error.message + (this.automationsCreate ? ' Retry save to confirm the original request.' : '');
        if (error.status === 409) this.automationsConflict = 'The saved automation changed. Your draft is preserved. Reload the saved version before saving.';
      } finally { this.automationsPending = false; }
      if (!saved || seq !== this.automationsEditorSeq) return;
      if (await this.automationsSelect(saved)) {
        if (create ? create.runNow : runNow) await this.automationsRun(saved);
      }
    },

    async automationsToggle(row) {
      if (!row || !this.automationsAvailable || this.automationsPending || this.automationsToggling[row.id]) return;
      this.automationsToggling[row.id] = true;
      this.automationsError = '';
      try {
        const saved = await this.automationsRequest('/' + encodeURIComponent(row.id) + (row.enabled ? '/pause' : '/resume'), this.automationsJSON('POST', { revision: row.revision }));
        this.automationsUpsert(saved);
        if (this.automationsEditing && this.automationsSelected === row.id && this.automationsDraft.revision !== saved.revision) {
          this.automationsConflict = 'The automation state changed. Your draft is preserved. Reload the saved version before saving.';
        }
        this.automationsNotify(row.id + (saved.on?.length ? ' automatic runs ' : ' schedule ') + (saved.enabled ? 'resumed' : 'paused'));
      } catch (error) { this.automationsError = error.message; }
      finally { delete this.automationsToggling[row.id]; }
    },
    async automationsRun(row = this.automationsRow()) {
      if (!row || !this.automationsAvailable || this.automationsPending) return;
      const request = this.automationsRunReceipts[row.id] ||= automationsID();
      this.automationsError = '';
      this.automationsPending = true;
      try {
        const run = this.automationsCheckRun(await this.automationsRequest('/' + encodeURIComponent(row.id) + '/run', this.automationsJSON('POST', { request_id: request })), row.id);
        delete this.automationsRunReceipts[row.id];
        this.automationsNotify(run.outcome === 'skipped' ? row.id + ' is already running · overlap: skip' : 'started ' + row.id + ' · run #' + run.n);
        await this.automationsRefresh();
        if (this.automationsSelected === row.id && this.automationsRow()?.running) this.automationsSwitchTab('session');
      } catch (error) {
        if (error.status >= 400 && error.status < 500) delete this.automationsRunReceipts[row.id];
        this.automationsError = error.message + (this.automationsRunReceipts[row.id] ? ' Retry run now to confirm the same request.' : '');
      } finally { this.automationsPending = false; }
    },
    automationsCheckRun(run, id) {
      if (run?.automation_id !== id || !Number.isSafeInteger(run.n) || run.n < 1) throw new Error('Invalid automation run response.');
      return run;
    },
    automationsCanStop(row = this.automationsRow()) { return !!row?.current_run && row.current_run.phase !== 'terminal'; },
    async automationsStop() {
      const row = this.automationsRow();
      if (!row?.current_run || this.automationsPending) return;
      this.automationsError = '';
      this.automationsPending = true;
      try {
        const run = await this.automationsRequest('/' + encodeURIComponent(row.id) + '/stop', this.automationsJSON('POST', { n: row.current_run.n }));
        this.automationsNotify((run.phase === 'terminal' ? 'stopped ' : 'stop requested for ') + row.id + ' · run #' + run.n);
        await this.automationsRefresh();
      } catch (error) { this.automationsError = error.message; }
      finally { this.automationsPending = false; }
    },
    automationsMenuItems(host) {
      return [...host.querySelectorAll('[role="menuitem"]:not(:disabled)')];
    },
    automationsToggleMenu(trigger) {
      const host = trigger.parentElement;
      if (this.automationsMenu) this.automationsCloseMenu(host);
      else this.automationsOpenMenu(host);
    },
    automationsOpenMenu(host, last = false) {
      this.automationsMenu = true;
      this.$nextTick(() => {
        if (!this.automationsMenu || !host.isConnected) return;
        const target = this.automationsMenuItems(host).at(last ? -1 : 0);
        if (canReturnInteractionFocus(this, target)) target.focus();
      });
    },
    automationsCloseMenu(host) {
      this.automationsMenu = false;
      const trigger = host.querySelector('[data-automations-menu-trigger]');
      if (canReturnInteractionFocus(this, trigger)) trigger.focus();
    },
    automationsMenuKey(event) {
      const host = event.currentTarget;
      if (!this.automationsMenu) {
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          event.preventDefault();
          this.automationsOpenMenu(host, event.key === 'ArrowUp');
        }
        return;
      }
      if (event.key === 'Escape' || event.key === 'Tab') {
        // Tab continues natively from the trigger, outside the menu items.
        if (event.key === 'Escape') {
          event.stopPropagation();
          event.preventDefault();
        }
        this.automationsCloseMenu(host);
        return;
      }
      if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return;
      event.preventDefault();
      const items = this.automationsMenuItems(host);
      if (!items.length) return;
      const index = items.indexOf(event.target);
      const next = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1
        : event.key === 'ArrowDown' ? (index + 1) % items.length
        : index <= 0 ? items.length - 1 : index - 1;
      items[next].focus();
    },
    automationsOpenDelete(trigger = globalThis.document?.activeElement) {
      if (!this.automationsRow() || this.automationsPending) return;
      const menu = trigger?.closest?.('[role="menu"]');
      this.rememberDialogTrigger?.('automation-delete', menu?.parentElement?.querySelector('[data-automations-menu-trigger]') || trigger);
      this.automationsDeleteTarget = { ...this.automationsRow() };
      this.automationsError = '';
      this.automationsDeleteOpen = true;
      this.automationsMenu = false;
    },
    automationsCloseDelete() {
      if (this.automationsPending) return;
      this.automationsDeleteOpen = false;
    },
    async automationsDelete() {
      const row = this.automationsDeleteTarget;
      if (!row || this.automationsPending) return;
      this.automationsError = '';
      this.automationsPending = true;
      try {
        await this.automationsRequest('/' + encodeURIComponent(row.id), this.automationsJSON('DELETE', { revision: row.revision }));
        this.automations = this.automations.filter(item => item.id !== row.id);
        ++this.automationsLoadSeq;
        this.automationsLoading = false;
        this.automationsLeave();
        this.writeHash();
        this.automationsNotify('deleted ' + row.id + ' · logs kept');
      } catch (error) { this.automationsError = error.message; }
      finally { this.automationsPending = false; }
    },
    automationsNotify(text) {
      clearTimeout(this.automationsToastTimer);
      this.automationsToast = text;
      this.automationsToastTimer = setTimeout(() => { this.automationsToast = ''; }, 2400);
    },

    async automationsLoadHistory(more = false) {
      const id = this.automationsSelected;
      if (!id || !this.automationsDetail) return;
      const seq = ++this.automationsHistorySeq;
      const offset = more ? this.automationsHistory.length : 0;
      const limit = more ? 20 : Math.min(200, Math.max(24, this.automationsHistory.length));
      this.automationsHistoryLoading = true;
      this.automationsHistoryError = '';
      try {
        const data = await this.automationsRequest('/' + encodeURIComponent(id) + '/runs?offset=' + offset + '&limit=' + limit);
        if (seq !== this.automationsHistorySeq || id !== this.automationsSelected) return;
        const page = data.runs || [];
        this.automationsHistory = more
          ? [...this.automationsHistory, ...page.filter(run => !this.automationsHistory.some(old => old.n === run.n))]
          : [...page, ...this.automationsHistory.filter(run => page.length && run.n < page.at(-1).n)];
        this.automationsHistoryTotal = data.total || 0;
      } catch (error) { if (seq === this.automationsHistorySeq) this.automationsHistoryError = error.message; }
      finally { if (seq === this.automationsHistorySeq) this.automationsHistoryLoading = false; }
    },
    automationsFollow() { termState.term?.scrollToBottom(); },
    automationsReconnect() {
      this.closeTerminal();
      this.$nextTick(() => this.openTerminal());
    },
    automationsSwitchTab(tab) {
      if (tab === 'session' && !this.automationsRow()?.running) tab = 'runs';
      this.automationsTab = tab;
      this.automationsMenu = false;
      if (tab === 'session') this.$nextTick(() => this.terminalOpen ? this.refitTerminal() : this.openTerminal());
    },
    automationsTabKey(event) {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
      const tabs = [...event.currentTarget.querySelectorAll('[role="tab"]')].filter(tab => tab.getClientRects().length);
      const i = tabs.indexOf(event.target);
      if (i < 0) return;
      event.preventDefault();
      const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1
        : (i + (event.key === 'ArrowLeft' ? -1 : 1) + tabs.length) % tabs.length;
      tabs[next].focus();
      this.automationsSwitchTab(tabs[next].dataset.automationTab);
    },
    automationsOutputSubject() {
      const row = this.automationsRow();
      const run = row?.current_run;
      if (this.currentView !== 'automations' || !this.automationsDetail || this.automationsEditing || !row?.running || !run) return null;
      return { ...row, kind: 'automation', status: 'in_progress', automation_id: row.id, n: run.n, run: run.n, current_run: run };
    },
    automationsRunActive(run) { return !!run && ['preparing', 'running', 'stopping'].includes(run.phase); },
    automationsOutcome(run) { return run?.outcome || run?.phase || '—'; },
    automationsOutcomeClass(run) {
      if (run?.outcome === 'complete') return 'text-ok';
      if (run?.outcome === 'failed' || run?.phase === 'recovery_required') return 'text-st-cancel';
      if (this.automationsRunActive(run)) return 'text-st-progress';
      return 'text-tx-faint';
    },
    automationsStatus(row) {
      if (row.running && !row.current_run) return 'Running';
      if (this.automationsCanStop(row)) return this.automationsOutcomeLabel(row.current_run);
      return !row.enabled ? 'Paused' : row.schedule ? 'Scheduled' : 'Enabled';
    },
    automationsOutcomeLabel(run) { return automationLabel(this.automationsOutcome(run)); },
    automationsTriggerName(run) { return automationLabel(run?.trigger); },
    automationsFacts(row) {
      const next = row.enabled && Date.parse(row.next) > 0;
      return [
        { label: 'Next run', icon: 'automations', value: !row.enabled ? 'Paused' : next ? this.automationsDateLabel(row.next, row.timezone, { weekday: 'short', ...automationTime }) : '—',
          hint: !row.enabled ? 'Resume automatic runs' : next ? this.automationsRelative(row.next) : row.on?.length ? 'Runs on events' : 'No run scheduled', desktop: true },
        { label: 'Runs', icon: 'in_progress', value: row.runs_total ?? this.automationsHistoryTotal, hint: 'Recorded runs' },
        { label: 'Success', icon: 'done', value: row.success_rate == null ? '—' : Math.round(row.success_rate) + '%', hint: 'Finished runs, excluding skips' },
        { label: 'Average wall', mobileLabel: 'Avg wall', icon: 'automations', value: this.automationsDuration(row.avg_wall), hint: 'Finished runs' },
        { label: 'Spend', icon: 'stats', value: this.automationsCost(row.spend_30d), hint: 'Last 30 days · estimate', desktop: true },
      ];
    },
    automationsStrip() { return this.automationsHistory.slice(0, 24).reverse(); },
    automationsStripLegend() {
      const counts = new Map([['complete', 0], ['failed', 0], ['skipped', 0]]);
      for (const run of this.automationsHistory.slice(0, 24)) {
        const state = this.automationsOutcome(run);
        counts.set(state, (counts.get(state) || 0) + 1);
      }
      return [...counts].map(([state, count]) => ({ state, label: count + ' ' + state.replaceAll('_', ' ') }));
    },
    async automationsOpenRun(run) {
      if (this.automationsRunActive(run) && this.automationsRow()?.current_run?.n === run.n) { this.automationsSwitchTab('session'); return; }
      this.automationsTab = 'runs';
      const opening = !this.automationsLogRun;
      this.automationsLogRun = run;
      this.automationsLog = [];
      this.automationsLogError = '';
      this.automationsLogLoading = true;
      const seq = ++this.automationsLogSeq;
      const id = this.automationsSelected;
      this.$nextTick(() => {
        if (seq !== this.automationsLogSeq || this.automationsTab !== 'runs') return;
        const log = globalThis.document?.querySelector('#automations-view .automations-run-log');
        if (opening || !log?.contains(document.activeElement) || document.activeElement.disabled) {
          const title = log?.querySelector('#automation-run-title');
          if (canReturnInteractionFocus(this, title)) {
            title.focus({ preventScroll: true });
            (this.isMobile ? log.closest('.automations-detail') : log).scrollTop = 0;
          }
        }
      });
      try {
        const data = await this.automationsRequest('/' + encodeURIComponent(id) + '/runs/' + run.n + '/log');
        if (seq === this.automationsLogSeq && id === this.automationsSelected) this.automationsLog = data.lines || [];
      } catch (error) { if (seq === this.automationsLogSeq) this.automationsLogError = error.message; }
      finally { if (seq === this.automationsLogSeq) this.automationsLogLoading = false; }
    },
    automationsAllRuns() {
      const n = this.automationsLogRun?.n;
      const seq = ++this.automationsLogSeq;
      this.automationsLogRun = null;
      this.automationsLogLoading = false;
      this.$nextTick(() => {
        if (seq !== this.automationsLogSeq) return;
        const detail = globalThis.document?.querySelector('#automations-view .automations-detail');
        const opener = detail?.querySelector('[data-automation-run="' + n + '"]');
        if (canReturnInteractionFocus(this, opener)) opener.focus();
      });
    },
    automationsRunIndex() { return this.automationsHistory.findIndex(run => run.n === this.automationsLogRun?.n); },
    automationsCanStep(delta) {
      const index = this.automationsRunIndex();
      return !this.automationsHistoryLoading && index >= 0 && (delta < 0 ? index > 0 : index + 1 < this.automationsHistoryTotal);
    },
    automationsStepLabel(delta) {
      const index = this.automationsRunIndex();
      const adjacent = index >= 0 ? this.automationsHistory[index + delta]?.n : null;
      return (delta < 0 ? 'Newer' : 'Older') + (adjacent ? ' · #' + adjacent : '');
    },
    async automationsStepRun(delta) {
      const id = this.automationsSelected;
      const n = this.automationsLogRun?.n;
      let index = this.automationsRunIndex();
      if (index < 0) return;
      if (delta > 0 && index + 1 >= this.automationsHistory.length && this.automationsHistory.length < this.automationsHistoryTotal) await this.automationsLoadHistory(true);
      if (id !== this.automationsSelected || n !== this.automationsLogRun?.n) return;
      index = this.automationsRunIndex();
      const run = this.automationsHistory[index + delta];
      if (run) await this.automationsOpenRun(run);
    },
    automationsRawURL() { return '/api/automations/' + encodeURIComponent(this.automationsSelected) + '/runs/' + this.automationsLogRun?.n + '/log?raw=1'; },
    automationsLogClass(line) {
      return ({ tool_call: 'text-accent-bright', tool_result: 'text-tx-log', success: 'text-ok', warning: 'text-warn', error: 'text-err', lifecycle: 'text-tx-3' })[line.kind] || 'text-tx';
    },
    automationsRunTimezone(run) { return run?.spec?.timezone || this.automationsRow()?.timezone; },
    automationsRunDate(run, options) {
      return this.automationsDateLabel(this.automationsRunTimestamp(run), this.automationsRunTimezone(run), options);
    },
    automationsRunTime(run, started = false) {
      return this.automationsDateLabel(started ? run?.started_at : this.automationsRunTimestamp(run), this.automationsRunTimezone(run), automationTime);
    },
    automationsRunMeta(run, log = false) {
      const date = this.automationsRunDate(run, { weekday: 'short', ...automationDate });
      return [date !== '—' && date, (!log || !(Date.parse(run.started_at) > 0)) && date !== '—' && this.automationsRunTime(run), run.trigger && this.automationsTriggerName(run),
        log && run.exit_code != null && 'exit ' + run.exit_code, !log && run.cost != null && this.automationsCost(run.cost)].filter(Boolean).join(' · ');
    },
    automationsLogTime(value) { return this.automationsDateLabel(value, this.automationsRunTimezone(this.automationsLogRun), { ...automationTime, second: '2-digit' }); },
    automationsWall(run) {
      const start = Date.parse(run?.started_at);
      if (!Number.isFinite(start) || start <= 0) return '—';
      const completed = Date.parse(run.completed_at);
      const end = completed > 0 ? completed : (this.now || Date.now());
      return this.automationsDuration(Math.max(0, (Number(end) - start) / 1000));
    },
    automationsDuration(seconds) {
      if (seconds == null || !Number.isFinite(Number(seconds))) return '—';
      const s = Math.floor(Number(seconds));
      return s >= 3600 ? Math.floor(s / 3600) + 'h ' + Math.floor(s % 3600 / 60) + 'm' : Math.floor(s / 60) + 'm ' + s % 60 + 's';
    },
    automationsDateLabel(value, timezone = this.automationsRow()?.timezone || this.automationsDraft.timezone,
      options = { weekday: 'short', ...automationDate, ...automationTime }) {
      if (!value || !Number.isFinite(Date.parse(value)) || Date.parse(value) < 0) return '—';
      try { return new Intl.DateTimeFormat(undefined, { timeZone: timezone || 'UTC', ...options }).format(new Date(value)); }
      catch { return 'Invalid timezone'; }
    },
    automationsHistoryDate(run) {
      return this.automationsRunDate(run, { ...automationDate, ...automationTime });
    },
    automationsPreviewDate(value) {
      return this.automationsDateLabel(value, this.automationsDraft.timezone, { weekday: 'short', ...automationTime });
    },
    automationsRunTimestamp(run, completed = false) {
      return (completed ? [run?.completed_at, run?.started_at, run?.accepted_at, run?.scheduled_for]
        : [run?.started_at, run?.accepted_at, run?.scheduled_for]).find(value => Date.parse(value) > 0) || '';
    },
    automationsRelative(value) {
      if (!(Date.parse(value) > 0)) return '—';
      const diff = Date.parse(value) - Number(this.now || Date.now());
      if (!Number.isFinite(diff)) return '—';
      const minutes = Math.max(1, Math.round(Math.abs(diff) / 60000));
      const label = minutes >= 1440 ? Math.floor(minutes / 1440) + 'd' : minutes >= 60 ? Math.floor(minutes / 60) + 'h ' + minutes % 60 + 'm' : minutes + 'm';
      return diff >= 0 ? 'in ' + label : label + ' ago';
    },
    automationsNextLabel(row) {
      if (!row.enabled) return 'paused';
      if (!(Date.parse(row.next) > 0)) return '—';
      try {
        const time = new Intl.DateTimeFormat(undefined, { timeZone: row.timezone || 'UTC', weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(new Date(row.next));
        return time + ' · ' + this.automationsRelative(row.next);
      } catch { return 'Invalid timezone'; }
    },
    automationsCost(value) { return value == null || value === '' ? '—' : this.formatCostUSD(value) || '—'; },
    automationsConfigPath() { return this.configCache?.config_path || 'Config path unavailable'; },
    automationsLogDir(row) {
      const root = this.configCache?.logs_dir;
      return root && row?.key ? root.replace(/\/+$/, '') + '/automations/' + row.key + '/' : 'Log directory unavailable';
    },
    automationsRailDetails(row) {
      return [ ['id', row.id], ['key', row.key], ['agent', row.agent || 'default'], ['model', row.model || 'agent default'], ['path', row.path],
        ['workspace', row.workspace === 'repo' ? 'repo checkout' : 'fresh worktree per run'], ['overlap', row.overlap], ['timeout', row.timeout],
        ['timezone', row.timezone], ['config', this.automationsConfigPath()],
        ['logs', this.automationsLogDir(row)], ['created', this.automationsDateLabel(row.created_at, row.timezone)] ];
    },
    automationsDispose() {
      this.automationsCancelPreview();
      clearTimeout(this.automationsToastTimer);
      window.removeEventListener('beforeunload', this.automationsBeforeUnload);
      this.automationsBeforeUnload = null;
      ++this.automationsLoadSeq;
      ++this.automationsHistorySeq;
      ++this.automationsLogSeq;
      ++this.automationsEditorSeq;
      ++this.automationsYAMLSeq;
    },
  };
}
