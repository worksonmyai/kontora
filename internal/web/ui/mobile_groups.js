import { focusAvailable } from './dialogs.js';

// Keep each batch mounted. A screen reader can move between ticket actions
// without scrolling the list.
const batchSize = 20;

function sameGroup(before, after) {
  const fields = Object.keys(after);
  return fields.length === Object.keys(before).length && fields.every(key => after[key] === before[key]);
}

export function mobileGroupList() {
  let observer;
  let source;
  let rendered = [];

  function stop() {
    observer?.disconnect();
    observer = null;
    source = null;
  }

  function watch(owner) {
    observer?.disconnect();
    const root = owner.$refs.mobileCardList;
    const targets = new Map();
    const current = new IntersectionObserver(entries => {
      if (observer !== current) return;
      const near = new Set();
      for (const { target, isIntersecting } of entries) {
        // Leave the continuation button in place while it has focus.
        if (isIntersecting && !target.parentElement?.querySelector('.mobile-ios-list-link:focus')) near.add(targets.get(target));
      }
      if (near.size) render(owner, { near });
    }, { root, rootMargin: '320px 0px' });
    observer = current;
    owner.$nextTick(() => {
      if (observer !== current) return;
      const lists = root.querySelectorAll('.mobile-ios-groups .mobile-ios-inset');
      rendered.forEach((group, i) => {
        if (!group.pending) return;
        const last = lists[i]?.querySelectorAll('.mobile-ios-row')[group.rows.length - 1];
        if (!last) return;
        targets.set(last, group.key);
        current.observe(last);
      });
    });
  }

  function render(owner, { all, near, reveal } = {}) {
    const previous = new Map(rendered.map(group => [group.key, group]));
    const groups = source.map(group => {
      const old = previous.get(group.key);
      const shown = old?.rows.length || 0;
      let rows = group.rows;
      // A server continuation can put focus on any eligible row in the new page.
      if (!all && reveal !== group.key && (!shown || old.pending) && rows.length > 2 * batchSize) {
        const limit = !shown || near?.has(group.key) ? shown + batchSize : shown;
        if (rows.length > limit) rows = rows.slice(0, limit);
      }
      if (old && rows !== old.rows && rows.length === shown && rows.every((ticket, i) => ticket === old.rows[i])) rows = old.rows;
      const next = { ...group, rows, pending: rows.length < group.rows.length };
      return old && sameGroup(old, next) ? old : next;
    });
    const changed = groups.length !== rendered.length || groups.some((group, i) => group !== rendered[i]);
    if (changed) {
      rendered = groups;
      owner.renderedGroups = groups;
    }
    if (!groups.some(group => group.pending)) return stop();
    if (changed || !observer) watch(owner);
  }

  return {
    renderedGroups: [],
    syncMobileGroups() {
      if (!this.mobileBoardListVisible()) return stop();
      source = this.mobileListGroups();
      const position = this._mobileListRestore;
      // Back usually returns to rows that are still mounted. A deep link or a
      // reordered group may need more rows before scroll and focus can return.
      const mounted = key => rendered.some((group, i) => group.key === source[i]?.key &&
        source[i].rows.slice(0, group.rows.length).some(row => this.ticketKey(row) === key));
      const restoreAll = position && position !== 'start' &&
        (!mounted(position.anchor) || (position.opener && !mounted(position.opener)));
      render(this, { all: !this.mobileColumnKey || restoreAll || typeof IntersectionObserver === 'undefined' });
    },
    finishMobileGroups() {
      if (source) render(this, { all: true });
    },
    revealMobileGroup(group, event) {
      if (!source || !group.pending) return;
      const list = event.currentTarget.closest('ul');
      const next = group.rows.length;
      render(this, { reveal: group.key });
      this.$nextTick(() => {
        if (!list.isConnected) return;
        const added = [...list.querySelectorAll('[data-mobile-ticket-key]')].slice(next);
        (added.find(focusAvailable) || list.previousElementSibling?.querySelector('button'))?.focus();
      });
    },
    destroy: stop,
  };
}
