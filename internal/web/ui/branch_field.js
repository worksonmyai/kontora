const LOOKUP_RESULTS = new Set(['found', 'invalid', 'unsafe', 'missing', 'behind', 'diverged', 'occupied', 'unconfigured', 'network', 'changed']);
const WARN_RESULTS = new Set(['unconfigured', 'changed']);
const QUIET_RESULTS = new Set(['empty', 'pending', 'looking', 'found']);
const SHA = /^[0-9a-f]{40}$/;

// ticket names the ticket whose input is edited. Its own checkout of the
// branch does not count as occupied.
export function newBranchField(project = '', ticket = '') {
  return { project, ticket, branch: '', base: '', status: 'empty', info: null, error: '', previous: null, _lookup: 0, _key: '' };
}

export function branchReady(field) {
  const info = field?.info;
  return ['found', 'changed'].includes(field?.status) && !!info && SHA.test(info.sha || '') && SHA.test(info.base_sha || '') &&
    !!info.branch && !!info.base && !!info.project && !!info.path && ['local', 'origin'].includes(info.source);
}

// The value a create or edit submits. The daemon repeats the lookup and
// refuses the save when any of these fields changed.
export function branchInputValue(field) {
  const { project, path, branch, source, sha, origin_sha, base, base_sha } = field.info;
  return { project, path, branch, source, sha, origin_sha: origin_sha || '', base, base_sha };
}

export function applyBranchResult(field, { status, branch, error } = {}, previous = null) {
  if (!LOOKUP_RESULTS.has(status)) status = 'network';
  field.info = branch || null;
  field.error = typeof error === 'string' ? error : '';
  field.previous = status === 'changed' ? previous : null;
  field.status = status;
  if ((status === 'found' || status === 'changed') && !branchReady(field)) {
    field.info = null;
    field.status = 'network';
  }
}

// Show a saved input as a verified selection without a new lookup.
export function restoreBranchField(field, saved, path) {
  Object.assign(field, { project: saved.project || '', branch: saved.branch || '', base: saved.base || '' });
  field._key = JSON.stringify([field.project, field.branch, field.base]);
  applyBranchResult(field, { status: 'found', branch: { ...saved, path } });
}

export function editBranchField(field, key, value) {
  field[key] = String(value ?? '');
  field._lookup++;
  field._key = '';
  field.info = null;
  field.error = '';
  field.previous = null;
  field.status = field.project && field.branch.trim() ? 'pending' : 'empty';
}

export async function lookupBranch(field, force = false, api = '/api') {
  const project = field.project;
  const branch = field.branch.trim();
  const base = field.base.trim();
  const key = JSON.stringify([project, branch, base]);
  // A blur and a click on Check branch can both request the same lookup.
  if (key === field._key && (field.status === 'looking' || !force && field.status !== 'pending')) return;
  const request = ++field._lookup;
  field._key = key;
  field.info = null;
  field.error = '';
  field.previous = null;
  if (!project || !branch) {
    field.status = 'empty';
    return;
  }
  field.status = 'looking';
  const current = () => field._lookup === request;
  try {
    const query = new URLSearchParams({ project, branch });
    if (base) query.set('base', base);
    if (field.ticket) query.set('ticket', field.ticket);
    const res = await fetch(api + '/branch-lookup?' + query);
    const data = await res.json();
    if (current()) applyBranchResult(field, data);
  } catch {
    if (current()) applyBranchResult(field, { status: 'network' });
  }
}

function startLabel(info) {
  if (!info) return '';
  if (info.source === 'origin') return 'origin only · Kontora creates the local branch';
  if (!info.origin_sha) return 'local only · not on origin';
  return info.origin_sha === info.sha ? 'local · same as origin' : 'local · ahead of origin';
}

export function branchFieldView(field) {
  const { status, info, previous } = field;
  const name = field.branch.trim() || 'the branch';
  let message = '';
  switch (status) {
    case 'empty': message = 'Choose a project and name a local or origin branch. Kontora checks the refs on the daemon host, not on GitHub.'; break;
    case 'pending': message = 'Check the branch before you continue.'; break;
    case 'looking': message = `Looking up ${name} in ${field.project}…`; break;
    case 'changed': message = 'The branch or its base changed after the lookup. Check the new values before you continue.'; break;
    case 'found': break;
    default: message = field.error || 'Could not look up the branch. Try again.';
  }
  return {
    message,
    check: !!field.project && !!field.branch.trim() && !['looking', 'found', 'changed'].includes(status),
    card: branchReady(field),
    start: startLabel(info),
    tone: WARN_RESULTS.has(status) ? 'warn' : QUIET_RESULTS.has(status) ? '' : 'error',
    oldSHA: previous?.sha && previous.sha !== info?.sha ? previous.sha.slice(0, 7) : '',
    oldBase: previous?.base_sha && (previous.base !== info?.base || previous.base_sha !== info?.base_sha)
      ? previous.base + ' ' + previous.base_sha.slice(0, 7) : '',
  };
}

const html = value => String(value ?? '').replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch]);

// The New ticket composer's branch field. The label row belongs to the
// composer; this draws the project, branch and base controls, a one-line
// summary and the lookup's message.
export function branchComposerHTML(model, id, { required = true, onEdit, onLookup } = {}) {
  const input = html(id);
  const edit = html(onEdit) + '(branchFieldModel, ';
  const lookup = html(onLookup) + '(branchFieldModel';
  const spinner = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-6.2-8.6"/></svg>';
  const check = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 12 4 4L19 6"/></svg>';
  const alert = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 8v5m0 3h.01"/></svg>';
  return `<div x-data="{ get branchFieldModel() { return ${html(model)} }, get branchFieldUI() { return branchFieldView(this.branchFieldModel) } }" class="nt-lookup">
    <div role="group" aria-labelledby="${input}-label" aria-describedby="${input}-message" class="nt-branch-grid">
      <label class="nt-control">
        <span class="nt-control-label">project</span>
        <select id="${input}-project" :value="branchFieldModel.project" aria-required="${required}" aria-label="Project" class="nt-input"
                @change="${edit}'project', $event.target.value); ${lookup})">
          <option value="" :selected="!branchFieldModel.project">Choose a project</option>
          <template x-for="project in createConfig()?.projects || []" :key="project.name">
            <option :value="project.name" :selected="project.name === branchFieldModel.project" x-text="project.name"></option>
          </template>
          <template x-if="branchFieldModel.project && !(createConfig()?.projects || []).some(project => project.name === branchFieldModel.project)">
            <option :value="branchFieldModel.project" selected x-text="branchFieldModel.project + ' (not configured)'"></option>
          </template>
        </select>
      </label>
      <label class="nt-control" :data-state="branchFieldModel.status === 'found' ? 'ok' : branchFieldUI.tone === 'error' ? 'error' : branchFieldUI.tone === 'warn' ? 'warn' : null">
        <span class="nt-control-label">branch</span>
        <input id="${input}" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="feature/name"
               :value="branchFieldModel.branch" @input="${edit}'branch', $event.target.value)"
               @change="${lookup})" @keydown.enter.prevent="${lookup})"
               aria-required="${required}" aria-label="Branch" :aria-invalid="branchFieldUI.tone === 'error' || null" class="nt-input font-mono">
        <span x-show="branchFieldModel.status === 'looking'" class="nt-status nt-status--busy">${spinner}Checking</span>
        <span x-show="branchFieldUI.card" class="nt-status nt-status--ok">${check}Found</span>
      </label>
      <label class="nt-control">
        <span class="nt-control-label">base</span>
        <input id="${input}-base" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="origin default"
               :value="branchFieldModel.base" @input="${edit}'base', $event.target.value)"
               @change="${lookup})" @keydown.enter.prevent="${lookup})" aria-label="Base on origin" class="nt-input font-mono">
      </label>
    </div>
    <section x-show="branchFieldUI.card" aria-label="Branch summary" class="nt-lookup-card" :data-changed="branchFieldModel.status === 'changed'">
      <span class="text-tx-2" x-text="branchFieldModel.info?.project"></span>
      <span><span class="text-accent-bright" x-text="branchFieldModel.info?.branch"></span> → <span x-text="branchFieldModel.info?.base"></span></span>
      <span>starts <code :data-old="!!branchFieldUI.oldSHA" :title="branchFieldModel.info?.sha" x-text="branchFieldModel.info?.sha?.slice(0, 7)"></code> <span x-text="branchFieldUI.start"></span></span>
      <span>base <code :title="branchFieldModel.info?.base_sha" x-text="branchFieldModel.info?.base_sha?.slice(0, 7)"></code> <span x-text="'origin/' + branchFieldModel.info?.base"></span></span>
    </section>
    <div id="${input}-message" aria-live="polite" class="nt-lookup-message">
      <span x-show="branchFieldUI.message" :role="branchFieldUI.tone === 'error' ? 'alert' : null"
            class="nt-help" :class="branchFieldUI.tone === 'error' ? 'nt-help--err' : branchFieldUI.tone === 'warn' ? 'nt-help--warn' : ''">
        <span x-show="branchFieldUI.tone === 'error'" class="contents">${alert}</span><span x-text="branchFieldUI.message"></span>
      </span>
      <button x-show="branchFieldUI.check" type="button" @click="${lookup}, true)" class="nt-link font-mono"
              x-text="branchFieldModel.status === 'pending' ? 'Check branch' : '↻ Check again'"></button>
      <p x-show="branchFieldUI.oldSHA || branchFieldUI.oldBase" class="nt-help nt-help--warn font-mono">
        <span x-show="branchFieldUI.oldSHA">start <del x-text="branchFieldUI.oldSHA"></del> → <code x-text="branchFieldModel.info?.sha?.slice(0, 7)"></code></span>
        <span x-show="branchFieldUI.oldBase">base <del x-text="branchFieldUI.oldBase"></del> → <code x-text="branchFieldModel.info?.base + ' ' + branchFieldModel.info?.base_sha?.slice(0, 7)"></code></span>
      </p>
    </div>
  </div>`;
}

// Only the model and handler names are Alpine expressions. The label, hint
// and ID are escaped text, and lookup values never become markup.
export function branchFieldHTML(model, id, hint, { label = 'Branch', required = true, onEdit, onLookup } = {}) {
  const input = html(id);
  const edit = html(onEdit) + '(branchFieldModel, ';
  const lookup = html(onLookup) + '(branchFieldModel';
  const box = 'h-[36px] max-md:h-[44px] w-full rounded border bg-surface-800 px-3 font-mono text-sm max-md:text-[16px] text-tx-2 focus:outline-hidden focus:border-accent/60';
  const tone = `:class="branchFieldModel.status === 'found' ? 'border-st-done/45' : branchFieldUI.tone === 'warn' ? 'border-warn/50' : branchFieldUI.tone === 'error' ? 'border-err/50' : 'border-surface-700/50'"`;
  return `<div x-data="{ get branchFieldModel() { return ${html(model)} }, get branchFieldUI() { return branchFieldView(this.branchFieldModel) } }" class="min-w-0 space-y-2">
    <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
      <span id="${input}-label" class="inline-flex items-center gap-1.5 font-mono text-[13px] text-tx-3">
        <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true" class="opacity-50"><path d="M6 3v12"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/></svg>
        ${html(label)}${required ? ' *' : ''}
      </span>
      ${hint ? `<span class="hidden md:inline font-mono text-[10.5px] text-tx-log">${html(hint)}</span>` : ''}
    </div>
    <div role="group" aria-labelledby="${input}-label" aria-describedby="${input}-message" class="grid grid-cols-[minmax(0,1fr)_minmax(0,1.4fr)_minmax(0,1fr)] max-md:grid-cols-1 gap-2">
      <label class="flex flex-col gap-1 min-w-0 font-mono text-[11px] text-tx-log">project
        <select id="${input}-project" :value="branchFieldModel.project" aria-required="${required}"
                @change="${edit}'project', $event.target.value); ${lookup})" class="${box} border-surface-700/50">
          <option value="" :selected="!branchFieldModel.project">Choose a project</option>
          <template x-for="project in configCache?.projects || []" :key="project.name">
            <option :value="project.name" :selected="project.name === branchFieldModel.project" x-text="project.name"></option>
          </template>
          <template x-if="branchFieldModel.project && !(configCache?.projects || []).some(project => project.name === branchFieldModel.project)">
            <option :value="branchFieldModel.project" selected x-text="branchFieldModel.project + ' (not configured)'"></option>
          </template>
        </select>
      </label>
      <label class="flex flex-col gap-1 min-w-0 font-mono text-[11px] text-tx-log">branch
        <input id="${input}" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="feature/name"
               :value="branchFieldModel.branch" @input="${edit}'branch', $event.target.value)"
               @change="${lookup})" @keydown.enter.prevent="${lookup})"
               aria-required="${required}" :aria-invalid="branchFieldUI.tone === 'error' || null" class="${box}" ${tone}>
      </label>
      <label class="flex flex-col gap-1 min-w-0 font-mono text-[11px] text-tx-log">base on origin
        <input id="${input}-base" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="origin default"
               :value="branchFieldModel.base" @input="${edit}'base', $event.target.value)"
               @change="${lookup})" @keydown.enter.prevent="${lookup})" class="${box} border-surface-700/50">
      </label>
    </div>
    <section x-show="branchFieldUI.card" aria-label="Branch summary"
             class="space-y-1 rounded-[9px] bg-surface-900 border px-3 py-2.5"
             :class="branchFieldModel.status === 'changed' ? 'border-warn/40' : 'border-edge-card'">
      <div class="flex flex-wrap items-baseline gap-x-2 gap-y-1 font-mono text-[11.5px] max-md:text-[13px] break-all">
        <span class="text-tx-3" x-text="branchFieldModel.info?.project"></span>
        <span class="text-accent-bright" x-text="branchFieldModel.info?.branch"></span>
        <span class="text-tx-3">→</span>
        <span class="text-tx-2" x-text="branchFieldModel.info?.base"></span>
      </div>
      <dl class="grid grid-cols-[52px_minmax(0,1fr)] items-baseline gap-y-1 font-mono text-[11px] max-md:text-[12.5px] text-tx-2 [overflow-wrap:anywhere]">
        <dt class="text-tx-log">starts</dt>
        <dd><code class="px-1 rounded border" :class="branchFieldUI.oldSHA ? 'bg-warn/10 border-warn/25 text-warn' : 'bg-st-done/10 border-st-done/25 text-st-done'" :title="branchFieldModel.info?.sha" x-text="branchFieldModel.info?.sha?.slice(0, 7)"></code> <span class="text-tx-3" x-text="branchFieldUI.start"></span></dd>
        <dt class="text-tx-log">base</dt>
        <dd><code :title="branchFieldModel.info?.base_sha" x-text="branchFieldModel.info?.base_sha?.slice(0, 7)"></code> <span class="text-tx-3" x-text="'origin/' + branchFieldModel.info?.base"></span></dd>
      </dl>
    </section>
    <div id="${input}-message" aria-live="polite" class="flex flex-wrap items-baseline gap-x-2 gap-y-1 break-words">
      <span x-show="branchFieldUI.message" x-text="branchFieldUI.message"
            :class="branchFieldUI.tone === 'warn' ? 'font-mono text-warn' : branchFieldUI.tone === 'error' ? 'font-mono text-err' : ['empty', 'pending'].includes(branchFieldModel.status) ? 'text-tx-log' : 'font-mono text-tx-3'"
            class="text-[11.5px]"></span>
      <span x-show="branchFieldModel.status === 'looking'" class="h-[7px] w-[7px] rounded-full bg-st-progress motion-safe:animate-pulse" aria-hidden="true"></span>
      <button x-show="branchFieldUI.check" type="button" @click="${lookup}, true)" class="font-mono text-[11px] text-accent-bright hover:underline"
              x-text="branchFieldModel.status === 'pending' ? 'Check branch' : '↻ Check again'"></button>
      <p x-show="branchFieldUI.oldSHA || branchFieldUI.oldBase" class="w-full font-mono text-[11.5px] text-warn">
        <span x-show="branchFieldUI.oldSHA">start <del x-text="branchFieldUI.oldSHA"></del> → <code x-text="branchFieldModel.info?.sha?.slice(0, 7)"></code></span>
        <span x-show="branchFieldUI.oldBase">base <del x-text="branchFieldUI.oldBase"></del> → <code x-text="branchFieldModel.info?.base + ' ' + branchFieldModel.info?.base_sha?.slice(0, 7)"></code></span>
      </p>
    </div>
  </div>`;
}
