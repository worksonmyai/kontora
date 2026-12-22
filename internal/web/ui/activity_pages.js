// Page boundaries use positions in the full transcript. Prepending events must
// not move every command into a different Alpine scope.
const pageSize = 50;

function sameRow(a, b) {
  if (a === b) return true;
  if (!a || !b || a.ev !== b.ev || a.key !== b.key) return false;
  const keys = Object.keys(a);
  if (keys.length !== Object.keys(b).length) return false;
  return keys.every(key => {
    if (key === 'tools') return a.tools.length === b.tools.length && a.tools.every((row, i) => sameRow(row, b.tools[i]));
    if (key === 'programs') return a.programs.length === b.programs.length && a.programs.every((name, i) => name === b.programs[i]);
    return a[key] === b[key];
  });
}

export function activityList() {
  let previous = new Map();
  return {
    pages: [],
    commandSteps: [],
    virtual: false,
    syncActivityRows(rows) {
      const next = new Map();
      const commands = [];
      for (const row of rows) {
        const key = Math.floor((row.keyIndex ?? row.idx) / pageSize);
        let page = next.get(key);
        if (!page) {
          page = { key, items: [] };
          next.set(key, page);
        }
        if (row.tools && row.count) commands.push(row);
        page.items.push(row);
      }
      // Alpine re-evaluates every binding under an x-for item if its object
      // changes, even when the key stays the same.
      let changed = next.size !== previous.size;
      for (const [key, page] of next) {
        const old = previous.get(key);
        if (old && old.items.length === page.items.length && old.items.every((item, i) => sameRow(item, page.items[i]))) {
          next.set(key, old);
        } else changed = true;
      }
      if (!changed) return;
      previous = next;
      // The initial 200 events can span five pages when the tail is unaligned.
      this.virtual = next.size > 5;
      this.commandSteps = commands;
      this.pages = [...next.values()];
    },
  };
}

export function activityPage(root, onReveal, onHide) {
  let observer;
  const disconnect = () => {
    observer?.disconnect();
    observer = null;
  };
  return {
    spacer: 0,
    watchPage(enabled) {
      if (!enabled) {
        disconnect();
        this.spacer = 0;
        return;
      }
      if (observer || typeof IntersectionObserver === 'undefined') return;
      const el = this.$el;
      // Measure before unmounting: prose wraps differently on each screen and
      // expanded commands can include arbitrary captured output.
      observer = new IntersectionObserver((entries, owner) => {
        if (observer !== owner || !el.isConnected) return;
        const entry = entries.at(-1);
        if (entry.isIntersecting) {
          if (!this.spacer) return;
          this.spacer = 0;
          onReveal?.();
        } else if (entry.boundingClientRect.height && !el.contains(document.activeElement) && !window.getSelection()?.containsNode(el, true)) {
          // A jump to the end of a list can overtake a queued offscreen entry.
          const box = el.getBoundingClientRect();
          const viewport = owner.root?.getBoundingClientRect();
          if (viewport && box.bottom > viewport.top && box.top < viewport.bottom) return;
          onHide?.(box.height);
          this.spacer = box.height;
        }
      }, { root: root || el.closest('.overflow-y-auto'), rootMargin: '1000px 0px' });
      observer.observe(el);
    },
    destroy: disconnect,
  };
}
