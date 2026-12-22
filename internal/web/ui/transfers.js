import { runReviewKey } from './run_confirm.js';

const pendingPrefix = 'kontora.transfer.';

function runMatches(ticket, reviewed) {
  return !!ticket.run_preview && !ticket.run_preview.error && runReviewKey(ticket) === runReviewKey(reviewed) &&
    (!reviewed.edit_revision || ticket.edit_revision === reviewed.edit_revision) &&
    (!reviewed.body_hash || ticket.body_hash === reviewed.body_hash);
}

export function kontoraTransfers() {
  let capabilityRead = 0;
  return {
    transferRoutes: [],
    transferTarget: null,
    transferReview: null,
    pendingTransfers: [],
    checkingTransfer: '',

    transferRequest(action, request) {
      return this.ticketRead(async signal => {
        const response = await fetch('/api/transfers/' + action, {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(request), signal,
        });
        this.checkTicketWriteAuth(response);
        const reply = await response.json();
        if (!response.ok) {
          const error = new Error(reply.error || 'Could not move the ticket.');
          error.refused = !!reply.error && (response.status === 409 || (action === 'confirm' && response.status === 400));
          throw error;
        }
        return reply;
      }, undefined, action === 'confirm' ? 100_000 : undefined);
    },

    async refreshTransferCapabilities(sources) {
      const read = ++capabilityRead;
      const routes = sources.filter(s => s.kind === 'server' && this.isServer({ source: s.id }) && s.available).flatMap(({ id }) => [
        { source: 'primary', destination: id }, { source: id, destination: 'primary' },
      ]);
      const supported = await Promise.all(routes.map(async route => {
        try { return (await this.transferRequest('capabilities', route)).enabled === true; }
        catch { return false; }
      }));
      if (read === capabilityRead && !this._appDestroyed) this.transferRoutes = routes.filter((_, i) => supported[i]);
    },

    transferBlockReason(ticket) {
      if (this.pendingTransfers.some(p => p.id === ticket.id)) return 'Check the status of the previous move first.';
      if (ticket.kind === 'epic') return 'Epics cannot move between machines.';
      if (ticket.status === 'archived') return 'Restore the ticket before moving it.';
      if (ticket.scheduled_at) return 'Clear the scheduled start before moving this ticket.';
      if (ticket.status === 'todo') return 'Unqueue the ticket before moving it.';
      if (this.executionActive(ticket) || ticket.status === 'in_progress') return 'Wait for the run to stop before moving this ticket.';
      if (ticket.graph_execution?.wait || ticket.graph_execution?.wait_authority) return 'Resolve the workflow wait before moving this ticket.';
      if (ticket.invocation_id && ticket.status !== 'open') return 'The previous run is unresolved. Review it on the machine that owns the ticket.';
      if (this.plannotatorInFlight?.[this.ticketKey(ticket)]) return 'Wait for the review to finish before moving this ticket.';
      if (Object.values(ticket.inputs || {}).some(input => input?.type === 'file')) return 'Tickets with file inputs cannot move between machines.';
      if (this.lifecycleBusy(ticket) || this.lifecycleNeedsReconciliation(ticket)) return 'Refresh the ticket after the current action finishes.';
      return '';
    },

    transferChoices(ticket) {
      const choices = this.transferMenuChoices(ticket);
      return choices.length && this.transferBlockReason(ticket) ? [] : choices;
    },

    transferMenuChoices(ticket) {
      if (!ticket || !this.transferRoutes.length || this.isFolder(ticket) || !this.ticketCanControl(ticket)) return [];
      return this.transferRoutes.filter(route => route.source === (ticket.source || 'primary') &&
        this.sourceAvailable({ source: route.destination })).map(({ destination }) => ({
        destination, label: 'Move to ' + this.sourceName({ source: destination }) + '…',
      }));
    },

    canTransferTo(ticket, destination) {
      return this.transferChoices(ticket).some(choice => choice.destination === destination);
    },

    transferReviewed(changes = this.moveRunChanges()) {
      return !!this.transferReview && this.transferReview.changes === JSON.stringify(changes);
    },

    transferReviewState(ticket) {
      return JSON.stringify([this._lifecycleState(ticket), ticket?.body_hash, ticket?.edit_revision, this.moveRunConfig()?.revision]);
    },

    async previewTransfer(current) {
      const ticket = this.moveRunTicket;
      const request = { source: ticket.source || 'primary', destination: this.transferTarget, id: ticket.id };
      const source = this.lifecycleResolve(ticket);
      const expected = this.transferReviewState(source);
      const settings = this.moveRunChanges();
      const changes = JSON.stringify(settings);
      if (Object.keys(settings).length) request.settings = JSON.parse(changes);
      const reply = await this.transferRequest('preview', request);
      if (!current()) return;
      if (!this.ticketResponseMatches({ source: request.destination, id: request.id }, reply.ticket) ||
          !reply.review || !reply.revision || reply.ticket.status !== 'open') throw new Error('Could not verify the destination ticket.');
      if ((source?.body_hash && reply.ticket.body_hash && source.body_hash !== reply.ticket.body_hash) ||
          expected !== this.transferReviewState(this.lifecycleResolve(ticket)) ||
          (this.transferReview && this.transferReview.revision !== reply.revision)) {
        this.moveRunError = 'The ticket or destination settings changed. Close this dialog and review the move again.';
        return;
      }
      if (changes !== JSON.stringify(this.moveRunChanges())) throw new Error('The settings changed. Review them again.');
      this.transferReview = { ...reply, request, changes, expected };
      if (!this.moveRunReviewed) {
        this.moveRunReviewed = reply.ticket;
        this.resetMoveRunSettings();
      }
    },

    // Persist only the status query. A reload must never replay a confirmation or a run.
    restoreTransfers() {
      try {
        for (const key of Object.keys(localStorage)) {
          if (!key.startsWith(pendingPrefix)) continue;
          const { source, destination, id, operation } = JSON.parse(localStorage.getItem(key));
          if (key === pendingPrefix + operation && [source, destination, id, operation].every(v => typeof v === 'string' && v)) {
            this.pendingTransfers.push({ source, destination, id, operation });
          }
        }
      } catch { /* Storage can be unavailable in private browsing. */ }
    },

    forgetTransfer(query) {
      this.pendingTransfers = this.pendingTransfers.filter(p => p.operation !== query.operation);
      try { localStorage.removeItem(pendingPrefix + query.operation); } catch { /* A later status check is safe. */ }
    },

    async checkTransferStatus(query) {
      if (this.checkingTransfer || this.claimSubmitting) return;
      const { source, destination, id, operation } = query;
      this.checkingTransfer = operation;
      try {
        const reply = await this.transferRequest('status', { source, destination, id, operation });
        if (reply.state !== 'completed') {
          query.error = reply.error || 'Waiting for both machines to confirm the move.';
          return;
        }
        this.forgetTransfer(query);
        this.showToast(id + ': Moved to ' + this.sourceName({ source: destination }));
        await this.refreshTickets({ afterEvent: true });
      } catch (e) {
        if (e.refused) this.forgetTransfer(query);
        this.error = e.message;
      } finally { this.checkingTransfer = ''; }
    },

    async submitTransfer({ request, revision, review }) {
      if (!crypto.randomUUID) throw new Error('Open the dashboard over HTTPS or localhost to move tickets.');
      const operation = crypto.randomUUID();
      const { source, destination, id } = request;
      const query = { source, destination, id, operation };
      try { localStorage.setItem(pendingPrefix + operation, JSON.stringify(query)); }
      catch { throw new Error('Enable browser storage so you can check the move after a reload.'); }
      try {
        const reply = await this.transferRequest('confirm', { ...request, revision, review, operation });
        if (reply.state !== 'completed') throw new Error(reply.error || 'Waiting for both machines to confirm the move.');
        this.forgetTransfer(query);
        return reply;
      } catch (e) {
        if (e.refused) {
          this.forgetTransfer(query);
          throw e;
        }
        this.pendingTransfers.push({ ...query, error: e.message });
        return null;
      }
    },

    async confirmTransfer({ run, setup, fromBoard, current }) {
      const { request, expected, ticket: reviewed } = this.transferReview;
      const { destination, id } = request;
      const key = this.ticketKey(request);
      const navigation = this._navigationSeq;
      const active = () => current() && navigation === this._navigationSeq && !this.needsAuth;
      this.claimSubmitting = true;
      this.claimRun = run;
      this._claimKey = key;
      try {
        if (!await this.lifecycleDraftBarrier(key)) throw new Error('Save the latest changes before moving this ticket.');
        if (!active()) return;
        const ticket = this.lifecycleResolve(key);
        if (!this.transferReviewed() || !this.canTransferTo(ticket, destination) || expected !== this.transferReviewState(ticket)) {
          throw new Error('The ticket or destination settings changed. Close this dialog and review the move again.');
        }
        const reply = await this.submitTransfer(this.transferReview);
        const full = reply?.ticket;
        const valid = this.ticketResponseMatches({ source: destination, id }, full);
        const open = active() && valid && !fromBoard && this.sameTicket(this.selectedTicket, request);
        const start = active() && run;
        if (current()) this.closeMoveRun(false);
        if (this.sameTicket(this.selectedTicket, request)) {
          this.editing = false;
          this.closeDetail(!open);
        }
        if (!reply) return;
        delete this._editorSaves[key];
        const moved = id + ': Moved to ' + this.sourceName({ source: destination }) + '.';
        try {
          if (!valid) {
            this.error = moved + ' Refresh the board to check the destination ticket.';
            return;
          }
          if (open) {
            if (this.isMobile) await this.openMobileTicket(full);
            else await this.selectTicket(full);
          }
          if (!start || (open && !this.sameTicket(this.selectedTicket, full))) {
            this.showToast(moved);
          } else if (setup) {
            this.showToast(moved);
            await this.openInitModal(full, this.lifecycleCommand(full, 'initialize', full), { chooseWorkflow: full.kontora });
          } else {
            await this.runTransferredTicket(full, reviewed, moved);
          }
        } finally { void this.refreshTickets({ afterEvent: true }); }
      } catch (e) {
        if (current()) this.moveRunError = e.message;
        else this.error = e.message;
      } finally {
        this.claimSubmitting = false;
        this.claimRun = false;
        this._claimKey = null;
      }
    },

    async runTransferredTicket(full, reviewed, moved) {
      if (!runMatches(full, reviewed)) {
        this.error = moved + ' Run settings changed. Review them before starting the ticket.';
        return;
      }
      const navigation = this._navigationSeq;
      const result = await this.dispatchLifecycle(full, 'queue-saved', {
        suppressToast: true, reviewedTicket: full, revalidateExact: true,
        validateSubject: fresh => navigation === this._navigationSeq && runMatches(fresh, reviewed),
      });
      if (result.outcome === 'success') this.showToast(moved + (full.blockers?.length ? ' Queued.' : ' Run requested.'));
      else this.error = moved + ' ' + (result.error || 'Review the ticket before starting it.');
    },
  };
}
