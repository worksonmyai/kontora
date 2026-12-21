// xterm handles live here, not on the Alpine component. Alpine wraps the whole
// x-data object in a deep reactive Proxy, so a Terminal stored there reads back
// proxied, and every internal property hop in xterm's parser, buffer, and
// renderer pays a trap; loadAddon hands the same proxy to the addons. Reach
// these through termState only: one hop through the component brings the proxy
// back. Module scope is safe because only one kontora() component exists.
export const termState = {
  ws: null,
  term: null,
  fit: null,
  webgl: null,
  // Resolves once xterm's stylesheet is in the document.
  cssLoad: null,
  // Set once the vendored xterm modules have been imported.
  Terminal: null,
  FitAddon: null,
  Unicode11Addon: null,
  WebglAddon: null,
  inputDisposable: null,
  inputSeq: 0,
  moreHistory: false,
  historyDisposables: [],
  historyHost: null,
  historyHostListeners: [],
  historyGesture: null,
  historyReady: false,
  // The history presentation last published to Alpine, or null to force the next sync.
  historyPublished: null,
  historyResetSeq: 0,
  resetRenderDisposable: null,
  resizeObserver: null,
  resizeTimer: null,
  // Watches .xterm-screen, whose size changes with the row count and the cell height.
  screenObserver: null,
  requestedDimensions: null,
  webglRetried: false,
  // The renderer preference applied to term: 'auto' or 'dom'.
  renderer: null,
  paneReset: false,
  streamSeq: 0,
  // One timer for ticket and supervisor Session tabs. See scheduleTerminalSuspend.
  suspendTimer: null,
  // The breakpoint watcher updates isMobile before closing the old terminal.
  mobile: false,
};

// Keep the first import literal so the bundler checks the vendored file.
// Browsers can cache a failed import by URL. Only retry the failed module.
function terminalModule(path, firstLoad, optional = false) {
  let pending;
  let failures = 0;
  return () => {
    if (pending) return pending;
    const attempt = failures ? import(path + '?retry=' + failures) : firstLoad();
    pending = attempt.catch(error => {
      pending = null;
      failures++;
      if (!optional) throw error;
      console.warn('webgl addon failed to load, using DOM renderer:', error);
      return null;
    });
    return pending;
  };
}

const loadXterm = terminalModule('/vendor/xterm@6.0.0/xterm.mjs',
  () => import('/vendor/xterm@6.0.0/xterm.mjs'));
const loadFit = terminalModule('/vendor/addon-fit@0.11.0/addon-fit.mjs',
  () => import('/vendor/addon-fit@0.11.0/addon-fit.mjs'));
const loadUnicode = terminalModule('/vendor/addon-unicode11@0.9.0/addon-unicode11.mjs',
  () => import('/vendor/addon-unicode11@0.9.0/addon-unicode11.mjs'));
const loadWebgl = terminalModule('/vendor/addon-webgl@0.19.0/addon-webgl.mjs',
  () => import('/vendor/addon-webgl@0.19.0/addon-webgl.mjs'), true);

// xterm's paste() and input() emit onData synchronously. Only that listener
// can confirm a frame was queued on the intended socket.
let guardedTerminalInput = null;
const pendingComposeEnters = new WeakMap();
function queueGuardedTerminalInput(term, ws, current, emit, bracketedPaste = null) {
  if (!current()) return 'blocked';
  const attempt = { term, ws, current, bracketedPaste, result: 'blocked' };
  guardedTerminalInput = attempt;
  try {
    emit();
  } catch (e) {
    // xterm can fail before emitting. The actual socket write decides the result.
  } finally {
    guardedTerminalInput = null;
  }
  return attempt.result;
}

// A terminal can outlive its socket. Keep new resets behind any write already
// inside xterm, and discard queued frames from streams that no longer own it.
const terminalWrites = new WeakMap();
const cancelTerminalSequence = Uint8Array.of(0x18); // CAN
function queueTerminalFrame(term, current, frame, afterReset, beforeReset) {
  var queue = terminalWrites.get(term);
  if (!queue) {
    queue = { frames: [], pending: 0, scheduled: false, parserDirty: false };
    terminalWrites.set(term, queue);
  }
  queue.frames.push({ current: current, frame: frame, afterReset: afterReset, beforeReset: beforeReset });
  scheduleTerminalFrames(term, queue);
}

function scheduleTerminalFrames(term, queue) {
  if (queue.scheduled) return;
  queue.scheduled = true;
  queueMicrotask(function() { drainTerminalFrames(term, queue); });
}

function writeTerminalFrame(term, queue, data, done) {
  queue.pending++;
  term.write(data, function() {
    queue.pending--;
    done?.();
    if (!queue.pending && queue.frames.length) scheduleTerminalFrames(term, queue);
  });
}

function drainTerminalFrames(term, queue) {
  queue.scheduled = false;
  while (queue.frames.length) {
    var next = queue.frames[0];
    if (!next.current()) {
      queue.frames.shift();
      continue;
    }
    if (next.frame.type === 'reset') {
      if (queue.pending) return;
      if (next.frame.snapshot) {
        queue.frames.shift();
        next.beforeReset();
        const { cols, rows, snapshot } = next.frame;
        // Resize inside the same parser turn as the screen replacement. Resizing
        // earlier clears the canvas while xterm is still waiting to parse the write.
        if (cols !== term.cols || rows !== term.rows) {
          const resize = term.parser.registerEscHandler({ final: 'c' }, () => {
            resize.dispose();
            term.reset();
            term.resize(cols, rows);
            return true;
          });
        }
        queue.parserDirty = true;
        writeTerminalFrame(term, queue, snapshot, next.afterReset);
        continue;
      }
      if (queue.parserDirty) {
        // xterm's reset() leaves the parser and UTF-8 decoder mid-sequence.
        // A binary CAN clears partial UTF-8 and aborts unfinished escape sequences.
        queue.parserDirty = false;
        writeTerminalFrame(term, queue, cancelTerminalSequence);
        return;
      }
      queue.frames.shift();
      if (next.beforeReset) next.beforeReset();
      term.reset();
      if (next.frame.cols !== undefined) term.resize(next.frame.cols, next.frame.rows);
      if (next.afterReset) next.afterReset();
    } else {
      queue.frames.shift();
      if (!next.frame.length) continue;
      // xterm batches consecutive writes. Only resets need their callbacks to finish.
      queue.parserDirty = true;
      writeTerminalFrame(term, queue, next.frame);
    }
  }
}

const terminalRendererKey = 'kontora-terminal-renderer';
const terminalSuspendDelay = 60000;
const terminalDisconnected = 'Terminal disconnected. Retry to reconnect.';

function storedTerminalRenderer() {
  try { return localStorage.getItem(terminalRendererKey) === 'dom' ? 'dom' : 'auto'; } catch (e) { return 'auto'; }
}

function terminalHistoryState(term) {
  var buffer = term.buffer.active;
  var history = buffer.type === 'normal' && buffer.baseY > 0;
  var reviewing = history && buffer.viewportY < buffer.baseY;
  return { type: buffer.type, history: history, reviewing: reviewing,
    key: buffer.type + (history ? '+' : '-') + (reviewing ? '+' : '-') };
}

function readingPosition(term) {
  const b = term.buffer.active;
  if (b.type !== 'normal' || b.viewportY >= b.baseY) return null;
  return { distance: b.baseY - b.viewportY, text: b.getLine(b.viewportY)?.translateToString(true) };
}

function restoreReadingPosition(term, anchor) {
  const b = term.buffer.active;
  if (!anchor || b.type !== 'normal' || !b.baseY) return;
  const row = Math.max(0, b.baseY - anchor.distance);
  // New output can move the line while tmux captures older rows. Prefer the
  // nearest matching line, then the distance from the bottom after reflow.
  if (anchor.text) {
    for (let i = 0; i < b.baseY; i++) {
      if (row + i < b.baseY && b.getLine(row + i)?.translateToString(true) === anchor.text) return term.scrollToLine(row + i);
      if (i && row >= i && b.getLine(row - i)?.translateToString(true) === anchor.text) return term.scrollToLine(row - i);
    }
  }
  term.scrollToLine(row);
}

// The xterm session: its lifecycle, the websocket, and the terminal theme.
export function kontoraTerminal() {
  let backgroundSession = null;
  return {
    // xterm's stylesheet used to sit in <head>, where it blocked the first
    // paint of every board for a terminal most visits never open. It loads
    // here instead, alongside the xterm modules.
    _loadTerminalCSS() {
      if (termState.cssLoad) return termState.cssLoad;
      var link;
      var attempt = new Promise(function (resolve, reject) {
        link = document.createElement('link');
        link.rel = 'stylesheet';
        // A preload must not displace the ticket request on HTTP/1.1.
        link.fetchPriority = 'low';
        link.href = '/vendor/xterm@6.0.0/xterm.css';
        link.onload = resolve;
        link.onerror = () => reject(new Error('Could not load terminal styles'));
        document.head.appendChild(link);
      }).catch(error => {
        link?.remove();
        if (termState.cssLoad === attempt) termState.cssLoad = null;
        throw error;
      });
      return termState.cssLoad = attempt;
    },

    async _loadTerminalAssets() {
      const core = !termState.Terminal || !termState.FitAddon;
      const webgl = this.terminalRenderer !== 'dom' && !termState.WebglAddon;
      const [term, fit, unicode, gl] = await Promise.all([
        core && loadXterm(),
        core && loadFit(),
        core && loadUnicode(),
        webgl && loadWebgl(),
        core && this._loadTerminalCSS(),
      ]);
      if (core) {
        termState.Terminal = term.Terminal;
        termState.FitAddon = fit.FitAddon;
        termState.Unicode11Addon = unicode.Unicode11Addon;
      }
      if (gl) termState.WebglAddon = gl.WebglAddon;
    },

    preloadTerminal(ticket) {
      if (this._appDestroyed || !this.hasLiveTerminal(ticket)) return;
      // Only a requested session owns the error UI. Its open can retry a failed preload.
      return this._loadTerminalAssets().catch(() => {});
    },

    terminalConnected: false,
    terminalError: null,
    terminalSubjectKey: null,
    terminalGuardedComposePending: false,
    terminalBufferType: null,
    terminalHasHistory: false,
    terminalHistoryReviewing: false,
    terminalHistoryNotice: '',
    // Browser-local, like the board card preferences. Never saved to config.yaml.
    terminalRenderer: storedTerminalRenderer(),
    // Distance in px from the viewport bottom to the top of the last 4 grid rows,
    // where agents print their status. 0 when no desktop grid is measured.
    terminalStatusClearance: 0,

    _measureTerminalStatusClearance() {
      var term = termState.term;
      var screen = term?.element?.querySelector('.xterm-screen');
      var rect = screen?.getBoundingClientRect();
      var clearance = 0;
      if (this.terminalOpen && !this.isMobile && !termState.mobile && rect?.height && term.rows) {
        clearance = Math.max(0, Math.ceil(globalThis.innerHeight - rect.bottom + 4 * rect.height / term.rows));
      }
      if (this.terminalStatusClearance !== clearance) this.terminalStatusClearance = clearance;
    },

    terminalVisibilityChanged() {
      if (!document.hidden) this.resumeSuspendedOutput?.();
      if (this.outputTab() !== 'session') return;
      if (document.hidden) {
        this.scheduleTerminalSuspend();
        return;
      }
      this.cancelTerminalSuspend();
      // A real disconnect still needs Retry. Only resume a viewer we closed.
      if (backgroundSession && backgroundSession === this.outputSubjectKey() && !this._appDestroyed && !this.needsAuth) {
        this.openTerminal();
      }
      backgroundSession = null;
    },

    // A quick return keeps the stream. After the grace period a read-only
    // viewer releases its tmux session but keeps xterm for the return.
    scheduleTerminalSuspend() {
      this.cancelTerminalSuspend();
      if (!this._terminalSuspendEligible()) return;
      var owner = { subject: this.outputSubjectKey(), seq: this._terminalSeq, stream: termState.streamSeq, ws: termState.ws };
      var timer = setTimeout(() => {
        if (termState.suspendTimer !== timer) return;
        termState.suspendTimer = null;
        const inSession = this.outputTab() === 'session';
        if (this._appDestroyed || (inSession && !document.hidden) || this.outputSubjectKey() !== owner.subject
          || this._terminalSeq !== owner.seq || termState.streamSeq !== owner.stream || termState.ws !== owner.ws
          || !this._terminalSuspendEligible()) return;
        this.closeTerminal();
        if (inSession) backgroundSession = owner.subject;
      }, terminalSuspendDelay);
      termState.suspendTimer = timer;
    },

    cancelTerminalSuspend() {
      if (termState.suspendTimer === null) return;
      clearTimeout(termState.suspendTimer);
      termState.suspendTimer = null;
    },

    _terminalSuspendEligible() {
      var subject = this.outputSubject();
      var ws = termState.ws;
      return !this.isMobile && !termState.mobile && this.currentView === 'board' && !!subject && subject.kind !== 'automation'
        && this.terminalOpen && this.terminalConnected && !!ws && ws.readyState === WebSocket.OPEN
        && this.terminalSubjectKey === this.outputSubjectKey()
        && !this.terminalRW && !this.terminalHistoryReviewing && !termState.historyGesture
        && !this.terminalGuardedComposePending && !pendingComposeEnters.has(ws) && !this.needsLiveInput(subject);
    },

    setTerminalRenderer(mode) {
      if (mode !== 'auto' && mode !== 'dom') return;
      this.terminalRenderer = mode;
      try { localStorage.setItem(terminalRendererKey, mode); } catch (e) {}
    },

    terminalCurrentActivityAvailable() {
      const subject = this.outputSubject();
      return !!subject && subject.kind !== 'automation' && !this.serverOffline(subject) && !!this.runningRun();
    },

    openCurrentTerminalActivity() {
      var run = this.terminalCurrentActivityAvailable() ? this.runningRun() : null;
      if (!run) {
        this.terminalHistoryNotice = 'Current Activity is not available yet.';
        return false;
      }
      this.terminalHistoryNotice = '';
      this.openActivity(run.stage, run.run);
      return true;
    },

    _cancelTerminalHistoryGesture() {
      termState.historyGesture = null;
    },

    _syncTerminalHistory(term) {
      if (termState.term !== term || !termState.historyReady || !this.terminalOpen || this._appDestroyed
        || !this._terminalOwnerCurrent()) return;
      var state = terminalHistoryState(term);
      termState.historyPublished = state.key;
      this.terminalBufferType = state.type;
      this.terminalHasHistory = state.history;
      this.terminalHistoryReviewing = state.reviewing;
      if (state.reviewing && termState.moreHistory && termState.ws?.readyState === WebSocket.OPEN) {
        termState.moreHistory = false;
        termState.ws.send(JSON.stringify({ type: 'history' }));
      }
      if (!state.history) this._cancelTerminalHistoryGesture();
    },

    _queueTerminalReset(term, current, frame, { restoreTheme = false } = {}) {
      let anchor;
      if (!frame.snapshot) {
        if (this.terminalHistoryReviewing || termState.historyGesture?.active) {
          this.terminalHistoryNotice = 'Terminal view refreshed. Local history was replaced.';
        }
        this._cancelTerminalHistoryGesture();
      }
      termState.historyReady = false;
      termState.historyPublished = null;
      var resetSeq = ++termState.historyResetSeq;
      var terminalSeq = this._terminalSeq;
      var subjectKey = this.outputSubjectKey();
      var streamSeq = termState.streamSeq;
      var ws = termState.ws;
      queueTerminalFrame(term, current, frame, () => {
        if (!current() || termState.term !== term || termState.historyResetSeq !== resetSeq) return;
        if (frame.snapshot) {
          restoreReadingPosition(term, anchor);
          termState.moreHistory = !!frame.more;
        } else this._cancelTerminalHistoryGesture();
        termState.historyReady = true;
        this._syncTerminalHistory(term);
        if (frame.cols === undefined) return;
        // A delayed pane resize can arrive after the host returns to its previous size.
        requestAnimationFrame(() => {
          if (!current() || this._appDestroyed || termState.term !== term || termState.ws !== ws
            || termState.streamSeq !== streamSeq || termState.historyResetSeq !== resetSeq
            || this.outputSubjectKey() !== subjectKey) return;
          if (!termState.mobile || termState.resizeTimer === null) this.refitTerminal();
        });
      }, () => {
        if (frame.snapshot) anchor = readingPosition(term);
        if (restoreTheme) {
          // Assigning the theme restores colors changed by OSC. reset() leaves them alone.
          this._applyTerminalTheme();
        }
        termState.resetRenderDisposable?.dispose();
        var rendered = term.onRender(() => {
          rendered.dispose();
          if (termState.term !== term || termState.resetRenderDisposable !== rendered) return;
          termState.resetRenderDisposable = null;
          if (this.terminalOpen && this._terminalSeq === terminalSeq && this._terminalOwnerCurrent(subjectKey)) term.element.style.visibility = '';
        });
        termState.resetRenderDisposable = rendered;
      });
    },

    _terminalHistoryCanScroll(term) {
      // xterm 6 has no touch scrolling on the screen. On mobile, read-only
      // drags can review history even when the app in the pane tracks the mouse.
      return termState.term === term && termState.historyReady && termState.mobile === this.isMobile
        && this.terminalOpen && this.terminalConnected && !this._appDestroyed
        && this.terminalSubjectKey === this.outputSubjectKey()
        && ((this.isMobile && !this.terminalRW) || term.modes.mouseTrackingMode === 'none')
        && term.buffer.active.type === 'normal' && term.buffer.active.baseY > 0;
    },

    _bindTerminalHistory(term) {
      // onScroll fires for every line while following output. Compare outside
      // Alpine and publish only changes, synchronously, so a reset that follows
      // a scroll in the same task still sees the review state.
      let redraw = null;
      // A synchronized redraw can clear scrollback before rebuilding the same
      // lines. xterm otherwise leaves a reader at row zero after CSI 3 J.
      const clear = term.parser.registerCsiHandler({ final: 'J' }, params => {
        if (params[0] !== 3 || !termState.historyReady || term.buffer.active.type !== 'normal') return false;
        // The application erased the rows behind the compact snapshot in tmux too.
        termState.moreHistory = false;
        if (term.modes.synchronizedOutputMode && !redraw) {
          const anchor = readingPosition(term);
          if (anchor) redraw = { anchor, seq: termState.historyResetSeq };
        }
        return false;
      });
      var sync = () => {
        if (redraw && redraw.seq !== termState.historyResetSeq) redraw = null;
        if (redraw) {
          if (term.modes.synchronizedOutputMode) return;
          const { anchor } = redraw;
          redraw = null;
          restoreReadingPosition(term, anchor);
        }
        if (termState.term !== term || !termState.historyReady
          || terminalHistoryState(term).key === termState.historyPublished) return;
        this._syncTerminalHistory(term);
      };
      termState.historyDisposables = [clear, term.onScroll(sync), term.onWriteParsed(sync), term.buffer.onBufferChange(sync)];
      // xterm 6 separates scrollbar size changes from user scrolls. Its onScroll
      // reports wheel and scrollbar movement without listening for native scroll events.
      termState.historyReady = true;
      termState.historyPublished = null;
      sync();
      // Suppress an intercepted touch until it ends, even if the terminal moves to another host.
      var interceptedID = null;
      var suppress = e => {
        if (interceptedID === null || (e.touches.length !== 0
          && (e.touches.length !== 1 || e.touches[0].identifier !== interceptedID))) return;
        if (e.cancelable) e.preventDefault();
        e.stopImmediatePropagation();
      };
      var start = e => {
        if (termState.term !== term) return;
        interceptedID = null;
        this._cancelTerminalHistoryGesture();
        if (e.touches.length !== 1 || !this._terminalHistoryCanScroll(term)) return;
        var point = e.touches[0];
        termState.historyGesture = { term, subject: this.outputSubjectKey(), seq: this._terminalSeq,
          stream: termState.streamSeq, id: point.identifier, x: point.clientX, y: point.clientY,
          lastY: point.clientY, remainder: 0, active: false };
      };
      var current = gesture => gesture && gesture.term === term && this._terminalHistoryCanScroll(term)
        && gesture.subject === this.outputSubjectKey() && gesture.seq === this._terminalSeq
        && gesture.stream === termState.streamSeq;
      var move = e => {
        if (termState.term !== term) return;
        var gesture = termState.historyGesture;
        if (e.touches.length !== 1) interceptedID = null;
        if (!current(gesture) || e.touches.length !== 1 || e.touches[0].identifier !== gesture.id || !e.cancelable) {
          this._cancelTerminalHistoryGesture();
          suppress(e);
          return;
        }
        var point = e.touches[0];
        var dx = Math.abs(point.clientX - gesture.x);
        var dy = Math.abs(point.clientY - gesture.y);
        if (dx >= 8 && dx >= dy) {
          this._cancelTerminalHistoryGesture();
          suppress(e);
          return;
        }
        if (!gesture.active && (dy < 8 || dy <= dx)) return;
        var screen = term.element.querySelector('.xterm-screen');
        var height = screen?.getBoundingClientRect().height;
        if (!(height > 0) || !(term.rows > 0)) {
          this._cancelTerminalHistoryGesture();
          suppress(e);
          return;
        }
        gesture.active = true;
        interceptedID = gesture.id;
        suppress(e);
        var rows = gesture.remainder + (gesture.lastY - point.clientY) * term.rows / height;
        var lines = Math.trunc(rows);
        gesture.remainder = rows - lines;
        gesture.lastY = point.clientY;
        if (lines) term.scrollLines(lines);
      };
      var end = e => {
        if (termState.term !== term) return;
        suppress(e);
        interceptedID = null;
        this._cancelTerminalHistoryGesture();
      };
      var cancel = () => {
        interceptedID = null;
        if (termState.term === term) this._cancelTerminalHistoryGesture();
      };
      // Capture qualifying drags before xterm can turn mouse-reporting gestures into input.
      termState.historyHostListeners = [['touchstart', start], ['touchmove', move], ['touchend', end], ['touchcancel', cancel]];
    },

    _bindTerminalHistoryHost(container) {
      var previous = termState.historyHost;
      if (previous === container) return;
      for (const [type, handler] of termState.historyHostListeners) {
        previous?.removeEventListener(type, handler, true);
        container?.addEventListener(type, handler, { capture: true, passive: false });
      }
      termState.historyHost = container;
    },

    outputSubjectKey(subject = this.outputSubject()) {
      return subject ? (subject.kind === 'automation' ? 'automation:' + subject.id + ':' + subject.n : (subject.source || 'primary') + ':' + subject.id) : null;
    },

    // Keep the draft key while a server is offline, but stop using its socket.
    _terminalOwnerCurrent(key = this.terminalSubjectKey) {
      const subject = this.outputSubject();
      return !!key && key === this.terminalSubjectKey && key === this.outputSubjectKey(subject) && !this.serverOffline(subject);
    },

    terminalKeys: [
      { label: 'Esc', name: 'Escape', bytes: '\x1b' },
      { label: 'Tab', name: 'Tab', bytes: '\t' },
      { label: '⇤', name: 'Shift+Tab', bytes: '\x1b[Z' },
      { label: '↑', name: 'Up', bytes: '\x1b[A' },
      { label: '↓', name: 'Down', bytes: '\x1b[B' },
      { label: '→', name: 'Right', bytes: '\x1b[C' },
      { label: '←', name: 'Left', bytes: '\x1b[D' },
      { label: '^C', name: 'Ctrl+C', bytes: '\x03' },
      { label: '↵', name: 'Enter', bytes: '\r' },
    ],

    terminalEssentialKeys() {
      return ['Escape', 'Enter', 'Ctrl+C'].map(name => this.terminalKeys.find(key => key.name === name));
    },

    terminalSecondaryKeys() {
      return this.terminalKeys.filter(key => !['Escape', 'Enter', 'Ctrl+C'].includes(key.name));
    },

    sendTerminalKey(bytes) {
      if (!this.terminalRW || !this.terminalConnected) return;
      termState.term?.input(bytes);
    },

    _cleanTerminalCompose(text) {
      return text.replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f]/g, '');
    },

    sendTerminalCompose(text) {
      if (this.terminalGuardedComposePending || !this.terminalRW || !this.terminalConnected || !termState.term || !termState.ws) return false;
      var clean = this._cleanTerminalCompose(text);
      if (!clean.trim()) return false;
      var term = termState.term;
      var ws = termState.ws;
      var inputSeq = termState.inputSeq;
      const subjectKey = this.terminalSubjectKey;
      const current = () => termState.term === term && termState.ws === ws && termState.inputSeq === inputSeq
        && ws.readyState === WebSocket.OPEN && this._terminalOwnerCurrent(subjectKey);
      if (queueGuardedTerminalInput(term, ws, current, () => term.paste(clean)) !== 'queued') return false;
      pendingComposeEnters.set(ws, (pendingComposeEnters.get(ws) || 0) + 1);
      setTimeout(() => {
        try {
          if (current()) this.sendTerminalKey('\r');
        } finally {
          var remaining = pendingComposeEnters.get(ws) - 1;
          if (remaining) pendingComposeEnters.set(ws, remaining);
          else pendingComposeEnters.delete(ws);
        }
      }, 150);
      return true;
    },

    // isCurrent is a synchronous predicate for the observed question and reply
    // owner. Results describe local queueing, not agent receipt. The caller
    // owns the draft and must keep it unless the result is 'sent'.
    async sendGuardedTerminalCompose(text, { subjectKey, isCurrent } = {}) {
      const { term, ws, streamSeq, inputSeq } = termState;
      if (this.terminalGuardedComposePending || pendingComposeEnters.has(ws)) return 'busy';
      const clean = this._cleanTerminalCompose(text.replace(/\r\n?/g, '\n'));
      if (!clean.trim() || !term || !ws || !subjectKey || typeof isCurrent !== 'function') return 'blocked';
      const terminalSeq = this._terminalSeq;
      const detailSeq = this._ticketDetailSeq;
      const navigation = this._navigationSeq;
      const current = () => !this._appDestroyed && this.terminalOpen && this.terminalWanted()
        && this._terminalSeq === terminalSeq && this._ticketDetailSeq === detailSeq && this._navigationSeq === navigation
        && this._terminalOwnerCurrent(subjectKey)
        && termState.term === term && termState.ws === ws && termState.streamSeq === streamSeq && termState.inputSeq === inputSeq
        && this.terminalRW && this.terminalConnected && ws.readyState === WebSocket.OPEN && isCurrent() === true;

      // Validate the emitted frame: xterm can suppress brackets even in bracketed mode,
      // and its unbracketed paste contains CRs that can submit before the Enter guard.
      const bracketedPaste = /[\n\u2028\u2029]/.test(clean)
        ? '\x1b[200~' + clean.replace(/\n/g, '\r') + '\x1b[201~' : null;
      this.terminalGuardedComposePending = true;
      try {
        const pasted = queueGuardedTerminalInput(term, ws, current, () => term.paste(clean), bracketedPaste);
        if (pasted !== 'queued') return pasted;
        await new Promise(resolve => setTimeout(resolve, 150));
        return queueGuardedTerminalInput(term, ws, current, () => term.input('\r')) === 'queued' ? 'sent' : 'partial';
      } finally {
        this.terminalGuardedComposePending = false;
      }
    },

    outputSubject() {
      if (this.currentView === 'automations') return this.automationsOutputSubject();
      var subject = this.selectedTicket || this.selectedEpic;
      return subject && !this.isFolder(subject) && (subject.kind !== 'epic' || this.epicIsAgent(subject)) ? subject : null;
    },

    outputTab() {
      if (this.currentView === 'automations') return this.automationsTab;
      if (this.currentView === 'archive') return this.archiveTab;
      if (this.selectedEpic) return this.epicTab;
      return this.isMobile ? (this.detailTab === 'terminal' ? 'session' : this.detailTab) : this.activeTab;
    },

    outputContainerID(kind) {
      if (this.currentView === 'automations') return kind === 'terminal' ? 'automation-terminal-session' : 'automation-log-scroll';
      if (this.selectedEpic) return kind === 'terminal'
        ? (this.isMobile ? 'epic-terminal-mobile' : 'epic-terminal-session')
        : (this.isMobile ? 'epic-activity-scroll-mobile' : 'epic-activity-scroll');
      return kind === 'terminal' ? (this.isMobile ? 'terminal-container-mobile' : 'terminal-session') : 'activity-scroll';
    },

    outputNoRunText() {
      var t = this.outputSubject();
      if (!t) return 'This epic has no supervisor.';
      if (this.executionActive(t)) return 'Waiting for the supervisor output...';
      if (t.status === 'todo') return 'Supervisor is queued. Output appears when it starts.';
      if (t.last_error && !(t.history || []).length) return 'Supervisor failed before recording a run.';
      if ((t.history || []).length) return 'No live session. Choose a recorded run above.';
      return 'Supervisor has not recorded a run yet.';
    },

    async openTerminal() {
      if (!this.outputSubject() || !this.terminalWanted() || this.terminalOpen) return;
      if (backgroundSession && document.hidden && backgroundSession === this.outputSubjectKey()) return;
      backgroundSession = null;
      var seq = ++this._terminalSeq;
      const subjectKey = this.outputSubjectKey();
      const mobile = this.isMobile;
      const wanted = () => !this._appDestroyed && this.isMobile === mobile && this.terminalWanted() && this._terminalOwnerCurrent(subjectKey);
      this.terminalSubjectKey = subjectKey;
      this.terminalError = null;
      this.terminalOpen = true;
      this._terminalOpening = true;
      try {
        await this._loadTerminalAssets();
        await this.$nextTick();
        if (!this.terminalOpen || this._terminalSeq !== seq) return;
        if (!wanted()) {
          this.closeTerminal();
          return;
        }
        this._connectTerminal(seq);
      } catch (e) {
        if (this._terminalSeq !== seq) return;
        if (wanted()) {
          console.warn('terminal load error:', e);
          this.terminalError = 'Failed to load terminal';
        }
        // _connectTerminal may already have attached the resize observer.
        this.closeTerminal();
      } finally {
        if (this._terminalSeq === seq) this._terminalOpening = false;
      }
    },

    reconnectTerminal() {
      if (!this.outputSubject() || !this.terminalWanted() || this._terminalOpening) return;
      if (this.terminalOpen) this.closeTerminal();
      this.openTerminal();
    },

    _connectTerminal(seq) {
      if (this._terminalSeq !== seq || !this.terminalOpen) return;
      // On phone width the live terminal attaches into the mobile detail's own
      // container; on desktop into the panel container (fullscreen keeps the
      // same container — the panel just grows to fill the viewport).
      var container = document.getElementById(this.outputContainerID('terminal'));
      // Returning with terminalOpen still set would strand the tab: switchTab
      // only refits a terminal it believes is open, so nothing would retry.
      if (!container) {
        this.closeTerminal();
        return;
      }

      // Terminal input handling is set at creation. Reattach the renderer to a
      // different host only within the same layout.
      if (termState.term && termState.mobile !== this.isMobile) {
        this._destroyTerminal({ preserveInput: true });
      }
      var self = this;
      termState.paneReset = false;
      if (termState.term) {
        var term = termState.term;
        this._applyTerminalRenderer();
        // Keep the old rows hidden until xterm renders the reset. The fit addon
        // still needs to measure the terminal while old writes drain.
        term.element.style.visibility = 'hidden';
        if (term.element.parentNode !== container) {
          this._bindTerminalHistoryHost(container);
          container.textContent = '';
          container.appendChild(term.element);
        }
        this._queueTerminalReset(term, function() {
          return self._terminalSeq === seq && self.terminalOpen && termState.term === term;
        }, { type: 'reset' }, { restoreTheme: true });
      } else {
        this._createTerminal(container);
      }

      termState.resizeObserver = new ResizeObserver(function() {
        clearTimeout(termState.resizeTimer);
        // Let the phone toolbar and software keyboard settle before resizing the shared pane.
        termState.resizeTimer = setTimeout(function() {
          termState.resizeTimer = null;
          self._measureTerminalStatusClearance();
          self.refitTerminal();
        }, termState.mobile ? 220 : 100);
      });
      termState.resizeObserver.observe(container);

      var streamSeq = termState.streamSeq;
      requestAnimationFrame(function() {
        if (!termState.term || !self.terminalOpen || self._terminalSeq !== seq) return;
        if (!termState.paneReset) termState.fit.fit();
        // A permission toggle before this frame already opened the stream.
        if (termState.streamSeq !== streamSeq) return;
        self._connectWs(seq);
      });
    },

    _createTerminal(container) {
      container.textContent = '';
      var fit = new termState.FitAddon();
      var term = new termState.Terminal({
        theme: this._getTerminalTheme(),
        fontSize: 13,
        fontFamily: "'JetBrains Mono', monospace",
        cursorBlink: this.terminalRW,
        disableStdin: this.isMobile,
        scrollback: 5000,
        allowProposedApi: true,
      });
      term.loadAddon(fit);
      term.loadAddon(new termState.Unicode11Addon());
      term.unicode.activeVersion = '11';
      term.open(container);
      // tmux answers supported queries; xterm replies would become agent input.
      // Unknown OSC 4 palette queries remain unanswered in control mode.
      var paneStream = () => this.outputSubject()?.kind !== 'automation';
      var swallow = function() { return paneStream(); };
      [
        { final: 'c' }, { prefix: '>', final: 'c' },
        { final: 'n' }, { prefix: '?', final: 'n' },
        { intermediates: '$', final: 'p' }, { prefix: '?', intermediates: '$', final: 'p' },
      ].forEach(function(id) { term.parser.registerCsiHandler(id, swallow); });
      term.parser.registerDcsHandler({ intermediates: '$', final: 'q' }, swallow);
      [4, 10, 11, 12].forEach(function(code) {
        term.parser.registerOscHandler(code, function(data) {
          if (!paneStream()) return false;
          var specs = data.split(';');
          if (code === 4) {
            if (!specs.length || specs.length % 2 !== 0) return false;
            specs = specs.filter(function(_, i) { return i % 2 === 1; });
          }
          return specs.every(function(spec) { return spec === '?'; });
        });
      });
      // Desktop ticket sessions forward Escape to the agent. Other terminals
      // use it to release control without closing the surrounding view.
      var self = this;
      term.attachCustomKeyEventHandler(function(e) {
        if (e.type !== 'keydown' || e.key !== 'Escape' || !self.terminalRW || self.desktopSessionActive?.()) return true;
        e.preventDefault();
        e.stopPropagation();
        self.toggleTerminalRW();
        return false;
      });
      termState.term = term;
      termState.mobile = this.isMobile;
      this._bindTerminalHistory(term);
      this._bindTerminalHistoryHost(container);
      this._setTerminalInput(false);
      termState.fit = fit;
      termState.renderer = null;
      this._applyTerminalRenderer();
      // Only the desktop chat button needs clearance. Don't observe the phone
      // grid while xterm resizes it to fit the host.
      if (!termState.mobile) {
        // Unlike term.onResize, this runs after layout and also sees cell height changes.
        termState.screenObserver = new ResizeObserver(() => {
          if (termState.term === term) this._measureTerminalStatusClearance();
        });
        var screen = term.element?.querySelector('.xterm-screen');
        if (screen) termState.screenObserver.observe(screen);
      }
    },

    // Called when a terminal opens. A retained terminal changes renderer only
    // when the preference changed; xterm returns to DOM when WebGL is disposed.
    _applyTerminalRenderer() {
      var mode = this.terminalRenderer === 'dom' || !termState.WebglAddon ? 'dom' : 'auto';
      if (!termState.term || termState.renderer === mode) return;
      termState.renderer = mode;
      if (mode === 'dom') {
        var addon = termState.webgl;
        termState.webgl = null;
        try { addon?.dispose(); } catch (e) {}
        return;
      }
      termState.webglRetried = false;
      this._loadWebgl();
    },

    // Must run after open(). Returns false when the DOM renderer stays active.
    _loadWebgl() {
      if (!termState.WebglAddon || !termState.term || termState.renderer === 'dom') return false;
      var self = this;
      try {
        var addon = new termState.WebglAddon();
        addon.onContextLoss(function() { self._onWebglContextLoss(addon); });
        termState.term.loadAddon(addon);
        termState.webgl = addon;
        return true;
      } catch (e) {
        console.warn('webgl renderer unavailable, using DOM renderer:', e);
        return false;
      }
    },

    // A lost context is recoverable, and the terminal outlives navigation, so
    // giving up on the first loss would pin the page to the DOM renderer for the
    // rest of its life. One retry only: retrying every loss would spin.
    _onWebglContextLoss(addon) {
      addon.dispose();
      if (termState.webgl !== addon) return;
      termState.webgl = null;
      // Renderers can measure cells differently, and the host size does not change.
      var term = termState.term;
      requestAnimationFrame(() => {
        if (termState.term === term) this.refitTerminal();
      });
      if (termState.webglRetried || !this._loadWebgl()) {
        console.warn('webgl context lost, using DOM renderer');
        return;
      }
      termState.webglRetried = true;
    },

    _setTerminalInput(ready) {
      var term = termState.term;
      if (!term) return;
      var mobile = this.isMobile || termState.mobile;
      var textarea = term.textarea;
      var readinessBlur = mobile && ready && textarea?.readOnly && document.activeElement === textarea;
      // xterm 6 changes the textarea's readOnly state when disableStdin changes.
      // Blur a connecting tap before enabling input so the socket cannot open the keyboard.
      if (mobile && textarea && (!ready || textarea.readOnly)) term.blur();
      term.options.disableStdin = mobile && !ready;
      if (readinessBlur) this.mobileTerminalInputReady();
      // A reused terminal keeps the cursor of whatever mode built it, and
      // terminalRW resets to false on ticket switch and detail close.
      term.options.cursorBlink = this.terminalRW && (!mobile || ready);
    },

    _connectWs(seq) {
      if (this._terminalSeq !== seq || !this.terminalOpen || !termState.term) return;
      const subject = this.outputSubject();
      if (!this._terminalOwnerCurrent() || !this.executionActive(subject)) return this.closeTerminal();
      this.cancelTerminalSuspend();
      var streamSeq = ++termState.streamSeq;
      termState.moreHistory = false;
      this._cancelTerminalHistoryGesture();
      this.terminalConnected = false;
      this._setTerminalInput(false);
      if (termState.inputDisposable) {
        termState.inputDisposable.dispose();
        termState.inputDisposable = null;
      }
      // Whoever asked for a stream gets exactly one. Without this, a read-write
      // toggle landing before _connectTerminal's requestAnimationFrame orphans
      // the socket it opened, and its kontora-view session outlives the page.
      if (termState.ws) {
        var previous = termState.ws;
        termState.ws = null;
        previous.close();
      }
      var self = this;
      var term = termState.term;
      var rw = this.terminalRW;
      const server = this.isServer(subject);
      const subjectKey = this.terminalSubjectKey;
      // Received frames survive socket closure, but not a new stream or navigation.
      const ownsStream = () => self._terminalSeq === seq && self.terminalOpen
        && termState.streamSeq === streamSeq && termState.term === term;
      const ownsOutput = () => ownsStream() && self._terminalOwnerCurrent(subjectKey);
      const current = () => termState.ws === ws && ownsOutput();
      var paneStream = subject.kind !== 'automation';
      // A retained pane grid can belong to a peer. Ask for this host's size so
      // the server does not snapshot once for the URL and again on open.
      var host = paneStream ? this._terminalHostDimensions() : null;
      var cols = host ? host.cols : term.cols;
      var rows = host ? host.rows : term.rows;
      termState.requestedDimensions = { cols: cols, rows: rows };
      var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
      const path = server ? this.ticketURL(subject, '/terminal')
        : paneStream ? '/ws/terminal/' + encodeURIComponent(subject.id)
        : '/ws/automations/' + encodeURIComponent(subject.id) + '/' + subject.n;
      var url = proto + '//' + location.host + path
        + '?cols=' + cols + '&rows=' + rows + (paneStream ? '&stream=pane' : '') + (rw ? '&rw=1' : '');
      var ws = new WebSocket(url);
      ws.binaryType = 'arraybuffer';
      termState.ws = ws;
      let pendingReset = null;
      let offset = 0;
      ws.onmessage = function(e) {
        if (!current()) return ws.close();
        if (typeof e.data === 'string') {
          var frame;
          try { frame = JSON.parse(e.data); } catch (err) { return; }
          if (!frame || frame.type !== 'reset' || !Number.isInteger(frame.cols) || frame.cols < 1
            || !Number.isInteger(frame.rows) || frame.rows < 1) return;
          termState.paneReset = true;
          const { cols, rows, more, bytes = 0 } = frame;
          if (pendingReset || !Number.isSafeInteger(bytes) || bytes < 0) return ws.close();
          if (!bytes) return self._queueTerminalReset(term, ownsOutput, { type: 'reset', cols, rows });
          // CAN ends any partial UTF-8 or escape sequence. RIS resets xterm in
          // the same write as the snapshot, so no frame can show a blank grid.
          const snapshot = new Uint8Array(bytes + 3);
          snapshot.set([0x18, 0x1b, 0x63]);
          pendingReset = { type: 'reset', cols, rows, more, snapshot };
          offset = 3;
        } else if (pendingReset) {
          const { snapshot } = pendingReset;
          if (offset + e.data.byteLength > snapshot.length) return ws.close();
          snapshot.set(new Uint8Array(e.data), offset);
          offset += e.data.byteLength;
          if (offset === snapshot.length) {
            self._queueTerminalReset(term, ownsOutput, pendingReset);
            pendingReset = null;
          }
        } else {
          queueTerminalFrame(term, ownsOutput, new Uint8Array(e.data));
        }
      };
      ws.onopen = function() {
        if (!current()) return ws.close();
        if (ws.readyState !== WebSocket.OPEN) return;
        self.terminalConnected = true;
        self.terminalError = null;
        if (!paneStream) termState.fit.fit();
        // The pane server owns the grid; attach streams use the local terminal size.
        var dimensions = paneStream ? self._terminalHostDimensions() : termState.fit.proposeDimensions();
        if (dimensions && (dimensions.cols !== cols || dimensions.rows !== rows)) {
          ws.send(JSON.stringify({ type: 'resize', cols: dimensions.cols, rows: dimensions.rows }));
          termState.requestedDimensions = dimensions;
        }
        if (paneStream && rw !== self.terminalRW) ws.send(JSON.stringify({ type: 'mode', rw: self.terminalRW }));
        // A socket callback cannot open the keyboard. Input starts with a later tap.
        self._setTerminalInput(self.terminalRW);
        if (globalThis.document?.hidden) self.scheduleTerminalSuspend();
      };
      var disconnected = function() {
        if (!ownsStream() || termState.ws !== ws) return;
        if (self.outputSubjectKey() !== subjectKey) return self.closeTerminal();
        self.cancelTerminalSuspend();
        termState.ws = null;
        self._cancelTerminalHistoryGesture();
        self.terminalConnected = false;
        self.terminalError = terminalDisconnected;
        if (self.isMobile || termState.mobile) self.mobileResetTerminalInput();
        if (self.isMobile || termState.mobile || server) self.terminalRW = false;
        self._setTerminalInput(false);
        if (termState.inputDisposable) {
          termState.inputDisposable.dispose();
          termState.inputDisposable = null;
        }
        ws.close();
      };
      ws.onclose = disconnected;
      ws.onerror = disconnected;
      if (rw || paneStream) {
        termState.inputDisposable = term.onData(function(data) {
          if (!current() || !self.terminalRW || !self.terminalConnected || ws.readyState !== WebSocket.OPEN) return;
          const frame = JSON.stringify({ type: 'input', data: data });
          const attempt = guardedTerminalInput;
          if (!attempt) {
            ws.send(frame);
            return;
          }
          if (attempt.term !== term || attempt.ws !== ws || attempt.result !== 'blocked' || !attempt.current()) return;
          if (attempt.bracketedPaste !== null && data !== attempt.bracketedPaste) {
            attempt.result = 'multiline-unavailable';
            return;
          }
          try {
            ws.send(frame);
            attempt.result = 'queued';
          } catch (e) {}
        });
      }
    },

    // Ends the stream and its listeners but keeps the terminal, so returning to
    // it costs no Terminal construction and no new WebGL context. _terminalSeq is
    // left alone: cancelling an in-flight openTerminal is the caller's call.
    _disconnectStream({ preserveInput = false } = {}) {
      this.cancelTerminalSuspend();
      termState.streamSeq++;
      this._cancelTerminalHistoryGesture();
      if (!preserveInput && (this.isMobile || termState.mobile)) {
        this.mobileResetTerminalInput();
        this.terminalRW = false;
      }
      this._setTerminalInput(false);
      this.terminalConnected = false;
      clearTimeout(termState.resizeTimer);
      termState.resizeTimer = null;
      if (termState.resizeObserver) {
        termState.resizeObserver.disconnect();
        termState.resizeObserver = null;
      }
      if (termState.inputDisposable) {
        termState.inputDisposable.dispose();
        termState.inputDisposable = null;
      }
      if (termState.ws) {
        var ws = termState.ws;
        termState.ws = null;
        ws.close();
      }
    },

    _unbindTerminalHistory() {
      this._bindTerminalHistoryHost(null);
      termState.historyHostListeners = [];
      termState.historyDisposables.forEach(disposable => disposable.dispose());
      termState.historyDisposables = [];
    },

    _destroyTerminal(options = {}) {
      this._disconnectStream(options);
      this._unbindTerminalHistory();
      termState.resetRenderDisposable?.dispose();
      termState.resetRenderDisposable = null;
      termState.historyReady = false;
      termState.historyPublished = null;
      this.terminalBufferType = null;
      this.terminalHasHistory = false;
      this.terminalHistoryReviewing = false;
      this.terminalHistoryNotice = '';
      if (termState.term) {
        var term = termState.term;
        // xterm parses queued writes asynchronously. Give pending writes a turn before disposing their renderer.
        requestAnimationFrame(function() {
          setTimeout(function() { try { term.dispose(); } catch (e) {} }, 0);
        });
      }
      termState.screenObserver?.disconnect();
      termState.screenObserver = null;
      this.terminalStatusClearance = 0;
      termState.term = null;
      termState.fit = null;
      termState.webgl = null;
      termState.renderer = null;
      termState.mobile = false;
    },

    closeTerminal() {
      // The board can report an offline server before the socket closes. Keep
      // Retry available when the server returns, even if onclose never runs.
      if (this.terminalOpen && !this._terminalOwnerCurrent()) {
        if (this.terminalSubjectKey === this.outputSubjectKey()) this.terminalError = terminalDisconnected;
        this.terminalRW = false;
      }
      backgroundSession = null;
      this._terminalSeq++;
      this._terminalOpening = false;
      this._disconnectStream();
      if (termState.term?.element) termState.term.element.style.visibility = 'hidden';
      // Reopening a retained terminal queues a reset, which makes history ready again.
      termState.historyReady = false;
      termState.historyPublished = null;
      this.terminalOpen = false;
      this.terminalStatusClearance = 0;
      this.terminalConnected = false;
      this.terminalSubjectKey = null;
      this.terminalBufferType = null;
      this.terminalHasHistory = false;
      this.terminalHistoryReviewing = false;
      this.terminalHistoryNotice = '';
    },

    setTerminalRW(enabled) {
      if (this.terminalOpen && !this._terminalOwnerCurrent()) return this.closeTerminal();
      if (enabled && this.serverOffline(this.outputSubject())) return;
      this._cancelTerminalHistoryGesture();
      if (!enabled && (this.isMobile || termState.mobile)) this.mobileResetTerminalInput();
      if (this.terminalRW === enabled) return;
      this.terminalRW = enabled;
      termState.inputSeq++;
      if (!this.terminalOpen || !termState.term) return;
      const ws = termState.ws;
      if (this.outputSubject()?.kind !== 'automation' && ws && ws.readyState <= WebSocket.OPEN) {
        if (this.terminalConnected) ws.send(JSON.stringify({ type: 'mode', rw: enabled }));
        this._setTerminalInput(enabled && this.terminalConnected);
        return;
      }
      this._connectWs(this._terminalSeq);
    },

    toggleTerminalRW() {
      this.setTerminalRW(!this.terminalRW);
    },

    // Null while the host is hidden or collapsed.
    _terminalHostDimensions() {
      var el = termState.term?.element;
      if (!termState.fit || !el || !el.clientWidth || !el.clientHeight) return null;
      return termState.fit.proposeDimensions() || null;
    },

    refitTerminal() {
      if (!termState.term || !termState.fit || !this.terminalOpen || !this._terminalOwnerCurrent()) return;
      var dimensions = this._terminalHostDimensions();
      if (!dimensions) return;
      var automation = this.outputSubject()?.kind === 'automation';
      // Peer snapshots change the shared grid, not this viewer's requested size.
      var previous = automation ? termState.term : termState.requestedDimensions;
      if (!dimensions || (dimensions.cols === previous?.cols && dimensions.rows === previous?.rows)) return;
      if (automation) termState.fit.fit();
      if (termState.ws && termState.ws.readyState === WebSocket.OPEN) {
        termState.ws.send(JSON.stringify({ type: 'resize', cols: dimensions.cols, rows: dimensions.rows }));
        termState.requestedDimensions = dimensions;
      }
    },

    _getTerminalTheme() {
      var s = getComputedStyle(document.documentElement);
      return { background: this._cssVar('--surface-deep', s), foreground: this._cssVar('--tx', s), cursor: this._cssVar('--accent', s), selectionBackground: this._cssVar('--surface-700', s) };
    },

    _applyTerminalTheme() {
      if (!termState.term) return;
      termState.term.options.theme = this._getTerminalTheme();
    },
  };
}
