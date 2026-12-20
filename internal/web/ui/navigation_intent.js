import { loadScreen } from './screens.js';

function canWarm(app) {
  const { connection, onLine } = navigator;
  return !app._appDestroyed && !app.loading && !app.needsAuth && !app._dragging && !document.hidden &&
    onLine !== false && !connection?.saveData && !['slow-2g', '2g', '3g'].includes(connection?.effectiveType);
}

// A card can contain links and menu buttons that don't open its session.
function control(target) {
  return target?.closest?.('[data-warm], button, a, .card-menu');
}

// The router and the terminal loader share these imports with the eventual click.
// Only the click can start a private read or attach a terminal.
export function bindNavigationIntent(app) {
  let pending;

  function cancel() {
    if (!pending) return;
    clearTimeout(pending.timer);
    pending = null;
  }

  function warm(asset) {
    const loading = asset === 'terminal' ? app._loadTerminalAssets() : loadScreen(asset);
    void loading?.catch(() => {});
  }

  function start(event) {
    const el = control(event.target);
    const asset = el?.dataset.warm;
    if (event.type === 'pointerover') {
      if (!asset || event.pointerType === 'touch' || event.buttons || control(event.relatedTarget) === el) return;
    }
    cancel();
    const touch = event.type === 'pointerdown';
    if (touch && (event.pointerType !== 'touch' || event.button !== 0 || !event.isPrimary)) return;
    if (!asset || el.disabled || asset === app.currentView || !canWarm(app)) return;
    if (event.type === 'focusin') {
      if (el.matches(':focus-visible')) warm(asset);
      return;
    }
    const navigation = app._navigationSeq;
    // Give the browser time to cancel a touch that starts a scroll.
    const timer = setTimeout(() => {
      if (pending?.timer !== timer) return;
      pending = null;
      if (navigation !== app._navigationSeq || !el.isConnected || el.disabled || el.dataset.warm !== asset) return;
      if (canWarm(app)) warm(asset);
    }, touch ? 60 : 100);
    pending = { el, timer };
  }

  function leave(event) {
    if (pending && control(event.relatedTarget) !== pending.el) cancel();
  }

  const listeners = {
    pointerover: start, pointerdown: start, focusin: start, pointerout: leave,
    pointercancel: cancel, pointerup: cancel, blur: cancel, pagehide: cancel,
  };
  for (const [type, handler] of Object.entries(listeners)) window.addEventListener(type, handler);
  return {
    cancel,
    dispose() {
      cancel();
      for (const [type, handler] of Object.entries(listeners)) window.removeEventListener(type, handler);
    },
  };
}
