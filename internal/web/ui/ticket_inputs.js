import { applyPRResult, lookupPR, newPRField, parsePRLink } from './pr_field.js';
import { applyBranchResult, branchInputValue, branchReady, editBranchField, lookupBranch, newBranchField, restoreBranchField } from './branch_field.js';
import { ticketInputBranchMarkup, ticketInputPRMarkup } from './detail_markup/inputs.js';

const editableStatuses = ['open', 'todo', 'paused', 'human_review'];
const lookupFailures = new Set(['invalid', 'unconfigured', 'merged', 'closed', 'fork', 'notfound', 'auth', 'network', 'changed', 'unverifiable']);
const branchFailures = new Set(['invalid', 'unsafe', 'missing', 'behind', 'diverged', 'occupied', 'unconfigured', 'network', 'changed']);
const prRefs = ['path', 'branch', 'base_branch'];
const checkoutTypes = new Set(['github_pr', 'git_branch']);
const scalarTypes = new Set(['text', 'textarea', 'choice', 'boolean', 'url', 'ticket']);
const branchKeys = ['project', 'branch', 'source', 'sha', 'origin_sha', 'base', 'base_sha'];
const textPresent = value => typeof value === 'string' && !!value.trim();
const isBranch = value => value !== null && typeof value === 'object' && value.type === 'git_branch';
const isFile = value => value !== null && typeof value === 'object' && value.type === 'file';
// A pull request reference never selects the checkout.
const isRef = value => value !== null && typeof value === 'object' && value.type === 'github_pr_ref';
const isPR = value => value !== null && typeof value === 'object' && typeof value.url === 'string' && !isBranch(value) && !isFile(value) && !isRef(value);
const ownInput = (inputs, id) => inputs && Object.hasOwn(inputs, id) ? inputs[id] : undefined;
const sameBranch = (a, b) => branchKeys.every(key => (a?.[key] || '') === (b?.[key] || ''));

export function storedTicketPR(ticket) {
  return Object.values(ticket?.inputs || {}).find(isPR) || null;
}

export function storedTicketBranch(ticket) {
  return Object.values(ticket?.inputs || {}).find(isBranch) || null;
}

export function safeTicketPRURL(value) {
  return typeof value === 'string' ? parsePRLink(value)?.url || '' : '';
}

export function workflowInputs(config, workflow) {
  return (config?.pipeline_infos || []).find(info => info.name === workflow)?.inputs || [];
}

function inputPresent(definition, value) {
  if (definition.type === 'boolean') return typeof value === 'boolean';
  if (definition.type === 'file') return isFile(value) && /^[0-9a-f]{32}$/.test(value.id || '') && textPresent(value.sha256);
  if (definition.type === 'choice') return textPresent(value) && (definition.options || []).includes(value);
  if (scalarTypes.has(definition.type)) return textPresent(value);
  if (definition.type === 'github_pr_ref') {
    return isRef(value) && !!safeTicketPRURL(value.url) && textPresent(value.head_sha) && textPresent(value.head_repo);
  }
  if (definition.type === 'git_branch') {
    return isBranch(value) && textPresent(value.project) && textPresent(value.branch) && textPresent(value.base) &&
      textPresent(value.sha) && textPresent(value.base_sha) && ['local', 'origin'].includes(value.source);
  }
  return definition.type === 'github_pr' && isPR(value) && !!safeTicketPRURL(value.url) &&
    textPresent(value.repo) && Number.isSafeInteger(value.number) && value.number > 0 &&
    textPresent(value.head) && textPresent(value.branch) && textPresent(value.base);
}

function missingInputs(definitions, inputs) {
  return definitions.filter(definition => definition.required && !inputPresent(definition, ownInput(inputs, definition.id)));
}

function inputLabel(input) {
  return input.label || (input.type === 'github_pr' ? 'Pull request' : input.type === 'git_branch' ? 'Branch' : input.id.replaceAll('_', ' '));
}

function inputList(definitions) {
  return new Intl.ListFormat('en').format(definitions.map(input =>
    input.type === 'github_pr' ? 'a pull request' : input.type === 'git_branch' ? 'a branch' : '“' + inputLabel(input) + '”'));
}

function canUseLookup(field) {
  return ['found', 'changed'].includes(field?.status) && textPresent(field.pr?.sha) &&
    textPresent(field.pr?.head) && textPresent(field.pr?.base) && !!safeTicketPRURL(field.pr?.url || field.url);
}

function updatedRef(field) {
  const { url, sha, head_repo, state } = field.pr;
  return { url: safeTicketPRURL(url || field.url), sha, head_repo, state };
}

function updatedPR(field) {
  const pr = field.pr;
  return { url: safeTicketPRURL(pr.url || field.url), head: pr.sha, base: pr.base, expected_branch: pr.head, expected_path: pr.path };
}

// The form value of a stored scalar: booleans are edited as 'true' or 'false'.
function scalarFormValue(saved) {
  return typeof saved === 'boolean' ? String(saved) : typeof saved === 'string' ? saved : '';
}

function inputPatch(draft) {
  return Object.fromEntries(draft.rows.flatMap(row => {
    if (scalarTypes.has(row.type)) {
      if (row.value === scalarFormValue(row.saved)) return [];
      // An empty value removes the input; explicit false stays false.
      if (row.type === 'boolean') return [[row.id, row.value === '' ? null : row.value === 'true']];
      return [[row.id, row.value]];
    }
    if (row.type === 'git_branch') {
      if (!row.branchEdited || !branchReady(row.field)) return [];
      const value = branchInputValue(row.field);
      return row.field.status === 'changed' || !isBranch(row.saved) || !sameBranch(value, row.saved) ? [[row.id, value]] : [];
    }
    if (!row.prEdited || !canUseLookup(row.field)) return [];
    if (row.type === 'github_pr_ref') {
      const value = updatedRef(row.field);
      return row.field.status === 'changed' || !isRef(row.saved) || value.url !== safeTicketPRURL(row.saved.url) ||
        value.sha !== row.saved.head_sha ? [[row.id, value]] : [];
    }
    const value = updatedPR(row.field);
    // A changed result must be acknowledged even if GitHub moved back to the stored values.
    return row.field.status === 'changed' || value.url !== safeTicketPRURL(row.saved?.url) ||
      value.head !== row.saved?.head || value.base !== row.saved?.base || row.field.pr.head !== row.saved?.branch ? [[row.id, value]] : [];
  }));
}

function inputStamp(value) {
  if (isBranch(value)) return JSON.stringify(branchKeys.map(key => value[key] || ''));
  if (isRef(value)) return JSON.stringify([safeTicketPRURL(value.url), value.head_sha, value.head_repo]);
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
    ticketStoredBranch(ticket = this.selectedTicket) { return storedTicketBranch(ticket); },
    // Names the input that owns path, branch and base, or '' when the ticket has none.
    ticketCheckoutSource(ticket = this.selectedTicket) {
      const pr = storedTicketPR(ticket);
      if (pr) return 'from PR #' + pr.number;
      return storedTicketBranch(ticket) ? 'from branch input' : '';
    },
    ticketSafePRURL: safeTicketPRURL,
    ticketInputPRMarkup(row, prefix) {
      return ticketInputPRMarkup(row, prefix, this.ticketInputCurrentDraft()?.workflow);
    },
    ticketInputBranchMarkup(row, prefix) {
      return ticketInputBranchMarkup(row, prefix, this.ticketInputCurrentDraft()?.workflow);
    },
    ticketInputOptions(row) {
      if (row.type === 'boolean') return [{ value: 'true', label: 'Yes' }, { value: 'false', label: 'No' }];
      return (row.options || []).map(value => ({ value, label: value }));
    },
    // A file is served only to this ticket, as a download.
    ticketInputFileURL(row, ticket = this.selectedTicket) {
      if (!isFile(row.saved) || !ticket?.id || this.isSecondary(ticket) || !/^[0-9a-f]{32}$/.test(row.saved.id || '')) return '';
      return '/api/tickets/' + encodeURIComponent(ticket.id) + '/files/' + row.saved.id;
    },
    ticketInputRefText(row) {
      const ref = row.saved;
      if (!isRef(ref)) return '';
      const head = (ref.head_repo && ref.head_repo !== ref.repo ? ref.head_repo + ':' : '') + (ref.head_branch || '');
      return `${ref.state || 'open'} · ${head} → ${ref.base_branch || ''} · ${String(ref.head_sha || '').slice(0, 7)} reviewed`;
    },
    ticketInputDisplay(row) {
      if (isFile(row.saved)) return `${row.saved.name} · ${row.saved.size} bytes · sha256 ${String(row.saved.sha256).slice(0, 12)}…`;
      if (typeof row.saved === 'boolean') return row.saved ? 'Yes' : 'No';
      if (scalarTypes.has(row.type) && textPresent(row.saved)) return row.saved;
      return row.required ? 'Required · not set' : 'Not set';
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
        if (definitions.some(definition => definition.id === id) ||
            !(isPR(saved) || isRef(saved) || isBranch(saved) || isFile(saved) || typeof saved === 'string' || typeof saved === 'boolean')) continue;
        const declared = template?.inputs?.find(input => input.id === id);
        // Keep the template's type when it still matches the stored value.
        const textType = declared && scalarTypes.has(declared.type) && declared.type !== 'boolean' ? declared.type : 'text';
        const type = isPR(saved) ? 'github_pr' : isRef(saved) ? 'github_pr_ref' : isBranch(saved) ? 'git_branch' : isFile(saved) ? 'file' : typeof saved === 'boolean' ? 'boolean' : textType;
        const label = declared?.label || inputLabel({ id, type });
        rows.push({ id, label, type, saved, ...(type === 'choice' ? { options: declared.options } : {}) });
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
      // Files are fixed when the ticket is created.
      const rows = this.ticketInputRows().filter(row => row.type !== 'file');
      if (!rows.length) return;
      // Edit only the checkout input the workflow declares, so a leftover
      // value cannot claim the ticket's path and branches.
      const declared = workflowInputs(this.configCache, this.selectedTicket.pipeline).find(input => checkoutTypes.has(input.type));
      editTrigger = trigger;
      this._ticketMakeInputDraft(rows.filter(row => !checkoutTypes.has(row.type) || !declared || row.id === declared.id), null);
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
      const file = missing.find(input => input.type === 'file');
      if (file) {
        this.showToast?.(`${next} needs the file “${inputLabel(file)}”. Attach files when you create a ticket.`);
        return;
      }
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
          const field = input.type === 'github_pr' ? newPRField() : input.type === 'github_pr_ref' ? newPRField('reference') :
            input.type === 'git_branch' ? newBranchField('', ticket.id) : null;
          return { ...input, label: inputLabel(input), saved, stamp: inputStamp(saved),
            value: scalarFormValue(saved), prEdited: false, branchEdited: false, field };
        }),
      };
      for (const row of this.ticketInputDraft.rows) {
        if (row.type === 'git_branch') {
          if (isBranch(row.saved)) restoreBranchField(row.field, row.saved, ticket.path);
          continue;
        }
        if (!row.field) continue;
        if (row.type === 'github_pr_ref') {
          if (isRef(row.saved)) {
            const { url, repo, number, title, state, head_repo, head_branch: head, head_sha: sha, base_branch: base } = row.saved;
            row.field.url = url;
            applyPRResult(row.field, { status: 'found', pr: { url, repo, number, title, state, head_repo, sha, head, base,
              fork: head_repo !== repo ? head_repo : '' } });
          }
          continue;
        }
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
      return lookupPR(field, url, this.selectedTicket?.id || '');
    },

    _ticketInputBranchRow(field) {
      const draft = this.ticketInputCurrentDraft();
      if (!draft || draft.pending) return null;
      const row = draft.rows.find(row => row.field === field && row.type === 'git_branch');
      if (!row) return null;
      row.branchEdited = true;
      draft.error = '';
      return row;
    },

    ticketInputBranchEdit(field, key, value) {
      if (this._ticketInputBranchRow(field)) editBranchField(field, key, value);
    },

    ticketInputBranchLookup(field, force = false) {
      if (this._ticketInputBranchRow(field)) return lookupBranch(field, force);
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

    ticketInputCheckoutDiff() {
      const draft = this.ticketInputCurrentDraft();
      const ticket = this.selectedTicket;
      if (!draft || !ticket) return [];
      const branch = draft.rows.find(row => row.type === 'git_branch' && branchReady(row.field))?.field.info;
      const pr = draft.rows.find(row => row.type === 'github_pr' && canUseLookup(row.field))?.field.pr;
      const next = branch ? [branch.path, branch.branch, branch.base] : pr ? [pr.path || ticket.path, pr.head, pr.base] : null;
      if (!next) return [];
      return [
        ['path', ticket.path || 'not set', next[0] || 'not set'],
        ['branch', ticket.branch || 'not assigned', next[1]],
        ['base', ticket.base_branch || 'repo default', next[2]],
      ];
    },

    ticketInputSubmitLabel() {
      const draft = this.ticketInputCurrentDraft();
      if (!draft) return '';
      const changed = draft.rows.some(row => row.field?.status === 'changed');
      if (draft.pending) {
        const patch = Object.values(inputPatch(draft));
        return patch.some(value => value?.url) ? 'Checking PR…' : patch.some(value => value?.base_sha) ? 'Checking branch…' : 'Saving…';
      }
      if (changed) return draft.workflow === null ? 'Use new values and save' : 'Use new values and switch';
      return draft.workflow === null ? (draft.rows.length === 1 ? 'Save input' : 'Save inputs') : 'Switch to ' + draft.workflow;
    },

    ticketInputCanSave() {
      const draft = this.ticketInputCurrentDraft();
      if (!draft || draft.pending || this.detailLoading || this.lifecycleBusy(this.selectedTicket) || !this.ticketInputsEditable()) return false;
      const ready = draft.rows.every(row => scalarTypes.has(row.type) ? !row.required || (row.type === 'boolean' ? row.value !== '' : textPresent(row.value)) :
        row.type === 'git_branch' ? branchReady(row.field) || (!row.required && !isBranch(row.saved) && row.field.status === 'empty' && !row.field.branch.trim()) :
          canUseLookup(row.field) || (!row.required && !isPR(row.saved) && !isRef(row.saved) && !row.field?.url.trim()));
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
      if (![400, 409].includes(status)) return false;
      const branchRow = draft.rows.find(row => row.type === 'git_branch' && Object.hasOwn(inputs, row.id));
      if (branchRow && branchFailures.has(data?.status)) {
        applyBranchResult(branchRow.field, data, branchRow.field.info);
        return true;
      }
      if (!lookupFailures.has(data?.status)) return false;
      const row = draft.rows.find(row => ['github_pr', 'github_pr_ref'].includes(row.type) && Object.hasOwn(inputs, row.id));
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
      const keys = storedTicketPR(ticket) || storedTicketBranch(ticket) ? ['pipeline', ...prRefs] : ['pipeline'];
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
