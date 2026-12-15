const CARD_HEIGHT = 58;
const CARD_GAP = 44;
const LABELLED_GAP = 52;
const COLUMN_GAP = 100;
const ENTRY_SPACE = 28;
const STUB_LENGTH = 34; // 30px of ink in a 34px icon/line box.
const PAD = 12;
const BOTTOM_PAD = 32;
const NORMAL = { left: [-1, 0], right: [1, 0], top: [0, -1], bottom: [0, 1] };
const FAILURE_PORTS = new Set(['fail', 'failed', 'exhausted', 'timeout']);

const STARTER_NODES = [
  ['implement', 'agent', 420, 69],
  ['tests', 'check', 420, 171],
  ['review', 'agent', 420, 358],
  ['approved', 'condition', 420, 453, 'left'],
  ['release', 'wait', 420, 548],
  ['handoff', 'end', 420, 644],
  ['repairable', 'condition', 158, 171, 'left'],
  ['repair-budget', 'loop', 158, 257, 'left'],
  ['repair', 'agent', 158, 358],
];
const STARTER_EDGES = [
  ['implement', 'complete', 'tests'],
  // Land above the diamond's right-side failure stub.
  ['tests', 'fail', 'repairable', { fromSide: 'left', toSide: 'right', fromOff: -12, toOff: -12 }],
  ['repairable', 'true', 'repair-budget'],
  ['repair-budget', 'repeat', 'repair', { toOff: -20, labelSide: 'left' }],
  ['repair', 'complete', 'tests', { fromSide: 'top', toSide: 'left', fromOff: 60, toOff: 12, labelSide: 'center' }],
  ['tests', 'pass', 'review'],
  ['review', 'complete', 'approved'],
  ['approved', 'true', 'release'],
  ['release', 'released', 'handoff'],
];

function isPausedEnd(node) {
  return node.type === 'end' && node.status === 'paused';
}

function sizeNode(node) {
  const side = node.type === 'condition' ? 28 : node.type === 'loop' ? 40 : 0;
  if (side) return { ...node, w: side, h: side };
  if (node.type === 'end') {
    const w = Number.isFinite(node.w) && node.w > 0 ? node.w : 140;
    return { ...node, w, h: 30 };
  }
  return { ...node, w: 200, h: CARD_HEIGHT };
}

const edgeKey = (from, port, to) => JSON.stringify([from, port, to]);

function placeStarter(entry, byId, links) {
  // Keep recipe coordinates only while its visible topology matches the reference graph.
  if (entry !== 'implement' || byId.size !== STARTER_NODES.length || links.length !== STARTER_EDGES.length) return false;
  if (!STARTER_NODES.every(([id, type]) => byId.get(id)?.box.type === type) || isPausedEnd(byId.get('handoff').box)) return false;
  const expected = new Map(STARTER_EDGES.map(([from, port, to, route]) => [edgeKey(from, port, to), route ?? {}]));
  for (const link of links) {
    const key = edgeKey(link.edge.from, link.edge.port, link.edge.to);
    if (!expected.has(key)) return false;
    link.starterRoute = expected.get(key);
    expected.delete(key);
  }
  for (const [id, , x, y, labelSide] of STARTER_NODES) {
    const { box } = byId.get(id);
    Object.assign(box, { x, y });
    if (labelSide) box.labelSide = labelSide;
  }
  return true;
}

function compareLinks(a, b) {
  return Number(a.failure) - Number(b.failure) || b.count - a.count || a.index - b.index;
}

// Follow recorded, non-failure ports first. Backtrack past a loop-only detour
// when a non-failure exit exists. For a closed cycle, use its first simple walk.
function markSpine(root) {
  const seen = new Set([root]);
  const stack = [{ node: root, index: 0 }];
  let fallback;
  while (stack.length) {
    const frame = stack.at(-1);
    const link = frame.node.out[frame.index++];
    if (!link || link.failure) {
      if (frame.index === 1) break;
      fallback ??= stack.slice();
      stack.pop();
    } else if (!link.to.component && !seen.has(link.to)) {
      seen.add(link.to);
      stack.push({ node: link.to, index: 0, via: link });
    }
  }
  for (const { node, via } of stack.length ? stack : fallback) {
    node.spine = true;
    if (via) {
      const { out } = via.from;
      out.splice(out.indexOf(via), 1);
      out.unshift(via);
    }
  }
}

function rankNodes(entry, records) {
  let lastRank = -2, component = 0;
  for (const root of [entry, ...records]) {
    if (!root || root.component) continue;
    markSpine(root);
    // DFS with the spine visited first. Removing edges to active ancestors
    // leaves a DAG; reverse finishing order ranks even joins by longest path.
    root.component = ++component;
    root.rank = lastRank + 2;
    root.active = true;
    const stack = [{ node: root, index: 0 }];
    const order = [];
    while (stack.length) {
      const frame = stack.at(-1);
      const link = frame.node.out[frame.index++];
      if (!link) {
        frame.node.active = false;
        order.push(frame.node);
        stack.pop();
      } else if (!link.to.active && (!link.to.component || link.to.component === component)) {
        link.forward = true;
        if (!link.to.parent || compareLinks(link, link.to.parent) < 0) link.to.parent = link;
        if (!link.to.component) {
          link.to.component = component;
          link.to.active = true;
          stack.push({ node: link.to, index: 0 });
        }
      }
    }
    for (const node of order.reverse()) {
      lastRank = Math.max(lastRank, node.rank);
      for (const link of node.out) {
        if (link.forward) link.to.rank = Math.max(link.to.rank, node.rank + 1);
      }
    }
  }
}

const isControl = box => box.type === 'condition' || box.type === 'loop';
const textWidth = (text, glyph) => String(text ?? '').length * glyph;
const quietEdge = edge => edge.quiet ?? (edge.port === 'complete' && !(edge.count > 1));

function nodeExtent(box) {
  const half = box.w / 2;
  let left = half, right = half, top = box.h / 2, bottom = top;
  if (isControl(box)) {
    const label = Math.max(textWidth(box.id, 7.3), textWidth(box.sub, 6.7),
      box.type === 'condition' ? textWidth(box.routed ?? box.statusLabel, 6.7) : 0) + 12;
    if (box.labelSide === 'left') left += label;
    else right += label;
    if (box.type === 'condition') top = bottom = 23; // Three 15px lines.
  }
  if (box.exits?.length) {
    if (box.exitSide === 'bottom') bottom = Math.max(bottom, box.h / 2 + STUB_LENGTH);
    else right = Math.max(right, half + STUB_LENGTH);
  }
  return { left, right, top, bottom };
}

function usesRightGutter({ from, to }) {
  if (to.lane !== from.lane) return to.lane > from.lane;
  return (to.rank > from.rank) === (from.lane >= 0);
}

function placeLayers(entry, records) {
  rankNodes(entry, records);
  const rows = [], columns = new Map(), retries = new Set();
  for (const node of records) {
    // A one-way-in, one-way-out retry of a spine card fits beside it. Keep
    // anything with extra visible exits in the usual ranked layout.
    const main = node.parent?.from;
    if (node.box.type === 'loop' && node.inCount === 1 && node.parent?.failure &&
        main.spine && main.box.h === CARD_HEIGHT && !retries.has(main) && node.out.length === 1 &&
        node.out[0].to === main && node.out[0].edge.port === 'repeat') {
      retries.add(main);
      node.retryOf = main;
      node.rank = main.rank;
      node.box.exitSide = 'bottom';
    }
    (rows[node.rank] ??= []).push(node);
  }

  let previous, previousRank, bottom;
  rows.forEach((row, rank) => {
    const used = new Set([0]);
    if (row.some(node => node.retryOf)) used.add(-1);
    // Establish continuations before allocating new branches in this row.
    const parentLane = node => node.parent?.from.lane ?? 0;
    row.sort((a, b) => Number(!parentLane(a)) - Number(!parentLane(b)) || a.index - b.index);
    const half = Math.max(...row.map(({ box }) => box.h / 2));
    let top = 0;
    if (previous) {
      const labelled = [...previous, ...row].some(node => !node.retryOf && isControl(node.box)) ||
        previous.some(node => node.out.some(({ to, edge }) => to.rank === rank && !to.retryOf && !quietEdge(edge)));
      top = bottom + (labelled ? LABELLED_GAP : CARD_GAP) + (rank - previousRank - 1) * (CARD_HEIGHT + CARD_GAP);
      const gapY = (top + bottom) / 2;
      for (const node of previous) node.below = gapY;
      for (const node of row) node.above = gapY;
    }
    for (const node of row) {
      node.lane = node.retryOf ? -1 : node.spine ? 0 : freeLane(parentLane(node), used);
      used.add(node.lane);
      node.box.y = top + half;
    }
    previous = row;
    previousRank = rank;
    bottom = top + half * 2;
  });

  for (const node of records) {
    const { box, lane } = node;
    if (isControl(box)) {
      const bypass = node.out.find(link => link.to.rank > node.rank + 1);
      box.labelSide = box.exits?.length || node.retryOf ? 'left' :
        bypass ? (usesRightGutter(bypass) ? 'left' : 'right') : lane > 0 ? 'right' : 'left';
    }
    const { left, right } = nodeExtent(box);
    const column = columns.get(lane) ?? { left: 0, right: 0, nodes: [] };
    column.left = Math.max(column.left, left);
    column.right = Math.max(column.right, right);
    column.nodes.push(node);
    columns.set(lane, column);
  }

  let x = 0;
  for (const lane of [...columns.keys()].sort((a, b) => a - b)) {
    const { left, right, nodes } = columns.get(lane);
    const center = x + left;
    for (const node of nodes) {
      node.box.x = center;
      node.gutter = [x - COLUMN_GAP / 2, center + right + COLUMN_GAP / 2];
    }
    x = center + right + COLUMN_GAP;
  }
}

function freeLane(origin, used) {
  if (!used.has(origin)) return origin;
  for (let step = 1; ; step++) {
    const first = origin < 0 ? origin + step : origin - step;
    const second = origin * 2 - first;
    if (!used.has(first)) return first;
    if (!used.has(second)) return second;
  }
}

function anchor(box, side, offset = 0) {
  const [nx, ny] = NORMAL[side];
  let reach = nx ? box.w / 2 : box.h / 2;
  if (box.type === 'condition') reach -= Math.abs(offset);
  if (box.type === 'loop') reach = Math.sqrt(reach ** 2 - offset ** 2);
  return [box.x + (nx ? nx * reach : offset), box.y + (ny ? ny * reach : offset)];
}

function parallelOffset(box, side, fraction) {
  const span = (NORMAL[side][0] ? box.h : box.w) / 2;
  return fraction * Math.min(24, span * 0.65);
}

const offsetPoint = ([x, y], [nx, ny], distance) => [x + nx * distance, y + ny * distance];

function makeRoute(start, curves, tip, toSide, label, labelSide) {
  const normal = NORMAL[toSide];
  const base = offsetPoint(tip, normal, 7);
  const perpendicular = [normal[1], -normal[0]];
  curves.at(-1)[2] = base;
  return { start, curves, arrow: [tip, offsetPoint(base, perpendicular, 3.8), offsetPoint(base, perpendicular, -3.8)], label, labelSide };
}

function cubicRoute(a, b, hints = {}, fraction = 0, stagger = false) {
  const dx = b.x - a.x, dy = b.y - a.y;
  const [fs, ts] = Math.abs(dx) > Math.abs(dy)
    ? (dx > 0 ? ['right', 'left'] : ['left', 'right'])
    : (dy > 0 ? ['bottom', 'top'] : ['top', 'bottom']);
  const fromSide = hints.fromSide ?? fs, toSide = hints.toSide ?? ts;
  const start = anchor(a, fromSide, hints.fromOff ?? parallelOffset(a, fromSide, fraction));
  const tip = anchor(b, toSide, hints.toOff ?? parallelOffset(b, toSide, fraction));
  const x = tip[0] - start[0], y = tip[1] - start[1];
  const k = hints.k ?? Math.max(14, Math.min(90, Math.hypot(x, y) * 0.42));
  const c1 = offsetPoint(start, NORMAL[fromSide], k), c2 = offsetPoint(tip, NORMAL[toSide], k);
  const vertical = Math.abs(x) < Math.abs(y);
  const labelSide = hints.labelSide ?? (vertical ? (fraction < 0 ? 'left' : 'right') : (fraction > 0 ? 'below' : 'above'));
  const t = stagger ? 0.5 + fraction * 0.24 : 0.5, u = 1 - t;
  const label = start.map((v, i) => u ** 3 * v + 3 * u * u * t * c1[i] + 3 * u * t * t * c2[i] + t ** 3 * tip[i]);
  return makeRoute(start, [[c1, c2, tip]], tip, toSide, label, labelSide);
}

function layeredRoute(link, fraction, stagger) {
  const { from, to } = link, a = from.box, b = to.box;
  const dy = b.y - a.y;
  if (from.retryOf === to || to.retryOf === from) {
    const repeat = from.retryOf === to;
    const off = repeat ? 8 : -8;
    const route = cubicRoute(a, b, {
      fromSide: repeat ? 'right' : 'left', toSide: repeat ? 'left' : 'right',
      fromOff: off, toOff: off, labelSide: repeat ? 'below' : 'above',
    });
    route.label[1] += off; // Put each label outside the pair of tracks.
    return route;
  }
  if (from === to) {
    const side = from.lane < 0 ? 'left' : 'right';
    const spread = Math.min(9, a.h * 0.28);
    const shift = fraction * Math.min(5, a.h * 0.12);
    return cubicRoute(a, a, {
      fromSide: side, toSide: side, fromOff: shift - spread, toOff: shift + spread, k: 54 + fraction * 20, labelSide: side,
    });
  }
  if (to.rank === from.rank + 1) {
    // Cross columns within the gap between the two rows, not through the nodes
    // beside either endpoint. Aligned nodes can use the usual control distance.
    const k = a.x === b.x ? undefined : (dy - (a.h + b.h) / 2) * 0.55;
    return cubicRoute(a, b, { fromSide: 'bottom', toSide: 'top', k }, fraction, stagger);
  }
  // Back edges and edges spanning multiple layers travel through a column
  // gutter. The horizontal parts stay in empty gaps between rows. Use
  // different tracks for ascending and descending edges between the same nodes.
  const direction = Math.sign(dy);
  const fs = direction > 0 ? 'bottom' : 'top', ts = direction > 0 ? 'top' : 'bottom';
  const right = usesRightGutter(link);
  const gutter = from.gutter[Number(right)] + direction * 8 + fraction * 12;
  if (direction > 0 && a.x === b.x && a.type === 'condition' && !a.exits?.length && b.h === CARD_HEIGHT) {
    // A same-column condition bypass can branch directly sideways and enter
    // the card above its failure stub instead of sharing the vertical path.
    const side = right ? 'right' : 'left', sign = right ? 1 : -1;
    const start = anchor(a, side, fraction * 5), tip = anchor(b, side, -13 + fraction * 5);
    const track = gutter - sign * 30;
    const bends = [[track, start[1]], [track, tip[1]]];
    const line = (p, q) => [p.map((v, i) => (2 * v + q[i]) / 3), q.map((v, i) => (2 * v + p[i]) / 3), q];
    const curves = [line(start, bends[0]), line(...bends), line(bends[1], tip)];
    return makeRoute(start, curves, tip, side, [start[0] + sign * 28, start[1] - 8], 'above');
  }
  const anchorFraction = direction > 0 ? fraction : (fraction + (right ? 2 : -2)) / 3;
  const start = anchor(a, fs, parallelOffset(a, fs, anchorFraction));
  const tip = anchor(b, ts, parallelOffset(b, ts, anchorFraction));
  const leave = [gutter, direction > 0 ? from.below : from.above];
  const enter = [gutter, direction > 0 ? to.above : to.below];
  const curves = [[[start[0], leave[1]], [gutter, leave[1] - direction * 12], leave]];
  if (leave[1] !== enter[1]) curves.push([leave, enter, enter]);
  curves.push([[gutter, enter[1] + direction * 12], [tip[0], enter[1]], tip]);
  const labelSide = gutter < a.x ? 'left' : 'right';
  return makeRoute(start, curves, tip, ts, [gutter, (leave[1] + enter[1]) / 2 + fraction * 10], labelSide);
}

function routeLinks(links, starter) {
  const bySource = new Map();
  for (const link of links) {
    if (!bySource.has(link.from)) bySource.set(link.from, new Map());
    const targets = bySource.get(link.from);
    if (!targets.has(link.to)) targets.set(link.to, []);
    targets.get(link.to).push(link);
  }
  for (const targets of bySource.values()) {
    for (const group of targets.values()) {
      group.forEach((link, i) => {
        const fraction = group.length === 1 ? 0 : i * 2 / (group.length - 1) - 1;
        link.route = starter ? cubicRoute(link.from.box, link.to.box, link.starterRoute) : layeredRoute(link, fraction, group.length > 2);
      });
    }
  }
}

function canvasBounds(records, links, entry, starter) {
  let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
  const include = ([x, y]) => {
    minX = Math.min(minX, x); maxX = Math.max(maxX, x);
    minY = Math.min(minY, y); maxY = Math.max(maxY, y);
  };
  if (starter) {
    // Keep the reference frame unless a longer label needs extra canvas.
    include([PAD, PAD]);
    include([580 - PAD, 692 - BOTTOM_PAD]);
  }
  for (const { box } of records) {
    const { left, right, top, bottom } = nodeExtent(box);
    include([box.x - left, box.y - top]);
    include([box.x + right, box.y + bottom]);
    if (box.id === entry) {
      // Room for an 80px-wide ENTRY label and arrow above the node.
      include([box.x - 40, box.y - box.h / 2 - ENTRY_SPACE]);
      include([box.x + 40, box.y - box.h / 2]);
    }
  }
  for (const { edge, route: { start, curves, arrow, label: [x, y], labelSide } } of links) {
    include(start);
    curves.forEach(curve => curve.forEach(include));
    arrow.forEach(include);
    include([x, y]);
    if (quietEdge(edge)) continue;
    const title = edge.label ?? `${edge.port ?? ''}${edge.count > 1 ? ` ×${edge.count}` : ''}`;
    const w = textWidth(title, 6.4) + 12, h = 16;
    const left = labelSide === 'left' ? x - w - 7 : labelSide === 'right' ? x + 7 : x - w / 2;
    const top = labelSide === 'above' ? y - h - 3 : labelSide === 'below' ? y + 4 : y - h / 2;
    include([left, top]);
    include([left + w, top + h]);
  }
  const dx = PAD - Math.floor(minX), dy = PAD - Math.floor(minY);
  return { dx, dy, width: Math.ceil(maxX) + dx + PAD, height: Math.ceil(maxY) + dy + BOTTOM_PAD };
}

const round = value => Math.round(value * 10) / 10;

function outputEdge({ edge, route }, dx, dy) {
  const translate = ([x, y]) => [round(x + dx), round(y + dy)];
  const point = p => translate(p).join(' ');
  const d = `M${point(route.start)} ${route.curves.map(curve => `C${curve.map(point).join(' ')}`).join(' ')}`;
  const arrow = route.arrow.map(p => translate(p).join(',')).join(' ');
  const [labelX, labelY] = translate(route.label);
  return { ...edge, d, arrow, labelX, labelY, labelSide: route.labelSide };
}

export function layoutWorkflowGraph(entry, nodes, edges) {
  if (!nodes.length) return { width: 0, height: 0, nodes: [], edges: [] };
  const records = nodes.map((node, index) => ({ box: sizeNode(node), index, rank: 0, out: [], inCount: 0 }));
  const byId = new Map(records.map(record => [record.box.id, record]));
  const links = [];
  edges.forEach((edge, index) => {
    const from = byId.get(edge.from), to = byId.get(edge.to);
    if (!from || !to) return;
    const failure = edge.state === 'fail' || FAILURE_PORTS.has(edge.port) || isPausedEnd(to.box);
    const count = edge.count > 0 ? edge.count : Number(edge.state === 'taken');
    const link = { edge, from, to, failure, count, index };
    from.out.push(link);
    to.inCount++;
    links.push(link);
  });

  const starter = placeStarter(entry, byId, links);
  if (!starter) {
    for (const { out } of records) out.sort(compareLinks);
    placeLayers(byId.get(entry), records);
  }
  routeLinks(links, starter);
  const { width, height, dx, dy } = canvasBounds(records, links, entry, starter);
  return { width, height, nodes: records.map(({ box }) => ({ ...box, x: box.x + dx, y: box.y + dy })), edges: links.map(link => outputEdge(link, dx, dy)) };
}
