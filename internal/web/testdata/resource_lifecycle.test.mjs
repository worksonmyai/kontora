import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';
import { boardLastActivity } from '../ui/board_filter_time.js';
import { kontoraDetail } from '../ui/detail.js';
import { DETAIL_FOLLOW_UP } from '../ui/detail_markup/follow_up.js';
import { kontoraMobile } from '../ui/mobile.js';
import { kontoraSources } from '../ui/sources.js';

// Dependency-free DOM double: the lifecycle itself runs the SHIPPED Alpine
// x-data directive and Sortable, not a hand-called imitation of x-init cleanup.
const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const source = (file) => fs.readFileSync(path.join(web, file), 'utf8');

function harness() {
  const frames = new Map(), ticks = [], observers = [], errors = [];
  let frameID = 0;
  class Events {
    listeners = new Map();
    addEventListener(type, cb) {
      if (!this.listeners.has(type)) this.listeners.set(type, new Set());
      this.listeners.get(type).add(cb);
    }
    removeEventListener(type, cb) { this.listeners.get(type)?.delete(cb); }
    dispatchEvent(evt) {
      evt.target ||= this;
      for (const cb of [...(this.listeners.get(evt.type) || [])]) {
        if (typeof cb === 'function') cb(evt); else cb.handleEvent(evt);
      }
      return true;
    }
    count() { return [...this.listeners.values()].reduce((n, set) => n + set.size, 0); }
  }
  const document = new Events();
  class Element extends Events {
    nodeType = 1;
    style = {};
    children = [];
    parentNode = null;
    dataset = {};
    _attrs = new Map();
    scrollWidth = 100; clientWidth = 80; clientLeft = 0; scrollLeft = 0;
    scrollCalls = [];
    scrollHeight = 100; clientHeight = 80; scrollTop = 0;
    constructor(tag = 'div', attrs = {}) {
      super(); this.tagName = this.nodeName = tag.toUpperCase(); this.ownerDocument = document;
      for (const [k, v] of Object.entries(attrs)) this.setAttribute(k, v);
      const classes = new Set((attrs.class || '').split(/\s+/).filter(Boolean));
      this.classList = { add: (x) => classes.add(x), remove: (x) => classes.delete(x), contains: (x) => classes.has(x) };
    }
    get attributes() { return [...this._attrs].map(([name, value]) => ({ name, value })); }
    get parentElement() { return this.parentNode; }
    get firstElementChild() { return this.children[0] || null; }
    get firstChild() { return this.firstElementChild; }
    set innerHTML(value) { this.children.slice().forEach((c) => c.remove()); this._html = value; }
    get innerHTML() { return this._html || ''; }
    get nextElementSibling() { return this.parentNode?.children[this.parentNode.children.indexOf(this) + 1] || null; }
    get nextSibling() { return this.nextElementSibling; }
    get previousElementSibling() { return this.parentNode?.children[this.parentNode.children.indexOf(this) - 1] || null; }
    get isConnected() { return this === document.documentElement || !!this.parentNode?.isConnected; }
    setAttribute(k, v) {
      this._attrs.set(k, String(v)); if (k === 'id') this.id = v;
      if (k.startsWith('data-')) this.dataset[k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = String(v);
    }
    getAttribute(k) { return this._attrs.get(k) ?? null; }
    hasAttribute(k) { return this._attrs.has(k); }
    removeAttribute(k) { this._attrs.delete(k); }
    appendChild(n) { return this.insertBefore(n, null); }
    insertBefore(n, ref) {
      n.remove(); const i = ref ? this.children.indexOf(ref) : this.children.length;
      this.children.splice(i, 0, n); n.parentNode = this; return n;
    }
    removeChild(n) { n.remove(); return n; }
    after(n) { this.parentNode.insertBefore(n, this.nextSibling); }
    before(n) { this.parentNode.insertBefore(n, this); }
    replaceWith(n) {
      if (!this.parentNode || n === this) return;
      this.parentNode.insertBefore(n, this);
      this.remove();
    }
    remove() {
      if (!this.parentNode) return;
      const siblings = this.parentNode.children;
      siblings.splice(siblings.indexOf(this), 1); this.parentNode = null;
    }
    contains(n) { return this === n || this.children.some((c) => c.contains(n)); }
    matches(sel) {
      if (sel === '.epic-row:not(.epic-row-add)') return this.classList.contains('epic-row') && !this.classList.contains('epic-row-add');
      if (sel.includes(' ')) {
        const [ancestor, target] = sel.split(/\s+/);
        return this.matches(target) && !!this.parentNode?.closest(ancestor);
      }
      if (sel.startsWith('#')) return this.id === sel.slice(1);
      if (sel.startsWith('.')) return sel.slice(1).split('.').every((c) => this.classList.contains(c));
      if (sel.startsWith('[')) {
        const attr = sel.slice(1, -1);
        const equal = /^([^=]+)="([^"]*)"$/.exec(attr);
        if (equal) return this.getAttribute(equal[1]) === equal[2];
        if (attr.startsWith('data-')) return attr.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase()) in this.dataset;
        return this.hasAttribute(attr);
      }
      return this.tagName.toLowerCase() === sel.toLowerCase();
    }
    closest(sel) { return this.matches(sel) ? this : this.parentNode?.closest(sel) || null; }
    querySelectorAll(sel) {
      const out = [];
      for (const c of this.children) { if (c.matches(sel)) out.push(c); out.push(...c.querySelectorAll(sel)); }
      return out;
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    getElementsByTagName(tag) { return this.querySelectorAll(tag); }
    getBoundingClientRect() { return { top: 0, left: 0, right: 80, bottom: 80, width: 80, height: 80 }; }
    getClientRects() {
      for (let el = this; el; el = el.parentNode) if (el.style.display === 'none') return [];
      return this.isConnected ? [this.getBoundingClientRect()] : [];
    }
    scrollBy(options) {
      this.scrollCalls.push({ ...options });
      this.scrollLeft = Math.max(0, Math.min(this.scrollWidth - this.clientWidth, this.scrollLeft + (options.left || 0)));
      this.scrollTop += options.top || 0;
    }
    cloneNode(deep) {
      const n = new Element(this.tagName, Object.fromEntries(this._attrs));
      n.dataset = { ...this.dataset };
      if (deep) this.children.forEach((c) => n.appendChild(c.cloneNode(true)));
      if (this.content) n.content = this.content.cloneNode(deep);
      return n;
    }
  }
  document.documentElement = new Element('html');
  document.body = new Element('body'); document.documentElement.appendChild(document.body);
  document.createElement = (tag) => new Element(tag);
  document.importNode = (node, deep) => node.cloneNode(deep);
  document.querySelectorAll = (sel) => document.documentElement.querySelectorAll(sel);
  document.querySelector = (sel) => document.querySelectorAll(sel)[0] || null;
  document.getElementById = (id) => document.querySelector('#' + id);
  document.defaultView = { getComputedStyle: (el) => ({ ...el.style, display: 'block', position: 'static', transform: 'none', marginLeft: '0', marginRight: '0' }) };
  class Observer {
    constructor(cb) { this.cb = cb; this.connected = false; observers.push(this); }
    observe() { this.connected = true; }
    disconnect() { this.connected = false; }
    takeRecords() { return []; }
  }
  const window = new Events();
  Object.assign(window, { document, Element, navigator: { userAgent: '' }, getSelection: () => ({ removeAllRanges() {} }), innerWidth: 1200, innerHeight: 800 });
  const ctx = vm.createContext({
    window, document, Element, HTMLElement: Element, ShadowRoot: class {}, MutationObserver: Observer, ResizeObserver: Observer,
    navigator: window.navigator, console: { ...console, warn: (...args) => errors.push(args) },
    setTimeout, clearTimeout, setInterval, clearInterval,
    queueMicrotask: (cb) => ticks.push(cb),
    requestAnimationFrame: (cb) => { frames.set(++frameID, cb); return frameID; },
    cancelAnimationFrame: (id) => frames.delete(id),
    CustomEvent: class { constructor(type, options) { this.type = type; Object.assign(this, options); } },
  });
  window.CustomEvent = ctx.CustomEvent;
  vm.runInContext(source('static/vendor/sortablejs@1.15.7/Sortable.min.js'), ctx);
  vm.runInContext(source('static/vendor/alpinejs@3.17.6/cdn.min.js'), ctx);
  // Do not auto-start the document; initTree/destroyTree below exercise the
  // actual directives without depending on the double's mutation delivery.
  ticks.length = 0;
  ctx.Alpine = window.Alpine;
  ctx.Alpine.magic('nextTick', () => (cb) => ticks.push(cb));
  ctx.boardLastActivity = boardLastActivity;
  const vmSource = file => source(file).replace(/^import .*;\n/gm, '').replaceAll('export function ', 'function ');
  vm.runInContext(vmSource('ui/board.js') + '\n' + vmSource('ui/epics.js'), ctx);
  vm.runInContext(source('ui/activity_command.js').replaceAll('export function ', 'function '), ctx);
  vm.runInContext(source('ui/activity.js').replace(/^import .*;\n/gm, '').replaceAll('export function ', 'function ').replaceAll('export const ', 'const '), ctx);
  vm.runInContext(vmSource('ui/sources.js'), ctx);
  const state = ctx.kontoraBoard();
  Object.assign(state, ctx.kontoraEpics(), ctx.kontoraActivity(), ctx.kontoraSources(), {
    selectedTicket: null, _ticketDetailSeq: 0, detailLoading: false,
    isMobile: false, _rendered: {}, _dirtyCols: {}, _boardInit: true,
    columns: [{ key: 'open', statuses: ['open'] }, { key: 'done', statuses: ['done'] }], paints: [], moves: [], orders: [], flushed: 0,
    renderColumn(key) { this.paints.push(key); },
    renderBoard() { this.columns.forEach((c) => this.renderColumn(c.key)); },
    flushTicketUpdates() { this.flushed++; this._boardDirty = false; },
    moveTask(...args) { this.moves.push(args); }, epicSaveOrder(ids) { this.orders.push(ids); },
  });
  const root = new Element('div', { 'x-data': 'state' });
  document.body.appendChild(root); ctx.state = state;
  ctx.Alpine.initTree(root);
  function mount(expr, dataset = {}, parent = root) {
    const el = new Element('div', { 'x-data': expr }); Object.assign(el.dataset, dataset);
    parent.appendChild(el); ctx.Alpine.initTree(el); return el;
  }
  function destroy(el) { ctx.Alpine.destroyTree(el); el.remove(); }
  function flush() { while (ticks.length) ticks.splice(0).forEach((cb) => cb()); }
  return { ctx, state, root, Element, document, window, mount, destroy, flush, frames, ticks, observers, errors,
    runFrames() { const batch = [...frames.values()]; frames.clear(); batch.forEach((cb) => cb()); },
  };
}

for (const [source, hash] of [
  ['primary', '#/t/same%201'],
  ['server-studio', '#/s/server-studio/t/same%201'],
]) test(`the follow-up link and click both open the ${source} ticket`, () => {
  const h = harness();
  let destination;
  Object.assign(h.state, {
    selectedTicket: { id: 'follow-up', source, follow_up: { ticket: 'same 1' } },
    parseHash: kontoraDetail().parseHash,
    navigateDestination(route) { destination = route; },
  });
  const anchor = DETAIL_FOLLOW_UP.match(/data-follow-up-source>[\s\S]*?<a ([^>]+)>/)[1];
  const link = new h.Element('a', {
    ':href': anchor.match(/:href="([^"]+)"/)[1],
    '@click.prevent': anchor.match(/@click\.prevent="([^"]+)"/)[1],
  });
  h.root.appendChild(link);
  h.ctx.Alpine.initTree(link);
  assert.equal(link.getAttribute('href'), hash);
  link.hash = new URL(link.getAttribute('href'), 'https://board.test/').hash;
  link.dispatchEvent({ type: 'click', preventDefault() {} });
  assert.equal(destination.view, 'board');
  assert.equal(destination.ticketId, 'same 1');
  assert.equal(destination.source || 'primary', source);
  assert.deepEqual(h.errors, []);
});

for (const [source, kind, ticketId, epicId] of [
  ['primary', 'epic', null, 'same'],
  ['folder', 'task', 'same', null],
  ['server-studio', 'epic', 'same', null],
]) test(`Assistant returns to the ${source} ${kind} without browser history`, () => {
  const { mobileOpenAssistant, mobileAssistantBack, mobileAssistantReturnRoute } = kontoraMobile();
  const state = Object.assign(kontoraSources(), { mobileOpenAssistant, mobileAssistantBack, mobileAssistantReturnRoute,
    isMobile: true, navigateDestination: route => route, _traverseMobileParent: () => false });
  state.mobileAssistantContext = state.mobileOpenAssistant({ id: 'same', kind, source }).assistantTicket;
  assert.deepEqual(state.mobileAssistantBack(), { view: 'board', ticketId, epicId, source, replace: true });
});

function start(h, list, card) {
  const s = h.ctx.Sortable.get(list);
  s._prepareDragStart({ target: card, clientX: 0, clientY: 0, type: 'mousedown', button: 0 }, null, card);
  s._onDragStart({ type: 'mousedown', clientX: 0, clientY: 0 }, true);
  s._dragStarted(true, { type: 'dragstart' });
  return s;
}

test('shipped Alpine x-data owns each board Sortable through repeated replacement', () => {
  const h = harness();
  const baseline = h.document.count();
  for (let i = 0; i < 40; i++) {
    const old = h.mount("boardSortableOwner('open')", { dropStatus: 'open' }); old.id = 'col-open';
    const raw = h.ctx.Sortable.get(old);
    assert.ok(raw);
    const replacement = h.mount("boardSortableOwner('open')", { dropStatus: 'open' }); replacement.id = 'col-open';
    const marker = h.state._rendered.open = { replacement: true };
    const paints = h.state.paints.length;
    h.destroy(old); h.ctx.Alpine.destroyTree(old); // idempotent
    assert.equal(h.state._rendered.open, marker, 'old teardown must not clear replacement cache');
    assert.equal(raw.el, null);
    assert.ok(h.ctx.Sortable.get(replacement), 'old owner must not look up replacement by id');
    h.flush();
    assert.equal(h.state.paints.length, paints + 1, 'only the live replacement paints on nextTick');
    h.destroy(replacement);
    assert.equal(h.document.count(), baseline, 'Sortable global plugin listeners are released');
  }
  assert.deepEqual(h.errors, []);
});

test('chosen-but-not-started teardown is idempotent and clears pending source handlers', () => {
  const h = harness();
  const baseline = h.document.count();
  const list = h.mount("boardSortableOwner('open')", { dropStatus: 'open' });
  const owner = h.ctx.Alpine.$data(list);
  const card = new h.Element(); card.dataset.ticketId = 'ticket'; list.appendChild(card);
  const raw = h.ctx.Sortable.get(list);
  raw._prepareDragStart({ target: card, clientX: 0, clientY: 0, type: 'mousedown', button: 0 }, null, card);
  assert.equal(card.classList.contains('sortable-chosen'), true);
  assert.equal(h.ctx.Sortable.active, undefined);
  h.destroy(list); owner.destroy(); owner.destroy();
  assert.equal(raw.el, null);
  assert.equal(card.classList.contains('sortable-chosen'), false);
  assert.equal(h.document.count(), baseline);
  assert.deepEqual(h.state.moves, []);
  assert.deepEqual(h.errors, []);
});

test('destroying a drag destination cancels without posting and releases source/global state', () => {
  const h = harness();
  const from = h.mount("boardSortableOwner('open')", { dropStatus: 'open' }); from.id = 'col-open';
  const to = h.mount("boardSortableOwner('done')", { dropStatus: 'done' }); to.id = 'col-done';
  const card = new h.Element(); card.dataset.ticketId = 'ticket'; from.appendChild(card);
  const s = start(h, from, card);
  assert.equal(h.state._dragging, true);
  h.state._renderHeld = true; h.state._boardDirty = true;
  to.appendChild(card);
  h.destroy(to);
  assert.equal(h.ctx.Sortable.active, null);
  assert.equal(h.ctx.Sortable.dragged, null);
  assert.equal(h.state._dragging, false);
  assert.equal(h.state._renderHeld, false);
  assert.equal(h.state.flushed, 1);
  assert.equal(card.classList.contains('sortable-chosen'), false);
  assert.equal(card.classList.contains('sortable-ghost'), false);
  assert.deepEqual(h.state.moves, []);
  assert.equal(h.state._dirtyCols.open, true);
  // A queued/stale end callback must remain harmless after cancellation.
  s.options.onEnd({ item: card, from, to });
  assert.deepEqual(h.state.moves, []);
  assert.ok(h.state.paints.includes('open'));
  h.destroy(from);
  assert.deepEqual(h.errors, []);
});

test('overflow owners cancel frames, observers and global listeners for both axes', () => {
  for (const axis of ['x', 'y']) {
    const h = harness();
    const baseline = h.window.count();
    for (let i = 0; i < 40; i++) {
      const list = new h.Element('div', { 'x-ref': 'colList', 'x-data': "boardSortableOwner('open')" });
      list.dataset.dropStatus = 'open';
      const owner = new h.Element('div', { 'x-data': `boardOverflowOwner('${axis}')` });
      owner.appendChild(list);
      h.root.appendChild(owner); h.ctx.Alpine.initTree(owner);
      assert.equal(h.frames.size, 1);
      h.runFrames();
      const data = h.ctx.Alpine.$data(owner);
      assert.equal(axis === 'x' ? data.hasOverflowRight : data.overflowBottom, true);
      h.window.dispatchEvent({ type: 'resize' });
      h.window.dispatchEvent({ type: 'resize' });
      assert.equal(h.frames.size, 1, 'bursts coalesce into one measure');
      const resourceObservers = h.observers.filter((o) => o.connected);
      const pending = [...h.frames.values()];
      h.destroy(owner); h.ctx.Alpine.destroyTree(owner);
      assert.equal(h.frames.size, 0);
      assert.equal(h.window.count(), baseline);
      assert.ok(resourceObservers.every((o) => !o.connected));
      // Even a callback already delivered by the browser cannot reschedule or
      // read geometry on the detached list after destroy.
      const measured = axis === 'x' ? owner : list;
      Object.defineProperty(measured, axis === 'x' ? 'scrollWidth' : 'scrollHeight', { get() { throw new Error('detached measure'); } });
      pending.forEach((cb) => cb()); resourceObservers.forEach((o) => o.cb());
      assert.equal(h.frames.size, 0);
    }
    assert.deepEqual(h.errors, []);
  }
});

function epicList(h, key, ids) {
  const owner = new h.Element('div', { 'x-data': '{ g: { rows: [] } }' });
  const list = new h.Element('div', { 'x-data': 'epicSortableOwner()', 'data-epic-group': key });
  const template = new h.Element('template', { 'x-for': 'r in g.rows', ':key': 'r.id' });
  template.content = new h.Element('fragment');
  template.content.appendChild(new h.Element('div', { class: 'epic-row', ':data-child-id': 'r.id' }));
  const addRow = new h.Element('div', { class: 'epic-row epic-row-add' });
  list.appendChild(template); list.appendChild(addRow);
  owner.appendChild(list); h.root.appendChild(owner); h.ctx.Alpine.initTree(owner);
  const data = h.ctx.Alpine.$data(owner);
  function update(ids) {
    data.g = { key, rows: ids.map((id, i) => ({ id, ord: i + 1 })) };
    h.flush();
  }
  update(ids);
  return { owner, list, template, addRow, update,
    row: id => list.querySelector(`[data-child-id="${id}"]`),
    ids: () => list.children.flatMap(row => row.dataset.childId ? [row.dataset.childId] : []),
  };
}

for (const removed of ['destination', 'source']) {
  test(`destroying an epic drag ${removed} restores surviving x-for rows without posting`, () => {
    const h = harness();
    const from = epicList(h, 'open', ['child']);
    const to = epicList(h, 'done', ['stay']);
    const card = from.row('child'), stay = to.row('stay');
    const s = start(h, from.list, card);
    assert.equal(h.state.epicDragging, true);
    to.list.insertBefore(card, stay);
    const retired = removed === 'source' ? from : to;
    const survivor = retired === from ? to : from;
    retired.owner.remove(); h.destroy(retired.owner);
    assert.equal(h.state.epicDragging, false);
    assert.equal(survivor.template.nextElementSibling, removed === 'source' ? stay : card);
    assert.deepEqual(survivor.ids(), removed === 'source' ? ['stay'] : ['child']);
    s.options.onEnd({ item: card, from: from.list, to: to.list });
    assert.deepEqual(h.state.moves, []);
    assert.deepEqual(h.state.orders, []);
    h.destroy(survivor.owner);
    assert.deepEqual(h.errors, []);
  });
}

test('normal epic reorder reads the drop order then restores Alpine-owned DOM', () => {
  const h = harness();
  const group = epicList(h, 'open', ['a', 'b']);
  const { list, template, addRow } = group;
  const a = group.row('a'), b = group.row('b');
  const s = start(h, list, a);
  list.insertBefore(b, a);
  s._onDrop({ type: 'mouseup', cancelable: false, preventDefault() {}, stopPropagation() {} });
  assert.deepEqual(h.state.orders.map((ids) => [...ids]), [['b', 'a']]);
  assert.equal(template.nextElementSibling, a);
  assert.equal(a.nextElementSibling, b);
  assert.equal(b.nextElementSibling, addRow);
  assert.equal(h.state.epicDragging, false);
  assert.deepEqual(h.state.moves, []);
  // The acknowledged order should move the same keyed nodes.
  group.update(['b', 'a']);
  assert.equal(template.nextElementSibling, b);
  assert.equal(b.nextElementSibling, a);
  h.destroy(group.owner);
  assert.deepEqual(h.errors, []);
});

test('an epic drop across groups moves status without saving an order', () => {
  const h = harness();
  const from = epicList(h, 'open', ['child']);
  const to = epicList(h, 'done', ['stay']);
  const row = from.row('child');
  const s = start(h, from.list, row);
  to.list.insertBefore(row, to.row('stay'));
  s._onDrop({ type: 'mouseup', cancelable: false, preventDefault() {}, stopPropagation() {} });
  assert.equal(from.row('child'), row);
  assert.deepEqual(to.ids(), ['stay']);
  assert.equal(h.state.epicDragging, false);
  assert.deepEqual(h.state.moves, [['child', 'done']]);
  assert.deepEqual(h.state.orders, []);
  h.destroy(to.owner); h.destroy(from.owner);
  assert.deepEqual(h.errors, []);
});

for (const updatedOrder of [['child', 'arrived-during-drag'], ['arrived-during-drag', 'child']]) {
  test(`epic cancellation keeps live row order and add rows after a stream update: ${updatedOrder}`, () => {
    const h = harness();
    const from = epicList(h, 'open', ['child']);
    const to = epicList(h, 'done', ['stay']);
    const row = from.row('child');
    // Keep the drop target alive and cancel by destroying a third list.
    const other = epicList(h, 'human_review', []);
    start(h, from.list, row);
    assert.equal(h.ctx.Sortable.ghost.hasAttribute('x-ignore'), true);
    assert.equal(row.hasAttribute('x-ignore'), false);
    to.list.insertBefore(row, to.row('stay'));
    from.update(updatedOrder);
    h.destroy(other.owner);
    assert.equal(from.row('child'), row, 'preserves Alpine row identity');
    assert.deepEqual(from.ids(), updatedOrder);
    assert.deepEqual(to.ids(), ['stay']);
    assert.equal(from.list.children.at(-1), from.addRow);
    assert.equal(to.list.children.at(-1), to.addRow);
    assert.equal(h.state.epicDragging, false);
    assert.deepEqual(h.state.moves, []);
    assert.deepEqual(h.state.orders, []);
    h.destroy(to.owner); h.destroy(from.owner);
    assert.deepEqual(h.errors, []);
  });
}

for (const expression of ["boardSortableOwner('open')", 'epicSortableOwner()']) {
test(`shipped Alpine x-if remounts ${expression} without retaining resources`, () => {
  const h = harness();
  const data = h.ctx.Alpine.$data(h.root);
  data.shown = true;
  const gate = new h.Element('template', { 'x-if': 'shown' });
  gate.content = new h.Element('fragment');
  gate.content.appendChild(new h.Element('div', { 'x-data': expression }));
  h.root.appendChild(gate);
  const baseline = h.document.count();
  h.ctx.Alpine.initTree(gate);
  for (let i = 0; i < 40; i++) {
    const list = gate._x_currentIfEl;
    const raw = h.ctx.Sortable.get(list);
    assert.ok(raw);
    data.shown = false; h.flush();
    assert.equal(raw.el, null);
    assert.equal(list.isConnected, false);
    assert.equal(h.document.count(), baseline);
    data.shown = true; h.flush();
    assert.notEqual(gate._x_currentIfEl, list);
  }
  h.destroy(gate);
  assert.equal(h.document.count(), baseline);
  assert.deepEqual(h.errors, []);
});
}

test('cancel source or destination reconciles surviving board DOM from canonical buckets', () => {
  for (const removed of ['source', 'destination']) {
    const h = harness();
    const from = h.mount("boardSortableOwner('open')", { dropStatus: 'open' }); from.id = 'col-open';
    const to = h.mount("boardSortableOwner('done')", { dropStatus: 'done' }); to.id = 'col-done';
    function card(id) { const n = new h.Element(); n.dataset.ticketId = id; return n; }
    const moving = card('moving'), stay = card('stay');
    from.appendChild(moving); to.appendChild(stay);
    const original = h.ctx.kontoraBoard();
    Object.assign(h.state, {
      renderColumn: original.renderColumn,
      _board: { open: [{ id: 'moving' }], done: [{ id: 'stay' }] },
      _rendered: {
        open: { empty: false, ids: ['moving'], sigs: { moving: 'sig' } },
        done: { empty: false, ids: ['stay'], sigs: { stay: 'sig' } },
      },
      isCollapsed: () => false, ticketKey: (t) => t.id,
      _cardSig: () => 'sig', _cardNode: (t) => card(t.id), _sectionSplits: () => [],
    });
    const s = start(h, from, moving);
    to.appendChild(moving);
    // Simulate a detached old layer: cancellation must repair only the live
    // destination/source and not rely on the old node still being in document.
    const gone = removed === 'source' ? from : to;
    gone.remove(); h.ctx.Alpine.destroyTree(gone);
    const surviving = removed === 'source' ? to : from;
    assert.deepEqual(surviving.children.map((c) => c.dataset.ticketId), removed === 'source' ? ['stay'] : ['moving']);
    assert.equal(h.state._dragging, false);
    assert.equal(h.ctx.Sortable.ghost, null);
    assert.equal(h.ctx.Sortable.clone, null);
    assert.equal(h.document.body.querySelector('.sortable-fallback'), null);
    s.options.onEnd({ item: moving, from, to });
    assert.deepEqual(h.state.moves, []);
    h.destroy(surviving);
    assert.deepEqual(h.errors, []);
  }
});

test('undeclared fallback columns and epic groups reject incoming drops', () => {
  const h = harness();
  const board = h.mount("boardSortableOwner('awaiting_data')");
  const boardSortable = h.ctx.Sortable.get(board);
  assert.equal(boardSortable.options.group.checkPut(boardSortable, boardSortable), false);
  const epic = h.mount('epicSortableOwner()', { epicGroup: 'awaiting_data' });
  const epicSortable = h.ctx.Sortable.get(epic);
  assert.equal(epicSortable.options.group.checkPut(epicSortable, epicSortable), false);
  h.destroy(board); h.destroy(epic);
  assert.deepEqual(h.state.moves, []);
  assert.deepEqual(h.errors, []);
});

test('normal board drop still posts exactly once after a cancelled drag', () => {
  const h = harness();
  const from = h.mount("boardSortableOwner('open')", { dropStatus: 'open' });
  const to = h.mount("boardSortableOwner('done')", { dropStatus: 'done' });
  const card = new h.Element(); card.dataset.ticketId = 'ticket'; from.appendChild(card);
  start(h, from, card);
  h.destroy(to);
  const replacement = h.mount("boardSortableOwner('done')", { dropStatus: 'done' });
  const s = start(h, from, card);
  replacement.appendChild(card);
  s._onDrop({ type: 'mouseup', cancelable: false, preventDefault() {}, stopPropagation() {} });
  assert.deepEqual(h.state.moves, [['ticket', 'done']]);
  assert.equal(h.state._dragging, false);
  h.destroy(from); h.destroy(replacement);
  assert.deepEqual(h.errors, []);
});

// Drain Alpine's promises and scheduler; captured callbacks would miss watcher disposal and input races.
async function settle(h) {
  for (let i = 0; i < 4; i++) { await Promise.resolve(); h.flush(); }
}

function ribbon(h, stages = ['plan', 'build', 'ship']) {
  const root = new h.Element('div', { 'x-data': 'stageRibbonOwner()' });
  const stagesBox = new h.Element('div', { class: 'stage-ribbon-stages' });
  const viewport = new h.Element('div', { class: 'stage-ribbon-viewport' });
  Object.assign(viewport, { clientWidth: 300, clientLeft: 2, scrollWidth: 900, scrollTop: 17 });
  const reads = [];
  viewport.getBoundingClientRect = () => {
    reads.push(viewport);
    return { left: 100, right: 404, top: 20, bottom: 100, width: 304, height: 80 };
  };
  const cards = stages.map((stage, i) => {
    const card = new h.Element('button', { 'data-stage': stage });
    card.getBoundingClientRect = () => {
      reads.push(card);
      const left = 102 + i * 300 - viewport.scrollLeft;
      return { left, right: left + 136, width: 136, top: 20, bottom: 100, height: 80 };
    };
    viewport.appendChild(card);
    return card;
  });
  const tooltip = new h.Element('div', { class: 'stage-ribbon-tooltip', hidden: '' });
  stagesBox.appendChild(viewport); stagesBox.appendChild(tooltip); root.appendChild(stagesBox);
  if (!h.root.querySelector('[data-ticket-tabs]')) h.root.appendChild(new h.Element('div', { 'data-ticket-tabs': '' }));
  h.root.appendChild(root);
  const firstObserver = h.observers.length;
  h.ctx.Alpine.initTree(root);
  return { root, viewport, tooltip, cards, reads, data: h.ctx.Alpine.$data(root), observers: h.observers.slice(firstObserver) };
}

function poisonRibbon(r) {
  const fail = () => { throw new Error('detached ribbon geometry'); };
  for (const el of [r.root, r.viewport, ...r.cards]) {
    el.getBoundingClientRect = fail;
    el.getClientRects = fail;
    for (const key of ['clientWidth', 'clientLeft', 'scrollWidth', 'scrollLeft']) {
      Object.defineProperty(el, key, { get: fail, configurable: true });
    }
  }
}

test('shipped Alpine ribbon replacement releases frames, nextTicks, observers, listeners and watchers', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'ticket', stage: 'ship' };
  const baseline = h.window.count();
  for (let i = 0; i < 40; i++) {
    const old = ribbon(h);
    for (const type of ['pointerdown', 'wheel', 'touchstart', 'keydown', 'focusin']) assert.equal(old.root.listeners.get(type)?.size, 1);
    assert.equal(old.viewport.count(), 1);
    assert.equal(old.observers.length, 2);
    assert.ok(old.observers.every((o) => o.connected));
    if (i % 2) await settle(h); // alternate queued nextTick and queued RAF teardown
    const staleFrames = [...h.frames.values()];
    const staleListeners = [old.root, old.viewport, h.window].flatMap((el) =>
      [...el.listeners.values()].flatMap((set) => [...set]));
    const replacement = ribbon(h);
    state._ticketDetailSeq++; // leave a real watcher delivery queued at teardown
    // Alpine reports destroy errors asynchronously, so call the hook directly to expose disposer failures.
    assert.doesNotThrow(() => old.data.destroy());
    h.destroy(old.root); h.ctx.Alpine.destroyTree(old.root); old.data.destroy();
    poisonRibbon(old);
    staleFrames.forEach((cb) => cb());
    old.observers.forEach((o) => o.cb());
    staleListeners.forEach((cb) => cb({ type: 'resize' }));
    await settle(h);
    assert.equal(h.frames.size, 1, 'only the replacement can schedule a frame');
    assert.equal(old.root.count(), 0);
    assert.equal(old.viewport.count(), 0);
    assert.ok(old.observers.every((o) => !o.connected));
    assert.equal(h.window.count(), baseline + 3);
    h.runFrames();
    assert.equal(replacement.viewport.scrollCalls.length, 1);
    replacement.observers.forEach((o) => o.cb());
    replacement.viewport.dispatchEvent({ type: 'scroll' });
    h.window.dispatchEvent({ type: 'resize' });
    assert.equal(h.frames.size, 1, 'observer/scroll/resize bursts coalesce');
    const pending = [...h.frames.values()];
    assert.doesNotThrow(() => replacement.data.destroy());
    h.destroy(replacement.root); replacement.data.destroy();
    poisonRibbon(replacement);
    pending.forEach((cb) => cb());
    replacement.observers.forEach((o) => o.cb());
    replacement.data.ribbonScroll(1);
    await settle(h);
    assert.equal(h.frames.size, 0);
    assert.equal(h.window.count(), baseline);
    assert.equal(replacement.root.count(), 0);
    assert.equal(replacement.viewport.count(), 0);
    assert.ok(replacement.observers.every((o) => !o.connected));
    state.selectedTicket = { id: 'ticket-' + i, stage: 'build' };
    state._ticketDetailSeq++;
    state.detailLoading = !state.detailLoading;
    await Promise.resolve();
    assert.equal(h.ticks.length, 0, 'destroy must stop the reactive watcher, not merely guard its callback');
    await settle(h);
    assert.equal(h.frames.size, 0);
    state.detailLoading = false;
  }
  assert.deepEqual(h.errors, []);
});

test('ribbon teardown cancels pointer dwell, removes the font listener, and ignores stale callbacks', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'ticket', stage: 'plan' };
  const timers = new Set();
  h.ctx.setTimeout = cb => { timers.add(cb); return cb; };
  h.ctx.clearTimeout = cb => timers.delete(cb);
  let fontsReady;
  h.document.fonts = Object.assign(new h.Element(), { ready: new Promise(resolve => { fontsReady = resolve; }) });
  const old = ribbon(h);
  await settle(h); h.runFrames();
  old.data.ribbonTrigger({ type: 'pointerenter', pointerType: 'mouse', currentTarget: old.cards[0] });
  assert.equal(timers.size, 1);
  const [staleDwell] = timers;
  const [staleFont] = h.document.fonts.listeners.get('loadingdone');
  h.destroy(old.root);
  poisonRibbon(old);
  assert.equal(timers.size, 0);
  assert.equal(h.document.fonts.count(), 0);
  state.selectedTicket = { id: 'next', stage: 'plan' };
  const replacement = ribbon(h);
  fontsReady();
  await settle(h); h.runFrames();
  staleDwell(); staleFont();
  await settle(h);
  assert.equal(h.frames.size, 0);
  assert.equal(old.tooltip.hidden, true);
  assert.ok(!replacement.tooltip.textContent);
  h.destroy(replacement.root);
  assert.deepEqual(h.errors, []);
});

test('ribbon reveal waits for delayed detail hydration through the actual Alpine watcher', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  Object.assign(state, { selectedTicket: { id: 'ticket', stage: 'ship' }, detailLoading: true, _ticketDetailSeq: 1 });
  const r = ribbon(h);
  await settle(h); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 0);
  state.selectedTicket = { id: 'ticket', stage: 'ship', history: [{ stage: 'plan' }] };
  r.observers.forEach((o) => o.cb());
  await settle(h); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 0, 'partial detail must not consume the pending reveal');
  state.detailLoading = false;
  await settle(h);
  assert.equal(h.frames.size, 1, 'loading completion alone wakes the watcher');
  h.runFrames();
  assert.deepEqual(r.viewport.scrollCalls, [{ left: 439, behavior: 'instant' }]);
  assert.equal(r.viewport.scrollTop, 17, 'reveal must not scroll vertical ancestors');
  assert.equal(r.data.ribbonOverflow, true);
  assert.equal(r.data.ribbonEarlier, true);
  assert.equal(r.data.ribbonLater, true);
  r.observers.forEach((o) => o.cb()); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 1);
  assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
  assert.deepEqual(h.errors, []);
});

test('ribbon defers initial reveal while hidden, zero-width or mobile and never measures a detached root', async () => {
  for (const blocked of ['hidden', 'zero-width', 'mobile', 'detached']) {
    const h = harness(), state = h.ctx.Alpine.$data(h.root);
    state.selectedTicket = { id: 'ticket', stage: 'ship' };
    const r = ribbon(h);
    if (blocked === 'hidden') r.viewport.style.display = 'none';
    if (blocked === 'zero-width') r.viewport.clientWidth = 0;
    if (blocked === 'mobile') state.isMobile = true;
    if (blocked === 'detached') r.root.remove();
    await settle(h); h.runFrames();
    assert.equal(r.viewport.scrollCalls.length, 0, blocked);
    assert.ok(!r.reads.some((el) => r.cards.includes(el)), 'no target geometry while unavailable');
    if (blocked === 'mobile' || blocked === 'detached') assert.equal(r.reads.length, 0);
    r.viewport.style.display = ''; r.viewport.clientWidth = 300; state.isMobile = false;
    if (blocked === 'detached') h.root.appendChild(r.root);
    r.observers.forEach((o) => o.cb()); h.window.dispatchEvent({ type: 'resize' });
    assert.equal(h.frames.size, 1);
    h.runFrames();
    assert.equal(r.viewport.scrollCalls.length, 1, 'pending reveal survives temporary unavailability');
    assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
    assert.deepEqual(h.errors, []);
  }
});

test('same-stage payload replacements preserve manual position; ticket, detail sequence and stage changes reveal', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'ticket', stage: 'ship' };
  const r = ribbon(h);
  await settle(h); h.runFrames();
  r.viewport.scrollLeft = 0;
  state.selectedTicket = { id: 'ticket', stage: 'ship', history: [{ stage: 'build' }], status: 'running' };
  state.detailLoading = true;
  await settle(h); h.runFrames();
  state.detailLoading = false;
  await settle(h); h.runFrames();
  r.observers.forEach((o) => o.cb()); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 1);
  assert.equal(r.viewport.scrollLeft, 0);
  for (const transition of [
    () => { state._ticketDetailSeq++; },
    () => { state.selectedTicket = { id: 'other', stage: 'ship' }; },
    () => { state.selectedTicket.source = 'secondary'; },
    () => { state.selectedTicket.stage = 'build'; },
  ]) {
    const count = r.viewport.scrollCalls.length;
    r.viewport.scrollLeft = 0;
    transition();
    await settle(h); h.runFrames();
    assert.equal(r.viewport.scrollCalls.length, count + 1);
  }
  assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
  assert.deepEqual(h.errors, []);
});

for (const input of ['pointerdown', 'wheel', 'touchstart', 'keydown', 'focusin']) {
  test(`ribbon ${input} cancels initial/queued reveals and wins the pre-watcher transition race`, async () => {
    for (const phase of ['nextTick', 'frame', 'before-watcher', 'loading', 'loading-stage-correction', 'loading-staged-correction']) {
      const h = harness(), state = h.ctx.Alpine.$data(h.root);
      state.selectedTicket = { id: 'ticket', stage: 'ship' };
      const r = ribbon(h);
      if (phase === 'frame') await settle(h);
      if (phase === 'before-watcher' || phase.startsWith('loading')) {
        await settle(h); h.runFrames();
        r.viewport.scrollLeft = 0;
        if (phase.startsWith('loading')) {
          state.detailLoading = true;
          state._ticketDetailSeq++;
          await settle(h); h.runFrames();
        } else state.selectedTicket = { id: 'next', stage: 'ship' };
      }
      const count = r.viewport.scrollCalls.length;
      r.root.dispatchEvent({ type: input });
      if (phase.includes('correction')) {
        state.selectedTicket = { id: 'ticket', stage: 'build' };
        if (phase === 'loading-staged-correction') {
          await settle(h); h.runFrames();
          assert.equal(r.viewport.scrollCalls.length, count, phase);
        }
      }
      if (phase.startsWith('loading')) state.detailLoading = false;
      await settle(h); h.runFrames();
      r.observers.forEach((o) => o.cb()); h.runFrames();
      assert.equal(r.viewport.scrollCalls.length, count, phase);
      assert.equal(r.viewport.scrollLeft, 0, phase);
      state.selectedTicket.stage = state.selectedTicket.stage === 'ship' ? 'build' : 'ship';
      await settle(h); h.runFrames();
      assert.equal(r.viewport.scrollCalls.length, count + 1, 'an actual stage transition after hydration can reveal again');
      r.viewport.scrollLeft = 0;
      state._ticketDetailSeq++;
      await settle(h); h.runFrames();
      assert.equal(r.viewport.scrollCalls.length, count + 2, 'a new opening can reveal again');
      assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
      assert.deepEqual(h.errors, []);
    }
  });
}

test('ribbon navigation cancels a not-yet-delivered reveal and updates horizontal overflow state', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'ticket', stage: 'ship' };
  const r = ribbon(h);
  state._ticketDetailSeq++;
  r.data.ribbonScroll(1);
  await settle(h); h.runFrames();
  assert.deepEqual(r.viewport.scrollCalls, [{ left: 268, behavior: 'instant' }]);
  assert.equal(r.data.ribbonEarlier, true); assert.equal(r.data.ribbonLater, true);
  r.data.ribbonScroll(1); r.data.ribbonScroll(1); h.runFrames();
  assert.equal(r.viewport.scrollLeft, 600);
  assert.equal(r.data.ribbonLater, false);
  r.data.ribbonScroll(-1); r.data.ribbonScroll(-1); r.data.ribbonScroll(-1); h.runFrames();
  assert.equal(r.viewport.scrollLeft, 0);
  assert.equal(r.data.ribbonEarlier, false);
  assert.equal(r.viewport.scrollTop, 17);
  assert.ok(r.viewport.scrollCalls.every((call) => call.behavior === 'instant' && !('top' in call)));
  assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
  assert.deepEqual(h.errors, []);
});

test('ribbon reveals left-clipped and oversized cards but leaves fully visible cards alone', async () => {
  for (const scenario of ['left-clipped', 'oversized', 'visible']) {
    const h = harness(), state = h.ctx.Alpine.$data(h.root);
    state.selectedTicket = { id: 'ticket', stage: 'build' };
    const r = ribbon(h);
    if (scenario === 'left-clipped') r.viewport.scrollLeft = 400;
    if (scenario === 'oversized') {
      r.cards[1].getBoundingClientRect = () => ({ left: 402, right: 852, width: 450 });
    }
    if (scenario === 'visible') r.viewport.scrollLeft = 200;
    await settle(h); h.runFrames();
    const expected = scenario === 'left-clipped' ? -103 : 297;
    assert.deepEqual(r.viewport.scrollCalls, scenario === 'visible' ? [] : [{ left: expected, behavior: 'instant' }]);
    assert.equal(r.viewport.scrollTop, 17);
    assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
    assert.deepEqual(h.errors, []);
  }
});

test('ribbon queries hydrated cards on nextTick rather than keeping a stale target node', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'ticket', stage: 'ship' };
  const r = ribbon(h);
  const stale = r.cards[2]; stale.remove();
  stale.getBoundingClientRect = () => { throw new Error('stale card geometry'); };
  const hydrated = new h.Element('button', { 'data-stage': 'ship' });
  hydrated.getBoundingClientRect = () => ({ left: 702, right: 838, width: 136 });
  h.ticks.push(() => r.viewport.appendChild(hydrated));
  await settle(h); h.runFrames();
  assert.deepEqual(r.viewport.scrollCalls, [{ left: 439, behavior: 'instant' }]);
  assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
  assert.deepEqual(h.errors, []);
});

test('ribbon missing graph targets are harmless and stage names need no selector escaping', async () => {
  const h = harness(), state = h.ctx.Alpine.$data(h.root);
  state.selectedTicket = { id: 'graph', stage: 'router', graph_definition: { nodes: [{ id: 'router', type: 'decision' }] } };
  const r = ribbon(h, ['plan', 'build["x"]', 'ship']);
  await settle(h); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 0);
  assert.equal(r.data.ribbonOverflow, true);
  assert.equal(r.data.ribbonEarlier, false); assert.equal(r.data.ribbonLater, true);
  assert.ok(!r.reads.some((el) => r.cards.includes(el)));
  state.selectedTicket.stage = 'build["x"]';
  await settle(h); h.runFrames();
  assert.equal(r.viewport.scrollCalls.length, 1);
  assert.doesNotThrow(() => r.data.destroy()); h.destroy(r.root);
  assert.deepEqual(h.errors, []);
});

test('markup uses x-data lifecycle owners, never disposer-returning x-init', () => {
  const html = source('static/index.html');
  assert.equal((html.match(/x-data="boardSortableOwner\(col.key\)"/g) || []).length, 2);
  assert.match(html, /x-data="epicSortableOwner\(\)"/);
  assert.match(html, /x-data="boardOverflowOwner\('x'\)"/);
  assert.match(html, /x-data="boardOverflowOwner\('y'\)"/);
  assert.doesNotMatch(html, /x-init="(?:epicInitSortable|initSortable)\(/);
});
