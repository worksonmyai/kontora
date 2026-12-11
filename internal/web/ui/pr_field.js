const PR_LINK = /^(?:https?:\/\/)?(?:www\.)?github\.com\/([a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?)\/([a-z0-9_.-]{1,100})\/pull\/(\d+)(?=$|[/?#])/i;
const LOOKUP_RESULTS = new Set(['found', 'invalid', 'unconfigured', 'merged', 'closed', 'fork', 'notfound', 'auth', 'network', 'changed']);
const RETRY_RESULTS = new Set(['unconfigured', 'notfound', 'auth', 'network']);
const WARN_RESULTS = new Set(['unconfigured', 'auth', 'changed']);
const CARD_RESULTS = new Set(['found', 'merged', 'closed', 'fork', 'changed']);

export function parsePRLink(raw) {
  raw = raw.trim();
  if (raw.length > 4096 || /[\s\\]/.test(raw)) return null;
  const match = raw.match(PR_LINK);
  if (!match || match[2] === '.' || match[2] === '..') return null;
  const number = Number(match[3]);
  if (!Number.isSafeInteger(number) || number < 1) return null;
  const repo = `${match[1]}/${match[2]}`.toLowerCase();
  return { repo, number, url: `https://github.com/${repo}/pull/${number}` };
}

export function newPRField() {
  return { url: '', status: 'empty', pr: null, error: '', previous: null, _lookup: 0 };
}

// A create or edit can receive the same lookup states while rechecking the PR.
export function applyPRResult(field, { status, pr, error } = {}, previous = null) {
  if (status === 'found' || status === 'changed') {
    const state = pr?.state?.toLowerCase();
    if (state === 'merged' || state === 'closed') status = state;
    else if (pr?.fork) status = 'fork';
    else if (!pr?.sha || !pr.head || !pr.base) status = 'network';
  } else if (!LOOKUP_RESULTS.has(status)) status = 'network';
  field.pr = pr || null;
  field.error = typeof error === 'string' ? error : '';
  field.previous = status === 'changed' ? previous : null;
  field.status = status;
}

export async function lookupPR(field, url) {
  url = String(url ?? '');
  const request = ++field._lookup;
  const current = () => field._lookup === request && field.url === url;
  const parsed = parsePRLink(url);
  field.url = url;
  field.pr = null;
  field.error = '';
  field.previous = null;
  field.status = parsed ? 'looking' : url.trim() ? 'invalid' : 'empty';
  if (!parsed) return;
  try {
    const res = await fetch('/api/pr-lookup?url=' + encodeURIComponent(parsed.url));
    const data = await res.json();
    if (current()) applyPRResult(field, data);
  } catch {
    if (current()) applyPRResult(field, { status: 'network' });
  }
}

export function prFieldView(field) {
  const { status, pr, previous } = field;
  const target = parsePRLink(field.url);
  const repo = pr?.repo || target?.repo || 'This repository';
  const number = pr?.number || target?.number;
  const ref = number ? `${repo}#${number}` : 'the pull request';
  let message = '';
  switch (status) {
    case 'empty': message = 'Paste a link to an open pull request. Kontora reads the repository and branches from GitHub.'; break;
    case 'invalid': message = 'Not a pull request link. Use https://github.com/OWNER/REPO/pull/NUMBER.'; break;
    case 'looking': message = `Looking up ${ref} on GitHub…`; break;
    case 'unconfigured': message = field.error || `${repo} is not set up in Kontora. Add it under projects: in the config file on the daemon host, then retry.`; break;
    case 'merged': case 'closed': message = `PR #${number} is ${status}. Kontora only runs workflows on open pull requests.`; break;
    case 'fork': message = field.error || `PR #${number} comes from ${pr?.fork || 'a fork'}. Kontora cannot run on pull requests from forks.`; break;
    case 'notfound': message = `GitHub did not return ${ref}. The pull request may not exist, or the GitHub account on the daemon host cannot see it.`; break;
    case 'auth': message = field.error || 'The GitHub CLI is not signed in on the daemon host. Sign in there, then retry.'; break;
    case 'network': message = field.error || 'Could not look up the pull request on GitHub. Try again.'; break;
    case 'changed': message = 'The pull request changed after the lookup. Check the new values before you continue.'; break;
  }
  return {
    message, retry: RETRY_RESULTS.has(status), card: !!pr && CARD_RESULTS.has(status),
    link: parsePRLink(pr?.url || field.url)?.url || '',
    state: status === 'merged' || status === 'closed' ? status : 'open',
    tone: WARN_RESULTS.has(status) ? 'warn' : ['empty', 'looking', 'found'].includes(status) ? '' : 'error',
    oldSHA: previous?.sha && previous.sha !== pr?.sha ? previous.sha.slice(0, 7) : '',
    oldBase: previous?.base && previous.base !== pr?.base ? previous.base : '',
  };
}

const html = value => String(value ?? '').replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch]);

// Only the model and optional handler are Alpine expressions. The label,
// hint, and ID are escaped text, and lookup values never become markup.
export function prFieldHTML(model, id, hint, { label = 'Pull request', required = true, placeholder, onInput = 'lookupPR' } = {}) {
  const input = html(id);
  const action = html(onInput) + '(prFieldModel, ';
  return `<div x-data="{ get prFieldModel() { return ${html(model)} }, get prFieldUI() { return prFieldView(this.prFieldModel) } }" class="min-w-0 space-y-2">
    <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
      <label for="${input}" class="inline-flex items-center gap-1.5 font-mono text-[13px] text-tx-3">
        <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true" class="opacity-50"><path d="M6 3v12m12-6a9 9 0 0 1-9 9"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/></svg>
        ${html(label)}${required ? ' *' : ''}
      </label>
      ${hint ? `<span class="hidden md:inline font-mono text-[10.5px] text-tx-log">${html(hint)}</span>` : ''}
    </div>
    <div class="relative">
      <input id="${input}" x-ref="prInput" type="text" inputmode="url" autocomplete="off" autocapitalize="none" spellcheck="false"
             :value="prFieldModel.url" @input="${action}$event.target.value)"
             aria-required="${required}" :aria-invalid="prFieldUI.tone === 'error' || null" aria-describedby="${input}-message"
             placeholder="${html(placeholder || 'https://github.com/owner/repo/pull/123')}"
             class="h-[36px] max-md:h-[44px] w-full rounded border bg-surface-800 pl-3 pr-9 max-md:pr-[48px] font-mono text-sm max-md:text-[16px] text-tx-2 focus:outline-hidden focus:border-accent/60"
             :class="prFieldModel.status === 'found' ? 'border-st-done/45' : prFieldUI.tone === 'warn' ? 'border-warn/50' : prFieldUI.tone === 'error' ? 'border-err/50' : 'border-surface-700/50'">
      <div class="absolute inset-y-0 right-0 flex items-center justify-center w-9 max-md:w-[44px]">
        <span x-show="prFieldModel.status === 'looking'" class="h-[7px] w-[7px] rounded-full bg-st-progress motion-safe:animate-pulse" aria-hidden="true"></span>
        <button type="button" x-show="prFieldModel.url && prFieldModel.status !== 'looking'" aria-label="Clear pull request link"
                @click="${action}''); $refs.prInput.focus()" class="w-full h-full text-tx-log hover:text-tx-hi">×</button>
      </div>
    </div>
    <section x-show="prFieldUI.card" aria-label="Pull request summary"
             class="space-y-1 rounded-[9px] bg-surface-900 border px-3 py-2.5"
             :class="prFieldModel.status === 'changed' ? 'border-warn/40' : 'border-edge-card'">
      <div class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-2 gap-y-1">
        <div class="flex flex-wrap items-baseline gap-x-2 gap-y-1 font-mono text-[11.5px] max-md:text-[13px]">
          <span class="text-tx-3 break-all" x-text="prFieldModel.pr?.repo"></span>
          <span class="text-tx-hi" x-text="'#' + prFieldModel.pr?.number"></span>
          <span class="px-1.5 rounded-full border text-[9.5px] uppercase tracking-wide"
                :class="prFieldUI.state === 'merged' ? 'text-st-review bg-st-review/10 border-st-review/25' : prFieldUI.state === 'closed' ? 'text-st-cancel bg-st-cancel/10 border-st-cancel/25' : 'text-st-done bg-st-done/10 border-st-done/25'"
                x-text="prFieldUI.state"></span>
        </div>
        <a x-show="prFieldUI.link" :href="prFieldUI.link" target="_blank" rel="noopener noreferrer"
           class="col-start-2 row-start-1 row-span-2 self-start font-mono text-[10.5px] text-accent-bright hover:underline">GitHub ↗</a>
        <p class="text-[13.5px] text-tx-hi [overflow-wrap:anywhere]" x-text="prFieldModel.pr?.title"></p>
      </div>
      <div class="flex flex-wrap items-baseline gap-x-2 gap-y-1 font-mono text-[11.5px] max-md:text-[13px] break-all" x-show="prFieldModel.pr?.head">
        <span class="text-tx-log">branch</span>
        <span class="text-accent-bright" x-text="prFieldModel.pr?.fork ? prFieldModel.pr.fork + ':' + prFieldModel.pr.head : prFieldModel.pr?.head"></span>
        <span class="text-tx-3">→</span>
        <span class="text-tx-2" x-text="prFieldModel.pr?.base"></span>
        <span class="text-tx-log ml-1" x-show="prFieldModel.pr?.sha">head</span>
        <code x-show="prFieldModel.pr?.sha" class="px-1 rounded border" :class="prFieldUI.oldSHA ? 'bg-warn/10 border-warn/25 text-warn' : 'bg-st-done/10 border-st-done/25 text-st-done'" x-text="prFieldModel.pr?.sha?.slice(0, 7)"></code>
      </div>
    </section>
    <div id="${input}-message" aria-live="polite" class="flex flex-wrap items-baseline gap-x-2 gap-y-1 break-words">
      <span x-show="prFieldUI.message" x-text="prFieldUI.message"
            :class="prFieldUI.tone === 'warn' ? 'font-mono text-warn' : prFieldUI.tone === 'error' ? 'font-mono text-err' : prFieldModel.status === 'empty' ? 'text-tx-log' : 'font-mono text-tx-3'"
            class="text-[11.5px]"></span>
      <code x-show="prFieldModel.status === 'auth'" class="bg-surface-850 border border-edge-card rounded px-1 text-[11px] text-tx-2">gh auth login</code>
      <button x-show="prFieldUI.retry" type="button" @click="${action}prFieldModel.url)" class="font-mono text-[11px] text-accent-bright hover:underline">↻ Retry lookup</button>
      <p x-show="prFieldUI.oldSHA || prFieldUI.oldBase" class="w-full font-mono text-[11.5px] text-warn">
        <span x-show="prFieldUI.oldSHA">head <del x-text="prFieldUI.oldSHA"></del> → <code x-text="prFieldModel.pr?.sha?.slice(0, 7)"></code></span>
        <span x-show="prFieldUI.oldBase">base <del x-text="prFieldUI.oldBase"></del> → <code x-text="prFieldModel.pr?.base"></code></span>
      </p>
    </div>
  </div>`;
}
