// The Assistant chat drives Kontora through the same verbs the CLI uses.
//
// Every key is prefixed. activity.js already owns toolKey, toolExpanded,
// toolFailed, toggleTool and eventTime for the ticket transcript, and merge()
// throws on a repeated key, so the pane carries its own copies rather than
// sharing state with the ticket detail view.

import { activityPage } from './activity_pages.js';
import { resourceOwner } from './board.js';
import { assistantBotWorkspaceMarkup } from './assistant_markup.js';
import { stableTapeCount, toolResultRecorded } from './tape.js';

const ASSISTANT_POLL_MS = 1500;
const ASSISTANT_WINDOW = 200;
const ASSISTANT_PAGE = 50;

function assistantRaw(value) {
  return globalThis.Alpine?.raw ? globalThis.Alpine.raw(value) : value;
}

function assistantEqual(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object') return false;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length &&
    keys.every(key => Object.hasOwn(b, key) && assistantEqual(a[key], b[key]));
}
// The wait before each reconnect, and the cap: four entries, so a turn gets
// five connections and the fifth failure opens nothing more.
const ASSISTANT_STREAM_BACKOFF = [800, 1600, 3200, 5000];

// The page-context cap the API enforces (assistantContextMax). Trimmed here so
// a message is never rejected for describing the page.
const ASSISTANT_CONTEXT_MAX = 2 * 1024;

// The slash commands the composer offers. They write a phrasing the agent can
// act on rather than being executed by the browser: the pane types for the
// user, it does not drive the daemon itself.
const ASSISTANT_SLASH = [
  { name: 'status', hint: 'what is running right now', text: 'What is running right now? Summarise the board.' },
  { name: 'stuck', hint: 'tickets that need a person', text: 'Which tickets are paused, failed, or waiting on a human? Say what each one needs.' },
  { name: 'run', hint: 'start a ticket', text: 'Run ticket ' },
  { name: 'move', hint: 'change a ticket status', text: 'Move ticket ' },
  { name: 'note', hint: 'append a note', text: 'Add a note to ticket ' },
  { name: 'logs', hint: 'read a run transcript', text: 'Show me the last run of ticket ' },
];

// Keep native EventSource handles outside Alpine's deep proxy. The ordinary
// dock and each mounted bot chat have separate stream owners.
const newAssistantStream = () => ({
  es: null,
  // The thread the open connection belongs to, so a second call for it is a
  // no-op rather than a reconnect.
  threadID: '',
  // Monotonic, re-checked in every callback: a frame from a thread the user
  // switched away from must not paint into the new one.
  seq: 0,
  // The generation the client holds. A delta naming another one is ignored.
  gen: 0,
  // Deltas since the last paint.
  buf: '',
  // Separate from raf because the callback can run before raf is assigned,
  // which would leave a pending flag nothing clears.
  queued: false,
  raf: null,
  tries: 0,
  retry: null,
  retryAt: 0,
  exhausted: false,
});
const ordinaryAssistantStream = newAssistantStream();
export const assistantStream = ordinaryAssistantStream;

function assistantStored(key, fallback) {
  try {
    const v = localStorage.getItem(key);
    return v === null ? fallback : v;
  } catch (e) {
    return fallback;
  }
}

function assistantStore(key, value) {
  try { localStorage.setItem(key, value); } catch (e) { /* private mode */ }
}

// A recorded timestamp as milliseconds, or null when the field is missing or
// unreadable. A pi session this build cannot read the clock off leaves it null
// for the whole tape.
function assistantMs(value) {
  if (!value) return null;
  const t = Date.parse(value);
  return Number.isNaN(t) ? null : t;
}

function botMessageContext(value) {
  if (!value?.automation_id || !value.run) return null;
  return { automation_id: value.automation_id, run: value.run, ...(value.question && { question: value.question }) };
}

function botToolJSON(value) {
  try { return JSON.parse(value); } catch { return null; }
}

export function kontoraAssistant(botID = '', floating = false) {
  const assistantStream = botID ? newAssistantStream() : ordinaryAssistantStream;
  const threadPath = '/api/assistant/threads';
  const botChatPath = botID && '/api/bots/' + encodeURIComponent(botID) + '/chat';
  const chatPath = id => botChatPath || threadPath + '/' + encodeURIComponent(id);
  const mentionLane = botID ? 'bot-mention' : 'assistant-mention';
  let presentationBound = false, chatWasVisible = false, visibilityListener;
  let badgeTag = '', earlier = null;
  let configSeq = 0, threadsSeq = 0;
  const readRequests = new Set();
  let autonomySeed = assistantStored('kontora-assistant-autonomy-seed', null);
  // Avoid reconnecting and replaying settled text after an empty partial with
  // no pending tool; polling can discover any later block.
  let partialSettled = false;
  // Native request handles must not pass through Alpine's deep proxy.
  const lane = { epoch: 0, owner: {}, sends: new Set(), flight: null, again: false, destroyed: false, resolved: new Map() };
  let history = { events: null, messages: null, rows: [], visible: null, start: -1 };
  let botRetry = null, botPreparedDraft = null, botAdmissions = {};
  let botTurnJump = null, botTurnScrollTop = null, botName = '';
  return {
    ...(botID ? { assistantBotWorkspaceMarkup } : {}),
    // bb is itself an agent chat: its layout starts with the pane closed and keeps the standalone choice.
    assistantOpen: globalThis.document?.documentElement?.dataset?.ui !== 'bb' && assistantStored('kontora-assistant-open', '0') === '1',
    assistantNewDivider: null,
    // 'thread' is the live chat; 'history' is the list of past ones.
    assistantView: 'thread',
    assistantViewIntent: '',
    assistantAutonomy: assistantStored('kontora-assistant-autonomy', 'ask'),
    assistantFutureAutonomy: assistantStored('kontora-assistant-autonomy', 'ask'),
    _assistantBotNextAutonomy: null,
    // The GET /api/assistant payload. enabled false is what drives the
    // configure hint in place of the composer.
    assistantAgent: null,
    assistantDraft: '',
    _assistantDraftRevision: 0,
    assistantSending: false,
    assistantReadError: '',
    assistantReadRetries: 0,
    assistantReadRetryable: true,
    assistantStreaming: false,
    // The message being written. Plain text, not setProse: the 16-entry
    // markdown cache would evict per token, and an unterminated fence
    // mid-stream renders the rest of the reply as a code block.
    assistantPartial: '',
    // Bumped by a new block, so a reader replaces rather than appends.
    assistantPartialGen: 0,
    assistantPartialTool: '',
    // False once the block is sealed, which stops the caret.
    assistantPartialTyping: false,
    // Seconds the running turn has been going. 0 while the pane cannot tell,
    // which is a turn it did not start itself.
    assistantElapsed: 0,
    assistantThread: null,
    assistantThreads: [],
    assistantMessages: [],
    assistantEvents: [],
    _assistantRuns: [],
    assistantGate: null,
    assistantError: null,
    assistantContext: [],
    mobileAssistantContext: null,
    // The open slash or mention menu: { kind, rows, index, from }.
    assistantMenu: null,
    assistantAutonomyOpen: false,
    // Keyed by tool-call id, so a row stays open as the tape grows. Null
    // prototype: the keys come from the agent, and one called "constructor"
    // must not read a function where a boolean is expected.
    assistantExpanded: Object.create(null),
    assistantWindow: ASSISTANT_WINDOW,
    _assistantJumpPage: null,

    _assistantPoll: null,
    _assistantCursor: 0,
    _assistantOffset: 0,
    _assistantPriorTime: null,
    _assistantActivityLoaded: false,
    _assistantETag: '',
    _assistantSelectionSeq: 0,
    _assistantSelecting: false,
    _assistantTurnStart: null,
    _assistantTick: null,
    _assistantStick: true,
    _assistantComposing: false,
    _assistantCompositionEnding: false,
    _assistantCompositionTimer: null,

    // A fetch that throws on a status the pane cannot use, so every caller can
    // catch one thing. 304 passes through: it is the poll's "nothing new",
    // which the ETag revalidation depends on.
    async _assistantFetch(path, options, current) {
      const res = await fetch(path, options);
      if (res.status === 401) {
        if (!current || current()) this.needsAuth = true;
        throw Object.assign(new Error('unauthorized'), { status: 401 });
      }
      if (res.status === 304 || res.ok) return res;
      const data = await res.json().catch(() => ({}));
      throw Object.assign(new Error(data?.error || ('the daemon answered ' + res.status)), { status: res.status });
    },

    // --- the working state -----------------------------------------------

    // Every write of assistantStreaming goes through here, so the elapsed clock
    // and the poll cannot disagree about whether a turn is live. startedAt is
    // passed only by the pane that sent the message: a turn adopted from the
    // daemon has no start the pane can honestly count from, so it shows the
    // label with no number.
    _assistantSetStreaming(running, startedAt) {
      if (running && !this.assistantStreaming) {
        this._assistantTurnStart = startedAt || null;
        this.assistantElapsed = 0;
        if (this.assistantOpen && !this._appDestroyed && !lane.destroyed) {
          this._startAssistantTick();
          this._assistantOpenStream();
        }
      }
      if (!running) {
        this._assistantTurnStart = null;
        this.assistantElapsed = 0;
        this._stopAssistantTick();
        this._assistantCloseStream();
        // The text stays: a turn that died before writing its session file
        // leaves it as the only record of what the agent said.
        // _assistantAdoptPartial owns the removal, in the response that carries
        // the settled row. The caret and the pending call go: neither outlives
        // the turn, and LiveText.End drops the call for the same reason.
        this.assistantPartialTyping = false;
        this.assistantPartialTool = '';
      }
      this.assistantStreaming = running;
    },

    _startAssistantTick() {
      this._stopAssistantTick();
      if (!this._assistantTurnStart || !this.assistantOpen || this._appDestroyed || lane.destroyed) return;
      const self = this;
      const context = this._assistantContextToken();
      this._assistantTick = setInterval(function () {
        if (!self._assistantContextCurrent(context)) return;
        if (!self._assistantTurnStart) { self._stopAssistantTick(); return; }
        self.assistantElapsed = Math.floor((Date.now() - self._assistantTurnStart) / 1000);
      }, 1000);
    },

    _stopAssistantTick() {
      if (this._assistantTick !== null) {
        clearInterval(this._assistantTick);
        this._assistantTick = null;
      }
    },

    // What the working row reads. The agent can take a while before it writes
    // anything, so the row carries the count rather than a bare spinner.
    assistantWorkingLabel() {
      if (!this._assistantTurnStart) return 'working…';
      const s = Math.max(0, this.assistantElapsed);
      if (s < 60) return 'working… ' + s + 's';
      const m = Math.floor(s / 60);
      return 'working… ' + m + 'm ' + String(s % 60).padStart(2, '0') + 's';
    },

    // Presentation only. Opening or closing a shell never owns a server turn.
    assistantLaunchLabel() {
      if (this.assistantGate) return 'Approval';
      if (this.assistantStreaming) return 'Working';
      if (this.companionEnabled()) {
        const unread = this.assistantUnreadCount();
        if (unread) return 'Inbox ' + unread;
      }
      return '';
    },

    assistantLaunchHint() {
      const label = this.assistantLaunchLabel();
      if (label === 'Approval') return 'Assistant: waiting for your approval';
      if (label === 'Working') return 'Assistant: ' + this.assistantWorkingLabel();
      return label ? 'Assistant: ' + label + ' unread' : 'Open Assistant';
    },

    assistantUnreadCount() {
      return this.companionEnabled() ? (this.companionSnapshot?.items || []).filter(item => !item.read).length : 0;
    },

    assistantComposerID(name) {
      return (floating ? 'floating-bot-assistant-' : botID ? 'bot-assistant-' : this.isMobile ? 'assistant-page-' : 'assistant-') + name;
    },

    assistantChatVisible() {
      if (!this.assistantOpen || this.assistantView !== 'thread' || this._appDestroyed || lane.destroyed ||
          globalThis.document?.hidden || !this.assistantThreadVisible()) return false;
      if (floating) return this.assistantFloatingBotVisible();
      if (botID) return this.currentView === 'bots' && this.botsChat && this.botsId === botID;
      if (this.isMobile) return this.currentView === 'assistant';
      return !this.assistantActiveBot && (this.assistantFloatingAvailable?.() ?? true);
    },

    _assistantLeaveReadView() {
      chatWasVisible = false;
      this.assistantNewDivider = null;
    },

    _assistantBadgeOnly() {
      return !this.assistantOpen || globalThis.document?.hidden ||
        (!botID && !this.isMobile && (!!this.assistantActiveBot || this.assistantFloatingAvailable?.() === false));
    },

    _assistantWatchVisibility() {
      this.$watch?.('assistantChatVisible()', () => this._assistantChatVisibilityChanged());
      visibilityListener = () => this._assistantChatVisibilityChanged();
      globalThis.document?.addEventListener?.('visibilitychange', visibilityListener);
    },

    _assistantChatVisibilityChanged() {
      if (!this.assistantChatVisible()) {
        this._assistantLeaveReadView();
        this._assistantCloseStream();
      } else if (!lane.flight || lane.flight.badge || this._assistantETag) {
        this._assistantETag = '';
        void this._assistantResume();
      }
    },

    _assistantReadActivity(data) {
      if (data.unread == null) return;
      if (!this.assistantChatVisible()) {
        this._assistantLeaveReadView();
        return;
      }
      const firstOpening = !chatWasVisible;
      if (firstOpening && data.unread && data.read_through && !this.isMobile && botTurnJump === null && botTurnScrollTop === null) {
        const rows = this._assistantHistoryRows();
        const index = rows.findIndex(row => row.key === data.first_unread);
        const event = /^e(\d+)$/.exec(data.first_unread);
        if ((event && Number(event[1]) < this._assistantOffset) || (index >= 0 && index < history.first)) {
          // Do not acknowledge the snapshot until we can place its divider.
          this._assistantRequestEarlier(event ? Number(event[1]) : 0);
          return;
        }
        if (index >= 0) {
          this.assistantNewDivider = { key: data.first_unread, count: data.unread };
          this._assistantStick = false;
          const context = this._assistantContextToken();
          this._assistantRevealRow(index, () => {
            if (!this._assistantContextCurrent(context) || !this.assistantChatVisible() || !this.assistantNewDivider) return;
            const el = this._assistantScrollEl();
            const divider = el?.querySelector('[data-assistant-new-divider]');
            if (divider) el.scrollTop += divider.getBoundingClientRect().top - el.getBoundingClientRect().top - 12;
          });
        }
      }
      chatWasVisible = true;
      if (data.unread && data.read_through) this._assistantMarkRead(data.read_through);
    },

    _assistantMarkRead(through) {
      const id = this.assistantThread.id;
      const body = JSON.stringify({ read_through: through });
      const request = id + ':' + body;
      if (readRequests.has(request)) return;
      readRequests.add(request);
      void this._assistantFetch(chatPath(id) + '/read', {
        method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body,
      }, () => this.assistantChatVisible())
        .then(() => botID ? this.botsRefreshList?.() : this.assistantLoadThreads())
        .catch(() => { if (this.assistantThread?.id === id) this._assistantETag = ''; })
        .finally(() => readRequests.delete(request));
    },

    // --- scrolling -------------------------------------------------------

    _assistantScrollEl() {
      return globalThis.document?.getElementById(this.assistantComposerID('thread'));
    },

    // Read before the tape is spliced: a reader who has scrolled up to a tool
    // row keeps their place, and everyone else is carried along.
    _assistantNoteScroll(scrolled = false) {
      const el = this._assistantScrollEl();
      if (botID && (botTurnJump !== null || botTurnScrollTop !== null)) {
        if (botTurnJump !== null || !scrolled || !el || Math.abs(el.scrollTop - botTurnScrollTop) < 1) return;
        botTurnScrollTop = null;
      }
      // Hidden or unmounted transcripts have no meaningful scroll metrics.
      if (this.assistantView === 'thread' && el?.clientHeight > 0) {
        this._assistantStick = (el.scrollHeight - el.scrollTop - el.clientHeight) < 60;
      }
    },

    // The latch, on the scroll event rather than on every frame. A per-frame
    // read sees the grown scrollHeight against a scrollTop $nextTick has not
    // written yet, and silently un-sticks the transcript mid-reply.
    assistantThreadScrolled() {
      this._assistantNoteScroll(true);
    },

    assistantPageScrollOwner() {
      const app = this;
      return resourceOwner(function (alive) {
        const thread = this.$el;
        const observer = new ResizeObserver(() => {
          // Keep the latest turn in view when the keyboard shrinks the transcript.
          if (alive() && app.assistantView === 'thread' && thread.clientHeight > 0 && app._assistantStick) {
            thread.scrollTop = thread.scrollHeight;
          }
        });
        observer.observe(thread);
        const transcript = thread.querySelector('[data-assistant-transcript]');
        if (transcript) observer.observe(transcript);
        return () => observer.disconnect();
      });
    },

    _assistantScrollToEnd(force) {
      if ((botID && botTurnJump !== null) || (!force && !this._assistantStick) || (force && this.assistantNewDivider)) return;
      const self = this;
      const context = this._assistantContextToken();
      this.$nextTick(function () {
        if (!self._assistantContextCurrent(context) || self.assistantView !== 'thread' ||
            (botID && botTurnJump !== null) || (!force && !self._assistantStick) || (force && self.assistantNewDivider)) return;
        const el = self._assistantScrollEl();
        if (el?.clientHeight > 0) el.scrollTop = el.scrollHeight;
      });
    },

    // A jump can target an unmounted page. Mount it before the next tick
    // measures the unread divider or the requested bot turn.
    _assistantRevealRow(index, place) {
      this.assistantWindow = Math.max(this.assistantWindow, this._assistantHistoryRows().length - index);
      this._assistantJumpPage = Math.floor((this._assistantOffset + index) / ASSISTANT_PAGE);
      this.$nextTick(() => {
        this._assistantJumpPage = null;
        place();
      });
    },

    _assistantResetBotScrollPadding() {
      const style = this._assistantScrollEl()?.style;
      style?.removeProperty('--bot-chat-turn-before');
      style?.removeProperty('--bot-chat-turn-space');
    },

    assistantBotFocusTurn(turn) {
      if (lane.destroyed || this._appDestroyed) return;
      const next = Number(turn);
      botTurnJump = Number.isSafeInteger(next) && next > 0 ? next : null;
      botTurnScrollTop = null;
      this._assistantResetBotScrollPadding();
      if (botTurnJump === null) return;
      this._assistantStick = false;
      this._assistantPlaceBotTurn();
    },

    _assistantPlaceBotTurn() {
      const turn = botTurnJump;
      if (turn === null || (!this._assistantActivityLoaded && !this.assistantEvents.length)) return;
      const rows = this._assistantHistoryRows();
      const index = rows.findIndex(row => row.msg?.n === turn);
      if (index < 0) return;
      if (index < history.first) {
        this._assistantRequestEarlier(0);
        return;
      }
      const context = this._assistantContextToken();
      this._assistantRevealRow(index, () => {
        if (!this._assistantContextCurrent(context) || botTurnJump !== turn) return;
        const el = this._assistantScrollEl();
        const target = el?.querySelector('[data-bot-turn="' + turn + '"]');
        if (!target || !el.clientHeight) return;
        const top = el.scrollTop + target.getBoundingClientRect().top - el.getBoundingClientRect().top - 80;
        if (top < 0) {
          el.style.setProperty('--bot-chat-turn-before', Math.ceil(-top) + 'px');
        } else if (top > el.scrollHeight - el.clientHeight) {
          const transcript = el.querySelector('[data-assistant-transcript]');
          const padding = getComputedStyle(el);
          const end = transcript.offsetHeight + parseFloat(padding.paddingTop) + parseFloat(padding.paddingBottom);
          el.style.setProperty('--bot-chat-turn-space', Math.ceil(top + el.clientHeight - end) + 'px');
        }
        el.scrollTop = Math.max(0, top);
        botTurnScrollTop = el.scrollTop;
        botTurnJump = null;
      });
    },

    assistantBotOpenTurn(turn) {
      if (this.botsChatHighlight === turn) this.assistantBotFocusTurn(turn);
      else return this.botsOpen(botID, { chat: true, turn });
    },

    // --- lifecycle -------------------------------------------------------

    assistantMountBot(thread, profile, draft) {
      botName = profile.name || botID;
      this.assistantAgent = { enabled: true, agent: thread.agent || profile.agent };
      this.assistantOpen = true;
      this._assistantAdopt({ ...thread }, thread.messages || []);
      const prepared = this.botsChatContext;
      this._assistantPrepareBotDraft(prepared, thread.turns ? '' : draft);
      this.$watch?.('botsChatContext', context => {
        if (!lane.destroyed && context && assistantRaw(context) !== botPreparedDraft?.context) {
          this._assistantDraftRevision++;
          this._assistantPrepareBotDraft(context);
          this._assistantReconcileBotSubmissions();
          this._assistantScrollToEnd();
        }
      });
      this.$watch?.('botsChatHighlight', turn => this.assistantBotFocusTurn(turn));
      this._assistantWatchVisibility();
      this.$watch?.('_assistantChatUpdate', () => {
        if (!this.assistantChatVisible()) this._assistantLeaveReadView();
        else void this._loadAssistantActivity({ fresh: true });
      });
      this.assistantBotFocusTurn(this.botsChatHighlight);
      void this._assistantResume();
      this._assistantScrollToEnd(true);
    },

    // Fetch the assistant config and, when the pane was left open, the thread
    // it was left on. Called from the component's init.
    async initAssistant() {
      if (this._appDestroyed || lane.destroyed) return;
      if (this.isMobile && this.currentView !== 'assistant') this.assistantOpen = false;
      if (!presentationBound && this.$watch) {
        presentationBound = true;
        // Alpine can remove the outgoing composer's blur handler before teardown dispatches blur.
        this.$watch('isMobile', () => this.assistantCompositionReset());
        this._assistantWatchVisibility();
        if (this.assistantFloatingAvailable) this.$watch('assistantFloatingAvailable()', available => {
          if (!available) this.assistantFloatingEnd();
        });
      }
      const context = this._assistantContextToken();
      await this._assistantRefreshConfig();
      if (!this._assistantContextCurrent(context) || this.assistantViewIntent || this.assistantDraft) return;
      const last = assistantStored('kontora-assistant-thread', '');
      const threads = this.assistantLoadThreads({ join: true });
      if (last && (this.assistantEnabled() || last.startsWith('k'))) {
        // The thread list tells the closed launcher whether to poll for approvals.
        let summary;
        if (this._assistantBadgeOnly()) {
          await threads;
          if (!this._assistantContextCurrent(context) || this.assistantViewIntent || this.assistantDraft) return;
          summary = this.assistantThreads.find(thread => thread.id === last);
        }
        await this.assistantSelectThread(last, { quiet: true, summary });
      }
    },

    // Re-read GET /api/assistant. Called from init and again on every
    // config_reloaded, so a change to the assistant block reaches the pane
    // without a page reload. It touches nothing about the open thread — not
    // the cursor, not the poll — because a reload does not end a chat.
    async _assistantRefreshConfig() {
      const shared = !botID && this._backgroundRead?.('assistant');
      if (shared) return shared.then(() => {});
      const seq = ++configSeq;
      const current = () => seq === configSeq && !this._appDestroyed && !lane.destroyed;
      try {
        const res = await this._assistantFetch('/api/assistant', undefined, current);
        const agent = await res.json();
        if (!current()) return;
        this.assistantAgent = agent;
      } catch (e) {
        // Only the first fetch turns into the hint. A later one failing is a
        // blip in a pane that is already working, and replacing the composer
        // with the configure hint over it loses the draft in it.
        if (!current()) return;
        if (!this.assistantAgent) {
          this.assistantAgent = { enabled: false, hint: 'The daemon did not answer.' };
        }
      }
      this._assistantSeedAutonomy();
    },

    // The picker is sticky per browser, but a change to assistant.autonomy in
    // the file has to win, or the settings field would do nothing for anyone
    // who has already touched the switch. The seed is the config value this
    // browser last took: while it matches the file, the user's pick stands.
    _assistantSeedAutonomy() {
      const mode = this.assistantAgent && this.assistantAgent.autonomy;
      if (!mode) return;
      if (autonomySeed === mode) return;
      autonomySeed = mode;
      this.assistantFutureAutonomy = mode;
      assistantStore('kontora-assistant-autonomy-seed', mode);
      assistantStore('kontora-assistant-autonomy', mode);
      // An open chat owns the switch: the daemon holds a mode for that chat,
      // and moving the switch under it would send the next message at an
      // autonomy nobody chose. The seed still moves, so the next new chat
      // starts on the file's value.
      if (this.assistantThread) return;
      this.assistantAutonomy = mode;
    },

    assistantEnabled() {
      return !!(this.assistantAgent && this.assistantAgent.enabled);
    },

    toggleAssistant() {
      if (this.assistantFloatingAvailable?.() === false) return;
      if (this.assistantOpen) {
        if (this.assistantCollapseWindow) this.assistantCollapseWindow();
        else this.closeAssistant();
        return;
      }
      this.assistantOpenWindow();
    },

    assistantOpenWindow() {
      if (this.assistantOpen) return;
      this.assistantCompositionReset();
      this._assistantStick = true;
      this.assistantOpen = true;
      if (!this.uiBB) assistantStore('kontora-assistant-open', '1');
      this.assistantRecomputeContext();
      this.assistantLoadThreads({ join: true });
      if (!this.assistantActiveBot && (this.assistantEnabled() || this.companionThread())) this._assistantResume();
      this.assistantFocusChat?.();
    },

    _assistantContextToken() {
      return { epoch: lane.epoch, selection: this._assistantSelectionSeq, id: this.assistantThread?.id,
        owner: lane.owner, thread: assistantRaw(this.assistantThread) };
    },

    _assistantContextCurrent(context) {
      return !this._appDestroyed && !lane.destroyed && context.epoch === lane.epoch &&
        context.selection === this._assistantSelectionSeq && context.id === this.assistantThread?.id;
    },

    // Dismissal retires resources, but failed writes still own the retained thread state.
    _assistantRetainedContextCurrent(context) {
      return !this._appDestroyed && !lane.destroyed && context.owner === lane.owner &&
        context.thread === assistantRaw(this.assistantThread);
    },

    _assistantRetireActivity() {
      lane.epoch++;
      lane.again = false;
      earlier = null;
      badgeTag = '';
      this._assistantSelecting = false;
      this.companionBusy = false;
      const flight = lane.flight;
      lane.flight = null;
      if (flight) flight.controller.abort();
      this._stopAssistantPoll();
    },

    _assistantResume() {
      if (this._appDestroyed || lane.destroyed) return;
      if (this.assistantStreaming) this._startAssistantTick();
      return this._loadAssistantActivity({ fresh: true });
    },

    assistantDestroy() {
      lane.destroyed = true;
      if (visibilityListener) globalThis.document?.removeEventListener?.('visibilitychange', visibilityListener);
      this.closeAssistant({ persist: !botID && !this.isMobile && !this.uiBB });
      if (botID) this.ticketLookupCancel?.(mentionLane);
      lane.resolved.clear();
      history = { events: null, messages: null, rows: [], visible: null, start: -1 };
    },

    closeAssistant({ persist = !this.isMobile && !this.uiBB } = {}) {
      if (!botID) this.assistantFloatingEnd?.();
      this._assistantLeaveReadView();
      this._assistantSelectionSeq++;
      this._assistantRetireActivity();
      this.assistantOpen = false;
      this.assistantMenu = null;
      this.assistantAutonomyOpen = false;
      this.assistantCompositionReset();
      if (persist) assistantStore('kontora-assistant-open', '0');
      // The pane's flight is retired above; only a new read-only badge poll
      // survives dismissal. Destruction disables even that background owner.
      this._armAssistantPoll();
      this._stopAssistantTick();
      this._assistantCloseStream();
    },

    _assistantDefaultInbox() {
      if (this.companionSnapshot?.enabled && !this.mobileAssistantContext && !this.assistantThread && !this.assistantDraft && !this.assistantViewIntent) {
        this.assistantView = 'inbox';
      }
    },

    mobileAssistantEnter(ticket, traversing, focus = true) {
      if (this.sheet) this.closeSheet(false);
      this.mobileAssistantContext = ticket || null;
      this.assistantCompositionReset();
      this.assistantOpen = true;
      this._assistantStick = true;
      if (ticket) {
        // A ticket menu opens actionable Chat, not the observation-only chat.
        if (this.companionThread() && !traversing) {
          this._assistantEmptyThread();
          this.assistantViewIntent = 'thread';
        }
        this.assistantView = 'thread';
      } else this._assistantDefaultInbox();
      this.assistantRecomputeContext();
      this.assistantLoadThreads({ join: true });
      if (this.assistantEnabled() || this.companionThread()) this._assistantResume();
      if (!focus) return;
      const seq = this._navigationSeq;
      this.$nextTick(() => {
        if (seq === this._navigationSeq && this.isMobile && this.currentView === 'assistant' && !this.interactionOwner?.()) {
          // A fast tap can start text composition before the route finishes mounting.
          if (!globalThis.document?.activeElement?.closest?.('#assistant-page')) {
            this.$refs?.mobileAssistantTitle?.focus({ preventScroll: true });
          }
        }
      });
    },

    mobileAssistantLeave() {
      this.mobileAssistantContext = null;
      this.todayFollowupContext = null;
      if (this.assistantView === 'inbox' && !this.companionEnabled()) this.assistantView = 'thread';
      this.closeAssistant({ persist: false });
    },

    mobileAssistantBreakpointChanged() {
      if (this.isMobile) {
        if (this.currentView !== 'assistant' && this.assistantOpen) this.closeAssistant({ persist: false });
      } else if (this.currentView === 'assistant') {
        // A phone-only route must not strand a wide viewport without a board.
        void this.navigateDestination({ view: 'assistant', assistantTicket: this.mobileAssistantContext, replace: true });
      } else if (!this.uiBB && !this.assistantOpen && assistantStored('kontora-assistant-open', '0') === '1') {
        this.assistantOpen = true;
        this.assistantRecomputeContext();
        this.assistantLoadThreads({ join: true });
        this._assistantResume();
      }
    },

    mobileAssistantTicketContext() {
      const t = this.mobileAssistantContext;
      return t && (this.lifecycleResolve(t) || t);
    },

    // --- threads ---------------------------------------------------------

    async assistantLoadThreads({ join = false } = {}) {
      if (lane.destroyed) return;
      // A bot lane keeps its own copy, outside the app's startup reads.
      const shared = !botID && this._backgroundRead?.('threads', { join });
      if (shared) return shared.then(() => {});
      const seq = ++threadsSeq;
      const current = () => seq === threadsSeq && !lane.destroyed && !this._appDestroyed;
      try {
        const res = await this._assistantFetch(threadPath, undefined, current);
        const data = await res.json();
        if (!current()) return;
        this.assistantThreads = data?.threads || [];
        // Another client can start a turn while this launcher is idle.
        if (this._assistantBadgeOnly() && this.assistantThread && !this._assistantSelecting && !this.assistantStreaming &&
            this.assistantThreads.some(t => t.id === this.assistantThread.id && t.running)) {
          badgeTag = '';
          this.assistantThread.running = true;
          this._assistantSetStreaming(true);
          void this._loadAssistantActivity();
        }
      } catch { /* Keep the last usable badge count. */ }
    },

    assistantVisibleThreads() {
      return this.assistantThreads.filter(thread => thread.purpose !== 'companion' || this.companionEnabled());
    },

    assistantThreadVisible() {
      return !this.companionThread() || this.companionEnabled();
    },

    assistantShowHistory() {
      this._assistantLeaveReadView();
      this._assistantNoteScroll();
      this.assistantViewIntent = 'history';
      this._assistantSelectionSeq++;
      this._assistantRetireActivity();
      this.assistantView = 'history';
      this._assistantResume();
      return this.assistantLoadThreads();
    },

    assistantShowChat() {
      this.assistantViewIntent = 'thread';
      if (this._assistantSelecting || this.assistantView !== 'thread' || !this.assistantThread || !this.assistantThreadVisible()) {
        this._assistantSelectionSeq++;
        this._assistantRetireActivity();
      }
      if (!this.assistantThreadVisible()) {
        this._assistantEmptyThread();
      }
      this.assistantView = 'thread';
      this._assistantResume();
    },

    async assistantNewThread(autonomy = this.assistantFutureAutonomy) {
      if (!this.assistantEnabled() || lane.destroyed) return null;
      this.assistantViewIntent = 'thread';
      this._assistantSelectionSeq++;
      this._assistantRetireActivity();
      this._stopAssistantTick();
      this._assistantCloseStream();
      const context = this._assistantContextToken();
      const current = () => this._assistantContextCurrent(context);
      this.assistantError = null;
      try {
        const res = await this._assistantFetch(threadPath, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ autonomy }),
        }, current);
        const thread = await res.json();
        if (!current()) return null;
        this._assistantAdopt(thread, []);
        this.assistantEvents = [];
        this.assistantView = 'thread';
        this.assistantLoadThreads();
        return thread;
      } catch (e) {
        if (current()) {
          this.assistantError = String(e.message || e);
          if (this.assistantOpen) this._assistantResume();
        }
        return null;
      }
    },

    async assistantSelectThread(id, opts) {
      if (this._appDestroyed || lane.destroyed) return false;
      if (!opts?.quiet) this.assistantViewIntent = 'thread';
      lane.owner = {};
      this._assistantSelectionSeq++;
      this._assistantRetireActivity();
      this._assistantSelecting = true;
      this._stopAssistantTick();
      const context = this._assistantContextToken();
      const current = () => this._assistantContextCurrent(context);
      const quiet = !!(opts && opts.quiet);
      // Before the fetch: a frame in flight for the old thread must not paint
      // into the new one.
      this._assistantCloseStream();
      this._assistantClearPartial();
      try {
        let thread;
        if (opts?.summary) thread = { ...opts.summary };
        else {
          const res = await this._assistantFetch(threadPath + '/' + encodeURIComponent(id), undefined, current);
          thread = await res.json();
        }
        if (thread.purpose === 'companion') {
          if (quiet && this.mobileAssistantContext) {
            if (current()) this._assistantSelecting = false;
            return false;
          }
          if (!this.companionSnapshot) await this.companionRefresh({ join: true });
          if (!this.companionEnabled()) {
            if (current()) {
              this._assistantSelecting = false;
              this._assistantResume();
            }
            return false;
          }
        }
        if (!current()) return false;
        this._assistantSelecting = false;
        this._assistantAdopt(thread, thread.messages || []);
        this.assistantEvents = [];
        this._assistantResetWindow();
        this.assistantView = 'thread';
        if (quiet && !this.assistantChatVisible() && !this.assistantStreaming && !this.assistantGate) return true;
        const adopted = this._assistantContextToken();
        await this._assistantResume();
        if (!this._assistantContextCurrent(adopted)) return false;
        this._assistantScrollToEnd(true);
        return true;
      } catch (e) {
        // A thread the browser remembered but the daemon has dropped is not an
        // error worth showing: the pane simply opens empty.
        if (!current()) return false;
        if (!quiet) this.assistantError = String(e.message || e);
        this._assistantEmptyThread();
        return false;
      }
    },

    async assistantDeleteThread(id) {
      const context = this._assistantContextToken();
      const current = () => this._assistantContextCurrent(context);
      try {
        await this._assistantFetch(threadPath + '/' + encodeURIComponent(id), { method: 'DELETE' }, current);
      } catch (e) {
        if (current()) this.assistantError = String(e.message || e);
        return;
      }
      if (!current()) return;
      if (this.assistantThread && this.assistantThread.id === id) {
        this._assistantSelectionSeq++;
        this._assistantRetireActivity();
        this._assistantEmptyThread();
      }
      this.assistantLoadThreads();
    },

    _assistantResetWindow() {
      this.assistantWindow = ASSISTANT_WINDOW;
      this._assistantOffset = 0;
      this._assistantPriorTime = null;
      this._assistantCursor = 0;
      this._assistantETag = '';
      this._assistantActivityLoaded = false;
    },

    // Transcript resets must preserve drafts and send/selection errors.
    _assistantEmptyThread() {
      lane.owner = {};
      this._assistantRetireActivity();
      this._assistantSetStreaming(false);
      this._assistantClearPartial();
      this.assistantThread = null;
      this._assistantSyncSending();
      this.assistantMessages = [];
      this.assistantEvents = [];
      this._assistantRuns = [];
      this._assistantLeaveReadView();
      this.assistantGate = null;
      this.assistantExpanded = Object.create(null);
      this._assistantResetWindow();
      this._assistantStick = true;
      this._assistantResetReadRecovery();
      lane.resolved.clear();
      history = { events: null, messages: null, rows: [], visible: null, start: -1 };
      if (!botID) assistantStore('kontora-assistant-thread', '');
    },

    _assistantAdopt(thread, messages) {
      // A successful explicit selection/admission can establish a new read
      // owner even for the same ID (for example after authenticating again).
      this._assistantResetReadRecovery();
      if (thread?.id !== this.assistantThread?.id) {
        this._assistantLeaveReadView();
        this._assistantRuns = [];
        if (botID) {
          this._assistantBotNextAutonomy = null;
          botRetry = botPreparedDraft = null;
          botAdmissions = {};
        }
        this._assistantRetireActivity();
        partialSettled = false;
        this._assistantSetStreaming(false);
        this._assistantClearPartial();
        this._assistantResetWindow();
        this._assistantStick = true;
        this.assistantExpanded = Object.create(null);
        this.assistantGate = null;
        lane.resolved.clear();
      }
      this.assistantThread = thread;
      this._assistantSyncSending();
      this.assistantMessages = messages || [];
      this._assistantSetStreaming(!!(thread && thread.running));
      if (thread && thread.autonomy && thread.purpose !== 'companion') this.assistantAutonomy = thread.autonomy;
      if (!botID && thread?.id) assistantStore('kontora-assistant-thread', thread.id);
    },

    // --- page context ----------------------------------------------------

    // The mixins that describe what the user is looking at, in the order their
    // lines are sent. Each returns an array of lines or null; a name with no
    // method behind it is skipped, and ui_mixins.test.mjs fails the build when
    // one goes missing, because a renamed hook would otherwise go quiet.
    _assistantContextHooks: ['todayPageContext', 'detailPageContext', 'boardPageContext', 'statsPageContext', 'settingsPageContext'],

    // Collected fresh for every message, so the agent is told the page as of
    // that message rather than the one the chat opened on.
    _assistantPageContext() {
      if (botID) return ''; // The server supplies the profile and recorded run context.
      const lines = [];
      for (const name of this._assistantContextHooks) {
        if (typeof this[name] !== 'function') continue;
        // A hook that throws costs its own lines, not the message: the user
        // pressed send, and a broken description of one view must not stop it.
        let got = null;
        try { got = this[name](); } catch (e) { continue; }
        if (!got) continue;
        for (const line of got) {
          if (line) lines.push(String(line));
        }
      }
      // The API rejects anything longer, and the tail is the least specific.
      // Measured in bytes, because the handler caps len(req.Context): counting
      // UTF-16 units would let non-ASCII text through and cost the message a 400.
      const encoder = new TextEncoder();
      let out = lines.join('\n');
      while (encoder.encode(out).length > ASSISTANT_CONTEXT_MAX && lines.length) {
        lines.pop();
        out = lines.join('\n');
      }
      return out;
    },

    // --- sending ---------------------------------------------------------

    _assistantClearSubmittedDraft(raw, revision) {
      if (this._assistantDraftRevision !== revision || this.assistantDraft !== raw) return;
      this.assistantDraft = '';
      this._assistantDraftRevision++;
      this.assistantMenu = null;
    },

    _assistantPrepareBotDraft(prepared, fallback) {
      this.assistantDraft = prepared?.text ?? fallback ?? '';
      this.assistantMenu = null;
      botPreparedDraft = {
        context: assistantRaw(prepared) || null,
        id: prepared?.submission_id,
        raw: this.assistantDraft,
        revision: this._assistantDraftRevision,
      };
    },

    assistantBotSavedAnswer() {
      return !!this.botsChatContext?.question;
    },

    _assistantClearBotContext(prepared) {
      if (prepared && assistantRaw(this.botsChatContext) === prepared) this.botsChatContext = null;
      if (prepared && botPreparedDraft?.context === prepared) botPreparedDraft = null;
    },

    assistantBotRemoveContext() {
      if (this.assistantSending) return;
      this._assistantClearBotContext(assistantRaw(this.botsChatContext));
      this._assistantDraftRevision++;
      this.$nextTick(() => document.getElementById(this.assistantComposerID('input'))?.focus());
    },

    _assistantReconcileBotSubmissions(submissions) {
      if (submissions) {
        botAdmissions = submissions;
        if (this.assistantThread) {
          const turns = Object.values(submissions).reduce((max, turn) => Math.max(max, turn), this.assistantThread.turns || 0);
          if (turns > (this.assistantThread.turns || 0)) this.assistantThread.turns = turns;
        }
      }
      const accepted = id => id && Object.hasOwn(botAdmissions, id);
      let refresh = false;
      if (accepted(botPreparedDraft?.id)) {
        const { raw, revision, context } = botPreparedDraft;
        this._assistantClearSubmittedDraft(raw, revision);
        this._assistantClearBotContext(context);
        refresh = true;
      }
      if (botRetry?.threadID === this.assistantThread?.id && accepted(botRetry?.id)) {
        const { id, raw, revision, context, pending, error } = botRetry;
        this._assistantClearSubmittedDraft(raw, revision);
        this._assistantClearBotContext(context);
        if (this.assistantError === error) this.assistantError = null;
        const turn = botAdmissions[id];
        if (turn > (this.assistantMessages.at(-1)?.n || 0)) {
          this.assistantMessages = this.assistantMessages.concat({ ...pending, n: turn });
        }
        botRetry = null;
        refresh = true;
      }
      if (refresh) void this.botsRefreshActivity?.();
      return refresh;
    },

    _assistantSyncSending() {
      this.assistantSending = [...lane.sends].some(send => send.id
        ? send.id === this.assistantThread?.id : send.owner === lane.owner);
    },

    _assistantStartSend() {
      const send = { id: this.assistantThread?.id, owner: lane.owner };
      lane.sends.add(send);
      this._assistantSyncSending();
      return send;
    },

    _assistantFinishSend(send) {
      lane.sends.delete(send);
      this._assistantSyncSending();
    },

    assistantSecondaryContext() {
      return !botID && this.isSecondary(this.currentView === 'assistant' ? this.mobileAssistantContext : this.selectedTicket);
    },

    async sendAssistantMessage() {
      if (this.assistantSending) return;
      const mobilePage = this.currentView === 'assistant';
      if (this.assistantSecondaryContext() && !(mobilePage && this.companionThread())) {
        this.assistantError = 'The assistant is unavailable for secondary tickets. Claim the ticket into primary first.';
        return;
      }
      const raw = this.assistantDraft || '';
      const revision = this._assistantDraftRevision;
      const text = raw.trim();
      if (this.companionThread()) return this.companionSend('followup', text, []);
      if (!text || !this.assistantEnabled() || this.assistantStreaming) return;
      // Identical retyping is a newer draft; text equality cannot authorize clearing.
      const autonomy = this.assistantEffectiveAutonomy();
      const payload = { text, autonomy };
      const prepared = botID ? assistantRaw(this.botsChatContext) || null : null;
      const runContext = botMessageContext(prepared?.context);
      if (!botID) payload.context = this._assistantPageContext();
      else if (runContext) {
        payload.context = { automation_id: runContext.automation_id, run: runContext.run };
        if (prepared.question) payload.question = prepared.question;
      }
      const sending = this._assistantStartSend();
      try {
        let thread = this.assistantThread;
        if (!thread) {
          if (botID) return;
          thread = await this.assistantNewThread(autonomy);
          if (!thread) return;
          sending.id = thread.id;
        }
        if (botID) {
          // Reuse the ID only for the same unchanged draft. Retyping even
          // identical text is a new intent, not a transport retry.
          const retry = botRetry?.threadID === thread.id && botRetry.revision === revision && botRetry.raw === raw && botRetry.context === prepared;
          const preparedID = botPreparedDraft?.context === prepared && botPreparedDraft.revision === revision ? botPreparedDraft.id : null;
          payload.submission_id = retry ? botRetry.id : preparedID ||
            crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
          botRetry = null;
          botTurnJump = botTurnScrollTop = null;
          this._assistantResetBotScrollPadding();
          this._assistantStick = true;
        }
        this._assistantClearSubmittedDraft(raw, revision);
        this.assistantNewDivider = null;
        this._assistantStick = true;
        this.assistantError = null;
        // A restored summary can accept a send before its first activity read.
        const number = botID ? this.assistantBotTurnCount() : Math.max(thread.turns || 0, this.assistantMessages.length);
        const pending = { n: number + 1, text, at: new Date().toISOString() };
        if (botID) {
          pending.submissionID = payload.submission_id;
          if (runContext) pending.context = botMessageContext({ ...runContext, question: prepared.question });
        }
        this.assistantMessages = this.assistantMessages.concat([pending]);
        partialSettled = false;
        this._assistantResetReadRecovery();
        this._assistantSetStreaming(true, Date.now());
        this._assistantScrollToEnd(true);
        const context = this._assistantContextToken();
        const current = () => this._assistantContextCurrent(context);
        try {
          await this._assistantFetch(chatPath(thread.id) + '/messages', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload),
          }, current);
        } catch (e) {
          if (!this._assistantRetainedContextCurrent(context)) return;
          this._assistantSetStreaming(!!this.assistantThread?.running);
          this.assistantError = String(e.message || e);
          if (botID) {
            this.assistantMessages = this.assistantMessages.filter(message => message.submissionID !== payload.submission_id);
            if (this._assistantDraftRevision === revision + 1 && !this.assistantDraft) this.assistantDraft = raw;
            // A lost response can mean admission already happened. Reconcile
            // by ID; if the operator retries before the read, reuse that ID.
            botRetry = { id: payload.submission_id, threadID: thread.id, raw, revision: revision + 1,
              context: prepared, pending, error: this.assistantError };
            this._assistantReconcileBotSubmissions();
            void this._loadAssistantActivity({ fresh: true });
          }
          this._armAssistantPoll();
          return;
        }
        if (botID && this._assistantRetainedContextCurrent(context)) {
          this._assistantClearBotContext(prepared);
          void this.botsRefreshActivity?.();
        }
        // A hidden badge may already have observed the pre-write idle state.
        if (current() || (!this.assistantOpen && this._assistantRetainedContextCurrent(context))) {
          await this._loadAssistantActivity({ fresh: true });
        }
      } finally {
        this._assistantFinishSend(sending);
      }
    },

    async stopAssistantTurn() {
      if (!this.assistantThread) return;
      this.assistantError = null;
      const context = this._assistantContextToken();
      const current = () => this._assistantContextCurrent(context);
      try {
        await this._assistantFetch(chatPath(context.id) + '/stop', { method: 'POST' }, current);
        if (current() || (!this.assistantOpen && this._assistantRetainedContextCurrent(context))) {
          await this._loadAssistantActivity({ fresh: true });
        }
      } catch (e) {
        if (current()) this.assistantError = String(e.message || e);
      }
    },

    // --- autonomy --------------------------------------------------------

    assistantAutonomies() {
      return [
        { key: 'read', label: 'read only', hint: 'answers questions, changes nothing' },
        { key: 'ask', label: 'ask first', hint: 'holds every change for your approval' },
        { key: 'auto', label: 'auto', hint: 'runs known reads and writes; asks for deletes and unclassified calls' },
      ];
    },

    setAssistantAutonomy(mode) {
      if (this.companionThread()) return;
      if (botID) this._assistantBotNextAutonomy = mode;
      else this.assistantAutonomy = mode;
      this.assistantFutureAutonomy = mode;
      this.assistantAutonomyOpen = false;
      if (!botID) assistantStore('kontora-assistant-autonomy', mode);
    },

    assistantEffectiveAutonomy() {
      return this.assistantThread ? this._assistantBotNextAutonomy || this.assistantAutonomy : this.assistantFutureAutonomy;
    },

    assistantAutonomyLabel() {
      const mode = this.assistantEffectiveAutonomy();
      const row = this.assistantAutonomies().find((a) => a.key === mode);
      return row ? row.label : mode;
    },

    mobileAssistantComposerHint() {
      if (this.companionThread()) return 'Observation only';
      const mode = this.assistantEffectiveAutonomy();
      const hint = mode === 'read' ? 'Read only' : mode === 'auto' ? 'Can make changes' : 'Asks before changes';
      return hint + ' · type / or @';
    },

    // --- approval --------------------------------------------------------

    mobileAssistantProposal() {
      const { tool, arg } = this.assistantGate || {};
      const move = tool === 'move_ticket' ? arg?.match(/^([\w.-]+)\s*→\s*([a-z_]+)$/) :
        tool?.toLowerCase() === 'bash' ? arg?.match(/^kontora move ([\w][\w.-]*) ([a-z_]+)$/) : null;
      if (move && (move[2] === 'todo' || this.columns.some(col => col.statuses.includes(move[2])))) {
        const status = this.mobileTicketStatus({ status: move[2] });
        return { ticket: move[1], status };
      }
      // An arbitrary argument is not a status change. Show it unabridged.
      return { text: arg || tool || '' };
    },

    assistantApprovalLabel() {
      switch (this.assistantGate?.kind) {
        case 'delete': return 'delete';
        case 'write': return 'change';
        default: return 'unclassified call';
      }
    },

    async resolveAssistantGate(approve) {
      const gate = this.assistantGate;
      if (!gate) return;
      // Cleared first: the card must not stay on screen while the request is in
      // flight, or a second click sends a second answer for the same call.
      this.assistantGate = null;
      this.assistantError = null;
      const context = this._assistantContextToken();
      const resolution = { gate, context };
      lane.resolved.set(gate.id, resolution);
      const current = () => this._assistantContextCurrent(context);
      try {
        await this._assistantFetch('/api/assistant/gate/' + encodeURIComponent(gate.id), {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ decision: approve ? 'approve' : 'skip' }),
        }, current);
      } catch (e) {
        if (lane.resolved.get(gate.id) !== resolution) return;
        lane.resolved.delete(gate.id);
        if (!this.assistantGate && this._assistantRetainedContextCurrent(resolution.context)) {
          this.assistantGate = resolution.gate;
        }
        if (!this._assistantRetainedContextCurrent(context)) return;
        this.assistantError = String(e.message || e);
        this._armAssistantPoll();
        return;
      }
      delete resolution.gate;
      delete resolution.context;
      if (current() || (!this.assistantOpen && this._assistantRetainedContextCurrent(context))) {
        await this._loadAssistantActivity({ fresh: true });
      }
    },

    // --- the poll --------------------------------------------------------

    _assistantResetReadRecovery() {
      this.assistantReadError = '';
      this.assistantReadRetries = 0;
      this.assistantReadRetryable = true;
    },

    assistantRetryActivity() {
      if (!this.assistantReadRetryable) return Promise.resolve();
      this._assistantResetReadRecovery();
      return this._loadAssistantActivity({ fresh: true });
    },

    _loadAssistantActivity(options) {
      if (!this.assistantThread || this._appDestroyed || lane.destroyed) return Promise.resolve();
      if (this.assistantReadError && (!this.assistantReadRetryable || this.assistantReadRetries > ASSISTANT_STREAM_BACKOFF.length || this._assistantPoll !== null)) return Promise.resolve();
      const badge = this._assistantBadgeOnly();
      if (lane.flight?.badge && !badge) {
        // Opening the chat must not wait on a status-only response or its retry.
        lane.flight.controller.abort();
        lane.flight = null;
        lane.again = false;
      }
      if (lane.flight) {
        if (options?.fresh) lane.again = true;
        return lane.flight.promise;
      }
      this._stopAssistantPoll();
      // There is no cross-source ordering in the SSE schema. Flush already
      // accepted tokens, then retire that writer until all reads have decoded.
      this._assistantFlushFrame();
      this._assistantCloseStream({ keepTries: true });
      const context = this._assistantContextToken();
      const page = badge ? null : earlier;
      let query = 'after=' + this._assistantCursor;
      if (badge) query = 'limit=0&after=0';
      else if (page) {
        // A live read ahead of this click may have appended more events.
        const total = this._assistantOffset + this.assistantEvents.length;
        query = 'limit=' + Math.max(ASSISTANT_WINDOW, total - page.start) + '&after=0';
      } else if (!this._assistantActivityLoaded && !this._assistantCursor) {
        query = 'limit=' + ASSISTANT_WINDOW + '&after=0';
      }
      const flight = { controller: new AbortController(), promise: null, badge };
      lane.flight = flight;
      const current = () => lane.flight === flight && this._assistantContextCurrent(context);
      flight.promise = (async () => {
        try {
          const headers = {};
          // The validator describes the whole chat, not which events we have.
          // A wider window needs its own body even on an unchanged tape.
          const tag = badge ? badgeTag : !page && this._assistantETag;
          if (tag) headers['If-None-Match'] = tag;
          const res = await this._assistantFetch(
            chatPath(context.id) + '/activity?' + query,
            { headers, signal: flight.controller.signal }, current,
          );
          if (!current()) return;
          if (res.status === 304) {
            if (page) throw new Error('The daemon did not return earlier messages.');
            this._assistantResetReadRecovery();
            return;
          }
          const data = await res.json();
          if (!current()) return;
          const etag = res.headers?.get?.('ETag') || '';
          if (badge) {
            this._assistantMergeStatus(data);
            badgeTag = etag;
          } else {
            if (page) {
              if (!Array.isArray(data?.tape?.events)) throw new Error('The daemon did not return earlier messages.');
              earlier = null;
            }
            this._mergeAssistantActivity(data, page);
            this._assistantETag = etag;
            badgeTag = '';
          }
          this._assistantResetReadRecovery();
        } catch (e) {
          if (!current()) return;
          // Transcript failures retain the last good tape without replacing mutation feedback.
          this.assistantReadError = String(e.message || e);
          this.assistantReadRetryable = e.name !== 'AbortError' && ![401, 403, 404, 410].includes(e.status);
          this.assistantReadRetries++;
          lane.again = false;
        } finally {
          if (current()) {
            lane.flight = null;
            if (lane.again) {
              lane.again = false;
              await this._loadAssistantActivity();
            } else {
              if (this.assistantStreaming && this.assistantReadRetryable) this._assistantOpenStream();
              this._armAssistantPoll();
            }
          }
        }
      })();
      return flight.promise;
    },

    _assistantMergeStatus(data) {
      this._assistantSetStreaming(!!data.running);
      if (this.assistantThread && this.assistantThread.running !== !!data.running) {
        this.assistantThread.running = !!data.running;
        const summary = !botID && this.assistantThreads.find(t => t.id === this.assistantThread.id);
        if (summary) summary.running = !!data.running;
      }
      // A hidden gate can share an accepted validator. A 304 cannot restore it after a failed decision.
      for (const [id, resolution] of lane.resolved) {
        if (Object.hasOwn(resolution, 'gate')) {
          resolution.gate = data.gate?.id === id ? data.gate : null;
          resolution.context = this._assistantContextToken();
        }
      }
      this.assistantGate = data.gate && !lane.resolved.has(data.gate.id) ? data.gate : null;
    },

    // Splice at the daemon's absolute cursor. It can rewind past a late tool
    // result, including one before the first event in the local window.
    _mergeAssistantActivity(data, page) {
      const loaded = this._assistantActivityLoaded;
      const botFinished = botID && this.assistantStreaming && !data.running;
      if (!botID) this._assistantNoteScroll();
      const previousCount = loaded && !this._assistantStick ? this._assistantOffset + this._assistantHistoryRows().length : 0;
      const events = data.tape?.events || [];
      const offset = data.offset || 0;
      const previous = assistantRaw(this.assistantEvents);
      const local = offset - this._assistantOffset;
      if (page || local < 0 || (!loaded && !previous.length)) {
        this._assistantOffset = offset;
        this._assistantPriorTime = assistantMs(data.prior_time);
        this.assistantEvents = events;
      } else {
        if (local > previous.length) throw new Error('The chat transcript has a gap.');
        // Partial-only responses can repeat the unchanged, unstable tool suffix.
        const unchanged = local + events.length === previous.length &&
          events.every((event, i) => assistantEqual(event, previous[local + i]));
        if (!unchanged) this.assistantEvents = previous.slice(0, local).concat(events);
      }
      if (Array.isArray(data.runs) && !assistantEqual(this._assistantRuns, data.runs)) this._assistantRuns = data.runs;
      this._assistantCursor = this._assistantOffset + stableTapeCount(assistantRaw(this.assistantEvents));
      // After the splice, so the swap is one paint. Before the setter, which
      // stops the caret once the turn is over.
      this._assistantAdoptPartial(data);
      this._assistantMergeStatus(data);
      const botAcknowledged = botID && this._assistantReconcileBotSubmissions(data.submissions);
      if (data.messages || (botID && data.submissions)) this.assistantMessages = this._assistantMergeMessages(data.messages || []);
      if (data.autonomy && !this.companionThread()) this.assistantAutonomy = data.autonomy;
      if (this.assistantThread && Object.hasOwn(data, 'evidence')) this.assistantThread.evidence = data.evidence;
      if (loaded && !this._assistantStick) {
        this.assistantWindow += Math.max(0, this._assistantOffset + this._assistantHistoryRows().length - previousCount);
      }
      this._assistantActivityLoaded = true;
      if (page?.reveal) this._assistantGrowWindow();
      if (botID) this._assistantPlaceBotTurn();
      this._assistantReadActivity(data);
      if (botFinished) void this.botsRefreshActivity?.();
      const botShouldStick = !!botID && !this.assistantNewDivider && botTurnJump === null && botTurnScrollTop === null &&
        (!loaded || botFinished || botAcknowledged);
      if (botShouldStick) this._assistantStick = true;
      this._assistantScrollToEnd(botShouldStick);
    },

    // The daemon only records a turn once the agent has exited, so from turn 2
    // on its list is one message short for the whole turn. The message just sent
    // is kept until the recorded list catches up with it.
    _assistantMergeMessages(recorded) {
      const highest = recorded.length ? recorded[recorded.length - 1].n : 0;
      const messages = botID ? this.assistantMessages.map(m => {
        const id = m.submissionID;
        return id && Object.hasOwn(botAdmissions, id) ? { ...m, n: botAdmissions[id] } : m;
      }) : this.assistantMessages;
      const pending = messages.filter(m => m.n > highest);
      const merged = recorded.concat(pending);
      const previous = this.assistantMessages;
      if (merged.length === previous.length && merged.every((m, i) =>
        m.n === previous[i].n && m.text === previous[i].text && m.at === previous[i].at &&
        m.error === previous[i].error && m.submissionID === previous[i].submissionID &&
        (!botID || assistantEqual(m.context, previous[i].context)))) return previous;
      return merged;
    },

    _assistantAdoptPartial(data) {
      const text = data?.partial || '';
      const tool = data?.partial_tool || '';
      partialSettled = !text && !tool;
      if (partialSettled) {
        this._assistantClearPartial();
        return;
      }
      // The stream is closed for the whole read. This snapshot is authoritative,
      // including shorter text at a generation reused by a different turn.
      assistantStream.buf = '';
      this.assistantPartialGen = data?.partial_gen || 0;
      this.assistantPartial = text;
      this.assistantPartialTool = tool;
      this.assistantPartialTyping = !partialSettled;
    },

    _assistantClearPartial() {
      assistantStream.buf = '';
      this.assistantPartial = '';
      this.assistantPartialGen = 0;
      this.assistantPartialTool = '';
      this.assistantPartialTyping = false;
    },

    // --- the stream ------------------------------------------------------

    // The same text the poll carries, at ten frames a second. The poll stays
    // the source of truth: a stream that never opens costs only granularity.
    _assistantOpenStream() {
      if (typeof EventSource !== 'function') return;
      const thread = this.assistantThread;
      if (this._appDestroyed || !thread || !this.assistantOpen || lane.destroyed || lane.flight || partialSettled || !this.assistantReadRetryable) return;
      if (this._assistantBadgeOnly()) return;
      if (assistantStream.es && assistantStream.threadID === thread.id) return;
      if (assistantStream.exhausted || assistantStream.retry !== null) return;
      const wait = assistantStream.retryAt - Date.now();
      if (wait > 0) {
        const context = this._assistantContextToken();
        assistantStream.retry = setTimeout(() => {
          assistantStream.retry = null;
          assistantStream.retryAt = 0;
          if (this._assistantContextCurrent(context)) this._assistantOpenStream();
        }, wait);
        return;
      }
      this._assistantCloseStream({ keepTries: true });

      const seq = ++assistantStream.seq;
      const self = this;
      let es;
      try {
        es = new EventSource(chatPath(thread.id) + '/stream');
      } catch (e) {
        return;
      }
      assistantStream.es = es;
      assistantStream.threadID = thread.id;
      assistantStream.gen = this.assistantPartialGen;

      const guard = (fn) => (ev) => {
        if (seq !== assistantStream.seq) return;
        let data = {};
        if (ev && ev.data) { try { data = JSON.parse(ev.data); } catch (e) { return; } }
        fn(data);
      };

      es.addEventListener('reset', guard(function (d) {
        assistantStream.tries = 0;
        partialSettled = false;
        assistantStream.gen = d.gen || 0;
        assistantStream.buf = '';
        self.assistantPartialGen = assistantStream.gen;
        self.assistantPartial = d.text || '';
        self.assistantPartialTool = d.tool || '';
        self.assistantPartialTyping = !!(d.text || d.tool);
        self._assistantScrollToEnd();
      }));

      es.addEventListener('delta', guard(function (d) {
        assistantStream.tries = 0;
        if ((d.gen || 0) !== assistantStream.gen) return;
        assistantStream.buf += d.text || '';
        self._assistantQueueFrame(seq);
      }));

      es.addEventListener('tool', guard(function (d) {
        if ((d.gen || 0) !== assistantStream.gen) return;
        self.assistantPartialTool = d.name || '';
      }));

      es.addEventListener('end', guard(function () {
        self._assistantFlushFrame(seq);
        self.assistantPartialTyping = false;
      }));

      es.addEventListener('done', guard(function () {
        self._assistantFlushFrame(seq);
        self.assistantPartialTyping = false;
        partialSettled = true;
        // Bumps the sequence, so the error the EOF fires finds a stale one and
        // does not reconnect into a turn that is over.
        self._assistantCloseStream();
      }));

      es.onerror = function () {
        // Close first, unconditionally: a clean EOF also fires error, and the
        // browser reconnects on its own while we are still deciding.
        es.close();
        if (assistantStream.es === es) assistantStream.es = null;
        if (seq !== assistantStream.seq) return;
        if (!self.assistantOpen || !self.assistantStreaming) return;
        const wait = ASSISTANT_STREAM_BACKOFF[assistantStream.tries];
        if (wait === undefined) {
          assistantStream.exhausted = true;
          return;
        }
        assistantStream.tries++;
        assistantStream.retryAt = Date.now() + wait;
        assistantStream.retry = setTimeout(function () {
          if (seq !== assistantStream.seq) return;
          assistantStream.retry = null;
          assistantStream.retryAt = 0;
          if (!self.assistantOpen || !self.assistantStreaming) return;
          self._assistantOpenStream();
        }, wait);
      };
    },

    // One paint per burst of tokens, and no geometry read in it:
    // _assistantScrollToEnd only consults the latch.
    _assistantQueueFrame(seq) {
      if (assistantStream.queued) return;
      assistantStream.queued = true;
      const self = this;
      assistantStream.raf = requestAnimationFrame(function () {
        if (seq !== assistantStream.seq) return;
        assistantStream.queued = false;
        self._assistantFlushFrame(seq);
      });
    },

    // A no-op when nothing is buffered, so end and done can call it without
    // cancelling the frame already queued.
    _assistantFlushFrame(seq) {
      if (seq !== undefined && seq !== assistantStream.seq) return;
      if (!assistantStream.buf) return;
      this.assistantPartial += assistantStream.buf;
      assistantStream.buf = '';
      this.assistantPartialTyping = true;
      this._assistantScrollToEnd();
    },

    // opts.keepTries is for a reconnect, which must not reset its own counter.
    _assistantCloseStream(opts) {
      if (assistantStream.retry !== null) {
        clearTimeout(assistantStream.retry);
        assistantStream.retry = null;
      }
      if (assistantStream.queued) {
        cancelAnimationFrame(assistantStream.raf);
        assistantStream.queued = false;
      }
      assistantStream.raf = null;
      assistantStream.buf = '';
      if (assistantStream.es) {
        assistantStream.es.close();
        assistantStream.es = null;
      }
      assistantStream.threadID = '';
      // Preserving retry limits must still retire every callback from the old stream.
      assistantStream.seq++;
      if (!(opts && opts.keepTries)) {
        assistantStream.tries = 0;
        assistantStream.gen = 0;
        assistantStream.retryAt = 0;
        assistantStream.exhausted = false;
      }
    },

    // Closed panes still need approval and completion updates for the launch badge.
    // Chain timeouts so a slow daemon cannot accumulate status requests.
    _armAssistantPoll(delay) {
      this._stopAssistantPoll();
      if (this._appDestroyed || !this.assistantThread || lane.destroyed) return;
      if (this._assistantBadgeOnly() && !this.assistantStreaming && !this.assistantGate && delay === undefined) return;
      if (lane.flight) {
        if (delay === undefined) return;
        // An explicitly scheduled refresh supersedes an older snapshot. Normal
        // activity notifications coalesce through _loadAssistantActivity instead.
        const flight = lane.flight;
        lane.flight = null;
        lane.again = false;
        flight.controller.abort();
      }
      if (this.assistantReadError) {
        if (!this.assistantReadRetryable || this.assistantReadRetries > ASSISTANT_STREAM_BACKOFF.length) return;
        delay = ASSISTANT_STREAM_BACKOFF[this.assistantReadRetries - 1];
      }
      if (!this.assistantStreaming && !this.assistantGate && delay === undefined) return;
      const self = this;
      const context = this._assistantContextToken();
      const poll = setTimeout(function () {
        if (self._assistantPoll !== poll) return;
        self._assistantPoll = null;
        if (!self._assistantContextCurrent(context)) return;
        self._loadAssistantActivity();
      }, delay === undefined ? ASSISTANT_POLL_MS : delay);
      this._assistantPoll = poll;
    },

    _stopAssistantPoll() {
      if (this._assistantPoll !== null) {
        clearTimeout(this._assistantPoll);
        this._assistantPoll = null;
      }
    },

    // --- the thread ------------------------------------------------------

    // The thread is two ordered streams: the messages the daemon recorded, and
    // the tape the agent wrote. They are interleaved on the clock, so a message
    // sits above the events its own turn produced rather than every message
    // stacking at the top of the pane. A turn's StartedAt precedes everything
    // its agent then writes, which is what makes the comparison hold.
    //
    // A tape with no readable timestamps keeps the messages ahead of the
    // events: nothing orders them, and dropping the first message to the bottom
    // would be the worse guess.
    _assistantHistoryRows() {
      const events = assistantRaw(this.assistantEvents);
      const messages = assistantRaw(this.assistantMessages);
      const rawRuns = assistantRaw(this._assistantRuns);
      const offset = this._assistantOffset, prior = this._assistantPriorTime;
      if (history.events === events && history.messages === messages && history.runs === rawRuns &&
          history.offset === offset && history.prior === prior) return history.rows;
      const rows = [], previous = history.rows, shift = offset - (history.offset || 0);
      history = { events, messages, runs: rawRuns, offset, prior, rows, first: 0, visible: null, start: -1, pages: history.pages };
      // Alpine refreshes every binding when a keyed row gets a new object.
      // A poll can repeat unchanged messages and tools beside a late result.
      const append = row => {
        const old = previous[rows.length + shift];
        rows.push(old?.key === row.key && assistantEqual(old, row) ? old : row);
      };
      let day = null, turn = null;
      const message = (m, i) => {
        const row = { key: 'm' + m.n + '-' + i, msg: m };
        if (botID) {
          turn = m.n;
          const time = assistantMs(m.at);
          const next = time === null ? null : new Date(time).toDateString();
          if (next && next !== day) row.day = day = next;
          row.context = botMessageContext(m.context);
        }
        return row;
      };
      const event = (e, i) => ({ key: 'e' + (offset + i), index: offset + i, event: e, ...(botID && { turn }) });
      const runs = [...rawRuns].sort((a, b) => assistantMs(a.at) - assistantMs(b.at));
      let mi = 0, ri = 0;
      const insert = (at, all = false) => {
        while (mi < messages.length || ri < runs.length) {
          const started = assistantMs(messages[mi]?.at);
          const completed = assistantMs(runs[ri]?.at);
          if (ri < runs.length && (mi === messages.length || (completed !== null && started !== null && completed <= started))) {
            if (!all && (completed === null || completed > at)) break;
            const run = runs[ri++];
            const next = completed === null ? null : new Date(completed).toDateString();
            const row = { key: 'r' + run.automation_id + ':' + run.n, run };
            if (next && next !== day) row.day = day = next;
            append(row);
          } else {
            if (!all && (started === null || started > at)) break;
            append(message(messages[mi], mi));
            mi++;
          }
        }
      };

      if (prior === null && !events.some((e) => assistantMs(e.time) !== null)) {
        insert(null, true);
        if (offset) history.first = rows.length;
        if (messages.length > 1) turn = null;
        for (let i = 0; i < events.length; i++) append(event(events[i], i));
        return rows;
      }

      // Keep older messages and run cards for turn context and jumps, but do
      // not show them next to the window until the intervening events arrive.
      if (prior !== null) {
        insert(prior);
        history.first = rows.length;
      }
      // An event carrying no time of its own is grouped with the one before it.
      let at = prior;
      for (let i = 0; i < events.length; i++) {
        const t = assistantMs(events[i].time);
        if (t !== null) at = t;
        if (at !== null) insert(at);
        append(event(events[i], i));
      }
      insert(null, true);
      return rows;
    },

    assistantThreadRows() {
      const rows = this._assistantHistoryRows();
      const start = Math.max(history.first, rows.length - this.assistantWindow);
      if (history.start !== start || !history.visible) {
        history.start = start;
        history.visible = rows.slice(start);
      }
      return history.visible;
    },

    assistantThreadPages() {
      const rows = this._assistantHistoryRows();
      const start = Math.max(history.first, rows.length - this.assistantWindow);
      const virtual = rows.length - start > ASSISTANT_WINDOW;
      const groupTools = !botID && this.isMobile;
      const pages = new Map();
      // Load earlier must not move existing rows into different Alpine scopes.
      for (let i = start; i < rows.length;) {
        const key = Math.floor((this._assistantOffset + i) / ASSISTANT_PAGE);
        const end = (key + 1) * ASSISTANT_PAGE - this._assistantOffset;
        const items = rows.slice(i, end);
        const beforeTool = groupTools && i > start && rows[i - 1].event?.kind === 'tool';
        const afterTool = groupTools && rows[end]?.event?.kind === 'tool';
        const old = history.pages?.get(key);
        if (old && old.virtual === virtual && old.beforeTool === beforeTool && old.afterTool === afterTool &&
            old.items.length === items.length && old.items.every((row, j) => row === items[j])) {
          pages.set(key, old);
        } else if (!botID || items.some(row => row.event?.kind !== 'model')) {
          pages.set(key, { key, items, virtual, beforeTool, afterTool });
        }
        i = end;
      }
      history.pages = pages;
      return [...pages.values()];
    },

    assistantPage(el) {
      const root = el.closest('[data-assistant-transcript]').parentElement;
      return {
        // The last page can grow while the reader is looking at earlier rows.
        ...activityPage(root, () => this._assistantScrollToEnd()),
        assistantThreadRows() { return this.spacer ? [] : this.page.items; },
      };
    },

    assistantHiddenRows() {
      const rows = this._assistantHistoryRows();
      return this._assistantOffset + Math.max(history.first, rows.length - this.assistantWindow);
    },

    _assistantRequestEarlier(start, reveal = false) {
      if (earlier) return lane.flight?.promise;
      earlier = { start, reveal };
      return this._loadAssistantActivity({ fresh: true });
    },

    assistantLoadEarlier() {
      const rows = this._assistantHistoryRows();
      if (this._assistantOffset && rows.length - history.first < this.assistantWindow + ASSISTANT_WINDOW) {
        return this._assistantRequestEarlier(Math.max(0, this._assistantOffset - ASSISTANT_WINDOW), true);
      }
      this._assistantGrowWindow();
    },

    _assistantGrowWindow() {
      this._assistantStick = false;
      const el = this._assistantScrollEl();
      const height = el?.scrollHeight || 0;
      const top = el?.scrollTop || 0;
      const context = this._assistantContextToken();
      this.assistantWindow = Math.min(this._assistantHistoryRows().length, this.assistantWindow + ASSISTANT_WINDOW);
      this.$nextTick(() => {
        if (el && this.assistantOpen && this._assistantContextCurrent(context)) {
          el.scrollTop = top + el.scrollHeight - height;
        }
      });
    },

    assistantBotDayLabel(day) {
      if (day === new Date().toDateString()) return 'Today';
      return new Date(day).toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
    },

    assistantBotName() {
      return this.botsDetail?.profile?.name || botName;
    },

    assistantBotRunName(ref) {
      const run = this.botsFindRun(ref);
      return run?.spec?.name || run?.key || ref.automation_id;
    },

    assistantBotRunTitle(ref) {
      if (!ref) return '';
      const run = this.botsFindRun(ref);
      return run ? this.botsRunTitle(run) : ref.automation_id + ' · run #' + ref.run;
    },

    assistantBotTurnCount() {
      return Math.max(this.assistantThread?.turns || 0, this.assistantMessages.at(-1)?.n || 0);
    },

    assistantBotReceipts() {
      return (this.botsDetail?.receipts || []).filter(r => r.source?.turn > 0 && !r.source.automation_id);
    },

    assistantBotChanges() {
      const revisions = new Map();
      for (const rev of [...(this.botsDetail?.memory || [])].sort((a, b) => a.revision - b.revision)) {
        if (rev.revision && rev.source?.turn > 0 && !rev.source.automation_id) {
          if (!revisions.has(rev.source.turn)) revisions.set(rev.source.turn, []);
          revisions.get(rev.source.turn).push(rev.revision);
        }
      }
      return [...this.assistantBotReceipts()].sort((a, b) => a.source.turn - b.source.turn ||
        (Date.parse(a.at) || 0) - (Date.parse(b.at) || 0)).map(receipt => {
        const turn = receipt.source.turn;
        const revision = receipt.action === 'memory.write' && receipt.outcome === 'committed' ? revisions.get(turn)?.shift() : null;
        return { receipt, turn, target: receipt.ticket_id || (revision ? 'r' + revision : ''), revision };
      });
    },

    assistantBotRunsDiscussed() {
      const refs = new Map();
      for (const message of this.assistantMessages) {
        const ref = botMessageContext(message.context);
        if (!ref) continue;
        const key = this.botsRunKey(ref);
        if (!refs.has(key)) refs.set(key, ref);
      }
      return [...refs.values()];
    },

    // --- tool rows -------------------------------------------------------

    // Pi can reuse call IDs, so include the tape index in the disclosure key.
    assistantToolKey(event, index) {
      return index + ':' + (event?.id || '');
    },

    assistantToolExpanded(event, index) {
      return !!this.assistantExpanded[this.assistantToolKey(event, index)];
    },

    toggleAssistantTool(event, index) {
      const key = this.assistantToolKey(event, index);
      if (this.assistantExpanded[key]) delete this.assistantExpanded[key];
      else this.assistantExpanded[key] = true;
    },

    assistantToolOutcome(event) {
      if (event.result_state === 'error' || event.is_error) return 'Failed';
      if (event.result_state === 'ok') return 'Succeeded';
      return toolResultRecorded(event) ? 'Outcome unknown' : 'No result recorded';
    },

    assistantBotToolResult(row) {
      const event = row.event;
      if (event.is_error || event.result_state === 'error' || !toolResultRecorded(event)) return null;
      const wrapped = event.tool === 'kontora_action' || event.tool === 'mcp__kontora__kontora_action';
      const call = botToolJSON(event.input) || botToolJSON(event.arg);
      const action = wrapped ? call?.name : event.tool;
      let result = botToolJSON(event.result);
      if (Array.isArray(result) && result.length === 1 && result[0]?.type === 'text') result = botToolJSON(result[0].text);
      const memoryTool = action?.startsWith('memory.') || (wrapped && typeof result?.text === 'string');
      const matching = row.turn && action ? this.assistantBotReceipts().filter(receipt =>
        receipt.source.turn === row.turn && receipt.action === action && receipt.outcome === 'committed') : [];
      const receipt = matching.length === 1 ? matching[0] : null;
      const revision = memoryTool ? Number(result?.revision || (receipt &&
        this.assistantBotChanges().find(change => change.receipt.id === receipt.id)?.revision)) : 0;
      if (Number.isSafeInteger(revision) && revision > 0) {
        return { label: 'memory r' + revision, href: this.botsHash(botID, { tab: 'memory', revision }), revision };
      }
      const ticketTool = action?.startsWith('ticket.');
      const ticket = ticketTool ? (result?.ticket_id || result?.id || receipt?.ticket_id) :
        wrapped && !action && (result?.ticket_id || (result?.title && result?.status ? result.id : null));
      if (typeof ticket === 'string' && /^[\w.-]+$/.test(ticket)) {
        return { label: ticket, href: '#/t/' + encodeURIComponent(ticket), ticket };
      }
      return null;
    },

    assistantBotOpenToolResult(result) {
      if (result.revision) return this.botsOpen(botID, { tab: 'memory', revision: result.revision });
      return this.navigateDestination({ view: 'board', ticketId: result.ticket });
    },

    assistantEventTime(event) {
      if (!event || !event.time) return '';
      const d = new Date(event.time);
      if (isNaN(d.getTime())) return '';
      return d.toTimeString().slice(0, 8);
    },

    // --- context strip ---------------------------------------------------

    // What the pane says it can see, recomputed from the board rather than sent
    // to the agent: it tells the reader which ticket a bare "it" would mean.
    assistantRecomputeContext() {
      const chips = [];
      const ticket = this.currentView === 'assistant' ? this.mobileAssistantContext : this.selectedTicket;
      if (ticket) {
        chips.push({ key: 'ticket', label: ticket.id, kind: 'ticket' });
      }
      const query = [this.searchQuery, !this.isMobile && this.boardFilterTokens].filter(Boolean).join(' ').trim();
      if (query) chips.push({ key: 'filter', label: query, kind: 'filter' });
      if (this.isMobile && this.mobileFilterLabel) chips.push({ key: 'column', label: this.mobileFilterLabel(), kind: 'column' });
      this.assistantContext = chips;
      return chips;
    },

    // --- the slash and mention menus -------------------------------------

    // Open a menu when the caret sits on a "/" at the start of the draft or on
    // an "@" anywhere in it, and close it as soon as neither holds.
    assistantDraftChanged() {
      if (botID && this.assistantBotSavedAnswer()) return;
      this._assistantDraftRevision++;
      this.ticketLookupCancel?.(mentionLane);
      if (this._assistantComposing) return;
      const draft = this.assistantDraft || '';
      if (this.companionThread()) { this.assistantMenu = null; return; }
      if (draft.startsWith('/')) {
        const term = draft.slice(1).toLowerCase();
        const rows = ASSISTANT_SLASH
          .filter((c) => c.name.startsWith(term))
          .map((c) => ({ id: 'slash:' + c.name, label: '/' + c.name, sub: c.hint, insert: c.text }));
        this.assistantMenu = rows.length ? { kind: 'slash', rows: rows, index: 0, from: 0 } : null;
        return;
      }
      const at = draft.lastIndexOf('@');
      if (at >= 0 && !/\s/.test(draft.slice(at + 1))) {
        const term = draft.slice(at + 1);
        if (this.boardScoped) {
          this.assistantMenu = { kind: 'mention', rows: [], index: 0, from: at + 1 };
          this.assistantRefreshMentions();
          return;
        }
        const parsed = this.parseFilterQuery(term);
        const rows = (this.tickets || [])
          .filter((t) => !term || this.ticketMatchesQuery(t, parsed))
          .slice(0, 8)
          .map((t) => ({ id: 'mention:' + t.id, label: t.id, sub: t.title, insert: t.id + ' ' }));
        this.assistantMenu = rows.length ? { kind: 'mention', rows: rows, index: 0, from: at + 1 } : null;
        return;
      }
      this.assistantMenu = null;
    },

    assistantRefreshMentions() {
      if (!this.boardScoped || this.assistantMenu?.kind !== 'mention' || this._assistantComposing) return;
      const draft = this.assistantDraft || '';
      const from = this.assistantMenu.from;
      const revision = this._assistantDraftRevision;
      const selection = this._assistantSelectionSeq;
      const current = () => this.assistantMenu?.kind === 'mention' && this.assistantMenu.from === from &&
        this.assistantDraft === draft && this._assistantDraftRevision === revision && this._assistantSelectionSeq === selection &&
        !this._assistantComposing && !this.companionThread();
      const apply = data => {
        if (!Array.isArray(data.tickets)) { this.assistantMenu = null; return; }
        const active = this.assistantMenu.rows[this.assistantMenu.index]?.id;
        const rows = data.tickets.map(t => ({ id: 'mention:' + t.id, label: t.id, sub: t.title, insert: t.id + ' ' }));
        this.assistantMenu = rows.length ? { kind: 'mention', rows, index: Math.max(0, rows.findIndex(row => row.id === active)), from } : null;
      };
      this.ticketLookupSearch(mentionLane, draft.slice(from), { scope: 'primary', limit: 8, debounce: true,
        current, apply, fail: () => { this.assistantMenu = null; } });
    },

    moveAssistantMenu(delta) {
      const menu = this.assistantMenu;
      if (!menu || !menu.rows.length) return;
      menu.index = (menu.index + delta + menu.rows.length) % menu.rows.length;
      globalThis.document?.getElementById(this.assistantComposerID('suggestion-' + menu.index))?.scrollIntoView({ block: 'nearest' });
    },

    // Replace what the menu was opened on with the chosen row's text.
    acceptAssistantMenu(row) {
      const menu = this.assistantMenu;
      if (!menu) return false;
      const chosen = row || menu.rows[menu.index];
      if (!chosen) return false;
      this.assistantDraft = (this.assistantDraft || '').slice(0, menu.from) + chosen.insert;
      this._assistantDraftRevision++;
      this.assistantMenu = null;
      this.$nextTick?.(() => {
        document.getElementById(this.assistantComposerID('input'))?.focus();
      });
      return true;
    },

    assistantCompositionStart() {
      this.assistantCompositionReset();
      this._assistantComposing = true;
      this.assistantMenu = null;
    },

    assistantCompositionEnd() {
      this._assistantComposing = false;
      this._assistantCompositionEnding = true;
      // Safari can report compositionend before the confirming Enter keydown.
      // Keep that key out of the send and suggestion paths until this task ends.
      clearTimeout(this._assistantCompositionTimer);
      this._assistantCompositionTimer = setTimeout(() => {
        this._assistantCompositionTimer = null;
        this._assistantCompositionEnding = false;
        this.assistantDraftChanged();
      }, 0);
    },

    assistantCompositionReset() {
      clearTimeout(this._assistantCompositionTimer);
      this._assistantCompositionTimer = null;
      this._assistantComposing = false;
      this._assistantCompositionEnding = false;
    },

    // Enter sends unless a suggestion is open. Shift+Enter stays a newline.
    assistantComposerKey(event) {
      if (event.isComposing || event.keyCode === 229 || this._assistantComposing || this._assistantCompositionEnding) {
        event.stopPropagation?.();
        return;
      }
      if (event.key === 'Enter' && event.shiftKey) return;
      const menu = this.assistantMenu;
      if (menu?.rows.length) {
        if (event.key === 'ArrowDown') { event.preventDefault(); this.moveAssistantMenu(1); return; }
        if (event.key === 'ArrowUp') { event.preventDefault(); this.moveAssistantMenu(-1); return; }
        if ((event.key === 'Enter' || event.key === 'Tab') && this.acceptAssistantMenu()) { event.preventDefault(); return; }
      }
      if (menu && event.key === 'Escape') { event.preventDefault(); event.stopPropagation?.(); this.assistantMenu = null; return; }
      if (event.key === 'Enter' && !event.shiftKey) {
        event.preventDefault();
        this.sendAssistantMessage();
      }
    },

    // Escape closes whatever the pane has open, innermost first, and reports
    // whether it consumed the key. The body chain calls it after the palette,
    // sheets and ticket details, so those still win.
    assistantEscape() {
      if (this.assistantMenu) { this.assistantMenu = null; return true; }
      if (this.assistantAutonomyOpen) { this.assistantAutonomyOpen = false; return true; }
      if (this.isMobile && this.currentView === 'assistant') {
        if (this.assistantView !== 'thread') this.assistantShowChat();
        else this.mobileAssistantBack();
        return true;
      }
      if (this.assistantView === 'history') { this.assistantShowChat(); return true; }
      if (this.assistantOpen) {
        if (this.assistantCollapseWindow) this.assistantCollapseWindow();
        else this.closeAssistant();
        return true;
      }
      return false;
    },
  };
}
