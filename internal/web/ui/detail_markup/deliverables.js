import { parsePRLink } from '../pr_field.js';

const fullSHA = value => typeof value === 'string' && /^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i.test(value);
const subjectLine = value => typeof value === 'string' && value.trim() && !/[\r\n\0]/.test(value);

function branchName(value) {
  return typeof value === 'string' && value.trim() && value !== '@' && !value.startsWith('-') && !value.endsWith('.') &&
    !value.includes('..') && !value.includes('@{') && !/[ ~^:?*[\\\x00-\x1f\x7f]/.test(value) &&
    value.split('/').every(part => part && !part.startsWith('.') && !part.endsWith('.lock'));
}

function reportedPR(value) {
  if (typeof value !== 'string' || !value.startsWith('https://github.com/')) return null;
  const pr = parsePRLink(value);
  return pr?.url === value.toLowerCase() ? pr : null;
}

// A reported URL is only ever a link the user follows. Nothing is fetched for it.
function reportedURL(value) {
  if (typeof value !== 'string' || !value.startsWith('https://')) return '';
  try {
    const url = new URL(value);
    return url.protocol === 'https:' && !url.username && !url.password && !url.search && url.host ? value : '';
  } catch (_) {
    return '';
  }
}

const previewKinds = { 'image/png': 'image', 'image/jpeg': 'image', 'image/gif': 'image', 'image/webp': 'image', 'video/mp4': 'video', 'video/webm': 'video' };

// A capture is a copy the daemon verified and serves for this ticket. A
// path without one is a reference to a file that may be gone; it is never read.
function capturedFile(ticketID, row, output, index) {
  const h = row.history;
  if (!ticketID || row.imported || h.imported || typeof h.invocation_id !== 'string' || !h.invocation_id) return null;
  const c = (h.captures || []).find(c => c?.output === output && c.index === index && typeof c.id === 'string' && /^(artifacts|documents)-\d{1,4}$/.test(c.id));
  if (!c) return null;
  const base = '/api/tickets/' + encodeURIComponent(ticketID) + '/runs/' + encodeURIComponent(h.invocation_id) + '/files/' + c.id;
  return { id: c.id, size: c.size, sha256: c.sha256, download: base, view: base + '?view=1', preview: previewKinds[c.media_type] || '' };
}

function fileDeliverables(row, ticketID) {
  const out = [];
  const { artifacts = [], documents = [] } = row.history.outputs;
  const push = (output, index, title, url, path, mediaType, kind) => {
    if (typeof title !== 'string' || !title.trim()) return;
    const link = reportedURL(url);
    const ref = typeof path === 'string' && path && !link ? path : '';
    if (!link && !ref) return;
    const capture = ref ? capturedFile(ticketID, row, output, index) : null;
    out.push({ key: 'file:' + (link ? 'url:' + link : 'path:' + ref), file: { output, kind, title, url: link, path: ref, mediaType, capture } });
  };
  if (Array.isArray(artifacts)) artifacts.forEach((a, i) => push('artifacts', i, a?.name, a?.url, a?.path, a?.media_type || '', 'Artifact'));
  if (Array.isArray(documents)) documents.forEach((d, i) => push('documents', i, d?.title, d?.url, d?.path, '', d?.kind || 'Document'));
  return out;
}

export function formatCaptureSize(bytes) {
  if (typeof bytes !== 'number' || bytes < 0) return '';
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KiB';
  return (bytes / 1024 / 1024).toFixed(1) + ' MiB';
}

// Rows come latest first, so a file or link reported again keeps its latest report.
export function collectDeliverables(rows, executionID, ticketID = '') {
  const items = new Map();
  const add = item => { if (!items.has(item.key)) items.set(item.key, item); };
  // Node visits group attempts by visit, so use the original history index in all views.
  for (const row of rows.filter(row => row?.history?.run_outcome === 'complete' && row.history.outputs)
    .sort((a, b) => b.historyIndex - a.historyIndex)) {
    const { outputs: { commit, pull_request: pull }, workflow_execution_id: reportedIn } = row.history;
    const source = row.label + (executionID && reportedIn && reportedIn !== executionID ? ' · previous execution' : '');
    if (fullSHA(commit?.sha) && subjectLine(commit.subject)) {
      add({ key: 'commit:' + commit.sha.toLowerCase(), sha: commit.sha, subject: commit.subject, row, source });
    }
    const pr = reportedPR(pull?.url);
    if (pr && fullSHA(pull.head_sha) && branchName(pull.head_branch) && branchName(pull.base_branch)) {
      add({ key: 'pr:' + pr.url, sha: pull.head_sha, pr, head: pull.head_branch, base: pull.base_branch, row, source });
    }
    for (const item of fileDeliverables(row, ticketID)) add({ ...item, row, source });
  }
  return [...items.values()];
}

export const deliverablesMarkup = (expression, { heading = 'h2', showSource = true, followUp = false } = {}) => `
<template x-for="deliveries in [${expression}].filter(items => items.length)">
  <section class="min-w-0 [overflow-wrap:anywhere]" aria-label="Deliverables" data-deliverables>
    <div class="flex items-center gap-2.5">
      <${heading} class="side-label">Deliverables</${heading}>
      <span class="flex-1 h-px bg-surface-700/80" aria-hidden="true"></span>
    </div>
    <ul class="divide-y divide-edge-card text-sm text-tx-2" role="list">
      <template x-for="delivery in deliveries" :key="delivery.key">
        <li class="py-2" x-data="{ failedCopySHA: '' }" :data-deliverable-kind="delivery.file ? delivery.file.output : (delivery.pr ? 'pull_request' : 'commit')">
          <template x-if="delivery.file">
            <div class="min-w-0">
              <div class="flex flex-wrap items-baseline gap-x-2">
                <span class="text-xs text-tx-3" x-text="delivery.file.kind"></span>
                <template x-if="delivery.file.url">
                  <a class="font-semibold text-accent underline underline-offset-2" :class="isMobile && 'inline-flex min-h-11 items-center'"
                     :href="delivery.file.url" target="_blank" rel="noopener noreferrer" x-text="delivery.file.title"></a>
                </template>
                <span x-show="!delivery.file.url" class="font-semibold text-tx-hi" x-text="delivery.file.title"></span>
              </div>
              <p x-show="delivery.file.path" class="mt-0.5 font-mono text-xs text-tx-2" x-text="delivery.file.path"></p>
              <template x-if="delivery.file.capture?.preview === 'image'">
                <img class="mt-1 block max-h-48 max-w-full rounded-md border border-edge-card" loading="lazy" :src="delivery.file.capture.view" :alt="delivery.file.title">
              </template>
              <template x-if="delivery.file.capture?.preview === 'video'">
                <video class="mt-1 block max-h-48 max-w-full rounded-md border border-edge-card" controls preload="none" :src="delivery.file.capture.view" :aria-label="delivery.file.title"></video>
              </template>
              <template x-if="delivery.file.capture">
                <p class="mt-1 flex flex-wrap items-center gap-x-2 text-xs">
                  <a class="text-accent underline underline-offset-2" :class="isMobile ? 'inline-flex min-h-11 items-center' : ''" :href="delivery.file.capture.download" download
                     :aria-label="'Download ' + delivery.file.title">Download</a>
                  <span class="text-tx-3" x-text="formatCaptureSize(delivery.file.capture.size)"></span>
                </p>
              </template>
              <p x-show="delivery.file.path && !delivery.file.capture" class="mt-1 text-xs text-tx-3">Not captured. The path is a reference only.</p>
            </div>
          </template>
          <template x-if="!delivery.file"><div>
          <div class="flex flex-wrap items-baseline gap-x-2">
            <template x-if="delivery.pr">
              <a class="font-mono font-semibold text-accent underline underline-offset-2" :class="isMobile && 'inline-flex min-h-11 items-center'"
                 :href="delivery.pr.url" target="_blank" rel="noopener noreferrer" x-text="delivery.pr.repo + '#' + delivery.pr.number"></a>
            </template>
            <button type="button" class="inline-flex cursor-pointer items-center gap-1 font-mono text-xs text-tx-hi hover:text-accent"
                    :class="isMobile ? 'min-h-11' : 'min-h-6'" :title="delivery.sha"
                    :aria-label="(delivery.pr ? 'Copy pull request head SHA ' : 'Copy commit SHA ') + delivery.sha.slice(0, 7)"
                    @click="const sha = delivery.sha; failedCopySHA = await workflowCopy(sha, delivery.pr ? 'Head SHA' : 'Commit SHA') ? '' : sha">
              <span x-text="delivery.sha.slice(0, 7)"></span>
              <svg aria-hidden="true" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M5 16H4V4h12v1"/></svg>
            </button>
            <span x-show="!delivery.pr" class="min-w-0" x-text="delivery.subject"></span>
          </div>
          <label x-show="failedCopySHA === delivery.sha" class="mt-1 block text-xs text-tx-3">
            Full SHA
            <!-- WebKit clears the selection after the click handler. -->
            <textarea readonly rows="2" class="block w-full resize-none rounded-md border border-edge-input bg-surface-900 px-2 py-1 font-mono text-tx-hi"
                      :value="delivery.sha" @focus="$el.select()" @click="requestAnimationFrame(() => $el.select())"></textarea>
          </label>
          <template x-if="delivery.pr">
            <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-2 text-xs">
              <dt class="text-tx-3">Head</dt><dd class="font-mono" x-text="delivery.head"></dd>
              <dt class="text-tx-3">Base</dt><dd class="font-mono" x-text="delivery.base"></dd>
            </dl>
          </template>
          </div></template>
          ${showSource ? '<p class="mt-1 text-xs text-tx-3" x-text="delivery.source"></p>' : ''}
          ${followUp ? `<button type="button" x-show="followUpCanStart(selectedTicket, delivery)" data-follow-up-delivery
                  class="mt-1 text-xs text-accent underline underline-offset-2" :class="isMobile ? 'min-h-11' : 'min-h-6'"
                  :aria-label="'Follow up on ' + followUpDeliveryLabel(followUpDeliveryRef(delivery))"
                  @click="openFollowUp(selectedTicket, delivery)">Follow up…</button>` : ''}
        </li>
      </template>
    </ul>
  </section>
</template>`;
