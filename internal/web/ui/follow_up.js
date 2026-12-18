// Follow-ups continue work from a ticket or one of its deliveries. The New
// page previews and confirms them; this mixin offers them in ticket details
// and controls an in-place action that holds a ticket.

import { templateChoices } from './template_choices.js';

const ACTION_STATES = { reserved: 'starting', running: 'running', recovery_required: 'needs recovery' };

// The delivery a follow-up names: the run that reported it and the reported
// value. A row without an invocation ID cannot be verified, so it offers none.
export function followUpDeliveryRef(delivery) {
  const invocation = delivery?.row?.history?.invocation_id;
  if (!invocation || delivery.file || delivery.report) return null;
  if (delivery.pr) return { kind: 'pull_request', invocation, url: delivery.pr.url };
  return { kind: 'commit', invocation, sha: delivery.sha };
}

export function followUpDeliveryLabel(ref) {
  if (!ref) return 'the ticket';
  if (ref.kind === 'pull_request') {
    const match = /github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)/.exec(ref.url || '');
    return match ? `pull request ${match[1]}#${match[2]}` : 'pull request';
  }
  return 'commit ' + (ref.sha || '').slice(0, 7);
}

export function kontoraFollowUp() {
  return {
    followUpBusy: '',

    // Templates that can start from kind (ticket, commit or pull_request).
    followUpTemplates(ticket, kind = 'ticket') {
      if (!ticket || this.isSecondary(ticket) || !ticket.kontora || ticket.kind === 'epic' || ticket.status === 'archived') return [];
      return templateChoices(this.configCache?.templates, {
        source: kind, project: this.projectForPath?.(ticket.path)?.name || '', recent: this.recentTemplateIDs?.() || [],
      });
    },

    followUpDeliveryRef,
    followUpDeliveryLabel,

    // The mount is omitted, not hidden, so an empty section adds no gap.
    followUpSectionVisible(ticket) {
      return !!ticket && !!(ticket.follow_up || ticket.action_run || this.followUpCanStart(ticket));
    },

    followUpCanStart(ticket, delivery) {
      const kind = delivery ? (delivery.pr ? 'pull_request' : 'commit') : 'ticket';
      return (!delivery || !!followUpDeliveryRef(delivery)) && this.followUpTemplates(ticket, kind).length > 0;
    },

    // Opens New with the source fixed. Nothing is written until the user
    // confirms the daemon's preview there.
    openFollowUp(ticket, delivery = null) {
      if (!ticket) return false;
      const ref = delivery ? followUpDeliveryRef(delivery) : null;
      if (delivery && !ref) return false;
      const followUp = { source: ticket.id, path: ticket.path || '', delivery: ref, mode: 'linked' };
      const destination = { view: 'new', followUp };
      if (this.currentView === 'new') return this.openCreateModal(++this._navigationSeq, destination);
      return this.navigateDestination(destination);
    },

    followUpActionState(run) {
      return ACTION_STATES[run?.state] || run?.state || '';
    },

    followUpActionLogURL(ticket, actionID) {
      return this.ticketURL(ticket, '/actions/' + encodeURIComponent(actionID) + '/log');
    },

    async _followUpPost(ticket, suffix, body, done) {
      if (this.followUpBusy) return false;
      this.followUpBusy = suffix;
      try {
        const res = await fetch(this.ticketURL(ticket, suffix, 'POST'), {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
        });
        this.checkTicketWriteAuth?.(res);
        const data = await res.json?.().catch(() => null);
        if (!res.ok) {
          this.showToast(data?.error || 'The daemon refused the request');
          return false;
        }
        this.showToast(done);
        await this.reloadTicketDetail?.({ fresh: true });
        return true;
      } catch (e) {
        this.showToast('Request result unknown: ' + e.message + '. Refresh the ticket before trying again.');
        return false;
      } finally {
        this.followUpBusy = '';
      }
    },

    followUpRepairLink(ticket) {
      const source = ticket?.follow_up?.ticket;
      if (!source) return false;
      return this._followUpPost(ticket, '/link', { related: [source] }, 'Linked ' + ticket.id + ' and ' + source);
    },

    followUpStopAction(ticket) {
      const run = ticket?.action_run;
      if (!run) return false;
      return this._followUpPost(ticket, '/actions/' + encodeURIComponent(run.id) + '/stop', {}, 'Stopping action ' + run.id);
    },

    // Only for an action whose termination is unknown. The operator confirms
    // that its agent stopped; the daemon still checks a recorded terminal.
    followUpReleaseAction(ticket) {
      const run = ticket?.action_run;
      if (!run || run.state !== 'recovery_required') return false;
      if (!globalThis.confirm?.('Release action ' + run.id + '? Check first that its agent is no longer running in ' + run.worktree + '.')) return false;
      return this._followUpPost(ticket, '/actions/' + encodeURIComponent(run.id) + '/release', { confirm_stopped: true }, 'Released action ' + run.id);
    },
  };
}
