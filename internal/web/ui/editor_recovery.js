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

const fieldControl = 'w-full rounded border border-surface-700/50 bg-surface-800 px-3 text-sm max-md:text-[16px] text-tx-2 focus:outline-hidden focus:border-accent/60';
const fieldMarkup = `
<section aria-label="Ticket fields" class="space-y-2 text-sm [overflow-wrap:anywhere]">
  <div class="flex items-center gap-3">
    <h2 class="side-label">Ticket fields</h2>
    <button type="button" class="text-xs text-accent hover:underline max-md:min-h-11" aria-label="Edit fields"
            x-show="!panel.editing && detailFieldsEditable(panel)" @click="panel.editing = true">Edit</button>
  </div>
  <p role="alert" class="text-warn" x-show="panel.current?.conflict">Stored fields conflict with existing ticket data. Restore or migrate the data before editing.</p>
  <template x-if="panel.error || (panel.current && panel.current.schema_revision !== configCache?.ticket_field_revision)">
    <div><p role="alert" class="text-warn" x-text="panel.error || 'Field definitions changed.'"></p>
      <button type="button" class="btn-outline" @click="refreshDetailFields()">Reload fields</button>
    </div>
  </template>
  <fieldset class="min-w-0 space-y-2" :disabled="!detailFieldsEditable(panel) || fieldDrafts[panel.id]?.pending || fieldDraftStale(panel)">
    <template x-for="row in detailFieldRows(panel)" :key="row.key">
      <div :data-ticket-field="row.key" class="space-y-1">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs text-tx-3"><span x-text="row.label"></span> <small class="font-mono" x-show="row.key !== row.label" x-text="row.key"></small></span>
          <button type="button" x-show="panel.editing && !row.invalid" class="text-xs text-accent max-md:min-h-11"
                  :aria-label="(row.enabled ? 'Clear ' : 'Set ') + row.label" x-text="row.enabled ? 'Clear' : 'Set'"
                  @click="changeDetailField(panel, row.key, row.enabled ? null : row.initial)"></button>
        </div>
        <p x-show="row.invalid" class="text-warn text-xs" x-text="row.key + ': incompatible value. Restore the matching declaration or migrate the data.'"></p>
        <p x-show="!row.invalid && (!panel.editing || !row.enabled)" class="whitespace-pre-wrap text-tx-2" x-text="row.enabled ? row.raw || '(empty string)' : 'Not set'"></p>
        <template x-if="panel.editing && row.enabled && !row.invalid && row.options.length">
          <select :aria-label="row.label" class="${fieldControl} h-[36px] max-md:h-[44px]" @change="changeDetailField(panel, row.key, $el.value)">
            <template x-for="choice in row.options" :key="choice">
              <option :value="choice" :selected="choice === row.raw" x-text="choice || '(empty string)'"></option>
            </template>
          </select>
        </template>
        <template x-if="panel.editing && row.enabled && !row.invalid && row.type === 'int'">
          <input type="text" inputmode="numeric" :aria-label="row.label" class="${fieldControl} h-[36px] max-md:h-[44px]"
                 :value="row.raw" @input="changeDetailField(panel, row.key, $el.value)">
        </template>
        <template x-if="panel.editing && row.enabled && !row.invalid && row.type === 'string' && !row.options.length">
          <textarea rows="2" :aria-label="row.label" class="${fieldControl} py-2" :value="row.raw" @input="changeDetailField(panel, row.key, $el.value)"></textarea>
        </template>
      </div>
    </template>
  </fieldset>
  <p role="alert" class="text-err" x-text="fieldDrafts[panel.id]?.error"></p>
  <template x-if="fieldDraftStale(panel)">
    <div class="space-y-2">
      <p role="alert" class="text-warn">Fields or definitions changed. Compare your draft with the current values before saving.</p>
      <template x-for="item in fieldDraftReview(panel)" :key="item.key">
        <div class="text-xs"><strong x-text="item.key"></strong>
          <p x-text="'Current: ' + item.current"></p><p x-text="'My draft: ' + item.draft"></p>
        </div>
      </template>
      <button type="button" class="btn-outline" @click="keepFieldDraft(panel)" :disabled="!canKeepFieldDraft(panel)">Keep my changes</button>
    </div>
  </template>
  <div class="flex flex-wrap gap-2" x-show="panel.editing">
    <button type="button" class="btn-outline" :disabled="!!fieldDrafts[panel.id]?.pending" @click="discardFieldDraft(panel)"
            x-text="fieldDrafts[panel.id] ? 'Discard changes' : 'Cancel'"></button>
    <button type="button" class="btn-accent" :disabled="!fieldDrafts[panel.id] || fieldDrafts[panel.id]?.pending || !detailFieldsEditable(panel) || fieldDraftStale(panel)"
            @click="saveDetailFields(panel)" x-text="fieldDrafts[panel.id]?.pending ? 'Saving…' : 'Save fields'"></button>
  </div>
</section>`;

export function editorRecovery() {
  let request = 0;
  return {
    editorRecoveryMarkup: recoveryMarkup,
    detailFieldsMarkup: fieldMarkup,

    fieldDraftStale(panel) {
      const base = this.fieldDrafts[panel.id]?.base;
      return !!base && (base.field_revision !== panel.current?.field_revision ||
        base.schema_revision !== panel.current?.schema_revision || base.schema_revision !== this.configCache?.ticket_field_revision);
    },

    fieldDraftReview(panel) {
      const current = panel.current;
      return Object.entries(this.fieldDrafts[panel.id]?.changes || {}).map(([key, raw]) => {
        const unavailable = !current || current.conflict || current.invalid?.includes(key) || !this.configCache?.ticket_fields?.[key];
        return { key, current: unavailable ? 'Unavailable' : JSON.stringify(current.fields[key]) ?? 'Not set',
          draft: raw === null ? 'Clear' : JSON.stringify(raw) };
      });
    },

    canKeepFieldDraft(panel) {
      const draft = this.fieldDrafts[panel.id];
      return draft && !draft.pending && this.detailFieldsEditable(panel) && Object.keys(draft.changes).every(key =>
        this.configCache.ticket_fields[key] && !panel.current.invalid?.includes(key));
    },

    keepFieldDraft(panel) {
      if (!this.canKeepFieldDraft(panel)) return;
      const changes = this.fieldDrafts[panel.id].changes;
      delete this.fieldDrafts[panel.id];
      // Rebase only the leaves shown in the comparison. Never resubmit the
      // previous whole snapshot, including after a lost successful response.
      for (const [key, raw] of Object.entries(changes)) this.changeDetailField(panel, key, raw);
    },

    discardFieldDraft(panel) {
      if (this.fieldDrafts[panel.id]?.pending) return;
      delete this.fieldDrafts[panel.id];
      panel.editing = false;
      if (!this.configCache?.ticket_field_revision) this.fieldPanel = null;
    },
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
