// Render a screenful first. Keep each batch mounted because a screen reader
// can move between ticket actions without scrolling the list.
const batchSize = 20;

function sameGroup(before, after) {
  const fields = Object.keys(after);
  return fields.length === Object.keys(before).length && fields.every(key => after[key] === before[key]);
}

export function mobileGroupList() {
  let frame;
  let source;
  let rendered = [];

  function stop() {
    if (frame != null) cancelAnimationFrame(frame);
    frame = null;
    source = null;
  }

  function render(owner, mode) {
    const previous = new Map(rendered.map(group => [group.key, group]));
    let pending = false;
    const groups = source.map(group => {
      const old = previous.get(group.key);
      const shown = old?.rows.length || 0;
      let rows = group.rows;
      // A continuation can put focus on any eligible row in the new page.
      // Only split the first mount, not Show more or a live update.
      const mounting = !shown || old.pending;
      const limit = shown && mode === 'sync' ? shown : shown + batchSize;
      if (mode !== 'all' && mounting && rows.length > 2 * batchSize && rows.length > limit) {
        rows = rows.slice(0, limit);
        pending = true;
      }
      if (old && rows !== old.rows && rows.length === shown && rows.every((ticket, i) => ticket === old.rows[i])) rows = old.rows;
      const next = { ...group, rows, pending: rows.length < group.rows.length };
      return old && sameGroup(old, next) ? old : next;
    });
    if (groups.length !== rendered.length || groups.some((group, i) => group !== rendered[i])) {
      rendered = groups;
      owner.renderedGroups = groups;
    }
    if (!pending) return stop();
    if (frame == null) frame = requestAnimationFrame(() => {
      frame = null;
      render(owner, 'next');
    });
  }

  return {
    renderedGroups: [],
    syncMobileGroups() {
      if (!this.mobileBoardListVisible()) return stop();
      source = this.mobileListGroups();
      render(this, !this.mobileColumnKey || this._mobileListRestore === 'position' ? 'all' : 'sync');
    },
    finishMobileGroups() {
      if (source) render(this, 'all');
    },
    destroy: stop,
  };
}
