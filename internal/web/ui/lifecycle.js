import { workflowDeadline, workflowDuration } from './workflow_graph.js';

// Semantic ticket commands. Transport adapters retain their existing workflows;
// this mixin owns subject identity, conflict ownership and draft acknowledgement.
const MOVE_STATUSES = ['open', 'todo', 'paused', 'human_review', 'done', 'cancelled'];
const SERVER_COMMANDS = new Set(['initialize', 'start', 'queue-saved', 'retry', 'pause', 'move', 'cancel', 'skip', 'set-stage', 'schedule', 'review-complete',
  'workflow-restart', 'workflow-restart-from', 'archive', 'restore', 'delete']);
const labels = { open: 'Open', todo: 'Queued', paused: 'Paused', human_review: 'Human review', done: 'Done', cancelled: 'Cancelled' };
const commands = {
  start: { endpoint: 'run', label: 'Run…' },
  'queue-saved': { endpoint: 'run', label: 'Queue' },
  retry: { endpoint: 'retry', label: 'Run again' },
  pause: { endpoint: 'pause', label: 'Pause' },
  cancel: { endpoint: 'move', status: 'cancelled', label: 'Cancel' },
  skip: { endpoint: 'skip', label: 'Skip stage' },
  archive: { endpoint: 'archive', label: 'Archive…' },
  restore: { endpoint: 'restore', label: 'Restore' },
  delete: { endpoint: '', label: 'Delete ticket…' },
  annotate: { endpoint: 'plannotator-annotate', label: 'Annotate in Plannotator' },
  review: { endpoint: 'plannotator-review', label: 'Review diff in Plannotator' },
  'review-complete': { endpoint: 'review-complete', label: 'Mark done', confirmStatus: 'done' },
  initialize: { endpoint: 'init', label: 'Set up and run…' },
  schedule: { endpoint: 'schedule', label: 'Schedule ticket' },
  'workflow-restart': { endpoint: 'workflow-restart', label: 'Restart workflow' },
  'workflow-restart-from': { endpoint: 'workflow-restart-from', label: 'Restart from here' },
  'copy-id': { label: 'Copy ticket ID' },
  'copy-link': { label: 'Copy ticket link' },
};

const lifecycleReasons = {
  refused: 'Command unavailable for this ticket.',
  busy: 'Another command is pending for this ticket.',
  obsolete: 'This ticket changed. Review it before trying again.',
  cancelled: 'The command was cancelled before it was sent.',
  failed: 'The command failed.',
  uncertain: 'Result unknown.',
};
// The board waits up to 90 seconds for a server's reply to a write.
const SERVER_RELEASE_TIMEOUT_MS = 100_000;
const pickupExpired = 'The pickup time passed. Choose a new time.';

// The board sets this header when a server request never reached its handler.
const notSent = response => response.headers?.get?.('X-Kontora-Not-Sent') === '1';

function scheduleBodyError(body, futureOnly) {
  if (body?.clear === true && body.scheduled_at === undefined) return '';
  if (body?.clear !== undefined && body.clear !== false) return 'Specify a pickup time or clear the schedule, not both.';
  const iso = body?.scheduled_at;
  // The input parser has already resolved local times/delays; only an absolute
  // instant belongs in a reviewed descriptor. Date.parse alone normalizes bad days.
  const date = typeof iso === 'string' && /^(\d{4})-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(iso);
  const time = date ? Date.parse(iso) : NaN;
  if (!Number.isFinite(time) || new Date(date[1] + '-' + date[2] + '-' + date[3] + 'T00:00:00Z').getUTCDate() !== +date[3]) {
    return 'Enter a valid absolute pickup time.';
  }
  if (futureOnly ? time <= Date.now() : time < Date.now() - 60_000) return pickupExpired;
  return '';
}

export function kontoraLifecycle() {
  let reconciliationSequence = 0;
  const reconciliationReads = new Map();
  return {
    lifecyclePending: Object.create(null),
    _lifecycleUncertain: Object.create(null),
    _lifecycleReviewEpochs: Object.create(null),
    _lifecycleDeleteCommand: null,
    _lifecycleArchiveCommand: null,
    _lifecycleInitCommand: null,
    workflowReleases: Object.create(null),

    _humanWaitIdentity(ticket) {
      const x = ticket?.graph_execution, w = x?.wait;
      if (this.isFolder(ticket) || !this.ticketCanControl(ticket) || !this.workflowWaiting(ticket) || this.executionActive(ticket) ||
          ticket.invocation_id || w.kind !== 'human' || w.phase !== 'pending' || w.disarmed || w.receipt ||
          w.invocation_id || !x.execution_id || !w.id || w.execution_id !== x.execution_id ||
          w.visit_id !== x.visit_id || w.node_id !== x.current_node ||
          !Number.isSafeInteger(x.revision) || x.revision < 0) return '';
      return JSON.stringify([x.execution_id, w.id, x.revision]);
    },

    workflowInspectedWait() {
      const t = this.selectedTicket;
      if (this._appDestroyed || this.needsAuth || this.detailLoading || t?._graphDetailPending || this.currentView === 'archive') return '';
      const inspected = this._humanWaitIdentity(t);
      return inspected && inspected === this._humanWaitIdentity(this.lifecycleResolve(t)) ? inspected : '';
    },

    _workflowReleaseRecords() {
      return this.workflowReleases[this.ticketKey(this.selectedTicket)] || {};
    },

    workflowReleaseState() {
      const x = this.selectedTicket?.graph_execution, records = this._workflowReleaseRecords();
      return records[JSON.stringify([x?.execution_id, x?.wait?.id])] || Object.values(records).at(-1);
    },

    workflowReleaseForm() {
      const inspected = this.workflowInspectedWait();
      if (!inspected) return '';
      const state = this._workflowReleaseRecords()[JSON.stringify(JSON.parse(inspected).slice(0, 2))];
      return !state || state.outcome === 'failed' || state.outcome === 'pending' && state.inspected === inspected ? inspected : '';
    },

    _reconcileWorkflowReleaseReceipts(ticket) {
      const records = this.workflowReleases[this.ticketKey(ticket)], x = ticket.graph_execution;
      if (!records || !x) return;
      for (const run of [x, ...(x.previous_executions || [])]) {
        const accept = (wait, receipt) => {
          if (!receipt?.request_id) return;
          const state = records[JSON.stringify([run.execution_id, wait])];
          if (state?.requestID === receipt.request_id) Object.assign(state, { outcome: 'accepted', receipt });
        };
        for (const w of [run.wait, ...(run.wait_history || [])]) {
          if (w) accept(w.id, w.receipt);
        }
        if (run.wake) accept(run.wake.wait_id, run.wake.receipt);
      }
    },

    workflowReleaseMessages() {
      const uncertain = Object.values(this._workflowReleaseRecords()).filter(state => state.outcome === 'uncertain');
      const messages = uncertain.map(state => 'Release acceptance is unknown. Request ID: ' + state.requestID +
        '. Refresh wait details to look for a matching receipt. A missing receipt does not mean the release failed. Do not submit a new release for this wait.');
      const state = this.workflowReleaseState();
      if (state?.outcome === 'accepted') {
        const [, wait] = JSON.parse(state.inspected);
        messages.push('Release accepted for ' + wait + '. Check the recorded execution for progress.');
      } else if (state?.message && state.outcome !== 'uncertain') {
        messages.push(state.message);
      }
      return messages;
    },

    workflowReleaseBand() {
      const t = this.selectedTicket, x = t?.graph_execution, w = x?.wait;
      if (!t || this.currentView === 'archive' || t.status === 'archived' || this.isFolder(t)) return null;
      const machine = this.isServer(t) ? this.sourceName(t) : '';
      const human = this.workflowWaiting(t) && w.kind === 'human';
      const records = this._workflowReleaseRecords();
      const current = records[JSON.stringify([x?.execution_id, w?.id])];
      const uncertain = Object.values(records).filter(state => state.outcome === 'uncertain');
      const state = current || (!human && (uncertain.at(-1) || this.workflowReleaseState()));
      if (!human && !state) return null;
      const now = this.now || Date.now();
      const age = value => value ? workflowDuration((now - Date.parse(value)) / 1000) + ' ago' : '';
      const band = { node: human ? w.node_id : state?.node, meta: '', message: '',
        warnings: uncertain.filter(s => s !== state).map(s => `Release ${s.requestID} is still unconfirmed. Do not submit it again.`) };
      if (state?.outcome === 'uncertain') return { ...band, state: 'uncertain', label: 'release unconfirmed',
        message: `${machine || 'The daemon'} did not confirm request ${state.requestID}. It may have accepted the release. Do not release this wait again.`,
        meta: state.sentAt ? 'sent ' + age(state.sentAt) : '' };
      if (state?.outcome === 'conflict') return { ...band, state: 'conflict', label: 'release refused', message: state.message, meta: '409 from ' + (machine || 'daemon') };
      if (state?.outcome === 'accepted') {
        const [execution, waitID] = JSON.parse(state.inspected);
        const sameRun = x?.execution_id === execution;
        const advanced = sameRun && !t._graphDetailPending && w?.id !== waitID && x?.current_node && x.current_node !== state.node;
        return { ...band, state: 'accepted', label: 'released',
          message: (state.receipt?.id ? `Receipt ${state.receipt.id} accepted.` : 'Release accepted.') +
            (advanced ? ` The execution is at ${x.current_node}.` : ' Check the execution for progress.'),
          meta: state.reason ? `“${state.reason}”` : '' };
      }
      if (!human) return null;
      if (w.disarmed) return { ...band, state: 'disarmed', label: 'wait disarmed',
        message: this.workflowReleaseInstructions(t) };
      const pending = this.lifecyclePending[this.ticketKey(t)] === 'workflow-release';
      const form = this.workflowReleaseForm();
      const result = !t._graphDetailPending && x.last_result;
      const predecessor = result?.verdict ? `${result.node_id} reported ${result.verdict}. ` : '';
      const remaining = workflowDeadline(w, now);
      const timeout = this.workflowPortTarget(t, 'timeout');
      return { ...band, state: pending ? 'pending' : 'ready',
        label: pending ? 'releasing…' : form ? 'needs release' : 'human wait',
        message: form ? predecessor + 'The workflow holds here until someone releases it.' : this.workflowReleaseInstructions(t),
        meta: (remaining.endsWith(' left') ? 'times out in ' + remaining.slice(0, -5) : remaining) + (remaining && timeout ? ' → ' + timeout : ''),
        form, machine, command: form && this.workflowReleaseCommand(t), target: this.workflowPortTarget(t, 'released'), error: state?.message,
      };
    },

    workflowCanRefreshRelease() {
      return this.workflowReleaseState()?.outcome === 'conflict' ||
        Object.values(this._workflowReleaseRecords()).some(state => state.outcome === 'uncertain');
    },

    async workflowRefreshRelease() {
      const key = this.ticketKey(this.selectedTicket), detail = this._ticketDetailSeq;
      if (!this.workflowCanRefreshRelease() || this.lifecycleBusy(key)) return;
      const records = this._workflowReleaseRecords();
      const conflicts = Object.entries(records).filter(([, state]) => state.outcome === 'conflict');
      const response = await this.reloadTicketDetail({ fresh: true });
      if (response?.ok && detail === this._ticketDetailSeq && key === this.ticketKey(this.selectedTicket)) {
        for (const [wait, state] of conflicts) {
          if (records[wait] === state && state.outcome === 'conflict') delete records[wait];
        }
      }
    },

    async releaseWorkflowWait(inspected, reason, form) {
      const key = this.ticketKey(this.selectedTicket), detail = this._ticketDetailSeq, navigation = this._navigationSeq;
      reason = reason.trim();
      if (!key || !reason || !inspected || inspected !== this.workflowReleaseForm() || this.lifecycleBusy(key)) return;
      const ownsDetail = () => detail === this._ticketDetailSeq && navigation === this._navigationSeq && key === this.ticketKey(this.selectedTicket);
      const stillInspected = () => ownsDetail() && (!form || form.isConnected) && inspected === this.workflowReleaseForm();
      const [execution_id, wait_id, revision] = JSON.parse(inspected);
      const wait = JSON.stringify([execution_id, wait_id]);
      this.workflowReleases[key] ||= Object.create(null);
      const records = this.workflowReleases[key];
      this.lifecyclePending = { __proto__: null, ...this.lifecyclePending, [key]: 'workflow-release' };
      try {
        if (!await this.lifecycleDraftBarrier(key)) {
          if (stillInspected()) records[wait] = { inspected, outcome: 'failed', message: 'Save pending ticket changes before releasing this wait.' };
          return;
        }
        if (!stillInspected()) return;
        const requestID = crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
        records[wait] = { inspected, requestID, reason, sentAt: new Date().toISOString(), node: this.selectedTicket.graph_execution.current_node, outcome: 'pending' };
        const state = records[wait];
        const result = await this._postWorkflowRelease(key, { execution_id, wait_id, revision, request_id: requestID, reason });
        if (state.outcome !== 'accepted') Object.assign(state, result);
      } catch (_) {
        if (stillInspected()) records[wait] = { inspected, outcome: 'failed', message: 'Could not prepare the release request.' };
        return;
      } finally {
        delete this.lifecyclePending[key];
      }
      if (ownsDetail()) await this.reloadTicketDetail({ fresh: true });
    },

    async _postWorkflowRelease(key, body) {
      let response;
      try {
        return await this.ticketRead(async signal => {
          response = await fetch(this.ticketURL(key, '/workflow-release'), {
            method: 'POST', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body), signal,
          });
          if (response.ok) {
            const receipt = await response.json();
            if (receipt?.id && receipt.request_id === body.request_id) return { outcome: 'accepted', receipt };
          } else if ((response.status >= 400 && response.status < 500) || notSent(response)) {
            const failure = await response.json().catch(() => null);
            if (response.status === 409) {
              const message = 'Release refused. Refresh and inspect the current wait.';
              return { outcome: 'conflict', message: failure?.error ? message + ' ' + failure.error : message };
            }
            return { outcome: 'failed', message: failure?.error || 'Release request failed.' };
          }
          return { outcome: 'uncertain' };
        }, undefined, this.isServer(this.ticketIdentity(key)) ? SERVER_RELEASE_TIMEOUT_MS : undefined);
      } catch (_) {
        return { outcome: 'uncertain' };
      } finally {
        // The sign-in handler aborts tracked requests. Let this write settle first.
        if (response) this.checkTicketWriteAuth?.(response);
      }
    },

    lifecycleResolve(subject) {
      const key = this.ticketKey(subject);
      if (!key) return null;
      const identity = this.ticketIdentity(key);
      const board = this.sourceTicketById(identity.id, identity);
      const detail = [this.selectedTicket, this.selectedEpic].find(t => this.ticketKey(t) === key);
      // Board fields, including permissions, override detail; detail supplies the body.
      // A supplied object is an identity, not a fallback snapshot.
      const blocker = this._chainActionSubject;
      if (this.ticketKey(blocker) === key) return blocker;
      return board ? { ...detail, ...board } : detail || null;
    },

    lifecycleBusy(subject) {
      const key = this.ticketKey(subject);
      // Alpine tracks `in`, not Object.hasOwn, so command completion re-enables controls.
      return key in this.lifecyclePending && Object.hasOwn(this.lifecyclePending, key);
    },

    lifecycleNeedsReconciliation(subject) {
      const key = this.ticketKey(subject);
      return !!key && key in this._lifecycleUncertain && Object.hasOwn(this._lifecycleUncertain, key);
    },

    _lifecycleState(ticket) {
      if (!ticket) return '';
      const key = this.ticketKey(ticket);
      // Thin board rows can omit the historical trace from full ticket state.
      // Compare only the execution state used for lifecycle commands.
      const { transitions, wait_history, overrides, previous_executions, ...graph } = ticket.graph_execution || {};
      return JSON.stringify([key, this._lifecycleReviewEpochs[key] || 0, ticket.status, this.executionActive(ticket),
        !!ticket.kontora, ticket.kind || '', ticket.stage || '', ticket.attempt || 0, ticket.pipeline || '',
        ticket.can_control !== false, ticket.can_annotate === true,
        ticket.epic_execution || '', ticket.scheduled_at || '', ticket.invocation_id || '',
        ticket.claimed_by || '', ticket.running_status || '', ticket.graph_execution ? graph : null, ticket.move_statuses || null]);
    },

    lifecycleCommand(subject, command, ticket = this.lifecycleResolve(subject)) {
      const raw = typeof command === 'string' ? { id: command } : command || {};
      const id = raw.id || (raw.kind === 'move' ? 'move:' + raw.status : '');
      let value;
      if (id.startsWith('move:')) {
        const status = id.slice(5);
        // Pickers name the destination; standalone commands name the action.
        const statusLabel = Object.hasOwn(labels, status) ? labels[status] : status.charAt(0).toUpperCase() + status.slice(1).replaceAll('_', ' ');
        value = { id, kind: 'move', endpoint: 'move', status, statusLabel, label: 'Set status to ' + statusLabel };
      } else if (id.startsWith('set-stage:')) {
        value = { id, kind: 'set-stage', endpoint: 'set-stage', stage: id.slice(10), label: 'Set stage' };
      } else if (commands[id]) {
        value = { ...commands[id], id, kind: id };
        if (id === 'retry') {
          value.label = this.workflowWaitRetry(ticket)?.label ?? (ticket?.stage ? 'Run again from ' + ticket.stage : value.label);
        }
        if (id === 'start' && this.isServer(ticket)) value.label = 'Run on ' + this.sourceName(ticket) + (this.needsInitModal(ticket) ? '…' : '');
        else if (id === 'start' && ticket?.kind === 'epic') value.label = 'Start epic…';
        else if (id === 'start' && ticket && !this.needsInitModal(ticket)) value.label = 'Run';
        else if (id === 'restore' && this.isServer(ticket)) value.label = 'Restore on ' + this.sourceName(ticket);
      } else return null;
      // Capture the schedule payload with the descriptor, not a reference to a
      // live form. Queue always runs from the daemon's saved settings, bodyless.
      const body = id === 'queue-saved' ? undefined : id === 'schedule' && raw.body
        ? { ...raw.body } : id === 'review-complete' ? { review_revision: raw.body?.review_revision } : raw.body;
      return { ...value, id, ticketKey: raw.ticketKey ?? this.ticketKey(subject),
        expected: raw.expected ?? this._lifecycleState(ticket),
        ...(raw.confirmed ? { confirmed: true } : {}),
        ...(body !== undefined ? { body } : {}),
        ...(raw.note !== undefined ? { note: raw.note } : {}) };
    },

    _lifecycleMoveStatuses(ticket, { allowReviewDialog = false } = {}) {
      if (this.isFolder(ticket)) return this.secondaryMoveStatuses(ticket);
      if (!this.ticketCanControl(ticket) || ticket.status === 'archived') return [];
      if (ticket.kind === 'epic' && !this.epicIsAgent(ticket)) return [];
      if (ticket.graph_execution?.wait_authority) return ['paused', 'cancelled'].filter(status => status !== ticket.status);
      const statuses = [...new Set(MOVE_STATUSES.concat(this.ownerConfig(ticket)?.custom_statuses || []))];
      // A card can lag behind its detail. Neither status picker nor drag may skip the owner's revision check.
      const review = this.isServer(ticket) && (ticket.status === 'human_review' ||
        (this.sameTicket(ticket, this.selectedTicket) && this.selectedTicket.status === 'human_review'));
      return statuses.filter(status => status !== ticket.status &&
        (status !== 'done' || !review || (allowReviewDialog && ticket.status === 'human_review' && !this.executionActive(ticket))) &&
        (status !== 'todo' || !ticket.graph_execution?.at_end) &&
        (status !== 'paused' || this.executionActive(ticket) || this.workflowWaiting?.(ticket)));
    },

    lifecycleDestinations(subject, reviewedTicket) {
      const ticket = this.lifecycleResolve(subject) || (this.sameTicket(subject, reviewedTicket) ? reviewedTicket : null);
      return this._lifecycleMoveStatuses(ticket).map(status => this.lifecycleCommand(subject, 'move:' + status, ticket));
    },

    // Archive restores local tickets.
    _canRestoreServerTicket(ticket) {
      return this.isServer(ticket) && this.ticketCanControl(ticket) && ticket.status === 'archived';
    },

    _lifecycleActionID(ticket) {
      if (this._canRestoreServerTicket(ticket)) return 'restore';
      if (!this.ticketCanControl(ticket) || ticket.status === 'archived') return '';
      if (ticket.kind === 'epic' && !this.epicIsAgent(ticket)) return this.epicCanStart(ticket) ? 'start' : '';
      if (ticket.graph_execution?.at_end) return '';
      if (this.executionActive(ticket)) return 'pause';
      if (this.workflowWaiting?.(ticket) && !ticket.graph_execution.wait.disarmed) return '';
      if (!ticket.kontora || ['open', 'todo'].includes(ticket.status)) {
        return ticket.graph_execution?.wait_authority ? '' : 'start';
      }
      return 'retry';
    },

    lifecycleActions(subject) {
      const id = this._lifecycleActionID(this.lifecycleResolve(subject));
      return id ? [this.lifecycleCommand(subject, id)] : [];
    },

    _lifecycleCanQueueSaved(ticket) {
      return !this.lifecycleNeedsReconciliation(ticket) && ticket?.kontora === true && ticket.kind !== 'epic' &&
        ticket.status === 'open' && !ticket.scheduled_at && this._lifecycleActionID(ticket) === 'start';
    },

    lifecycleCanQueueSaved(subject) {
      return this._lifecycleCanQueueSaved(this.lifecycleResolve(subject));
    },

    lifecycleFromEndpoint(subject, endpoint, body) {
      const id = endpoint === 'move' ? 'move:' + body?.status
        : endpoint === 'run' ? 'start'
        : endpoint === 'set-stage' ? 'set-stage:' + body?.stage
        : endpoint === 'plannotator-annotate' ? 'annotate'
        : endpoint === 'plannotator-review' ? 'review' : endpoint;
      return this.lifecycleCommand(subject, id);
    },

    _lifecycleAllowed(ticket, command) {
      if (command.kind.startsWith('copy-')) return !!ticket;
      if (this.lifecycleNeedsReconciliation(ticket)) return false;
      if (this.isFolder(ticket)) return command.kind === 'move' && !this.editorClaimLocked(ticket) && this._lifecycleMoveStatuses(ticket).includes(command.status);
      if (command.kind === 'restore') return this._canRestoreServerTicket(ticket);
      if (!this.ticketCanControl(ticket) || ticket.status === 'archived') return false;
      if (this.isServer(ticket) && !SERVER_COMMANDS.has(command.kind)) return false;
      const key = this.ticketKey(ticket);
      if (key in (this.plannotatorInFlight || {}) && Object.hasOwn(this.plannotatorInFlight, key)) return false;
      switch (command.kind) {
        case 'move': return this._lifecycleMoveStatuses(ticket).includes(command.status);
        case 'start': return this._lifecycleActionID(ticket) === 'start';
        case 'queue-saved': return this._lifecycleCanQueueSaved(ticket);
        case 'retry': return !ticket.graph_execution?.at_end && ((!ticket.kontora && !this.executionActive(ticket)) || this._lifecycleActionID(ticket) === 'retry') &&
          (!this.workflowWaiting?.(ticket) || ticket.graph_execution.wait.disarmed);
        case 'pause': return this.executionActive(ticket) || this.workflowWaiting?.(ticket);
        case 'skip': return this.canSkipStage(ticket);
        case 'set-stage': return !!command.stage && this.canSetStage(ticket);
        case 'annotate': return this.canAnnotateTicket(ticket);
        case 'review': return ticket.status === 'human_review' && !this.isGraphTicket(ticket) && (ticket.kind !== 'epic' || this.epicIsAgent(ticket));
        case 'review-complete': return ticket.status === 'human_review' && !!ticket.final_summary?.trim() &&
          !!ticket.review_revision?.trim() && ticket.review_revision === command.body?.review_revision;
        case 'workflow-restart': return this.canRestartGraph(ticket);
        case 'workflow-restart-from': return this.canRestartGraph(ticket) && !ticket.graph_execution?.wait_authority &&
          typeof command.body?.node === 'string' && !!command.body.node && typeof command.body.preview_token === 'string' && !!command.body.preview_token;
        case 'cancel': return ticket.status !== 'cancelled' && (ticket.kind !== 'epic' || this.epicIsAgent(ticket));
        case 'initialize': return this.needsInitModal(ticket);
        case 'schedule': return this.canSchedule(ticket) && !this.executionActive(ticket);
        case 'archive': return ['done', 'cancelled'].includes(ticket.status);
        case 'delete': return true;
        default: return false;
      }
    },

    async lifecycleDraftBarrier(key) {
      // Re-read after every await. A queue tail can settle successfully while a
      // newer keystroke still lives only in the form/debounce.
      for (let pass = 0; pass < 20; pass++) {
        if (this.ticketKey(this.selectedTicket) === key && this.editing) {
          if (await this.flushEditSave() === false) return false;
        }
        if (this.ticketKey(this.selectedEpic) === key) {
          if (await this.epicFlushBrief() === false) return false;
        }
        const state = Object.hasOwn(this._editorSaves, key) ? this._editorSaves[key] : null;
        const tail = state?.tail;
        if (tail && await tail === false) return false;
        if (this.flushNotifySave) {
          if (await this.flushNotifySave(key) === false) return false;
        } else if (this.ticketKey(this.selectedTicket) === key && (this.notifySaving || this.notifyError)) {
          // Fail closed until the notification queue can attest acknowledgement.
          return false;
        }
        const current = Object.hasOwn(this._editorSaves, key) ? this._editorSaves[key] : null;
        if (tail !== current?.tail || state?.pending) continue;
        if (state && !this._sameEditorDraft(state.ack, state.draft)) return false;
        if (this.ticketKey(this.selectedTicket) === key && this.editing &&
            !this._sameEditorDraft(state?.ack || {}, this._ordinaryEditorDraft())) continue;
        return true;
      }
      return false;
    },

    // The caller owns the batch and its result ledger. isOwner is synchronous;
    // losing it cancels unsent work, but never aborts or re-labels an in-flight write.
    async dispatchLifecycle(subject, request, { isOwner, suppressToast = false, validateBeforeWrite, validateSubject, reviewedTicket, revalidateExact = false } = {}) {
      const navigation = this._navigationSeq;
      const key = this.ticketKey(subject);
      // A reviewed row can seed a command, but resolve the subject again before a write.
      const reviewed = key && this.ticketKey(reviewedTicket) === key ? reviewedTicket : null;
      // The daemon must compare the revision the reviewer saw, even if a newer board row is available.
      const conditionalReview = request?.id === 'review-complete';
      let ticket = revalidateExact || conditionalReview ? reviewed : this.lifecycleResolve(subject);
      const blocker = !conditionalReview && key && this.ticketKey(this._chainActionSubject) === key ? this._chainActionSubject : null;
      const exact = revalidateExact || !!blocker || (!ticket && !!reviewed);
      const resolveLocal = () => conditionalReview ? reviewed : !exact && this.lifecycleResolve(key);
      const command = this.lifecycleCommand(subject, request, ticket || reviewed);
      const batch = !!isOwner;
      // A review dialog owns its errors, even if another ticket opens before the response arrives.
      const reportError = !batch && !conditionalReview;
      const secondary = this.isSecondary(this.ticketIdentity(key));
      const owned = () => !this._appDestroyed && (!batch || isOwner());
      const reconcileAfterPost = !['annotate', 'review'].includes(command?.kind);
      let transportStarted = false;
      const result = (outcome, error = lifecycleReasons[outcome]) => ({ outcome, ticketKey: key,
        command: command?.id, transportStarted, ...(error ? { error } : {}) });
      const refused = error => { if (reportError) this.error = error; return result('refused', error); };
      const obsolete = () => {
        if (blocker && !batch && navigation === this._navigationSeq) {
          if (this._chainActionSubject === blocker) this._chainActionSubject = null;
          this.error = lifecycleReasons.obsolete;
        }
        return result('obsolete');
      };
      if (!owned()) return result('cancelled');
      if ((batch && secondary) || !command || command.ticketKey !== key || (command.kind === 'review-complete' && (!conditionalReview || !reviewed))) {
        return result('refused');
      }
      if (!command.kind.startsWith('copy-') && this.lifecycleNeedsReconciliation(key)) {
        const pending = this._lifecycleUncertain[key];
        if (reportError) this.error = pending.error;
        return { ...result('blocked', pending.error), resolution: 'refresh-required', reconciliationId: pending.id };
      }
      if (!ticket && !command.expected) return result('refused');
      if (this.lifecycleBusy(key)) return result('busy');
      if (ticket && command.expected !== this._lifecycleState(ticket)) return result('obsolete');
      if (ticket && !this._lifecycleAllowed(ticket, command)) {
        const guidance = this.workflowWaiting?.(ticket) && command.kind === 'retry' ? this.workflowReleaseInstructions(ticket)
          : ['skip', 'set-stage'].includes(command.kind) ? 'Pause first and wait for the agent and review to stop before changing stages.' : lifecycleReasons.refused;
        return refused(guidance);
      }
      const mayRun = ['start', 'queue-saved', 'retry', 'workflow-restart', 'workflow-restart-from'].includes(command.kind) ||
        (command.kind === 'move' && command.status === 'todo');
      const inputBlock = subject => mayRun && this.ticketRunInputBlock?.(subject);
      const initialInputBlock = ticket && inputBlock(ticket);
      if (initialInputBlock) return refused(initialInputBlock);
      const scheduleError = () => command.kind === 'schedule' && scheduleBodyError(command.body, batch);
      const invalidSchedule = error => batch && error === pickupExpired ? result('expired', error) : refused(error);
      const invalid = scheduleError();
      if (invalid) return invalidSchedule(invalid);
      if (command.kind.startsWith('copy-')) {
        ticket ||= await this._lifecycleReadSubject(key);
        if (!owned()) return result('cancelled');
        if (!ticket || command.expected !== this._lifecycleState(ticket)) return result('obsolete');
        try {
          const hash = this.isSecondary(ticket)
            ? '#/s/' + encodeURIComponent(ticket.source) + '/t/' + encodeURIComponent(ticket.id)
            : (ticket.status === 'archived' ? '#/archive/t/' : '#/t/') + encodeURIComponent(ticket.id);
          const text = command.kind === 'copy-id' ? ticket.id : new URL(hash, this.standaloneURL()).href;
          await navigator.clipboard.writeText(text);
          return result('success');
        } catch (e) { return result('failed', e.message); }
      }
      // A descriptor is owned until all its awaited work completes. The lock is
      // per source-qualified ticket, never actionLoading/global selection.
      this.lifecyclePending = { __proto__: null, ...this.lifecyclePending, [key]: command.id };
      if (reportError) this.error = null;
      try {
        const saved = await this.lifecycleDraftBarrier(key);
        if (!owned()) return result('cancelled');
        if (!saved) {
          const error = this.notifyError || this.error || 'Latest ticket changes have not been saved successfully.';
          if (reportError) this.error = error;
          return result('save-failed', error);
        }
        ticket = resolveLocal() || await this._lifecycleReadSubject(key);
        const current = () => ticket && command.expected === this._lifecycleState(ticket) && this._lifecycleAllowed(ticket, command) &&
          (!validateSubject || validateSubject(ticket)) && (!blocker ||
            (navigation === this._navigationSeq && this._chainActionSubject === blocker));
        if (!owned()) return result('cancelled');
        if (!current()) return obsolete();
        if (validateBeforeWrite) {
          if (!await validateBeforeWrite(ticket)) return result('obsolete');
          if (!owned()) return result('cancelled');
          ticket = resolveLocal() || await this._lifecycleReadSubject(key);
          if (!owned()) return result('cancelled');
          if (navigation !== this._navigationSeq || !current()) return result('obsolete');
        }
        const expired = scheduleError();
        if (expired) return invalidSchedule(expired);
        const missingInputs = inputBlock(ticket);
        if (missingInputs) return refused(missingInputs);
        const starts = command.kind === 'start' || command.kind === 'retry' ||
          (command.kind === 'move' && command.status === 'todo');
        if (starts && this.needsInitModal(ticket)) {
          if (navigation !== this._navigationSeq) return result('obsolete');
          await this.openInitModal(ticket, this.lifecycleCommand(key, 'initialize', ticket));
          return result(this.initModal ? 'initialized' : 'obsolete');
        }
        if (command.kind === 'archive' && !command.confirmed) {
          if (navigation !== this._navigationSeq) return result('obsolete');
          this.openArchivePrompt(key);
          if (this.archivePromptId === key) this._lifecycleArchiveCommand = { ...command, confirmed: true };
          return result('confirmation');
        }
        if (command.kind === 'delete' && !command.confirmed) {
          if (navigation !== this._navigationSeq) return result('obsolete');
          if (this.ticketKey(this.selectedTicket) !== key) {
            const opened = await this._paletteOpenTicket(ticket);
            if (!owned()) return result('cancelled');
            if (!opened || this.ticketKey(this.selectedTicket) !== key) return result('refused');
            ticket = this.lifecycleResolve(key);
            if (command.expected !== this._lifecycleState(ticket) || !this._lifecycleAllowed(ticket, command)) return result('obsolete');
          }
          this.openDeleteModal();
          return result('confirmation');
        }
        if (!owned()) return result('cancelled');
        transportStarted = true;
        let outcome;
        const moves = command.kind === 'move' || command.kind === 'cancel';
        if (moves && !batch && !secondary && (!this.boardScoped || !this.isMobile) && this.sourceTicketById(ticket.id, ticket)) {
          outcome = await this._moveTaskTransport(key, command.status, { managed: true });
        } else if (['annotate', 'review'].includes(command.kind)) {
          outcome = await this._startPlannotatorTransport(ticket, command.endpoint, command.label);
        } else {
          // A batch reports acknowledged writes without applying optimistic moves.
          // This also lets Move/Cancel classify post-write server errors like Queue.
          let body = moves ? { status: command.status } : command.kind === 'set-stage' ? { stage: command.stage } : command.body;
          if (command.kind === 'archive') body = { note: command.note || '' };
          const requireStatus = this.boardScoped || batch || secondary || ['queue-saved', 'schedule', 'workflow-restart-from'].includes(command.kind);
          outcome = await this._lifecyclePost(key, command.endpoint, body,
            command.kind === 'delete' ? 'DELETE' : 'POST',
            { reconcileAfterPost, reportError, requireStatus, confirmStatus: command.confirmStatus });
        }
        if (outcome?.outcome === 'uncertain' && reconcileAfterPost) {
          const reconciliationId = ++reconciliationSequence;
          const owner = this.isServer(ticket) ? this.sourceName(ticket) + ' · ' + ticket.id + ': ' : '';
          const error = owner + (outcome.error ? 'Result unknown: ' + outcome.error : lifecycleReasons.uncertain);
          this._lifecycleUncertain[key] = { id: reconciliationId, expected: command.expected, error, reviewRequired: false,
            confirmStatus: command.confirmStatus };
          const resolution = await this.lifecycleReconcile(key, reconciliationId);
          const legacyMessage = !batch && !secondary && command.kind !== 'queue-saved';
          const message = legacyMessage && outcome.error
            ? (moves ? 'Move result' : 'Result') + ' uncertain; refresh before trying again: ' + outcome.error : error;
          if (reportError) this.error = message;
          return { ...result('uncertain', message), resolution, reconciliationId };
        }
        if (outcome?.outcome === 'success' && !suppressToast && !this._appDestroyed) {
          const name = this.isServer(ticket) ? this.sourceName(ticket) + ' · ' + ticket.id : ticket.id;
          if (['start', 'queue-saved'].includes(command.kind) || (command.kind === 'initialize' && ticket.kind !== 'epic')) {
            this.showToast(name + ': ' + (ticket.blockers?.length ? 'Queued' : 'Run requested'));
          } else if (command.kind === 'workflow-restart-from') {
            this.showToast(name + ': Restarted from ' + command.body.node);
          } else if (command.kind === 'restore') {
            this.showToast(name + ' restored');
          } else if (command.kind === 'retry') {
            const message = this.workflowWaiting?.(ticket) ? 'Wait re-arm requested' : 'Retry requested';
            this.showToast(name + ': ' + message);
          }
        }
        return result(outcome?.outcome || 'failed', outcome?.error);
      } catch (e) {
        if (!transportStarted && !owned()) return result('cancelled');
        if (reportError) this.error = e.message;
        return result('failed', e.message);
      } finally {
        delete this.lifecyclePending[key];
        // Sortable may already have moved a DOM node even on refusal/init.
        this.recomputeBoard();
      }
    },

    _lifecycleReadExact(key) {
      return this.ticketRead(async signal => {
        const ticket = await this.readExactTicket(key, signal, 'Could not verify this ticket.', undefined, { cache: 'no-store' });
        return this._lifecycleAcknowledges(key, ticket, true) ? ticket : null;
      });
    },

    async _lifecycleReadSubject(key, apply = false) {
      if (!key || this._appDestroyed || this.needsAuth) return null;
      const touched = this._beginSnapshot();
      const current = () => !touched.has(key) && !this._appDestroyed && !this.needsAuth;
      try {
        const ticket = await this._lifecycleReadExact(key);
        if (!ticket || !current()) return null;
        if (apply) {
          this.applyTicketUpdate(ticket, { openTerminal: false, preserveBoardMembership: true });
          this.recomputeBoard();
        }
        return ticket;
      } catch (e) {
        if (apply && e.status === 404 && current()) this._lifecycleRemoveTicket(key);
        return null;
      } finally { this._endSnapshot(touched); }
    },

    _lifecycleRefresh(subject) {
      return this._lifecycleReadSubject(this.ticketKey(subject), true);
    },

    async lifecycleRefreshTicket(subject) {
      const previousError = this.error;
      const resolution = await this.lifecycleReconcile(subject);
      if (this._appDestroyed) return;
      if (resolution === 'refresh-required') this.error = 'Could not verify the last request. Refresh this ticket before trying again.';
      else {
        if (this.error === previousError) this.error = null;
        this.showToast('Ticket refreshed');
      }
    },

    // Omit reconciliationId to refresh the current block from outside its sheet.
    // Only 'retryable' lets the original descriptor be reconsidered.
    async lifecycleReconcile(subject, reconciliationId) {
      const key = this.ticketKey(subject);
      if (!this.lifecycleNeedsReconciliation(key)) return 'review-required';
      const pending = this._lifecycleUncertain[key];
      if (reconciliationId !== undefined && reconciliationId !== pending.id) return 'review-required';
      if (this._appDestroyed || this.needsAuth) return 'refresh-required';
      if (reconciliationReads.has(key)) return reconciliationReads.get(key);
      const read = this._lifecycleReadUncertain(key, pending);
      reconciliationReads.set(key, read);
      try { return await read; }
      finally { reconciliationReads.delete(key); }
    },

    async _lifecycleReadUncertain(key, pending) {
      const touched = this._beginSnapshot();
      try {
        let ticket;
        try {
          ticket = await this._lifecycleReadExact(key);
        } catch (e) {
          if (e.status !== 404 || touched.has(key) || this._appDestroyed || this.needsAuth) return 'refresh-required';
          this._lifecycleRemoveTicket(key);
          this._lifecycleReviewEpochs[key] = pending.id;
          delete this._lifecycleUncertain[key];
          return 'review-required';
        }
        if (this._appDestroyed || this.needsAuth || !this._lifecycleAcknowledges(key, ticket, true)) return 'refresh-required';
        const readState = this._lifecycleState(ticket);
        // Preserve contrary evidence from this GET even if its projection cannot
        // be applied. Arrival order cannot distinguish a delayed SSE from a newer update.
        pending.reviewRequired ||= readState !== pending.expected;
        if (touched.has(key)) {
          if (readState !== this._lifecycleState(this.lifecycleResolve(key))) return 'refresh-required';
        } else {
          this.applyTicketUpdate(ticket, { openTerminal: false, preserveBoardMembership: true });
          this.recomputeBoard();
        }
        if (pending.reviewRequired) this._lifecycleReviewEpochs[key] = pending.id;
        delete this._lifecycleUncertain[key];
        if (pending.confirmStatus === ticket.status) return 'confirmed';
        return pending.reviewRequired ? 'review-required' : 'retryable';
      } catch (_) { return 'refresh-required'; }
      finally { this._endSnapshot(touched); }
    },

    _lifecycleAcknowledges(key, updated, requireStatus = false) {
      return this.ticketResponseMatches(key, updated) &&
        (!requireStatus || (typeof updated.status === 'string' && !!updated.status));
    },

    _lifecycleRemoveTicket(key) {
      const identity = this.ticketIdentity(key);
      if (this.isSecondary(identity)) this.deleteSecondaryTicket(identity);
      else {
        this._touchTicket(identity);
        this.tickets = this.tickets.filter(t => this.ticketKey(t) !== key);
        if (this.ticketKey(this.selectedTicket) === key) this.closeDetail();
        this.updateFavicon();
      }
      this.recomputeBoard();
    },

    async _lifecyclePost(key, endpoint, body, method = 'POST', {
      reconcileAfterPost = false, reportError = true, requireStatus = reconcileAfterPost, confirmStatus,
    } = {}) {
      const touched = this._beginSnapshot();
      try {
        const options = { method };
        if (body !== undefined) { options.headers = { 'Content-Type': 'application/json' }; options.body = JSON.stringify(body); }
        if (method === 'DELETE') options.headers = { 'X-Kontora-Confirm': 'delete-ticket-file' };
        const response = await fetch(this.ticketURL(key, endpoint ? '/' + endpoint : '', method), options);
        this.checkTicketWriteAuth?.(response);
        if (!response.ok) {
          const failure = await response.json().catch(() => null);
          const message = failure?.error || (endpoint || 'Delete') + ' failed';
          // The write and its response are separate operations on the server.
          if (reconcileAfterPost && response.status >= 500 && !notSent(response)) throw new Error(message);
          if (reportError) this.error = message;
          return { outcome: confirmStatus && response.status === 409 ? 'conflict' : 'failed', error: message };
        }
        const updated = method === 'DELETE' && response.status === 204 ? null : await response.json();
        if (method !== 'DELETE' && (!this._lifecycleAcknowledges(key, updated, requireStatus) || (confirmStatus && updated.status !== confirmStatus))) {
          throw new Error('Invalid ticket acknowledgement');
        }
        // Keep intervening stream updates instead of applying the reply,
        // except for an acknowledged DELETE, which removes the ticket.
        if (!this._appDestroyed) {
          if (method === 'DELETE') this._lifecycleRemoveTicket(key);
          else if (!touched.has(key)) {
            this.applyTicketUpdate(updated, { preserveBoardMembership: true });
            this.recomputeBoard();
          }
        }
        return { outcome: 'success' };
      } catch (e) {
        if (reconcileAfterPost) return { outcome: 'uncertain', error: e.message };
        const error = 'Result uncertain; refresh before trying again: ' + e.message;
        if (reportError) this.error = error;
        await this._lifecycleRefresh(key);
        return { outcome: 'uncertain', error };
      } finally { this._endSnapshot(touched); }
    },
  };
}
