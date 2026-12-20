import { clockHM } from './format.js';
import { loadScreen, loadSettingsYAML } from './screens.js';
import { NOTIFY_MODES, notifyModeFor } from './notify.js';

// Settings view. Merged into the kontora() component by index.js, so `this` here
// is the same Alpine object the board and the new-ticket form run on.
//
// The load-bearing constraint is that PUT /api/config/raw replaces the whole
// file. The user's config.yaml is heavily commented and holds keys this form
// does not model, so the document is never rebuilt from the form model: it is
// parsed once into a yaml Document, and a save mutates only the nodes whose
// paths changed.

// Restart-only paths. reloadConfig keeps the running value for these and only
// logs a warning (internal/daemon/reload.go, pinRestartOnly), so a save that
// touches one must not claim the change took effect.
const SETTINGS_RESTART_ONLY = [
  'tickets_dir', 'secondary_tickets_dirs', 'worktrees_dir', 'logs_dir', 'attachments_dir', 'instance_name',
  'web.host', 'web.listen_hosts', 'web.port', 'web.token', 'plannotator.reviews_dir',
];

// Mirrors config.DefaultFailurePatterns (internal/config/defaults.go). Shown
// read-only for agents that declare no failure_patterns of their own.
const SETTINGS_DEFAULT_FAILURE_PATTERNS = [
  '(?im)^\\s*API Error:',
  '(?i)Please run /login',
  '(?i)usage limit reached',
  "(?i)You've hit your (usage )?limit",
  '(?i)Prompt is too long',
  '(?i)insufficient_quota',
  '(?i)exceeded your current quota',
  '(?i)Rate limit reached for',
];

// config.defaultReworkPrompt (internal/config/defaults.go). applyDefaults
// injects this stage when the file has no stages.rework key.
const SETTINGS_REWORK_PROMPT = `Ticket: {{ .Ticket.Title }}

The reviewer requested changes. Their feedback:

{{ plannotatorReview }}

Apply the changes and continue the work.`;

const SETTINGS_REWORK_TIMEOUT = '30m';

// What a stage added here starts with. The daemon has no default: a stage with
// no timeout runs until the agent exits.
const SETTINGS_NEW_STAGE_TIMEOUT = '30m';

// The per-agent control: one value for every agent, or a map keyed by agent
// name or agent kind. It appears once per stage field and once per summary_*
// field, so it is held here as markup and rendered through x-html rather than
// pasted into index.html at each site, where the copies drifted. The scope it
// renders in supplies p (the flat path), label, labelClass, inputId and hint.
const SETTINGS_PER_AGENT_CONTROL = `
<div class="flex items-end gap-3 flex-wrap">
  <div>
    <label class="font-mono text-tx-3 mb-1 block" :class="labelClass" :for="inputId" x-text="label"></label>
    <input :id="inputId" type="text"
           x-model="settingsPerAgent(p).any" :disabled="settingsPerAgent(p).mode === 'per_agent'"
           :aria-invalid="!!settingsFieldIssue(settingsFieldID(settingsPerAgentPathKeys(p)))"
           :aria-describedby="settingsFieldID(settingsPerAgentPathKeys(p), 'issue')"
           class="w-56 bg-surface-800 border border-surface-700/50 rounded px-3 py-1.5 text-sm text-tx-2 font-mono focus:outline-hidden focus:border-accent/40 disabled:opacity-40"
           :placeholder="settingsPerAgent(p).mode === 'per_agent' ? 'set per agent below' : hint">
    <p :id="settingsFieldID(settingsPerAgentPathKeys(p), 'issue')" class="settings-field-issue" x-text="settingsFieldIssue(settingsFieldID(settingsPerAgentPathKeys(p)))"></p>
  </div>
  <div class="flex items-center gap-1 font-mono text-[11px]">
    <button type="button" data-settings-mode="any" @click="settingsSetPerAgentMode(p, 'any')"
            class="h-8 px-2.5 rounded border transition-colors"
            :class="settingsPerAgent(p).mode === 'any' ? 'border-accent/45 bg-surface-850 text-tx-2' : 'border-surface-700/60 text-surface-600 hover:text-tx-3'">one value</button>
    <button type="button" data-settings-mode="per_agent" @click="settingsSetPerAgentMode(p, 'per_agent')"
            class="h-8 px-2.5 rounded border transition-colors"
            :class="settingsPerAgent(p).mode === 'per_agent' ? 'border-accent/45 bg-surface-850 text-tx-2' : 'border-surface-700/60 text-surface-600 hover:text-tx-3'">per agent</button>
  </div>
</div>

<div x-show="settingsPerAgent(p).mode === 'per_agent'" x-cloak class="flex flex-col gap-1.5 pl-3 mt-1.5">
  <template x-for="key in settingsPerAgentKeys(p)" :key="key">
    <div class="flex items-center gap-2">
      <input type="text" :value="key" readonly :aria-label="label + ' agent'"
             class="w-40 flex-none bg-surface-800 border rounded px-3 py-1.5 text-sm text-tx-2 font-mono focus:outline-hidden"
             :class="settingsAgentKeyValid(key) ? 'border-surface-700/50' : 'border-err'">
      <span class="text-surface-600 font-mono">=</span>
      <input :id="settingsFieldID([...settingsPerAgentPathKeys(p), key])" type="text" x-model="settingsPerAgent(p).by[key]" :aria-label="key + ' ' + label"
             :aria-invalid="!!settingsFieldIssue(settingsFieldID([...settingsPerAgentPathKeys(p), key]))"
             :aria-describedby="settingsFieldID([...settingsPerAgentPathKeys(p), key], 'issue')"
             class="w-56 bg-surface-800 border border-surface-700/50 rounded px-3 py-1.5 text-sm text-tx-2 font-mono focus:outline-hidden focus:border-accent/40">
      <button type="button" @click="settingsRemovePerAgent(p, key)" :aria-label="'Remove ' + key"
              class="w-7 h-7 shrink-0 flex items-center justify-center border border-surface-700/50 rounded text-surface-600 hover:text-err hover:border-err/30 transition-colors">
        <svg class="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M6 18L18 6M6 6l12 12"/></svg>
      </button>
    </div>
  </template>
  <button type="button" x-show="!settingsNewPerAgentOpen[p]" @click="settingsNewPerAgentOpen[p] = true"
          class="w-64 flex items-center justify-center gap-1.5 p-1.5 px-3 border border-dashed border-surface-700 rounded-lg text-surface-600 font-mono text-[12px] hover:text-tx-3 hover:border-edge-hover transition-colors">
    <svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 12 12" fill="none"><path d="M6 2v8M2 6h8" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
    add agent
  </button>
  <div x-show="settingsNewPerAgentOpen[p]" x-cloak class="flex items-center gap-2">
    <input type="text" x-model="settingsNewPerAgentKey[p]" placeholder="agent name or claude / pi"
           @keydown.enter.prevent="settingsAddPerAgent(p)" @keydown.escape="settingsNewPerAgentOpen[p] = false; settingsNewPerAgentKey[p] = ''"
           class="w-40 flex-none bg-surface-800 border rounded px-3 py-1.5 text-sm text-tx-2 font-mono focus:outline-hidden focus:border-accent/40"
           :class="settingsAgentKeyValid(settingsNewPerAgentKey[p]) ? 'border-surface-700/50' : 'border-err'">
    <button type="button" @click="settingsAddPerAgent(p)"
            :disabled="!(settingsNewPerAgentKey[p] || '').trim() || settingsPerAgentHasKey(p, settingsNewPerAgentKey[p]) || !settingsAgentKeyValid(settingsNewPerAgentKey[p])"
            class="font-mono text-[12px] h-8 px-4 rounded bg-accent border border-accent text-accent-fg hover:bg-accent-bright transition-colors disabled:opacity-50">add</button>
    <button type="button" @click="settingsNewPerAgentOpen[p] = false; settingsNewPerAgentKey[p] = ''"
            class="font-mono text-[12px] h-8 px-4 rounded bg-surface-900 border border-surface-700/60 text-tx-3">cancel</button>
  </div>
  <template x-for="key in settingsPerAgentKeys(p)" :key="key">
    <p :id="settingsFieldID([...settingsPerAgentPathKeys(p), key], 'issue')" class="settings-field-issue" x-text="settingsFieldIssue(settingsFieldID([...settingsPerAgentPathKeys(p), key]))"></p>
  </template>
  <p class="text-[11px] text-surface-600">An agent name wins over the kind it runs (claude, pi). A key naming neither blocks the save.</p>
</div>`;

const SETTINGS_SECTIONS = [
  { key: 'general', label: 'general', blurb: 'Where kontora keeps things, and how many agents it runs at once.' },
  { key: 'environment', label: 'environment', blurb: 'Injected into every agent process. Per-agent entries override these.' },
  { key: 'agents', label: 'agents', blurb: 'The coding-agent commands Kontora can launch. Stages, projects and chats pick one by name.' },
  { key: 'stages', label: 'stages', blurb: 'Prompt templates. Stages in a workflow share one git worktree.' },
  { key: 'pipelines', label: 'workflows', blurb: 'Stages wired to agents, with a routing rule per step.' },
  { key: 'templates', label: 'templates', blurb: 'Ticket templates for New ticket, the command palette and Continue work.' },
  { key: 'statuses', label: 'statuses', blurb: 'Extra board columns a workflow step can route to.' },
  { key: 'projects', label: 'projects', blurb: 'Defaults a new ticket picks up from the repo it points at.' },
  { key: 'web', label: 'web', blurb: 'Where the daemon listens and how clients authenticate.' },
  { key: 'assistant', label: 'assistant', blurb: 'Board chat and the companion inbox. The inbox works without an agent.' },
  { key: 'plannotator', label: 'plannotator', blurb: 'Human review of the diff, and annotation of the ticket. Review notes feed the rework stage; ticket notes rewrite the ticket.' },
  { key: 'notifications', label: 'notifications', blurb: 'Default notification statuses and delivery destinations. Ticket and project choices take precedence.' },
  { key: 'display', label: 'display', blurb: 'The board theme and the details shown on ticket cards.' },
];

// The rail's four clusters. Every SETTINGS_SECTIONS key appears in exactly one
// of them, in the order the rail shows them.
const SETTINGS_NAV_GROUPS = [
  { title: 'runtime', hue: 'indigo', keys: ['general', 'environment', 'web'] },
  { title: 'orchestration', hue: 'cyan', keys: ['agents', 'stages', 'pipelines', 'templates', 'statuses', 'projects'] },
  { title: 'human in the loop', hue: 'mauve', keys: ['assistant', 'plannotator', 'notifications'] },
  { title: 'interface', hue: 'green', keys: ['display'] },
];

// config.NotifyTelegram, NotifyMattermost, NotifyWebhook, with what each one
// needs beside a credential. The form draws only the fields of the picked type,
// and settingsNotifChannelValue writes only those.
const SETTINGS_NOTIFY_TYPES = [
  { key: 'telegram', fields: ['chat_id'], secret: 'The bot token.', blurb: 'A bot posts into one chat.' },
  { key: 'mattermost', fields: ['channel'], secret: 'The whole incoming-webhook URL.', blurb: 'An incoming webhook posts into its channel.' },
  { key: 'webhook', fields: ['url', 'method', 'headers'], secret: 'An optional bearer token.', blurb: 'Any endpoint that takes the ticket as JSON.', optionalSecret: true },
];

// config.notifyMethods. Anything else is body-less or something no receiver
// expects, and config.Validate rejects it.
const SETTINGS_NOTIFY_METHODS = ['POST', 'PUT', 'PATCH'];

// config.NoneSentinel: the opt-out. It is a channel name everywhere a channel
// list is written, and means nothing beside a real one.
const SETTINGS_NOTIFY_NONE = 'none';

// Keep built-in inputs in the diff when the type is blank or unrecognized
// and has no slash. Type validation blocks saving.
const SETTINGS_NOTIFY_FIELDS = ['chat_id', 'channel', 'url', 'method'];

const SETTINGS_FIELD_LABELS = {
  default_agent: 'Default agent', max_concurrent_agents: 'Worker limit',
  max_concurrent_epic_supervisors: 'Supervisor limit', auto_pick_up: 'Automatic pickup',
  tickets_dir: 'Tickets directory', secondary_tickets_dirs: 'Secondary ticket directories',
  worktrees_dir: 'Worktrees directory', logs_dir: 'Logs directory', instance_name: 'Instance name', instance_color: 'Instance color',
  branch_prefix: 'Branch prefix', summary_model: 'Final summary model', summary_effort: 'Final summary effort',
  host: 'Listener address', listen_hosts: 'Listener addresses', port: 'Listener port', token: 'Access token',
  agent: 'Agent', model: 'Model', effort: 'Effort', workdir: 'Working directory',
  timeout: 'Timeout', autonomy: 'Default permission mode', prompt: 'Custom assistant prompt',
  binary: 'Binary', args: 'Arguments', reviews_dir: 'Reviews directory', failure_patterns: 'Failure patterns',
  secret_env: 'Credential environment variable', secret_file: 'Credential file',
  chat_id: 'Telegram chat ID', channel: 'Mattermost channel', url: 'Webhook URL', method: 'HTTP method',
  type: 'Channel type', enabled: 'Enabled', default: 'Fallback destinations', default_statuses: 'Default notification statuses',
  attempts: 'Delivery attempts', backoff: 'Retry delay', pipeline_badges: 'Workflow badges', agent_meta: 'Agent details',
  terminal_renderer: 'Terminal renderer',
};

const SETTINGS_FIELD_HELP = {
  auto_pick_up: 'Start eligible todo tickets automatically when capacity is available.',
  summary_model: "If empty, uses the agent's configured model or CLI default, not the stage's model override.",
  summary_effort: "If empty, uses the agent's configured effort or CLI default, not the stage's effort override.",
  'web.host': 'Listener address after the daemon restarts. Use loopback unless remote access is required.',
  'web.listen_hosts': 'Configured IP addresses. Edit the list in the raw YAML.',
  'web.port': 'Listener port after the daemon restarts.',
  'web.token': 'Protects /api and /ws after the daemon restarts. Use TLS on untrusted networks.',
  'assistant.agent': 'Used for new chats. Existing chats keep their original agent. Empty disables AI turns, independently of the companion inbox.',
  'assistant.model': 'Default model for chats without an explicit model override. Existing explicit overrides remain unchanged.',
  'assistant.effort': 'Default effort for chats without an explicit effort override. Existing explicit overrides remain unchanged.',
  'assistant.autonomy': 'Default permission mode for new chats. Open chats keep their selected mode.',
  'assistant.prompt': "Replaces Kontora's default board-chat instructions. Leave empty to use the default.",
  'assistant.companion.enabled': 'The companion inbox is independent of the configured chat agent.',
  'assistant.companion.name': 'Display name for the companion inbox. Does not select a chat agent.',
  'notifications.enabled': 'Enable notification delivery. Ticket status choices still determine when notifications are requested.',
  'notifications.default': 'Used when neither the ticket nor its project sets notification channels.',
  'notifications.default_statuses': 'Used for new ordinary tickets and explicit starts when neither the ticket nor its project sets notification statuses. Destinations and delivery enablement are separate. Waiting applies only to live Pi questions.',
  'display.theme': 'Saved in config.yaml for browsers connected to this daemon. System follows the device. Press c then t to cycle through the modes.',
  'display.pipeline_badges': 'Show workflow labels on ticket cards in this browser.',
  'display.agent_meta': 'Show agent details on ticket cards in this browser.',
  'display.terminal_renderer': 'Auto uses WebGL and falls back to DOM if WebGL fails. DOM never uses WebGL. Applies the next time a terminal opens in this browser.',
  'stages.timeout': 'Maximum duration of the stage. Empty or zero leaves the stage without a timer.',
  'stages.prompt': 'Instructions for this stage. Other stages in the workflow share the same worktree.',
  'stages.model': "Overrides the agent's configured model for this stage. One value or exact per-agent overrides.",
  'stages.effort': "Overrides the agent's configured effort for this stage. One value or exact per-agent overrides.",
  'agents.binary': 'Executable to start. Wrapped claude and pi commands are recognized after the wrapper separator.',
  'agents.args': 'One argument per line. Permissions depend on the executable and these arguments.',
  'agents.effort': 'Default effort for this agent. Supported only for claude and pi.',
  'agents.failure_patterns': 'Read-only. Absent uses built-in patterns; an empty list disables failure detection.',
};

// Root scalar keys the general section edits, with the value applyDefaults
// would supply when the key is absent (internal/config/config.go).
const SETTINGS_GENERAL_FIELDS = [
  { key: 'tickets_dir', placeholder: '~/.kontora/tickets', help: 'Markdown tickets are read from and written to this directory.' },
  { key: 'secondary_tickets_dirs', placeholder: '~/org/team-tickets', help: 'To name or color a folder, edit secondary_tickets_dirs in YAML. Restart the daemon to apply.' },
  { key: 'worktrees_dir', placeholder: '~/.kontora/worktrees', help: 'One git worktree per ticket lives here.' },
  { key: 'logs_dir', placeholder: '~/.kontora/logs', help: 'Per-stage agent output. The LOGS pane reads from here.' },
  { key: 'branch_prefix', placeholder: 'kontora', help: "Fallback when the ticket's project sets none." },
  { key: 'default_agent', placeholder: 'claude', help: 'When empty, uses the agent named claude, otherwise the sole configured agent. With multiple other agents, select one explicitly. Workflow steps require their own agent.' },
  { key: 'max_concurrent_agents', placeholder: '3', help: 'Limit for starting new worker tmux sessions. Running workers keep their slots after a decrease. Epic supervisors use separate slots.' },
  { key: 'max_concurrent_epic_supervisors', placeholder: '4', help: 'Supervisor limit, separate from worker slots. Applies to the next admission; running supervisors keep their slots.' },
  { key: 'instance_name', placeholder: "this machine's hostname", help: 'Identifies this daemon when several share one tickets_dir.' },
  { key: 'instance_color', help: 'Color for this machine’s tab and header. By default, Kontora picks a color based on its name.' },
];

const SETTINGS_PLANNOTATOR_FIELDS = [
  { key: 'binary', placeholder: 'plannotator', help: 'Reviewer binary spawned for a human review pass.' },
  { key: 'timeout', placeholder: '30m', help: 'How long a review may stay open before it is cancelled.' },
  { key: 'reviews_dir', placeholder: '~/.kontora/plannotator-reviews', help: 'Where review transcripts are stored.' },
];

// config.Assistant, in file order.
const SETTINGS_ASSISTANT_KEYS = ['agent', 'model', 'effort', 'workdir', 'timeout', 'autonomy', 'prompt'];

// The assistant fields that are a plain text input with a daemon default
// behind them. The other five carry their own markup: agent uses a picker and
// autonomy a select, prompt is a textarea, and model and effort have no default to show.
const SETTINGS_ASSISTANT_FIELDS = [
  { key: 'workdir', placeholder: 'tickets_dir', help: 'Working directory for new chats. Existing chats keep their stored directory.' },
  { key: 'timeout', placeholder: '10m', help: 'Maximum duration of one turn.' },
];

// config.builtinStatuses minus archived, which never reaches the board.
const SETTINGS_BUILTIN_STATUSES = ['open', 'todo', 'in_progress', 'paused', 'human_review', 'done', 'cancelled'];
const SETTINGS_PROJECT_FIELDS = [
  { key: 'name', label: 'Project name', placeholder: 'e.g. Mobile tools' },
  { key: 'path', label: 'Repository path', placeholder: '~/projects/repo' },
  { key: 'pipeline', label: 'Workflow', choices: 'pipelines' },
  { key: 'epic_child_pipeline', label: 'Epic child workflow', choices: 'pipelines', help: 'Inherit uses the project workflow first, then the global default workflow. If neither is set, the epic child runs standalone.' },
  { key: 'agent', label: 'Agent', choices: 'agents' },
  { key: 'prefix', label: 'Ticket ID prefix', help: 'Inherit derives a prefix from the repository name.' },
  { key: 'branch_prefix', label: 'Branch prefix', help: 'Inherit uses the global branch prefix.' },
  { key: 'branch_naming.mode', label: 'Branch naming', choices: 'branch', help: 'Inherit uses the global mode. For tickets without a branch, Off uses the branch prefix and ticket ID, without a title slug.' },
  { key: 'notify', label: 'Notification statuses' },
  { key: 'notify_channels', label: 'Notification destinations' },
];

const SETTINGS_TOKENS = [
  { token: '{{ .Ticket.ID }}', help: 'Short ticket id, e.g. kon-f7ha' },
  { token: '{{ .Ticket.Title }}', help: 'Ticket title line' },
  { token: '{{ .Ticket.Description }}', help: 'Full markdown body of the ticket' },
  { token: '{{ file "PLAN.md" }}', help: 'Reads a file from the shared worktree — how one stage hands work to the next' },
  { token: '{{ plannotatorReview }}', help: 'Reviewer feedback from the last plannotator run' },
  { token: '{{ plannotatorAnnotations }}', help: 'Pending ticket annotations, read by the run that rewrites the ticket' },
];

// config.validStatusNameRe (internal/config/config.go).
const SETTINGS_STATUS_RE = /^[a-z][a-z0-9_]*$/;

// time.ParseDuration accepts a leading sign, followed by zero or decimal
// numbers with units. A narrower "digits + one unit" pattern would reject 1h30m
// and 1.5h, both of which the daemon takes.
const SETTINGS_DURATION_RE = /^[-+]?(?:0|(?:(?:\d+(?:\.\d*)?|\.\d+)(?:ns|us|µs|μs|ms|s|m|h))+)$/;

export function kontoraSettings() {
  let screenRead;
  function discardScreenRead(view) {
    if (!screenRead || (view && screenRead.view !== view)) return;
    screenRead.controller.abort();
    screenRead = null;
  }

  // Only the router can start a private read. Startup can load the static
  // templates before sign-in. A view with a leave guard can still refuse the move.
  function prepareScreenRead(app, view) {
    if (!app.configCache || app.loading || app.selectedEpic || ['automations', 'settings'].includes(app.currentView)) return;
    let url;
    if (view === 'settings') {
      if (app.settingsConfig || app.settingsLoading || app.themeSaving || app.settingsNeedsProtection()) return;
      url = '/api/config/raw';
    } else if (view === 'stats') {
      url = '/api/stats?' + app.statsQuery();
    } else if (view === 'automations') {
      if (app.automationsLoading || app.automationsDetail || app.automationsEditing) return;
    } else return;
    const controller = new AbortController();
    // The board also shows the running count. Join startup's list read without opening an editor.
    const response = view === 'automations' ? app.automationsRefresh({ join: true, signal: controller.signal })
      : fetch(url, { signal: controller.signal });
    // The template may fail or the user may leave before the view awaits the response.
    void response.catch(() => {});
    screenRead = { view, url, controller, response, config: app.configCache };
  }

  return {
    // What the assistant is told about the Settings view. The section is what
    // "this" means in a question asked from here.
    settingsPageContext() {
      if (this.currentView !== 'settings') return null;
      const lines = ['Settings section: ' + this.settingsSection];
      if (this.settingsDirty()) lines.push('Settings have unsaved edits');
      return lines;
    },

    settingsSection: 'general',
    // The mobile index is an in-view navigator. Existing section, search and
    // field URLs still point straight to the editor, on all layout tiers.
    settingsMobileListOpen: false,
    settingsOpenAgent: null,
    settingsOpenProject: null,
    _settingsNextProject: 0,
    settingsProjectFields: SETTINGS_PROJECT_FIELDS,
    settingsProjectListFields: [
      { key: 'notify', label: 'Notification statuses', disabled: 'Off', help: 'Default subscriptions for New, Init, and explicit starts when no choice is supplied or saved. Inherit uses the global defaults. Off selects no statuses.' },
      { key: 'notify_channels', label: 'Notification destinations', disabled: 'Silence', help: 'Ticket-specific destinations take precedence. Removing the last selected channel restores the global destinations. Choose Silence to disable delivery for tickets that use project defaults.' },
    ],
    settingsReloadWarning: '',
    settingsRevealMessage: '',
    _settingsRevealSeq: 0,
    _settingsBeforeUnload: null,
    _settingsReadController: null,
    // The editable form model, and a deep clone of what was parsed from disk.
    // Dirty state and the diff compare the two.
    settingsConfig: null,
    settingsBaseline: null,
    settingsOpenStage: null,
    settingsErrors: [],
    screenLoading: null,
    settingsLoading: false,
    settingsSaving: false,
    settingsThemeBaselinePending: false,
    settingsSavedAt: '',
    settingsSavedRestart: false,
    settingsDiffOpen: false,
    settingsGuard: false,
    settingsGuardTarget: null,
    // 'ok' once the file is parsed; 'unavailable' when the daemon has no config
    // path (501); 'parse-error' when the YAML itself does not parse.
    settingsState: 'idle',
    settingsLoadError: '',
    settingsNewStage: '',
    settingsNewStageOpen: false,
    // A template is edited as the YAML under templates.<id>.
    settingsNewTemplateID: '',
    settingsOpenTemplate: null,
    settingsNewEnvOpen: false,
    settingsNewEnvKey: '',
    settingsNewStatus: '',
    settingsNewStatusOpen: false,
    settingsNewChannelName: '',
    settingsNewChannelOpen: false,
    // Keyed by channel name, the way the per-agent drafts below are keyed by
    // field path: a webhook's header rows are one control per channel.
    settingsNewHeaderOpen: {},
    settingsNewHeaderKey: {},
    // Which secret source a channel's select shows while both fields are
    // empty. Never written to YAML.
    settingsNotifSecretPick: {},
    settingsNotifStatusesOpen: false,
    // The per-agent control appears once per stage and twice in general, so its
    // open state and its draft key are keyed by field path rather than being one
    // boolean per control the way the three add/remove pairs above are.
    settingsNewPerAgentOpen: {},
    settingsNewPerAgentKey: {},
    settingsShowToken: false,
    // The rail's search box. Browser-local, never written to YAML.
    settingsQuery: '',
    settingsField: '',

    // The parsed Document, the text it came from, and the yaml module. Never
    // rendered and never part of the form model, so no template reads them.
    _settingsDoc: null,
    _settingsRawText: '',
    _settingsYAML: null,
    _settingsRefreshSeq: 0,

    settingsPerAgentControl: SETTINGS_PER_AGENT_CONTROL,
    settingsSections: SETTINGS_SECTIONS,
    settingsGeneralFields: SETTINGS_GENERAL_FIELDS,
    settingsPlannotatorFields: SETTINGS_PLANNOTATOR_FIELDS,
    settingsAssistantFields: SETTINGS_ASSISTANT_FIELDS,
    settingsBuiltinStatuses: SETTINGS_BUILTIN_STATUSES,
    settingsTokens: SETTINGS_TOKENS,
    settingsNavGroups: SETTINGS_NAV_GROUPS,
    settingsNotifTypes: SETTINGS_NOTIFY_TYPES,
    settingsNotifMethods: SETTINGS_NOTIFY_METHODS,
    settingsNotifNone: SETTINGS_NOTIFY_NONE,
    settingsNotificationFields: [
      { key: 'timeout', label: 'Attempt timeout', placeholder: '10s', help: 'Maximum duration of one delivery attempt.' },
      { key: 'attempts', label: 'Delivery attempts', placeholder: '3', help: 'Between 1 and 10 attempts. One sends once without retrying.' },
      { key: 'backoff', label: 'Retry delay', placeholder: '1s', help: 'Delay between delivery attempts.' },
    ],

    setupSettingsLifecycle() {
      if (this._settingsBeforeUnload) return;
      this._settingsBeforeUnload = event => {
        if (!this.settingsNeedsProtection()) return;
        event.preventDefault();
        event.returnValue = '';
      };
      window.addEventListener('beforeunload', this._settingsBeforeUnload);
    },

    destroySettingsLifecycle() {
      if (this._settingsBeforeUnload) window.removeEventListener('beforeunload', this._settingsBeforeUnload);
      this._settingsBeforeUnload = null;
      this.pluginFormsDestroy?.();
      discardScreenRead();
      this._settingsCancelRead();
      ++this._settingsRevealSeq;
    },

    settingsNeedsProtection() {
      return this.settingsSaving || this.settingsDirty() || this._settingsHasDrafts();
    },

    settingsEditsLocked() {
      return this.settingsSaving || this.themeSaving || this.settingsThemeBaselinePending;
    },

    settingsGuardCancel() {
      return this.settingsGuardKeepEditing();
    },

    settingsGuardKeepEditing() {
      if (this.settingsSaving) return false;
      this.settingsGuard = false;
      this.settingsGuardTarget = null;
      this.cancelSettingsHistory?.();
    },

    // ---- loading -----------------------------------------------------------

    _settingsCancelRead() {
      discardScreenRead('settings');
      ++this._settingsRefreshSeq;
      this._settingsReadController?.abort();
      this._settingsReadController = null;
      this.settingsLoading = false;
    },

    async openSettings(read) {
      this.currentView = 'settings';
      void this.settingsRefreshTicketCounts();
      if (this.settingsLoading) return;
      if (this.settingsConfig && !this.settingsLoadError) {
        if (!this.settingsDirty()) void this.pluginFormsLoad?.();
        return;
      }
      await this._settingsRefreshForm(true, read);
    },

    _settingsRefreshAfterThemeWrite() {
      discardScreenRead('settings');
      if (!this.settingsConfig && !this.settingsLoading) return;
      this.settingsThemeBaselinePending = true;
      void this._settingsRefreshForm(true);
    },

    async _settingsRefreshForm(initial = false, read) {
      discardScreenRead('settings');
      const seq = ++this._settingsRefreshSeq;
      if (this._appDestroyed || this.needsAuth || (!initial && !this.settingsConfig && !this.settingsLoading) ||
          this.settingsDirty() || this._settingsHasDrafts() || this.settingsSaving) {
        this.settingsLoading = false;
        return;
      }
      const config = this.settingsConfig;
      // A newer read, a save, or a discard makes this response stale. Edits can
      // also start while fetch, json, or the YAML module is still loading.
      const canApply = () => seq === this._settingsRefreshSeq && !this._appDestroyed && !this.needsAuth &&
        this.settingsConfig === config && !this.settingsDirty() && !this._settingsHasDrafts() && !this.settingsSaving;
      this._settingsReadController?.abort();
      const controller = read?.controller || (typeof AbortController === 'function' ? new AbortController() : null);
      this._settingsReadController = controller;
      this.settingsLoading = true;
      this.settingsLoadError = '';
      try {
        const res = await (read?.response || fetch('/api/config/raw', controller ? { signal: controller.signal } : undefined));
        if (!canApply()) return;
        if (res.status === 401) { this.needsAuth = true; this.settingsState = 'auth'; return; }
        if (res.status === 501) { this.settingsState = 'unavailable'; return; }
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const data = await res.json();
        if (!canApply()) return;
        if (typeof data.content !== 'string') throw new Error('Could not read the current configuration.');
        const text = data.content;
        if (config && text === this._settingsRawText) {
          this.settingsState = 'ok';
          void this.pluginFormsLoad?.();
        } else await this._settingsParse(text, canApply);
        if (seq === this._settingsRefreshSeq) this.settingsThemeBaselinePending = false;
      } catch (e) {
        if (!canApply()) return;
        this.settingsState = config ? 'ok' : 'parse-error';
        this.settingsLoadError = e.message || String(e);
      } finally {
        if (seq === this._settingsRefreshSeq) this.settingsLoading = false;
      }
    },

    // Parse the raw file into a Document and derive the form model from it.
    // Split out from openSettings so a test can drive it with fixture text.
    async _settingsParse(text, canApply = () => true) {
      const yaml = await this._settingsLoadYAML();
      if (!canApply()) return;
      const doc = settingsParseYAML(yaml, text);
      if (doc.errors && doc.errors.length) throw new Error(doc.errors[0].message);
      this._settingsDoc = doc;
      this._settingsRawText = text;
      this.settingsConfig = settingsDocumentModel(yaml, doc, this.pluginFormsRead);
      this.settingsBaseline = settingsClone(this.settingsConfig);
      this.settingsState = 'ok';
      void this.pluginFormsLoad?.();
      this.settingsErrors = [];
      this.settingsSavedAt = '';
      this.settingsOpenStage = null;
      this.settingsOpenProject = null;
      this.settingsClearPerAgentDrafts('');
      this.settingsClearNotifDrafts();
    },

    async _settingsLoadYAML() {
      if (!this._settingsYAML) this._settingsYAML = await loadSettingsYAML();
      return this._settingsYAML;
    },

    _settingsHasDrafts() {
      return [this.settingsNewStage, this.settingsNewTemplateID, this.settingsNewEnvKey, this.settingsNewStatus,
        this.settingsNewChannelName, ...Object.values(this.settingsNewHeaderKey),
        ...Object.values(this.settingsNewPerAgentKey)].some(value => !!value);
    },

    // ---- dirty state and diff ---------------------------------------------

    settingsChangedPaths() {
      if (!this.settingsConfig || !this.settingsBaseline) return [];
      return settingsChangedPaths(this.settingsConfig, this.settingsBaseline).concat(
        settingsProjectChanges(this.settingsConfig, this.settingsBaseline).map(settingsProjectChangePath),
        settingsPluginChanges(this.settingsConfig).map(settingsPluginPath)).sort();
    },

    settingsDirty() {
      return this.settingsChangedPaths().length > 0;
    },

    // Paths under a prefix, so a stage card can show its own dirty dot.
    settingsPathDirty(prefix) {
      return this.settingsChangedPaths().some(p => p === prefix || p.startsWith(prefix + '.'));
    },

    settingsDiffHunks() {
      const now = settingsFlatten(this.settingsConfig);
      const was = settingsFlatten(this.settingsBaseline);
      const fields = settingsChangedPaths(this.settingsConfig, this.settingsBaseline).map(path => ({
        path, id: path,
        lines: path === 'web.token' ? [{ kind: 'context', text: 'Access token change hidden' }]
          : settingsDiffLines(was[path] ?? '', now[path] ?? ''),
      }));
      for (const edit of settingsPluginChanges(this.settingsConfig)) {
        const { key, before, value, order, secret } = edit;
        fields.push({ path: settingsPluginPath(edit), id: this.settingsFieldIdentity(key),
          lines: secret ? [{ kind: 'context', text: 'Sensitive change hidden' }]
            : order ? settingsDiffLines(`${before || 0} items`, `${value.length} items`)
            : settingsDiffLines(before ?? '', value === null ? '(unset)' : typeof value === 'object' ? JSON.stringify(value) : value) });
      }
      return fields.concat(settingsProjectChanges(this.settingsConfig, this.settingsBaseline).map(({ id, before, after, key }) => {
        return {
          path: settingsProjectChangePath({ before, after, key }),
          id: this.settingsFieldIdentity(this.settingsProjectKey(id, key)),
          lines: settingsDiffLines(settingsProjectDiffValue(before, key), settingsProjectDiffValue(after, key)),
        };
      })).sort((a, b) => a.path.localeCompare(b.path));
    },

    // ---- validation --------------------------------------------------------

    // The checks whose wording can be guaranteed against config.Validate().
    // Durations and integer syntax get advisory text and a live border.
    // The daemon validates durations and numeric limits.
    settingsClientErrors() {
      return this.settingsClientIssues().filter(issue => issue.blocking).map(issue => issue.message);
    },

    settingsClientIssues() {
      const cfg = this.settingsConfig;
      if (!cfg) return [];
      const errs = [];
      const add = (key, message, blocking = true) => errs.push({ key, id: this.settingsFieldIdentity(key), field: this.settingsFieldIdentity(key), message, blocking });
      for (const name of Object.keys(cfg.agents)) {
        if (!cfg.agents[name].binary.trim()) add(['agents', name, 'binary'], `agent "${name}": binary is required`);
      }
      const wanted = cfg.general.default_agent;
      if (wanted && !Object.hasOwn(cfg.agents, wanted)) add(['default_agent'], `default_agent "${wanted}": not found in agents`);
      for (const id of Object.keys(cfg.templates || {})) {
        const problem = this.settingsTemplateIssue(id);
        if (problem) add(['templates', id], `template "${id}": ${problem}`);
      }
      const projectNames = new Set();
      const duplicateNames = new Set();
      for (const { name } of Object.values(cfg.projects)) {
        if (projectNames.has(name)) duplicateNames.add(name);
        projectNames.add(name);
      }
      const statuses = this.settingsProjectKnownStatuses();
      for (const [id, project] of Object.entries(cfg.projects)) {
        const name = project.name;
        const at = name.trim() ? `project ${JSON.stringify(name)}` : 'New project';
        const issue = (key, message) => add(this.settingsProjectKey(id, key), `${at}: ${message}`);
        if (!name.trim()) issue('name', 'name is required');
        else if (duplicateNames.has(name)) issue('name', 'name is already in use');
        if (!project.path.trim()) issue('path', 'path is required');
        if (project.prefix && !/^[a-z0-9]+$/.test(project.prefix)) issue('prefix', 'ticket ID prefix must contain only lowercase letters and digits');
        for (const [key, group] of [['pipeline', 'pipelines'], ['epic_child_pipeline', 'pipelines'], ['agent', 'agents']]) {
          const value = project[key];
          if (value && (!Object.hasOwn(cfg[group], value) || (key === 'epic_child_pipeline' && value === 'none'))) {
            issue(key, `unknown ${group.slice(0, -1)} ${JSON.stringify(value)}`);
          }
        }
        if (project['branch_naming.mode'] && !['slug', 'off'].includes(project['branch_naming.mode'])) {
          issue('branch_naming.mode', 'choose Inherit, slug, or off');
        }
        for (const status of project.notify || []) {
          if (!statuses.includes(status)) issue('notify', `unknown notification status ${JSON.stringify(status)}`);
        }
        for (const message of this._settingsNotifListErrors(at + ' notification destinations', project.notify_channels || [])) {
          add(this.settingsProjectKey(id, 'notify_channels'), message);
        }
      }
      for (const s of cfg.statuses) {
        if (!SETTINGS_STATUS_RE.test(s)) add(['statuses', s], `custom status "${s}": must match [a-z][a-z0-9_]*`);
      }
      // config.Validate: an effort on an agent whose CLI takes no flag for it.
      // An agent with no binary at all is already reported above, and so is one
      // the daemon would stop at first.
      for (const name of Object.keys(cfg.agents).sort()) {
        const agent = cfg.agents[name];
        if (agent.binary.trim() && agent.effort.trim() && !settingsAgentKind(agent)) {
          add(['agents', name, 'effort'], `agent "${name}": sets effort "${agent.effort.trim()}", which ${agent.binary.trim()} takes no flag for`);
        }
      }
      this._settingsAssistantErrors(add);
      // config.validateAgentKeyedFields: a map key naming neither a configured
      // agent nor a kind. Only the keys a save would write are checked; a row
      // left blank writes nothing.
      const keyErr = (field, key) => `${field} "${key}": neither a configured agent nor an agent kind (claude, pi)`;
      for (const name of Object.keys(cfg.stages).sort()) {
        for (const field of ['model', 'effort']) {
          for (const key of Object.keys(settingsPerAgentEntries(cfg.stages[name][field]))) {
            if (!this.settingsAgentKeyValid(key)) add(['stages', name, field, key], `stage "${name}": ${keyErr(field, key)}`);
          }
        }
      }
      for (const path of ['summary_model', 'summary_effort']) {
        for (const key of Object.keys(settingsPerAgentEntries(cfg[path]))) {
          if (!this.settingsAgentKeyValid(key)) add([path, key], `${path}: ${keyErr(path.replace('summary_', ''), key)}`);
        }
      }
      // config.Validate: a step pairing a stage override with an agent whose CLI
      // takes no flag for it. The pair is only visible where both are named.
      for (const name of Object.keys(cfg.pipelines).sort()) {
        if (!Array.isArray(cfg.pipelines[name])) continue;
        cfg.pipelines[name].forEach((step, i) => {
          const agent = cfg.agents[step.agent];
          if (!agent || !agent.binary.trim() || settingsAgentKind(agent)) return;
          const stage = cfg.stages[step.stage];
          if (!stage) return;
          for (const field of ['model', 'effort']) {
            const v = settingsPerAgentFor(stage[field], step.agent, '');
            if (v) {
              add(['pipelines', name, String(i), 'agent'], `pipeline "${name}" stage ${i}: stage "${step.stage}" sets ${field} "${v}", ` +
                `which agent "${step.agent}" (${agent.binary.trim()}) takes no flag for`);
            }
          }
        });
      }
      this._settingsNotificationErrors(add);
      for (const edit of settingsPluginChanges(cfg)) {
        if (edit.issue) add(edit.key, `${settingsPluginPath(edit)}: ${edit.issue}`);
      }
      const durations = [
        [['assistant', 'timeout'], cfg.assistant.timeout],
        [['plannotator', 'timeout'], cfg.plannotator.timeout],
        [['notifications', 'timeout'], cfg.notifications.timeout],
        [['notifications', 'backoff'], cfg.notifications.backoff],
        ...Object.entries(cfg.stages).map(([name, stage]) => [['stages', name, 'timeout'], stage.timeout]),
      ];
      for (const [key, value] of durations) {
        if (!this.settingsDurationValid(value)) add(key, 'Use a duration such as 30m or 1h30m. The daemon checks this value when saving.', false);
      }
      for (const [key, value] of [
        [['max_concurrent_agents'], cfg.general.max_concurrent_agents],
        [['max_concurrent_epic_supervisors'], cfg.general.max_concurrent_epic_supervisors],
        [['web', 'port'], cfg.web.port],
        [['notifications', 'attempts'], cfg.notifications.attempts],
      ]) {
        if (!this.settingsIntValid(value)) add(key, 'Use an integer. The daemon checks this value when saving.', false);
      }
      return errs;
    },

    // config.validateNotifications, message for message. The daemon checks the
    // block whether or not it is enabled — a channel is only ever reached
    // because a ticket names it, so a half-written one fails at the moment
    // somebody relies on it — and so does this.
    _settingsNotificationErrors(collect) {
      const n = this.settingsConfig.notifications;
      const errs = [];
      const add = (key, message) => { errs.push(message); collect?.(key, message); };
      const attempts = n.attempts.trim();
      if (/^\d+$/.test(attempts) && (BigInt(attempts) < 1n || BigInt(attempts) > 10n)) {
        add(['notifications', 'attempts'], `notifications.attempts ${BigInt(attempts)}: must be between 1 and 10 (1 sends once and does not retry)`);
      }
      // Sorted, so two bad channels always report in the same order.
      for (const name of this.settingsNotifChannelNames()) {
        settingsNotifChannelErrors(name, n.channels[name], this.settingsNotifTypeSpec(n.channels[name].type), (field, message) => add(['notifications', 'channels', name, ...field], message));
      }
      for (const message of this._settingsNotifListErrors('notifications.default', n.default)) add(['notifications', 'default'], message);
      const knownStatuses = new Set([...SETTINGS_BUILTIN_STATUSES, 'archived', 'waiting', ...this.settingsConfig.statuses]);
      for (const status of n.default_statuses || []) {
        if (status === SETTINGS_NOTIFY_NONE) {
          add(['notifications', 'default_statuses'], 'notifications.default_statuses: "none" cannot be used in notification status lists; use [] to disable subscriptions');
        } else if (!knownStatuses.has(status)) {
          add(['notifications', 'default_statuses'], `notifications.default_statuses: no ticket ever reaches status "${status}"`);
        }
      }
      return errs;
    },

    // config.checkNotifyChannelList.
    _settingsNotifListErrors(scope, names) {
      const errs = [];
      for (const name of names) {
        if (name === SETTINGS_NOTIFY_NONE) {
          if (names.length > 1) {
            errs.push(`${scope}: "${SETTINGS_NOTIFY_NONE}" silences the list and cannot be combined with a channel`);
          }
          continue;
        }
        if (!Object.hasOwn(this.settingsConfig.notifications.channels, name)) {
          errs.push(`${scope}: unknown channel "${name}"`);
        }
      }
      return errs;
    },

    // Companion validation is independent of the agent. Empty autonomy and
    // timeout are left alone: applyDefaults fills them.
    // Its effort check is not mirrored: effortFlag() is empty for exactly the
    // kinds the agent check rejects, so the daemon stops at that one first.
    _settingsAssistantErrors(collect) {
      const a = this.settingsConfig.assistant;
      const errs = [];
      const add = (key, message) => { errs.push(message); collect?.(key, message); };
      const companionName = a.companion.name.trim();
      if ([...companionName].length > 64) add(['assistant', 'companion', 'name'], 'assistant.companion.name: must be 1-64 characters and not blank');
      if (/\p{Cc}/u.test(companionName)) add(['assistant', 'companion', 'name'], 'assistant.companion.name: must not contain control characters');
      const name = a.agent;
      if (!name) return errs;
      // Agent names may match Object.prototype members.
      if (!Object.hasOwn(this.settingsConfig.agents, name)) {
        add(['assistant', 'agent'], `assistant.agent "${name}": not found in agents`);
        return errs;
      }
      const agent = this.settingsConfig.agents[name];
      const binary = agent.binary.trim();
      const kind = settingsAgentKind(agent);
      if (binary && !kind) {
        add(['assistant', 'agent'], `assistant.agent "${name}": runs ${binary}, and the assistant only supports claude and pi ` +
          '(they are the CLIs that take a session id, which one chat needs)');
      }
      const autonomy = a.autonomy.trim();
      if (autonomy && !['read', 'ask', 'auto'].includes(autonomy)) {
        add(['assistant', 'autonomy'], `assistant.autonomy "${autonomy}": must be one of read, ask, auto`);
      }
      return errs;
    },

    // Non-blocking: flips a border while typing, never blocks the PUT.
    settingsDurationValid(value) {
      const v = (value || '').trim();
      return v === '' || SETTINGS_DURATION_RE.test(v);
    },

    settingsIntValid(value) {
      const v = (value || '').trim();
      return v === '' || /^[-+]?\d+$/.test(v);
    },

    // A per-agent map key: a configured agent name, or an agent kind. Mirrors
    // config.validateAgentKeys.
    settingsAgentKeyValid(key) {
      const k = key || '';
      if (k === '' || k === 'claude' || k === 'pi') return true;
      // hasOwn, not a lookup: an agent named after an Object.prototype member
      // would otherwise read as configured.
      return !!this.settingsConfig && Object.hasOwn(this.settingsConfig.agents, k);
    },

    // Which CLI a configured agent runs, or '' for one that takes no model or
    // effort flag. config.Validate rejects an effort on that agent.
    settingsAgentKindOf(name) {
      return settingsAgentKind(this.settingsConfig?.agents?.[name]);
    },

    settingsIsRestartOnly(path) {
      return SETTINGS_RESTART_ONLY.includes(path);
    },

    // ---- saving ------------------------------------------------------------

    async saveSettings() {
      if (this.settingsEditsLocked() || !this.settingsConfig) return false;
      if (this._settingsHasDrafts()) {
        this.settingsErrors = ['Add or cancel unfinished rows before saving.'];
        this.settingsDiffOpen = true;
        return false;
      }
      const errs = this.settingsClientErrors();
      if (errs.length) {
        this.settingsErrors = errs;
        this.settingsDiffOpen = true;
        return false;
      }
      this.closeAgentPicker?.(false);
      ++this._settingsRevealSeq;
      this.settingsErrors = [];
      this.settingsSaving = true;
      this._settingsCancelRead();
      const submission = {
        config: settingsClone(this.settingsConfig),
        baseline: settingsClone(this.settingsBaseline),
        raw: this._settingsRawText,
        changed: this.settingsChangedPaths(),
      };
      let writeStarted = false;
      let persisted = false;
      try {
        if (await this._settingsStale(submission.raw)) {
          this.settingsErrors = ['config.yaml changed on disk after this page read it. Saving now would overwrite that change. Reload the page, then redo your edits.'];
          this.settingsDiffOpen = true;
          return false;
        }
        const content = await this._settingsWrite(submission);
        writeStarted = true;
        const res = await fetch('/api/config/raw', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content, expected_content: submission.raw }),
        });
        if (res.status === 401) { this.needsAuth = true; return false; }
        const data = res.status === 204 ? {} : await res.json().catch(() => ({}));
        const partial = res.status === 500 && data.code === 'config_saved_reload_failed';
        if (res.status === 204 || partial) {
          persisted = true;
          await this._settingsRebase(content);
          this.settingsSavedAt = clockHM(new Date());
          this.settingsSavedRestart = this.settingsSavedRestart || submission.changed.some(p => this.settingsIsRestartOnly(p));
          this.settingsReloadWarning = partial ? (data.error || 'Configuration saved, but reload failed.') : '';
          this.settingsDiffOpen = false;
          if (!partial) await this._settingsRefreshConfigCache();
          return !partial;
        }
        const rejected = res.status === 400 || res.status === 409;
        this.settingsErrors = [rejected ? (data.error || 'HTTP ' + res.status)
          : 'Could not confirm whether configuration was saved. Check the file before retrying. ' + (data.error || 'HTTP ' + res.status)];
        this.settingsDiffOpen = true;
        return false;
      } catch (e) {
        this.settingsErrors = [persisted
          ? 'Configuration was saved, but the page could not update. Reload the page before editing. ' + (e.message || String(e))
          : (writeStarted ? 'Could not confirm whether configuration was saved. Check the file before retrying. ' : '') + (e.message || String(e))];
        this.settingsDiffOpen = true;
        return false;
      } finally {
        this.settingsSaving = false;
      }
    },

    settingsRetryApply() {
      if (!this.settingsReloadWarning || this.settingsSaving || this.settingsDirty() || this._settingsHasDrafts()) return false;
      return this.saveSettings();
    },

    // The early read gives a clearer conflict message. expected_content on the
    // write also catches changes made between this read and the PUT.
    async _settingsStale(raw = this._settingsRawText) {
      const res = await fetch('/api/config/raw');
      if (res.status === 401) this.needsAuth = true;
      if (!res.ok) throw new Error('Could not check the current configuration (HTTP ' + res.status + ').');
      const data = await res.json();
      if (typeof data.content !== 'string') throw new Error('Could not read the current configuration.');
      return data.content !== raw;
    },

    // The daemon reloaded, so the resolved config the rest of the UI reads is
    // stale: a new custom status is a new board column, a new project is a new
    // option in the new-ticket form. Called after a save here, and from the
    // config_reloaded listener for a reload this page did not cause.
    async _settingsRefreshConfigCache() {
      try {
        await this.refreshConfigCache();
      } catch (e) {
        // The file was written. A stale cache clears on the next page load.
      }
    },

    // Apply the changed paths to the parsed document and return the text a save
    // would send. The document is re-parsed from the text on disk first: a
    // rejected save left its values in the old document, and those paths are no
    // longer changed paths, so nothing would overwrite them.
    // The document is a local until it has been written: reading it back off
    // the component hands out Alpine's reactive Proxy, and a node stored
    // through one fails yaml's own isMap check — its type symbol is
    // non-configurable, so the Proxy may not answer with a wrapped value.
    async _settingsWrite(submission = { raw: this._settingsRawText, config: settingsClone(this.settingsConfig), baseline: settingsClone(this.settingsBaseline) }) {
      const yaml = await this._settingsLoadYAML();
      const doc = settingsParseYAML(yaml, submission.raw);
      settingsAssertNumericCompatibility(yaml, doc);
      const plans = settingsProjectPlans(submission.config, submission.baseline);
      const changes = settingsChangedPaths(submission.config, submission.baseline);
      const pluginChanges = settingsPluginChanges(submission.config);
      if (!plans.length && !changes.length && !pluginChanges.length) return submission.raw;
      try {
        const web = settingsWebYAML(yaml, doc);
        const { tokenFile } = settingsWebToken(yaml, doc, web);
        const listenHosts = settingsWebListenHosts(yaml, doc, web);
        const spellings = settingsYAMLSpellings(yaml, doc);
        const raw = settingsYAMLStringView(yaml, doc, true);
        const expected = settingsExpectedProjects(raw?.get('projects'), plans);
        const channelEdits = changes.some(path => path.startsWith('notifications.channels.'));
        if (channelEdits && raw?.has('notifications') && !doc.has('notifications')) {
          throw new Error('The notifications mapping is inherited through a YAML merge');
        }
        const used = plans.length || channelEdits || pluginChanges.length ? settingsUsedAnchors(yaml, doc) : new Set();
        const anchors = settingsAnchorShapes(yaml, doc, used);
        settingsApplyProjects(yaml, doc, plans);
        settingsApply(yaml, doc, submission.config, submission.baseline, raw);
        for (const edit of pluginChanges) settingsApplyPluginEdit(yaml, doc, edit);
        settingsCheckAnchorShapes(doc, anchors, settingsAnchorShapes(yaml, doc, used));
        const content = String(doc);
        const saved = settingsParseYAML(yaml, content);
        if (saved.errors.length) {
          const { line, col } = saved.options.lineCounter.linePos(saved.errors[0].pos[0]);
          throw new Error(`The draft produces invalid YAML at line ${line}, column ${col}`);
        }
        settingsCheckYAMLSpellings(yaml, doc, saved, spellings);
        // A literal web key can hide fields supplied by a root merge. Edits to
        // shared anchors can also change these read-only values indirectly.
        const savedWeb = settingsWebYAML(yaml, saved);
        if (settingsWebToken(yaml, saved, savedWeb).tokenFile !== tokenFile) {
          throw new Error('the draft changes the web.token file reference');
        }
        if (!settingsEqualYAML(listenHosts, settingsWebListenHosts(yaml, saved, savedWeb))) {
          throw new Error('the draft changes web.listen_hosts through a YAML merge or alias');
        }
        const resolved = settingsYAMLStringView(yaml, saved, true);
        settingsCheckProjects(expected, resolved?.get('projects') ?? new Map());
        if (plans.length) settingsAssertProjectReferences(submission.config, resolved);
        this._settingsDoc = doc;
        return content;
      } catch (e) {
        throw new Error(`this edit cannot be written back into config.yaml (${e.message || e}). Edit the file directly and reload this page.`);
      }
    },

    // Take the text that was just written as the new starting point. The model
    // is rebuilt from it rather than kept, because a save drops what it does not
    // write — a per-agent row whose value was cleared — and the form would
    // otherwise go on showing a row config.yaml no longer has, and report clean.
    async _settingsRebase(content) {
      const projectName = this.settingsOpenProject == null ? null : this.settingsConfig?.projects[this.settingsOpenProject]?.name;
      const yaml = await this._settingsLoadYAML();
      const doc = settingsParseYAML(yaml, content);
      this._settingsRawText = content;
      this._settingsDoc = doc;
      this.settingsConfig = settingsDocumentModel(yaml, doc, this.pluginFormsRead);
      this.settingsBaseline = settingsClone(this.settingsConfig);
      void this.pluginFormsLoad?.();
      this.settingsOpenProject = Object.keys(this.settingsConfig.projects).find(id => this.settingsConfig.projects[id].name === projectName) ?? null;
    },

    discardSettings() {
      if (this.settingsEditsLocked()) return false;
      this._settingsCancelRead();
      this.settingsNewStage = '';
      this.settingsNewStageOpen = false;
      this.settingsNewTemplateID = '';
      this.settingsOpenTemplate = null;
      this.settingsNewEnvKey = '';
      this.settingsNewEnvOpen = false;
      this.settingsNewStatus = '';
      this.settingsNewStatusOpen = false;
      this.settingsOpenProject = null;
      this.settingsConfig = settingsClone(this.settingsBaseline);
      this.pluginFormsReset?.();
      this.settingsErrors = [];
      this.settingsDiffOpen = false;
      this.settingsSavedAt = '';
      this.settingsClearPerAgentDrafts('');
      this.settingsClearNotifDrafts();
    },

    // Restore one stage to what is on disk. A stage the baseline never had
    // (added here, or the built-in rework the file does not declare) is dropped
    // from the model instead, so reverting leaves no half-created key.
    revertSettingsStage(name) {
      if (this.settingsSaving) return;
      const base = this.settingsBaseline.stages[name];
      if (base) this.settingsConfig.stages[name] = settingsClone(base);
      else {
        delete this.settingsConfig.stages[name];
        if (this.settingsOpenStage === name) this.settingsOpenStage = null;
      }
      this.settingsClearPerAgentDrafts(`stages.${name}`);
      this.settingsSavedAt = '';
    },

    // ---- editing helpers ---------------------------------------------------

    settingsStageNames() {
      return Object.keys(this.settingsConfig?.stages || {}).sort();
    },

    settingsAgentNames() {
      return Object.keys(this.settingsConfig?.agents || {}).sort();
    },

    settingsProjectIDs() {
      const projects = this.settingsConfig?.projects || {};
      return Object.keys(projects);
    },

    settingsProjectKey(id, key) {
      return ['projects', id, ...key.split('.')];
    },

    settingsProjectRow(id) {
      return this.settingsConfig?.projects[id] || {};
    },

    settingsAddProject() {
      if (this.settingsEditsLocked()) return;
      let id;
      do { id = `new-project-${++this._settingsNextProject}`; }
      while (Object.hasOwn(this.settingsConfig.projects, id) || Object.hasOwn(this.settingsBaseline.projects, id));
      this.settingsConfig.projects[id] = settingsProjectModel('');
      this.settingsOpenProject = id;
      this.$nextTick?.(() => globalThis.document?.getElementById(this.settingsFieldID(this.settingsProjectKey(id, 'name')))?.focus());
    },

    settingsRemoveProject(id) {
      if (this.settingsEditsLocked()) return false;
      const project = this.settingsConfig.projects[id];
      if (!project) return false;
      const target = project.name.trim() ? `project ${JSON.stringify(project.name)}` : 'this new project';
      const hooks = project.hasHooks ? ' Applying the removal also removes this project’s lifecycle hooks.' : '';
      if (!window.confirm(`Remove ${target} from the draft? Nothing is saved yet.${hooks}`)) return false;
      delete this.settingsConfig.projects[id];
      if (this.settingsOpenProject === id) this.settingsOpenProject = null;
      return true;
    },

    async settingsSelectProject(id) {
      if (this.settingsEditsLocked()) return;
      const opening = this.settingsOpenProject !== id;
      this.settingsOpenProject = opening ? id : null;
      const target = this.settingsFieldID(['projects', id], opening ? 'heading' : 'select');
      await this.$nextTick();
      // x-show may defer a newly visible detail card until the next frame.
      if (opening) await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      if (this.currentView === 'settings' && this.settingsSection === 'projects' && this.settingsOpenProject === (opening ? id : null)) {
        document.getElementById(target)?.focus();
      }
    },

    settingsProjectOverrideCount(id) {
      const row = this.settingsProjectRow(id);
      // Name, path, pipeline, agent and ID prefix are already shown in the table.
      return Number(row.hasHooks) + ['epic_child_pipeline', 'branch_prefix', 'branch_naming.mode', 'notify', 'notify_channels']
        .filter(key => settingsProjectValue(row, key) != null).length;
    },

    settingsProjectChoices(id, field) {
      const options = field.choices === 'branch' ? ['slug', 'off'] : Object.keys(this.settingsConfig[field.choices]).sort();
      const selected = this.settingsProjectRow(id)[field.key];
      return selected && !options.includes(selected) ? [...options, selected] : options;
    },

    settingsProjectKnownStatuses() {
      return [...new Set([...SETTINGS_BUILTIN_STATUSES, 'archived', 'waiting', ...this.settingsConfig.statuses])]
        .filter(status => status !== SETTINGS_NOTIFY_NONE);
    },

    settingsProjectListChoices(id, key) {
      const selected = this.settingsProjectRow(id)[key] || [];
      const available = key === 'notify' ? this.settingsProjectKnownStatuses() : this.settingsNotifChannelNames();
      return [...new Set([...available, ...selected])].filter(name => name !== SETTINGS_NOTIFY_NONE);
    },

    settingsProjectListMode(id, key) {
      const list = this.settingsProjectRow(id)[key];
      if (list == null || (key === 'notify_channels' && !list.length)) return 'inherit';
      if (key === 'notify' ? !list.length : list.length === 1 && list[0] === SETTINGS_NOTIFY_NONE) return 'disabled';
      return 'list';
    },

    settingsProjectPickListMode(id, key, mode) {
      if (this.settingsEditsLocked() || this.settingsProjectListMode(id, key) === mode) return;
      const row = this.settingsProjectRow(id);
      if (mode === 'inherit') row[key] = null;
      if (mode === 'disabled') row[key] = key === 'notify' ? [] : [SETTINGS_NOTIFY_NONE];
    },

    settingsProjectToggleList(id, key, value) {
      if (this.settingsEditsLocked()) return;
      const row = this.settingsProjectRow(id);
      const list = (row[key] || []).filter(name => name !== SETTINGS_NOTIFY_NONE);
      const next = list.includes(value) ? list.filter(name => name !== value) : [...list, value];
      row[key] = key === 'notify_channels' && !next.length ? null : next;
    },

    settingsProjectDirty(id) {
      return settingsProjectPlans(this.settingsConfig, this.settingsBaseline).some(plan => plan.id === id);
    },

    settingsPipelineNames() {
      return Object.keys(this.settingsConfig?.pipelines || {}).sort();
    },

    settingsPipelineCardNames() {
      const appliedGraphs = (this.configCache?.pipeline_infos || []).filter(p => p.graph_definition).map(p => p.name);
      return [...new Set([...this.settingsPipelineNames(), ...appliedGraphs])].sort();
    },

    settingsEnvKeys() {
      return Object.keys(this.settingsConfig?.environment || {});
    },

    // Pipelines whose steps run this stage. Answers "if I edit this prompt,
    // what breaks?" without leaving the card.
    settingsStagePipelines(stage) {
      const pipes = this.settingsConfig?.pipelines || {};
      return Object.keys(pipes).filter(p => (Array.isArray(pipes[p]) ? pipes[p] : pipes[p]?.nodes || []).some(s => s.stage === stage)).sort();
    },

    settingsToggleStage(name) {
      this.settingsOpenStage = this.settingsOpenStage === name ? null : name;
    },

    settingsTemplateIDs() {
      return Object.keys(this.settingsConfig?.templates || {}).sort();
    },

    settingsToggleTemplate(id) {
      this.settingsOpenTemplate = this.settingsOpenTemplate === id ? null : id;
    },

    // A new template starts with the fields config.Validate requires.
    settingsAddTemplate() {
      if (this.settingsSaving || !this.settingsConfig) return;
      const id = (this.settingsNewTemplateID || '').trim();
      if (!SETTINGS_TEMPLATE_ID.test(id) || Object.hasOwn(this.settingsConfig.templates, id)) return;
      const pipeline = this.settingsPipelineNames?.()[0] || '';
      this.settingsConfig.templates[id] = `name: ${JSON.stringify(id)}\npipeline: ${JSON.stringify(pipeline)}\ntitle: ${JSON.stringify(id)}\nbody: ''\n`;
      this.settingsOpenTemplate = id;
      this.settingsNewTemplateID = '';
    },

    settingsRemoveTemplate(id) {
      if (this.settingsSaving || !this.settingsConfig || !Object.hasOwn(this.settingsConfig.templates, id)) return;
      delete this.settingsConfig.templates[id];
      if (this.settingsOpenTemplate === id) this.settingsOpenTemplate = null;
    },

    // The first problem with a template's YAML, or ''. The daemon checks the
    // template itself when the save reaches it.
    settingsTemplateIssue(id) {
      const text = this.settingsConfig?.templates?.[id];
      if (typeof text !== 'string' || !this._settingsYAML) return '';
      return settingsTemplateProblem(this._settingsYAML, text);
    },

    settingsAddStage() {
      if (this.settingsSaving) return;
      const name = (this.settingsNewStage || '').trim();
      if (!name || this.settingsConfig.stages[name]) return;
      this.settingsConfig.stages[name] = {
        // A timeout up front rather than a blank one: a stage with none runs
        // until the agent exits, and a stage created here can now be written
        // from a model or an effort alone, without the prompt field ever being
        // visited. Clearing it is still a choice the form explains.
        prompt: '', timeout: SETTINGS_NEW_STAGE_TIMEOUT, builtin: false,
        model: settingsPerAgentModel(undefined),
        effort: settingsPerAgentModel(undefined),
      };
      this.settingsOpenStage = name;
      this.settingsNewStage = '';
      this.settingsNewStageOpen = false;
      this.settingsNavigate('stages');
    },

    settingsAddEnv() {
      if (this.settingsSaving) return;
      const key = (this.settingsNewEnvKey || '').trim();
      // hasOwn, not `in`: `'constructor' in {}` is true, and the row could then
      // never be added, with nothing on screen explaining why.
      if (!key || Object.hasOwn(this.settingsConfig.environment, key)) return;
      this.settingsConfig.environment[key] = '';
      this.settingsNewEnvKey = '';
      this.settingsNewEnvOpen = false;
    },

    settingsRemoveEnv(key) {
      if (this.settingsSaving) return;
      delete this.settingsConfig.environment[key];
    },

    // ---- the per-agent control ---------------------------------------------

    // The PerAgent sub-model behind a flat path, so one markup block serves the
    // stage fields and the two summary_* ones.
    // Either a root key (summary_model, summary_effort) or stages.<name>.<field>,
    // whose name can itself carry dots.
    settingsPerAgent(path) {
      const parts = path.split('.');
      if (parts.length === 1) return this.settingsConfig[path];
      return this.settingsConfig.stages[parts.slice(1, -1).join('.')][parts[parts.length - 1]];
    },

    settingsPerAgentPathKeys(path) {
      if (!path.startsWith('stages.')) return [path];
      const parts = path.split('.');
      return ['stages', parts.slice(1, -1).join('.'), parts.at(-1)];
    },

    settingsPerAgentKeys(path) {
      return Object.keys(this.settingsPerAgent(path).by).sort();
    },

    // One line for a collapsed card, so a value is visible without expanding.
    // Empty means the field is unset and the agent's own applies.
    settingsPerAgentLabel(path) {
      const field = this.settingsPerAgent(path);
      const by = settingsPerAgentEntries(field);
      const keys = Object.keys(by);
      if (!keys.length) return field.any.trim();
      return keys.map(k => `${k}: ${by[k]}`).join(', ');
    },

    settingsSetPerAgentMode(path, mode) {
      if (this.settingsSaving) return;
      this.settingsPerAgent(path).mode = mode;
    },

    // A draft key already on the field, whatever it is named, cannot be added
    // twice. hasOwn rather than `in`, which is true for every Object.prototype
    // member and would leave the add button disabled with no explanation.
    settingsPerAgentHasKey(path, key) {
      return Object.hasOwn(this.settingsPerAgent(path).by, key || '');
    },

    settingsAddPerAgent(path) {
      if (this.settingsSaving) return;
      const key = this.settingsNewPerAgentKey[path] || '';
      const field = this.settingsPerAgent(path);
      if (!key || Object.hasOwn(field.by, key)) return;
      field.by[key] = '';
      this.settingsNewPerAgentKey[path] = '';
      this.settingsNewPerAgentOpen[path] = false;
    },

    settingsRemovePerAgent(path, key) {
      if (this.settingsSaving) return;
      delete this.settingsPerAgent(path).by[key];
    },

    // Drop the open state and the half-typed key of every per-agent control
    // under a path prefix. The model behind them is gone once the form is
    // reloaded, reverted or discarded, and a draft row left over would reappear
    // on a field that no longer has it.
    settingsClearPerAgentDrafts(prefix) {
      for (const key of Object.keys(this.settingsNewPerAgentOpen)) {
        if (!prefix || key === prefix || key.startsWith(prefix + '.')) delete this.settingsNewPerAgentOpen[key];
      }
      for (const key of Object.keys(this.settingsNewPerAgentKey)) {
        if (!prefix || key === prefix || key.startsWith(prefix + '.')) delete this.settingsNewPerAgentKey[key];
      }
    },

    settingsAddStatus() {
      if (this.settingsSaving) return;
      const name = (this.settingsNewStatus || '').trim();
      if (!name || this.settingsConfig.statuses.includes(name)) return;
      this.settingsConfig.statuses.push(name);
      this.settingsNewStatus = '';
      this.settingsNewStatusOpen = false;
    },

    settingsRemoveStatus(name) {
      if (this.settingsSaving) return;
      this.settingsConfig.statuses = this.settingsConfig.statuses.filter(s => s !== name);
    },

    // ---- notifications -----------------------------------------------------

    // Prefixed settingsNotif*, not notify*: ui/notify.js owns the unprefixed
    // family for the ticket's own notify row, and merge() throws on a repeat.

    settingsNotifStatusModes() {
      return NOTIFY_MODES;
    },

    settingsNotifStatusMode() {
      const statuses = this.settingsConfig?.notifications.default_statuses;
      return statuses == null ? 'unset' : notifyModeFor(statuses);
    },

    settingsNotifPickStatusMode(key) {
      if (this.settingsSaving) return;
      const mode = NOTIFY_MODES.find(mode => mode.key === key);
      if (mode) this.settingsConfig.notifications.default_statuses = mode.statuses.slice();
    },

    settingsNotifStatusChoices() {
      const n = this.settingsConfig?.notifications;
      return [...new Set([
        ...NOTIFY_MODES.flatMap(mode => mode.statuses),
        ...SETTINGS_BUILTIN_STATUSES, 'archived', 'waiting',
        ...(this.settingsConfig?.statuses || []).filter(status => status !== SETTINGS_NOTIFY_NONE),
        ...(n?.default_statuses || []),
      ])];
    },

    settingsNotifStatusOn(status) {
      return (this.settingsConfig?.notifications.default_statuses || []).includes(status);
    },

    settingsNotifToggleStatus(status) {
      if (this.settingsSaving) return;
      const n = this.settingsConfig.notifications;
      n.default_statuses = this.settingsNotifStatusOn(status)
        ? n.default_statuses.filter(value => value !== status)
        : [...(n.default_statuses || []), status];
    },

    settingsNotifStatusesEcho() {
      const statuses = this.settingsConfig?.notifications.default_statuses;
      return statuses == null ? 'Unset: no global status preference.'
        : 'notifications.default_statuses: [' + statuses.join(', ') + ']';
    },

    // Half-typed rows and picker state for channels the reloaded or reverted
    // model no longer has. The same reason settingsClearPerAgentDrafts exists.
    settingsClearNotifDrafts() {
      this.settingsNewChannelName = '';
      this.settingsNewChannelOpen = false;
      this.settingsNewHeaderOpen = {};
      this.settingsNewHeaderKey = {};
      this.settingsNotifSecretPick = {};
      this.settingsNotifStatusesOpen = this.settingsNotifStatusMode() === 'custom';
    },

    settingsNotifChannelNames() {
      return Object.keys(this.settingsConfig?.notifications?.channels || {}).sort();
    },

    settingsNotifChannel(name) {
      return this.settingsConfig.notifications.channels[name];
    },

    settingsNotifTypeSpec(type) {
      type = settingsNotifType(type);
      if (!type.includes('/')) return SETTINGS_NOTIFY_TYPES.find(t => t.key === type);
      const plugin = this.configCache?.channel_types?.find(spec => spec.type === type);
      if (!plugin) {
        if (!this.pluginFormsGroups?.().some(group => group.kind === 'channel' && group.id === type)) return undefined;
        return { fields: [], optionalSecret: true, blurb: 'Edit the plugin fields in General.' };
      }
      return {
        fields: [], optionalSecret: !plugin.secret,
        secret: plugin.secret ? 'This channel type requires a credential.' : 'A credential is optional for this channel type.',
        blurb: `Provided by the ${plugin.plugin} plugin.`, pluginFields: plugin.fields || [],
      };
    },

    settingsNotifPluginFieldsText(type) {
      const fields = this.settingsNotifTypeSpec(type)?.pluginFields;
      const generated = this.pluginFormsGroups?.().some(group => group.kind === 'channel' && group.id === type);
      if (!fields && !generated) return 'Field metadata is not available for this channel type.';
      const lines = (fields || []).map(field => [field.name + ': ' + field.type, field.required ? 'required' : 'optional',
        field.sensitive && 'sensitive', field.enum?.length && 'allowed: ' + field.enum.map(value => JSON.stringify(value)).join(', ')].filter(Boolean).join(' · '));
      if (generated) lines.push('You can also edit these fields in General under Plugin settings.');
      return lines.join('\n') || 'This channel type has no settings fields.';
    },

    settingsNotifHasField(type, field) {
      return !!this.settingsNotifTypeSpec(type)?.fields.includes(field);
    },

    settingsNotifAddChannel() {
      if (this.settingsSaving) return;
      const name = (this.settingsNewChannelName || '').trim();
      // hasOwn, not `in`: a channel named after an Object.prototype member
      // would otherwise never be addable, with nothing on screen saying why.
      if (!name || Object.hasOwn(this.settingsConfig.notifications.channels, name)) return;
      this.settingsConfig.notifications.channels[name] = settingsNotifChannelModel({ type: 'telegram' });
      this.settingsNewChannelName = '';
      this.settingsNewChannelOpen = false;
    },

    // The channel goes, and its name goes with it wherever it was named. A
    // default list left pointing at a channel that no longer exists is what
    // config.checkNotifyChannelList rejects, and the save would fail on it.
    settingsNotifRemoveChannel(name) {
      if (this.settingsSaving) return;
      delete this.settingsConfig.notifications.channels[name];
      for (const [id, edits] of Object.entries(this.settingsConfig.pluginEdits)) {
        const key = edits[0].key;
        if (key[0] === 'notifications' && key[2] === name) delete this.settingsConfig.pluginEdits[id];
      }
      this.settingsConfig.notifications.default = this.settingsConfig.notifications.default.filter(c => c !== name);
      delete this.settingsNewHeaderOpen[name];
      delete this.settingsNewHeaderKey[name];
      delete this.settingsNotifSecretPick[name];
    },

    settingsNotifSecretMode(name, ch = this.settingsNotifChannel(name)) {
      if (ch.secret_file.trim()) return 'file';
      if (ch.secret_env.trim()) return 'env';
      return this.settingsNotifSecretPick[name] || (this.settingsNotifTypeSpec(ch.type)?.optionalSecret ? 'none' : 'env');
    },

    // Clear the inactive credential field because config validation rejects both sources on one channel.
    settingsNotifSetSecretMode(name, mode) {
      if (this.settingsSaving) return;
      const ch = this.settingsNotifChannel(name);
      if (mode === 'env') ch.secret_file = '';
      if (mode === 'file') ch.secret_env = '';
      if (mode === 'none') { ch.secret_env = ''; ch.secret_file = ''; }
      this.settingsNotifSecretPick[name] = mode;
    },

    settingsNotifHeaderKeys(channel) {
      return Object.keys(channel.headers).sort();
    },

    settingsNotifAddHeader(name) {
      if (this.settingsSaving) return;
      const key = (this.settingsNewHeaderKey[name] || '').trim();
      const headers = this.settingsNotifChannel(name).headers;
      if (!key || Object.hasOwn(headers, key)) return;
      headers[key] = '';
      this.settingsNewHeaderKey[name] = '';
      this.settingsNewHeaderOpen[name] = false;
    },

    settingsNotifRemoveHeader(name, key) {
      if (this.settingsSaving) return;
      delete this.settingsNotifChannel(name).headers[key];
    },

    // What the default list offers: every configured channel, plus the opt-out.
    settingsNotifDefaultChoices() {
      return [...this.settingsNotifChannelNames(), SETTINGS_NOTIFY_NONE];
    },

    settingsNotifDefaultOn(name) {
      return this.settingsConfig.notifications.default.includes(name);
    },

    // "none" silences the list and means nothing beside a channel, so the two
    // sides of the picker clear each other rather than composing an error.
    settingsNotifToggleDefault(name) {
      if (this.settingsSaving) return;
      const n = this.settingsConfig.notifications;
      if (n.default.includes(name)) {
        n.default = n.default.filter(c => c !== name);
        return;
      }
      if (name === SETTINGS_NOTIFY_NONE) { n.default = [SETTINGS_NOTIFY_NONE]; return; }
      n.default = [...n.default.filter(c => c !== SETTINGS_NOTIFY_NONE), name];
    },

    // The card header shows the built-in destination or configured type.
    // It never shows a credential. The config only names its source.
    settingsNotifTarget(ch) {
      const type = settingsNotifType(ch.type);
      switch (type) {
        case 'telegram': return ch.chat_id.trim() ? `chat ${ch.chat_id.trim()}` : 'no chat_id';
        case 'mattermost': return ch.channel.trim() ? `channel ${ch.channel.trim()}` : 'the webhook\'s own channel';
        case 'webhook': {
          const url = ch.url.trim();
          return url ? `${ch.method.trim().toUpperCase() || 'POST'} ${url}` : 'no url';
        }
        default: return type || 'no type';
      }
    },

    settingsNotifSecretLabel(ch) {
      if (ch.secret_env.trim()) return `secret from $${ch.secret_env.trim()}`;
      if (ch.secret_file.trim()) return `secret from ${ch.secret_file.trim()}`;
      return 'no secret';
    },

    // The advisory box, in the shape the web section uses. Both halves are
    // facts about this daemon: the channel names the ticket picker offers
    // come from the running config.
    settingsNotifAdvisory() {
      const n = this.settingsConfig?.notifications;
      if (!n) return '';
      const reload = 'Save & reload applies notification changes without a restart. A new or changed channel whose secret cannot be read is skipped; check the daemon log. Unchanged channel definitions keep their running credentials.';
      if (!n.enabled) return `Delivery is off: nothing is sent, whatever a ticket asks for. ${reload}`;
      if (!this.settingsNotifChannelNames().length) return `No channels, so nothing can be delivered. ${reload}`;
      return reload;
    },

    // Splice a template token into the prompt at the caret, then put the caret
    // back after it. Without the refocus the user loses their place on every
    // chip click.
    insertTemplateToken(id, stage, token) {
      if (this.settingsSaving) return;
      const el = document.getElementById(id);
      const cur = this.settingsConfig.stages[stage].prompt || '';
      const start = el ? el.selectionStart : cur.length;
      const end = el ? el.selectionEnd : cur.length;
      this.settingsConfig.stages[stage].prompt = cur.slice(0, start) + token + cur.slice(end);
      const caret = start + token.length;
      requestAnimationFrame(() => {
        const live = document.getElementById(id);
        if (!live) return;
        live.focus();
        live.setSelectionRange(caret, caret);
      });
      return caret;
    },

    // ---- read-only presentation -------------------------------------------

    // failure_patterns is three-valued: absent means the built-in defaults,
    // [] disables detection, and a list overrides.
    settingsFailurePatterns(name) {
      const agent = this.settingsConfig?.agents?.[name];
      if (!agent || agent.failure_patterns === null) {
        return { mode: 'default', patterns: SETTINGS_DEFAULT_FAILURE_PATTERNS };
      }
      if (agent.failure_patterns.length === 0) return { mode: 'disabled', patterns: [] };
      return { mode: 'override', patterns: agent.failure_patterns };
    },

    settingsAgentCommand(name) {
      const agent = this.settingsConfig?.agents?.[name];
      if (!agent) return '';
      return [agent.binary].concat(agent.args.split('\n').filter(Boolean)).join(' ');
    },

    settingsAgentSkipsPermissions(name) {
      return (this.settingsConfig?.agents?.[name]?.args || '').split('\n').includes('--dangerously-skip-permissions');
    },

    settingsPipelineGraph(name) {
      const value = this.settingsConfig?.pipelines?.[name];
      return value && !Array.isArray(value) ? value : null;
    },

    settingsAppliedPipelineGraph(name) {
      return this.configCache?.pipeline_infos?.find(p => p.name === name)?.graph_definition;
    },

    settingsPipelineShowsGraph(name) {
      return !!(this.settingsAppliedPipelineGraph(name) || this.settingsPipelineGraph(name));
    },

    settingsPipelineGraphText(name) {
      const graph = this.settingsAppliedPipelineGraph(name);
      return graph ? 'Active graph\n' + this.workflowConfigText(graph) : 'No active graph for this workflow.';
    },

    settingsPipelineEnds(name) {
      const steps = this.settingsConfig?.pipelines?.[name] || [];
      if (!steps.length) return '';
      return (steps[steps.length - 1].on_success || '').replace(/_/g, ' ');
    },

    // ---- the rail, the header and the overview ----------------------------

    // Counted labels, for the summaries, the tiles and the markup that counts
    // steps and agents on a pipeline card.
    settingsPlural: (n, one, many) => `${n} ${n === 1 ? one : many}`,

    settingsSectionGroup(key) {
      return SETTINGS_NAV_GROUPS.find(group => group.keys.includes(key))?.title || '';
    },

    settingsSectionIcon(key) {
      const icons = { general: 'settings-2', environment: 'braces', web: 'server', agents: 'bot',
        stages: 'file-text', pipelines: 'workflow', templates: 'file-code', statuses: 'kanban', projects: 'folder',
        assistant: 'message-circle', plannotator: 'file-diff', notifications: 'bell', display: 'palette' };
      return '#settings-icon-' + (Object.hasOwn(icons, key) ? icons[key] : 'settings-2');
    },

    settingsNavDescription(key) {
      return [this.settingsSectionSummary(key), this.settingsSectionChanges(key) && 'Unsaved changes'].filter(Boolean).join('. ');
    },

    settingsSectionChanges(key) {
      const paths = this.settingsChangedPaths();
      if (key !== 'general') return paths.filter(path => path === key || path.startsWith(key + '.')).length;
      return settingsPluginChanges(this.settingsConfig).length + paths.filter(path =>
        SETTINGS_GENERAL_FIELDS.some(field => field.key === path) || ['auto_pick_up', 'summary_model', 'summary_effort'].includes(path)).length;
    },

    settingsConfigDisplayPath() {
      const path = this.configCache?.config_path;
      const home = this.configCache?.home_dir?.replace(/\/$/, '');
      if (home && path?.startsWith(home + '/')) return '~' + path.slice(home.length);
      return path || 'Config path unavailable';
    },

    settingsConfigStatus() {
      const problems = this.settingsClientIssues().length;
      const changes = this.settingsChangedPaths().length;
      const restart = this.settingsRestartPending();
      if (problems) return { text: this.settingsPlural(problems, 'problem to fix', 'problems to fix'), tone: 'err' };
      if (this.settingsReloadWarning) return { text: 'Saved · reload failed', tone: 'warn' };
      if (changes || this._settingsHasDrafts()) return {
        text: (changes ? this.settingsPlural(changes, 'unsaved change', 'unsaved changes') : 'Unfinished edits') +
          (restart ? ' · restart required' : ' · not written yet'), tone: 'accent',
      };
      if (this.settingsState !== 'ok' || this.settingsLoading || this.settingsLoadError) return { text: 'Configuration not loaded', tone: '' };
      if (this.settingsSavedRestart) return { text: 'Daemon restart required', tone: 'warn' };
      return { text: 'In sync · nothing waits for a restart', tone: 'ok' };
    },

    settingsDefaultAgentName(cfg = this.settingsConfig) {
      if (!cfg) return '';
      const { agents, general } = cfg;
      const names = Object.keys(agents);
      return general.default_agent || (Object.hasOwn(agents, 'claude') ? 'claude' : (names.length === 1 ? names[0] : ''));
    },

    settingsSavedField(path) {
      if (path === 'auto_pick_up') return this.settingsBaseline?.auto_pick_up;
      if (SETTINGS_GENERAL_FIELDS.some(field => field.key === path)) return this.settingsBaseline?.general[path];
      if (path === 'web.host' || path === 'web.port') return this.settingsBaseline?.web[path.split('.')[1]];
    },

    settingsResetField(path) {
      if (this.settingsEditsLocked()) return;
      const saved = this.settingsSavedField(path);
      if (saved === undefined) return;
      if (path === 'auto_pick_up') this.settingsConfig.auto_pick_up = saved;
      else if (path.startsWith('web.')) this.settingsConfig.web[path.split('.')[1]] = saved;
      else this.settingsConfig.general[path] = saved;
    },

    settingsReviewPreview() {
      const paths = this.settingsChangedPaths();
      const keys = paths.slice(0, 2).join(', ') + (paths.length > 2 ? ` +${paths.length - 2} more` : '');
      if (paths.length !== 1) return { keys };
      const [path] = paths;
      // Only show known, non-secret scalar values before the user opens the diff.
      const limit = ['max_concurrent_agents', 'max_concurrent_epic_supervisors'].includes(path);
      if (!limit && !['auto_pick_up', 'default_agent', 'web.port'].includes(path)) return { keys };
      const value = limit ? this.settingsConfig.general[path] : path === 'default_agent'
        ? this.settingsConfig.general.default_agent : path === 'web.port' ? this.settingsConfig.web.port : this.settingsConfig.auto_pick_up;
      const format = value => value === true ? 'On' : value === false ? 'Off' : value || '(default)';
      return { keys, before: format(this.settingsSavedField(path)), after: format(value), nextStart: limit || path === 'default_agent' };
    },

    settingsSaveShortcut(event) {
      if (!(this.isMac ? event.metaKey : event.ctrlKey) || event.altKey || event.shiftKey ||
          event.isComposing || event.key?.toLowerCase() !== 's' || event.defaultPrevented ||
          this.interactionOwner?.() || !this.settingsDirty()) return;
      event.preventDefault();
      if (!event.repeat) this.saveSettings();
    },

    async settingsCopy(text) {
      if (!text) return;
      try {
        await navigator.clipboard.writeText(text);
        this.showToast('Copied to clipboard');
      } catch {
        this.showToast('Could not copy to the clipboard.');
      }
    },

    // Go accepts int64 limits. Keep exact values and treat zero as unset.
    settingsGeneralConfiguredLimit(key, cfg = this.settingsBaseline) {
      const fallback = key === 'max_concurrent_agents' ? 3n : key === 'max_concurrent_epic_supervisors' ? 4n : null;
      const raw = cfg?.general[key]?.trim();
      if (fallback === null || raw === undefined || !/^[-+]?(?:0|[1-9]\d*)$/.test(raw || '0')) return null;
      const limit = BigInt(raw || '0');
      return limit < 0n || limit > 9223372036854775807n ? null : limit || fallback;
    },

    settingsGeneralCapacityPreview(key) {
      const next = this.settingsGeneralConfiguredLimit(key, this.settingsConfig);
      const saved = this.settingsGeneralConfiguredLimit(key);
      if (next === null) return { slots: [], text: '' };
      const delta = saved === null ? 0n : next - saved;
      const end = delta < 0n ? saved : next;
      const slots = end <= 24n ? Array.from({ length: Number(end) }, (_, i) =>
        BigInt(i) >= next ? 'removed' : delta > 0n && BigInt(i) >= saved ? 'added' : 'configured') : [];
      const total = `${next} configured ${next === 1n ? 'slot' : 'slots'}`;
      const change = delta === 0n ? '' : ` · ${delta < 0n ? -delta : delta} ${delta < 0n ? 'fewer' : 'more'} than saved`;
      return { slots, text: total + change };
    },

    // The available running counts do not measure each pool's occupancy.
    settingsGeneralStatus() {
      const runtime = this.configCache?.settings;
      const workers = runtime?.max_concurrent_agents;
      const workerLive = Number.isSafeInteger(workers) && workers > 0;
      const pickupLive = typeof runtime?.auto_pick_up === 'boolean';
      const pickup = pickupLive ? runtime.auto_pick_up : this.settingsBaseline?.auto_pick_up;
      const activeAgent = this.configCache?.default_agent;
      const savedAgent = this.settingsDefaultAgentName(this.settingsBaseline);
      const inferred = savedAgent && !this.settingsBaseline?.general.default_agent;
      const limitTile = (key, title, icon, live) => {
        const limit = live ?? this.settingsGeneralConfiguredLimit(key);
        return {
          key, title, icon, value: limit === null ? '—' : String(limit),
          caption: limit === null ? 'Limit unavailable' : (live == null ? 'Saved limit' : 'Daemon limit') + ' · usage unavailable',
        };
      };
      return [
        limitTile('max_concurrent_agents', 'Workers', 'monitor', workerLive ? workers : null),
        limitTile('max_concurrent_epic_supervisors', 'Epic supervisors', 'workflow', null),
        {
          key: 'auto_pick_up', title: 'Automatic pickup', icon: 'zap',
          value: pickup === undefined ? '—' : pickup ? 'On' : 'Off', on: pickup === true,
          caption: pickupLive ? 'Daemon setting' : pickup === undefined ? 'Setting unavailable' : 'Saved setting',
        },
        {
          key: 'default_agent', title: 'Default agent', icon: 'bot',
          value: activeAgent || savedAgent || 'Not set',
          caption: activeAgent ? 'Daemon setting' : inferred ? 'Inferred from saved config' : 'Saved configuration',
        },
      ];
    },

    settingsGeneralChanges(group) {
      const paths = group === 'execution'
        ? ['default_agent', 'max_concurrent_agents', 'max_concurrent_epic_supervisors', 'auto_pick_up']
        : group === 'paths'
          ? ['tickets_dir', 'worktrees_dir', 'logs_dir', 'branch_prefix', 'instance_name', 'instance_color', 'secondary_tickets_dirs']
          : ['summary_model', 'summary_effort'];
      return this.settingsChangedPaths().filter(path => paths.includes(path)).length;
    },

    settingsGeneralSavedLabel(path) {
      if (path === 'summary_model' || path === 'summary_effort') return settingsPerAgentFlat(this.settingsBaseline?.[path]) || 'Agent default';
      if (path === 'secondary_tickets_dirs') return this.settingsPlural(this.settingsGeneralFolderCount(this.settingsBaseline), 'folder', 'folders');
      const saved = this.settingsSavedField(path);
      return saved === true ? 'On' : saved === false ? 'Off' : saved || (path === 'instance_color' ? 'Automatic' : 'Not set');
    },

    settingsGeneralReset(path, focusId = 'gen-' + path) {
      if (this.settingsEditsLocked()) return;
      if (path === 'summary_model' || path === 'summary_effort') {
        this.settingsConfig[path] = settingsClone(this.settingsBaseline[path]);
        this.settingsClearPerAgentDrafts(path);
      } else {
        this.settingsResetField(path);
      }
      this.$nextTick(() => {
        const field = document.getElementById(focusId);
        if (field && !field.disabled) field.focus();
        else field?.closest('.settings-per-agent')?.querySelector('[data-settings-mode="per_agent"]')?.focus();
      });
    },

    settingsGeneralAgentPreview() {
      const cfg = this.settingsConfig;
      const name = this.settingsDefaultAgentName(cfg);
      const agent = cfg && Object.hasOwn(cfg.agents, name) ? cfg.agents[name] : null;
      const binary = agent?.binary.trim();
      if (!binary) return { name, command: '' };
      const { args, argsStart, kind } = this.settingsAgentsCLI(name);
      const parts = this.settingsAgentsCommandParts(name);
      const prefix = parts.filter(part => part.role === 'wrapper').map(part => part.text).join(' ');
      const command = parts.filter(part => part.role !== 'wrapper').map(part => part.text).join(' ');
      const nono = argsStart > 0 && binary.split('/').pop() === 'nono' && args[0] === 'run';
      const profile = nono ? this.settingsAgentsCLIValue({ args: args.slice(1, argsStart - 1), argsStart: 0 }, '--profile') : '';
      return { name, prefix, command, full: parts.map(part => part.text).join(' '), nono, profile,
        kind, agentCount: this.settingsAgentNames().length,
        skips: this.settingsAgentSkipsPermissions(name), stages: this.settingsAgentStages(name).length };
    },

    settingsGeneralBranchExample() {
      const prefix = this.settingsConfig.general.branch_prefix.trim() || 'kontora';
      const suffix = this.settingsConfig.branchNamingMode === 'off' ? 'demo-1234' : 'update-readme-demo-1234';
      return `${prefix}/${suffix}`;
    },

    settingsGeneralFolderCount(cfg = this.settingsConfig) {
      return (cfg?.general.secondary_tickets_dirs || '').split('\n').filter(line => line.trim()).length;
    },

    settingsAgentsKindFilter: 'all',
    settingsAgentsQuery: '',
    settingsAgentsKinds: [
      { kind: 'claude', label: 'Claude CLI', help: 'Claude Code. Takes --model and --effort.' },
      { kind: 'pi', label: 'Pi', help: 'Takes --model and --thinking.' },
      { kind: 'other', label: 'Other CLIs', help: 'Kontora launches these commands as configured.' },
    ],

    settingsAgentsCounts() {
      const counts = { all: 0, claude: 0, pi: 0, other: 0 };
      for (const name of this.settingsAgentNames()) {
        counts.all++;
        counts[this.settingsAgentKindOf(name) || 'other']++;
      }
      return counts;
    },

    settingsAgentsBreakdown() {
      const counts = this.settingsAgentsCounts();
      return [[`${counts.claude} Claude CLI`, counts.claude], [`${counts.pi} Pi`, counts.pi], [`${counts.other} other`, counts.other]]
        .filter(([, count]) => count).map(([label]) => label).join(' · ') || 'No agent definitions';
    },

    settingsAgentsSessionTotal() {
      return this.settingsAgentNames().reduce((total, name) => total + this.agentRunningCount(name), 0);
    },

    // agent_infos describes the running configuration, not the draft.
    settingsAgentsCLI(name) {
      const agent = this.settingsConfig.agents[name];
      const binary = agent.binary.trim();
      const args = agent.args.split('\n').filter(a => a !== '');
      const wrapped = ['nono', 'op'].includes(binary.split('/').pop());
      const argsStart = wrapped ? args.indexOf('--') + 1 : 0;
      const kind = this.settingsAgentKindOf(name);
      const effortFlag = kind === 'pi' ? '--thinking' : kind === 'claude' ? '--effort' : '';
      return { binary, args, argsStart, kind, effortFlag, effort: agent.effort.trim() };
    },

    settingsAgentsCLIValue(cli, flag) {
      if (!flag) return '';
      for (let i = cli.argsStart; i < cli.args.length; i++) {
        const arg = cli.args[i];
        if (arg === flag && i + 1 < cli.args.length) return cli.args[i + 1];
        if (arg.startsWith(flag + '=')) return arg.slice(flag.length + 1);
      }
      return '';
    },

    settingsAgentsRow(name) {
      const cli = this.settingsAgentsCLI(name);
      return {
        name,
        kind: cli.kind || 'other',
        model: this.settingsAgentsCLIValue(cli, '--model'),
        effort: (cli.effortFlag && cli.effort) || this.settingsAgentsCLIValue(cli, cli.effortFlag),
      };
    },

    settingsAgentsMatches(row) {
      const kind = this.settingsAgentsKindFilter;
      const query = this.settingsAgentsQuery.trim().toLocaleLowerCase();
      return (kind === 'all' || row.kind === kind) &&
        (!query || [row.name, row.model || 'CLI default'].some(value => value.toLocaleLowerCase().includes(query)));
    },

    // Keep the editor mounted when a draft moves an agent to a different CLI group.
    settingsAgentsGroups(after = false) {
      const rows = this.settingsAgentNames().map(name => this.settingsAgentsRow(name)).filter(row => this.settingsAgentsMatches(row));
      const groups = this.settingsAgentsKinds.map(group => ({ ...group, rows: rows.filter(row => row.kind === group.kind) }))
        .filter(group => group.rows.length);
      const index = groups.findIndex(group => group.rows.some(row => row.name === this.settingsOpenAgent));
      const split = index === -1 ? groups.length : index + 1;
      return after ? groups.slice(split) : groups.slice(0, split);
    },

    settingsAgentsSelected() {
      const name = this.settingsOpenAgent;
      return name !== null && Object.hasOwn(this.settingsConfig?.agents || {}, name) ? [name] : [];
    },

    settingsAgentsSetFilter(kind, query) {
      ++this._settingsRevealSeq;
      this.settingsAgentsKindFilter = kind;
      this.settingsAgentsQuery = query;
    },

    settingsAgentsReveal(name) {
      if (!this.settingsAgentsMatches(this.settingsAgentsRow(name))) {
        this.settingsAgentsKindFilter = 'all';
        this.settingsAgentsQuery = '';
      }
      this.settingsOpenAgent = name;
    },

    async settingsAgentsToggle(name) {
      if (this.settingsGuard || this.settingsEditsLocked()) return;
      const next = this.settingsOpenAgent === name ? null : name;
      const seq = ++this._settingsRevealSeq;
      this.settingsOpenAgent = next;
      await new Promise(resolve => this.$nextTick(resolve));
      if (this._settingsRevealSeq !== seq || this._appDestroyed || this.settingsGuard ||
          this.currentView !== 'settings' || this.settingsSection !== 'agents') return;
      const id = this.settingsFieldID(['agents', name], next === null ? 'value' : 'heading');
      const target = document.getElementById(id) || document.getElementById('settings-agents-filter');
      target?.scrollIntoView?.({ block: 'nearest' });
      target?.focus({ preventScroll: true });
    },

    settingsAgentsStageCount(name) {
      const count = this.settingsAgentStages(name).length;
      const total = this.settingsStageNames().length;
      return `${count} of ${total} ${total === 1 ? 'stage' : 'stages'}`;
    },

    settingsAgentsChatCaption() {
      const { agent, autonomy } = this.settingsConfig.assistant;
      if (!agent) return 'No agent for new chats';
      if (!Object.hasOwn(this.settingsConfig.agents, agent)) return 'Agent is not configured';
      if (!this.settingsAgentKindOf(agent)) return 'Only Claude and Pi support chats';
      const mode = autonomy.trim() || 'ask';
      const label = this.assistantAutonomies().find(row => row.key === mode)?.label;
      return label ? `New chats · ${label}` : 'New chats';
    },

    // Match config.Agent.ArgsWith without stage or chat overrides.
    settingsAgentsCommandParts(name) {
      const { binary, args, argsStart, effort, effortFlag } = this.settingsAgentsCLI(name);
      if (!binary) return [];
      const parts = [{ value: binary, role: argsStart ? 'wrapper' : 'binary' }];
      for (let i = 0; i < args.length; i++) {
        const arg = args[i];
        const isBinary = !!argsStart && i === argsStart;
        if (effort && effortFlag && i >= argsStart) {
          if (arg === effortFlag) { i++; continue; }
          if (arg.startsWith(effortFlag + '=')) continue;
        }
        const role = i < argsStart ? 'wrapper' : isBinary ? 'binary' : arg === '--dangerously-skip-permissions' ? 'warn' : 'argument';
        parts.push({ value: arg, role });
      }
      if (effort && effortFlag) parts.push({ value: effortFlag, role: 'argument' }, { value: effort, role: 'argument' });
      // Preserve argv boundaries in the displayed/copied shell command.
      return parts.map(({ value, role }) => ({ role, text: /^[A-Za-z0-9_./:=@,+-]+$/.test(value) ? value : "'" + value.replaceAll("'", "'\"'\"'") + "'" }));
    },

    settingsAgentsCommandText(name) {
      return this.settingsAgentsCommandParts(name).map(part => part.text).join(' ');
    },

    settingsAgentsSavedValue(name, key) {
      const saved = this.settingsBaseline?.agents;
      return saved && Object.hasOwn(saved, name) ? saved[name][key] : undefined;
    },

    settingsAgentsFieldChanged(name, key) {
      const saved = this.settingsAgentsSavedValue(name, key);
      return saved !== undefined && saved !== this.settingsConfig.agents[name][key];
    },

    settingsAgentsChanges(name) {
      return ['binary', 'effort', 'args'].filter(key => this.settingsAgentsFieldChanged(name, key)).length;
    },

    settingsAgentsReset(name, key) {
      if (this.settingsGuard || this.settingsEditsLocked() || !['binary', 'effort', 'args'].includes(key) ||
          !Object.hasOwn(this.settingsConfig?.agents || {}, name)) return;
      const saved = this.settingsAgentsSavedValue(name, key);
      if (saved === undefined) return;
      this.settingsConfig.agents[name][key] = saved;
      this.settingsSavedAt = '';
      // The Reset button disappears once the draft is restored.
      document.getElementById(this.settingsFieldID(['agents', name, key]))?.focus({ preventScroll: true });
    },

    settingsWebHostMode() {
      const host = this.settingsConfig.web.host;
      if (!host || host === '127.0.0.1') return 'loopback';
      return host === '0.0.0.0' ? 'all' : 'custom';
    },

    settingsWebHostPreset(mode) {
      if (this.settingsEditsLocked() || this.settingsConfig.web.listenHosts !== null || this.settingsWebHostMode() === mode) return;
      this.settingsConfig.web.host = mode === 'loopback' ? '127.0.0.1' : '0.0.0.0';
    },

    settingsWebTokenConfigured() {
      const { token, tokenFile } = this.settingsConfig.web;
      if (tokenFile !== null) return true;
      // A loaded YAML string is used as-is by the daemon. A changed field is
      // trimmed by settingsNodeFor before it is written.
      return (token === this.settingsBaseline?.web.token ? token : token.trim()) !== '';
    },

    settingsWebTokenStatus() {
      if (this.settingsConfig.web.tokenFile !== null) return 'Token file configured';
      return this.settingsWebTokenConfigured() ? 'YAML token set' : 'YAML token unset';
    },

    settingsWebAddress(host) {
      let address = '';
      let loopback = false;
      let wildcard = '';
      if (host.includes(':')) {
        const literal = host.startsWith('[') && host.endsWith(']') ? host : `[${host}]`;
        // Parse just the literal, not a user-provided URL. The URL parser
        // canonicalizes IPv6, including IPv4-mapped IPv6 loopback addresses.
        try {
          if (/^\[[a-f\d:.]+\]$/i.test(literal)) address = new URL(`http://${literal}`).hostname;
        } catch { /* No browser URL for this address. Don't change the draft. */ }
        loopback = address === '[::1]' || /^\[::ffff:7f[\da-f]{2}:/i.test(address);
        if (address === '[::]') wildcard = '[::1]';
        if (address === '[::ffff:0:0]') wildcard = '127.0.0.1';
      } else if (/^[a-z\d_.-]+$/i.test(host)) {
        // Don't let URL reinterpret short, hex or octal IPv4 spellings. The
        // daemon's listener takes a host, not the browser's URL grammar.
        try {
          if (new URL(`http://${host}`).hostname === host.toLowerCase()) address = host;
        } catch { /* Not a browser URL host. */ }
        loopback = /^localhost$/i.test(host) || /^127(?:\.\d+){3}$/.test(address);
        if (address === '0.0.0.0') wildcard = '127.0.0.1';
      }
      return { address, loopback, wildcard };
    },

    settingsWebListener() {
      const { host: rawHost, port: rawPort, listenHosts } = this.settingsConfig.web;
      if (listenHosts !== null) return {
        loopback: listenHosts.length > 0 && listenHosts.every(host => this.settingsWebAddress(host).loopback),
        wildcard: false, bind: '', url: '',
      };
      const host = (rawHost === this.settingsBaseline?.web.host ? rawHost : rawHost.trim()) || '127.0.0.1';
      const portText = rawPort.trim();
      const port = /^[-+]?(?:0|[1-9]\d*)$/.test(portText || '0') ? Number(portText) || 8080 : NaN;
      const portOK = Number.isInteger(port) && port > 0 && port <= 65535;
      const { address, loopback, wildcard } = this.settingsWebAddress(host);
      return {
        loopback,
        wildcard: Boolean(wildcard),
        bind: address && portOK ? `${address}:${port}` : '',
        url: address && portOK ? `http://${wildcard || address}:${port}` : '',
      };
    },

    settingsWebExposure() {
      if (this.pocketIDAuth) return {
        tone: 'ok',
        title: 'Pocket ID session required',
        detail: 'Sign in at the configured HTTPS board address. The direct listener accepts bearer tokens only from loopback clients.',
      };
      const { listenHosts, tokenFile } = this.settingsConfig.web;
      if (listenHosts?.length === 0) return {
        tone: 'warn',
        title: 'No listener addresses to preview',
        detail: 'Set at least one IP address in web.listen_hosts.',
      };
      if (this.settingsWebListener().loopback) return {
        tone: 'ok',
        title: listenHosts ? 'Loopback addresses only' : 'Loopback listener',
        detail: (listenHosts ? 'All configured addresses are loopback.' : 'The direct listener binds only on the daemon host.') +
          ' A reverse proxy can still provide remote access.',
      };
      const address = listenHosts ? 'Non-loopback bind' : 'Non-loopback address';
      if (tokenFile !== null) return {
        tone: 'warn',
        title: `${address} with a token file`,
        detail: 'This preview cannot check the token file. If sign-in runs at a proxy, keep the direct listener off the operator network.',
      };
      if (!this.settingsWebTokenConfigured()) return {
        tone: 'err',
        title: `${address} without a YAML token`,
        detail: 'If this listener starts without a token from KONTORA_WEB_TOKEN, clients that can reach it and pass Host/origin checks can operate the board, including starting agents. A sign-in proxy does not protect direct connections.',
      };
      return {
        tone: 'ok',
        title: `${address} with a YAML token`,
        detail: 'The daemon token protects API and WebSocket requests. If sign-in runs at a proxy, keep the direct listener off the operator network.',
      };
    },

    settingsWebSummary() {
      const { listenHosts } = this.settingsConfig.web;
      const listener = listenHosts === null ? this.settingsWebListener().bind || 'No URL preview'
        : this.settingsPlural(listenHosts.length, 'configured address', 'configured addresses');
      return `${listener} · ${this.pocketIDAuth ? 'Pocket ID session' : this.settingsWebTokenStatus()}`;
    },

    settingsSectionSummary(key) {
      const cfg = this.settingsConfig;
      if (!cfg) return '';
      const plural = this.settingsPlural;
      if (key === 'general') {
        const limit = this.settingsGeneralConfiguredLimit('max_concurrent_agents', cfg);
        const workers = limit === null ? 'Invalid worker limit' : `${limit} ${limit === 1n ? 'worker' : 'workers'}`;
        return `${workers} · auto pickup ${cfg.auto_pick_up ? 'on' : 'off'}`;
      }
      if (key === 'environment') return plural(Object.keys(cfg.environment).length, 'variable', 'variables') + ' injected';
      if (key === 'web') return this.settingsWebSummary();
      if (key === 'agents') {
        const counts = { claude: 0, pi: 0, other: 0 };
        for (const agent of Object.values(cfg.agents)) counts[settingsAgentKind(agent) || 'other']++;
        const kinds = Object.entries(counts).filter(([, count]) => count).map(([kind, count]) => `${count} ${kind}`).join(', ');
        const agent = this.settingsDefaultAgentName();
        return [agent ? `default ${agent}` : 'no default', kinds].filter(Boolean).join(' · ');
      }
      if (key === 'stages') return plural(this.settingsStageNames().length, 'prompt template', 'prompt templates');
      if (key === 'templates') return plural(this.settingsTemplateIDs().length, 'ticket template', 'ticket templates');
      if (key === 'pipelines') {
        const names = this.settingsPipelineNames();
        const graphs = names.filter(p => !Array.isArray(cfg.pipelines[p])).length;
        const legacy = names.length - graphs;
        if (!graphs) return plural(legacy, 'workflow', 'workflows');
        if (!legacy) return plural(graphs, 'graph workflow', 'graph workflows');
        return `${plural(graphs, 'graph', 'graphs')} · ${legacy} legacy`;
      }
      if (key === 'projects') return plural(this.settingsProjectIDs().length, 'repository', 'repositories');
      if (key === 'assistant') {
        const agent = cfg.assistant.agent;
        const inbox = cfg.assistant.companion.enabled ? (cfg.assistant.companion.name.trim() || 'Kotik') + ' inbox' : '';
        if (!agent) return inbox || 'disabled';
        const mode = cfg.assistant.autonomy.trim() || 'ask';
        const row = this.assistantAutonomies().find(a => a.key === mode);
        return `${agent} · ${row ? row.label : mode}` + (inbox ? ' + ' + inbox : '');
      }
      if (key === 'plannotator') return `${cfg.plannotator.binary.trim() || 'plannotator'} · ${cfg.plannotator.timeout.trim() || '30m'} timeout`;
      if (key === 'notifications') {
        const channels = cfg.notifications.channels;
        if (!Object.keys(channels).length) return 'no channels';
        const defaults = cfg.notifications.default.filter(name => Object.hasOwn(channels, name));
        if (defaults.length === 1) return `${channels[defaults[0]].type || 'channel'} · ${defaults[0]}`;
        return `${plural(Object.keys(channels).length, 'channel', 'channels')} · ${defaults.length ? defaults.join(', ') : 'no default'}`;
      }
      if (key === 'statuses') return `${SETTINGS_BUILTIN_STATUSES.length} built-in · ${cfg.statuses.length || 'no'} custom`;
      if (key === 'display') return `${this.themePreference} theme · ${this.showPipelineBadges ? 'card badges' : 'no badges'}`;
      return '';
    },

    // Unsaved edits the daemon's reload would not pick up. Drives the header's
    // "restart to apply · N" pill, which is hidden at zero.
    settingsRestartPending() {
      return this.settingsChangedPaths().filter(p => this.settingsIsRestartOnly(p)).length;
    },

    settingsFieldIdentity(key, role = 'value') {
      return JSON.stringify([key, role]);
    },

    settingsFieldID(key, role = 'value') {
      return 'settings-field-' + Array.from(this.settingsFieldIdentity(key, role), ch => ch.codePointAt(0).toString(16)).join('-');
    },

    settingsFieldLabel(key) {
      return Object.hasOwn(SETTINGS_FIELD_LABELS, key) ? SETTINGS_FIELD_LABELS[key]
        : key.replace(/_/g, ' ').replace(/^./, ch => ch.toUpperCase());
    },

    settingsFieldCatalogue() {
      const cfg = this.settingsConfig;
      const fields = [];
      const add = (section, key, options = {}) => {
        const field = key.at(-1);
        fields.push({ id: this.settingsFieldIdentity(key), key, section,
          label: section === 'stages' && field === 'prompt' ? 'Prompt' : this.settingsFieldLabel(String(field)),
          help: SETTINGS_FIELD_HELP[key.join('.')] || SETTINGS_FIELD_HELP[section + '.' + field] || '', entity: '',
          configKey: key.join('.'), readonly: false, local: false,
          duration: ['timeout', 'backoff'].includes(field), ...options });
      };
      for (const f of SETTINGS_GENERAL_FIELDS) add('general', [f.key], { label: f.label || this.settingsFieldLabel(f.key), help: f.help, target: 'gen-' + f.key });
      add('general', ['auto_pick_up'], { target: 'gen-auto_pick_up' });
      for (const key of ['summary_model', 'summary_effort']) {
        add('general', [key], { target: 'gen-' + key });
        for (const name of Object.keys(cfg?.[key]?.by || {})) add('general', [key, name], { label: this.settingsFieldLabel(key), help: SETTINGS_FIELD_HELP[key], entity: name, target: 'gen-' + key, reveal: { perAgent: key } });
      }
      for (const f of SETTINGS_ASSISTANT_FIELDS) add('assistant', ['assistant', f.key], { help: f.help, target: 'as-' + f.key, reveal: { advanced: true } });
      for (const key of ['agent', 'model', 'effort', 'autonomy', 'prompt']) add('assistant', ['assistant', key], { label: key === 'agent' ? 'Chat agent' : this.settingsFieldLabel(key), target: 'as-' + key, reveal: { advanced: key === 'prompt' } });
      for (const key of ['enabled', 'name']) add('assistant', ['assistant', 'companion', key], { label: key === 'enabled' ? 'Companion inbox' : 'Companion name', target: 'companion-' + key });
      for (const f of SETTINGS_PLANNOTATOR_FIELDS) add('plannotator', ['plannotator', f.key], { help: f.help, target: 'pl-' + f.key });
      if (cfg?.web.listenHosts != null) add('web', ['web', 'listen_hosts'], { target: 'web-listen_hosts', readonly: true });
      else add('web', ['web', 'host'], { target: 'web-host' });
      add('web', ['web', 'port'], { target: 'web-port' });
      const tokenFromFile = cfg?.web.tokenFile != null;
      const tokenLabel = this.pocketIDAuth ? 'Loopback bearer token' : 'Access token';
      add('web', ['web', 'token'], { target: 'web-token', readonly: tokenFromFile,
        label: tokenLabel + (tokenFromFile ? ' file' : ''),
        ...(this.pocketIDAuth ? { help: 'Optional. Only clients on the daemon host can use this token over loopback.' } : {}),
      });
      for (const key of ['enabled', 'default_statuses', 'default', 'timeout', 'attempts', 'backoff']) add('notifications', ['notifications', key], {
        target: 'notif-' + key,
        help: this.settingsNotificationFields.find(field => field.key === key)?.help || SETTINGS_FIELD_HELP['notifications.' + key] || '',
      });
      add('display', ['display', 'theme'], { configKey: 'web.theme' });
      for (const key of ['pipeline_badges', 'agent_meta', 'terminal_renderer']) add('display', ['display', key], { local: true, configKey: '', label: this.settingsFieldLabel(key),
        ...(key === 'terminal_renderer' ? { aliases: ['WebGL', 'DOM'] } : {}) });
      if (!cfg) return fields;
      for (const group of this.pluginFormsGroups?.() || []) {
        for (const row of group.rows) add('general', row.key, {
          label: row.name, help: row.help, entity: `${group.kind} ${group.label}`, aliases: ['plugin', group.id],
        });
      }
      for (const name of Object.keys(cfg.environment)) add('environment', ['environment', name], { label: 'Environment variable', entity: name });
      for (const name of this.settingsAgentNames()) {
        for (const key of ['binary', 'args', 'effort', 'failure_patterns']) add('agents', ['agents', name, key], { entity: name, readonly: key === 'failure_patterns', reveal: { agent: name }, target: this.settingsFieldID(['agents', name, key]) });
      }
      for (const name of this.settingsStageNames()) {
        for (const key of ['prompt', 'timeout', 'model', 'effort']) {
          add('stages', ['stages', name, key], { entity: name, reveal: { stage: name }, target: this.settingsFieldID(['stages', name, key]) });
          if (key === 'model' || key === 'effort') for (const agent of Object.keys(cfg.stages[name][key].by)) add('stages', ['stages', name, key, agent], { entity: name + ' / ' + agent, label: this.settingsFieldLabel(key), reveal: { stage: name, perAgent: 'stages.' + name + '.' + key }, target: this.settingsFieldID(['stages', name, key]) });
        }
      }
      for (const id of this.settingsProjectIDs()) for (const field of SETTINGS_PROJECT_FIELDS) {
        const { key, label, help } = field;
        const row = cfg.projects[id];
        add('projects', this.settingsProjectKey(id, key), {
          label, help: help || '', entity: row.name || 'New project', configKey: `projects.${row.name}.${key}`,
          aliases: field.choices ? [row[key]] : [], reveal: { project: id },
        });
      }
      for (const name of this.settingsPipelineNames()) (Array.isArray(cfg.pipelines[name]) ? cfg.pipelines[name] : []).forEach((step, index) => {
        for (const key of Object.keys(step)) add('pipelines', ['pipelines', name, String(index), key], { entity: name + ' / step ' + (index + 1), readonly: true, aliases: ['stage', 'agent'].includes(key) ? [step[key]] : [] });
      });
      for (const name of this.settingsNotifChannelNames()) {
        add('notifications', ['notifications', 'channels', name], { label: 'Notification channel', entity: name });
        for (const key of Object.keys(cfg.notifications.channels[name])) {
          if (key === 'with') continue;
          if (key === 'headers') {
            for (const header of this.settingsNotifHeaderKeys(cfg.notifications.channels[name])) add('notifications', ['notifications', 'channels', name, 'headers', header], { label: 'HTTP header', entity: name + ' / ' + header, reveal: { channel: name } });
          } else add('notifications', ['notifications', 'channels', name, key], { entity: name, reveal: { channel: name } });
        }
      }
      for (const name of new Set([...SETTINGS_BUILTIN_STATUSES, ...cfg.statuses])) add('statuses', ['statuses', name], { entity: name, label: name.replace(/_/g, ' '), readonly: SETTINGS_BUILTIN_STATUSES.includes(name) });
      return fields;
    },

    settingsSearchResults() {
      const query = this.settingsQuery.trim().toLocaleLowerCase();
      if (!query) return [];
      return this.settingsFieldCatalogue().filter(field =>
        [field.label, field.help, field.configKey, field.entity, field.section, ...(field.aliases || [])]
          .join('\n').toLocaleLowerCase().includes(query));
    },

    settingsFieldIssue(target) {
      return this.settingsClientIssues().filter(issue => {
        const [group, name, field] = issue.key;
        const fixed = issue.key.length === 1 ? 'gen-' + group
          : group === 'assistant' && name === 'companion' ? 'companion-' + field
          : ({ assistant: 'as-', plannotator: 'pl-', notifications: 'notif-', web: 'web-' })[group] + name;
        const stage = group === 'stages' && issue.key.length === 3 ? 'stage-' + field + '-' + name : '';
        return issue.id === target || this.settingsFieldID(issue.key) === target || fixed === target || stage === target;
      }).map(issue => issue.message).join(' ');
    },

    settingsMobileConfigName() {
      return (this.configCache?.config_path || '').split(/[\\/]/).pop();
    },

    settingsLimitStepValue(field, step) {
      const raw = this.settingsConfig?.general[field.key]?.trim() || '';
      // Zero and unset both use the daemon's default. Leave malformed drafts
      // alone: the editable input and existing validation can repair them.
      if (raw && !/^\+?(?:0|[1-9]\d*)$/.test(raw)) return null;
      const value = BigInt(raw || '0') || BigInt(field.placeholder);
      const next = value + BigInt(step);
      if (next < 1n || next > 9223372036854775807n) return null;
      return String(next);
    },

    settingsStepLimit(field, step) {
      if (this.settingsEditsLocked()) return;
      const next = this.settingsLimitStepValue(field, step);
      if (next !== null) this.settingsConfig.general[field.key] = next;
    },

    async settingsMobileFocusHeading() {
      await new Promise(resolve => this.$nextTick(resolve));
      if (!this.isMobile || this.currentView !== 'settings' || this.settingsGuard) return;
      const heading = document.getElementById('settings-page-title');
      if (!heading) return;
      heading.closest('.routed-form-scroll')?.scrollTo(0, 0);
      heading.focus({ preventScroll: true });
    },

    async settingsMobileShowList() {
      this.closeAgentPicker?.(false);
      if (this.settingsQuery || this.settingsField) {
        await this.settingsNavigate(this.settingsSection, { mobileList: true, replace: true });
      } else this.settingsMobileListOpen = true;
      await this.settingsMobileFocusHeading();
    },

    async settingsMobileOpenSection(section) {
      if (await this.settingsNavigate(section) === false) return;
      await this.settingsMobileFocusHeading();
    },

    settingsNavigate(section, options = {}) {
      this.closeAgentPicker?.(false);
      ++this._settingsRevealSeq;
      this.settingsRevealMessage = '';
      this.settingsSection = SETTINGS_SECTIONS.some(s => s.key === section) ? section : 'general';
      if (Object.hasOwn(options, 'query')) this.settingsQuery = options.query;
      else this.settingsQuery = '';
      this.settingsField = options.field || '';
      const destination = { view: 'settings', ticketId: null, settingsSection: this.settingsSection,
        settingsQuery: this.settingsQuery, settingsField: this.settingsField, replace: !!options.replace };
      if (options.mobileList) destination.settingsMobileList = true;
      return this.navigateDestination ? this.navigateDestination(destination) : undefined;
    },

    async settingsApplyRoute(route, navigation) {
      this.closeAgentPicker?.(false);
      this.settingsMobileListOpen = this.isMobile && (route.settingsMobileList || !route.settingsSection);
      ++this._settingsRevealSeq;
      this.settingsRevealMessage = '';
      if (route.settingsField && navigation === this._navigationSeq) await this.settingsRevealField(route.settingsField, false, navigation);
    },

    settingsQueryChanged() {
      ++this._settingsRevealSeq;
      this.settingsNavigate(this.settingsSection, { query: this.settingsQuery, replace: true,
        mobileList: this.isMobile && this.settingsMobileListOpen });
    },

    async settingsRevealField(id, navigate = true, navigation = this._navigationSeq) {
      if (this.settingsGuard || navigation !== this._navigationSeq) return;
      const field = this.settingsFieldCatalogue().find(f => f.id === id);
      if (!field) {
        this.settingsQuery = '';
        this.settingsRevealMessage = 'This setting is no longer available. Choose a setting in this section.';
        return;
      }
      if (navigate && this.navigateDestination) return this.settingsNavigate(field.section, { field: id });
      if (navigate) await this.settingsNavigate(field.section, { field: id });
      this.settingsQuery = '';
      this.settingsSection = field.section;
      const sequence = ++this._settingsRevealSeq;
      if (field.reveal?.stage) this.settingsOpenStage = field.reveal.stage;
      if (field.reveal?.agent) this.settingsAgentsReveal(field.reveal.agent);
      if (field.reveal?.project) this.settingsOpenProject = field.reveal.project;
      await new Promise(resolve => this.$nextTick(resolve));
      if (sequence !== this._settingsRevealSeq || navigation !== this._navigationSeq || this.settingsGuard || this._appDestroyed ||
          this.currentView !== 'settings' || this.settingsSection !== field.section) return;
      let targetID = this.settingsFieldID(field.key);
      if (!document.getElementById(targetID)) targetID = field.target || targetID;
      if (field.readonly && !document.getElementById(targetID)) {
        targetID = this.settingsFieldID(field.key.slice(0, field.section === 'pipelines' ? 3 : 2));
      }
      if (field.key[0] === 'default_agent' || field.id === this.settingsFieldIdentity(['assistant', 'agent'])) {
        const host = field.section === 'general' ? 'settings-default' : 'settings-assistant';
        targetID = this._agentPickerPopoverSupported ? this.agentPickerTriggerID(host) : this.agentPickerFallbackID(host);
      }
      const channel = field.reveal?.channel;
      if (channel) {
        const key = field.key[3];
        if (['chat_id', 'channel', 'url', 'method', 'headers'].includes(key) && !this.settingsNotifHasField(this.settingsNotifChannel(channel).type, key)) {
          targetID = this.settingsFieldID(['notifications', 'channels', channel, 'type']);
          this.settingsRevealMessage = 'Choose the matching channel type to use this setting. The current type has not changed.';
        } else if (['secret_env', 'secret_file'].includes(key) && this.settingsNotifSecretMode(channel) !== (key === 'secret_env' ? 'env' : 'file')) {
          targetID = this.settingsFieldID(['notifications', 'channels', channel, 'secret_source']);
          this.settingsRevealMessage = 'Choose the matching credential source to use this setting. The current source has not changed.';
        }
      }
      let target = document.getElementById(targetID);
      if (field.reveal?.perAgent && this.settingsPerAgent(field.reveal.perAgent).mode !== 'per_agent') {
        const base = document.getElementById(field.target);
        target = base?.parentElement?.parentElement?.querySelector('[data-settings-mode="per_agent"]') || target;
        this.settingsRevealMessage = 'Per-agent overrides are inactive. Use the mode chooser to enable them. No values have changed.';
      }
      if (target?.disabled && !this.settingsSaving) {
        target = target.parentElement?.parentElement?.querySelector('button:not(:disabled)') || target;
        this.settingsRevealMessage = 'This value is inactive in the selected mode. Use the mode chooser to change it.';
      }
      if (!target) {
        target = document.getElementById('settings-section-' + field.section);
        this.settingsRevealMessage ||= field.readonly ? 'Read-only setting. Edit config.yaml to change it.' : 'This control is not active. Choose its mode or source in this section.';
      }
      if (!target) return;
      for (let parent = target.parentElement; parent; parent = parent.parentElement) if (parent.tagName === 'DETAILS') parent.open = true;
      await new Promise(resolve => this.$nextTick(resolve));
      // Alpine defers x-show until an animation frame, after $nextTick.
      if (target.getClientRects?.().length === 0) {
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      }
      if (sequence !== this._settingsRevealSeq || navigation !== this._navigationSeq || this.settingsGuard || this._appDestroyed ||
          this.currentView !== 'settings' || this.settingsSection !== field.section || target.getClientRects?.().length === 0) return;
      target.scrollIntoView?.({ block: 'center' });
      target.focus?.({ preventScroll: true });
    },

    // ---- search ------------------------------------------------------------

    settingsSectionMatches(key) {
      return !this.settingsQuery.trim() || this.settingsSearchResults().some(field => field.section === key);
    },

    // ---- live facts independent of board filters and paging ----------------

    _settingsTicketCounts: null,

    settingsRefreshTicketCounts() {
      if (this.currentView !== 'settings' || !this.boardScoped) return;
      return this.ticketLookupRun('settings-counts', { mode: 'aggregates' }, {
        current: () => this.currentView === 'settings',
        apply: data => { if (data.aggregates) this._settingsTicketCounts = data.aggregates; },
      });
    },

    // Stages a pipeline step hands to this agent.
    settingsAgentStages(name) {
      const cfg = this.settingsConfig;
      if (!cfg) return [];
      const stages = new Set();
      for (const steps of Object.values(cfg.pipelines)) {
        for (const step of (Array.isArray(steps) ? steps : steps.nodes || [])) if (step.agent === name && step.stage) stages.add(step.stage);
      }
      return [...stages].sort();
    },

    settingsStatusCount(status) {
      if (this.boardScoped) return Object.hasOwn(this._settingsTicketCounts?.statuses || {}, status) ? this._settingsTicketCounts.statuses[status] : 0;
      return (this.tickets || []).filter(t => t.kontora && t.status === status).length;
    },

    settingsProjectTickets(name) {
      if (this.boardScoped) {
        return Object.hasOwn(this._settingsTicketCounts?.projects || {}, name)
          ? this._settingsTicketCounts.projects[name] : { total: 0, running: 0 };
      }
      const rows = name ? (this.tickets || []).filter(t => t.project === name) : [];
      return { total: rows.length, running: rows.filter(t => this.executionActive(t)).length };
    },

    // One node of a pipeline's flow diagram. The model and timeout come from
    // the stage the step names, resolved for that step's agent the way
    // config.PerAgent.For would.
    settingsPipelineSteps(name) {
      const cfg = this.settingsConfig;
      if (!cfg) return [];
      if (!Array.isArray(cfg.pipelines[name])) return [];
      return (cfg.pipelines[name] || []).map((step, i) => {
        const stage = cfg.stages[step.stage];
        const kind = this.settingsAgentKindOf(step.agent);
        return {
          index: i,
          stage: step.stage,
          agent: step.agent,
          kind,
          model: stage ? settingsPerAgentFor(stage.model, step.agent, kind) : '',
          timeout: stage ? stage.timeout : '',
          running_status: step.running_status || 'in_progress',
          on_success: step.on_success,
          on_failure: step.on_failure,
          max_retries: step.max_retries,
          running: this.agentRunningCount(step.agent) > 0,
        };
      });
    },

    settingsSectionCount(key) {
      const cfg = this.settingsConfig;
      if (!cfg) return '';
      if (key === 'environment') return Object.keys(cfg.environment).length;
      if (key === 'agents') return Object.keys(cfg.agents).length;
      if (key === 'stages') return Object.keys(cfg.stages).length;
      if (key === 'pipelines') return Object.keys(cfg.pipelines).length;
      if (key === 'templates') return Object.keys(cfg.templates || {}).length;
      if (key === 'projects') return Object.keys(cfg.projects).length;
      if (key === 'notifications') return Object.keys(cfg.notifications.channels).length;
      if (key === 'statuses') return SETTINGS_BUILTIN_STATUSES.length + cfg.statuses.length;
      return '';
    },

    // ---- navigation guard --------------------------------------------------

    settingsConfirmLeave(destination) {
      if (this.currentView !== 'settings' || !this.settingsNeedsProtection()) return true;
      ++this._settingsRevealSeq;
      this.closeAgentPicker?.(false);
      this.settingsGuardTarget = destination;
      if (this.isMobile && this.sheet) this.closeSheet();
      this.settingsGuard = true;
      return false;
    },

    // The one place currentView changes. Opening Settings loads it; leaving a
    // dirty Settings opens the guard instead of navigating.
    async gotoView(view, navigation = ++this._navigationSeq, destination = view) {
      if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return false;
      if (screenRead && screenRead.view !== view) discardScreenRead();
      if (view === 'bots' && typeof destination === 'string') return this.botsOpen();
      const screen = loadScreen(view);
      let read;
      if (screen) {
        this.screenLoading = navigation;
        try {
          if (!screenRead) prepareScreenRead(this, view);
          await screen;
          if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return false;
          read = screenRead;
          screenRead = null;
        } catch {
          if (navigation === this._navigationSeq && !this._appDestroyed && !this.needsAuth) this.error = 'Could not load this view. Reload the page and try again.';
          return false;
        } finally {
          if (this.screenLoading === navigation) {
            this.screenLoading = null;
            discardScreenRead();
          }
        }
      }
      // A hash change can reach the router before startup has checked access.
      if (view === 'settings' && this.boardScoped && this.loading && !this.configCache) return false;
      if (view !== 'settings' && !this.settingsConfirmLeave(destination)) return false;
      if (this.currentView === 'settings' && view !== 'settings') {
        ++this._settingsRevealSeq;
        this.closeAgentPicker?.(false);
        this.ticketLookupCancel?.('settings-counts');
      }
      if (this.currentView === 'automations' && view !== 'automations') {
        if (!this.automationsConfirmReplace()) return false;
        this.automationsLeave();
      }
      // currentView changes nowhere else, and applyRoute routes even a ticket
      // hash through here, so this one call covers every path out of Stats.
      if (view !== 'board' && this.selectedEpic) {
        if (await this.closeEpic(false) === false) return false;
        if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return false;
      }
      this.mobileBeforeNavigate(view);
      if (this.currentView === 'board' && view !== 'board') {
        this.flushEditSave();
        this._invalidateStageLogs();
        this._activityLoadSeq++;
        this.activityLoading = false;
        this._stopActivityPoll();
        this.closeTerminal();
      }
      if (this.currentView === 'bots' && view !== 'bots') this.botsLeave();
      if (this.currentView === 'stats' && view !== 'stats') this.closeStats();
      if (this.currentView === 'today' && view !== 'today') this.closeToday();
      if (this.currentView === 'archive' && view !== 'archive') this.closeArchive();
      if (view !== 'board' && this.selectedTicket && this.epicIsAgent(this.selectedTicket)) this.closeDetail(false);
      if (view === 'automations') {
        if (this.currentView === 'automations' && typeof destination === 'string') {
          if (await this.automationsBack(false, true) === false || navigation !== this._navigationSeq) return false;
        }
        this.currentView = 'automations';
        await this.automationsOpen(read?.response);
        if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return false;
        this.writeHash();
        return true;
      }
      if (view === 'plugin') { this.currentView = 'plugin'; return true; }
      if (view === 'bots') { this.currentView = 'bots'; return true; }
      if (view === 'assistant' && this.isMobile) {
        this.currentView = 'assistant';
        return true;
      }
      if (view === 'stats') { this.currentView = 'stats'; this.openStats(read); this.writeHash(); return; }
      if (view === 'today') { this.currentView = 'today'; this.openToday(); this.writeHash(); return true; }
      if (view === 'more') { this.currentView = 'more'; void this.mobileLoadMorePage(); this.writeHash(); return; }
      if (view === 'archive') { this.currentView = 'archive'; this.openArchive(); this.writeHash(); return; }
      if (view === 'settings') {
        await this.openSettings(read);
        if (navigation !== this._navigationSeq || this._appDestroyed || this.needsAuth) return false;
        this.writeHash();
        return;
      }
      if (view === 'new') return this.openCreateModal(navigation, destination);
      this.currentView = 'board';
      if (typeof destination === 'string') this.writeHash();
      var retained = this.selectedTicket || this.selectedEpic;
      var returnsToSelection = typeof destination === 'string'
        || (destination.ticketId && this.sameTicket(this.selectedTicket, { id: destination.ticketId, source: destination.source }))
        || (destination.epicId && this.selectedEpic?.id === destination.epicId);
      // Routed returns keep the selected ticket, so selection does not reload its output.
      // Wait until the board has mounted before restarting the retained tab.
      if (retained && returnsToSelection) this.$nextTick(() => {
        if (this.currentView !== 'board' || navigation !== this._navigationSeq
            || retained !== (this.selectedTicket || this.selectedEpic)) return;
        if (this.terminalWanted()) this.openTerminal();
        else if (this.isMobile && this.selectedTicket && this.detailTab === 'logs') {
          var ticket = this.selectedTicket;
          var stage = this.logViewStage || ticket.stage || ticket.history?.at(-1)?.stage;
          this.fetchStageLogs(ticket.id, stage);
        } else if (this.outputTab() === 'activity') {
          var run = this.activityStage === null ? this.activityTarget() : { stage: this.activityStage, run: this.activityRun };
          if (run) this.fetchActivity(run.stage, run.run);
        }
      });
      return true;
    },

    _resumeSettingsDestination(target) {
      if (target?.action === 'sign-out') return this.signOutPocketID();
      if (target?.view === 'board' && target.revealColumn) return this._navigateBoardReveal(target);
      return typeof target === 'object' && target ? this.navigateDestination(target) : this.gotoView(target || 'board');
    },

    settingsGuardDiscard() {
      if (this.settingsSaving) return false;
      this.discardSettings();
      const target = this.settingsGuardTarget;
      this.settingsGuard = false;
      this.settingsGuardTarget = null;
      return this._resumeSettingsDestination(target);
    },

    async settingsGuardSave() {
      if (this.settingsReloadWarning && !this.settingsDirty() && !this._settingsHasDrafts()) return;
      if (this.settingsSaving || !(await this.saveSettings())) return;
      const target = this.settingsGuardTarget;
      this.settingsGuard = false;
      this.settingsGuardTarget = null;
      await this._resumeSettingsDestination(target);
    },
  };
}

function settingsParseYAML(yaml, text) {
  const doc = yaml.parseDocument(text, {
    intAsBigInt: true,
    merge: true,
    lineCounter: new yaml.LineCounter(),
    uniqueKeys: (a, b) => a === b || (yaml.isScalar(a) && yaml.isScalar(b) && a.source === b.source),
  });
  // The YAML serializer treats a Scalar with the string value "<<" as a merge key.
  doc.schema.tags = doc.schema.tags.map(tag => tag.tag === 'tag:yaml.org,2002:merge'
    ? { ...tag, identify: value => typeof value === 'symbol' && value.description === '<<' }
    : tag);
  return doc;
}

// Go decodes YAML scalars in string fields from their spelling, not their JS type.
function settingsYAMLScalarText(node) {
  if (typeof node.value === 'symbol' || node.value == null) return node.value;
  if (typeof node.value === 'string') return node.value;
  if (node.tag === 'tag:yaml.org,2002:binary') return new TextDecoder().decode(node.value);
  return node.source;
}

function settingsYAMLStringView(yaml, doc, mapAsMap = false) {
  const strings = doc.clone();
  yaml.visit(strings, { Scalar(_key, node) { node.value = settingsYAMLScalarText(node); } });
  return strings.toJS({ mapAsMap });
}

function settingsDocumentModel(yaml, doc, readPluginForms) {
  const raw = doc.toJS() || {};
  const strings = settingsYAMLStringView(yaml, doc) || {};
  const web = settingsWebYAML(yaml, doc);
  const model = settingsModel(raw, strings, {
    listenHosts: settingsWebListenHosts(yaml, doc, web),
    ...settingsWebToken(yaml, doc, web),
  });
  model.templates = settingsTemplateTexts(yaml, doc, raw);
  model.pluginEdits = Object.create(null);
  readPluginForms?.(strings);
  return model;
}

const SETTINGS_TEMPLATE_ID = /^[A-Za-z0-9_][A-Za-z0-9_-]*$/;

// Each template's own YAML, comments included. A template that uses an
// alias from elsewhere in the file is shown resolved.
function settingsTemplateTexts(yaml, doc, raw) {
  const out = Object.create(null);
  const templates = doc.get('templates', true);
  if (!yaml.isMap(templates)) return out;
  for (const pair of templates.items) {
    const id = settingsYAMLString(yaml, doc, pair.key);
    if (typeof id !== 'string') continue;
    let text;
    try {
      const part = new yaml.Document();
      part.contents = pair.value;
      text = String(part);
    } catch (_) {
      text = yaml.stringify(raw.templates?.[id] ?? {});
    }
    out[id] = text;
  }
  return out;
}

function settingsTemplateProblem(yaml, text) {
  const part = yaml.parseDocument(text, { prettyErrors: false });
  if (part.errors.length) return 'the YAML does not parse: ' + part.errors[0].message.split('\n')[0];
  if (!yaml.isMap(part.contents)) return 'a template must be a YAML mapping';
  return '';
}

// Replaces templates.<id> with the edited YAML, or removes it.
function settingsApplyTemplate(yaml, doc, id, text) {
  const templates = doc.get('templates', true);
  if (text === undefined) {
    if (yaml.isMap(templates)) templates.delete(id);
    return;
  }
  const problem = settingsTemplateProblem(yaml, text);
  if (problem) throw new Error(`template ${JSON.stringify(id)}: ${problem}`);
  const part = yaml.parseDocument(text);
  if (templates == null || (yaml.isScalar(templates) && templates.value === null)) doc.set('templates', doc.createNode({}));
  else if (!yaml.isMap(templates)) throw new Error('templates must be a literal YAML mapping');
  doc.setIn(['templates', id], part.contents);
}

function settingsYAMLLocation(doc, node) {
  if (!node?.range) return '';
  const { line, col } = doc.options.lineCounter.linePos(node.range[0]);
  return ` at line ${line}, column ${col}`;
}

function settingsIntegerValue(raw) {
  if (raw === '') return null;
  if (/^[-+]?0\d+$/.test(raw)) throw new Error('Edit legacy numeric spellings in the file directly, then reload Settings.');
  return /^[-+]?\d+$/.test(raw) ? BigInt(raw) : raw;
}

function settingsAssertNumericCompatibility(yaml, doc) {
  yaml.visit(doc, { Scalar(_key, node) {
    if (node.type !== 'PLAIN' && node.tag !== 'tag:yaml.org,2002:int') return;
    const source = node.source || '';
    if (/^[-+]?0\d+$/.test(source) ||
        (typeof node.value === 'number' && Number.isInteger(node.value) && !Number.isSafeInteger(node.value))) {
      throw new Error('This numeric spelling cannot be safely saved in the browser. Edit the file directly, then reload Settings.');
    }
  } });
}

function settingsYAMLSpellings(yaml, doc) {
  const spellings = new Map();
  yaml.visit(doc, { Scalar(_key, node) { spellings.set(node, { value: node.value, source: node.source, tag: node.tag }); } });
  return spellings;
}

function settingsCheckYAMLSpellings(yaml, doc, saved, spellings) {
  const check = (prior, node) => {
    if (yaml.isCollection(prior)) {
      if (!yaml.isCollection(node) || prior.items.length !== node.items.length) throw new Error('Saving would change the YAML structure');
      prior.items.forEach((item, i) => check(item, node.items[i]));
    } else if (yaml.isPair(prior)) {
      if (settingsYAMLIsMergeKey(yaml, prior.key) !== settingsYAMLIsMergeKey(yaml, node?.key)) {
        throw new Error(`Saving would change a YAML merge key${settingsYAMLLocation(doc, prior.key)}`);
      }
      check(prior.key, node?.key);
      check(prior.value, node?.value);
    } else {
      const original = spellings.get(prior);
      // Go can decode a plain YAML number as its source text in a string field.
      if (original && Object.is(original.value, prior.value) &&
          (!yaml.isScalar(node) || original.source !== node.source || original.tag !== node.tag)) {
        throw new Error(`Saving would change the spelling of an untouched YAML value${settingsYAMLLocation(doc, prior)}`);
      }
    }
  };
  check(doc.contents, saved.contents);
}

function settingsUsedAnchors(yaml, doc) {
  const used = new Set();
  yaml.visit(doc, { Alias(_key, node) { used.add(node.source); } });
  return used;
}

function settingsAnchorShapes(yaml, doc, used) {
  if (!used.size) return [];
  const shape = node => {
    if (yaml.isScalar(node)) return [node.tag, node.anchor, node.value];
    if (yaml.isPair(node)) return [shape(node.key), shape(node.value)];
    if (yaml.isCollection(node)) return [node.tag, node.anchor, node.items.map(shape)];
    if (yaml.isAlias(node)) return [node.source];
    return node;
  };
  const anchors = [];
  yaml.visit(doc, { Value(_key, node) {
    if (node.anchor && used.has(node.anchor)) anchors.push({ node, shape: shape(node) });
  } });
  return anchors;
}

function settingsCheckAnchorShapes(doc, before, after) {
  const changed = before.find(({ shape }, i) => !settingsEqualYAML(shape, after[i]?.shape));
  if (changed) {
    const { node } = changed;
    throw new Error(`The draft changes shared YAML anchor &${node.anchor}${settingsYAMLLocation(doc, node)}`);
  }
}

function settingsEqualYAML(a, b) {
  if (Object.is(a, b)) return true;
  const type = Object.prototype.toString.call(a);
  if (type === '[object Map]' && Object.prototype.toString.call(b) === type) {
    return a.size === b.size && [...a].every(([key, value]) => b.has(key) && settingsEqualYAML(value, b.get(key)));
  }
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((value, i) => settingsEqualYAML(value, b[i]));
  if (type === '[object Date]' && Object.prototype.toString.call(b) === type) return a.getTime() === b.getTime();
  return false;
}

// Deep copy of the form model. Not structuredClone: settingsConfig and
// settingsBaseline live on the Alpine component, so every read hands back a
// reactive Proxy, and structuredClone throws DataCloneError on a Proxy. The
// model holds strings, numbers, bigints, booleans, null, undefined, arrays and plain objects.
function settingsClone(value) {
  if (Array.isArray(value)) return value.map(settingsClone);
  if (value !== null && typeof value === 'object') {
    // A map keyed by user-supplied names carries no prototype, and copying it
    // onto a plain object would drop a key named after one of its members.
    const out = Object.getPrototypeOf(value) === null ? Object.create(null) : {};
    for (const [k, v] of Object.entries(value)) out[k] = settingsClone(v);
    return out;
  }
  return value;
}

// Which CLI an agent runs, or '' for one kontora knows no flags of. Mirrors
// config.Agent.Kind: a wrapper (nono, op) runs the binary after its "--".
function settingsAgentKind(agent) {
  const base = p => String(p).trim().split('/').pop();
  let binary = base(agent?.binary || '');
  if (binary === 'nono' || binary === 'op') {
    const args = (agent?.args || '').split('\n').filter(a => a !== '');
    const sep = args.indexOf('--');
    if (sep >= 0 && sep + 1 < args.length) binary = base(args[sep + 1]);
  }
  return binary === 'claude' || binary === 'pi' ? binary : '';
}

// A config.PerAgent field — a stage model or effort, or one of the summary_*
// pair — as the form holds it: either one value for every agent, or a map from
// an agent name or an agent kind to a value. Both halves are kept, so flipping
// the toggle and back does not lose what was typed.
function settingsPerAgentModel(raw) {
  const str = v => (v === undefined || v === null ? '' : String(v));
  // A sequence is neither shape PerAgent reads, so it is left as unset rather
  // than rendered as rows keyed 0 and 1, which a save would then write back as
  // a mapping the daemon rejects.
  if (raw !== null && typeof raw === 'object' && !Array.isArray(raw)) {
    // Object.create(null): an agent named after an Object.prototype member is a
    // key like any other here, and `by.__proto__ = 'haiku'` on a plain object
    // reaches the prototype setter and drops the entry.
    const by = Object.create(null);
    for (const [k, v] of Object.entries(raw)) by[k] = str(v);
    return { mode: 'per_agent', any: '', by };
  }
  return { mode: 'any', any: Array.isArray(raw) ? '' : str(raw), by: Object.create(null) };
}

// The entries a save would write: trimmed, empty ones dropped. Per-agent mode
// with no filled row is not a map yet — the bare value still applies — so
// flipping the toggle before filling a row is not an edit and deletes nothing.
function settingsPerAgentEntries(v) {
  const out = Object.create(null);
  if (!v || v.mode !== 'per_agent') return out;
  for (const k of Object.keys(v.by).sort()) {
    const value = String(v.by[k]).trim();
    if (value !== '') out[k] = value;
  }
  return out;
}

// The value one agent resolves to. Mirrors config.PerAgent.For: an exact agent
// name wins over the agent's kind, and a bare value applies to every agent.
function settingsPerAgentFor(v, agentName, kind) {
  const by = settingsPerAgentEntries(v);
  if (Object.hasOwn(by, agentName)) return by[agentName];
  if (kind && Object.hasOwn(by, kind)) return by[kind];
  return Object.keys(by).length ? '' : (v ? v.any.trim() : '');
}

// The string the flat path holds. Change detection compares these strings, so
// the map form carries a header line: a one-key map and a bare value that reads
// like one would otherwise compare equal, and the edit would be reported as no
// change. The single-value input is one line by construction, so a two-line
// string can only come from the map form.
function settingsPerAgentFlat(v) {
  if (!v) return '';
  const by = settingsPerAgentEntries(v);
  const keys = Object.keys(by);
  if (!keys.length) return v.any.trim();
  return ['per agent'].concat(keys.map(k => `  ${k}: ${by[k]}`)).join('\n');
}

// What settingsNodeFor writes: a bare string, a map, or null to delete the key.
function settingsPerAgentValue(v) {
  if (!v) return null;
  const by = settingsPerAgentEntries(v);
  if (Object.keys(by).length) return by;
  return v.any.trim() === '' ? null : v.any.trim();
}

// Editable text stays as strings so inputs can round-trip without coercion.
// failure_patterns keeps its three-valued nil / [] / list shape.
function settingsModel(raw, strings, webConnection) {
  const str = v => (v === undefined || v === null ? '' : String(v));
  const model = {
    general: {},
    environment: Object.create(null),
    agents: Object.create(null),
    stages: Object.create(null),
    pipelines: Object.create(null),
    templates: Object.create(null),
    projects: Object.create(null),
    statuses: (strings.statuses || []).filter(status => status != null && status !== 'human_review'),
    web: { host: str(raw.web?.host), port: str(raw.web?.port), ...webConnection },
    plannotator: {
      binary: str(raw.plannotator?.binary),
      timeout: str(raw.plannotator?.timeout),
      reviews_dir: str(raw.plannotator?.reviews_dir),
    },
    assistant: {
      agent: str(strings.assistant?.agent),
      model: str(raw.assistant?.model),
      effort: str(raw.assistant?.effort),
      workdir: str(raw.assistant?.workdir),
      timeout: str(raw.assistant?.timeout),
      autonomy: str(raw.assistant?.autonomy),
      prompt: str(raw.assistant?.prompt),
      companion: {
        enabled: raw.assistant?.companion?.enabled === true,
        name: str(raw.assistant?.companion?.name) || 'Kotik',
      },
    },
    auto_pick_up: raw.auto_pick_up === undefined || raw.auto_pick_up === null ? true : !!raw.auto_pick_up,
    branchNamingMode: raw.branch_naming?.mode === 'off' ? 'off' : 'slug',
    summary_model: settingsPerAgentModel(strings.summary_model),
    summary_effort: settingsPerAgentModel(strings.summary_effort),
    notifications: {
      // config.applyDefaults: an absent enabled is true.
      enabled: raw.notifications?.enabled === undefined || raw.notifications?.enabled === null
        ? true : !!raw.notifications.enabled,
      timeout: str(raw.notifications?.timeout),
      attempts: str(raw.notifications?.attempts),
      backoff: str(raw.notifications?.backoff),
      default: (strings.notifications?.default || []).filter(name => name != null),
      default_statuses: strings.notifications?.default_statuses == null
        ? null : strings.notifications.default_statuses.filter(name => name != null),
      // Object.create(null) here and on headers below: a channel named after an
      // Object.prototype member is a key like any other, and settingsClone
      // keeps the null prototype.
      channels: Object.create(null),
    },
  };
  for (const [name, ch] of Object.entries(strings.notifications?.channels || {})) {
    model.notifications.channels[name] = settingsNotifChannelModel(ch);
  }
  for (const { key } of SETTINGS_GENERAL_FIELDS) {
    if (key === 'secondary_tickets_dirs') model.general[key] = (raw[key] || []).map(entry => typeof entry === 'string' ? entry : entry?.path).join('\n');
    else model.general[key] = str(key === 'default_agent' ? strings[key] : raw[key]);
  }
  for (const [k, v] of Object.entries(raw.environment || {})) model.environment[k] = str(v);
  for (const [name, agent] of Object.entries(strings.agents || {})) {
    model.agents[name] = {
      binary: str(agent?.binary),
      effort: str(agent?.effort),
      args: (agent?.args || []).map(String).join('\n'),
      failure_patterns: agent?.failure_patterns === undefined || agent?.failure_patterns === null
        ? null
        : agent.failure_patterns.map(String),
    };
  }
  for (const [name, stage] of Object.entries(raw.stages || {})) {
    model.stages[name] = {
      prompt: str(stage?.prompt),
      timeout: str(stage?.timeout),
      model: settingsPerAgentModel(strings.stages?.[name]?.model ?? stage?.model),
      effort: settingsPerAgentModel(strings.stages?.[name]?.effort ?? stage?.effort),
      builtin: false,
    };
  }
  // applyDefaults injects rework when the file declares no stages.rework, and
  // the daemon runs it. Show it, marked, rather than hiding a live stage.
  if (!Object.hasOwn(model.stages, 'rework')) {
    model.stages.rework = {
      prompt: SETTINGS_REWORK_PROMPT,
      timeout: SETTINGS_REWORK_TIMEOUT,
      model: settingsPerAgentModel(undefined),
      effort: settingsPerAgentModel(undefined),
      builtin: true,
    };
  }
  for (const [name, workflow] of Object.entries(strings.pipelines || {})) {
    const steps = Array.isArray(workflow) ? workflow : workflow?.stages;
    if (workflow && !Array.isArray(steps)) {
      model.pipelines[name] = settingsClone(workflow);
      continue;
    }
    model.pipelines[name] = (steps || []).map(s => ({
      stage: str(s?.stage),
      agent: str(s?.agent),
      running_status: str(s?.running_status),
      on_success: str(s?.on_success),
      on_failure: str(s?.on_failure),
      max_retries: str(s?.max_retries) || '0',
    }));
  }
  const projects = Object.entries(strings.projects || {}).sort(([a], [b]) => a.localeCompare(b));
  for (const [name, project] of projects) {
    model.projects[`project:${name}`] = settingsProjectModel(name, project);
  }
  return model;
}

function settingsProjectModel(name, raw) {
  const row = { name, hasHooks: !!raw?.hooks && Object.keys(raw.hooks).length > 0 };
  for (const { key } of SETTINGS_PROJECT_FIELDS) {
    if (key === 'name') continue;
    if (key === 'notify' || key === 'notify_channels') row[key] = raw?.[key] == null ? null : raw[key].filter(value => value != null);
    else row[key] = String((key === 'branch_naming.mode' ? raw?.branch_naming?.mode : raw?.[key]) ?? '');
  }
  return row;
}

function settingsProjectPlans(cfg, baseline) {
  if (!cfg || !baseline) return [];
  const ids = new Set([...Object.keys(baseline.projects), ...Object.keys(cfg.projects)]);
  const plans = [];
  for (const id of ids) {
    const before = baseline.projects[id];
    const after = cfg.projects[id];
    const keys = before && after
      ? SETTINGS_PROJECT_FIELDS.map(({ key }) => key).filter(key => !settingsEqualYAML(before[key], after[key]))
      : [''];
    if (keys.length) plans.push({ id, before, after, keys });
  }
  return plans;
}

function settingsProjectChanges(cfg, baseline) {
  return settingsProjectPlans(cfg, baseline).flatMap(({ id, before, after, keys }) => keys.map(key => ({ id, before, after, key })));
}

function settingsProjectChangePath({ before, after, key }) {
  return `projects[${JSON.stringify((after || before).name)}]${key ? '.' + key : ''}`;
}

function settingsProjectDiffValue(row, key) {
  if (!row) return '';
  const value = field => Array.isArray(row[field]) ? JSON.stringify(row[field]) : row[field] ?? '';
  if (key) return key === 'name' ? JSON.stringify(row[key]) : value(key);
  return [JSON.stringify(row.name) + ':', ...SETTINGS_PROJECT_FIELDS.filter(({ key }) => key !== 'name' && value(key) !== '')
    .map(({ key }) => `  ${key}: ${value(key)}`), ...(row.hasHooks ? ['  hooks: (lifecycle hooks)'] : [])].join('\n');
}

function settingsProjectValue(row, key) {
  const v = row[key];
  return v === '' || (key === 'notify_channels' && !v?.length) ? null : v;
}

function settingsProjectEntry(row) {
  const entry = new Map();
  for (const { key } of SETTINGS_PROJECT_FIELDS) {
    const v = settingsProjectValue(row, key);
    if (key === 'name' || v == null) continue;
    if (key === 'branch_naming.mode') entry.set('branch_naming', new Map([['mode', v]]));
    else entry.set(key, v);
  }
  return entry;
}

function settingsExpectedProjects(raw, plans) {
  const projects = new Map(raw ?? []);
  for (const { before } of plans) if (before) projects.delete(before.name);
  for (const { before, after, keys } of plans) {
    if (!after) continue;
    const entry = before ? new Map(raw.get(before.name)) : settingsProjectEntry(after);
    for (const key of keys) {
      if (!key || key === 'name') continue;
      const value = settingsProjectValue(after, key);
      if (key === 'branch_naming.mode') {
        const naming = new Map(entry.get('branch_naming') ?? []);
        if (value == null) naming.delete('mode');
        else naming.set('mode', value);
        entry.set('branch_naming', naming);
      } else if (value == null) entry.delete(key);
      else entry.set(key, value);
    }
    projects.set(after.name, entry);
  }
  return projects;
}

function settingsCheckProjects(expected, actual) {
  for (const name of new Set([...expected.keys(), ...actual.keys()])) {
    const before = expected.get(name), after = actual.get(name);
    if (settingsEqualYAML(before, after)) continue;
    const at = `project ${JSON.stringify(name)}`;
    if (Object.prototype.toString.call(before) === '[object Map]' && Object.prototype.toString.call(after) === '[object Map]') {
      const field = [...new Set([...before.keys(), ...after.keys()])].find(key => !settingsEqualYAML(before.get(key), after.get(key)));
      throw new Error(`The draft changes ${at} field ${field} through a YAML merge or alias`);
    }
    throw new Error(`The draft changes ${at} through a YAML merge or alias`);
  }
}

function settingsAssertProjectReferences(cfg, saved) {
  for (const project of Object.values(cfg.projects)) {
    const row = saved.get('projects')?.get(project.name);
    const at = `project ${JSON.stringify(project.name)}`;
    for (const [key, group] of [['pipeline', 'pipelines'], ['epic_child_pipeline', 'pipelines'], ['agent', 'agents'], ['notify_channels', 'notifications']]) {
      const wanted = key === 'notify_channels' ? (project[key] || []) : [project[key]].filter(Boolean);
      if (!wanted.length) continue;
      const actual = key === 'notify_channels' ? (row?.get(key) || []).filter(name => name != null) : [row?.get(key)];
      if (!settingsEqualYAML(wanted, actual)) throw new Error(`The ${key} reference shown for ${at} does not match its literal YAML value`);
      const targets = key === 'notify_channels' ? saved.get(group)?.get('channels') : saved.get(group);
      if (wanted.some(name => (key !== 'notify_channels' || name !== SETTINGS_NOTIFY_NONE) && !targets?.has(name))) {
        throw new Error(`The ${key} reference for ${at} has no matching literal key in ${group}`);
      }
    }
  }
}

function settingsCheckProjectReplacement(yaml, doc, node, at) {
  if (node) yaml.visit(node, { Value(_key, value) {
    if (value.anchor) throw new Error(`${at}: edit would remove YAML anchor &${value.anchor}${settingsYAMLLocation(doc, value)}`);
  } });
}

function settingsYAMLTarget(yaml, doc, node) {
  return yaml.isAlias(node) ? node.resolve(doc) : node;
}

function settingsYAMLString(yaml, doc, node) {
  node = settingsYAMLTarget(yaml, doc, node);
  return yaml.isScalar(node) ? settingsYAMLScalarText(node) : undefined;
}

// go-yaml resolves ! << as a merge, but the browser serializer may quote it.
function settingsYAMLIsMergeKey(yaml, key) {
  return yaml.isScalar(key) && key.source === '<<' &&
    (typeof key.value === 'symbol' || (key.tag === '!' && key.type === 'PLAIN'));
}

// Keep the winning pairs by Go's string key spelling, before JS can coerce keys
// such as 1.0 and 1 to the same property. Explicit keys beat merges.
function settingsYAMLMapping(yaml, doc, node, inheritedOnly = false, seen = new Set()) {
  const out = new Map();
  node = settingsYAMLTarget(yaml, doc, node);
  if (!yaml.isMap(node) || seen.has(node)) return out;
  seen.add(node);
  if (!inheritedOnly) {
    for (const pair of node.items) {
      if (settingsYAMLIsMergeKey(yaml, pair.key)) continue;
      const target = settingsYAMLTarget(yaml, doc, pair.key);
      const key = typeof target?.value === 'symbol' ? target.source : settingsYAMLString(yaml, doc, target);
      if (typeof key === 'string') out.set(key, pair);
    }
  }
  for (const pair of node.items) {
    if (!settingsYAMLIsMergeKey(yaml, pair.key)) continue;
    const source = settingsYAMLTarget(yaml, doc, pair.value);
    for (const merge of yaml.isSeq(source) ? source.items : [source]) {
      for (const [key, inherited] of settingsYAMLMapping(yaml, doc, merge, false, seen)) {
        if (!out.has(key)) out.set(key, inherited);
      }
    }
  }
  return out;
}

function settingsWebYAML(yaml, doc) {
  const web = settingsYAMLMapping(yaml, doc, doc.contents).get('web')?.value;
  return settingsYAMLMapping(yaml, doc, web);
}

function settingsWebListenHosts(yaml, doc, web) {
  const node = settingsYAMLTarget(yaml, doc, web.get('listen_hosts')?.value);
  if (!node || (yaml.isScalar(node) && node.value === null)) return null;
  // An empty or malformed list is not the default single-host listener.
  return yaml.isSeq(node) ? node.items.map(item => {
    const target = settingsYAMLTarget(yaml, doc, item);
    return typeof target?.value === 'symbol' ? target.source : settingsYAMLString(yaml, doc, target) ?? '';
  }) : [];
}

function settingsWebToken(yaml, doc, web) {
  const token = settingsYAMLTarget(yaml, doc, web.get('token')?.value);
  if (yaml.isMap(token) && token.items.length === 1) {
    const [pair] = token.items;
    if (settingsYAMLString(yaml, doc, pair.key) === 'file') {
      return { token: '', tokenFile: settingsYAMLString(yaml, doc, pair.value) ?? null };
    }
  }
  const literal = typeof token?.value === 'symbol' ? token.source : settingsYAMLString(yaml, doc, token);
  return { token: literal ?? '', tokenFile: null };
}

function settingsApplyProjects(yaml, doc, plans) {
  if (!plans.length) return;
  const original = doc.get('projects', true);
  if (yaml.isAlias(original)) throw new Error(`The projects mapping is a YAML alias${settingsYAMLLocation(doc, original)}`);
  if (original && !yaml.isMap(original) && (!yaml.isScalar(original) || original.value !== null)) {
    throw new Error('Projects must be a YAML mapping');
  }
  const projects = yaml.isMap(original) ? original : doc.createNode({});
  if (projects !== original) {
    settingsCheckProjectReplacement(yaml, doc, original, 'projects');
    settingsCopyYAMLComments(original, projects);
    doc.set('projects', projects);
  }
  const pairs = new Map(projects.items.map(pair => [settingsYAMLString(yaml, doc, pair.key), pair]));
  for (const { before, after, keys } of plans) {
    if (!before) continue;
    const at = `project ${JSON.stringify(before.name)}`;
    const pair = pairs.get(before.name);
    if (!pair) throw new Error(`${at} is inherited through a YAML merge, with no matching literal key in projects`);
    if (yaml.isAlias(pair.value)) throw new Error(`${at} is declared with a YAML alias${settingsYAMLLocation(doc, pair.value)}`);
    if (!yaml.isMap(pair.value)) throw new Error(`${at} must be a YAML mapping`);
    if (!after) {
      settingsCheckProjectReplacement(yaml, doc, pair, at);
      projects.items.splice(projects.items.indexOf(pair), 1);
      continue;
    }
    for (const key of keys) {
      if (key === 'name') {
        if (!yaml.isScalar(pair.key)) throw new Error(`Cannot rename ${at}: its literal YAML key is an alias${settingsYAMLLocation(doc, pair.key)}`);
        pair.key.value = after.name;
        if (after.name === '<<') pair.key.type = 'QUOTE_DOUBLE';
        delete pair.key.tag;
        continue;
      }
      const path = key.split('.');
      const parent = path.length > 1 ? pair.value.get(path[0], true) : null;
      if (yaml.isAlias(parent)) throw new Error(`${at} field ${path[0]} is a YAML alias${settingsYAMLLocation(doc, parent)}`);
      const node = pair.value.getIn(path, true);
      const value = settingsProjectValue(after, key);
      if (yaml.isSeq(node) && Array.isArray(value)) {
        const items = node.items.map(item => ({ item, text: settingsYAMLString(yaml, doc, item) }));
        node.items = value.map(text => {
          const i = items.findIndex(x => x.text === text);
          return i < 0 ? doc.createNode(text) : items.splice(i, 1)[0].item;
        });
        for (const { item } of items) settingsCheckProjectReplacement(yaml, doc, item, `${at} field ${key}`);
      } else {
        if (value == null) settingsCheckProjectReplacement(yaml, doc, node, `${at} field ${key}`);
        settingsWriteValue(yaml, doc, pair.value, path, value, settingsCopyYAMLComments);
      }
    }
  }
  for (const { before, after } of plans) {
    if (!before) {
      const entry = Object.fromEntries(settingsProjectEntry(after));
      if (entry.branch_naming) entry.branch_naming = Object.fromEntries(entry.branch_naming);
      projects.set(after.name, doc.createNode(entry));
    }
  }
}

function settingsCopyYAMLComments(from, to) {
  if (!from) return;
  for (const key of ['comment', 'commentBefore', 'spaceBefore']) if (from[key] !== undefined) to[key] = from[key];
  if (from.flow !== undefined) to.flow = from.flow;
}

// Keep each type's form values so switching back does not lose typed input.
function settingsNotifChannelModel(raw) {
  const str = v => (v === undefined || v === null ? '' : String(v));
  const headers = Object.create(null);
  for (const [k, v] of Object.entries(raw?.headers || {})) headers[k] = str(v);
  return {
    type: str(raw?.type),
    secret_env: str(raw?.secret_env),
    secret_file: str(raw?.secret_file),
    chat_id: str(raw?.chat_id),
    channel: str(raw?.channel),
    url: str(raw?.url),
    method: str(raw?.method),
    headers,
  };
}

// The plugin catalog matches slash types exactly.
function settingsNotifType(type) {
  return type.includes('/') ? type : type.trim();
}

// Trim and omit empty editable scalars. Leave the channel's YAML with node alone.
function settingsNotifChannelValue(ch) {
  const out = {};
  const type = settingsNotifType(ch.type);
  if (type) out.type = type;
  for (const key of ['secret_env', 'secret_file']) {
    if (ch[key].trim()) out[key] = ch[key].trim();
  }
  if (type.includes('/')) return out;
  const spec = SETTINGS_NOTIFY_TYPES.find(t => t.key === type);
  for (const key of (spec ? spec.fields : SETTINGS_NOTIFY_FIELDS)) {
    if (key === 'headers') continue;
    if (ch[key].trim()) out[key] = ch[key].trim();
  }
  if (!spec || spec.fields.includes('headers')) {
    const headers = {};
    for (const k of Object.keys(ch.headers).sort()) {
      if (k.trim()) headers[k.trim()] = ch.headers[k];
    }
    if (Object.keys(headers).length) out.headers = headers;
  }
  return out;
}

// The generated form tracks changes under with separately.
function settingsNotifChannelFlat(ch) {
  if (!ch) return '';
  const value = settingsNotifChannelValue(ch);
  const lines = [];
  for (const [k, v] of Object.entries(value)) {
    if (k === 'headers') {
      lines.push('headers');
      for (const hk of Object.keys(v)) lines.push(`  ${hk}: ${v[hk]}`);
      continue;
    }
    lines.push(`${k}: ${v}`);
  }
  return lines.join('\n');
}

// path -> string for every YAML-backed field. Display preferences are absent by
// construction: they live in localStorage and never enter the file.
function settingsFlatten(cfg) {
  const out = {};
  if (!cfg) return out;
  for (const f of SETTINGS_GENERAL_FIELDS) out[f.key] = cfg.general[f.key];
  out.auto_pick_up = cfg.auto_pick_up ? 'true' : 'false';
  out.summary_model = settingsPerAgentFlat(cfg.summary_model);
  out.summary_effort = settingsPerAgentFlat(cfg.summary_effort);
  for (const [k, v] of Object.entries(cfg.environment)) out[`environment.${k}`] = v;
  for (const [id, text] of Object.entries(cfg.templates || {})) out[`templates.${id}`] = text;
  for (const [name, agent] of Object.entries(cfg.agents)) {
    out[`agents.${name}.binary`] = agent.binary;
    out[`agents.${name}.effort`] = agent.effort;
    out[`agents.${name}.args`] = agent.args;
  }
  for (const [name, stage] of Object.entries(cfg.stages)) {
    out[`stages.${name}.prompt`] = stage.prompt;
    out[`stages.${name}.timeout`] = stage.timeout;
    out[`stages.${name}.model`] = settingsPerAgentFlat(stage.model);
    out[`stages.${name}.effort`] = settingsPerAgentFlat(stage.effort);
  }
  out['web.host'] = cfg.web.host;
  out['web.port'] = cfg.web.port;
  if (cfg.web.tokenFile === null) out['web.token'] = cfg.web.token;
  out['plannotator.binary'] = cfg.plannotator.binary;
  out['plannotator.timeout'] = cfg.plannotator.timeout;
  out['plannotator.reviews_dir'] = cfg.plannotator.reviews_dir;
  for (const f of SETTINGS_ASSISTANT_KEYS) out[`assistant.${f}`] = cfg.assistant[f];
  out['assistant.companion.enabled'] = cfg.assistant.companion.enabled ? 'true' : 'false';
  out['assistant.companion.name'] = cfg.assistant.companion.name;
  out.statuses = cfg.statuses.join('\n');
  out['notifications.enabled'] = cfg.notifications.enabled ? 'true' : 'false';
  out['notifications.timeout'] = cfg.notifications.timeout;
  out['notifications.attempts'] = cfg.notifications.attempts;
  out['notifications.backoff'] = cfg.notifications.backoff;
  out['notifications.default'] = cfg.notifications.default.join('\n');
  // Missing is not Off: selecting Off from an unset preference must be dirty.
  out['notifications.default_statuses'] = cfg.notifications.default_statuses == null
    ? '' : JSON.stringify(cfg.notifications.default_statuses);
  // One path per channel, not one per field. A removed channel is then a single
  // deletion of its node: deleting field by field would leave `name: {}`, which
  // config.Validate rejects for having no type.
  for (const [name, ch] of Object.entries(cfg.notifications.channels)) {
    out[`notifications.channels.${name}`] = settingsNotifChannelFlat(ch);
  }
  return out;
}

function settingsChangedPaths(cfg, baseline) {
  const now = settingsFlatten(cfg);
  const was = settingsFlatten(baseline);
  const paths = new Set([...Object.keys(now), ...Object.keys(was)]);
  const changed = [];
  for (const p of paths) {
    // Removing a baseline environment key is an edit even for an empty value.
    // A newly added blank row, however, is still unfinished rather than a write.
    const a = now[p] === undefined ? '' : now[p];
    const b = was[p] === undefined ? '' : was[p];
    if (a !== b || (p.startsWith('environment.') && Object.hasOwn(was, p) && !Object.hasOwn(now, p))) changed.push(p);
  }
  return changed.sort();
}

// Line diff for one path. Enough for prompt edits and needs no library: skip
// the shared head and tail, emit the differing middles, keep one context line
// on each side.
function settingsDiffLines(before, after) {
  const a = String(before).split('\n');
  const b = String(after).split('\n');
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;

  const lines = [];
  if (head > 0) lines.push({ kind: 'context', text: a[head - 1] });
  for (let i = head; i < a.length - tail; i++) lines.push({ kind: 'del', text: a[i] });
  for (let i = head; i < b.length - tail; i++) lines.push({ kind: 'add', text: b[i] });
  if (tail > 0) lines.push({ kind: 'context', text: a[a.length - tail] });
  return lines;
}

// Write the changed paths back into the parsed document. An existing scalar is
// mutated in place so its parsed style survives — a | block prompt stays a |
// block and keeps its trailing comment.
function settingsApply(yaml, doc, cfg, baseline, resolved) {
  for (const path of settingsWritePaths(doc, cfg, baseline)) {
    if (path.startsWith('templates.')) {
      const id = path.slice('templates.'.length);
      settingsApplyTemplate(yaml, doc, id, Object.hasOwn(cfg.templates, id) ? cfg.templates[id] : undefined);
      continue;
    }
    if (path === 'secondary_tickets_dirs') {
      settingsApplySecondaryFolders(yaml, doc, path, cfg.general[path], resolved?.get(path));
      continue;
    }
    const { keys, value } = settingsNodeFor(path, cfg);
    if (keys[0] === 'notifications' && keys[1] === 'channels') {
      settingsApplyNotifChannel(yaml, doc, keys[2], value, baseline.notifications.channels[keys[2]]);
      continue;
    }
    if (keys[0] === 'agents') {
      const parent = doc.get('agents', true);
      const name = keys[1];
      const pair = yaml.isMap(parent) && parent.items.find(pair => settingsYAMLString(yaml, doc, pair.key) === name);
      if (pair && (!yaml.isScalar(pair.key) || pair.key.value !== name)) {
        throw new Error(`The displayed name ${JSON.stringify(name)} cannot be edited through its literal YAML key${settingsYAMLLocation(doc, pair.key)}`);
      }
    }
    if (value !== null && typeof value === 'object' && !Array.isArray(value)) {
      settingsOpenPath(yaml, doc, doc, keys);
      settingsApplyMap(yaml, doc, keys, value);
    } else settingsWriteValue(yaml, doc, doc, keys, value);
  }
}

function settingsPluginChanges(cfg) {
  return Object.values(cfg?.pluginEdits || {}).flat();
}

function settingsPluginPath({ key }) {
  return key.map((part, i) => typeof part === 'number' ? `[${part}]`
    : /^[A-Za-z_][\w-]*$/.test(part) ? (i ? '.' : '') + part : `[${JSON.stringify(part)}]`).join('');
}

function settingsApplyPluginEdit(yaml, doc, edit) {
  const { key, value, order } = edit;
  if (edit.issue) throw new Error(edit.issue);
  // Creating a literal mapping over an inherited one hides every sibling.
  // Refuse ambiguous paths instead of writing to a different instance.
  let node = doc.contents;
  for (const part of key) {
    if (yaml.isMap(node)) {
      const pair = settingsYAMLMapping(yaml, doc, node).get(part);
      if (pair && (!node.items.includes(pair) || pair.key.value !== part)) {
        throw new Error(`${settingsPluginPath(edit)} needs a literal YAML key`);
      }
      node = pair?.value;
    } else if (yaml.isSeq(node) && typeof part === 'number') node = node.items[part];
    else if (node == null || (yaml.isScalar(node) && node.value === null)) break;
    else throw new Error(`Unexpected YAML structure at ${settingsPluginPath(edit)}`);
    if (yaml.isAlias(node)) throw new Error(`${settingsPluginPath(edit)} uses a YAML alias`);
  }
  if (order) {
    if (!yaml.isSeq(node)) {
      settingsWriteValue(yaml, doc, doc, key, [], settingsCopyYAMLComments);
      node = doc.getIn(key, true);
    }
    node.items = value.map(i => i == null ? doc.createNode(null) : node.items[i]);
    return;
  }
  settingsWriteValue(yaml, doc, doc, key, value, settingsCopyYAMLComments);
  // Go also recognizes dates and legacy numbers where the browser sees text.
  if (typeof value === 'string') {
    const scalar = doc.getIn(key, true);
    if (!scalar.type || scalar.type === 'PLAIN') scalar.type = 'QUOTE_DOUBLE';
  }
}

function settingsApplyNotifChannel(yaml, doc, name, value, baseline) {
  const at = `notifications.channels ${JSON.stringify(name)}`;
  if (doc.get('notifications') == null) {
    settingsWriteValue(yaml, doc, doc, ['notifications'], {}, settingsCopyYAMLComments);
  }
  const notifications = doc.get('notifications', true);
  if (!yaml.isMap(notifications)) throw new Error('The notifications section must be a literal YAML mapping');

  // Use the effective map. A new literal channels key would hide merged siblings.
  const channelsPair = settingsYAMLMapping(yaml, doc, notifications).get('channels');
  let channels = settingsYAMLTarget(yaml, doc, channelsPair?.value);
  if (!channels || (yaml.isScalar(channels) && channels.value === null)) {
    const replacement = doc.createNode({});
    settingsCopyYAMLComments(channelsPair?.value, replacement);
    notifications.set('channels', replacement);
    channels = replacement;
  }
  if (!yaml.isMap(channels)) throw new Error('The notification channels must be a YAML mapping');

  const pair = settingsYAMLMapping(yaml, doc, channels).get(name);
  if (value === null) {
    if (!channels.items.includes(pair) || settingsYAMLMapping(yaml, doc, channels, true).has(name)) {
      throw new Error(`${at} cannot be removed because a YAML merge supplies it`);
    }
    channels.items.splice(channels.items.indexOf(pair), 1);
    return;
  }
  if (!pair) { channels.set(name, doc.createNode(value)); return; }
  const channel = settingsYAMLTarget(yaml, doc, pair.value);
  if (!yaml.isMap(channel)) throw new Error(`${at} must be a YAML mapping`);

  const literals = new Map(channel.items.map(pair => [settingsYAMLString(yaml, doc, pair.key), pair]));
  const inherited = settingsYAMLMapping(yaml, doc, channel, true);
  const before = baseline ? settingsNotifChannelValue(baseline) : {};
  // Keep the channel's original with node to preserve YAML types, comments and aliases.
  for (const key of new Set([...Object.keys(before), ...Object.keys(value)])) {
    const draft = Object.hasOwn(value, key) ? value[key] : undefined;
    if (JSON.stringify(before[key]) === JSON.stringify(draft)) continue;
    const literal = literals.get(key);
    // Deleting an override exposes the inherited value. Mask it instead.
    const next = draft ?? (inherited.has(key) ? (key === 'headers' ? {} : '') : undefined);
    if (next === undefined) {
      if (literal) channel.items.splice(channel.items.indexOf(literal), 1);
    } else if (literal) {
      settingsWriteValue(yaml, doc, channel, [literal.key], next, settingsCopyYAMLComments);
    } else {
      channel.set(key, doc.createNode(next));
    }
  }
}

function settingsApplySecondaryFolders(yaml, doc, key, draft, entries) {
  const list = doc.get(key, true);
  const direct = yaml.isSeq(list);
  const original = new Map();
  (entries ?? []).forEach((entry, i) => {
    const path = typeof entry === 'string' ? entry : entry?.get('path');
    if (path == null) return;
    if (!original.has(path)) original.set(path, []);
    original.get(path).push(direct ? list.items[i] : entry);
  });
  const items = draft.split('\n').flatMap(line => {
    // Match the displayed path first: a quoted path can intentionally have
    // surrounding whitespace. Trim only when looking for a new path.
    const path = original.has(line) ? line : line.trim();
    if (!path) return [];
    const entry = original.get(path)?.shift();
    if (entry === undefined) return [doc.createNode(path)];
    // An inherited or aliased list gets a literal override, not a change to
    // the shared list that supplied its values.
    return [direct ? entry : doc.createNode(entry)];
  });
  if (direct) list.items = items;
  else {
    const replacement = doc.createNode(items);
    settingsCopyYAMLComments(list, replacement);
    doc.set(key, replacement);
  }
}

function settingsWriteValue(yaml, doc, root, keys, value, copyComments) {
  // deleteIn throws when an intermediate key is a null scalar, not a collection.
  if (value === null) { if (root.hasIn(keys)) root.deleteIn(keys); return; }
  settingsOpenPath(yaml, doc, root, keys);
  const node = root.getIn(keys, true);
  if (yaml.isScalar(node) && typeof value !== 'object') {
    if (typeof node.value === 'symbol' || (copyComments && node.tag !== 'tag:yaml.org,2002:str')) delete node.tag;
    node.value = value;
  } else if (copyComments) {
    const replacement = doc.createNode(value);
    copyComments(node, replacement);
    root.setIn(keys, replacement);
  } else root.setIn(keys, value);
}

// Write a map (a per-agent model or effort) entry by entry rather than through
// setIn, which would replace the whole mapping node: that drops the comments
// inside it, reorders its keys alphabetically, and — when the map carries an
// anchor another key aliases — leaves the alias dangling, so stringify throws
// and no save can succeed until the file is fixed by hand.
function settingsApplyMap(yaml, doc, keys, value) {
  const node = doc.getIn(keys, true);
  if (!node || !yaml.isMap(node)) { doc.setIn(keys, value); return; }
  for (const item of [...node.items]) {
    const key = yaml.isScalar(item.key) ? String(item.key.value) : String(item.key);
    if (!Object.hasOwn(value, key)) doc.deleteIn([...keys, key]);
  }
  for (const [key, v] of Object.entries(value)) {
    const cur = doc.getIn([...keys, key], true);
    if (cur && yaml.isScalar(cur)) cur.value = v;
    else doc.setIn([...keys, key], v);
  }
}

// The paths one save writes. A stage the file does not declare — the built-in
// rework, or one added here — is written whole. Writing only the edited field
// would create `rework:` with a prompt and no timeout, and a stage with no
// timeout runs unbounded: internal/process starts the timer only above zero.
// Editing only its model or effort is the same case, which is why those two
// trigger it as well.
function settingsWritePaths(doc, cfg, baseline) {
  const paths = settingsChangedPaths(cfg, baseline);
  const extra = new Set();
  for (const path of paths) {
    const stage = /^stages\.(.+)\.(?:prompt|timeout|model|effort)$/.exec(path);
    if (!stage || doc.hasIn(['stages', stage[1]])) continue;
    extra.add(`stages.${stage[1]}.prompt`);
    extra.add(`stages.${stage[1]}.timeout`);
  }
  for (const path of paths) extra.delete(path);
  return paths.concat([...extra]).sort();
}

// setIn cannot descend through a key whose value is null, and `environment:`
// with every entry commented out parses as exactly that. Replace those with an
// empty map, which leaves the key and its comment where they already are.
function settingsOpenPath(yaml, doc, root, keys) {
  for (let i = 1; i < keys.length; i++) {
    const parent = keys.slice(0, i);
    const node = root.getIn(parent, true);
    if (yaml.isScalar(node) && node.value === null) {
      const map = doc.createNode({});
      settingsCopyYAMLComments(node, map);
      root.setIn(parent, map);
    }
  }
}

// The document path and the value to write for one flattened path. Values are
// typed here rather than at the input, so a port stays a number in YAML.
//
// Paths, names (except exact agent references), and durations are trimmed.
// A pasted trailing space survives yaml quoting, so an untrimmed
// `tickets_dir: "~/org/tickets "` reaches the daemon as a directory that does not
// exist. Prompts and environment values are left alone: their whitespace can be deliberate.
function settingsNodeFor(path, cfg) {
  const parts = path.split('.');
  if (path === 'statuses') return { keys: ['statuses'], value: cfg.statuses.slice() };
  if (path === 'auto_pick_up') return { keys: ['auto_pick_up'], value: cfg.auto_pick_up };
  if (path === 'max_concurrent_agents' || path === 'max_concurrent_epic_supervisors') {
    const raw = cfg.general[path].trim();
    // Non-numeric text is written through unchanged so the daemon reports it
    // rather than the client silently dropping the edit.
    return { keys: [path], value: settingsIntegerValue(raw) };
  }
  // Before the general fallthrough below, which reads cfg.general[path]: these
  // two live on the model's top level, not in general.
  if (path === 'summary_model' || path === 'summary_effort') {
    return { keys: [path], value: settingsPerAgentValue(cfg[path]) };
  }
  if (parts.length === 1) {
    const v = path === 'default_agent' ? cfg.general[path] : cfg.general[path].trim();
    return { keys: [path], value: v === '' ? null : v };
  }
  // Before the name/field split below: a channel name can carry dots, and
  // notifications has no per-field paths for one anyway.
  if (path.startsWith('notifications.')) return settingsNotifNodeFor(path, cfg);
  const [group, ...rest] = parts;
  if (group === 'environment') {
    const key = parts.slice(1).join('.');
    return { keys: ['environment', key], value: key in cfg.environment ? cfg.environment[key] : null };
  }
  if (group === 'web') {
    const field = rest[0];
    const v = cfg.web[field].trim();
    if (v === '') return { keys: ['web', field], value: null };
    return { keys: ['web', field], value: field === 'port' ? settingsIntegerValue(v) : v };
  }
  if (group === 'plannotator') {
    const v = cfg.plannotator[rest[0]].trim();
    return { keys: ['plannotator', rest[0]], value: v === '' ? null : v };
  }
  if (group === 'assistant') {
    if (rest[0] === 'companion') {
      const field = rest[1];
      const v = cfg.assistant.companion[field];
      return { keys: ['assistant', 'companion', field], value: field === 'enabled' ? !!v : (v.trim() || null) };
    }
    const field = rest[0];
    // Prompts and exact agent references preserve whitespace.
    const v = field === 'prompt' || field === 'agent' ? cfg.assistant[field] : cfg.assistant[field].trim();
    return { keys: ['assistant', field], value: v === '' ? null : v };
  }
  const name = rest.slice(0, rest.length - 1).join('.');
  const field = rest[rest.length - 1];
  if (group === 'agents') {
    if (field === 'args') {
      const args = cfg.agents[name].args.split('\n').filter(l => l !== '');
      return { keys: ['agents', name, 'args'], value: args.length ? args : null };
    }
    if (field === 'effort') {
      const v = cfg.agents[name].effort.trim();
      return { keys: ['agents', name, 'effort'], value: v === '' ? null : v };
    }
    return { keys: ['agents', name, 'binary'], value: cfg.agents[name].binary.trim() };
  }
  if (group === 'stages') {
    if (field === 'model' || field === 'effort') {
      return { keys: ['stages', name, field], value: settingsPerAgentValue(cfg.stages[name][field]) };
    }
    const v = field === 'timeout' ? cfg.stages[name].timeout.trim() : cfg.stages[name].prompt;
    return { keys: ['stages', name, field], value: v === '' ? null : v };
  }
  throw new Error(`Unknown Settings field: ${path}`);
}

// A channel path carries its editable fields, or null to remove the entry.
function settingsNotifNodeFor(path, cfg) {
  const n = cfg.notifications;
  const field = path.slice('notifications.'.length);
  if (field === 'enabled') return { keys: ['notifications', 'enabled'], value: n.enabled };
  if (field === 'default') {
    return { keys: ['notifications', 'default'], value: n.default.length ? n.default.slice() : null };
  }
  if (field === 'default_statuses') {
    return { keys: ['notifications', 'default_statuses'], value: n.default_statuses == null ? null : n.default_statuses.slice() };
  }
  if (field === 'attempts') {
    const raw = n.attempts.trim();
    // Non-numeric text goes through unchanged, the max_concurrent_agents rule:
    // the daemon reports it rather than the client dropping the edit.
    return { keys: ['notifications', 'attempts'], value: settingsIntegerValue(raw) };
  }
  if (field === 'timeout' || field === 'backoff') {
    const v = n[field].trim();
    return { keys: ['notifications', field], value: v === '' ? null : v };
  }
  const name = field.slice('channels.'.length);
  const ch = n.channels[name];
  return { keys: ['notifications', 'channels', name], value: ch ? settingsNotifChannelValue(ch) : null };
}

// Check editable fields locally. The daemon validates the channel's with mapping.
function settingsNotifChannelErrors(name, ch, spec, collect) {
  const at = `notifications.channels "${name}"`;
  const report = (field, message) => { collect?.(field, message); return [message]; };
  if (name === SETTINGS_NOTIFY_NONE) return report([], `${at}: name is reserved for the opt-out`);
  if (ch.secret_env.trim() && ch.secret_file.trim()) {
    return report(['secret_env'], `${at}: set secret_env or secret_file, not both`);
  }
  const hasSecret = !!(ch.secret_env.trim() || ch.secret_file.trim());
  const type = settingsNotifType(ch.type);
  if (type.includes('/')) {
    if (!spec) return report(['type'], `${at}: unknown type ${JSON.stringify(type)}. Verify the plugin in the config file, then reload the daemon.`);
    if (!spec.optionalSecret && !hasSecret) {
      return report(['secret_env'], `${at}: ${type} requires a credential. Set secret_env to an environment variable name or secret_file to a file path.`);
    }
    return [];
  }
  const types = SETTINGS_NOTIFY_TYPES.map(t => t.key);
  const list = `${types.slice(0, -1).join(', ')} or ${types[types.length - 1]}`;
  switch (type) {
    case 'telegram':
      if (!hasSecret) return report(['secret_env'], `${at}: telegram needs the bot token in secret_env or secret_file`);
      if (!ch.chat_id.trim()) return report(['chat_id'], `${at}: telegram needs chat_id`);
      return [];
    case 'mattermost':
      if (!hasSecret) return report(['secret_env'], `${at}: mattermost needs the incoming-webhook URL in secret_env or secret_file`);
      return [];
    case 'webhook':
      return settingsNotifWebhookErrors(at, ch, report);
    case '':
      return report(['type'], `${at}: type is required (${list})`);
    default:
      return report(['type'], `${at}: unknown type "${type}" (use ${list})`);
  }
}

function settingsNotifWebhookErrors(at, ch, report = (_field, message) => [message]) {
  const url = ch.url.trim();
  if (!url) return report(['url'], `${at}: webhook needs url`);
  // net/url's own scheme grammar, not the URL constructor: url.Parse takes a
  // string with no scheme at all, and the scheme check below is what rejects
  // it, so the two have to agree on what "no scheme" means.
  const m = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(url);
  const scheme = m ? m[1].toLowerCase() : '';
  if (scheme !== 'http' && scheme !== 'https') {
    return report(['url'], `${at}: url "${url}": scheme "${scheme}" is not supported (use http or https)`);
  }
  const method = ch.method.trim();
  if (method && !SETTINGS_NOTIFY_METHODS.includes(method.toUpperCase())) {
    return report(['method'], `${at}: method "${method}" is not supported (use ${SETTINGS_NOTIFY_METHODS.join(', ')})`);
  }
  // net/http canonicalizes a header name when it sets it, so two names that
  // differ only in case land on one header and one value is dropped.
  const seen = new Map();
  for (const key of Object.keys(ch.headers).sort()) {
    const canon = key.trim().toLowerCase();
    if (!canon) continue;
    if (seen.has(canon)) return report(['headers', key], `${at}: headers "${seen.get(canon)}" and "${key}" are the same header`);
    seen.set(canon, key);
  }
  return [];
}
