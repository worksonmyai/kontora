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
  if (typeof value !== 'string' || !/^https:\/\/[^/?#@]+(?:[\/#]|$)/i.test(value) ||
      /[\s\\\x00-\x1f\x7f-\x9f]/.test(value) || value.split('#', 1)[0].includes('?')) return '';
  try {
    const url = new URL(value);
    return url.protocol === 'https:' && !url.username && !url.password && url.host ? value : '';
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

function fileDeliverables({ artifacts, documents }, row, ticketID) {
  const out = [];
  const push = (output, index, title, url, path, mediaType, kind, sha256) => {
    if (typeof title !== 'string' || !title.trim()) return;
    const link = reportedURL(url);
    const ref = typeof path === 'string' && path && !link ? path : '';
    if (!link && !ref) return;
    const capture = ref && row ? capturedFile(ticketID, row, output, index) : null;
    out.push({ key: 'file:' + (link ? 'url:' + link : 'path:' + ref), kind: output,
      file: { output, kind, title, url: link, path: ref, mediaType, sha256, capture } });
  };
  if (Array.isArray(artifacts)) artifacts.forEach((a, i) => push('artifacts', i, a?.name, a?.url, a?.path, a?.media_type || '', 'Artifact', a?.sha256));
  if (Array.isArray(documents)) documents.forEach((d, i) => push('documents', i, d?.title, d?.url, d?.path, '', d?.kind || 'Document'));
  return out;
}

export function formatCaptureSize(bytes) {
  if (typeof bytes !== 'number' || bytes < 0) return '';
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KiB';
  return (bytes / 1024 / 1024).toFixed(1) + ' MiB';
}

const ciStatuses = new Set(['queued', 'running', 'passed', 'failed', 'cancelled', 'skipped', 'other']);
const entries = list => Array.isArray(list) ? list.filter(Boolean) : [];
const text = value => typeof value === 'string' && value.trim() && !value.includes('\0') ? value : '';

function reportDeliverables(outputs, row, ticketID) {
  const items = [];
  const { commit, pull_request: pull } = outputs;
  if (fullSHA(commit?.sha) && subjectLine(commit.subject)) {
    items.push({ key: 'commit:' + commit.sha.toLowerCase(), kind: 'commit', sha: commit.sha, subject: commit.subject });
  }
  const pr = reportedPR(pull?.url);
  if (pr && fullSHA(pull.head_sha) && branchName(pull.head_branch) && branchName(pull.base_branch)) {
    items.push({ key: 'pr:' + pr.url, kind: 'pull_request', sha: pull.head_sha, pr, head: pull.head_branch, base: pull.base_branch });
  }
  const link = (kind, label, title, url, sha, detail = '', status = '') => {
    if (!text(title) || !reportedURL(url) || (kind !== 'issues' && !fullSHA(sha))) return;
    // Several checks can share one build URL. Keep each check and commit distinct.
    const key = JSON.stringify([kind, url, kind === 'issues' ? '' : title, sha?.toLowerCase()]);
    items.push({ key, kind, sha, report: { label, title, url, detail, status } });
  };
  for (const ci of entries(outputs.ci)) {
    if (ciStatuses.has(ci.status)) link('ci', 'CI', ci.name, ci.url, ci.sha, '', ci.status);
  }
  items.push(...fileDeliverables(outputs, row, ticketID));
  for (const issue of entries(outputs.issues)) link('issues', 'Issue', issue.title, issue.url);
  for (const push of entries(outputs.pushes)) {
    if (branchName(push.branch)) link('pushes', 'Push', push.branch, push.repository, push.sha, push.repository);
  }
  for (const preview of entries(outputs.previews)) {
    const expires = text(preview.expires_at);
    link('previews', 'Preview', text(preview.environment) || preview.url, preview.url, preview.sha, expires && 'Expires ' + expires);
  }
  for (const deployment of entries(outputs.deployments)) {
    const at = text(deployment.deployed_at);
    link('deployments', 'Deployment', deployment.environment, deployment.url, deployment.sha, at && 'Deployed ' + at);
  }
  for (const release of entries(outputs.releases)) {
    const version = text(release.version);
    link('releases', 'Release', release.tag, release.url, release.sha, version && 'Version ' + version);
  }
  return items;
}

export function collectDeliverables(rows, executionID, ticketID = '') {
  const items = new Map();
  // Node visits group attempts by visit, so use the original history index in all views.
  for (const row of rows.filter(row => row?.history?.run_outcome === 'complete' && row.history.outputs)
    .sort((a, b) => b.historyIndex - a.historyIndex)) {
    const { outputs, workflow_execution_id: reportedIn } = row.history;
    const source = row.label + (executionID && reportedIn && reportedIn !== executionID ? ' · previous execution' : '');
    for (const item of reportDeliverables(outputs, row, ticketID)) {
      if (!items.has(item.key)) items.set(item.key, { ...item, row, source });
    }
  }
  return [...items.values()];
}

// A probe publishes on the accepted transition. Wait inputs and selected edges
// can contain copies of other reports and do not identify a new delivery.
export function collectWaitDeliverables(execution, nodeID = '', previous = false) {
  const items = new Map();
  for (const edge of entries(execution?.transitions).reverse()) {
    if (!edge.outputs || !edge.from || (nodeID && edge.from !== nodeID)) continue;
    const source = [edge.from, 'wait', edge.port, edge.revision && 'r' + edge.revision, previous && 'previous execution'].filter(Boolean).join(' · ');
    for (const item of reportDeliverables(edge.outputs)) {
      const key = JSON.stringify(['wait', execution.execution_id, edge.from, item.key]);
      if (!items.has(key)) items.set(key, { ...item, key, source, transition: edge });
    }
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
        <li class="py-2" x-data="{ failedCopySHA: '' }" :data-deliverable-kind="delivery.kind">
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
              <p x-show="delivery.file.mediaType" class="mt-0.5 text-xs text-tx-3" x-text="delivery.file.mediaType"></p>
              <template x-if="delivery.file.sha256">
                <p class="mt-0.5 font-mono text-xs text-tx-3" x-text="'SHA-256 ' + delivery.file.sha256"></p>
              </template>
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
            <template x-if="delivery.report">
              <div class="flex min-w-0 flex-wrap items-baseline gap-x-2">
                <span class="text-xs text-tx-3" x-text="delivery.report.label"></span>
                <a class="min-w-0 font-semibold text-accent underline underline-offset-2"
                   :class="{ 'inline-flex min-h-11 items-center': isMobile, 'font-mono': ['pushes', 'releases'].includes(delivery.kind) }"
                   :href="delivery.report.url" target="_blank" rel="noopener noreferrer" x-text="delivery.report.title"></a>
                <span x-show="delivery.report.status" class="text-xs font-semibold"
                      :class="delivery.report.status === 'failed' ? 'text-err' : delivery.report.status === 'passed' ? 'text-ok' : 'text-tx-2'"
                      x-text="delivery.report.status"></span>
              </div>
            </template>
            <template x-if="delivery.pr">
              <a class="font-mono font-semibold text-accent underline underline-offset-2" :class="isMobile && 'inline-flex min-h-11 items-center'"
                 :href="delivery.pr.url" target="_blank" rel="noopener noreferrer" x-text="delivery.pr.repo + '#' + delivery.pr.number"></a>
            </template>
            <template x-if="delivery.sha">
              <button type="button" class="inline-flex cursor-pointer items-center gap-1 font-mono text-xs text-tx-hi hover:text-accent"
                      :class="isMobile ? 'min-h-11' : 'min-h-6'" :title="delivery.sha"
                      :aria-label="(delivery.pr ? 'Copy pull request head SHA ' : 'Copy commit SHA ') + delivery.sha.slice(0, 7)"
                      @click="const sha = delivery.sha; failedCopySHA = await workflowCopy(sha, delivery.pr ? 'Head SHA' : 'Commit SHA') ? '' : sha">
                <span x-text="delivery.sha.slice(0, 7)"></span>
                <svg aria-hidden="true" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M5 16H4V4h12v1"/></svg>
              </button>
            </template>
            <span x-show="delivery.subject" class="min-w-0" x-text="delivery.subject"></span>
          </div>
          <p x-show="delivery.report?.detail" class="mt-0.5 text-xs text-tx-2" x-text="delivery.report?.detail"></p>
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
