// The viewer permits only same-origin ancestors, including the outermost
// frame. On bb's embed route display inert text directly, never parsed HTML.
const sourceView = globalThis.location?.pathname === '/embed/bb'
  ? '<pre aria-label="Artifact source" tabindex="0" class="min-h-48 w-full flex-1 overflow-auto whitespace-pre-wrap [overflow-wrap:anywhere] rounded border border-edge-card p-2" x-text="artifactSourceText(key)"></pre>'
  : '<iframe class="min-h-48 w-full flex-1 rounded border border-edge-card" title="Artifact source" @load="showArtifactSource($el, key)" src="/api/artifact-viewer"></iframe>';

const panel = `
<section class="flex h-full min-h-0 min-w-0 text-sm text-tx-2" aria-label="Saved artifacts" data-artifacts>
  <nav aria-label="Artifact list" x-show="!artifactFocused && (!isMobile || !artifactSelection)"
       :class="isMobile ? 'w-full' : 'w-56 border-r border-edge-card'" class="shrink-0 overflow-y-auto p-2">
    <template x-for="group in artifactGroups()" :key="group.node">
      <button type="button" class="block w-full rounded-md p-3 text-left hover:bg-surface-700 [overflow-wrap:anywhere]"
              :data-artifact-entry="group.node" :aria-pressed="artifactSelection?.node === group.node"
              :class="artifactSelection?.node === group.node && 'bg-surface-700 ring-1 ring-accent'"
              @click="openArtifact(group.revisions[0])">
        <strong class="block text-tx-hi" x-text="group.title"></strong>
        <span class="block font-mono text-xs text-tx-3" x-text="group.node"></span>
        <span class="text-xs" x-text="'Run ' + group.revisions[0].run + ' · ' + group.revisions.length + (group.revisions.length === 1 ? ' revision' : ' revisions')"></span>
        <span class="block text-xs" x-show="group.previous">Previous execution</span>
        <span class="block text-xs" x-show="group.failed">Last successful run · retry failed</span>
      </button>
    </template>
  </nav>
  <p x-show="!isMobile && !artifactSelection" class="m-auto p-4 text-tx-3">Select an artifact to view its saved source.</p>
  <template x-if="artifactSelection">
    <dialog open aria-label="Artifact source" @cancel.prevent="toggleArtifactFocus($el)" @keydown.escape="if (artifactFocused) $event.stopPropagation()"
            :class="artifactFocused ? 'fixed inset-0 h-dvh w-screen max-h-none max-w-none' : 'relative h-full w-auto flex-1'"
            class="m-0 flex min-h-0 min-w-0 flex-col gap-2 bg-surface-900 p-3 text-tx-2">
      <div class="flex flex-wrap items-center gap-2">
        <button type="button" class="btn-outline" x-show="isMobile && !artifactFocused" @click="backToArtifacts()">Back to artifacts</button>
        <button type="button" class="btn-outline" x-show="artifactOrigin && !artifactFocused" @click="backToArtifactWorkflow()">Back to Workflow</button>
        <strong class="min-w-0 flex-1 truncate text-tx-hi" x-text="artifactSelection.title" :title="artifactSelection.title"></strong>
        <button type="button" data-artifact-expand class="btn-outline" @click="toggleArtifactFocus($el.closest('dialog'))" x-text="artifactFocused ? 'Exit focus' : 'Expand'"></button>
      </div>
      <div class="flex flex-wrap items-center gap-2 text-xs">
        <select aria-label="Revision" class="min-w-0 max-w-full flex-1 rounded border border-edge-card bg-surface-800 p-2"
                @change="openArtifact(artifactRevisions().find(r => r.key === $event.target.value), artifactOrigin)">
          <template x-for="rev in artifactRevisions()" :key="rev.key">
            <option :value="rev.key" :selected="rev.key === artifactSelection.key" x-text="'Run ' + rev.run + ' · ' + rev.execution"></option>
          </template>
        </select>
        <a x-show="artifactStatus === 'ready'" class="text-accent underline" :href="artifactSelection.url" download>Download</a>
        <button type="button" class="btn-outline" x-show="artifactRevisions()[0]?.key !== artifactSelection.key" @click="openArtifact(artifactRevisions()[0], artifactOrigin)">Newer revision available</button>
      </div>
      <p class="text-xs text-tx-3" role="status" x-text="artifactStatus === 'ready' ? 'Saved HTML source. Interactive preview is disabled.' : artifactStatus === 'loading' ? 'Loading artifact…' : 'Unavailable. This saved page could not be opened.'"></p>
      <template x-for="key in artifactStatus === 'ready' ? [artifactSelection.key] : []" :key="key">
        ${sourceView}
      </template>
    </dialog>
  </template>
</section>`;

export function kontoraArtifacts() {
  let request, source;
  return {
    artifactPanelMarkup: panel,
    artifactSelection: null,
    artifactOrigin: null,
    artifactFocused: false,
    artifactStatus: '',

    artifactForRun(row, ticket = this.selectedTicket) {
      const h = row?.history;
      if (!ticket?.id || this.isSecondary(ticket) || !h || row.imported || h.imported || h.kind ||
          h.run_outcome !== 'complete' || h.exit_code !== 0 || !h.workflow_execution_id || !h.node_visit_id ||
          !h.stage || !h.invocation_id || h.outputs?.documents?.length !== 1) return null;
      const doc = h.outputs.documents[0];
      if (doc?.kind !== 'kontora-page-v1' || !doc.title || doc.path !== 'page.html') return null;
      const file = h.captures?.find(c => c.output === 'documents' && c.index === 0 && c.id === 'documents-0' &&
        c.path === doc.path && c.sha256 && c.sha256 === doc.sha256?.toLowerCase());
      if (!file) return null;
      const owner = this.ticketKey(ticket);
      return { key: JSON.stringify([owner, h.invocation_id, file.id]), owner, node: h.stage, title: doc.title,
        run: row.run + 1, execution: h.workflow_execution_id, invocation: h.invocation_id, capture: file.id,
        url: this.deliverableRunsURL(ticket) + encodeURIComponent(h.invocation_id) + '/files/' + file.id };
    },

    artifactGroups(ticket = this.selectedTicket) {
      if (!ticket || this.isSecondary(ticket)) return [];
      const groups = new Map();
      const failures = new Set();
      for (const row of this.historyArtifactRuns(ticket).slice().reverse()) {
        if (row.imported) continue;
        const rev = this.artifactForRun(row, ticket);
        if (!rev) {
          if (['failed', 'protocol_error', 'blocked'].includes(row.history.run_outcome)) failures.add(row.stage);
          continue;
        }
        if (!groups.has(rev.node)) {
          const execution = ticket.graph_execution?.execution_id;
          groups.set(rev.node, { node: rev.node, title: rev.title, revisions: [], failed: failures.has(rev.node),
            previous: !!execution && execution !== rev.execution });
        }
        groups.get(rev.node).revisions.push(rev);
      }
      return [...groups.values()];
    },

    artifactRevisions() {
      const selected = this.artifactSelection;
      if (!selected) return [];
      const revisions = this.artifactGroups().find(g => g.node === selected.node)?.revisions || [];
      return revisions.some(r => r.key === selected.key) ? revisions : [...revisions, selected];
    },

    closeArtifact() {
      request?.abort();
      request = source = null;
      this.artifactSelection = this.artifactOrigin = null;
      this.artifactFocused = false;
      this.artifactStatus = '';
    },

    artifactSwitch(tab) {
      if (this.currentView === 'archive') this.archiveSelectTab(tab);
      else if (this.isMobile) this.mobileSwitchTab(tab === 'workflow' ? 'ticket' : tab);
      else this.switchTab(tab);
    },

    async openArtifact(revision, origin = null) {
      if (!revision || revision.owner !== this.ticketKey(this.selectedTicket)) return;
      this.artifactSwitch('artifacts');
      this.artifactOrigin = origin;
      if (this.artifactSelection?.key === revision.key && this.artifactStatus !== 'error') return;
      request?.abort();
      const controller = request = new AbortController();
      source = null;
      this.artifactSelection = revision;
      this.artifactStatus = 'loading';
      if (origin || this.isMobile) this.$nextTick(() => document.querySelector('[data-artifacts] dialog select')?.focus());
      const current = () => controller === request && this.selectedTicket && revision.owner === this.ticketKey(this.selectedTicket);
      try {
        const response = await fetch(revision.url, { signal: controller.signal, redirect: 'error' });
        if (!response.ok) throw new Error('Unavailable');
        const text = await response.text();
        if (!current()) return;
        source = text;
        this.artifactStatus = 'ready';
      } catch {
        if (current()) this.artifactStatus = 'error';
      }
    },

    artifactSourceText(key) {
      const selected = this.artifactSelection;
      return this.artifactStatus === 'ready' && selected?.key === key && selected.owner === this.ticketKey(this.selectedTicket)
        ? source : null;
    },

    showArtifactSource(frame, key) {
      const text = this.artifactSourceText(key);
      if (text !== null) frame.contentWindow?.postMessage({ source: text }, location.origin);
    },

    toggleArtifactFocus(dialog) {
      dialog.close();
      this.artifactFocused = !this.artifactFocused;
      if (this.artifactFocused) dialog.showModal();
      else dialog.show();
      dialog.querySelector('[data-artifact-expand]').focus();
    },

    backToArtifacts() {
      const node = this.artifactSelection.node;
      this.closeArtifact();
      this.$nextTick(() => document.querySelector('[data-artifact-entry="' + CSS.escape(node) + '"]')?.focus());
    },

    backToArtifactWorkflow() {
      const { node, trigger } = this.artifactOrigin;
      this.closeArtifact();
      this.workflowSelectNode(node);
      this.artifactSwitch('workflow');
      const owner = this.ticketKey(this.selectedTicket);
      this.$nextTick(() => requestAnimationFrame(() => {
        if (this.ticketKey(this.selectedTicket) !== owner || this.artifactSelection) return;
        const selector = this.isMobile && this.currentView !== 'archive' ? '[data-workflow-trace]' : '[data-workflow-graph]';
        const roots = [...document.querySelectorAll(selector)];
        const root = roots.find(el => el.getClientRects().length) || roots.at(-1);
        const links = [...(root?.querySelectorAll('[data-artifact-open="' + CSS.escape(node) + '"]') || [])];
        const button = links.find(el => el.dataset.artifactInvocation === trigger?.dataset.artifactInvocation) || links[0];
        for (let d = button?.closest('details'); d; d = d.parentElement?.closest('details')) d.open = true;
        button?.focus();
      }));
    },
  };
}
