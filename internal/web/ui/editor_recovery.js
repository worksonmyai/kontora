const labels = {
  description: 'Description', pipeline: 'Workflow', path: 'Path', agent: 'Agent', branch: 'Branch', base_branch: 'Base branch',
};

const recoveryMarkup = `
<section aria-label="Unsaved draft" class="px-4 py-2 text-sm bg-surface-900 break-words">
  <p role="alert" class="text-warn" x-show="!mobileDescriptionFocused()" x-text="editorFailure()"></p>
  <div class="flex flex-wrap items-center gap-2">
    <button type="button" class="btn-outline" @click="copyEditorDraft()">Copy draft</button>
    <button type="button" class="btn-outline" :disabled="!!editorReview?.loading" @click="reviewEditorDraft(true)">Use current version</button>
    <button type="button" class="btn-outline" :disabled="!!editorReview?.loading" @click="reviewEditorDraft(false)">Review my changes</button>
  </div>
  <p role="status" x-text="editorReview?.loading ? 'Loading the current version…' : editorReview?.error"></p>
  <template x-if="editorReview?.full">
    <div>
      <template x-for="row in editorReview.rows" :key="row.field">
        <div class="mt-2">
          <h3 class="font-semibold" x-text="row.label"></h3>
          <p class="text-tx-3">Current version</p>
          <div class="whitespace-pre-wrap" x-text="row.current || '(empty)'"></div>
          <p class="text-tx-3">My draft</p>
          <div class="whitespace-pre-wrap" x-text="row.draft || '(empty)'"></div>
        </div>
      </template>
      <p class="my-2" x-text="editorReview.discard ? 'Discard your draft and use the current version?' : editorReview.rows.length ? 'Replace the fields shown above with your draft?' : 'The current version already includes your changes.'"></p>
      <button type="button" class="btn-accent" @click="confirmEditorReview()" :disabled="editorComposing"
              x-text="editorReview.discard ? 'Discard draft' : editorReview.rows.length ? 'Save my changes' : 'Accept current version'"></button>
      <button type="button" class="btn-outline" @click="editorReview = null">Cancel</button>
    </div>
  </template>
</section>`;

export function editorRecovery() {
  let request = 0;
  return {
    editorRecoveryMarkup: recoveryMarkup,
    editorReview: null,
    editorComposing: false,

    editorComposition(event, composing) {
      if (!event.target.getAttribute('x-model')?.startsWith('editForm.')) return;
      this.editorComposing = composing;
      if (!composing && event.target.getAttribute('x-model') === 'editForm.body') {
        if (this.selectedEpic) this.epicDebounceBrief();
        else this.debounceSaveEdit();
      }
    },

    editorFailure() {
      const key = this.ticketKey(this.selectedTicket || this.selectedEpic);
      return key && this._editorSaves[key]?.blockReason;
    },

    async copyEditorDraft() {
      const key = this.ticketKey(this.selectedTicket || this.selectedEpic);
      const state = this._editorSaves[key];
      if (!state?.failed) return;
      const draft = { ...state.draft, ...this._liveEditorDraft(key) };
      const fields = Object.keys(draft).filter(field => field !== 'description' &&
        (draft[field] !== state.ack[field] || state.attempted.includes(field)));
      const header = fields.map(field => `${labels[field]}: ${draft[field]}`).join('\n');
      try {
        await navigator.clipboard.writeText((header ? header + '\n\n' : '') + draft.description);
        this.showToast('Draft copied');
      } catch {
        this.showToast('Could not copy the draft. Select the text and copy it manually.');
      }
    },

    async reviewEditorDraft(discard = false) {
      const key = this.ticketKey(this.selectedTicket || this.selectedEpic);
      const state = this._editorSaves[key];
      if (!state?.failed || state.pending || this.editorComposing || this.detailLoading) return;
      const update = this.selectedEpic ? this._epicUpdateSeq : this._selectedTicketUpdateSeq;
      const seq = ++request;
      this.editorReview = { key, seq, loading: true };
      const current = () => this.editorReview?.seq === seq && !this._appDestroyed &&
        this.ticketKey(this.selectedTicket || this.selectedEpic) === key && this._editorSaves[key] === state;
      const message = 'Could not load the current version. Your draft is still here.';
      try {
        const full = await this.ticketRead(signal => this.readExactTicket(key, signal, message, current));
        if (!current()) return;
        if (!this._validEditorTicket(key, full)) throw new Error(message);
        const draft = { ...state.draft, ...this._liveEditorDraft(key) };
        const snapshot = this._editorSnapshot(full);
        // A lost response can hide a successful save, even if the user has
        // since typed the original value back into the form.
        const rows = Object.keys(draft).filter(field => draft[field] !== snapshot[field] &&
          (draft[field] !== state.ack[field] || state.attempted.includes(field)))
          .map(field => ({ field, label: labels[field], current: snapshot[field], draft: draft[field] }));
        this.editorReview = { key, full, draft, rows, discard, update };
      } catch {
        if (current()) this.editorReview = { error: message };
      }
    },

    confirmEditorReview() {
      const review = this.editorReview;
      if (!review?.full || this.editorComposing) return false;
      const { key, full, draft, rows, discard } = review;
      const state = this._editorSaves[key];
      if (key !== this.ticketKey(this.selectedTicket || this.selectedEpic) || !state?.failed || state.pending) return false;
      if (!this._sameEditorDraft(draft, { ...state.draft, ...this._liveEditorDraft(key) })) {
        this.editorReview = { error: 'Your draft changed. Review it again.' };
        return false;
      }
      const epic = !!this.selectedEpic;
      if (review.update !== (epic ? this._epicUpdateSeq : this._selectedTicketUpdateSeq)) {
        this.editorReview = { error: 'The ticket changed. Review it again.' };
        return false;
      }
      if (!discard && rows.length && (epic ? !this.epicCanEditBrief() || !this.epicBriefWritable(full) :
          !this.editing || !this.editorCanEdit() || !this.editorCanEdit(full) || this.editorClaimLocked())) {
        this.editorReview = { error: 'You cannot save edits to this ticket right now.' };
        return false;
      }
      if (epic) ++this._epicUpdateSeq;
      else ++this._selectedTicketUpdateSeq;
      this._applyEditorTicket(key, full);
      this.editorReview = null;
      if (this.error === state.blockReason) this.error = null;
      delete this._editorSaves[key];
      const next = this._loadEditorDraft(full, this._editorSnapshot(full));
      if (!discard) for (const row of rows) next.draft[row.field] = row.draft;
      this._showEditorDraft(next.draft);
      if (discard || !rows.length) return true;
      return epic ? this.epicFlushBrief() : this.flushEditSave();
    },
  };
}
