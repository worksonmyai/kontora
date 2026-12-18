const icon = shapes => `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${shapes}</svg>`;
const replyIcon = icon('<path d="m9 17-5-5 5-5M20 18v-2a4 4 0 0 0-4-4H4"/>');
const editIcon = icon('<path d="M4 20h4L19 9l-4-4L4 16z"/>');
const deleteIcon = icon('<path d="M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3"/>');
const reactIcon = icon('<circle cx="12" cy="12" r="9"/><path d="M8.5 14.5a4.5 4.5 0 0 0 7 0M9 9.5h.01M15 9.5h.01"/>');
const infoIcon = icon('<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>');
const restoreIcon = icon('<path d="M4 12a8 8 0 1 0 2.4-5.7L4 8.7M4 4v4.7h4.7"/>');
const disclosureIcon = icon('<path d="m9 18 6-6-6-6"/>');
const copyIcon = icon('<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M5 16H4V4h12v1"/>');

const submitKeys = action => `@keydown.enter="if (!$event.isComposing && ($event.metaKey || $event.ctrlKey)) { $event.preventDefault(); ${action}(); }"`;

const byline = (note, status = '') => `
<div class="detail-note-byline flex flex-wrap items-center gap-x-2 gap-y-1">
  <span x-show="${note}.author" class="text-[13px] font-semibold text-tx-hi" x-text="${note}.author"></span>
  <span x-show="noteRole(${note})" class="note-role text-tx-3" x-text="noteRole(${note})"></span>
  <span x-show="${note}.at" class="font-mono text-[11px] text-tx-3" :title="${note}.at" x-text="noteAgo(${note}.at)"></span>
  <span x-show="${note}.edited" class="font-mono text-[11px] text-tx-3">(edited)</span>
  ${status}
</div>`;

const noteBody = (note, editLabel) => `
<template x-if="noteEditOn !== ${note}.id">
  <div class="ticket-prose detail-note-prose" x-effect="setProse($el, ${note}.text)"></div>
</template>
<template x-if="noteEditOn === ${note}.id">
  <fieldset :disabled="!ticketCanEdit(selectedTicket) || noteEditSubmitting" class="detail-note-editor mt-2">
    <textarea aria-label="${editLabel}" x-model="noteEditDraft" x-init="$nextTick(() => $el.focus())" ${submitKeys('saveNoteEdit')} @keydown.escape.stop="noteCancelEdit()" class="w-full min-h-[64px] resize-y bg-transparent text-sm"></textarea>
    <div class="detail-note-controls justify-end">
      <button type="button" class="btn-outline" @click="noteCancelEdit()">Cancel</button>
      <button type="button" class="btn-accent" @click="saveNoteEdit()" :disabled="!noteEditDraft.trim()" x-text="noteEditSubmitting ? 'Saving…' : 'Save'"></button>
    </div>
  </fieldset>
</template>`;

const noteActions = (note, canReply) => `
<div class="detail-note-actions detail-note-controls">
  ${canReply ? `<button type="button" class="detail-note-ghost" x-show="ticketCanEdit(selectedTicket) && !${note}.parent_id" @click="noteOpenReply(${note})">${replyIcon}Reply</button>` : ''}
  <button type="button" class="detail-note-ghost" x-show="ticketCanEdit(selectedTicket) && noteIsMine(${note})" @click="noteOpenEdit(${note})">${editIcon}Edit</button>
  <button type="button" class="detail-note-ghost" x-show="ticketCanEdit(selectedTicket) && noteIsMine(${note})" @click="noteAskDelete(${note})" :disabled="noteDeleteSubmitting">${deleteIcon}Delete</button>
  <button type="button" class="detail-note-ghost" x-show="ticketCanEdit(selectedTicket)" @click="toggleReaction(${note}, noteNextEmoji(${note}))" aria-label="React to this note">${reactIcon}React</button>
  <button type="button" class="detail-note-ghost" data-note-copy @click="noteCopyMarkdown(${note})" :aria-label="${note}.parent_id ? 'Copy reply as Markdown' : 'Copy note as Markdown'">${copyIcon}Copy Markdown</button>
</div>
<label x-show="noteCopyFailed !== null && noteCopyFailed === ${note}.id" class="mt-1 block text-xs text-tx-3">
  Markdown
  <!-- WebKit clears the selection after the click handler. -->
  <textarea readonly rows="4" data-note-copy-source class="block w-full resize-y rounded-md border border-edge-input bg-surface-900 px-2 py-1 font-mono text-tx-hi"
            :value="${note}.text" @focus="$el.select()" @click="requestAnimationFrame(() => $el.select())"></textarea>
</label>
<div x-show="(${note}.reactions || []).length" class="flex items-center gap-1.5 flex-wrap mt-1.5">
  <template x-for="chip in (${note}.reactions || [])" :key="chip.emoji">
    <button type="button" class="note-chip" :data-pipe-color="noteReactionHue(chip)" :disabled="!ticketCanEdit(selectedTicket)" @click="toggleReaction(${note}, chip.emoji)"
            :aria-label="chip.emoji + ': ' + (chip.actors || []).join(', ')" :aria-pressed="noteReacted(chip)" :title="(chip.actors || []).join(', ')">
      <span class="note-chip-emoji" x-text="chip.emoji"></span><span x-text="(chip.actors || []).length"></span>
    </button>
  </template>
</div>`;

const waitingBadge = `<span class="detail-note-waiting ml-auto text-xs text-err" role="status">Waiting for your reply</span>`;

const eventMarker = `
<span class="note-dot" aria-hidden="true"></span>
<span class="text-tx-3" x-text="item.label"></span>
<span class="text-tx-3" x-show="item.meta"><span aria-hidden="true">· </span><span class="text-tx-3" x-text="item.meta"></span></span>
<span class="text-tx-3" :title="formatAbsDate(item.at)"><span aria-hidden="true">· </span><span class="text-tx-3" x-text="noteAgo(item.at)"></span></span>`;

// Request ownership and drafts live in notes.js.
export const DETAIL_NOTES = `
<div class="detail-notes detail-shared h-full min-h-0 flex flex-col bg-surface-frame" data-detail-notes>
  <div class="shrink-0 px-6 pt-3.5">
    <div class="detail-notes-measure flex items-center gap-2.5">
      <h2 class="side-label !text-tx-3">Notes</h2><span class="font-mono text-[11px] text-tx-3" x-text="noteCount() || ''"></span>
      <div class="flex-1 h-px bg-surface-700/80" aria-hidden="true"></div><span class="font-mono text-[11px] text-tx-3" x-text="noteLastAgo()"></span>
    </div>
  </div>
  <div data-detail-scroll="notes" class="detail-notes-scroll flex-1 min-h-0 overflow-y-auto px-6 py-3" x-effect="if (detailNotesShouldFollow($el)) $nextTick(() => { if (detailMode() === 'notes') $el.scrollTop = $el.scrollHeight; })">
    <div class="detail-notes-measure flex flex-col gap-2.5">
      <template x-if="!(selectedTicket?.notes || []).length && !noteHasLiveQuestion()">
        <div class="pt-8 pb-6 max-w-[560px] flex flex-col gap-3"><span class="side-label !text-tx-3">No notes yet</span><p class="text-xs leading-relaxed text-tx-3">Reply to an agent between stages. Notes stay in the ticket body. Stage prompts that include the body also include its notes. You can add a note before the first run.</p></div>
      </template>
      <template x-for="item in notesFeed()" :key="item.key"><div>
        <template x-if="item.kind === 'event'">
          <div class="detail-note-event">
            <template x-if="!item.detail"><div class="detail-note-event-line">${eventMarker}</div></template>
            <template x-if="item.detail">
              <details>
                <summary class="detail-note-event-line">${eventMarker}${disclosureIcon}</summary>
                <p class="detail-note-event-data text-tx-3" x-text="item.detail"></p>
              </details>
            </template>
          </div>
        </template>
        <template x-if="item.kind === 'question'">
          <article class="detail-note-card flex items-start gap-3 rounded-xl border border-edge-card bg-surface-900" aria-label="Live agent question">
            <span class="note-avatar" aria-hidden="true" :data-pipe-color="noteAuthorHue(item.note)" x-text="noteInitial(item.note)"></span>
            <div class="flex-1 min-w-0">
              ${byline('item.note', waitingBadge)}
              <p class="ticket-prose detail-note-prose whitespace-pre-wrap" x-text="liveQuestion(selectedTicket)"></p>
              <div class="detail-note-actions detail-note-controls">
                <button type="button" class="detail-note-ghost detail-note-live-reply" @click="isMobile ? mobileReply(selectedTicket) : switchTab('session')">${replyIcon}Reply in terminal</button>
              </div>
            </div>
          </article>
        </template>
        <template x-if="item.kind === 'note'">
          <article class="detail-note-card flex items-start gap-3 rounded-xl border border-edge-card bg-surface-900">
            <span class="note-avatar" aria-hidden="true" :data-pipe-color="noteAuthorHue(item.note)" x-text="noteInitial(item.note)"></span>
            <div class="flex-1 min-w-0">
              ${byline('item.note')}
              ${noteBody('item.note', 'Edit note')}
              ${noteActions('item.note', true)}
              <div :hidden="!item.replies.length && noteReplyOn !== item.note.id" class="detail-note-replies mt-2.5 pt-3 border-t border-edge-card flex flex-col gap-3">
                <template x-for="r in item.replies" :key="r.id">
                  <div class="detail-note-reply flex gap-2.5 items-start">
                    <span class="note-avatar" aria-hidden="true" :data-pipe-color="noteAuthorHue(r)" x-text="noteInitial(r)"></span>
                    <div class="flex-1 min-w-0">
                      ${byline('r')}
                      ${noteBody('r', 'Edit reply')}
                      ${noteActions('r', false)}
                    </div>
                  </div>
                </template>
                <template x-if="noteReplyOn === item.note.id">
                  <fieldset :disabled="!ticketCanEdit(selectedTicket) || noteReplySubmitting" class="detail-note-editor">
                    <textarea x-model="noteReplyDraft" x-init="$nextTick(() => $el.focus())" placeholder="Reply…" aria-label="Reply" ${submitKeys('submitReply')} @keydown.escape.stop="noteCancelReply()" class="w-full min-h-[52px] resize-y bg-transparent text-sm"></textarea>
                    <div class="detail-note-controls justify-end">
                      <button type="button" class="btn-outline" @click="noteCancelReply()">Cancel</button>
                      <button type="button" class="btn-accent" @click="submitReply()" :disabled="!noteReplyDraft.trim()" x-text="noteReplySubmitting ? 'Replying…' : 'Reply'"></button>
                    </div>
                  </fieldset>
                </template>
              </div>
            </div>
          </article>
        </template>
      </div></template>
    </div>
  </div>
  <div class="detail-notes-dock px-6 pb-4">
    <div class="detail-notes-measure flex min-h-0 flex-col gap-2.5">
      <div x-show="noteRecoveryItems().length" class="detail-note-recoveries flex flex-col gap-2.5">
        <template x-for="draft in noteRecoveryItems()" :key="draft.id">
          <section class="detail-note-recovery" aria-label="Recoverable note draft">
            <div class="detail-note-recovery-main flex items-start gap-2.5">
              <span class="mt-0.5 text-warn">${infoIcon}</span>
              <div class="min-w-0">
                <p class="text-tx-2">
                  <strong class="font-semibold text-tx-hi" :role="draft.reason ? null : 'status'" x-text="draft.reason ? 'Note action needs review.' : 'Unsent draft recovered.'"></strong>
                  <span x-show="draft.kind !== 'Add'" x-text="draft.kind + (draft.text ? ' · ' : '')"></span><q x-show="draft.text" x-text="draft.excerpt" :aria-label="draft.excerpt === draft.text ? 'Retained note text' : null"></q>
                </p>
                <p x-show="draft.reason || draft.unresolved" class="mt-1 text-tx-3" role="status"
                   x-text="draft.reason || 'Kontora could not match this draft to its original note.'"></p>
                <template x-if="draft.excerpt !== draft.text">
                  <details>
                    <summary class="text-accent-bright">Show full text</summary>
                    <pre class="whitespace-pre-wrap select-text" aria-label="Retained note text" x-text="draft.text"></pre>
                  </details>
                </template>
              </div>
            </div>
            <div class="detail-note-controls justify-end ml-auto">
              <button type="button" class="btn-outline" x-show="['Add', 'Reply', 'Edit'].includes(draft.kind)" :disabled="!noteCanRestoreRecovery(draft)"
                      @click="if (noteRestoreRecovery(draft.id) === 'Add') $el.closest('[data-detail-notes]').querySelector('[x-model=noteDraft]').focus()">${restoreIcon}Restore to editor</button>
              <button type="button" class="detail-note-ghost" @click="noteDismissRecovery(draft.id)">Discard</button>
            </div>
          </section>
        </template>
      </div>
      <fieldset :disabled="!ticketCanEdit(selectedTicket) || noteSubmitting" class="detail-notes-composer flex items-start gap-3 rounded-xl border border-edge-input bg-surface-deep">
        <span class="note-avatar" aria-hidden="true" data-pipe-color="mauve" x-text="(noteMe() || '·').charAt(0)"></span>
        <div class="flex-1 min-w-0">
          <textarea x-model="noteDraft" placeholder="Add a note for the next stage…" aria-label="Add a note" ${submitKeys('submitNote')} @keydown.escape.stop class="w-full min-h-[52px] resize-y bg-transparent text-sm leading-[1.6] text-tx"></textarea>
          <div class="detail-note-controls mt-1">
            <span class="flex-1 text-xs text-tx-3" x-text="ticketCanEdit(selectedTicket) ? 'Markdown · Ctrl+Enter to add' : 'Notes are read only'"></span>
            <button type="button" class="btn-accent ml-auto" @click="submitNote()" :disabled="!noteDraft.trim() || noteSubmitting" x-text="noteSubmitting ? 'Adding…' : 'Add note'"></button>
          </div>
        </div>
      </fieldset>
    </div>
  </div>
</div>`;
