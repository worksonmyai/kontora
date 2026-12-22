const AGENT_PICKER_HOSTS = ['init', 'create', 'edit', 'move', 'mobile-create', 'automations', 'settings-default', 'settings-assistant'];
const AGENT_PICKER_SETTINGS_HOSTS = ['settings-default', 'settings-assistant'];
const AGENT_PICKER_RECENTS_KEY = 'kontora-recent-agents';
const AGENT_PICKER_RECENTS_MAX = 3;
const AGENT_PICKER_FILTER_MIN = 6;
const AGENT_PICKER_FOCUS_FRAMES = 6;

const AGENT_PICKER_CONTROL = `
<div class="relative" data-agent-picker-control>
  <button x-show="_agentPickerPopoverSupported || pickerHost === 'create'" type="button"
          :id="agentPickerTriggerID(pickerHost)"
          :disabled="agentPickerDisabled(pickerHost)"
          :aria-labelledby="agentPickerLabelID(pickerHost) + ' ' + agentPickerValueID(pickerHost)"
          aria-haspopup="listbox"
          :aria-expanded="agentPickerIsOpen(pickerHost)"
          :aria-controls="agentPickerListID(pickerHost)"
          :aria-invalid="!!agentPickerIssue(pickerHost) || null"
          :aria-describedby="agentPickerDescribedBy(pickerHost)"
          :aria-description="pickerHost === 'create' ? createAgentSummary() || null : null"
          :title="pickerHost === 'create' ? createAgentSummary() || null : null"
          :data-set="pickerHost === 'create' ? String(!!createForm.agent && !!createTouched.agent) : null"
          :style="agentPickerIssue(pickerHost) ? { border: '2px solid rgb(var(--settings-error))' } : {}"
          @click="toggleAgentPicker(pickerHost)"
          @keydown.enter.prevent="openAgentPicker(pickerHost)"
          @keydown.space.prevent="openAgentPicker(pickerHost)"
          @keydown.arrow-down.prevent="openAgentPicker(pickerHost)"
          class="w-full box-border flex items-center gap-2 bg-surface-800 border font-mono cursor-pointer text-left focus-visible:outline-hidden focus-visible:ring-1 focus-visible:ring-accent"
          :class="agentPickerTriggerClass(pickerHost)">
    <span x-show="pickerHost !== 'create'" class="agent-picker-dot w-[5px] h-[5px] rounded-full shrink-0" :style="agentPickerDotStyle(agentPickerValue(pickerHost), pickerHost)"></span>
    <template x-if="pickerHost === 'create'">
      <span class="contents">
        <svg class="nt-pill-icon" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 8V4H8"/><rect width="16" height="12" x="4" y="8" rx="2"/><path d="M2 14h2m16 0h2m-7-1v2m-6-2v2"/></svg>
        <span class="nt-pill-k" aria-hidden="true">Agent</span>
        <span :id="agentPickerValueID(pickerHost)" class="nt-pill-v" :class="createForm.agent && 'font-mono'" x-text="createAgentPillValue()"></span>
      </span>
    </template>
    <span x-show="pickerHost !== 'create'" class="flex-1 min-w-0 truncate">
      <span :id="pickerHost === 'create' ? null : agentPickerValueID(pickerHost)" :class="agentPickerValue(pickerHost) ? 'text-tx' : 'text-tx-3'" x-text="agentPickerLabel(pickerHost)"></span>
    </span>
    <span x-show="pickerHost === 'edit' && agentRunningCount(agentPickerValue(pickerHost)) > 0" class="font-mono text-[10.5px] text-tx-log whitespace-nowrap shrink-0" x-text="pickerHost === 'edit' ? agentRunningCount(agentPickerValue(pickerHost)) + ' running' : ''"></span>
    <svg x-show="pickerHost !== 'create'" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" class="text-surface-600 shrink-0" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>
  </button>

  <template x-if="pickerHost !== 'create'">
  <select x-show="!_agentPickerPopoverSupported"
          :id="agentPickerFallbackID(pickerHost)"
          :aria-labelledby="agentPickerLabelID(pickerHost)"
          :aria-invalid="!!agentPickerIssue(pickerHost) || null"
          :aria-describedby="agentPickerDescribedBy(pickerHost)"
          :style="agentPickerIssue(pickerHost) ? { border: '2px solid rgb(var(--settings-error))' } : {}"
          :value="agentPickerValue(pickerHost)"
          :disabled="agentPickerDisabled(pickerHost)"
          x-effect="agentPickerOptions(pickerHost); agentPickerSyncNative(pickerHost, $el)"
          @change="agentPickerChoose(pickerHost, $event.target.value, false); agentPickerSyncNative(pickerHost, $el)"
          class="w-full box-border bg-surface-800 border font-mono focus:outline-hidden focus:border-accent"
          :class="agentPickerFallbackClass(pickerHost)">
    <template x-for="row in agentPickerOptions(pickerHost)" :key="row.key">
      <option :value="row.value" :disabled="row.disabled" x-text="agentPickerOptionLabel(row)"></option>
    </template>
  </select>
  </template>

  <p x-show="agentPickerIsSettingsHost(pickerHost) && agentPickerHint(pickerHost).trim()" :id="agentPickerHintID(pickerHost)"
     class="mt-2 text-sm text-tx-2" x-text="agentPickerHint(pickerHost)"></p>

  <div x-show="_agentPickerPopoverSupported || (pickerHost === 'create' && agentPickerIsOpen(pickerHost))"
       :id="agentPickerPanelID(pickerHost)" popover="manual" role="presentation" :popover="_agentPickerPopoverSupported ? 'manual' : null"
       data-agent-picker-panel
       class="agent-picker-popover agent-picker-pop bg-surface-850 border border-surface-700 rounded-[10px] shadow-[0_22px_54px_-16px_rgba(0,0,0,.8)] overflow-hidden text-tx">
    <div x-show="agentPickerHasFilter(pickerHost)" class="flex items-center gap-2 px-[11px] py-[9px] border-b border-surface-700/70">
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" class="text-surface-600 shrink-0" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.6-3.6"/></svg>
      <input :id="agentPickerFilterID(pickerHost)" type="text"
             :value="agentPickerState(pickerHost).query"
             @input="agentPickerSetQuery(pickerHost, $event.target.value)"
             @keydown.arrow-down.prevent="agentPickerMove(pickerHost, 1)"
             @keydown.arrow-up.prevent="agentPickerMove(pickerHost, -1)"
             @keydown.enter.prevent="agentPickerPickActive(pickerHost)"
             @keydown.escape.prevent.stop="closeAgentPicker(true)"
             @keydown.tab="agentPickerTab(pickerHost, $event)"
             role="combobox" aria-autocomplete="list" aria-expanded="true"
             :aria-controls="agentPickerListID(pickerHost)"
             :aria-activedescendant="agentPickerActiveID(pickerHost)"
             placeholder="filter agents" aria-label="Filter agents"
             class="flex-1 min-w-0 bg-transparent border-0 outline-hidden p-0 font-mono text-[12.5px] text-tx placeholder-surface-600">
      <span class="font-mono text-[10.5px] text-surface-600 shrink-0" x-text="agentPickerMatchCount(pickerHost)"></span>
    </div>

    <div :id="agentPickerListID(pickerHost)" role="listbox" tabindex="-1"
         :aria-label="'Agents for ' + agentPickerHostLabel(pickerHost)"
         :aria-activedescendant="agentPickerActiveID(pickerHost)"
         @keydown.arrow-down.prevent="agentPickerMove(pickerHost, 1)"
         @keydown.arrow-up.prevent="agentPickerMove(pickerHost, -1)"
         @keydown.enter.prevent="agentPickerPickActive(pickerHost)"
         @keydown.escape.prevent.stop="closeAgentPicker(true)"
         @keydown.tab="agentPickerTab(pickerHost, $event)"
         class="agent-picker-scroll overflow-y-auto pt-[5px]">
      <template x-for="group in agentPickerGroups(pickerHost)" :key="group.name">
        <div role="presentation">
          <div role="presentation" class="font-mono text-[9.5px] font-bold tracking-[.13em] uppercase text-surface-600 px-3 pt-[6px] pb-1" x-text="group.name"></div>
          <template x-for="row in group.rows" :key="row.key">
            <div :id="agentPickerRowID(pickerHost, row)" role="option" :aria-selected="row.selected"
                 :aria-disabled="row.disabled" :title="row.reason || row.meta"
                 @click="agentPickerChoose(pickerHost, row.value, true)"
                 @mousemove="agentPickerHover(pickerHost, row.key)"
                 class="h-[34px] mx-[5px] mb-0.5 px-[9px] rounded-[7px] flex items-center gap-[9px] cursor-pointer"
                 :class="agentPickerRowClass(pickerHost, row)">
              <span class="w-[5px] h-[5px] rounded-full shrink-0" :style="agentPickerDotStyle(row.value, pickerHost)"></span>
              <span class="font-mono text-[12.5px] truncate" :class="row.selected ? 'text-tx-hi' : (row.inherit ? 'text-tx-3' : 'text-tx-2')" x-text="row.label"></span>
              <span class="ml-auto flex items-center gap-1.5 shrink-0 min-w-0">
                <span x-show="row.meta" class="font-mono text-[10px] text-tx-faint truncate max-w-[132px]" x-text="row.meta"></span>
                <span x-show="row.isDefault" class="font-mono text-[9px] font-bold tracking-[.08em] uppercase text-accent-bright bg-accent/[.12] border border-accent/[.34] rounded-[4px] px-1 py-px">default</span>
              </span>
            </div>
          </template>
        </div>
      </template>

      <div x-show="agentPickerRows(pickerHost).length === 0" role="presentation" class="px-[13px] pt-[14px] pb-4 flex flex-col gap-[5px]">
        <span class="font-mono text-xs text-tx-3">no agent matches that</span>
        <span class="font-mono text-[11px] text-surface-600">agents live in the config on the daemon host</span>
      </div>
    </div>

    <p x-show="pickerHost === 'create' && createAgentSummary()" class="nt-pop-foot font-mono" x-text="pickerHost === 'create' ? createAgentSummary() : ''"></p>

    <div x-show="pickerHost === 'init'" class="flex items-center gap-2.5 px-[11px] py-[7px] border-t border-surface-700/70 bg-surface-900/60">
      <span class="font-mono text-[10px] text-surface-600">&#8593;&#8595; move</span>
      <span class="font-mono text-[10px] text-surface-600">&#9166; pick</span>
      <span class="font-mono text-[10px] text-surface-600">esc close</span>
      <span class="ml-auto font-mono text-[10px] text-tx-faint" x-text="agentPickerRunningTotal(pickerHost) + ' running'"></span>
    </div>
  </div>
</div>`;

function recentAgents() {
  try {
    const value = JSON.parse(localStorage.getItem(AGENT_PICKER_RECENTS_KEY));
    return Array.isArray(value) ? value.filter(v => typeof v === 'string').slice(0, AGENT_PICKER_RECENTS_MAX) : [];
  } catch (e) {
    return [];
  }
}

function pickerStates() {
  const states = {};
  AGENT_PICKER_HOSTS.forEach(host => {
    states[host] = { open: false, query: '', active: 0 };
  });
  return states;
}

export function kontoraAgentPicker() {
  return {
    agentPickerControl: AGENT_PICKER_CONTROL,
    recentAgents: recentAgents(),
    _agentPickerStates: pickerStates(),
    _agentPickerOpenHost: null,
    _agentPickerEventsBound: false,
    _agentPickerResizeFrame: null,
    _agentPickerFocusFrame: null,
    _agentPickerTabTimer: null,
    _agentPickerCleanup: null,
    _agentPickerOpenSequence: 0,
    _agentPickerDestroyed: false,
    _agentPickerPopoverSupported: typeof HTMLElement !== 'undefined' && typeof HTMLElement.prototype.showPopover === 'function',

    setupAgentPicker() {
      if (this._agentPickerEventsBound || this._appDestroyed) return;
      this._agentPickerEventsBound = true;
      this._agentPickerDestroyed = false;
      const removers = [];
      const listen = (target, name, handler, options) => {
        if (!target?.addEventListener) return;
        target.addEventListener(name, handler, options);
        removers.push(() => target.removeEventListener(name, handler, options));
      };
      this._agentPickerCleanup = () => removers.forEach(remove => remove());
      const closeSettings = () => {
        if (this.agentPickerIsSettingsHost(this._agentPickerOpenHost)) this.closeAgentPicker(false);
      };
      if (this.$watch) {
        for (const [key, handler] of [
          ['settingsSection', closeSettings],
          ['settingsSaving', saving => { if (saving) closeSettings(); }],
          ['currentView', view => { if (view !== 'settings') closeSettings(); }],
        ]) {
          const stop = this.$watch(key, handler);
          if (typeof stop === 'function') removers.push(stop);
        }
      }
      const self = this;
      listen(document, 'mousedown', function(e) {
        if (!self._agentPickerOpenHost) return;
        if (e.target.closest && e.target.closest('[data-agent-picker-control]')) return;
        self.closeAgentPicker(false);
      });
      const reposition = function() {
        if (!self._agentPickerOpenHost || self._agentPickerResizeFrame !== null) return;
        self._agentPickerResizeFrame = requestAnimationFrame(function() {
          self._agentPickerResizeFrame = null;
          if (!self._agentPickerDestroyed && !self._appDestroyed) self.positionAgentPicker();
        });
      };
      listen(document, 'scroll', function(e) {
        const host = self._agentPickerOpenHost;
        if (!host || e.target.closest?.('[data-agent-picker-panel]')) return;
        const formScrollport = host === 'create' ? '#new-view .nt-layer'
          : host === 'automations' ? '#automations-view .automations-editor-layout' : null;
        // A field can scroll its text back into place on blur without moving the trigger.
        if (formScrollport && e.target.matches?.('input, textarea') && e.target.closest(formScrollport)) return;
        if (formScrollport && e.target.matches?.(formScrollport)) {
          // Focusing the trigger can scroll the form just before the picker opens.
          const trigger = document.getElementById(self.agentPickerTriggerID(host));
          const rect = trigger?.getBoundingClientRect();
          const scrollport = e.target.getBoundingClientRect();
          if (rect && rect.bottom > scrollport.top && rect.top < scrollport.bottom) {
            reposition();
            return;
          }
        }
        self.closeAgentPicker(false);
      }, true);
      listen(window, 'resize', reposition);
      // Capture the same viewport instance for removal, not a later getter.
      const viewport = window.visualViewport;
      listen(viewport, 'resize', reposition);
      listen(viewport, 'scroll', reposition);
    },

    destroyAgentPicker() {
      this._agentPickerDestroyed = true;
      this.closeAgentPicker(false);
      this._agentPickerCleanup?.();
      this._agentPickerCleanup = null;
      this._agentPickerEventsBound = false;
    },

    agentPickerOwnsTarget(target) {
      const host = this._agentPickerOpenHost;
      if (!host || !target) return false;
      const panel = document.getElementById(this.agentPickerPanelID(host));
      const trigger = document.getElementById(this.agentPickerTriggerID(host));
      return !!panel?.contains(target) || !!trigger?.contains(target);
    },

    agentPickerIsSettingsHost(host) {
      return AGENT_PICKER_SETTINGS_HOSTS.includes(host);
    },

    agentPickerFieldKey(host) {
      if (host === 'settings-default') return ['default_agent'];
      if (host === 'settings-assistant') return ['assistant', 'agent'];
      return null;
    },

    agentPickerIssue(host) {
      const key = this.agentPickerFieldKey(host);
      return key ? this.settingsFieldIssue(this.settingsFieldID(key)) : '';
    },

    agentPickerDescribedBy(host) {
      const key = this.agentPickerFieldKey(host);
      if (!key) return null;
      return this.agentPickerHintID(host) + (this.agentPickerIssue(host) ? ' ' + this.settingsFieldID(key, 'issue') : '');
    },

    agentPickerDisabled(host) {
      if (!AGENT_PICKER_HOSTS.includes(host)) return true;
      if (this.agentPickerIsSettingsHost(host)) {
        const section = host === 'settings-default' ? 'general' : 'assistant';
        const target = host === 'settings-default' ? this.agentPickerDefaultDraft() : this.settingsConfig?.assistant;
        return !!this.settingsSaving || !target || this.currentView !== 'settings' || this.settingsSection !== section;
      }
      if (host === 'move') return !this.moveRunEditing || this.claimSubmitting || !!this.moveRunError;
      if (host === 'create') return !!this.createSubmitting;
      return host === 'automations' && !!(this.automationsPending || this.automationsCreate);
    },

    agentPickerState(host) {
      return Object.hasOwn(this._agentPickerStates, host)
        ? this._agentPickerStates[host] : { open: false, query: '', active: -1 };
    },

    agentPickerIsOpen(host) {
      return this._agentPickerOpenHost === host && this.agentPickerState(host).open;
    },

    agentPickerTriggerID(host) {
      if (!AGENT_PICKER_HOSTS.includes(host)) return null;
      return ({ init: 'init-agent', create: 'new-agent', edit: 'edit-agent', move: 'move-agent', 'mobile-create': 'mobile-new-agent', automations: 'automation-agent', 'settings-default': 'settings-default-agent', 'settings-assistant': 'settings-assistant-agent' })[host];
    },

    agentPickerFallbackID(host) {
      return this.agentPickerTriggerID(host) + '-fallback';
    },

    agentPickerValueID(host) {
      return this.agentPickerTriggerID(host) + '-value';
    },

    agentPickerLabelID(host) {
      return this.agentPickerTriggerID(host) + '-label';
    },

    agentPickerHintID(host) {
      return this.agentPickerTriggerID(host) + '-hint';
    },

    agentPickerPanelID(host) {
      return 'agent-picker-' + host;
    },

    agentPickerListID(host) {
      return this.agentPickerPanelID(host) + '-list';
    },

    agentPickerFilterID(host) {
      return this.agentPickerPanelID(host) + '-filter';
    },

    agentPickerHostLabel(host) {
      if (!AGENT_PICKER_HOSTS.includes(host)) return 'ticket';
      return ({ init: 'set up and run', create: 'new ticket', edit: 'ticket edit', move: 'run here', 'mobile-create': 'new ticket', automations: 'automation', 'settings-default': 'default agent', 'settings-assistant': 'assistant' })[host];
    },

    agentPickerValue(host) {
      if (!AGENT_PICKER_HOSTS.includes(host)) return '';
      if (host === 'settings-default') return this.agentPickerDefaultDraft()?.default_agent || '';
      if (host === 'settings-assistant') return this.settingsConfig?.assistant?.agent || '';
      if (host === 'automations') return this.automationsDraft.agent || '';
      if (host === 'init') return this.initForm.agent || '';
      if (host === 'edit') return this.editForm.agent || '';
      if (host === 'move') return this.moveRunDraft?.agent || '';
      return this.createForm.agent || '';
    },

    // The current form nests general fields. Also accept a flat draft supplied
    // by an integrator, without ever writing a second default-agent value.
    agentPickerDefaultDraft() {
      const cfg = this.settingsConfig;
      return cfg && Object.hasOwn(cfg, 'default_agent') ? cfg : cfg?.general;
    },

    agentPickerPipeline(host) {
      if (this.agentPickerIsSettingsHost(host) || !AGENT_PICKER_HOSTS.includes(host) || host === 'automations') return '';
      if (host === 'init') return this.initForm.kind === 'epic' ? '' : this.initForm.pipeline || '';
      if (host === 'edit') return this.selectedTicket?.kind === 'epic' ? '' : this.editForm.pipeline || '';
      if (host === 'move') return this.moveRunDraft?.pipeline || '';
      if (!this.createForm.templateID && this.createForm.kind === 'epic') return '';
      return this.createWorkflowName?.() ?? this.createForm.pipeline ?? '';
    },

    agentPickerBlankLabel(host) {
      if (host === 'settings-default') return 'Infer default agent';
      if (host === 'settings-assistant') return 'Disabled (no AI turns)';
      if (!this.agentPickerPipeline(host)) return host === 'create' ? 'Default agent' : 'default agent';
      if (host === 'create') return "Each stage's default";
      return host === 'mobile-create' ? 'default (each stage picks its own)' : 'default (per stage)';
    },

    agentPickerLabel(host) {
      return this.agentPickerValue(host) || this.agentPickerBlankLabel(host);
    },

    agentPickerAgents(host) {
      if (this.agentPickerIsSettingsHost(host)) {
        return Object.keys(this.settingsConfig?.agents || {}).map(name => {
          const agent = this.settingsConfig.agents[name];
          const supported = host !== 'settings-assistant' || ['claude', 'pi'].includes(this.settingsAgentKindOf(name));
          return {
            name, model: '', effort: agent?.effort || '', disabled: !supported,
            reason: supported ? '' : 'Assistant only supports claude and pi agents',
          };
        });
      }
      if (host !== undefined && !AGENT_PICKER_HOSTS.includes(host)) return [];
      const metadata = Object.create(null);
      (this.configCache?.agent_infos || []).forEach(info => {
        if (info && typeof info.name === 'string') metadata[info.name] = info;
      });
      return (this.configCache?.agents || []).map(name => {
        const info = metadata[name] || {};
        return { name, model: info.model || '', effort: info.effort || '' };
      });
    },

    agentPickerMeta(agent) {
      return [agent?.model || '', agent?.effort || ''].filter(Boolean).join(' · ');
    },

    agentPickerInheritMeta(host) {
      if (host === 'settings-assistant') return 'AI turns are disabled; the companion inbox is independent';
      if (host === 'settings-default') {
        const agents = this.settingsConfig?.agents || {};
        if (Object.hasOwn(agents, 'claude')) return 'Inferred: claude (agent named claude)';
        const names = Object.keys(agents);
        if (names.length === 1) return 'Inferred: ' + names[0] + ' (sole configured agent)';
        return 'Explicit agent selection is required (no claude or sole configured agent)';
      }
      const pipeline = this.agentPickerPipeline(host);
      const info = (this.configCache?.pipeline_infos || []).find(p => p.name === pipeline);
      if (info && info.stages?.length && info.default_agent) {
        return info.stages[0] + ' → ' + info.default_agent;
      }
      if (info?.graph_definition) {
        const entry = info.graph_definition.nodes.find(node => node.id === info.graph_definition.entry);
        return entry?.agent ? entry.id + ' → ' + entry.agent : '';
      }
      const fallback = this.configCache?.default_agent || '';
      return fallback ? 'single run → ' + fallback : '';
    },

    agentPickerHint(host) {
      const value = this.agentPickerValue(host);
      if (value) {
        const option = this.agentPickerOptions(host).find(row => row.value === value);
        return option?.reason || option?.meta || '\u00a0';
      }
      const first = this.agentPickerInheritMeta(host);
      if (this.agentPickerIsSettingsHost(host)) return first;
      if (!this.agentPickerPipeline(host)) return first || 'single run';
      return 'each stage picks its own' + (first ? ' · ' + first : '');
    },

    agentPickerHasFilter(host) {
      return this.agentPickerAgents(host).length >= AGENT_PICKER_FILTER_MIN;
    },

    // One unfiltered eligibility list for native options and central selection
    // validation. Missing selected references remain visible, never selectable.
    agentPickerOptions(host) {
      if (!AGENT_PICKER_HOSTS.includes(host)) return [];
      const selected = this.agentPickerValue(host);
      const settings = this.agentPickerIsSettingsHost(host);
      const rows = [{
        key: 'inherit', group: 'inherit', value: '', label: this.agentPickerBlankLabel(host),
        meta: this.agentPickerInheritMeta(host), inherit: true, selected: selected === '', isDefault: false,
        disabled: false, reason: '',
      }];
      this.agentPickerAgents(host).forEach(agent => rows.push({
        key: 'agent:' + agent.name, group: 'all agents', value: agent.name, label: agent.name,
        meta: agent.reason || this.agentPickerMeta(agent), inherit: false, selected: selected === agent.name,
        isDefault: agent.name === (settings ? this.agentPickerValue('settings-default') : this.configCache?.default_agent || ''),
        disabled: !!agent.disabled, reason: agent.reason || '',
      }));
      if (settings && selected && !rows.some(row => row.value === selected)) {
        rows.push({
          key: 'agent:' + selected, group: 'unavailable', value: selected, label: selected,
          meta: 'Not configured in the settings draft', reason: 'Not configured in the settings draft',
          inherit: false, selected: true, isDefault: false, disabled: true,
        });
      }
      return rows;
    },

    agentPickerOptionLabel(row) {
      return row.label + (row.reason ? ' — ' + row.reason : '');
    },

    async agentPickerSyncNative(host, element) {
      // Read the value now so Alpine tracks it, then use the latest value after
      // its asynchronous x-for option population has completed.
      this.agentPickerValue(host);
      await this.$nextTick();
      if (!element || element.isConnected === false || this._agentPickerDestroyed || this._appDestroyed) return;
      element.value = this.agentPickerValue(host);
    },

    agentPickerRows(host) {
      const state = this.agentPickerState(host);
      const query = (state.query || '').trim().toLowerCase();
      if (!AGENT_PICKER_HOSTS.includes(host)) return [];
      if (this.agentPickerIsSettingsHost(host)) {
        return this.agentPickerOptions(host).filter(row => !query || (!row.inherit && row.label.toLowerCase().includes(query)));
      }
      const agents = this.agentPickerAgents(host);
      const matches = agent => !query || agent.name.toLowerCase().includes(query) || agent.model.toLowerCase().includes(query);
      const byName = Object.create(null);
      agents.forEach(agent => { byName[agent.name] = agent; });
      const recent = this.recentAgents.map(name => byName[name]).filter(agent => agent && matches(agent));
      const recentNames = new Set(recent.map(agent => agent.name));
      const remaining = agents.filter(agent => matches(agent) && !recentNames.has(agent.name));
      const selected = this.agentPickerValue(host);
      const rows = [];
      if (!query) {
        rows.push({
          key: 'inherit', group: 'inherit', value: '', label: this.agentPickerBlankLabel(host),
          meta: this.agentPickerInheritMeta(host), inherit: true, selected: selected === '', isDefault: false,
        });
      }
      const append = (group, agent) => rows.push({
        key: 'agent:' + agent.name,
        group,
        value: agent.name,
        label: agent.name,
        meta: this.agentPickerMeta(agent),
        inherit: false,
        selected: selected === agent.name,
        isDefault: agent.name === (this.configCache?.default_agent || ''),
      });
      recent.forEach(agent => append('recent', agent));
      remaining.forEach(agent => append('all agents', agent));
      return rows;
    },

    agentPickerGroups(host) {
      const groups = [];
      this.agentPickerRows(host).forEach(row => {
        const last = groups[groups.length - 1];
        if (last && last.name === row.group) last.rows.push(row);
        else groups.push({ name: row.group, rows: [row] });
      });
      return groups;
    },

    agentPickerMatchCount(host) {
      return String(this.agentPickerRows(host).filter(row => !row.inherit).length);
    },

    agentPickerRunningTotal(host) {
      if (this.agentPickerIsSettingsHost(host)) return 0;
      return this.agentPickerAgents(host).reduce((total, agent) => total + this.agentRunningCount(agent.name), 0);
    },

    agentPickerRowID(host, row) {
      // Fixed-width UTF-16 encoding is injective, including lone surrogates.
      // Unlike percent-to-underscore replacement it cannot alias a/b and a_2Fb.
      const safe = Array.from({ length: row.key.length }, (_, i) => row.key.charCodeAt(i).toString(16).padStart(4, '0')).join('');
      return this.agentPickerPanelID(host) + '-row-' + safe;
    },

    agentPickerActiveIndex(host) {
      const rows = this.agentPickerRows(host);
      if (!rows.length) return -1;
      const index = Math.min(Math.max(this.agentPickerState(host).active, 0), rows.length - 1);
      if (!rows[index].disabled) return index;
      return rows.findIndex(row => !row.disabled);
    },

    agentPickerActiveID(host) {
      const rows = this.agentPickerRows(host);
      const index = this.agentPickerActiveIndex(host);
      return index >= 0 ? this.agentPickerRowID(host, rows[index]) : null;
    },

    agentPickerDotStyle(value, host) {
      if (this.agentPickerIsSettingsHost(host)) return 'display:none';
      if (!value) return 'background:transparent;box-shadow:inset 0 0 0 1px rgba(var(--surface-600),1)';
      if (this.agentRunningCount(value) > 0) {
        return 'background:hsl(var(--st-progress));box-shadow:0 0 0 2px hsl(var(--st-progress) / .2)';
      }
      return 'background:rgba(var(--surface-600),1);box-shadow:none';
    },

    agentPickerRowClass(host, row) {
      if (row.disabled) return 'opacity-60 cursor-not-allowed' + (row.selected ? ' bg-accent/[.14]' : '');
      if (row.selected) return 'bg-accent/[.14] shadow-[inset_0_0_0_1px_rgba(var(--accent),.5)]';
      const rows = this.agentPickerRows(host);
      const active = this.agentPickerActiveIndex(host);
      if (active >= 0 && rows[active]?.key === row.key) {
        return 'bg-surface-800 shadow-[inset_0_0_0_1px_rgba(var(--edge-hover),.7)]';
      }
      return 'bg-transparent shadow-none';
    },

    agentPickerTriggerClass(host) {
      const open = this.agentPickerIsOpen(host);
      const classes = {
        init: 'h-[39px] rounded-[7px] pl-3 pr-2.5 text-[13px] text-tx',
        create: 'nt-pill',
        automations: 'h-[36px] rounded px-2 text-sm text-tx-2',
        edit: 'h-8 rounded px-2 text-[13px] text-tx-2',
        move: 'h-[30px] rounded px-2 text-[12px] text-tx-2',
        'mobile-create': 'h-[42px] rounded-[10px] px-2.5 text-[13px] text-tx-3 bg-surface-950',
        'settings-default': 'min-h-[44px] rounded px-3 text-base text-tx',
        'settings-assistant': 'min-h-[44px] rounded px-3 text-base text-tx',
      };
      if (host === 'create') return classes.create;
      const border = host === 'init'
        ? (open ? 'border-accent hover:border-accent' : 'border-edge-input hover:border-edge-hover')
        : (open ? 'border-accent/40 hover:border-accent/40' : 'border-surface-700/50 hover:border-edge-hover');
      return classes[host] + ' ' + border;
    },

    agentPickerFallbackClass(host) {
      const classes = {
        init: 'h-[39px] rounded-[7px] px-3 text-[13px] text-tx border-edge-input',
        create: 'h-[36px] rounded px-2 text-sm text-tx-2 border-surface-700/50',
        automations: 'h-[36px] rounded px-2 text-sm text-tx-2 border-surface-700/50',
        edit: 'h-8 rounded px-2 text-[13px] text-tx-2 border-surface-700/50',
        move: 'h-[30px] rounded px-2 text-[12px] text-tx-2 border-surface-700/50',
        'mobile-create': 'h-[42px] rounded-[10px] px-2.5 text-[13px] text-tx-3 bg-surface-950 border-surface-700/50',
        'settings-default': 'min-h-[44px] rounded px-3 text-base text-tx border-surface-700/50',
        'settings-assistant': 'min-h-[44px] rounded px-3 text-base text-tx border-surface-700/50',
      };
      return classes[host];
    },

    agentPickerPanelWidth(host) {
      return host === 'init' ? 328 : 300;
    },

    agentPickerListLimit(host) {
      return host === 'init' ? 296 : 270;
    },

    async toggleAgentPicker(host) {
      if (this.agentPickerIsOpen(host)) {
        this.closeAgentPicker(true);
        return;
      }
      await this.openAgentPicker(host);
    },

    async openAgentPicker(host) {
      if (this.agentPickerDisabled(host) || (!this._agentPickerPopoverSupported && host !== 'create') || this._agentPickerDestroyed || this._appDestroyed) return;
      this.closeAgentPicker(false);
      const sequence = this._agentPickerOpenSequence;
      const state = this.agentPickerState(host);
      state.query = '';
      const value = this.agentPickerValue(host);
      const rows = this.agentPickerRows(host);
      const selected = rows.findIndex(row => row.value === value && !row.disabled);
      state.active = selected >= 0 ? selected : 0;
      state.open = true;
      this._agentPickerOpenHost = host;
      await this.$nextTick();
      if (sequence !== this._agentPickerOpenSequence || !this.agentPickerIsOpen(host) || this._agentPickerDestroyed || this._appDestroyed) return;
      if (this.agentPickerDisabled(host)) { this.closeAgentPicker(false); return; }
      const panel = document.getElementById(this.agentPickerPanelID(host));
      if (!panel) {
        this.closeAgentPicker(false);
        if (host !== 'create') this._agentPickerPopoverSupported = false;
        return;
      }
      if (this._agentPickerPopoverSupported) {
        try {
          panel.showPopover();
        } catch (e) {
          this._agentPickerPopoverSupported = false;
          if (host !== 'create') { this.closeAgentPicker(false); return; }
          await this.$nextTick();
          if (sequence !== this._agentPickerOpenSequence || !this.agentPickerIsOpen(host)) return;
        }
      }
      this.positionAgentPicker();
      this.focusAgentPicker(host);
      this.$nextTick(() => {
        if (sequence === this._agentPickerOpenSequence && this.agentPickerIsOpen(host)) this.scrollAgentPickerActive(host);
      });
    },

    closeAgentPicker(restoreFocus) {
      ++this._agentPickerOpenSequence;
      if (this._agentPickerResizeFrame !== null) cancelAnimationFrame(this._agentPickerResizeFrame);
      if (this._agentPickerFocusFrame !== null) cancelAnimationFrame(this._agentPickerFocusFrame);
      if (this._agentPickerTabTimer !== null) clearTimeout(this._agentPickerTabTimer);
      this._agentPickerResizeFrame = null;
      this._agentPickerFocusFrame = null;
      this._agentPickerTabTimer = null;
      const host = this._agentPickerOpenHost;
      if (!host) return;
      const state = this.agentPickerState(host);
      state.open = false;
      state.query = '';
      state.active = 0;
      const panel = document.getElementById(this.agentPickerPanelID(host));
      if (panel && typeof panel.hidePopover === 'function') {
        try { panel.hidePopover(); } catch (e) {}
      }
      const filter = document.getElementById(this.agentPickerFilterID(host));
      const list = document.getElementById(this.agentPickerListID(host));
      if (filter?.blur) filter.blur();
      if (list?.blur) list.blur();
      this._agentPickerOpenHost = null;
      const trigger = document.getElementById(this.agentPickerTriggerID(host));
      if (restoreFocus && !this._agentPickerDestroyed && !this._appDestroyed && trigger && trigger.isConnected !== false && !trigger.closest?.('[inert]')) trigger.focus({ preventScroll: true });
    },

    closeAgentPickerHost(host) {
      if (this._agentPickerOpenHost === host) this.closeAgentPicker(false);
    },

    focusAgentPicker(host) {
      const self = this;
      const sequence = this._agentPickerOpenSequence;
      if (this._agentPickerFocusFrame !== null) cancelAnimationFrame(this._agentPickerFocusFrame);
      let frames = 0;
      const focus = function() {
        self._agentPickerFocusFrame = null;
        if (sequence !== self._agentPickerOpenSequence || !self.agentPickerIsOpen(host) || self._agentPickerDestroyed || self._appDestroyed) return;
        const id = self.agentPickerHasFilter(host) ? self.agentPickerFilterID(host) : self.agentPickerListID(host);
        const target = document.getElementById(id);
        if (target && (target.offsetParent || (host === 'create' && target.getClientRects?.().length))) {
          target.focus({ preventScroll: true });
          return;
        }
        frames += 1;
        if (frames <= AGENT_PICKER_FOCUS_FRAMES) self._agentPickerFocusFrame = requestAnimationFrame(focus);
      };
      focus();
    },

    agentPickerTab(host, event) {
      if (event && !this.agentPickerIsSettingsHost(host) && this.isMobile && this.sheet) {
        const trigger = document.getElementById(this.agentPickerTriggerID(host));
        this.closeAgentPicker(false);
        if (this.mobileSheetTab(event, trigger)) return;
      }
      const sequence = this._agentPickerOpenSequence;
      if (this._agentPickerTabTimer !== null) clearTimeout(this._agentPickerTabTimer);
      this._agentPickerTabTimer = setTimeout(() => {
        this._agentPickerTabTimer = null;
        if (sequence === this._agentPickerOpenSequence && this._agentPickerOpenHost === host) this.closeAgentPicker(false);
      }, 0);
    },

    agentPickerSetQuery(host, query) {
      if (this.agentPickerDisabled(host)) return;
      const state = this.agentPickerState(host);
      state.query = query;
      state.active = 0;
      const sequence = this._agentPickerOpenSequence;
      this.$nextTick(() => {
        if (sequence !== this._agentPickerOpenSequence) return;
        const list = document.getElementById(this.agentPickerListID(host));
        if (list) list.scrollTop = 0;
        this.positionAgentPicker();
      });
    },

    agentPickerMove(host, delta) {
      const rows = this.agentPickerRows(host);
      if (!rows.length || this.agentPickerDisabled(host)) return;
      const state = this.agentPickerState(host);
      const enabled = rows.map((row, index) => row.disabled ? -1 : index).filter(index => index >= 0);
      if (!enabled.length) return;
      const active = enabled.indexOf(this.agentPickerActiveIndex(host));
      state.active = enabled[((active + delta) % enabled.length + enabled.length) % enabled.length];
      const sequence = this._agentPickerOpenSequence;
      this.$nextTick(() => {
        if (sequence === this._agentPickerOpenSequence) this.scrollAgentPickerActive(host);
      });
    },

    agentPickerHover(host, key) {
      if (this.agentPickerDisabled(host)) return;
      const index = this.agentPickerRows(host).findIndex(row => row.key === key && !row.disabled);
      if (index >= 0) this.agentPickerState(host).active = index;
    },

    agentPickerPickActive(host) {
      const rows = this.agentPickerRows(host);
      const index = this.agentPickerActiveIndex(host);
      if (index >= 0) this.agentPickerChoose(host, rows[index].value, true);
    },

    agentPickerChoose(host, value, restoreFocus) {
      if (this.agentPickerDisabled(host) || typeof value !== 'string') return false;
      const option = this.agentPickerOptions(host).find(row => row.value === value);
      if (!option || option.disabled) return false;
      if (this.agentPickerIsSettingsHost(host)) {
        const target = host === 'settings-default' ? this.agentPickerDefaultDraft() : this.settingsConfig?.assistant;
        if (!target) return false;
        target[host === 'settings-default' ? 'default_agent' : 'agent'] = value;
        this.closeAgentPicker(restoreFocus !== false);
        return true;
      }
      if (host === 'automations') {
        if (this.automationsPending || this.automationsCreate) return;
        this.automationsDraft.agent = value || this.configCache?.default_agent || this.configCache?.agents?.[0] || '';
        this.automationsDraftChanged();
      } else if (host === 'init') {
        this.initForm.agent = value;
        this._initAgentFollowsProject = false;
      } else if (host === 'edit') {
        this.editForm.agent = value;
        this._editAgentFollowsProject = false;
      } else if (host === 'move') {
        this.moveRunDraft.agent = value;
      } else {
        this.createForm.agent = value;
        this.createTouched.agent = true;
      }
      if (value) this.rememberAgent(value);
      this.closeAgentPicker(restoreFocus !== false);
      if (host === 'edit') this.saveEdit();
    },

    rememberAgent(name) {
      this.recentAgents = [name, ...this.recentAgents.filter(agent => agent !== name)].slice(0, AGENT_PICKER_RECENTS_MAX);
      try { localStorage.setItem(AGENT_PICKER_RECENTS_KEY, JSON.stringify(this.recentAgents)); } catch (e) {}
    },

    scrollAgentPickerActive(host) {
      const list = document.getElementById(this.agentPickerListID(host));
      const id = this.agentPickerActiveID(host);
      const row = id && document.getElementById(id);
      if (!list || !row || !list.getBoundingClientRect || !row.getBoundingClientRect) return;
      const listRect = list.getBoundingClientRect();
      const rowRect = row.getBoundingClientRect();
      if (rowRect.top < listRect.top) list.scrollTop -= listRect.top - rowRect.top;
      else if (rowRect.bottom > listRect.bottom) list.scrollTop += rowRect.bottom - listRect.bottom;
    },

    agentPickerViewport() {
      const viewport = window.visualViewport;
      const positive = (value, fallback) => Number.isFinite(value) && value > 0 ? value : fallback;
      const offset = value => Number.isFinite(value) && value >= 0 ? value : 0;
      return {
        left: offset(viewport?.offsetLeft), top: offset(viewport?.offsetTop),
        width: positive(viewport?.width, window.innerWidth), height: positive(viewport?.height, window.innerHeight),
      };
    },

    agentPickerPlacement(rect, panelSize, viewport, gap = 6, gutter = 8) {
      const right = viewport.left + viewport.width;
      const bottom = viewport.top + viewport.height;
      const left = Math.min(Math.max(rect.left, viewport.left + gutter), right - gutter - panelSize.width);
      const below = bottom - gutter - rect.bottom - gap;
      const above = rect.top - viewport.top - gutter - gap;
      const placeAbove = below < panelSize.height && above > below;
      const wantedTop = placeAbove ? rect.top - gap - panelSize.height : rect.bottom + gap;
      const top = Math.min(Math.max(wantedTop, viewport.top + gutter), bottom - gutter - panelSize.height);
      return { left, top, placeAbove, available: Math.max(0, placeAbove ? above : below) };
    },

    positionAgentPicker() {
      const host = this._agentPickerOpenHost;
      if (!host) return;
      const trigger = document.getElementById(this.agentPickerTriggerID(host));
      const panel = document.getElementById(this.agentPickerPanelID(host));
      const list = document.getElementById(this.agentPickerListID(host));
      if (!trigger || !panel || !list || !trigger.getBoundingClientRect) return;
      const viewport = this.agentPickerViewport();
      const width = Math.max(180, Math.min(this.agentPickerPanelWidth(host), viewport.width - 16));
      panel.style.width = width + 'px';
      list.style.maxHeight = this.agentPickerListLimit(host) + 'px';
      const rect = trigger.getBoundingClientRect();
      const initial = this.agentPickerPlacement(rect, { width, height: panel.offsetHeight }, viewport);
      const chrome = Math.max(0, panel.offsetHeight - list.offsetHeight);
      list.style.maxHeight = Math.max(34, Math.min(this.agentPickerListLimit(host), initial.available - chrome)) + 'px';
      const placed = this.agentPickerPlacement(rect, { width, height: panel.offsetHeight }, viewport);
      panel.style.left = placed.left + 'px';
      panel.style.top = placed.top + 'px';
    },
  };
}
