import { branchFieldHTML } from '../branch_field.js';
import { prFieldHTML } from '../pr_field.js';

export const DETAIL_TEMPLATE_ATTRIBUTION = `
<template x-if="selectedTicket?.template">
  <div class="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-[12.5px] text-tx-3 [overflow-wrap:anywhere]">
    <span>Created from template: <strong class="font-semibold text-tx-hi" x-text="ticketTemplateName()"></strong></span>
    <span class="font-mono text-[11px] text-tx-4" x-text="'· templates.' + selectedTicket.template"></span>
  </div>
</template>`;

export function ticketInputPRMarkup(row, prefix, workflow) {
  const hint = workflow ? 'required by ' + workflow : 'new lookup';
  return prFieldHTML('row.field', `${prefix}-${encodeURIComponent(row.id)}`, hint, {
    label: row.label, required: !!row.required, placeholder: row.placeholder, onInput: 'ticketInputLookup',
  });
}

export function ticketInputBranchMarkup(row, prefix, workflow) {
  const hint = workflow ? 'required by ' + workflow : 'new lookup';
  return branchFieldHTML('row.field', `${prefix}-${encodeURIComponent(row.id)}`, hint, {
    label: row.label, required: !!row.required, onEdit: 'ticketInputBranchEdit', onLookup: 'ticketInputBranchLookup',
  });
}

const FIELD = 'w-full rounded border border-surface-700/50 bg-surface-800 px-3 text-sm max-md:text-[16px] text-tx-2 focus:outline-hidden focus:border-accent/60';

function inputFields(prefix) {
  return `
  <template x-for="row in ticketInputCurrentDraft()?.rows || []" :key="row.id">
    <div class="min-w-0">
      <template x-if="row.type === 'github_pr' || row.type === 'github_pr_ref'"><div x-html="ticketInputPRMarkup(row, '${prefix}')"></div></template>
      <template x-if="row.type === 'git_branch'"><div x-html="ticketInputBranchMarkup(row, '${prefix}')"></div></template>
      <template x-if="['text', 'url', 'ticket'].includes(row.type)">
        <label class="flex flex-col gap-1 font-mono text-[13px] text-tx-3">
          <span x-text="row.label + (row.required ? ' *' : '')"></span>
          <input :type="row.type === 'url' ? 'url' : 'text'" x-model="row.value" @input="ticketInputCurrentDraft().error = ''" :aria-required="row.required || null"
                 :placeholder="row.placeholder || (row.type === 'ticket' ? 'Exact ticket ID' : '')"
                 class="${FIELD} h-[36px] max-md:h-[44px]">
        </label>
      </template>
      <template x-if="row.type === 'textarea'">
        <label class="flex flex-col gap-1 font-mono text-[13px] text-tx-3">
          <span x-text="row.label + (row.required ? ' *' : '')"></span>
          <textarea x-model="row.value" rows="4" spellcheck="false" @input="ticketInputCurrentDraft().error = ''" :aria-required="row.required || null" :placeholder="row.placeholder"
                    class="${FIELD} py-2 font-mono"></textarea>
        </label>
      </template>
      <template x-if="row.type === 'choice' || row.type === 'boolean'">
        <label class="flex flex-col gap-1 font-mono text-[13px] text-tx-3">
          <span x-text="row.label + (row.required ? ' *' : '')"></span>
          <select x-model="row.value" @change="ticketInputCurrentDraft().error = ''" :aria-required="row.required || null"
                  class="${FIELD} h-[36px] max-md:h-[44px]">
            <option value="" x-text="row.required ? 'Choose…' : 'Not set'"></option>
            <template x-for="option in ticketInputOptions(row)" :key="option.value">
              <option :value="option.value" x-text="option.label" :selected="row.value === option.value"></option>
            </template>
          </select>
        </label>
      </template>
    </div>
  </template>`;
}

export const DETAIL_INPUTS = `
<section data-ticket-inputs aria-label="Inputs" class="flex flex-col gap-[9px]">
    <div class="flex items-center gap-3">
      <h2 class="side-label">Inputs</h2>
      <button type="button" class="text-xs text-accent hover:underline disabled:opacity-50" aria-label="Edit inputs"
              x-show="!ticketInputInlineDraft() && !ticketInputsEditReason() && ticketInputRows().some(row => row.type !== 'file')" :disabled="detailLoading || lifecycleBusy(selectedTicket)"
              @click="ticketStartInputEdit($el)">Edit</button>
    </div>
    <template x-if="!ticketInputInlineDraft()">
      <div class="flex flex-col gap-2">
        <template x-for="row in ticketInputRows()" :key="row.id">
          <div class="rail-card !rounded-[9px] !px-3 !py-2.5 space-y-1.5">
            <div class="font-mono text-[11px] text-tx-log" x-text="row.label.toLowerCase()"></div>
            <template x-if="row.type === 'github_pr' && row.saved?.url">
              <div class="space-y-1.5">
                <a x-show="ticketSafePRURL(row.saved.url)" :href="ticketSafePRURL(row.saved.url) || null" target="_blank" rel="noopener noreferrer"
                   class="block font-mono text-[12px] text-accent-bright hover:underline [overflow-wrap:anywhere]"
                   x-text="row.saved.repo + ' #' + row.saved.number + ' ↗'"></a>
                <p class="font-sans text-[12.5px] text-tx-2 [overflow-wrap:anywhere]" x-text="row.saved.title"></p>
                <dl class="grid grid-cols-[52px_minmax(0,1fr)] items-baseline gap-y-1 font-mono text-[11px] text-tx-2 [overflow-wrap:anywhere]">
                  <dt class="text-tx-log">head</dt><dd class="text-accent-bright" x-text="row.saved.branch || '—'"></dd>
                  <dt class="text-tx-log">base</dt><dd x-text="row.saved.base || '—'"></dd>
                  <dt class="text-tx-log">commit</dt><dd><code class="ticket-meta-sha" :title="row.saved.head" x-text="row.saved.head?.slice(0, 7) || '—'"></code> <span class="text-tx-log">saved</span></dd>
                </dl>
              </div>
            </template>
            <template x-if="row.type === 'github_pr_ref' && row.saved?.url">
              <div class="space-y-1.5">
                <a x-show="ticketSafePRURL(row.saved.url)" :href="ticketSafePRURL(row.saved.url) || null" target="_blank" rel="noopener noreferrer"
                   class="block font-mono text-[12px] text-accent-bright hover:underline [overflow-wrap:anywhere]"
                   x-text="row.saved.repo + ' #' + row.saved.number + ' ↗'"></a>
                <p class="font-sans text-[12.5px] text-tx-2 [overflow-wrap:anywhere]" x-text="row.saved.title"></p>
                <p class="font-mono text-[11px] text-tx-3 [overflow-wrap:anywhere]" x-text="ticketInputRefText(row)"></p>
                <p class="text-[11px] text-tx-log">Reference only. The ticket runs in its own checkout.</p>
              </div>
            </template>
            <template x-if="row.type === 'git_branch' && row.saved?.sha">
              <dl class="grid grid-cols-[52px_minmax(0,1fr)] items-baseline gap-y-1 font-mono text-[11px] text-tx-2 [overflow-wrap:anywhere]">
                <dt class="text-tx-log">project</dt><dd x-text="row.saved.project || '—'"></dd>
                <dt class="text-tx-log">branch</dt><dd class="text-accent-bright" x-text="row.saved.branch || '—'"></dd>
                <dt class="text-tx-log">base</dt><dd><span x-text="row.saved.base || '—'"></span> <code class="ticket-meta-sha" :title="row.saved.base_sha" x-text="row.saved.base_sha?.slice(0, 7)"></code></dd>
                <dt class="text-tx-log">starts</dt><dd><code class="ticket-meta-sha" :title="row.saved.sha" x-text="row.saved.sha.slice(0, 7)"></code> <span class="text-tx-log" x-text="row.saved.source === 'origin' ? 'from origin' : 'local tip'"></span></dd>
              </dl>
            </template>
            <a x-show="ticketInputFileURL(row)" :href="ticketInputFileURL(row) || null" download
               class="block font-mono text-[12px] text-accent-bright hover:underline [overflow-wrap:anywhere]" x-text="'Download ' + row.saved?.name"></a>
            <p x-show="(!['github_pr', 'github_pr_ref'].includes(row.type) || !row.saved?.url) && (row.type !== 'git_branch' || !row.saved?.sha)" class="whitespace-pre-wrap text-[12.5px] text-tx-2 [overflow-wrap:anywhere]" x-text="ticketInputDisplay(row)"></p>
          </div>
        </template>
        <p x-show="ticketInputsEditReason()" class="text-[11px] text-tx-log" x-text="ticketInputsEditReason()"></p>
      </div>
    </template>
    <template x-if="ticketInputInlineDraft()">
      <form class="space-y-2" @submit.prevent="submitTicketInputDraft()" @keydown.escape.stop="if (!$event.isComposing) cancelTicketInputDraft()">
        <fieldset :disabled="ticketInputInlineDraft()?.pending || lifecycleBusy(selectedTicket)" class="min-w-0 space-y-2">
          ${inputFields('edit-input')}
        </fieldset>
        <p x-show="ticketInputInlineDraft()?.rows.some(row => row.type === 'github_pr')" class="text-[11px] text-tx-log">Saving updates the branch and base branch to match the pull request.</p>
        <p x-show="ticketInputInlineDraft()?.rows.some(row => row.type === 'git_branch')" class="text-[11px] text-tx-log">Saving updates the path, branch and base branch to match the branch input. A ticket with a worktree keeps its branch.</p>
        <p x-show="ticketInputInlineDraft()?.error" role="alert" class="text-[11.5px] text-err" x-text="ticketInputInlineDraft()?.error"></p>
        <div class="flex flex-wrap justify-end gap-2">
          <button type="button" class="btn-outline" :disabled="ticketInputInlineDraft()?.pending" @click="cancelTicketInputDraft()">Cancel</button>
          <button type="submit" class="btn-accent" :disabled="!ticketInputCanSave()" x-text="ticketInputSubmitLabel()"></button>
        </div>
      </form>
    </template>
</section>`;

export const DETAIL_WORKFLOW_INPUT_DIALOG = `
<template x-if="ticketWorkflowDialogOpen">
  <div data-dialog-layer="workflow-inputs" @click.stop @click.self="cancelTicketInputDraft()"
       class="fixed inset-0 z-[79] bg-surface-deep/70 flex justify-center items-start pt-[90px] max-md:pt-[20px]">
    <form role="dialog" aria-modal="true" aria-labelledby="switch-workflow-title" aria-describedby="switch-workflow-copy"
          tabindex="-1" data-dialog-panel @submit.prevent="submitTicketInputDraft()"
          class="w-[500px] max-w-[calc(100%-32px)] max-h-[calc(100dvh-105px)] max-md:max-h-[calc(100dvh-40px)] flex flex-col overflow-hidden bg-surface-900 border border-edge-input rounded-[11px] shadow-[0_28px_70px_-20px_rgba(0,0,0,.75)]">
      <div class="shrink-0 px-4 py-3 border-b border-surface-700/50">
        <h2 id="switch-workflow-title" class="text-[15px] font-semibold text-tx-hi [overflow-wrap:anywhere]" x-text="'Switch ' + selectedTicket?.id + ' to ' + ticketInputCurrentDraft()?.workflow"></h2>
        <p id="switch-workflow-copy" class="mt-1 text-[12.5px] leading-[1.55] text-tx-3 [overflow-wrap:anywhere]" x-text="ticketWorkflowDialogCopy()"></p>
      </div>
      <div data-compact-scroll class="min-h-0 overflow-y-auto p-4 space-y-3">
        <fieldset :disabled="ticketInputCurrentDraft()?.pending || !ticketInputsEditable()" class="min-w-0 space-y-3">
          ${inputFields('switch-input')}
        </fieldset>
        <template x-if="ticketInputCheckoutDiff().length">
          <div>
            <h3 class="side-label mb-1.5">Also changes</h3>
            <dl class="grid grid-cols-[74px_minmax(0,1fr)] gap-x-2.5 gap-y-1 font-mono text-[11.5px] [overflow-wrap:anywhere]">
              <template x-for="[label, from, to] in ticketInputCheckoutDiff()" :key="label">
                <div class="contents">
                  <dt class="text-tx-3" x-text="label"></dt>
                  <dd class="text-tx-2"><span :class="from === to ? 'text-tx-3' : 'text-tx-log line-through'" x-text="from"></span><span class="text-tx-log" aria-hidden="true"> → </span><span x-text="to"></span></dd>
                </div>
              </template>
            </dl>
          </div>
        </template>
        <p x-show="!ticketInputsEditable()" role="status" class="text-[11.5px] text-warn">The ticket no longer allows input edits.</p>
        <p x-show="ticketInputCurrentDraft()?.error" role="alert" class="text-[11.5px] text-err" x-text="ticketInputCurrentDraft()?.error"></p>
      </div>
      <div class="shrink-0 flex flex-wrap justify-end gap-2 px-4 py-3 border-t border-surface-700/50">
        <button type="button" class="btn-outline" :disabled="ticketInputCurrentDraft()?.pending" @click="cancelTicketInputDraft()"
                x-text="ticketInputCurrentDraft()?.from ? 'Cancel, keep ' + ticketInputCurrentDraft().from : 'Cancel'"></button>
        <button type="submit" class="btn-accent" :disabled="!ticketInputCanSave()" x-text="ticketInputSubmitLabel()"></button>
      </div>
    </form>
  </div>
</template>`;
