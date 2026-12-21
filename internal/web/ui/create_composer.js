import { stepDialogTab } from './dialogs.js';
import { templateGroups } from './template_choices.js';

// The New ticket composer around the form that create.js owns: which popover
// is open, the template picker's query and highlight, the File toggle and the
// optional inputs the user revealed.

const ICONS = {
  file: '<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8zm0 0v6h6"/>',
  branch: '<path d="M6 3v12"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>',
  pr: '<circle cx="6" cy="6" r="2"/><circle cx="6" cy="18" r="2"/><circle cx="18" cy="18" r="2"/><path d="M6 8v8m12 0V9a3 3 0 0 0-3-3h-4m2-3-3 3 3 3"/>',
  link: '<path d="M10 14a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-1 1"/><path d="M14 10a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l1-1"/>',
};

const GROUP_COLORS = { branches: 'cyan', evidence: 'amber', 'pull requests': 'mauve' };

// What each input type asks for, in the picker's "You fill in" list.
const INPUT_HELP = {
  github_pr: 'A pull request link, project:branch or ticket ID.',
  github_pr_ref: 'A pull request to read. Kontora does not check it out.',
  git_branch: 'An existing local or origin branch, checked on the daemon host.',
  url: 'A link.',
  ticket: 'An exact ticket ID.',
  file: 'A file Kontora keeps with the ticket.',
  boolean: 'Yes or No.',
};

export function composerIcon(name, size = 14) {
  const paths = ICONS[name] || ICONS.file;
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths}</svg>`;
}

// The sentence of a description that says what the template does not do, or
// a line from the workflow's push setting when no sentence says it.
export function templateEffect(description, pushes) {
  const text = String(description || '').trim();
  const sentences = text.match(/[^.!?]+[.!?]*/g)?.map(s => s.trim()).filter(Boolean) || [];
  const found = sentences.find(s => /\b(never|not|nothing|no|without|only)\b|n't\b/i.test(s));
  if (found && found !== text) return found;
  return pushes ? 'Its workflow can push to the remote without asking again.' : 'Its workflow does not push.';
}

function pickerMatch(template, query) {
  return [template.name, template.pipeline, template.description, template.group].join(' ').toLowerCase().includes(query);
}

export function kontoraCreateComposer() {
  return {
    createPopover: null,
    createPickerQuery: '',
    createPickerActive: 0,
    createProjectQuery: '',
    createProjectActive: 0,
    createWorkflowActive: 0,
    createShowFile: false,
    createIcon: composerIcon,

    // Runs after Alpine has applied the current changes to the DOM, so focus
    // lands before the next key press. Alpine's $nextTick waits for a timer,
    // and called from another $nextTick callback it runs before the render.
    createAfterRender(callback) {
      if (typeof document === 'undefined') return;
      queueMicrotask(() => queueMicrotask(callback));
    },

    // x-show reveals an element one animation frame later.
    createAfterFrame(callback) {
      this.createAfterRender(() => (document.visibilityState === 'visible' ? requestAnimationFrame : setTimeout)(callback));
    },

    // What the picker shows for a template. The inputs are its workflow's
    // inputs plus its own, and the push flag is the workflow's `pushes`.
    createTemplateInfo(template) {
      if (!template) return this.createBlankInfo();
      const workflow = this.createWorkflow(template.pipeline);
      const inputs = [...(workflow?.inputs || []), ...(template.inputs || [])];
      const pr = inputs.find(input => input.type === 'github_pr');
      const branch = inputs.find(input => input.type === 'git_branch');
      const needsPath = !this.createForm.followUp && !pr?.required && !branch?.required;
      const keyed = inputs.find(input => input.required && !['choice', 'boolean', 'file', 'textarea'].includes(input.type));
      const pushes = !!workflow?.pushes;
      const needs = inputs.filter(input => input.required).map(input => ({
        label: input.label || input.id,
        help: input.type === 'choice' ? (input.options || []).join(', ') : INPUT_HELP[input.type] || '',
      }));
      if (needsPath) needs.push({ label: 'Project', help: 'configured project or repository path' });
      return {
        color: GROUP_COLORS[(template.group || '').toLowerCase()] || 'indigo',
        icon: pr ? 'pr' : branch ? 'branch' : inputs.some(input => input.required && input.type === 'url') ? 'link' : 'file',
        badge: pr ? 'PR' : branch ? 'branch' : keyed ? keyed.id : needsPath ? 'project' : '',
        pushes, needs, effect: templateEffect(template.description, pushes),
        pipeline: template.pipeline || '',
        description: template.description || '',
      };
    },

    createBlankInfo() {
      const defaults = this.createPipelineDefaults();
      const pushes = !!this.createWorkflow(defaults.pipeline)?.pushes;
      const source = defaults.pipelineSource === 'default_pipeline' ? 'global default'
        : defaults.pipelineSource === 'pipeline' ? 'project default' : defaults.pipelineSource === 'epic_child_pipeline' ? 'epic-child default' : '';
      return {
        color: 'none', icon: 'file', badge: '', pushes,
        needs: [{ label: 'Title', help: 'what needs doing' }, { label: 'Project', help: 'configured project or repository path' }],
        effect: pushes ? `${defaults.pipeline} can push to the remote without asking again.` : defaults.pipeline ? `${defaults.pipeline} does not push.` : 'A single run with no workflow.',
        pipeline: [defaults.pipeline || 'single run', source].filter(Boolean).join(' · '),
        description: 'Write your own title and description. Workflow, agent and branch come from the project.',
      };
    },

    createTemplateButtonLabel() {
      return this.createForm.templateID ? this.createTemplate()?.name || this.createForm.templateID : 'Blank ticket';
    },

    // Blank ticket, then the board's recent templates and each group. A
    // search drops the Recent group and lists every match under its own group.
    createPickerGroups() {
      const query = this.createPickerQuery.trim().toLowerCase();
      const groups = [];
      let index = 0;
      const row = (id, name, info) => ({ id, name, info, index: index++ });
      if (!this.createForm.followUp && (!query || 'blank ticket'.includes(query))) {
        groups.push({ label: '', rows: [row('', 'Blank ticket', this.createBlankInfo())] });
      }
      let runs;
      if (!query) runs = templateGroups(this.createTemplates());
      else {
        const hits = this.createTemplates().filter(template => pickerMatch(template, query))
          .map(template => ({ ...template, choiceGroup: template.group || '' }))
          .sort((a, b) => a.choiceGroup === b.choiceGroup ? 0 : !a.choiceGroup ? 1 : !b.choiceGroup ? -1 : a.choiceGroup.localeCompare(b.choiceGroup));
        runs = templateGroups(hits);
      }
      const labelled = runs.some(run => run.label);
      for (const run of runs) {
        groups.push({ label: run.label || (labelled ? 'Other' : ''), rows: run.items.map(t => row(t.id, t.name, this.createTemplateInfo(t))) });
      }
      return groups;
    },

    createPickerRows() {
      return this.createPickerGroups().flatMap(group => group.rows);
    },

    createPickerActiveRow() {
      const rows = this.createPickerRows();
      return rows[Math.min(Math.max(this.createPickerActive, 0), rows.length - 1)] || null;
    },

    createPickerEmpty() {
      const templates = this.createConfig()?.templates || [];
      if (!templates.length) return 'No templates yet.';
      if (!this.createTemplates().length) return 'No template is available for this project.';
      return this.createPickerQuery.trim() && !this.createPickerRows().length ? `No template matches “${this.createPickerQuery.trim()}”.` : '';
    },

    createSetPickerQuery(value) {
      this.createPickerQuery = value;
      this.createPickerActive = 0;
      this.createAfterRender(() => this.createScrollActive('template'));
    },

    createPickTemplate(id) {
      this.closeCreatePopover(false);
      if (!this.chooseCreateTemplate(id)) {
        this.createFocus('#new-template');
        return;
      }
      this.createFocusWhenShown(() => this.createFirstField());
    },

    // The title of a blank ticket, else the first required text input of the
    // template, else the template button.
    createFirstField() {
      const form = document.querySelector('#new-view .nt-dialog');
      const body = form?.querySelector(this.createForm.templateID ? '.nt-tbody' : '.nt-body');
      if (!body?.getClientRects().length) return null;
      const target = this.createForm.templateID
        ? body.querySelector(':is(input,textarea,select)[aria-required="true"]:not([type=file]):not([readonly])')
        : body.querySelector('#new-title');
      return target || form.querySelector('#new-template');
    },

    createFocus(selector) {
      this.createFocusWhenShown(() => document.querySelector('#new-view ' + selector));
    },

    // Focuses the element once it is rendered and visible. x-show reveals an
    // element a frame after the state changes, so this retries for a few frames.
    createFocusWhenShown(find, { scroll = false, frames = 6 } = {}) {
      const attempt = left => {
        const el = find();
        if (el?.getClientRects().length) {
          el.focus({ preventScroll: !scroll });
          if (document.activeElement === el) return;
        }
        if (left > 0) requestAnimationFrame(() => attempt(left - 1));
      };
      this.createAfterRender(() => attempt(frames));
    },

    // Desktop only: a phone would open its keyboard over the sheet.
    createFocusInitial() {
      if (this.isMobile) return;
      this.createFocusWhenShown(() => {
        const form = document.querySelector('#new-view .nt-dialog');
        return form && !form.contains(document.activeElement) ? this.createFirstField() : null;
      });
    },

    toggleCreatePopover(name) {
      if (this.createPopover === name) this.closeCreatePopover(true);
      else this.openCreatePopover(name);
    },

    openCreatePopover(name) {
      if (this.createSubmitting) return;
      this.closeAgentPicker(false);
      this.createPopover = name;
      if (name === 'template') {
        this.createPickerQuery = '';
        const current = this.createPickerRows().findIndex(row => row.id === this.createForm.templateID);
        this.createPickerActive = Math.max(current, 0);
      } else if (name === 'project') {
        const path = this.createRepoFields().path;
        this.createProjectQuery = path && !this.createProject() && !this.createCheckoutLocked() ? path : '';
        const current = this.createProjectOptions().findIndex(option => option.current);
        this.createProjectActive = Math.max(current, 0);
      } else if (name === 'workflow') {
        const current = this.createWorkflowChoices().findIndex(item => item.value === this.createForm.pipelineChoice);
        this.createWorkflowActive = Math.max(current, 0);
      }
      this.createAfterFrame(() => { if (this.createPopover === name) this.createPlacePopover(); });
      this.createAfterRender(() => {
        if (this.createPopover !== name) return;
        this.createPlacePopover();
        this.createScrollActive(name);
      });
      const focus = { template: '#new-template-search', project: '#new-path', workflow: '#new-workflow-list', branch: '#new-branch', schedule: '#new-scheduled-at' }[name];
      this.createFocusWhenShown(() => this.createPopover === name ? document.querySelector('#new-view ' + focus) : null);
    },

    closeCreatePopover(restoreFocus) {
      const name = this.createPopover;
      if (!name) return;
      this.createPopover = null;
      if (restoreFocus) this.createFocus(`[data-new-anchor="${name}"]`);
    },

    createPopoverPointer(event) {
      if (!this.createPopover || event.target.closest?.('[data-new-popover], [data-new-anchor]')) return;
      this.closeCreatePopover(false);
    },

    // Popovers sit inside the dialog, under their button or above it when the
    // window has no room below. On a phone the stylesheet turns them into
    // bottom sheets and ignores these offsets.
    createPlacePopover() {
      const name = this.createPopover;
      const dialog = document.querySelector('#new-view .nt-dialog');
      const pop = dialog?.querySelector(`[data-new-popover="${name}"]`);
      const anchor = dialog?.querySelector(`[data-new-anchor="${name}"]`);
      if (!pop || !anchor) return;
      const a = anchor.getBoundingClientRect();
      const d = dialog.getBoundingClientRect();
      if (name === 'template') {
        pop.style.left = '12px';
        pop.style.right = '12px';
        pop.style.top = a.bottom - d.top + 8 + 'px';
        return;
      }
      const w = pop.offsetWidth;
      const h = pop.offsetHeight;
      pop.style.left = Math.max(12, Math.min(a.left - d.left, d.width - w - 12)) + 'px';
      const below = window.innerHeight - a.bottom;
      pop.style.top = (below < h + 16 && a.top > h + 16 ? a.top - d.top - h - 6 : a.bottom - d.top + 6) + 'px';
    },

    createScrollActive(name) {
      const id = name === 'template' ? this.createPickerOptionID(this.createPickerActive)
        : name === 'project' ? 'new-project-option-' + this.createProjectActive
        : name === 'workflow' ? 'new-workflow-option-' + this.createWorkflowActive : '';
      document.getElementById(id)?.scrollIntoView?.({ block: 'nearest' });
    },

    createPickerOptionID(index) {
      return 'new-template-option-' + index;
    },

    // Arrow keys move the highlight of the open list; Enter chooses it.
    createListKey(event, name) {
      const lists = {
        template: { rows: () => this.createPickerRows(), key: 'createPickerActive', pick: row => this.createPickTemplate(row.id) },
        project: { rows: () => this.createProjectOptions(), key: 'createProjectActive', pick: row => this.createChooseProject(row.path) },
        workflow: { rows: () => this.createWorkflowChoices(), key: 'createWorkflowActive', pick: row => this.createChooseWorkflow(row.value) },
      };
      const list = lists[name];
      const rows = list.rows();
      if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
        event.preventDefault();
        if (!rows.length) return;
        const current = Math.min(Math.max(this[list.key], 0), rows.length - 1);
        this[list.key] = event.key === 'Home' ? 0 : event.key === 'End' ? rows.length - 1
          : Math.max(0, Math.min(rows.length - 1, current + (event.key === 'ArrowDown' ? 1 : -1)));
        this.createAfterRender(() => this.createScrollActive(name));
      } else if (event.key === 'Enter') {
        event.preventDefault();
        const row = rows[Math.min(Math.max(this[list.key], 0), rows.length - 1)];
        if (row) list.pick(row);
        else if (name === 'project') this.createUseTypedPath();
      }
    },

    createProjectOptions() {
      const query = this.createProjectQuery.trim();
      const lower = query.toLowerCase();
      const current = this.createProject();
      const options = (this.createConfig()?.projects || [])
        .filter(project => !lower || project.name.toLowerCase().includes(lower) || (project.path || '').toLowerCase().includes(lower))
        .map(project => ({ key: 'project:' + project.path, path: project.path, name: project.name, meta: project.path, current: current === project, use: false }));
      if (/^[~/]/.test(query) && !options.some(option => option.path === query)) {
        options.push({ key: 'use', path: query, name: 'Use ' + query, meta: 'path on the daemon host', current: false, use: true });
      }
      return options;
    },

    createSetProjectQuery(value) {
      this.createProjectQuery = value;
      this.createProjectActive = 0;
    },

    createChooseProject(path) {
      if (this.createCheckoutLocked()) return;
      this.createSetRepoField('path', path);
      this.closeCreatePopover(true);
    },

    createUseTypedPath() {
      const path = this.createProjectQuery.trim();
      if (path) this.createChooseProject(path);
    },

    createChooseWorkflow(value) {
      this.chooseCreateWorkflow(value);
      this.closeCreatePopover(true);
    },

    createWorkflowChoiceName(item) {
      return item.value.startsWith('pipeline:') ? item.value.slice('pipeline:'.length) : item.label;
    },

    createWorkflowNeeds(item) {
      if (!item.value.startsWith('pipeline:')) return '';
      const required = this.createWorkflow(item.value.slice('pipeline:'.length))?.inputs?.filter(input => input.required) || [];
      return required.some(input => input.type === 'github_pr') ? 'needs PR'
        : required.some(input => input.type === 'git_branch') ? 'needs branch' : required.length ? 'needs input' : '';
    },

    createWorkflowPushes(item) {
      return item.value.startsWith('pipeline:') && !!this.createWorkflow(item.value.slice('pipeline:'.length))?.pushes;
    },

    // The run settings buttons show inherited values dimmer than chosen ones.
    createProjectPillShown() {
      return !this.createForm.templateID || this.createTemplateNeedsPath();
    },

    createProjectPillValue() {
      const path = this.createRepoFields().path;
      return this.createProject()?.name || path || 'choose…';
    },

    createProjectPillInvalid() {
      return this.createProjectPillShown() && !this.createCheckoutLocked() && this.createBlockReason() === 'Choose a project';
    },

    createWorkflowPillValue() {
      if (this.createForm.pipelineChoice === 'none' || !this.createForm.pipeline) return 'single run';
      return this.createForm.pipeline;
    },

    createWorkflowPillTitle() {
      if (this.createForm.pipelineChoice !== 'inherit') return this.createWorkflowSummary() || null;
      const source = this.createPipelineDefaults().pipelineSource;
      return source === 'default_pipeline' ? 'Global default' : source === 'pipeline' ? 'Project default'
        : source === 'epic_child_pipeline' ? 'Project epic-child default' : 'Inherited';
    },

    createBranchPillShown() {
      return !this.createForm.templateID && this.createForm.kind !== 'epic';
    },

    createBranchPillValue() {
      const { branch, base_branch } = this.createRepoFields();
      return (branch || 'auto') + (base_branch ? ' → ' + base_branch : '');
    },

    createAgentPillValue() {
      if (this.createForm.agent) return this.createForm.agent;
      return this.agentPickerPipeline('create') ? 'stage defaults' : 'default agent';
    },

    // Start modes: Draft and Queue for every ticket, Schedule only for a
    // blank ticket because template creation takes no scheduled_at.
    createStartModesShown() {
      return !this.createForm.followUp && (!!this.createForm.templateID || this.createForm.kind !== 'epic');
    },

    createStartModes() {
      const modes = [
        { value: 'draft', label: 'Draft', title: 'Stays Open. Nothing runs until you press Run.' },
        { value: 'queue', label: 'Queue', title: 'Moves to Todo and requests pickup, even when automatic pickup is off.' },
      ];
      if (!this.createForm.templateID) modes.push({ value: 'schedule', label: 'Schedule', title: 'Stays Open until the time, then moves to Todo.' });
      return modes;
    },

    createStartMode() {
      if (this.createSchedulePinned()) return 'schedule';
      return this.createForm.status === 'todo' ? 'queue' : 'draft';
    },

    setCreateStartMode(mode) {
      if (this.createSubmitting) return;
      if (mode === 'schedule') {
        this.setCreateScheduleMode('later');
        if (!this.createScheduleISO()) this.openCreatePopover('schedule');
        return;
      }
      this.createForm.status = mode === 'queue' ? 'todo' : 'open';
      this.setCreateScheduleMode('now');
      if (this.createPopover === 'schedule') this.closeCreatePopover(false);
    },

    createStartKey(event) {
      const modes = this.createStartModes().map(mode => mode.value);
      const step = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[event.key];
      if (!step) return;
      event.preventDefault();
      const next = modes[(modes.indexOf(this.createStartMode()) + step + modes.length) % modes.length];
      this.setCreateStartMode(next);
      this.createFocus(`[data-start-mode="${next}"]`);
    },

    createScheduleLabel() {
      const preset = this.createSchedulePresets().find(p => this.createPresetSelected(p));
      if (preset) return preset.label.charAt(0).toUpperCase() + preset.label.slice(1);
      const echo = this.createScheduleEcho();
      return echo?.long || 'Pick a time';
    },

    createStartHint() {
      if (!this.createForm.templateID && this.createForm.kind === 'epic') return 'Stays Open until you start its supervisor';
      if (this.createForm.followUp) return '';
      const mode = this.createStartMode();
      return mode === 'queue' ? 'Moves to Todo and requests pickup' : mode === 'schedule' ? 'Moves to Todo at the scheduled time' : 'Stays Open until you press Run';
    },

    // Optional inputs stay behind Add buttons until revealed or filled.
    createInputShown(input) {
      if (input.required || this.createForm.revealed?.[input.key]) return true;
      const f = this.createForm;
      if (input.type === 'github_pr') return f.pr.status !== 'empty' || !!f.pr.url;
      if (input.type === 'git_branch') return f.gitBranch.status !== 'empty' || !!f.gitBranch.branch || !!f.gitBranch.project;
      if (input.type === 'github_pr_ref') return !!f.refs[input.key] && f.refs[input.key].status !== 'empty';
      if (input.type === 'file') return !!f.files[input.key];
      const value = f.textInputs[input.key];
      return typeof value === 'string' && value !== '';
    },

    createHiddenInputs() {
      return this.createInputs().filter(input => !this.createInputShown(input));
    },

    createRevealInput(input) {
      (this.createForm.revealed ||= Object.create(null))[input.key] = true;
      this.createFocusWhenShown(() => document.querySelector(`#new-view [data-input-key="${CSS.escape(input.key)}"] :is(input,textarea,select,.nt-seg button)`), { scroll: true });
    },

    createRemoveInput(input) {
      if (this.createSubmitting) return;
      const f = this.createForm;
      if (f.revealed) delete f.revealed[input.key];
      if (input.type === 'github_pr') void this.changeCreatePR(f.pr, '');
      else if (input.type === 'git_branch') {
        this.editCreateBranch(f.gitBranch, 'branch', '');
        this.editCreateBranch(f.gitBranch, 'project', '');
      } else if (input.type === 'github_pr_ref') void this.changeCreatePRRef(this.createPRRefField(input.key), '');
      else if (input.type === 'file') void this.createPickFile(input, null);
      else delete f.textInputs[input.key];
      this.createError = null;
      this.createFocus('.nt-add button');
    },

    createFooterHint() {
      if (this.createSubmitting || this.createUnconfirmed || this.createMachineIssue()) return { text: '', tone: '' };
      const reason = this.createBlockReason();
      if (reason) return { text: reason, tone: 'warn' };
      const warning = this.createQueueWarning();
      if (warning) return { text: warning, tone: 'warn' };
      return { text: this.createStartHint(), tone: '' };
    },

    createTicketsDirTail() {
      const dir = this.createConfig()?.tickets_dir || '';
      return dir ? dir.split('/').filter(Boolean).slice(-2).join('/') : 'tickets folder';
    },

    createAutosize(el, min = 0, max = Infinity) {
      if (!el) return;
      el.style.height = 'auto';
      el.style.height = Math.min(Math.max(el.scrollHeight, min), max) + 'px';
    },

    // The title reads like a heading but holds one line.
    createTitleInput(el) {
      if (/[\r\n]/.test(el.value)) this.createForm.title = el.value.replace(/\s*[\r\n]+\s*/g, ' ');
    },

    closeCreateComposer() {
      this.closeCreatePopover(false);
      this.closeCreateModal();
      this.createReturnFocus();
    },

    createCancel() {
      this.closeCreatePopover(false);
      this.cancelOrCloseCreate();
      if (this.currentView !== 'new') this.createReturnFocus();
    },

    createReturnFocus() {
      if (this.isMobile) return;
      this.createAfterRender(() => [...document.querySelectorAll('[data-new-ticket-trigger]')].find(el => el.getClientRects().length)?.focus({ preventScroll: true }));
    },

    createComposerKeydown(event) {
      if (event.defaultPrevented || event.isComposing) return;
      const dialog = event.currentTarget.querySelector('.nt-dialog');
      if (event.key === 'Enter' && (event.metaKey || event.ctrlKey) && !event.altKey) {
        event.preventDefault();
        if (!this.createSubmitting && !this.createBlockReason()) {
          this.closeCreatePopover(false);
          void this.submitCreateTicket();
        }
        return;
      }
      if (event.key === 'Escape') {
        if (this._agentPickerOpenHost) return;
        event.preventDefault();
        event.stopPropagation();
        if (this.createPopover) this.closeCreatePopover(true);
        else this.closeCreateComposer();
        return;
      }
      if (event.key === 'Tab' && dialog) {
        stepDialogTab(event, dialog);
        return;
      }
      const typing = event.target.closest?.('input, textarea, select, [contenteditable="true"]');
      if ((event.key === 't' || event.key === 'T') && !typing && !event.metaKey && !event.ctrlKey && !event.altKey && !this.createPopover) {
        event.preventDefault();
        this.openCreatePopover('template');
      }
    },
  };
}
