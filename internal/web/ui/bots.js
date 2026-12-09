import { kontoraAssistant } from './assistant.js';

const segment = value => encodeURIComponent(value);
const profilePath = id => '/' + segment(id);
const runPath = ref => '/runs/' + segment(ref.automation_id) + '/' + segment(ref.run ?? ref.n);
const blankProfile = () => ({ id: '', name: '', brief: '', project: '', agent: '' });

export function parseBotsRoute(hash) {
  const match = hash.match(/^\/bots(?:\/([^/?]+)(?:\/chats\/([^/?]+)|\/runs\/([^/?]+)\/([1-9]\d*))?)?$/);
  if (!match) return null;
  try {
    const [, id, thread, automation, run] = match;
    return { view: 'bots', botsId: id ? decodeURIComponent(id) : '', botsThreadId: thread ? decodeURIComponent(thread) : '',
      botsRun: automation ? { automation_id: decodeURIComponent(automation), run } : null };
  } catch { return { view: 'bots' }; }
}

export function kontoraBots() {
  let draftForChat = null;
  let read = null;
  let activity = null;
  return {
    botsInputClass: 'bg-surface-800 border border-edge-input rounded px-3 py-2 text-base text-tx-2 focus:border-accent/40',
    botsRows: [],
    botsAvailable: false,
    botsLoading: false,
    botsPending: false,
    botsError: '',
    botsId: '',
    botsThreadId: '',
    botsRun: null,
    botsDetail: null,
    botsThread: null,
    botsInitialDraft: '',
    botsProfileDraft: null,
    botsAnswerTarget: null,
    botsAnswer: '',

    botsHash(id = this.botsId, thread = this.botsThreadId, run = this.botsRun) {
      return '#/bots' + (id ? profilePath(id) : '') + (thread ? '/chats/' + segment(thread) : run ? runPath(run) : '');
    },
    botsOpen(id = '', thread = '', run = null) {
      return this.navigateDestination({ view: 'bots', botsId: id, botsThreadId: thread, botsRun: run });
    },
    botsLeave() {
      read?.abort();
      read = null;
      activity = null;
      draftForChat = null;
      this.botsDetail = null;
      this.botsThread = null;
      this.botsProfileDraft = null;
      this.botsAnswerTarget = null;
    },
    async botsRequest(path = '', method = 'GET', body, signal) {
      const opts = { method, signal };
      if (body !== undefined) {
        opts.headers = { 'Content-Type': 'application/json' };
        opts.body = JSON.stringify(body);
      }
      const res = await fetch('/api/bots' + path, opts);
      if (res.status === 401 && !signal?.aborted) this.needsAuth = true;
      if (res.status === 204 || (res.ok && method !== 'GET' && res.status === 202)) return null;
      const data = await res.json().catch(() => null);
      if (!res.ok || !data) throw Object.assign(new Error(data?.error || 'Bots request failed (' + res.status + ').'), { status: res.status });
      return data;
    },
    async botsLoadProfiles(signal) {
      const data = await this.botsRequest('', 'GET', undefined, signal);
      if (!signal?.aborted && !this._appDestroyed) {
        this.botsRows = data.bots || [];
        this.botsAvailable = data.available === true;
      }
      return data;
    },
    async botsApplyRoute(route, navigation) {
      read?.abort();
      const controller = read = new AbortController();
      const refresh = activity = { dirty: false, running: false };
      const current = () => read === controller && this._navigationSeq === navigation && !this._appDestroyed;
      this.botsId = route.botsId || '';
      this.botsThreadId = route.botsThreadId || '';
      this.botsRun = route.botsRun || null;
      this.botsDetail = null;
      this.botsThread = null;
      this.botsInitialDraft = '';
      this.botsProfileDraft = null;
      this.botsAnswerTarget = null;
      this.botsError = '';
      this.botsLoading = true;
      try {
        if (!this.botsId) {
          await this.botsLoadProfiles(controller.signal);
        } else {
          const path = profilePath(this.botsId);
          const threadId = this.botsThreadId;
          const detail = await this.botsRequest(path, 'GET', undefined, controller.signal);
          if (!current()) return false;
          if (detail.profile?.id !== this.botsId) throw new Error('The server returned a different bot.');
          this.botsDetail = detail;
          if (threadId) {
            // Do not mount any chat or transcript until the scoped lookup has succeeded.
            const thread = await this.botsRequest(path + '/threads/' + segment(threadId), 'GET', undefined, controller.signal);
            if (!current()) return false;
            if (thread.id !== threadId) throw new Error('The server returned a different chat.');
            if (!thread.running) {
              const answer = (detail.questions || []).find(q => q.thread_id === threadId)?.answer;
              if (answer && thread.answer_submission_id) {
                this.botsInitialDraft = answer;
              } else if (!thread.turns && !thread.messages?.length && (draftForChat?.id === threadId || detail.followups?.[threadId])) {
                this.botsInitialDraft = 'What did this run find, and what should we do next?';
              }
            }
            draftForChat = null;
            this.botsThread = thread;
          }
        }
      } catch (error) {
        if (current()) this.botsError = error.message;
      } finally {
        if (current()) {
          this.botsLoading = false;
          if (refresh.dirty) void this.botsRefreshActivity();
          this.$nextTick(() => {
            if (current() && !this.interactionOwner?.()) this.$refs.botsHeading?.focus({ preventScroll: true });
          });
        }
      }
      return current();
    },
    botsRefresh() {
      return this.botsOpen(this.botsId, this.botsThreadId, this.botsRun);
    },
    async botsRefreshActivity() {
      if (this.currentView !== 'bots' || !this.botsId || this.botsThreadId || !activity) return;
      const refresh = activity;
      const signal = read.signal;
      const id = this.botsId;
      refresh.dirty = true;
      if (this.botsLoading || refresh.running) return;
      refresh.running = true;
      try {
        while (refresh.dirty && activity === refresh && !this._appDestroyed) {
          refresh.dirty = false;
          try {
            const detail = await this.botsRequest(profilePath(id), 'GET', undefined, signal);
            if (activity === refresh && detail.profile?.id === id && !this._appDestroyed) this.botsDetail = detail;
          } catch { /* Keep the last usable snapshot. */ }
        }
      } finally {
        refresh.running = false;
      }
    },
    botAssistant() {
      const assistant = kontoraAssistant(this.botsId);
      assistant.destroy = function () { this.assistantDestroy(); };
      return assistant;
    },
    botsEdit(profile = null) {
      this.botsError = '';
      this.botsProfileDraft = profile ? { ...profile } : blankProfile();
      this.$nextTick(() => this.$refs.botsProfileName?.focus());
    },
    async botsMutate(action) {
      if (this.botsPending) return;
      const navigation = this._navigationSeq;
      const current = () => this.currentView === 'bots' && this._navigationSeq === navigation && !this._appDestroyed;
      this.botsPending = true;
      this.botsError = '';
      try {
        await action(current);
      } catch (error) {
        if (current()) this.botsError = error.message;
      } finally {
        this.botsPending = false;
      }
    },
    botsSaveProfile() {
      return this.botsMutate(async current => {
        const profile = { ...this.botsProfileDraft, name: this.botsProfileDraft.name.trim(), create_only: !this.botsId };
        await this.botsRequest(profilePath(profile.id), 'PUT', profile);
        if (current()) await this.botsOpen(profile.id);
      });
    },
    botsDeleteProfile() {
      const { id, name } = this.botsDetail.profile;
      if (!window.confirm('Delete ' + name + '? Its ID cannot be reused.')) return;
      return this.botsMutate(async current => {
        await this.botsRequest(profilePath(id), 'DELETE');
        if (current()) await this.botsOpen();
      });
    },
    botsNewChat() {
      return this.botsMutate(async current => {
        const id = this.botsId;
        const thread = await this.botsRequest(profilePath(id) + '/threads', 'POST', { autonomy: 'ask' });
        if (current()) await this.botsOpen(id, thread.id);
      });
    },
    botsOpenAutomation(row) {
      return this.navigateDestination({ view: 'automations', automationsId: row.id, automationsMode: 'detail' });
    },
    botsSelectedRun() {
      return (this.botsDetail?.runs || []).find(run => run.automation_id === this.botsRun?.automation_id && String(run.n) === String(this.botsRun?.run));
    },
    botsRunTitle(run) {
      return (run.spec?.name || run.key || run.automation_id) + ' · run #' + run.n;
    },
    botsRunKey(run) {
      return run.automation_id + ':' + (run.run ?? run.n);
    },
    botsRunLog(run) {
      return '/api/automations/' + segment(run.automation_id) + '/runs/' + segment(run.run ?? run.n) + '/log?raw=1';
    },
    botsQuestions(answered = false) {
      return (this.botsDetail?.questions || []).filter(question => !!question.answer === answered);
    },
    botsAnswerSent(question) {
      return (this.botsDetail?.chats || []).some(chat => chat.id === question.thread_id && chat.turns > 0);
    },
    botsAnswerOpen(question) {
      this.botsAnswerTarget = this.botsRunKey(question);
      this.botsAnswer = '';
      this.$nextTick(() => document.getElementById('bots-answer')?.focus());
    },
    botsFollowup(run, answer = '') {
      return this.botsMutate(async current => {
        const id = this.botsId;
        // Prepare the linked chat and persist the answer. Only a separate Send
        // in that chat may make a model request.
        const thread = await this.botsRequest(profilePath(id) + runPath(run) + '/followup', 'POST', { answer });
        if (!current()) return;
        draftForChat = { id: thread.id };
        await this.botsOpen(id, thread.id);
      });
    },
    botsChatRun() {
      return this.botsDetail?.followups?.[this.botsThreadId] || (this.botsDetail?.questions || []).find(q => q.thread_id === this.botsThreadId);
    },
    botsOpenReceipt(receipt) {
      const source = receipt.source;
      return this.botsOpen(receipt.bot_id, source?.thread_id || '', this.botsReceiptRun(source));
    },
    botsReceiptRun(source) {
      return source?.automation_id && source.run ? source : null;
    },
    botsMemory() {
      return [...(this.botsDetail?.memory || [])].sort((a, b) => b.revision - a.revision);
    },
    botsUndo(revision) {
      if (!window.confirm('Restore this saved text as a new memory revision?')) return;
      return this.botsMutate(async current => {
        const id = this.botsId;
        const expected = this.botsMemory()[0]?.revision;
        await this.botsRequest(profilePath(id) + '/memory/undo', 'POST', { expected, revision });
        if (current()) await this.botsOpen(id);
      });
    },
  };
}
