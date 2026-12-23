const runKinds = {
  annotation: 'Apply Plannotator annotations',
  rework: 'Plannotator rework',
  graph: 'Workflow graph',
  artifact: 'Workflow graph · artifact',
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

export function savedTicketAgent(ticket) {
  return ticket.agent_override ? ticket.saved_agent || ticket.agent || '' : '';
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
    savedTicketAgent(ticket), [...(ticket.blockers || [])].sort()]);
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
  let runOrigin = null;
  return {
    runConfirmOpen: false,
    runConfirmBoardTicket: null,
    runConfirmLoading: false,
    runConfirmError: '',
    runConfirmPreview: null,

    async _readRunPreview(ticket) {
      return this.ticketRead(signal => this.readExactTicket(ticket, signal, 'Could not read the saved run settings.', undefined, { cache: 'no-store' }));
    },

    runConfirmTarget() {
      return this.runConfirmBoardTicket || (this.sheet?.type === 'run' ? this.sheet.ticket : this.selectedTicket);
    },

    openBoardRun(key, expected, origin, { fromDrop = false } = {}) {
      const ticket = this.lifecycleResolve(key);
      const transfer = this.transferChoices(ticket).length > 0;
      if ((!this.isServer(ticket) && !transfer) || this.lifecycleBusy(key) || this.interactionOwner() ||
          expected !== this._lifecycleState(ticket) || !this._lifecycleMoveStatuses(ticket).includes('todo')) return;
      if (this.needsInitModal(ticket) && (fromDrop || (!transfer && !this.lifecycleCanQueueSaved(ticket)))) {
        return this.dispatchWithDialogOrigin('init', key, origin, () => this.dispatchLifecycle(key, 'start'));
      }
      return this.openRunConfirm(ticket, { fromBoard: true, origin });
    },

    _runPreviewMatches(fresh, command) {
      return this.ticketResponseMatches(command.ticketKey, fresh) && this._lifecycleAllowed(fresh, command) &&
        (command.kind !== 'retry' || this._lifecycleState(fresh) === command.expected);
    },

    async openRunConfirm(ticket, { fromBoard = false, origin: trigger } = {}) {
      const retry = fromBoard && this._lifecycleActionID(ticket) === 'retry';
      const setup = !retry && !this.lifecycleCanQueueSaved(ticket);
      if (setup && !this.transferChoices(ticket).length) return this.dispatchLifecycle(ticket, 'start');
      const key = this.ticketKey(ticket);
      const retryCommand = retry && this.lifecycleCommand(key, 'retry');
      const seq = ++previewSequence;
      const origin = globalThis.document?.activeElement;
      const sheet = this.sheet?.type === 'run' ? this.sheet : null;
      runOrigin = trigger || (sheet ? origin : this.$refs.runConfirmTrigger);
      const current = () => this.runConfirmOpen && seq === previewSequence && !this._appDestroyed &&
        (!sheet || this.sheet === sheet) && this.ticketKey(this.runConfirmTarget()) === key;
      if (fromBoard) this.rememberDialogTrigger('run-confirm', trigger);
      this.runConfirmBoardTicket = fromBoard ? this.ticketIdentity(key) : null;
      this.runConfirmOpen = true;
      this.runConfirmLoading = true;
      this.runConfirmError = '';
      this.runConfirmPreview = null;
      try {
        if (!await this.lifecycleDraftBarrier(key)) throw new Error('Save the latest ticket changes before reviewing the run.');
        if (!current()) return;
        const fresh = await this._readRunPreview(ticket);
        if (!current()) return;
        const command = retryCommand || this.lifecycleCommand(key, setup ? 'start' : 'queue-saved');
        if (!this._runPreviewMatches(fresh, command)) throw new Error('The ticket changed. Close this dialog and try again.');
        const missingInputs = this.ticketRunInputBlock?.(fresh);
        if (missingInputs) throw new Error(missingInputs);
        if (setup) {
          this.runConfirmPreview = { command, setup: true };
          return;
        }
        if (!retry && !fresh.run_preview) throw new Error('The daemon did not return a run preview.');
        this.runConfirmPreview = {
          ...fresh.run_preview,
          command,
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
      const fromBoard = !!this.runConfirmBoardTicket;
      this.runConfirmBoardTicket = null;
      this.runConfirmOpen = false;
      this.runConfirmLoading = false;
      this.runConfirmPreview = null;
      this.runConfirmError = '';
      runOrigin = null;
      if (this.sheet?.type === 'run') this.closeSheet(restoreFocus);
      else if (restoreFocus && !fromBoard) this.$refs.runConfirmTrigger?.focus({ preventScroll: true });
    },

    ticketBlocker(ticket) {
      const id = ticket?.blockers?.[0];
      if (!id) return null;
      const holder = this.sameTicket(ticket, this.selectedTicket) && this.upstreamHolder();
      if (holder) return { id: holder.id, status: holder.status, missing: !!holder.missing, ref: holder };
      // Blocker IDs are unqualified. Use the resolved dependency before looking on the board.
      const dep = ticket.deps?.find(d => d.id === id);
      const source = this.isServer(ticket) ? ticket.source : dep?.source || ticket.source || 'primary';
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
      if (!blocker || blocker.missing || this.isServer(this.runConfirmTarget())) return null;
      return this.sheet?.type === 'run' ? this.chainResumeMove(blocker.ref) : this.chainResumeMove();
    },

    runConfirmView() {
      const preview = this.runConfirmPreview;
      const blocker = preview?.blocker;
      const move = this.runConfirmBlockerMove(blocker);
      const ticket = this.runConfirmTarget();
      const choices = this.transferChoices(this.runConfirmBoardTicket ? this.lifecycleResolve(ticket) : ticket);
      const machine = this.isServer(ticket) || choices.length ? ' on ' + this.sourceName(ticket) : '';
      const error = this.runConfirmError || preview?.error || (this.serverOffline(ticket) ? this.sourceName(ticket) + ' is offline.' : '');
      return {
        title: 'Run ' + (ticket?.id || '') + machine,
        choices,
        label: preview?.setup ? 'Set up' + machine + '…' : (blocker ? 'Queue' : 'Run') + machine,
        stages: preview?.stages || [],
        agent: preview?.agent || '',
        branch: preview?.branch || '',
        repo: preview?.repo || '',
        start: preview?.start || '',
        kind: error || preview?.setup ? '' : preview?.command?.kind === 'retry' ? preview.command.label : runPreviewKind(preview),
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

    chooseTransfer(destination) {
      const ticket = this.lifecycleResolve(this.runConfirmTarget());
      if (!this.runConfirmOpen || !this.canTransferTo(ticket, destination)) return;
      const origin = runOrigin;
      this.closeRunConfirm(false);
      return this.openMoveRun(ticket, { destination, origin, fromBoard: !this.sameTicket(ticket, this.selectedTicket) });
    },

    async confirmRun() {
      const preview = this.runConfirmPreview;
      if (!this.runConfirmOpen || !preview || this.runConfirmView().error) return;
      const ticket = this.runConfirmTarget();
      if (preview.setup) {
        this.closeRunConfirm(false);
        return this.dispatchLifecycle(ticket, preview.command);
      }
      const seq = previewSequence;
      const current = () => seq === previewSequence && this.runConfirmOpen && this.sameTicket(ticket, this.runConfirmTarget());
      const result = await this.dispatchLifecycle(ticket, preview.command, {
        validateBeforeWrite: async subject => {
          if (!current()) return false;
          const fresh = await this._readRunPreview(subject);
          return current() && this._runPreviewMatches(fresh, preview.command) && !this.ticketRunInputBlock?.(fresh) &&
            runReviewKey(fresh) === preview.reviewKey &&
            this.sameRunBlocker(preview.blocker, this.ticketBlocker(fresh));
        },
      });
      if (!current()) return result;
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
      const origin = runOrigin || this.$refs.runConfirmTrigger;
      this.closeRunConfirm(true);
      return this.dispatchWithDialogOrigin('init', this.ticketKey(move.ref), origin, () =>
        this.lifecycleCanQueueSaved(move.ref)
          ? this.dispatchLifecycle(move.ref, 'queue-saved')
          : this.dispatchLifecycle(move.ref, this.lifecycleFromEndpoint(move.ref, move.endpoint)));
    },
  };
}
