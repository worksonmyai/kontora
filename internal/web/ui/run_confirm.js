const runKinds = {
  annotation: 'Apply Plannotator annotations',
  rework: 'Plannotator rework',
  graph: 'Workflow graph',
  check: 'Workflow graph · check (no agent)',
  action: 'Workflow graph · plugin action (no agent)',
  condition: 'Workflow graph · next: command condition',
  wait: 'Workflow graph · wait',
  end: 'Workflow graph · finish without an agent',
};

export function runPreviewKind(preview) {
  if (!preview || preview.error) return '';
  if (preview.kind === 'action' && preview.action_mode) return `Workflow graph · plugin action ${preview.action_mode} (no agent)`;
  return runKinds[preview.kind] || (preview.stages?.length ? '' : 'Single run, no stages');
}

export function runReviewKey(ticket) {
  const preview = ticket.run_preview;
  const inputs = Object.keys(ticket.inputs || {}).sort().map(id => {
    const value = ticket.inputs[id];
    if (value?.type === 'git_branch') return [id, [value.project, value.branch, value.source, value.sha, value.base, value.base_sha]];
    if (value?.type === 'github_pr_ref') return [id, [value.url, value.state, value.head_repo, value.head_branch, value.head_sha, value.base_branch]];
    if (value?.type === 'file') return [id, [value.id, value.name, value.size, value.sha256]];
    // Text and booleans count by value, so true and false differ.
    return [id, typeof value === 'string' || typeof value === 'boolean' ? value : [value?.url, value?.head, value?.base]];
  });
  return JSON.stringify([preview && [preview.stages, preview.agent, preview.branch, preview.repo,
    preview.error, preview.kind, preview.action_mode, preview.config_revision], ticket.pipeline || '', ticket.stage || '',
    ticket.path || '', ticket.branch || '', ticket.base_branch || '', inputs,
    ticket.agent_override ? ticket.agent : '', [...(ticket.blockers || [])].sort()]);
}

// Where a branch input's checkout starts. The daemon refuses the run if the
// branch moved since the input was saved.
export function runCheckoutStart(ticket) {
  const value = Object.values(ticket?.inputs || {}).find(input => input?.type === 'git_branch');
  if (!value?.sha) return '';
  const from = value.source === 'origin' ? 'origin/' + value.branch : 'local ' + value.branch;
  return `${value.sha.slice(0, 7)} on ${from} · merges from origin/${value.base}`;
}

export function kontoraRunConfirm() {
  let previewSequence = 0;
  let mobileOrigin = null;
  return {
    runConfirmOpen: false,
    runConfirmLoading: false,
    runConfirmError: '',
    runConfirmPreview: null,

    async _readRunPreview(ticket) {
      return this.ticketRead(signal => this.readTicketJSON(this.ticketURL(ticket), signal, 'Could not read the saved run settings.'));
    },

    async openRunConfirm(ticket) {
      if (!this.lifecycleCanQueueSaved(ticket)) return this.dispatchLifecycle(ticket, 'start');
      const key = this.ticketKey(ticket);
      const seq = ++previewSequence;
      const origin = globalThis.document?.activeElement;
      const sheet = this.sheet?.type === 'run' ? this.sheet : null;
      mobileOrigin = sheet ? origin : null;
      const current = () => this.runConfirmOpen && seq === previewSequence && !this._appDestroyed &&
        (sheet ? this.sheet === sheet : this.ticketKey(this.selectedTicket) === key);
      this.runConfirmOpen = true;
      this.runConfirmLoading = true;
      this.runConfirmError = '';
      this.runConfirmPreview = null;
      try {
        if (!await this.lifecycleDraftBarrier(key)) throw new Error('Save the latest ticket changes before reviewing the run.');
        if (!current()) return;
        const fresh = await this._readRunPreview(ticket);
        if (!current()) return;
        if (!this.sameTicket(fresh, ticket) || !this._lifecycleCanQueueSaved(fresh)) throw new Error('The ticket changed. Close this dialog and try again.');
        const missingInputs = this.ticketRunInputBlock?.(fresh);
        if (missingInputs) throw new Error(missingInputs);
        if (!fresh.run_preview) throw new Error('The daemon did not return a run preview.');
        this.runConfirmPreview = {
          ...fresh.run_preview,
          command: this.lifecycleCommand(key, 'queue-saved'),
          reviewKey: runReviewKey(fresh),
          start: runCheckoutStart(fresh),
          blocker: this.ticketBlocker(fresh),
        };
      } catch (e) {
        if (current()) this.runConfirmError = e.message;
      } finally {
        if (current()) {
          this.runConfirmLoading = false;
          await this.$nextTick();
          if (current() && globalThis.document?.activeElement === origin) {
            const target = this.runConfirmError || this.runConfirmPreview?.error ? this.$refs.runConfirmCancel : this.$refs.runConfirmPrimary;
            target?.focus({ preventScroll: true });
          }
        }
      }
    },

    closeRunConfirm(restoreFocus) {
      if (!this.runConfirmOpen) return;
      ++previewSequence;
      this.runConfirmOpen = false;
      this.runConfirmLoading = false;
      this.runConfirmPreview = null;
      this.runConfirmError = '';
      mobileOrigin = null;
      if (this.sheet?.type === 'run') this.closeSheet(restoreFocus);
      else if (restoreFocus) this.$refs.runConfirmTrigger?.focus({ preventScroll: true });
    },

    ticketBlocker(ticket) {
      const id = ticket?.blockers?.[0];
      if (!id) return null;
      const holder = this.sameTicket(ticket, this.selectedTicket) && this.upstreamHolder();
      if (holder) return { id: holder.id, status: holder.status, missing: !!holder.missing, ref: holder };
      // Blocker IDs are unqualified. Use the resolved dependency before looking on the board.
      const dep = ticket.deps?.find(d => d.id === id);
      const source = dep?.source || ticket.source || 'primary';
      const ref = dep?.status || dep?.missing ? dep : this.sourceTicketById(id, { source });
      return { id, status: ref?.status, missing: !!ref?.missing,
        ref: { id, source, title: ref?.title, status: ref?.status, missing: !!ref?.missing } };
    },

    queueReason(ticket) {
      if (ticket?.status !== 'todo' || this.executionActive(ticket)) return null;
      const blocker = this.ticketBlocker(ticket);
      return blocker ? { kind: 'blocked', ...blocker } : { kind: 'queued' };
    },

    runConfirmBlockerMove(blocker = this.runConfirmPreview?.blocker) {
      if (!blocker || blocker.missing) return null;
      return this.sheet?.type === 'run' ? this.chainResumeMove(blocker.ref) : this.chainResumeMove();
    },

    runConfirmView() {
      const preview = this.runConfirmPreview;
      const blocker = preview?.blocker;
      const move = this.runConfirmBlockerMove(blocker);
      const error = this.runConfirmError || preview?.error || '';
      return {
        stages: preview?.stages || [],
        agent: preview?.agent || '',
        branch: preview?.branch || '',
        repo: preview?.repo || '',
        start: preview?.start || '',
        kind: error ? '' : runPreviewKind(preview),
        error,
        blocker: blocker ? {
          id: blocker.id,
          body: blocker.missing
            ? 'Couldn’t resolve ticket ' + blocker.id + '. Check the ID and configured ticket folders.'
            : 'The ticket is blocked. Queueing it does not start work.',
          action: move && this.sameTicket(move.ref, blocker.ref)
            ? move.wait ? move.label : 'Run ' + blocker.id + ' first'
            : '',
        } : null,
      };
    },

    async confirmRun() {
      const preview = this.runConfirmPreview;
      if (!this.runConfirmOpen || !preview || this.runConfirmView().error) return;
      const ticket = this.sheet?.type === 'run' ? this.sheet.ticket : this.selectedTicket;
      const seq = previewSequence;
      const result = await this.dispatchLifecycle(ticket, preview.command, {
        validateBeforeWrite: async current => {
          const fresh = await this._readRunPreview(current);
          return seq === previewSequence && this.sameTicket(fresh, current) && !this.ticketRunInputBlock?.(fresh) &&
            this._lifecycleCanQueueSaved(fresh) && runReviewKey(fresh) === preview.reviewKey &&
            this.sameRunBlocker(preview.blocker, this.ticketBlocker(fresh));
        },
      });
      if (seq !== previewSequence || !this.runConfirmOpen) return result;
      if (result.outcome === 'success') this.closeRunConfirm(true);
      else {
        this.runConfirmError = result.error || 'Run was not requested. Close this dialog and try again.';
        await this.$nextTick();
        if (seq === previewSequence && this.runConfirmOpen) this.$refs.runConfirmCancel?.focus({ preventScroll: true });
      }
      return result;
    },

    sameRunBlocker(a, b) {
      return !a && !b || !!a && !!b && this.sameTicket(a.ref, b.ref) && a.missing === b.missing;
    },

    runBlockerFirst() {
      if (!this.runConfirmOpen || !this.runConfirmView().blocker?.action) return;
      const move = this.runConfirmBlockerMove();
      const origin = mobileOrigin || this.$refs.runConfirmTrigger;
      this.closeRunConfirm(true);
      return this.dispatchWithDialogOrigin('init', this.ticketKey(move.ref), origin, () =>
        this.lifecycleCanQueueSaved(move.ref)
          ? this.dispatchLifecycle(move.ref, 'queue-saved')
          : this.dispatchLifecycle(move.ref, this.lifecycleFromEndpoint(move.ref, move.endpoint)));
    },
  };
}
