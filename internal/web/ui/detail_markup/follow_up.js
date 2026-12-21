// Where a follow-up came from, an in-place action that holds the ticket, and
// the entry point for continuing work. Buttons keep 44 px targets on phones.
export const DETAIL_FOLLOW_UP = `
<template x-if="followUpSectionVisible(selectedTicket)">
  <section aria-label="Continue work" class="min-w-0 [overflow-wrap:anywhere]" data-follow-up>
    <div class="flex items-center gap-2.5">
      <h2 class="side-label">Continue work</h2>
      <span class="flex-1 h-px bg-surface-700/80" aria-hidden="true"></span>
    </div>
    <template x-if="selectedTicket.follow_up">
      <p class="mt-2 text-sm text-tx-2" data-follow-up-source>
        Follow-up of
        <a class="font-mono text-accent underline underline-offset-2" :class="isMobile && 'inline-flex min-h-11 items-center'"
           :href="(isServer(selectedTicket) ? '#/s/' + encodeURIComponent(selectedTicket.source) : '#') + '/t/' + encodeURIComponent(selectedTicket.follow_up.ticket)"
           @click.prevent="navigateDestination(parseHash($el.hash))"
           x-text="selectedTicket.follow_up.ticket"></a>
        <span x-show="selectedTicket.follow_up.delivery" x-text="'· ' + followUpDeliveryLabel(selectedTicket.follow_up.delivery)"></span>
      </p>
    </template>
    <template x-if="selectedTicket.follow_up_link_missing">
      <div class="mt-1 flex flex-wrap items-center gap-2 text-sm text-warn" role="status">
        <span>The link between the two tickets is incomplete.</span>
        <button type="button" class="btn-outline" :class="isMobile ? 'min-h-11' : 'min-h-7'" :disabled="!!followUpBusy"
                @click="followUpRepairLink(selectedTicket)">Repair link</button>
      </div>
    </template>
    <template x-if="selectedTicket.action_run">
      <div class="mt-2 space-y-1 text-sm" data-action-run role="status">
        <p class="text-tx-hi">
          Action <span class="font-mono" x-text="selectedTicket.action_run.template"></span>
          <span :class="selectedTicket.action_run.state === 'recovery_required' ? 'text-warn' : 'text-st-progress'" x-text="followUpActionState(selectedTicket.action_run)"></span>
        </p>
        <p class="font-mono text-xs text-tx-3" x-text="selectedTicket.action_run.worktree + ' · ' + selectedTicket.action_run.branch + ' @ ' + selectedTicket.action_run.head.slice(0, 7)"></p>
        <p x-show="selectedTicket.action_run.error" class="text-xs text-warn" x-text="selectedTicket.action_run.error"></p>
        <p class="text-xs text-tx-3">The action holds this ticket and its checkout. Runs, review, archive and deletion wait until it finishes.</p>
        <div class="flex flex-wrap gap-2 pt-1">
          <button type="button" x-show="selectedTicket.action_run.state !== 'recovery_required'" class="btn-outline" :class="isMobile ? 'min-h-11' : 'min-h-7'"
                  :disabled="!!followUpBusy" @click="followUpStopAction(selectedTicket)">Stop action</button>
          <button type="button" x-show="selectedTicket.action_run.state === 'recovery_required'" class="btn-outline" :class="isMobile ? 'min-h-11' : 'min-h-7'"
                  :disabled="!!followUpBusy" @click="followUpReleaseAction(selectedTicket)">Release action…</button>
          <a class="btn-outline" :class="isMobile ? 'min-h-11' : 'min-h-7'" target="_blank" rel="noopener"
             :href="followUpActionLogURL(selectedTicket, selectedTicket.action_run.id)">Agent log</a>
        </div>
      </div>
    </template>
    <template x-if="!selectedTicket.action_run && followUpCanStart(selectedTicket)">
      <div class="mt-2">
        <button type="button" class="btn-outline" :class="isMobile ? 'min-h-11 w-full justify-center' : 'min-h-7'" data-follow-up-ticket
                @click="openFollowUp(selectedTicket)">Follow up…</button>
        <p x-show="!isMobile" class="settings-help mt-1">Create a linked ticket from a template, or run an action in this ticket's checkout.</p>
      </div>
    </template>
  </section>
</template>`;
