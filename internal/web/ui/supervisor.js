// Supervisor conversation on the epic page: wait state, questions and answers,
// the reply composer and the publication decision. Every key is prefixed
// supervisor* because epics.js owns the epic page and its unprefixed helpers.

const requestID = () => crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');

const stateLabels = { active: 'not finished', blocked: 'waiting on dependencies', done: 'done', missing: 'missing', detached: 'moved out of the epic' };

export function supervisorWatchLabel(state) {
  if (!state) return '';
  const [status, blocked] = state.split(':');
  return (stateLabels[status] || status.replace(/_/g, ' ')) + (blocked ? ' (blocked)' : '');
}

// supervisorStatusText says why the supervisor is not running, or what runs.
export function supervisorStatusText(epic) {
  const info = epic?.supervisor;
  if (!info) return '';
  if (epic.status === 'in_progress') return 'Supervisor turn running.';
  if (info.waiting && info.disarmed) {
    return 'Paused. Replies are saved; Resume starts the next turn.';
  }
  if (info.waiting === 'reply') return 'Needs your reply.';
  if (info.waiting === 'children') return 'Waiting for children.';
  if (epic.status === 'todo' && info.ready) return 'Next turn queued: ' + info.ready + '.';
  if (epic.status === 'human_review') return 'Ready for review.';
  if (epic.status === 'paused') return 'Paused.';
  return '';
}

// supervisorThread lists saved answers in order, then the open question.
export function supervisorThread(info) {
  if (!info) return [];
  const rows = [];
  for (const d of info.decisions || []) {
    rows.push({ key: 'q:' + d.question_id + ':' + d.revision, kind: 'question', who: 'Supervisor asked', text: d.question });
    rows.push({ key: 'a:' + d.question_id + ':' + d.revision, kind: 'answer', who: d.operator ? d.operator + ' answered' : 'You answered',
      text: d.answer, pending: !d.delivered });
  }
  const q = info.question;
  if (q) rows.push({ key: 'q:' + q.id + ':' + q.revision, kind: 'question', open: true, who: 'Supervisor asks', text: q.text, recommendation: q.recommendation || '' });
  return rows;
}

export function supervisorPublicationText(info) {
  const p = info?.publication;
  if (!p) return 'No decision. The supervisor keeps the result local.';
  if (p.decision === 'local') return 'Keep the result local.';
  let text = 'Open one pull request from ' + p.head + ' into ' + p.base + ' on ' + p.repository + ' through ' + p.remote + '.';
  if (p.pull_request) text += ' Pull request: ' + p.pull_request;
  return text;
}

const pane = (suffix) => `
<section class="supervisor-pane" aria-label="Supervisor conversation">
  <p class="supervisor-status" role="status" x-text="supervisorStatus()"></p>
  <template x-if="selectedEpic?.supervisor?.summary">
    <p class="supervisor-summary"><span class="side-label">last turn</span> <span x-text="selectedEpic.supervisor.summary"></span></p>
  </template>
  <template x-if="selectedEpic?.supervisor?.watching?.length">
    <ul class="supervisor-watch" aria-label="Watched children">
      <template x-for="w in selectedEpic.supervisor.watching" :key="w.id">
        <li><button type="button" class="text-accent hover:underline font-mono" @click="openTicketRef({ id: w.id })" x-text="w.id"></button>
          <span class="text-tx-3" x-text="supervisorWatchLabel(w.state)"></span></li>
      </template>
    </ul>
  </template>
  <ol class="supervisor-thread" aria-label="Questions and answers">
    <template x-for="row in supervisorThread()" :key="row.key">
      <li :class="row.kind === 'answer' ? 'supervisor-answer' : 'supervisor-question'" :data-open="row.open ? 'true' : null">
        <span class="supervisor-who" x-text="row.who"></span>
        <p class="supervisor-text" x-text="row.text"></p>
        <p x-show="row.recommendation" class="supervisor-recommendation" x-text="'Recommendation: ' + row.recommendation"></p>
        <p x-show="row.pending" class="supervisor-pending">The next turn will read this answer.</p>
      </li>
    </template>
    <li x-show="!supervisorThread().length" class="supervisor-empty">No questions yet.</li>
  </ol>
  <form x-show="supervisorCanReply()" @submit.prevent="supervisorSendReply()" class="supervisor-reply">
    <label for="supervisor-reply-${suffix}" class="side-label">Your reply</label>
    <textarea id="supervisor-reply-${suffix}" x-model="supervisorReplyDraft" rows="3" maxlength="16384"
              @keydown.enter="if ($event.metaKey || $event.ctrlKey) { $event.preventDefault(); supervisorSendReply(); }"
              class="bg-surface-900 border border-edge-input rounded-md px-3 py-2 text-tx-2 text-[13px]"></textarea>
    <div class="flex items-center gap-3">
      <button type="submit" class="btn-accent" :disabled="supervisorReplyBusy || !supervisorReplyDraft.trim()"
              x-text="supervisorReplyBusy ? 'Sending…' : 'Send reply'"></button>
      <span x-show="supervisorReplyError" role="alert" class="text-err text-xs" x-text="supervisorReplyError"></span>
    </div>
  </form>
  <p x-show="supervisorReplyNotice" role="status" class="text-xs text-tx-3" x-text="supervisorReplyNotice"></p>
  <section class="supervisor-publication" aria-label="Publication decision">
    <span class="side-label">publication</span>
    <p class="text-[13px] text-tx-2" x-text="supervisorPublicationText()"></p>
    <form @submit.prevent="supervisorSavePublication()" class="supervisor-publication-form">
      <fieldset class="flex gap-4 flex-wrap">
        <legend class="sr-only">Delivery</legend>
        <label class="flex items-center gap-1.5 text-[13px]"><input type="radio" value="local" x-model="supervisorPubForm.decision"> Keep local</label>
        <label class="flex items-center gap-1.5 text-[13px]"><input type="radio" value="pull_request" x-model="supervisorPubForm.decision"> Open a pull request</label>
      </fieldset>
      <div x-show="supervisorPubForm.decision === 'pull_request'" class="supervisor-publication-fields">
        <label>Remote <input type="text" x-model="supervisorPubForm.remote" autocomplete="off" spellcheck="false"></label>
        <label>Repository <input type="text" x-model="supervisorPubForm.repository" placeholder="owner/name" autocomplete="off" spellcheck="false"></label>
        <label>Base <input type="text" x-model="supervisorPubForm.base" autocomplete="off" spellcheck="false"></label>
        <label>Head <input type="text" :value="selectedEpic?.supervisor?.branch || ''" readonly></label>
      </div>
      <div class="flex items-center gap-3">
        <button type="submit" class="btn-outline" :disabled="supervisorPubBusy" x-text="supervisorPubBusy ? 'Saving…' : 'Save decision'"></button>
        <span x-show="supervisorPubError" role="alert" class="text-err text-xs" x-text="supervisorPubError"></span>
      </div>
    </form>
  </section>
</section>`;

export function kontoraSupervisor() {
  return {
    supervisorPaneMarkup: pane('desktop'),
    supervisorPaneMarkupMobile: pane('mobile'),
    supervisorReplyDraft: '',
    supervisorReplyBusy: false,
    supervisorReplyError: '',
    supervisorReplyNotice: '',
    // One request ID per answer text, so resending after an uncertain failure
    // is recognized as the same reply.
    _supervisorReplyAttempt: null,
    supervisorPubForm: { decision: 'local', remote: 'origin', repository: '', base: 'main' },
    supervisorPubBusy: false,
    supervisorPubError: '',
    _supervisorPubFor: '',

    supervisorStatus() { return supervisorStatusText(this.selectedEpic); },
    supervisorThread() { return supervisorThread(this.selectedEpic?.supervisor); },
    supervisorWatchLabel(state) { return supervisorWatchLabel(state); },
    supervisorPublicationText() { return supervisorPublicationText(this.selectedEpic?.supervisor); },

    supervisorCanReply() {
      const epic = this.selectedEpic;
      return !!epic?.supervisor?.question && !this.isSecondary(epic);
    },

    // supervisorOpen fills the publication form from the saved decision once
    // per epic, so typing is not overwritten by live updates.
    supervisorOpen() {
      const epic = this.selectedEpic;
      if (!epic || this._supervisorPubFor === epic.id) return;
      this._supervisorPubFor = epic.id;
      this.supervisorReplyDraft = '';
      this.supervisorReplyError = '';
      this.supervisorReplyNotice = '';
      this._supervisorReplyAttempt = null;
      const p = epic.supervisor?.publication;
      this.supervisorPubForm = p
        ? { decision: p.decision, remote: p.remote || 'origin', repository: p.repository || '', base: p.base || 'main' }
        : { decision: 'local', remote: 'origin', repository: '', base: epic.base_branch || 'main' };
      this.supervisorPubError = '';
    },

    async _supervisorPost(path, body) {
      const epic = this.selectedEpic;
      const res = await fetch(this.ticketURL(epic, '/supervisor/' + path, 'POST'), {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      });
      this.checkTicketWriteAuth?.(res);
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw Object.assign(new Error(data.error || 'Request failed'), { status: res.status });
      return data;
    },

    async supervisorSendReply() {
      const epic = this.selectedEpic;
      const q = epic?.supervisor?.question;
      const answer = this.supervisorReplyDraft.trim();
      if (!q || !answer || this.supervisorReplyBusy) return;
      const attemptKey = q.id + ':' + q.revision + ':' + answer;
      if (this._supervisorReplyAttempt?.key !== attemptKey) this._supervisorReplyAttempt = { key: attemptKey, id: requestID() };
      this.supervisorReplyBusy = true;
      this.supervisorReplyError = '';
      this.supervisorReplyNotice = '';
      try {
        const result = await this._supervisorPost('reply', { question_id: q.id, revision: q.revision, answer, request_id: this._supervisorReplyAttempt.id });
        this.supervisorReplyDraft = '';
        this._supervisorReplyAttempt = null;
        this.supervisorReplyNotice = result.queued ? 'Reply saved. The next supervisor turn is queued.'
          : result.duplicate ? 'This answer was already saved.'
            : 'Reply saved. Resume the epic to start the next turn.';
      } catch (e) {
        this.supervisorReplyError = e.status === 409
          ? e.message + '. Reload the epic and check the question.'
          : 'Outcome uncertain: ' + e.message + '. Send again to retry the same reply.';
      } finally {
        this.supervisorReplyBusy = false;
      }
      if (this.selectedEpic?.id === epic.id) await this.epicFetchDetail(epic.id, { refreshing: true });
    },

    async supervisorSavePublication() {
      const epic = this.selectedEpic;
      if (!epic || this.supervisorPubBusy) return;
      const form = this.supervisorPubForm;
      const body = form.decision === 'local'
        ? { decision: 'local', request_id: requestID() }
        : { decision: 'pull_request', remote: form.remote.trim(), repository: form.repository.trim(), head: epic.supervisor?.branch || '',
          base: form.base.trim(), request_id: requestID() };
      this.supervisorPubBusy = true;
      this.supervisorPubError = '';
      try {
        await this._supervisorPost('publication', body);
      } catch (e) {
        this.supervisorPubError = e.message;
      } finally {
        this.supervisorPubBusy = false;
      }
      if (this.selectedEpic?.id === epic.id) await this.epicFetchDetail(epic.id, { refreshing: true });
    },
  };
}
