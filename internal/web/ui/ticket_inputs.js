import { applyPRResult, lookupPR, newPRField, parsePRLink } from './pr_field.js';
import { ticketInputPRMarkup } from './detail_markup/inputs.js';

const editableStatuses = ['open', 'todo', 'paused', 'human_review'];
const lookupFailures = new Set(['invalid', 'unconfigured', 'merged', 'closed', 'fork', 'notfound', 'auth', 'network', 'changed']);
const prRefs = ['path', 'branch', 'base_branch'];
const textPresent = value => typeof value === 'string' && !!value.trim();
const isPR = value => value !== null && typeof value === 'object' && typeof value.url === 'string';
const ownInput = (inputs, id) => inputs && Object.hasOwn(inputs, id) ? inputs[id] : undefined;

export function storedTicketPR(ticket) {
  return Object.values(ticket?.inputs || {}).find(isPR) || null;
}

export function safeTicketPRURL(value) {
  return typeof value === 'string' ? parsePRLink(value)?.url || '' : '';
}

export function workflowInputs(config, workflow) {
  return (config?.pipeline_infos || []).find(info => info.name === workflow)?.inputs || [];
}

function inputPresent(definition, value) {
  if (definition.type === 'text') return textPresent(value);
  return definition.type === 'github_pr' && isPR(value) && !!safeTicketPRURL(value.url) &&
    textPresent(value.repo) && Number.isSafeInteger(value.number) && value.number > 0 &&
    textPresent(value.head) && textPresent(value.branch) && textPresent(value.base);
}

function missingInputs(definitions, inputs) {
  return definitions.filter(definition => definition.required && !inputPresent(definition, ownInput(inputs, definition.id)));
}

function inputLabel(input) {
  return input.label || (input.type === 'github_pr' ? 'Pull request' : input.id.replaceAll('_', ' '));
}

function inputList(definitions) {
  return new Intl.ListFormat('en').format(definitions.map(input => input.type === 'github_pr' ? 'a pull request' : '“' + inputLabel(input) + '”'));
}

function canUseLookup(field) {
  return ['found', 'changed'].includes(field?.status) && textPresent(field.pr?.sha) &&
    textPresent(field.pr?.head) && textPresent(field.pr?.base) && !!safeTicketPRURL(field.pr?.url || field.url);
}

function updatedPR(field) {
  const pr = field.pr;
  return { url: safeTicketPRURL(pr.url || field.url), head: pr.sha, base: pr.base, expected_branch: pr.head, expected_path: pr.path };
}

function inputPatch(draft) {
  return Object.fromEntries(draft.rows.flatMap(row => {
    if (row.type === 'text') return row.value !== (row.saved || '') ? [[row.id, row.value]] : [];
    if (!row.prEdited || !canUseLookup(row.field)) return [];
    const value = updatedPR(row.field);
    // A changed result must be acknowledged even if GitHub moved back to the stored values.
    return row.field.status === 'changed' || value.url !== safeTicketPRURL(row.saved?.url) ||
      value.head !== row.saved?.head || value.base !== row.saved?.base || row.field.pr.head !== row.saved?.branch ? [[row.id, value]] : [];
  }));
}

function inputStamp(value) {
  return isPR(value) ? JSON.stringify([safeTicketPRURL(value.url), value.head, value.branch, value.base]) : value;
}

export function kontoraTicketInputs() {
  let sequence = 0;
  let editTrigger = null;
  return {
    ticketInputDraft: null,
    get ticketWorkflowDialogOpen() { return this.ticketInputCurrentDraft()?.workflow != null; },

    ticketTemplateName(ticket = this.selectedTicket) {
      const id = ticket?.template;
      return (this.configCache?.templates || []).find(item => item.id === id)?.name || id || '';
    },

    ticketStoredPR(ticket = this.selectedTicket) { return storedTicketPR(ticket); },
    ticketSafePRURL: safeTicketPRURL,
    ticketInputPRMarkup(row, prefix) {
      return ticketInputPRMarkup(row, prefix, this.ticketInputCurrentDraft()?.workflow);
    },

    ticketRunInputBlock(ticket = this.selectedTicket) {
      if (!ticket?.pipeline || this.isSecondary(ticket) || ticket.kind === 'epic') return '';
      const missing = missingInputs(workflowInputs(this.configCache, ticket.pipeline), ticket.inputs);
      if (!missing.length) return '';
      return `${ticket.pipeline} needs ${inputList(missing)}. Add ${missing.length === 1 ? 'it' : 'them'} in Inputs before running.`;
    },

    ticketInputRows(ticket = this.selectedTicket) {
      if (!ticket) return [];
      const definitions = workflowInputs(this.configCache, ticket.pipeline);
      const stored = ticket.inputs || {};
      const rows = definitions.map(definition => ({ ...definition, label: inputLabel(definition), saved: ownInput(stored, definition.id) }));
      const template = (this.configCache?.templates || []).find(item => item.id === ticket.template);
      // A template or an older workflow can leave inputs the current workflow does not declare.
      for (const [id, saved] of Object.entries(stored)) {
        if (definitions.some(definition => definition.id === id) || !(isPR(saved) || typeof saved === 'string')) continue;
        const type = isPR(saved) ? 'github_pr' : 'text';
        const label = template?.inputs?.find(input => input.id === id)?.label || inputLabel({ id, type });
        rows.push({ id, label, type, saved });
      }
      return rows;
    },

    ticketInputsBusyReview(ticket) {
      return !!ticket && (!!ticket.graph_execution?.wait_authority || Object.hasOwn(this.plannotatorInFlight || {}, ticket.id));
    },

    ticketInputsEditable(ticket = this.selectedTicket) {
      return !!ticket && !this.isSecondary(ticket) && this.ticketCanEdit(ticket) && ticket.kind !== 'epic' &&
        !this.executionActive(ticket) && !this.ticketInputsBusyReview(ticket) && editableStatuses.includes(ticket.status);
    },

    ticketInputsEditReason(ticket = this.selectedTicket) {
      if (!this.ticketInputsEditable(ticket)) {
        if (this.isSecondary(ticket) || !this.ticketCanEdit(ticket)) return 'Inputs are read-only for this ticket.';
        if (this.ticketInputsBusyReview(ticket)) return 'Finish the pending review or workflow wait before editing inputs.';
        return 'Edit inputs while the ticket is Open, Queued, Paused, or in Human review.';
      }
      return '';
    },

    ticketInputCurrentDraft() {
      const draft = this.ticketInputDraft;
      return this.currentView === 'board' && draft && this.ticketKey(this.selectedTicket) === draft.key ? draft : null;
    },

    ticketInputInlineDraft() {
      const draft = this.ticketInputCurrentDraft();
      return draft?.workflow === null && this.ticketInputsEditable() ? draft : null;
    },

    ticketStartInputEdit(trigger) {
      if (this.detailLoading || this.lifecycleBusy(this.selectedTicket) || !this.ticketInputsEditable() || this.ticketInputCurrentDraft()) return;
      const rows = this.ticketInputRows();
      if (!rows.length) return;
      const declaredPR = workflowInputs(this.configCache, this.selectedTicket.pipeline).find(input => input.type === 'github_pr');
      editTrigger = trigger;
      this._ticketMakeInputDraft(rows.filter(row => row.type !== 'github_pr' || !declaredPR || row.id === declaredPR.id), null);
      const sequence = this.ticketInputDraft.sequence;
      this.$nextTick(() => {
        if (this.ticketInputCurrentDraft()?.sequence !== sequence) return;
        trigger?.closest('[data-ticket-inputs]')?.querySelector('fieldset input')?.focus();
      });
    },

    changeTicketWorkflow(event) {
      const el = event.target;
      const next = el.value;
      el.value = this.editForm.pipeline || '';
      const ticket = this.selectedTicket;
      if (!ticket || !this.editing || !this.editorCanEdit(ticket) || this.detailLoading || this.lifecycleBusy(ticket) ||
          this.editorClaimLocked() || next === (this.editForm.pipeline || '')) return;
      const missing = this.isSecondary(ticket) ? [] : missingInputs(workflowInputs(this.configCache, next), ticket.inputs);
      if (!missing.length) {
        this.resetTicketInputDraft();
        this.editForm.pipeline = next;
        el.value = next;
        return this.saveEdit();
      }
      this.rememberDialogTrigger?.('workflow-inputs', el);
      editTrigger = null;
      this._ticketMakeInputDraft(missing, next);
    },

    _ticketMakeInputDraft(definitions, workflow) {
      const ticket = this.selectedTicket;
      this.ticketInputDraft = {
        sequence: ++sequence, key: this.ticketKey(ticket), workflow, from: ticket.pipeline || '', pending: false, error: '',
        rows: definitions.map(input => {
          const saved = ownInput(ticket.inputs, input.id);
          return { ...input, label: inputLabel(input), saved, stamp: inputStamp(saved),
            value: typeof saved === 'string' ? saved : '', prEdited: false, field: input.type === 'github_pr' ? newPRField() : null };
        }),
      };
      for (const row of this.ticketInputDraft.rows) {
        if (!row.field) continue;
        if (isPR(row.saved)) {
          const { url, repo, number, title, head: sha, branch: head, base } = row.saved;
          row.field.url = url;
          applyPRResult(row.field, { status: 'found', pr: { url, repo, number, title, sha, head, base, path: ticket.path } });
        } else if (workflow && row.required && storedTicketPR(ticket)) {
          void this.ticketInputLookup(row.field, storedTicketPR(ticket).url);
        }
      }
    },

    ticketInputLookup(field, url) {
      const draft = this.ticketInputCurrentDraft();
      if (!draft || draft.pending) return;
      const row = draft.rows.find(row => row.field === field);
      if (!row) return;
      row.prEdited = true;
      draft.error = '';
      return lookupPR(field, url);
    },

    resetTicketInputDraft() {
      editTrigger = null;
      this.ticketInputDraft = null;
    },

    cancelTicketInputDraft() {
      const draft = this.ticketInputCurrentDraft();
      if (!draft || draft.pending) return;
      const trigger = editTrigger;
      this.resetTicketInputDraft();
      if (trigger) this.$nextTick(() => this.restoreUiFocus(trigger));
    },

    ticketWorkflowDialogCopy() {
      const draft = this.ticketInputCurrentDraft();
      if (draft?.workflow == null) return '';
      const kept = draft.from ? 'The ticket keeps ' + draft.from : 'The ticket keeps its current settings';
      return `${draft.workflow} needs ${inputList(draft.rows)}. ${kept} until you switch.`;
    },

    ticketInputPRDiff() {
      const draft = this.ticketInputCurrentDraft();
      const field = draft?.rows.find(row => canUseLookup(row.field))?.field;
      const ticket = this.selectedTicket;
      if (!field || !ticket) return [];
      return [
        ['path', ticket.path || 'not set', field.pr.path || ticket.path || 'not set'],
        ['branch', ticket.branch || 'not assigned', field.pr.head],
        ['base', ticket.base_branch || 'repo default', field.pr.base],
      ];
    },

    ticketInputSubmitLabel() {
      const draft = this.ticketInputCurrentDraft();
      if (!draft) return '';
      const changed = draft.rows.some(row => row.field?.status === 'changed');
      if (draft.pending) return Object.values(inputPatch(draft)).some(isPR) ? 'Checking PR…' : 'Saving…';
      if (changed) return draft.workflow === null ? 'Use new values and save' : 'Use new values and switch';
      return draft.workflow === null ? (draft.rows.length === 1 ? 'Save input' : 'Save inputs') : 'Switch to ' + draft.workflow;
    },

    ticketInputCanSave() {
      const draft = this.ticketInputCurrentDraft();
      if (!draft || draft.pending || this.detailLoading || this.lifecycleBusy(this.selectedTicket) || !this.ticketInputsEditable()) return false;
      const ready = draft.rows.every(row => row.type === 'text' ? !row.required || textPresent(row.value) :
        canUseLookup(row.field) || (!row.required && !isPR(row.saved) && !row.field?.url.trim()));
      return ready && (draft.workflow !== null || Object.keys(inputPatch(draft)).length > 0);
    },

    async submitTicketInputDraft() {
      if (!this.ticketInputCanSave()) return;
      const draft = this.ticketInputCurrentDraft();
      const { key } = draft;
      const mine = () => !this._appDestroyed && this.ticketInputCurrentDraft()?.sequence === draft.sequence;
      const payload = { inputs: inputPatch(draft) };
      if (draft.workflow !== null) payload.pipeline = draft.workflow;
      draft.pending = true;
      draft.error = '';
      this.lifecyclePending = { __proto__: null, ...this.lifecyclePending, [key]: 'workflow-inputs' };
      try {
        if (!await this.lifecycleDraftBarrier(key)) throw new Error('Save the ticket’s other changes first.');
        if (!mine()) return;
        const ticket = this.selectedTicket;
        if (!this.ticketInputsEditable(ticket)) throw new Error('The ticket no longer allows input edits.');
        if ((ticket.pipeline || '') !== draft.from || draft.rows.some(row => row.stamp !== inputStamp(ownInput(ticket.inputs, row.id)))) {
          throw new Error('The workflow or its inputs changed. Cancel and open the form again.');
        }
        let update = this._selectedTicketUpdateSeq;
        const res = await fetch(this.ticketURL(key, '', 'PUT'), {
          method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload),
        });
        this.checkTicketWriteAuth?.(res);
        const data = await res.json().catch(() => null);
        if (!res.ok) {
          if (mine() && this._ticketInputLookupConflict(draft, payload.inputs, res.status, data)) return;
          throw new Error(data?.error || 'Could not save the workflow inputs.');
        }
        if (!this.sameTicket(data, ticket)) throw new Error('The save returned a different ticket. Refresh before trying again.');
        let full = data;
        // A live update can arrive while the save response is in transit.
        while (mine() && update !== this._selectedTicketUpdateSeq) {
          update = this._selectedTicketUpdateSeq;
          full = await this.ticketRead(signal => this.readExactTicket(key, signal, 'Could not refresh the saved inputs.'));
        }
        if (!mine()) return;
        this.queueTicketUpdate(full, { openTerminal: false, inputSave: true });
        const trigger = editTrigger;
        this.resetTicketInputDraft();
        if (trigger) this.$nextTick(() => this.restoreUiFocus(trigger));
        this.showToast(draft.workflow === null ? 'Saved inputs for ' + ticket.id : ticket.id + ' switched to ' + draft.workflow);
        return true;
      } catch (e) {
        if (mine()) draft.error = e.message;
        return false;
      } finally {
        if (this.lifecyclePending[key] === 'workflow-inputs') delete this.lifecyclePending[key];
        draft.pending = false;
      }
    },

    _ticketInputLookupConflict(draft, inputs, status, data) {
      if (![400, 409].includes(status) || !lookupFailures.has(data?.status)) return false;
      const row = draft.rows.find(row => row.field && Object.hasOwn(inputs, row.id));
      const url = safeTicketPRURL(data.pr?.url);
      if (!row || (url && url !== inputs[row.id].url)) return false;
      applyPRResult(row.field, data, row.field.pr);
      return true;
    },

    // Input saves do not go through the description editor. Adopt their saved
    // fields without discarding text the user has not saved yet.
    reconcileTicketInputEditor(ticket, inputSave) {
      const state = this._editorSaves[this.ticketKey(ticket)];
      if (!state || state.pending || !this.editing) return;
      const keys = storedTicketPR(ticket) ? ['pipeline', ...prRefs] : ['pipeline'];
      for (const key of keys) {
        if (!Object.hasOwn(state.ack, key) || state.draft[key] !== state.ack[key] || this.editForm[key] !== state.ack[key]) continue;
        state.ack[key] = state.draft[key] = state.target[key] = this.editForm[key] = ticket[key] || '';
      }
      if (inputSave && this.ticketDescriptionLoaded(ticket) && this._ordinaryEditorDraft().description === state.ack.description &&
          state.draft.description === state.ack.description) {
        const description = this.descriptionText(ticket);
        this._bodyLead = description.startsWith('\n') ? '\n' : '';
        this.editForm.body = description.slice(this._bodyLead.length);
        state.ack.description = state.draft.description = state.target.description = description;
        this.selectedTicket.title = ticket.title;
        this.selectedTicket.description = description;
        this.selectedTicket.description_tail = this.descriptionTail(ticket);
        this.selectedTicket.body = ticket.body;
      }
    },
  };
}
