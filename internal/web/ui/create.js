import { localScheduleText, parseScheduleInput, pickerToScheduleText, scheduleEchoParts, schedulePresets } from './format.js';
import { applyPRResult, lookupPR, newPRField, parsePRLink, prFieldHTML, prFieldView } from './pr_field.js';
import { applyBranchResult, branchFieldHTML, branchFieldView, branchInputValue, branchReady, editBranchField, lookupBranch, newBranchField } from './branch_field.js';

// Shared by the routed New page and the component's initial state.
export function newCreateForm() {
  return {
    title: '', path: '', pipeline: '', pipelineChoice: 'inherit', agent: '', status: 'open', body: '', branch: '', base_branch: '', scheduled_at: '', scheduleMode: 'now', kind: '', parent: '',
    templateID: '', openedFromLink: '', descriptionMode: 'write', pr: newPRField(), gitBranch: newBranchField(), textInputs: Object.create(null),
  };
}

const PR_PREVIEW_FIELDS = new Set(['number', 'url', 'repo', 'head', 'branch', 'base', 'sha']);
const BRANCH_PREVIEW_FIELDS = new Set(['project', 'branch', 'source', 'sha', 'origin_sha', 'base', 'base_sha']);
const BRANCH_FAILURES = ['changed', 'invalid', 'unsafe', 'missing', 'behind', 'diverged', 'occupied', 'unconfigured', 'network'];
const prReady = field => field.status === 'found' || field.status === 'changed';
const prURL = field => parsePRLink(field.pr?.url || field.url)?.url || '';

function previewScalar(value) {
  // Quote anything that could be interpreted as YAML syntax or a non-string.
  const plain = /^[a-z_/][\w./-]*$/i.test(value) && !/^(?:null|true|false|yes|no|on|off|y|n)$/i.test(value);
  return plain ? value : JSON.stringify(value).replace(/[\u0085\u2028\u2029]/g, ch => '\\u' + ch.charCodeAt(0).toString(16).padStart(4, '0'));
}

// Match the server's input references. Only these PR and branch fields can
// enter a preview; neither a PR title nor an expression in an input value is interpolated.
function renderCreatePattern(pattern, entries, pr, url, text, branch) {
  return (pattern || '').replace(/{{\s*inputs\.([\w-]+)(?:\.([\w-]+))?\s*}}/g, (_, id, ref) => {
    const entry = entries.find(input => input.id === id);
    if (entry?.type === 'text' && !ref) return text[entry.key]?.trim() || '';
    if (entry?.type === 'git_branch') return BRANCH_PREVIEW_FIELDS.has(ref) && branch ? branch[ref] ?? '' : '';
    if (entry?.type !== 'github_pr' || !PR_PREVIEW_FIELDS.has(ref) || !pr) return '';
    return ref === 'url' ? url : pr[ref === 'branch' ? 'head' : ref] ?? '';
  });
}

const CREATE_INPUT_CONTROLS = `<div class="space-y-3">
  <template x-for="input in createInputs()" :key="input.key">
    <div>
      <template x-if="input.type === 'github_pr'">
        <div x-html="createPRInputHTML(input)"></div>
      </template>
      <template x-if="input.type === 'git_branch'">
        <div x-html="createBranchInputHTML(input)"></div>
      </template>
      <template x-if="input.type === 'text'">
        <div>
          <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 mb-1">
            <label :for="'new-input-' + input.id" class="settings-label" x-text="input.label"></label>
            <span class="settings-help" x-text="(input.required ? 'Required' : 'Optional') + (input.fromTemplate ? ' · template input' : '')"></span>
          </div>
          <input type="text" :id="'new-input-' + input.id" :placeholder="input.placeholder || ''" :aria-required="input.required"
                 x-model="createForm.textInputs[input.key]" @input="createError = null" class="new-input">
          <p x-show="input.fromTemplate" class="settings-help mt-1">Kontora uses this input in the generated ticket. The workflow does not read it.</p>
        </div>
      </template>
    </div>
  </template>
</div>`;

// What a branch field says when no name can be shown: the ticket carries no
// branch and the daemon names one at pickup.
const BRANCH_PLACEHOLDER = 'daemon assigns branch when run starts';

// Match Go's NormalizeRepoPath: expand a leading ~/ with the daemon's home,
// then clean the path lexically. Don't trim, fold case, or follow symlinks.
export function normalizeProjectPath(raw, home) {
  if (!raw) return '';
  const path = home && raw.startsWith('~/') ? home + raw.slice(1) : raw;
  const rooted = path.startsWith('/');
  const parts = [];
  for (const part of path.split('/')) {
    if (!part || part === '.') continue;
    if (part === '..') {
      if (parts.length && parts.at(-1) !== '..') parts.pop();
      else if (!rooted) parts.push(part);
    } else {
      parts.push(part);
    }
  }
  return rooted ? '/' + parts.join('/') : parts.join('/') || '.';
}

// The full New page and the init-from-an-existing-file modal.
export function kontoraCreate() {
  let projectIndexHome;
  let branchConfigGeneration = 0;
  return {
    createError: null,
    createUploadReceipt: '',
    _createGeneration: 0,
    _createDraftActive: false,
    _createRequest: null,
    _createRequestSeq: 0,

    resetCreateForm() {
      if (!this.invalidateCreateForm()) return false;
      this.createForm = newCreateForm();
      this.createTouched = { pipeline: false, agent: false };
      this._createDraftActive = true;
      return true;
    },

    invalidateCreateForm() {
      // Leaving New cannot cancel a POST that the server may already accept.
      if (this._createRequest || this.createSubmitting) return false;
      this._createGeneration++;
      this.createError = null;
      this.createUploadReceipt = '';
      this.createSubmitting = false;
      return true;
    },

    _createContext() {
      var form = this.createForm;
      var generation = this._createGeneration;
      return () => !this._appDestroyed && form === this.createForm && generation === this._createGeneration;
    },

    // The shared field is also used by ticket details. x-html only receives
    // markup and trusted expressions, while Alpine binds the live field.
    lookupPR,
    prFieldHTML,
    prFieldView,
    branchFieldView,
    createInputControls: CREATE_INPUT_CONTROLS,

    createTemplates() {
      return this.configCache?.templates || [];
    },

    createTemplate() {
      return this.createTemplates().find(template => template.id === this.createForm.templateID);
    },

    chooseCreateTemplate(id, initialPR = '') {
      if (this.createSubmitting) return false;
      if (id && !this.createTemplates().some(template => template.id === id)) {
        this.createError = 'Ticket template “' + id + '” is not configured. Choose another template or start a blank ticket.';
        return false;
      }
      this.closeAgentPicker(false);
      this.createError = null;
      if (id !== this.createForm.templateID) this.createForm.status = 'open';
      this.createForm.templateID = id;
      this.syncCreateAgent();
      if (initialPR && this.createPRInput()) void this.changeCreatePR(this.createForm.pr, initialPR);
      return true;
    },

    openCreateTemplate(id, prURL = '') {
      const destination = { view: 'new', createTemplateID: id, createPRURL: prURL };
      if (this.currentView === 'new') return this.openCreateModal(++this._navigationSeq, destination);
      return this.navigateDestination(destination);
    },

    createLink() {
      if (!globalThis.location?.search || !['', '#/', '#/new'].includes(location.hash)) return null;
      const id = new URLSearchParams(location.search).get('template');
      if (!id) return null;
      const url = new URL(location.href);
      const link = { id, prURL: url.searchParams.get('pr') || '', path: url.pathname + url.search };
      url.searchParams.delete('template');
      url.searchParams.delete('pr');
      url.hash = '/new';
      return { ...link, url };
    },

    applyCreateLink(link) {
      if (this.currentView !== 'new' || this.createSubmitting) return;
      this.createForm.openedFromLink = link.path;
      this.chooseCreateTemplate(link.id, link.prURL);
    },

    async openCreateModal(navigation = ++this._navigationSeq, destination) {
      if (this._appDestroyed || navigation !== this._navigationSeq) return false;
      const selectTemplate = () => {
        if (destination?.createTemplateID !== undefined) this.chooseCreateTemplate(destination.createTemplateID, destination.createPRURL);
      };
      if (this.currentView === 'new' && (this._createDraftActive || this._createRequest)) {
        selectTemplate();
        return true;
      }
      this.closeAgentPicker(false);
      if (this.selectedEpic && await this.closeEpic(false) === false) return;
      if (navigation !== this._navigationSeq) return;
      if (this.selectedTicket) this.closeDetail(false);
      if (!this._createDraftActive && !this._createRequest) this.resetCreateForm();
      this.currentView = 'new';
      this.writeHash();
      await this.loadCreateConfig();
      if (navigation !== this._navigationSeq || this._appDestroyed || this.currentView !== 'new') return false;
      selectTemplate();
      return true;
    },

    async loadCreateConfig() {
      var current = this._createContext();
      if (!this.configCache) {
        try {
          await this.loadConfigCache({ current });
        } catch (e) {
          if (!current()) return;
          this.createError = 'Failed to load config';
        }
      }
      if (current() && !this._createRequest) this.onCreatePathChange();
    },

    cancelOrCloseCreate() {
      const field = this.createForm.pr;
      if (!this.createSubmitting && field.status === 'changed') {
        applyPRResult(field, { status: 'found', pr: field.previous || field.pr });
        this.syncCreateAgent();
        return;
      }
      const branch = this.createForm.gitBranch;
      if (!this.createSubmitting && branch.status === 'changed') {
        applyBranchResult(branch, { status: 'found', branch: branch.previous || branch.info });
        this.syncCreateAgent();
        return;
      }
      this.closeCreateModal();
    },

    closeCreateModal() {
      this.closeAgentPicker(false);
      this.currentView = 'board';
      this.writeHash();
    },

    // Repository path -> project. Older config payloads without home_dir
    // still supply resolved_path for configured tilde paths.
    _projectIndex() {
      const projects = this.configCache?.projects;
      const home = this.configCache?.home_dir;
      if (this._projectIndexSrc === projects && projectIndexHome === home) return this._projectByPath;
      const index = Object.create(null);
      for (const p of projects || []) {
        for (const raw of home && p.path ? [p.path] : [p.path, p.resolved_path]) {
          const norm = normalizeProjectPath(raw, home);
          if (norm && index[norm] === undefined) index[norm] = p;
        }
      }
      projectIndexHome = home;
      this._projectIndexSrc = projects;
      this._projectByPath = index;
      return index;
    },

    // The project configured for a repository path.
    projectForPath(path) {
      const typed = normalizeProjectPath(path, this.configCache?.home_dir);
      if (!typed || !this.configCache?.projects?.length) return null;
      return this._projectIndex()[typed] || null;
    },

    // What `project:` filters against. A repository outside the configured
    // projects still gets a name, so the token narrows those tickets too.
    ticketProjectName(ticket) {
      var project = this.projectForPath(ticket.path);
      return (project && project.name) || this.pathBasename(ticket.path);
    },

    createProject() {
      return this.projectForPath(this.createRepoFields().path);
    },

    createWorkflowName() {
      return this.createForm.templateID ? this.createTemplate()?.pipeline || '' : this.createForm.pipeline;
    },

    createWorkflow(name = this.createWorkflowName()) {
      return this.configCache?.pipeline_infos?.find(info => info.name === name);
    },

    createWorkflowSummary(name = this.createWorkflowName()) {
      if (!name) return 'Single run, no stages';
      const workflow = this.createWorkflow(name);
      const graph = workflow?.graph_definition;
      if (!workflow) return '';
      const stages = graph ? graph.nodes.filter(node => ['agent', 'check', 'action'].includes(node.type))
        .map(node => node.template || node.id).sort() : workflow.stages || [];
      return stages.length ? `${stages.join(graph ? ', ' : ' → ')} · ${stages.length} ${stages.length === 1 ? 'stage' : 'stages'}` : '';
    },

    createWorkflowChoices() {
      return [
        { value: 'inherit', label: this.inheritedPipelineLabel(this.createPipelineDefaults()) },
        { value: 'none', label: 'No workflow (single run)' },
        ...(this.configCache?.pipelines || []).map(name => ({ value: 'pipeline:' + name, label: this.createWorkflowOption(name) })),
      ];
    },

    chooseCreateWorkflow(value) {
      if (this.createSubmitting) return;
      this.createForm.pipelineChoice = value;
      this.onPipelineChange();
    },

    createChoiceKey(event) {
      if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return;
      const options = [...event.currentTarget.querySelectorAll('button:not(:disabled)')];
      const current = options.indexOf(event.target);
      if (current < 0) return;
      event.preventDefault();
      const next = event.key === 'Home' ? 0 : event.key === 'End' ? options.length - 1
        : (current + (event.key === 'ArrowDown' ? 1 : -1) + options.length) % options.length;
      options[next].focus();
    },

    createAgentSummary() {
      const agent = this.createForm.agent;
      if (agent) return this.agentPickerMeta(this.agentPickerAgents('create').find(item => item.name === agent));
      const workflow = this.createWorkflow();
      const graph = workflow?.graph_definition;
      const fallback = this.configCache?.default_agent || '';
      if (graph) return graph.nodes.filter(node => node.type === 'agent')
        .map(node => [node.template || node.id, node.agent || fallback]).filter(([, name]) => name)
        .map(([stage, name]) => `${stage}: ${name}`).join(' · ');
      if (workflow) return (workflow.stages || []).map((stage, i) => {
        const name = workflow.stage_agents?.[i] || (i === 0 ? workflow.default_agent : '');
        return name ? `${stage}: ${name}` : '';
      }).filter(Boolean).join(' · ');
      return fallback;
    },

    createWorkflowOption(name) {
      const required = this.createWorkflow(name)?.inputs?.filter(input => input.required) || [];
      return name + (required.some(input => input.type === 'github_pr') ? ' · needs PR'
        : required.some(input => input.type === 'git_branch') ? ' · needs branch' : required.length ? ' · needs input' : '');
    },

    createInputs() {
      if (!this.createForm.templateID && this.createForm.kind === 'epic') return [];
      const workflow = this.createWorkflowName();
      const template = this.createTemplate();
      return [
        ...(this.createWorkflow(workflow)?.inputs || []).map(input => ({ ...input, key: `workflow:${workflow}:${input.id}` })),
        ...(template?.inputs || []).map(input => ({ ...input, key: `template:${template.id}:${input.id}`, fromTemplate: true })),
      ];
    },

    // A workflow can declare only one pull request input. Keep the lookup
    // when the user switches templates, even if they name that input differently.
    createPRInput() {
      return this.createInputs().find(input => input.type === 'github_pr');
    },

    createPRInputHTML(input) {
      const hint = this.createForm.templateID && input.required
        ? 'required by ' + this.createWorkflowName()
        : 'fills path and branches';
      return prFieldHTML('createForm.pr', 'new-pr', hint, { ...input, onInput: 'changeCreatePR' });
    },

    createPRDetails() {
      return this.createPRInput() && prReady(this.createForm.pr) ? this.createForm.pr.pr : null;
    },

    createBranchInput() {
      return this.createInputs().find(input => input.type === 'git_branch');
    },

    createBranchInputHTML(input) {
      const hint = this.createForm.templateID && input.required
        ? 'required by ' + this.createWorkflowName()
        : 'fills path and branches';
      return branchFieldHTML('createForm.gitBranch', 'new-git-branch', hint, { ...input, onEdit: 'editCreateBranch', onLookup: 'changeCreateBranch' });
    },

    createBranchDetails() {
      return this.createBranchInput() && branchReady(this.createForm.gitBranch) ? this.createForm.gitBranch.info : null;
    },

    // A resolved input owns path, branch and base, so the advanced fields
    // cannot name a second branch.
    createCheckoutLocked() {
      return !!(this.createPRDetails() || this.createBranchDetails());
    },

    // An optional branch input left blank does not choose the checkout.
    createBranchSkipped() {
      const input = this.createBranchInput();
      const field = this.createForm.gitBranch;
      return !!input && !input.required && field.status === 'empty' && !field.branch.trim();
    },

    createTemplateNeedsPath() {
      if (this.createBranchInput()) return this.createBranchSkipped();
      const input = this.createPRInput();
      return !input || (!input.required && this.createForm.pr.status === 'empty');
    },

    editCreateBranch(field, key, value) {
      if (this.createSubmitting || field !== this.createForm.gitBranch) return;
      this.createError = null;
      editBranchField(field, key, value);
      this.syncCreateAgent();
    },

    async changeCreateBranch(field, force = false) {
      if (this.createSubmitting || field !== this.createForm.gitBranch) return;
      const current = this._createContext();
      this.createError = null;
      const lookup = lookupBranch(field, force);
      this.syncCreateAgent();
      await lookup;
      if (current() && !this.createSubmitting) this.syncCreateAgent();
    },

    createSetRepoField(key, value) {
      if (this.createSubmitting || this.createCheckoutLocked()) return;
      this.createForm[key] = value;
      if (key === 'path') this.onCreatePathChange();
    },

    async changeCreatePR(field, url) {
      if (this.createSubmitting || field !== this.createForm.pr) return;
      const current = this._createContext();
      this.createError = null;
      const lookup = lookupPR(field, url);
      this.syncCreateAgent();
      await lookup;
      if (current() && !this.createSubmitting) this.syncCreateAgent();
    },

    createRepoFields() {
      const pr = this.createPRDetails();
      const f = this.createForm;
      const branch = this.createBranchDetails();
      if (branch) return { path: branch.path, branch: branch.branch, base_branch: branch.base };
      // Project defaults for workflow selection still follow the typed path.
      // Otherwise resolving an inherited PR could change the chosen workflow.
      if (!pr) return { path: f.path, branch: f.branch, base_branch: f.base_branch };
      const path = pr.path || this.configCache?.projects?.find(project =>
        project.name === pr.project || (pr.repo && (project.github_repo || project.name)?.toLowerCase() === pr.repo.toLowerCase()))?.path;
      return { path: path || '', branch: pr.head || '', base_branch: pr.base || '' };
    },

    createInputIssue() {
      const f = this.createForm;
      for (const input of this.createInputs()) {
        if (input.type === 'github_pr') {
          if (!input.required && f.pr.status === 'empty') continue;
          if (f.pr.status === 'empty') return 'Needs a pull request link';
          if (f.pr.status === 'looking') return 'Waiting for the PR lookup';
          if (!prReady(f.pr)) return 'The pull request input is not valid';
        } else if (input.type === 'git_branch') {
          const field = f.gitBranch;
          if (this.createBranchSkipped()) continue;
          if (!field.project) return 'Choose a project for the branch';
          if (!field.branch.trim()) return 'Enter a branch name';
          if (field.status === 'pending') return 'Check the branch';
          if (field.status === 'looking') return 'Waiting for the branch lookup';
          if (!branchReady(field)) return 'The branch input is not valid';
        } else if (input.type === 'text' && input.required && !f.textInputs[input.key]?.trim()) {
          return 'Enter a value for ' + input.label;
        }
      }
      return '';
    },

    createInputsPayload() {
      const f = this.createForm;
      const inputs = Object.create(null);
      for (const input of this.createInputs()) {
        if (input.type === 'github_pr' && prReady(f.pr) && f.pr.pr) {
          inputs[input.id] = { url: prURL(f.pr), head: f.pr.pr.sha, base: f.pr.pr.base, expected_branch: f.pr.pr.head, expected_path: f.pr.pr.path };
        } else if (input.type === 'git_branch' && branchReady(f.gitBranch)) {
          inputs[input.id] = branchInputValue(f.gitBranch);
        } else if (input.type === 'text' && f.textInputs[input.key]?.trim()) {
          inputs[input.id] = f.textInputs[input.key].trim();
        }
      }
      return inputs;
    },

    createTemplatePreview() {
      const template = this.createTemplate();
      if (!template || this.createInputIssue()) return null;
      const f = this.createForm;
      const inputs = this.createInputs();
      const render = pattern => renderCreatePattern(pattern, inputs, this.createPRDetails(), prURL(f.pr), f.textInputs, this.createBranchDetails());
      return { title: render(template.title), body: render(template.body) };
    },

    createTemplateBodyLineLabel() {
      const body = this.createTemplatePreview()?.body.trimEnd();
      if (!body) return '';
      const count = body.split('\n').length;
      return ` · ${count} ${count === 1 ? 'line' : 'lines'}`;
    },

    createQueueWarning() {
      if (this.createEffectiveStatus() !== 'todo' || !this.createWorkflow()?.pushes) return '';
      const workflow = this.createWorkflowName();
      const pr = this.createPRDetails();
      const branch = this.createBranchDetails();
      return 'Queued tickets can start within seconds. ' + (pr
        ? `${workflow} pushes to ${pr.head} on ${pr.repo}#${pr.number} without asking again.`
        : branch ? `${workflow} can push ${branch.branch} to origin without asking again.`
          : `${workflow} can push changes without asking again.`);
    },

    pipelineOverride(choice) {
      if (!choice || choice === 'inherit') return undefined;
      return choice === 'none' ? 'none' : choice.slice('pipeline:'.length);
    },

    pipelinePreview(choice, defaults) {
      var override = this.pipelineOverride(choice);
      return override === undefined ? defaults.pipeline : override === 'none' ? '' : override;
    },

    inheritedPipelineLabel(defaults) {
      var source = defaults.pipelineSource;
      var label = source === 'default_pipeline' ? 'Use global default'
        : source === 'epic_child_pipeline' ? 'Use project epic-child default'
        : source === 'pipeline' ? 'Use project default' : 'Inherit';
      return label + ' (' + (defaults.pipeline ? this.createWorkflowOption(defaults.pipeline) : 'single run, no stages') + ')';
    },

    _createParentLookup: null,

    createPipelineDefaults() {
      var parentID = this.createForm.parent;
      var parent = this.selectedEpic?.id === parentID ? this.selectedEpic : null;
      if (!parent && parentID) parent = this.boardScoped
        ? (this._createParentLookup?.id === parentID ? this._createParentLookup : null)
        : (this.tickets || []).find(t => t.id === parentID);
      return this.projectDefaultsFor(this.createForm.path, parent?.kind === 'epic');
    },

    async createRefreshParentLookup() {
      const parent = this.createForm.parent;
      if (!this.boardScoped || !parent || (this.currentView !== 'new' && this.sheet?.type !== 'new')) return;
      const owns = this._createContext();
      const current = () => owns() && this.createForm.parent === parent && !this.createSubmitting &&
        (this.currentView === 'new' || this.sheet?.type === 'new');
      return this.ticketLookupRun('create-parent', { mode: 'refs', refs: [{ source: 'primary', id: parent }] }, {
        current,
        apply: data => {
          this._createParentLookup = data.tickets?.find(t => t.id === parent && t.source === 'primary') || null;
          this.syncCreateInheritedDefaults();
        },
      });
    },

    syncCreatePipeline() {
      this.createForm.pipeline = this.createForm.kind === 'epic' ? ''
        : this.pipelinePreview(this.createForm.pipelineChoice, this.createPipelineDefaults());
    },

    onCreatePathChange() {
      this.syncCreatePipeline();
      this.syncCreateAgent();
      void this.createRefreshParentLookup();
    },

    syncCreateInheritedDefaults() {
      if (this.pipelineOverride(this.createForm.pipelineChoice) === undefined) this.syncCreatePipeline();
      this.syncCreateAgent();
    },

    syncAppliedProjectDefaults(invalidateBranch) {
      if (invalidateBranch) ++branchConfigGeneration;
      if ((this._createDraftActive || this.currentView === 'new' || this.sheet?.type === 'new') &&
          !this._createRequest && !this.createSubmitting) this.syncCreateInheritedDefaults();
      if (this.initModal && !this.initSubmitting) {
        this.syncInitInheritedDefaults();
        if (invalidateBranch) this.initForm.autoBranch = '';
      }
    },

    // The agent an untouched select shows: the one the project names, and
    // nothing else. Filling in the agent of the pipeline's first stage would
    // write that name onto the ticket, and a ticket agent overrides every
    // stage, so a two-stage pipeline would run stage two with the wrong agent.
    syncCreateAgent() {
      if (this.createTouched.agent) return;
      var project = this.createProject();
      this.createForm.agent = (project && project.agent) || '';
    },

    onPipelineChange() {
      this.createTouched.pipeline = true;
      this.syncCreatePipeline();
      this.syncCreateAgent();
    },

    createSchedule(now = new Date()) {
      if (!this.createSchedulePinned()) return { iso: '', error: '' };
      var text = this.createForm.scheduled_at.trim();
      if (!text) return { iso: '', error: 'Enter a future date and local time (YYYY-MM-DD HH:MM), or a delay such as 24h.' };
      return parseScheduleInput(text, now, { futureOnly: true });
    },

    createScheduleISO() {
      return this.createSchedule().iso;
    },

    createScheduleError() {
      return this.createSchedule().error;
    },

    createScheduleEcho() {
      var now = new Date();
      var { iso, delay } = this.createSchedule(now);
      if (delay) return { long: delay + ' after submission' };
      return iso ? scheduleEchoParts(iso, now) : null;
    },

    // The presets, rebuilt per read so "tonight 18:00" stops being offered once
    // it is behind the clock.
    createSchedulePresets() {
      return schedulePresets(new Date());
    },

    // Whether a preset chip is the one currently in the field. Compared on the
    // instant, not the text: a preset writes a plain time, so a time typed by
    // hand that lands on the same minute lights the same chip.
    createPresetSelected(preset) {
      var iso = this.createScheduleISO();
      return !!iso && iso === preset.iso;
    },

    // A preset writes the time itself, not its label: the field is the one
    // input, and a value it cannot read back is a field the user cannot edit.
    pickCreatePreset(preset) {
      this.createForm.scheduled_at = localScheduleText(preset.at);
    },

    // now | later. Leaving "later" drops the schedule rather than remembering
    // it: the status pin and the submit label both come off, and a ticket
    // created "now" carrying a hidden instant is the surprise that causes.
    setCreateScheduleMode(mode) {
      this.createForm.scheduleMode = mode;
      if (mode === 'now') this.createForm.scheduled_at = '';
    },

    createEffectiveStatus() {
      if ((!this.createForm.templateID && this.createForm.kind === 'epic') || this.createSchedulePinned()) return 'open';
      return this.createForm.status === 'todo' ? 'todo' : 'open';
    },
    createSchedulePinned() {
      return !this.createForm.templateID && this.createForm.kind !== 'epic' && this.createForm.scheduleMode === 'later';
    },

    // The native picker writes a datetime-local value; the field itself holds
    // the grammar a person types, so the picked value is written back in the
    // spelling the parser and the CLI both take.
    onCreateSchedulePicked(value) {
      var text = pickerToScheduleText(value);
      if (!text) return;
      this.createForm.scheduled_at = text;
    },

    // Submit is blocked while the field cannot be read: sending nothing would
    // create an unscheduled ticket, which is not what the form says it will do.
    createBlocked() {
      return this.createSchedulePinned() && !this.createScheduleISO();
    },

    createBlockReason() {
      const f = this.createForm;
      if (f.templateID && !this.createTemplate()) return 'Choose a configured ticket template';
      return this.createInputIssue() || this.createMissingFields() || (this.createBlocked() ? 'Enter a future time' : '');
    },

    createMissingFields() {
      const f = this.createForm;
      if (!(f.templateID ? this.createTemplatePreview()?.title : f.title)?.trim()) return 'Enter a title';
      if (!this.createRepoFields().path.trim()) {
        if (this.createBranchInput()) return this.createBranchSkipped() ? 'Enter a repository path' : 'The template needs a project and branch';
        return f.templateID ? 'The template needs a repository path from the pull request' : 'Enter a repository path';
      }
      return '';
    },

    createSubmitLabel() {
      if (this.createSubmitting) return this.createPRDetails() ? 'Checking PR…' : this.createBranchDetails() ? 'Checking branch…' : 'Creating…';
      if (this.createPRDetails() && this.createForm.pr.status === 'changed') return 'Use new values and create';
      if (this.createBranchDetails() && this.createForm.gitBranch.status === 'changed') return 'Use new values and create';
      if (this.createSchedulePinned()) return 'Schedule ticket';
      if (!this.createForm.templateID && this.createForm.kind === 'epic') return 'Create epic';
      return this.createEffectiveStatus() === 'todo' ? 'Queue ticket' : 'Save draft';
    },

    toggleSidebar() {
      if (this.uiBB) return;
      this.sidebarHidden = !this.sidebarHidden;
      try { localStorage.setItem('kontora-sidebar-hidden', this.sidebarHidden ? '1' : '0'); } catch (e) {}
    },

    isCollapsed(key) {
      return this.collapsedCols.includes(key);
    },

    toggleColumnCollapsed(key) {
      if (this.isCollapsed(key)) {
        this.collapsedCols = this.collapsedCols.filter(k => k !== key);
      } else {
        this.collapsedCols = this.collapsedCols.concat([key]);
      }
      try { localStorage.setItem('kontora-collapsed-cols', JSON.stringify(this.collapsedCols)); } catch (e) {}
      // Alpine recreates the column's card container on expand, so the cached
      // render state would make renderColumn skip filling the fresh (empty) element.
      delete this._rendered[key];
      this.$nextTick(() => this.renderColumn(key));
      if (key === 'archived' && !this.isCollapsed(key) && this.secondaryArchivedNeedsLoad()) return this.resyncTickets();
    },

    toggleShowBadges() {
      this.showPipelineBadges = !this.showPipelineBadges;
      try { localStorage.setItem('kontora-show-badges', this.showPipelineBadges ? '1' : '0'); } catch (e) {}
      this._rendered = Object.create(null);
      this.renderBoard();
    },

    toggleShowAgentMeta() {
      this.showAgentMeta = !this.showAgentMeta;
      try { localStorage.setItem('kontora-show-agent-meta', this.showAgentMeta ? '1' : '0'); } catch (e) {}
      this._rendered = Object.create(null);
      this.renderBoard();
    },

    // Number of tickets currently running on a given agent. Used by the sidebar,
    // once per agent row on every reactive read, so it reads the map that
    // recomputeBoard fills instead of filtering the whole ticket array.
    agentRunningCount(agent) {
      if (!agent) return 0;
      if (this.currentView === 'settings' && this.boardScoped) {
        return Object.hasOwn(this._settingsTicketCounts?.agents || {}, agent) ? this._settingsTicketCounts.agents[agent] : 0;
      }
      return this._agentRunning[agent] || 0;
    },

    get createPreviewYaml() {
      const f = this.createForm;
      const { title, body } = f.templateID ? this.createTemplatePreview() || {} : f;
      const { path, branch, base_branch } = this.createRepoFields();
      const epic = !f.templateID && f.kind === 'epic';
      const schedule = this.createSchedule();
      // The daemon supplies the ID and time and rechecks linked PRs on save.
      const lines = ['---', '# id: assigned on save', 'kontora: true'];
      const field = (key, value) => { if (value) lines.push(`${key}: ${previewScalar(value)}`); };
      if (epic) field('kind', f.kind);
      field('status', this.createEffectiveStatus());
      if (!epic) field('pipeline', this.createWorkflowName());
      field('agent', f.agent);
      field('branch', branch?.trim());
      field('base_branch', base_branch?.trim());
      if (schedule.delay) lines.push('# scheduled_at: ' + schedule.delay + ' after submission');
      else if (schedule.iso) lines.push('scheduled_at: ' + JSON.stringify(schedule.iso));
      field('parent', f.parent);
      const notify = !epic && (this.createProject()?.notify ?? this.configCache?.default_notify);
      if (Array.isArray(notify)) lines.push('notify: [' + notify.map(previewScalar).join(', ') + ']');
      field('path', path);
      lines.push('# created: assigned on save');
      field('template', f.templateID);
      const inputs = Object.entries(this.createInputsPayload());
      if (inputs.length) {
        lines.push('inputs:');
        for (const [id, input] of inputs) {
          if (typeof input === 'string') lines.push(`  ${previewScalar(id)}: ${previewScalar(input)}`);
          else if (input.base_sha) {
            lines.push('  ' + previewScalar(id) + ':', '    type: git_branch');
            for (const key of ['project', 'branch', 'source', 'sha', 'origin_sha', 'base', 'base_sha']) {
              if (input[key]) lines.push(`    ${key}: ${previewScalar(input[key])}`);
            }
          } else {
            const pr = this.createPRDetails();
            lines.push('  ' + previewScalar(id) + ':');
            const stored = { url: input.url, head: input.head, repo: pr.repo, number: pr.number, title: pr.title, branch: pr.head, base: input.base };
            for (const [key, value] of Object.entries(stored)) {
              if (value != null) lines.push(`    ${key}: ${typeof value === 'string' ? previewScalar(value) : value}`);
            }
          }
        }
      }
      lines.push('---');
      if (title) lines.push('# ' + title, '');
      if (body) {
        if (!title) lines.push('');
        lines.push(body);
      }
      return lines.join('\n') + '\n';
    },

    get createPreviewLines() {
      const file = this.createPreviewYaml;
      const end = file.indexOf('\n---\n') + 5;
      const lines = file.slice(0, end).match(/[^\n]*\n/g).map((text, key) => ({
        key, text, hue: /^(# )?scheduled_at:/.test(text),
      }));
      return [...lines, { key: lines.length, text: file.slice(end), hue: false }];
    },

    async submitCreateTicket() {
      if (this._createRequest || this.createSubmitting) return false;
      const template = this.createTemplate();
      if ((this.createForm.templateID && !template) || this.createInputIssue() || this.createMissingFields()) return false;
      const schedule = this.createSchedule();
      if (schedule.error) {
        this.createError = schedule.error;
        return false;
      }
      this.closeAgentPicker(false);
      var current = this._createContext();
      const config = this.configCache;
      var request = this._createRequest = ++this._createRequestSeq;
      var created = false;
      this._createDraftActive = true;
      this.createSubmitting = true;
      this.createError = null;
      try {
        const f = this.createForm;
        const content = template ? this.createTemplatePreview() : f;
        const { path, branch, base_branch } = this.createRepoFields();
        const body = { title: content.title, path, status: this.createEffectiveStatus() };
        if (f.parent) body.parent = f.parent;
        if (branch) body.branch = branch;
        if (base_branch) body.base_branch = base_branch;
        if (content.body) body.body = content.body;
        // Activation belongs to the start form, not creation.
        if (!template && f.kind === 'epic') {
          body.kind = 'epic';
          if (f.agent) body.agent = f.agent;
        } else {
          const inputs = this.createInputsPayload();
          if (Object.keys(inputs).length) body.inputs = inputs;
          if (template) body.template = template.id;
          // A PR can move the ticket to another project. Keep the workflow
          // that declared its inputs even if the new project has a different default.
          const override = template?.pipeline || (this.createCheckoutLocked() ? f.pipeline : this.pipelineOverride(f.pipelineChoice));
          if (override !== undefined) body.pipeline = override;
          body.agent = f.agent || 'none';
          if (schedule.iso) body.scheduled_at = schedule.iso;
        }
        created = await this._submitCreate(body, current);
        return !!created;
      } catch (e) {
        if (current()) this.createError = 'Creation result unknown: ' + e.message + '. Check the board before submitting again.';
        return false;
      } finally {
        if (this._createRequest === request) {
          this._createRequest = null;
          this.createSubmitting = false;
          if (created && current()) {
            this.resetCreateForm();
            this._createDraftActive = false;
            if (created.id) {
              const status = created.status === 'todo' ? 'Queued' : 'Draft (Open)';
              this.showToast?.(`Created ${created.id} as ${status}`);
            }
            if (this.currentView === 'new') {
              if (created.id && (template || created.inputs)) {
                void this.navigateDestination({ view: 'board', ticketId: created.id, source: 'primary' });
              } else this.closeCreateModal();
            }
          } else if (current() && this.configCache !== config) {
            this.syncCreateInheritedDefaults();
          }
        }
      }
    },

    // An obsolete response must not close another form or replace its error.
    async _submitCreate(body, current) {
      const res = await fetch('/api/tickets', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      this.checkTicketWriteAuth?.(res);
      if (!current()) return false;
      const data = await res.json?.().catch(() => null);
      if (!current()) return false;
      if (!res.ok) {
        const field = this.createForm.pr;
        if (this.createPRDetails() && ['changed', 'closed', 'merged', 'fork', 'unconfigured', 'notfound', 'auth', 'network', 'invalid'].includes(data?.status)) {
          applyPRResult(field, data, field.pr);
          this.syncCreateAgent();
        } else if (this.createBranchDetails() && BRANCH_FAILURES.includes(data?.status)) {
          const branch = this.createForm.gitBranch;
          applyBranchResult(branch, data, branch.info);
          this.syncCreateAgent();
        } else this.createError = data?.error || 'Failed to create ticket';
        return false;
      }
      return { id: data?.id, status: body.status, inputs: body.inputs };
    },

    onUploadDragEnter(event) {
      if (!event.dataTransfer?.types.includes('Files')) return;
      event.preventDefault();
      this.uploadDragging = !this.interactionOwner();
    },

    onUploadDragOver(event) {
      if (!event.dataTransfer?.types.includes('Files')) return;
      event.preventDefault();
      if (this.interactionOwner()) event.dataTransfer.dropEffect = 'none';
    },

    onUploadDrop(event) {
      const files = event.dataTransfer?.files;
      if (!files?.length && !event.dataTransfer?.types.includes('Files')) return;
      // Cancel even a blocked file drop so the browser cannot open the file.
      event.preventDefault();
      this.uploadDragging = false;
      if (files?.length && !this.interactionOwner()) return this.handleUpload(files);
    },

    async handleUpload(fileList) {
      const newDraft = this.currentView === 'new' && this._createContext();
      if (newDraft) this.createUploadReceipt = '';
      const mdFiles = [...fileList].filter(f => f.name.toLowerCase().endsWith('.md'));
      if (!mdFiles.length) {
        this.error = 'No .md files selected';
        return;
      }
      const form = new FormData();
      mdFiles.forEach(f => form.append('files', f));
      try {
        const res = await fetch('/api/tickets/upload', {
          method: 'POST',
          headers: { 'X-Kontora-Confirm': 'upload-tickets' },
          body: form,
        });
        this.checkTicketWriteAuth?.(res);
        const data = await res.json().catch(() => null);
        const details = [typeof data?.error === 'string' ? data.error.trim() : ''];
        if (Array.isArray(data?.errors)) {
          for (const entry of data.errors) {
            if (entry?.file && entry?.error) details.push(entry.file + ': ' + entry.error);
          }
        }
        const message = details.filter(Boolean).join('; ');
        if (!res.ok) {
          this.error = 'Upload failed (HTTP ' + res.status + ')' + (message ? ': ' + message : '');
          return;
        }
        const ids = Array.isArray(data?.tickets) ? data.tickets.map(ticket => ticket?.id).filter(Boolean) : [];
        if (message) {
          this.error = ids.length ? 'Created tickets: ' + ids.join(', ') + '. Upload errors: ' + message : message;
        } else if (ids.length && !this._appDestroyed) {
          const receipt = (ids.length === 1 ? 'Imported ticket: ' : 'Imported tickets: ') + ids.join(', ') + '.';
          if (this.currentView === 'new' && newDraft && newDraft()) this.createUploadReceipt = receipt;
          else this.showToast(receipt);
        }
      } catch (e) {
        this.error = 'Upload failed: ' + e.message;
      }
    },

    // Whether a start action goes through the init modal instead of posting
    // right away. An unmanaged ticket has nothing to run with yet; a managed one
    // still gets the form on its way out of open, so queueing it is a deliberate
    // step with the pipeline, path and branch of the run in front of the user.
    needsInitModal(ticket) {
      return this.ticketCanControl(ticket) && (this.epicCanStart(ticket) || !ticket.kontora || ticket.status === 'open');
    },

    async openInitModal(ticket, command = this.lifecycleCommand(ticket, 'initialize'), { chooseWorkflow = false } = {}) {
      if (!this.ticketCanControl(ticket)) return;
      const origin = this.dialogTrigger?.('init', this.ticketKey(ticket));
      this.closeAgentPicker(false);
      var seq = ++this._initContextSeq;
      var navigation = this._navigationSeq;
      var current = () => seq === this._initContextSeq && navigation === this._navigationSeq;
      const branchGeneration = branchConfigGeneration;
      this.initModal = false;
      this._initOpening = true;
      this.initSubmitting = false;
      try {
        var res = await fetch(this.ticketURL(ticket), { cache: 'no-store' });
        if (res.status === 404 && current()) {
          this.error = 'Ticket no longer exists';
          return;
        }
        if (res.ok) {
          var fresh = await res.json();
          if (this.sameTicket(fresh, ticket)) ticket = fresh;
        }
      } catch (e) {
        // A failed preview refresh must not turn inheritance into a stored override.
      } finally {
        if (seq === this._initContextSeq) this._initOpening = false;
      }
      if (!current()) return;
      if (!command || command.ticketKey !== this.ticketKey(ticket) || command.expected !== this._lifecycleState(ticket) || !this.needsInitModal(ticket)) {
        this.error = 'Ticket changed while opening initialization; refresh before starting it.';
        return;
      }
      this._lifecycleInitCommand = command;
      var pt = this.parseTitleTag(ticket);
      this.initForm = {
        ticketId: ticket.id,
        kind: ticket.kind || '',
        status: ticket.status || '',
        tag: pt.tag || '',
        titleRest: pt.rest || '',
        pipeline: '',
        pipelineChoice: '',
        canInheritPipeline: !ticket.pipeline,
        chooseWorkflow,
        epicChild: !!ticket.epic_child,
        parentID: ticket.parent?.id || '',
        // Only a stored override is explicit; ticket.agent can be a stage value.
        agent: ticket.agent_override ? (ticket.agent || '') : '',
        path: ticket.path || '',
        branch: ticket.branch || '',
        autoBranch: branchGeneration === branchConfigGeneration ? (ticket.auto_branch || '') : '',
        ticketPath: ticket.path || '',
        notify: (ticket.notify || []).slice(),
        notifyFollowsDefaults: ticket.notify == null,
        notifyChannels: (ticket.notify_channels || []).slice(),
      };
      var form = this.initForm;
      var currentForm = () => this.initModal && form === this.initForm && navigation === this._navigationSeq;
      this._initAgentFollowsProject = !ticket.agent_override;
      this.initNotifyOpen = false;
      this.initError = null;
      this.rememberDialogTrigger?.('init', origin);
      this.initModal = true;
      if (!this.configCache) {
        try {
          await this.loadConfigCache({ current: currentForm });
        } catch (e) {
          if (currentForm()) this.initError = 'Failed to load config';
        }
      }
      if (!currentForm()) return;
      await this.$nextTick();
      if (!currentForm() || this.initSubmitting) return;
      // Creation stamps inherited names but stores a standalone run with no
      // pipeline. Preserve that for managed drafts; unmanaged blanks can inherit.
      if (!this.initForm.pipelineChoice && !chooseWorkflow) {
        this.initForm.pipelineChoice = ticket.pipeline === 'none' ? 'none'
          : ticket.pipeline ? 'pipeline:' + ticket.pipeline
          : ticket.kontora && ticket.status === 'open' ? 'none' : 'inherit';
      }
      this.syncInitInheritedDefaults();
      if (this.pipelineOverride(this.initForm.pipelineChoice) !== undefined) this.onInitPipelineChange();
      if (!this.dialogFocusManaged?.()) document.getElementById(ticket.kind === 'epic' ? 'init-agent' : 'init-pipeline')?.focus();
    },

    syncInitNotifyDefaults() {
      if (!this.configCache || !this.initForm.notifyFollowsDefaults) return;
      var project = this.projectForPath(this.initForm.path);
      this.initForm.notify = (project?.notify ?? this.configCache.default_notify ?? []).slice();
    },

    initPickNotifyMode(key) {
      if (!this.configCache || (!this.notifyHasChannels() && key !== 'off')) return;
      this.notifyPickMode(this.initForm, key);
      if (key === 'off' && !this.notifyHasChannels()) this.initForm.notifyChannels = [];
      this.initNotifyOpen = false;
    },

    onInitPipelineChange() {
      this.initForm.pipeline = this.initForm.kind === 'epic' || (this.initForm.chooseWorkflow && !this.initForm.pipelineChoice) ? ''
        : this.pipelinePreview(this.initForm.pipelineChoice, this._initInherited);
    },

    syncInitInheritedDefaults() {
      this.syncInitNotifyDefaults();
      this._initInherited = this.projectDefaultsFor(this.initForm.path, this.initForm.epicChild);
      if (this.pipelineOverride(this.initForm.pipelineChoice) === undefined) this.onInitPipelineChange();
      if (this._initAgentFollowsProject) this.initForm.agent = this._initInherited.agent;
    },

    onInitPathChange() {
      this.syncInitInheritedDefaults();
      this.initError = null;
    },

    async refreshInitContext(ticketID) {
      if (!this.initModal) return;
      if (ticketID && ticketID !== this.initForm.ticketId && ticketID !== this.initForm.parentID) return;
      var id = this.initForm.ticketId;
      var seq = ++this._initContextSeq;
      try {
        var res = await fetch('/api/tickets/' + id);
        if (!this.initModal || this.initSubmitting || seq !== this._initContextSeq || this.initForm.ticketId !== id) return;
        if (res.status === 404) {
          this.closeInitModal();
          return;
        }
        if (!res.ok) return;
        var ticket = await res.json();
        if (!this.initModal || this.initSubmitting || seq !== this._initContextSeq || ticket.id !== id) return;
        this.initForm.epicChild = !!ticket.epic_child;
        this.initForm.parentID = ticket.parent?.id || '';
        this.syncInitInheritedDefaults();
      } catch (e) {
        // Keep the snapshot on network failure; submission still resolves inheritance on the server.
      }
    },

    closeInitModal() {
      this.closeAgentPicker(false);
      this.initModal = false;
      this._initOpening = false;
      this._initContextSeq++;
      this.initSubmitting = false;
    },

    initPipelineProject() {
      if (this.initForm.pipelineChoice !== 'inherit') return null;
      if (!['pipeline', 'epic_child_pipeline'].includes(this._initInherited.pipelineSource)) return null;
      return this.projectForPath(this.initForm.path);
    },

    // What an empty branch field shows: the name the daemon would assign, as
    // the server computed it, or a line saying it assigns one.
    branchPlaceholder(auto) {
      return auto || BRANCH_PLACEHOLDER;
    },

    // The init form's own placeholder. The server computed the name for the path
    // the ticket names, and a path the user retyped can resolve to a project
    // with another branch prefix or another naming mode. Rather than show a name
    // that would then be wrong, a diverged path falls back to the generic line.
    initBranchPlaceholder() {
      const home = this.configCache?.home_dir;
      if (normalizeProjectPath(this.initForm.path, home) !== normalizeProjectPath(this.initForm.ticketPath, home)) return BRANCH_PLACEHOLDER;
      return this.branchPlaceholder(this.initForm.autoBranch);
    },

    // Whether initBranchPlaceholder() named a branch the modal can preview: the
    // field has to be empty for the automatic name to apply at all, and the
    // generic line is not a name.
    initBranchResolved() {
      return !(this.initForm.branch || '').trim() &&
        this.initBranchPlaceholder() !== BRANCH_PLACEHOLDER;
    },

    // Ordered stages of the pipeline the init form names. Empty for "none",
    // which runs the ticket once with no stage machine behind it.
    initStages() {
      if (this.initForm.kind === 'epic') return [];
      var infos = this.configCache?.pipeline_infos || [];
      var info = infos.find(i => i.name === this.initForm.pipeline);
      return (info && info.stages) || [];
    },

    async submitInitTicket() {
      if (!this.initForm.path || this.initSubmitting) return;
      if (this.initForm.chooseWorkflow && !this.initForm.pipelineChoice) {
        this.initError = 'Choose a workflow to run here.';
        return;
      }
      this.initError = null;
      if (!this.configCache) {
        this.initError = 'Waiting for notification configuration. Close and reopen this dialog if loading does not finish.';
        return;
      }
      this.syncInitNotifyDefaults();
      var routeError = this.notifyRouteError(this.initForm);
      if (routeError) {
        this.initError = routeError;
        this.initSubmitting = false;
        return;
      }
      const form = this.initForm;
      const config = this.configCache;
      const branchGeneration = branchConfigGeneration;
      const command = this._lifecycleInitCommand;
      const navigation = this._navigationSeq;
      if (!command || command.ticketKey !== form.ticketId) return { outcome: 'refused' };
      this.initSubmitting = true;
      try {
        const result = await this.dispatchLifecycle(form.ticketId, { ...command, body: {
          pipeline: form.kind === 'epic' ? undefined : this.pipelineOverride(form.pipelineChoice),
          status: form.kind === 'epic' ? 'todo' : undefined,
          path: form.path,
          agent: form.agent || 'none',
          branch: (form.branch || '').trim() || undefined,
          notify: form.notifyFollowsDefaults ? undefined : (form.notify || []).slice(),
          notify_channels: (form.notifyChannels || []).slice(),
        } }, this.boardScoped ? {
          revalidateExact: true,
          validateSubject: () => this.initModal && this.initForm === form && command === this._lifecycleInitCommand && navigation === this._navigationSeq,
        } : undefined);
        if (form === this.initForm) {
          if (result.outcome === 'success') this.closeInitModal();
          else this.initError = result.error || 'Ticket could not start (' + result.outcome + ').';
        }
        return result;
      } finally {
        if (form === this.initForm) {
          this.initSubmitting = false;
          if (this.initModal && this.configCache !== config) this.syncInitInheritedDefaults();
          if (this.initModal && branchConfigGeneration !== branchGeneration) form.autoBranch = '';
        }
      }
    },
  };
}
