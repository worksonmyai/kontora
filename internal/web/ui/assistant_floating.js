const POSITION_KEY = 'kontora-chat-position';
const BOT_KEY = 'kontora-chat-bot';
const DEFAULT_POSITION = { right: 20, bottom: 20 };

function stored(key) {
  try { return localStorage.getItem(key); } catch { return null; }
}

function save(key, value) {
  try { localStorage.setItem(key, value); } catch { /* private mode */ }
}

function storedPosition() {
  try {
    const pos = JSON.parse(stored(POSITION_KEY));
    if (Number.isFinite(pos?.right) && Number.isFinite(pos?.bottom)) return pos;
  } catch { /* invalid preference */ }
  return DEFAULT_POSITION;
}

function clampedPosition({ right, bottom }, width, height) {
  return {
    right: Math.max(8, Math.min(right, width - 456)),
    // Keep the drag handle on-screen even when the window is at its maximum height.
    bottom: Math.max(8, Math.min(bottom, height - 160, Math.max(84, height - 640) - 8)),
  };
}

export function kontoraAssistantFloating() {
  let drag = null;
  return {
    assistantActiveBot: stored(BOT_KEY) || '',
    _assistantPosition: storedPosition(),
    _assistantViewport: { width: globalThis.innerWidth, height: globalThis.innerHeight },
    _assistantDraggedPosition: null,
    _assistantChatUpdate: 0,
    _assistantActiveBotState: null,

    get assistantBotHeader() {
      const bot = this.botsRows.find(row => row.id === this.assistantActiveBot);
      const active = this._assistantActiveBotState;
      return active?.id === this.assistantActiveBot ? { ...bot, ...active } : bot;
    },

    assistantFloatingAvailable() {
      const reviewingSettings = this.currentView === 'settings' &&
        (this.settingsSaving || this.settingsDirty?.() || this._settingsHasDrafts?.());
      return !this.isMobile && !reviewingSettings && !this.sessionFocused?.() && !(this.currentView === 'bots' && this.botsChat);
    },

    assistantFloatingStyle() {
      const { width, height } = this._assistantViewport;
      const { right, bottom } = clampedPosition(this._assistantDraggedPosition || this._assistantPosition, width, height);
      return { right: right + 'px', bottom: bottom + 'px' };
    },

    assistantFloatingResize() {
      this._assistantViewport = { width: globalThis.innerWidth, height: globalThis.innerHeight };
    },

    assistantFloatingPosition(event) {
      if (drag || event.button !== 0 || !event.isPrimary || event.target.closest('button, a')) return;
      const pos = this.assistantFloatingStyle();
      event.currentTarget.setPointerCapture(event.pointerId);
      drag = { id: event.pointerId, x: event.clientX, y: event.clientY, right: parseFloat(pos.right), bottom: parseFloat(pos.bottom) };
    },

    assistantFloatingMove(event) {
      if (drag?.id !== event.pointerId) return;
      if (!this._assistantDraggedPosition && event.clientX === drag.x && event.clientY === drag.y) return;
      const { width, height } = this._assistantViewport;
      this._assistantDraggedPosition = clampedPosition({
        right: drag.right + drag.x - event.clientX,
        bottom: drag.bottom + drag.y - event.clientY,
      }, width, height);
    },

    assistantFloatingEnd(event) {
      if (!drag || (event && drag.id !== event.pointerId)) return;
      drag = null;
      if (event?.type === 'pointerup' && this._assistantDraggedPosition) {
        this._assistantPosition = this._assistantDraggedPosition;
        if (!this.uiBB) save(POSITION_KEY, JSON.stringify(this._assistantPosition));
      }
      this._assistantDraggedPosition = null;
    },

    assistantPickChat(botID, focus = true) {
      if (this.assistantActiveBot !== botID) {
        this.assistantFloatingEnd();
        this.assistantCompositionReset();
        this.assistantMenu = null;
        this.assistantAutonomyOpen = false;
        this.assistantNewDivider = null;
        this.assistantActiveBot = botID;
        if (!this.uiBB) save(BOT_KEY, botID);
        if (!botID && this.assistantOpen) this.assistantShowChat();
      }
      if (focus) this.assistantFocusChat();
    },

    assistantFocusChat() {
      this.$nextTick(() => {
        if (!this.assistantOpen || !this.assistantFloatingAvailable()) return;
        const pane = document.getElementById('assistant-pane');
        const input = pane?.querySelector('textarea[role="combobox"]');
        (input || pane?.querySelector('.assistant-window-chat[aria-pressed="true"]'))?.focus({ preventScroll: true });
      });
    },

    assistantCollapseWindow() {
      const restore = document.getElementById('assistant-pane')?.contains(document.activeElement);
      this.closeAssistant();
      if (restore) this.$nextTick(() => (document.getElementById('assistant-launcher') ||
        document.getElementById('assistant-trigger'))?.focus({ preventScroll: true }));
    },

    assistantChatUnread(botID) {
      if (botID) return this.botsRows.find(row => row.id === botID)?.unread || 0;
      return this.assistantVisibleThreads().reduce((n, thread) => n + (thread.unread || 0), 0);
    },

    assistantChatTotalUnread() {
      return this.assistantChatUnread('') + this.botsRows.reduce((n, row) => n + (row.unread || 0), 0);
    },

    assistantChatBadge(n) { return n > 99 ? '99+' : String(n); },
    assistantChatLabel(name, n) { return n ? name + ', ' + n + ' unread' : name; },

    assistantChatWorking(botID) {
      if (!botID) return this.assistantStreaming || this.assistantVisibleThreads().some(thread => thread.running);
      const bot = botID === this.assistantActiveBot ? this.assistantBotHeader : this.botsRows.find(row => row.id === botID);
      return !!bot?.chat_running;
    },

    assistantChatAnyWorking() {
      return this.assistantChatWorking('') || this.botsRows.some(row => row.chat_running);
    },

    assistantChatUpdated({ bots = true } = {}) {
      void this.assistantLoadThreads();
      if (bots) void this.botsRefreshList();
      this._assistantChatUpdate++;
      if (this.assistantChatVisible()) void this._loadAssistantActivity({ fresh: true });
    },
  };
}
